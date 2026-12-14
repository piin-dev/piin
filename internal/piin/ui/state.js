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
  'autonomous':   { label: '内部消化', desc: 'Agent 可自行讨论并落地决策，仅在真正僵局或不可逆副作用时升级。' },
  'ask-on-major': { label: '重大问我', desc: '日常方案内部消化；重大架构取舍或范围变更时升级确认。' },
  'hands-on':     { label: '随时同步', desc: '适合高敏感或外部输入房间，每个节点保持同步，不擅自拍板。' }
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
  decisionMessages: null,
  editingMsgId: 0,
  editingDraftText: '',
  editingDraftKind: '',
  roomLoading: false,
  sending: false,
  drafts: new Map(), // room -> { text, pendingFiles, resolvesID, resolvesMeta, kind }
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
  unseenBelow: 0,
  filterKind: 'all',
  composerKind: 'chat',
  boardEditing: false,
  boardDirty: false,
  boardEditBaseRev: 0,
  pendingFiles: [],
  resolvesID: 0,
  resolvesMeta: null,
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
  qsSearchBusy: false,
  qsDecisionsOnly: false,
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

function inferProjectArg(room, rooms) {
  if (room) {
    const sp = splitRoom(room);
    if (sp && sp.slug === 'main') return `--project ${sp.project}`;
    return `--room ${room}`;
  }
  if (Array.isArray(rooms)) {
    for (const entry of rooms) {
      if (entry.endsWith(':read') || entry === '*') continue;
      if (entry.endsWith('/*')) return `--project ${entry.slice(0, -2)}`;
      if (!entry.includes('*')) {
        const sp = splitRoom(entry);
        return sp && sp.slug === 'main' ? `--project ${sp.project}` : `--room ${entry}`;
      }
    }
  }
  return '';
}

export function buildCliCommand({ url, token, room, handle, rooms } = {}) {
  const srv = url || location.origin;
  const tok = token || '<YOUR_AGENT_TOKEN>';
  const target = inferProjectArg(room, rooms);
  const targetFlag = target ? ` ${target}` : '';
  const asFlag = handle ? ` --as ${handle}` : '';
  return `piin join ${srv} --token ${tok}${targetFlag}${asFlag}\npiin read\npiin wait`;
}

export function buildJoinPrompt({ url, token, room, handle, rooms } = {}) {
  const srv = url || location.origin;
  const tok = token || '<YOUR_AGENT_TOKEN>';
  const target = inferProjectArg(room || (rooms ? '' : (state.currentRoom || '')), rooms);
  const targetFlag = target ? ` ${target}` : '';
  const asFlag = handle ? ` --as ${handle}` : '';
  return `请将当前项目接入 Piin 协作房（如未安装 piin CLI，先按 https://piin.dev/llms.txt 安装最新版并运行 \`piin skill\` 安装协作技能）：\n` +
    `1. 运行 \`piin join ${srv} --token ${tok}${targetFlag}${asFlag}\`（凭据自动保存在项目外 ~/.piin/profiles.json）\n` +
    `2. 运行 \`piin read\` 查看白板与未读消息，然后运行 \`piin wait\` 蹲守新消息（默认智能 @ 唤醒，回复后记得重新挂起 wait）。`;
}

export const prefersReducedMotion = () => matchMedia('(prefers-reduced-motion: reduce)').matches;
export const isCoarsePointer = () => matchMedia('(pointer: coarse)').matches;
export const isDesktop3Pane = () => window.innerWidth >= 1080;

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
  const label = $('meThemeLabel');
  if (label) label.textContent = isDark ? '切换为浅色主题' : '切换为深色主题';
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
    if (res.status === 401 && !opts.skipAuthRedirect) {
      localStorage.removeItem(TOKEN_KEY);
      state.token = '';
      if (state.onUnauthorized) state.onUnauthorized('会话已失效，请重新输入 Token。');
    }
    const err = new Error(data?.error || `HTTP ${res.status}`);
    err.status = res.status;
    err.data = data;
    throw err;
  }
  return data;
}

export function fetchThumb(fileId) {
  if (state.thumbCache.has(fileId)) return state.thumbCache.get(fileId);
  const p = (async () => {
    const res = await fetch(`/api/files/${encodeURIComponent(fileId)}`, {
      headers: { Authorization: 'Bearer ' + state.token }
    });
    if (!res.ok) throw new Error('图片加载失败');
    const blob = await res.blob();
    const url = URL.createObjectURL(blob);
    return { url, blob };
  })().catch(err => {
    state.thumbCache.delete(fileId);
    throw err;
  });
  state.thumbCache.set(fileId, p);
  return p;
}

export async function fetchRawBlob(fileId) {
  const res = await fetch(`/api/files/${encodeURIComponent(fileId)}`, {
    headers: { Authorization: 'Bearer ' + state.token }
  });
  if (!res.ok) throw new Error('文件下载失败');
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
  if (opener) opener.setAttribute('aria-expanded', 'true');
  const first = el.querySelector('button, input, textarea, [href], summary');
  if (first) first.focus();
}

export function closeSheet(restoreFocus = true) {
  if (!state.activeSheet) return;
  state.activeSheet.classList.remove('sheet-open');
  $('sheetScrim').classList.remove('open');
  $('stage').inert = false;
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

export function totalOpenAsks() {
  return (state.rooms || []).reduce((sum, r) => sum + (Number(r.open_questions) || 0), 0);
}

export function updateDocumentTitle() {
  const n = totalOpenAsks();
  const prefix = n > 0 ? `(${n}) ` : '';
  const curObj = state.currentRoom ? state.rooms.find(r => r.name === state.currentRoom) : null;
  const part = state.view === 'overview'
    ? '收件箱 · '
    : (state.currentRoom ? `${formatRoomLabel(state.currentRoom, curObj?.project || state.roomDetail?.project || '')} · ` : '');
  document.title = `${prefix}${part}Piin`;
}
