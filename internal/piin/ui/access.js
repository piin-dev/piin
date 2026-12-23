import { english } from './language.js';
import { $, state, splitRoom, DEFAULT_PROJECT_SLUG, DEFAULT_LOBBY_ROOM } from './state.js';
import { esc, icon, renderAvatarHTML } from './markdown.js';
import { activeProjects } from './nav.js';

const text = (zh, en) => english ? en : zh;
const readOnly = text('只读', 'Read only');
const none = text('未授权', 'No access');
const all = text('所有项目', 'All projects');
const projectName = p => p.label.toLowerCase() === p.slug ? p.label : `${p.label} (${p.slug})`;
const pattern = rule => rule.replace(/:read$/, '');
// Legacy globs remain editable as text. Avoid predicting their full scope here.
const customGlob = rule => {
  const scope = pattern(rule);
  return scope.includes('*') && scope !== '*' && !/^[^*/]+\/\*$/.test(scope);
};

export function roomRules() {
  return [...new Set($('tokRoomsInput').value.split(/[,，\n]/).map(s => s.trim().toLowerCase()).filter(Boolean))];
}

// Change only the chosen grant. Other rules (including advanced globs) retain their order.
function setRule(rules, scope, mode) {
  const index = rules.findIndex(r => pattern(r) === scope);
  const next = rules.filter(r => pattern(r) !== scope);
  if (mode) next.splice(index < 0 ? next.length : index, 0, scope + (mode === 'read' ? ':read' : ''));
  return next;
}

function direct(rules, scope) {
  return rules.includes(scope) ? 'write' : rules.includes(scope + ':read') ? 'read' : '';
}

// The visual editor covers workspace, project and exact-room grants.
// A read-only grant cannot reduce another matching grant.
function inherited(rules, scope) {
  if (scope === '*') return '';
  const global = direct(rules, '*');
  const project = scope.endsWith('/*') ? '' : direct(rules, scope.split('/')[0] + '/*');
  return global === 'write' || project === 'write' ? 'write' : global || project;
}

function baseLabel(perms) {
  const post = perms.includes('post'), board = perms.includes('board');
  if (post && board) return text('协作', 'Collaborate');
  if (post) return text('可发消息', 'Can post');
  if (board) return text('可改白板', 'Edit board');
  return readOnly;
}

export function basePermissions() {
  const mode = $('tokAccessSelect').value;
  if (mode === 'collab') return ['read','post','board'];
  if (mode === 'read') return ['read'];
  return [...document.querySelectorAll('input[name="tokPerm"]:checked')].map(cb => cb.value);
}

export function projectChoices() {
  const filter = $('memberProjectFilter');
  const last = filter.value;
  const projects = activeProjects();
  filter.replaceChildren(new Option(text('全部项目', 'All projects'), ''),
    ...projects.map(p => new Option(projectName(p), p.slug)));
  if (projects.some(p => p.slug === last)) filter.value = last;
}

export function startAccess(existing) {
  const current = state.rooms.find(r => r.name === state.currentRoom && !r.archived_at);
  const slug = $('memberProjectFilter').value || splitRoom(current?.name)?.project;
  const defaults = slug ? [slug + '/*'] : [];
  if (slug && slug !== DEFAULT_PROJECT_SLUG && state.rooms.some(r => r.name === DEFAULT_LOBBY_ROOM && !r.archived_at)) {
    defaults.push(DEFAULT_LOBBY_ROOM + ':read');
  }
  $('tokRoomsInput').value = (existing ? existing.rooms : defaults).join(', ');
  $('accessSearch').value = '';
  $('accessAdvanced').open = !!existing?.rooms.some(customGlob);
  $('accessList').replaceChildren();
  renderAccess();
}

