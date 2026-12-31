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

// Zone 4 Unified Bottom Agent Dock (EXCLUSIVE to the Main Coding Agent).
// - Attach (Filled Tonal) -> updateModelContext ONLY (queues passive context, never triggers agent).
// - Send (Filled Primary) -> sendMessage ONLY (never silently overwrites updateModelContext).
// - Emits strictly canonical plain-text wire envelopes (zero raw Markdown syntax).

import {
  state,
  setHidden,
  escapeHtml,
  pathBasename,
  hasMessageCapability,
  setSyncStatus,
  showError,
  showStudioToast,
} from './state.js';
import {
  callMcpTool,
  attachContextToModel,
  clearModelContext,
  sendMessageToChat,
} from './api.js';
import { getTotalReviewComments, serializeBlocksToMarkdown } from './markdown.js';
import { suggestFilenameFromDraft } from './sync.js';
import { ICONS } from './icons.js';
import { buildSpeedgrapherEnvelope, formatAgentEnvelope, sanitizePlainTextSegment } from './wire.js';

let dockBound = false;
let dockCallbacks = {};

export function configureAgentDockCallbacks(callbacks = {}) {
  dockCallbacks = { ...dockCallbacks, ...callbacks };
}

function collectReviewItems() {
  const items = [];
  for (const b of state.blocks || []) {
    if (!Array.isArray(b.reviews) || b.reviews.length === 0) continue;
    for (const r of b.reviews) {
      items.push({
        blockId: b.id,
        startLine: b.startLine || 1,
        endLine: b.endLine || b.startLine || 1,
        quote: r.quote || '',
        text: r.text || '',
      });
    }
  }
  return items;
}

function getEffectiveSelection() {
  if (state.dockSelection && (state.dockSelection.quote || state.dockSelection.excerpt)) {
    return state.dockSelection;
  }
  return null;
}

export function setDockSelection(selection) {
  const prevKey = JSON.stringify(state.dockSelection || null);
  const next = selection && (selection.quote || selection.excerpt) ? selection : null;
  const nextKey = JSON.stringify(next);
  if (prevKey === nextKey) return;
  state.dockSelection = next;
  if (next) {
    state.dockChips.selection = true;
    state.dockChips.file = false;
  } else {
    state.dockChips.selection = false;
  }
  renderAgentDock();
}

export function stagePassageToAgentDock(block, quote = '', focusComposer = true) {
  if (!block && !quote) return;
  const sel = {
    blockId: block?.id || null,
    startLine: block?.startLine || 1,
    endLine: block?.endLine || block?.startLine || 1,
    quote: (quote || '').trim(),
    excerpt: block?.raw || '',
  };
  state.dockSelection = sel;
  state.dockChips.selection = true;
  state.dockChips.file = false;
  renderAgentDock();
  if (focusComposer) {
    const input = document.getElementById('dock-composer-input');
    input?.focus();
  }
}

