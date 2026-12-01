// Copyright 2026 atframework
//
// The charts of the report: throughput and QPS against the payload size for the single-pair
// runs, the same for a comparison of two directories, and the multi-node runs against the node
// count.

package main

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

const (
	chartWidth  = 900
	chartHeight = 460
	// bigChartWidth and bigChartHeight are the size of a chart that holds every combination of
	// a matrix in one plot.
	bigChartWidth  = 1300
	bigChartHeight = 780
	// nodeCellWidth and nodeCellHeight are the cell of the charts against the node count: a
	// panel per payload size with the lines of every combination.
	nodeCellWidth  = 690
	nodeCellHeight = 440
)

// metric names a value of a run and how the axis of a chart prints it.
type metric struct {
	name   string // "吞吐量" or "QPS", for file names and titles
	file   string // "throughput" or "qps"
	binary bool   // the value counts bytes and the axis takes binary ticks
	format func(float64) string
	pair   func(*pairRun) float64
	multi  func(*multiRun) float64
}

var throughputMetric = metric{
	name:   "吞吐量",
	file:   "throughput",
	binary: true,
	format: fmtBytesPerSec,
	pair:   func(run *pairRun) float64 { return run.state.BytesPerSec },
	multi:  func(run *multiRun) float64 { return run.facts.ThroughputBps },
}

var qpsMetric = metric{
	name:   "QPS",
	file:   "qps",
	format: fmtQps,
	pair:   func(run *pairRun) float64 { return run.state.QPS },
	multi:  func(run *multiRun) float64 { return run.facts.QPS },
}

var pairMetrics = []metric{throughputMetric, qpsMetric}

// sizeAxis is the chart of a metric over the payload sizes, with the axis the metric needs.
func (m metric) sizeAxis(title string, ticks []float64, labels []string, series []svgSeries) svgChart {
	return svgChart{
		title: title, xLabel: "包长", xTicks: ticks, xLabels: labels,
		yLabel: m.name, yFormat: m.format, yLog: true, yBinary: m.binary, series: series,
	}
}

// writeChart writes one standalone chart of the given size in pixels.
func writeChart(path, title string, chart svgChart, width, height int) error {
	file, err := os.Create(path)
	if err != nil {
		return err
	}
	if err := writeSVGChart(file, chart, width, height); err != nil {
		file.Close()
		return fmt.Errorf("%s: %w", path, err)
	}
	if err := file.Close(); err != nil {
		return err
	}
	fmt.Printf("    %s\n", filepath.Base(path))
	return nil
}

// writeChartGridLegend writes a titled grid of charts with one legend for all of them.
func writeChartGridLegend(path, title string, charts []svgChart, cols, cellWidth, cellHeight int, legend []svgSeries) error {
	if len(charts) == 0 {
		return nil
	}
	file, err := os.Create(path)
	if err != nil {
		return err
	}
	if err := writeSVGGridLegend(file, title, charts, cols, cellWidth, cellHeight, legend); err != nil {
		file.Close()
		return fmt.Errorf("%s: %w", path, err)
	}
	if err := file.Close(); err != nil {
		return err
	}
	fmt.Printf("    %s\n", filepath.Base(path))
	return nil
}

// countTicks is the horizontal axis of the charts against the node count: a tick per count,
// labelled with the plain number.
func countTicks(counts []int) (ticks []float64, labels []string) {
	for _, n := range counts {
		ticks = append(ticks, float64(n))
	}
	return ticks, intLabels(counts)
}

func sizeTicks(sizes []int) (ticks []float64, labels []string) {
	for _, size := range sizes {
		ticks = append(ticks, float64(size))
		labels = append(labels, fmtSize(size))
	}
	return ticks, labels
}

// seriesOfPair builds the line of one combination over the payload sizes; a size the
// combination was not run at leaves a gap.
func seriesOfPair(runs []pairRun, c combo, sizes []int, m metric) svgSeries {
	color, dash, marker := seriesOf(c)
	s := svgSeries{name: c.label(), color: color, dash: dash, marker: marker}
	for _, size := range sizes {
		s.x = append(s.x, float64(size))
		run := findPair(runs, c, size)
		if run == nil {
			s.y = append(s.y, math.NaN())
			continue
		}
		s.y = append(s.y, m.pair(run))
	}
	return s
}

// seriesOfMulti builds the line of one combination and payload size over the node counts; a
// count the combination was not rated at leaves a gap.
func seriesOfMulti(runs []multiRun, c combo, size int, nodes []int, m metric) svgSeries {
	color, dash, marker := seriesOf(c)
	s := svgSeries{name: c.label(), color: color, dash: dash, marker: marker}
	for _, n := range nodes {
		s.x = append(s.x, float64(n))
		if run := findMulti(runs, n, c, size); run != nil && m.multi(run) > 0 {
			s.y = append(s.y, m.multi(run))
		} else {
			s.y = append(s.y, math.NaN())
		}
	}
	return s
}

// hasPoints tells whether a line has at least one value to draw.
func hasPoints(s svgSeries) bool {
	for _, y := range s.y {
		if !math.IsNaN(y) {
			return true
		}
	}
	return false
}

