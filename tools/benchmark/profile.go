// Copyright 2026 atframework
//
// Optional pprof profiles of a role, for looking into a single run.

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"runtime/pprof"
	"time"
)

var profileFile *os.File

// startProfiles begins CPU profiling when a file is given.
func startProfiles(cpuProfile string) error {
	if cpuProfile == "" {
		return nil
	}
	file, err := os.Create(cpuProfile)
	if err != nil {
		return fmt.Errorf("create the CPU profile %s: %w", cpuProfile, err)
	}
	if err := pprof.StartCPUProfile(file); err != nil {
		file.Close()
		return fmt.Errorf("start the CPU profile: %w", err)
	}
	profileFile = file
	return nil
}

// stopProfiles ends CPU profiling and writes the heap profile when a file is given.
func stopProfiles(memProfile string) error {
	if profileFile != nil {
		pprof.StopCPUProfile()
		profileFile.Close()
		profileFile = nil
	}
	if memProfile == "" {
		return nil
	}
	file, err := os.Create(memProfile)
	if err != nil {
		return fmt.Errorf("create the heap profile %s: %w", memProfile, err)
	}
	defer file.Close()
	runtime.GC()
	if err := pprof.WriteHeapProfile(file); err != nil {
		return fmt.Errorf("write the heap profile: %w", err)
	}
	return nil
}

// heapProfileSeries writes the heap profile of the process to <dir>/heap-<sec>.pprof at every
// multiple of the interval, so that the objects alive at several moments of a run can be put
// next to each other: a live heap that grows from one profile to the next is a leak, one that
// stays the same is a heap that is merely large. Every profile follows a collection it forces
// itself, so it shows the live heap of that moment.
type heapProfileSeries struct {
	dir      string
	every    int // seconds between two profiles
	failures int
}

// newHeapProfileSeries prepares the directory; without one there is nothing to write.
func newHeapProfileSeries(dir string, every time.Duration) (*heapProfileSeries, error) {
	if dir == "" {
		return nil, nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("create the heap profile directory %s: %w", dir, err)
	}
	return &heapProfileSeries{dir: dir, every: max(int(every/time.Second), 1)}, nil
}

// write records the profile of the second sec when it is time for one.
func (h *heapProfileSeries) write(sec int) {
	if h == nil || sec == 0 || sec%h.every != 0 {
		return
	}
	// The profile follows a collection this very moment, so that it is the live heap now: the
	// heap of a process that has gone idle would otherwise keep the figure of its last traffic.
	runtime.GC()
	file, err := os.Create(filepath.Join(h.dir, fmt.Sprintf("heap-%03d.pprof", sec)))
	if err == nil {
		err = pprof.Lookup("heap").WriteTo(file, 0)
		file.Close()
	}
	if err != nil && h.failures < 3 {
		h.failures++
		fmt.Fprintf(os.Stderr, "[heap profile] %v\n", err)
	}
}
