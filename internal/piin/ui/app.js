import { initFilePicker } from './files.js';
import { clearDrafts, flushDrafts, loadDrafts } from './drafts.js';
import { confirmSend } from './outbox.js';
import { initJoinReview, openJoinReview, resetJoinReview, receiveJoinRequests } from './join.js';
import { english, localizeShell, sessionExpired } from './language.js';
// Piin Web UI entry point: login gate, router, single dirty-board guard,
// global shortcuts (Ctrl/Cmd+K, Esc, Ctrl/Cmd+S), drag-drop, and module orchestration.

import {
  $, TOKEN_KEY, THEME_KEY, PANEL_KEY, DEFAULT_LOBBY_ROOM, state, caps, totalOpenAsks,
  roomApi, formatRoomLabel, isDesktop3Pane, api, toast, syncThemeUI, revokeThumbs, prefersReducedMotion,
  openSheet, closeSheet, isDrawer, positionOverlay, syncDesktopPanelPref, parseHash, updateDocumentTitle
} from './state.js';
import { colorFor, renderAvatarInner } from './markdown.js';
import { onInvalidate, setRoomsData, applyRoomDetail, saveRoomSnapshot, getRoomSnapshot, clearRoomSnapshots } from './store.js';
import { initDialogs, confirmDialog } from './dialogs.js';
import { initNav, renderNav, openQuickSwitcher } from './nav.js';
import { initOverview, renderOverview, patchOverviewPresence } from './overview.js';
import { initPanel, renderRoomPanel, renderRoomMembers, cancelBoardEdit } from './panel.js';
import {
  initTimeline, renderStageEmpty, renderStageHeader, renderHeaderBadges, setUnreadBoundary,
  renderTimelineFull, scrollToBottom, hydrateImages, hideRefPreview,
  hasMessageChanges, leaveMessageEdit, applyFilter, loadOlderMessages
} from './timeline.js';
import {
  initComposer, saveRoomDraft, restoreRoomDraft, insertMention, insertMsgRef, primeReply,
  syncComposerAccess, uploadFiles, closeMentionMenu, renderResolvingBar
} from './composer.js';
import { initAdmin, openMembersDialog, renderUpdateBanner, checkForUpdates } from './admin.js';
import { initSync, refreshRooms, refreshOverview, catchUpOpenRoom, scheduleMarkRead, startSSE, stopSSE } from './sync.js';

localizeShell();
const openFilePicker = initFilePicker();

// A software keyboard can shrink the visible area without resizing the layout.
// Leave pinch zoom alone so zooming does not reflow the workspace.
const viewport = window.visualViewport;
if (viewport) {
  const fitKeyboard = () => {
    const height = Math.round(viewport.height);
    const style = document.documentElement.style;
    if (viewport.scale === 1 && height > 0 && height < innerHeight) style.setProperty('--view-height', height + 'px');
    else style.removeProperty('--view-height');
  };
  viewport.addEventListener('resize', fitKeyboard);
  fitKeyboard();
}

// The timeline reserves a native scrollbar. Its sibling must match that edge
// without clipping the mention menu above the composer.
new ResizeObserver(() => {
  const timeline = $('timeline');
  const gutter = timeline.offsetWidth - timeline.clientWidth;
  $('composerWrap').style.setProperty('--scroll-gutter', gutter + 'px');
}).observe($('timeline'));

for (const btn of document.querySelectorAll('[data-language-toggle]')) {
  const label = btn.querySelector('[lang]');
  if (english) {
    label.lang = 'zh-CN';
    label.textContent = '中文';
  }
  btn.title = english ? 'Switch to Chinese' : '切换到英语';
  btn.addEventListener('click', () => {
    const busy = state.sending || [...state.drafts.values()].some(d => d.pendingFiles.some(f => f.status === 'uploading'));
    if (state.boardDirty || state.editingMsgId || busy || !flushDrafts()) {
      btn.closest('[popover]')?.hidePopover();
      closeSheet();
      toast(english ? 'Finish pending edits and uploads, and make sure drafts can be saved first.' : '请先完成编辑和上传，并确认草稿可以保存。');
      return;
    }
    const url = new URL(location.href);
    const lang = english ? 'zh' : 'en';
    localStorage.setItem('piin_language',lang);
    url.searchParams.set('lang',lang);
    location.replace(url);
  });
}

