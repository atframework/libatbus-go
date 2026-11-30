// Copyright 2026 atframework
//
// The charts of the report: throughput and QPS against the payload size for the single-pair
// runs, the same for a before/after comparison, and the multi-node runs against the node count.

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
	chartCellWidth  = 470
	chartCellHeight = 330
	chartWidth      = 900
	chartHeight     = 460
)

// metric names a value of a run and how the axis of a chart prints it.
type metric struct {
	name   string // "吞吐量" or "QPS", for file names and titles
	file   string // "throughput" or "qps"
	format func(float64) string
	pair   func(*pairRun) float64
	multi  func(*multiRun) float64
}

var throughputMetric = metric{
	name:   "吞吐量",
	file:   "throughput",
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

// writeChart writes one standalone chart.
func writeChart(path, title string, chart svgChart) error {
	file, err := os.Create(path)
	if err != nil {
		return err
	}
	if err := writeSVGChart(file, chart, chartWidth, chartHeight); err != nil {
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
func writeChartGridLegend(path, title string, charts []svgChart, cols int, legend []svgSeries) error {
	if len(charts) == 0 {
		return nil
	}
	file, err := os.Create(path)
	if err != nil {
		return err
	}
	if err := writeSVGGridLegend(file, title, charts, cols, chartCellWidth, chartCellHeight, legend); err != nil {
		file.Close()
		return fmt.Errorf("%s: %w", path, err)
	}
	if err := file.Close(); err != nil {
		return err
	}
	fmt.Printf("    %s\n", filepath.Base(path))
	return nil
}

// writeChartGrid writes a titled grid of charts.
func writeChartGrid(path, title string, charts []svgChart, cols int) error {
	if len(charts) == 0 {
		return nil
	}
	file, err := os.Create(path)
	if err != nil {
		return err
	}
	if err := writeSVGGrid(file, title, charts, cols, chartCellWidth, chartCellHeight); err != nil {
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

// drawPairCharts draws one grid per metric with a panel per compression algorithm: every
// panel holds the ciphers that were combined with that algorithm.
func drawPairCharts(outDir, label string, runs []pairRun) error {
	sizes := sizesOfPair(runs)
	ticks, tickLabels := sizeTicks(sizes)
	combos := combosOfPair(runs)
	for _, m := range pairMetrics {
		var charts []svgChart
		for _, compression := range append([]string{compressionNone}, compressionNames...) {
			var series []svgSeries
			for _, c := range combos {
				if c.Compression == compression {
					series = append(series, seriesOfPair(runs, c, sizes, m))
				}
			}
			if len(series) == 0 {
				continue
			}
			panel := "无压缩"
			if compression != compressionNone {
				panel = compression
			}
			charts = append(charts, svgChart{
				title: panel + "：" + m.name + " 随包长变化", xLabel: "包长", xTicks: ticks, xLabels: tickLabels,
				yLabel: m.name, yFormat: m.format, yLog: true, series: series,
			})
		}
		if err := writeChartGrid(filepath.Join(outDir, fmt.Sprintf("line-%s-%s.svg", m.file, label)),
			fmt.Sprintf("%s 单对基线：%s（1 发 1 收，TCP 回环，按压缩算法分面板）", label, m.name), charts, 3); err != nil {
			return err
		}
	}
	return nil
}

// drawComparisonCharts draws a panel per shared combination with the line of each directory.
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
		var charts []svgChart
		for _, c := range shared {
			charts = append(charts, svgChart{
				title: c.label(), xLabel: "包长", xTicks: ticks, xLabels: tickLabels,
				yLabel: m.name, yFormat: m.format, yLog: true,
				series: []svgSeries{
					comparisonSeries(beforeLabel, "#9aa0a6", "", seriesOfPair(before, c, sizes, m)),
					comparisonSeries(afterLabel, "#1a73e8", "", seriesOfPair(after, c, sizes, m)),
				},
			})
		}
		if err := writeChartGrid(filepath.Join(outDir, fmt.Sprintf("line-%s-%s-vs-%s.svg", m.file, beforeLabel, afterLabel)),
			fmt.Sprintf("%s 与 %s 的单对基线 %s 对比", beforeLabel, afterLabel, m.name), charts, 3); err != nil {
			return err
		}
	}
	return nil
}

// comparisonSeries restyles a series built by seriesOfPair: the comparison colors its lines
// by directory, not by combination.
func comparisonSeries(name, color, dash string, from svgSeries) svgSeries {
	from.name, from.color, from.dash, from.marker = name, color, dash, ""
	return from
}

// drawMultiCharts draws the baseline against the node count, every combination at the largest
// node count, and the change of each combination against the run with the fewest nodes.
func drawMultiCharts(outDir, label string, runs []multiRun) error {
	index := indexMulti(runs)
	if len(index.nodes) < 2 {
		return nil
	}
	nodeTicks, nodeLabels := countTicks(index.nodes)
	base, largest := index.nodes[0], index.nodes[len(index.nodes)-1]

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
					xTicks: nodeTicks, xLabels: nodeLabels, yLabel: "聚合" + m.name, yFormat: m.format, yLog: true, series: series}); err != nil {
				return err
			}
		}
	}

	// every combination at the largest node count, a panel per compression algorithm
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
		var charts []svgChart
		for _, compression := range append([]string{compressionNone}, compressionNames...) {
			var series []svgSeries
			for _, c := range index.combos {
				if c.Compression == compression {
					series = append(series, seriesOfPair(largestRuns, c, index.sizes, m))
				}
			}
			if len(series) == 0 {
				continue
			}
			panel := "无压缩"
			if compression != compressionNone {
				panel = compression
			}
			charts = append(charts, svgChart{
				title: panel + "：" + m.name + " 随包长变化", xLabel: "包长", xTicks: sizeAxis, xLabels: sizeAxisLabels,
				yLabel: "聚合" + m.name, yFormat: m.format, yLog: true, series: series,
			})
		}
		if err := writeChartGrid(filepath.Join(outDir, fmt.Sprintf("multinode-%s-combos-n%d.svg", m.file, largest)),
			fmt.Sprintf("%s %d 节点互联全部组合的聚合%s（按压缩算法分面板）", label, largest, m.name), charts, 3); err != nil {
			return err
		}
	}

	// change against the fewest nodes: a panel per payload size, a line per combination
	var panels []svgChart
	var legend []svgSeries // one entry per combination, shared by every panel
	known := map[string]bool{}
	for _, size := range index.sizes {
		var series []svgSeries
		for _, c := range index.combos {
			reference := findMulti(runs, base, c, size)
			if reference == nil || reference.facts.QPS <= 0 {
				continue
			}
			color, dash, marker := seriesOf(c)
			s := svgSeries{name: c.label(), color: color, dash: dash, marker: marker}
			if !known[s.name] {
				known[s.name] = true
				legend = append(legend, svgSeries{name: s.name, color: color, dash: dash, marker: marker})
			}
			for _, nodes := range index.nodes {
				s.x = append(s.x, float64(nodes))
				if run := findMulti(runs, nodes, c, size); run != nil {
					s.y = append(s.y, run.facts.QPS*100/reference.facts.QPS)
				} else {
					s.y = append(s.y, math.NaN())
				}
			}
			series = append(series, s)
		}
		if len(series) == 0 {
			continue
		}
		panels = append(panels, svgChart{
			title: fmtSize(size), xLabel: "互联节点数", xTicks: nodeTicks, xLabels: nodeLabels,
			yLabel: "相对 " + fmt.Sprint(base) + " 节点的比值", yFormat: func(v float64) string { return fmt.Sprintf("%.0f%%", v) },
			series: series, noLegend: true,
		})
	}
	return writeChartGridLegend(filepath.Join(outDir, "node-count-effect.svg"),
		fmt.Sprintf("%s 各组合、各包长的聚合速率相对 %d 节点的比值随互联节点数的变化", label, base), panels, 3, legend)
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
			fmt.Sprintf("无加密无压缩的单对基线：各平台与配置的%s", m.name),
			svgChart{title: fmt.Sprintf("各平台与配置的%s（无加密无压缩）", m.name), xLabel: "包长", xTicks: ticks, xLabels: tickLabels,
				yLabel: m.name, yFormat: m.format, yLog: true, series: series}); err != nil {
			return err
		}
	}
	return nil
}
