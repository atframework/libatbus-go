// Copyright 2026 atframework
//
// Markdown tables and CSV summaries of the loaded runs. The tables carry Chinese headings:
// they are fragments of the benchmark report, which is written in Chinese.

package main

import (
	"encoding/csv"
	"fmt"
	"io"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"
)

// ---------------------------------------------------------------------------
// Number formats; the benchmark report uses binary units (1 KB = 1024 B) and short scales.

const unitMB = 1024.0 * 1024

func fmtQps(qps float64) string {
	switch {
	case qps >= 1e6:
		return fmt.Sprintf("%.2fM", qps/1e6)
	case qps >= 1e3:
		return fmt.Sprintf("%.1fK", qps/1e3)
	default:
		return fmt.Sprintf("%.0f", qps)
	}
}

func fmtBytesPerSec(bytesPerSec float64) string {
	if bytesPerSec >= 1024*unitMB {
		return fmt.Sprintf("%.2f GB/s", bytesPerSec/(1024*unitMB))
	}
	return fmt.Sprintf("%.1f MB/s", bytesPerSec/unitMB)
}

func fmtSize(size int) string {
	switch {
	case size < 1024:
		return fmt.Sprintf("%dB", size)
	case size < 1024*1024 && size%1024 == 0:
		return fmt.Sprintf("%dKB", size/1024)
	default:
		return fmt.Sprintf("%.1fKB", float64(size)/1024)
	}
}

func fmtPct(value float64) string {
	if value == math.Trunc(value) {
		return fmt.Sprintf("%.0f%%", value)
	}
	return fmt.Sprintf("%.1f%%", value)
}

func fmtChange(ratio float64) string {
	change := (ratio - 1) * 100
	return fmt.Sprintf("%+.1f%%", change)
}

func fmtRSS(kb int64) string {
	return fmt.Sprintf("%.1fMB", float64(kb)/1024)
}

func fmtRatio(ratio float64) string {
	if ratio <= 0 {
		return "-"
	}
	return fmt.Sprintf("%.1f%%", ratio*100)
}

// ---------------------------------------------------------------------------
// Markdown tables. The leading textColumns columns are left aligned, the others right.

type mdTable struct {
	header    []string
	rows      [][]string
	textCols  int
	headerSep string
}

func (t mdTable) write(w io.Writer) {
	if len(t.rows) == 0 {
		return
	}
	sep := t.headerSep
	if sep == "" {
		sep = "|"
	}
	fmt.Fprintf(w, "%s %s %s\n", sep, strings.Join(t.header, " | "), sep)
	separators := make([]string, len(t.header))
	for i := range separators {
		if i < t.textCols {
			separators[i] = "---"
		} else {
			separators[i] = "---:"
		}
	}
	fmt.Fprintf(w, "%s %s %s\n", sep, strings.Join(separators, " | "), sep)
	for _, row := range t.rows {
		fmt.Fprintf(w, "%s %s %s\n", sep, strings.Join(row, " | "), sep)
	}
}

// ---------------------------------------------------------------------------
// Single-pair runs.

func sizesOfPair(runs []pairRun) []int {
	var sizes []int
	for _, run := range runs {
		if !slices.Contains(sizes, run.size) {
			sizes = append(sizes, run.size)
		}
	}
	slices.Sort(sizes)
	return sizes
}

// findPair returns the run of a combination at a payload size, or nil.
func findPair(runs []pairRun, c combo, size int) *pairRun {
	for i := range runs {
		if runs[i].combo == c && runs[i].size == size {
			return &runs[i]
		}
	}
	return nil
}

// keySizes are the payload sizes the summary tables show; they keep the order of the sizes
// that were run.
func keySizes(sizes []int) []int {
	var keys []int
	for _, size := range sizes {
		if size == 200 || size == 1024 || size == 65536 || size == 307200 {
			keys = append(keys, size)
		}
	}
	return keys
}

// combosOfPair lists the combinations that were run, in the order of the matrix.
func combosOfPair(runs []pairRun) []combo {
	matrix := singlePairCombos()
	var combos []combo
	for _, m := range matrix {
		for _, run := range runs {
			if run.combo == m {
				combos = append(combos, m)
				break
			}
		}
	}
	for _, run := range runs { // combinations outside the matrix, each once, in first-seen order
		if !slices.Contains(combos, run.combo) {
			combos = append(combos, run.combo)
		}
	}
	return combos
}

// pairSection is one table of the full single-pair data.
type pairSection struct {
	title string
	rows  []pairRun
}

