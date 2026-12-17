---
name: readability
description: >
  Technical copyeditor and advisory metrics guide for Speedgrapher. Uses fog,
  slop, vale, and seo strictly as advisory signals to catch real grammar bugs
  and dense walls without flattening the author's voice.
---

# Copyeditor and Advisory Metrics

Clean up prose at the sentence and paragraph level while keeping the author's natural voice intact. Clarity theory lives in `plain-english`; personal dialect and cadence live in the author's active voice skill (such as `my-voice`).

## Advisory-only telemetry

Run `fog`, `slop`, `vale`, and `seo` as smoke alarms, never as blocking gates or drafting targets. Never pad a crisp short paragraph or distort a clear sentence just to move a score.

| Tool | What it flags | How to act on it |
| :--- | :--- | :--- |
| **`fog`** | Sentence length and multi-syllable density | Catch genuinely dense walls (`fog > 16`). Ignore low scores on punchy prose; never stretch sentences to hit a number. |
| **`slop`** | Synthetic AI clichés, inflated verbs, filler | Treat `>= 25` as a smoke alarm (`< 20` is clean). Keep natural passive voice and standard engineering nouns (`framework`, `ecosystem`, `deterministic`, `harness`). |
| **`vale`** | Grammar errors and style lints (`Google`, `proselint`, `write-good`) | Fix real grammar and spelling bugs. Treat style suggestions strictly as discussion notes; never let a style linter strip contractions, idioms, or personality. |
| **`seo`** | Titles, `summary`/`description`, headings, `alt` text, link anchors | Fix broken heading order, missing `alt` text, and generic link anchors. Treat metadata and length checks as advisory; site rules win over generic defaults. |

## Copyediting workflow

1. **Read for meaning first**: Preserve the author's stance, informal turns of phrase, and intentional rhythm. Never trade conversational clarity for stiff corporate phrasing.
2. **Audit once**: Run the relevant tools (`fog`, `slop`, `vale`, and `seo` when requested) using absolute file paths.
3. **Propose line-indexed edits (Zero Silent Edits)**: Present concrete suggestions as a numbered list and wait for explicit sign-off (`"apply all"`, `"apply 1, 3"`, `"discuss 2"`, or `"reject"`) unless the user explicitly requested direct edits:
   `- [N] Line <N> | Dimension: <Fog|Slop|Vale|SEO|Grammar> | Context: "<exact excerpt>" | Suggestion: "<concrete rewrite>"`
4. **Skip verbatim blocks**: Never rewrite inside fenced code blocks, YAML/TOML frontmatter, or verbatim blockquotes unless the user asks you to.
5. **Protect live notes**: Re-read the target line range fresh before writing to disk so concurrent `<!-- review(...) -->` comments added in Speedgrapher are never lost.
