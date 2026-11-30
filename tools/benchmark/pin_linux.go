// Copyright 2026 atframework
//
// CPU pinning and the file descriptor limit on Linux. The runners use them to keep the
// receiver of a benchmark away from the CPUs of its senders.

//go:build linux

package main

import (
	"fmt"
	"os"
	"strconv"
	"syscall"
	"unsafe"
)

// pinToCPUs restricts every thread of the process to the given CPUs; threads created later
// inherit the mask of their creator. An empty list leaves the process on every CPU.
func pinToCPUs(cpus []int) error {
	if len(cpus) == 0 {
		return nil
	}
	mask := make([]byte, affinityMaskBytes) // see maxPinCPU
	for _, cpu := range cpus {
		if cpu < 0 || cpu > maxPinCPU {
			return fmt.Errorf("cannot pin to CPU %d: only CPUs 0-%d are supported", cpu, maxPinCPU)
		}
		mask[cpu/8] |= 1 << (cpu % 8)
	}
	apply := func(pid int) error {
		// sched_setaffinity(pid, cpusetsize, mask): the size comes before the pointer.
		_, _, errno := syscall.Syscall(syscall.SYS_SCHED_SETAFFINITY, uintptr(pid), uintptr(len(mask)),
			uintptr(unsafe.Pointer(&mask[0])))
		if errno != 0 {
			return errno
		}
		return nil
	}
	if err := apply(0); err != nil {
		return fmt.Errorf("sched_setaffinity(cpus=%v): %w", cpus, err)
	}
	// The runtime may already own threads that were started before the mask was set.
	tasks, err := os.ReadDir("/proc/self/task")
	if err != nil {
		return nil
	}
	for _, task := range tasks {
		tid, err := strconv.Atoi(task.Name())
		if err != nil || tid <= 0 {
			continue
		}
		_ = apply(tid) // a thread may exit between listing and applying
	}
	return nil
}

// raiseFileLimit lifts the soft limit of open file descriptors up to the hard limit and returns
// the new limit. A receiver with N senders holds 2N sockets plus the ones of its own listeners.
func raiseFileLimit() (uint64, error) {
	var limit syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &limit); err != nil {
		return 0, err
	}
	if limit.Cur >= limit.Max {
		return limit.Cur, nil
	}
	limit.Cur = limit.Max
	if err := syscall.Setrlimit(syscall.RLIMIT_NOFILE, &limit); err != nil {
		return 0, err
	}
	return limit.Cur, nil
}
