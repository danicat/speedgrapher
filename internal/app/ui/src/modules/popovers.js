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
  runtime,
  setHidden,
  escapeHtml,
  pathBasename,
  setSyncStatus,
  showError,
  clearError,
  showStudioToast,
} from './state.js';
import { callMcpTool } from './api.js';
import {
  getTotalReviewComments,
  computeWordDiffHtml,
  isSpanSliceValidForBlock,
  updateUndoRedoButtons,
} from './markdown.js';
import {
  getEditorialRuleExplanation,
  isVocabEligibleRule,
  locateAlertSpanInBlock,
} from './diagnostics.js';
import { applySpanInstantReplacement, renderCanvas } from './canvas.js';
import {
  dispatchContextualSpanFixToAgent,
  openCommandPaletteForBlock,
  launchVariantTournamentForBlock,
} from './ai.js';
import { closeFileBrowserPopover, updateFilePickerLabel, syncDocumentToDisk } from './sync.js';
import { renderAgentDock, stagePassageToAgentDock } from './agent-dock.js';
import { ICONS } from './icons.js';
import { setElementTooltip } from './tooltips.js';

export function buildSpanContextDiffHtml(block, span) {
  const raw = block.raw || '';
  if (span.isWholeBlockReplacement && span.replacement !== null && span.replacement !== undefined) {
    return computeWordDiffHtml(raw, span.replacement);
  }

  let startOffset = span.startOffset;
  let endOffset = span.endOffset;
  if (!isSpanSliceValidForBlock(block, span) && span.match) {
    const relocated = locateAlertSpanInBlock(block, null, span.match, null);
    if (relocated) {
      startOffset = relocated.startOffset;
      endOffset = relocated.endOffset;
    }
  }

  let sentStart = startOffset;
  while (sentStart > 0 && !/[.!?\n]/.test(raw[sentStart - 1])) {
    sentStart--;
  }
  while (sentStart < startOffset && /\s/.test(raw[sentStart])) {
    sentStart++;
  }

  let sentEnd = endOffset;
  while (sentEnd < raw.length && !/[.!?\n]/.test(raw[sentEnd])) {
    sentEnd++;
  }
  if (sentEnd < raw.length && /[.!?]/.test(raw[sentEnd])) {
    sentEnd++;
  }

  const beforeCtx = escapeHtml(raw.slice(sentStart, startOffset));
  const afterCtx = escapeHtml(raw.slice(endOffset, sentEnd));
  const matched = escapeHtml(raw.slice(startOffset, endOffset) || span.match);

  if (span.replacement !== null && span.replacement !== undefined) {
    const insHtml =
      span.replacement === ''
        ? `<ins class="diff-ins">[cut phrase]</ins>`
        : `<ins class="diff-ins">${escapeHtml(span.replacement)}</ins>`;
    return `${beforeCtx}<del class="diff-del">${matched}</del> ${insHtml}${afterCtx}`;
  }

  return `${beforeCtx}<mark class="flagged-context-mark" data-pillar="${escapeHtml(span.pillar || 'slop')}">${matched}</mark>${afterCtx}`;
}

export function bindLensSpanHoverEvents() {
  document.querySelectorAll('mark.lens-span').forEach((mark) => {
    mark.addEventListener('click', (e) => {
      if (state.studioMode === 'editor') return;
      e.stopPropagation();
      const span = state.spans.find((s) => s.id === mark.dataset.spanId);
      if (!span) return;
      showLensPopover(mark, span, true);
    });
  });
}

export function showLensPopover(_anchorEl, span, pinned = true) {
  const bar = document.getElementById('lens-inspector-bar');
  const badge = document.getElementById('popover-pillar-badge');
  const msg = document.getElementById('popover-message');
  const explanationEl = document.getElementById('popover-explanation');
  const diffPreview = document.getElementById('popover-diff-preview');
  const diagBox = document.getElementById('popover-block-diag');
  const actionBar = document.getElementById('popover-action-bar');
  const replaceBtn = document.getElementById('btn-popover-replace');
  const addVocabBtn = document.getElementById('btn-popover-add-vocab');
  const disableRuleBtn = document.getElementById('btn-popover-disable-rule');
  const askAgentBtn = document.getElementById('btn-popover-ask-agent');
  if (!bar || !badge || !msg || !diffPreview || !diagBox || !actionBar || !replaceBtn || !askAgentBtn) return;

  // In zero-popup inline mode, only open on explicit click/pin so hover never shifts the document stage.
  if (!pinned) return;

  state.activePopoverSpanId = span.id;
  state.popoverPinned = true;

  setHidden(diagBox, true);
  setHidden(actionBar, false);

  badge.textContent = `${span.pillar.toUpperCase()} · ${span.rule}`;
  msg.textContent = span.message;

  const explanationText = span.explanation || getEditorialRuleExplanation(span.pillar, span.ruleId || span.rule, span.rule);
  if (explanationEl) {
    if (explanationText) {
      explanationEl.textContent = explanationText;
      setHidden(explanationEl, false);
    } else {
      setHidden(explanationEl, true);
    }
  }

  const block = state.blocks.find((b) => b.id === span.blockId);
  if (block) {
    const diffHtml = buildSpanContextDiffHtml(block, span);
    diffPreview.innerHTML = `
      <div class="popover-diff-label">${
        span.replacement !== null && span.replacement !== undefined ? 'Before → After Preview' : 'Flagged Passage'
      }</div>
      <div class="popover-diff-body">${diffHtml}</div>
    `;
    setHidden(diffPreview, false);
  } else {
    setHidden(diffPreview, true);
  }

  if (span.replacement !== null && span.replacement !== undefined) {
    setHidden(replaceBtn, false);
    const displayRep = span.replacement === '' ? 'Cut' : `"${span.replacement}"`;
    replaceBtn.textContent = `Apply (${displayRep})`;
    replaceBtn.onclick = () => {
      applySpanInstantReplacement(span);
      hideLensPopover();
    };
  } else {
    setHidden(replaceBtn, true);
  }

  const ruleId = span.ruleId || span.rule || '';
  const cleanTerm = (span.matchedText || span.match || '').trim();
  if (addVocabBtn) {
    if (isVocabEligibleRule(ruleId) && cleanTerm && cleanTerm.split(/\s+/).length <= 4) {
      setHidden(addVocabBtn, false);
      addVocabBtn.textContent = '+ Vocab';
      addVocabBtn.onclick = () => {
        addTermToValeVocab(cleanTerm);
        hideLensPopover();
      };
    } else {
      setHidden(addVocabBtn, true);
    }
  }

  if (disableRuleBtn) {
    if (span.pillar === 'vale' && ruleId && ruleId.includes('.')) {
      setHidden(disableRuleBtn, false);
      disableRuleBtn.textContent = 'Mute rule';
      disableRuleBtn.onclick = () => {
        setValeRuleEnabled(ruleId, false);
        hideLensPopover();
      };
    } else {
      setHidden(disableRuleBtn, true);
    }
  }

  askAgentBtn.innerHTML = `${ICONS.aiWand(13)}<span>Local Rewrite</span>`;
  askAgentBtn.onclick = () => {
    hideLensPopover();
    dispatchContextualSpanFixToAgent(span);
  };

  setHidden(bar, false);
}

