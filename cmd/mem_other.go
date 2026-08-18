//go:build !windows

package main

import (
	"os"
	"strconv"
	"strings"
)

func freeRAMGB() float64 {
	b, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(b), "\n") {
		if !strings.HasPrefix(line, "MemAvailable:") {
			continue
		}
		f := strings.Fields(line)
		if len(f) >= 2 {
			if kb, err := strconv.ParseFloat(f[1], 64); err == nil {
				return kb / 1024 / 1024
			}
		}
	}
	return 0
}