// pairSections groups the combinations as the report presents them: ciphers without
// compression, compression without a cipher, and both together.
func pairSections(runs []pairRun) []pairSection {
	var ciphers, compression, combined []pairRun
	for _, run := range runs {
		switch {
		case run.combo.Compression == compressionNone:
			ciphers = append(ciphers, run)
		case run.combo.Crypto == cryptoNone:
			compression = append(compression, run)
		default:
			combined = append(combined, run)
		}
	}
	sections := []pairSection{
		{"仅加密（无压缩）", ciphers},
		{"仅压缩（无加密）", compression},
		{"压缩 + 加密组合", combined},
	}
	return slices.DeleteFunc(sections, func(s pairSection) bool { return len(s.rows) == 0 })
}

func writePairKeyTable(w io.Writer, label string, runs []pairRun) {
	sizes := keySizes(sizesOfPair(runs))
	if len(sizes) == 0 {
		return
	}
	// The compression ratio is listed for the largest key size that was compressed on the wire.
	ratioSize := sizes[len(sizes)-1]
	combos := combosOfPair(runs)

	var rows [][]string
	for _, c := range combos {
		row := []string{c.Crypto, c.Compression}
		listed := false
		for _, size := range sizes {
			run := findPair(runs, c, size)
			if run == nil {
				row = append(row, "-")
				continue
			}
			listed = true
			row = append(row, fmt.Sprintf("%s / %s", fmtQps(run.state.QPS), fmtBytesPerSec(run.state.BytesPerSec)))
		}
		if run := findPair(runs, c, ratioSize); run != nil && run.send.Compression != nil {
			row = append(row, fmtRatio(run.send.Compression.Ratio))
		} else {
			row = append(row, "-")
		}
		if listed {
			rows = append(rows, row)
		}
	}
	header := []string{"加密", "压缩"}
	for _, size := range sizes {
		header = append(header, fmtSize(size)+" QPS / 吞吐量")
	}
	header = append(header, fmtSize(ratioSize)+" 实测压缩率")
	fmt.Fprintf(w, "关键档位对比速览：\n\n")
	mdTable{header: header, rows: rows, textCols: 2}.write(w)
	fmt.Fprintln(w)
}

func writePairFullTables(w io.Writer, label string, runs []pairRun) {
	sections := pairSections(runs)
	if len(sections) == 0 {
		return
	}
	fmt.Fprintf(w, "<details>\n<summary>展开 %s 全部 %d 组完整数据表</summary>\n\n", label, len(runs))
	for _, section := range sections {
		// The sections are ordered by size; the tables read better by combination.
		slices.SortStableFunc(section.rows, func(a, b pairRun) int {
			ra, _ := comboRank(a.combo, singlePairCombos())
			rb, _ := comboRank(b.combo, singlePairCombos())
			if ra != rb {
				return ra - rb
			}
			return a.size - b.size
		})
		fmt.Fprintf(w, "##### %s\n\n", section.title)
		var rows [][]string
		for _, run := range section.rows {
			ratio := "-"
			if run.send.Compression != nil {
				ratio = fmtRatio(run.send.Compression.Ratio)
			}
			rows = append(rows, []string{
				run.combo.Crypto, run.combo.Compression, fmtSize(run.size),
				fmtQps(run.state.QPS), fmtBytesPerSec(run.state.BytesPerSec),
				fmtPct(run.state.CPUPercent) + " / " + fmtPct(run.send.CPU.PercentAvg),
				fmtRSS(run.recv.PeakRSSKB) + " / " + fmtRSS(run.send.PeakRSSKB),
				ratio,
			})
		}
		mdTable{
			header: []string{"加密", "压缩", "包长", "QPS", "吞吐量(payload)", "CPU 收/发", "峰值内存 收/发", "实测压缩率"},
			rows:   rows, textCols: 3,
		}.write(w)
		fmt.Fprintln(w)
	}
	fmt.Fprintln(w, "</details>")
	fmt.Fprintln(w)
}

