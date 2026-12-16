// Only confirmed messages enter the timeline, unread counters and read cursor.
// Keep sends ordered within a room. A slow room never blocks another one.
import { $, state, api, roomApi, caps, toast } from './state.js';
import { english } from './language.js';
import { esc, icon, setHTMLIfChanged } from './markdown.js';
import { rememberSend, forgetSend } from './drafts.js';
import { applyIncomingMessageDelta, invalidate, updateMessageInStore } from './store.js';
import { ingestLiveMessage, patchMessageNode } from './timeline.js';
import { confirmDialog } from './dialogs.js';

function messageBody({ text: first, pendingFiles: ready }) {
  if (!first.trim() && !ready.some(f => f.after?.trim())) return '';
  const parts = [first];
  ready.forEach((item, i) => {
    if (item.after === undefined) return;
    if (item.meta.is_image) parts.push(`![image](attachment:${i+1})`);
    parts.push(item.after);
  });
  return parts.join('\n').trim();
}

function deliveryHint(hint) {
  let label = hint;
  if (!english) {
    const handles = hint.match(/@[a-z0-9._-]+/gi)?.join('、') || '';
    if (hint.startsWith('no @mention')) label = '已发送。未指定接收人，也没有默认接话助手。';
    if (hint.startsWith('unknown or non-member')) label = '以下成员不在这个房间，未收到通知：' + handles;
    if (hint.startsWith('lead_agent')) label = '默认接话助手当前无法接收，请直接 @ 在线成员。';
  }
  toast(label, 4800);
}

function pendingRow(send) {
  const { draft, status, error } = send;
  const failed = status === 'failed';
  const disabled = !caps().post || state.roomDetail?.archived_at ? 'disabled' : '';
  const preview = [draft.text, ...draft.pendingFiles.flatMap(f => [f.name, f.after])].filter(Boolean).join(' · ');
  const label = failed ? (english ? 'Unconfirmed' : '未确认')
    : status === 'queued' ? (english ? 'Queued' : '等待发送') : (english ? 'Sending…' : '发送中…');
  return `<div class="outgoing" data-send-id="${esc(send.id)}" data-status="${status}">
    <div class="outgoing-body"><span class="outgoing-status">${label}</span>
      <span dir="auto">${esc(preview)}</span>${error ? `<div class="outgoing-error">${esc(error)}</div>` : ''}
    </div>
    ${failed ? `<button type="button" class="btn btn-sm" data-send-action="retry" ${disabled}>${english ? 'Retry' : '重试'}</button>
      <button type="button" class="btn btn-sm" data-send-action="edit" ${disabled}>${english ? 'Edit' : '编辑'}</button>
      <button type="button" class="icon-btn" data-send-action="discard" aria-label="${english ? 'Discard' : '丢弃'}">${icon('x','i-sm')}</button>` : ''}
  </div>`;
}

export function renderOutbox() {
  const sends = [...state.outbox.values()].filter(s => s.room === state.currentRoom);
  setHTMLIfChanged($('outbox'), sends.map(pendingRow).join(''));
}

function changed(room) {
  if (room === state.currentRoom) renderOutbox();
  invalidate('nav');
}

export function queueMessage(room, draft) {
  rememberSend(room, draft);
  pump(room);
}

// SSE, an HTTP receipt or a read after a reload can win this race.
export function confirmSend(msg) {
  const send = state.outbox.get(msg?.client_msg_id);
  if (!send || msg.room !== send.room || msg.author !== state.me?.name) return;
  forgetSend(send);
  changed(send.room);
  pump(send.room);
}

function pump(room) {
  let next;
  for (const send of state.outbox.values()) {
    if (send.room !== room) continue;
    if (send.status === 'sending') return changed(room);
    if (send.status === 'queued') next ??= send;
  }
  if (next) transmit(next);
}

async function transmit(send) {
  const { room, id, draft, resolvesId } = send;
  const account = state.me;
  send.status = 'sending';
  send.error = '';
  changed(room);
  const payload = {
    client_msg_id: id, body: messageBody(draft), kind: draft.kind,
    file_ids: draft.pendingFiles.map(f => f.meta.id), resolves_id: resolvesId
  };
  let msg;
  try {
    msg = await api(roomApi(room, '/messages'), {
      method: 'POST', json: payload, signal: AbortSignal.timeout(30000)
    });
    if (!msg?.id || msg.room !== room || msg.author !== account.name || (msg.client_msg_id && msg.client_msg_id !== id)) {
      throw new Error(english ? 'Invalid receipt' : '回执异常');
    }
  } catch (err) {
    if (state.outbox.get(id) !== send) return;
    send.status = 'failed';
    send.error = err.status ? err.message : (english ? 'Check your connection and retry.' : '请检查网络后重试。');
    changed(room);
    pump(room);
    return;
  }
  if (account !== state.me) return;
  if (msg.delivery_hint) deliveryHint(msg.delivery_hint);
  // A late HTTP response must never resurrect an edited or deleted SSE message.
  if (state.outbox.get(id) !== send) return;
  confirmSend({ ...msg, client_msg_id: id });
  applyIncomingMessageDelta(msg);
  if (state.currentRoom === room) ingestLiveMessage(msg, true);
  if (resolvesId) {
    const orig = state.openQuestions.find(q => q.id === resolvesId);
    if (orig && !orig.resolved_at) {
      const updated = { ...orig, resolved_by: account.name, resolved_at: new Date().toISOString() };
      updateMessageInStore(updated);
      if (state.currentRoom === room) patchMessageNode(updated);
    }
  }
}

export function initOutbox(editDraft) {
  $('outbox').addEventListener('click', async e => {
    const button = e.target.closest('[data-send-action]');
    if (!button) return;
    const send = state.outbox.get(button.closest('[data-send-id]').dataset.sendId);
    if (!send || send.status !== 'failed' || send.room !== state.currentRoom) return;
    const { room } = send;
    const action = button.dataset.sendAction;
    if (action === 'discard') {
      if (!await confirmDialog({
        title: english ? 'Discard this copy?' : '丢弃这条本地记录？',
        body: english ? 'This leaves any delivered message in the room.' : '如果消息已经送达，房间里的消息会保留。',
        confirmText: english ? 'Discard' : '丢弃', danger: true
      }) || state.outbox.get(send.id) !== send) return;
    } else if (!caps().post || state.roomDetail?.archived_at) {
      return;
    } else if (action === 'retry') {
      send.status = 'queued';
      send.error = '';
      return pump(room);
    } else if (!editDraft(send)) {
      return;
    }
    forgetSend(send);
    changed(room);
  });
}
