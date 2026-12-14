package utils

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/trufnetwork/kwil-db/app/shared"
)

func TestGenerateKeyOutput(t *testing.T) {
	path := filepath.Join(t.TempDir(), "key")
	export := func(flag string) error {
		cmd := generateKeyCmd()
		cmd.SetArgs([]string{flag, path})
		cmd.SetOut(io.Discard)
		cmd.SetErr(io.Discard)
		require.NoError(t, cmd.Execute())
		return shared.CmdCtxErr(cmd)
	}
	require.NoError(t, export("--out"))
	info, err := os.Stat(path)
	require.NoError(t, err)
	require.Equal(t, int64(65), info.Size()) // 32 hex-encoded bytes and a newline
	if runtime.GOOS != "windows" {
		require.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	}
	require.ErrorIs(t, export("-o"), os.ErrExist)
}

func TestPrivateKeyFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "key")
	data := []byte("fixture\n")
	cwd, err := os.Getwd()
	require.NoError(t, err)
	relative, err := filepath.Rel(cwd, path)
	require.NoError(t, err)
	full, err := writePrivateKeyFile(relative, data)
	require.NoError(t, err)
	require.Equal(t, path, full)
	info, err := os.Stat(path)
	require.NoError(t, err)
	if runtime.GOOS != "windows" {
		require.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	}

	_, err = writePrivateKeyFile(path, []byte("replacement"))
	require.ErrorIs(t, err, os.ErrExist)
	if runtime.GOOS != "windows" {
		link := filepath.Join(dir, "link")
		require.NoError(t, os.Symlink(path, link))
		_, err = writePrivateKeyFile(link, []byte("replacement"))
		require.ErrorIs(t, err, os.ErrExist)
	}
	got, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, data, got)

	_, err = writePrivateKeyFile(filepath.Join(dir, "missing", "key"), data)
	require.ErrorIs(t, err, os.ErrNotExist)
}

type keyFileStub struct {
	*os.File
	writeErr, closeErr error
	closed             bool
}

func (f *keyFileStub) Write(p []byte) (int, error) {
	if f.writeErr != nil {
		return 0, f.writeErr
	}
	return len(p), nil
}

func (f *keyFileStub) Close() error {
	f.closed = true
	return errors.Join(f.closeErr, f.File.Close())
}

func TestKeyFileErrors(t *testing.T) {
	writeErr, closeErr := errors.New("write failure"), errors.New("close failure")
	for _, file := range []*keyFileStub{
		{writeErr: writeErr},
		{closeErr: closeErr},
		{writeErr: writeErr, closeErr: closeErr},
	} {
		path := filepath.Join(t.TempDir(), "key")
		var err error
		file.File, err = os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		require.NoError(t, err)
		err = writeKeyAndClose(file, []byte("fixture"))
		require.True(t, file.closed)
		_, retryErr := writePrivateKeyFile(path, []byte("retry"))
		require.NoError(t, retryErr)
		if file.writeErr != nil {
			require.ErrorIs(t, err, writeErr)
		}
		if file.closeErr != nil {
			require.ErrorIs(t, err, closeErr)
		}
	}
}

func TestFailedKeyWritePreservesReplacement(t *testing.T) {
	path := filepath.Join(t.TempDir(), "key")
	f, err := os.Create(path)
	require.NoError(t, err)
	require.NoError(t, os.Rename(path, path+".old"))
	require.NoError(t, os.WriteFile(path, []byte("replacement"), 0o600))
	failure := errors.New("write failed")
	err = writeKeyAndClose(&keyFileStub{File: f, writeErr: failure}, []byte("fixture"))
	require.ErrorIs(t, err, failure)
	got, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, "replacement", string(got))
}
