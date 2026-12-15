// Device approval is an admin overlay. A join link never selects or reads a room.
import { $, state, caps, api, parseHash, toast } from './state.js';
import { english } from './language.js';
import { esc } from './markdown.js';
import { confirmDialog } from './dialogs.js';
import { fetchAdminTokens, loadAdminTokens } from './admin.js';

const text = (zh, en) => english ? en : zh;
const endpoint = '/api/admin/join-requests';
const labels = {
  pending: text('待核对', 'Pending'),
  approved: text('已批准，等待设备保存', 'Approved · Waiting for device'),
  claimed: text('设备已保存', 'Saved on device'),
  verified: text('已验证可访问', 'Access verified'),
  unconfirmed: text('未收到设备确认', 'Device unconfirmed'),
  denied: text('已拒绝', 'Denied'),
  cancelled: text('设备已取消', 'Cancelled by device'),
  expired: text('申请已过期', 'Expired')
};
const time = value => new Date(value).toLocaleTimeString(english ? 'en' : 'zh-CN', {hour:'2-digit', minute:'2-digit'});
let requests = [];
let members = null;
let selected = '';
let revision = 0;

function message(body) {
  $('joinReview').textContent = body;
  $('joinFoot').hidden = false;
}

function showError(body) {
  $('joinError').textContent = body;
  $('joinError').hidden = false;
}

export function resetJoinReview() {
  revision++;
  requests = [];
  members = null;
  selected = '';
  if ($('joinDlg').open) $('joinDlg').close();
  $('joinNotice').hidden = true;
  $('joinSelect').replaceChildren();
  $('joinReview').replaceChildren();
  $('joinError').hidden = true;
}

export function receiveJoinRequests(snapshot) {
  if (!caps().admin || !state.token || !Array.isArray(snapshot.requests)) return;
  revision++;
  requests = snapshot.requests;
  const n = snapshot.pending_count;
  $('joinNotice').hidden = !n;
  $('joinCount').textContent = text(`${n} 台设备申请加入`, `${n} device request${n === 1 ? '' : 's'}`);
  $('joinHistory').textContent = text('设备接入申请', 'Device requests') + (n ? ' · ' + n : '');
  if (members && $('joinDlg').open) render();
}

async function refresh() {
  const current = ++revision;
  const account = state.me;
  $('joinError').hidden = true;
  try {
    const [snapshot, list] = await Promise.all([api(endpoint, {cache:'no-store'}), fetchAdminTokens()]);
    if (account !== state.me || !$('joinDlg').open || !state.token) return;
    members = list;
    if (current === revision) receiveJoinRequests(snapshot);
    else render(); // An SSE snapshot arrived while the member list was loading.
  } catch (e) {
    if (account !== state.me || !$('joinDlg').open) return;
    if (e.status === 403) resetJoinReview();
    else {
      message(text('暂时无法加载申请或成员。', 'Could not load requests or members.'));
      showError(text('请刷新后重试。', 'Refresh to try again.'));
    }
  }
}

function statusText(r) {
  switch (r.status) {
    case 'approved': return text(`等待设备确认，截止 ${time(r.claim_expires_at)}。`, `Waiting for confirmation until ${time(r.claim_expires_at)}.`);
    case 'claimed': return r.verify_error
      ? text('未能验证房间访问。请检查房间和成员权限。', 'Room verification failed. Check the room and member access.')
      : text('正在验证房间访问。', 'Checking room access.');
    case 'verified': return r.can_post === false ? text('已加入 · 只读', 'Joined · Read only') :
      r.can_post === true ? text('已加入 · 可收发消息', 'Joined · Can read and post') : labels.verified;
    case 'unconfirmed': return text('设备可能已经保存。授权仍有效，可在成员列表中撤销。', 'Access is still valid. The device may have saved it. Revoke access in Members if needed.');
    case 'denied': return r.deny_reason || text('未授予访问权限。', 'No access granted.');
    default: return text('请在设备上重新运行 piin join。', 'Run piin join again on the device.');
  }
}

