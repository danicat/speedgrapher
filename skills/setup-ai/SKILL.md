---
name: setup-ai
description: >
  Configure local AI credentials for Speedgrapher's in-pane Gemini rewrites and
  3 Angles using ${PLUGIN_DATA}/.env (mode 0600) via the cross-platform
  `speedgrapher setup auth` CLI without pasting API keys into chat.
---

# Configure AI Support for Speedgrapher

Speedgrapher's core Markdown editor and advisory linters (`fog`, `slop`, `vale`, `seo`) work with zero AI credentials. Separate credentials are needed only for optional in-pane **Local AI Rewrite** and **3 Angles**, because Antigravity does not share your host chat session's model tokens with plugin subprocesses.

> [!CAUTION]
> **Never paste API keys or secrets into chat.** Always run `speedgrapher setup auth` in your terminal or edit `${PLUGIN_DATA}/.env` directly on disk.

## Single source of truth

Credentials live in one owner-only file (`mode 0600`):

- Default path: `~/.gemini/antigravity/plugin_data/speedgrapher/.env` (`${PLUGIN_DATA}/.env`)

## Option 1: Gemini Enterprise / Vertex AI (Google Cloud ADC)

1. Sign in with Application Default Credentials if you have not already:
   ```bash
   gcloud auth application-default login
   ```
2. Configure your Google Cloud project and location (`global` default):
   ```bash
   speedgrapher setup auth --enterprise <your-gcp-project-id> --location global
   ```
   You can also enter your Project ID and Location directly in Speedgrapher **Settings -> Configure AI support -> Gemini Enterprise**, click **Save**, then click **Test**.

## Option 2: Gemini Developer API (API Key)

1. Store your API key interactively with hidden terminal input (never echoed or placed in shell history):
   ```bash
   speedgrapher setup auth --set-secret GEMINI_API_KEY
   ```
   Or edit `~/.gemini/antigravity/plugin_data/speedgrapher/.env` (`0600`) directly:
   ```dotenv
   GOOGLE_GENAI_USE_ENTERPRISE=false
   GEMINI_API_KEY=your-api-key
   ```
2. In Speedgrapher **Settings -> Configure AI support -> API Key**, click **Refresh** to reload `.env` and run the live Models API check.

## Verify configuration (secret-free)

```bash
speedgrapher setup auth --check
```

This prints the active backend, provider, and masked key suffix without ever printing raw secrets.
