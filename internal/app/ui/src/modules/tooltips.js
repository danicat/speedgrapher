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
  initKitTooltips,
  dismissKitTooltips,
} from '@danicat/mcp-app-kit-ui/feedback';

let kitTooltipsHandle = null;

function upgradeDataTipAttributes(root) {
  if (!root || typeof root.querySelectorAll !== 'function') return;
  root.querySelectorAll('[data-tip]').forEach((el) => {
    const tip = (el.getAttribute('data-tip') || '').trim();
    const kbd = (el.getAttribute('data-kbd') || '').trim();
    const axis = (el.getAttribute('data-axis') || '').trim();
    if (tip) {
      el.setAttribute('data-kit-tooltip', tip);
    }
    if (kbd) {
      el.setAttribute('data-kit-tooltip-kbd', kbd);
    }
    if (axis === 'top' || axis === 'bottom') {
      el.setAttribute('data-kit-tooltip-placement', axis);
    }
    el.removeAttribute('data-tip');
    el.removeAttribute('data-kbd');
    el.removeAttribute('data-axis');
    if (el.hasAttribute('title')) {
      el.removeAttribute('title');
    }
  });
}

export function hideStudioTooltip() {
  kitTooltipsHandle?.dismiss();
  dismissKitTooltips(document);
}

export function setElementTooltip(el, text, kbd = undefined, axis = undefined) {
  if (!el) return;
  const cleanText = String(text || '').trim();
  if (cleanText) {
    el.setAttribute('data-kit-tooltip', cleanText);
  } else {
    el.removeAttribute('data-kit-tooltip');
  }
  if (kbd !== undefined) {
    if (kbd) el.setAttribute('data-kit-tooltip-kbd', String(kbd));
    else el.removeAttribute('data-kit-tooltip-kbd');
  }
  if (axis === 'top' || axis === 'bottom') {
    el.setAttribute('data-kit-tooltip-placement', axis);
  }
  if (el.hasAttribute('data-tip')) el.removeAttribute('data-tip');
  if (el.hasAttribute('data-kbd')) el.removeAttribute('data-kbd');
  if (el.hasAttribute('data-axis')) el.removeAttribute('data-axis');
  if (el.hasAttribute('title')) el.removeAttribute('title');

  const fullLabel = kbd ? `${cleanText} (${kbd})` : cleanText;
  if (fullLabel && !el.textContent?.trim()) {
    el.setAttribute('aria-label', fullLabel);
  }
}

export function initStudioTooltips() {
  upgradeDataTipAttributes(document);
  if (!kitTooltipsHandle) {
    kitTooltipsHandle = initKitTooltips({ root: document });
  }
  return kitTooltipsHandle;
}
