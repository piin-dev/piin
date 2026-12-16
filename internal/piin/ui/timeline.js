import { english } from './language.js';
// Timeline rendering with keyed DOM patching (D3), scroll anchor preservation,
// server-backed ask filter, 2-action ask cards + overflow menu, and data-action dispatch.

import {
  $, DEFAULT_PROJECT_SLUG, DEFAULT_PROJECT_NAME, state, caps,
  splitRoom, roomApi, formatRoomLabel, messageMentionsMe, prefersReducedMotion, positionOverlay, api, toast, fetchThumb, fetchRawBlob, triggerDownloadBlob
} from './state.js';
import {
  esc, icon, stripMd, renderAvatarHTML, formatSize, formatTime, formatFullTime,
  dayKey, dayLabel, copyText, renderMarkdown
} from './markdown.js';
import { appendMessageToCurrentTimeline, updateMessageInStore, removeMessageFromState } from './store.js';
import { confirmDialog, openLightbox, openTextPreview, canPreviewText } from './dialogs.js';

let hooks = {};
let cachedMsgsRef = null;
let cachedMsgsLen = -1;
let cachedMsgMap = new Map();
// Only the current room needs temporary emphasis. The server owns unread counts.
const freshMentions = new Set();

export function setUnreadBoundary(count) {
  freshMentions.clear();
  state.unreadDividerId = 0;
  state.unreadMentionCount = 0;
  const meLow = state.me?.name ? String(state.me.name).toLowerCase() : '';
  for (let i = state.messages.length - 1; i >= 0 && count > 0; i--) {
    const m = state.messages[i];
    if (meLow && String(m.author || '').toLowerCase() === meLow) continue;
    count--;
    state.unreadDividerId = m.id;
    if (messageMentionsMe(m)) freshMentions.add(m.id);
  }
  state.unreadMentionCount = freshMentions.size;
}

const seen = new IntersectionObserver(entries => {
  for (const {target, isIntersecting} of entries) {
    if (!target.isConnected) { seen.unobserve(target); continue; }
    if (!isIntersecting || document.hidden) continue;
    seen.unobserve(target);
    freshMentions.delete(Number(target.dataset.msgId));
    target.classList.replace('new-mention', 'seen-mention');
  }
}, { root: $('timeline') });

function observeMentions() {
  seen.disconnect();
  for (const row of $('timelineCol').querySelectorAll('.new-mention')) seen.observe(row);
}

let activeRefTarget = null;
let avatarPressTimer = null;
let avatarPressOrigin = null;
let suppressNextAvatarClick = false;

function getRoomMsgMap() {
  const list = state.messages || [];
  if (list !== cachedMsgsRef || list.length !== cachedMsgsLen) {
    cachedMsgsRef = list;
    cachedMsgsLen = list.length;
    cachedMsgMap = new Map(list.map((m, i) => [m.id, i]));
  }
  return cachedMsgMap;
}

export function resolveRoomMsgRef(id) {
  if (!id || id <= 0) return null;
  const map = getRoomMsgMap();
  const msg = state.messages[map.get(id)];
  if (msg) return { loaded: true, msg };
  const list = state.messages || [];
  if (state.hasMoreOlder && list.length > 0 && id < list[0].id) {
    return { loaded: false, msg: null };
  }
  return null;
}

export function resolveRoomRef(slug) {
  if (!slug) return null;
  const r = (state.rooms || []).find(x => x.name === slug);
  if (!r) return null;
  const label = formatRoomLabel(r.name, r.project || '');
  return { name: r.name, title: r.topic ? `${label} · ${r.topic}` : label };
}

function getKnownMentionSet() {
  const members = state.roomMembers || [];
  if (members.length === 0) return null;
  const set = new Set(['all']);
  for (const m of members) if (m.name) set.add(m.name.toLowerCase());
  for (const m of (state.messages || [])) if (m.author) set.add(m.author.toLowerCase());
  if (state.roomDetail?.lead_agent) set.add(state.roomDetail.lead_agent.toLowerCase());
  if (state.me?.name) set.add(state.me.name.toLowerCase());
  return set;
}

export function getRoomMarkdownOpts(extra = null) {
  const base = {
    resolveMsgRef: resolveRoomMsgRef,
    resolveRoomRef,
    knownMentions: getKnownMentionSet(),
    meName: state.me?.name || ''
  };
  return extra ? { ...base, ...extra } : base;
}

export function hideRefPreview() {
  activeRefTarget = null;
  const pop = $('refPreviewPop');
  if (pop) pop.hidden = true;
}