function renderAccess() {
  const rules = roomRules();
  const query = $('accessSearch').value.trim().toLowerCase();
  const list = $('accessList');
  const advanced = rules.some(customGlob);
  const expanded = new Set([...list.querySelectorAll('[aria-expanded="true"]')].map(b => b.dataset.project));
  const permissions = basePermissions();
  const label = baseLabel(permissions);
  const projects = activeProjects();
  const visible = new Set(['*']);
  let count = 0, total = 0;
  const control = (scope, title, partial = false) => {
    const own = direct(rules, scope), parent = inherited(rules, scope);
    const covered = parent === 'write';
    const fallback = parent ? text('继承', 'Inherit')
      : scope === '*' ? text('按项目设置', 'By project') : partial ? text('按房间设置', 'By room')
      : advanced ? text('未单独设置', 'No rule') : none;
    const choice = (mode, name, disabled = false) =>
      `<option value="${mode}"${mode === own ? ' selected' : ''}${disabled && mode !== own ? ' disabled' : ''}>${name}</option>`;
    return `<select class="input scope-level" aria-label="${esc(title)}" data-scope="${esc(scope)}" data-mode="${own}"
      ${covered && !own ? 'disabled' : ''}>
      ${choice('', fallback)}
      ${choice('read', readOnly, !!parent)}
      ${choice('write', label === readOnly ? text('沿用基础', 'Use base') : label, covered)}
    </select>`;
  };
  const rows = projects.map(({slug, label: name, rooms}, i) => {
    const scope = slug + '/*';
    visible.add(scope);
    let selected = 0, explicit = 0;
    for (const room of rooms) {
      visible.add(room);
      if (direct(rules, room)) explicit++;
      if (direct(rules, room) || inherited(rules, room)) selected++;
    }
    total += rooms.length;
    count += selected;
    const match = !query || name.toLowerCase().includes(query) || slug.includes(query);
    const filtered = match ? rooms : rooms.filter(room => room.includes(query));
    if (!filtered.length) return '';
    const open = expanded.has(slug) || (!!query && !match);
    const details = explicit
      ? text(`单独授权 ${explicit} 个房间`, `${explicit} individual grant${explicit > 1 ? 's' : ''}`)
      : text(`${rooms.length} 个房间`, `${rooms.length} room${rooms.length > 1 ? 's' : ''}`);
    const hint = target => {
      const parent = inherited(rules, target);
      if (!parent) return '';
      if (parent === 'read' && direct(rules, target) === 'write') return text('上级只读', 'Inherits read access');
      const access = parent === 'write' ? label : readOnly;
      return text(`实际权限 · ${access}`, `Effective · ${access}`);
    };
    const projectHint = hint(scope) || details;
    return `<div class="scope-project">
      <div class="scope-row">
        <button type="button" class="scope-name" aria-expanded="${open}" aria-controls="scopeRooms${i}" data-project="${esc(slug)}">
          ${icon('chevron','i-sm')}<span>${esc(name)}<small>${slug !== name.toLowerCase() ? esc(slug) + ' · ' : ''}${projectHint}</small></span>
        </button>
        ${control(scope, name + ' (' + scope + ')', explicit > 0)}
      </div>
      <div id="scopeRooms${i}" class="scope-rooms" ${open ? '' : 'hidden'}>
        ${filtered.map(room => {
          const roomHint = hint(room);
          return `<label class="scope-row">
            <span class="scope-name">${icon('hash','i-sm')}<span>${esc(splitRoom(room).slug)}${roomHint ? `<small>${roomHint}</small>` : ''}</span></span>
            ${control(room, room)}
          </label>`;
        }).join('')}
      </div>
    </div>`;
  }).join('');
  const global = direct(rules, '*');
  const globalHint = global === 'write' ? text('先选「按项目设置」可缩小范围', 'Choose By project to limit access')
    : text('包括以后新建的项目', 'Includes future projects');
  list.innerHTML = (query && !global ? '' : `<label class="scope-row scope-global">
    <span class="scope-name">${icon('globe')}<span>${all}<small>${globalHint}</small></span></span>
    ${control('*', all)}
  </label>`) + (rows || `<div class="nav-empty">${text('没有匹配的项目或房间', 'No matching projects or rooms')}</div>`);
  const extra = rules.filter(r => !visible.has(pattern(r)));
  $('accessCount').textContent = advanced ? text('含高级规则', 'Custom rules apply') : permissions.includes('read')
    ? text(`已选 ${count} / ${total} 个房间`, `${count} of ${total} rooms`)
    : text('尚未开启读取权限', 'Read permission is off');
  $('accessHint').textContent = advanced
    ? text('这里只显示标准授权。高级通配规则也会生效。', 'Only standard grants are shown above. Custom wildcards also apply.')
    : extra.length
    ? text(`另有 ${extra.length} 条高级规则，已保留，未计入上方统计。`, `${extra.length} additional rules are preserved under Advanced rules and excluded from this count.`)
    : text('项目授权包含新建房间。要单独限制某个房间，请先缩小上级授权范围。',
      'Project access covers future rooms. To restrict one room, narrow the broader grant first.');
}

