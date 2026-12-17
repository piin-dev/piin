// Single state writer & rAF-batched view invalidation scheduler.
// Eliminates per-message /api/rooms refetch cascades by applying SSE deltas directly.

import { state, messageMentionsMe, updateDocumentTitle, api, roomApi } from './state.js';
import { discardDraft, forgetSend, scheduleDraftSave } from './drafts.js';

const listeners = new Map(); // area -> Set<fn>
const dirtyAreas = new Set();
const roomCache = new Map(); // room -> { roomDetail, messages, hasMoreOlder, members, canPost, canBoard, stale }
const MAX_ROOM_CACHE = 12;
const MAX_CACHED_MESSAGES = 50;
let rafScheduled = false;

// One open-room read can be superseded by navigation or a newer refresh.
// Replay writes observed during the request before accepting its older snapshot.
let reading;
const pendingChanges = new Map();

function recordChange(room, id, message, added = false) {
  if (!reading || reading.room !== room) return;
  const changes = reading.changes;
  changes.set(id, { message, added: added || changes.get(id)?.added });
}

export async function readRoomPage(room, since = 0) {
  if (reading?.room === room) since = Math.min(since, reading.since);
  const read = { room, since, changes: new Map() };
  reading = read;
  const query = since ? `since_id=${since}&limit=100` : 'latest=1&limit=50';
  try {
    const data = await api(`${roomApi(room, '/messages')}?${query}&advance=false&include=first_unread_mention`);
    if (reading !== read) return null;
    if (read.changes.size) {
      const messages = new Map((data.messages || []).map(m => [m.id, m]));
      for (const [id, { message, added }] of read.changes) {
        if (!message) messages.delete(id);
        else if (added || messages.has(id)) messages.set(id, message);
      }
      data.messages = [...messages.values()].sort((a, b) => a.id - b.id);
    }
    if (pendingChanges.size && data.messages) {
      data.messages = data.messages.map(m => pendingChanges.get(m.id) || m);
    }
    if (read.detail) data.room = read.detail;
    return { ...data, replace: !since };
  } finally {
    if (reading === read) reading = null;
  }
}

export function saveRoomSnapshot() {
  const room = state.currentRoom;
  if (!room || state.roomLoading || state.roomDetail?.name !== room) return;
  const summary = state.rooms.find(r => r.name === room);
  if (!summary || (summary.read_only && state.roomCanPost)) return evictRoomSnapshot(room);
  roomCache.delete(room);
  roomCache.set(room, {
    roomDetail: { ...state.roomDetail },
    messages: state.messages.slice(-MAX_CACHED_MESSAGES),
    hasMoreOlder: state.hasMoreOlder || state.messages.length > MAX_CACHED_MESSAGES,
    members: state.roomMembers.slice(),
    canPost: state.roomCanPost,
    canBoard: state.roomCanBoard,
    stale: reading?.room === room || !state.sseConnected
  });
  if (roomCache.size > MAX_ROOM_CACHE) roomCache.delete(roomCache.keys().next().value);
}

export function getRoomSnapshot(roomName) {
  if (!roomCache.has(roomName)) return null;
  const snap = roomCache.get(roomName);
  roomCache.delete(roomName);
  roomCache.set(roomName, snap);
  return {
    roomDetail: { ...snap.roomDetail },
    messages: snap.messages.slice(),
    hasMoreOlder: snap.hasMoreOlder,
    members: snap.members.slice(),
    canPost: snap.canPost,
    canBoard: snap.canBoard,
    stale: snap.stale
  };
}

export function evictRoomSnapshot(roomName) {
  if (roomName) roomCache.delete(roomName);
}

export function markRoomSnapshotsStale() {
  for (const snap of roomCache.values()) snap.stale = true;
}

export function clearRoomSnapshots() {
  reading = null;
  pendingChanges.clear();
  roomCache.clear();
}

export function onInvalidate(area, fn) {
  if (!listeners.has(area)) listeners.set(area, new Set());
  listeners.get(area).add(fn);
}

export function invalidate(...areas) {
  for (const a of areas) dirtyAreas.add(a);
  if (rafScheduled) return;
  rafScheduled = true;
  requestAnimationFrame(() => {
    rafScheduled = false;
    const batch = Array.from(dirtyAreas);
    dirtyAreas.clear();
    for (const area of batch) {
      const fns = listeners.get(area);
      if (fns) fns.forEach(fn => fn());
    }
  });
}

