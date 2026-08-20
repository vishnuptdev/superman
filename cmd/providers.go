package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"
)

// ---------------------------------------------------------------- config

// Provider is one main-AI account. You can have several. When one runs out of
// credit or rate-limits, ai.exe automatically moves to the next in Order.
type Provider struct {
	Name    string `json:"name"`
	BaseURL string `json:"base_url"`
	APIKey  string `json:"api_key"`
	Model   string `json:"model"`
	Enabled bool   `json:"enabled"`

	// Weight decides the order providers are tried, highest first.
	//
	// It is a judgement about the model's quality for WRITING INSTRUCTIONS -
	// not about price or speed. Set it yourself if you disagree; the numbers
	// below are only defaults. A provider you have no key for is skipped
	// regardless, so leaving paid entries configured costs nothing.
	Weight int `json:"weight"`
}

type Config struct {
	// Main AI: the guide. Tries providers in this order.
	Providers []Provider `json:"providers"`

	// Local worker: does all the actual code writing. Free.
	//
	// WorkerAPI selects how to talk to it:
	//   "ollama" - Ollama's native API   (http://localhost:11434)
	//   "openai" - anything OpenAI-compatible: LM Studio (:1234), llama.cpp
	//              server (:8080), Jan (:1337), KoboldCpp (:5001), vLLM,
	//              LocalAI, or a beefier machine on your network
	//   ""       - auto-detect from the URL
	// WorkerProvider, when set, names an entry from Providers to use as the
	// WORKER instead of a local model. Empty means use the local server.
	//
	// This is the escape hatch from slow hardware: a free API worker writes an
	// edit in seconds where a laptop CPU takes minutes. The guide/worker split
	// still holds - the guide plans, the worker writes - you are just renting
	// the worker instead of running it.
	WorkerProvider string `json:"worker_provider"`

	// Workers is the roster that competes on each step. When it has more than
	// one entry they all attempt the edit in parallel and the best result is
	// chosen - objectively where possible, so most tasks cost nothing extra.
	Workers []WorkerRef `json:"workers,omitempty"`

	// MonthlyBudgetUSD is a hard cap. Checked before every paid call; 0 = off.
	MonthlyBudgetUSD float64 `json:"monthly_budget_usd"`

	// projectRoot is set at runtime so the worker prompt can load the
	// project's standing standards. Not persisted.
	projectRoot string `json:"-"`
	WorkerAPI   string `json:"worker_api"`
	WorkerKey   string `json:"worker_key"` // most local servers ignore this
	OllamaURL   string `json:"ollama_url"`
	WorkerModel string `json:"worker_model"`
	FastModel   string `json:"fast_model"`

	MaxLocalRetries int    `json:"max_local_retries"`
	NumThreads      int    `json:"num_threads"`       // 0 = let Ollama decide
	NumBatch        int    `json:"num_batch"`         // prompt tokens per forward pass
	TimeoutMinutes  int    `json:"timeout_minutes"`   // per attempt, 0 = 4
	MaxOutputTokens int    `json:"max_output_tokens"` // 0 = 1500
	LocalTries      int    `json:"local_tries"`       // attempts before offering escalation, 0 = 3
	AutoEscalate    bool   `json:"auto_escalate"`     // true = never ask, just escalate
	KeepAlive       string `json:"keep_alive"`        // e.g. "30m", or "-1" for forever

	// RepoMapTokenBudget caps the size of the ranked symbol map planWithGuide
	// sends instead of file outlines/bodies. 0 = 1000 (the default aider also
	// uses for its own repo map).
	RepoMapTokenBudget int `json:"repo_map_token_budget"`
}

