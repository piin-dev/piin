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

export const memberQuery = value => value.trim().replace(/^[@＠]/, '').toLowerCase();

// A grant and its effect are different. Use the same projection for the
// member list, the draft and the batch preview, including partial base perms.
function level(rules, room, perms) {
  if (!perms.includes('read')) return '';
  const own = direct(rules, room), parent = inherited(rules, room);
  if (own === 'write' || parent === 'write') return baseLabel(perms);
  return own || parent ? readOnly : '';
}

export function projectAccess(rooms, rules, perms) {
  if (rules.some(customGlob)) return text('含高级规则', 'Custom rules apply');
  const levels = rooms.map(room => level(rules, room, perms)).filter(Boolean);
  const total = rooms.length, count = levels.length;
  if (!count) return none;
  const read = levels.filter(l => l === readOnly).length;
  const coverage = count === total ? text(`${total} 个房间`, `${total} room${total === 1 ? '' : 's'}`)
    : text(`${count} / ${total} 个房间`, `${count} of ${total} rooms`);
  if (!read || read === count) return `${coverage} · ${levels[0]}`;
  const label = baseLabel(perms);
  const mixed = text(`${label} ${count - read} 间 · 只读 ${read} 间`, `${label} in ${count - read} · Read only in ${read}`);
  return count === total ? mixed : `${coverage} · ${mixed}`;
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
  $('tokRoomsInput').defaultValue = $('tokRoomsInput').value = (existing ? existing.rooms : defaults).join(', ');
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
  const first = $('memberProjectFilter').value;
  if (first) {
    projects.sort((a,b) => Number(b.slug === first) - Number(a.slug === first));
    if (!list.childElementCount) expanded.add(first);
  }
  const visible = new Set(['*']);
  let count = 0, total = 0;
  const control = (scope, title, partial = false, filtered = false) => {
    const own = direct(rules, scope), parent = inherited(rules, scope);
    const covered = parent === 'write';
    const fallback = parent ? text('继承', 'Inherit')
      : scope === '*' ? text('按项目设置', 'By project') : partial ? text('按房间设置', 'By room')
      : advanced ? text('未单独设置', 'No rule') : none;
    const choice = (mode, name, disabled = false) =>
      `<option value="${mode}"${mode === own ? ' selected' : ''}${disabled && mode !== own ? ' disabled' : ''}>${name}</option>`;
    const caption = filtered ? text('整个项目的默认权限', 'Entire project default')
      : partial ? text('项目默认权限', 'Project default') : '';
    const select = `<select class="input scope-level" aria-label="${esc(title)}${caption ? ' · ' + caption : ''}" data-scope="${esc(scope)}" data-mode="${own}"
      ${covered && !own ? 'disabled' : ''}>
      ${choice('', fallback)}
      ${choice('read', covered && own === 'read' ? text('只读（被覆盖）', 'Overridden') : readOnly, !!parent)}
      ${choice('write', label === readOnly ? text('沿用基础', 'Use base') : label, covered)}
    </select>`;
    return caption ? `<label class="scope-default">${caption}${select}</label>` : select;
  };
  const rows = projects.map(({slug, label: name, rooms}, i) => {
    const scope = slug + '/*';
    visible.add(scope);
    let explicit = 0;
    for (const room of rooms) {
      visible.add(room);
      if (direct(rules, room)) explicit++;
      if (level(rules, room, permissions)) count++;
    }
    total += rooms.length;
    const match = !query || name.toLowerCase().includes(query) || slug.includes(query);
    const filtered = match ? rooms : rooms.filter(room => room.includes(query));
    if (!filtered.length) return '';
    const open = expanded.has(slug) || !match;
    const summary = projectAccess(rooms, rules, permissions);
    const projectHint = summary !== none ? summary : text(`${rooms.length} 个房间`,
      `${rooms.length} room${rooms.length === 1 ? '' : 's'}`);
    return `<div class="scope-project">
      <div class="scope-row">
        <button type="button" class="scope-name" aria-expanded="${open}" aria-controls="scopeRooms${i}" data-project="${esc(slug)}">
          ${icon('chevron','i-sm')}<span>${esc(name)}<small>${slug !== name.toLowerCase() ? esc(slug) + ' · ' : ''}${projectHint}</small></span>
        </button>
        ${control(scope, name + ' (' + scope + ')', explicit > 0, !match)}
      </div>
      <div id="scopeRooms${i}" class="scope-rooms" ${open ? '' : 'hidden'}>
        ${filtered.map(room => {
          const parent = inherited(rules, room);
          const actual = level(rules, room, permissions);
          const roomHint = advanced || !parent || !actual ? '' : direct(rules, room)
            ? text('实际权限 · ', 'Effective · ') + actual
            : (direct(rules, scope) === parent ? text('来自项目 · ', 'Project · ') : text('来自全局 · ', 'Workspace · ')) + actual;
          return `<label class="scope-row">
            <span class="scope-name">${icon('hash','i-sm')}<span>${esc(splitRoom(room).slug)}${roomHint ? `<small>${roomHint}</small>` : ''}</span></span>
            ${control(room, room)}
          </label>`;
        }).join('')}
        ${explicit && match ? `<button type="button" class="btn btn-sm btn-ghost clear-project" data-clear-project="${esc(slug)}">${text(
          '清除项目和以上房间的授权', 'Clear project and listed room grants')}</button>` : ''}
      </div>
    </div>`;
  }).join('');
  const global = direct(rules, '*');
  const globalHint = global === 'write' ? text('先选「按项目设置」可缩小范围', 'Choose By project to limit access')
    : global ? text('新项目也可读取', 'Includes future projects')
    : text('逐个选择项目或房间', 'Choose projects or rooms below');
  list.innerHTML = (query && !global ? '' : `<label class="scope-row scope-global">
    <span class="scope-name">${icon('globe')}<span>${all}<small>${globalHint}</small></span></span>
    ${control('*', all)}
  </label>`) + (rows || `<div class="nav-empty">${text('没有匹配的项目或房间', 'No matching projects or rooms')}</div>`);
  const extra = rules.filter(r => !visible.has(pattern(r)));
  const initial = state.adminTokens.find(m => m.name === state.tokenEditName);
  const before = initial?.accessible_rooms?.filter(room => visible.has(room)).length;
  const diff = before != null && count !== before ? `${before} → ` : '';
  $('resetAccess').hidden = $('tokRoomsInput').value === $('tokRoomsInput').defaultValue;
  $('accessCount').textContent = advanced ? text('含高级规则', 'Custom rules apply') : permissions.includes('read')
    ? text(`可访问 ${diff}${count} / ${total} 个房间`, `${diff}${count} of ${total} rooms`)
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
  $('grantMembersChecks').replaceChildren();
  renderGrantMembers();
}