// drawPairCharts draws every combination of a pair directory in one chart per metric, so that
// the algorithms can be read off the same axes: the color tells the compression, the line and
// the marker the cipher.
func drawPairCharts(outDir, label string, runs []pairRun) error {
	sizes := sizesOfPair(runs)
	combos := combosOfPair(runs)
	if len(sizes) < 2 || len(combos) < 2 {
		return nil
	}
	ticks, tickLabels := sizeTicks(sizes)
	for _, m := range pairMetrics {
		var series []svgSeries
		for _, c := range combos {
			series = append(series, seriesOfPair(runs, c, sizes, m))
		}
		if err := writeChart(filepath.Join(outDir, fmt.Sprintf("line-%s-%s.svg", m.file, label)),
			fmt.Sprintf("%s 单节点对基线：各加密与压缩组合的%s（1 发 1 收）", label, m.name),
			m.sizeAxis(fmt.Sprintf("%s 单节点对基线：各加密与压缩组合的%s", label, m.name), ticks, tickLabels, series),
			bigChartWidth, bigChartHeight); err != nil {
			return err
		}
	}
	return nil
}

// comparisonDash is the line of the second directory of a comparison; the first one keeps a
// solid line.
const comparisonDash = "7 4"

// drawComparisonCharts draws the combinations two pair directories share in one chart per
// metric, so that the settings can be read off the same axes. A combination keeps the color of
// its compression and the marker of its cipher; the line tells the directory.
func drawComparisonCharts(outDir, beforeLabel, afterLabel string, before, after []pairRun) error {
	var sizes []int
	var shared []combo
	for _, run := range before {
		if findPair(after, run.combo, run.size) == nil {
			continue
		}
		if !slices.Contains(sizes, run.size) {
			sizes = append(sizes, run.size)
		}
		if !slices.Contains(shared, run.combo) {
			shared = append(shared, run.combo)
		}
	}
	slices.Sort(sizes)
	if len(shared) == 0 {
		return nil
	}
	ticks, tickLabels := sizeTicks(sizes)
	for _, m := range pairMetrics {
		var series []svgSeries
		for _, c := range shared {
			// The two lines of a combination follow each other, so the legend pairs them up.
			series = append(series,
				comparisonSeries(beforeLabel, "", seriesOfPair(before, c, sizes, m)),
				comparisonSeries(afterLabel, comparisonDash, seriesOfPair(after, c, sizes, m)))
		}
		if err := writeChart(filepath.Join(outDir, fmt.Sprintf("line-%s-%s-vs-%s.svg", m.file, beforeLabel, afterLabel)),
			fmt.Sprintf("%s 与 %s 的单节点对基线%s对比（各加密与压缩组合）", beforeLabel, afterLabel, m.name),
			svgChart{
				title: fmt.Sprintf("%s 与 %s 的单节点对基线%s对比", beforeLabel, afterLabel, m.name), xLabel: "包长",
				xTicks: ticks, xLabels: tickLabels, yLabel: m.name, yFormat: m.format, yLog: true,
				yBinary: m.binary, series: series,
			}, bigChartWidth, bigChartHeight); err != nil {
			return err
		}
	}
	return nil
}

// comparisonSeries restyles a series built by seriesOfPair for a comparison: it is named after
// its directory and takes the line of that directory. The combination keeps its color and its
// marker, which tell it apart from the others on the chart.
func comparisonSeries(label, dash string, from svgSeries) svgSeries {
	from.name, from.dash = from.name+"（"+label+"）", dash
	return from
}

