import assert from 'node:assert/strict';
import { execFile } from 'node:child_process';
import { mkdir, mkdtemp, rm, symlink, writeFile } from 'node:fs/promises';
import os from 'node:os';
import path from 'node:path';
import { after, before, test } from 'node:test';
import { pathToFileURL } from 'node:url';
import { promisify } from 'node:util';
import { launchBrowser, NO_BROWSER, runLens, settled, startServer, testEnvironment } from './helpers.mjs';

const exec = promisify(execFile);
let browser, folder, repo, report, reading;
const git = (...args) => exec('git', ['-C', repo, '-c', 'commit.gpgsign=false', '-c', 'core.hooksPath=/dev/null', ...args]);
const write = (name, body) => writeFile(path.join(repo, name), body);
const lines = (n, line) => Array.from({length: n}, (_, i) => line(i + 1) + '\n').join('');

// A page of the change from one set of files to another, in a repository of its own. A {link} makes a symbolic link.
async function pageOf(name, base, next) {
  const dir = path.join(folder, name);
  const run = (...args) => exec('git', ['-C', dir, '-c', 'commit.gpgsign=false', '-c', 'core.hooksPath=/dev/null', ...args]);
  const commit = async (files, message) => {
    for (const [file, body] of Object.entries(files)) {
      const at = path.join(dir, file);
      await mkdir(path.dirname(at), {recursive: true});
      await rm(at, {force: true});
      await (typeof body === 'string' ? writeFile(at, body) : symlink(body.link, at));
    }
    await run('add', '-A');
    await run('commit', '-qm', message);
  };
  await mkdir(dir);
  await run('init', '-q', '-b', 'main');
  await run('config', 'user.email', 'test@example.invalid');
  await run('config', 'user.name', 'Test');
  await run('remote', 'add', 'origin', 'https://github.com/acme/mobile-app.git');
  await commit(base, 'Base');
  await run('checkout', '-qb', 'feature');
  await commit(next, 'Change');
  return makePage(name);
}

// The page of that repository as it is now, in the same file each time.
async function makePage(name) {
  const output = path.join(folder, name + '.html');
  await runLens(['--repo', path.join(folder, name), 'main...feature', '--no-gh', '--no-open', '--top', '0', '-o', output],
    {env: testEnvironment(path.join(folder, 'cache'))});
  return pathToFileURL(output).href;
}

before(async () => {
  browser = await launchBrowser();
  if (!browser) return;
  folder = await mkdtemp(path.join(os.tmpdir(), 'lens-flow-'));
  repo = path.join(folder, 'repo');
  await mkdir(path.join(repo, 'docs'), {recursive: true});
  await git('init', '-q', '-b', 'main');
  await git('config', 'user.email', 'test@example.invalid');
  await git('config', 'user.name', 'Test');
  await write('a.txt', 'before\n');
  await git('add', '-A');
  await git('commit', '-qm', 'Base');
  await git('checkout', '-qb', 'feature');
  await write('a.txt', 'first version\n');
  await write('docs/b.md', 'Read the new guide.\n');
  await write('docs/c.md', 'An example.\n');
  await write('storage.ts', 'export function save(token) {\n  if (!token) throw new Error("Missing token");\n  return fetch("/login");\n}\n');
  await git('add', '-A');
  await git('commit', '-qm', 'First pass');
  const output = path.join(folder, 'report.html');
  await runLens(['--repo', repo, 'main...feature', '--no-gh', '--no-open', '-o', output],
    {env: testEnvironment(path.join(folder, 'cache'))});
  report = pathToFileURL(output).href;
  const remark = n => n % 10 ? '' : ' // ' + 'a remark that wraps '.repeat(20);
  reading = await pageOf('reading', {
    'index.ts': 'export const outer = 1;\n',
    'src/index.ts': 'export const inner = 1;\n',
    'src/long.ts': lines(500, n => `const a${n} = ${n};${remark(n)}`),
    'src/gap.ts': lines(200, n => `const b${n} = ${n};`),
    'src/spaces.ts': lines(30, n => `  step${n}();`),
    'src/label.ts': 'export const plain = 1;\n',
    'docs/100%.md': 'Before.\n',
    'C#/what?.md': 'Before.\n',
    'app/(authenticated-dashboard-and-settings)/page.ts': 'export const page = 1;\n',
    'tool': 'echo before\n',
  }, {
    'index.ts': 'export const outer = 2;\n',
    'src/index.ts': 'export const inner = 2;\n',
    'src/long.ts': lines(500, n => `const a${n} = ${n % 2 ? n : n + 1};${remark(n)}`),
    'src/gap.ts': lines(200, n => n === 20 || n === 180 ? `if (b${n - 1}) throw new Error("no");` : `const b${n} = ${n};`),
    'src/spaces.ts': lines(30, n => n === 8 ? '  if (!user) throw new Error("no user");' : n > 10 && n < 21 ? `    step${n}();` : `  step${n}();`),
    'src/label.ts': 'export const plain = 1;\nexport const city = "İİİ needle"; // needle\n',
    'docs/100%.md': 'After.\n',
    'C#/what?.md': 'After, with a needle.\n',
    'app/(authenticated-dashboard-and-settings)/page.ts': 'export const page = 2;\n',
    'tool': {link: 'src/index.ts'},
  });
});
after(async () => {
  await browser?.close();
  if (folder) await rm(folder, {recursive: true, force: true});
});