function render() {
  const list = $('joinSelect');
  const panel = $('joinReview');
  if (!selected) selected = (requests.find(r => r.status === 'pending') || requests[0])?.code || '';
  const r = requests.find(item => item.code === selected);
  list.replaceChildren(...requests.map(item => new Option(
    `${item.code} · ${item.requested_name} · ${labels[item.status]}`, item.code
  )));
  if (!r && selected) list.prepend(new Option(selected, selected));
  list.value = selected;
  list.hidden = list.options.length <= 1;
  if (!r) {
    $('joinError').hidden = true;
    message(selected ? text('找不到这个核对码，请确认链接或重新申请。', 'Code not found. Check the link or request access again.')
      : text('暂无设备申请。新设备运行 piin join 后会显示在这里。', 'No requests. Run piin join on the new device to start.'));
    return;
  }
  // A sibling request or reconnect must not reset the current form.
  if (r.status === 'pending' && $('joinForm')?.dataset.request === r.id) return;
  $('joinError').hidden = true;
  $('joinFoot').hidden = r.status === 'pending';
  const device = r.device_name || text('未命名设备', 'Unnamed device');
  const name = r.principal?.name || r.requested_name;
  const room = r.verified_room || r.default_room || r.requested_room || '';
  const detail = r.status === 'pending' && room
    ? text(`申请以 @${name} 加入 ${room}`, `Sign in as @${name} in ${room}`)
    : `@${name}${room ? ' · ' + room : ''}`;
  const head = `<div class="join-device"><div><strong>${esc(device)}</strong>
    <div class="join-detail">${esc(detail)}</div></div>
    <code>${esc(r.code)}</code></div>`;
  if (r.status !== 'pending') {
    panel.innerHTML = head + `<div class="join-result" role="status"><strong>${esc(labels[r.status])}</strong>
      <p>${esc(statusText(r))}</p></div>`;
    return;
  }
  renderPending(r, head, device, room);
}

