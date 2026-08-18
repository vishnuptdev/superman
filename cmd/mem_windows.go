//go:build windows

package main

import (
	"os/exec"
	"strconv"
	"strings"
)

// freeRAMGB reads free physical memory from Windows, in GB.
func freeRAMGB() float64 {
	out, err := exec.Command("wmic", "OS", "get", "FreePhysicalMemory").Output()
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "Free") {
			continue
		}
		if kb, err := strconv.ParseFloat(line, 64); err == nil {
			return kb / 1024 / 1024
		}
	}
	return 0
}
