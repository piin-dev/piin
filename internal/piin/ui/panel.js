import { english } from './language.js';
// Right room panel: Board-first layout, closed Room Settings <details>,
// topic inline edit, 3-level autonomy + orthogonal lead_agent, close/reopen lifecycle, and minutes export.

import {
  $, AUTONOMY_INFO, state, caps, closeSheet, isMainRoom, roomApi, formatRoomLabel, api, toast
} from './state.js';
import { esc, renderAvatarHTML, boardTime, formatFullTime, formatLastSeen, copyText, renderMarkdown, setHTMLIfChanged } from './markdown.js';
import { applyRoomDetail } from './store.js';
import { getRoomMarkdownOpts, hideRefPreview } from './timeline.js';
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

  $('editBoardBtn').disabled = archived || !c.board || state.boardEditing;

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
      const names = new Set(state.roomMembers.filter(m => m.role === 'agent' && !m.read_only).map(m => m.name));
      if (d.lead_agent) names.add(d.lead_agent);
      leadSel.replaceChildren(new Option(english ? 'Nobody' : '不通知', ''),
        ...[...names].sort().map(name => new Option('@' + name, name)));
      leadSel.value = d.lead_agent || '';
      leadSel.disabled = !c.admin;
    }
  }

  const leadHint = d.lead_agent
    ? (english ? ` Without a mention, your message notifies @${d.lead_agent}.` : ` 没有点名时，通知 @${d.lead_agent}。`)
    : (english ? ' Use @ to notify a member.' : ' 用 @ 通知指定成员。');
  $('autonomyDesc').textContent = info.desc + leadHint +
    (c.admin ? '' : (english ? ' Only admins can change these settings.' : ' 仅管理员可更改这些设置。'));

  const hasNote = Boolean(d.board?.trim());
  $('boardSection').hidden = !hasNote && !state.boardEditing;
  $('exportBtn').hidden = !hasNote && !state.openQuestions.some(q => q.room === d.name);
  $('editBoardBtn').querySelector('span').textContent = hasNote
    ? (english ? 'Edit' : '编辑') : (english ? 'Add note' : '写白板');
  $('boardMeta').textContent = [boardTime(d.board_updated_at), 'rev ' + d.board_rev, d.board_updated_by].filter(Boolean).join(' · ');
  $('boardMeta').title = formatFullTime(d.board_updated_at);
  $('boardReadView').hidden = state.boardEditing;
  $('boardEditView').hidden = !state.boardEditing;
  if (!state.boardEditing) {
    $('boardReadView').innerHTML = hasNote
      ? `<div class="md">${renderMarkdown(d.board, getRoomMarkdownOpts())}</div>`
      : '';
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

export function showBoardConflict(room) {
  const by = room.board_updated_by || (english ? 'Another member' : '其他成员');
  $('boardConflictText').textContent = english
    ? `${by} saved revision ${room.board_rev}. Load their version or keep your edits.`
    : `${by} 已保存第 ${room.board_rev} 版。请选择载入对方的版本，或保留你的修改。`;
  $('boardConflictBox').hidden = false;
}

export async function saveBoard(expectedRev) {
  const btn = $('saveBoardBtn');
  if (btn.disabled || !state.boardEditing || !caps().board) return;
  const room = state.currentRoom;
  const content = $('boardTextarea').value;
  btn.disabled = true;
  try {
    const res = await api(roomApi(room, '/board'), {
      method: 'PUT',
      json: { content, expected_rev: expectedRev }
    });
    applyRoomDetail(res.room);
    if (state.currentRoom !== room || !state.boardEditing) return;
    if (content !== $('boardTextarea').value) {
      state.boardEditBaseRev = res.room.board_rev;
      state.boardDirty = true;
      $('boardConflictBox').hidden = true;
      toast(english ? 'Saved. Newer edits are still in your draft.' : '已保存，后续修改仍在草稿中。');
      return;
    }
    state.boardEditing = false;
    state.boardDirty = false;
    $('boardConflictBox').hidden = true;
    renderRoomPanel();
    toast((english ? 'Whiteboard saved' : '白板已保存') + ` (rev ${res.room.board_rev})`);
  } catch (err) {
    if (state.currentRoom !== room || !state.boardEditing) return;
    if (err.status === 409 && err.data?.room) {
      applyRoomDetail(err.data.room);
      showBoardConflict(err.data.room);
    } else {
      toast((english ? 'Could not save the whiteboard. ' : '白板保存失败。') + err.message);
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
  $('roomPanel').addEventListener('scroll', () => hideRefPreview(), { passive: true });
  $('editBoardBtn').addEventListener('click', () => {
    if (!state.roomDetail || state.boardEditing || !caps().board) return;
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
    const roomBtn = e.target.closest('button.room-ref[data-room]');
    if (roomBtn) {
      hideRefPreview();
      closeSheet(false);
      await hooks.selectRoom?.(roomBtn.dataset.room);
      return;
    }
    const refBtn = e.target.closest('button.msg-ref[data-ref-id]');
    if (refBtn && state.currentRoom) {
      hideRefPreview();
      closeSheet(false);
      const id = Number(refBtn.dataset.refId);
      const found = await hooks.jumpToMessage?.(state.currentRoom, id);
      if (found === false) toast(english ? `Message #${id} is unavailable here` : `当前房间找不到消息 #${id}`);
      return;
    }
    const cp = e.target.closest('[data-copy-code]');
    if (!cp) return;
    const code = cp.parentElement.querySelector('code')?.textContent || '';
    toast(await copyText(code) ? (english ? 'Code copied' : '已复制代码') : (english ? 'Copy failed' : '复制失败'));
  });

  $('exportBtn').addEventListener('click', async () => {
    if (!state.roomDetail) return;
    const btn = $('exportBtn');
    btn.disabled = true;
    try {
      const d = state.roomDetail;
      const room = d.name;
      const askRes = await api(`${roomApi(room, '/messages')}?latest=1&kind=ask_human&limit=200&advance=false`);
      if (state.currentRoom !== room) return;
      const openAsks = (askRes.messages || []).filter(m => !m.resolved_at);
      const label = formatRoomLabel(d.name, d.project || '');
      const md = [
        `# ${label} · ${english ? 'Whiteboard and open questions' : '共享白板和待处理问题'}`,
        `- **${english ? 'Topic' : '主题'}** · ${d.topic || (english ? 'Not set' : '未设置')}`,
        `- **${english ? 'Collaboration' : '协作偏好'}** · ${AUTONOMY_INFO[d.autonomy]?.label || d.autonomy}`,
        `- **${english ? 'Revision' : '白板版本'}** · ${d.board_rev}`,
        '',
        english ? '## Whiteboard' : '## 共享白板',
        d.board || (english ? 'No notes yet.' : '暂无内容。'),
        '',
        `## ${english ? 'Open questions' : '待处理问题'} (${openAsks.length})`,
        ...openAsks.map(m => `- **#${m.id} ${m.author}** ${m.body.replace(/\n/g, ' ')}`)
      ].join('\n');
      const ok = await copyText(md);
      toast(ok ? (english ? 'Whiteboard and questions copied' : '已复制白板和待处理问题') : (english ? 'Copy failed' : '复制失败'));
    } catch (err) {
      toast((english ? 'Could not copy the whiteboard. ' : '无法复制白板。') + err.message);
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
        await patchRoom({ topic }, english ? 'Topic updated' : '主题已更新');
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
    await patchRoom({ autonomy: inp.value }, english ? `Collaboration set to ${label}` : `协作偏好已改为「${label}」`);
  });
  $('leadAgentSelect').addEventListener('change', async (e) => {
    if (!state.currentRoom) return;
    const lead = e.target.value;
    await patchRoom({ lead_agent: lead }, lead
      ? (english ? `@${lead} will receive unaddressed messages` : `未点名时将通知 @${lead}`)
      : (english ? 'Default recipient cleared' : '已取消默认收件人'));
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
