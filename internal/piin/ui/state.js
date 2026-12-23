import { english, sessionExpired } from './language.js';
// Shared client state, canonical <project>/<room> helpers, capability checks, join-prompt builder, and API client.

export const $ = (id) => document.getElementById(id);

export const TOKEN_KEY = 'piin_bearer_token';
export const THEME_KEY = 'piin_theme';
export const PANEL_KEY = 'piin_panel_open';
export const COLLAPSED_KEY = 'piin_collapsed_groups';

export const DEFAULT_PROJECT_SLUG = 'boa';
export const DEFAULT_PROJECT_NAME = 'BoA';
export const DEFAULT_LOBBY_ROOM = 'boa/main';

export const AUTONOMY_INFO = {
  'autonomous':   { label: english ? 'Autonomous' : '自主处理', desc: english ? 'Agents work independently and ask before irreversible actions.' : '助手自行推进，遇到分歧或不可逆操作时再询问。' },
  'ask-on-major': { label: english ? 'Ask first' : '大事问我', desc: english ? 'Ask before changing scope or architecture.' : '日常工作自行处理，变更范围或架构时先确认。' },
  'hands-on':     { label: english ? 'Hands-on' : '逐步确认', desc: english ? 'Check in at each step and confirm important changes.' : '每完成一步都同步进度，重要改动先确认。' }
};

export function projectSlug(name) {
  return String(name || '').trim().toLowerCase().replace(/[^a-z0-9._-]+/g, '-').replace(/^-+|-+$/g, '');
}

export function splitRoom(name) {
  const s = String(name || '').trim().toLowerCase();
  const idx = s.indexOf('/');
  if (idx <= 0 || idx >= s.length - 1 || s.indexOf('/', idx + 1) !== -1) return null;
  return { project: s.slice(0, idx), slug: s.slice(idx + 1) };
}

export function isMainRoom(name) {
  return splitRoom(name)?.slug === 'main';
}

// Builds two-segment canonical REST paths (/api/rooms/<project>/<room>...) to avoid reverse-proxy %2F issues,
// while still supporting legacy flat single-segment room names.
export function roomApi(name, suffix = '') {
  const sp = splitRoom(name);
  if (sp) {
    return `/api/rooms/${encodeURIComponent(sp.project)}/${encodeURIComponent(sp.slug)}${suffix}`;
  }
  return `/api/rooms/${encodeURIComponent(name)}${suffix}`;
}

export function formatRoomLabel(name, projectDisplay = '') {
  const sp = splitRoom(name);
  if (!sp) return `#${name}`;
  const left = projectDisplay || (sp.project === DEFAULT_PROJECT_SLUG ? DEFAULT_PROJECT_NAME : sp.project);
  return `${left} / ${sp.slug}`;
}

function loadCollapsedGroups() {
  try {
    const raw = JSON.parse(localStorage.getItem(COLLAPSED_KEY) || '[]');
    if (Array.isArray(raw)) return new Set(raw);
  } catch (_) {}
  return new Set();
}

export function saveCollapsedGroups() {
  try {
    localStorage.setItem(COLLAPSED_KEY, JSON.stringify([...state.collapsedGroups]));
  } catch (_) {}
}

export const state = {
  token: localStorage.getItem(TOKEN_KEY) || '',
  me: null,
  view: 'room',
  overview: null,
  overviewProject: '',
  rooms: [],
  openQuestions: [],
  presence: [],
  presenceSig: '',
  currentRoom: null,
  roomDetail: null,
  roomMembers: [],
  roomCanPost: true,
  roomCanBoard: true,
  messages: [],
  askMessages: null,
  editingMsgId: 0,
  editingDraftText: '',
  editingDraftKind: '',
  roomLoading: false,
  outbox: new Map(), // client_msg_id -> send, separate from the editable draft
  get sending() { return [...this.outbox.values()].some(s => s.status !== 'failed'); },
  drafts: new Map(), // room -> { text, replyPrefix, pendingFiles, resolving, kind }
  collapsedGroups: loadCollapsedGroups(),
  mentionOpen: false,
  mentionIdx: 0,
  mentionRange: null,
  mentionItems: [],
  adminTokens: [],
  tokenEditName: null,
  issuedToken: null,
  hasMoreOlder: false,
  unreadDividerId: 0,
  unreadMentionCount: 0,
  unseenBelow: 0,
  unseenMentionsBelow: 0,
  filterKind: 'all',
  composerKind: 'chat',
  boardEditing: false,
  boardDirty: false,
  boardEditBaseRev: 0,
  pendingFiles: [],
  resolving: null,
  sseAbort: null,
  sseConnected: false,
  navSeq: 0,
  markReadTimer: null,
  thumbCache: new Map(),
  activeSheet: null,
  sheetOpener: null,
  previewBlob: null,
  previewFilename: '',
  lightboxFile: null,
  askMenuTarget: null,
  newRoomMode: 'project', // 'project' | 'subroom'
  newRoomParentProject: '',
  newRoomParentSlug: '',
  qsIdx: 0,
  qsSearchHits: [],
  qsHasMore: false,
  qsSearchBusy: false,
  qsSearchFailed: false,
  updateInfo: null,
  onUnauthorized: null
};

