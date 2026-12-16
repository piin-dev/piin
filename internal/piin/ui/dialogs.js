// Native <dialog> controllers: Confirm, Lightbox, Text Preview, New Project / Sub-room, Close/Reopen, Clear/Delete Room.

import { english } from './language.js';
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
export function confirmDialog({ title = english ? 'Confirm action' : '确认操作', body = '', confirmText = english ? 'Confirm' : '确认', cancelText = english ? 'Cancel' : '取消', danger = false } = {}) {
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
    (danger ? $('confirmCancelBtn') : okBtn).focus();
  });
}

let imageRequest = 0;
function roomImages() {
  const media = state.view === 'overview'
    ? state.overview?.recent_media || []
    : state.messages.flatMap(m => m.attachments || []);
  return [...new Map(media.filter(a => a.is_image && !a.expired).map(a => [a.id, a])).values()];
}

function stepImage(direction) {
  const picker = state.lightboxFile?.picker;
  const items = picker?.images || roomImages();
  const index = items.findIndex(a => a.id === state.lightboxFile?.id);
  if (index === -1 || items.length < 2) return;
  const next = items[(index + direction + items.length) % items.length];
  openLightbox(next.id, next.filename, picker);
}

function setImageZoom(zoomed) {
  const viewport = $('imageViewport');
  const button = $('zoomImage');
  const img = $('lightboxImg');
  button.setAttribute('aria-pressed', String(zoomed));
  button.title = zoomed ? (english ? 'Fit to screen' : '适应窗口') : (english ? 'Zoom in' : '放大图片');
  button.setAttribute('aria-label', button.title);
  const width = img.clientWidth;
  img.style.width = zoomed ? Math.max(width * 2, img.naturalWidth) + 'px' : '';
  viewport.classList.toggle('zoomed', zoomed);
  viewport.scrollLeft = (viewport.scrollWidth - viewport.clientWidth) / 2;
  viewport.scrollTop = (viewport.scrollHeight - viewport.clientHeight) / 2;
}

export async function openLightbox(fileId, filename, picker = null) {
  const request = ++imageRequest;
  const room = state.currentRoom;
  try {
    const { url, blob } = await fetchThumb(fileId);
    if (request !== imageRequest || room !== state.currentRoom || !state.me || picker?.signal.aborted) return;
    const files = picker?.images || roomImages();
    const index = files.findIndex(a => a.id === fileId);
    const multiple = index >= 0 && files.length > 1;
    $('imagePrev').hidden = $('imageNext').hidden = !multiple;
    state.lightboxFile = { id: fileId, filename, blob, picker };
    $('lightboxPick').hidden = !picker;
    $('lightboxDownloadBtn').hidden = Boolean(picker);
    if (picker) $('lightboxSelected').checked = picker.checkbox(fileId).checked;
    setImageZoom(false);
    $('lightboxImg').src = url;
    $('lightboxImg').alt = filename;
    $('lightboxCaption').textContent = multiple ? `${index+1} / ${files.length} · ${filename}` : filename;
    if (!$('lightboxDlg').open) $('lightboxDlg').showModal();
  } catch (err) {
    toast(err.message);
  }
}

export function canPreviewText(file) {
  return /text\/|json|markdown|xml|yaml|javascript|csv/.test(file.mime_type) ||
    /\.(md|txt|json|log|diff|patch|yml|yaml|go|ts|js|py|rs|toml|csv)$/i.test(file.filename);
}

export async function openTextPreview(fileId, filename, signal) {
  try {
    const blob = await fetchRawBlob(fileId, signal);
    const txt = await blob.text();
    if (signal?.aborted) return;
    state.previewBlob = blob;
    state.previewFilename = filename;
    $('previewTitle').textContent = filename;
    const MAX_PREVIEW = 120000;
    $('previewBody').textContent = txt.length > MAX_PREVIEW
      ? txt.slice(0, MAX_PREVIEW) + (english ? '\n\n… Download the original for the full text.' : '\n\n… 下载原文件可查看完整内容。')
      : txt;
    if (!$('previewDlg').open) $('previewDlg').showModal();
  } catch (err) {
    if (!signal?.aborted) toast(err.message);
  }
}

