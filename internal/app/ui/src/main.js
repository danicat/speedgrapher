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
  applyHostStyleVariables,
} from '@modelcontextprotocol/ext-apps';
import {
  state,
  fileBrowserState,
  runtime,
  countWordsInText,
  detectIdeThemeMode,
  applyThemeMode,
  setSyncStatus,
  showError,
  clearError,
} from './modules/state.js';
import { setMcpAppInstance, callMcpTool } from './modules/api.js';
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
  switchSettingsTab,
  setValeSettingsScope,
  renderValeRulesTab,
  addTermToValeVocab,
  renderSettingsPopover,
  saveStudioAiSettings,
  scheduleHideLensPopover,
  hideLensPopover,
} from './modules/popovers.js';
import { closeCommentPopover } from './modules/comments.js';
import {
  dispatchReviewCommentsToAgent,
  openReviewResolutionPrompt,
  sendAnnotatedReviewFileToChat,
  openCommandPaletteForBlock,
  openSendToChatPopover,
  dispatchScopedAgentSkill,
  sendContextToMainChat,
} from './modules/ai.js';
import {
  setStudioMode,
  performUndo,
  performRedo,
  renderCanvas,
  exitBlockEditMode,
} from './modules/canvas.js';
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
  navigateToLinkedDocument,
  navigateBackDocument,
  navigateForwardDocument,
  openDocument,
  scheduleDebouncedSync,
  syncDocumentToDisk,
  pollDiskNow,
  scheduleSaveUiPreferences,
} from './modules/sync.js';

window.addEventListener('error', (e) => {
  showError(`Runtime error: ${e.message || e.error || 'Unknown error'}`);
});

window.addEventListener('unhandledrejection', (e) => {
  showError(`Unhandled promise rejection: ${e.reason?.message || e.reason || 'Unknown error'}`);
});

let openSequence = 0;

function applyHostCapabilities(caps) {
  state.hostCapabilities = {
    serverTools: caps?.serverTools !== false,
    message: Boolean(caps?.message),
    updateModelContext: Boolean(caps?.updateModelContext),
    openLinks: Boolean(caps?.openLinks),
  };
  updateFilePickerLabel();
  updateHeaderTelemetry();
  renderCanvas();
}

function applyHostContext(ctx) {
  if (!ctx || typeof ctx !== 'object') return;
  if (ctx.styles?.variables) {
    applyHostStyleVariables(ctx.styles.variables);
  }
  if (!state.userToggledTheme) {
    const nextTheme =
      ctx.theme === 'dark' || ctx.theme === 'light'
        ? ctx.theme
        : detectIdeThemeMode();
    applyDocumentTheme(nextTheme);
    applyThemeMode(nextTheme);
  }
}

async function applyToolPayload(payload, options = {}) {
  if (!payload || typeof payload !== 'object') return;
  const seq = ++openSequence;

  if (typeof payload.workspaceDir === 'string' && payload.workspaceDir) {
    state.workspacePath = payload.workspaceDir;
  } else if (typeof payload.workspace === 'string' && payload.workspace) {
    state.workspacePath = payload.workspace;
  }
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

async function loadInitialAppState() {
  try {
    const res = await callMcpTool('app_get_state', {});
    if (!res || typeof res !== 'object') return;

    if (res.aiSettings) {
      state.aiSettings = { ...state.aiSettings, ...res.aiSettings };
    }
    if (res.workspaceDir && !state.workspacePath) {
      state.workspacePath = res.workspaceDir;
    }
    if (res.homeDir) {
      state.homeDir = res.homeDir;
    }

    const ui = res.uiState || {};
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
      state.userToggledTheme = true;
      applyDocumentTheme(ui.themeMode);
      applyThemeMode(ui.themeMode);
    }
    if (ui.studioMode && openSequence === 0) {
      setStudioMode(ui.studioMode, { skipPersist: true });
    }

    renderSettingsPopover();
    updateFilePickerLabel();
    updateHeaderTelemetry();
    renderCanvas();
  } catch (err) {
    showError(`Failed to load Speedgrapher state: ${err.message}`);
  }
}

