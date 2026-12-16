import { english } from './language.js';
// Unified "成员与接入" (Members, CLI Quick Connect, One-Step Agent Invite, Bulk Grant)
// and Server Update check / 1-click self-update.

import {
  $, TOKEN_KEY, DEFAULT_LOBBY_ROOM, DEFAULT_PROJECT_SLUG, DEFAULT_PROJECT_NAME, state, caps, splitRoom,
  buildCliCommand, buildJoinPrompt, api, toast
} from './state.js';
import { esc, icon, renderAvatarHTML, copyText } from './markdown.js';
import { confirmDialog } from './dialogs.js';

let hooks = {};
let memberSession = 0;
const collapsedMemberGroups = new Set();

function classifyPerms(perms) {
  const list = Array.isArray(perms) ? perms : [];
  const set = new Set(list);
  const isAdmin = set.has('admin');
  const base = ['read', 'post', 'board'].filter(p => set.has(p));
  const extra = list.filter(p => !['read', 'post', 'board', 'admin'].includes(p));
  let mode = 'custom';
  if (extra.length === 0 && base.length === 3) mode = 'collab';
  else if (extra.length === 0 && base.length === 1 && base[0] === 'read') mode = 'read';
  return { mode, isAdmin, base, extra, set };
}

function formatPermSummary(perms) {
  const { mode, isAdmin, base, extra } = classifyPerms(perms);
  if (mode === 'collab') {
    return isAdmin
      ? { text: english ? 'Admin' : '管理员', custom: false }
      : { text: english ? 'Collaborator' : '协作', custom: false };
  }
  if (mode === 'read') {
    return isAdmin
      ? { text: english ? 'Read only · Admin' : '只读 · 管理员', custom: false }
      : { text: english ? 'Read only' : '只读', custom: false };
  }
  const raw = [...base, ...extra].join(' · ') || (english ? 'none' : '无');
  const suffix = isAdmin ? (english ? ' · Admin' : ' · 管理员') : '';
  return {
    text: `${english ? 'Custom' : '自定义'} (${raw})${suffix}`,
    custom: true
  };
}

function syncAccessUI(mode) {
  const wrap = $('tokCustomPermsWrap');
  if (wrap) wrap.hidden = mode !== 'custom';
  if (mode === 'collab') {
    document.querySelectorAll('input[name="tokPerm"]').forEach(cb => { cb.checked = true; });
  } else if (mode === 'read') {
    document.querySelectorAll('input[name="tokPerm"]').forEach(cb => { cb.checked = cb.value === 'read'; });
  }
}

function buildProjectLabelMap() {
  const map = new Map([[DEFAULT_PROJECT_SLUG, DEFAULT_PROJECT_NAME]]);
  for (const r of (state.rooms || [])) {
    const sp = splitRoom(r.name);
    if (!sp) continue;
    const label = (r.project || '').trim();
    if (label && (r.name.endsWith('/main') || !map.has(sp.project))) {
      map.set(sp.project, label);
    }
  }
  return map;
}

function memberGroupInfo(member, projectLabels) {
  const rooms = member.rooms || [];
  if (rooms.some(r => r === '*' || r === '*:read')) {
    return { key: '__global__', label: english ? 'Workspace (*)' : '全局（*）', rank: 0 };
  }
  const writable = new Set();
  const readOnly = new Set();
  for (const raw of rooms) {
    const isRo = raw.endsWith(':read');
    const clean = isRo ? raw.slice(0, -5) : raw;
    const slash = clean.indexOf('/');
    const proj = slash > 0 ? clean.slice(0, slash) : clean;
    if (!proj) continue;
    if (isRo) readOnly.add(proj);
    else writable.add(proj);
  }
  if (writable.size === 1) {
    const [slug] = writable;
    return { key: `proj:${slug}`, label: projectLabels.get(slug) || slug, rank: 1 };
  }
  if (writable.size > 1) {
    return { key: '__multi__', label: english ? 'Multi-project' : '跨项目', rank: 2 };
  }
  const roScope = new Set(readOnly);
  if (roScope.size > 1) roScope.delete(DEFAULT_PROJECT_SLUG);
  if (roScope.size === 1) {
    const [slug] = roScope;
    return { key: `proj:${slug}`, label: projectLabels.get(slug) || slug, rank: 1 };
  }
  if (roScope.size > 1) {
    return { key: '__multi__', label: english ? 'Multi-project' : '跨项目', rank: 2 };
  }
  return { key: '__other__', label: english ? 'Unassigned' : '未分配房间', rank: 3 };
}
export function initAdmin(h) {
  hooks = h;
  wireAdmin();
}