function updateNewRoomHint() {
  const hint = $('newRoomHint');
  if (!hint) return;
  if (state.newRoomMode === 'project') {
    const raw = $('newRoomInput').value.trim();
    const slug = projectSlug(raw);
    hint.textContent = slug
      ? (english ? `Creates the main room ${slug}/main.` : `将创建主房间 ${slug}/main。`)
      : (english ? 'Enter a project name to preview its main room.' : '输入项目名称后即可预览主房间地址。');
  } else {
    const sub = $('newRoomSubInput').value.trim().toLowerCase();
    hint.textContent = sub
      ? `${state.newRoomParentSlug}/${sub}`
      : (english ? 'Archive the room when you finish and share a summary in the main room.' : '完成后可归档房间，并把摘要发回主房间。');
  }
}

export function openNewProjectDialog() {
  state.newRoomMode = 'project';
  state.newRoomParentProject = '';
  state.newRoomParentSlug = '';
  $('newRoomForm').reset();
  $('newRoomErr').hidden = true;
  $('newRoomTitle').textContent = english ? 'New project' : '新建项目';
  $('newRoomNameLabel').textContent = english ? 'Project name' : '项目名称';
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
  $('newRoomTitle').textContent = english ? `New room in ${state.newRoomParentProject}` : `在 ${state.newRoomParentProject} 下新建子房间`;
  $('newRoomNameLabel').textContent = english ? 'Room name' : '子房间名';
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
  $('clearMsgsTitle').textContent = english ? `Manage ${label}` : `管理房间 ${label}`;
  $('clearMsgsDesc').textContent = english ? 'Clearing messages keeps the whiteboard. Deleting the room removes both. Neither action can be undone.' : '清空消息会保留白板，删除房间会同时移除白板。两种操作均无法撤销。';
  if (!$('clearMsgsDlg').open) $('clearMsgsDlg').showModal();
}

