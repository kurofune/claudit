# CURRENT

**Mode:** Sessions rework and Codex grouping landed and released (v2.1.1). Next: the operator dogfoods Sessions and settles a new design.

**Goal:** Make claudit a local daemon (`claudit serve`) plus `watch` that a stranger can use to see what Claude Code, Codex and Antigravity agents did and what it cost, with numbers that say what they measure.

**Last change:** `serve` opens at once and loads logs by date window over an on-disk cache (claudit-cxp), and reads Antigravity (Gemini) conversations (claudit-bcr). Not yet released (last tag v2.1.1); the operator decides when.

**Assumptions:**
- Projects key on the session cwd's git repo root (`internal/project/`); a deleted cwd outside any surviving repo is its own `missing` bucket (DECISIONS).
- Sessions group by a deterministic prompt-family key (wrapper blocks stripped, first line, ids/paths/numbers blanked); no LLM runs inside claudit.
- Old `#cost` / `#tokens` / `#cache` redirect to `#spend`; `#tools` to `#overview/all`; old `#agents/<lens>` links to the list or session (`web/router.js`).

**Open questions:** see DECISIONS.md → Open questions.

**Next checkpoint:** the operator dogfoods Sessions on live data and files what breaks.

**Stop conditions:**
- Claude Code, Codex or Antigravity changes the log schema → parser catch-up becomes the priority.
- Anthropic, OpenAI or Google publishes new model rates → refresh `internal/pricing/default.yaml` and cut a release.
