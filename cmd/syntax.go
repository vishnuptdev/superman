package main

// Syntax validation of a proposed edit, BEFORE it is shown or written.
//
// A small model will happily produce something that is not valid code at all -
// inserting `try:` above a docstring, unbalanced brackets, a truncated
// function. Catching that after writing means a broken working tree and a fix
// loop trying to repair damage it should never have caused. Checking the
// candidate first costs milliseconds and keeps invalid code off disk entirely.

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// CheckSyntax validates candidate content for a file path. It returns nil if
// the content is valid, or if this file type has no available checker -
// silence is never treated as failure.
func CheckSyntax(path, content string) error {
	ext := strings.ToLower(filepath.Ext(path))

	tmp, err := os.CreateTemp("", "superman-*"+ext)
	if err != nil {
		return nil // cannot check; do not block
	}
	name := tmp.Name()
	defer os.Remove(name)

	if _, err := tmp.WriteString(content); err != nil {
		tmp.Close()
		return nil
	}
	tmp.Close()

	var args []string
	switch ext {
	case ".py":
		args = []string{"python", "-c",
			"import ast,sys; ast.parse(open(sys.argv[1],encoding='utf-8').read())", name}
	case ".js", ".jsx", ".mjs", ".cjs":
		args = []string{"node", "--check", name}
	case ".json":
		return checkJSONText(content)
	case ".go":
		args = []string{"gofmt", "-e", name}
	case ".rb":
		args = []string{"ruby", "-c", name}
	case ".php":
		args = []string{"php", "-l", name}
	default:
		// No checker for this type. Fall back to a bracket balance test,
		// which catches the most common truncation damage in any language.
		return checkBalanced(content)
	}

	if _, err := exec.LookPath(args[0]); err != nil {
		return checkBalanced(content) // tool not installed
	}

	ctxArgs := args
	if runtime.GOOS == "windows" && args[0] == "node" {
		ctxArgs = append([]string{"cmd", "/c"}, args...)
	}

	cmd := exec.Command(ctxArgs[0], ctxArgs[1:]...)
	done := make(chan error, 1)
	if err := cmd.Start(); err != nil {
		return nil
	}
	go func() { done <- cmd.Wait() }()

	var out []byte
	select {
	case err := <-done:
		if err == nil {
			return nil
		}
	case <-time.After(15 * time.Second):
		_ = cmd.Process.Kill()
		return nil // checker hung; do not block on it
	}

	// Re-run capturing output so the error message is useful to the model.
	c2 := exec.Command(ctxArgs[0], ctxArgs[1:]...)
	out, _ = c2.CombinedOutput()
	msg := strings.TrimSpace(string(out))
	msg = strings.ReplaceAll(msg, name, filepath.Base(path))
	msg = usefulPart(msg)
	if msg == "" {
		msg = "the file is not valid " + strings.TrimPrefix(ext, ".")
	}
	return fmt.Errorf("%s", truncLines(msg, 6))
}

func checkJSONText(s string) error {
	depth := 0
	inStr, esc := false, false
	for _, c := range s {
		switch {
		case esc:
			esc = false
		case c == '\\' && inStr:
			esc = true
		case c == '"':
			inStr = !inStr
		case inStr:
		case c == '{' || c == '[':
			depth++
		case c == '}' || c == ']':
			depth--
			if depth < 0 {
				return fmt.Errorf("unbalanced brackets")
			}
		}
	}
	if depth != 0 {
		return fmt.Errorf("unbalanced brackets - the content looks truncated")
	}
	return nil
}

// checkBalanced is the language-agnostic fallback. It will not catch a
// misplaced keyword, but it reliably catches truncation, which is the most
// common way a small model damages a file.
func checkBalanced(s string) error {
	var stack []rune
	pairs := map[rune]rune{')': '(', ']': '[', '}': '{'}

	inStr := false
	var quote rune
	esc := false
	inLineComment := false

	for _, c := range s {
		switch {
		case inLineComment:
			if c == '\n' {
				inLineComment = false
			}
		case esc:
			esc = false
		case inStr:
			if c == '\\' {
				esc = true
			} else if c == quote {
				inStr = false
			}
		case c == '"' || c == '\'' || c == '`':
			inStr, quote = true, c
		case c == '#':
			inLineComment = true
		case c == '(' || c == '[' || c == '{':
			stack = append(stack, c)
		case c == ')' || c == ']' || c == '}':
			if len(stack) == 0 || stack[len(stack)-1] != pairs[c] {
				return fmt.Errorf("unbalanced %q - the edit looks malformed", string(c))
			}
			stack = stack[:len(stack)-1]
		}
	}
	if len(stack) > 0 {
		return fmt.Errorf("unclosed %q - the edit looks truncated", string(stack[len(stack)-1]))
	}
	return nil
}

func truncLines(s string, n int) string {
	lines := strings.Split(s, "\n")
	if len(lines) <= n {
		return s
	}
	return strings.Join(lines[:n], "\n") + " ..."
}

// usefulPart strips interpreter noise so the model sees the actual problem.
// "Traceback (most recent call last):" tells it nothing; the SyntaxError line
// and the offending source line tell it everything.
func usefulPart(msg string) string {
	lines := strings.Split(msg, "\n")
	for i, l := range lines {
		t := strings.TrimSpace(l)
		if strings.Contains(t, "SyntaxError") || strings.Contains(t, "IndentationError") ||
			strings.Contains(t, "expected") || strings.Contains(t, "invalid syntax") {
			start := i - 2
			if start < 0 {
				start = 0
			}
			return strings.Join(lines[start:], "\n")
		}
	}
	// Drop a leading traceback header if nothing more specific was found.
	var kept []string
	for _, l := range lines {
		if strings.HasPrefix(strings.TrimSpace(l), "Traceback") {
			continue
		}
		if strings.Contains(l, "ast.parse") || strings.Contains(l, "<string>") {
			continue
		}
		kept = append(kept, l)
	}
	return strings.TrimSpace(strings.Join(kept, "\n"))
}
