// Left navigation rail (unified Inbox row, collapsible project groups) and Ctrl/Cmd+K switcher + search.

import {
  $, state, caps, projectSlug, saveCollapsedGroups, totalOpenAsks, api, closeSheet
} from './state.js';
import { esc, icon, stripMd, formatTime, setHTMLIfChanged } from './markdown.js';
import { openNewRoomDialog, openNewSubroomDialog } from './dialogs.js';

let hooks = {};
let searchTimer = null;
let searchSeq = 0;

export function initNav(h) {
  hooks = h;
  wireNav();
}

export function renderProjectDatalist() {
  const dl = $('projectDatalist');
  const projects = [...new Set((state.rooms || []).map(r => (r.project || '').trim()).filter(Boolean))].sort((a, b) => a.localeCompare(b));
  if (dl) {
    setHTMLIfChanged(dl, projects.map(p => `<option value="${esc(p)}"></option>`).join(''));
  }
  const presets = $('tokenRoomPresets');
  if (presets) {
    const base = [
      { pat: '*', label: '全部房间 (*)' },
      { pat: 'feedback', label: '外部机器人 (feedback)' },
      { pat: 'coop-*', label: '同事协作 (coop-*)' }
    ];
    for (const p of projects) {
      const slug = projectSlug(p);
      const pat = `${slug}, ${slug}-*`;
      if (slug && !base.some(b => b.pat === pat)) {
        base.push({ pat, label: `${p} (${slug}, ${slug}-*)` });
      }
    }
    setHTMLIfChanged(presets, base.map(b =>
      `<button type="button" class="btn btn-sm btn-ghost" data-room-preset="${esc(b.pat)}">${esc(b.label)}</button>`
    ).join(''));
  }
  const projSel = $('inviteProjectSelect');
  if (projSel && document.activeElement !== projSel) {
    const cur = projSel.value;
    const html = `<option value="">按房间手动配置 / 全部 (*)</option>` +
      projects.map(p => `<option value="${esc(projectSlug(p))}">${esc(p)} (${esc(projectSlug(p))}, ${esc(projectSlug(p))}-*)</option>`).join('') +
      `<option value="__feedback__">外部机器人隔离室 (feedback)</option>`;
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

  const byName = new Map((state.rooms || []).map(r => [r.name, r]));
  const effectiveProject = (r) => {
    const direct = (r.project || '').trim();
    if (direct) return direct;
    if (r.parent && byName.has(r.parent)) return (byName.get(r.parent).project || '').trim();
    return '';
  };

  // Order channels inside a Discord/Slack-style section: root channels first, each immediately followed by its sub-channels.
  const orderSectionRooms = (list, groupProject) => {
    const inGroup = new Set(list.map(r => r.name));
    const pSlug = projectSlug(groupProject);
    const rankRoot = (x) => (pSlug && x.name === pSlug ? 0 : 1);
    const cmp = (a, b) => {
      if (rankRoot(a) !== rankRoot(b)) return rankRoot(a) - rankRoot(b);
      return (b.last_message_id - a.last_message_id) || a.name.localeCompare(b.name);
    };
    const roots = list.filter(r => !r.parent || !inGroup.has(r.parent)).sort(cmp);
    const childrenByParent = new Map();
    for (const r of list) {
      if (r.parent && inGroup.has(r.parent)) {
        if (!childrenByParent.has(r.parent)) childrenByParent.set(r.parent, []);
        childrenByParent.get(r.parent).push(r);
      }
    }
    const ordered = [];
    const visit = (room, isSub) => {
      ordered.push({ room, isSub });
      const kids = (childrenByParent.get(room.name) || []).slice().sort(cmp);
      for (const kid of kids) visit(kid, true);
    };
    for (const root of roots) visit(root, false);
    return ordered;
  };

  const renderRoomItem = (r, groupProject = '', isSub = false) => {
    const isCurrent = state.view === 'room' && r.name === state.currentRoom;
    const slug = (isSub && r.parent) ? r.parent : (groupProject ? projectSlug(groupProject) : (r.parent || ''));
    const hasPrefix = slug && r.name.startsWith(`${slug}-`) && r.name.length > slug.length + 1;
    const prefixGlyph = `<span class="room-hash" aria-hidden="true">#</span>`;
    const nameHTML = hasPrefix
      ? (isSub
          ? `<span class="room-slug">${esc(r.name.slice(slug.length + 1))}</span>`
          : `<span class="room-slug"><span class="room-prefix">${esc(slug)}-</span>${esc(r.name.slice(slug.length + 1))}</span>`)
      : `<span class="room-slug">${esc(r.name)}</span>`;
    const badges = [];
    const srBits = [];
    if (r.read_only) {
      badges.push(`<span class="pill pill-xs">只读</span>`);
      srBits.push('只读');
    }
    if (r.open_questions > 0) {
      badges.push(`<span class="pill pill-ask">${icon('ask', 'i-sm')}<span>${r.open_questions}</span></span>`);
      srBits.push(`${r.open_questions} 个待拍板`);
    }
    if (r.unread_count > 0 && !isCurrent) {
      badges.push(`<span class="pill pill-accent">${r.unread_count}</span>`);
      srBits.push(`${r.unread_count} 条未读`);
    }
    return `
      <button type="button" class="room-btn${isSub ? ' room-btn-sub' : ''}" data-room="${esc(r.name)}" ${isCurrent ? 'aria-current="page"' : ''} title="#${esc(r.name)}${r.topic ? ' · ' + esc(r.topic) : ''}">
        <span class="room-left">${prefixGlyph}${nameHTML}</span>
        ${badges.length ? `<span class="room-badges" aria-hidden="true">${badges.join('')}</span>` : ''}
        ${srBits.length ? `<span class="sr-only">${esc(srBits.join('，'))}</span>` : ''}
      </button>
    `;
  };

  const activeRooms = (state.rooms || []).filter(r => !r.archived_at);
  const archivedRooms = (state.rooms || []).filter(r => Boolean(r.archived_at));
  const wasArchivedOpen = Boolean($('roomsList')?.querySelector('.archived-drawer')?.open);
  const viewingArchived = archivedRooms.some(r => state.view === 'room' && r.name === state.currentRoom);

  let roomsHTML = '';
  if (activeRooms.length === 0 && archivedRooms.length === 0) {
    roomsHTML = `<div class="nav-empty">暂无房间，点上方「+」新建</div>`;
  } else {
    const hasProjects = activeRooms.some(r => effectiveProject(r) !== '');
    if (activeRooms.length === 0) {
      roomsHTML = `<div class="nav-empty">当前没有活跃房间</div>`;
    } else if (!hasProjects) {
      roomsHTML = orderSectionRooms(activeRooms, '').map(({ room, isSub }) => renderRoomItem(room, '', isSub)).join('');
    } else {
      const groups = new Map();
      for (const r of activeRooms) {
        const key = effectiveProject(r) || '';
        if (!groups.has(key)) groups.set(key, []);
        groups.get(key).push(r);
      }
      const keys = Array.from(groups.keys()).sort((a, b) => {
        if (!a) return 1;
        if (!b) return -1;
        return a.localeCompare(b);
      });
      const canCreate = caps().create;
      roomsHTML = keys.map(k => {
        const gKey = k || '__general__';
        const collapsed = state.collapsedGroups.has(gKey);
        const ordered = orderSectionRooms(groups.get(k), k);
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
            <button type="button" class="icon-btn" data-new-subroom="${esc(k)}" aria-label="在 ${esc(k)} 下新建子房间" title="在「${esc(k)}」下新建子房间">
              <svg class="i i-sm" aria-hidden="true"><use href="#i-plus"/></svg>
            </button>
          </span>
        ` : '';
        return `
          <div class="room-group ${collapsed ? 'is-collapsed' : ''}">
            <div class="room-group-head">
              <button type="button" class="room-group-toggle" data-toggle-group="${esc(gKey)}" aria-expanded="${collapsed ? 'false' : 'true'}">
                <svg class="i i-sm chev" aria-hidden="true"><use href="#i-chevron"/></svg>
                <span class="room-group-label">${esc(k || '通用')}</span>
                ${foldedBadges}
              </button>
              ${actions}
            </div>
            <div class="room-group-list" ${collapsed ? 'hidden' : ''}>
              ${ordered.map(({ room, isSub }) => renderRoomItem(room, k, isSub)).join('')}
            </div>
          </div>
        `;
      }).join('');
    }
    if (archivedRooms.length > 0) {
      const archItems = archivedRooms
        .slice()
        .sort((a, b) => (b.archived_at || '').localeCompare(a.archived_at || '') || a.name.localeCompare(b.name))
        .map(r => renderRoomItem(r, '', false))
        .join('');
      roomsHTML += `
        <details class="archived-drawer" ${(wasArchivedOpen || viewingArchived) ? 'open' : ''}>
          <summary><svg class="i i-sm chev" aria-hidden="true"><use href="#i-chevron"/></svg><span>已归档 · ${archivedRooms.length}</span></summary>
          <div class="room-group-list">${archItems}</div>
        </details>
      `;
    }
  }
  setHTMLIfChanged($('roomsList'), roomsHTML);
  renderProjectDatalist();
}

// --- Quick Switcher + Cross-Room Search (Ctrl/Cmd+K) ---

export function openQuickSwitcher(initialTab = 'rooms') {
  const dlg = $('quickSwitchDlg');
  if (!dlg) return;
  state.qsTab = initialTab;
  state.qsIdx = 0;
  state.qsSearchHits = [];
  $('qsInput').value = '';
  syncQsTabs();
  renderQuickSwitcher();
  if (!dlg.open) dlg.showModal();
  $('qsInput').focus();
}

function syncQsTabs() {
  document.querySelectorAll('[data-qs-tab]').forEach(btn => {
    btn.setAttribute('aria-pressed', String(btn.dataset.qsTab === state.qsTab));
  });
  const decToggle = $('qsDecToggle');
  if (decToggle) {
    decToggle.hidden = state.qsTab !== 'search';
    decToggle.setAttribute('aria-pressed', String(state.qsDecisionsOnly));
  }
  $('qsInput').placeholder = state.qsTab === 'search'
    ? '搜索跨房间消息或历史决议，Enter 跳转…'
    : '输入房间名、项目或主题快速切换（2字以上自动搜消息）…';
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

function scheduleQuickSearch() {
  clearTimeout(searchTimer);
  const q = $('qsInput').value.trim();
  if (q.length < 2) {
    state.qsSearchHits = [];
    state.qsSearchBusy = false;
    renderQuickSwitcher();
    return;
  }
  state.qsSearchBusy = true;
  renderQuickSwitcher();
  const seq = ++searchSeq;
  searchTimer = setTimeout(async () => {
    try {
      const kind = state.qsDecisionsOnly ? '&kind=decision' : '';
      const data = await api(`/api/search?q=${encodeURIComponent(q)}${kind}&limit=12`);
      if (seq !== searchSeq) return;
      state.qsSearchHits = data.messages || [];
    } catch (_) {
      if (seq !== searchSeq) return;
      state.qsSearchHits = [];
    } finally {
      if (seq === searchSeq) {
        state.qsSearchBusy = false;
        renderQuickSwitcher();
      }
    }
  }, 200);
}

export function renderQuickSwitcher() {
  const q = ($('qsInput')?.value || '').trim().toLowerCase();
  const items = [];
  if (state.qsTab === 'rooms') {
    for (const r of rankedRooms(q)) {
      items.push({ type: 'room', room: r });
    }
    if (q.length >= 2) {
      for (const m of state.qsSearchHits.slice(0, 6)) {
        items.push({ type: 'msg', msg: m });
      }
    }
  } else {
    for (const m of state.qsSearchHits) {
      items.push({ type: 'msg', msg: m });
    }
  }
  if (state.qsIdx >= items.length) state.qsIdx = 0;

  let html = '';
  if (items.length === 0) {
    const emptyText = state.qsSearchBusy
      ? '正在搜索历史消息…'
      : (state.qsTab === 'search'
          ? (q.length < 2 ? '输入至少 2 个字符搜索全站历史消息与决议' : '没有匹配的历史消息')
          : '没有匹配的房间');
    html = `<div class="qs-empty">${emptyText}</div>`;
  } else {
    let addedMsgHeader = false;
    html = items.map((it, i) => {
      if (it.type === 'room') {
        const r = it.room;
        return `
          <button type="button" class="qs-item" role="option" id="qs-opt-${i}" aria-selected="${i === state.qsIdx}" data-qs-room="${esc(r.name)}">
            <span class="qs-item-main">
              <strong>#${esc(r.name)}</strong>
              ${r.archived_at ? `<span class="pill pill-xs">已归档</span>` : ''}
              ${r.project ? `<span class="pill pill-xs">${esc(r.project)}</span>` : ''}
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
      const head = (!addedMsgHeader && state.qsTab === 'rooms')
        ? (addedMsgHeader = true, `<div class="qs-sec-head">匹配消息</div>`)
        : '';
      return `${head}
        <button type="button" class="qs-item qs-item-msg" role="option" id="qs-opt-${i}" aria-selected="${i === state.qsIdx}" data-qs-jump-room="${esc(m.room)}" data-qs-jump-msg="${m.id}">
          <span class="qs-item-main">
            <span class="qs-msg-meta">
              <strong>#${esc(m.room)}</strong> · ${esc(m.author)} · ${formatTime(m.created_at)}
              ${m.kind === 'decision' ? `<span class="pill pill-dec pill-xs">决议</span>` : ''}
              ${m.kind === 'ask_human' ? `<span class="pill pill-ask pill-xs">提问</span>` : ''}
            </span>
            <span class="qs-msg-body">${esc(stripMd(m.body))}</span>
          </span>
        </button>
      `;
    }).join('');
  }
  $('qsList').innerHTML = html;
  if (items.length > 0) {
    $('qsInput').setAttribute('aria-activedescendant', `qs-opt-${state.qsIdx}`);
    const sel = $(`qs-opt-${state.qsIdx}`);
    if (sel) sel.scrollIntoView({ block: 'nearest' });
  }
}

function wireNav() {
  $('overviewBtn').addEventListener('click', () => {
    closeSheet(false);
    hooks.selectOverview?.();
  });
  $('newRoomBtn').addEventListener('click', () => {
    closeSheet(false);
    openNewRoomDialog();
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
      openNewSubroomDialog(subBtn.dataset.newSubroom);
      return;
    }
    const btn = e.target.closest('[data-room]');
    if (!btn) return;
    closeSheet(false);
    hooks.selectRoom?.(btn.dataset.room);
  });

  // Quick Switcher & Search events
  $('quickSwitchBtn').addEventListener('click', () => openQuickSwitcher('rooms'));
  document.querySelectorAll('[data-qs-tab]').forEach(btn => {
    btn.addEventListener('click', () => {
      state.qsTab = btn.dataset.qsTab;
      state.qsIdx = 0;
      syncQsTabs();
      if (state.qsTab === 'search') scheduleQuickSearch();
      else renderQuickSwitcher();
      $('qsInput').focus();
    });
  });
  $('qsDecToggle')?.addEventListener('click', () => {
    state.qsDecisionsOnly = !state.qsDecisionsOnly;
    syncQsTabs();
    scheduleQuickSearch();
    $('qsInput').focus();
  });
  $('qsInput').addEventListener('input', () => {
    state.qsIdx = 0;
    renderQuickSwitcher();
    scheduleQuickSearch();
  });
  $('qsInput').addEventListener('keydown', (e) => {
    if (e.isComposing) return;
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
