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
    markdownFileViewer: false,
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

function createToolHandlers({ bound, aiConfigured, savedModels = [] }) {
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
    speedgrapher_draft: (args) => {
      if (args.action === 'save') {
        return {
          action: 'save',
          ok: true,
          draft: { id: String(args.id || 'draft-1'), title: String(args.title || 'Untitled'), scope: bound ? 'workspace' : 'unbound' },
        };
      }
      if (args.action === 'list') {
        return { action: 'list', drafts: [] };
      }
      return { action: String(args.action || ''), ok: true };
    },
    speedgrapher_config: (args) => {
      if (args.action === 'set') {
        const m = args.patch?.model || args.workspaceConfig?.modelOverride || '';
        if (m) savedModels.push(String(m));
      }
      return {
        action: String(args.action || 'get'),
        settings: makeSettingsSnapshot(bound),
      };
    },
    app_test_model: (args) => {
      const id = String(args.model_id || '');
      if (!id || id.includes('nonexistent') || id.includes('bad')) {
        return {
          ok: false,
          model: id,
          backend: 'gemini_api',
          detail: `models/${id || '(empty)'} is not found (HTTP 404)`,
          latencyMs: 18,
        };
      }
      return {
        ok: true,
        model: id,
        backend: 'gemini_api',
        detail: `Verified ${id} (HTTP 200)`,
        latencyMs: 42,
      };
    },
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
      name: 'Two-Tier Settings dialog opens with General, Wrap/Scroll, Markdown File Viewer toggle, and App AI Model',
      click: '#btn-settings',
      expectVisible: 'dialog[open]',
      expectText: 'Markdown File Viewer (.md)',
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
// Verifies Light & Dark bottom-dock toast clearance, live opaque workspace-pill tooltip, and 420px narrow-pane layout.
const boundReport = await runSmokeChecks(HTML_PATH, {
  requireSettingsDialog: true,
  requireBrowser: REQUIRE_BROWSER,
  viewports: [{ width: 480, height: 760 }],
  themes: ['light', 'dark'],
  assertToastDockClearance: {
    dockSelector: '#agent-dock',
    triggerClick: '#btn-dock-attach',
  },
  assertBindTooltipVisibility: true,
  assertNarrowPaneLayout: { width: 420, height: 760 },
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
    res.writeHead(200, { 'Content-Type': 'text/html; charset=utf-8', Connection: 'close' });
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

    // 3b. Verify ZERO Zone 1 header button/icon bounding-box overlaps across narrow & medium widths
    for (const width of [420, 520, 680]) {
      await page.setViewportSize({ width, height: 760 });
      await page.waitForTimeout(80);
      const collisions = await page.evaluate(() => {
        const header = document.querySelector('header.zone-top');
        if (!header) return ['missing header.zone-top'];
        const items = Array.from(header.querySelectorAll('button')).filter((el) => {
          const st = getComputedStyle(el);
          if (el.hidden || st.display === 'none' || st.visibility === 'hidden') return false;
          const r = el.getBoundingClientRect();
          return r.width > 0 && r.height > 0;
        });
        const overlaps = [];
        for (let i = 0; i < items.length; i++) {
          const a = items[i].getBoundingClientRect();
          for (let j = i + 1; j < items.length; j++) {
            const b = items[j].getBoundingClientRect();
            const dx = Math.min(a.right, b.right) - Math.max(a.left, b.left);
            const dy = Math.min(a.bottom, b.bottom) - Math.max(a.top, b.top);
            if (dx > 1 && dy > 1) {
              overlaps.push(`${items[i].id || items[i].getAttribute('aria-label') || 'btn#' + i} overlaps ${items[j].id || items[j].getAttribute('aria-label') || 'btn#' + j} (${dx.toFixed(1)}x${dy.toFixed(1)}px)`);
            }
          }
        }
        return overlaps;
      });
      assert.deepEqual(collisions, [], `Zone 1 header overlap at ${width}px: ${collisions.join('; ')}`);
    }
    await page.setViewportSize({ width: 420, height: 760 });

    // 4. Verify zero hardcoded model preset chips & live Test-before-save gate in Settings (connected iframe host)
    const gateSavedModels = [];
    const gateProbedModels = [];
    const gatePage = await browser.newPage({ viewport: { width: 480, height: 760 } });
    await gatePage.exposeFunction('__sgMockCallTool', (name, args) => {
      if (name === 'app_test_model') {
        const id = String(args?.model_id || '');
        gateProbedModels.push(id);
        if (!id || id.includes('bad') || id.includes('nonexistent')) {
          return { ok: false, model: id, backend: 'gemini_api', detail: `models/${id} is not found (HTTP 404)`, latencyMs: 18 };
        }
        return { ok: true, model: id, backend: 'gemini_api', detail: `Verified ${id} (HTTP 200)`, latencyMs: 42 };
      }
      if (name === 'speedgrapher_config') {
        if (args?.action === 'set' && args?.patch?.model) {
          gateSavedModels.push(String(args.patch.model));
        }
        return { action: String(args?.action || 'get'), settings: makeSettingsSnapshot(true) };
      }
      const handlers = createToolHandlers({ bound: true, aiConfigured: true });
      const fn = handlers[name];
      return fn ? fn(args || {}) : { ok: true };
    });
    await gatePage.setContent(`<!doctype html><html><body style="margin:0"><iframe id="app" src="http://127.0.0.1:${port}/" style="width:480px;height:760px;border:0"></iframe><script>
      window.addEventListener('message', async (ev) => {
        const msg = ev.data;
        if (!msg || typeof msg !== 'object' || msg.jsonrpc !== '2.0') return;
        const win = document.getElementById('app').contentWindow;
        if (msg.method === 'ui/initialize') {
          win.postMessage({ jsonrpc: '2.0', id: msg.id, result: { protocolVersion: '2026-01-26', hostInfo: { name: 'smoke-host', version: '1.0' }, hostCapabilities: { serverTools: {}, message: { text: {} }, updateModelContext: { text: {} }, openLinks: {} }, hostContext: { theme: 'light' } } }, '*');
          return;
        }
        if (msg.method === 'tools/call') {
          const out = await window.__sgMockCallTool(msg.params?.name, msg.params?.arguments || {});
          win.postMessage({ jsonrpc: '2.0', id: msg.id, result: { content: [{ type: 'text', text: JSON.stringify(out) }], structuredContent: out } }, '*');
        }
      });
    </script></body></html>`);
    const appFrame = gatePage.frameLocator('#app');
    await appFrame.locator('#btn-settings').waitFor({ state: 'visible', timeout: 5000 });
    await appFrame.locator('#btn-settings').click();
    await appFrame.locator('dialog[open]').waitFor({ state: 'visible', timeout: 5000 });
    await gatePage.waitForTimeout(200);
    const modelUiCheck = await appFrame.locator('body').evaluate(() => ({
      presetButtons: document.querySelectorAll('.kit-model-preset-btn').length,
      presetGroup: Boolean(document.querySelector('.kit-model-presets')),
      inputValue: document.querySelector('.kit-model-input')?.value || '',
      inputPlaceholder: document.querySelector('.kit-model-input')?.placeholder || '',
    }));
    assert.equal(modelUiCheck.presetButtons, 0, 'Settings must render ZERO hardcoded model preset chips');
    assert.equal(modelUiCheck.presetGroup, false, 'Settings must render ZERO model preset group container');
    assert.ok(modelUiCheck.inputValue.length > 0, 'Default model input must be non-empty');
    assert.equal(modelUiCheck.inputValue, modelUiCheck.inputPlaceholder, 'Default model input must match default placeholder');

    // 4a. Attempting to use a corrupt model ID disables Save until Test passes, fails live probe, and NEVER writes to settings
    await appFrame.locator('.kit-model-input').fill('fake-model-bad');
    assert.equal(await appFrame.locator('[data-kit-model-action="save"]').isDisabled(), true, 'Save must stay disabled for unverified custom model ID');
    await appFrame.locator('[data-kit-model-action="test"]').click();
    await appFrame.locator('[data-kit-model-status].kit-status-error').waitFor({ state: 'visible', timeout: 5000 });
    const badStatus = await appFrame.locator('[data-kit-model-status]').textContent();
    assert.match(badStatus || '', /not found/i, `Expected inline 404 error, got: ${badStatus}`);
    assert.equal(await appFrame.locator('[data-kit-model-action="save"]').isDisabled(), true, 'Save must remain disabled after failed Test');
    assert.equal(gateProbedModels.includes('fake-model-bad'), true, 'Test must probe app_test_model');
    assert.equal(gateSavedModels.includes('fake-model-bad'), false, 'Corrupt model ID must NEVER be persisted');

    // 4b. Valid custom model ID passes live Test and persists cleanly on Save
    await appFrame.locator('.kit-model-input').fill('fake-model-alpha');
    await appFrame.locator('[data-kit-model-action="test"]').click();
    await appFrame.locator('[data-kit-model-status].kit-status-success').waitFor({ state: 'visible', timeout: 5000 });
    assert.match((await appFrame.locator('[data-kit-model-status]').textContent()) || '', /Verified fake-model-alpha/i);
    await appFrame.locator('[data-kit-model-action="save"]').click();
    await appFrame.locator('[data-kit-model-status].kit-status-success', { hasText: /Saved fake-model-alpha/i }).waitFor({ state: 'visible', timeout: 5000 });
    assert.equal(gateSavedModels.includes('fake-model-alpha'), true, 'Verified custom model ID must be persisted');
    await gatePage.close();

    // 5. Verify WCAG 2.2 AA contrast under explicit user Light & Dark overrides (data-theme-source="user")
    const contrastReport = await page.evaluate(() => {
      const parseRgb = (cssColor) => {
        const probe = document.createElement('div');
        probe.style.color = cssColor;
        document.body.appendChild(probe);
        const rgb = getComputedStyle(probe).color;
        probe.remove();
        const m = rgb.match(/rgba?\((\d+),\s*(\d+),\s*(\d+)/);
        if (!m) throw new Error(`Cannot parse color: ${cssColor} -> ${rgb}`);
        return [Number(m[1]), Number(m[2]), Number(m[3])];
      };
      const relLum = ([r, g, b]) => {
        const c = [r, g, b].map((v) => {
          const s = v / 255;
          return s <= 0.03928 ? s / 12.92 : ((s + 0.055) / 1.055) ** 2.4;
        });
        return 0.2126 * c[0] + 0.7152 * c[1] + 0.0722 * c[2];
      };
      const ratio = (c1, c2) => {
        const l1 = relLum(parseRgb(c1));
        const l2 = relLum(parseRgb(c2));
        return (Math.max(l1, l2) + 0.05) / (Math.min(l1, l2) + 0.05);
      };
      const results = {};
      for (const mode of ['light', 'dark']) {
        document.documentElement.setAttribute('data-theme', mode);
        document.documentElement.setAttribute('data-theme-source', 'user');
        const cs = getComputedStyle(document.documentElement);
        const bg = cs.getPropertyValue('--ui-bg').trim();
        const surface = cs.getPropertyValue('--ui-surface').trim();
        const container = cs.getPropertyValue('--ui-surface-container').trim();
        const text = cs.getPropertyValue('--ui-text').trim();
        const muted = cs.getPropertyValue('--ui-fg-muted').trim();
        const outline = cs.getPropertyValue('--ui-outline').trim();
        results[mode] = {
          bg,
          surface,
          container,
          outline,
          textOnBg: Number(ratio(text, bg).toFixed(2)),
          mutedOnSurface: Number(ratio(muted, surface).toFixed(2)),
          outlineOnBg: Number(ratio(outline, bg).toFixed(2)),
          outlineOnSurface: Number(ratio(outline, surface).toFixed(2)),
          outlineOnContainer: Number(ratio(outline, container).toFixed(2)),
        };
      }
      return results;
    });
    for (const mode of ['light', 'dark']) {
      const r = contrastReport[mode];
      assert.ok(r.textOnBg >= 4.5, `${mode} user override textOnBg ${r.textOnBg} < 4.5`);
      assert.ok(r.mutedOnSurface >= 4.5, `${mode} user override mutedOnSurface ${r.mutedOnSurface} < 4.5`);
      assert.ok(r.outlineOnBg >= 3.0, `${mode} user override outlineOnBg ${r.outlineOnBg} < 3.0`);
      assert.ok(r.outlineOnSurface >= 3.0, `${mode} user override outlineOnSurface ${r.outlineOnSurface} < 3.0`);
      assert.ok(r.outlineOnContainer >= 3.0, `${mode} user override outlineOnContainer ${r.outlineOnContainer} < 3.0`);
    }
    console.log('User-override WCAG 2.2 AA contrast:', JSON.stringify(contrastReport));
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
