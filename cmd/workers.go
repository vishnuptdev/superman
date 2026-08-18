package main

// Worker roster and spend control.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// WorkerRef names one worker. Either a local model, or a provider from the
// main list used as a worker.
type WorkerRef struct {
	// Exactly one of these is set.
	Local    string `json:"local,omitempty"`    // model name on the local server
	Provider string `json:"provider,omitempty"` // provider name from Providers

	// Price per million tokens, for budget tracking. Zero means free.
	InPerM  float64 `json:"in_per_million,omitempty"`
	OutPerM float64 `json:"out_per_million,omitempty"`
}

func (w WorkerRef) Label() string {
	if w.Provider != "" {
		return w.Provider
	}
	if w.Local != "" {
		return "local:" + w.Local
	}
	return "local"
}

func (w WorkerRef) CostOf(in, out int) float64 {
	return (float64(in)*w.InPerM + float64(out)*w.OutPerM) / 1_000_000
}

// ActiveWorkers returns the workers to compete on each step.
//
// Falls back to the single configured worker when no roster is set, so the
// simple one-worker setup keeps working untouched.
func (c *Config) ActiveWorkers() []WorkerRef {
	if len(c.Workers) > 0 {
		return c.Workers
	}
	if c.WorkerProvider != "" {
		return []WorkerRef{{Provider: c.WorkerProvider}}
	}
	return []WorkerRef{{Local: c.WorkerModel}}
}

// askWorkerAs runs one worker on one step.
func askWorkerAs(cfg *Config, w WorkerRef, step Step, before string) (string, error) {
	system, user, budget := buildWorkerPrompt(cfg, step, before)
	return askWorkerRaw(cfg, w, system, user, budget)
}

// askWorkerStream sends a prompt and reports characters as they arrive.
//
// Streaming is what makes "is it working or is it stuck" answerable. A counter
// that keeps climbing means the model is generating; one that freezes means it
// is not, and you know within seconds instead of minutes.
func askWorkerStream(cfg *Config, w WorkerRef, system, user string, maxOut int,
	onChunk func(int)) (string, error) {

	if w.Provider == "" {
		// Local models go through the existing non-streaming path; Ollama
		// reports its own timings and is not where the uncertainty lies.
		return askWorkerRaw(cfg, w, system, user, maxOut)
	}

	var p *Provider
	for i := range cfg.Providers {
		if cfg.Providers[i].Name == w.Provider {
			p = &cfg.Providers[i]
			break
		}
	}
	if p == nil {
		return "", fmt.Errorf("worker %q is not in your provider list", w.Provider)
	}
	if strings.TrimSpace(p.APIKey) == "" {
		return "", fmt.Errorf("no API key for %q", p.Name)
	}

	url := strings.TrimRight(p.BaseURL, "/") + "/chat/completions"
	start := time.Now()
	out, in, outTok, err := streamChat(url, p.APIKey, p.Model, system, user,
		maxOut, timeout(cfg), onChunk)
	if err != nil {
		if out != "" {
			return out, nil // partial output is still usable
		}
		// Some providers refuse SSE. Retry the SAME provider without
		// streaming - never silently divert to a different worker.
		tmp := *cfg
		tmp.WorkerProvider = w.Provider
		return askWorkerProvider(&tmp, system, user, maxOut)
	}
	LastTiming = Timing{Generate: time.Since(start), InTokens: in, OutTokens: outTok}
	LastTruncated = false
	return out, nil
}

// askWorkerRaw sends an arbitrary prompt to a specific worker.
func askWorkerRaw(cfg *Config, w WorkerRef, system, user string, maxOut int) (string, error) {
	if w.Provider != "" {
		tmp := *cfg
		tmp.WorkerProvider = w.Provider
		return AskWorkerN(&tmp, "", system, user, maxOut)
	}
	tmp := *cfg
	tmp.WorkerProvider = ""
	model := w.Local
	if model == "" {
		model = cfg.WorkerModel
	}
	return AskWorkerN(&tmp, model, system, user, maxOut)
}

// ---------------------------------------------------------------- budget

// Spend is the persisted monthly ledger. Kept next to the config so it
// survives restarts - a budget that resets when the tool does is not a budget.
type Spend struct {
	Month string  `json:"month"` // YYYY-MM
	USD   float64 `json:"usd"`
	Tasks int     `json:"tasks"`
}

func spendPath() string {
	return filepath.Join(filepath.Dir(configPath()), "superman-spend.json")
}

