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

import {
  state,
  fileBrowserState,
  runtime,
  createEmptyParagraphBlock,
  setHidden,
  escapeHtml,
  pathBasename,
  pathDirname,
  isScratchWorkspacePath,
  countWordsInText,
  setSyncStatus,
  showError,
  clearError,
  showStudioToast,
  hasMessageCapability,
} from './state.js';
import {
  callMcpTool,
  isAntigravityFileUri,
  openExternalLink,
  openWorkspaceFileInHost,
  readHostFileResource,
  validateLocalHostOpenPath,
  writeHostFileResource,
} from './api.js';
import { destroyWysiwygEditor, flushWysiwygToBlocks, refreshWysiwygOverlays } from './editor.js';
import {
  parseDocumentIntoBlocks,
  serializeBlocksToMarkdown,
  serializeBaselineBlocksToMarkdown,
  recomputeBlockLineNumbers,
  findBlockForLine,
  slugifyHeadingAnchor,
  resetHistoryForDocument,
  recordHistorySnapshot,
} from './markdown.js';
import { buildAmbientSpansFromAudit } from './diagnostics.js';
import { closeAllPopovers, hideLensPopover, updateHeaderTelemetry } from './popovers.js';
import { closeCommentPopover } from './comments.js';
import { setStudioMode, renderEmptyState, renderCanvas, enterBlockEditMode } from './canvas.js';
import { reconcileExternalDiskUpdate } from './ai.js';
import { renderAgentDock } from './agent-dock.js';
import { ICONS } from './icons.js';
import { setElementTooltip } from './tooltips.js';

export function scheduleSaveUiPreferences() {
  if (runtime.prefsDebounceTimer) {
    clearTimeout(runtime.prefsDebounceTimer);
  }
  runtime.prefsDebounceTimer = setTimeout(() => {
    runtime.prefsDebounceTimer = null;
    persistUiPreferencesNow();
  }, 200);
}

export async function persistUiPreferencesNow() {
  try {
    await callMcpTool('speedgrapher_config', {
      action: 'set',
      scope: 'global',
      workspace: state.workspacePath || '',
      ui: {
        studioMode: state.studioMode,
        activeLenses: Array.from(state.activeLenses),
        docType: state.docType,
        keyword: state.keyword,
        themeMode: state.userToggledTheme ? state.themeMode : '',
        includeLineRanges: state.includeLineRanges !== false,
      },
    });
  } catch {
    // Non-fatal preference sync; explicit save/error paths surface their own errors.
  }
}

let filePickerDialogHandle = null;
let zone1FileActionsHandle = null;
let onDraftBannerClearedCb = null;

export function setFilePickerDialog(dialog) {
  filePickerDialogHandle = dialog;
}

export function setZone1FileActions(actions) {
  zone1FileActionsHandle = actions;
}

export function setOnDraftBannerCleared(cb) {
  onDraftBannerClearedCb = cb;
}

export function updateFilePickerLabel() {
  const saveBtn = document.getElementById('btn-save-file');
  const saveAsBtn = document.getElementById('btn-save-as-file');
  const filePill = document.getElementById('active-file-pill');
  const labelEl = document.getElementById('active-file-label');
  const closeBtn = document.getElementById('btn-close-file');
  const hasDoc = Boolean(state.hasOpenDocument);
  const isHostFile = Boolean(state.hostFileUri);
  const isHostReadOnly = isHostFile && !state.hostFileWritable;
  const isUnsavedDraft = hasDoc && !state.filePath && !isHostFile;

  if (labelEl) {
    if (isHostFile) {
      const displayName = state.hostFileName || 'document.md';
      labelEl.textContent = isHostReadOnly ? `${displayName} (Read-only)` : displayName;
    } else if (state.filePath) {
      labelEl.textContent = pathBasename(state.filePath);
    } else if (isUnsavedDraft) {
      labelEl.textContent = 'Untitled';
    } else {
      labelEl.textContent = 'Open file…';
    }
  }

  if (filePill) {
    filePill.classList.toggle('is-unsaved-draft', isUnsavedDraft);
    setElementTooltip(
      filePill,
      isHostFile
        ? isHostReadOnly
          ? `${state.hostFileName || 'Markdown file'} (Read-only Antigravity file)`
          : `${state.hostFileName || 'Markdown file'} (Antigravity file)`
        : state.filePath
          ? state.filePath
          : isUnsavedDraft
            ? 'Untitled (unsaved draft)'
            : 'Switch or open Markdown file',
      '⌘O',
      'bottom'
    );
  }

  const saveDisabled = !hasDoc || isHostReadOnly;
  if (saveBtn) {
    saveBtn.disabled = saveDisabled;
    saveBtn.classList.toggle('is-unsaved-draft', isUnsavedDraft);
  }

  zone1FileActionsHandle?.setDisabled({ save: saveDisabled });
  const zone1SaveBtn = document.querySelector('#zone1-file-actions-slot .kit-file-actions button:nth-of-type(3)');
  if (zone1SaveBtn) {
    zone1SaveBtn.hidden = isHostReadOnly;
  }
  filePickerDialogHandle?.setWorkspaceBound(
    Boolean(state.workspacePath),
    state.worktree?.repo || (state.workspacePath ? pathBasename(state.workspacePath) : undefined)
  );

  if (saveAsBtn) {
    saveAsBtn.disabled = !hasDoc;
  }

  if (closeBtn) {
    setHidden(closeBtn, !hasDoc);
  }

  renderAgentDock();
}

