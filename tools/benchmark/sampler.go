// Copyright 2026 atframework
//
// Per-second sampling shared by the sender and the receiver roles. A sample covers the real
// time between two ticks, so a process that was too busy to run the ticker for a while still
// reports the right rate (msgs / interval) for that stretch.

package main

import (
	"fmt"
	"os"
	"runtime"
	"sync"
	"sync/atomic"
	"time"
)

// sample is one tick of a run. The field names are shared with the reports of the C++ tools;
// gc_count and heap_inuse_kb are additions of the Go tools.
type sample struct {
	Sec         int     `json:"sec"`
	Msgs        uint64  `json:"msgs"`
	Bytes       uint64  `json:"bytes"`
	CPUPercent  float64 `json:"cpu_percent"` // percent of one core: user + system of the whole process
	RSSKB       int64   `json:"rss_kb"`      // resident set size at the end of the tick
	PeakRSSKB   int64   `json:"peak_rss_kb"` // peak resident set size so far
	Interval    float64 `json:"interval"`    // real seconds the tick covers
	GCCount     uint32  `json:"gc_count"`    // completed GC cycles during the tick
	HeapInuseKB int64   `json:"heap_inuse_kb"`
	// Tail is set on a sample that overlaps the time after the first connection of the
	// senders closed: the receiver then drains what they left behind.
	Tail    bool      `json:"tail,omitempty"`
	endedAt time.Time // end of the tick, see markTailSamples; not serialized
}

// sampler records one sample per second until stop. msgs and bytes are read atomically, so the
// counters may be owned by another goroutine (the node loop). onSample, when set, runs on the
// sampler goroutine with every new sample.
type sampler struct {
	msgs, bytes *atomic.Uint64
	label       string // "recv" or "sent", for the progress line
	quiet       bool   // suppress the per-second progress line on stderr
	onSample    func(sample)

	stopCh   chan struct{}
	doneCh   chan struct{}
	interval time.Duration

	mu            sync.Mutex
	samples       []sample
	sec           int
	lastMsgs      uint64
	lastBytes     uint64
	lastCPU       float64
	lastGC        uint32
	intervalStart time.Time
}

func startSampler(msgs, bytes *atomic.Uint64, label string, quiet bool, onSample func(sample)) *sampler {
	s := &sampler{
		msgs:          msgs,
		bytes:         bytes,
		label:         label,
		quiet:         quiet,
		onSample:      onSample,
		stopCh:        make(chan struct{}),
		doneCh:        make(chan struct{}),
		interval:      time.Second,
		lastCPU:       readProcTimes().total(),
		intervalStart: time.Now(),
	}
	go s.loop()
	return s
}

func (s *sampler) loop() {
	defer close(s.doneCh)
	ticker := time.NewTicker(s.interval)
	defer ticker.Stop()
	for {
		select {
		case <-s.stopCh:
			return
		case <-ticker.C:
			s.tick()
		}
	}
}

// tick records the sample for the time since the previous one.
func (s *sampler) tick() {
	now := time.Now()
	interval := now.Sub(s.intervalStart).Seconds()
	times := readProcTimes()
	peak, currentRSS := readProcMemory()
	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)
	msgs, bytes := s.msgs.Load(), s.bytes.Load()

	s.sec++
	current := sample{endedAt: now,
		Sec:         s.sec,
		Msgs:        msgs - s.lastMsgs,
		Bytes:       bytes - s.lastBytes,
		CPUPercent:  percentOfCore(times.total()-s.lastCPU, interval),
		RSSKB:       int64(currentRSS >> 10),
		PeakRSSKB:   int64(peak >> 10),
		Interval:    interval,
		GCCount:     mem.NumGC - s.lastGC,
		HeapInuseKB: int64(mem.HeapInuse >> 10),
	}
	s.lastMsgs, s.lastBytes, s.lastCPU, s.lastGC = msgs, bytes, times.total(), mem.NumGC
	s.intervalStart = now

	s.mu.Lock()
	s.samples = append(s.samples, current)
	s.mu.Unlock()

	if !s.quiet {
		fmt.Fprintf(os.Stderr, "[%s %3ds] %d msgs, %d bytes, cpu=%.1f%%, peak_rss=%dKB, interval=%.2fs\n",
			s.label, current.Sec, current.Msgs, current.Bytes, current.CPUPercent, current.PeakRSSKB, current.Interval)
	}
	if s.onSample != nil {
		s.onSample(current)
	}
}

// stop ends the sampling and returns the samples recorded so far.
func (s *sampler) stop() []sample {
	close(s.stopCh)
	<-s.doneCh
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]sample(nil), s.samples...)
}

func percentOfCore(cpuSeconds, interval float64) float64 {
	if interval <= 0 {
		return 0
	}
	return cpuSeconds * 100 / interval
}
