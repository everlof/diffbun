import assert from 'node:assert/strict';
import { execFile } from 'node:child_process';
import { mkdir, mkdtemp, rm, writeFile } from 'node:fs/promises';
import os from 'node:os';
import path from 'node:path';
import { promisify } from 'node:util';
import { after, before, describe, test } from 'node:test';
import { chromium } from 'playwright';
import { newPage, requireBinary, runLens, settled, startServer, waitFor } from './helpers.mjs';

const exec = promisify(execFile);

// A cart whose feature branch sums with reduce and no start value, so an empty cart throws at the head and totals 0
// at the base: a question that running code settles.
async function cartRepo(root) {
  const git = (...args) => exec('git', ['-C', root, '-c', 'commit.gpgsign=false', '-c', 'core.hooksPath=/dev/null', ...args]);
  await mkdir(path.join(root, 'src'), { recursive: true });
  await git('init', '-q', '-b', 'main');
  await git('config', 'user.email', 'test@example.com');
  await git('config', 'user.name', 'Test');
  const exports = 'module.exports = { total };\n';
  await writeFile(path.join(root, 'src/cart.js'), 'function total(items) {\n  let sum = 0;\n  for (const item of items) sum += item.price;\n  return sum;\n}\n\n' + exports);
  await git('add', '-A');
  await git('commit', '-qm', 'base');
  await git('checkout', '-qb', 'feature');
  await writeFile(path.join(root, 'src/cart.js'), 'function total(items) {\n  return items\n    .map(item => item.price)\n    .reduce((a, b) => a + b);\n}\n\n' + exports);
  await git('commit', '-qam', 'feature');
  return root;
}

const harness = `const { total } = require("../src/cart.js");
const fs = require("fs");
let c;
try { c = { name: "empty cart", input: "[]", output: JSON.stringify(total([])) }; }
catch (e) { c = { name: "empty cart", input: "[]", error: e.name + ": " + e.message, trace: e.stack }; }
fs.writeFileSync(process.env.REVIEW_LENS_RESULT, JSON.stringify({ cases: [c] }));
process.exit(c.error ? 1 : 0);
`;