export function startNewFile() {
  if (runtime.pollIntervalId) {
    clearInterval(runtime.pollIntervalId);
    runtime.pollIntervalId = null;
  }
  if (runtime.syncDebounceTimer) {
    clearTimeout(runtime.syncDebounceTimer);
    runtime.syncDebounceTimer = null;
  }
  if (runtime.draftSaveDebounceTimer) {
    clearTimeout(runtime.draftSaveDebounceTimer);
    runtime.draftSaveDebounceTimer = null;
  }
  closeFileBrowserPopover();
  clearError();
  state.hasOpenDocument = true;
  state.filePath = '';
  state.hostFileUri = '';
  state.hostFileName = '';
  state.hostFileWritable = false;
  state.activeDraftId = '';
  state.scratchSessionId = '';
  state.scratchResourceUri = '';
  state.mtimeMs = 0;
  state.fileSize = 0;
  state.lastDiskContent = '';
  state.audit = null;
  state.metrics = { fog: null, slop: null, vale: null, seo: null, geo: null, words: 0, blockHealth: {} };
  state.spans = [];
  state.blocks = [createEmptyParagraphBlock('b-1')];
  resetHistoryForDocument('', 'New file');
  setStudioMode('editor');
  updateFilePickerLabel();
  updateDocNavButtons();
  updateHeaderTelemetry();
  renderCanvas({ forceReload: true, preserveSelection: false });
  setSyncStatus('idle', 'Untitled — unsaved');
}

