package main

// Manual guide mode.
//
// Instead of calling a paid API, you paste a prompt into whatever chat AI you
// already pay for (Claude Code, the Claude app, ChatGPT, Gemini), and paste
// its answer back. The local model still does all the code writing, and your
// machine still runs all the checks.
//
// Cost: nothing beyond the subscription you already have.
// Trade: two copy-pastes per task.

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const manualPlanHeader = `You are directing a junior developer who will write the code.

The junior is a small local model. It writes good code when told EXACTLY what
to do, but it cannot explore a codebase and cannot make design decisions.

Do NOT write the implementation. Write instructions.

FIRST, CHECK WHETHER IT IS ALREADY DONE.
If the code you are shown already does what the request asks, reply with:
  {"already_done": true, "summary": "<what is already in place>", "steps": []}
and nothing else. Do not invent work.

Rules:
- One instruction per file. Never more than 4 files.
- Say exactly which function to change and what the result must do.
- Include any signature, type or import the junior could not guess.
- Never say "refactor as needed" or "handle errors appropriately". Be concrete.
- If the request is too vague, put your question in "question" and stop.

Reply with JSON only, no explanation, no markdown fences:
{
  "already_done": false,
  "question": "",
  "summary": "one line: what will change",
  "steps": [
    {
      "file": "relative/path.go",
      "action": "modify",
      "instruction": "Precise. What to change, where, and what it must do.",
      "must_have": ["literal string that MUST appear in the result"]
    }
  ]
}

--------------------------------------------------------------------
`

const manualReviewHeader = `You are checking a junior developer's work.

Below are the instructions that were issued and the diff the junior produced.
Automated tests already passed, so ignore syntax and style.

Did they do what was asked, correctly, without changing anything they were not
asked to change?

Reply with JSON only, no fences:
{
  "ok": true,
  "problems": [{"file":"...","problem":"...","fix":"exact correcting instruction"}],
  "lesson": "one permanent rule under 20 words, or empty string"
}

--------------------------------------------------------------------
`

// cmdPlan writes a ready-to-paste prompt containing the request, the project
// structure and the most relevant files.
func cmdPlan(args []string) {
	fs := flag.NewFlagSet("plan", flag.ExitOnError)
	project := fs.String("project", ".", "project folder")
	files := fs.String("file", "", "comma-separated files to use instead of searching")
	fs.Parse(args)

	if fs.NArg() == 0 {
		fmt.Println(`what do you want done?  e.g.  superman plan "add retry to the webhook handler"`)
		os.Exit(2)
	}
	root, _ := filepath.Abs(*project)
	request := strings.Join(fs.Args(), " ")

	rm, err := BuildRepoMap(root)
	if err != nil {
		fmt.Println("!", err)
		os.Exit(1)
	}
	// If you already know which files matter, say so. Keyword search is a
	// guess; you naming the file is not.
	var candidates []string
	if *files != "" {
		for _, f := range strings.Split(*files, ",") {
			f = strings.TrimSpace(strings.ReplaceAll(f, "\\", "/"))
			if f != "" {
				candidates = append(candidates, f)
			}
		}
	}

	tmp := NewTask("plan", root, request)
	var graph *Graph
	usedGraphify := false

	if *files == "" {
		// Graphify first: it resolves intent, not filenames.
		if HasGraphify(root) {
			if fs := GraphifyFiles(root, request, 6); len(fs) > 0 {
				candidates = fs
				usedGraphify = true
			}
		}
		if len(candidates) == 0 {
			candidates = rm.Grep(extractTerms(request), 4)
			graph = ensureGraph(tmp, rm)
			if graph != nil {
				candidates = expandByGraph(graph, extractTerms(request), candidates)
			}
		}
	}

	var b strings.Builder
	b.WriteString(manualPlanHeader)
	fmt.Fprintf(&b, "REQUEST:\n%s\n\n", request)

	if rules, err := ReadFileRel(root, ".ai/RULES.md"); err == nil {
		fmt.Fprintf(&b, "PROJECT RULES:\n%s\n\n", rules)
	}

	// Only the directories that matter, not every file in the repo.
	fmt.Fprintf(&b, "PROJECT STRUCTURE:\n%s\n", rm.Summary(candidates))
	if usedGraphify {
		if ctx := GraphifyContext(root, request); ctx != "" {
			b.WriteString("\nHOW THESE CONNECT (from the code graph):\n")
			b.WriteString(ctx)
			b.WriteString("If your change alters something a caller above relies on,\n" +
				"include that caller as a step in the plan.\n")
		}
	}
	if graph != nil && !usedGraphify {
		if ctx := graph.ContextFor(candidates); ctx != "" {
			b.WriteString("\nIMPACT - other files depend on these definitions:")
			b.WriteString(ctx)
			b.WriteString("If your change alters a signature, return type, or behaviour these\n" +
				"callers rely on, include them as steps in the plan.\n")
		}
	}

	// OUTLINES, not full files. The guide needs to know what exists and on
	// which line - not every line of every function. This is the whole
	// difference between a 25k token prompt and a 2k one.
	fmt.Fprintf(&b, "\nRELEVANT FILES (declarations only, with line numbers):\n")
	full := 0
	for i, c := range candidates {
		if i >= 4 {
			break
		}
		content, err := ReadFileRel(root, c)
		if err != nil {
			continue
		}
		out := Outline(c, content)

		// Send one small file in full so the guide can see real conventions.
		// Everything else is outline only.
		if full == 0 && len(content) < 4000 {
			fmt.Fprintf(&b, "\n=== %s (full) ===\n%s\n", c, content)
			full++
			continue
		}
		if out == "" {
			continue
		}
		// Hard cap: 30 declarations is plenty to locate something.
		if lines := strings.Split(out, "\n"); len(lines) > 30 {
			out = strings.Join(lines[:30], "\n") + "\n  ...[more declarations]\n"
		}
		fmt.Fprintf(&b, "\n=== %s ===\n%s", c, out)
	}

	if len(candidates) == 0 {
		b.WriteString("\nNo file matched the request strongly enough to guess.\n" +
			"Pick the right file from the structure above.\n")
	}
	b.WriteString("\nIf you need the full contents of a file before you can give\n" +
		"precise instructions, reply with JSON: {\"need_files\":[\"path\"]}\n" +
		"and nothing else. The user will supply them.\n")

	aiDir := filepath.Join(root, ".ai")
	os.MkdirAll(aiDir, 0o755)
	promptPath := filepath.Join(aiDir, "prompt.txt")
	if err := os.WriteFile(promptPath, []byte(b.String()), 0o644); err != nil {
		fmt.Println("!", err)
		os.Exit(1)
	}
	// Remember the request so `superman run` can label the task without asking again.
	os.WriteFile(filepath.Join(aiDir, "request.txt"), []byte(request), 0o644)

	copyToClipboard(b.String())

	fmt.Println()
	if len(candidates) > 0 {
		fmt.Println("Files sent to the guide:")
		for _, c := range candidates {
			fmt.Println("   ", c)
		}
		fmt.Println("If those are wrong, re-run with:  superman plan --file path/to/file.py \"...\"")
	} else {
		fmt.Println("No file matched strongly. Sent the project structure only.")
		fmt.Println("Faster:  superman plan --file path/to/file.py \"...\"")
	}
	fmt.Println()
	fmt.Println("Prompt written to .ai\\prompt.txt (and copied to your clipboard).")
	fmt.Println()
	fmt.Println("  1. Paste it into Claude Code (or any chat AI you already pay for)")
	fmt.Println("  2. Save its JSON reply to:  .ai\\plan.json")
	fmt.Println("  3. Run:  superman run")
	fmt.Println()
	fmt.Printf("Prompt size: roughly %d tokens.\n", len(b.String())/4)
}

