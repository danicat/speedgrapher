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
  resolveEffectiveSettings,
  getScopedSettingValue,
  isWorkspaceOverridden,
  applySettingsPatch,
  resetWorkspaceOverrideKey,
} from '@danicat/mcp-app-kit-ui/settings';
import { renderWorkspaceOverrideIndicator } from '@danicat/mcp-app-kit-ui/settings-dialog';
import {
  ensureAIAuth,
  openConfigureAISupport,
} from '@danicat/mcp-app-kit-ui/auth-setup';
import { createModelSelector } from '@danicat/mcp-app-kit-ui/model-picker';
import {
  createToolbarLayoutSetting,
  isToolbarLayout,
} from '@danicat/mcp-app-kit-ui/toolbar';
import { applyThemePreference } from '@danicat/mcp-app-kit-ui/theme';
import {
  state,
  DEFAULT_TWO_TIER_SETTINGS,
  runtime,
  setHidden,
  escapeHtml,
  pathBasename,
  isScratchWorkspacePath,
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

  askAgentBtn.innerHTML = `${ICONS.aiWand(13)}<span>AI Rewrite</span>`;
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
      <button class="m3-btn m3-btn-tonal" type="button" data-action="diag-ask-agent">${ICONS.aiWand(13)}<span>AI Fix (${diag.spans.length})</span></button>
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
          <button class="m3-btn m3-btn-tonal" type="button" data-action="ask-agent-span">${ICONS.aiWand(12)}<span>AI Rewrite</span></button>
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
    listEl.innerHTML = `<div class="settings-empty-msg">Select a folder to view or edit grammar rules.</div>`;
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
      setElementTooltip(revBtn, 'Resolve Notes', '', 'bottom');
    }
    setHidden('btn-send-review-agent', isReaderMode || totalReviews === 0);
  }

  const localRewriteBtn = document.getElementById('btn-local-ai-rewrite');
  if (localRewriteBtn) {
    localRewriteBtn.disabled = false;
    setElementTooltip(localRewriteBtn, 'AI Rewrite', '⇧⌘K', 'bottom');
  }

  const seoFixBtn = document.getElementById('btn-seo-agent-fix');
  if (seoFixBtn) {
    seoFixBtn.disabled = false;
    setElementTooltip(seoFixBtn, 'Stage frontmatter fixes with App AI', '', 'bottom');
  }

  const tourneyBtn = document.getElementById('fmt-btn-tourney');
  if (tourneyBtn) {
    tourneyBtn.disabled = false;
    setElementTooltip(tourneyBtn, '3 Angles', '', 'bottom');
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

let authSetupController = null;
let aiAuthDialog = null;
let settingsDialogHandle = null;
let themeBindingHandle = null;
let onToolbarLayoutChangeCb = null;
let modelSelectorHandle = null;
let toolbarLayoutSettingHandle = null;

export function setThemeBindingHandle(handle) {
  themeBindingHandle = handle;
}

export function setAuthSetupController(controller) {
  authSetupController = controller;
}

export function setAIAuthDialog(dialog) {
  aiAuthDialog = dialog;
}

export function setSettingsDialog(dialog) {
  settingsDialogHandle = dialog;
}

export function setOnToolbarLayoutChange(cb) {
  onToolbarLayoutChangeCb = cb;
}

export async function ensureAppAIAuth(reason = 'Configure App AI credentials to run this feature.') {
  if (!aiAuthDialog) return null;
  return await ensureAIAuth(aiAuthDialog, { reason });
}

export function toAuthStatusSnapshot(res = null) {
  const fallback = state.aiSettings || {};
  const auth = res?.auth && typeof res.auth === 'object' ? res.auth : {};
  const rawBackend = auth.backend ?? fallback.backend ?? 'none';
  const backend =
    rawBackend === 'gemini_enterprise' || rawBackend === 'gemini_api'
      ? rawBackend
      : 'none';
  return {
    configured: typeof auth.configured === 'boolean' ? auth.configured : Boolean(fallback.configured),
    backend,
    envPath:
      (typeof res?.env_path === 'string' && res.env_path) ||
      fallback.envPath ||
      '~/.gemini/antigravity/plugin_data/speedgrapher/.env',
    envExists: typeof res?.env_exists === 'boolean' ? res.env_exists : Boolean(fallback.envExists),
    source: typeof auth.source === 'string' ? auth.source : fallback.credentialSource || '',
    project: typeof auth.project === 'string' ? auth.project : fallback.project || '',
    location: (typeof auth.location === 'string' && auth.location) || fallback.location || 'global',
    detail: typeof auth.detail === 'string' ? auth.detail : fallback.detail || '',
  };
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
    if (typeof res.auth.source === 'string') next.credentialSource = res.auth.source;
    if (typeof res.auth.project === 'string') next.project = res.auth.project;
    if (typeof res.auth.location === 'string' && res.auth.location) next.location = res.auth.location;
    if (typeof res.auth.detail === 'string') next.detail = res.auth.detail;
    if (typeof res.auth.backend === 'string') {
      next.backend = res.auth.backend;
      if (res.auth.backend === 'gemini_enterprise') {
        if (next.project) {
          next.providerLabel = `Gemini Enterprise (${next.project} · ${next.location || 'global'})`;
        } else if (!res.aiSettings?.providerLabel) {
          next.providerLabel = 'Gemini Enterprise (Vertex AI)';
        }
      } else if (res.auth.backend === 'gemini_api') {
        next.providerLabel = 'Gemini Developer API';
      } else if (!next.configured) {
        next.providerLabel = 'Not configured';
      }
    }
  }
  state.aiSettings = next;
  if (authSetupController) {
    authSetupController.receiveStatusUpdate(toAuthStatusSnapshot(res));
  }
  syncSettingsAuthCard();
}

export function syncSettingsAuthCard() {
  if (!settingsDialogHandle) return;
  settingsDialogHandle.setAuthStatus(toAuthStatusSnapshot(), () => {
    if (aiAuthDialog) {
      openConfigureAISupport(aiAuthDialog, {
        reason: 'Configure App AI credentials for Speedgrapher.',
      });
    }
  });
}

