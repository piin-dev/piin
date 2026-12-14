// Native <dialog> controllers: Confirm, Lightbox, Text Preview, New Project / Sub-room, Close/Reopen, Clear/Delete Room.

import {
  $, state, projectSlug, splitRoom, roomApi, formatRoomLabel,
  api, toast, fetchThumb, fetchRawBlob, triggerDownloadBlob
} from './state.js';
import { applyRoomDetail, removeRoomFromState } from './store.js';

let hooks = {};
export function initDialogs(h) {
  hooks = h;
  wireDialogs();
}

let confirmResolver = null;
export function confirmDialog({ title = '确认操作', body = '', confirmText = '确认', cancelText = '取消', danger = false } = {}) {
  const dlg = $('confirmDlg');
  if (!dlg) return Promise.resolve(false);
  if (confirmResolver) {
    confirmResolver(false);
    confirmResolver = null;
  }
  $('confirmTitle').textContent = title;
  $('confirmBody').textContent = body;
  const okBtn = $('confirmOkBtn');
  okBtn.textContent = confirmText;
  okBtn.className = danger ? 'btn btn-danger' : 'btn btn-primary';
  $('confirmCancelBtn').textContent = cancelText;
  return new Promise((resolve) => {
    confirmResolver = resolve;
    if (!dlg.open) dlg.showModal();
    okBtn.focus();
  });
}

export async function openLightbox(fileId, filename) {
  try {
    const { url, blob } = await fetchThumb(fileId);
    state.lightboxFile = { id: fileId, filename, blob };
    $('lightboxImg').src = url;
    $('lightboxImg').alt = filename;
    $('lightboxCaption').textContent = filename;
    if (!$('lightboxDlg').open) $('lightboxDlg').showModal();
  } catch (err) {
    toast(err.message);
  }
}

export async function openTextPreview(fileId, filename) {
  try {
    const blob = await fetchRawBlob(fileId);
    state.previewBlob = blob;
    state.previewFilename = filename;
    $('previewTitle').textContent = filename;
    const txt = await blob.text();
    const MAX_PREVIEW = 120000;
    $('previewBody').textContent = txt.length > MAX_PREVIEW
      ? `${txt.slice(0, MAX_PREVIEW)}\n\n…（预览已截断至 120 KB，请点下方「下载原文件」查看完整内容）`
      : txt;
    if (!$('previewDlg').open) $('previewDlg').showModal();
  } catch (err) {
    toast(err.message);
  }
}

function updateNewRoomHint() {
  const hint = $('newRoomHint');
  if (!hint) return;
  if (state.newRoomMode === 'project') {
    const raw = $('newRoomInput').value.trim();
    const slug = projectSlug(raw);
    hint.textContent = slug
      ? `将自动创建主房 ${slug}/main（可用 ${slug}/* 为该项目 Agent 授权）`
      : '输入项目名称后自动生成 <project>/main 主房间';
  } else {
    const sub = $('newRoomSubInput').value.trim().toLowerCase();
    hint.textContent = sub
      ? `房间地址：${state.newRoomParentSlug}/${sub}（继承项目自主度与主心骨设置）`
      : `子房间将挂在 ${state.newRoomParentProject} 下，完成后可用结项归档回写 main`;
  }
}

export function openNewProjectDialog() {
  state.newRoomMode = 'project';
  state.newRoomParentProject = '';
  state.newRoomParentSlug = '';
  $('newRoomForm').reset();
  $('newRoomErr').hidden = true;
  $('newRoomTitle').textContent = '新建项目';
  $('newRoomNameLabel').textContent = '项目名称';
  $('newRoomNameLabel').setAttribute('for', 'newRoomInput');
  $('newRoomPrefixRow').hidden = true;
  $('newRoomInput').hidden = false;
  $('newRoomInput').required = true;
  $('newRoomSubInput').required = false;
  updateNewRoomHint();
  const dlg = $('newRoomDlg');
  if (!dlg.open) dlg.showModal();
  $('newRoomInput').focus();
}

export function openNewSubroomDialog(projSlug, projLabel = '') {
  const cleanSlug = projectSlug(projSlug);
  state.newRoomMode = 'subroom';
  state.newRoomParentSlug = cleanSlug;
  state.newRoomParentProject = (projLabel || projSlug || cleanSlug).trim();
  $('newRoomForm').reset();
  $('newRoomErr').hidden = true;
  $('newRoomTitle').textContent = `在 ${state.newRoomParentProject} 下新建子房间`;
  $('newRoomNameLabel').textContent = '子房间名';
  $('newRoomNameLabel').setAttribute('for', 'newRoomSubInput');
  $('newRoomPrefixTag').textContent = `${cleanSlug}/`;
  $('newRoomPrefixRow').hidden = false;
  $('newRoomInput').hidden = true;
  $('newRoomInput').required = false;
  $('newRoomSubInput').required = true;
  updateNewRoomHint();
  const dlg = $('newRoomDlg');
  if (!dlg.open) dlg.showModal();
  $('newRoomSubInput').focus();
}

