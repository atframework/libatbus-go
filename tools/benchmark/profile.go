// Copyright 2026 atframework
//
// Optional pprof profiles of a role, for looking into a single run.

package main

import (
	"fmt"
	"os"
	"runtime"
	"runtime/pprof"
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
