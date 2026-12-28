// Package secrets stores local credentials using operating-system protection.
package secrets

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
)

var fileHeader = []byte("MUSE-LOCAL-SECRET-1\n")

func ReadFile(path string) ([]byte, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if !bytes.HasPrefix(b, fileHeader) {
		return nil, errors.New("unrecognized credential file format")
	}
	return unprotect(b[len(fileHeader):])
}

func WriteFile(path string, data []byte) error {
	b, err := protect(data)
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".secret-*")
	if err != nil {
		return err
	}
	name := f.Name()
	defer os.Remove(name)
	if err = f.Chmod(0600); err == nil {
		_, err = f.Write(append(append([]byte{}, fileHeader...), b...))
	}
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(name, path)
}

func RemoveFile(path string) error {
	err := os.Remove(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}