// cmdRun reads the pasted plan and lets the local model execute it.
func cmdRun(args []string) {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	project := fs.String("project", ".", "project folder")
	yes := fs.Bool("y", false, "apply without asking")
	fs.Parse(args)

	root, _ := filepath.Abs(*project)
	cfg, err := LoadConfig()
	if err != nil {
		// Manual mode does not need any API key, so a config with no
		// providers is perfectly fine here.
		d := DefaultConfig()
		cfg = &d
	}

	planPath := filepath.Join(root, ".ai", "plan.json")
	raw, err := os.ReadFile(planPath)
	if err != nil {
		fmt.Println("No plan found at .ai\\plan.json")
		fmt.Println("Run `superman plan \"...\"` first, paste the prompt into your AI,")
		fmt.Println("then save its reply to that file.")
		os.Exit(1)
	}

	var plan Plan
	if err := json.Unmarshal([]byte(extractJSON(string(raw))), &plan); err != nil {
		fmt.Println("plan.json is not valid JSON.")
		fmt.Println("Paste ONLY the JSON your AI produced - no explanation around it.")
		fmt.Println("Parser said:", err)
		os.Exit(1)
	}
	if plan.Question != "" {
		fmt.Println("Your AI needs more detail:")
		fmt.Println(" ", plan.Question)
		fmt.Println("\nAnswer it, then run `superman plan` again with a fuller description.")
		return
	}
	if plan.AlreadyDone || len(plan.Steps) == 0 {
		if plan.Summary != "" {
			fmt.Println("Already done:", plan.Summary)
		} else {
			fmt.Println("Nothing to do - the code already does what you asked.")
		}
		return
	}
	if done, which := stepsAlreadySatisfied(root, plan.Steps); done {
		fmt.Printf("Already done - %s already contains everything the plan requires.\n", which)
		return
	}

	request, _ := os.ReadFile(filepath.Join(root, ".ai", "request.txt"))
	cfg.projectRoot = root
	t := NewTask("manual", root, string(request))
	t.Summary = plan.Summary
	t.Quiet = true // the progress counter below owns the terminal line

	warnIfTight(cfg)
	fmt.Printf("\n%s\n%d file(s) to change\n\n", plan.Summary, len(plan.Steps))

	overall := time.Now()

	for i, step := range plan.Steps {
		label := fmt.Sprintf("[%d/%d] %s", i+1, len(plan.Steps), step.File)
		workers := cfg.ActiveWorkers()
		if len(workers) == 1 {
			fmt.Printf("%s - %s working...\n", label, workers[0].Label())
		} else {
			fmt.Printf("%s - %d workers competing...\n", label, len(workers))
		}

		before := ""
		if step.Action != "create" {
			before, _ = ReadFileRel(root, step.File)
			if before == "" {
				fmt.Printf("   ! %s not found - skipping\n", step.File)
				continue
			}
			fmt.Printf("   %d lines in file\n", strings.Count(before, "\n")+1)
		}

		logMark := len(t.Log)
		var after string

		// Several workers compete when a roster is configured. This path was
		// missing here, so a configured roster was silently ignored and every
		// edit fell through to the single local model.
		if len(workers) > 1 {
			started := time.Now()
			wasQuiet := t.Quiet
			t.Quiet = false

			// Live progress. Shows characters generated per worker, so a
			// stalled worker is obvious immediately rather than after a
			// four minute timeout.
			cdone := make(chan struct{})
			var inflight []*Candidate
			var imu sync.Mutex

			go func() {
				tick := time.NewTicker(3 * time.Second)
				defer tick.Stop()
				for {
					select {
					case <-cdone:
						return
					case <-tick.C:
						imu.Lock()
						cs := inflight
						imu.Unlock()
						if cs == nil {
							continue
						}
						fmt.Println(LiveStatus(cs, time.Since(started)))
					}
				}
			}()

			cands := RunCompetitionLive(cfg, t, step, before, func(cs []*Candidate) {
				imu.Lock()
				inflight = cs
				imu.Unlock()
			})
			close(cdone)
			var spent float64
			for _, c := range cands {
				spent += c.CostUSD
			}
			if spent > 0 {
				LoadSpend().Add(spent)
			}
			win, werr := PickWinner(cfg, t, step, before, cands)
			t.Quiet = wasQuiet
			if werr == nil {
				fmt.Printf("   won by %s in %s\n", win.Worker, fmtDur(time.Since(started)))
				if strings.TrimSpace(win.Content) == strings.TrimSpace(before) {
					fmt.Println("   no change needed - already as requested")
					continue
				}
				t.Changes = append(t.Changes, Change{
					File: step.File, Action: step.Action,
					Before: before, After: win.Content, Diff: win.Diff,
				})
				continue
			}
			fmt.Printf("   all workers failed: %v\n", werr)

			// Do not silently fall through to the local model. If the roster
			// is all APIs, a CPU fallback on a large file is many minutes of
			// work nobody asked for.
			allAPI := true
			for _, w := range workers {
				if w.Provider == "" {
					allAPI = false
				}
			}
			if allAPI {
				fmt.Println()
				fmt.Println("   Not falling back to a local model - your workers are all APIs.")
				fmt.Println("   Options:")
				fmt.Println("     - fix the failing provider (quota, key, model name)")
				fmt.Println("     - add a local worker:  superman workers add local:qwen2.5-coder:7b")
				fmt.Printf("     - let your guide write it: superman edit --file %s \"%s\"\n",
					step.File, trunc(step.Instruction, 50))
				os.Exit(1)
			}
		}

		took, err := withProgress("   working", func() error {
			var e error
			after, e = workOnFile(cfg, t, step, before)
			return e
		})
		if err != nil {
			fmt.Printf("   local model could not do it (%s)\n", trunc(err.Error(), 70))
			// Only escalate if a main AI is actually configured. In pure
			// manual mode there is nothing to escalate to, so say so plainly.
			if anyProviderReady(cfg) {
				fmt.Println("   escalating this file to your main AI...")
				after, err = guideWritesEdit(cfg, t, step, before)
				if err != nil {
					fmt.Printf("   ! main AI could not either: %v\n", err)
					os.Exit(1)
				}
			} else {
				fmt.Println()
				fmt.Println("   No main AI key configured, so nothing to fall back to.")
				fmt.Println("   Either add one:")
				fmt.Println("       superman providers key groq <KEY>      (free, console.groq.com)")
				fmt.Println("   or have your chat AI write this edit:")
				fmt.Printf("       superman edit --file %s \"%s\"\n",
					step.File, trunc(step.Instruction, 50))
				fmt.Println("       superman edit --apply")
				os.Exit(1)
			}
		}
		for _, l := range t.Log[logMark:] {
			if len(l) > 9 {
				fmt.Printf("   %s\n", strings.TrimSpace(l[9:]))
			}
		}
		fmt.Printf("   done in %s\n", fmtDur(took))
		if strings.TrimSpace(after) == strings.TrimSpace(before) {
			fmt.Printf("   no change needed - already as requested\n")
			continue
		}
		t.Changes = append(t.Changes, Change{
			File:   step.File,
			Action: step.Action,
			Before: before,
			After:  after,
			Diff:   makeDiff(step.File, before, after),
		})
	}

	if len(t.Changes) == 0 {
		fmt.Println("\nNothing to do - the code already does what you asked.")
		return
	}
	fmt.Printf("\nall files done in %s\n", fmtDur(time.Since(overall)))
	fmt.Println(strings.Repeat("=", 60))
	for _, c := range t.Changes {
		fmt.Printf("\n%s (%s)\n%s\n", c.File, c.Action, c.Diff)
	}
	fmt.Println(strings.Repeat("=", 60))

	if !*yes {
		fmt.Print("\nApply these changes? (y/N) ")
		var ans string
		fmt.Scanln(&ans)
		if !strings.EqualFold(ans, "y") {
			fmt.Println("Nothing was written.")
			return
		}
	}

	// Baseline the project BEFORE we touch it, so we can tell "this change
	// broke it" apart from "it was already broken".
	var baseline []VerifyResult
	if pre := DetectVerify(root); len(pre) > 0 {
		fmt.Print("checking project state before applying... ")
		bStart := time.Now()
		baseline = RunVerify(root, pre)
		if AllOK(baseline) {
			fmt.Printf("clean (%s)\n", fmtDur(time.Since(bStart)))
		} else {
			var broken []string
			for _, r := range baseline {
				if !r.OK {
					broken = append(broken, r.Label)
				}
			}
			fmt.Printf("%s ALREADY failing (%s) - will ignore these\n",
				strings.Join(broken, ", "), fmtDur(time.Since(bStart)))
		}
	}

	for i := range t.Changes {
		t.Changes[i].Approved = true
		_ = Backup(root, t.Changes[i].File)
		if err := WriteFileRel(root, t.Changes[i].File, t.Changes[i].After); err != nil {
			fmt.Println("!", err)
			os.Exit(1)
		}
	}
	fmt.Println("applied - backups in .ai\\backup")

	// Local checks and free retries. No API involved.
	//
	// CRITICAL: baseline first. Many projects already have failing tests, a
	// missing dev dependency, or a broken import unrelated to this change.
	// Without a baseline the local model spends many minutes "fixing" things
	// it never touched, and can make the file worse doing it.
	cmds := DetectVerify(root)
	if len(cmds) == 0 {
		fmt.Println("no build/test command detected - skipping checks")
	} else {
		for attempt := 1; attempt <= cfg.MaxLocalRetries; attempt++ {
			fmt.Printf("running checks (attempt %d)...\n", attempt)
			checkStart := time.Now()
			results := RunVerify(root, cmds)
			fmt.Printf("   checks took %s\n", fmtDur(time.Since(checkStart)))

			if AllOK(results) {
				fmt.Println("   all checks passed")
				break
			}

			newFails := onlyNewFailures(baseline, results)
			if len(newFails) == 0 {
				fmt.Println("   checks fail, but they failed BEFORE your change too.")
				fmt.Println("   Not touching them - that is pre-existing, not something")
				fmt.Println("   this change broke.")
				for _, r := range results {
					if !r.OK {
						fmt.Printf("     %s (was already failing)\n", r.Label)
					}
				}
				break
			}

			fmt.Printf("   %d check(s) newly broken by this change:\n", len(newFails))
			for _, r := range newFails {
				fmt.Printf("     %s\n", r.Label)
			}
			if attempt == cfg.MaxLocalRetries {
				fmt.Println("   still failing. Changes are applied; backups in .ai\\backup")
				fmt.Println(failureTextOf(newFails))
				break
			}
			fmt.Println("   local model fixing (free)")
			fixStart := time.Now()
			if err := localFix(cfg, t, failureTextOf(newFails)); err != nil {
				fmt.Println()
				fmt.Println("   !", err)
				fmt.Println()
				fmt.Println("   YOUR FILES ARE STILL MODIFIED AND CHECKS ARE FAILING.")
				fmt.Println("   Either fix it yourself, or roll back with:")
				fmt.Println("       superman undo")
				break
			}
			fmt.Printf("   fix took %s\n", fmtDur(time.Since(fixStart)))
		}
	}

	// Stash the diff so `superman review` can build the check prompt.
	var d strings.Builder
	d.WriteString("INSTRUCTIONS THAT WERE GIVEN:\n")
	for _, s := range plan.Steps {
		fmt.Fprintf(&d, "- %s: %s\n", s.File, s.Instruction)
	}
	d.WriteString("\nDIFF THE JUNIOR PRODUCED:\n")
	for _, c := range t.Changes {
		d.WriteString(c.Diff)
		d.WriteString("\n")
	}
	os.WriteFile(filepath.Join(root, ".ai", "lastdiff.txt"), []byte(d.String()), 0o644)

	fmt.Println("\nOptional: run `superman review` to have your AI double-check the work.")
}

