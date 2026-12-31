// Copyright 2026 Google LLC
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

import { createToastRegion } from '@danicat/mcp-app-kit-ui/feedback';

export const MAX_HISTORY_ENTRIES = 100;

export const DEFAULT_TWO_TIER_SETTINGS = {
  theme: 'system',
  defaultMode: 'editor',
  docType: 'auto',
  activeLenses: ['heatmap', 'slop', 'vale'],
  includeLineRanges: true,
  toolbarLayout: 'wrap',
  model: '',
  thinkingLevel: 'LOW',
  valeScope: 'local',
  markdownFileViewer: false,
};

export function createEmptyParagraphBlock(id = 'b-1') {
  return {
    id,
    type: 'paragraph',
    level: 0,
    raw: '',
    baselineRaw: '',
    reviews: [],
    startLine: 1,
    endLine: 1,
    diff: null,
    tournament: null,
    busy: false,
    busyLabel: '',
  };
}

export const state = {
  workspacePath: '',
  needsWorkspace: true,
  hasOpenDocument: true,
  activeDraftId: '',
  recoverableDrafts: [],
  toolbarLayout: 'wrap',
  scratchSessionId: '',
  scratchResourceUri: '',
  worktree: {
    isLinked: false,
    branch: '',
    repo: '',
  },
  homeDir: '',
  recentFiles: [],
  files: [],
  filePath: '',
  hostFileUri: '',
  hostFileName: '',
  hostFileWritable: false,
  hostContextResourceWrite: false,
  mtimeMs: 0,
  fileSize: 0,
  lastDiskContent: '',
  docType: 'auto',
  keyword: '',

  // Host capabilities & context from @modelcontextprotocol/ext-apps
  hostCapabilities: {
    serverTools: true,
    serverResources: false,
    message: false,
    updateModelContext: false,
    openLinks: false,
  },
  displayMode: 'inline',
  availableDisplayModes: [],
  hostLocale: '',
  hostTimeZone: '',

  // 4-Mode Studio Architecture: 'reader' | 'editor' | 'reviewer' | 'raw'
  studioMode: 'editor',

  // Active lenses in Editor/Reviewer Mode
  activeLenses: new Set(['heatmap', 'slop', 'vale']),

  seoPopoverOpen: false,
  settingsPopoverOpen: false,
  authSetupOpen: false,
  aiStateLoaded: false,

  themeMode: 'light', // 'light' | 'dark'
  hostTheme: 'light', // latest theme reported by host context
  userToggledTheme: false,
  includeLineRanges: true,

  // Zone 4 Unified Agent Dock state (Main Coding Agent ONLY)
  attachedContextSummary: '',
  lastAttachedEnvelope: '',
  dockSelection: null,
  dockChips: {
    notes: false,
    selection: false,
    file: true,
  },
  dockLastReviewCount: 0,

  workspaceConfig: {
    workspaceDir: '',
    modelOverride: '',
    thinkingLevel: '',
    valeScope: 'local',
    docType: 'auto',
    keyword: '',
  },

  twoTierSettings: {
    defaults: { ...DEFAULT_TWO_TIER_SETTINGS, activeLenses: [...DEFAULT_TWO_TIER_SETTINGS.activeLenses] },
    global: {},
    workspace: {},
    effective: { ...DEFAULT_TWO_TIER_SETTINGS, activeLenses: [...DEFAULT_TWO_TIER_SETTINGS.activeLenses] },
    overrides: [],
    workspaceBound: false,
    globalPath: '',
    workspacePath: '',
  },

  aiSettings: {
    configured: false,
    backend: 'none',
    detail: '',
    authMode: 'vertex',
    providerLabel: 'Not configured',
    credentialSource: '',
    envPath: '',
    envExists: false,
    project: '',
    location: 'global',
    defaultModel: 'gemini-helium',
    modelOverride: '',
    model: 'gemini-helium',
    thinkingLevel: 'LOW',
    hasApiKey: false,
    remediation: '',
  },
  pendingTournamentBlockId: null,

  valeRulesData: {
    scope: 'global',
    configPath: '',
    globalConfigPath: '',
    localConfigPath: '',
    hasLocalConfig: false,
    rules: [],
    vocabTerms: [],
    globalVocabTerms: [],
    localVocabTerms: [],
    mergedVocabTerms: [],
    filterQuery: '',
    onlyActiveInDoc: false,
  },

  blocks: [createEmptyParagraphBlock('b-1')],
  activeBlockId: null,
  activeBlockOriginalRaw: null,
  highlightedBlockId: null,
  draggedBlockId: null,

  activeCommentBlockId: null,
  editingCommentId: null,
  pendingCommentQuote: '',
  reviewDispatchConfirmation: null,
  reviewChatDispatchConfirmation: null,

  audit: null,
  metrics: { fog: null, slop: null, vale: null, seo: null, geo: null, words: 0, blockHealth: {} },
  spans: [],
  activePopoverSpanId: null,
  popoverPinned: false,

  cmdOpen: false,
  cmdMode: 'default', // 'default' | 'reviews' | 'chat'
  cmdSkill: 'editor',
  cmdBlockId: null,
  cmdReviewId: null,
  cmdSelectedText: '',

  docNavBackStack: [],
  docNavForwardStack: [],
};

