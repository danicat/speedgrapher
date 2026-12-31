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

import { Editor, Extension, Node, mergeAttributes } from '@tiptap/core';
import StarterKit from '@tiptap/starter-kit';
import Link from '@tiptap/extension-link';
import { Table, TableRow, TableHeader, TableCell } from '@tiptap/extension-table';
import TaskList from '@tiptap/extension-task-list';
import TaskItem from '@tiptap/extension-task-item';
import Placeholder from '@tiptap/extension-placeholder';
import { Plugin, PluginKey } from '@tiptap/pm/state';
import { Decoration, DecorationSet } from '@tiptap/pm/view';

import {
  state,
  runtime,
  setHidden,
  escapeHtml,
  escapeAttr,
  countWordsInText,
  hasMessageCapability,
  setSyncStatus,
} from './state.js';
import {
  parseDocumentIntoBlocks,
  parseMarkdownTableStructure,
  parseHugoRefShortcode,
  formatHugoRefShortcode,
  parseHugoFigureShortcode,
  formatHugoFigureShortcode,
  parseImageBlockMeta,
  recomputeBlockLineNumbers,
  serializeBlocksToMarkdown,
  isOnlyHtmlComments,
  isSpanSliceValidForBlock,
  updateUndoRedoButtons,
} from './markdown.js';
import { computeBlockDiagnostics } from './diagnostics.js';
import {
  isRemoteHttpUrl,
  loadLocalImageUrl,
  parseFrontmatterData,
  parseMarkdownImageAt,
  parseMarkdownLinkAt,
} from './renderer.js';
import { ICONS } from './icons.js';

const overlayPluginKey = new PluginKey('speedgrapherOverlays');

const TOP_LEVEL_BLOCK_TYPES = [
  'paragraph',
  'heading',
  'bulletList',
  'orderedList',
  'taskList',
  'blockquote',
  'callout',
  'codeBlock',
  'table',
  'imageBlock',
  'horizontalRule',
  'mathBlock',
  'rawBlock',
];

const CALLOUT_KINDS = ['NOTE', 'TIP', 'IMPORTANT', 'WARNING', 'CAUTION'];

let editorInstance = null;
let editorCallbacks = {};
let isApplyingExternalDoc = false;
let nextGeneratedBlockSeq = 1;

// Maps blockId -> { raw, canonicalMd } so unmodified top-level blocks keep exact original Markdown.
const pristineBlockMap = new Map();

// Active popover edit state
let activeLinkContext = null;
let activeImageContext = null;

function generateBlockId() {
  return `b-ed-${Date.now().toString(36)}-${nextGeneratedBlockSeq++}`;
}

function isImeComposingEvent(e) {
  return Boolean(e && (e.isComposing || e.keyCode === 229));
}

// ---------------------------------------------------------------------------
// Custom Tiptap / ProseMirror Extensions
// ---------------------------------------------------------------------------

const BlockIdExtension = Extension.create({
  name: 'speedgrapherBlockId',

  addGlobalAttributes() {
    return [
      {
        types: TOP_LEVEL_BLOCK_TYPES,
        attributes: {
          blockId: {
            default: null,
            parseHTML: (el) => el.getAttribute('data-block-id') || null,
            renderHTML: (attrs) => (attrs.blockId ? { 'data-block-id': attrs.blockId } : {}),
          },
        },
      },
    ];
  },

  addProseMirrorPlugins() {
    return [
      new Plugin({
        appendTransaction(transactions, _oldState, newState) {
          if (!transactions.some((tr) => tr.docChanged)) return null;
          const seen = new Set();
          let tr = null;
          newState.doc.forEach((child, offset) => {
            if (!TOP_LEVEL_BLOCK_TYPES.includes(child.type.name)) return;
            const curId = child.attrs.blockId;
            if (!curId || seen.has(curId)) {
              const freshId = generateBlockId();
              if (!tr) tr = newState.tr;
              tr.setNodeMarkup(offset, undefined, { ...child.attrs, blockId: freshId });
              seen.add(freshId);
            } else {
              seen.add(curId);
            }
          });
          return tr;
        },
      }),
    ];
  },
});

const SpeedgrapherLink = Link.extend({
  inclusive: false,

  addAttributes() {
    return {
      ...this.parent?.(),
      hugoRef: {
        default: null,
        parseHTML: (el) => el.getAttribute('data-hugo-ref-raw') || null,
        renderHTML: (attrs) => {
          if (!attrs.hugoRef) return {};
          const parsed = parseHugoRefShortcode(attrs.hugoRef);
          const target = parsed ? parsed.target : attrs.hugoRef;
          return {
            'data-hugo-ref-raw': attrs.hugoRef,
            'data-hugo-ref': target,
            'data-local-href': attrs.hugoRef,
            title: parsed
              ? `Hugo ${parsed.kind}: ${parsed.target}${parsed.lang ? ` (${parsed.lang})` : ''}`
              : attrs.hugoRef,
          };
        },
      },
      title: {
        default: null,
        parseHTML: (el) => el.getAttribute('title') || null,
        renderHTML: (attrs) => (attrs.title ? { title: attrs.title } : {}),
      },
    };
  },

  renderHTML({ mark, HTMLAttributes }) {
    const rawHref = String(mark.attrs.href || '').trim();
    const hugoRef = mark.attrs.hugoRef || '';
    const isDangerousScheme = /^\s*(?:javascript|vbscript|data):/i.test(rawHref);
    const href = isDangerousScheme ? '' : rawHref;
    const classes = ['inline-link'];
    if (hugoRef) {
      classes.push('local-doc-link', 'hugo-ref-link');
    } else if (!/^(https?:\/\/|mailto:)/i.test(href)) {
      classes.push('local-doc-link');
    }
    const safeHref = hugoRef ? '#' : href || '#';
    return [
      'a',
      mergeAttributes(this.options.HTMLAttributes, HTMLAttributes, {
        href: safeHref,
        class: classes.join(' '),
        ...(hugoRef
          ? {}
          : {
              'data-local-href':
                href && !/^(https?:\/\/|mailto:)/i.test(href) ? href : undefined,
            }),
      }),
      0,
    ];
  },
});

const InlineImage = Node.create({
  name: 'inlineImage',
  group: 'inline',
  inline: true,
  atom: true,
  draggable: true,

  addAttributes() {
    return {
      src: { default: '' },
      alt: { default: '' },
      title: { default: '' },
    };
  },

  parseHTML() {
    return [{ tag: 'img[data-inline-image]' }];
  },

  renderHTML({ HTMLAttributes }) {
    return ['img', mergeAttributes(HTMLAttributes, { 'data-inline-image': '1' })];
  },

  addNodeView() {
    return ({ node, getPos }) => {
      const wrap = document.createElement('span');
      wrap.className = 'sg-inline-image-view';
      wrap.contentEditable = 'false';

      const renderNode = (curNode) => {
        wrap.innerHTML = '';
        const { src, alt, title } = curNode.attrs;
        if (isRemoteHttpUrl(src)) {
          const chip = document.createElement('span');
          chip.className = 'md-remote-image-chip';
          chip.setAttribute('data-kit-tooltip', src);
          chip.setAttribute('data-kit-tooltip-placement', 'top');
          chip.innerHTML = `${ICONS.image(13)}<span>${escapeHtml(alt || src)}</span>`;
          wrap.appendChild(chip);
        } else {
          const img = document.createElement('img');
          img.className = 'md-inline-image';
          img.alt = alt || '';
          img.title = title || alt || src;
          img.loading = 'lazy';
          wrap.appendChild(img);
          loadLocalImageUrl(src).then((url) => {
            if (!wrap.isConnected) return;
            if (url) {
              img.src = url;
            } else {
              img.remove();
              const err = document.createElement('span');
              err.className = 'md-image-error';
              err.innerHTML = `${ICONS.warning(13)}<span>Image not found:</span> <code>${escapeHtml(src)}</code>`;
              wrap.appendChild(err);
            }
          });
        }
      };

      wrap.addEventListener('click', (e) => {
        e.preventDefault();
        e.stopPropagation();
        const pos = typeof getPos === 'function' ? getPos() : null;
        if (pos !== null) {
          openImagePopover({ isInline: true, pos, attrs: node.attrs, anchorEl: wrap });
        }
      });

      renderNode(node);
      return {
        dom: wrap,
        update(updatedNode) {
          if (updatedNode.type.name !== 'inlineImage') return false;
          node = updatedNode;
          renderNode(updatedNode);
          return true;
        },
      };
    };
  },
});

