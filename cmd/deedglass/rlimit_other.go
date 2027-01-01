//go:build !unix

package main

func openFilesLimit() (uint64, bool, error) { return 0, false, nil }