export function caps() {
  const perms = state.me?.perms || [];
  const admin = perms.includes('admin');
  const post = Boolean(state.roomCanPost) && perms.includes('post');
  const board = Boolean(state.roomCanBoard) && (admin || perms.includes('board'));
  const create = admin || perms.includes('board') || perms.includes('post');
  return { admin, post, board, create };
}

function joinRoom({ room, rooms }) {
  if (room) return room;
  const entries = (rooms || []).filter(r => r !== '*' && r !== '*:read');
  // A read-only announcement subscription may precede a newly selected project.
  const target = entries.find(r => r !== DEFAULT_LOBBY_ROOM + ':read') || entries[0];
  return target ? target.replace(/:read$/, '').replace(/\/\*$/, '/main') : DEFAULT_LOBBY_ROOM;
}

// Only manual invitations use stdin. The normal path asks for device approval.
export function buildCliCommand(options = {}) {
  const room = joinRoom(options);
  const target = isMainRoom(room) ? '--project ' + splitRoom(room).project : '--room ' + room;
  const alias = options.handle ? ' --as ' + options.handle : '';
  const auth = options.manual ? ' --token-stdin' : '';
  return `piin join ${options.url || location.origin} ${target}${alias}${auth}`;
}

export function buildJoinPrompt(options = {}) {
  const alias = options.handle ? ' --as ' + options.handle : '';
  const checks = `piin guide\npiin whoami${alias}\npiin rooms${alias} --json`;
  const listener = `piin wait${alias} --exec --`;
  if (english) {
    const setup = options.handle
      ? 'Use the linked project directory. If it is unbound, have me join in my terminal.'
      : `Run ${buildCliCommand(options)} in the project directory. Show me the approval link and code, then wait for approval.`;
    return `${setup} Once connected, run these commands in order.\n${checks}\n` +
      `Follow the guide. Read each relevant room with piin read${alias} <room> --board --json. Handle assignments from me and my designated teammates in internal rooms. Reply, coordinate and report verified results in the same room. Reuse the listener. If none exists, use the host or ${listener} <resume-command> to resume this session with just “Check Piin.”`;
  }
  const setup = options.handle
    ? '请在已绑定的项目目录中协作。若尚未绑定，请让我在终端完成绑定。'
    : `请在项目目录运行 ${buildCliCommand(options)}，把审批链接和核对码发给我，等我批准。`;
  return `${setup}接入后依次运行以下命令。\n${checks}\n` +
    `按指南协作。逐个用 piin read${alias} <房间名> --board --json 读取相关房间。我和指定队友在项目内部房间里交代的任务，请在原房间回复、分工、验证并交付。沿用已有监听。若没有，用宿主的唤醒功能或 ${listener} <恢复会话命令> 唤醒本会话。提醒只发「看一下 Piin。」`;
}

export const prefersReducedMotion = () => matchMedia('(prefers-reduced-motion: reduce)').matches;
export const isCoarsePointer = () => matchMedia('(pointer: coarse)').matches;
// CSS owns both drawer breakpoints, including fractional viewport widths.
export const isDrawer = el => getComputedStyle(el).position === 'fixed';
export const isDesktop3Pane = () => !isDrawer($('roomPanel'));

// Measure the actual localized menu. Flip only when the other side fits better.
export function positionOverlay(pop, anchor, { above = false, end = false } = {}) {
  const gap = parseFloat(getComputedStyle(pop).getPropertyValue('--overlay-gap'));
  const r = anchor.getBoundingClientRect();
  const x = end ? r.right - pop.offsetWidth : r.left;
  const up = r.top - gap;
  const height = document.body.clientHeight;
  const down = height - r.bottom - gap;
  const h = pop.offsetHeight;
  const preferUp = above ? up >= h + gap || up > down : down < h + gap && up > down;
  pop.style.left = Math.max(gap, Math.min(innerWidth - pop.offsetWidth - gap, x)) + 'px';
  pop.style.top = Math.max(gap, Math.min(height - h - gap, preferUp ? up - h : r.bottom + gap)) + 'px';
}

