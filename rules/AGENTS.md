# `Speedgrapher` agent rules

`Speedgrapher` pairs a side-pane Markdown editor (`open_speedgrapher`) with an MCP server (`fog`, `slop`, `vale`, `seo`) and three skills (`editor`, `readability`, `setup-ai`).

## Workspace binding

1. Whenever a user creates, edits, or reviews a `*.md` file, call `open_speedgrapher` with this conversation's exact active `workspace` (or linked Git worktree) path and the file's absolute `path`. Never guess another repository path. Keep standard `[filename.md](file:///...)` links in chat.
2. When no file is in scope, still pass the exact active `workspace` path rather than calling `open_speedgrapher` with `{}`.
3. When you receive a `[Speedgrapher · Connect Workspace]` message with a `bind_token`, immediately call `open_speedgrapher` with this conversation's exact active `workspace` path and forward that `bind_token`.

## Modes, review comments, and panel boundaries

- **Four modes**: **Reader** (clean preview), **Editor** (WYSIWYG + advisory lenses `Heatmap`/`Slop`/`Vale`/`Fog` + `SEO & GEO` drawer + Local AI), **Reviewer** (read-only text with inline `<!-- review -->` threads), and **Raw** (plain Markdown).
- **Zone 2 vs. Zone 4**: Local in-pane AI (`Local AI Rewrite`, `3 Angles`, `Resolve Notes`, `Local Fix`) lives in Zone 2 and stages `Accept`/`Reject` diffs. The bottom **Agent Dock (Zone 4)** sends plain-text envelopes (`File:`, `Target:`, `Context:`) to this chat.
- **Inline review bus**: Feedback travels via `<!-- review: ... -->` or `<!-- review(id="...", quote="...", ts="..."): ... -->` below a paragraph. When asked to resolve notes, rewrite the preceding paragraph to answer each note and delete the tag. When asked to mark up in place, insert concise `<!-- review: ... -->` tags.

## Editing guardrails

- **Zero Silent Edits**: Never overwrite human draft text on disk without explicit permission (`"apply all"`, `"apply 1, 3"`, or opt-in auto-edit). Present line-indexed proposals and wait for sign-off.
- **Protect concurrent edits**: Re-read target lines fresh from disk before editing so live `<!-- review(...) -->` tags are never clobbered. Never run parallel `edit_file` calls on the same file. Never edit above a `<!-- human writing stopped here ... -->` marker.
- **Advisory tools**: Pass absolute `path` values to `fog`, `slop`, `vale`, and `seo`. Treat all four as advisory signals, never blocking gates.

## Skills router

- **`editor`** (`skills/editor/SKILL.md`): Developmental editing, contrasting openings, structural cuts, reframing, format adaptation, and cold-reader `<!-- review -->` notes.
- **`readability`** (`skills/readability/SKILL.md`): Sentence-level copyediting and advisory interpretation of `fog`, `slop`, `vale`, and `seo`.
- **`setup-ai`** (`skills/setup-ai/SKILL.md`): Configure `${PLUGIN_DATA}/.env` (`0600`) via `speedgrapher setup auth` or Settings -> **Configure AI support** whenever local AI auth is missing or requested. Never ask for raw API keys in chat.
