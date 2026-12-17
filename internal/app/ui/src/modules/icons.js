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

// Bespoke 24x24, 1.75px monochrome stroke vector glyphs for Antigravity Studio UI.
// Zero OS emojis anywhere in chrome, labels, badges, or toasts.

export function svgIcon(paths, size = 16, extraClass = '') {
  const cls = extraClass ? ` class="${extraClass}"` : '';
  return `<svg${cls} width="${size}" height="${size}" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.75" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">${paths}</svg>`;
}

export const ICONS = {
  // Plugin Brand Mark (20px crisp monochrome manuscript + nib)
  logoSpeedgrapher: (size = 18) =>
    svgIcon(
      '<path d="M4 19.5V5a2 2 0 0 1 2-2h9.5L20 7.5V19a2 2 0 0 1-2 2H6a2 2 0 0 1-2-1.5Z"/><path d="M14 3v5h5"/><path d="M8 12h8"/><path d="M8 16h5"/><circle cx="17" cy="16" r="1.2" fill="currentColor" stroke="none"/>',
      size
    ),

  // Workspace Modes
  reader: (size = 16) =>
    svgIcon(
      '<path d="M3 6.5C3 5.7 3.7 5 4.5 5H9a3 3 0 0 1 3 3v11a2 2 0 0 0-2-2H4.5A1.5 1.5 0 0 1 3 15.5v-9Z"/><path d="M21 6.5c0-.8-.7-1.5-1.5-1.5H15a3 3 0 0 0-3 3v11a2 2 0 0 1 2-2h5.5a1.5 1.5 0 0 0 1.5-1.5v-9Z"/>',
      size
    ),
  editor: (size = 16) =>
    svgIcon(
      '<path d="M13 4H6a2 2 0 0 0-2 2v12a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2v-7"/><path d="M18.5 3.5a2.1 2.1 0 0 1 3 3L12 16l-4 1 1-4 9.5-9.5Z"/>',
      size
    ),
  reviewer: (size = 16) =>
    svgIcon(
      '<path d="M4 5.5A2.5 2.5 0 0 1 6.5 3h11A2.5 2.5 0 0 1 20 5.5v8a2.5 2.5 0 0 1-2.5 2.5H10l-4.5 4v-4H6.5A2.5 2.5 0 0 1 4 13.5v-8Z"/><path d="M8.5 9.5l2 2 4.5-4.5"/>',
      size
    ),
  rawCode: (size = 16) =>
    svgIcon(
      '<path d="M8.5 8L4 12l4.5 4"/><path d="M15.5 8L20 12l-4.5 4"/><path d="M13.5 6l-3 12"/>',
      size
    ),

  // Editorial Lenses & Audits
  heatmap: (size = 16) =>
    svgIcon(
      '<rect x="3.5" y="4" width="17" height="3.5" rx="1.5"/><rect x="3.5" y="10.25" width="13" height="3.5" rx="1.5" fill="currentColor" fill-opacity="0.28"/><rect x="3.5" y="16.5" width="17" height="3.5" rx="1.5" fill="currentColor" fill-opacity="0.12"/>',
      size
    ),
  slop: (size = 16) =>
    svgIcon(
      '<path d="M4 5h16l-6.2 7.2V18l-3.6 1.8v-7.6L4 5Z"/><path d="M17.5 15.5l3 3"/><path d="M20.5 15.5l-3 3"/>',
      size
    ),
  vale: (size = 16) =>
    svgIcon(
      '<path d="M20 4c-5.5.5-9.5 3.5-11.5 8.5L6 19l6.5-2.5C17.5 14.5 20 10 20 4Z"/><path d="M6 19l6-6"/><path d="M13 18.5l2 2 4-4"/>',
      size
    ),
  fog: (size = 16) =>
    svgIcon(
      '<path d="M4 9c2-1.8 4-1.8 6 0s4 1.8 6 0 2.5-1 4 0"/><path d="M4 14c2-1.8 4-1.8 6 0s4 1.8 6 0 2.5-1 4 0"/><path d="M6 18.5h12"/>',
      size
    ),
  seo: (size = 16) =>
    svgIcon(
      '<circle cx="10.5" cy="10.5" r="6"/><path d="M20 20l-4.6-4.6"/><path d="M8 11.5l1.8-2 1.6 1.5 2-2.2"/>',
      size
    ),

  // Local AI & Editorial Actions
  aiWand: (size = 16) =>
    svgIcon(
      '<path d="M4 20L14 10"/><path d="M15 4l.9 2.6L18.5 7.5l-2.6.9L15 11l-.9-2.6-2.6-.9 2.6-.9L15 4Z"/><path d="M19 13l.5 1.5L21 15l-1.5.5L19 17l-.5-1.5L17 15l1.5-.5L19 13Z"/>',
      size
    ),
  tourney: (size = 16) =>
    svgIcon(
      '<path d="M6 4v11"/><circle cx="18" cy="6" r="2.5"/><circle cx="6" cy="18" r="2.5"/><path d="M18 8.5a8.5 8.5 0 0 1-9.5 8.5"/>',
      size
    ),
  comment: (size = 15) =>
    svgIcon(
      '<path d="M20 14a2 2 0 0 1-2 2H8l-4 4V6a2 2 0 0 1 2-2h12a2 2 0 0 1 2 2z"/>',
      size
    ),
  quote: (size = 14) =>
    svgIcon(
      '<path d="M4 11h5v6H5a1 1 0 0 1-1-1v-5Zm0 0c0-3 1.8-5 4.5-6"/><path d="M14 11h5v6h-4a1 1 0 0 1-1-1v-5Zm0 0c0-3 1.8-5 4.5-6"/>',
      size
    ),

  // File & Navigation Chrome
  fileDoc: (size = 14) =>
    svgIcon('<path d="M6 3h8l4 4v14H6V3Z"/><path d="M14 3v4h4"/>', size),
  filePlus: (size = 15) =>
    svgIcon(
      '<path d="M14 3H6a2 2 0 0 0-2 2v14a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V9Z"/><path d="M14 3v6h6"/><path d="M12 18v-6"/><path d="M9 15h6"/>',
      size
    ),
  folder: (size = 15) =>
    svgIcon(
      '<path d="M21 18a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V6a2 2 0 0 1 2-2h4.5l2 2.5H19a2 2 0 0 1 2 2Z"/>',
      size
    ),
  save: (size = 16) =>
    svgIcon(
      '<path d="M5 4h11l3 3v13a1 1 0 0 1-1 1H6a1 1 0 0 1-1-1V4Z"/><path d="M8 4v5h7V4"/><rect x="8" y="14" width="8" height="6" rx="1"/>',
      size
    ),
  saveAs: (size = 15) =>
    svgIcon(
      '<path d="M16 4H5a1 1 0 0 0-1 1v14a1 1 0 0 0 1 1h14a1 1 0 0 0 1-1V8l-4-4Z"/><path d="M8 4v4h7"/><path d="M12 11v6"/><path d="M9 14h6"/>',
      size
    ),
  undo: (size = 15) =>
    svgIcon('<path d="M9 7H4v5"/><path d="M4 12a8 8 0 1 1 2.3 5.7"/>', size),
  redo: (size = 15) =>
    svgIcon('<path d="M15 7h5v5"/><path d="M20 12a8 8 0 1 0-2.3 5.7"/>', size),
  chevLeft: (size = 15) => svgIcon('<polyline points="15 18 9 12 15 6"/>', size),
  chevRight: (size = 15) => svgIcon('<polyline points="9 18 15 12 9 6"/>', size),
  settings: (size = 16) =>
    svgIcon(
      '<circle cx="12" cy="12" r="3"/><path d="M19.4 15a1.65 1.65 0 0 0 .33 1.82l.06.06a2 2 0 1 1-2.83 2.83l-.06-.06a1.65 1.65 0 0 0-1.82-.33 1.65 1.65 0 0 0-1 1.51V21a2 2 0 1 1-4 0v-.09A1.65 1.65 0 0 0 9 19.4a1.65 1.65 0 0 0-1.82.33l-.06.06a2 2 0 1 1-2.83-2.83l.06-.06a1.65 1.65 0 0 0 .33-1.82 1.65 1.65 0 0 0-1.51-1H3a2 2 0 1 1 0-4h.09A1.65 1.65 0 0 0 4.6 9a1.65 1.65 0 0 0-.33-1.82l-.06-.06a2 2 0 1 1 2.83-2.83l.06.06a1.65 1.65 0 0 0 1.82.33H9a1.65 1.65 0 0 0 1-1.51V3a2 2 0 1 1 4 0v.09a1.65 1.65 0 0 0 1 1.51 1.65 1.65 0 0 0 1.82-.33l.06-.06a2 2 0 1 1 2.83 2.83l-.06.06a1.65 1.65 0 0 0-.33 1.82V9c.26.6.85 1 1.51 1H21a2 2 0 1 1 0 4h-.09a1.65 1.65 0 0 0-1.51 1Z"/>',
      size
    ),

  // Zone 4 Agent Dock & Status
  attach: (size = 14) =>
    svgIcon(
      '<path d="M20.5 11.2l-8.4 8.4a5.2 5.2 0 0 1-7.4-7.4l8.4-8.4a3.5 3.5 0 0 1 5 5l-8.4 8.4a1.8 1.8 0 0 1-2.5-2.5l7.7-7.7"/>',
      size
    ),
  sendUp: (size = 14) =>
    svgIcon('<path d="M12 19V5"/><path d="M6 11l6-6 6 6"/>', size),
  close: (size = 14) =>
    svgIcon('<path d="M18 6L6 18"/><path d="M6 6l12 12"/>', size),
  check: (size = 14) => svgIcon('<path d="M20 6L9 17l-5-5"/>', size),
  warning: (size = 14) =>
    svgIcon(
      '<path d="M10.3 3.9L1.8 18a2 2 0 0 0 1.7 3h17a2 2 0 0 0 1.7-3L13.7 3.9a2 2 0 0 0-3.4 0Z"/><path d="M12 9v4"/><circle cx="12" cy="17" r="0.8" fill="currentColor" stroke="none"/>',
      size
    ),
  image: (size = 14) =>
    svgIcon(
      '<rect x="3" y="4" width="18" height="16" rx="2"/><circle cx="8.5" cy="9.5" r="1.5"/><path d="M21 15l-5-5L5 20"/>',
      size
    ),
  expand: (size = 15) =>
    svgIcon(
      '<polyline points="15 3 21 3 21 9"/><polyline points="9 21 3 21 3 15"/><line x1="21" y1="3" x2="14" y2="10"/><line x1="3" y1="21" x2="10" y2="14"/>',
      size
    ),
  collapse: (size = 15) =>
    svgIcon(
      '<polyline points="4 14 10 14 10 20"/><polyline points="20 10 14 10 14 4"/><line x1="14" y1="10" x2="21" y2="3"/><line x1="3" y1="21" x2="10" y2="14"/>',
      size
    ),
  gitBranch: (size = 14) =>
    svgIcon(
      '<line x1="6" y1="3" x2="6" y2="15"/><circle cx="18" cy="6" r="3"/><circle cx="6" cy="18" r="3"/><path d="M18 9a9 9 0 0 1-9 9"/>',
      size
    ),
  refresh: (size = 14) =>
    svgIcon(
      '<path d="M21 12a9 9 0 1 1-2.64-6.36"/><polyline points="21 3 21 9 15 9"/>',
      size
    ),
};
