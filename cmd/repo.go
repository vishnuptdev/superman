package main

import (
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"time"
)

var skipDirs = map[string]bool{
	".git": true, "node_modules": true, "vendor": true, "target": true,
	"build": true, "dist": true, ".venv": true, "venv": true, "__pycache__": true,
	".gradle": true, ".idea": true, ".vscode": true, "bin": true, "obj": true,
	".next": true, ".cache": true, ".ai": true, ".terraform": true,
	// Tool output directories. Indexing a graph of your code as if it were
	// your code produces nonsense candidates - a cache file is not a source
	// file, however much JSON it contains.
	"coverage": true, ".pytest_cache": true,
	".mypy_cache": true, ".ruff_cache": true, "htmlcov": true, ".tox": true,
}

var codeExt = map[string]bool{
	".go": true, ".py": true, ".ts": true, ".tsx": true, ".js": true, ".jsx": true,
	".java": true, ".kt": true, ".rs": true, ".cs": true, ".rb": true, ".php": true,
	".c": true, ".cpp": true, ".h": true, ".hpp": true, ".swift": true, ".dart": true,
	".sql": true, ".sh": true, ".yaml": true, ".yml": true, ".json": true, ".md": true,
}

// RepoMap is a cheap structural view of a project.
//
// This is the core token trick. The guide model needs to know what EXISTS and
// where, not what every file says. A map of 500 files costs a few thousand
// tokens; the files themselves would cost hundreds of thousands. The guide
// reads full contents only for the handful of files it actually picks.
type RepoMap struct {
	Root  string
	Files []FileInfo
}

type FileInfo struct {
	Path  string // relative, forward slashes
	Size  int64
	Lines int
}

func BuildRepoMap(root string) (*RepoMap, error) {
	rm := &RepoMap{Root: root}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if skipDirs[d.Name()] || strings.HasPrefix(d.Name(), ".") && d.Name() != "." {
				if d.Name() != "." {
					return filepath.SkipDir
				}
			}
			return nil
		}
		ext := strings.ToLower(filepath.Ext(p))
		if !codeExt[ext] {
			return nil
		}
		info, err := d.Info()
		if err != nil || info.Size() > 1<<20 { // skip files over 1 MB
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		rm.Files = append(rm.Files, FileInfo{
			Path: filepath.ToSlash(rel),
			Size: info.Size(),
		})
		return nil
	})
	sort.Slice(rm.Files, func(i, j int) bool { return rm.Files[i].Path < rm.Files[j].Path })
	return rm, err
}

// Tree renders the map compactly for a prompt.
func (rm *RepoMap) Tree(max int) string {
	var b strings.Builder
	n := len(rm.Files)
	if max > 0 && n > max {
		n = max
	}
	for i := 0; i < n; i++ {
		fmt.Fprintf(&b, "%s (%dB)\n", rm.Files[i].Path, rm.Files[i].Size)
	}
	if len(rm.Files) > n {
		fmt.Fprintf(&b, "...and %d more files\n", len(rm.Files)-n)
	}
	return b.String()
}

// Scored is a candidate file with its relevance score.
type Scored struct {
	Path  string
	Score int
}

