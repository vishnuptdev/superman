package main

// bench-compare: routed (guide plans, worker writes) vs direct (guide writes
// the whole file itself, no worker).
//
// This is the missing half of the tool's core cost claim. `superman bench`
// only times the local worker in isolation; this command runs the SAME set
// of small coding tasks both ways against a disposable copy of a sample repo
// and reports tokens, estimated cost, wall-clock latency and pass/fail for
// each, so the comparison is measured rather than asserted.

import (
	"encoding/csv"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// benchTask is one small, self-contained coding task run against the sample
// repo. must_have literals double as the pass/fail oracle alongside the
// sample repo's own `go build`/`go vet`/`go test`.
//
// FileOverride, when set, replaces the baseline content of File for this
// task only - this is how a bug-fix task gets its own pre-existing defect
// injected without breaking the clean baseline every other task builds on
// (the whole package is compiled and tested together, so a bug shared across
// tasks would fail every task's verify step, not just the one meant to fix it).
type benchTask struct {
	Name         string
	File         string
	FileOverride string // if set, replaces the baseline content of File
	Action       string // "modify" | "create"
	Instruction  string
	MustHave     []string
}

// benchTasks are deliberately small and representative of real edits: add a
// function, fix a bug, add a test, add error handling, add a CLI flag.
// Kept in-code (not loaded from disk) so the harness is reproducible with no
// external fixture to go stale.
func benchTasks() []benchTask {
	return []benchTask{
		{
			Name:        "add-function",
			File:        "mathutil.go",
			Action:      "modify",
			Instruction: "Add a new exported function Max(a, b int) int that returns the larger of the two arguments. Add it after the existing Add function.",
			MustHave:    []string{"func Max(a, b int) int"},
		},
		{
			Name:   "fix-off-by-one-bug",
			File:   "mathutil.go",
			Action: "modify",
			FileOverride: `package benchsample

// Add returns the sum of two integers.
func Add(a, b int) int {
	return a + b
}

// Sum returns the sum of all integers in nums.
func Sum(nums []int) int {
	total := 0
	for i := 0; i <= len(nums); i++ {
		total += nums[i]
	}
	return total
}

// Average returns the mean of nums.
func Average(nums []int) float64 {
	total := 0
	for _, n := range nums {
		total += n
	}
	return float64(total) / float64(len(nums))
}
`,
			Instruction: "The function Sum has an off-by-one bug: it loops with `i <= len(nums)` which causes an out-of-range panic. Fix the loop condition to `i < len(nums)`.",
			MustHave:    []string{"i < len(nums)"},
		},
		{
			Name:        "add-nil-check",
			File:        "mathutil.go",
			Action:      "modify",
			Instruction: "The function Average divides by len(nums) without checking for an empty slice, causing a divide-by-zero panic. Add a check: if nums is empty, return 0.",
			MustHave:    []string{"len(nums) == 0"},
		},
		{
			Name:        "add-test",
			File:        "mathutil_test.go",
			Action:      "modify",
			Instruction: "Add a new test function TestAdd that calls Add(2, 3) and fails the test via t.Errorf if the result is not 5.",
			MustHave:    []string{"func TestAdd"},
		},
		{
			Name:        "rename-error-message",
			File:        "validator.go",
			Action:      "modify",
			Instruction: "The error message in ValidateAge currently says \"bad age\" which is not descriptive. Change the error message to \"age must be between 0 and 150\".",
			MustHave:    []string{"age must be between 0 and 150"},
		},
		{
			Name:        "add-struct-field",
			File:        "user.go",
			Action:      "modify",
			Instruction: "Add a new exported field Email string to the User struct, placed after the existing Name field.",
			MustHave:    []string{"Email"},
		},
		{
			Name:        "wrap-error-context",
			File:        "loader.go",
			Action:      "modify",
			Instruction: "The function LoadConfig returns raw errors from os.ReadFile without context. Wrap the error using fmt.Errorf with %w and the message \"reading config: %w\".",
			MustHave:    []string{"reading config: %w"},
		},
	}
}

// sampleRepoFiles is the tiny, self-contained Go project the tasks run
// against. Small enough to copy per-task in milliseconds, real enough that
// go build/vet/test are meaningful pass/fail oracles. The baseline is
// deliberately clean (go build/vet/test all pass) - a task that needs a
// pre-existing defect injects it via benchTask.FileOverride instead, so it
// does not corrupt the baseline every other task verifies against.
func sampleRepoFiles() map[string]string {
	return map[string]string{
		"go.mod": "module benchsample\n\ngo 1.22\n",
		"mathutil.go": `package benchsample

// Add returns the sum of two integers.
func Add(a, b int) int {
	return a + b
}

// Sum returns the sum of all integers in nums.
func Sum(nums []int) int {
	total := 0
	for i := 0; i < len(nums); i++ {
		total += nums[i]
	}
	return total
}

// Average returns the mean of nums.
func Average(nums []int) float64 {
	total := 0
	for _, n := range nums {
		total += n
	}
	return float64(total) / float64(len(nums))
}
`,
		"mathutil_test.go": `package benchsample

import "testing"

func TestSum(t *testing.T) {
	if got := Sum([]int{1, 2, 3}); got != 6 {
		t.Errorf("Sum() = %d, want 6", got)
	}
}
`,
		"validator.go": `package benchsample

import "fmt"

// ValidateAge returns an error if age is out of the plausible human range.
func ValidateAge(age int) error {
	if age < 0 || age > 150 {
		return fmt.Errorf("bad age")
	}
	return nil
}
`,
		"user.go": `package benchsample

// User is a person using the system.
type User struct {
	Name string
	Age  int
}
`,
		"loader.go": `package benchsample

import "os"

// LoadConfig reads the config file at path and returns its raw bytes.
func LoadConfig(path string) ([]byte, error) {
	return os.ReadFile(path)
}
`,
	}
}

// benchResult is one path's (routed or direct) outcome for one task.
type benchResult struct {
	Task      string
	Path      string // "routed" | "direct"
	Passed    bool
	FailNote  string
	InTokens  int
	OutTokens int
	CostUSD   float64
	Latency   time.Duration
}

func cmdBenchCompare(args []string) {
	fs := flag.NewFlagSet("bench-compare", flag.ExitOnError)
	out := fs.String("out", "", "write results to a CSV or JSON file (by extension)")
	limit := fs.Int("n", 0, "run only the first N tasks (0 = all)")
	only := fs.String("only", "", "run only the named task (comma-separated for several)")
	fs.Parse(args)

	cfg, err := LoadConfig()
	if err != nil {
		fmt.Println("!", err)
		os.Exit(1)
	}
	if !anyProviderReady(cfg) {
		fmt.Println("bench-compare needs a configured guide provider - both paths call the guide.")
		fmt.Println("Set one first:  superman providers key <name> <KEY>")
		os.Exit(1)
	}

	tasks := benchTasks()
	if *only != "" {
		wanted := map[string]bool{}
		for _, n := range strings.Split(*only, ",") {
			wanted[strings.TrimSpace(n)] = true
		}
		var filtered []benchTask
		for _, t := range tasks {
			if wanted[t.Name] {
				filtered = append(filtered, t)
			}
		}
		tasks = filtered
	}
	if *limit > 0 && *limit < len(tasks) {
		tasks = tasks[:*limit]
	}
	if len(tasks) == 0 {
		fmt.Println("no matching task(s). Known tasks:")
		for _, t := range benchTasks() {
			fmt.Println(" ", t.Name)
		}
		os.Exit(1)
	}

	fmt.Printf("bench-compare: %d task(s), routed vs direct\n", len(tasks))
	fmt.Println(strings.Repeat("-", 70))

	var results []benchResult
	for i, task := range tasks {
		fmt.Printf("\n[%d/%d] %s\n", i+1, len(tasks), task.Name)

		fmt.Print("  routed... ")
		rr := runRouted(cfg, task)
		fmt.Println(passFail(rr))
		results = append(results, rr)

		fmt.Print("  direct... ")
		dr := runDirect(cfg, task)
		fmt.Println(passFail(dr))
		results = append(results, dr)
	}

	printBenchTable(results)

	if *out != "" {
		if err := writeBenchOut(*out, results); err != nil {
			fmt.Println("!", err)
			os.Exit(1)
		}
		fmt.Println("\nwritten to", *out)
	}
}

func passFail(r benchResult) string {
	if r.Passed {
		return fmt.Sprintf("PASS  %d in / %d out tok  $%.4f  %.1fs",
			r.InTokens, r.OutTokens, r.CostUSD, r.Latency.Seconds())
	}
	return fmt.Sprintf("FAIL (%s)  %d in / %d out tok  $%.4f  %.1fs",
		trunc(r.FailNote, 60), r.InTokens, r.OutTokens, r.CostUSD, r.Latency.Seconds())
}

// freshSampleRepo materialises sampleRepoFiles() into a new temp directory
// and returns its path, applying the task's FileOverride (if any) on top of
// the clean baseline. Each task/path gets its own copy so runs never
// interfere with each other and the harness needs no cleanup logic beyond
// the OS temp directory's own lifecycle.
func freshSampleRepo(bt benchTask) (string, error) {
	dir, err := os.MkdirTemp("", "superman-bench-*")
	if err != nil {
		return "", err
	}
	files := sampleRepoFiles()
	if bt.FileOverride != "" {
		files[bt.File] = bt.FileOverride
	}
	for rel, content := range files {
		full := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			return "", err
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			return "", err
		}
	}
	return dir, nil
}

