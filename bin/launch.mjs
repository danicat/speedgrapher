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
import { createHash } from 'node:crypto';
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const BINARY_NAME = 'speedgrapher';
const FETCH_TIMEOUT_MS = 60_000;

export function mapPlatform(platform = process.platform, arch = process.arch) {
  const osMap = { darwin: 'darwin', linux: 'linux', win32: 'windows' };
  const archMap = { arm64: 'arm64', x64: 'amd64' };
  const goos = osMap[platform];
  const goarch = archMap[arch];
  if (!goos || !goarch) {
    throw new Error(`Unsupported platform/architecture: ${platform}/${arch}`);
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

export function findExistingBinary(binDir, version, { goos, goarch, ext }) {
  const candidates = [
    path.join(binDir, `${BINARY_NAME}${ext}`),
    path.join(binDir, `${BINARY_NAME}-v${version}-${goos}-${goarch}${ext}`),
    path.join(binDir, `${BINARY_NAME}-${goos}-${goarch}${ext}`),
  ];
  for (const candidate of candidates) {
    try {
      if (fs.statSync(candidate).isFile()) {
        return candidate;
      }
    } catch {
      // Not present; continue lookup.
    }
  }
  return null;
}

export function pruneOldCachedBinaries(binDir, keepFilename) {
  try {
    const prefix = `${BINARY_NAME}-v`;
    for (const entry of fs.readdirSync(binDir)) {
      if (entry.startsWith(prefix) && entry !== keepFilename) {
        try {
          fs.unlinkSync(path.join(binDir, entry));
        } catch {
          // Best-effort cleanup.
        }
      }
    }
  } catch {
    // Ignore directory read errors.
  }
}

export async function ensureBinary({
  pluginRoot,
  platform = process.platform,
  arch = process.arch,
  fetchImpl = globalThis.fetch,
  releaseBaseUrl = null,
} = {}) {
  const binDir = path.join(pluginRoot, 'bin');
  const manifestPath = path.join(pluginRoot, 'plugin.json');
  const manifest = JSON.parse(fs.readFileSync(manifestPath, 'utf8'));
  const version = String(manifest.version || '').trim().replace(/^v/, '');
  if (!version) {
    throw new Error(`Missing "version" in ${manifestPath}`);
  }

  const target = mapPlatform(platform, arch);
  const existing = findExistingBinary(binDir, version, target);
  if (existing) {
    return existing;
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

  process.stderr.write(`[speedgrapher] Bootstrapping ${assetName} (v${version})...\n`);

  const csResp = await fetchImpl(checksumsUrl, { signal: AbortSignal.timeout(FETCH_TIMEOUT_MS) });
  if (!csResp.ok) {
    throw new Error(`Failed to fetch ${checksumsUrl}: HTTP ${csResp.status}`);
  }
  const checksums = parseChecksums(await csResp.text());
  const expectedHash = checksums.get(assetName);
  if (!expectedHash) {
    throw new Error(`Asset "${assetName}" not found in checksums.txt (${checksumsUrl})`);
  }

  const binResp = await fetchImpl(assetUrl, { signal: AbortSignal.timeout(FETCH_TIMEOUT_MS) });
  if (!binResp.ok) {
    throw new Error(`Failed to fetch ${assetUrl}: HTTP ${binResp.status}`);
  }
  const buf = Buffer.from(await binResp.arrayBuffer());
  const actualHash = createHash('sha256').update(buf).digest('hex');
  if (actualHash !== expectedHash) {
    throw new Error(
      `SHA-256 mismatch for ${assetName}: expected ${expectedHash}, got ${actualHash}`
    );
  }

  fs.mkdirSync(binDir, { recursive: true });
  const targetFilename = `${BINARY_NAME}-v${version}-${target.goos}-${target.goarch}${target.ext}`;
  const targetPath = path.join(binDir, targetFilename);
  const tmpPath = path.join(binDir, `.${targetFilename}.tmp-${process.pid}`);

  try {
    fs.writeFileSync(tmpPath, buf);
    if (target.goos !== 'windows') {
      fs.chmodSync(tmpPath, 0o755);
    }
    fs.renameSync(tmpPath, targetPath);
  } catch (err) {
    try {
      fs.unlinkSync(tmpPath);
    } catch {
      // Ignore cleanup failure.
    }
    throw err;
  }

  pruneOldCachedBinaries(binDir, targetFilename);
  process.stderr.write(`[speedgrapher] Verified and cached ${targetFilename}.\n`);
  return targetPath;
}

async function main() {
  const thisFile = fs.realpathSync(fileURLToPath(import.meta.url));
  const pluginRoot = path.dirname(path.dirname(thisFile));
  const binPath = await ensureBinary({ pluginRoot });

  const child = spawn(binPath, process.argv.slice(2), {
    stdio: 'inherit',
    env: process.env,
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
