/**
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

import './styles.css';
import {
  App,
  applyDocumentTheme,
  applyHostFonts,
  applyHostStyleVariables,
} from '@modelcontextprotocol/ext-apps';
import {
  state,
  runtime,
  fileBrowserState,
  setHidden,
  countWordsInText,
  detectIdeThemeMode,
  applyThemeMode,
  setSyncStatus,
  showError,
  clearError,
  showStudioToast,
  hasMessageCapability,
} from './modules/state.js';
import {
  setMcpAppInstance,
  callMcpTool,
  sendMessageToChat,
  requestHostDisplayMode,
} from './modules/api.js';
import {
  parseDocumentIntoBlocks,
  recomputeBlockLineNumbers,
  scheduleTypingHistorySnapshot,
  flushPendingHistorySnapshot,
  isUndoShortcut,
  isRedoShortcut,
} from './modules/markdown.js';
import {
  updateHeaderTelemetry,
  closeAllPopovers,
  toggleSeoPopover,
  toggleSettingsPopover,
  renderSeoAndGeoPopover,
  setValeSettingsScope,
  renderValeRulesTab,
  addTermToValeVocab,
  renderSettingsPopover,
  saveWorkspaceSettingsPatch,
  saveUiSettingsPatch,
  showLensPopover,
  showBlockDiagnosticPopover,
  scheduleHideLensPopover,
  hideLensPopover,
  openAISetupView,
  closeAISetupView,
  syncAISetupGateVisibility,
  applyAuthSettingsPayload,
  setAISetupTab,
  setAISetupStatus,
} from './modules/popovers.js';
import { openCommentPopoverForBlock, closeCommentPopover } from './modules/comments.js';
import {
  dispatchReviewCommentsToAgent,
  openReviewResolutionPrompt,
  openCommandPaletteForBlock,
  dispatchScopedAgentSkill,
  launchVariantTournamentForBlock,
} from './modules/ai.js';
import {
  setStudioMode,
  performUndo,
  performRedo,
  renderCanvas,
  exitBlockEditMode,
  createBusyBannerElement,
  createInlineDiffCard,
  createTournamentCard,
} from './modules/canvas.js';
import {
  configureWysiwygCallbacks,
  closeEditorPopovers,
  getActiveEditorBlockId,
  getActiveEditorSelectionText,
} from './modules/editor.js';
import {
  updateFilePickerLabel,
  startNewFile,
  closeFileBrowserPopover,
  toggleFileBrowserPopover,
  toggleNewFileBar,
  openSaveDraftPrompt,
  openSaveAsPrompt,
  createNewDocument,
  loadFileBrowserDirectory,
  getFilteredFileBrowserEntries,
  renderFileBrowserPopover,
  activateFileBrowserEntry,
  closeCurrentDocument,
  handleMarkdownLinkClick,
  navigateToLinkedDocument,
  navigateBackDocument,
  navigateForwardDocument,
  openDocument,
  scheduleDebouncedSync,
  syncDocumentToDisk,
  pollDiskNow,
  scheduleSaveUiPreferences,
  flushPendingSyncAndStopPolling,
} from './modules/sync.js';
import {
  bindAgentDockEvents,
  configureAgentDockCallbacks,
  renderAgentDock,
  setDockSelection,
  stagePassageToAgentDock,
} from './modules/agent-dock.js';
import { initStudioTooltips, setElementTooltip } from './modules/tooltips.js';

window.addEventListener('error', (e) => {
  showError(`Runtime error: ${e.message || e.error || 'Unknown error'}`);
});

window.addEventListener('unhandledrejection', (e) => {
  if (e.reason?.isCanceled || e.reason?.name === 'AbortError') {
    e.preventDefault();
    return;
  }
  showError(`Unhandled promise rejection: ${e.reason?.message || e.reason || 'Unknown error'}`);
});

let openSequence = 0;

function syncDisplayModeButton() {
  const btn = document.getElementById('btn-display-mode');
  if (!btn) return;
  const canFullscreen = Array.isArray(state.availableDisplayModes) && state.availableDisplayModes.includes('fullscreen');
  setHidden(btn, !canFullscreen);
  if (!canFullscreen) return;
  const isFullscreen = state.displayMode === 'fullscreen';
  setHidden('display-mode-expand-icon', isFullscreen);
  setHidden('display-mode-collapse-icon', !isFullscreen);
  setElementTooltip(btn, isFullscreen ? 'Exit Fullscreen' : 'Fullscreen', '', 'bottom');
}

function applyHostCapabilities(caps) {
  state.hostCapabilities = {
    serverTools: caps?.serverTools !== false,
    serverResources: Boolean(caps?.serverResources),
    message: Boolean(caps?.message),
    updateModelContext: Boolean(caps?.updateModelContext),
    openLinks: Boolean(caps?.openLinks),
  };
  updateFilePickerLabel();
  updateHeaderTelemetry();
  renderAgentDock();
  renderCanvas();
}

function applyHostContext(ctx) {
  if (!ctx || typeof ctx !== 'object') return;
  if (ctx.styles?.variables) {
    applyHostStyleVariables(ctx.styles.variables);
  }
  if (ctx.styles?.css?.fonts) {
    applyHostFonts(ctx.styles.css.fonts);
  }
  if (typeof ctx.locale === 'string' && ctx.locale) {
    state.hostLocale = ctx.locale;
  }
  if (typeof ctx.timeZone === 'string' && ctx.timeZone) {
    state.hostTimeZone = ctx.timeZone;
  }
  if (typeof ctx.displayMode === 'string' && ctx.displayMode) {
    state.displayMode = ctx.displayMode;
  }
  if (Array.isArray(ctx.availableDisplayModes)) {
    state.availableDisplayModes = ctx.availableDisplayModes;
  }
  syncDisplayModeButton();

  const detectedHostTheme =
    ctx.theme === 'dark' || ctx.theme === 'light'
      ? ctx.theme
      : detectIdeThemeMode();
  state.hostTheme = detectedHostTheme;
  if (!state.userToggledTheme) {
    applyDocumentTheme(detectedHostTheme);
    applyThemeMode(detectedHostTheme, 'host');
  }
}

function renderToolInputLoading(payload) {
  if (!payload || typeof payload !== 'object') return;
  const targetPath = String(payload.path || payload.file || '').trim();
  const baseName = targetPath ? targetPath.split(/[\\/]/).pop() : '';
  setSyncStatus('syncing', baseName ? `Opening ${baseName}…` : 'Opening…');
  if (baseName) {
    const labelEl = document.getElementById('active-file-label');
    if (labelEl) labelEl.textContent = baseName;
  }
}

function cancelWorkspaceBindWait() {
  if (runtime.bindAbortController) {
    runtime.bindAbortController.abort(new DOMException('Workspace bound', 'AbortError'));
    runtime.bindAbortController = null;
  }
  state.connectingWorkspace = false;
  state.bindStatusText = '';
  state.bindStatusIsError = false;
}

function applyWorktreeInfo(wt) {
  if (wt && typeof wt === 'object') {
    state.worktree = {
      isLinked: Boolean(wt.isLinked),
      branch: String(wt.branch || ''),
      repo: String(wt.repo || ''),
    };
  }
}

function generateBindToken() {
  const bytes = new Uint8Array(24);
  crypto.getRandomValues(bytes);
  return Array.from(bytes, (b) => b.toString(16).padStart(2, '0')).join('');
}

async function handleConnectWorkspaceClick() {
  if (state.connectingWorkspace) return;
  if (!hasMessageCapability()) {
    state.bindStatusText = 'Chat messaging is unavailable here. Ask the agent in chat to open your project in Speedgrapher.';
    state.bindStatusIsError = true;
    renderCanvas();
    return;
  }

  clearError();
  const bindToken = generateBindToken();
  const controller = new AbortController();
  runtime.bindAbortController = controller;
  state.connectingWorkspace = true;
  state.bindStatusText = 'Waiting for the coding agent to connect this workspace…';
  state.bindStatusIsError = false;
  renderCanvas();

  try {
    const envelope = [
      '[Speedgrapher · Connect Workspace]',
      "Please connect Speedgrapher to this conversation's active workspace.",
      `Context: bind_token=${bindToken}`,
    ].join('\n');
    await sendMessageToChat(envelope);

    const maxBursts = 4;
    for (let attempt = 0; attempt < maxBursts; attempt++) {
      if (controller.signal.aborted || (!state.needsWorkspace && state.workspacePath)) {
        return;
      }
      const res = await callMcpTool(
        'app_wait_workspace_bind',
        { bind_token: bindToken, timeout_ms: 12000 },
        { timeoutMs: 18000, signal: controller.signal }
      );
      if (controller.signal.aborted || (!state.needsWorkspace && state.workspacePath)) {
        return;
      }
      if (res?.bound && res?.workspaceDir) {
        cancelWorkspaceBindWait();
        state.workspacePath = res.workspaceDir;
        state.needsWorkspace = false;
        applyWorktreeInfo(res.worktree);
        if (res.state && typeof res.state === 'object') {
          applyAppStateResponse(res.state);
        } else {
          await loadInitialAppState();
        }
        return;
      }
    }

    if (!controller.signal.aborted && (state.needsWorkspace || !state.workspacePath)) {
      state.connectingWorkspace = false;
      runtime.bindAbortController = null;
      state.bindStatusText =
        'Workspace connection timed out. Click Connect Workspace to retry, or open the Speedgrapher card in chat.';
      state.bindStatusIsError = true;
      renderCanvas();
    }
  } catch (err) {
    if (err?.isCanceled || err?.name === 'AbortError' || controller.signal.aborted) {
      return;
    }
    state.connectingWorkspace = false;
    runtime.bindAbortController = null;
    state.bindStatusText = `Could not connect workspace: ${err.message}. Click Connect Workspace to retry.`;
    state.bindStatusIsError = true;
    renderCanvas();
  }
}

async function applyToolPayload(payload, options = {}) {
  if (!payload || typeof payload !== 'object') return;
  const seq = ++openSequence;

  const incomingWs =
    (typeof payload.workspaceDir === 'string' && payload.workspaceDir) ||
    (typeof payload.workspace === 'string' && payload.workspace) ||
    '';
  const wasUnbound = state.needsWorkspace || !state.workspacePath;

  if (incomingWs) {
    cancelWorkspaceBindWait();
    state.workspacePath = incomingWs;
    state.needsWorkspace = false;
  } else if (payload.needsWorkspace === true && !state.workspacePath) {
    state.needsWorkspace = true;
  }

  applyWorktreeInfo(payload.worktree);

  if (Array.isArray(payload.recentFiles)) {
    state.recentFiles = payload.recentFiles;
  }

  const targetMode = typeof payload.mode === 'string' && payload.mode ? payload.mode.toLowerCase() : '';
  const targetDocType = typeof (payload.docType ?? payload.doc_type) === 'string'
    ? (payload.docType ?? payload.doc_type)
    : '';
  const targetKeyword = typeof payload.keyword === 'string' ? payload.keyword : '';

  if (targetDocType) {
    state.docType = targetDocType;
  }
  if (targetKeyword) {
    state.keyword = targetKeyword;
    const kwInput = document.getElementById('keyword-input');
    if (kwInput) kwInput.value = state.keyword;
  }
  if (targetMode && !options.skipModeApply) {
    setStudioMode(targetMode, { skipPersist: true });
  }

  if (wasUnbound && incomingWs) {
    await loadInitialAppState();
  }

  const targetPath = String(payload.path || payload.file || '').trim();
  if (targetPath && targetPath !== state.filePath) {
    await openDocument(targetPath, {
      targetMode: targetMode || undefined,
      docType: targetDocType || undefined,
      keyword: targetKeyword || undefined,
    });
  } else if (targetPath && targetPath === state.filePath && options.fromToolResult) {
    await pollDiskNow();
  } else if (!state.filePath && seq === openSequence) {
    updateFilePickerLabel();
    updateHeaderTelemetry();
    renderCanvas();
  }
}

function applyAppStateResponse(res) {
  if (!res || typeof res !== 'object') return;

  if (res.aiSettings || res.auth || res.env_path) {
    applyAuthSettingsPayload(res);
    state.aiStateLoaded = true;
  }
  if (res.workspaceConfig) {
    state.workspaceConfig = { ...state.workspaceConfig, ...res.workspaceConfig };
    if (res.workspaceConfig.valeScope === 'local' || res.workspaceConfig.valeScope === 'global') {
      state.valeRulesData.scope = res.workspaceConfig.valeScope;
    }
    if (res.workspaceConfig.docType && state.docType === 'auto') {
      state.docType = res.workspaceConfig.docType;
    }
    if (res.workspaceConfig.keyword && !state.keyword) {
      state.keyword = res.workspaceConfig.keyword;
      const kwInput = document.getElementById('keyword-input');
      if (kwInput) kwInput.value = state.keyword;
    }
  }
  if (res.workspaceDir) {
    cancelWorkspaceBindWait();
    state.workspacePath = res.workspaceDir;
    state.needsWorkspace = false;
  } else if (res.needsWorkspace === true && !state.workspacePath) {
    state.needsWorkspace = true;
  }
  applyWorktreeInfo(res.worktree);
  if (res.homeDir) {
    state.homeDir = res.homeDir;
  }

  const ui = res.uiState || {};
  if (typeof ui.includeLineRanges === 'boolean') {
    state.includeLineRanges = ui.includeLineRanges;
  }
  if (Array.isArray(ui.recentFiles) && state.recentFiles.length === 0) {
    state.recentFiles = ui.recentFiles;
  }
  if (Array.isArray(ui.activeLenses) && ui.activeLenses.length > 0) {
    state.activeLenses = new Set(ui.activeLenses);
  }
  if (ui.docType && state.docType === 'auto') {
    state.docType = ui.docType;
  }
  if (ui.keyword && !state.keyword) {
    state.keyword = ui.keyword;
    const kwInput = document.getElementById('keyword-input');
    if (kwInput) kwInput.value = state.keyword;
  }
  if ((ui.themeMode === 'dark' || ui.themeMode === 'light') && !state.userToggledTheme) {
    if (ui.themeMode !== state.hostTheme) {
      state.userToggledTheme = true;
      applyDocumentTheme(ui.themeMode);
      applyThemeMode(ui.themeMode, 'user');
    } else {
      state.userToggledTheme = false;
      applyDocumentTheme(state.hostTheme);
      applyThemeMode(state.hostTheme, 'host');
    }
  }
  if (ui.studioMode && openSequence === 0) {
    setStudioMode(ui.studioMode, { skipPersist: true });
  }

  renderSettingsPopover();
  updateFilePickerLabel();
  updateHeaderTelemetry();
  renderAgentDock();
  renderCanvas();
  syncAISetupGateVisibility();
}

async function loadInitialAppState() {
  try {
    const res = await callMcpTool('app_get_state', {
      workspace: state.workspacePath || '',
    });
    applyAuthSettingsPayload(res);
    state.aiStateLoaded = true;
    applyAppStateResponse(res);
  } catch (err) {
    showError(`Failed to load Speedgrapher state: ${err.message}`);
  }
}

function captureBlockCanvasSelection() {
  const canvas = document.getElementById('block-canvas');
  if (!canvas || canvas.hidden) return;
  const sel = window.getSelection();
  if (!sel || sel.isCollapsed) return;
  const text = sel.toString().trim();
  if (!text) return;
  const anchorNode = sel.anchorNode;
  const anchorEl = anchorNode?.nodeType === Node.ELEMENT_NODE ? anchorNode : anchorNode?.parentElement;
  if (!anchorEl || !canvas.contains(anchorEl)) return;
  const blockEl = anchorEl.closest('.doc-block');
  const blockId = blockEl?.dataset?.blockId || null;
  const block = blockId ? state.blocks.find((b) => b.id === blockId) : null;
  setDockSelection({
    blockId: block?.id || null,
    startLine: block?.startLine || 1,
    endLine: block?.endLine || block?.startLine || 1,
    quote: text,
    excerpt: block?.raw || text,
  });
}

function installDialogClosedByFallback(dialog) {
  if (!dialog || 'closedBy' in HTMLDialogElement.prototype) return;
  dialog.addEventListener('click', (event) => {
    if (event.target !== dialog) return;
    const rect = dialog.getBoundingClientRect();
    const inside =
      rect.top <= event.clientY &&
      event.clientY <= rect.top + rect.height &&
      rect.left <= event.clientX &&
      event.clientX <= rect.left + rect.width;
    if (!inside) {
      dialog.close();
    }
  });
}

function initStudioEvents() {
  initStudioTooltips();
  bindAgentDockEvents();

  const initialTheme = detectIdeThemeMode();
  state.hostTheme = initialTheme;
  applyDocumentTheme(initialTheme);
  applyThemeMode(initialTheme, 'host');

  window.addEventListener('focus', () => {
    pollDiskNow();
  });

  document.addEventListener('visibilitychange', () => {
    if (!document.hidden) {
      pollDiskNow();
    }
  });

  // Track text selection inside Reader & Reviewer modes for Zone 4 Context Tray
  const blockCanvas = document.getElementById('block-canvas');
  blockCanvas?.addEventListener('mouseup', () => captureBlockCanvasSelection());
  blockCanvas?.addEventListener('keyup', () => captureBlockCanvasSelection());

  document.getElementById('btn-display-mode')?.addEventListener('click', async () => {
    const nextMode = state.displayMode === 'fullscreen' ? 'inline' : 'fullscreen';
    try {
      const res = await requestHostDisplayMode(nextMode);
      state.displayMode = res?.mode || nextMode;
      syncDisplayModeButton();
    } catch {
      // Host declined display mode transition.
    }
  });

  // Zone 1: Bare Filename Pill & Linked-Worktree Branch Cue toggle inline File Switcher drawer
  document.getElementById('active-file-pill')?.addEventListener('click', (e) => {
    e.stopPropagation();
    toggleFileBrowserPopover();
  });
  document.getElementById('worktree-branch-cue')?.addEventListener('click', (e) => {
    e.stopPropagation();
    toggleFileBrowserPopover();
  });
  document.getElementById('btn-connect-workspace')?.addEventListener('click', (e) => {
    e.stopPropagation();
    handleConnectWorkspaceClick();
  });
  document.getElementById('btn-close-file-drawer')?.addEventListener('click', () => {
    closeFileBrowserPopover();
  });

  // Zone 1: 4-Mode Custom-SVG Icon Palette (Reader | Editor | Reviewer | Raw)
  document.getElementById('mode-btn-reader')?.addEventListener('click', () => setStudioMode('reader'));
  document.getElementById('mode-btn-editor')?.addEventListener('click', () => setStudioMode('editor'));
  document.getElementById('mode-btn-reviewer')?.addEventListener('click', () => setStudioMode('reviewer'));
  document.getElementById('mode-btn-raw')?.addEventListener('click', () => setStudioMode('raw'));

  // Raw Markdown Editor (#raw-markdown-editor) Two-Way Live Sync
  const rawEditor = document.getElementById('raw-markdown-editor');
  if (rawEditor) {
    rawEditor.addEventListener('input', () => {
      if (state.studioMode !== 'raw') return;
      const md = rawEditor.value.replace(/\r\n/g, '\n');
      state.blocks = parseDocumentIntoBlocks(md);
      recomputeBlockLineNumbers();
      state.metrics.words = countWordsInText(md);
      updateHeaderTelemetry();
      scheduleTypingHistorySnapshot('Edited Raw Markdown');
      scheduleDebouncedSync('user', 'Edited Raw Markdown');
    });

    rawEditor.addEventListener('mouseup', () => {
      if (rawEditor.selectionEnd > rawEditor.selectionStart) {
        const selText = rawEditor.value.slice(rawEditor.selectionStart, rawEditor.selectionEnd).trim();
        if (selText) {
          const before = rawEditor.value.slice(0, rawEditor.selectionStart);
          const startLine = before.split('\n').length;
          const endLine = startLine + selText.split('\n').length - 1;
          setDockSelection({ blockId: null, startLine, endLine, quote: selText, excerpt: selText });
        }
      }
    });

    rawEditor.addEventListener('keydown', (e) => {
      if (isUndoShortcut(e)) {
        e.preventDefault();
        e.stopPropagation();
        performUndo();
        return;
      }
      if (isRedoShortcut(e)) {
        e.preventDefault();
        e.stopPropagation();
        performRedo();
        return;
      }
      if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === 's') {
        e.preventDefault();
        flushPendingHistorySnapshot('Saved Raw Markdown');
        if (!state.filePath) {
          openSaveDraftPrompt();
        } else {
          syncDocumentToDisk('user', 'Saved Raw Markdown');
        }
      }
    });
  }

  document.getElementById('btn-nav-back')?.addEventListener('click', () => navigateBackDocument());
  document.getElementById('btn-nav-forward')?.addEventListener('click', () => navigateForwardDocument());

  document.getElementById('btn-new-file')?.addEventListener('click', (e) => {
    e.stopPropagation();
    startNewFile();
  });

  document.getElementById('btn-save-file')?.addEventListener('click', (e) => {
    e.stopPropagation();
    flushPendingHistorySnapshot('Saved');
    if (!state.filePath) {
      openSaveDraftPrompt();
    } else {
      syncDocumentToDisk('user', 'Saved');
    }
  });

  document.getElementById('btn-save-as-file')?.addEventListener('click', (e) => {
    e.stopPropagation();
    flushPendingHistorySnapshot('Save As');
    openSaveAsPrompt();
  });

  document.getElementById('btn-close-file')?.addEventListener('click', (e) => {
    e.stopPropagation();
    closeFileBrowserPopover();
    closeCurrentDocument();
  });

  document.getElementById('btn-empty-open-file')?.addEventListener('click', (e) => {
    e.stopPropagation();
    toggleFileBrowserPopover(true);
  });

  document.getElementById('btn-empty-new-file')?.addEventListener('click', (e) => {
    e.stopPropagation();
    startNewFile();
  });

  document.getElementById('fb-btn-create-confirm')?.addEventListener('click', (e) => {
    e.stopPropagation();
    const inputEl = document.getElementById('fb-new-file-input');
    createNewDocument(inputEl?.value || '', fileBrowserState.currentDir);
  });

  document.getElementById('fb-btn-create-cancel')?.addEventListener('click', (e) => {
    e.stopPropagation();
    toggleNewFileBar(false);
  });

  const fbNewInput = document.getElementById('fb-new-file-input');
  fbNewInput?.addEventListener('keydown', (e) => {
    if (e.isComposing || e.keyCode === 229) return;
    if (e.key === 'Enter') {
      e.preventDefault();
      e.stopPropagation();
      createNewDocument(fbNewInput.value, fileBrowserState.currentDir);
    } else if (e.key === 'Escape') {
      e.preventDefault();
      e.stopPropagation();
      toggleNewFileBar(false);
    }
  });

  document.getElementById('fb-btn-up')?.addEventListener('click', () => {
    if (fileBrowserState.parentDir) {
      loadFileBrowserDirectory(fileBrowserState.parentDir);
    }
  });

  document.getElementById('fb-root-workspace')?.addEventListener('click', () => {
    if (fileBrowserState.workspaceDir) {
      loadFileBrowserDirectory(fileBrowserState.workspaceDir);
    }
  });

  const fbInput = document.getElementById('fb-filter-input');
  fbInput?.addEventListener('input', (e) => {
    fileBrowserState.filterText = e.target.value;
    fileBrowserState.selectedIndex = 0;
    renderFileBrowserPopover();
  });

  fbInput?.addEventListener('keydown', async (e) => {
    if (e.isComposing || e.keyCode === 229) return;
    const entries = getFilteredFileBrowserEntries();
    if (e.key === 'ArrowDown') {
      e.preventDefault();
      if (entries.length > 0) {
        fileBrowserState.selectedIndex = (fileBrowserState.selectedIndex + 1) % entries.length;
        renderFileBrowserPopover();
      }
    } else if (e.key === 'ArrowUp') {
      e.preventDefault();
      if (entries.length > 0) {
        fileBrowserState.selectedIndex = (fileBrowserState.selectedIndex - 1 + entries.length) % entries.length;
        renderFileBrowserPopover();
      }
    } else if (e.key === 'Backspace' && !fbInput.value && fileBrowserState.parentDir) {
      e.preventDefault();
      await loadFileBrowserDirectory(fileBrowserState.parentDir);
    } else if (e.key === 'Enter') {
      e.preventDefault();
      if (entries[fileBrowserState.selectedIndex]) {
        await activateFileBrowserEntry(entries[fileBrowserState.selectedIndex]);
      }
    } else if (e.key === 'Escape') {
      e.preventDefault();
      e.stopPropagation();
      closeFileBrowserPopover();
    }
  });

  // Zone 2: Editorial Lenses & SEO Drawer Toggle
  document.querySelectorAll('.lens-chip').forEach((btn) => {
    btn.addEventListener('click', () => {
      const lens = btn.dataset.lens;
      if (lens === 'seo') {
        toggleSeoPopover();
        return;
      }
      if (state.activeLenses.has(lens)) {
        state.activeLenses.delete(lens);
      } else {
        state.activeLenses.add(lens);
      }
      updateHeaderTelemetry();
      renderCanvas();
      scheduleSaveUiPreferences();
    });
  });

  document.getElementById('btn-local-ai-rewrite')?.addEventListener('click', () => {
    if (state.cmdOpen && state.cmdMode === 'default') {
      closeAllPopovers();
      return;
    }
    const blockId = getActiveEditorBlockId() || state.activeBlockId;
    const selText = getActiveEditorSelectionText() || window.getSelection()?.toString().trim() || '';
    openCommandPaletteForBlock(blockId, selText);
  });

  document.getElementById('btn-send-review-agent')?.addEventListener('click', () => {
    if (state.cmdOpen && state.cmdMode === 'reviews') closeAllPopovers();
    else openReviewResolutionPrompt();
  });

  document.getElementById('btn-undo')?.addEventListener('click', () => performUndo());
  document.getElementById('btn-redo')?.addEventListener('click', () => performRedo());

  // Sole Sanctioned Popup: Native <dialog closedby="any"> Settings
  const settingsDialog = document.getElementById('settings-dialog');
  installDialogClosedByFallback(settingsDialog);
  settingsDialog?.addEventListener('close', () => {
    state.settingsPopoverOpen = false;
  });

  document.getElementById('btn-settings')?.addEventListener('click', () => {
    toggleSettingsPopover();
  });
  document.getElementById('btn-close-settings')?.addEventListener('click', () => {
    toggleSettingsPopover(false);
  });
  document.getElementById('btn-done-settings')?.addEventListener('click', () => {
    toggleSettingsPopover(false);
  });

  // Configure AI support (2-tab centered gate with anti-auto-close guard)
  document.getElementById('btn-configure-ai')?.addEventListener('click', () => openAISetupView());
  document.getElementById('btn-ai-setup-close')?.addEventListener('click', () => {
    if (!state.aiSettings?.configured) return;
    closeAISetupView();
  });
  document.getElementById('ai-tab-enterprise')?.addEventListener('click', () => setAISetupTab('enterprise'));
  document.getElementById('ai-tab-apikey')?.addEventListener('click', () => setAISetupTab('apikey'));

  document.getElementById('btn-ai-ent-save')?.addEventListener('click', async () => {
    state.authSetupOpen = true;
    const project = (document.getElementById('ai-setup-project')?.value || '').trim();
    const location = (document.getElementById('ai-setup-location')?.value || 'global').trim() || 'global';
    const saveBtn = document.getElementById('btn-ai-ent-save');
    const contBtn = document.getElementById('btn-ai-ent-continue');
    if (!project) {
      setAISetupStatus('enterprise', 'Enter your Google Cloud Project ID first.', 'error');
      return;
    }
    if (saveBtn) saveBtn.disabled = true;
    if (contBtn) contBtn.disabled = true;
    try {
      const res = await callMcpTool('app_configure_enterprise_auth', {
        workspace: state.workspacePath || '',
        project,
        location,
      });
      applyAuthSettingsPayload(res);
      state.aiStateLoaded = true;
      renderSettingsPopover();
      updateHeaderTelemetry();
      syncAISetupGateVisibility();
      setAISetupStatus('enterprise', res?.message || 'Saved. Click Test to verify connection.', 'info');
    } catch (err) {
      setAISetupStatus('enterprise', err.message || 'Failed to save configuration.', 'error');
    } finally {
      if (saveBtn) saveBtn.disabled = false;
    }
  });

  async function runAuthProbe({ panel, expectedBackend, triggerBtnId, continueBtnId, pendingMsg, okMsg, failMsg }) {
    state.authSetupOpen = true;
    const triggerBtn = document.getElementById(triggerBtnId);
    const contBtn = document.getElementById(continueBtnId);
    if (triggerBtn) triggerBtn.disabled = true;
    if (contBtn) contBtn.disabled = true;
    setAISetupStatus(panel, pendingMsg, 'info');
    try {
      const res = await callMcpTool('app_refresh_auth', {
        workspace: state.workspacePath || '',
        expected_backend: expectedBackend,
      }, { timeoutMs: 20000 });
      applyAuthSettingsPayload(res);
      state.aiStateLoaded = true;
      renderSettingsPopover();
      updateHeaderTelemetry();
      syncAISetupGateVisibility();
      if (res?.ok) {
        setAISetupStatus(panel, res.message || okMsg, 'ok');
        if (contBtn) contBtn.disabled = false;
      } else {
        setAISetupStatus(panel, res?.message || failMsg, 'error');
      }
    } catch (err) {
      setAISetupStatus(panel, err.message || failMsg, 'error');
    } finally {
      if (triggerBtn) triggerBtn.disabled = false;
    }
  }

  document.getElementById('btn-ai-ent-test')?.addEventListener('click', () =>
    runAuthProbe({
      panel: 'enterprise',
      expectedBackend: 'gemini_enterprise',
      triggerBtnId: 'btn-ai-ent-test',
      continueBtnId: 'btn-ai-ent-continue',
      pendingMsg: 'Testing Gemini Enterprise connection…',
      okMsg: 'Connected to Gemini Enterprise.',
      failMsg: 'Connection test failed.',
    })
  );

  const handleAISetupContinue = () => {
    closeAISetupView();
    if (state.pendingTournamentBlockId && state.aiSettings?.configured) {
      const pendingId = state.pendingTournamentBlockId;
      state.pendingTournamentBlockId = null;
      launchVariantTournamentForBlock(pendingId);
    }
  };

  document.getElementById('btn-ai-ent-continue')?.addEventListener('click', handleAISetupContinue);

  document.getElementById('btn-ai-copy-env-path')?.addEventListener('click', async () => {
    const pathText = (document.getElementById('ai-setup-env-path')?.textContent || '').trim();
    if (!pathText) return;
    try {
      await navigator.clipboard.writeText(pathText);
      showStudioToast('Copied credentials path');
    } catch {
      setAISetupStatus('apikey', `Path: ${pathText}`, 'info');
    }
  });

  document.getElementById('btn-ai-api-refresh')?.addEventListener('click', () =>
    runAuthProbe({
      panel: 'apikey',
      expectedBackend: 'gemini_api',
      triggerBtnId: 'btn-ai-api-refresh',
      continueBtnId: 'btn-ai-api-continue',
      pendingMsg: 'Checking API key connection…',
      okMsg: 'Connected with Gemini API key.',
      failMsg: 'API key check failed.',
    })
  );

  document.getElementById('btn-ai-api-continue')?.addEventListener('click', handleAISetupContinue);

  document.getElementById('btn-close-seo')?.addEventListener('click', () => closeAllPopovers());
  document.getElementById('btn-close-cmd')?.addEventListener('click', () => closeAllPopovers());
  document.getElementById('btn-popover-close')?.addEventListener('click', () => hideLensPopover());
  document.getElementById('btn-close-comment-popover')?.addEventListener('click', () => closeCommentPopover());

  // Settings Dialog: Layer 2 Workspace Overrides (Eager Atomic Auto-Save)
  const settingsModelInput = document.getElementById('settings-model-input');
  settingsModelInput?.addEventListener('change', () => {
    saveWorkspaceSettingsPatch({ modelOverride: settingsModelInput.value.trim() });
  });
  settingsModelInput?.addEventListener('keydown', (e) => {
    if (e.isComposing || e.keyCode === 229) return;
    if (e.key === 'Enter') {
      e.preventDefault();
      saveWorkspaceSettingsPatch({ modelOverride: settingsModelInput.value.trim() });
    }
  });

  document.getElementById('btn-reset-model-override')?.addEventListener('click', () => {
    if (settingsModelInput) settingsModelInput.value = '';
    saveWorkspaceSettingsPatch({ modelOverride: '' });
  });

  document.querySelectorAll('.settings-thinking-btn').forEach((btn) => {
    btn.addEventListener('click', () => {
      const level = (btn.dataset.thinkingLevel || 'LOW').toUpperCase();
      saveWorkspaceSettingsPatch({ thinkingLevel: level });
    });
  });

  document.querySelectorAll('.settings-seo-profile-btn').forEach((btn) => {
    btn.addEventListener('click', () => {
      const dt = btn.dataset.wsDocType || 'auto';
      state.docType = dt;
      renderSeoAndGeoPopover();
      saveWorkspaceSettingsPatch({ docType: dt });
      syncDocumentToDisk('user', `Set SEO profile to ${dt}`);
    });
  });

  const settingsKwInput = document.getElementById('settings-keyword-input');
  settingsKwInput?.addEventListener('change', () => {
    const kw = settingsKwInput.value.trim();
    state.keyword = kw;
    const drawerKw = document.getElementById('keyword-input');
    if (drawerKw) drawerKw.value = kw;
    saveWorkspaceSettingsPatch({ keyword: kw });
    syncDocumentToDisk('user', `Updated keyword "${kw}"`);
  });

  document.querySelectorAll('.vale-scope-btn').forEach((btn) => {
    btn.addEventListener('click', () => setValeSettingsScope(btn.dataset.valeScope));
  });

  document.getElementById('vale-filter-input')?.addEventListener('input', (e) => {
    state.valeRulesData.filterQuery = e.target.value;
    renderValeRulesTab();
  });

  document.getElementById('vale-filter-active-btn')?.addEventListener('click', () => {
    state.valeRulesData.onlyActiveInDoc = !state.valeRulesData.onlyActiveInDoc;
    renderValeRulesTab();
  });

  document.getElementById('btn-add-vocab-term')?.addEventListener('click', () => {
    const input = document.getElementById('vocab-new-term-input');
    const term = input?.value.trim() || '';
    if (term) {
      addTermToValeVocab(term);
      input.value = '';
    }
  });

  document.getElementById('vocab-new-term-input')?.addEventListener('keydown', (e) => {
    if (e.isComposing || e.keyCode === 229) return;
    if (e.key === 'Enter') {
      e.preventDefault();
      const term = e.target.value.trim();
      if (term) {
        addTermToValeVocab(term);
        e.target.value = '';
      }
    }
  });

  // Settings Dialog: Layer 3 Appearance & Handoff (Eager Atomic Auto-Save)
  document.querySelectorAll('.settings-theme-btn').forEach((btn) => {
    btn.addEventListener('click', () => {
      const pref = btn.dataset.themePref || 'host';
      if (pref === 'host') {
        state.userToggledTheme = false;
        applyDocumentTheme(state.hostTheme);
        applyThemeMode(state.hostTheme, 'host');
        saveUiSettingsPatch({ themeMode: '' });
      } else {
        const nextTheme = pref === 'dark' ? 'dark' : 'light';
        state.userToggledTheme = true;
        applyDocumentTheme(nextTheme);
        applyThemeMode(nextTheme, 'user');
        saveUiSettingsPatch({ themeMode: nextTheme });
      }
    });
  });

  document.getElementById('settings-include-lines-check')?.addEventListener('change', (e) => {
    state.includeLineRanges = Boolean(e.target.checked);
    saveUiSettingsPatch({ includeLineRanges: state.includeLineRanges });
  });

  document.getElementById('btn-dismiss-error')?.addEventListener('click', () => clearError());

  // Inline SEO Drawer controls
  document.querySelectorAll('.seg-btn[data-doc-type]').forEach((chip) => {
    chip.addEventListener('click', () => {
      state.docType = chip.dataset.docType || 'auto';
      renderSeoAndGeoPopover();
      saveWorkspaceSettingsPatch({ docType: state.docType });
      syncDocumentToDisk('user', `Set profile to ${state.docType}`);
    });
  });

  const kwInput = document.getElementById('keyword-input');
  const commitDrawerKeyword = () => {
    state.keyword = kwInput?.value.trim() || '';
    saveWorkspaceSettingsPatch({ keyword: state.keyword });
    syncDocumentToDisk('user', `Updated keyword "${state.keyword}"`);
  };
  kwInput?.addEventListener('change', commitDrawerKeyword);
  kwInput?.addEventListener('keydown', (e) => {
    if (e.isComposing || e.keyCode === 229) return;
    if (e.key === 'Enter') {
      e.preventDefault();
      commitDrawerKeyword();
    }
  });

  document.getElementById('btn-seo-agent-fix')?.addEventListener('click', () => {
    const seoPrompt = `Optimize this document for SEO and GEO with doc_type="${state.docType}" and target keyword="${
      state.keyword || 'technical topic'
    }". Improve heading hierarchy, link hygiene, image alt-text, self-contained section leads, and dual-purpose frontmatter metadata (summary 80-180 chars vs description 120-160 chars).`;
    openCommandPaletteForBlock(null, '', seoPrompt, 'readability');
  });

  // Inline Local Gemini AI Bar (#local-ai-bar)
  const cmdInput = document.getElementById('cmd-input');
  const submitCmdPalette = () => {
    const mode = state.cmdMode;
    const skill = state.cmdSkill || 'editor';
    const blockId = state.cmdBlockId;
    const reviewId = state.cmdReviewId;
    const block = state.blocks.find((b) => b.id === blockId) || null;
    const rawText = cmdInput?.value.trim() || '';
    const customText = rawText || 'Review and improve this passage.';
    closeAllPopovers();
    if (mode === 'reviews') {
      dispatchReviewCommentsToAgent({ instruction: customText, blockId, reviewId });
    } else {
      dispatchScopedAgentSkill(skill, block, customText);
    }
  };

  cmdInput?.addEventListener('keydown', (e) => {
    if (e.key === 'Escape') {
      e.preventDefault();
      closeAllPopovers();
      return;
    }
    if (e.key === 'Enter') {
      if (e.isComposing || e.keyCode === 229) return;
      e.preventDefault();
      if (!cmdInput.value.trim()) return;
      submitCmdPalette();
    }
  });

  document.getElementById('btn-cmd-submit')?.addEventListener('click', () => submitCmdPalette());

  document.getElementById('canvas-scroll')?.addEventListener('mousedown', (e) => {
    if (!state.activeBlockId) return;
    if (e.target.closest('.doc-block.is-editing')) return;
    if (e.target.closest('.inline-drawer')) return;
    exitBlockEditMode(state.activeBlockId);
  });

  window.addEventListener('keydown', (e) => {
    const activeTag = document.activeElement?.tagName?.toLowerCase();
    const isInputFocused = activeTag === 'input' || activeTag === 'textarea' || activeTag === 'select';
    const isEditableFocused = Boolean(document.activeElement?.isContentEditable);
    const isTyping = isInputFocused || isEditableFocused;

    if ((e.metaKey || e.ctrlKey) && e.key === ',') {
      e.preventDefault();
      toggleSettingsPopover();
      return;
    }

    if (!isTyping && !e.defaultPrevented && isUndoShortcut(e)) {
      e.preventDefault();
      performUndo();
      return;
    }
    if (!isTyping && !e.defaultPrevented && isRedoShortcut(e)) {
      e.preventDefault();
      performRedo();
      return;
    }
    if (!isTyping && (((e.metaKey || e.ctrlKey) && e.key === '[') || (e.altKey && e.key === 'ArrowLeft'))) {
      e.preventDefault();
      navigateBackDocument();
      return;
    }
    if (!isTyping && (((e.metaKey || e.ctrlKey) && e.key === ']') || (e.altKey && e.key === 'ArrowRight'))) {
      e.preventDefault();
      navigateForwardDocument();
      return;
    }

    // Single-key mode & lens shortcuts when not typing in an editor or input
    if (!isTyping && !e.metaKey && !e.ctrlKey && !e.altKey) {
      const k = e.key.toLowerCase();
      if (k === '1') { setStudioMode('reader'); return; }
      if (k === '2') { setStudioMode('editor'); return; }
      if (k === '3') { setStudioMode('reviewer'); return; }
      if (k === '4') { setStudioMode('raw'); return; }
      if (state.studioMode === 'editor' || state.studioMode === 'reviewer') {
        if (k === 'h' || k === 's' || k === 'v' || k === 'f') {
          const map = { h: 'heatmap', s: 'slop', v: 'vale', f: 'fog' };
          const lens = map[k];
          if (state.activeLenses.has(lens)) state.activeLenses.delete(lens);
          else state.activeLenses.add(lens);
          updateHeaderTelemetry();
          renderCanvas();
          scheduleSaveUiPreferences();
          return;
        }
        if (k === 'g') {
          toggleSeoPopover();
          return;
        }
      }
    }

    if ((e.metaKey || e.ctrlKey) && e.shiftKey && e.key.toLowerCase() === 'k') {
      e.preventDefault();
      if (state.studioMode === 'reader') {
        setStudioMode('editor');
      }
      const bid = getActiveEditorBlockId() || state.activeBlockId;
      const selText = getActiveEditorSelectionText() || window.getSelection()?.toString().trim() || '';
      openCommandPaletteForBlock(bid, selText);
    } else if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === 'n') {
      e.preventDefault();
      startNewFile();
    } else if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === 'o') {
      e.preventDefault();
      toggleFileBrowserPopover(true);
    } else if ((e.metaKey || e.ctrlKey) && e.shiftKey && e.key.toLowerCase() === 's') {
      e.preventDefault();
      flushPendingHistorySnapshot('Save As');
      openSaveAsPrompt();
    } else if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === 's') {
      e.preventDefault();
      flushPendingHistorySnapshot('Saved');
      if (!state.filePath) {
        openSaveDraftPrompt();
      } else {
        syncDocumentToDisk('user', 'Saved');
      }
    } else if (e.key === 'Escape') {
      const gate = document.getElementById('ai-setup-gate');
      if (gate && !gate.hidden) {
        if (state.aiSettings?.configured) {
          closeAISetupView();
        }
        return;
      }
      if (state.activeBlockId) {
        exitBlockEditMode(state.activeBlockId);
      }
      closeAllPopovers();
      closeEditorPopovers();
      hideLensPopover();
      closeCommentPopover();
    }
  });
}

async function bootstrap() {
  configureAgentDockCallbacks({
    onFlushDisk: async (reason) => {
      if (state.filePath) {
        await syncDocumentToDisk('user', reason, { immediate: true });
      }
    },
  });

  configureWysiwygCallbacks({
    onDocumentEdited: () => {
      updateHeaderTelemetry();
      scheduleDebouncedSync('user', 'Edited document');
    },
    onScheduleSync: (src, label) => scheduleDebouncedSync(src, label),
    onShowLensPopover: (anchor, span, pinned) => showLensPopover(anchor, span, pinned),
    onScheduleHideLensPopover: () => scheduleHideLensPopover(),
    onShowBlockDiag: (anchor, block, diag) => showBlockDiagnosticPopover(anchor, block, diag),
    onOpenComment: (blockId, anchor, selText) => openCommentPopoverForBlock(blockId, anchor, selText),
    onOpenAiRewrite: (blockId, selText) => openCommandPaletteForBlock(blockId, selText),
    onLaunchTournament: (blockId) => launchVariantTournamentForBlock(blockId),
    onSendToChat: (blockId, selText) => {
      const block = state.blocks.find((b) => b.id === blockId) || null;
      stagePassageToAgentDock(block, selText, true);
    },
    onSelectionChanged: (blockId, selText) => {
      if (selText) {
        const block = state.blocks.find((b) => b.id === blockId) || null;
        setDockSelection({
          blockId: block?.id || null,
          startLine: block?.startLine || 1,
          endLine: block?.endLine || block?.startLine || 1,
          quote: selText,
          excerpt: block?.raw || selText,
        });
      }
    },
    onFollowLink: (e, linkEl) => handleMarkdownLinkClick(e, linkEl),
    createBusyBanner: (block) => createBusyBannerElement(block),
    createDiffCard: (block, diff) => createInlineDiffCard(block, diff),
    createTournamentCard: (block) => createTournamentCard(block),
  });

  initStudioEvents();

  const app = new App(
    { name: 'Speedgrapher', version: typeof __APP_VERSION__ !== 'undefined' ? __APP_VERSION__ : '0.0.0-dev' },
    {},
    { strict: Boolean(import.meta.env?.DEV) }
  );
  setMcpAppInstance(app);

  // Register host/tool lifecycle listeners BEFORE app.connect().
  app.addEventListener('toolinput', (params) => {
    const toolArgs = params?.arguments;
    if (toolArgs && typeof toolArgs === 'object') {
      renderToolInputLoading(toolArgs);
    }
  });

  app.addEventListener('toolresult', (result) => {
    if (result?.isError) {
      const msg = (result.content || [])
        .filter((c) => c?.type === 'text')
        .map((c) => c.text)
        .join('\n');
      showError(msg || 'Failed to open Speedgrapher.');
      updateFilePickerLabel();
      return;
    }
    if (result?.structuredContent && typeof result.structuredContent === 'object') {
      applyToolPayload(result.structuredContent, { fromToolResult: true });
    }
  });

  app.addEventListener('toolcancelled', () => {
    setSyncStatus(state.filePath ? 'synced' : 'idle', 'Cancelled');
    updateFilePickerLabel();
  });

  app.addEventListener('hostcontextchanged', (ctx) => {
    applyHostContext(ctx);
  });

  app.onteardown = async () => {
    await flushPendingSyncAndStopPolling();
    return {};
  };

  try {
    await app.connect();
  } catch (err) {
    showError(`Failed to connect Speedgrapher to MCP App host: ${err.message}`);
    return;
  }

  applyCapabilitiesSafe(app);
  applyHostContext(app.getHostContext());

  await loadInitialAppState();
}

function applyCapabilitiesSafe(app) {
  try {
    applyHostCapabilities(app.getHostCapabilities());
  } catch (err) {
    showError(`Failed to inspect host capabilities: ${err.message}`);
  }
}

bootstrap();
