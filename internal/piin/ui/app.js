// Piin Web UI entry point: login gate, router, single dirty-board guard,
// global shortcuts (Ctrl/Cmd+K, Esc, Ctrl/Cmd+S), drag-drop, and module orchestration.

import {
  $, TOKEN_KEY, THEME_KEY, PANEL_KEY, state, caps,
  isDesktop3Pane, api, toast, syncThemeUI, revokeThumbs,
  openSheet, closeSheet, syncDesktopPanelPref, parseHash, updateDocumentTitle
} from './state.js';
import { colorFor } from './markdown.js';
import { onInvalidate, setRoomsData, applyRoomDetail, markRoomLocallyRead } from './store.js';
import { initDialogs, confirmDialog, openConnectDialog } from './dialogs.js';
import { initNav, renderNav, openQuickSwitcher } from './nav.js';
import { initOverview, renderOverview, patchOverviewPresence } from './overview.js';
import { initPanel, renderRoomPanel, cancelBoardEdit } from './panel.js';
import {
  initTimeline, renderStageEmpty, renderStageHeader, renderHeaderBadges,
  renderTimelineFull, scrollToBottom, isNearBottom, hydrateImages
} from './timeline.js';
import {
  initComposer, saveRoomDraft, restoreRoomDraft, primeAskReply,
  syncComposerAccess, uploadFiles, closeMentionMenu
} from './composer.js';
import { initAdmin, openTokensDialog, renderUpdateBanner, checkForUpdates } from './admin.js';
import { initSync, refreshRooms, refreshOverview, catchUpOpenRoom, scheduleMarkRead, startSSE, stopSSE } from './sync.js';

// Single dirty-board guard used by ALL view transitions (selectRoom, selectOverview, logout).
async function guardDirtyBoard() {
  if (!state.boardEditing || !state.boardDirty) return true;
  const ok = await confirmDialog({
    title: '白板有未保存修改',
    body: '切换视图会放弃当前未保存的白板改动，确定要继续吗？',
    confirmText: '放弃并切换',
    danger: true
  });
  if (ok) {
    state.boardEditing = false;
    state.boardDirty = false;
  }
  return ok;
}

// --- View Router ---

async function selectOverview(opts = {}) {
  if (!(await guardDirtyBoard())) return;
  if (state.currentRoom) saveRoomDraft(state.currentRoom);
  state.boardEditing = false;
  state.boardDirty = false;
  state.editingMsgId = 0;
  state.view = 'overview';
  state.currentRoom = null;
  state.roomDetail = null;
  $('appView').classList.add('overview-mode');
  $('curRoomHash').hidden = true;
  $('curRoomName').textContent = '收件箱 · 总览';
  $('curRoomTopic').textContent = '跨项目待拍板、在线 Agent 与工作流进度';
  $('curRoomTopic').hidden = false;
  $('stageControls').hidden = true;
  $('overviewSearchBtn').hidden = false;
  $('composerWrap').hidden = true;
  $('timeline').hidden = true;
  $('overviewView').hidden = false;
  $('newMsgPill').hidden = true;
  renderNav();
  updateDocumentTitle();
  if (state.overview) renderOverview();
  if (!opts.fromHash && location.hash !== '#overview') {
    const method = opts.replace ? 'replaceState' : 'pushState';
    history[method](null, '', '#overview');
  }
  try {
    await refreshOverview();
  } catch (err) {
    toast(`加载总览失败：${err.message}`);
  }
}

