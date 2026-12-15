import { english } from './language.js';
// Right room panel: Board-first layout, closed Room Settings <details>,
// topic inline edit, 3-level autonomy + orthogonal lead_agent, close/reopen lifecycle, and minutes export.

import {
  $, AUTONOMY_INFO, state, caps, closeSheet, isMainRoom, roomApi, formatRoomLabel, api, toast
} from './state.js';
import { esc, renderAvatarHTML, formatTime, formatFullTime, formatLastSeen, copyText, renderMarkdown, setHTMLIfChanged } from './markdown.js';
import { applyRoomDetail } from './store.js';
import { resolveRoomMsgRef, hideRefPreview } from './timeline.js';
import { confirmDialog, openClearRoomDialog, openCloseRoomDialog, reopenRoom } from './dialogs.js';

let hooks = {};
export function initPanel(h) {
  hooks = h;
  wirePanel();
}

export function renderRoomMembers() {
  const listEl = $('roomMembersList');
  const metaEl = $('membersSummaryMeta');
  if (!listEl) return;
  const members = state.roomMembers || [];
  const onlineCount = members.filter(m => m.status === 'listening' || m.status === 'active').length;
  if (metaEl) {
    metaEl.textContent = members.length > 0 ? `${onlineCount}${english ? ' online / ' : ' 在线 / '}${members.length}` : '0';
  }
  if (members.length === 0) {
    setHTMLIfChanged(listEl, `<div class="member-empty">${english ? 'No members' : '暂无可见成员'}</div>`);
    return;
  }
  const canMention = !state.roomDetail?.archived_at && caps().post;
  const html = members.map(m => {
    const status = m.status || 'offline';
    const isListen = status === 'listening';
    const isActive = status === 'active';
    const isOffline = !isListen && !isActive;
    const dotCls = isListen ? 'dot live pulse' : (isActive ? 'dot active' : 'dot offline');
    const statusText = isListen ? (english ? 'Listening' : '等待消息') : (isActive ? (english ? 'Active' : '刚刚活跃') : formatLastSeen(m.last_seen));
    const statusCls = isListen ? 'member-status is-live' : (isActive ? 'member-status is-active' : 'member-status');
    const roleHint = m.role === 'human' ? (english ? 'Human' : '人类') : 'Agent';
    const stateDesc = isListen ? (english ? ' · Listening. Automatic replies depend on the client.' : ' · 等待消息（是否自动处理取决于客户端本身）') : '';
    const lastSeenHint = m.last_seen ? `${english ? ' · Last seen ' : ' · 上次在线 '}${formatFullTime(m.last_seen)}` : '';
    const actionHint = canMention ? (english ? ' · Click to mention' : ' · 点击插入 @提及') : '';
    const title = `@${m.name} (${roleHint})${stateDesc}${lastSeenHint}${actionHint}`;
    return `
      <button type="button" class="member-row ${isOffline ? 'is-offline' : ''}"
              data-mention-member="${esc(m.name)}" title="${esc(title)}" ${canMention ? '' : 'disabled'}>
        <span class="member-left">
          ${renderAvatarHTML(m.name, m.role || '', 'avatar-sm')}
          <span class="${dotCls}" aria-hidden="true"></span>
          <span class="member-name">${esc(m.name)}</span>
          ${m.read_only ? `<span class="member-ro">${english ? 'Read only' : '只读'}</span>` : ''}
        </span>
        <span class="${statusCls}">${esc(statusText)}</span>
      </button>
    `;
  }).join('');
  setHTMLIfChanged(listEl, html);
}

