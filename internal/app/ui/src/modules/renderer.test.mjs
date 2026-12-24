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

import assert from 'node:assert/strict';
import { performance } from 'node:perf_hooks';
import test from 'node:test';

import { renderBlockWithAmbientSpans, renderInlineMarkdownTokens } from './renderer.js';

test('renderInlineMarkdownTokens renders standard links, nested badges, parens, Hugo refs, and blocks javascript: URLs', () => {
  const linkHtml = renderInlineMarkdownTokens('See [Go docs](https://go.dev/doc "Official") and [Wiki](https://en.wikipedia.org/wiki/Foo_(bar)).');
  assert.match(linkHtml, /href="https:\/\/go\.dev\/doc"/);
  assert.match(linkHtml, /title="Official"/);
  assert.match(linkHtml, /href="https:\/\/en\.wikipedia\.org\/wiki\/Foo_\(bar\)"/);

  const codeLink = renderInlineMarkdownTokens('Run [`go test`](https://go.dev/ref/mod) now.');
  assert.match(codeLink, /<a class="inline-link" href="https:\/\/go\.dev\/ref\/mod"[^>]*><code class="inline-code">go test<\/code><\/a>/);

  const badgeLink = renderInlineMarkdownTokens('[![CI](https://example.com/ci.svg)](https://example.com/actions)');
  assert.match(badgeLink, /href="https:\/\/example\.com\/actions"/);
  assert.match(badgeLink, /External image: CI/);

  const hugoLink = renderInlineMarkdownTokens('[Guide]({{< ref "guide.md" >}})');
  assert.match(hugoLink, /hugo-ref-link/);
  assert.match(hugoLink, /data-hugo-ref="guide\.md"/);

  const xssLink = renderInlineMarkdownTokens('[Click](javascript:alert(1))');
  assert.equal(xssLink, 'Click');
});

test('renderInlineMarkdownTokens handles pathological ReDoS inputs in linear time (< 50 ms) (CWE-1333)', () => {
  const payloads = [
    ['50k open brackets', '['.repeat(50000)],
    ['50k image brackets', '!['.repeat(50000)],
    ['bracket + 20k backticks', '[' + '`'.repeat(20000)],
    ['20k unclosed link opens', '[a]('.repeat(20000)],
    ['bracket + 10k nested images without close', '[' + '![a](b)'.repeat(10000)],
    ['long label + 50k open parens', '[' + 'a'.repeat(50000) + '](' + '('.repeat(50000)],
  ];

  for (const [label, input] of payloads) {
    const start = performance.now();
    const out = renderInlineMarkdownTokens(input);
    const elapsedMs = performance.now() - start;
    assert.ok(typeof out === 'string' && out.length > 0, `${label}: expected non-empty output`);
    assert.ok(
      elapsedMs < 50,
      `${label}: took ${elapsedMs.toFixed(2)} ms (must stay under 50 ms to prevent CWE-1333 ReDoS)`
    );
  }
});

test('renderBlockWithAmbientSpans preserves literal $ replacement patterns in list continuation lines', () => {
  const html = renderBlockWithAmbientSpans({
    type: 'list',
    raw: "- First item\n  continuation with `$&` and `$$` and `$'` literal tokens",
  });
  assert.ok(html.includes('$&amp;'), `expected literal $& in output, got: ${html}`);
  assert.ok(html.includes('$$'), `expected literal $$ in output, got: ${html}`);
  assert.ok(html.includes("$'"), `expected literal $' in output, got: ${html}`);
  assert.ok(!html.includes('</li></li>'), `unexpected duplicated closing tag in output: ${html}`);
});
