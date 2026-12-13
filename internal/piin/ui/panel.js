// Right room panel: Board-first layout (P0-7), closed Room Settings <details>,
// D4 form-preservation fix, Ctrl/Cmd+S save, single patchRoom() helper, fast ?kind=decision minutes export.

import {
  $, AUTONOMY_INFO, state, caps, api, toast
} from './state.js';
import { esc, formatTime, formatFullTime, copyText, renderMarkdown } from './markdown.js';
import { applyRoomDetail } from './store.js';
import { confirmDialog, openClearRoomDialog, openCloseRoomDialog, openNewSubroomDialog, reopenRoom } from './dialogs.js';

let hooks = {};
export function initPanel(h) {
  hooks = h;
  wirePanel();
}

export function renderRoomPanel() {
  const d = state.roomDetail;
  if (!d) return;
  const c = caps();

  const archived = Boolean(d.archived_at);
  const canLifecycle = Boolean(state.me?.perms?.includes('board') || state.me?.perms?.includes('admin'));

  // D4 FIX: NEVER clobber an open or focused project/topic form or lead select!
  const projFormOpen = $('projectForm') && !$('projectForm').hidden;
  if ($('projectBtn') && !projFormOpen) {
    $('projectBtn').textContent = d.project || '未分组';
    $('projectBtn').hidden = false;
    $('projectBtn').disabled = archived || !c.board;
  }
  const topicFormOpen = $('topicForm') && !$('topicForm').hidden;
  if ($('topicBtn') && !topicFormOpen) {
    $('topicBtn').textContent = d.topic || '点击设置一句话主题…';
    $('topicBtn').hidden = false;
    $('topicBtn').disabled = archived || !c.board;
  }

  $('editBoardBtn').disabled = archived || !c.board;

  if ($('roomQuickRow')) {
    const hasProj = Boolean((d.project || '').trim());
    const showNewSub = !archived && hasProj && c.create;
    const showClose = !archived && canLifecycle;
    const showReopen = archived && canLifecycle;
    $('roomQuickRow').hidden = !(showNewSub || showClose || showReopen);
    if ($('newSubroomFromPanelBtn')) $('newSubroomFromPanelBtn').hidden = !showNewSub;
    if ($('closeRoomBtn')) $('closeRoomBtn').hidden = !showClose;
    if ($('reopenRoomBtn')) $('reopenRoomBtn').hidden = !showReopen;
  }
  if ($('roomAdminRow')) $('roomAdminRow').hidden = !c.admin;

  // Settings summary subtitle so user can see current autonomy & lead even when <details> is collapsed
  const normAuto = d.autonomy === 'via-lead' ? 'ask-on-major' : d.autonomy;
  const info = AUTONOMY_INFO[normAuto] || AUTONOMY_INFO['ask-on-major'];
  const summaryMeta = $('settingsSummaryMeta');
  if (summaryMeta) {
    const bits = [archived ? '已归档' : '', d.project, info.label, d.lead_agent ? `@${d.lead_agent}` : ''].filter(Boolean);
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
      for (const m of (state.roomMembers || [])) seen.set(m.name, m.role || 'agent');
      for (const p of (state.presence || [])) if (!seen.has(p.name)) seen.set(p.name, p.role || 'agent');
      if (d.lead_agent && !seen.has(d.lead_agent)) seen.set(d.lead_agent, 'agent');
      const opts = Array.from(seen.entries())
        .sort((a, b) => (a[1] === b[1] ? a[0].localeCompare(b[0]) : (a[1] === 'agent' ? -1 : 1)));
      leadSel.innerHTML = `<option value="">无（直接通过 ask_human 问我）</option>` + opts.map(([n, role]) =>
        `<option value="${esc(n)}" ${d.lead_agent === n ? 'selected' : ''}>@${esc(n)}${role === 'human' ? ' (人类)' : ''}</option>`
      ).join('');
      leadSel.value = d.lead_agent || '';
      leadSel.disabled = !c.admin;
    }
  }

  const leadHint = d.lead_agent ? ` 需要你拍板时由主心骨 @${d.lead_agent} 汇总转达。` : '';
  $('autonomyDesc').textContent = info.desc + leadHint + (c.admin ? '' : '（仅管理员可修改）');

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
      : `<div class="board-empty">还没有内容。点「编辑」写下房间目标、Manager 分工或协作约定。</div>`;
  }
}