// Grep ranks files by how strongly they match the request.
//
// The cutoff is RELATIVE, not a fixed count. If the best file scores 50 and
// the fifth scores 2, the fifth is noise and sending it costs real money for
// nothing. Taking a fixed "top 8" was burning ~3,600 tokens per task on files
// that had no connection to the request.
func (rm *RepoMap) GrepScored(terms []string, max int) []Scored {
	type doc struct {
		path string
		low  string
		base string
	}
	var docs []doc
	for _, f := range rm.Files {
		raw, err := os.ReadFile(filepath.Join(rm.Root, filepath.FromSlash(f.Path)))
		if err != nil {
			continue
		}
		docs = append(docs, doc{f.Path, strings.ToLower(string(raw)),
			strings.ToLower(pathBase(f.Path))})
	}
	if len(docs) == 0 {
		return nil
	}

	// Weight each term by how RARE it is. A word appearing in most files
	// ("app" in a project where everything lives under app/) tells us nothing
	// about which file to open, and letting it score pulls in random files.
	weight := map[string]float64{}
	for _, t := range terms {
		t = strings.ToLower(strings.TrimSpace(t))
		if len(t) < 3 {
			continue
		}
		df := 0
		for _, d := range docs {
			if strings.Contains(d.low, t) || strings.Contains(d.base, t) {
				df++
			}
		}
		frac := float64(df) / float64(len(docs))
		switch {
		case df == 0:
			weight[t] = 0
		case frac > 0.6:
			weight[t] = 0.05 // near-useless
		case frac > 0.3:
			weight[t] = 0.4
		default:
			weight[t] = 1.0 // rare and therefore informative
		}
	}

	var hits []Scored
	for _, d := range docs {
		score := 0.0
		for t, w := range weight {
			if w == 0 {
				continue
			}
			score += w * float64(strings.Count(d.low, t))
			// Match on the FILENAME only, never the directory path, or every
			// file under app/ scores for the word "app".
			if strings.Contains(d.base, t) {
				score += w * 30
			}
		}
		if score > 0 {
			// Round rather than truncate: a weight of 1.0 on a single
			// occurrence is a real, if modest, score (1) - int() truncation
			// on fractional weights (0.4, 0.05) was losing that distinction
			// before the cutoff below even runs. A near-useless term
			// (weight 0.05) can still round to 0 in a document where it is
			// the ONLY match - that document never contributed a real
			// signal, so it is dropped here rather than counted as a
			// candidate. Without this, several such zero-score "hits"
			// inflate len(hits) past 1, which defeats the single-candidate
			// cutoff bypass below even though none of them said anything.
			rounded := int(score + 0.5)
			if rounded > 0 {
				hits = append(hits, Scored{d.path, rounded})
			}
		}
	}
	sort.Slice(hits, func(i, j int) bool { return hits[i].Score > hits[j].Score })

	if len(hits) == 0 {
		return nil
	}
	// Relative cutoff: keep only what is close to the best match. The floor
	// exists to filter noise when several documents score - with only one
	// candidate there is nothing to filter against, and a rare, correctly
	// extracted term matching its only real occurrence should not be
	// discarded just because that occurrence happened once.
	cutoff := hits[0].Score / 3
	if cutoff < 2 && len(hits) > 1 {
		cutoff = 2
	}
	var out []Scored
	for _, h := range hits {
		if h.Score < cutoff || len(out) >= max {
			break
		}
		out = append(out, h)
	}
	return out
}

// Grep keeps the old string-only signature for callers that do not need scores.
func (rm *RepoMap) Grep(terms []string, limit int) []string {
	var out []string
	for _, s := range rm.GrepScored(terms, limit) {
		out = append(out, s.Path)
	}
	return out
}

func ReadFileRel(root, rel string) (string, error) {
	b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
	return string(b), err
}

func WriteFileRel(root, rel, content string) error {
	full := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		return err
	}
	return os.WriteFile(full, []byte(content), 0o644)
}

// Backup copies a file before the worker touches it, so a bad edit is always
// one command away from being undone even if the project is not in git.
func Backup(root, rel string) error {
	src := filepath.Join(root, filepath.FromSlash(rel))
	raw, err := os.ReadFile(src)
	if err != nil {
		return nil // new file, nothing to back up
	}
	dir := filepath.Join(root, ".ai", "backup")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	name := strings.ReplaceAll(rel, "/", "__") + "." + time.Now().Format("150405") + ".bak"
	return os.WriteFile(filepath.Join(dir, name), raw, 0o644)
}

// ---------------------------------------------------------------- verify

// VerifyCmd is a project's own build/test command. This is what actually
// catches the local model's mistakes, and it costs nothing to run as often
// as we like.
type VerifyCmd struct {
	Label string
	Args  []string
}