func DefaultConfig() Config {
	return Config{
		// Ordered by free-tier generosity, not by quality.
		//
		// The list is tried top to bottom and falls through on 401/402/429/503,
		// so the job is to put the provider with the most headroom first. Gemini
		// Pro is last precisely because its free tier is ~50 requests a day -
		// leading with it means stalling on almost every call.
		//
		// Model names rot fast. Verify with:  superman providers models <name>
		// Tried highest weight first. Add a key and it slots into place.
		//
		// The guide only writes a short instruction, so a mid-tier model is
		// usually enough. Quality matters most for `superman analyse`, where
		// real judgement is needed.
		//
		// Model names rot fast. Verify with:  superman providers models <name>
		Providers: []Provider{
			// --- paid, best quality. Add keys whenever you like. ---------
			{Name: "anthropic", BaseURL: "https://api.anthropic.com/v1",
				APIKey: "", Model: "claude-opus-5", Enabled: false, Weight: 100},
			{Name: "openai", BaseURL: "https://api.openai.com/v1",
				APIKey: "", Model: "gpt-5.6", Enabled: false, Weight: 95},
			{Name: "anthropic-sonnet", BaseURL: "https://api.anthropic.com/v1",
				APIKey: "", Model: "claude-sonnet-5", Enabled: false, Weight: 90},
			{Name: "openrouter", BaseURL: "https://openrouter.ai/api/v1",
				APIKey: "", Model: "anthropic/claude-sonnet-5", Enabled: false, Weight: 85},

			// --- free tiers ------------------------------------------------
			// Best free reasoning, but only ~50 requests/day, so it sits below
			// the paid options and above the rest.
			{Name: "gemini", BaseURL: "https://generativelanguage.googleapis.com/v1beta/openai",
				APIKey: "", Model: "gemini-pro-latest", Enabled: false, Weight: 70},

			// 1M tokens/day, ~30K/min. Strong coding models. cloud.cerebras.ai
			{Name: "cerebras", BaseURL: "https://api.cerebras.ai/v1",
				APIKey: "", Model: "gpt-oss-120b", Enabled: false, Weight: 65},

			// Generous and quick. aistudio.google.com
			{Name: "gemini-flash", BaseURL: "https://generativelanguage.googleapis.com/v1beta/openai",
				APIKey: "", Model: "gemini-flash-latest", Enabled: false, Weight: 60},

			// 30 req/min but only 12K tokens/min - a 5K prompt stalls fast.
			// console.groq.com
			{Name: "groq", BaseURL: "https://api.groq.com/openai/v1",
				APIKey: "", Model: "llama-3.3-70b-versatile", Enabled: false, Weight: 50},

			// Cheap, strong coders - good WORKERS rather than guides.
			{Name: "deepseek", BaseURL: "https://api.deepseek.com/v1",
				APIKey: "", Model: "deepseek-chat", Enabled: false, Weight: 58},
			{Name: "minimax", BaseURL: "https://api.minimax.io/v1",
				APIKey: "", Model: "MiniMax-M2", Enabled: false, Weight: 57},

			// Alibaba Model Studio. Qwen3-Coder available, free tier, and the
			// same family as the local models - so edits come out consistent.
			{Name: "qwen", BaseURL: "https://dashscope-intl.aliyuncs.com/compatible-mode/v1",
				APIKey: "", Model: "qwen3-coder-plus", Enabled: false, Weight: 55},

			// 1B tokens/month but 2 req/min. github.com/marketplace/models
			{Name: "github", BaseURL: "https://models.inference.ai.azure.com",
				APIKey: "", Model: "gpt-4o", Enabled: false, Weight: 45},
			{Name: "mistral", BaseURL: "https://api.mistral.ai/v1",
				APIKey: "", Model: "mistral-large-latest", Enabled: false, Weight: 40},
		},
		OllamaURL:          "http://localhost:11434",
		WorkerModel:        "qwen2.5-coder:7b",
		FastModel:          "qwen2.5-coder:3b",
		MaxLocalRetries:    3,
		NumBatch:           2048,
		MaxOutputTokens:    1500,
		TimeoutMinutes:     4,
		LocalTries:         3,
		AutoEscalate:       false,
		MonthlyBudgetUSD:   5.0,
		RepoMapTokenBudget: 1000,
		// Unload as soon as a call finishes.
		//
		// A long keep_alive is faster on paper and awful in practice on a
		// laptop: it holds many GB of RAM for the whole window, so the machine
		// stays sluggish long after you have stopped using the tool. Paying
		// the reload cost per run is the right trade when the alternative is
		// not being able to switch tabs.
		KeepAlive: "5m",
	}
}

func configPath() string {
	exe, err := os.Executable()
	if err != nil {
		return "superman.json"
	}
	return filepath.Join(filepath.Dir(exe), "superman.json")
}

func LoadConfig() (*Config, error) {
	p := configPath()
	raw, err := os.ReadFile(p)
	if err != nil {
		// First run. Create the file and CARRY ON. Manual mode needs no API
		// key at all, so a config with no providers is a valid state - it
		// must not be treated as an error.
		c := DefaultConfig()
		if err := SaveConfig(&c); err != nil {
			return nil, err
		}
		fmt.Fprintf(os.Stderr, "created config at %s\n\n", p)
		return &c, nil
	}
	var c Config
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil, fmt.Errorf("config is not valid JSON (%s): %w", p, err)
	}
	if c.MaxLocalRetries == 0 {
		c.MaxLocalRetries = 3
	}
	if c.RepoMapTokenBudget == 0 {
		c.RepoMapTokenBudget = 1000
	}
	return &c, nil
}

func SaveConfig(c *Config) error {
	b, _ := json.MarshalIndent(c, "", "  ")
	return os.WriteFile(configPath(), append(b, '\n'), 0o600)
}

