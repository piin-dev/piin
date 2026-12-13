// DOM rendering for Nav, Presence, Room Panel, Grouped Timeline, Composer, and Quick Switcher.

import { $, AUTONOMY_INFO, projectSlug, state, fetchThumb } from './state.js';
import {
  esc, icon, colorFor, formatSize, formatTime, formatFullTime,
  dayKey, dayLabel, setHTMLIfChanged, renderMarkdown
} from './markdown.js';

function stripMd(s) {
  return String(s || '').replace(/[`*_~]/g, '').replace(/\s+/g, ' ').trim();
}

export function renderUpdateBanner(upd) {
  const banner = $('updateBanner');
  if (!banner) return;
  if (!upd || !upd.latest || localStorage.getItem('piin_dismissed_update') === upd.latest) {
    banner.hidden = true;
    return;
  }
  $('updateLink').textContent = `新版本 v${upd.latest} 可用 ↗`;
  $('updateLink').href = upd.url || 'https://github.com/piin-dev/piin/releases/latest';
  const applyBtn = $('applyUpdateBtn');
  const copyBtn = $('copyUpdateCmdBtn');
  if (applyBtn) {
    applyBtn.hidden = !upd.can_self_update;
    applyBtn.disabled = false;
    applyBtn.textContent = '一键更新并重启';
  }
  if (copyBtn) {
    copyBtn.hidden = Boolean(upd.can_self_update);
    copyBtn.title = upd.command_hint || 'piin update';
  }
  banner.hidden = false;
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

  const renderRoomItem = (r, groupProject = '') => {
    const isCurrent = state.view === 'room' && r.name === state.currentRoom;
    const slug = groupProject ? projectSlug(groupProject) : '';
    const isBod = r.name === 'bod' || (slug && r.name === `${slug}-bod`) || r.name.endsWith('-bod');
    const hasPrefix = slug && r.name.startsWith(`${slug}-`) && r.name.length > slug.length + 1;
    const prefixGlyph = isBod
      ? `<svg class="i i-sm" style="color:var(--dec-ink);flex:none" aria-hidden="true"><use href="#i-landmark"/></svg>`
      : `<span class="room-hash" aria-hidden="true">#</span>`;
    const nameHTML = hasPrefix
      ? `<span class="room-slug"><span class="room-prefix">${esc(slug)}-</span>${esc(r.name.slice(slug.length + 1))}</span>`
      : `<span class="room-slug">${esc(r.name)}</span>`;
    const badges = [];
    const srBits = [];
    if (r.read_only) {
      badges.push(`<span class="pill" style="font-size:10.5px;padding:0 5px">只读</span>`);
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
      <button type="button" class="room-btn" data-room="${esc(r.name)}" ${isCurrent ? 'aria-current="page"' : ''} title="#${esc(r.name)}${r.topic ? ' · ' + esc(r.topic) : ''}">
        <span class="room-left">
          ${prefixGlyph}
          ${nameHTML}
        </span>
        ${badges.length ? `<span class="room-badges" aria-hidden="true">${badges.join('')}</span>` : ''}
        ${srBits.length ? `<span class="sr-only">${esc(srBits.join('，'))}</span>` : ''}
      </button>
    `;
  };

  let roomsHTML = '';
  if (state.rooms.length === 0) {
    roomsHTML = `<div style="padding:8px 6px;font-size:var(--fs-meta);color:var(--muted)">暂无房间，点上方「+」新建</div>`;
  } else {
    const hasProjects = state.rooms.some(r => (r.project || '').trim() !== '');
    if (!hasProjects) {
      roomsHTML = state.rooms.map(r => renderRoomItem(r, '')).join('');
    } else {
      const groups = new Map();
      for (const r of state.rooms) {
        const key = (r.project || '').trim() || '';
        if (!groups.has(key)) groups.set(key, []);
        groups.get(key).push(r);
      }
      const keys = Array.from(groups.keys()).sort((a, b) => {
        if (!a) return 1;
        if (!b) return -1;
        return a.localeCompare(b);
      });
      const canCreate = Boolean(state.me?.perms?.some(x => x === 'admin' || x === 'board' || x === 'post'));
      roomsHTML = keys.map(k => {
        const pSlug = projectSlug(k);
        const list = groups.get(k).slice().sort((a, b) => {
          const rank = (x) => {
            if (pSlug && x.name === pSlug) return 0;
            if ((pSlug && x.name === `${pSlug}-bod`) || x.name.endsWith('-bod')) return 1;
            return 2;
          };
          if (rank(a) !== rank(b)) return rank(a) - rank(b);
          return (b.last_message_id - a.last_message_id) || a.name.localeCompare(b.name);
        });
        const actions = (k && canCreate) ? `
          <span class="room-group-actions">
            <button type="button" class="icon-btn" data-project-bod="${esc(k)}" aria-label="召开或进入 ${esc(k)} 项目议事会" title="召开或进入「${esc(k)}」项目议事会 (Council)">
              <svg class="i i-sm" aria-hidden="true"><use href="#i-landmark"/></svg>
            </button>
            <button type="button" class="icon-btn" data-new-subroom="${esc(k)}" aria-label="在 ${esc(k)} 下新建子房间" title="在「${esc(k)}」下新建子房间 / Subagent 对拍室">
              <svg class="i i-sm" aria-hidden="true"><use href="#i-plus"/></svg>
            </button>
          </span>
        ` : '';
        return `
          <div class="room-group-head">
            <span class="room-group-label">${esc(k || '通用')}</span>
            ${actions}
          </div>
          ${list.map(r => renderRoomItem(r, k)).join('')}
        `;
      }).join('');
    }
  }
  setHTMLIfChanged($('roomsList'), roomsHTML);
  renderProjectDatalist();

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
  const projEl = $('curRoomProject');
  if (projEl) {
    projEl.textContent = d.project || '';
    projEl.hidden = !d.project;
  }
  $('curRoomTopic').textContent = d.topic || '';
  $('curRoomTopic').hidden = !d.topic;
  const info = AUTONOMY_INFO[d.autonomy] || AUTONOMY_INFO['ask-on-major'];
  const autoBtn = $('headerAutonomyBtn');
  if (d.autonomy === 'via-lead' && d.lead_agent) {
    autoBtn.textContent = `主心骨 · @${d.lead_agent}`;
    autoBtn.className = 'pill pill-accent hide-sm';
  } else {
    autoBtn.textContent = info.label;
    autoBtn.className = 'pill hide-sm';
  }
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
  if ($('projectBtn')) {
    $('projectBtn').textContent = d.project || '未分组';
    $('projectBtn').hidden = false;
    $('projectForm').hidden = true;
  }
  $('topicBtn').textContent = d.topic || '点击设置一句话主题…';
  $('topicBtn').hidden = false;
  $('topicForm').hidden = true;

  const canAdmin = Boolean(state.me?.perms?.includes('admin'));
  const canBoard = Boolean(state.roomCanBoard) && (canAdmin || Boolean(state.me?.perms?.includes('board')));
  const canCreate = canBoard || (Boolean(state.roomCanPost) && Boolean(state.me?.perms?.includes('post')));
  if ($('projectBtn')) $('projectBtn').disabled = !canBoard;
  $('topicBtn').disabled = !canBoard;
  $('editBoardBtn').disabled = !canBoard;
  if ($('roomQuickRow')) {
    const hasProj = Boolean((d.project || '').trim());
    $('roomQuickRow').hidden = !(hasProj && canCreate);
    if ($('openProjectBodBtn')) {
      const pSlug = projectSlug(d.project);
      const alreadyBod = d.name === 'bod' || (pSlug && d.name === `${pSlug}-bod`) || d.name.endsWith('-bod');
      $('openProjectBodBtn').hidden = alreadyBod;
    }
  }
  if ($('roomAdminRow')) $('roomAdminRow').hidden = !canAdmin;

  document.querySelectorAll('input[name="roomAutonomy"]').forEach(inp => {
    inp.checked = inp.value === d.autonomy;
    inp.disabled = !canAdmin;
  });

  const leadWrap = $('leadAgentWrap');
  const leadSel = $('leadAgentSelect');
  if (leadWrap && leadSel) {
    const showLead = d.autonomy === 'via-lead';
    leadWrap.hidden = !showLead;
    if (showLead) {
      const seen = new Map();
      for (const m of (state.roomMembers || [])) seen.set(m.name, m.role || 'agent');
      for (const p of (state.presence || [])) if (!seen.has(p.name)) seen.set(p.name, p.role || 'agent');
      if (d.lead_agent && !seen.has(d.lead_agent)) seen.set(d.lead_agent, 'agent');
      const opts = Array.from(seen.entries())
        .sort((a, b) => (a[1] === b[1] ? a[0].localeCompare(b[0]) : (a[1] === 'agent' ? -1 : 1)));
      leadSel.innerHTML = `<option value="">（未指定主心骨）</option>` + opts.map(([n, role]) =>
        `<option value="${esc(n)}" ${d.lead_agent === n ? 'selected' : ''}>@${esc(n)}${role === 'human' ? ' (人类)' : ''}</option>`
      ).join('');
      leadSel.value = d.lead_agent || '';
      leadSel.disabled = !canAdmin;
    }
  }

  const info = AUTONOMY_INFO[d.autonomy] || AUTONOMY_INFO['ask-on-major'];
  const leadHint = (d.autonomy === 'via-lead' && d.lead_agent) ? `当前主心骨：@${d.lead_agent}。` : '';
  $('autonomyDesc').textContent = leadHint + info.desc + (canAdmin ? '' : '（仅管理员可修改）');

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
  const isEditing = state.editingMsgId === m.id;
  const grouped = !isEditing && shouldGroup(m, prev);
  const mentionsMe = state.me && Array.isArray(m.mentions) && (
    m.mentions.includes(state.me.name) ||
    (m.mentions.includes('all') && m.author !== state.me.name)
  );
  const cls = [
    'msg-row',
    `kind-${m.kind}`,
    grouped ? 'grouped' : '',
    resolved ? 'resolved' : '',
    mentionsMe ? 'mentions-me' : '',
    animate ? 'live-in' : ''
  ].filter(Boolean).join(' ');

  const isOwner = state.me && m.author === state.me.name && state.me.role === 'human';
  const isAdmin = Boolean(state.me?.perms?.includes('admin'));
  const hasPost = Boolean(state.roomCanPost) && Boolean(state.me?.perms?.includes('post'));
  const canModerate = isAdmin || (state.me && m.author === state.me.name && hasPost);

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

  const editedHTML = m.edited_at
    ? `<span class="msg-edited" title="编辑于 ${esc(formatFullTime(m.edited_at))}">(已编辑)</span>`
    : '';

  let bodyHTML = '';
  if (isEditing) {
    const kindSel = isAdmin ? `
      <select id="inlineEditKind" class="input" aria-label="消息类型">
        <option value="chat" ${m.kind === 'chat' ? 'selected' : ''}>消息</option>
        <option value="decision" ${m.kind === 'decision' ? 'selected' : ''}>决议</option>
        <option value="ask_human" ${m.kind === 'ask_human' ? 'selected' : ''}>问主人</option>
      </select>
    ` : '<span></span>';
    bodyHTML = `
      <div class="msg-edit-box">
        <textarea id="inlineEditTa" class="input" rows="3" aria-label="编辑消息内容">${esc(m.body || '')}</textarea>
        <div class="msg-edit-foot">
          ${kindSel}
          <div style="display:flex; gap:6px">
            <button type="button" class="btn btn-sm" data-cancel-edit="1">取消</button>
            <button type="button" class="btn btn-sm btn-primary" data-save-edit="${m.id}">保存 (Ctrl+Enter)</button>
          </div>
        </div>
      </div>
    `;
  } else if (m.kind === 'ask_human' && resolved && m.body) {
    bodyHTML = `<details class="resolved-details"><summary>查看原提问内容</summary><div class="md resolved-preview">${renderMarkdown(m.body)}</div></details>`;
  } else if (m.body) {
    bodyHTML = `<div class="md">${renderMarkdown(m.body)}</div>`;
  }

  const actionsHTML = (!isEditing && m.kind === 'ask_human')
    ? (resolved
        ? `<div class="msg-actions"><button type="button" class="btn btn-sm btn-ghost" data-reopen-id="${m.id}">重新待拍板</button></div>`
        : `<div class="msg-actions">
             <button type="button" class="btn btn-sm btn-primary" data-reply-resolve="${m.id}" data-reply-author="${esc(m.author)}">${icon('reply', 'i-sm')}<span>回复并解决</span></button>
             <button type="button" class="btn btn-sm" data-clarify-id="${m.id}" data-reply-author="${esc(m.author)}">追问 / 澄清</button>
             <button type="button" class="btn btn-sm" data-delegate-id="${m.id}" data-reply-author="${esc(m.author)}">交由你们自决</button>
             <button type="button" class="btn btn-sm btn-ghost" data-resolve-only="${m.id}">仅标记解决</button>
           </div>`)
    : '';

  const hoverBar = `
    <div class="msg-hover-bar">
      ${canModerate && !isEditing ? `<button type="button" class="msg-tool-btn" data-edit-msg="${m.id}" title="编辑消息">编辑</button>` : ''}
      ${canModerate && !isEditing ? `<button type="button" class="msg-tool-btn danger" data-del-msg="${m.id}" title="删除消息">删除</button>` : ''}
      <button type="button" class="msg-perm-btn" data-copy-link="${m.id}" title="复制消息链接">#${m.id}</button>
    </div>
  `;

  if (grouped) {
    return `
      <article class="${cls}" data-msg-id="${m.id}">
        ${hoverBar}
        <div class="msg-grid">
          <div class="msg-gutter"><time class="gutter-time" datetime="${esc(m.created_at)}" title="${esc(formatFullTime(m.created_at))}">${formatTime(m.created_at)}</time></div>
          <div>
            ${bodyHTML}
            ${editedHTML}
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
              ${editedHTML}
            </div>
            ${hoverBar}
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

export function syncComposerAccess() {
  const canPost = Boolean(state.roomCanPost);
  const box = $('composerBox');
  const ta = $('msgInput');
  if (!box || !ta) return;
  box.classList.toggle('is-readonly', !canPost);
  ta.readOnly = !canPost;
  ta.placeholder = canPost
    ? '发消息 · @ 提及成员或 @all · 可粘贴或拖入文件'
    : '你在该房间仅有只读权限（可阅读消息与接收 @all）';
  if ($('attachBtn')) $('attachBtn').disabled = !canPost;
  if ($('nudgeBtn')) $('nudgeBtn').disabled = !canPost;
  if ($('kindFieldset')) $('kindFieldset').disabled = !canPost;
  syncSendState();
}

export function syncSendState() {
  if (!state.roomCanPost) {
    $('sendBtn').disabled = true;
    return;
  }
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

  const allRooms = data.rooms || [];
  const projBuckets = [...new Set(allRooms.map(r => (r.project || '').trim() || '__general__'))].sort((a, b) => {
    if (a === '__general__') return 1;
    if (b === '__general__') return -1;
    return a.localeCompare(b);
  });
  if (state.overviewProject && !projBuckets.includes(state.overviewProject)) {
    state.overviewProject = '';
  }
  const hasMultiProj = projBuckets.filter(b => b !== '__general__').length > 0 && projBuckets.length >= 2;
  const matchRoom = (roomName) => {
    if (!state.overviewProject) return true;
    const r = allRooms.find(x => x.name === roomName);
    const key = (r?.project || '').trim() || '__general__';
    return key === state.overviewProject;
  };
  const rooms = allRooms.filter(r => !state.overviewProject || ((r.project || '').trim() || '__general__') === state.overviewProject);

  const activeRealProj = (state.overviewProject && state.overviewProject !== '__general__') ? state.overviewProject : '';
  const projBarHTML = !hasMultiProj ? '' : `
    <div class="ov-proj-bar" role="group" aria-label="按项目筛选">
      <div class="ov-proj-pills">
        <button type="button" class="ov-proj-pill" data-ov-proj="" aria-pressed="${state.overviewProject === '' ? 'true' : 'false'}">全部项目 (${allRooms.length})</button>
        ${projBuckets.map(b => {
          const label = b === '__general__' ? '通用' : b;
          const cnt = allRooms.filter(r => ((r.project || '').trim() || '__general__') === b).length;
          return `<button type="button" class="ov-proj-pill" data-ov-proj="${esc(b)}" aria-pressed="${state.overviewProject === b ? 'true' : 'false'}">${esc(label)} (${cnt})</button>`;
        }).join('')}
      </div>
      ${activeRealProj ? `
        <div class="ov-proj-actions">
          <button type="button" class="btn btn-sm" data-project-bod="${esc(activeRealProj)}">${icon('landmark', 'i-sm')}<span>召开 ${esc(activeRealProj)} BoD</span></button>
          <button type="button" class="btn btn-sm btn-ghost" data-new-subroom="${esc(activeRealProj)}">${icon('plus', 'i-sm')}<span>新建子房间</span></button>
        </div>
      ` : ''}
    </div>
  `;

  const asks = (data.open_questions || []).filter(q => matchRoom(q.room));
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

  const cardsHTML = rooms.length === 0
    ? `<div class="ov-empty">还没有房间，点左侧「+」创建一个工作流房间。</div>`
    : `<div class="ov-grid">${rooms.map(r => {
        const info = AUTONOMY_INFO[r.autonomy] || AUTONOMY_INFO['ask-on-major'];
        const modeLabel = (r.autonomy === 'via-lead' && r.lead_agent) ? `主心骨 · @${r.lead_agent}` : info.label;
        const modeCls = (r.autonomy === 'via-lead' && r.lead_agent) ? 'pill pill-accent' : 'pill';
        const parsed = parseBoardSummary(r.board);
        const pct = parsed.total > 0 ? Math.round((parsed.done / parsed.total) * 100) : 0;
        const agents = r.active_agents || [];
        return `
          <button type="button" class="ov-card" data-ov-room="${esc(r.name)}">
            <div class="ov-card-head">
              <span style="display:inline-flex;align-items:center;gap:6px;min-width:0">
                <span><span style="color:var(--muted);font-weight:500">#</span>${esc(r.name)}</span>
                ${r.project ? `<span class="token-tag" style="font-size:11px;font-weight:500">${esc(r.project)}</span>` : ''}
              </span>
              <span class="${modeCls}">${esc(modeLabel)}</span>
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

  const decisions = (data.recent_decisions || []).filter(d => matchRoom(d.room)).slice(0, 8);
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

  const shots = (data.recent_media || []).filter(a => matchRoom(a.room)).slice(0, 9);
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
      ${projBarHTML}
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

export function renderMentionMenu() {
  const el = $('mentionMenu');
  if (!el) return;
  if (!state.mentionOpen || state.mentionItems.length === 0) {
    el.hidden = true;
    return;
  }
  el.hidden = false;
  el.innerHTML = state.mentionItems.map((item, idx) => {
    const isAll = item.name === 'all';
    const live = item.status === 'listening' || item.status === 'active';
    const statusText = isAll
      ? '本房全员'
      : (item.status === 'listening'
          ? '蹲守中'
          : (item.status === 'active' ? '在线' : (item.role === 'human' ? '人类' : 'Agent')));
    const avBg = isAll ? 'var(--accent)' : colorFor(item.name);
    const avText = isAll ? 'ALL' : item.name.slice(0, 2);
    return `
      <button type="button" class="mention-item" role="option"
              data-mention-name="${esc(item.name)}"
              aria-selected="${idx === state.mentionIdx ? 'true' : 'false'}">
        <span class="mention-left">
          <span class="avatar avatar-sm" style="background:${avBg}" aria-hidden="true">${esc(avText)}</span>
          <span class="mention-name">@${esc(item.name)}</span>
        </span>
        <span class="mention-meta ${live || isAll ? 'is-live' : ''}">
          ${live ? '<span class="dot live" aria-hidden="true"></span>' : ''}
          <span>${esc(statusText)}</span>
        </span>
      </button>
    `;
  }).join('');
}

export function renderTokensList() {
  const el = $('tokensList');
  if (!el) return;
  const list = state.adminTokens || [];
  if (list.length === 0) {
    el.innerHTML = `<div style="padding:12px 4px;font-size:var(--fs-meta);color:var(--muted)">暂无已配置的 Token。</div>`;
    return;
  }
  const myName = state.me?.name || '';
  el.innerHTML = list.map(t => {
    const isSelf = t.name === myName;
    const roleLabel = t.role === 'human' ? '人类' : 'Agent';
    const roomsHTML = (t.rooms || []).map(r => {
      if (r.endsWith(':read')) {
        const base = r.slice(0, -5);
        return `<span class="token-tag token-tag-ro">#${esc(base)}<em>只读</em></span>`;
      }
      return `<span class="token-tag">#${esc(r)}</span>`;
    }).join('');
    const permsHTML = (t.perms || []).join(' · ');
    return `
      <div class="token-row">
        <div class="token-row-main">
          <span class="avatar" style="background:${colorFor(t.name)}" aria-hidden="true">${esc(t.name.slice(0, 2))}</span>
          <div class="token-row-info">
            <div class="token-row-name">
              <span>${esc(t.name)}</span>
              <span class="pill">${roleLabel}</span>
              ${isSelf ? `<span class="pill pill-dec">当前登录</span>` : ''}
            </div>
            <div class="token-row-acl">
              ${roomsHTML}
              <span>${esc(permsHTML)}</span>
            </div>
          </div>
        </div>
        <div class="token-row-actions">
          <button type="button" class="btn btn-sm" data-tok-edit="${esc(t.name)}">
            ${icon('edit', 'i-sm')}<span>编辑</span>
          </button>
          <button type="button" class="btn btn-sm" data-tok-rotate="${esc(t.name)}" title="生成全新 Token 并立即作废旧 Token">
            ${icon('refresh', 'i-sm')}<span>重置</span>
          </button>
          <button type="button" class="btn btn-sm btn-ghost btn-danger-ghost" data-tok-revoke="${esc(t.name)}" ${isSelf ? 'disabled title="不能吊销当前正在使用的账号"' : ''}>
            ${icon('trash', 'i-sm')}<span>吊销</span>
          </button>
        </div>
      </div>
    `;
  }).join('');
}

export function renderIssuedTokenBox() {
  const box = $('issuedTokenBox');
  if (!box) return;
  if (!state.issuedToken) {
    box.hidden = true;
    return;
  }
  box.hidden = false;
  $('issuedTokenTitle').textContent = `已为 ${state.issuedToken.principal.name} 签发一次性 Bearer Token`;
  $('issuedTokenValue').textContent = state.issuedToken.token;
}

export function renderGrantMembersList() {
  const wrap = $('grantMembersChecks');
  const dl = $('grantRoomDatalist');
  if (dl) {
    dl.innerHTML = (state.rooms || []).map(r => `<option value="${esc(r.name)}"></option>`).join('');
  }
  if (!wrap) return;
  const targetRoom = ($('grantRoomInput')?.value || '').trim().toLowerCase();
  const prevChecked = new Set(Array.from(wrap.querySelectorAll('input[name="grantPrincipal"]:checked')).map(c => c.value));
  const list = (state.adminTokens || []).filter(t => !(t.rooms || []).includes('*'));
  if (list.length === 0) {
    wrap.innerHTML = `<div style="grid-column:1/-1;padding:6px;font-size:var(--fs-meta);color:var(--muted)">当前所有成员均拥有全局 <code>*</code> 权限，无需按房批量授权。</div>`;
    return;
  }
  const describeCur = (rooms) => {
    if (!targetRoom) return '';
    if (rooms.includes(`${targetRoom}:read`)) return '只读';
    if (rooms.includes(targetRoom)) return '读写';
    return '';
  };
  wrap.innerHTML = list.map(t => {
    const cur = describeCur(t.rooms || []);
    const isExtBot = (t.rooms || []).length === 1 && (t.rooms[0] === 'feedback' || t.rooms[0] === 'feedback:read');
    const checked = prevChecked.has(t.name) ? 'checked' : '';
    return `
      <label class="grant-member-chip" data-ext-bot="${isExtBot ? '1' : '0'}">
        <span class="grant-member-left">
          <input type="checkbox" name="grantPrincipal" value="${esc(t.name)}" ${checked} />
          <span class="grant-member-name" title="${esc(t.name)}">${esc(t.name)}</span>
        </span>
        ${cur ? `<span class="grant-member-cur">${esc(cur)}</span>` : (isExtBot ? `<span class="grant-member-cur">外部Bot</span>` : '')}
      </label>
    `;
  }).join('');
}