func LoadSpend() *Spend {
	s := &Spend{Month: time.Now().Format("2006-01")}
	raw, err := os.ReadFile(spendPath())
	if err != nil {
		return s
	}
	_ = json.Unmarshal(raw, s)
	// New month, fresh budget.
	if s.Month != time.Now().Format("2006-01") {
		return &Spend{Month: time.Now().Format("2006-01")}
	}
	return s
}

func (s *Spend) Save() {
	b, _ := json.MarshalIndent(s, "", "  ")
	_ = os.WriteFile(spendPath(), append(b, '\n'), 0o644)
}

func (s *Spend) Add(usd float64) {
	s.USD += usd
	s.Save()
}

// CanSpend reports whether an expected cost fits inside the monthly cap.
//
// Checked BEFORE the call, not after. A budget that only notices once the
// money is gone is a report, not a limit.
func (c *Config) CanSpend(expected float64) bool {
	if c.MonthlyBudgetUSD <= 0 {
		return true // no cap set
	}
	return LoadSpend().USD+expected <= c.MonthlyBudgetUSD
}

// BudgetStatus is a one-line summary for display.
func (c *Config) BudgetStatus() string {
	s := LoadSpend()
	if c.MonthlyBudgetUSD <= 0 {
		return fmt.Sprintf("$%.4f spent this month (no cap set)", s.USD)
	}
	pct := s.USD / c.MonthlyBudgetUSD * 100
	return fmt.Sprintf("$%.4f of $%.2f used this month (%.0f%%), %d tasks",
		s.USD, c.MonthlyBudgetUSD, pct, s.Tasks)
}

// PriceOf returns the per-million-token prices for a known model, so the
// ledger is roughly right without you having to type them in.
func PriceOf(model string) (in, out float64) {
	m := strings.ToLower(model)
	switch {
	case strings.Contains(m, "opus"):
		return 5, 25
	case strings.Contains(m, "sonnet"):
		return 3, 15
	case strings.Contains(m, "haiku"):
		return 0.8, 4
	case strings.Contains(m, "gpt-5"):
		return 1.25, 10
	case strings.Contains(m, "gemini") && strings.Contains(m, "pro"):
		return 1.25, 10
	case strings.Contains(m, "gemini"):
		return 0.3, 2.5
	case strings.Contains(m, "deepseek"):
		return 0.28, 0.42
	case strings.Contains(m, "minimax"):
		return 0.3, 1.2
	case strings.Contains(m, "qwen"):
		return 0.3, 1.2
	}
	return 0, 0 // unknown, or free tier
}

// askWorkerWithRetry gives a worker a second chance when its first reply
// cannot be applied.
//
// Models routinely ignore an output format on the first attempt and comply
// once told concretely what was wrong. One retry costs a fraction of a cent
// and converts a hard failure into a usable edit often enough to be worth it.
func askWorkerWithRetry(cfg *Config, w WorkerRef, step Step, before string) (string, error) {
	return askWorkerWithRetryProgress(cfg, w, step, before, nil)
}

func askWorkerWithRetryProgress(cfg *Config, w WorkerRef, step Step, before string,
	onChunk func(int)) (string, error) {

	system, user, budget := buildWorkerPrompt(cfg, step, before)

	out, err := askWorkerStream(cfg, w, system, user, budget, onChunk)
	if err != nil {
		return "", err
	}
	if _, _, aerr := applyLineEdits(before, out); aerr == nil {
		return out, nil
	}
	if _, _, aerr := applyEditBlocks(before, stripFences(out)); aerr == nil {
		return out, nil
	}
	if _, ok := looksLikeWholeFile(stripFences(out), before); ok {
		return out, nil
	}

	retry := user + "\n\nYour previous reply could not be used: " +
		trunc(oneLine(err2s(applyErr(before, out))), 160) + "\n" +
		"Reply with ONLY @@ REPLACE start-end @@ blocks, using the line numbers\n" +
		"shown in the left margin. Start the very first line with @@.\n"

	out2, err2 := askWorkerStream(cfg, w, system, retry, budget, onChunk)
	if err2 != nil {
		return out, nil // keep the first reply so the error names the real issue
	}
	return out2, nil
}

func applyErr(before, out string) error {
	_, _, err := applyLineEdits(before, out)
	return err
}

func err2s(e error) string {
	if e == nil {
		return ""
	}
	return e.Error()
}
