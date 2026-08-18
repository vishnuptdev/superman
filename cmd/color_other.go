//go:build !windows

package main

// Unix terminals handle ANSI without any setup.
func enableVirtualTerminal() bool { return true }
