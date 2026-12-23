// What people and bots write on GitHub, and what an agent answers, as the page shows it. The page is of a pull request
// without a clone: gh is a script that answers for GitHub, with the changed files too.
import assert from 'node:assert/strict';
import { createHash } from 'node:crypto';
import { chmod, mkdir, mkdtemp, rm, writeFile } from 'node:fs/promises';
import os from 'node:os';
import path from 'node:path';
import { after, before, describe, test } from 'node:test';
import { launchBrowser, newPage, NO_BROWSER, requireBinary, settled, startServer, testEnvironment, waitFor } from './helpers.mjs';

const hash = (kind, text) => createHash(kind).update(text).digest('hex');
const blob = text => hash('sha1', `blob ${Buffer.byteLength(text)}\0${text}`);
const HEAD = 'a1b2c3d4'.repeat(5), BASE = 'f'.repeat(40);

// Sixty lines, of which number 42 changes.
const cart = total => Array.from({ length: 60 }, (_, i) => i === 41 ? `    val total = ${total}\n` : `    val line${i + 1} = ${i + 1}\n`).join('');
const before42 = cart('items.sum()'), after42 = cart('items.sumOf { it.price }');
const at = i => after42.split('\n')[i - 1];
const DIFF = `diff --git a/src/Cart.kt b/src/Cart.kt
index ${blob(before42).slice(0, 12)}..${blob(after42).slice(0, 12)} 100644
--- a/src/Cart.kt
+++ b/src/Cart.kt
@@ -41,3 +41,3 @@
 ${at(41)}
-    val total = items.sum()
+${at(42)}
 ${at(43)}
`;
const PATCH = `From ${HEAD} Mon Sep 17 00:00:00 2001
From: Bob <bob@example.com>
Date: Tue, 1 Dec 2026 10:00:00 +0000
Subject: [PATCH] Sum the prices

---
${DIFF}--
2.50.0
`;
const pr = { number: 7, title: 'Sum the prices', body: '', url: 'https://github.com/acme/app/pull/7', author: { login: 'bob' }, state: 'OPEN', isDraft: false,
  baseRefName: 'main', headRefName: 'prices', baseRefOid: BASE, headRefOid: HEAD };

// The HTML as an outline: each element by its name, a link with where it leads, and no more spaces than show.
const OUTLINE = html => {
  const box = document.createElement('div');
  box.innerHTML = html;
  const walk = (node, pre) => {
    if (node.nodeType === 3) return pre ? node.data : node.data.replace(/\s+/g, ' ');
    if (node.nodeType !== 1 || node.localName === 'svg') return '';
    const name = node.localName, inside = [...node.childNodes].map(n => walk(n, pre || name === 'pre')).join('');
    if (name === 'span' || node.className === 'md-table') return inside;
    if (name === 'br') return ' / ';
    const more = name === 'a' ? ` ${node.dataset.goto || node.getAttribute('href')}` : name === 'ol' && node.start !== 1 ? ` ${node.start}` :
      name === 'details' && node.open ? ' open' : node.classList.contains('alert') ? ` ${node.className.replace(/^alert al-/, '')}` : '';
    const text = `${name}${more}[${pre || name === 'pre' ? inside : inside.replace(/ +/g, ' ').trim()}]`;
    return /^(a|b|i|s|code|sub|sup|kbd)$/.test(name) ? text : ` ${text} `;
  };
  return [...box.childNodes].map(n => walk(n)).join('').replace(/ +/g, ' ').trim();
};
// Long enough that the page cuts it, with a fold in the part that shows.
const DESCRIPTION = ['## Why', '', 'Prices are **sums**, see `src/Cart.kt:42` and #12.', '', '<details><summary>Numbers</summary>', '', '| a | b |', '|---|---|', '| 1 | 2 |', '', '</details>', '',
  ...Array.from({ length: 40 }, (_, i) => `${i + 1}. A reason`)].join('\r\n');
const COMMIT = `https://github.com/acme/app/commit/${HEAD}`, IN_FILES = `https://github.com/acme/app/pull/7/files#diff-${hash('sha256', 'src/Cart.kt')}R42`;