export function setRoomsData(rooms, openQuestions = null) {
  state.rooms = rooms || [];
  for (const [name, cached] of roomCache) {
    const room = state.rooms.find(r => r.name === name);
    if (!room || Boolean(room.archived_at) !== Boolean(cached.roomDetail.archived_at) ||
        (room.read_only && cached.canPost)) evictRoomSnapshot(name);
  }
  for (const send of state.outbox.values()) {
    if (!state.rooms.some(r => r.name === send.room)) forgetSend(send);
  }
  for (const room of state.drafts.keys()) {
    if (!state.rooms.some(r => r.name === room)) discardDraft(room);
  }
  if (Array.isArray(openQuestions)) {
    state.openQuestions = openQuestions;
  }
  updateDocumentTitle();
  invalidate('nav', 'header');
}

export function mergeMembersWithPresence(members, presence, roomName = '') {
  if (!Array.isArray(members) || members.length === 0) return members || [];
  const pMap = new Map((presence || []).map(p => [p.name, p]));
  const nowIso = new Date().toISOString();
  const next = members.map(m => {
    const p = pMap.get(m.name);
    if (p) {
      let status = p.status || 'active';
      if (status === 'listening' && roomName && Array.isArray(p.rooms) && p.rooms.length > 0 && !p.rooms.includes(roomName)) {
        status = 'active';
      }
      const lastSeen = (p.last_seen && (!m.last_seen || p.last_seen > m.last_seen)) ? p.last_seen : (m.last_seen || p.last_seen || '');
      return { ...m, status, last_seen: lastSeen };
    }
    const wasOnline = m.status === 'listening' || m.status === 'active';
    return { ...m, status: 'offline', last_seen: m.last_seen || (wasOnline ? nowIso : '') };
  });
  const rank = (s) => (s === 'listening' ? 0 : s === 'active' ? 1 : 2);
  next.sort((a, b) => {
    const ra = rank(a.status), rb = rank(b.status);
    if (ra !== rb) return ra - rb;
    if (a.status === 'offline' && a.last_seen !== b.last_seen) {
      if (!a.last_seen) return 1;
      if (!b.last_seen) return -1;
      return b.last_seen.localeCompare(a.last_seen);
    }
    return a.name.localeCompare(b.name);
  });
  return next;
}

export function applyPresence(list) {
  const next = list || [];
  const sig = next.map(p => `${p.name}:${p.status}:${(p.rooms || []).join(',')}`).join('|');
  if (sig === state.presenceSig) return false;
  state.presenceSig = sig;
  state.presence = next;
  if (state.roomMembers?.length) {
    state.roomMembers = mergeMembersWithPresence(state.roomMembers, next, state.currentRoom || '');
  }
  if (state.overview) {
    state.overview.presence = next;
    if (state.overview.members?.length) {
      state.overview.members = mergeMembersWithPresence(state.overview.members, next);
    }
  }
  invalidate('presence');
  return true;
}

