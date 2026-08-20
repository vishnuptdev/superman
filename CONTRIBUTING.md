# Contributing to superman

## Build

Requires Go 1.22+ and nothing else - the project has zero external
dependencies, standard library only.

```
git clone <this repo>
cd superman
go build -o dist/superman ./cmd/          # dist/superman.exe on Windows
```

## Test

```
go test ./...
go vet ./...
```

Tests are table-driven Go tests using only the standard `testing` package -
no test framework, no assertion library, matching the rest of the project.
They focus on the highest-risk logic: the edit applier (`applyLineEdits`,
`applyEditBlocks`, `looseReplace`, `anchorReplace`), the JSON extraction the
guide's replies are parsed through, the diff engine, the file-relevance
scoring, and the per-language syntax checker dispatch. See
`cmd/*_test.go`.

When you add a function with real branching logic (especially anything that
parses a model's reply or decides whether an edit is safe to apply), add a
table-driven test alongside it in the same style.

## Design conventions (intentional, not oversights)

- **Single package, zero dependencies.** Everything lives in `cmd` as
  `package main`. This is deliberate - the project ships as one binary with
  no runtime dependencies, and splitting into internal packages or pulling in
  a framework would work against that. Keep new code in `cmd/` unless you
  have a specific reason to introduce a new package.
- **No comments explaining *what* code does.** Comments here explain *why* -
  a non-obvious constraint, a past failure mode, a tradeoff. If you're
  tempted to write `// loop over files`, rename something instead.
- **Errors are user-facing text, not just error values.** Most error messages
  in this codebase tell the user what to run next (e.g. "run: ollama pull
  qwen2.5-coder:3b"). Match that style rather than returning a bare
  `errors.New("failed")`.
- **Silence over blocking.** Where a check can't run (no checker installed,
  network unreachable, etc.), the convention is to skip it rather than fail
  the whole task - see `CheckSyntax`'s fallback chain in `cmd/syntax.go` for
  the pattern.

## Adding a provider

Most providers don't need code changes - anything with an OpenAI-compatible
`/chat/completions` endpoint works via:

```
superman providers add <name> <base-url> <model> [key] [weight]
```

To add one as a **built-in default** (so it shows up in `superman providers`
for everyone without them typing the URL), edit `DefaultConfig()` in
`cmd/providers.go`:

```go
{Name: "example", BaseURL: "https://api.example.com/v1",
    APIKey: "", Model: "example-model-name", Enabled: false, Weight: 50},
```

- `Weight` controls try-order (higher first) among providers that have a key
  set - it's a judgement call about the model's quality as a *guide*
  (writing instructions), not about price or speed.
- Leave `APIKey` empty and `Enabled: false` - nothing should be enabled by
  default.
- If the provider has meaningful per-token pricing worth tracking in cost
  estimates, add a case to `PriceOf()` in `cmd/workers.go`.
- If it has a free tier worth mentioning, add a line to the `signup` map in
  `cmdProviders()` in `cmd/main.go`.
- Update `superman.example.json` to match `DefaultConfig()`'s shape if you
  change the provider list (keep every `api_key` blank).

Test it end-to-end with `superman providers models <name>` (lists what the
key can actually reach) and `superman check`.

## Pull requests

- Run `go build ./... && go vet ./... && go test ./...` before opening one.
- Keep the zero-dependency, single-binary constraint in mind - a PR that adds
  a `go.sum` entry needs a good reason.
- Small, focused diffs. This codebase favors explicit code over abstraction;
  don't introduce an interface or a new package for something that's used
  once.
