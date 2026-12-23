import { english, sessionExpired } from './language.js';
// SSE live sync, explicit POST /read cursor (B5/S3), and non-destructive room catch-up (D2).
// Refetches /api/rooms ONLY on initial load, SSE reconnect, and focus-resume — NEVER per message!

import { $, TOKEN_KEY, state, roomApi, api } from './state.js';
import {
  setRoomsData, applyPresence, applyRoomDetail, applyIncomingMessageDelta,
  updateMessageInStore, removeMessageFromState, markRoomLocallyRead, removeRoomFromState,
  readRoomPage, saveRoomSnapshot, evictRoomSnapshot, markRoomSnapshotsStale, invalidate
} from './store.js';
import { ingestLiveMessage, patchMessageNode, removeMessageNode, renderTimelineFull, isNearBottom } from './timeline.js';
import { renderOverview } from './overview.js';
import { renderRoomPanel, showBoardConflict } from './panel.js';
import { renderNav } from './nav.js';
import { restoreRoomDraft, syncComposerAccess } from './composer.js';
import { confirmSend } from './outbox.js';
import { acknowledgeRead, isFreshMention, observeMentions, readTarget, resetUnread, syncUnread } from './unread.js';

let hooks = {};
let roomsInFlight = null;

export function initSync(h) {
  hooks = h;
}

export function setConnUI(live) {
  state.sseConnected = live;
  $('connDot').classList.toggle('live', live);
  $('connText').textContent = live ? (english ? 'Live' : '实时') : (english ? 'Reconnecting' : '重连中');
  $('offlineBanner').hidden = live;
}

export async function refreshRooms(force = false) {
  const account = state.me;
  if (!account || (!force && roomsInFlight?.account === account)) return;
  const request = {account};
  roomsInFlight = request;
  const seq = state.navSeq;
  try {
    const data = await api('/api/rooms?include_archived=1&include=open_questions');
    if (account !== state.me || request !== roomsInFlight) return;
    if (data.my_rooms) account.rooms = data.my_rooms;
    if (data.my_perms && (data.me_role !== account.role || data.my_perms.join() !== account.perms.join())) {
      account.role = data.me_role;
      account.perms = data.my_perms;
      hooks.renderAccount(account);
      invalidate('panel');
    }
    setRoomsData(data.rooms || [], data.open_questions || []);
    if (state.currentRoom && seq === state.navSeq && !state.rooms.some(r => r.name === state.currentRoom)) {
      leaveRemovedRoom(state.currentRoom);
      return;
    }
    if (state.view === 'overview') {
      await refreshOverview();
    }
  } finally {
    if (roomsInFlight === request) roomsInFlight = null;
  }
}

function leaveRemovedRoom(room) {
  removeRoomFromState(room);
  if (room !== state.currentRoom) return;
  resetUnread();
  ++state.navSeq;
  state.currentRoom = state.roomDetail = state.overview = null;
  state.messages = [];
  state.roomMembers = [];
  state.askMessages = null;
  state.roomCanPost = state.roomCanBoard = state.boardEditing = state.boardDirty = false;
  state.editingMsgId = 0;
  state.editingDraftText = '';
  restoreRoomDraft(null);
  $('timelineCol').replaceChildren();
  $('boardReadView').replaceChildren();
  $('overviewView').replaceChildren();
  if (state.rooms.length) hooks.selectRoom(state.rooms[0].name, {replace:true});
  else hooks.selectOverview({replace:true});
}

export async function refreshOverview() {
  const account = state.me;
  const data = await api('/api/overview');
  if (account !== state.me) return;
  state.overview = data;
  if (Array.isArray(data.presence)) applyPresence(data.presence);
  renderOverview();
}

