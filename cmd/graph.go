package main

// Symbol index and call graph.
//
// Purpose: answer "if I change this function, what else breaks?" before the
// change is planned, rather than after it ships. A keyword search finds files
// that MENTION a word; a call graph finds files that DEPEND on a definition.
// Those are different sets, and the second one is the one that breaks.
//
// Go files are parsed with go/ast (standard library, zero dependencies) for
// accurate symbol extraction and real call-expression edges. Every other
// language stays regex-based: a proper parser per language would mean a
// parser dependency for each one, and the regex path only has to be good
// enough to point the guide at the right files - it never decides anything
// on its own.

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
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
	// Def is the rendered definition line (signature, not body) - what the
	// repo map shows the guide instead of the symbol name alone. Populated
	// for both the go/ast path and the regex path; omitted from the graph's
	// JSON persistence since Impact/ContextFor never needed it before and
	// re-deriving it from File+Line on load is cheap when it is needed.
	Def string `json:"-"`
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

	// astUses accumulates go/ast call-expression edges keyed by (calling
	// file, called name). It cannot be merged into g.Uses until pass 2,
	// once the full cross-file `defined` set is known - a Go file calling
	// fmt.Println or len() would otherwise register a false edge for a
	// symbol nothing in the project actually defines.
	type astUse struct{ file, name string }
	var astUses []astUse

	// Pass 1: definitions. Go files go through go/ast for accurate symbol
	// extraction (real parsing, not pattern matching against source text);
	// every other language keeps the regex path, which only has to be good
	// enough to point at the right file, not parse it correctly.
	for _, f := range rm.Files {
		ext := strings.ToLower(filepath.Ext(f.Path))
		raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(f.Path)))
		if err != nil {
			continue
		}
		lines := strings.Split(string(raw), "\n")

		if ext == ".go" {
			syms, uses, ok := astSymbolsAndUses(f.Path, raw)
			if ok {
				bodies = append(bodies, fileBody{f.Path, lines})
				g.Symbols = append(g.Symbols, syms...)
				for name := range uses {
					astUses = append(astUses, astUse{f.Path, name})
				}
				continue
			}
			// Parse failure (rare - a file mid-edit, or invalid syntax):
			// fall through to the regex path below rather than skip the
			// file entirely.
		}

		pats := patternsFor(ext)
		if pats == nil {
			continue
		}
		bodies = append(bodies, fileBody{f.Path, lines})

		for i, l := range lines {
			for _, p := range pats {
				if m := p.re.FindStringSubmatch(l); m != nil {
					name := m[1]
					// Private helpers and one-letter names are noise.
					if len(name) < 3 || strings.HasPrefix(name, "__") {
						continue
					}
					g.Symbols = append(g.Symbols, Symbol{name, p.kind, f.Path, i + 1, strings.TrimSpace(l)})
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
	// word (or a stdlib/builtin call) never becomes a false edge.
	defined := map[string]string{} // name -> defining file
	for _, s := range g.Symbols {
		if _, seen := defined[s.Name]; !seen {
			defined[s.Name] = s.File
		}
	}

	for _, u := range astUses {
		if defFile, ok := defined[u.name]; ok && defFile != u.file {
			g.Uses[u.name] = appendUnique(g.Uses[u.name], u.file)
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

// astSymbolsAndUses parses one Go file and returns its top-level definitions
// (functions, methods, types, and package-level const/var groups) plus the
// set of names its code calls or references - a real parse instead of
// pattern matching against source text, so a symbol embedded in a string or
// comment can never be mistaken for a definition or a call.
//
// The returned uses set is unfiltered (it includes calls to stdlib and
// builtin functions, since this function has no visibility into what the
// rest of the project defines) - BuildGraph's pass 2 intersects it against
// the full cross-file symbol table before turning any of it into a real
// graph edge.
//
// The third return value is false on a parse failure (e.g. a file mid-edit
// with invalid syntax), telling the caller to fall back to the regex path
// rather than silently drop the file from the index.
func astSymbolsAndUses(path string, src []byte) ([]Symbol, map[string]bool, bool) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, src, parser.SkipObjectResolution)
	if err != nil {
		return nil, nil, false
	}

	lines := strings.Split(string(src), "\n")
	lineOf := func(pos token.Pos) string {
		p := fset.Position(pos)
		if p.Line < 1 || p.Line > len(lines) {
			return ""
		}
		return strings.TrimSpace(lines[p.Line-1])
	}

	var symbols []Symbol
	defined := map[string]bool{}
	addSymbol := func(name, kind string, pos token.Pos) {
		if len(name) < 3 || name == "_" {
			return // one/two-letter and blank names are noise, matching the regex path
		}
		line := fset.Position(pos).Line
		symbols = append(symbols, Symbol{name, kind, path, line, lineOf(pos)})
		defined[name] = true
	}

	for _, decl := range f.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			addSymbol(d.Name.Name, "func", d.Pos())
		case *ast.GenDecl:
			switch d.Tok {
			case token.TYPE:
				for _, spec := range d.Specs {
					if ts, ok := spec.(*ast.TypeSpec); ok {
						addSymbol(ts.Name.Name, "class", ts.Pos())
					}
				}
			case token.CONST, token.VAR:
				for _, spec := range d.Specs {
					if vs, ok := spec.(*ast.ValueSpec); ok {
						for _, n := range vs.Names {
							addSymbol(n.Name, "const", vs.Pos())
						}
					}
				}
			}
		}
	}

	uses := map[string]bool{}
	ast.Inspect(f, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		var name string
		switch fn := call.Fun.(type) {
		case *ast.Ident:
			name = fn.Name
		case *ast.SelectorExpr:
			name = fn.Sel.Name
		}
		if name != "" && !defined[name] {
			// Only record calls to symbols NOT defined in this same file -
			// a definition is not a usage, matching BuildGraph's own rule.
			uses[name] = true
		}
		return true
	})

	return symbols, uses, true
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
