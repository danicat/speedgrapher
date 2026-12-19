#!/usr/bin/env node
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

import { spawn } from 'node:child_process';
import { createHash, randomBytes } from 'node:crypto';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const BINARY_NAME = 'speedgrapher';
const FETCH_TIMEOUT_MS = 60_000;
const LOCAL_BUILD_HINT =
  'Build locally with "make build" or "go build -o bin/speedgrapher ./cmd/speedgrapher".';

export function mapPlatform(platform = process.platform, arch = process.arch) {
  const osMap = { darwin: 'darwin', linux: 'linux', win32: 'windows' };
  const archMap = { arm64: 'arm64', x64: 'amd64' };
  const goos = osMap[platform];
  const goarch = archMap[arch];
  if (!goos || !goarch) {
    throw new Error(`Unsupported platform/architecture: ${platform}/${arch}. ${LOCAL_BUILD_HINT}`);
  }
  const ext = goos === 'windows' ? '.exe' : '';
  return { goos, goarch, ext };
}

export function parseRepoSlug(repoUrl) {
  const raw = String(repoUrl || '').trim();
  const match = raw.match(/github\.com[:/]([^/]+)\/([^/.]+)(?:\.git)?\/?$/i);
  if (!match) {
    throw new Error(`Invalid GitHub repository URL in plugin.json: "${raw}"`);
  }
  return { owner: match[1], repo: match[2] };
}

export function parseChecksums(text) {
  const map = new Map();
  for (const rawLine of String(text || '').split(/\r?\n/)) {
    const line = rawLine.trim();
    if (!line) continue;
    const match = line.match(/^([0-9a-fA-F]{64})\s+\*?(.+)$/);
    if (match) {
      map.set(path.basename(match[2].trim()), match[1].toLowerCase());
    }
  }
  return map;
}

export function extractDataDirArg(argv = []) {
  for (let i = 0; i < argv.length; i++) {
    const arg = String(argv[i] || '');
    if (arg === '--data-dir' && i + 1 < argv.length) {
      const val = String(argv[i + 1] || '').trim();
      if (val) return val;
    }
    if (arg.startsWith('--data-dir=')) {
      const val = arg.slice('--data-dir='.length).trim();
      if (val) return val;
    }
  }
  return '';
}

export function resolveCacheDir({
  pluginDataDir = null,
  argv = [],
  env = process.env,
  platform = process.platform,
  homeDir = os.homedir(),
} = {}) {
  const explicit =
    String(pluginDataDir || '').trim() ||
    String(env.PLUGIN_DATA || '').trim() ||
    String(env.SPEEDGRAPHER_DATA_DIR || '').trim() ||
    extractDataDirArg(argv);

  if (explicit) {
    return path.join(explicit, 'bin');
  }

  if (platform === 'darwin') {
    return path.join(homeDir, 'Library', 'Caches', BINARY_NAME, 'bin');
  }
  if (platform === 'win32') {
    const localAppData = String(env.LOCALAPPDATA || '').trim() || path.join(homeDir, 'AppData', 'Local');
    return path.join(localAppData, BINARY_NAME, 'Cache', 'bin');
  }
  const xdgCache = String(env.XDG_CACHE_HOME || '').trim() || path.join(homeDir, '.cache');
  return path.join(xdgCache, BINARY_NAME, 'bin');
}

function isExistingFile(filePath) {
  try {
    return fs.statSync(filePath).isFile();
  } catch {
    return false;
  }
}

export function findDevBinary(pluginRoot, { ext }) {
  const candidate = path.join(pluginRoot, 'bin', `${BINARY_NAME}${ext}`);
  return isExistingFile(candidate) ? candidate : null;
}

export function findCachedBinary(cacheDir, version, { goos, goarch, ext }) {
  const candidate = path.join(cacheDir, `${BINARY_NAME}-v${version}-${goos}-${goarch}${ext}`);
  return isExistingFile(candidate) ? candidate : null;
}

export function pruneOldCachedBinaries(cacheDir, keepFilename, { unlinkImpl = fs.unlinkSync } = {}) {
  try {
    const prefix = `${BINARY_NAME}-v`;
    for (const entry of fs.readdirSync(cacheDir)) {
      if (entry.startsWith(prefix) && entry !== keepFilename) {
        try {
          unlinkImpl(path.join(cacheDir, entry));
        } catch (err) {
          const code = err && err.code;
          if (code === 'ENOENT' || code === 'EBUSY' || code === 'EPERM') {
            continue;
          }
          // Best-effort pruning should never block startup.
        }
      }
    }
  } catch {
    // Ignore directory read errors.
  }
}

async function fetchOrThrow(fetchImpl, url) {
  let resp;
  try {
    resp = await fetchImpl(url, { signal: AbortSignal.timeout(FETCH_TIMEOUT_MS) });
  } catch (err) {
    const reason = err && err.message ? err.message : String(err);
    throw new Error(`Failed to fetch ${url}: ${reason}. ${LOCAL_BUILD_HINT}`);
  }
  if (!resp.ok) {
    throw new Error(`Failed to fetch ${url}: HTTP ${resp.status}. ${LOCAL_BUILD_HINT}`);
  }
  return resp;
}