const ImageBlock = Node.create({
  name: 'imageBlock',
  group: 'block',
  atom: true,
  draggable: true,
  selectable: true,

  addAttributes() {
    return {
      src: { default: '' },
      alt: { default: '' },
      title: { default: '' },
      caption: { default: '' },
      syntax: { default: 'markdown' }, // 'markdown' | 'hugo-figure' | 'html'
      delimiter: { default: '<' },
      extraAttrs: { default: null },
      blockId: { default: null },
    };
  },

  parseHTML() {
    return [{ tag: 'figure[data-sg-image-block]' }];
  },

  renderHTML({ HTMLAttributes }) {
    return ['figure', mergeAttributes(HTMLAttributes, { 'data-sg-image-block': '1' })];
  },

  addNodeView() {
    return ({ node, getPos }) => {
      const fig = document.createElement('figure');
      fig.className = 'md-image-figure sg-editor-figure';
      fig.contentEditable = 'false';

      const renderNode = (curNode) => {
        fig.innerHTML = '';
        if (curNode.attrs.blockId) {
          fig.dataset.blockId = curNode.attrs.blockId;
        }
        const { src, alt, title, caption, syntax } = curNode.attrs;

        if (isRemoteHttpUrl(src)) {
          const placeholder = document.createElement('div');
          placeholder.className = 'md-remote-image-placeholder';
          placeholder.innerHTML = `
            <strong>External image (local previews only)</strong>
            <code>${escapeHtml(src)}</code>
            ${alt ? `<span>alt: ${escapeHtml(alt)}</span>` : ''}
          `;
          fig.appendChild(placeholder);
        } else {
          const img = document.createElement('img');
          img.className = 'md-image';
          img.alt = alt || '';
          img.title = title || caption || '';
          img.loading = 'lazy';
          fig.appendChild(img);

          const errDiv = document.createElement('div');
          errDiv.className = 'md-image-error hidden';
          errDiv.hidden = true;
          errDiv.innerHTML = `${ICONS.warning(13)}<span>Image not found:</span> <code>${escapeHtml(src)}</code>`;
          fig.appendChild(errDiv);

          loadLocalImageUrl(src).then((url) => {
            if (!fig.isConnected) return;
            if (url) {
              img.src = url;
            } else {
              img.hidden = true;
              img.classList.add('hidden');
              errDiv.hidden = false;
              errDiv.classList.remove('hidden');
            }
          });
        }

        const bar = document.createElement('figcaption');
        bar.className = 'md-image-caption sg-figure-bar';
        const leftMeta = document.createElement('div');
        leftMeta.className = 'sg-figure-meta';
        if (syntax === 'hugo-figure') {
          const badge = document.createElement('span');
          badge.className = 'sg-hugo-badge';
          badge.textContent = 'Hugo figure';
          leftMeta.appendChild(badge);
        }
        if (caption) {
          const capSpan = document.createElement('span');
          capSpan.className = 'md-figure-caption-text';
          capSpan.textContent = caption;
          leftMeta.appendChild(capSpan);
        } else if (alt) {
          const altSpan = document.createElement('span');
          altSpan.textContent = `alt: ${alt}`;
          leftMeta.appendChild(altSpan);
        } else {
          const warnSpan = document.createElement('span');
          warnSpan.className = 'inline-warn-label';
          warnSpan.innerHTML = `${ICONS.warning(13)}<span>Missing alt text</span>`;
          leftMeta.appendChild(warnSpan);
        }

        const srcCode = document.createElement('code');
        srcCode.style.fontSize = '10px';
        srcCode.textContent = src;
        leftMeta.appendChild(srcCode);

        const editBtn = document.createElement('button');
        editBtn.type = 'button';
        editBtn.className = 'btn-secondary sg-figure-edit-btn';
        editBtn.textContent = 'Edit';
        editBtn.addEventListener('click', (e) => {
          e.preventDefault();
          e.stopPropagation();
          const pos = typeof getPos === 'function' ? getPos() : null;
          if (pos !== null) {
            openImagePopover({ isInline: false, pos, attrs: curNode.attrs, anchorEl: editBtn });
          }
        });

        bar.appendChild(leftMeta);
        bar.appendChild(editBtn);
        fig.appendChild(bar);
      };

      fig.addEventListener('dblclick', (e) => {
        e.preventDefault();
        e.stopPropagation();
        const pos = typeof getPos === 'function' ? getPos() : null;
        if (pos !== null) {
          openImagePopover({ isInline: false, pos, attrs: node.attrs, anchorEl: fig });
        }
      });

      renderNode(node);
      return {
        dom: fig,
        update(updatedNode) {
          if (updatedNode.type.name !== 'imageBlock') return false;
          node = updatedNode;
          renderNode(updatedNode);
          return true;
        },
      };
    };
  },
});

const Callout = Node.create({
  name: 'callout',
  group: 'block',
  content: 'block+',
  defining: true,

  addAttributes() {
    return {
      kind: { default: 'NOTE' },
      blockId: { default: null },
    };
  },

  parseHTML() {
    return [{ tag: 'div[data-sg-callout]' }];
  },

  renderHTML({ node, HTMLAttributes }) {
    const kind = String(node.attrs.kind || 'NOTE').toUpperCase();
    return [
      'div',
      mergeAttributes(HTMLAttributes, {
        'data-sg-callout': kind,
        class: `md-alert md-alert-${kind.toLowerCase()}`,
      }),
      0,
    ];
  },

  addNodeView() {
    return ({ node, editor, getPos }) => {
      const dom = document.createElement('div');
      const head = document.createElement('div');
      head.className = 'md-alert-head sg-callout-head';
      head.contentEditable = 'false';

      const select = document.createElement('select');
      select.className = 'sg-callout-kind-select';
      select.setAttribute('aria-label', 'Callout type');
      for (const k of CALLOUT_KINDS) {
        const opt = document.createElement('option');
        opt.value = k;
        opt.textContent = k;
        select.appendChild(opt);
      }

      const contentDOM = document.createElement('div');
      contentDOM.className = 'sg-callout-body';

      const syncAttrs = (curNode) => {
        const kind = String(curNode.attrs.kind || 'NOTE').toUpperCase();
        dom.className = `md-alert md-alert-${kind.toLowerCase()} sg-callout-node`;
        dom.dataset.sgCallout = kind;
        if (curNode.attrs.blockId) dom.dataset.blockId = curNode.attrs.blockId;
        select.value = CALLOUT_KINDS.includes(kind) ? kind : 'NOTE';
      };

      select.addEventListener('change', () => {
        const pos = typeof getPos === 'function' ? getPos() : null;
        if (pos === null) return;
        const { tr } = editor.state;
        tr.setNodeMarkup(pos, undefined, { ...node.attrs, kind: select.value });
        editor.view.dispatch(tr);
      });

      head.appendChild(select);
      dom.appendChild(head);
      dom.appendChild(contentDOM);
      syncAttrs(node);

      return {
        dom,
        contentDOM,
        update(updatedNode) {
          if (updatedNode.type.name !== 'callout') return false;
          node = updatedNode;
          syncAttrs(updatedNode);
          return true;
        },
        stopEvent(ev) {
          return head.contains(ev.target);
        },
      };
    };
  },
});

const InlineMath = Node.create({
  name: 'inlineMath',
  group: 'inline',
  inline: true,
  atom: true,

  addAttributes() {
    return {
      formula: { default: '' },
      display: { default: false },
    };
  },

  parseHTML() {
    return [{ tag: 'span[data-sg-inline-math]' }];
  },

  renderHTML({ node, HTMLAttributes }) {
    return [
      'span',
      mergeAttributes(HTMLAttributes, {
        'data-sg-inline-math': '1',
        class: 'md-inline-math',
      }),
      node.attrs.formula || '',
    ];
  },
});

const MathBlock = Node.create({
  name: 'mathBlock',
  group: 'block',
  content: 'text*',
  code: true,
  defining: true,

  addAttributes() {
    return {
      blockId: { default: null },
    };
  },

  parseHTML() {
    return [{ tag: 'div[data-sg-math-block]' }];
  },

  renderHTML({ HTMLAttributes }) {
    return [
      'div',
      mergeAttributes(HTMLAttributes, {
        'data-sg-math-block': '1',
        class: 'md-math-block sg-math-editor',
      }),
      ['code', 0],
    ];
  },
});

const RawBlock = Node.create({
  name: 'rawBlock',
  group: 'block',
  atom: true,
  selectable: true,

  addAttributes() {
    return {
      raw: { default: '' },
      blockId: { default: null },
    };
  },

  parseHTML() {
    return [{ tag: 'div[data-sg-raw-block]' }];
  },

  renderHTML({ node, HTMLAttributes }) {
    return [
      'div',
      mergeAttributes(HTMLAttributes, {
        'data-sg-raw-block': '1',
        class: 'sg-raw-shortcode-pill',
      }),
      node.attrs.raw || '',
    ];
  },
});

// ---------------------------------------------------------------------------
// Inline Markdown -> ProseMirror JSON Parser
// ---------------------------------------------------------------------------

function mergeTextMarks(nodes) {
  const out = [];
  for (const n of nodes) {
    if (!n) continue;
    if (n.type === 'text' && (!n.text || n.text.length === 0)) continue;
    out.push(n);
  }
  return out;
}