export function openClearRoomDialog() {
  if (!state.currentRoom) return;
  const label = formatRoomLabel(state.currentRoom, state.roomDetail?.project || '');
  $('clearMsgsTitle').textContent = `管理房间 ${label}`;
  $('clearMsgsDesc').innerHTML = `清理 <strong>${label}</strong> 的消息后无法恢复，但<strong>共享白板</strong>会完整保留。请选择操作：`;
  if (!$('clearMsgsDlg').open) $('clearMsgsDlg').showModal();
}

export function openCloseRoomDialog() {
  if (!state.currentRoom || !state.roomDetail) return;
  const room = state.currentRoom;
  const sp = splitRoom(room);
  const summaryItem = state.rooms.find(r => r.name === room);
  const parent = summaryItem?.parent || (sp && sp.slug !== 'main' ? `${sp.project}/main` : '');
  const label = formatRoomLabel(room, state.roomDetail.project || '');
  $('closeRoomTitle').textContent = `结项并归档 ${label}`;
  $('closeRoomDesc').textContent = '归档后该子房间变为只读并从活跃侧栏隐藏（零噪音），全部文字历史仍可通过 Ctrl+K 搜索并随时恢复。';
  $('closeRoomSummary').value = '';
  $('closeRoomErr').hidden = true;
  const sumWrap = $('closeRoomSummaryWrap');
  if (sumWrap) {
    sumWrap.hidden = !parent;
    if (parent && $('closeRoomTargetCode')) {
      $('closeRoomTargetCode').textContent = formatRoomLabel(parent, state.roomDetail.project || '');
    }
  }
  const dlg = $('closeRoomDlg');
  if (!dlg.open) dlg.showModal();
  if (parent) $('closeRoomSummary').focus();
  else $('closeRoomSubmit').focus();
}

export async function reopenRoom(name) {
  if (!name) return;
  try {
    const res = await api(roomApi(name, '/close'), {
      method: 'POST',
      json: { reopen: true }
    });
    applyRoomDetail(res.room || res);
    await hooks.catchUpOpenRoom?.(false);
    toast(`已恢复活跃房间 ${formatRoomLabel(name)}`);
  } catch (err) {
    toast(`恢复失败：${err.message}`);
  }
}