async function mayLeaveRoom(fromHash = false) {
  if (state.boardEditing && state.boardDirty) {
    const ok = await confirmDialog({
      title: english ? 'Discard whiteboard edits?' : '放弃白板修改？',
      body: english ? 'Your changes to the whiteboard have not been saved.' : '白板上的修改还没有保存。',
      cancelText: english ? 'Keep editing' : '继续编辑',
      confirmText: english ? 'Discard changes' : '放弃修改',
      danger: true
    });
    if (!ok) {
      if (fromHash) history.replaceState(null, '', '#room/' + state.currentRoom);
      return false;
    }
  }
  if (state.editingMsgId && !(await leaveMessageEdit())) {
    if (fromHash) history.replaceState(null, '', '#room/' + state.currentRoom);
    return false;
  }
  return true;
}

// --- View Router ---

async function selectOverview(opts = {}) {
  if (!(await mayLeaveRoom(opts.fromHash))) return;
  ++state.navSeq;
  if (state.currentRoom) {
    saveRoomDraft(state.currentRoom);
    if (!state.roomLoading && state.roomDetail?.name === state.currentRoom) {
      saveRoomSnapshot(state.currentRoom, {
        roomDetail: state.roomDetail,
        messages: state.messages,
        hasMoreOlder: state.hasMoreOlder,
        members: state.roomMembers,
        canPost: state.roomCanPost,
        canBoard: state.roomCanBoard,
        stale: false
      });
    }
  }
  state.roomLoading = false;
  state.boardEditing = false;
  state.boardDirty = false;
  state.editingMsgId = 0;
  state.view = 'overview';
  state.currentRoom = null;
  state.roomDetail = null;
  $('appView').classList.add('overview-mode');
  $('curRoomHash').hidden = true;
  $('curRoomName').textContent = english ? 'Inbox' : '收件箱';
  $('curRoomName').removeAttribute('title');
  $('curRoomTopic').textContent = english ? 'Open questions and project updates' : '查看待处理问题和项目进度';
  $('curRoomTopic').hidden = false;
  $('stageControls').hidden = true;
  $('overviewSearchBtn').hidden = false;
  $('composerWrap').hidden = true;
  $('timeline').hidden = true;
  $('overviewView').hidden = false;
  state.unseenBelow = 0;
  state.unseenMentionsBelow = 0;
  $('newMsgPill').hidden = true;
  $('newMsgPill').classList.remove('has-mention');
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
    toast(english ? `Could not load inbox: ${err.message}` : `无法加载收件箱。${err.message}`);
  }
}

