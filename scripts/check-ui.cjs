// Browser regression checks. Pass a freshly built Piin executable as the first argument.
// Playwright is a development tool. The app and server have no browser-test dependency.
const { chromium, firefox, webkit } = require('playwright');
const { spawn } = require('node:child_process');
const { randomBytes } = require('node:crypto');
const { once } = require('node:events');
const fs = require('node:fs');
const path = require('node:path');
const net = require('node:net');
const os = require('node:os');
const assert = require('node:assert/strict');

function inspect(area) {
  const css = (sel) => document.querySelector(sel);
  const errors = [];
  const selectors = {
    grant: '#membersDlg .dlg-inner,#grantRoomForm,.grant-bar,.grant-checks,.grant-member,#grantRoomForm .dlg-foot',
    login: '.login-card,.login-wrap,.login-brand',
    room: '.stage-head,#timeline,#composerWrap,.msg-grid,.msg-actions,.panel-head,.room-panel,.board-section,.nav-scroll,#navRail',
    long: '.stage-head,#timeline,#composerWrap,.msg-grid,.msg-actions,.panel-head',
    inbox:
      '#overviewView,.ov-col,.ov-ask-row,.needs-meta,.ov-agent,.ov-ask-actions,.ov-proj-pills,.ov-card-head,.ov-card-foot',
    sheet:
      '.room-panel,.panel-head,#roomSettingsDetails,.panel-section,.autonomy-grid,.board-section,.settings-summary',
    settings:
      '.room-panel,.panel-head,#roomSettingsDetails,.panel-section,.autonomy-grid,.board-section,.settings-summary',
    edit: '.board-edit,.board-edit-foot,#boardEditView,.board-section',
    search: '#quickSwitchDlg .dlg-inner,.qs-list,.qs-item',
    members: '#membersDlg .dlg-inner,.connect-strip,.members-admin-head,.members-toolbar,.member-group,.token-row,.token-row-actions,.member-devices',
    invite: '#membersDlg .dlg-inner,#tokenForm .token-form-grid,.scope-row,.access-heading,#tokenForm .dlg-foot',
  };
  const check = (issue, ok) => {
    if (!ok) errors.push(issue);
  };
  const style = getComputedStyle(document.documentElement);
  const px = key => parseFloat(style.getPropertyValue('--' + key));
  const close = (a, b) => Math.abs(a - b) <= 1;
  const touch = matchMedia('(pointer: coarse), (max-width: 680px)').matches;
  const rect = selector => css(selector).getBoundingClientRect();
  const target = (selector, size) => {
    const { width, height } = rect(selector);
    const minimum = px(touch ? 'target' : size);
    check('hit area ' + selector, width >= minimum && height >= minimum);
  };
  for (const el of document.querySelectorAll(selectors[area])) {
    if (!el.clientWidth || el.closest('details:not([open])') || getComputedStyle(el).visibility === 'hidden') continue;
    if (el.getBoundingClientRect().right <= 0 || el.getBoundingClientRect().left >= innerWidth) continue;
    check('overflow ' + (el.id || el.classList[0]), el.scrollWidth <= el.clientWidth + 1);
  }
  check('page scroll', document.documentElement.scrollWidth <= innerWidth + 1);
  if (area === 'invite' || area === 'grant') {
    const form = area === 'invite' ? '#tokenForm' : '#grantRoomForm';
    const save = rect(form + ' [type=submit]');
    const scroll = rect(form + ' .access-scroll');
    check('access save always reachable', save.top >= scroll.bottom && save.bottom <= innerHeight);
    check('access form has room to scroll', scroll.height >= px('hit'));
    target(form + ' [type=submit]', 'hit');
    if (area === 'invite') {
      target('.scope-level', 'hit');
      target('button.scope-name', 'hit');
      check('scope choices line up', [...document.querySelectorAll('.scope-level')]
        .filter(el => el.offsetWidth).every(el => close(el.getBoundingClientRect().right, rect('.scope-level').right)));
    }
  }
  if (area === 'room') {
    // Wide screens keep the 52px avatar rail; at 680px and below every body uses the full symmetric inner width.
    const narrow = matchMedia('(max-width: 680px)').matches;
    const first = rect('.msg-row.kind-chat:not(.grouped) .md');
    const follow = rect('.msg-row.grouped .md');
    const message = rect('.msg-row.kind-chat:not(.grouped)');
    const expectedInset = narrow ? px('message-inset') : 2 * px('message-inset') + px('avatar');
    check('message text inset', close(first.left - message.left, expectedInset));
    const headerEdge = rect('.msg-row.kind-chat:not(.grouped) .msg-head').left;
    check('message header alignment', narrow
      ? close(headerEdge, rect('.msg-row.kind-chat .msg-author').left - rect('.msg-row.kind-chat .msg-meta').width - px('pair-gap'))
      : close(headerEdge, first.left));
    check('grouped text alignment', close(first.left, follow.left) && close(first.right, follow.right));
    if (narrow) {
      check('narrow symmetric message width', close(message.right - first.right, px('message-inset')));
      for (const el of document.querySelectorAll('.msg-row .md')) {
        const b = el.getBoundingClientRect();
        if (!b.width) continue;
        check('narrow uniform body edges', close(b.left, first.left) && close(b.right, first.right));
      }
    }
    if (touch) target('.msg-gutter .avatar-btn', 'avatar');
    for (const row of document.querySelectorAll('#timelineCol [data-msg-id]')) {
      const id = row.querySelector('.msg-id-btn');
      const key = row.dataset.msgId;
      check('one ID for #' + key, row.querySelectorAll('.msg-id-btn').length === 1 &&
        id.dataset.id === key && id.textContent === '#' + key);
      if (!id) continue;
      const hit = id.getBoundingClientRect();
      const min = px(touch ? 'target' : 'hit-inline');
      check('visible ID target #' + key, hit.width >= min && hit.height >= min &&
        getComputedStyle(id).visibility === 'visible' && Number(getComputedStyle(id).opacity) > 0);
      const stamp = row.querySelector('.msg-head .msg-time');
      check('message ID beside timestamp', stamp && id.previousElementSibling === stamp);
      if (!stamp) continue;
      const meta = row.querySelector('.msg-meta');
      const body = row.querySelector('.md');
      check('message metadata stays on the shared header edge', meta && close(meta.getBoundingClientRect().left, headerEdge));
      if (!narrow) check('message metadata stays beside the body edge', meta && body && close(meta.getBoundingClientRect().left, body.getBoundingClientRect().left));
      check('message ID stays in metadata row', meta && meta.contains(id) && meta.closest('.msg-author-row'));
      const author = row.querySelector('.msg-author');
      if (author && meta) {
        const ar = author.getBoundingClientRect(), mr = meta.getBoundingClientRect();
        check('author follows message metadata', ar.left >= mr.right - 1 || ar.top >= mr.bottom - 1);
      }
      const time = stamp.getBoundingClientRect();
      const text = document.createRange();
      text.selectNodeContents(id);
      const label = text.getBoundingClientRect();
      check('time and message ID wrap separately', close(time.top + time.height / 2, hit.top + hit.height / 2));
      check('message ID text gap', close(label.left - time.right, px('pair-gap') + px('space-1')));
      if (row.classList.contains('grouped')) {
        const tools = row.querySelector('.msg-shortcuts').getBoundingClientRect();
        check('follow-up metadata on the shared header edge', close(time.left, headerEdge) &&
          !row.querySelector('.avatar-btn, .msg-author'));
        check('follow-up actions clear of ID and body', hit.right <= tools.left && close(tools.right, first.right) &&
          tools.bottom <= row.querySelector('.md').getBoundingClientRect().top + 1);
      }
    }
    target('.msg-tools', 'hit-sm');
    target('[data-action="ask-more"]', 'hit-sm');
    target('#sendBtn', 'hit');
    check('composer left edge', close(message.left, rect('.composer-box').left));
    check('composer and message radius', [css('.composer-box'), css('.msg-row')].every(el =>
      parseFloat(getComputedStyle(el).borderTopLeftRadius) === px('r-card')));
    const baseline = rect('.stage-head').bottom;
    if (innerWidth >= 900) check('nav header baseline', close(rect('.nav-head').bottom, baseline));
    if (innerWidth >= 1080) check('board header baseline', close(rect('.panel-head').bottom, baseline));
    const expected = getComputedStyle(document.body).fontFamily;
    for (const sel of ['#msgInput', '#sendBtn', '#meMenuBtn', '#headerAskBtn', '.md']) {
      const el = css(sel);
      if (el) check('font drift ' + sel, getComputedStyle(el).fontFamily === expected);
    }
    check(
      'board title clipped',
      !css('.panel-title span').clientWidth ||
        css('.panel-title span').scrollWidth <= css('.panel-title span').clientWidth + 1
    );
  }
  if (area === 'login') {
    check('login top clipped', rect('.login-card').top >= 0);
    target('#loginSubmitBtn', 'hit');
    target('#revealTokenBtn', 'hit-sm');
    check('field and submit height', close(rect('#tokenInput').height, rect('#loginSubmitBtn').height));
    check('field and submit radius', ['#tokenInput', '#loginSubmitBtn'].every(sel =>
      parseFloat(getComputedStyle(css(sel)).borderTopLeftRadius) === px('r-ctl')));
  }
  if (area === 'search' && innerHeight <= 460) {
    const dialog = css('#quickSwitchDlg').getBoundingClientRect();
    const close = css('#quickSwitchDlg .dlg-head button').getBoundingClientRect();
    check('search close button clipped', close.right <= dialog.right && close.left >= css('#qsInput').getBoundingClientRect().right);
  }
  if (area === 'room' || area === 'long') {
    const nav = css('#navRail'),
      panel = css('#roomPanel');
    check('rail still focusable', innerWidth >= 900 || nav.inert || getComputedStyle(nav).visibility === 'hidden');
    check(
      'closed board still focusable',
      innerWidth >= 1080 || panel.inert || getComputedStyle(panel).visibility === 'hidden'
    );
    check('stage under sheet', !css('#stage').inert);
    check('room name has no space', css('#curRoomName').clientWidth >= 36);
    check(
      'composer alignment',
      Math.abs(css('#timelineCol').getBoundingClientRect().right - css('.composer-box').getBoundingClientRect().right) <
        2
    );
    check('composer outside viewport', css('#sendBtn').getBoundingClientRect().bottom <= innerHeight);
    check('timeline collapsed', css('#timeline').clientHeight >= 72);
  }
  if (area === 'settings' || area === 'sheet') {
    check(
      'settings clipped',
      css('#roomSettingsDetails').getBoundingClientRect().bottom <= innerHeight + 1 ||
        getComputedStyle(css('#roomPanel')).overflowY === 'auto'
    );
    const board = css('#boardSection');
    check('empty board occupies space', board.hidden && board.offsetHeight === 0);
    check('members no longer follow the board header', Math.abs(css('#roomMembersDetails').getBoundingClientRect().top -
      css('.panel-head').getBoundingClientRect().bottom) <= 1);
  }
  if (area === 'edit')
    check(
      'cannot reach save',
      css('#saveBoardBtn').getBoundingClientRect().bottom <= css('.board-section').getBoundingClientRect().bottom
    );
  return [...new Set(errors)];
}

