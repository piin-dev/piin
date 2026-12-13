// Application controller: bootstrap, SSE stream, navigation, uploads, board edits, and events.

import {
  $, TOKEN_KEY, THEME_KEY, PANEL_KEY, AUTONOMY_INFO, TEMPLATES, NUDGES, projectSlug,
  state, prefersReducedMotion, isCoarsePointer, isDesktop3Pane,
  toast, syncThemeUI, api, fetchThumb, fetchRawBlob, revokeThumbs,
  triggerDownloadBlob, openSheet, closeSheet, syncDesktopPanelPref,
  parseHash, updateDocumentTitle
} from './state.js';
import {
  esc, icon, colorFor, formatTime, formatFullTime, dayKey, dayLabel, copyText
} from './markdown.js';
import {
  renderNav, renderPresence, renderStageEmpty, renderStageHeader,
  renderHeaderBadges, renderRoomPanel, matchesFilter, renderTimelineFull,
  renderMessageHTML, hydrateImages, syncSendState, syncComposerAccess, renderPendingFiles,
  renderResolvingBar, syncComposerMode, autoGrowInput, renderQuickSwitcher,
  renderOverview, renderMentionMenu, renderTokensList, renderIssuedTokenBox,
  renderGrantMembersList, renderUpdateBanner
} from './render.js';

// --- Theme & Auth Callbacks ---
syncThemeUI();
matchMedia('(prefers-color-scheme: dark)').addEventListener('change', () => {
  if (!localStorage.getItem(THEME_KEY)) syncThemeUI();
});
state.onUnauthorized = (msg) => showLogin(msg);

function navigateOverview(replace = false) {
  if (location.hash === '#overview') {
    selectOverview();
    return;
  }
  if (replace) {
    history.replaceState(null, '', '#overview');
    selectOverview();
  } else {
    location.hash = '#overview';
  }
}

function navigateTo(room, msgId = 0, replace = false) {
  const hash = msgId ? `#room/${room}/${msgId}` : `#room/${room}`;
  if (location.hash === hash) {
    selectRoom(room, msgId);
    return;
  }
  if (replace) {
    history.replaceState(null, '', hash);
    selectRoom(room, msgId);
  } else {
    location.hash = hash;
  }
}

function showLogin(errMsg = '') {
  if (state.sseAbort) { state.sseAbort.abort(); state.sseAbort = null; }
  clearTimeout(state.refreshTimer);
  clearTimeout(state.markReadTimer);
  closeSheet(false);
  revokeThumbs();
  $('appView').hidden = true;
  $('loginView').hidden = false;
  $('loginSubmitBtn').disabled = false;
  $('loginSubmitBtn').textContent = '进入房间';
  if (errMsg) {
    $('loginError').textContent = errMsg;
    $('loginError').hidden = false;
  } else {
    $('loginError').hidden = true;
  }
  setTimeout(() => $('tokenInput').focus(), 30);
}

async function bootstrap() {
  if (!state.token) { showLogin(); return; }
  try {
    state.me = await api('/api/me', { skipAuthRedirect: true });
  } catch (e) {
    if (e.status === 401) {
      localStorage.removeItem(TOKEN_KEY);
      state.token = '';
      showLogin('Token 无效或已失效，请重新输入。');
      return;
    }
    $('loginView').hidden = true;
    $('appView').hidden = false;
    $('offlineBanner').hidden = false;
    $('connDot').className = 'dot';
    $('connText').textContent = '无法连接';
    toast('无法连接服务器，请检查网络后重试');
    return;
  }

  $('loginView').hidden = true;
  $('appView').hidden = false;
  $('meName').textContent = state.me.name;
  $('meAvatar').textContent = state.me.name.slice(0, 2);
  $('meAvatar').style.background = colorFor(state.me.name);
  $('kindAskWrap').hidden = state.me.role === 'human';
  const isAdmin = Boolean(state.me.perms?.includes('admin'));
  $('tokensBtn').hidden = !isAdmin;
  $('openTokensFromConnectBtn').hidden = !isAdmin;
  if ($('serverVerLabel')) {
    $('serverVerLabel').textContent = state.me.server_version ? `Piin v${state.me.server_version}` : '';
  }
  renderUpdateBanner(state.me.update);
  if (window.innerWidth < 900) $('presenceDetails').open = false;
  syncDesktopPanelPref();

  startSSE();
  await refreshRoomsImmediate();

  const target = parseHash();
  if (target?.view === 'overview') {
    await selectOverview();
  } else if (target?.room && state.rooms.some(r => r.name === target.room)) {
    await selectRoom(target.room, target.msgId);
  } else if (state.rooms.length > 0) {
    navigateTo(state.rooms[0].name, 0, true);
  } else {
    renderStageEmpty();
  }
}

function scheduleRefreshRooms(delay = 900) {
  if (state.refreshInFlight) { state.refreshDirty = true; return; }
  clearTimeout(state.refreshTimer);
  state.refreshTimer = setTimeout(() => refreshRoomsImmediate().catch(() => {}), delay);
}

async function refreshRoomsImmediate() {
  if (state.refreshInFlight) { state.refreshDirty = true; return; }
  state.refreshInFlight = true;
  state.refreshDirty = false;
  try {
    const data = await api('/api/rooms');
    state.rooms = data.rooms || [];
    state.openQuestions = data.open_questions || [];
    state.presence = data.presence || [];
    renderNav();
    updateDocumentTitle();
    renderHeaderBadges();
    if (state.view === 'overview') refreshOverviewImmediate().catch(() => {});
  } finally {
    state.refreshInFlight = false;
    if (state.refreshDirty) scheduleRefreshRooms(400);
  }
}

async function refreshOverviewImmediate() {
  const data = await api('/api/overview');
  state.overview = data;
  if (state.view === 'overview') renderOverview();
}

async function selectOverview() {
  if (state.boardEditing && state.boardDirty) {
    if (!confirm('白板有未保存的修改，确定切换到总览并放弃编辑吗？')) {
      if (state.currentRoom) history.replaceState(null, '', `#room/${state.currentRoom}`);
      return;
    }
  }
  const seq = ++state.navSeq;
  state.view = 'overview';
  state.boardEditing = false;
  state.boardDirty = false;
  closeSheet(false);

  $('appView').classList.add('overview-mode');
  $('curRoomHash').hidden = true;
  if ($('curRoomProject')) $('curRoomProject').hidden = true;
  $('curRoomName').textContent = '总览';
  $('curRoomTopic').textContent = '跨房间工作流、在线阵容、决议与截图';
  $('curRoomTopic').hidden = false;
  $('stageControls').hidden = true;
  $('composerWrap').hidden = true;
  $('timeline').hidden = true;
  $('newMsgPill').hidden = true;
  $('overviewView').hidden = false;
  renderNav();
  updateDocumentTitle();

  try {
    const data = await api('/api/overview');
    if (seq !== state.navSeq || state.view !== 'overview') return;
    state.overview = data;
    renderOverview();
  } catch (err) {
    if (seq !== state.navSeq) return;
    $('overviewView').innerHTML = `<div class="empty-state"><h2>加载总览失败</h2><p>${esc(err.message)}</p></div>`;
  }
}

async function selectRoom(name, highlightMsgID = 0) {
  if (state.boardEditing && state.boardDirty && name !== state.currentRoom) {
    if (!confirm('白板有未保存的修改，确定切换房间并放弃编辑吗？')) {
      if (state.currentRoom) history.replaceState(null, '', `#room/${state.currentRoom}`);
      return;
    }
  }

  const seq = ++state.navSeq;
  if (state.view === 'room' && name === state.currentRoom && state.messages.length > 0 && highlightMsgID) {
    await jumpToMessage(highlightMsgID);
    return;
  }

  const prevSummary = state.rooms.find(r => r.name === name);
  const prevUnread = prevSummary ? prevSummary.unread_count : 0;

  state.view = 'room';
  state.currentRoom = name;
  state.editingMsgId = 0;
  state.boardEditing = false;
  state.boardDirty = false;
  state.resolvesID = 0;
  state.resolvesMeta = null;
  state.unseenBelow = 0;
  $('appView').classList.remove('overview-mode');
  $('overviewView').hidden = true;
  $('timeline').hidden = false;
  $('curRoomHash').hidden = false;
  $('newMsgPill').hidden = true;
  renderResolvingBar();
  closeSheet(false);
  syncDesktopPanelPref();

  revokeThumbs($('lightboxDlg').open && state.lightboxFile ? state.lightboxFile.id : null);

  $('curRoomName').textContent = name;
  $('stageControls').hidden = false;
  $('composerWrap').hidden = false;
  $('timeline').setAttribute('aria-busy', 'true');
  if (prevSummary) prevSummary.unread_count = 0;
  renderNav();
  updateDocumentTitle();

  try {
    const data = await api(`/api/rooms/${encodeURIComponent(name)}/messages?latest=1&limit=50&advance=true`);
    if (seq !== state.navSeq) return;
    state.roomDetail = data.room;
    state.roomMembers = data.members || [];
    state.roomCanPost = data.can_post !== false;
    state.roomCanBoard = data.can_board !== false;
    state.messages = data.messages || [];
    state.hasMoreOlder = Boolean(data.has_more);

    state.unreadDividerId = 0;
    if (prevUnread > 0 && prevUnread <= state.messages.length) {
      const idx = state.messages.length - prevUnread;
      if (idx > 0 && state.messages[idx]) state.unreadDividerId = state.messages[idx].id;
    }

    renderStageHeader();
    renderRoomPanel();
    syncComposerAccess();
    renderTimelineFull();
    $('timeline').removeAttribute('aria-busy');

    if (highlightMsgID) {
      await jumpToMessage(highlightMsgID);
    } else {
      scrollToBottom(false);
    }
  } catch (err) {
    if (seq !== state.navSeq) return;
    $('timeline').removeAttribute('aria-busy');
    if (err.status === 404 || err.status === 403) {
      toast(`无法进入 #${name}：${err.message}`);
      if (state.rooms.length > 0 && state.rooms[0].name !== name) {
        navigateTo(state.rooms[0].name, 0, true);
      }
      return;
    }
    $('timelineCol').innerHTML = `
      <div class="empty-state">
        <h2>加载房间失败</h2>
        <p>${esc(err.message)}</p>
        <button type="button" class="btn btn-primary" style="margin-top:12px" data-retry-room="${esc(name)}">重试</button>
      </div>
    `;
  }
}

async function jumpToMessage(msgId) {
  for (let tries = 0; tries < 10; tries++) {
    if (state.messages.some(m => m.id === msgId)) break;
    if (!state.hasMoreOlder || state.messages.length === 0) break;
    await loadOlderMessages();
  }
  requestAnimationFrame(() => {
    const el = document.querySelector(`[data-msg-id="${msgId}"]`);
    if (el) {
      el.scrollIntoView({ behavior: prefersReducedMotion() ? 'auto' : 'smooth', block: 'center' });
      el.classList.remove('flash');
      void el.offsetWidth;
      el.classList.add('flash');
    }
  });
}