async function selectRoom(name, opts = {}) {
  if (!name) return false;
  if (name !== state.currentRoom && !(await mayLeaveRoom(opts.fromHash))) return false;
  if (state.currentRoom && state.currentRoom !== name) {
    saveRoomDraft(state.currentRoom);
    if (!state.roomLoading && state.roomDetail?.name === state.currentRoom) {
      saveRoomSnapshot(state.currentRoom, {
        roomDetail: state.roomDetail,
        messages: state.messages,
        hasMoreOlder: state.hasMoreOlder,
        members: state.roomMembers,
        canPost: state.roomCanPost,
        canBoard: state.roomCanBoard,
        stale: false
      });
    }
  }
  const seq = ++state.navSeq;
  state.view = 'room';
  $('appView').classList.remove('overview-mode');
  $('curRoomHash').hidden = false;
  $('overviewSearchBtn').hidden = true;
  $('overviewView').hidden = true;
  $('timeline').hidden = false;

  const isSameRoom = name === state.currentRoom;
  const cached = !isSameRoom ? getRoomSnapshot(name) : null;
  if (!isSameRoom) {
    state.boardEditing = false;
    state.boardDirty = false;
    state.editingMsgId = 0;
    state.editingDraftText = '';
    state.filterKind = 'all';
    state.askMessages = null;
    document.querySelectorAll('#filterPopover [data-filter]').forEach(b => b.setAttribute('aria-checked', String(b.dataset.filter === 'all')));
    $('filterBtn').setAttribute('aria-pressed', 'false');
    // Reset settings <details> closed when switching rooms so whiteboard leads immediately!
    const det = $('roomSettingsDetails');
    if (det) det.open = false;

    if (!cached) {
      state.roomDetail = null;
      state.roomCanPost = false;
      state.roomCanBoard = false;
      state.messages = [];
      state.roomMembers = [];
      const loading = document.createElement('p');
      loading.className = 'empty-state';
      loading.setAttribute('role', 'status');
      loading.textContent = english ? 'Loading messages…' : '正在加载消息…';
      $('timelineCol').replaceChildren(loading);
      $('curRoomName').textContent = formatRoomLabel(name);
      $('curRoomTopic').hidden = true;
      $('headerAskBtn').hidden = true;
      $('togglePanelBtn').disabled = true;
      $('editBoardBtn').disabled = true;
      $('filterBtn').disabled = true;
      $('filesBtn').disabled = true;
      $('roomPanel').inert = true;
    }
  }

  state.currentRoom = name;
  state.roomLoading = !cached;
  state.unseenBelow = 0;
  state.unseenMentionsBelow = 0;
  $('newMsgPill').hidden = true;
  $('newMsgPill').classList.remove('has-mention');
  $('stageControls').hidden = false;
  $('composerWrap').hidden = false;
  if (!isSameRoom) restoreRoomDraft(name);
  renderNav();
  updateDocumentTitle();
  if (!opts.fromHash && location.hash !== `#room/${name}`) {
    const method = opts.replace ? 'replaceState' : 'pushState';
    history[method](null, '', `#room/${name}`);
  }

  const prevSummary = state.rooms.find(r => r.name === name);
  const hadUnread = prevSummary ? prevSummary.unread_count : 0;

  if (cached) {
    state.roomDetail = cached.roomDetail;
    state.roomMembers = cached.members;
    state.roomCanPost = cached.canPost;
    state.roomCanBoard = cached.canBoard;
    state.messages = cached.messages;
    state.hasMoreOlder = cached.hasMoreOlder;
    setUnreadBoundary(hadUnread);
    $('timeline').setAttribute('aria-busy', 'false');
    $('roomPanel').inert = false;
    $('togglePanelBtn').disabled = false;
    $('filterBtn').disabled = false;
    $('filesBtn').disabled = false;
    renderStageHeader();
    renderRoomPanel();
    syncComposerAccess();
    renderTimelineFull(false);
    scrollToBottom(false);
    // Stale-while-revalidate in the background so switching rooms is instant yet authoritative.
    const revalidate = catchUpOpenRoom(Boolean(cached.stale));
    if (opts.awaitFresh) await revalidate;
    return true;
  }

  $('timeline').setAttribute('aria-busy', 'true');
  try {
    const data = await api(`${roomApi(name, '/messages')}?latest=1&limit=50&advance=false`);
    if (seq !== state.navSeq) return;

    state.roomMembers = data.members || [];
    state.roomCanPost = data.can_post !== false;
    state.roomCanBoard = data.can_board !== false;
    state.messages = data.messages || [];
    state.messages.forEach(confirmSend);
    state.hasMoreOlder = Boolean(data.has_more);
    setUnreadBoundary(hadUnread);

    state.roomLoading = false;
    applyRoomDetail(data.room);
    saveRoomSnapshot(name, {
      roomDetail: state.roomDetail,
      messages: state.messages,
      hasMoreOlder: state.hasMoreOlder,
      members: state.roomMembers,
      canPost: state.roomCanPost,
      canBoard: state.roomCanBoard,
      stale: false
    });
    $('roomPanel').inert = false;
    $('togglePanelBtn').disabled = false;
    $('filterBtn').disabled = false;
    $('filesBtn').disabled = false;
    renderStageHeader();
    renderRoomPanel();
    syncComposerAccess();
    renderTimelineFull(false);
    scrollToBottom(false);
    scheduleMarkRead();
    const latest = state.rooms.find(r => r.name === name)?.last_message_id;
    if (latest > (state.messages.at(-1)?.id || 0)) catchUpOpenRoom();
    return true;
  } catch (err) {
    if (seq === state.navSeq) {
      state.roomLoading = false;
      toast((english ? `Could not open #${name}. ` : `加载 #${name} 失败，`) + err.message);
      if (!isSameRoom) await selectOverview({ replace: true });
    }
    return false;
  } finally {
    if (seq === state.navSeq) {
      state.roomLoading = false;
      $('timeline').setAttribute('aria-busy', 'false');
    }
  }
}

