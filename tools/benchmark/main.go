// Copyright 2026 atframework
//
// benchmark_node_stream measures how fast libatbus-go nodes move data-transform messages.
// It is the Go counterpart of the C++ benchmark_node_stream_send / _recv tools of libatbus and
// keeps their report format and rating rules, so the results of both can be compared.
//
// Subcommands:
//
//	send        one sender node: floods a receiver with messages of a fixed payload size
//	recv        one receiver node: counts the messages and samples them once per second
//	pair        runner: the single-pair matrix, a receiver and a sender per combination
//	multinode   runner: the multi-node matrix, one receiver and N-1 senders per run
//	report      summarizes runs into CSV tables, markdown fragments and SVG charts
//	version     print the version
//
// Build and run on the machine under test:
//
//	go build -o benchmark_node_stream ./tools/benchmark
//	./benchmark_node_stream pair -out results/linux
//	./benchmark_node_stream multinode -out results/linux_multi
//	./benchmark_node_stream report -pair results/linux -multinode results/linux_multi -out report
package main

import (
	"fmt"
	"os"
	"runtime"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	var code int
	switch os.Args[1] {
	case "send":
		code = runSendCommand(os.Args[2:])
	case "recv":
		code = runRecvCommand(os.Args[2:])
	case "pair":
		code = runPairCommand(os.Args[2:])
	case "multinode":
		code = runMultiCommand(os.Args[2:])
	case "report":
		code = runReportCommand(os.Args[2:])
	case "version":
		fmt.Printf("benchmark_node_stream %s (%s, revision %s)\n", toolVersion, runtime.Version(), buildRevision)
	case "help", "-h", "--help":
		usage()
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n", os.Args[1])
		usage()
		code = 2
	}
	os.Exit(code)
}

func usage() {
	fmt.Fprint(os.Stderr, `usage: benchmark_node_stream <command> [options]

commands:
  send        one sender node: floods a receiver with messages of a fixed payload size
  recv        one receiver node: counts the messages and samples them once per second
  pair        runner: the single-pair matrix, a receiver and a sender per combination
  multinode   runner: the multi-node matrix, one receiver and N-1 senders per run
  report      summarizes runs into CSV tables, markdown fragments and SVG charts
  version     print the version

run "benchmark_node_stream <command> -h" for the options of a command.
`)
}