function checkEnglish() {
  const leaks = new Set();
  const check = (s) => {
    if (s && /[\u3400-\u9fff]/.test(s) && s.trim() !== '中文') leaks.add(s.trim().slice(0, 68));
  };
  const nodes = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT);
  while (nodes.nextNode()) check(nodes.currentNode.data);
  for (const el of document.querySelectorAll('[title],[aria-label],[placeholder]')) {
    for (const attr of ['title', 'aria-label', 'placeholder']) check(el.getAttribute(attr));
  }
  return [...leaks];
}

async function interactions(browser, origin, fixture) {
  const { owner, reader, agent, room, q, original } = fixture;
  const ctx = await browser.newContext({
    locale: 'en',
    viewport: { width: 1280, height: 800 },
    reducedMotion: 'reduce',
  });
  const page = await ctx.newPage();
  page.setDefaultTimeout(6000);
  const errors = [];
  page.on('pageerror', (e) => errors.push(e.message));
  page.on('console', (m) => {
    if (m.type() === 'error') errors.push(m.text().slice(0, 100));
  });
  const click = (selector) => page.locator(selector).click();
  const visible = (selector) => page.waitForSelector(selector + ':visible');
  const escape = () => page.keyboard.press('Escape');
  const value = (selector) => page.inputValue(selector);
  const resize = async (width, height) => {
    await page.setViewportSize({ width, height });
    await page.waitForFunction(() => document.body.clientHeight === innerHeight);
  };
  const open = async (as, hash) => {
    await page.goto(origin + '/?lang=en#' + hash);
    await page.fill('#tokenInput', as);
    await click('#loginSubmitBtn');
    await visible('#appView');
  };
  const logout = async () => {
    await click('#meMenuBtn');
    await click('[data-me-act="logout"]');
    await visible('#loginView');
  };
  const canReach = async (sel) => {
    const el = page.locator(sel);
    await el.scrollIntoViewIfNeeded();
    const ok = await el.evaluate((btn) => {
      const r = btn.getBoundingClientRect();
      return btn.contains(document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2));
    });
    assert.ok(ok, 'Covered or unreachable ' + sel);
  };
  const noOverflow = async (selectors) => {
    const clipped = await page.evaluate(
      (s) =>
        Array.from(document.querySelectorAll(s))
          .filter((el) => el.clientWidth > 0 && el.scrollWidth > el.clientWidth + 1)
          .map((el) => el.id || el.className),
      selectors
    );
    assert.deepEqual(clipped, []);
  };
  const go = (hash) => page.evaluate((target) => (location.hash = target), hash);
  const current = 'room/' + room;
  console.log('interactions: login, hidden drawers, narrow menus, theme and board');
  await open(owner, current);
  await visible('#editBoardBtn');
  // Exercise the keyboard-layout branch without requiring a physical device.
  await page.evaluate(() => {
    Object.defineProperty(visualViewport, 'height', { configurable: true, value: 340 });
    visualViewport.dispatchEvent(new Event('resize'));
  });
  await page.waitForFunction(() => document.body.clientHeight === 340);
  assert.ok(await page.locator('#sendBtn').evaluate((b) => b.getBoundingClientRect().bottom <= 340));
  await page.evaluate(() => {
    delete visualViewport.height;
    visualViewport.dispatchEvent(new Event('resize'));
  });
  await page.waitForFunction(() => document.body.clientHeight === innerHeight);
  await resize(320, 568);
  await click('#mobileNavBtn');
  await click('#meMenuBtn');
  await visible('#meMenuPopover');
  await canReach('[data-me-act="logout"]');
  await escape();
  await escape();
  await resize(568, 320);
  await click('#mobileNavBtn');
  await click('#meMenuBtn');
  await visible('#meMenuPopover');
  await canReach('[data-me-act="theme"]');
  await click('[data-me-act="theme"]');
  assert.equal(await page.locator('html').getAttribute('data-theme'), 'dark');
  await escape();
  await click('#filterBtn');
  await visible('#filterPopover');
  await canReach('#filterPopover button:last-child');
  await escape();
  await click('#togglePanelBtn');
  await click('#editBoardBtn');
  await page.fill('#boardTextarea', 'Keep these edits');
  assert.ok(await page.isDisabled('#editBoardBtn'));
  await canReach('#saveBoardBtn');
  await resize(1280, 800);
  const save = async (content) => {
    const res = await fetch(origin + '/api/rooms/' + room + '/board', {
      method: 'PUT',
      headers: {
        Authorization: 'Bearer ' + agent,
        'Content-Type': 'application/json',
      },
      body: JSON.stringify({ content, expected_rev: 0 }),
    });
    assert.ok(res.ok, 'other member board save');
  };
  await save('New remote note');
  await visible('#boardConflictBox');
  assert.equal(await value('#boardTextarea'), 'Keep these edits');
  assert.match(await page.innerText('#boardConflictText'), /revision/);
  await click('#loadRemoteBoardBtn');
  assert.equal(await value('#boardTextarea'), 'New remote note');
  await page.evaluate(() => {
    const send = window.fetch.bind(window);
    window.fetch = async (url, o = {}) => {
      if (o.method === 'PUT' && url.endsWith('/board')) {
        const result = await send(url, o);
        await new Promise((resolve) => setTimeout(resolve, 550));
        return result;
      }
      if (String(url).includes('q=forced-error')) return new Response('{}', { status: 503 });
      if (String(url).includes('/atlas/empty/messages')) await new Promise((resolve) => setTimeout(resolve, 600));
      return send(url, o);
    };
  });
  await page.fill('#boardTextarea', 'First save');
  await click('#saveBoardBtn');
  await page.fill('#boardTextarea', 'Edited while saving');
  await page.waitForFunction(() => !document.getElementById('saveBoardBtn').disabled);
  assert.equal(await value('#boardTextarea'), 'Edited while saving');
  assert.ok(await page.isVisible('#boardEditView'));
  await click('#saveBoardBtn');
  await visible('#boardReadView');
  assert.match(await page.innerText('#boardReadView'), /Edited while saving/);
  console.log('interactions: delayed room, search failure and recovery');
  await page.fill('#msgInput', 'Unsent');
  await go('room/atlas/empty');
  await visible('#timelineCol [role="status"]');
  assert.ok(await page.isDisabled('#filesBtn'));
  await go(current);
  await visible('[data-msg-id="' + q.id + '"]');
  await page.waitForTimeout(700);
  assert.equal(await value('#msgInput'), 'Unsent');
  await click('#quickSwitchBtn');
  await page.fill('#qsInput', 'preview');
  await visible('.qs-item-msg');
  await page.fill('#qsInput', 'forced-error');
  assert.equal(await page.locator('.qs-item-msg').count(), 0);
  await visible('#qsMore');
  assert.match(await page.innerText('#qsStatus'), /failed/i);
  assert.equal(await page.innerText('#qsMore'), 'Retry');
  await page.fill('#qsInput', 'preview');
  await visible('.qs-item-msg');
  await page.keyboard.press('ArrowDown');
  await escape();
  console.log('interactions: message prefix, permissions and long names');
  // Exact targets must outrank broadcasts and messages containing the same digits.
  const ref = '#' + original.id;
  for (const [typed, inserted] of [
    ['@al', '@al'],
    [ref, ref],
    [ref + '/' + ref, ref + '/' + ref],
    [ref + '/@orb', ref + '/@orbit'],
    [ref + '，' + ref, ref + '，' + ref],
    ['请＠orb', '请@orbit'],
  ]) {
    await page.fill('#msgInput', typed);
    await visible('#mentionMenu');
    await page.keyboard.press('Tab');
    assert.equal(await value('#msgInput'), inserted + ' ');
  }
  for (const literal of ['name@orbit', 'https://example.org/?id=@orb', '~~~js\n@orb', 'PR ' + ref, 'color: ' + ref]) {
    await page.fill('#msgInput', literal);
    assert.ok(await page.isHidden('#mentionMenu'), 'Unexpected completion for ' + literal);
  }
  await page.fill('#msgInput', '@' + 'l'.repeat(48));
  await visible('#mentionMenu');
  await page.keyboard.press('Enter');
  const handle = '@' + 'l'.repeat(64);
  assert.equal(await value('#msgInput'), handle + ' ');
  const sent = page.waitForResponse((res) => res.url().endsWith('/messages') && res.request().method() === 'POST');
  await click('#sendBtn');
  const m = await (await sent).json();
  assert.deepEqual(m.mentions, [handle.slice(1)]);
  assert.equal(await page.innerText('[data-msg-id="' + m.id + '"] .mention'), handle);
  await click(`[data-msg-id="${q.id}"] [data-action="reply-resolve"]`);
  await visible('#resolvingBar');
  await click('#clearResolveBtn');
  assert.equal(await value('#msgInput'), `@orbit #${q.id} `);
  await click(`[data-msg-id="${original.id}"] .msg-shortcuts [data-action="reply-msg"]`);
  assert.equal(await value('#msgInput'), `@orbit #${original.id} `);
  await click('#meMenuBtn');
  await click('#meMenuPopover [data-language-toggle]');
  await page.waitForURL(url => url.searchParams.get('lang') === 'zh');
  await visible('#msgInput');
  await page.waitForFunction(() => !document.getElementById('msgInput').readOnly);
  assert.equal(await value('#msgInput'), `@orbit #${original.id} `);
  await page.waitForSelector('.room-btn[aria-current="page"] .draft-marker', { state: 'attached' });
  await page.fill('#msgInput', '');
  await page.waitForSelector('.room-btn[aria-current="page"] .draft-marker', { state: 'detached' });
  console.log('interactions: files, long filenames, lightbox, narrow dialogs');
  const portrait = await page.screenshot({ clip: { x: 0, y: 0, width: 96, height: 560 } });
  const png = await page.locator('.stage-head').screenshot();
  await page.locator('#filePicker').setInputFiles([
    { name: 'image1.png', mimeType: 'image/png', buffer: portrait },
    { name: 'image2.png', mimeType: 'image/png', buffer: png },
    { name: 'sample'.repeat(30) + '.txt', mimeType: 'text/plain', buffer: Buffer.from('test') },
  ]);
  await page.waitForFunction(() => !document.getElementById('sendBtn').disabled);
  const draftFields = page.locator('#draftBody textarea');
  const gap = draftFields.nth(1);
  const last = draftFields.last();
  assert.equal(await draftFields.count(), 3);
  assert.ok(await gap.evaluate(el => el.clientHeight > 0 && el.clientHeight < parseFloat(getComputedStyle(el).lineHeight)));
  await gap.click();
  assert.ok(await gap.evaluate(el => el === document.activeElement));
  await gap.fill('Between the images');
  await last.fill('One\nTwo\nThree\nFour');
  await last.blur();
  assert.equal(await gap.inputValue(), 'Between the images');
  assert.ok(await last.evaluate(el => el.clientHeight >= el.scrollHeight - 1), 'Trailing lines stay visible after blur');
  await gap.fill('');
  await last.fill('');
  const uploaded = page.waitForResponse((res) => res.url().endsWith('/messages') && res.request().method() === 'POST');
  await click('#sendBtn');
  const filesMessage = await (await uploaded).json();
  // An upload without body text keeps both images with the ordinary file.
  const message = page.locator(`[data-msg-id="${filesMessage.id}"]`);
  await message.locator('.att-list [data-img-state="loaded"]').nth(1).waitFor();
  const downloads = message.locator('[data-action="download-file"]');
  for (const width of [320, 600, 390, 844, 320]) {
    await resize(width, 640);
    await noOverflow('#timeline,.att-grid,.att-toolbar,.att-chip,.att-chip-size,.att-detail');
    const edges = await message.locator('.att-list').evaluate(list => {
      const css = getComputedStyle(list);
      const right = list.getBoundingClientRect().right - parseFloat(css.paddingRight) - parseFloat(css.borderRightWidth);
      return [right, ...Array.from(list.querySelectorAll('.pick-files,.att-download'), b => b.getBoundingClientRect().right)];
    });
    assert.equal(edges.length, 5);
    assert.ok(Math.max(...edges) - Math.min(...edges) <= 1, `Attachment edges at ${width}px: ${edges}`);
  }
  const download = page.waitForEvent('download');
  await downloads.first().click();
  assert.equal((await download).suggestedFilename(), 'image1.png');
  await message.locator('.pick-files').click();
  await visible('#filesDlg');
  assert.equal(await page.locator('.file-choice input:checked').count(), 3);
  await escape();
  await click('#filesBtn');
  await visible('.file-choice');
  await noOverflow('#filesDlg .dlg-inner,#fileChoices,.file-choice');
  const previews = page.locator('.file-choice:has(img) [data-view]');
  const waitImage = (name) => page.waitForFunction(filename => {
    const img = document.getElementById('lightboxImg');
    return img.alt === filename && img.complete && img.naturalWidth > 0;
  }, name);
  for (const side of ['left', 'right']) {
    await previews.first().click();
    await waitImage('image1.png');
    await canReach('#lightboxDlg [data-close-dlg]');
    await noOverflow('.lightbox-bar');
    if (side === 'left') {
      await click('#lightboxSelected');
      await click('#lightboxImg');
      assert.equal(await page.getAttribute('#zoomImage', 'aria-pressed'), 'true');
      await click('#lightboxImg');
    }
    const viewport = await page.locator('#imageViewport').boundingBox();
    const image = await page.locator('#lightboxImg').boundingBox();
    assert.ok(viewport.width > image.width + 24, 'Portrait needs clickable side margins');
    const x = side === 'left' ? viewport.x + 10 : viewport.x + viewport.width - 10;
    await page.mouse.click(x, viewport.y + viewport.height / 2);
    await page.waitForSelector('#lightboxDlg', { state: 'hidden' });
    assert.ok(await page.isVisible('#filesDlg'));
    assert.equal(await page.locator('.file-choice input:checked').count(), 1);
  }
  await resize(1280, 800);
  await previews.first().click();
  await waitImage('image1.png');
  await click('#imageNext');
  await waitImage('image2.png');
  const wrap = await page.locator('.lightbox-wrap').boundingBox();
  const bar = await page.locator('.lightbox-bar').boundingBox();
  assert.ok(bar.x > wrap.x + 8, 'Landscape needs space beside the toolbar');
  await page.mouse.click((wrap.x + bar.x) / 2, bar.y + bar.height / 2);
  await page.waitForSelector('#lightboxDlg', { state: 'hidden' });
  assert.ok(await page.isVisible('#filesDlg'));
  await escape();
  await logout();
  await open(reader, 'overview');
  await visible('.ov-ask-row');
  assert.equal(await page.locator('[data-ov-reply-id],[data-ov-resolve-id]').count(), 0);
  await click('.ov-ask-main');
  await visible('#msgInput');
  await visible('[data-msg-id="' + q.id + '"]');
  assert.equal(await page.isEditable('#msgInput'), false);
  assert.equal(await page.locator('.msg-shortcuts [data-action="reply-msg"]').count(), 0);
  assert.equal(await page.isDisabled('#editBoardBtn'), true);
  await logout();
  assert.deepEqual(errors, []);
  await ctx.close();
}