function parseInlineMarkdownToPM(text, activeMarks = []) {
  if (!text) return [];
  const tokenRe =
    /(`+[^`\n]+`+|`{2,})|(!\[)|(<img\b[^>]*>)|(\{\{[<%]\s*figure\s+[\s\S]*?[>%]\}\})|(\[)|(\$\$([^$\n]+)\$\$)|((?<!\$)\$(?!\$)([^$\n]+?)\$(?!\d))|(\*\*\*(?!\s)((?:(?!\*\*\*)[^\n])*?\S)\*\*\*)|(\*\*(?!\s)((?:(?!\*\*)[^\n])*?\S)\*\*)|(__(?!\s)((?:(?!__)[^\n])*?\S)__)|((?<!\*)\*(?![*\s])((?:(?!\*)[^\n])*?[^\s*])\*(?!\*))|((?<![_\w])_(?![_\s])((?:(?!_)[^\n])*?[^\s_])_(?![_\w]))|(~~(?!\s)((?:(?!~~)[^\n])*?\S)~~)|(<!--[\s\S]*?-->)/gi;

  const limits = { noCloseBracketAfter: Infinity, noCloseParenAfter: Infinity };
  const nodes = [];
  let lastIndex = 0;
  let m;

  const pushText = (str, marks) => {
    if (!str) return;
    const item = { type: 'text', text: str };
    if (marks.length > 0) item.marks = marks.map((mk) => ({ ...mk }));
    nodes.push(item);
  };

  while ((m = tokenRe.exec(text)) !== null) {
    if (m.index > lastIndex) {
      pushText(text.slice(lastIndex, m.index), activeMarks);
    }
    const full = m[0];

    if (m[1]) {
      const ticks = full.match(/^`+/)[0].length;
      const body = full.length > ticks * 2 ? full.slice(ticks, full.length - ticks) : '';
      if (body) {
        pushText(body, [...activeMarks, { type: 'code' }]);
      }
      lastIndex = m.index + full.length;
    } else if (m[2]) {
      const parsedImg = parseMarkdownImageAt(text, m.index, limits);
      if (parsedImg) {
        const src = String(parsedImg.rawSrc || '').trim().replace(/^<(.+)>$/, '$1').trim();
        nodes.push({ type: 'inlineImage', attrs: { src, alt: parsedImg.alt || '', title: parsedImg.title || '' } });
        tokenRe.lastIndex = parsedImg.endIndex;
        lastIndex = parsedImg.endIndex;
      } else {
        pushText(full, activeMarks);
        lastIndex = m.index + full.length;
      }
    } else if (m[3]) {
      const srcM = full.match(/\bsrc=["']([^"']+)["']/i);
      const altM = full.match(/\balt=["']([^"']*)["']/i);
      const titleM = full.match(/\btitle=["']([^"']*)["']/i);
      nodes.push({
        type: 'inlineImage',
        attrs: {
          src: srcM ? srcM[1] : '',
          alt: altM ? altM[1] : '',
          title: titleM ? titleM[1] : '',
        },
      });
      lastIndex = m.index + full.length;
    } else if (m[4]) {
      const fig = parseHugoFigureShortcode(full);
      if (fig) {
        nodes.push({
          type: 'inlineImage',
          attrs: { src: fig.src, alt: fig.alt || fig.caption, title: fig.title || fig.caption },
        });
      } else {
        pushText(full, activeMarks);
      }
      lastIndex = m.index + full.length;
    } else if (m[5]) {
      const parsedLink = parseMarkdownLinkAt(text, m.index, limits);
      if (parsedLink) {
        const label = parsedLink.label;
        const rawUrl = String(parsedLink.rawUrl || '').trim();
        const url = rawUrl.replace(/^<(.+)>$/, '$1').trim();
        const title = parsedLink.title || null;
        const hugoRef = parseHugoRefShortcode(url);
        const linkMark = {
          type: 'link',
          attrs: {
            href: hugoRef ? '#' : url,
            hugoRef: hugoRef ? url : null,
            title,
          },
        };
        nodes.push(...parseInlineMarkdownToPM(label, [...activeMarks, linkMark]));
        tokenRe.lastIndex = parsedLink.endIndex;
        lastIndex = parsedLink.endIndex;
      } else {
        pushText(full, activeMarks);
        lastIndex = m.index + full.length;
      }
    } else if (m[6]) {
      nodes.push({ type: 'inlineMath', attrs: { formula: m[7].trim(), display: true } });
      lastIndex = m.index + full.length;
    } else if (m[8]) {
      nodes.push({ type: 'inlineMath', attrs: { formula: m[9].trim(), display: false } });
      lastIndex = m.index + full.length;
    } else if (m[10]) {
      nodes.push(...parseInlineMarkdownToPM(m[11], [...activeMarks, { type: 'bold' }, { type: 'italic' }]));
      lastIndex = m.index + full.length;
    } else if (m[12]) {
      nodes.push(...parseInlineMarkdownToPM(m[13], [...activeMarks, { type: 'bold' }]));
      lastIndex = m.index + full.length;
    } else if (m[14]) {
      nodes.push(...parseInlineMarkdownToPM(m[15], [...activeMarks, { type: 'bold' }]));
      lastIndex = m.index + full.length;
    } else if (m[16]) {
      nodes.push(...parseInlineMarkdownToPM(m[17], [...activeMarks, { type: 'italic' }]));
      lastIndex = m.index + full.length;
    } else if (m[18]) {
      nodes.push(...parseInlineMarkdownToPM(m[19], [...activeMarks, { type: 'italic' }]));
      lastIndex = m.index + full.length;
    } else if (m[20]) {
      nodes.push(...parseInlineMarkdownToPM(m[21], [...activeMarks, { type: 'strike' }]));
      lastIndex = m.index + full.length;
    } else if (m[22]) {
      // Inline HTML comments stay hidden in WYSIWYG mode
      lastIndex = m.index + full.length;
    } else {
      pushText(full, activeMarks);
      lastIndex = m.index + full.length;
    }
  }

  if (lastIndex < text.length) {
    pushText(text.slice(lastIndex), activeMarks);
  }

  return mergeTextMarks(nodes);
}

function blockToPMNode(block) {
  const idAttr = { blockId: block.id };
  const raw = block.raw || '';

  if (block.type === 'hr') {
    return { type: 'horizontalRule', attrs: idAttr };
  }

  if (block.type === 'heading') {
    const m = raw.match(/^(#{1,6})\s+(.*)$/);
    const level = m ? m[1].length : Math.min(6, Math.max(1, block.level || 1));
    const body = m ? m[2] : raw;
    const content = parseInlineMarkdownToPM(body);
    return {
      type: 'heading',
      attrs: { ...idAttr, level },
      ...(content.length > 0 ? { content } : {}),
    };
  }

  if (block.type === 'code') {
    const lines = raw.split('\n');
    const first = lines[0] || '';
    const langMatch = first.match(/^(?:`{3,}|~{3,})\s*(\S*)/);
    const language = langMatch && langMatch[1] ? langMatch[1] : null;
    const hasClose = lines.length > 1 && /^(?:`{3,}|~{3,})\s*$/.test(lines[lines.length - 1]);
    const body = lines.slice(1, hasClose ? -1 : lines.length).join('\n');
    return {
      type: 'codeBlock',
      attrs: { ...idAttr, language },
      ...(body ? { content: [{ type: 'text', text: body }] } : {}),
    };
  }

  if (block.type === 'math') {
    const body = raw.replace(/^\$\$\s*\n?/, '').replace(/\n?\s*\$\$$/, '');
    return {
      type: 'mathBlock',
      attrs: idAttr,
      ...(body ? { content: [{ type: 'text', text: body }] } : {}),
    };
  }

  if (block.type === 'image') {
    const meta = parseImageBlockMeta(raw);
    return {
      type: 'imageBlock',
      attrs: {
        ...idAttr,
        src: meta.src || '',
        alt: meta.alt || '',
        title: meta.title || '',
        caption: meta.caption || '',
        syntax: meta.syntax || 'markdown',
        delimiter: meta.delimiter || '<',
        extraAttrs: meta.attrs || null,
      },
    };
  }

  if (block.type === 'table') {
    const parsed = parseMarkdownTableStructure(raw);
    if (parsed && parsed.headers.length > 0) {
      const colCount = parsed.headers.length;
      const makeCell = (cellType, cellText) => {
        const inline = parseInlineMarkdownToPM(cellText);
        return {
          type: cellType,
          content: [{ type: 'paragraph', ...(inline.length > 0 ? { content: inline } : {}) }],
        };
      };
      const headerRow = {
        type: 'tableRow',
        content: parsed.headers.map((h) => makeCell('tableHeader', h)),
      };
      const bodyRows = parsed.rows.map((row) => {
        const padded = [];
        for (let c = 0; c < colCount; c++) {
          padded.push(makeCell('tableCell', row[c] ?? ''));
        }
        return { type: 'tableRow', content: padded };
      });
      return {
        type: 'table',
        attrs: idAttr,
        content: [headerRow, ...bodyRows],
      };
    }
  }

  if (block.type === 'blockquote') {
    const lines = raw.split('\n');
    const stripped = lines.map((l) => l.replace(/^\s*>\s?/, ''));
    const alertMatch = (stripped[0] || '').match(/^\[!(NOTE|TIP|IMPORTANT|WARNING|CAUTION)\]\s*(.*)$/i);
    if (alertMatch) {
      const kind = alertMatch[1].toUpperCase();
      const bodyLines = [];
      if (alertMatch[2].trim()) bodyLines.push(alertMatch[2].trim());
      for (let idx = 1; idx < stripped.length; idx++) {
        bodyLines.push(stripped[idx]);
      }
      const joined = bodyLines.join('\n').trim();
      const paraTexts = joined ? joined.split(/\n{2,}/) : [''];
      return {
        type: 'callout',
        attrs: { ...idAttr, kind },
        content: paraTexts.map((pText) => {
          const inline = parseInlineMarkdownToPM(pText.replace(/\n/g, ' '));
          return { type: 'paragraph', ...(inline.length > 0 ? { content: inline } : {}) };
        }),
      };
    }

    const joined = stripped.join('\n').trim();
    const paraTexts = joined ? joined.split(/\n{2,}/) : [''];
    return {
      type: 'blockquote',
      attrs: idAttr,
      content: paraTexts.map((pText) => {
        const inline = parseInlineMarkdownToPM(pText.replace(/\n/g, ' '));
        return { type: 'paragraph', ...(inline.length > 0 ? { content: inline } : {}) };
      }),
    };
  }

  if (block.type === 'list') {
    const lines = raw.split('\n');
    const firstLine = lines[0] || '';
    const isTask = /^\s*(?:[-*+]|\d+\.)\s+\[[ xX]\]\s+/.test(firstLine);
    const isOrdered = !isTask && /^\s*\d+\.\s+/.test(firstLine);

    const items = [];
    for (const line of lines) {
      const taskM = line.match(/^\s*(?:[-*+]|\d+\.)\s+\[([ xX])\]\s+(.*)$/);
      const stdM = !taskM ? line.match(/^\s*(?:[-*+]|\d+\.)\s+(.*)$/) : null;
      if (taskM) {
        items.push({ checked: taskM[1].toLowerCase() === 'x', text: taskM[2] });
      } else if (stdM) {
        items.push({ checked: false, text: stdM[1] });
      } else if (line.trim() && items.length > 0) {
        items[items.length - 1].text += ` ${line.trim()}`;
      }
    }

    if (items.length > 0) {
      if (isTask) {
        return {
          type: 'taskList',
          attrs: idAttr,
          content: items.map((it) => {
            const inline = parseInlineMarkdownToPM(it.text);
            return {
              type: 'taskItem',
              attrs: { checked: Boolean(it.checked) },
              content: [{ type: 'paragraph', ...(inline.length > 0 ? { content: inline } : {}) }],
            };
          }),
        };
      }
      return {
        type: isOrdered ? 'orderedList' : 'bulletList',
        attrs: idAttr,
        content: items.map((it) => {
          const inline = parseInlineMarkdownToPM(it.text);
          return {
            type: 'listItem',
            content: [{ type: 'paragraph', ...(inline.length > 0 ? { content: inline } : {}) }],
          };
        }),
      };
    }
  }

  if (isOnlyHtmlComments(raw) || /^\{\{[<%]\s*(?!figure\b)[\s\S]*?[>%]\}\}\s*$/i.test(raw.trim())) {
    return { type: 'rawBlock', attrs: { ...idAttr, raw } };
  }

  // Standard paragraph
  const joined = raw.split('\n').join(' ');
  const content = parseInlineMarkdownToPM(joined);
  return {
    type: 'paragraph',
    attrs: idAttr,
    ...(content.length > 0 ? { content } : {}),
  };
}

// ---------------------------------------------------------------------------
// ProseMirror Node -> Clean GFM + Hugo Markdown Serializer
// ---------------------------------------------------------------------------

function serializeInlineContent(node) {
  let out = '';
  node.forEach((child) => {
    if (child.type.name === 'hardBreak') {
      out += '  \n';
      return;
    }
    if (child.type.name === 'inlineImage') {
      const { src, alt, title } = child.attrs;
      const dest = /\s/.test(src || '') ? `<${src}>` : src || '';
      const titlePart = title ? ` "${title.replace(/"/g, '\\"')}"` : '';
      out += `![${alt || ''}](${dest}${titlePart})`;
      return;
    }
    if (child.type.name === 'inlineMath') {
      const { formula, display } = child.attrs;
      out += display ? `$$${formula || ''}$$` : `$${formula || ''}$`;
      return;
    }
    if (!child.isText) return;

    let text = child.text || '';
    const marks = child.marks || [];
    const hasCode = marks.some((m) => m.type.name === 'code');
    const hasBold = marks.some((m) => m.type.name === 'bold');
    const hasItalic = marks.some((m) => m.type.name === 'italic');
    const hasStrike = marks.some((m) => m.type.name === 'strike');
    const linkMark = marks.find((m) => m.type.name === 'link');

    if (hasCode) {
      const fence = text.includes('`') ? '``' : '`';
      const pad = text.startsWith('`') || text.endsWith('`') ? ' ' : '';
      text = `${fence}${pad}${text}${pad}${fence}`;
    } else {
      if (hasBold && hasItalic) {
        text = `***${text}***`;
      } else if (hasBold) {
        text = `**${text}**`;
      } else if (hasItalic) {
        text = `*${text}*`;
      }
      if (hasStrike) {
        text = `~~${text}~~`;
      }
    }

    if (linkMark) {
      const hugoRef = linkMark.attrs?.hugoRef;
      const rawHref = linkMark.attrs?.href || '';
      const title = linkMark.attrs?.title;
      const titlePart = title ? ` "${String(title).replace(/"/g, '\\"')}"` : '';
      if (hugoRef) {
        text = `[${text}](${hugoRef}${titlePart})`;
      } else {
        const dest = /\s/.test(rawHref) ? `<${rawHref}>` : rawHref;
        text = `[${text}](${dest}${titlePart})`;
      }
    }

    out += text;
  });
  return out;
}

