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

import { setSyncStatus, state } from './state.js';

export const DEFAULT_API_TIMEOUT_MS = 20_000;
export const AI_API_TIMEOUT_MS = 35_000;
export const MAX_HOST_FILE_BYTES = 10 * 1024 * 1024; // 10 MiB ceiling for antigravity-file:// resources
const MAX_CONCURRENT_TOOL_CALLS = 3; // Stay strictly under the host's 4-call concurrency cap.

let mcpApp = null;
let inFlightCalls = 0;
const pendingQueue = [];
const activeBlockAbortControllers = new Map();

export function setMcpAppInstance(app) {
  mcpApp = app;
}

export function getMcpAppInstance() {
  return mcpApp;
}

export function registerBlockAbortController(key = '__doc__') {
  const prev = activeBlockAbortControllers.get(key);
  if (prev) {
    prev.abort(new DOMException('Superseded by new AI request', 'AbortError'));
  }
  const controller = new AbortController();
  activeBlockAbortControllers.set(key, controller);
  return controller;
}

export function linkBlockAbortController(key, controller) {
  if (key && controller) {
    activeBlockAbortControllers.set(key, controller);
  }
}

export function clearBlockAbortController(key = '__doc__', controller = null) {
  if (!controller || activeBlockAbortControllers.get(key) === controller) {
    activeBlockAbortControllers.delete(key);
  }
}

export function cancelBlockAiRequest(key = '__doc__', onAfterCancel = null) {
  const controller = activeBlockAbortControllers.get(key);
  if (controller) {
    controller.abort(new DOMException('Canceled by user', 'AbortError'));
    activeBlockAbortControllers.delete(key);
  }
  const docController = activeBlockAbortControllers.get('__doc__');
  if (docController) {
    docController.abort(new DOMException('Canceled by user', 'AbortError'));
    activeBlockAbortControllers.delete('__doc__');
  }

  for (const b of state.blocks) {
    if (key === '__doc__' || b.id === key || b.busy) {
      b.busy = false;
      b.busyLabel = '';
    }
  }
  setSyncStatus(state.filePath ? 'synced' : 'idle', 'Canceled');
  if (typeof onAfterCancel === 'function') {
    onAfterCancel();
  }
  return Boolean(controller || docController);
}

function drainQueue() {
  while (inFlightCalls < MAX_CONCURRENT_TOOL_CALLS && pendingQueue.length > 0) {
    const task = pendingQueue.shift();
    if (task.signal?.aborted) {
      const abortErr = new Error('AI request canceled.');
      abortErr.isCanceled = true;
      task.reject(abortErr);
      continue;
    }
    inFlightCalls++;
    let settled = false;
    const finishSlot = () => {
      if (settled) return;
      settled = true;
      inFlightCalls = Math.max(0, inFlightCalls - 1);
      drainQueue();
    };
    Promise.resolve()
      .then(() => task.run(task.resolve, task.reject))
      .then(finishSlot, (err) => {
        task.reject(err);
        finishSlot();
      });
  }
}

function enqueueToolCall(run, signal) {
  return new Promise((resolve, reject) => {
    if (signal?.aborted) {
      const abortErr = new Error('AI request canceled.');
      abortErr.isCanceled = true;
      reject(abortErr);
      return;
    }
    pendingQueue.push({ run, resolve, reject, signal });
    drainQueue();
  });
}

function extractErrorText(result) {
  if (!result || !Array.isArray(result.content)) return '';
  return result.content
    .filter((c) => c && c.type === 'text' && typeof c.text === 'string')
    .map((c) => c.text)
    .join('\n')
    .trim();
}

function parseToolOutput(result, toolName) {
  if (!result) {
    throw new Error(`Empty response from MCP tool "${toolName}".`);
  }
  if (result.isError) {
    const msg = extractErrorText(result) || `Tool "${toolName}" failed.`;
    throw new Error(msg);
  }
  if (result.structuredContent !== undefined && result.structuredContent !== null) {
    return result.structuredContent;
  }
  const text = extractErrorText(result);
  if (!text) return {};
  try {
    return JSON.parse(text);
  } catch {
    return { text };
  }
}

