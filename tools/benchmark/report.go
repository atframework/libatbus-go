// Copyright 2026 atframework
//
// The report subcommand: reads the result directories of the pair and multinode runners and
// writes what the benchmark report is built from — summary CSV files, markdown tables and
// static SVG charts.
//
//	usage: benchmark_node_stream report -out <dir> [-pair <dir>[=<label>]]... [-multinode <dir>[=<label>]]...
//
//	[-pair-csv <file>[=<label>]]... [-multi-csv <file>[=<label>]]... [-compare <a>:<b>]
//
// A pair directory holds one sub-directory per combination (crypto__compression__size) with
// recv.json, send.json and facts.json; a multinode directory holds n<nodes>__<name>. Runs whose
// facts.json does not say OK are listed apart and stay out of the tables and charts.
//
// -pair-csv and -multi-csv take the summary CSV files this command wrote before instead of the
// result directories. They carry what the charts need, so the charts can be drawn again from
// an archive; the tables and CSV files are not written again.

package main

import (
	"encoding/csv"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
)

type namedDir struct {
	label string
	path  string
}

type reportOptions struct {
	outDir       string
	pairDirs     []namedDir
	multinodeDir []namedDir
	pairCSVs     []namedDir // summary CSV files of the pair runner, see writePairCSV
	multiCSVs    []namedDir // summary CSV files of the multinode runner, see writeMultiCSV
	compare      [2]string
	charts       bool
}

// pairSources lists the pair directories and then the CSV files, in the order they were given.
func (o *reportOptions) pairSources() []namedDir {
	return append(slices.Clone(o.pairDirs), o.pairCSVs...)
}

type pairRun struct {
	combo combo
	size  int
	facts pairFacts
	recv  benchReport
	send  benchReport
	state *steadyState
}

type multiRun struct {
	nodes int
	combo combo
	size  int
	facts multiFacts
	recv  benchReport
}

// gcShare is the share of the CPU time of a process that the garbage collector used, in percent.
func gcShare(info runtimeInfo, cpu cpuInfo) float64 {
	if cpu.TotalSec <= 0 {
		return 0
	}
	return info.GCCPUSeconds * 100 / cpu.TotalSec
}