// Recheck visibility and unseen mentions when the debounce expires.
export function scheduleMarkRead() {
  clearTimeout(state.markReadTimer);
  const room = state.currentRoom;
  const seq = state.navSeq;
  const lastId = state.messages.at(-1)?.id || 0;
  const boardRev = state.roomDetail?.board_rev || 0;
  if (!room || (!lastId && !boardRev) || state.filterKind !== 'all' || document.hidden || state.roomLoading) return;
  state.markReadTimer = setTimeout(async () => {
    if (room !== state.currentRoom || seq !== state.navSeq || document.hidden ||
        state.filterKind !== 'all' || state.roomLoading) return;
    const dialog = document.querySelector('dialog[open]');
    if (dialog) {
      dialog.addEventListener('close', scheduleMarkRead, { once: true });
      return;
    }
    if ($('stage').inert) {
      $('stage').addEventListener('focusin', () => { observeMentions(); scheduleMarkRead(); }, { once: true });
      return;
    }
    const through = readTarget(lastId, isNearBottom());
    if (through === null) return;
    try {
      const ack = await api(roomApi(room, '/read'), {
        method: 'POST',
        json: { last_read_id: through, board_rev: boardRev }
      });
      if (seq === state.navSeq) {
        acknowledgeRead(ack.last_read_id);
        markRoomLocallyRead(room, ack.last_read_id);
      }
    } catch (_) {}
  }, 400);
}

// D2 FIX: Non-destructive catch-up for the currently open room (preserves board draft, composer draft, scroll!).
export async function catchUpOpenRoom(replaceMessages = false) {
  if (!state.currentRoom || state.roomLoading) return;
  const room = state.currentRoom;
  const seq = state.navSeq;
  try {
    const data = await readRoomPage(room, replaceMessages ? 0 : state.messages.at(-1)?.id);
    if (!data || state.currentRoom !== room || state.navSeq !== seq) return;

    data.messages?.forEach(confirmSend);
    const couldPost = state.roomCanPost;
    state.roomMembers = data.members || [];
    state.roomCanPost = data.can_post !== false;
    state.roomCanBoard = data.can_board !== false;
    applyRoomDetail(data.room);
    syncComposerAccess();

    if (data.replace) {
      state.messages = data.messages || [];
      state.hasMoreOlder = Boolean(data.has_more);
      state.askMessages = null;
      syncUnread(data);
      renderTimelineFull(true);
    } else if (data.has_more) {
      // Gap exceeds 100 messages (e.g. after long sleep): reload latest tail cleanly.
      return catchUpOpenRoom(true);
    } else {
      if (couldPost !== state.roomCanPost) renderTimelineFull(true);
      for (const m of data.messages || []) ingestLiveMessage(m, false);
      syncUnread(data);
    }
    saveRoomSnapshot();
    scheduleMarkRead();
    return true;
  } catch (err) {
    if (err?.status === 403 || err?.status === 404) evictRoomSnapshot(room);
    return false;
  }
}

export function startSSE() {
  stopSSE();
  if (!state.token) return;
  const ctrl = new AbortController();
  state.sseAbort = ctrl;
  let backoff = 1200;

  (async () => {
    while (!ctrl.signal.aborted && state.token) {
      try {
        const res = await fetch('/api/events', {
          headers: { Authorization: 'Bearer ' + state.token },
          signal: ctrl.signal
        });
        if (ctrl.signal.aborted) return;
        if (res.status === 401) {
          localStorage.removeItem(TOKEN_KEY);
          state.token = '';
          state.onUnauthorized?.(sessionExpired);
          return;
        }
        if (!res.ok || !res.body) throw new Error(`HTTP ${res.status}`);

        setConnUI(true);
        backoff = 1200;
        markRoomSnapshotsStale();
        // On reconnect an ACL update may have removed the open room.
        refreshRooms(true).then(() => catchUpOpenRoom(false)).catch(() => {});

        const reader = res.body.getReader();
        const dec = new TextDecoder();
        let buf = '';
        // 40s stale-stream watchdog: server sends `: ping` every 15s; abort half-open TCP sockets cleanly!
        let stallTimer = null;
        const armWatchdog = () => {
          clearTimeout(stallTimer);
          stallTimer = setTimeout(() => { try { reader.cancel(); } catch (_) {} }, 40000);
        };
        armWatchdog();
        try {
          while (true) {
            const { done, value } = await reader.read();
            if (done) break;
            armWatchdog();
            buf += dec.decode(value, { stream: true });
            let idx;
            while ((idx = buf.indexOf('\n\n')) !== -1) {
              const chunk = buf.slice(0, idx);
              buf = buf.slice(idx + 2);
              handleSSEChunk(chunk);
            }
          }
        } finally {
          clearTimeout(stallTimer);
        }
      } catch (err) {
        if (ctrl.signal.aborted) return;
      }
      // The server closes this stream on a grant change. Recheck access
      // before acknowledging the previous room on the next catch-up.
      clearTimeout(state.markReadTimer);
      setConnUI(false);
      await new Promise(r => setTimeout(r, backoff));
      backoff = Math.min(backoff * 1.7, 15000);
    }
  })();
}

