// What the reader looks at stays where it is: what comes and goes above it, the keyboard and a pointer at rest move
// nothing, and nothing pops up that nobody asked for.
import assert from 'node:assert/strict';
import { execFile } from 'node:child_process';
import { mkdir, mkdtemp, rm, writeFile } from 'node:fs/promises';
import os from 'node:os';
import path from 'node:path';
import { after, before, test } from 'node:test';
import { pathToFileURL } from 'node:url';
import { promisify } from 'node:util';
import { launchBrowser, newPage, NO_BROWSER, runLens, settled, testEnvironment } from './helpers.mjs';

const exec = promisify(execFile);
let browser, folder, report;

before(async () => {
  browser = await launchBrowser();
  if (!browser) return;
  folder = await mkdtemp(path.join(os.tmpdir(), 'review-lens-steady-'));
  const repo = path.join(folder, 'repo');
  const git = (...args) => exec('git', ['-C', repo, '-c', 'commit.gpgsign=false', '-c', 'core.hooksPath=/dev/null', ...args]);
  const lines = edits => Array.from({ length: 120 }, (_, i) => edits[i] ?? `export const value${i} = ${i};`).join('\n') + '\n';
  await mkdir(path.join(repo, 'src'), { recursive: true });
  await git('init', '-q', '-b', 'main');
  await git('config', 'user.email', 'test@example.invalid');
  await git('config', 'user.name', 'Test');
  for (const name of ['a', 'b', 'c']) await writeFile(path.join(repo, `src/${name}.ts`), lines({}));
  await git('add', '-A');
  await git('commit', '-qm', 'Base');
  await git('checkout', '-qb', 'feature');
  for (const name of ['a', 'b', 'c']) {
    await writeFile(path.join(repo, `src/${name}.ts`), lines({ 20: 'export const value20 = fetch("/api/secret");',
      50: 'if (!value20) throw new Error("missing");', 90: 'export const value90 = await retry(() => save());' }));
  }
  await git('commit', '-qam', 'Change');
  const output = path.join(folder, 'steady.html');
  await runLens(['--repo', repo, 'main...feature', '--no-gh', '--no-open', '--top', '0', '-o', output], { env: testEnvironment(path.join(folder, 'cache')) });
  report = pathToFileURL(output).href;
}, { timeout: 30_000 });

after(async () => {
  await browser?.close();
  if (folder) await rm(folder, { recursive: true, force: true });
});

// The page with a file in it scrolled to, and where one of its lines is on the screen.
async function reading(t, file = 'src/b.ts') {
  const page = await newPage(browser, report, t);
  await page.evaluate(file => lens.goFile(lens.files.find(f => f.path === file)), file);
  await settled(page);
  const line = () => page.evaluate(() => Math.round(document.querySelector('.file.cur .ln[data-nk="n51"]').getBoundingClientRect().top));
  return { page, line };
}
const press = (page, selector) => page.evaluate(selector => document.querySelector(selector).click(), selector);

test('the marks\' bar comes and goes without moving the line being read', { timeout: 30_000 }, async t => {
  if (!browser) return t.skip(NO_BROWSER);
  const { page, line } = await reading(t);
  const before = await line();
  await page.evaluate(() => lens.run({ do: 'lens', name: 'Read first', lines: [{ path: 'src/c.ts', line: 51, note: 'What happens without `value20`' }] }));
  await page.locator('#lens-bar').waitFor();
  assert.equal(await line(), before, 'the bar takes its room from what has scrolled past');
  await press(page, '#lens-bar [data-lens="clear"]');
  await page.locator('#lens-bar').waitFor({ state: 'hidden' });
  assert.equal(await line(), before);
});

test('a line keeps its height when it becomes the current one', { timeout: 30_000 }, async t => {
  if (!browser) return t.skip(NO_BROWSER);
  const { page } = await reading(t);
  for (const view of ['unified', 'split']) {
    await page.evaluate(view => lens.run({ do: 'set', view }), view);
    await settled(page);
    const heights = () => page.locator('.file.cur .r, .file.cur .r2').evaluateAll(rows => rows.map(row => row.getBoundingClientRect().height));
    const before = await heights();
    await page.evaluate(() => lens.run({ do: 'goto', path: 'src/b.ts', line: 51 }));
    await page.locator('.file.cur :is(.r, .r2)[aria-current]').waitFor();
    assert.deepEqual(await heights(), before, view);
  }
});

