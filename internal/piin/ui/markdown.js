import { english } from './language.js';
// Pure formatting, SVG icon helper, and XSS-safe Markdown rendering.
// Escapes HTML BEFORE any Markdown pass and placeholders links/code spans so
// italic/mention passes never corrupt URLs (fixes D6) and only http(s) links are allowed.

const AVATAR_GRADIENTS = [
  'linear-gradient(135deg, #C45229, #963414)',
  'linear-gradient(135deg, #3270B8, #1E4D88)',
  'linear-gradient(135deg, #2E855B, #1D6140)',
  'linear-gradient(135deg, #7A54CC, #5635A0)',
  'linear-gradient(135deg, #B3771B, #84520B)',
  'linear-gradient(135deg, #257D7E, #16595A)',
  'linear-gradient(135deg, #BE3A4B, #8E2331)',
  'linear-gradient(135deg, #5259BD, #373D91)'
];

export function esc(str) {
  return String(str ?? '')
    .replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;')
    .replace(/"/g, '&quot;').replace(/'/g, '&#39;');
}

export function icon(id, cls = '') {
  return `<svg class="i ${cls}" aria-hidden="true"><use href="#i-${id}"/></svg>`;
}

const CSS_COLOR_PREFIX_RE = /(?:color|background|border|fill|stroke|outline)(?:-[a-z]+)?\s*:\s*$/i;
const EXTERNAL_REF_PREFIX_RE = /(?:^|[^a-zA-Z0-9])(?:PR|Issue|Issues|MR|Bug|RFC|pull|commit)\s+$/i;

export function isCssColorPrefix(before) {
  return CSS_COLOR_PREFIX_RE.test(String(before || ''));
}

export function isExternalRefPrefix(before) {
  return EXTERNAL_REF_PREFIX_RE.test(String(before || ''));
}

export function isInsideOpenFence(text) {
  const lines = String(text || '').replace(/\r\n/g, '\n').split('\n');
  let fence = null;
  let fenceDepth = 0;
  for (let idx = 0; idx < lines.length - 1; idx++) {
    const { depth, rest } = parseQuotePrefix(lines[idx]);
    if (fence) {
      if (depth < fenceDepth) {
        fence = null;
      } else {
        if (depth === fenceDepth && isFenceClose(rest, fence)) fence = null;
        continue;
      }
    }
    const opened = matchFenceOpen(rest);
    if (opened) {
      fence = opened;
      fenceDepth = depth;
    }
  }
  if (!fence) return false;
  return parseQuotePrefix(lines[lines.length - 1]).depth >= fenceDepth;
}

function parseQuotePrefix(line) {
  let depth = 0;
  let rest = line;
  while (true) {
    const m = rest.match(/^ {0,3}>\s?/);
    if (!m) break;
    depth++;
    rest = rest.slice(m[0].length);
  }
  return { depth, rest };
}

function stripFencedBlocksForPreview(src) {
  const lines = src.split('\n');
  const out = [];
  for (let i = 0; i < lines.length; i++) {
    const { depth, rest } = parseQuotePrefix(lines[i]);
    const fence = matchFenceOpen(rest);
    if (fence) {
      out.push(' [code] ');
      i++;
      while (i < lines.length) {
        const cur = parseQuotePrefix(lines[i]);
        if (cur.depth < depth) {
          i--;
          break;
        }
        if (cur.depth === depth && isFenceClose(cur.rest, fence)) break;
        i++;
      }
      continue;
    }
    out.push(rest);
  }
  return out.join('\n');
}

const attachmentImage = /^!\[([^\]\r\n]*)\]\(attachment:([1-9]\d*)\)$/;

