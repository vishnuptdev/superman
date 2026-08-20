# Benchmark results: routed vs. direct

`superman bench-compare` runs the same small set of real coding tasks two
ways against a disposable sample repo: **routed** (guide plans, a local
Ollama worker writes, build/test verifies) and **direct** (a single call
asking the guide model to write the whole file itself, no routing). It logs
tokens, estimated cost, wall-clock latency, escalation events, and pass/fail
against `go build`/`go vet`/`go test` for both, using the outcome categories
`worker_ok` / `escalation_ok` / `escalation_declined` / `escalation_failed` /
`guide_call_failed` / `harness_error` so a routed failure caused by the
worker is never conflated with one caused by escalation policy or the
harness itself. `-escalate auto-yes|auto-no|interactive` controls what
happens when the worker exhausts its attempts.

## Summary

| Run | Guide | Worker | Routed cost | Direct cost | Ratio | Routed pass rate |
|---|---|---|---|---|---|---|
| 1 | `gpt-oss-120b` (free) | `qwen2.5-coder:7b` | $0.0564 | $0.0303 | 1.9x | 4/7 |
| 2¹ | `deepseek-v4-pro` (paid, cheap) | `qwen2.5-coder:1.5b` | $0.0841 | $0.0017 | 49x | 0/7 |
| 3 | `claude-opus-5` (paid, frontier) | `qwen2.5-coder:7b` | $0.1007 | $0.0370 | 2.72x | 7/7 |
| 4² | `claude-opus-5` (paid, frontier) | `qwen2.5-coder:7b` | $0.0765 | $0.0369 | 2.07x | 7/7 |