// DetectVerify figures out how to check this project. Detection is by manifest
// so it works for any language without being told.
func DetectVerify(root string) []VerifyCmd {
	has := func(f string) bool {
		_, err := os.Stat(filepath.Join(root, f))
		return err == nil
	}
	var out []VerifyCmd
	switch {
	case has("go.mod"):
		out = append(out,
			VerifyCmd{"build", []string{"go", "build", "./..."}},
			VerifyCmd{"vet", []string{"go", "vet", "./..."}},
			VerifyCmd{"test", []string{"go", "test", "./..."}})
	case has("package.json"):
		if has("tsconfig.json") {
			out = append(out, VerifyCmd{"types", []string{"npx", "tsc", "--noEmit"}})
		}
		out = append(out, VerifyCmd{"test", []string{"npm", "test", "--silent"}})
	case has("pyproject.toml") || has("requirements.txt") || has("setup.py"):
		out = append(out,
			VerifyCmd{"compile", []string{"python", "-m", "compileall", "-q", "."}},
			VerifyCmd{"test", []string{"python", "-m", "pytest", "-q"}})
	case has("Cargo.toml"):
		out = append(out,
			VerifyCmd{"build", []string{"cargo", "check"}},
			VerifyCmd{"test", []string{"cargo", "test"}})
	case has("pom.xml"):
		out = append(out, VerifyCmd{"test", []string{"mvn", "-q", "test"}})
	case has("build.gradle") || has("build.gradle.kts"):
		out = append(out, VerifyCmd{"test", []string{"gradle", "test", "--console=plain"}})
	}
	return out
}

type VerifyResult struct {
	Label  string
	OK     bool
	Output string
}

func RunVerify(root string, cmds []VerifyCmd) []VerifyResult {
	var out []VerifyResult
	for _, c := range cmds {
		name := c.Args[0]
		args := c.Args[1:]
		if runtime.GOOS == "windows" && (name == "npx" || name == "npm" || name == "gradle") {
			args = append([]string{"/c", name}, args...)
			name = "cmd"
		}
		cmd := exec.Command(name, args...)
		cmd.Dir = root
		raw, err := cmd.CombinedOutput()
		out = append(out, VerifyResult{
			Label:  c.Label,
			OK:     err == nil,
			Output: compressLog(string(raw)),
		})
	}
	return out
}

// compressLog keeps failures readable without shipping 5000 lines of build
// spam into a prompt. Compilers repeat themselves enormously.
func compressLog(s string) string {
	lines := strings.Split(s, "\n")
	seen := map[string]bool{}
	var keep []string
	for _, l := range lines {
		t := strings.TrimSpace(l)
		if t == "" || seen[t] {
			continue
		}
		seen[t] = true
		keep = append(keep, l)
		if len(keep) >= 60 {
			keep = append(keep, "...[log truncated]")
			break
		}
	}
	return strings.Join(keep, "\n")
}

func AllOK(rs []VerifyResult) bool {
	for _, r := range rs {
		if !r.OK {
			return false
		}
	}
	return true
}

func FailureText(rs []VerifyResult) string {
	var b strings.Builder
	for _, r := range rs {
		if !r.OK {
			fmt.Fprintf(&b, "=== %s FAILED ===\n%s\n", r.Label, r.Output)
		}
	}
	return b.String()
}

// ---------------------------------------------------------------- outlines

// Outline extracts just the declarations from a file: functions, classes,
// types, exports. This is what the guide actually needs to write precise
// instructions - it has to know what EXISTS and where, not every line inside.
//
// A 600-line service file becomes ~25 lines. That is the difference between
// a 25,000 token prompt and a 2,000 token one.
func Outline(path, content string) string {
	pats := outlinePatterns(strings.ToLower(filepath.Ext(path)))
	if len(pats) == 0 {
		return ""
	}
	var b strings.Builder
	for i, line := range strings.Split(content, "\n") {
		t := strings.TrimSpace(line)
		if t == "" {
			continue
		}
		for _, re := range pats {
			if re.MatchString(t) {
				if len(t) > 150 {
					t = t[:150] + " ..."
				}
				fmt.Fprintf(&b, "%5d| %s\n", i+1, t)
				break
			}
		}
	}
	return b.String()
}

var outlineCache = map[string][]*regexp.Regexp{}

