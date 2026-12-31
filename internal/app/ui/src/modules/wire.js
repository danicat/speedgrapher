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

// Canonical plain-text human-to-agent wire envelope for Antigravity Studio UI.
// Never emits raw Markdown headings (###), bold (**), fenced blocks (```), or backticks (`).

export const MAX_WIRE_EXCERPT_CHARS = 1200;

export const RAW_MARKDOWN_NOISE_RE = /^###|\*\*|```|`/m;

/**
 * Strips raw Markdown framing characters so excerpts render cleanly as plain text
 * in chat turns without breaking fences or emitting literal Markdown syntax.
 */
export function sanitizePlainTextSegment(raw, maxChars = MAX_WIRE_EXCERPT_CHARS) {
  let s = String(raw || '').replace(/\r\n/g, '\n');
  // Strip fenced code delimiter lines while preserving inner code lines
  s = s.replace(/^[ \t]*`{3,}[^\n]*$/gm, '');
  // Strip ATX heading hashes at line start
  s = s.replace(/^[ \t]*#{1,6}[ \t]+/gm, '');
  // Strip bold markers and inline backticks
  s = s.replace(/\*\*/g, '');
  s = s.replace(/`/g, '');
  // Collapse excessive blank lines
  s = s.replace(/\n{3,}/g, '\n\n').trim();
  if (maxChars > 0 && s.length > maxChars) {
    s = `${s.slice(0, maxChars - 1).trimEnd()}…`;
  }
  return s;
}

/**
 * Formats the canonical plain-text envelope shared across sendMessage and updateModelContext:
 *
 * [Speedgrapher · <Context Type>]
 * <User note verbatim, omitted if empty>
 *
 * File: <absPath>
 * Target: <lines or N inline review comments>
 *
 * Context:
 * <bounded excerpt or numbered review comments>
 */
export function formatAgentEnvelope({
  appName = 'Speedgrapher',
  contextType = 'Document Pointer',
  note = '',
  filePath = '',
  worktree = null,
  resourceUri = '',
  target = '',
  contextLines = [],
} = {}) {
  const cleanType = sanitizePlainTextSegment(contextType, 80) || 'Document Pointer';
  const lines = [`[${appName} · ${cleanType}]`];

  const cleanNote = sanitizePlainTextSegment(note, 2000);
  if (cleanNote) {
    lines.push(cleanNote);
  }

  const meta = [];
  const cleanFile = sanitizePlainTextSegment(filePath, 500);
  const cleanResource = sanitizePlainTextSegment(resourceUri, 500);
  // One canonical pointer by file ownership: never mix File: and Resource: for the same item.
  if (cleanFile) {
    meta.push(`File: ${cleanFile}`);
    if (worktree?.isLinked && worktree?.branch) {
      const cleanBranch = sanitizePlainTextSegment(worktree.branch, 120);
      if (cleanBranch) {
        meta.push(`Worktree: ${cleanBranch} (linked)`);
      }
    }
  } else if (cleanResource) {
    meta.push(`Resource: ${cleanResource}`);
  } else {
    meta.push('File: unsaved draft in Speedgrapher');
  }
  const cleanTarget = sanitizePlainTextSegment(target, 240);
  if (cleanTarget) {
    meta.push(`Target: ${cleanTarget}`);
  }

  lines.push('', ...meta);

  const normalizedContext = Array.isArray(contextLines)
    ? contextLines
        .map((line) => sanitizePlainTextSegment(line, MAX_WIRE_EXCERPT_CHARS))
        .filter(Boolean)
    : sanitizePlainTextSegment(contextLines, MAX_WIRE_EXCERPT_CHARS)
      ? [sanitizePlainTextSegment(contextLines, MAX_WIRE_EXCERPT_CHARS)]
      : [];

  if (normalizedContext.length > 0) {
    lines.push('', 'Context:', ...normalizedContext);
  }

  return lines.join('\n');
}

/**
 * Builds a Speedgrapher envelope from active Zone 4 context chips.
 * Strictly never dumps full document content inline: idle mode emits a File pointer only.
 */
export function buildSpeedgrapherEnvelope({
  filePath = '',
  worktree = null,
  resourceUri = '',
  note = '',
  includeLineRanges = true,
  includeReviewNotes = false,
  reviewItems = [],
  includeSelection = false,
  selection = null,
} = {}) {
  const hasNotes = includeReviewNotes && Array.isArray(reviewItems) && reviewItems.length > 0;
  const hasSelection = includeSelection && selection && (selection.quote || selection.excerpt);

  const contextLines = [];
  let contextType = 'Document Pointer';
  let target = !filePath && resourceUri ? 'Resource pointer only' : 'File pointer only';

  if (hasNotes && hasSelection) {
    contextType = `Review Notes (${reviewItems.length}) + Selection`;
    const selScope =
      includeLineRanges && selection.startLine
        ? `Lines ${selection.startLine}-${selection.endLine || selection.startLine}`
        : 'active passage';
    target = `${reviewItems.length} inline review comment${reviewItems.length === 1 ? '' : 's'} + ${selScope}`;
  } else if (hasNotes) {
    contextType = `Review Notes (${reviewItems.length})`;
    target = `${reviewItems.length} inline review comment${reviewItems.length === 1 ? '' : 's'}`;
  } else if (hasSelection) {
    contextType = selection.quote ? 'Selection' : 'Active Passage';
    target =
      includeLineRanges && selection.startLine
        ? `Lines ${selection.startLine}-${selection.endLine || selection.startLine}`
        : 'Selected passage';
  }

  if (hasNotes) {
    reviewItems.forEach((item, idx) => {
      const loc =
        includeLineRanges && item.startLine
          ? `Lines ${item.startLine}-${item.endLine || item.startLine}`
          : `Comment ${idx + 1}`;
      const quoteStr = item.quote ? ` (quoting "${sanitizePlainTextSegment(item.quote, 120)}")` : '';
      const textStr = sanitizePlainTextSegment(item.text, 400);
      contextLines.push(`${idx + 1}. ${loc}${quoteStr}: ${textStr}`);
    });
  }

  if (hasSelection) {
    const excerpt = sanitizePlainTextSegment(selection.quote || selection.excerpt, MAX_WIRE_EXCERPT_CHARS);
    if (excerpt) {
      contextLines.push(excerpt);
    }
  }

  return formatAgentEnvelope({
    appName: 'Speedgrapher',
    contextType,
    note,
    filePath,
    worktree,
    resourceUri,
    target,
    contextLines,
  });
}

/**
 * Contract helper asserting zero raw Markdown syntax noise in outgoing envelopes.
 */
export function assertPlainTextEnvelope(envelope) {
  if (typeof envelope !== 'string' || !envelope.trim()) {
    throw new Error('Envelope must be a non-empty string');
  }
  if (RAW_MARKDOWN_NOISE_RE.test(envelope)) {
    throw new Error(`Envelope contains forbidden raw Markdown syntax:\n${envelope}`);
  }
  return true;
}