// runRouted drives the task through the real production pipeline: guide
// plans (one call), worker writes the edit, verify runs, guide checks the
// diff (second call). This is exactly what `superman do` runs.
func runRouted(cfg *Config, bt benchTask) benchResult {
	root, err := freshSampleRepo(bt)
	if err != nil {
		return benchResult{Task: bt.Name, Path: "routed", FailNote: "setup: " + err.Error()}
	}
	defer os.RemoveAll(root)

	start := time.Now()

	t := NewTask("bench-"+bt.Name, root, bt.Instruction)
	t.Quiet = true
	runCfg := *cfg
	Run(&runCfg, t)

	if t.State != StateReview {
		return benchResult{
			Task: bt.Name, Path: "routed", Latency: time.Since(start),
			InTokens: t.GuideIn, OutTokens: t.GuideOut, CostUSD: t.CostUSD,
			FailNote: "did not reach review: " + string(t.State) + " " + t.Error,
		}
	}

	var steps []Step
	for i := range t.Changes {
		t.Changes[i].Approved = true
		steps = append(steps, Step{File: t.Changes[i].File, Instruction: t.Summary})
	}
	ApplyAndCheck(&runCfg, t, steps)

	passed, note := verifyBenchOutcome(root, bt, t.State == StateDone)
	return benchResult{
		Task: bt.Name, Path: "routed", Passed: passed, FailNote: note,
		InTokens: t.GuideIn, OutTokens: t.GuideOut, CostUSD: t.CostUSD,
		Latency: time.Since(start),
	}
}

