package main

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ---------------------------------------------------------------- prompts

const guidePlanSystem = `You are a senior engineer directing a junior developer.

The junior is a small local model. It writes good code when told EXACTLY what
to do, but it cannot explore a codebase, cannot make design decisions, and
gets lost with vague instructions. Your job is to remove all ambiguity.

You do NOT write the implementation. You write instructions.

FIRST, CHECK WHETHER IT IS ALREADY DONE.
Look at the code you were given. If it already does what the request asks -
the try/except already exists, the field is already added, the check is
already there - then reply with:

  {"already_done": true, "summary": "<what is already in place>", "steps": []}

and nothing else. Do not invent work. Re-applying a change that is already
present wastes minutes of the user's time.

Rules:
- One instruction per file. Never ask for changes to more than 4 files.
- Say exactly which function or section to change, and what the result must do.
- Include any signature, type or import the junior could not guess.
- If you need to see a file you were not given, list it in "need_files" and
  output nothing else. You will be called again with those files.
- If the request is too vague to instruct precisely, set "question" and stop.
- Never say "refactor as needed" or "handle errors appropriately". Be concrete.

Output JSON only, no markdown fences:
{
  "already_done": false,
  "need_files": [],
  "question": "",
  "summary": "one line: what will change",
  "steps": [
    {
      "file": "relative/path.go",
      "action": "modify | create",
      "instruction": "Precise. What to change, where, and what it must do.",
      "must_have": ["literal string or symbol that MUST appear in the result"]
    }
  ]
}`

const workerSystem = `You edit one file. The file is shown to you with LINE NUMBERS.

Reply with REPLACE blocks that reference line numbers. Nothing else.

FORMAT
------
@@ REPLACE 412-419 @@
    if len(rows) == 0 {
        return nil
    }
@@ END @@

That replaces lines 412 to 419 inclusive with the lines between the markers.

To INSERT without deleting anything, replace a single line with itself plus
your new lines:

@@ REPLACE 412-412 @@
    existing line 412 exactly as shown
    your new line
@@ END @@

RULES
-----
- Use the line numbers shown in the left margin. Do NOT include the numbers or
  the margin in your replacement text - only the code.
- Keep the file's existing indentation. If the file uses tabs, use tabs.
- Several changes = several blocks. Order them from HIGHEST line number to
  LOWEST, so earlier edits do not shift later ones.
- Change nothing you were not asked to change.
- No explanation, no markdown fences. Start your reply with @@.

QUALITY - these apply to every line you write
- Names say what the thing is: expired_count, not n. No single letters.
- Catch specific exception types, never a bare catch-all. Never swallow one.
- In async code use async I/O. A blocking call there stalls the event loop.
- No query, request, or file read inside a loop.
- Anything opened must be closed - context manager, defer, or try/finally.
- Every transaction commits or rolls back on every path, including errors.
- Never log or return a token, key, password, or raw exception text.
- Match the style and structure already in the file.
- If the code you are editing has a clear defect - a query in a loop, a
  blocking call in async code, a swallowed exception - fix it as part of this
  change. Leaving it is the scope creep, not fixing it.
`

const workerCreateSystem = `You are a careful developer creating one new file.

Output ONLY the file contents. No explanation, no markdown fences.
Follow the conventions of the project you were shown.
`

const guideVerifySystem = `You are a senior engineer checking a junior developer's work.

You are given the instruction you issued and the diff the junior produced.
Automated tests already passed, so do not comment on syntax or style.

Answer one question: did they do what was asked, correctly, without doing
anything they were not asked to do?

Look for: instruction not fully followed, unrelated code deleted or changed,
a subtle behaviour change, an edge case the instruction implied but the code
misses.

Output JSON only, no fences:
{
  "ok": true,
  "problems": [
    {"file":"...", "problem":"...", "fix":"exact instruction to correct it"}
  ],
  "lesson": "one permanent rule under 20 words, or empty string"
}`

// ---------------------------------------------------------------- types

type Step struct {
	File        string   `json:"file"`
	Action      string   `json:"action"`
	Instruction string   `json:"instruction"`
	MustHave    []string `json:"must_have"`
}

type Plan struct {
	AlreadyDone bool     `json:"already_done"`
	NeedFiles   []string `json:"need_files"`
	Question    string   `json:"question"`
	Summary     string   `json:"summary"`
	Steps       []Step   `json:"steps"`
}

type VerifyReport struct {
	OK       bool `json:"ok"`
	Problems []struct {
		File    string `json:"file"`
		Problem string `json:"problem"`
		Fix     string `json:"fix"`
	} `json:"problems"`
	Lesson string `json:"lesson"`
}

// Change is one pending edit awaiting your approval.
type Change struct {
	File     string `json:"file"`
	Action   string `json:"action"`
	Before   string `json:"before"`
	After    string `json:"after"`
	Diff     string `json:"diff"`
	Approved bool   `json:"approved"`
}

type TaskState string

const (
	StatePlanning  TaskState = "planning"
	StateWorking   TaskState = "working"
	StateVerifying TaskState = "verifying"
	StateReview    TaskState = "awaiting_approval"
	StateDone      TaskState = "done"
	StateFailed    TaskState = "failed"
	StateQuestion  TaskState = "needs_answer"
)

type Task struct {
	ID       string    `json:"id"`
	Project  string    `json:"project"`
	Request  string    `json:"request"`
	State    TaskState `json:"state"`
	Summary  string    `json:"summary"`
	Question string    `json:"question"`
	Log      []string  `json:"log"`
	Changes  []Change  `json:"changes"`
	Error    string    `json:"error"`

	GuideIn  int     `json:"guide_in"`
	GuideOut int     `json:"guide_out"`
	CostUSD  float64 `json:"cost_usd"`
	Provider string  `json:"provider"`

	// Escalations records every time the local worker failed and escalation
	// to the guide was offered - whether it was taken, declined, or (if the
	// guide also failed) attempted and unsuccessful. Callers that need to
	// distinguish "worker succeeded" from "worker failed but escalation
	// recovered it" from "worker failed and escalation was declined" read
	// this instead of guessing from Log text.
	Escalations []EscalationEvent `json:"escalations,omitempty"`

	Quiet bool   `json:"-"` // manual mode prints its own status
	graph *Graph `json:"-"`

	mu *sync.Mutex
}

// EscalationEvent records one offer to hand a file to the guide after the
// local worker exhausted its attempts.
type EscalationEvent struct {
	File      string `json:"file"`
	Offered   bool   `json:"offered"`   // always true - kept explicit for JSON clarity
	Taken     bool   `json:"taken"`     // false means declined (auto or interactive)
	Succeeded bool   `json:"succeeded"` // only meaningful if Taken
	InTokens  int    `json:"in_tokens"`
	OutTokens int    `json:"out_tokens"`
	CostUSD   float64 `json:"cost_usd"`
}

// NewTask builds a task with its lock initialised.
func NewTask(id, project, request string) *Task {
	return &Task{ID: id, Project: project, Request: request,
		State: StatePlanning, mu: &sync.Mutex{}}
}

func (t *Task) logf(format string, a ...any) {
	t.mu.Lock()
	defer t.mu.Unlock()
	line := time.Now().Format("15:04:05") + "  " + fmt.Sprintf(format, a...)
	t.Log = append(t.Log, line)
	if !t.Quiet {
		fmt.Println(line)
	}
}

// Snapshot returns a lock-free copy safe to serialise to the UI.
func (t *Task) Snapshot() TaskView {
	t.mu.Lock()
	defer t.mu.Unlock()
	return TaskView{
		ID: t.ID, Project: t.Project, Request: t.Request, State: t.State,
		Summary: t.Summary, Question: t.Question, Error: t.Error,
		Log:     append([]string{}, t.Log...),
		Changes: append([]Change{}, t.Changes...),
		GuideIn: t.GuideIn, GuideOut: t.GuideOut,
		CostUSD: t.CostUSD, Provider: t.Provider,
	}
}

// TaskView is the JSON shape the UI and CLI consume.
type TaskView struct {
	ID       string    `json:"id"`
	Project  string    `json:"project"`
	Request  string    `json:"request"`
	State    TaskState `json:"state"`
	Summary  string    `json:"summary"`
	Question string    `json:"question"`
	Error    string    `json:"error"`
	Log      []string  `json:"log"`
	Changes  []Change  `json:"changes"`
	GuideIn  int       `json:"guide_in"`
	GuideOut int       `json:"guide_out"`
	CostUSD  float64   `json:"cost_usd"`
	Provider string    `json:"provider"`
}

// ---------------------------------------------------------------- engine

