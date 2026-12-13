// Native <dialog> controllers: Confirm, Lightbox, Text Preview, New Room, Clear/Delete Room, Connect Guide.

import {
  $, TEMPLATES, state, caps, projectSlug, isBodRoom,
  buildCliCommand, buildJoinPrompt, api, toast, fetchThumb, fetchRawBlob, triggerDownloadBlob
} from './state.js';
import { copyText } from './markdown.js';
import { applyRoomDetail, removeRoomFromState } from './store.js';

let hooks = {};
export function initDialogs(h) {
  hooks = h;
  wireDialogs();
}

// Replaces all browser window.confirm() popups with one accessible native <dialog>.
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

export function openNewRoomDialog(prefill = {}) {
  $('newRoomForm').reset();
  $('newRoomErr').hidden = true;
  if (prefill.project) $('newRoomProject').value = prefill.project;
  if (prefill.slug) $('newRoomSlug').value = prefill.slug;
  if (prefill.topic) $('newRoomTopic').value = prefill.topic;
  if (prefill.tpl) {
    const radio = document.querySelector(`input[name="roomTpl"][value="${prefill.tpl}"]`);
    if (radio) radio.checked = true;
  }
  const dlg = $('newRoomDlg');
  if (!dlg.open) dlg.showModal();
  const slugInp = $('newRoomSlug');
  slugInp.focus();
  if (prefill.slug && prefill.slug.endsWith('-')) {
    slugInp.setSelectionRange(slugInp.value.length, slugInp.value.length);
  }
}

export function openNewSubroomDialog(project) {
  const slug = projectSlug(project);
  openNewRoomDialog({ project, slug: slug ? `${slug}-` : '', tpl: 'subroom' });
}

// Single server-owned BoD opener: POSTs {name} and lets the server inherit parent project/autonomy/lead!
export async function openOrCreateProjectBod(project) {
  const slug = projectSlug(project);
  if (!slug) return;
  const bodName = `${slug}-bod`;
  if (state.rooms.some(r => r.name === bodName)) {
    hooks.selectRoom?.(bodName);
    return;
  }
  const tpl = TEMPLATES.bod;
  const parentExists = state.rooms.some(r => r.name === slug);
  try {
    const body = parentExists
      ? { name: bodName, topic: `${project} 专属议事会 (Council)`, board: tpl.board }
      : { name: bodName, project, topic: `${project} 专属议事会 (Council)`, autonomy: tpl.autonomy, board: tpl.board };
    const created = await api('/api/rooms', { method: 'POST', json: body });
    applyRoomDetail(created);
    await hooks.selectRoom?.(bodName);
    toast(`已开启 ${project} 项目议事会 #${bodName}`);
  } catch (err) {
    toast(`开启项目议事会失败：${err.message}`);
  }
}

export function openConnectDialog() {
  const origin = location.origin;
  $('detectedServerUrl').textContent = origin;
  const room = state.currentRoom || '';
  $('joinPromptBox').textContent = buildJoinPrompt({ url: origin, room });
  $('cfgCli').textContent = buildCliCommand({ url: origin, room });
  $('tsCmd').textContent = `tailscale serve --bg ${location.port || '8765'}`;
  const tokBtn = $('openTokensFromConnectBtn');
  if (tokBtn) tokBtn.hidden = !caps().admin;
  if (!$('connectDlg').open) $('connectDlg').showModal();
}

export function openClearRoomDialog() {
  if (!state.currentRoom) return;
  $('clearMsgsTitle').textContent = `管理房间 #${state.currentRoom}`;
  $('clearMsgsDesc').innerHTML = `清理 <strong>#${state.currentRoom}</strong> 的消息后无法恢复，但<strong>共享白板</strong>会完整保留。请选择操作：`;
  if (!$('clearMsgsDlg').open) $('clearMsgsDlg').showModal();
}

