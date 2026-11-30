// Copyright 2026 atframework
//
// CPU pinning and the file descriptor limit on platforms other than Linux: pinning is not
// available, and the descriptor limit is left alone.

//go:build !linux

package main

import "fmt"

func pinToCPUs(cpus []int) error {
	if len(cpus) == 0 {
		return nil
	}
	return fmt.Errorf("pinning to CPUs is only supported on Linux")
}

func raiseFileLimit() (uint64, error) {
	return 0, nil
}