function renderPending(r, head, device, room) {
  const active = state.rooms.filter(item => !item.archived_at);
  const initial = room || active.find(item => item.name === state.currentRoom)?.name || '';
  const matched = members.find(m => m.name === r.requested_name);
  const direct = Boolean(matched);
  const adminLabel = text('管理员', 'Admin');
  const isAdmin = m => m.perms.includes('admin');
  $('joinReview').innerHTML = head + `
    <p class="join-hint">${text('请确认此码与新设备上显示的一致。', 'Check this code on your new device.')}
      ${text('有效至', 'Expires at')} ${esc(time(r.expires_at))}</p>
    <form id="joinForm" data-request="${esc(r.id)}" autocomplete="off">
      <div id="joinSummary" ${direct ? '' : 'hidden'}>
        <strong>${text('沿用已有权限', 'Existing access')}</strong>
        <button class="btn btn-ghost btn-sm" type="button" id="joinAdjust" aria-controls="joinIdentity">
          ${text('更改成员', 'Change member')}
        </button>
      </div>
      <div id="joinIdentity" ${direct ? 'hidden' : ''}>
        <label class="field-label" for="joinMember">${text('登录身份', 'Sign in as')}</label>
        <select id="joinMember" class="input">
          <option value="">${text('新建成员', 'Create a member')}</option>
          <optgroup label="${text('已有成员', 'Existing members')}">
            ${members.map(m => `<option value="${esc(m.name)}">@${esc(m.name)}${isAdmin(m) ? ' · ' + adminLabel : ''}</option>`).join('')}
          </optgroup>
        </select>
      </div>
      <div id="joinExisting" hidden>
        <p class="join-access" id="joinGrants"></p>
        <p class="field-hint" id="joinExistingHint"></p>
        <button type="button" class="btn btn-sm" id="joinChooseRoom" aria-controls="joinRoomChoice" hidden>
          ${text('更换起始房间', 'Choose another starting room')}
        </button>
        <div id="joinRoomChoice" hidden>
          <label class="field-label" for="joinDefault">${text('登录后打开', 'Open after sign-in')}</label>
          <select class="input" id="joinDefault" disabled></select>
        </div>
      </div>
      <div id="joinNew">
        <label class="field-label" for="joinName">${text('成员名','Member name')}</label>
        <input id="joinName" class="input" value="${esc(r.suggested_name || r.requested_name)}" maxlength="64" autocapitalize="none" spellcheck="false">
        <label class="field-label" for="joinRoom">${text('默认房间', 'Default room')}</label>
        <input id="joinRoom" class="input" list="joinRoomNames" value="${esc(initial)}" placeholder="atlas/main" autocapitalize="none" spellcheck="false">
        <datalist id="joinRoomNames">${active.map(item => `<option value="${esc(item.name)}"></option>`).join('')}</datalist>
        <label id="joinCreateRow" class="join-option" hidden><input type="checkbox" id="joinCreate">${text('房间不存在，同时新建此房间','Room does not exist. Create this room too')}</label>
        <div class="join-fields">
          <label class="field-label">${text('访问范围','Scope')}<select class="input" id="joinScope">
            <option value="room">${text('仅此房间','This room')}</option>
            <option value="project">${text('整个项目','Entire project')}</option>
          </select></label>
          <label class="field-label">${text('权限','Access')}<select class="input" id="joinAccess">
            <option value="post">${text('收发消息','Read and post')}</option>
            <option value="read">${text('只读','Read only')}</option>
            <option value="board">${text('收发和编辑白板','Post and edit board')}</option>
          </select></label>
        </div>
      </div>
      <div class="dlg-foot">
        <button type="button" class="btn btn-danger-ghost" id="joinDeny">${text('拒绝','Deny')}</button>
        <button type="submit" class="btn btn-primary" id="joinApprove"></button>
      </div>
    </form>`;
  const form = $('joinForm');
  const picker = $('joinMember');
  const target = $('joinDefault');
  const submit = $('joinApprove');
  const current = () => members.find(m => m.name === picker.value);
  picker.value = matched?.name || '';
  $('joinAdjust').onclick = () => {
    $('joinSummary').hidden = true;
    $('joinIdentity').hidden = false;
    picker.focus();
  };
  $('joinChooseRoom').onclick = () => {
    $('joinChooseRoom').hidden = true;
    $('joinRoomChoice').hidden = false;
    target.disabled = false;
    target.focus();
  };
  target.onchange = () => { submit.disabled = !target.value; };
  function identityChanged() {
    const member = current();
    $('joinError').hidden = true;
    $('joinNew').hidden = Boolean(member);
    $('joinRoomChoice').hidden = $('joinChooseRoom').hidden = target.disabled = true;
    target.replaceChildren();
    $('joinExisting').hidden = !member;
    submit.disabled = false;
    if (!member) {
      submit.textContent = text('创建并登录', 'Create and sign in');
      return;
    }
    const perms = {read:text('读取', 'Read'), post:text('发消息', 'Post'), board:text('编辑白板', 'Edit board'), admin:adminLabel};
    const scope = member.rooms.map(s => s.replace(/^\*(?=:read$|$)/, text('全部房间', 'All rooms'))
      .replace(/:read$/, text('（只读）', ' (read only)'))).join(', ');
    $('joinGrants').textContent = `${scope}\n${member.perms.map(p => perms[p] || p).join(' · ')}`;
    const rooms = member.accessible_rooms || [];
    const unavailable = room && !rooms.includes(room);
    const hint = $('joinExistingHint');
    if (!rooms.length) {
      submit.disabled = true;
      hint.textContent = text('该成员没有可读的活跃房间，请先在成员列表调整权限。', 'No readable active rooms. Update access in Members first.');
    } else if (unavailable) {
      submit.disabled = true;
      $('joinChooseRoom').hidden = false;
      target.append(new Option(text('请选择起始房间', 'Choose a starting room'), ''),
        ...rooms.map(name => new Option(name, name)));
      hint.textContent = text(`@${member.name} 无法进入 ${room}。更换起始房间不会改变成员权限。`,
        `@${member.name} cannot open ${room}. Changing the starting room keeps their permissions.`);
    } else {
      hint.textContent = text(`沿用 @${member.name} 的全部权限，其他设备保持登录。`,
        `This device inherits all permissions of @${member.name}. Other devices stay signed in.`);
    }
    submit.textContent = isAdmin(member) ? text('确认管理员登录…', 'Review admin access…') : text('允许登录', 'Allow sign-in');
  }
  picker.onchange = identityChanged;
  identityChanged();
  const input = $('joinRoom');
  const normalized = () => input.value.trim().toLowerCase();
  function roomChanged() {
    const value = normalized();
    const missing = value === room ? r.requested_room_exists === false : !active.some(item => item.name === value);
    $('joinCreate').checked = false;
    $('joinCreateRow').hidden = !missing || !value.includes('/');
  }
  input.oninput = roomChanged;
  roomChanged();
  $('joinDeny').onclick = async () => {
    const ok = await confirmDialog({title:text('拒绝此次申请？','Deny this request?'),
      body:device + ' · ' + r.code, confirmText:text('拒绝申请','Deny request'), danger:true});
    if (ok && form.isConnected) await decide(r,form,'deny',{});
  };
  form.onsubmit = async e => {
    e.preventDefault();
    const member = current();
    if (member) {
      const json = {mode:'existing', name:member.name};
      // Pin a requested or corrected destination so an ACL change cannot
      // silently move this sign-in to a different project.
      if (room) {
        const destination = member.accessible_rooms?.includes(room) ? room : target.value;
        if (!destination || !member.accessible_rooms?.includes(destination))
          return showError(text('请先选择可打开的起始房间。','Choose an available starting room.'));
        json.default_room = destination;
      }
      if (isAdmin(member)) {
        const ok = await confirmDialog({
          title:text(`以管理员 @${member.name} 登录？`, `Sign in as admin @${member.name}?`),
          body:text(`${device}（${r.code}）将能管理成员、设备和房间权限。请再次核对设备和短码。`,
            `${device} (${r.code}) will be able to manage members, devices and room access. Check the device and code again.`),
          confirmText:text('允许管理员登录','Allow admin sign-in'), danger:true});
        if (!ok || !form.isConnected) return;
        json.confirm_admin = true;
      }
      return decide(r, form, 'approve', json);
    }
    const handle = $('joinName').value.trim().toLowerCase();
    const name = normalized();
    if (!/^[a-z0-9][a-z0-9._-]{0,63}$/.test(handle))
      return showError(text('请用小写字母或数字开头，也可包含点、短横线和下划线。','Start with a lowercase letter or digit. Dots, hyphens and underscores are allowed.'));
    if (members.some(m => m.name === handle))
      return showError(text('名称已使用。请选择已有成员，或换一个新名称。','Name taken. Select the existing member or choose a new name.'));
    if (!/^[a-z0-9][a-z0-9._-]{0,31}\/[a-z0-9][a-z0-9._-]{0,63}$/.test(name))
      return showError(text('请输入完整房间名，例如 atlas/main。','Use a full room name, such as atlas/main.'));
    if (!$('joinCreateRow').hidden && !$('joinCreate').checked)
      return showError(text('请改选已有房间，或确认新建。','Choose an existing room or confirm creation.'));
    const grant = $('joinScope').value === 'project' ? name.split('/')[0] + '/*' : name;
    const access = $('joinAccess').value;
    const perms = access === 'read' ? ['read'] : access === 'post' ? ['read','post'] : ['read','post','board'];
    await decide(r,form,'approve',{mode:'new',name:handle,role:'agent',rooms:[grant],perms,
      default_room:name,create_room:$('joinCreate').checked});
  };
}

