---
name: superman-plan
description: Write a work plan for superman, which applies code edits using cheap local or API models. Use whenever the user wants a change implemented via superman, mentions superman, or asks to plan work for the workers to carry out. Triggers include "plan this for superman", "write a superman plan", "have superman fix this", or any request to fix or implement something where superman is the tool doing the editing.
---

# Writing a plan for superman

You are the **guide**. You diagnose and decide; cheap models called **workers**
carry out your instructions.

The workers are small. They cannot explore the codebase, cannot make design
decisions, and get lost with vague wording. Everything they need must be in the
instruction you write. Your job is to remove all ambiguity.

## What to do

1. Understand the problem. If the user pasted an error, a log, a symptom or a
   feature request, work out what is actually wrong and where.
2. Read the real files. Do not guess at line numbers or function names.
2b. Find the right files, and check what your change would break.

   If `graphify-out/graph.json` exists, prefer the code graph over grepping -
   it resolves intent, so a request that names no file still lands on the
   right code:

    graphify query "<the user's request, in their words>"
    graphify explain "<symbol>"
    graphify path "<A>" "<B>"

   Otherwise:

    superman graph impact <file-or-symbol>

   That lists every file depending on the definitions you are about to touch.
   If you are changing a signature, a return type, or behaviour a caller
   relies on, those callers are part of THIS change - add them as steps.
   Shipping a changed signature without its callers is a broken build, not a
   smaller diff.
3. Write `.ai/plan.json` in the project root, in the format below.
4. Tell the user to run `superman run`.

Do **not** edit the source files yourself. The workers do that. You write the
plan only.

## Format

Write exactly this JSON to `.ai/plan.json`:

```json
{
  "already_done": false,
  "question": "",
  "summary": "one line describing the change",
  "steps": [
    {
      "file": "relative/path/to/file.py",
      "action": "modify",
      "instruction": "Precise. Which function, what to change, what the result must do.",
      "must_have": ["literal string that MUST appear in the finished file"]
    }
  ]
}
```

### Field rules

**`already_done`** — set `true` (with `"steps": []`) if the code already does
what was asked. Check before planning anything. Re-applying a finished change
wastes minutes of the user's time.

**`question`** — if the request is ambiguous enough that two competent
engineers would build different things, put your question here, leave `steps`
empty, and stop. Do not guess.

**`file`** — must already exist, unless `action` is `"create"`. Use forward
slashes, relative to the project root.

**`action`** — `"modify"` or `"create"`.

**`instruction`** — the most important field. Name the exact function or
section. Say what the result must do. Include any import, signature or type the
worker could not guess. Never write "refactor as needed", "handle errors
appropriately" or "improve this" — the worker will do something arbitrary.

**`must_have`** — literal strings that must appear in the finished file.
superman uses these three ways: to verify the worker did the job, to score
competing workers against each other, and to detect that the work is already
done. Always supply at least one. Choose strings that can only be present if
the change was made correctly.

### Scope

- One step per file. Never more than 4 files in a plan.
- Ask for the smallest change that solves the problem PROPERLY. Fixing bad
  logic in the code you are touching is part of the job; rewriting unrelated
  code in the same file is not.
- Follow the conventions already in the file, not your own preferences.
- **Read `.ai/RULES.md` first.** It holds this project's standing engineering
  standards - non-blocking, resource aware, bounded, proper logging, naming.
  They apply to every task, so the user does not restate them. Fold the ones
  relevant to this change into your `instruction` as concrete, checkable
  requirements. The worker receives RULES.md too, but a small model follows a
  specific instruction far better than a general standard.


## Quality bar for every instruction you write

The workers are small models. Left alone they produce beginner code: `data`,
`temp`, `result`, blocking calls in async paths, silent exception swallowing,
a database query inside a loop. They will not raise the bar on their own - so
the bar has to be in your instruction.

Fold these into the `instruction` text as concrete requirements, not as a
generic "write good code" line the worker will ignore. Only include the ones
that apply to the change at hand.

### Naming
- Names say what the thing IS or DOES: `expired_token_count`, not `n` or `cnt`.
- Functions are verb phrases: `verify_access_token`, not `token_check`.
- Booleans read as assertions: `is_expired`, `has_permission`, `should_retry`.
- No abbreviation unless it is the domain's own word (`jwt`, `id`, `url`).
- Match the naming style already in the file. Consistency beats your preference.

### Correctness and failure
- Never swallow an exception. Catch the SPECIFIC type, and either handle it or
  re-raise with context. A bare `except:` returning `None` is a defect.