export function showBlockDiagnosticPopover(_anchorEl, block, diag) {
  const bar = document.getElementById('lens-inspector-bar');
  const badge = document.getElementById('popover-pillar-badge');
  const msg = document.getElementById('popover-message');
  const explanationEl = document.getElementById('popover-explanation');
  const diffPreview = document.getElementById('popover-diff-preview');
  const diagBox = document.getElementById('popover-block-diag');
  const actionBar = document.getElementById('popover-action-bar');
  if (!bar || !badge || !msg || !diffPreview || !diagBox || !actionBar) return;

  state.popoverPinned = true;
  state.activePopoverSpanId = null;

  badge.textContent = `PARAGRAPH HEALTH · L${block.startLine}-${block.endLine}`;
  msg.textContent = `${diag.wordCount} words · ${diag.sentenceCount} sentence(s) · ${diag.complexWords} complex`;

  if (explanationEl) setHidden(explanationEl, true);
  setHidden(diffPreview, true);
  setHidden(actionBar, true);
  setHidden(diagBox, false);

  const fogLabel = typeof diag.fog === 'number' && !Number.isNaN(diag.fog) ? diag.fog.toFixed(1) : '—';

  diagBox.innerHTML = `
    <div class="diag-metrics-row">
      <div class="diag-metric-pill"><span>Fog</span><strong>${fogLabel}</strong></div>
      <div class="diag-metric-pill"><span>Slop</span><strong>${diag.slopCount}</strong></div>
      <div class="diag-metric-pill"><span>Vale</span><strong>${diag.valeCount}</strong></div>
      <div class="diag-metric-pill"><span>Long</span><strong>${diag.fogSpanCount}</strong></div>
    </div>
    <div class="diag-issues-list"></div>
    <div class="diag-footer-actions">
      <button class="m3-btn m3-btn-tonal" type="button" data-action="diag-ask-agent">${ICONS.aiWand(13)}<span>Local Fix (${diag.spans.length})</span></button>
      <button class="m3-btn m3-btn-outlined" type="button" data-action="diag-tourney">${ICONS.tourney(13)}<span>3 Angles</span></button>
      <button class="m3-btn m3-btn-outlined" type="button" data-action="diag-stage-dock">${ICONS.attach(13)}<span>Stage to Dock</span></button>
    </div>
  `;

  const listEl = diagBox.querySelector('.diag-issues-list');
  if (diag.spans.length === 0) {
    listEl.innerHTML = `<div class="diag-clean-row">${ICONS.check(13)}<span>Clean paragraph. No Slop, Vale, or readability alerts.</span></div>`;
  } else {
    for (const sp of diag.spans) {
      const item = document.createElement('div');
      item.className = 'diag-issue-card';
      const diffHtml = buildSpanContextDiffHtml(block, sp);
      const hasFix = sp.replacement !== null && sp.replacement !== undefined;
      const isVale = sp.pillar === 'vale';
      const ruleId = sp.ruleId || sp.rule || '';
      const term = (sp.matchedText || sp.match || '').trim();
      const expl = sp.explanation || getEditorialRuleExplanation(sp.pillar, ruleId, sp.rule);

      item.innerHTML = `
        <div class="diag-issue-head">
          <span class="popover-pillar-tag">${escapeHtml(sp.pillar.toUpperCase())} · ${escapeHtml(sp.rule)}</span>
        </div>
        <div class="diag-issue-msg">${escapeHtml(sp.message)}</div>
        ${expl ? `<div class="diag-issue-expl">${escapeHtml(expl)}</div>` : ''}
        <div class="popover-diff-body diag-issue-diff">${diffHtml}</div>
        <div class="diag-issue-actions">
          ${hasFix ? `<button class="m3-btn m3-btn-primary" type="button" data-action="fix-span">Apply (${escapeHtml(sp.replacement === '' ? 'Cut' : `"${sp.replacement}"`)})</button>` : ''}
          ${isVocabEligibleRule(ruleId) && term && term.split(/\s+/).length <= 4 ? `<button class="m3-btn m3-btn-outlined" type="button" data-action="vocab-span">+ Vocab</button>` : ''}
          ${isVale && ruleId.includes('.') ? `<button class="m3-btn m3-btn-outlined" type="button" data-action="mute-span">Mute</button>` : ''}
          <button class="m3-btn m3-btn-tonal" type="button" data-action="ask-agent-span">${ICONS.aiWand(12)}<span>Local Rewrite</span></button>
        </div>
      `;

      item.querySelector('[data-action="fix-span"]')?.addEventListener('click', (e) => {
        e.stopPropagation();
        applySpanInstantReplacement(sp);
        hideLensPopover();
      });
      item.querySelector('[data-action="vocab-span"]')?.addEventListener('click', (e) => {
        e.stopPropagation();
        addTermToValeVocab(term);
        hideLensPopover();
      });
      item.querySelector('[data-action="mute-span"]')?.addEventListener('click', (e) => {
        e.stopPropagation();
        setValeRuleEnabled(ruleId, false);
        hideLensPopover();
      });
      item.querySelector('[data-action="ask-agent-span"]')?.addEventListener('click', (e) => {
        e.stopPropagation();
        hideLensPopover();
        dispatchContextualSpanFixToAgent(sp);
      });

      listEl.appendChild(item);
    }
  }

  diagBox.querySelector('[data-action="diag-ask-agent"]')?.addEventListener('click', () => {
    hideLensPopover();
    openCommandPaletteForBlock(
      block.id,
      '',
      `Resolve all ${diag.spans.length} flagged readability, AI slop, and Vale style findings in this paragraph while preserving its technical meaning and voice.`,
      'readability'
    );
  });

  diagBox.querySelector('[data-action="diag-tourney"]')?.addEventListener('click', () => {
    hideLensPopover();
    launchVariantTournamentForBlock(block.id);
  });

  diagBox.querySelector('[data-action="diag-stage-dock"]')?.addEventListener('click', () => {
    hideLensPopover();
    stagePassageToAgentDock(block, '', true);
  });

  setHidden(bar, false);
}