export function applyRoomDetail(detail) {
  if (!detail || !detail.name) return;
  if (reading?.room === detail.name) reading.detail = detail;
  const archivedAt = detail.archived_at ?? '';
  if (detail.name === state.currentRoom) {
    state.roomDetail = { ...(state.roomDetail || {}), ...detail, archived_at: archivedAt };
    if (archivedAt) {
      state.roomCanPost = false;
      state.roomCanBoard = false;
    }
  }
  const cached = roomCache.get(detail.name);
  if (cached) {
    const wasArchived = Boolean(cached.roomDetail?.archived_at);
    cached.roomDetail = { ...cached.roomDetail, ...detail, archived_at: archivedAt };
    if (archivedAt) {
      cached.canPost = false;
      cached.canBoard = false;
    } else if (wasArchived) {
      cached.stale = true;
    }
  }
  const idx = state.rooms.findIndex(r => r.name === detail.name);
  if (idx >= 0) {
    const prevArchived = Boolean(state.rooms[idx].archived_at);
    const nowArchived = Boolean(archivedAt);
    state.rooms[idx] = {
      ...state.rooms[idx],
      project: detail.project ?? state.rooms[idx].project,
      topic: detail.topic ?? state.rooms[idx].topic,
      autonomy: detail.autonomy ?? state.rooms[idx].autonomy,
      lead_agent: detail.lead_agent ?? state.rooms[idx].lead_agent,
      board_rev: detail.board_rev ?? state.rooms[idx].board_rev,
      board_updated_by: detail.board_updated_by ?? state.rooms[idx].board_updated_by,
      board_updated_at: detail.board_updated_at ?? state.rooms[idx].board_updated_at,
      archived_at: archivedAt,
      ...(nowArchived ? { unread_count: 0, unread_mentions: 0, read_only: true, can_board: false } : {}),
      ...(prevArchived && !nowArchived ? { read_only: false, can_board: Boolean(state.me?.perms?.includes('board') || state.me?.perms?.includes('admin')) } : {})
    };
  } else {
    state.rooms.unshift({
      name: detail.name,
      project: detail.project || '',
      topic: detail.topic || '',
      autonomy: detail.autonomy || 'ask-on-major',
      lead_agent: detail.lead_agent || '',
      board_rev: detail.board_rev || 0,
      board_updated_by: detail.board_updated_by || '',
      board_updated_at: detail.board_updated_at || '',
      archived_at: archivedAt,
      last_message_id: 0,
      last_message_at: detail.created_at || '',
      unread_count: 0,
      unread_mentions: 0,
      open_questions: 0,
      read_only: Boolean(archivedAt),
      can_board: !archivedAt && Boolean(state.me?.perms?.includes('board') || state.me?.perms?.includes('admin'))
    });
  }
  if (state.overview?.rooms) {
    const oi = state.overview.rooms.findIndex(r => r.name === detail.name);
    if (archivedAt) {
      if (oi >= 0) {
        state.overview.rooms.splice(oi, 1);
        state.overview.archived_count = (state.overview.archived_count || 0) + 1;
      }
    } else if (oi >= 0) {
      state.overview.rooms[oi] = { ...state.overview.rooms[oi], ...detail, archived_at: '' };
    }
  }
  updateDocumentTitle();
  invalidate('nav', 'header', 'panel');
  if (state.view === 'overview') invalidate('overview');
}

function insertMessage(list, message) {
  if (!list.length || list.at(-1).id < message.id) list.push(message);
  else list.splice(list.findIndex(m => m.id > message.id), 0, message);
}

export function applyIncomingMessageDelta(m) {
  if (!m || !m.room) return;
  recordChange(m.room, m.id, m, true);
  const isMe = Boolean(state.me && m.author === state.me.name);

  let room = state.rooms.find(r => r.name === m.room);
  if (!room) {
    room = {
      name: m.room, project: '', topic: '', autonomy: 'ask-on-major', lead_agent: '',
      board_rev: 0, last_message_id: 0, last_message_at: '', unread_count: 0, unread_mentions: 0, open_questions: 0,
      read_only: false, can_board: Boolean(state.me?.perms?.includes('board'))
    };
    state.rooms.unshift(room);
  }
  if (m.id > (room.last_message_id || 0)) {
    room.last_message_id = m.id;
    room.last_message_at = m.created_at;
    if (!isMe) {
      room.unread_count = (room.unread_count || 0) + 1;
      if (messageMentionsMe(m)) {
        room.unread_mentions = (room.unread_mentions || 0) + 1;
      }
    }
  }
  const cached = m.room !== state.currentRoom ? roomCache.get(m.room) : null;
  if (cached) {
    const ci = cached.messages.findIndex(x => x.id === m.id);
    if (ci >= 0) {
      cached.messages[ci] = m;
    } else {
      insertMessage(cached.messages, m);
      if (cached.messages.length > MAX_CACHED_MESSAGES) {
        cached.messages.splice(0, cached.messages.length - MAX_CACHED_MESSAGES);
        cached.hasMoreOlder = true;
      }
    }
  }
  if (m.kind === 'ask_human' && !m.resolved_at) {
    if (!state.openQuestions.some(q => q.id === m.id)) {
      state.openQuestions.unshift(m);
      room.open_questions = (room.open_questions || 0) + 1;
    }
  }
  if (state.overview) {
    if (m.kind === 'ask_human' && !m.resolved_at && !state.overview.open_questions.some(q => q.id === m.id)) {
      state.overview.open_questions.unshift(m);
    }
    const ovRoom = state.overview.rooms.find(r => r.name === m.room);
    if (ovRoom) {
      ovRoom.last_message_id = room.last_message_id;
      ovRoom.last_message_at = room.last_message_at;
      ovRoom.unread_count = room.unread_count;
      ovRoom.unread_mentions = room.unread_mentions || 0;
      ovRoom.open_questions = room.open_questions;
    }
  }
  updateDocumentTitle();
  invalidate('nav', 'header');
  if (state.view === 'overview') invalidate('overview');
}