export async function callMcpTool(name, args = {}, options = {}) {
  if (!mcpApp) {
    throw new Error('MCP App client is not connected.');
  }
  const isAiTool = name === 'app_ai_rewrite' || name === 'app_tournament';
  const timeout =
    typeof options.timeoutMs === 'number'
      ? options.timeoutMs
      : isAiTool
      ? AI_API_TIMEOUT_MS
      : DEFAULT_API_TIMEOUT_MS;
  const externalSignal = options.signal || null;

  return enqueueToolCall(async (resolveCaller, rejectCaller) => {
    let callerSettled = false;
    const rejectOnce = (err) => {
      if (callerSettled) return;
      callerSettled = true;
      rejectCaller(err);
    };
    const resolveOnce = (val) => {
      if (callerSettled) return;
      callerSettled = true;
      resolveCaller(val);
    };

    const onAbort = () => {
      const err = new Error('AI request canceled.');
      err.isCanceled = true;
      rejectOnce(err);
    };
    if (externalSignal) {
      if (externalSignal.aborted) {
        onAbort();
        return;
      }
      externalSignal.addEventListener('abort', onAbort, { once: true });
    }

    const reqOptions = {
      timeout,
      ...(externalSignal ? { signal: externalSignal } : {}),
      ...(typeof options.onProgress === 'function' ? { onprogress: options.onProgress } : {}),
    };

    const toolArgs = { ...(args || {}) };
    if (
      name.startsWith('app_') &&
      name !== 'app_configure_enterprise_auth' &&
      name !== 'app_refresh_auth' &&
      name !== 'app_save_scratch' &&
      toolArgs.workspace === undefined
    ) {
      toolArgs.workspace = state.workspacePath || '';
    }

    const callPromise = mcpApp.callServerTool(
      { name, arguments: toolArgs },
      reqOptions
    );
    // Prevent orphaned promise rejections from surfacing to window.onunhandledrejection.
    callPromise.catch(() => {});

    try {
      const res = await callPromise;
      if (!callerSettled) {
        resolveOnce(parseToolOutput(res, name));
      }
    } catch (err) {
      if (!callerSettled) {
        if (externalSignal?.aborted || err?.name === 'AbortError') {
          const cancelErr = new Error('AI request canceled.');
          cancelErr.isCanceled = true;
          rejectOnce(cancelErr);
        } else {
          rejectOnce(err);
        }
      }
    } finally {
      if (externalSignal) {
        externalSignal.removeEventListener('abort', onAbort);
      }
    }
  }, externalSignal);
}

export async function sendMessageToChat(text) {
  if (!mcpApp) {
    throw new Error('MCP App client is not connected.');
  }
  if (!state.hostCapabilities?.message) {
    throw new Error('Chat dispatch is unavailable on this surface.');
  }
  const result = await mcpApp.sendMessage({
    role: 'user',
    content: [{ type: 'text', text: String(text || '') }],
  });
  if (result?.isError) {
    throw new Error('Host rejected chat message.');
  }
  return result;
}

export async function openExternalLink(url) {
  if (!mcpApp || !state.hostCapabilities?.openLinks) {
    return false;
  }
  const res = await mcpApp.openLink({ url });
  return !res?.isError;
}

export async function attachContextToModel(text, resourceLink = null, label = '') {
  const cap = state.hostCapabilities?.updateModelContext;
  if (!mcpApp || !cap) {
    return false;
  }
  const supportsResourceLink = Boolean(
    cap && typeof cap === 'object' ? cap.resourceLink !== false : false
  );
  const includeLink = Boolean(
    supportsResourceLink && resourceLink && typeof resourceLink === 'object' && resourceLink.uri
  );
  const uiMeta = {};
  if (label) uiMeta.label = String(label);
  if (includeLink) uiMeta.group = 'speedgrapher-context';
  const blockMeta = Object.keys(uiMeta).length > 0 ? { 'com.google.antigravity/ui': uiMeta } : undefined;

  const content = [];
  if (text) {
    content.push({
      type: 'text',
      text: String(text),
      ...(blockMeta ? { _meta: blockMeta } : {}),
    });
  }
  if (includeLink) {
    content.push({
      type: 'resource_link',
      uri: String(resourceLink.uri),
      name: String(resourceLink.name || 'untitled.md'),
      mimeType: String(resourceLink.mimeType || 'text/markdown'),
      ...(blockMeta ? { _meta: blockMeta } : {}),
    });
  }
  const res = await mcpApp.updateModelContext({ content });
  if (res?.isError) {
    throw new Error('Host rejected attached chat context.');
  }
  return true;
}

export async function clearModelContext() {
  if (!mcpApp || !state.hostCapabilities?.updateModelContext) {
    return false;
  }
  const res = await mcpApp.updateModelContext({ content: [] });
  if (res?.isError) {
    throw new Error('Host rejected clearing attached chat context.');
  }
  return true;
}