export function scheduleHideLensPopover() {
  // No-op in click-to-inspect inline drawer mode so hovering away never collapses an open card.
}

export function hideLensPopover() {
  setHidden('lens-inspector-bar', true);
  state.activePopoverSpanId = null;
  state.popoverPinned = false;
}

export function renderSeoAndGeoPopover() {
  document.querySelectorAll('.seg-btn[data-doc-type]').forEach((chip) => {
    const active = chip.dataset.docType === state.docType;
    chip.classList.toggle('active', active);
    chip.setAttribute('aria-pressed', active ? 'true' : 'false');
  });

  const seoRes = state.audit?.seo || null;
  const seoScore = typeof seoRes?.score === 'number' ? Math.round(seoRes.score) : state.metrics?.seo;
  const geoScore = typeof seoRes?.geo_score === 'number' ? Math.round(seoRes.geo_score) : null;

  const seoScoreEl = document.getElementById('seo-score-val');
  if (seoScoreEl) {
    seoScoreEl.textContent = seoScore !== null && seoScore !== undefined ? `${seoScore}%` : '—';
  }
  const geoScoreEl = document.getElementById('geo-score-val');
  if (geoScoreEl) {
    geoScoreEl.textContent = geoScore !== null && geoScore !== undefined ? `${geoScore}%` : '—';
  }

  const splitEl = document.getElementById('seo-metadata-split');
  if (splitEl) {
    const meta = seoRes?.metadata || null;
    const summary = String(meta?.summary ?? '').trim();
    const description = String(meta?.description ?? '').trim();
    const sumLen = typeof meta?.summary_length === 'number' ? meta.summary_length : summary.length;
    const descLen = typeof meta?.description_length === 'number' ? meta.description_length : description.length;
    const sumStatus = sumLen >= 80 && sumLen <= 180 ? 'pass' : sumLen > 0 ? 'warn' : 'fail';
    const descStatus = descLen >= 120 && descLen <= 160 ? 'pass' : descLen > 0 ? 'warn' : 'fail';
    const isDuplicate = Boolean(meta?.summary_equals_description);

    splitEl.innerHTML = `
      <div class="seo-meta-card status-${sumStatus}">
        <div class="seo-meta-card-top">
          <span>Human Card <code>summary</code> (80-180 chars)</span>
          <span class="cmd-row-badge">${sumLen} chars</span>
        </div>
        <div class="seo-meta-preview">${
          summary ? escapeHtml(summary) : 'Missing frontmatter summary field.'
        }</div>
      </div>
      <div class="seo-meta-card status-${descStatus}">
        <div class="seo-meta-card-top">
          <span>Search / LLM <code>description</code> (120-160 chars)</span>
          <span class="cmd-row-badge">${descLen} chars</span>
        </div>
        <div class="seo-meta-preview">${
          description ? escapeHtml(description) : 'Missing frontmatter description field.'
        }</div>
      </div>
      ${
        isDuplicate
          ? `<div class="seo-check-item status-warn"><strong class="seo-check-label">${ICONS.warning(13)}<span>Duplicate Metadata</span></strong><span>summary and description should be distinct</span></div>`
          : ''
      }
    `;
  }

  const renderCheckList = (stripEl, checks) => {
    if (!stripEl) return;
    stripEl.innerHTML = '';
    for (const chk of checks) {
      const rawStatus = (chk.status || 'pass').toLowerCase();
      const statusClass = rawStatus === 'warning' ? 'warn' : rawStatus;
      const icon =
        rawStatus === 'pass'
          ? ICONS.check(13)
          : rawStatus === 'warning' || rawStatus === 'warn'
            ? ICONS.warning(13)
            : ICONS.close(13);
      const row = document.createElement('div');
      row.className = `seo-check-item status-${statusClass}`;
      row.innerHTML = `
        <strong class="seo-check-label">${icon}<span>${escapeHtml(chk.name)}</span></strong>
        <span class="seo-check-desc">${escapeHtml(chk.description || '')}</span>
      `;
      stripEl.appendChild(row);
    }
  };

  renderCheckList(
    document.getElementById('geo-checks-strip'),
    Array.isArray(seoRes?.geo_checks) ? seoRes.geo_checks : []
  );
  renderCheckList(
    document.getElementById('seo-checks-strip'),
    Array.isArray(seoRes?.checks) ? seoRes.checks : []
  );
}

// ---------------------------------------------------------------------------
// Vale Rules & Vocabulary (Layer 2 Workspace Overrides inside Settings Dialog)
// ---------------------------------------------------------------------------

export async function loadValeRulesAndVocab(scopeOverride = undefined) {
  const targetScope =
    scopeOverride === 'global' || scopeOverride === 'local'
      ? scopeOverride
      : state.valeRulesData.scope === 'global'
        ? 'global'
        : 'local';
  state.valeRulesData.scope = targetScope;
  renderValeRulesTab();
  renderVocabTab();
  if (state.needsWorkspace || !state.workspacePath) {
    return;
  }
  try {
    const res = await callMcpTool('app_vale_rules', {
      action: 'list',
      scope: targetScope,
      path: state.filePath || '',
      workspace: state.workspacePath || '',
    });
    updateValeStateFromResponse(res, targetScope);
    renderValeRulesTab();
    renderVocabTab();
  } catch (err) {
    showError(`Failed to load Vale rules & vocabulary: ${err.message}`);
  }
}

