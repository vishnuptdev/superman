package main

import "testing"

// These test parseVMStat, the pure-parsing half of the macOS RAM check
// (mem_darwin_parse.go). The other half - actually invoking `vm_stat` via
// exec.Command in mem_darwin.go - is //go:build darwin and cannot be run on
// this development machine (Windows), so it has no test here. That is a
// real gap, not a claim of full coverage: this only proves the parser
// handles real vm_stat output correctly, not that macOS's vm_stat still
// looks like this sample or that the exec call itself works.

// realVMStatSample is representative macOS 14 `vm_stat` output (page size
// 16384 on Apple Silicon; the field widths and trailing periods are real,
// not simplified for the test).
const realVMStatSample = `Mach Virtual Memory Statistics: (page size of 16384 bytes)
Pages free:                             65432.
Pages active:                          412345.
Pages inactive:                         98765.
Pages speculative:                        1234.
Pages throttled:                             0.
Pages wired down:                       234567.
Pages purgeable:                          5678.
"Translation faults":                123456789.
Pages copy-on-write:                   1234567.
Pages zero filled:                    45678901.
Pages reactivated:                       12345.
Pages purged:                            23456.
File-backed pages:                      345678.
Anonymous pages:                        165432.
Pages stored in compressor:              98765.
Pages occupied by compressor:            45678.
Decompressions:                          12345.
Compressions:                            23456.
Pageins:                                345678.
Pageouts:                                  123.
Swapins:                                     0.
Swapouts:                                    0.
`

func TestParseVMStat_RealSample(t *testing.T) {
	gb, ok := parseVMStat(realVMStatSample)
	if !ok {
		t.Fatal("expected ok=true on well-formed vm_stat output")
	}
	// (65432 + 98765) pages * 16384 bytes / 1024^3
	want := (65432.0 + 98765.0) * 16384.0 / 1024 / 1024 / 1024
	if gb < want-0.0001 || gb > want+0.0001 {
		t.Errorf("gb = %v, want %v", gb, want)
	}
	if gb <= 0 {
		t.Errorf("expected a positive GB figure, got %v", gb)
	}
}

func TestParseVMStat_MissingPageSize(t *testing.T) {
	text := "Mach Virtual Memory Statistics:\nPages free: 100.\nPages inactive: 50.\n"
	if _, ok := parseVMStat(text); ok {
		t.Error("expected ok=false when the page-size header is missing or unparseable")
	}
}

func TestParseVMStat_MissingFreeLine(t *testing.T) {
	text := "Mach Virtual Memory Statistics: (page size of 4096 bytes)\nPages inactive: 50.\n"
	if _, ok := parseVMStat(text); ok {
		t.Error("expected ok=false when the 'Pages free' line is absent")
	}
}

func TestParseVMStat_MissingInactiveLine(t *testing.T) {
	text := "Mach Virtual Memory Statistics: (page size of 4096 bytes)\nPages free: 100.\n"
	if _, ok := parseVMStat(text); ok {
		t.Error("expected ok=false when the 'Pages inactive' line is absent")
	}
}

func TestParseVMStat_EmptyInput(t *testing.T) {
	if gb, ok := parseVMStat(""); ok {
		t.Errorf("expected ok=false on empty input, got gb=%v ok=true", gb)
	}
}

func TestParseVMStat_GarbageInput(t *testing.T) {
	if gb, ok := parseVMStat("not vm_stat output at all\njust some random text\n"); ok {
		t.Errorf("expected ok=false on unrecognisable input, got gb=%v ok=true", gb)
	}
}

// TestParseVMStat_UnparseablePageCount covers a line present with the
// right label but a non-numeric value where the page count should be -
// malformed rather than absent, a different failure mode than the
// missing-line tests above.
func TestParseVMStat_UnparseablePageCount(t *testing.T) {
	text := "Mach Virtual Memory Statistics: (page size of 4096 bytes)\n" +
		"Pages free: not-a-number.\nPages inactive: 50.\n"
	if _, ok := parseVMStat(text); ok {
		t.Error("expected ok=false when the free-page count is not numeric")
	}
}
