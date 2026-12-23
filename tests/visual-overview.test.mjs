import assert from 'node:assert/strict';
import { execFile } from 'node:child_process';
import { mkdir, mkdtemp, rm, writeFile } from 'node:fs/promises';
import os from 'node:os';
import path from 'node:path';
import { after, before, test } from 'node:test';
import { pathToFileURL } from 'node:url';
import { promisify } from 'node:util';
import { crowded, launchBrowser, newPage, NO_BROWSER, runLens, settled, startServer, testEnvironment } from './helpers.mjs';

const exec = promisify(execFile);
let browser, dir, repo, report, patchReport, linkReport;
before(async () => {
  browser = await launchBrowser();
  if (!browser) return;
  dir = await mkdtemp(path.join(os.tmpdir(), 'lens-visuals-'));
  repo = path.join(dir, 'repo');
  const git = (...args) => exec('git', ['-C', repo, '-c', 'commit.gpgsign=false', '-c', 'core.hooksPath=/dev/null', ...args]);
  const write = async (name, body) => {
    await mkdir(path.dirname(path.join(repo, name)), { recursive: true });
    await writeFile(path.join(repo, name), body + '\n');
  };
  const commit = async subject => {
    await git('add', '-A');
    await git('commit', '-qm', subject);
  };
  await mkdir(repo);
  await git('init', '-q', '-b', 'main');
  await git('config', 'user.email', 'test@example.invalid');
  await git('config', 'user.name', 'Test');
  const moved = 'function calculateSubtotal(amount: number) {\n  const taxRate = determineTaxRate(amount)\n  return amount * (1 + taxRate)\n}';
  const base = [
    'export function pay(', '  cents: number,', ') {', '  return charge(cents)', '}',
    'export function legacyReceipt() {}', 'export function keep() { return read(1) }',
    ...Array.from({ length: 60 }, (_, i) => '// filler ' + i),
  ].join('\n');
  await write('checkout/cart.ts', base + '\n' + moved);
  await commit('Base');
  await git('checkout', '-qb', 'feature');
  await write('checkout/cart.ts', base.replace('cents: number', 'cents: bigint')
    .replace('export function legacyReceipt() {}', 'export type Currency = "USD"').replace('read(1)', 'read(2)'));
  await write('pricing/total.ts', moved);
  await commit('Extract pricing');
  await write('checkout/view.ts', 'import { pay } from "./cart"\nexport function checkout() { pay(5n) }');
  await write('guide/<b>&.md', '# Pricing');
  await write('guide/index.md', '# Cart');
  await write('other/file.md', '# Other');
  await write('other/overview.md', '# Other summary');
  await write('other/totals.md', '# Totals');
  await commit('Add <checkout> & docs');
  const generate = async (input, name) => {
    const file = path.join(dir, name + '.html');
    await runLens(['--repo', repo, input, '--no-gh', '--no-open', '--top', '0', '-o', file],
      { env: testEnvironment(path.join(dir, 'cache')) });
    return pathToFileURL(file).href;
  };
  report = await generate('main...feature', 'review');
  const patch = path.join(dir, 'review.patch');
  const added = (name, lines) => `diff --git a/${name} b/${name}\nnew file mode 100644\n--- /dev/null\n+++ b/${name}\n@@ -0,0 +1,${lines.length} @@\n${lines.map(line => `+${line}\n`).join('')}`;
  // One of them has a path that no phone has room for.
  await writeFile(patch, (await git('diff', 'main...feature')).stdout + Array.from({ length: 240 }, (_, n) => added(`lib/f${n}.ts`, [`export const name${n} = ${n}`])).join('') +
    added('services/checkout/src/main/java/com/example/checkout/payments/retrying-payment-client.ts',
      Array.from({ length: 120 }, (_, n) => `export async function pay${n}() { try { return await fetch("/pay/${n}"); } catch (error) { throw new Error("payment ${n} failed"); } }`)));
  patchReport = await generate(patch, 'patch');
  // A link in a file's place is two entries for one path.
  await writeFile(patch, `diff --git a/lib/app.ts b/lib/app.ts
deleted file mode 100644
--- a/lib/app.ts
+++ /dev/null
@@ -1,3 +0,0 @@
-one
-two
-three
diff --git a/lib/app.ts b/lib/app.ts
new file mode 120000
--- /dev/null
+++ b/lib/app.ts
@@ -0,0 +1 @@
+main.ts
`);
  linkReport = await generate(patch, 'link');
});

after(async () => {
  await browser?.close();
  if (dir) await rm(dir, { recursive: true, force: true });
});
const view = (page, name) => page.locator(`#visual-views [data-view="${name}"]`);
const current = page => page.locator('.file.cur .fh .path').getAttribute('title');
const cursor = page => page.locator('.file [aria-current] .im[data-k]').first().getAttribute('data-k');

test('visual overviews are lazy, drill down and share local path search with the map', async t => {
  if (!browser) return t.skip(NO_BROWSER);
  const page = await newPage(browser, report, t);
  assert.equal(await page.locator('#visual-body *').count(), 0);
  const requests = [];
  page.on('request', request => requests.push(request.resourceType()));
  await page.keyboard.press('Shift+V');
  assert.equal(await page.locator('#visual-views button').count(), 6);
  assert.equal(await page.locator('.map-node').count(), 0);
  const folder = page.locator('.vis-tile[aria-label^="guide/"]');
  await folder.click({ timeout: 2500 });
  assert.equal(await page.locator('.vis-rank').count(), 2);
  assert.equal(await page.locator('.vis-rank .name b').count(), 0);
  await page.locator('[data-level="0"]').click();
  assert.equal(await page.locator('.vis-rank').count(), 8);
  await page.locator('#map-search').fill('checkout/');
  await view(page, 'graph').click();
  assert.equal(await page.locator('.map-node').count(), 2);
  await view(page, 'folders').click();
  await page.locator('#map-search').fill('no-such-file');
  assert.match(await page.locator('#visual-body').innerText(), /No matching files/);
  await page.locator('#map-search').fill('guide/');
  await page.locator('.vis-tile').filter({ hasText: '<b>&.md' }).click();
  assert.equal(await current(page), 'guide/<b>&.md');
  assert.equal(await page.evaluate(() => lens.shown.length), 8);
  assert.deepEqual(requests, []);
});

