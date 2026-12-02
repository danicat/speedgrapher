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
    Promise.resolve()
      .then(() => task.run())
      .then(task.resolve, task.reject)
      .finally(() => {
        inFlightCalls = Math.max(0, inFlightCalls - 1);
        drainQueue();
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

  return enqueueToolCall(async () => {
    let abortReject = null;
    const abortPromise = new Promise((_, reject) => {
      abortReject = reject;
    });
    const onAbort = () => {
      const err = new Error('AI request canceled.');
      err.isCanceled = true;
      abortReject(err);
    };
    if (externalSignal) {
      if (externalSignal.aborted) {
        const err = new Error('AI request canceled.');
        err.isCanceled = true;
        throw err;
      }
      externalSignal.addEventListener('abort', onAbort, { once: true });
    }

    try {
      const callPromise = mcpApp.callServerTool(
        { name, arguments: args || {} },
        { timeout }
      );
      const res = externalSignal
        ? await Promise.race([callPromise, abortPromise])
        : await callPromise;
      return parseToolOutput(res, name);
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