async function fresh(t, url = report) {
  const page = await browser.newPage({viewport: {width: 1024, height: 768}});
  const errors = [];
  page.on('pageerror', e => errors.push(e.message));
  t.after(async () => { await page.close(); assert.deepEqual(errors, []); });
  await page.goto(url);
  await page.waitForFunction(() => typeof lens !== 'undefined');
  await settled(page);
  return page;
}

test('the first screen shows the most important file, with an expandable overview and working display menu', async t => {
  if (!browser) return t.skip(NO_BROWSER);
  const page = await fresh(t);
  assert.equal(await page.locator('#tree .tr.cur .nm').innerText(), 'storage.ts');
  assert.ok((await page.locator('#files .r').first().boundingBox()).y < 400);
  assert.equal(await page.locator('.ov-body').count(), 0);
  assert.equal(await page.locator('.ov-head .hist .b').count(), 10);
  await page.locator('[data-ov]').click();
  assert.ok(await page.locator('.ov-body').isVisible());
  await page.locator('[data-ov]').click();
  await page.locator('#display-btn').click();
  const heat = page.locator('#heat-seg button');
  assert.deepEqual(await heat.allInnerTexts(), ['Strip', 'Lines', 'Off']);
  await heat.nth(1).click();
  assert.deepEqual([await page.evaluate(() => lens.S.heat), await heat.nth(1).getAttribute('aria-pressed')], ['full', 'true']);
  await page.getByRole('button', {name:'Scores', exact:true}).click();
  assert.ok(await page.evaluate(() => lens.S.nums));
  await page.keyboard.press('Escape');
  await page.keyboard.press('n');
  assert.match(await page.locator('#focus-pos').innerText(), /^Stop 1 of \d+/);
  await page.keyboard.press('Shift+n');
  const count = await page.evaluate(() => lens.state().stops);
  assert.equal(await page.locator('#focus-pos').innerText(), 'Stop ' + count + ' of ' + count);
});

test('a selected line wins over the first card on screen, even when the last file cannot scroll to the top', async t => {
  if (!browser) return t.skip(NO_BROWSER);
  const page = await fresh(t);
  await page.evaluate(() => lens.run({do: 'set', sort: 'path', group: 'none', threshold: 40}));
  await page.keyboard.press('g');
  await settled(page);
  await page.keyboard.press('n');
  await settled(page);
  const target = await page.evaluate(() => lens.state().selected.path);
  assert.equal(target, 'storage.ts');
  assert.equal(await page.locator('#tree .tr.cur .nm').innerText(), target);
  await page.keyboard.press('r');
  assert.equal(await page.locator('#tree .seen .nm').innerText(), target);
  assert.equal(await page.locator('#summary-dialog').isVisible(), false);
  assert.equal(await page.locator('#tree .tr.cur .nm').innerText(), 'a.txt');
  await page.locator('#hide-reviewed').check();
  assert.match(await page.locator('#progress').innerText(), /1 of 4 files viewed/);
  await page.locator('#hide-reviewed').blur();
  await page.keyboard.press('r');
  assert.match(await page.locator('#progress').innerText(), /2 of 4 files viewed/);
  assert.equal(await page.evaluate(() => lens.shown.length), 2);
});