func runReportCommand(args []string) int {
	var opts reportOptions
	var pairSpecs, multiSpecs, pairCSVSpecs, multiCSVSpecs []string
	compare := ""
	fs := flag.NewFlagSet("report", flag.ContinueOnError)
	fs.StringVar(&opts.outDir, "out", "", "output directory for the CSV files, tables and charts (required)")
	fs.Func("pair", "result directory of the pair runner, <dir>[=<label>] (repeatable)", func(value string) error {
		pairSpecs = append(pairSpecs, value)
		return nil
	})
	fs.Func("multinode", "result directory of the multinode runner, <dir>[=<label>] (repeatable)", func(value string) error {
		multiSpecs = append(multiSpecs, value)
		return nil
	})
	fs.Func("pair-csv", "summary CSV of the pair runner instead of its result directory, <file>[=<label>] (repeatable); charts only", func(value string) error {
		pairCSVSpecs = append(pairCSVSpecs, value)
		return nil
	})
	fs.Func("multi-csv", "summary CSV of the multinode runner instead of its result directory, <file>[=<label>] (repeatable); charts only", func(value string) error {
		multiCSVSpecs = append(multiCSVSpecs, value)
		return nil
	})
	fs.StringVar(&compare, "compare", "", "labels of two pair sources to compare, <before>:<after>; the first two by default")
	fs.BoolVar(&opts.charts, "charts", true, "render the SVG charts")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "usage: benchmark_node_stream report -out <dir> [-pair <dir>[=<label>]]... [-multinode <dir>[=<label>]]...")
		fmt.Fprintln(fs.Output(), "       [-pair-csv <file>[=<label>]]... [-multi-csv <file>[=<label>]]... [-compare <a>:<b>]")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if opts.outDir == "" || (len(pairSpecs) == 0 && len(multiSpecs) == 0 && len(pairCSVSpecs) == 0 && len(multiCSVSpecs) == 0) {
		fmt.Fprintln(os.Stderr, "report: -out and at least one of -pair / -multinode / -pair-csv / -multi-csv are required")
		return 2
	}
	if err := os.MkdirAll(opts.outDir, 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "report: %v\n", err)
		return 1
	}
	var err error
	if opts.pairDirs, err = parseNamedDirs(pairSpecs); err != nil {
		fmt.Fprintf(os.Stderr, "report: -pair: %v\n", err)
		return 2
	}
	if opts.multinodeDir, err = parseNamedDirs(multiSpecs); err != nil {
		fmt.Fprintf(os.Stderr, "report: -multinode: %v\n", err)
		return 2
	}
	if opts.pairCSVs, err = parseNamedDirs(pairCSVSpecs); err != nil {
		fmt.Fprintf(os.Stderr, "report: -pair-csv: %v\n", err)
		return 2
	}
	if opts.multiCSVs, err = parseNamedDirs(multiCSVSpecs); err != nil {
		fmt.Fprintf(os.Stderr, "report: -multi-csv: %v\n", err)
		return 2
	}
	// A label names one source of its kind: the pair sources and the multi-node sources have
	// separate names, so "linux" can be both.
	multiSources := append(slices.Clone(opts.multinodeDir), opts.multiCSVs...)
	for _, sources := range [][]namedDir{opts.pairSources(), multiSources} {
		seen := map[string]bool{}
		for _, source := range sources {
			if seen[source.label] {
				fmt.Fprintf(os.Stderr, "report: label %q is used twice\n", source.label)
				return 2
			}
			seen[source.label] = true
		}
	}
	if compare != "" {
		before, after, ok := strings.Cut(compare, ":")
		if !ok {
			fmt.Fprintln(os.Stderr, "report: -compare wants <before>:<after>")
			return 2
		}
		opts.compare = [2]string{before, after}
	} else if sources := opts.pairSources(); len(sources) >= 2 {
		opts.compare = [2]string{sources[0].label, sources[1].label}
	}

	failed := false
	pairRuns := map[string][]pairRun{}
	for _, dir := range opts.pairDirs {
		runs, invalid, err := loadPairRuns(dir.path)
		if err != nil {
			fmt.Fprintf(os.Stderr, "report: %s: %v\n", dir.label, err)
			failed = true
			continue
		}
		pairRuns[dir.label] = runs
		fmt.Printf("[pair %s] %d rated runs, %d not rated\n", dir.label, len(runs), len(invalid))
		for _, line := range invalid {
			fmt.Printf("    %s\n", line)
		}
		if err := writeInvalid(filepath.Join(opts.outDir, "pair_"+dir.label+"_invalid.md"), "单节点对基线 "+dir.label, invalid); err != nil {
			failed = true
		}
		if err := writePairCSV(filepath.Join(opts.outDir, "summary."+dir.label+".csv"), runs); err != nil {
			failed = true
		}
		if err := writeMarkdown(filepath.Join(opts.outDir, "pair_"+dir.label+".md"), func(w io.Writer) error {
			writePairKeyTable(w, dir.label, runs)
			writePairFullTables(w, dir.label, runs)
			return nil
		}); err != nil {
			failed = true
		}
		if opts.charts {
			if err := drawPairCharts(opts.outDir, dir.label, runs); err != nil {
				failed = true
			}
		}
	}
	// Archived summaries: the charts are drawn again from what they carry.
	fromCSV := map[string]bool{}
	for _, file := range opts.pairCSVs {
		runs, err := loadPairCSV(file.path)
		if err != nil {
			fmt.Fprintf(os.Stderr, "report: %s: %v\n", file.label, err)
			failed = true
			continue
		}
		pairRuns[file.label] = runs
		fromCSV[file.label] = true
		fmt.Printf("[pair-csv %s] %d rated runs\n", file.label, len(runs))
		if opts.charts {
			if err := drawPairCharts(opts.outDir, file.label, runs); err != nil {
				failed = true
			}
		}
	}
	if opts.charts {
		if err := drawBaselineCharts(opts.outDir, opts.pairSources(), pairRuns); err != nil {
			failed = true
		}
	}
	if opts.compare[0] != "" {
		before, after := pairRuns[opts.compare[0]], pairRuns[opts.compare[1]]
		if before == nil || after == nil {
			fmt.Fprintf(os.Stderr, "report: -compare labels %q and %q must name loaded pair sources\n", opts.compare[0], opts.compare[1])
			failed = true
		} else {
			// The comparison table also shows CPU, memory and GC, which a summary CSV does not
			// carry: it is written from result directories only.
			if !fromCSV[opts.compare[0]] && !fromCSV[opts.compare[1]] {
				name := "compare_" + opts.compare[0] + "_vs_" + opts.compare[1] + ".md"
				if err := writeMarkdown(filepath.Join(opts.outDir, name), func(w io.Writer) error {
					return writeComparison(w, opts.compare[0], opts.compare[1], before, after)
				}); err != nil {
					failed = true
				}
			}
			if opts.charts {
				if err := drawComparisonCharts(opts.outDir, opts.compare[0], opts.compare[1], before, after); err != nil {
					failed = true
				}
			}
		}
	}

	for _, dir := range opts.multinodeDir {
		runs, invalid, err := loadMultiRuns(dir.path)
		if err != nil {
			fmt.Fprintf(os.Stderr, "report: %s: %v\n", dir.label, err)
			failed = true
			continue
		}
		fmt.Printf("[multinode %s] %d valid runs, %d invalid\n", dir.label, len(runs), len(invalid))
		for _, line := range invalid {
			fmt.Printf("    %s\n", line)
		}
		if err := writeInvalid(filepath.Join(opts.outDir, "multinode_"+dir.label+"_invalid.md"), "多节点互联 "+dir.label, invalid); err != nil {
			failed = true
		}
		if err := writeMultiCSV(filepath.Join(opts.outDir, "multi_summary."+dir.label+".csv"), runs); err != nil {
			failed = true
		}
		if err := writeMarkdown(filepath.Join(opts.outDir, "multinode_"+dir.label+".md"), func(w io.Writer) error {
			writeMultiTables(w, dir.label, runs)
			return nil
		}); err != nil {
			failed = true
		}
		if opts.charts {
			if err := drawMultiCharts(opts.outDir, dir.label, runs); err != nil {
				failed = true
			}
		}
	}
	for _, file := range opts.multiCSVs {
		runs, err := loadMultiCSV(file.path)
		if err != nil {
			fmt.Fprintf(os.Stderr, "report: %s: %v\n", file.label, err)
			failed = true
			continue
		}
		fmt.Printf("[multinode-csv %s] %d valid runs\n", file.label, len(runs))
		if opts.charts {
			if err := drawMultiCharts(opts.outDir, file.label, runs); err != nil {
				failed = true
			}
		}
	}
	if failed {
		return 1
	}
	return 0
}