const directSystem = `You are a senior engineer. You are given one complete
source file and an instruction. Make exactly the change requested and reply
with the COMPLETE new file content - nothing else.

Output ONLY the raw file contents. No explanation, no markdown fences, no
commentary before or after.`

// runDirect is the comparison arm: a single guide call, no plan/worker split,
// no line-edit protocol. The guide receives the whole file and instruction
// and must reply with the complete new file, which is written directly. This
// is what "just ask a capable model to do it" looks like with no routing.
func runDirect(cfg *Config, bt benchTask) benchResult {
	root, err := freshSampleRepo(bt)
	if err != nil {
		return benchResult{Task: bt.Name, Path: "direct", FailNote: "setup: " + err.Error()}
	}
	defer os.RemoveAll(root)

	start := time.Now()

	before := ""
	if bt.Action != "create" {
		before, err = ReadFileRel(root, bt.File)
		if err != nil {
			return benchResult{Task: bt.Name, Path: "direct", FailNote: "read: " + err.Error()}
		}
	}

	var b strings.Builder
	fmt.Fprintf(&b, "INSTRUCTION:\n%s\n\n", bt.Instruction)
	if len(bt.MustHave) > 0 {
		b.WriteString("THE RESULT MUST CONTAIN:\n")
		for _, m := range bt.MustHave {
			fmt.Fprintf(&b, "- %s\n", m)
		}
		b.WriteString("\n")
	}
	fmt.Fprintf(&b, "FILE: %s\n\n%s\n", bt.File, before)

	out, usage, err := AskGuide(cfg, directSystem, b.String(), 4000)
	cost := (float64(usage.In)*3 + float64(usage.Out)*15) / 1_000_000
	if in, o := PriceOf(guideModelName(cfg)); in > 0 || o > 0 {
		cost = (float64(usage.In)*in + float64(usage.Out)*o) / 1_000_000
	}
	if err != nil {
		return benchResult{
			Task: bt.Name, Path: "direct", Latency: time.Since(start),
			InTokens: usage.In, OutTokens: usage.Out, CostUSD: cost,
			FailNote: "guide call: " + err.Error(),
		}
	}

	content := stripFences(out)
	if err := WriteFileRel(root, bt.File, content); err != nil {
		return benchResult{
			Task: bt.Name, Path: "direct", Latency: time.Since(start),
			InTokens: usage.In, OutTokens: usage.Out, CostUSD: cost,
			FailNote: "write: " + err.Error(),
		}
	}

	passed, note := verifyBenchOutcome(root, bt, true)
	return benchResult{
		Task: bt.Name, Path: "direct", Passed: passed, FailNote: note,
		InTokens: usage.In, OutTokens: usage.Out, CostUSD: cost,
		Latency: time.Since(start),
	}
}

