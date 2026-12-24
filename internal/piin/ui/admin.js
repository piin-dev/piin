import { english } from './language.js';
// Unified "成员与接入" (Members, CLI Quick Connect, One-Step Agent Invite, Bulk Grant)
// and Server Update check / 1-click self-update.

import {
  $, TOKEN_KEY, DEFAULT_LOBBY_ROOM, DEFAULT_PROJECT_SLUG, state, caps, splitRoom,
  buildCliCommand, buildJoinPrompt, api, toast
} from './state.js';
import { esc, icon, renderAvatarHTML, copyText } from './markdown.js';
import { confirmDialog } from './dialogs.js';
import { activeProjects } from './nav.js';
import { basePermissions, grantTarget, memberQuery, projectAccess, projectChoices, roomRules, startAccess, startGrant, wireAccess } from './access.js';

let hooks = {};
let memberSession = 0;
let memberLoad = 0;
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
  // Presets are applied on save. Keep the current custom selection across mode changes.
  $('tokCustomPermsWrap').hidden = mode !== 'custom';
  const hint = $('baseAccessHint');
  hint.hidden = mode === 'custom';
  hint.textContent = mode === 'custom' ? '' : mode === 'read'
    ? (english ? 'All selected rooms are read-only. “Use base” follows later changes here.' : '已选房间当前都只读。选「沿用基础」的房间会随基础权限一起变化。')
    : (english ? 'Collaborators can post, upload files and edit boards.' : '协作成员可以发消息、上传附件和编辑白板。');
}