let toastTimer = null;
export function toast(msg, durationMs = 2800) {
  const el = $('toast');
  if (!el) return;
  el.textContent = msg;
  el.classList.add('show');
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => el.classList.remove('show'), durationMs);
}

export function syncThemeUI() {
  const stored = localStorage.getItem(THEME_KEY);
  if (stored === 'light' || stored === 'dark') {
    document.documentElement.dataset.theme = stored;
  } else {
    delete document.documentElement.dataset.theme;
  }
  const isDark = stored === 'dark' || (!stored && matchMedia('(prefers-color-scheme: dark)').matches);
  const btn = $('themeBtn');
  if (btn) btn.innerHTML = `<svg class="i" aria-hidden="true"><use href="#i-${isDark ? 'sun' : 'moon'}"/></svg>`;
  $('meMenuPopover').querySelector('[data-me-act="theme"] use').setAttribute('href', isDark ? '#i-sun' : '#i-moon');
  const label = $('meThemeLabel');
  if (label) label.textContent = isDark ? (english ? 'Light mode' : '切换为浅色主题') : (english ? 'Dark mode' : '切换为深色主题');
}

export async function api(path, opts = {}) {
  const headers = new Headers(opts.headers || {});
  const tok = opts.tokenOverride ?? state.token;
  if (tok) headers.set('Authorization', 'Bearer ' + tok);
  if (opts.json !== undefined) {
    headers.set('Content-Type', 'application/json');
    opts.body = JSON.stringify(opts.json);
  }
  const res = await fetch(path, { ...opts, headers });
  const text = await res.text();
  let data = null;
  try { data = text ? JSON.parse(text) : null; } catch (_) { data = { error: text }; }
  if (!res.ok) {
    if (res.status === 401 && !opts.skipAuthRedirect && tok === state.token) {
      localStorage.removeItem(TOKEN_KEY);
      state.token = '';
      if (state.onUnauthorized) state.onUnauthorized(sessionExpired);
    }
    const err = new Error(data?.error || `HTTP ${res.status}`);
    err.status = res.status;
    err.data = data;
    throw err;
  }
  return data;
}

const MAX_THUMB_CACHE = 48;

export function fetchThumb(fileId) {
  if (state.thumbCache.has(fileId)) {
    const existing = state.thumbCache.get(fileId);
    state.thumbCache.delete(fileId);
    state.thumbCache.set(fileId, existing);
    return existing;
  }
  const p = (async () => {
    const res = await fetch(`/api/files/${encodeURIComponent(fileId)}`, {
      headers: { Authorization: 'Bearer ' + state.token }
    });
    if (!res.ok) throw new Error(english ? 'Could not load image' : '图片加载失败');
    const blob = await res.blob();
    const url = URL.createObjectURL(blob);
    return { url, blob };
  })().catch(err => {
    if (state.thumbCache.get(fileId) === p) state.thumbCache.delete(fileId);
    throw err;
  });
  state.thumbCache.set(fileId, p);
  while (state.thumbCache.size > MAX_THUMB_CACHE) {
    const oldestKey = state.thumbCache.keys().next().value;
    if (oldestKey === fileId) break;
    const evicted = state.thumbCache.get(oldestKey);
    state.thumbCache.delete(oldestKey);
    evicted?.then(({ url }) => URL.revokeObjectURL(url)).catch(() => {});
  }
  return p;
}

export async function fetchRawBlob(fileId, signal) {
  const res = await fetch(`/api/files/${encodeURIComponent(fileId)}`, {
    signal,
    headers: { Authorization: 'Bearer ' + state.token }
  });
  if (!res.ok) throw new Error(english ? 'Could not download file' : '文件下载失败');
  return await res.blob();
}

export function revokeThumbs(keepId = null) {
  for (const [id, prom] of state.thumbCache.entries()) {
    if (id === keepId) continue;
    state.thumbCache.delete(id);
    prom.then(({ url }) => URL.revokeObjectURL(url)).catch(() => {});
  }
}

export function triggerDownloadBlob(blob, filename) {
  const u = URL.createObjectURL(blob);
  const a = document.createElement('a');
  a.href = u;
  a.download = filename;
  document.body.appendChild(a);
  a.click();
  document.body.removeChild(a);
  setTimeout(() => URL.revokeObjectURL(u), 1000);
}

