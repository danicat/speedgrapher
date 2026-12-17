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
import { createHash } from 'node:crypto';
import fs from 'node:fs';
import http from 'node:http';
import os from 'node:os';
import path from 'node:path';
import test from 'node:test';

import { ensureBinary, mapPlatform, parseChecksums, parseRepoSlug } from './launch.mjs';

function makeTempPlugin(version = '0.16.4') {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), 'sg-launch-test-'));
  fs.mkdirSync(path.join(root, 'bin'), { recursive: true });
  fs.writeFileSync(
    path.join(root, 'plugin.json'),
    JSON.stringify({
      name: 'speedgrapher',
      version,
      repository: 'https://github.com/danicat/speedgrapher',
    })
  );
  return root;
}

test('mapPlatform and parseRepoSlug handle standard targets', () => {
  assert.deepEqual(mapPlatform('darwin', 'arm64'), { goos: 'darwin', goarch: 'arm64', ext: '' });
  assert.deepEqual(mapPlatform('win32', 'x64'), { goos: 'windows', goarch: 'amd64', ext: '.exe' });
  assert.deepEqual(parseRepoSlug('https://github.com/danicat/speedgrapher'), {
    owner: 'danicat',
    repo: 'speedgrapher',
  });
  const cs = parseChecksums(`${'a'.repeat(64)}  speedgrapher-darwin-arm64\n`);
  assert.equal(cs.get('speedgrapher-darwin-arm64'), 'a'.repeat(64));
});

test('local dev binary wins with zero network traffic', async () => {
  const root = makeTempPlugin();
  const devBin = path.join(root, 'bin', 'speedgrapher');
  fs.writeFileSync(devBin, '#!/bin/sh\n');
  const resolved = await ensureBinary({
    pluginRoot: root,
    platform: 'darwin',
    arch: 'arm64',
    fetchImpl: () => {
      throw new Error('network should not be called');
    },
  });
  assert.equal(resolved, devBin);
});

test('first-run bootstrap verifies SHA-256, caches atomically, and prunes old versions', async () => {
  const root = makeTempPlugin('0.17.0');
  const oldCached = path.join(root, 'bin', 'speedgrapher-v0.16.4-darwin-arm64');
  fs.writeFileSync(oldCached, 'old');

  const payload = Buffer.from('#!/bin/sh\necho ok\n');
  const sha = createHash('sha256').update(payload).digest('hex');

  const server = http.createServer((req, res) => {
    if (req.url === '/checksums.txt') {
      res.writeHead(200, { 'Content-Type': 'text/plain' });
      res.end(`${sha}  speedgrapher-darwin-arm64\n`);
      return;
    }
    if (req.url === '/speedgrapher-darwin-arm64') {
      res.writeHead(200, { 'Content-Type': 'application/octet-stream' });
      res.end(payload);
      return;
    }
    res.writeHead(404);
    res.end('not found');
  });

  await new Promise((resolve) => server.listen(0, '127.0.0.1', resolve));
  const { port } = server.address();
  try {
    const resolved = await ensureBinary({
      pluginRoot: root,
      platform: 'darwin',
      arch: 'arm64',
      releaseBaseUrl: `http://127.0.0.1:${port}`,
    });
    assert.equal(resolved, path.join(root, 'bin', 'speedgrapher-v0.17.0-darwin-arm64'));
    assert.deepEqual(fs.readFileSync(resolved), payload);
    assert.equal(fs.existsSync(oldCached), false);
  } finally {
    await new Promise((resolve) => server.close(resolve));
  }
});

test('bootstrap fails fast on SHA-256 mismatch and leaves no binary behind', async () => {
  const root = makeTempPlugin('0.17.0');
  const server = http.createServer((req, res) => {
    if (req.url === '/checksums.txt') {
      res.writeHead(200, { 'Content-Type': 'text/plain' });
      res.end(`${'0'.repeat(64)}  speedgrapher-linux-amd64\n`);
      return;
    }
    if (req.url === '/speedgrapher-linux-amd64') {
      res.writeHead(200, { 'Content-Type': 'application/octet-stream' });
      res.end(Buffer.from('corrupted-payload'));
      return;
    }
    res.writeHead(404);
    res.end();
  });

  await new Promise((resolve) => server.listen(0, '127.0.0.1', resolve));
  const { port } = server.address();
  try {
    await assert.rejects(
      ensureBinary({
        pluginRoot: root,
        platform: 'linux',
        arch: 'x64',
        releaseBaseUrl: `http://127.0.0.1:${port}`,
      }),
      /SHA-256 mismatch/
    );
    assert.deepEqual(fs.readdirSync(path.join(root, 'bin')), []);
  } finally {
    await new Promise((resolve) => server.close(resolve));
  }
});
