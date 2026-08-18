# Engineering standards

Loaded into every superman task. You never need to restate these.

## Non-negotiable

- **Non-blocking.** If a function is async, everything doing I/O inside it must
  be async. `time.sleep` -> `asyncio.sleep`. `requests` -> `httpx.AsyncClient`.
  A sync database driver in an async handler stalls every concurrent request on
  the process. CPU-bound work goes to a thread or process pool, never inline.
- **Parallel where possible.** Independent awaits run under `asyncio.gather`,
  not one after another.
- **No I/O in loops.** No query, request, or file read inside a loop. Batch it,
  join it, or fetch once outside. N+1 is the most common real defect there is.
- **Resource aware.** Anything opened is closed via a context manager or
  `finally`. Streams stay streams - never read a whole upload or response into
  memory. Compile regexes, build clients and open connections once at module
  level, not per call.
- **Bounded.** Every network call has a timeout. Every query has a limit. Every
  retry loop has a cap. Unbounded means it hangs in production eventually.
- **Fails loudly.** Catch the specific exception type. Never a bare `except`,
  never swallow one, never return `None` to signal an error the caller will
  dereference. Error messages say what failed - and never leak internals,
  stack contents, or secrets to an API caller.
- **Transactional integrity.** Every transaction commits or rolls back on every
  path, including the error path.

## Logging

- Structured, with context: the id, the operation, the outcome.
- At the boundary and on failure. Not every line.
- ERROR is actionable. WARNING is suspicious. INFO is a business event.
  DEBUG is for developers.
- Never log a token, key, password, or personal data.
- Use the logger already configured in this project. Never `print`.

## Code quality

- Names say what the thing is or does: `expired_token_count`, not `n`.
  Functions are verbs. Booleans read as assertions: `is_expired`.
- Type hints and a docstring on anything new that is public.
- Deep nesting inverts into early returns.
- No dead code, no commented-out blocks, no TODO left behind.
- No new dependency unless explicitly asked for.
- Match the conventions already in the file. Consistency beats preference.

## Scope

Fix bad logic in the code you are touching - that is the job, not scope creep.
Do not rewrite unrelated code elsewhere in the file.