// What it's about, the source, and its outline as someone's words on GitHub. Where an agent's answer reads otherwise,
// that follows: a tag is text there, #12 isn't an issue, and a line break in the source is a space.
const CASES = [
  ['headings', '# One\n\n## Two ##\n### Three\nSetext\n---\ntext\n\n---\n\n#no heading', 'h4[One] h4[Two] h5[Three] h4[Setext] p[text] hr[] p[#no heading]'],
  ['emphasis', '**b** *i* ***both*** ~~gone~~ snake_case_name 2 * 3 * 4 **a *b* c** `a*b*`', 'p[b[b] i[i] i[b[both]] s[gone] snake_case_name 2 * 3 * 4 b[a i[b] c] code[a*b*]]'],
  ['escapes, entities and emoji', 'a\\*b\\* &lt;b&gt; &copy; :tada: :nope: \\`x\\`', 'p[a*b* <b> © 🎉 :nope: `x`]'],
  ['line breaks', 'one\ntwo  \nthree\\\nfour', 'p[one / two / three / four]', 'p[one two / three / four]'],
  ['lists', '- a\n  - b\n    - c\n- [x] done\n- [ ] to do\n\n3. three\n4. four', 'ul[li[a ul[li[b ul[li[c]]]]] li[☑ done] li[☐ to do]] ol 3[li[three] li[four]]'],
  ['paragraphs and code in a list', '1. First\n\n   More of it.\n\n   ```js\n   const a = "<b>";\n   ```\n2. Second', 'ol[li[p[First] p[More of it.] pre[const a = "<b>";]] li[Second]]'],
  ['a fence in a list in a quote', '> - a\n>   ```kt\n>   val x = 1\n>\n>   val y = 2\n>   ```\n> - b', 'blockquote[ul[li[a pre[val x = 1\n\nval y = 2]] li[b]]]'],
  ['quotes', '> quoted\nlazily\n>\n> - with a list\n\nafter', 'blockquote[p[quoted / lazily] ul[li[with a list]]] p[after]', 'blockquote[p[quoted lazily] ul[li[with a list]]] p[after]'],
  ['alerts', '> [!WARNING]\n> Careful **now**', 'blockquote warning[b[Warning] p[Careful b[now]]]'],
  ['tables', '| a | b |\n|---|:-:|\n| `x|y` | 1 \\| 2 |\n| short |\n| 1 | 2 | 3 |\n\nafter', 'table[thead[tr[th[a] th[b]]] tbody[tr[td[code[x|y]] td[1 | 2]] tr[td[short] td[]] tr[td[1] td[2]]]] p[after]'],
  ['fences', '```\n<!-- kept --> **not bold**\n```\n\n~~~ts\nconst a = `x`;\n~~~\n\n```\nleft open', 'pre[<!-- kept --> **not bold**] pre[const a = `x`;] pre[left open]'],
  ['indented code', 'text\n\n    code <b>\n\nafter', 'p[text] pre[code <b>] p[after]'],
  ['links', '[t](https://a.example "title") [p](https://a.example/x_(y)) (https://a.example/x_(y)). [r][1] [1] <https://a.example/z>, [no](javascript:alert(1)) [none]\n\n[1]: https://a.example/ref',
    'p[a https://a.example[t] a https://a.example/x_(y)[p] (a https://a.example/x_(y)[https://a.example/x_(y)]). a https://a.example/ref[r] a https://a.example/ref[1] a https://a.example/z[https://a.example/z], no (javascript:alert(1)) [none]]'],
  ['issues and commits', `Fixes #12, acme/other#3, x#12 and \`#13\` in ${HEAD} or ${HEAD.slice(0, 7)}, not 1234567. [Dashboard](../issues/9)`,
    `p[Fixes a https://github.com/acme/app/issues/12[#12], a https://github.com/acme/other/issues/3[acme/other#3], x#12 and code[#13] in a ${COMMIT}[code[a1b2c3d]] or a ${COMMIT}[code[a1b2c3d]], not 1234567. a https://github.com/acme/app/issues/9[Dashboard]]`,
    `p[Fixes #12, acme/other#3, x#12 and code[#13] in ${HEAD} or a1b2c3d, not 1234567. Dashboard (../issues/9)]`],
  ['addresses on GitHub', 'https://github.com/acme/app/pull/7#discussion_r1 https://github.com/acme/other/blob/main/src/Cart.kt#L4-L6 https://github.com/acme/other/blob/main/%FF',
    'p[a https://github.com/acme/app/pull/7#discussion_r1[#7 (comment)] a https://github.com/acme/other/blob/main/src/Cart.kt#L4-L6[acme/other code[src/Cart.kt:4–6] (main)] a https://github.com/acme/other/blob/main/%FF[acme/other code[%FF] (main)]]',
    'p[a https://github.com/acme/app/pull/7#discussion_r1[acme/app#7 (comment)] a https://github.com/acme/other/blob/main/src/Cart.kt#L4-L6[acme/other code[src/Cart.kt:4–6] (main)] a https://github.com/acme/other/blob/main/%FF[acme/other code[%FF] (main)]]'],
  ['files of the change', `\`src/Cart.kt:42\` \`Cart.kt\` [here](src/Cart.kt#L42) \`Other.kt:1\` [diff](${IN_FILES}) [none](docs/none.md)`,
    'p[a src/Cart.kt:42[code[src/Cart.kt:42]] a src/Cart.kt[code[Cart.kt]] a src/Cart.kt:42[here] code[Other.kt:1] a src/Cart.kt:42[diff] none (docs/none.md)]'],
  ['HTML', '<h2>Title</h2>\n<p align="center">mid <b>bold</b><br>H<sub>2</sub>O <kbd>Esc</kbd></p>\n<ul><li>x<ul><li>y</li></ul></li></ul>\n<!-- gone -->`<!-- shown -->` Map<String>',
    'h4[Title] p[mid b[bold] / Hsub[2]O kbd[Esc]] ul[li[x ul[li[y]]]] p[code[<!-- shown -->] Map<String>]',
    'p[<h2>Title</h2> <p align="center">mid <b>bold</b><br>H<sub>2</sub>O <kbd>Esc</kbd></p> <ul><li>x<ul><li>y</li></ul></li></ul> <!-- gone -->code[<!-- shown -->] Map<String>]'],
  ['folds', '<details><summary>Words <b>here</b></summary>\n\n- item\n\n```\n</details>\n```\n</details>\n\n<details open><summary>Open</summary>in</details>\nafter',
    'details[summary[Words b[here]] ul[li[item]] pre[</details>]] details open[summary[Open] p[in]] p[after]',
    'p[<details><summary>Words <b>here</b></summary>] ul[li[item]] pre[</details>] p[</details>] p[<details open><summary>Open</summary>in</details> after]'],
  ['a table in HTML', '<table><tr><th>a</th><th>b</th></tr><tr><td>1<br>2</td><td>\n\n**bold** #12\n\n</td></tr></table>',
    'table[tbody[tr[th[a] th[b]] tr[td[1 / 2] td[b[bold] a https://github.com/acme/app/issues/12[#12]]]]]',
    'p[<table><tr><th>a</th><th>b</th></tr><tr><td>1<br>2</td><td>] p[b[bold] #12] p[</td></tr></table>]'],
  // Nothing is fetched for a picture: it's its words, or a link when someone pasted it.
  ['pictures', '![shot](https://a.example/p.png) <img alt="badge" src="https://a.example/b.svg"> <img src="https://github.com/user-attachments/assets/1-2" width=10> [![ci](https://a.example/ci.svg)](https://a.example/ci)',
    'p[a https://a.example/p.png[shot] badge a https://github.com/user-attachments/assets/1-2[Picture] a https://a.example/ci[ci]]',
    'p[a https://a.example/p.png[shot] <img alt="badge" src="https://a.example/b.svg"> <img src="https://github.com/user-attachments/assets/1-2" width=10> a https://a.example/ci[ci]]'],
  ['footnotes', 'Text[^1] here.\n\n[^1]: The note.', 'p[Textsup[1] here.] p[sup[1] The note.]'],
  ['what would run', '<script>alert(1)</script> <img src=x onerror=alert(1)> <a href="javascript:alert(1)">x</a> <svg onload=alert(1)> [x](https://a.example/"onmouseover=alert(1))',
    'p[<script>alert(1)</script> x (javascript:alert(1)) <svg onload=alert(1)> a https://a.example/"onmouseover=alert(1)[x]]',
    'p[<script>alert(1)</script> <img src=x onerror=alert(1)> <a href="javascript:alert(1)">x</a> <svg onload=alert(1)> a https://a.example/"onmouseover=alert(1)[x]]'],
];