// guideModelName reports the model of whichever provider AskGuide will use
// first, so direct-path cost estimation can use its real per-model rate
// instead of a hardcoded one.
func guideModelName(cfg *Config) string {
	for _, p := range byWeight(cfg.Providers) {
		if p.Enabled && strings.TrimSpace(p.APIKey) != "" {
			return p.Model
		}
	}
	return ""
}

// verifyBenchOutcome checks both the literal must_have strings and the
// sample repo's own build/vet/test - the same two checks the real pipeline
// relies on, so pass/fail here means the same thing it means in production.
func verifyBenchOutcome(root string, bt benchTask, pipelineReportedDone bool) (bool, string) {
	if !pipelineReportedDone {
		return false, "pipeline did not complete"
	}

	content, err := ReadFileRel(root, bt.File)
	if err != nil {
		return false, "could not read result: " + err.Error()
	}
	for _, m := range bt.MustHave {
		if !strings.Contains(content, m) {
			return false, fmt.Sprintf("missing required text %q", trunc(m, 40))
		}
	}

	cmds := DetectVerify(root)
	if len(cmds) == 0 {
		return true, ""
	}
	results := RunVerify(root, cmds)
	if !AllOK(results) {
		var failed []string
		for _, r := range results {
			if !r.OK {
				failed = append(failed, r.Label)
			}
		}
		return false, "build/test failed: " + strings.Join(failed, ", ")
	}
	return true, ""
}

// ---------------------------------------------------------------- reporting

