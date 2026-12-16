import { english } from './language.js';
// Left navigation rail (BoA-first project hierarchy, # main pinned first) and unified single-box Ctrl/Cmd+K switcher & search.

import {
  $, DEFAULT_PROJECT_SLUG, DEFAULT_PROJECT_NAME, state, caps,
  projectSlug, splitRoom, isMainRoom, formatRoomLabel, saveCollapsedGroups, totalOpenAsks, api, closeSheet
} from './state.js';
import { esc, icon, stripMd, formatTime, setHTMLIfChanged } from './markdown.js';
import { openNewProjectDialog, openNewSubroomDialog } from './dialogs.js';

let hooks = {};
let searchTimer = null;
let searchSeq = 0;

export function initNav(h) {
  hooks = h;
  wireNav();
}

function projectGroupKey(room, byName) {
  const sp = splitRoom(room.name);
  if (sp) return sp.project;
  const direct = (room.project || '').trim();
  if (direct) return projectSlug(direct);
  if (room.parent && byName.has(room.parent)) {
    const p = byName.get(room.parent);
    const psp = splitRoom(p.name);
    if (psp) return psp.project;
    if ((p.project || '').trim()) return projectSlug(p.project);
  }
  return '';
}

function projectDisplayLabel(slugKey, roomsInGroup) {
  if (!slugKey) return (english ? 'General' : '通用');
  if (slugKey === DEFAULT_PROJECT_SLUG) return DEFAULT_PROJECT_NAME;
  const mainRoom = roomsInGroup.find(r => isMainRoom(r.name) && (r.project || '').trim());
  if (mainRoom) return mainRoom.project.trim();
  const anyNamed = roomsInGroup.find(r => (r.project || '').trim());
  if (anyNamed) return anyNamed.project.trim();
  return slugKey;
}

export function renderProjectPresets() {
  const active = (state.rooms || []).filter(r => !r.archived_at);
  const byName = new Map(active.map(r => [r.name, r]));
  const projMap = new Map(); // slug -> display label
  for (const r of active) {
    const key = projectGroupKey(r, byName);
    if (!key) continue;
    if (!projMap.has(key)) projMap.set(key, []);
    projMap.get(key).push(r);
  }
  const projectEntries = Array.from(projMap.entries())
    .map(([slug, list]) => ({ slug, label: projectDisplayLabel(slug, list) }))
    .sort((a, b) => {
      if (a.slug === DEFAULT_PROJECT_SLUG) return -1;
      if (b.slug === DEFAULT_PROJECT_SLUG) return 1;
      return a.label.localeCompare(b.label);
    });

  const projSel = $('inviteProjectSelect');
  if (projSel && document.activeElement !== projSel) {
    const cur = projSel.value;
    const html = `<option value="">${english ? 'Choose rooms manually' : '手动填写房间范围'}</option>` +
      projectEntries.map(p => `<option value="${esc(p.slug)}">${esc(p.label)} (${esc(p.slug)}/*)</option>`).join('') + `<option value="*">${english ? 'All projects (*)' : '所有项目（*）'}</option>`;
    setHTMLIfChanged(projSel, html);
    if (cur) projSel.value = cur;
  }
}

