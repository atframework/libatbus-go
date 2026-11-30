// Copyright 2026 atframework

package main

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func sampleSeries(rates ...float64) []sample {
	// One sample per second; the first two seconds are the warm-up.
	samples := make([]sample, 0, len(rates))
	for sec, rate := range rates {
		samples = append(samples, sample{Sec: sec + 1, Msgs: uint64(rate), Bytes: uint64(rate) * 1024, Interval: 1})
	}
	return samples
}

func TestWeightedMedian(t *testing.T) {
	assert.Equal(t, 3.0, weightedMedian([]float64{5, 1, 3}, []float64{1, 1, 1}), "odd count: the middle value")
	assert.Equal(t, 2.5, weightedMedian([]float64{1, 2, 3, 4}, []float64{1, 1, 1, 1}), "even count: the mean of the middle two")
	assert.Equal(t, 10.0, weightedMedian([]float64{1, 10}, []float64{1, 3}), "weighted towards the longer sample")
	assert.Equal(t, 1.0, weightedMedian([]float64{1, 10}, []float64{3, 1}))
	assert.Equal(t, 0.0, weightedMedian(nil, nil))
	assert.Equal(t, 0.0, weightedMedian([]float64{1}, []float64{0}), "nothing weighs anything")
}

func TestSteadyDropsWarmupAndPartialSamples(t *testing.T) {
	// 15 seconds: two warm-up, a second before the traffic starts, the plateau, and the
	// partial second before the receiver exits.
	state := steady(sampleSeries(0, 100, 0, 1000, 1000, 1000, 1000, 1000, 1000, 1000, 1000, 1000, 1000, 1000, 150))
	require.NotNil(t, state)
	assert.Equal(t, 1000.0, state.QPS)
	assert.Equal(t, 1000.0*1024, state.BytesPerSec)
	assert.Equal(t, 11, state.Samples, "warm-up, idle and partial samples are not rated")
	assert.InDelta(t, 11.0, state.Seconds, 1e-9)
	assert.Equal(t, 1000.0, state.PeakQPS)
}

func TestSteadyNeedsTraffic(t *testing.T) {
	assert.Nil(t, steady(nil))
	assert.Nil(t, steady(sampleSeries(0, 0, 0, 0)), "idle throughout")
}

func TestPlateauKeepsSamplesNearThePeak(t *testing.T) {
	// The ramp-up to the plateau and the fall at the end stay out of the rating.
	state := plateau(sampleSeries(0, 0, 300, 900, 1000, 1000, 1000, 950, 400, 0), steadyWarmupSec)
	require.NotNil(t, state)
	assert.Equal(t, 5, state.Samples, "only the samples at 80% of the peak or above")
	assert.InDelta(t, 1000.0, state.QPS, 1e-9, "weighted median of 900, 1000, 1000, 1000 and 950")
}

func TestRatedSamplesUseTheRealInterval(t *testing.T) {
	// A sample that covers two seconds because the process was busy counts with its length,
	// and a sample shorter than 0.2 s is not rated at all.
	samples := []sample{
		{Sec: 1, Msgs: 500, Interval: 1},  // ends at 1.0 s: warm-up
		{Sec: 2, Msgs: 500, Interval: 1},  // ends at 2.0 s: warm-up
		{Sec: 3, Msgs: 4000, Interval: 2}, // ends at 4.0 s: 2000 msg/s over two seconds
		{Sec: 4, Msgs: 100, Interval: 0.1},
	}
	rated := ratedSamples(samples, steadyWarmupSec)
	require.Len(t, rated, 1)
	assert.Equal(t, 2000.0, rated[0].rate)
	assert.Equal(t, 2.0, rated[0].interval)
}

func TestRatedSamplesSkipTheTail(t *testing.T) {
	// Steady at 51K; after the senders left, the receiver drained their backlog at 65K.
	// With that sample rated it would be the peak and 80% of it would be above every other.
	base := time.Unix(1000, 0)
	samples := sampleSeries(0, 0, 51000, 51000, 51000, 51000, 51000, 51000, 51000, 51000, 65205)
	for i := range samples {
		samples[i].endedAt = base.Add(time.Duration(i+1) * time.Second)
	}
	markTailSamples(samples, base.Add(10*time.Second+100*time.Millisecond))
	assert.False(t, samples[9].Tail, "the sample that ended before the first close still counts")
	assert.True(t, samples[10].Tail, "the sample that overlaps the close is the tail")

	state := plateau(samples, steadyWarmupSec)
	require.NotNil(t, state)
	assert.InDelta(t, 8.0, state.Seconds, 1e-9)
	assert.Equal(t, 51000.0, state.PeakQPS)

	// Without the marker only the tail itself reaches 80% of the peak: a plateau of one second.
	for i := range samples {
		samples[i].Tail = false
	}
	state = plateau(samples, steadyWarmupSec)
	require.NotNil(t, state)
	assert.Equal(t, 1, state.Samples)
}

func TestMarkTailSamplesWithoutAClose(t *testing.T) {
	samples := sampleSeries(1, 2, 3)
	markTailSamples(samples, time.Time{})
	for _, s := range samples {
		assert.False(t, s.Tail)
	}
}

func TestPlateauAcceptsThreeSamplesAtTheLimit(t *testing.T) {
	// Three samples that each cover a little less than a second are a plateau of three seconds.
	samples := sampleSeries(0, 0, 500, 500, 500, 390, 390, 390, 390, 390)
	for i := range samples {
		samples[i].Interval = 0.99998
	}
	state := plateau(samples, steadyWarmupSec)
	require.NotNil(t, state)
	assert.Equal(t, 3, state.Samples)
	assert.GreaterOrEqual(t, state.Seconds, minPlateauSec-plateauSlack)
	assert.Less(t, state.Seconds, minPlateauSec, "the sum of the intervals stays below the limit")
}

func TestPlateauMeasuresTheStall(t *testing.T) {
	// A dip while the senders ramp up is the start-up of the run, not a stall.
	startup := plateau(sampleSeries(0, 0, 150, 1000, 1000, 1000, 1000, 1000, 1000), steadyWarmupSec)
	require.NotNil(t, startup)
	assert.Zero(t, startup.StallSeconds)

	// The collapse after the plateau is: the receiver sat idle for three seconds.
	stalled := plateau(sampleSeries(0, 0, 1000, 1000, 1000, 1000, 100, 0, 0), steadyWarmupSec)
	require.NotNil(t, stalled)
	assert.InDelta(t, 3.0, stalled.StallSeconds, 1e-9)
	assert.Equal(t, 4, stalled.Samples, "the stalled samples are not part of the plateau either")
}

func TestKeepRunNotesDropsTheRuleReasons(t *testing.T) {
	note := "the senders brought the available memory below 2048MB; the receiver exited with 2; the plateau lasts 3.0s"
	assert.Equal(t, []string{"the senders brought the available memory below 2048MB"}, keepRunNotes(note))
	assert.Empty(t, keepRunNotes(""))
}