export function renderRoomPanel() {
  $('togglePanelBtn').toggleAttribute('data-unsaved', state.boardEditing && state.boardDirty);
  const d = state.roomDetail;
  if (!d) return;
  const c = caps();

  const archived = Boolean(d.archived_at);
  const canLifecycle = Boolean(state.me?.perms?.includes('board') || state.me?.perms?.includes('admin'));

  const topicFormOpen = $('topicForm') && !$('topicForm').hidden;
  if ($('topicBtn') && !topicFormOpen) {
    $('topicBtn').textContent = d.topic || (english ? 'Add a topic…' : '点击设置一句话主题…');
    $('topicBtn').hidden = false;
    $('topicBtn').disabled = archived || !c.board;
  }

  $('editBoardBtn').disabled = archived || !c.board;

  if ($('roomQuickRow')) {
    const showClose = !archived && canLifecycle && !isMainRoom(d.name);
    const showReopen = archived && canLifecycle;
    $('roomQuickRow').hidden = !(showClose || showReopen);
    if ($('closeRoomBtn')) $('closeRoomBtn').hidden = !showClose;
    if ($('reopenRoomBtn')) $('reopenRoomBtn').hidden = !showReopen;
  }
  if ($('roomAdminRow')) $('roomAdminRow').hidden = !c.admin;

  const normAuto = d.autonomy === 'via-lead' ? 'ask-on-major' : d.autonomy;
  const info = AUTONOMY_INFO[normAuto] || AUTONOMY_INFO['ask-on-major'];
  const summaryMeta = $('settingsSummaryMeta');
  if (summaryMeta) {
    const bits = [archived ? (english ? 'Archived' : '已归档') : '', info.label, d.lead_agent ? `@${d.lead_agent}` : ''].filter(Boolean);
    summaryMeta.textContent = bits.join(' · ');
  }

  document.querySelectorAll('input[name="roomAutonomy"]').forEach(inp => {
    inp.checked = inp.value === normAuto;
    inp.disabled = !c.admin;
  });

  const leadWrap = $('leadAgentWrap');
  const leadSel = $('leadAgentSelect');
  if (leadWrap && leadSel) {
    leadWrap.hidden = false;
    if (document.activeElement !== leadSel) {
      const seen = new Map();
      for (const m of (state.roomMembers || [])) {
        if (m.role === 'agent' && !m.read_only) seen.set(m.name, m.role);
      }
      if (d.lead_agent && !seen.has(d.lead_agent)) seen.set(d.lead_agent, 'agent');
      const opts = Array.from(seen.entries())
        .sort((a, b) => (a[1] === b[1] ? a[0].localeCompare(b[0]) : (a[1] === 'agent' ? -1 : 1)));
      leadSel.innerHTML = `<option value="">${english ? 'Nobody' : '无（未写 @ 时不自动唤醒任何人）'}</option>` + opts.map(([n, role]) =>
        `<option value="${esc(n)}" ${d.lead_agent === n ? 'selected' : ''}>@${esc(n)}${role === 'human' ? ' (人类)' : ''}</option>`
      ).join('');
      leadSel.value = d.lead_agent || '';
      leadSel.disabled = !c.admin;
    }
  }

  const leadHint = d.lead_agent
    ? ` 没有 @ 收件人时，只通知 @${d.lead_agent}。`
    : ' 没有 @ 收件人时，消息只保留在房间中。';
  $('autonomyDesc').textContent = info.desc + (english
    ? (d.lead_agent ? ' Messages without a mention notify @' + d.lead_agent + '.' : ' Messages without a mention stay unread.')
    : leadHint + (c.admin ? '' : '（仅管理员可修改）'));

  $('boardMeta').textContent = d.board_rev > 0
    ? `rev ${d.board_rev} · ${d.board_updated_by || 'system'} · ${formatTime(d.board_updated_at)}`
    : (english ? 'Empty board' : '空白白板');

  if (state.boardEditing) {
    $('boardReadView').hidden = true;
    $('boardEditView').hidden = false;
  } else {
    $('boardEditView').hidden = true;
    $('boardReadView').hidden = false;
    $('boardReadView').innerHTML = d.board
      ? `<div class="md">${renderMarkdown(d.board, { resolveMsgRef: resolveRoomMsgRef })}</div>`
      : `<div class="board-empty">还没有内容。点「编辑」写下房间目标、分工或协作约定。</div>`;
  }
  renderRoomMembers();
}

