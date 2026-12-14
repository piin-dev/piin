// Pure formatting, SVG icon helper, and XSS-safe Markdown rendering.
// Escapes HTML BEFORE any Markdown pass and placeholders links/code spans so
// italic/mention passes never corrupt URLs (fixes D6) and only http(s) links are allowed.

const AVATAR_COLORS = ['#A8431F', '#2A62A3', '#2A7550', '#7048C2', '#8A5A12', '#22696A', '#B02A2A', '#4547B0'];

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

export function colorFor(name) {
  let h = 0;
  for (let i = 0; i < name.length; i++) h = (h * 31 + name.charCodeAt(i)) >>> 0;
  return AVATAR_COLORS[h % AVATAR_COLORS.length];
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
  return d.toLocaleString('zh-CN', { hour12: false });
}

export function formatLastSeen(iso) {
  if (!iso) return '从未上线';
  const d = new Date(iso);
  if (isNaN(d)) return '';
  const diffSec = Math.floor((Date.now() - d.getTime()) / 1000);
  if (diffSec < 60) return '刚刚在线';
  const mins = Math.floor(diffSec / 60);
  if (mins < 60) return `${mins} 分钟前`;
  const hrs = Math.floor(mins / 60);
  if (hrs < 24) return `${hrs} 小时前`;
  const days = Math.floor(hrs / 24);
  if (days < 7) return `${days} 天前`;
  return `${d.getMonth() + 1}/${d.getDate()} ${String(d.getHours()).padStart(2, '0')}:${String(d.getMinutes()).padStart(2, '0')}`;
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
  if (diff === 0) return '今天';
  if (diff === 1) return '昨天';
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
  return s.split('|').map(c => c.trim());
}

function isTableSep(line) {
  const s = line.trim();
  return /^\|?(\s*:?-{2,}:?\s*\|)+\s*:?-{2,}:?\s*\|?$/.test(s);
}

// XSS-proof Markdown renderer: supports fenced code, h1-h4, blockquotes, lists/checklists, tables, links & @mentions.
export function renderMarkdown(raw) {
  if (!raw) return '';
  const blocks = [];
  let src = String(raw).replace(/\r\n/g, '\n');

  src = src.replace(/```([a-zA-Z0-9_-]*)\n([\s\S]*?)```/g, (_, _lang, code) => {
    const idx = blocks.length;
    blocks.push(`<pre><button type="button" class="code-copy-btn" data-copy-code="1">${icon('copy', 'i-sm')}<span>复制</span></button><code>${esc(code.replace(/\n$/, ''))}</code></pre>`);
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
    const h = line.match(/^(#{1,4})\s+(.+)$/);
    if (h) { closeList(); out.push(`<h${h[1].length}>${renderInline(h[2])}</h${h[1].length}>`); continue; }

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
        `<div class="md-table-wrap"><table class="md-table"><thead><tr>${headers.map(c => `<th>${renderInline(c)}</th>`).join('')}</tr></thead><tbody>${
          bodyRows.map(r => `<tr>${headers.map((_, ci) => `<td>${renderInline(r[ci] || '')}</td>`).join('')}</tr>`).join('')
        }</tbody></table></div>`
      );
      continue;
    }

    const bq = line.match(/^>\s?(.*)$/);
    if (bq) { closeList(); out.push(`<blockquote>${renderInline(bq[1])}</blockquote>`); continue; }

    const ul = line.match(/^\s*[-*]\s+(.+)$/);
    if (ul) {
      if (inList !== 'ul') { closeList(); out.push('<ul>'); inList = 'ul'; }
      const chk = ul[1].match(/^\[([ xX])\]\s+(.+)$/);
      if (chk) {
        const done = chk[1].toLowerCase() === 'x';
        out.push(`<li class="md-task${done ? ' done' : ''}"><span class="md-chk" aria-hidden="true">${done ? '✓' : ''}</span><span>${renderInline(chk[2])}</span></li>`);
      } else {
        out.push(`<li>${renderInline(ul[1])}</li>`);
      }
      continue;
    }

    const ol = line.match(/^\s*\d+\.\s+(.+)$/);
    if (ol) { if (inList !== 'ol') { closeList(); out.push('<ol>'); inList = 'ol'; } out.push(`<li>${renderInline(ol[1])}</li>`); continue; }

    if (!line.trim()) { closeList(); continue; }
    closeList();
    out.push(`<p>${renderInline(line)}</p>`);
  }
  closeList();
  return out.join('').replace(/\u0000CODE(\d+)\u0000/g, (_, idx) => blocks[Number(idx)]);
}

function renderInline(text) {
  const tokens = [];
  const stash = (html) => {
    const i = tokens.length;
    tokens.push(html);
    return `\u0001TK${i}\u0001`;
  };
  let s = esc(text);
  // 1. Inline code spans first
  s = s.replace(/`([^`]+)`/g, (_, c) => stash(`<code>${c}</code>`));
  // 2. Markdown links [label](https://...) stashed BEFORE em/mention passes so href is never corrupted (D6)
  s = s.replace(/\[([^\]]+)\]\((https?:\/\/[^\s)]+)\)/g, (_, label, href) =>
    stash(`<a href="${href}" target="_blank" rel="noopener noreferrer">${renderInlineNoLinks(label)}</a>`)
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
  s = renderInlineNoLinks(s);
  return s.replace(/\u0001TK(\d+)\u0001/g, (_, i) => tokens[Number(i)]);
}

function renderInlineNoLinks(s) {
  s = s.replace(/\*\*([^*]+)\*\*/g, '<strong>$1</strong>');
  s = s.replace(/\*([^*]+)\*/g, '<em>$1</em>');
  s = s.replace(/~~([^~]+)~~/g, '<del>$1</del>');
  s = s.replace(/(^|[^a-zA-Z0-9._-])@([a-z0-9][a-z0-9._-]{0,31})/g, '$1<span class="mention">@$2</span>');
  return s;
}
