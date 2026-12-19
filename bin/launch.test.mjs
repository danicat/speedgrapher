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

import {
  ensureBinary,
  extractDataDirArg,
  findCachedBinary,
  mapPlatform,
  parseChecksums,
  parseRepoSlug,
  pruneOldCachedBinaries,
  resolveCacheDir,
} from './launch.mjs';

function makeTempPlugin(version = '0.17.0') {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), 'sg-launch-root-'));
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

function chmodRecursive(dir, fileMode, dirMode) {
  for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
    const full = path.join(dir, entry.name);
    if (entry.isDirectory()) {
      chmodRecursive(full, fileMode, dirMode);
      fs.chmodSync(full, dirMode);
    } else {
      fs.chmodSync(full, fileMode);
    }
  }
  fs.chmodSync(dir, dirMode);
}

function startReleaseServer(assetName, payload, overrideSha = null) {
  const sha = overrideSha || createHash('sha256').update(payload).digest('hex');
  let requests = 0;
  const server = http.createServer((req, res) => {
    requests++;
    if (req.url === '/checksums.txt') {
      res.writeHead(200, { 'Content-Type': 'text/plain' });
      res.end(`${sha}  ${assetName}\n`);
      return;
    }
    if (req.url === `/${assetName}`) {
      res.writeHead(200, { 'Content-Type': 'application/octet-stream' });
      res.end(payload);
      return;
    }
    res.writeHead(404);
    res.end('not found');
  });
  return {
    server,
    getRequests: () => requests,
    listen: () =>
      new Promise((resolve) => {
        server.listen(0, '127.0.0.1', () => resolve(`http://127.0.0.1:${server.address().port}`));
      }),
    close: () => new Promise((resolve) => server.close(resolve)),
  };
}

test('mapPlatform, parseRepoSlug, parseChecksums, and resolveCacheDir handle all platforms', () => {
  assert.deepEqual(mapPlatform('darwin', 'arm64'), { goos: 'darwin', goarch: 'arm64', ext: '' });
  assert.deepEqual(mapPlatform('win32', 'x64'), { goos: 'windows', goarch: 'amd64', ext: '.exe' });
  assert.deepEqual(parseRepoSlug('https://github.com/danicat/speedgrapher'), {
    owner: 'danicat',
    repo: 'speedgrapher',
  });
  const cs = parseChecksums(`${'a'.repeat(64)}  speedgrapher-darwin-arm64\n`);
  assert.equal(cs.get('speedgrapher-darwin-arm64'), 'a'.repeat(64));

  assert.equal(extractDataDirArg(['mcp', '--data-dir', '/tmp/d1']), '/tmp/d1');
  assert.equal(extractDataDirArg(['mcp', '--data-dir=/tmp/d2']), '/tmp/d2');
  assert.equal(extractDataDirArg(['mcp', '--data_dir=/tmp/d3']), '');

  assert.equal(
    resolveCacheDir({ env: { PLUGIN_DATA: '/var/data/sg' }, platform: 'darwin', homeDir: '/Users/alice' }),
    path.join('/var/data/sg', 'bin')
  );
  assert.equal(
    resolveCacheDir({ env: {}, argv: ['mcp', '--data-dir', '/var/arg/sg'], platform: 'linux', homeDir: '/home/alice' }),
    path.join('/var/arg/sg', 'bin')
  );
  assert.equal(
    resolveCacheDir({ env: {}, platform: 'darwin', homeDir: '/Users/alice' }),
    path.join('/Users/alice', 'Library', 'Caches', 'speedgrapher', 'bin')
  );
  assert.equal(
    resolveCacheDir({ env: { XDG_CACHE_HOME: '/xdg' }, platform: 'linux', homeDir: '/home/alice' }),
    path.join('/xdg', 'speedgrapher', 'bin')
  );
  assert.equal(
    resolveCacheDir({ env: {}, platform: 'linux', homeDir: '/home/alice' }),
    path.join('/home/alice', '.cache', 'speedgrapher', 'bin')
  );
  assert.equal(
    resolveCacheDir({ env: { LOCALAPPDATA: 'C:\\Users\\alice\\AppData\\Local' }, platform: 'win32', homeDir: 'C:\\Users\\alice' }),
    path.join('C:\\Users\\alice\\AppData\\Local', 'speedgrapher', 'Cache', 'bin')
  );
});