export function renderAgentDock() {
  const dock = document.getElementById('agent-dock');
  if (!dock) return;

  const canAttach = Boolean(state.hostCapabilities?.updateModelContext);
  const canSend = hasMessageCapability();
  if (!canAttach && !canSend) {
    setHidden(dock, true);
    return;
  }
  setHidden(dock, false);

  const attachBtn = document.getElementById('btn-dock-attach');
  const sendBtn = document.getElementById('btn-dock-send');
  setHidden(attachBtn, !canAttach);
  setHidden(sendBtn, !canSend);

  const hasDoc = Boolean(state.hasOpenDocument);
  if (attachBtn) attachBtn.disabled = !hasDoc;
  if (sendBtn) sendBtn.disabled = !hasDoc;

  // (a) Conditional 24px Attached-State Banner
  const banner = document.getElementById('dock-attached-banner');
  const bannerLabel = document.getElementById('dock-attached-label');
  if (banner) {
    if (state.attachedContextSummary) {
      if (bannerLabel) {
        bannerLabel.textContent = `Attached to next chat message · ${state.attachedContextSummary}`;
      }
      setHidden(banner, false);
    } else {
      setHidden(banner, true);
    }
  }

  // (b) M3 Input Chip Context Tray
  const tray = document.getElementById('dock-context-tray');
  if (!tray) return;

  if (!hasDoc) {
    tray.innerHTML = '';
    setHidden(tray, true);
    return;
  }
  setHidden(tray, false);

  const reviewCount = getTotalReviewComments();
  const sel = getEffectiveSelection();
  const fileName = state.filePath
    ? pathBasename(state.filePath)
    : state.hostFileUri
      ? state.hostFileName || 'document.md'
      : 'Unsaved draft';

  // Auto-enable Review Notes chip when review count transitions from 0 -> N
  if (reviewCount > 0 && state.dockLastReviewCount === 0) {
    state.dockChips.notes = true;
  } else if (reviewCount === 0) {
    state.dockChips.notes = false;
  }
  state.dockLastReviewCount = reviewCount;

  // Keep File pointer auto-active whenever neither notes nor selection is active
  const notesActive = reviewCount > 0 && Boolean(state.dockChips.notes);
  const selActive = Boolean(sel) && Boolean(state.dockChips.selection);
  const fileActive = !notesActive && !selActive ? true : Boolean(state.dockChips.file);

  const chips = [];
  if (reviewCount > 0) {
    chips.push({
      id: 'notes',
      icon: ICONS.reviewer(14),
      label: `Review Notes (${reviewCount})`,
      active: notesActive,
    });
  }
  if (sel) {
    const linePart =
      state.includeLineRanges && sel.startLine
        ? `L${sel.startLine}${sel.endLine && sel.endLine !== sel.startLine ? `-${sel.endLine}` : ''}`
        : 'Selection';
    const snippetSource = sel.quote || sel.excerpt || '';
    const shortQuote =
      snippetSource.length > 22 ? `${snippetSource.slice(0, 22).trimEnd()}…` : snippetSource;
    chips.push({
      id: 'selection',
      icon: ICONS.quote(14),
      label: shortQuote ? `${linePart} "${shortQuote}"` : linePart,
      active: selActive,
      removable: true,
    });
  }
  chips.push({
    id: 'file',
    icon: ICONS.fileDoc(14),
    label: `File: ${fileName}`,
    active: fileActive,
  });

  tray.innerHTML = chips
    .map(
      (c) => `
      <button type="button" class="m3-chip" data-dock-chip="${escapeHtml(c.id)}" aria-pressed="${c.active ? 'true' : 'false'}">
        <span class="m3-chip-icon">${c.icon}</span>
        <span class="m3-chip-label">${escapeHtml(c.label)}</span>
        ${c.removable ? `<span class="m3-chip-remove" data-clear-sel="1" aria-hidden="true">${ICONS.close(11)}</span>` : ''}
      </button>`
    )
    .join('');

  tray.querySelectorAll('[data-dock-chip]').forEach((btn) => {
    btn.addEventListener('click', (e) => {
      if (e.target.closest('[data-clear-sel]')) {
        e.stopPropagation();
        state.dockSelection = null;
        state.dockChips.selection = false;
        renderAgentDock();
        return;
      }
      const id = btn.dataset.dockChip;
      if (id === 'notes') {
        state.dockChips.notes = !state.dockChips.notes;
      } else if (id === 'selection') {
        state.dockChips.selection = !state.dockChips.selection;
      } else if (id === 'file') {
        state.dockChips.notes = false;
        state.dockChips.selection = false;
        state.dockChips.file = true;
      }
      renderAgentDock();
    });
  });
}

async function ensureScratchResource() {
  const name = suggestFilenameFromDraft();
  const fullMd = serializeBlocksToMarkdown(state.blocks);
  const res = await callMcpTool('app_save_scratch', {
    session_id: state.scratchSessionId || '',
    name,
    content: fullMd,
  });
  const nextSessionId = String(res?.session_id || res?.sessionId || state.scratchSessionId || '').trim();
  const nextUri = String(res?.resource_uri || res?.resourceUri || res?.uri || state.scratchResourceUri || '').trim();
  if (nextSessionId) state.scratchSessionId = nextSessionId;
  if (nextUri) state.scratchResourceUri = nextUri;
  return { sessionId: state.scratchSessionId, resourceUri: state.scratchResourceUri, name };
}

