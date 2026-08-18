# superman

**Your local model does the work. Your main AI only guides it.**

The point is token cost. Instead of your main AI reading files and writing
code, it writes a short precise instruction - a few hundred tokens - and your
local model does the typing for free. Your tests then verify the result, also
for free.

```
superman plan --file app/core/security.py "wrap jwt.decode in try/except and raise HTTPException(401)"
   -> prompt copied to your clipboard (~500 tokens)
   -> paste into Claude Code, save its JSON reply to .ai\plan.json

superman run
   -> LOCAL MODEL writes the edit          (free)
   -> you review the diff and approve
   -> your build and tests run             (free)
   -> local model fixes failures           (free)
```

Two short prompts per task instead of a full code-writing conversation.

---

## Architecture

The guide (your main AI - Claude Code, or a configured API) is called
**exactly twice** per task: once to plan, once to check the result. The
worker (your local model, or a cheap/free API) is called as many times as it
needs to actually write the code.

```
   YOU: "add retry with backoff to the webhook handler"
        |
        v
  +-----------+   1. plan (guide call #1)
  |   GUIDE   |   reads project structure + relevant files,
  | (capable) |   writes precise per-file instructions
  +-----------+
        |
        v
  +-----------+   2. write (N worker calls - free/cheap)
  |  WORKER   |   edits one file at a time from a precise
  |  (cheap)  |   instruction, retries on invalid syntax
  +-----------+
        |
        v
  +-----------+   3. verify (no API call)
  |   BUILD/  |   runs your project's own build/test commands;
  |   TEST    |   local model fixes new failures, free, up to
  +-----------+   3 attempts
        |
        v
  +-----------+   4. check (guide call #2)
  |   GUIDE   |   reviews only the DIFF (never full files),
  | (capable) |   confirms the instruction was actually followed
  +-----------+
        |
        v
     you approve, it's written
```

Source: `Run()` in `cmd/engine.go` is the orchestrator. `planWithGuide()`
makes guide call #1; `workOnFile()` drives the worker loop (retrying with
corrective feedback on invalid output, up to `local_tries`); `ApplyAndCheck()`
writes the approved diff, runs `DetectVerify()`'s build/test commands, and
calls `verifyWithGuide()` for guide call #2. Multiple workers can compete on
the same edit (`cmd/compete.go`) - each attempts it, objective scoring (does
it compile, does it satisfy the required strings, is the diff minimal) picks
a winner for free, and only a close tie escalates to a cheap cross-review or
(rarely) another guide call.

## Measured: routed vs. direct

`superman bench-compare` runs the same small set of real coding tasks two
ways against a disposable sample repo: **routed** (guide plans, local
`qwen2.5-coder:7b` worker writes, build/test verifies) and **direct** (a
single call asking a capable model to write the whole file itself, no
routing). It logs tokens, estimated cost, wall-clock latency, and pass/fail
against `go build`/`go vet`/`go test` for both.

**Measured 2026-08-18** - guide: Groq `openai/gpt-oss-120b`. Worker (routed
path only): local Ollama `qwen2.5-coder:7b`, CPU inference, `keep_alive: 0`.
7 tasks, run individually to avoid compounding memory pressure from repeated
model loads on this machine (32GB RAM, several other apps open).

| Task | Path | Pass | In tok | Out tok | Cost | Latency |
|---|---|---|---|---|---|---|
| add-function | routed | FAIL | 541 | 271 | $0.0057 | 402.1s |
| add-function | direct | PASS | 310 | 244 | $0.0046 | 36.5s |
| fix-off-by-one-bug | routed | PASS | 1109 | 439 | $0.0099 | 118.3s |
| fix-off-by-one-bug | direct | PASS | 316 | 364 | $0.0064 | 19.8s |
| add-nil-check | routed | FAIL | 761 | 199 | $0.0053 | 492.7s |
| add-nil-check | direct | PASS | 314 | 253 | $0.0047 | 39.8s |
| add-test | routed | PASS | 927 | 632 | $0.0123 | 207.3s |
| add-test | direct | PASS | 240 | 312 | $0.0054 | 33.1s |
| rename-error-message | routed | PASS | 947 | 372 | $0.0084 | 158.9s |
| rename-error-message | direct | PASS | 246 | 194 | $0.0036 | 23.9s |
| add-struct-field | routed | PASS | 871 | 465 | $0.0096 | 150.7s |
| add-struct-field | direct | PASS | 194 | 98 | $0.0021 | 28.8s |
| wrap-error-context | routed | FAIL¹ | 619 | 225 | $0.0052 | 182.9s |
| wrap-error-context | direct | PASS | 227 | 186 | $0.0035 | 44.1s |

