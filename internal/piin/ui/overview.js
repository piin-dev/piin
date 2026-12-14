// Inbox-first Overview dashboard: BoA-first project grouping, asks triage, live presence patched in place,
// active workflow cards, recent decisions, and collapsible screenshots.

import {
  $, DEFAULT_PROJECT_SLUG, DEFAULT_PROJECT_NAME, AUTONOMY_INFO, state, caps,
  projectSlug, splitRoom, isMainRoom, formatRoomLabel, api, toast
} from './state.js';
import { esc, icon, stripMd, colorFor, formatTime, formatFullTime, formatLastSeen, formatSize, setHTMLIfChanged } from './markdown.js';
import { openLightbox, openNewSubroomDialog } from './dialogs.js';
import { updateMessageInStore } from './store.js';

let hooks = {};
export function initOverview(h) {
  hooks = h;
  wireOverview();
}

function parseBoardSummary(board) {
  const text = String(board || '');
  const kvs = [];
  const kvRe = /^\s*[-*]\s*\*\*(Manager|Phase|Stage|Goal|当前\s*Manager|阶段|目标)\*\*\s*[:：]\s*(.+)$/i;
  let total = 0, done = 0;
  for (const line of text.split(/\r?\n/)) {
    const m = line.match(kvRe);
    if (m && kvs.length < 3) {
      kvs.push({ key: m[1].replace(/^当前\s*/, ''), val: m[2].replace(/[`*_]/g, '').trim() });
    }
    if (/^\s*[-*]\s*\[[xX]\]\s+/.test(line)) { total++; done++; }
    else if (/^\s*[-*]\s*\[\s\]\s+/.test(line)) { total++; }
  }
  return { kvs, total, done };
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
    return `<span class="ov-empty ov-empty-inline">当前暂无可见成员</span>`;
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
        tag = '蹲守中';
        tagCls = 'room-tag is-live';
      }
    } else if (isActive) {
      tag = '刚刚活跃';
      tagCls = 'room-tag is-active';
    }
    const roleHint = m.role === 'human' ? '人类' : 'Agent';
    const lastHint = m.last_seen ? ` · 上次在线 ${formatFullTime(m.last_seen)}` : '';
    const title = `${m.name} (${roleHint}) · ${isListen ? '蹲守中' : (isActive ? '刚刚活跃' : '离线')}${lastHint}`;
    return `
      <span class="ov-agent ${isOffline ? 'is-offline' : ''}" title="${esc(title)}">
        <span class="avatar" style="background:${colorFor(m.name)}" aria-hidden="true">${esc(m.name.slice(0, 2))}</span>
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
  if (heading) heading.textContent = `成员状态 · ${onlineCount} 在线 / ${list.length}`;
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
    <div class="ov-proj-bar" role="group" aria-label="按项目筛选">
      <div class="ov-proj-pills">
        <button type="button" class="ov-proj-pill" data-ov-proj="" aria-pressed="${state.overviewProject === '' ? 'true' : 'false'}">全部项目 (${allRooms.length})</button>
        ${projBuckets.map(b => {
          const label = b === '__general__' ? '通用' : (labelBySlug.get(b) || b);
          const cnt = allRooms.filter(r => (roomProjSlug(r) || '__general__') === b).length;
          return `<button type="button" class="ov-proj-pill" data-ov-proj="${esc(b)}" aria-pressed="${state.overviewProject === b ? 'true' : 'false'}">${esc(label)} (${cnt})</button>`;
        }).join('')}
      </div>
      ${activeRealSlug && caps().create ? `
        <div class="ov-proj-actions">
          <button type="button" class="btn btn-sm" data-new-subroom="${esc(activeRealSlug)}" data-new-subroom-label="${esc(activeRealLabel)}">${icon('plus', 'i-sm')}<span>新建子房间</span></button>
        </div>
      ` : ''}
    </div>
  `;

  const asks = (data.open_questions || []).filter(q => matchRoom(q.room));
  let needsHTML = '';
  if (asks.length === 0) {
    needsHTML = `
      <section class="ov-inbox-clear" aria-label="收件箱状态">
        ${icon('check-circle', 'i-sm glyph-dec')}
        <span>当前没有待你拍板的提问，各项目 Agent 正在按既定自主度推进。</span>
      </section>
    `;
  } else {
    const askGroups = new Map();
    for (const q of asks) {
      const pk = bucketForName(q.room);
      if (!askGroups.has(pk)) askGroups.set(pk, []);
      askGroups.get(pk).push(q);
    }
    const gKeys = Array.from(askGroups.keys()).sort((a, b) => {
      if (a === DEFAULT_PROJECT_SLUG) return -1;
      if (b === DEFAULT_PROJECT_SLUG) return 1;
      if (a === '__general__') return 1;
      if (b === '__general__') return -1;
      return (labelBySlug.get(a) || a).localeCompare(labelBySlug.get(b) || b);
    });
    needsHTML = `
      <section aria-label="待你拍板">
        <h2 class="ov-h">待你拍板 · ${asks.length}</h2>
        <div class="ov-inbox-list">
          ${gKeys.map(gk => {
            const label = gk === '__general__' ? '通用' : (labelBySlug.get(gk) || gk);
            const list = askGroups.get(gk);
            return `
              ${gKeys.length > 1 ? `<div class="ov-inbox-group-label">${esc(label)}</div>` : ''}
              ${list.map(q => `
                <div class="ov-ask-row">
                  <button type="button" class="ov-ask-main" data-jump-room="${esc(q.room)}" data-jump-msg="${q.id}">
                    <div class="needs-meta">
                      <span><strong>${esc(formatRoomLabel(q.room, byName.get(q.room)?.project || ''))}</strong> · ${esc(q.author)}</span>
                      <time datetime="${esc(q.created_at)}">${formatTime(q.created_at)}</time>
                    </div>
                    <div class="ov-ask-body">${esc(stripMd(q.body))}</div>
                  </button>
                  <div class="ov-ask-actions">
                    <button type="button" class="btn btn-sm btn-primary" data-ov-reply-room="${esc(q.room)}" data-ov-reply-id="${q.id}" data-ov-reply-author="${esc(q.author)}">去回复</button>
                    <button type="button" class="btn btn-sm btn-ghost" data-ov-resolve-id="${q.id}" title="直接标为已解决">已解决</button>
                  </div>
                </div>
              `).join('')}
            `;
          }).join('')}
        </div>
      </section>
    `;
  }

  const members = getOverviewMembers();
  const onlineCount = members.filter(m => m.status === 'listening' || m.status === 'active').length;
  const pulseHTML = `
    <section aria-label="成员状态">
      <h2 id="ovPresenceHeading" class="ov-h">成员状态 · ${onlineCount} 在线 / ${members.length}</h2>
      <div id="ovPresenceBox" class="ov-pulse">${renderPresenceChipsHTML(members)}</div>
    </section>
  `;

  const cardsHTML = rooms.length === 0
    ? `<div class="ov-empty">还没有房间，点左侧「+」创建一个项目。</div>`
    : `<div class="ov-grid">${rooms.map(r => {
        const normAuto = r.autonomy === 'via-lead' ? 'ask-on-major' : r.autonomy;
        const info = AUTONOMY_INFO[normAuto] || AUTONOMY_INFO['ask-on-major'];
        const modeLabel = r.lead_agent ? `${info.label} · @${r.lead_agent}` : info.label;
        const parsed = parseBoardSummary(r.board);
        const pct = parsed.total > 0 ? Math.round((parsed.done / parsed.total) * 100) : 0;
        const agents = r.active_agents || [];
        const lastTs = r.last_message_at || r.board_updated_at || '';
        const idleDays = lastTs ? (Date.now() - new Date(lastTs).getTime()) / (24 * 3600 * 1000) : 0;
        const canSuggestArchive = !isMainRoom(r.name) && Boolean(r.parent) && r.open_questions === 0 && r.unread_count === 0 && idleDays >= 7;
        const sp = splitRoom(r.name);
        const titleHTML = sp
          ? `<span class="room-crumb-proj">${esc(r.project || (sp.project === DEFAULT_PROJECT_SLUG ? DEFAULT_PROJECT_NAME : sp.project))}</span><span class="room-crumb-sep">/</span><span>${esc(sp.slug)}</span>`
          : `<span><span class="room-hash">#</span>${esc(r.name)}</span>${r.project ? `<span class="token-tag">${esc(r.project)}</span>` : ''}`;
        return `
          <button type="button" class="ov-card" data-ov-room="${esc(r.name)}">
            <div class="ov-card-head">
              <span class="ov-card-title">${titleHTML}</span>
              <span class="room-badges">
                ${r.unread_count > 0 ? `<span class="pill pill-accent">${r.unread_count}</span>` : ''}
                ${r.open_questions > 0 ? `<span class="pill pill-ask">${r.open_questions} 待拍板</span>` : ''}
                ${canSuggestArchive ? `<span class="ov-idle-tag" title="该子房已连续 7 天以上无活动且无待拍板，可考虑结项归档">可归档</span>` : ''}
              </span>
            </div>
            ${r.topic ? `<div class="ov-topic">${esc(r.topic)}</div>` : ''}
            ${parsed.kvs.length > 0 ? `
              <dl class="ov-kv">
                ${parsed.kvs.map(kv => `<dt>${esc(kv.key)}</dt><dd>${esc(kv.val)}</dd>`).join('')}
              </dl>
            ` : ''}
            ${parsed.total > 0 ? `
              <div class="ov-progress" aria-label="白板清单进度 ${parsed.done}/${parsed.total}">
                <div class="ov-bar"><i style="width:${pct}%"></i></div>
                <span>${parsed.done}/${parsed.total}</span>
              </div>
            ` : ''}
            <div class="ov-card-foot">
              <div class="ov-stack" aria-hidden="true">
                ${agents.slice(0, 4).map(a => `<span class="avatar" style="background:${colorFor(a.name)}">${esc(a.name.slice(0, 2))}</span>`).join('')}
              </div>
              <span class="ov-card-meta">
                <span>${esc(modeLabel)}</span>
                <span>·</span>
                <span>${r.last_message_at ? formatTime(r.last_message_at) : (r.board_rev > 0 ? `rev ${r.board_rev}` : '空闲')}</span>
              </span>
            </div>
          </button>
        `;
      }).join('')}</div>`;

  const decisions = (data.recent_decisions || []).filter(d => matchRoom(d.room)).slice(0, 8);
  const decHTML = decisions.length === 0
    ? `<div class="ov-empty">暂无已记为 decision 的决议。</div>`
    : `<ol class="ov-decisions">${decisions.map(d => `
        <li>
          <button type="button" class="ov-dec-btn" data-jump-room="${esc(d.room)}" data-jump-msg="${d.id}">
            <div class="ov-dec-meta">${esc(formatRoomLabel(d.room, byName.get(d.room)?.project || ''))} · ${esc(d.author)} · <time class="msg-time" datetime="${esc(d.created_at)}">${formatTime(d.created_at)}</time></div>
            <div class="ov-dec-body">${esc(stripMd(d.body))}</div>
          </button>
        </li>
      `).join('')}</ol>`;

  const wasShotsOpen = Boolean(host.querySelector('.ov-shots-details')?.open);
  const shots = (data.recent_media || []).filter(a => matchRoom(a.room)).slice(0, 9);
  const shotsHTML = shots.length === 0 ? '' : `
    <details class="ov-shots-details" ${wasShotsOpen ? 'open' : ''}>
      <summary class="ov-h">最近截图 · ${shots.length} <svg class="i i-sm chev" aria-hidden="true"><use href="#i-chevron"/></svg></summary>
      <div class="ov-shots">${shots.map(a => `
        <button type="button" class="att-img-btn" data-open-img="${esc(a.id)}" data-filename="${esc(a.filename)}">
          <img data-auth-img="${esc(a.id)}" alt="${esc(a.filename)}" />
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
    const archTxt = data.archived_count > 0 ? ` · 已归档 ${data.archived_count} 个历史房（Ctrl+K 仍可检索）` : '';
    metaBarHTML = `
      <div class="ov-meta-bar" aria-label="存储与归档概览">
        <span>活跃房间 ${allRooms.length} 个${archTxt}</span>
        <span class="ov-storage" title="活跃附件 ${storage.active_attachments || 0} 个">
          <span>附件空间 ${formatSize(storage.attachment_bytes || 0)} / ${formatSize(storage.max_storage_bytes)}</span>
          <span class="ov-storage-track ${cls}" aria-hidden="true"><i style="width:${pct}%"></i></span>
        </span>
      </div>
    `;
  }

  host.innerHTML = `
    <div class="ov-col">
      ${metaBarHTML}
      ${projBarHTML}
      ${needsHTML}
      ${pulseHTML}
      <section aria-label="活跃房间">
        <h2 class="ov-h">房间 · ${rooms.length}</h2>
        ${cardsHTML}
      </section>
      <section aria-label="最近决议">
        <h2 class="ov-h">最近决议</h2>
        ${decHTML}
      </section>
      ${shotsHTML}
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
      resBtn.disabled = true;
      try {
        const updated = await api(`/api/messages/${id}/resolve`, { method: 'POST', json: {} });
        updateMessageInStore(updated);
        toast('已标为已解决');
      } catch (err) {
        resBtn.disabled = false;
        toast(err.message);
      }
      return;
    }
    const repBtn = e.target.closest('[data-ov-reply-id]');
    if (repBtn) {
      const room = repBtn.dataset.ovReplyRoom;
      const id = Number(repBtn.dataset.ovReplyId);
      const author = repBtn.dataset.ovReplyAuthor;
      await hooks.jumpToMessage?.(room, id);
      hooks.primeAskReply?.(id, author, true);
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