function updateValeStateFromResponse(res, requestedScope = undefined) {
  if (!res || typeof res !== 'object') return;
  if (requestedScope === 'global' || requestedScope === 'local') {
    state.valeRulesData.scope = requestedScope;
  } else if (res.scope === 'global' || res.scope === 'local') {
    state.valeRulesData.scope = res.scope;
  }
  state.valeRulesData.configPath = res.config_path || '';
  state.valeRulesData.globalConfigPath = res.global_config_path || '';
  state.valeRulesData.localConfigPath = res.local_config_path || '';
  state.valeRulesData.hasLocalConfig = Boolean(res.has_local_config);
  if (Array.isArray(res.rules)) state.valeRulesData.rules = res.rules;
  if (Array.isArray(res.vocab_terms)) state.valeRulesData.vocabTerms = res.vocab_terms;
  if (Array.isArray(res.global_vocab_terms)) state.valeRulesData.globalVocabTerms = res.global_vocab_terms;
  if (Array.isArray(res.local_vocab_terms)) state.valeRulesData.localVocabTerms = res.local_vocab_terms;
  if (Array.isArray(res.merged_vocab_terms)) state.valeRulesData.mergedVocabTerms = res.merged_vocab_terms;
}

export async function setValeSettingsScope(scope) {
  const nextScope = scope === 'global' ? 'global' : 'local';
  state.valeRulesData.scope = nextScope;
  state.workspaceConfig.valeScope = nextScope;
  document.querySelectorAll('.vale-scope-btn').forEach((btn) => {
    const active = btn.dataset.valeScope === nextScope;
    btn.classList.toggle('active', active);
    btn.setAttribute('aria-pressed', active ? 'true' : 'false');
  });
  await saveWorkspaceSettingsPatch({ valeScope: nextScope });
  await loadValeRulesAndVocab(nextScope);
}

export async function setValeRuleEnabled(ruleId, enabled, scopeOverride = undefined) {
  if (state.needsWorkspace || !state.workspacePath) return;
  const targetScope =
    scopeOverride === 'global' || scopeOverride === 'local'
      ? scopeOverride
      : state.valeRulesData.scope === 'global'
        ? 'global'
        : 'local';
  try {
    clearError();
    if (!enabled) {
      state.spans = state.spans.filter((s) => !(s.pillar === 'vale' && s.rule === ruleId));
      if (state.metrics) {
        state.metrics.vale = state.spans.filter((s) => s.pillar === 'vale').length;
      }
      updateHeaderTelemetry();
      renderCanvas();
    }
    const res = await callMcpTool('app_vale_rules', {
      action: 'set_rule',
      scope: targetScope,
      path: state.filePath || '',
      workspace: state.workspacePath || '',
      rule_id: ruleId,
      enabled: Boolean(enabled),
    });
    updateValeStateFromResponse(res, targetScope);
    renderValeRulesTab();
    flashSettingsSaved(targetScope === 'local' ? 'workspace' : 'plugin');
    await syncDocumentToDisk(
      'user',
      `${enabled ? 'Enabled' : 'Muted'} Vale rule ${ruleId} (${targetScope})`,
      { forceRender: true }
    );
  } catch (err) {
    showError(`Failed to update Vale rule "${ruleId}": ${err.message}`);
  }
}

export async function resetValeRuleToGlobal(ruleId) {
  if (state.needsWorkspace || !state.workspacePath) return;
  const currentScope = state.valeRulesData.scope === 'global' ? 'global' : 'local';
  try {
    clearError();
    const res = await callMcpTool('app_vale_rules', {
      action: 'reset_rule',
      scope: 'local',
      path: state.filePath || '',
      workspace: state.workspacePath || '',
      rule_id: ruleId,
    });
    updateValeStateFromResponse(res, currentScope);
    renderValeRulesTab();
    flashSettingsSaved('workspace');
    await syncDocumentToDisk('user', `Reset project override for Vale rule ${ruleId}`, {
      forceRender: true,
    });
  } catch (err) {
    showError(`Failed to reset Vale rule "${ruleId}": ${err.message}`);
  }
}

export async function addTermToValeVocab(term, scopeOverride = undefined) {
  if (state.needsWorkspace || !state.workspacePath) return;
  const clean = (term || '').trim();
  if (!clean) return;
  const targetScope =
    scopeOverride === 'global' || scopeOverride === 'local'
      ? scopeOverride
      : state.valeRulesData.scope === 'global'
        ? 'global'
        : 'local';
  try {
    clearError();
    const lowerClean = clean.toLowerCase();
    state.spans = state.spans.filter(
      (s) => !(s.pillar === 'vale' && String(s.matchedText || s.match || '').trim().toLowerCase() === lowerClean)
    );
    if (state.metrics) {
      state.metrics.vale = state.spans.filter((s) => s.pillar === 'vale').length;
    }
    updateHeaderTelemetry();
    renderCanvas();

    const res = await callMcpTool('app_vale_rules', {
      action: 'add_vocab',
      scope: targetScope,
      path: state.filePath || '',
      workspace: state.workspacePath || '',
      term: clean,
      case_insensitive: true,
    });
    updateValeStateFromResponse(res, targetScope);
    renderVocabTab();
    flashSettingsSaved(targetScope === 'local' ? 'workspace' : 'plugin');
    showStudioToast(`Added "${clean}" to vocabulary`);
    await syncDocumentToDisk('user', `Added "${clean}" to ${targetScope} vocabulary`, { forceRender: true });
  } catch (err) {
    showError(`Failed to add "${clean}" to vocabulary: ${err.message}`);
  }
}

export async function removeTermFromValeVocab(term, scopeOverride = undefined) {
  if (state.needsWorkspace || !state.workspacePath) return;
  const clean = (term || '').trim();
  if (!clean) return;
  const uiScope = state.valeRulesData.scope === 'global' ? 'global' : 'local';
  const targetScope =
    scopeOverride === 'global' || scopeOverride === 'local' ? scopeOverride : uiScope;
  try {
    clearError();
    const res = await callMcpTool('app_vale_rules', {
      action: 'remove_vocab',
      scope: targetScope,
      path: state.filePath || '',
      workspace: state.workspacePath || '',
      term: clean,
    });
    updateValeStateFromResponse(res, uiScope);
    renderVocabTab();
    flashSettingsSaved(targetScope === 'local' ? 'workspace' : 'plugin');
    await syncDocumentToDisk('user', `Removed "${clean}" from ${targetScope} vocabulary`, { forceRender: true });
  } catch (err) {
    showError(`Failed to remove "${clean}" from vocabulary: ${err.message}`);
  }
}