function serializeListNode(listNode, indent = '') {
  const lines = [];
  const type = listNode.type.name;
  let orderIdx = listNode.attrs?.start || 1;

  listNode.forEach((item) => {
    let prefix = '- ';
    if (type === 'orderedList') {
      prefix = `${orderIdx++}. `;
    } else if (type === 'taskList') {
      prefix = `- [${item.attrs?.checked ? 'x' : ' '}] `;
    }

    let firstParagraphWritten = false;
    item.forEach((child) => {
      if (child.type.name === 'paragraph') {
        const text = serializeInlineContent(child);
        if (!firstParagraphWritten) {
          lines.push(`${indent}${prefix}${text}`);
          firstParagraphWritten = true;
        } else {
          lines.push(`${indent}  ${text}`);
        }
      } else if (
        child.type.name === 'bulletList' ||
        child.type.name === 'orderedList' ||
        child.type.name === 'taskList'
      ) {
        lines.push(serializeListNode(child, `${indent}  `));
      } else {
        const sub = serializeTopLevelNode(child).raw;
        lines.push(`${indent}  ${sub}`);
      }
    });
    if (!firstParagraphWritten) {
      lines.push(`${indent}${prefix}`.trimEnd());
    }
  });
  return lines.join('\n');
}

function serializeTopLevelNode(node) {
  switch (node.type.name) {
    case 'horizontalRule':
      return { type: 'hr', level: 0, raw: '---' };

    case 'heading': {
      const level = Math.min(6, Math.max(1, node.attrs?.level || 1));
      return {
        type: 'heading',
        level,
        raw: `${'#'.repeat(level)} ${serializeInlineContent(node)}`,
      };
    }

    case 'codeBlock': {
      const lang = node.attrs?.language || '';
      const body = node.textContent || '';
      const fence = body.includes('```') ? '````' : '```';
      return {
        type: 'code',
        level: 0,
        raw: `${fence}${lang}\n${body}\n${fence}`,
      };
    }

    case 'mathBlock':
      return {
        type: 'math',
        level: 0,
        raw: `$$\n${node.textContent || ''}\n$$`,
      };

    case 'imageBlock': {
      const { src, alt, title, caption, syntax, delimiter, extraAttrs } = node.attrs;
      if (syntax === 'hugo-figure') {
        return {
          type: 'image',
          level: 0,
          raw: formatHugoFigureShortcode({ src, alt, caption, title, delimiter, extraAttrs }),
        };
      }
      const dest = /\s/.test(src || '') ? `<${src}>` : src || '';
      const titlePart = title ? ` "${String(title).replace(/"/g, '\\"')}"` : '';
      return {
        type: 'image',
        level: 0,
        raw: `![${alt || ''}](${dest}${titlePart})`,
      };
    }

    case 'callout': {
      const kind = String(node.attrs?.kind || 'NOTE').toUpperCase();
      const bodyParts = [];
      node.forEach((child) => {
        bodyParts.push(serializeInlineContent(child));
      });
      const lines = [`> [!${kind}]`];
      bodyParts.forEach((p, idx) => {
        if (idx > 0) lines.push('>');
        lines.push(`> ${p}`);
      });
      return {
        type: 'blockquote',
        level: 0,
        raw: lines.join('\n'),
      };
    }

    case 'blockquote': {
      const lines = [];
      node.forEach((child, _offset, idx) => {
        if (idx > 0) lines.push('>');
        const inner = child.type.name === 'paragraph' ? serializeInlineContent(child) : serializeTopLevelNode(child).raw;
        inner.split('\n').forEach((l) => lines.push(`> ${l}`));
      });
      return {
        type: 'blockquote',
        level: 0,
        raw: lines.join('\n'),
      };
    }

    case 'bulletList':
    case 'orderedList':
    case 'taskList':
      return {
        type: 'list',
        level: 0,
        raw: serializeListNode(node),
      };

    case 'table': {
      const rows = [];
      node.forEach((rowNode) => {
        const cells = [];
        rowNode.forEach((cellNode) => {
          const cellParts = [];
          cellNode.forEach((p) => {
            cellParts.push(serializeInlineContent(p));
          });
          cells.push(cellParts.join(' ').replace(/\|/g, '\\|'));
        });
        rows.push(cells);
      });
      if (rows.length === 0) {
        return { type: 'paragraph', level: 0, raw: '' };
      }
      const colCount = Math.max(...rows.map((r) => r.length), 1);
      const padRow = (r) => {
        const out = [];
        for (let i = 0; i < colCount; i++) out.push(r[i] ?? '');
        return `| ${out.join(' | ')} |`;
      };
      const sepRow = `| ${Array(colCount).fill('---').join(' | ')} |`;
      const mdLines = [padRow(rows[0]), sepRow, ...rows.slice(1).map(padRow)];
      return {
        type: 'table',
        level: 0,
        raw: mdLines.join('\n'),
      };
    }

    case 'rawBlock':
      return {
        type: 'paragraph',
        level: 0,
        raw: node.attrs?.raw || '',
      };

    default:
      return {
        type: 'paragraph',
        level: 0,
        raw: serializeInlineContent(node),
      };
  }
}

// ---------------------------------------------------------------------------
// ProseMirror Editorial Overlays Plugin (Slop/Vale/Fog + Heatmap + Diff Widgets)
// ---------------------------------------------------------------------------

function locateMatchInPMNode(blockNode, blockPos, matchText, preferredRawOffset = 0) {
  if (!matchText) return null;
  const segments = [];
  let plain = '';

  blockNode.descendants((child, relPos) => {
    if (!child.isText) return true;
    const isCode = child.marks?.some((m) => m.type.name === 'code');
    const startIdx = plain.length;
    plain += child.text;
    segments.push({
      plainStart: startIdx,
      plainEnd: plain.length,
      pmStart: blockPos + 1 + relPos,
      isCode: Boolean(isCode),
    });
    return false;
  });

  if (!plain) return null;

  const mapPlainIndexToPM = (idx) => {
    for (const seg of segments) {
      if (idx >= seg.plainStart && idx <= seg.plainEnd) {
        return { pos: seg.pmStart + (idx - seg.plainStart), isCode: seg.isCode };
      }
    }
    return null;
  };

  let bestFrom = -1;
  let bestTo = -1;
  let bestDist = Infinity;

  const scan = (haystack, needle) => {
    let fromIdx = 0;
    while (fromIdx < haystack.length) {
      const hit = haystack.indexOf(needle, fromIdx);
      if (hit < 0) break;
      const startInfo = mapPlainIndexToPM(hit);
      const endInfo = mapPlainIndexToPM(hit + needle.length);
      if (startInfo && endInfo && !startInfo.isCode) {
        const dist = Math.abs(hit - preferredRawOffset);
        if (dist < bestDist) {
          bestDist = dist;
          bestFrom = startInfo.pos;
          bestTo = endInfo.pos;
        }
      }
      fromIdx = hit + Math.max(1, needle.length);
    }
  };

  scan(plain, matchText);
  if (bestFrom < 0) {
    scan(plain.toLowerCase(), matchText.toLowerCase());
  }
  if (bestFrom < 0 || bestTo <= bestFrom) return null;
  return { from: bestFrom, to: bestTo };
}

function buildOverlayDecorations(doc) {
  if (state.studioMode !== 'editor') return DecorationSet.empty;

  const decos = [];
  const blockById = new Map(state.blocks.map((b) => [b.id, b]));
  const heatmapOn = state.activeLenses.has('heatmap');

  doc.forEach((child, offset) => {
    const blockId = child.attrs?.blockId;
    if (!blockId) return;
    const block = blockById.get(blockId);
    if (!block) return;

    // 1. Calm 3px left-margin Heatmap rail
    if (heatmapOn && child.type.name !== 'horizontalRule') {
      const diag = computeBlockDiagnostics(block);
      if (diag) {
        decos.push(
          Decoration.node(offset, offset + child.nodeSize, {
            class: 'sg-block-has-heatmap',
            'data-heatmap': diag.health,
          })
        );
      }
    }

    // 2. Subtle margin badge when paragraph has inline <!-- review(...) --> comments
    if (Array.isArray(block.reviews) && block.reviews.length > 0) {
      decos.push(
        Decoration.widget(
          offset + 1,
          () => {
            const btn = document.createElement('button');
            btn.type = 'button';
            btn.className = 'sg-margin-comment-pill';
            btn.contentEditable = 'false';
            btn.setAttribute('aria-label', `${block.reviews.length} review comment${block.reviews.length === 1 ? '' : 's'}`);
            btn.setAttribute('data-kit-tooltip', `${block.reviews.length} review note${block.reviews.length === 1 ? '' : 's'}`);
            btn.setAttribute('data-kit-tooltip-placement', 'top');
            btn.innerHTML = `${ICONS.comment(12)}<span>${block.reviews.length}</span>`;
            btn.addEventListener('mousedown', (e) => e.preventDefault());
            btn.addEventListener('click', (e) => {
              e.preventDefault();
              e.stopPropagation();
              editorCallbacks.onOpenComment?.(block.id, btn, '');
            });
            return btn;
          },
          { side: -1, ignoreSelection: true, key: `rev-${block.id}-${block.reviews.length}` }
        )
      );
    }

    // 3. Inline Slop / Vale / Fog underlines
    const blockSpans = state.spans.filter((s) => {
      const pillar = s.pillar || s.category;
      if (s.blockId !== block.id || !state.activeLenses.has(pillar)) return false;
      const start = s.startOffset ?? s.start ?? 0;
      const end = s.endOffset ?? s.end ?? 0;
      return isSpanSliceValidForBlock(block.raw, start, end, s.match || s.matchedText);
    });

    for (const sp of blockSpans) {
      const pillar = sp.pillar || sp.category || 'vale';
      const matchText = sp.matchedText || sp.match || '';
      const prefOffset = sp.startOffset ?? sp.start ?? 0;
      const loc = locateMatchInPMNode(child, offset, matchText, prefOffset);
      if (loc) {
        decos.push(
          Decoration.inline(loc.from, loc.to, {
            class: 'lens-span',
            'data-span-id': sp.id,
            'data-pillar': pillar,
          })
        );
      }
    }

    // 4. Staged AI Busy / Diff / 3-Angle Tournament Cards below the block
    const afterPos = offset + child.nodeSize;
    if (block.busy && block.busyLabel && editorCallbacks.createBusyBanner) {
      decos.push(
        Decoration.widget(
          afterPos,
          () => editorCallbacks.createBusyBanner(block),
          { side: 1, ignoreSelection: true, key: `busy-${block.id}-${block.busyLabel}` }
        )
      );
    }
    if (block.diff && editorCallbacks.createDiffCard) {
      decos.push(
        Decoration.widget(
          afterPos,
          () => editorCallbacks.createDiffCard(block, block.diff),
          { side: 1, ignoreSelection: true, key: `diff-${block.id}-${block.diff.newRaw?.length || 0}` }
        )
      );
    }
    if (!block.busy && block.tournament && editorCallbacks.createTournamentCard) {
      decos.push(
        Decoration.widget(
          afterPos,
          () => editorCallbacks.createTournamentCard(block),
          { side: 1, ignoreSelection: true, key: `tourney-${block.id}-${block.tournament.angles?.length || 0}` }
        )
      );
    }
  });

  return DecorationSet.create(doc, decos);
}