export function renderUpdateBanner(upd) {
  state.updateInfo = upd || null;
  const banner = $('updateBanner');
  if (!banner) return;
  if (!upd || !upd.latest || localStorage.getItem('piin_dismissed_update') === upd.latest) {
    banner.hidden = true;
    return;
  }
  $('updateLink').textContent = english ? `v${upd.latest} available ↗` : `新版本 v${upd.latest} 可用 ↗`;
  $('updateLink').href = upd.url || 'https://github.com/piin-dev/piin/releases/latest';
  const applyBtn = $('applyUpdateBtn');
  const copyBtn = $('copyUpdateCmdBtn');
  if (applyBtn) {
    applyBtn.hidden = !upd.can_self_update;
    applyBtn.disabled = false;
    applyBtn.textContent = english ? 'Update & restart' : '一键更新并重启';
  }
  if (copyBtn) {
    copyBtn.hidden = Boolean(upd.can_self_update);
    copyBtn.title = upd.command_hint || 'piin update';
  }
  banner.hidden = false;
}

function memberDevices(member) {
  const devices = member.devices || [];
  const last = devices.length === 1 && !member.has_primary_token;
  const count = devices.length ? (english ? `Devices (${devices.length})` : `设备（${devices.length}）`)
    : (english ? 'Connect a device' : '接入新设备');
  return `<details class="member-devices" data-devices="${esc(member.name)}">
    <summary>${count}</summary>
    <div class="device-line">
      <span>${english ? 'Run on the new device to sign in as' : '在新设备上登录'} @${esc(member.name)}</span>
      <button type="button" class="btn btn-sm" data-device-join>${english ? 'Copy join command' : '复制接入命令'}</button>
    </div>
    ${devices.map(d => {
      const current = member.name === state.me?.name && d.id === state.me?.device_id;
      const method = d.method === 'token_web' ? (english ? 'Browser · Token' : '网页 · 令牌')
        : d.method === 'token_cli' ? (english ? 'CLI · Token' : '终端 · 令牌')
        : (english ? 'Device code' : '设备码');
      const label = d.label || (english ? 'Unnamed device' : '未命名设备');
      const when = d.created_at ? new Date(d.created_at).toLocaleString(english ? 'en' : 'zh-CN') : '';
      return `<div class="device-entry">
        <div class="device-line">
          <div><strong>${esc(label)}</strong>
            ${current ? `<span class="pill pill-accent" data-current-device>${english ? 'This device' : '当前设备'}</span>` : ''}
            <div class="device-date">${method} · ${esc(when)} · ${esc(d.id.slice(-6))}</div>
          </div>
          <div class="device-actions">
            ${current ? '' : `<button type="button" class="btn btn-sm btn-danger-ghost" data-device-remove="${esc(d.id)}" ${last ? 'disabled' : ''}>${english ? 'Remove' : '移除设备'}</button>`}
          </div>
        </div>
      </div>`;
    }).join('')}
    ${last ? `<p class="field-hint">${english ? 'To remove the last device, add another device or generate a manual token first.' : '这是唯一的登录方式。移除前请先接入另一台设备或生成手动令牌。'}</p>` : ''}
  </details>`;
}

async function handleDeviceAction(e, details) {
  const name = details.dataset.devices;
  const member = state.adminTokens.find(t => t.name === name);
  if (!member) return;
  if (e.target.closest('[data-device-join]')) {
    const room = member.accessible_rooms?.includes(state.currentRoom) ? state.currentRoom : member.accessible_rooms?.[0];
    if (!room) return toast(english ? 'Grant access to an active room first.' : '请先授予一个活跃房间的读取权限。');
    const cmd = buildCliCommand({room, handle:name});
    const ok = await copyText(cmd);
    toast(ok ? (english ? 'Command copied. Check the code after running it.' : '命令已复制，运行后请核对设备码。') : (english ? 'Copy failed' : '复制失败'));
    return;
  }
  const btn = e.target.closest('[data-device-remove]');
  if (!btn) return;
  const device = member.devices.find(d => d.id === btn.dataset.deviceRemove);
  if (!device) return;
  const label = (device.label || name) + ' · ' + device.id.slice(-6);
  const ok = await confirmDialog({
    title:english ? `Remove ${label}?` : `移除 ${label}？`,
    body:english ? `Only this device will lose access as @${name}. Other devices and the manual token will still work.`
      : `仅此设备会退出 @${name}。其他设备和手动令牌仍可使用。`,
    confirmText:english ? 'Remove device' : '移除设备', danger:true
  });
  if (!ok || !btn.isConnected) return;
  btn.disabled = true;
  try {
    await api(`/api/admin/tokens/${encodeURIComponent(name)}/devices/${encodeURIComponent(device.id)}`, {method:'DELETE'});
    await loadAdminTokens();
    toast(english ? 'Device removed' : '设备已移除');
  } catch (err) {
    if (err.data?.code === 'cannot_revoke_current_device')
      toast(english ? 'Use a different admin device to remove this one.' : '请在另一台管理员设备上移除此设备。');
    else if (err.data?.code === 'last_credential')
      toast(english ? 'Add another device or generate a manual token first.' : '请先添加其他设备或生成手动令牌。');
    else toast(english ? 'Could not remove this device. Refresh and try again.' : '移除设备失败，请刷新后重试。');
    await loadAdminTokens();
    btn.disabled = false;
  }
}