test('deferred files survive reload and filters, and completion counts the full report', async t => {
  if (!browser) return t.skip(NO_BROWSER);
  const page = await fresh(t);
  await page.keyboard.press('l');
  await page.reload();
  await page.locator('.tr .tick.later').waitFor();
  await page.evaluate(() => lens.run({do: 'filter', inc: {rev: ['later']}}));
  assert.deepEqual(await page.evaluate(() => lens.shown.map(f => f.path)), ['storage.ts']);
  await page.keyboard.press('r');
  assert.equal(await page.locator('#summary-title').innerText(), 'Review summary');
  assert.match(await page.locator('#summary-body').innerText(), /3 remaining/);
  assert.equal(await page.locator('.tr .tick.later').count(), 0);
  await page.getByText('Continue review', {exact: true}).click();
  await page.locator('#hide-reviewed').check();
  await page.locator('#hide-reviewed').blur();
  for (let i = 0; i < 3; i++) await page.keyboard.press('r');
  assert.equal(await page.locator('#summary-title').innerText(), 'All files viewed');
  assert.match(await page.locator('#progress').innerText(), /4 of 4 files viewed/);
  assert.ok(await page.locator('#empty').isHidden());
  await page.keyboard.press('Escape');
  assert.ok(await page.locator('#completion').isVisible());
});

test('a saved review point compares Git trees after a restart, including a fully reverted file', async t => {
  if (!browser) return t.skip(NO_BROWSER);
  let server = await startServer(repo, folder);
  t.after(async () => server.stop());
  const first = await fresh(t, server.url);
  const saved = first.waitForResponse(r => r.url().endsWith('/api/state') && r.ok());
  await first.locator('.file.cur [data-act=later]').click();
  await first.locator('#progress [data-summary]').click();
  await first.locator('[data-summary-action=save]').click();
  await first.getByText(/Review point saved at/).waitFor();
  await saved;
  await first.close();
  await server.stop();

  await write('a.txt', 'before\n');
  await write('storage.ts', 'export function save(token) {\n  if (!token) return null;\n  return fetch("/login");\n}\n');
  await git('commit', '-qam', 'Recover on missing token and revert a.txt');
  server = await startServer(repo, folder);
  const page = await fresh(t, server.url);
  await page.locator('#since-review').click();
  const comparison = page.frameLocator('#since-content iframe');
  await comparison.locator('#tree .tr.leaf').first().waitFor();
  const paths = await comparison.locator('#tree .tr.leaf .nm').allTextContents();
  assert.deepEqual(paths.sort(), ['a.txt', 'storage.ts']);
  assert.match(await comparison.locator('.r.d .cd').allTextContents().then(lines => lines.join(' ')), /first version/);
  assert.ok(await comparison.locator('#chat-btn').isHidden());
  await page.locator('#since-close').click();
  assert.equal(await page.evaluate(() => lens.files.length), 3);
  assert.ok(await page.locator('#tree .tick.later').isVisible());
  await page.locator('#since-content iframe').waitFor({state: 'detached'});
  for (let i = 0; i < 3; i++) await page.keyboard.press('r');
  await page.getByText(/Review point saved at/).waitFor();
  assert.ok(await page.locator('#since-review').isHidden());
});

// The top of a line of the new file on the screen, or null when it isn't drawn.
const lineTop = (page, file, n) => page.evaluate(([file, n]) => {
  const f = lens.files.find(f => f.path === file);
  return document.querySelector(`#file-${f.i} .ln[data-nk="n${n}"]`)?.getBoundingClientRect().top ?? null;
}, [file, n]);
const goto = async (page, file, line) => {
  await page.evaluate(([path, line]) => lens.run({do: 'goto', path, line}), [file, line]);
  await settled(page);
};
const currentFile = page => page.locator('#files .file.cur .path').getAttribute('title');
const reload = async page => {
  await page.reload();
  await page.waitForFunction(() => typeof lens !== 'undefined');
  await settled(page);
};
const cardOf = async (page, file) => page.locator('#file-' + await page.evaluate(file => lens.files.find(f => f.path === file).i, file));
const scrolled = page => page.locator('#main').evaluate(main => main.scrollTop);