func writePairCSV(path string, runs []pairRun) error {
	file, err := os.Create(path)
	if err != nil {
		return err
	}
	defer file.Close()
	writer := csv.NewWriter(file)
	// The first columns are those of the C++ summary; what follows was added for the Go tools.
	if err := writer.Write([]string{
		"crypto", "compression", "payload_size", "qps", "throughput_Bps", "recv_cpu_percent", "send_cpu_percent",
		"recv_peak_rss_kb", "send_peak_rss_kb", "compression_ratio", "seq_gaps", "errors", "negotiated_crypto",
		"negotiated_compression", "steady_sec", "sent_msgs", "recv_msgs", "recv_gc_cpu_percent", "send_gc_cpu_percent",
		"recv_numgc", "send_numgc", "recv_gomaxprocs", "send_gomaxprocs", "send_backpressure", "recv_gogc",
	}); err != nil {
		return err
	}
	for _, run := range runs {
		ratio := ""
		if run.send.Compression != nil {
			ratio = strconv.FormatFloat(run.send.Compression.Ratio, 'f', 4, 64)
		}
		if err := writer.Write([]string{
			run.combo.Crypto, run.combo.Compression, strconv.Itoa(run.size),
			strconv.FormatFloat(run.state.QPS, 'f', 0, 64), strconv.FormatFloat(run.state.BytesPerSec, 'f', 0, 64),
			strconv.FormatFloat(run.state.CPUPercent, 'f', 1, 64), strconv.FormatFloat(run.send.CPU.PercentAvg, 'f', 1, 64),
			strconv.FormatInt(run.recv.PeakRSSKB, 10), strconv.FormatInt(run.send.PeakRSSKB, 10), ratio,
			strconv.FormatUint(run.recv.Totals.SeqGaps, 10), strconv.FormatUint(run.recv.Totals.Errors+run.send.Totals.Errors, 10),
			negotiatedOf(run.recv, func(n *negotiatedInfo) string { return n.Crypto }),
			negotiatedOf(run.recv, func(n *negotiatedInfo) string { return n.Compression }),
			strconv.FormatFloat(run.state.Seconds, 'f', 1, 64), strconv.FormatUint(run.send.Totals.Msgs, 10),
			strconv.FormatUint(run.recv.Totals.Msgs, 10), strconv.FormatFloat(gcShare(run.recv.Runtime, run.recv.CPU), 'f', 1, 64),
			strconv.FormatFloat(gcShare(run.send.Runtime, run.send.CPU), 'f', 1, 64), strconv.FormatInt(run.recv.Runtime.NumGC, 10),
			strconv.FormatInt(run.send.Runtime.NumGC, 10), strconv.Itoa(run.recv.Runtime.GOMAXPROCS), strconv.Itoa(run.send.Runtime.GOMAXPROCS),
			strconv.FormatUint(run.send.Totals.Backpressure, 10), run.recv.Runtime.GOGC,
		}); err != nil {
			return err
		}
	}
	writer.Flush()
	return writer.Error()
}

// ---------------------------------------------------------------------------
// Before/after comparison of two pair directories that share combinations.

func writeComparison(w io.Writer, beforeLabel, afterLabel string, before, after []pairRun) error {
	var shared []pairRun
	for _, run := range before {
		if findPair(after, run.combo, run.size) != nil {
			shared = append(shared, run)
		}
	}
	if len(shared) == 0 {
		fmt.Fprintf(w, "%s 与 %s 没有相同的组合，无法比较。\n\n", beforeLabel, afterLabel)
		return nil
	}
	var rows [][]string
	var changes []float64
	for _, run := range shared {
		other := findPair(after, run.combo, run.size)
		ratio := other.state.QPS / run.state.QPS
		changes = append(changes, ratio)
		rows = append(rows, []string{
			run.combo.label(), fmtSize(run.size),
			fmtQps(run.state.QPS), fmtQps(other.state.QPS), fmtChange(ratio),
			fmtBytesPerSec(run.state.BytesPerSec), fmtBytesPerSec(other.state.BytesPerSec),
			fmtPct(run.state.CPUPercent) + " → " + fmtPct(other.state.CPUPercent),
			fmtPct(run.send.CPU.PercentAvg) + " → " + fmtPct(other.send.CPU.PercentAvg),
			fmtPct(gcShare(run.recv.Runtime, run.recv.CPU)) + " → " + fmtPct(gcShare(other.recv.Runtime, other.recv.CPU)),
			fmtPct(gcShare(run.send.Runtime, run.send.CPU)) + " → " + fmtPct(gcShare(other.send.Runtime, other.send.CPU)),
			fmtRSS(run.recv.PeakRSSKB) + " → " + fmtRSS(other.recv.PeakRSSKB),
			fmtRSS(run.send.PeakRSSKB) + " → " + fmtRSS(other.send.PeakRSSKB),
		})
	}
	slices.Sort(changes)
	// The median of an even count is the mean of the two middle values.
	median := (changes[(len(changes)-1)/2] + changes[len(changes)/2]) / 2
	improved := 0
	for _, change := range changes {
		if change >= 1.05 {
			improved++
		}
	}
	fmt.Fprintf(w, "基准 %s 与对比 %s 相同的 %d 组。QPS 变化的中位数为 %s，范围 %s 到 %s；%d 组的提升不低于 5%%。\n\n",
		beforeLabel, afterLabel, len(shared), fmtChange(median), fmtChange(changes[0]), fmtChange(changes[len(changes)-1]), improved)
	arrow := " " + beforeLabel + " → " + afterLabel
	mdTable{
		header: []string{"组合", "包长", "QPS " + beforeLabel, "QPS " + afterLabel, "QPS 变化",
			"吞吐量 " + beforeLabel, "吞吐量 " + afterLabel,
			"接收端 CPU" + arrow, "发送端 CPU" + arrow,
			"接收端 GC CPU 占比" + arrow, "发送端 GC CPU 占比" + arrow,
			"接收端峰值 RSS" + arrow, "发送端峰值 RSS" + arrow},
		rows: rows, textCols: 2,
	}.write(w)
	fmt.Fprintln(w)
	return nil
}