async function loadOlderMessages() {
  if (!state.currentRoom || !state.hasMoreOlder || state.messages.length === 0) return;
  const oldestId = state.messages[0].id;
  const tl = $('timeline');
  const prevHeight = tl.scrollHeight;
  const btn = tl.querySelector('[data-load-older]');
  if (btn) { btn.disabled = true; btn.textContent = '加载中…'; }
  try {
    const data = await api(`/api/rooms/${encodeURIComponent(state.currentRoom)}/messages?before_id=${oldestId}&limit=50&advance=false`);
    const older = data.messages || [];
    state.hasMoreOlder = Boolean(data.has_more);
    if (older.length > 0) {
      const existing = new Set(state.messages.map(m => m.id));
      state.messages = older.filter(m => !existing.has(m.id)).concat(state.messages);
      renderTimelineFull();
      tl.scrollTop += tl.scrollHeight - prevHeight;
    } else {
      renderTimelineFull();
    }
  } catch (e) {
    toast('加载更早消息失败：' + e.message);
    if (btn) { btn.disabled = false; btn.textContent = '加载更早消息'; }
  }
}

async function catchUpOpenRoom() {
  if (state.view !== 'room' || !state.currentRoom) return;
  const room = state.currentRoom;
  const lastId = state.messages.length > 0 ? state.messages[state.messages.length - 1].id : 0;
  const url = lastId > 0
    ? `/api/rooms/${encodeURIComponent(room)}/messages?since_id=${lastId}&limit=200&advance=false`
    : `/api/rooms/${encodeURIComponent(room)}/messages?latest=1&limit=50&advance=false`;
  try {
    const data = await api(url);
    if (state.currentRoom !== room) return;
    if (Array.isArray(data.members)) state.roomMembers = data.members;
    if (typeof data.can_post === 'boolean') state.roomCanPost = data.can_post;
    if (typeof data.can_board === 'boolean') state.roomCanBoard = data.can_board;
    syncComposerAccess();
    if (data.room && state.roomDetail) {
      const d = state.roomDetail;
      if (data.room.board_rev !== d.board_rev || data.room.topic !== d.topic ||
          data.room.autonomy !== d.autonomy || data.room.lead_agent !== d.lead_agent ||
          data.room.project !== d.project) {
        handleRoomOrBoardUpdate(data.room);
      }
    }
    for (const m of (data.messages || [])) ingestLiveMessage(m, false);
  } catch (_) {}
}

function scheduleMarkRead() {
  if (!state.currentRoom || document.visibilityState !== 'visible' || !isAtBottom()) return;
  if (state.messages.length === 0) return;
  clearTimeout(state.markReadTimer);
  state.markReadTimer = setTimeout(async () => {
    if (!state.currentRoom || document.visibilityState !== 'visible' || !isAtBottom()) return;
    const lastId = state.messages[state.messages.length - 1]?.id;
    if (!lastId) return;
    try {
      await api(`/api/rooms/${encodeURIComponent(state.currentRoom)}/messages?since_id=${Math.max(0, lastId - 1)}&limit=1&advance=true`);
    } catch (_) {}
  }, 1500);
}

function isAtBottom() {
  const tl = $('timeline');
  return tl.scrollHeight - tl.scrollTop - tl.clientHeight < 80;
}

function scrollToBottom(smooth = true) {
  const tl = $('timeline');
  tl.scrollTo({ top: tl.scrollHeight, behavior: (smooth && !prefersReducedMotion()) ? 'smooth' : 'auto' });
  state.unseenBelow = 0;
  $('newMsgPill').hidden = true;
}

// --- Live SSE (with client-side stale-stream watchdog for instant freshness) ---
async function startSSE() {
  if (state.sseAbort) state.sseAbort.abort();
  const ctrl = new AbortController();
  state.sseAbort = ctrl;
  let backoff = 1000;
  let hadConnectedOnce = false;

  while (!ctrl.signal.aborted) {
    const attemptCtrl = new AbortController();
    const onParentAbort = () => attemptCtrl.abort();
    ctrl.signal.addEventListener('abort', onParentAbort, { once: true });
    let watchdog = null;
    try {
      setConnUI(false, hadConnectedOnce ? '重连中' : '连接中');
      const res = await fetch('/api/events', {
        headers: { Authorization: 'Bearer ' + state.token },
        signal: attemptCtrl.signal
      });
      if (res.status === 401) {
        localStorage.removeItem(TOKEN_KEY);
        state.token = '';
        showLogin('会话已失效，请重新登录。');
        return;
      }
      if (!res.ok) throw new Error('HTTP ' + res.status);

      setConnUI(true, '实时');
      backoff = 1000;
      if (hadConnectedOnce) refreshRoomsImmediate().catch(() => {});
      hadConnectedOnce = true;
      catchUpOpenRoom();

      let lastActivity = Date.now();
      watchdog = setInterval(() => {
        if (Date.now() - lastActivity > 35000) attemptCtrl.abort();
      }, 10000);

      const reader = res.body.getReader();
      const decoder = new TextDecoder();
      let buf = '';
      while (true) {
        const { done, value } = await reader.read();
        if (done) break;
        lastActivity = Date.now();
        buf += decoder.decode(value, { stream: true });
        const chunks = buf.split('\n\n');
        buf = chunks.pop();
        for (const chunk of chunks) handleSSEChunk(chunk);
      }
    } catch (_) {
      if (ctrl.signal.aborted) return;
      setConnUI(false, '重连中');
      await new Promise(r => setTimeout(r, backoff));
      backoff = Math.min(backoff * 2, 10000);
    } finally {
      if (watchdog) clearInterval(watchdog);
      ctrl.signal.removeEventListener('abort', onParentAbort);
    }
  }
}

function setConnUI(ok, label) {
  state.sseConnected = ok;
  $('connDot').className = ok ? 'dot live' : 'dot';
  $('connText').textContent = label;
  $('offlineBanner').hidden = ok;
}

function handleSSEChunk(chunk) {
  let dataLine = '';
  for (const line of chunk.split('\n')) {
    if (line.startsWith('data:')) dataLine += line.slice(5).trim();
  }
  if (!dataLine) return;
  let ev;
  try { ev = JSON.parse(dataLine); } catch (_) { return; }

  if (ev.type === 'presence' && Array.isArray(ev.presence)) {
    const sig = JSON.stringify(ev.presence);
    if (sig !== state.presenceSig) {
      state.presenceSig = sig;
      state.presence = ev.presence;
      renderPresence();
      if (state.view === 'overview' && state.overview) {
        state.overview.presence = ev.presence;
        renderOverview();
      }
    }
    return;
  }

  if (ev.type === 'message' && ev.message) {
    const m = ev.message;
    if (m.kind === 'ask_human' && !m.resolved_at && !state.openQuestions.some(q => q.id === m.id)) {
      state.openQuestions.unshift(m);
      updateDocumentTitle();
    }
    if (m.room === state.currentRoom) {
      ingestLiveMessage(m, true);
    } else {
      const r = state.rooms.find(x => x.name === m.room);
      if (r) {
        r.unread_count = (r.unread_count || 0) + 1;
        r.last_message_id = Math.max(r.last_message_id || 0, m.id);
        r.last_message_at = m.created_at;
        if (m.kind === 'ask_human') r.open_questions = (r.open_questions || 0) + 1;
        state.rooms.sort((a, b) => (b.last_message_id - a.last_message_id) || a.name.localeCompare(b.name));
      } else {
        scheduleRefreshRooms(250);
      }
    }
    renderNav();
    renderHeaderBadges();
    scheduleRefreshRooms(150);
    return;
  }

  if (ev.type === 'message_updated' && ev.message) {
    const m = ev.message;
    if (m.kind === 'ask_human' && !m.resolved_at) {
      const qi = state.openQuestions.findIndex(q => q.id === m.id);
      if (qi >= 0) state.openQuestions[qi] = m;
      else state.openQuestions.unshift(m);
    } else {
      state.openQuestions = state.openQuestions.filter(q => q.id !== m.id);
    }
    const idx = state.messages.findIndex(x => x.id === m.id);
    if (idx !== -1) {
      state.messages[idx] = m;
      if (state.editingMsgId === m.id) state.editingMsgId = 0;
      renderTimelineFull();
    }
    renderNav();
    renderHeaderBadges();
    updateDocumentTitle();
    scheduleRefreshRooms(150);
    return;
  }

  if (ev.type === 'message_deleted' && ev.message_id) {
    const id = ev.message_id;
    state.openQuestions = state.openQuestions.filter(q => q.id !== id);
    if (state.editingMsgId === id) state.editingMsgId = 0;
    const prevLen = state.messages.length;
    state.messages = state.messages.filter(x => x.id !== id);
    if (state.messages.length !== prevLen) renderTimelineFull();
    renderNav();
    renderHeaderBadges();
    updateDocumentTitle();
    scheduleRefreshRooms(150);
    return;
  }

  if (ev.type === 'room_cleared' && ev.room) {
    if (state.view === 'room' && state.currentRoom === ev.room) {
      state.editingMsgId = 0;
      selectRoom(ev.room);
    }
    scheduleRefreshRooms(150);
    return;
  }

  if (ev.type === 'room_deleted' && ev.room) {
    state.rooms = state.rooms.filter(r => r.name !== ev.room);
    state.openQuestions = state.openQuestions.filter(q => q.room !== ev.room);
    renderNav();
    if (state.view === 'room' && state.currentRoom === ev.room) {
      state.currentRoom = null;
      toast(`房间 #${ev.room} 已被删除`);
      navigateOverview(true);
    }
    scheduleRefreshRooms(150);
    return;
  }

  if (ev.type === 'resolved' && ev.message) {
    const m = ev.message;
    if (m.resolved_at) {
      state.openQuestions = state.openQuestions.filter(q => q.id !== m.id);
    } else if (m.kind === 'ask_human' && !state.openQuestions.some(q => q.id === m.id)) {
      state.openQuestions.unshift(m);
    }
    const idx = state.messages.findIndex(x => x.id === m.id);
    if (idx !== -1) {
      state.messages[idx] = m;
      const existingEl = document.querySelector(`[data-msg-id="${m.id}"]`);
      if (existingEl && matchesFilter(m)) {
        const tmp = document.createElement('div');
        tmp.innerHTML = renderMessageHTML(m, state.messages[idx - 1], false);
        existingEl.replaceWith(tmp.firstElementChild);
        hydrateImages(document.querySelector(`[data-msg-id="${m.id}"]`));
      } else {
        renderTimelineFull();
      }
    }
    const r = state.rooms.find(x => x.name === m.room);
    if (r) r.open_questions = state.openQuestions.filter(q => q.room === m.room).length;
    renderNav();
    renderHeaderBadges();
    updateDocumentTitle();
    scheduleRefreshRooms(150);
    return;
  }

  if ((ev.type === 'board' || ev.type === 'room') && ev.room_info) {
    if (ev.room_info.name === state.currentRoom) handleRoomOrBoardUpdate(ev.room_info);
    scheduleRefreshRooms(150);
  }
}