// cmdReview produces a small paste-in prompt so your AI can confirm the local
// model actually followed the instructions. Diff only, so it stays tiny.
func cmdReview(args []string) {
	fs := flag.NewFlagSet("review", flag.ExitOnError)
	project := fs.String("project", ".", "project folder")
	fs.Parse(args)

	root, _ := filepath.Abs(*project)
	raw, err := os.ReadFile(filepath.Join(root, ".ai", "lastdiff.txt"))
	if err != nil {
		fmt.Println("Nothing to review. Run `superman run` first.")
		os.Exit(1)
	}
	out := manualReviewHeader + string(raw)
	os.WriteFile(filepath.Join(root, ".ai", "review-prompt.txt"), []byte(out), 0o644)
	copyToClipboard(out)

	fmt.Println("Review prompt written to .ai\\review-prompt.txt (and copied to clipboard).")
	fmt.Printf("Roughly %d tokens - paste it into your AI.\n", len(out)/4)
}

// clipboard support, best effort. Silently does nothing if unavailable.
var clipOnce sync.Once

func copyToClipboard(s string) {
	clipOnce.Do(func() {})
	_ = writeClipboard(s)
}

// cmdMore handles the case where the guide could not plan from outlines alone
// and asked for specific files.
//
// This is what makes multi-file changes work WITHOUT you naming files: the
// guide sees the complete project structure, decides which files it needs,
// and asks. One extra paste, only when it is actually necessary.
func cmdMore(args []string) {
	fs := flag.NewFlagSet("more", flag.ExitOnError)
	project := fs.String("project", ".", "project folder")
	fs.Parse(args)
	root, _ := filepath.Abs(*project)

	raw, err := os.ReadFile(filepath.Join(root, ".ai", "plan.json"))
	if err != nil {
		fmt.Println("No plan.json found. Run `superman plan` first.")
		os.Exit(1)
	}
	var plan Plan
	if err := json.Unmarshal([]byte(extractJSON(string(raw))), &plan); err != nil {
		fmt.Println("plan.json is not valid JSON:", err)
		os.Exit(1)
	}
	if len(plan.NeedFiles) == 0 {
		fmt.Println("The guide did not ask for more files.")
		if len(plan.Steps) > 0 {
			fmt.Println("It gave you a plan - run:  superman run")
		}
		return
	}

	prev, _ := os.ReadFile(filepath.Join(root, ".ai", "prompt.txt"))

	var b strings.Builder
	b.Write(prev)
	b.WriteString("\n\n====================================================\n")
	b.WriteString("YOU ASKED FOR THESE FILES. HERE THEY ARE IN FULL.\n")
	b.WriteString("Now reply with the plan JSON (steps), not need_files.\n")
	b.WriteString("====================================================\n")

	missing := 0
	for _, f := range plan.NeedFiles {
		f = strings.TrimSpace(strings.ReplaceAll(f, "\\", "/"))
		c, err := ReadFileRel(root, f)
		if err != nil {
			fmt.Fprintf(&b, "\n=== %s === NOT FOUND\n", f)
			missing++
			continue
		}
		if len(c) > 20000 {
			c = c[:20000] + "\n...[truncated]"
		}
		fmt.Fprintf(&b, "\n=== %s ===\n%s\n", f, c)
	}

	os.WriteFile(filepath.Join(root, ".ai", "prompt.txt"), []byte(b.String()), 0o644)
	copyToClipboard(b.String())

	fmt.Println()
	fmt.Println("The guide asked for:")
	for _, f := range plan.NeedFiles {
		fmt.Println("   ", f)
	}
	if missing > 0 {
		fmt.Printf("   (%d not found - the guide guessed a path wrong)\n", missing)
	}
	fmt.Println()
	fmt.Println("Updated prompt copied to your clipboard.")
	fmt.Println("Paste it back into your AI, save the new JSON to .ai\\plan.json,")
	fmt.Println("then run:  superman run")
	fmt.Printf("\nPrompt size: roughly %d tokens.\n", len(b.String())/4)
}