async function jumpToMessage(room, msgId) {
  if (state.view !== 'room' || state.currentRoom !== room) {
    if (!(await selectRoom(room, { awaitFresh: Boolean(msgId) }))) return false;
  }
  if (!msgId || state.roomLoading || state.currentRoom !== room) return false;
  const seq = state.navSeq;
  if (state.filterKind !== 'all' && !$('timelineCol').querySelector(`[data-msg-id="${msgId}"]`)) {
    if (!(await applyFilter('all')) || seq !== state.navSeq) return;
  }
  if (state.hasMoreOlder && msgId < state.messages[0]?.id) {
    await loadOlderMessages(msgId);
    if (seq !== state.navSeq) return;
  }
  const el = $('timelineCol').querySelector(`[data-msg-id="${msgId}"]`);
  if (!el) return false;
  el.scrollIntoView({ behavior: prefersReducedMotion() ? 'auto' : 'smooth', block: 'center' });
  el.classList.remove('flash');
  void el.offsetWidth;
  el.classList.add('flash');
  return true;
}

// --- Auth & Boot ---

function resetWorkspace() {
  ++state.navSeq;
  clearTimeout(state.markReadTimer);
  clearDrafts();
  clearRoomSnapshots();
  state.me = state.currentRoom = state.roomDetail = state.overview = null;
  state.boardEditing = state.boardDirty = state.roomCanPost = state.roomCanBoard = false;
  state.view = 'room';
  state.rooms = [];
  state.messages = [];
  state.openQuestions = [];
  state.roomMembers = [];
  state.presence = [];
  state.presenceSig = state.overviewProject = '';
  restoreRoomDraft(null);
  revokeThumbs();
  for (const id of ['timelineCol', 'overviewView', 'roomsList', 'boardReadView', 'roomMembersList']) $(id).replaceChildren();
  $('roomPanel').inert = true;
  $('stageControls').hidden = $('composerWrap').hidden = true;
}

function showLogin(errMsg = '') {
  stopSSE();
  resetJoinReview();
  document.querySelectorAll('dialog[open]').forEach(dialog => dialog.close());
  document.querySelectorAll(':popover-open').forEach(pop => pop.hidePopover());
  $('joinLoginHint').hidden = parseHash()?.view !== 'join';
  closeSheet(false);
  $('appView').hidden = true;
  $('loginView').hidden = false;
  $('loginError').hidden = !errMsg;
  $('loginError').textContent = errMsg;
  if ($('tokenInput').type === 'text') $('revealTokenBtn').click();
  $('tokenInput').focus();
}

