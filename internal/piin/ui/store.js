// Single state writer & rAF-batched view invalidation scheduler.
// Eliminates per-message /api/rooms refetch cascades by applying SSE deltas directly.

import { state, updateDocumentTitle } from './state.js';

const listeners = new Map(); // area -> Set<fn>
const dirtyAreas = new Set();
let rafScheduled = false;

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
  const archivedAt = detail.archived_at ?? '';
  if (detail.name === state.currentRoom) {
    state.roomDetail = { ...(state.roomDetail || {}), ...detail, archived_at: archivedAt };
    if (archivedAt) {
      state.roomCanPost = false;
      state.roomCanBoard = false;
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
      ...(nowArchived ? { unread_count: 0, read_only: true, can_board: false } : {}),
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

export function applyIncomingMessageDelta(m) {
  if (!m || !m.room) return;
  const isMe = Boolean(state.me && m.author === state.me.name);
  const isViewingRoom = state.view === 'room' && state.currentRoom === m.room;

  let room = state.rooms.find(r => r.name === m.room);
  if (!room) {
    room = {
      name: m.room, project: '', topic: '', autonomy: 'ask-on-major', lead_agent: '',
      board_rev: 0, last_message_id: 0, last_message_at: '', unread_count: 0, open_questions: 0,
      read_only: false, can_board: Boolean(state.me?.perms?.includes('board'))
    };
    state.rooms.unshift(room);
  }
  if (m.id > (room.last_message_id || 0)) {
    room.last_message_id = m.id;
    room.last_message_at = m.created_at;
    if (!isMe && !isViewingRoom) {
      room.unread_count = (room.unread_count || 0) + 1;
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
    if (m.kind === 'decision' && !state.overview.recent_decisions.some(d => d.id === m.id)) {
      state.overview.recent_decisions.unshift(m);
      if (state.overview.recent_decisions.length > 8) state.overview.recent_decisions.pop();
    }
    const ovRoom = state.overview.rooms.find(r => r.name === m.room);
    if (ovRoom) {
      ovRoom.last_message_id = room.last_message_id;
      ovRoom.last_message_at = room.last_message_at;
      ovRoom.unread_count = room.unread_count;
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
    state.messages.push(m);
  }
  if (state.decisionMessages) {
    const di = state.decisionMessages.findIndex(x => x.id === m.id);
    if (m.kind === 'decision') {
      if (di >= 0) state.decisionMessages[di] = m;
      else state.decisionMessages.push(m);
    } else if (di >= 0) {
      state.decisionMessages.splice(di, 1);
    }
  }
  syncAskState(m, prev);
  return { existed: idx >= 0, prev };
}

// Updates an existing message (edit / resolve) across openQuestions, overview, and ONLY replaces
// in state.messages / state.decisionMessages if that message is already loaded in the current room.
export function updateMessageInStore(m) {
  if (!m) return { inTimeline: false, prev: null };
  let prev = state.openQuestions.find(q => q.id === m.id) || null;
  let inTimeline = false;
  if (m.room === state.currentRoom) {
    const idx = state.messages.findIndex(x => x.id === m.id);
    if (idx >= 0) {
      prev = state.messages[idx];
      state.messages[idx] = m;
      inTimeline = true;
    }
    if (state.decisionMessages) {
      const di = state.decisionMessages.findIndex(x => x.id === m.id);
      if (m.kind === 'decision' && di >= 0) {
        state.decisionMessages[di] = m;
        inTimeline = true;
      } else if (m.kind !== 'decision' && di >= 0) {
        state.decisionMessages.splice(di, 1);
        inTimeline = true;
      }
    }
  }
  if (state.overview?.recent_decisions) {
    const oi = state.overview.recent_decisions.findIndex(d => d.id === m.id);
    if (oi >= 0) {
      if (m.kind === 'decision') state.overview.recent_decisions[oi] = m;
      else state.overview.recent_decisions.splice(oi, 1);
    }
  }
  syncAskState(m, prev);
  return { inTimeline, prev };
}

export function removeMessageFromState(id, roomName) {
  const prev = state.messages.find(m => m.id === id) || state.openQuestions.find(q => q.id === id);
  state.messages = state.messages.filter(m => m.id !== id);
  if (state.decisionMessages) {
    state.decisionMessages = state.decisionMessages.filter(m => m.id !== id);
  }
  const hadOpenAsk = state.openQuestions.some(q => q.id === id) || (prev && prev.kind === 'ask_human' && !prev.resolved_at);
  state.openQuestions = state.openQuestions.filter(q => q.id !== id);
  if (state.overview) {
    state.overview.open_questions = state.overview.open_questions.filter(q => q.id !== id);
    state.overview.recent_decisions = state.overview.recent_decisions.filter(d => d.id !== id);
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

export function markRoomLocallyRead(roomName) {
  const r = state.rooms.find(x => x.name === roomName);
  if (r && r.unread_count > 0) {
    r.unread_count = 0;
    const ovR = state.overview?.rooms?.find(x => x.name === roomName);
    if (ovR) ovR.unread_count = 0;
    invalidate('nav');
  }
}

export function removeRoomFromState(roomName) {
  state.rooms = state.rooms.filter(r => r.name !== roomName);
  state.openQuestions = state.openQuestions.filter(q => q.room !== roomName);
  if (state.overview) {
    state.overview.rooms = state.overview.rooms.filter(r => r.name !== roomName);
    state.overview.open_questions = state.overview.open_questions.filter(q => q.room !== roomName);
    state.overview.recent_decisions = state.overview.recent_decisions.filter(d => d.room !== roomName);
  }
  state.drafts.delete(roomName);
  updateDocumentTitle();
  invalidate('nav', 'header');
  if (state.view === 'overview') invalidate('overview');
}