export function renderNav() {
  const ovBtn = $('overviewBtn');
  if (ovBtn) {
    if (state.view === 'overview') ovBtn.setAttribute('aria-current', 'page');
    else ovBtn.removeAttribute('aria-current');
  }
  const askTotal = totalOpenAsks();
  const inboxBadge = $('inboxBadge');
  if (inboxBadge) {
    inboxBadge.hidden = askTotal === 0;
    inboxBadge.textContent = String(askTotal);
  }
  const unreadTotal = (state.rooms || []).reduce((s, r) => s + ((state.view === 'room' && r.name === state.currentRoom) ? 0 : (r.unread_count || 0)), 0);
  const unreadDot = $('inboxUnreadDot');
  if (unreadDot) {
    unreadDot.hidden = !(askTotal === 0 && unreadTotal > 0);
  }

  const activeRooms = (state.rooms || []).filter(r => !r.archived_at);
  const archivedRooms = (state.rooms || []).filter(r => Boolean(r.archived_at));
  const byName = new Map(activeRooms.map(r => [r.name, r]));

  const orderSectionRooms = (list, projSlugKey) => {
    const rank = (r) => {
      if (isMainRoom(r.name)) return 0;
      if (projSlugKey && r.name === projSlugKey) return 0;
      return 1;
    };
    const sorted = list.slice().sort((a, b) => {
      if (rank(a) !== rank(b)) return rank(a) - rank(b);
      return (b.last_message_id - a.last_message_id) || a.name.localeCompare(b.name);
    });
    const hasMain = sorted.some(r => rank(r) === 0);
    return sorted.map(room => ({ room, isSub: hasMain && rank(room) > 0 }));
  };

  const renderRoomItem = (r, projSlugKey = '', isSub = false, isArchived = false) => {
    const isCurrent = state.view === 'room' && r.name === state.currentRoom;
    const sp = splitRoom(r.name);
    let displaySlug = r.name;
    if (isArchived && sp) {
      displaySlug = `${r.project || sp.project}/${sp.slug}`;
    } else if (sp) {
      displaySlug = sp.slug;
    } else if (projSlugKey && r.name.startsWith(`${projSlugKey}-`) && r.name.length > projSlugKey.length + 1) {
      displaySlug = r.name.slice(projSlugKey.length + 1);
    }

    const badges = [];
    const srBits = [];
    if (r.read_only && !r.archived_at) {
      badges.push(`<span class="pill pill-xs">${english ? 'Read only' : '只读'}</span>`);
      srBits.push(english ? 'Read only' : '只读');
    }
    if (r.open_questions > 0) {
      badges.push(`<span class="pill pill-ask">${icon('ask', 'i-sm')}<span>${r.open_questions}</span></span>`);
      srBits.push(english ? `${r.open_questions} open` : `${r.open_questions} 个待处理`);
    }
    if (r.unread_count > 0 && !isCurrent) {
      badges.push(`<span class="pill pill-accent">${r.unread_count}</span>`);
      srBits.push(english ? `${r.unread_count} unread` : `${r.unread_count} 条未读`);
    }
    const labelTitle = formatRoomLabel(r.name, r.project || '');
    return `
      <button type="button" class="room-btn${isSub ? ' room-btn-sub' : ''}" data-room="${esc(r.name)}" ${isCurrent ? 'aria-current="page"' : ''} title="${esc(labelTitle)}${r.topic ? ' · ' + esc(r.topic) : ''}">
        <span class="room-left"><span class="room-hash" aria-hidden="true">#</span><span class="room-slug">${esc(displaySlug)}</span></span>
        ${badges.length ? `<span class="room-badges" aria-hidden="true">${badges.join('')}</span>` : ''}
        ${srBits.length ? `<span class="sr-only">${esc(srBits.join(english ? ', ' : '，'))}</span>` : ''}
      </button>
    `;
  };

  const wasArchivedOpen = Boolean($('roomsList')?.querySelector('.archived-drawer')?.open);
  const viewingArchived = archivedRooms.some(r => state.view === 'room' && r.name === state.currentRoom);

  let roomsHTML = '';
  if (activeRooms.length === 0 && archivedRooms.length === 0) {
    roomsHTML = `<div class="nav-empty">${english ? 'No projects yet.' : '暂无项目。'}</div>`;
  } else {
    if (activeRooms.length === 0) {
      roomsHTML = `<div class="nav-empty">${english ? 'No active rooms.' : '暂时没有活跃房间。'}</div>`;
    } else {
      const groups = new Map();
      for (const r of activeRooms) {
        const key = projectGroupKey(r, byName) || '';
        if (!groups.has(key)) groups.set(key, []);
        groups.get(key).push(r);
      }
      const keys = Array.from(groups.keys()).sort((a, b) => {
        if (a === DEFAULT_PROJECT_SLUG) return -1;
        if (b === DEFAULT_PROJECT_SLUG) return 1;
        if (!a) return 1;
        if (!b) return -1;
        return a.localeCompare(b);
      });
      const canCreate = caps().create;
      roomsHTML = keys.map(k => {
        const gKey = k || '__general__';
        const collapsed = state.collapsedGroups.has(gKey);
        const rawList = groups.get(k);
        const label = projectDisplayLabel(k, rawList);
        const ordered = orderSectionRooms(rawList, k);
        const list = ordered.map(x => x.room);
        const gAsks = list.reduce((s, x) => s + (x.open_questions || 0), 0);
        const gUnread = list.reduce((s, x) => s + ((state.view === 'room' && x.name === state.currentRoom) ? 0 : (x.unread_count || 0)), 0);
        const foldedBadges = collapsed ? `
          <span class="room-badges">
            ${gAsks > 0 ? `<span class="pill pill-ask">${gAsks}</span>` : ''}
            ${gUnread > 0 ? `<span class="pill pill-accent">${gUnread}</span>` : ''}
          </span>
        ` : '';
        const actions = (k && canCreate) ? `
          <span class="room-group-actions">
            <button type="button" class="icon-btn" data-new-subroom="${esc(k)}" data-new-subroom-label="${esc(label)}" aria-label="${english ? 'New room in ' + esc(label) : '在「' + esc(label) + '」中新建房间'}" title="${english ? 'New room' : '新建房间'}">
              <svg class="i i-sm" aria-hidden="true"><use href="#i-plus"/></svg>
            </button>
          </span>
        ` : '';
        return `
          <div class="room-group ${collapsed ? 'is-collapsed' : ''}">
            <div class="room-group-head">
              <button type="button" class="room-group-toggle" data-toggle-group="${esc(gKey)}" aria-expanded="${collapsed ? 'false' : 'true'}">
                <svg class="i i-sm chev" aria-hidden="true"><use href="#i-chevron"/></svg>
                <span class="room-group-label">${esc(label)}</span>
                ${foldedBadges}
              </button>
              ${actions}
            </div>
            <div class="room-group-list" ${collapsed ? 'hidden' : ''}>
              ${ordered.map(({ room, isSub }) => renderRoomItem(room, k, isSub, false)).join('')}
            </div>
          </div>
        `;
      }).join('');
    }
    if (archivedRooms.length > 0) {
      const archItems = archivedRooms
        .slice()
        .sort((a, b) => (b.archived_at || '').localeCompare(a.archived_at || '') || a.name.localeCompare(b.name))
        .map(r => renderRoomItem(r, '', false, true))
        .join('');
      roomsHTML += `
        <details class="archived-drawer" ${(wasArchivedOpen || viewingArchived) ? 'open' : ''}>
          <summary><svg class="i i-sm chev" aria-hidden="true"><use href="#i-chevron"/></svg><span>${english ? 'Archived · ' : '已归档 · '}${archivedRooms.length}</span></summary>
          <div class="room-group-list">${archItems}</div>
        </details>
      `;
    }
  }
  setHTMLIfChanged($('roomsList'), roomsHTML);
  renderProjectPresets();
}

