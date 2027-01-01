//go:build windows

package mixin

import (
	"errors"
	"os"

	"golang.org/x/sys/windows"
)

func openAppendFile(path string) (*os.File, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}

	// FILE_APPEND_DATA without FILE_WRITE_DATA preserves atomic append semantics.
	// FILE_READ_DATA enables LockFileEx and FILE_READ_ATTRIBUTES enables f.Stat/SameFile.
	// FILE_SHARE_DELETE allows external log rotation (rename/delete) while open.
	const access = windows.FILE_APPEND_DATA |
		windows.FILE_READ_DATA |
		windows.FILE_READ_ATTRIBUTES |
		windows.FILE_WRITE_ATTRIBUTES |
		windows.FILE_WRITE_EA |
		windows.STANDARD_RIGHTS_WRITE |
		windows.SYNCHRONIZE
	const shareMode = windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE | windows.FILE_SHARE_DELETE

	h, err := windows.CreateFile(
		p,
		access,
		shareMode,
		nil,
		windows.OPEN_ALWAYS,
		windows.FILE_ATTRIBUTE_NORMAL,
		0,
	)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}

	return os.NewFile(uintptr(h), path), nil
}

func tryLockFile(f *os.File) error {
	var ol windows.Overlapped
	err := windows.LockFileEx(
		windows.Handle(f.Fd()),
		windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY,
		0,
		^uint32(0),
		^uint32(0),
		&ol,
	)
	if errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
		return errFileLockBusy
	}
	return err
}

func unlockFile(f *os.File) error {
	var ol windows.Overlapped
	return windows.UnlockFileEx(
		windows.Handle(f.Fd()),
		0,
		^uint32(0),
		^uint32(0),
		&ol,
	)
}
