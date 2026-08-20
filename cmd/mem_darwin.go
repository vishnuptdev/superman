//go:build darwin

package main

import "os/exec"

// freeRAMGB reads free memory on macOS via `vm_stat` (no CGo, no external
// dependency - it ships with the OS). ok is false when the command or its
// output could not be parsed - callers must not treat that the same as
// "0 GB free", since that would silently disable the swap-to-disk guard on
// every Mac. Parsing lives in parseVMStat (mem_darwin_parse.go), which is
// platform-neutral and has its own test coverage.
func freeRAMGB() (gb float64, ok bool) {
	out, err := exec.Command("vm_stat").Output()
	if err != nil {
		return 0, false
	}
	return parseVMStat(string(out))
}
