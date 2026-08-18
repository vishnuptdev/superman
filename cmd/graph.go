package main

// Symbol index and call graph.
//
// Purpose: answer "if I change this function, what else breaks?" before the
// change is planned, rather than after it ships. A keyword search finds files
// that MENTION a word; a call graph finds files that DEPEND on a definition.
// Those are different sets, and the second one is the one that breaks.
//
// Deliberately regex-based rather than a real parser. A proper AST per
// language would be more accurate, but it would mean a parser dependency for
// every language, and this only has to be good enough to point the guide at
// the right files - it never decides anything on its own.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Symbol is a definition found in the codebase.
type Symbol struct {
	Name string `json:"name"`
	Kind string `json:"kind"` // func | class | const
	File string `json:"file"`
	Line int    `json:"line"`
}

// Graph is the persisted index.
type Graph struct {
	Built   string              `json:"built"`
	Files   int                 `json:"files"`
	Symbols []Symbol            `json:"symbols"`
	Uses    map[string][]string `json:"uses"`    // symbol -> files that reference it
	Imports map[string][]string `json:"imports"` // file -> files it imports
}

func graphPath(root string) string {
	return filepath.Join(root, ".ai", "graph.json")
}

var defPatterns = map[string][]struct {
	re   *regexp.Regexp
	kind string
}{
	".py": {
		{regexp.MustCompile(`^\s*(?:async\s+)?def\s+(\w+)`), "func"},
		{regexp.MustCompile(`^\s*class\s+(\w+)`), "class"},
		{regexp.MustCompile(`^([A-Z][A-Z0-9_]{2,})\s*[:=]`), "const"},
	},
	".go": {
		{regexp.MustCompile(`^func\s+(?:\([^)]*\)\s*)?(\w+)`), "func"},
		{regexp.MustCompile(`^type\s+(\w+)`), "class"},
	},
	".ts": {
		{regexp.MustCompile(`^\s*(?:export\s+)?(?:async\s+)?function\s+(\w+)`), "func"},
		{regexp.MustCompile(`^\s*(?:export\s+)?class\s+(\w+)`), "class"},
		{regexp.MustCompile(`^\s*(?:export\s+)?(?:const|let)\s+(\w+)\s*[:=]\s*(?:async\s*)?\(`), "func"},
		{regexp.MustCompile(`^\s*(?:export\s+)?(?:interface|type|enum)\s+(\w+)`), "class"},
	},
	".java": {
		{regexp.MustCompile(`^\s*(?:public|private|protected).*?\s(\w+)\s*\(`), "func"},
		{regexp.MustCompile(`^\s*(?:public\s+)?(?:class|interface|enum|record)\s+(\w+)`), "class"},
	},
	".rs": {
		{regexp.MustCompile(`^\s*(?:pub\s+)?(?:async\s+)?fn\s+(\w+)`), "func"},
		{regexp.MustCompile(`^\s*(?:pub\s+)?(?:struct|enum|trait)\s+(\w+)`), "class"},
	},
}

func patternsFor(ext string) []struct {
	re   *regexp.Regexp
	kind string
} {
	switch ext {
	case ".tsx", ".js", ".jsx", ".mjs":
		return defPatterns[".ts"]
	case ".kt":
		return defPatterns[".java"]
	}
	return defPatterns[ext]
}

var importPatterns = []*regexp.Regexp{
	regexp.MustCompile(`^\s*from\s+([\w.]+)\s+import`),        // python
	regexp.MustCompile(`^\s*import\s+([\w.]+)`),               // python / java / go
	regexp.MustCompile(`^\s*import\s+.*?from\s+['"]([^'"]+)`), // js/ts
	regexp.MustCompile(`^\s*(?:const|let)\s+.*?require\(['"]([^'"]+)`),
}