function wireDialogs() {
  const cDlg = $('confirmDlg');
  if (cDlg) {
    const finish = (ok) => {
      const fn = confirmResolver;
      confirmResolver = null;
      if (cDlg.open) cDlg.close();
      if (fn) fn(ok);
    };
    $('confirmOkBtn').addEventListener('click', () => finish(true));
    $('confirmCancelBtn').addEventListener('click', () => finish(false));
    cDlg.addEventListener('cancel', (e) => { e.preventDefault(); finish(false); });
  }

  document.querySelectorAll('[data-close-dlg]').forEach(btn => {
    btn.addEventListener('click', () => $(btn.dataset.closeDlg)?.close());
  });
  document.querySelectorAll('dialog.dlg').forEach(dlg => {
    if (dlg.id === 'confirmDlg') return;
    dlg.addEventListener('click', (e) => {
      if (e.target === dlg) dlg.close();
    });
  });

  $('lightboxDownloadBtn').addEventListener('click', () => {
    if (state.lightboxFile) triggerDownloadBlob(state.lightboxFile.blob, state.lightboxFile.filename);
  });
  $('previewDownloadBtn').addEventListener('click', () => {
    if (state.previewBlob) triggerDownloadBlob(state.previewBlob, state.previewFilename || 'file.txt');
  });

  $('newRoomInput')?.addEventListener('input', updateNewRoomHint);
  $('newRoomSubInput')?.addEventListener('input', updateNewRoomHint);

  $('newRoomForm').addEventListener('submit', async (e) => {
    e.preventDefault();
    const errEl = $('newRoomErr');
    errEl.hidden = true;
    const topic = $('newRoomTopic').value.trim();

    let name = '';
    let project = '';
    if (state.newRoomMode === 'project') {
      const rawProj = $('newRoomInput').value.trim();
      const slug = projectSlug(rawProj);
      if (!slug) {
        errEl.textContent = '请输入有效的项目名称（包含字母或数字）';
        errEl.hidden = false;
        return;
      }
      name = `${slug}/main`;
      project = rawProj;
    } else {
      const sub = $('newRoomSubInput').value.trim().toLowerCase();
      if (!sub || !/^[a-z0-9][a-z0-9._-]{0,63}$/.test(sub)) {
        errEl.textContent = '子房间名仅支持小写字母、数字和 - _ .';
        errEl.hidden = false;
        return;
      }
      name = `${state.newRoomParentSlug}/${sub}`;
      project = state.newRoomParentProject;
    }

    const btn = $('createRoomSubmit');
    btn.disabled = true;
    try {
      const body = { name, topic };
      if (project) body.project = project;
      const created = await api('/api/rooms', { method: 'POST', json: body });
      applyRoomDetail(created);
      $('newRoomDlg').close();
      await hooks.selectRoom?.(created.name || name);
      toast(`已创建 ${formatRoomLabel(created.name || name, project)}`);
    } catch (err) {
      errEl.textContent = err.message;
      errEl.hidden = false;
    } finally {
      btn.disabled = false;
    }
  });

  $('reopenFromBannerBtn')?.addEventListener('click', () => reopenRoom(state.currentRoom));

  $('closeRoomForm')?.addEventListener('submit', async (e) => {
    e.preventDefault();
    if (!state.currentRoom) return;
    const room = state.currentRoom;
    const sp = splitRoom(room);
    const summaryItem = state.rooms.find(r => r.name === room);
    const parent = summaryItem?.parent || (sp && sp.slug !== 'main' ? `${sp.project}/main` : '');
    const summary = parent ? $('closeRoomSummary').value.trim() : '';
    const errEl = $('closeRoomErr');
    errEl.hidden = true;
    const btn = $('closeRoomSubmit');
    btn.disabled = true;
    try {
      const res = await api(roomApi(room, '/close'), {
        method: 'POST',
        json: { summary, to_room: parent }
      });
      applyRoomDetail(res.room);
      $('closeRoomDlg').close();
      toast(res.summary_message ? `已归档 ${formatRoomLabel(room)}，并将决议回写至 ${formatRoomLabel(res.summary_message.room)}` : `已归档 ${formatRoomLabel(room)}`);
      if (res.summary_message?.room) {
        await hooks.selectRoom?.(res.summary_message.room);
      } else if (parent && state.rooms.some(r => r.name === parent && !r.archived_at)) {
        await hooks.selectRoom?.(parent);
      } else {
        await hooks.selectOverview?.();
      }
    } catch (err) {
      errEl.textContent = err.message;
      errEl.hidden = false;
    } finally {
      btn.disabled = false;
    }
  });

  async function runClearRoom(keepDecisions) {
    if (!state.currentRoom) return;
    const room = state.currentRoom;
    const label = keepDecisions ? '保留决议并清理闲聊' : '清空全部消息';
    const ok = await confirmDialog({
      title: `${label} (${formatRoomLabel(room)})`,
      body: keepDecisions
        ? '普通聊天和已过时讨论将被删除，白板与所有「决议」会完整保留。'
        : '本房间的所有消息记录将被永久清空，共享白板会保留。',
      confirmText: label,
      danger: !keepDecisions
    });
    if (!ok) return;
    try {
      const res = await api(`${roomApi(room, '/messages')}${keepDecisions ? '?keep_decisions=1' : ''}`, { method: 'DELETE' });
      $('clearMsgsDlg').close();
      await hooks.catchUpOpenRoom?.(true);
      toast(`已清理 ${formatRoomLabel(room)} 中的 ${res.deleted || 0} 条消息`);
    } catch (err) {
      toast(`清理失败：${err.message}`);
    }
  }
  $('clearKeepDecisionsBtn').addEventListener('click', () => runClearRoom(true));
  $('clearAllMsgsBtn').addEventListener('click', () => runClearRoom(false));
  $('deleteRoomBtn').addEventListener('click', async () => {
    if (!state.currentRoom) return;
    const room = state.currentRoom;
    const ok = await confirmDialog({
      title: `永久删除 ${formatRoomLabel(room)}`,
      body: `将永久删除房间 ${formatRoomLabel(room)} 及其全部消息、白板与附件，且无法恢复。`,
      confirmText: '永久删除',
      danger: true
    });
    if (!ok) return;
    try {
      await api(roomApi(room), { method: 'DELETE' });
      $('clearMsgsDlg').close();
      removeRoomFromState(room);
      state.currentRoom = null;
      state.roomDetail = null;
      state.messages = [];
      state.boardEditing = false;
      state.boardDirty = false;
      toast(`已删除房间 ${formatRoomLabel(room)}`);
      const nextActive = state.rooms.find(r => !r.archived_at);
      if (nextActive) await hooks.selectRoom?.(nextActive.name);
      else await hooks.selectOverview?.();
    } catch (err) {
      toast(`删除房间失败：${err.message}`);
    }
  });
}