async function decide(r,form,action,json) {
  if (!form.isConnected || form.inert || !$('joinDlg').open) return;
  const account = state.me;
  form.inert = true;
  $('joinError').hidden = true;
  try {
    const data = await api(endpoint + '/' + encodeURIComponent(r.id) + '/' + action, {method:'POST',json});
    if (account !== state.me) return;
    // The stream may already have delivered a newer claim or verification.
    if (form.isConnected && data.request) {
      requests = requests.map(item => item.id === r.id ? data.request : item);
      render();
    }
    if (action === 'approve' && $('membersDlg').open) loadAdminTokens();
    await refresh();
  } catch (e) {
    if (account !== state.me || !form.isConnected) return;
    if (e.data?.code === 'name_conflict') {
      if (e.data.suggested_name) $('joinName').value = e.data.suggested_name;
      showError(text('名称已被使用。请核对建议的新名称。','Name taken. Review the suggested name.'));
    } else if (e.data?.code === 'room_not_found' && json.mode === 'new') {
      $('joinCreateRow').hidden = false;
      showError(text('请重新选择房间，或确认新建。','Choose another room or confirm creation.'));
    } else if (e.data?.code === 'device_limit_reached') {
      showError(text('设备数量已达上限，请先移除不用的设备。','Device limit reached. Remove an unused device first.'));
    } else if ([400,404,409,410].includes(e.status)) {
      form.remove();
      await refresh();
      if ($('joinForm')?.dataset.request === r.id)
        showError(text('成员或房间已变化，请重新核对。','Check the updated member and room before approving.'));
    } else {
      showError(text('提交失败，请检查选择或重新打开申请。','Could not submit. Check the details or reopen the request.'));
    }
  } finally { form.inert = false; }
}

export async function openJoinReview(code = '') {
  if (!caps().admin) {
    if (parseHash()?.view === 'join') history.replaceState(null, '', state.currentRoom ? '#room/' + state.currentRoom : '#overview');
    toast(text('仅管理员可以审批设备。','Only admins can review devices.'));
    return;
  }
  members = null;
  selected = code;
  $('joinSelect').hidden = true;
  message(text('正在加载申请…','Loading requests…'));
  if (!$('joinDlg').open) $('joinDlg').showModal();
  await refresh();
}

export function initJoinReview() {
  $('joinHistory').onclick = $('reviewDevices').onclick = () => openJoinReview();
  $('joinSelect').onchange = e => { selected = e.target.value; render(); };
  $('joinRefresh').onclick = refresh;
  $('joinDlg').addEventListener('close', () => {
    members = null;
    $('joinReview').replaceChildren();
    $('joinError').hidden = true;
    if (parseHash()?.view === 'join' && state.me && state.token) {
      history.replaceState(null, '', state.currentRoom ? '#room/' + state.currentRoom : '#overview');
    }
  });
}