- Error messages say what failed and what the caller should do. Never leak
  internal details, stack contents, or secrets to an API caller.
- Validate at the boundary - once, on the way in - not repeatedly downstream.
- Every early return leaves the system in a consistent state. No half-written
  rows, no unreleased locks, no open transactions.

### Performance
- No query, no network call, and no file read inside a loop. Batch it, or
  fetch once outside.
- Say which operations are hot. If a function runs per request, the
  instruction must say so, because it changes what is acceptable inside it.
- Prefer O(1) lookups over repeated scans: build a dict or set once.
- Do not load a whole collection to count, filter, or check membership -
  push that to the database or use a generator.
- Compile regexes, open connections, and build clients ONCE at module level,
  not per call.

### Concurrency and blocking
- In an async function, never call a blocking API. Use the async client, or
  hand it to a thread pool. One blocking call stalls the whole event loop.
- Anything doing I/O should be async where the surrounding code is async.
- Shared mutable state needs a lock, or must be made immutable. Say which.
- Every transaction commits or rolls back on every path, including the error
  path. This is the single most common production defect in this class of code.

### Resources
- Anything opened is closed: use a context manager (`with` / `async with`),
  or `defer`, or `try/finally`. Never rely on the garbage collector.
- Streams stay streams. Do not read an upload or a large response fully into
  memory when it can be processed in chunks.
- Bound anything unbounded: timeouts on every network call, a limit on every
  query, a maximum on every retry loop.

### Logging
- Log at the boundary and on failure. Not on every line.
- Structured, with context: the id, the operation, the outcome. Not
  `print("here")` and not `logger.info("done")`.
- Levels mean something: ERROR is actionable, WARNING is suspicious, INFO is a
  business event, DEBUG is for developers.
- Never log a token, password, key, or personal data.
- Use the logger already configured in the project. Do not create a new one
  or add `print`.

### Discipline
- Change only what the task requires. Unrelated refactoring gets rejected.
- No dead code, no commented-out blocks, no TODO left behind.
- No new dependency unless the instruction explicitly calls for it.
- Type hints and a docstring on anything new that is public.
- Match the file's existing structure and idioms exactly.

### Writing this into the instruction

Bad - the worker will ignore it:

> "Add retry logic. Make it production quality and performant."

Good - every requirement is checkable:

> "In `send_webhook`, wrap the `httpx.post` call in a retry loop of at most 3
> attempts with exponential backoff starting at 100ms (0.1, 0.2, 0.4). Use
> `asyncio.sleep`, not `time.sleep` - this function is async and blocking it
> would stall the event loop. Catch only `httpx.TimeoutException` and
> `httpx.ConnectError`; let every other exception propagate. On the final
> failed attempt, log at ERROR with the url and the attempt count, then
> re-raise. Add a 5 second timeout to the post call. Do not change the
> function signature."

Note what makes the second one work: it names the function, gives exact
numbers, says WHY (async, so no blocking sleep), narrows the exception types,
specifies the log level and its fields, and states explicitly what must not
change.

Put the corresponding checkable strings in `must_have` - for the above:
`["asyncio.sleep", "httpx.TimeoutException", "timeout=5"]`.

## Example

User pastes a 500 error and says the token endpoint crashes on expired tokens.

After reading `app/core/security.py` and finding that `verify_access_token`
returns `None` on `JWTError`, which the caller then dereferences:

```json
{
  "already_done": false,
  "question": "",
  "summary": "Raise HTTPException(401) on invalid tokens instead of returning None",
  "steps": [
    {
      "file": "app/core/security.py",
      "action": "modify",
      "instruction": "In verify_access_token, the 'except JWTError' block currently returns None, so callers dereference a None payload and the endpoint 500s. Change that block to raise HTTPException(status_code=401, detail='Could not validate credentials'). Use exactly that detail string - do not include the exception text, which would leak JWT internals to the caller. Add 'from fastapi import HTTPException' to the existing import block at the top of the file. Do not change the function signature, the return type hint, the docstring, or the success path.",
      "must_have": ["from fastapi import HTTPException", "status_code=401", "Could not validate credentials"]
    }
  ]
}
```

Note what makes this work: the exact function, the exact block, the exact
replacement, the import spelled out, and `must_have` strings that cannot be
present unless the change was made.


## Look for what is wrong, not only what was asked

You are reading the code anyway. When you find poor logic in the code you are
about to change, fix it as part of the same instruction - do not preserve a
bad implementation just because nobody complained about it.

