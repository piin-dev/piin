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

export function stripMd(s) {
  const codeSpans = [];
  const stash = (inner) => {
    const i = codeSpans.length;
    codeSpans.push(inner);
    return `\u0000IC${i}\u0000`;
  };
  const out = String(s || '')
    .replace(/!\[image\]\(attachment:\d+\)/g, english ? '[image]' : '[图片]')
    .replace(/```[\s\S]*?```/g, ' [code] ')
    .replace(/(``+)([\s\S]*?)\1/g, (_, _ticks, code) => stash(code.trim()))
    .replace(/`([^`]+)`/g, (_, code) => stash(code))
    .replace(/\[([^\]]+)\]\(https?:\/\/[^\s)]+\)/g, '$1')
    .replace(/^\s*#{1,6}\s+/gm, '')
    .replace(/^\s*>\s?/gm, '')
    .replace(/\*\*([^*]+)\*\*/g, '$1')
    .replace(/__([^_]+)__/g, '$1')
    .replace(/~~([^~]+)~~/g, '$1')
    .replace(/(^|[^a-zA-Z0-9])\*([^*\s][^*]*?)\*(?![a-zA-Z0-9])/g, '$1$2')
    .replace(/(^|[^a-zA-Z0-9_])_([^_\s][^_]*?)_(?![a-zA-Z0-9_])/g, '$1$2')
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

function splitTableRow(line) {
  let s = line.trim();
  if (s.startsWith('|')) s = s.slice(1);
  if (s.endsWith('|')) s = s.slice(0, -1);
  // An escaped pipe or a pipe inside a code span belongs to the cell.
  const cells = [''];
  for (const [part] of s.matchAll(/\x60+[^\x60]+\x60+|\\\||[^|\\\x60]+|./gu)) {
    if (part === '|') cells.push('');
    else cells[cells.length - 1] += part === '\\|' ? '|' : part;
  }
  return cells.map(cell => cell.trim());
}

function isTableSep(line) {
  const s = line.trim();
  return /^\|?(\s*:?-{2,}:?\s*\|)+\s*:?-{2,}:?\s*\|?$/.test(s);
}

// XSS-proof Markdown renderer: supports fenced code, h1-h4, blockquotes, lists/checklists, tables, links, @mentions & #id refs.
export function renderMarkdown(raw, opts = null) {
  if (!raw) return '';
  const blocks = [];
  let src = String(raw).replace(/\r\n/g, '\n');

  src = src.replace(/```([a-zA-Z0-9_-]*)\n([\s\S]*?)```/g, (_, _lang, code) => {
    const idx = blocks.length;
    blocks.push(`<pre><button type="button" class="code-copy-btn" data-copy-code="1">${icon('copy', 'i-sm')}<span>${english ? 'Copy' : '复制'}</span></button><code>${esc(code.replace(/\n$/, ''))}</code></pre>`);
    return `\u0000CODE${idx}\u0000`;
  });

  const lines = src.split('\n');
  const out = [];
  let inList = null;
  const closeList = () => { if (inList) { out.push(`</${inList}>`); inList = null; } };

  for (let idx = 0; idx < lines.length; idx++) {
    const line = lines[idx];
    if (/^\u0000CODE(\d+)\u0000$/.test(line.trim())) {
      closeList();
      out.push(line.trim());
      continue;
    }
    if (opts?.inlineImage) {
      const marker = line.trim().match(/^!\[image\]\(attachment:([1-9]\d*)\)$/);
      if (marker) {
        closeList();
        out.push(opts.inlineImage(Number(marker[1]) - 1) || (english ? '[Image unavailable]' : '【图片不可用】'));
        continue;
      }
    }
    const h = line.match(/^(#{1,4})\s+(.+)$/);
    if (h) { closeList(); out.push(`<h${h[1].length}>${renderInline(h[2], opts)}</h${h[1].length}>`); continue; }

    // Markdown pipe table
    if (line.includes('|') && idx + 1 < lines.length && isTableSep(lines[idx + 1])) {
      closeList();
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

    const bq = line.match(/^>\s?(.*)$/);
    if (bq) { closeList(); out.push(`<blockquote>${renderInline(bq[1], opts)}</blockquote>`); continue; }

    const ul = line.match(/^\s*[-*]\s+(.+)$/);
    if (ul) {
      if (inList !== 'ul') { closeList(); out.push('<ul>'); inList = 'ul'; }
      const chk = ul[1].match(/^\[([ xX])\]\s+(.+)$/);
      if (chk) {
        const done = chk[1].toLowerCase() === 'x';
        out.push(`<li class="md-task${done ? ' done' : ''}"><span class="md-chk" aria-hidden="true">${done ? '✓' : ''}</span><span>${renderInline(chk[2], opts)}</span></li>`);
      } else {
        out.push(`<li>${renderInline(ul[1], opts)}</li>`);
      }
      continue;
    }

    const ol = line.match(/^\s*\d+\.\s+(.+)$/);
    if (ol) { if (inList !== 'ol') { closeList(); out.push('<ol>'); inList = 'ol'; } out.push(`<li>${renderInline(ol[1], opts)}</li>`); continue; }

    if (!line.trim()) { closeList(); continue; }
    closeList();
    out.push(`<p>${renderInline(line, opts)}</p>`);
  }
  closeList();
  return out.join('').replace(/\u0000CODE(\d+)\u0000/g, (_, idx) => blocks[Number(idx)]);
}

function renderInline(text, opts = null) {
  const tokens = [];
  const stash = (html) => {
    const i = tokens.length;
    tokens.push(html);
    return `\u0001TK${i}\u0001`;
  };
  let s = esc(text);
  // 1. Inline code spans first
  s = s.replace(/(`+)([^`]+?)\1/g, (_, ticks, c) => {
    // An isolated reference in inline code is navigable, never a notification.
    if (opts?.resolveMsgRef && /^#[1-9]\d*$/.test(c.trim())) {
      const rendered = renderInlineNoLinks(c.trim(), opts);
      if (rendered !== c.trim()) return stash(rendered);
    }
    if (/^@[a-z0-9][a-z0-9._-]{0,63}$/.test(c.trim())) {
      const hint = english ? 'Reference only. No notification sent.' : '仅引用，不发送提醒';
      return stash(`<span class="mention reference" title="${hint}">${c.trim()}</span>`);
    }
    return stash(`<code>${c}</code>`);
  });
  // 2. Markdown links [label](https://...) stashed BEFORE em/mention passes so href is never corrupted (D6)
  s = s.replace(/\[([^\]]+)\]\((https?:\/\/[^\s)]+)\)/g, (_, label, href) =>
    stash(`<a href="${href}" target="_blank" rel="noopener noreferrer">${renderInlineNoLinks(label, null)}</a>`)
  );
  // 3. Bare http(s) URLs stashed BEFORE em/mention passes (trim trailing sentence punctuation)
  s = s.replace(/(^|[\s(])(https?:\/\/[^\s<>"')]+)/g, (_, pre, rawUrl) => {
    let url = rawUrl;
    let trail = '';
    while (/[.,;:!?]$/.test(url)) {
      trail = url.slice(-1) + trail;
      url = url.slice(0, -1);
    }
    return pre + stash(`<a href="${url}" target="_blank" rel="noopener noreferrer">${url}</a>`) + trail;
  });
  s = renderInlineNoLinks(s, opts);
  return s.replace(/\u0001TK(\d+)\u0001/g, (_, i) => tokens[Number(i)]);
}

function renderInlineNoLinks(s, opts = null) {
  s = s.replace(/\*\*([^*]+)\*\*/g, '<strong>$1</strong>');
  s = s.replace(/\*([^*]+)\*/g, '<em>$1</em>');
  s = s.replace(/~~([^~]+)~~/g, '<del>$1</del>');
  s = s.replace(/(^|[^a-zA-Z0-9._-])@([a-z0-9][a-z0-9._-]{0,63})(?![a-zA-Z0-9._-])/g, '$1<span class="mention">@$2</span>');
  if (opts?.resolveMsgRef) {
    s = s.replace(/(^|[^a-zA-Z0-9_/&])#([1-9][0-9]*)(?![a-zA-Z0-9_])/g, (full, pre, numStr) => {
      const id = Number(numStr);
      if (!Number.isSafeInteger(id)) return full;
      const ref = opts.resolveMsgRef(id);
      if (!ref) return full;
      const cls = ref.loaded ? 'msg-ref' : 'msg-ref is-older';
      return `${pre}<button type="button" class="${cls}" data-action="jump-ref" data-ref-id="${id}">#${numStr}</button>`;
    });
  }
  return s;
}
