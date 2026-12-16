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
    grant: '#membersDlg .dlg-inner,#grantRoomForm,.grant-bar,.grant-checks',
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
    members: '#membersDlg .dlg-inner,.connect-strip,.members-admin-head,.token-row,.token-row-actions,.member-devices',
    invite: '#membersDlg .dlg-inner,.token-form-grid,.token-row',
  };
  const check = (issue, ok) => {
    if (!ok) errors.push(issue);
  };
  for (const el of document.querySelectorAll(selectors[area])) {
    if (!el.clientWidth || el.closest('details:not([open])') || getComputedStyle(el).visibility === 'hidden') continue;
    if (el.getBoundingClientRect().right <= 0 || el.getBoundingClientRect().left >= innerWidth) continue;
    check('overflow ' + (el.id || el.classList[0]), el.scrollWidth <= el.clientWidth + 1);
  }
  check('page scroll', document.documentElement.scrollWidth <= innerWidth + 1);
  if (area === 'room') {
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
  if (area === 'login') check('login top clipped', css('.login-card').getBoundingClientRect().top >= 0);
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
    check('whiteboard collapsed', css('#boardReadView').clientHeight >= 44);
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
  await visible('#qsList [role="status"]');
  assert.match(await page.innerText('#qsList'), /failed/i);
  await page.fill('#qsInput', 'preview');
  await visible('.qs-item-msg');
  await page.keyboard.press('ArrowDown');
  await escape();
  console.log('interactions: message prefix, permissions and long names');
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
  await visible('#toast.show');
  assert.equal(await value('#msgInput'), `@orbit #${original.id} `);
  await page.fill('#msgInput', '');
  console.log('interactions: files, long filenames, lightbox, narrow dialogs');
  const png = await page.locator('.stage-head').screenshot();
  await page.locator('#filePicker').setInputFiles([
    { name: 'image1.png', mimeType: 'image/png', buffer: png },
    { name: 'image2.png', mimeType: 'image/png', buffer: png },
    { name: 'sample'.repeat(30) + '.txt', mimeType: 'text/plain', buffer: Buffer.from('test') },
  ]);
  await page.waitForFunction(() => !document.getElementById('sendBtn').disabled);
  await click('#sendBtn');
  await visible('.att-img-frame[data-img-state="loaded"]');
  await resize(320, 640);
  await noOverflow('#timeline,.att-grid,.att-chip');
  await click('#filesBtn');
  await visible('.file-choice');
  await noOverflow('#filesDlg .dlg-inner,#fileChoices,.file-choice');
  await click('.file-choice:has(img) [data-view] >> nth=0');
  await visible('#lightboxDlg');
  await canReach('#lightboxDlg [data-close-dlg]');
  await noOverflow('.lightbox-bar');
  await escape();
  await escape();
  await resize(1280, 800);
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
    const longActor = await actor('l'.repeat(64));
    const reader = await actor('observer', ['atlas/*:read']);
    const create = (name) =>
      request('/api/rooms', { name, topic: 'Daily review of the latest changes and the test plan' });
    for (const name of [room, 'atlas/empty', 'a'.repeat(32) + '/main', longRoom]) await create(name);
    const post = (room, body, kind = 'chat', author = agent) =>
      request(`/api/rooms/${room}/messages`, { body, kind }, author);
    const original = await post(room, 'The preview is ready. I can test the mobile layout next.');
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
      1024, 1079, 1080, 1081, 1280, 1366, 1440, 1536, 1920, 2560,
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
      await examine('invite', [
        [320, 640],
        [390, 844],
        [600, 760],
        [1280, 800],
      ]);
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
      await page.keyboard.press('Escape');
      await click('#quickSwitchBtn');
      await examine('search', [
        [320, 640],
        [390, 844],
        [568, 320],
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
    for (const lang of ['en', 'zh-CN'])
      for (const color of ['light', 'dark']) for (const touch of [false, true]) await matrix(lang, color, touch);
    await interactions(browser, origin, { owner: token, reader, agent, room, q, original });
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
