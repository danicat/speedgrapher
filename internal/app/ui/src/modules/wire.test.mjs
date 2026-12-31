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

import test from 'node:test';
import assert from 'node:assert/strict';
import {
  RAW_MARKDOWN_NOISE_RE,
  formatAgentEnvelope,
  buildSpeedgrapherEnvelope,
  assertPlainTextEnvelope,
} from './wire.js';

test('canonical wire envelope emits strict plain text with zero raw Markdown syntax', () => {
  const text = buildSpeedgrapherEnvelope({
    filePath: '/Users/dev/blog/content/posts/mcp-rebirth/index.md',
    note: 'Tighten the opening lead and cut jargon before publishing.',
    includeLineRanges: true,
    includeReviewNotes: true,
    reviewItems: [
      {
        startLine: 14,
        endLine: 18,
        quote: '**synergistic** `paradigm`',
        text: 'Replace with a concrete example.',
      },
      {
        startLine: 41,
        endLine: 44,
        quote: '',
        text: 'Cite SEP-1865 stable date (2026-01-26).',
      },
    ],
  });

  assert.equal(RAW_MARKDOWN_NOISE_RE.test(text), false, text);
  assert.equal(assertPlainTextEnvelope(text), true);
  assert.match(text, /^\[Speedgrapher · Review Notes \(2\)\]/);
  assert.match(text, /File: \/Users\/dev\/blog\/content\/posts\/mcp-rebirth\/index\.md/);
  assert.match(text, /Target: 2 inline review comments/);
  assert.match(text, /1\. Lines 14-18 \(quoting "synergistic paradigm"\): Replace with a concrete example\./);
  assert.match(text, /2\. Lines 41-44: Cite SEP-1865 stable date \(2026-01-26\)\./);
});

test('selection excerpt strips fenced code blocks, headings, bold, and backticks', () => {
  const text = buildSpeedgrapherEnvelope({
    filePath: '/Users/dev/docs/guide.md',
    note: 'Check `func main()` and **error handling**',
    includeLineRanges: true,
    includeSelection: true,
    selection: {
      startLine: 10,
      endLine: 22,
      quote: '### Example\n```go\nfunc main() {}\n```\nUse **plain** `code`.',
    },
  });

  assert.equal(RAW_MARKDOWN_NOISE_RE.test(text), false, text);
  assert.equal(assertPlainTextEnvelope(text), true);
  assert.match(text, /^\[Speedgrapher · Selection\]/);
  assert.match(text, /Target: Lines 10-22/);
  assert.match(text, /func main\(\) \{\}/);
});

test('file pointer mode never dumps full document inline', () => {
  const text = buildSpeedgrapherEnvelope({
    filePath: '/Users/dev/blog/README.md',
    note: '',
    includeReviewNotes: false,
    includeSelection: false,
  });

  assert.equal(RAW_MARKDOWN_NOISE_RE.test(text), false, text);
  assert.match(text, /^\[Speedgrapher · Document Pointer\]/);
  assert.match(text, /File: \/Users\/dev\/blog\/README\.md/);
  assert.match(text, /Target: File pointer only/);
  assert.equal(text.includes('Context:'), false);
});

test('assertPlainTextEnvelope throws when raw Markdown syntax slips in', () => {
  assert.throws(() => assertPlainTextEnvelope('### Heading\nBody'), /forbidden raw Markdown/);
  assert.throws(() => assertPlainTextEnvelope('**Bold** text'), /forbidden raw Markdown/);
  assert.throws(() => assertPlainTextEnvelope('```md\ncode\n```'), /forbidden raw Markdown/);
  assert.throws(() => assertPlainTextEnvelope('Inline `code` here'), /forbidden raw Markdown/);
  assert.equal(
    assertPlainTextEnvelope(
      formatAgentEnvelope({
        contextType: 'Selection',
        filePath: '/tmp/a.md',
        target: 'Lines 1-2',
        contextLines: ['Plain text line.'],
      })
    ),
    true
  );
});

test('Worktree line is emitted ONLY for linked worktrees', () => {
  const linked = buildSpeedgrapherEnvelope({
    filePath: '/Users/dev/.gemini/antigravity/worktrees/speedgrapher/feat-ui/README.md',
    worktree: { isLinked: true, branch: 'feat-ui', repo: 'speedgrapher' },
    note: 'Review the intro.',
  });
  assert.equal(assertPlainTextEnvelope(linked), true);
  assert.match(linked, /^Worktree: feat-ui \(linked\)$/m);

  const primary = buildSpeedgrapherEnvelope({
    filePath: '/Users/dev/projects/speedgrapher/README.md',
    worktree: { isLinked: false, branch: 'main', repo: 'speedgrapher' },
    note: 'Review the intro.',
  });
  assert.equal(assertPlainTextEnvelope(primary), true);
  assert.equal(primary.includes('Worktree:'), false);

  const none = buildSpeedgrapherEnvelope({
    filePath: '/Users/dev/projects/speedgrapher/README.md',
  });
  assert.equal(none.includes('Worktree:'), false);
});

test('canonical pointer rule never mixes File: and Resource: for scratch drafts', () => {
  const scratch = formatAgentEnvelope({
    contextType: 'Scratch Draft',
    note: 'Tighten the opening.',
    resourceUri: 'speedgrapher://scratch/sess-1/untitled.md',
    contextLines: ['Draft intro paragraph.'],
  });
  assert.equal(assertPlainTextEnvelope(scratch), true);
  assert.match(scratch, /^Resource: speedgrapher:\/\/scratch\/sess-1\/untitled\.md$/m);
  assert.equal(scratch.includes('File:'), false);

  const disk = formatAgentEnvelope({
    contextType: 'Document Pointer',
    filePath: '/Users/dev/docs/post.md',
    resourceUri: 'speedgrapher://scratch/sess-1/untitled.md',
  });
  assert.match(disk, /^File: \/Users\/dev\/docs\/post\.md$/m);
  assert.equal(disk.includes('Resource:'), false);
});

test('host file resourceUri emits Resource pointer without File fallback', () => {
  const text = buildSpeedgrapherEnvelope({
    filePath: '',
    resourceUri: 'antigravity-file:///Users/dev/docs/plan.md',
    note: 'Tighten the summary.',
  });
  assert.equal(assertPlainTextEnvelope(text), true);
  assert.match(text, /^Resource: antigravity-file:\/\/\/Users\/dev\/docs\/plan\.md$/m);
  assert.match(text, /^Target: Resource pointer only$/m);
  assert.equal(text.includes('File:'), false);
});