async function selectRoom(name, opts = {}) {
  if (!name) return;
  if (name !== state.currentRoom && !(await guardDirtyBoard())) return;
  if (state.currentRoom && state.currentRoom !== name) {
    saveRoomDraft(state.currentRoom);
  }
  const seq = ++state.navSeq;
  state.view = 'room';
  $('appView').classList.remove('overview-mode');
  $('curRoomHash').hidden = false;
  $('overviewSearchBtn').hidden = true;
  $('overviewView').hidden = true;
  $('timeline').hidden = false;

  const isSameRoom = name === state.currentRoom;
  if (!isSameRoom) {
    revokeThumbs();
    state.boardEditing = false;
    state.boardDirty = false;
    state.editingMsgId = 0;
    state.editingDraftText = '';
    state.filterKind = 'all';
    state.decisionMessages = null;
    document.querySelectorAll('#filterPopover [data-filter]').forEach(b => b.setAttribute('aria-checked', String(b.dataset.filter === 'all')));
    $('filterBtn').setAttribute('aria-pressed', 'false');
    // Reset settings <details> closed when switching rooms so whiteboard leads immediately!
    const det = $('roomSettingsDetails');
    if (det) det.open = false;
  }

  state.currentRoom = name;
  state.roomLoading = true;
  state.unseenBelow = 0;
  $('newMsgPill').hidden = true;
  $('stageControls').hidden = false;
  $('composerWrap').hidden = false;
  if (!isSameRoom) restoreRoomDraft(name);
  renderNav();
  updateDocumentTitle();
  if (!opts.fromHash && location.hash !== `#room/${name}`) {
    const method = opts.replace ? 'replaceState' : 'pushState';
    history[method](null, '', `#room/${name}`);
  }

  $('timeline').setAttribute('aria-busy', 'true');
  try {
    const prevSummary = state.rooms.find(r => r.name === name);
    const hadUnread = prevSummary ? prevSummary.unread_count : 0;
    const data = await api(`/api/rooms/${encodeURIComponent(name)}/messages?latest=1&limit=50&advance=true`);
    if (seq !== state.navSeq) return;

    state.roomMembers = data.members || [];
    state.roomCanPost = data.can_post !== false;
    state.roomCanBoard = data.can_board !== false;
    state.messages = data.messages || [];
    state.hasMoreOlder = Boolean(data.has_more);
    state.unreadDividerId = (hadUnread > 0 && state.messages.length >= hadUnread)
      ? state.messages[state.messages.length - hadUnread]?.id || 0
      : 0;

    state.roomLoading = false;
    applyRoomDetail(data.room);
    markRoomLocallyRead(name);
    renderStageHeader();
    renderRoomPanel();
    syncComposerAccess();
    renderTimelineFull(false);
    scrollToBottom(false);
  } catch (err) {
    if (seq === state.navSeq) {
      state.roomLoading = false;
      toast(`加载 #${name} 失败：${err.message}`);
    }
  } finally {
    if (seq === state.navSeq) {
      state.roomLoading = false;
      $('timeline').setAttribute('aria-busy', 'false');
    }
  }
}

async function jumpToMessage(room, msgId) {
  if (state.view !== 'room' || state.currentRoom !== room) {
    await selectRoom(room);
  }
  if (!msgId) return;
  for (let tries = 0; tries < 10; tries++) {
    const el = $('timelineCol').querySelector(`[data-msg-id="${msgId}"]`);
    if (el) {
      el.scrollIntoView({ behavior: 'smooth', block: 'center' });
      el.classList.remove('flash');
      void el.offsetWidth;
      el.classList.add('flash');
      return;
    }
    if (!state.hasMoreOlder || state.messages.length === 0) break;
    const oldestId = state.messages[0].id;
    const data = await api(`/api/rooms/${encodeURIComponent(room)}/messages?before_id=${oldestId}&limit=50&advance=false`);
    const existing = new Set(state.messages.map(m => m.id));
    const older = (data.messages || []).filter(m => !existing.has(m.id));
    state.messages = [...older, ...state.messages];
    state.hasMoreOlder = Boolean(data.has_more);
    renderTimelineFull(false);
  }
}

// --- Auth & Boot ---

function showLogin(errMsg = '') {
  stopSSE();
  closeSheet(false);
  $('appView').hidden = true;
  $('loginView').hidden = false;
  $('loginError').hidden = !errMsg;
  $('loginError').textContent = errMsg;
  $('tokenInput').focus();
}

async function enterApp(me) {
  state.me = me;
  $('loginView').hidden = true;
  $('appView').hidden = false;
  $('meAvatar').textContent = me.name.slice(0, 2);
  $('meAvatar').style.background = colorFor(me.name);
  $('meName').textContent = me.name;
  $('kindAskWrap').hidden = me.role === 'human';

  const isAdmin = caps().admin;
  $('meTokensBtn').hidden = !isAdmin;
  $('meInviteBtn').hidden = !isAdmin;
  $('meCheckUpdateBtn').hidden = !isAdmin;
  $('inviteFooterBtn').hidden = !isAdmin;
  if ($('meVersionLabel')) $('meVersionLabel').textContent = me.server_version ? `Piin v${me.server_version}` : 'Piin';
  renderUpdateBanner(me.update || null);
  syncDesktopPanelPref();

  await refreshRooms();
  startSSE();

  const target = parseHash();
  if (target?.view === 'overview') {
    await selectOverview({ fromHash: true });
  } else if (target?.view === 'room' && state.rooms.some(r => r.name === target.room)) {
    await selectRoom(target.room, { fromHash: true });
    if (target.msgId) await jumpToMessage(target.room, target.msgId);
  } else if (state.rooms.length > 0) {
    const firstActive = state.rooms.find(r => !r.archived_at) || state.rooms[0];
    await selectRoom(firstActive.name, { replace: true });
  } else {
    renderStageEmpty();
  }
}