func parseNamedDirs(specs []string) ([]namedDir, error) {
	var dirs []namedDir
	for _, spec := range specs {
		path, label, hasLabel := strings.Cut(spec, "=")
		if !hasLabel {
			label = filepath.Base(filepath.Clean(path))
			// "summary.linux.csv" and "multi_summary.linux.csv" are the files of the label "linux".
			if ext := filepath.Ext(label); ext == ".csv" {
				label = strings.TrimSuffix(label, ext)
				if _, name, found := strings.Cut(label, "_summary."); found {
					label = name
				}
				label = strings.TrimPrefix(label, "summary.")
			}
		}
		if path == "" || label == "" {
			return nil, fmt.Errorf("%q is not <dir>[=<label>]", spec)
		}
		dirs = append(dirs, namedDir{label: label, path: path})
	}
	return dirs, nil
}

// splitRunName takes a result directory name apart: crypto__compression__size, or the same
// with a leading n<nodes>__.
func splitRunName(name string) (nodes int, c combo, size int, ok bool) {
	rest := name
	if len(name) > 1 && name[0] == 'n' {
		digits := 1
		for digits < len(name) && name[digits] >= '0' && name[digits] <= '9' {
			digits++
		}
		// "n1000__..." carries a node count; "none__..." is the cipher without one.
		if digits > 1 && strings.HasPrefix(name[digits:], "__") {
			var err error
			if nodes, err = strconv.Atoi(name[1:digits]); err != nil || nodes <= 0 {
				return 0, combo{}, 0, false
			}
			rest = name[digits+2:]
		}
	}
	parts := strings.Split(rest, "__")
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" {
		return 0, combo{}, 0, false
	}
	size, err := strconv.Atoi(parts[2])
	if err != nil || size <= 0 {
		return 0, combo{}, 0, false
	}
	return nodes, combo{Crypto: parts[0], Compression: parts[1]}, size, true
}