// ---------------------------------------------------------------- main AI

type chatMsg struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type chatReq struct {
	Model     string    `json:"model"`
	Messages  []chatMsg `json:"messages"`
	MaxTokens int       `json:"max_tokens,omitempty"`
	// Temperature is a pointer so it can be omitted entirely: some models
	// (e.g. Anthropic's claude-opus-5) reject the field outright rather than
	// ignoring it, returning a 400 on every call. nil means "let the
	// provider use its default" instead of forcing 0.1.
	Temperature *float64 `json:"temperature,omitempty"`
	Stream      bool     `json:"stream"`
}

// defaultTemperature is what every other provider gets: deterministic
// enough for instructions/edits, not so low the model gets repetitive.
var defaultTemperature = 0.1

// temperatureFor decides whether to send a temperature field at all.
// Anthropic's API rejects it outright for some models (e.g. claude-opus-5:
// "temperature is deprecated for this model") rather than ignoring it, so
// omitting the field is the only way to reach those models at all.
func temperatureFor(baseURL string) *float64 {
	if strings.Contains(baseURL, "anthropic.com") {
		return nil
	}
	return &defaultTemperature
}

// ProgressFn is called as tokens arrive. Nil means no streaming.
//
// A timer only proves that time is passing. Watching tokens actually arrive is
// the difference between "working" and "hung" - and if they stop, you know
// immediately rather than after a four minute timeout.
type ProgressFn func(worker string, chars int)

type chatResp struct {
	Choices []struct {
		Message chatMsg `json:"message"`
	} `json:"choices"`
	Usage struct {
		PromptTokens     int `json:"prompt_tokens"`
		CompletionTokens int `json:"completion_tokens"`
	} `json:"usage"`
	Error *struct {
		Message string `json:"message"`
		Type    string `json:"type"`
	} `json:"error,omitempty"`
}

type Usage struct {
	Provider string
	In, Out  int
}

// AskGuide calls the main AI, walking the provider list until one answers.
//
// This is the "switch when one expires" behaviour: 401 (bad/expired key),
// 402 (out of credit), 429 (rate limited) and 5xx all move to the next
// provider automatically instead of failing your task.
// AskGuide calls the main AI, walking the provider list until one answers.
//
// Two different failure modes, handled differently:
//
//	TRANSIENT (503, 500, 429) - the provider is overloaded or you are going
//	too fast. Waiting a second and asking again usually works. Moving to
//	another provider immediately just burns the list and then fails, which is
//	exactly what a 503 used to do here.
//
//	PERMANENT (401, 402, 404) - a bad key, no credit, or a wrong model name.
//	Retrying is pointless; move on immediately.
func AskGuide(c *Config, system, user string, maxTokens int) (string, Usage, error) {
	var lastErr error
	tried := 0

	for _, p := range byWeight(c.Providers) {
		if !p.Enabled || strings.TrimSpace(p.APIKey) == "" {
			continue
		}
		tried++

		for attempt := 0; attempt < 3; attempt++ {
			if attempt > 0 {
				wait := time.Duration(1<<uint(attempt)) * time.Second // 2s, 4s
				fmt.Fprintf(os.Stderr, "  %s busy, retrying in %s\n", p.Name, wait)
				time.Sleep(wait)
			}

			out, usage, err, retryable := askOnce(p, system, user, maxTokens)
			if err == nil {
				return out, usage, nil
			}
			lastErr = err
			if !retryable {
				fmt.Fprintf(os.Stderr, "  %s: %v - switching provider\n", p.Name, err)
				break
			}
		}
	}

	if tried == 0 {
		return "", Usage{}, fmt.Errorf(
			"no enabled provider with an API key.\nEdit %s, or run:  superman providers", configPath())
	}
	return "", Usage{}, fmt.Errorf(
		"all %d provider(s) failed after retries.\n"+
			"    Last error: %v\n"+
			"    A 503 means the provider is overloaded - wait a minute and try again.\n"+
			"    Add another provider so this cannot stop you:  superman providers",
		tried, lastErr)
}

