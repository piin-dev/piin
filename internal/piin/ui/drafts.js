// Only the active browser identity owns these drafts. File bytes stay out of storage.
import { state, toast } from './state.js';
import { english } from './language.js';

const dirty = new Set();
let timer;
let warned = false;

function prefix(kind = 'draft') {
  return `piin_${kind}_v1:${state.me.name}:${state.me.device_id || 'manual'}:`;
}

// A room has one editable draft and can have several pending sends.
function sendKey(room, id) {
  return prefix('outbox') + room + ':' + id;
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

function restore(room, d) {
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
  const outbox = prefix('outbox');
  const rooms = new Set(state.rooms.map(r => r.name));
  try {
    for (const key of Object.keys(localStorage)) {
      const pending = key.startsWith(outbox);
      if (!pending && !key.startsWith(scope)) continue;
      const [room, id] = pending ? key.slice(outbox.length).split(':') : [key.slice(scope.length)];
      let draft, data;
      if (rooms.has(room)) {
        try {
          data = JSON.parse(localStorage.getItem(key));
          draft = restore(room, data);
        } catch (_) { /* Ignore a damaged entry. */ }
      }
      if (draft && !pending) state.drafts.set(room, draft);
      else if (draft && /^[a-f0-9]{32}$/.test(id) && key === sendKey(room, id) &&
               draft.pendingFiles.every(f => f.meta)) {
        // A reload cannot tell whether the server committed. Wait for a read or an explicit retry.
        state.outbox.set(id, { id, room, draft, resolvesId: data.resolvingId, status: 'failed' });
      } else localStorage.removeItem(key);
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

// One key per send keeps the next draft and concurrent tabs independent.
export function rememberSend(room, draft) {
  const id = Array.from(crypto.getRandomValues(new Uint8Array(16)), b => b.toString(16).padStart(2, '0')).join('');
  // The upload is complete. Keep its metadata and placement, release the File.
  for (const item of draft.pendingFiles) delete item.file;
  state.outbox.set(id, { id, room, draft, resolvesId: draft.resolving?.id, status: 'queued' });
  try { localStorage.setItem(sendKey(room, id), stored(draft)); }
  catch (_) { warnStorage(); }
}

export function forgetSend({ room, id }) {
  state.outbox.delete(id);
  if (!state.me) return;
  try { localStorage.removeItem(sendKey(room, id)); }
  catch (_) { warnStorage(); }
}

// A different tab may have retried, edited or discarded this recovered copy.
export function forgetStoredCopy(key) {
  if (!key || !state.me || !key.startsWith(prefix('outbox'))) return;
  const send = state.outbox.get(key.slice(key.lastIndexOf(':') + 1));
  if (!send || send.status !== 'failed' || key !== sendKey(send.room, send.id)) return;
  state.outbox.delete(send.id);
  return send.room;
}

export function hasDraft(room) {
  return state.drafts.has(room) || [...state.outbox.values()].some(s => s.room === room && s.status === 'failed');
}

export function clearDrafts() {
  clearTimeout(timer);
  dirty.clear();
  if (state.me) {
    const scope = prefix();
    const outbox = prefix('outbox');
    try {
      for (const key of Object.keys(localStorage)) {
        if (key.startsWith(scope) || key.startsWith(outbox)) localStorage.removeItem(key);
      }
    } catch (_) { warnStorage(); }
  }
  state.drafts.clear();
  state.outbox.clear();
  warned = false;
}
