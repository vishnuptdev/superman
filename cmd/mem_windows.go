//go:build windows

package main

import (
	"os/exec"
	"strconv"
	"strings"
)

// freeRAMGB reads free physical memory from Windows, in GB. ok is false when
// the value could not be determined - callers must not treat that the same
// as "0 GB free", since a RAM guard that silently no-ops on a detection
// failure is worse than one that says it could not check.
func freeRAMGB() (gb float64, ok bool) {
	out, err := exec.Command("wmic", "OS", "get", "FreePhysicalMemory").Output()
	if err != nil {
		return 0, false
	}
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "Free") {
			continue
		}
		if kb, err := strconv.ParseFloat(line, 64); err == nil {
			return kb / 1024 / 1024, true
		}
	}
	return 0, false
}