¹ Run 2 changes both guide and worker at once (forced by host RAM limits) -
not a controlled comparison, included for completeness only.
² Run 4 reruns Run 3's exact configuration after a cost-optimization pass
(ranked repo map + conditional verify). See [Run 4](#run-4---same-configuration-as-run-3-after-a-cost-optimization-pass).

**Direct was cheaper than routed in every configuration tested, including
after a real cost-optimization pass that cut routed's cost 24%.** The full
per-task numbers, what was found and fixed while getting these runs to work,
and what the data suggests would actually close the gap, are below.

---

## Four runs, same 7 tasks each

### Run 1 - cheap guide, mid-size worker

**Measured 2026-08-18** - guide: Groq `openai/gpt-oss-120b` (free tier).
Worker: local Ollama `qwen2.5-coder:7b`, CPU inference, `keep_alive: 0`.

| Task | Path | Pass | Outcome | In tok | Out tok | Cost | Latency |
|---|---|---|---|---|---|---|---|
| add-function | routed | FAIL | worker failed, no escalation offered | 541 | 271 | $0.0057 | 402.1s |
| add-function | direct | PASS | worker_ok | 310 | 244 | $0.0046 | 36.5s |
| fix-off-by-one-bug | routed | PASS | worker_ok | 1109 | 439 | $0.0099 | 118.3s |
| fix-off-by-one-bug | direct | PASS | worker_ok | 316 | 364 | $0.0064 | 19.8s |
| add-nil-check | routed | FAIL | worker failed, no escalation offered | 761 | 199 | $0.0053 | 492.7s |
| add-nil-check | direct | PASS | worker_ok | 314 | 253 | $0.0047 | 39.8s |
| add-test | routed | PASS | worker_ok | 927 | 632 | $0.0123 | 207.3s |
| add-test | direct | PASS | worker_ok | 240 | 312 | $0.0054 | 33.1s |
| rename-error-message | routed | PASS | worker_ok | 947 | 372 | $0.0084 | 158.9s |
| rename-error-message | direct | PASS | worker_ok | 246 | 194 | $0.0036 | 23.9s |
| add-struct-field | routed | PASS | worker_ok | 871 | 465 | $0.0096 | 150.7s |
| add-struct-field | direct | PASS | worker_ok | 194 | 98 | $0.0021 | 28.8s |
| wrap-error-context | routed | FAIL¹ | escalation_declined | 619 | 225 | $0.0052 | 182.9s |
| wrap-error-context | direct | PASS | worker_ok | 227 | 186 | $0.0035 | 44.1s |

| Path | Passed | Guide tokens (in+out) | Total cost | Total latency |
|---|---|---|---|---|
| routed | 4/7 | 8,378 | $0.0564 | 1,712.9s (28.5 min) |
| direct | 7/7 | 3,498 | $0.0303 | 226.0s (3.8 min) |

¹ This run predates the `-escalate` flag: the harness hit the interactive
"use your main AI instead?" prompt with no stdin to answer it, which
correctly declined and failed the task rather than hanging, but the
escalation itself contributed $0 either way. Re-run with `-escalate auto-no`
reproduces the same outcome deterministically. `add-function`'s failure in
this run has a second, unrelated cause - see the "real findings" note after
Run 3 below.

### Run 2 - paid guide, small worker (forced by RAM constraints)

**Measured 2026-08-19** - guide: DeepSeek `deepseek-v4-pro` (paid, real
per-token cost). Worker: local Ollama `qwen2.5-coder:1.5b`, CPU inference,
`-escalate auto-no`.

The worker model here is **not** the one this run was meant to use.
`qwen3.5:9b` was the original target, but loading it (and separately, even
`qwen2.5-coder:7b` again) pushed this machine's free RAM to under 0.3-1.2GB
mid-task on two separate attempts - the same swap-to-disk freeze risk
`superman check`'s own RAM warning exists to prevent - while other
applications that could not be closed were running. `qwen2.5-coder:1.5b`
(~1GB resident) was the smallest model that ran with stable headroom. **This
means Run 2 changes two variables at once (guide AND worker), not one** -
unlike Run 1 vs. Run 2's guide comparison, the worker-capability comparison
between runs is confounded and should not be read as "1.5b vs 7b."

| Task | Path | Pass | Outcome | In tok | Out tok | Cost | Latency |
|---|---|---|---|---|---|---|---|
| add-function | routed | FAIL | escalation_declined | 1280 | 915 | $0.0176 | 148.9s |
| add-function | direct | PASS | worker_ok | 330 | 245 | $0.0002 | 17.1s |
| fix-off-by-one-bug | routed | FAIL | escalation_declined | 796 | 231 | $0.0059 | 58.7s |
| fix-off-by-one-bug | direct | PASS | worker_ok | 336 | 187 | $0.0002 | 11.8s |
| add-nil-check | routed | FAIL | escalation_declined | 792 | 354 | $0.0077 | 96.6s |
| add-nil-check | direct | PASS | worker_ok | 334 | 339 | $0.0002 | 14.6s |
| add-test | routed | FAIL | escalation_declined | 1211 | 1843 | $0.0313 | 100.6s |
| add-test | direct | PASS | worker_ok | 254 | 283 | $0.0002 | 13.2s |
| rename-error-message | routed | FAIL | escalation_declined | 637 | 261 | $0.0058 | 26.9s |
| rename-error-message | direct | PASS | worker_ok | 262 | 243 | $0.0002 | 17.1s |
| add-struct-field | routed | FAIL | escalation_declined | 591 | 385 | $0.0075 | 21.3s |
| add-struct-field | direct | PASS | worker_ok | 208 | 1282 | $0.0006 | 30.4s |
| wrap-error-context | routed | FAIL | escalation_declined | 646 | 426 | $0.0083 | 23.9s |
| wrap-error-context | direct | PASS | worker_ok | 243 | 202 | $0.0002 | 12.3s |

Every routed task offered escalation (worker exhausted its attempts) and
every escalation was declined per `-escalate auto-no`, so
`escalation_in_tokens`/`escalation_out_tokens`/`escalation_cost_usd` are
exactly 0 for all 7 - the declined path never called the guide a third time,
confirmed in the raw CSVs (`r1-deepseek.csv` through `r7-deepseek.csv`).

| Path | Passed | Guide tokens (in+out) | Total cost | Total latency |
|---|---|---|---|---|
| routed | 0/7 | 10,368 | $0.0841 | 476.98s (8.0 min) |
| direct | 7/7 | 4,748 | $0.0017 | 116.52s (1.9 min) |

### Run 3 - premium guide, worker held constant with Run 1

**Measured 2026-08-19** - guide: Anthropic `claude-opus-5` (frontier
pricing, $5/$25 per M input/output tokens - the condition Run 1 and Run 2
could not test). Worker: local Ollama `qwen2.5-coder:7b`, the same worker
as Run 1, `-escalate auto-yes`. This is the configuration the tool was
designed for and had not been benchmarked before this run.

Two real bugs surfaced and were fixed before this run could complete
cleanly - see "Real findings from getting this run to work" below. With
both fixed, every one of the 7 tasks passed on both paths:

| Task | Path | Pass | Outcome | In tok | Out tok | Escalation | Cost | Latency |
|---|---|---|---|---|---|---|---|---|
| add-function | routed | PASS | worker_ok | 1,476 | 735 | no | $0.0155 | 114.9s |
| add-function | direct | PASS | worker_ok | 371 | 232 | - | $0.0077 | 13.8s |
| fix-off-by-one-bug | routed | PASS | worker_ok | 1,510 | 610 | no | $0.0137 | 161.6s |
| fix-off-by-one-bug | direct | PASS | worker_ok | 389 | 186 | - | $0.0066 | 11.0s |
| add-nil-check | routed | PASS | escalation_ok | 2,548 | 414 | offered+taken | $0.0139 | 237.1s |
| add-nil-check | direct | PASS | worker_ok | 380 | 207 | - | $0.0071 | 16.5s |
| add-test | routed | PASS | escalation_ok | 2,456 | 556 | offered+taken | $0.0157 | 156.8s |
| add-test | direct | PASS | worker_ok | 268 | 150 | - | $0.0051 | 10.0s |
| rename-error-message | routed | PASS | worker_ok | 1,235 | 532 | no | $0.0117 | 91.7s |
| rename-error-message | direct | PASS | worker_ok | 280 | 100 | - | $0.0039 | 11.2s |
| add-struct-field | routed | PASS | escalation_ok | 2,095 | 403 | offered+taken | $0.0123 | 92.0s |
| add-struct-field | direct | PASS | worker_ok | 196 | 42 | - | $0.0020 | 8.6s |
| wrap-error-context | routed | PASS | escalation_ok | 2,360 | 723 | offered+taken | $0.0179 | 163.1s |
| wrap-error-context | direct | PASS | worker_ok | 266 | 130 | - | $0.0046 | 10.3s |

The worker needed escalation on 4 of 7 tasks (`add-nil-check`, `add-test`,
`add-struct-field`, `wrap-error-context`) - every escalation succeeded
(`escalation_ok`), and each carries its own isolated cost, never blended
into the plan/verify total: `add-nil-check` +1,095/+51 tok (+$0.0040),
`add-test` +963/+95 tok (+$0.0043), `add-struct-field` +833/+41 tok
(+$0.0031), `wrap-error-context` +1,010/+145 tok (+$0.0052) - $0.0166 of
the routed total came from escalation alone.

| Path | Passed | Guide tokens (in+out) | Total cost | Total latency |
|---|---|---|---|---|
| routed | 7/7 | 17,653 | $0.1007 | 1,017.1s (17.0 min) |
| direct | 7/7 | 3,197 | $0.0370 | 81.4s (1.4 min) |

Even with every task succeeding, a premium guide, and the worker held
constant with Run 1, routed cost 2.72x what direct cost and took 12.5x as
long. This is the cleanest of the three original comparisons - guide is the
only variable that changed relative to Run 1 - and it is also the one where
routing lost by the widest cost margin in dollar terms, because Opus's
per-token price makes both the extra plan/verify round-trip *and* every
escalation expensive in a way a free or cheap guide never was.

**Real findings from getting this run to work** (bugs found and fixed
during this benchmarking effort, not part of the routing result itself):

- **JSON output-contract compliance.** Two tasks (`add-function`, `add-test`)
  originally failed because Claude Opus 5 sometimes ignored the "reply with
  JSON only" instruction and answered in prose instead - confirmed by
  extracting the exact failing prompt and replaying it directly against the
  API. `extractJSON` alone cannot recover an answer that never contains a
  real JSON object anywhere. The fix, `AskGuideJSON` in `cmd/providers.go`,
  is deliberately **provider-agnostic**: it detects an invalid reply and
  retries once with a corrective prompt ("your previous reply was not valid
  JSON, reply again with ONLY the JSON object"), the same self-correction
  pattern the worker retry loop already used - not an Anthropic-specific
  workaround. (Anthropic's OpenAI-compatible endpoint was also confirmed,
  by direct API test, not to support assistant-message prefill at all - a
  400 on both `claude-opus-5` and `claude-sonnet-5` - so prefill was never
  a viable fix here regardless.)
- **Candidate-file selection.** `add-function`'s instruction ("...after the
  existing **Add** function") named a real symbol whose lowercase form
  ("add") is filtered as an instruction-verb stop word - stripping it left
  `GrepScored` with no term that matched anything in the target file, so the
  guide received an empty file listing and no content to work from.
  `extractTerms` now keeps a capitalized word even when its lowercase form
  is a stop word, and `GrepScored` no longer lets near-zero-weight noise
  terms (which round to a zero contribution) inflate the candidate count
  past the single-match threshold that would otherwise surface the real
  file. Both fixes are unit-tested (`cmd/guide_json_test.go`,
  `cmd/extract_terms_test.go`, `cmd/repo_grep_test.go`) and this run is
  their first end-to-end confirmation: `add-function` and `add-test` both
  now pass cleanly. The earlier prose-failure results for these two tasks
  in Run 1 and Run 2 are **superseded** by this run, not additional data
  points against routing - they were caused by these bugs, not by the guide
  or the routing design.

### Run 4 - same configuration as Run 3, after a cost-optimization pass

**Measured 2026-08-20** - same guide (`claude-opus-5`) and worker
(`qwen2.5-coder:7b`) as Run 3, `-escalate auto-yes`. Run 3 showed routing
losing on cost even in its best-case configuration, and diagnosed why: the
guide is called at least twice per task, the plan prompt was carrying full
or outlined file contents, and every escalation adds a further guide call.
This run targeted the first two causes directly:

- **Ranked, token-budgeted repo map.** `planWithGuide`'s prompt no longer
  includes candidate files' outlines or full text. Instead it builds a
  file-reference graph from the project's own call graph (`cmd/graph.go`,
  extended with `go/ast`-based extraction for Go source, regex fallback for
  everything else), runs PageRank over it (damping 0.85, converge or 20
  iterations) so heavily-referenced files rank higher, then within each
  file ranks symbols by how many distinct files reference that specific
  symbol - aider's repo-map approach (github.com/Aider-AI/aider, MIT),
  reimplemented from its documented algorithm, not linked against. Only
  the definition line of each top-ranked symbol is emitted, cut off at a
  configurable token budget (`repo_map_token_budget` in `superman.json`,
  default 1000) - never file bodies. Implementation: `cmd/repomap.go`.
- **Conditional verify.** `ApplyAndCheck`'s second guide call
  (`verifyWithGuide`, reviewing the diff) now runs only when the project's
  own build/test commands either failed or were not found at all. When
  `DetectVerify` found real commands and they passed cleanly after the
  edit, that is treated as stronger evidence than a guide's opinion on a
  diff, and the second call is skipped. Decision logic is the standalone,
  directly-tested `shouldVerifyWithGuide` in `cmd/engine.go`.

Both changes are zero-dependency: standard library only, no new installs.
Graphify - an optional external Python tool this project used to shell out
to for candidate-file resolution - was removed entirely as part of this
work (`cmd/graphify.go` and every reference to it), since an external,
untested, unconfirmed-in-any-benchmark-run dependency had no place in a
project whose whole design point is zero external dependencies.

| Task | Path | Pass | Outcome | In tok | Out tok | Cost | Latency |
|---|---|---|---|---|---|---|---|
| add-function | routed | PASS | worker_ok | 1,019 | 279 | $0.0072 | 81.7s |
| add-function | direct | PASS | worker_ok | 371 | 232 | $0.0077 | 11.4s |
| fix-off-by-one-bug | routed | PASS | escalation_ok | 2,155 | 404 | $0.0125 | 304.3s |
| fix-off-by-one-bug | direct | PASS | worker_ok | 389 | 186 | $0.0066 | 11.5s |
| add-nil-check | routed | PASS | escalation_ok | 2,157 | 386 | $0.0123 | 234.7s |
| add-nil-check | direct | PASS | worker_ok | 380 | 207 | $0.0071 | 13.8s |
| add-test | routed | PASS | worker_ok | 2,159 | 465 | $0.0135 | 118.4s |
| add-test | direct | PASS | worker_ok | 268 | 150 | $0.0051 | 16.9s |
| rename-error-message | routed | PASS | escalation_ok | 1,738 | 304 | $0.0098 | 124.2s |
| rename-error-message | direct | PASS | worker_ok | 280 | 100 | $0.0039 | 9.4s |
| add-struct-field | routed | PASS | escalation_ok | 1,851 | 244 | $0.0092 | 108.2s |
| add-struct-field | direct | PASS | worker_ok | 196 | 42 | $0.0020 | 10.7s |
| wrap-error-context | routed | PASS | escalation_ok | 1,785 | 446 | $0.0120 | 153.3s |
| wrap-error-context | direct | PASS | worker_ok | 266 | 130 | $0.0046 | 10.0s |

| Path | Passed | Guide tokens (in+out) | Total cost | Total latency |
|---|---|---|---|---|
| routed | 7/7 | 15,392 | $0.0765 | 1,124.8s (18.7 min) |
| direct | 7/7 | 3,197 | $0.0369 | 83.7s (1.4 min) |

Cost dropped 24.0% against the Run 3 baseline ($0.1007 -> $0.0765), guide
token volume dropped 12.8% (17,653 -> 15,392), and the pass rate held at
7/7 - the optimization did not trade reliability for cost. But it also did
not close the gap: routed still cost 2.07x what direct cost on the same
seven tasks ($0.0765 vs. $0.0369), because five of the seven tasks in this
run needed escalation - a full third guide call at Opus pricing - and even
a much smaller plan prompt does not make that third call free. Direct
remained cheaper on every single task in this run, same as Run 3.

**A real bug was found and fixed in the middle of measuring this run, and
it is a finding in its own right, not just a footnote:** the first attempt
at this benchmark showed `add-struct-field` genuinely failing on the
routed path (`worker_ok: pipeline did not complete`, $0.0061, 0/1) where
Run 3's baseline had passed it via escalation. The cause was **not** the
repo map or conditional verify - both sit upstream of it. `ApplyAndCheck`
runs a local, free retry loop (`localFix`) when the project's own
build/test fails after an edit; if that loop exhausted
`max_local_retries` without the checks passing, it called `t.fail()`
directly and gave up. Escalation existed only at the *other* failure
site - the worker failing to produce an edit at all
(`workOnFile`, `cmd/engine.go`) - so a failure discovered only after
verification, however close the fix might have been, was never offered
the same safety net. This is a pre-existing gap in `ApplyAndCheck`
(present since before this optimization work started), exposed by this
benchmark rather than introduced by it.

The fix, `escalateAfterRetriesExhausted` in `cmd/engine.go`, offers
escalation at that second site too, under the same policy
(`-escalate`/`auto_escalate`) as the existing one, before the task is
allowed to fail. Verified two ways: three tests in
`cmd/retry_escalation_test.go` (declined, taken-and-passes, taken-and-
guide-fails, the last two against a real `go build`/`vet`/`test` cycle in
a temp project) and three independent solo re-runs of
`add-struct-field` alone, all `PASS`/`escalation_ok` after the fix
($0.0096, $0.0097, $0.0092) - reproducible recovery, not a one-off. The
numbers in the Run 4 table above are from the run made *after* this fix,
which is why `add-struct-field` shows `escalation_ok`/PASS rather than
the failure that first surfaced it.

## What would close the remaining gap

Run 4's data points at what would actually have to change for routing to
win, rather than just cost less:

- **Escalation is the dominant cost, and it is common, not rare.** 5 of 7
  tasks in Run 4 needed escalation (up from 4 of 7 in Run 3 - within the
  range of normal run-to-run worker variance on a 7b model, not a
  regression caused by the optimization). Each escalation is a full third
  guide call at frontier pricing ($0.0033-$0.0052 per occurrence here) on
  top of the plan call direct never has to make twice. A worker reliable
  enough to rarely escalate would remove most of the remaining gap by
  itself - Run 4's two escalation-free tasks (`add-function`, `add-test`)
  were the two where routed came closest to direct's cost, and
  `add-function` actually beat it ($0.0072 vs. $0.0077).
- **The repo map has room to do more.** Repo-map + conditional-verify cut
  guide *tokens* by 12.8% but *cost* by 24% - the verify-skip is currently
  carrying more of the saving than the smaller plan prompt is, because
  most Run 4 tasks are single-file, which the repo map affects less than
  a real multi-file change would. On a task where the alternative was
  showing the guide several files in full, the repo map's saving should
  be much larger than what these single-file tasks can show.
- **Direct's cost does not scale for free.** Direct's advantage here comes
  from these tasks fitting in one file and one call. A change spanning
  many files makes direct pay for every file's full content on every
  call, while routed's guide-call count stays close to fixed (one plan,
  conditionally one verify, occasionally one escalation) regardless of
  file count - this is the scenario the earlier analysis flagged as
  untested and it still is. A multi-file benchmark task is the next
  measurement that would actually test whether routing can win, not just
  lose by less.