// AskGuideJSON calls AskGuide and guarantees the result is either a
// parseable JSON object or an error - never prose the caller has to guess
// at. Some guide models ignore a "reply with JSON only" instruction and
// answer in prose instead (observed on Anthropic's claude-opus-5, but this
// is not provider-specific - any model can do it), which extractJSON alone
// cannot recover when there is no JSON object anywhere in the reply. One
// corrective retry, appending the exact text that failed and telling the
// model plainly what was wrong, mirrors how the worker retry loop in
// workOnFile already recovers from a small model ignoring its format - the
// same fix works regardless of which provider sent the bad reply.
//
// Returned Usage is the SUM across both the original call and the retry (if
// one happened), so callers that record usage still see the true cost of
// getting a usable answer.
func AskGuideJSON(c *Config, system, user string, maxTokens int) (string, Usage, error) {
	out, usage, err := AskGuide(c, system, user, maxTokens)
	if err != nil {
		return "", usage, err
	}
	if json.Valid([]byte(extractJSON(out))) {
		return extractJSON(out), usage, nil
	}

	retryUser := user + "\n\nYour previous reply was not valid JSON. It said:\n" +
		trunc(out, 400) + "\n\nReply again with ONLY the JSON object described above. " +
		"No prose, no code fences, no explanation before or after it."
	out2, usage2, err := AskGuide(c, system, retryUser, maxTokens)
	usage.In += usage2.In
	usage.Out += usage2.Out
	if usage2.Provider != "" {
		usage.Provider = usage2.Provider
	}
	if err != nil {
		return "", usage, err
	}
	extracted := extractJSON(out2)
	if !json.Valid([]byte(extracted)) {
		return "", usage, fmt.Errorf("guide returned unparseable JSON, even after a retry: %s", trunc(out2, 200))
	}
	return extracted, usage, nil
}

