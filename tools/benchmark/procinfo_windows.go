// Copyright 2026 atframework
//
// Process counters on Windows: GetProcessTimes for CPU time and K32GetProcessMemoryInfo for
// the working set. The syscall package has no wrapper for the latter, so it is loaded directly.

//go:build windows

package main

import (
	"syscall"
	"unsafe"
)

var (
	kernel32                     = syscall.NewLazyDLL("kernel32.dll")
	procGetProcessMemoryInfoProc = kernel32.NewProc("K32GetProcessMemoryInfo")
)

// processMemoryCounters mirrors PROCESS_MEMORY_COUNTERS_EX.
type processMemoryCounters struct {
	Size                       uint32
	PageFaultCount             uint32
	PeakWorkingSetSize         uintptr
	WorkingSetSize             uintptr
	QuotaPeakPagedPoolUsage    uintptr
	QuotaPagedPoolUsage        uintptr
	QuotaPeakNonPagedPoolUsage uintptr
	QuotaNonPagedPoolUsage     uintptr
	PagefileUsage              uintptr
	PeakPagefileUsage          uintptr
	PrivateUsage               uintptr
}

func readProcTimes() procTimes {
	handle, err := syscall.GetCurrentProcess()
	if err != nil {
		return procTimes{}
	}
	var creation, exit, kernel, user syscall.Filetime
	if err := syscall.GetProcessTimes(handle, &creation, &exit, &kernel, &user); err != nil {
		return procTimes{}
	}
	return procTimes{User: filetimeSeconds(user), System: filetimeSeconds(kernel)}
}

// filetimeSeconds converts a FILETIME, counted in 100 ns units, to seconds.
func filetimeSeconds(value syscall.Filetime) float64 {
	ticks := uint64(value.HighDateTime)<<32 | uint64(value.LowDateTime)
	return float64(ticks) / 1e7
}

// readProcMemory returns the peak and the current working set size in bytes.
func readProcMemory() (peak, current uint64) {
	handle, err := syscall.GetCurrentProcess()
	if err != nil {
		return 0, 0
	}
	counters := processMemoryCounters{Size: uint32(unsafe.Sizeof(processMemoryCounters{}))}
	ret, _, _ := procGetProcessMemoryInfoProc.Call(uintptr(handle), uintptr(unsafe.Pointer(&counters)), uintptr(counters.Size))
	if ret == 0 {
		return 0, 0
	}
	return uint64(counters.PeakWorkingSetSize), uint64(counters.WorkingSetSize)
}

// readProcPrivate returns the committed memory of the process that no other process shares
// (PrivateUsage), in bytes.
func readProcPrivate() uint64 {
	handle, err := syscall.GetCurrentProcess()
	if err != nil {
		return 0
	}
	counters := processMemoryCounters{Size: uint32(unsafe.Sizeof(processMemoryCounters{}))}
	ret, _, _ := procGetProcessMemoryInfoProc.Call(uintptr(handle), uintptr(unsafe.Pointer(&counters)), uintptr(counters.Size))
	if ret == 0 {
		return 0
	}
	return uint64(counters.PrivateUsage)
}
