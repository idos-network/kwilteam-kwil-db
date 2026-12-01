package snapshot

import (
	"bytes"
	"encoding/hex"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/trufnetwork/kwil-db/core/crypto"
)

// voterRow builds a kwild_voting.voters COPY row for a secp256k1 key the way
// pg_dump emits it: bytea columns are rendered as \\x<hex>.
func voterRow(t *testing.T, power string) (row string, pubkey []byte) {
	t.Helper()
	priv, err := crypto.GeneratePrivateKey(crypto.KeyTypeSecp256k1)
	require.NoError(t, err)
	pubkey = priv.Public().Bytes()
	encoded := append(crypto.WireEncodeKeyType(crypto.KeyTypeSecp256k1), pubkey...)
	return `\\x00112233` + "\t" + `\\x` + hex.EncodeToString(encoded) + "\t" + power + "\n", pubkey
}

func TestSanitizeDump(t *testing.T) {
	row, pubkey := voterRow(t, "1")

	dump := strings.Join([]string{
		"--",
		"-- PostgreSQL database dump",
		"--",
		"",
		"SET statement_timeout = 0;",
		"SELECT pg_catalog.set_config('search_path', '', false);",
		"CREATE DATABASE kwild WITH TEMPLATE = template0;",
		`\connect kwild`,
		"CREATE SCHEMA main;",
		"CREATE TABLE main.caller_payers (address text, payer text);",
		"",
		// User data that looks like a voters COPY header, a comment and a
		// blank line. It must be copied through untouched.
		"COPY main.caller_payers (address, payer) FROM stdin;",
		"COPY kwild_voting.voters (id, name, power) FROM stdin;\t0x1111111111111111111111111111111111111111",
		"x\t0x1111111111111111111111111111111111111111",
		"-- not a comment\t0x2222222222222222222222222222222222222222",
		`\\.`, // a data value of `\.` is escaped by pg_dump
		`\.`,
		"",
		"COPY main.single (v) FROM stdin;",
		"", // empty-string row of a single-column table
		`\.`,
		"",
		"COPY kwild_voting.voters (id, name, power) FROM stdin;",
		strings.TrimSuffix(row, "\n"),
		`\.`,
		"",
	}, "\n")

	var out bytes.Buffer
	validators, n, err := sanitizeDump(strings.NewReader(dump), &out)
	require.NoError(t, err)
	assert.EqualValues(t, out.Len(), n)

	require.Len(t, validators, 1)
	assert.Equal(t, pubkey, []byte(validators[0].Identifier))
	assert.Equal(t, crypto.KeyTypeSecp256k1, validators[0].KeyType)
	assert.EqualValues(t, 1, validators[0].Power)

	want := strings.Join([]string{
		"CREATE SCHEMA main;",
		"CREATE TABLE main.caller_payers (address text, payer text);",
		"COPY main.caller_payers (address, payer) FROM stdin;",
		"COPY kwild_voting.voters (id, name, power) FROM stdin;\t0x1111111111111111111111111111111111111111",
		"x\t0x1111111111111111111111111111111111111111",
		"-- not a comment\t0x2222222222222222222222222222222222222222",
		`\\.`,
		`\.`,
		"COPY main.single (v) FROM stdin;",
		"",
		`\.`,
		// voters rows go to genesis, not into the snapshot
		"COPY kwild_voting.voters (id, name, power) FROM stdin;",
		`\.`,
		"",
	}, "\n")
	assert.Equal(t, want, out.String())
}

func TestSanitizeDumpInvalidVoter(t *testing.T) {
	dump := "COPY kwild_voting.voters (id, name, power) FROM stdin;\nbad\n\\.\n"
	_, _, err := sanitizeDump(strings.NewReader(dump), &bytes.Buffer{})
	require.ErrorContains(t, err, "invalid voter line")
}

func TestSanitizeDumpTruncatedCopy(t *testing.T) {
	dump := "COPY main.t (a) FROM stdin;\nrow\n"
	_, _, err := sanitizeDump(strings.NewReader(dump), &bytes.Buffer{})
	require.ErrorContains(t, err, "ended inside a COPY data block")
}