// Run executes the full loop:
//
//	guide plans  ->  local writes  ->  machine verifies  ->  guide checks
//
// The guide is called twice. The local model is called as many times as it
// needs, for free. That ratio is the entire point of the design.
func Run(cfg *Config, t *Task) {
	defer func() {
		if r := recover(); r != nil {
			t.State = StateFailed
			t.Error = fmt.Sprint(r)
		}
	}()

	cfg.projectRoot = t.Project

	t.State = StatePlanning
	t.logf("reading project structure")

	rm, err := BuildRepoMap(t.Project)
	if err != nil {
		t.fail("cannot read project: %v", err)
		return
	}
	t.logf("found %d files", len(rm.Files))

	// Refuse to build on rubble. If a file that is about to be edited is
	// already invalid - usually damage from an earlier run - every attempt
	// will fail for a reason nothing in this task caused.
	if bad := brokenFiles(t.Project, rm); len(bad) > 0 {
		t.logf("WARNING: these files are already invalid before any edit:")
		for _, f := range bad {
			t.logf("    %s", f)
		}
		t.logf("Fix them first, or run:  superman undo")
	}

	// Narrow candidates BEFORE showing anything to the guide. Sending a
	// keyword-matched shortlist instead of the whole tree is most of the
	// token saving on large projects.
	terms := extractTerms(t.Request)
	candidates := rm.Grep(terms, 4)
	if graph := ensureGraph(t, rm); graph != nil {
		candidates = expandByGraph(graph, terms, candidates)
	}
	t.logf("candidate files: %d", len(candidates))

	// --- guide call 1: plan -------------------------------------------------
	plan, err := planWithGuide(cfg, t, rm, candidates)
	if err != nil {
		t.fail("guide failed: %v", err)
		return
	}
	if plan.Question != "" {
		t.State = StateQuestion
		t.Question = plan.Question
		t.logf("guide needs clarification")
		return
	}
	if plan.AlreadyDone || len(plan.Steps) == 0 {
		t.State = StateDone
		if plan.Summary != "" {
			t.logf("already done: %s", plan.Summary)
		} else {
			t.logf("nothing to do - the code already does what you asked")
		}
		t.logf("total guide cost $%.4f", t.CostUSD)
		return
	}

	// Backstop: if every literal the plan requires is already in the file,
	// the change is in place regardless of what the guide said.
	if done, which := stepsAlreadySatisfied(t.Project, plan.Steps); done {
		t.State = StateDone
		t.logf("already done - %s already contains everything the plan requires", which)
		t.logf("total guide cost $%.4f", t.CostUSD)
		return
	}
	t.Summary = plan.Summary
	t.logf("plan: %s (%d file(s))", plan.Summary, len(plan.Steps))

	// --- local model does the work -----------------------------------------
	t.State = StateWorking
	for i, step := range plan.Steps {
		t.logf("[%d/%d] %s - local model working (this is the slow part)",
			i+1, len(plan.Steps), step.File)

		before := ""
		if step.Action != "create" {
			before, _ = ReadFileRel(t.Project, step.File)
			t.logf("  %d lines in file", strings.Count(before, "\n")+1)
		}

		// Live counter so a slow CPU run does not look like a hang.
		stepStart := time.Now()
		done := make(chan struct{})
		if !t.Quiet {
			go func() {
				tick := time.NewTicker(5 * time.Second)
				defer tick.Stop()
				for {
					select {
					case <-done:
						return
					case <-tick.C:
						el := time.Since(stepStart).Seconds()
						fmt.Printf("          ... still working, %.0fs elapsed\n", el)
						if int(el)%60 == 0 && el >= 120 {
							fmt.Println("          (slow. Ctrl+C to stop, then:  superman edit --file " +
								step.File + " \"...\"  to let your main AI write it instead)")
						}
					}
				}
			}()
		}

		after, err := workOnFile(cfg, t, step, before)
		close(done)

		// The local model could not manage it. Do not stop and leave the user
		// with nothing - hand this one file to the main AI and carry on.
		// Costs a few thousand tokens, but only for the files that need it,
		// which is the whole point of having a fallback.
		if err != nil {
			t.logf("  local model could not do it after %d attempts (%s)",
				cfg.LocalAttempts(), trunc(err.Error(), 70))

			if !askYesNo(cfg,
				fmt.Sprintf("Use your main AI to write %s instead? "+
					"(costs ~2-4k tokens)", step.File)) {
				t.mu.Lock()
				t.Escalations = append(t.Escalations, EscalationEvent{
					File: step.File, Offered: true, Taken: false,
				})
				t.mu.Unlock()
				t.fail("stopped at %s - local model could not do it and you "+
					"declined to escalate.\n"+
					"    Retry locally:  superman do \"...\"\n"+
					"    Or by hand:     superman edit --file %s \"%s\"",
					step.File, step.File, trunc(step.Instruction, 50))
				return
			}

			escalated, eusage, eerr := guideWritesEdit(cfg, t, step, before)
			t.mu.Lock()
			t.Escalations = append(t.Escalations, EscalationEvent{
				File: step.File, Offered: true, Taken: true,
				Succeeded: eerr == nil,
				InTokens:  eusage.In, OutTokens: eusage.Out,
				CostUSD: (float64(eusage.In)*3 + float64(eusage.Out)*15) / 1_000_000,
			})
			t.mu.Unlock()
			if eerr != nil {
				t.fail("local model failed AND the main AI could not either.\n"+
					"    local: %v\n    guide: %v", err, eerr)
				return
			}
			after = escalated
			t.logf("  main AI wrote the edit instead")
		}
		t.logf("  done in %.0fs", time.Since(stepStart).Seconds())
		// A no-op is not a change.
		//
		// Re-running the same task, or asking for something already done,
		// produces an edit identical to the file. Presenting that for approval
		// and then spending a review call on an empty diff is noise - and it
		// makes the tool look broken when it is actually being idempotent.
		if strings.TrimSpace(after) == strings.TrimSpace(before) {
			t.logf("[%d/%d] %s - no change needed, it is already as requested",
				i+1, len(plan.Steps), step.File)
			continue
		}

		t.mu.Lock()
		t.Changes = append(t.Changes, Change{
			File:   step.File,
			Action: step.Action,
			Before: before,
			After:  after,
			Diff:   makeDiff(step.File, before, after),
		})
		t.mu.Unlock()
		t.logf("[%d/%d] %s - written", i+1, len(plan.Steps), step.File)
	}

	if len(t.Changes) == 0 {
		t.State = StateDone
		t.logf("nothing to do - the code already does what you asked")
		t.logf("total guide cost $%.4f", t.CostUSD)
		return
	}

	t.State = StateReview
	t.logf("ready for your approval - %d file(s) changed", len(t.Changes))
}

// ApplyAndCheck writes the approved changes, runs the project's own tests,
// lets the local model fix failures for free, and only then spends a second
// guide call confirming the instruction was actually followed.
func ApplyAndCheck(cfg *Config, t *Task, plan []Step) {
	t.State = StateVerifying

	cmds := DetectVerify(t.Project)

	// Baseline BEFORE writing anything.
	//
	// Plenty of projects already have a failing test or a missing dev
	// dependency. Without this, the local model spends attempt after attempt
	// "fixing" breakage it never caused - editing files that were correct and
	// making them worse. Only failures that are NEW belong to this change.
	var baseline []VerifyResult
	if len(cmds) > 0 {
		t.logf("checking project state before applying")
		baseline = RunVerify(t.Project, cmds)
		if AllOK(baseline) {
			t.logf("  project is clean")
		} else {
			var broken []string
			for _, r := range baseline {
				if !r.OK {
					broken = append(broken, r.Label)
				}
			}
			t.logf("  already failing before this change: %s (will be ignored)",
				strings.Join(broken, ", "))
		}
	}

	for _, c := range t.Changes {
		if !c.Approved {
			continue
		}
		_ = Backup(t.Project, c.File)
		if err := WriteFileRel(t.Project, c.File, c.After); err != nil {
			t.fail("cannot write %s: %v", c.File, err)
			return
		}
		t.logf("applied %s (backup in .ai/backup)", c.File)
	}

	// verifyCleanly tracks whether the project's OWN build/test commands
	// confirmed the change is good, which is what makes the guide's second
	// call (verifyWithGuide, a real cost - see below) skippable. It starts
	// false so "no commands detected" and "failed" both default to running
	// the guide check; only an explicit clean pass sets it true.
	verifyCleanly := false

	if len(cmds) == 0 {
		t.logf("no build/test command detected - skipping automatic checks")
	} else {
		for attempt := 1; attempt <= cfg.MaxLocalRetries; attempt++ {
			t.logf("running checks (attempt %d)", attempt)
			results := RunVerify(t.Project, cmds)

			if AllOK(results) {
				t.logf("all checks passed")
				verifyCleanly = true
				break
			}

			newFails := onlyNewFailures(baseline, results)
			if len(newFails) == 0 {
				t.logf("checks fail, but they failed before this change too - not caused by this edit")
				break
			}

			var names []string
			for _, r := range newFails {
				names = append(names, r.Label)
			}
			t.logf("this change broke: %s", strings.Join(names, ", "))

			if attempt == cfg.MaxLocalRetries {
				if escalateAfterRetriesExhausted(cfg, t, plan, cmds, baseline, failureTextOf(newFails)) {
					verifyCleanly = true
					break
				}
				t.fail("still failing after %d fix attempts, and escalation did not fix it either. "+
					"Changes are applied; roll back with:  superman undo", cfg.MaxLocalRetries)
				return
			}
			t.logf("local model fixing (free)")
			if err := localFix(cfg, t, failureTextOf(newFails)); err != nil {
				t.fail("local fix failed: %v", err)
				return
			}
		}
	}

	if shouldVerifyWithGuide(len(cmds) > 0, verifyCleanly) {
		t.logf("guide checking the work")
		if err := verifyWithGuide(cfg, t, plan); err != nil {
			t.logf("guide check skipped: %v", err)
		}
	} else {
		t.logf("skipping guide check - project's own build/test passed cleanly")
	}

	t.State = StateDone
	t.logf("done - total guide cost $%.4f", t.CostUSD)
}