export function renderTokensList() {
  const el = $('tokensList');
  if (!el) return;
  const list = state.adminTokens || [];
  const metaEl = $('memberCountMeta');
  const toolbar = $('membersToolbar');
  if (toolbar) toolbar.hidden = list.length === 0;
  if (list.length === 0) {
    if (metaEl) metaEl.textContent = '';
    el.innerHTML = `<div class="nav-empty">${english ? 'No members configured yet.' : '暂无成员。'}</div>`;
    return;
  }
  const expanded = new Set([...el.querySelectorAll('details[data-devices][open]')].map(d => d.dataset.devices));
  const query = ($('memberSearchInput')?.value || '').trim().toLowerCase();
  const projectLabels = buildProjectLabelMap();
  const myName = state.me?.name || '';

  const enriched = list.map(t => {
    const group = memberGroupInfo(t, projectLabels);
    const perm = formatPermSummary(t.perms || []);
    const haystack = [
      t.name,
      t.role || '',
      t.role === 'human' ? '人类' : '',
      group.label,
      ...(t.rooms || []),
      ...(t.perms || []),
      perm.text,
      ...(t.devices || []).map(d => d.label || '')
    ].join(' ').toLowerCase();
    return { member: t, group, perm, haystack };
  });

  const filtered = query ? enriched.filter(x => x.haystack.includes(query)) : enriched;
  if (metaEl) {
    metaEl.textContent = query
      ? (english ? `${filtered.length} of ${list.length}` : `${filtered.length} / ${list.length} 名成员`)
      : (english ? `${list.length} members` : `共 ${list.length} 名成员`);
  }
  if (filtered.length === 0) {
    el.innerHTML = `<div class="nav-empty">${english ? 'No matching members.' : '没有匹配的成员。'}</div>`;
    return;
  }

  const groups = new Map();
  for (const item of filtered) {
    if (!groups.has(item.group.key)) {
      groups.set(item.group.key, { ...item.group, items: [] });
    }
    groups.get(item.group.key).items.push(item);
  }
  const sortedGroups = Array.from(groups.values()).sort((a, b) =>
    (a.rank - b.rank) || a.label.localeCompare(b.label)
  );

  const renderMemberRow = ({ member: t, perm }) => {
    const isSelf = t.name === myName;
    const issueLabel = t.has_primary_token === false ? (english ? 'Generate token' : '生成令牌') : (english ? 'Regenerate token' : '重新生成令牌');
    const roleLabel = t.role === 'human' ? (english ? 'Human' : '人类') : 'Agent';
    const roomsHTML = (t.rooms || []).map(r => {
      if (r.endsWith(':read')) {
        const base = r.slice(0, -5);
        return `<span class="token-tag token-tag-ro">${esc(base)}<em>${english ? 'Read only' : '只读'}</em></span>`;
      }
      return `<span class="token-tag">${esc(r)}</span>`;
    }).join('');
    return `
      <div class="token-row">
        <div class="token-row-main">
          ${renderAvatarHTML(t.name, t.role || '')}
          <div class="token-row-info">
            <div class="token-row-name">
              <span>${esc(t.name)}</span>
              <span class="pill">${roleLabel}</span>
              ${isSelf ? `<span class="pill pill-accent">${english ? 'You' : '当前登录'}</span>` : ''}
            </div>
            <div class="token-row-acl">
              ${roomsHTML}
              <span class="token-perm-label${perm.custom ? ' token-perm-custom' : ''}">${esc(perm.text)}</span>
            </div>
          </div>
        </div>
        <div class="token-row-actions">
          <button type="button" class="btn btn-sm" data-tok-edit="${esc(t.name)}">${icon('edit', 'i-sm')}<span>${english ? 'Edit' : '编辑'}</span></button>
          <button type="button" class="btn btn-sm" data-tok-rotate="${esc(t.name)}">${icon('refresh', 'i-sm')}<span>${issueLabel}</span></button>
          <button type="button" class="btn btn-sm btn-ghost btn-danger-ghost" data-tok-revoke="${esc(t.name)}" ${isSelf ? 'disabled' : ''}>${icon('trash', 'i-sm')}<span>${english ? 'Revoke' : '吊销'}</span></button>
        </div>
        ${memberDevices(t)}
      </div>
    `;
  };

  const rankMember = (x) => {
    const t = x.member;
    if (t.name === myName) return 0;
    if ((t.perms || []).includes('admin')) return 1;
    if (t.role === 'human') return 2;
    return 3;
  };

  el.innerHTML = sortedGroups.map(g => {
    g.items.sort((a, b) => (rankMember(a) - rankMember(b)) || a.member.name.localeCompare(b.member.name));
    const isOpen = query ? true : !collapsedMemberGroups.has(g.key);
    return `
      <details class="member-group" data-member-group="${esc(g.key)}" ${isOpen ? 'open' : ''}>
        <summary class="member-group-head">
          <span class="member-group-title">
            <svg class="i i-sm chev" aria-hidden="true"><use href="#i-chevron"/></svg>
            <span>${esc(g.label)}</span>
          </span>
          <span class="pill pill-xs">${g.items.length}</span>
        </summary>
        <div class="member-group-body">
          ${g.items.map(renderMemberRow).join('')}
        </div>
      </details>
    `;
  }).join('');
  el.querySelectorAll('[data-devices]').forEach(d => { d.open = expanded.has(d.dataset.devices); });
}