export function renderValeRulesTab() {
  const listEl = document.getElementById('vale-rules-list');
  const pathBadge = document.getElementById('vale-config-path-badge');
  const filterBtn = document.getElementById('vale-filter-active-btn');
  if (!listEl) return;

  const activeScope = state.valeRulesData.scope === 'global' ? 'global' : 'local';
  document.querySelectorAll('.vale-scope-btn').forEach((btn) => {
    const active = btn.dataset.valeScope === activeScope;
    btn.classList.toggle('active', active);
    btn.setAttribute('aria-pressed', active ? 'true' : 'false');
  });

  if (pathBadge) {
    const scopePrefix = activeScope === 'local' ? 'Project' : 'Global';
    pathBadge.textContent = state.valeRulesData.configPath
      ? `${scopePrefix}: ${state.valeRulesData.configPath}`
      : '';
  }
  if (filterBtn) {
    filterBtn.setAttribute('aria-pressed', state.valeRulesData.onlyActiveInDoc ? 'true' : 'false');
    filterBtn.classList.toggle('active', state.valeRulesData.onlyActiveInDoc);
  }

  const activeDocRuleCounts = new Map();
  for (const sp of state.spans) {
    if (sp.pillar === 'vale') {
      const id = sp.ruleId || sp.rule;
      activeDocRuleCounts.set(id, (activeDocRuleCounts.get(id) || 0) + 1);
    }
  }

  const rules = [...state.valeRulesData.rules];
  for (const [docRuleId, count] of activeDocRuleCounts.entries()) {
    if (!rules.some((r) => r.id === docRuleId)) {
      rules.unshift({ id: docRuleId, enabled: true, activeCount: count });
    }
  }

  const q = (state.valeRulesData.filterQuery || '').trim().toLowerCase();
  const filtered = rules.filter((r) => {
    const id = String(r.id || '');
    const desc = String(r.description || '');
    const count = activeDocRuleCounts.get(id) || r.activeCount || 0;
    if (state.valeRulesData.onlyActiveInDoc && count === 0) return false;
    if (q && !id.toLowerCase().includes(q) && !desc.toLowerCase().includes(q)) return false;
    return true;
  });

  listEl.innerHTML = '';
  if (state.needsWorkspace || !state.workspacePath) {
    listEl.innerHTML = `<div class="settings-empty-msg">Connect a workspace to view or edit grammar rules.</div>`;
    return;
  }
  if (filtered.length === 0) {
    listEl.innerHTML = `<div class="settings-empty-msg">No matching Vale rules found.</div>`;
    return;
  }

  for (const r of filtered) {
    const ruleId = String(r.id || '');
    const enabled =
      activeScope === 'global'
        ? r.global_enabled !== undefined
          ? Boolean(r.global_enabled)
          : r.enabled !== false && String(r.effective_level || r.level || '').toUpperCase() !== 'NO'
        : r.enabled !== false && String(r.effective_level || r.level || '').toUpperCase() !== 'NO';
    const docHits = activeDocRuleCounts.get(ruleId) || 0;
    const hasLocalOverride = Boolean(r.local_override);
    const hasGlobalOverride = Boolean(r.global_override);

    let sourceBadgeHtml = '';
    if (hasLocalOverride) {
      sourceBadgeHtml = `<span class="cmd-row-badge is-accent">Project</span>`;
    } else if (hasGlobalOverride) {
      sourceBadgeHtml = `<span class="cmd-row-badge">Global</span>`;
    }

    const resetBtnHtml =
      activeScope === 'local' && hasLocalOverride
        ? `<button class="settings-link-btn" type="button" data-action="reset-rule">Reset</button>`
        : '';

    const row = document.createElement('div');
    row.className = 'vale-rule-row';
    row.innerHTML = `
      <div class="vale-rule-info">
        <div class="vale-rule-title-row">
          <span class="vale-rule-id">${escapeHtml(ruleId)}</span>
          ${sourceBadgeHtml}
          ${docHits > 0 ? `<span class="cmd-row-badge">${docHits} in doc</span>` : ''}
        </div>
        ${r.description ? `<span class="vale-rule-desc">${escapeHtml(r.description)}</span>` : ''}
      </div>
      <div class="vale-rule-controls">
        ${resetBtnHtml}
        <div class="seg-control" role="group">
          <button class="seg-btn ${enabled ? 'active' : ''}" aria-pressed="${enabled}" type="button" data-enable="true">On</button>
          <button class="seg-btn ${!enabled ? 'active' : ''}" aria-pressed="${!enabled}" type="button" data-enable="false">Off</button>
        </div>
      </div>
    `;

    row.querySelector('[data-enable="true"]')?.addEventListener('click', () => {
      if (!enabled || (activeScope === 'local' && !hasLocalOverride)) {
        setValeRuleEnabled(ruleId, true, activeScope);
      }
    });
    row.querySelector('[data-enable="false"]')?.addEventListener('click', () => {
      if (enabled || (activeScope === 'local' && !hasLocalOverride)) {
        setValeRuleEnabled(ruleId, false, activeScope);
      }
    });
    row.querySelector('[data-action="reset-rule"]')?.addEventListener('click', () => {
      resetValeRuleToGlobal(ruleId);
    });

    listEl.appendChild(row);
  }
}

export function renderVocabTab() {
  const listEl = document.getElementById('vocab-list');
  if (!listEl) return;
  listEl.innerHTML = '';

  const activeScope = state.valeRulesData.scope === 'global' ? 'global' : 'local';
  const globalTerms = Array.isArray(state.valeRulesData.globalVocabTerms)
    ? state.valeRulesData.globalVocabTerms
    : state.valeRulesData.vocabTerms || [];
  const localTerms = Array.isArray(state.valeRulesData.localVocabTerms)
    ? state.valeRulesData.localVocabTerms
    : [];

  const items = [];
  if (activeScope === 'global') {
    for (const t of globalTerms) items.push({ term: t, termScope: 'global' });
    for (const t of localTerms) {
      if (!globalTerms.some((g) => g.toLowerCase() === t.toLowerCase())) {
        items.push({ term: t, termScope: 'local' });
      }
    }
  } else {
    for (const t of localTerms) items.push({ term: t, termScope: 'local' });
    for (const t of globalTerms) {
      if (!localTerms.some((l) => l.toLowerCase() === t.toLowerCase())) {
        items.push({ term: t, termScope: 'global' });
      }
    }
  }

  if (items.length === 0) {
    listEl.innerHTML = `<div class="settings-empty-msg">No custom vocabulary terms yet.</div>`;
    return;
  }

  for (const { term, termScope } of items) {
    const pill = document.createElement('span');
    pill.className = 'vocab-term-pill';
    const badgeLabel = termScope === 'local' ? 'Project' : 'Global';
    pill.innerHTML = `
      <span>${escapeHtml(term)}</span>
      <span class="cmd-row-badge">${badgeLabel}</span>
      <button class="vocab-remove-btn" type="button" aria-label="Remove ${escapeHtml(term)}">${ICONS.close(11)}</button>
    `;
    pill.querySelector('button').addEventListener('click', () => {
      removeTermFromValeVocab(term, termScope);
    });
    listEl.appendChild(pill);
  }
}

