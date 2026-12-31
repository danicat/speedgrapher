# Speedgrapher

![Speedgrapher: Cat-Verse plain-English writing studio banner](assets/banner.png)

Speedgrapher is an open source writing tool for Antigravity. It pairs a side-pane Markdown editor with a [Model Context Protocol](https://modelcontextprotocol.io) (MCP) server and two editorial skills (`editor` and `readability`).

## Quick start

Install Speedgrapher directly in Antigravity with one command (no Go toolchain required; the first launch verifies and caches the platform binary automatically via SHA-256):

```bash
agy plugin install https://github.com/danicat/speedgrapher
```

Optional: install **[Vale](https://vale.sh) v3** (`brew install vale` or `go install github.com/vale-cli/vale/v3/cmd/vale@latest`) for grammar linting.

Next, turn it on in Antigravity:

1. Open **Customizations** -> **Installed** and switch **Speedgrapher** **On**.
2. Click `+` in the Antigravity Side Pane and pick **Speedgrapher**, or ask your agent to open any Markdown file with `open_speedgrapher`.

## Side-pane workspace

Speedgrapher uses a four-zone side-pane layout designed for narrow panels without popup clutter:

| Zone | What it holds |
| :--- | :--- |
| **1. Top bar** | Pastel Speedgrapher mark, active filename switcher (`⌘O`), compact file actions (`New`, `Open`, `Save`), mode buttons (**Reader**, **Editor**, **Reviewer**, **Raw**), **Folder Switcher** (`Browse...` + Recent folders), and **Settings** (`⌘,`). |
| **2. Contextual strip** | Collapses in **Reader** mode and when no document is open. In other modes, holds icon toggles for **Heatmap**, **Slop**, **Vale**, and **Fog** lenses, **SEO & GEO** (`G`), undo/redo, **AI Rewrite** (`⇧⌘K`), and **Save** (`⌘S`). |
| **3. Main stage** | Clean document sheet with inline local images, clickable Hugo `ref` and `relref` links, and inline drawers for file browsing (`$HOME` or bound workspace), search audits, and review notes. |
| **4. Agent Dock** | Dedicated to **Host AI** (your main coding agent). Stages chips (`Review Notes`, active line range, or a file/scratch resource pointer) without dumping full files inline. Click **Attach** (`⇧⌘↵`) to queue items for your next chat message (`updateModelContext`), or **Send** (`⌘↵`) to start an agent turn right away (`sendMessage`) without replacing queued items. |

### Four document modes

- **Reader (`1`)**: Clean read-only preview with Zone 2 collapsed. Renders local images, tables, code blocks, alerts, task lists, math, Hugo links, and front matter cards without body highlights.
- **Editor (`2`)**: Continuous Tiptap rich-text editor with a sticky formatting bar for headings, inline styles (`⌘B`, `⌘I`, code), lists, checklists, quotes, alerts, links and Hugo `ref` (`⌘K`), local images and Hugo `figure`, code blocks, and tables. Unchanged blocks stay byte-identical on save. Toggle lenses in Zone 2 to inspect inline suggestions, run **App AI** rewrites, or compare **3 Angles** as in-memory diff cards before writing to disk.
- **Reviewer (`3`)**: Locks direct text editing and shows `<!-- review: ... -->` comment threads inline below each paragraph. Add or resolve notes in place, run an **App AI** pass in Zone 2, or send staged review notes to **Host AI** from Zone 4.
- **Raw (`4`)**: Full Markdown source buffer, including YAML or TOML front matter and raw HTML comment tags, with live disk sync and `⌘Z` / `⇧⌘Z` undo and redo.

## Settings and configuration

Speedgrapher separates App AI credentials from two-tier non-secret preferences:

| Tier | Where it lives | What it controls | Editable in Settings (`⌘,`)? |
| :--- | :--- | :--- | :--- |
| **App AI Authentication** | `${PLUGIN_DATA}/.env` (`0600`) and Google Cloud ADC | Sign-in (`GOOGLE_GENAI_USE_ENTERPRISE=true` + `GOOGLE_CLOUD_PROJECT`/`GOOGLE_CLOUD_LOCATION` with ADC, or `GOOGLE_GENAI_USE_ENTERPRISE=false` + `GEMINI_API_KEY`). | **Configure App AI** in Settings (non-secret Enterprise fields) or `speedgrapher setup auth`. |
| **General** | `${PLUGIN_DATA}/settings.json` | Default theme (`System`, `Light`, `Dark`), toolbar layout, default mode, SEO profile, active lenses, line ranges in Host AI handoffs, and App AI model. | **Yes.** Transactional **Save** / **Cancel** in Settings. |
| **This Workspace** | `<workspace>/.speedgrapher/settings.json`, `.vale.ini`, and `accept.txt` | Optional per-project overrides for any General setting plus project vs. global Vale rules and allowed vocabulary. | **Yes.** Per-key **Reset to General** or **Reset all overrides**. |

To turn on **App AI** rewrites, **3 Angles**, **Resolve Notes**, and **AI Fix**, open **Settings -> Configure App AI** in the side pane (or click any **App AI** button to configure lazily), or run the cross-platform CLI:

```bash
speedgrapher setup auth --init                                            # Create mode-0600 .env template for GEMINI_API_KEY
speedgrapher setup auth --enterprise <gcp-project-id> --location global   # Vertex AI / ADC
speedgrapher setup auth --check                                           # Secret-free status check
speedgrapher setup auth --path                                            # Print resolved ${PLUGIN_DATA}/.env path
```

## MCP tools and CLI

Antigravity launches `speedgrapher mcp` automatically through [`mcp_config.json`](mcp_config.json).

| MCP tool | Purpose | Reference / alarm |
| :--- | :--- | :--- |
| `open_speedgrapher` | Opens a Markdown file or project folder in the side pane. | Side-pane UI |
| `fog` | Measures Gunning Fog grade level, complex word spans, undefined acronyms, and corporate jargon. | Alarm `> 16` (`12–14` rough ref) |
| `slop` | Scores canned phrases, AI buzzwords, filler words, and rhythm variance (0 to 100). | `< 20` clean, alarm `>= 25` |
| `vale` | Runs [Vale](https://vale.sh) grammar and style rules (`Google`, `proselint`, `write-good`). | Grammar clean; style optional |
| `seo` | Audits titles, `summary` vs. `description` tags, lead blocks, heading order, image `alt` text, and links. | `85+` target |

You can also run checks from your terminal or CI scripts:

```bash
speedgrapher audit '{"path": "/absolute/path/to/article.md", "keyword": "mcp server"}'
speedgrapher call fog '{"path": "/absolute/path/to/article.md"}'
speedgrapher call slop '{"path": "/absolute/path/to/article.md"}'
speedgrapher call vale '{"path": "/absolute/path/to/article.md"}'
speedgrapher call seo '{"path": "/absolute/path/to/article.md", "doc_type": "page", "keyword": "mcp server"}'
speedgrapher version
```

## Skills

Speedgrapher bundles two skills in [`skills/`](skills/) and workspace rules in [`rules/AGENTS.md`](rules/AGENTS.md):

| Skill | What it does | File |
| :--- | :--- | :--- |
| `editor` | Senior developmental editor: contrasting openings, structural cuts, reframing, format adaptation, and cold-reader margin notes. | [`skills/editor/SKILL.md`](skills/editor/SKILL.md) |
| `readability` | Copyeditor and advisory metrics guide using `fog`, `slop`, `vale`, and `seo` without flattening voice. | [`skills/readability/SKILL.md`](skills/readability/SKILL.md) |

## Build and test from source

Run `make ui` before bare `go build` or `go test` on a fresh clone because `internal/app/ui/dist/index.html` is embedded via `//go:embed`.

```bash
make ui              # Bundle internal/app/ui/dist/index.html
make build           # Build bin/speedgrapher and install to $GOPATH/bin
make install-plugin  # Build and sync plugin to ~/.gemini/config/plugins/speedgrapher
make check           # Build UI, run wire tests, go vet, go test -race, and license checks
make clean           # Remove build artifacts
```

> **Cross-platform launch**: [`mcp_config.json`](mcp_config.json) launches Speedgrapher via `node ${PLUGIN_ROOT}/bin/launch.mjs`, which checks for a local dev build in `${PLUGIN_ROOT}/bin/` first (read-only) and otherwise downloads, SHA-256-verifies, and caches the matching release binary in `${PLUGIN_DATA}/bin/` (never writing to `${PLUGIN_ROOT}`).

See [`llms.txt`](llms.txt) for a compact project index aimed at coding agents and AI search crawlers.

## License and disclaimer

Released under the Apache License, Version 2.0. See [LICENSE](LICENSE).

This is not an officially supported Google product.

---

<p align="center">
  <a href="https://github.com/danicat/purrcast">← Purrcast</a>
  &nbsp;&nbsp;|&nbsp;&nbsp;
  <a href="https://danicat.dev">=^.^= Cat-Verse Plugins</a>
  &nbsp;&nbsp;|&nbsp;&nbsp;
  <a href="https://github.com/danicat/tabby">Tabby →</a>
</p>
