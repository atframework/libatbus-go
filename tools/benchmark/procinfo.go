// Copyright 2026 atframework
//
// Process resource counters behind the per-second samples: CPU time, resident memory and the
// private memory of the process.

package main

// procTimes is the CPU time of the calling process in seconds.
type procTimes struct {
	User   float64
	System float64
}

func (t procTimes) total() float64 {
	return t.User + t.System
}