async function checkConversation(browser, origin, { owner, agent, room, original, output }) {
  console.log('conversation: read emphasis, code references, wide tables, mixed text and images');
  const ctx = await browser.newContext({
    locale: 'zh-CN',
    hasTouch: true,
    viewport: { width: 390, height: 844 },
    reducedMotion: 'reduce',
  });
  const page = await ctx.newPage();
  page.setDefaultTimeout(6000);
  const errors = [];
  page.on('console', (m) => {
    if (m.type() === 'error') errors.push(m.text().slice(0, 200));
  });
  page.on('pageerror', (e) => errors.push(e.message));
  const click = (sel) => page.locator(sel).click();
  const row = (id) => `[data-msg-id="${id}"]`;
  const shot = async (name) => {
    if (!output) return;
    assert.equal(new URL(page.url()).origin, origin);
    assert.equal(await page.inputValue('#tokenInput'), '');
    await page.screenshot({
      path: path.join(output, browser.browserType().name() + '-' + name + '.png'),
      animations: 'disabled',
    });
  };
  const post = async (body, kind = 'chat') => {
    const res = await fetch(origin + '/api/rooms/' + room + '/messages', {
      method: 'POST',
      headers: { Authorization: 'Bearer ' + agent, 'Content-Type': 'application/json' },
      body: JSON.stringify({ body, kind }),
    });
    assert.ok(res.ok);
    return res.json();
  };
  const table =
    '| Column | Value |' +
    ' Metric |'.repeat(12) +
    '\n|' +
    ' --- |'.repeat(14) +
    '\n| A\\|B | `cat a | sort` |' +
    ' LongCell0123456789 |'.repeat(12);
  const ref = await post('`#' + original.id + '` `@owner` `cmd @owner #1` \n```sh\n#1 @owner\n```');
  assert.ok(!ref.mentions?.length);
  const wide = await post(table);
  const first = await post('@owner Please check the table.');
  await page.goto(origin + '/?lang=zh#room/' + room);
  await page.fill('#tokenInput', owner);
  await click('#loginSubmitBtn');
  await page.waitForSelector(row(first.id) + '.mentions-me:not(.new-mention)');
  await page.locator('#timeline').evaluate((el) => (el.scrollTop = 0));
  const marked = await post('@owner Please keep this paragraph with the chart.');
  await page.waitForSelector(row(marked.id) + '.new-mention');
  await page.locator(row(marked.id)).scrollIntoViewIfNeeded();
  await page.waitForSelector(row(marked.id) + '.mentions-me:not(.new-mention)');
  const example = page.locator(row(ref.id));
  assert.equal(await example.locator('.msg-ref').count(), 1);
  assert.equal(await example.locator('.mention.reference').count(), 1);
  assert.equal(await example.locator('code .mention, code .msg-ref').count(), 0);
  const wrap = page.locator(row(wide.id) + ' .md-table-wrap');
  assert.equal(await wrap.locator('td').count(), 14);
  assert.equal(await wrap.locator('td').first().innerText(), 'A|B');
  assert.equal(await wrap.locator('td code').innerText(), 'cat a | sort');
  for (const width of [320, 360, 390, 520, 768, 1080]) {
    await page.setViewportSize({ width, height: 844 });
    await page.waitForFunction((w) => window.innerWidth === w, width);
    await wrap.scrollIntoViewIfNeeded();
    assert.ok(
      await wrap.evaluate((el) => {
        el.scrollLeft = el.scrollWidth;
        const outer = document.getElementById('timeline');
        return (
          el.scrollLeft > 0 &&
          outer.scrollWidth <= outer.clientWidth + 1 &&
          document.documentElement.scrollWidth <= innerWidth + 1
        );
      }),
      'only the table may scroll horizontally'
    );
  }
  await page.setViewportSize({ width: 390, height: 844 });
  await wrap.evaluate((el) => {
    el.scrollLeft = 0;
    el.scrollIntoView({ block: 'center' });
  });
  await shot('wide');
  await page.reload();
  await page.waitForSelector(row(marked.id));
  assert.ok(
    await page
      .locator(row(marked.id))
      .evaluate((el) => el.classList.contains('mentions-me') && !el.classList.contains('new-mention'))
  );
  const png = await page.locator(row(marked.id)).screenshot();
  const photo = { name: 'example.png', mimeType: 'image/png', buffer: png };
  const head = page.locator('#msgInput');
  const editor = page.locator('#draftBody textarea');
  await head.fill('请看上图，保留这行。');
  await head.evaluate((el) => el.setSelectionRange(4, 4));
  await page.locator('#filePicker').setInputFiles(photo);
  await page.waitForSelector('.draft-image[data-status="ready"]');
  assert.equal(await head.inputValue(), '请看上图');
  assert.equal(await editor.nth(1).inputValue(), '，保留这行。');
  await editor.nth(1).press('ArrowLeft');
  assert.equal(await page.evaluate(() => document.activeElement.id), 'msgInput');
  await head.press('ArrowRight');
  await editor.nth(1).press('Backspace');
  assert.equal(await head.inputValue(), '请看上图，保留这行。');
  assert.equal(await editor.count(), 1);
  await page.evaluate(() => {
    const send = window.fetch.bind(window);
    let fail = true;
    window.fetch = async (url, o = {}) => {
      if (fail && url.endsWith('/files') && o.method === 'POST') {
        fail = false;
        return new Response(JSON.stringify({ error: 'test' }), { status: 503 });
      }
      return send(url, o);
    };
  });
  await head.fill('这一版请看这里。');
  await page.locator('#filePicker').setInputFiles(photo);
  await page.waitForSelector('[data-retry-upload]');
  assert.ok(await page.isDisabled('#sendBtn'));
  await click('[data-retry-upload]');
  await page.waitForSelector('.draft-image[data-status="ready"]');
  await page.evaluate(() => document.activeElement?.blur());
  assert.ok(await editor.last().evaluate((el) => el.getBoundingClientRect().height > 0),
    'The final image text field stays usable after upload retry');
  await editor.nth(1).fill('第二张保留表格，图片之间留文字。');
  const paste = await editor.nth(1).evaluate((ta, b64) => {
    const data = new DataTransfer();
    const bytes = Uint8Array.from(atob(b64), (x) => x.charCodeAt(0));
    data.items.add(new File([bytes], 'second.png', { type: 'image/png' }));
    const e = new Event('paste', { bubbles: true, cancelable: true });
    Object.defineProperty(e, 'clipboardData', { value: data });
    return !ta.dispatchEvent(e);
  }, png.toString('base64'));
  assert.ok(paste);
  await page.waitForFunction(() => document.querySelectorAll('.draft-image[data-status="ready"]').length === 2);
  await editor.last().fill('最后补一句说明。');
  await editor.last().press('End');
  await page.locator('#filePicker').setInputFiles(photo);
  await page.waitForFunction(() => document.querySelectorAll('.draft-image[data-status="ready"]').length === 3);
  await page.locator('.draft-image [data-remove-upload]').last().click();
  assert.equal(await editor.count(), 3);
  await page.evaluate(() => (location.hash = 'room/atlas/empty'));
  await page.waitForSelector('.empty-state h2');
  assert.equal(await editor.count(), 1);
  await page.evaluate(() => (location.hash = 'room/atlas/main'));
  await page.waitForSelector(row(marked.id));
  assert.equal(await editor.count(), 3);
  assert.equal(await editor.last().inputValue(), '最后补一句说明。');
  await page.reload();
  await page.waitForFunction(() =>
    document.querySelectorAll('.draft-image[data-status="ready"] img').length === 2 &&
    !document.getElementById('sendBtn').disabled
  );
  assert.equal(await editor.count(), 3);
  assert.equal(await editor.last().inputValue(), '最后补一句说明。');
  await shot('mixed-draft');
  const result = page.waitForResponse((r) => r.request().method() === 'POST' && r.url().endsWith('/messages'));
  await click('#sendBtn');
  const msg = await (await result).json();
  assert.deepEqual(
    msg.attachments.map((a) => a.filename),
    ['example.png', 'second.png']
  );
  assert.equal(
    msg.body,
    '这一版请看这里。\n![image](attachment:1)\n第二张保留表格，图片之间留文字。\n![image](attachment:2)\n最后补一句说明。'
  );
  // Response headers can arrive before the composer has handled a successful send.
  await page.waitForFunction(() => !document.getElementById('msgInput').value &&
    !document.querySelector('.room-btn[aria-current="page"] .draft-marker'));
  await page.reload();
  const mixed = page.locator(row(msg.id));
  await mixed.waitFor();
  assert.equal(await head.inputValue(), '');
  assert.equal(await page.locator('.room-btn[aria-current="page"] .draft-marker').count(), 0);
  await mixed.locator('[data-img-state="loaded"]').last().waitFor();
  assert.equal(await mixed.locator('img[data-auth-img]').count(), 2);
  assert.deepEqual(await mixed.locator('img[data-auth-img]').evaluateAll((els) => els.map((e) => e.alt)), ['example.png', 'second.png']);
  assert.deepEqual(await mixed.locator('.md > *').evaluateAll((els) => els.map((e) => e.tagName)), [
    'P',
    'BUTTON',
    'P',
    'BUTTON',
    'P',
  ]);
  await mixed.scrollIntoViewIfNeeded();
  await shot('mixed-sent');
  await mixed.locator('.att-img-btn').first().click();
  await page.waitForSelector('#lightboxDlg[open]');
  await page.keyboard.press('Escape');
  await mixed.locator('.pick-files').click();
  await page.waitForFunction(() => document.querySelectorAll('.file-choice input:checked').length === 2);
  await page.keyboard.press('Escape');

  // Seeing a filtered timeline must not consume regular messages for the same member on another device.
  await click('#filterBtn');
  await click('#filterPopover [data-filter="files"]');
  const outside = await post('Unfiltered message');
  await page.waitForSelector('#newMsgPill:visible');
  await page.waitForTimeout(550);
  assert.equal(await page.locator(row(outside.id)).count(), 0);
  const unread = await fetch(origin + '/api/rooms/' + room + '/messages?advance=false', {
    headers: { Authorization: 'Bearer ' + owner },
  });
  assert.ok((await unread.json()).messages.some(m => m.id === outside.id));
  const read = page.waitForResponse(r => r.url().endsWith('/read') && r.request().method() === 'POST');
  await click('#newMsgPill');
  await page.waitForSelector(row(outside.id));
  assert.equal((await (await read).json()).last_read_id, outside.id);
  await checkOutbox(page, room);
  const customRes = await fetch(origin + '/api/rooms/' + room + '/messages', {
    method: 'POST',
    headers: { Authorization: 'Bearer ' + agent, 'Content-Type': 'application/json' },
    body: JSON.stringify({
      body: '说明\n![桌面截图](attachment:1)\n![手机截图](attachment:2)',
      file_ids: msg.attachments.map((file) => file.id),
    }),
  });
  assert.equal(customRes.status, 201);
  const custom = await customRes.json();
  const customRow = page.locator(row(custom.id));
  // Check the live event before navigating away. Reloading during decode can
  // interrupt WebKit's pending blob loads and hide a broken live render.
  const checkInlineImages = async () => {
    await customRow.locator('.md [data-img-state="loaded"]').nth(1).waitFor();
    assert.deepEqual(await customRow.locator('img[data-auth-img]').evaluateAll(els => els.map(e => e.alt)), ['桌面截图', '手机截图']);
    assert.doesNotMatch(await customRow.innerText(), /attachment:/);
  };
  await checkInlineImages();
  await page.reload();
  await checkInlineImages();
  const galleryRes = await fetch(origin + '/api/rooms/' + room + '/messages', {
    method: 'POST',
    headers: { Authorization: 'Bearer ' + agent, 'Content-Type': 'application/json' },
    body: JSON.stringify({ file_ids: msg.attachments.map(file => file.id) }),
  });
  assert.equal(galleryRes.status, 201);
  const gallery = page.locator(row((await galleryRes.json()).id) + ' .att-gallery');
  await gallery.locator('[data-img-state="loaded"]').nth(1).waitFor();
  assert.deepEqual(await gallery.locator('img').evaluateAll(els => els.map(e => e.alt)), ['example.png', 'second.png']);
  const question = await post('Close this question?', 'ask_human');
  // Explicit UTC timestamps (prose or isolated single backticks, matching @ and #) keep stored text verbatim while showing local time on demand.
  const utcMsg = await post(
    'Window 2026-12-17T22:30Z, `2026-12-17T22:30Z`, and 2026-12-17 08:45:30 UTC; ignore ``2026-12-17T22:30Z``, `at 2026-12-17T22:30Z`, 2026-02-30T10:00Z, 2026-12-17 08:45 UTC+8 and 2026-12-17.'
  );
  const utcRow = page.locator(row(utcMsg.id));
  await utcRow.waitFor();
  assert.deepEqual(
    await utcRow.locator('time.md-utc').evaluateAll((els) => els.map((e) => [e.textContent, e.getAttribute('datetime')])),
    [
      ['2026-12-17T22:30Z', '2026-12-17T22:30:00.000Z'],
      ['2026-12-17T22:30Z', '2026-12-17T22:30:00.000Z'],
      ['2026-12-17 08:45:30 UTC', '2026-12-17T08:45:30.000Z'],
    ]
  );
  assert.deepEqual(
    await utcRow.locator('code').evaluateAll((els) => els.map((e) => e.textContent)),
    ['2026-12-17T22:30Z', 'at 2026-12-17T22:30Z']
  );
  assert.ok((await utcRow.locator('.md').textContent()).includes('2026-12-17T22:30Z'));
  const firstUtc = utcRow.locator('time.md-utc').first();
  await firstUtc.click();
  await page.waitForSelector('#refPreviewPop:not([hidden])');
  const popText = await page.locator('#refPreviewPop').textContent();
  assert.ok(popText.includes('UTC'), 'UTC preview should show numeric UTC offset: ' + popText);
  assert.ok(/\d{2}:\d{2}/.test(popText), 'UTC preview should show 24h local time: ' + popText);
  await page.keyboard.press('Escape');
  assert.equal(await page.locator('#refPreviewPop').isVisible(), false);
  // Whiteboard + open-question copy stays timezone-independent (omits viewer local clock).
  await page.evaluate(() => {
    Object.defineProperty(navigator, 'clipboard', { configurable: true, value: { writeText: async (text) => { window.__copiedBoard = text; } } });
  });
  await click('#togglePanelBtn');
  await page.waitForSelector('#exportBtn:visible');
  await click('#exportBtn');
  await page.waitForFunction(() => typeof window.__copiedBoard === 'string' && window.__copiedBoard.length > 0);
  const copiedBoard = await page.evaluate(() => window.__copiedBoard);
  assert.ok(copiedBoard.includes(`**#${question.id} orbit** Close this question?`), 'board copy should list open question without local clock: ' + copiedBoard);
  assert.ok(!copiedBoard.includes(`**#${question.id} orbit** (`), 'board copy must not insert viewer local timestamp: ' + copiedBoard);
  await click('#closePanelBtn');
  await checkPreviewLifetime(page, origin, room, agent, post);
  await checkResolveRollback(page, question.id);
  assert.deepEqual(errors, []);
  await ctx.close();
}