func loadPairRuns(dir string) (runs []pairRun, invalid []string, err error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, nil, err
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		_, c, size, ok := splitRunName(entry.Name())
		if !ok {
			continue
		}
		runDir := filepath.Join(dir, entry.Name())
		run := pairRun{combo: c, size: size}
		if err := readJSONFile(filepath.Join(runDir, "facts.json"), &run.facts); err != nil {
			invalid = append(invalid, fmt.Sprintf("- `%s`：缺少 facts.json（%v）", entry.Name(), err))
			continue
		}
		if run.facts.Status != "OK" {
			invalid = append(invalid, fmt.Sprintf("- `%s`：%s", entry.Name(), orDefault(run.facts.Note, run.facts.Status)))
			continue
		}
		if err := readJSONFile(filepath.Join(runDir, "recv.json"), &run.recv); err != nil {
			invalid = append(invalid, fmt.Sprintf("- `%s`：接收端报告不可读（%v）", entry.Name(), err))
			continue
		}
		if err := readJSONFile(filepath.Join(runDir, "send.json"), &run.send); err != nil {
			invalid = append(invalid, fmt.Sprintf("- `%s`：发送端报告不可读（%v）", entry.Name(), err))
			continue
		}
		run.state = steady(run.recv.Samples)
		if run.state == nil {
			invalid = append(invalid, fmt.Sprintf("- `%s`：接收端没有稳定阶段样本", entry.Name()))
			continue
		}
		runs = append(runs, run)
	}
	sort.SliceStable(runs, func(i, j int) bool { return lessPairRuns(runs[i], runs[j]) })
	return runs, invalid, nil
}

func loadMultiRuns(dir string) (runs []multiRun, invalid []string, err error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, nil, err
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		nodes, c, size, ok := splitRunName(entry.Name())
		if !ok || nodes == 0 {
			continue
		}
		runDir := filepath.Join(dir, entry.Name())
		run := multiRun{nodes: nodes, combo: c, size: size}
		if err := readJSONFile(filepath.Join(runDir, "facts.json"), &run.facts); err != nil {
			invalid = append(invalid, fmt.Sprintf("- `%s`：缺少 facts.json（%v）", entry.Name(), err))
			continue
		}
		if run.facts.Status != "OK" {
			invalid = append(invalid, fmt.Sprintf("- `%s`：%s", entry.Name(), orDefault(run.facts.Note, run.facts.Status)))
			continue
		}
		if err := readJSONFile(filepath.Join(runDir, "recv.json"), &run.recv); err != nil {
			invalid = append(invalid, fmt.Sprintf("- `%s`：接收端报告不可读（%v）", entry.Name(), err))
			continue
		}
		runs = append(runs, run)
	}
	sort.SliceStable(runs, func(i, j int) bool { return lessMultiRuns(runs[i], runs[j]) })
	return runs, invalid, nil
}

// csvTable is a CSV file read into memory with its header.
type csvTable struct {
	header []string
	rows   [][]string
}

// column returns the value of the named column of a row, or "" when there is no such column.
func (t csvTable) column(row []string, name string) string {
	for i, h := range t.header {
		if h == name && i < len(row) {
			return row[i]
		}
	}
	return ""
}

// readCSV reads a CSV file with a header row.
func readCSV(path string) (csvTable, error) {
	file, err := os.Open(path)
	if err != nil {
		return csvTable{}, err
	}
	defer file.Close()
	reader := csv.NewReader(file)
	var table csvTable
	if table.header, err = reader.Read(); err != nil {
		return csvTable{}, fmt.Errorf("%s: header: %w", path, err)
	}
	for {
		row, err := reader.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return csvTable{}, fmt.Errorf("%s: %w", path, err)
		}
		table.rows = append(table.rows, row)
	}
	return table, nil
}

// loadPairCSV reads a summary CSV of the pair runner, see writePairCSV, back into runs. They
// carry what the charts need: the combination, the payload size, QPS, throughput, the CPU of
// the receiver and the length of the steady state.
func loadPairCSV(path string) (runs []pairRun, err error) {
	table, err := readCSV(path)
	if err != nil {
		return nil, err
	}
	for i, row := range table.rows {
		run := pairRun{combo: combo{Crypto: table.column(row, "crypto"), Compression: table.column(row, "compression")}}
		state := &steadyState{}
		if run.size, err = strconv.Atoi(table.column(row, "payload_size")); err != nil || run.size <= 0 {
			return nil, fmt.Errorf("%s: row %d: payload_size %q", path, i+2, table.column(row, "payload_size"))
		}
		for _, field := range []struct {
			name   string
			target *float64
		}{
			{"qps", &state.QPS}, {"throughput_Bps", &state.BytesPerSec}, {"steady_sec", &state.Seconds}, {"recv_cpu_percent", &state.CPUPercent},
		} {
			if *field.target, err = strconv.ParseFloat(table.column(row, field.name), 64); err != nil {
				return nil, fmt.Errorf("%s: row %d: %s %q", path, i+2, field.name, table.column(row, field.name))
			}
		}
		if run.combo.Crypto == "" || run.combo.Compression == "" || state.QPS <= 0 {
			return nil, fmt.Errorf("%s: row %d is not a rated run", path, i+2)
		}
		run.state = state
		runs = append(runs, run)
	}
	sort.SliceStable(runs, func(i, j int) bool { return lessPairRuns(runs[i], runs[j]) })
	return runs, nil
}

