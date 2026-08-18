package main

// Graphify integration.
//
// Graphify (github.com/safishamsi/graphify, MIT) builds a real tree-sitter AST
// knowledge graph across 36 languages. It is a far better index than the regex
// one built into foreman, and it answers the question superman was worst at:
// "add rate limiting to the API" names no file, so keyword matching finds
// nothing useful, while a graph query traverses actual call and import edges.
//
// So: use Graphify when it is installed, fall back to the built-in index when
// it is not. superman never requires it, and never breaks without it.

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// graphifyCmd returns how to invoke Graphify on this machine.
//
// pip does not always create the console script - and when it does, the
// Scripts directory is frequently not on PATH on Windows. The Python module
// is installed either way, so fall back to `python -m graphify`, which works
// wherever the package does and needs no PATH surgery.
func graphifyCmd() (string, []string, bool) {
	if p, err := exec.LookPath("graphify"); err == nil {
		return p, nil, true
	}
	for _, py := range []string{"python", "python3", "py"} {
		exe, err := exec.LookPath(py)
		if err != nil {
			continue
		}
		// Confirm the module is actually importable before committing to it.
		check := exec.Command(exe, "-c", "import graphify")
		if check.Run() == nil {
			return exe, []string{"-m", "graphify"}, true
		}
	}
	return "", nil, false
}

// graphifyExec builds a command using whichever invocation works.
func graphifyExec(args ...string) *exec.Cmd {
	bin, prefix, ok := graphifyCmd()
	if !ok {
		return nil
	}
	return exec.Command(bin, append(prefix, args...)...)
}

// HasGraphify reports whether Graphify is available and this project indexed.
func HasGraphify(root string) bool {
	if !GraphifyInstalled() {
		return false
	}
	_, err := os.Stat(filepath.Join(root, "graphify-out", "graph.json"))
	return err == nil
}

// GraphifyInstalled reports whether Graphify can be run at all.
func GraphifyInstalled() bool {
	_, _, ok := graphifyCmd()
	return ok
}

// nodeLine matches Graphify's query output:
//
//	NODE verify_access_token() [src=app/core/security.py loc=L8 community=]
var nodeLine = regexp.MustCompile(`^NODE\s+(\S+)\s+\[src=([^\s\]]*)\s+loc=(\S*)`)

// GraphifyHit is one node from a query result.
type GraphifyHit struct {
	Symbol string
	File   string
	Line   string
	Rank   int // position in the traversal; earlier is more relevant
}

// GraphifyQuery asks the graph a natural-language question.
//
// This is the part that handles a request with no file path. Graphify resolves
// the words to symbols, then walks the real edges out from them - so "the token
// endpoint 500s" reaches the auth route, the security module, and every caller
// between, none of which share a filename with the question.
func GraphifyQuery(root, question string, budget int) ([]GraphifyHit, error) {
	args := []string{"query", question}
	if budget > 0 {
		args = append(args, "--budget", itoa(budget))
	}

	cmd := graphifyExec(args...)
	if cmd == nil {
		return nil, errNotInstalled
	}
	cmd.Dir = root

	done := make(chan struct{})
	var out []byte
	var err error
	go func() {
		out, err = cmd.CombinedOutput()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(45 * time.Second):
		_ = cmd.Process.Kill()
		return nil, errTimeout
	}
	if err != nil && len(out) == 0 {
		return nil, err
	}

	var hits []GraphifyHit
	rank := 0
	for _, l := range strings.Split(string(out), "\n") {
		m := nodeLine.FindStringSubmatch(strings.TrimSpace(l))
		if m == nil {
			continue
		}
		file := strings.TrimSpace(m[2])
		if file == "" {
			continue // external package node, no file of ours
		}
		hits = append(hits, GraphifyHit{
			Symbol: strings.TrimSuffix(m[1], "()"),
			File:   filepath.ToSlash(file),
			Line:   strings.TrimPrefix(m[3], "L"),
			Rank:   rank,
		})
		rank++
	}
	return hits, nil
}

// GraphifyFiles returns the distinct files a query touched, most relevant first.
func GraphifyFiles(root, question string, max int) []string {
	hits, err := GraphifyQuery(root, question, 2000)
	if err != nil {
		return nil
	}
	seen := map[string]int{}
	var order []string
	for _, h := range hits {
		if _, ok := seen[h.File]; !ok {
			order = append(order, h.File)
		}
		// A file with several matching symbols is more relevant than one with
		// a single incidental match.
		seen[h.File]++
	}
	sort.SliceStable(order, func(i, j int) bool { return seen[order[i]] > seen[order[j]] })
	if max > 0 && len(order) > max {
		order = order[:max]
	}
	return order
}