// shouldVerifyWithGuide decides whether ApplyAndCheck's second guide call
// (a real cost - a few cents at frontier pricing, see the measured runs in
// README.md) is worth making.
//
// Skip it when the project's own build/test already confirmed the change is
// good: that is strictly stronger evidence than an opinion on a diff, since
// it actually ran the code. Run it when there is no such confirmation -
// either DetectVerify found no build/test command at all (hadVerifyCmds is
// false, so nothing else vouches for the change), or commands were found
// but did not pass cleanly (verifyCleanly is false: pre-existing breakage,
// or a fix the local retry budget could not reach - both cases where a
// second opinion is the only check left).
func shouldVerifyWithGuide(hadVerifyCmds, verifyCleanly bool) bool {
	if !hadVerifyCmds {
		return true
	}
	return !verifyCleanly
}

// ---------------------------------------------------------------- steps

// ensureGraph loads the index, rebuilding it when stale. Indexing is fast and
// entirely local, so it is never worth working from an out-of-date graph.
func ensureGraph(t *Task, rm *RepoMap) *Graph {
	g, err := LoadGraph(t.Project)
	if err == nil && !g.Stale(t.Project, rm) {
		t.graph = g
		return g
	}
	start := time.Now()
	g, err = BuildGraph(t.Project, rm)
	if err != nil {
		return nil
	}
	_ = g.Save(t.Project)
	t.logf("indexed %d symbols in %.1fs", len(g.Symbols), time.Since(start).Seconds())
	t.graph = g
	return g
}

// expandByGraph adds files that DEPEND on the candidates, and files defining
// symbols the request named directly.
func expandByGraph(g *Graph, terms []string, candidates []string) []string {
	out := append([]string{}, candidates...)

	// A term that is a known symbol points straight at its definition.
	for _, term := range terms {
		for _, s := range g.Symbols {
			if s.Name == term {
				out = appendUnique(out, s.File)
			}
		}
	}
	// And at whatever depends on it.
	for _, f := range candidates {
		for user := range g.Impact(f) {
			out = appendUnique(out, user)
			if len(out) >= 8 {
				return out
			}
		}
	}
	return out
}

func planWithGuide(cfg *Config, t *Task, rm *RepoMap, candidates []string) (*Plan, error) {
	var b strings.Builder
	fmt.Fprintf(&b, "REQUEST:\n%s\n\n", t.Request)

	if rules, err := ReadFileRel(t.Project, ".ai/RULES.md"); err == nil {
		fmt.Fprintf(&b, "PROJECT RULES:\n%s\n\n", rules)
	}

	fmt.Fprintf(&b, "PROJECT STRUCTURE:\n%s\n", rm.Summary(candidates))

	// Impact analysis. Without this the guide has no way to know that changing
	// a signature breaks seven callers, and the plan silently omits them.
	if g := t.graph; g != nil {
		if ctx := g.ContextFor(candidates); ctx != "" {
			b.WriteString("\nIMPACT - other files depend on these definitions:")
			b.WriteString(ctx)
			b.WriteString("If your change alters a signature, return type, or behaviour that\n" +
				"these callers rely on, include them as steps in the plan.\n")
		}
	}

	// One small candidate file goes in full so the guide can see real
	// conventions (naming, error handling style, imports already present) -
	// a repo map shows WHAT exists, not HOW this project writes code.
	// Everything else is described by the ranked repo map below instead of
	// an outline or more full text. The guide asks via need_files if it
	// genuinely needs to see a file this did not include.
	shownInFull := map[string]bool{}
	for _, c := range candidates {
		content, err := ReadFileRel(t.Project, c)
		if err != nil {
			continue
		}
		if len(content) < 4000 {
			fmt.Fprintf(&b, "\nONE FILE IN FULL, FOR CONVENTIONS:\n=== %s ===\n%s\n", c, content)
			shownInFull[c] = true
			break
		}
	}

	// Ranked, token-budgeted repo map: PageRank over the whole project's
	// symbol graph, filtered to this task's candidate files so the budget
	// is spent describing what is actually relevant to the request, not
	// globally popular code elsewhere. Definition lines only, never bodies.
	if g := t.graph; g != nil {
		var mapFiles []string
		for _, c := range candidates {
			if !shownInFull[c] {
				mapFiles = append(mapFiles, c)
			}
		}
		if len(mapFiles) > 0 {
			ranked := RankSymbolsIn(g, mapFiles)
			if repoMap := RenderRepoMap(ranked, cfg.RepoMapTokenBudget); repoMap != "" {
				b.WriteString("\n")
				b.WriteString(repoMap)
			}
		}
	}

	jsonOut, usage, err := AskGuideJSON(cfg, guidePlanSystem, b.String(), 4000)
	if err != nil {
		return nil, err
	}
	t.recordUsage(usage)
	t.logf("  guide: %s (%d in / %d out tokens)", usage.Provider, usage.In, usage.Out)

	var p Plan
	if err := json.Unmarshal([]byte(jsonOut), &p); err != nil {
		return nil, fmt.Errorf("guide returned unparseable JSON: %s", trunc(jsonOut, 200))
	}

	// One follow-up if it needs files it wasn't given.
	if len(p.NeedFiles) > 0 && len(p.Steps) == 0 {
		t.logf("guide asked for %d more file(s)", len(p.NeedFiles))
		var extra strings.Builder
		extra.WriteString(b.String())
		extra.WriteString("\nADDITIONAL FILES YOU REQUESTED:\n")
		for _, f := range p.NeedFiles {
			c, err := ReadFileRel(t.Project, f)
			if err != nil {
				fmt.Fprintf(&extra, "\n=== %s === (NOT FOUND)\n", f)
				continue
			}
			if len(c) > 12000 {
				c = c[:12000] + "\n...[truncated]"
			}
			fmt.Fprintf(&extra, "\n=== %s ===\n%s\n", f, c)
		}
		jsonOut, usage, err = AskGuideJSON(cfg, guidePlanSystem, extra.String(), 4000)
		if err != nil {
			return nil, err
		}
		t.recordUsage(usage)
		t.logf("  guide: %s (%d in / %d out tokens)", usage.Provider, usage.In, usage.Out)
		if err := json.Unmarshal([]byte(jsonOut), &p); err != nil {
			return nil, fmt.Errorf("guide returned unparseable JSON on retry: %s", trunc(jsonOut, 200))
		}
	}
	return &p, nil
}

