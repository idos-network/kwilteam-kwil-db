package adminclient

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/trufnetwork/kwil-db/core/rpc/transport"
)

func TestAdminRedirect(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.URL.Path != "/rpc/v1" || r.Method != http.MethodPost || r.Header.Get("Authorization") == "" {
			t.Errorf("unexpected request: %s %s, Authorization %q", r.Method, r.URL.Path, r.Header.Get("Authorization"))
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		http.Redirect(w, r, "/other", http.StatusTemporaryRedirect)
	}))
	defer server.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	client, err := NewClient(ctx, server.URL, WithPass("fixture"))
	require.NoError(t, err)
	_, err = client.Ping(ctx)
	require.ErrorContains(t, err, "redirect")
	require.Equal(t, int32(1), requests.Load())
}

func TestAdminTransport(t *testing.T) {
	dir := t.TempDir()
	certFile := filepath.Join(dir, "cert.pem")
	keyFile := filepath.Join(dir, "key.pem")
	require.NoError(t, transport.GenTLSKeyPair(certFile, keyFile, "test", nil))

	pass := WithPass("fixture")
	caFile := WithTLS(certFile, "", "")
	clientPair := WithTLS("", keyFile, certFile)
	allTLSFiles := WithTLS(certFile, keyFile, certFile)

	type testCase struct {
		name   string
		target string
		opts   []Opt
	}

	for _, tt := range []testCase{
		{"password, remote name without scheme", "admin.example:8584", []Opt{pass}},
		{"password, http remote IPv4", "http://192.0.2.1:8584", []Opt{pass}},
		{"password, http remote IPv6", "http://[2001:db8::1]", []Opt{pass}},
		{"password, localhost", "localhost", []Opt{pass}},
		{"password, http localhost", "http://localhost:8584", []Opt{pass}},
		{"password in http address", "http://user:fixture@admin.example", nil},
		{"password with a slash in https address", "https://user:fixture/fixture@admin.example", nil},
		{"password with a hash in https address", "https://user:fixture#fixture@admin.example", nil},
		{"password with a question mark in https address", "https://user:fixture?fixture@admin.example", nil},
		{"password that reads as a port and a path", "http://user:1234/fixture@admin.example", nil},
		{"password in address with a bad port", "http://user:fixture@admin.example:bad", nil},
		{"CA file, no scheme", "admin.example", []Opt{caFile}},
		{"CA file, http loopback", "http://127.0.0.1", []Opt{caFile}},
		{"CA file, unix socket", "unix:///tmp/test.socket", []Opt{caFile}},
		{"client pair, no scheme", "admin.example", []Opt{clientPair}},
		{"client pair, http loopback", "http://127.0.0.1", []Opt{clientPair}},
		{"client pair, unix socket", "unix:///tmp/test.socket", []Opt{clientPair}},
	} {
		t.Run("refused/"+tt.name, func(t *testing.T) {
			client, err := NewClient(context.Background(), tt.target, tt.opts...)
			require.ErrorContains(t, err, "https://")
			require.NotContains(t, err.Error(), "fixture")
			require.Nil(t, client)
		})
	}

	for _, tt := range []testCase{
		{"no password, remote name without scheme", "admin.example", nil},
		{"password, https", "https://admin.example", []Opt{pass}},
		{"TLS files, https", "https://admin.example", []Opt{allTLSFiles}},
		{"password in https address", "https://user:fixture@admin.example", nil},
		{"password in http loopback address", "http://user:fixture@127.0.0.1", nil},
		{"password, loopback IPv4", "127.0.0.1:8584", []Opt{pass}},
		{"password, http loopback IPv6", "http://[::1]:8584", []Opt{pass}},
		{"password, socket path", "/tmp/test.socket", []Opt{pass}},
		{"password, unix socket", "unix:///tmp/test.socket", []Opt{pass}},
		{"no password, socket path with an at sign", "/tmp/test@1.socket", nil},
	} {
		t.Run("allowed/"+tt.name, func(t *testing.T) {
			client, err := NewClient(context.Background(), tt.target, tt.opts...)
			require.NoError(t, err)
			require.NotNil(t, client)
		})
	}
}