function handleRoomOrBoardUpdate(info) {
  if (state.boardEditing && info.board_rev !== state.boardEditBaseRev) {
    state.roomDetail = info;
    renderStageHeader();
    $('boardMeta').textContent = `rev ${info.board_rev} · ${info.board_updated_by || 'system'} · ${formatTime(info.board_updated_at)}`;
    $('boardConflictText').textContent = `${info.board_updated_by || '其他成员'} 刚把白板更新到了 rev ${info.board_rev}。你可以先载入最新版本，或明确选择用你的内容覆盖保存。`;
    $('boardConflictBox').hidden = false;
    return;
  }
  state.roomDetail = info;
  renderStageHeader();
  renderRoomPanel();
}

function ingestLiveMessage(m, animate) {
  if (state.messages.some(x => x.id === m.id)) return;
  const wasBottom = isAtBottom();
  const last = state.messages[state.messages.length - 1];
  const inOrder = !last || m.id > last.id;

  state.messages.push(m);
  if (!inOrder) state.messages.sort((a, b) => a.id - b.id);
  if (!matchesFilter(m)) return;

  if (!inOrder || state.messages.length === 1) {
    renderTimelineFull();
  } else {
    const col = $('timelineCol');
    const empty = col.querySelector('.empty-state');
    if (empty) empty.remove();

    const prev = state.messages[state.messages.length - 2];
    const fragHTML = [];
    if (!prev || dayKey(prev.created_at) !== dayKey(m.created_at)) {
      fragHTML.push(`<div class="day-divider">${esc(dayLabel(m.created_at))}</div>`);
    }
    fragHTML.push(renderMessageHTML(m, prev, animate));
    const tmp = document.createElement('div');
    tmp.innerHTML = fragHTML.join('');
    for (const node of [...tmp.children]) col.appendChild(node);
    hydrateImages(col);
  }

  const isMine = state.me && m.author === state.me.name;
  if (isMine || wasBottom) {
    scrollToBottom(true);
    scheduleMarkRead();
  } else {
    state.unseenBelow++;
    $('newMsgPillText').textContent = `${state.unseenBelow} 条新消息`;
    $('newMsgPill').hidden = false;
  }
}

// --- Uploads & Sending ---
let nextUploadId = 1;
function uploadFileItem(item) {
  const room = state.currentRoom;
  if (!room) return;
  item.status = 'uploading';
  item.error = '';
  renderPendingFiles();
  const fd = new FormData();
  fd.append('file', item.file, item.name);
  api(`/api/rooms/${encodeURIComponent(room)}/files`, { method: 'POST', body: fd })
    .then(meta => {
      if (!state.pendingFiles.includes(item)) return;
      item.status = 'ready';
      item.meta = meta;
      renderPendingFiles();
    })
    .catch(err => {
      if (!state.pendingFiles.includes(item)) return;
      item.status = 'failed';
      item.error = err.message;
      renderPendingFiles();
      toast('上传失败：' + err.message);
    });
}

function queueUploads(fileList) {
  if (!state.currentRoom) return;
  for (const file of fileList) {
    const item = { tempId: nextUploadId++, name: file.name || `paste-${Date.now()}.png`, file, status: 'uploading', meta: null };
    state.pendingFiles.push(item);
    uploadFileItem(item);
  }
}

async function sendMessage() {
  if (!state.currentRoom || $('sendBtn').disabled) return;
  const ta = $('msgInput');
  const body = ta.value.trim();
  const readyIDs = state.pendingFiles.filter(f => f.status === 'ready').map(f => f.meta.id);
  if (!body && readyIDs.length === 0) return;

  const kind = state.resolvesID > 0 ? 'chat' : (document.querySelector('input[name="msgKind"]:checked')?.value || 'chat');
  const sendBtn = $('sendBtn');
  const sendIcon = $('sendIcon');

  ta.readOnly = true;
  sendBtn.disabled = true;
  sendBtn.setAttribute('aria-busy', 'true');
  sendIcon.innerHTML = `<use href="#i-spinner"/>`;
  sendIcon.classList.add('spin');

  try {
    const resolvesId = (state.resolvesID > 0 && state.resolvesMeta?.resolveOnSend !== false) ? state.resolvesID : 0;
    const msg = await api(`/api/rooms/${encodeURIComponent(state.currentRoom)}/messages`, {
      method: 'POST',
      json: { body, kind, file_ids: readyIDs, resolves_id: resolvesId }
    });
    ta.value = '';
    autoGrowInput();
    state.pendingFiles = [];
    state.resolvesID = 0;
    state.resolvesMeta = null;
    state.unreadDividerId = 0;
    $('kindChat').checked = true;
    syncComposerMode();
    renderPendingFiles();
    renderResolvingBar();
    ingestLiveMessage(msg, true);
    scheduleRefreshRooms(500);
  } catch (err) {
    toast('发送失败：' + err.message);
  } finally {
    ta.readOnly = false;
    sendBtn.removeAttribute('aria-busy');
    sendIcon.innerHTML = `<use href="#i-send"/>`;
    sendIcon.classList.remove('spin');
    syncSendState();
    ta.focus();
  }
}

async function exportRoomMinutes() {
  if (!state.roomDetail) return;
  const btn = $('exportBtn');
  btn.disabled = true;
  try {
    const all = [];
    let since = 0;
    for (let page = 0; page < 50; page++) {
      const res = await api(`/api/rooms/${encodeURIComponent(state.currentRoom)}/messages?since_id=${since}&limit=200&advance=false`);
      const batch = res.messages || [];
      all.push(...batch);
      if (!res.has_more || batch.length === 0) break;
      since = batch[batch.length - 1].id;
    }
    const decisions = all.filter(m => m.kind === 'decision');
    const openAsks = all.filter(m => m.kind === 'ask_human' && !m.resolved_at);
    const md = [
      `# #${state.roomDetail.name} 会议纪要`,
      state.roomDetail.topic ? `> ${state.roomDetail.topic}` : '',
      `\n## 共享白板 (rev ${state.roomDetail.board_rev})\n`,
      state.roomDetail.board || '（空）',
      `\n## 已定决议 (${decisions.length})\n`,
      decisions.length ? decisions.map(d => `- **${d.author}** (${formatFullTime(d.created_at)}): ${d.body}`).join('\n') : '- （暂无）',
      `\n## 待拍板提问 (${openAsks.length})\n`,
      openAsks.length ? openAsks.map(q => `- **${q.author}** (#${q.id}): ${q.body}`).join('\n') : '- （暂无）'
    ].filter(Boolean).join('\n');
    await copyText(md);
    toast(`已复制完整会议纪要（共扫描 ${all.length} 条消息）`);
  } catch (e) {
    toast('导出失败：' + e.message);
  } finally {
    btn.disabled = false;
  }
}

async function saveBoard(expectedRev) {
  if (!state.roomDetail) return;
  $('saveBoardBtn').disabled = true;
  $('forceSaveBoardBtn').disabled = true;
  try {
    const res = await api(`/api/rooms/${encodeURIComponent(state.currentRoom)}/board`, {
      method: 'PUT',
      json: { content: $('boardTextarea').value, expected_rev: expectedRev }
    });
    state.roomDetail = res.room;
    state.boardEditing = false;
    state.boardDirty = false;
    $('boardConflictBox').hidden = true;
    renderStageHeader();
    renderRoomPanel();
    toast(`白板已保存 (rev ${res.room.board_rev})`);
  } catch (err) {
    if (err.status === 409 && err.data?.room) {
      state.roomDetail = err.data.room;
      renderStageHeader();
      $('boardMeta').textContent = `rev ${err.data.room.board_rev} · ${err.data.room.board_updated_by || 'system'}`;
      $('boardConflictText').textContent = `保存冲突：${err.data.room.board_updated_by || '其他成员'} 已更新至 rev ${err.data.room.board_rev}。请选择载入最新版本，或明确覆盖保存。`;
      $('boardConflictBox').hidden = false;
    } else {
      toast('保存失败：' + err.message);
    }
  } finally {
    $('saveBoardBtn').disabled = false;
    $('forceSaveBoardBtn').disabled = false;
  }
}

function openQuickSwitcher() {
  $('qsInput').value = '';
  state.qsIdx = 0;
  renderQuickSwitcher();
  $('quickSwitchDlg').showModal();
  $('qsInput').focus();
}

function anchorPopover(popEl, triggerEl, preferAbove = false) {
  popEl.addEventListener('toggle', e => {
    if (e.newState !== 'open') return;
    const tr = triggerEl.getBoundingClientRect();
    const pr = popEl.getBoundingClientRect();
    let left = tr.left;
    if (left + pr.width > window.innerWidth - 12) left = window.innerWidth - pr.width - 12;
    if (left < 12) left = 12;
    let top = preferAbove ? (tr.top - pr.height - 6) : (tr.bottom + 6);
    if (top < 12) top = tr.bottom + 6;
    if (top + pr.height > window.innerHeight - 12) top = Math.max(12, tr.top - pr.height - 6);
    popEl.style.left = `${Math.round(left)}px`;
    popEl.style.top = `${Math.round(top)}px`;
  });
}

// --- Event Wiring ---
anchorPopover($('nudgePopover'), $('nudgeBtn'), true);
anchorPopover($('filterPopover'), $('filterBtn'), false);

$('revealTokenBtn').addEventListener('click', () => {
  const inp = $('tokenInput');
  const showing = inp.type === 'text';
  inp.type = showing ? 'password' : 'text';
  $('revealTokenBtn').setAttribute('aria-pressed', String(!showing));
  $('revealTokenBtn').setAttribute('aria-label', showing ? '显示 Token' : '隐藏 Token');
  $('revealTokenBtn').innerHTML = icon(showing ? 'eye' : 'eye-off');
});

$('loginForm').addEventListener('submit', async e => {
  e.preventDefault();
  const tok = $('tokenInput').value.trim();
  if (!tok) return;
  $('loginError').hidden = true;
  $('loginSubmitBtn').disabled = true;
  $('loginSubmitBtn').textContent = '验证中…';
  try {
    await api('/api/me', { tokenOverride: tok, skipAuthRedirect: true });
    state.token = tok;
    localStorage.setItem(TOKEN_KEY, tok);
    await bootstrap();
  } catch (err) {
    $('loginSubmitBtn').disabled = false;
    $('loginSubmitBtn').textContent = '进入房间';
    $('loginError').textContent = err.status === 401 ? 'Token 无效，请检查后重试。' : `连接失败：${err.message}`;
    $('loginError').hidden = false;
    $('tokenInput').focus();
    $('tokenInput').select();
  }
});

