// Pure formatting, SVG icon helper, and XSS-safe Markdown rendering.

const AVATAR_COLORS = ['#A8431F', '#2A62A3', '#2A7550', '#7048C2', '#8A5A12', '#22696A', '#B02A2A', '#4547B0'];

export function esc(str) {
  return String(str ?? '')
    .replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;')
    .replace(/"/g, '&quot;').replace(/'/g, '&#39;');
}

export function icon(id, cls = '') {
  return `<svg class="i ${cls}" aria-hidden="true"><use href="#i-${id}"/></svg>`;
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
  if (el._lastHTML !== html) {
    el.innerHTML = html;
    el._lastHTML = html;
  }
}

// XSS-proof Markdown renderer: escapes HTML first and only permits http(s) links.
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

  for (const line of lines) {
    if (/^\u0000CODE(\d+)\u0000$/.test(line.trim())) {
      closeList();
      out.push(line.trim());
      continue;
    }
    const h = line.match(/^(#{1,3})\s+(.+)$/);
    if (h) { closeList(); out.push(`<h${h[1].length}>${renderInline(h[2])}</h${h[1].length}>`); continue; }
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
  const codeSpans = [];
  let s = esc(text);
  s = s.replace(/`([^`]+)`/g, (_, c) => {
    const i = codeSpans.length;
    codeSpans.push(`<code>${c}</code>`);
    return `\u0001IC${i}\u0001`;
  });
  s = s.replace(/\[([^\]]+)\]\((https?:\/\/[^\s)]+)\)/g, '<a href="$2" target="_blank" rel="noopener noreferrer">$1</a>');
  s = s.replace(/\*\*([^*]+)\*\*/g, '<strong>$1</strong>');
  s = s.replace(/\*([^*]+)\*/g, '<em>$1</em>');
  s = s.replace(/~~([^~]+)~~/g, '<del>$1</del>');
  s = s.replace(/(^|[^a-zA-Z0-9._-])@([a-z0-9][a-z0-9._-]{0,31})/g, '$1<span class="mention">@$2</span>');
  return s.replace(/\u0001IC(\d+)\u0001/g, (_, i) => codeSpans[Number(i)]);
}