// negotiatedOf reads a negotiated algorithm name from a report that may have none.
func negotiatedOf(report benchReport, pick func(*negotiatedInfo) string) string {
	if report.Negotiated == nil {
		return ""
	}
	return pick(report.Negotiated)
}

// ---------------------------------------------------------------------------
// Multi-node runs.

type multiIndex struct {
	nodes  []int
	sizes  []int
	combos []combo
}

func indexMulti(runs []multiRun) multiIndex {
	var index multiIndex
	for _, run := range runs {
		if !slices.Contains(index.nodes, run.nodes) {
			index.nodes = append(index.nodes, run.nodes)
		}
		if !slices.Contains(index.sizes, run.size) {
			index.sizes = append(index.sizes, run.size)
		}
		if !slices.Contains(index.combos, run.combo) {
			index.combos = append(index.combos, run.combo)
		}
	}
	slices.Sort(index.nodes)
	slices.Sort(index.sizes)
	// runs are ordered by node count, then size, then the matrix; the combinations follow the matrix
	matrix := multinodeCombos()
	slices.SortStableFunc(index.combos, func(a, b combo) int {
		ra, ka := comboRank(a, matrix)
		rb, kb := comboRank(b, matrix)
		if ra != rb {
			return ra - rb
		}
		return strings.Compare(ka, kb)
	})
	return index
}

func findMulti(runs []multiRun, nodes int, c combo, size int) *multiRun {
	for i := range runs {
		if runs[i].nodes == nodes && runs[i].combo == c && runs[i].size == size {
			return &runs[i]
		}
	}
	return nil
}