export async function cancelBoardEdit() {
  if (state.boardDirty) {
    const ok = await confirmDialog({
      title: '放弃未保存的白板改动？',
      body: '你在白板中有尚未保存的内容，放弃后将恢复为当前服务器版本。',
      confirmText: '放弃改动',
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
    const res = await api(`/api/rooms/${encodeURIComponent(state.currentRoom)}/board`, {
      method: 'PUT',
      json: { content: $('boardTextarea').value, expected_rev: expectedRev }
    });
    applyRoomDetail(res.room);
    state.boardEditing = false;
    state.boardDirty = false;
    $('boardConflictBox').hidden = true;
    renderRoomPanel();
    toast(`白板已保存 (rev ${res.room.board_rev})`);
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
    const updated = await api(`/api/rooms/${encodeURIComponent(state.currentRoom)}`, {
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
  // Board edit / save / conflict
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
  $('boardTextarea').addEventListener('input', () => { state.boardDirty = true; });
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
    $('boardConflictBox').hidden = true;
    toast('已载入最新版本');
  });
  $('forceSaveBoardBtn').addEventListener('click', () => saveBoard(state.roomDetail.board_rev));

  // Code copy button inside board
  $('boardReadView').addEventListener('click', async (e) => {
    const cp = e.target.closest('[data-copy-code]');
    if (!cp) return;
    const code = cp.parentElement.querySelector('code')?.textContent || '';
    if (await copyText(code)) toast('代码已复制');
  });

  // Fast minutes export using server-side ?kind=decision (1 request instead of 50x200 paging!)
  $('exportBtn').addEventListener('click', async () => {
    if (!state.roomDetail) return;
    const btn = $('exportBtn');
    btn.disabled = true;
    try {
      const room = state.roomDetail.name;
      const [decRes, askRes] = await Promise.all([
        api(`/api/rooms/${encodeURIComponent(room)}/messages?latest=1&kind=decision&limit=200&advance=false`),
        api(`/api/rooms/${encodeURIComponent(room)}/messages?latest=1&kind=ask_human&limit=200&advance=false`)
      ]);
      const d = state.roomDetail;
      const decisions = decRes.messages || [];
      const openAsks = (askRes.messages || []).filter(m => !m.resolved_at);
      const md = [
        `# Piin 会议纪要 · #${d.name}`,
        `- **主题**：${d.topic || '（未设置）'}`,
        `- **自主度**：${d.autonomy}`,
        `- **白板版本**：rev ${d.board_rev}`,
        '',
        '## 共享白板',
        d.board || '（空）',
        '',
        `## 已定决议 (${decisions.length})`,
        ...(decisions.length ? decisions.map(m => `- **#${m.id} ${m.author}** (${formatFullTime(m.created_at)}): ${m.body.replace(/\n/g, ' ')}`) : ['- （无）']),
        '',
        `## 未决提问 (${openAsks.length})`,
        ...(openAsks.length ? openAsks.map(m => `- **#${m.id} ${m.author}**: ${m.body.replace(/\n/g, ' ')}`) : ['- （无）'])
      ].join('\n');
      const ok = await copyText(md);
      toast(ok ? `已复制 #${d.name} 完整纪要（${decisions.length} 条决议）` : '复制失败');
    } catch (err) {
      toast(`导出纪要失败：${err.message}`);
    } finally {
      btn.disabled = false;
    }
  });

  // Project inline edit
  $('projectBtn').addEventListener('click', () => {
    if (!state.roomDetail) return;
    $('projectBtn').hidden = true;
    $('projectForm').hidden = false;
    $('projectInput').value = state.roomDetail.project || '';
    $('projectInput').focus();
    $('projectInput').select();
  });
  let savingProject = false;
  async function commitProject() {
    if (savingProject || $('projectForm').hidden) return;
    savingProject = true;
    const project = $('projectInput').value.trim();
    $('projectForm').hidden = true;
    $('projectBtn').hidden = false;
    try {
      if (project !== (state.roomDetail?.project || '')) {
        await patchRoom({ project }, project ? `已归入项目「${project}」` : '已移回通用分组');
      }
    } finally {
      savingProject = false;
    }
  }
  $('projectForm').addEventListener('submit', (e) => { e.preventDefault(); commitProject(); });
  $('projectInput').addEventListener('blur', commitProject);
  $('projectInput').addEventListener('keydown', (e) => {
    if (e.key === 'Escape') {
      e.stopPropagation();
      $('projectForm').hidden = true;
      $('projectBtn').hidden = false;
    }
  });

  // Topic inline edit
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

  // Autonomy & Lead Agent (orthogonal)
  $('autonomyFieldset').addEventListener('change', async (e) => {
    const inp = e.target;
    if (!inp || inp.name !== 'roomAutonomy' || !state.currentRoom) return;
    const label = AUTONOMY_INFO[inp.value]?.label || inp.value;
    await patchRoom({ autonomy: inp.value }, `自主度已切换为「${label}」`);
  });
  $('leadAgentSelect').addEventListener('change', async (e) => {
    if (!state.currentRoom) return;
    const lead = e.target.value;
    await patchRoom({ lead_agent: lead }, lead ? `已指定主心骨 @${lead}` : '已清除主心骨指定');
  });

  // Sub-room / Lifecycle / Admin buttons
  $('newSubroomFromPanelBtn').addEventListener('click', () => {
    const proj = (state.roomDetail?.project || '').trim();
    if (proj) openNewSubroomDialog(proj);
  });
  $('closeRoomBtn')?.addEventListener('click', openCloseRoomDialog);
  $('reopenRoomBtn')?.addEventListener('click', () => reopenRoom(state.currentRoom));
  $('clearRoomMsgsBtn').addEventListener('click', openClearRoomDialog);
}