func workOnFile(cfg *Config, t *Task, step Step, before string) (string, error) {
	if step.Action == "create" {
		var b strings.Builder
		fmt.Fprintf(&b, "INSTRUCTION:\n%s\n\nCreate a new file: %s\n", step.Instruction, step.File)
		// A new file must be written in full, so give it real room.
		out, err := AskWorkerN(cfg, "", workerCreateSystem, b.String(), 4000)
		if err != nil {
			return "", err
		}
		if LastTruncated {
			return "", fmt.Errorf("the model ran out of output budget writing %s. "+
				"Ask for a smaller file, or raise max_output_tokens in %s",
				step.File, configPath())
		}
		return stripFences(out), nil
	}

	// Is the file ALREADY broken?
	//
	// If it is, every edit will fail syntax validation for a fault it did not
	// cause - which reads as "the model cannot do it" when the real problem is
	// damage already on disk. Detect it and say so, rather than burning three
	// attempts and an escalation on an unwinnable task.
	preBroken := CheckSyntax(step.File, before) != nil

	var b strings.Builder
	fmt.Fprintf(&b, "INSTRUCTION:\n%s\n\n", step.Instruction)
	if len(step.MustHave) > 0 {
		b.WriteString("THE RESULT MUST CONTAIN:\n")
		for _, m := range step.MustHave {
			fmt.Fprintf(&b, "- %s\n", m)
		}
		b.WriteString("\n")
	}
	if preBroken {
		t.logf("  NOTE: %s is already invalid before this edit -", step.File)
		t.logf("        syntax checking is disabled for it. Consider: superman undo")
	}

	// Standing standards go to the WORKER as well as the guide. The guide may
	// not restate them in every instruction, and the worker is the one
	// actually writing the code.
	if rules, err := ReadFileRel(cfg.projectRoot, ".ai/RULES.md"); err == nil && len(rules) < 4000 {
		fmt.Fprintf(&b, "PROJECT STANDARDS (apply to everything you write):\n%s\n\n", rules)
	}

	// Numbered, whole file. Line numbers must be the file's real numbers for
	// the edit ranges to mean anything, so no region extraction here.
	fmt.Fprintf(&b, "FILE: %s\n\n%s\n", step.File, numberLines(before, 1))
	b.WriteString("\nReply with @@ REPLACE start-end @@ blocks only, using the\n" +
		"line numbers in the left margin.\n")

	prompt := b.String()
	var lastErr error

	// Budget: an edit block is ~150 tokens, so 1500 is generous. But small
	// models often reply with the whole file instead, and that path is worth
	// keeping usable - so allow enough to reprint this file, plus headroom.
	budget := cfg.MaxOutputTokens
	if budget <= 0 {
		budget = 1500
	}
	if needed := len(before)/3 + 500; needed > budget {
		budget = needed
	}
	if budget > 8000 {
		budget = 8000 // beyond this it is rambling, not working
	}

	tries := cfg.LocalAttempts()
	for attempt := 1; attempt <= tries; attempt++ {
		// Always go through the configured worker.
		//
		// AskWorkerN reads WorkerProvider, which is empty whenever a roster is
		// in use - so calling it here silently sent every edit to the local
		// model even when the roster named an API. That is the difference
		// between three seconds and three minutes.
		var out string
		var err error
		w := cfg.ActiveWorkers()[0]
		if w.Provider != "" {
			last := 0
			out, err = askWorkerStream(cfg, w, workerSystem, prompt, budget,
				func(n int) {
					if n-last >= 400 {
						last = n
						fmt.Printf("      %d chars generated\n", n)
					}
				})
		} else {
			out, err = AskWorkerN(cfg, w.Local, workerSystem, prompt, budget)
		}
		if err != nil {
			// A timeout means this attempt got stuck. Retrying with corrective
			// feedback is far more likely to work than waiting longer.
			if strings.Contains(err.Error(), "did not answer within") {
				lastErr = err
				t.logf("  attempt %d timed out - the model got stuck, retrying", attempt)
				prompt = b.String() +
					"\nKeep your reply SHORT. Only the SEARCH/REPLACE blocks.\n"
				continue
			}
			return "", err
		}

		if LastTruncated {
			lastErr = fmt.Errorf("reply was cut off at the output limit")
			t.logf("  attempt %d: reply cut off at %d tokens - not applying a half-finished edit",
				attempt, budget)
			prompt = b.String() +
				"\nYour previous reply was TOO LONG and got cut off.\n" +
				"Reply with ONLY the changed lines as SEARCH/REPLACE blocks.\n" +
				"Do not reprint the whole file.\n"
			continue
		}

		result, applied, err := applyLineEdits(before, out)
		if err != nil {
			// Some models will emit the older SEARCH/REPLACE format regardless
			// of instructions. Accept it rather than fail on presentation.
			if r2, a2, e2 := applyEditBlocks(before, out); e2 == nil {
				result, applied, err = r2, a2, nil
			}
		}
		if err != nil {
			// Small models often ignore the format and return the whole file.
			// That is still usable - do not throw away minutes of work over
			// presentation.
			if whole, ok := looksLikeWholeFile(out, before); ok {
				t.logf("  attempt %d: got a whole file instead of blocks - using it", attempt)
				result, applied, err = whole, 1, nil
			} else {
				lastErr = err
				t.logf("  attempt %d failed: %v", attempt, trunc(err.Error(), 100))
				t.logf("    model actually said: %s", trunc(oneLine(out), 160))
				prompt = b.String() + fmt.Sprintf(
					"\nYour previous reply was REJECTED: %s\n"+
						"Reply with ONLY @@ REPLACE start-end @@ blocks, using the line\n"+
						"numbers in the left margin. Start your reply with @@.\n",
					trunc(err.Error(), 200))
				continue
			}
		}

		// Reject invalid code before it is ever shown or written. A small
		// model will produce syntactically broken output; discovering that
		// after writing means a damaged working tree.
		// Only hold the edit responsible for syntax if the file was valid to
		// begin with.
		if serr := CheckSyntax(step.File, result); serr != nil && !preBroken {
			lastErr = fmt.Errorf("edit produced invalid code: %v", serr)
			t.logf("  attempt %d: edit would break the file - %s",
				attempt, trunc(oneLine(serr.Error()), 90))
			prompt = b.String() + fmt.Sprintf(
				"\nYour previous edit produced INVALID code:\n%s\n"+
					"Look at the indentation and structure around the lines you changed.\n"+
					"Reply with corrected SEARCH/REPLACE blocks.\n", serr)
			continue
		}

		missing := ""
		for _, m := range step.MustHave {
			if m != "" && !strings.Contains(result, m) {
				missing = m
				break
			}
		}
		if missing != "" {
			lastErr = fmt.Errorf("result did not contain %q", missing)
			t.logf("  attempt %d: missing %q", attempt, trunc(missing, 40))
			prompt = b.String() + fmt.Sprintf(
				"\nYour previous reply did not produce %q. It must.\n", missing)
			continue
		}

		t.logf("  applied %d edit block(s)", applied)
		t.logf("  %s", LastTiming.String())
		return result, nil
	}
	return "", fmt.Errorf(
		"the local model could not produce a usable edit after %d attempts (%v).\n"+
			"    This is a limit of a small model, not a bug in the plan.\n"+
			"    Let your main AI write the edit instead:\n"+
			"        superman edit --file %s \"%s\"\n"+
			"        superman edit --apply",
		tries, lastErr, step.File, trunc(step.Instruction, 60))
}

func localFix(cfg *Config, t *Task, failures string) error {
	for i := range t.Changes {
		c := &t.Changes[i]
		if !c.Approved {
			continue
		}
		cur, err := ReadFileRel(t.Project, c.File)
		if err != nil {
			continue
		}
		prompt := fmt.Sprintf(
			"The build or tests failed after your change.\n\nERRORS:\n%s\n\nFILE: %s\n\n%s\n\n"+
				"Fix ONLY what is needed to make this pass.\n"+
				"Reply with SEARCH/REPLACE blocks only.\n",
			failures, c.File, cur)

		out, err := AskWorker(cfg, "", workerSystem, prompt)
		if err != nil {
			return err
		}
		fixed, applied, err := applyEditBlocks(cur, out)
		if err != nil {
			t.logf("  could not apply fix to %s: %v", c.File, trunc(err.Error(), 100))
			continue
		}
		// A fix should be small. If the model rewrites half the file to make a
		// test pass, that is not a fix - it is damage, and it compounds over
		// three attempts.
		if serr := CheckSyntax(c.File, fixed); serr != nil {
			t.logf("  rejected fix for %s: it would break the file (%s)",
				c.File, trunc(oneLine(serr.Error()), 70))
			continue
		}
		if len(fixed) > len(cur)*3/2 || len(fixed) < len(cur)/2 {
			t.logf("  rejected fix for %s: it changed the file size too much (%d -> %d bytes)",
				c.File, len(cur), len(fixed))
			continue
		}
		if err := WriteFileRel(t.Project, c.File, fixed); err != nil {
			return err
		}
		c.After = fixed
		c.Diff = makeDiff(c.File, c.Before, fixed)
		t.logf("  fixed %s (%d block(s))", c.File, applied)
	}
	return nil
}

