// Copyright 2026 atframework

package main

import (
	"encoding/xml"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// samplePairRuns gives every combination of the single-pair matrix a rate that falls with the
// payload size, scaled by scale.
func samplePairRuns(scale float64) (runs []pairRun) {
	for i, c := range singlePairCombos() {
		for j, size := range pairSizes {
			qps := 1e6 * scale / float64(i+1) / float64(j+1)
			runs = append(runs, pairRun{combo: c, size: size, state: &steadyState{
				QPS: qps, BytesPerSec: qps * float64(size), Seconds: 12, CPUPercent: float64(100 + 10*j),
			}})
		}
	}
	return runs
}

// sampleMultiRuns gives every run of the multi-node matrix a rate that rises to 10 nodes and
// falls after.
func sampleMultiRuns() (runs []multiRun) {
	for i, c := range multinodeCombos() {
		for j, size := range multinodeSizes {
			for k, nodes := range []int{2, 10, 100, 1000} {
				qps := 1e6 / float64(i+1) / float64(j+1) * []float64{1, 1.5, 1.4, 1.3}[k]
				runs = append(runs, multiRun{nodes: nodes, combo: c, size: size, facts: multiFacts{Status: "OK", QPS: qps, ThroughputBps: qps * float64(size)}})
			}
		}
	}
	return runs
}

func TestLoadSummaryCSVs(t *testing.T) {
	dir := t.TempDir()
	pairs, multis := samplePairRuns(1), sampleMultiRuns()
	pairPath, multiPath := filepath.Join(dir, "summary.linux.csv"), filepath.Join(dir, "multi_summary.linux.csv")
	require.NoError(t, writePairCSV(pairPath, pairs))
	require.NoError(t, writeMultiCSV(multiPath, multis))

	loaded, err := loadPairCSV(pairPath)
	require.NoError(t, err)
	require.Len(t, loaded, len(pairs))
	for _, want := range pairs {
		got := findPair(loaded, want.combo, want.size)
		require.NotNil(t, got, "%v %d", want.combo, want.size)
		assert.InDelta(t, want.state.QPS, got.state.QPS, 0.5, "the CSV carries whole messages per second")
		assert.InDelta(t, want.state.BytesPerSec, got.state.BytesPerSec, 0.5)
		assert.InDelta(t, want.state.Seconds, got.state.Seconds, 1e-9)
	}

	loadedMulti, err := loadMultiCSV(multiPath)
	require.NoError(t, err)
	require.Len(t, loadedMulti, len(multis))
	for _, want := range multis {
		got := findMulti(loadedMulti, want.nodes, want.combo, want.size)
		require.NotNil(t, got, "%d %v %d", want.nodes, want.combo, want.size)
		assert.InDelta(t, want.facts.QPS, got.facts.QPS, 0.5, "the CSV carries whole messages per second")
		assert.InDelta(t, want.facts.ThroughputBps, got.facts.ThroughputBps, 0.06*unitMB, "the CSV carries one decimal of MB/s")
	}

	// A file without the columns is refused with the offending row named.
	broken := filepath.Join(dir, "broken.csv")
	require.NoError(t, os.WriteFile(broken, []byte("a,b\n1,2\n"), 0o644))
	_, err = loadPairCSV(broken)
	assert.ErrorContains(t, err, "broken.csv: row 2: payload_size")
}

func TestReportFromSummaryCSVs(t *testing.T) {
	dir, out := t.TempDir(), t.TempDir()
	pairs, multis := samplePairRuns(1), sampleMultiRuns()
	linux := filepath.Join(dir, "summary.linux.csv")
	single := filepath.Join(dir, "summary.single.csv")
	multi := filepath.Join(dir, "multi_summary.linux.csv")
	require.NoError(t, writePairCSV(linux, pairs))
	require.NoError(t, writePairCSV(single, samplePairRuns(0.9)))
	require.NoError(t, writeMultiCSV(multi, multis))

	code := runReportCommand([]string{"-out", out, "-pair-csv", linux + "=linux", "-pair-csv", single + "=single", "-multi-csv", multi + "=linux"})
	require.Equal(t, 0, code)

	// one chart per metric with every combination, the platforms, the comparison, and the
	// multi-node charts with QPS and throughput against the node count
	for _, name := range []string{
		"line-throughput-linux.svg", "line-qps-linux.svg", "line-throughput-single.svg",
		"line-throughput-platforms.svg", "line-qps-linux-vs-single.svg",
		"multinode-throughput-baseline.svg", "multinode-qps-combos-n1000.svg",
		"multinode-throughput-node-count.svg", "multinode-qps-node-count.svg",
	} {
		data, err := os.ReadFile(filepath.Join(out, name))
		require.NoError(t, err, name)
		var doc struct{ XMLName xml.Name }
		require.NoError(t, xml.Unmarshal(data, &doc), name)
		assert.Equal(t, "svg", doc.XMLName.Local, name)
	}
	// The comparison is one chart too: every line is named after its directory and the lines
	// of the second directory are dashed.
	data, err := os.ReadFile(filepath.Join(out, "line-qps-linux-vs-single.svg"))
	require.NoError(t, err)
	assert.Contains(t, string(data), ">aes-128-gcm（linux）</text>")
	assert.Contains(t, string(data), ">lz4 + aes-256-gcm（single）</text>")
	assert.Contains(t, string(data), `stroke-dasharray="7 4"`)
	assert.Contains(t, string(data), `<circle `, "a cipher without a line style of its own is told apart by its marker")
	data, err = os.ReadFile(filepath.Join(out, "multinode-qps-node-count.svg"))
	require.NoError(t, err)
	assert.Contains(t, string(data), "1.00M", "the panels show QPS as it is, on a logarithmic axis")
	assert.Contains(t, string(data), "snappy + chacha20-poly1305-ietf", "one legend names every combination")

	// The summaries and the tables are not written again, and the ratio against the fewest
	// nodes is gone.
	for _, name := range []string{"summary.linux.csv", "multi_summary.linux.csv", "pair_linux.md", "compare_linux_vs_single.md", "node-count-effect.svg"} {
		_, err := os.Stat(filepath.Join(out, name))
		assert.True(t, os.IsNotExist(err), "%s", name)
	}

	// A label used twice among the pair sources is refused, as is a comparison with an unknown
	// label; the same label may name a pair source and a multi-node source.
	assert.Equal(t, 0, runReportCommand([]string{"-out", out, "-pair-csv", linux + "=linux", "-multi-csv", multi + "=linux"}))
	assert.Equal(t, 2, runReportCommand([]string{"-out", out, "-pair-csv", linux + "=linux", "-pair-csv", single + "=linux"}))
	assert.Equal(t, 1, runReportCommand([]string{"-out", out, "-pair-csv", linux + "=linux", "-compare", "linux:missing"}))
	// The label of a CSV file is the middle of its name when none is given.
	sources, err := parseNamedDirs([]string{linux, multi, filepath.Join(dir, "x.csv")})
	require.NoError(t, err)
	assert.Equal(t, []string{"linux", "linux", "x"}, []string{sources[0].label, sources[1].label, sources[2].label})
}

func TestBinaryAxisTicks(t *testing.T) {
	// The range of the Linux throughput baseline: the ticks come out as round MB/s and GB/s.
	lo, hi := binaryLogRange(183.8e6, 2.276e9)
	ticks := axisTicks(lo, hi, true, true)
	labels := make([]string, len(ticks))
	for i, v := range ticks {
		labels[i] = fmtBytesPerSec(v)
	}
	assert.Equal(t, []string{"100.0 MB/s", "200.0 MB/s", "500.0 MB/s", "1.00 GB/s", "2.00 GB/s", "5.00 GB/s"}, labels)

	// A range of three powers of 1024 and more only takes every third value; a decimal axis is
	// as before.
	ticks = axisTicks(2*unitMB, 1024*1024*1024*unitMB, true, true)
	assert.Contains(t, ticks, 10.0*unitMB)
	assert.Contains(t, ticks, 100.0*unitMB)
	assert.NotContains(t, ticks, 2.0*unitMB)
	assert.NotContains(t, ticks, 5.0*unitMB)
	assert.Equal(t, []float64{1e8, 2e8, 5e8}, axisTicks(1e8, 5e8, true, false))

	// The column of a legend widens for a long name.
	long := "chacha20-poly1305-ietf + snappy"
	assert.Equal(t, 7*len(long)+36, legendColumnWidth([]svgSeries{{name: "linux"}, {name: long}}, 250))
	assert.Equal(t, 132, legendColumnWidth([]svgSeries{{name: "linux"}}, 132))
}