// withProgress prints a live elapsed-time counter while a slow local-model
// call runs, so it is obvious the machine is working rather than hung. CPU
// inference takes minutes; silence for minutes looks identical to a freeze.
func withProgress(label string, fn func() error) (time.Duration, error) {
	start := time.Now()
	done := make(chan struct{})

	go func() {
		tick := time.NewTicker(2 * time.Second)
		defer tick.Stop()
		for {
			select {
			case <-done:
				return
			case <-tick.C:
				fmt.Printf("\r%s  %s elapsed   ", label, fmtDur(time.Since(start)))
			}
		}
	}()

	err := fn()
	close(done)
	fmt.Printf("\r%s\r", strings.Repeat(" ", len(label)+28))
	return time.Since(start), err
}

func fmtDur(d time.Duration) string {
	s := int(d.Seconds())
	if s < 60 {
		return fmt.Sprintf("%ds", s)
	}
	return fmt.Sprintf("%dm%02ds", s/60, s%60)
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// cmdUndo restores the files superman last wrote.
//
// This exists because of exactly the situation you hit: changes were applied,
// the fix loop then failed, and you were left with modified files and no
// obvious way back. Backups were always being written - there was just no
// command to use them.
func cmdUndo(args []string) {
	fs := flag.NewFlagSet("undo", flag.ExitOnError)
	project := fs.String("project", ".", "project folder")
	all := fs.Bool("all", false, "go back to the state before superman first touched the file")
	fs.Parse(args)
	root, _ := filepath.Abs(*project)

	// If the project is in git, say so. A backup directory is a poor
	// substitute for version control, and pretending otherwise is worse than
	// useless when several runs have stacked up.
	if _, err := os.Stat(filepath.Join(root, ".git")); err == nil {
		fmt.Println("This project is in git. For a guaranteed clean revert:")
		fmt.Println("    git checkout <file>        (one file)")
		fmt.Println("    git checkout .             (everything)")
		fmt.Println()
	}

	dir := filepath.Join(root, ".ai", "backup")
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) == 0 {
		fmt.Println("No backups found in .ai\\backup")
		return
	}

	// Filenames are <path with __ for />.<HHMMSS>.bak
	type snap struct{ name, stamp string }
	byFile := map[string][]snap{}
	for _, e := range entries {
		n := e.Name()
		if !strings.HasSuffix(n, ".bak") {
			continue
		}
		trimmed := strings.TrimSuffix(n, ".bak")
		dot := strings.LastIndex(trimmed, ".")
		if dot < 0 {
			continue
		}
		orig := strings.ReplaceAll(trimmed[:dot], "__", "/")
		byFile[orig] = append(byFile[orig], snap{n, trimmed[dot+1:]})
	}
	if len(byFile) == 0 {
		fmt.Println("No usable backups found.")
		return
	}

	chosen := map[string]snap{}
	for orig, snaps := range byFile {
		sort.Slice(snaps, func(i, j int) bool { return snaps[i].stamp < snaps[j].stamp })
		if *all {
			chosen[orig] = snaps[0] // oldest = before superman ever touched it
		} else {
			chosen[orig] = snaps[len(snaps)-1] // newest = undo the last run only
		}
	}

	if *all {
		fmt.Println("Restoring the ORIGINAL version of each file (before superman ran at all):")
	} else {
		fmt.Println("Undoing the LAST change to each file:")
	}
	for orig, s := range chosen {
		n := len(byFile[orig])
		fmt.Printf("   %-45s from %s", orig, s.stamp)
		if n > 1 && !*all {
			fmt.Printf("   (%d saves exist - use --all for the original)", n)
		}
		fmt.Println()
	}

	fmt.Print("\nRestore these? (y/N) ")
	var ans string
	fmt.Scanln(&ans)
	if !strings.EqualFold(strings.TrimSpace(ans), "y") {
		fmt.Println("Nothing restored.")
		return
	}

	for orig, s := range chosen {
		raw, err := os.ReadFile(filepath.Join(dir, s.name))
		if err != nil {
			fmt.Printf("   ! could not read backup for %s: %v\n", orig, err)
			continue
		}
		if err := WriteFileRel(root, orig, string(raw)); err != nil {
			fmt.Printf("   ! could not restore %s: %v\n", orig, err)
			continue
		}
		fmt.Printf("   restored %s\n", orig)
	}

	if !*all {
		fmt.Println("\nStill not right? Older saves exist:  superman undo --all")
	}
}