async function enterApp(me) {
  if (state.me && (state.me.name !== me.name || state.me.device_id !== me.device_id)) resetWorkspace();
  state.me = me;
  await refreshRooms();
  if (!state.token || state.me !== me) return;
  loadDrafts();
  $('loginView').hidden = true;
  $('appView').hidden = false;
  $('meAvatar').innerHTML = renderAvatarInner(me.name, me.role || '');
  $('meAvatar').style.background = colorFor(me.name, me.role || '');
  $('meName').textContent = me.name;
  if ($('askToggleBtn')) $('askToggleBtn').hidden = me.role === 'human';

  const isAdmin = caps().admin;
  $('meCheckUpdateBtn').hidden = !isAdmin;
  if ($('meVersionLabel')) $('meVersionLabel').textContent = me.server_version ? `Piin v${me.server_version}` : 'Piin';
  renderUpdateBanner(me.update || null);
  syncDesktopPanelPref();
  startSSE();

  const target = parseHash();
  if (target?.view === 'join') {
    await selectOverview({ fromHash: true });
    if (parseHash()?.code === target.code) openJoinReview(target.code);
  } else if (target?.view === 'overview') {
    await selectOverview({ fromHash: true });
  } else if (target?.view === 'room' && state.rooms.some(r => r.name === target.room)) {
    if (await selectRoom(target.room, { fromHash: true }) && target.msgId) {
      await jumpToMessage(target.room, target.msgId);
    }
  } else if (totalOpenAsks() > 0) {
    await selectOverview({ replace: true });
  } else if (state.rooms.length > 0) {
    const firstActive = state.rooms.find(r => r.name === DEFAULT_LOBBY_ROOM && !r.archived_at)
      || state.rooms.find(r => !r.archived_at)
      || state.rooms[0];
    await selectRoom(firstActive.name, { replace: true });
  } else {
    renderStageEmpty();
  }
}

// --- Wire Modules & Subscriptions ---

const sharedHooks = {
  openFilePicker,
  receiveJoinRequests,
  selectRoom,
  selectOverview,
  jumpToMessage,
  insertMention,
  insertMsgRef,
  primeReply,
  openMembersDialog,
  catchUpOpenRoom,
  scheduleMarkRead,
  startSSE,
  hydrateImages
};

initDialogs(sharedHooks);
initJoinReview();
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
onInvalidate('reply', () => {
  renderResolvingBar();
  toast(english ? 'The question is no longer open. Your draft is still here.' : '这条提问已结束，输入的文字已保留。');
});
onInvalidate('presence', () => { patchOverviewPresence(); renderRoomMembers(); });

state.onUnauthorized = (msg) => {
  resetWorkspace();
  showLogin(msg);
};

// --- Login, Theme, Me-menu, Panel, Popover & Global Keyboard Wiring ---

$('revealTokenBtn').addEventListener('click', () => {
  const inp = $('tokenInput');
  const shown = inp.type === 'text';
  inp.type = shown ? 'password' : 'text';
  $('revealTokenBtn').setAttribute('aria-pressed', String(!shown));
  $('revealTokenBtn').setAttribute('aria-label', shown
    ? (english ? 'Show token' : '显示令牌') : (english ? 'Hide token' : '隐藏令牌'));
  $('revealTokenBtn').innerHTML = `<svg class="i" aria-hidden="true"><use href="#i-${shown ? 'eye' : 'eye-off'}"/></svg>`;
});