test('local dev binary in read-only PLUGIN_ROOT wins with zero network traffic', async () => {
  const root = makeTempPlugin();
  const dataDir = fs.mkdtempSync(path.join(os.tmpdir(), 'sg-launch-data-'));
  const devBin = path.join(root, 'bin', 'speedgrapher');
  fs.writeFileSync(devBin, '#!/bin/sh\n', { mode: 0o755 });
  chmodRecursive(root, 0o555, 0o555);
  try {
    const resolved = await ensureBinary({
      pluginRoot: root,
      pluginDataDir: dataDir,
      platform: 'darwin',
      arch: 'arm64',
      fetchImpl: () => {
        throw new Error('network should not be called');
      },
    });
    assert.equal(resolved, devBin);
  } finally {
    chmodRecursive(root, 0o644, 0o755);
    fs.rmSync(root, { recursive: true, force: true });
    fs.rmSync(dataDir, { recursive: true, force: true });
  }
});

test('read-only PLUGIN_ROOT caches binary in PLUGIN_DATA/bin, reuses cache on hit, and prunes old versions', async () => {
  const root = makeTempPlugin('0.17.0');
  const dataDir = fs.mkdtempSync(path.join(os.tmpdir(), 'sg-launch-data-'));
  const cacheBinDir = path.join(dataDir, 'bin');
  fs.mkdirSync(cacheBinDir, { recursive: true });
  const oldCached = path.join(cacheBinDir, 'speedgrapher-v0.0.0-darwin-arm64');
  fs.writeFileSync(oldCached, 'old');

  chmodRecursive(root, 0o444, 0o555);

  const payload = Buffer.from('#!/bin/sh\necho ok\n');
  const srv = startReleaseServer('speedgrapher-darwin-arm64', payload);
  const baseUrl = await srv.listen();

  try {
    const resolved = await ensureBinary({
      pluginRoot: root,
      env: { PLUGIN_DATA: dataDir },
      platform: 'darwin',
      arch: 'arm64',
      releaseBaseUrl: baseUrl,
    });
    const expectedPath = path.join(cacheBinDir, 'speedgrapher-v0.17.0-darwin-arm64');
    assert.equal(resolved, expectedPath);
    assert.deepEqual(fs.readFileSync(resolved), payload);
    assert.equal(fs.existsSync(oldCached), false);
    assert.deepEqual(fs.readdirSync(path.join(root, 'bin')), []);

    // Second call must hit cache with zero network requests.
    const beforeReqs = srv.getRequests();
    const resolvedAgain = await ensureBinary({
      pluginRoot: root,
      env: { PLUGIN_DATA: dataDir },
      platform: 'darwin',
      arch: 'arm64',
      releaseBaseUrl: baseUrl,
      fetchImpl: () => {
        throw new Error('cache hit should not touch network');
      },
    });
    assert.equal(resolvedAgain, expectedPath);
    assert.equal(srv.getRequests(), beforeReqs);
  } finally {
    await srv.close();
    chmodRecursive(root, 0o644, 0o755);
    fs.rmSync(root, { recursive: true, force: true });
    fs.rmSync(dataDir, { recursive: true, force: true });
  }
});

test('unset PLUGIN_DATA falls back to OS user cache dir when PLUGIN_ROOT is read-only', async () => {
  const root = makeTempPlugin('0.17.0');
  const fakeHome = fs.mkdtempSync(path.join(os.tmpdir(), 'sg-launch-home-'));
  chmodRecursive(root, 0o444, 0o555);

  const payload = Buffer.from('#!/bin/sh\necho fallback\n');
  const srv = startReleaseServer('speedgrapher-darwin-arm64', payload);
  const baseUrl = await srv.listen();

  try {
    const resolved = await ensureBinary({
      pluginRoot: root,
      env: {},
      argv: ['mcp'],
      platform: 'darwin',
      arch: 'arm64',
      homeDir: fakeHome,
      releaseBaseUrl: baseUrl,
    });
    const expectedPath = path.join(
      fakeHome,
      'Library',
      'Caches',
      'speedgrapher',
      'bin',
      'speedgrapher-v0.17.0-darwin-arm64'
    );
    assert.equal(resolved, expectedPath);
    assert.deepEqual(fs.readFileSync(resolved), payload);
    assert.deepEqual(fs.readdirSync(path.join(root, 'bin')), []);
  } finally {
    await srv.close();
    chmodRecursive(root, 0o644, 0o755);
    fs.rmSync(root, { recursive: true, force: true });
    fs.rmSync(fakeHome, { recursive: true, force: true });
  }
});

