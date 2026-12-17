import { english } from './language.js';
import { hasDraft } from './drafts.js';
// Left navigation rail (BoA-first project hierarchy, # main pinned first) and unified single-box Ctrl/Cmd+K switcher & search.

import {
  $, DEFAULT_PROJECT_SLUG, DEFAULT_PROJECT_NAME, state, caps,
  projectSlug, splitRoom, isMainRoom, formatRoomLabel, saveCollapsedGroups,
  splitUnreadCounts, totalOpenAsks, totalUnreadMentions, api, closeSheet
} from './state.js';
import { esc, icon, stripMd, formatTime, dayLabel, setHTMLIfChanged } from './markdown.js';
import { openNewProjectDialog, openNewSubroomDialog } from './dialogs.js';

let hooks = {};
let searchTimer = null;
let searchRequest;

export function initNav(h) {
  hooks = h;
  wireNav();
}

// Single source of truth for the 3-tier room badge strip across sidebar, collapsed groups, quick switcher, and overview.
export function renderRoomBadgesHTML({ openQuestions = 0, mentions = 0, other = 0, askStyle = 'plain', readOnly = false, extraHTML = '' }) {
  const badges = [];
  const srBits = [];
  if (readOnly) {
    badges.push(`<span class="pill pill-xs">${english ? 'Read only' : '只读'}</span>`);
    srBits.push(english ? 'Read only' : '只读');
  }
  if (openQuestions > 0) {
    if (askStyle === 'icon') {
      badges.push(`<span class="pill pill-ask">${icon('ask', 'i-sm')}<span>${openQuestions}</span></span>`);
    } else if (askStyle === 'label') {
      badges.push(`<span class="pill pill-ask">${openQuestions} ${english ? 'open' : '待处理'}</span>`);
    } else {
      badges.push(`<span class="pill pill-ask">${openQuestions}</span>`);
    }
    srBits.push(english ? `${openQuestions} open` : `${openQuestions} 个待处理`);
  }
  if (mentions > 0) {
    const mTitle = english ? `${mentions} mention${mentions === 1 ? '' : 's'}` : `${mentions} 条提及你`;
    badges.push(`<span class="pill pill-accent" title="${esc(mTitle)}">@${mentions}</span>`);
    srBits.push(mTitle);
  }
  if (other > 0) {
    const oTitle = english ? `${other} unread` : `${other} 条未读讨论`;
    badges.push(`<span class="pill pill-unread" title="${esc(oTitle)}">${other}</span>`);
    srBits.push(oTitle);
  }
  if (extraHTML) badges.push(extraHTML);
  return { html: badges.join(''), srText: srBits.join(english ? ', ' : '，'), count: badges.length };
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
  const mentionTotal = totalUnreadMentions();
  const inboxMentionBadge = $('inboxMentionBadge');
  if (inboxMentionBadge) {
    inboxMentionBadge.hidden = mentionTotal === 0;
    inboxMentionBadge.textContent = `@${mentionTotal}`;
    inboxMentionBadge.title = english ? `${mentionTotal} mention${mentionTotal === 1 ? '' : 's'}` : `${mentionTotal} 条提及你`;
    inboxMentionBadge.setAttribute('aria-label', inboxMentionBadge.title);
  }
  const otherUnreadTotal = (state.rooms || []).reduce((s, r) => s + splitUnreadCounts(r, true).other, 0);
  const unreadDot = $('inboxUnreadDot');
  if (unreadDot) {
    unreadDot.hidden = !(askTotal === 0 && mentionTotal === 0 && otherUnreadTotal > 0);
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

  const draftLabel = english ? 'Unsent draft' : '有未发送的草稿';
  const draftMarker = `<span class="draft-marker" title="${draftLabel}">${icon('edit', 'i-sm')}<span class="sr-only">${draftLabel}</span></span>`;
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

    const unread = splitUnreadCounts(r, true);
    const { html: badgeHTML, srText, count: badgeCount } = renderRoomBadgesHTML({
      openQuestions: r.open_questions || 0,
      mentions: unread.mentions,
      other: unread.other,
      askStyle: 'icon',
      readOnly: Boolean(r.read_only && !r.archived_at)
    });
    const labelTitle = formatRoomLabel(r.name, r.project || '');
    return `
      <button type="button" class="room-btn${isSub ? ' room-btn-sub' : ''}" data-room="${esc(r.name)}" ${isCurrent ? 'aria-current="page"' : ''} title="${esc(labelTitle)}${r.topic ? ' · ' + esc(r.topic) : ''}">
        <span class="room-left"><span class="room-hash" aria-hidden="true">#</span><span class="room-slug">${esc(displaySlug)}</span>${hasDraft(r.name) ? draftMarker : ''}</span>
        ${badgeCount ? `<span class="room-badges" aria-hidden="true">${badgeHTML}</span>` : ''}
        ${srText ? `<span class="sr-only">${esc(srText)}</span>` : ''}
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
        const gMentions = list.reduce((s, x) => s + splitUnreadCounts(x, true).mentions, 0);
        const gOther = list.reduce((s, x) => s + splitUnreadCounts(x, true).other, 0);
        const foldedHTML = collapsed ? renderRoomBadgesHTML({ openQuestions: gAsks, mentions: gMentions, other: gOther }).html : '';
        const foldedBadges = foldedHTML ? `<span class="room-badges">${foldedHTML}</span>` : '';
        const actions = (k && canCreate) ? `
          <span class="room-group-actions">
            <button type="button" class="icon-btn icon-btn-xs" data-new-subroom="${esc(k)}" data-new-subroom-label="${esc(label)}" aria-label="${english ? 'New room in ' + esc(label) : '在「' + esc(label) + '」中新建房间'}" title="${english ? 'New room' : '新建房间'}">
              <svg class="i i-sm" aria-hidden="true"><use href="#i-plus"/></svg>
            </button>
          </span>
        ` : '';
        return `
          <div class="room-group ${collapsed ? 'is-collapsed' : ''}">
            <div class="room-group-head">
              <button type="button" class="room-group-toggle" data-toggle-group="${esc(gKey)}" aria-expanded="${collapsed ? 'false' : 'true'}">
                <span class="room-left">
                  ${icon('chevron', 'i-sm chev')}
                  <span class="room-group-label">${esc(label)}</span>
                  ${collapsed && list.some(r => hasDraft(r.name)) ? draftMarker : ''}
                </span>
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
  $('qsInput').value = '';
  $('qsRoom').hidden = !state.currentRoom;
  $('qsRoom').ariaPressed = $('qsQuestions').ariaPressed = 'false';
  scheduleQuickSearch();
  if (!dlg.open) dlg.showModal();
  $('qsInput').focus();
}

function rankedRooms(q) {
  return state.rooms
    .filter(r => !q || r.name.includes(q) || (r.topic || '').toLowerCase().includes(q) || (r.project || '').toLowerCase().includes(q))
    .slice()
    .sort((a, b) => {
      if (Boolean(a.archived_at) !== Boolean(b.archived_at)) return a.archived_at ? 1 : -1;
      const score = (r) => {
        const u = splitUnreadCounts(r, false);
        return (r.open_questions > 0 ? 8 : 0) + (u.mentions > 0 ? 4 : 0) + (u.other > 0 ? 1 : 0) + (r.name === state.currentRoom ? -1 : 0);
      };
      if (score(b) !== score(a)) return score(b) - score(a);
      return (b.last_message_id - a.last_message_id) || a.name.localeCompare(b.name);
    });
}

function canSearch(q) {
  return q.length >= 2 || /\p{Script=Han}/u.test(q);
}

function scheduleQuickSearch(earlier = false) {
  clearTimeout(searchTimer);
  searchRequest?.abort();
  const q = $('qsInput').value.trim();
  const before = earlier && state.qsSearchHits.at(-1)?.id;
  if (!before) {
    state.qsIdx = 0;
    state.qsSearchHits = [];
    state.qsHasMore = false;
  }
  state.qsSearchFailed = false;
  state.qsSearchBusy = canSearch(q);
  renderQuickSwitcher();
  if (!state.qsSearchBusy) return;
  const params = new URLSearchParams({ q, limit: '8' });
  if ($('qsRoom').ariaPressed === 'true') params.set('room', state.currentRoom);
  if ($('qsQuestions').ariaPressed === 'true') params.set('kind', 'ask_human');
  if (before) params.set('before_id', before);
  searchRequest = new AbortController();
  const { signal } = searchRequest;
  searchTimer = setTimeout(async () => {
    try {
      const data = await api(`/api/search?${params}`, { signal });
      if (signal.aborted) return;
      const hits = data.messages || [];
      if (before && hits.length) state.qsIdx = $('qsList').querySelectorAll('.qs-item').length;
      state.qsSearchHits.push(...hits);
      state.qsHasMore = Boolean(data.has_more);
    } catch (_) {
      if (signal.aborted) return;
      state.qsSearchFailed = true;
    } finally {
      if (!signal.aborted) {
        state.qsSearchBusy = false;
        renderQuickSwitcher();
      }
    }
  }, earlier ? 0 : 180);
}

function searchExcerpt(body, query) {
  let text = stripMd(body);
  let start = text.toLowerCase().indexOf(query);
  if (start < 0) {
    text = body;
    start = text.toLowerCase().indexOf(query);
  }
  if (start < 0) return esc(text.slice(0, 160));
  const prefix = Array.from(text.slice(Math.max(0, start - 20), start)).slice(-10).join('');
  const end = start + query.length;
  return (start > prefix.length ? '…' : '') + esc(prefix) +
    `<mark>${esc(text.slice(start, end))}</mark>` + esc(text.slice(end, end + 140));
}

function selectQuickItem(index) {
  const list = $('qsList');
  const input = $('qsInput');
  const option = $(`qs-opt-${index}`);
  list.querySelector('[aria-selected="true"]')?.setAttribute('aria-selected', 'false');
  state.qsIdx = index;
  if (!option) return input.removeAttribute('aria-activedescendant');
  option.setAttribute('aria-selected', 'true');
  input.setAttribute('aria-activedescendant', option.id);
  option.scrollIntoView({ block: 'nearest' });
}

export function renderQuickSwitcher() {
  const q = ($('qsInput')?.value || '').trim().toLowerCase();
  const filtered = $('qsRoom').ariaPressed === 'true' || $('qsQuestions').ariaPressed === 'true';
  const items = filtered ? [] : rankedRooms(q).map(room => ({ type: 'room', room }));
  for (const msg of state.qsSearchHits) items.push({ type: 'msg', msg });
  if (state.qsIdx >= items.length) state.qsIdx = 0;

  let status = '';
  if (state.qsSearchFailed) status = english ? 'Message search failed.' : '消息搜索失败。';
  else if (state.qsSearchBusy) status = english ? 'Searching messages…' : '正在搜索消息…';
  else if (!items.length) {
    if (!q && !filtered) status = english ? 'No rooms yet' : '暂无房间';
    else if (!canSearch(q)) status = english ? 'Enter a search term' : '请输入关键词';
    else if (filtered) status = english ? 'No matching messages' : '没有匹配的消息';
    else status = english ? 'No matching rooms or messages' : '没有匹配的房间或消息';
  }
  const announceCount = !status && canSearch(q);
  const n = state.qsSearchHits.length;
  $('qsStatus').className = announceCount ? 'sr-only' : 'qs-empty';
  $('qsStatus').textContent = announceCount ? (english ? `Messages shown: ${n}` : `已显示 ${n} 条消息`) : status;
  const more = $('qsMore');
  more.hidden = state.qsSearchBusy || (!state.qsHasMore && !state.qsSearchFailed);
  more.textContent = state.qsSearchFailed ? (english ? 'Retry' : '重试') : (english ? 'Show earlier matches' : '查看更早的匹配消息');
  if (!items.length) {
    $('qsList').replaceChildren();
  } else {
    const firstMatch = items.length - n;
    $('qsList').innerHTML = items.map((it, i) => {
      if (it.type === 'room') {
        const r = it.room;
        const u = splitUnreadCounts(r, false);
        const qsBadges = renderRoomBadgesHTML({ openQuestions: r.open_questions || 0, mentions: u.mentions, other: u.other }).html;
        return `
          <button type="button" class="qs-item" role="option" tabindex="-1" id="qs-opt-${i}" aria-selected="false" data-qs-room="${esc(r.name)}">
            <span class="qs-item-main">
              <strong>${esc(formatRoomLabel(r.name, r.project || ''))}</strong>
              ${r.archived_at ? `<span class="pill pill-xs">${english ? 'Archived' : '已归档'}</span>` : ''}
              ${r.topic ? `<span class="qs-sub">${esc(r.topic)}</span>` : ''}
            </span>
            <span class="room-badges">${qsBadges}</span>
          </button>
        `;
      }
      const m = it.msg;
      const head = i === firstMatch
        ? `<div class="qs-sec-head" aria-hidden="true">${english ? 'Messages' : '匹配消息'}</div>`
        : '';
      return `${head}
        <button type="button" class="qs-item qs-item-msg" role="option" tabindex="-1" id="qs-opt-${i}" aria-selected="false" data-qs-jump-room="${esc(m.room)}" data-qs-jump-msg="${m.id}">
          <span class="qs-item-main">
            <span class="qs-msg-meta">
              <strong>${esc(formatRoomLabel(m.room))}</strong><span>${esc(m.author)}</span><span>#${m.id}</span>
              ${m.kind === 'ask_human' ? `<span class="pill pill-ask pill-xs">${english ? 'Question' : '提问'}</span>` : ''}
              <time>${esc(dayLabel(m.created_at))} ${esc(formatTime(m.created_at))}</time>
            </span>
            <span class="qs-msg-body">${searchExcerpt(m.body, q)}</span>
          </span>
        </button>
      `;
    }).join('');
  }
  selectQuickItem(state.qsIdx);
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
    searchRequest?.abort();
    state.qsSearchHits = [];
    $('qsList').replaceChildren();
    $('qsInput').value = '';
    $('qsInput').removeAttribute('aria-activedescendant');
  });
  for (const filter of [$('qsRoom'), $('qsQuestions')]) {
    filter.addEventListener('click', () => {
      filter.ariaPressed = String(filter.ariaPressed !== 'true');
      scheduleQuickSearch();
      $('qsInput').focus();
    });
  }
  $('qsMore').addEventListener('click', () => {
    $('qsInput').focus();
    scheduleQuickSearch(true);
  });
  $('qsInput').addEventListener('input', () => scheduleQuickSearch());
  $('qsInput').addEventListener('keydown', (e) => {
    if (e.isComposing || e.keyCode === 229) return;
    const opts = $('qsList').querySelectorAll('.qs-item');
    if (e.key === 'ArrowDown') {
      e.preventDefault();
      if (opts.length) selectQuickItem((state.qsIdx + 1) % opts.length);
    } else if (e.key === 'ArrowUp') {
      e.preventDefault();
      if (opts.length) selectQuickItem((state.qsIdx - 1 + opts.length) % opts.length);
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