const SpeedgrapherOverlayExtension = Extension.create({
  name: 'speedgrapherOverlays',

  addProseMirrorPlugins() {
    return [
      new Plugin({
        key: overlayPluginKey,
        state: {
          init(_, instance) {
            return buildOverlayDecorations(instance.doc);
          },
          apply(tr, prevDecos, _oldState, newState) {
            if (tr.getMeta(overlayPluginKey)?.refresh) {
              return buildOverlayDecorations(newState.doc);
            }
            if (tr.docChanged) {
              return prevDecos.map(tr.mapping, tr.doc);
            }
            return prevDecos;
          },
        },
        props: {
          decorations(editorState) {
            return overlayPluginKey.getState(editorState);
          },
          handleDOMEvents: {
            mouseover(_view, event) {
              const mark = event.target?.closest?.('mark.lens-span, span.lens-span');
              if (!mark) return false;
              if (state.popoverPinned) return false;
              const span = state.spans.find((s) => s.id === mark.dataset.spanId);
              if (span) {
                if (runtime.popoverHideTimer) {
                  clearTimeout(runtime.popoverHideTimer);
                  runtime.popoverHideTimer = null;
                }
                editorCallbacks.onShowLensPopover?.(mark, span, false);
              }
              return false;
            },
            mouseout(_view, event) {
              const mark = event.target?.closest?.('mark.lens-span, span.lens-span');
              if (!mark || state.popoverPinned) return false;
              editorCallbacks.onScheduleHideLensPopover?.();
              return false;
            },
            click(view, event) {
              const linkEl = event.target?.closest?.('a.inline-link');
              if (linkEl) {
                event.preventDefault();
                event.stopPropagation();
                const rawHref = linkEl.getAttribute('data-hugo-ref-raw') || linkEl.getAttribute('data-local-href') || linkEl.getAttribute('href') || '';
                if (event.metaKey || event.ctrlKey) {
                  editorCallbacks.onFollowLink?.(event, linkEl);
                  return true;
                }
                const posInfo = view.posAtCoords({ left: event.clientX, top: event.clientY });
                if (posInfo) {
                  openLinkPopoverForPos(posInfo.pos, linkEl, rawHref);
                }
                return true;
              }
              const mark = event.target?.closest?.('mark.lens-span, span.lens-span');
              if (mark) {
                const span = state.spans.find((s) => s.id === mark.dataset.spanId);
                if (span) {
                  editorCallbacks.onShowLensPopover?.(mark, span, true);
                }
              }
              return false;
            },
          },
        },
      }),
    ];
  },
});

// ---------------------------------------------------------------------------
// Frontmatter Collapsible Visual Card
// ---------------------------------------------------------------------------

function updateFrontmatterRawKey(rawFm, key, nextVal) {
  const lines = String(rawFm || '').replace(/\r\n/g, '\n').split('\n');
  if (lines.length < 2) return rawFm;
  const isToml = lines[0].trim() === '+++';
  const closeIdx = lines.length - 1;

  const formatScalar = (v) => {
    if (typeof v === 'boolean') return v ? 'true' : 'false';
    if (Array.isArray(v)) {
      const items = v.map((s) => `"${String(s).replace(/\\/g, '\\\\').replace(/"/g, '\\"')}"`);
      return `[${items.join(', ')}]`;
    }
    const str = String(v ?? '');
    return `"${str.replace(/\\/g, '\\\\').replace(/"/g, '\\"')}"`;
  };

  const formattedLine = isToml ? `${key} = ${formatScalar(nextVal)}` : `${key}: ${formatScalar(nextVal)}`;
  const keyRe = isToml
    ? new RegExp(`^\\s*${key}\\s*=`)
    : new RegExp(`^${key}\\s*:`);

  for (let i = 1; i < closeIdx; i++) {
    if (keyRe.test(lines[i])) {
      // Remove indented continuation lines for YAML multi-line scalars/lists under this key
      let endSpan = i;
      if (!isToml) {
        while (endSpan + 1 < closeIdx && /^\s+/.test(lines[endSpan + 1])) {
          endSpan++;
        }
      }
      lines.splice(i, endSpan - i + 1, formattedLine);
      return lines.join('\n');
    }
  }

  lines.splice(closeIdx, 0, formattedLine);
  return lines.join('\n');
}

export function renderFrontmatterEditorCard() {
  const host = document.getElementById('wysiwyg-frontmatter-host');
  if (!host) return;
  const fmBlock = state.blocks.find((b) => b.type === 'frontmatter');
  if (!fmBlock || state.studioMode !== 'editor') {
    host.innerHTML = '';
    setHidden(host, true);
    return;
  }

  const wasOpen = host.querySelector('details')?.open ?? false;
  const { format, data } = parseFrontmatterData(fmBlock.raw);
  const isSkill = (state.filePath && state.filePath.endsWith('SKILL.md')) || Boolean(data.name && data.description && (data.license || data.metadata));

  const titleStr = String(data.title || data.name || '');
  const summaryStr = String(data.summary || '');
  const descStr = String(data.description || '');
  const tagsArr = Array.isArray(data.tags)
    ? data.tags
    : typeof data.tags === 'string' && data.tags
      ? data.tags.split(',').map((t) => t.trim()).filter(Boolean)
      : [];
  const isDraft = String(data.draft || '').toLowerCase() === 'true';

  const sumOk = summaryStr.length >= 80 && summaryStr.length <= 180;
  const descOk = descStr.length >= 120 && descStr.length <= 160;

  host.innerHTML = '';
  const details = document.createElement('details');
  details.className = 'sg-fm-details';
  details.open = wasOpen;

  const summaryEl = document.createElement('summary');
  summaryEl.className = 'sg-fm-summary';
  summaryEl.innerHTML = `
    <span class="sg-fm-summary-left">
      <span class="sg-fm-chevron" aria-hidden="true">▸</span>
      <span class="md-fm-head">${isSkill ? 'SKILL Frontmatter' : format === 'toml' ? 'TOML Frontmatter' : 'Frontmatter'}</span>
      ${titleStr ? `<span class="sg-fm-title-preview">${escapeHtml(titleStr)}</span>` : ''}
    </span>
    <span class="md-fm-badges">
      ${data.draft !== undefined ? `<span class="md-fm-badge ${isDraft ? 'status-warn' : 'status-good'}">${isDraft ? 'DRAFT' : 'PUBLISHED'}</span>` : ''}
      ${summaryStr ? `<span class="md-fm-badge ${sumOk ? 'status-good' : 'status-warn'}">sum ${summaryStr.length}c</span>` : ''}
      ${descStr ? `<span class="md-fm-badge ${descOk ? 'status-good' : 'status-warn'}">desc ${descStr.length}c</span>` : ''}
    </span>
  `;

  const body = document.createElement('div');
  body.className = 'sg-fm-fields';

  const commitField = (key, value) => {
    fmBlock.raw = updateFrontmatterRawKey(fmBlock.raw, key, value);
    recomputeBlockLineNumbers();
    editorCallbacks.onScheduleSync?.('user', `Updated frontmatter ${key}`);
  };

  if (isSkill) {
    body.innerHTML = `
      <label class="sg-fm-row">
        <span class="sg-fm-label">name</span>
        <input type="text" class="text-input sg-fm-input" data-fm-key="name" value="${escapeAttr(data.name || '')}" />
      </label>
      <label class="sg-fm-row">
        <span class="sg-fm-label">description</span>
        <textarea class="text-input sg-fm-textarea" rows="2" data-fm-key="description">${escapeHtml(descStr)}</textarea>
      </label>
    `;
  } else {
    body.innerHTML = `
      <label class="sg-fm-row">
        <span class="sg-fm-label">title <small class="sg-fm-count">${titleStr.length}c</small></span>
        <input type="text" class="text-input sg-fm-input" data-fm-key="title" value="${escapeAttr(titleStr)}" placeholder="Article title (30–60 chars)" />
      </label>
      <label class="sg-fm-row">
        <span class="sg-fm-label">summary <small class="sg-fm-count ${sumOk ? 'ok' : ''}">${summaryStr.length}/180</small></span>
        <textarea class="text-input sg-fm-textarea" rows="2" data-fm-key="summary" placeholder="Human feed teaser (80–180 chars)">${escapeHtml(summaryStr)}</textarea>
      </label>
      <label class="sg-fm-row">
        <span class="sg-fm-label">description <small class="sg-fm-count ${descOk ? 'ok' : ''}">${descStr.length}/160</small></span>
        <textarea class="text-input sg-fm-textarea" rows="2" data-fm-key="description" placeholder="Search & GEO summary (120–160 chars)">${escapeHtml(descStr)}</textarea>
      </label>
      <div class="sg-fm-inline-pair">
        <label class="sg-fm-row" style="flex:1;">
          <span class="sg-fm-label">tags</span>
          <input type="text" class="text-input sg-fm-input" data-fm-key="tags" value="${escapeAttr(tagsArr.join(', '))}" placeholder="go, mcp, agents" />
        </label>
        <label class="sg-fm-draft-toggle">
          <input type="checkbox" data-fm-key="draft" ${isDraft ? 'checked' : ''} />
          <span>Draft</span>
        </label>
      </div>
    `;
  }

  body.querySelectorAll('[data-fm-key]').forEach((inputEl) => {
    const key = inputEl.dataset.fmKey;
    const onChange = () => {
      if (key === 'draft') {
        commitField('draft', Boolean(inputEl.checked));
      } else if (key === 'tags') {
        const list = inputEl.value.split(',').map((s) => s.trim()).filter(Boolean);
        commitField('tags', list);
      } else {
        commitField(key, inputEl.value);
        const countEl = inputEl.closest('.sg-fm-row')?.querySelector('.sg-fm-count');
        if (countEl) {
          const len = inputEl.value.length;
          if (key === 'summary') {
            countEl.textContent = `${len}/180`;
            countEl.classList.toggle('ok', len >= 80 && len <= 180);
          } else if (key === 'description') {
            countEl.textContent = `${len}/160`;
            countEl.classList.toggle('ok', len >= 120 && len <= 160);
          } else if (key === 'title') {
            countEl.textContent = `${len}c`;
          }
        }
      }
    };
    inputEl.addEventListener(key === 'draft' ? 'change' : 'input', onChange);
  });

  details.appendChild(summaryEl);
  details.appendChild(body);
  host.appendChild(details);
  setHidden(host, false);
}