export async function cancelBoardEdit() {
  if (state.boardDirty) {
    const ok = await confirmDialog({
      title: english ? 'Discard whiteboard edits?' : '放弃白板修改？',
      body: english ? 'The saved version will replace your edits.' : '放弃后将恢复为已保存的版本。',
      cancelText: english ? 'Keep editing' : '继续编辑',
      confirmText: english ? 'Discard changes' : '放弃修改',
      danger: true
    });
    if (!ok) return false;
  }
  state.boardEditing = false;
  state.boardDirty = false;
  $('boardConflictBox').hidden = true;
  renderRoomPanel();
  return true;
}

export async function saveBoard(expectedRev) {
  const btn = $('saveBoardBtn');
  btn.disabled = true;
  try {
    const res = await api(roomApi(state.currentRoom, '/board'), {
      method: 'PUT',
      json: { content: $('boardTextarea').value, expected_rev: expectedRev }
    });
    applyRoomDetail(res.room);
    state.boardEditing = false;
    state.boardDirty = false;
    $('boardConflictBox').hidden = true;
    renderRoomPanel();
    toast((english ? 'Whiteboard saved' : '白板已保存') + ` (rev ${res.room.board_rev})`);
  } catch (err) {
    if (err.status === 409 && err.data?.room) {
      applyRoomDetail(err.data.room);
      $('boardConflictText').textContent = `冲突：${err.data.room.board_updated_by || '另一成员'} 已将白板更新到 rev ${err.data.room.board_rev}。`;
      $('boardConflictBox').hidden = false;
      $('boardMeta').textContent = `rev ${err.data.room.board_rev} · ${err.data.room.board_updated_by || 'system'}`;
    } else {
      toast(`保存失败：${err.message}`);
    }
  } finally {
    btn.disabled = false;
  }
}

async function patchRoom(fields, successMsg) {
  if (!state.currentRoom) return false;
  try {
    const updated = await api(roomApi(state.currentRoom), {
      method: 'PATCH',
      json: fields
    });
    applyRoomDetail(updated);
    if (successMsg) toast(successMsg);
    return true;
  } catch (err) {
    toast(err.message);
    renderRoomPanel();
    return false;
  }
}