$('logoutBtn').addEventListener('click', () => {
  localStorage.removeItem(TOKEN_KEY);
  state.token = '';
  state.currentRoom = null;
  showLogin();
});
$('dismissUpdateBtn').addEventListener('click', () => {
  if (state.me?.update?.latest) localStorage.setItem('piin_dismissed_update', state.me.update.latest);
  $('updateBanner').hidden = true;
});

async function waitForServerAfterRestart(targetVersion) {
  for (let i = 0; i < 45; i++) {
    await new Promise(r => setTimeout(r, 800));
    try {
      const res = await fetch('/healthz', { cache: 'no-store' });
      if (res.ok) {
        const h = await res.json();
        if (!targetVersion || h.version === targetVersion || i >= 4) {
          toast(`已升级至 Piin v${h.version || targetVersion}，正在刷新页面…`);
          setTimeout(() => location.reload(), 400);
          return;
        }
      }
    } catch (_) {}
  }
  toast('服务仍在重启中，请稍后手动刷新页面');
}

$('applyUpdateBtn')?.addEventListener('click', async () => {
  const upd = state.me?.update;
  if (!upd?.latest) return;
  if (!confirm(`将从 GitHub Release 下载并校验 SHA-256，安装 Piin v${upd.latest} 后自动重启服务（约 5–15 秒）。继续吗？`)) return;
  const btn = $('applyUpdateBtn');
  btn.disabled = true;
  btn.textContent = '下载校验中…';
  try {
    const res = await api('/api/admin/update', { method: 'POST' });
    if (!res.updated) {
      toast(`当前已是最新版本 v${res.current || upd.current}`);
      $('updateBanner').hidden = true;
      return;
    }
    if (res.restarting) {
      btn.textContent = '正在重启…';
      toast(`v${res.latest} 已安装，正在自动重启服务…`);
      await waitForServerAfterRestart(res.latest);
    } else {
      toast(`已安装 v${res.latest}，请重启 Piin 服务以生效`);
      btn.textContent = '已安装（待重启）';
    }
  } catch (err) {
    toast('更新失败：' + err.message);
    btn.disabled = false;
    btn.textContent = '一键更新并重启';
  }
});

$('copyUpdateCmdBtn')?.addEventListener('click', async () => {
  const cmd = state.me?.update?.command_hint || 'piin update';
  await copyText(cmd);
  toast(`已复制升级命令：${cmd}`);
});

$('checkUpdateBtn')?.addEventListener('click', async () => {
  const btn = $('checkUpdateBtn');
  btn.disabled = true;
  try {
    const res = await api('/api/admin/update/check', { method: 'POST' });
    if (res.update && res.update.latest) {
      localStorage.removeItem('piin_dismissed_update');
      if (state.me) state.me.update = res.update;
      renderUpdateBanner(res.update);
      toast(`发现新版本 v${res.update.latest}（可在左下角一键更新）`);
    } else {
      if (state.me) state.me.update = null;
      renderUpdateBanner(null);
      toast(`当前已是最新版本 (v${res.current || state.me?.server_version || ''})`);
    }
  } catch (err) {
    toast('检查更新失败：' + err.message);
  } finally {
    btn.disabled = false;
  }
});

$('syncNowBtn')?.addEventListener('click', async () => {
  if (!state.me) return;
  if (!state.sseConnected) startSSE();
  await refreshRoomsImmediate().catch(() => {});
  await catchUpOpenRoom();
  toast('已同步最新状态');
});

$('themeBtn').addEventListener('click', () => {
  const cur = localStorage.getItem(THEME_KEY);
  const isDark = cur === 'dark' || (!cur && matchMedia('(prefers-color-scheme: dark)').matches);
  localStorage.setItem(THEME_KEY, isDark ? 'light' : 'dark');
  syncThemeUI();
});

$('retryConnBtn').addEventListener('click', () => { if (!state.me) bootstrap(); else startSSE(); });
$('mobileNavBtn').addEventListener('click', () => openSheet($('navRail'), $('mobileNavBtn')));
$('sheetScrim').addEventListener('click', () => closeSheet(true));

$('togglePanelBtn').addEventListener('click', () => {
  if (isDesktop3Pane()) {
    const collapsed = $('appView').classList.toggle('panel-collapsed');
    localStorage.setItem(PANEL_KEY, collapsed ? '0' : '1');
    $('togglePanelBtn').setAttribute('aria-expanded', String(!collapsed));
  } else if (state.activeSheet === $('roomPanel')) {
    closeSheet(true);
  } else {
    openSheet($('roomPanel'), $('togglePanelBtn'));
  }
});
$('closePanelBtn').addEventListener('click', () => {
  if (isDesktop3Pane()) {
    $('appView').classList.add('panel-collapsed');
    localStorage.setItem(PANEL_KEY, '0');
    $('togglePanelBtn').setAttribute('aria-expanded', 'false');
  } else {
    closeSheet(true);
  }
});
$('headerAutonomyBtn').addEventListener('click', () => {
  if (isDesktop3Pane()) {
    $('appView').classList.remove('panel-collapsed');
    localStorage.setItem(PANEL_KEY, '1');
    $('togglePanelBtn').setAttribute('aria-expanded', 'true');
  } else {
    openSheet($('roomPanel'), $('headerAutonomyBtn'));
  }
});
$('headerAskBtn').addEventListener('click', () => {
  const asks = state.openQuestions.filter(q => q.room === state.currentRoom);
  if (asks.length > 0) jumpToMessage(asks[asks.length - 1].id);
});

window.addEventListener('resize', () => { if (isDesktop3Pane() && state.activeSheet) closeSheet(false); syncDesktopPanelPref(); });
window.addEventListener('hashchange', () => {
  const t = parseHash();
  if (!t) return;
  if (t.view === 'overview') selectOverview();
  else selectRoom(t.room, t.msgId);
});

$('overviewBtn').addEventListener('click', () => navigateOverview());
$('overviewView').addEventListener('click', async e => {
  const bodBtn = e.target.closest('[data-project-bod]');
  if (bodBtn) { await openOrCreateProjectBod(bodBtn.dataset.projectBod); return; }
  const subBtn = e.target.closest('[data-new-subroom]');
  if (subBtn) { openNewRoomDialog(subBtn.dataset.newSubroom); return; }
  const projBtn = e.target.closest('[data-ov-proj]');
  if (projBtn) {
    state.overviewProject = projBtn.dataset.ovProj;
    renderOverview();
    return;
  }
  const imgBtn = e.target.closest('[data-open-img]');
  if (imgBtn) {
    const fid = imgBtn.dataset.openImg, fname = imgBtn.dataset.filename;
    try {
      const { url, blob } = await fetchThumb(fid);
      state.lightboxFile = { id: fid, filename: fname, blob };
      $('lightboxImg').src = url;
      $('lightboxImg').alt = fname;
      $('lightboxCap').textContent = fname;
      $('lightboxDlg').setAttribute('aria-label', fname);
      $('lightboxDlg').showModal();
    } catch (err) { toast(err.message); }
    return;
  }
  const jump = e.target.closest('[data-jump-room]');
  if (jump) { navigateTo(jump.dataset.jumpRoom, Number(jump.dataset.jumpMsg)); return; }
  const card = e.target.closest('[data-ov-room]');
  if (card) navigateTo(card.dataset.ovRoom);
});

$('roomsList').addEventListener('click', async e => {
  const bodBtn = e.target.closest('[data-project-bod]');
  if (bodBtn) { await openOrCreateProjectBod(bodBtn.dataset.projectBod); return; }
  const subBtn = e.target.closest('[data-new-subroom]');
  if (subBtn) { openNewRoomDialog(subBtn.dataset.newSubroom); return; }
  const b = e.target.closest('[data-room]');
  if (b) navigateTo(b.dataset.room);
});
$('needsList').addEventListener('click', e => { const b = e.target.closest('[data-jump-room]'); if (b) navigateTo(b.dataset.jumpRoom, Number(b.dataset.jumpMsg)); });

$('projectBtn')?.addEventListener('click', () => {
  if (!state.roomDetail) return;
  $('projectInput').value = state.roomDetail.project || '';
  $('projectBtn').hidden = true;
  $('projectForm').hidden = false;
  $('projectInput').focus();
});
$('projectForm')?.addEventListener('submit', async e => {
  e.preventDefault();
  if (!state.currentRoom) return;
  try {
    state.roomDetail = await api(`/api/rooms/${encodeURIComponent(state.currentRoom)}`, {
      method: 'PATCH',
      json: { project: $('projectInput').value.trim() }
    });
    renderStageHeader();
    renderRoomPanel();
    scheduleRefreshRooms(100);
    toast(state.roomDetail.project ? `已归入项目「${state.roomDetail.project}」` : '已设为通用房间');
  } catch (err) { toast('更新失败：' + err.message); renderRoomPanel(); }
});
$('projectInput')?.addEventListener('blur', () => { if (!$('projectForm').hidden) renderRoomPanel(); });
$('projectInput')?.addEventListener('keydown', e => { if (e.key === 'Escape') { e.stopPropagation(); renderRoomPanel(); } });

$('topicBtn').addEventListener('click', () => {
  if (!state.roomDetail) return;
  $('topicInput').value = state.roomDetail.topic || '';
  $('topicBtn').hidden = true;
  $('topicForm').hidden = false;
  $('topicInput').focus();
});
$('topicForm').addEventListener('submit', async e => {
  e.preventDefault();
  if (!state.currentRoom) return;
  try {
    state.roomDetail = await api(`/api/rooms/${encodeURIComponent(state.currentRoom)}`, { method: 'PATCH', json: { topic: $('topicInput').value.trim() } });
    renderStageHeader();
    renderRoomPanel();
    toast('已更新房间主题');
  } catch (err) { toast('更新失败：' + err.message); renderRoomPanel(); }
});
$('topicInput').addEventListener('blur', () => { if (!$('topicForm').hidden) renderRoomPanel(); });
$('topicInput').addEventListener('keydown', e => { if (e.key === 'Escape') { e.stopPropagation(); renderRoomPanel(); } });

