//go:build !darwin && !dragonfly && !freebsd && !linux && !netbsd && !openbsd && !windows

package mixin

import "os"

func tryLockFile(*os.File) error {
	return nil
}

func unlockFile(*os.File) error {
	return nil
}