function wirePanel() {
  $('editBoardBtn').addEventListener('click', () => {
    if (!state.roomDetail) return;
    state.boardEditing = true;
    state.boardDirty = false;
    state.boardEditBaseRev = state.roomDetail.board_rev;
    $('boardTextarea').value = state.roomDetail.board || '';
    $('boardConflictBox').hidden = true;
    renderRoomPanel();
    $('boardTextarea').focus();
  });
  $('boardTextarea').addEventListener('input', () => {
    state.boardDirty = $('boardTextarea').value !== (state.roomDetail?.board || '');
    $('togglePanelBtn').toggleAttribute('data-unsaved', state.boardDirty);
  });
  $('boardTextarea').addEventListener('keydown', (e) => {
    if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 's') {
      e.preventDefault();
      saveBoard(state.boardEditBaseRev);
    }
  });
  $('cancelBoardBtn').addEventListener('click', () => cancelBoardEdit());
  $('saveBoardBtn').addEventListener('click', () => saveBoard(state.boardEditBaseRev));
  $('loadRemoteBoardBtn').addEventListener('click', () => {
    $('boardTextarea').value = state.roomDetail.board || '';
    state.boardEditBaseRev = state.roomDetail.board_rev;
    state.boardDirty = false;
    $('togglePanelBtn').removeAttribute('data-unsaved');
    $('boardConflictBox').hidden = true;
    toast(english ? 'Latest version loaded' : '已载入最新版本');
  });
  $('forceSaveBoardBtn').addEventListener('click', () => saveBoard(state.roomDetail.board_rev));

  $('boardReadView').addEventListener('click', async (e) => {
    const refBtn = e.target.closest('button.msg-ref[data-ref-id]');
    if (refBtn && state.currentRoom) {
      hideRefPreview();
      closeSheet(false);
      const id = Number(refBtn.dataset.refId);
      const found = await hooks.jumpToMessage?.(state.currentRoom, id);
      if (found === false) toast(`#${id} 不在当前房间`);
      return;
    }
    const cp = e.target.closest('[data-copy-code]');
    if (!cp) return;
    const code = cp.parentElement.querySelector('code')?.textContent || '';
    if (await copyText(code)) toast('代码已复制');
  });

  $('exportBtn').addEventListener('click', async () => {
    if (!state.roomDetail) return;
    const btn = $('exportBtn');
    btn.disabled = true;
    try {
      const room = state.roomDetail.name;
      const askRes = await api(`${roomApi(room, '/messages')}?latest=1&kind=ask_human&limit=200&advance=false`);
      const d = state.roomDetail;
      const openAsks = (askRes.messages || []).filter(m => !m.resolved_at);
      const label = formatRoomLabel(d.name, d.project || '');
      const md = [
        `# ${label} · 共享白板与待处理提问`,
        `- **主题**：${d.topic || '（未设置）'}`,
        `- **自主度**：${d.autonomy}`,
        `- **白板版本**：rev ${d.board_rev}`,
        '',
        '## 共享白板',
        d.board || '（空）',
        '',
        `## 待处理提问 (${openAsks.length})`,
        ...(openAsks.length ? openAsks.map(m => `- **#${m.id} ${m.author}** (${formatFullTime(m.created_at)}): ${m.body.replace(/\n/g, ' ')}`) : ['- （无）'])
      ].join('\n');
      const ok = await copyText(md);
      toast(ok ? `已复制 ${label} 白板与待处理提问` : (english ? 'Copy failed' : '复制失败'));
    } catch (err) {
      toast(`复制白板失败：${err.message}`);
    } finally {
      btn.disabled = false;
    }
  });

  $('topicBtn').addEventListener('click', () => {
    if (!state.roomDetail) return;
    $('topicBtn').hidden = true;
    $('topicForm').hidden = false;
    $('topicInput').value = state.roomDetail.topic || '';
    $('topicInput').focus();
    $('topicInput').select();
  });
  let savingTopic = false;
  async function commitTopic() {
    if (savingTopic || $('topicForm').hidden) return;
    savingTopic = true;
    const topic = $('topicInput').value.trim();
    $('topicForm').hidden = true;
    $('topicBtn').hidden = false;
    try {
      if (topic !== (state.roomDetail?.topic || '')) {
        await patchRoom({ topic }, '主题已更新');
      }
    } finally {
      savingTopic = false;
    }
  }
  $('topicForm').addEventListener('submit', (e) => { e.preventDefault(); commitTopic(); });
  $('topicInput').addEventListener('blur', commitTopic);
  $('topicInput').addEventListener('keydown', (e) => {
    if (e.key === 'Escape') {
      e.stopPropagation();
      $('topicForm').hidden = true;
      $('topicBtn').hidden = false;
    }
  });

  $('autonomyFieldset').addEventListener('change', async (e) => {
    const inp = e.target;
    if (!inp || inp.name !== 'roomAutonomy' || !state.currentRoom) return;
    const label = AUTONOMY_INFO[inp.value]?.label || inp.value;
    await patchRoom({ autonomy: inp.value }, `自主度已切换为「${label}」`);
  });
  $('leadAgentSelect').addEventListener('change', async (e) => {
    if (!state.currentRoom) return;
    const lead = e.target.value;
    await patchRoom({ lead_agent: lead }, lead ? `已将默认接话 Agent 设为 @${lead}` : '已清除默认接话 Agent');
  });

  $('roomMembersList')?.addEventListener('click', (e) => {
    const btn = e.target.closest('[data-mention-member]');
    if (!btn || btn.disabled) return;
    hooks.insertMention?.(btn.dataset.mentionMember);
  });

  $('closeRoomBtn')?.addEventListener('click', openCloseRoomDialog);
  $('reopenRoomBtn')?.addEventListener('click', () => reopenRoom(state.currentRoom));
  $('clearRoomMsgsBtn').addEventListener('click', openClearRoomDialog);
}