// --- Unified Single-Box Quick Switcher & Cross-Room Search (Ctrl/Cmd+K) ---

export function openQuickSwitcher() {
  closeSheet(false);
  const dlg = $('quickSwitchDlg');
  if (!dlg) return;
  state.qsIdx = 0;
  state.qsSearchHits = [];
  state.qsSearchBusy = state.qsSearchFailed = false;
  $('qsInput').value = '';
  renderQuickSwitcher();
  if (!dlg.open) dlg.showModal();
  $('qsInput').focus();
}

function rankedRooms(q) {
  return state.rooms
    .filter(r => !q || r.name.includes(q) || (r.topic || '').toLowerCase().includes(q) || (r.project || '').toLowerCase().includes(q))
    .slice()
    .sort((a, b) => {
      if (Boolean(a.archived_at) !== Boolean(b.archived_at)) return a.archived_at ? 1 : -1;
      const score = (r) => (r.open_questions > 0 ? 4 : 0) + (r.unread_count > 0 ? 2 : 0) + (r.name === state.currentRoom ? -1 : 0);
      if (score(b) !== score(a)) return score(b) - score(a);
      return (b.last_message_id - a.last_message_id) || a.name.localeCompare(b.name);
    });
}

function canSearch(q) {
  return q.length >= 2 || /\p{Script=Han}/u.test(q);
}