// askOnce makes a single call. The bool reports whether a retry is worthwhile.
func askOnce(p Provider, system, user string, maxTokens int) (string, Usage, error, bool) {
	body, _ := json.Marshal(chatReq{
		Model: p.Model,
		Messages: []chatMsg{
			{Role: "system", Content: system},
			{Role: "user", Content: user},
		},
		MaxTokens:   maxTokens,
		Temperature: temperatureFor(p.BaseURL),
	})

	req, err := http.NewRequest("POST",
		strings.TrimRight(p.BaseURL, "/")+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return "", Usage{}, err, false
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+p.APIKey)
	req.Header.Set("x-api-key", p.APIKey)
	req.Header.Set("anthropic-version", "2023-06-01")

	resp, err := (&http.Client{Timeout: 180 * time.Second}).Do(req)
	if err != nil {
		// Network blips are worth one more go.
		return "", Usage{}, fmt.Errorf("unreachable: %w", err), true
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()

	switch {
	case resp.StatusCode == 401, resp.StatusCode == 403:
		return "", Usage{}, fmt.Errorf("key rejected"), false
	case resp.StatusCode == 402:
		// Some providers return 402 for a model you are not entitled to, not
		// only for an empty wallet. Say both so you check the right thing.
		return "", Usage{}, fmt.Errorf(
			"402: out of credit, or no access to model %q "+
				"(check with: superman providers models %s)", p.Model, p.Name), false
	case resp.StatusCode == 404:
		return "", Usage{}, fmt.Errorf("model %q not found - run: superman providers models %s",
			p.Model, p.Name), false
	case resp.StatusCode == 429:
		return "", Usage{}, fmt.Errorf("rate limited or daily quota reached"), true
	case resp.StatusCode >= 500:
		return "", Usage{}, fmt.Errorf("server error %d (provider overloaded)", resp.StatusCode), true
	case resp.StatusCode != 200:
		return "", Usage{}, fmt.Errorf("HTTP %d: %s", resp.StatusCode, trunc(string(raw), 200)), false
	}

	var cr chatResp
	if err := json.Unmarshal(raw, &cr); err != nil {
		return "", Usage{}, fmt.Errorf("bad response: %w", err), true
	}
	if cr.Error != nil {
		return "", Usage{}, fmt.Errorf("%s", cr.Error.Message), false
	}
	if len(cr.Choices) == 0 {
		return "", Usage{}, fmt.Errorf("empty response"), true
	}
	return cr.Choices[0].Message.Content,
		Usage{p.Name, cr.Usage.PromptTokens, cr.Usage.CompletionTokens}, nil, false
}

// ---------------------------------------------------------------- local worker

type ollamaReq struct {
	Model    string    `json:"model"`
	Messages []chatMsg `json:"messages"`
	Stream   bool      `json:"stream"`
	// KeepAlive stops Ollama unloading the model after its 5 minute default.
	// Between `superman plan` and `superman run` you are pasting into a chat AI,
	// which easily takes longer than that - so without this, every run pays
	// 30-60s reloading 9GB from disk before it computes anything.
	KeepAlive string `json:"keep_alive"`
	// Think disables the reasoning block on hybrid models (qwen3, deepseek-r1).
	// Foreman gives the model an exact instruction - it has nothing to reason
	// about, and the reasoning block can be many times longer than the answer.
	Think   *bool `json:"think,omitempty"`
	Options struct {
		Temperature float64 `json:"temperature"`
		NumCtx      int     `json:"num_ctx"`
		NumThread   int     `json:"num_thread,omitempty"`
		// NumBatch is how many prompt tokens are processed per forward pass.
		// Default 512: an 8,000 token prompt becomes 16 passes. At 2048 it is
		// 4, which is typically 2-3x faster prefill - and prefill is where the
		// time goes on CPU.
		NumBatch int `json:"num_batch,omitempty"`
		// NumPredict caps how many tokens the model may generate.
		//
		// Without this a confused small model keeps writing until it fills its
		// whole context. At 5 tokens/sec on a CPU that is twenty minutes of
		// nothing. An edit block is ~150 tokens; 1500 is generous.
		NumPredict int      `json:"num_predict,omitempty"`
		Stop       []string `json:"stop,omitempty"`
	} `json:"options"`
}

type ollamaResp struct {
	Message chatMsg `json:"message"`
	Error   string  `json:"error,omitempty"`
	// DoneReason is "stop" when the model finished naturally, or "length"
	// when it was cut off by the token cap. Applying a "length" reply means
	// applying half an edit, so it must never be treated as success.
	DoneReason string `json:"done_reason,omitempty"`

	// Timing, in nanoseconds. This is how we tell load time from prefill time
	// from generation time instead of guessing.
	TotalDuration      int64 `json:"total_duration"`
	LoadDuration       int64 `json:"load_duration"`
	PromptEvalCount    int   `json:"prompt_eval_count"`
	PromptEvalDuration int64 `json:"prompt_eval_duration"`
	EvalCount          int   `json:"eval_count"`
	EvalDuration       int64 `json:"eval_duration"`
}

// Timing is a human-readable breakdown of one local call.
type Timing struct {
	Load      time.Duration
	Prefill   time.Duration
	Generate  time.Duration
	InTokens  int
	OutTokens int
}

func (t Timing) String() string {
	pps, tps := 0.0, 0.0
	if t.Prefill > 0 {
		pps = float64(t.InTokens) / t.Prefill.Seconds()
	}
	if t.Generate > 0 {
		tps = float64(t.OutTokens) / t.Generate.Seconds()
	}
	return fmt.Sprintf("load %.0fs | read %d tok in %.0fs (%.0f/s) | wrote %d tok in %.0fs (%.1f/s)",
		t.Load.Seconds(), t.InTokens, t.Prefill.Seconds(), pps,
		t.OutTokens, t.Generate.Seconds(), tps)
}

// LastTiming holds the breakdown of the most recent local call.
var LastTiming Timing

// LastTruncated reports whether the most recent local reply was cut off by the
// output cap rather than finishing.
var LastTruncated bool

// AskWorker calls the local model. Free, slower, and it only ever gets a
// single file plus a precise instruction - never the whole repository.
// AskWorker calls the local model with the default output budget.
func AskWorker(c *Config, model, system, user string) (string, error) {
	return AskWorkerN(c, model, system, user, 0)
}

// AskWorkerN calls the local model with an explicit output budget.
//
// The cap exists because a confused small model otherwise writes until it
// fills its context - twenty minutes of nothing on a CPU. But a real task can
// legitimately need more, so the budget is set per call by whoever knows the
// size of the job.
func AskWorkerN(c *Config, model, system, user string, maxOut int) (string, error) {
	if model == "" {
		model = c.WorkerModel
	}
	if maxOut <= 0 {
		maxOut = c.MaxOutputTokens
	}
	if maxOut <= 0 {
		maxOut = 1500
	}
	// An API worker replaces the local model entirely.
	if c.WorkerProvider != "" {
		return askWorkerProvider(c, system, user, maxOut)
	}
	if workerAPI(c) == "openai" {
		return askWorkerOpenAI(c, model, system, user, maxOut)
	}
	return askWorkerOllama(c, model, system, user, maxOut)
}

// workerAPI decides which protocol to speak. Explicit setting wins; otherwise
// guess from the port, since the common local servers are well known.
func workerAPI(c *Config) string {
	switch strings.ToLower(strings.TrimSpace(c.WorkerAPI)) {
	case "openai", "openai-compatible", "lmstudio", "llamacpp", "jan", "vllm":
		return "openai"
	case "ollama":
		return "ollama"
	}
	u := c.OllamaURL
	if strings.Contains(u, ":11434") {
		return "ollama"
	}
	// LM Studio 1234, llama.cpp 8080, Jan 1337, KoboldCpp 5001, vLLM 8000
	for _, p := range []string{":1234", ":8080", ":1337", ":5001", ":8000"} {
		if strings.Contains(u, p) {
			return "openai"
		}
	}
	if strings.Contains(u, "/v1") {
		return "openai"
	}
	return "ollama"
}

func workerURL(c *Config) string {
	if c.OllamaURL != "" {
		return strings.TrimRight(c.OllamaURL, "/")
	}
	return "http://localhost:11434"
}

func askWorkerOllama(c *Config, model, system, user string, maxOut int) (string, error) {
	r := ollamaReq{
		Model: model,
		Messages: []chatMsg{
			{Role: "system", Content: system},
			{Role: "user", Content: user},
		},
		KeepAlive: keepAlive(c),
	}
	if isThinkingModel(model) {
		no := false
		r.Think = &no
	}
	r.Options.Temperature = 0.1
	r.Options.NumCtx = ctxFor(system, user)
	r.Options.NumThread = threads(c)
	r.Options.NumBatch = batchOf(c)
	r.Options.NumPredict = maxOut

	body, _ := json.Marshal(r)
	client := &http.Client{Timeout: timeout(c)}

	resp, err := client.Post(workerURL(c)+"/api/chat", "application/json", bytes.NewReader(body))
	if err != nil {
		return "", workerErr(c, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)

	var or ollamaResp
	if err := json.Unmarshal(raw, &or); err != nil {
		return "", fmt.Errorf("unparseable reply from the local server: %s", trunc(string(raw), 300))
	}
	LastTruncated = or.DoneReason == "length"
	LastTiming = Timing{
		Load:      time.Duration(or.LoadDuration),
		Prefill:   time.Duration(or.PromptEvalDuration),
		Generate:  time.Duration(or.EvalDuration),
		InTokens:  or.PromptEvalCount,
		OutTokens: or.EvalCount,
	}
	if or.Error != "" {
		if strings.Contains(or.Error, "not found") {
			return "", fmt.Errorf("model %q not installed. Run:  ollama pull %s", model, model)
		}
		return "", fmt.Errorf("ollama: %s", or.Error)
	}
	return or.Message.Content, nil
}

// streamChat runs a streaming chat completion, reporting progress as it goes.
func streamChat(url, key, model, system, user string, maxOut int,
	timeout time.Duration, onChunk func(int)) (string, int, int, error) {

	body, _ := json.Marshal(chatReq{
		Model: model,
		Messages: []chatMsg{
			{Role: "system", Content: system},
			{Role: "user", Content: user},
		},
		MaxTokens:   maxOut,
		Temperature: temperatureFor(url),
		Stream:      true,
	})

	req, err := http.NewRequest("POST", url, bytes.NewReader(body))
	if err != nil {
		return "", 0, 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}

	resp, err := (&http.Client{Timeout: timeout}).Do(req)
	if err != nil {
		return "", 0, 0, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		raw, _ := io.ReadAll(resp.Body)
		return "", 0, 0, httpStatusErr(resp.StatusCode, string(raw), model)
	}

	var out strings.Builder
	inTok, outTok := 0, 0
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)

	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if payload == "[DONE]" {
			break
		}
		var chunk struct {
			Choices []struct {
				Delta struct {
					Content string `json:"content"`
				} `json:"delta"`
			} `json:"choices"`
			Usage *struct {
				PromptTokens     int `json:"prompt_tokens"`
				CompletionTokens int `json:"completion_tokens"`
			} `json:"usage"`
		}
		if json.Unmarshal([]byte(payload), &chunk) != nil {
			continue
		}
		if chunk.Usage != nil {
			inTok, outTok = chunk.Usage.PromptTokens, chunk.Usage.CompletionTokens
		}
		for _, ch := range chunk.Choices {
			if ch.Delta.Content == "" {
				continue
			}
			out.WriteString(ch.Delta.Content)
			if onChunk != nil {
				onChunk(out.Len())
			}
		}
	}
	if err := sc.Err(); err != nil {
		// Partial output is still worth returning - it may be applicable.
		return out.String(), inTok, outTok, err
	}
	if outTok == 0 {
		outTok = out.Len() / 4 // provider omitted usage; estimate
	}
	return out.String(), inTok, outTok, nil
}

