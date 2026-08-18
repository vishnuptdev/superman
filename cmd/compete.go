package main

// Multiple workers competing on the same task.
//
// The design goal is best result at lowest cost, so the ordering matters:
//
//   1. Every worker writes an edit, in parallel. Cheap or free.
//   2. Objective scoring - does it compile, do tests pass, is it minimal.
//      Free, and it decides most tasks outright.
//   3. Cross-review, only if scores tie. Workers critique each other. Cheap.
//   4. The guide breaks a remaining tie. Expensive, so it is last and rare.
//
// Models are poor judges of their own work - they prefer their own output -
// so an objective check that can be run for nothing always outranks an
// opinion that costs money.

import (
	"fmt"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Candidate is one worker's attempt at a step.
type Candidate struct {
	Worker  string
	Content string
	Diff    string
	Err     error
	Elapsed time.Duration
	InTok   int
	OutTok  int
	CostUSD float64

	// scoring
	SyntaxOK    bool
	HasRequired bool
	DiffLines   int
	Score       int
	Why         []string

	// Raw is what the worker actually replied. Kept so a failure can show it
	// instead of leaving you guessing.
	Raw string

	live     int64
	lastSeen int64 // characters received so far, updated during generation
}

// Live returns how many characters this worker has produced so far.
func (c *Candidate) Live() int64 { return atomic.LoadInt64(&c.live) }

// LiveStatus renders one line describing what every worker is doing right now.
//
// Reports characters generated, not elapsed time: a count that climbs means
// the model is working, a count that sits still means it is not. That is the
// distinction a timer cannot make.
func LiveStatus(cands []*Candidate, since time.Duration) string {
	var parts []string
	for _, c := range cands {
		if c == nil {
			continue
		}
		switch {
		case c.Err != nil:
			parts = append(parts, c.Worker+" failed")
		case c.Content != "":
			parts = append(parts, fmt.Sprintf("%s done", c.Worker))
		default:
			n := c.Live()
			switch {
			case n == 0 && since > 45*time.Second:
				// Nothing at all after 45s is not slow, it is stuck.
				parts = append(parts, c.Worker+" NO RESPONSE")
			case n == 0:
				parts = append(parts, c.Worker+" waiting")
			case n == c.lastSeen && since > 45*time.Second:
				parts = append(parts, fmt.Sprintf("%s STALLED at %d chars", c.Worker, n))
			default:
				parts = append(parts, fmt.Sprintf("%s %d chars", c.Worker, n))
			}
			c.lastSeen = n
		}
	}
	return fmt.Sprintf("   %s  (%.0fs)", strings.Join(parts, " | "), since.Seconds())
}

// RunCompetition asks every configured worker for an edit and returns them
// scored, best first.
func RunCompetition(cfg *Config, t *Task, step Step, before string) []*Candidate {
	return RunCompetitionLive(cfg, t, step, before, nil)
}

// RunCompetitionLive runs the competition and hands the caller the candidate
// slice up front, so it can report live progress while they generate.
func RunCompetitionLive(cfg *Config, t *Task, step Step, before string,
	expose func([]*Candidate)) []*Candidate {

	workers := cfg.ActiveWorkers()
	cands := make([]*Candidate, len(workers))
	for i, w := range workers {
		cands[i] = &Candidate{Worker: w.Label()}
	}
	if expose != nil {
		expose(cands)
	}

	var wg sync.WaitGroup
	var mu sync.Mutex
	for i, w := range workers {
		i, w := i, w
		c := cands[i]

		wg.Add(1)
		go func() {
			defer wg.Done()
			start := time.Now()
			// Report as each finishes rather than only at the end, so one slow
			// or rate-limited worker does not make the whole run look hung.
			defer func() {
				mu.Lock()
				defer mu.Unlock()
				if !t.Quiet {
					if c.Err != nil {
						fmt.Printf("      %-18s failed after %.0fs\n", c.Worker, c.Elapsed.Seconds())
					} else {
						fmt.Printf("      %-18s replied in %.0fs\n", c.Worker, c.Elapsed.Seconds())
					}
				}
			}()
			// Live character count per worker. This is the signal that
			// distinguishes "generating" from "hung".
			out, err := askWorkerWithRetryProgress(cfg, w, step, before,
				func(n int) { atomic.StoreInt64(&c.live, int64(n)) })
			c.Elapsed = time.Since(start)
			if err != nil {
				c.Err = err
				return
			}
			c.Raw = out
			c.InTok, c.OutTok = LastTiming.InTokens, LastTiming.OutTokens
			c.CostUSD = w.CostOf(c.InTok, c.OutTok)
			applied, _, aerr := applyLineEdits(before, out)
			if aerr != nil {
				if r2, _, e2 := applyEditBlocks(before, stripFences(out)); e2 == nil {
					applied, aerr = r2, nil
				}
			}
			if aerr != nil {
				if whole, ok := looksLikeWholeFile(stripFences(out), before); ok {
					applied = whole
				} else {
					// Include the start of the reply. Without it "no blocks
					// found" is unactionable - you cannot tell refusal from
					// prose from a truncated answer.
					c.Err = fmt.Errorf("%v — it replied: %q",
						aerr, trunc(oneLine(out), 300))
					return
				}
			}
			c.Content = applied
			c.Diff = makeDiff(step.File, before, applied)
		}()
	}
	wg.Wait()

	// Objective scoring. No model is consulted here and nothing is charged.
	preBroken := CheckSyntax(step.File, before) != nil
	for _, c := range cands {
		if c.Err != nil {
			continue
		}
		scoreCandidate(c, step, before, preBroken)
	}

	sortCandidates(cands)
	return cands
}

func scoreCandidate(c *Candidate, step Step, before string, preBroken bool) {
	// Valid code is worth more than everything else combined - a broken file
	// is not a better answer no matter how elegant it looks.
	if err := CheckSyntax(step.File, c.Content); err == nil || preBroken {
		c.SyntaxOK = true
		c.Score += 100
		c.Why = append(c.Why, "valid syntax")
	} else {
		c.Why = append(c.Why, "INVALID: "+trunc(oneLine(err.Error()), 60))
	}

	// Did it actually do what was asked?
	c.HasRequired = true
	for _, m := range step.MustHave {
		if m != "" && !strings.Contains(c.Content, m) {
			c.HasRequired = false
			c.Why = append(c.Why, "missing "+trunc(m, 30))
			break
		}
	}
	if c.HasRequired && len(step.MustHave) > 0 {
		c.Score += 60
		c.Why = append(c.Why, "meets requirements")
	}

	// Prefer the smallest change that does the job. An edit that rewrites
	// half the file to add one line is worse, not better.
	c.DiffLines = countChangedLines(c.Diff)
	switch {
	case c.DiffLines == 0:
		c.Score -= 200 // changed nothing
		c.Why = append(c.Why, "no change made")
	case c.DiffLines <= 10:
		c.Score += 30
		c.Why = append(c.Why, "minimal change")
	case c.DiffLines <= 30:
		c.Score += 15
	case c.DiffLines > 80:
		c.Score -= 20
		c.Why = append(c.Why, fmt.Sprintf("large change (%d lines)", c.DiffLines))
	}

	// Quality signals. Cheap string checks, but they catch the specific ways
	// small models produce beginner code - and in a competition they are what
	// separates two edits that both compile.
	for _, bad := range []struct {
		pat, why string
	}{
		{"except:", "bare except"},
		{"except Exception:", "catch-all exception"},
		{"print(", "print instead of logging"},
		{"# TODO", "left a TODO"},
		{"pass  #", "stubbed it out"},
	} {
		if strings.Contains(c.Content, bad.pat) && !strings.Contains(before, bad.pat) {
			c.Score -= 25
			c.Why = append(c.Why, "introduced "+bad.why)
		}
	}
	// Blocking calls inside async code stall the event loop for every
	// concurrent request on the process, not just this one. That is a real
	// defect and it outweighs anything stylistic.
	if strings.Contains(c.Content, "async def") {
		for _, b := range []struct{ pat, why string }{
			{"time.sleep(", "blocking sleep in async code"},
			{"requests.get(", "blocking http in async code"},
			{"requests.post(", "blocking http in async code"},
			{"urllib.request", "blocking http in async code"},
		} {
			if strings.Contains(c.Content, b.pat) && !strings.Contains(before, b.pat) {
				c.Score -= 50
				c.Why = append(c.Why, b.why)
			}
		}
	}

	// Reward the fixes that matter, so a worker that improves the logic beats
	// one that merely satisfies the letter of the instruction.
	for _, g := range []struct{ pat, why string }{
		{"asyncio.gather", "parallelised I/O"},
		{"selectinload", "fixed N+1"},
		{"joinedload", "fixed N+1"},
		{"func.count()", "counts in the database"},
		{"async with", "manages resources"},
		{"timeout=", "bounded the call"},
	} {
		if strings.Contains(c.Content, g.pat) && !strings.Contains(before, g.pat) {
			c.Score += 15
			c.Why = append(c.Why, g.why)
		}
	}

	// Deleting a lot of existing code is a red flag, not a feature.
	if len(c.Content) < len(before)*3/4 {
		c.Score -= 40
		c.Why = append(c.Why, "removed a lot of the file")
	}
}

func countChangedLines(diff string) int {
	n := 0
	for _, l := range strings.Split(diff, "\n") {
		if strings.HasPrefix(l, "+ ") || strings.HasPrefix(l, "- ") {
			n++
		}
	}
	return n
}

// sortCandidates orders viable candidates first (highest score, then fewest
// changed lines), with nil or errored candidates pushed to the end.
func sortCandidates(cands []*Candidate) {
	valid := func(c *Candidate) bool { return c != nil && c.Err == nil }
	sort.Slice(cands, func(i, j int) bool {
		a, b := cands[i], cands[j]
		if valid(a) != valid(b) {
			return valid(a) // valid candidates sort before invalid ones
		}
		if !valid(a) {
			return false // both invalid: order does not matter
		}
		if a.Score != b.Score {
			return a.Score > b.Score
		}
		return a.DiffLines < b.DiffLines
	})
}

// PickWinner returns the best candidate, escalating only as far as needed.
func PickWinner(cfg *Config, t *Task, step Step, before string, cands []*Candidate) (*Candidate, error) {
	var viable []*Candidate
	for _, c := range cands {
		if c.Err == nil && c.SyntaxOK && c.DiffLines > 0 {
			viable = append(viable, c)
		}
	}

	for _, c := range cands {
		if c.Err != nil {
			t.logf("    %-18s failed: %s", c.Worker, trunc(oneLine(c.Err.Error()), 60))
			continue
		}
		t.logf("    %-18s score %-4d %s  (%.0fs, $%.4f)",
			c.Worker, c.Score, strings.Join(c.Why, ", "), c.Elapsed.Seconds(), c.CostUSD)
	}

	switch len(viable) {
	case 0:
		// Say WHY, per worker. "no worker produced a usable edit" with no
		// detail is the least useful message this tool can emit.
		var reasons []string
		for _, c := range cands {
			switch {
			case c.Err != nil:
				reasons = append(reasons, fmt.Sprintf("%s: %s",
					c.Worker, trunc(oneLine(c.Err.Error()), 400)))
			case !c.SyntaxOK:
				reasons = append(reasons, fmt.Sprintf("%s: produced invalid code (%s)",
					c.Worker, strings.Join(c.Why, ", ")))
			case c.DiffLines == 0:
				reasons = append(reasons, c.Worker+": returned the file unchanged")
			default:
				reasons = append(reasons, c.Worker+": "+strings.Join(c.Why, ", "))
			}
		}
		return nil, fmt.Errorf("no worker produced a usable edit:\n      %s",
			strings.Join(reasons, "\n      "))
	case 1:
		t.logf("  winner: %s (only viable candidate)", viable[0].Worker)
		return viable[0], nil
	}

	// A clear objective winner needs no opinion from anyone.
	if viable[0].Score > viable[1].Score+15 {
		t.logf("  winner: %s (clear on objective scoring - no model consulted)",
			viable[0].Worker)
		return viable[0], nil
	}

	// Close. Let the workers critique each other - they are cheap or free.
	t.logf("  scores are close, asking the workers to review each other")
	if w := crossReview(cfg, t, step, viable); w != nil {
		return w, nil
	}

	// Still unresolved. Only now is it worth paying the guide.
	if !cfg.CanSpend(0.03) {
		t.logf("  budget reached - taking the top-scored candidate without asking the guide")
		return viable[0], nil
	}
	return guidePicks(cfg, t, step, viable)
}

const crossReviewSystem = `You are comparing two proposed edits to the same file.

Judge only on: correctness, whether it does exactly what was asked, and whether
it avoids changing anything it was not asked to change.

Ignore style. Ignore which one looks more thorough - a smaller correct edit
beats a larger one.

Reply with ONLY the letter A or B. Nothing else.`

// crossReview asks each worker which of the top two edits is better.
//
// A model asked to judge its own work will usually pick itself, so a vote only
// counts when a worker prefers the OTHER candidate. Agreement against
// self-interest is the only signal here worth acting on.
func crossReview(cfg *Config, t *Task, step Step, viable []*Candidate) *Candidate {
	a, b := viable[0], viable[1]

	prompt := fmt.Sprintf("TASK:\n%s\n\nEDIT A:\n%s\n\nEDIT B:\n%s\n\nWhich is better? Reply A or B.",
		step.Instruction, a.Diff, b.Diff)

	votesA, votesB := 0, 0
	for _, w := range cfg.ActiveWorkers() {
		out, err := askWorkerRaw(cfg, w, crossReviewSystem, prompt, 10)
		if err != nil {
			continue
		}
		v := strings.ToUpper(strings.TrimSpace(out))
		self := w.Label()
		switch {
		case strings.HasPrefix(v, "A"):
			// Discount a vote for oneself.
			if self == a.Worker {
				continue
			}
			votesA++
		case strings.HasPrefix(v, "B"):
			if self == b.Worker {
				continue
			}
			votesB++
		}
	}

	if votesA > votesB {
		t.logf("  winner: %s (peer review %d-%d)", a.Worker, votesA, votesB)
		return a
	}
	if votesB > votesA {
		t.logf("  winner: %s (peer review %d-%d)", b.Worker, votesB, votesA)
		return b
	}
	return nil
}

const guidePickSystem = `You are the senior engineer. Two developers produced
different edits for the same instruction. Pick the one you would merge.

Judge on correctness and on doing exactly what was asked - nothing more.

Reply with ONLY the letter A or B.`

func guidePicks(cfg *Config, t *Task, step Step, viable []*Candidate) (*Candidate, error) {
	a, b := viable[0], viable[1]
	prompt := fmt.Sprintf("INSTRUCTION:\n%s\n\nEDIT A:\n%s\n\nEDIT B:\n%s\n\nA or B?",
		step.Instruction, a.Diff, b.Diff)

	out, usage, err := AskGuide(cfg, guidePickSystem, prompt, 10)
	if err != nil {
		t.logf("  guide could not decide (%v) - taking the top-scored candidate",
			trunc(err.Error(), 60))
		return a, nil
	}
	t.recordUsage(usage)

	if strings.HasPrefix(strings.ToUpper(strings.TrimSpace(out)), "B") {
		t.logf("  winner: %s (guide chose it)", b.Worker)
		return b, nil
	}
	t.logf("  winner: %s (guide chose it)", a.Worker)
	return a, nil
}