const editPromptHeader = `You are editing files in a real project.

Reply with SEARCH/REPLACE blocks ONLY - no explanation, no markdown fences.

Format, exactly:

FILE: relative/path/to/file.py
<<<<<<< SEARCH
(existing lines, copied EXACTLY from the file below, including indentation)
=======
(the replacement lines)
>>>>>>> REPLACE

Rules:
- SEARCH text must match the file character for character. Copy it.
- Include 2-5 surrounding lines so the match is unique.
- Use several blocks, and several FILE: headers, as needed.
- Change nothing you were not asked to change.
- To add an import, SEARCH an existing import line and REPLACE with both.

--------------------------------------------------------------------
`

// cmdEdit produces a prompt asking your AI for the edits themselves, then
// applies them here.
//
// This is the path that needs no local model at all. The AI you already pay
// for writes the changes; superman does the parts a chat window cannot: back
// the files up, apply the edits exactly, run your tests, and let you undo.
func cmdEdit(args []string) {
	fs := flag.NewFlagSet("edit", flag.ExitOnError)
	project := fs.String("project", ".", "project folder")
	files := fs.String("file", "", "comma-separated files to edit")
	apply := fs.Bool("apply", false, "apply .ai/edits.txt instead of writing a prompt")
	yes := fs.Bool("y", false, "apply without asking")
	fs.Parse(args)

	root, _ := filepath.Abs(*project)

	if *apply {
		applyEditsFile(root, *yes)
		return
	}

	if fs.NArg() == 0 {
		fmt.Println(`what should change?`)
		fmt.Println(`  superman edit --file app/core/security.py "wrap jwt.decode in try/except"`)
		os.Exit(2)
	}
	request := strings.Join(fs.Args(), " ")

	rm, err := BuildRepoMap(root)
	if err != nil {
		fmt.Println("!", err)
		os.Exit(1)
	}

	var targets []string
	if *files != "" {
		for _, f := range strings.Split(*files, ",") {
			if f = strings.TrimSpace(strings.ReplaceAll(f, "\\", "/")); f != "" {
				targets = append(targets, f)
			}
		}
	} else {
		targets = rm.Grep(extractTerms(request), 3)
	}
	if len(targets) == 0 {
		fmt.Println("No file matched. Name it:  superman edit --file path/to/file.py \"...\"")
		os.Exit(1)
	}

	var b strings.Builder
	b.WriteString(editPromptHeader)
	fmt.Fprintf(&b, "TASK:\n%s\n\n", request)
	if rules, err := ReadFileRel(root, ".ai/RULES.md"); err == nil {
		fmt.Fprintf(&b, "PROJECT RULES:\n%s\n\n", rules)
	}
	for _, tf := range targets {
		c, err := ReadFileRel(root, tf)
		if err != nil {
			fmt.Printf("   ! %s not found - skipping\n", tf)
			continue
		}
		fmt.Fprintf(&b, "=== FILE: %s ===\n%s\n\n", tf, c)
	}

	os.MkdirAll(filepath.Join(root, ".ai"), 0o755)
	os.WriteFile(filepath.Join(root, ".ai", "edit-prompt.txt"), []byte(b.String()), 0o644)
	copyToClipboard(b.String())

	fmt.Println("\nFiles included:")
	for _, tf := range targets {
		fmt.Println("   ", tf)
	}
	fmt.Printf("\nPrompt copied to clipboard (~%d tokens).\n\n", len(b.String())/4)
	fmt.Println("  1. Paste into Claude Code")
	fmt.Println("  2. Save its reply to:  .ai\\edits.txt")
	fmt.Println("  3. Run:  superman edit --apply")
}