function grantChange(member, scope, mode, project) {
  const { rooms: rules, perms } = member;
  if (!perms.includes('read')) return {before: text('未开启读取权限', 'Read permission is off'), reason: text('单独编辑', 'Edit member')};
  const parent = inherited(rules, scope), own = direct(rules, scope);
  const next = mode === 'revoke' ? '' : mode;
  const status = entries => {
    if (entries.some(customGlob)) return text('含高级规则', 'Custom rules apply');
    if (project) return projectAccess(project.rooms, entries, perms);
    if (scope.endsWith('/*') && entries.some(r => r.startsWith(scope.slice(0,-1)) && pattern(r) !== scope)) {
      return text('另有房间授权', 'Room grants apply');
    }
    return level(entries, scope, perms) || none;
  };
  const before = status(rules);
  if (own === next || (next && (parent === 'write' || (!own && next === parent)))) {
    return {before, reason: parent ? text('继承', 'Inherited') : text('无变化', 'Unchanged')};
  }
  const changed = setRule(rules, scope, next);
  if (!changed.length) return {before, reason: text('唯一授权', 'Only grant')};
  const after = status(changed);
  if (after !== before) return {before, after};
  // A rule can affect future rooms even when all active rooms already match.
  if (!next) return {before, after: text('仅移除此项', 'Remove grant only')};
  if (own && baseLabel(perms) === readOnly) return {before, reason: text('权限不变', 'Unchanged')};
  const grant = next === 'read' ? readOnly : baseLabel(perms);
  return {before, after: text('设置为' + grant, 'Set grant to ' + grant)};
}

