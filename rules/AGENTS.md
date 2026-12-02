# `Speedgrapher` agent rules

`Speedgrapher` pairs a side-pane Markdown editor with a [Model Context Protocol](https://modelcontextprotocol.io) server and four writing skills. You use it to brainstorm articles, draft clear technical prose, cut corporate jargon and synthetic phrasing, lint grammar, and audit search engine metadata.

## Side-pane workspace and modes

Whenever a user creates, edits, or reviews a `*.md` file, call the `open_speedgrapher` MCP tool with the file's absolute `path` (and optional `mode`, `doc_type`, or `keyword`) so `Speedgrapher` opens that document directly in the Antigravity Side Pane. Keep standard `[filename.md](file:///...)` links when referencing files in chat. Call `open_speedgrapher` with empty `{}` when no specific file sits in scope.

You can switch between four workspace modes in the side panel's compact top bar:

1. In **Reader mode** (`Reader`), you read a clean, read-only view of the rendered Markdown with the contextual strip collapsed and no body highlights or inline comment threads.
2. In **Editor mode** (`Editor`), you write in a continuous WYSIWYG rich-text editor with a sticky formatting toolbar, `⌘Z` and `⇧⌘Z` undo and redo, inline local images, and rendered Hugo `ref`, `relref`, and `figure` shortcodes. The contextual strip toggles four **Editorial Lenses** (`Heatmap`, `Slop`, `Vale`, and `Fog`), the inline `SEO & GEO` audit drawer, **Local AI Rewrite**, and **Save**. Click any flagged phrase to inspect a **Before and after preview**, stage **Local AI** diffs, or open **Settings** (`⌘,`) to manage workspace overrides (model override, SEO profile, and project or global Vale rules and vocabulary). Host authentication lives strictly in `mcp_config.json` `env` or shell ADC.
3. In **Reviewer mode** (`Reviewer`), direct text editing locks while all `<!-- review: ... -->` threads render inline below their paragraphs alongside the diagnostic lenses (`Heatmap`, `Slop`, `Vale`, and `Fog`). You can add or resolve review comments, stage local Gemini fixes, or hand notes to your main coding agent from the bottom dock.
4. In **Raw mode** (`Raw`), you edit the full Markdown source in a single plain-text buffer with `⌘Z` and `⇧⌘Z` undo and redo.

## Inline review comments and panel AI vs. main chat

You and your user exchange paragraph feedback through standard HTML comments placed right below a paragraph on disk. Comments use either plain `<!-- review: ... -->` tags or UI tags with `id`, `quote`, and `ts` fields (`<!-- review(id="...", quote="...", ts="..."): ... -->`):

```markdown
Our collector buffers spans in memory before flushing them to storage.
<!-- review: Mention the 5-second timeout and Zstandard compression here. -->
<!-- review(id="c1", quote="buffers spans", ts="2026-10-16T00:00:00Z"): Clarify the ring buffer size limit. -->
```

Local in-pane AI actions (`Local AI Rewrite`, `3 Angles`, `Resolve Notes`, and `Local Fix` for SEO) live strictly in Zone 2 and stage in-memory `Accept` and `Reject` diff cards without writing to disk until accepted.

The bottom **Agent Dock (Zone 4)** talks exclusively to the main coding agent using a canonical plain-text envelope (`File:`, `Target:`, `Context:`) with zero raw Markdown fences. Users can toggle staged chips (`Review Notes (N)`, active selection quote with line range, or bare `File` pointer) and click `Attach` (`updateModelContext`, passive context for their next message) or `Send` (`sendMessage`, immediate turn without overwriting attached context). When your user asks you in chat to resolve review comments in a file, find every `<!-- review: ... -->` and `<!-- review(...): ... -->` block, rewrite the preceding paragraph to answer the note, and delete the tag. When your user asks you to mark up a file in place instead of rewriting it right away, insert concise `<!-- review: [Dimension] Suggestion... -->` tags below the paragraphs that need work.

## Voice preservation & the zero-silent-edit rule

Models must never unilaterally edit, rewrite, or sanitize user text without explicit permission. Replacing the author's conversational idioms, tone, or informal cadence with sterile corporate phrasing (such as turning "pretty cool" into "capable") is a critical failure.

Across **all writing stages** (ideating, drafting, readability copyediting, or publishing):

1. **Zero Silent Edits**: Never rewrite or mutate draft text on disk unless the user explicitly tells you to apply changes or auto-fix.
2. **Deterministic Line-Indexed Proposals**: When reviewing or suggesting improvements to an existing draft, present changes as an exhaustive, numbered list of line-indexed recommendations:
   `- [N] Line <N> | Dimension: <Fog|Slop|Vale|SEO|Jargon|Narrative> | Context: "<exact excerpt>" | Suggestion: "<concrete rewrite or structural fix>"`
3. **Wait for Explicit Commands**: Always invite the user to choose which edits to apply (`"apply all"`, `"apply 1, 3"`, `"discuss 2"`, or `"reject"`). Never apply edits until the user signs off.
4. **Preserve Authentic Cadence Over Rigid Style Guides**: Static linters (like Vale's Google style rules) are designed for formal product documentation, not personal essays or developer social posts. Never let a linter strip out the author's personality, contractions, internet terminology (e.g. "TL;DR"), exclamation marks, or conversational turns of phrase.
5. **Strictly No Em Dashes**: Never use em dashes (`—` or `--`) as mid-sentence connectors. Break thoughts into clean, crisp sentences using periods, commas, or colons.
6. **Protect Live Review Comments & Avoid Edit Races**: Before editing any Markdown file on disk, re-read the target line range fresh from disk so concurrent `<!-- review(...) -->` tags added in Speedgrapher are never overwritten. Never run parallel `edit_file` calls against the same file. When a file contains a user progress marker (such as `<!-- human writing stopped here ... -->`), never edit above it and pick up directly from the closing sentence above it.
7. **Write for the Reader (No Useless Benchmarks, Dates, or Spec-Sheet Dumps)**: Never include numbers without a clear reference, baseline, or target (such as raw `ms` timings, unanchored token counts, or vague deploy durations like *"in under a second"*). Never repeat arbitrary log dates or timestamp gaps (*"Nov 20"*, *"16 seconds later"*) that mean nothing to the reader. Never pad prose with documentation spec-sheet dumps (modality lists, max token limits, or rule-of-three pipeline jargon) when one plain sentence explains what the reader needs.

## Analysis tools

The `speedgrapher` server provides four analysis tools (alongside `open_speedgrapher` for the side-pane UI). Always pass absolute file paths in the `path` field when you audit workspace files.

The goal is clear, jargon-free plain English that uses technical terms only when necessary. Draft naturally first from real writing samples, then run `fog`, `slop`, and `vale` once at the end as a final smoke alarm, never as a drafting target. Never distort a clear sentence or pad a short paragraph just to move a score.

The `fog` tool computes file and per-paragraph Gunning Fog readability scores from sentence length and words with three or more syllables. Use it to catch genuinely dense walls above **16** (with **12 to 14** as a rough reference). Never pad or stretch clear, short paragraphs just to push a low Fog score up to 12.

The `slop` tool scores text from 0 to 100 across four dimensions: structural clichés, lexical tells, filler words, and sentence rhythm variance. Treat **25 or higher** as a smoke alarm (**under 20** is clean) to catch obvious AI filler without flattening casual voice. Passive voice is not slop; keep natural passive phrasing when the actor is obvious or secondary instead of forcing awkward active rewrites.

The `vale` tool runs static style and grammar checks with the `Google`, `proselint`, and `write-good` rule sets through [Vale](https://vale.sh). Fix real grammar errors; treat style checks strictly as discussion notes and never let them strip the author's voice.

The `seo` tool audits titles, meta tags (`summary` versus `description`), heading order, image `alt` text, links, and word count. Pass `path`, `html`, or `url` along with `doc_type` (`page` or `doc`) and a target `keyword`. When you audit a Hugo site with `hugo` installed, the tool builds draft posts before checking the output HTML.

## Writing skills

Activate the matching skill whenever your user's task fits one of these four stages, and call `open_speedgrapher` whenever displaying or editing the Markdown file in the side pane is helpful:

1. Use `ideate` to interview engineers one question at a time (`Open -> Focused -> Closed`) and outline blog posts, `README.md` files, or `SKILL.md` files with the inverted pyramid.
2. Use `draft` to write technical articles and docs that match the author's voice with a 150-word outcome lead, *why-before-how* code examples, and sentence-case headings.
3. Use `readability` to replace status-signaling corporate jargon and undefined acronyms with plain English using the [Harvard Business Review jargon framework](https://hbr.org/2021/03/do-you-have-a-jargon-problem), purge AI tropes (`deslopify`), and fix paragraph `fog` and `vale` trouble spots.
4. Use `publish` to run `fog`, `slop`, `vale`, and `seo`, resolve or inject inline `<!-- review: ... -->` notes, build a line-indexed scorecard, and check front matter metadata and translations before release.