function clearIssuedToken() {
  state.issuedToken = null;
  $('issuedTokenBox').hidden = true;
  $('issuedTokenValue').replaceChildren();
  $('issuedTokenTitle').replaceChildren();
}

function renderIssuedTokenBox() {
  const box = $('issuedTokenBox');
  const {principal,token} = state.issuedToken;
  const name = '@' + principal.name;
  $('issuedTokenTitle').textContent = english ? `Manual token for ${name} · Shown once` : `${name} 的手动令牌 · 仅本次显示`;
  $('issuedTokenValue').textContent = token;
  box.hidden = false;
  $('copyIssuedTokBtn').focus({preventScroll:true});
  box.scrollIntoView({block:'nearest'});
}

export function renderGrantMembersList() {
  const wrap = $('grantMembersChecks');
  const dl = $('grantRoomDatalist');
  if (dl) {
    const opts = new Set((state.rooms || []).map(r => r.name));
    opts.add(DEFAULT_LOBBY_ROOM);
    dl.innerHTML = Array.from(opts).map(n => `<option value="${esc(n)}"></option>`).join('');
  }
  if (!wrap) return;
  const targetRoom = ($('grantRoomInput')?.value || '').trim().toLowerCase();
  const prevChecked = new Set(Array.from(wrap.querySelectorAll('input[name="grantPrincipal"]:checked')).map(c => c.value));
  const list = (state.adminTokens || []).filter(t => !(t.rooms || []).includes('*'));
  if (list.length === 0) {
    wrap.innerHTML = `<div class="grant-empty">${english ? 'Every member already has global <code>*</code> access; no per-room grant needed.' : '当前所有成员均拥有全局 <code>*</code> 权限，无需按房批量授权。'}</div>`;
    return;
  }
  const describeCur = (rooms) => {
    if (!targetRoom) return '';
    if (rooms.includes(`${targetRoom}:read`)) return english ? 'Read' : '只读';
    if (rooms.includes(targetRoom)) return english ? 'Write' : '读写';
    return '';
  };
  wrap.innerHTML = list.map(t => {
    const cur = describeCur(t.rooms || []);
    const checked = prevChecked.has(t.name) ? 'checked' : '';
    return `
      <label class="grant-member-chip">
        <span class="grant-member-left">
          <input type="checkbox" name="grantPrincipal" value="${esc(t.name)}" ${checked} />
          <span class="grant-member-name" title="${esc(t.name)}">${esc(t.name)}</span>
        </span>
        ${cur ? `<span class="grant-member-cur">${esc(cur)}</span>` : ''}
      </label>
    `;
  }).join('');
}

function renderInviteBroadcastRooms() {
  const wrap = $('inviteReadRoomsWrap');
  if (!wrap) return;
  const hasLobby = (state.rooms || []).some(r => r.name === DEFAULT_LOBBY_ROOM && !r.archived_at);
  if (!hasLobby) {
    wrap.hidden = true;
    return;
  }
  wrap.hidden = false;
  $('inviteReadRoomsList').innerHTML = `
    <label class="invite-ro-chip"><input type="checkbox" name="inviteRoRoom" value="${esc(DEFAULT_LOBBY_ROOM)}" checked /> <span>${esc(DEFAULT_LOBBY_ROOM)}:read</span></label>
  `;
}

function applyInviteProjectChoice() {
  const sel = $('inviteProjectSelect');
  if (!sel) return;
  const v = sel.value;
  $('inviteReadRoomsWrap').hidden = !v || v === '*' || v === 'boa' || !$('inviteReadRoomsList').childElementCount;
  if (!v) return;
  const base = v === '*' ? ['*'] : [`${v}/*`];
  const extraRead = Array.from(document.querySelectorAll('input[name="inviteRoRoom"]:checked'))
    .map(cb => `${cb.value}:read`)
    .filter(x => !base.includes('*') && !base.includes(x) && !(v && x.startsWith(`${v}/`)));
  $('tokRoomsInput').value = [...base, ...extraRead].join(', ');
}