async function checkPreviewLifetime(page, origin, room, agent, post) {
  console.log('conversation: keyboard scroll, nested board scroll and replaced UTC previews');
  const stamp = '2028-02-29T23:58:30Z';
  const lines = 'Long paragraph\n'.repeat(46) + stamp;
  const popup = page.locator('#refPreviewPop');
  const headers = { Authorization: 'Bearer ' + agent, 'Content-Type': 'application/json' };
  const saveBoard = async content => {
    const endpoint = origin + '/api/rooms/' + room;
    const res = await fetch(endpoint + '/messages?latest=1&limit=1&advance=false', { headers });
    const { room: { board_rev } } = await res.json();
    const saved = await fetch(endpoint + '/board', {
      method: 'PUT', headers, body: JSON.stringify({ content, expected_rev: board_rev }),
    });
    assert.ok(saved.ok);
  };

  // Focus the timestamp from above the fold. The focus scroll must finish before positioning.
  // A question always puts the tools before the body in keyboard order.
  const m = await post(lines, 'ask_human');
  const row = page.locator(`[data-msg-id="${m.id}"]`);
  await row.locator('[data-tools-for]').focus();
  await page.keyboard.press('Tab');
  await page.waitForSelector('time.md-utc:focus[aria-describedby="refPreviewPop"]');
  await popup.waitFor();
  const edited = await fetch(origin + '/api/messages/' + m.id, {
    method: 'PATCH', headers, body: JSON.stringify({ body: 'Window closed' }),
  });
  assert.ok(edited.ok);
  await row.locator('time.md-utc').waitFor({ state: 'detached' });
  await popup.waitFor({ state: 'hidden' });

  await saveBoard(stamp + '\n' + lines);
  await page.click('#togglePanelBtn');
  const note = page.locator('#boardReadView');
  const first = note.locator('.md-utc').first();
  await first.tap();
  await popup.waitFor();
  assert.ok(await note.evaluate(el => { el.scrollTop = el.scrollHeight; return el.scrollTop > 0; }));
  await popup.waitFor({ state: 'hidden' });
  await note.locator('.md-utc').last().tap();
  await popup.waitFor();
  await saveBoard('Updated note');
  await first.waitFor({ state: 'detached' });
  await popup.waitFor({ state: 'hidden' });
  await page.click('#closePanelBtn');
}