// drawMultiCharts draws the baseline against the node count, every combination of the largest
// node count in one plot, and every combination against the node count as QPS and throughput.
func drawMultiCharts(outDir, label string, runs []multiRun) error {
	index := indexMulti(runs)
	if len(index.nodes) < 2 {
		return nil
	}
	nodeTicks, nodeLabels := countTicks(index.nodes)
	largest := index.nodes[len(index.nodes)-1]

	// baseline: one line per payload size against the node count
	for _, m := range pairMetrics {
		var series []svgSeries
		for i, size := range index.sizes {
			s := svgSeries{name: fmtSize(size), color: sizeColors[i%len(sizeColors)]}
			for _, nodes := range index.nodes {
				s.x = append(s.x, float64(nodes))
				if run := findMulti(runs, nodes, combo{cryptoNone, compressionNone}, size); run != nil {
					s.y = append(s.y, m.multi(run))
				} else {
					s.y = append(s.y, math.NaN())
				}
			}
			series = append(series, s)
		}
		if len(series) > 0 {
			if err := writeChart(filepath.Join(outDir, fmt.Sprintf("multinode-%s-baseline.svg", m.file)),
				fmt.Sprintf("%s 多节点无加密无压缩聚合%s", label, m.name),
				svgChart{title: fmt.Sprintf("互联节点数与接收端聚合%s（无加密无压缩）", m.name), xLabel: "互联节点数",
					xTicks: nodeTicks, xLabels: nodeLabels, yLabel: "聚合" + m.name, yFormat: m.format, yLog: true,
					yBinary: m.binary, series: series}, chartWidth, chartHeight); err != nil {
				return err
			}
		}
	}

	// every combination at the largest node count, in one plot
	largestRuns := make([]pairRun, 0, len(index.combos)*len(index.sizes))
	for i := range runs {
		if runs[i].nodes != largest {
			continue
		}
		run := &runs[i]
		largestRuns = append(largestRuns, pairRun{combo: run.combo, size: run.size, state: &steadyState{
			QPS: run.facts.QPS, BytesPerSec: run.facts.ThroughputBps,
		}})
	}
	sizeAxis, sizeAxisLabels := sizeTicks(index.sizes)
	for _, m := range pairMetrics {
		var series []svgSeries
		for _, c := range index.combos {
			series = append(series, seriesOfPair(largestRuns, c, index.sizes, m))
		}
		if err := writeChart(filepath.Join(outDir, fmt.Sprintf("multinode-%s-combos-n%d.svg", m.file, largest)),
			fmt.Sprintf("%s %d 节点互联：全部组合的聚合%s", label, largest, m.name),
			svgChart{
				title: fmt.Sprintf("%s %d 节点互联全部组合的聚合%s", label, largest, m.name), xLabel: "包长",
				xTicks: sizeAxis, xLabels: sizeAxisLabels, yLabel: "聚合" + m.name, yFormat: m.format, yLog: true,
				yBinary: m.binary, series: series,
			}, bigChartWidth, bigChartHeight); err != nil {
			return err
		}
	}

	// every combination against the node count: a panel per payload size in QPS and in
	// throughput as they are, with one legend for all of the panels
	for _, m := range pairMetrics {
		var panels []svgChart
		var legend []svgSeries // one entry per combination, shared by every panel
		known := map[string]bool{}
		for _, size := range index.sizes {
			var series []svgSeries
			for _, c := range index.combos {
				s := seriesOfMulti(runs, c, size, index.nodes, m)
				if !hasPoints(s) {
					continue
				}
				series = append(series, s)
				if !known[s.name] {
					known[s.name] = true
					legend = append(legend, svgSeries{name: s.name, color: s.color, dash: s.dash, marker: s.marker})
				}
			}
			if len(series) == 0 {
				continue
			}
			panels = append(panels, svgChart{
				title: fmtSize(size), xLabel: "互联节点数", xTicks: nodeTicks, xLabels: nodeLabels,
				yLabel: "聚合" + m.name, yFormat: m.format, yLog: true, yBinary: m.binary,
				series: series, noLegend: true,
			})
		}
		if err := writeChartGridLegend(filepath.Join(outDir, fmt.Sprintf("multinode-%s-node-count.svg", m.file)),
			fmt.Sprintf("%s 各组合、各包长的聚合%s随互联节点数的变化", label, m.name), panels, 2,
			nodeCellWidth, nodeCellHeight, legend); err != nil {
			return err
		}
	}
	return nil
}

// chartSummary lists the chart files of a directory, for the report to refer to.
func chartSummary(outDir string) ([]string, error) {
	entries, err := os.ReadDir(outDir)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".svg") {
			names = append(names, entry.Name())
		}
	}
	return names, nil
}

// labelColors tells the lines of the baseline chart apart, one per pair directory.
var labelColors = []string{"#1a73e8", "#d93025", "#188038", "#f29900", "#9334e6", "#12b5cb", "#5f6368", "#e8710a"}

// drawBaselineCharts draws the plaintext baseline of every pair directory in one chart per
// metric: platforms and settings side by side.
func drawBaselineCharts(outDir string, dirs []namedDir, runs map[string][]pairRun) error {
	baseline := combo{cryptoNone, compressionNone}
	var sizes []int
	for _, dir := range dirs {
		for _, run := range runs[dir.label] {
			if run.combo == baseline && !slices.Contains(sizes, run.size) {
				sizes = append(sizes, run.size)
			}
		}
	}
	slices.Sort(sizes)
	if len(sizes) < 2 || len(dirs) < 2 {
		return nil
	}
	ticks, tickLabels := sizeTicks(sizes)
	for _, m := range pairMetrics {
		var series []svgSeries
		for i, dir := range dirs {
			s := seriesOfPair(runs[dir.label], baseline, sizes, m)
			if len(s.x) == 0 {
				continue
			}
			s.name, s.color, s.dash, s.marker = dir.label, labelColors[i%len(labelColors)], "", ""
			series = append(series, s)
		}
		if len(series) < 2 {
			continue
		}
		if err := writeChart(filepath.Join(outDir, fmt.Sprintf("line-%s-platforms.svg", m.file)),
			fmt.Sprintf("无加密无压缩的单节点对基线：各平台与配置的%s", m.name),
			m.sizeAxis(fmt.Sprintf("各平台与配置的%s（无加密无压缩）", m.name), ticks, tickLabels, series),
			chartWidth, chartHeight); err != nil {
			return err
		}
	}
	return nil
}