func writeMultiTables(w io.Writer, label string, runs []multiRun) {
	index := indexMulti(runs)
	if len(runs) == 0 {
		return
	}
	base := index.nodes[0]
	largest := index.nodes[len(index.nodes)-1]
	baseline := combo{cryptoNone, compressionNone}

	// --- scaling with the node count, without cipher and compression
	fmt.Fprintf(w, "#### 节点数扩展性（无加密无压缩）\n\n")
	var qpsRows, mbpsRows [][]string
	for _, nodes := range index.nodes {
		qpsRow, mbpsRow := []string{strconv.Itoa(nodes)}, []string{strconv.Itoa(nodes)}
		for _, size := range index.sizes {
			if run := findMulti(runs, nodes, baseline, size); run != nil {
				qpsRow = append(qpsRow, fmtQps(run.facts.QPS))
				mbpsRow = append(mbpsRow, fmtBytesPerSec(run.facts.ThroughputBps))
			} else {
				qpsRow = append(qpsRow, "-")
				mbpsRow = append(mbpsRow, "-")
			}
		}
		qpsRows = append(qpsRows, qpsRow)
		mbpsRows = append(mbpsRows, mbpsRow)
	}
	header := append([]string{"互联节点数"}, sizesLabel(index.sizes)...)
	fmt.Fprintf(w, "无加密无压缩时接收端的聚合 QPS（msg/s）：\n\n")
	mdTable{header: header, rows: qpsRows, textCols: 1}.write(w)
	fmt.Fprintf(w, "\n同一组合的聚合吞吐量（payload）：\n\n")
	mdTable{header: header, rows: mbpsRows, textCols: 1}.write(w)
	fmt.Fprintln(w)

	// --- change against the run with the fewest nodes
	fmt.Fprintf(w, "#### 随节点数变化（相对各自 %d 节点的比值）\n\n", base)
	var ratioSections []struct {
		nodes int
		rows  [][]string
	}
	for _, nodes := range index.nodes[1:] {
		var rows [][]string
		for _, c := range index.combos {
			row := []string{c.label()}
			for _, size := range index.sizes {
				reference, run := findMulti(runs, base, c, size), findMulti(runs, nodes, c, size)
				if reference == nil || run == nil || reference.facts.QPS <= 0 {
					row = append(row, "-")
					continue
				}
				row = append(row, fmt.Sprintf("%.1f%%", run.facts.QPS*100/reference.facts.QPS))
			}
			rows = append(rows, row)
		}
		ratioSections = append(ratioSections, struct {
			nodes int
			rows  [][]string
		}{nodes, rows})
	}
	for i, section := range ratioSections {
		main := i == len(ratioSections)-1
		if !main {
			fmt.Fprintf(w, "<details>\n<summary>展开 %d 节点的比值</summary>\n\n", section.nodes)
		}
		fmt.Fprintf(w, "%d 节点互联，各组合、各包长的聚合速率相对 %d 节点的比值：\n\n", section.nodes, base)
		mdTable{header: append([]string{"组合"}, sizesLabel(index.sizes)...), rows: section.rows, textCols: 1}.write(w)
		fmt.Fprintln(w)
		if !main {
			fmt.Fprintln(w, "</details>")
			fmt.Fprintln(w)
		}
	}

	// --- every combination at the largest node count
	fmt.Fprintf(w, "#### %d 节点全部组合表现\n\n", largest)
	writeMultiComboTables(w, runs, largest, index)

	// --- resources at the largest node count
	fmt.Fprintf(w, "#### %d 节点资源消耗（无加密无压缩）\n\n", largest)
	var resourceRows [][]string
	for _, size := range index.sizes {
		run := findMulti(runs, largest, baseline, size)
		if run == nil {
			continue
		}
		resourceRows = append(resourceRows, []string{
			fmtSize(size), fmtQps(run.facts.QPS), fmtPct(run.facts.RecvCPUPercent), fmtRSS(run.facts.RecvPeakRSSKB),
			fmtPct(gcShare(run.recv.Runtime, run.recv.CPU)),
			fmt.Sprintf("%s–%s", fmtRSS(run.facts.SenderPeakRSSMinKB), fmtRSS(run.facts.SenderPeakRSSMaxKB)),
			fmt.Sprintf("%.2f", run.facts.SentOverRecv), fmt.Sprintf("%d MB", run.facts.MinMemAvailableMB),
			fmt.Sprintf("%.1fs", run.facts.RecvMaxIntervalSec),
		})
	}
	mdTable{
		header: []string{"包长", "接收端 QPS", "接收端 CPU", "接收端峰值 RSS", "接收端 GC CPU 占比", "发送端峰值 RSS（最小–最大）", "提交量 / 接收量", "系统可用内存下限", "最长采样间隔"},
		rows:   resourceRows, textCols: 1,
	}.write(w)
	fmt.Fprintf(w, "\n> 注：“提交量 / 接收量”中的提交量指发送端在计时窗口内写入发送队列的消息数，超出 1.00 的部分为发送端退出时尚留在各级缓冲区内、未送达接收端的消息。\n\n")

	// --- every node count
	fmt.Fprintf(w, "<details>\n<summary>展开 %d / %s 全部 %d 组完整数据表</summary>\n\n", base,
		strings.Join(intLabels(index.nodes[1:]), " / "), len(runs))
	for _, nodes := range index.nodes {
		fmt.Fprintf(w, "##### %d 节点互联\n\n", nodes)
		writeMultiComboTables(w, runs, nodes, index)
	}
	fmt.Fprintln(w, "</details>")
	fmt.Fprintln(w)
}

