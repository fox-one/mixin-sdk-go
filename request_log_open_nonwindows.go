//go:build !windows

package mixin

import (
	"errors"
	"os"
)

func openAppendFile(path string) (*os.File, error) {
	// Open existing files without O_CREAT first so different users can append
	// to a 0666 log file even inside sticky directories (e.g. /tmp with Linux
	// fs.protected_regular enabled).
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	if err == nil {
		return f, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}

	// Create exclusively so only the creator applies Chmod(0666) to bypass umask.
	f, err = os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY|os.O_APPEND, 0o666)
	if err == nil {
		_ = f.Chmod(0o666)
		return f, nil
	}
	if errors.Is(err, os.ErrExist) {
		return os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	}
	return nil, err
}
