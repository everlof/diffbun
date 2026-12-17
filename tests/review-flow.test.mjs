import assert from 'node:assert/strict';
import { execFile } from 'node:child_process';
import { mkdir, mkdtemp, rm, writeFile } from 'node:fs/promises';
import os from 'node:os';
import path from 'node:path';
import { after, before, test } from 'node:test';
import { pathToFileURL } from 'node:url';
import { promisify } from 'node:util';
import { chromium } from 'playwright';
import { runLens, settled, startServer, testEnvironment } from './helpers.mjs';

const exec = promisify(execFile);
let browser, folder, repo, report;
const git = (...args) => exec('git', ['-C', repo, '-c', 'commit.gpgsign=false', '-c', 'core.hooksPath=/dev/null', ...args]);
const write = (name, body) => writeFile(path.join(repo, name), body);

before(async () => {
  try {
    browser = await chromium.launch({channel: 'chrome', headless: true});
  } catch (e) {
    if (!/Chromium distribution 'chrome' is not found|Executable doesn't exist/.test(e.message)) throw e;
    return;
  }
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
  if (!browser) return t.skip('Chrome is required');
  const page = await fresh(t);
  assert.equal(await page.locator('#tree .tr.cur .nm').innerText(), 'storage.ts');
  assert.ok((await page.locator('#files .r').first().boundingBox()).y < 400);
  assert.equal(await page.locator('.ov-body').count(), 0);
  assert.equal(await page.locator('.ov-head .hist .b').count(), 10);
  await page.locator('[data-ov]').click();
  assert.ok(await page.locator('.ov-body').isVisible());
  await page.locator('[data-ov]').click();
  await page.locator('#display-btn').click();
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
  if (!browser) return t.skip('Chrome is required');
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
  if (!browser) return t.skip('Chrome is required');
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
  if (!browser) return t.skip('Chrome is required');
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