// escalateAfterRetriesExhausted is the second place escalation can trigger,
// alongside workOnFile's escalation when the worker fails to produce an edit
// at all. This one covers a different failure: the worker DID produce an
// edit and it applied cleanly, but the project's own build/test still fails
// after MaxLocalRetries free local-fix attempts. Before this existed, that
// path went straight to t.fail with no escalation ever offered - a gap that
// showed up as a real, avoidable FAIL in bench-compare (add-struct-field)
// where the baseline run's worker output happened to need this exact
// recovery. Same policy as the other escalation site: askYesNo, so
// -escalate/auto_escalate governs both consistently.
//
// Returns true if escalation was taken and the checks pass afterward -
// callers should treat that as verifyCleanly and continue rather than fail.
func escalateAfterRetriesExhausted(cfg *Config, t *Task, plan []Step, cmds []VerifyCmd, baseline []VerifyResult, failures string) bool {
	if !askYesNo(cfg, fmt.Sprintf(
		"Local fixes did not resolve the failures after %d attempts. "+
			"Use your main AI instead? (costs ~2-4k tokens)", cfg.MaxLocalRetries)) {
		t.mu.Lock()
		t.Escalations = append(t.Escalations, EscalationEvent{
			File: "(verify)", Offered: true, Taken: false,
		})
		t.mu.Unlock()
		return false
	}

	stepFor := func(file string) Step {
		for _, s := range plan {
			if s.File == file {
				return s
			}
		}
		return Step{File: file, Instruction: "Fix the build/test failures below."}
	}

	fixedAny := false
	for i := range t.Changes {
		c := &t.Changes[i]
		if !c.Approved {
			continue
		}
		cur, err := ReadFileRel(t.Project, c.File)
		if err != nil {
			continue
		}
		step := stepFor(c.File)
		step.Instruction = fmt.Sprintf(
			"The build or tests failed after your change.\n\nERRORS:\n%s\n\n"+
				"Fix ONLY what is needed to make this pass, keeping the original "+
				"intent (%s).", failures, step.Instruction)

		fixed, usage, err := guideWritesEdit(cfg, t, step, cur)
		t.mu.Lock()
		t.Escalations = append(t.Escalations, EscalationEvent{
			File: c.File, Offered: true, Taken: true,
			Succeeded: err == nil,
			InTokens:  usage.In, OutTokens: usage.Out,
			CostUSD: (float64(usage.In)*3 + float64(usage.Out)*15) / 1_000_000,
		})
		t.mu.Unlock()
		if err != nil {
			t.logf("  guide could not fix %s: %v", c.File, trunc(err.Error(), 100))
			continue
		}
		if err := WriteFileRel(t.Project, c.File, fixed); err != nil {
			t.logf("  could not write guide's fix to %s: %v", c.File, err)
			continue
		}
		c.After = fixed
		c.Diff = makeDiff(c.File, c.Before, fixed)
		t.logf("  guide fixed %s", c.File)
		fixedAny = true
	}
	if !fixedAny {
		return false
	}

	t.logf("running checks (after escalation)")
	results := RunVerify(t.Project, cmds)
	if AllOK(results) {
		t.logf("all checks passed")
		return true
	}
	if len(onlyNewFailures(baseline, results)) == 0 {
		t.logf("checks fail, but they failed before this change too - not caused by this edit")
		return true
	}
	return false
}

func verifyWithGuide(cfg *Config, t *Task, plan []Step) error {
	var b strings.Builder
	b.WriteString("INSTRUCTIONS YOU GAVE:\n")
	for _, s := range plan {
		fmt.Fprintf(&b, "- %s: %s\n", s.File, s.Instruction)
	}
	b.WriteString("\nDIFF THE JUNIOR PRODUCED:\n")
	n := 0
	for _, c := range t.Changes {
		if c.Approved && strings.TrimSpace(c.Diff) != "" {
			b.WriteString(c.Diff)
			b.WriteString("\n")
			n++
		}
	}
	if n == 0 {
		// Nothing changed, so there is nothing to review. Asking anyway wastes
		// tokens and gets back a confused answer about a missing diff.
		return nil
	}

	jsonOut, usage, err := AskGuideJSON(cfg, guideVerifySystem, b.String(), 1500)
	if err != nil {
		return err
	}
	t.recordUsage(usage)
	t.logf("  guide: %s (%d in / %d out tokens)", usage.Provider, usage.In, usage.Out)

	var vr VerifyReport
	if err := json.Unmarshal([]byte(jsonOut), &vr); err != nil {
		return fmt.Errorf("unparseable verify response: %s", trunc(jsonOut, 200))
	}
	if vr.OK {
		t.logf("guide: work matches the instructions")
	} else {
		for _, p := range vr.Problems {
			t.logf("guide found a problem in %s: %s", p.File, p.Problem)
			t.logf("   fix: %s", p.Fix)
		}
	}
	if vr.Lesson != "" {
		appendLesson(t.Project, vr.Lesson)
		t.logf("learned: %s", vr.Lesson)
	}
	return nil
}

// ---------------------------------------------------------------- helpers

func (t *Task) fail(format string, a ...any) {
	t.State = StateFailed
	t.Error = fmt.Sprintf(format, a...)
	t.logf("FAILED: %s", t.Error)
}

// Rough cost estimate. Adjust rates in the config if you switch providers.
func (t *Task) recordUsage(u Usage) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.GuideIn += u.In
	t.GuideOut += u.Out
	t.Provider = u.Provider
	t.CostUSD += (float64(u.In)*3 + float64(u.Out)*15) / 1_000_000
}

var fenceRe = regexp.MustCompile("(?s)^\\s*```[a-zA-Z0-9]*\\s*\n(.*?)\n?\\s*```\\s*$")

var thinkRe = regexp.MustCompile(`(?s)<think>.*?</think>`)

func stripFences(s string) string {
	// Some models emit a reasoning block even when told not to. It is never
	// part of the answer, and left in place it breaks edit-block parsing.
	s = thinkRe.ReplaceAllString(s, "")
	s = strings.TrimSpace(s)
	if m := fenceRe.FindStringSubmatch(s); m != nil {
		return m[1]
	}
	return s
}

var wordRe = regexp.MustCompile(`[A-Za-z_][A-Za-z0-9_]{2,}`)

// stopWords are words that describe WHAT to do rather than WHERE. They must
// never influence file selection. "add a docstring to the startup function"
// once selected helper_functions.py purely because "function" appeared in the
// filename - the request had nothing to do with that file.
var stopWords = map[string]bool{
	// plain english
	"the": true, "and": true, "for": true, "that": true, "this": true,
	"with": true, "from": true, "into": true, "should": true, "need": true,
	"want": true, "please": true, "can": true, "you": true, "when": true,
	"all": true, "any": true, "our": true, "its": true, "not": true,
	"but": true, "are": true, "was": true, "has": true, "have": true,
	"there": true, "then": true, "than": true, "also": true, "some": true,
	"make": true, "sure": true, "each": true, "every": true, "where": true,

	// verbs describing the action, not the location
	"add": true, "fix": true, "update": true, "change": true, "remove": true,
	"delete": true, "create": true, "implement": true, "refactor": true,
	"rename": true, "move": true, "write": true, "modify": true, "improve": true,
	"handle": true, "support": true, "enable": true, "disable": true,
	"replace": true, "convert": true, "migrate": true, "check": true,
	"ensure": true, "allow": true, "use": true, "using": true, "set": true,

	// generic programming vocabulary - present in every codebase
	"function": true, "functions": true, "method": true, "methods": true,
	"class": true, "classes": true, "variable": true, "value": true,
	"code": true, "file": true, "files": true, "line": true, "lines": true,
	"docstring": true, "docstrings": true, "comment": true, "comments": true,
	"doc": true, "docs": true, "documentation": true,
	"test": true, "tests": true, "testing": true,
	"import": true, "imports": true, "module": true, "package": true,
	"parameter": true, "parameters": true, "param": true, "args": true,
	"return": true, "returns": true, "type": true, "types": true,
	"error": true, "errors": true, "exception": true, "log": true, "logging": true,
	"app": true, "application": true, "project": true, "codebase": true,
	"def": true, "self": true, "new": true, "old": true, "main": true,
}

func extractTerms(req string) []string {
	var out []string
	seen := map[string]bool{}
	for _, w := range wordRe.FindAllString(req, -1) {
		l := strings.ToLower(w)
		// A capitalized word - Add, User, Sum - reads as an identifier
		// reference even when its lowercase form is a stop word. "Add a
		// helper" is noise, but "after the existing Add function" is
		// naming a real symbol, and stripping it can leave GrepScored with
		// nothing to match on at all when every other word in the request
		// is generic (types, connectives) rather than project-specific.
		isCapitalized := w != l && w[:1] == strings.ToUpper(w[:1])
		if stopWords[l] && !isCapitalized {
			continue
		}
		if seen[l] {
			continue
		}
		seen[l] = true
		out = append(out, w)
	}
	return out
}

// makeDiff produces a clean line diff using longest-common-subsequence, so
// unchanged lines are never shown as delete+add. A noisy diff makes review
// useless, and review is the whole point of this screen.
func makeDiff(path, before, after string) string {
	if before == after {
		return ""
	}
	bl := splitLines(before)
	al := splitLines(after)

	var b strings.Builder
	fmt.Fprintf(&b, "--- %s\n+++ %s\n", path, path)

	// LCS is O(n*m); on very large files fall back to a whole-file replace
	// rather than allocating gigabytes.
	if len(bl) > 3000 || len(al) > 3000 {
		fmt.Fprintf(&b, "  [file too large for line diff: %d -> %d lines]\n", len(bl), len(al))
		return b.String()
	}

	ops := lcsDiff(bl, al)
	for _, op := range ops {
		switch op.kind {
		case ' ':
			fmt.Fprintf(&b, "  %s\n", op.text)
		case '+':
			fmt.Fprintf(&b, "+ %s\n", op.text)
		case '-':
			fmt.Fprintf(&b, "- %s\n", op.text)
		}
		if b.Len() > 60000 {
			b.WriteString("...[diff truncated]\n")
			break
		}
	}
	return b.String()
}

type diffOp struct {
	kind byte // ' ' keep, '+' added, '-' removed
	text string
}