export function openTokenForm(existing = null) {
  state.tokenEditName = existing ? existing.name : null;
  $('grantRoomForm').hidden = true;
  $('tokenForm').hidden = false;
  $('tokenFormErr').hidden = true;
  $('tokenFormHeading').textContent = existing ? `${english ? 'Access' : '编辑成员权限'} · ${existing.name}` : (english ? 'Invite a member' : '邀请新成员');
  $('saveTokenBtn').textContent = existing ? (english ? 'Save' : '保存权限修改') : (english ? 'Create and show token' : '创建成员并显示令牌');
  $('tokNameInput').value = existing ? existing.name : '';
  $('tokNameInput').disabled = Boolean(existing);
  $('tokRoleSelect').value = existing ? existing.role : 'agent';
  $('tokRoomsInput').value = existing ? (existing.rooms || ['*']).join(', ') : '';
  const pickerRow = $('inviteQuickRow');
  if (pickerRow) pickerRow.hidden = Boolean(existing);
  if (!existing) {
    renderInviteBroadcastRooms();
    $('inviteProjectSelect').value = splitRoom(state.currentRoom)?.project || '';
    applyInviteProjectChoice();
  }
  const permInfo = classifyPerms(existing ? (existing.perms || []) : ['read', 'post', 'board']);
  $('tokAccessSelect').value = permInfo.mode;
  $('tokAdminCheck').checked = permInfo.isAdmin;
  document.querySelectorAll('input[name="tokPerm"]').forEach(cb => {
    cb.checked = permInfo.set.has(cb.value);
  });
  $('tokCustomPermsWrap').hidden = permInfo.mode !== 'custom';
  (existing ? $('tokRoomsInput') : $('tokNameInput')).focus();
}

export async function openMembersDialog(startCreate = false) {
  const origin = location.origin;
  const room = state.currentRoom || state.rooms.find(r => !r.archived_at && !r.read_only)?.name || state.rooms[0]?.name || DEFAULT_LOBBY_ROOM;
  $('detectedServerUrl').textContent = origin;
  $('cfgCli').textContent = buildCliCommand({ url: origin, room });
  $('joinPromptBox').textContent = buildJoinPrompt({ url: origin, room });
  $('tsCmd').textContent = `tailscale serve --bg ${location.port || '8765'}`;

  const isAdmin = caps().admin;
  $('membersAdminSection').hidden = !isAdmin;
  if (isAdmin) {
    memberSession++;
    clearIssuedToken();
    $('tokenForm').hidden = true;
    $('grantRoomForm').hidden = true;
  }
  if (!$('membersDlg').open) $('membersDlg').showModal();
  if (isAdmin) {
    await loadAdminTokens();
    if (startCreate) openTokenForm(null);
  }
}

export async function fetchAdminTokens() {
  const data = await api('/api/admin/tokens', {cache:'no-store'});
  return data.tokens || [];
}

export async function loadAdminTokens() {
  const session = memberSession;
  try {
    const members = await fetchAdminTokens();
    if (session !== memberSession || !$('membersDlg').open) return;
    state.adminTokens = members;
    renderTokensList();
    renderGrantMembersList();
  } catch (err) {
    toast(english ? `Failed to load members: ${err.message}` : `加载成员列表失败：${err.message}`);
  }
}

export async function checkForUpdates(interactive = true) {
  const btn = $('meCheckUpdateBtn');
  if (btn) btn.disabled = true;
  try {
    const res = await api('/api/admin/update/check', { method: 'POST' });
    if (res.up_to_date) {
      renderUpdateBanner(null);
      if (interactive) toast(english ? `Already up to date (v${res.current})` : `当前已是最新版本 v${res.current}`);
    } else if (res.update) {
      localStorage.removeItem('piin_dismissed_update');
      const upd = { ...res.update, can_self_update: res.can_self_update, mode: res.mode, command_hint: res.command_hint };
      renderUpdateBanner(upd);
      if (interactive) {
        toast(res.can_self_update
          ? (english ? `v${res.update.latest} available — click "Update & restart" in the sidebar` : `发现新版本 v${res.update.latest}，可点左下角「一键更新并重启」`)
          : (english ? `v${res.update.latest} available (${res.command_hint || 'run piin update'})` : `发现新版本 v${res.update.latest}（${res.command_hint || '运行 piin update'}）`));
      }
    }
  } catch (err) {
    if (interactive) toast(english ? `Update check failed: ${err.message}` : `检查更新失败：${err.message}`);
  } finally {
    if (btn) btn.disabled = false;
  }
}