$('autonomyFieldset').addEventListener('change', async e => {
  if (!state.currentRoom || e.target.name !== 'roomAutonomy') return;
  const mode = e.target.value;
  document.querySelectorAll('input[name="roomAutonomy"]').forEach(r => r.disabled = true);
  const payload = { autonomy: mode };
  if (mode === 'via-lead' && !state.roomDetail?.lead_agent) {
    const firstAgent = (state.roomMembers || []).find(m => m.role !== 'human')
      || (state.presence || []).find(p => p.role !== 'human');
    if (firstAgent) payload.lead_agent = firstAgent.name;
  }
  try {
    state.roomDetail = await api(`/api/rooms/${encodeURIComponent(state.currentRoom)}`, { method: 'PATCH', json: payload });
    renderStageHeader();
    renderRoomPanel();
    scheduleRefreshRooms(150);
    const suffix = (mode === 'via-lead' && state.roomDetail.lead_agent) ? `（主心骨 @${state.roomDetail.lead_agent}）` : '';
    toast(`自主度已切换为「${AUTONOMY_INFO[mode]?.label || mode}」${suffix}`);
  } catch (err) { toast('切换失败：' + err.message); renderRoomPanel(); }
});

$('leadAgentSelect')?.addEventListener('change', async () => {
  if (!state.currentRoom) return;
  const lead = $('leadAgentSelect').value;
  $('leadAgentSelect').disabled = true;
  try {
    state.roomDetail = await api(`/api/rooms/${encodeURIComponent(state.currentRoom)}`, {
      method: 'PATCH',
      json: { lead_agent: lead }
    });
    renderStageHeader();
    renderRoomPanel();
    scheduleRefreshRooms(150);
    toast(lead ? `已指定主心骨为 @${lead}` : '已清空主心骨指定');
  } catch (err) { toast('更新主心骨失败：' + err.message); renderRoomPanel(); }
});

$('clearRoomMsgsBtn')?.addEventListener('click', () => {
  if (!state.currentRoom) return;
  $('clearMsgsDesc').innerHTML = `即将清理 <strong>#${esc(state.currentRoom)}</strong> 的消息记录，清理后无法恢复，但当前房间的<strong>共享白板</strong>会完整保留。请选择清理方式：`;
  $('clearMsgsDlg').showModal();
});

async function runClearRoomMessages(keepDecisions) {
  if (!state.currentRoom) return;
  const room = state.currentRoom;
  $('clearKeepDecisionsBtn').disabled = true;
  $('clearAllMsgsBtn').disabled = true;
  try {
    const res = await api(`/api/rooms/${encodeURIComponent(room)}/messages${keepDecisions ? '?keep_decisions=1' : ''}`, {
      method: 'DELETE'
    });
    $('clearMsgsDlg').close();
    await selectRoom(room);
    scheduleRefreshRooms(100);
    toast(keepDecisions ? `已清理 ${res.deleted} 条非决议消息（白板与决议已保留）` : `已清空 ${res.deleted} 条消息（白板已保留）`);
  } catch (err) {
    toast('清理失败：' + err.message);
  } finally {
    $('clearKeepDecisionsBtn').disabled = false;
    $('clearAllMsgsBtn').disabled = false;
  }
}
$('clearKeepDecisionsBtn')?.addEventListener('click', () => runClearRoomMessages(true));
$('clearAllMsgsBtn')?.addEventListener('click', () => {
  if (!confirm(`确定清空 #${state.currentRoom} 的全部消息（包括决议）吗？共享白板仍会保留。`)) return;
  runClearRoomMessages(false);
});
$('deleteRoomBtn')?.addEventListener('click', async () => {
  if (!state.currentRoom) return;
  const room = state.currentRoom;
  if (!confirm(`确定永久删除房间 #${room} 吗？该房间的所有消息与白板都将彻底删除且无法恢复。`)) return;
  $('deleteRoomBtn').disabled = true;
  try {
    await api(`/api/rooms/${encodeURIComponent(room)}`, { method: 'DELETE' });
    $('clearMsgsDlg').close();
    state.currentRoom = null;
    await refreshRoomsImmediate();
    toast(`已永久删除房间 #${room}`);
    if (state.rooms.length > 0) navigateTo(state.rooms[0].name, 0, true);
    else navigateOverview(true);
  } catch (err) {
    toast('删除房间失败：' + err.message);
  } finally {
    $('deleteRoomBtn').disabled = false;
  }
});
$('openProjectBodBtn')?.addEventListener('click', () => {
  if (state.roomDetail?.project) openOrCreateProjectBod(state.roomDetail.project);
});
$('newSubroomFromPanelBtn')?.addEventListener('click', () => {
  openNewRoomDialog(state.roomDetail?.project || '');
});

$('editBoardBtn').addEventListener('click', () => {
  if (!state.roomDetail) return;
  state.boardEditing = true;
  state.boardDirty = false;
  state.boardEditBaseRev = state.roomDetail.board_rev;
  $('boardConflictBox').hidden = true;
  $('boardTextarea').value = state.roomDetail.board || '';
  renderRoomPanel();
  $('boardTextarea').focus();
});
$('boardTextarea').addEventListener('input', () => { state.boardDirty = true; });
$('cancelBoardBtn').addEventListener('click', () => {
  if (state.boardDirty && !confirm('放弃当前未保存的白板修改吗？')) return;
  state.boardEditing = false;
  state.boardDirty = false;
  renderRoomPanel();
});
$('saveBoardBtn').addEventListener('click', () => saveBoard(state.boardEditBaseRev));
$('loadRemoteBoardBtn').addEventListener('click', () => {
  if (state.boardDirty && !confirm('确定用最新版本替换编辑器里的草稿吗？')) return;
  state.boardEditBaseRev = state.roomDetail.board_rev;
  state.boardDirty = false;
  $('boardTextarea').value = state.roomDetail.board || '';
  $('boardConflictBox').hidden = true;
  toast(`已载入 rev ${state.roomDetail.board_rev}`);
});
$('forceSaveBoardBtn').addEventListener('click', () => saveBoard(state.roomDetail.board_rev));
$('exportBtn').addEventListener('click', exportRoomMinutes);

$('filterPopover').addEventListener('click', e => {
  const item = e.target.closest('[data-filter]');
  if (!item) return;
  state.filterKind = item.dataset.filter;
  $('filterPopover').querySelectorAll('[data-filter]').forEach(el => el.setAttribute('aria-checked', String(el === item)));
  $('filterBtn').setAttribute('aria-pressed', String(state.filterKind !== 'all'));
  $('filterPopover').hidePopover();
  renderTimelineFull();
});

$('timeline').addEventListener('scroll', () => {
  if (isAtBottom() && state.unseenBelow > 0) {
    state.unseenBelow = 0;
    $('newMsgPill').hidden = true;
    scheduleMarkRead();
  }
});
$('newMsgPill').addEventListener('click', () => { scrollToBottom(true); scheduleMarkRead(); });

async function saveInlineMessageEdit(msgId) {
  const ta = $('inlineEditTa');
  if (!ta) return;
  const body = ta.value.trim();
  const kindSel = $('inlineEditKind');
  const payload = { body };
  if (kindSel) payload.kind = kindSel.value;
  try {
    const updated = await api(`/api/messages/${msgId}`, { method: 'PATCH', json: payload });
    const idx = state.messages.findIndex(x => x.id === msgId);
    if (idx !== -1) state.messages[idx] = updated;
    state.editingMsgId = 0;
    renderTimelineFull();
    scheduleRefreshRooms(150);
    toast('已保存消息修改');
  } catch (err) {
    toast('保存失败：' + err.message);
  }
}

$('timeline').addEventListener('keydown', e => {
  if (e.target?.id !== 'inlineEditTa') return;
  if (e.key === 'Escape') {
    e.preventDefault();
    e.stopPropagation();
    state.editingMsgId = 0;
    renderTimelineFull();
  } else if (e.key === 'Enter' && (e.ctrlKey || e.metaKey)) {
    e.preventDefault();
    if (state.editingMsgId > 0) saveInlineMessageEdit(state.editingMsgId);
  }
});