## What controls for what, across the three original runs

| | Run 1 (Groq) | Run 2 (DeepSeek) | Run 3 (Opus) |
|---|---|---|---|
| Guide | `gpt-oss-120b` (free) | `deepseek-v4-pro` (paid, cheap) | `claude-opus-5` (paid, frontier) |
| Worker | `qwen2.5-coder:7b` | `qwen2.5-coder:1.5b` | `qwen2.5-coder:7b` |
| Escalation policy | interactive (see Run 1 footnote) | `auto-no` | `auto-yes` |
| Routed pass rate | 4/7 | 0/7 | **7/7** |
| Routed total cost | $0.0564 | $0.0841 | $0.1007 |
| Direct total cost | $0.0303 | $0.0017 | $0.0370 |
| Routed/direct cost ratio | 1.9x | 49x | **2.72x** |
| Routed/direct latency ratio | 7.6x | 4.1x | **12.5x** |

Run 4 is not in this table: it reruns Run 3's exact configuration after a
code change, so it is a before/after comparison against Run 3 specifically
(see above), not a fourth point of guide/worker variation alongside Runs
1-3.

**Run 1 and Run 3 hold the worker constant (`qwen2.5-coder:7b`) and vary
only the guide** - that pair is the clean comparison. **Run 2 varies both
the guide and the worker at once** (forced down to `qwen2.5-coder:1.5b` by
host RAM limits partway through that session), so it cannot isolate whether
DeepSeek-as-guide or the weaker worker drove its result - it is included
for completeness, not as a controlled data point against the other two.