// ---------------------------------------------------------------------------
// Zone 2 Telemetry, Inline Drawers & Native <dialog> Settings
// ---------------------------------------------------------------------------

export function updateHeaderTelemetry() {
  const m = state.metrics || {};
  const isHeatmapActive = Boolean(state.activeLenses?.has('heatmap'));
  const slopActive = Boolean(state.activeLenses?.has('slop'));
  const valeActive = Boolean(state.activeLenses?.has('vale'));
  const fogActive = Boolean(state.activeLenses?.has('fog'));

  const setLensState = (id, pressed, tip, kbd) => {
    const el = document.getElementById(id);
    if (!el) return;
    el.setAttribute('aria-pressed', pressed ? 'true' : 'false');
    el.classList.toggle('active', pressed);
    setElementTooltip(el, tip, kbd, 'bottom');
  };

  setLensState('lens-btn-heatmap', isHeatmapActive, `Heatmap Lens (${isHeatmapActive ? 'On' : 'Off'})`, 'H');

  const slopLabel = m.slop !== null && m.slop !== undefined ? `AI Slop Lens · ${m.slop}/100` : 'AI Slop Lens';
  setLensState('lens-btn-slop', slopActive, slopLabel, 'S');
  setHidden('dot-lens-slop', !(typeof m.slop === 'number' && m.slop >= 25));

  const valeLabel = m.vale !== null && m.vale !== undefined ? `Vale Grammar Lens · ${m.vale}` : 'Vale Grammar Lens';
  setLensState('lens-btn-vale', valeActive, valeLabel, 'V');
  setHidden('dot-lens-vale', !(typeof m.vale === 'number' && m.vale > 0));

  const fogLabel = m.fog !== null && m.fog !== undefined ? `Gunning Fog Lens · ${m.fog}` : 'Gunning Fog Lens';
  setLensState('lens-btn-fog', fogActive, fogLabel, 'F');
  setHidden('dot-lens-fog', !(typeof m.fog === 'number' && m.fog > 16));

  const seoLabel = m.seo !== null && m.seo !== undefined ? `SEO & GEO Audit · ${m.seo}%` : 'SEO & GEO Audit';
  setLensState('btn-seo-geo', state.seoPopoverOpen, seoLabel, 'G');

  const wordBadge = document.getElementById('word-count-badge');
  if (wordBadge) wordBadge.textContent = `${m.words || 0} words`;

  updateFilePickerLabel();

  const isReaderMode = state.studioMode === 'reader';
  const totalReviews = getTotalReviewComments();
  const revBtn = document.getElementById('btn-send-review-agent');
  const revLabel = document.getElementById('review-count-label');
  const flash = state.reviewDispatchConfirmation;
  if (!isReaderMode && flash && flash.count > 0) {
    if (revLabel) revLabel.textContent = `${flash.count}`;
    if (revBtn) {
      revBtn.disabled = true;
      revBtn.classList.add('is-dispatched');
    }
    setHidden('btn-send-review-agent', false);
  } else {
    if (revLabel) revLabel.textContent = `${totalReviews}`;
    if (revBtn) {
      revBtn.disabled = totalReviews === 0;
      revBtn.classList.remove('is-dispatched');
      setElementTooltip(revBtn, 'Resolve review notes (Local AI)', '', 'bottom');
    }
    setHidden('btn-send-review-agent', isReaderMode || totalReviews === 0);
  }

  const localRewriteBtn = document.getElementById('btn-local-ai-rewrite');
  if (localRewriteBtn) {
    localRewriteBtn.disabled = false;
    setElementTooltip(localRewriteBtn, 'Local AI Rewrite', '⇧⌘K', 'bottom');
  }

  const seoFixBtn = document.getElementById('btn-seo-agent-fix');
  if (seoFixBtn) {
    seoFixBtn.disabled = false;
    setElementTooltip(seoFixBtn, 'Stage frontmatter fixes with local Gemini', '', 'bottom');
  }

  const tourneyBtn = document.getElementById('fmt-btn-tourney');
  if (tourneyBtn) {
    tourneyBtn.disabled = false;
    setElementTooltip(tourneyBtn, 'Local AI: 3 Angles', '', 'bottom');
  }

  renderSeoAndGeoPopover();
  updateUndoRedoButtons();
  renderAgentDock();
}

export function closeAllPopovers() {
  state.cmdOpen = false;
  state.cmdMode = 'default';
  state.cmdSkill = 'editor';
  state.cmdReviewId = null;
  state.seoPopoverOpen = false;
  setHidden('local-ai-bar', true);
  setHidden('seo-inline-drawer', true);
  closeFileBrowserPopover();
  const seoBtn = document.getElementById('btn-seo-geo');
  if (seoBtn) {
    seoBtn.classList.remove('active');
    seoBtn.setAttribute('aria-pressed', 'false');
  }
  const aiBtn = document.getElementById('btn-local-ai-rewrite');
  if (aiBtn) {
    aiBtn.classList.remove('active');
    aiBtn.setAttribute('aria-pressed', 'false');
  }
}

export function toggleSeoPopover() {
  const next = !state.seoPopoverOpen;
  closeAllPopovers();
  state.seoPopoverOpen = next;
  setHidden('seo-inline-drawer', !next);
  const seoBtn = document.getElementById('btn-seo-geo');
  if (seoBtn) {
    seoBtn.classList.toggle('active', next);
    seoBtn.setAttribute('aria-pressed', next ? 'true' : 'false');
  }
  if (next) renderSeoAndGeoPopover();
}

