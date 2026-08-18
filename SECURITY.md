# Security

## API keys live in plaintext on disk

`superman.json` (created next to the executable on first run, see `configPath()`
in `cmd/providers.go`) stores every provider API key you configure as a
**plaintext string**, in the same JSON file as everything else. It is written
with file mode `0600` (owner read/write only), but it is not encrypted.

`superman-spend.json` (monthly spend ledger) does not contain secrets, but it
lives next to `superman.json` and is also gitignored out of caution.

## Never commit `superman.json`

- Both `superman.json` and `dist/superman.json` are excluded in `.gitignore`,
  including an explicit `dist/superman.json` entry as defense in depth on top
  of the existing `dist/` rule.
- Use [`superman.example.json`](superman.example.json) as the template for a
  fresh config — it has the same shape as `DefaultConfig()` in
  `cmd/providers.go` with every `api_key` left blank and every provider
  disabled. Copy it to `superman.json` next to the binary and fill in your
  own keys locally; do not commit the copy.
- `.ai/` (the per-project scratch directory superman writes plans, backups,
  and graphs into) is also gitignored, since it can end up embedding file
  contents from whatever project you're running superman against.

## If a key leaks anyway

If an API key ever ends up in a commit (yours or a fork's history), treat it
as compromised immediately:

1. Revoke/rotate the key at the provider's dashboard.
2. Remove it from git history if it was pushed (e.g. `git filter-repo` or
   BFG Repo-Cleaner) — a `git revert` alone does not remove it from history.
3. Issue a fresh key and re-run `superman providers key <name> <KEY>`.

## Reporting a vulnerability

This is a personal/community project without a dedicated security contact.
If you find a vulnerability, please open a GitHub issue with minimal detail
and a way to reach you, or contact the maintainer directly before disclosing
details publicly.