func applyEditsFile(root string, yes bool) {
	raw, err := os.ReadFile(filepath.Join(root, ".ai", "edits.txt"))
	if err != nil {
		fmt.Println("No .ai\\edits.txt found. Run `superman edit \"...\"` first.")
		os.Exit(1)
	}

	perFile := splitByFileHeader(string(raw))
	if len(perFile) == 0 {
		fmt.Println("No FILE: headers found in edits.txt.")
		fmt.Println("Each block must start with a line like:  FILE: app/core/security.py")
		os.Exit(1)
	}

	// Baseline before touching anything, so pre-existing failures are not
	// mistaken for damage this change caused.
	var baseline []VerifyResult
	cmds := DetectVerify(root)
	if len(cmds) > 0 {
		fmt.Print("checking project state before applying... ")
		baseline = RunVerify(root, cmds)
		if AllOK(baseline) {
			fmt.Println("clean")
		} else {
			fmt.Println("already has failures - will ignore those")
		}
	}

	type pending struct{ file, before, after, diff string }
	var changes []pending

	for file, blocks := range perFile {
		before, err := ReadFileRel(root, file)
		if err != nil {
			fmt.Printf("   ! %s not found - skipping\n", file)
			continue
		}
		after, n, err := applyEditBlocks(before, blocks)
		if err != nil {
			fmt.Printf("   ! %s: %v\n", file, err)
			continue
		}
		changes = append(changes, pending{file, before, after, makeDiff(file, before, after)})
		fmt.Printf("   %s: %d edit(s) ready\n", file, n)
	}
	if len(changes) == 0 {
		fmt.Println("\nNothing could be applied.")
		os.Exit(1)
	}

	fmt.Println("\n" + strings.Repeat("=", 60))
	for _, c := range changes {
		fmt.Printf("\n%s\n%s\n", c.file, c.diff)
	}
	fmt.Println(strings.Repeat("=", 60))

	if !yes {
		fmt.Print("\nApply these changes? (y/N) ")
		var ans string
		fmt.Scanln(&ans)
		if !strings.EqualFold(ans, "y") {
			fmt.Println("Nothing was written.")
			return
		}
	}

	for _, c := range changes {
		_ = Backup(root, c.file)
		if err := WriteFileRel(root, c.file, c.after); err != nil {
			fmt.Println("!", err)
			os.Exit(1)
		}
	}
	fmt.Println("applied - backups in .ai\\backup  (undo with: superman undo)")

	if len(cmds) > 0 {
		fmt.Print("running your checks... ")
		start := time.Now()
		results := RunVerify(root, cmds)
		fmt.Printf("%s\n", fmtDur(time.Since(start)))
		newFails := onlyNewFailures(baseline, results)
		switch {
		case AllOK(results):
			fmt.Println("all checks passed")
		case len(newFails) == 0:
			fmt.Println("checks fail, but they failed before this change too - not your edit")
		default:
			fmt.Println()
			fmt.Println("THIS CHANGE BROKE:")
			for _, r := range newFails {
				fmt.Printf("  %s\n%s\n", r.Label, r.Output)
			}
			fmt.Println("Paste that back into Claude Code, or roll back:  superman undo")
		}
	}
}