func lcsDiff(a, b []string) []diffOp {
	n, m := len(a), len(b)
	// dp[i][j] = length of LCS of a[i:] and b[j:]
	dp := make([][]int, n+1)
	for i := range dp {
		dp[i] = make([]int, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if a[i] == b[j] {
				dp[i][j] = dp[i+1][j+1] + 1
			} else if dp[i+1][j] >= dp[i][j+1] {
				dp[i][j] = dp[i+1][j]
			} else {
				dp[i][j] = dp[i][j+1]
			}
		}
	}
	var ops []diffOp
	i, j := 0, 0
	for i < n && j < m {
		switch {
		case a[i] == b[j]:
			ops = append(ops, diffOp{' ', a[i]})
			i++
			j++
		case dp[i+1][j] >= dp[i][j+1]:
			ops = append(ops, diffOp{'-', a[i]})
			i++
		default:
			ops = append(ops, diffOp{'+', b[j]})
			j++
		}
	}
	for ; i < n; i++ {
		ops = append(ops, diffOp{'-', a[i]})
	}
	for ; j < m; j++ {
		ops = append(ops, diffOp{'+', b[j]})
	}
	return collapseContext(ops, 3)
}

func splitLines(s string) []string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	lines := strings.Split(s, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

// collapseContext hides long runs of unchanged lines so the reviewer sees the
// change, not the file.
func collapseContext(ops []diffOp, ctx int) []diffOp {
	keep := make([]bool, len(ops))
	for i, op := range ops {
		if op.kind == ' ' {
			continue
		}
		for j := i - ctx; j <= i+ctx; j++ {
			if j >= 0 && j < len(ops) {
				keep[j] = true
			}
		}
	}
	var out []diffOp
	skipping := false
	for i, op := range ops {
		if keep[i] {
			skipping = false
			out = append(out, op)
			continue
		}
		if !skipping {
			out = append(out, diffOp{' ', "..."})
			skipping = true
		}
	}
	return out
}

func appendLesson(project, lesson string) {
	path := ".ai/RULES.md"
	cur, err := ReadFileRel(project, path)
	if err != nil {
		cur = "# Project Rules\n\n## Learned rules\n"
	}
	if strings.Contains(cur, lesson) {
		return
	}
	if !strings.Contains(cur, "## Learned rules") {
		cur += "\n\n## Learned rules\n"
	}
	cur += "- " + lesson + "\n"
	_ = WriteFileRel(project, path, cur)
}

// ---------------------------------------------------------------- edit blocks

// applyEditBlocks applies SEARCH/REPLACE blocks to a file.
//
// This exists because printing a whole file is unaffordable on CPU inference.
// A 300-line file is ~4000 output tokens; at 3-4 tokens/sec that is roughly
// 18 minutes for ONE file. Emitting only the changed lines is typically 20-50x
// less output, which turns minutes into seconds.
func applyEditBlocks(original, response string) (string, int, error) {
	blocks := parseEditBlocks(response)
	if len(blocks) == 0 {
		return "", 0, fmt.Errorf("no SEARCH/REPLACE blocks found in the model's reply")
	}

	out := original
	applied := 0
	for i, b := range blocks {
		if b.Search == "" {
			// An empty SEARCH means "append this".
			out = strings.TrimRight(out, "\n") + "\n\n" + b.Replace + "\n"
			applied++
			continue
		}
		switch strings.Count(out, b.Search) {
		case 1:
			out = strings.Replace(out, b.Search, b.Replace, 1)
			applied++
		case 0:
			// Models retype rather than copy, so the SEARCH text drifts:
			// a tab becomes spaces, trailing whitespace vanishes, a blank
			// line moves. Try progressively looser matching before giving up -
			// the intent is unambiguous even when the characters are not.
			if fixed, ok := looseReplace(out, b.Search, b.Replace); ok {
				out = fixed
				applied++
				continue
			}
			if fixed, ok := anchorReplace(out, b.Search, b.Replace); ok {
				out = fixed
				applied++
				continue
			}
			// Name the first line that differs. "did not match" sends the
			// model guessing; pointing at the line gets it right next time.
			hint := firstMismatch(out, b.Search)
			return "", applied, fmt.Errorf(
				"block %d did not match the file.%s\n    Your SEARCH text started: %s",
				i+1, hint, trunc(oneLine(b.Search), 160))
		default:
			return "", applied, fmt.Errorf(
				"block %d matched more than once - not enough context to be unambiguous", i+1)
		}
	}
	return out, applied, nil
}

type editBlock struct{ Search, Replace string }

func parseEditBlocks(s string) []editBlock {
	var out []editBlock
	s = strings.ReplaceAll(s, "\r\n", "\n")
	lines := strings.Split(s, "\n")

	var cur editBlock
	var buf []string
	state := 0 // 0 = outside, 1 = collecting SEARCH, 2 = collecting REPLACE

	flush := func() {
		if state == 2 {
			cur.Replace = strings.Join(buf, "\n")
			out = append(out, cur)
		}
		cur = editBlock{}
		buf = nil
		state = 0
	}

	for _, ln := range lines {
		t := strings.TrimSpace(ln)
		switch {
		case strings.HasPrefix(t, "<<<<<<<"):
			flush()
			state = 1
			buf = nil
		case strings.HasPrefix(t, "=======") && state == 1:
			cur.Search = strings.Join(buf, "\n")
			buf = nil
			state = 2
		case strings.HasPrefix(t, ">>>>>>>") && state == 2:
			cur.Replace = strings.Join(buf, "\n")
			out = append(out, cur)
			cur = editBlock{}
			buf = nil
			state = 0
		default:
			if state != 0 {
				buf = append(buf, ln)
			}
		}
	}
	flush()
	return out
}

// looseReplace retries a failed match ignoring leading whitespace, which is
// where small models most often drift.
func looseReplace(content, search, replace string) (string, bool) {
	norm := func(s string) string {
		var b []string
		for _, l := range strings.Split(s, "\n") {
			b = append(b, strings.TrimSpace(l))
		}
		return strings.Join(b, "\n")
	}
	target := norm(search)
	if target == "" {
		return "", false
	}
	srcLines := strings.Split(content, "\n")
	n := len(strings.Split(search, "\n"))

	// Find EVERY match before acting. Taking the first one silently edits the
	// wrong copy when a file has two similar blocks - a corruption that is
	// hard to spot in review because the diff looks plausible.
	var at []int
	for i := 0; i+n <= len(srcLines); i++ {
		if norm(strings.Join(srcLines[i:i+n], "\n")) == target {
			at = append(at, i)
		}
	}
	if len(at) != 1 {
		return "", false
	}
	i := at[0]

	// Preserve the file's own indentation on the first replaced line.
	indent := srcLines[i][:len(srcLines[i])-len(strings.TrimLeft(srcLines[i], " \t"))]
	var rep []string
	for j, l := range strings.Split(replace, "\n") {
		if j == 0 {
			rep = append(rep, indent+strings.TrimLeft(l, " \t"))
		} else {
			rep = append(rep, l)
		}
	}
	merged := append([]string{}, srcLines[:i]...)
	merged = append(merged, rep...)
	merged = append(merged, srcLines[i+n:]...)
	return strings.Join(merged, "\n"), true
}

// ---------------------------------------------------------------- regions

// extractRegion returns only the part of a file that the instruction concerns.
//
// This is the single biggest speed lever on CPU. Time is dominated by reading
// the prompt, not writing the answer: a 643-line file is roughly 8,000 input
// tokens, and a 4-core laptop CPU chews through those at ~20/sec - about
// seven minutes before the model has written a single character. Sending 80
// relevant lines instead of 643 cuts that by ~8x.
//
// Returns the snippet, the 1-based line it starts at, and whether it is partial.
func extractRegion(content string, step Step, window int) (string, int, bool) {
	lines := strings.Split(content, "\n")

	// Small files: just send everything, the overhead is not worth it.
	if len(lines) <= 160 {
		return content, 1, false
	}

	terms := regionTerms(step)
	if len(terms) == 0 {
		return content, 1, false
	}

	// Score every line, then find the densest cluster.
	score := make([]int, len(lines))
	for i, l := range lines {
		low := strings.ToLower(l)
		for t, w := range terms {
			if strings.Contains(low, t) {
				score[i] += w
			}
		}
	}

	best, bestSum := -1, 0
	span := 20
	for i := range lines {
		sum := 0
		for j := i; j < i+span && j < len(lines); j++ {
			sum += score[j]
		}
		if sum > bestSum {
			bestSum, best = sum, i
		}
	}
	if best < 0 || bestSum == 0 {
		return content, 1, false
	}

	start := best - window
	if start < 0 {
		start = 0
	}
	end := best + span + window
	if end > len(lines) {
		end = len(lines)
	}

	// Always keep the import block - edits frequently need to add one.
	head := ""
	if start > 0 {
		hEnd := 30
		if hEnd > len(lines) {
			hEnd = len(lines)
		}
		if hEnd < start {
			head = strings.Join(lines[:hEnd], "\n") +
				"\n\n# ... lines " + fmt.Sprint(hEnd+1) + "-" + fmt.Sprint(start) + " omitted ...\n\n"
		}
	}

	body := strings.Join(lines[start:end], "\n")
	if end < len(lines) {
		body += "\n\n# ... rest of file omitted ...\n"
	}
	return head + body, start + 1, true
}

// regionTerms pulls locating words out of the instruction. Identifiers the
// guide named are the strongest signal available - they are usually the exact
// symbol to edit.
func regionTerms(step Step) map[string]int {
	terms := map[string]int{}

	// must_have strings are literal and highly specific.
	for _, m := range step.MustHave {
		for _, w := range wordRe.FindAllString(m, -1) {
			if len(w) >= 4 && !stopWords[strings.ToLower(w)] {
				terms[strings.ToLower(w)] = 10
			}
		}
	}
	for _, w := range wordRe.FindAllString(step.Instruction, -1) {
		l := strings.ToLower(w)
		if len(w) < 4 || stopWords[l] {
			continue
		}
		// snake_case / CamelCase words are almost certainly identifiers.
		weight := 3
		if strings.Contains(w, "_") || (w != l && w != strings.ToUpper(w)) {
			weight = 8
		}
		if terms[l] < weight {
			terms[l] = weight
		}
	}
	return terms
}

// looksLikeWholeFile reports whether a reply is the complete edited file
// rather than SEARCH/REPLACE blocks.
//
// Small models regularly ignore the requested format. The content can still be
// perfectly good, and on a CPU each attempt costs minutes - so recognise it and
// use it instead of failing.
func looksLikeWholeFile(out, before string) (string, bool) {
	trimmed := strings.TrimSpace(out)
	if trimmed == "" || strings.Contains(trimmed, "<<<<<<<") {
		return "", false
	}
	// Judge on the trimmed text, but return the original: stripping a trailing
	// newline would silently modify every file this path touches.
	out = trimmed
	if !strings.HasSuffix(out, "\n") {
		out += "\n"
	}
	// Must be a plausible size: not a truncated fragment, not wild invention.
	if len(out) < len(before)/2 || len(out) > len(before)*3 {
		return "", false
	}
	// Must share the file's opening structure, or it is not the same file.
	head := firstCodeLine(before)
	if head != "" && !strings.Contains(out, head) {
		return "", false
	}
	// Prose replies are not files.
	if strings.HasPrefix(out, "Here") || strings.HasPrefix(out, "Sure") ||
		strings.HasPrefix(out, "I ") || strings.HasPrefix(out, "The ") {
		return "", false
	}
	return out, true
}

func firstCodeLine(s string) string {
	for _, l := range strings.Split(s, "\n") {
		t := strings.TrimSpace(l)
		if t != "" && !strings.HasPrefix(t, "#") && !strings.HasPrefix(t, "//") {
			return t
		}
	}
	return ""
}

func oneLine(s string) string {
	s = strings.ReplaceAll(strings.TrimSpace(s), "\n", " | ")
	return strings.Join(strings.Fields(s), " ")
}

// guideWritesEdit asks the main AI to produce the edit when the local model
// cannot.
//
// This is the safety net that stops a weak local model becoming a dead end.
// It sends one file and one instruction - a few thousand tokens - and only
// when the free attempts have already failed.
//
// Returns the exact Usage of its one guide call alongside the result, so
// callers that need to attribute escalation cost separately from plan/verify
// cost (Run's EscalationEvent bookkeeping) don't have to snapshot totals
// before and after and subtract - the number is already known here.
func guideWritesEdit(cfg *Config, t *Task, step Step, before string) (string, Usage, error) {
	var b strings.Builder
	fmt.Fprintf(&b, "TASK:\n%s\n\n", step.Instruction)
	if len(step.MustHave) > 0 {
		b.WriteString("THE RESULT MUST CONTAIN:\n")
		for _, m := range step.MustHave {
			fmt.Fprintf(&b, "- %s\n", m)
		}
		b.WriteString("\n")
	}
	fmt.Fprintf(&b, "FILE: %s\n\n%s\n", step.File, numberLines(before, 1))

	out, usage, err := AskGuide(cfg, workerSystem, b.String(), 4000)
	if err != nil {
		return "", Usage{}, err
	}
	t.recordUsage(usage)
	t.logf("  guide: %s (%d in / %d out tokens)", usage.Provider, usage.In, usage.Out)

	result, applied, err := applyLineEdits(before, out)
	if err != nil {
		if r2, a2, e2 := applyEditBlocks(before, stripFences(out)); e2 == nil {
			result, applied, err = r2, a2, nil
		}
	}
	if err != nil {
		if whole, ok := looksLikeWholeFile(stripFences(out), before); ok {
			return whole, usage, nil
		}
		return "", usage, fmt.Errorf("could not apply the guide's edit: %w", err)
	}
	if serr := CheckSyntax(step.File, result); serr != nil {
		return "", usage, fmt.Errorf("the guide's edit produced invalid code: %v", serr)
	}
	t.logf("  applied %d edit block(s) from the guide", applied)
	return result, usage, nil
}

// LocalAttempts is how many times the local model may try one file before
// escalation is offered. More attempts cost only your own CPU, so on a slow
// machine the trade is time, not money.
func (c *Config) LocalAttempts() int {
	if c.LocalTries > 0 {
		return c.LocalTries
	}
	return 3
}

// askYesNo prompts on the terminal. Escalation spends tokens, so it is your
// decision, not the tool's - unless you have said otherwise with -y or
// auto_escalate.
func askYesNo(cfg *Config, question string) bool {
	if cfg.AutoEscalate {
		fmt.Println("  " + question + "  [auto_escalate is on -> yes]")
		return true
	}
	fmt.Printf("\n  %s (y/N) ", question)
	var ans string
	fmt.Scanln(&ans)
	return strings.EqualFold(strings.TrimSpace(ans), "y")
}

// extractJSON pulls a complete JSON object out of a reply.
//
// Models routinely wrap JSON in prose and markdown fences despite being told
// not to - "Here is the instruction:" followed by ```json. Refusing those
// replies fails the whole task over presentation, so find the object instead.
//
// A reply that free-forms an answer (ignoring the "JSON only" instruction
// entirely) can still contain an unrelated '{' - a code snippet, a struct
// literal - before any real JSON object. Taking the first brace blindly
// extracts that instead and fails to parse for a confusing reason. So this
// tries every top-level '{' in turn, extracting the balanced span from each
// and returning the first one that is actually valid JSON; if none of them
// are, it falls back to the original first-brace span so the caller's error
// message still shows the most plausible candidate rather than nothing.
func extractJSON(s string) string {
	s = thinkRe.ReplaceAllString(s, "")

	spans := balancedBraceSpans(s)
	if len(spans) == 0 {
		return strings.TrimSpace(s)
	}
	for _, span := range spans {
		if json.Valid([]byte(span)) {
			return span
		}
	}
	// Nothing validated - hand back the first candidate so the error names
	// the most plausible problem rather than an arbitrary one.
	return spans[0]
}

// balancedBraceSpans returns every top-level {...} substring of s, in the
// order their opening brace appears, ignoring braces inside quoted strings.
// "Top-level" means it does not also return the nested objects inside an
// already-returned span - each span is a complete, self-contained candidate.
func balancedBraceSpans(s string) []string {
	var spans []string
	inStr := false
	escaped := false
	depth := 0
	start := -1

	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case escaped:
			escaped = false
		case c == '\\' && inStr:
			escaped = true
		case c == '"':
			inStr = !inStr
		case inStr:
			// braces inside strings are not structure
		case c == '{':
			if depth == 0 {
				start = i
			}
			depth++
		case c == '}':
			if depth > 0 {
				depth--
				if depth == 0 && start >= 0 {
					spans = append(spans, s[start:i+1])
					start = -1
				}
			}
		}
	}
	// An unterminated final object (truncated reply) is still worth trying -
	// include it so a caller can at least see how far the JSON got.
	if depth > 0 && start >= 0 {
		spans = append(spans, strings.TrimSpace(s[start:]))
	}
	return spans
}

