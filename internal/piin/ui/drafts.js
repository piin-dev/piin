// Only the active browser identity owns these drafts. File bytes stay out of storage.
import { state, toast } from './state.js';
import { english } from './language.js';

const dirty = new Set();
let timer;
let warned = false;

function prefix() {
  return `piin_draft_v1:${state.me.name}:${state.me.device_id || 'manual'}:`;
}

function stored(draft) {
  return JSON.stringify({
    text: draft.text,
    kind: draft.kind,
    replyPrefix: draft.replyPrefix,
    resolvingId: draft.resolving?.id,
    files: draft.pendingFiles.map(f => ({
      name: f.name,
      after: f.after,
      id: f.meta?.id,
      size: f.meta?.size_bytes
    }))
  });
}

function restore(room, raw) {
  const d = JSON.parse(raw);
  if (typeof d.text !== 'string' || !Array.isArray(d.files)) return null;
  const pendingFiles = d.files.map(f => {
    if (typeof f.name !== 'string') throw new Error('Invalid draft attachment');
    const after = typeof f.after === 'string' ? f.after : undefined;
    const meta = typeof f.id === 'string' && f.id
      ? { id: f.id, filename: f.name, size_bytes: Number(f.size) || 0, is_image: after !== undefined } : null;
    return { room, name: f.name, after, meta, status: meta ? 'restored' : 'missing' };
  });
  const question = state.openQuestions.find(q => q.room === room && q.id === d.resolvingId && !q.resolved_at);
  if (!d.text.trim() && !pendingFiles.length && !question) return null;
  return {
    text: d.text,
    kind: d.kind === 'ask_human' && state.me.role === 'agent' ? 'ask_human' : 'chat',
    replyPrefix: typeof d.replyPrefix === 'string' && d.text.startsWith(d.replyPrefix) ? d.replyPrefix : '',
    pendingFiles,
    resolving: question || null
  };
}

function warnStorage() {
  if (warned) return;
  warned = true;
  toast(english ? 'Drafts are only available in this tab. Browser storage is unavailable.' : '浏览器无法保存草稿，本次草稿仅在当前标签页保留。');
}

export function loadDrafts() {
  if (!state.me) return;
  const scope = prefix();
  const rooms = new Set(state.rooms.map(r => r.name));
  try {
    for (const key of Object.keys(localStorage)) {
      if (!key.startsWith(scope)) continue;
      const room = key.slice(scope.length);
      let draft;
      if (rooms.has(room)) {
        try { draft = restore(room, localStorage.getItem(key)); } catch (_) { /* Ignore a damaged entry. */ }
      }
      if (draft) state.drafts.set(room, draft);
      else localStorage.removeItem(key);
    }
  } catch (_) { warnStorage(); }
}

export function flushDrafts() {
  clearTimeout(timer);
  if (!state.me || !dirty.size) return true;
  const scope = prefix();
  try {
    for (const room of dirty) {
      const draft = state.drafts.get(room);
      if (draft) localStorage.setItem(scope + room, stored(draft));
      else localStorage.removeItem(scope + room);
      dirty.delete(room);
    }
    warned = false;
    return true;
  } catch (_) {
    warnStorage();
    return false;
  }
}

export function scheduleDraftSave(room) {
  dirty.add(room);
  clearTimeout(timer);
  timer = setTimeout(flushDrafts, 250);
}

export function discardDraft(room) {
  state.drafts.delete(room);
  dirty.delete(room);
  if (!state.me) return;
  try { localStorage.removeItem(prefix() + room); }
  catch (_) { warnStorage(); }
}

export function clearDrafts() {
  clearTimeout(timer);
  dirty.clear();
  if (state.me) {
    const scope = prefix();
    try {
      for (const key of Object.keys(localStorage)) if (key.startsWith(scope)) localStorage.removeItem(key);
    } catch (_) { warnStorage(); }
  }
  state.drafts.clear();
  warned = false;
}