// --- Wire Modules & Subscriptions ---

const sharedHooks = {
  selectRoom,
  selectOverview,
  jumpToMessage,
  primeAskReply,
  openTokensDialog,
  catchUpOpenRoom,
  scheduleMarkRead,
  startSSE,
  hydrateImages
};

initDialogs(sharedHooks);
initNav(sharedHooks);
initOverview(sharedHooks);
initPanel(sharedHooks);
initTimeline(sharedHooks);
initComposer(sharedHooks);
initAdmin(sharedHooks);
initSync(sharedHooks);

onInvalidate('nav', renderNav);
onInvalidate('header', () => { renderStageHeader(); renderHeaderBadges(); });
onInvalidate('panel', () => { renderRoomPanel(); syncComposerAccess(); });
onInvalidate('overview', renderOverview);
onInvalidate('presence', patchOverviewPresence);

state.onUnauthorized = (msg) => showLogin(msg);

// --- Login, Theme, Me-menu, Panel, Popover & Global Keyboard Wiring ---

$('revealTokenBtn').addEventListener('click', () => {
  const inp = $('tokenInput');
  const shown = inp.type === 'text';
  inp.type = shown ? 'password' : 'text';
  $('revealTokenBtn').setAttribute('aria-pressed', String(!shown));
  $('revealTokenBtn').innerHTML = `<svg class="i" aria-hidden="true"><use href="#i-${shown ? 'eye' : 'eye-off'}"/></svg>`;
});

$('loginForm').addEventListener('submit', async (e) => {
  e.preventDefault();
  const tok = $('tokenInput').value.trim();
  const errEl = $('loginError');
  errEl.hidden = true;
  if (!tok) { errEl.textContent = '请输入 Bearer Token'; errEl.hidden = false; return; }
  const btn = $('loginSubmitBtn');
  btn.disabled = true;
  try {
    const me = await api('/api/me', { tokenOverride: tok, skipAuthRedirect: true });
    localStorage.setItem(TOKEN_KEY, tok);
    state.token = tok;
    $('tokenInput').value = '';
    await enterApp(me);
  } catch (err) {
    errEl.textContent = err.status === 401 ? 'Token 无效或已失效，请检查后重试。' : err.message;
    errEl.hidden = false;
  } finally {
    btn.disabled = false;
  }
});

function toggleTheme() {
  const cur = document.documentElement.dataset.theme;
  const sysDark = matchMedia('(prefers-color-scheme: dark)').matches;
  const next = cur ? (cur === 'dark' ? 'light' : 'dark') : (sysDark ? 'light' : 'dark');
  localStorage.setItem(THEME_KEY, next);
  syncThemeUI();
}
$('themeBtn')?.addEventListener('click', toggleTheme);

// Me-menu popover actions
$('meMenuPopover').addEventListener('click', async (e) => {
  const btn = e.target.closest('[data-me-act]');
  if (!btn) return;
  $('meMenuPopover').hidePopover();
  const act = btn.dataset.meAct;
  if (act === 'invite') { closeSheet(false); openTokensDialog(true); }
  else if (act === 'tokens') { closeSheet(false); openTokensDialog(false); }
  else if (act === 'connect') { closeSheet(false); openConnectDialog(); }
  else if (act === 'update') { checkForUpdates(true); }
  else if (act === 'theme') { toggleTheme(); }
  else if (act === 'logout') {
    if (!(await guardDirtyBoard())) return;
    localStorage.removeItem(TOKEN_KEY);
    state.token = '';
    state.me = null;
    state.rooms = [];
    state.openQuestions = [];
    state.drafts.clear();
    revokeThumbs();
    showLogin();
  }
});
$('inviteFooterBtn').addEventListener('click', () => {
  closeSheet(false);
  openTokensDialog(true);
});
$('overviewSearchBtn').addEventListener('click', () => openQuickSwitcher('search'));

// Manual sync & offline reconnect
$('syncNowBtn').addEventListener('click', async () => {
  try {
    await refreshRooms();
    if (state.view === 'room' && state.currentRoom) await catchUpOpenRoom(false);
    else if (state.view === 'overview') await refreshOverview();
    toast('已同步最新状态');
  } catch (err) {
    toast(`同步失败：${err.message}`);
  }
});
$('retryConnBtn').addEventListener('click', () => startSSE());

// Responsive Sheets & Panel Toggle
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
window.addEventListener('resize', () => {
  if (isDesktop3Pane() && state.activeSheet) closeSheet(false);
  syncDesktopPanelPref();
});