export async function requestHostDisplayMode(mode) {
  if (!mcpApp || typeof mcpApp.requestDisplayMode !== 'function') {
    return null;
  }
  return await mcpApp.requestDisplayMode({ mode });
}

const passthroughSchema = {
  '~standard': {
    version: 1,
    vendor: 'speedgrapher',
    validate: (value) => ({ value }),
  },
};

export function normalizePosixPath(rawPath) {
  const parts = String(rawPath || '').replace(/\\/g, '/').split('/');
  const out = [];
  for (const part of parts) {
    if (!part || part === '.') continue;
    if (part === '..') {
      out.pop();
    } else {
      out.push(part);
    }
  }
  return `/${out.join('/')}`;
}

export function validateLocalHostOpenPath(filePath, allowedRoot) {
  const clean = String(filePath || '').trim();
  const root = String(allowedRoot || '').trim();
  if (!clean || !root || clean.includes('\0')) return null;

  let pathPart = clean;
  if (/^file:\/\//i.test(clean)) {
    let u;
    try {
      u = new URL(clean);
    } catch {
      return null;
    }
    if (u.protocol !== 'file:') return null;
    if (u.hostname && u.hostname.toLowerCase() !== 'localhost') return null;
    try {
      pathPart = decodeURIComponent(u.pathname || '');
    } catch {
      return null;
    }
  } else {
    if (clean.startsWith('//') || clean.startsWith('\\\\')) return null;
    try {
      pathPart = decodeURIComponent(clean);
    } catch {
      return null;
    }
  }

  if (!pathPart || pathPart.includes('\0') || pathPart.startsWith('//') || pathPart.startsWith('\\\\')) {
    return null;
  }
  const normRoot = normalizePosixPath(root);
  const normTarget = normalizePosixPath(pathPart);
  if (normTarget !== normRoot && !normTarget.startsWith(`${normRoot}/`)) {
    return null;
  }
  return normTarget;
}

export async function openWorkspaceFileInHost(filePath) {
  if (!mcpApp || !filePath) return false;
  const allowedRoot = state.workspacePath || state.homeDir || '';
  const safePath = validateLocalHostOpenPath(filePath, allowedRoot);
  if (!safePath) return false;
  const uri = `file://${encodeURI(safePath)}`;
  try {
    const res = await mcpApp.request(
      {
        method: 'com.google.antigravity/toggle-aux-pane',
        params: { tabType: 'fileView', uri },
      },
      passthroughSchema
    );
    return !res?.isError;
  } catch {
    return false;
  }
}

export function buildLocalImageResourceUri(rawSrc, docPath = '', workspaceDir = '') {
  const params = new URLSearchParams();
  params.set('path', String(rawSrc || ''));
  if (docPath) params.set('doc', String(docPath));
  if (workspaceDir) params.set('ws', String(workspaceDir));
  return `speedgrapher://image?${params.toString()}`;
}

