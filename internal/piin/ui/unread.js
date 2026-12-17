// Only the active room owns view state. The server owns the shared read position.
import { $, state, messageMentionsMe } from './state.js';
import { english } from './language.js';

const pending = new Set();
const viewed = new Set();
const jumpLabel = english ? 'Jump to mention' : '跳到未读提及';
let cursor = null;
let visitedTail = 0;
let hooks;

function firstPending() {
  let first = 0;
  for (const id of pending) if (!first || id < first) first = id;
  return first;
}

function updateJump() {
  $('mentionJump').hidden = !pending.size || state.view !== 'room' || !!state.roomDetail?.archived_at;
}

export function resetUnread() {
  seen.disconnect();
  pending.clear();
  viewed.clear();
  cursor = null;
  visitedTail = 0;
  state.unreadDividerId = state.unreadMentionCount = 0;
  $('mentionJump').disabled = false;
  $('mentionJumpLabel').textContent = jumpLabel;
  updateJump();
}

export function acknowledgeRead(id) {
  cursor = Math.max(cursor || 0, id);
  for (const ids of [pending, viewed]) {
    for (const value of ids) if (value <= cursor) ids.delete(value);
  }
  updateJump();
}

export function isFreshMention(id) {
  return pending.has(id);
}

// A cached tail can be shown immediately. Wait for the server cursor before
// acknowledging it. Only the first target outside the loaded page is needed.
export function syncUnread(data) {
  acknowledgeRead(data.cursor || 0);
  pending.clear();
  if (!data.room?.archived_at) {
    const first = data.first_unread_mention_id;
    if (first > cursor && first < state.messages[0]?.id && !viewed.has(first)) pending.add(first);
    addUnreadMentions(state.messages);
  }
  if (!data.replace) observeMentions();
}

export function setUnreadBoundary(count, data) {
  if (data) syncUnread(data);
  for (let i = state.messages.length - 1; i >= 0; i--) {
    const m = state.messages[i];
    if (data ? m.id <= cursor : count <= 0) break;
    if (m.author === state.me?.name) continue;
    count--;
    state.unreadDividerId = m.id;
    if (!data && messageMentionsMe(m)) pending.add(m.id);
  }
  state.unreadMentionCount = pending.size;
  updateJump();
}

export function addUnreadMentions(messages) {
  for (const m of messages) {
    if (m.id > cursor && messageMentionsMe(m) && !viewed.has(m.id)) pending.add(m.id);
  }
  updateJump();
}

export function addOlderMentions(messages) {
  for (const m of messages) {
    if (m.id > cursor && m.author !== state.me?.name) {
      state.unreadDividerId = m.id;
      break;
    }
  }
  addUnreadMentions(messages);
  state.unreadMentionCount = pending.size;
}

export function removeUnreadMention(id) {
  viewed.delete(id);
  if (pending.delete(id)) {
    updateJump();
    hooks.scheduleMarkRead();
  }
}

// Never move the shared cursor past an offscreen mention. Once a jump has
// revealed it, we can acknowledge up to the tail the reader actually visited.
export function readTarget(lastId, atBottom) {
  if (cursor === null) return null;
  if (atBottom) visitedTail = Math.max(visitedTail, lastId);
  const barrier = firstPending() || Infinity;
  let through = visitedTail < barrier ? visitedTail : 0;
  for (const id of viewed) if (id < barrier) through = Math.max(through, id);
  if (!through && lastId) return null;
  return Math.min(lastId, through);
}

const seen = new IntersectionObserver(entries => {
  if (document.hidden || state.filterKind !== 'all' || $('stage').inert || document.querySelector('dialog[open]')) return;
  let changed = false;
  for (const {target, isIntersecting, intersectionRect} of entries) {
    if (!target.isConnected) { seen.unobserve(target); continue; }
    if (!isIntersecting || !intersectionRect.height) continue;
    seen.unobserve(target);
    const id = Number(target.dataset.msgId);
    if (!pending.delete(id)) continue;
    viewed.add(id);
    target.classList.replace('new-mention', 'seen-mention');
    changed = true;
  }
  if (changed) {
    updateJump();
    hooks.scheduleMarkRead();
  }
}, { root: $('timeline'), rootMargin: '-8px 0px', threshold: [0, 0.01] });

export function watchMention(row, previous) {
  if (previous) seen.unobserve(previous);
  const fresh = pending.has(Number(row.dataset.msgId));
  row.classList.toggle('new-mention', fresh);
  if (fresh) seen.observe(row);
}

export function observeMentions() {
  seen.disconnect();
  for (const row of $('timelineCol').querySelectorAll('.mentions-me')) watchMention(row);
  updateJump();
}

export function initUnread(h) {
  hooks = h;
  const button = $('mentionJump');
  const label = $('mentionJumpLabel');
  document.addEventListener('visibilitychange', observeMentions);
  document.addEventListener('close', observeMentions, true);
  button.addEventListener('click', async () => {
    const id = firstPending();
    if (!id || button.disabled) return;
    const seq = state.navSeq;
    button.disabled = true;
    label.textContent = english ? 'Finding mention…' : '正在定位…';
    try {
      const found = await hooks.jumpToMessage(state.currentRoom, id, true);
      if (seq !== state.navSeq) return;
      if (!found) {
        await hooks.catchUpOpenRoom();
      } else if (!state.unseenBelow && !hooks.isNearBottom()) {
        $('newMsgPillText').textContent = english ? 'Back to latest' : '回到最新';
        $('newMsgPill').hidden = false;
      }
    } finally {
      if (seq === state.navSeq) {
        button.disabled = false;
        label.textContent = jumpLabel;
      }
    }
  });
}
