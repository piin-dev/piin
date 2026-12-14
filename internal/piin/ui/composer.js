// Composer with per-room draft isolation, room-pinned uploads, quiet decision toggle,
// ask reply/clarify bar, delivery_hint toast feedback, and @mention/@all autocomplete.

import { $, state, caps, roomApi, isCoarsePointer, api, toast } from './state.js';
import { esc, icon, stripMd, colorFor, formatSize } from './markdown.js';
import { updateMessageInStore } from './store.js';
import { ingestLiveMessage, patchMessageNode } from './timeline.js';

let hooks = {};
let tempFileSeq = 0;

export function initComposer(h) {
  hooks = h;
  wireComposer();
}

export function saveRoomDraft(room) {
  if (!room) return;
  const kind = state.composerKind || 'chat';
  const text = $('msgInput')?.value || '';
  if (!text && state.pendingFiles.length === 0 && !state.resolvesID && kind === 'chat') {
    state.drafts.delete(room);
    return;
  }
  state.drafts.set(room, {
    text,
    pendingFiles: state.pendingFiles.slice(),
    resolvesID: state.resolvesID,
    resolvesMeta: state.resolvesMeta ? { ...state.resolvesMeta } : null,
    kind
  });
}

export function restoreRoomDraft(room) {
  const d = room ? state.drafts.get(room) : null;
  $('msgInput').value = d?.text || '';
  state.pendingFiles = d?.pendingFiles ? d.pendingFiles.slice() : [];
  state.resolvesID = d?.resolvesID || 0;
  state.resolvesMeta = d?.resolvesMeta ? { ...d.resolvesMeta } : null;
  state.composerKind = d?.kind || 'chat';
  closeMentionMenu();
  autoGrowInput();
  renderPendingFiles();
  renderResolvingBar();
  syncComposerAccess();
  syncComposerMode();
}