export async function ensureBinary({
  pluginRoot,
  pluginDataDir = null,
  argv = [],
  env = process.env,
  platform = process.platform,
  arch = process.arch,
  homeDir = os.homedir(),
  fetchImpl = globalThis.fetch,
  renameImpl = fs.renameSync,
  releaseBaseUrl = null,
} = {}) {
  const manifestPath = path.join(pluginRoot, 'plugin.json');
  const manifest = JSON.parse(fs.readFileSync(manifestPath, 'utf8'));
  const version = String(manifest.version || '').trim().replace(/^v/, '');
  if (!version) {
    throw new Error(`Missing "version" in ${manifestPath}`);
  }

  const target = mapPlatform(platform, arch);

  // 1. Local dev override in read-only PLUGIN_ROOT/bin/ always wins without network traffic.
  const devBin = findDevBinary(pluginRoot, target);
  if (devBin) {
    return devBin;
  }

  // 2. Resolve writable cacheDir under PLUGIN_DATA/bin (or OS user cache dir fallback).
  //    Never write to PLUGIN_ROOT.
  const cacheDir = resolveCacheDir({ pluginDataDir, argv, env, platform, homeDir });

  // 3. Version-matched cache hit check.
  const cached = findCachedBinary(cacheDir, version, target);
  if (cached) {
    return cached;
  }

  const baseUrl =
    releaseBaseUrl ||
    (() => {
      const { owner, repo } = parseRepoSlug(manifest.repository);
      return `https://github.com/${owner}/${repo}/releases/download/v${version}`;
    })();

  const assetName = `${BINARY_NAME}-${target.goos}-${target.goarch}${target.ext}`;
  const checksumsUrl = `${baseUrl.replace(/\/$/, '')}/checksums.txt`;
  const assetUrl = `${baseUrl.replace(/\/$/, '')}/${assetName}`;

  process.stderr.write(`[speedgrapher] Bootstrapping ${assetName} (v${version}) into ${cacheDir}...\n`);

  const csResp = await fetchOrThrow(fetchImpl, checksumsUrl);
  const checksums = parseChecksums(await csResp.text());
  const expectedHash = checksums.get(assetName);
  if (!expectedHash) {
    throw new Error(
      `Asset "${assetName}" not found in checksums.txt (${checksumsUrl}). ${LOCAL_BUILD_HINT}`
    );
  }

  const binResp = await fetchOrThrow(fetchImpl, assetUrl);
  const buf = Buffer.from(await binResp.arrayBuffer());
  const actualHash = createHash('sha256').update(buf).digest('hex');
  if (actualHash !== expectedHash) {
    throw new Error(
      `SHA-256 mismatch for ${assetName} (${assetUrl}): expected ${expectedHash}, got ${actualHash}. ${LOCAL_BUILD_HINT}`
    );
  }

  fs.mkdirSync(cacheDir, { recursive: true });
  const targetFilename = `${BINARY_NAME}-v${version}-${target.goos}-${target.goarch}${target.ext}`;
  const targetPath = path.join(cacheDir, targetFilename);
  const tmpPath = path.join(
    cacheDir,
    `.${targetFilename}.tmp-${process.pid}-${randomBytes(6).toString('hex')}`
  );

  try {
    fs.writeFileSync(tmpPath, buf);
    if (target.goos !== 'windows') {
      fs.chmodSync(tmpPath, 0o755);
    }
    try {
      renameImpl(tmpPath, targetPath);
    } catch (renameErr) {
      const code = renameErr && renameErr.code;
      if (
        (code === 'EEXIST' || code === 'EPERM' || code === 'EBUSY') &&
        isExistingFile(targetPath)
      ) {
        const existingHash = createHash('sha256').update(fs.readFileSync(targetPath)).digest('hex');
        if (existingHash === expectedHash) {
          try {
            fs.unlinkSync(tmpPath);
          } catch {
            // Ignore cleanup error.
          }
          pruneOldCachedBinaries(cacheDir, targetFilename);
          return targetPath;
        }
      }
      throw renameErr;
    }
    if (target.goos !== 'windows') {
      fs.chmodSync(targetPath, 0o755);
    }
  } catch (err) {
    try {
      fs.unlinkSync(tmpPath);
    } catch {
      // Ignore cleanup failure.
    }
    throw err;
  }

  pruneOldCachedBinaries(cacheDir, targetFilename);
  process.stderr.write(`[speedgrapher] Verified and cached ${targetFilename} in ${cacheDir}.\n`);
  return targetPath;
}

async function main() {
  const thisFile = fs.realpathSync(fileURLToPath(import.meta.url));
  const pluginRoot = path.dirname(path.dirname(thisFile));
  const passthroughArgs = process.argv.slice(2);
  const binPath = await ensureBinary({ pluginRoot, argv: passthroughArgs, env: process.env });

  const child = spawn(binPath, passthroughArgs, {
    stdio: 'inherit',
    env: {
      ...process.env,
      PLUGIN_ROOT: process.env.PLUGIN_ROOT || pluginRoot,
      SPEEDGRAPHER_PLUGIN_ROOT: process.env.SPEEDGRAPHER_PLUGIN_ROOT || pluginRoot,
    },
  });

  child.on('error', (err) => {
    process.stderr.write(`[speedgrapher] Failed to spawn ${binPath}: ${err.message}\n`);
    process.exit(1);
  });

  child.on('exit', (code, signal) => {
    if (signal) {
      process.kill(process.pid, signal);
      return;
    }
    process.exit(code ?? 0);
  });
}

function isDirectEntrypoint() {
  if (!process.argv[1]) return false;
  try {
    return fs.realpathSync(fileURLToPath(import.meta.url)) === fs.realpathSync(process.argv[1]);
  } catch {
    return false;
  }
}

if (isDirectEntrypoint()) {
  main().catch((err) => {
    process.stderr.write(`[speedgrapher] ${err.message}\n`);
    process.exit(1);
  });
}