// splitByFileHeader groups edit blocks under their "FILE: path" headers.
func splitByFileHeader(s string) map[string]string {
	out := map[string]string{}
	cur := ""
	var buf []string
	flush := func() {
		if cur != "" && len(buf) > 0 {
			out[cur] += strings.Join(buf, "\n") + "\n"
		}
		buf = nil
	}
	for _, ln := range strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n") {
		t := strings.TrimSpace(ln)
		if strings.HasPrefix(t, "FILE:") || strings.HasPrefix(t, "=== FILE:") {
			flush()
			p := strings.TrimPrefix(strings.TrimPrefix(t, "==="), "FILE:")
			p = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(p), "==="))
			cur = strings.TrimSpace(strings.ReplaceAll(p, "\\", "/"))
			continue
		}
		buf = append(buf, ln)
	}
	flush()
	return out
}

// cmdTell is you acting as the guide.
//
// No guide API is called at all. You name the file and say what to change; the
// workers do the writing. This is the cheapest possible mode - your own
// judgement is free, and it is usually better than a model's anyway when you
// already know what needs doing.
func cmdTell(args []string) {
	fs := flag.NewFlagSet("tell", flag.ExitOnError)
	project := fs.String("project", ".", "project folder")
	file := fs.String("file", "", "file to change (required)")
	must := fs.String("must", "", "comma-separated strings the result must contain")
	yes := fs.Bool("y", false, "apply without asking")
	fs.Parse(args)

	if *file == "" || fs.NArg() == 0 {
		fmt.Println(`You are the guide. Say which file and what to change:`)
		fmt.Println()
		fmt.Println(`  superman tell --file app/core/security.py \`)
		fmt.Println(`      "wrap the jwt.decode call in try/except and raise HTTPException(401)"`)
		fmt.Println()
		fmt.Println("Optional, and worth using - it is how superman checks the work:")
		fmt.Println(`  --must "HTTPException,except JWTError"`)
		fmt.Println()
		fmt.Println("No guide API is called. Costs nothing beyond the workers.")
		os.Exit(2)
	}

	root, _ := filepath.Abs(*project)
	cfg, err := LoadConfig()
	if err != nil {
		fmt.Println("!", err)
		os.Exit(1)
	}

	target := strings.TrimSpace(strings.ReplaceAll(*file, "\\", "/"))
	before, err := ReadFileRel(root, target)
	if err != nil {
		fmt.Printf("cannot read %s: %v\n", target, err)
		os.Exit(1)
	}

	var mustHave []string
	for _, m := range strings.Split(*must, ",") {
		if m = strings.TrimSpace(m); m != "" {
			mustHave = append(mustHave, m)
		}
	}

	step := Step{
		File:        target,
		Action:      "modify",
		Instruction: strings.Join(fs.Args(), " "),
		MustHave:    mustHave,
	}

	// Already done? Say so before spending anything.
	if done, _ := stepsAlreadySatisfied(root, []Step{step}); done {
		fmt.Printf("%s already contains everything you asked for.\n", target)
		return
	}

	cfg.projectRoot = root
	t := NewTask("tell", root, step.Instruction)
	t.Quiet = false
	fmt.Printf("%s (%d lines)\n", target, strings.Count(before, "\n")+1)

	workers := cfg.ActiveWorkers()
	var after string

	if len(workers) > 1 {
		fmt.Printf("%d workers competing\n", len(workers))
		cands := RunCompetition(cfg, t, step, before)
		var spent float64
		for _, c := range cands {
			spent += c.CostUSD
		}
		if spent > 0 {
			LoadSpend().Add(spent)
		}
		win, werr := PickWinner(cfg, t, step, before, cands)
		if werr != nil {
			fmt.Println("!", werr)
			os.Exit(1)
		}
		after = win.Content
	} else {
		fmt.Println("worker:", WorkerDescription(cfg))
		took, err := withProgress("   working", func() error {
			var e error
			after, e = workOnFile(cfg, t, step, before)
			return e
		})
		if err != nil {
			fmt.Printf("   ! failed after %s: %v\n", fmtDur(took), err)
			os.Exit(1)
		}
		fmt.Printf("   done in %s\n", fmtDur(took))
	}

	if strings.TrimSpace(after) == strings.TrimSpace(before) {
		fmt.Println("No change was made - the code may already do this.")
		return
	}

	diff := makeDiff(target, before, after)
	fmt.Println("\n" + strings.Repeat("=", 60))
	fmt.Println(diff)
	fmt.Println(strings.Repeat("=", 60))

	if !*yes {
		fmt.Print("\nApply? (y/N) ")
		var ans string
		fmt.Scanln(&ans)
		if !strings.EqualFold(strings.TrimSpace(ans), "y") {
			fmt.Println("Nothing was written.")
			return
		}
	}

	// Baseline first, so pre-existing failures are not blamed on this change.
	var baseline []VerifyResult
	cmds := DetectVerify(root)
	if len(cmds) > 0 {
		baseline = RunVerify(root, cmds)
	}

	_ = Backup(root, target)
	if err := WriteFileRel(root, target, after); err != nil {
		fmt.Println("!", err)
		os.Exit(1)
	}
	fmt.Println("applied - backup in .ai\\backup  (undo with: superman undo)")

	if len(cmds) > 0 {
		results := RunVerify(root, cmds)
		newFails := onlyNewFailures(baseline, results)
		switch {
		case AllOK(results):
			fmt.Println("all checks passed")
		case len(newFails) == 0:
			fmt.Println("checks fail, but they failed before this change too")
		default:
			fmt.Println("\nTHIS CHANGE BROKE:")
			for _, r := range newFails {
				fmt.Printf("  %s\n%s\n", r.Label, r.Output)
			}
			fmt.Println("Roll back with:  superman undo")
		}
	}
}