// stepsAlreadySatisfied reports whether every step's required strings are
// already present in the target files.
//
// This is the cheap guard against redoing finished work. The guide is asked to
// spot it, but guides are inconsistent - and discovering it after three
// minutes of local generation is far too late. Reading the file costs
// microseconds.
func stepsAlreadySatisfied(project string, steps []Step) (bool, string) {
	checked := 0
	var names []string

	for _, st := range steps {
		if st.Action == "create" {
			// A file that does not exist yet is definitely not done.
			if _, err := ReadFileRel(project, st.File); err != nil {
				return false, ""
			}
		}
		if len(st.MustHave) == 0 {
			return false, "" // nothing to verify against; assume work is needed
		}
		content, err := ReadFileRel(project, st.File)
		if err != nil {
			return false, ""
		}
		for _, m := range st.MustHave {
			if m == "" {
				continue
			}
			if !strings.Contains(content, m) {
				return false, ""
			}
		}
		checked++
		names = append(names, st.File)
	}
	if checked == 0 {
		return false, ""
	}
	return true, strings.Join(names, ", ")
}

// buildWorkerPrompt assembles the edit prompt and its output budget.
// Shared by the single-worker path and the competition path so both send
// exactly the same instructions.
func buildWorkerPrompt(cfg *Config, step Step, before string) (system, user string, budget int) {
	var b strings.Builder
	fmt.Fprintf(&b, "INSTRUCTION:\n%s\n\n", step.Instruction)
	if len(step.MustHave) > 0 {
		b.WriteString("THE RESULT MUST CONTAIN:\n")
		for _, m := range step.MustHave {
			fmt.Fprintf(&b, "- %s\n", m)
		}
		b.WriteString("\n")
	}

	// Standing standards go to the WORKER as well as the guide. The guide may
	// not restate them in every instruction, and the worker is the one
	// actually writing the code.
	if rules, err := ReadFileRel(cfg.projectRoot, ".ai/RULES.md"); err == nil && len(rules) < 4000 {
		fmt.Fprintf(&b, "PROJECT STANDARDS (apply to everything you write):\n%s\n\n", rules)
	}

	// Whole file, numbered. Line numbers only work if they are the file's real
	// numbers, so a partial view would have to be offset - simpler and safer
	// to send everything and let the model address any line.
	fmt.Fprintf(&b, "FILE: %s\n\n%s\n", step.File, numberLines(before, 1))
	b.WriteString("\nReply with @@ REPLACE start-end @@ blocks only.\n")

	budget = cfg.MaxOutputTokens
	if budget <= 0 {
		budget = 1500
	}
	if needed := len(before)/3 + 500; needed > budget {
		budget = needed
	}
	if budget > 8000 {
		budget = 8000
	}
	return workerSystem, b.String(), budget
}

