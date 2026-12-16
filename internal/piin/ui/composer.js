import { english } from './language.js';
// Composer with per-room draft isolation, room-pinned uploads,
// question resolution, delivery_hint toast feedback, and @mention/@all autocomplete.

import { $, state, caps, roomApi, isCoarsePointer, api, toast } from './state.js';
import { esc, icon, stripMd, renderAvatarHTML, formatSize } from './markdown.js';
import { updateMessageInStore } from './store.js';
import { ingestLiveMessage, isNearBottom, patchMessageNode, scrollToBottom } from './timeline.js';

let hooks = {};
let tempFileSeq = 0;

// Native text fields keep IME and selection behavior on both sides of a photo.
// The first field owns the opening text. Each inline image owns the text after it.
let activePart = null;
const currentInput = () => activePart?.isConnected ? activePart : $('msgInput');
const imageField = item => $('after-' + item.tempId);
const isInline = item => item.after !== undefined;

function rememberText(ta) {
  if (ta === $('msgInput')) return;
  const item = state.pendingFiles.find(f => imageField(f) === ta);
  if (item) item.after = ta.value;
}

function messageBody(ready) {
  const first = $('msgInput').value;
  if (!first.trim() && !ready.some(f => f.after?.trim())) return '';
  const parts = [first];
  ready.forEach((item, i) => {
    if (!isInline(item)) return;
    if (item.meta.is_image) parts.push(`![image](attachment:${i+1})`);
    parts.push(item.after);
  });
  return parts.join('\n').trim();
}


export function initComposer(h) {
  hooks = h;
  wireComposer();
}

export function saveRoomDraft(room, replyPrefix = state.drafts.get(room)?.replyPrefix) {
  if (!room) return;
  const kind = state.composerKind || 'chat';
  rememberText(currentInput());
  const text = $('msgInput')?.value || '';
  if (!text && state.pendingFiles.length === 0 && !state.resolving && kind === 'chat') {
    state.drafts.delete(room);
    return;
  }
  state.drafts.set(room, {
    text,
    replyPrefix: replyPrefix && text.startsWith(replyPrefix) ? replyPrefix : '',
    pendingFiles: state.pendingFiles.slice(),
    resolving: state.resolving,
    kind
  });
}

export function restoreRoomDraft(room) {
  activePart = null;
  $('draftBody').replaceChildren($('msgInput'));
  const d = room ? state.drafts.get(room) : null;
  $('msgInput').value = d?.text || '';
  state.pendingFiles = d?.pendingFiles ? d.pendingFiles.slice() : [];
  state.resolving = d?.resolving || null;
  state.composerKind = d?.kind || 'chat';
  closeMentionMenu();
  autoGrowInput();
  renderPendingFiles();
  renderResolvingBar();
  syncComposerAccess();
  syncComposerMode();
}