function scheduleQuickSearch() {
  clearTimeout(searchTimer);
  const q = $('qsInput').value.trim();
  const seq = ++searchSeq;
  state.qsSearchHits = [];
  state.qsSearchFailed = false;
  if (!canSearch(q)) {
    state.qsSearchBusy = false;
    renderQuickSwitcher();
    return;
  }
  state.qsSearchBusy = true;
  renderQuickSwitcher();
  searchTimer = setTimeout(async () => {
    try {
      const data = await api(`/api/search?q=${encodeURIComponent(q)}&limit=12`);
      if (seq !== searchSeq) return;
      state.qsSearchHits = data.messages || [];
    } catch (_) {
      if (seq !== searchSeq) return;
      state.qsSearchFailed = true;
    } finally {
      if (seq === searchSeq) {
        state.qsSearchBusy = false;
        renderQuickSwitcher();
      }
    }
  }, 180);
}

export function renderQuickSwitcher() {
  const q = ($('qsInput')?.value || '').trim().toLowerCase();
  const items = [];
  for (const r of rankedRooms(q)) {
    items.push({ type: 'room', room: r });
  }
  if (canSearch(q)) {
    for (const m of state.qsSearchHits.slice(0, 8)) {
      items.push({ type: 'msg', msg: m });
    }
  }
  if (state.qsIdx >= items.length) state.qsIdx = 0;

  let html = '';
  const failure = english ? 'Message search failed. Try again.' : '消息搜索失败，请重试。';
  if (!items.length && state.qsSearchFailed) {
    html = `<div class="qs-empty" role="status">${failure}</div>`;
  } else if (items.length === 0) {
    const emptyText = state.qsSearchBusy
      ? (english ? 'Searching messages…' : '正在搜索历史消息…')
      : (canSearch(q) ? (english ? 'No matching rooms or messages' : '没有匹配的房间或消息') : (english ? 'No rooms yet' : '暂无房间'));
    html = `<div class="qs-empty">${emptyText}</div>`;
  } else {
    let addedMsgHeader = false;
    html = items.map((it, i) => {
      if (it.type === 'room') {
        const r = it.room;
        return `
          <button type="button" class="qs-item" role="option" id="qs-opt-${i}" aria-selected="${i === state.qsIdx}" data-qs-room="${esc(r.name)}">
            <span class="qs-item-main">
              <strong>${esc(formatRoomLabel(r.name, r.project || ''))}</strong>
              ${r.archived_at ? `<span class="pill pill-xs">${english ? 'Archived' : '已归档'}</span>` : ''}
              ${r.topic ? `<span class="qs-sub">${esc(r.topic)}</span>` : ''}
            </span>
            <span class="room-badges">
              ${r.open_questions > 0 ? `<span class="pill pill-ask">${r.open_questions}</span>` : ''}
              ${r.unread_count > 0 ? `<span class="pill pill-accent">${r.unread_count}</span>` : ''}
            </span>
          </button>
        `;
      }
      const m = it.msg;
      const head = !addedMsgHeader
        ? (addedMsgHeader = true, `<div class="qs-sec-head">${english ? 'Messages' : '匹配消息'}</div>`)
        : '';
      return `${head}
        <button type="button" class="qs-item qs-item-msg" role="option" id="qs-opt-${i}" aria-selected="${i === state.qsIdx}" data-qs-jump-room="${esc(m.room)}" data-qs-jump-msg="${m.id}">
          <span class="qs-item-main">
            <span class="qs-msg-meta">
              <strong>${esc(formatRoomLabel(m.room))}</strong> · ${esc(m.author)} · ${formatTime(m.created_at)}
              ${m.kind === 'ask_human' ? `<span class="pill pill-ask pill-xs">${english ? 'Question' : '提问'}</span>` : ''}
            </span>
            <span class="qs-msg-body">${esc(stripMd(m.body))}</span>
          </span>
        </button>
      `;
    }).join('');
    if (state.qsSearchFailed) html += `<div class="qs-empty" role="status">${failure}</div>`;
    if (canSearch(q) && state.qsSearchBusy && !addedMsgHeader) {
      html += `<div class="qs-sec-head">${english ? 'Searching messages…' : '正在搜索消息…'}</div>`;
    }
  }
  $('qsList').innerHTML = html;
  if (items.length > 0) {
    $('qsInput').setAttribute('aria-activedescendant', `qs-opt-${state.qsIdx}`);
    const sel = $(`qs-opt-${state.qsIdx}`);
    if (sel) sel.scrollIntoView({ block: 'nearest' });
  } else $('qsInput').removeAttribute('aria-activedescendant');
}