function normalizeTwoTierPrefs(raw) {
  if (!raw || typeof raw !== 'object') return {};
  const out = {};
  if (typeof raw.theme === 'string') {
    out.theme = raw.theme === 'light' || raw.theme === 'dark' ? raw.theme : 'system';
  } else if (typeof raw.themeMode === 'string') {
    out.theme = raw.themeMode === 'light' || raw.themeMode === 'dark' ? raw.themeMode : 'system';
  }
  if (typeof raw.defaultMode === 'string' && raw.defaultMode) out.defaultMode = raw.defaultMode;
  else if (typeof raw.studioMode === 'string' && raw.studioMode) out.defaultMode = raw.studioMode;
  if (typeof raw.docType === 'string' && raw.docType) out.docType = raw.docType;
  if (Array.isArray(raw.activeLenses)) out.activeLenses = [...raw.activeLenses];
  if (typeof raw.includeLineRanges === 'boolean') out.includeLineRanges = raw.includeLineRanges;
  if (isToolbarLayout(raw.toolbarLayout)) out.toolbarLayout = raw.toolbarLayout;
  if (typeof raw.model === 'string') out.model = raw.model;
  else if (typeof raw.modelOverride === 'string') out.model = raw.modelOverride;
  if (typeof raw.thinkingLevel === 'string' && raw.thinkingLevel) out.thinkingLevel = raw.thinkingLevel.toUpperCase();
  if (typeof raw.valeScope === 'string' && raw.valeScope) out.valeScope = raw.valeScope;
  if (typeof raw.markdownFileViewer === 'boolean') out.markdownFileViewer = raw.markdownFileViewer;
  return out;
}

export function applyTwoTierSettingsFromPayload(res) {
  if (!res || typeof res !== 'object') return;
  const workspaceBound = Boolean(state.workspacePath);
  let globalPrefs = state.twoTierSettings?.global || {};
  let workspacePrefs = state.twoTierSettings?.workspace || {};
  let globalPath = state.twoTierSettings?.globalPath || '';
  let workspacePath = state.twoTierSettings?.workspacePath || '';

  if (res.settings && typeof res.settings === 'object') {
    if (res.settings.global && typeof res.settings.global === 'object') {
      globalPrefs = normalizeTwoTierPrefs(res.settings.global);
    }
    if (res.settings.workspace && typeof res.settings.workspace === 'object') {
      workspacePrefs = normalizeTwoTierPrefs(res.settings.workspace);
    }
    if (typeof res.settings.globalPath === 'string') globalPath = res.settings.globalPath;
    if (typeof res.settings.workspacePath === 'string') workspacePath = res.settings.workspacePath;
  } else {
    if (res.uiState && typeof res.uiState === 'object') {
      globalPrefs = { ...globalPrefs, ...normalizeTwoTierPrefs(res.uiState) };
    }
    if (workspaceBound && res.workspaceConfig && typeof res.workspaceConfig === 'object') {
      const wsNorm = normalizeTwoTierPrefs(res.workspaceConfig);
      workspacePrefs = { ...workspacePrefs, ...wsNorm };
    }
  }

  state.twoTierSettings = resolveEffectiveSettings(
    { ...DEFAULT_TWO_TIER_SETTINGS, activeLenses: [...DEFAULT_TWO_TIER_SETTINGS.activeLenses] },
    globalPrefs,
    workspacePrefs,
    { workspaceBound, globalPath, workspacePath }
  );

  const eff = state.twoTierSettings.effective;
  if (typeof eff.includeLineRanges === 'boolean') {
    state.includeLineRanges = eff.includeLineRanges;
  }
  if (isToolbarLayout(eff.toolbarLayout)) {
    state.toolbarLayout = eff.toolbarLayout;
    onToolbarLayoutChangeCb?.(eff.toolbarLayout);
  }
  if (eff.valeScope === 'local' || eff.valeScope === 'global') {
    state.valeRulesData.scope = eff.valeScope;
    state.workspaceConfig.valeScope = eff.valeScope;
  }
  if (typeof eff.model === 'string') {
    state.workspaceConfig.modelOverride = eff.model;
    state.aiSettings.modelOverride = eff.model;
    state.aiSettings.model = eff.model || state.aiSettings.defaultModel || 'gemini-helium';
  }
  if (typeof eff.thinkingLevel === 'string' && eff.thinkingLevel) {
    state.workspaceConfig.thinkingLevel = eff.thinkingLevel;
    state.aiSettings.thinkingLevel = eff.thinkingLevel;
  }
}