// ---------------------------------------------------------------------------
// Active Block Lookup & Formatting Toolbar Sync
// ---------------------------------------------------------------------------

export function getActiveEditorBlockId() {
  if (!editorInstance || editorInstance.isDestroyed) return null;
  const { $from } = editorInstance.state.selection;
  if ($from.depth >= 1) {
    const topNode = $from.node(1);
    return topNode?.attrs?.blockId || null;
  }
  return state.blocks.find((b) => b.type !== 'frontmatter')?.id || null;
}

export function getActiveEditorSelectionText() {
  if (!editorInstance || editorInstance.isDestroyed) return '';
  const { from, to } = editorInstance.state.selection;
  if (from === to) return '';
  return editorInstance.state.doc.textBetween(from, to, ' ').trim();
}

function updateFormattingToolbarState() {
  const bar = document.getElementById('editor-format-toolbar');
  if (!bar || !editorInstance || editorInstance.isDestroyed) return;

  const setPressed = (id, active) => {
    const btn = document.getElementById(id);
    if (btn) btn.setAttribute('aria-pressed', active ? 'true' : 'false');
  };

  const blockSelect = document.getElementById('fmt-block-type');
  if (blockSelect) {
    if (editorInstance.isActive('heading', { level: 1 })) blockSelect.value = 'h1';
    else if (editorInstance.isActive('heading', { level: 2 })) blockSelect.value = 'h2';
    else if (editorInstance.isActive('heading', { level: 3 })) blockSelect.value = 'h3';
    else if (editorInstance.isActive('heading', { level: 4 })) blockSelect.value = 'h4';
    else blockSelect.value = 'paragraph';
  }

  setPressed('fmt-btn-bold', editorInstance.isActive('bold'));
  setPressed('fmt-btn-italic', editorInstance.isActive('italic'));
  setPressed('fmt-btn-strike', editorInstance.isActive('strike'));
  setPressed('fmt-btn-code', editorInstance.isActive('code'));
  setPressed('fmt-btn-bullet-list', editorInstance.isActive('bulletList'));
  setPressed('fmt-btn-ordered-list', editorInstance.isActive('orderedList'));
  setPressed('fmt-btn-task-list', editorInstance.isActive('taskList'));
  setPressed('fmt-btn-blockquote', editorInstance.isActive('blockquote'));
  setPressed('fmt-btn-callout', editorInstance.isActive('callout'));

  const inTable = editorInstance.isActive('table');
  setHidden('fmt-table-actions', !inTable);

  // Sync undo/redo buttons from ProseMirror history in Editor mode
  const undoBtn = document.getElementById('btn-undo');
  const redoBtn = document.getElementById('btn-redo');
  if (undoBtn) undoBtn.disabled = !editorInstance.can().undo();
  if (redoBtn) redoBtn.disabled = !editorInstance.can().redo();

  // Active paragraph diagnostics pill in toolbar
  const activeBlockId = getActiveEditorBlockId();
  const block = state.blocks.find((b) => b.id === activeBlockId);
  const diagBtn = document.getElementById('fmt-btn-block-diag');
  if (diagBtn) {
    const diag = block ? computeBlockDiagnostics(block) : null;
    if (diag) {
      const parts = [`Fog ${diag.fog}`];
      if (diag.slopCount > 0) parts.push(`${diag.slopCount} Slop`);
      if (diag.valeCount > 0) parts.push(`${diag.valeCount} Vale`);
      diagBtn.textContent = parts.join(' · ');
      diagBtn.dataset.health = diag.health;
      setHidden(diagBtn, false);
    } else {
      setHidden(diagBtn, true);
    }
  }

  // Feature-gated Attach Context & Send to Chat buttons
  setHidden('fmt-btn-attach-context', !state.hostCapabilities?.updateModelContext);
  setHidden('fmt-btn-send-chat', !hasMessageCapability());
}

// ---------------------------------------------------------------------------
// Inline Popovers: Link / Hugo ref & Image / Hugo figure
// ---------------------------------------------------------------------------

function positionFloatingCard(popEl, anchorEl) {
  if (!popEl) return;
  if (!anchorEl || typeof anchorEl.getBoundingClientRect !== 'function') {
    popEl.style.top = '96px';
    popEl.style.left = `${Math.max(12, Math.round((window.innerWidth - popEl.offsetWidth) / 2))}px`;
    return;
  }
  const rect = anchorEl.getBoundingClientRect();
  let top = rect.bottom + 8;
  if (top + popEl.offsetHeight > window.innerHeight - 12) {
    top = Math.max(12, rect.top - popEl.offsetHeight - 8);
  }
  const left = Math.min(window.innerWidth - popEl.offsetWidth - 12, Math.max(12, rect.left));
  popEl.style.top = `${Math.max(12, top)}px`;
  popEl.style.left = `${left}px`;
}

export function closeEditorPopovers() {
  activeLinkContext = null;
  activeImageContext = null;
  setHidden('editor-link-popover', true);
  setHidden('editor-image-popover', true);
}

function openLinkPopoverForPos(pos, anchorEl, initialRawHref = '') {
  if (!editorInstance || editorInstance.isDestroyed) return;
  closeEditorPopovers();

  editorInstance.chain().focus().setTextSelection(pos).extendMarkRange('link').run();
  const { from, to } = editorInstance.state.selection;
  const selectedText = editorInstance.state.doc.textBetween(from, to, ' ');
  const attrs = editorInstance.getAttributes('link') || {};
  const rawVal = attrs.hugoRef || initialRawHref || attrs.href || '';
  const parsedHugo = parseHugoRefShortcode(rawVal);

  activeLinkContext = { from, to, rawVal };
  showLinkPopoverUI({
    text: selectedText,
    kind: parsedHugo ? parsedHugo.kind : 'url',
    target: parsedHugo ? parsedHugo.target : rawVal,
    lang: parsedHugo ? parsedHugo.lang : '',
    hasExisting: Boolean(rawVal),
    anchorEl,
  });
}

export function openLinkPopoverFromToolbar(anchorEl) {
  if (!editorInstance || editorInstance.isDestroyed) return;
  closeEditorPopovers();

  if (editorInstance.isActive('link')) {
    editorInstance.chain().focus().extendMarkRange('link').run();
  }
  const { from, to } = editorInstance.state.selection;
  const selectedText = editorInstance.state.doc.textBetween(from, to, ' ');
  const attrs = editorInstance.getAttributes('link') || {};
  const rawVal = attrs.hugoRef || attrs.href || '';
  const parsedHugo = parseHugoRefShortcode(rawVal);

  activeLinkContext = { from, to, rawVal };
  showLinkPopoverUI({
    text: selectedText,
    kind: parsedHugo ? parsedHugo.kind : 'url',
    target: parsedHugo ? parsedHugo.target : rawVal,
    lang: parsedHugo ? parsedHugo.lang : '',
    hasExisting: Boolean(rawVal),
    anchorEl,
  });
}

function showLinkPopoverUI({ text, kind, target, lang, hasExisting, anchorEl }) {
  const pop = document.getElementById('editor-link-popover');
  const textIn = document.getElementById('link-pop-text');
  const kindSel = document.getElementById('link-pop-kind');
  const urlIn = document.getElementById('link-pop-url');
  const langRow = document.getElementById('link-pop-lang-row');
  const langIn = document.getElementById('link-pop-lang');
  const openBtn = document.getElementById('btn-link-pop-open');
  const removeBtn = document.getElementById('btn-link-pop-remove');
  if (!pop || !textIn || !kindSel || !urlIn) return;

  textIn.value = text || '';
  kindSel.value = kind || 'url';
  urlIn.value = target || '';
  if (langIn) langIn.value = lang || '';
  const isHugo = kind === 'ref' || kind === 'relref';
  if (langRow) setHidden(langRow, !isHugo);
  urlIn.placeholder = isHugo ? '/posts/my-post or sibling.md#section' : 'https://… or ./other.md';

  if (openBtn) setHidden(openBtn, !hasExisting);
  if (removeBtn) setHidden(removeBtn, !hasExisting);

  // Show inline Link editor bar inside WYSIWYG sticky header (Zero Popup)
  setHidden(pop, false);
  setTimeout(() => urlIn.focus(), 10);
}

function applyLinkPopover() {
  if (!editorInstance || editorInstance.isDestroyed) return;
  const textVal = (document.getElementById('link-pop-text')?.value || '').trim();
  const kindVal = document.getElementById('link-pop-kind')?.value || 'url';
  const rawTarget = (document.getElementById('link-pop-url')?.value || '').trim();
  const langVal = (document.getElementById('link-pop-lang')?.value || '').trim();

  if (!rawTarget) {
    removeLinkFromPopover();
    return;
  }

  let href = rawTarget;
  let hugoRef = null;
  if (kindVal === 'ref' || kindVal === 'relref') {
    hugoRef = formatHugoRefShortcode({ kind: kindVal, target: rawTarget, lang: langVal });
    href = '#';
  } else if (parseHugoRefShortcode(rawTarget)) {
    hugoRef = rawTarget;
    href = '#';
  }

  const label = textVal || rawTarget;
  const ctx = activeLinkContext;
  if (ctx && ctx.from !== ctx.to) {
    editorInstance
      .chain()
      .focus()
      .setTextSelection({ from: ctx.from, to: ctx.to })
      .insertContent({
        type: 'text',
        text: label,
        marks: [{ type: 'link', attrs: { href, hugoRef } }],
      })
      .run();
  } else {
    editorInstance
      .chain()
      .focus()
      .insertContent({
        type: 'text',
        text: label,
        marks: [{ type: 'link', attrs: { href, hugoRef } }],
      })
      .run();
  }
  closeEditorPopovers();
}

function removeLinkFromPopover() {
  if (!editorInstance || editorInstance.isDestroyed) return;
  const ctx = activeLinkContext;
  if (ctx) {
    editorInstance.chain().focus().setTextSelection({ from: ctx.from, to: ctx.to }).unsetLink().run();
  } else {
    editorInstance.chain().focus().unsetLink().run();
  }
  closeEditorPopovers();
}