| Path | Passed | Guide tokens (in+out) | Total cost | Total latency |
|---|---|---|---|---|
| routed | 4/7 | 8,378 | $0.0564 | 1,712.9s (28.5 min) |
| direct | 7/7 | 3,498 | $0.0303 | 226.0s (3.8 min) |

¹ Hit the interactive "use your main AI instead?" escalation prompt, which
the harness runs non-interactively and does not answer - it correctly
declined and reported failure rather than hanging. Not a worker defect; a
gap in the harness (tracked, not yet fixed) rather than in `superman do`
itself, which would show you the prompt and let you choose.

**What this run actually shows:** on this machine, with this local model,
**direct was faster, cheaper, and more reliable than routed** - the opposite
of the tool's core pitch. Direct used 58% fewer guide tokens overall, cost
about half as much, finished in a fraction of the time, and passed every
task. Routed's 3 failures were all real local-worker struggles on CPU
inference (mostly retries burning minutes before giving up), not harness
bugs - `fix-off-by-one-bug`, `add-test`, `rename-error-message`, and
`add-struct-field` show the design working as intended (worker succeeds,
guide tokens stay tiny), but `add-function` and `add-nil-check` show it
failing outright after 3 local retries, each costing ~7-8 minutes of wall
time before falling back to nothing.

