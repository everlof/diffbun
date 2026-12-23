import assert from 'node:assert/strict';
import { execFile } from 'node:child_process';
import { chmod, mkdir, mkdtemp, readFile, rm, writeFile } from 'node:fs/promises';
import os from 'node:os';
import path from 'node:path';
import { setTimeout as delay } from 'node:timers/promises';
import { promisify } from 'node:util';
import { after, before, describe, test } from 'node:test';
import { launchBrowser, NO_BROWSER, requireBinary, runLens, testEnvironment, waitFor } from './helpers.mjs';

const exec = promisify(execFile);

// Launched from a terminal, a review is served by the change's own server at the change's own address. Launching it
// again hands over to a new server there: the tab left open reconnects instead of a new one opening, reloads only
// when the diff changed, and the chat, notes and viewed files come back. Opening the browser is a script that writes
// down what it was asked to open.
describe('a review launched again', { concurrency: false }, () => {
  let browser, unavailable, folder, repo, env, opened;

  before(async () => {
    browser = await launchBrowser();
    if (!browser) { unavailable = NO_BROWSER; return; }
    await requireBinary();
    folder = await mkdtemp(path.join(os.tmpdir(), 'review-lens-persist-'));
    repo = path.join(folder, 'repo');
    const git = (...args) => exec('git', ['-C', repo, '-c', 'commit.gpgsign=false', '-c', 'core.hooksPath=/dev/null', ...args]);
    await mkdir(path.join(repo, 'src'), { recursive: true });
    await git('init', '-q', '-b', 'main');
    await git('config', 'user.email', 'test@example.com');
    await git('config', 'user.name', 'Test');
    await writeFile(path.join(repo, 'src/a.js'), 'export const a = 1;\n');
    await git('add', '-A');
    await git('commit', '-qm', 'base');
    await git('checkout', '-qb', 'feature');
    await writeFile(path.join(repo, 'src/a.js'), 'export const a = 2;\nexport const b = 3;\n');
    await git('commit', '-qam', 'feature');
    const bin = path.join(folder, 'bin');
    await mkdir(bin);
    opened = path.join(folder, 'opened.log');
    await writeFile(path.join(bin, 'open'), `#!/bin/sh\necho "$@" >> '${opened}'\n`);
    await chmod(path.join(bin, 'open'), 0o755);
    env = { ...testEnvironment(path.join(folder, 'cache')), PATH: `${bin}:${process.env.PATH}` };
  }, { timeout: 60_000 });

  after(async () => {
    if (browser) await browser.close();
    if (folder) await rm(folder, { recursive: true, force: true });
  });

  const launch = async (change = 'main...feature') => {
    const out = await runLens(['--repo', repo, change, '--open', '--no-gh'], { env, timeout: 60_000 });
    const url = /serving (http:\/\/127\.0\.0\.1:\d+\/)/.exec(out)?.[1];
    assert.ok(url, out);
    return url;
  };
  const tabsOpened = async () => (await readFile(opened, 'utf8').catch(() => '')).split('\n').filter(Boolean).length;

  test('the tab stays, and what the reader did comes back', { timeout: 120_000 }, async t => {
    if (unavailable) return t.skip(unavailable);
    const url = await launch();
    await waitFor(async () => await tabsOpened() === 1, { timeout: 10_000, message: 'the first launch opens the page once' });
    t.after(() => runLens(['--session', new URL(url).port, 'stop'], { env, timeout: 10_000 }).catch(() => {}));
    const context = await browser.newContext({ viewport: { width: 1300, height: 900 } });
    t.after(() => context.close());
    const page = await context.newPage();
    const errors = [];
    page.on('pageerror', error => errors.push(error.message));
    await page.goto(url);
    await page.waitForFunction(() => typeof lens !== 'undefined' && !document.querySelector('#chat-btn').hidden, null, { timeout: 30_000 });
    await page.evaluate(() => lens.run({ do: 'note', path: 'src/a.js', line: 2, text: 'Why b?' }));
    await page.evaluate(() => lens.setViewed(lens.files[0], true));
    await page.locator('#chat-input').fill('Keep this message');
    await page.locator('#chat-input').press('Enter');
    await waitFor(async () => (await page.locator('#chat-log').innerText()).includes('Keep this message'));
    await delay(1000);
    await page.evaluate(() => { window.sameDocument = true; });

    // Nothing new: the same address, no new tab, and the tab reconnects without reloading.
    assert.equal(await launch(), url, 'the change keeps its address');
    await delay(3500);
    assert.equal(await tabsOpened(), 1, 'the open tab reconnected, so no other opened');
    assert.equal(await page.evaluate(() => window.sameDocument), true, 'an unchanged diff needs no reload');
    await waitFor(async () => (await page.locator('#chat-log').innerText()).includes('Keep this message'), { message: 'the chat came back' });

    // A new commit: the same tab reloads with it, and keeps the note.
    await writeFile(path.join(repo, 'src/a.js'), 'export const a = 2;\nexport const b = 3;\nexport const c = 4;\n');
    await exec('git', ['-C', repo, '-c', 'commit.gpgsign=false', 'commit', '-qam', 'more']);
    await launch();
    await waitFor(async () => await page.evaluate(() => typeof lens !== 'undefined' && !window.sameDocument &&
      lens.files[0].hunks.some(h => h.lines.some(l => l.x.includes('const c')))).catch(() => false), { timeout: 30_000, message: 'the tab did not reload with the new commit' });
    assert.equal(await tabsOpened(), 1);
    assert.equal(await page.evaluate(() => lens.notes['src/a.js'].n2.text), 'Why b?');
    await waitFor(async () => (await page.locator('#chat-log').innerText()).includes('Keep this message'));
    assert.equal(await page.evaluate(() => document.querySelector('.tr.leaf .tick.stale') !== null), true, 'the file changed since it was viewed');

    // Another browser, with nothing stored: the server kept the notes and viewed files.
    const fresh = await browser.newContext();
    t.after(() => fresh.close());
    const other = await fresh.newPage();
    other.on('pageerror', error => errors.push(error.message));
    await other.goto(url);
    await other.waitForFunction(() => typeof lens !== 'undefined' && lens.notes['src/a.js'], null, { timeout: 15_000 });
    assert.equal(await other.evaluate(() => lens.notes['src/a.js'].n2.text), 'Why b?');

    // Both at once: what is written in either stays, and what one deletes is gone.
    const write = async (tab, line, text) => {
      const kept = tab.waitForResponse(r => r.url().endsWith('/api/state') && r.ok());
      await tab.evaluate(([line, text]) => lens.run({ do: 'note', path: 'src/a.js', line, text }), [line, text]);
      await kept;
    };
    await write(other, 1, 'From the other browser');
    await write(page, 3, 'From the first');
    await write(other, 2, '');
    for (const tab of [page, other]) {
      await tab.reload();
      await tab.waitForFunction(() => typeof lens !== 'undefined' && !document.querySelector('#chat-btn').hidden, null, { timeout: 30_000 });
      await waitFor(async () => await tab.evaluate(() => Object.values(lens.notes['src/a.js']).map(n => n.text).sort().join()) === 'From the first,From the other browser',
        { message: 'the notes of both browsers', timeout: 10_000 });
    }
    assert.deepEqual(errors, []);

    // A saved address with no open tabs shouldn't pay the 2.5s reconnect timeout.
    await other.close();
    await page.close();
    await waitFor(async () => JSON.parse(await runLens(['--session', new URL(url).port, 'status'], { env })).pages === 0);
    assert.equal(await launch(), url);
    await waitFor(async () => await tabsOpened() === 2, { timeout: 1500, message: 'the browser opens promptly after the last tab closed' });
  });

  test('the theme, the view and the other settings follow the reader to every change', { timeout: 120_000 }, async t => {
    if (unavailable) return t.skip(unavailable);
    const errors = [];
    // Each in a browser that has nothing stored, which is how a new address looks to the one browser the reader has.
    const visit = async url => {
      const context = await browser.newContext({ viewport: { width: 1300, height: 900 }, colorScheme: 'light' });
      t.after(() => context.close());
      const page = await context.newPage();
      page.on('pageerror', error => errors.push(error.message));
      await page.goto(url);
      await shown(page);
      return page;
    };
    const shown = page => page.waitForFunction(() => typeof lens !== 'undefined' && !document.querySelector('#chat-btn').hidden, null, { timeout: 30_000 });
    const settings = page => page.evaluate(() => ({ theme: document.documentElement.dataset.theme, split: document.body.classList.contains('split'), wrap: lens.S.wrap, side: document.querySelector('#side').offsetWidth }));
    const kept = async () => JSON.parse(await readFile(path.join(env.REVIEW_LENS_CACHE, 'reviews/settings.json'), 'utf8').catch(() => '{}'));
    const first = await launch(), second = await launch('feature~1...feature');
    assert.notEqual(first, second, 'each change has its own address');
    for (const url of [first, second]) t.after(() => runLens(['--session', new URL(url).port, 'stop'], { env, timeout: 10_000 }).catch(() => {}));

    const one = await visit(first);
    await one.locator('#display-btn').click();
    assert.equal(await one.locator('#theme-seg .on').innerText(), 'Auto');
    await one.locator('#theme-seg [data-v="dark"]').click();
    await one.keyboard.press('Escape');
    await one.evaluate(() => lens.run({ do: 'set', view: 'split' }));
    const edge = await one.locator('#side').boundingBox();
    await one.mouse.move(edge.x + edge.width, edge.y + 300);
    await one.mouse.down();
    await one.mouse.move(edge.x + edge.width + 40, edge.y + 300, { steps: 2 });
    await waitFor(async () => (await kept()).view === 'split');
    assert.equal((await settings(one)).side, edge.width + 40);
    assert.equal(await one.evaluate(() => lens.S.sideW), edge.width, 'the preview is not a saved preference');
    await one.mouse.move(edge.x + edge.width + 80, edge.y + 300, { steps: 2 });
    await one.mouse.up();
    const chosen = await settings(one);
    assert.deepEqual([chosen.theme, chosen.split, chosen.side > edge.width + 60], ['dark', true, true], JSON.stringify(chosen));
    await waitFor(async () => { const s = await kept(); return s.theme === 'dark' && s.view === 'split' && s.sideW === chosen.side; }, { message: 'the server did not keep the final width' });
    assert.ok(await one.locator('#chat').isVisible(), 'the chat opens beside the diff');
    await one.locator('#chat-close').click();
    await waitFor(async () => (await kept()).chatOpen === false);
    const two = await visit(second);
    assert.deepEqual(await settings(two), chosen, 'the other change opens the same way');
    assert.ok(await two.locator('#chat').isHidden(), 'closed in one change, the chat waits in the next');
    // Closed, it says what came.
    const unread = two.locator('#chat-count');
    assert.equal(await unread.innerText(), '');
    await runLens(['--session', new URL(second).port, 'say', 'Start with the parser.'], { env, timeout: 10_000 });
    await two.waitForFunction(() => document.querySelector('#chat-count').textContent === '1', null, { timeout: 5000 });
    await two.locator('#chat-btn').click();
    await two.locator('#chat-log').getByText('Start with the parser.').waitFor();
    assert.equal(await unread.innerText(), '');
    await two.locator('#chat-close').click();
    await two.reload();
    await shown(two);
    assert.equal(await unread.innerText(), '', 'what was read stays read');

    // Another change's server had the address for a moment, and refused the tab: it asks again.
    let asked = 0;
    await two.route('**/api/events?*', route => asked++ ? route.continue() : route.fulfill({ status: 403, contentType: 'application/json', body: '{"error": "reload the page"}' }));
    await two.reload();
    await waitFor(() => asked === 1);
    await two.locator('#chat-btn').click();
    await two.locator('#chat-log').getByText('Start with the parser.').waitFor({ timeout: 10_000 });
    assert.equal(asked, 2);

    // The newest choice wins over what the browser stored at an address earlier.
    await two.evaluate(() => lens.run({ do: 'set', view: 'unified' }));
    await waitFor(async () => (await kept()).view === 'unified');
    await one.reload();
    await shown(one);
    assert.deepEqual(await settings(one), { ...chosen, split: false });

    // What the reader changes while the server is gone waits in the browser for the next one.
    await runLens(['--session', new URL(first).port, 'stop'], { env, timeout: 10_000 });
    await one.evaluate(() => lens.run({ do: 'set', wrap: true }));
    await waitFor(async () => await one.evaluate(() => JSON.parse(localStorage.getItem('review-lens:prefs')).wrap));
    assert.notEqual((await kept()).wrap, true);
    assert.equal(await launch(), first);
    await one.reload();
    await shown(one);
    assert.equal((await settings(one)).wrap, true);
    await waitFor(async () => (await kept()).wrap === true, { message: 'the next server did not get what changed in between' });
    assert.deepEqual(errors, []);
  });
});