export function openImagePopover({ isInline = false, pos = null, attrs = {}, anchorEl = null } = {}) {
  if (!editorInstance || editorInstance.isDestroyed) return;
  closeEditorPopovers();

  activeImageContext = { isInline, pos, attrs };
  const pop = document.getElementById('editor-image-popover');
  const srcIn = document.getElementById('img-pop-src');
  const altIn = document.getElementById('img-pop-alt');
  const capIn = document.getElementById('img-pop-caption');
  const syntaxSel = document.getElementById('img-pop-syntax');
  const capRow = document.getElementById('img-pop-caption-row');
  const syntaxRow = document.getElementById('img-pop-syntax-row');
  const delBtn = document.getElementById('btn-img-pop-delete');
  if (!pop || !srcIn || !altIn) return;

  srcIn.value = attrs.src || '';
  altIn.value = attrs.alt || '';
  if (capIn) capIn.value = attrs.caption || '';
  if (syntaxSel) syntaxSel.value = attrs.syntax === 'hugo-figure' ? 'hugo-figure' : 'markdown';
  if (syntaxRow) setHidden(syntaxRow, isInline);
  if (capRow) setHidden(capRow, isInline || (syntaxSel && syntaxSel.value !== 'hugo-figure'));
  if (delBtn) setHidden(delBtn, pos === null);

  // Show inline Image editor bar inside WYSIWYG sticky header (Zero Popup)
  setHidden(pop, false);
  setTimeout(() => srcIn.focus(), 10);
}

function applyImagePopover() {
  if (!editorInstance || editorInstance.isDestroyed) return;
  const src = (document.getElementById('img-pop-src')?.value || '').trim();
  const alt = (document.getElementById('img-pop-alt')?.value || '').trim();
  const caption = (document.getElementById('img-pop-caption')?.value || '').trim();
  const syntax = document.getElementById('img-pop-syntax')?.value === 'hugo-figure' ? 'hugo-figure' : 'markdown';
  if (!src) {
    closeEditorPopovers();
    return;
  }

  const ctx = activeImageContext;
  if (ctx && ctx.pos !== null) {
    const { tr } = editorInstance.state;
    const node = editorInstance.state.doc.nodeAt(ctx.pos);
    if (node) {
      const nextAttrs = ctx.isInline
        ? { ...node.attrs, src, alt }
        : { ...node.attrs, src, alt, caption: syntax === 'hugo-figure' ? caption : '', syntax };
      tr.setNodeMarkup(ctx.pos, undefined, nextAttrs);
      editorInstance.view.dispatch(tr);
    }
  } else {
    editorInstance
      .chain()
      .focus()
      .insertContent({
        type: 'imageBlock',
        attrs: {
          blockId: generateBlockId(),
          src,
          alt,
          caption: syntax === 'hugo-figure' ? caption : '',
          syntax,
        },
      })
      .run();
  }
  closeEditorPopovers();
}

function deleteImageFromPopover() {
  if (!editorInstance || editorInstance.isDestroyed || !activeImageContext || activeImageContext.pos === null) {
    closeEditorPopovers();
    return;
  }
  const { pos } = activeImageContext;
  const node = editorInstance.state.doc.nodeAt(pos);
  if (node) {
    const tr = editorInstance.state.tr.delete(pos, pos + node.nodeSize);
    editorInstance.view.dispatch(tr);
  }
  closeEditorPopovers();
}

// ---------------------------------------------------------------------------
// Toolbar Wiring & Accessible Roving Tabindex Fallback
// ---------------------------------------------------------------------------

function installToolbarRovingTabindexFallback(bar) {
  if (!bar || 'focusGroup' in HTMLElement.prototype) return;
  const getItems = () =>
    Array.from(bar.querySelectorAll('button:not([hidden]):not(.hidden), select:not([hidden]):not(.hidden)'));

  const initTabStops = () => {
    const items = getItems();
    items.forEach((el, idx) => {
      el.tabIndex = idx === 0 ? 0 : -1;
    });
  };
  initTabStops();

  bar.addEventListener('focusin', (e) => {
    const items = getItems();
    if (items.includes(e.target)) {
      items.forEach((el) => {
        el.tabIndex = el === e.target ? 0 : -1;
      });
    }
  });

  bar.addEventListener('keydown', (e) => {
    const items = getItems();
    const curIdx = items.indexOf(document.activeElement);
    if (curIdx < 0) return;
    const rtl = getComputedStyle(bar).direction === 'rtl';
    let nextIdx = -1;
    if (e.key === 'ArrowRight') nextIdx = (curIdx + (rtl ? -1 : 1) + items.length) % items.length;
    else if (e.key === 'ArrowLeft') nextIdx = (curIdx + (rtl ? 1 : -1) + items.length) % items.length;
    else if (e.key === 'Home') nextIdx = 0;
    else if (e.key === 'End') nextIdx = items.length - 1;
    else return;

    e.preventDefault();
    items.forEach((el, i) => {
      el.tabIndex = i === nextIdx ? 0 : -1;
    });
    items[nextIdx]?.focus();
  });
}

let toolbarBound = false;

export function bindEditorToolbarAndPopovers() {
  if (toolbarBound) return;
  toolbarBound = true;

  const bar = document.getElementById('editor-format-toolbar');
  if (bar) {
    installToolbarRovingTabindexFallback(bar);
    // Keep editor selection intact when clicking toolbar buttons
    bar.addEventListener('mousedown', (e) => {
      if (e.target.closest('button')) {
        e.preventDefault();
      }
    });
  }

  const on = (id, fn) => {
    document.getElementById(id)?.addEventListener('click', (e) => {
      if (e.currentTarget.getAttribute('aria-disabled') === 'true') return;
      fn(e);
    });
  };

  document.getElementById('fmt-block-type')?.addEventListener('change', (e) => {
    if (!editorInstance || editorInstance.isDestroyed) return;
    const v = e.target.value;
    const chain = editorInstance.chain().focus();
    if (v === 'paragraph') chain.setParagraph().run();
    else if (v === 'h1') chain.setHeading({ level: 1 }).run();
    else if (v === 'h2') chain.setHeading({ level: 2 }).run();
    else if (v === 'h3') chain.setHeading({ level: 3 }).run();
    else if (v === 'h4') chain.setHeading({ level: 4 }).run();
  });

  on('fmt-btn-bold', () => editorInstance?.chain().focus().toggleBold().run());
  on('fmt-btn-italic', () => editorInstance?.chain().focus().toggleItalic().run());
  on('fmt-btn-strike', () => editorInstance?.chain().focus().toggleStrike().run());
  on('fmt-btn-code', () => editorInstance?.chain().focus().toggleCode().run());
  on('fmt-btn-bullet-list', () => editorInstance?.chain().focus().toggleBulletList().run());
  on('fmt-btn-ordered-list', () => editorInstance?.chain().focus().toggleOrderedList().run());
  on('fmt-btn-task-list', () => editorInstance?.chain().focus().toggleTaskList().run());
  on('fmt-btn-blockquote', () => editorInstance?.chain().focus().toggleBlockquote().run());
  on('fmt-btn-callout', () => {
    if (!editorInstance) return;
    if (editorInstance.isActive('callout')) {
      editorInstance.chain().focus().lift('callout').run();
    } else {
      editorInstance.chain().focus().wrapIn('callout', { kind: 'NOTE', blockId: generateBlockId() }).run();
    }
  });
  on('fmt-btn-link', (e) => openLinkPopoverFromToolbar(e.currentTarget));
  on('fmt-btn-image', (e) => openImagePopover({ anchorEl: e.currentTarget }));
  on('fmt-btn-code-block', () => editorInstance?.chain().focus().toggleCodeBlock().run());
  on('fmt-btn-table', () =>
    editorInstance?.chain().focus().insertTable({ rows: 3, cols: 3, withHeaderRow: true }).run()
  );
  on('fmt-btn-hr', () => editorInstance?.chain().focus().setHorizontalRule().run());

  // Contextual Table Actions
  on('fmt-btn-tbl-add-row', () => editorInstance?.chain().focus().addRowAfter().run());
  on('fmt-btn-tbl-add-col', () => editorInstance?.chain().focus().addColumnAfter().run());
  on('fmt-btn-tbl-del-row', () => editorInstance?.chain().focus().deleteRow().run());
  on('fmt-btn-tbl-del-col', () => editorInstance?.chain().focus().deleteColumn().run());
  on('fmt-btn-tbl-del', () => editorInstance?.chain().focus().deleteTable().run());

  // Editorial & AI Actions for active paragraph/selection
  on('fmt-btn-block-diag', (e) => {
    const bid = getActiveEditorBlockId();
    const block = state.blocks.find((b) => b.id === bid);
    if (!block) return;
    const diag = computeBlockDiagnostics(block);
    if (diag) editorCallbacks.onShowBlockDiag?.(e.currentTarget, block, diag);
  });
  on('fmt-btn-comment', (e) => {
    const bid = getActiveEditorBlockId();
    if (!bid) return;
    editorCallbacks.onOpenComment?.(bid, e.currentTarget, getActiveEditorSelectionText());
  });
  on('fmt-btn-ai-rewrite', () => {
    const bid = getActiveEditorBlockId();
    if (!bid) return;
    editorCallbacks.onOpenAiRewrite?.(bid, getActiveEditorSelectionText());
  });
  on('fmt-btn-tourney', () => {
    const bid = getActiveEditorBlockId();
    if (!bid) return;
    editorCallbacks.onLaunchTournament?.(bid);
  });
  on('fmt-btn-attach-context', () => {
    const bid = getActiveEditorBlockId();
    editorCallbacks.onAttachContext?.(bid, getActiveEditorSelectionText());
  });
  on('fmt-btn-send-chat', () => {
    const bid = getActiveEditorBlockId();
    if (!bid) return;
    editorCallbacks.onSendToChat?.(bid, getActiveEditorSelectionText());
  });

  // Link Popover events (IME-safe Enter)
  const linkKindSel = document.getElementById('link-pop-kind');
  linkKindSel?.addEventListener('change', () => {
    const isHugo = linkKindSel.value === 'ref' || linkKindSel.value === 'relref';
    setHidden('link-pop-lang-row', !isHugo);
    const urlIn = document.getElementById('link-pop-url');
    if (urlIn) urlIn.placeholder = isHugo ? '/posts/my-post or sibling.md#section' : 'https://… or ./other.md';
  });
  document.getElementById('editor-link-popover')?.addEventListener('keydown', (e) => {
    if (e.key === 'Escape') {
      e.preventDefault();
      closeEditorPopovers();
    } else if (e.key === 'Enter') {
      if (isImeComposingEvent(e)) return;
      e.preventDefault();
      applyLinkPopover();
    }
  });
  document.getElementById('btn-link-pop-apply')?.addEventListener('click', applyLinkPopover);
  document.getElementById('btn-link-pop-remove')?.addEventListener('click', removeLinkFromPopover);
  document.getElementById('btn-link-pop-cancel')?.addEventListener('click', closeEditorPopovers);
  document.getElementById('btn-link-pop-open')?.addEventListener('click', (e) => {
    const rawVal = activeLinkContext?.rawVal || '';
    if (!rawVal) return;
    const fakeAnchor = document.createElement('a');
    if (/^(https?:\/\/|mailto:)/i.test(rawVal)) {
      fakeAnchor.setAttribute('href', rawVal);
    } else {
      fakeAnchor.setAttribute('data-local-href', rawVal);
    }
    closeEditorPopovers();
    editorCallbacks.onFollowLink?.(e, fakeAnchor);
  });

  // Image Popover events (IME-safe Enter)
  const imgSyntaxSel = document.getElementById('img-pop-syntax');
  imgSyntaxSel?.addEventListener('change', () => {
    setHidden('img-pop-caption-row', imgSyntaxSel.value !== 'hugo-figure');
  });
  document.getElementById('editor-image-popover')?.addEventListener('keydown', (e) => {
    if (e.key === 'Escape') {
      e.preventDefault();
      closeEditorPopovers();
    } else if (e.key === 'Enter') {
      if (isImeComposingEvent(e)) return;
      e.preventDefault();
      applyImagePopover();
    }
  });
  document.getElementById('btn-img-pop-apply')?.addEventListener('click', applyImagePopover);
  document.getElementById('btn-img-pop-delete')?.addEventListener('click', deleteImageFromPopover);
  document.getElementById('btn-img-pop-cancel')?.addEventListener('click', closeEditorPopovers);
}