func httpStatusErr(code int, body, model string) error {
	switch {
	case code == 401 || code == 403:
		return fmt.Errorf("key rejected")
	case code == 402:
		return fmt.Errorf("out of credit, or no access to model %q", model)
	case code == 404:
		return fmt.Errorf("model %q not found", model)
	case code == 429:
		return fmt.Errorf("rate limited or daily quota reached")
	case code >= 500:
		return fmt.Errorf("server error %d (provider overloaded)", code)
	}
	return fmt.Errorf("HTTP %d: %s", code, trunc(body, 200))
}

// askWorkerOpenAI drives any OpenAI-compatible local server.
func askWorkerOpenAI(c *Config, model, system, user string, maxOut int) (string, error) {
	body, _ := json.Marshal(chatReq{
		Model: model,
		Messages: []chatMsg{
			{Role: "system", Content: system},
			{Role: "user", Content: user},
		},
		MaxTokens:   maxOut,
		Temperature: temperatureFor(workerURL(c)),
	})

	base := workerURL(c)
	if !strings.HasSuffix(base, "/v1") {
		base += "/v1"
	}
	req, err := http.NewRequest("POST", base+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	key := c.WorkerKey
	if key == "" {
		key = "local" // most local servers ignore it but some require a value
	}
	req.Header.Set("Authorization", "Bearer "+key)

	start := time.Now()
	resp, err := (&http.Client{Timeout: timeout(c)}).Do(req)
	if err != nil {
		return "", workerErr(c, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)

	if resp.StatusCode == 404 {
		return "", fmt.Errorf("model %q not loaded on the local server at %s.\n"+
			"    Load it there first, or check the name matches exactly.", model, base)
	}
	if resp.StatusCode != 200 {
		return "", fmt.Errorf("local server returned HTTP %d: %s",
			resp.StatusCode, trunc(string(raw), 200))
	}

	var cr struct {
		Choices []struct {
			Message      chatMsg `json:"message"`
			FinishReason string  `json:"finish_reason"`
		} `json:"choices"`
		Usage struct {
			PromptTokens     int `json:"prompt_tokens"`
			CompletionTokens int `json:"completion_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(raw, &cr); err != nil {
		return "", fmt.Errorf("unparseable reply from the local server: %s", trunc(string(raw), 300))
	}
	if len(cr.Choices) == 0 {
		return "", fmt.Errorf("the local server returned no reply")
	}

	LastTruncated = cr.Choices[0].FinishReason == "length"
	// OpenAI-compatible servers do not break down load/prefill/generate, so
	// report the wall clock as generation rather than inventing a split.
	LastTiming = Timing{
		Generate:  time.Since(start),
		InTokens:  cr.Usage.PromptTokens,
		OutTokens: cr.Usage.CompletionTokens,
	}
	return cr.Choices[0].Message.Content, nil
}

func workerErr(c *Config, err error) error {
	msg := err.Error()
	switch {
	case strings.Contains(msg, "Client.Timeout"), strings.Contains(msg, "deadline exceeded"):
		return fmt.Errorf("the local model did not answer within %s.\n"+
			"    It is running - it is just too slow for this prompt.\n"+
			"    Try a smaller file, or raise \"timeout_minutes\" in %s",
			timeout(c), configPath())
	case strings.Contains(msg, "connection refused"):
		return fmt.Errorf("no local model server at %s.\n"+
			"    Ollama:     start it, or run  ollama serve\n"+
			"    LM Studio:  Developer tab -> Start Server\n"+
			"    llama.cpp:  ./llama-server -m model.gguf --port 8080\n"+
			"    Then set \"ollama_url\" in %s to match.", workerURL(c), configPath())
	}
	return fmt.Errorf("local model call failed: %w", err)
}

func ctxFor(system, user string) int {
	need := (len(system)+len(user))/3 + 1024
	switch {
	case need < 2048:
		return 2048
	case need < 4096:
		return 4096
	case need < 8192:
		return 8192
	}
	return 16384
}

func batchOf(c *Config) int {
	if c.NumBatch > 0 {
		return c.NumBatch
	}
	return 2048
}

func trunc(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

// keepAlive controls how long Ollama holds the model in RAM after a task.
//
// Defaults to "0" - unload immediately. A long keep_alive is faster for
// back-to-back tasks, but it pins several GB of RAM for as long as it lasts,
// including while you have walked away. On a 32GB laptop that is the
// difference between a usable machine and one that swaps to disk and freezes.
// Speed is not worth that. Set "10m" yourself if you have RAM to spare.
func keepAlive(c *Config) string {
	if c.KeepAlive != "" {
		return c.KeepAlive
	}
	return "5m"
}

// threads decides how much of the CPU the model may use.
//
// Detected, never guessed. Leaving spare capacity is deliberate: at 100% CPU
// Windows, your editor and your browser all stall while the model runs. A
// slightly slower model on a usable machine beats a marginally faster one on
// a frozen one.
func threads(c *Config) int {
	if c.NumThreads > 0 {
		return c.NumThreads
	}
	// Leave one physical core free.
	//
	// Inference saturates every thread it is given, and at that point the
	// desktop stops responding - you cannot switch tabs or type. Hyperthreads
	// do not help inference much either, so target physical cores minus one.
	// On an 8-logical / 4-physical laptop that is 3: noticeably slower per
	// token, and the machine stays usable. That trade is the only version
	// anyone actually wants to run.
	physical := runtime.NumCPU() / 2
	n := physical - 1
	if n < 1 {
		n = 1
	}
	return n
}

func timeout(c *Config) time.Duration {
	if c.TimeoutMinutes > 0 {
		return time.Duration(c.TimeoutMinutes) * time.Minute
	}
	// PER ATTEMPT, not per task. A single attempt that has run four minutes is
	// not going to succeed on minute five - it is stuck, and the retry with
	// corrective feedback is more likely to work than waiting.
	return 4 * time.Minute
}

// isThinkingModel reports whether a model emits a reasoning block by default.
func isThinkingModel(name string) bool {
	n := strings.ToLower(name)
	for _, p := range []string{"qwen3", "deepseek-r1", "qwq", "magistral", "granite4"} {
		if strings.Contains(n, p) {
			return true
		}
	}
	return false
}

// ListModels asks a provider what it actually offers.
//
// Model names change constantly and a wrong one fails with a 404 that looks
// like a broken key. Better to ask the API than to trust a hardcoded guess -
// including mine.
func ListModels(p Provider) ([]string, error) {
	base := strings.TrimRight(p.BaseURL, "/")
	req, err := http.NewRequest("GET", base+"/models", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+p.APIKey)
	req.Header.Set("x-api-key", p.APIKey)
	req.Header.Set("anthropic-version", "2023-06-01")

	resp, err := (&http.Client{Timeout: 20 * time.Second}).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, trunc(string(raw), 200))
	}

	var out struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
		Models []struct {
			Name string `json:"name"`
		} `json:"models"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}

	var ids []string
	for _, d := range out.Data {
		ids = append(ids, strings.TrimPrefix(d.ID, "models/"))
	}
	for _, m := range out.Models {
		ids = append(ids, strings.TrimPrefix(m.Name, "models/"))
	}
	sort.Strings(ids)
	return ids, nil
}

// byWeight returns providers ordered best-first. Equal weights keep their
// configured order, so hand-editing the file still does what you expect.
func byWeight(ps []Provider) []Provider {
	out := append([]Provider(nil), ps...)
	sort.SliceStable(out, func(i, j int) bool { return out[i].Weight > out[j].Weight })
	return out
}

// anyProviderReady reports whether at least one main AI is usable.
func anyProviderReady(c *Config) bool {
	for _, p := range c.Providers {
		if p.Enabled && strings.TrimSpace(p.APIKey) != "" {
			return true
		}
	}
	return false
}

// askWorkerProvider uses one of the configured API providers as the worker.
//
// Deliberately pinned to a single provider rather than walking the whole list:
// the worker's output is applied to your files, so silently swapping to a
// different model mid-task would change the quality of edits without you
// knowing. If it fails, that is worth surfacing.
func askWorkerProvider(c *Config, system, user string, maxOut int) (string, error) {
	var p *Provider
	for i := range c.Providers {
		if c.Providers[i].Name == c.WorkerProvider {
			p = &c.Providers[i]
			break
		}
	}
	if p == nil {
		return "", fmt.Errorf("worker_provider %q is not in your provider list.\n"+
			"    See it with:  superman providers", c.WorkerProvider)
	}
	if strings.TrimSpace(p.APIKey) == "" {
		return "", fmt.Errorf("no API key for worker %q.\n"+
			"    Set one:  superman providers key %s <KEY>", p.Name, p.Name)
	}

	start := time.Now()
	out, usage, err, _ := askOnce(*p, system, user, maxOut)
	if err != nil {
		return "", fmt.Errorf("worker %s: %w", p.Name, err)
	}

	LastTruncated = false
	LastTiming = Timing{
		Generate:  time.Since(start),
		InTokens:  usage.In,
		OutTokens: usage.Out,
	}
	return out, nil
}

// WorkerDescription is what to print for the current worker setup.
func WorkerDescription(c *Config) string {
	// A roster overrides the single-worker settings, so report it first -
	// otherwise the display contradicts what actually runs.
	if len(c.Workers) > 1 {
		var names []string
		for _, w := range c.Workers {
			names = append(names, w.Label())
		}
		return fmt.Sprintf("%d competing: %s", len(c.Workers), strings.Join(names, ", "))
	}
	if len(c.Workers) == 1 {
		w := c.Workers[0]
		if w.Provider != "" {
			for _, p := range c.Providers {
				if p.Name == w.Provider {
					return fmt.Sprintf("API: %s (%s)", p.Name, p.Model)
				}
			}
		}
		return "local: " + w.Local + " at " + workerURL(c)
	}
	if c.WorkerProvider != "" {
		for _, p := range c.Providers {
			if p.Name == c.WorkerProvider {
				return fmt.Sprintf("API: %s (%s)", p.Name, p.Model)
			}
		}
		return "API: " + c.WorkerProvider + " (NOT CONFIGURED)"
	}
	return fmt.Sprintf("local: %s at %s", c.WorkerModel, workerURL(c))
}
