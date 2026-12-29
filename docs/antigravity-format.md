# Antigravity conversation databases

What `internal/parse/antigravity` reads. Google documents none of this: the
field numbers were worked out on 2026-12-28 from 633 real databases, so check
them again when a new Antigravity release reads wrong. A field path like
`.4.3` is protobuf field 4, then field 3 of the message in it.

## Where

One SQLite database per conversation, `<conversation id>.db`:

- `~/.gemini/antigravity-cli/conversations/` — Antigravity's CLI.
- `~/.t3/userdata/providers/antigravity/*/antigravity-acp/conversations/` —
  Antigravity run by T3 Code.

A conversation in progress keeps its newest steps in `<id>.db-wal`. claudit
opens every database read-only, and as immutable when there is no
write-ahead log to read, so it leaves nothing beside an idle one.

## Tables

- `trajectory_metadata_blob.data` — `.1.1` working directory as a `file://`
  URI, `.5` the parent conversation's id (sub-agents only), `.6` the root's.
- `steps(idx, step_type, status, metadata, step_payload, …)` — everything that
  happened, in order.
- `gen_metadata(idx, data)` — one row per model call: `.1.19` model id,
  `.1.17.2` usage, `.1.20` key/value pairs, `last_step_index` among them. A
  row can hold the whole context sent, over 100 MB, so claudit reads only rows
  of 4 MB or less.

## Steps

| `step_type` | What | Payload |
|---|---|---|
| 14 | the person's prompt | `.19.3[].1` text blocks; T3 Code puts the person's words in `<user_request>` |
| 15 | model response | `.20.1` text, `.20.3` thinking |
| 23 | context compaction | |
| 101 | message from another agent or a hook | `.114.4.3` sender, `.114.4.4` text, `.114.4.12.1.3` the call that sent it |
| 132 | tool call | `.140.2.1` output, `.140.2.3` display summary, `.31.2`/`.31.3` error text |

`status`: 3 done, 4 invalid, 5 cleared by a compaction, 6 canceled, 7 error;
below 3 is not finished. A cleared step has lost its arguments, output and
thinking; its display summary stays.

Metadata: `.1` started, `.8` or `.7` finished (`.1` seconds, `.2`
nanoseconds), `.4` tool call (`.1` id, `.2` name, `.3` arguments as JSON),
`.9` usage.

Display summary: `.10.3` command (`.1` command line, `.3` exit code, `.4`
output); `.9.2.1` and `.9.4.1` file URI, `.9.4.2` lines added and removed;
`.9.5` sub-agent (`.1` conversation id, `.2` role, `.3` type).

## Usage

`.1` model number, `.2` uncached input, `.3` output (thinking `.9` plus
response `.10`), `.4` cache write (never seen set), `.5` cached input, `.11`
or `.7` response id.

- A step names its model only by number. The id comes from the
  `gen_metadata` row with the same response id, else from another row with
  the same number.
- A few model calls appear only in `gen_metadata` (20 of 28,660); they are
  placed after the last step they had seen.
- A forked conversation repeats its origin's steps with the same response ids
  and the same usage, so claudit counts each id once.