export function insertMention(handle) {
  const ta = $('msgInput');
  if (!ta || !handle || !caps().post || state.roomDetail?.archived_at) return;
  const start = ta.selectionStart ?? ta.value.length;
  const end = ta.selectionEnd ?? ta.value.length;
  const before = ta.value.slice(0, start);
  const needsSpace = before.length > 0 && !/[\s([{\u3000]$/.test(before);
  const insert = `${needsSpace ? ' ' : ''}@${handle} `;
  ta.value = before + insert + ta.value.slice(end);
  const nextPos = start + insert.length;
  closeMentionMenu();
  autoGrowInput();
  syncSendState();
  saveRoomDraft(state.currentRoom);
  ta.focus();
  ta.setSelectionRange(nextPos, nextPos);
}

export function primeAskReply(id, author, resolveOnSend = true) {
  const orig = state.messages.find(m => m.id === id) || state.openQuestions.find(q => q.id === id);
  state.resolvesID = id;
  state.resolvesMeta = { author, body: orig?.body || '', resolveOnSend };
  renderResolvingBar();
  const ta = $('msgInput');
  if (!ta.value.trim() && author) {
    ta.value = `@${author} `;
  }
  autoGrowInput();
  syncSendState();
  ta.focus();
  ta.setSelectionRange(ta.value.length, ta.value.length);
  saveRoomDraft(state.currentRoom);
}

export function syncComposerAccess() {
  const archived = Boolean(state.roomDetail?.archived_at);
  const canPost = !archived && caps().post;
  const canReopen = Boolean(state.me?.perms?.includes('board') || state.me?.perms?.includes('admin'));
  const archBanner = $('archivedBanner');
  if (archBanner) {
    archBanner.hidden = !archived;
    const reopenBtn = $('reopenFromBannerBtn');
    if (reopenBtn) reopenBtn.hidden = !canReopen;
  }
  const box = $('composerBox');
  const ta = $('msgInput');
  if (!box || !ta) return;
  box.hidden = archived;
  box.classList.toggle('is-readonly', !canPost);
  ta.readOnly = !canPost;
  ta.placeholder = canPost
    ? '发消息 · @ 提及成员或 @all · 可粘贴或拖入文件'
    : '你在该房间仅有只读权限（可阅读消息与接收 @all）';
  if ($('attachBtn')) $('attachBtn').disabled = !canPost;
  if ($('decisionToggleBtn')) $('decisionToggleBtn').disabled = !canPost;
  if ($('askToggleBtn')) $('askToggleBtn').disabled = !canPost;
  syncSendState();
}

export function syncSendState() {
  if (!caps().post || state.sending) {
    $('sendBtn').disabled = true;
    return;
  }
  const hasText = $('msgInput').value.trim().length > 0;
  const uploading = state.pendingFiles.some(f => f.status === 'uploading');
  const hasReady = state.pendingFiles.some(f => f.status === 'ready');
  $('sendBtn').disabled = uploading || (!hasText && !hasReady);
}

export function syncComposerMode() {
  const kind = state.composerKind || 'chat';
  $('composerBox').classList.toggle('mode-decision', kind === 'decision');
  if ($('decisionToggleBtn')) $('decisionToggleBtn').setAttribute('aria-pressed', String(kind === 'decision'));
  if ($('askToggleBtn')) $('askToggleBtn').setAttribute('aria-pressed', String(kind === 'ask_human'));
  if (kind === 'decision') {
    $('sendLabel').className = '';
    $('sendLabel').textContent = '记为决议';
  } else if (kind === 'ask_human') {
    $('sendLabel').className = '';
    $('sendLabel').textContent = '提交提问';
  } else {
    $('sendLabel').className = 'sr-only';
    $('sendLabel').textContent = '发送';
  }
}

export function autoGrowInput() {
  const ta = $('msgInput');
  if (!ta) return;
  ta.style.height = 'auto';
  ta.style.height = Math.min(ta.scrollHeight, 192) + 'px';
}

export function renderPendingFiles() {
  $('pendingFiles').innerHTML = state.pendingFiles.map(f => {
    const ico = f.status === 'uploading' ? icon('spinner', 'i-sm spin') : (f.meta?.is_image ? icon('image', 'i-sm') : icon('file', 'i-sm'));
    const label = f.status === 'uploading'
      ? `${esc(f.name)} · 上传中…`
      : f.status === 'failed'
        ? `${esc(f.name)} · 失败`
        : `${esc(f.meta.filename)} (${formatSize(f.meta.size_bytes)})`;
    const retry = f.status === 'failed' ? `<button type="button" class="btn btn-sm btn-ghost" data-retry-upload="${f.tempId}">重试</button>` : '';
    return `<span class="pending-chip ${f.status === 'failed' ? 'failed' : ''}">
      ${ico}<span>${label}</span>${retry}
      <button type="button" class="icon-btn icon-btn-xs" data-remove-upload="${f.tempId}" aria-label="移除附件">${icon('x', 'i-sm')}</button>
    </span>`;
  }).join('');
  syncSendState();
}

export function renderResolvingBar() {
  if (state.resolvesID > 0 && state.resolvesMeta) {
    const willResolve = state.resolvesMeta.resolveOnSend !== false;
    $('resolvingBar').hidden = false;
    $('resolvingBar').classList.toggle('clarify', !willResolve);
    $('resolvingTitle').textContent = willResolve
      ? `回复并解决 @${state.resolvesMeta.author} 的提问 #${state.resolvesID}`
      : `追问 @${state.resolvesMeta.author} 的提问 #${state.resolvesID}（保持待拍板）`;
    $('resolvingQuote').textContent = stripMd(state.resolvesMeta.body);
    const toggleBtn = $('toggleResolveModeBtn');
    if (toggleBtn) toggleBtn.textContent = willResolve ? '改为仅追问' : '改为并解决';
    state.composerKind = 'chat';
    syncComposerMode();
  } else {
    $('resolvingBar').hidden = true;
  }
}

export function uploadFiles(fileList) {
  if (!state.currentRoom || !fileList?.length) return;
  if (!caps().post) {
    toast('你在该房间仅有只读权限，无法上传附件');
    return;
  }
  const targetRoom = state.currentRoom;
  for (const file of Array.from(fileList)) {
    const item = { tempId: ++tempFileSeq, name: file.name, file, room: targetRoom, status: 'uploading', meta: null };
    state.pendingFiles.push(item);
    saveRoomDraft(targetRoom);
    renderPendingFiles();
    performUpload(item);
  }
}

async function performUpload(item) {
  item.status = 'uploading';
  if (item.room === state.currentRoom) renderPendingFiles();
  try {
    const fd = new FormData();
    fd.append('file', item.file, item.name);
    const meta = await api(roomApi(item.room, '/files'), { method: 'POST', body: fd });
    item.status = 'ready';
    item.meta = meta;
  } catch (err) {
    item.status = 'failed';
    toast(`上传 ${item.name} 失败：${err.message}`);
  }
  const draft = state.drafts.get(item.room);
  if (draft) {
    const idx = draft.pendingFiles.findIndex(f => f.tempId === item.tempId);
    if (idx >= 0) draft.pendingFiles[idx] = item;
  }
  if (item.room === state.currentRoom) {
    renderPendingFiles();
  }
}

export async function sendMessage() {
  if (!state.currentRoom || state.sending) return;
  if (!caps().post) {
    toast('你在该房间仅有只读权限，无法发言');
    return;
  }
  const room = state.currentRoom;
  const body = $('msgInput').value.trim();
  const ready = state.pendingFiles.filter(f => f.status === 'ready' && f.room === room);
  if (!body && ready.length === 0) return;

  const kind = state.composerKind || 'chat';
  const willResolve = Boolean(state.resolvesID > 0 && state.resolvesMeta?.resolveOnSend !== false);
  const payload = { body, kind };
  if (ready.length > 0) payload.file_ids = ready.map(f => f.meta.id);
  if (willResolve) payload.resolves_id = state.resolvesID;

  const resolvedTarget = willResolve ? state.resolvesID : 0;
  const sentTempIds = new Set(ready.map(f => f.tempId));
  state.sending = true;
  $('sendBtn').disabled = true;
  $('msgInput').readOnly = true;
  try {
    const msg = await api(roomApi(room, '/messages'), { method: 'POST', json: payload });
    if (state.currentRoom === room) {
      $('msgInput').value = '';
      autoGrowInput();
      state.pendingFiles = state.pendingFiles.filter(f => !sentTempIds.has(f.tempId));
      state.resolvesID = 0;
      state.resolvesMeta = null;
      state.composerKind = 'chat';
      saveRoomDraft(room);
      renderPendingFiles();
      renderResolvingBar();
      syncComposerMode();
      closeMentionMenu();
      ingestLiveMessage(msg, true);
    } else {
      state.drafts.delete(room);
    }
    if (msg.delivery_hint) {
      toast(msg.delivery_hint, 4800);
    }
    if (resolvedTarget > 0) {
      const orig = state.messages.find(m => m.id === resolvedTarget && m.room === room) || state.openQuestions.find(q => q.id === resolvedTarget);
      if (orig && !orig.resolved_at) {
        const updated = { ...orig, resolved_by: state.me?.name || 'owner', resolved_at: new Date().toISOString() };
        updateMessageInStore(updated);
        if (state.currentRoom === room) patchMessageNode(updated);
      }
    }
  } catch (err) {
    toast(`发送失败：${err.message}`);
  } finally {
    state.sending = false;
    $('msgInput').readOnly = !caps().post;
    syncSendState();
  }
}

// --- @Mention & @all Autocomplete ---

function buildMentionCandidates(query) {
  const q = query.toLowerCase();
  const map = new Map();
  for (const m of (state.roomMembers || [])) {
    map.set(m.name, { name: m.name, role: m.role || 'agent', status: m.status && m.status !== 'offline' ? m.status : '' });
  }
  for (const p of (state.presence || [])) {
    if (map.has(p.name)) {
      map.get(p.name).status = p.status;
    } else if (state.roomMembers.length === 0) {
      map.set(p.name, { name: p.name, role: p.role || 'agent', status: p.status });
    }
  }
  for (const msg of state.messages.slice(-50)) {
    if (msg.author && !map.has(msg.author)) {
      map.set(msg.author, { name: msg.author, role: 'agent', status: '' });
    }
  }
  const rank = (it) => (it.status === 'listening' ? 0 : it.status === 'active' ? 1 : (it.role === 'agent' ? 2 : 3));
  const items = Array.from(map.values())
    .filter(it => !q || it.name.toLowerCase().includes(q))
    .sort((a, b) => (rank(a) - rank(b)) || a.name.localeCompare(b.name))
    .slice(0, 8);
  if (!q || 'all'.includes(q)) {
    items.unshift({ name: 'all', role: 'broadcast', status: 'all' });
  }
  return items;
}

export function renderMentionMenu() {
  const el = $('mentionMenu');
  if (!el) return;
  if (!state.mentionOpen || state.mentionItems.length === 0) {
    el.hidden = true;
    return;
  }
  el.hidden = false;
  el.innerHTML = state.mentionItems.map((item, idx) => {
    const isAll = item.name === 'all';
    const live = item.status === 'listening' || item.status === 'active';
    const statusText = isAll
      ? '本房全员'
      : (item.status === 'listening' ? '蹲守中' : (item.status === 'active' ? '在线' : (item.role === 'human' ? '人类' : 'Agent')));
    const avBg = isAll ? 'var(--accent)' : colorFor(item.name);
    const avText = isAll ? 'ALL' : item.name.slice(0, 2);
    return `
      <button type="button" class="mention-item" role="option"
              data-mention-name="${esc(item.name)}"
              aria-selected="${idx === state.mentionIdx ? 'true' : 'false'}">
        <span class="mention-left">
          <span class="avatar avatar-sm" style="background:${avBg}" aria-hidden="true">${esc(avText)}</span>
          <span class="mention-name">@${esc(item.name)}</span>
        </span>
        <span class="mention-meta ${live || isAll ? 'is-live' : ''}">
          ${live ? '<span class="dot live" aria-hidden="true"></span>' : ''}
          <span>${esc(statusText)}</span>
        </span>
      </button>
    `;
  }).join('');
}

export function closeMentionMenu() {
  if (!state.mentionOpen) return;
  state.mentionOpen = false;
  state.mentionItems = [];
  state.mentionRange = null;
  state.mentionIdx = 0;
  renderMentionMenu();
}

function updateMentionAutocomplete() {
  const ta = $('msgInput');
  if (!ta || document.activeElement !== ta || ta.readOnly) {
    closeMentionMenu();
    return;
  }
  const pos = ta.selectionStart ?? 0;
  const before = ta.value.slice(0, pos);
  const m = before.match(/(?:^|[\s([{\u3000-\u303F\uFF00-\uFFEF])@([a-zA-Z0-9._-]{0,32})$/);
  if (!m) {
    closeMentionMenu();
    return;
  }
  const query = m[1];
  const atPos = pos - query.length - 1;
  const items = buildMentionCandidates(query);
  if (items.length === 0) {
    closeMentionMenu();
    return;
  }
  state.mentionOpen = true;
  state.mentionRange = { start: atPos, end: pos };
  state.mentionItems = items;
  if (state.mentionIdx >= items.length) state.mentionIdx = 0;
  renderMentionMenu();
}

function applyMentionChoice(name) {
  const ta = $('msgInput');
  if (!ta || !state.mentionRange) return;
  const { start, end } = state.mentionRange;
  const insert = `@${name} `;
  ta.value = ta.value.slice(0, start) + insert + ta.value.slice(end);
  const nextPos = start + insert.length;
  ta.focus();
  ta.setSelectionRange(nextPos, nextPos);
  closeMentionMenu();
  autoGrowInput();
  syncSendState();
  saveRoomDraft(state.currentRoom);
}

function wireComposer() {
  $('msgInput').addEventListener('input', () => {
    autoGrowInput();
    syncSendState();
    updateMentionAutocomplete();
    saveRoomDraft(state.currentRoom);
  });
  $('msgInput').addEventListener('click', updateMentionAutocomplete);
  $('msgInput').addEventListener('blur', () => setTimeout(closeMentionMenu, 140));
  $('msgInput').addEventListener('keydown', (e) => {
    if (e.isComposing || e.keyCode === 229) return;
    if (state.mentionOpen && state.mentionItems.length > 0) {
      if (e.key === 'ArrowDown') {
        e.preventDefault();
        state.mentionIdx = (state.mentionIdx + 1) % state.mentionItems.length;
        renderMentionMenu();
        return;
      }
      if (e.key === 'ArrowUp') {
        e.preventDefault();
        state.mentionIdx = (state.mentionIdx - 1 + state.mentionItems.length) % state.mentionItems.length;
        renderMentionMenu();
        return;
      }
      if (e.key === 'Enter' || e.key === 'Tab') {
        e.preventDefault();
        applyMentionChoice(state.mentionItems[state.mentionIdx].name);
        return;
      }
      if (e.key === 'Escape') {
        e.preventDefault();
        e.stopPropagation();
        closeMentionMenu();
        return;
      }
    }
    if (e.key === 'Enter' && !e.shiftKey && !isCoarsePointer()) {
      e.preventDefault();
      if (!state.sending && !$('sendBtn').disabled) sendMessage();
    }
  });
  $('msgInput').addEventListener('paste', (e) => {
    const files = Array.from(e.clipboardData?.items || []).filter(i => i.kind === 'file').map(i => i.getAsFile()).filter(Boolean);
    if (files.length > 0) {
      e.preventDefault();
      uploadFiles(files);
    }
  });

  $('mentionMenu').addEventListener('mousedown', (e) => {
    const btn = e.target.closest('[data-mention-name]');
    if (!btn) return;
    e.preventDefault();
    applyMentionChoice(btn.dataset.mentionName);
  });

  $('sendBtn').addEventListener('click', sendMessage);
  $('attachBtn').addEventListener('click', () => $('filePicker').click());
  $('filePicker').addEventListener('change', (e) => {
    uploadFiles(e.target.files);
    e.target.value = '';
  });

  $('pendingFiles').addEventListener('click', (e) => {
    const rem = e.target.closest('[data-remove-upload]');
    if (rem) {
      const tid = Number(rem.dataset.removeUpload);
      state.pendingFiles = state.pendingFiles.filter(f => f.tempId !== tid);
      saveRoomDraft(state.currentRoom);
      renderPendingFiles();
      return;
    }
    const ret = e.target.closest('[data-retry-upload]');
    if (ret) {
      const item = state.pendingFiles.find(f => f.tempId === Number(ret.dataset.retryUpload));
      if (item) performUpload(item);
    }
  });

  $('clearResolveBtn').addEventListener('click', () => {
    state.resolvesID = 0;
    state.resolvesMeta = null;
    saveRoomDraft(state.currentRoom);
    renderResolvingBar();
  });
  $('toggleResolveModeBtn')?.addEventListener('click', () => {
    if (!state.resolvesMeta) return;
    state.resolvesMeta.resolveOnSend = state.resolvesMeta.resolveOnSend === false;
    saveRoomDraft(state.currentRoom);
    renderResolvingBar();
  });

  $('decisionToggleBtn')?.addEventListener('click', () => {
    state.composerKind = state.composerKind === 'decision' ? 'chat' : 'decision';
    syncComposerMode();
    saveRoomDraft(state.currentRoom);
    $('msgInput').focus();
  });
  $('askToggleBtn')?.addEventListener('click', () => {
    state.composerKind = state.composerKind === 'ask_human' ? 'chat' : 'ask_human';
    syncComposerMode();
    saveRoomDraft(state.currentRoom);
    $('msgInput').focus();
  });
}