test('hidden whitespace opens in one click, and a note, a mark and a search hit in it show', async t => {
  if (!browser) return t.skip(NO_BROWSER);
  const page = await fresh(t, reading);
  const open = async () => {
    await page.evaluate(() => lens.run({do: 'set', hideWhitespace: true, fold: false}));
    await goto(page, 'src/spaces.ts', 8);
  };
  await open();
  const folds = (await cardOf(page, 'src/spaces.ts')).locator('.fold').filter({hasText: 'Whitespace-only'});
  const shown = async n => await lineTop(page, 'src/spaces.ts', n) != null;
  assert.equal(await folds.count(), 1);
  await folds.click();
  assert.equal(await folds.count(), 0);
  assert.ok(await shown(11) && await shown(20));

  await reload(page);
  await open();
  assert.equal(await shown(15), false);
  await page.evaluate(() => lens.run({do: 'note', path: 'src/spaces.ts', line: 15, text: 'Why deeper?'}));
  assert.ok(await shown(15));
  await page.evaluate(() => lens.run({do: 'lens', name: 'Deeper', lines: [{path: 'src/spaces.ts', line: 18}]}));
  assert.ok(await shown(18));
  assert.equal(await shown(12), false);
  await page.keyboard.press('/');
  await page.keyboard.type('step12(');
  await page.keyboard.press('Enter');
  await settled(page);
  assert.ok(await page.locator('.cur-hit').count());
});

test('the line being read keeps its place when the view changes, and its file when that collapses', async t => {
  if (!browser) return t.skip(NO_BROWSER);
  const page = await fresh(t, reading);
  await goto(page, 'src/long.ts', 300);
  const top = await lineTop(page, 'src/long.ts', 300);
  for (const key of ['s', 's', 'w', 'w']) {
    await page.keyboard.press(key);
    await settled(page);
    const now = await lineTop(page, 'src/long.ts', 300);
    assert.ok(Math.abs(now - top) <= 2, `${key} moved the line from ${top} to ${now}`);
  }
  await page.keyboard.press('o');
  await settled(page);
  assert.equal(await currentFile(page), 'src/long.ts');
  assert.ok(await page.locator('.file.cur .path').isVisible());
});

test('opening the lines between two changes stays in the file, and a reload returns to the line', async t => {
  if (!browser) return t.skip(NO_BROWSER);
  const page = await fresh(t, reading);
  await goto(page, 'src/gap.ts', 180);
  const top = await lineTop(page, 'src/gap.ts', 180);
  await (await cardOf(page, 'src/gap.ts')).locator('[data-x="1:all"]').click();
  await settled(page);
  assert.equal(await currentFile(page), 'src/gap.ts');
  assert.ok(Math.abs(await lineTop(page, 'src/gap.ts', 180) - top) <= 2);
  await page.waitForTimeout(600);  // the place is kept a moment after the last scroll
  await reload(page);
  assert.ok(Math.abs(await lineTop(page, 'src/gap.ts', 180) - top) <= 2);
});

test('a note being written on an unchanged line survives a reload and opens from the list', async t => {
  if (!browser) return t.skip(NO_BROWSER);
  const page = await fresh(t, reading);
  await goto(page, 'src/gap.ts', 180);
  const card = await cardOf(page, 'src/gap.ts');
  await card.locator('[data-x="1:up"]').click();
  await card.locator('.ln.n[data-nk="n170"]').click();
  await page.keyboard.type('Half a thought');
  await reload(page);
  await page.keyboard.press('Home');
  await settled(page);
  await page.locator('#notes-btn').click();
  await page.locator('.nl-item').filter({hasText: 'Half a thought'}).click();
  await settled(page);
  assert.ok(await lineTop(page, 'src/gap.ts', 170) > 0);
  assert.ok(await page.locator('#files .note').filter({hasText: 'Half a thought'}).isVisible());
});

test('a note being written survives another one being deleted and an input method\'s Escape', async t => {
  if (!browser) return t.skip(NO_BROWSER);
  const page = await fresh(t, reading);
  await page.evaluate(() => lens.run({do: 'note', path: 'src/gap.ts', line: 18, text: 'Done with this'}));
  await goto(page, 'src/gap.ts', 20);
  await page.keyboard.press('m');
  await page.keyboard.type('Half a thought');
  const writing = page.locator('.note.composer textarea');
  await writing.evaluate(el => el.dispatchEvent(new KeyboardEvent('keydown', {key: 'Escape', isComposing: true, bubbles: true})));
  assert.equal(await writing.inputValue(), 'Half a thought');
  await page.locator('#files .note:not(.composer) [data-note="delete"]').click();
  assert.equal(await writing.inputValue(), 'Half a thought');
  await page.locator('.note.composer [data-cmp="note"]').click();
  assert.match(await page.locator('#files .note').innerText(), /Half a thought/);
});

