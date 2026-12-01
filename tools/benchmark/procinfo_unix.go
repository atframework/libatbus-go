// Copyright 2026 atframework
//
// Process counters on Unix: getrusage for CPU time and peak RSS, /proc for the current RSS
// and the private memory.

//go:build unix

package main

import (
	"os"
	"runtime"
	"strconv"
	"strings"
	"syscall"
)

func readProcTimes() procTimes {
	var usage syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &usage); err != nil {
		return procTimes{}
	}
	return procTimes{
		User:   float64(usage.Utime.Nano()) / 1e9,
		System: float64(usage.Stime.Nano()) / 1e9,
	}
}

// readProcMemory returns the peak and the current resident set size in bytes. ru_maxrss counts
// kilobytes on Linux and bytes on the BSDs.
func readProcMemory() (peak, current uint64) {
	var usage syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &usage); err != nil {
		return 0, 0
	}
	peak = uint64(usage.Maxrss)
	if runtime.GOOS != "darwin" {
		peak *= 1024
	}
	if runtime.GOOS == "linux" {
		current = linuxResidentBytes()
	}
	if current == 0 {
		current = peak
	}
	return peak, current
}

// linuxResidentBytes reads the second field of /proc/self/statm: resident pages.
func linuxResidentBytes() uint64 {
	data, err := os.ReadFile("/proc/self/statm")
	if err != nil {
		return 0
	}
	fields := strings.Fields(string(data))
	if len(fields) < 2 {
		return 0
	}
	pages, err := strconv.ParseUint(fields[1], 10, 64)
	if err != nil {
		return 0
	}
	return pages * uint64(os.Getpagesize())
}

// readProcPrivate returns the memory the process does not share with any other, in bytes;
// 0 where it is not known. On Linux it is the private part of the resident set from
// smaps_rollup, which tells the memory of one of many equal processes apart from the pages
// they share.
func readProcPrivate() uint64 {
	if runtime.GOOS != "linux" {
		return 0
	}
	data, err := os.ReadFile("/proc/self/smaps_rollup")
	if err != nil {
		return 0
	}
	var total uint64
	for _, line := range strings.Split(string(data), "\n") {
		if !strings.HasPrefix(line, "Private_") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		kb, err := strconv.ParseUint(fields[1], 10, 64)
		if err != nil {
			continue
		}
		total += kb * 1024
	}
	return total
}
