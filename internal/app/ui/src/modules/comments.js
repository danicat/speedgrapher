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

import { state, setHidden, escapeHtml, hasMessageCapability, formatTimestampForHost } from './state.js';
import {
  recomputeBlockLineNumbers,
  getTotalReviewComments,
  recordHistorySnapshot,
} from './markdown.js';
import { updateHeaderTelemetry } from './popovers.js';
import { renderCanvas } from './canvas.js';
import { openReviewResolutionPrompt } from './ai.js';
import { syncDocumentToDisk } from './sync.js';
import { renderAgentDock, stagePassageToAgentDock } from './agent-dock.js';
import { ICONS } from './icons.js';

export function closeCommentPopover() {
  state.activeCommentBlockId = null;
  state.editingCommentId = null;
  state.pendingCommentQuote = '';
  setHidden('comment-inline-bar', true);
}

export function openCommentPopoverForBlock(blockId, _anchorEl = null, quoteText = '', editReviewId = null) {
  const block = state.blocks.find((b) => b.id === blockId);
  if (!block) return;

  state.activeCommentBlockId = blockId;
  state.editingCommentId = editReviewId;
  state.pendingCommentQuote = quoteText || '';

  renderCommentPopover(block);
}

export function renderCommentPopover(block) {
  const bar = document.getElementById('comment-inline-bar');
  const titleEl = document.getElementById('comment-popover-title');
  const bodyEl = document.getElementById('comment-popover-body');
  if (!bar || !titleEl || !bodyEl || !block) return;

  if (!Array.isArray(block.reviews)) block.reviews = [];
  const reviews = block.reviews;
  const canDock = hasMessageCapability() || Boolean(state.hostCapabilities?.updateModelContext);

  titleEl.textContent =
    reviews.length > 0
      ? `Paragraph Comments · L${block.startLine} (${reviews.length})`
      : `Add Review Note · L${block.startLine}`;

  bodyEl.innerHTML = '';

  for (const rev of reviews) {
    const item = document.createElement('div');
    item.className = 'comment-popover-item';
    const stageBtnHtml = canDock
      ? `<button class="m3-btn m3-btn-outlined btn-compact" type="button" data-action="stage-existing-dock" data-kit-tooltip="Stage to Agent Dock" data-kit-tooltip-placement="bottom">${ICONS.attach(12)}<span>Dock</span></button>`
      : '';
    item.innerHTML = `
      <div class="comment-popover-item-head">
        <span class="comment-head-meta">${ICONS.comment(12)}<span>Note${rev.ts ? ` · ${escapeHtml(formatTimestampForHost(rev.ts))}` : ''}</span></span>
        <div class="comment-head-actions">
          ${stageBtnHtml}
          <button class="m3-btn m3-btn-tonal btn-compact" type="button" data-action="resolve-ai-single" data-kit-tooltip="Resolve Notes with App AI" data-kit-tooltip-placement="bottom">${ICONS.aiWand(12)}<span>Resolve Notes</span></button>
          <button class="m3-btn m3-btn-outlined btn-compact" type="button" data-action="save-existing">Save</button>
          <button class="m3-btn m3-btn-primary btn-compact" type="button" data-action="resolve-existing">Resolve</button>
        </div>
      </div>
      ${
        rev.quote
          ? `<div class="review-quote-pill">
              <span>“${escapeHtml(rev.quote)}”</span>
              <button class="studio-icon-btn" type="button" data-action="clear-existing-quote" aria-label="Remove quote">${ICONS.close(12)}</button>
            </div>`
          : ''
      }
      <textarea class="review-comment-input" rows="2" data-rev-id="${escapeHtml(rev.id)}"></textarea>
    `;

    const ta = item.querySelector('textarea');
    ta.value = rev.text || '';

    const saveExisting = () => {
      const nextText = ta.value.trim();
      if (!nextText) return;
      recordHistorySnapshot(`Before updating comment on L${block.startLine}`);
      rev.text = nextText;
      rev.ts = new Date().toISOString();
      recomputeBlockLineNumbers();
      recordHistorySnapshot(`Updated comment on L${block.startLine}`);
      updateHeaderTelemetry();
      renderCommentPopover(block);
      renderCanvas();
      renderAgentDock();
      syncDocumentToDisk('user', `Updated review comment on L${block.startLine}`, { immediate: true, forceRender: true });
    };

    ta.addEventListener('keydown', (e) => {
      if (e.isComposing || e.keyCode === 229) return;
      if ((e.metaKey || e.ctrlKey) && e.key === 'Enter') {
        e.preventDefault();
        saveExisting();
      } else if (e.key === 'Escape') {
        e.preventDefault();
        closeCommentPopover();
      }
    });

    item.querySelector('[data-action="clear-existing-quote"]')?.addEventListener('click', (e) => {
      e.stopPropagation();
      rev.quote = '';
      recomputeBlockLineNumbers();
      renderCommentPopover(block);
      renderCanvas();
      syncDocumentToDisk('user', `Removed quote from comment on L${block.startLine}`, { immediate: true, forceRender: true });
    });

    item.querySelector('[data-action="stage-existing-dock"]')?.addEventListener('click', (e) => {
      e.stopPropagation();
      stagePassageToAgentDock(block, rev.quote || '', true);
      closeCommentPopover();
    });

    item.querySelector('[data-action="resolve-ai-single"]')?.addEventListener('click', (e) => {
      e.stopPropagation();
      const noteText = ta.value.trim();
      if (noteText && noteText !== rev.text) {
        rev.text = noteText;
      }
      openReviewResolutionPrompt(block.id, rev.id);
    });

    item.querySelector('[data-action="save-existing"]').addEventListener('click', (e) => {
      e.stopPropagation();
      saveExisting();
    });

    item.querySelector('[data-action="resolve-existing"]').addEventListener('click', (e) => {
      e.stopPropagation();
      recordHistorySnapshot(`Before resolving comment on L${block.startLine}`);
      block.reviews = block.reviews.filter((r) => r.id !== rev.id);
      recomputeBlockLineNumbers();
      recordHistorySnapshot(`Resolved comment on L${block.startLine}`);
      updateHeaderTelemetry();
      if (block.reviews.length === 0) {
        closeCommentPopover();
      } else {
        renderCommentPopover(block);
      }
      renderCanvas();
      renderAgentDock();
      syncDocumentToDisk('user', `Resolved review comment on L${block.startLine}`, { immediate: true, forceRender: true });
    });

    bodyEl.appendChild(item);
  }

  const composer = document.createElement('div');
  composer.className = 'comment-popover-composer';
  composer.innerHTML = `
    ${
      state.pendingCommentQuote
        ? `<div class="review-quote-pill">
            <span>Quoting: “${escapeHtml(state.pendingCommentQuote)}”</span>
            <button class="studio-icon-btn" type="button" data-action="clear-new-quote" aria-label="Clear quote">${ICONS.close(12)}</button>
          </div>`
        : ''
    }
    <textarea id="comment-popover-new-input" class="review-comment-input" rows="2" placeholder="Write a review note saved with this file…"></textarea>
    <div class="comment-composer-footer">
      <button class="m3-btn m3-btn-outlined btn-compact" type="button" data-action="close-pop">Close</button>
      <button class="m3-btn m3-btn-primary btn-compact" type="button" data-action="add-new-comment">Add Note</button>
    </div>
  `;

  const newTa = composer.querySelector('#comment-popover-new-input');

  composer.querySelector('[data-action="clear-new-quote"]')?.addEventListener('click', (e) => {
    e.stopPropagation();
    state.pendingCommentQuote = '';
    renderCommentPopover(block);
  });

  const addNewComment = () => {
    const text = newTa.value.trim();
    if (!text) return;
    recordHistorySnapshot(`Before adding comment on L${block.startLine}`);
    block.reviews.push({
      id: `rev-${Date.now().toString(36)}`,
      quote: state.pendingCommentQuote || '',
      ts: new Date().toISOString(),
      text,
    });
    state.pendingCommentQuote = '';
    recomputeBlockLineNumbers();
    recordHistorySnapshot(`Added review comment on L${block.startLine}`);
    updateHeaderTelemetry();
    closeCommentPopover();
    renderCanvas();
    renderAgentDock();
    syncDocumentToDisk('user', `Added review comment on L${block.startLine}`, { immediate: true, forceRender: true });
  };

  newTa.addEventListener('keydown', (e) => {
    if (e.isComposing || e.keyCode === 229) return;
    if ((e.metaKey || e.ctrlKey) && e.key === 'Enter') {
      e.preventDefault();
      addNewComment();
    } else if (e.key === 'Escape') {
      e.preventDefault();
      closeCommentPopover();
    }
  });

  composer.querySelector('[data-action="add-new-comment"]').addEventListener('click', (e) => {
    e.stopPropagation();
    addNewComment();
  });

  composer.querySelector('[data-action="close-pop"]').addEventListener('click', (e) => {
    e.stopPropagation();
    closeCommentPopover();
  });

  const totalDocReviews = getTotalReviewComments();
  if (totalDocReviews > 0) {
    const batchBar = document.createElement('div');
    batchBar.className = 'comment-batch-bar';
    batchBar.innerHTML = `
      <span class="comment-batch-count">${totalDocReviews} review note${totalDocReviews === 1 ? '' : 's'} in file</span>
      <button class="m3-btn m3-btn-tonal btn-compact" type="button" data-action="pop-resolve-ai">${ICONS.aiWand(12)}<span>Resolve Notes (${totalDocReviews})</span></button>
    `;
    batchBar.querySelector('[data-action="pop-resolve-ai"]').addEventListener('click', (e) => {
      e.stopPropagation();
      openReviewResolutionPrompt();
    });
    composer.appendChild(batchBar);
  }

  bodyEl.appendChild(composer);
  setHidden(bar, false);

  setTimeout(() => {
    if (state.editingCommentId) {
      const targetTa = bodyEl.querySelector(`textarea[data-rev-id="${CSS.escape(state.editingCommentId)}"]`);
      if (targetTa) {
        targetTa.focus();
        targetTa.setSelectionRange(targetTa.value.length, targetTa.value.length);
        return;
      }
    }
    if (reviews.length === 0) {
      newTa.focus();
    } else {
      const firstTa = bodyEl.querySelector('textarea[data-rev-id]');
      if (firstTa) {
        firstTa.focus();
        firstTa.setSelectionRange(firstTa.value.length, firstTa.value.length);
      }
    }
  }, 15);
}