test('a note keeps its lines, also when new commits move them', async t => {
  if (!browser) return t.skip(NO_BROWSER);
  const before = n => `const a${n} = ${n};`, after = n => n === 20 || n === 24 ? `if (a${n}) return a${n};` : before(n);
  const page = await fresh(t, await pageOf('notes', {'a.ts': lines(40, before)}, {'a.ts': lines(40, after)}));
  await goto(page, 'a.ts', 20);
  await page.locator('.ln.n[data-nk="n20"]').click();
  await page.locator('.ln.n[data-nk="n22"]').click({modifiers: ['Shift']});
  await page.keyboard.type('These belong together');
  await page.locator('.note.composer [data-cmp="note"]').click();
  await page.evaluate(() => lens.run({do: 'note', path: 'a.ts', line: 24, text: 'And this?'}));
  const notes = page.locator('#files .note .meta > span');
  assert.deepEqual(await notes.allInnerTexts(), ['Note on lines 20–22', 'Note on line 24']);
  await page.locator('#files .note [data-note="edit"]').first().click();
  assert.match(await page.locator('.note.composer .meta').innerText(), /^Lines 20–22/);
  await page.keyboard.press('Escape');

  const dir = path.join(folder, 'notes');
  await writeFile(path.join(dir, 'a.ts'), '// new\n'.repeat(5) + lines(40, n => n === 24 ? 'return;' : after(n)));
  await exec('git', ['-C', dir, '-c', 'commit.gpgsign=false', '-c', 'core.hooksPath=/dev/null', 'commit', '-qam', 'More']);
  await makePage('notes');
  await reload(page);
  await page.locator('#notes-btn').click();
  assert.deepEqual(await page.locator('.nl-item .tl-where').allInnerTexts(), ['Line 24', 'Lines 25–27']);
  await page.locator('.nl-item').filter({hasText: 'And this?'}).click();
  assert.deepEqual((await notes.allInnerTexts()).sort(), ['Note on line 24 · its line changed since', 'Note on lines 25–27']);
});

test('two tabs with one page keep each other\'s notes', async t => {
  if (!browser) return t.skip(NO_BROWSER);
  const context = await browser.newContext();
  t.after(() => context.close());
  const tabs = [await context.newPage(), await context.newPage()];
  for (const tab of tabs) {
    await tab.goto(reading);
    await tab.waitForFunction(() => typeof lens !== 'undefined');
  }
  const note = (tab, path, text) => tab.evaluate(([path, text]) => lens.run({do: 'note', path, line: 2, text}), [path, text]);
  const has = (tab, text) => tab.waitForFunction(text => JSON.stringify(lens.notes).includes(text), text, {timeout: 5000});
  await note(tabs[0], 'src/label.ts', 'From the first tab');
  await has(tabs[1], 'From the first tab');
  await note(tabs[1], 'src/long.ts', 'From the second tab');
  await has(tabs[0], 'From the second tab');
  await tabs[0].reload();
  await has(tabs[0], 'From the first tab');
  await has(tabs[0], 'From the second tab');
});

test('page keys scroll before a click, wait behind the help, mark one file when held and work after a checkbox', async t => {
  if (!browser) return t.skip(NO_BROWSER);
  const page = await fresh(t, reading);
  const viewed = async () => +(await page.locator('#progress').innerText()).match(/(\d+) of \d+ files viewed/)[1];
  await page.keyboard.press('Home');
  const places = [await scrolled(page)];
  for (const key of ['PageDown', 'Space', 'ArrowDown', 'End']) {
    await page.keyboard.press(key);
    await settled(page);
    places.push(await scrolled(page));
  }
  assert.ok(places.every((y, i) => !i || y > places[i - 1]), `each key scrolls further down: ${places}`);
  await page.keyboard.press('Home');
  await settled(page);
  assert.equal(await scrolled(page), 0);

  await page.keyboard.press('?');
  assert.ok(await page.locator('#help').isVisible());
  await page.keyboard.press('r');
  assert.equal(await viewed(), 0);
  await page.keyboard.press('?');
  assert.ok(await page.locator('#help').isHidden());
  for (let i = 0; i < 3; i++) await page.keyboard.down('r');  // from the second on, as a held key repeats
  await page.keyboard.up('r');
  assert.equal(await viewed(), 1);

  await page.locator('#only-focus').click();
  await page.keyboard.press('n');
  assert.match(await page.locator('#focus-pos').innerText(), /^Stop \d+ of/);
});

