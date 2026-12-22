/*
 * Copyright 2026 Google LLC
 *
 * Licensed under the Apache License, Version 2.0 (the "License");
 * you may not use this file except in compliance with the License.
 * You may obtain a copy of the License at
 *
 *     http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

import assert from 'node:assert/strict';
import fs from 'node:fs';
import http from 'node:http';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { createRequire } from 'node:module';
import { detectHeadlessBrowser, runSmokeChecks } from '@danicat/mcp-app-kit-ui/smoke';

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const HTML_PATH = path.join(__dirname, 'dist', 'index.html');
const REQUIRE_BROWSER = process.env.REQUIRE_BROWSER === '1';

function makeSettingsSnapshot(workspaceBound) {
  const defaults = {
    themeMode: '',
    studioMode: 'editor',
    docType: 'auto',
    keyword: '',
    activeLenses: ['heatmap', 'slop', 'vale'],
    includeLineRanges: true,
    modelOverride: '',
    thinkingLevel: '',
    valeScope: 'local',
    toolbarLayout: 'wrap',
  };
  return {
    defaults,
    global: {},
    workspace: {},
    effective: { ...defaults },
    overrides: [],
    global_path: '/tmp/plugin_data/settings.json',
    workspace_path: workspaceBound ? '/Users/demo/repo/.speedgrapher/settings.json' : '',
    workspace_bound: workspaceBound,
  };
}

function createToolHandlers({ bound, aiConfigured }) {
  const wsDir = bound ? '/Users/demo/repo' : '';
  return {
    app_get_state: () => ({
      needsWorkspace: !bound,
      workspaceDir: wsDir,
      homeDir: '/Users/demo',
      worktree: bound ? { isLinked: false, branch: 'main', repo: 'demo-repo' } : null,
      uiState: { studioMode: 'editor', activeLenses: ['heatmap', 'slop', 'vale'], docType: 'auto', themeMode: '' },
      workspaceConfig: { workspaceDir: wsDir, valeScope: 'local' },
      settings: makeSettingsSnapshot(bound),
      drafts: [],
      env_path: '/tmp/plugin_data/.env',
      env_exists: aiConfigured,
      auth: aiConfigured
        ? { configured: true, backend: 'gemini_api', source: '.env', detail: 'Connected' }
        : { configured: false, backend: 'none', source: '', detail: 'Not configured' },
      aiSettings: {
        configured: aiConfigured,
        backend: aiConfigured ? 'gemini_api' : 'none',
        providerLabel: aiConfigured ? 'Gemini API Key' : 'Not configured',
      },
    }),
    app_audit_text: (args) => {
      const words = String(args.content || '').trim().split(/\s+/).filter(Boolean).length;
      return {
        fog: { fog: 7.4, totalWords: words },
        slop: { score: 0, issues: [] },
        vale: { issues: [] },
        seo: { score: 90, issues: [] },
      };
    },
    app_list_dir: (args) => {
      const dir = String(args.dir || wsDir || '/Users/demo');
      return {
        currentDir: dir,
        parentDir: dir === '/Users/demo' || dir === wsDir ? '' : '/Users/demo',
        homeDir: '/Users/demo',
        workspaceDir: wsDir,
        directories: [],
        files: [{ name: 'notes.md', path: `${dir}/notes.md`, size: 128 }],
      };
    },
    app_create_doc: (args) => {
      const dir = String(args.dir || wsDir || '/Users/demo');
      const raw = String(args.filename || args.name || args.path || 'untitled.md');
      const fullPath = raw.startsWith('/') ? raw : `${dir}/${raw}`;
      return {
        path: fullPath,
        workspaceDir: wsDir,
        content: String(args.content || ''),
        mtimeMs: Date.now(),
        audit: { fog: { fog: 7.0, totalWords: 3 }, slop: { score: 0, issues: [] }, vale: { issues: [] } },
      };
    },
    app_open_doc: (args) => ({
      path: String(args.path || '/Users/demo/repo/README.md'),
      workspaceDir: wsDir,
      content: '# Demo Document\n\nClear prose for connected smoke verification.\n',
      mtimeMs: Date.now(),
      audit: { fog: { fog: 8.0, totalWords: 9 }, slop: { score: 0, issues: [] }, vale: { issues: [] } },
    }),
    app_wait_workspace_bind: () => ({
      bound: false,
      rejected: true,
      rejectReason: 'No active workspace is attached to this conversation. Open a project folder or continue in unbound mode.',
    }),
    app_save_draft: (args) => ({
      draft: { id: String(args.id || 'draft-1'), title: String(args.title || 'Untitled'), scope: bound ? 'workspace' : 'unbound' },
    }),
    app_save_settings: () => ({
      ok: true,
      settings: makeSettingsSnapshot(bound),
    }),
    app_test_model: (args) => ({
      ok: true,
      model: String(args.model_id || 'gemini-4-hydrogen'),
      backend: 'gemini_api',
      detail: 'OK',
      latencyMs: 42,
    }),
  };
}

// 1. Permutation 1 & 2 (Unbound + No App AI): Connected mockHost WCAG 2.2 AA + interactions
const unboundReport = await runSmokeChecks(HTML_PATH, {
  requireSettingsDialog: true,
  requireBrowser: REQUIRE_BROWSER,
  mockHost: {
    hostCapabilities: { serverTools: {}, message: { text: {} }, updateModelContext: { text: {} }, openLinks: {} },
    toolHandlers: createToolHandlers({ bound: false, aiConfigured: false }),
  },
  interactions: [
    {
      name: 'Blank launch opens writable Untitled draft without Connect Workspace wall',
      click: '.ProseMirror',
      expectVisible: '#active-file-label',
      expectHidden: '#canvas-empty',
      expectText: 'Untitled',
    },
    {
      name: 'Zone 1 Open action opens shared $HOME File Picker',
      click: '#zone1-file-actions-slot button:nth-of-type(2)',
      expectVisible: 'dialog[open]',
      expectText: 'notes.md',
    },
    {
      name: 'Zone 1 Bind without active workspace shows inline rejection banner',
      click: '#workspace-bind-slot button',
      expectVisible: '#bind-error-slot',
      expectText: 'No active workspace',
      timeoutMs: 2500,
    },
    {
      name: 'Two-Tier Settings dialog opens with General, Wrap/Scroll, and App AI Model',
      click: '#btn-settings',
      expectVisible: 'dialog[open]',
      expectText: 'Tool bar layout',
    },
    {
      name: 'Configure App AI opens lazily from Settings on demand',
      click: '[data-kit-ai-auth-card] button',
      expectVisible: 'dialog[open]',
      expectText: 'Configure App AI',
      resetModals: false,
    },
  ],
});

if (!unboundReport.ok || !unboundReport.audit.ok) {
  console.error('Unbound mockHost smoke failed:', JSON.stringify(unboundReport, null, 2));
  process.exit(1);
}

// 2. Permutation 3 & 4 (Bound Workspace + App AI Configured): Connected mockHost
const boundReport = await runSmokeChecks(HTML_PATH, {
  requireSettingsDialog: true,
  requireBrowser: REQUIRE_BROWSER,
  viewports: [{ width: 480, height: 760 }],
  themes: ['light'],
  mockHost: {
    hostCapabilities: { serverTools: {}, message: { text: {} }, updateModelContext: { text: {} }, openLinks: {} },
    initialToolResult: {
      needsWorkspace: false,
      workspaceDir: '/Users/demo/repo',
      path: '/Users/demo/repo/README.md',
      mode: 'editor',
      docType: 'auto',
      worktree: { isLinked: false, branch: 'main', repo: 'demo-repo' },
    },
    toolHandlers: createToolHandlers({ bound: true, aiConfigured: true }),
  },
  interactions: [
    {
      name: 'Bound workspace opens README.md with repo pill in Zone 1',
      click: '.ProseMirror',
      expectVisible: '#workspace-bind-slot',
      expectText: 'demo-repo',
    },
    {
      name: 'Two-Tier Settings enables This Workspace when bound',
      click: '#btn-settings',
      expectVisible: 'dialog[open]',
      expectText: 'This Workspace',
    },
  ],
});

if (!boundReport.ok || !boundReport.audit.ok) {
  console.error('Bound mockHost smoke failed:', JSON.stringify(boundReport, null, 2));
  process.exit(1);
}

// 3. Typing & Clearing Untitled (zero bounce-back regression test!) when Chromium is available
const detected = await detectHeadlessBrowser();
let typingVerified = false;
if (detected.kind === 'playwright' && detected.executablePath) {
  const require = createRequire(import.meta.url);
  const pw = require(detected.packageName || 'playwright-core');
  const htmlText = fs.readFileSync(HTML_PATH, 'utf8');
  const srv = http.createServer((req, res) => {
    res.writeHead(200, { 'Content-Type': 'text/html; charset=utf-8' });
    res.end(htmlText);
  });
  await new Promise((r) => srv.listen(0, '127.0.0.1', r));
  const { port } = srv.address();
  const browser = await pw.chromium.launch({ executablePath: detected.executablePath, headless: true });
  try {
    const page = await browser.newPage({ viewport: { width: 420, height: 760 } });
    await page.goto(`http://127.0.0.1:${port}/`);
    await page.locator('.ProseMirror').waitFor({ state: 'visible', timeout: 5000 });
    await page.locator('.ProseMirror').click();
    await page.keyboard.type('Typing into Untitled works!');
    await page.waitForTimeout(150);
    assert.match(await page.locator('.ProseMirror').textContent(), /Typing into Untitled works!/);
    assert.equal(await page.locator('#canvas-empty').isVisible(), false, 'Typing must never bounce back to empty state');
    await page.keyboard.press(process.platform === 'darwin' ? 'Meta+A' : 'Control+A');
    await page.keyboard.press('Backspace');
    await page.waitForTimeout(150);
    assert.equal(await page.locator('#canvas-empty').isVisible(), false, 'Clearing Untitled must never bounce back to empty state');
    typingVerified = true;
  } finally {
    await browser.close();
    srv.close();
  }
} else if (REQUIRE_BROWSER) {
  console.error('REQUIRE_BROWSER=1 set but Playwright Chromium was not detected.');
  process.exit(1);
}

console.log(JSON.stringify({
  ok: true,
  byteSize: unboundReport.audit.byteSize,
  issues: unboundReport.audit.issues,
  unboundBrowser: unboundReport.browser.status,
  boundBrowser: boundReport.browser.status,
  typingVerified,
}, null, 2));