// Appends a newly arriving message to the currently open room's timeline ONLY if it belongs to currentRoom.
export function appendMessageToCurrentTimeline(m) {
  if (!m || m.room !== state.currentRoom) return { existed: false, prev: null };
  const idx = state.messages.findIndex(x => x.id === m.id);
  let prev = null;
  if (idx >= 0) {
    prev = state.messages[idx];
    state.messages[idx] = m;
  } else {
    insertMessage(state.messages, m);
  }
  if (state.askMessages) {
    const ai = state.askMessages.findIndex(x => x.id === m.id);
    if (m.kind === 'ask_human') {
      if (ai >= 0) state.askMessages[ai] = m;
      else insertMessage(state.askMessages, m);
    } else if (ai >= 0) {
      state.askMessages.splice(ai, 1);
    }
  }
  syncAskState(m, prev);
  return { existed: idx >= 0, prev };
}

// Keep the typed draft and attachments when a question is closed or withdrawn elsewhere.
function clearReplyTarget(room, id) {
  const draft = state.drafts.get(room);
  if (draft?.resolving?.id === id) {
    draft.resolving = null;
    if (draft.text.trim() || draft.pendingFiles.length) scheduleDraftSave(room);
    else discardDraft(room);
  }
  if (state.currentRoom === room && state.resolving?.id === id) {
    state.resolving = null;
    invalidate('reply');
  }
}

// SSE or a later operation can take ownership before the HTTP response arrives.
// Only the outstanding change may commit or roll back its own preview.
export async function changeMessage(original, patch, url, options, render) {
  const preview = { ...original, ...patch };
  const { id } = original;
  pendingChanges.set(id, preview);
  updateMessageInStore(preview, true);
  render(preview);
  let result;
  try {
    result = await api(url, options);
  } catch (err) {
    if (pendingChanges.get(id) !== preview) return false;
    updateMessageInStore(original);
    render(original);
    throw err;
  }
  if (pendingChanges.get(id) !== preview) return false;
  updateMessageInStore(result);
  render(result);
  return true;
}

// Only a confirmed change can detach the reply target from a draft.
export function updateMessageInStore(m, preview = false) {
  if (!m) return { inTimeline: false, prev: null };
  recordChange(m.room, m.id, m);
  if (!preview) {
    pendingChanges.delete(m.id);
    if (m.resolved_at || m.kind !== 'ask_human') clearReplyTarget(m.room, m.id);
  }
  let prev = state.openQuestions.find(q => q.id === m.id) || null;
  let inTimeline = false;
  if (m.room === state.currentRoom) {
    const idx = state.messages.findIndex(x => x.id === m.id);
    if (idx >= 0) {
      prev = state.messages[idx];
      state.messages[idx] = m;
      inTimeline = true;
    }
    if (state.askMessages) {
      const ai = state.askMessages.findIndex(x => x.id === m.id);
      if (m.kind === 'ask_human') {
        if (ai >= 0) state.askMessages[ai] = m;
        else insertMessage(state.askMessages, m);
        inTimeline = true;
      } else if (ai >= 0) {
        state.askMessages.splice(ai, 1);
        inTimeline = true;
      }
    }
  } else {
    const cached = roomCache.get(m.room);
    if (cached) {
      const ci = cached.messages.findIndex(x => x.id === m.id);
      if (ci >= 0) cached.messages[ci] = m;
    }
  }
  syncAskState(m, prev);
  return { inTimeline, prev };
}

