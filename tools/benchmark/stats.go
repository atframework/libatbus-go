// Copyright 2026 atframework
//
// Steady-state statistics of a run, ported from the summarizing scripts of the C++ tools. A
// run is rated on its receiver samples only; every sample covers the real time "interval".

package main

import (
	"sort"
	"time"
)

const (
	steadyWarmupSec = 2.0
	// steadyWarmupSlack absorbs the jitter of a tick that ends right at the warm-up boundary.
	steadyWarmupSlack   = 0.1
	minRatedIntervalSec = 0.2
	// minRateFraction is the single-pair rule: samples below 20% of the peak rate are idle or
	// partial (the second before the receiver exits) and are not rated.
	minRateFraction = 0.2
	// plateauRateFraction is the multi-node rule: the samples that reached 80% of the peak
	// rate form the plateau.
	plateauRateFraction = 0.8
	// minPlateauSec is the rated plateau time a multi-node run needs to count as valid.
	minPlateauSec = 3.0
	// plateauSlack absorbs the rounding of the sample intervals: three one-second samples cover
	// 2.9999s as well as 3.0001s.
	plateauSlack = 0.01
)

// rateSample is a sample reduced to rates.
type rateSample struct {
	rate        float64 // messages per second
	bytesPerSec float64
	cpu         float64 // percent of one core
	interval    float64 // seconds covered
	gcCycles    float64
}

// steadyState is the rating of the kept samples of a run: duration-weighted medians for the
// rates, a weighted mean for the CPU.
type steadyState struct {
	Samples        int
	Seconds        float64
	QPS            float64
	BytesPerSec    float64
	CPUPercent     float64
	GCCyclesPerSec float64
	PeakQPS        float64
	MaxIntervalSec float64
	// StallSeconds is the rated time after the first plateau sample in which the rate fell below
	// 20% of the peak, see stallSeconds; multi-node runs only.
	StallSeconds float64
}

// ratedSamples drops the samples that end within the warm-up window and the partial ones.
func ratedSamples(samples []sample, warmupSec float64) []rateSample {
	var rated []rateSample
	var end float64
	for _, s := range samples {
		interval := s.Interval
		if interval <= 0 {
			interval = 1
		}
		end += interval
		if s.Tail || end <= warmupSec+steadyWarmupSlack || interval < minRatedIntervalSec {
			continue
		}
		rated = append(rated, rateSample{
			rate:        float64(s.Msgs) / interval,
			bytesPerSec: float64(s.Bytes) / interval,
			cpu:         s.CPUPercent,
			interval:    interval,
			gcCycles:    float64(s.GCCount),
		})
	}
	return rated
}

// steady rates a single-pair run: the samples after the warm-up that are neither idle nor
// partial. It returns nil when nothing is left.
func steady(samples []sample) *steadyState {
	return summarizeRated(keepNearPeak(ratedSamples(samples, steadyWarmupSec), minRateFraction))
}

// plateau rates a multi-node run: the samples after the warm-up that reached 80% of the peak
// rate. Its window also covers the wait before the senders start, and StallSeconds tells how
// long the rate collapsed after the plateau began, see stallSeconds. It returns nil when
// nothing is left.
func plateau(samples []sample, warmupSec float64) *steadyState {
	rated := ratedSamples(samples, warmupSec)
	state := summarizeRated(keepNearPeak(rated, plateauRateFraction))
	if state != nil {
		state.StallSeconds = stallSeconds(rated, state.PeakQPS)
	}
	return state
}

// stallSeconds is the rated time after the first plateau sample in which the rate fell below
// minRateFraction of the peak. The samples before the first plateau sample are the start-up of
// the run (the senders ramp up, the socket buffers fill) and not a stall. A collapse later on
// means the pipeline stopped delivering while the senders were still sending: with a thousand
// CPU-starved zstd or zlib senders the receiver sat idle for seconds and only got the backlog
// after they quit. Such a run does not describe a steady state.
func stallSeconds(rated []rateSample, peak float64) float64 {
	var seconds float64
	reached := false
	for _, s := range rated {
		if !reached {
			reached = s.rate >= plateauRateFraction*peak
			continue
		}
		if s.rate < minRateFraction*peak {
			seconds += s.interval
		}
	}
	return seconds
}

// keepNearPeak keeps the samples whose rate reached fraction of the peak rate.
func keepNearPeak(rated []rateSample, fraction float64) []rateSample {
	peak := 0.0
	for _, s := range rated {
		peak = max(peak, s.rate)
	}
	if peak <= 0 {
		return nil
	}
	kept := make([]rateSample, 0, len(rated))
	for _, s := range rated {
		if s.rate >= fraction*peak {
			kept = append(kept, s)
		}
	}
	return kept
}

func summarizeRated(kept []rateSample) *steadyState {
	if len(kept) == 0 {
		return nil
	}
	values := make([]float64, len(kept))
	weights := make([]float64, len(kept))
	state := &steadyState{Samples: len(kept)}
	var cpuTime, gcCycles float64
	for i, s := range kept {
		weights[i] = s.interval
		values[i] = s.rate
		state.Seconds += s.interval
		cpuTime += s.cpu * s.interval
		gcCycles += s.gcCycles
		state.PeakQPS = max(state.PeakQPS, s.rate)
		state.MaxIntervalSec = max(state.MaxIntervalSec, s.interval)
	}
	state.QPS = weightedMedian(values, weights)
	for i, s := range kept {
		values[i] = s.bytesPerSec
	}
	state.BytesPerSec = weightedMedian(values, weights)
	if state.Seconds > 0 {
		state.CPUPercent = cpuTime / state.Seconds
		state.GCCyclesPerSec = gcCycles / state.Seconds
	}
	return state
}

// weightedMedian is the value in the middle of the samples when they are ordered by value and
// counted with their weight; the mean of the two middle values when the weights split evenly.
func weightedMedian(values, weights []float64) float64 {
	if len(values) == 0 || len(values) != len(weights) {
		return 0
	}
	order := make([]int, len(values))
	for i := range order {
		order[i] = i
	}
	sort.Slice(order, func(a, b int) bool { return values[order[a]] < values[order[b]] })

	total := 0.0
	for _, w := range weights {
		total += w
	}
	if total <= 0 {
		return 0
	}
	accumulated := 0.0
	for rank, index := range order {
		accumulated += weights[index]
		if 2*accumulated < total {
			continue
		}
		if 2*accumulated == total && rank+1 < len(order) {
			return (values[index] + values[order[rank+1]]) / 2
		}
		return values[index]
	}
	return values[order[len(order)-1]]
}

// markTailSamples flags the samples that overlap the time after the first connection of the
// senders closed. The receiver then only drains what the senders left behind, and that goes
// faster than the steady state: once they are gone it has every CPU to itself and no new
// data arrives. A sample of that stretch is the highest of the run, and with the peak taken
// from it the plateau rule discards every real sample.
func markTailSamples(samples []sample, tailStart time.Time) {
	if tailStart.IsZero() {
		return
	}
	for i := range samples {
		if !samples[i].endedAt.Before(tailStart) {
			samples[i].Tail = true
		}
	}
}
