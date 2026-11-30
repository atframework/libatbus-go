// Copyright 2026 atframework
//
// The report subcommand: reads the result directories of the pair and multinode runners and
// writes what the benchmark report is built from — summary CSV files, markdown tables and
// static SVG charts.
//
//	usage: benchmark_node_stream report -out <dir> [-pair <dir>[=<label>]]... [-multinode <dir>[=<label>]]... [-compare <a>:<b>]
//
// A pair directory holds one sub-directory per combination (crypto__compression__size) with
// recv.json, send.json and facts.json; a multinode directory holds n<nodes>__<name>. Runs whose
// facts.json does not say OK are listed apart and stay out of the tables and charts.

package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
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
	compare      [2]string
	charts       bool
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
	var pairSpecs, multiSpecs []string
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
	fs.StringVar(&compare, "compare", "", "labels of two pair directories to compare, <before>:<after>; the first two by default")
	fs.BoolVar(&opts.charts, "charts", true, "render the SVG charts")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "usage: benchmark_node_stream report -out <dir> [-pair <dir>[=<label>]]... [-multinode <dir>[=<label>]]...")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if opts.outDir == "" || (len(pairSpecs) == 0 && len(multiSpecs) == 0) {
		fmt.Fprintln(os.Stderr, "report: -out and at least one of -pair / -multinode are required")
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
	if compare != "" {
		before, after, ok := strings.Cut(compare, ":")
		if !ok {
			fmt.Fprintln(os.Stderr, "report: -compare wants <before>:<after>")
			return 2
		}
		opts.compare = [2]string{before, after}
	} else if len(opts.pairDirs) >= 2 {
		opts.compare = [2]string{opts.pairDirs[0].label, opts.pairDirs[1].label}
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
		if err := writeInvalid(filepath.Join(opts.outDir, "pair_"+dir.label+"_invalid.md"), "单对基线 "+dir.label, invalid); err != nil {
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
	if opts.charts {
		if err := drawBaselineCharts(opts.outDir, opts.pairDirs, pairRuns); err != nil {
			failed = true
		}
	}
	if opts.compare[0] != "" {
		before, after := pairRuns[opts.compare[0]], pairRuns[opts.compare[1]]
		if before == nil || after == nil {
			fmt.Fprintf(os.Stderr, "report: -compare labels %q and %q must name loaded pair directories\n", opts.compare[0], opts.compare[1])
			failed = true
		} else {
			name := "compare_" + opts.compare[0] + "_vs_" + opts.compare[1] + ".md"
			if err := writeMarkdown(filepath.Join(opts.outDir, name), func(w io.Writer) error {
				return writeComparison(w, opts.compare[0], opts.compare[1], before, after)
			}); err != nil {
				failed = true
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