// Position native popovers near their trigger button with viewport clamping
function bindPopoverPosition(triggerId, popoverId, preferAbove = false) {
  const trigger = $(triggerId);
  const pop = $(popoverId);
  if (!trigger || !pop) return;
  pop.addEventListener('toggle', (e) => {
    if (e.newState !== 'open') return;
    const r = trigger.getBoundingClientRect();
    const pw = pop.offsetWidth || 240;
    const ph = pop.offsetHeight || 160;
    const left = Math.max(8, Math.min(window.innerWidth - pw - 8, preferAbove ? r.left : r.right - pw));
    let top;
    if (preferAbove) {
      top = (r.top - ph - 8 >= 8) ? (r.top - ph - 8) : Math.min(window.innerHeight - ph - 8, r.bottom + 8);
    } else {
      top = (r.bottom + ph + 8 <= window.innerHeight) ? (r.bottom + 8) : Math.max(8, r.top - ph - 8);
    }
    pop.style.left = `${left}px`;
    pop.style.top = `${top}px`;
  });
}
bindPopoverPosition('nudgeBtn', 'nudgePopover', true);
bindPopoverPosition('filterBtn', 'filterPopover', false);
bindPopoverPosition('meMenuBtn', 'meMenuPopover', true);

// Drag & Drop File Upload on Stage
let dragDepth = 0;
$('stage').addEventListener('dragenter', (e) => {
  if (!state.currentRoom || !e.dataTransfer?.types?.includes('Files')) return;
  dragDepth++;
  $('dropOverlay').classList.add('show');
});
$('stage').addEventListener('dragover', (e) => {
  if (state.currentRoom && e.dataTransfer?.types?.includes('Files')) e.preventDefault();
});
$('stage').addEventListener('dragleave', () => {
  dragDepth = Math.max(0, dragDepth - 1);
  if (dragDepth === 0) $('dropOverlay').classList.remove('show');
});
$('stage').addEventListener('drop', (e) => {
  e.preventDefault();
  dragDepth = 0;
  $('dropOverlay').classList.remove('show');
  if (e.dataTransfer?.files?.length) uploadFiles(e.dataTransfer.files);
});

// Global Keyboard Shortcuts & Guards
document.addEventListener('keydown', (e) => {
  if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === 'k') {
    if (!state.me) return;
    e.preventDefault();
    if ($('quickSwitchDlg').open) $('quickSwitchDlg').close();
    else openQuickSwitcher('rooms');
    return;
  }
  if (e.key === 'Escape') {
    if (document.querySelector('dialog[open]')) return;
    if (state.activeSheet) { closeSheet(true); return; }
    if (state.boardEditing) { cancelBoardEdit(); return; }
    closeMentionMenu();
  }
});

// P0-7: Prevent accidental tab close when whiteboard has unsaved changes!
window.addEventListener('beforeunload', (e) => {
  if (state.boardEditing && state.boardDirty) {
    e.preventDefault();
    e.returnValue = '';
  }
});

// Focus-resume catch-up & hash routing
document.addEventListener('visibilitychange', () => {
  if (!document.hidden && state.token && state.me) {
    refreshRooms().catch(() => {});
    if (state.view === 'room' && state.currentRoom) {
      catchUpOpenRoom(false);
      if (isNearBottom()) scheduleMarkRead();
    } else if (state.view === 'overview') {
      refreshOverview().catch(() => {});
    }
  }
});
function handleHistoryNav() {
  const t = parseHash();
  if (!t || !state.me) return;
  if (t.view === 'overview' && state.view !== 'overview') {
    selectOverview({ fromHash: true });
  } else if (t.view === 'room' && t.room && (state.view !== 'room' || t.room !== state.currentRoom)) {
    selectRoom(t.room, { fromHash: true }).then(() => { if (t.msgId) jumpToMessage(t.room, t.msgId); });
  }
}
window.addEventListener('hashchange', handleHistoryNav);
window.addEventListener('popstate', handleHistoryNav);
matchMedia('(prefers-color-scheme: dark)').addEventListener('change', syncThemeUI);

// Boot: only clear saved token on 401 Unauthorized (never on transient 502 / restart / offline!).
syncThemeUI();
(async () => {
  if (!state.token) {
    showLogin();
    return;
  }
  try {
    const me = await api('/api/me', { skipAuthRedirect: true });
    await enterApp(me);
  } catch (err) {
    if (err.status === 401) {
      localStorage.removeItem(TOKEN_KEY);
      state.token = '';
      showLogin('会话已失效，请重新输入 Token。');
    } else {
      showLogin(`无法连接服务器（${err.message}），稍后可刷新重试。`);
    }
  }
})();