function showRefPreview(btn) {
  const pop = $('refPreviewPop');
  if (!pop || !btn) return;
  const id = Number(btn.dataset.refId);
  if (!id) return;
  const ref = resolveRoomMsgRef(id);
  if (!ref) {
    hideRefPreview();
    return;
  }
  activeRefTarget = btn;
  if (ref.loaded && ref.msg) {
    const m = ref.msg;
    const excerpt = stripMd(m.body) || (m.attachments?.length
      ? (english ? `Files attached · ${m.attachments.length}` : `${m.attachments.length} 个附件`)
      : (english ? 'No text' : '无正文'));
    pop.innerHTML = `
      <div class="ref-preview-head">
        ${renderAvatarHTML(m.author, m.author_role || '', 'avatar-sm')}
        <strong>${esc(m.author)}</strong>
        <span class="ref-preview-meta">#${m.id} · ${formatTime(m.created_at)}</span>
      </div>
      <div class="ref-preview-body">${esc(excerpt)}</div>
    `;
  } else {
    pop.innerHTML = `
      <div class="ref-preview-head">
        <strong>${english ? 'Earlier message' : '历史消息'} #${id}</strong>
      </div>
      <div class="ref-preview-body">${english ? `Load older messages to find #${id}` : `加载更早消息并定位到 #${id}`}</div>
    `;
  }
  pop.hidden = false;
  positionOverlay(pop, btn, { above: true });
}

export function initTimeline(h) {
  hooks = h;
  document.addEventListener('visibilitychange', observeMentions);
  wireTimeline();
}

export function isNearBottom() {
  const tl = $('timeline');
  return tl.scrollHeight - tl.scrollTop - tl.clientHeight < 90;
}

export function scrollToBottom(smooth = false) {
  const tl = $('timeline');
  tl.scrollTo({ top: tl.scrollHeight, behavior: (smooth && !prefersReducedMotion()) ? 'smooth' : 'auto' });
  state.unseenBelow = 0;
  state.unseenMentionsBelow = 0;
  $('newMsgPill').hidden = true;
  $('newMsgPill').classList.remove('has-mention');
}

function captureScrollAnchor() {
  const tl = $('timeline');
  if (isNearBottom()) return { atBottom: true };
  const tlTop = tl.getBoundingClientRect().top;
  const nodes = $('timelineCol').querySelectorAll('[data-msg-id]');
  for (const el of nodes) {
    const r = el.getBoundingClientRect();
    if (r.bottom >= tlTop) {
      return { atBottom: false, id: el.dataset.msgId, offset: r.top - tlTop };
    }
  }
  return { atBottom: false, scrollTop: tl.scrollTop };
}

function restoreScrollAnchor(anchor) {
  if (!anchor) return;
  const tl = $('timeline');
  if (anchor.atBottom) {
    scrollToBottom(false);
    return;
  }
  if (anchor.id) {
    const el = $('timelineCol').querySelector(`[data-msg-id="${anchor.id}"]`);
    if (el) {
      const tlTop = tl.getBoundingClientRect().top;
      tl.scrollTop += (el.getBoundingClientRect().top - tlTop) - anchor.offset;
      return;
    }
  }
  if (typeof anchor.scrollTop === 'number') tl.scrollTop = anchor.scrollTop;
}

function setImgState(img, next) {
  const frame = img.closest('[data-img-state]');
  if (!frame) return;
  frame.dataset.imgState = next;
  const label = frame.querySelector('.att-img-state-label');
  if (label) {
    label.textContent = next === 'error' ? (english ? 'Failed to load' : '加载失败') : '';
  }
}

export function hydrateImages(root) {
  if (!root) return;
  root.querySelectorAll('img[data-auth-img]').forEach(img => {
    if (img.dataset.hydrated) return;
    img.dataset.hydrated = '1';
    setImgState(img, 'loading');
    fetchThumb(img.dataset.authImg)
      .then(({ url }) => {
        if (!img.isConnected) return;
        const done = () => { if (img.isConnected) setImgState(img, 'loaded'); };
        const fail = () => {
          if (!img.isConnected) return;
          img.alt = english ? 'Image failed to load' : '图片加载失败';
          setImgState(img, 'error');
        };
        img.addEventListener('load', done, { once: true });
        img.addEventListener('error', fail, { once: true });
        img.src = url;
        if (img.complete && img.naturalWidth > 0) done();
      })
      .catch(() => {
        if (!img.isConnected) return;
        img.alt = english ? 'Image failed to load' : '图片加载失败';
        setImgState(img, 'error');
      });
  });
}

export function matchesFilter(m) {
  if (state.filterKind === 'ask_human') return m.kind === 'ask_human';
  if (state.filterKind === 'files') return (m.attachments?.length || 0) > 0;
  return true;
}

function activeMessagesList() {
  if (state.filterKind === 'ask_human' && Array.isArray(state.askMessages)) {
    return state.askMessages;
  }
  return state.messages.filter(matchesFilter);
}

export function shouldGroup(msg, prev) {
  if (!prev) return false;
  if (msg.kind !== 'chat' || prev.kind !== 'chat') return false;
  if (msg.author !== prev.author) return false;
  if (dayKey(msg.created_at) !== dayKey(prev.created_at)) return false;
  const dt = new Date(msg.created_at).getTime() - new Date(prev.created_at).getTime();
  return dt >= 0 && dt <= 5 * 60 * 1000;
}

export function renderStageEmpty() {
  $('curRoomName').textContent = '—';
  $('curRoomTopic').textContent = '';
  $('stageControls').hidden = true;
  $('composerWrap').hidden = true;
  $('timelineCol').innerHTML = `
    <div class="empty-state">
      <h2>${english ? 'Welcome to Piin' : '欢迎来到 Piin'}</h2>
      <p>${caps().create
        ? (english ? 'Choose a room or create a project with +.' : '选择房间，或点「+」创建项目。')
        : (english ? 'Ask an admin for room access.' : '请联系管理员开通房间权限。')}</p>
    </div>
  `;
}

export function renderStageHeader() {
  const d = state.roomDetail;
  if (!d) return;
  $('curRoomName').title = d.name;
  const sp = splitRoom(d.name);
  if (sp) {
    const left = d.project || (sp.project === DEFAULT_PROJECT_SLUG ? DEFAULT_PROJECT_NAME : sp.project);
    $('curRoomHash').hidden = true;
    $('curRoomName').innerHTML = `<span class="room-crumb-proj">${esc(left)}</span><span class="room-crumb-sep">/</span><span>${esc(sp.slug)}</span>`;
  } else {
    $('curRoomHash').hidden = false;
    $('curRoomName').textContent = d.name;
  }
  $('curRoomTopic').textContent = d.topic || '';
  $('curRoomTopic').hidden = !d.topic;
  renderHeaderBadges();
}

export function renderHeaderBadges() {
  if (!state.currentRoom) return;
  const room = state.rooms.find(r => r.name === state.currentRoom);
  const count = room ? (room.open_questions || 0) : state.openQuestions.filter(q => q.room === state.currentRoom).length;
  if (count > 0) {
    $('headerAskBtn').hidden = false;
    const label = english ? 'open' : '待处理';
    $('headerAskText').textContent = count;
    $('headerAskLabel').textContent = label;
    $('headerAskBtn').setAttribute('aria-label', english ? `${count} open questions` : `${count} 条待处理提问`);
  } else {
    $('headerAskBtn').hidden = true;
  }
}

export function renderTimelineFull(preserveScroll = false) {
  if ($('msgToolsPopover').matches(':popover-open')) $('msgToolsPopover').hidePopover();
  const anchor = preserveScroll ? captureScrollAnchor() : null;
  const filtered = activeMessagesList();
  const parts = [];

  if (state.filterKind === 'files' && state.hasMoreOlder) {
    parts.push(`<div class="filter-banner"><span>${english ? `Searching ${state.messages.length} loaded messages` : `仅筛选已加载的 ${state.messages.length} 条消息`}</span><button type="button" class="btn btn-sm" data-action="load-older">${english ? 'Load older messages' : '加载更早消息'}</button></div>`);
  } else if (state.filterKind === 'all' && state.hasMoreOlder) {
    parts.push(`<div class="load-older-wrap"><button type="button" class="btn btn-sm" data-action="load-older">${english ? 'Load older messages' : '加载更早消息'}</button></div>`);
  }

  if (filtered.length === 0) {
    seen.disconnect();
    const label = esc(formatRoomLabel(state.currentRoom, state.roomDetail?.project || ''));
    const emptyTitle = state.filterKind === 'ask_human'
      ? (english ? 'No questions' : `${label} 暂无提问记录`)
      : (state.filterKind === 'files' ? (english ? 'No attachments in these messages' : `${label} 当前已加载消息中无附件`) : `${label} ${english ? "No messages" : "暂无消息"}`);
    parts.push(`
      <div class="empty-state">
        <h2>${emptyTitle}</h2>
        <p>${state.filterKind === 'all' ? (state.roomDetail?.archived_at || !caps().post ? (english ? 'This room is read-only.' : '本房间只读。') : (english ? 'Post a message and use @ to notify someone.' : '写下你需要的帮助，用 @ 指定接收人。')) : `<button type="button" class="btn" data-action="clear-filter">${english ? 'Show all messages' : '显示全部消息'}</button>`}</p>
      </div>
    `);
    $('timelineCol').innerHTML = parts.join('');
    return;
  }

  let prev = null;
  for (const m of filtered) {
    if (!prev || dayKey(prev.created_at) !== dayKey(m.created_at)) {
      parts.push(`<div class="day-divider">${esc(dayLabel(m.created_at))}</div>`);
    }
    if (state.filterKind === 'all' && state.unreadDividerId && m.id === state.unreadDividerId) {
      const mCnt = state.unreadMentionCount || 0;
      const divCls = mCnt > 0 ? 'unread-divider has-mention' : 'unread-divider is-quiet';
      const divLabel = mCnt > 0
        ? (english ? `New messages · ${mCnt} mention${mCnt === 1 ? '' : 's'}` : `新消息 · ${mCnt} 条提及你`)
        : (english ? 'New messages' : '新消息');
      parts.push(`<div class="${divCls}">${divLabel}</div>`);
    }
    parts.push(renderMessageHTML(m, prev, false));
    prev = m;
  }

  $('timelineCol').innerHTML = parts.join('');
  observeMentions();
  hydrateImages($('timelineCol'));
  if (preserveScroll) restoreScrollAnchor(anchor);
}

// D3 FIX: Keyed DOM patch for message_updated / resolved without rebuilding the entire timeline!
export function patchMessageNode(msg) {
  if (!msg || msg.room !== state.currentRoom || state.editingMsgId === msg.id) return;
  const oldEl = $('timelineCol').querySelector(`[data-msg-id="${msg.id}"]`);
  if (!oldEl) return;
  const list = activeMessagesList();
  const idx = list.findIndex(x => x.id === msg.id);
  if (idx < 0) {
    oldEl.remove();
    return;
  }
  if (freshMentions.has(msg.id) && !messageMentionsMe(msg)) {
    freshMentions.delete(msg.id);
  }
  const prev = idx > 0 ? list[idx - 1] : null;
  const tpl = document.createElement('template');
  tpl.innerHTML = renderMessageHTML(msg, prev, false).trim();
  const nextEl = tpl.content.firstElementChild;
  const oldDetails = oldEl.querySelector('.resolved-details');
  const nextDetails = nextEl.querySelector('.resolved-details');
  if (oldDetails?.open && nextDetails) nextDetails.open = true;
  seen.unobserve(oldEl);
  oldEl.replaceWith(nextEl);
  if (nextEl.classList.contains('new-mention')) seen.observe(nextEl);
  hydrateImages(nextEl);
}

export function removeMessageNode(id) {
  if (state.editingMsgId === id) {
    state.editingMsgId = 0;
    state.editingDraftText = '';
    state.editingDraftKind = '';
  }
  // If no inline edit is open, re-render with scroll anchor so grouping & dividers stay 100% consistent.
  if (!state.editingMsgId) {
    renderTimelineFull(true);
    return;
  }
  const el = $('timelineCol').querySelector(`[data-msg-id="${id}"]`);
  if (!el) return;
  const nextSibling = el.nextElementSibling;
  el.remove();
  // If the deleted message was a group head, un-group its immediate next sibling so attribution is never skewed.
  if (nextSibling && nextSibling.matches('[data-msg-id].grouped')) {
    const nextId = Number(nextSibling.dataset.msgId);
    const nextMsg = activeMessagesList().find(m => m.id === nextId);
    if (nextMsg) patchMessageNode(nextMsg);
  }
}

export function ingestLiveMessage(msg, shouldAnimate = true) {
  if (!msg || msg.room !== state.currentRoom || state.roomLoading) return;
  if (state.messages.some(m => m.id === msg.id)) {
    updateMessageInStore(msg);
    patchMessageNode(msg);
    return;
  }
  const atBottom = isNearBottom();
  const prevVisibleList = activeMessagesList();
  const prevVisible = prevVisibleList[prevVisibleList.length - 1] || null;
  appendMessageToCurrentTimeline(msg);
  const isMention = messageMentionsMe(msg);
  if (isMention) freshMentions.add(msg.id);

  if (matchesFilter(msg)) {
    const col = $('timelineCol');
    if (col.querySelector('.empty-state')) {
      renderTimelineFull(false);
    } else {
      if (!prevVisible || dayKey(prevVisible.created_at) !== dayKey(msg.created_at)) {
        col.insertAdjacentHTML('beforeend', `<div class="day-divider">${esc(dayLabel(msg.created_at))}</div>`);
      }
      col.insertAdjacentHTML('beforeend', renderMessageHTML(msg, prevVisible, shouldAnimate));
      const newEl = col.querySelector(`[data-msg-id="${msg.id}"]`);
      if (newEl.classList.contains('new-mention')) seen.observe(newEl);
      hydrateImages(newEl);
    }
  }

  const isMine = state.me && msg.author === state.me.name;
  if (isMine || (atBottom && state.filterKind === 'all')) {
    scrollToBottom(shouldAnimate);
    if (!isMine && !document.hidden) hooks.scheduleMarkRead?.();
  } else {
    state.unseenBelow++;
    if (isMention) state.unseenMentionsBelow++;
    const pill = $('newMsgPill');
    const um = state.unseenMentionsBelow;
    const ut = state.unseenBelow;
    if (um > 0) {
      $('newMsgPillText').textContent = um === ut
        ? (english ? `@${um} mention${um === 1 ? '' : 's'}` : `@${um} 条提及你`)
        : (english ? `@${um} mention${um === 1 ? '' : 's'} · ${ut} new` : `@${um} 条提及 · 共 ${ut} 条新消息`);
      pill.classList.add('has-mention');
    } else {
      $('newMsgPillText').textContent = english ? `${ut} new message${ut === 1 ? '' : 's'}` : `${ut} 条新消息`;
      pill.classList.remove('has-mention');
    }
    pill.hidden = false;
  }
}

function renderImage(a) {
  return `<button type="button" class="att-img-btn" data-action="open-img" data-file-id="${esc(a.id)}" data-filename="${esc(a.filename)}" aria-label="${english ? 'Preview' : '预览图片'} ${esc(a.filename)}">
    <span class="att-img-frame" data-img-state="loading">
      <img data-auth-img="${esc(a.id)}" alt="${esc(a.filename)}" />
      <span class="att-img-placeholder" aria-hidden="true">${icon('image', 'i-lg')}<span class="att-img-state-label"></span></span>
    </span>
    <span class="att-img-cap">${esc(a.filename)} · ${formatSize(a.size_bytes)}</span>
  </button>`;
}

function downloadButton(a) {
  const label = english ? 'Download' : '下载';
  return `<button type="button" class="btn btn-sm att-download" data-action="download-file" data-file-id="${esc(a.id)}" data-filename="${esc(a.filename)}"
    aria-label="${label} ${esc(a.filename)}" title="${label} ${esc(a.filename)}">${icon('download')}<span>${label}</span></button>`;
}

function renderFileRow(a) {
  const name = esc(a.filename);
  const dot = a.filename.lastIndexOf('.');
  const filename = dot > 0
    ? `<span>${esc(a.filename.slice(0, dot))}</span><span>${esc(a.filename.slice(dot))}</span>` : `<span>${name}</span>`;
  const preview = !a.expired && (a.is_image || canPreviewText(a));
  const thumb = !a.expired && a.is_image
    ? `<span class="file-thumb-box" data-img-state="loading"><img class="file-thumb" data-auth-img="${esc(a.id)}" alt="">${icon('image')}</span>`
    : `<span class="file-thumb-box">${icon('file', 'i-lg')}</span>`;
  const size = a.expired ? (english ? 'Expired' : '附件已过期') : formatSize(a.size_bytes);
  const label = english ? 'Preview' : '预览';
  const info = `${thumb}<span class="att-info">
    <span class="att-chip-name">${filename}</span>
    <span class="att-chip-size">${size}${preview ? `<span class="att-preview">${icon('eye', 'i-sm')}<span>${label}</span></span>` : ''}</span>
  </span>`;
  return `<div class="att-chip${a.expired ? ' att-expired' : ''}">
    ${preview
      ? `<button type="button" class="att-detail" title="${name}" aria-label="${label} ${name}" aria-haspopup="dialog"
          data-action="${a.is_image ? 'open-img' : 'preview-file'}" data-file-id="${esc(a.id)}" data-filename="${name}">${info}</button>`
      : `<div class="att-detail" title="${name}">${info}</div>`}
    ${a.expired ? '' : downloadButton(a)}
  </div>`;
}

function renderAttachments(files, placed, messageId, editing) {
  const remaining = files.filter(file => !placed.has(file.id));
  const available = editing ? [] : files.filter(file => !file.expired);
  const list = remaining.some(file => !file.is_image || file.expired);
  const count = available.length;
  const pick = count > 1 ? `<button type="button" class="btn btn-sm pick-files" data-action="select-files" data-id="${messageId}" aria-haspopup="dialog">
    ${icon('download')}${english ? 'Batch download' : '批量下载'}${list ? '' : ' · ' + count}
  </button>` : '';
  if (list) {
    const header = pick ? `<div class="att-toolbar">
      <span>${icon('clip')}${english ? `${count} files` : `${count} 个附件`}</span>${pick}
    </div>` : '';
    return `<div class="att-grid att-list">${header}${remaining.map(renderFileRow).join('')}</div>`;
  }
  // Standalone images keep their full previews. Never repeat images placed in the body.
  const gallery = remaining.length ? `<div class="att-gallery">${remaining.map(renderImage).join('')}</div>` : '';
  const action = count === 1 ? downloadButton(available[0]) : pick;
  return gallery || action ? `<div class="att-grid">${gallery}${action}</div>` : '';
}

export function renderMessageHTML(m, prev, animate) {
  const resolved = Boolean(m.resolved_at);
  const isEditing = state.editingMsgId === m.id;
  const grouped = !isEditing && shouldGroup(m, prev);
  const cls = [
    'msg-row',
    `kind-${m.kind}`,
    grouped ? 'grouped' : '',
    resolved ? 'resolved' : '',
    messageMentionsMe(m) ? 'mentions-me' : '',
    freshMentions.has(m.id) && messageMentionsMe(m) ? 'new-mention' : '',
    animate ? 'live-in' : ''
  ].filter(Boolean).join(' ');

  const c = caps();
  const canPost = c.post && !state.roomDetail?.archived_at;
  const canModerate = c.admin || (state.me && m.author === state.me.name && canPost);

  // Pill diet: only stateful ask_human badge; no repetitive role or decision pills!
  let badge = '';
  if (m.kind === 'ask_human') {
    badge = resolved
      ? `<span class="pill">${icon('check-circle', 'i-sm')}<span>${english ? 'Resolved · ' : '已解决 · '}${esc(m.resolved_by)}</span></span>`
      : `<span class="pill pill-ask">${icon('ask', 'i-sm')}<span>${english ? 'Needs your input' : '需要你决定'}</span></span>`;
  }

  const files = m.attachments || [];
  const placed = new Set();
  const options = files.length ? getRoomMarkdownOpts({
    inlineImage(index) {
      const file = files[index];
      if (!file?.is_image || file.expired || placed.has(file.id)) return '';
      placed.add(file.id);
      return renderImage(file);
    }
  }) : getRoomMarkdownOpts();

  const editedHTML = m.edited_at
    ? `<span class="msg-edited" title="${esc(formatFullTime(m.edited_at))}">${english ? '(edited)' : '(已编辑)'}</span>`
    : '';

  let bodyHTML = '';
  if (isEditing) {
    const draftBody = state.editingDraftText;
    const draftKind = state.editingDraftKind || m.kind;
    const isMine = Boolean(state.me && m.author === state.me.name);
    const canEditKind = c.admin || (isMine && c.post && !(m.kind === 'ask_human' && resolved));
    const kindSel = canEditKind ? `
      <select id="inlineEditKind" class="input" aria-label="${english ? 'Message type' : '消息类型'}">
        <option value="chat" ${draftKind === 'chat' ? 'selected' : ''}>${english ? 'Message' : '普通消息'}</option>
        <option value="ask_human" ${draftKind === 'ask_human' ? 'selected' : ''}>${english ? 'Question' : '提交问题'}</option>
      </select>
    ` : '<span></span>';
    bodyHTML = `
      <div class="msg-edit-box">
        <textarea id="inlineEditTa" class="input" rows="3" aria-label="${english ? 'Edit message' : '编辑消息内容'}">${esc(draftBody)}</textarea>
        <div class="msg-edit-foot">
          ${kindSel}
          <div class="inline-row">
            <button type="button" class="btn btn-sm" data-action="cancel-edit">${english ? 'Cancel' : '取消'}</button>
            <button type="button" class="btn btn-sm btn-primary" data-action="save-edit" data-id="${m.id}" aria-keyshortcuts="Control+Enter Meta+Enter" title="Ctrl / ⌘ + Enter">${english ? 'Save' : '保存'}</button>
          </div>
        </div>
      </div>
    `;
  } else if (m.kind === 'ask_human' && resolved && m.body) {
    bodyHTML = `<details class="resolved-details"><summary>${esc(stripMd(m.body).slice(0, 120))}</summary><div class="md resolved-preview">${renderMarkdown(m.body, options)}</div></details>`;
  } else if (m.body) {
    bodyHTML = `<div class="md">${renderMarkdown(m.body, options)}</div>`;
  }

  const attHTML = files.length ? renderAttachments(files, placed, m.id, isEditing) : '';

  // Follow-up is a regular reply. Only the primary action resolves the question.
  const actionsHTML = (!isEditing && canPost && m.kind === 'ask_human')
    ? (resolved
        ? `<div class="msg-actions"><button type="button" class="btn btn-sm btn-ghost" data-action="reopen" data-id="${m.id}">${english ? 'Reopen' : '重新打开'}</button></div>`
        : `<div class="msg-actions">
             <button type="button" class="btn btn-sm btn-primary" data-action="reply-resolve" data-id="${m.id}">${icon('reply', 'i-sm')}<span>${english ? 'Reply and resolve' : '回复并解决'}</span></button>
             <button type="button" class="btn btn-sm" data-action="reply-msg" data-id="${m.id}">${english ? 'Follow up' : '继续追问'}</button>
             <button type="button" class="icon-btn ask-more-btn" data-action="ask-more" data-id="${m.id}" data-author="${esc(m.author)}" aria-label="${english ? 'More question actions' : '更多提问操作'}" title="${english ? 'More question actions' : '更多提问操作'}">${icon('dots', 'i-sm')}</button>
           </div>`)
    : '';

  const replyLabel = (english ? 'Reply to ' : '回复 ') + (m.author === state.me?.name ? '' : '@' + m.author + ' ') + '#' + m.id;
  const tools = isEditing ? '' : `
    <div class="msg-shortcuts">
      ${canPost ? `<button type="button" class="icon-btn msg-tools" data-action="reply-msg" data-id="${m.id}"
        aria-label="${esc(replyLabel)}" title="${esc(replyLabel)}">${icon('reply')}</button>` : ''}
      <button type="button" class="icon-btn msg-tools" data-tools-for="${m.id}" popovertarget="msgToolsPopover"
        aria-label="${english ? 'Message actions' : '消息操作'} #${m.id}" data-moderate="${canModerate ? 'yes' : 'no'}">
        ${icon('dots', 'i-sm')}
      </button>
    </div>`;

  if (grouped) {
    return `
      <article class="${cls}" data-msg-id="${m.id}">
        <div class="msg-grid">
          <div class="msg-gutter"><time class="gutter-time" datetime="${esc(m.created_at)}" title="${esc(formatFullTime(m.created_at))}">${formatTime(m.created_at)}</time></div>
          <div>
            ${bodyHTML}
            ${editedHTML}
            ${attHTML}
          </div>
          ${tools}
        </div>
      </article>
    `;
  }

  return `
    <article class="${cls}" data-msg-id="${m.id}">
      <div class="msg-grid">
        <div class="msg-gutter">
          <button type="button" class="avatar-btn" data-action="mention-author" data-author="${esc(m.author)}" ${canPost ? '' : 'disabled'}
                  aria-label="${canPost ? (english ? 'Mention ' : '提及 ') : ''}@${esc(m.author)}" title="@${esc(m.author)}">
            ${renderAvatarHTML(m.author, m.author_role || '')}
          </button>
        </div>
        <div>
          <div class="msg-head">
            <div class="msg-author-row">
              <span class="msg-author">${esc(m.author)}</span>
              ${badge}
              <time class="msg-time" datetime="${esc(m.created_at)}" title="${esc(formatFullTime(m.created_at))}">${formatTime(m.created_at)}</time>
              <button type="button" class="msg-id-btn" data-action="${canPost ? 'ref-msg' : 'copy-link'}" data-id="${m.id}" title="${canPost ? (english ? 'Quote message' : '引用消息') : (english ? 'Copy link' : '复制消息链接')} #${m.id}">#${m.id}</button>
              ${editedHTML}
            </div>
            ${tools}
          </div>
          ${bodyHTML}
          ${attHTML}
          ${actionsHTML}
        </div>
      </div>
    </article>
  `;
}

// Normal paging adds one page. A reference follows the room's cursor back
// to its target, then renders the contiguous history once.
export async function loadOlderMessages(targetId = 0) {
  if (!state.currentRoom || !state.messages.length) return;
  const seq = state.navSeq;
  const path = roomApi(state.currentRoom, '/messages');
  const first = state.messages[0].id;
  let before = first;
  const pages = [];
  const limit = targetId ? 200 : 50;
  try {
    // A missing or cross-room reference must not download a room's full history.
    if (targetId && first - targetId > limit) {
      const match = await api(`${path}?since_id=${targetId - 1}&limit=1&advance=false`);
      if (seq !== state.navSeq || match.messages?.[0]?.id !== targetId) return;
    }
    let more;
    do {
      const data = await api(`${path}?before_id=${before}&limit=${limit}&advance=false`);
      if (seq !== state.navSeq || state.messages[0]?.id !== first) return;
      const older = data.messages || [];
      if (!older.length || older[0].id >= before) {
        more = false;
        break;
      }
      pages.push(older);
      before = older[0].id;
      more = Boolean(data.has_more);
    } while (targetId && more && before > targetId);
    const tl = $('timeline');
    const bottom = tl.scrollHeight - tl.scrollTop;
    state.messages = pages.reverse().flat().concat(state.messages);
    state.hasMoreOlder = more;
    renderTimelineFull(false);
    tl.scrollTop = tl.scrollHeight - bottom;
  } catch (err) {
    if (seq === state.navSeq) toast((english ? 'Could not load messages. ' : '消息加载失败。') + err.message);
  }
}

function editingMessage() {
  return state.editingMsgId && activeMessagesList().find(m => m.id === state.editingMsgId);
}

export function hasMessageChanges() {
  const m = editingMessage();
  return Boolean(m && (state.editingDraftText !== (m.body || '') || state.editingDraftKind !== m.kind));
}

export async function leaveMessageEdit() {
  const msg = editingMessage();
  if (hasMessageChanges()) {
    const ok = await confirmDialog({
      title: english ? 'Discard message edits?' : '放弃消息修改？',
      body: english ? `Your changes to #${msg.id} have not been saved.` : `消息 #${msg.id} 的修改还没有保存。`,
      cancelText: english ? 'Keep editing' : '继续编辑',
      confirmText: english ? 'Discard changes' : '放弃修改',
      danger: true
    });
    if (!ok) { $('inlineEditTa')?.focus(); return false; }
  }
  state.editingMsgId = 0;
  state.editingDraftText = '';
  state.editingDraftKind = '';
  if (msg) patchMessageNode(msg);
  return true;
}

