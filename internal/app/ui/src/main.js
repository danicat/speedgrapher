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

import '@danicat/mcp-app-kit-ui/tokens.css';
import '@danicat/mcp-app-kit-ui/primitives.css';
import '@danicat/mcp-app-kit-ui/auth-setup.css';
import './styles.css';
import { App } from '@modelcontextprotocol/ext-apps';
import {
  applyThemePreference,
  connectAndBindTheme,
} from '@danicat/mcp-app-kit-ui/theme';
import {
  AuthSetupController,
  createConfigureAISupportDialog,
  openConfigureAISupport,
} from '@danicat/mcp-app-kit-ui/auth-setup';
import { createFolderSwitcher } from '@danicat/mcp-app-kit-ui/folder-switcher';
import { createInlineNoticeBanner } from '@danicat/mcp-app-kit-ui/notice-banner';
import {
  filterDraftsForScope,
  showDraftRecoveryBanner,
} from '@danicat/mcp-app-kit-ui/drafts';
import {
  createZone1FileActions,
  createFilePickerDialog,
} from '@danicat/mcp-app-kit-ui/file-picker';
import {
  createResponsiveToolbar,
  isToolbarLayout,
} from '@danicat/mcp-app-kit-ui/toolbar';
import { getDefaultModalStack } from '@danicat/mcp-app-kit-ui/modal';
import { createSettingsDialog } from '@danicat/mcp-app-kit-ui/settings-dialog';
import {
  state,
  runtime,
  fileBrowserState,
  setHidden,
  pathBasename,
  isScratchWorkspacePath,
  countWordsInText,
  detectIdeThemeMode,
  setSyncStatus,
  showError,
  clearError,
  showStudioToast,
  hasMessageCapability,
} from './modules/state.js';
import {
  setMcpAppInstance,
  callMcpTool,
  isAntigravityFileUri,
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
  renderSettingsPopover,
  refreshSettingsState,
  commitPendingSettings,
  discardPendingSettings,
  onSettingsScopeChanged,
  getCurrentThemePreference,
  applyResolvedThemePreference,
  setThemeBindingHandle,
  saveWorkspaceSettingsPatch,
  showLensPopover,
  showBlockDiagnosticPopover,
  scheduleHideLensPopover,
  hideLensPopover,
  closeAISetupView,
  applyAuthSettingsPayload,
  applyTwoTierSettingsFromPayload,
  setAuthSetupController,
  setAIAuthDialog,
  setSettingsDialog,
  setOnToolbarLayoutChange,
  toAuthStatusSnapshot,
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
  setFilePickerDialog,
  setZone1FileActions,
  setOnDraftBannerCleared,
  listDirectoryForPicker,
  listHomeDirectoryForFolderPicker,
  openRecoverableDraft,
  dismissRecoverableDraft,
  updateFilePickerLabel,
  startNewFile,
  closeFileBrowserPopover,
  toggleFileBrowserPopover,
  openSaveDraftPrompt,
  openSaveAsPrompt,
  createNewDocument,
  closeCurrentDocument,
  handleMarkdownLinkClick,
  navigateBackDocument,
  navigateForwardDocument,
  openDocument,
  openHostFileResource,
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
let authSetupController = null;
let aiAuthDialog = null;
let settingsDialog = null;
let folderSwitcher = null;
let folderPickerDialog = null;
let noticeBanner = null;
let filePickerDialog = null;
let zone1FileActions = null;
let zoneStripToolbar = null;
let formatToolbar = null;
let themeBinding = null;
const sharedModalStack = getDefaultModalStack();

function sanitizeWorkspacePath(raw) {
  const ws = String(raw || '').trim();
  if (!ws || isScratchWorkspacePath(ws)) return '';
  return ws;
}

function applyToolbarLayout(layout) {
  const next = isToolbarLayout(layout) ? layout : 'wrap';
  state.toolbarLayout = next;
  zoneStripToolbar?.setLayout(next);
  formatToolbar?.setLayout(next);
}

function applyRecoverableDrafts(rawDrafts) {
  const list = Array.isArray(rawDrafts) ? rawDrafts : [];
  const normalized = list
    .filter((d) => d && typeof d === 'object')
    .map((d) => ({
      id: String(d.id || d.name || ''),
      name: String(d.name || d.title || d.id || 'Untitled'),
      scope:
        d.scope === 'workspace' || d.scope === 'unbound'
          ? d.scope
          : d.workspace
            ? 'workspace'
            : 'unbound',
      workspace: typeof d.workspace === 'string' ? d.workspace : undefined,
      path: typeof d.path === 'string' ? d.path : undefined,
      size: typeof d.size === 'number' ? d.size : undefined,
      updatedAt: typeof d.updatedAt === 'string' ? d.updatedAt : undefined,
    }));
  const scoped = filterDraftsForScope(normalized, state.workspacePath || '');
  state.recoverableDrafts = scoped;
  if (scoped.length > 0 && noticeBanner) {
    const first = scoped[0];
    if (
      state.activeDraftId &&
      (first.id === state.activeDraftId || first.name === state.activeDraftId)
    ) {
      return;
    }
    showDraftRecoveryBanner(noticeBanner, first, {
      onOpen: (draft) => openRecoverableDraft(draft),
      onDismiss: (draft) => dismissRecoverableDraft(draft),
    });
  }
}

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
    updateModelContext:
      caps?.updateModelContext && typeof caps.updateModelContext === 'object'
        ? caps.updateModelContext
        : Boolean(caps?.updateModelContext),
    openLinks: Boolean(caps?.openLinks),
  };
  updateFilePickerLabel();
  updateHeaderTelemetry();
  renderAgentDock();
  renderCanvas();
}