// ---------------------------------------------------------------------------
// Public Editor Lifecycle & Synchronization API
// ---------------------------------------------------------------------------

export function configureWysiwygCallbacks(callbacks = {}) {
  editorCallbacks = { ...editorCallbacks, ...callbacks };
}

export function isWysiwygActive() {
  return Boolean(editorInstance && !editorInstance.isDestroyed && state.studioMode === 'editor');
}

export function mountOrUpdateWysiwygEditor(options = {}) {
  const host = document.getElementById('wysiwyg-editor-host');
  if (!host) return;
  bindEditorToolbarAndPopovers();
  renderFrontmatterEditorCard();

  const bodyBlocks = state.blocks.filter((b) => b.type !== 'frontmatter');
  const pmContent = bodyBlocks.map(blockToPMNode);
  if (pmContent.length === 0) {
    pmContent.push({ type: 'paragraph', attrs: { blockId: generateBlockId() } });
  }
  const nextDocJSON = { type: 'doc', content: pmContent };

  if (!editorInstance || editorInstance.isDestroyed) {
    isApplyingExternalDoc = true;
    try {
      editorInstance = new Editor({
        element: host,
        content: nextDocJSON,
        extensions: [
          StarterKit.configure({
            link: false,
            heading: { levels: [1, 2, 3, 4, 5, 6] },
          }),
          BlockIdExtension,
          SpeedgrapherLink.configure({
            openOnClick: false,
            autolink: true,
            linkOnPaste: true,
          }),
          Table.configure({ resizable: false }),
          TableRow,
          TableHeader,
          TableCell,
          TaskList,
          TaskItem.configure({ nested: true }),
          InlineImage,
          ImageBlock,
          Callout,
          InlineMath,
          MathBlock,
          RawBlock,
          Placeholder.configure({
            placeholder: 'Start writing in plain English…',
          }),
          SpeedgrapherOverlayExtension,
        ],
        editorProps: {
          attributes: {
            class: 'sg-prosemirror-doc',
            spellcheck: 'true',
            'aria-label': 'Markdown WYSIWYG Editor',
          },
          handleKeyDown(_view, event) {
            if ((event.metaKey || event.ctrlKey) && !event.shiftKey && event.key.toLowerCase() === 'k') {
              event.preventDefault();
              event.stopPropagation();
              openLinkPopoverFromToolbar(document.getElementById('fmt-btn-link'));
              return true;
            }
            return false;
          },
        },
        onUpdate({ editor }) {
          if (isApplyingExternalDoc) return;
          syncPMDocToStateBlocks(editor.state.doc);
          updateFormattingToolbarState();
        },
        onSelectionUpdate() {
          updateFormattingToolbarState();
          const selText = getActiveEditorSelectionText();
          const blockId = getActiveEditorBlockId();
          editorCallbacks.onSelectionChanged?.(blockId, selText);
        },
      });
      snapshotPristineBlocks(editorInstance.state.doc, bodyBlocks);
    } finally {
      isApplyingExternalDoc = false;
    }
    refreshWysiwygOverlays();
    updateFormattingToolbarState();
    return;
  }

  // If editor already mounted, only replace content when forced (open/poll/undo/AI accept/mode switch)
  if (options.forceReload) {
    isApplyingExternalDoc = true;
    try {
      const prevSelFrom = editorInstance.state.selection.from;
      editorInstance.commands.setContent(nextDocJSON, { emitUpdate: false });
      snapshotPristineBlocks(editorInstance.state.doc, bodyBlocks);
      const maxPos = Math.max(1, editorInstance.state.doc.content.size - 1);
      if (options.preserveSelection) {
        editorInstance.commands.setTextSelection(Math.min(prevSelFrom, maxPos));
      }
    } finally {
      isApplyingExternalDoc = false;
    }
  }
  refreshWysiwygOverlays();
  updateFormattingToolbarState();
}

function snapshotPristineBlocks(pmDoc, sourceBlocks) {
  pristineBlockMap.clear();
  const byId = new Map(sourceBlocks.map((b) => [b.id, b]));
  pmDoc.forEach((child) => {
    const id = child.attrs?.blockId;
    const orig = id ? byId.get(id) : null;
    if (orig) {
      pristineBlockMap.set(id, {
        raw: orig.raw,
        canonicalMd: serializeTopLevelNode(child).raw,
      });
    }
  });
}

function syncPMDocToStateBlocks(pmDoc, { emitEdit = true } = {}) {
  const prevById = new Map(state.blocks.map((b) => [b.id, b]));
  const fmBlock = state.blocks.find((b) => b.type === 'frontmatter');
  const nextBlocks = [];
  if (fmBlock) nextBlocks.push(fmBlock);

  pmDoc.forEach((child) => {
    const id = child.attrs?.blockId || generateBlockId();
    const prev = prevById.get(id);
    const serialized = serializeTopLevelNode(child);
    const pristine = pristineBlockMap.get(id);

    // Lossless minimal-diff: if this block was untouched, emit its original Markdown verbatim.
    const raw = pristine && pristine.canonicalMd === serialized.raw ? pristine.raw : serialized.raw;
    if (pristine && pristine.canonicalMd !== serialized.raw) {
      pristineBlockMap.delete(id);
    }

    const reviews = Array.isArray(prev?.reviews) ? prev.reviews : [];
    nextBlocks.push({
      id,
      type: serialized.type,
      level: serialized.level,
      raw,
      startLine: prev?.startLine || 1,
      endLine: prev?.endLine || 1,
      trailingBlankLines: typeof prev?.trailingBlankLines === 'number' ? prev.trailingBlankLines : 1,
      reviews,
      comments: reviews,
      diff: prev && prev.raw === raw ? prev.diff : null,
      tournament: prev && prev.raw === raw ? prev.tournament : null,
      busy: prev?.busy || false,
      busyLabel: prev?.busyLabel || '',
    });
  });

  state.blocks = nextBlocks;
  recomputeBlockLineNumbers();
  const fullMd = serializeBlocksToMarkdown(state.blocks);
  state.metrics.words = countWordsInText(fullMd);

  // Prune any lens spans invalidated by the edit
  state.spans = state.spans.filter((s) => {
    const blk = nextBlocks.find((b) => b.id === s.blockId);
    return blk && isSpanSliceValidForBlock(blk.raw, s.startOffset ?? s.start ?? 0, s.endOffset ?? s.end ?? 0, s.match || s.matchedText);
  });

  if (emitEdit) {
    editorCallbacks.onDocumentEdited?.();
  }
}

export function refreshWysiwygOverlays() {
  if (!editorInstance || editorInstance.isDestroyed) return;
  const tr = editorInstance.state.tr.setMeta(overlayPluginKey, { refresh: true });
  editorInstance.view.dispatch(tr);
  updateFormattingToolbarState();
}

export function applySpanFixInWysiwyg(span) {
  if (!editorInstance || editorInstance.isDestroyed || !span) return false;
  const matchText = span.matchedText || span.match || '';
  if (!matchText || span.replacement === null || span.replacement === undefined) return false;

  let replaced = false;
  editorInstance.state.doc.forEach((child, offset) => {
    if (replaced || child.attrs?.blockId !== span.blockId) return;
    if (span.isWholeBlockReplacement) {
      const replacementNode = blockToPMNode({
        id: span.blockId,
        type: child.type.name === 'heading' ? 'heading' : 'paragraph',
        raw: span.replacement,
      });
      const pmNode = editorInstance.schema.nodeFromJSON(replacementNode);
      const tr = editorInstance.state.tr.replaceWith(offset, offset + child.nodeSize, pmNode);
      editorInstance.view.dispatch(tr);
      replaced = true;
      return;
    }
    const loc = locateMatchInPMNode(child, offset, matchText, span.startOffset ?? span.start ?? 0);
    if (loc) {
      const tr = editorInstance.state.tr.insertText(span.replacement, loc.from, loc.to);
      editorInstance.view.dispatch(tr);
      replaced = true;
    }
  });
  return replaced;
}

export function undoInWysiwyg() {
  if (!editorInstance || editorInstance.isDestroyed) return false;
  const ok = editorInstance.commands.undo();
  updateFormattingToolbarState();
  return ok;
}

export function redoInWysiwyg() {
  if (!editorInstance || editorInstance.isDestroyed) return false;
  const ok = editorInstance.commands.redo();
  updateFormattingToolbarState();
  return ok;
}

export function destroyWysiwygEditor() {
  closeEditorPopovers();
  if (editorInstance && !editorInstance.isDestroyed) {
    editorInstance.destroy();
  }
  editorInstance = null;
  pristineBlockMap.clear();
  updateUndoRedoButtons();
}

export function focusWysiwygEditor() {
  if (editorInstance && !editorInstance.isDestroyed) {
    editorInstance.commands.focus();
  }
}

export function flushWysiwygToBlocks() {
  if (editorInstance && !editorInstance.isDestroyed && state.studioMode === 'editor') {
    syncPMDocToStateBlocks(editorInstance.state.doc, { emitEdit: false });
  }
}

export function reloadWysiwygFromBlocks(preserveSelection = true) {
  if (state.studioMode !== 'editor') return;
  mountOrUpdateWysiwygEditor({ forceReload: true, preserveSelection });
}