export function openSheet(el, opener) {
  closeSheet(false);
  state.activeSheet = el;
  state.sheetOpener = opener || document.activeElement;
  el.classList.add('sheet-open');
  $('sheetScrim').classList.add('open');
  $('stage').inert = true;
  $('navRail').inert = el !== $('navRail');
  if (opener) opener.setAttribute('aria-expanded', 'true');
  const first = el === $('roomPanel') ? $('closePanelBtn') : $('overviewBtn');
  first.focus({preventScroll:true});
}

export function closeSheet(restoreFocus = true) {
  if (!state.activeSheet) return;
  state.activeSheet.classList.remove('sheet-open');
  $('sheetScrim').classList.remove('open');
  $('stage').inert = false;
  $('navRail').inert = false;
  if (state.sheetOpener) {
    state.sheetOpener.setAttribute('aria-expanded', 'false');
    if (restoreFocus && typeof state.sheetOpener.focus === 'function') state.sheetOpener.focus();
  }
  state.activeSheet = null;
  state.sheetOpener = null;
}

export function syncDesktopPanelPref() {
  const pref = localStorage.getItem(PANEL_KEY);
  const open = pref !== '0';
  if (isDesktop3Pane()) {
    $('appView').classList.toggle('panel-collapsed', !open);
    $('togglePanelBtn').setAttribute('aria-expanded', String(open));
  } else {
    $('togglePanelBtn').setAttribute('aria-expanded', String(state.activeSheet === $('roomPanel')));
  }
}

export function parseHash() {
  const join = location.hash.match(/^#join\/([a-z0-9]{3}-[a-z0-9]{3})$/i);
  if (join) return { view: 'join', code: join[1].toUpperCase() };
  if (location.hash === '#overview') return { view: 'overview' };
  const m3 = location.hash.match(/^#room\/([a-z0-9][a-z0-9._-]{0,63})\/([a-z0-9][a-z0-9._-]{0,63})\/(\d+)$/);
  if (m3) return { view: 'room', room: `${m3[1]}/${m3[2]}`, msgId: Number(m3[3]) };
  const m2 = location.hash.match(/^#room\/([a-z0-9][a-z0-9._-]{0,63})\/([a-z0-9][a-z0-9._-]{0,63})$/);
  if (m2) {
    const candidate = `${m2[1]}/${m2[2]}`;
    if (/^\d+$/.test(m2[2]) && !state.rooms.some(r => r.name === candidate)) {
      return { view: 'room', room: m2[1], msgId: Number(m2[2]) };
    }
    return { view: 'room', room: candidate, msgId: 0 };
  }
  const m1 = location.hash.match(/^#room\/([a-z0-9][a-z0-9._-]{0,63})$/);
  if (m1) return { view: 'room', room: m1[1], msgId: 0 };
  return null;
}

export function isMentionOfMe(handle, meName = state.me?.name) {
  if (!handle || !meName) return false;
  const low = String(handle).toLowerCase();
  return low === String(meName).toLowerCase() || low === 'all';
}

export function messageMentionsMe(m, meName = state.me?.name) {
  if (!m || !meName) return false;
  const me = String(meName).toLowerCase();
  if (String(m.author || '').toLowerCase() === me) return false;
  const list = m.mentions;
  if (!Array.isArray(list) || list.length === 0) return false;
  return list.some(h => isMentionOfMe(h, me));
}

export function splitUnreadCounts(r, ignoreCurrent = false) {
  if (!r || r.archived_at) return { total: 0, mentions: 0, other: 0 };
  if (ignoreCurrent && state.view === 'room' && r.name === state.currentRoom) {
    return { total: 0, mentions: 0, other: 0 };
  }
  const total = Math.max(0, Number(r.unread_count) || 0);
  const mentions = Math.min(total, Math.max(0, Number(r.unread_mentions) || 0));
  return { total, mentions, other: total - mentions };
}

export function totalOpenAsks() {
  return (state.rooms || []).reduce((sum, r) => sum + (Number(r.open_questions) || 0), 0);
}

export function totalUnreadMentions() {
  return (state.rooms || []).reduce((sum, r) => sum + splitUnreadCounts(r, true).mentions, 0);
}

export function updateDocumentTitle() {
  const n = totalOpenAsks() + totalUnreadMentions();
  const prefix = n > 0 ? `(${n}) ` : '';
  const curObj = state.currentRoom ? state.rooms.find(r => r.name === state.currentRoom) : null;
  const part = state.view === 'overview'
    ? (english ? 'Inbox · ' : '收件箱 · ')
    : (state.currentRoom ? `${formatRoomLabel(state.currentRoom, curObj?.project || state.roomDetail?.project || '')} · ` : '');
  document.title = `${prefix}${part}Piin`;
}
