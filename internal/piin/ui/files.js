import { $, state, roomApi, api, fetchRawBlob, fetchThumb, triggerDownloadBlob } from './state.js';
import { esc, icon, formatSize, formatTime } from './markdown.js';
import { english } from './language.js';
import { bundleFiles } from './archive.js';
import { canPreviewText, openLightbox, openTextPreview } from './dialogs.js';

export function initFilePicker() {
  const dlg = $('filesDlg');
  const list = $('fileChoices');
  const save = $('saveFilesBtn');
  const all = $('selectAllFiles');
  const older = $('olderFilesBtn');
  const status = $('fileProgress');
  const files = new Map();
  let room, before, controller, loadingOlder;
  const visible = new IntersectionObserver(entries => {
    for (const {target, isIntersecting} of entries) {
      if (!isIntersecting || !target.isConnected) continue;
      visible.unobserve(target);
      fetchThumb(target.dataset.preview).then(({url}) => {
        if (!target.isConnected) return;
        const box = target.closest('[data-img-state]');
        const done = () => { if (target.isConnected && box) box.dataset.imgState = 'loaded'; };
        const fail = () => { if (target.isConnected && box) box.dataset.imgState = 'error'; };
        target.addEventListener('load', done, { once: true });
        target.addEventListener('error', fail, { once: true });
        target.src = url;
        if (target.complete && target.naturalWidth > 0) done();
      }).catch(() => {
        const box = target.closest('[data-img-state]');
        if (box) box.dataset.imgState = 'error';
      });
    }
  }, {root: list});

  function collect(messages, initialId) {
    for (const m of messages) {
      const rows = [];
      for (const file of m.attachments || []) {
        if (file.expired || files.has(file.id)) continue;
        files.set(file.id, file);
        const id = esc(file.id);
        const preview = file.is_image || canPreviewText(file);
        rows.push(`<div class="file-choice">
          <label>
            <input type="checkbox" value="${id}" ${m.id === initialId ? 'checked' : ''}>
            ${file.is_image ? `<span class="file-thumb-box" data-img-state="loading"><img class="file-thumb" data-preview="${id}" alt="">${icon('image')}</span>` : icon('file')}
            <span>${esc(file.filename)}<small>${formatSize(file.size_bytes)}</small></span>
          </label>
          ${preview ? `<button type="button" class="btn btn-sm btn-ghost" data-view="${id}" aria-label="${english ? 'Preview' : '预览'} ${esc(file.filename)}">${english ? 'Preview' : '预览'}</button>` : ''}
        </div>`);
      }
      if (!rows.length) continue;
      list.insertAdjacentHTML('beforeend', `<section class="file-group" data-message="${m.id}">
        <label class="file-group-head"><input type="checkbox" data-group>
          <strong>${esc(m.author)}</strong><span>#${m.id}</span>
          <time>${formatTime(m.created_at)}</time>
        </label>
        ${rows.join('')}
      </section>`);
      list.lastElementChild.querySelectorAll('img').forEach(img => visible.observe(img));
    }
  }

  const selected = () => [...list.querySelectorAll('.file-choice input:checked')].map(i => files.get(i.value));

  function refresh() {
    const items = selected();
    const n = items.length;
    all.checked = n > 0 && n === files.size;
    all.indeterminate = n > 0 && n < files.size;
    all.disabled = !files.size;
    for (const group of list.children) {
      const box = group.querySelector('[data-group]');
      const count = group.querySelectorAll('.file-choice input:checked').length;
      box.checked = count === group.querySelectorAll('.file-choice').length;
      box.indeterminate = count > 0 && !box.checked;
    }
    save.disabled = loadingOlder || !n;
    const total = items.reduce((sum,f) => sum + f.size_bytes,0);
    save.textContent = (english ? 'Download' : '下载') + (n > 1 ? ' ZIP' : '') + (n ? ' · ' + formatSize(total) : '');
    status.textContent = files.size
      ? (english ? `${n} of ${files.size} selected` : `已选 ${n} / ${files.size} 个`)
      : (english ? 'No files in these messages.' : '这些消息中没有可下载的附件。');
  }

  function open(initialId) {
    if (!state.currentRoom || state.roomLoading || dlg.open) return;
    room = state.currentRoom;
    loadingOlder = false;
    controller = new AbortController();
    files.clear();
    list.inert = false;
    list.replaceChildren();
    const messages = [...state.messages].reverse();
    const first = messages.find(m => m.id === initialId) || state.askMessages?.find(m => m.id === initialId);
    if (first) collect([first], initialId);
    collect(messages);
    before = state.messages[0]?.id;
    older.hidden = !state.hasMoreOlder || !before;
    older.disabled = false;
    refresh();
    dlg.showModal();
    list.scrollTop = 0;
  }
  $('filesBtn').onclick = () => open();
  dlg.addEventListener('close', () => {
    controller?.abort();
    visible.disconnect();
    files.clear();
    list.replaceChildren();
  });
  older.onclick = async () => {
    const { signal } = controller;
    loadingOlder = true;
    older.disabled = true;
    save.disabled = true;
    try {
      const data = await api(roomApi(room, '/messages') + '?before_id=' + before + '&limit=100&advance=false');
      if (signal.aborted) return;
      collect([...(data.messages || [])].reverse());
      before = data.messages?.[0]?.id;
      older.hidden = !before || !data.has_more;
      refresh();
    } catch (error) {
      if (!signal.aborted) status.textContent = error.message;
    } finally {
      if (!signal.aborted) {
        loadingOlder = older.disabled = false;
        save.disabled = !selected().length;
      }
    }
  };
  all.onchange = () => {
    for (const box of list.querySelectorAll('input')) box.checked = all.checked;
    refresh();
  };
  list.onchange = e => {
    if (e.target.hasAttribute('data-group')) {
      const group = e.target.closest('.file-group');
      for (const box of group.querySelectorAll('.file-choice input')) box.checked = e.target.checked;
    }
    refresh();
  };
  list.onclick = e => {
    const btn = e.target.closest('[data-view]');
    if (!btn) return;
    const file = files.get(btn.dataset.view);
    if (file.is_image) {
      openLightbox(file.id, file.filename, {
        images: [...files.values()].filter(f => f.is_image),
        checkbox: id => list.querySelector(`.file-choice input[value="${CSS.escape(id)}"]`),
        signal: controller.signal
      });
    } else {
      openTextPreview(file.id, file.filename, controller.signal);
    }
  };
  save.onclick = async () => {
    const items = selected();
    if (!items.length) return;
    const {signal} = controller;
    const name = room.replace('/', '-') + '.zip';
    let progress = 0;
    const load = file => {
      status.textContent = (english ? 'Preparing ' : '正在准备 ') + (++progress) + ' / ' + items.length;
      return fetchRawBlob(file.id, signal);
    };
    save.disabled = older.disabled = all.disabled = list.inert = true;
    try {
      const blob = items.length === 1 ? await load(items[0]) : await bundleFiles(items, load, signal);
      if (signal.aborted) return;
      triggerDownloadBlob(blob, items.length === 1 ? items[0].filename : name);
      dlg.close();
    } catch (err) {
      if (signal.aborted) return;
      refresh();
      status.textContent = err.message === 'ZIP32'
        ? (english ? 'Too large for one ZIP. Download in smaller groups.' : '单个 ZIP 容量过大，请分批下载。')
        : (english ? 'Download failed. Check the selection and retry.' : '下载失败，请检查所选文件后重试。');
    } finally {
      if (!signal.aborted) older.disabled = list.inert = false;
    }
  };
  return open;
}