async function saveInlineEdit(id) {
  const ta = $('inlineEditTa');
  if (!ta || ta.readOnly || state.editingMsgId !== id) return;
  const body = ta.value.trim();
  const kindSel = $('inlineEditKind');
  const payload = { body };
  if (kindSel) payload.kind = kindSel.value;
  const orig = activeMessagesList().find(m => m.id === id) || state.messages.find(m => m.id === id);
  const prev = orig ? { ...orig } : null;
  const draftText = ta.value;
  const draftKind = kindSel ? kindSel.value : (orig?.kind || 'chat');

  if (prev) {
    state.editingMsgId = 0;
    state.editingDraftText = '';
    state.editingDraftKind = '';
    const optimistic = { ...prev, body, kind: payload.kind || prev.kind, edited_at: new Date().toISOString() };
    updateMessageInStore(optimistic);
    patchMessageNode(optimistic);
  } else {
    ta.readOnly = true;
    ta.closest('.msg-edit-box')?.querySelectorAll('select, button').forEach(btn => { btn.disabled = true; });
  }
  try {
    const updated = await api(`/api/messages/${id}`, { method: 'PATCH', json: payload });
    updateMessageInStore(updated);
    patchMessageNode(updated);
    toast(english ? 'Message updated' : '消息已更新');
  } catch (err) {
    if (prev) {
      updateMessageInStore(prev);
      if (state.currentRoom === prev.room && !state.editingMsgId) {
        state.editingMsgId = id;
        state.editingDraftText = draftText;
        state.editingDraftKind = draftKind;
        const list = activeMessagesList();
        const idx = list.findIndex(x => x.id === id);
        const el = $('timelineCol').querySelector(`[data-msg-id="${id}"]`);
        if (el && idx >= 0) {
          const tpl = document.createElement('template');
          tpl.innerHTML = renderMessageHTML(prev, idx > 0 ? list[idx - 1] : null, false).trim();
          const row = tpl.content.firstElementChild;
          el.replaceWith(row);
          hydrateImages(row);
          $('inlineEditTa')?.focus();
        }
      } else {
        patchMessageNode(prev);
      }
    } else {
      ta.readOnly = false;
      ta.closest('.msg-edit-box')?.querySelectorAll('select, button').forEach(btn => { btn.disabled = false; });
    }
    toast((english ? 'Could not save. ' : '保存失败，') + err.message);
  }
}