function wireNav() {
  $('overviewBtn').addEventListener('click', () => {
    closeSheet(false);
    hooks.selectOverview?.();
  });
  $('newRoomBtn').addEventListener('click', () => {
    closeSheet(false);
    openNewProjectDialog();
  });

  $('roomsList').addEventListener('click', (e) => {
    const toggle = e.target.closest('[data-toggle-group]');
    if (toggle) {
      const k = toggle.dataset.toggleGroup;
      if (state.collapsedGroups.has(k)) state.collapsedGroups.delete(k);
      else state.collapsedGroups.add(k);
      saveCollapsedGroups();
      renderNav();
      return;
    }
    const subBtn = e.target.closest('[data-new-subroom]');
    if (subBtn) {
      closeSheet(false);
      openNewSubroomDialog(subBtn.dataset.newSubroom, subBtn.dataset.newSubroomLabel || subBtn.dataset.newSubroom);
      return;
    }
    const btn = e.target.closest('[data-room]');
    if (!btn) return;
    closeSheet(false);
    hooks.selectRoom?.(btn.dataset.room);
  });

  $('quickSwitchBtn').addEventListener('click', () => openQuickSwitcher());
  $('quickSwitchDlg').addEventListener('close', () => {
    clearTimeout(searchTimer);
    searchSeq++;
  });
  $('qsInput').addEventListener('input', () => {
    state.qsIdx = 0;
    scheduleQuickSearch();
  });
  $('qsInput').addEventListener('keydown', (e) => {
    if (e.isComposing || e.keyCode === 229) return;
    const opts = $('qsList').querySelectorAll('.qs-item');
    if (e.key === 'ArrowDown') {
      e.preventDefault();
      if (opts.length) { state.qsIdx = (state.qsIdx + 1) % opts.length; renderQuickSwitcher(); }
    } else if (e.key === 'ArrowUp') {
      e.preventDefault();
      if (opts.length) { state.qsIdx = (state.qsIdx - 1 + opts.length) % opts.length; renderQuickSwitcher(); }
    } else if (e.key === 'Enter') {
      e.preventDefault();
      const target = opts[state.qsIdx];
      if (target) activateQsItem(target);
    }
  });
  $('qsList').addEventListener('click', (e) => {
    const btn = e.target.closest('.qs-item');
    if (btn) activateQsItem(btn);
  });
}

async function activateQsItem(btn) {
  $('quickSwitchDlg').close();
  if (btn.dataset.qsRoom) {
    await hooks.selectRoom?.(btn.dataset.qsRoom);
    if (!$('msgInput').readOnly) $('msgInput').focus();
  } else if (btn.dataset.qsJumpRoom) {
    await hooks.jumpToMessage?.(btn.dataset.qsJumpRoom, Number(btn.dataset.qsJumpMsg));
  }
}