export function stripMd(s) {
  const codeSpans = [];
  const stash = (inner) => {
    const i = codeSpans.length;
    codeSpans.push(inner);
    return `\u0000IC${i}\u0000`;
  };
  const clean = String(s || '').replace(/\u0000|\u0001/g, '').replace(/\r\n/g, '\n');
  // Strip fenced code blocks using the exact same fence matcher as renderMarkdown().
  const withoutFences = stripFencedBlocksForPreview(clean);
  // Replace inline code spans using CommonMark matching backtick-run lengths.
  let out = '';
  for (let i = 0; i < withoutFences.length; ) {
    if (withoutFences[i] === '`') {
      let n = 0;
      while (i + n < withoutFences.length && withoutFences[i + n] === '`') n++;
      const close = findClosingTicks(withoutFences, i + n, n);
      if (close !== -1) {
        let inner = withoutFences.slice(i + n, close);
        if (inner.length >= 2 && inner.startsWith(' ') && inner.endsWith(' ') && /[^ ]/.test(inner)) {
          inner = inner.slice(1, -1);
        }
        out += stash(inner.trim());
        i = close + n;
        continue;
      }
      out += '`'.repeat(n);
      i += n;
      continue;
    }
    out += withoutFences[i++];
  }
  out = out.split('\n').map(line => attachmentImage.test(line.trim())
    ? (english ? '[image]' : '[图片]') : line).join('\n')
    .replace(/\[([^\]]+)\]\(https?:\/\/[^\s)]+\)/g, '$1')
    .replace(/^\s*#{1,6}\s+/gm, '')
    .replace(/^\s*>\s?/gm, '')
    .replace(/\*\*((?:[^*]|\*(?!\*))+?)\*\*/g, '$1')
    .replace(/__([^_]+)__/g, '$1')
    .replace(/~~([^~]+)~~/g, '$1')
    .replace(/(^|[^a-zA-Z0-9/*\\])\*(?!\s|\*|[)\]}>"',.:;），。：；、])([^*]+?)(?<!\s|\*|\/)\*(?![a-zA-Z0-9*])/g, '$1$2')
    .replace(/(^|[^a-zA-Z0-9_\\])_(?!\s|_)([^_]+?)(?<!\s|_)_(?![a-zA-Z0-9_])/g, '$1$2')
    .replace(/\s+/g, ' ')
    .trim();
  return out.replace(/\u0000IC(\d+)\u0000/g, (_, i) => codeSpans[Number(i)]);
}

function avatarTailTokens(name) {
  const raw = String(name || '').trim().toLowerCase();
  const parts = raw.split(/[-_./]+/).filter(Boolean);
  return { raw, parts, tail: parts[parts.length - 1] || raw };
}

export function avatarGlyphId(name, role = '') {
  if (role === 'human') return 'av-human';
  const { raw, parts, tail } = avatarTailTokens(name);
  if (raw === 'owner' || tail === 'owner' || tail === 'human') return 'av-human';
  if (tail.includes('claude') || parts.includes('claude')) return 'av-claude';
  if (tail.includes('codex') || tail === 'gpt' || tail === 'openai' || parts.includes('codex') || parts.includes('gpt')) return 'av-codex';
  if (tail.includes('antigravity') || tail.includes('gemini') || tail === 'agy' || parts.includes('antigravity') || parts.includes('gemini')) return 'av-gemini';
  if (tail.includes('bot') || tail.includes('astrbot') || tail === 'webhook') return 'av-bot';
  return '';
}

export function avatarMonogram(name) {
  const { raw, parts, tail } = avatarTailTokens(name);
  if (parts.length >= 3) {
    return (parts[parts.length - 2][0] + parts[parts.length - 1][0]).toUpperCase();
  }
  if (parts.length === 2) {
    return tail.slice(0, 2).toUpperCase();
  }
  return raw.slice(0, 2).toUpperCase() || '?';
}

export function colorFor(name, role = '') {
  if (role === 'human' || String(name || '').trim().toLowerCase() === 'owner') {
    return 'linear-gradient(135deg, #433D37, #24201C)';
  }
  let h = 2166136261;
  const s = String(name || '');
  for (let i = 0; i < s.length; i++) {
    h ^= s.charCodeAt(i);
    h = Math.imul(h, 16777619);
  }
  return AVATAR_GRADIENTS[(h >>> 0) % AVATAR_GRADIENTS.length];
}

export function renderAvatarInner(name, role = '') {
  const glyph = avatarGlyphId(name, role);
  if (glyph) {
    return `<svg class="av-svg" aria-hidden="true"><use href="#i-${glyph}"/></svg>`;
  }
  return esc(avatarMonogram(name));
}

export function renderAvatarHTML(name, role = '', cls = '') {
  const extra = cls ? ` ${cls}` : '';
  return `<span class="avatar${extra}" style="background:${colorFor(name, role)}" aria-hidden="true">${renderAvatarInner(name, role)}</span>`;
}

export function formatSize(bytes) {
  if (bytes < 1024) return bytes + ' B';
  if (bytes < 1024 * 1024) return (bytes / 1024).toFixed(1) + ' KB';
  return (bytes / (1024 * 1024)).toFixed(1) + ' MB';
}

export function formatTime(iso) {
  if (!iso) return '';
  const d = new Date(iso);
  if (isNaN(d)) return iso;
  return `${String(d.getHours()).padStart(2, '0')}:${String(d.getMinutes()).padStart(2, '0')}`;
}

export function formatFullTime(iso) {
  if (!iso) return '';
  const d = new Date(iso);
  if (isNaN(d)) return iso;
  return d.toLocaleString(english ? 'en' : 'zh-CN', { hour12: false });
}

export function formatLocalTimePreview(iso, showSeconds = false) {
  if (!iso) return null;
  const d = new Date(iso);
  if (isNaN(d)) return null;
  const local = d.toLocaleString(english ? 'en' : 'zh-CN', {
    year: 'numeric', month: '2-digit', day: '2-digit',
    hour: '2-digit', minute: '2-digit',
    ...(showSeconds || d.getUTCSeconds() ? { second: '2-digit' } : {}),
    hourCycle: 'h23'
  });
  const offMin = -d.getTimezoneOffset();
  const abs = Math.abs(offMin);
  const hh = Math.floor(abs / 60);
  const mm = abs % 60;
  const tz = offMin === 0
    ? 'UTC'
    : `UTC${offMin > 0 ? '+' : '-'}${hh}${mm ? ':' + String(mm).padStart(2, '0') : ''}`;
  return { local, tz };
}

export function formatLastSeen(iso) {
  if (!iso) return english ? 'Never online' : '从未上线';
  return elapsed(iso, english ? 'Just now' : '刚刚在线');
}

export function boardTime(iso) {
  if (!iso) return '';
  const age = elapsed(iso, english ? 'just now' : '刚刚');
  return age ? (english ? 'Board updated ' + age : `白板 · ${age}更新`) : '';
}

function elapsed(iso, justNow) {
  const d = new Date(iso);
  if (isNaN(d)) return '';
  const diffSec = Math.floor((Date.now() - d.getTime()) / 1000);
  if (diffSec < 60) return justNow;
  const mins = Math.floor(diffSec / 60);
  if (mins < 60) return english ? `${mins}m ago` : `${mins} 分钟前`;
  const hrs = Math.floor(mins / 60);
  if (hrs < 24) return english ? `${hrs}h ago` : `${hrs} 小时前`;
  const days = Math.floor(hrs / 24);
  if (days < 7) return english ? `${days}d ago` : `${days} 天前`;
  return d.toLocaleDateString(english ? 'en' : 'zh-CN', { year: 'numeric', month: 'short', day: 'numeric' });
}

export function dayKey(iso) {
  const d = new Date(iso);
  if (isNaN(d)) return '';
  return `${d.getFullYear()}-${d.getMonth()}-${d.getDate()}`;
}

export function dayLabel(iso) {
  const d = new Date(iso);
  const now = new Date();
  const t0 = new Date(now.getFullYear(), now.getMonth(), now.getDate()).getTime();
  const d0 = new Date(d.getFullYear(), d.getMonth(), d.getDate()).getTime();
  const diff = Math.round((t0 - d0) / 86400000);
  if (diff === 0) return english ? 'Today' : '今天';
  if (diff === 1) return english ? 'Yesterday' : '昨天';
  if (english) return d.toLocaleDateString("en", { month: "short", day: "numeric" });
  return `${d.getMonth() + 1}月${d.getDate()}日`;
}

export async function copyText(text) {
  try {
    if (navigator.clipboard && window.isSecureContext) {
      await navigator.clipboard.writeText(text);
      return true;
    }
  } catch (_) {}
  const ta = document.createElement('textarea');
  ta.value = text;
  ta.style.position = 'fixed';
  ta.style.opacity = '0';
  document.body.appendChild(ta);
  ta.select();
  const ok = document.execCommand('copy');
  document.body.removeChild(ta);
  return ok;
}

export function setHTMLIfChanged(el, html) {
  if (el && el._lastHTML !== html) {
    el.innerHTML = html;
    el._lastHTML = html;
  }
}

function findClosingTicks(str, start, count) {
  for (let i = start; i < str.length; ) {
    if (str[i] === '\n') return -1;
    if (str[i] === '`') {
      let n = 0;
      while (i + n < str.length && str[i + n] === '`') n++;
      if (n === count) return i;
      i += n;
    } else {
      i++;
    }
  }
  return -1;
}

function splitTableRow(line) {
  let s = line.trim();
  if (s.startsWith('|')) s = s.slice(1);
  if (s.endsWith('|') && !s.endsWith('\\|')) s = s.slice(0, -1);
  // Keep escaped pipes and pipes inside single or multi-backtick code spans in the same cell.
  const cells = [''];
  for (let i = 0; i < s.length; ) {
    if (s[i] === '`') {
      let n = 0;
      while (i + n < s.length && s[i + n] === '`') n++;
      const close = findClosingTicks(s, i + n, n);
      if (close !== -1) {
        cells[cells.length - 1] += s.slice(i, close + n);
        i = close + n;
        continue;
      }
      cells[cells.length - 1] += '`'.repeat(n);
      i += n;
      continue;
    }
    if (s[i] === '\\' && s[i + 1] === '|') {
      cells[cells.length - 1] += '|';
      i += 2;
      continue;
    }
    if (s[i] === '|') {
      cells.push('');
      i++;
      continue;
    }
    cells[cells.length - 1] += s[i++];
  }
  return cells.map(cell => cell.trim());
}

function isTableSep(line) {
  const s = line.trim();
  return /^\|?(\s*:?-{1,}:?\s*\|)+\s*:?-{1,}:?\s*\|?$/.test(s);
}

function matchFenceOpen(line) {
  const m = line.match(/^([ \t]*)(`{3,}|~{3,})([^\n]*)$/);
  if (!m) return null;
  const char = m[2][0];
  const len = m[2].length;
  const info = m[3];
  // CommonMark: backtick fence info strings cannot contain backticks (prevents matching inline ```code```).
  if (char === '`' && info.includes('`')) return null;
  return { indent: m[1].replace(/\t/g, '  ').length, char, len };
}

function isFenceClose(line, fence) {
  const trimmed = line.trim();
  if (trimmed.length < fence.len) return false;
  for (let i = 0; i < trimmed.length; i++) {
    if (trimmed[i] !== fence.char) return false;
  }
  return true;
}

function stripIndent(line, maxSpaces) {
  let removed = 0;
  let i = 0;
  while (i < line.length && removed < maxSpaces) {
    if (line[i] === ' ') { removed++; i++; }
    else if (line[i] === '\t') { removed += 2; i++; }
    else break;
  }
  return line.slice(i);
}

function matchListItem(line) {
  const ul = line.match(/^([ \t]*)[-*+]\s+(.+)$/);
  if (ul) {
    const indent = ul[1].replace(/\t/g, '  ').length;
    const chk = ul[2].match(/^\[([ xX])\]\s+(.+)$/);
    if (chk) {
      return { tag: 'ul', indent, task: true, done: chk[1].toLowerCase() === 'x', body: chk[2], start: 1 };
    }
    return { tag: 'ul', indent, task: false, done: false, body: ul[2], start: 1 };
  }
  const ol = line.match(/^([ \t]*)(\d+)\.\s+(.+)$/);
  if (ol) {
    const indent = ol[1].replace(/\t/g, '  ').length;
    return { tag: 'ol', indent, task: false, done: false, body: ol[3], start: Number(ol[2]) };
  }
  return null;
}

function isHorizontalRule(line) {
  return /^ {0,3}(?:(\*[ \t]*){3,}|(-[ \t]*){3,}|(_[ \t]*){3,})$/.test(line);
}

function renderCodeBlock(code) {
  return `<pre><button type="button" class="code-copy-btn" data-copy-code="1">${icon('copy', 'i-sm')}<span>${english ? 'Copy' : '复制'}</span></button><code>${esc(code)}</code></pre>`;
}

// XSS-proof Markdown renderer: state-machine block parser + CommonMark-faithful inline tokenizer.
// Supports fenced code, h1-h6, hr, multi-line blockquotes, nested lists/checklists, tables, links, @mentions & #id refs.
export function renderMarkdown(raw, opts = null) {
  if (!raw) return '';
  const src = String(raw).replace(/\u0000|\u0001/g, '').replace(/\r\n/g, '\n');
  const lines = src.split('\n');
  const out = [];
  const listStack = []; // { tag, indent, liOpen }
  let paraLines = [];

  const flushPara = () => {
    if (!paraLines.length) return;
    out.push(`<p>${paraLines.map(l => renderInline(l, opts)).join('<br>')}</p>`);
    paraLines = [];
  };
  const closeListsTo = (minDepth = 0) => {
    while (listStack.length > minDepth) {
      const top = listStack.pop();
      if (top.liOpen) out.push('</li>');
      out.push(`</${top.tag}>`);
    }
  };
  const closeAllBlocks = () => {
    flushPara();
    closeListsTo(0);
  };

  for (let idx = 0; idx < lines.length; idx++) {
    const line = lines[idx];

    // 1. Fenced code block (3+ backticks or tildes; works indented inside list items too)
    const fence = matchFenceOpen(line);
    if (fence) {
      flushPara();
      while (listStack.length > 0 && fence.indent <= listStack[listStack.length - 1].indent) {
        const popped = listStack.pop();
        if (popped.liOpen) out.push('</li>');
        out.push(`</${popped.tag}>`);
      }
      const codeLines = [];
      idx++;
      while (idx < lines.length && !isFenceClose(lines[idx], fence)) {
        codeLines.push(fence.indent > 0 ? stripIndent(lines[idx], fence.indent) : lines[idx]);
        idx++;
      }
      out.push(renderCodeBlock(codeLines.join('\n')));
      continue;
    }

    // 2. Standalone inline attachment image
    if (opts?.inlineImage) {
      const marker = line.trim().match(attachmentImage);
      if (marker) {
        closeAllBlocks();
        out.push(opts.inlineImage(Number(marker[2]) - 1, marker[1]) || (english ? '[Image unavailable]' : '【图片不可用】'));
        continue;
      }
    }

    // 3. Blank line (keep loose lists open if next non-blank line continues a list item)
    if (!line.trim()) {
      flushPara();
      if (listStack.length > 0) {
        let next = idx + 1;
        while (next < lines.length && !lines[next].trim()) next++;
        const nextItem = next < lines.length ? matchListItem(lines[next]) : null;
        if (!nextItem) closeListsTo(0);
      }
      continue;
    }

    // 4. ATX Headings (h1-h6)
    const h = line.match(/^ {0,3}(#{1,6})\s+(.+?)(?:\s+#+)?\s*$/);
    if (h) {
      closeAllBlocks();
      out.push(`<h${h[1].length}>${renderInline(h[2], opts)}</h${h[1].length}>`);
      continue;
    }

    // 5. Horizontal rule (checked before list items so --- / * * * never collide)
    if (isHorizontalRule(line)) {
      closeAllBlocks();
      out.push('<hr>');
      continue;
    }

    // 6. GFM Pipe Table
    if (line.includes('|') && idx + 1 < lines.length && isTableSep(lines[idx + 1])) {
      closeAllBlocks();
      const headers = splitTableRow(line);
      idx += 2;
      const bodyRows = [];
      while (idx < lines.length && lines[idx].trim() && lines[idx].includes('|')) {
        bodyRows.push(splitTableRow(lines[idx]));
        idx++;
      }
      idx--;
      out.push(
        `<div class="md-table-wrap" role="region" tabindex="0" aria-label="${english ? 'Scrollable table' : '可横向滚动的表格'}"><table class="md-table"><thead><tr>${headers.map(c => `<th>${renderInline(c, opts)}</th>`).join('')}</tr></thead><tbody>${
          bodyRows.map(r => `<tr>${headers.map((_, ci) => `<td>${renderInline(r[ci] || '', opts)}</td>`).join('')}</tr>`).join('')
        }</tbody></table></div>`
      );
      continue;
    }

    // 7. Continuous multi-line blockquotes (supports nested blocks inside)
    if (/^ {0,3}>\s?/.test(line)) {
      closeAllBlocks();
      const qLines = [];
      while (idx < lines.length && /^ {0,3}>\s?/.test(lines[idx])) {
        qLines.push(lines[idx].replace(/^ {0,3}>\s?/, ''));
        idx++;
      }
      idx--;
      out.push(`<blockquote>${renderMarkdown(qLines.join('\n'), opts)}</blockquote>`);
      continue;
    }

    // 8. Nested unordered/ordered lists & checklists
    const item = matchListItem(line);
    if (item) {
      flushPara();
      while (listStack.length > 0 && item.indent < listStack[listStack.length - 1].indent) {
        const popped = listStack.pop();
        if (popped.liOpen) out.push('</li>');
        out.push(`</${popped.tag}>`);
      }
      const top = listStack[listStack.length - 1];
      if (!top) {
        const startAttr = item.tag === 'ol' && item.start !== 1 ? ` start="${item.start}"` : '';
        out.push(`<${item.tag}${startAttr}>`);
        listStack.push({ tag: item.tag, indent: item.indent, liOpen: false });
      } else if (item.indent > top.indent) {
        if (!top.liOpen) { out.push('<li>'); top.liOpen = true; }
        const startAttr = item.tag === 'ol' && item.start !== 1 ? ` start="${item.start}"` : '';
        out.push(`<${item.tag}${startAttr}>`);
        listStack.push({ tag: item.tag, indent: item.indent, liOpen: false });
      } else if (top.tag !== item.tag) {
        if (top.liOpen) out.push('</li>');
        out.push(`</${top.tag}>`);
        listStack.pop();
        const startAttr = item.tag === 'ol' && item.start !== 1 ? ` start="${item.start}"` : '';
        out.push(`<${item.tag}${startAttr}>`);
        listStack.push({ tag: item.tag, indent: item.indent, liOpen: false });
      } else if (top.liOpen) {
        out.push('</li>');
        top.liOpen = false;
      }
      const cur = listStack[listStack.length - 1];
      if (item.task) {
        out.push(`<li class="md-task${item.done ? ' done' : ''}"><span class="md-chk" aria-hidden="true">${item.done ? '✓' : ''}</span><span>${renderInline(item.body, opts)}</span>`);
      } else {
        out.push(`<li>${renderInline(item.body, opts)}`);
      }
      cur.liOpen = true;
      continue;
    }

    // 9. Plain paragraph line
    closeListsTo(0);
    paraLines.push(line);
  }

  closeAllBlocks();
  return out.join('');
}

function restoreTokens(s, tokens, part = 'html') {
  return s.replace(/\u0001TK(\d+)\u0001/g, (match, i) => tokens[Number(i)][part] ?? match);
}

function trimBalancedUrl(rawUrl) {
  let url = rawUrl;
  let trail = '';
  while (url.length > 0) {
    const last = url[url.length - 1];
    if (/[.,;:!?]/.test(last)) {
      trail = last + trail;
      url = url.slice(0, -1);
      continue;
    }
    if (last === ')' || last === ']') {
      const open = last === ')' ? '(' : '[';
      let opens = 0;
      let closes = 0;
      for (const ch of url) {
        if (ch === open) opens++;
        else if (ch === last) closes++;
      }
      if (closes > opens) {
        trail = last + trail;
        url = url.slice(0, -1);
        continue;
      }
    }
    break;
  }
  return { url, trail };
}

function resolveMentionCandidate(raw, opts) {
  const known = opts?.knownMentions;
  const full = String(raw || '');
  const valid = (s) => s.length >= 1 && s.length <= 64 && /^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$/.test(s);
  // Prefer an exact room-member match before stripping trailing dots (so a member named "all." never becomes "@all").
  if (known && known.size > 0 && valid(full) && known.has(full.toLowerCase())) {
    return { handle: full, norm: full.toLowerCase(), trail: '' };
  }
  let end = full.length;
  while (end > 0 && full[end - 1] === '.') {
    end--;
    const cand = full.slice(0, end);
    if (known && known.size > 0 && valid(cand) && known.has(cand.toLowerCase())) {
      return { handle: cand, norm: cand.toLowerCase(), trail: full.slice(end) };
    }
  }
  const handle = full.slice(0, end);
  if (!valid(handle)) return null;
  const norm = handle.toLowerCase();
  if (!isKnownMention(norm, opts)) return null;
  return { handle, norm, trail: full.slice(end) };
}

function isKnownMention(norm, opts) {
  const known = opts?.knownMentions;
  if (!known || known.size === 0) return true;
  return known.has(norm);
}

function extractMarkdownLinks(text, stash, tokens, opts) {
  let out = '';
  const linkLabelOpts = (opts?.knownMentions || opts?.meName)
    ? { knownMentions: opts.knownMentions, meName: opts.meName }
    : null;
  for (let i = 0; i < text.length; ) {
    if (text[i] === '[') {
      let closeBracket = -1;
      let depth = 0;
      for (let j = i; j < text.length; j++) {
        if (text[j] === '[') depth++;
        else if (text[j] === ']') {
          depth--;
          if (depth === 0) { closeBracket = j; break; }
        }
      }
      if (closeBracket > i + 1 && text[closeBracket + 1] === '(') {
        const urlStart = closeBracket + 2;
        if (/^https?:\/\//i.test(text.slice(urlStart))) {
          let pDepth = 1;
          let endParen = -1;
          for (let j = urlStart; j < text.length; j++) {
            const ch = text[j];
            if (/\s/.test(ch)) break;
            if (ch === '(') pDepth++;
            else if (ch === ')') {
              pDepth--;
              if (pDepth === 0) { endParen = j; break; }
            }
          }
          const rawHref = endParen > urlStart ? restoreTokens(text.slice(urlStart, endParen), tokens, 'source') : '';
          if (rawHref && !/\s/.test(rawHref)) {
            const rawLabel = text.slice(i + 1, closeBracket);
            // A link owns the only action in its label, even for stashed references and timestamps.
            const renderedLabel = restoreTokens(renderInlineNoLinks(esc(rawLabel), linkLabelOpts, null, true), tokens, 'label');
            out += stash(`<a href="${esc(rawHref)}" target="_blank" rel="noopener noreferrer">${renderedLabel}</a>`);
            i = endParen + 1;
            continue;
          }
        }
      }
    }
    out += text[i++];
  }
  return out;
}

function renderInline(text, opts = null) {
  const tokens = [];
  const stash = (html, label = html, source) => {
    const i = tokens.length;
    tokens.push({ html, label, source });
    return `\u0001TK${i}\u0001`;
  };
  const raw = String(text || '').replace(/\u0000|\u0001/g, '');

  // 1. CommonMark inline code spans (supports multi-backtick runs like `` `@handle` ``).
  let s = '';
  for (let i = 0; i < raw.length; ) {
    if (raw[i] === '`') {
      let n = 0;
      while (i + n < raw.length && raw[i + n] === '`') n++;
      const close = findClosingTicks(raw, i + n, n);
      if (close !== -1) {
        let inner = raw.slice(i + n, close);
        if (inner.length >= 2 && inner.startsWith(' ') && inner.endsWith(' ') && /[^ ]/.test(inner)) {
          inner = inner.slice(1, -1);
        }
        // The same span is literal code in a link label and unformatted source in a URL.
        const literal = `<code>${esc(inner)}</code>`;
        const stashCode = (html = literal) => stash(html, literal, raw.slice(i, close + n));
        const trimmed = inner.trim();
        // Single-backtick isolated refs remain navigable / quiet references; double-backtick stays literal code.
        if (n === 1 && opts?.resolveRoomRef && /^[#＃][a-z0-9][a-z0-9._-]{0,31}\/[a-z0-9][a-z0-9._-]{0,63}$/i.test(trimmed)) {
          const roomRef = opts.resolveRoomRef(trimmed.slice(1).toLowerCase());
          if (roomRef) {
            s += stashCode(`<button type="button" class="msg-ref room-ref" data-action="jump-room" data-room="${esc(roomRef.name)}" title="${esc(roomRef.title || '#' + roomRef.name)}">#${esc(roomRef.name)}</button>`);
            i = close + n;
            continue;
          }
        }
        if (n === 1 && opts?.resolveMsgRef && /^[#＃][1-9]\d*$/.test(trimmed)) {
          const id = Number(trimmed.slice(1));
          const ref = Number.isSafeInteger(id) ? opts.resolveMsgRef(id) : null;
          if (ref) {
            const cls = ref.loaded ? 'msg-ref' : 'msg-ref is-older';
            s += stashCode(`<button type="button" class="${cls}" data-action="jump-ref" data-ref-id="${id}">#${id}</button>`);
            i = close + n;
            continue;
          }
        }
        if (n === 1 && /^[@＠][a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$/.test(trimmed)) {
          const norm = trimmed.slice(1).toLowerCase();
          if (isKnownMention(norm, opts)) {
            const hint = english ? 'Reference only. No notification sent.' : '仅引用，不发送提醒';
            s += stashCode(`<span class="mention reference" title="${hint}">@${esc(trimmed.slice(1))}</span>`);
            i = close + n;
            continue;
          }
        }
        if (n === 1) {
          const um = trimmed.match(UTC_TS_EXACT_RE);
          const iso = um && parseUTCTimestamp(um);
          if (iso) {
            s += stashCode(`<time class="md-utc" datetime="${iso}" tabindex="0">${esc(trimmed)}</time>`);
            i = close + n;
            continue;
          }
        }
        s += stashCode();
        i = close + n;
        continue;
      }
      s += '`'.repeat(n);
      i += n;
      continue;
    }
    s += raw[i++];
  }

  // 2. Markdown links [label](https://...) with balanced parentheses support.
  s = extractMarkdownLinks(s, stash, tokens, opts);

  // 3. Bare http(s):// URLs (case-insensitive, Chinese-punctuation, angle-bracket & balanced-parentheses aware).
  s = s.replace(
    /(^|[\s([{"'<：，。；、（「『【《])(https?:\/\/[^\s<>"'\u3000-\u303F\uFF00-\uFFEF\u4E00-\u9FFF]+)/gi,
    (_, pre, rawUrl) => {
      const { url, trail } = trimBalancedUrl(restoreTokens(rawUrl, tokens, 'source'));
      if (!/^https?:\/\/[^/\s]+/i.test(url) || /[\s\u0001]/.test(url)) return pre + rawUrl;
      return pre + stash(`<a href="${esc(url)}" target="_blank" rel="noopener noreferrer">${esc(url)}</a>`) + trail;
    }
  );

  // 4. Escape remaining plain text, then apply safe emphasis, @mentions, #room refs, and #id refs.
  s = renderInlineNoLinks(esc(s), opts, stash, false);
  return restoreTokens(s, tokens);
}

const UTC_TS_BODY = '(\\d{4})-(\\d{2})-(\\d{2})(?:T(\\d{2}):(\\d{2})(?::(\\d{2})(?:\\.(\\d{1,9}))?)?Z| (\\d{2}):(\\d{2})(?::(\\d{2}))? UTC)';
const UTC_TS_RE = new RegExp(`^${UTC_TS_BODY}(?![a-zA-Z0-9_+-])`);
const UTC_TS_EXACT_RE = new RegExp(`^${UTC_TS_BODY}$`);

function parseUTCTimestamp(m) {
  const y = Number(m[1]), mo = Number(m[2]), d = Number(m[3]);
  const h = Number(m[4] ?? m[8]), mi = Number(m[5] ?? m[9]), se = Number(m[6] ?? m[10] ?? 0);
  if (y < 1000 || mo < 1 || mo > 12 || d < 1 || d > 31 || h > 23 || mi > 59 || se > 59) return null;
  const ms = m[7] ? Number((m[7] + '000').slice(0, 3)) : 0;
  const dt = new Date(Date.UTC(y, mo - 1, d, h, mi, se, ms));
  if (dt.getUTCFullYear() !== y || dt.getUTCMonth() !== mo - 1 || dt.getUTCDate() !== d) return null;
  return dt.toISOString();
}

function scanMentionsAndRefs(s, opts, emit, inLinkLabel) {
  const allowMentionAt = (k) => k === 'start' || k === 'sep' || k === 'tag' || k === 'mention' || k === 'msg-ref' || k === 'room-ref' || k === 'slash-after-ref';
  let out = '';
  let plainTail = '';
  let prev = 'start';
  const pushPlain = (str) => {
    out += str;
    plainTail = (plainTail + str).slice(-32);
  };

  for (let i = 0; i < s.length; ) {
    const ch = s[i];

    // Preserve already-emitted HTML tags (<strong>, <em>, <del>, etc.) without breaking boundaries.
    if (ch === '<') {
      const end = s.indexOf('>', i);
      if (end !== -1) {
        out += s.slice(i, end + 1);
        prev = 'tag';
        i = end + 1;
        continue;
      }
    }

    // Preserve stashed token placeholders (\u0001TK0\u0001).
    if (ch === '\u0001') {
      const end = s.indexOf('\u0001', i + 1);
      if (end !== -1) {
        out += s.slice(i, end + 1);
        plainTail = (plainTail + ' ').slice(-32);
        prev = 'sep';
        i = end + 1;
        continue;
      }
    }

    // Preserve HTML entities (&amp;, &lt;, &gt;, &quot;, &#39;); track &amp; so literal &#42; never triggers #42.
    if (ch === '&') {
      const ent = s.slice(i).match(/^&(?:#\d+|#x[0-9a-fA-F]+|[a-zA-Z]+);/);
      if (ent) {
        out += ent[0];
        plainTail = (plainTail + (ent[0] === '&amp;' ? '&' : ' ')).slice(-32);
        prev = ent[0] === '&amp;' ? 'amp' : 'sep';
        i += ent[0].length;
        continue;
      }
    }

    // Backslash escape parity immediately preceding @ / ＠ / # / ＃.
    if (ch === '\\') {
      let k = 0;
      while (i + k < s.length && s[i + k] === '\\') k++;
      const next = s[i + k];
      if (next === '@' || next === '＠' || next === '#' || next === '＃') {
        const keep = '\\'.repeat(Math.floor(k / 2));
        if (keep) pushPlain(keep);
        if (k % 2 === 1) {
          pushPlain(next);
          prev = next === '#' || next === '＃' ? 'hash' : 'word';
          i += k + 1;
          continue;
        }
        prev = 'sep';
        i += k;
        continue;
      }
      pushPlain('\\'.repeat(k));
      prev = 'sep';
      i += k;
      continue;
    }

    // @ / ＠ mention candidate
    if (ch === '@' || ch === '＠') {
      let j = i + 1;
      while (j < s.length && /[a-zA-Z0-9._-]/.test(s[j])) j++;
      const raw = s.slice(i + 1, j);
      const isScopedPkg = raw.length > 0 && s[j] === '/' && j + 1 < s.length && /[a-zA-Z0-9._-]/.test(s[j + 1]);
      if (allowMentionAt(prev) && raw.length > 0 && !isScopedPkg) {
        const parsed = resolveMentionCandidate(raw, opts);
        if (parsed) {
          const meLow = opts?.meName ? String(opts.meName).toLowerCase() : '';
          const isMe = Boolean(meLow && (parsed.norm === meLow || parsed.norm === 'all'));
          out += emit(`<span class="mention${isMe ? ' mention-me' : ''}">@${parsed.handle}</span>`);
          if (parsed.trail) pushPlain(parsed.trail);
          else plainTail = (plainTail + '@' + parsed.handle).slice(-32);
          prev = parsed.trail ? 'sep' : 'mention';
          i = j;
          continue;
        }
      }
      pushPlain(ch + raw);
      prev = raw.length > 0 ? 'word' : 'sep';
      i = j;
      continue;
    }

    // # / ＃ room or message reference candidate (never nested inside <a>)
    if ((ch === '#' || ch === '＃') && !inLinkLabel) {
      // Multiple consecutive hashes (e.g. ##123) stay literal.
      if (s[i + 1] === '#' || s[i + 1] === '＃') {
        let j = i;
        while (j < s.length && (s[j] === '#' || s[j] === '＃')) j++;
        pushPlain(s.slice(i, j));
        prev = 'hash';
        i = j;
        continue;
      }
      if (allowMentionAt(prev)) {
        // 1) Accessible #project/room reference
        if (opts?.resolveRoomRef) {
          const rm = s.slice(i + 1).match(/^([a-z0-9][a-z0-9._-]{0,31}\/[a-z0-9][a-z0-9._-]{0,63})(?![a-zA-Z0-9._/-])/i);
          if (rm) {
            const clean = rm[1].replace(/\.+$/, '');
            const trail = rm[1].slice(clean.length);
            const roomRef = opts.resolveRoomRef(clean.toLowerCase());
            if (roomRef) {
              out += emit(`<button type="button" class="msg-ref room-ref" data-action="jump-room" data-room="${esc(roomRef.name)}" title="${esc(roomRef.title || '#' + roomRef.name)}">#${esc(roomRef.name)}</button>`);
              if (trail) pushPlain(trail);
              else plainTail = (plainTail + '#' + roomRef.name).slice(-32);
              prev = trail ? 'sep' : 'room-ref';
              i += 1 + rm[1].length;
              continue;
            }
          }
        }
        // 2) Same-room #id reference
        if (opts?.resolveMsgRef) {
          let j = i + 1;
          while (j < s.length && /[a-zA-Z0-9_]/.test(s[j])) j++;
          const tok = s.slice(i + 1, j);
          if (/^[1-9][0-9]*$/.test(tok)) {
            const id = Number(tok);
            const isCssColor = isCssColorPrefix(plainTail);
            const isExternalRef = isExternalRefPrefix(plainTail);
            if (Number.isSafeInteger(id) && !isCssColor && !isExternalRef) {
              const ref = opts.resolveMsgRef(id);
              if (ref) {
                const cls = ref.loaded ? 'msg-ref' : 'msg-ref is-older';
                out += emit(`<button type="button" class="${cls}" data-action="jump-ref" data-ref-id="${id}">#${tok}</button>`);
                plainTail = (plainTail + '#' + tok).slice(-32);
                prev = 'msg-ref';
                i = j;
                continue;
              }
            }
          }
          pushPlain(ch + tok);
          prev = tok.length > 0 ? 'word' : 'sep';
          i = j;
          continue;
        }
      }
      pushPlain(ch);
      prev = 'hash';
      i++;
      continue;
    }

    // Explicit ISO-8601 UTC timestamp in prose (preserves exact UTC text for copy/find/search; local time shown on hover/focus/tap)
    if (ch >= '0' && ch <= '9' && !inLinkLabel && (prev === 'start' || prev === 'sep' || prev === 'tag')) {
      const um = s.slice(i).match(UTC_TS_RE);
      if (um) {
        const iso = parseUTCTimestamp(um);
        if (iso) {
          out += emit(`<time class="md-utc" datetime="${iso}" tabindex="0">${um[0]}</time>`);
          plainTail = (plainTail + um[0]).slice(-32);
          prev = 'word';
          i += um[0].length;
          continue;
        }
      }
    }

    if (ch === '/') {
      pushPlain(ch);
      prev = (prev === 'mention' || prev === 'msg-ref' || prev === 'room-ref') ? 'slash-after-ref' : 'slash-after-word';
      i++;
      continue;
    }

    pushPlain(ch);
    if (/[a-zA-Z0-9]/.test(ch)) prev = 'word';
    else if (ch === '.' || ch === '_' || ch === '-') prev = (prev === 'word' || prev === 'ident-punct') ? 'ident-punct' : 'sep';
    else prev = 'sep';
    i++;
  }
  return out;
}

function renderInlineNoLinks(s, opts = null, stash = null, inLinkLabel = false) {
  const emit = stash || (html => html);
  s = s.replace(/\*\*\*(?!\s)([^*]+?)(?<!\s)\*\*\*/g, '<strong><em>$1</em></strong>');
  s = s.replace(/\*\*(?!\s)((?:[^*]|\*(?!\*))+?)(?<!\s)\*\*/g, '<strong>$1</strong>');
  s = s.replace(/(^|[^a-zA-Z0-9_])__(?!\s)((?:[^_]|_(?!_))+?)(?<!\s)__(?![a-zA-Z0-9_])/g, '$1<strong>$2</strong>');
  s = s.replace(/~~(?!\s)((?:[^~]|~(?!~))+?)(?<!\s)~~/g, '<del>$1</del>');
  s = s.replace(/(^|[^a-zA-Z0-9/*\\])\*(?!\s|\*|[)\]}>"',.:;），。：；、])([^*]+?)(?<!\s|\*|\/)\*(?![a-zA-Z0-9*])/g, '$1<em>$2</em>');
  s = s.replace(/(^|[^a-zA-Z0-9_\\])_(?!\s|_)([^_]+?)(?<!\s|_)_(?![a-zA-Z0-9_])/g, '$1<em>$2</em>');
  return scanMentionsAndRefs(s, opts, emit, inLinkLabel);
}
