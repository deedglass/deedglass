//go:build unix

package main

import "syscall"

// openFilesLimit returns the process soft open-file limit (RLIMIT_NOFILE).
func openFilesLimit() (uint64, bool, error) {
	var rl syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &rl); err != nil {
		return 0, false, err
	}
	return rl.Cur, true, nil
}
