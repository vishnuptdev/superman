//go:build windows

package main

import (
	"os/exec"
	"strings"
)

// writeClipboard uses clip.exe, which ships with Windows.
func writeClipboard(s string) error {
	cmd := exec.Command("cmd", "/c", "clip")
	cmd.Stdin = strings.NewReader(s)
	return cmd.Run()
}