test('Enter searches at once, highlights sit on the match, and a filter keeps the hits in step', async t => {
  if (!browser) return t.skip(NO_BROWSER);
  const page = await fresh(t, reading);
  const hits = page.locator('#search-hits');
  await page.keyboard.press('/');
  await page.keyboard.type('needle');
  await page.keyboard.press('Enter');
  assert.equal(await hits.innerText(), '1/3');
  await goto(page, 'src/label.ts', 2);
  assert.deepEqual(await page.locator('.file.cur .hit').allInnerTexts(), ['needle', 'needle']);
  await page.locator('#code-search').focus();
  while (await hits.innerText() !== '3/3') await page.keyboard.press('Enter');
  await page.evaluate(() => lens.run({do: 'filter', path: 'src/label.ts'}));
  assert.match(await hits.innerText(), /^(2 hits|[12]\/2)$/);
  await page.keyboard.press('Enter');
  assert.match(await hits.innerText(), /^[12]\/2$/);
});

test('links open files whose names need escaping, and a changed link is followed', async t => {
  if (!browser) return t.skip(NO_BROWSER);
  const page = await fresh(t, reading + '#file=docs/100%.md');
  assert.equal(await currentFile(page), 'docs/100%.md');
  await page.evaluate(() => { location.hash = '#file=C%23/what%3F.md'; });
  await page.waitForFunction(() => document.querySelector('.file.cur .path')?.title === 'C#/what?.md', null, {timeout: 5000});
  const github = await page.locator('.file.cur a[href^="https://github.com/acme/mobile-app/blob/"]').first().getAttribute('href');
  assert.ok(github.endsWith('/C%23/what%3F.md'), github);
});

test('filters: **/ also matches no folder, a threshold of 0 stays, and a picked value never goes unlisted', async t => {
  if (!browser) return t.skip(NO_BROWSER);
  const page = await fresh(t, reading);
  await page.evaluate(() => lens.run({do: 'filter', path: '**/index.ts'}));
  assert.deepEqual((await page.evaluate(() => lens.shown.map(f => f.path))).sort(), ['index.ts', 'src/index.ts']);
  await page.evaluate(() => lens.run({do: 'filter', clear: true}));
  await page.locator('#facets-box summary').click();
  await page.locator('.chip[data-facet="sig"]').first().click();
  await page.evaluate(() => lens.run({do: 'set', threshold: 100}));
  assert.equal(await page.locator('.chip.inc').count(), 1);
  await page.evaluate(() => lens.run({do: 'set', threshold: 0}));
  await page.waitForFunction(() => Object.values(localStorage).some(v => v.includes('"threshold":0,')), null, {timeout: 5000});
  await reload(page);
  assert.equal(await page.evaluate(() => lens.S.threshold), 0);
});

test('a hint shows at once for a path with a long name in parentheses', async t => {
  if (!browser) return t.skip(NO_BROWSER);
  const page = await fresh(t, reading);
  const file = 'app/(authenticated-dashboard-and-settings)/page.ts';
  await page.evaluate(file => lens.run({do: 'filter', inc: {file: [file]}}), file);
  await page.locator('.chip.inc').hover();
  await page.locator('.hint-text').filter({hasText: file}).waitFor({timeout: 5000});
});

test('every file can be viewed, also one that became a link, and until then not all lines are', async t => {
  if (!browser) return t.skip(NO_BROWSER);
  const page = await fresh(t, reading);
  await page.evaluate(() => lens.run({do: 'set', sort: 'path', group: 'none'}));
  await page.evaluate(() => lens.goFile(lens.shown[0]));
  const count = await page.evaluate(() => lens.files.length);
  assert.equal(await page.evaluate(() => lens.files.filter(f => f.path === 'tool').length), 2);
  for (let i = 1; i < count; i++) await page.keyboard.press('r');
  const progress = page.locator('#progress');
  assert.ok((await progress.innerText()).includes(`${count - 1} of ${count} files viewed`));
  assert.doesNotMatch(await progress.innerText(), /100%/);
  await page.keyboard.press('r');
  assert.ok((await progress.innerText()).includes(`${count} of ${count} files viewed`));
});