test('bootstrap fails fast on SHA-256 mismatch and leaves no temp or binary files behind', async () => {
  const root = makeTempPlugin('0.17.0');
  const dataDir = fs.mkdtempSync(path.join(os.tmpdir(), 'sg-launch-data-'));
  const srv = startReleaseServer(
    'speedgrapher-linux-amd64',
    Buffer.from('corrupted-payload'),
    '0'.repeat(64)
  );
  const baseUrl = await srv.listen();
  try {
    await assert.rejects(
      ensureBinary({
        pluginRoot: root,
        env: { PLUGIN_DATA: dataDir },
        platform: 'linux',
        arch: 'x64',
        releaseBaseUrl: baseUrl,
      }),
      (err) => {
        assert.match(err.message, /SHA-256 mismatch/);
        assert.match(err.message, new RegExp(baseUrl.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')));
        assert.match(err.message, /speedgrapher-linux-amd64/);
        assert.match(err.message, /make build/);
        assert.match(err.message, /go build -o bin\/speedgrapher \.\/cmd\/speedgrapher/);
        return true;
      }
    );
    const cacheBinDir = path.join(dataDir, 'bin');
    assert.equal(fs.existsSync(cacheBinDir) ? fs.readdirSync(cacheBinDir).length : 0, 0);
  } finally {
    await srv.close();
    fs.rmSync(root, { recursive: true, force: true });
    fs.rmSync(dataDir, { recursive: true, force: true });
  }
});

test('pruneOldCachedBinaries ignores ENOENT, EBUSY, and EPERM during concurrent runs', () => {
  const cacheDir = fs.mkdtempSync(path.join(os.tmpdir(), 'sg-prune-test-'));
  fs.writeFileSync(path.join(cacheDir, 'speedgrapher-v0.16.0-darwin-arm64'), 'a');
  fs.writeFileSync(path.join(cacheDir, 'speedgrapher-v0.16.4-darwin-arm64'), 'b');
  fs.writeFileSync(path.join(cacheDir, 'speedgrapher-v0.17.0-darwin-arm64'), 'keep');

  const codes = ['ENOENT', 'EBUSY', 'EPERM'];
  let idx = 0;
  try {
    assert.doesNotThrow(() => {
      pruneOldCachedBinaries(cacheDir, 'speedgrapher-v0.17.0-darwin-arm64', {
        unlinkImpl: () => {
          const err = new Error('locked');
          err.code = codes[idx++ % codes.length];
          throw err;
        },
      });
    });
    assert.equal(fs.existsSync(path.join(cacheDir, 'speedgrapher-v0.17.0-darwin-arm64')), true);
  } finally {
    fs.rmSync(cacheDir, { recursive: true, force: true });
  }
});

test('findCachedBinary matches only version-pinned binaries and ignores unversioned files', () => {
  const cacheDir = fs.mkdtempSync(path.join(os.tmpdir(), 'sg-cache-pin-'));
  try {
    const unversioned = path.join(cacheDir, 'speedgrapher-darwin-arm64');
    fs.writeFileSync(unversioned, 'stale');
    assert.equal(
      findCachedBinary(cacheDir, '0.17.1', { goos: 'darwin', goarch: 'arm64', ext: '' }),
      null
    );

    const pinned = path.join(cacheDir, 'speedgrapher-v0.17.1-darwin-arm64');
    fs.writeFileSync(pinned, 'fresh');
    assert.equal(
      findCachedBinary(cacheDir, '0.17.1', { goos: 'darwin', goarch: 'arm64', ext: '' }),
      pinned
    );
  } finally {
    fs.rmSync(cacheDir, { recursive: true, force: true });
  }
});

test('ensureBinary recovers from concurrent rename errors (EEXIST/EPERM/EBUSY) when target has expected SHA-256', async () => {
  const payload = Buffer.from('#!/bin/sh\necho concurrent\n');
  const srv = startReleaseServer('speedgrapher-darwin-arm64', payload);
  const baseUrl = await srv.listen();

  try {
    for (const code of ['EEXIST', 'EPERM', 'EBUSY']) {
      const root = makeTempPlugin('0.17.1');
      const dataDir = fs.mkdtempSync(path.join(os.tmpdir(), `sg-launch-race-${code}-`));
      const cacheBinDir = path.join(dataDir, 'bin');
      const expectedTarget = path.join(cacheBinDir, 'speedgrapher-v0.17.1-darwin-arm64');

      try {
        const resolved = await ensureBinary({
          pluginRoot: root,
          env: { PLUGIN_DATA: dataDir },
          platform: 'darwin',
          arch: 'arm64',
          releaseBaseUrl: baseUrl,
          renameImpl: (_tmpPath, targetPath) => {
            // Simulate a concurrent winner placing the verified binary right before our rename.
            fs.writeFileSync(targetPath, payload);
            const err = new Error(`simulated ${code}`);
            err.code = code;
            throw err;
          },
        });

        assert.equal(resolved, expectedTarget);
        assert.deepEqual(fs.readFileSync(expectedTarget), payload);
        // Temp file must be cleaned up, leaving only the target binary.
        assert.deepEqual(fs.readdirSync(cacheBinDir), ['speedgrapher-v0.17.1-darwin-arm64']);
      } finally {
        fs.rmSync(root, { recursive: true, force: true });
        fs.rmSync(dataDir, { recursive: true, force: true });
      }
    }
  } finally {
    await srv.close();
  }
});

test('error messages include URL, HTTP status, and local build hint for offline, HTTP, and platform errors', async () => {
  assert.throws(
    () => mapPlatform('freebsd', 'riscv64'),
    (err) => {
      assert.match(err.message, /freebsd\/riscv64/);
      assert.match(err.message, /make build/);
      assert.match(err.message, /go build -o bin\/speedgrapher \.\/cmd\/speedgrapher/);
      return true;
    }
  );

  const root = makeTempPlugin('0.17.1');
  const dataDir = fs.mkdtempSync(path.join(os.tmpdir(), 'sg-launch-err-'));
  const baseUrl = 'https://example.invalid/releases/download/v0.17.1';

  try {
    await assert.rejects(
      ensureBinary({
        pluginRoot: root,
        env: { PLUGIN_DATA: dataDir },
        platform: 'darwin',
        arch: 'arm64',
        releaseBaseUrl: baseUrl,
        fetchImpl: async () => {
          throw new Error('ENOTFOUND example.invalid');
        },
      }),
      (err) => {
        assert.match(err.message, /https:\/\/example\.invalid\/releases\/download\/v0\.17\.1\/checksums\.txt/);
        assert.match(err.message, /ENOTFOUND/);
        assert.match(err.message, /make build/);
        assert.match(err.message, /go build -o bin\/speedgrapher \.\/cmd\/speedgrapher/);
        return true;
      }
    );

    await assert.rejects(
      ensureBinary({
        pluginRoot: root,
        env: { PLUGIN_DATA: dataDir },
        platform: 'darwin',
        arch: 'arm64',
        releaseBaseUrl: baseUrl,
        fetchImpl: async () => ({ ok: false, status: 404 }),
      }),
      (err) => {
        assert.match(err.message, /https:\/\/example\.invalid\/releases\/download\/v0\.17\.1\/checksums\.txt/);
        assert.match(err.message, /HTTP 404/);
        assert.match(err.message, /make build/);
        assert.match(err.message, /go build -o bin\/speedgrapher \.\/cmd\/speedgrapher/);
        return true;
      }
    );
  } finally {
    fs.rmSync(root, { recursive: true, force: true });
    fs.rmSync(dataDir, { recursive: true, force: true });
  }
});