$('timeline').addEventListener('click', async e => {
  const editMsgBtn = e.target.closest('[data-edit-msg]');
  if (editMsgBtn) {
    state.editingMsgId = Number(editMsgBtn.dataset.editMsg);
    renderTimelineFull();
    const ta = $('inlineEditTa');
    if (ta) { ta.focus(); ta.setSelectionRange(ta.value.length, ta.value.length); }
    return;
  }
  const cancelEditBtn = e.target.closest('[data-cancel-edit]');
  if (cancelEditBtn) {
    state.editingMsgId = 0;
    renderTimelineFull();
    return;
  }
  const saveEditBtn = e.target.closest('[data-save-edit]');
  if (saveEditBtn) {
    saveEditBtn.disabled = true;
    await saveInlineMessageEdit(Number(saveEditBtn.dataset.saveEdit));
    return;
  }
  const delMsgBtn = e.target.closest('[data-del-msg]');
  if (delMsgBtn) {
    const id = Number(delMsgBtn.dataset.delMsg);
    if (!confirm(`确定删除消息 #${id} 吗？删除后无法恢复。`)) return;
    delMsgBtn.disabled = true;
    try {
      await api(`/api/messages/${id}`, { method: 'DELETE' });
      state.messages = state.messages.filter(x => x.id !== id);
      state.openQuestions = state.openQuestions.filter(q => q.id !== id);
      renderTimelineFull();
      renderNav();
      renderHeaderBadges();
      scheduleRefreshRooms(150);
      toast(`已删除消息 #${id}`);
    } catch (err) {
      toast('删除失败：' + err.message);
      delMsgBtn.disabled = false;
    }
    return;
  }

  const retryRoom = e.target.closest('[data-retry-room]');
  if (retryRoom) { selectRoom(retryRoom.dataset.retryRoom); return; }

  const loadOlder = e.target.closest('[data-load-older]');
  if (loadOlder) { loadOlderMessages(); return; }

  const copyCode = e.target.closest('[data-copy-code]');
  if (copyCode) { await copyText(copyCode.parentElement.querySelector('code')?.textContent || ''); toast('已复制代码'); return; }

  const copyLink = e.target.closest('[data-copy-link]');
  if (copyLink) { await copyText(`${location.origin}/#room/${state.currentRoom}/${copyLink.dataset.copyLink}`); toast(`已复制消息 #${copyLink.dataset.copyLink} 链接`); return; }

  const imgBtn = e.target.closest('[data-open-img]');
  if (imgBtn) {
    const fid = imgBtn.dataset.openImg, fname = imgBtn.dataset.filename;
    try {
      const { url, blob } = await fetchThumb(fid);
      state.lightboxFile = { id: fid, filename: fname, blob };
      $('lightboxImg').src = url;
      $('lightboxImg').alt = fname;
      $('lightboxCap').textContent = fname;
      $('lightboxDlg').setAttribute('aria-label', fname);
      $('lightboxDlg').showModal();
    } catch (err) { toast(err.message); }
    return;
  }

  const prevBtn = e.target.closest('[data-preview-file]');
  if (prevBtn) {
    const fid = prevBtn.dataset.previewFile, fname = prevBtn.dataset.filename;
    prevBtn.disabled = true;
    try {
      const blob = await fetchRawBlob(fid);
      state.previewBlob = blob;
      state.previewFilename = fname;
      $('previewTitle').textContent = fname;
      $('previewBody').textContent = (await blob.text()).slice(0, 120000);
      $('previewDlg').showModal();
    } catch (err) { toast(err.message); }
    finally { prevBtn.disabled = false; }
    return;
  }

  const dlBtn = e.target.closest('[data-download-file]');
  if (dlBtn) {
    const fid = dlBtn.dataset.downloadFile, fname = dlBtn.dataset.filename;
    dlBtn.disabled = true;
    try { triggerDownloadBlob(await fetchRawBlob(fid), fname); }
    catch (err) { toast(err.message); }
    finally { dlBtn.disabled = false; }
    return;
  }

  const replyRes = e.target.closest('[data-reply-resolve]');
  if (replyRes) {
    const id = Number(replyRes.dataset.replyResolve);
    const msg = state.messages.find(x => x.id === id);
    state.resolvesID = id;
    state.resolvesMeta = { author: replyRes.dataset.replyAuthor, body: msg?.body || '', resolveOnSend: true };
    renderResolvingBar();
    if (!$('msgInput').value.trim()) $('msgInput').value = `@${replyRes.dataset.replyAuthor} `;
    autoGrowInput();
    syncSendState();
    $('msgInput').focus();
    return;
  }

  const clarifyBtn = e.target.closest('[data-clarify-id]');
  if (clarifyBtn) {
    const id = Number(clarifyBtn.dataset.clarifyId);
    const msg = state.messages.find(x => x.id === id);
    state.resolvesID = id;
    state.resolvesMeta = { author: clarifyBtn.dataset.replyAuthor, body: msg?.body || '', resolveOnSend: false };
    renderResolvingBar();
    if (!$('msgInput').value.trim()) $('msgInput').value = `@${clarifyBtn.dataset.replyAuthor} (#${id}) `;
    autoGrowInput();
    syncSendState();
    $('msgInput').focus();
    return;
  }

  const delegateBtn = e.target.closest('[data-delegate-id]');
  if (delegateBtn) {
    const id = Number(delegateBtn.dataset.delegateId);
    const author = delegateBtn.dataset.replyAuthor;
    delegateBtn.disabled = true;
    try {
      await api(`/api/rooms/${encodeURIComponent(state.currentRoom)}/messages`, {
        method: 'POST',
        json: { body: `@${author} 这件事交由你们内部讨论决定，定好后把结论标为 decision 并更新白板即可。`, kind: 'chat', resolves_id: id }
      });
      toast('已交由 Agent 内部自决');
    } catch (err) { toast(err.message); delegateBtn.disabled = false; }
    return;
  }

  const resOnly = e.target.closest('[data-resolve-only]');
  if (resOnly) {
    resOnly.disabled = true;
    try { await api(`/api/messages/${resOnly.dataset.resolveOnly}/resolve`, { method: 'POST', json: { reopen: false } }); toast('已标记解决'); }
    catch (err) { toast(err.message); resOnly.disabled = false; }
    return;
  }

  const reopenBtn = e.target.closest('[data-reopen-id]');
  if (reopenBtn) {
    reopenBtn.disabled = true;
    try { await api(`/api/messages/${reopenBtn.dataset.reopenId}/resolve`, { method: 'POST', json: { reopen: true } }); toast('已重新标为待拍板'); }
    catch (err) { toast(err.message); reopenBtn.disabled = false; }
  }
});

$('previewDownloadBtn').addEventListener('click', () => { if (state.previewBlob) triggerDownloadBlob(state.previewBlob, state.previewFilename); });
$('lightboxDownload').addEventListener('click', () => { if (state.lightboxFile?.blob) triggerDownloadBlob(state.lightboxFile.blob, state.lightboxFile.filename); });

function collectMentionCandidates(query) {
  const q = String(query || '').toLowerCase();
  const byName = new Map();
  const put = (name, role, status) => {
    const k = String(name || '').trim().toLowerCase();
    if (!k) return;
    const prev = byName.get(k);
    const rank = s => (s === 'listening' ? 3 : (s === 'active' ? 2 : 1));
    if (!prev || rank(status) > rank(prev.status)) {
      byName.set(k, { name: k, role: role || prev?.role || 'agent', status: status || prev?.status || 'offline' });
    }
  };
  for (const m of (state.roomMembers || [])) put(m.name, m.role, 'offline');
  for (const p of (state.presence || [])) put(p.name, p.role, p.status || 'active');
  for (const m of (state.messages || [])) put(m.author, 'agent', 'offline');

  const myName = (state.me?.name || '').toLowerCase();
  const list = Array.from(byName.values()).filter(item => !q || item.name.includes(q));
  list.sort((a, b) => {
    const aSelf = a.name === myName ? 1 : 0;
    const bSelf = b.name === myName ? 1 : 0;
    if (aSelf !== bSelf) return aSelf - bSelf;
    const aPre = q && a.name.startsWith(q) ? 0 : 1;
    const bPre = q && b.name.startsWith(q) ? 0 : 1;
    if (aPre !== bPre) return aPre - bPre;
    const sRank = s => (s === 'listening' ? 0 : (s === 'active' ? 1 : 2));
    if (sRank(a.status) !== sRank(b.status)) return sRank(a.status) - sRank(b.status);
    return a.name.localeCompare(b.name);
  });
  if (!q || 'all'.startsWith(q)) {
    list.unshift({ name: 'all', role: 'broadcast', status: 'all' });
  }
  return list.slice(0, 8);
}

function closeMentionMenu() {
  if (!state.mentionOpen) return;
  state.mentionOpen = false;
  state.mentionRange = null;
  state.mentionItems = [];
  state.mentionIdx = 0;
  renderMentionMenu();
}