function buildCurrentEnvelopeAndSummary(mode = 'send', scratch = null) {
  const input = document.getElementById('dock-composer-input');
  const note = (input?.value || '').trim();
  const reviewItems = collectReviewItems();
  const sel = getEffectiveSelection();
  const notesActive = reviewItems.length > 0 && Boolean(state.dockChips.notes);
  const selActive = Boolean(sel) && Boolean(state.dockChips.selection);

  const parts = [];
  if (notesActive) parts.push(`Review Notes (${reviewItems.length})`);
  if (selActive) {
    parts.push(
      state.includeLineRanges && sel?.startLine ? `L${sel.startLine}-${sel.endLine || sel.startLine}` : 'Selection'
    );
  }
  if (parts.length === 0) {
    parts.push(
      state.filePath
        ? pathBasename(state.filePath)
        : state.hostFileUri
          ? state.hostFileName || 'document.md'
          : 'Draft'
    );
  }

  if (!state.filePath && !state.hostFileUri && scratch?.resourceUri) {
    const contextLines = [];
    let contextType = 'Scratch Draft';
    if (notesActive && selActive) {
      contextType = `Review Notes (${reviewItems.length}) + Selection`;
    } else if (notesActive) {
      contextType = `Review Notes (${reviewItems.length})`;
    } else if (selActive) {
      contextType = sel.quote ? 'Selection' : 'Active Passage';
    }
    if (notesActive) {
      reviewItems.forEach((item, idx) => {
        const loc =
          state.includeLineRanges && item.startLine
            ? `Lines ${item.startLine}-${item.endLine || item.startLine}`
            : `Comment ${idx + 1}`;
        const quoteStr = item.quote ? ` (quoting "${sanitizePlainTextSegment(item.quote, 120)}")` : '';
        contextLines.push(`${idx + 1}. ${loc}${quoteStr}: ${sanitizePlainTextSegment(item.text, 400)}`);
      });
    }
    if (selActive) {
      const excerpt = sanitizePlainTextSegment(sel.quote || sel.excerpt, 1200);
      if (excerpt) contextLines.push(excerpt);
    }
    const userMessage =
      mode === 'attach'
        ? note
          ? `Context note: ${sanitizePlainTextSegment(note, 2000)}`
          : 'Passive context for my next chat message.'
        : sanitizePlainTextSegment(note, 2000);
    const envelope = formatAgentEnvelope({
      appName: 'Speedgrapher',
      contextType,
      note: userMessage,
      resourceUri: scratch.resourceUri,
      contextLines,
    });
    return {
      envelope,
      note,
      summaryLabel: parts.join(' + '),
      shouldFlushDisk: false,
      resourceLink: { uri: scratch.resourceUri, name: scratch.name || 'untitled.md', mimeType: 'text/markdown' },
    };
  }

  const hostResourceUri = !state.filePath && state.hostFileUri ? state.hostFileUri : '';
  const envelope = buildSpeedgrapherEnvelope({
    filePath: state.filePath || '',
    worktree: state.worktree,
    resourceUri: hostResourceUri,
    note: mode === 'attach' ? (note ? `Context note: ${note}` : 'Passive context for my next chat message.') : note,
    includeLineRanges: state.includeLineRanges !== false,
    includeReviewNotes: notesActive,
    reviewItems,
    includeSelection: selActive,
    selection: sel,
  });

  return {
    envelope,
    note,
    summaryLabel: parts.join(' + '),
    shouldFlushDisk: Boolean(state.filePath || (state.hostFileUri && state.hostFileWritable)),
    resourceLink: hostResourceUri
      ? {
          uri: hostResourceUri,
          name: state.hostFileName || 'document.md',
          mimeType: 'text/markdown',
        }
      : null,
  };
}