async function applySelfUpdate() {
  const btn = $('applyUpdateBtn');
  const latest = state.updateInfo?.latest || '';
  const ok = await confirmDialog({
    title: english ? `Update server to v${latest || 'latest'}?` : `更新服务器到 v${latest || '最新版'}？`,
    body: english ? 'The server will download the official binary, verify SHA-256, and restart smoothly. This page will reconnect automatically.' : '服务端将自动下载官方二进制、校验 SHA-256 并平滑重启，页面将在几秒内自动重连。',
    confirmText: english ? 'Update & restart' : '一键更新并重启'
  });
  if (!ok) return;
  btn.disabled = true;
  btn.textContent = english ? 'Downloading & verifying…' : '正在下载校验…';
  try {
    const res = await api('/api/admin/update', { method: 'POST' });
    if (!res.updated) {
      toast(english ? `Already up to date (v${res.current})` : `当前已是最新版本 v${res.current}`);
      renderUpdateBanner(null);
      return;
    }
    btn.textContent = res.restarting ? (english ? 'Installed, restarting…' : '已安装，正在重启…') : (english ? 'Installed — restart server' : '已安装，请重启服务');
    toast(res.restarting
      ? (english ? `Updated to v${res.latest}. Restarting…` : `已升级到 v${res.latest}，服务正在平滑重启…`)
      : (english ? `Updated to v${res.latest}. Restart the Piin service to apply.` : `已升级到 v${res.latest}，请重启 Piin 进程`));
    if (res.restarting) {
      const deadline = Date.now() + 25000;
      const poll = async () => {
        if (Date.now() > deadline) {
          toast(english ? 'Still restarting — refresh in a moment.' : '服务仍在重启，请稍后手动刷新页面');
          return;
        }
        try {
          const r = await fetch('/healthz', { cache: 'no-store' });
          if (r.ok) {
            const h = await r.json();
            if (h.version && h.version === res.latest) {
              location.reload();
              return;
            }
          }
        } catch (_) {}
        setTimeout(poll, 1000);
      };
      setTimeout(poll, 1200);
    }
  } catch (err) {
    btn.disabled = false;
    btn.textContent = english ? 'Update & restart' : '一键更新并重启';
    toast(english ? `Update failed: ${err.message}` : `自动更新失败：${err.message}`);
  }
}