function insertComposerToken(token) {
  const ta = currentInput();
  if (!ta || !token || state.sending || !caps().post || state.roomDetail?.archived_at) return;
  const start = ta.selectionStart ?? ta.value.length;
  const end = ta.selectionEnd ?? ta.value.length;
  const before = ta.value.slice(0, start);
  const needsSpace = before.length > 0 && !/[\s([{\u3000]$/.test(before);
  const insert = `${needsSpace ? ' ' : ''}${token}`;
  ta.value = before + insert + ta.value.slice(end);
  const nextPos = start + insert.length;
  closeMentionMenu();
  autoGrowInput();
  syncSendState();
  saveRoomDraft(state.currentRoom);
  ta.focus();
  ta.setSelectionRange(nextPos, nextPos);
}

export function insertMention(handle) {
  if (handle) insertComposerToken(`@${handle} `);
}

export function insertMsgRef(id) {
  if (id) insertComposerToken(`#${id} `);
}

export function primeReply(id, resolve = false) {
  const room = state.currentRoom;
  if (!room || state.sending || !caps().post || state.roomDetail?.archived_at) return;
  const orig = state.messages.find(m => m.id === id) || state.askMessages?.find(m => m.id === id) || state.openQuestions.find(q => q.id === id);
  if (!orig || orig.room !== room) return;
  if (resolve && (orig.kind !== 'ask_human' || orig.resolved_at)) return;

  const keepBottom = resolve && !state.resolving && isNearBottom();
  state.resolving = resolve ? { id, author: orig.author, body: orig.body } : null;
  state.composerKind = 'chat';
  syncComposerMode();
  renderResolvingBar();

  // Replace only a prefix we inserted and the writer left intact.
  const ta = $('msgInput');
  rememberText(currentInput());
  const old = state.drafts.get(room)?.replyPrefix;
  const mention = orig.author === state.me?.name ? '' : `@${orig.author} `;
  const prefix = `${mention}#${id} `;
  const replacing = old && ta.value.startsWith(old);
  const insert = !ta.value.startsWith(prefix);
  if (insert) ta.setRangeText(prefix, 0, replacing ? old.length : 0, 'end');
  closeMentionMenu();
  autoGrowInput();
  syncSendState();
  saveRoomDraft(room, insert ? prefix : old);
  ta.focus();
  ta.setSelectionRange(ta.value.length, ta.value.length);
  if (keepBottom) scrollToBottom();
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
  for (const field of $('draftBody').querySelectorAll('textarea')) field.readOnly = !canPost || state.sending;
  const lead = state.roomDetail?.lead_agent;
  const hint = lead && state.me?.role === 'human'
    ? (english ? `No mention? @${lead} gets notified.` : `不点名时会通知 @${lead}`)
    : (english ? 'Use @ to notify someone.' : '用 @ 通知对方。');
  ta.placeholder = canPost
    ? (english ? 'Write a message. ' : '输入消息。') + hint
    : (english ? 'Read-only room' : '此房间只读，仍可接收 @all 提醒');
  if ($('attachBtn')) $('attachBtn').disabled = !canPost || state.sending;
  if ($('askToggleBtn')) $('askToggleBtn').disabled = !canPost;
  syncSendState();
}

export function syncSendState() {
  if (!caps().post || state.sending || state.roomDetail?.archived_at) {
    $('sendBtn').disabled = true;
    return;
  }
  const hasText = $('msgInput').value.trim().length > 0;
  const blocked = state.pendingFiles.some(f => f.status !== 'ready');
  const hasReady = state.pendingFiles.some(f => f.status === 'ready');
  $('sendBtn').disabled = blocked || (!hasText && !hasReady);
}

export function syncComposerMode() {
  const kind = state.composerKind || 'chat';
  if ($('askToggleBtn')) $('askToggleBtn').setAttribute('aria-pressed', String(kind === 'ask_human'));
  if (kind === 'ask_human') {
    $('sendLabel').className = '';
    $('sendLabel').textContent = (english ? 'Ask a question' : '提交提问');
  } else {
    $('sendLabel').className = 'sr-only';
    $('sendLabel').textContent = (english ? 'Send' : '发送');
  }
}

export function autoGrowInput(ta = currentInput()) {
  ta.style.height = 'auto';
  ta.style.height = ta.scrollHeight + 'px';
}

function fileControls(item) {
  const retry = item.status === 'failed'
    ? `<button type="button" class="btn btn-sm" data-retry-upload="${item.tempId}">${english ? 'Retry' : '重试'}</button>` : '';
  return `${retry}<button type="button" class="icon-btn icon-btn-xs" data-remove-upload="${item.tempId}"
    aria-label="${english ? 'Remove' : '移除附件'} ${esc(item.name)}">${icon('x', 'i-sm')}</button>`;
}

function insertImage(item, previous) {
  const box = document.createElement('div');
  box.className = 'draft-image';
  box.dataset.photo = item.tempId;
  const img = new Image();
  img.alt = item.name;
  const url = URL.createObjectURL(item.file);
  img.onload = () => URL.revokeObjectURL(url);
  img.onerror = () => {
    URL.revokeObjectURL(url);
    img.replaceWith(document.createTextNode(english ? 'No preview' : '无法预览'));
  };
  img.src = url;
  box.append(img, document.createElement('span'));
  const field = $('msgInput').cloneNode(false);
  field.id = 'after-' + item.tempId;
  field.value = item.after;
  field.placeholder = '';
  field.setAttribute('aria-label', (english ? 'Text after ' : '图片后的文字 ') + item.name);
  previous.after(box, field);
  autoGrowInput(field);
  return field;
}

export function renderPendingFiles() {
  const files = [];
  let previous = $('msgInput');
  for (const item of state.pendingFiles) {
    const status = item.status === 'uploading' ? (english ? 'Uploading…' : '上传中…')
      : item.status === 'failed' ? (english ? 'Failed' : '上传失败') : '';
    if (isInline(item)) {
      previous = imageField(item) || insertImage(item, previous);
      const box = previous.previousElementSibling;
      if (box.dataset.status !== item.status) {
        box.dataset.status = item.status;
        box.classList.toggle('failed', item.status === 'failed');
        box.lastElementChild.innerHTML = status + fileControls(item);
        box.lastElementChild.setAttribute('aria-live','polite');
      }
    } else {
      files.push(`<span class="pending-chip${item.status === 'failed' ? ' failed' : ''}">
        ${icon('file','i-sm')}<span title="${esc(item.name)}">${esc(item.name)} · ${status || formatSize(item.meta.size_bytes)}</span>${fileControls(item)}
      </span>`);
    }
  }
  $('pendingFiles').innerHTML = files.join('');
  syncSendState();
}

function removeUpload(id) {
  if (state.sending) return;
  const item = state.pendingFiles.find(f => f.tempId === id);
  if (!item) return;
  if (isInline(item)) {
    const tail = imageField(item);
    const box = tail.previousElementSibling;
    const head = box.previousElementSibling;
    const caret = head.value.length;
    head.value += tail.value;
    box.remove();
    tail.remove();
    activePart = head;
    autoGrowInput(head);
    head.focus();
    head.setSelectionRange(caret, caret);
  }
  state.pendingFiles = state.pendingFiles.filter(f => f !== item);
  saveRoomDraft(state.currentRoom);
  renderPendingFiles();
}

export function renderResolvingBar() {
  const target = state.resolving;
  $('resolvingBar').hidden = !target;
  if (!target) return;
  $('resolvingTitle').textContent = english
    ? `Sending will resolve #${target.id} from @${target.author}`
    : `发送后将解决 @${target.author} 的提问 #${target.id}`;
  $('resolvingQuote').textContent = stripMd(target.body || '');
}

export function uploadFiles(fileList) {
  if (!state.currentRoom || !fileList?.length) return;
  if (!caps().post) {
    toast(english ? 'This room is read-only. Uploads are disabled.' : '此房间只读，无法上传附件。');
    return;
  }
  if (state.sending) return;
  const room = state.currentRoom;
  closeMentionMenu();
  for (const file of fileList) {
    const item = { tempId: ++tempFileSeq, name: file.name, file, room, status: 'uploading', meta: null };
    if (/^image\/(?:png|jpeg|gif|webp)$/i.test(file.type)) {
      const field = currentInput();
      const at = state.pendingFiles.findIndex(f => imageField(f) === field) + 1;
      item.after = field.value.slice(field.selectionEnd);
      field.value = field.value.slice(0, field.selectionStart);
      rememberText(field);
      autoGrowInput(field);
      state.pendingFiles.splice(at, 0, item);
      activePart = insertImage(item, field);
      activePart.focus();
      activePart.setSelectionRange(0, 0);
      activePart.scrollIntoView({ block: 'nearest' });
    } else {
      state.pendingFiles.push(item);
    }
    saveRoomDraft(room);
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
    if (!isInline(item) && state.pendingFiles.includes(item))
      toast(english ? `Could not upload ${item.name}. ${err.message}` : `上传 ${item.name} 失败。${err.message}`);
  }
  if (item.room === state.currentRoom && state.pendingFiles.includes(item)) renderPendingFiles();
}

export async function sendMessage() {
  if (!state.currentRoom || state.sending) return;
  if (!caps().post) {
    toast(english ? 'This room is read-only.' : '此房间只读，无法发送消息。');
    return;
  }
  const room = state.currentRoom;
  if (state.pendingFiles.some(f => f.status !== 'ready')) {
    toast(english ? 'Wait for uploads to finish. Retry or remove failed files.' : '请等附件上传完成。上传失败的附件可重试或移除。');
    return;
  }
  rememberText(currentInput());
  const ready = state.pendingFiles.filter(f => f.status === 'ready' && f.room === room);
  const body = messageBody(ready);
  if (!body && ready.length === 0) return;

  const kind = state.composerKind || 'chat';
  const resolvedTarget = state.resolving?.id;
  const payload = { body, kind };
  if (ready.length > 0) payload.file_ids = ready.map(f => f.meta.id);
  if (resolvedTarget) payload.resolves_id = resolvedTarget;
  const sentTempIds = new Set(ready.map(f => f.tempId));
  state.sending = true;
  $('sendBtn').disabled = true;
  syncComposerAccess();
  try {
    const msg = await api(roomApi(room, '/messages'), { method: 'POST', json: payload });
    if (state.currentRoom === room) {
      activePart = null;
      $('draftBody').replaceChildren($('msgInput'));
      $('msgInput').value = '';
      autoGrowInput();
      state.pendingFiles = state.pendingFiles.filter(f => !sentTempIds.has(f.tempId));
      state.resolving = null;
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
      const hint = msg.delivery_hint;
      let label = hint;
      if (!english) {
        const handles = hint.match(/@[a-z0-9._-]+/gi)?.join('、') || '';
        if (hint.startsWith('no @mention')) label = '已发送。未指定接收人，也没有默认接话助手。';
        if (hint.startsWith('unknown or non-member')) label = '以下成员不在这个房间，未收到通知：' + handles;
        if (hint.startsWith('lead_agent')) label = '默认接话助手当前无法接收，请直接 @ 在线成员。';
      }
      toast(label, 4800);
    }
    if (resolvedTarget) {
      const orig = state.messages.find(m => m.id === resolvedTarget && m.room === room) || state.openQuestions.find(q => q.id === resolvedTarget);
      if (orig && !orig.resolved_at) {
        const updated = { ...orig, resolved_by: state.me?.name || 'owner', resolved_at: new Date().toISOString() };
        updateMessageInStore(updated);
        if (state.currentRoom === room) patchMessageNode(updated);
      }
    }
  } catch (err) {
    toast((english ? 'Could not send. ' : '发送失败。') + err.message);
  } finally {
    state.sending = false;
    syncComposerAccess();
  }
}

// --- @Mention / @all & #Message / #Room Autocomplete ---

function isInsideInlineCode(before) {
  const line = before.slice(before.lastIndexOf('\n') + 1);
  let open = 0;
  for (const m of line.matchAll(/`+/g)) {
    const len = m[0].length;
    if (open === 0) open = len;
    else if (open === len) open = 0;
  }
  return open > 0;
}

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
    .slice(0, 8)
    .map(it => ({ ...it, kind: 'mention', insert: `@${it.name} ` }));
  if (!q || 'all'.includes(q)) {
    items.unshift({ kind: 'mention', name: 'all', role: 'broadcast', status: 'all', insert: '@all ' });
  }
  return items;
}

function buildRefCandidates(query) {
  const q = query.toLowerCase();
  const digitsOnly = /^\d+$/.test(q);
  const msgItems = [];
  for (let i = state.messages.length - 1; i >= 0 && msgItems.length < 6; i--) {
    const m = state.messages[i];
    if (!m?.id) continue;
    const excerpt = stripMd(m.body) || (m.attachments?.length
      ? (english ? `${m.attachments.length} file(s)` : `${m.attachments.length} 个附件`)
      : '');
    const idStr = String(m.id);
    if (!q || idStr.includes(q) || (m.author || '').toLowerCase().includes(q) || excerpt.toLowerCase().includes(q)) {
      msgItems.push({
        kind: 'msg-ref',
        name: `#${idStr}`,
        author: m.author || '',
        excerpt: excerpt.slice(0, 52),
        insert: `#${idStr} `
      });
    }
  }
  const roomItems = [];
  if (!digitsOnly) {
    for (const r of (state.rooms || [])) {
      if (r.archived_at) continue;
      if (!q || r.name.toLowerCase().includes(q) || (r.project || '').toLowerCase().includes(q) || (r.topic || '').toLowerCase().includes(q)) {
        roomItems.push({
          kind: 'room-ref',
          name: `#${r.name}`,
          meta: r.project || '',
          excerpt: (r.topic || '').slice(0, 44),
          insert: `#${r.name} `
        });
        if (roomItems.length >= 4) break;
      }
    }
  }
  return digitsOnly ? msgItems : (q && !msgItems.length ? roomItems : [...msgItems.slice(0, 5), ...roomItems.slice(0, 3)]);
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
    if (item.kind === 'msg-ref' || item.kind === 'room-ref') {
      const sub = item.kind === 'msg-ref'
        ? [item.author, item.excerpt].filter(Boolean).join(' · ')
        : (item.excerpt || item.meta || (english ? 'Room' : '房间'));
      const badge = item.kind === 'room-ref' ? (english ? 'Room' : '房间') : '';
      return `
        <button type="button" class="mention-item" role="option"
                data-mention-idx="${idx}"
                data-mention-name="${esc(item.name)}"
                aria-selected="${idx === state.mentionIdx ? 'true' : 'false'}">
          <span class="mention-left">
            <span class="mention-ref-tag">${esc(item.name)}</span>
            <span class="mention-excerpt">${esc(sub)}</span>
          </span>
          ${badge ? `<span class="mention-meta">${esc(badge)}</span>` : ''}
        </button>
      `;
    }
    const isAll = item.name === 'all';
    const live = item.status === 'listening' || item.status === 'active';
    const statusText = isAll
      ? (english ? 'Everyone here' : '本房全员')
      : (item.status === 'listening' ? (english ? 'Listening' : '等待消息') : (item.status === 'active' ? (english ? 'Online' : '在线') : (item.role === 'human' ? (english ? 'Human' : '人类') : 'Agent')));
    const avHTML = isAll
      ? `<span class="avatar avatar-sm" style="background:var(--accent)" aria-hidden="true">ALL</span>`
      : renderAvatarHTML(item.name, item.role || '', 'avatar-sm');
    return `
      <button type="button" class="mention-item" role="option"
              data-mention-idx="${idx}"
              data-mention-name="${esc(item.name)}"
              aria-selected="${idx === state.mentionIdx ? 'true' : 'false'}">
        <span class="mention-left">
          ${avHTML}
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
  const ta = currentInput();
  if (!ta || document.activeElement !== ta || ta.readOnly) {
    closeMentionMenu();
    return;
  }
  const pos = ta.selectionStart ?? 0;
  const before = ta.value.slice(0, pos);
  if (isInsideInlineCode(before)) {
    closeMentionMenu();
    return;
  }
  let items = [];
  let triggerPos = -1;
  const isOddBackslash = (posIdx) => {
    let k = 0;
    while (posIdx - 1 - k >= 0 && before[posIdx - 1 - k] === '\\') k++;
    return k % 2 === 1;
  };
  const atMatch = before.match(/(?:^|[^a-zA-Z0-9._-])[@＠]([a-zA-Z0-9._-]{0,64})$/);
  if (atMatch) {
    const query = atMatch[1];
    const candPos = pos - query.length - 1;
    const slashAfterWord = candPos > 0 && before[candPos - 1] === '/' && !/(?:^|[^a-zA-Z0-9._-])(?:[@＠][a-zA-Z0-9._-]+|[#＃][1-9]\d*)\/$/.test(before.slice(0, candPos));
    if (!isOddBackslash(candPos) && !slashAfterWord) {
      triggerPos = candPos;
      items = buildMentionCandidates(query);
    }
  } else {
    const refMatch = before.match(/(?:^|[^a-zA-Z0-9_&#＃])[#＃]([^\s#＃]{0,48})$/);
    if (refMatch) {
      const query = refMatch[1];
      const candPos = pos - query.length - 1;
      const slashAfterWord = candPos > 0 && before[candPos - 1] === '/' && !/(?:^|[^a-zA-Z0-9._-])(?:[@＠][a-zA-Z0-9._-]+|[#＃][1-9]\d*)\/$/.test(before.slice(0, candPos));
      if (!isOddBackslash(candPos) && !slashAfterWord) {
        triggerPos = candPos;
        items = buildRefCandidates(query);
      }
    }
  }
  if (triggerPos < 0 || items.length === 0) {
    closeMentionMenu();
    return;
  }
  state.mentionOpen = true;
  state.mentionRange = { start: triggerPos, end: pos };
  state.mentionItems = items;
  if (state.mentionIdx >= items.length) state.mentionIdx = 0;
  renderMentionMenu();
}

function applyMentionChoice(choice) {
  const ta = currentInput();
  if (!ta || !state.mentionRange) return;
  const { start, end } = state.mentionRange;
  const insert = typeof choice === 'string' ? `@${choice} ` : choice.insert;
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
  const editor = $('draftBody');
  editor.addEventListener('focusin', e => {
    if (e.target.matches('textarea')) activePart = e.target;
  });
  editor.addEventListener('input', () => {
    autoGrowInput();
    syncSendState();
    updateMentionAutocomplete();
    saveRoomDraft(state.currentRoom);
  });
  editor.addEventListener('click', updateMentionAutocomplete);
  editor.addEventListener('focusout', () => setTimeout(closeMentionMenu, 140));
  editor.addEventListener('keydown', (e) => {
    const ta = e.target;
    if (!ta.matches('textarea') || ta.readOnly || e.isComposing || e.keyCode === 229) return;
    if (ta.selectionStart === ta.selectionEnd) {
      const back = (e.key === 'Backspace' || e.key === 'ArrowLeft') && ta.selectionStart === 0;
      const forward = (e.key === 'Delete' || e.key === 'ArrowRight') && ta.selectionEnd === ta.value.length;
      const neighbor = back ? ta.previousElementSibling : forward ? ta.nextElementSibling : null;
      if (neighbor?.dataset.photo) {
        e.preventDefault();
        if (e.key === 'Backspace' || e.key === 'Delete') {
          removeUpload(Number(neighbor.dataset.photo));
        } else {
          const field = back ? neighbor.previousElementSibling : neighbor.nextElementSibling;
          const offset = back ? field.value.length : 0;
          field.focus();
          field.setSelectionRange(offset, offset);
        }
        return;
      }
    }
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
        applyMentionChoice(state.mentionItems[state.mentionIdx]);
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
  editor.addEventListener('paste', (e) => {
    const files = Array.from(e.clipboardData?.items || []).filter(i => i.kind === 'file').map(i => i.getAsFile()).filter(Boolean);
    if (files.length > 0) {
      e.preventDefault();
      uploadFiles(files);
    }
  });

  $('mentionMenu').addEventListener('mousedown', (e) => {
    const btn = e.target.closest('[data-mention-idx]');
    if (!btn) return;
    e.preventDefault();
    const item = state.mentionItems[Number(btn.dataset.mentionIdx)];
    if (item) applyMentionChoice(item);
  });

  $('sendBtn').addEventListener('click', sendMessage);
  $('attachBtn').addEventListener('click', () => $('filePicker').click());
  $('filePicker').addEventListener('change', (e) => {
    uploadFiles(e.target.files);
    e.target.value = '';
  });

  $('composerWrap').addEventListener('click', (e) => {
    const rem = e.target.closest('[data-remove-upload]');
    if (rem) return removeUpload(Number(rem.dataset.removeUpload));
    const ret = e.target.closest('[data-retry-upload]');
    if (ret) {
      const item = state.pendingFiles.find(f => f.tempId === Number(ret.dataset.retryUpload));
      if (item) performUpload(item);
    }
  });

  $('clearResolveBtn').addEventListener('click', () => {
    if (state.sending) return;
    state.resolving = null;
    saveRoomDraft(state.currentRoom);
    renderResolvingBar();
    $('msgInput').focus();
  });

  $('askToggleBtn')?.addEventListener('click', () => {
    if (state.sending) return;
    state.resolving = null;
    renderResolvingBar();
    state.composerKind = state.composerKind === 'ask_human' ? 'chat' : 'ask_human';
    syncComposerMode();
    saveRoomDraft(state.currentRoom);
    $('msgInput').focus();
  });
}
