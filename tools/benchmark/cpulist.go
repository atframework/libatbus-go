// Copyright 2026 atframework
//
// CPU lists for pinning: "0", "0-3" or "0,2,4-7".

package main

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// affinityMaskBytes is the size of the affinity mask handed to the kernel, the size of the
// cpu_set_t of glibc; the kernel reads at most its own mask size from it, and any CPUs
// beyond that in the buffer are ignored.
const affinityMaskBytes = 128

// maxPinCPU is the highest CPU number the affinity mask of pin_linux.go can hold.
const maxPinCPU = affinityMaskBytes*8 - 1

// parseCPUList parses a CPU list into its sorted, distinct numbers; an empty list means no
// pinning.
func parseCPUList(spec string) ([]int, error) {
	var cpus []int
	for _, field := range strings.Split(spec, ",") {
		field = strings.TrimSpace(field)
		if field == "" {
			continue
		}
		first, last, isRange := strings.Cut(field, "-")
		if !isRange {
			last = first
		}
		low, err := strconv.Atoi(first)
		if err != nil {
			return nil, fmt.Errorf("%q is not a CPU number", first)
		}
		high, err := strconv.Atoi(last)
		if err != nil {
			return nil, fmt.Errorf("%q is not a CPU number", last)
		}
		if low > high || low < 0 || high > maxPinCPU {
			return nil, fmt.Errorf("CPU range %q is not within 0-%d", field, maxPinCPU)
		}
		for cpu := low; cpu <= high; cpu++ {
			if !slices.Contains(cpus, cpu) {
				cpus = append(cpus, cpu)
			}
		}
	}
	slices.Sort(cpus)
	return cpus, nil
}

// pinToCPUsSpec pins the process to the CPUs of a spec; an empty spec leaves it as it is.
func pinToCPUsSpec(spec string) error {
	cpus, err := parseCPUList(spec)
	if err != nil {
		return err
	}
	return pinToCPUs(cpus)
}

// formatCPUList writes CPU numbers the way the runners print them, e.g. "0,1,2,3".
func formatCPUList(cpus []int) string {
	parts := make([]string, len(cpus))
	for i, cpu := range cpus {
		parts[i] = strconv.Itoa(cpu)
	}
	return strings.Join(parts, ",")
}