async function checkOutbox(page, room) {
  console.log('conversation: slow sends, next draft, independent rooms, lost receipts and retry');
  const send = async (body) => {
    await page.fill('#msgInput', body);
    await page.click('#sendBtn');
  };
  const open = async (name) => {
    await page.evaluate(r => { location.hash = 'room/' + r; }, name);
    await page.waitForFunction(r =>
      document.querySelector('.room-btn[aria-current="page"]')?.dataset.room === r &&
      !document.getElementById('msgInput').readOnly, name);
  };
  const visible = (text) => page.locator('#timelineCol').getByText(text, { exact: true }).waitFor();
  const outbox = page.locator('#outbox .outgoing');
  const later = 'Keep this next draft';
  // Hold only the first POST. Server writes, SSE and all other traffic remain real.
  await page.evaluate(() => {
    const real = window.fetch.bind(window);
    window.fetch = async (url, opts) => {
      if (opts?.method !== 'POST' || !url.endsWith('/messages')) return real(url, opts);
      window.fetch = real;
      await new Promise(resolve => { window.releasePost = resolve; });
      await (await real(url, opts)).text();
      throw new TypeError('Lost receipt after commit');
    };
  });
  await send('Delayed post');
  await page.waitForSelector('#outbox [data-status="sending"]');
  assert.equal(await page.inputValue('#msgInput'), '');
  await send('Queued follow-up');
  await page.waitForSelector('#outbox [data-status="queued"]');
  await page.fill('#msgInput', later);
  await open('boa/main');
  assert.equal(await outbox.count(), 0);
  await send('Independent post');
  await visible('Independent post');
  await open(room);
  assert.equal(await outbox.count(), 2);
  await page.evaluate(() => window.releasePost());
  await visible('Delayed post');
  await visible('Queued follow-up');
  await page.waitForSelector('#outbox:empty', { state: 'attached' });
  assert.equal(await page.inputValue('#msgInput'), later);
  const follow = page.locator('#timelineCol .msg-row.grouped').filter({ hasText: 'Queued follow-up' });
  const followId = await follow.getAttribute('data-msg-id');
  const number = follow.locator('.msg-id-btn');
  assert.equal(await number.innerText(), '#' + followId);

  await page.evaluate(() => {
    const real = window.fetch.bind(window);
    window.fetch = async (url, opts) => {
      if (opts?.method !== 'POST' || !url.endsWith('/messages')) return real(url, opts);
      window.fetch = real;
      throw new TypeError('Offline before commit');
    };
  });
  await send('Offline copy');
  await page.waitForSelector('#outbox [data-status="failed"]');
  const id = await outbox.getAttribute('data-send-id');
  await page.fill('#msgInput', later);
  await page.click('[data-send-action="edit"]');
  assert.equal(await page.inputValue('#msgInput'), later);
  await page.reload();
  await page.waitForSelector('#outbox [data-status="failed"]');
  assert.equal(await outbox.getAttribute('data-send-id'), id);
  // A successful HTTP status alone cannot confirm which send was accepted.
  await page.evaluate(async () => {
    const { state } = await import('/assets/state.js');
    const real = window.fetch.bind(window);
    window.fetch = async (url, opts) => {
      if (opts?.method !== 'POST' || !url.endsWith('/messages')) return real(url, opts);
      window.fetch = real;
      return Response.json({ id: 1, room: state.currentRoom, author: state.me.name }, { status: 201 });
    };
  });
  await page.click('[data-send-action="retry"]');
  await page.waitForSelector('#outbox [data-status="failed"]');
  assert.equal(await outbox.getAttribute('data-send-id'), id);
  const sent = page.waitForResponse(r => r.url().endsWith('/messages') && r.request().method() === 'POST');
  await page.click('[data-send-action="retry"]');
  assert.equal((await (await sent).json()).client_msg_id, id);
  await visible('Offline copy');
  assert.equal(await outbox.count(), 0);
  assert.equal(await page.inputValue('#msgInput'), later);

  // A delayed full refresh can arrive after a new live message.
  await page.evaluate(async () => {
    const { catchUpOpenRoom } = await import('/assets/sync.js');
    const real = window.fetch.bind(window);
    window.fetch = async (url, opts) => {
      if (!String(url).includes('/messages?latest=1')) return real(url, opts);
      window.fetch = real;
      const response = await real(url, opts);
      await new Promise(resolve => { window.releaseRefresh = resolve; });
      return response;
    };
    window.refreshDone = catchUpOpenRoom(true);
  });
  await page.waitForFunction(() => Boolean(window.releaseRefresh));
  await send('Newer than the snapshot');
  await visible('Newer than the snapshot');
  assert.ok(await page.evaluate(() => { window.releaseRefresh(); return window.refreshDone; }));
  assert.equal(await page.locator('#timelineCol').getByText('Newer than the snapshot', { exact: true }).count(), 1);
  // The same follow-up still quotes its own ID after reload and a full refresh.
  await number.click();
  assert.equal((await page.inputValue('#msgInput')).trim(), '#' + followId);
  await page.fill('#msgInput', '');
}

async function checkResolveRollback(page, id) {
  const row = page.locator(`[data-msg-id="${id}"]`);
  await row.locator('[data-action="reply-resolve"]').click();
  const draft = await page.inputValue('#msgInput');
  for (const committed of [false, true]) {
    // A rejection must restore the reply target. A lost response must not reopen a resolved question.
    await page.evaluate(write => {
      const real = window.fetch.bind(window);
      delete window.finishResolve;
      window.fetch = async (url, opts) => {
        if (!String(url).endsWith('/resolve')) return real(url, opts);
        window.fetch = real;
        if (write) await (await real(url, opts)).text();
        await new Promise(resolve => { window.finishResolve = resolve; });
        throw new TypeError('Connection lost');
      };
    }, committed);
    await row.locator('[data-action="ask-more"]').click();
    await page.click('[data-ask-act="resolve-only"]');
    await page.waitForFunction(() => Boolean(window.finishResolve));
    await row.locator('.resolved-details').waitFor();
    if (committed) await page.waitForSelector('#resolvingBar', { state: 'hidden' });
    await page.evaluate(() => { window.finishResolve(); });
    if (committed) {
      assert.equal(await row.locator('.resolved-details').count(), 1);
    } else {
      await row.locator('[data-action="reply-resolve"]').waitFor();
      assert.ok(await page.isVisible('#resolvingBar'));
    }
    assert.equal(await page.inputValue('#msgInput'), draft);
  }
}

async function checkUnreadMentions(browser, origin, { owner, post, request, output }) {
  console.log('conversation: jump across history without reading past an unseen mention');
  const room = 'atlas/mentions';
  const first = await post(room, '@owner First review');
  for (let i = 1; i < 24; i++) await post(room, 'Discussion ' + i);
  const next = await post(room, '@all @owner Second review');
  for (let i = 25; i <= 62; i++) await post(room, 'Discussion ' + i);
  const tail = await post(room, '`@owner` is a quiet reference');
  const page = await browser.newPage({ viewport: { width: 390, height: 844 }, reducedMotion: 'reduce', colorScheme: 'dark' });
  const errors = [];
  page.on('pageerror', e => errors.push(e.message));
  page.on('console', m => { if (m.type() === 'error') errors.push(m.text()); });
  page.setDefaultTimeout(7000);
  const jump = page.locator('#mentionJump');
  const read = () => request('/api/rooms/' + room + '/messages?latest=1&limit=1&advance=false&include=first_unread_mention');
  const ack = id => page.waitForResponse(r => r.url().endsWith('/read') &&
    r.request().method() === 'POST' && r.request().postDataJSON().last_read_id === id);
  const inView = id => page.locator(`#timelineCol [data-msg-id="${id}"]`).evaluate(row => {
    const box = row.getBoundingClientRect();
    const view = document.getElementById('timeline').getBoundingClientRect();
    return box.bottom > view.top && box.top < view.bottom;
  });
  try {
    await page.goto(origin + '/?lang=en#room/' + room);
    await page.fill('#tokenInput', owner);
    await page.click('#loginSubmitBtn');
    await jump.waitFor();
    await page.waitForTimeout(600);
    assert.equal((await read()).first_unread_mention_id, first.id);
    assert.equal(await page.locator(`[data-msg-id="${first.id}"]`).count(), 0);
    await page.fill('#msgInput', 'Keep this draft');
    if (output) await page.screenshot({ path: path.join(output, browser.browserType().name() + '-unread-mention.png') });
    const firstAck = ack(first.id);
    await jump.click();
    await firstAck;
    assert.ok(await inView(first.id));
    const second = (await read()).first_unread_mention_id;
    assert.equal(second, next.id);
    await page.reload();
    await jump.waitFor();
    await page.waitForTimeout(500);
    const finalAck = ack(tail.id);
    await jump.press('Enter');
    await finalAck;
    assert.ok(await inView(second));
    assert.ok(await jump.isHidden());
    assert.equal((await read()).first_unread_mention_id, undefined);
    assert.equal(await page.inputValue('#msgInput'), 'Keep this draft');
    await page.click('#newMsgPill');
    await page.waitForFunction(() => {
      const el = document.getElementById('timeline');
      return el.scrollHeight - el.clientHeight - el.scrollTop < 3;
    });
    assert.deepEqual(errors, []);
  } finally {
    await page.close();
  }
}