// BuildGraph indexes the repository.
func BuildGraph(root string, rm *RepoMap) (*Graph, error) {
	g := &Graph{
		Built:   time.Now().UTC().Format(time.RFC3339),
		Files:   len(rm.Files),
		Uses:    map[string][]string{},
		Imports: map[string][]string{},
	}

	type fileBody struct {
		path  string
		lines []string
	}
	var bodies []fileBody

	// Pass 1: definitions.
	for _, f := range rm.Files {
		ext := strings.ToLower(filepath.Ext(f.Path))
		pats := patternsFor(ext)
		if pats == nil {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(f.Path)))
		if err != nil {
			continue
		}
		lines := strings.Split(string(raw), "\n")
		bodies = append(bodies, fileBody{f.Path, lines})

		for i, l := range lines {
			for _, p := range pats {
				if m := p.re.FindStringSubmatch(l); m != nil {
					name := m[1]
					// Private helpers and one-letter names are noise.
					if len(name) < 3 || strings.HasPrefix(name, "__") {
						continue
					}
					g.Symbols = append(g.Symbols, Symbol{name, p.kind, f.Path, i + 1})
					break
				}
			}
			for _, ip := range importPatterns {
				if m := ip.FindStringSubmatch(l); m != nil {
					g.Imports[f.Path] = appendUnique(g.Imports[f.Path], m[1])
					break
				}
			}
		}
	}

	// Pass 2: usages. Only for symbols we actually found, so a common English
	// word never becomes a false edge.
	defined := map[string]string{} // name -> defining file
	for _, s := range g.Symbols {
		if _, seen := defined[s.Name]; !seen {
			defined[s.Name] = s.File
		}
	}

	for _, b := range bodies {
		for name, defFile := range defined {
			if b.path == defFile {
				continue // a definition is not a usage
			}
			for _, l := range b.lines {
				if !strings.Contains(l, name) {
					continue
				}
				// Require a word boundary so "get" does not match "target".
				if usesSymbol(l, name) {
					g.Uses[name] = appendUnique(g.Uses[name], b.path)
					break
				}
			}
		}
	}

	sort.Slice(g.Symbols, func(i, j int) bool {
		if g.Symbols[i].File != g.Symbols[j].File {
			return g.Symbols[i].File < g.Symbols[j].File
		}
		return g.Symbols[i].Line < g.Symbols[j].Line
	})
	return g, nil
}

func usesSymbol(line, name string) bool {
	idx := 0
	for {
		i := strings.Index(line[idx:], name)
		if i < 0 {
			return false
		}
		i += idx
		beforeOK := i == 0 || !isIdentChar(line[i-1])
		after := i + len(name)
		afterOK := after >= len(line) || !isIdentChar(line[after])
		if beforeOK && afterOK {
			return true
		}
		idx = i + 1
	}
}

func isIdentChar(b byte) bool {
	return b == '_' || (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

func appendUnique(s []string, v string) []string {
	for _, e := range s {
		if e == v {
			return s
		}
	}
	return append(s, v)
}

func (g *Graph) Save(root string) error {
	if err := os.MkdirAll(filepath.Join(root, ".ai"), 0o755); err != nil {
		return err
	}
	b, err := json.Marshal(g)
	if err != nil {
		return err
	}
	return os.WriteFile(graphPath(root), b, 0o644)
}

func LoadGraph(root string) (*Graph, error) {
	raw, err := os.ReadFile(graphPath(root))
	if err != nil {
		return nil, err
	}
	var g Graph
	if err := json.Unmarshal(raw, &g); err != nil {
		return nil, err
	}
	return &g, nil
}

// Stale reports whether the index predates the newest source file.
//
// The tolerance matters: Built is stored to whole-second precision, so a file
// written in the same second as the build looks newer than it and the index
// would rebuild on every single command.
func (g *Graph) Stale(root string, rm *RepoMap) bool {
	built, err := time.Parse(time.RFC3339, g.Built)
	if err != nil {
		return true
	}
	cutoff := built.Add(2 * time.Second)
	for _, f := range rm.Files {
		st, err := os.Stat(filepath.Join(root, filepath.FromSlash(f.Path)))
		if err == nil && st.ModTime().After(cutoff) {
			return true
		}
	}
	return false
}

// SymbolsIn returns the definitions in one file.
func (g *Graph) SymbolsIn(file string) []Symbol {
	var out []Symbol
	for _, s := range g.Symbols {
		if s.File == file {
			out = append(out, s)
		}
	}
	return out
}

// Impact returns the files that would be affected by changing a file: anything
// referencing a symbol defined there.
//
// This is what a keyword search cannot do. Searching for "verify_access_token"
// finds files containing that string; this finds files that DEPEND on it - and
// tells the guide it must update them in the same change.
func (g *Graph) Impact(file string) map[string][]string {
	affected := map[string][]string{} // file -> symbols it uses from this one
	for _, s := range g.SymbolsIn(file) {
		for _, user := range g.Uses[s.Name] {
			affected[user] = appendUnique(affected[user], s.Name)
		}
	}
	return affected
}

// ImpactOf returns the files that reference a named symbol.
func (g *Graph) ImpactOf(symbol string) []string {
	return g.Uses[symbol]
}

// ContextFor renders the impact section for a guide prompt.
//
// Deliberately terse: the value is knowing WHICH files and WHICH symbol, not
// prose about it. A hundred tokens here can prevent a broken caller.
func (g *Graph) ContextFor(files []string) string {
	var b strings.Builder
	for _, f := range files {
		impact := g.Impact(f)
		if len(impact) == 0 {
			continue
		}
		fmt.Fprintf(&b, "\nChanging %s affects:\n", f)
		n := 0
		for user, syms := range impact {
			if n >= 12 {
				fmt.Fprintf(&b, "  ...and %d more files\n", len(impact)-n)
				break
			}
			fmt.Fprintf(&b, "  %s  (uses %s)\n", user, strings.Join(syms, ", "))
			n++
		}
	}
	return b.String()
}