async function signInWeb(token, restore = false) {
  const opts = {tokenOverride:token, skipAuthRedirect:true, cache:'no-store'};
  const me = await api('/api/me',opts);
  if (me.login_method !== 'manual') {
    if (!restore) localStorage.setItem(TOKEN_KEY,token);
    state.token = token;
    return me;
  }
  // Two tabs opening an older binding should pick up the same migration.
  const enroll = async () => {
    if (restore && localStorage.getItem(TOKEN_KEY) !== token) {
      const current = localStorage.getItem(TOKEN_KEY);
      if (!current) throw new Error(english ? 'Signed out' : '已退出登录');
      const updated = await api('/api/me',{...opts,tokenOverride:current});
      state.token = current;
      return updated;
    }
    const label = /Android|iPhone|iPad|Windows|Macintosh|Linux/.exec(navigator.userAgent)?.[0] || 'Web';
    let session;
    try {
      session = await api('/api/me/device',{...opts,method:'POST',json:{client:'web',label}});
    } catch (err) {
      if (err.data?.code !== 'device_limit_reached') throw err;
      if (restore) return me;
      throw new Error(english ? 'Device limit reached. Remove an unused device first.' : '设备数已达上限，请先移除不用的设备。');
    }
    if (!session?.token || !session.device?.id) throw new Error(english ? 'Incomplete device sign-in' : '设备登录信息不完整');
    try {
      localStorage.setItem(TOKEN_KEY,session.token);
    } catch (err) {
      await api('/api/me/device',{...opts,method:'DELETE',tokenOverride:session.token}).catch(()=>{});
      throw err;
    }
    state.token = session.token;
    return {...me, device_id:session.device.id, login_method:session.device.method};
  };
  return navigator.locks ? navigator.locks.request('piin-browser-sign-in',enroll) : enroll();
}

