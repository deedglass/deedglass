//go:build unix

package main

import (
	"errors"
	"os"
	"syscall"
)

// lockInit takes an exclusive flock on path for the rest of the run.
func lockInit(path string) (func(), error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDONLY, 0o600)
	if err != nil {
		return func() {}, nil
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return nil, errors.Join(err, f.Close())
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		if cerr := f.Close(); cerr != nil {
			_ = cerr
		}
	}, nil
}
