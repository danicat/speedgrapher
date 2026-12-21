# `Speedgrapher` agent rules

`Speedgrapher` pairs a side-pane Markdown editor (`open_speedgrapher`) with an MCP server (`fog`, `slop`, `vale`, `seo`) and two skills (`editor`, `readability`).

## Workspace binding and desktop-first launch

1. **Desktop-first blank install**: Calling `open_speedgrapher` with `{}` opens straight into an immediately writable blank draft (`Untitled`) in **Editor** mode with offline lenses (`Heatmap`, `Slop`, `Vale`, `Fog`, `SEO & GEO`), `$HOME` Open/Save, and scratch MCP resource handoff to **Host AI** — no Connect Workspace wall and no first-launch AI auth wall.
2. Whenever a user creates, edits, or reviews a `*.md` file, call `open_speedgrapher` with this conversation's exact active `workspace` (or linked Git worktree) path and the file's absolute `path`. Never guess another repository path. Keep standard `[filename.md](file:///...)` links in chat.
3. When no file is in scope and an active workspace is attached, pass the exact active `workspace` path rather than calling `open_speedgrapher` with `{}`.
4. When you receive a `[Speedgrapher · Connect Workspace]` message with a `bind_token`, immediately call `open_speedgrapher` with this conversation's exact active `workspace` path and forward that `bind_token`. If no active workspace is attached to this conversation, immediately reject the handshake by calling `open_speedgrapher(bind_token="<token>", bind_error="No active workspace is attached to this conversation. Open a project folder or continue in unbound mode.")` so the side pane unlocks right away with an inline notice.

## Modes, review comments, and panel boundaries

- **Four modes**: **Reader** (clean preview), **Editor** (WYSIWYG + advisory lenses `Heatmap`/`Slop`/`Vale`/`Fog` + `SEO & GEO` drawer + **App AI**), **Reviewer** (read-only text with inline `<!-- review -->` threads), and **Raw** (plain Markdown).
- **App AI (Zone 2) vs. Host AI (Zone 4)**: In-pane **App AI** (`AI Rewrite`, `3 Angles`, `Resolve Notes`, `AI Fix`) lives in Zone 2, prompts for credentials lazily only when clicked, and stages `Accept`/`Reject` diffs. The bottom **Agent Dock (Zone 4)** communicates with **Host AI** using plain-text envelopes (`File:`, `Target:`, `Context:` when saved or bound; `Resource:` + scratch MCP `resource_link` for unbound unsaved drafts).
- **Inline review bus**: Feedback travels via `<!-- review: ... -->` or `<!-- review(id="...", quote="...", ts="..."): ... -->` below a paragraph. When asked to resolve notes, rewrite the preceding paragraph to answer each note and delete the tag. When asked to mark up in place, insert concise `<!-- review: ... -->` tags.

## Editing guardrails

- **Zero Silent Edits**: Never overwrite human draft text on disk without explicit permission (`"apply all"`, `"apply 1, 3"`, or opt-in auto-edit). Present line-indexed proposals and wait for sign-off.
- **Protect concurrent edits**: Re-read target lines fresh from disk before editing so live `<!-- review(...) -->` tags are never clobbered. Never run parallel `edit_file` calls on the same file. Never edit above a `<!-- human writing stopped here ... -->` marker.
- **Advisory tools**: Pass absolute `path` values to `fog`, `slop`, `vale`, and `seo`. Treat all four as advisory signals, never blocking gates.

## Skills router

- **`editor`** (`skills/editor/SKILL.md`): Developmental editing, contrasting openings, structural cuts, reframing, format adaptation, and cold-reader `<!-- review -->` notes.
- **`readability`** (`skills/readability/SKILL.md`): Sentence-level copyediting and advisory interpretation of `fog`, `slop`, `vale`, and `seo`.

## Credentials and two-tier settings

- **Lazy App AI**: Never ask the user to paste raw API keys into chat; direct **App AI** setup or credential changes to **Configure AI support** (opened lazily when an **App AI** action is triggered or anytime via **Settings (`⌘,`)**).
- **Two-tier Settings**: **Settings (`⌘,`)** separates **General** defaults (`${PLUGIN_DATA}/settings.json`) from **This Workspace** overrides (`<workspace>/.speedgrapher/settings.json`) with per-key override indicators and reset controls.
