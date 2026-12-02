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

// Single-layer perpendicular-axis tooltip engine (Antigravity Studio UI).
// - Never doubles with native title attributes (removes title on upgrade).
// - Opens strictly on the perpendicular axis: block-end ('bottom') for horizontal top bars,
//   block-start ('top') for bottom Zone 4 dock, inline-end ('right') for vertical palettes.
// - WCAG 1.4.13 compliant: Escape-dismissible, hoverable, persistent while focused/hovered.

let tipEl = null;
let activeTrigger = null;
let hideTimer = null;
let initialized = false;

function ensureTooltipElement() {
  if (tipEl && tipEl.isConnected) return tipEl;
  tipEl = document.getElementById('studio-floating-tip');
  if (!tipEl) {
    tipEl = document.createElement('div');
    tipEl.id = 'studio-floating-tip';
    tipEl.className = 'studio-floating-tip';
    tipEl.setAttribute('role', 'tooltip');
    if (Object.hasOwn(HTMLElement.prototype, 'popover')) {
      tipEl.setAttribute('popover', 'manual');
    }
    document.body.appendChild(tipEl);
  }
  return tipEl;
}

export function hideStudioTooltip() {
  if (hideTimer) {
    clearTimeout(hideTimer);
    hideTimer = null;
  }
  activeTrigger = null;
  if (!tipEl) return;
  tipEl.classList.remove('visible');
  if (typeof tipEl.hidePopover === 'function' && tipEl.matches(':popover-open')) {
    try {
      tipEl.hidePopover();
    } catch {
      // Ignore if already hidden
    }
  }
}

function scheduleHideTooltip() {
  if (hideTimer) clearTimeout(hideTimer);
  hideTimer = setTimeout(() => {
    hideStudioTooltip();
  }, 110);
}

function showTooltipFor(el) {
  if (!el || !el.isConnected) return;
  const text = (el.getAttribute('data-tip') || '').trim();
  if (!text) return;

  if (hideTimer) {
    clearTimeout(hideTimer);
    hideTimer = null;
  }

  const tip = ensureTooltipElement();
  activeTrigger = el;
  const kbd = (el.getAttribute('data-kbd') || '').trim();
  const axis = el.getAttribute('data-axis') || 'bottom';

  tip.innerHTML = '';
  const spanText = document.createElement('span');
  spanText.className = 'tip-text';
  spanText.textContent = text;
  tip.appendChild(spanText);
  if (kbd) {
    const kbdEl = document.createElement('kbd');
    kbdEl.className = 'tip-kbd';
    kbdEl.textContent = kbd;
    tip.appendChild(kbdEl);
  }

  if (typeof tip.showPopover === 'function' && !tip.matches(':popover-open')) {
    try {
      tip.showPopover();
    } catch {
      // Fall back to fixed visibility class
    }
  }
  tip.classList.add('visible');

  const r = el.getBoundingClientRect();
  const tr = tip.getBoundingClientRect();
  const gap = 8;
  let top = 0;
  let left = 0;

  if (axis === 'right') {
    top = r.top + (r.height - tr.height) / 2;
    left = r.right + gap;
    if (left + tr.width > window.innerWidth - 8) {
      left = r.left - tr.width - gap;
    }
  } else if (axis === 'top') {
    top = r.top - tr.height - gap;
    left = r.left + (r.width - tr.width) / 2;
    if (top < 8) {
      top = r.bottom + gap;
    }
  } else {
    // Default perpendicular axis for horizontal top bars: block-end ('bottom')
    top = r.bottom + gap;
    left = r.left + (r.width - tr.width) / 2;
    if (top + tr.height > window.innerHeight - 8) {
      top = r.top - tr.height - gap;
    }
  }

  left = Math.max(8, Math.min(left, window.innerWidth - tr.width - 8));
  top = Math.max(8, Math.min(top, window.innerHeight - tr.height - 8));
  tip.style.top = `${Math.round(top)}px`;
  tip.style.left = `${Math.round(left)}px`;
}

export function setElementTooltip(el, text, kbd = undefined, axis = undefined) {
  if (!el) return;
  el.setAttribute('data-tip', text || '');
  if (kbd !== undefined) {
    if (kbd) el.setAttribute('data-kbd', kbd);
    else el.removeAttribute('data-kbd');
  }
  if (axis !== undefined) {
    el.setAttribute('data-axis', axis);
  }
  // Remove native title so double tooltips never stack
  if (el.hasAttribute('title')) {
    el.removeAttribute('title');
  }
  const fullLabel = kbd ? `${text} (${kbd})` : text;
  if (fullLabel && !el.textContent?.trim()) {
    el.setAttribute('aria-label', fullLabel);
  }
  if (activeTrigger === el) {
    showTooltipFor(el);
  }
}

export function initStudioTooltips() {
  if (initialized) return;
  initialized = true;
  const tip = ensureTooltipElement();

  // Scrub native title attributes from any [data-tip] trigger to prevent double tooltips
  const upgradeTitles = (root) => {
    root.querySelectorAll('[data-tip][title]').forEach((el) => {
      el.removeAttribute('title');
    });
  };
  upgradeTitles(document);

  tip.addEventListener('mouseenter', () => {
    if (hideTimer) {
      clearTimeout(hideTimer);
      hideTimer = null;
    }
  });
  tip.addEventListener('mouseleave', () => {
    scheduleHideTooltip();
  });

  document.addEventListener(
    'pointerenter',
    (e) => {
      const trigger = e.target?.closest?.('[data-tip]');
      if (!trigger) return;
      if (trigger.hasAttribute('title')) trigger.removeAttribute('title');
      showTooltipFor(trigger);
    },
    true
  );

  document.addEventListener(
    'pointerleave',
    (e) => {
      const trigger = e.target?.closest?.('[data-tip]');
      if (!trigger || trigger !== activeTrigger) return;
      scheduleHideTooltip();
    },
    true
  );

  document.addEventListener(
    'focusin',
    (e) => {
      const trigger = e.target?.closest?.('[data-tip]');
      if (!trigger) return;
      if (trigger.hasAttribute('title')) trigger.removeAttribute('title');
      showTooltipFor(trigger);
    },
    true
  );

  document.addEventListener(
    'focusout',
    (e) => {
      const trigger = e.target?.closest?.('[data-tip]');
      if (!trigger || trigger !== activeTrigger) return;
      hideStudioTooltip();
    },
    true
  );

  document.addEventListener(
    'pointerdown',
    () => {
      hideStudioTooltip();
    },
    true
  );

  window.addEventListener('keydown', (e) => {
    if (e.key === 'Escape') {
      hideStudioTooltip();
    }
  });
}