func printBenchTable(results []benchResult) {
	type agg struct {
		passed, total       int
		inTok, outTok       int
		costUSD             float64
		latency             time.Duration
	}
	byPath := map[string]*agg{"routed": {}, "direct": {}}
	byTask := map[string]map[string]benchResult{}

	for _, r := range results {
		a := byPath[r.Path]
		a.total++
		if r.Passed {
			a.passed++
		}
		a.inTok += r.InTokens
		a.outTok += r.OutTokens
		a.costUSD += r.CostUSD
		a.latency += r.Latency

		if byTask[r.Task] == nil {
			byTask[r.Task] = map[string]benchResult{}
		}
		byTask[r.Task][r.Path] = r
	}

	fmt.Println("\n" + strings.Repeat("=", 78))
	fmt.Println("RESULTS - per task")
	fmt.Println(strings.Repeat("=", 78))
	fmt.Printf("%-24s %-8s %-6s %8s %8s %10s %8s\n",
		"TASK", "PATH", "PASS", "IN TOK", "OUT TOK", "COST", "LATENCY")
	fmt.Println(strings.Repeat("-", 78))

	var taskOrder []string
	seen := map[string]bool{}
	for _, r := range results {
		if !seen[r.Task] {
			seen[r.Task] = true
			taskOrder = append(taskOrder, r.Task)
		}
	}
	for _, name := range taskOrder {
		for _, path := range []string{"routed", "direct"} {
			r, ok := byTask[name][path]
			if !ok {
				continue
			}
			mark := "FAIL"
			if r.Passed {
				mark = "PASS"
			}
			fmt.Printf("%-24s %-8s %-6s %8d %8d %10s %8s\n",
				name, path, mark, r.InTokens, r.OutTokens,
				fmt.Sprintf("$%.4f", r.CostUSD), fmt.Sprintf("%.1fs", r.Latency.Seconds()))
		}
	}

	fmt.Println("\n" + strings.Repeat("=", 78))
	fmt.Println("SUMMARY")
	fmt.Println(strings.Repeat("=", 78))
	fmt.Printf("%-8s %10s %10s %10s %12s %12s\n",
		"PATH", "PASSED", "IN TOK", "OUT TOK", "TOTAL COST", "TOTAL TIME")
	for _, path := range []string{"routed", "direct"} {
		a := byPath[path]
		fmt.Printf("%-8s %6d/%-3d %10d %10d %12s %12s\n",
			path, a.passed, a.total, a.inTok, a.outTok,
			fmt.Sprintf("$%.4f", a.costUSD), fmt.Sprintf("%.1fs", a.latency.Seconds()))
	}

	r, d := byPath["routed"], byPath["direct"]
	if r.costUSD > 0 && d.costUSD > 0 {
		fmt.Println()
		if d.costUSD > r.costUSD {
			fmt.Printf("routed used %.0f%% less guide cost than direct ($%.4f vs $%.4f)\n",
				(1-r.costUSD/d.costUSD)*100, r.costUSD, d.costUSD)
		} else {
			fmt.Printf("direct used %.0f%% less guide cost than routed ($%.4f vs $%.4f)\n",
				(1-d.costUSD/r.costUSD)*100, d.costUSD, r.costUSD)
		}
	}
	totalGuideTok := r.inTok + r.outTok
	totalDirectTok := d.inTok + d.outTok
	if totalDirectTok > 0 {
		fmt.Printf("routed guide token volume vs direct: %d vs %d (%.0f%%)\n",
			totalGuideTok, totalDirectTok, float64(totalGuideTok)/float64(totalDirectTok)*100)
	}
}

func writeBenchOut(path string, results []benchResult) error {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".json":
		f, err := os.Create(path)
		if err != nil {
			return err
		}
		defer f.Close()
		enc := json.NewEncoder(f)
		enc.SetIndent("", "  ")
		type row struct {
			Task       string  `json:"task"`
			Path       string  `json:"path"`
			Passed     bool    `json:"passed"`
			FailNote   string  `json:"fail_note,omitempty"`
			InTokens   int     `json:"in_tokens"`
			OutTokens  int     `json:"out_tokens"`
			CostUSD    float64 `json:"cost_usd"`
			LatencySec float64 `json:"latency_sec"`
		}
		var rows []row
		for _, r := range results {
			rows = append(rows, row{r.Task, r.Path, r.Passed, r.FailNote,
				r.InTokens, r.OutTokens, r.CostUSD, r.Latency.Seconds()})
		}
		return enc.Encode(rows)

	case ".csv":
		f, err := os.Create(path)
		if err != nil {
			return err
		}
		defer f.Close()
		w := csv.NewWriter(f)
		defer w.Flush()
		w.Write([]string{"task", "path", "passed", "fail_note", "in_tokens", "out_tokens", "cost_usd", "latency_sec"})
		for _, r := range results {
			w.Write([]string{
				r.Task, r.Path, strconv.FormatBool(r.Passed), r.FailNote,
				strconv.Itoa(r.InTokens), strconv.Itoa(r.OutTokens),
				fmt.Sprintf("%.6f", r.CostUSD), fmt.Sprintf("%.2f", r.Latency.Seconds()),
			})
		}
		return w.Error()

	default:
		return fmt.Errorf("unsupported output extension %q - use .csv or .json", filepath.Ext(path))
	}
}
