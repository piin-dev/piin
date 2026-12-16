import { english } from './language.js';
// Inbox-first Overview dashboard: BoA-first project grouping, asks triage, live/offline member status patched in place,
// active workflow cards, and collapsible screenshots.

import {
  $, DEFAULT_PROJECT_SLUG, DEFAULT_PROJECT_NAME, AUTONOMY_INFO, state, caps,
  projectSlug, splitRoom, isMainRoom, formatRoomLabel, splitUnreadCounts, api, toast
} from './state.js';
import { esc, icon, stripMd, renderAvatarHTML, formatTime, formatFullTime, formatLastSeen, boardTime, formatSize, setHTMLIfChanged } from './markdown.js';
import { openLightbox, openNewSubroomDialog } from './dialogs.js';
import { renderRoomBadgesHTML } from './nav.js';
import { updateMessageInStore } from './store.js';

let hooks = {};
export function initOverview(h) {
  hooks = h;
  wireOverview();
}

function parseBoardPreview(board) {
  const text = String(board || '');
  const lines = text.split(/\r?\n/);
  const excerptLines = [];
  let inFence = false;
  let skippedTitle = false;
  let total = 0, done = 0;
  for (const raw of lines) {
    const trimmed = raw.trim();
    if (/^(`{3,}|~{3,})/.test(trimmed)) {
      inFence = !inFence;
      continue;
    }
    if (inFence || !trimmed) continue;
    if (/^[-*_]{3,}$/.test(trimmed)) continue;
    if (/^\s*[-*]\s*\[[xX]\]\s+/.test(raw)) { total++; done++; continue; }
    if (/^\s*[-*]\s*\[\s\]\s+/.test(raw)) { total++; continue; }
    if (!skippedTitle && /^#\s+/.test(trimmed)) { skippedTitle = true; continue; }
    if (excerptLines.length < 2) {
      if (/^#{2,6}\s+/.test(trimmed)) continue;
      const clean = stripMd(trimmed.replace(/^\s*[-*+]\s+/, '').replace(/^\s*\d+\.\s+/, ''));
      if (clean) excerptLines.push(clean);
    }
  }
  return { excerpt: excerptLines.join(' · '), total, done };
}

function memberMatchesProject(m, projSlug) {
  if (!projSlug || projSlug === '__general__') return true;
  const rooms = m.rooms || [];
  for (const raw of rooms) {
    const pat = String(raw || '').replace(/:read$/i, '');
    if (pat === '*' || pat === `${projSlug}/*` || pat.startsWith(`${projSlug}/`)) {
      return true;
    }
  }
  return false;
}

function getOverviewMembers() {
  const data = state.overview;
  const base = Array.isArray(data?.members) && data.members.length > 0
    ? data.members
    : (state.presence?.length ? state.presence : (data?.presence || []));
  return base.filter(m => memberMatchesProject(m, state.overviewProject));
}

function renderPresenceChipsHTML(members) {
  if (!members || members.length === 0) {
    return `<span class="ov-empty ov-empty-inline">${english ? 'No visible members.' : '暂无可见成员。'}</span>`;
  }
  const liveByName = new Map((state.presence || []).map(p => [p.name, p]));
  return members.map(m => {
    const status = m.status || 'offline';
    const isListen = status === 'listening';
    const isActive = status === 'active';
    const isOffline = !isListen && !isActive;
    const liveEntry = liveByName.get(m.name);
    const dotCls = isListen ? 'dot live pulse' : (isActive ? 'dot active' : 'dot offline');
    let tag = formatLastSeen(m.last_seen);
    let tagCls = 'room-tag';
    if (isListen) {
      if (liveEntry?.rooms?.length) {
        tag = formatRoomLabel(liveEntry.rooms[0]);
      } else {
        tag = (english ? 'Listening' : '等待消息');
        tagCls = 'room-tag is-live';
      }
    } else if (isActive) {
      tag = (english ? 'Active' : '刚刚活跃');
      tagCls = 'room-tag is-active';
    }
    const roleHint = m.role === 'human' ? (english ? 'Human' : '人类') : 'Agent';
    const lastHint = m.last_seen ? `${english ? ' · Last seen ' : ' · 上次在线 '}${formatFullTime(m.last_seen)}` : '';
    const stateDesc = isListen
      ? (english ? 'Listening for messages. Automatic replies depend on the client.' : '等待消息（客户端正在监听新消息，是否自动处理取决于客户端本身）')
      : (isActive ? (english ? 'Active' : '刚刚活跃') : (english ? 'Offline' : '离线'));
    const title = `${m.name} (${roleHint}) · ${stateDesc}${lastHint}`;
    return `
      <span class="ov-agent ${isOffline ? 'is-offline' : ''}" title="${esc(title)}">
        ${renderAvatarHTML(m.name, m.role || '')}
        <span class="${dotCls}" aria-hidden="true"></span>
        <strong>${esc(m.name)}</strong>
        <span class="${tagCls}">${esc(tag)}</span>
      </span>
    `;
  }).join('');
}

export function patchOverviewPresence() {
  if (state.view !== 'overview') return;
  const list = getOverviewMembers();
  const onlineCount = list.filter(m => m.status === 'listening' || m.status === 'active').length;
  const heading = $('ovPresenceHeading');
  const box = $('ovPresenceBox');
  if (heading) heading.textContent = `${english ? 'Members · ' : '成员状态 · '}${onlineCount}${english ? ' online / ' : ' 在线 / '}${list.length}`;
  if (box) setHTMLIfChanged(box, renderPresenceChipsHTML(list));
}

export function renderOverview() {
  const host = $('overviewView');
  const data = state.overview;
  if (!host || !data) return;

  const allRooms = data.rooms || [];
  const byName = new Map(allRooms.map(r => [r.name, r]));
  const roomProjSlug = (r) => {
    if (!r) return '';
    const sp = splitRoom(r.name);
    if (sp) return sp.project;
    if ((r.project || '').trim()) return projectSlug(r.project);
    if (r.parent && byName.has(r.parent)) return roomProjSlug(byName.get(r.parent));
    return '';
  };
  const labelBySlug = new Map();
  for (const r of allRooms) {
    const s = roomProjSlug(r);
    if (!s) continue;
    if (s === DEFAULT_PROJECT_SLUG) {
      labelBySlug.set(s, DEFAULT_PROJECT_NAME);
    } else if (!labelBySlug.has(s) || (isMainRoom(r.name) && (r.project || '').trim())) {
      labelBySlug.set(s, (r.project || '').trim() || s);
    }
  }

  const projBuckets = [...new Set(allRooms.map(r => roomProjSlug(r) || '__general__'))].sort((a, b) => {
    if (a === DEFAULT_PROJECT_SLUG) return -1;
    if (b === DEFAULT_PROJECT_SLUG) return 1;
    if (a === '__general__') return 1;
    if (b === '__general__') return -1;
    return (labelBySlug.get(a) || a).localeCompare(labelBySlug.get(b) || b);
  });
  if (state.overviewProject && !projBuckets.includes(state.overviewProject)) {
    state.overviewProject = '';
  }
  const hasMultiProj = projBuckets.length >= 2;
  const bucketForName = (roomName) => {
    const r = byName.get(roomName);
    if (r) return roomProjSlug(r) || '__general__';
    const sp = splitRoom(roomName);
    return sp ? sp.project : '__general__';
  };
  const matchRoom = (roomName) => !state.overviewProject || bucketForName(roomName) === state.overviewProject;
  const rooms = allRooms.filter(r => !state.overviewProject || (roomProjSlug(r) || '__general__') === state.overviewProject);

  const activeRealSlug = (state.overviewProject && state.overviewProject !== '__general__') ? state.overviewProject : '';
  const activeRealLabel = activeRealSlug ? (labelBySlug.get(activeRealSlug) || activeRealSlug) : '';
  const projBarHTML = !hasMultiProj ? '' : `
    <div class="ov-proj-bar" role="group" aria-label="${english ? 'Filter by project' : '按项目筛选'}">
      <div class="ov-proj-pills">
        <button type="button" class="ov-proj-pill" data-ov-proj="" aria-pressed="${state.overviewProject === '' ? 'true' : 'false'}">${english ? 'All projects (' : '全部项目 ('}${allRooms.length})</button>
        ${projBuckets.map(b => {
          const label = b === '__general__' ? (english ? 'General' : '通用') : (labelBySlug.get(b) || b);
          const cnt = allRooms.filter(r => (roomProjSlug(r) || '__general__') === b).length;
          return `<button type="button" class="ov-proj-pill" data-ov-proj="${esc(b)}" aria-pressed="${state.overviewProject === b ? 'true' : 'false'}">${esc(label)} (${cnt})</button>`;
        }).join('')}
      </div>
      ${activeRealSlug && caps().create ? `
        <div class="ov-proj-actions">
          <button type="button" class="btn btn-sm" data-new-subroom="${esc(activeRealSlug)}" data-new-subroom-label="${esc(activeRealLabel)}">${icon('plus', 'i-sm')}<span>${english ? 'New room' : '新建子房间'}</span></button>
        </div>
      ` : ''}
    </div>
  `;

  const asks = (data.open_questions || []).filter(q => matchRoom(q.room));
  const canReply = name => state.me?.perms?.includes('post') && byName.has(name) && !byName.get(name).read_only;
  let needsHTML = '';
  if (asks.length === 0) {
    needsHTML = `
      <section class="ov-inbox-clear" aria-label="${english ? 'Inbox status' : '收件箱状态'}">
        ${icon('check-circle', 'i-sm glyph-dec')}
        <span>${english ? 'No open questions here.' : '这里没有待处理的问题。'}</span>
      </section>
    `;
  } else {
    needsHTML = `
      <section aria-label="${english ? 'Open questions' : '待处理'}">
        <h2 class="ov-queue-title">${english ? 'Open questions ' : '待处理问题 '}<span>${asks.length}</span></h2>
        <div class="ov-inbox-list">
          ${asks.map(q => `
                <div class="ov-ask-row">
                  <button type="button" class="ov-ask-main" data-jump-room="${esc(q.room)}" data-jump-msg="${q.id}">
                    <div class="needs-meta">
                      <span><strong>${esc(formatRoomLabel(q.room, byName.get(q.room)?.project || ''))}</strong> · ${esc(q.author)} · #${q.id}</span>
                      <time datetime="${esc(q.created_at)}">${formatTime(q.created_at)}</time>
                    </div>
                    <div class="ov-ask-body">${esc(stripMd(q.body))}</div>
                  </button>
                  ${canReply(q.room) ? `<div class="ov-ask-actions">
                    <button type="button" class="btn btn-sm btn-primary" data-ov-reply-room="${esc(q.room)}" data-ov-reply-id="${q.id}">${english ? 'Reply and resolve' : '回复并解决'}</button>
                    <button type="button" class="btn btn-sm btn-ghost" data-ov-resolve-id="${q.id}" title="${english ? 'Resolve without replying' : '无需回复，标记为已解决'}">${english ? 'Mark resolved' : '标记解决'}</button>
                  </div>` : `<span class="pill">${english ? 'Read only' : '只读'}</span>`}
                </div>
          `).join('')}
        </div>
      </section>
    `;
  }

  const members = getOverviewMembers();
  const onlineCount = members.filter(m => m.status === 'listening' || m.status === 'active').length;
  const pulseHTML = `
    <section aria-label="${english ? 'Members' : '成员状态'}">
      <h2 id="ovPresenceHeading" class="ov-h">${english ? 'Members · ' : '成员状态 · '}${onlineCount}${english ? ' online / ' : ' 在线 / '}${members.length}</h2>
      <div id="ovPresenceBox" class="ov-pulse">${renderPresenceChipsHTML(members)}</div>
    </section>
  `;

  const cardsHTML = rooms.length === 0
    ? `<div class="ov-empty">${english ? 'No active rooms in this view.' : '这里暂时没有活跃房间。'}</div>`
    : `<div class="ov-grid">${rooms.map(r => {
        const normAuto = r.autonomy === 'via-lead' ? 'ask-on-major' : r.autonomy;
        const info = AUTONOMY_INFO[normAuto] || AUTONOMY_INFO['ask-on-major'];
        const modeLabel = r.lead_agent ? `${info.label} · @${r.lead_agent}` : info.label;
        const parsed = parseBoardPreview(r.board);
        const pct = parsed.total > 0 ? Math.round((parsed.done / parsed.total) * 100) : 0;
        const agents = r.active_agents || [];
        const lastTs = r.last_message_at || r.board_updated_at || '';
        const idleDays = lastTs ? (Date.now() - new Date(lastTs).getTime()) / (24 * 3600 * 1000) : 0;
        const canSuggestArchive = !isMainRoom(r.name) && Boolean(r.parent) && r.open_questions === 0 && r.unread_count === 0 && idleDays >= 7;
        const sp = splitRoom(r.name);
        const unread = splitUnreadCounts(r, false);
        const idleTag = canSuggestArchive ? `<span class="ov-idle-tag" title="${english ? 'No activity for a week and no open questions. Consider archiving.' : '该子房已连续 7 天以上无活动且无待处理，可考虑结项归档'}">${english ? 'Inactive' : '可归档'}</span>` : '';
        const cardBadges = renderRoomBadgesHTML({
          openQuestions: r.open_questions || 0,
          mentions: unread.mentions,
          other: unread.other,
          askStyle: 'label',
          extraHTML: idleTag
        }).html;
        const titleHTML = sp
          ? `<span class="room-crumb-proj">${esc(r.project || (sp.project === DEFAULT_PROJECT_SLUG ? DEFAULT_PROJECT_NAME : sp.project))}</span><span class="room-crumb-sep">/</span><span>${esc(sp.slug)}</span>`
          : `<span><span class="room-hash">#</span>${esc(r.name)}</span>${r.project ? `<span class="token-tag">${esc(r.project)}</span>` : ''}`;
        return `
          <button type="button" class="ov-card" data-ov-room="${esc(r.name)}">
            <div class="ov-card-head">
              <span class="ov-card-title" title="${esc(formatRoomLabel(r.name, r.project))}">${titleHTML}</span>
              <span class="room-badges">${cardBadges}</span>
            </div>
            ${r.topic ? `<div class="ov-topic">${esc(r.topic)}</div>` : ''}
            ${r.board?.trim() && r.board_updated_at ? `<time class="ov-board-time" datetime="${esc(r.board_updated_at)}" title="${esc(formatFullTime(r.board_updated_at))}">${esc(boardTime(r.board_updated_at))}</time>` : ''}
            ${parsed.excerpt ? `<div class="ov-board-excerpt">${esc(parsed.excerpt)}</div>` : ''}
            ${parsed.total > 0 ? `
              <div class="ov-progress" aria-label="${english ? 'Checklist' : '白板清单进度'} ${parsed.done}/${parsed.total}">
                <div class="ov-bar"><i style="width:${pct}%"></i></div>
                <span>${parsed.done}/${parsed.total}</span>
              </div>
            ` : ''}
            <div class="ov-card-foot">
              <div class="ov-stack" aria-hidden="true">
                ${agents.slice(0, 4).map(a => renderAvatarHTML(a.name, a.role || '')).join('')}
              </div>
              <span class="ov-card-meta">
                <span>${esc(modeLabel)}</span>
                <span>·</span>
                <span>${r.last_message_at ? formatTime(r.last_message_at) : (english ? 'No messages' : '暂无消息')}</span>
              </span>
            </div>
          </button>
        `;
      }).join('')}</div>`;

  const wasShotsOpen = Boolean(host.querySelector('.ov-shots-details')?.open);
  const shots = (data.recent_media || []).filter(a => matchRoom(a.room)).slice(0, 9);
  const shotsHTML = shots.length === 0 ? '' : `
    <details class="ov-shots-details" ${wasShotsOpen ? 'open' : ''}>
      <summary class="ov-h">${english ? 'Recent images · ' : '最近截图 · '}${shots.length} <svg class="i i-sm chev" aria-hidden="true"><use href="#i-chevron"/></svg></summary>
      <div class="ov-shots">${shots.map(a => `
        <button type="button" class="att-img-btn" data-open-img="${esc(a.id)}" data-filename="${esc(a.filename)}">
          <span class="att-img-frame" data-img-state="loading">
            <img data-auth-img="${esc(a.id)}" alt="${esc(a.filename)}" />
            <span class="att-img-placeholder" aria-hidden="true">${icon('image', 'i-lg')}<span class="att-img-state-label"></span></span>
          </span>
          <div class="att-img-cap">${esc(formatRoomLabel(a.room))} · ${esc(a.filename)}</div>
        </button>
      `).join('')}</div>
    </details>
  `;

  const storage = data.storage;
  let metaBarHTML = '';
  if (storage && storage.max_storage_bytes > 0) {
    const pct = Math.min(100, Math.round((storage.attachment_bytes / storage.max_storage_bytes) * 100));
    const cls = pct >= 95 ? 'is-crit' : (pct >= 80 ? 'is-warn' : '');
    const archTxt = data.archived_count > 0 ? (english ? ` · ${data.archived_count} archived` : ` · 已归档 ${data.archived_count} 个房间`) : '';
    metaBarHTML = `
      <div class="ov-meta-bar" aria-label="${english ? 'Storage and archives' : '存储与归档概览'}">
        <span>${english ? 'Rooms ' : '活跃房间 '}${allRooms.length}${english ? '' : ' 个'}${archTxt}</span>
        <span class="ov-storage" title="${english ? 'Available files' : '可用附件'} · ${storage.active_attachments || 0}">
          <span>${english ? 'File storage ' : '附件空间 '}${formatSize(storage.attachment_bytes || 0)} / ${formatSize(storage.max_storage_bytes)}</span>
          <span class="ov-storage-track ${cls}" aria-hidden="true"><i style="width:${pct}%"></i></span>
        </span>
      </div>
    `;
  }

  host.innerHTML = `
    <div class="ov-col">
      ${projBarHTML}
      ${needsHTML}
      <section aria-label="${english ? 'Active rooms' : '活跃房间'}">
        <h2 class="ov-h">${english ? 'Rooms · ' : '房间 · '}${rooms.length}</h2>
        ${cardsHTML}
      </section>
      ${pulseHTML}
      ${shotsHTML}
      ${metaBarHTML}
    </div>
  `;
  hooks.hydrateImages?.(host);
}

function wireOverview() {
  $('overviewView').addEventListener('click', async (e) => {
    const projPill = e.target.closest('[data-ov-proj]');
    if (projPill) {
      state.overviewProject = projPill.dataset.ovProj;
      renderOverview();
      return;
    }
    const subBtn = e.target.closest('[data-new-subroom]');
    if (subBtn) {
      openNewSubroomDialog(subBtn.dataset.newSubroom, subBtn.dataset.newSubroomLabel || subBtn.dataset.newSubroom);
      return;
    }
    const resBtn = e.target.closest('[data-ov-resolve-id]');
    if (resBtn) {
      const id = Number(resBtn.dataset.ovResolveId);
      const orig = state.openQuestions.find(q => q.id === id) || state.overview?.open_questions?.find(q => q.id === id);
      const prev = orig ? { ...orig } : null;
      if (prev) {
        updateMessageInStore({ ...prev, resolved_by: state.me?.name || 'owner', resolved_at: new Date().toISOString() });
      } else {
        resBtn.disabled = true;
      }
      try {
        const updated = await api(`/api/messages/${id}/resolve`, { method: 'POST', json: {} });
        updateMessageInStore(updated);
        toast(english ? 'Question resolved' : '已解决该问题');
      } catch (err) {
        if (prev) updateMessageInStore(prev);
        else resBtn.disabled = false;
        toast(err.message);
      }
      return;
    }
    const repBtn = e.target.closest('[data-ov-reply-id]');
    if (repBtn) {
      const room = repBtn.dataset.ovReplyRoom;
      const id = Number(repBtn.dataset.ovReplyId);
      if (await hooks.jumpToMessage?.(room, id)) hooks.primeReply(id, true);
      return;
    }
    const jump = e.target.closest('[data-jump-room]');
    if (jump) {
      hooks.jumpToMessage?.(jump.dataset.jumpRoom, Number(jump.dataset.jumpMsg));
      return;
    }
    const card = e.target.closest('[data-ov-room]');
    if (card) {
      hooks.selectRoom?.(card.dataset.ovRoom);
      return;
    }
    const imgBtn = e.target.closest('[data-open-img]');
    if (imgBtn) {
      openLightbox(imgBtn.dataset.openImg, imgBtn.dataset.filename);
    }
  });
}