function renderGrantMembers(keepSelection = false) {
  const scope = grantTarget(), mode = $('grantModeSelect').value;
  const list = $('grantMembersChecks');
  const selected = new Set([...list.querySelectorAll('input:checked')].map(input => input.value));
  $('grantRoomInput').hidden = $('grantRoomInput').disabled = !!$('grantScopeSelect').value;
  $('grantFormErr').hidden = true;
  $('saveGrantBtn').classList.toggle('btn-danger', mode === 'revoke');
  $('saveGrantBtn').textContent = mode === 'revoke' ? text('移除授权', 'Remove grant') : text('应用授权', 'Apply changes');
  $('grantHint').textContent = scope.endsWith('/*')
    ? text('修改整个项目，含未来的新房间。已单独设置的房间规则会保留。', 'Applies to current and future rooms. Individual room grants remain in place.')
    : text('仅修改这个房间。项目和全局授权仍然生效。', 'Only this room changes. Project and workspace grants still apply.');
  const project = activeProjects().find(p => p.slug + '/*' === scope);
  const members = state.adminTokens.map(member => ({member, ...grantChange(member, scope, mode, project)}));
  if (scope && members.length && members.every(m => m.reason)) {
    $('grantHint').textContent = text('没有可应用此变更的成员。要收窄继承的权限，请编辑成员的上级授权。',
      'No eligible members. To narrow inherited access, edit the broader grant on the member.');
  }
  members.sort((a,b) => Number(!!a.reason) - Number(!!b.reason) || a.member.name.localeCompare(b.member.name));
  list.innerHTML = members.map(({member, before, after, reason}) => {
    const name = esc(member.name);
    const checked = keepSelection && !reason && selected.has(member.name);
    return `<label class="grant-member">
      <input type="checkbox" name="grantPrincipal" value="${name}" ${!scope || reason ? 'disabled' : checked ? 'checked' : ''}>
      ${renderAvatarHTML(member.name, member.role, 'avatar-sm')}
      <span class="grant-name">${name}</span>
      <span class="grant-current">${before}${reason ? ` · ${reason}` : `<span> → <strong>${after}</strong></span>`}</span>
    </label>`;
  }).join('');
  const removed = selected.size - filterGrants();
  if (removed) $('grantCount').textContent += keepSelection
    ? text(` · ${removed} 人不适用`, ` · ${removed} ineligible`)
    : text(' · 已更换范围', ' · Scope changed');
}

function filterGrants() {
  const query = memberQuery($('grantSearch').value);
  const boxes = [...$('grantMembersChecks').querySelectorAll('input')];
  for (const box of boxes) box.closest('label').hidden = !box.checked && !box.value.includes(query);
  const visible = boxes.filter(b => !b.closest('label').hidden);
  const count = boxes.filter(b => b.checked).length;
  $('grantCount').textContent = text(`已选 ${count} 人`, `${count} selected`);
  $('grantSelectAllBtn').disabled = !visible.some(b => !b.disabled && !b.checked);
  $('grantClearBtn').disabled = $('saveGrantBtn').disabled = !count;
  $('grantEmpty').hidden = visible.some(b => b.value.includes(query));
  return count;
}

export function wireAccess() {
  function updateRules(value, scope) {
    $('tokRoomsInput').value = value;
    $('tokenFormErr').hidden = true;
    renderAccess();
    const field = [...$('accessList').querySelectorAll('select')].find(s => s.dataset.scope === scope);
    if (field && !field.disabled) field.focus({preventScroll:true});
    else (field?.closest('.scope-project')?.querySelector('button') || $('accessSearch')).focus();
  }
  $('resetAccess').onclick = () => updateRules($('tokRoomsInput').defaultValue);
  $('accessList').addEventListener('click', e => {
    const clear = e.target.closest('[data-clear-project]');
    if (clear) {
      const targets = new Set([...clear.closest('.scope-project').querySelectorAll('select')].map(s => s.dataset.scope));
      const remaining = roomRules().filter(rule => !targets.has(pattern(rule)));
      updateRules(remaining.join(', '), clear.dataset.clearProject + '/*');
      return;
    }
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
    updateRules(setRule(roomRules(), scope, field.value).join(', '), scope);
  });
  for (const id of ['accessSearch','tokRoomsInput']) $(id).addEventListener('input', renderAccess);
  $('tokAccessSelect').addEventListener('change', renderAccess);
  $('tokCustomPermsWrap').addEventListener('change', renderAccess);
  $('grantModeSelect').addEventListener('change', () => renderGrantMembers(true));
  $('grantScopeSelect').addEventListener('change', () => renderGrantMembers());
  $('grantRoomInput').addEventListener('input', () => renderGrantMembers());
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