async function checkProjectAccess(browser, page, origin, request, memberToken, output) {
  const scope = name => page.locator(`[data-scope="${name}"]`);
  const box = name => page.locator(`#grantMembersChecks input[value="${name}"]`);
  const rules = async () => (await page.inputValue('#tokRoomsInput')).split(', ').filter(Boolean).sort();
  const member = async name => (await request('/api/admin/tokens')).tokens.find(m => m.name === name);
  const change = async name => {
    await page.click(`[data-tok-edit="${name}"]`);
    await page.waitForSelector('#tokenForm');
  };
  const save = async () => {
    await page.click('#saveTokenBtn');
    await page.waitForSelector('#membersHome');
    await page.waitForSelector('#grantRoomToggleBtn:enabled');
  };
  await page.click('#closeIssuedBtn');
  await change('orbit');
  assert.equal(await scope('*').inputValue(), 'write');
  assert.equal(await scope('atlas/*').isDisabled(), true);
  await scope('*').selectOption('');
  await page.click('#saveTokenBtn');
  await page.waitForSelector('#tokenFormErr');
  await scope('*').selectOption('read');
  await scope('atlas/*').selectOption('write');
  assert.deepEqual(await rules(), ['*:read', 'atlas/*']);
  await page.click('#cancelTokenFormBtn');
  assert.deepEqual((await member('orbit')).rooms, ['*']);
  await page.selectOption('#memberProjectFilter', 'studio');
  assert.ok(await page.isVisible('[data-tok-edit="owner"]'), 'global grant included');
  assert.equal(await page.locator('[data-tok-edit="bot-post-only"]').count(), 0);
  assert.equal(await page.locator('#tokensList .member-group').count(), 0);
  await page.fill('#memberSearchInput', '@bot-post-only');
  const row = page.locator('.token-row').filter({has:page.locator('[data-tok-edit="bot-post-only"]')});
  assert.equal(await row.locator('.token-row-acl').innerText(), 'No access');
  assert.ok(!await row.locator('[data-tok-rotate]').isVisible());
  await row.locator('[data-toggle-devices]').click();
  assert.ok(await row.locator('[data-device-join]').isVisible());
  for (const action of ['rotate','revoke']) {
    await row.locator(`[data-tok-${action}]`).click();
    await page.click('#confirmCancelBtn');
  }
  await change('bot-post-only');
  assert.equal(await page.locator('[data-project]').first().getAttribute('data-project'), 'studio');
  assert.ok(await scope('studio/main').isVisible());
  assert.equal(await scope('studio/*').inputValue(), '', 'finding a member does not grant any access');
  await page.click('#cancelTokenFormBtn');
  await page.fill('#memberSearchInput', '');
  await page.click('#newTokenToggleBtn');
  assert.deepEqual(await rules(), ['boa/main:read','studio/*']);
  await page.keyboard.press('Escape');
  await page.waitForSelector('#membersHome');
  await page.selectOption('#memberProjectFilter', '');

  // A second session sees scope and permission changes via SSE, without signing in again.
  const peer = await browser.newPage({ viewport: { width: 1130, height: 780 } });
  const errors = [];
  peer.on('pageerror', e => errors.push(e.message));
  peer.on('console', m => { if (m.type() === 'error') errors.push([m.location().url, m.text().slice(0, 120)]); });
  await peer.goto(origin + '/?lang=en#room/atlas/main');
  await peer.fill('#tokenInput', memberToken);
  await peer.click('#loginSubmitBtn');
  await peer.waitForSelector('#msgInput:not([readonly])');
  await peer.click('#membersFooterBtn');
  assert.equal(await peer.isVisible('#membersAdminSection'), false);
  await peer.keyboard.press('Escape');

  await change('bot-post-only');
  await page.selectOption('#tokAccessSelect', 'read');
  await save();
  await peer.waitForSelector('#msgInput[readonly]', {timeout:9000});
  await peer.evaluate(async () => {
    const {state} = await import('/assets/state.js');
    if (state.me.perms.join() !== 'read') throw Error('Base permissions were not refreshed');
  });
  await change('bot-post-only');
  await page.selectOption('#tokAccessSelect', 'custom');
  await page.check('input[name="tokPerm"][value="post"]');
  await scope('studio/*').selectOption('read');
  await page.fill('#accessSearch', 'review');
  await scope('studio/review').selectOption('write');
  await page.fill('#accessSearch', '');
  assert.equal(await scope('studio/review').inputValue(), 'write');
  const studio = page.locator('[data-project="studio"]');
  assert.match(await studio.innerText(), /Can post in 1 · Read only in 1/);
  await scope('studio/*').selectOption('');
  assert.match(await studio.innerText(), /1 of 2 rooms · Can post/);
  await scope('studio/*').selectOption('read');
  await page.fill('#accessSearch', 'review');
  assert.ok(!await page.isVisible('[data-clear-project="studio"]'), 'never clear a partially displayed project');
  await page.fill('#accessSearch', '');
  await page.click('#accessAdvanced > summary');
  const selected = await rules();
  assert.deepEqual(selected, ['atlas/*','boa/main:read','studio/*:read','studio/review']);
  await page.fill('#tokRoomsInput', [...selected, 'legacy-*'].join(', '));
  await scope('atlas/*').selectOption('read');
  assert.ok((await rules()).includes('legacy-*'));
  if (output) await page.screenshot({path:path.join(output, 'project-access.png')});
  await page.evaluate(() => {
    const real = window.fetch;
    window.fetch = (url, opts) => {
      if (opts?.method !== 'PATCH') return real(url, opts);
      window.fetch = real;
      return Promise.reject(new Error('Simulated offline save'));
    };
  });
  await page.click('#saveTokenBtn');
  await page.waitForSelector('#tokenFormErr');
  assert.equal(await scope('studio/review').inputValue(), 'write');
  assert.deepEqual((await member('bot-post-only')).perms, ['read']);
  await save();
  const updated = await member('bot-post-only');
  assert.deepEqual(updated.rooms.slice().sort(), ['atlas/*:read','boa/main:read','legacy-*','studio/*:read','studio/review']);
  assert.deepEqual(updated.perms, ['read','post']);
  await peer.waitForSelector('#msgInput[readonly]', {timeout:9000});
  await peer.waitForSelector('[data-room="studio/review"]');
  const rooms = (await request('/api/rooms', null, memberToken)).rooms;
  assert.equal(rooms.find(r => r.name === 'studio/main').read_only, true);
  assert.equal(Boolean(rooms.find(r => r.name === 'studio/review').read_only), false);
  const postTo = name => fetch(origin + '/api/rooms/' + name + '/messages', {
    method: 'POST', headers: { Authorization: 'Bearer ' + memberToken, 'Content-Type': 'application/json' },
    body: JSON.stringify({ body: 'Room grant check' }),
  });
  assert.equal((await postTo('studio/main')).status, 403);
  assert.equal((await postTo('studio/review')).status, 201);
  await peer.click('.room-btn[data-room="studio/review"]');
  await peer.waitForSelector('#msgInput:not([readonly])');
  await peer.click('.room-btn[data-room="atlas/main"]');
  await peer.waitForSelector('#msgInput[readonly]');

  await change('bot-post-only');
  await studio.click();
  await page.click('[data-clear-project="studio"]');
  assert.deepEqual(await rules(), ['atlas/*:read','boa/main:read','legacy-*']);
  await page.click('#resetAccess');
  assert.deepEqual(await rules(), updated.rooms.slice().sort());
  await scope('atlas/*').selectOption('');
  await save();
  assert.match(await page.innerText('#memberFeedback'), /Saved @bot-post-only/);
  assert.equal(await page.evaluate(() => document.activeElement.dataset.tokEdit), 'bot-post-only');
  await peer.waitForFunction(() => !document.querySelector('[data-room="atlas/main"]') &&
    location.hash !== '#room/atlas/main', null, {timeout:9000});
  assert.deepEqual(errors, []);
  await peer.close();

  // The batch endpoint edits one explicit grant. A higher grant still applies.
  await page.selectOption('#memberProjectFilter', 'studio');
  await page.click('#grantRoomToggleBtn');
  assert.equal(await page.inputValue('#grantScopeSelect'), 'studio/*');
  assert.ok(await box('owner').isDisabled());
  assert.ok(await box('bot-post-only').isDisabled());
  await page.fill('#grantSearch', '@bot-board-only');
  const preview = page.locator('.grant-member:has(input[value="bot-board-only"]) strong');
  assert.ok(!await preview.isVisible(), 'unchecked members only show current access');
  await page.click('#grantSelectAllBtn');
  assert.ok(await box('bot-board-only').isChecked());
  assert.match(await preview.innerText(), /Read only/);
  await page.fill('#grantSearch', '@new-agent');
  assert.ok(await box('bot-board-only').isVisible(), 'selection stays visible during search');
  await page.selectOption('#grantModeSelect', 'write');
  assert.ok(await box('bot-board-only').isChecked());
  assert.match(await preview.innerText(), /Edit board/);
  await page.selectOption('#grantModeSelect', 'read');
  assert.equal(await page.locator('#grantMembersChecks input:checked').count(), 1);
  await page.fill('#grantSearch', '');
  await page.selectOption('#grantScopeSelect', 'atlas/main');
  assert.equal(await page.locator('#grantMembersChecks input:checked').count(), 0);
  assert.ok(await box('bot-board-only').isDisabled(), 'project already grants the room');
  await page.selectOption('#grantScopeSelect', 'studio/*');
  await box('bot-board-only').check();
  await box('new-agent').check();
  if (output) await page.screenshot({path:path.join(output, 'bulk-access.png')});
  await page.click('#saveGrantBtn');
  await page.waitForSelector('#membersHome');
  assert.ok((await member('bot-board-only')).rooms.includes('studio/*:read'));
  assert.ok((await member('new-agent')).rooms.includes('studio/*:read'));
  const added = page.locator('.token-row').filter({has:page.locator('[data-tok-edit="new-agent"]')});
  assert.equal(await added.locator('.token-row-acl').innerText(), '2 rooms · Read only');

  await page.click('#grantRoomToggleBtn');
  await page.selectOption('#grantModeSelect','revoke');
  await box('new-agent').check();
  await page.click('#saveGrantBtn');
  await page.click('#confirmCancelBtn');
  assert.ok(await box('new-agent').isChecked());
  await page.click('#saveGrantBtn');
  await page.click('#confirmOkBtn');
  await page.waitForSelector('#membersHome');
  assert.deepEqual((await member('new-agent')).rooms, ['atlas/*','boa/main:read']);
  assert.equal(await page.locator('[data-tok-edit="new-agent"]').count(), 0);
  console.log('Project filter, mixed room access, live revocation and scoped bulk grants passed.');
}

