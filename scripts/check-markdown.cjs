// Zero-dependency regression tests for internal/piin/ui/markdown.js.
// Run: node scripts/check-markdown.cjs
const assert = require('node:assert/strict');
const path = require('node:path');
const { pathToFileURL } = require('node:url');

async function main() {
  globalThis.location = { search: '?lang=zh', pathname: '/' };
  globalThis.localStorage = { getItem: () => 'zh' };
  globalThis.document = { documentElement: { lang: 'zh-CN' } };

  const modUrl = pathToFileURL(path.join(__dirname, '..', 'internal', 'piin', 'ui', 'markdown.js')).href;
  const { renderMarkdown, stripMd } = await import(modUrl);
  const opts = {
    resolveMsgRef: (id) => (id === 42 || id === 1 ? { id, loaded: true } : null),
    inlineImage: (idx, alt) => (idx === 0
      ? `<button class="att-img-btn"${alt && alt !== 'image' ? ` data-alt="${alt}"` : ''}>IMG0</button>` : ''),
  };

  // 1. Double-backtick inline code spans preserve literal backticks and never trigger active mentions.
  {
    const html = renderMarkdown('反引号静默引用 `` `@handle` `` 与同房 `` `#42` `` 跨页直达', opts);
    assert.equal(html, '<p>反引号静默引用 <code>`@handle`</code> 与同房 <code>`#42`</code> 跨页直达</p>');
    assert.ok(!html.includes('class="mention"'));
    assert.ok(!html.includes('msg-ref'));
  }

  // 2. Single-backtick isolated refs stay quiet reference / clickable jump; commands stay literal code.
  {
    const html = renderMarkdown('引用 `@codex` 与 `#42` 以及命令 `piin post @codex #42`', opts);
    assert.ok(html.includes('<span class="mention reference"'));
    assert.ok(html.includes('>@codex</span>'));
    assert.ok(html.includes('data-ref-id="42">#42</button>'));
    assert.ok(html.includes('<code>piin post @codex #42</code>'));
  }

  // 3. Glob wildcards, math operators, and snake_case never get eaten into italics.
  {
    const html = renderMarkdown('房间范围 video_understanding/* 和 piik/* 都生效，算式 2 * 3 * 4，变量 foo_bar_baz', opts);
    assert.ok(!html.includes('<em>'));
    assert.ok(html.includes('video_understanding/* 和 piik/*'));
    assert.ok(html.includes('2 * 3 * 4'));
    assert.ok(html.includes('foo_bar_baz'));
  }

  // 4. Bold containing literal star, bold-italic, italic, strikethrough, and Windows paths.
  {
    const html = renderMarkdown('**全局（*）** 与 ***重中之重*** 与 *斜体* 与 ~~废弃~~ 与 video_understanding/* 与 C:\\Users\\_test\\file.txt', opts);
    assert.ok(html.includes('<strong>全局（*）</strong>'));
    assert.ok(html.includes('<strong><em>重中之重</em></strong>'));
    assert.ok(html.includes('<em>斜体</em>'));
    assert.ok(html.includes('<del>废弃</del>'));
    assert.ok(html.includes('video_understanding/*'));
    assert.ok(html.includes('C:\\Users\\_test\\file.txt'));
  }

  // 5. Bare URLs in Chinese prose + balanced parentheses in Wikipedia-style URLs.
  {
    const html = renderMarkdown('地址：https://piin.dev/，实测（https://piin.aiwind.xyz）与 https://en.wikipedia.org/wiki/Attention_(machine_learning) 正常。', opts);
    assert.ok(html.includes('<a href="https://piin.dev/" target="_blank" rel="noopener noreferrer">https://piin.dev/</a>，实测（'));
    assert.ok(html.includes('<a href="https://piin.aiwind.xyz" target="_blank" rel="noopener noreferrer">https://piin.aiwind.xyz</a>）'));
    assert.ok(html.includes('<a href="https://en.wikipedia.org/wiki/Attention_(machine_learning)" target="_blank" rel="noopener noreferrer">https://en.wikipedia.org/wiki/Attention_(machine_learning)</a> 正常。'));
  }

  // 6. Markdown links with balanced parens and inline code inside label; non-http schemes rejected.
  {
    const html = renderMarkdown('看 [`piin.dev`](https://piin.dev/docs_(v1)) 与 [bad](javascript:alert(1)) 与 [bad2](data:text/html,1)', opts);
    assert.ok(html.includes('<a href="https://piin.dev/docs_(v1)" target="_blank" rel="noopener noreferrer"><code>piin.dev</code></a>'));
    assert.equal((html.match(/<a /g) || []).length, 1);
    assert.ok(!html.includes('href="javascript:'));
    assert.ok(!html.includes('href="data:'));

    // Link labels have one target, even when a code span would be interactive on its own.
    const refs = { ...opts, resolveRoomRef: name => ({ name, title: name }) };
    const stamp = '2026-12-17T08:45Z';
    const quoted = ['#42', '#piin/main', stamp].map(text => '`' + text + '`').join(' ');
    const mixed = renderMarkdown('[**See** ' + quoted + '](https://example.org/a_(b)) ' + quoted, refs);
    const [link, after] = mixed.split('</a>');
    assert.ok(link.endsWith('<strong>See</strong> <code>#42</code> <code>#piin/main</code> <code>' + stamp + '</code>'));
    assert.doesNotMatch(link, /<button|<time|tabindex=/);
    assert.match(after, /data-ref-id="42"/);
    assert.match(after, /data-room="piin\/main"/);
    assert.match(after, /<time class="md-utc"/);
    const url = 'https://example.org/?at=`' + stamp + '`';
    for (const sample of [url, '[window](' + url + ')']) {
      const rendered = renderMarkdown(sample, refs);
      assert.ok(rendered.includes('href="' + url + '"'));
      assert.doesNotMatch(rendered, /\u0001|<time/);
    }
    const escaped = renderMarkdown('[`<&>`](https://example.org/`">&`)', refs);
    assert.ok(escaped.includes('href="https://example.org/`&quot;&gt;&amp;`"'));
    assert.ok(escaped.includes('<code>&lt;&amp;&gt;</code>'));
  }

  // 7. Fenced code blocks: c++ with trailing space, 4-backtick outer fence, tilde fence, unclosed fence.
  {
    const h1 = renderMarkdown('```c++ \nint x = 1 < 2;\n```', opts);
    assert.ok(h1.includes('<pre>') && h1.includes('<code>int x = 1 &lt; 2;</code>'));
    const h2 = renderMarkdown('````md\n```sh\necho hi\n```\n````', opts);
    assert.ok(h2.includes('<code>```sh\necho hi\n```</code>'));
    const h3 = renderMarkdown('~~~py\nprint("ok")\n~~~', opts);
    assert.ok(h3.includes('<code>print(&quot;ok&quot;)</code>'));
    const h4 = renderMarkdown('```sh\nunclosed_line', opts);
    assert.ok(h4.includes('<pre>') && h4.includes('<code>unclosed_line</code>'));
  }

  // 8. Nested lists keep parent <ol> continuous (no reset to 1.) + indented code block inside list + nested task.
  {
    const md = [
      '1. 第一项',
      '   - 子项 A',
      '   - 子项 B',
      '   ```sh',
      '   piin rooms',
      '   ```',
      '2. 第二项',
    ].join('\n');
    const html = renderMarkdown(md, opts);
    assert.equal((html.match(/<ol>/g) || []).length, 1, 'Parent <ol> must stay continuous');
    assert.ok(html.includes('<ul><li>子项 A</li><li>子项 B</li></ul>'));
    assert.ok(html.includes('<code>piin rooms</code>'));
    assert.ok(html.includes('<li>第二项</li></ol>'));

    const taskHtml = renderMarkdown('- [x] 主任务\n  - 子说明', opts);
    assert.ok(taskHtml.includes('<li class="md-task done">') && taskHtml.includes('<ul><li>子说明</li></ul></li>'));
  }

  // 9. Multi-line continuous blockquote with nested formatting, h5/h6, and horizontal rule.
  {
    const html = renderMarkdown('> 第一行\n> 第二行\n\n##### 五级标题\n###### 六级标题\n\n---', opts);
    assert.equal((html.match(/<blockquote>/g) || []).length, 1);
    assert.ok(html.includes('<blockquote><p>第一行<br>第二行</p></blockquote>'));
    assert.ok(html.includes('<h5>五级标题</h5><h6>六级标题</h6><hr>'));
  }

  // 10. Pipe tables with escaped pipes and multi-backtick pipes inside cells.
  {
    const md = '| Col A | Col B |\n| --- | --- |\n| `` `a | b` `` | x \\| y |';
    const html = renderMarkdown(md, opts);
    assert.ok(html.includes('<td><code>`a | b`</code></td><td>x | y</td>'));
  }

  // 11. Mixed inline image paragraphs preserve exact element structure.
  {
    const html = renderMarkdown('第一段\n![image](attachment:1)\n第二段', opts);
    assert.equal(html, '<p>第一段</p><button class="att-img-btn">IMG0</button><p>第二段</p>');
  }

  // 12. Attachment images accept descriptive alt text and pass it to the image renderer.
  {
    const html = renderMarkdown('说明\n![桌面端截图](attachment:1)\n结尾', opts);
    assert.equal(html, '<p>说明</p><button class="att-img-btn" data-alt="桌面端截图">IMG0</button><p>结尾</p>');
    assert.equal(stripMd('说明\n![桌面端截图](attachment:1)\n结尾'), '说明 [图片] 结尾');
    for (const literal of ['正文 ![图](attachment:1)', '![图](attachment:0)', '![开头\n中间说明\n![图](attachment:1)']) {
      assert.ok(stripMd(literal).includes(literal.split('\n')[0]));
    }
    assert.equal(stripMd('`![图](attachment:1)`'), '![图](attachment:1)');
  }

  // 13. XSS & control-character placeholder spoofing neutralization.
  {
    const html = renderMarkdown('<img src=x onerror=alert(1)> \u0001TK0\u0001 `<b>code</b>`', opts);
    assert.ok(!html.includes('<img'));
    assert.ok(!html.includes('<b>'));
    assert.ok(html.includes('&lt;img src=x onerror=alert(1)&gt;'));
    assert.ok(html.includes('<code>&lt;b&gt;code&lt;/b&gt;</code>'));
  }

  // 14. stripMd handles double-backticks, wildcards, bold with stars, and multi-line/quoted/tilde/unclosed fences cleanly.
  {
    const plain = stripMd('**全局（*）** 反引号 `` `@handle` `` 与 video_understanding/* 和 piik/*');
    assert.equal(plain, '全局（*） 反引号 `@handle` 与 video_understanding/* 和 piik/*');

    const twoLine = stripMd('前文\n```sh\nline1\nline2\n```\n后文');
    assert.equal(twoLine, '前文 [code] 后文');

    const nestedFence = stripMd('说明\n````md\n```sh\n@all\n```\n````\n结束');
    assert.equal(nestedFence, '说明 [code] 结束');

    const quotedFence = stripMd('> 引用\n> ~~~\n> a\n> b\n> ~~~\n尾注');
    assert.equal(quotedFence, '引用 [code] 尾注');

    const unclosed = stripMd('开头\n```js\nline1\nline2');
    assert.equal(unclosed, '开头 [code]');

    // Quote-depth boundaries: leaving a blockquote ends an unclosed fence; deeper quote cannot close an outer fence.
    const qExit = '> ~~~\n> @example\n@alex';
    assert.equal(stripMd(qExit), '[code] @alex');
    const qExitHtml = renderMarkdown(qExit, opts);
    assert.ok(qExitHtml.includes('<code>@example</code>') && qExitHtml.includes('<span class="mention">@alex</span>'));

    const qInner = '~~~\n> ~~~\n@sample\n~~~\n@alex';
    assert.equal(stripMd(qInner), '[code] @alex');
    const qInnerHtml = renderMarkdown(qInner, opts);
    assert.ok(qInnerHtml.includes('&gt; ~~~\n@sample') && qInnerHtml.includes('<span class="mention">@alex</span>'));

    // Inline code spans never cross line breaks (matches renderInline and Go mention extraction).
    const sepLines = '` @alex\n@bob `';
    assert.equal(stripMd(sepLines), '` @alex @bob `');
    const sepLinesHtml = renderMarkdown(sepLines, opts);
    assert.ok(!sepLinesHtml.includes('<code>'));
    assert.ok(sepLinesHtml.includes('<span class="mention">@alex</span>') && sepLinesHtml.includes('<span class="mention">@bob</span>'));
  }

  // 15. Unified @ and # parsing: casing, trailing punctuation, CJK/slash adjacency, URLs/emails, member filtering, room refs, external PR/CSS guards.
  {
    const richOpts = {
      resolveMsgRef: (id) => (id === 1 || id === 42 ? { id, loaded: true } : id === 10 ? { id, loaded: false } : null),
      resolveRoomRef: (slug) => (slug === 'piin/main' ? { name: 'piin/main', title: 'Piin / main' } : null),
      knownMentions: new Set(['all', 'owner', 'codex', 'antigravity']),
    };

    const mHtml = renderMarkdown(
      'Thanks @Codex. Ask @owner... 找@antigravity看看，@codex/@ALL，别碰 alice@codex.dev 和 https://github.com/@owner/repo 以及 @media `@media` `@Codex`',
      richOpts
    );
    assert.ok(mHtml.includes('<span class="mention">@Codex</span>.'));
    assert.ok(mHtml.includes('<span class="mention">@owner</span>...'));
    assert.ok(mHtml.includes('找<span class="mention">@antigravity</span>看看'));
    assert.ok(mHtml.includes('<span class="mention">@codex</span>/<span class="mention">@ALL</span>'));
    assert.ok(mHtml.includes('alice@codex.dev'));
    assert.ok(mHtml.includes('href="https://github.com/@owner/repo"'));
    assert.ok(!mHtml.includes('<span class="mention">@media</span>'));
    assert.ok(mHtml.includes('<code>@media</code>'));
    assert.ok(mHtml.includes('<span class="mention reference"') && mHtml.includes('>@Codex</span>'));

    const over64 = '@' + 'a'.repeat(65);
    const overHtml = renderMarkdown('Too long ' + over64, { resolveMsgRef: richOpts.resolveMsgRef });
    assert.ok(!overHtml.includes('class="mention"'));

    const refHtml = renderMarkdown(
      '看 #1/#42 和 ##42 和 PR #10 和 color: #42 和 background-color: #123456; 和 #piin/main. 和 `#piin/main` 和 #unknown/room',
      richOpts
    );
    assert.ok(refHtml.includes('data-ref-id="1">#1</button>/<button type="button" class="msg-ref" data-action="jump-ref" data-ref-id="42">#42</button>'));
    assert.ok(refHtml.includes('##42') && !refHtml.includes('#<button type="button" class="msg-ref" data-action="jump-ref" data-ref-id="42">#42</button>'));
    assert.ok(refHtml.includes('PR #10') && !refHtml.includes('data-ref-id="10"'));
    assert.ok(refHtml.includes('color: #42'));
    assert.ok(refHtml.includes('background-color: #123456;'));
    assert.equal((refHtml.match(/data-action="jump-room" data-room="piin\/main"/g) || []).length, 2);
    assert.ok(refHtml.includes('#unknown/room') && !refHtml.includes('data-room="unknown/room"'));

    // Fullwidth, backslash escape parity, trailing hyphen, npm scoped pkg, paths, adjacent refs/mentions, link label, HTML entity & overflow ID.
    const allOpts = { resolveMsgRef: (id) => ({ id, loaded: true }) };
    const extractFromHtml = (md) => {
      const h = renderMarkdown(md, allOpts);
      const mentions = [];
      const seen = new Set();
      for (const m of h.matchAll(/<span class="mention">@([^<]+)<\/span>/g)) {
        const k = m[1].toLowerCase();
        if (!seen.has(k)) { seen.add(k); mentions.push(k); }
      }
      const refs = [...h.matchAll(/data-action="jump-ref" data-ref-id="(\d+)"/g)].map(m => Number(m[1]));
      return { mentions, refs };
    };
    assert.deepEqual(extractFromHtml('请＠SampleAgent，核对＃42。'), { mentions: ['sampleagent'], refs: [42] });
    assert.deepEqual(extractFromHtml('\\@all \\＠sampleagent \\＃42'), { mentions: [], refs: [] });
    assert.deepEqual(extractFromHtml('\\\\@sampleagent \\\\#42'), { mentions: ['sampleagent'], refs: [42] });
    assert.deepEqual(extractFromHtml('@ivy-dev- @all-'), { mentions: ['ivy-dev-', 'all-'], refs: [] });
    assert.deepEqual(extractFromHtml('npm install @sampleagent/ui /users/@sampleagent docs/#42 foo#42 C#8 &#42;'), { mentions: [], refs: [] });
    assert.deepEqual(extractFromHtml('@sampleagent#42#8 #1@ivy.dev @codex@owner'), { mentions: ['sampleagent', 'ivy.dev', 'codex', 'owner'], refs: [42, 8, 1] });
    assert.deepEqual(extractFromHtml('[@sampleagent #42](https://piin.dev/a/#8)'), { mentions: ['sampleagent'], refs: [] });
    assert.deepEqual(extractFromHtml('<https://example.org/@all#42>，HTTPS://example.org/@all#8 @sampleagent'), { mentions: ['sampleagent'], refs: [] });
    assert.deepEqual(extractFromHtml('#42abc #0 #01 #9007199254740992'), { mentions: [], refs: [] });

    // Exact dot-ending member match takes priority over stripping trailing sentence dots (#1714).
    const dotMemberOpts = { knownMentions: new Set(['all', 'all.', 'codex']) };
    const dotHtml = renderMarkdown('Ping @all. and @all... and @codex.', dotMemberOpts);
    assert.ok(dotHtml.includes('<span class="mention">@all.</span> and <span class="mention">@all.</span>.. and <span class="mention">@codex</span>.'));
  }

  // 16. A UTC preview annotates explicit instants in prose or isolated single backticks (parity with @ and #), keeping the original text.
  {
    const stamp = '2028-02-29T23:58:30.123Z';
    const labels = md => [...renderMarkdown(md, opts).matchAll(/<time class="md-utc" datetime="([^"]+)" tabindex="0">([^<]+)<\/time>/g)]
      .map(m => [m[1], m[2]]);
    assert.deepEqual(labels('开始（**' + stamp + '**），结束 2028-03-01 00:05 UTC，以及 `' + stamp + '` 和 `2028-03-01 00:05 UTC`。'), [
      [stamp, stamp], ['2028-03-01T00:05:00.000Z', '2028-03-01 00:05 UTC'],
      [stamp, stamp], ['2028-03-01T00:05:00.000Z', '2028-03-01 00:05 UTC'],
    ]);
    for (const sample of [
      '2027-02-29T12:00Z', '2028-02-30T12:00Z', '2028-02-29T24:00Z', '2028-02-29T23:60Z',
      '2028-02-29', '2028-02-29T23:58', '2028-02-29 23:58 UTC+8', '2028-02-29 23:58 UTC-05',
      'id_' + stamp, stamp + '_part', 'https://example.org/?ts=' + stamp,
      '[' + stamp + '](https://example.org/)', '``' + stamp + '``', '`` `' + stamp + '` ``',
      '`at ' + stamp + '`', '`2028-02-30T12:00Z`', '~~~\n' + stamp + '\n~~~',
    ]) assert.deepEqual(labels(sample), [], sample);
  }

  console.log('ALL MARKDOWN PARSER TESTS PASSED (16 suites)');
}

main().catch((err) => {
  console.error(err);
  process.exit(1);
});
