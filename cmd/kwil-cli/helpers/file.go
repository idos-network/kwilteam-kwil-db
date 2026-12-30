package helpers

import (
	"io"
	"os"
	"path/filepath"
	"strings"
)

const (
	PrivateFileMode   os.FileMode = 0o600
	privateFolderMode os.FileMode = 0o700
	groupAndOtherBits os.FileMode = 0o077
)

func ExpandPath(path string) (string, error) {
	if strings.HasPrefix(path, "~") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		path = filepath.Join(home, path[2:])
	}
	return filepath.Abs(path)
}

func ReadOrCreateFile(path string) ([]byte, error) {
	file, err := CreateOrOpenFile(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()

	data, err := io.ReadAll(file)
	if err != nil {
		return nil, err
	}

	return data, nil
}

func CreateOrOpenFile(path string) (*os.File, error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, privateFolderMode); err != nil {
		return nil, err
	}

	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, PrivateFileMode)
	if err != nil {
		return nil, err
	}

	if err := makePrivate(file); err != nil {
		file.Close()
		return nil, err
	}

	return file, nil
}

// makePrivate is needed because opening an existing file doesn't change its mode.
func makePrivate(file *os.File) error {
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if info.Mode().Perm()&groupAndOtherBits == 0 {
		return nil
	}
	return file.Chmod(PrivateFileMode)
}