// GraphifyContext renders the symbols and call edges for a prompt.
//
// Sent to the guide instead of whole files: it shows what exists and how it
// connects, which is what a plan needs, at a fraction of the tokens.
func GraphifyContext(root, question string) string {
	cmd := graphifyExec("query", question, "--budget", "1500")
	if cmd == nil {
		return ""
	}
	cmd.Dir = root

	done := make(chan struct{})
	var out []byte
	go func() {
		out, _ = cmd.CombinedOutput()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(45 * time.Second):
		_ = cmd.Process.Kill()
		return ""
	}

	var b strings.Builder
	edges := 0
	for _, l := range strings.Split(string(out), "\n") {
		t := strings.TrimSpace(l)
		// Call and import edges are the useful part: they say how things
		// connect. Containment edges just restate the file listing.
		if strings.HasPrefix(t, "EDGE ") &&
			(strings.Contains(t, "--calls") || strings.Contains(t, "--imports")) {
			if edges >= 25 {
				break
			}
			b.WriteString("  " + compactEdge(t) + "\n")
			edges++
		}
	}
	if edges == 0 {
		return ""
	}
	return b.String()
}

// compactEdge strips Graphify's provenance tags, which are useful to a human
// auditing the graph but pure noise in a prompt.
var edgeRe = regexp.MustCompile(`^EDGE\s+(\S+)\s+--(\w+)\s+\[[^\]]*\]-->\s+(\S+)(?:\s+at=(\S+))?`)

func compactEdge(l string) string {
	m := edgeRe.FindStringSubmatch(l)
	if m == nil {
		return l
	}
	s := m[1] + " " + m[2] + " " + m[3]
	if m[4] != "" {
		s += "  (" + m[4] + ")"
	}
	return s
}

// EnsureGraphifyIndex builds or refreshes the index.
//
// `update` both builds and refreshes, needs no LLM, and exists in every
// version - unlike `extract`, which is undocumented and missing from older
// releases. --no-cluster skips the community-labelling step, which is the only
// part that would want an API key.
func EnsureGraphifyIndex(root string, rebuild bool) error {
	args := []string{"update", ".", "--no-cluster"}
	if rebuild {
		args = append(args, "--force")
	}
	cmd := graphifyExec(args...)
	if cmd == nil {
		return errNotInstalled
	}
	cmd.Dir = root

	done := make(chan struct{})
	var err error
	var out []byte
	go func() {
		out, err = cmd.CombinedOutput()
		close(done)
	}()
	select {
	case <-done:
		if err != nil {
			// "exit status 1" tells you nothing. Show what graphify said.
			msg := strings.TrimSpace(string(out))
			if msg == "" {
				return err
			}
			return fmt.Errorf("%s", trunc(msg, 500))
		}
		return nil
	case <-time.After(10 * time.Minute):
		_ = cmd.Process.Kill()
		return errTimeout
	}
}

var errTimeout = &timeoutErr{}
var errNotInstalled = &notInstalledErr{}

type notInstalledErr struct{}

func (e *notInstalledErr) Error() string {
	return "graphify is not installed - run: superman graphify install"
}

type timeoutErr struct{}

func (e *timeoutErr) Error() string { return "graphify timed out" }

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

// GraphifyAffected asks which nodes a change to X would impact.
//
// This is Graphify's own reverse traversal - real edges walked backwards -
// and it is strictly better than the regex impact analysis built into
// superman, so prefer it whenever Graphify is present.
func GraphifyAffected(root, symbol string, depth int) []string {
	if depth <= 0 {
		depth = 2
	}
	cmd := graphifyExec("affected", symbol, "--depth", itoa(depth))
	if cmd == nil {
		return nil
	}
	cmd.Dir = root

	done := make(chan struct{})
	var out []byte
	go func() {
		out, _ = cmd.CombinedOutput()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		_ = cmd.Process.Kill()
		return nil
	}

	var files []string
	for _, l := range strings.Split(string(out), "\n") {
		m := nodeLine.FindStringSubmatch(strings.TrimSpace(l))
		if m == nil {
			continue
		}
		if f := strings.TrimSpace(m[2]); f != "" {
			files = appendUnique(files, filepath.ToSlash(f))
		}
	}
	return files
}