// anchorReplace matches a multi-line block by its first and last lines.
//
// A model reproducing eight lines of code will usually get the first and last
// right and drift somewhere in the middle - a tab rendered as spaces, a blank
// line added, trailing whitespace dropped. Exact matching fails on all of
// those, and so does whitespace-insensitive matching if the drift is
// structural rather than positional.
//
// Anchoring on the endpoints is safe because both must match after
// normalisation AND the span must be the right length. Ambiguity is refused
// rather than guessed: if the anchors appear more than once, we bail.
func anchorReplace(content, search, replace string) (string, bool) {
	sLines := splitLines(search)
	if len(sLines) < 2 {
		return "", false // single line: exact and loose matching already tried
	}

	norm := func(s string) string { return strings.Join(strings.Fields(s), " ") }

	first := norm(sLines[0])
	last := norm(sLines[len(sLines)-1])
	if first == "" || last == "" {
		return "", false
	}

	cLines := splitLines(content)
	want := len(sLines)

	// Collect every span whose endpoints match and whose length is close to
	// the original. A tolerance of one line absorbs an added or dropped blank.
	type span struct{ start, end int }
	var found []span
	for i := range cLines {
		if norm(cLines[i]) != first {
			continue
		}
		for n := want - 1; n <= want+1; n++ {
			j := i + n - 1
			if n < 2 || j >= len(cLines) {
				continue
			}
			if norm(cLines[j]) == last {
				found = append(found, span{i, j})
				break
			}
		}
	}

	// Exactly one match, or this is a guess - and a wrong guess corrupts code.
	if len(found) != 1 {
		return "", false
	}

	sp := found[0]

	// The interior must be recognisably the same code, not merely bookended by
	// the same lines. Require most non-trivial interior lines to appear.
	interior := map[string]bool{}
	for _, l := range sLines[1 : len(sLines)-1] {
		if n := norm(l); len(n) > 3 {
			interior[n] = true
		}
	}
	if len(interior) > 0 {
		hits := 0
		for k := sp.start + 1; k < sp.end; k++ {
			if interior[norm(cLines[k])] {
				hits++
			}
		}
		if float64(hits) < float64(len(interior))*0.7 {
			return "", false
		}
	}

	// Preserve the file's own indentation on the replacement's first line.
	indent := cLines[sp.start][:len(cLines[sp.start])-len(strings.TrimLeft(cLines[sp.start], " \t"))]
	rLines := splitLines(replace)
	if len(rLines) > 0 {
		rLines[0] = indent + strings.TrimLeft(rLines[0], " \t")
	}

	merged := append([]string{}, cLines[:sp.start]...)
	merged = append(merged, rLines...)
	merged = append(merged, cLines[sp.end+1:]...)

	out := strings.Join(merged, "\n")
	if strings.HasSuffix(content, "\n") {
		out += "\n"
	}
	return out, true
}

// firstMismatch reports which line of a SEARCH block is not in the file.
//
// Feeding this back is what turns a retry into a fix: the model learns the
// specific line it invented, rather than being told the whole block was wrong
// and guessing again.
func firstMismatch(content, search string) string {
	norm := func(s string) string { return strings.Join(strings.Fields(s), " ") }

	have := map[string]bool{}
	for _, l := range splitLines(content) {
		if n := norm(l); n != "" {
			have[n] = true
		}
	}
	for i, l := range splitLines(search) {
		n := norm(l)
		if n == "" {
			continue
		}
		if !have[n] {
			return fmt.Sprintf("\n    Line %d of your SEARCH is not in the file: %q",
				i+1, trunc(strings.TrimSpace(l), 90))
		}
	}
	return "\n    Every line exists but not in that order or that grouping." +
		" Copy a smaller, contiguous block."
}

// ---------------------------------------------------------------- line edits

// lineBlockRe matches "@@ REPLACE 412-419 @@".
var lineBlockRe = regexp.MustCompile(`(?m)^\s*@@\s*REPLACE\s+(\d+)\s*-\s*(\d+)\s*@@\s*$`)
var lineEndRe = regexp.MustCompile(`(?m)^\s*@@\s*END\s*@@\s*$`)

type lineEdit struct {
	from, to int // 1-based, inclusive
	body     string
}

// applyLineEdits replaces line ranges.
//
// This exists because text matching is the wrong primitive here. Asking a
// model to reproduce eight lines character-for-character fails constantly -
// tabs become spaces, whitespace drifts, a line gets retyped from memory - and
// every failure costs a retry on a large file. Line numbers cannot drift: the
// model reads them from the margin and the edit either addresses a real range
// or it does not.
func applyLineEdits(original, response string) (string, int, error) {
	edits, err := parseLineEdits(response)
	if err != nil {
		return "", 0, err
	}
	if len(edits) == 0 {
		return "", 0, fmt.Errorf("no @@ REPLACE blocks found in the model's reply")
	}

	lines := splitLines(original)

	// Apply from the bottom up so earlier edits do not shift later ranges.
	sort.Slice(edits, func(i, j int) bool { return edits[i].from > edits[j].from })

	for _, e := range edits {
		if e.from < 1 || e.to < e.from || e.to > len(lines) {
			return "", 0, fmt.Errorf(
				"block referenced lines %d-%d but the file has %d lines",
				e.from, e.to, len(lines))
		}
		body := splitLines(e.body)
		merged := append([]string{}, lines[:e.from-1]...)
		merged = append(merged, body...)
		merged = append(merged, lines[e.to:]...)
		lines = merged
	}

	out := strings.Join(lines, "\n")
	if strings.HasSuffix(original, "\n") && !strings.HasSuffix(out, "\n") {
		out += "\n"
	}
	return out, len(edits), nil
}

func parseLineEdits(response string) ([]lineEdit, error) {
	response = thinkRe.ReplaceAllString(response, "")
	var edits []lineEdit

	locs := lineBlockRe.FindAllStringSubmatchIndex(response, -1)
	for _, loc := range locs {
		from, err1 := strconv.Atoi(response[loc[2]:loc[3]])
		to, err2 := strconv.Atoi(response[loc[4]:loc[5]])
		if err1 != nil || err2 != nil {
			continue
		}
		rest := response[loc[1]:]
		end := lineEndRe.FindStringIndex(rest)
		var body string
		if end == nil {
			// Missing END marker: take up to the next block, or the rest.
			if next := lineBlockRe.FindStringIndex(rest); next != nil {
				body = rest[:next[0]]
			} else {
				body = rest
			}
		} else {
			body = rest[:end[0]]
		}
		edits = append(edits, lineEdit{from, to, strings.Trim(body, "\n")})
	}
	return edits, nil
}

// numberLines renders a file with a line-number margin.
func numberLines(content string, startAt int) string {
	var b strings.Builder
	for i, l := range splitLines(content) {
		fmt.Fprintf(&b, "%5d| %s\n", startAt+i, l)
	}
	return b.String()
}
