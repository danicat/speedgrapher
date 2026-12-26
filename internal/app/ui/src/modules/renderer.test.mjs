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

import {
  parseFrontmatterData,
  renderBlockWithAmbientSpans,
  renderInlineMarkdownTokens,
} from './renderer.js';
import { formatReviewCommentHtml, isOnlyHtmlComments } from './markdown.js';
import { validateLocalHostOpenPath } from './api.js';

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

test('renderInlineMarkdownTokens handles pathological ReDoS inputs in linear time (< 250 ms) (CWE-1333)', () => {
  // Warm up V8 JIT so cold-start compilation on shared CI vCPUs does not cause timing flakes.
  renderInlineMarkdownTokens('['.repeat(500));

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
      elapsedMs < 250,
      `${label}: took ${elapsedMs.toFixed(2)} ms (must stay under 250 ms to prevent CWE-1333 ReDoS)`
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

test('parseFrontmatterData blocks __proto__, constructor, and prototype pollution (YAML & TOML)', () => {
  const yamlRes = parseFrontmatterData('---\ntitle: Safe\n__proto__: polluted\nconstructor: bad\nmetadata:\n  __proto__: nested\n  author: Ada\n---\n');
  assert.equal(Object.getPrototypeOf(yamlRes.data), null);
  assert.equal(yamlRes.data.title, 'Safe');
  assert.equal(yamlRes.data.metadata.author, 'Ada');
  assert.equal(({}).polluted, undefined);
  assert.equal('__proto__' in yamlRes.data, false);
  assert.equal('constructor' in yamlRes.data, false);

  const tomlRes = parseFrontmatterData('+++\ntitle = "Safe"\n__proto__ = "polluted"\nprototype = "bad"\n+++\n');
  assert.equal(Object.getPrototypeOf(tomlRes.data), null);
  assert.equal(tomlRes.data.title, 'Safe');
  assert.equal('__proto__' in tomlRes.data, false);
  assert.equal('prototype' in tomlRes.data, false);
});

test('formatReviewCommentHtml prevents HTML comment breakout in id, quote, ts, and text (157d06e7)', () => {
  const out = formatReviewCommentHtml({
    id: 'rev-1--><script>alert(1)</script>',
    quote: 'hello --><img src=x onerror=alert(1)>',
    ts: '2026-01-01-->evil',
    text: 'fix this --> now',
  });
  assert.equal(out.indexOf('-->'), out.length - 3, `comment broke out prematurely: ${out}`);
});

test('isOnlyHtmlComments runs in linear time on pathological unclosed comments (5baae19a)', () => {
  const input = '<!-- a --> '.repeat(20000) + '<!-- unclosed';
  const start = performance.now();
  assert.equal(isOnlyHtmlComments(input), false);
  assert.ok(performance.now() - start < 100);
  assert.equal(isOnlyHtmlComments('<!-- one -->\n<!-- two -->'), true);
});

test('validateLocalHostOpenPath confines file:// and local paths inside allowedRoot (471a2a76 / ac0a2aed)', () => {
  assert.equal(validateLocalHostOpenPath('/repo/docs/guide.go', '/repo'), '/repo/docs/guide.go');
  assert.equal(validateLocalHostOpenPath('file:///repo/docs/guide.go', '/repo'), '/repo/docs/guide.go');
  assert.equal(validateLocalHostOpenPath('file://attacker.example/repo/a.go', '/repo'), null);
  assert.equal(validateLocalHostOpenPath('/repo/../etc/passwd', '/repo'), null);
  assert.equal(validateLocalHostOpenPath('/repo/%2e%2e/etc/passwd', '/repo'), null);
  assert.equal(validateLocalHostOpenPath('\\\\attacker.example\\share\\a.go', '/repo'), null);
});
