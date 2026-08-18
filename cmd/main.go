package main

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed ui.html
var uiHTML string

var (
	tasks   = map[string]*Task{}
	plans   = map[string][]Step{}
	tasksMu sync.Mutex
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	switch os.Args[1] {
	case "app", "serve":
		cmdServe(os.Args[2:])
	case "do":
		cmdDo(os.Args[2:])
	case "providers":
		cmdProviders(os.Args[2:])
	case "plan":
		cmdPlan(os.Args[2:])
	case "graphify":
		cmdGraphify(os.Args[2:])
	case "graph":
		cmdGraph(os.Args[2:])
	case "init":
		cmdInit(os.Args[2:])
	case "tell":
		cmdTell(os.Args[2:])
	case "more":
		cmdMore(os.Args[2:])
	case "run":
		cmdRun(os.Args[2:])
	case "review":
		cmdReview(os.Args[2:])
	case "undo":
		cmdUndo(os.Args[2:])
	case "edit":
		cmdEdit(os.Args[2:])
	case "analyse", "analyze":
		cmdAnalyse(os.Args[2:])
	case "workers":
		cmdWorkers(os.Args[2:])
	case "budget":
		cmdBudget(os.Args[2:])
	case "worker":
		cmdWorker(os.Args[2:])
	case "bench":
		cmdBench(os.Args[2:])
	case "bench-compare":
		cmdBenchCompare(os.Args[2:])
	case "stop":
		cmdStop(os.Args[2:])
	case "check":
		cmdCheck(os.Args[2:])
	case "about", "credits":
		cmdAbout(os.Args[2:])
	case "version":
		fmt.Println("superman", version)
	default:
		usage()
		os.Exit(2)
	}
}

func usage() {
	fmt.Fprint(os.Stderr, `superman - your local model does the work, your main AI only guides it

  Your main AI writes a short instruction. Your local model writes the code.
  A few hundred tokens per task instead of a few thousand.

CLAUDE CODE AS THE GUIDE  (in VS Code - no guide API cost)
  superman init                   Install the planning skill in this project
                                  Then just ask Claude Code, and:
  superman run                    Workers carry out its plan

YOU ARE THE GUIDE  (no guide API at all - cheapest mode)
  superman tell --file a.py "<what to change>"
                                  You say what to do, the workers write it.
                                  Add --must "X,Y" to check the result.

MANUAL MODE  (no API key - paste into Claude Code or any chat AI)
  superman plan "<task>"          Prompt for your AI. Save its JSON reply
                                  to .ai\plan.json
  superman plan --file a.py "..."  ...when you already know the file
  superman more                   If your AI asked to see more files
  superman run                    LOCAL MODEL writes the code, your tests
                                  run, you approve before anything is saved
  superman review                 Optional: have your AI check the work

AUTOMATED MODE  (add an API key - no pasting, runs the whole loop)
  superman do "<task>"            Whole loop in one command
  superman app                    Same, in a window

MAIN AI ACCOUNTS  (several can be set; highest priority is tried first, and
                   it moves down the list on a dead key, quota or outage)
  superman providers              List all, with free signup links
  superman providers add <name> <url> <model> [key] [priority]
                                          Add any OpenAI-compatible provider
  superman providers remove <name>
  superman providers key <name> <KEY>      Set a key and enable it
  superman providers models <name>         What models that key can reach
  superman providers use <name> <model>    Switch model
  superman providers weight <name> <n>     Priority, higher goes first
  superman providers enable <name>
  superman providers disable <name>

  Free keys, no card: groq, cerebras, gemini, mistral, github
  Paid slots ready for later: anthropic, openai, openrouter

WHEN THE LOCAL MODEL IS NOT ENOUGH
  superman edit --file a.py "..."  Your AI writes the edits instead
  superman edit --apply            superman applies them safely

ALWAYS AVAILABLE
  superman undo                   Undo the last change
  superman undo --all             Back to before superman ever touched it
  superman analyse <file>         A spec, deck or requirements doc vs your
                                  project: gaps, effort, what will not work
  superman graphify install        One-time: install the Graphify indexer
  superman graphify build          Index this project (finds files from a
                                  description alone - no path needed)
  superman graph build            Built-in index (fallback, no install)
  superman graph impact <f|sym>   What breaks if I change this?
  superman about                  What this is, and who built it
  superman check                  Is everything connected
  superman bench                  Where your local model spends its time
  superman bench-compare          Routed vs direct: tokens, cost, latency,
                                  pass/fail on the same sample tasks
  superman stop                   Free the RAM the model is holding
  superman worker                 Show / switch what writes the code
  superman worker api <provider>   Use an API as the worker (much faster)
  superman worker local            Use your own machine
  superman worker <server>         ollama, lmstudio, llamacpp, jan, kobold, vllm
  superman workers                Have SEVERAL workers compete on each edit
  superman budget                 Monthly spending cap

COMMON FLAGS
  --project <path>   work on a different folder
  --file a.py,b.py   name the files instead of letting it search
  -y                 skip the approval prompt
  --verbose          show the underlying commands

Examples
  superman providers key groq gsk_...
  superman do "wrap jwt.decode in try/except and raise HTTPException(401)"
  superman undo
  superman analyse "C:\docs\Q3-roadmap.pptx"
`)
}

// ---------------------------------------------------------------- serve