export function suggestFilenameFromDraft() {
  for (const b of state.blocks) {
    if (b.type === 'heading' && typeof b.raw === 'string') {
      const headingText = b.raw.replace(/^#{1,6}\s+/, '').trim();
      const slug = slugifyHeadingAnchor(headingText);
      if (slug && slug !== 'draft-title') {
        return `${slug}.md`;
      }
    }
  }
  return 'untitled.md';
}

export function closeFileBrowserPopover() {
  fileBrowserState.open = false;
  fileBrowserState.creatingNewFile = false;
  fileBrowserState.saveDraftMode = false;
  if (filePickerDialogHandle?.isOpen()) {
    filePickerDialogHandle.close();
  }
  const pill = document.getElementById('active-file-pill');
  if (pill) {
    pill.setAttribute('aria-expanded', 'false');
    pill.classList.remove('active');
  }
}

export function toggleNewFileBar() {
  // Handled by shared FilePickerDialog in save mode.
}

export async function openNewFilePrompt(defaultName = '') {
  await openSaveDraftPrompt(defaultName);
}

export async function openSaveDraftPrompt(defaultNameOverride = '') {
  const defaultName =
    defaultNameOverride ||
    (state.filePath ? pathBasename(state.filePath) : suggestFilenameFromDraft());
  const startDir = state.filePath
    ? pathDirname(state.filePath)
    : fileBrowserState.currentDir || state.workspacePath || state.homeDir || '';
  if (filePickerDialogHandle) {
    filePickerDialogHandle.setWorkspaceBound(
      Boolean(state.workspacePath),
      state.worktree?.repo || (state.workspacePath ? pathBasename(state.workspacePath) : undefined)
    );
    await filePickerDialogHandle.open({
      mode: 'save',
      title: state.filePath ? 'Save As' : 'Save Markdown File',
      defaultFileName: defaultName,
      initialDir: startDir || null,
    });
  }
}

export async function openSaveAsPrompt() {
  await openSaveDraftPrompt(
    state.filePath ? pathBasename(state.filePath) : suggestFilenameFromDraft()
  );
}

export async function createNewDocument(rawFilename, rawDir = '', options = {}) {
  const cleanName = String(rawFilename || '').trim();
  if (!cleanName) {
    showError('Please enter a file name for the Markdown document.');
    return false;
  }
  const targetDir =
    rawDir ||
    fileBrowserState.currentDir ||
    (state.filePath ? pathDirname(state.filePath) : state.workspacePath || state.homeDir || '');

  const hasDoc = Boolean(state.hasOpenDocument);
  const shouldSaveContent =
    typeof options.saveCurrentDraft === 'boolean'
      ? options.saveCurrentDraft
      : Boolean(fileBrowserState.saveDraftMode || hasDoc);
  const rawEditor = document.getElementById('raw-markdown-editor');
  const currentMarkdown =
    state.studioMode === 'raw' && rawEditor
      ? rawEditor.value.replace(/\r\n/g, '\n')
      : serializeBlocksToMarkdown(state.blocks);
  const initialContent = shouldSaveContent ? currentMarkdown : '';
  const prevDraftId = state.activeDraftId;

  try {
    clearError();
    setSyncStatus('saving', 'Saving file…');
    const res = await callMcpTool('app_create_doc', {
      dir: targetDir,
      filename: cleanName,
      content: initialContent,
      baseDocPath: state.filePath || '',
      workspace: state.workspacePath || '',
      docType: state.docType,
      keyword: state.keyword,
    });

    applyOpenedDocumentResponse(res, { targetMode: state.studioMode === 'raw' ? 'raw' : 'editor' });
    if (prevDraftId) {
      state.activeDraftId = '';
      callMcpTool('speedgrapher_draft', {
        action: 'delete',
        workspace: state.workspacePath || '',
        id: prevDraftId,
      }).catch(() => {});
      onDraftBannerClearedCb?.();
    }
    if (state.filePath) {
      showStudioToast(`Saved to ${state.filePath}`, { tone: 'success' });
    }

    if (state.blocks.length === 0) {
      state.blocks = [createEmptyParagraphBlock('b-1')];
      renderCanvas({ forceReload: true, preserveSelection: false });
    }
    return true;
  } catch (err) {
    setSyncStatus('idle', 'Error');
    showError(`Failed to save "${cleanName}":\n${err.message}`);
    return false;
  }
}

export async function toggleFileBrowserPopover(forceOpen = undefined) {
  if (!filePickerDialogHandle) return;
  const isOpen = filePickerDialogHandle.isOpen();
  const next = typeof forceOpen === 'boolean' ? forceOpen : !isOpen;
  if (!next) {
    closeFileBrowserPopover();
    return;
  }
  closeAllPopovers();
  hideLensPopover();
  closeCommentPopover();
  const startDir = state.filePath
    ? pathDirname(state.filePath)
    : fileBrowserState.currentDir || state.workspacePath || state.homeDir || '';
  filePickerDialogHandle.setWorkspaceBound(
    Boolean(state.workspacePath),
    state.worktree?.repo || (state.workspacePath ? pathBasename(state.workspacePath) : undefined)
  );
  await filePickerDialogHandle.open({
    mode: 'open',
    title: 'Open Markdown File',
    initialDir: startDir || null,
  });
}

export async function listDirectoryForPicker(dirPath = null) {
  const res = await callMcpTool('app_list_dir', {
    dir: dirPath || '',
    currentFilePath: state.filePath || '',
    workspace: state.workspacePath || '',
  });
  if (res.workspaceDir && !isScratchWorkspacePath(res.workspaceDir) && !state.workspacePath) {
    state.workspacePath = res.workspaceDir;
  }
  fileBrowserState.currentDir = res.currentDir || '';
  fileBrowserState.parentDir = res.parentDir || '';
  fileBrowserState.homeDir = res.homeDir || state.homeDir || '';
  fileBrowserState.workspaceDir =
    res.workspaceDir && !isScratchWorkspacePath(res.workspaceDir)
      ? res.workspaceDir
      : state.workspacePath || '';
  if (Array.isArray(res.recentFiles)) {
    fileBrowserState.recentFiles = res.recentFiles;
    state.recentFiles = res.recentFiles;
  }
  const dirs = (Array.isArray(res.directories) ? res.directories : []).map((d) => ({
    name: d.name,
    path: d.path,
    kind: 'directory',
  }));
  const files = (Array.isArray(res.files) ? res.files : []).map((f) => ({
    name: f.name,
    path: f.path,
    kind: 'file',
    size: typeof f.size === 'number' ? f.size : undefined,
    modifiedAt: typeof f.modifiedAt === 'string' ? f.modifiedAt : undefined,
  }));
  return {
    currentDir: res.currentDir || '',
    parentDir: res.parentDir || null,
    rootLabel: state.workspacePath
      ? state.worktree?.repo || pathBasename(state.workspacePath) || 'Workspace'
      : 'Home ($HOME)',
    entries: [...dirs, ...files],
  };
}

export async function listHomeDirectoryForFolderPicker(dirPath = null) {
  const res = await callMcpTool('app_list_dir', {
    dir: dirPath || '',
    workspace: '',
  });
  if (res.homeDir && !state.homeDir) {
    state.homeDir = res.homeDir;
  }
  const dirs = (Array.isArray(res.directories) ? res.directories : []).map((d) => ({
    name: d.name,
    path: d.path,
    kind: 'directory',
  }));
  return {
    currentDir: res.currentDir || '',
    parentDir: res.parentDir || null,
    rootLabel: 'Home ($HOME)',
    entries: dirs,
  };
}

export async function loadFileBrowserDirectory(targetDir = '') {
  return await listDirectoryForPicker(targetDir || null);
}

export function getFilteredFileBrowserEntries() {
  return [];
}

export function renderFileBrowserPopover() {
  // Handled by shared FilePickerDialog.
}

export async function activateFileBrowserEntry(entry) {
  if (!entry) return;
  if (entry.type === 'dir' || entry.kind === 'directory') {
    await listDirectoryForPicker(entry.path);
  } else {
    closeFileBrowserPopover();
    await navigateToLinkedDocument(entry.path);
  }
}

export function scheduleDebouncedDraftSave() {
  if (!state.hasOpenDocument || state.filePath) return;
  if (runtime.draftSaveDebounceTimer) {
    clearTimeout(runtime.draftSaveDebounceTimer);
  }
  runtime.draftSaveDebounceTimer = setTimeout(() => {
    runtime.draftSaveDebounceTimer = null;
    saveDraftNow();
  }, 1400);
}

export async function saveDraftNow() {
  if (!state.hasOpenDocument || state.filePath) return;
  if (state.studioMode === 'editor') {
    flushWysiwygToBlocks();
  }
  const rawEditor = document.getElementById('raw-markdown-editor');
  const content =
    state.studioMode === 'raw' && rawEditor
      ? rawEditor.value.replace(/\r\n/g, '\n')
      : serializeBlocksToMarkdown(state.blocks);
  if (!content.trim()) return;
  const title = suggestFilenameFromDraft().replace(/\.md$/i, '') || 'Untitled';
  try {
    const res = await callMcpTool('speedgrapher_draft', {
      action: 'save',
      workspace: state.workspacePath || '',
      id: state.activeDraftId || '',
      title,
      content,
    });
    const returnedId = String(res?.id || res?.name || res?.draft?.id || res?.draft?.name || '').trim();
    if (returnedId) {
      state.activeDraftId = returnedId;
    }
  } catch {
    // Non-fatal autosave; explicit Save to disk still works.
  }
}

export async function openRecoverableDraft(draft) {
  if (!draft) return false;
  const draftId = String(draft.id || draft.name || '').trim();
  if (!draftId) return false;
  try {
    clearError();
    setSyncStatus('saving', 'Loading draft…');
    const res = await callMcpTool('speedgrapher_draft', {
      action: 'load',
      workspace: state.workspacePath || '',
      id: draftId,
    });
    const content = typeof res?.content === 'string' ? res.content : '';
    state.hasOpenDocument = true;
    state.filePath = '';
    state.activeDraftId = String(res?.id || res?.name || draftId);
    state.scratchSessionId = '';
    state.scratchResourceUri = '';
    state.mtimeMs = 0;
    state.fileSize = content.length;
    state.lastDiskContent = '';
    state.blocks = parseDocumentIntoBlocks(content);
    if (state.blocks.length === 0) {
      state.blocks = [createEmptyParagraphBlock('b-1')];
    }
    recomputeBlockLineNumbers();
    state.activeBlockId = null;
    state.activeCommentBlockId = null;
    state.metrics = {
      ...state.metrics,
      words: countWordsInText(content),
    };
    resetHistoryForDocument(content, `Restored draft ${draft.name || draftId}`);
    setStudioMode(state.studioMode === 'raw' ? 'raw' : 'editor', { skipPersist: true });
    updateFilePickerLabel();
    updateDocNavButtons();
    updateHeaderTelemetry();
    renderCanvas({ forceReload: true, preserveSelection: false });
    setSyncStatus('idle', 'Draft restored — unsaved');
    onDraftBannerClearedCb?.();
    showStudioToast(`Restored unsaved draft "${draft.name || 'Untitled'}"`, { tone: 'success' });
    scheduleDebouncedSync('user', 'Audit restored draft');
    return true;
  } catch (err) {
    setSyncStatus('idle', 'Error');
    showError(`Failed to open draft: ${err.message}`);
    return false;
  }
}

export async function dismissRecoverableDraft(draft) {
  const draftId = String(draft?.id || draft?.name || '').trim();
  onDraftBannerClearedCb?.();
  if (!draftId) return;
  try {
    await callMcpTool('speedgrapher_draft', {
      action: 'delete',
      workspace: state.workspacePath || '',
      id: draftId,
    });
  } catch {
    // Already deleted or unavailable.
  }
}

export function closeCurrentDocument() {
  if (runtime.pollIntervalId) {
    clearInterval(runtime.pollIntervalId);
    runtime.pollIntervalId = null;
  }
  if (runtime.syncDebounceTimer) {
    clearTimeout(runtime.syncDebounceTimer);
    runtime.syncDebounceTimer = null;
  }
  destroyWysiwygEditor();
  state.hasOpenDocument = false;
  state.filePath = '';
  state.hostFileUri = '';
  state.hostFileName = '';
  state.hostFileWritable = false;
  state.scratchSessionId = '';
  state.scratchResourceUri = '';
  state.mtimeMs = 0;
  state.fileSize = 0;
  state.lastDiskContent = '';
  state.blocks = [];
  state.activeBlockId = null;
  state.activeCommentBlockId = null;
  state.audit = null;
  state.metrics = { fog: null, slop: null, vale: null, seo: null, geo: null, words: 0, blockHealth: {} };
  state.spans = [];
  runtime.undoStack = [];
  runtime.redoStack = [];
  updateFilePickerLabel();
  updateDocNavButtons();
  updateHeaderTelemetry();
  renderCanvas();
  setSyncStatus('idle', 'Ready');
  scheduleSaveUiPreferences();
}

export function scrollToDocumentAnchor(rawAnchor) {
  const cleanAnchor = decodeURIComponent(String(rawAnchor || '').replace(/^#/, '').trim());
  if (!cleanAnchor) return;

  const lineMatch = cleanAnchor.match(/^L(\d+)(?:-L?\d+)?$/i);
  let targetBlock = null;
  if (lineMatch) {
    const lineNum = Number(lineMatch[1]);
    targetBlock = findBlockForLine(lineNum);
  } else {
    const targetSlug = slugifyHeadingAnchor(cleanAnchor);
    targetBlock =
      state.blocks.find((b) => b.type === 'heading' && slugifyHeadingAnchor(b.raw) === targetSlug) ||
      state.blocks.find((b) => b.type === 'heading' && slugifyHeadingAnchor(b.raw).includes(targetSlug));
  }

  if (!targetBlock) return;
  const blockEl = document.querySelector(`.doc-block[data-block-id="${targetBlock.id}"]`);
  if (!blockEl) return;

  blockEl.scrollIntoView({ behavior: 'smooth', block: 'start' });
  blockEl.classList.add('is-anchor-target');
  setTimeout(() => {
    blockEl.classList.remove('is-anchor-target');
  }, 1800);
}

export function updateDocNavButtons() {
  const cluster = document.getElementById('doc-nav-cluster');
  const backBtn = document.getElementById('btn-nav-back');
  const fwdBtn = document.getElementById('btn-nav-forward');
  if (!cluster || !backBtn || !fwdBtn) return;

  const hasBack = state.docNavBackStack.length > 0;
  const hasFwd = state.docNavForwardStack.length > 0;
  setHidden(cluster, !hasBack && !hasFwd);

  backBtn.disabled = !hasBack;
  setElementTooltip(backBtn, 'Back', '⌘[', 'bottom');

  fwdBtn.disabled = !hasFwd;
  setElementTooltip(fwdBtn, 'Forward', '⌘]', 'bottom');
}

function isLikelyNonMarkdownFileLink(target) {
  const clean = String(target || '').split(/[?#]/)[0].trim();
  if (!clean || clean.startsWith('{{')) return false;
  const base = clean.split(/[\\/]/).pop() || '';
  const dotIdx = base.lastIndexOf('.');
  if (dotIdx <= 0 || dotIdx === base.length - 1) return false;
  const ext = base.slice(dotIdx).toLowerCase();
  return ext !== '.md' && ext !== '.markdown';
}

function resolveLocalPathForHostOpen(target) {
  const clean = String(target || '').split(/[?#]/)[0].trim();
  const allowedRoot = state.workspacePath || state.homeDir || '';
  if (!clean || !allowedRoot) return '';
  if (/^file:\/\//i.test(clean) || clean.startsWith('/')) {
    return validateLocalHostOpenPath(clean, allowedRoot) || '';
  }
  const baseDir = state.filePath ? pathDirname(state.filePath) : allowedRoot;
  if (!baseDir) return '';
  return validateLocalHostOpenPath(`${baseDir}/${clean}`, allowedRoot) || '';
}

export async function navigateToLinkedDocument(rawTargetPath, anchor = '') {
  const cleanTarget = String(rawTargetPath || '').trim();
  if (!cleanTarget) {
    if (anchor) scrollToDocumentAnchor(anchor);
    return;
  }

  if (isLikelyNonMarkdownFileLink(cleanTarget)) {
    const resolved = resolveLocalPathForHostOpen(cleanTarget);
    const openedInHost = await openWorkspaceFileInHost(resolved);
    if (openedInHost) {
      setSyncStatus('synced', `Opened ${pathBasename(resolved)} in IDE`);
      return;
    }
  }

  const prevFilePath = state.filePath;
  const prevScrollTop = document.getElementById('canvas-scroll')?.scrollTop || 0;
  const prevMode = state.studioMode;

  const opened = await openDocument(cleanTarget, {
    baseDocPath: prevFilePath,
    preserveMode: true,
    anchor,
  });

  if (opened && prevFilePath && state.filePath !== prevFilePath) {
    state.docNavBackStack.push({
      filePath: prevFilePath,
      scrollTop: prevScrollTop,
      studioMode: prevMode,
    });
    state.docNavForwardStack = [];
    updateDocNavButtons();
  }
}

export async function navigateBackDocument() {
  if (state.docNavBackStack.length === 0) return;
  const currentEntry = state.filePath
    ? {
        filePath: state.filePath,
        scrollTop: document.getElementById('canvas-scroll')?.scrollTop || 0,
        studioMode: state.studioMode,
      }
    : null;

  const targetEntry = state.docNavBackStack.pop();
  if (currentEntry) {
    state.docNavForwardStack.push(currentEntry);
  }
  updateDocNavButtons();

  await openDocument(targetEntry.filePath, {
    preserveMode: true,
    restoreScrollTop: targetEntry.scrollTop,
    targetMode: targetEntry.studioMode,
  });
}

export async function navigateForwardDocument() {
  if (state.docNavForwardStack.length === 0) return;
  const currentEntry = state.filePath
    ? {
        filePath: state.filePath,
        scrollTop: document.getElementById('canvas-scroll')?.scrollTop || 0,
        studioMode: state.studioMode,
      }
    : null;

  const targetEntry = state.docNavForwardStack.pop();
  if (currentEntry) {
    state.docNavBackStack.push(currentEntry);
  }
  updateDocNavButtons();

  await openDocument(targetEntry.filePath, {
    preserveMode: true,
    restoreScrollTop: targetEntry.scrollTop,
    targetMode: targetEntry.studioMode,
  });
}

export function handleMarkdownLinkClick(e, linkEl) {
  const rawHref = (linkEl.getAttribute('data-local-href') || linkEl.getAttribute('href') || '').trim();
  if (!rawHref) {
    e.preventDefault();
    e.stopPropagation();
    return;
  }

  if (/^https?:\/\//i.test(rawHref)) {
    e.stopPropagation();
    if (state.hostCapabilities?.openLinks) {
      e.preventDefault();
      openExternalLink(rawHref).catch(() => {});
    }
    return;
  }

  if (/^mailto:/i.test(rawHref)) {
    e.stopPropagation();
    return;
  }

  e.preventDefault();
  e.stopPropagation();

  if (rawHref.startsWith('#')) {
    scrollToDocumentAnchor(rawHref.slice(1));
    return;
  }

  const hashIdx = rawHref.indexOf('#');
  const pathPart = hashIdx >= 0 ? rawHref.slice(0, hashIdx) : rawHref;
  const hashPart = hashIdx >= 0 ? rawHref.slice(hashIdx + 1) : '';
  navigateToLinkedDocument(pathPart, hashPart);
}

function applyOpenedDocumentResponse(res, options = {}) {
  state.hasOpenDocument = true;
  state.filePath = res.path || '';
  state.hostFileUri = '';
  state.hostFileName = '';
  state.hostFileWritable = false;
  state.scratchSessionId = '';
  state.scratchResourceUri = '';
  state.mtimeMs = res.mtimeMs || 0;
  state.fileSize = typeof res.size === 'number' ? res.size : 0;
  state.lastDiskContent = typeof res.content === 'string' ? res.content : '';
  state.docType = res.docType || state.docType || 'auto';
  state.keyword = res.keyword ?? state.keyword ?? '';
  if (res.workspacePath && !isScratchWorkspacePath(res.workspacePath) && !state.workspacePath) {
    state.workspacePath = res.workspacePath;
  }

  const hasBaselineDiff =
    typeof res.baselineContent === 'string' &&
    res.baselineContent.replace(/\r\n/g, '\n') !== (res.content || '').replace(/\r\n/g, '\n');

  state.blocks = parseDocumentIntoBlocks(hasBaselineDiff ? res.baselineContent : res.content);
  recomputeBlockLineNumbers();
  state.activeBlockId = null;
  state.activeCommentBlockId = null;

  state.audit = res.audit;
  state.metrics = res.metrics || { fog: null, slop: null, vale: null, seo: null, words: countWordsInText(res.content) };
  try {
    state.spans = buildAmbientSpansFromAudit(res.audit);
  } catch (err) {
    state.spans = [];
    showError(`Failed to build ambient spans from audit: ${err.message}`);
  }

  resetHistoryForDocument(
    hasBaselineDiff ? res.baselineContent : res.content,
    `Opened ${state.filePath ? pathBasename(state.filePath) : 'document'}`
  );
  updateFilePickerLabel();
  updateDocNavButtons();

  const kwInput = document.getElementById('keyword-input');
  if (kwInput) kwInput.value = state.keyword;

  const nextMode = options.targetMode || (options.preserveMode ? state.studioMode : state.studioMode || 'reader');
  setStudioMode(nextMode);

  if (hasBaselineDiff) {
    reconcileExternalDiskUpdate(res.content, res.audit, res.metrics, {
      fromDisk: true,
      source: 'Proposed Agent Edit',
    });
    if (!state.blocks.some((b) => Boolean(b.diff))) {
      syncDocumentToDisk('user', 'Normalized baseline');
    }
  } else {
    setSyncStatus('synced', 'Synced');
    updateHeaderTelemetry();
    renderCanvas({ forceReload: true, preserveSelection: false });
  }

  const canvasScroll = document.getElementById('canvas-scroll');
  if (options.anchor) {
    setTimeout(() => scrollToDocumentAnchor(options.anchor), 30);
  } else if (typeof options.restoreScrollTop === 'number' && canvasScroll) {
    canvasScroll.scrollTop = options.restoreScrollTop;
  } else if (hasBaselineDiff && state.blocks.some((b) => Boolean(b.diff))) {
    setTimeout(() => {
      const firstDiffCard = document.querySelector('.block-diff-card');
      firstDiffCard?.scrollIntoView({ behavior: 'smooth', block: 'center' });
    }, 50);
  } else if (canvasScroll) {
    canvasScroll.scrollTop = 0;
  }

  if (state.filePath) {
    startLiveDiskPolling();
  }
}

export async function openDocument(targetPath, options = {}) {
  if (!targetPath) {
    closeCurrentDocument();
    return false;
  }
  try {
    clearError();
    setSyncStatus('saving', 'Loading document…');
    const res = await callMcpTool('app_open_doc', {
      path: targetPath,
      baseDocPath: options.baseDocPath ?? state.filePath ?? '',
      workspace: state.workspacePath || '',
      docType: options.docType ?? state.docType,
      keyword: options.keyword ?? state.keyword,
    });
    applyOpenedDocumentResponse(res, options);
    return true;
  } catch (err) {
    setSyncStatus('idle', 'Error');
    updateFilePickerLabel();
    showError(`Failed to open "${targetPath}":\n${err.message}`);
    return false;
  }
}

export async function openHostFileResource(fileRef, options = {}) {
  const uri = String(fileRef?.resourceUri || '').trim();
  const name = String(fileRef?.name || '').trim() || 'document.md';
  if (!isAntigravityFileUri(uri)) {
    showError('Could not open this file: expected an opaque antigravity-file:// resource URI.');
    setSyncStatus('idle', 'Error');
    return false;
  }
  stopLiveDiskPolling();
  if (runtime.syncDebounceTimer) {
    clearTimeout(runtime.syncDebounceTimer);
    runtime.syncDebounceTimer = null;
  }
  if (runtime.draftSaveDebounceTimer) {
    clearTimeout(runtime.draftSaveDebounceTimer);
    runtime.draftSaveDebounceTimer = null;
  }
  try {
    clearError();
    setSyncStatus('saving', `Opening ${name}…`);
    const markdown = await readHostFileResource(uri);
    const normalized = markdown.replace(/\r\n/g, '\n');

    state.hasOpenDocument = true;
    state.filePath = '';
    state.hostFileUri = uri;
    state.hostFileName = name;
    state.hostFileWritable = Boolean(state.hostContextResourceWrite);
    state.activeDraftId = '';
    state.scratchSessionId = '';
    state.scratchResourceUri = '';
    state.mtimeMs = 0;
    state.fileSize = new TextEncoder().encode(normalized).byteLength;
    state.lastDiskContent = normalized;

    state.blocks = parseDocumentIntoBlocks(normalized);
    recomputeBlockLineNumbers();
    state.activeBlockId = null;
    state.activeCommentBlockId = null;
    state.audit = null;
    state.spans = [];
    state.metrics = {
      fog: null,
      slop: null,
      vale: null,
      seo: null,
      geo: null,
      words: countWordsInText(normalized),
      blockHealth: {},
    };

    resetHistoryForDocument(normalized, `Opened ${name}`);
    updateFilePickerLabel();
    updateDocNavButtons();

    const requestedMode = options.targetMode || 'reader';
    const nextMode = state.hostFileWritable ? requestedMode : 'reader';
    setStudioMode(nextMode, { skipPersist: true });
    setSyncStatus('synced', state.hostFileWritable ? 'Loaded' : 'Read-only');
    updateHeaderTelemetry();
    renderCanvas({ forceReload: true, preserveSelection: false });

    const canvasScroll = document.getElementById('canvas-scroll');
    if (canvasScroll) canvasScroll.scrollTop = 0;

    // Run in-memory audit only (never touches host disk with antigravity-file:// URI).
    try {
      const auditRes = await callMcpTool('app_audit_text', {
        text: normalized,
        docType: state.docType,
        keyword: state.keyword,
        workspace: state.workspacePath || '',
      });
      if (state.hostFileUri === uri && auditRes) {
        state.audit = auditRes.audit;
        state.metrics = auditRes.metrics || state.metrics;
        recomputeBlockLineNumbers();
        state.spans = buildAmbientSpansFromAudit(auditRes.audit);
        updateHeaderTelemetry();
        renderCanvas({ forceReload: true, preserveSelection: false });
      }
    } catch {
      // Non-fatal: rendered Markdown stays visible even if offline audit fails.
    }
    return true;
  } catch (err) {
    setSyncStatus('idle', 'Error');
    updateFilePickerLabel();
    showError(err?.message || `Could not read "${name}" from Antigravity.`);
    return false;
  }
}

export function scheduleDebouncedSync(source = 'user', label = 'Edited prose') {
  if (state.hostFileUri && !state.hostFileWritable) {
    return;
  }
  setSyncStatus('saving', state.filePath || state.hostFileUri ? 'Unsaved edits…' : 'Auditing draft…');
  if (!state.filePath && !state.hostFileUri && state.hasOpenDocument) {
    scheduleDebouncedDraftSave();
  }
  if (runtime.syncDebounceTimer) clearTimeout(runtime.syncDebounceTimer);
  runtime.syncDebounceTimer = setTimeout(() => {
    runtime.syncDebounceTimer = null;
    syncDocumentToDisk(source, label);
  }, 1200);
}

export async function syncDocumentToDisk(source = 'user', label = 'Edited prose', options = {}) {
  if (!state.hasOpenDocument && !state.filePath && !state.hostFileUri) return;
  if (state.hostFileUri && !state.hostFileWritable) return;
  if (runtime.syncDebounceTimer) {
    clearTimeout(runtime.syncDebounceTimer);
    runtime.syncDebounceTimer = null;
  }
  if (runtime.isSyncing) {
    runtime.pendingSyncRequest = { source, label, options };
    return;
  }
  runtime.isSyncing = true;
  setSyncStatus('saving', state.filePath || state.hostFileUri ? 'Syncing…' : 'Auditing…');
  try {
    if (state.studioMode === 'editor') {
      flushWysiwygToBlocks();
    }
    recomputeBlockLineNumbers();
    const markdown = serializeBlocksToMarkdown(state.blocks);

    if (state.hostFileUri) {
      await writeHostFileResource(state.hostFileUri, markdown);
      state.lastDiskContent = markdown;
      state.fileSize = new TextEncoder().encode(markdown).byteLength;
      try {
        const res = await callMcpTool('app_audit_text', {
          text: markdown,
          docType: state.docType,
          keyword: state.keyword,
          workspace: state.workspacePath || '',
        });
        if (!runtime.pendingSyncRequest && res) {
          state.audit = res.audit;
          state.metrics = res.metrics || state.metrics;
          recomputeBlockLineNumbers();
          state.spans = buildAmbientSpansFromAudit(res.audit);
        }
      } catch {
        // Non-fatal: save already succeeded via host resource write.
      }
      if (!runtime.pendingSyncRequest) {
        setSyncStatus('synced', 'Saved & Audited');
        updateHeaderTelemetry();
        if (state.studioMode === 'editor') {
          refreshWysiwygOverlays();
        } else if (!state.activeBlockId) {
          renderCanvas();
        }
      }
      return;
    }

    if (!state.filePath) {
      const res = await callMcpTool('app_audit_text', {
        text: markdown,
        docType: state.docType,
        keyword: state.keyword,
        workspace: state.workspacePath || '',
      });
      if (!runtime.pendingSyncRequest) {
        state.audit = res.audit;
        state.metrics = res.metrics || state.metrics;
        recomputeBlockLineNumbers();
        state.spans = buildAmbientSpansFromAudit(res.audit);
        setSyncStatus('synced', 'Audited');
        updateHeaderTelemetry();
        if (state.studioMode === 'editor') {
          refreshWysiwygOverlays();
        } else if (!state.activeBlockId) {
          renderCanvas();
        }
      }
      return;
    }

    const baselineMarkdown = serializeBaselineBlocksToMarkdown(state.blocks);
    const res = await callMcpTool('app_sync_doc', {
      path: state.filePath,
      workspace: state.workspacePath || '',
      content: markdown,
      baselineContent: baselineMarkdown,
      expectedMtimeMs: state.mtimeMs || 0,
      expectedContent: state.lastDiskContent,
      forceOverwrite: Boolean(options.forceOverwrite),
      docType: state.docType,
      keyword: state.keyword,
    });

    if (res.conflict && typeof res.content === 'string') {
      state.mtimeMs = res.mtimeMs;
      if (typeof res.size === 'number') state.fileSize = res.size;
      state.lastDiskContent = res.content;
      reconcileExternalDiskUpdate(res.content, res.audit, res.metrics, {
        fromDisk: true,
        source: 'Concurrent External Edit',
      });
      return;
    }

    state.mtimeMs = res.mtimeMs;
    if (typeof res.size === 'number') state.fileSize = res.size;
    state.lastDiskContent = typeof res.content === 'string' ? res.content : markdown;
    if (!runtime.pendingSyncRequest) {
      state.audit = res.audit;
      state.metrics = res.metrics || state.metrics;
      recomputeBlockLineNumbers();
      state.spans = buildAmbientSpansFromAudit(res.audit);

      const hasPendingDiffs = state.blocks.some((b) => Boolean(b.diff || b.tournament));
      setSyncStatus(
        hasPendingDiffs ? 'agent' : 'synced',
        hasPendingDiffs ? 'Review proposed edit' : 'Saved & Audited'
      );
      updateHeaderTelemetry();
      if (state.studioMode === 'editor') {
        refreshWysiwygOverlays();
      } else if (!state.activeBlockId) {
        renderCanvas();
      }
    }
  } catch (err) {
    setSyncStatus('idle', 'Sync Error');
    showError(`Sync failed: ${err.message}`);
  } finally {
    runtime.isSyncing = false;
    if (runtime.pendingSyncRequest) {
      const next = runtime.pendingSyncRequest;
      runtime.pendingSyncRequest = null;
      await syncDocumentToDisk(next.source, next.label, next.options);
    }
  }
}

export async function pollDiskNow() {
  if (
    state.hostFileUri ||
    !state.filePath ||
    state.activeBlockId ||
    runtime.isSyncing ||
    runtime.syncDebounceTimer ||
    runtime.isPollingDisk
  ) {
    return;
  }
  runtime.isPollingDisk = true;
  try {
    const hasPendingDiffs = state.blocks.some((b) => Boolean(b.diff));
    const currentMd = state.lastDiskContent || serializeBlocksToMarkdown(state.blocks);
    const res = await callMcpTool('app_poll_doc', {
      path: state.filePath,
      workspace: state.workspacePath || '',
      knownMtimeMs: state.mtimeMs,
      currentContent: currentMd,
      hasPendingDiffs,
      docType: state.docType,
      keyword: state.keyword,
    });
    if (!state.filePath || state.activeBlockId || runtime.isSyncing || runtime.syncDebounceTimer) {
      return;
    }
    if (res && !res.changed && typeof res.mtimeMs === 'number') {
      state.mtimeMs = res.mtimeMs;
      if (typeof res.size === 'number') state.fileSize = res.size;
      return;
    }
    if (typeof res?.mtimeMs === 'number') state.mtimeMs = res.mtimeMs;
    if (typeof res?.size === 'number') state.fileSize = res.size;
    if (res?.changed && typeof res.content === 'string') {
      state.lastDiskContent = res.content;
      state.activeBlockId = null;
      const hadBaselineMismatch =
        !state.blocks.some((b) => Boolean(b.diff)) &&
        typeof res.baselineContent === 'string' &&
        res.baselineContent.replace(/\r\n/g, '\n') !== res.content.replace(/\r\n/g, '\n');
      if (hadBaselineMismatch) {
        state.blocks = parseDocumentIntoBlocks(res.baselineContent);
        recomputeBlockLineNumbers();
      }
      if (state.blocks.length > 0) {
        reconcileExternalDiskUpdate(res.content, res.audit, res.metrics, {
          fromDisk: true,
          source: 'Proposed Agent Edit',
        });
        if (hadBaselineMismatch && !state.blocks.some((b) => Boolean(b.diff))) {
          await syncDocumentToDisk('user', 'Normalized baseline');
        }
      } else {
        state.blocks = parseDocumentIntoBlocks(res.content);
        recomputeBlockLineNumbers();
        state.audit = res.audit;
        state.metrics = res.metrics || state.metrics;
        state.spans = buildAmbientSpansFromAudit(res.audit);
        if (state.studioMode === 'raw') {
          const rawEditor = document.getElementById('raw-markdown-editor');
          if (rawEditor) {
            rawEditor.value = res.content;
          }
        }
        recordHistorySnapshot('Synced external disk update');
        setSyncStatus('synced', 'Synced from disk');
        updateHeaderTelemetry();
        renderCanvas({ forceReload: true });
      }
    }
  } catch (err) {
    showError(`Live file poll failed: ${err.message}`);
  } finally {
    runtime.isPollingDisk = false;
  }
}

export function startLiveDiskPolling() {
  if (runtime.pollIntervalId) clearInterval(runtime.pollIntervalId);
  runtime.pollIntervalId = setInterval(() => {
    pollDiskNow();
  }, 1500);
}

export function stopLiveDiskPolling() {
  if (runtime.pollIntervalId) {
    clearInterval(runtime.pollIntervalId);
    runtime.pollIntervalId = null;
  }
}

export async function flushPendingSyncAndStopPolling() {
  stopLiveDiskPolling();
  if (runtime.prefsDebounceTimer) {
    clearTimeout(runtime.prefsDebounceTimer);
    runtime.prefsDebounceTimer = null;
    await persistUiPreferencesNow().catch(() => {});
  }
  if (runtime.draftSaveDebounceTimer) {
    clearTimeout(runtime.draftSaveDebounceTimer);
    runtime.draftSaveDebounceTimer = null;
    if (!state.filePath && !state.hostFileUri && state.hasOpenDocument) {
      await saveDraftNow().catch(() => {});
    }
  }
  if (runtime.syncDebounceTimer) {
    clearTimeout(runtime.syncDebounceTimer);
    runtime.syncDebounceTimer = null;
    if ((state.filePath || (state.hostFileUri && state.hostFileWritable)) && state.blocks.length > 0) {
      await syncDocumentToDisk('user', 'Flushed on teardown', { immediate: true }).catch(() => {});
    }
  }
}