export function createReviewThreadCard(block) {
  const wrap = document.createElement('div');
  wrap.className = 'block-review-thread';
  const canDock = hasMessageCapability() || Boolean(state.hostCapabilities?.updateModelContext);

  const reviews = Array.isArray(block.reviews) ? block.reviews : [];
  for (const rev of reviews) {
    const item = document.createElement('div');
    item.className = 'review-comment-card';
    const stageBtnHtml = canDock
      ? `<button class="m3-btn m3-btn-outlined btn-compact" type="button" data-action="stage-rev" data-kit-tooltip="Stage to Agent Dock" data-kit-tooltip-placement="bottom">${ICONS.attach(12)}</button>`
      : '';
    item.innerHTML = `
      <div class="review-comment-head">
        <span class="comment-head-meta">${ICONS.comment(12)}<span>L${block.startLine}${rev.ts ? ` · ${escapeHtml(formatTimestampForHost(rev.ts))}` : ''}</span></span>
        <div class="comment-head-actions">
          ${stageBtnHtml}
          <button class="m3-btn m3-btn-tonal btn-compact" type="button" data-action="ai-rev" data-kit-tooltip="Resolve Notes with App AI" data-kit-tooltip-placement="bottom">${ICONS.aiWand(12)}<span>AI</span></button>
          <button class="m3-btn m3-btn-outlined btn-compact" type="button" data-action="edit-rev">Edit</button>
          <button class="m3-btn m3-btn-primary btn-compact" type="button" data-action="resolve-rev">Resolve</button>
        </div>
      </div>
      ${rev.quote ? `<div class="review-quote-pill">“${escapeHtml(rev.quote)}”</div>` : ''}
      <div class="review-comment-body">${escapeHtml(rev.text)}</div>
    `;

    item.querySelector('[data-action="stage-rev"]')?.addEventListener('click', (e) => {
      e.stopPropagation();
      stagePassageToAgentDock(block, rev.quote || '', true);
    });

    item.querySelector('[data-action="ai-rev"]')?.addEventListener('click', (e) => {
      e.stopPropagation();
      openReviewResolutionPrompt(block.id, rev.id);
    });

    item.querySelector('[data-action="edit-rev"]').addEventListener('click', (e) => {
      e.stopPropagation();
      openCommentPopoverForBlock(block.id, e.currentTarget, rev.quote || '', rev.id);
    });

    item.querySelector('[data-action="resolve-rev"]').addEventListener('click', (e) => {
      e.stopPropagation();
      recordHistorySnapshot(`Before resolving comment on L${block.startLine}`);
      block.reviews = block.reviews.filter((r) => r.id !== rev.id);
      recomputeBlockLineNumbers();
      recordHistorySnapshot(`Resolved comment on L${block.startLine}`);
      updateHeaderTelemetry();
      renderCanvas();
      renderAgentDock();
      syncDocumentToDisk('user', `Resolved review comment on L${block.startLine}`, { immediate: true, forceRender: true });
    });

    wrap.appendChild(item);
  }

  return wrap;
}
