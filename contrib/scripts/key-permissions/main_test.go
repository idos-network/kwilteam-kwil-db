//go:build linux || darwin

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestHistoricalExport(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "private-name")
	data := []byte("disposable fixture\n")
	require.NoError(t, os.WriteFile(path, data, 0o600))
	for _, mode := range []os.FileMode{0o644, 0o440} {
		require.NoError(t, os.Chmod(path, mode))
		var out bytes.Buffer
		paths := []string{path}
		require.False(t, check(paths, false, &out))
		require.Contains(t, out.String(), "entries=1 exposed=1 repaired=0 unresolved=0")
		before, err := os.Stat(path)
		require.NoError(t, err)
		require.Equal(t, mode, before.Mode().Perm())

		require.True(t, check(paths, true, &out))
		require.Contains(t, out.String(), "entries=1 exposed=0 repaired=1 unresolved=0")
		after, err := os.Stat(path)
		require.NoError(t, err)
		require.True(t, os.SameFile(before, after))
		require.Equal(t, mode&0o600, after.Mode().Perm())
		got, err := os.ReadFile(path)
		require.NoError(t, err)
		require.Equal(t, data, got)
		require.NotContains(t, out.String(), "private-name")
		require.NotContains(t, out.String(), "fixture")
		out.Reset()
		require.True(t, check(paths, false, &out))
		require.Equal(t, "entries=1 exposed=0 repaired=0 unresolved=0\n", out.String())
		require.Equal(t, "private", inspect(path, true))
	}
}

func TestRefuseUnverifiedExports(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "file")
	link := filepath.Join(dir, "link")
	require.NoError(t, os.WriteFile(file, []byte("fixture"), 0o600))
	require.NoError(t, os.Chmod(file, 0o644))
	require.NoError(t, os.Symlink(file, link))
	var out bytes.Buffer
	require.False(t, check(nil, true, &out))
	require.False(t, check([]string{link, dir, filepath.Join(dir, "absent")}, true, &out))
	require.Contains(t, out.String(), "entries=3 exposed=0 repaired=0 unresolved=3")
	require.NoError(t, os.Chmod(file, 0o755))
	require.Equal(t, "unresolved", inspect(file, true))
	require.NoError(t, os.Chmod(file, 0o644))
	require.NoError(t, os.Link(file, filepath.Join(dir, "other")))
	require.Equal(t, "unresolved", inspect(file, true))
	info, err := os.Stat(file)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o644), info.Mode().Perm())
}