export async function readServerImageBlobUrl(rawSrc, docPath = '', workspaceDir = '') {
  if (!mcpApp) {
    throw new Error('MCP App client is not connected.');
  }
  if (state.hostCapabilities?.serverResources && typeof mcpApp.readServerResource === 'function') {
    try {
      const uri = buildLocalImageResourceUri(rawSrc, docPath, workspaceDir);
      const res = await mcpApp.readServerResource({ uri });
      const item = Array.isArray(res?.contents) ? res.contents[0] : null;
      if (item?.blob) {
        const mime = item.mimeType || 'image/png';
        let bytes;
        if (mime.toLowerCase() === 'image/svg+xml') {
          const rawSvg = new TextDecoder().decode(
            Uint8Array.from(atob(item.blob), (c) => c.charCodeAt(0))
          );
          const safeSvg = rawSvg
            .replace(/<\s*(?:script|foreignobject|iframe|object|embed)\b[^>]*>[\s\S]*?<\s*\/\s*(?:script|foreignobject|iframe|object|embed)\s*>|<\s*(?:script|foreignobject|iframe|object|embed)\b[^>]*\/?\s*>/gi, '')
            .replace(/\s+on[a-z]+\s*=\s*(?:"[^"]*"|'[^']*'|[^\s>]+)/gi, '')
            .replace(/\s+(?:xlink:)?href\s*=\s*(?:"\s*(?:javascript|vbscript|data\s*:\s*text\/html):[^"]*"|'\s*(?:javascript|vbscript|data\s*:\s*text\/html):[^']*'|[^\s>]*?(?:javascript|vbscript):[^\s>]*)/gi, '');
          bytes = new TextEncoder().encode(safeSvg);
        } else {
          const binStr = atob(item.blob);
          bytes = new Uint8Array(binStr.length);
          for (let i = 0; i < binStr.length; i++) {
            bytes[i] = binStr.charCodeAt(i);
          }
        }
        const blob = new Blob([bytes], { type: mime });
        return URL.createObjectURL(blob);
      }
    } catch {
      // Fall through to app_read_image tool fallback if host does not proxy resource templates.
    }
  }
  const res = await callMcpTool('app_read_image', {
    path: rawSrc,
    docPath: docPath || '',
    workspace: workspaceDir || '',
    includeDataUrl: true,
  });
  if (!res?.dataUrl) {
    throw new Error('Empty image payload');
  }
  return res.dataUrl;
}

export function isAntigravityFileUri(uri) {
  return typeof uri === 'string' && /^antigravity-file:\/\/[^\s\0]+/i.test(uri.trim());
}

export function decodeBase64ToBytes(base64Str) {
  const cleaned = String(base64Str || '').replace(/\s+/g, '');
  if (!cleaned) return new Uint8Array(0);
  const binStr = atob(cleaned);
  const bytes = new Uint8Array(binStr.length);
  for (let i = 0; i < binStr.length; i++) {
    bytes[i] = binStr.charCodeAt(i);
  }
  return bytes;
}

export function decodeHostResourceMarkdown(contents, maxBytes = MAX_HOST_FILE_BYTES) {
  const list = Array.isArray(contents) ? contents : [];
  const item = list[0];
  if (!item || typeof item !== 'object') {
    throw new Error('Could not read this Markdown file from Antigravity. Close and reopen the file to try again.');
  }
  if (typeof item.blob === 'string') {
    let bytes;
    try {
      bytes = decodeBase64ToBytes(item.blob);
    } catch {
      throw new Error('Could not decode this Markdown file from Antigravity. The resource payload was not valid base64.');
    }
    if (bytes.byteLength > maxBytes) {
      const sizeMb = (bytes.byteLength / (1024 * 1024)).toFixed(1);
      throw new Error(`This file is ${sizeMb} MB, which exceeds Speedgrapher's 10 MB Markdown viewer limit.`);
    }
    return new TextDecoder('utf-8', { fatal: false }).decode(bytes);
  }
  if (typeof item.text === 'string') {
    const byteLen = new TextEncoder().encode(item.text).byteLength;
    if (byteLen > maxBytes) {
      const sizeMb = (byteLen / (1024 * 1024)).toFixed(1);
      throw new Error(`This file is ${sizeMb} MB, which exceeds Speedgrapher's 10 MB Markdown viewer limit.`);
    }
    return item.text;
  }
  throw new Error('Antigravity returned an empty Markdown resource. Close and reopen the file to try again.');
}

export async function readHostFileResource(uri) {
  if (!mcpApp) {
    throw new Error('MCP App client is not connected.');
  }
  const cleanUri = String(uri || '').trim();
  if (!isAntigravityFileUri(cleanUri)) {
    throw new Error('Only opaque antigravity-file:// resources can be opened in the Markdown viewer.');
  }
  let res;
  try {
    if (typeof mcpApp.readServerResource === 'function') {
      res = await mcpApp.readServerResource({ uri: cleanUri });
    } else {
      res = await mcpApp.request(
        { method: 'resources/read', params: { uri: cleanUri } },
        passthroughSchema
      );
    }
  } catch (err) {
    throw new Error(`Could not read this Markdown file from Antigravity: ${err?.message || 'Unknown error'}`);
  }
  return decodeHostResourceMarkdown(res?.contents, MAX_HOST_FILE_BYTES);
}

export async function writeHostFileResource(uri, text) {
  if (!mcpApp) {
    throw new Error('MCP App client is not connected.');
  }
  const cleanUri = String(uri || '').trim();
  if (!isAntigravityFileUri(cleanUri)) {
    throw new Error('Only opaque antigravity-file:// resources can be saved through the host viewer.');
  }
  const content = String(text ?? '');
  const byteLen = new TextEncoder().encode(content).byteLength;
  if (byteLen > MAX_HOST_FILE_BYTES) {
    const sizeMb = (byteLen / (1024 * 1024)).toFixed(1);
    throw new Error(`Cannot save: this document is ${sizeMb} MB, which exceeds the 10 MB limit.`);
  }
  const res = await mcpApp.request(
    {
      method: 'com.google.antigravity/resources/write',
      params: { uri: cleanUri, text: content },
    },
    passthroughSchema
  );
  if (res?.isError) {
    throw new Error('Antigravity declined saving changes to this file.');
  }
  return res;
}