func outlinePatterns(ext string) []*regexp.Regexp {
	if p, ok := outlineCache[ext]; ok {
		return p
	}
	var src []string
	switch ext {
	case ".py":
		src = []string{`^(async\s+)?def\s+\w+`, `^class\s+\w+`, `^@\w+`,
			`^[A-Z_][A-Z0-9_]*\s*[:=]`, `^from\s+\S+\s+import`, `^import\s+\S+`}
	case ".go":
		src = []string{`^func\s+`, `^type\s+\w+`, `^var\s+\w+`, `^const\s+`, `^package\s+`}
	case ".ts", ".tsx", ".js", ".jsx":
		src = []string{`^(export\s+)?(async\s+)?function\s+\w+`, `^(export\s+)?class\s+\w+`,
			`^(export\s+)?(const|let)\s+\w+\s*[:=]\s*(async\s*)?\(`,
			`^(export\s+)?(interface|type|enum)\s+\w+`, `^import\s+`}
	case ".java", ".kt":
		src = []string{`^\s*(public|private|protected).*\(`, `^\s*(public\s+)?(class|interface|enum|record)\s+\w+`, `^\s*@\w+`}
	case ".rs":
		src = []string{`^\s*(pub\s+)?(async\s+)?fn\s+\w+`, `^\s*(pub\s+)?(struct|enum|trait|impl|type)\s+`}
	case ".cs":
		src = []string{`^\s*(public|private|protected|internal).*\(`, `^\s*(public\s+)?(class|interface|record|enum)\s+`}
	case ".rb":
		src = []string{`^\s*def\s+\w+`, `^\s*class\s+\w+`, `^\s*module\s+\w+`}
	case ".php":
		src = []string{`^\s*(public|private|protected|static)?\s*function\s+\w+`, `^\s*class\s+\w+`}
	case ".sql":
		src = []string{`(?i)^\s*(create|alter|drop)\s+`}
	default:
		return nil
	}
	var out []*regexp.Regexp
	for _, s := range src {
		if re, err := regexp.Compile(s); err == nil {
			out = append(out, re)
		}
	}
	outlineCache[ext] = out
	return out
}

// Summary lists EVERY file, grouped by directory and comma-separated.
//
// This must be complete, not collapsed. The guide can only request a file it
// knows exists - if we hide filenames behind "(23 files)" it cannot ask for
// the one it needs, and multi-file changes fail. Filenames are short, so the
// full list is cheap: a few hundred tokens even on a large project, versus
// thousands if we guessed wrong and sent the wrong file contents.
func (rm *RepoMap) Summary(candidates []string) string {
	byDir := map[string][]string{}
	var order []string
	for _, f := range rm.Files {
		d := pathDir(f.Path)
		if _, ok := byDir[d]; !ok {
			order = append(order, d)
		}
		byDir[d] = append(byDir[d], pathBase(f.Path))
	}
	sort.Strings(order)

	var b strings.Builder
	for _, d := range order {
		label := d
		if label == "" {
			label = "."
		}
		fmt.Fprintf(&b, "%s/  %s\n", label, strings.Join(byDir[d], ", "))
	}
	return b.String()
}

func pathDir(p string) string {
	if i := strings.LastIndex(p, "/"); i >= 0 {
		return p[:i]
	}
	return ""
}

func pathBase(p string) string {
	if i := strings.LastIndex(p, "/"); i >= 0 {
		return p[i+1:]
	}
	return p
}

// onlyNewFailures returns checks that fail now but passed before the change.
// A check that was already red is not this change's problem, and spending
// minutes of CPU asking a small model to fix it makes things worse.
func onlyNewFailures(baseline, current []VerifyResult) []VerifyResult {
	was := map[string]bool{}
	for _, b := range baseline {
		was[b.Label] = b.OK
	}
	var out []VerifyResult
	for _, c := range current {
		if c.OK {
			continue
		}
		// Unknown label, or it was passing before => this change broke it.
		if ok, seen := was[c.Label]; !seen || ok {
			out = append(out, c)
		}
	}
	return out
}

func failureTextOf(rs []VerifyResult) string {
	var b strings.Builder
	for _, r := range rs {
		fmt.Fprintf(&b, "=== %s FAILED ===\n%s\n", r.Label, r.Output)
	}
	return b.String()
}

// brokenFiles returns source files that are already syntactically invalid.
//
// Only recently modified files are checked - scanning an entire project on
// every run would be slow, and old breakage is not what causes a task to fail
// mysteriously. Damage from a previous run is.
func brokenFiles(root string, rm *RepoMap) []string {
	cutoff := time.Now().Add(-24 * time.Hour)
	var bad []string
	for _, f := range rm.Files {
		full := filepath.Join(root, filepath.FromSlash(f.Path))
		st, err := os.Stat(full)
		if err != nil || st.ModTime().Before(cutoff) {
			continue
		}
		content, err := os.ReadFile(full)
		if err != nil {
			continue
		}
		if CheckSyntax(f.Path, string(content)) != nil {
			bad = append(bad, f.Path)
		}
		if len(bad) >= 5 {
			break
		}
	}
	return bad
}