describe('Markdown in the page', { concurrency: false }, () => {
  let browser, folder, env, server, page;

  before(async () => {
    browser = await launchBrowser();
    if (!browser) return;
    await requireBinary();
    folder = await mkdtemp(path.join(os.tmpdir(), 'review-lens-markdown-'));
    const bin = path.join(folder, 'bin'), blobs = { [blob(before42)]: before42, [blob(after42)]: after42 };
    await mkdir(bin);
    const conversation = { viewer: { login: 'carol' }, repository: { pullRequest: { id: 'PR_7', url: pr.url, body: DESCRIPTION, createdAt: '2026-12-01T10:00:00Z', author: pr.author, headRefOid: HEAD,
      pending: { nodes: [] }, reviewThreads: { pageInfo: { hasNextPage: false, endCursor: null }, nodes: [] }, comments: { nodes: [] }, reviews: { nodes: [] } } } };
    await writeFile(path.join(folder, 'github.json'), JSON.stringify({ pr: { ...pr, body: DESCRIPTION }, diff: DIFF, patch: PATCH, blobs, conversation }));
    await writeFile(path.join(bin, 'gh'), `#!${process.execPath}
const fs = require('node:fs'), github = JSON.parse(fs.readFileSync(${JSON.stringify(path.join(folder, 'github.json'))}, 'utf8'));
const [what, how] = process.argv.slice(2);
if (what === 'pr') process.stdout.write(how === 'view' ? JSON.stringify(github.pr) : process.argv.includes('--patch') ? github.patch : github.diff);
else {
  const { query, variables } = JSON.parse(fs.readFileSync(0, 'utf8')), repository = {};
  if (query.includes('reviewThreads')) process.stdout.write(JSON.stringify({ data: github.conversation }));
  else if (query.includes('isTruncated')) {
    for (const [key, id] of Object.entries(variables)) {
      const oid = /^b\\d/.test(key) && Object.keys(github.blobs).find(oid => oid.startsWith(id));
      if (oid) repository[key] = { oid, byteSize: Buffer.byteLength(github.blobs[oid]), isBinary: false, isTruncated: false, text: github.blobs[oid] };
    }
    process.stdout.write(JSON.stringify({ data: { repository } }));
  } else process.exitCode = 1;
}
`);
    await chmod(path.join(bin, 'gh'), 0o755);
    env = { ...testEnvironment(path.join(folder, 'cache')), REVIEW_LENS_ROOTS: folder, PATH: `${bin}:${process.env.PATH}` };
    server = await startServer(null, folder, { change: ['acme/app#7'], env });
  }, { timeout: 60_000 });

  after(async () => {
    if (server) await server.stop();
    if (browser) await browser.close();
    if (folder) await rm(folder, { recursive: true, force: true });
  });

  test('Markdown and GitHub\'s HTML read as they do there, and as an agent\'s answer', { timeout: 60_000 }, async t => {
    if (!browser) return t.skip(NO_BROWSER);
    const page = await newPage(browser, server.url, t);
    const drawn = await page.evaluate(([cases, outline]) => {
      const read = (0, eval)(`(${outline})`);
      return cases.map(([, source]) => [read(lens.githubWords(source)), read(lens.renderMarkdown(source))]);
    }, [CASES, OUTLINE.toString()]);
    for (const [i, [name, , github, answer = github]] of CASES.entries()) {
      assert.equal(drawn[i][0], github, `${name}, on GitHub`);
      assert.equal(drawn[i][1], answer, `${name}, in an answer`);
    }
    // The colours of a fence are the page's own, by the language it names, and a diff has its two.
    assert.deepEqual(await page.evaluate(() => {
      const box = document.createElement('div');
      box.innerHTML = lens.githubWords('```kotlin\nval a = "b"\n```\n\n```diff\n+in\n-out\n same\n```\n\n```constructor\nplain\n```');
      return [...box.querySelectorAll('pre')].map(pre => [...pre.children].map(s => `${s.className}:${s.textContent.trim()}`));
    }), [['sy-k:val', 'sy-s:"b"'], ['add:+in', 'del:-out', 'same:same'], []]);
    // One line of it, for a list or a folded thread: no marks, no quote and no template, and nothing where there are no words.
    assert.deepEqual(await page.evaluate(sources => sources.map(s => lens.githubLine(s)), ['> quoted\n\n**Done** in `a.kt`, see [here](https://a.example)', '<!-- template -->\n\n<details><summary>More</summary>it</details>', '<!-- template -->']),
      ['Done in a.kt, see here', 'More it', '']);
  });

  test('text made to be slow or to get out of its place is neither', { timeout: 60_000 }, async t => {
    if (!browser) return t.skip(NO_BROWSER);
    const page = await newPage(browser, server.url, t);
    const result = await page.evaluate(() => {
      const long = (text, n = 60000) => text.repeat(Math.ceil(n / text.length)).slice(0, n), mark = n => String.fromCharCode(0xE000 + n);
      const sources = ['*', '_a*', '`', '`a', '[', '[a](', '](', '> ', '- ', '<details>', '<img ', '<!--', '|', '| a |\n|---|\n', ' ', ')', 'https://a.example/)', '&amp;', '#1 ', '\\`', '\n\n    a'].map(text => long(text));
      const slow = [];
      for (const source of sources) {
        const from = performance.now();
        const html = lens.githubWords(source);
        lens.githubLine(source);
        const took = performance.now() - from;
        if (typeof html !== 'string' || took > 4000) slow.push([source.slice(0, 12), Math.round(took)]);
      }
      // The characters that hold a finished piece's place can't be written, neither as they are nor as entities.
      const box = document.createElement('div');
      box.innerHTML = lens.githubWords(`${mark(0)}0${mark(2)} &#xE000;0&#xE002; <code>&#57344;0&#57346;</code> \`x\``);
      return { slow, forged: [...box.textContent].filter(c => c < mark(0)).join('') };
    });
    assert.deepEqual(result, { slow: [], forged: '0 0 0 x' });
  });

  test('a description that is cut off shows all of itself when a fold in it opens, and its links lead to the lines', { timeout: 60_000 }, async t => {
    if (!browser) return t.skip(NO_BROWSER);
    const page = await newPage(browser, server.url, t);
    const words = page.locator('#conversation .en.opens .md'), fold = words.locator('details'), more = page.locator('#conversation [data-th="more"]');
    await waitFor(async () => await words.count() === 1, { message: 'the description did not arrive' });
    await settled(page);
    assert.ok(await words.evaluate(md => md.classList.contains('cut')), 'a long description is cut');
    await fold.locator('summary').click();
    assert.deepEqual([await fold.evaluate(d => d.open), await words.evaluate(md => md.classList.contains('cut')), await more.innerText()], [true, false, 'Show less']);
    // What the reader opened stays open when the conversation is drawn again.
    await page.locator('[data-th="refresh"]').click();
    await page.waitForFunction(() => document.querySelector('[data-th="refresh"]:enabled'));
    assert.ok(await fold.evaluate(d => d.open), 'the fold is still open');
    await words.locator('a[data-goto]').click();
    await page.waitForFunction(() => document.querySelector('.r .ln.n[data-nk="n42"]')?.getBoundingClientRect().top > 0);
  });

  test('without a clone, the lines around a change come from GitHub, and each file leads there', { timeout: 60_000 }, async t => {
    if (!browser) return t.skip(NO_BROWSER);
    const page = await newPage(browser, server.url, t);
    const file = page.locator('.file[data-i="0"]');
    assert.equal(await file.locator('.fh a[href]').first().getAttribute('href'), `https://github.com/acme/app/pull/7/files?review-lens=off#diff-${hash('sha256', 'src/Cart.kt')}`);
    assert.equal(await file.locator('.ln.n[data-nk="n1"]').count(), 0);
    const all = file.locator('.hh button[data-x$=":all"]');
    while (await all.count()) await all.first().click();
    assert.deepEqual(await file.locator('.ln.n[data-nk^="n"]').evaluateAll(cells => [cells.length, cells[0].dataset.nk]), [60, 'n1']);
  });
});