export function removeMessageFromState(id, roomName) {
  pendingChanges.delete(id);
  recordChange(roomName, id, null);
  clearReplyTarget(roomName, id);
  const prev = state.messages.find(m => m.id === id) || state.openQuestions.find(q => q.id === id);
  state.messages = state.messages.filter(m => m.id !== id);
  if (state.askMessages) {
    state.askMessages = state.askMessages.filter(m => m.id !== id);
  }
  const cached = roomName ? roomCache.get(roomName) : null;
  if (cached) {
    cached.messages = cached.messages.filter(m => m.id !== id);
  }
  const hadOpenAsk = state.openQuestions.some(q => q.id === id) || (prev && prev.kind === 'ask_human' && !prev.resolved_at);
  state.openQuestions = state.openQuestions.filter(q => q.id !== id);
  if (state.overview) {
    state.overview.open_questions = state.overview.open_questions.filter(q => q.id !== id);
  }
  if (hadOpenAsk && roomName) {
    const r = state.rooms.find(x => x.name === roomName);
    if (r && r.open_questions > 0) r.open_questions--;
    const ovR = state.overview?.rooms?.find(x => x.name === roomName);
    if (ovR && ovR.open_questions > 0) ovR.open_questions--;
  }
  updateDocumentTitle();
  invalidate('nav', 'header');
  if (state.view === 'overview') invalidate('overview');
}

function syncAskState(m, prev) {
  const wasOpen = Boolean(
    state.openQuestions.some(q => q.id === m.id) ||
    (prev && prev.kind === 'ask_human' && !prev.resolved_at)
  );
  const isOpen = m.kind === 'ask_human' && !m.resolved_at;
  const r = state.rooms.find(x => x.name === m.room);
  const ovR = state.overview?.rooms?.find(x => x.name === m.room);

  if (wasOpen && !isOpen) {
    state.openQuestions = state.openQuestions.filter(q => q.id !== m.id);
    if (state.overview) state.overview.open_questions = state.overview.open_questions.filter(q => q.id !== m.id);
    if (r && r.open_questions > 0) r.open_questions--;
    if (ovR && ovR.open_questions > 0) ovR.open_questions--;
  } else if (!wasOpen && isOpen) {
    state.openQuestions.unshift(m);
    if (state.overview && !state.overview.open_questions.some(q => q.id === m.id)) {
      state.overview.open_questions.unshift(m);
    }
    if (r) r.open_questions = (r.open_questions || 0) + 1;
    if (ovR) ovR.open_questions = (ovR.open_questions || 0) + 1;
  } else if (isOpen) {
    const qi = state.openQuestions.findIndex(q => q.id === m.id);
    if (qi >= 0) state.openQuestions[qi] = m;
    if (state.overview) {
      const oqi = state.overview.open_questions.findIndex(q => q.id === m.id);
      if (oqi >= 0) state.overview.open_questions[oqi] = m;
    }
  }
  updateDocumentTitle();
  invalidate('nav', 'header');
  if (state.view === 'overview') invalidate('overview');
}

export function markRoomLocallyRead(roomName, throughId) {
  const r = state.rooms.find(x => x.name === roomName);
  if (r && (r.unread_count > 0 || r.unread_mentions > 0)) {
    // A jump may acknowledge only part of the room. Recount the loaded tail.
    if (r.last_message_id > throughId && (roomName !== state.currentRoom ||
        !state.messages.length || state.messages[0].id > throughId || state.messages.at(-1).id < r.last_message_id)) return;
    const remaining = r.last_message_id <= throughId ? [] :
      state.messages.filter(m => m.id > throughId && m.author !== state.me?.name);
    r.unread_count = remaining.length;
    r.unread_mentions = remaining.filter(m => messageMentionsMe(m)).length;
    const ovR = state.overview?.rooms?.find(x => x.name === roomName);
    if (ovR) {
      ovR.unread_count = r.unread_count;
      ovR.unread_mentions = r.unread_mentions;
    }
    updateDocumentTitle();
    invalidate('nav');
  }
}

export function removeRoomFromState(roomName) {
  state.rooms = state.rooms.filter(r => r.name !== roomName);
  state.openQuestions = state.openQuestions.filter(q => q.room !== roomName);
  if (state.overview) {
    state.overview.rooms = state.overview.rooms.filter(r => r.name !== roomName);
    state.overview.open_questions = state.overview.open_questions.filter(q => q.room !== roomName);
  }
  discardDraft(roomName);
  evictRoomSnapshot(roomName);
  for (const [id, m] of pendingChanges) if (m.room === roomName) pendingChanges.delete(id);
  for (const send of state.outbox.values()) if (send.room === roomName) forgetSend(send);
  updateDocumentTitle();
  invalidate('nav', 'header');
  if (state.view === 'overview') invalidate('overview');
}