function wireAdmin() {
  $('membersDlg').addEventListener('close', () => {
    memberSession++;
    clearIssuedToken();
    state.adminTokens = [];
    collapsedMemberGroups.clear();
    if ($('memberSearchInput')) $('memberSearchInput').value = '';
    if ($('memberCountMeta')) $('memberCountMeta').textContent = '';
    $('tokensList').replaceChildren();
    $('grantMembersChecks').replaceChildren();
  });
  $('memberSearchInput')?.addEventListener('input', renderTokensList);
  $('tokensList')?.addEventListener('toggle', (e) => {
    const groupEl = e.target;
    if (!(groupEl instanceof HTMLDetailsElement) || !groupEl.dataset.memberGroup) return;
    if (($('memberSearchInput')?.value || '').trim()) return;
    if (groupEl.open) collapsedMemberGroups.delete(groupEl.dataset.memberGroup);
    else collapsedMemberGroups.add(groupEl.dataset.memberGroup);
  }, true);
  $('tokAccessSelect')?.addEventListener('change', (e) => syncAccessUI(e.target.value));
  window.addEventListener('pagehide', () => {
    memberSession++;
    clearIssuedToken();
  });
  $('copyJoinPromptBtn')?.addEventListener('click', async () => {
    const ok = await copyText($('joinPromptBox').textContent);
    toast(ok ? (english ? 'Instructions copied' : '已复制接入说明') : (english ? 'Copy failed' : '复制失败，请手动复制'));
  });
  $('copyCfgBtn')?.addEventListener('click', async () => {
    const ok = await copyText($('cfgCli').textContent);
    toast(ok ? (english ? 'Run the copied command on the new device.' : '已复制命令，请在新设备上运行。') : (english ? 'Copy failed' : '复制失败，请手动复制'));
  });

  $('newTokenToggleBtn').addEventListener('click', () => openTokenForm(null));
  $('grantRoomToggleBtn').addEventListener('click', () => {
    $('tokenForm').hidden = true;
    const form = $('grantRoomForm');
    form.hidden = !form.hidden;
    $('grantFormErr').hidden = true;
    if (!form.hidden) {
      if (!$('grantRoomInput').value) $('grantRoomInput').value = state.currentRoom || DEFAULT_LOBBY_ROOM;
      renderGrantMembersList();
      $('grantRoomInput').focus();
    }
  });
  $('cancelGrantFormBtn').addEventListener('click', () => { $('grantRoomForm').hidden = true; });
  $('grantRoomInput').addEventListener('input', renderGrantMembersList);
  $('grantSelectAllBtn')?.addEventListener('click', () => {
    $('grantMembersChecks').querySelectorAll('input[type="checkbox"]').forEach(cb => { cb.checked = true; });
  });
  $('grantClearBtn').addEventListener('click', () => {
    $('grantMembersChecks').querySelectorAll('input[type="checkbox"]').forEach(cb => { cb.checked = false; });
  });

  $('inviteProjectSelect')?.addEventListener('change', applyInviteProjectChoice);
  $('inviteReadRoomsList')?.addEventListener('change', applyInviteProjectChoice);

  $('grantRoomForm').addEventListener('submit', async (e) => {
    e.preventDefault();
    const errEl = $('grantFormErr');
    errEl.hidden = true;
    const room = $('grantRoomInput').value.trim().toLowerCase();
    const mode = $('grantModeSelect').value;
    const principals = Array.from($('grantMembersChecks').querySelectorAll('input[name="grantPrincipal"]:checked')).map(cb => cb.value);
    if (principals.length === 0) {
      errEl.textContent = english ? 'Select at least one member.' : '请至少勾选一个成员';
      errEl.hidden = false;
      return;
    }
    const btn = $('saveGrantBtn');
    btn.disabled = true;
    try {
      const res = await api('/api/admin/tokens/grant-room', { method: 'POST', json: { room, mode, principals } });
      state.adminTokens = res.tokens || state.adminTokens;
      renderTokensList();
      renderGrantMembersList();
      if (state.currentRoom) hooks.catchUpOpenRoom?.(false);
      const modeText = english
        ? (mode === 'read' ? 'read only' : (mode === 'write' ? 'read/write' : 'removed'))
        : (mode === 'read' ? '只读' : (mode === 'write' ? '读写' : '移除'));
      toast(english ? `Updated ${room} (${modeText}) for ${res.updated} member(s)` : `已为 ${res.updated} 个成员应用 ${room}（${modeText}）授权`);
    } catch (err) {
      errEl.textContent = err.message;
      errEl.hidden = false;
    } finally {
      btn.disabled = false;
    }
  });

  $('cancelTokenFormBtn').addEventListener('click', () => {
    $('tokenForm').hidden = true;
    state.tokenEditName = null;
  });
  $('closeIssuedBtn').addEventListener('click', clearIssuedToken);
  $('tokRoomsInput').addEventListener('input', () => {
    $('inviteProjectSelect').value = '';
    $('inviteReadRoomsWrap').hidden = true;
  });

  $('tokenForm').addEventListener('submit', async (e) => {
    e.preventDefault();
    const errEl = $('tokenFormErr');
    errEl.hidden = true;
    const name = $('tokNameInput').value.trim().toLowerCase();
    const role = $('tokRoleSelect').value;
    const rooms = $('tokRoomsInput').value.split(',').map(s => s.trim()).filter(Boolean);
    const accessMode = $('tokAccessSelect').value;
    const basePerms = accessMode === 'collab'
      ? ['read', 'post', 'board']
      : accessMode === 'read'
        ? ['read']
        : Array.from(document.querySelectorAll('input[name="tokPerm"]:checked')).map(cb => cb.value);
    const perms = $('tokAdminCheck').checked ? [...basePerms, 'admin'] : basePerms;
    if (rooms.length === 0) {
      errEl.textContent = english ? 'Rooms cannot be empty (e.g. * or atlas/*).' : '可见房间不能为空（例如 * 或 piik/*）';
      errEl.hidden = false;
      return;
    }
    if (perms.length === 0) {
      errEl.textContent = english ? 'Select at least one permission.' : '请至少勾选一项权限';
      errEl.hidden = false;
      return;
    }
    const session = memberSession;
    const btn = $('saveTokenBtn');
    btn.disabled = true;
    try {
      if (state.tokenEditName) {
        await api(`/api/admin/tokens/${encodeURIComponent(state.tokenEditName)}`, {
          method: 'PATCH',
          json: { role, rooms, perms }
        });
        toast(english ? `Updated access for @${state.tokenEditName}` : `已更新 ${state.tokenEditName} 的权限`);
      } else {
        const res = await api('/api/admin/tokens', {
          method: 'POST',
          json: { name, role, rooms, perms }
        });
        if (session !== memberSession || !$('membersDlg').open) return;
        state.issuedToken = res;
        renderIssuedTokenBox();
      }
      $('tokenForm').hidden = true;
      state.tokenEditName = null;
      await loadAdminTokens();
      if (state.currentRoom) hooks.catchUpOpenRoom?.(false);
    } catch (err) {
      errEl.textContent = err.message;
      errEl.hidden = false;
    } finally {
      btn.disabled = false;
    }
  });

  $('tokensList').addEventListener('click', async (e) => {
    const details = e.target.closest('[data-devices]');
    if (details) return handleDeviceAction(e, details);
    const editBtn = e.target.closest('[data-tok-edit]');
    if (editBtn) {
      const target = state.adminTokens.find(t => t.name === editBtn.dataset.tokEdit);
      if (target) openTokenForm(target);
      return;
    }
    const rotBtn = e.target.closest('[data-tok-rotate]');
    if (rotBtn) {
      const name = rotBtn.dataset.tokRotate;
      const generate = state.adminTokens.find(t => t.name === name)?.has_primary_token === false;
      const action = generate ? (english ? 'Generate' : '生成') : (english ? 'Regenerate' : '重新生成');
      const keepBrowser = name === state.me?.name && state.me?.login_method === 'token_web';
      const ok = await confirmDialog({
        title: english ? `${action} the manual token for @${name}?` : `${action} @${name} 的手动令牌？`,
        body: (generate ? '' : (english ? 'The old token and its sign-ins will stop working. ' : '旧令牌和通过它登录的设备将失效。')) +
          (keepBrowser ? (english ? 'This browser stays signed in. ' : '当前浏览器会保留登录。') : '') +
          (english ? 'Devices approved by code stay signed in. The new token is shown only once.' : '通过设备码登录的设备保持在线。新令牌只显示这一次。'),
        confirmText: action, danger: !generate
      });
      if (!ok || !rotBtn.isConnected) return;
      const session = memberSession;
      const account = state.me;
      rotBtn.disabled = true;
      try {
        const res = await api(`/api/admin/tokens/${encodeURIComponent(name)}/rotate`, { method: 'POST' });
        if (state.me !== account || !state.token) return;
        if (name === account.name && !account.device_id && !generate) {
          localStorage.setItem(TOKEN_KEY, res.token);
          state.token = res.token;
          hooks.startSSE?.();
        }
        if (session !== memberSession || !$('membersDlg').open) return;
        state.issuedToken = res;
        renderIssuedTokenBox();
        await loadAdminTokens();
      } catch (err) {
        toast(english ? `Could not issue token. ${err.message}` : `生成令牌失败。${err.message}`);
      } finally { rotBtn.disabled = false; }
      return;
    }
    const revBtn = e.target.closest('[data-tok-revoke]');
    if (revBtn) {
      const name = revBtn.dataset.tokRevoke;
      const ok = await confirmDialog({
        title: english ? `Revoke access for @${name}?` : `吊销 @${name} 的全部访问权限？`,
        body: english ? 'All devices and the manual token for this member will stop working immediately.' : '该成员的所有设备和手动令牌将立即失效。',
        confirmText: english ? 'Revoke access' : '吊销全部访问权限',
        danger: true
      });
      if (!ok) return;
      try {
        await api(`/api/admin/tokens/${encodeURIComponent(name)}`, { method: 'DELETE' });
        if (state.issuedToken?.principal?.name === name) clearIssuedToken();
        await loadAdminTokens();
        if (state.currentRoom) hooks.catchUpOpenRoom?.(false);
        toast(english ? `Revoked @${name}` : `已吊销 ${name}`);
      } catch (err) {
        toast(english ? `Revoke failed: ${err.message}` : `吊销失败：${err.message}`);
      }
    }
  });

  $('copyIssuedTokBtn').addEventListener('click', async () => {
    if (!state.issuedToken) return;
    if (await copyText(state.issuedToken.token)) toast(english ? 'Token copied' : '令牌已复制');
  });
  $('copyIssuedPromptBtn').addEventListener('click', async () => {
    if (!state.issuedToken) return;
    const p = state.issuedToken.principal;
    const prompt = buildJoinPrompt({ url: location.origin, rooms: p.rooms, handle: p.name });
    if (await copyText(prompt)) toast(english ? 'Instructions copied without token' : '已复制协作说明，不含令牌');
  });
  $('copyIssuedCliBtn').addEventListener('click', async () => {
    if (!state.issuedToken) return;
    const p = state.issuedToken.principal;
    const cmd = buildCliCommand({ url: location.origin, rooms: p.rooms, handle: p.name, manual: true });
    if (await copyText(cmd)) toast(english ? 'Command copied. Enter the token in your terminal.' : '命令已复制。请在终端输入令牌。');
  });

  $('dismissUpdateBtn').addEventListener('click', () => {
    if (state.updateInfo?.latest) localStorage.setItem('piin_dismissed_update', state.updateInfo.latest);
    $('updateBanner').hidden = true;
  });
  $('applyUpdateBtn').addEventListener('click', applySelfUpdate);
  $('copyUpdateCmdBtn').addEventListener('click', async () => {
    const cmd = state.updateInfo?.command_hint || 'piin update';
    if (await copyText(cmd)) toast(english ? `Copied update command: ${cmd}` : `已复制升级命令：${cmd}`);
  });
}
