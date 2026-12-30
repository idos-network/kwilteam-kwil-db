package helpers

import (
	"io"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/require"
)

var fileHelpers = map[string]func(path string) ([]byte, error){
	"ReadOrCreateFile": ReadOrCreateFile,
	"CreateOrOpenFile": func(path string) ([]byte, error) {
		file, err := CreateOrOpenFile(path)
		if err != nil {
			return nil, err
		}
		defer file.Close()
		return io.ReadAll(file)
	},
}

func requireMode(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	require.NoError(t, err)
	if runtime.GOOS != "windows" {
		require.Equal(t, want, info.Mode().Perm())
	}
}

func TestNewFileIsPrivate(t *testing.T) {
	for name, open := range fileHelpers {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "new", "file")
			content, err := open(path)
			require.NoError(t, err)
			require.Empty(t, content)
			requireMode(t, path, 0o600)
			requireMode(t, filepath.Dir(path), 0o700)
		})
	}
}

func TestExistingFileBecomesPrivate(t *testing.T) {
	for name, open := range fileHelpers {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			require.NoError(t, os.Chmod(dir, 0o755))
			path := filepath.Join(dir, "file")
			require.NoError(t, os.WriteFile(path, []byte("saved"), 0o644))
			require.NoError(t, os.Chmod(path, 0o644))

			content, err := open(path)
			require.NoError(t, err)
			require.Equal(t, "saved", string(content))
			requireMode(t, path, 0o600)
			requireMode(t, dir, 0o755)
		})
	}
}

func TestFileThatStaysReadableIsRefused(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a file that the user can write but not chmod")
	}
	for name, open := range fileHelpers {
		t.Run(name, func(t *testing.T) {
			_, err := open(os.DevNull)
			require.ErrorIs(t, err, os.ErrPermission)
			require.ErrorContains(t, err, os.DevNull)
		})
	}
}