export function openCloseRoomDialog() {
  if (!state.currentRoom || !state.roomDetail) return;
  const room = state.currentRoom;
  const sp = splitRoom(room);
  const summaryItem = state.rooms.find(r => r.name === room);
  const parent = summaryItem?.parent || (sp && sp.slug !== 'main' ? `${sp.project}/main` : '');
  const label = formatRoomLabel(room, state.roomDetail.project || '');
  $('closeRoomTitle').textContent = english ? `Archive ${label}` : `归档 ${label}`;
  $('closeRoomDesc').textContent = english ? 'This room will be read-only. You can still search its messages and reopen it later.' : '归档后房间变为只读，仍可搜索历史消息，也可以随时恢复。';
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
    toast((english ? 'Reopened ' : '已恢复房间 ') + formatRoomLabel(name));
  } catch (err) {
    toast((english ? 'Could not reopen the room. ' : '恢复失败，') + err.message);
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
      if (e.target === dlg) { dlg.close(); return; }
      if (dlg.id !== 'lightboxDlg') return;
      const vp = $('imageViewport');
      if (e.target.classList.contains('lightbox-wrap') ||
          (e.target === vp && e.offsetX <= vp.clientWidth && e.offsetY <= vp.clientHeight)) {
        dlg.close();
      }
    });
  });

  $('imagePrev').onclick = () => stepImage(-1);
  $('imageNext').onclick = () => stepImage(1);
  $('zoomImage').onclick = () => setImageZoom(!$('imageViewport').classList.contains('zoomed'));
  $('lightboxSelected').onchange = () => {
    const {picker, id} = state.lightboxFile;
    const box = picker.checkbox(id);
    box.checked = $('lightboxSelected').checked;
    box.dispatchEvent(new Event('change', { bubbles: true }));
  };
  $('lightboxDlg').addEventListener('keydown', e => {
    if (e.key === 'Escape') {
      e.preventDefault();
      $('lightboxDlg').close();
      return;
    }
    if (e.key === 'ArrowLeft' || e.key === 'ArrowRight') {
      e.preventDefault();
      stepImage(e.key === 'ArrowLeft' ? -1 : 1);
    }
  });
  $('lightboxDlg').addEventListener('close', () => {
    imageRequest++;
    setImageZoom(false);
    state.lightboxFile = null;
    $('lightboxImg').removeAttribute('src');
  });
  $('lightboxDownloadBtn').addEventListener('click', () => {
    if (state.lightboxFile) triggerDownloadBlob(state.lightboxFile.blob, state.lightboxFile.filename);
  });
  $('previewDownloadBtn').addEventListener('click', () => {
    if (state.previewBlob) triggerDownloadBlob(state.previewBlob, state.previewFilename || 'file.txt');
  });
  $('previewDlg').addEventListener('close', () => {
    state.previewBlob = null;
    $('previewBody').textContent = '';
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
        errEl.textContent = english ? 'Include a letter or number in the project name.' : '项目名需包含字母或数字。';
        errEl.hidden = false;
        return;
      }
      name = `${slug}/main`;
      project = rawProj;
    } else {
      const sub = $('newRoomSubInput').value.trim().toLowerCase();
      if (!sub || !/^[a-z0-9][a-z0-9._-]{0,63}$/.test(sub)) {
        errEl.textContent = english ? 'Use lowercase letters, numbers and - _ . only.' : '子房间名仅支持小写字母、数字和 - _ .';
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
      toast((english ? 'Created ' : '已创建 ') + formatRoomLabel(created.name || name, project));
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
      const target = res.summary_message && formatRoomLabel(res.summary_message.room);
      toast(target
        ? (english ? `Archived. Summary sent to ${target}.` : `已归档，摘要已发至 ${target}。`)
        : (english ? `Archived ${formatRoomLabel(room)}` : `已归档 ${formatRoomLabel(room)}`));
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

  $('clearAllMsgsBtn').addEventListener('click', async () => {
    if (!state.currentRoom) return;
    const room = state.currentRoom;
    const ok = await confirmDialog({
      title: english ? `Clear all messages in ${formatRoomLabel(room)}?` : `清空 ${formatRoomLabel(room)} 的全部消息？`,
      body: english ? 'Messages will be permanently deleted. The whiteboard will stay intact.' : '本房间的所有消息将被永久清空，共享白板会完整保留。',
      confirmText: english ? 'Clear messages' : '清空全部消息',
      danger: true
    });
    if (!ok) return;
    try {
      await api(roomApi(room, '/messages'), { method: 'DELETE' });
      $('clearMsgsDlg').close();
      await hooks.catchUpOpenRoom?.(true);
      toast(english ? `Messages cleared in ${formatRoomLabel(room)}` : `已清空 ${formatRoomLabel(room)} 的消息`);
    } catch (err) {
      toast((english ? 'Could not clear messages. ' : '清空消息失败。') + err.message);
    }
  });
  $('deleteRoomBtn').addEventListener('click', async () => {
    if (!state.currentRoom) return;
    const room = state.currentRoom;
    const ok = await confirmDialog({
      title: english ? `Delete ${formatRoomLabel(room)}?` : `永久删除 ${formatRoomLabel(room)}？`,
      body: english ? 'The room, its messages, whiteboard and attachments will be permanently deleted.' : '将永久删除房间及其全部消息、白板与附件，且无法恢复。',
      confirmText: english ? 'Delete permanently' : '永久删除',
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
      toast(english ? `Deleted ${formatRoomLabel(room)}` : `已删除房间 ${formatRoomLabel(room)}`);
      const nextActive = state.rooms.find(r => !r.archived_at);
      if (nextActive) await hooks.selectRoom?.(nextActive.name);
      else await hooks.selectOverview?.();
    } catch (err) {
      toast((english ? 'Could not delete the room. ' : '删除房间失败。') + err.message);
    }
  });
}
