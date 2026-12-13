// Admin Member & Token Manager (one-step "邀请 Agent" flow + Bulk Room Grant)
// and Server Update check / 1-click self-update (moved cleanly out of tokensDlg into Me-menu + banner).

import {
  $, TOKEN_KEY, state, caps, buildCliCommand, buildJoinPrompt, api, toast
} from './state.js';
import { esc, icon, colorFor, copyText } from './markdown.js';
import { confirmDialog } from './dialogs.js';

let hooks = {};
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

export function renderTokensList() {
  const el = $('tokensList');
  if (!el) return;
  const list = state.adminTokens || [];
  if (list.length === 0) {
    el.innerHTML = `<div class="nav-empty">暂无已配置的 Token。</div>`;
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
          <button type="button" class="btn btn-sm" data-tok-edit="${esc(t.name)}">${icon('edit', 'i-sm')}<span>编辑</span></button>
          <button type="button" class="btn btn-sm" data-tok-rotate="${esc(t.name)}" title="生成全新 Token 并立即作废旧 Token">${icon('refresh', 'i-sm')}<span>重置</span></button>
          <button type="button" class="btn btn-sm btn-ghost btn-danger-ghost" data-tok-revoke="${esc(t.name)}" ${isSelf ? 'disabled title="不能吊销当前正在使用的账号"' : ''}>${icon('trash', 'i-sm')}<span>吊销</span></button>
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
    wrap.innerHTML = `<div class="grant-empty">当前所有成员均拥有全局 <code>*</code> 权限，无需按房批量授权。</div>`;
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

function renderInviteBroadcastRooms() {
  const wrap = $('inviteReadRoomsWrap');
  if (!wrap) return;
  const candidates = (state.rooms || []).filter(r => !r.project && r.name !== 'feedback');
  if (candidates.length === 0) {
    wrap.hidden = true;
    return;
  }
  wrap.hidden = false;
  $('inviteReadRoomsList').innerHTML = candidates.slice(0, 6).map(r => `
    <label class="invite-ro-chip"><input type="checkbox" name="inviteRoRoom" value="${esc(r.name)}" /> <span>#${esc(r.name)}:read</span></label>
  `).join('');
}

function applyInviteProjectChoice() {
  const sel = $('inviteProjectSelect');
  if (!sel) return;
  const v = sel.value;
  let base = [];
  if (v === '__feedback__') {
    base = ['feedback'];
    document.querySelectorAll('input[name="tokPerm"]').forEach(cb => {
      cb.checked = cb.value === 'read' || cb.value === 'post';
    });
  } else if (v) {
    base = [v, `${v}-*`];
    document.querySelectorAll('input[name="tokPerm"]').forEach(cb => {
      cb.checked = cb.value === 'read' || cb.value === 'post' || cb.value === 'board';
    });
  } else {
    base = ['*'];
  }
  const extraRead = Array.from(document.querySelectorAll('input[name="inviteRoRoom"]:checked'))
    .map(cb => `${cb.value}:read`)
    .filter(x => !base.includes('*') && !base.includes(x));
  $('tokRoomsInput').value = [...base, ...extraRead].join(', ');
}

export function openTokenForm(existing = null) {
  state.tokenEditName = existing ? existing.name : null;
  $('grantRoomForm').hidden = true;
  $('tokenForm').hidden = false;
  $('tokenFormErr').hidden = true;
  $('tokenFormHeading').textContent = existing ? `编辑成员权限 · ${existing.name}` : '一步邀请 Agent / 新建 Token';
  $('saveTokenBtn').textContent = existing ? '保存权限修改' : '签发 Token 并生成接入 Prompt';
  $('tokNameInput').value = existing ? existing.name : '';
  $('tokNameInput').disabled = Boolean(existing);
  $('tokRoleSelect').value = existing ? existing.role : 'agent';
  $('tokRoomsInput').value = existing ? (existing.rooms || ['*']).join(', ') : '*';
  const pickerRow = $('inviteQuickRow');
  if (pickerRow) pickerRow.hidden = Boolean(existing);
  if (!existing) {
    renderInviteBroadcastRooms();
    if ($('inviteProjectSelect')) $('inviteProjectSelect').value = '';
  }
  const permSet = new Set(existing ? (existing.perms || []) : ['read', 'post', 'board']);
  document.querySelectorAll('input[name="tokPerm"]').forEach(cb => {
    cb.checked = permSet.has(cb.value);
  });
  (existing ? $('tokRoomsInput') : $('tokNameInput')).focus();
}

export async function openTokensDialog(startCreate = false) {
  if (!caps().admin) return;
  state.issuedToken = null;
  renderIssuedTokenBox();
  $('tokenForm').hidden = true;
  $('grantRoomForm').hidden = true;
  if (!$('tokensDlg').open) $('tokensDlg').showModal();
  await loadAdminTokens();
  if (startCreate) openTokenForm(null);
}

async function loadAdminTokens() {
  try {
    const data = await api('/api/admin/tokens');
    state.adminTokens = data.tokens || [];
    renderTokensList();
    renderGrantMembersList();
  } catch (err) {
    toast(`加载成员列表失败：${err.message}`);
  }
}

export async function checkForUpdates(interactive = true) {
  const btn = $('meCheckUpdateBtn');
  if (btn) btn.disabled = true;
  try {
    const res = await api('/api/admin/update/check', { method: 'POST' });
    if (res.up_to_date) {
      renderUpdateBanner(null);
      if (interactive) toast(`当前已是最新版本 v${res.current}`);
    } else if (res.update) {
      localStorage.removeItem('piin_dismissed_update');
      const upd = { ...res.update, can_self_update: res.can_self_update, mode: res.mode, command_hint: res.command_hint };
      renderUpdateBanner(upd);
      if (interactive) {
        toast(res.can_self_update
          ? `发现新版本 v${res.update.latest}，可点左下角「一键更新并重启」`
          : `发现新版本 v${res.update.latest}（${res.command_hint || '运行 piin update'}）`);
      }
    }
  } catch (err) {
    if (interactive) toast(`检查更新失败：${err.message}`);
  } finally {
    if (btn) btn.disabled = false;
  }
}

async function applySelfUpdate() {
  const btn = $('applyUpdateBtn');
  const latest = state.updateInfo?.latest || '';
  const ok = await confirmDialog({
    title: `更新服务器到 v${latest || '最新版'}？`,
    body: '服务端将自动下载官方二进制、校验 SHA-256 并平滑重启，页面将在几秒内自动重连。',
    confirmText: '一键更新并重启'
  });
  if (!ok) return;
  btn.disabled = true;
  btn.textContent = '正在下载校验…';
  try {
    const res = await api('/api/admin/update', { method: 'POST' });
    if (!res.updated) {
      toast(`当前已是最新版本 v${res.current}`);
      renderUpdateBanner(null);
      return;
    }
    btn.textContent = res.restarting ? '已安装，正在重启…' : '已安装，请重启服务';
    toast(res.restarting ? `已升级到 v${res.latest}，服务正在平滑重启…` : `已升级到 v${res.latest}，请重启 Piin 进程`);
    if (res.restarting) {
      const deadline = Date.now() + 25000;
      const poll = async () => {
        if (Date.now() > deadline) {
          toast('服务仍在重启，请稍后手动刷新页面');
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
    btn.textContent = '一键更新并重启';
    toast(`自动更新失败：${err.message}`);
  }
}

function wireAdmin() {
  $('newTokenToggleBtn').addEventListener('click', () => openTokenForm(null));
  $('grantRoomToggleBtn').addEventListener('click', () => {
    $('tokenForm').hidden = true;
    const form = $('grantRoomForm');
    form.hidden = !form.hidden;
    $('grantFormErr').hidden = true;
    if (!form.hidden) {
      if (!$('grantRoomInput').value && state.currentRoom) $('grantRoomInput').value = state.currentRoom;
      renderGrantMembersList();
      $('grantRoomInput').focus();
    }
  });
  $('cancelGrantFormBtn').addEventListener('click', () => { $('grantRoomForm').hidden = true; });
  $('grantRoomInput').addEventListener('input', renderGrantMembersList);
  $('grantSelectInternalBtn').addEventListener('click', () => {
    $('grantMembersChecks').querySelectorAll('.grant-member-chip').forEach(lbl => {
      const cb = lbl.querySelector('input[type="checkbox"]');
      if (cb) cb.checked = lbl.dataset.extBot !== '1';
    });
  });
  $('grantClearBtn').addEventListener('click', () => {
    $('grantMembersChecks').querySelectorAll('input[type="checkbox"]').forEach(cb => { cb.checked = false; });
  });

  // One-step invite project picker & broadcast :read checkboxes
  $('inviteProjectSelect')?.addEventListener('change', applyInviteProjectChoice);
  $('inviteReadRoomsList')?.addEventListener('change', applyInviteProjectChoice);

  // D2 FIX: After admin mutations, use catchUpOpenRoom() + refreshMembers — NEVER selectRoom(currentRoom)!
  $('grantRoomForm').addEventListener('submit', async (e) => {
    e.preventDefault();
    const errEl = $('grantFormErr');
    errEl.hidden = true;
    const room = $('grantRoomInput').value.trim().toLowerCase();
    const mode = $('grantModeSelect').value;
    const principals = Array.from($('grantMembersChecks').querySelectorAll('input[name="grantPrincipal"]:checked')).map(cb => cb.value);
    if (principals.length === 0) {
      errEl.textContent = '请至少勾选一个成员';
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
      const modeText = mode === 'read' ? '只读' : (mode === 'write' ? '读写' : '移除');
      toast(`已为 ${res.updated} 个成员应用 #${room}（${modeText}）授权`);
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
  $('closeIssuedBtn').addEventListener('click', () => {
    state.issuedToken = null;
    renderIssuedTokenBox();
  });
  $('tokenRoomPresets').addEventListener('click', (e) => {
    const btn = e.target.closest('[data-room-preset]');
    if (!btn) return;
    $('tokRoomsInput').value = btn.dataset.roomPreset;
    if (btn.dataset.roomPreset === 'feedback') {
      document.querySelectorAll('input[name="tokPerm"]').forEach(cb => {
        cb.checked = cb.value === 'read' || cb.value === 'post';
      });
    }
  });

  $('tokenForm').addEventListener('submit', async (e) => {
    e.preventDefault();
    const errEl = $('tokenFormErr');
    errEl.hidden = true;
    const name = $('tokNameInput').value.trim().toLowerCase();
    const role = $('tokRoleSelect').value;
    const rooms = $('tokRoomsInput').value.split(',').map(s => s.trim()).filter(Boolean);
    const perms = Array.from(document.querySelectorAll('input[name="tokPerm"]:checked')).map(cb => cb.value);
    if (rooms.length === 0) {
      errEl.textContent = '可见房间不能为空（例如 * 或 feedback）';
      errEl.hidden = false;
      return;
    }
    if (perms.length === 0) {
      errEl.textContent = '请至少勾选一项权限';
      errEl.hidden = false;
      return;
    }
    const btn = $('saveTokenBtn');
    btn.disabled = true;
    try {
      if (state.tokenEditName) {
        await api(`/api/admin/tokens/${encodeURIComponent(state.tokenEditName)}`, {
          method: 'PATCH',
          json: { role, rooms, perms }
        });
        toast(`已更新 ${state.tokenEditName} 的权限`);
      } else {
        const res = await api('/api/admin/tokens', {
          method: 'POST',
          json: { name, role, rooms, perms }
        });
        state.issuedToken = res;
        renderIssuedTokenBox();
        toast(`已签发 ${res.principal.name} 的 Token`);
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
    const editBtn = e.target.closest('[data-tok-edit]');
    if (editBtn) {
      const target = state.adminTokens.find(t => t.name === editBtn.dataset.tokEdit);
      if (target) openTokenForm(target);
      return;
    }
    const rotBtn = e.target.closest('[data-tok-rotate]');
    if (rotBtn) {
      const name = rotBtn.dataset.tokRotate;
      const ok = await confirmDialog({
        title: `重置 ${name} 的 Token？`,
        body: '旧 Token 将立即失效，使用该 Token 的 Agent 需要重新运行 `piin join`。',
        confirmText: '确认重置',
        danger: true
      });
      if (!ok) return;
      try {
        const res = await api(`/api/admin/tokens/${encodeURIComponent(name)}/rotate`, { method: 'POST' });
        state.issuedToken = res;
        if (state.me && name === state.me.name) {
          localStorage.setItem(TOKEN_KEY, res.token);
          state.token = res.token;
          hooks.startSSE?.();
        }
        renderIssuedTokenBox();
        toast(`已重置 ${name} 的 Token`);
      } catch (err) {
        toast(`重置失败：${err.message}`);
      }
      return;
    }
    const revBtn = e.target.closest('[data-tok-revoke]');
    if (revBtn) {
      const name = revBtn.dataset.tokRevoke;
      const ok = await confirmDialog({
        title: `永久吊销 ${name}？`,
        body: `成员 ${name} 将立即失去所有房间访问权限且无法恢复。`,
        confirmText: '永久吊销',
        danger: true
      });
      if (!ok) return;
      try {
        await api(`/api/admin/tokens/${encodeURIComponent(name)}`, { method: 'DELETE' });
        if (state.issuedToken?.principal?.name === name) {
          state.issuedToken = null;
          renderIssuedTokenBox();
        }
        await loadAdminTokens();
        if (state.currentRoom) hooks.catchUpOpenRoom?.(false);
        toast(`已吊销 ${name}`);
      } catch (err) {
        toast(`吊销失败：${err.message}`);
      }
    }
  });

  $('copyIssuedTokBtn').addEventListener('click', async () => {
    if (!state.issuedToken) return;
    if (await copyText(state.issuedToken.token)) toast('Token 已复制');
  });
  $('copyIssuedPromptBtn').addEventListener('click', async () => {
    if (!state.issuedToken) return;
    const p = state.issuedToken.principal;
    const prompt = buildJoinPrompt({ url: location.origin, token: state.issuedToken.token, rooms: p.rooms, handle: p.name });
    if (await copyText(prompt)) toast('已复制拉人 Prompt（含专属 Token）');
  });
  $('copyIssuedCliBtn').addEventListener('click', async () => {
    if (!state.issuedToken) return;
    const p = state.issuedToken.principal;
    const firstRoom = (p.rooms || []).map(r => r.replace(/:read$/, '')).find(r => r !== '*' && !r.includes('*')) || '';
    const cmd = buildCliCommand({ url: location.origin, token: state.issuedToken.token, room: firstRoom, handle: p.name });
    if (await copyText(cmd)) toast('已复制 CLI 接入命令');
  });

  // Update banner buttons
  $('dismissUpdateBtn').addEventListener('click', () => {
    if (state.updateInfo?.latest) localStorage.setItem('piin_dismissed_update', state.updateInfo.latest);
    $('updateBanner').hidden = true;
  });
  $('applyUpdateBtn').addEventListener('click', applySelfUpdate);
  $('copyUpdateCmdBtn').addEventListener('click', async () => {
    const cmd = state.updateInfo?.command_hint || 'piin update';
    if (await copyText(cmd)) toast(`已复制升级命令：${cmd}`);
  });
}