async function main() {
  const exe = path.resolve(process.argv[2]);
  assert.ok(fs.statSync(exe).isFile(), 'Pass the path to a freshly built Piin executable');
  const output = process.env.PIIN_UI_REPORT;
  if (output) fs.mkdirSync(output, { recursive: true });
  const root = fs.mkdtempSync(path.join(os.tmpdir(), 'piin-ui-'));
  const socket = net.createServer();
  socket.listen(0, '127.0.0.1');
  await once(socket, 'listening');
  const addr = '127.0.0.1:' + socket.address().port;
  const origin = 'http://' + addr;
  socket.close();
  await once(socket, 'close');
  const token = randomBytes(32).toString('hex');
  const env = Object.fromEntries(Object.entries(process.env).filter(([k]) => !/^PIIN_/i.test(k)));
  const server = spawn(exe, ['serve', '--addr', addr, '--data', root, '--auto-init', '--no-update-check'], {
    cwd: root,
    env: { ...env, PIIN_BOOTSTRAP_OWNER_TOKEN: token },
    stdio: 'ignore',
    windowsHide: true,
  });
  const failures = new Map();
  const pause = (ms) => new Promise((resolve) => setTimeout(resolve, ms));
  let count = 0;
  let browser;
  const request = async (route, body, identity = token, method = 'POST') => {
    const res = await fetch(origin + route, {
      method: body ? method : 'GET',
      headers: { Authorization: 'Bearer ' + identity, 'Content-Type': 'application/json' },
      body: body && JSON.stringify(body),
    });
    if (!res.ok) throw Error(`${route} returned ${res.status}`);
    return res.json();
  };
  try {
    for (let i = 0; i < 100; i++) {
      if (
        await fetch(origin + '/healthz')
          .then((r) => r.ok)
          .catch(() => false)
      )
        break;
      if (server.exitCode !== null || i === 99) throw Error('Local test server did not start');
      await pause(100);
    }
    // Keep fixture content in English so untranslated UI text can be detected.
    const lobby = '/api/rooms/boa/main';
    await request(lobby, { topic: 'Announcements' }, token, 'PATCH');
    const { room: initial } = await request(lobby + '/messages?advance=false');
    await request(lobby + '/board', { content: 'Announcements', expected_rev: initial.board_rev }, token, 'PUT');
    const room = 'atlas/main';
    const longRoom = 'a'.repeat(32) + '/' + 's'.repeat(64);
    const actor = async (name, rooms = ['*']) =>
      (
        await request('/api/admin/tokens', {
          name,
          rooms,
          role: 'agent',
          perms: ['read', 'post', 'board'],
        })
      ).token;
    const agent = await actor('orbit');
    await actor('al');
    const longActor = await actor('l'.repeat(64));
    const reader = await actor('observer', ['atlas/*:read']);
    const create = (name) =>
      request('/api/rooms', { name, topic: 'Daily review of the latest changes and the test plan' });
    for (const name of [room, 'atlas/empty', 'a'.repeat(32) + '/main', longRoom]) await create(name);
    const post = (room, body, kind = 'chat', author = agent) =>
      request(`/api/rooms/${room}/messages`, { body, kind }, author);
    const original = await post(room, 'The preview is ready. I can test the mobile layout next.');
    await post(room, 'I will check the keyboard shortcuts too.');
    await post(
      room,
      '```js\nconst preview = "' +
        'a'.repeat(190) +
        '";\n```\n\n| Platform | Result |\n| --- | --- |\n| Phone | Ready |'
    );
    const q = await post(room, 'Should we keep the existing layout on tablets?', 'ask_human');
    await post(room, 'One more check on #' + original.id + '. ' + 'x'.repeat(180), 'chat', longActor);
    await post(longRoom, 'x'.repeat(240), 'ask_human', longActor);
    const engine = process.env.PIIN_UI_BROWSER || 'chromium';
    const type = { chromium, firefox, webkit }[engine];
    assert.ok(type, 'PIIN_UI_BROWSER must be chromium, firefox or webkit');
    const executablePath = type === chromium ? process.env.AGENT_BROWSER_EXECUTABLE_PATH : undefined;
    browser = await type.launch({ headless: true, executablePath });
    console.log(engine, browser.version());
    const widths = [
      320, 360, 375, 390, 412, 430, 479, 480, 481, 519, 520, 521, 599, 600, 601, 679, 680, 681, 768, 820, 899, 900, 901,
      1024, 1079, 1080, 1081, 1218, 1260, 1261, 1280, 1366, 1440, 1536, 1920, 2560,
    ];
    const sizes = widths.map((w) => [w, w < 380 ? 640 : w <= 900 ? 844 : w <= 1366 ? 768 : 1000]);
    sizes.push([568, 320], [667, 375], [844, 390], [932, 430], [1024, 480], [1280, 540]);
    const fail = (message, loc) => {
      if (!failures.has(message)) failures.set(message, []);
      failures.get(message).push(loc);
    };
    const matrix = async (lang, colorScheme, touch) => {
      const ctx = await browser.newContext({
        locale: lang,
        colorScheme,
        hasTouch: touch,
        isMobile: touch && type !== firefox,
        reducedMotion: 'reduce',
        viewport: { width: 1280, height: 800 },
      });
      const page = await ctx.newPage();
      page.setDefaultTimeout(5000);
      const key = engine + '-' + lang + '-' + colorScheme + (touch ? '-touch' : '');
      page.on('pageerror', (e) => fail('page error ' + e.message, key));
      page.on('console', (m) => {
        if (m.type() === 'error') fail('console ' + m.text().slice(0, 100), key);
      });
      const click = (s) => page.locator(s).click();
      const shot = async (name) => {
        if (!output) return;
        assert.equal(new URL(page.url()).origin, origin);
        assert.equal(await page.inputValue('#tokenInput'), '');
        await page.screenshot({ path: path.join(output, key + '-' + name + '.png'), animations: 'disabled' });
      };
      const examine = async (area, pairs) => {
        for (const [width, height] of pairs) {
          await page.setViewportSize({ width, height });
          // Chromium can update the dynamic viewport one frame after window.innerHeight.
          await page.waitForFunction(
            ([w, h]) => innerWidth === w && innerHeight === h && document.body.clientHeight === h,
            [width, height]
          );
          await page.evaluate(
            () => new Promise((done) => requestAnimationFrame(() => requestAnimationFrame(() => done())))
          );
          const issues = await page.evaluate(inspect, area);
          count++;
          for (const issue of issues) fail(issue, `${key} ${area} ${width}×${height}`);
        }
      };
      const goto = async (hash, selector) => {
        await page.evaluate((value) => (location.hash = value), hash);
        await page.waitForSelector(selector);
      };
      await page.goto(origin + '/?lang=' + lang + '#room/' + room);
      await page.waitForSelector('#loginForm');
      await examine('login', sizes);
      await page.setViewportSize({ width: 568, height: 320 });
      await shot('login');
      await page.fill('#tokenInput', token);
      await click('#loginSubmitBtn');
      await page.waitForSelector(`[data-msg-id="${q.id}"]`);
      await examine('room', sizes);
      if (lang === 'en' && !touch && colorScheme === 'light' && process.argv.includes('--sweep')) {
        await examine(
          'room',
          Array.from({ length: 2241 }, (_, i) => [320 + i, 844])
        );
        console.log('Width sweep completed from 320 through 2560');
      }
      await page.setViewportSize({ width: 390, height: 844 });
      await shot('room');
      await page.setViewportSize({ width: 1080, height: 768 });
      await click('#roomSettingsDetails summary');
      await shot('settings');
      await examine('settings', [
        [1080, 768],
        [1120, 620],
        [1280, 540],
        [1440, 900],
      ]);
      await click('#roomSettingsDetails summary');
      await click('#editBoardBtn');
      await examine('edit', [
        [1080, 768],
        [1280, 540],
        [1440, 900],
      ]);
      await click('#cancelBoardBtn');
      await page.setViewportSize({ width: 390, height: 844 });
      await click('#togglePanelBtn');
      await click('#roomSettingsDetails summary');
      await examine(
        'sheet',
        sizes.filter(([w]) => w < 1080)
      );
      await page.setViewportSize({ width: 844, height: 390 });
      await shot('panel');
      await page.keyboard.press('Escape');
      await page.setViewportSize({ width: 390, height: 844 });
      await click('#mobileNavBtn');
      await page.setViewportSize({ width: 940, height: 760 });
      await page.waitForTimeout(50);
      if (await page.locator('#stage').evaluate((e) => e.inert)) fail('inert stage after navigation resize', key);
      await page.keyboard.press('Escape');
      await page.setViewportSize({ width: 1280, height: 800 });
      await click('#membersFooterBtn');
      await page.waitForSelector('#tokensList .token-row');
      await examine('members', sizes);
      await page.setViewportSize({ width: 320, height: 640 });
      await shot('members');
      await click('#newTokenToggleBtn');
      await click('[data-project="atlas"]');
      await examine('invite', [
        [320, 640],
        [390, 844],
        [600, 760],
        [1280, 800],
      ]);
      await click('#cancelTokenFormBtn');
      await click('#grantRoomToggleBtn');
      await examine('grant', [
        [320, 640],
        [390, 844],
        [568, 320],
        [600, 760],
        [601, 768],
        [1280, 800],
      ]);
      if (lang === 'en') for (const s of await page.evaluate(checkEnglish)) fail('Untranslated UI ' + s, key);
      await click('#cancelGrantFormBtn');
      await page.keyboard.press('Escape');
      await click('#quickSwitchBtn');
      await examine('search', [
        [320, 640],
        [390, 844],
        [568, 320],
        [844, 390],
        [932, 460],
        [1280, 800],
      ]);
      await page.keyboard.press('Escape');
      await goto('room/atlas/empty', '.empty-state');
      await examine('empty', [
        [320, 640],
        [390, 844],
        [1080, 768],
        [1920, 1080],
      ]);
      await goto('overview', '.ov-ask-row');
      await examine('inbox', sizes);
      if (lang === 'en') for (const s of await page.evaluate(checkEnglish)) fail('Untranslated inbox ' + s, key);
      await page.setViewportSize({ width: 390, height: 844 });
      await shot('inbox');
      await goto('room/' + longRoom, '.kind-ask_human');
      await examine('long', sizes);
      await page.setViewportSize({ width: 320, height: 640 });
      await shot('long');
      await ctx.close();
      console.log(key, count, 'screens checked');
    };
    if (!process.argv.includes('--interactions-only')) {
      for (const lang of ['en', 'zh-CN']) {
        for (const color of ['light', 'dark']) {
          for (const touch of [false, true]) await matrix(lang, color, touch);
        }
      }
    }
    await interactions(browser, origin, { owner: token, reader, agent, room, q, original });
    await checkConversation(browser, origin, { owner: token, agent, room, original, output });
    // A handoff can point much further back than the initial 50-message view.
    const targetRoom = 'atlas/empty';
    const first = await post(targetRoom, 'Release decision');
    for (let i = 0; i < 560; i++) await post(targetRoom, 'Subsequent message ' + i);
    await request('/api/rooms/' + targetRoom + '/board', {
      content: `See #${first.id}. Other room: #${original.id}.`, expected_rev: 0
    }, token, 'PUT');
    const boardPage = await browser.newPage({ viewport: { width: 1280, height: 800 } });
    boardPage.setDefaultTimeout(8000);
    boardPage.on('pageerror', e => fail('board error ' + e.message, engine));
    boardPage.on('console', m => { if (m.type() === 'error') fail(m.text().slice(0, 100), engine); });
    await boardPage.goto(origin + '/?lang=en#room/' + targetRoom);
    await boardPage.fill('#tokenInput', reader);
    await boardPage.click('#loginSubmitBtn');
    await boardPage.waitForSelector('#boardReadView .msg-ref');
    assert.ok(await boardPage.isDisabled('#editBoardBtn'));
    assert.match(await boardPage.textContent('#boardMeta'), /Board updated/);
    await boardPage.click(`#boardReadView [data-ref-id="${original.id}"]`);
    await boardPage.waitForSelector('#toast.show');
    assert.equal(await boardPage.locator(`[data-msg-id="${original.id}"]`).count(), 0);
    await boardPage.click(`#boardReadView [data-ref-id="${first.id}"]`);
    await boardPage.waitForSelector(`[data-msg-id="${first.id}"].flash`);
    const followNumber = boardPage.locator('#timelineCol .msg-row.grouped .msg-id-btn').first();
    assert.equal(await followNumber.getAttribute('data-action'), 'copy-link');
    const followId = await followNumber.getAttribute('data-id');
    await boardPage.evaluate(() => {
      Object.defineProperty(navigator, 'clipboard', { value: { writeText: async text => { window.copiedLink = text; } } });
    });
    await followNumber.click();
    assert.equal(await boardPage.evaluate(() => window.copiedLink), origin + '/#room/' + targetRoom + '/' + followId);
    await boardPage.click('#quickSwitchBtn');
    await boardPage.click('#qsRoom');
    await boardPage.fill('#qsInput', 'Subsequent message');
    await boardPage.waitForSelector('#qsMore:visible');
    const ids = () => boardPage.locator('.qs-item-msg').evaluateAll(els => els.map(el => Number(el.dataset.qsJumpMsg)));
    const recent = await ids();
    assert.equal(recent.length, 8);
    await boardPage.click('#qsMore');
    await boardPage.waitForFunction(() => document.querySelectorAll('.qs-item-msg').length === 16);
    const pages = await ids();
    assert.deepEqual(pages.slice(0, 8), recent);
    assert.ok(pages[8] < recent.at(-1));
    assert.equal(await boardPage.locator('.qs-item-msg mark').count(), 16);
    await boardPage.click('#qsQuestions');
    await boardPage.waitForFunction(() => document.getElementById('qsStatus').textContent.includes('No matching'));
    assert.equal((await ids()).length, 0);
    await boardPage.close();
    console.log('Read-only board, cross-room rejection and deep reference passed.');

    await create('studio/main');
    await create('studio/review');
    // Member grouping, search, and honest permission preservation (post-only, board-only, :read + wildcard, admin).
    const postOnlyRes = await request('/api/admin/tokens', {
      name: 'bot-post-only', role: 'agent', rooms: ['atlas/main', 'boa/main:read'], perms: ['read', 'post']
    }, token, 'POST');
    const boardOnlyRes = await request('/api/admin/tokens', {
      name: 'bot-board-only', role: 'agent', rooms: ['atlas/*', 'atlas/empty:read', 'boa/main:read'], perms: ['read', 'board']
    }, token, 'POST');
    const memPage = await browser.newPage({ viewport: { width: 1280, height: 800 } });
    memPage.setDefaultTimeout(8000);
    memPage.on('pageerror', e => fail('members error ' + e.message, engine));
    memPage.on('console', m => { if (m.type() === 'error') fail(m.text().slice(0, 100), engine); });
    await memPage.goto(origin + '/?lang=en#room/' + room);
    await memPage.fill('#tokenInput', token);
    await memPage.click('#loginSubmitBtn');
    await memPage.waitForSelector('#roomsList .room-group');
    if (output) await memPage.screenshot({ path: path.join(output, `${engine}-sidebar-desktop.png`) });
    await memPage.click('#membersFooterBtn');
    await memPage.waitForSelector('#tokensList .member-group');
    const groupKeys = await memPage.locator('#tokensList .member-group').evaluateAll(els => els.map(e => e.dataset.memberGroup));
    assert.equal(groupKeys[0], '__global__', 'Workspace (*) group must sort first');
    assert.ok(groupKeys.includes('proj:atlas'), 'Single-project members with boa/main:read stay under Atlas group');
    const postRowText = await memPage.locator('#tokensList .token-row', { hasText: 'bot-post-only' }).textContent();
    const boardRowText = await memPage.locator('#tokensList .token-row', { hasText: 'bot-board-only' }).textContent();
    assert.match(postRowText, /Custom \(read · post\)/);
    assert.match(boardRowText, /Custom \(read · board\)/);
    if (output) await memPage.screenshot({ path: path.join(output, `${engine}-members-grouped.png`) });
    // Search narrows cleanly and auto-expands matching groups.
    await memPage.fill('#memberSearchInput', 'bot-board-only');
    assert.equal(await memPage.locator('#tokensList .token-row').count(), 1);
    await memPage.fill('#memberSearchInput', 'no-such-handle-xyz');
    assert.equal(await memPage.locator('#tokensList .token-row').count(), 0);
    await memPage.fill('#memberSearchInput', '');
    // Editing post-only member without changing perms must preserve ['read', 'post'] verbatim (no silent board escalation).
    await memPage.click('[data-tok-edit="bot-post-only"]');
    assert.equal(await memPage.inputValue('#tokAccessSelect'), 'custom');
    assert.equal(await memPage.isVisible('#tokCustomPermsWrap'), true);
    const roundTripAccess = async (preset) => {
      const checked = () => memPage.locator('input[name="tokPerm"]:checked').evaluateAll(els => els.map(el => el.value));
      const before = await checked();
      await memPage.selectOption('#tokAccessSelect', preset);
      await memPage.selectOption('#tokAccessSelect', 'custom');
      assert.deepEqual(await checked(), before);
    };
    await roundTripAccess('collab');
    assert.equal(await memPage.isChecked('input[name="tokPerm"][value="board"]'), false);
    await memPage.selectOption('[data-scope="atlas/*"]', 'write');
    await memPage.click('[data-project="atlas"]');
    await memPage.selectOption('[data-scope="atlas/main"]', '');
    assert.equal(await memPage.isDisabled('[data-scope="atlas/main"]'), true, 'project membership covers this room');
    assert.deepEqual((await memPage.inputValue('#tokRoomsInput')).split(', ').sort(), ['atlas/*', 'boa/main:read']);
    await memPage.click('#saveTokenBtn');
    await memPage.waitForSelector('#tokenForm', { state: 'hidden' });
    // Editing board-only member without changing perms must preserve ['read', 'board'] verbatim (no silent post escalation).
    await memPage.click('[data-tok-edit="bot-board-only"]');
    assert.equal(await memPage.inputValue('#tokAccessSelect'), 'custom');
    await roundTripAccess('read');
    assert.equal(await memPage.isChecked('input[name="tokPerm"][value="post"]'), false);
    assert.equal(await memPage.isChecked('input[name="tokPerm"][value="board"]'), true);
    await memPage.uncheck('input[name="tokPerm"][value="board"]');
    await roundTripAccess('collab');
    await memPage.check('input[name="tokPerm"][value="board"]');
    await memPage.click('#saveTokenBtn');
    await memPage.waitForSelector('#tokenForm', { state: 'hidden' });
    // Verify backend ACL still enforces preserved perms (post-only cannot write board; board-only cannot post chat).
    const postBoardRes = await fetch(origin + '/api/rooms/atlas/main/board', {
      method: 'PUT',
      headers: { Authorization: 'Bearer ' + postOnlyRes.token, 'Content-Type': 'application/json' },
      body: JSON.stringify({ content: 'escalated', expected_rev: 0 })
    });
    assert.equal(postBoardRes.status, 403, 'post-only member must still be denied board write after edit');
    const boardPostRes = await fetch(origin + '/api/rooms/atlas/main/messages', {
      method: 'POST',
      headers: { Authorization: 'Bearer ' + boardOnlyRes.token, 'Content-Type': 'application/json' },
      body: JSON.stringify({ body: 'escalated', kind: 'chat' })
    });
    assert.equal(boardPostRes.status, 403, 'board-only member must still be denied chat post after edit');
    // Both invitation paths should resume the session and send replies to the originating room.
    await memPage.evaluate(() => {
      Object.defineProperty(navigator, 'clipboard', { value: { writeText: async text => { window.copied = text; } } });
    });
    await memPage.click('#connectHelp > summary');
    await memPage.click('#copyJoinPromptBtn');
    const deviceGuide = await memPage.evaluate(() => window.copied);
    assert.ok(deviceGuide.includes('piin join ' + origin + ' --project atlas'));
    // New invite defaults to the active project plus read-only announcements.
    await memPage.click('#newTokenToggleBtn');
    assert.equal(await memPage.inputValue('#tokAccessSelect'), 'collab');
    assert.equal(await memPage.isVisible('#tokCustomPermsWrap'), false);
    assert.equal(await memPage.isChecked('#tokAdminCheck'), false);
    await memPage.fill('#tokNameInput', 'new-agent');
    assert.equal(await memPage.inputValue('#tokRoomsInput'), 'atlas/*, boa/main:read');
    await memPage.click('#saveTokenBtn');
    await memPage.click('#copyIssuedPromptBtn');
    const manualGuide = await memPage.evaluate(() => window.copied);
    assert.ok(!manualGuide.includes(await memPage.textContent('#issuedTokenValue')));
    for (const [guide, alias] of [[deviceGuide, ''], [manualGuide, ' --as new-agent']]) {
      assert.ok(guide.includes('piin guide'));
      assert.ok(guide.includes(`piin whoami${alias}\npiin rooms${alias} --json`));
      assert.ok(guide.includes(`piin read${alias} <room> --board --json`));
      assert.ok(guide.includes(`piin wait${alias} --exec --`));
      assert.ok(guide.includes('same room') && guide.includes('Check Piin.'));
    }
    await checkProjectAccess(browser, memPage, origin, request, postOnlyRes.token, output);
    await memPage.close();
    console.log('Member grouping, search, and legacy permission preservation passed.');
    await checkUnreadMentions(browser, origin, { owner: token, post, request, output });
    for (const [message, where] of failures) console.error(message, where.length, where.slice(0, 2).join(' / '));
    if (output)
      fs.writeFileSync(
        path.join(output, engine + '-failures.json'),
        JSON.stringify(Object.fromEntries(failures), null, 2)
      );
    assert.equal(failures.size, 0, 'Unexpected browser regressions');
    console.log('Passed', count, 'layout checks and interaction suite.');
  } finally {
    if (browser) await browser.close();
    if (server.exitCode === null && server.signalCode === null) {
      const done = once(server, 'exit');
      server.kill();
      await done;
    }
    if (
      path.dirname(fs.realpathSync(root)) !== fs.realpathSync(os.tmpdir()) ||
      !/^piin-ui-[a-zA-Z0-9]+$/.test(path.basename(root))
    )
      throw Error('Unexpected temporary directory');
    fs.rmSync(root, { recursive: true, maxRetries: 4 });
  }
}

main().catch((err) => {
  console.error(err.stack);
  process.exitCode = 1;
});