// writeMultiComboTables writes the aggregate QPS and the aggregate throughput of every
// combination at one node count.
func writeMultiComboTables(w io.Writer, runs []multiRun, nodes int, index multiIndex) {
	var qpsRows, mbpsRows [][]string
	for _, c := range index.combos {
		qpsRow, mbpsRow := []string{c.label()}, []string{c.label()}
		for _, size := range index.sizes {
			if run := findMulti(runs, nodes, c, size); run != nil {
				qpsRow = append(qpsRow, fmtQps(run.facts.QPS))
				mbpsRow = append(mbpsRow, fmtBytesPerSec(run.facts.ThroughputBps))
			} else {
				qpsRow = append(qpsRow, "-")
				mbpsRow = append(mbpsRow, "-")
			}
		}
		qpsRows = append(qpsRows, qpsRow)
		mbpsRows = append(mbpsRows, mbpsRow)
	}
	fmt.Fprintf(w, "聚合 QPS（接收端，msg/s）：\n\n")
	mdTable{header: append([]string{"组合"}, sizesLabel(index.sizes)...), rows: qpsRows, textCols: 1}.write(w)
	fmt.Fprintf(w, "\n聚合吞吐量（接收端，payload）：\n\n")
	mdTable{header: append([]string{"组合"}, sizesLabel(index.sizes)...), rows: mbpsRows, textCols: 1}.write(w)
	fmt.Fprintln(w)
}

func sizesLabel(sizes []int) []string {
	labels := make([]string, len(sizes))
	for i, size := range sizes {
		labels[i] = fmtSize(size)
	}
	return labels
}

func intLabels(values []int) []string {
	labels := make([]string, len(values))
	for i, value := range values {
		labels[i] = strconv.Itoa(value)
	}
	return labels
}

func writeMultiCSV(path string, runs []multiRun) error {
	file, err := os.Create(path)
	if err != nil {
		return err
	}
	defer file.Close()
	writer := csv.NewWriter(file)
	if err := writer.Write([]string{
		"nodes", "crypto", "compression", "payload_size", "qps", "mbps", "plateau_sec", "receiver_cpu_percent",
		"receiver_peak_rss_kb", "receiver_msgs", "receiver_whole_run_avg_qps", "receiver_max_sample_interval_sec", "senders",
		"senders_reported", "idle_senders", "sent_msgs", "sender_backpressure", "sender_peak_rss_min_kb",
		"sender_peak_rss_max_kb", "sender_send_buffer_bytes", "register_wait_sec", "min_mem_available_mb", "valid", "note",
		"receiver_gc_cpu_percent", "receiver_numgc", "receiver_gomaxprocs", "receiver_backlog", "sent_over_received", "wall_sec",
	}); err != nil {
		return err
	}
	for _, run := range runs {
		if err := writer.Write([]string{
			strconv.Itoa(run.nodes), run.combo.Crypto, run.combo.Compression, strconv.Itoa(run.size),
			strconv.FormatFloat(run.facts.QPS, 'f', 0, 64), strconv.FormatFloat(run.facts.ThroughputBps/unitMB, 'f', 1, 64),
			strconv.FormatFloat(run.facts.PlateauSec, 'f', 2, 64), strconv.FormatFloat(run.facts.RecvCPUPercent, 'f', 1, 64),
			strconv.FormatInt(run.facts.RecvPeakRSSKB, 10), strconv.FormatUint(run.facts.RecvMsgs, 10),
			strconv.FormatFloat(run.facts.RecvWholeRunAvgQPS, 'f', 0, 64), strconv.FormatFloat(run.facts.RecvMaxIntervalSec, 'f', 2, 64),
			strconv.Itoa(run.facts.Senders), strconv.Itoa(run.facts.SendersReported), strconv.Itoa(run.facts.IdleSenders),
			strconv.FormatUint(run.facts.SentMsgs, 10), strconv.FormatUint(run.facts.SenderBackpressure, 10),
			strconv.FormatInt(run.facts.SenderPeakRSSMinKB, 10), strconv.FormatInt(run.facts.SenderPeakRSSMaxKB, 10),
			strconv.FormatUint(run.facts.SendBufferBytes, 10), strconv.FormatFloat(run.facts.RegisterWaitSec, 'f', 1, 64),
			strconv.FormatInt(run.facts.MinMemAvailableMB, 10), "yes", run.facts.Note,
			strconv.FormatFloat(gcShare(run.recv.Runtime, run.recv.CPU), 'f', 1, 64), strconv.FormatInt(run.recv.Runtime.NumGC, 10),
			strconv.Itoa(run.recv.Runtime.GOMAXPROCS), strconv.Itoa(int(run.facts.Backlog)), strconv.FormatFloat(run.facts.SentOverRecv, 'f', 2, 64),
			strconv.FormatFloat(run.facts.WallSec, 'f', 1, 64),
		}); err != nil {
			return err
		}
	}
	writer.Flush()
	return writer.Error()
}