function handleHostContextChange(ctx) {
  if (!ctx || typeof ctx !== 'object') return;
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
  const canHostResourceWrite = Boolean(ctx['com.google.antigravity/resources']?.write);
  if (canHostResourceWrite !== state.hostContextResourceWrite) {
    state.hostContextResourceWrite = canHostResourceWrite;
    if (state.hostFileUri) {
      state.hostFileWritable = canHostResourceWrite;
      updateFilePickerLabel();
      setStudioMode(state.hostFileWritable ? state.studioMode : 'reader', { skipPersist: true });
    }
  }
  syncDisplayModeButton();

  const detectedHostTheme =
    ctx.theme === 'dark' || ctx.theme === 'light'
      ? ctx.theme
      : detectIdeThemeMode();
  state.hostTheme = detectedHostTheme;
  if (!state.userToggledTheme) {
    state.themeMode = detectedHostTheme;
  }
}

function renderToolInputLoading(payload) {
  if (!payload || typeof payload !== 'object') return;
  if (payload.file && typeof payload.file === 'object' && typeof payload.file.resourceUri === 'string') {
    const fileName = String(payload.file.name || '').trim() || 'document.md';
    setSyncStatus('syncing', `Opening ${fileName}…`);
    const labelEl = document.getElementById('active-file-label');
    if (labelEl) labelEl.textContent = fileName;
    return;
  }
  const targetPath = String(payload.path || payload.file || '').trim();
  const baseName = targetPath ? targetPath.split(/[\\/]/).pop() : '';
  setSyncStatus('syncing', baseName ? `Opening ${baseName}…` : 'Opening…');
  if (baseName) {
    const labelEl = document.getElementById('active-file-label');
    if (labelEl) labelEl.textContent = baseName;
  }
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

function toFolderWorktreeMeta(wt) {
  if (!wt || typeof wt !== 'object') return null;
  if (!wt.branch && !wt.repo && !wt.isLinked) return null;
  return {
    kind: wt.isLinked ? 'linked' : 'primary',
    repoName: String(wt.repo || ''),
    branch: String(wt.branch || ''),
  };
}

function buildFolderStateFromAppState(ws, wt, homeDir) {
  const cleanWs = sanitizeWorkspacePath(ws);
  if (!cleanWs) return null;
  return {
    path: cleanWs,
    homeDir: homeDir || state.homeDir || undefined,
    worktree: toFolderWorktreeMeta(wt),
  };
}

function syncBoundWorkspaceUI({ recordRecent = true } = {}) {
  const ws = sanitizeWorkspacePath(state.workspacePath);
  if (ws !== state.workspacePath) {
    state.workspacePath = ws;
  }
  const bound = Boolean(ws);
  const repoName = state.worktree?.repo || (ws ? pathBasename(ws) : '');
  folderSwitcher?.setFolder(
    buildFolderStateFromAppState(ws, state.worktree, state.homeDir),
    { recordRecent }
  );
  if (folderSwitcher?.triggerButton) {
    if (ws && state.worktree?.isLinked && state.worktree?.branch) {
      setElementTooltip(
        folderSwitcher.triggerButton,
        `Linked worktree: ${repoName} (${state.worktree.branch}) — ${ws}`,
        '',
        'bottom'
      );
    } else if (ws) {
      setElementTooltip(folderSwitcher.triggerButton, `Folder: ${ws}`, '', 'bottom');
    } else {
      setElementTooltip(folderSwitcher.triggerButton, 'Switch folder', '', 'bottom');
    }
  }
  settingsDialog?.setWorkspaceBound(bound, repoName);
  filePickerDialog?.setWorkspaceBound(bound, repoName);
}

async function switchWorkspaceFolder(folderPath) {
  const target = String(folderPath || '').trim();
  if (!target) {
    throw new Error('Choose a folder under your home directory.');
  }
  const res = await callMcpTool('app_get_state', { workspace: target });
  const resolvedWs = sanitizeWorkspacePath(res?.workspaceDir);
  if (!resolvedWs) {
    throw new Error('Could not open that folder. Pick another directory under your home directory.');
  }
  clearError();
  state.workspacePath = resolvedWs;
  state.needsWorkspace = false;
  applyAppStateResponse(res);
  showStudioToast(`Switched folder to ${state.worktree?.repo || pathBasename(resolvedWs)}`, {
    tone: 'success',
  });
  return buildFolderStateFromAppState(resolvedWs, res.worktree, res.homeDir);
}

function browseFolderInDialog() {
  return new Promise((resolve) => {
    let settled = false;
    const finish = (val) => {
      if (settled) return;
      settled = true;
      resolve(val);
    };
    if (folderPickerDialog) {
      folderPickerDialog.destroy();
      folderPickerDialog = null;
    }
    folderPickerDialog = createFilePickerDialog({
      mode: 'folder',
      title: 'Select Folder',
      workspaceBound: false,
      modalStack: sharedModalStack,
      autoCloseOnConfirm: true,
      listDirectory: (dirPath) => listHomeDirectoryForFolderPicker(dirPath),
      onConfirm: async (targetPath) => {
        const nextFolder = await switchWorkspaceFolder(targetPath);
        finish(nextFolder || targetPath);
        return { savedPath: targetPath };
      },
      onCancel: () => finish(null),
      onClose: () => finish(null),
    });
    folderPickerDialog
      .open({
        mode: 'folder',
        title: 'Select Folder',
        initialDir: state.workspacePath || state.homeDir || null,
      })
      .catch((err) => {
        showError(`Could not open folder browser: ${err?.message || 'Unknown error'}`);
        finish(null);
      });
  });
}

function mountFolderSwitcherAndNoticeBanner() {
  const noticeSlot = document.getElementById('notice-banner-slot');
  if (noticeSlot) {
    noticeSlot.innerHTML = '';
    noticeBanner = createInlineNoticeBanner();
    noticeSlot.appendChild(noticeBanner.element);
    setOnDraftBannerCleared(() => noticeBanner?.hide());
  }

  const slot = document.getElementById('folder-switcher-slot');
  if (!slot) return;
  slot.innerHTML = '';
  folderSwitcher = createFolderSwitcher({
    initialFolder: buildFolderStateFromAppState(state.workspacePath, state.worktree, state.homeDir),
    homeDir: state.homeDir || undefined,
    placeholder: 'Select folder',
    ariaLabel: 'Switch project folder',
    browseLabel: 'Browse...',
    storageKey: 'speedgrapher:recent-folders',
    onSelectFolder: (folderPath) => switchWorkspaceFolder(folderPath),
    onBrowse: () => browseFolderInDialog(),
  });
  slot.appendChild(folderSwitcher.element);
}

function mountZone1FileActionsAndPicker() {
  const actionsSlot = document.getElementById('zone1-file-actions-slot');
  if (actionsSlot) {
    actionsSlot.innerHTML = '';
    zone1FileActions = createZone1FileActions({
      onNew: () => startNewFile(),
      onOpen: () => toggleFileBrowserPopover(true),
      onSave: () => {
        flushPendingHistorySnapshot('Saved');
        if (state.hostFileUri) {
          if (!state.hostFileWritable) {
            showStudioToast('This file is read-only.');
            return;
          }
          syncDocumentToDisk('user', 'Saved');
        } else if (!state.filePath) {
          openSaveDraftPrompt();
        } else {
          syncDocumentToDisk('user', 'Saved');
        }
      },
      shortcuts: true,
      disabled: { save: !state.hasOpenDocument },
    });
    actionsSlot.appendChild(zone1FileActions.element);
    setZone1FileActions(zone1FileActions);
  }

  filePickerDialog = createFilePickerDialog({
    workspaceBound: Boolean(state.workspacePath),
    workspaceLabel: state.worktree?.repo || (state.workspacePath ? pathBasename(state.workspacePath) : undefined),
    modalStack: sharedModalStack,
    listDirectory: (dirPath) => listDirectoryForPicker(dirPath),
    onConfirm: async (targetPath, meta) => {
      if (meta.mode === 'open') {
        await openDocument(targetPath);
        return;
      }
      const ok = await createNewDocument(meta.fileName || pathBasename(targetPath), meta.dir);
      if (!ok) {
        throw new Error('Failed to save Markdown file.');
      }
      return {
        savedPath: state.filePath || targetPath,
        message: 'Saved Markdown file',
      };
    },
  });
  setFilePickerDialog(filePickerDialog);
}

function mountResponsiveToolbars() {
  const stripEl = document.getElementById('zone-strip');
  if (stripEl && !zoneStripToolbar) {
    const children = Array.from(stripEl.childNodes);
    zoneStripToolbar = createResponsiveToolbar({
      layout: state.toolbarLayout || 'wrap',
      ariaLabel: 'Editorial lenses and document tools',
      className: 'zone-strip-toolbar',
      children,
    });
    stripEl.appendChild(zoneStripToolbar.element);
  }

  const fmtEl = document.getElementById('editor-format-toolbar');
  if (fmtEl && !formatToolbar) {
    const children = Array.from(fmtEl.childNodes);
    formatToolbar = createResponsiveToolbar({
      layout: state.toolbarLayout || 'wrap',
      ariaLabel: 'Text formatting',
      className: 'editor-format-kit-toolbar',
      children,
    });
    fmtEl.appendChild(formatToolbar.element);
  }

  setOnToolbarLayoutChange(applyToolbarLayout);
}

function mountAIAuthAndSettingsDialogs() {
  authSetupController = new AuthSetupController({
    status: toAuthStatusSnapshot(),
    open: false,
    allowDismiss: true,
    mandatory: false,
    bridge: {
      async configureEnterpriseAuth({ project, location }) {
        const res = await callMcpTool('app_configure_enterprise_auth', { project, location });
        applyAuthSettingsPayload(res);
        state.aiStateLoaded = true;
        renderSettingsPopover();
        updateHeaderTelemetry();
        return { status: toAuthStatusSnapshot(res) };
      },
      async refreshAuth({ expected_backend }, currentStatus) {
        try {
          const res = await callMcpTool(
            'app_refresh_auth',
            { expected_backend },
            { timeoutMs: 20_000 }
          );
          applyAuthSettingsPayload(res);
          state.aiStateLoaded = true;
          renderSettingsPopover();
          updateHeaderTelemetry();
          return { ok: true, status: toAuthStatusSnapshot(res) };
        } catch (err) {
          return {
            ok: false,
            status: currentStatus,
            message: err?.message || 'Authentication check failed.',
          };
        }
      },
    },
    onContinue: () => {
      state.authSetupOpen = false;
      renderSettingsPopover();
      updateHeaderTelemetry();
      if (state.pendingTournamentBlockId && state.aiSettings?.configured) {
        const pendingId = state.pendingTournamentBlockId;
        state.pendingTournamentBlockId = null;
        launchVariantTournamentForBlock(pendingId);
      }
    },
    onDismiss: () => {
      state.authSetupOpen = false;
    },
    onStateChange: (snap) => {
      state.authSetupOpen = snap.authSetupOpen;
    },
  });

  setAuthSetupController(authSetupController);
  aiAuthDialog = createConfigureAISupportDialog({
    controller: authSetupController,
    copyText: async (text) => {
      await navigator.clipboard.writeText(text);
      showStudioToast('Copied credentials path');
    },
  });
  setAIAuthDialog(aiAuthDialog);

  settingsDialog = createSettingsDialog({
    title: 'Settings',
    modalStack: sharedModalStack,
    transactional: true,
    onSave: () => commitPendingSettings(),
    onDiscard: () => discardPendingSettings(),
    themePreview: {
      getCurrent: () => getCurrentThemePreference(),
      apply: (pref) => applyResolvedThemePreference(pref),
    },
    scopes: {
      workspaceBound: Boolean(state.workspacePath),
      workspaceLabel: state.worktree?.repo || '',
      onScopeChange: () => {
        onSettingsScopeChanged();
      },
    },
    onConfigureAuth: () => {
      openConfigureAISupport(aiAuthDialog, {
        reason: 'Configure App AI credentials for Speedgrapher.',
      });
    },
    onOpen: () => {
      state.settingsPopoverOpen = true;
      discardPendingSettings();
      refreshSettingsState();
    },
    onClose: () => {
      state.settingsPopoverOpen = false;
    },
  });
  setSettingsDialog(settingsDialog);
  settingsDialog.setAuthStatus(toAuthStatusSnapshot(), () => {
    openConfigureAISupport(aiAuthDialog, {
      reason: 'Configure App AI credentials for Speedgrapher.',
    });
  });
}

async function applyToolPayload(payload, options = {}) {
  if (!payload || typeof payload !== 'object') return;
  const seq = ++openSequence;

  const incomingWs = sanitizeWorkspacePath(
    (typeof payload.workspaceDir === 'string' && payload.workspaceDir) ||
      (typeof payload.workspace === 'string' && payload.workspace) ||
      ''
  );
  const wasUnbound = state.needsWorkspace || !state.workspacePath;

  applyWorktreeInfo(payload.worktree);

  if (incomingWs) {
    state.workspacePath = incomingWs;
    state.needsWorkspace = false;
    syncBoundWorkspaceUI({ recordRecent: true });
  } else if (payload.needsWorkspace === true && !state.workspacePath) {
    state.needsWorkspace = true;
    syncBoundWorkspaceUI({ recordRecent: false });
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
  if (Array.isArray(payload.lenses)) {
    const valid = new Set(['heatmap', 'slop', 'vale', 'fog']);
    const nextLenses = payload.lenses
      .map((l) => String(l || '').trim().toLowerCase())
      .filter((l) => valid.has(l));
    state.activeLenses = new Set(nextLenses);
    updateHeaderTelemetry();
    renderCanvas();
  }

  if (wasUnbound && incomingWs) {
    await loadInitialAppState();
  }

  if (
    payload.file &&
    typeof payload.file === 'object' &&
    typeof payload.file.resourceUri === 'string' &&
    isAntigravityFileUri(payload.file.resourceUri)
  ) {
    await openHostFileResource(payload.file, {
      targetMode: targetMode || 'reader',
    });
    return;
  }

  const targetPath = String(payload.path || (typeof payload.file === 'string' ? payload.file : '') || '').trim();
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
  applyWorktreeInfo(res.worktree);
  if (res.homeDir) {
    state.homeDir = res.homeDir;
  }
  const incomingStateWs = sanitizeWorkspacePath(res.workspaceDir);
  if (incomingStateWs) {
    state.workspacePath = incomingStateWs;
    state.needsWorkspace = false;
  } else if (res.needsWorkspace === true && !state.workspacePath) {
    state.needsWorkspace = true;
  }
  syncBoundWorkspaceUI({ recordRecent: Boolean(incomingStateWs) });
  if (Array.isArray(res.drafts)) {
    applyRecoverableDrafts(res.drafts);
  }

  applyTwoTierSettingsFromPayload(res);
  const eff = state.twoTierSettings.effective;
  const ui = res.uiState || {};
  if (typeof eff.includeLineRanges === 'boolean') {
    state.includeLineRanges = eff.includeLineRanges;
  } else if (typeof ui.includeLineRanges === 'boolean') {
    state.includeLineRanges = ui.includeLineRanges;
  }
  if (Array.isArray(ui.recentFiles) && state.recentFiles.length === 0) {
    state.recentFiles = ui.recentFiles;
  }
  const lensesSrc = Array.isArray(eff.activeLenses) && eff.activeLenses.length > 0
    ? eff.activeLenses
    : Array.isArray(ui.activeLenses) && ui.activeLenses.length > 0
      ? ui.activeLenses
      : null;
  if (lensesSrc) {
    state.activeLenses = new Set(lensesSrc);
  }
  if ((eff.docType || ui.docType) && state.docType === 'auto') {
    state.docType = eff.docType || ui.docType;
  }
  if (ui.keyword && !state.keyword) {
    state.keyword = ui.keyword;
    const kwInput = document.getElementById('keyword-input');
    if (kwInput) kwInput.value = state.keyword;
  }
  const effectiveTheme = eff.theme || ui.themeMode || 'system';
  applyResolvedThemePreference(
    effectiveTheme === 'dark' || effectiveTheme === 'light' ? effectiveTheme : 'system'
  );
  const defaultMode = eff.defaultMode || ui.studioMode;
  if (defaultMode && openSequence === 0 && state.filePath) {
    setStudioMode(defaultMode, { skipPersist: true });
  }

  renderSettingsPopover();
  updateFilePickerLabel();
  updateHeaderTelemetry();
  renderAgentDock();
  renderCanvas();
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

function initStudioEvents() {
  initStudioTooltips();
  bindAgentDockEvents();
  mountResponsiveToolbars();
  mountFolderSwitcherAndNoticeBanner();
  mountZone1FileActionsAndPicker();
  mountAIAuthAndSettingsDialogs();

  const initialTheme = detectIdeThemeMode();
  state.hostTheme = initialTheme;
  state.themeMode = initialTheme;
  applyThemePreference('system', { fallbackTheme: initialTheme });
  setStudioMode('editor', { skipPersist: true });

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

  // Zone 1: Bare Filename Pill opens shared File Picker
  document.getElementById('active-file-pill')?.addEventListener('click', (e) => {
    e.stopPropagation();
    toggleFileBrowserPopover(true);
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
        e.stopPropagation();
        flushPendingHistorySnapshot('Saved Raw Markdown');
        if (state.hostFileUri) {
          if (!state.hostFileWritable) {
            showStudioToast('This file is read-only.');
            return;
          }
          syncDocumentToDisk('user', 'Saved Raw Markdown');
        } else if (!state.filePath) {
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
    if (state.hostFileUri) {
      if (!state.hostFileWritable) {
        showStudioToast('This file is read-only.');
        return;
      }
      syncDocumentToDisk('user', 'Saved');
    } else if (!state.filePath) {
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

  // Shadow-DOM Settings Dialog (created via @danicat/mcp-app-kit-ui/settings-dialog)
  document.getElementById('btn-settings')?.addEventListener('click', () => {
    toggleSettingsPopover();
  });

  document.getElementById('btn-close-seo')?.addEventListener('click', () => closeAllPopovers());
  document.getElementById('btn-close-cmd')?.addEventListener('click', () => closeAllPopovers());
  document.getElementById('btn-popover-close')?.addEventListener('click', () => hideLensPopover());
  document.getElementById('btn-close-comment-popover')?.addEventListener('click', () => closeCommentPopover());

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

  // Inline App AI Bar (#local-ai-bar)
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
      if (state.hostFileUri) {
        if (!state.hostFileWritable) {
          showStudioToast('This file is read-only.');
          return;
        }
        syncDocumentToDisk('user', 'Saved');
      } else if (!state.filePath) {
        openSaveDraftPrompt();
      } else {
        syncDocumentToDisk('user', 'Saved');
      }
    } else if (e.key === 'Escape') {
      if (sharedModalStack.size() > 0) {
        return;
      }
      if (authSetupController?.getSnapshot().authSetupOpen) {
        closeAISetupView();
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

  app.onteardown = async () => {
    await flushPendingSyncAndStopPolling();
    return {};
  };

  try {
    themeBinding = await connectAndBindTheme(app, {
      themePreference: getCurrentThemePreference(),
      getThemePreference: () => getCurrentThemePreference(),
      onChange: (ctx) => handleHostContextChange(ctx),
    });
    setThemeBindingHandle(themeBinding);
  } catch (err) {
    showError(`Failed to connect Speedgrapher to MCP App host: ${err.message}`);
    return;
  }

  applyCapabilitiesSafe(app);
  if (typeof app.getHostContext === 'function') {
    const initialCtx = app.getHostContext();
    if (initialCtx) {
      handleHostContextChange(initialCtx);
    }
  }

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
