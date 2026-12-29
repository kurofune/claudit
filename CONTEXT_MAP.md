# CONTEXT MAP

Pointers only — what exists and where.

## State

- `CURRENT.md` — live state (mode, goal, checkpoints)
- `DECISIONS.md` — settled choices + open questions
- `AGENTS.md` / `CLAUDE.md` — how to work here; TDD policy is user-global (`~/.agents/AGENTS.md`)

## Code

- `cmd/claudit/` — CLI entry: `report`, `diff`, `serve`, `watch` subcommands
- `internal/corpus/` — unified log loader (loads by date window on demand, incremental poll, parsed-log cache on disk)
- `internal/parse/` — JSONL line → turns; sub-agent detection via `.meta.json`; `codex/` and `antigravity/` (SQLite databases; field map in `docs/antigravity-format.md`) are the other agents' readers
- `internal/aggregate/` — roll-ups, dedup (`ReplaySet`), session timelines, rolling totals
- `internal/agentflow/` — the Agents trace graph (`AgentGraph → AgentSession → AgentNode → AgentStep → ToolInvocation`)
- `internal/pricing/` — bundled `default.yaml` + overlay loader, date-effective rates
- `internal/render/` — report/diff HTML, tokens.css, static SPA bundling
- `internal/serve/` — web daemon: API, ETag/render cache, SSE `/events`
- `internal/watch/`, `internal/stat/` — live TUI, stats
- `web/` — the SPA: `view-*.js` (DOM) + `*-logic.js` (pure, TDD'd), 16 theme CSS files
- `jstest/` — Node-runner JS unit tests; `web_embed.go` — embeds `web/` into the binary

## Docs & history

- `README.md` — user-facing; `CHANGELOG.md` — the release record (richest history source)
- `docs/agents-redesign.md` — trace-viewer redesign (shipped)
- `docs/agents-audit-roadmap.md` — Phoenix + Honeycomb programs (shipped; deferred items listed)
- `docs/filter-migration-plan.md` — historical (shipped in v1.6.0)
- `docs/antigravity-format.md` — what is known of Antigravity's undocumented conversation databases
- `docs/design.md` — design notes; `docs/agents/` — tracker/triage/domain conventions
- Issues: GitHub Issues (`gh issue list`) — currently empty
