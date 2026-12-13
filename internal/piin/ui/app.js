// Application controller: bootstrap, SSE stream, navigation, uploads, board edits, and events.

import {
  $, TOKEN_KEY, THEME_KEY, PANEL_KEY, AUTONOMY_INFO, TEMPLATES, NUDGES,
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
  renderMessageHTML, hydrateImages, syncSendState, renderPendingFiles,
  renderResolvingBar, syncComposerMode, autoGrowInput, renderQuickSwitcher,
  renderOverview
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
  const upd = state.me.update;
  if (upd && upd.latest && localStorage.getItem('piin_dismissed_update') !== upd.latest) {
    $('updateLink').textContent = `新版本 v${upd.latest} 可用 ↗`;
    $('updateLink').href = upd.url || 'https://github.com/piin-mcp/piin/releases/latest';
    $('updateBanner').hidden = false;
  } else {
    $('updateBanner').hidden = true;
  }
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
    state.messages = data.messages || [];
    state.hasMoreOlder = Boolean(data.has_more);

    state.unreadDividerId = 0;
    if (prevUnread > 0 && prevUnread <= state.messages.length) {
      const idx = state.messages.length - prevUnread;
      if (idx > 0 && state.messages[idx]) state.unreadDividerId = state.messages[idx].id;
    }

    renderStageHeader();
    renderRoomPanel();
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
  if (!state.currentRoom) return;
  const lastId = state.messages.length > 0 ? state.messages[state.messages.length - 1].id : 0;
  if (lastId === 0) return;
  try {
    const data = await api(`/api/rooms/${encodeURIComponent(state.currentRoom)}/messages?since_id=${lastId}&limit=200&advance=false`);
    if (data.room && state.roomDetail && data.room.board_rev !== state.roomDetail.board_rev) {
      handleRoomOrBoardUpdate(data.room);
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

// --- Live SSE ---
async function startSSE() {
  if (state.sseAbort) state.sseAbort.abort();
  const ctrl = new AbortController();
  state.sseAbort = ctrl;
  let backoff = 1000;
  let hadConnectedOnce = false;

  while (!ctrl.signal.aborted) {
    try {
      setConnUI(false, hadConnectedOnce ? '重连中' : '连接中');
      const res = await fetch('/api/events', {
        headers: { Authorization: 'Bearer ' + state.token },
        signal: ctrl.signal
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

      const reader = res.body.getReader();
      const decoder = new TextDecoder();
      let buf = '';
      while (true) {
        const { done, value } = await reader.read();
        if (done) break;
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
    scheduleRefreshRooms(1200);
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
    return;
  }

  if ((ev.type === 'board' || ev.type === 'room') && ev.room_info) {
    if (ev.room_info.name === state.currentRoom) handleRoomOrBoardUpdate(ev.room_info);
    scheduleRefreshRooms(600);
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

$('roomsList').addEventListener('click', e => { const b = e.target.closest('[data-room]'); if (b) navigateTo(b.dataset.room); });
$('needsList').addEventListener('click', e => { const b = e.target.closest('[data-jump-room]'); if (b) navigateTo(b.dataset.jumpRoom, Number(b.dataset.jumpMsg)); });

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
  try {
    state.roomDetail = await api(`/api/rooms/${encodeURIComponent(state.currentRoom)}`, { method: 'PATCH', json: { autonomy: mode } });
    renderStageHeader();
    renderRoomPanel();
    toast(`自主度已切换为「${AUTONOMY_INFO[mode]?.label || mode}」`);
  } catch (err) { toast('切换失败：' + err.message); renderRoomPanel(); }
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

$('timeline').addEventListener('click', async e => {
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

$('msgInput').addEventListener('input', () => { autoGrowInput(); syncSendState(); });
$('msgInput').addEventListener('keydown', e => {
  if (e.isComposing || e.keyCode === 229) return;
  if (e.key === 'Enter' && ((e.ctrlKey || e.metaKey) || (!e.shiftKey && !isCoarsePointer()))) {
    e.preventDefault();
    sendMessage();
  }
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

$('newRoomBtn').addEventListener('click', () => { $('newRoomForm').reset(); $('newRoomErr').hidden = true; $('newRoomDlg').showModal(); $('newRoomSlug').focus(); });
$('newRoomForm').addEventListener('submit', async e => {
  e.preventDefault();
  const name = $('newRoomSlug').value.trim().toLowerCase();
  const topic = $('newRoomTopic').value.trim();
  const tplKey = document.querySelector('input[name="roomTpl"]:checked')?.value || 'blank';
  if (!/^[a-z0-9][a-z0-9._-]{0,63}$/.test(name)) {
    $('newRoomErr').textContent = '房间标识仅支持小写字母、数字和 - _ .';
    $('newRoomErr').hidden = false;
    return;
  }
  const tpl = TEMPLATES[tplKey] || TEMPLATES.blank;
  const payload = { name, topic };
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
  const mcpUrl = `${location.origin}/mcp`;
  $('detectedMcpUrl').textContent = mcpUrl;
  const port = location.port || '8765';
  const room = state.currentRoom || 'bod';
  $('joinPromptBox').textContent = `请阅读 https://piin-mcp.github.io/llms.txt 的接入指南与 piin-collab 规范，用 MCP 地址 ${mcpUrl} 与 Token <YOUR_AGENT_TOKEN> 接入 Piin，然后进入 #${room} 读白板并报到。`;
  $('tsCmd').textContent = `tailscale serve --bg ${port}\n# 自动获得合法 HTTPS：https://<你的机器名>.<tailnet>.ts.net/mcp`;
  $('cfgJson').textContent = JSON.stringify({
    mcpServers: { piin: { url: mcpUrl, headers: { Authorization: 'Bearer <YOUR_AGENT_TOKEN>' } } }
  }, null, 2);
  $('connectDlg').showModal();
});
$('copyJoinPromptBtn').addEventListener('click', async () => { await copyText($('joinPromptBox').textContent); toast('已复制一句话拉人 Prompt'); });
$('copyCfgBtn').addEventListener('click', async () => { await copyText($('cfgJson').textContent); toast('已复制 MCP 配置 JSON'); });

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
    if (state.boardEditing) { $('cancelBoardBtn').click(); return; }
    if (state.resolvesID > 0) { state.resolvesID = 0; state.resolvesMeta = null; renderResolvingBar(); }
  }
});

document.addEventListener('visibilitychange', () => {
  if (document.visibilityState === 'visible' && state.me) {
    scheduleRefreshRooms(200);
    catchUpOpenRoom();
    scheduleMarkRead();
  }
});

bootstrap();