test('Tab goes through a file\'s header without scrolling the page', { timeout: 30_000 }, async t => {
  if (!browser) return t.skip(NO_BROWSER);
  const { page } = await reading(t);
  await page.evaluate(() => { document.querySelector('#main').scrollTop += 120; });
  await settled(page);
  await page.evaluate(() => document.querySelector('.file.cur .fh button').focus({ preventScroll: true }));
  const top = () => page.evaluate(() => Math.round(document.querySelector('#main').scrollTop));
  const before = await top(), reached = [];
  for (let i = 0; i < 12; i++) {
    await page.keyboard.press('Tab');
    if (!await page.evaluate(() => document.activeElement.closest('.file.cur .fh'))) break;
    reached.push(await page.evaluate(() => document.activeElement.title || document.activeElement.type));
    assert.equal(await top(), before, `the page moved at "${reached.at(-1)}"`);
  }
  assert.ok(reached.length >= 3, `Tab reached ${reached.join(', ')}`);
});

test('a tooltip answers a pointer that moves, not a page that moves under it', { timeout: 30_000 }, async t => {
  if (!browser) return t.skip(NO_BROWSER);
  const { page } = await reading(t);
  const tip = page.locator('#tip'), wrap = await page.locator('#wrap-btn').boundingBox();
  const x = wrap.x + wrap.width / 2, y = wrap.y + wrap.height / 2;
  // The page opens under a pointer that rests where a button will be.
  await page.mouse.move(x, y);
  await page.reload();
  await page.waitForFunction(() => typeof lens !== 'undefined');
  await page.waitForTimeout(700);
  assert.equal(await tip.isVisible(), false, 'nobody asked for it');
  await page.mouse.move(x + 1, y + 1);
  await tip.waitFor({ timeout: 1000 });
  assert.match(await tip.innerText(), /Wrap long lines/);
  // And a button scrolls in under it.
  await page.evaluate(() => lens.goFile(lens.files.find(f => f.path === 'src/b.ts')));
  await settled(page);
  const button = await page.locator('.file.cur .fh .icon-btn').first().boundingBox();
  await page.evaluate(() => { document.querySelector('#main').scrollTop -= 200; });
  await settled(page);
  await page.mouse.move(button.x + button.width / 2, button.y + button.height / 2);
  await page.waitForTimeout(300);
  await page.evaluate(() => { document.querySelector('#main').scrollTop += 200; });
  await page.waitForTimeout(700);
  assert.equal(await page.evaluate(([x, y]) => !!document.elementFromPoint(x, y).closest('.icon-btn'), [button.x + button.width / 2, button.y + button.height / 2]), true, 'a button is under the pointer now');
  assert.equal(await tip.isVisible(), false);
});

test('a menu opens above its button where the window ends below it', { timeout: 30_000 }, async t => {
  if (!browser) return t.skip(NO_BROWSER);
  const page = await newPage(browser, report, t);
  const button = page.locator('#group-by button'), menu = page.locator('#group-by [role="listbox"]');
  const places = async () => {
    await button.click();
    await menu.waitFor();
    // Where it ends up, after it has come in.
    await page.waitForFunction(() => document.querySelector('#group-by [role="listbox"]').getAnimations().every(a => a.playState === 'finished'));
    const [b, m] = [await button.boundingBox(), await menu.boundingBox()];
    await page.keyboard.press('Escape');
    return { b, m };
  };
  let { b, m } = await places();
  assert.equal(Math.round(m.y - b.y - b.height), 4, 'below it');
  await page.setViewportSize({ width: 1440, height: 200 });
  await settled(page);
  ({ b, m } = await places());
  assert.equal(Math.round(b.y - m.y - m.height), 4, 'above it');
  assert.ok(m.y >= 0, 'and inside the window');
});

test('a new theme shows at once, also on controls that fade from colour to colour', { timeout: 30_000 }, async t => {
  if (!browser) return t.skip(NO_BROWSER);
  const page = await newPage(browser, report, t);
  await page.emulateMedia({ colorScheme: 'light', reducedMotion: 'no-preference' });
  const button = () => getComputedStyle(document.querySelector('#fold-btn')).backgroundColor;
  const light = await page.evaluate(button);
  const [dark, fading] = await page.evaluate(async () => {
    await lens.run({ do: 'set', theme: 'dark' });
    return [getComputedStyle(document.querySelector('#fold-btn')).backgroundColor, document.getAnimations().filter(a => a instanceof CSSTransition).length];
  });
  await settled(page);
  assert.notEqual(dark, light);
  assert.deepEqual([await page.evaluate(button), fading], [dark, 0]);
});
