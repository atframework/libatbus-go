// Copyright 2026 atframework

package main

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// writeRecordedRun writes the receiver report and the facts of a run recorded earlier; every
// sample covers a little less than a second, as the real sampler does.
func writeRecordedRun(t *testing.T, root, name, status, note string, rates ...float64) {
	t.Helper()
	dir := runDirPath(root, name)
	require.NoError(t, removeStale(dir))
	samples := sampleSeries(rates...)
	var total uint64
	for i := range samples {
		samples[i].Interval = 0.99998
		total += samples[i].Msgs
	}
	require.NoError(t, writeJSONFile(filepath.Join(dir, "recv.json"), benchReport{
		Role:    "recv",
		Totals:  totalsInfo{Msgs: total, ElapsedSec: float64(len(rates))},
		Samples: samples,
	}))
	require.NoError(t, writeJSONFile(filepath.Join(dir, "facts.json"), multiFacts{
		Kind: "multinode", Name: name, Status: status, Note: note, QPS: 1,
	}))
}

func readFacts(t *testing.T, root, name string) multiFacts {
	t.Helper()
	var facts multiFacts
	require.NoError(t, readJSONFile(filepath.Join(runDirPath(root, name), "facts.json"), &facts))
	return facts
}

func TestRerateAppliesTheCurrentRules(t *testing.T) {
	root := t.TempDir()
	// Three samples of 2.9999s are a plateau of three seconds.
	writeRecordedRun(t, root, "n1000__none__none__1024", "FAIL", "the plateau lasts 3.0s", 0, 0, 500000, 500000, 500000)
	// Two samples are not.
	writeRecordedRun(t, root, "n1000__none__lz4__8192", "FAIL", "the plateau lasts 2.0s", 0, 0, 100000, 150000, 150000)
	// A receiver that stalled after its plateau does not count any more.
	writeRecordedRun(t, root, "n1000__none__zstd__1024", "OK", "", 0, 0, 60000, 60000, 60000, 60000, 0, 0)
	// The memory guard is not a rule of the rating: the run stays excluded, and gets its rates.
	writeRecordedRun(t, root, "n1000__none__zstd__307200", "FAIL", "the senders brought the available memory below 2048MB",
		0, 0, 5000, 5000, 5000)

	r := multiRunner{warmupSec: steadyWarmupSec}
	r.outDir = root
	require.NoError(t, r.rerate())

	facts := readFacts(t, root, "n1000__none__none__1024")
	assert.Equal(t, "OK", facts.Status)
	assert.Empty(t, facts.Note)
	assert.InDelta(t, 500000/0.99998, facts.QPS, 1e-6, "the rates are computed again")
	assert.InDelta(t, 3*0.99998, facts.PlateauSec, 1e-9)

	facts = readFacts(t, root, "n1000__none__lz4__8192")
	assert.Equal(t, "FAIL", facts.Status)
	assert.Equal(t, "the plateau lasts 2.0s", facts.Note)

	facts = readFacts(t, root, "n1000__none__zstd__1024")
	assert.Equal(t, "FAIL", facts.Status)
	assert.Equal(t, "the receiver stalled for 2.0s", facts.Note)
	assert.InDelta(t, 2*0.99998, facts.RecvStallSec, 1e-9)

	facts = readFacts(t, root, "n1000__none__zstd__307200")
	assert.Equal(t, "FAIL", facts.Status)
	assert.Equal(t, "the senders brought the available memory below 2048MB", facts.Note)
	assert.InDelta(t, 5000/0.99998, facts.QPS, 1e-6)
}

func TestRerateNeedsAResultDirectory(t *testing.T) {
	r := multiRunner{warmupSec: steadyWarmupSec, outDir: filepath.Join(t.TempDir(), "missing")}
	assert.Error(t, r.rerate())
}
