package main

import (
	"regexp"
	"strconv"
	"strings"
)

var vmStatPageSizeRe = regexp.MustCompile(`page size of (\d+) bytes`)

// parseVMStat turns macOS `vm_stat` output into free GB. Split out from
// mem_darwin.go (which is //go:build darwin, so it cannot be exercised by
// `go test` on this development machine) so the parsing logic - the part
// most likely to break on a vm_stat output format change - has real test
// coverage regardless of what OS runs the test suite. The exec.Command
// call itself is not covered here; that part can only be verified on
// actual macOS.
//
// "Free" alone undercounts what is actually usable: macOS aggressively
// caches in pages it labels "inactive", which the kernel reclaims on
// demand without touching swap. Free + inactive pages is the same
// approximation Activity Monitor and most memory-pressure tooling use for
// "available".
func parseVMStat(text string) (gb float64, ok bool) {
	m := vmStatPageSizeRe.FindStringSubmatch(text)
	if len(m) < 2 {
		return 0, false
	}
	pageSize, err := strconv.ParseFloat(m[1], 64)
	if err != nil || pageSize <= 0 {
		return 0, false
	}

	free, ok1 := vmStatPages(text, "Pages free")
	inactive, ok2 := vmStatPages(text, "Pages inactive")
	if !ok1 || !ok2 {
		return 0, false
	}

	return (free + inactive) * pageSize / 1024 / 1024 / 1024, true
}

func vmStatPages(text, label string) (float64, bool) {
	for _, line := range strings.Split(text, "\n") {
		if !strings.HasPrefix(line, label) {
			continue
		}
		f := strings.Fields(strings.TrimSuffix(strings.TrimSpace(line), "."))
		if len(f) < 2 {
			return 0, false
		}
		// The label itself can contain spaces ("Pages free:"), so the page
		// count is always the last field, not the second.
		n, err := strconv.ParseFloat(f[len(f)-1], 64)
		if err != nil {
			return 0, false
		}
		return n, true
	}
	return 0, false
}