Across the two controlled runs, giving routing its best possible guide made
the loss worse, not better. Run 3 is the configuration the "guide-token
savings" pitch is actually about - a frontier-priced guide, every task
succeeding, real escalation recoveries counted at their true cost - and it
is also the run with the largest absolute cost gap (routed $0.1007 vs.
direct $0.0370) and by far the largest latency gap (12.5x). The mechanism
is straightforward: Opus's per-token price multiplies every part of the
routed path that a cheap guide made nearly free - the second (verify) call,
and every escalation. Four of Run 3's seven tasks needed escalation, and
each one added a full third guide call at frontier pricing
($0.0031-$0.0052 apiece) on top of the plan and verify calls direct never
pays at all. Direct's per-task guide call, even at Opus pricing, stayed
cheaper than routed's plan+verify+escalation total on every single task in
this run - not just on average.

## Conclusion

The thesis - that routing a capable guide's plan to a local worker saves
guide-API cost - did not hold in what this project considers its own
intended configuration: a real premium guide, a real local worker,
escalation enabled so the safety net actually engages, every task
completing successfully. Direct was cheaper and faster in every one of the
four runs, including Run 4, which specifically targeted and reduced
routing's cost (24% down from the Run 3 baseline) without closing the gap
(routed still cost 2.07x direct's total).

Seven tasks per run, on one small sample project, is not enough to rule out
some other configuration winning. The remaining candidate this project has
not tested is a much larger multi-file change, where direct's per-file cost
scales linearly while routed's guide-call count stays near-fixed - see
[What would close the remaining gap](#what-would-close-the-remaining-gap)
above. Until that is measured, the honest statement is that the
configuration this benchmark was built to validate does not show the
savings the original pitch describes, even after a real, measured attempt
to close the gap.

Run it yourself: `superman providers key <name> <KEY>` then
`superman bench-compare -guide <name> -worker-model <ollama-model>
-escalate auto-yes`. Add `-out results.csv` to save the raw numbers, or
`-only <task-name>` to isolate one task (recommended on memory-constrained
machines - each task's local worker call can hold several GB while it runs;
run `superman stop` between tasks to release it).