test('copying takes the code alone, and in the side by side view one version of it', async t => {
  if (!browser) return t.skip(NO_BROWSER);
  const moved = lines(5, n => '  steady.step' + n + '(input, output);');
  const page = await fresh(t, await pageOf('copying', {
    'src/deep/folder/one.js': 'function first() {\n' + moved + '}\n' + lines(6, n => 'const kept' + n + ' = ' + n + ';') + 'let last = "before"',
  }, {
    'src/deep/folder/one.js': 'function first() {\n}\n' + lines(6, n => 'const kept' + n + ' = ' + n + ';') + 'function second() {\n' + moved + '}\nlet last = "after"',
  }));
  const card = page.locator('.file').first();
  assert.equal(await card.locator('.fh .path').evaluate(el => el.textContent), 'src/deep/folder/one.js', 'the path has no marks that nobody sees');
  assert.ok(await card.locator('.eof-marker').count(), 'the page says that no line ends the file');
  assert.equal(await card.locator('.r.d .move-link').first().innerText(), 'Moved to line 10');
  assert.equal(await card.locator('.r.a .move-link').first().innerText(), 'Moved from line 2');
  const copied = () => page.evaluate(() => {
    getSelection().selectAllChildren(document.querySelector('.file .fi'));
    return getSelection().toString();
  });
  assert.doesNotMatch(await copied(), /Moved|No final newline/);

  await page.setViewportSize({width: 1400, height: 900});
  await page.evaluate(() => lens.run({do: 'set', view: 'split'}));
  await settled(page);
  const drag = async side => {
    const cells = card.locator('.r2 > .cd' + (side === 'old' ? ':nth-child(4)' : ':last-child'));
    const from = await cells.first().boundingBox(), to = await cells.last().boundingBox();
    await page.mouse.move(from.x + 9, from.y + 9);  // not in the middle of a letter, where Chromium can lose a drag
    await page.mouse.down();
    await page.mouse.move(to.x + to.width - 12, to.y + 9, {steps: 6});
    await page.mouse.up();
    return page.evaluate(() => getSelection().toString());
  };
  const before = await drag('old'), after = await drag('new');
  assert.match(before, /let last = "before"/);
  assert.doesNotMatch(before, /let last = "after"|second/);
  assert.match(after, /let last = "after"/);
  assert.doesNotMatch(after, /let last = "before"/);
});

test('what the filters or the marks hide can be shown from the message that says so', async t => {
  if (!browser) return t.skip(NO_BROWSER);
  const page = await fresh(t, report);
  await page.evaluate(() => { lens.run({do: 'note', path: 'docs/b.md', line: 1, text: 'Which guide?'}); lens.run({do: 'filter', path: '*.ts'}); });
  await settled(page);
  assert.equal(await page.locator('.file').count(), 1);
  await page.locator('#notes-btn').click();
  // The notes are for the keyboard too.
  await page.locator('#notes-list .nl-item').focus();
  await page.keyboard.press('Enter');
  const message = page.locator('#toast');
  assert.match(await message.innerText(), /^b\.md is hidden by the filters\s*Show it$/);
  await message.getByRole('button', {name: 'Show it'}).click();
  await page.locator('.r[aria-current]', {hasText: 'Read the new guide.'}).waitFor();
  assert.equal(await page.evaluate(() => lens.state().files.shown), 4);
  await page.evaluate(() => { lens.run({do: 'lens', name: 'Storage', files: ['storage.ts'], only: true}); });
  await settled(page);
  await page.locator('#notes-list .nl-item').click();
  assert.match(await message.innerText(), /^b\.md is hidden by the marks/);
  await message.getByRole('button', {name: 'Show it'}).click();
  await page.locator('.r[aria-current]', {hasText: 'Read the new guide.'}).waitFor();
  assert.ok(await page.locator('#lens-bar').isVisible(), 'the marks stay');
});

test('the arrow of a file says what it does', async t => {
  if (!browser) return t.skip(NO_BROWSER);
  const page = await fresh(t, report), arrow = page.locator('.file .chev').first();
  assert.equal(await arrow.getAttribute('aria-label'), 'Collapse');
  await arrow.click();
  assert.equal(await arrow.getAttribute('aria-label'), 'Expand');
  await page.keyboard.press('t');  // the header is drawn again
  assert.equal(await arrow.getAttribute('aria-label'), 'Expand');
  await arrow.click();
  assert.equal(await arrow.getAttribute('aria-label'), 'Collapse');
});