export async function applyFilter(kind) {
  if (kind === state.filterKind) return true;
  if (state.editingMsgId && !(await leaveMessageEdit())) return false;
  const seq = state.navSeq;
  state.filterKind = kind;
  document.querySelectorAll('#filterPopover [data-filter]').forEach(b => {
    b.setAttribute('aria-checked', String(b.dataset.filter === kind));
  });
  $('filterBtn').setAttribute('aria-pressed', String(kind !== 'all'));
  if (kind === 'ask_human' && state.currentRoom) {
    $('timeline').setAttribute('aria-busy', 'true');
    try {
      const data = await api(`${roomApi(state.currentRoom, '/messages')}?latest=1&kind=ask_human&limit=200&advance=false`);
      if (seq !== state.navSeq || state.filterKind !== kind) return false;
      state.askMessages = data.messages || [];
    } catch (err) {
      if (seq !== state.navSeq || state.filterKind !== kind) return false;
      toast((english ? 'Could not load questions. ' : '加载提问记录失败，') + err.message);
      state.askMessages = null;
    } finally {
      if (seq === state.navSeq && !state.roomLoading) $('timeline').setAttribute('aria-busy', 'false');
    }
  } else {
    state.askMessages = null;
  }
  renderTimelineFull(false);
  scrollToBottom(false);
  if (kind === 'all') hooks.scheduleMarkRead?.();
  return true;
}

