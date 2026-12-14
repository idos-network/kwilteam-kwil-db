package utils

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestParseReplacesExistingOutput(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ast.json")
	require.NoError(t, os.WriteFile(path, []byte("old output"), 0o600))

	cmd := parseCmd()
	cmd.SetArgs([]string{"SELECT 1;", "--out", path})
	require.NoError(t, cmd.Execute())
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	require.True(t, json.Valid(data), "parse should replace the old output with the AST")
}