export function grantTarget() {
  return $('grantScopeSelect').value || $('grantRoomInput').value.trim().toLowerCase();
}

export function startGrant() {
  const field = $('grantScopeSelect');
  const filter = $('memberProjectFilter').value;
  const target = filter ? filter + '/*' : state.currentRoom || DEFAULT_LOBBY_ROOM;
  field.replaceChildren(...activeProjects().map(p => {
    const group = document.createElement('optgroup');
    group.label = projectName(p);
    group.append(new Option(text(`${projectName(p)} · 整个项目`, `${projectName(p)} · Entire project`), p.slug + '/*'),
      ...p.rooms.map(r => new Option(r, r)));
    return group;
  }), new Option(text('自定义范围…', 'Custom scope…'), ''));
  field.value = [...field.options].some(o => o.value === target) ? target : '';
  $('grantRoomInput').value = '';
  $('grantModeSelect').value = 'read';
  $('grantSearch').value = '';
  renderGrantMembers();
}

function grantChange(member, scope, mode) {
  const rules = member.rooms;
  const advanced = rules.some(customGlob);
  const parent = inherited(rules, scope), own = direct(rules, scope);
  const label = baseLabel(member.perms);
  if (!member.perms.includes('read')) return {before: text('未开启读取权限', 'Read permission is off'), reason: text('单独编辑', 'Edit member')};
  const project = scope.endsWith('/*');
  const partial = project && rules.some(r => r.startsWith(scope.slice(0, -1)) && pattern(r) !== scope);
  const hasWrite = project && rules.some(r => r.startsWith(scope.slice(0, -1)) && !r.endsWith(':read') && r !== scope);
  const status = level => {
    if (level === 'write' || parent === 'write') return label;
    if (level || parent) return hasWrite && label !== readOnly ? text('部分只读', 'Mixed access') : readOnly;
    if (advanced) return text('高级规则', 'Custom rules');
    return partial ? text('部分房间', 'Some rooms') : none;
  };
  const before = status(own), next = mode === 'revoke' ? '' : mode;
  if (own === next || (next && (parent === 'write' || (!own && next === parent)))) {
    return {before, reason: parent ? text('继承', 'Inherited') : text('无变化', 'Unchanged')};
  }
  if (!next && !setRule(rules, scope, '').length) return {before, reason: text('唯一授权', 'Only grant')};
  if (before === status(next)) {
    if (!next) return {before, after: text('移除单独授权', 'Remove grant')};
    return {before, reason: text('权限不变', 'Unchanged')};
  }
  return {before, after: status(next)};
}