function wireDialogs() {
  // Confirm dialog resolution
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

  // Generic close buttons & backdrop click
  document.querySelectorAll('[data-close-dlg]').forEach(btn => {
    btn.addEventListener('click', () => $(btn.dataset.closeDlg)?.close());
  });
  document.querySelectorAll('dialog.dlg').forEach(dlg => {
    if (dlg.id === 'confirmDlg') return;
    dlg.addEventListener('click', (e) => {
      if (e.target === dlg) dlg.close();
    });
  });

  // Lightbox & Preview download
  $('lightboxDownloadBtn').addEventListener('click', () => {
    if (state.lightboxFile) triggerDownloadBlob(state.lightboxFile.blob, state.lightboxFile.filename);
  });
  $('previewDownloadBtn').addEventListener('click', () => {
    if (state.previewBlob) triggerDownloadBlob(state.previewBlob, state.previewFilename || 'file.txt');
  });

  // Connect Guide buttons
  $('openTokensFromConnectBtn').addEventListener('click', () => {
    $('connectDlg').close();
    hooks.openTokensDialog?.();
  });
  $('copyJoinPromptBtn').addEventListener('click', async () => {
    const ok = await copyText($('joinPromptBox').textContent);
    toast(ok ? '已复制拉人 Prompt，直接发给 Agent 即可接入' : '复制失败，请手动复制');
  });
  $('copyCfgBtn').addEventListener('click', async () => {
    const ok = await copyText($('cfgCli').textContent);
    toast(ok ? '已复制 CLI 接入命令' : '复制失败，请手动复制');
  });

  // New Room form
  $('newRoomForm').addEventListener('submit', async (e) => {
    e.preventDefault();
    const slug = $('newRoomSlug').value.trim().toLowerCase();
    const project = ($('newRoomProject')?.value || '').trim();
    const topic = $('newRoomTopic').value.trim();
    const tplKey = document.querySelector('input[name="roomTpl"]:checked')?.value || 'subroom';
    const tpl = TEMPLATES[tplKey] || TEMPLATES.subroom;
    const errEl = $('newRoomErr');
    errEl.hidden = true;
    const btn = $('createRoomSubmit');
    btn.disabled = true;
    try {
      const body = { name: slug, topic };
      if (project) body.project = project;
      if (caps().board) body.board = tpl.board;
      if (caps().admin && tplKey !== 'subroom') body.autonomy = tpl.autonomy;
      const created = await api('/api/rooms', { method: 'POST', json: body });
      applyRoomDetail(created);
      $('newRoomDlg').close();
      await hooks.selectRoom?.(slug);
      toast(`已创建房间 #${slug}`);
    } catch (err) {
      errEl.textContent = err.message;
      errEl.hidden = false;
    } finally {
      btn.disabled = false;
    }
  });

  // Clear / Delete Room actions
  async function runClearRoom(keepDecisions) {
    if (!state.currentRoom) return;
    const room = state.currentRoom;
    const label = keepDecisions ? '保留决议并清理闲聊' : '清空全部消息';
    const ok = await confirmDialog({
      title: `${label} (#${room})`,
      body: keepDecisions
        ? '普通聊天和已过时讨论将被删除，白板与所有「决议」会完整保留。'
        : '本房间的所有消息记录将被永久清空，共享白板会保留。',
      confirmText: label,
      danger: !keepDecisions
    });
    if (!ok) return;
    try {
      const res = await api(`/api/rooms/${encodeURIComponent(room)}/messages${keepDecisions ? '?keep_decisions=1' : ''}`, { method: 'DELETE' });
      $('clearMsgsDlg').close();
      await hooks.catchUpOpenRoom?.(true);
      toast(`已清理 #${room} 中的 ${res.deleted || 0} 条消息`);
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
      title: `永久删除 #${room}`,
      body: `将永久删除房间 #${room} 及其全部消息、白板与附件，且无法恢复。`,
      confirmText: '永久删除',
      danger: true
    });
    if (!ok) return;
    try {
      await api(`/api/rooms/${encodeURIComponent(room)}`, { method: 'DELETE' });
      $('clearMsgsDlg').close();
      removeRoomFromState(room);
      state.currentRoom = null;
      state.roomDetail = null;
      state.messages = [];
      state.boardEditing = false;
      state.boardDirty = false;
      toast(`已删除房间 #${room}`);
      if (state.rooms.length > 0) await hooks.selectRoom?.(state.rooms[0].name);
      else await hooks.selectOverview?.();
    } catch (err) {
      toast(`删除房间失败：${err.message}`);
    }
  });
}

export { isBodRoom };