function memberGroupInfo(member, projectLabels) {
  const rooms = member.rooms || [];
  if (rooms.some(r => r === '*' || r === '*:read')) {
    return { key: '__global__', label: english ? 'Workspace' : '全局', rank: 0 };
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

function memberDevices(member, isSelf, open) {
  const devices = member.devices || [];
  const last = devices.length === 1 && !member.has_primary_token;
  const name = esc(member.name);
  const issueLabel = member.has_primary_token === false ? (english ? 'Generate token' : '生成令牌') : (english ? 'Regenerate token' : '重新生成令牌');
  return `<div class="member-devices" data-devices="${name}" id="devices-${name}" ${open ? '' : 'hidden'}>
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
    <div class="device-line">
      <button type="button" class="btn btn-sm" data-tok-rotate="${name}">${icon('refresh', 'i-sm')}<span>${issueLabel}</span></button>
      <button type="button" class="btn btn-sm btn-ghost btn-danger-ghost" data-tok-revoke="${name}" ${isSelf ? 'disabled' : ''}>${icon('trash', 'i-sm')}<span>${english ? 'Revoke member' : '吊销成员'}</span></button>
    </div>
  </div>`;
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
  const expanded = new Set([...el.querySelectorAll('[data-devices]:not([hidden])')].map(d => d.dataset.devices));
  const query = memberQuery($('memberSearchInput').value);
  const projects = activeProjects();
  const project = projects.find(p => p.slug === $('memberProjectFilter').value);
  const projectLabels = new Map(projects.map(p => [p.slug, p.label]));
  const myName = state.me?.name || '';

  const filtered = [], outside = [];
  for (const t of list) {
    const group = memberGroupInfo(t, projectLabels);
    const reachable = project && t.accessible_rooms?.filter(r => splitRoom(r)?.project === project.slug);
    if (project && !reachable?.length) {
      // A name search can also start a grant without leaving this project.
      if (query && t.name.includes(query)) outside.push({member:t, perm:{text:english ? 'No access' : '未授权'}});
      continue;
    }
    const perm = project ? {text: projectAccess(project.rooms, t.rooms, t.perms)} : formatPermSummary(t.perms || []);
    const terms = project ? [project.label, ...reachable] :
      [group.label, ...t.rooms.map(r => projectLabels.get(splitRoom(r)?.project)), ...t.rooms, ...t.perms];
    const haystack = [t.name, t.role, t.role === 'human' ? '人类' : '', ...terms, perm.text,
      ...(t.devices || []).map(d => d.label)].join(' ').toLowerCase();
    if (haystack.includes(query)) filtered.push({member:t, group, perm});
  }
  if (metaEl) {
    metaEl.textContent = project
      ? (query ? (english ? 'Matches · ' : '搜索结果 · ') : '') + (english ? `${filtered.length} with access` : `${filtered.length} 人可访问`)
      : query ? (english ? `${filtered.length} of ${list.length}` : `${filtered.length} / ${list.length} 名成员`)
      : (english ? `${list.length} members` : `共 ${list.length} 名成员`);
  }
  if (!filtered.length && !outside.length) {
    el.innerHTML = `<div class="nav-empty">${english ? 'No matching members.' : '没有匹配的成员。'}</div>`;
    return;
  }

  const renderMemberRow = ({ member: t, perm, group }) => {
    const isSelf = t.name === myName;
    const open = expanded.has(t.name);
    const devices = english ? 'Devices & tokens' : '设备与令牌';
    const access = group ? (english ? 'Edit access' : '编辑权限') : (english ? 'Set access' : '设置权限');
    const roleLabel = t.role === 'human' ? (english ? 'Human' : '人类') : 'Agent';
    const roomsHTML = project ? '' : (t.rooms || []).map(r => {
      const base = r.replace(/:read$/, '');
      const project = base.endsWith('/*') && splitRoom(base)?.project;
      const label = base === '*' ? (english ? 'All projects' : '所有项目')
        : project ? (projectLabels.get(project) || project) : base;
      const ro = r.endsWith(':read');
      return `<span class="token-tag${ro ? ' token-tag-ro' : ''}" title="${esc(r)}">${esc(label)}${ro ? `<em>${english ? 'Read only' : '只读'}</em>` : ''}</span>`;
    }).join('');
    return `
      <div class="token-row">
        <div class="token-row-main">
          ${renderAvatarHTML(t.name, t.role || '')}
          <div class="token-row-info">
            <div class="token-row-name">
              <span>${esc(t.name)}</span>
              <span class="pill">${roleLabel}</span>
              ${project && t.perms.includes('admin') ? `<span class="pill">${english ? 'Admin' : '管理员'}</span>` : ''}
              ${isSelf ? `<span class="pill pill-accent">${english ? 'You' : '当前登录'}</span>` : ''}
            </div>
            <div class="token-row-acl">
              ${roomsHTML}
              <span class="token-perm-label${perm.custom ? ' token-perm-custom' : ''}">${!project ? (english ? 'Base · ' : '基础 · ') : ''}${esc(perm.text)}</span>
              ${project && group?.key === '__global__' ? (english ? 'Workspace' : '含全局授权') : ''}
            </div>
          </div>
        </div>
        <div class="token-row-actions">
          <button type="button" class="btn btn-sm" data-tok-edit="${esc(t.name)}" aria-label="${access} · @${esc(t.name)}">${icon('edit', 'i-sm')}<span>${access}</span></button>
          <button type="button" class="btn btn-sm btn-ghost" data-toggle-devices aria-expanded="${open}" aria-controls="devices-${esc(t.name)}" aria-label="${devices} · @${esc(t.name)}" title="${devices}">${icon('key', 'i-sm')}<span>${devices}</span>${icon('chevron', 'i-sm')}</button>
        </div>
        ${memberDevices(t, isSelf, open)}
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

  // Show project-specific members first. Workspace-wide grants still count.
  if (project) {
    filtered.sort((a,b) => Number(a.group.key === '__global__') - Number(b.group.key === '__global__') || a.member.name.localeCompare(b.member.name));
    el.innerHTML = filtered.map(renderMemberRow).join('');
    if (outside.length) el.insertAdjacentHTML('beforeend',
      `<div class="field-label">${english ? 'Other members without access' : '尚未授权的成员'}</div>` + outside.map(renderMemberRow).join(''));
    return;
  }
  const groups = new Map();
  for (const item of filtered) {
    if (!groups.has(item.group.key)) groups.set(item.group.key, { ...item.group, items: [] });
    groups.get(item.group.key).items.push(item);
  }
  const sortedGroups = Array.from(groups.values()).sort((a, b) =>
    (a.rank - b.rank) || a.label.localeCompare(b.label)
  );
  el.innerHTML = sortedGroups.map(g => {
    g.items.sort((a, b) => (rankMember(a) - rankMember(b)) || a.member.name.localeCompare(b.member.name));
    const isOpen = Boolean(query) || !collapsedMemberGroups.has(g.key);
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

let returnTo;
function showAccessForm(form, title) {
  returnTo = document.activeElement;
  $('memberFeedback').textContent = '';
  $('membersHome').hidden = true;
  $('membersTitle').textContent = title;
  form.hidden = false;
  saving(form, false);
  form.querySelector('.access-scroll').scrollTop = 0;
  form.querySelector('.field-error').hidden = true;
}

function saving(form, busy) {
  form.inert = busy;
  form.setAttribute('aria-busy', String(busy));
  const save = form.querySelector('[type="submit"]');
  if (busy) save.insertAdjacentHTML('afterbegin', icon('spinner', 'spin'));
  else save.querySelector('svg')?.remove();
}

function accessError(err) {
  if (english) return err.message;
  if (err.message.includes('at least one admin principal')) return '至少保留一名可以管理工作区的管理员。';
  if (err.message.includes('no remaining rooms')) return '不能移除成员的最后一项授权。请先给该成员选择其他房间。';
  if (err.message.includes('already exists')) return '成员名已存在，请换一个名字或编辑已有成员。';
  if (err.message.includes('invalid room')) return '请检查项目名、房间名和只读后缀。';
  if (!err.status) return '保存失败，请检查网络连接后重试。';
  return err.message;
}

async function refreshAccess(selfChanged) {
  const session = memberSession;
  if (selfChanged) {
    try {
      await hooks.refreshRooms(true);
    } catch {
      if (session !== memberSession) return;
      $('memberFeedback').textContent = english ? 'Saved. Sync to refresh your access.' : '已保存，请同步以刷新自己的权限。';
      return;
    }
  }
  if (session === memberSession && state.currentRoom) hooks.catchUpOpenRoom?.(false);
}

function closeAccessForm() {
  $('membersTitle').textContent = english ? 'Members & setup' : '成员与接入';
  $('tokenForm').hidden = $('grantRoomForm').hidden = true;
  $('membersHome').hidden = false;
  state.tokenEditName = null;
  if ($('membersDlg').open) {
    (returnTo?.isConnected ? returnTo : $('memberSearchInput')).focus();
  }
  returnTo = null;
}

function openTokenForm(existing = null) {
  if (!caps().admin) return;
  state.tokenEditName = existing?.name || null;
  showAccessForm($('tokenForm'), existing ? (english ? 'Edit access' : '编辑权限') + ' · @' + existing.name
    : (english ? 'Invite a member' : '邀请新成员'));
  $('saveTokenBtn').textContent = existing ? (english ? 'Save' : '保存权限') : (english ? 'Create and show token' : '创建并显示令牌');
  $('tokNameInput').value = existing?.name || '';
  $('tokNameField').hidden = $('tokNameInput').disabled = !!existing;
  $('tokRoleSelect').value = existing?.role || 'agent';
  const info = classifyPerms(existing ? existing.perms : ['read','post','board']);
  $('tokAccessSelect').value = info.mode;
  $('tokAdminCheck').checked = info.isAdmin;
  document.querySelectorAll('input[name="tokPerm"]').forEach(cb => { cb.checked = info.set.has(cb.value); });
  syncAccessUI(info.mode);
  startAccess(existing);
  (existing ? $('tokRoleSelect') : $('tokNameInput')).focus({preventScroll:true});
}

export async function openMembersDialog(startCreate = false) {
  const origin = location.origin;
  const room = state.currentRoom || state.rooms.find(r => !r.archived_at && !r.read_only)?.name || state.rooms[0]?.name || DEFAULT_LOBBY_ROOM;
  $('detectedServerUrl').textContent = origin;
  $('cfgCli').textContent = buildCliCommand({ url: origin, room });
  $('joinPromptBox').textContent = buildJoinPrompt({ url: origin, room });
  $('tsCmd').textContent = `tailscale serve --bg ${location.port || '8765'}`;

  const isAdmin = caps().admin;
  const session = ++memberSession;
  closeAccessForm();
  $('connectHelp').open = !isAdmin;
  $('membersAdminSection').hidden = !isAdmin;
  if (isAdmin) {
    clearIssuedToken();
    $('memberFeedback').textContent = '';
  }
  if (!$('membersDlg').open) $('membersDlg').showModal();
  if (isAdmin) {
    await loadAdminTokens();
    if (startCreate && session === memberSession && $('membersDlg').open) openTokenForm();
  }
}

export async function fetchAdminTokens() {
  const data = await api('/api/admin/tokens', {cache:'no-store'});
  return data.tokens || [];
}

export async function loadAdminTokens() {
  const session = memberSession;
  const load = ++memberLoad;
  const current = () => session === memberSession && load === memberLoad && $('membersDlg').open;
  const retry = $('reloadMembers');
  const editing = document.activeElement?.dataset.tokEdit;
  retry.hidden = true;
  $('grantRoomToggleBtn').disabled = true;
  $('tokensList').inert = true;
  if (!state.adminTokens.length) $('memberCountMeta').textContent = english ? 'Loading members…' : '正在加载成员…';
  try {
    const members = await fetchAdminTokens();
    if (!current()) return;
    state.adminTokens = members;
    projectChoices();
    renderTokensList();
    $('tokensList').inert = false;
    $('grantRoomToggleBtn').disabled = !members.length;
    if (editing && !$('membersHome').hidden && !document.activeElement?.closest('#membersHome')) {
      const row = [...$('tokensList').querySelectorAll('[data-tok-edit]')].find(b => b.dataset.tokEdit === editing);
      (row || $('memberSearchInput')).focus();
    }
  } catch (err) {
    if (!current()) return;
    state.adminTokens = [];
    $('tokensList').replaceChildren();
    $('membersToolbar').hidden = true;
    $('memberCountMeta').textContent = english ? 'Could not refresh members.' : '成员列表刷新失败。';
    retry.hidden = false;
    if (!$('membersHome').hidden) retry.focus();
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
    closeAccessForm();
    clearIssuedToken();
    state.adminTokens = [];
    collapsedMemberGroups.clear();
    if ($('memberSearchInput')) $('memberSearchInput').value = '';
    if ($('memberCountMeta')) $('memberCountMeta').textContent = '';
    $('tokensList').replaceChildren();
    $('grantMembersChecks').replaceChildren();
    $('accessList').replaceChildren();
    $('memberProjectFilter').replaceChildren();
    $('grantScopeSelect').replaceChildren();
    $('memberFeedback').textContent = '';
    $('tokRoomsInput').defaultValue = '';
    $('tokenForm').reset();
    $('grantRoomForm').reset();
    $('accessCount').textContent = $('accessHint').textContent = '';
    $('grantFormErr').textContent = $('tokenFormErr').textContent = '';
  });
  $('memberSearchInput')?.addEventListener('input', renderTokensList);
  $('tokensList')?.addEventListener('toggle', (e) => {
    const groupEl = e.target;
    if (!(groupEl instanceof HTMLDetailsElement) || !groupEl.dataset.memberGroup) return;
    if ($('memberSearchInput').value.trim() || $('memberProjectFilter').value) return;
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

  wireAccess();
  $('memberProjectFilter').addEventListener('change', () => {
    $('memberFeedback').textContent = '';
    renderTokensList();
  });
  $('reloadMembers').onclick = loadAdminTokens;
  $('newTokenToggleBtn').addEventListener('click', () => openTokenForm());
  $('grantRoomToggleBtn').addEventListener('click', () => {
    if (!caps().admin) return;
    showAccessForm($('grantRoomForm'), english ? 'Bulk access' : '批量授权');
    startGrant();
    $('grantScopeSelect').focus({preventScroll:true});
  });
  $('membersDlg').addEventListener('cancel', e => {
    if (!$('membersHome').hidden) return;
    e.preventDefault();
    if (!$('membersDlg').querySelector('.access-form:not([hidden])[inert]')) closeAccessForm();
  });
  $('cancelGrantFormBtn').onclick = $('cancelTokenFormBtn').onclick = closeAccessForm;
  $('closeIssuedBtn').addEventListener('click', clearIssuedToken);

  $('grantRoomForm').addEventListener('submit', async e => {
    e.preventDefault();
    const form = e.currentTarget;
    const room = grantTarget(), mode = $('grantModeSelect').value;
    const principals = [...form.querySelectorAll('[name="grantPrincipal"]:enabled:checked')].map(cb => cb.value);
    if (form.inert || !principals.length || !room) return;
    const session = memberSession;
    if (mode === 'revoke') {
      const ok = await confirmDialog({
        title: english ? 'Remove this grant?' : '移除此项授权？',
        body: room + ' · ' + principals.map(name => '@' + name).join(', '),
        confirmText: english ? 'Remove' : '移除授权', danger:true
      });
      if (!ok || session !== memberSession || form.hidden) return;
    }
    const errEl = $('grantFormErr');
    errEl.hidden = true;
    saving(form, true);
    try {
      const res = await api('/api/admin/tokens/grant-room', {method:'POST', json:{room, mode, principals}});
      if (session !== memberSession || !$('membersDlg').open) return;
      state.adminTokens = res.tokens;
      renderTokensList();
      closeAccessForm();
      $('memberFeedback').textContent = english ? `Updated ${res.updated} member${res.updated === 1 ? '' : 's'}` : `已更新 ${res.updated} 位成员`;
      await refreshAccess(principals.includes(state.me.name));
    } catch (err) {
      if (session !== memberSession) return;
      errEl.textContent = accessError(err);
      errEl.hidden = false;
    } finally {
      if (session === memberSession) saving(form, false);
    }
  });

  $('tokenForm').addEventListener('submit', async e => {
    e.preventDefault();
    const form = e.currentTarget;
    if (form.inert) return;
    const errEl = $('tokenFormErr');
    errEl.hidden = true;
    const name = $('tokNameInput').value.trim().toLowerCase();
    const role = $('tokRoleSelect').value;
    const rooms = roomRules();
    const perms = basePermissions();
    if ($('tokAdminCheck').checked) perms.push('admin');
    if (rooms.length === 0 || perms.length === 0) {
      errEl.textContent = !rooms.length
        ? (english ? 'Choose at least one project or room.' : '请至少选择一个项目或房间。')
        : (english ? 'Select at least one permission.' : '请至少勾选一项权限。');
      errEl.hidden = false;
      return;
    }
    const session = memberSession;
    const edit = state.tokenEditName;
    saving(form, true);
    try {
      if (edit) {
        const previous = state.adminTokens.find(t => t.name === edit);
        const changes = {};
        if (role !== previous.role) changes.role = role;
        if (rooms.join() !== previous.rooms.join()) changes.rooms = rooms;
        if (perms.length !== previous.perms.length || perms.some(p => !previous.perms.includes(p))) changes.perms = perms;
        if (!Object.keys(changes).length) {
          closeAccessForm();
          return;
        }
        await api(`/api/admin/tokens/${encodeURIComponent(edit)}`, {method:'PATCH', json:changes});
        if (session !== memberSession || !$('membersDlg').open) return;
        closeAccessForm();
        $('memberFeedback').textContent = english ? `Saved @${edit}` : `已保存 @${edit}`;
      } else {
        const res = await api('/api/admin/tokens', {method:'POST', json:{name, role, rooms, perms}});
        if (session !== memberSession || !$('membersDlg').open) return;
        closeAccessForm();
        state.issuedToken = res;
        renderIssuedTokenBox();
      }
      await refreshAccess(edit === state.me.name);
      if (session !== memberSession || !$('membersDlg').open || !caps().admin) return;
      await loadAdminTokens();
    } catch (err) {
      if (session !== memberSession) return;
      errEl.textContent = accessError(err);
      errEl.hidden = false;
    } finally {
      if (session === memberSession) saving(form, false);
    }
  });

  $('tokensList').addEventListener('click', async (e) => {
    const toggle = e.target.closest('[data-toggle-devices]');
    if (toggle) {
      const panel = $(toggle.getAttribute('aria-controls'));
      panel.hidden = !panel.hidden;
      toggle.setAttribute('aria-expanded', String(!panel.hidden));
      if (!panel.hidden) toggle.closest('.token-row').scrollIntoView({block:'nearest'});
      return;
    }
    const details = e.target.closest('[data-devices]');
    if (details && e.target.closest('[data-device-join], [data-device-remove]')) return handleDeviceAction(e, details);
    const editBtn = e.target.closest('[data-tok-edit]');
    if (editBtn) {
      const target = state.adminTokens.find(t => t.name === editBtn.dataset.tokEdit);
      if (target) {
        openTokenForm(target);
        returnTo = editBtn;
      }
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