// loadMultiCSV reads a summary CSV of the multinode runner, see writeMultiCSV, back into its
// valid runs.
func loadMultiCSV(path string) (runs []multiRun, err error) {
	table, err := readCSV(path)
	if err != nil {
		return nil, err
	}
	for i, row := range table.rows {
		if value := table.column(row, "valid"); value != "" && value != "yes" {
			continue
		}
		run := multiRun{combo: combo{Crypto: table.column(row, "crypto"), Compression: table.column(row, "compression")}}
		run.facts.Status = "OK"
		var mbps float64
		if run.nodes, err = strconv.Atoi(table.column(row, "nodes")); err != nil || run.nodes <= 0 {
			return nil, fmt.Errorf("%s: row %d: nodes %q", path, i+2, table.column(row, "nodes"))
		}
		if run.size, err = strconv.Atoi(table.column(row, "payload_size")); err != nil || run.size <= 0 {
			return nil, fmt.Errorf("%s: row %d: payload_size %q", path, i+2, table.column(row, "payload_size"))
		}
		if run.facts.QPS, err = strconv.ParseFloat(table.column(row, "qps"), 64); err != nil {
			return nil, fmt.Errorf("%s: row %d: qps %q", path, i+2, table.column(row, "qps"))
		}
		if mbps, err = strconv.ParseFloat(table.column(row, "mbps"), 64); err != nil {
			return nil, fmt.Errorf("%s: row %d: mbps %q", path, i+2, table.column(row, "mbps"))
		}
		run.facts.ThroughputBps = mbps * unitMB
		runs = append(runs, run)
	}
	sort.SliceStable(runs, func(i, j int) bool { return lessMultiRuns(runs[i], runs[j]) })
	return runs, nil
}

func orDefault(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

// comboRank orders the combinations the way the matrix lists them; others follow by key.
func comboRank(c combo, matrix []combo) (int, string) {
	for i, m := range matrix {
		if m == c {
			return i, ""
		}
	}
	return len(matrix), c.key()
}

// lessPairRuns orders by payload size, then by the order of the single-pair matrix.
func lessPairRuns(a, b pairRun) bool {
	ra, ka := comboRank(a.combo, singlePairCombos())
	rb, kb := comboRank(b.combo, singlePairCombos())
	if a.size != b.size {
		return a.size < b.size
	}
	if ra != rb {
		return ra < rb
	}
	return ka < kb
}

// lessMultiRuns orders by node count, payload size and the order of the multi-node matrix.
func lessMultiRuns(a, b multiRun) bool {
	ra, ka := comboRank(a.combo, multinodeCombos())
	rb, kb := comboRank(b.combo, multinodeCombos())
	if a.nodes != b.nodes {
		return a.nodes < b.nodes
	}
	if a.size != b.size {
		return a.size < b.size
	}
	if ra != rb {
		return ra < rb
	}
	return ka < kb
}

func writeMarkdown(path string, write func(io.Writer) error) error {
	file, err := os.Create(path)
	if err != nil {
		return fmt.Errorf("create %s: %w", path, err)
	}
	if err := write(file); err != nil {
		file.Close()
		return fmt.Errorf("write %s: %w", path, err)
	}
	return file.Close()
}

func writeInvalid(path, title string, invalid []string) error {
	if len(invalid) == 0 {
		return nil
	}
	return writeMarkdown(path, func(w io.Writer) error {
		fmt.Fprintf(w, "#### %s：未计入统计的运行（%d 组）\n\n", title, len(invalid))
		for _, line := range invalid {
			if _, err := fmt.Fprintln(w, line); err != nil {
				return err
			}
		}
		_, err := fmt.Fprintln(w)
		return err
	})
}