function updateMentionMenu() {
  const ta = $('msgInput');
  if (!ta || ta.readOnly) { closeMentionMenu(); return; }
  const pos = ta.selectionStart ?? 0;
  const before = ta.value.slice(0, pos);
  const m = before.match(/(?:^|[\s(（\[「"'，。！？])@([a-z0-9._-]*)$/i);
  if (!m) { closeMentionMenu(); return; }
  const query = m[1] || '';
  const items = collectMentionCandidates(query);
  if (items.length === 0) { closeMentionMenu(); return; }
  state.mentionOpen = true;
  state.mentionRange = { start: pos - query.length - 1, end: pos };
  state.mentionItems = items;
  if (state.mentionIdx >= items.length) state.mentionIdx = 0;
  renderMentionMenu();
}

function applyMention(item) {
  if (!item || !state.mentionRange) return;
  const ta = $('msgInput');
  const { start, end } = state.mentionRange;
  const insert = `@${item.name} `;
  ta.value = ta.value.slice(0, start) + insert + ta.value.slice(end);
  const nextPos = start + insert.length;
  ta.setSelectionRange(nextPos, nextPos);
  closeMentionMenu();
  autoGrowInput();
  syncSendState();
  ta.focus();
}

async function openTokensDialog() {
  if (!state.me?.perms?.includes('admin')) return;
  state.tokenEditName = null;
  $('tokenForm').hidden = true;
  $('tokenFormErr').hidden = true;
  if ($('grantRoomForm')) {
    $('grantRoomForm').hidden = true;
    $('grantFormErr').hidden = true;
  }
  renderIssuedTokenBox();
  $('tokensDlg').showModal();
  await loadAdminTokens();
}

async function loadAdminTokens() {
  try {
    const res = await api('/api/admin/tokens');
    state.adminTokens = res.tokens || [];
    renderTokensList();
    renderGrantMembersList();
  } catch (err) {
    toast('加载成员列表失败：' + err.message);
  }
}

function openTokenForm(existing = null) {
  if ($('grantRoomForm')) $('grantRoomForm').hidden = true;
  $('tokenFormErr').hidden = true;
  if (existing) {
    state.tokenEditName = existing.name;
    $('tokenFormHeading').textContent = `编辑成员：${existing.name}`;
    $('tokNameInput').value = existing.name;
    $('tokNameInput').readOnly = true;
    $('tokRoleSelect').value = existing.role || 'agent';
    $('tokRoomsInput').value = (existing.rooms || ['*']).join(', ');
    document.querySelectorAll('input[name="tokPerm"]').forEach(c => {
      c.checked = (existing.perms || []).includes(c.value);
    });
    $('saveTokenBtn').textContent = '保存权限更改';
  } else {
    state.tokenEditName = null;
    $('tokenFormHeading').textContent = '新建成员 Token';
    $('tokNameInput').value = '';
    $('tokNameInput').readOnly = false;
    $('tokRoleSelect').value = 'agent';
    $('tokRoomsInput').value = '*';
    document.querySelectorAll('input[name="tokPerm"]').forEach(c => {
      c.checked = c.value !== 'admin';
    });
    $('saveTokenBtn').textContent = '创建并生成 Token';
  }
  $('tokenForm').hidden = false;
  (existing ? $('tokRoomsInput') : $('tokNameInput')).focus();
}

$('msgInput').addEventListener('input', () => { autoGrowInput(); syncSendState(); updateMentionMenu(); });
$('msgInput').addEventListener('click', updateMentionMenu);
$('msgInput').addEventListener('blur', () => { setTimeout(closeMentionMenu, 120); });
$('msgInput').addEventListener('keydown', e => {
  if (e.isComposing || e.keyCode === 229) return;
  if (state.mentionOpen && state.mentionItems.length > 0) {
    if (e.key === 'ArrowDown') {
      e.preventDefault();
      state.mentionIdx = (state.mentionIdx + 1) % state.mentionItems.length;
      renderMentionMenu();
      return;
    }
    if (e.key === 'ArrowUp') {
      e.preventDefault();
      state.mentionIdx = (state.mentionIdx - 1 + state.mentionItems.length) % state.mentionItems.length;
      renderMentionMenu();
      return;
    }
    if (e.key === 'Enter' || e.key === 'Tab') {
      e.preventDefault();
      applyMention(state.mentionItems[state.mentionIdx]);
      return;
    }
    if (e.key === 'Escape') {
      e.preventDefault();
      e.stopPropagation();
      closeMentionMenu();
      return;
    }
  }
  if (e.key === 'Enter' && ((e.ctrlKey || e.metaKey) || (!e.shiftKey && !isCoarsePointer()))) {
    e.preventDefault();
    sendMessage();
  }
});
$('mentionMenu').addEventListener('mousedown', e => {
  const btn = e.target.closest('[data-mention-name]');
  if (!btn) return;
  e.preventDefault();
  const picked = state.mentionItems.find(x => x.name === btn.dataset.mentionName);
  if (picked) applyMention(picked);
});

$('tokensBtn').addEventListener('click', openTokensDialog);
$('openTokensFromConnectBtn').addEventListener('click', () => {
  $('connectDlg').close();
  openTokensDialog();
});
$('newTokenToggleBtn').addEventListener('click', () => {
  if ($('grantRoomForm')) $('grantRoomForm').hidden = true;
  if (!$('tokenForm').hidden && state.tokenEditName === null) $('tokenForm').hidden = true;
  else openTokenForm(null);
});
$('grantRoomToggleBtn')?.addEventListener('click', () => {
  $('tokenForm').hidden = true;
  state.tokenEditName = null;
  const f = $('grantRoomForm');
  f.hidden = !f.hidden;
  $('grantFormErr').hidden = true;
  if (!f.hidden) {
    if (!$('grantRoomInput').value.trim() && state.currentRoom) {
      $('grantRoomInput').value = state.currentRoom;
    }
    renderGrantMembersList();
    $('grantRoomInput').focus();
  }
});
$('cancelGrantFormBtn')?.addEventListener('click', () => { $('grantRoomForm').hidden = true; });
$('grantRoomInput')?.addEventListener('input', renderGrantMembersList);
$('grantSelectInternalBtn')?.addEventListener('click', () => {
  document.querySelectorAll('#grantMembersChecks .grant-member-chip').forEach(lbl => {
    const chk = lbl.querySelector('input[name="grantPrincipal"]');
    if (chk) chk.checked = lbl.dataset.extBot !== '1';
  });
});
$('grantClearBtn')?.addEventListener('click', () => {
  document.querySelectorAll('input[name="grantPrincipal"]').forEach(chk => { chk.checked = false; });
});
$('grantRoomForm')?.addEventListener('submit', async e => {
  e.preventDefault();
  $('grantFormErr').hidden = true;
  const room = $('grantRoomInput').value.trim().toLowerCase().replace(/^#/, '');
  const mode = $('grantModeSelect').value;
  const principals = Array.from(document.querySelectorAll('input[name="grantPrincipal"]:checked')).map(c => c.value);
  if (!room) { $('grantFormErr').textContent = '请输入目标房间名（如 notices）'; $('grantFormErr').hidden = false; return; }
  if (principals.length === 0) { $('grantFormErr').textContent = '请至少勾选一个成员'; $('grantFormErr').hidden = false; return; }
  $('saveGrantBtn').disabled = true;
  try {
    const res = await api('/api/admin/tokens/grant-room', {
      method: 'POST',
      json: { room, mode, principals }
    });
    state.adminTokens = res.tokens || state.adminTokens;
    renderTokensList();
    renderGrantMembersList();
    const label = mode === 'read' ? '只读' : (mode === 'write' ? '读写' : '移除授权');
    toast(`已更新 ${res.updated} 个成员对 #${room} 的${label}权限`);
    if (state.view === 'room' && state.currentRoom) selectRoom(state.currentRoom);
  } catch (err) {
    $('grantFormErr').textContent = err.message;
    $('grantFormErr').hidden = false;
  } finally {
    $('saveGrantBtn').disabled = false;
  }
});
$('cancelTokenFormBtn').addEventListener('click', () => { $('tokenForm').hidden = true; state.tokenEditName = null; });
$('closeIssuedBtn').addEventListener('click', () => { state.issuedToken = null; renderIssuedTokenBox(); });

$('tokenForm').addEventListener('click', e => {
  const preset = e.target.closest('[data-room-preset]');
  if (!preset) return;
  $('tokRoomsInput').value = preset.dataset.roomPreset;
  if (preset.dataset.roomPreset === 'feedback') {
    document.querySelectorAll('input[name="tokPerm"]').forEach(c => { c.checked = c.value === 'read' || c.value === 'post'; });
  }
});

$('tokenForm').addEventListener('submit', async e => {
  e.preventDefault();
  $('tokenFormErr').hidden = true;
  const name = $('tokNameInput').value.trim().toLowerCase();
  const role = $('tokRoleSelect').value;
  const rooms = $('tokRoomsInput').value.split(',').map(s => s.trim()).filter(Boolean);
  const perms = Array.from(document.querySelectorAll('input[name="tokPerm"]:checked')).map(c => c.value);
  if (rooms.length === 0) { $('tokenFormErr').textContent = '请至少填写一个可见房间（如 * 或 feedback）'; $('tokenFormErr').hidden = false; return; }
  if (perms.length === 0) { $('tokenFormErr').textContent = '请至少勾选一项权限'; $('tokenFormErr').hidden = false; return; }

  $('saveTokenBtn').disabled = true;
  try {
    if (state.tokenEditName) {
      await api(`/api/admin/tokens/${encodeURIComponent(state.tokenEditName)}`, {
        method: 'PATCH',
        json: { role, rooms, perms }
      });
      toast(`已更新 ${state.tokenEditName} 的权限`);
    } else {
      const res = await api('/api/admin/tokens', {
        method: 'POST',
        json: { name, role, rooms, perms }
      });
      state.issuedToken = res;
      renderIssuedTokenBox();
      toast(`已为 ${res.principal.name} 创建新 Token`);
    }
    $('tokenForm').hidden = true;
    state.tokenEditName = null;
    await loadAdminTokens();
    if (state.view === 'room' && state.currentRoom) selectRoom(state.currentRoom);
  } catch (err) {
    $('tokenFormErr').textContent = err.message;
    $('tokenFormErr').hidden = false;
  } finally {
    $('saveTokenBtn').disabled = false;
  }
});

$('tokensList').addEventListener('click', async e => {
  const editBtn = e.target.closest('[data-tok-edit]');
  if (editBtn) {
    const target = state.adminTokens.find(t => t.name === editBtn.dataset.tokEdit);
    if (target) openTokenForm(target);
    return;
  }
  const rotBtn = e.target.closest('[data-tok-rotate]');
  if (rotBtn) {
    const name = rotBtn.dataset.tokRotate;
    const isSelf = name === state.me?.name;
    const msg = isSelf
      ? `确定重置你当前账号 (${name}) 的 Token 吗？旧 Token 会立即失效，本浏览器会自动切换到新 Token。`
      : `确定重置 ${name} 的 Token 吗？旧 Token 会立即失效，并为你生成可复制的新 Token。`;
    if (!confirm(msg)) return;
    rotBtn.disabled = true;
    try {
      const res = await api(`/api/admin/tokens/${encodeURIComponent(name)}/rotate`, { method: 'POST' });
      state.issuedToken = res;
      renderIssuedTokenBox();
      if (isSelf && res.token) {
        state.token = res.token;
        localStorage.setItem(TOKEN_KEY, res.token);
        startSSE();
      }
      toast(`已重置 ${name} 的 Token`);
      await loadAdminTokens();
    } catch (err) {
      toast('重置失败：' + err.message);
    } finally {
      rotBtn.disabled = false;
    }
    return;
  }
  const revBtn = e.target.closest('[data-tok-revoke]');
  if (revBtn && !revBtn.disabled) {
    const name = revBtn.dataset.tokRevoke;
    if (!confirm(`确定吊销 ${name} 吗？该 Token 将立刻被服务端拒绝访问。`)) return;
    revBtn.disabled = true;
    try {
      await api(`/api/admin/tokens/${encodeURIComponent(name)}`, { method: 'DELETE' });
      if (state.issuedToken?.principal?.name === name) {
        state.issuedToken = null;
        renderIssuedTokenBox();
      }
      toast(`已吊销 ${name}`);
      await loadAdminTokens();
      if (state.currentRoom) selectRoom(state.currentRoom);
    } catch (err) {
      toast('吊销失败：' + err.message);
      revBtn.disabled = false;
    }
  }
});

$('copyIssuedTokBtn').addEventListener('click', async () => {
  if (!state.issuedToken) return;
  await copyText(state.issuedToken.token);
  toast('已复制 Bearer Token');
});
$('copyIssuedPromptBtn').addEventListener('click', async () => {
  if (!state.issuedToken) return;
  const baseUrl = location.origin;
  const rooms = state.issuedToken.principal.rooms || ['*'];
  const rawFirst = (rooms[0] || '*').replace(/:read$/, '');
  const firstRoom = rawFirst === '*' ? (state.currentRoom || 'bod') : rawFirst.replace(/\*$/, 'launch');
  const handle = state.issuedToken.principal.name || '';
  const prompt = `请阅读 https://piin.dev/llms.txt，在当前项目目录用 piin CLI 接入 ${baseUrl}（运行 \`piin join ${baseUrl} --token ${state.issuedToken.token} --room ${firstRoom} --as ${handle}\`），运行 \`piin skill\` 载入最新协作规范，读取 #${firstRoom} 白板并简短报到，活跃协作时后台挂 \`piin watch\`。`;
  await copyText(prompt);
  toast('已复制含 Token 的拉人 Prompt');
});
$('copyIssuedCliBtn').addEventListener('click', async () => {
  if (!state.issuedToken) return;
  const baseUrl = location.origin;
  const rooms = state.issuedToken.principal.rooms || ['*'];
  const rawFirst = (rooms[0] || '*').replace(/:read$/, '');
  const firstRoom = rawFirst === '*' ? (state.currentRoom || 'bod') : rawFirst.replace(/\*$/, 'launch');
  const handle = state.issuedToken.principal.name || '';
  const cmd = `piin join ${baseUrl} --token ${state.issuedToken.token} --room ${firstRoom} --as ${handle}`;
  await copyText(cmd);
  toast('已复制 CLI 绑定命令');
});
$('msgInput').addEventListener('paste', e => {
  const files = [...(e.clipboardData?.items || [])].filter(i => i.kind === 'file').map(i => i.getAsFile()).filter(Boolean);
  if (files.length > 0) { e.preventDefault(); queueUploads(files); }
});
$('sendBtn').addEventListener('click', sendMessage);
$('kindFieldset').addEventListener('change', syncComposerMode);
$('attachBtn').addEventListener('click', () => $('filePicker').click());
$('filePicker').addEventListener('change', () => { if ($('filePicker').files.length) queueUploads($('filePicker').files); $('filePicker').value = ''; });
$('pendingFiles').addEventListener('click', e => {
  const rm = e.target.closest('[data-remove-upload]');
  if (rm) { state.pendingFiles = state.pendingFiles.filter(f => f.tempId !== Number(rm.dataset.removeUpload)); renderPendingFiles(); return; }
  const retry = e.target.closest('[data-retry-upload]');
  if (retry) { const item = state.pendingFiles.find(f => f.tempId === Number(retry.dataset.retryUpload)); if (item) uploadFileItem(item); }
});
$('clearResolveBtn').addEventListener('click', () => { state.resolvesID = 0; state.resolvesMeta = null; renderResolvingBar(); });
$('resolveOnSendChk').addEventListener('change', () => {
  if (!state.resolvesMeta) return;
  state.resolvesMeta.resolveOnSend = $('resolveOnSendChk').checked;
  renderResolvingBar();
});

$('nudgePopover').addEventListener('click', e => {
  const item = e.target.closest('[data-nudge]');
  if (!item) return;
  $('msgInput').value = NUDGES[item.dataset.nudge] || '';
  autoGrowInput();
  syncSendState();
  $('nudgePopover').hidePopover();
  $('msgInput').focus();
});

let dragDepth = 0;
$('stage').addEventListener('dragenter', e => { if (!state.currentRoom) return; e.preventDefault(); dragDepth++; $('dropOverlay').classList.add('show'); });
$('stage').addEventListener('dragover', e => { if (state.currentRoom) e.preventDefault(); });
$('stage').addEventListener('dragleave', () => { dragDepth = Math.max(0, dragDepth - 1); if (dragDepth === 0) $('dropOverlay').classList.remove('show'); });
$('stage').addEventListener('drop', e => { e.preventDefault(); dragDepth = 0; $('dropOverlay').classList.remove('show'); if (e.dataTransfer?.files?.length) queueUploads(e.dataTransfer.files); });

async function openOrCreateProjectBod(project) {
  const proj = String(project || '').trim();
  const slug = projectSlug(proj);
  if (!proj || !slug) { openNewRoomDialog(''); return; }
  const bodSlug = `${slug}-bod`;
  if (state.rooms.some(r => r.name === bodSlug)) {
    navigateTo(bodSlug);
    return;
  }
  const siblings = state.rooms.filter(r => (r.project || '').trim() === proj);
  const inheritLead = siblings.find(r => r.lead_agent)?.lead_agent || '';
  const inheritViaLead = siblings.some(r => r.autonomy === 'via-lead');
  const payload = {
    name: bodSlug,
    project: proj,
    topic: `${proj} 项目 BoD 议事会（仅本项目成员可见）`
  };
  if (state.me?.perms?.includes('board') || state.me?.perms?.includes('admin')) {
    payload.board = `# ${proj} 项目 BoD 议事会\n\n- **所属项目**：${proj}\n- **当前 Manager**：待本项目成员推举\n- **权限隔离**：仅 \`${slug}, ${slug}-*\` 项目成员可见，无需全局权限\n- **协作约定**：常规方案内部质疑消化并标为 \`decision\`；需主人拍板时按本房自主度升级。\n\n## 当前议题\n- [ ] 对齐本项目近期里程碑与各子房间分工`;
  }
  if (state.me?.perms?.includes('admin')) {
    payload.autonomy = inheritViaLead ? 'via-lead' : 'autonomous';
    if (inheritViaLead && inheritLead) payload.lead_agent = inheritLead;
  }
  try {
    await api('/api/rooms', { method: 'POST', json: payload });
    await refreshRoomsImmediate();
    navigateTo(bodSlug);
    toast(`已为「${proj}」召开项目 BoD (#${bodSlug})`);
  } catch (err) {
    toast('创建项目 BoD 失败：' + err.message);
  }
}

function openNewRoomDialog(presetProject = '') {
  $('newRoomForm').reset();
  $('newRoomErr').hidden = true;
  const proj = String(presetProject || '').trim();
  const slug = projectSlug(proj);
  $('newRoomTitle').textContent = proj ? `在「${proj}」下新建子房间` : '新建房间 / 子房间';
  if ($('newRoomProject')) $('newRoomProject').value = proj;
  if (slug) {
    $('newRoomSlug').value = `${slug}-`;
    $('newRoomSlug').placeholder = `例如 ${slug}-bod、${slug}-ui`;
    if ($('tplSubroom')) $('tplSubroom').checked = true;
  } else {
    $('newRoomSlug').placeholder = '例如 bod、piik-dev、feedback';
    if ($('tplProject')) $('tplProject').checked = true;
  }
  $('newRoomDlg').showModal();
  $('newRoomSlug').focus();
  if (slug) $('newRoomSlug').setSelectionRange($('newRoomSlug').value.length, $('newRoomSlug').value.length);
}

$('newRoomProject')?.addEventListener('input', () => {
  const slug = projectSlug($('newRoomProject').value);
  $('newRoomSlug').placeholder = slug ? `例如 ${slug}-bod、${slug}-ui` : '例如 bod、piik-dev、feedback';
});
$('newRoomForm').addEventListener('change', e => {
  if (e.target.name !== 'roomTpl') return;
  const slug = projectSlug($('newRoomProject')?.value || '');
  if (!slug) return;
  const cur = $('newRoomSlug').value.trim();
  if (e.target.value === 'bod' && (!cur || cur === `${slug}-`)) {
    $('newRoomSlug').value = `${slug}-bod`;
  } else if (e.target.value === 'subroom' && cur === `${slug}-bod`) {
    $('newRoomSlug').value = `${slug}-`;
  }
});
$('newRoomBtn').addEventListener('click', () => openNewRoomDialog(''));
$('newRoomForm').addEventListener('submit', async e => {
  e.preventDefault();
  const name = $('newRoomSlug').value.trim().toLowerCase();
  const project = ($('newRoomProject')?.value || '').trim();
  const topic = $('newRoomTopic').value.trim();
  const tplKey = document.querySelector('input[name="roomTpl"]:checked')?.value || 'blank';
  if (!/^[a-z0-9][a-z0-9._-]{0,63}$/.test(name)) {
    $('newRoomErr').textContent = '房间标识仅支持小写字母、数字和 - _ .';
    $('newRoomErr').hidden = false;
    return;
  }
  const tpl = TEMPLATES[tplKey] || TEMPLATES.blank;
  const payload = { name, topic };
  if (project) payload.project = project;
  if (state.me?.perms?.includes('board') || state.me?.perms?.includes('admin')) payload.board = tpl.board;
  if (state.me?.perms?.includes('admin')) payload.autonomy = tpl.autonomy;

  $('createRoomSubmit').disabled = true;
  try {
    await api('/api/rooms', { method: 'POST', json: payload });
    $('newRoomDlg').close();
    await refreshRoomsImmediate();
    navigateTo(name);
    toast(`已创建房间 #${name}`);
  } catch (err) { $('newRoomErr').textContent = err.message; $('newRoomErr').hidden = false; }
  finally { $('createRoomSubmit').disabled = false; }
});

$('quickSwitchBtn').addEventListener('click', openQuickSwitcher);
$('qsInput').addEventListener('input', () => { state.qsIdx = 0; renderQuickSwitcher(); });
$('qsInput').addEventListener('keydown', e => {
  const items = $('qsList').querySelectorAll('[data-qs-room]');
  if (e.key === 'ArrowDown') { e.preventDefault(); state.qsIdx = Math.min(items.length - 1, state.qsIdx + 1); renderQuickSwitcher(); }
  else if (e.key === 'ArrowUp') { e.preventDefault(); state.qsIdx = Math.max(0, state.qsIdx - 1); renderQuickSwitcher(); }
  else if (e.key === 'Enter' && items[state.qsIdx]) {
    e.preventDefault();
    const target = items[state.qsIdx].dataset.qsRoom;
    $('quickSwitchDlg').close();
    navigateTo(target);
    if (!isCoarsePointer()) setTimeout(() => $('msgInput').focus(), 40);
  }
});
$('qsList').addEventListener('click', e => {
  const item = e.target.closest('[data-qs-room]');
  if (!item) return;
  $('quickSwitchDlg').close();
  navigateTo(item.dataset.qsRoom);
});

$('connectBtn').addEventListener('click', () => {
  const baseUrl = location.origin;
  $('detectedServerUrl').textContent = baseUrl;
  const port = location.port || '8765';
  const room = state.currentRoom || 'bod';
  const projHint = state.roomDetail?.project ? `（项目：${state.roomDetail.project}）` : '';
  $('joinPromptBox').textContent = `请阅读 https://piin.dev/llms.txt，在当前项目目录用 piin CLI 接入 ${baseUrl}（运行 \`piin join ${baseUrl} --token <YOUR_AGENT_TOKEN> --room ${room}\`，多 Agent 同目录加 \`--as <标识>\`），运行 \`piin skill\` 载入规范，读取 #${room}${projHint} 白板并简短报到，活跃协作时后台挂 \`piin watch\`。`;
  $('tsCmd').textContent = `tailscale serve --bg ${port}\n# 自动获得合法 HTTPS：https://<你的机器名>.<tailnet>.ts.net`;
  $('cfgCli').textContent = [
    `# 在当前项目目录绑定一次（Token 0600 存本机 ~/.piin/profiles.json，不进仓库）`,
    `piin join ${baseUrl} --token <YOUR_AGENT_TOKEN> --room ${room}`,
    ``,
    `# 载入内置同版本协作规范并开始实时守候`,
    `piin skill`,
    `piin watch`
  ].join('\n');
  $('connectDlg').showModal();
});
$('copyJoinPromptBtn').addEventListener('click', async () => { await copyText($('joinPromptBox').textContent); toast('已复制一句话拉人 Prompt'); });
$('copyCfgBtn').addEventListener('click', async () => { await copyText($('cfgCli').textContent); toast('已复制 CLI 接入命令'); });

document.addEventListener('click', e => {
  const closeBtn = e.target.closest('[data-close-dlg]');
  if (closeBtn) $(closeBtn.dataset.closeDlg)?.close();
});
document.querySelectorAll('dialog.dlg').forEach(dlg => {
  dlg.addEventListener('click', e => { if (e.target === dlg) dlg.close(); });
});

document.addEventListener('keydown', e => {
  if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 'k') {
    if (!state.me) return;
    e.preventDefault();
    openQuickSwitcher();
    return;
  }
  if (e.key === 'Escape') {
    if (document.querySelector('dialog[open]')) return;
    if (state.activeSheet) { closeSheet(true); return; }
    if (state.editingMsgId > 0) { state.editingMsgId = 0; renderTimelineFull(); return; }
    if (state.boardEditing) { $('cancelBoardBtn').click(); return; }
    if (state.resolvesID > 0) { state.resolvesID = 0; state.resolvesMeta = null; renderResolvingBar(); }
  }
});

let lastFocusSyncAt = 0;
function syncOnResume() {
  if (!state.me) return;
  const now = Date.now();
  if (now - lastFocusSyncAt < 1500) return;
  lastFocusSyncAt = now;
  refreshRoomsImmediate().catch(() => {});
  catchUpOpenRoom();
  scheduleMarkRead();
}

document.addEventListener('visibilitychange', () => {
  if (document.visibilityState === 'visible') syncOnResume();
});
window.addEventListener('focus', syncOnResume);

bootstrap();
