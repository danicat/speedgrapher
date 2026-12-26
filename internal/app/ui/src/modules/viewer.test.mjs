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
  MAX_HOST_FILE_BYTES,
  decodeHostResourceMarkdown,
  isAntigravityFileUri,
  readHostFileResource,
  setMcpAppInstance,
  writeHostFileResource,
} from './api.js';

test('isAntigravityFileUri accepts opaque antigravity-file:// URIs and rejects disk/web URIs', () => {
  assert.equal(isAntigravityFileUri('antigravity-file://550e8400-e29b-41d4-a716-446655440000/README.md'), true);
  assert.equal(isAntigravityFileUri('file:///Users/demo/README.md'), false);
  assert.equal(isAntigravityFileUri('/Users/demo/README.md'), false);
  assert.equal(isAntigravityFileUri('https://example.com/README.md'), false);
  assert.equal(isAntigravityFileUri(''), false);
});

test('decodeHostResourceMarkdown decodes UTF-8 base64 blobs and enforces 10 MiB ceiling', () => {
  const sample = '# Olá Speedgrapher\n\nCafé & markdown ✨\n';
  const b64 = Buffer.from(sample, 'utf8').toString('base64');
  assert.equal(decodeHostResourceMarkdown([{ uri: 'antigravity-file://id/doc.md', blob: b64 }]), sample);

  // Enforce ceiling with plain-English error
  const oversized = Buffer.alloc(1024, 65).toString('base64');
  assert.throws(
    () => decodeHostResourceMarkdown([{ uri: 'antigravity-file://id/big.md', blob: oversized }], 512),
    /exceeds Speedgrapher's 10 MB Markdown viewer limit/
  );

  // Empty contents fail fast
  assert.throws(
    () => decodeHostResourceMarkdown([]),
    /Could not read this Markdown file from Antigravity/
  );
});

test('readHostFileResource reads opaque antigravity-file:// via resources/read without disk tools', async () => {
  const calls = [];
  const sample = '# Viewer Test\n\nHello from opaque host resource.\n';
  setMcpAppInstance({
    readServerResource: async ({ uri }) => {
      calls.push({ method: 'resources/read', uri });
      return {
        contents: [{ uri, mimeType: 'text/markdown', blob: Buffer.from(sample, 'utf8').toString('base64') }],
      };
    },
    callServerTool: async () => {
      throw new Error('Must never call server disk tools for antigravity-file:// read');
    },
  });

  const md = await readHostFileResource('antigravity-file://uuid-1/test.md');
  assert.equal(md, sample);
  assert.deepEqual(calls, [{ method: 'resources/read', uri: 'antigravity-file://uuid-1/test.md' }]);
  setMcpAppInstance(null);
});

test('writeHostFileResource writes UTF-8 text via com.google.antigravity/resources/write and enforces 10 MiB limit', async () => {
  const requests = [];
  setMcpAppInstance({
    request: async (req) => {
      requests.push(req);
      return { ok: true };
    },
  });

  await writeHostFileResource('antigravity-file://uuid-2/notes.md', '# Updated\n');
  assert.equal(requests.length, 1);
  assert.equal(requests[0].method, 'com.google.antigravity/resources/write');
  assert.deepEqual(requests[0].params, {
    uri: 'antigravity-file://uuid-2/notes.md',
    text: '# Updated\n',
  });

  await assert.rejects(
    () => writeHostFileResource('file:///tmp/bad.md', 'nope'),
    /Only opaque antigravity-file:\/\/ resources/
  );

  // Confirm MAX_HOST_FILE_BYTES is exactly 10 MiB
  assert.equal(MAX_HOST_FILE_BYTES, 10 * 1024 * 1024);
  setMcpAppInstance(null);
});