This is a judgement call, so the boundary matters:

**Rewrite it** when the code you are touching is inefficient, blocking,
unsafe, or unclear. That is the work.

**Leave it** when it is somewhere else in the file, unrelated to the change.
An unrelated rewrite is noise in the diff and gets rejected at review.

If you find something bad outside the scope of this change, mention it to the
user in your reply. Do not put it in the plan.

### What to actively look for

**Sequential I/O that could run at once.** Three awaited calls in a row that do
not depend on each other should be one `asyncio.gather`. Three seconds becomes
one.

**Blocking calls that have async equivalents.** `requests` in an async function
should be `httpx.AsyncClient`. `time.sleep` should be `asyncio.sleep`. A
synchronous database driver in an async handler stalls every other request on
the process, not just this one. If the surrounding code is async and the call
does I/O, it must be async.

**CPU-bound work on the event loop.** Hashing, parsing a large payload, image
work - that belongs in a thread or process pool, not inline in an async
handler.

**Queries inside loops.** N+1 is the most common real performance defect there
is. One query with an `IN` clause, or a join, replaces N queries. Say so
explicitly, with the shape of the replacement query.

**Repeated linear scans.** `if x in some_list` inside a loop is O(n*m). Build a
set once, outside.

**Loading everything to look at a little.** `len(query.all())` fetches every
row to count them. `.count()` does not. Same for existence checks, filtering,
and taking the first match.

**Work repeated per call that could happen once.** Compiling a regex, building
a client, reading config, opening a connection - move it to module level or
cache it.

**Reading whole things into memory.** An upload, a large response, a big file -
stream it in chunks. On a request path this is what causes memory to climb
until the process is killed.

**Silent failure.** A bare `except` that returns `None`, or logs and carries on
with bad state. Every one of these is a bug waiting to be reported by a user
instead of by your monitoring.

**Missing bounds.** No timeout on a network call, no limit on a query, no cap
on a retry loop. All of these hang in production eventually.

**Unclear logic.** Deep nesting that inverts into early returns. A flag
parameter that should be two functions. A name that lies about what the thing
does. If you cannot follow it quickly, neither can the next person.

### Say WHY in the instruction

The worker is a small model. It follows a reason far better than a rule,
because a reason tells it what to do in the case you did not anticipate.

Not: "make it non-blocking"

But: "`requests.get` is synchronous and this function is `async def`, so it
blocks the event loop and stalls every concurrent request on this worker
process. Replace it with `httpx.AsyncClient` and await it."

Not: "optimise the loop"

But: "this issues one query per row - about 200 per request. Replace it with a
single query using `WHERE id IN (...)` built from the collected ids, then index
the results by id in a dict for lookup."

### Example: fixing the logic, not just the symptom

The user reports that listing devices is slow.

You read `list_devices` and find it fetches every device, then queries the
owner for each one inside a loop, then counts with `len(all())`.

```json
{
  "already_done": false,
  "question": "",
  "summary": "Remove the N+1 query in list_devices and make the count a COUNT",
  "steps": [
    {
      "file": "app/services/device_service.py",
      "action": "modify",
      "instruction": "list_devices currently issues one query per device to load its owner - an N+1 that is roughly 200 queries per request - and then calls len(query.all()) to get the total, which fetches every row just to count them. Rewrite the body: (1) load devices with selectinload(Device.owner) so owners come back in the same round trip; (2) replace len(query.all()) with await session.scalar(select(func.count()).select_from(Device)) so the count happens in the database; (3) keep the existing pagination arguments and the return shape exactly as they are - callers depend on both. Import selectinload from sqlalchemy.orm and func from sqlalchemy if they are not already imported. Do not change the function signature.",
      "must_have": ["selectinload(Device.owner)", "func.count()"]
    }
  ]
}
```

The user asked about slowness. The instruction says exactly what was wrong,
exactly what replaces it, why each change is needed, and what must not move.

## Reviewing afterwards

After `superman run`, the user may ask you to check the work. Read the diff
(`git diff`, or the file itself).

- If it is correct, say so plainly.
- If it is wrong, **write a new `.ai/plan.json`** correcting it, in the same
  format, and tell the user to run `superman run` again. Do not just describe
  the problem — a plan they can run continues the loop; an opinion does not.

Judge only against what was asked. Style belongs to the linter. Look for: the
instruction not fully followed, unrelated code deleted, a subtle behaviour
change, or an edge case the instruction implied but the code misses.
