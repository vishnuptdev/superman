# superman

Your main AI writes a short instruction; a local or cheap model does the typing.

A guide model (your main AI - Claude Code, or a configured API) plans the
change: it reads your project and writes a precise per-file instruction,
usually a few hundred tokens. A worker model (local, via Ollama, or a
cheap/free API) carries out that instruction file by file. Your own
build/test commands then verify the result, and the local worker fixes any
failures it caused, for free, before anything is shown to you for approval.

**Measured cost result: routing was more expensive than just asking a
capable guide model to make the edit itself, in every configuration
tested.** A cost-optimization pass (a ranked, token-budgeted repo map
instead of full file contents in the plan prompt, plus skipping the guide's
second call when the project's own tests already passed) cut routed cost by
24% without closing the gap - routing still cost about twice what a single
direct call cost, on the same seven tasks. Full numbers, per-task
breakdowns, and what the data suggests would actually close the gap are in
[RESULTS.md](RESULTS.md).

| Run | Guide | Worker | Routed cost | Direct cost | Ratio | Pass rate |
|---|---|---|---|---|---|---|
| 1 | `gpt-oss-120b` (free) | `qwen2.5-coder:7b` | $0.0564 | $0.0303 | 1.9x | 4/7 |
| 2 | `deepseek-v4-pro` | `qwen2.5-coder:1.5b` | $0.0841 | $0.0017 | 49x | 0/7 |
| 3 | `claude-opus-5` | `qwen2.5-coder:7b` | $0.1007 | $0.0370 | 2.72x | 7/7 |
| 4 (after optimization) | `claude-opus-5` | `qwen2.5-coder:7b` | $0.0765 | $0.0369 | 2.07x | 7/7 |

Despite that, the tool is still useful for the workflow shape - two short
prompts per task instead of a full code-writing conversation, and you stay
out of the file-reading/typing loop - which is why it exists regardless of
the token-cost result above. Run the benchmark yourself with
`superman bench-compare` before deciding whether that tradeoff is worth it
for your setup.

```
superman plan --file app/core/security.py "wrap jwt.decode in try/except and raise HTTPException(401)"
   -> prompt copied to your clipboard (~500 tokens)
   -> paste into Claude Code, save its JSON reply to .ai/plan.json

superman run
   -> LOCAL MODEL writes the edit          (free)
   -> you review the diff and approve
   -> your build and tests run             (free)
   -> local model fixes failures           (free)
```

---

## Architecture

The guide is called **exactly twice** per task by default: once to plan,
once to check the result (the second call is skipped when your own
build/test already confirmed the change, see below). The worker is called
as many times as it needs to actually write the code.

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
  +-----------+   4. check (guide call #2, conditional)
  |   GUIDE   |   only runs if your own build/test failed or
  | (capable) |   was not found; reviews the DIFF, not full files
  +-----------+
        |
        v
     you approve, it's written
```

Source: `Run()` in `cmd/engine.go` is the orchestrator. `planWithGuide()`
makes guide call #1, using a ranked repo map (`cmd/repomap.go`) instead of
full file contents to describe the project cheaply; `workOnFile()` drives
the worker loop (retrying with corrective feedback on invalid output, up to
`local_tries`, escalating to the guide if the worker cannot manage a file at
all); `ApplyAndCheck()` writes the approved diff, runs `DetectVerify()`'s
build/test commands, retries local fixes, escalates to the guide if those
retries are exhausted, and calls `verifyWithGuide()` for guide call #2 only
when `shouldVerifyWithGuide()` decides it is needed. Multiple workers can
compete on the same edit (`cmd/compete.go`) - each attempts it, objective
scoring (does it compile, does it satisfy the required strings, is the diff
minimal) picks a winner for free, and only a close tie escalates to a cheap
cross-review or (rarely) another guide call.

## Finding the right files, and what a change breaks

Most tasks do not name a file. "Add rate limiting to the API", "the token
endpoint 500s on expired tokens" - keyword matching is close to useless on
these, because the words do not appear in a filename. superman resolves
candidates through its own built-in index instead: a symbol and call graph
(AST-based for Go, regex-based for everything else), entirely local, no
services, rebuilt only when a file actually changes. It works with Python,
Go, JS/TS, Java, Kotlin and Rust.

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

```
superman graph impact verify_access_token    # by symbol, not just by file
```

This is the difference between keyword search and a call graph. Searching
for a name finds files that MENTION it; this finds files that DEPEND on
it - and those are the ones that break. The index is built automatically
and its top-ranked symbols (by PageRank over this graph) are included in
the guide's plan prompt, so when you change a signature the plan covers the
callers too instead of leaving a broken build - see
[RESULTS.md](RESULTS.md) for what that costs in guide tokens.

## With Claude Code

One-time, per project:

```
superman init
```

That installs a skill Claude Code picks up automatically
(`.claude/skills/superman-plan/`). From then on you just talk to it
normally:

```
the token endpoint 500s on expired tokens, plan a fix for superman
```

It reads your code, works out what is wrong, and writes `.ai/plan.json` - a
precise per-file instruction for the workers. Then:

```
superman run
```

Workers carry it out, you approve the diff, your tests run. To check the
work, ask Claude Code:

```
review what superman changed
```

If something is wrong it writes a corrected plan, not just an opinion - so
you run `superman run` again and the loop continues until it is right.
Claude Code does the thinking and the review; the cheap workers do the
typing - **in this mode there is no separate guide API cost**, since Claude
Code is already part of your subscription.

## You can be the guide

No guide API at all: you already know what needs changing, so say it.

```
superman tell --file app/core/security.py \
    "wrap the jwt.decode call in try/except and raise HTTPException(401)" \
    --must "HTTPException,except JWTError"
```

The workers write it, the diff is shown, your tests run. `--must` is
optional but worth giving - it is how superman verifies the result actually
did what you asked, and it is what worker competition scores against. Use
this when you know the file. Use `superman do` when you want something else
to work out which files are involved.

## Three modes

**You as guide** - `superman tell`. No guide API, no pasting.

**Manual** - no API key. You paste one prompt into Claude Code (or any chat
AI) and paste its reply back. Costs nothing beyond a subscription you
already have.

**Automated** - add an API key and `superman do "task"` runs the whole loop
with no pasting. Gemini gives free API keys at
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

That sets the key on both Gemini entries (Pro and Flash). The free tier
gives Pro only ~50 requests a day, so when it runs out superman falls
through to Flash automatically and keeps working. Same for any other
provider you add - list several keys and it moves down the list on a 401,
402 or 429, mid-task.

**Do NOT enable billing on that Google project.** Enabling billing deletes
the free tier and every call bills from the first token.

---

## Setup

### 1. Install Ollama and a model

https://ollama.com/download then:

```
ollama pull qwen2.5-coder:3b
```

**Pick by FREE memory, not total.** Run `superman check` once installed -
it reports free RAM and warns before a model would exceed it. (Or check
directly: `free -h` on Linux, Activity Monitor on macOS, Task Manager or
`wmic OS get FreePhysicalMemory` on Windows - divide bytes/KB as
appropriate for GB.) A model larger than your free RAM makes the OS swap to
disk and the machine becomes unusable.

| Free RAM | Model | Size |
|---|---|---|
| 4 GB+ | `qwen2.5-coder:3b` | 1.9 GB |
| 8 GB+ | `qwen2.5-coder:7b` | 4.7 GB |
| 22 GB+ | `qwen3-coder:30b` | 18 GB - best, MoE, ~3B active per token |

**Avoid reasoning models** (qwen3, deepseek-r1, qwq). They write a long
thinking block before every answer - measured at 299 generated tokens to
reply "Hello!" - which on CPU wastes a minute per edit. Your main AI
already did the thinking. `superman check` warns if one is configured.

Speed on CPU is memory BANDWIDTH. One RAM stick means single channel,
roughly half speed. A second matching stick is the cheapest real upgrade
there is.

### 2. Install superman

Requires Go 1.22+, no other dependencies - the project is a single package,
standard library only:

```
git clone <this repo>
cd superman
go build -o dist/superman ./cmd/          # dist/superman.exe on Windows
```

Put the resulting binary on your `PATH`:

```
# macOS / Linux
sudo mv dist/superman /usr/local/bin/

# Windows (PowerShell)
Copy-Item dist\superman.exe C:\tools\superman\
$p = [Environment]::GetEnvironmentVariable("Path","User")
[Environment]::SetEnvironmentVariable("Path", "$p;C:\tools\superman", "User")
```

Prebuilt binaries for common platforms are also published under
[GitHub Releases](../../releases), when available, as an alternative to
building from source.

New terminal, then:

```
superman check
superman check
```

Twice - the first run is a cold model load. The second shows real speed.
Run the test suite with `go test ./...` (see
[CONTRIBUTING.md](CONTRIBUTING.md) for more on the project's conventions).

---

## Daily use

```
cd /path/to/your/project

superman plan --file app/services/webhook.py "add retry with exponential backoff, 3 attempts"
```

Paste the prompt into Claude Code (or any chat AI). Save its JSON reply to
`.ai/plan.json`. Then:

```
superman run
```

You will see the local model working, the diff, and an approval prompt.
Nothing is written until you say yes. Then your tests run; if this change
broke something, the local model fixes it for free, up to 3 attempts.

Wrong? `superman undo`

### If the guide needs more context

If its reply is `{"need_files": [...]}` instead of a plan:

```
superman more
```

Adds those files and copies the updated prompt back. This is what makes
multi-file changes work without you naming files - the prompt always
contains your complete file list, so it can ask for anything.

### When the local model cannot manage it

It escalates on its own, at two points: if the local model fails after 3
attempts to write a file, and separately if your own build/test still
fails after 3 free local-fix attempts. Either way, superman hands the
problem to your main AI rather than leaving you with a half-finished or
silently-failed task. It costs a few thousand tokens, but only for the
files that actually needed it.

If no API key is configured there is nothing to escalate to, so it tells
you to add one (`superman providers key groq <KEY>`, free) or to use
`superman edit`.

### Doing it manually

Complex changes, or repeated failures - let your AI write the edits
directly:

```
superman edit --file app/core/security.py "..."
superman edit --apply
```

Costs more tokens. It is the fallback, not the default.

---

## Documents

```
superman analyse /path/to/Q3-roadmap.pptx
```

A spec, deck or requirements doc compared against your project: what
exists, the gap, effort and ordering, what will not work as described,
risks, and questions to take back. Reads pptx, docx, xlsx, txt, md
including speaker notes.

This one uses your main AI, deliberately. Judging whether "just add a
tenant_id column, 2 weeks" is realistic is reasoning - a 3B model will
agree with whatever the deck says.

---

## Adding a provider

Anything with an OpenAI-compatible endpoint works - DeepSeek, Together,
Fireworks, xAI, Perplexity, a self-hosted LiteLLM, another Ollama box. Look
for "OpenAI compatible" in their docs and use that base URL.

```
superman providers add deepseek https://api.deepseek.com/v1 deepseek-chat sk-... 75
superman providers models deepseek
superman check
```

The last number is priority - higher is tried first. Providers are
attempted in priority order and it falls through to the next on a dead
key, an exhausted quota, or a 503, mid-task. So listing several free
accounts means you rarely notice a limit.

```
superman providers remove deepseek
```

---

## Tuning

`superman.json` sits next to the binary.

| Setting | Default | |
|---|---|---|
| `worker_model` | `qwen2.5-coder:3b` | |
| `repo_map_token_budget` | `1000` | Cap on the ranked repo map in the plan prompt |
| `keep_alive` | `0` | Unloads after each task. `"10m"` is faster but holds the RAM |
| `num_threads` | auto | Physical cores minus one, so the machine stays usable |
| `num_batch` | 2048 | Prompt tokens per pass. Higher = faster reading |
| `max_local_retries` | 3 | Fix attempts before giving up |
| `timeout_minutes` | 20 | |

`superman bench` splits your time into model loading, reading the prompt,
and writing the answer, so you tune the one that is actually costing you.

---

## Commands

```
CLAUDE CODE AS THE GUIDE
superman init                 Install the planning skill in this project
superman run                  Workers carry out its plan

YOU ARE THE GUIDE
superman tell --file f "..."  You say what to do, the workers write it

MANUAL MODE
superman plan "<task>"        Prompt for your AI, save its reply to .ai/plan.json
superman plan --file f "..."  ...when you already know the file
superman more                 If your AI asked to see more files
superman review               Have your AI check the work

AUTOMATED MODE
superman do "<task>"          Whole loop in one command, no pasting
superman app                  Same, in a browser window

MAIN AI ACCOUNTS
superman providers            List all, with free signup links
superman providers add <name> <url> <model> [key] [priority]
superman providers remove <name>
superman providers key <name> <KEY>       Set a key and enable it
superman providers models <name>          What models that key can reach
superman providers use <name> <model>     Switch model
superman providers weight <name> <n>      Priority, higher goes first
superman providers enable/disable <name>

WHEN THE LOCAL MODEL IS NOT ENOUGH
superman edit --file f "..."  Your AI writes the edits instead
superman edit --apply         superman applies them safely

ALWAYS AVAILABLE
superman undo [--all]         Undo the last change, or everything
superman analyse <file>       A spec, deck or requirements doc vs your project
superman graph build          Index this project
superman graph impact <f|sym> What breaks if I change this?
superman about                What this is, and who built it
superman check                Diagnostics
superman bench                Where your local model spends its time
superman bench-compare        Routed vs direct: tokens, cost, latency, pass/fail
superman stop                 Free the RAM the model is holding
superman worker                Show / switch what writes the code
superman workers               Have several workers compete on each edit
superman budget                Monthly spending cap
superman version

COMMON FLAGS
--project <path>   work on a different folder
--file a.py,b.py   name the files instead of letting it search
-y                 skip the approval prompt
--verbose          show the underlying commands
```

Everything superman writes lives in `.ai/` in your project. Add it to
`.gitignore`.

No Python, no Node, no dependencies. One binary.

---

## Security

`superman.json` stores your API keys in plaintext next to the binary. It is
gitignored by default and must never be committed. See
[SECURITY.md](SECURITY.md) for the full policy and what to do if a key
leaks.