function initStudioEvents() {
  const initialTheme = detectIdeThemeMode();
  applyDocumentTheme(initialTheme);
  applyThemeMode(initialTheme);

  window.addEventListener('focus', () => {
    pollDiskNow();
  });

  document.addEventListener('visibilitychange', () => {
    if (!document.hidden) {
      pollDiskNow();
    }
  });

  document.getElementById('btn-theme-toggle')?.addEventListener('click', () => {
    state.userToggledTheme = true;
    const nextTheme = state.themeMode === 'dark' ? 'light' : 'dark';
    applyDocumentTheme(nextTheme);
    applyThemeMode(nextTheme);
    scheduleSaveUiPreferences();
  });

  // 4-Mode Segmented Control (Reader | Editor | Reviewer | Raw)
  document.getElementById('mode-btn-reader')?.addEventListener('click', () => {
    setStudioMode('reader');
  });
  document.getElementById('mode-btn-editor')?.addEventListener('click', () => {
    setStudioMode('editor');
  });
  document.getElementById('mode-btn-reviewer')?.addEventListener('click', () => {
    setStudioMode('reviewer');
  });
  document.getElementById('mode-btn-raw')?.addEventListener('click', () => {
    setStudioMode('raw');
  });

  // Raw Markdown Editor (#raw-markdown-editor) Two-Way Live Sync
  const rawEditor = document.getElementById('raw-markdown-editor');
  if (rawEditor) {
    rawEditor.addEventListener('input', () => {
      if (state.studioMode !== 'raw') return;
      const md = rawEditor.value.replace(/\r\n/g, '\n');
      state.blocks = parseDocumentIntoBlocks(md);
      recomputeBlockLineNumbers();
      state.metrics.words = countWordsInText(md);
      const statsEl = document.getElementById('raw-line-count-badge');
      if (statsEl) {
        const lineCount = md ? md.split('\n').length : 0;
        statsEl.textContent = `${lineCount} lines · ${state.metrics.words} words`;
      }
      updateHeaderTelemetry();
      scheduleTypingHistorySnapshot('Edited Raw Markdown');
      scheduleDebouncedSync('user', 'Edited Raw Markdown');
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

  document.getElementById('btn-nav-back')?.addEventListener('click', () => {
    navigateBackDocument();
  });

  document.getElementById('btn-nav-forward')?.addEventListener('click', () => {
    navigateForwardDocument();
  });

  document.getElementById('btn-new-file')?.addEventListener('click', (e) => {
    e.stopPropagation();
    startNewFile();
  });

  document.getElementById('btn-open-file')?.addEventListener('click', (e) => {
    e.stopPropagation();
    toggleFileBrowserPopover();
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

  document.getElementById('fb-root-home')?.addEventListener('click', () => {
    if (fileBrowserState.homeDir) {
      loadFileBrowserDirectory(fileBrowserState.homeDir);
    }
  });

  const fbInput = document.getElementById('fb-filter-input');
  fbInput?.addEventListener('input', (e) => {
    fileBrowserState.filterText = e.target.value;
    fileBrowserState.selectedIndex = 0;
    renderFileBrowserPopover();
  });

  fbInput?.addEventListener('keydown', async (e) => {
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
      const rawVal = fbInput.value.trim();
      if (rawVal && (rawVal.includes('/') || rawVal.startsWith('~'))) {
        if (/\.(md|markdown)$/i.test(rawVal)) {
          closeFileBrowserPopover();
          await navigateToLinkedDocument(rawVal);
        } else {
          await loadFileBrowserDirectory(rawVal);
        }
        return;
      }
      if (entries[fileBrowserState.selectedIndex]) {
        await activateFileBrowserEntry(entries[fileBrowserState.selectedIndex]);
      } else if (rawVal && /\.(md|markdown)$/i.test(rawVal)) {
        closeFileBrowserPopover();
        await navigateToLinkedDocument(rawVal);
      }
    } else if (e.key === 'Escape') {
      e.preventDefault();
      e.stopPropagation();
      closeFileBrowserPopover();
    }
  });

  document.addEventListener('mousedown', (e) => {
    if (fileBrowserState.open && !e.target.closest('.file-selector-wrap')) {
      closeFileBrowserPopover();
    }
  });

  // Center Editorial Lens Chips (Heatmap, Slop, Vale, Fog) + Second-Plane SEO & GEO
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

  document.getElementById('btn-send-review-agent')?.addEventListener('click', () => {
    if (state.cmdOpen && state.cmdMode === 'reviews') closeAllPopovers();
    else openReviewResolutionPrompt();
  });

  document.getElementById('btn-send-review-chat')?.addEventListener('click', () => {
    sendAnnotatedReviewFileToChat();
  });

  document.getElementById('btn-undo')?.addEventListener('click', () => {
    performUndo();
  });

  document.getElementById('btn-redo')?.addEventListener('click', () => {
    performRedo();
  });

  document.getElementById('btn-send-chat-top')?.addEventListener('click', () => {
    if (state.cmdOpen && state.cmdMode === 'chat') {
      closeAllPopovers();
      return;
    }
    let selText = '';
    if (state.studioMode === 'raw') {
      const rawTa = document.getElementById('raw-markdown-editor');
      if (rawTa && typeof rawTa.selectionStart === 'number' && rawTa.selectionEnd > rawTa.selectionStart) {
        selText = rawTa.value.slice(rawTa.selectionStart, rawTa.selectionEnd).trim();
      }
    } else if (state.activeBlockId) {
      const activeTa = document.querySelector(`.block-editor-textarea[data-block-id="${state.activeBlockId}"]`);
      if (activeTa && typeof activeTa.selectionStart === 'number' && activeTa.selectionEnd > activeTa.selectionStart) {
        selText = activeTa.value.slice(activeTa.selectionStart, activeTa.selectionEnd).trim();
      }
    }
    if (!selText) {
      selText = window.getSelection()?.toString().trim() || '';
    }
    openSendToChatPopover(null, selText);
  });

  document.getElementById('btn-settings')?.addEventListener('click', () => {
    toggleSettingsPopover();
  });

  document.getElementById('btn-close-seo')?.addEventListener('click', () => closeAllPopovers());
  document.getElementById('btn-close-cmd')?.addEventListener('click', () => closeAllPopovers());
  document.getElementById('btn-close-settings')?.addEventListener('click', () => closeAllPopovers());
  document.getElementById('btn-popover-close')?.addEventListener('click', () => hideLensPopover());
  document.getElementById('btn-close-comment-popover')?.addEventListener('click', () => closeCommentPopover());

  document.querySelectorAll('.settings-tab-btn').forEach((btn) => {
    btn.addEventListener('click', () => {
      switchSettingsTab(btn.dataset.settingsTab);
    });
  });

  document.querySelectorAll('.vale-scope-btn').forEach((btn) => {
    btn.addEventListener('click', () => {
      setValeSettingsScope(btn.dataset.valeScope);
    });
  });

  document.getElementById('vale-rules-search')?.addEventListener('input', (e) => {
    state.valeRulesData.filterQuery = e.target.value;
    renderValeRulesTab();
  });

  document.getElementById('vale-filter-active-btn')?.addEventListener('click', () => {
    state.valeRulesData.onlyActiveInDoc = !state.valeRulesData.onlyActiveInDoc;
    renderValeRulesTab();
  });

  document.getElementById('btn-vocab-add')?.addEventListener('click', () => {
    const input = document.getElementById('vocab-new-term-input');
    const term = input?.value.trim() || '';
    if (term) {
      addTermToValeVocab(term);
      input.value = '';
    }
  });

  document.getElementById('vocab-new-term-input')?.addEventListener('keydown', (e) => {
    if (e.key === 'Enter') {
      e.preventDefault();
      const term = e.target.value.trim();
      if (term) {
        addTermToValeVocab(term);
        e.target.value = '';
      }
    }
  });

  document.querySelectorAll('.settings-auth-btn').forEach((btn) => {
    btn.addEventListener('click', () => {
      state.aiSettings.authMode = btn.dataset.authMode === 'apikey' ? 'apikey' : 'vertex';
      renderSettingsPopover();
    });
  });

  document.querySelectorAll('.settings-thinking-btn').forEach((btn) => {
    btn.addEventListener('click', () => {
      state.aiSettings.thinkingLevel = (btn.dataset.thinkingLevel || 'LOW').toUpperCase();
      renderSettingsPopover();
    });
  });

  document.getElementById('btn-save-settings')?.addEventListener('click', () => {
    saveStudioAiSettings(false);
  });

  document.getElementById('btn-clear-apikey')?.addEventListener('click', () => {
    saveStudioAiSettings(true);
  });

  ['settings-project-input', 'settings-location-input', 'settings-apikey-input', 'settings-model-input'].forEach(
    (id) => {
      document.getElementById(id)?.addEventListener('keydown', (e) => {
        if (e.key === 'Enter') {
          e.preventDefault();
          saveStudioAiSettings(false);
        } else if (e.key === 'Escape') {
          e.preventDefault();
          closeAllPopovers();
        }
      });
    }
  );

  document.getElementById('btn-dismiss-error')?.addEventListener('click', () => clearError());

  document.querySelectorAll('.seg-btn[data-doc-type]').forEach((chip) => {
    chip.addEventListener('click', () => {
      state.docType = chip.dataset.docType || 'auto';
      renderSeoAndGeoPopover();
      scheduleSaveUiPreferences();
      syncDocumentToDisk('user', `Set profile to ${state.docType}`);
    });
  });

  const kwInput = document.getElementById('keyword-input');
  kwInput?.addEventListener('change', (e) => {
    state.keyword = e.target.value.trim();
    scheduleSaveUiPreferences();
    syncDocumentToDisk('user', `Updated keyword "${state.keyword}"`);
  });
  kwInput?.addEventListener('keydown', (e) => {
    if (e.key === 'Enter') {
      e.preventDefault();
      state.keyword = e.target.value.trim();
      scheduleSaveUiPreferences();
      syncDocumentToDisk('user', `Updated keyword "${state.keyword}"`);
    }
  });

  document.getElementById('btn-seo-agent-fix')?.addEventListener('click', () => {
    const seoPrompt = `Optimize this document for SEO and GEO with doc_type="${state.docType}" and target keyword="${
      state.keyword || 'technical topic'
    }". Improve heading hierarchy, link hygiene, image alt-text, self-contained section leads, and dual-purpose frontmatter metadata (summary 80–180 chars vs description 120–160 chars).`;
    openCommandPaletteForBlock(null, '', seoPrompt, 'publish');
  });

  const pop = document.getElementById('lens-popover');
  if (pop) {
    pop.addEventListener('mouseenter', () => {
      if (runtime.popoverHideTimer) {
        clearTimeout(runtime.popoverHideTimer);
        runtime.popoverHideTimer = null;
      }
    });
    pop.addEventListener('mouseleave', () => scheduleHideLensPopover());
  }

  const cmdInput = document.getElementById('cmd-input');
  const submitCmdPalette = () => {
    const mode = state.cmdMode;
    const skill = state.cmdSkill || 'draft';
    const blockId = state.cmdBlockId;
    const reviewId = state.cmdReviewId;
    const selectedText = state.cmdSelectedText || '';
    const block = state.blocks.find((b) => b.id === blockId) || null;
    const rawText = cmdInput?.value.trim() || '';

    if (mode === 'chat') {
      closeAllPopovers();
      sendContextToMainChat(block, rawText, selectedText);
      return;
    }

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
      e.preventDefault();
      if (state.cmdMode !== 'chat' && !cmdInput.value.trim()) return;
      submitCmdPalette();
    }
  });

  document.getElementById('btn-cmd-submit')?.addEventListener('click', () => {
    submitCmdPalette();
  });

  document.getElementById('canvas-scroll')?.addEventListener('mousedown', (e) => {
    if (
      !e.target.closest('.lens-popover') &&
      !e.target.closest('mark.lens-span') &&
      !e.target.closest('.block-heatmap-pill')
    ) {
      hideLensPopover();
    }
    if (!e.target.closest('.comment-popover') && !e.target.closest('[data-action="comment"]')) {
      closeCommentPopover();
    }
    if (!state.activeBlockId) return;
    if (e.target.closest('.doc-block.is-editing')) return;
    if (
      e.target.closest('.floating-popover') ||
      e.target.closest('.lens-popover') ||
      e.target.closest('.comment-popover')
    )
      return;
    exitBlockEditMode(state.activeBlockId);
  });

  window.addEventListener('keydown', (e) => {
    const activeTag = document.activeElement?.tagName?.toLowerCase();
    const isInputFocused = activeTag === 'input' || activeTag === 'textarea' || activeTag === 'select';

    if (!isInputFocused && isUndoShortcut(e)) {
      e.preventDefault();
      performUndo();
      return;
    }
    if (!isInputFocused && isRedoShortcut(e)) {
      e.preventDefault();
      performRedo();
      return;
    }
    if (!isInputFocused && (((e.metaKey || e.ctrlKey) && e.key === '[') || (e.altKey && e.key === 'ArrowLeft'))) {
      e.preventDefault();
      navigateBackDocument();
      return;
    }
    if (!isInputFocused && (((e.metaKey || e.ctrlKey) && e.key === ']') || (e.altKey && e.key === 'ArrowRight'))) {
      e.preventDefault();
      navigateForwardDocument();
      return;
    }
    if ((e.metaKey || e.ctrlKey) && (e.key.toLowerCase() === 'k' || e.key.toLowerCase() === 'i')) {
      e.preventDefault();
      if (state.studioMode === 'reader') {
        setStudioMode('editor');
      }
      const selText = window.getSelection()?.toString().trim() || '';
      openCommandPaletteForBlock(state.activeBlockId, selText);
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
      if (state.activeBlockId) {
        exitBlockEditMode(state.activeBlockId);
      }
      closeAllPopovers();
      hideLensPopover();
      closeCommentPopover();
    }
  });
}

async function bootstrap() {
  initStudioEvents();

  const app = new App(
    { name: 'Speedgrapher', version: '0.14.0' },
    {},
    { autoResize: false }
  );
  setMcpAppInstance(app);

  // Register host/tool lifecycle handlers BEFORE app.connect().
  app.ontoolinput = (params) => {
    const toolArgs = params?.arguments;
    if (toolArgs && typeof toolArgs === 'object') {
      applyToolPayload(toolArgs, { fromToolInput: true });
    }
  };

  app.ontoolresult = (result) => {
    if (result?.isError) {
      const msg = (result.content || [])
        .filter((c) => c?.type === 'text')
        .map((c) => c.text)
        .join('\n');
      showError(msg || 'Failed to open Speedgrapher.');
      return;
    }
    if (result?.structuredContent && typeof result.structuredContent === 'object') {
      applyToolPayload(result.structuredContent, { fromToolResult: true });
    }
  };

  app.ontoolcancelled = () => {
    setSyncStatus(state.filePath ? 'synced' : 'idle', 'Cancelled');
  };

  app.onhostcontextchanged = (ctx) => {
    applyHostContext(ctx);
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
