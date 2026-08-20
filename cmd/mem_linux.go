//go:build linux

package main

import (
	"os"
	"strconv"
	"strings"
)

// freeRAMGB reads MemAvailable from /proc/meminfo, in GB. ok is false when
// the file cannot be read or parsed - callers must not treat that the same
// as "0 GB free".
func freeRAMGB() (gb float64, ok bool) {
	b, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0, false
	}
	for _, line := range strings.Split(string(b), "\n") {
		if !strings.HasPrefix(line, "MemAvailable:") {
			continue
		}
		f := strings.Fields(line)
		if len(f) >= 2 {
			if kb, err := strconv.ParseFloat(f[1], 64); err == nil {
				return kb / 1024 / 1024, true
			}
		}
	}
	return 0, false
}