export function stopSSE() {
  if (state.sseAbort) {
    state.sseAbort.abort();
    state.sseAbort = null;
  }
}

function handleSSEChunk(chunk) {
  const dataLines = chunk.split('\n').filter(l => l.startsWith('data:')).map(l => l.slice(5).trim());
  if (dataLines.length === 0) return;
  let ev;
  try { ev = JSON.parse(dataLines.join('\n')); } catch (_) { return; }

  if (ev.type === 'join_requests' && ev.join_requests) {
    hooks.receiveJoinRequests(ev.join_requests);
    return;
  }

  if (ev.type === 'presence' && Array.isArray(ev.presence)) {
    applyPresence(ev.presence);
    return;
  }

  if (ev.type === 'message' && ev.message) {
    const m = ev.message;
    confirmSend(m);
    applyIncomingMessageDelta(m);
    if (state.view === 'room' && m.room === state.currentRoom) {
      ingestLiveMessage(m, true);
    }
    return;
  }

  if ((ev.type === 'message_updated' || ev.type === 'resolved') && ev.message) {
    const m = ev.message;
    confirmSend(m);
    const { inTimeline } = updateMessageInStore(m);
    if (inTimeline && state.view === 'room' && m.room === state.currentRoom) {
      patchMessageNode(m);
    } else if (m.room === state.currentRoom && !state.roomLoading) {
      catchUpOpenRoom();
    } else if (m.room !== state.currentRoom) {
      refreshRooms().catch(() => {});
    }
    return;
  }

  if (ev.type === 'message_deleted' && ev.message_id) {
    const offPageTarget = ev.room === state.currentRoom && isFreshMention(ev.message_id) &&
      ev.message_id < state.messages[0]?.id;
    removeMessageFromState(ev.message_id, ev.room);
    if (state.view === 'room' && ev.room === state.currentRoom) {
      // Hold the read position until we know whether another off-page mention follows.
      if (offPageTarget) catchUpOpenRoom();
      else removeMessageNode(ev.message_id);
    } else if (ev.room !== state.currentRoom) {
      refreshRooms().catch(() => {});
    }
    return;
  }

  if (ev.type === 'room_cleared' && ev.room) {
    evictRoomSnapshot(ev.room);
    if (state.view === 'room' && ev.room === state.currentRoom) {
      resetUnread();
      catchUpOpenRoom(true);
    }
    refreshRooms().catch(() => {});
    return;
  }

  if (ev.type === 'room_deleted' && ev.room) {
    leaveRemovedRoom(ev.room);
    return;
  }

  if ((ev.type === 'board' || ev.type === 'room') && ev.room_info) {
    const prevRev = state.roomDetail?.board_rev || 0;
    const wasArchived = Boolean(state.roomDetail?.archived_at);
    applyRoomDetail(ev.room_info);
    if (ev.room_info.name === state.currentRoom && wasArchived !== Boolean(state.roomDetail?.archived_at)) {
      // Reopening needs the server's per-member access before enabling actions.
      if (wasArchived) catchUpOpenRoom();
      else renderTimelineFull(true);
    }
    if (ev.room_info.name === state.currentRoom && state.boardEditing) {
      if (ev.type === 'board' && ev.room_info.board_rev > state.boardEditBaseRev && ev.room_info.board_rev !== prevRev) {
        showBoardConflict(ev.room_info);
      }
    } else if (ev.room_info.name === state.currentRoom) {
      renderRoomPanel();
    }
    if (state.view === 'overview') invalidate('overview');
    renderNav();
  }
}
