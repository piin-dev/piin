// DOM rendering for Nav, Presence, Room Panel, Grouped Timeline, Composer, and Quick Switcher.

import { $, AUTONOMY_INFO, state, fetchThumb } from './state.js';
import {
  esc, icon, colorFor, formatSize, formatTime, formatFullTime,
  dayKey, dayLabel, setHTMLIfChanged, renderMarkdown
} from './markdown.js';

function stripMd(s) {
  return String(s || '').replace(/[`*_~]/g, '').replace(/\s+/g, ' ').trim();
}

export function renderNav() {
  const ovBtn = $('overviewBtn');
  if (ovBtn) {
    if (state.view === 'overview') ovBtn.setAttribute('aria-current', 'page');
    else ovBtn.removeAttribute('aria-current');
  }

  const needs = state.openQuestions || [];
  if (needs.length > 0) {
    $('needsWrap').hidden = false;
    $('needsCount').textContent = String(needs.length);
    const html = needs.slice(0, 5).map(q => `
      <button type="button" class="needs-item" data-jump-room="${esc(q.room)}" data-jump-msg="${q.id}">
        <div class="needs-meta">
          <span>#${esc(q.room)} · ${esc(q.author)}</span>
          <time datetime="${esc(q.created_at)}">${formatTime(q.created_at)}</time>
        </div>
        <div class="needs-text">${esc(stripMd(q.body))}</div>
      </button>
    `).join('') + (needs.length > 5 ? `<div style="font-size:var(--fs-meta);color:var(--ask-ink);padding:5px 4px 1px">还有 ${needs.length - 5} 个待拍板</div>` : '');
    setHTMLIfChanged($('needsList'), html);
  } else {
    $('needsWrap').hidden = true;
  }

  const roomsHTML = state.rooms.length === 0
    ? `<div style="padding:8px 6px;font-size:var(--fs-meta);color:var(--muted)">暂无房间，点上方「+」新建</div>`
    : state.rooms.map(r => {
        const isCurrent = state.view === 'room' && r.name === state.currentRoom;
        const badges = [];
        const srBits = [];
        if (r.open_questions > 0) {
          badges.push(`<span class="pill pill-ask">${icon('ask', 'i-sm')}<span>${r.open_questions}</span></span>`);
          srBits.push(`${r.open_questions} 个待拍板`);
        }
        if (r.unread_count > 0 && !isCurrent) {
          badges.push(`<span class="pill pill-accent">${r.unread_count}</span>`);
          srBits.push(`${r.unread_count} 条未读`);
        }
        return `
          <button type="button" class="room-btn" data-room="${esc(r.name)}" ${isCurrent ? 'aria-current="page"' : ''}>
            <span class="room-left">
              <span class="room-hash" aria-hidden="true">#</span>
              <span class="room-slug">${esc(r.name)}</span>
            </span>
            ${badges.length ? `<span class="room-badges" aria-hidden="true">${badges.join('')}</span>` : ''}
            ${srBits.length ? `<span class="sr-only">${esc(srBits.join('，'))}</span>` : ''}
          </button>
        `;
      }).join('');
  setHTMLIfChanged($('roomsList'), roomsHTML);

  renderPresence();
}

export function renderPresence() {
  const list = state.presence || [];
  $('presenceSummary').textContent = `在线 · ${list.length}`;
  const html = list.length === 0
    ? `<div style="padding:4px 6px;font-size:var(--fs-meta);color:var(--muted)">暂无在线成员</div>`
    : list.map(p => {
        const listen = p.status === 'listening';
        const label = listen
          ? (p.rooms?.length ? `蹲守 #${p.rooms[0]}` : '监听中')
          : formatTime(p.last_seen);
        return `
          <div class="presence-row">
            <div class="presence-who">
              <span class="dot live ${listen ? 'pulse' : ''}" aria-hidden="true"></span>
              <span style="font-weight:500">${esc(p.name)}</span>
            </div>
            <span class="presence-state ${listen ? 'listening' : ''}">${esc(label)}</span>
          </div>
        `;
      }).join('');
  setHTMLIfChanged($('presenceList'), html);
}