export function applyAuthSettingsPayload(res) {
  if (!res || typeof res !== 'object') return;
  const next = { ...state.aiSettings };
  if (res.aiSettings && typeof res.aiSettings === 'object') {
    Object.assign(next, res.aiSettings);
  }
  if (typeof res.env_path === 'string' && res.env_path) {
    next.envPath = res.env_path;
  }
  if (typeof res.env_exists === 'boolean') {
    next.envExists = res.env_exists;
  }
  if (res.auth && typeof res.auth === 'object') {
    if (typeof res.auth.configured === 'boolean') next.configured = res.auth.configured;
    if (typeof res.auth.backend === 'string') next.backend = res.auth.backend;
    if (typeof res.auth.source === 'string') next.credentialSource = res.auth.source;
    if (typeof res.auth.project === 'string') next.project = res.auth.project;
    if (typeof res.auth.location === 'string' && res.auth.location) next.location = res.auth.location;
    if (typeof res.auth.detail === 'string') next.detail = res.auth.detail;
  }
  state.aiSettings = next;
}

export async function refreshSettingsState() {
  const badge = document.getElementById('settings-status-badge');
  if (badge) {
    badge.textContent = 'Checking…';
    delete badge.dataset.status;
  }
  try {
    const stateRes = await callMcpTool('app_get_state', {
      workspace: state.workspacePath || '',
    });
    applyAuthSettingsPayload(stateRes);
    state.aiStateLoaded = true;
    if (stateRes?.workspaceConfig) {
      state.workspaceConfig = { ...state.workspaceConfig, ...stateRes.workspaceConfig };
    }
    if (stateRes?.workspaceDir && !state.workspacePath) {
      state.workspacePath = stateRes.workspaceDir;
      state.needsWorkspace = false;
    }
    if (stateRes?.worktree && typeof stateRes.worktree === 'object') {
      state.worktree = {
        isLinked: Boolean(stateRes.worktree.isLinked),
        branch: String(stateRes.worktree.branch || ''),
        repo: String(stateRes.worktree.repo || ''),
      };
    }
  } catch (err) {
    showError(err.message);
  }
  renderSettingsPopover();
  updateHeaderTelemetry();
  syncAISetupGateVisibility();
}

export function toggleSettingsPopover(forceOpen = undefined) {
  const dialog = document.getElementById('settings-dialog');
  if (!dialog) return;
  const isOpen = dialog.open;
  const next = typeof forceOpen === 'boolean' ? forceOpen : !isOpen;
  if (next) {
    closeAllPopovers();
    state.settingsPopoverOpen = true;
    renderSettingsPopover();
    refreshSettingsState();
    if (!state.needsWorkspace && state.workspacePath) {
      loadValeRulesAndVocab(state.workspaceConfig?.valeScope || state.valeRulesData.scope || 'local');
    } else {
      renderValeRulesTab();
      renderVocabTab();
    }
    if (!dialog.open) {
      dialog.showModal();
    }
  } else {
    state.settingsPopoverOpen = false;
    if (dialog.open) {
      dialog.close();
    }
  }
}

function getWorkspaceDisplayName() {
  if (state.workspacePath) {
    return pathBasename(state.workspacePath) || state.workspacePath;
  }
  return 'default';
}

export function flashSettingsSaved(scope = 'plugin') {
  const statusEl = document.getElementById('settings-save-status-text');
  if (!statusEl) return;
  if (scope === 'workspace') {
    statusEl.textContent = `Saved for ${getWorkspaceDisplayName()}`;
  } else {
    statusEl.textContent = 'All changes saved';
  }
}

export function setAISetupTab(tab = 'enterprise') {
  const isEnt = tab !== 'apikey';
  const entTab = document.getElementById('ai-tab-enterprise');
  const apiTab = document.getElementById('ai-tab-apikey');
  const entPanel = document.getElementById('ai-panel-enterprise');
  const apiPanel = document.getElementById('ai-panel-apikey');
  entTab?.classList.toggle('active', isEnt);
  entTab?.setAttribute('aria-selected', isEnt ? 'true' : 'false');
  apiTab?.classList.toggle('active', !isEnt);
  apiTab?.setAttribute('aria-selected', !isEnt ? 'true' : 'false');
  if (entPanel) setHidden(entPanel, !isEnt);
  if (apiPanel) setHidden(apiPanel, isEnt);
}

export function setAISetupStatus(panel, text, tone = 'info') {
  const el = document.getElementById(panel === 'apikey' ? 'ai-setup-api-status' : 'ai-setup-ent-status');
  if (!el) return;
  if (!text) {
    el.textContent = '';
    delete el.dataset.tone;
    setHidden(el, true);
    return;
  }
  el.textContent = text;
  el.dataset.tone = tone;
  setHidden(el, false);
}

function resetAISetupControls(s, preferredTab = null) {
  const defaultTab = preferredTab || (s.backend === 'gemini_api' ? 'apikey' : 'enterprise');
  setAISetupTab(defaultTab);
  const projInput = document.getElementById('ai-setup-project');
  const locInput = document.getElementById('ai-setup-location');
  if (projInput && !projInput.value && s.project) projInput.value = s.project;
  if (locInput && !locInput.value) locInput.value = s.location || 'global';
  setAISetupStatus('enterprise', '');
  setAISetupStatus('apikey', '');
  const entCont = document.getElementById('btn-ai-ent-continue');
  const apiCont = document.getElementById('btn-ai-api-continue');
  if (entCont) entCont.disabled = !(s.configured && s.backend === 'gemini_enterprise');
  if (apiCont) apiCont.disabled = !(s.configured && s.backend === 'gemini_api');
}