function wireTimeline() {
  $('timeline').addEventListener('scroll', () => {
    hideRefPreview();
    if (state.filterKind === 'all' && isNearBottom() &&
        (state.unseenBelow > 0 || state.rooms.some(r => r.name === state.currentRoom && r.unread_count))) {
      state.unseenBelow = 0;
      state.unseenMentionsBelow = 0;
      $('newMsgPill').hidden = true;
      $('newMsgPill').classList.remove('has-mention');
      hooks.scheduleMarkRead?.();
    }
  });
  $('newMsgPill').addEventListener('click', () => {
    if (state.filterKind !== 'all') return applyFilter('all');
    scrollToBottom(true);
    hooks.scheduleMarkRead?.();
  });

  // Filter popover
  $('filterPopover').addEventListener('click', (e) => {
    const btn = e.target.closest('[data-filter]');
    if (!btn) return;
    $('filterPopover').hidePopover();
    applyFilter(btn.dataset.filter);
  });

  // Header "N 待处理" jump button
  $('headerAskBtn').addEventListener('click', () => {
    const asks = state.openQuestions.filter(q => q.room === state.currentRoom);
    if (asks.length > 0) {
      hooks.jumpToMessage?.(state.currentRoom, asks[asks.length - 1].id);
    } else {
      const inRoom = state.messages.find(m => m.kind === 'ask_human' && !m.resolved_at);
      if (inRoom) hooks.jumpToMessage?.(state.currentRoom, inRoom.id);
    }
  });

  // Track inline edit draft & shortcuts
  $('timelineCol').addEventListener('input', (e) => {
    if (e.target.id === 'inlineEditTa') state.editingDraftText = e.target.value;
    if (e.target.id === 'inlineEditKind') state.editingDraftKind = e.target.value;
  });
  $('timelineCol').addEventListener('keydown', (e) => {
    if (e.target.id !== 'inlineEditTa' || e.isComposing) return;
    if (e.key === 'Escape') {
      e.preventDefault();
      e.stopPropagation();
      leaveMessageEdit();
      return;
    }
    if (e.key === 'Enter' && (e.ctrlKey || e.metaKey)) {
      e.preventDefault();
      if (state.editingMsgId) saveInlineEdit(state.editingMsgId);
    }
  });

  // Ask overflow popover actions
  $('askMorePopover').addEventListener('click', async (e) => {
    const btn = e.target.closest('[data-ask-act]');
    if (!btn || !state.askMenuTarget) return;
    const { id, author } = state.askMenuTarget;
    $('askMorePopover').hidePopover();
    if (btn.dataset.askAct === 'delegate') {
      const ok = await confirmDialog({
        title: english ? `Let the agents decide #${id}?` : `将 #${id} 交给助手决定？`,
        body: english ? `Notify @${author} and mark this question resolved.` : `将通知 @${author} 自行决定，并把问题标记为已解决。`,
        confirmText: english ? 'Delegate and resolve' : '交给助手并解决'
      });
      if (!ok) return;
      try {
        const msg = await api(roomApi(state.currentRoom, '/messages'), {
          method: 'POST',
          json: {
            body: english ? `@${author} #${id} Please decide together and update the whiteboard.` : `@${author} #${id} 请你们商量决定，并把结论写到白板上。`,
            kind: 'chat',
            resolves_id: id
          }
        });
        ingestLiveMessage(msg, true);
        const orig = state.messages.find(m => m.id === id);
        if (orig) {
          const updated = { ...orig, resolved_by: state.me?.name || 'owner', resolved_at: new Date().toISOString() };
          updateMessageInStore(updated);
          patchMessageNode(updated);
        }
        toast(english ? 'Delegated and resolved' : '已交给助手决定，并标记为已解决');
      } catch (err) {
        toast(err.message);
      }
    } else if (btn.dataset.askAct === 'resolve-only') {
      const orig = state.messages.find(m => m.id === id) || state.askMessages?.find(m => m.id === id);
      const prev = orig ? { ...orig } : null;
      if (prev) {
        const optimistic = { ...prev, resolved_by: state.me?.name || 'owner', resolved_at: new Date().toISOString() };
        updateMessageInStore(optimistic);
        patchMessageNode(optimistic);
      }
      try {
        const updated = await api(`/api/messages/${id}/resolve`, { method: 'POST', json: {} });
        updateMessageInStore(updated);
        patchMessageNode(updated);
        toast(english ? 'Question resolved' : '已解决该问题');
      } catch (err) {
        if (prev) { updateMessageInStore(prev); patchMessageNode(prev); }
        toast(err.message);
      }
    } else if (btn.dataset.askAct === 'to-chat') {
      const orig = state.messages.find(m => m.id === id) || state.askMessages?.find(m => m.id === id);
      const prev = orig ? { ...orig } : null;
      if (prev) {
        const optimistic = { ...prev, kind: 'chat', resolved_by: '', resolved_at: '' };
        updateMessageInStore(optimistic);
        patchMessageNode(optimistic);
      }
      try {
        const updated = await api(`/api/messages/${id}`, { method: 'PATCH', json: { kind: 'chat' } });
        updateMessageInStore(updated);
        patchMessageNode(updated);
        toast(english ? 'Converted to a message' : '已转为普通消息');
      } catch (err) {
        if (prev) { updateMessageInStore(prev); patchMessageNode(prev); }
        toast(err.message);
      }
    }
  });

  // Clean data-action map for timeline clicks!
  const actions = {
    'clear-filter': () => applyFilter('all'),
    'load-older': () => loadOlderMessages(),
    'copy-code': async (btn) => {
      const code = btn.parentElement.querySelector('code')?.textContent || '';
      toast(await copyText(code) ? (english ? 'Code copied' : '已复制代码') : (english ? 'Copy failed' : '复制失败'));
    },
    'copy-text': async (btn) => {
      const msg = activeMessagesList().find(m => m.id === Number(btn.dataset.id));
      if (!msg?.body) return;
      toast(await copyText(msg.body) ? (english ? 'Message copied' : '已复制消息原文') : (english ? 'Copy failed' : '复制失败'));
    },
    'copy-link': async (btn) => {
      const url = `${location.origin}${location.pathname}#room/${state.currentRoom}/${btn.dataset.id}`;
      if (await copyText(url)) toast(english ? `Copied link to #${btn.dataset.id}` : `已复制 #${btn.dataset.id} 链接`);
      else toast(english ? 'Copy failed' : '复制失败');
    },
    'ref-msg': (btn) => {
      const id = Number(btn.dataset.id);
      if (id) hooks.insertMsgRef?.(id);
    },
    'jump-room': async (btn) => {
      hideRefPreview();
      const target = btn.dataset.room;
      if (target) await hooks.selectRoom?.(target);
    },
    'jump-ref': async (btn) => {
      hideRefPreview();
      const id = Number(btn.dataset.refId);
      if (!id || !state.currentRoom) return;
      const found = await hooks.jumpToMessage?.(state.currentRoom, id);
      if (found === false) toast(english ? `Message #${id} is unavailable here` : `当前房间找不到消息 #${id}`);
    },
    'mention-author': (btn) => {
      if (suppressNextAvatarClick) {
        suppressNextAvatarClick = false;
        return;
      }
      if (btn.dataset.author) hooks.insertMention?.(btn.dataset.author);
    },
    'edit-msg': async (btn) => {
      const id = Number(btn.dataset.id);
      if (state.editingMsgId && !(await leaveMessageEdit())) return;
      const list = activeMessagesList();
      const target = list.find(m => m.id === id) || state.messages.find(m => m.id === id);
      if (!target) return;
      state.editingMsgId = id;
      state.editingDraftText = target.body || '';
      state.editingDraftKind = target.kind || 'chat';
      const el = $('timelineCol').querySelector(`[data-msg-id="${id}"]`);
      if (el) {
        const idx = list.findIndex(x => x.id === id);
        const tpl = document.createElement('template');
        tpl.innerHTML = renderMessageHTML(target, idx > 0 ? list[idx - 1] : null, false).trim();
        const row = tpl.content.firstElementChild;
        el.replaceWith(row);
        hydrateImages(row);
      }
      const ta = $('inlineEditTa');
      if (ta) {
        ta.focus();
        ta.setSelectionRange(ta.value.length, ta.value.length);
      }
    },
    'cancel-edit': leaveMessageEdit,
    'save-edit': (btn) => saveInlineEdit(Number(btn.dataset.id)),
    'del-msg': async (btn) => {
      const id = Number(btn.dataset.id);
      const ok = await confirmDialog({
        title: english ? `Delete message #${id}?` : `删除消息 #${id}？`,
        body: english ? 'This message cannot be recovered.' : '删除后无法恢复。',
        confirmText: english ? 'Delete message' : '删除消息',
        danger: true
      });
      if (!ok) return;
      try {
        await api(`/api/messages/${id}`, { method: 'DELETE' });
        removeMessageFromState(id, state.currentRoom);
        removeMessageNode(id);
        toast(english ? `Message #${id} deleted` : `已删除消息 #${id}`);
      } catch (err) {
        toast((english ? 'Could not delete the message. ' : '删除消息失败。') + err.message);
      }
    },
    'select-files': (btn) => hooks.openFilePicker(Number(btn.dataset.id)),
    'open-img': (btn) => openLightbox(btn.dataset.fileId, btn.dataset.filename),
    'preview-file': (btn) => openTextPreview(btn.dataset.fileId, btn.dataset.filename),
    'download-file': async (btn) => {
      if (btn.hasAttribute('aria-busy')) return;
      btn.setAttribute('aria-busy', 'true');
      const glyph = btn.querySelector('use');
      glyph.setAttribute('href', '#i-spinner');
      try {
        const blob = await fetchRawBlob(btn.dataset.fileId);
        triggerDownloadBlob(blob, btn.dataset.filename);
      } catch (err) {
        toast(err.message);
      } finally {
        glyph.setAttribute('href', '#i-download');
        btn.removeAttribute('aria-busy');
      }
    },
    'reply-msg': (btn) => hooks.primeReply(Number(btn.dataset.id)),
    'reply-resolve': (btn) => hooks.primeReply(Number(btn.dataset.id), true),
    'ask-more': (btn) => {
      const targetId = Number(btn.dataset.id);
      const targetAuthor = btn.dataset.author;
      state.askMenuTarget = { id: targetId, author: targetAuthor };
      const pop = $('askMorePopover');
      const toChatBtn = pop.querySelector('[data-ask-act="to-chat"]');
      if (toChatBtn) {
        const c = caps();
        const canRetract = c.admin || (Boolean(state.me && targetAuthor === state.me.name) && c.post);
        toChatBtn.hidden = !canRetract;
      }
      if (!pop.matches(':popover-open')) pop.showPopover();
      positionOverlay(pop, btn);
    },
    'reopen': async (btn) => {
      const id = Number(btn.dataset.id);
      const orig = state.messages.find(m => m.id === id) || state.askMessages?.find(m => m.id === id);
      const prev = orig ? { ...orig } : null;
      if (prev) {
        const optimistic = { ...prev, resolved_by: '', resolved_at: '' };
        updateMessageInStore(optimistic);
        patchMessageNode(optimistic);
      }
      try {
        const updated = await api(`/api/messages/${id}/resolve`, { method: 'POST', json: { reopen: true } });
        updateMessageInStore(updated);
        patchMessageNode(updated);
        toast((english ? 'Reopened' : '已重新标记为待处理'));
      } catch (err) {
        if (prev) { updateMessageInStore(prev); patchMessageNode(prev); }
        toast(err.message);
      }
    }
  };

  const tools = $('msgToolsPopover');
  tools.addEventListener('click', e => {
    const button = e.target.closest('button[data-action]');
    if (!button || button.hidden) return;
    tools.hidePopover();
    actions[button.dataset.action](button);
  });
  // Keep the shared menu outside scrolled rows and dismiss it when the anchor moves.
  const dismissTools = () => {
    if (tools.matches(':popover-open')) tools.hidePopover();
  };
  $('timeline').addEventListener('scroll', dismissTools, { passive: true });
  $('timelineCol').addEventListener('click', e => {
    const trigger = e.target.closest('button[data-tools-for]');
    if (trigger) {
      const id = Number(trigger.dataset.toolsFor);
      const moderate = trigger.dataset.moderate === 'yes';
      const names = {
        'ref-msg': (english ? 'Quote #' : '引用 #') + id,
        'copy-text': english ? 'Copy message' : '复制原文',
        'copy-link': english ? 'Copy link' : '复制消息链接',
        'edit-msg': english ? 'Edit message' : '编辑消息',
        'del-msg': english ? 'Delete message' : '删除消息'
      };
      const icons = { 'ref-msg': 'hash', 'copy-text': 'copy', 'copy-link': 'link', 'edit-msg': 'edit', 'del-msg': 'trash' };
      const hasText = Boolean(activeMessagesList().find(m => m.id === id)?.body);
      for (const button of tools.querySelectorAll('button')) {
        const key = button.dataset.action;
        button.innerHTML = icon(icons[key], 'i-sm') + esc(names[key]);
        button.dataset.id = id;
        button.hidden = key === 'ref-msg' ? !caps().post || Boolean(state.roomDetail?.archived_at)
          : key === 'copy-text' ? !hasText
          : !moderate && (key === 'edit-msg' || key === 'del-msg');
      }
      requestAnimationFrame(() => {
        if (tools.matches(':popover-open')) positionOverlay(tools, trigger, { end: true });
      });
      return;
    }
    const copyCodeBtn = e.target.closest('[data-copy-code]');
    if (copyCodeBtn) { actions['copy-code'](copyCodeBtn); return; }
    const el = e.target.closest('[data-action]');
    if (!el) return;
    const fn = actions[el.dataset.action];
    if (fn) fn(el);
  });

  // Touch/mouse long-press on message author avatar inserts @author without double-firing click
  const cancelAvatarPress = () => {
    clearTimeout(avatarPressTimer);
    avatarPressTimer = null;
    avatarPressOrigin = null;
  };
  $('timelineCol').addEventListener('pointerdown', (e) => {
    const btn = e.target.closest('.avatar-btn[data-author]');
    if (!btn || e.button !== 0) return;
    cancelAvatarPress();
    avatarPressOrigin = { x: e.clientX, y: e.clientY };
    const author = btn.dataset.author;
    avatarPressTimer = setTimeout(() => {
      avatarPressTimer = null;
      suppressNextAvatarClick = true;
      setTimeout(() => { suppressNextAvatarClick = false; }, 450);
      hooks.insertMention?.(author);
    }, 420);
  });
  $('timelineCol').addEventListener('pointermove', (e) => {
    if (!avatarPressTimer || !avatarPressOrigin) return;
    if (Math.hypot(e.clientX - avatarPressOrigin.x, e.clientY - avatarPressOrigin.y) > 8) {
      cancelAvatarPress();
    }
  });
  $('timelineCol').addEventListener('pointerup', cancelAvatarPress);
  $('timelineCol').addEventListener('pointercancel', cancelAvatarPress);

  // Shared floating hover/focus preview for #id references (works across timeline & whiteboard)
  document.addEventListener('mouseover', (e) => {
    const refBtn = e.target.closest('button.msg-ref[data-ref-id]');
    if (refBtn && refBtn !== activeRefTarget) showRefPreview(refBtn);
  });
  document.addEventListener('mouseout', (e) => {
    if (!activeRefTarget) return;
    const refBtn = e.target.closest('button.msg-ref[data-ref-id]');
    if (refBtn && !refBtn.contains(e.relatedTarget)) hideRefPreview();
  });
  document.addEventListener('focusin', (e) => {
    const refBtn = e.target.closest('button.msg-ref[data-ref-id]');
    if (refBtn) showRefPreview(refBtn);
  });
  document.addEventListener('focusout', (e) => {
    if (activeRefTarget && e.target.closest('button.msg-ref[data-ref-id]')) hideRefPreview();
  });
}