test('colours follow a comment or a string from above the hunk, and each side has its own', async t => {
  if (!browser) return t.skip(NO_BROWSER);
  const python = ['def load(path):', '    """Read a file.', '', '    for example a.txt', ...Array.from({length: 6}, (_, i) => `    line ${i} of it`),
    '    Return None if it is missing.', '    """', '    return open(path)', ''];
  const url = await pageOf('colours', {
    'load.py': python.join('\n'),
    'store.ts': '/**\n * one\n * two\n * three\n * return it if new\n * five\n */\nexport const parts = text.split(/"/);\nconst plain = "a";\n',
    'values.kt': 'val a = 1\nval b = 2\nval gone = 3\nval d = 4\nval e = 5\n',
    'blank.txt': 'one\n\ntwo\n',
    'members.ts': '\n', 'members.rs': '\n', 'members.c': '\n', 'members.php': '\n', 'Members.java': '\n',
  }, {
    // A word after a dot is the name of a member, whatever it means elsewhere.
    'members.ts': 'state.type = map.get(key)?.default\nconst all = [...new Set(x)]\n',
    'members.rs': 'let r = client.get(url).await;\n',
    'members.c': 'return p->base + q.in;\n',
    'members.php': 'return $this->list() . static;\nreturn "a".new Name;\n',
    'Members.java': 'return Name.class;\n',
    'blank.txt': 'one\n    \ntwo\n',
    'load.py': python.join('\n').replace('line 5 of it', 'line five of it'),
    'store.ts': '/**\n * one\n * two\n * three\n * return it if it is new\n * five\n */\nexport const parts = text.split(/"/);\nconst plain = "b";\n',
    'values.kt': 'val a = 1\n/*\nval b = 2\n*/\nval d = 4\nval e = 5\n',
  });
  const page = await browser.newPage({viewport: {width: 1300, height: 900}});
  try {
    await page.goto(url);
    // The colours on each line of a file: "sy-k:return".
    const colours = path => page.evaluate(path => {
      const f = lens.files.find(f => f.path === path);
      lens.goFile(f);
      return Object.fromEntries([...document.querySelectorAll(`#file-${f.i} .cd`)].map(cd => [cd.textContent.trim(),
        [...cd.querySelectorAll('[class^="sy-"]')].map(e => e.classList[0] + ':' + e.textContent.trim()).join(' ')]));
    }, path);
    const load = await colours('load.py');
    assert.equal(load['line 4 of it'], 'sy-s:line 4 of it');
    assert.equal(load['return open(path)'], 'sy-k:return sy-f:open');
    const store = await colours('store.ts');
    assert.equal(store['* five'], 'sy-c:* five');
    assert.equal(store['export const parts = text.split(/"/);'], 'sy-k:export sy-k:const sy-f:split sy-s:/"/');
    const values = await colours('values.kt');
    assert.deepEqual([values['val b = 2'], values['val gone = 3'], values['val d = 4']], ['sy-c:val b = 2', 'sy-k:val sy-n:3', 'sy-k:val sy-n:4']);
    assert.deepEqual(Object.values(await colours('members.ts')).filter(Boolean), ['sy-f:get', 'sy-k:const sy-k:new sy-t:Set']);
    assert.deepEqual(Object.values(await colours('members.rs')).filter(Boolean), ['sy-k:let sy-f:get sy-k:await']);
    assert.deepEqual(Object.values(await colours('members.c')).filter(Boolean), ['sy-k:return']);
    assert.deepEqual(Object.values(await colours('members.php')).filter(Boolean), ['sy-k:return sy-a:$this sy-f:list sy-k:static', 'sy-k:return sy-s:"a" sy-k:new sy-t:Name']);
    assert.deepEqual(Object.values(await colours('Members.java')).filter(Boolean), ['sy-k:return sy-t:Name sy-k:class']);
    await colours('load.py');
    await page.locator('#files .file', {hasText: 'load.py'}).locator('button[data-x]').first().click();
    assert.equal((await colours('load.py'))['for example a.txt'], 'sy-s:for example a.txt', 'a line opened above the hunk');
    await colours('blank.txt');
    assert.equal(await page.locator('.file', {hasText: 'blank.txt'}).locator('.cd .wd').evaluate(el => el.textContent), '    ', 'only spaces changed on a blank line');
  } finally {
    await page.close();
  }
});