The honest read: routed pays off when the worker succeeds on the first
attempt or two, and a 7B model on CPU is not reliable enough at that on this
hardware to make the trade worth it over a fast capable API doing the whole
job directly. It likely looks different with a stronger local model (the
README's own RAM-tiered guidance goes up to `qwen3-coder:30b`), a GPU, or a
worker pointed at a fast free API tier instead of local CPU - `superman
worker api <provider>` switches that with no other change. **Run
`bench-compare` on your own setup before trusting either number**; this one
result is not a universal claim about the architecture, it is what this
exact configuration produced.

Run it yourself: `superman providers key <name> <KEY>` then
`superman bench-compare`. Add `-out results.csv` to save the raw numbers, or
`-only <task-name>` to isolate one task (recommended on memory-constrained
machines - each task's local worker call can hold several GB while it runs).

## Set your quality bar once

```
superman init
```

Writes `.ai/RULES.md` - your standing engineering standards. Non-blocking where
possible, no I/O in loops, everything bounded and closed, specific exceptions,
structured logging, real names. Every task loads it, so you never type
"production quality, non-blocking, resource aware, proper logs" again.

Edit it to taste. Both the guide and the workers receive it.

Then your prompts get to be what they should be:

```
[paste the docker logs]
fix it
```

## Finding the right files from a description

Most tasks do not name a file. "Add rate limiting to the API", "the token
endpoint 500s on expired tokens", "make device sync faster" - keyword matching
is close to useless on these, because the words do not appear in a filename.

superman uses [Graphify](https://github.com/safishamsi/graphify) (MIT, tree-sitter
AST across 36 languages) when it is installed:

```
superman graphify install     one-time, installs the indexer for you
superman graphify build       index this project
```

(`superman init` does both automatically.)

Then it resolves your description through real call and import edges:

```
superman graphify query "who checks whether a login is still valid"

  login                app/api/routes/auth.py:3
  verify_access_token  app/core/security.py:8
  me                   app/api/routes/auth.py:6
```

Not one of those words appears in either filename. Measured on a test project,
the same request picked `auth.py` + `security.py` with Graphify, versus a cache
file and one partial match without it.

The graph also tells the guide how the files connect, so a plan that changes a
signature includes the callers instead of leaving a broken build.

Entirely local - code extraction is tree-sitter AST with no API calls.
Keep it fresh with `graphify hook install` (rebuilds on every commit).

**Optional.** Without it superman falls back to its own smaller index:

## Knowing what a change breaks

```
superman graph build
superman graph impact app/core/security.py
```

```
changing app/core/security.py affects 3 file(s):

  app/api/routes/auth.py          uses create_access_token, verify_access_token
  app/api/routes/devices.py       uses verify_access_token
  app/services/mesh_service.py    uses verify_access_token
```

This is the difference between keyword search and a call graph. Searching for
a name finds files that MENTION it; this finds files that DEPEND on it - and
those are the ones that break.

The index is built automatically and included in the guide's prompt, so when
you change a signature the plan covers the callers too instead of leaving a
broken build. It also sharpens file selection, which cuts the guide prompt by
roughly a third.

Entirely local, no services, rebuilt only when a file actually changes.
Works with Python, Go, JS/TS, Java, Kotlin and Rust.

```
superman graph impact verify_access_token    # by symbol, not just by file
```

## With Claude Code in VS Code

One-time, per project:

```
superman init
```

That installs a skill Claude Code picks up automatically. From then on you just
talk to it normally:

```
the token endpoint 500s on expired tokens, plan a fix for superman
```

It reads your code, works out what is wrong, and writes `.ai/plan.json` - a
precise per-file instruction for the workers. Then:

```
superman run
```

Workers carry it out, you approve the diff, your tests run.

To check the work, ask Claude Code:

```
review what superman changed
```

If something is wrong it writes a **corrected plan**, not just an opinion - so
you run `superman run` again and the loop continues until it is right.

Claude Code does the thinking; the cheap workers do the typing. No guide API
cost at all, since Claude Code is already part of your subscription.

## You can be the guide

The cheapest mode: no guide API at all. You already know what needs changing,
so say it.

```
superman tell --file app/core/security.py \
    "wrap the jwt.decode call in try/except and raise HTTPException(401)" \
    --must "HTTPException,except JWTError"
```

The workers write it, the diff is shown, your tests run. `--must` is optional
but worth giving - it is how superman verifies the result actually did what you
asked, and it is what the competition scores against.

Use this when you know the file. Use `superman do` when you want something else
to work out which files are involved.

## Three modes

**You as guide** - `superman tell`. No guide API, no pasting. Cheapest.

**Manual** - no API key. You paste one prompt into Claude Code and paste its
reply back. Costs nothing beyond a subscription you already have.

**Automated** - add an API key and `superman do "task"` runs the whole loop with
no pasting. Gemini gives free API keys at
[aistudio.google.com](https://aistudio.google.com) - no credit card:

```
superman providers key gemini AIza...
superman providers models gemini          # model names change - ask, do not guess
superman providers use gemini <model-id>
superman check
```

Then:

```
superman do "add retry with backoff to the webhook handler"
```

That sets the key on both Gemini entries (Pro and Flash). The free tier gives
Pro only ~50 requests a day, so when it runs out superman falls through to Flash
automatically and keeps working. Same for any other provider you add - list
several keys and it moves down the list on a 401, 402 or 429, mid-task.

**Do NOT enable billing on that Google project.** Enabling billing deletes the
free tier and every call bills from the first token.

---

## Setup

### 1. Install Ollama and a model

https://ollama.com/download then:

```
ollama pull qwen2.5-coder:3b
```

**Pick by FREE memory, not total.** `wmic OS get FreePhysicalMemory` (divide by
1,000,000 for GB). A model larger than your free RAM makes Windows swap to disk
and the machine becomes unusable.

| Free RAM | Model | Size |
|---|---|---|
| 4 GB+ | `qwen2.5-coder:3b` | 1.9 GB |
| 8 GB+ | `qwen2.5-coder:7b` | 4.7 GB |
| 22 GB+ | `qwen3-coder:30b` | 18 GB - best, MoE, ~3B active per token |

**Avoid reasoning models** (qwen3, deepseek-r1, qwq). They write a long
thinking block before every answer - measured at 299 generated tokens to reply
"Hello!" - which on CPU wastes a minute per edit. Your main AI already did the
thinking. `superman check` warns if one is configured.

Speed on CPU is memory BANDWIDTH. One RAM stick means single channel, roughly
half speed. A second matching stick is the cheapest real upgrade there is.

### 2. Install superman

Copy `dist\superman.exe` to `C:\tools\superman\` and add it to PATH:

```powershell
$p = [Environment]::GetEnvironmentVariable("Path","User")
[Environment]::SetEnvironmentVariable("Path", "$p;C:\tools\superman", "User")
```

New terminal, then:

```
superman check
superman check
```

Twice - the first run is a cold model load. The second shows real speed.

### Build from source

Requires Go 1.22+, no other dependencies:

```
git clone <this repo>
cd superman
go build -o dist/superman.exe ./cmd/
```

Run the test suite with `go test ./...` (see [CONTRIBUTING.md](CONTRIBUTING.md)
for more on the project's conventions).

### VS Code extension

`vscode/` is a small companion extension: `superman: Do something in this
project` (default keybinding `Ctrl+Alt+A`) sends a task to a running
`superman app` instance, and `superman: Open the app` opens its web UI. It
talks to the local engine over HTTP (`superman.engineUrl`, default
`http://localhost:7717`) - start the engine first with `superman app`, then
build the extension:

```
cd vscode
npm install
npm run compile
```

Load it in VS Code via `Run Extension` (F5) from that folder, or package it
with `vsce package` for a local `.vsix` install.

---

## Daily use

```
cd C:\your\project

superman plan --file app/services/webhook.py "add retry with exponential backoff, 3 attempts"
```

Paste the prompt into Claude Code. Save its JSON reply to `.ai\plan.json`. Then:

```
superman run
```

You will see the local model working, the diff, and an approval prompt. Nothing
is written until you say yes. Then your tests run; if this change broke
something, the local model fixes it for free, up to 3 attempts.

Wrong? `superman undo`

### If the guide needs more context

If its reply is `{"need_files": [...]}` instead of a plan:

```
superman more
```

Adds those files and copies the updated prompt back. This is what makes
multi-file changes work without you naming files - the prompt always contains
your complete file list, so it can ask for anything.

### When the local model cannot manage it

It escalates on its own. If the local model fails after 3 attempts on a file,
superman hands that one file to your main AI and carries on - you are never left
with a half-finished task. It costs a few thousand tokens, but only for the
files that actually needed it.

If no API key is configured there is nothing to escalate to, so it tells you to
add one (`superman providers key groq <KEY>`, free) or to use `superman edit`.

### Doing it manually

Complex changes, or repeated failures - let your AI write the edits directly:

```
superman edit --file app/core/security.py "..."
superman edit --apply
```

Costs more tokens. It is the fallback, not the default.

---

## Documents

```
superman analyse "C:\docs\Q3-roadmap.pptx"
```

A spec, deck or requirements doc compared against your project: what exists,
the gap, effort and ordering, **what will not work as described**, risks, and
questions to take back. Reads pptx, docx, xlsx, txt, md including speaker notes.

This one uses your main AI, deliberately. Judging whether "just add a tenant_id
column, 2 weeks" is realistic is reasoning - a 3B model will agree with whatever
the deck says.

---

## Adding a provider

Anything with an OpenAI-compatible endpoint works - DeepSeek, Together,
Fireworks, xAI, Perplexity, a self-hosted LiteLLM, another Ollama box. Look for
"OpenAI compatible" in their docs and use that base URL.

```
superman providers add deepseek https://api.deepseek.com/v1 deepseek-chat sk-... 75
superman providers models deepseek
superman check
```

The last number is priority - higher is tried first. Providers are attempted
in priority order and it falls through to the next on a dead key, an exhausted
quota, or a 503, mid-task. So listing several free accounts means you rarely
notice a limit.

```
superman providers remove deepseek
```

---

## Tuning

`superman.json` sits next to the exe.

| Setting | Default | |
|---|---|---|
| `worker_model` | `qwen2.5-coder:3b` | |
| `keep_alive` | `0` | Unloads after each task. `"10m"` is faster but holds the RAM |
| `num_threads` | auto | Physical cores minus one, so the machine stays usable |
| `num_batch` | 2048 | Prompt tokens per pass. Higher = faster reading |
| `max_local_retries` | 3 | Fix attempts before giving up |
| `timeout_minutes` | 20 | |

`superman bench` splits your time into model loading, reading the prompt, and
writing the answer, so you tune the one that is actually costing you.

---

## Commands

```
superman plan "<task>"       Get a plan prompt for your AI
superman more                Guide asked for more files
superman run                 Local model does the work
superman review              Have your AI check the work
superman undo                Roll back

superman edit --file f "..." Fallback: your AI writes the edits
superman edit --apply        Apply them safely

superman analyse <file>      Spec/deck vs your project
superman check               Diagnostics
superman bench               Speed breakdown
superman stop                Free RAM held by the model
```

Everything superman writes lives in `.ai/` in your project. Add it to `.gitignore`.

No Python, no Node, no dependencies. One binary.

---

## Security

`superman.json` stores your API keys in plaintext next to the binary. It is
gitignored by default and must never be committed. See
[SECURITY.md](SECURITY.md) for the full policy and what to do if a key leaks.