test('a file that a link replaced has a tile for each of its entries', { timeout: 20_000 }, async t => {
  if (!browser) return t.skip(NO_BROWSER);
  const page = await newPage(browser, linkReport, t);
  await page.keyboard.press('Shift+V');
  const tiles = await page.locator('.vis-tile').evaluateAll(tiles => tiles.map(tile => tile.getAttribute('aria-label')));
  assert.deepEqual(tiles.map(label => label.split(' · ').slice(0, 3)), [['lib/app.ts', '1 file', '3 changed'], ['lib/app.ts', '1 file', '1 changed']]);
});

test('move endpoints and strips navigate to a precise diff row', async t => {
  if (!browser) return t.skip(NO_BROWSER);
  const page = await newPage(browser, report, t);
  await page.locator('[data-visuals]').click();
  await view(page, 'moves').click();
  await page.locator('#map-search').fill('pricing');
  const band = page.locator('[data-route]');
  assert.equal(await band.count(), 1);
  assert.match(await band.getAttribute('aria-label'), /cart.ts to pricing\/total.ts/);
  await band.focus();
  await page.keyboard.press('Enter');
  const old = page.locator('.vis-match [data-row]').first();
  const key = await old.getAttribute('data-row');
  await old.click();
  assert.equal(await current(page), 'checkout/cart.ts');
  assert.equal(await cursor(page), key);
  await page.locator('#visual-btn').click();
  await view(page, 'strips').click();
  await page.locator('#map-search').fill('cart.ts');
  const strip = page.locator('a.vis-strip[data-side=o]');
  const rect = await strip.locator('svg').boundingBox();
  await page.mouse.click(rect.x + rect.width - 1, rect.y + rect.height / 2);
  assert.equal(await current(page), 'checkout/cart.ts');
  assert.match(await cursor(page), /^1:/, 'click near end reaches last hunk');
  await page.keyboard.press('Shift+V');
  const peak = page.locator('a.vis-strip[data-side=n]').first();
  const next = await peak.getAttribute('data-row');
  await peak.focus();
  await page.keyboard.press('Enter');
  assert.equal(await cursor(page), next);
});

test('timeline uses the selected commit and public signatures compare both sides in a served review', async t => {
  if (!browser) return t.skip(NO_BROWSER);
  const server = await startServer(repo, dir);
  t.after(() => server.stop());
  const page = await newPage(browser, server.url, t);
  await page.setViewportSize({ width: 1024, height: 768 });
  await page.locator('#visual-btn').click();
  await view(page, 'timeline').click();
  assert.equal(await page.locator('.vis-commit').count(), 2);
  await page.locator('.vis-commit').last().click();
  assert.match(await page.locator('.vis-summary').textContent(), /Add <checkout> & docs/);
  assert.equal(await page.locator('#vis-inspector .vis-rank').count(), 6);
  await view(page, 'api').click();
  assert.equal(await page.locator('.vis-decl').count(), 4, 'ignore private functions and changes to function bodies');
  await page.locator('[data-kind=modified]').click();
  const row = page.locator('.vis-decl');
  assert.equal(await row.count(), 1);
  assert.match(await row.locator('.del').textContent(), /cents: number/);
  assert.match(await row.locator('.add').textContent(), /cents: bigint/);
  await row.getByText('Line 2', { exact: true }).click();
  assert.equal(await current(page), 'checkout/cart.ts');
  assert.ok(await page.locator('#map-dialog').isHidden());
});

test('wide patches keep charts bounded and all files reachable on a phone', async t => {
  if (!browser) return t.skip(NO_BROWSER);
  const page = await newPage(browser, patchReport, t);
  await page.setViewportSize({ width: 390, height: 844 });
  await page.keyboard.press('Shift+V');
  assert.equal(await view(page, 'timeline').count(), 0);
  assert.ok(await page.locator('.vis-tile').count() <= 17);
  for (const name of ['folders', 'strips', 'api', 'moves']) {
    await view(page, name).click();
    await settled(page);
    assert.ok(await page.locator('#visual-body *').count() < 1300);
    assert.ok(await page.locator('#map-dialog').evaluate(el => el.scrollWidth <= el.clientWidth + 1), name);
    assert.deepEqual(await crowded(page, '#map-dialog', [390, 320]), [], name);
  }
  await view(page, 'strips').click();
  assert.equal(await page.locator('.vis-strip-row', { hasText: 'retrying-payment-client.ts' }).count(), 1, 'the long path is among those');
  assert.equal(await page.locator('.vis-scroll .vis-strip-row').count(), 32);
  await page.locator('[data-page="1"]').click();
  assert.equal(await page.locator('[data-page="0"]').count(), 1);
  await page.locator('#map-search').fill('f239.ts');
  assert.equal(await page.locator('.vis-strip-row a.vis-strip').count(), 1);
  await page.locator('a.vis-strip').click();
  assert.equal(await current(page), 'lib/f239.ts');
});