$('loginForm').addEventListener('submit', async (e) => {
  e.preventDefault();
  const tok = $('tokenInput').value.trim();
  const errEl = $('loginError');
  errEl.hidden = true;
  if (!tok) { errEl.textContent = english ? 'Enter your personal access token.' : '请输入个人访问令牌'; errEl.hidden = false; return; }
  const btn = $('loginSubmitBtn');
  btn.disabled = true;
  try {
    const me = await signInWeb(tok);
    $('tokenInput').value = '';
    await enterApp(me);
  } catch (err) {
    errEl.textContent = err.status === 401 ? (english ? 'Invalid or expired token. Check with an admin.' : '令牌无效或已过期，请联系管理员确认。') : err.message;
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
  if (act === 'members') { closeSheet(false); openMembersDialog(false); }
  else if (act === 'update') { checkForUpdates(true); }
  else if (act === 'theme') { toggleTheme(); }
  else if (act === 'logout') {
    if (!(await mayLeaveRoom())) return;
    stopSSE();
    let signOutWarning = '';
    if (state.me?.login_method === 'token_web') {
      try {
        await api('/api/me/device',{method:'DELETE',skipAuthRedirect:true,signal:AbortSignal.timeout(4000)});
      } catch (err) {
        if (err.status !== 401) signOutWarning = english ? 'Signed out locally. Check the device list when online.' : '已在本机退出，联网后请核对设备列表。';
      }
    }
    localStorage.removeItem(TOKEN_KEY);
    state.token = '';
    resetWorkspace();
    showLogin(signOutWarning);
  }
});
$('membersFooterBtn').addEventListener('click', () => {
  closeSheet(false);
  openMembersDialog(false);
});
$('overviewSearchBtn').addEventListener('click', () => openQuickSwitcher());

// Manual sync & offline reconnect
$('syncNowBtn').addEventListener('click', async () => {
  try {
    await refreshRooms();
    if (state.view === 'room' && state.currentRoom && !(await catchUpOpenRoom(false))) {
      toast(english ? 'Could not sync messages. Try again.' : '消息同步失败，请重试。');
      return;
    }
    toast(english ? 'Synced latest state' : '已同步最新状态');
  } catch (err) {
    toast(english ? `Sync failed: ${err.message}` : `同步失败：${err.message}`);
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
  if (state.activeSheet && !isDrawer(state.activeSheet)) closeSheet(false);
  document.querySelectorAll(':popover-open').forEach(pop => pop.hidePopover());
  hideRefPreview();
  syncDesktopPanelPref();
});

for (const [button, menu, options] of [
  ['filterBtn', 'filterPopover', { end: true }],
  ['meMenuBtn', 'meMenuPopover', { above: true }]
]) {
  $(menu).addEventListener('toggle', e => {
    if (e.newState === 'open') positionOverlay(e.currentTarget, $(button), options);
  });
}

// Drag & Drop File Upload on Stage
let dragDepth = 0;
function acceptsFiles() {
  return state.currentRoom && !state.roomLoading && !state.roomDetail?.archived_at && caps().post;
}
$('stage').addEventListener('dragenter', (e) => {
  if (!acceptsFiles() || !e.dataTransfer?.types?.includes('Files')) return;
  dragDepth++;
  $('dropOverlay').classList.add('show');
});
$('stage').addEventListener('dragover', (e) => {
  if (!e.dataTransfer?.types?.includes('Files')) return;
  e.preventDefault();
  if (!acceptsFiles()) e.dataTransfer.dropEffect = 'none';
});
$('stage').addEventListener('dragleave', () => {
  dragDepth = Math.max(0, dragDepth - 1);
  if (dragDepth === 0) $('dropOverlay').classList.remove('show');
});
$('stage').addEventListener('drop', (e) => {
  e.preventDefault();
  dragDepth = 0;
  $('dropOverlay').classList.remove('show');
  if (acceptsFiles() && e.dataTransfer?.files?.length) uploadFiles(e.dataTransfer.files);
});

// Global Keyboard Shortcuts & Guards
document.addEventListener('keydown', (e) => {
  if (e.isComposing || e.defaultPrevented) return;
  if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === 'k') {
    if (!state.me) return;
    e.preventDefault();
    if ($('quickSwitchDlg').open) $('quickSwitchDlg').close();
    else openQuickSwitcher();
    return;
  }
  if (e.key === 'Escape') {
    if (document.querySelector('dialog[open], :popover-open')) return;
    if (state.activeSheet) { closeSheet(true); return; }
    if (state.boardEditing) { cancelBoardEdit(); return; }
    closeMentionMenu();
  }
});

window.addEventListener('pagehide', flushDrafts);
window.addEventListener('storage', (event) => {
  if (event.key === TOKEN_KEY && state.token && event.oldValue === state.token && !event.newValue) {
    state.token = '';
    resetWorkspace();
    showLogin(sessionExpired);
  }
});
window.addEventListener('beforeunload', (e) => {
  if (!flushDrafts() || state.sending || (state.boardEditing && state.boardDirty) || hasMessageChanges()) {
    e.preventDefault();
    e.returnValue = '';
  }
});

// Focus-resume catch-up & hash routing
document.addEventListener('visibilitychange', () => {
  if (document.hidden) flushDrafts();
  if (!document.hidden && state.token && state.me) {
    refreshRooms().catch(() => {});
    if (state.view === 'room' && state.currentRoom) catchUpOpenRoom(false);
  }
});
async function handleHistoryNav() {
  const t = parseHash();
  if (!state.me) {
    $('joinLoginHint').hidden = t?.view !== 'join';
    return;
  }
  if (!t) return;
  if (t.view === 'join') {
    openJoinReview(t.code);
    return;
  }
  if ($('joinDlg').open) $('joinDlg').close();
  if (t.view === 'overview' && state.view !== 'overview') {
    selectOverview({ fromHash: true });
  } else if (t.view === 'room' && t.room) {
    if (t.room !== state.currentRoom && !(await selectRoom(t.room, { fromHash: true }))) return;
    if (t.msgId) await jumpToMessage(t.room, t.msgId);
  }
}
window.addEventListener('hashchange', handleHistoryNav);
matchMedia('(prefers-color-scheme: dark)').addEventListener('change', syncThemeUI);

// Boot: only clear saved token on 401 Unauthorized (never on transient 502 / restart / offline!).
syncThemeUI();
(async () => {
  if (!state.token) {
    showLogin();
    return;
  }
  try {
    const me = await signInWeb(state.token, true);
    await enterApp(me);
  } catch (err) {
    if (err.status === 401) {
      localStorage.removeItem(TOKEN_KEY);
      state.token = '';
      showLogin(sessionExpired);
    } else {
      showLogin(english ? `Cannot reach server (${err.message}). Refresh to retry.` : `无法连接服务器（${err.message}），稍后可刷新重试。`);
    }
  }
})();