export async function refreshSettingsState() {
  try {
    const stateRes = await callMcpTool('app_get_state', {
      workspace: state.workspacePath || '',
    });
    applyAuthSettingsPayload(stateRes);
    state.aiStateLoaded = true;
    if (stateRes?.workspaceConfig) {
      state.workspaceConfig = { ...state.workspaceConfig, ...stateRes.workspaceConfig };
    }
    if (stateRes?.workspaceDir && !isScratchWorkspacePath(stateRes.workspaceDir) && !state.workspacePath) {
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
    applyTwoTierSettingsFromPayload(stateRes);
  } catch {
    showError('Could not load Settings right now. Close and reopen Settings to retry.');
  }
  renderSettingsPopover();
  updateHeaderTelemetry();
}

let pendingSettingsPatches = { global: {}, workspace: {} };
let pendingModelState = { dirty: false, valid: true, verified: true, modelId: '' };
let verifiedStagedModel = { scope: '', modelId: '' };
let settingsSessionGen = 0;
let modelSelectorScope = '';
let modelSelectorSnapshotKey = '';

function settingsValuesEqual(key, a, b) {
  if (key === 'activeLenses') {
    const arrA = Array.isArray(a) ? Array.from(new Set(a.map((x) => String(x).toLowerCase()))).sort() : [];
    const arrB = Array.isArray(b) ? Array.from(new Set(b.map((x) => String(x).toLowerCase()))).sort() : [];
    if (arrA.length !== arrB.length) return false;
    return arrA.every((v, i) => v === arrB[i]);
  }
  return a === b;
}

function hasPendingSettingsChanges() {
  return (
    Object.keys(pendingSettingsPatches.global).length > 0 ||
    Object.keys(pendingSettingsPatches.workspace).length > 0 ||
    pendingModelState.dirty
  );
}

function getEffectiveDraftSettings() {
  let draft = state.twoTierSettings;
  if (Object.keys(pendingSettingsPatches.global).length > 0) {
    draft = applySettingsPatch(draft, 'global', pendingSettingsPatches.global);
  }
  if (state.workspacePath && Object.keys(pendingSettingsPatches.workspace).length > 0) {
    const wsSetPatch = {};
    for (const [k, v] of Object.entries(pendingSettingsPatches.workspace)) {
      if (v === null) {
        draft = resetWorkspaceOverrideKey(draft, k);
      } else {
        wsSetPatch[k] = v;
      }
    }
    if (Object.keys(wsSetPatch).length > 0) {
      draft = applySettingsPatch(draft, 'workspace', wsSetPatch);
    }
  }
  return draft;
}

function buildModelSelectorSnapshot(defaultModelId) {
  const wsResetPending = pendingSettingsPatches.workspace.model === null;
  return {
    globalModel: typeof state.twoTierSettings.global?.model === 'string' ? state.twoTierSettings.global.model : '',
    workspaceModel:
      !wsResetPending && typeof state.twoTierSettings.workspace?.model === 'string'
        ? state.twoTierSettings.workspace.model
        : '',
    workspaceBound: Boolean(state.workspacePath),
    workspaceOverridden: !wsResetPending && isWorkspaceOverridden(state.twoTierSettings, 'model'),
    defaultModel: defaultModelId,
  };
}

function syncSettingsDialogDirtyState() {
  if (!settingsDialogHandle) return;
  settingsDialogHandle.setDirty(hasPendingSettingsChanges());
  if (pendingModelState.dirty && (!pendingModelState.valid || !pendingModelState.verified)) {
    settingsDialogHandle.setSaveDisabled(
      true,
      'Run Test to verify the custom model ID before saving.'
    );
  } else {
    settingsDialogHandle.setSaveDisabled(false);
  }
}

export function getCurrentThemePreference() {
  const val = state.twoTierSettings?.effective?.theme;
  if (val === 'light' || val === 'dark') return val;
  return 'system';
}

export function applyResolvedThemePreference(pref) {
  const normalized = pref === 'light' || pref === 'dark' ? pref : 'system';
  if (normalized === 'light' || normalized === 'dark') {
    state.userToggledTheme = true;
    state.themeMode = normalized;
    if (themeBindingHandle) {
      themeBindingHandle.setPreference(normalized);
    } else {
      applyThemePreference(normalized);
    }
  } else {
    state.userToggledTheme = false;
    state.themeMode = state.hostTheme;
    if (themeBindingHandle) {
      themeBindingHandle.setPreference('system');
    } else {
      applyThemePreference('system', { fallbackTheme: state.hostTheme });
    }
  }
}

function syncDraftThemePreview() {
  const effTheme = getEffectiveDraftSettings().effective?.theme;
  const previewPref = effTheme === 'light' || effTheme === 'dark' ? effTheme : 'system';
  settingsDialogHandle?.previewTheme?.(previewPref);
}

function stageTwoTierSetting(scope, patch = {}) {
  const targetScope = scope === 'workspace' && state.workspacePath ? 'workspace' : 'global';
  const nextBucket = { ...pendingSettingsPatches[targetScope] };
  const persistedWs = state.twoTierSettings.workspace || {};

  for (const [k, nextVal] of Object.entries(patch)) {
    if (targetScope === 'global') {
      const persistedGlobalVal = getScopedSettingValue(state.twoTierSettings, 'global', k);
      if (settingsValuesEqual(k, nextVal, persistedGlobalVal)) {
        delete nextBucket[k];
      } else {
        nextBucket[k] = nextVal;
      }
    } else {
      const hasPersistedWs = Object.prototype.hasOwnProperty.call(persistedWs, k);
      if (hasPersistedWs && settingsValuesEqual(k, nextVal, persistedWs[k])) {
        delete nextBucket[k];
      } else {
        nextBucket[k] = nextVal;
      }
    }
  }
  pendingSettingsPatches[targetScope] = nextBucket;

  if (Object.prototype.hasOwnProperty.call(patch, 'theme')) {
    syncDraftThemePreview();
  }
  syncSettingsDialogDirtyState();
  renderSettingsPopover();
}

function stageWorkspaceResetKey(key) {
  if (!state.workspacePath || !key) return;
  const persistedWs = state.twoTierSettings.workspace || {};
  const hasPersistedWs = Object.prototype.hasOwnProperty.call(persistedWs, key);
  const nextWs = { ...pendingSettingsPatches.workspace };
  if (hasPersistedWs) {
    nextWs[key] = null;
  } else {
    delete nextWs[key];
  }
  pendingSettingsPatches.workspace = nextWs;

  if (key === 'model') {
    const activeScope = settingsDialogHandle?.getScope?.() || 'global';
    const shouldRestoreGlobal =
      activeScope === 'global' &&
      (pendingModelState.dirty || typeof pendingSettingsPatches.global.model === 'string');
    const restoreGen = settingsSessionGen;
    const stagedGlobalInput = shouldRestoreGlobal ? (modelSelectorHandle?.getModelId?.() ?? '') : '';
    const restoreVerifiedId =
      shouldRestoreGlobal &&
      typeof pendingSettingsPatches.global.model === 'string' &&
      pendingSettingsPatches.global.model === stagedGlobalInput
        ? stagedGlobalInput
        : '';
    if (activeScope === 'workspace') {
      pendingModelState = { dirty: false, valid: true, verified: true, modelId: '' };
      verifiedStagedModel = { scope: '', modelId: '' };
    }
    const defaultModelId = state.aiSettings?.defaultModel || 'gemini-helium';
    const nextSnap = buildModelSelectorSnapshot(defaultModelId);
    modelSelectorSnapshotKey = JSON.stringify(nextSnap);
    modelSelectorHandle?.setSnapshot?.(nextSnap);
    if (shouldRestoreGlobal) {
      Promise.resolve().then(() =>
        Promise.resolve().then(() => {
          if (
            restoreGen !== settingsSessionGen ||
            !settingsDialogHandle?.dialog?.open ||
            settingsDialogHandle.getScope() !== 'global' ||
            !modelSelectorHandle
          ) {
            return;
          }
          if (restoreVerifiedId) {
            verifiedStagedModel = { scope: 'global', modelId: restoreVerifiedId };
          }
          modelSelectorHandle.setModelId(stagedGlobalInput);
        })
      );
    }
  }
  if (key === 'theme') {
    syncDraftThemePreview();
  }
  syncSettingsDialogDirtyState();
  renderSettingsPopover();
}

function stageWorkspaceResetAll() {
  if (!state.workspacePath) return;
  const persistedWs = state.twoTierSettings.workspace || {};
  const nextWs = {};
  for (const k of Object.keys(persistedWs)) {
    nextWs[k] = null;
  }
  pendingSettingsPatches.workspace = nextWs;
  pendingModelState = { dirty: false, valid: true, verified: true, modelId: '' };
  verifiedStagedModel = { scope: '', modelId: '' };
  const defaultModelId = state.aiSettings?.defaultModel || 'gemini-helium';
  const nextSnap = buildModelSelectorSnapshot(defaultModelId);
  modelSelectorSnapshotKey = JSON.stringify(nextSnap);
  modelSelectorHandle?.setSnapshot?.(nextSnap);
  syncDraftThemePreview();
  syncSettingsDialogDirtyState();
  renderSettingsPopover();
}

export function onSettingsScopeChanged() {
  settingsSessionGen += 1;
  verifiedStagedModel = { scope: '', modelId: '' };
  renderSettingsPopover();
}

export function discardPendingSettings() {
  settingsSessionGen += 1;
  pendingSettingsPatches = { global: {}, workspace: {} };
  pendingModelState = { dirty: false, valid: true, verified: true, modelId: '' };
  verifiedStagedModel = { scope: '', modelId: '' };
  const defaultModelId = state.aiSettings?.defaultModel || 'gemini-helium';
  const persistedSnap = buildModelSelectorSnapshot(defaultModelId);
  modelSelectorSnapshotKey = JSON.stringify(persistedSnap);
  modelSelectorHandle?.setSnapshot?.(persistedSnap);
  syncSettingsDialogDirtyState();
  renderSettingsPopover();
}

export async function commitPendingSettings() {
  if (pendingModelState.dirty && (!pendingModelState.valid || !pendingModelState.verified)) {
    throw new Error('Run Test to verify the custom model ID before saving.');
  }
  const globalPatch = { ...pendingSettingsPatches.global };
  const workspacePatch = { ...pendingSettingsPatches.workspace };
  if (Object.keys(globalPatch).length > 0) {
    await saveTwoTierSetting('global', globalPatch, { skipRerender: true, throwOnError: true });
    pendingSettingsPatches.global = {};
  }
  if (state.workspacePath && Object.keys(workspacePatch).length > 0) {
    const wsSetPatch = {};
    const wsResetKeys = [];
    for (const [k, v] of Object.entries(workspacePatch)) {
      if (v === null) wsResetKeys.push(k);
      else wsSetPatch[k] = v;
    }
    const persistedWsKeys = Object.keys(state.twoTierSettings.workspace || {});
    const resettingAllPersisted =
      Object.keys(wsSetPatch).length === 0 &&
      persistedWsKeys.length > 1 &&
      persistedWsKeys.every((k) => wsResetKeys.includes(k));
    if (resettingAllPersisted) {
      await resetAllWorkspaceSettings({ skipRerender: true, throwOnError: true });
      pendingSettingsPatches.workspace = {};
    } else {
      for (const k of wsResetKeys) {
        await resetTwoTierSettingKey(k, { skipRerender: true, throwOnError: true });
        delete pendingSettingsPatches.workspace[k];
      }
      if (Object.keys(wsSetPatch).length > 0) {
        await saveTwoTierSetting('workspace', wsSetPatch, { skipRerender: true, throwOnError: true });
        for (const k of Object.keys(wsSetPatch)) {
          delete pendingSettingsPatches.workspace[k];
        }
      }
    }
  }
  settingsSessionGen += 1;
  pendingSettingsPatches = { global: {}, workspace: {} };
  pendingModelState = { dirty: false, valid: true, verified: true, modelId: '' };
  verifiedStagedModel = { scope: '', modelId: '' };
  const defaultModelId = state.aiSettings?.defaultModel || 'gemini-helium';
  const persistedSnap = buildModelSelectorSnapshot(defaultModelId);
  modelSelectorSnapshotKey = JSON.stringify(persistedSnap);
  modelSelectorHandle?.setSnapshot?.(persistedSnap);
  syncSettingsDialogDirtyState();
  showStudioToast('Settings saved', { tone: 'success' });
}

export function toggleSettingsPopover(forceOpen = undefined) {
  if (!settingsDialogHandle) return;
  const isOpen = Boolean(settingsDialogHandle.dialog?.open);
  const next = typeof forceOpen === 'boolean' ? forceOpen : !isOpen;
  if (next) {
    closeAllPopovers();
    state.settingsPopoverOpen = true;
    settingsDialogHandle.setWorkspaceBound(Boolean(state.workspacePath), getWorkspaceDisplayName());
    if (state.workspacePath) {
      loadValeRulesAndVocab(state.workspaceConfig?.valeScope || state.valeRulesData.scope || 'local');
    }
    settingsDialogHandle.open();
  } else {
    settingsDialogHandle.requestClose();
  }
}

function getWorkspaceDisplayName() {
  if (state.worktree?.repo) return state.worktree.repo;
  if (state.workspacePath) {
    return pathBasename(state.workspacePath) || state.workspacePath;
  }
  return '';
}

export function openAISetupView(opts = {}) {
  toggleSettingsPopover(false);
  closeAllPopovers();
  if (!aiAuthDialog) return;
  const tab =
    typeof opts === 'string'
      ? opts === 'apikey' || opts === 'api_key'
        ? 'api_key'
        : 'enterprise'
      : opts?.tab;
  const reason = typeof opts === 'object' && opts !== null ? opts.reason : undefined;
  openConfigureAISupport(aiAuthDialog, {
    ...(tab ? { tab } : {}),
    ...(reason ? { reason } : {}),
  });
}

export function closeAISetupView() {
  aiAuthDialog?.close();
}

function applyEffectiveSettingSideEffects(key, val) {
  if (key === 'theme') {
    applyResolvedThemePreference(val);
  } else if (key === 'docType' && val) {
    state.docType = val;
    renderSeoAndGeoPopover();
  } else if (key === 'activeLenses' && Array.isArray(val)) {
    state.activeLenses = new Set(val);
    updateHeaderTelemetry();
    renderCanvas();
  } else if (key === 'includeLineRanges') {
    state.includeLineRanges = Boolean(val);
    renderAgentDock();
  } else if (key === 'toolbarLayout') {
    const nextLayout = isToolbarLayout(val) ? val : 'wrap';
    state.toolbarLayout = nextLayout;
    onToolbarLayoutChangeCb?.(nextLayout);
  } else if (key === 'valeScope' && (val === 'local' || val === 'global')) {
    state.valeRulesData.scope = val;
    state.workspaceConfig.valeScope = val;
    if (state.workspacePath) {
      loadValeRulesAndVocab(val);
    }
  } else if (key === 'model') {
    state.workspaceConfig.modelOverride = String(val || '');
    state.aiSettings.modelOverride = String(val || '');
    state.aiSettings.model = String(val || '') || state.aiSettings.defaultModel || 'gemini-helium';
  } else if (key === 'thinkingLevel' && val) {
    state.workspaceConfig.thinkingLevel = String(val).toUpperCase();
    state.aiSettings.thinkingLevel = String(val).toUpperCase();
  }
}

export async function saveTwoTierSetting(scope, patch = {}, opts = {}) {
  const skipRerender = Boolean(opts.skipRerender);
  const throwOnError = Boolean(opts.throwOnError);
  const targetScope = scope === 'workspace' && state.workspacePath ? 'workspace' : 'global';
  try {
    clearError();
    const res = await callMcpTool('speedgrapher_config', {
      action: 'set',
      scope: targetScope,
      patch,
      workspace: state.workspacePath || '',
    });
    state.twoTierSettings = applySettingsPatch(state.twoTierSettings, targetScope, patch);
    if (res?.aiSettings) {
      state.aiSettings = { ...state.aiSettings, ...res.aiSettings };
    }
    if (res?.workspaceConfig) {
      state.workspaceConfig = { ...state.workspaceConfig, ...res.workspaceConfig };
    }
    if (res?.settings) {
      applyTwoTierSettingsFromPayload(res);
    }
    for (const k of Object.keys(patch)) {
      applyEffectiveSettingSideEffects(k, state.twoTierSettings.effective[k]);
    }
    if (!skipRerender) {
      renderSettingsPopover();
    }
  } catch (err) {
    if (throwOnError) {
      throw err;
    }
    showError('Could not save that setting. Check disk permissions and try again.');
  }
}

export async function resetTwoTierSettingKey(key, opts = {}) {
  if (!state.workspacePath || !key) return;
  const skipRerender = Boolean(opts.skipRerender);
  const throwOnError = Boolean(opts.throwOnError);
  try {
    clearError();
    const res = await callMcpTool('speedgrapher_config', {
      action: 'reset',
      scope: 'workspace',
      key,
      workspace: state.workspacePath || '',
    });
    state.twoTierSettings = resetWorkspaceOverrideKey(state.twoTierSettings, key);
    if (res?.settings) {
      applyTwoTierSettingsFromPayload(res);
    }
    applyEffectiveSettingSideEffects(key, state.twoTierSettings.effective[key]);
    if (!skipRerender) {
      renderSettingsPopover();
    }
  } catch (err) {
    if (throwOnError) {
      throw err;
    }
    showError('Could not reset that workspace setting. Try again or reset all workspace overrides.');
  }
}

export async function resetAllWorkspaceSettings(opts = {}) {
  if (!state.workspacePath) return;
  const skipRerender = Boolean(opts.skipRerender);
  const throwOnError = Boolean(opts.throwOnError);
  try {
    clearError();
    const res = await callMcpTool('speedgrapher_config', {
      action: 'reset',
      scope: 'workspace',
      reset_workspace: true,
      workspace: state.workspacePath || '',
    });
    state.twoTierSettings = resolveEffectiveSettings(
      state.twoTierSettings.defaults,
      state.twoTierSettings.global,
      {},
      {
        workspaceBound: true,
        globalPath: state.twoTierSettings.globalPath,
        workspacePath: state.twoTierSettings.workspacePath,
      }
    );
    if (res?.settings) {
      applyTwoTierSettingsFromPayload(res);
    }
    for (const k of Object.keys(state.twoTierSettings.effective)) {
      applyEffectiveSettingSideEffects(k, state.twoTierSettings.effective[k]);
    }
    if (!skipRerender) {
      renderSettingsPopover();
    }
  } catch (err) {
    if (throwOnError) {
      throw err;
    }
    showError('Could not reset workspace settings. Check disk permissions and try again.');
  }
}

export function renderSettingsPopover() {
  if (!settingsDialogHandle) return;
  syncSettingsAuthCard();

  const body = settingsDialogHandle.body;
  if (!body) return;

  const scope = settingsDialogHandle.getScope();
  const snap = getEffectiveDraftSettings();
  const s = state.aiSettings || {};
  const isWsBound = Boolean(state.workspacePath);

  const rawTheme = getScopedSettingValue(snap, scope, 'theme');
  const valTheme = rawTheme === 'light' || rawTheme === 'dark' ? rawTheme : 'system';
  const valMode = getScopedSettingValue(snap, scope, 'defaultMode') || 'editor';
  const valDocType = getScopedSettingValue(snap, scope, 'docType') || 'auto';
  const valLenses = Array.isArray(getScopedSettingValue(snap, scope, 'activeLenses'))
    ? getScopedSettingValue(snap, scope, 'activeLenses')
    : ['heatmap', 'slop', 'vale'];
  const valIncludeLines = getScopedSettingValue(snap, scope, 'includeLineRanges') !== false;
  const valMarkdownFileViewer = Boolean(snap.global?.markdownFileViewer ?? snap.effective?.markdownFileViewer ?? false);
  const valThinking = String(getScopedSettingValue(snap, scope, 'thinkingLevel') || 'LOW').toUpperCase();
  const valValeScope = getScopedSettingValue(snap, scope, 'valeScope') === 'global' ? 'global' : 'local';

  // Preserve open state of disclosures and keep modelSelectorHandle alive across sibling edits
  const prevValeDetailsOpen = Boolean(body.querySelector('#settings-vale-disclosure')?.open);
  const prevVocabDetailsOpen = Boolean(body.querySelector('#settings-vocab-disclosure')?.open);
  if (modelSelectorHandle?.element?.parentNode) {
    modelSelectorHandle.element.parentNode.removeChild(modelSelectorHandle.element);
  }
  if (toolbarLayoutSettingHandle) {
    toolbarLayoutSettingHandle.destroy();
    toolbarLayoutSettingHandle = null;
  }

  body.innerHTML = '';

  const makeRow = (label, key, controlEl) => {
    const row = document.createElement('div');
    row.className = 'sg-settings-row';
    const top = document.createElement('div');
    top.className = 'sg-settings-row-main';
    const lbl = document.createElement('span');
    lbl.className = 'sg-settings-label';
    lbl.textContent = label;
    top.appendChild(lbl);
    top.appendChild(controlEl);
    row.appendChild(top);
    if (isWsBound && isWorkspaceOverridden(snap, key)) {
      const ind = renderWorkspaceOverrideIndicator(true, () => stageWorkspaceResetKey(key));
      row.appendChild(ind);
    }
    return row;
  };

  const makeSegControl = (options, activeVal, ariaLabel, onSelect) => {
    const group = document.createElement('div');
    group.className = 'seg-control';
    group.setAttribute('role', 'group');
    group.setAttribute('aria-label', ariaLabel);
    for (const opt of options) {
      const btn = document.createElement('button');
      btn.type = 'button';
      const active = opt.value === activeVal;
      btn.className = `seg-btn${active ? ' active' : ''}`;
      btn.setAttribute('aria-pressed', active ? 'true' : 'false');
      btn.textContent = opt.label;
      btn.addEventListener('click', () => onSelect(opt.value));
      group.appendChild(btn);
    }
    return group;
  };

  const section = document.createElement('div');
  section.className = 'sg-settings-section';

  // 1. Theme
  section.appendChild(
    makeRow(
      'Theme',
      'theme',
      makeSegControl(
        [
          { value: 'system', label: 'System' },
          { value: 'light', label: 'Light' },
          { value: 'dark', label: 'Dark' },
        ],
        valTheme,
        'Theme preference',
        (v) => stageTwoTierSetting(scope, { theme: v })
      )
    )
  );

  // 1b. Tool bar layout (Wrap | Scroll, two-tier Appearance setting)
  toolbarLayoutSettingHandle = createToolbarLayoutSetting({
    label: 'Tool bar layout',
    defaultLayout: 'wrap',
    scope,
    snapshot: {
      globalLayout: isToolbarLayout(snap.global?.toolbarLayout) ? snap.global.toolbarLayout : undefined,
      workspaceLayout: isToolbarLayout(snap.workspace?.toolbarLayout) ? snap.workspace.toolbarLayout : undefined,
      workspaceBound: isWsBound,
      workspaceOverridden: isWorkspaceOverridden(snap, 'toolbarLayout'),
      defaultLayout: 'wrap',
    },
    onChange: (layout, activeScope) => {
      stageTwoTierSetting(activeScope, { toolbarLayout: layout });
    },
    onResetWorkspaceOverride: () => {
      stageWorkspaceResetKey('toolbarLayout');
    },
  });
  section.appendChild(toolbarLayoutSettingHandle.element);

  // 2. Default Mode
  section.appendChild(
    makeRow(
      'Default Mode',
      'defaultMode',
      makeSegControl(
        [
          { value: 'editor', label: 'Editor' },
          { value: 'reader', label: 'Reader' },
          { value: 'reviewer', label: 'Reviewer' },
          { value: 'raw', label: 'Raw' },
        ],
        valMode,
        'Default studio mode',
        (v) => stageTwoTierSetting(scope, { defaultMode: v })
      )
    )
  );

  // 3. Default SEO Profile
  section.appendChild(
    makeRow(
      'Default SEO Profile',
      'docType',
      makeSegControl(
        [
          { value: 'auto', label: 'Auto' },
          { value: 'doc', label: 'Doc' },
          { value: 'page', label: 'Page' },
        ],
        valDocType,
        'Default SEO profile',
        (v) => stageTwoTierSetting(scope, { docType: v })
      )
    )
  );

  // 4. Default Lenses
  const lensGroup = document.createElement('div');
  lensGroup.className = 'seg-control';
  lensGroup.setAttribute('role', 'group');
  lensGroup.setAttribute('aria-label', 'Default editorial lenses');
  const lensChoices = [
    { value: 'heatmap', label: 'Heatmap' },
    { value: 'slop', label: 'Slop' },
    { value: 'vale', label: 'Vale' },
    { value: 'fog', label: 'Fog' },
  ];
  for (const lc of lensChoices) {
    const btn = document.createElement('button');
    btn.type = 'button';
    const active = valLenses.includes(lc.value);
    btn.className = `seg-btn${active ? ' active' : ''}`;
    btn.setAttribute('aria-pressed', active ? 'true' : 'false');
    btn.textContent = lc.label;
    btn.addEventListener('click', () => {
      const nextSet = new Set(valLenses);
      if (nextSet.has(lc.value)) nextSet.delete(lc.value);
      else nextSet.add(lc.value);
      stageTwoTierSetting(scope, { activeLenses: Array.from(nextSet) });
    });
    lensGroup.appendChild(btn);
  }
  section.appendChild(makeRow('Default Lenses', 'activeLenses', lensGroup));

  // 5. Include Line Ranges in Host AI messages
  const lineCheckWrap = document.createElement('label');
  lineCheckWrap.className = 'sg-settings-checkbox-wrap';
  const lineChk = document.createElement('input');
  lineChk.type = 'checkbox';
  lineChk.checked = valIncludeLines;
  lineChk.setAttribute('aria-label', 'Include line ranges in Host AI messages');
  lineChk.addEventListener('change', () => {
    stageTwoTierSetting(scope, { includeLineRanges: Boolean(lineChk.checked) });
  });
  lineCheckWrap.appendChild(lineChk);
  section.appendChild(makeRow('Include Line Ranges in Host AI', 'includeLineRanges', lineCheckWrap));

  // 5b. Opt-in Antigravity Markdown File Viewer (global MCP entrypoint toggle)
  const viewerCheckWrap = document.createElement('label');
  viewerCheckWrap.className = 'sg-settings-checkbox-wrap';
  const viewerChk = document.createElement('input');
  viewerChk.id = 'settings-markdown-file-viewer';
  viewerChk.type = 'checkbox';
  viewerChk.checked = valMarkdownFileViewer;
  viewerChk.setAttribute('aria-label', 'Use Speedgrapher as Markdown file viewer in Antigravity');
  viewerChk.addEventListener('change', () => {
    stageTwoTierSetting('global', { markdownFileViewer: Boolean(viewerChk.checked) });
  });
  viewerCheckWrap.appendChild(viewerChk);
  const viewerRow = makeRow('Markdown File Viewer (.md)', 'markdownFileViewer', viewerCheckWrap);
  const viewerHint = document.createElement('div');
  viewerHint.className = 'sg-settings-hint';
  viewerHint.textContent = 'Opt in to open .md and .markdown files in Speedgrapher via Antigravity (off by default).';
  viewerRow.appendChild(viewerHint);
  section.appendChild(viewerRow);

  // 6. Shared App AI Model Picker in form mode (kept alive across sibling edits so input/test state is never wiped)
  const defaultModelId = s.defaultModel || 'gemini-helium';
  const nextModelSnapshot = buildModelSelectorSnapshot(defaultModelId);
  const nextModelSnapshotKey = JSON.stringify(nextModelSnapshot);
  if (!modelSelectorHandle) {
    modelSelectorScope = scope;
    modelSelectorSnapshotKey = nextModelSnapshotKey;
    modelSelectorHandle = createModelSelector({
      title: 'App AI Model',
      mode: 'form',
      defaultModel: defaultModelId,
      description: 'Override the default model with any Gemini or Vertex AI model ID. Run Test to verify the exact endpoint before saving.',
      scope,
      snapshot: nextModelSnapshot,
      onChange: (modelId, changeState) => {
        const activeScope = settingsDialogHandle?.getScope?.() || 'global';
        const targetScope = activeScope === 'workspace' && state.workspacePath ? 'workspace' : 'global';
        const currentDefaultModel = state.aiSettings?.defaultModel || 'gemini-helium';
        const persistedScopedModel =
          getScopedSettingValue(state.twoTierSettings, targetScope, 'model') || currentDefaultModel;
        if (changeState.dirty && modelId === persistedScopedModel) {
          delete pendingSettingsPatches[targetScope].model;
          pendingModelState = { dirty: false, valid: true, verified: true, modelId };
          verifiedStagedModel = { scope: '', modelId: '' };
          const nextSnap = buildModelSelectorSnapshot(currentDefaultModel);
          const nextSnapKey = JSON.stringify(nextSnap);
          if (nextSnapKey !== modelSelectorSnapshotKey) {
            modelSelectorSnapshotKey = nextSnapKey;
            modelSelectorHandle?.setSnapshot?.(nextSnap);
            syncSettingsDialogDirtyState();
            renderSettingsPopover();
            return;
          }
        } else if (
          changeState.dirty &&
          changeState.valid &&
          (changeState.verified ||
            (verifiedStagedModel.scope === targetScope && verifiedStagedModel.modelId === modelId))
        ) {
          verifiedStagedModel = { scope: targetScope, modelId };
          pendingModelState = { dirty: false, valid: true, verified: true, modelId };
          pendingSettingsPatches[targetScope] = {
            ...pendingSettingsPatches[targetScope],
            model: modelId,
          };
        } else if (!changeState.dirty) {
          pendingModelState = { dirty: false, valid: true, verified: true, modelId };
          if (pendingSettingsPatches[targetScope].model !== null) {
            delete pendingSettingsPatches[targetScope].model;
          }
        } else {
          verifiedStagedModel = { scope: '', modelId: '' };
          pendingModelState = changeState;
          if (pendingSettingsPatches[targetScope].model !== null) {
            delete pendingSettingsPatches[targetScope].model;
          }
        }
        syncSettingsDialogDirtyState();
      },
      onTest: async (modelId) => {
        const res = await callMcpTool(
          'app_test_model',
          { model_id: modelId },
          { timeoutMs: 25_000 }
        );
        const ok = res?.ok === true;
        return {
          ok,
          message: res?.detail || res?.message || (ok ? `Verified ${modelId}` : `Model test failed for ${modelId}.`),
          latencyMs: typeof res?.latencyMs === 'number' ? res.latencyMs : undefined,
        };
      },
      onResetWorkspaceOverride: () => {
        stageWorkspaceResetKey('model');
      },
    });
  } else {
    if (scope !== modelSelectorScope) {
      modelSelectorScope = scope;
      modelSelectorHandle.setScope(scope);
    }
    const targetScope = scope === 'workspace' && state.workspacePath ? 'workspace' : 'global';
    const hasStagedModelInput =
      pendingModelState.dirty || typeof pendingSettingsPatches[targetScope].model === 'string';
    if (nextModelSnapshotKey !== modelSelectorSnapshotKey && !hasStagedModelInput) {
      modelSelectorSnapshotKey = nextModelSnapshotKey;
      modelSelectorHandle.setSnapshot(nextModelSnapshot);
    }
  }
  section.appendChild(modelSelectorHandle.element);

  // 7. Thinking Level
  section.appendChild(
    makeRow(
      'App AI Thinking Level',
      'thinkingLevel',
      makeSegControl(
        [
          { value: 'LOW', label: 'Low' },
          { value: 'MEDIUM', label: 'Medium' },
          { value: 'HIGH', label: 'High' },
        ],
        valThinking,
        'App AI thinking level',
        (v) => stageTwoTierSetting(scope, { thinkingLevel: v })
      )
    )
  );

  // 8. Vale Rule Scope
  section.appendChild(
    makeRow(
      'Vale Rule Scope',
      'valeScope',
      makeSegControl(
        [
          { value: 'local', label: 'Local' },
          { value: 'global', label: 'Global' },
        ],
        valValeScope,
        'Vale rule scope',
        (v) => stageTwoTierSetting(scope, { valeScope: v })
      )
    )
  );

  // Collapsible Vale grammar rules
  const valeDetails = document.createElement('details');
  valeDetails.id = 'settings-vale-disclosure';
  valeDetails.className = 'settings-disclosure';
  valeDetails.open = prevValeDetailsOpen;
  valeDetails.innerHTML = `
    <summary class="settings-disclosure-summary">Vale grammar rules</summary>
    <div class="settings-disclosure-body">
      <div id="vale-config-path-badge" class="settings-path-hint"></div>
      <div class="settings-inline-row">
        <input id="vale-filter-input" class="text-input" type="text" placeholder="Filter grammar rules…" value="${escapeHtml(state.valeRulesData.filterQuery || '')}" />
        <button id="vale-filter-active-btn" class="m3-btn m3-btn-outlined" type="button">Used here</button>
      </div>
      <div id="vale-rules-list" class="vale-rules-list"></div>
    </div>
  `;
  valeDetails.querySelector('#vale-filter-input')?.addEventListener('input', (e) => {
    state.valeRulesData.filterQuery = e.target.value;
    renderValeRulesTab();
  });
  valeDetails.querySelector('#vale-filter-active-btn')?.addEventListener('click', () => {
    state.valeRulesData.onlyActiveInDoc = !state.valeRulesData.onlyActiveInDoc;
    renderValeRulesTab();
  });
  section.appendChild(valeDetails);

  // Collapsible allowed words
  const vocabDetails = document.createElement('details');
  vocabDetails.id = 'settings-vocab-disclosure';
  vocabDetails.className = 'settings-disclosure';
  vocabDetails.open = prevVocabDetailsOpen;
  vocabDetails.innerHTML = `
    <summary class="settings-disclosure-summary">Allowed words</summary>
    <div class="settings-disclosure-body">
      <div class="settings-inline-row">
        <input id="vocab-new-term-input" class="text-input" type="text" placeholder="Add word (e.g. Ebitengine, Genkit)…" />
        <button id="btn-add-vocab-term" class="m3-btn m3-btn-tonal" type="button">Add</button>
      </div>
      <div id="vocab-list" class="vocab-terms-list"></div>
    </div>
  `;
  vocabDetails.querySelector('#btn-add-vocab-term')?.addEventListener('click', () => {
    const inp = vocabDetails.querySelector('#vocab-new-term-input');
    const term = inp?.value.trim() || '';
    if (term) {
      addTermToValeVocab(term);
      inp.value = '';
    }
  });
  vocabDetails.querySelector('#vocab-new-term-input')?.addEventListener('keydown', (e) => {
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
  section.appendChild(vocabDetails);

  if (scope === 'workspace' && isWsBound && snap.overrides.length > 0) {
    const resetRow = document.createElement('div');
    resetRow.className = 'sg-settings-footer';
    const resetAllBtn = document.createElement('button');
    resetAllBtn.type = 'button';
    resetAllBtn.className = 'm3-btn m3-btn-outlined';
    resetAllBtn.textContent = `Reset all overrides (${snap.overrides.length})`;
    resetAllBtn.addEventListener('click', () => {
      stageWorkspaceResetAll();
    });
    resetRow.appendChild(resetAllBtn);
    section.appendChild(resetRow);
  }

  body.appendChild(section);

  renderValeRulesTab();
  renderVocabTab();
}

export async function saveWorkspaceSettingsPatch(workspacePatch = {}) {
  const scope = state.workspacePath ? 'workspace' : 'global';
  const patch = {};
  if (workspacePatch.modelOverride !== undefined) patch.model = workspacePatch.modelOverride;
  if (workspacePatch.thinkingLevel !== undefined) patch.thinkingLevel = workspacePatch.thinkingLevel;
  if (workspacePatch.valeScope !== undefined) patch.valeScope = workspacePatch.valeScope;
  if (workspacePatch.docType !== undefined) patch.docType = workspacePatch.docType;
  if (workspacePatch.keyword !== undefined) patch.keyword = workspacePatch.keyword;
  await saveTwoTierSetting(scope, patch);
}

export async function saveUiSettingsPatch(uiPatch = {}) {
  const patch = {};
  if (uiPatch.themeMode !== undefined) {
    patch.theme = uiPatch.themeMode === 'light' || uiPatch.themeMode === 'dark' ? uiPatch.themeMode : 'system';
  }
  if (uiPatch.studioMode !== undefined) patch.defaultMode = uiPatch.studioMode;
  if (uiPatch.activeLenses !== undefined) patch.activeLenses = uiPatch.activeLenses;
  if (uiPatch.docType !== undefined) patch.docType = uiPatch.docType;
  if (uiPatch.includeLineRanges !== undefined) patch.includeLineRanges = uiPatch.includeLineRanges;
  await saveTwoTierSetting('global', patch);
}