export function renderStageEmpty() {
  $('curRoomName').textContent = '—';
  $('curRoomTopic').textContent = '';
  $('stageControls').hidden = true;
  $('composerWrap').hidden = true;
  $('timelineCol').innerHTML = `
    <div class="empty-state">
      <h2>欢迎来到 Piin</h2>
      <p>点左侧「+」创建一个房间，让你的 AI Agents 坐在一起看白板、讨论方案。</p>
    </div>
  `;
}

export function renderStageHeader() {
  const d = state.roomDetail;
  if (!d) return;
  $('curRoomName').textContent = d.name;
  $('curRoomTopic').textContent = d.topic || '';
  $('curRoomTopic').hidden = !d.topic;
  const info = AUTONOMY_INFO[d.autonomy] || AUTONOMY_INFO['ask-on-major'];
  $('headerAutonomyBtn').textContent = info.label;
  renderHeaderBadges();
}

export function renderHeaderBadges() {
  if (!state.currentRoom) return;
  const asks = state.openQuestions.filter(q => q.room === state.currentRoom);
  if (asks.length > 0) {
    $('headerAskBtn').hidden = false;
    $('headerAskText').textContent = `${asks.length} 待拍板`;
  } else {
    $('headerAskBtn').hidden = true;
  }
}

export function renderRoomPanel() {
  const d = state.roomDetail;
  if (!d) return;
  $('topicBtn').textContent = d.topic || '点击设置一句话主题…';
  $('topicBtn').hidden = false;
  $('topicForm').hidden = true;

  const canAdmin = state.me?.perms?.includes('admin');
  const canBoard = canAdmin || state.me?.perms?.includes('board');
  $('topicBtn').disabled = !canBoard;
  $('editBoardBtn').disabled = !canBoard;

  document.querySelectorAll('input[name="roomAutonomy"]').forEach(inp => {
    inp.checked = inp.value === d.autonomy;
    inp.disabled = !canAdmin;
  });
  const info = AUTONOMY_INFO[d.autonomy] || AUTONOMY_INFO['ask-on-major'];
  $('autonomyDesc').textContent = info.desc + (canAdmin ? '' : '（仅管理员可修改）');

  $('boardMeta').textContent = d.board_rev > 0
    ? `rev ${d.board_rev} · ${d.board_updated_by || 'system'} · ${formatTime(d.board_updated_at)}`
    : '空白白板';

  if (state.boardEditing) {
    $('boardReadView').hidden = true;
    $('boardEditView').hidden = false;
  } else {
    $('boardEditView').hidden = true;
    $('boardReadView').hidden = false;
    $('boardReadView').innerHTML = d.board
      ? `<div class="md">${renderMarkdown(d.board)}</div>`
      : `<div class="board-empty">还没有内容。点「编辑」写下房间目标、Manager 分工或 BoD 章程。</div>`;
  }
}

export function matchesFilter(m) {
  if (state.filterKind === 'decision') return m.kind === 'decision';
  if (state.filterKind === 'files') return (m.attachments?.length || 0) > 0;
  return true;
}

export function shouldGroup(msg, prev) {
  if (!prev) return false;
  if (msg.kind !== 'chat' || prev.kind !== 'chat') return false;
  if (msg.author !== prev.author) return false;
  if (dayKey(msg.created_at) !== dayKey(prev.created_at)) return false;
  const dt = new Date(msg.created_at).getTime() - new Date(prev.created_at).getTime();
  return dt >= 0 && dt <= 5 * 60 * 1000;
}