function renderGrantMembers() {
  const scope = grantTarget(), mode = $('grantModeSelect').value;
  $('grantRoomInput').hidden = $('grantRoomInput').disabled = !!$('grantScopeSelect').value;
  $('grantFormErr').hidden = true;
  $('saveGrantBtn').classList.toggle('btn-danger', mode === 'revoke');
  $('saveGrantBtn').textContent = mode === 'revoke' ? text('移除授权', 'Remove access') : text('应用授权', 'Apply changes');
  $('grantHint').textContent = scope.endsWith('/*')
    ? text('修改整个项目，含未来的新房间。已单独设置的房间规则会保留。', 'Applies to current and future rooms. Individual room grants remain in place.')
    : text('仅修改这个房间。项目和全局授权仍然生效。', 'Only this room changes. Project and workspace grants still apply.');
  const members = state.adminTokens.map(member => ({member, ...grantChange(member, scope, mode)}));
  if (scope && members.length && members.every(m => m.reason)) {
    $('grantHint').textContent = text('没有可应用此变更的成员。要收窄继承的权限，请编辑成员的上级授权。',
      'No eligible members. To narrow inherited access, edit the broader grant on the member.');
  }
  members.sort((a,b) => Number(!!a.reason) - Number(!!b.reason) || a.member.name.localeCompare(b.member.name));
  $('grantMembersChecks').innerHTML = members.map(({member, before, after, reason}) => {
    const name = esc(member.name);
    return `<label class="grant-member">
      <input type="checkbox" name="grantPrincipal" value="${name}" ${!scope || reason ? 'disabled' : ''}>
      ${renderAvatarHTML(member.name, member.role, 'avatar-sm')}
      <span class="grant-name">${name}</span>
      <span class="grant-current">${before}${reason ? ` · ${reason}` : ` → <strong>${after}</strong>`}</span>
    </label>`;
  }).join('');
  filterGrants();
}

function filterGrants() {
  const query = $('grantSearch').value.trim().toLowerCase();
  const boxes = [...$('grantMembersChecks').querySelectorAll('input')];
  for (const box of boxes) box.closest('label').hidden = !box.value.includes(query);
  const visible = boxes.filter(b => !b.closest('label').hidden);
  const count = boxes.filter(b => b.checked).length;
  const hidden = count - visible.filter(b => b.checked).length;
  $('grantCount').textContent = text(`已选 ${count} 人`, `${count} selected`) +
    (hidden ? text(`（隐藏 ${hidden} 人）`, ` (${hidden} hidden)`) : '');
  $('grantSelectAllBtn').disabled = !visible.some(b => !b.disabled && !b.checked);
  $('grantClearBtn').disabled = $('saveGrantBtn').disabled = !count;
  $('grantEmpty').hidden = visible.length > 0;
}

export function wireAccess() {
  $('accessList').addEventListener('click', e => {
    const button = e.target.closest('[data-project]');
    if (!button) return;
    const group = $(button.getAttribute('aria-controls'));
    group.hidden = !group.hidden;
    button.setAttribute('aria-expanded', String(!group.hidden));
    if (!group.hidden) button.closest('.scope-project').scrollIntoView({block:'nearest'});
  });
  $('accessList').addEventListener('change', e => {
    const field = e.target;
    const scope = field.dataset.scope;
    $('tokRoomsInput').value = setRule(roomRules(), scope, field.value).join(', ');
    $('tokenFormErr').hidden = true;
    renderAccess();
    [...$('accessList').querySelectorAll('select')].find(s => s.dataset.scope === scope)?.focus({preventScroll:true});
  });
  for (const id of ['accessSearch','tokRoomsInput']) $(id).addEventListener('input', renderAccess);
  $('tokAccessSelect').addEventListener('change', renderAccess);
  $('tokCustomPermsWrap').addEventListener('change', renderAccess);
  for (const id of ['grantModeSelect','grantScopeSelect']) $(id).addEventListener('change', renderGrantMembers);
  $('grantRoomInput').addEventListener('input', renderGrantMembers);
  $('grantSearch').addEventListener('input', filterGrants);
  $('grantMembersChecks').addEventListener('change', filterGrants);
  const select = checked => {
    for (const input of $('grantMembersChecks').querySelectorAll('input:enabled')) {
      if (!checked || !input.closest('label').hidden) input.checked = checked;
    }
    filterGrants();
  };
  $('grantSelectAllBtn').onclick = () => select(true);
  $('grantClearBtn').onclick = () => select(false);
  for (const id of ['accessSearch','grantSearch']) {
    $(id).addEventListener('keydown', e => { if (e.key === 'Enter' && !e.isComposing) e.preventDefault(); });
  }
}