async function handleDockAttach() {
  if (!state.hostCapabilities?.updateModelContext) {
    showError('Attach to next chat message is unavailable on this surface.');
    return;
  }
  try {
    const scratch = !state.filePath && !state.hostFileUri ? await ensureScratchResource() : null;
    const { envelope, summaryLabel, shouldFlushDisk, resourceLink } = buildCurrentEnvelopeAndSummary('attach', scratch);
    if (shouldFlushDisk && dockCallbacks.onFlushDisk) {
      await dockCallbacks.onFlushDisk('Synced pending edits before attaching context');
    }
    await attachContextToModel(envelope, resourceLink, summaryLabel);
    state.attachedContextSummary = summaryLabel;
    state.lastAttachedEnvelope = envelope;
    renderAgentDock();
    setSyncStatus('synced', 'Attached to next message');
    showStudioToast(`Attached ${summaryLabel} to next chat message`);
  } catch (err) {
    showError(`Failed to attach context: ${err.message}`);
  }
}

async function handleDockSend() {
  if (!hasMessageCapability()) {
    showError('Sending directly to chat is unavailable on this surface.');
    return;
  }
  const input = document.getElementById('dock-composer-input');
  try {
    const scratch = !state.filePath && !state.hostFileUri ? await ensureScratchResource() : null;
    let { envelope, note, summaryLabel, shouldFlushDisk } = buildCurrentEnvelopeAndSummary('send', scratch);
    // Never pass identical text to both updateModelContext and sendMessage.
    if (state.attachedContextSummary && state.lastAttachedEnvelope && envelope === state.lastAttachedEnvelope) {
      if (scratch?.resourceUri) {
        envelope = formatAgentEnvelope({
          appName: 'Speedgrapher',
          contextType: 'Scratch Draft',
          note: note || `Please use the attached context (${state.attachedContextSummary}) to help with this draft.`,
          resourceUri: scratch.resourceUri,
        });
      } else {
        envelope = buildSpeedgrapherEnvelope({
          filePath: state.filePath || '',
          worktree: state.worktree,
          note: note || `Please use the attached context (${state.attachedContextSummary}) to help with this document.`,
          includeLineRanges: state.includeLineRanges !== false,
          includeReviewNotes: false,
          includeSelection: false,
        });
      }
    }
    if (shouldFlushDisk && dockCallbacks.onFlushDisk) {
      await dockCallbacks.onFlushDisk('Synced pending edits before sending to chat');
    }
    // Strict 2-Action Split: Send calls sendMessage ONLY and NEVER overwrites updateModelContext.
    await sendMessageToChat(envelope);
    if (input) {
      input.value = '';
      syncComposerFallbackHeight(input);
    }
    setSyncStatus('agent', 'Sent to Host AI');
    showStudioToast(`Sent ${summaryLabel} to Host AI`);
  } catch (err) {
    showError(`Failed to send to Host AI: ${err.message}`);
  }
}

async function handleClearAttached() {
  try {
    await clearModelContext();
    state.attachedContextSummary = '';
    state.lastAttachedEnvelope = '';
    renderAgentDock();
    showStudioToast('Cleared attached chat context');
  } catch (err) {
    showError(`Failed to clear attached context: ${err.message}`);
  }
}

function syncComposerFallbackHeight(textarea) {
  if (!textarea || CSS.supports?.('field-sizing', 'content')) return;
  textarea.style.height = 'auto';
  const next = Math.min(76, Math.max(30, textarea.scrollHeight));
  textarea.style.height = `${next}px`;
}

export function bindAgentDockEvents() {
  if (dockBound) return;
  dockBound = true;

  const input = document.getElementById('dock-composer-input');
  const attachBtn = document.getElementById('btn-dock-attach');
  const sendBtn = document.getElementById('btn-dock-send');
  const clearBtn = document.getElementById('btn-dock-clear-attached');

  input?.addEventListener('input', () => {
    syncComposerFallbackHeight(input);
  });

  input?.addEventListener('keydown', (e) => {
    if (e.isComposing || e.keyCode === 229) return;
    if ((e.metaKey || e.ctrlKey) && e.shiftKey && e.key === 'Enter') {
      e.preventDefault();
      handleDockAttach();
      return;
    }
    if ((e.metaKey || e.ctrlKey) && e.key === 'Enter') {
      e.preventDefault();
      handleDockSend();
    }
  });

  attachBtn?.addEventListener('click', () => handleDockAttach());
  sendBtn?.addEventListener('click', () => handleDockSend());
  clearBtn?.addEventListener('click', () => handleClearAttached());
}