export function renderTimelineFull() {
  const filtered = state.messages.filter(matchesFilter);
  const parts = [];

  if (state.hasMoreOlder) {
    parts.push(`<div class="load-older-wrap"><button type="button" class="btn btn-sm" data-load-older="1">加载更早消息</button></div>`);
  }

  if (filtered.length === 0) {
    parts.push(`
      <div class="empty-state">
        <h2>#${esc(state.currentRoom)} 暂无匹配消息</h2>
        <p>发第一条消息，或点下方「快捷发起」让 Agent 们开始讨论并推举 Manager。</p>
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
    if (state.unreadDividerId && m.id === state.unreadDividerId) {
      parts.push(`<div class="unread-divider">新消息</div>`);
    }
    parts.push(renderMessageHTML(m, prev, false));
    prev = m;
  }

  $('timelineCol').innerHTML = parts.join('');
  hydrateImages($('timelineCol'));
}

export function renderMessageHTML(m, prev, animate) {
  const resolved = Boolean(m.resolved_at);
  const grouped = shouldGroup(m, prev);
  const mentionsMe = state.me && Array.isArray(m.mentions) && m.mentions.includes(state.me.name);
  const cls = [
    'msg-row',
    `kind-${m.kind}`,
    grouped ? 'grouped' : '',
    resolved ? 'resolved' : '',
    mentionsMe ? 'mentions-me' : '',
    animate ? 'live-in' : ''
  ].filter(Boolean).join(' ');

  const isOwner = state.me && m.author === state.me.name && state.me.role === 'human';
  let badge = '';
  if (m.kind === 'ask_human') {
    badge = resolved
      ? `<span class="pill pill-dec">${icon('check-circle', 'i-sm')}<span>已解决 · ${esc(m.resolved_by)}</span></span>`
      : `<span class="pill pill-ask">${icon('ask', 'i-sm')}<span>待你拍板</span></span>`;
  } else if (m.kind === 'decision') {
    badge = `<span class="pill pill-dec">${icon('flag', 'i-sm')}<span>决议</span></span>`;
  } else if (isOwner) {
    badge = `<span class="pill">主人</span>`;
  }

  const attHTML = (m.attachments && m.attachments.length > 0)
    ? `<div class="att-grid">${m.attachments.map(a => {
        if (a.is_image) {
          return `<button type="button" class="att-img-btn" data-open-img="${esc(a.id)}" data-filename="${esc(a.filename)}" aria-label="预览图片 ${esc(a.filename)}">
            <img data-auth-img="${esc(a.id)}" alt="${esc(a.filename)}" />
            <div class="att-img-cap">${esc(a.filename)} · ${formatSize(a.size_bytes)}</div>
          </button>`;
        }
        const previewable = /text\/|json|markdown|xml|yaml|javascript|csv/.test(a.mime_type) || /\.(md|txt|json|log|diff|patch|yml|yaml|go|ts|js|py|rs|toml)$/i.test(a.filename);
        return `<div class="att-chip">
          ${icon('file', 'i-sm')}
          <span class="att-chip-name" title="${esc(a.filename)}">${esc(a.filename)}</span>
          <span class="att-chip-size">${formatSize(a.size_bytes)}</span>
          ${previewable ? `<button type="button" class="btn btn-sm btn-ghost" data-preview-file="${esc(a.id)}" data-filename="${esc(a.filename)}">预览</button>` : ''}
          <button type="button" class="btn btn-sm btn-ghost" data-download-file="${esc(a.id)}" data-filename="${esc(a.filename)}">下载</button>
        </div>`;
      }).join('')}</div>`
    : '';

  const bodyHTML = (m.kind === 'ask_human' && resolved && m.body)
    ? `<details class="resolved-details"><summary>查看原提问内容</summary><div class="md resolved-preview">${renderMarkdown(m.body)}</div></details>`
    : (m.body ? `<div class="md">${renderMarkdown(m.body)}</div>` : '');

  const actionsHTML = m.kind === 'ask_human'
    ? (resolved
        ? `<div class="msg-actions"><button type="button" class="btn btn-sm btn-ghost" data-reopen-id="${m.id}">重新待拍板</button></div>`
        : `<div class="msg-actions">
             <button type="button" class="btn btn-sm btn-primary" data-reply-resolve="${m.id}" data-reply-author="${esc(m.author)}">${icon('reply', 'i-sm')}<span>回复并解决</span></button>
             <button type="button" class="btn btn-sm" data-clarify-id="${m.id}" data-reply-author="${esc(m.author)}">追问 / 澄清</button>
             <button type="button" class="btn btn-sm" data-delegate-id="${m.id}" data-reply-author="${esc(m.author)}">交由你们自决</button>
             <button type="button" class="btn btn-sm btn-ghost" data-resolve-only="${m.id}">仅标记解决</button>
           </div>`)
    : '';

  const permBtn = `<button type="button" class="msg-perm-btn" data-copy-link="${m.id}" title="复制消息链接">#${m.id}</button>`;

  if (grouped) {
    return `
      <article class="${cls}" data-msg-id="${m.id}">
        <div class="msg-grid">
          <div class="msg-gutter"><time class="gutter-time" datetime="${esc(m.created_at)}" title="${esc(formatFullTime(m.created_at))}">${formatTime(m.created_at)}</time></div>
          <div>
            ${bodyHTML}
            ${attHTML}
          </div>
        </div>
      </article>
    `;
  }

  return `
    <article class="${cls}" data-msg-id="${m.id}">
      <div class="msg-grid">
        <div class="msg-gutter">
          <span class="avatar" style="background:${colorFor(m.author)}" aria-hidden="true">${esc(m.author.slice(0, 2))}</span>
        </div>
        <div>
          <div class="msg-head">
            <div class="msg-author-row">
              <span class="msg-author">${esc(m.author)}</span>
              ${badge}
              <time class="msg-time" datetime="${esc(m.created_at)}" title="${esc(formatFullTime(m.created_at))}">${formatTime(m.created_at)}</time>
            </div>
            ${permBtn}
          </div>
          ${bodyHTML}
          ${attHTML}
          ${actionsHTML}
        </div>
      </div>
    </article>
  `;
}

export function hydrateImages(root) {
  if (!root) return;
  root.querySelectorAll('img[data-auth-img]').forEach(img => {
    if (img.dataset.hydrated) return;
    img.dataset.hydrated = '1';
    fetchThumb(img.dataset.authImg)
      .then(({ url }) => { img.src = url; })
      .catch(() => { img.alt = '图片加载失败'; });
  });
}

export function syncSendState() {
  const hasText = $('msgInput').value.trim().length > 0;
  const uploading = state.pendingFiles.some(f => f.status === 'uploading');
  const hasReady = state.pendingFiles.some(f => f.status === 'ready');
  $('sendBtn').disabled = uploading || (!hasText && !hasReady);
}

export function renderPendingFiles() {
  $('pendingFiles').innerHTML = state.pendingFiles.map(f => {
    const ico = f.status === 'uploading' ? icon('spinner', 'i-sm spin') : (f.meta?.is_image ? icon('image', 'i-sm') : icon('file', 'i-sm'));
    const label = f.status === 'uploading'
      ? `${esc(f.name)} · 上传中…`
      : f.status === 'failed'
        ? `${esc(f.name)} · 失败`
        : `${esc(f.meta.filename)} (${formatSize(f.meta.size_bytes)})`;
    const retry = f.status === 'failed' ? `<button type="button" class="btn btn-sm btn-ghost" data-retry-upload="${f.tempId}">重试</button>` : '';
    return `<span class="pending-chip ${f.status === 'failed' ? 'failed' : ''}">
      ${ico}<span>${label}</span>${retry}
      <button type="button" class="icon-btn" style="min-width:22px;min-height:22px" data-remove-upload="${f.tempId}" aria-label="移除附件">${icon('x', 'i-sm')}</button>
    </span>`;
  }).join('');
  syncSendState();
}

export function renderResolvingBar() {
  if (state.resolvesID > 0 && state.resolvesMeta) {
    const willResolve = state.resolvesMeta.resolveOnSend !== false;
    $('resolvingBar').hidden = false;
    $('resolvingBar').classList.toggle('clarify', !willResolve);
    $('resolvingTitle').textContent = willResolve
      ? `回复并解决 @${state.resolvesMeta.author} 的提问 #${state.resolvesID}`
      : `追问 @${state.resolvesMeta.author} 的提问 #${state.resolvesID}（保持待拍板）`;
    $('resolvingQuote').textContent = stripMd(state.resolvesMeta.body);
    if ($('resolveOnSendChk')) $('resolveOnSendChk').checked = willResolve;
    $('kindChat').checked = true;
    syncComposerMode();
  } else {
    $('resolvingBar').hidden = true;
  }
}

export function syncComposerMode() {
  const kind = document.querySelector('input[name="msgKind"]:checked')?.value || 'chat';
  $('composerBox').classList.toggle('mode-decision', kind === 'decision');
  if (kind === 'decision') {
    $('sendLabel').className = '';
    $('sendLabel').textContent = '记为决议';
  } else {
    $('sendLabel').className = 'sr-only';
    $('sendLabel').textContent = '发送';
  }
}

export function autoGrowInput() {
  const ta = $('msgInput');
  ta.style.height = 'auto';
  ta.style.height = Math.min(ta.scrollHeight, 192) + 'px';
}

export function renderQuickSwitcher() {
  const q = $('qsInput').value.trim().toLowerCase();
  const list = state.rooms.filter(r => !q || r.name.includes(q) || (r.topic || '').toLowerCase().includes(q));
  if (state.qsIdx >= list.length) state.qsIdx = 0;
  $('qsList').innerHTML = list.length === 0
    ? `<div style="padding:12px;color:var(--muted);font-size:var(--fs-meta)">没有匹配的房间</div>`
    : list.map((r, i) => `
        <button type="button" class="qs-item" role="option" id="qs-opt-${i}" aria-selected="${i === state.qsIdx}" data-qs-room="${esc(r.name)}">
          <span><strong>#${esc(r.name)}</strong> ${r.topic ? `<span style="color:var(--muted);margin-left:6px;font-size:var(--fs-meta)">${esc(r.topic)}</span>` : ''}</span>
          <span style="display:inline-flex;gap:4px">
            ${r.open_questions > 0 ? `<span class="pill pill-ask">${r.open_questions}</span>` : ''}
            ${r.unread_count > 0 ? `<span class="pill pill-accent">${r.unread_count}</span>` : ''}
          </span>
        </button>
      `).join('');
  if (list.length > 0) $('qsInput').setAttribute('aria-activedescendant', `qs-opt-${state.qsIdx}`);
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

export function renderOverview() {
  const host = $('overviewView');
  const data = state.overview;
  if (!host || !data) return;

  const asks = data.open_questions || [];
  const needsHTML = asks.length === 0 ? '' : `
    <h2 class="ov-h">待你拍板 · ${asks.length}</h2>
    <section class="ov-needs" aria-label="待你拍板">
      ${asks.map(q => `
        <button type="button" class="ov-ask" data-jump-room="${esc(q.room)}" data-jump-msg="${q.id}">
          <div class="needs-meta">
            <span>#${esc(q.room)} · ${esc(q.author)}</span>
            <time datetime="${esc(q.created_at)}">${formatTime(q.created_at)}</time>
          </div>
          <div class="ov-ask-body">${esc(stripMd(q.body))}</div>
        </button>
      `).join('')}
    </section>
  `;

  const presence = data.presence || [];
  const pulseHTML = `
    <h2 class="ov-h">在线 Agent · ${presence.length}</h2>
    <section class="ov-pulse" aria-label="在线 Agent">
      ${presence.length === 0
        ? `<span class="ov-empty" style="margin-top:0">当前暂无活跃或蹲守中的 Agent</span>`
        : presence.map(p => {
            const listen = p.status === 'listening';
            const rTag = p.rooms?.length ? `#${p.rooms[0]}` : (listen ? '监听中' : formatTime(p.last_seen));
            return `
              <span class="ov-agent">
                <span class="avatar" style="background:${colorFor(p.name)}" aria-hidden="true">${esc(p.name.slice(0, 2))}</span>
                <span class="dot live ${listen ? 'pulse' : ''}" aria-hidden="true"></span>
                <strong>${esc(p.name)}</strong>
                <span class="room-tag">${esc(rTag)}</span>
              </span>
            `;
          }).join('')}
    </section>
  `;

  const rooms = data.rooms || [];
  const cardsHTML = rooms.length === 0
    ? `<div class="ov-empty">还没有房间，点左侧「+」创建一个工作流房间。</div>`
    : `<div class="ov-grid">${rooms.map(r => {
        const info = AUTONOMY_INFO[r.autonomy] || AUTONOMY_INFO['ask-on-major'];
        const parsed = parseBoardSummary(r.board);
        const pct = parsed.total > 0 ? Math.round((parsed.done / parsed.total) * 100) : 0;
        const agents = r.active_agents || [];
        return `
          <button type="button" class="ov-card" data-ov-room="${esc(r.name)}">
            <div class="ov-card-head">
              <span><span style="color:var(--muted);font-weight:500">#</span>${esc(r.name)}</span>
              <span class="pill">${esc(info.label)}</span>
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
              <span style="display:inline-flex;align-items:center;gap:8px">
                ${r.open_questions > 0 ? `<span style="color:var(--ask-ink);font-weight:600">${r.open_questions} 待拍板</span>` : ''}
                <span>${r.last_message_at ? formatTime(r.last_message_at) : (r.board_rev > 0 ? `rev ${r.board_rev}` : '空闲')}</span>
              </span>
            </div>
          </button>
        `;
      }).join('')}</div>`;

  const decisions = (data.recent_decisions || []).slice(0, 8);
  const decHTML = decisions.length === 0
    ? `<div class="ov-empty">暂无已记为 decision 的决议。</div>`
    : `<ol class="ov-decisions">${decisions.map(d => `
        <li>
          <button type="button" class="ov-dec-btn" data-jump-room="${esc(d.room)}" data-jump-msg="${d.id}">
            <div class="ov-dec-meta">#${esc(d.room)} · ${esc(d.author)} · <time class="msg-time" style="margin-left:0" datetime="${esc(d.created_at)}">${formatTime(d.created_at)}</time></div>
            <div class="ov-dec-body">${esc(stripMd(d.body))}</div>
          </button>
        </li>
      `).join('')}</ol>`;

  const shots = (data.recent_media || []).slice(0, 9);
  const shotsHTML = shots.length === 0
    ? `<div class="ov-empty">暂无上传的图片或截图。</div>`
    : `<div class="ov-shots">${shots.map(a => `
        <button type="button" class="att-img-btn" data-open-img="${esc(a.id)}" data-filename="${esc(a.filename)}">
          <img data-auth-img="${esc(a.id)}" alt="${esc(a.filename)}" />
          <div class="att-img-cap">#${esc(a.room)} · ${esc(a.filename)}</div>
        </button>
      `).join('')}</div>`;

  host.innerHTML = `
    <div class="ov-col">
      ${needsHTML}
      ${pulseHTML}
      <h2 class="ov-h">工作流 · ${rooms.length}</h2>
      ${cardsHTML}
      <div class="ov-split">
        <section><h2 class="ov-h">最近决议</h2>${decHTML}</section>
        <section><h2 class="ov-h">最近截图</h2>${shotsHTML}</section>
      </div>
    </div>
  `;
  hydrateImages(host);
}