describe('threads in the served page', { concurrency: false }, () => {
  let browser, unavailable, folder, repo, server;

  before(async () => {
    try {
      browser = await chromium.launch({ channel: 'chrome', headless: true });
    } catch (error) {
      if (/Chromium distribution 'chrome' is not found|Executable doesn't exist/.test(error.message)) {
        unavailable = 'Browser checks require installed Google Chrome (Playwright channel: chrome).';
        return;
      }
      throw error;
    }
    await requireBinary();
    folder = await mkdtemp(path.join(os.tmpdir(), 'review-lens-threads-'));
    repo = await cartRepo(path.join(folder, 'repo'));
    server = await startServer(repo, folder);
  }, { timeout: 60_000 });

  after(async () => {
    if (server) await server.stop();
    if (browser) await browser.close();
    if (folder) await rm(folder, { recursive: true, force: true });
  });

  const agent = (...args) => runLens(['--session', new URL(server.url).port, ...args], { env: server.env, timeout: 60_000 });

  test('ask at lines, the agent runs an experiment and answers with evidence, and the reader doubts it', { timeout: 120_000 }, async t => {
    if (unavailable) return t.skip(unavailable);
    const page = await newPage(browser, server.url, t);
    const line = n => page.locator(`.r .ln.n[data-nk="n${n}"]`);
    await line(4).click();
    const composer = page.locator('.note.composer');
    assert.match(await composer.innerText(), /Line 4/);
    await line(2).click({ modifiers: ['Shift'] });
    assert.match(await composer.innerText(), /Lines 2–4/);
    assert.equal(await page.locator('.r.pick').count(), 3, 'the range is drawn');
    await page.locator('[data-cmp-chip="What if the list is empty?"]').click();
    await page.locator('[data-cmp="ask"]').click();
    await page.waitForSelector('.thread .en.ask');
    const thread = page.locator('.thread').first();
    assert.match(await thread.innerText(), /Lines 2–4[\s\S]*Waiting for the agent[\s\S]*What if the list is empty\?/);
    assert.match(await page.locator('#chat-log').innerText(), /ask at src\/cart\.js:2-4/);
    await page.locator('#progress [data-summary]').click();
    assert.match(await page.locator('#summary-body').innerText(), /1 open question/);
    await page.locator('[data-summary-action="waiting"]').click();
    assert.equal(await page.locator('#threads-list .tl-item').count(), 1);
    assert.equal(await page.locator('#threads-list .nl-file .file-path .name').innerText(), 'cart.js');
    await page.locator('#threads-close').click();

    const heard = await agent('wait', '--timeout', '10');
    assert.match(heard, /The reader asks at `src\/cart\.js:2-4` \(thread t1\)/);
    assert.match(heard, />\s+4\s+\.reduce/);
    assert.match(heard, /review-lens reply t1 --session/);

    const harnessFile = path.join(folder, 'harness.js');
    await writeFile(harnessFile, harness);
    const ran = await agent('run', 't1', '--name', 'total([])', '--file', `harness/cart.js=${harnessFile}`, '--assume', 'Items have a price', '--', 'node', 'harness/cart.js');
    assert.match(ran, /r\d+ base \([0-9a-f]+\): passed[\s\S]*output 0/);
    assert.match(ran, /r\d+ head \([0-9a-f]+\): failed[\s\S]*TypeError: Reduce of empty array/);
    const headRun = /(r\d+) head/.exec(ran)[1];
    await agent('reply', 't1', 'An empty cart throws at the head; it totalled 0 before.', '--evidence',
      JSON.stringify([{ kind: 'executed', text: 'total([]) throws at the head', run: headRun }, { kind: 'executed', text: 'made up', run: 'r999' }, { kind: 'assumed', text: 'carts can be empty' }]));

    await waitFor(async () => /2 ran|1 ran/.test(await thread.innerText()), { message: 'the answer did not arrive' });
    const shown = await thread.innerText();
    assert.match(shown, /Fails at the head/);
    assert.match(shown, /Base [0-9a-f]{7}[\s\S]*Head [0-9a-f]{7}/);
    assert.match(shown, /Passed[\s\S]*Failed/);
    assert.match(shown, /TypeError: Reduce of empty array/);
    assert.match(shown, /1 ran[\s\S]*1 reasoned[\s\S]*1 assumed/, 'a claim citing no recorded run counts as reasoned');
    assert.match(shown, /no recorded run/);
    assert.doesNotMatch(await page.locator('.thread .en.experiment').innerText(), /sandboxes/, 'paths are the checkout\'s own');

    // Doubt the answer: the ask names it, and the agent hears what it's about.
    await page.locator('.en.answer [data-th="ask"]').click();
    assert.match(await page.locator('.thread .note.composer').innerText(), /About the agent's answer/);
    // The drawn ✕ puts the question back on the lines; asking about the answer again brings it back.
    await page.locator('.thread .note.composer [data-cmp="unabout"]').click();
    assert.doesNotMatch(await page.locator('.thread .note.composer').innerText(), /About the agent's answer/);
    await page.locator('.en.answer [data-th="ask"]').click();
    assert.match(await page.locator('.thread .note.composer').innerText(), /About the agent's answer/);
    await page.locator('.thread .note.composer textarea').fill('Are you sure it only breaks for empty carts?');
    await page.locator('.thread [data-cmp="ask"]').click();
    const doubt = await agent('wait', '--timeout', '10');
    assert.match(doubt, /It's about your earlier answer \(e\d+\)/);
    assert.match(doubt, /> An empty cart throws at the head/);

    // The thread, its experiment and answer are kept: a reload shows them again.
    await page.reload();
    await page.waitForSelector('.thread .en.experiment');
    assert.match(await page.locator('.thread').first().innerText(), /Are you sure it only breaks for empty carts\?/);
  });

  test('write it for me drafts a comment the reader edits, and threads can be hidden and deleted', { timeout: 60_000 }, async t => {
    if (unavailable) return t.skip(unavailable);
    const page = await newPage(browser, server.url, t);
    await page.locator('.r .ln.n[data-nk="n3"]').click();
    await page.locator('.note.composer textarea').fill('map then reduce walks the list twice');
    await page.locator('[data-cmp="write"]').click();
    const heard = await agent('wait', '--timeout', '10');
    assert.match(heard, /wants a review comment written at `src\/cart\.js:3`/);
    const id = /\(thread (t\d+)\)/.exec(heard)[1];
    await agent('draft', id, 'Could this be one `reduce`, so the cart is walked once?');
    const thread = page.locator(`.thread[data-thread="${id}"]`);
    await waitFor(async () => /walked once/.test(await thread.innerText()), { message: 'the draft did not arrive' });
    assert.match(await thread.innerText(), /Draft[\s\S]*draft by the agent/);
    assert.doesNotMatch(await thread.innerText(), /Waiting for the agent/, 'the draft answers the request');
    await page.locator('#progress [data-summary]').click();
    assert.match(await page.locator('#summary-body').innerText(), /1 draft/);
    await page.locator('[data-summary-action="drafts"]').click();
    assert.equal(await page.locator('#threads-list .tl-item').count(), 1);
    await page.locator('#threads-close').click();

    await thread.locator('[data-th="edit-draft"]').click();
    const box = thread.locator('.note.composer textarea');
    assert.match(await box.inputValue(), /walked once/);
    await box.fill('Could this be one `reduce`? Then the cart is walked once.');
    await box.press('Meta+Enter');
    await waitFor(async () => /draft by you/.test(await thread.innerText()), { message: 'the edited draft was not kept' });

    // Every entry shows who wrote it, and the Threads panel lists the threads by what they wait for.
    assert.ok(await thread.locator('.en .av').count() >= 2, 'entries have avatars');
    await page.locator('#threads-btn').click();
    assert.match(await page.locator('#threads-filter').innerText(), /All[\s\S]*Drafts/);
    await page.locator('#threads-filter [data-tf="drafts"]').click();
    assert.equal(await page.locator('#threads-list .tl-item').count(), 1, 'the drafts filter keeps the thread with a draft');
    await page.locator('#threads-show').click();
    assert.equal(await page.evaluate(() => lens.lens && lens.lens.name), 'Threads', 'the threads alone are shown in the diff');
    await page.locator('#threads-show').click();
    assert.equal(await page.evaluate(() => lens.lens), null);
    await page.locator('#threads-close').click();

    await thread.locator('[data-th="fold"]').click();
    await settled(page);
    assert.ok(await page.locator(`.thread[data-thread="${id}"].folded`).count(), 'the thread folds to a line');
    await page.locator(`.thread[data-thread="${id}"] [data-th="fold"]`).click();
    const del = page.locator(`.thread[data-thread="${id}"] [data-th="delete-thread"]`);
    await del.click();
    assert.equal(await del.innerText(), 'Delete it all?', 'deleting asks again first');
    await del.click();
    await waitFor(async () => !(await page.locator(`.thread[data-thread="${id}"]`).count()), { message: 'the thread was not deleted' });
    assert.match(await agent('threads'), /^t1 /m);
  });

  test('an agent reply keeps Markdown table rows separate from prose and code', { timeout: 30_000 }, async t => {
    if (unavailable) return t.skip(unavailable);
    const page = await newPage(browser, server.url, t);
    await page.locator('.r .ln.n[data-nk="n2"]').click();
    await page.locator('.note.composer textarea').fill('What are the results?');
    await page.locator('[data-cmp="ask"]').click();
    const heard = await agent('wait', '--timeout', '10');
    const id = /\(thread (t\d+)\)/.exec(heard)[1];
    const reply = [
      'Here are the results.', '',
      '| slot | resultat i `k` |',
      '|---|---|',
      '| `ink` | `-1, 0, 0` |',
      '| `tone-250` (ink→surface) | `-0.5, 0.25, 0.25` |',
      '| `accent-1200` | `-1.2, 0.6, 0`. `min(1, …)` kapar bara uppåt |',
      '', 'The values are unchanged.'
    ].join('\n');
    await agent('reply', id, reply);
    const answer = page.locator(`.thread[data-thread="${id}"] .en.answer .md`);
    await answer.waitFor();
    assert.deepEqual(await answer.locator('th').allTextContents(), ['slot', 'resultat i k']);
    assert.equal(await answer.locator('tbody tr').count(), 3);
    assert.equal(await answer.locator('td code').first().textContent(), 'ink');
    assert.deepEqual(await answer.locator('p').allTextContents(), ['Here are the results.', 'The values are unchanged.']);
  });

  test('only table delimiters split cells, and cell contents stay escaped', async t => {
    if (unavailable) return t.skip(unavailable);
    const page = await newPage(browser, server.url, t);
    const source = [
      'one | two', ':--: | --:', 'a \\| b | `x | y`', '**test** | <img src="example">',
      '', '```', '| a | b |', '|---|---|', '```', '', 'A | B', '--- | --- | ---',
    ].join('\r\n');
    const result = await page.evaluate(source => {
      const el = document.createElement('template');
      el.innerHTML = lens.renderMarkdown(source);
      const doc = el.content;
      return {
        tables: doc.querySelectorAll('table').length,
        cells: [...doc.querySelectorAll('td')].map(cell => cell.textContent),
        code: doc.querySelector('pre')?.textContent,
        images: doc.querySelectorAll('img').length,
      };
    }, source);
    assert.deepEqual(result, {
      tables: 1, cells: ['a | b', 'x | y', 'test', '<img src="example">'], code: '| a | b |\n|---|---|', images: 0,
    });
  });
});
