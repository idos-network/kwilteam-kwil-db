package config

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/trufnetwork/kwil-db/core/crypto"
)

func useConfigFile(t *testing.T, path string) {
	original := configFile
	configFile = path
	t.Cleanup(func() { configFile = original })
}

func newConfig(t *testing.T) *KwilCliConfig {
	key, _, err := crypto.GenerateSecp256k1Key(nil)
	require.NoError(t, err)
	return &KwilCliConfig{
		PrivateKey: key.(*crypto.Secp256k1PrivateKey),
		Provider:   "http://127.0.0.1:8484",
		ChainID:    "test-chain",
	}
}

func requireMode(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	require.NoError(t, err)
	if runtime.GOOS != "windows" {
		require.Equal(t, want, info.Mode().Perm())
	}
}

func TestPersistConfigCreatesPrivateFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "new", "config.json")
	useConfigFile(t, path)

	require.NoError(t, PersistConfig(newConfig(t)))
	requireMode(t, path, 0o600)
	requireMode(t, filepath.Dir(path), 0o700)
}

func TestPersistConfigMakesExistingFilePrivate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	useConfigFile(t, path)
	longerThanNewConfig := make([]byte, 4096)
	require.NoError(t, os.WriteFile(path, longerThanNewConfig, 0o644))
	require.NoError(t, os.Chmod(path, 0o644))

	saved := newConfig(t)
	require.NoError(t, PersistConfig(saved))
	requireMode(t, path, 0o600)

	loaded, err := LoadPersistedConfig()
	require.NoError(t, err)
	require.Equal(t, saved, loaded)
}