export const fileBrowserState = {
  open: false,
  currentDir: '',
  parentDir: '',
  homeDir: '',
  workspaceDir: '',
  directories: [],
  files: [],
  recentFiles: [],
  filterText: '',
  selectedIndex: 0,
  creatingNewFile: false,
  saveDraftMode: false,
  newFileName: '',
};

export const runtime = {
  undoStack: [],
  redoStack: [],
  typingHistoryTimer: null,
  syncDebounceTimer: null,
  draftSaveDebounceTimer: null,
  prefsDebounceTimer: null,
  pollIntervalId: null,
  isPollingDisk: false,
  popoverHideTimer: null,
  reviewDispatchConfirmTimer: null,
  reviewChatDispatchConfirmTimer: null,
  isSyncing: false,
  pendingSyncRequest: null,
  reconcileBlockSeq: 0,
  imageCache: new Map(),
};

export function hasMessageCapability() {
  return Boolean(state.hostCapabilities?.message);
}

export function setHidden(elOrId, hidden) {
  const el = typeof elOrId === 'string' ? document.getElementById(elOrId) : elOrId;
  if (!el) return;
  el.hidden = Boolean(hidden);
  el.classList.toggle('hidden', Boolean(hidden));
}

export function escapeHtml(str) {
  return String(str ?? '')
    .replace(/&/g, '&amp;')
    .replace(/</g, '&lt;')
    .replace(/>/g, '&gt;')
    .replace(/"/g, '&quot;');
}

export function escapeAttr(str) {
  return escapeHtml(str).replace(/'/g, '&#39;');
}

export function pathBasename(p) {
  return String(p || '').split(/[\\/]/).pop() || '';
}

export function pathDirname(p) {
  const str = String(p || '').replace(/\\/g, '/').replace(/\/+$/, '');
  const idx = str.lastIndexOf('/');
  if (idx <= 0) return idx === 0 ? '/' : '';
  return str.slice(0, idx);
}

export function isScratchWorkspacePath(raw) {
  const norm = String(raw || '').trim().replace(/\\/g, '/').toLowerCase();
  if (!norm) return false;
  return /(?:^|\/)plugin_data\/[^/]+\/scratch(?:\/|$)/.test(norm);
}

export function countWordsInText(text) {
  if (!text || typeof text !== 'string') return 0;
  const trimmed = text.trim();
  return trimmed ? trimmed.split(/\s+/).length : 0;
}

export function parseColorLuminance(cssColor) {
  if (!cssColor) return null;
  const s = cssColor.trim();
  const hexMatch = /^#([0-9a-f]{3}|[0-9a-f]{6})$/i.exec(s);
  if (hexMatch) {
    const h = hexMatch[1];
    const r = h.length === 3 ? parseInt(h[0] + h[0], 16) : parseInt(h.slice(0, 2), 16);
    const g = h.length === 3 ? parseInt(h[1] + h[1], 16) : parseInt(h.slice(2, 4), 16);
    const b = h.length === 3 ? parseInt(h[2] + h[2], 16) : parseInt(h.slice(4, 6), 16);
    return (0.299 * r + 0.587 * g + 0.114 * b) / 255;
  }
  const rgbMatch = /rgba?\(\s*(\d+)\s*,\s*(\d+)\s*,\s*(\d+)/i.exec(s);
  if (rgbMatch) {
    const r = Number(rgbMatch[1]);
    const g = Number(rgbMatch[2]);
    const b = Number(rgbMatch[3]);
    return (0.299 * r + 0.587 * g + 0.114 * b) / 255;
  }
  return null;
}

export function formatTimestampForHost(input = new Date()) {
  const date = input instanceof Date ? input : new Date(input);
  if (Number.isNaN(date.getTime())) {
    return String(input || '');
  }
  try {
    const opts = {
      year: 'numeric',
      month: '2-digit',
      day: '2-digit',
      hour: '2-digit',
      minute: '2-digit',
      hour12: false,
      ...(state.hostTimeZone ? { timeZone: state.hostTimeZone } : {}),
    };
    const locale = state.hostLocale || undefined;
    return new Intl.DateTimeFormat(locale, opts).format(date);
  } catch {
    return date.toISOString().slice(0, 16).replace('T', ' ');
  }
}

export function detectIdeThemeMode() {
  const inlineBg = document.documentElement.style.getPropertyValue('--color-background-primary').trim();
  const lum = parseColorLuminance(inlineBg);
  if (lum !== null) {
    return lum > 0.55 ? 'light' : 'dark';
  }
  const docTheme = document.documentElement.getAttribute('data-theme');
  if (docTheme === 'dark' || docTheme === 'light') {
    return docTheme;
  }
  return window.matchMedia?.('(prefers-color-scheme: dark)').matches ? 'dark' : 'light';
}

export function applyThemeMode(mode, source = state.userToggledTheme ? 'user' : 'host') {
  const next = mode === 'dark' ? 'dark' : 'light';
  const nextSource = source === 'user' ? 'user' : 'host';
  state.themeMode = next;
  document.documentElement.setAttribute('data-theme-source', nextSource);
}

let toastRegion = null;

function ensureToastRegion() {
  if (typeof document === 'undefined' || !document.body) return null;
  if (!toastRegion) {
    toastRegion = createToastRegion({
      ariaLabel: 'Notifications',
      bottomOffsetPx: 108,
    });
  }
  return toastRegion;
}

export function showError(message) {
  const clean = String(message || 'Unknown error');
  const liveEl = document.getElementById('toolbar-live-status');
  if (liveEl) liveEl.textContent = clean;
  const region = ensureToastRegion();
  if (region) {
    region.show({
      id: 'studio-error',
      tone: 'danger',
      title: 'Error',
      message: clean,
      durationMs: 0,
    });
  }
}

export function clearError() {
  toastRegion?.dismiss('studio-error');
}

export function showStudioToast(message, options = {}) {
  const clean = String(message || '').trim();
  if (!clean) return;
  const liveEl = document.getElementById('toolbar-live-status');
  if (liveEl) liveEl.textContent = clean;
  const region = ensureToastRegion();
  if (region) {
    region.show({
      id: options.id || 'studio-status',
      tone: options.tone || 'info',
      title: options.title,
      message: clean,
      durationMs: typeof options.durationMs === 'number' ? options.durationMs : 3000,
    });
  }
}

export function setSyncStatus(mode, label) {
  const dot = document.getElementById('sync-dot');
  if (dot) {
    dot.dataset.state = mode || 'idle';
  }
  const pill = document.getElementById('active-file-pill');
  if (pill && label) {
    const fileTitle = state.filePath || 'Open or switch Markdown file';
    pill.setAttribute('data-kit-tooltip', `${fileTitle} · ${label}`);
  }
}