export function syncAISetupGateVisibility() {
  const gate = document.getElementById('ai-setup-gate');
  if (!gate) return;
  const s = state.aiSettings || {};
  const shouldShow = (state.aiStateLoaded && !s.configured) || Boolean(state.authSetupOpen);
  const wasHidden = gate.hidden;
  setHidden(gate, !shouldShow);

  const closeBtn = document.getElementById('btn-ai-setup-close');
  if (closeBtn) {
    setHidden(closeBtn, !s.configured);
  }

  if (!shouldShow) return;

  const envPathEl = document.getElementById('ai-setup-env-path');
  if (envPathEl) {
    envPathEl.textContent = s.envPath || '~/.gemini/antigravity/plugin_data/speedgrapher/.env';
  }
  const projInput = document.getElementById('ai-setup-project');
  const locInput = document.getElementById('ai-setup-location');
  if (projInput && !projInput.value && s.project) projInput.value = s.project;
  if (locInput && !locInput.value) locInput.value = s.location || 'global';

  if (wasHidden) {
    resetAISetupControls(s);
  }
}

export function openAISetupView(tab = null) {
  state.authSetupOpen = true;
  toggleSettingsPopover(false);
  closeAllPopovers();
  syncAISetupGateVisibility();
  resetAISetupControls(state.aiSettings || {}, tab);
}

export function closeAISetupView() {
  state.authSetupOpen = false;
  syncAISetupGateVisibility();
}

export function renderSettingsPopover() {
  const s = state.aiSettings || {};
  const ws = state.workspaceConfig || {};

  // AI Authentication status card
  const badge = document.getElementById('settings-status-badge');
  if (badge) {
    badge.textContent = s.configured ? 'Connected' : 'Not connected';
    badge.dataset.status = s.configured ? 'ok' : 'warn';
  }

  const providerEl = document.getElementById('settings-ro-provider');
  if (providerEl) {
    providerEl.textContent = s.providerLabel || (s.configured ? s.authMode : 'Not connected');
  }

  const defaultModelEl = document.getElementById('settings-ro-default-model');
  if (defaultModelEl) {
    defaultModelEl.textContent = s.defaultModel || 'gemini-4-hydrogen';
  }

  const projRow = document.getElementById('settings-ro-project-row');
  const projEl = document.getElementById('settings-ro-project');
  if (projRow && projEl) {
    if (s.project) {
      projEl.textContent = `${s.project} (${s.location || 'global'})`;
      setHidden(projRow, false);
    } else {
      setHidden(projRow, true);
    }
  }

  const envPathEl = document.getElementById('ai-setup-env-path');
  if (envPathEl) {
    envPathEl.textContent = s.envPath || '~/.gemini/antigravity/plugin_data/speedgrapher/.env';
  }

  const remEl = document.getElementById('settings-ro-remediation');
  if (remEl) {
    if (!s.configured && s.remediation) {
      remEl.textContent = s.remediation;
      setHidden(remEl, false);
    } else {
      setHidden(remEl, true);
    }
  }

  // Layer 2: Workspace Overrides
  const wsNameEl = document.getElementById('settings-workspace-name');
  if (wsNameEl) {
    wsNameEl.textContent = getWorkspaceDisplayName();
  }

  const overrideVal = String(ws.modelOverride || s.modelOverride || '').trim();
  const modelInput = document.getElementById('settings-model-input');
  if (modelInput && document.activeElement !== modelInput) {
    modelInput.value = overrideVal;
    modelInput.placeholder = `Use default (${s.defaultModel || 'gemini-4-hydrogen'})`;
  }
  const inheritBadge = document.getElementById('settings-model-inherit-badge');
  const resetBtn = document.getElementById('btn-reset-model-override');
  if (inheritBadge) setHidden(inheritBadge, Boolean(overrideVal));
  if (resetBtn) setHidden(resetBtn, !overrideVal);

  const activeThinking = (ws.thinkingLevel || s.thinkingLevel || 'LOW').toUpperCase();
  document.querySelectorAll('.settings-thinking-btn').forEach((btn) => {
    const active = btn.dataset.thinkingLevel === activeThinking;
    btn.classList.toggle('active', active);
    btn.setAttribute('aria-pressed', active ? 'true' : 'false');
  });

  const activeDocType = ws.docType || state.docType || 'auto';
  document.querySelectorAll('.settings-seo-profile-btn').forEach((btn) => {
    const active = btn.dataset.wsDocType === activeDocType;
    btn.classList.toggle('active', active);
    btn.setAttribute('aria-pressed', active ? 'true' : 'false');
  });

  const kwInput = document.getElementById('settings-keyword-input');
  if (kwInput && document.activeElement !== kwInput) {
    kwInput.value = ws.keyword ?? state.keyword ?? '';
  }

  // Layer 3: Appearance & Handoff
  const themePref = !state.userToggledTheme ? 'host' : state.themeMode === 'dark' ? 'dark' : 'light';
  document.querySelectorAll('.settings-theme-btn').forEach((btn) => {
    const active = btn.dataset.themePref === themePref;
    btn.classList.toggle('active', active);
    btn.setAttribute('aria-pressed', active ? 'true' : 'false');
  });

  const includeLinesChk = document.getElementById('settings-include-lines-check');
  if (includeLinesChk) {
    includeLinesChk.checked = state.includeLineRanges !== false;
  }
}

export async function saveWorkspaceSettingsPatch(workspacePatch = {}) {
  try {
    clearError();
    const res = await callMcpTool('app_save_settings', {
      workspace: state.workspacePath || '',
      workspaceConfig: workspacePatch,
    });
    if (res?.aiSettings) {
      state.aiSettings = { ...state.aiSettings, ...res.aiSettings };
    }
    if (res?.workspaceConfig) {
      state.workspaceConfig = { ...state.workspaceConfig, ...res.workspaceConfig };
    }
    renderSettingsPopover();
    flashSettingsSaved('workspace');
    setSyncStatus('synced', `Saved for ${getWorkspaceDisplayName()}`);
    if (state.pendingTournamentBlockId && state.aiSettings.configured) {
      const pendingId = state.pendingTournamentBlockId;
      state.pendingTournamentBlockId = null;
      launchVariantTournamentForBlock(pendingId);
    }
  } catch (err) {
    showError(err.message);
  }
}

export async function saveUiSettingsPatch(uiPatch = {}) {
  try {
    clearError();
    const res = await callMcpTool('app_save_settings', {
      workspace: state.workspacePath || '',
      ui: uiPatch,
    });
    if (res?.uiState) {
      if (typeof res.uiState.includeLineRanges === 'boolean') {
        state.includeLineRanges = res.uiState.includeLineRanges;
      }
    }
    renderSettingsPopover();
    renderAgentDock();
    flashSettingsSaved('plugin');
  } catch (err) {
    showError(err.message);
  }
}