func cmdServe(args []string) {
	fs := flag.NewFlagSet("app", flag.ExitOnError)
	port := fs.String("port", "7717", "port")
	noOpen := fs.Bool("no-open", false, "do not open a browser window")
	fs.Parse(args)

	cfg, err := LoadConfig()
	if err != nil {
		fmt.Println("!", err)
		os.Exit(1)
	}

	mux := http.NewServeMux()

	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, uiHTML)
	})

	// Which main-AI accounts are usable right now.
	mux.HandleFunc("/api/providers", func(w http.ResponseWriter, r *http.Request) {
		type pv struct {
			Name  string `json:"name"`
			Model string `json:"model"`
			Ready bool   `json:"ready"`
		}
		var out []pv
		for _, p := range cfg.Providers {
			out = append(out, pv{p.Name, p.Model, p.Enabled && strings.TrimSpace(p.APIKey) != ""})
		}
		writeJSON(w, out)
	})

	// Is the local model up, and which project are we pointed at.
	mux.HandleFunc("/api/status", func(w http.ResponseWriter, r *http.Request) {
		ok := true
		if _, err := AskWorker(cfg, cfg.WorkerModel, "reply with: ok", "reply with: ok"); err != nil {
			ok = false
		}
		writeJSON(w, map[string]any{
			"worker_model": cfg.WorkerModel,
			"worker_ready": ok,
		})
	})

	mux.HandleFunc("/api/start", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Project  string `json:"project"`
			Request  string `json:"request"`
			Provider string `json:"provider"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		if fi, err := os.Stat(req.Project); err != nil || !fi.IsDir() {
			http.Error(w, "that folder does not exist: "+req.Project, 400)
			return
		}

		// Pin to the chosen provider by moving it to the front; the others
		// stay as automatic fallbacks if it runs out of credit.
		runCfg := *cfg
		if req.Provider != "" {
			var ordered []Provider
			for _, p := range cfg.Providers {
				if p.Name == req.Provider {
					ordered = append([]Provider{p}, ordered...)
				}
			}
			for _, p := range cfg.Providers {
				if p.Name != req.Provider {
					ordered = append(ordered, p)
				}
			}
			runCfg.Providers = ordered
		}

		id := fmt.Sprintf("t%d", time.Now().UnixNano()%1000000)
		t := NewTask(id, req.Project, req.Request)

		tasksMu.Lock()
		tasks[id] = t
		tasksMu.Unlock()

		go func() {
			Run(&runCfg, t)
			if t.State == StateReview {
				tasksMu.Lock()
				var steps []Step
				for _, c := range t.Changes {
					steps = append(steps, Step{File: c.File, Instruction: t.Summary})
				}
				plans[id] = steps
				tasksMu.Unlock()
			}
		}()
		writeJSON(w, map[string]string{"id": id})
	})

	mux.HandleFunc("/api/task", func(w http.ResponseWriter, r *http.Request) {
		id := r.URL.Query().Get("id")
		tasksMu.Lock()
		t := tasks[id]
		tasksMu.Unlock()
		if t == nil {
			http.Error(w, "unknown task", 404)
			return
		}
		writeJSON(w, t.Snapshot())
	})

	// You approve specific files. Nothing is written before this.
	mux.HandleFunc("/api/approve", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID    string   `json:"id"`
			Files []string `json:"files"`
		}
		json.NewDecoder(r.Body).Decode(&req)

		tasksMu.Lock()
		t := tasks[req.ID]
		steps := plans[req.ID]
		tasksMu.Unlock()
		if t == nil {
			http.Error(w, "unknown task", 404)
			return
		}
		for i := range t.Changes {
			for _, f := range req.Files {
				if t.Changes[i].File == f {
					t.Changes[i].Approved = true
				}
			}
		}
		go ApplyAndCheck(cfg, t, steps)
		writeJSON(w, map[string]string{"ok": "1"})
	})

	mux.HandleFunc("/api/reject", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID string `json:"id"`
		}
		json.NewDecoder(r.Body).Decode(&req)
		tasksMu.Lock()
		if t := tasks[req.ID]; t != nil {
			t.State = StateFailed
			t.Error = "rejected by you - nothing was written"
		}
		tasksMu.Unlock()
		writeJSON(w, map[string]string{"ok": "1"})
	})

	url := "http://localhost:" + *port
	fmt.Println("superman is running at", url)
	fmt.Println("worker:", cfg.WorkerModel, "| press Ctrl+C to stop")
	if !*noOpen {
		openBrowser(url)
	}
	if err := http.ListenAndServe(":"+*port, mux); err != nil {
		fmt.Println("!", err)
		os.Exit(1)
	}
}

func openBrowser(url string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	case "darwin":
		cmd = exec.Command("open", url)
	default:
		cmd = exec.Command("xdg-open", url)
	}
	_ = cmd.Start()
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

// ---------------------------------------------------------------- do (CLI)

func cmdDo(args []string) {
	fs := flag.NewFlagSet("do", flag.ExitOnError)
	project := fs.String("project", ".", "project folder")
	yes := fs.Bool("y", false, "apply without asking")
	fs.Parse(args)

	if fs.NArg() == 0 {
		fmt.Println("what should it do?  e.g.  superman do \"add retry to the webhook handler\"")
		os.Exit(2)
	}
	cfg, err := LoadConfig()
	if err != nil {
		fmt.Println("!", err)
		os.Exit(1)
	}
	abs, _ := filepath.Abs(*project)

	t := NewTask("cli", abs, strings.Join(fs.Args(), " "))
	Run(cfg, t)

	switch t.State {
	case StateQuestion:
		fmt.Println("\nThe guide needs to know:")
		fmt.Println(" ", t.Question)
		return
	case StateFailed:
		fmt.Println("\nFailed:", t.Error)
		os.Exit(1)
	}

	fmt.Println("\n" + strings.Repeat("=", 60))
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
	var steps []Step
	for i := range t.Changes {
		t.Changes[i].Approved = true
		steps = append(steps, Step{File: t.Changes[i].File, Instruction: t.Summary})
	}
	ApplyAndCheck(cfg, t, steps)
}

// ---------------------------------------------------------------- providers

func cmdProviders(args []string) {
	cfg, err := LoadConfig()
	if err != nil {
		fmt.Println("!", err)
		os.Exit(1)
	}
	// superman providers add <name> <base-url> <model> [key] [weight]
	if len(args) >= 4 && args[0] == "add" {
		name, url, model := args[1], args[2], args[3]
		for _, p := range cfg.Providers {
			if p.Name == name {
				fmt.Printf("%s already exists. Change it with:\n", name)
				fmt.Printf("  superman providers use %s <model>\n", name)
				fmt.Printf("  superman providers key %s <KEY>\n", name)
				os.Exit(1)
			}
		}
		// Almost every provider documents an OpenAI-compatible endpoint. If
		// the URL does not end in a version segment it is usually missing.
		if !strings.HasPrefix(url, "http") {
			fmt.Println("base URL must start with http:// or https://")
			fmt.Println("Look for \"OpenAI compatible\" in the provider's docs.")
			os.Exit(1)
		}
		np := Provider{
			Name: name, BaseURL: strings.TrimRight(url, "/"),
			Model: model, Weight: 55,
		}
		if len(args) >= 5 {
			np.APIKey = args[4]
			np.Enabled = true
		}
		if len(args) >= 6 {
			if w, err := strconv.Atoi(args[5]); err == nil {
				np.Weight = w
			}
		}
		cfg.Providers = append(cfg.Providers, np)
		SaveConfig(cfg)

		fmt.Printf("added %s (%s, priority %d)\n", name, model, np.Weight)
		if np.APIKey == "" {
			fmt.Printf("now set a key:  superman providers key %s <KEY>\n", name)
		} else {
			fmt.Printf("verify it:      superman providers models %s\n", name)
			fmt.Println("                superman check")
		}
		return
	}

	// superman providers remove <name>
	if len(args) >= 2 && args[0] == "remove" {
		var kept []Provider
		found := false
		for _, p := range cfg.Providers {
			if p.Name == args[1] {
				found = true
				continue
			}
			kept = append(kept, p)
		}
		if !found {
			fmt.Println("no provider named", args[1])
			os.Exit(1)
		}
		cfg.Providers = kept
		SaveConfig(cfg)
		fmt.Println("removed", args[1])
		return
	}

	// superman providers weight cerebras 80
	if len(args) >= 3 && args[0] == "weight" {
		w, err := strconv.Atoi(args[2])
		if err != nil {
			fmt.Println("weight must be a number, e.g. 80")
			os.Exit(1)
		}
		found := false
		for i := range cfg.Providers {
			if cfg.Providers[i].Name == args[1] {
				cfg.Providers[i].Weight = w
				found = true
			}
		}
		if !found {
			fmt.Println("no provider named", args[1])
			os.Exit(1)
		}
		SaveConfig(cfg)
		fmt.Printf("%s priority set to %d\n", args[1], w)
		return
	}

	// superman providers models gemini
	if len(args) >= 2 && args[0] == "models" {
		for _, p := range cfg.Providers {
			if p.Name != args[1] {
				continue
			}
			if strings.TrimSpace(p.APIKey) == "" {
				fmt.Println("no key set for", p.Name)
				os.Exit(1)
			}
			fmt.Printf("models available on %s:\n\n", p.Name)
			ids, err := ListModels(p)
			if err != nil {
				fmt.Println("!", err)
				os.Exit(1)
			}
			for _, id := range ids {
				marker := "  "
				if id == p.Model {
					marker = "* " // currently configured
				}
				fmt.Println(marker + id)
			}
			fmt.Println("\nSet one with:  superman providers use", p.Name, "<model-id>")
			return
		}
		fmt.Println("no provider named", args[1])
		os.Exit(1)
	}

	// superman providers use gemini gemini-2.5-flash
	if len(args) >= 3 && args[0] == "use" {
		found := false
		for i := range cfg.Providers {
			if cfg.Providers[i].Name == args[1] {
				cfg.Providers[i].Model = args[2]
				found = true
			}
		}
		if !found {
			fmt.Println("no provider named", args[1])
			os.Exit(1)
		}
		SaveConfig(cfg)
		fmt.Printf("%s now uses %s\n", args[1], args[2])
		fmt.Println("check it with:  superman check")
		return
	}

	// superman providers key gemini AIza...
	if len(args) >= 3 && args[0] == "key" {
		name, key := args[1], args[2]
		n := 0
		for i := range cfg.Providers {
			// Gemini has two entries (pro + flash) sharing one key.
			if cfg.Providers[i].Name == name ||
				strings.HasPrefix(cfg.Providers[i].Name, name+"-") {
				cfg.Providers[i].APIKey = key
				cfg.Providers[i].Enabled = true
				n++
			}
		}
		if n == 0 {
			fmt.Println("no provider named", name)
			os.Exit(1)
		}
		SaveConfig(cfg)
		fmt.Printf("key set and enabled for %d %s entr%s\n", n, name,
			map[bool]string{true: "y", false: "ies"}[n == 1])
		fmt.Println("check it with:  superman check")
		return
	}

	if len(args) >= 2 && (args[0] == "enable" || args[0] == "disable") {
		found := false
		for i := range cfg.Providers {
			if cfg.Providers[i].Name == args[1] {
				cfg.Providers[i].Enabled = args[0] == "enable"
				found = true
			}
		}
		if !found {
			fmt.Println("no provider named", args[1])
			os.Exit(1)
		}
		SaveConfig(cfg)
		fmt.Printf("%s %sd\n", args[1], args[0])
		return
	}

	// TOKEN budgets, not request counts. A superman plan prompt is ~5k tokens,
	// so the daily token cap is what actually runs out - Groq's 100k/day is
	// about 20 tasks, not the 1000 requests its docs headline.
	signup := map[string]string{
		"groq":         "console.groq.com     ~100k tokens/day = ~20 tasks",
		"cerebras":     "cloud.cerebras.ai    ~1M tokens/day  = ~200 tasks",
		"github":       "github.com/marketplace/models",
		"mistral":      "console.mistral.ai   ~1B tokens/month, but 2 req/min",
		"gemini-flash": "aistudio.google.com  generous daily token budget",
		"gemini":       "aistudio.google.com  ~50 requests/day - keep it last",
	}
	fmt.Printf("%-4s %-17s %-28s %-8s %s\n", "PRIO", "NAME", "MODEL", "KEY", "ACTIVE")
	fmt.Println(strings.Repeat("-", 72))
	for _, p := range byWeight(cfg.Providers) {
		key := "missing"
		if strings.TrimSpace(p.APIKey) != "" {
			key = "set"
		}
		active := "no"
		if p.Enabled && key == "set" {
			active = "YES"
		}
		fmt.Printf("%-4d %-17s %-28s %-8s %s\n", p.Weight, p.Name, trunc(p.Model, 28), key, active)
		if key == "missing" {
			if url, ok := signup[p.Name]; ok {
				fmt.Printf("     free key: %s\n", url)
			}
		}
	}
	fmt.Println("\nTried highest PRIO first. On a bad key, exhausted quota or an")
	fmt.Println("overloaded server it moves down the list automatically, mid-task.")
	fmt.Println("\nNOTE: free tiers cap TOKENS per day, not just requests. One task")
	fmt.Println("uses roughly 5,000 tokens, so a 100k/day budget is about 20 tasks.")
	fmt.Println("Configure several providers and you will rarely notice a limit.")
	fmt.Println("Change a priority:  superman providers weight <name> <number>")
	fmt.Println("\nSet a key:        superman providers key gemini AIza...")
	fmt.Println("See real models:  superman providers models gemini")
	fmt.Println("Pick one:         superman providers use gemini <model-id>")
	fmt.Println("Or edit by hand:", configPath())
}

// ---------------------------------------------------------------- check

func cmdCheck(args []string) {
	cfg, err := LoadConfig()
	if err != nil {
		fmt.Println("!", err)
		os.Exit(1)
	}
	fmt.Println("checking setup")
	fmt.Println(strings.Repeat("-", 50))
	fmt.Printf("cpu              ... %d logical (%d physical), using %d threads\n",
		runtime.NumCPU(), runtime.NumCPU()/2, threads(cfg))
	fmt.Printf("keep_alive       ... %s", keepAlive(cfg))
	if keepAlive(cfg) == "0" {
		fmt.Println("  (model unloads after each task - keeps RAM free)")
	} else {
		fmt.Printf("  (model stays in RAM this long - watch your free memory)\n")
	}

	// local worker. Report the phases separately: a cold model load is disk
	// speed, not model speed, and mixing them produces a meaningless number.
	if isThinkingModel(cfg.WorkerModel) {
		fmt.Printf("model            ... %s is a REASONING model\n", cfg.WorkerModel)
		fmt.Println("                     It writes a long thinking block before every answer.")
		fmt.Println("                     Foreman asks it not to, but not all builds obey.")
		fmt.Println("                     For edits, prefer:  ollama pull qwen2.5-coder:3b")
	}
	if cfg.WorkerProvider != "" {
		fmt.Printf("worker           ... %s\n", WorkerDescription(cfg))
	}
	fmt.Printf("worker model (%s) ... ", workerLabel(cfg))
	_, werr := AskWorker(cfg, cfg.WorkerModel,
		"Reply with exactly ten words about the sky. No more.",
		"Reply with exactly ten words about the sky. No more.")
	if werr != nil {
		fmt.Println("FAIL")
		fmt.Println("   ", werr)
		if strings.Contains(werr.Error(), "not installed") {
			fmt.Println("    run:  ollama pull", cfg.WorkerModel)
		}
	} else {
		t := LastTiming
		fmt.Println("ok")
		fmt.Printf("                     load %.0fs | generated %d tokens in %.0fs",
			t.Load.Seconds(), t.OutTokens, t.Generate.Seconds())
		tps := 0.0
		if t.Generate > 0 {
			tps = float64(t.OutTokens) / t.Generate.Seconds()
			fmt.Printf(" (%.1f tok/s)", tps)
		}
		fmt.Println()

		if t.Load > 10*time.Second {
			fmt.Printf("                     NOTE: %.0fs of that was loading the model from disk.\n",
				t.Load.Seconds())
			fmt.Println("                     Run `superman check` again for the real speed.")
		}
		// A fresh config defaults to the smallest model. If there is RAM for
		// a better one, say so - the quality difference on real edits is
		// large, and a silent revert to 3b looks like the tool got worse.
		if strings.Contains(cfg.WorkerModel, "3b") || strings.Contains(cfg.WorkerModel, "1.5b") {
			if free := freeRAMGB(); free >= 8 {
				fmt.Printf("                     You have %.1f GB free - qwen2.5-coder:7b is\n", free)
				fmt.Println("                     noticeably better at real edits:")
				fmt.Println("                       ollama pull qwen2.5-coder:7b")
				fmt.Printf("                       then set \"worker_model\" in %s\n", configPath())
			}
		}

		switch {
		case tps > 0 && tps < 3:
			fmt.Println("                     SLOW. Options, best first:")
			fmt.Println("                       - close apps to free RAM")
			fmt.Println("                       - try a SMALLER model:  ollama pull qwen2.5-coder:3b")
			fmt.Println("                       - a second RAM stick doubles memory bandwidth")
		case tps >= 3 && tps < 8:
			fmt.Println("                     Workable. Keep tasks to one or two files.")
		}
	}

	// main AI - optional. Manual mode does not use it.
	fmt.Print("main AI          ... ")
	anyKey := false
	for _, p := range cfg.Providers {
		if p.Enabled && strings.TrimSpace(p.APIKey) != "" {
			anyKey = true
		}
	}
	if !anyKey {
		fmt.Println("not configured (fine - manual mode does not need one)")
	} else if _, u, err := AskGuide(cfg, "Reply with exactly: ok", "Reply with exactly: ok", 10); err != nil {
		fmt.Println("FAIL")
		if strings.Contains(err.Error(), "404") || strings.Contains(err.Error(), "NOT_FOUND") {
			fmt.Println("    The configured model name does not exist on that provider.")
			fmt.Println("    Model names change often. See what is really available:")
			for _, p := range cfg.Providers {
				if p.Enabled && strings.TrimSpace(p.APIKey) != "" {
					fmt.Printf("        superman providers models %s\n", p.Name)
					break
				}
			}
			fmt.Println("    then:  superman providers use <provider> <model-id>")
		} else {
			fmt.Println("   ", err)
		}
	} else {
		fmt.Printf("ok (using %s)\n", u.Provider)
	}

	// project checks
	wd, _ := os.Getwd()
	cmds := DetectVerify(wd)
	fmt.Printf("project checks   ... ")
	if len(cmds) == 0 {
		fmt.Println("none detected in this folder")
	} else {
		var names []string
		for _, c := range cmds {
			names = append(names, c.Label)
		}
		fmt.Println(strings.Join(names, ", "))
	}

	if f := freeRAMGB(); f > 0 {
		fmt.Printf("free memory      ... %.1f GB\n", f)
	}
	warnIfTight(cfg)

	fmt.Println()
	if anyKey {
		fmt.Println("Ready. Try:  superman do \"...\"   or   superman plan \"...\"")
	} else {
		fmt.Println("Ready for manual mode. Try:  superman plan \"...\"")
	}
}

// cmdBench answers the only question that matters when this feels slow:
// which of the three phases is eating the time.
//
//	load    - reading the model off disk. Fixed by keep_alive.
//	prefill - reading YOUR PROMPT. Fixed by sending less, or a bigger num_batch.
//	generate- writing the answer. Fixed by a smaller model.
func cmdBench(args []string) {
	cfg, err := LoadConfig()
	if err != nil {
		fmt.Println("!", err)
		os.Exit(1)
	}
	fmt.Printf("model     : %s\n", cfg.WorkerModel)
	fmt.Printf("num_batch : %d\n", cfg.NumBatch)
	fmt.Printf("keep_alive: %s\n\n", keepAlive(cfg))

	// A short prompt and a long one. The difference isolates prefill cost.
	filler := strings.Repeat("def filler_function(a, b):\n    return a + b\n\n", 120)

	cases := []struct {
		name   string
		prompt string
	}{
		{"short prompt (~50 tok)", "Say hello in exactly five words."},
		{"long prompt  (~2500 tok)", filler + "\nHow many functions are above? Answer with a number only."},
	}

	for i, c := range cases {
		fmt.Printf("%-26s ", c.name)
		start := time.Now()
		if _, err := AskWorker(cfg, "", "Answer briefly.", c.prompt); err != nil {
			fmt.Println("FAILED:", err)
			return
		}
		wall := time.Since(start)
		t := LastTiming
		fmt.Printf("%.0fs total\n", wall.Seconds())
		fmt.Printf("%-26s   %s\n", "", t.String())
		if i == 0 && t.Load > 3*time.Second {
			fmt.Println("     ^ the model was cold. Run this again - the second run shows")
			fmt.Println("       your real speed, and proves keep_alive is working.")
		}
	}

	fmt.Println()
	t := LastTiming
	pps := 0.0
	if t.Prefill > 0 {
		pps = float64(t.InTokens) / t.Prefill.Seconds()
	}
	tps := 0.0
	if t.Generate > 0 {
		tps = float64(t.OutTokens) / t.Generate.Seconds()
	}
	fmt.Println("WHAT THIS MEANS")
	fmt.Printf("  reading a 600-line file (~8000 tokens) will take about %.0fs\n", 8000/max64(pps, 1))
	fmt.Printf("  writing a typical edit  (~150 tokens)  will take about %.0fs\n", 150/max64(tps, 0.5))
	fmt.Println()
	if pps < 40 {
		fmt.Println("  Prefill is the bottleneck. Raise num_batch in", configPath())
		fmt.Println("  and prefer a smaller model - it speeds up reading as well as writing.")
	}
	if tps < 4 {
		fmt.Println("  Generation is slow. Try:  ollama pull qwen2.5-coder:7b")
	}
}

func max64(a, b float64) float64 {
	if a > b {
		return a
	}
	return b
}

// cmdStop frees the memory Ollama is holding, without hunting through Task
// Manager. Needed because a loaded model can sit on many GB long after you
// have finished using it.
func cmdStop(args []string) {
	cfg, err := LoadConfig()
	if err != nil {
		d := DefaultConfig()
		cfg = &d
	}

	fmt.Println("unloading the model...")

	// Asking Ollama to unload is cleaner than killing the process: it keeps
	// the service available for the next run.
	req := map[string]any{
		"model":      cfg.WorkerModel,
		"messages":   []map[string]string{},
		"keep_alive": 0,
	}
	body, _ := json.Marshal(req)
	client := &http.Client{Timeout: 20 * time.Second}
	resp, err := client.Post(strings.TrimRight(cfg.OllamaURL, "/")+"/api/chat",
		"application/json", bytes.NewReader(body))
	if err == nil {
		resp.Body.Close()
		fmt.Println("done - RAM released")
	} else {
		fmt.Println("could not reach ollama:", err)
	}

	fmt.Println()
	fmt.Println("If your machine is still slow, Ollama itself is running in the")
	fmt.Println("background. Stop it completely with:")
	if runtime.GOOS == "windows" {
		fmt.Println("    taskkill /F /IM ollama.exe")
		fmt.Println()
		fmt.Println("And to stop it launching with Windows:")
		fmt.Println("    Task Manager > Startup apps > disable Ollama")
	} else {
		fmt.Println("    pkill ollama")
	}
}

// warnIfTight compares the model size against free memory before a run.
// Loading a model larger than free RAM makes Windows swap to disk, which does
// not fail cleanly - it makes the whole machine unusable for minutes.
func warnIfTight(cfg *Config) {
	// Only relevant if a local model will actually be loaded. Warning about
	// RAM when every worker is an API is noise.
	usesLocal := false
	for _, w := range cfg.ActiveWorkers() {
		if w.Provider == "" {
			usesLocal = true
		}
	}
	if !usesLocal {
		return
	}
	free := freeRAMGB()
	if free <= 0 {
		return
	}
	need := modelSizeGB(cfg.WorkerModel)
	if need <= 0 {
		return
	}
	if float64(need)+2.0 > free {
		fmt.Println()
		fmt.Printf("  WARNING: %s needs about %.0f GB, you have %.1f GB free.\n",
			cfg.WorkerModel, need, free)
		fmt.Println("  Loading it will make Windows swap to disk and the machine will")
		fmt.Println("  become unresponsive. Close some apps, or switch to a smaller model:")
		fmt.Println("      ollama pull qwen2.5-coder:1.5b")
		fmt.Printf("  then:  superman providers   (or set worker_model in %s)\n", configPath())
		fmt.Println()
	}
}

// modelSizeGB is a rough lookup by tag. Better to be approximately right than
// to say nothing and let the machine lock up.
func modelSizeGB(name string) float64 {
	n := strings.ToLower(name)
	switch {
	case strings.Contains(n, "30b"), strings.Contains(n, "32b"):
		return 18
	case strings.Contains(n, "20b"), strings.Contains(n, "24b"):
		return 13
	case strings.Contains(n, "14b"), strings.Contains(n, "13b"):
		return 9
	case strings.Contains(n, "8b"), strings.Contains(n, "7b"):
		return 5
	case strings.Contains(n, "4b"), strings.Contains(n, "3b"):
		return 3
	case strings.Contains(n, "1.5b"), strings.Contains(n, "1b"):
		return 1
	}
	return 0
}

// cmdWorker shows or switches the local model backend.
//
// Ollama, LM Studio, llama.cpp, Jan and KoboldCpp all run the same underlying
// engine, so switching will not make generation faster - your limit is memory
// bandwidth. It matters for convenience: LM Studio makes quantisations easy to
// pick, and pointing at another machine on your network is a real speedup if
// that machine is better.
func cmdWorker(args []string) {
	cfg, err := LoadConfig()
	if err != nil {
		fmt.Println("!", err)
		os.Exit(1)
	}

	presets := []struct {
		name, url, api, note string
	}{
		{"ollama", "http://localhost:11434", "ollama", "default"},
		{"lmstudio", "http://localhost:1234", "openai", "Developer tab -> Start Server"},
		{"llamacpp", "http://localhost:8080", "openai", "./llama-server -m model.gguf --port 8080"},
		{"jan", "http://localhost:1337", "openai", "Settings -> Local API Server"},
		{"kobold", "http://localhost:5001", "openai", "KoboldCpp, OpenAI endpoint"},
		{"vllm", "http://localhost:8000", "openai", "vllm serve <model>"},
	}

	if len(args) == 0 {
		fmt.Printf("worker (writes the code)\n  %s\n", WorkerDescription(cfg))
		if len(cfg.Workers) > 1 {
			fmt.Println("  (manage the roster with:  superman workers)")
		}
		fmt.Println()

		fmt.Println("USE AN API INSTEAD OF YOUR LAPTOP")
		fmt.Println("  superman worker api <provider>   e.g.  superman worker api qwen")
		fmt.Println("  Much faster than CPU inference. Several have free tiers.")
		fmt.Println("  Providers with a key set:")
		any := false
		for _, p := range cfg.Providers {
			if strings.TrimSpace(p.APIKey) != "" {
				fmt.Printf("    %-16s %s\n", p.Name, p.Model)
				any = true
			}
		}
		if !any {
			fmt.Println("    (none yet - superman providers)")
		}

		fmt.Println("\nBACK TO LOCAL")
		fmt.Println("  superman worker local")
		fmt.Printf("  %-10s %-26s %s\n", "NAME", "DEFAULT URL", "HOW TO START IT")
		for _, p := range presets {
			fmt.Printf("  %-10s %-26s %s\n", p.name, p.url, p.note)
		}
		fmt.Println("\n  superman worker <name> [url]     switch local server")
		fmt.Println("  superman worker model <name>     set the model name")
		return
	}

	switch args[0] {
	case "api":
		if len(args) < 2 {
			fmt.Println("which provider?  superman worker api qwen")
			os.Exit(2)
		}
		found := false
		for _, p := range cfg.Providers {
			if p.Name == args[1] {
				found = true
				if strings.TrimSpace(p.APIKey) == "" {
					fmt.Printf("%s has no key yet. Set one first:\n", p.Name)
					fmt.Printf("  superman providers key %s <KEY>\n", p.Name)
					os.Exit(1)
				}
			}
		}
		if !found {
			fmt.Printf("no provider named %q. See:  superman providers\n", args[1])
			os.Exit(1)
		}
		cfg.WorkerProvider = args[1]
		SaveConfig(cfg)
		fmt.Printf("worker is now the %s API\n", args[1])
		fmt.Println("Your laptop will no longer generate code - this will be much faster,")
		fmt.Println("and it uses that provider's token budget.")
		fmt.Println("Back to local any time:  superman worker local")
		return

	case "local":
		cfg.WorkerProvider = ""
		SaveConfig(cfg)
		fmt.Printf("worker is back to local: %s at %s\n", cfg.WorkerModel, workerURL(cfg))
		return

	case "model":
		if len(args) < 2 {
			fmt.Println("which model?  superman worker model qwen2.5-coder:7b")
			os.Exit(2)
		}
		if cfg.WorkerProvider != "" {
			// Setting a model while an API worker is active almost always
			// means the wrong one gets changed.
			for i := range cfg.Providers {
				if cfg.Providers[i].Name == cfg.WorkerProvider {
					cfg.Providers[i].Model = args[1]
				}
			}
			SaveConfig(cfg)
			fmt.Printf("%s now uses model %s\n", cfg.WorkerProvider, args[1])
			return
		}
		cfg.WorkerModel = args[1]
		SaveConfig(cfg)
		fmt.Println("local worker model set to", args[1])
		return
	}

	for _, p := range presets {
		if p.name != args[0] {
			continue
		}
		cfg.WorkerProvider = "" // switching to a local server means local
		cfg.OllamaURL = p.url
		if len(args) >= 2 {
			cfg.OllamaURL = strings.TrimRight(args[1], "/")
		}
		cfg.WorkerAPI = p.api
		SaveConfig(cfg)
		fmt.Printf("worker set to %s at %s (%s api)\n", p.name, cfg.OllamaURL, p.api)
		fmt.Println("  superman check")
		return
	}

	fmt.Printf("unknown worker %q. Run `superman worker` to see the options.\n", args[0])
	os.Exit(1)
}

func workerLabel(c *Config) string {
	if c.WorkerProvider != "" {
		return c.WorkerProvider + " API"
	}
	return c.WorkerModel
}

// cmdWorkers manages the competing worker roster.
func cmdWorkers(args []string) {
	cfg, err := LoadConfig()
	if err != nil {
		fmt.Println("!", err)
		os.Exit(1)
	}

	if len(args) == 0 {
		ws := cfg.ActiveWorkers()
		fmt.Printf("workers competing on each edit: %d\n\n", len(ws))
		for i, w := range ws {
			kind := "local (free, slow)"
			if w.Provider != "" {
				in, out := w.InPerM, w.OutPerM
				if in == 0 && out == 0 {
					kind = "api (free tier)"
				} else {
					kind = fmt.Sprintf("api ($%.2f/$%.2f per M)", in, out)
				}
			}
			fmt.Printf("  %d. %-16s %s\n", i+1, w.Label(), kind)
		}
		fmt.Println()
		fmt.Println("  superman workers add <provider|local:model>")
		fmt.Println("  superman workers remove <name>")
		fmt.Println("  superman workers clear             back to a single worker")
		fmt.Println()
		fmt.Println("With 2+ workers they all attempt each edit in parallel, then:")
		fmt.Println("  1. objective scoring picks a clear winner   (free)")
		fmt.Println("  2. if close, workers review each other      (cheap)")
		fmt.Println("  3. if still tied, the guide decides         (rare)")
		fmt.Println()
		fmt.Println(cfg.BudgetStatus())
		return
	}

	switch args[0] {
	case "add":
		if len(args) < 2 {
			fmt.Println("add what?  superman workers add deepseek")
			fmt.Println("           superman workers add local:qwen2.5-coder:7b")
			os.Exit(2)
		}
		var w WorkerRef
		if strings.HasPrefix(args[1], "local:") {
			w.Local = strings.TrimPrefix(args[1], "local:")
		} else {
			found := false
			for _, p := range cfg.Providers {
				if p.Name == args[1] {
					found = true
					if strings.TrimSpace(p.APIKey) == "" {
						fmt.Printf("%s has no key. Set one:  superman providers key %s <KEY>\n",
							p.Name, p.Name)
						os.Exit(1)
					}
					w.Provider = p.Name
					w.InPerM, w.OutPerM = PriceOf(p.Model)
				}
			}
			if !found {
				fmt.Printf("no provider named %q. See:  superman providers\n", args[1])
				os.Exit(1)
			}
		}
		// Start the roster from whatever is currently active, so adding a
		// second worker keeps the first rather than replacing it.
		if len(cfg.Workers) == 0 {
			cfg.Workers = cfg.ActiveWorkers()
		}
		for _, e := range cfg.Workers {
			if e.Label() == w.Label() {
				fmt.Println(w.Label(), "is already a worker")
				return
			}
		}
		cfg.Workers = append(cfg.Workers, w)
		SaveConfig(cfg)
		fmt.Printf("added %s - %d workers now compete on each edit\n", w.Label(), len(cfg.Workers))
		if w.InPerM > 0 {
			fmt.Printf("estimated cost: about $%.4f per edit\n", w.CostOf(2000, 300))
		}
		return

	case "remove":
		if len(args) < 2 {
			fmt.Println("remove what?")
			os.Exit(2)
		}
		if len(cfg.Workers) == 0 {
			cfg.Workers = cfg.ActiveWorkers()
		}
		var kept []WorkerRef
		for _, w := range cfg.Workers {
			if w.Label() == args[1] || w.Provider == args[1] || w.Local == args[1] {
				continue
			}
			kept = append(kept, w)
		}
		if len(kept) == len(cfg.Workers) {
			fmt.Println("no worker named", args[1])
			os.Exit(1)
		}
		cfg.Workers = kept
		SaveConfig(cfg)
		fmt.Printf("removed %s - %d worker(s) left\n", args[1], len(kept))
		return

	case "clear":
		cfg.Workers = nil
		SaveConfig(cfg)
		fmt.Println("roster cleared - back to a single worker:", WorkerDescription(cfg))
		return
	}

	fmt.Printf("unknown option %q\n", args[0])
	os.Exit(1)
}

// cmdBudget shows or sets the monthly spending cap.
func cmdBudget(args []string) {
	cfg, err := LoadConfig()
	if err != nil {
		fmt.Println("!", err)
		os.Exit(1)
	}

	if len(args) >= 1 {
		var v float64
		if _, err := fmt.Sscanf(strings.TrimPrefix(args[0], "$"), "%f", &v); err != nil {
			fmt.Println("give an amount, e.g.  superman budget 5")
			os.Exit(2)
		}
		cfg.MonthlyBudgetUSD = v
		SaveConfig(cfg)
		if v <= 0 {
			fmt.Println("monthly cap removed - spending is now unlimited")
		} else {
			fmt.Printf("monthly cap set to $%.2f\n", v)
			fmt.Println("Paid calls stop once this is reached. Free providers keep working.")
		}
		return
	}

	s := LoadSpend()
	fmt.Println(cfg.BudgetStatus())
	if cfg.MonthlyBudgetUSD > 0 {
		left := cfg.MonthlyBudgetUSD - s.USD
		if left < 0 {
			left = 0
		}
		fmt.Printf("$%.4f remaining this month\n", left)
		if s.Tasks > 0 {
			fmt.Printf("average $%.4f per task -> about %d more tasks\n",
				s.USD/float64(s.Tasks), int(left/(s.USD/float64(s.Tasks))))
		}
	}
	fmt.Println("\nchange it with:  superman budget <amount>   (0 = no cap)")
	fmt.Println("Resets automatically at the start of each month.")
}

var version = "1.0.0"

//go:embed skill/SKILL.md
var planSkill string

//go:embed skill/RULES.md
var defaultRules string

// cmdInit installs the Claude Code skill into a project.
//
// The skill is what lets Claude Code act as the guide without you pasting a
// format spec every time: it reads the codebase, diagnoses, and writes
// .ai/plan.json in the shape superman parses. After that the loop is just
// "ask Claude Code" then "superman run".
func cmdInit(args []string) {
	fs := flag.NewFlagSet("init", flag.ExitOnError)
	project := fs.String("project", ".", "project folder")
	fs.Parse(args)
	root, _ := filepath.Abs(*project)

	dir := filepath.Join(root, ".claude", "skills", "superman-plan")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		fmt.Println("!", err)
		os.Exit(1)
	}
	path := filepath.Join(dir, "SKILL.md")
	if err := os.WriteFile(path, []byte(planSkill), 0o644); err != nil {
		fmt.Println("!", err)
		os.Exit(1)
	}

	// Standing engineering standards. Written once, applied to every task -
	// so requirements like "non-blocking, resource aware, proper logs" never
	// have to be typed again.
	rulesPath := filepath.Join(root, ".ai", "RULES.md")
	if _, err := os.Stat(rulesPath); err != nil {
		os.MkdirAll(filepath.Join(root, ".ai"), 0o755)
		if err := os.WriteFile(rulesPath, []byte(defaultRules), 0o644); err == nil {
			fmt.Println("installed:", rulesPath)
			fmt.Println("  (your standing quality bar - edit it to taste, it applies to every task)")
		}
	} else {
		fmt.Println("kept existing:", rulesPath)
	}

	// .gitignore: superman's scratch files should not be committed.
	gi := filepath.Join(root, ".gitignore")
	if raw, err := os.ReadFile(gi); err == nil {
		if !strings.Contains(string(raw), ".ai/") && !strings.Contains(string(raw), ".ai\n") {
			f, err := os.OpenFile(gi, os.O_APPEND|os.O_WRONLY, 0o644)
			if err == nil {
				fmt.Fprintln(f, "\n# superman scratch files")
				fmt.Fprintln(f, ".ai/")
				f.Close()
				fmt.Println("added .ai/ to .gitignore")
			}
		}
	}

	fmt.Println("installed:", path)

	// Offer the indexer here rather than making it a separate thing to learn.
	fmt.Println()
	if !GraphifyInstalled() {
		fmt.Println("The code indexer is not installed. It lets superman find the right")
		fmt.Println("files from a description alone, with no file path:")
		fmt.Println("    superman graphify install")
	} else if !HasGraphify(root) {
		fmt.Println("indexing this project...")
		if err := EnsureGraphifyIndex(root, true); err != nil {
			fmt.Println("  indexing failed:", err)
			fmt.Println("  try manually:  superman graphify build")
		} else {
			fmt.Println("  done - superman can now find files from a description alone")
		}
	} else {
		fmt.Println("code index: present")
	}

	fmt.Println()
	fmt.Println("In VS Code, ask Claude Code normally:")
	fmt.Println()
	fmt.Println("    the token endpoint 500s on expired tokens, plan a fix for superman")
	fmt.Println()
	fmt.Println("It writes .ai/plan.json. Then:")
	fmt.Println()
	fmt.Println("    superman run")
	fmt.Println()
	fmt.Println("Afterwards, ask it to check the work:")
	fmt.Println()
	fmt.Println("    review what superman changed")
	fmt.Println()
	fmt.Println("If something is wrong it writes a corrected plan, so you just")
	fmt.Println("run `superman run` again. That is the loop.")
}

// cmdGraph builds and queries the code index.
func cmdGraph(args []string) {
	fs := flag.NewFlagSet("graph", flag.ExitOnError)
	project := fs.String("project", ".", "project folder")
	fs.Parse(args)
	root, _ := filepath.Abs(*project)

	rest := fs.Args()

	rm, err := BuildRepoMap(root)
	if err != nil {
		fmt.Println("!", err)
		os.Exit(1)
	}

	if len(rest) == 0 || rest[0] == "build" {
		start := time.Now()
		g, err := BuildGraph(root, rm)
		if err != nil {
			fmt.Println("!", err)
			os.Exit(1)
		}
		if err := g.Save(root); err != nil {
			fmt.Println("!", err)
			os.Exit(1)
		}
		fmt.Printf("indexed %d files, %d symbols in %.1fs\n",
			g.Files, len(g.Symbols), time.Since(start).Seconds())
		fmt.Println("written to .ai\\graph.json")
		fmt.Println("\nask what a change affects:")
		fmt.Println("  superman graph impact app/core/security.py")
		fmt.Println("  superman graph impact verify_access_token")
		return
	}

	if rest[0] == "impact" {
		if len(rest) < 2 {
			fmt.Println("impact of what?  superman graph impact <file|symbol>")
			os.Exit(2)
		}
		g, err := LoadGraph(root)
		if err != nil {
			fmt.Println("no index yet. Run:  superman graph build")
			os.Exit(1)
		}
		if g.Stale(root, rm) {
			fmt.Println("(index is out of date - rebuilding)")
			g, _ = BuildGraph(root, rm)
			_ = g.Save(root)
		}

		target := strings.ReplaceAll(rest[1], "\\", "/")

		// A file: what depends on anything it defines.
		if impact := g.Impact(target); len(impact) > 0 {
			fmt.Printf("changing %s affects %d file(s):\n\n", target, len(impact))
			for user, syms := range impact {
				fmt.Printf("  %-50s uses %s\n", user, strings.Join(syms, ", "))
			}
			return
		}
		// A symbol: who references it.
		if users := g.ImpactOf(target); len(users) > 0 {
			fmt.Printf("%s is used by %d file(s):\n\n", target, len(users))
			for _, u := range users {
				fmt.Println("  " + u)
			}
			for _, s := range g.Symbols {
				if s.Name == target {
					fmt.Printf("\ndefined at %s:%d\n", s.File, s.Line)
					break
				}
			}
			return
		}
		fmt.Printf("nothing found depending on %q.\n", target)
		fmt.Println("It may be unused, or only referenced dynamically.")
		return
	}

	fmt.Printf("unknown option %q. Use: build | impact <file|symbol>\n", rest[0])
	os.Exit(1)
}

// cmdGraphify wires up the Graphify index.
//
// Graphify is an external tool and superman never requires it - but when it is
// present it is a much better index than the built-in one, so make it easy to
// set up rather than something you have to know about.
func cmdGraphify(args []string) {
	fs := flag.NewFlagSet("graphify", flag.ExitOnError)
	project := fs.String("project", ".", "project folder")
	fs.Parse(args)
	root, _ := filepath.Abs(*project)
	rest := fs.Args()

	if action := firstArg(rest); action == "install" {
		installGraphify()
		return
	}

	if !GraphifyInstalled() {
		fmt.Println("graphify is not installed.")
		fmt.Println()
		fmt.Println("It builds a real AST knowledge graph of your project, which lets")
		fmt.Println("superman find the right files from a description alone - no file path")
		fmt.Println("needed. Install it once:")
		fmt.Println()
		fmt.Println("    superman graphify install")
		fmt.Println()
		fmt.Println("That installs it for you (needs Python, which you likely have).")
		fmt.Println()
		fmt.Println("Optional. Without it superman uses its own smaller index.")
		return
	}

	action := "status"
	if len(rest) > 0 {
		action = rest[0]
	}

	switch action {
	case "build", "update":
		fmt.Println("indexing (local AST, no API calls)...")
		start := time.Now()
		if err := EnsureGraphifyIndex(root, action == "build"); err != nil {
			fmt.Println("!", err)
			os.Exit(1)
		}
		fmt.Printf("done in %.1fs\n", time.Since(start).Seconds())
		fmt.Println("superman will now use it to find files from your description.")
		fmt.Println("\nKeep it current automatically:  graphify hook install")
		return

	case "query":
		if len(rest) < 2 {
			fmt.Println(`ask what?  superman graphify query "how does auth work"`)
			os.Exit(2)
		}
		if !HasGraphify(root) {
			fmt.Println("not indexed yet. Run:  superman graphify build")
			os.Exit(1)
		}
		q := strings.Join(rest[1:], " ")
		hits, err := GraphifyQuery(root, q, 2000)
		if err != nil {
			fmt.Println("!", err)
			os.Exit(1)
		}
		if len(hits) == 0 {
			fmt.Println("nothing found. Try different words, or rebuild:  superman graphify build")
			return
		}
		fmt.Printf("%d symbol(s) for %q:\n\n", len(hits), q)
		for i, h := range hits {
			if i >= 20 {
				fmt.Printf("  ...and %d more\n", len(hits)-i)
				break
			}
			fmt.Printf("  %-28s %s:%s\n", h.Symbol, h.File, h.Line)
		}
		return

	case "status":
		if HasGraphify(root) {
			fmt.Println("graphify: installed and indexed")
			fmt.Println("superman is using it to find files from your description.")
			fmt.Println("\n  superman graphify update           refresh after changes")
			fmt.Println(`  superman graphify query "..."      ask the graph directly`)
		} else {
			fmt.Println("graphify: installed, but this project is not indexed")
			fmt.Println("\n  superman graphify build")
		}
		return
	}

	fmt.Printf("unknown option %q. Use: install | build | update | query | status\n", action)
	os.Exit(1)
}

func firstArg(a []string) string {
	if len(a) > 0 {
		return a[0]
	}
	return ""
}

// installGraphify installs the Graphify CLI.
//
// It is a Python tool and superman is a Go binary, so it cannot be bundled -
// but you should not have to know that, or learn uv, to get the benefit.
func installGraphify() {
	if GraphifyInstalled() {
		fmt.Println("graphify is already installed.")
		fmt.Println("Index this project with:  superman graphify build")
		return
	}

	// uv is isolated and avoids the PATH problems plain pip causes, so prefer
	// it. pipx next. Bare pip last, because it is the one that breaks.
	type method struct {
		name string
		bin  string
		args []string
	}
	methods := []method{
		{"uv", "uv", []string{"tool", "install", "--upgrade", "graphifyy"}},
		{"pipx", "pipx", []string{"install", "--force", "graphifyy"}},
		{"pip", "pip", []string{"install", "--user", "--upgrade", "graphifyy"}},
		{"pip3", "pip3", []string{"install", "--user", "--upgrade", "graphifyy"}},
		{"python -m pip", "python", []string{"-m", "pip", "install", "--user", "--upgrade", "graphifyy"}},
	}

	for _, m := range methods {
		if _, err := exec.LookPath(m.bin); err != nil {
			continue
		}
		fmt.Printf("installing with %s...\n", m.name)
		cmd := exec.Command(m.bin, m.args...)
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		if err := cmd.Run(); err != nil {
			fmt.Printf("  %s failed, trying another method\n", m.name)
			continue
		}
		if GraphifyInstalled() {
			bin, prefix, _ := graphifyCmd()
			fmt.Println("\ninstalled.")
			if len(prefix) > 0 {
				// pip did not create the console script, or it is off PATH.
				// The module works regardless, so use it and say nothing more
				// about PATH - there is nothing for you to fix.
				fmt.Printf("(running it as: %s %s)\n", filepath.Base(bin), strings.Join(prefix, " "))
			}
			fmt.Println("Now index this project:  superman graphify build")
			return
		}
		fmt.Println("\ninstalled, but it cannot be run yet.")
		fmt.Println("Open a NEW terminal and try:  superman graphify build")
		return
	}

	fmt.Println("Could not find uv, pipx or pip to install with.")
	fmt.Println()
	fmt.Println("Install uv first (recommended - it avoids PATH problems):")
	fmt.Println("    Windows:  winget install astral-sh.uv")
	fmt.Println("    Mac/Linux: curl -LsSf https://astral.sh/uv/install.sh | sh")
	fmt.Println()
	fmt.Println("Then:  superman graphify install")
}
