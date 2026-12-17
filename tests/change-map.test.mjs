import assert from 'node:assert/strict';
import { execFile } from 'node:child_process';
import { mkdir, mkdtemp, rm, writeFile } from 'node:fs/promises';
import os from 'node:os';
import path from 'node:path';
import { after, before, test } from 'node:test';
import { pathToFileURL } from 'node:url';
import { promisify } from 'node:util';
import { chromium } from 'playwright';
import { newPage, runLens, settled, startServer, testEnvironment } from './helpers.mjs';

const exec = promisify(execFile);
let browser, folder, repo, report, patchReport;
before(async () => {
  try {
    browser = await chromium.launch({ channel: 'chrome' });
  } catch (e) {
    if (!/Chromium distribution 'chrome' is not found|Executable doesn't exist/.test(e.message)) throw e;
    return;
  }
  folder = await mkdtemp(path.join(os.tmpdir(), 'lens-map-'));
  repo = path.join(folder, 'repo');
  const git = (...args) => exec('git', ['-C', repo, '-c', 'commit.gpgsign=false', '-c', 'core.hooksPath=/dev/null', ...args]);
  const write = (name, body) => writeFile(path.join(repo, name), body + '\n');
  await mkdir(path.join(repo, 'src', 'cart'), { recursive: true });
  await git('init', '-q', '-b', 'main');
  await git('config', 'user.email', 'test@example.invalid');
  await git('config', 'user.name', 'Test');
  await write('src/app.ts', 'import "./old";\nimport "./store";');
  await write('src/old.ts', 'export function obsolete() {}');
  await write('src/store.ts', 'export function save() {}');
  await git('add', '-A');
  await git('commit', '-qm', 'Base');
  await git('checkout', '-qb', 'feature');
  await git('rm', 'src/old.ts');
  await git('mv', 'src/store.ts', 'src/state.ts');
  await write('src/app.ts', 'import "./state.js";\nimport "./cart";\nexport {pay} from "./cart/index";');
  await write('src/cart/index.ts', 'import "../app";\nexport function pay() {}');
  await write('src/Checkout.swift', 'struct Checkout { let payment = Payment() }');
  await write('src/Payment.swift', 'struct Payment { let client: Client }');
  await write('src/A.swift', 'class Client {}');
  await write('src/B.swift', 'class Client {}');
  await write('src/Comment.swift', '/*\nlet charge = Payment()\n*/\nlet s = "Checkout()"; // Payment()');
  await write('src/unrelated.ts', '// import "./app"\nconst code = "pay()";\nsave();');
  await write('docs <b>&.md', '# A file name is text');
  await git('add', '-A');
  await git('commit', '-qm', 'Change imports and add checkout');
  const patch = path.join(folder, 'change.patch');
  await writeFile(patch, (await git('diff', 'main...feature')).stdout);
  const generate = async (input, name) => {
    const file = path.join(folder, name + '.html');
    await runLens(['--repo', repo, input, '--no-gh', '--no-open', '--top', '0', '-o', file],
      { env: testEnvironment(path.join(folder, 'cache')) });
    return pathToFileURL(file).href;
  };
  report = await generate('main...feature', 'review');
  patchReport = await generate(patch, 'patch');
});

after(async () => {
  await browser?.close();
  if (folder) await rm(folder, { recursive: true, force: true });
});

const card = (page, name) => page.locator('.map-node').filter({ has: page.getByText(name, { exact: true }) });
for (const mode of ['standalone', 'patch']) {
  test('change map resolves both revisions and traces direct references in a ' + mode + ' report', async t => {
    if (!browser) return t.skip('Chrome is required');
    const page = await newPage(browser, mode === 'patch' ? patchReport : report, t);
    await page.setViewportSize({ width: 1024, height: 768 });
    assert.equal(await page.locator('.map-node').count(), 0, 'graph is lazy');
    const requests = [];
    page.on('request', request => requests.push(request.resourceType()));
    await page.locator('#map-btn').click();
    assert.equal(await page.locator('.map-node').count(), 11);
    assert.equal(await page.locator('#map-graph .map-wires > path').count(), 5);
    assert.equal(await page.locator('#map-graph .kept').count(), 1, 'a rename preserves the reference');
    assert.equal(await page.locator('#map-graph .removed').count(), 1);
    assert.equal(await page.locator('#map-graph .added').count(), 3, 'deduplicate import and re-export, keep the cycle');
    assert.equal(await card(page, 'docs <b>&.md').count(), 1);
    assert.equal(await page.locator('.map-node b').count(), 0);
    await card(page, 'app.ts').hover();
    assert.equal(await page.locator('#map-graph path.lit').count(), 4);
    assert.equal(await page.locator('.map-node.lit').count(), 4);
    assert.match(await page.locator('#map-detail').innerText(), /src\/app.ts · Uses 3 · Used by 1/);
    await card(page, 'Payment.swift').focus();
    assert.equal(await page.locator('.map-node.lit').count(), 2, 'skip comments, quoted names and ambiguous declarations');
    assert.equal(await card(page, 'Checkout.swift').getAttribute('data-via'), 'Payment');
    await page.keyboard.press('Enter');
    assert.ok(await page.locator('#map-dialog').isHidden());
    assert.equal(await page.locator('.file.cur .fh .path').getAttribute('title'), 'src/Payment.swift');
    assert.equal(await page.locator('#map-mini [aria-current]').getAttribute('aria-label'), 'src/Payment.swift');
    await page.locator('#map-mini [aria-label="src/app.ts"]').click();
    assert.equal(await page.locator('#map-mini [aria-current]').getAttribute('aria-label'), 'src/app.ts');
    await page.locator('#map-hide').click();
    assert.ok(await page.locator('#map-mini').isHidden());
    assert.deepEqual(requests, [], 'mapping needs no network or other assets');
  });
}

test('map filters and zoom leave the review intact, including in a served review', async t => {
  if (!browser) return t.skip('Chrome is required');
  const server = await startServer(repo, folder);
  t.after(() => server.stop());
  const page = await newPage(browser, server.url, t);
  await page.evaluate(() => lens.run({ do: 'filter', path: '*.swift' }));
  await page.keyboard.press('Shift+M');
  await page.locator('#map-dialog').waitFor({timeout:3000});
  assert.equal(await page.locator('.map-node').count(), 5);
  assert.ok(await page.locator('#map-boundaries').isHidden(), 'one language and one module');
  const width = async () => (await card(page, 'Payment.swift').boundingBox()).width;
  const before = await width();
  await page.locator('#map-in').click();
  assert.ok(await width() > before);
  await page.locator('#map-fit').click();
  assert.ok(await width() <= before + 1);
  await page.locator('#map-search').fill('!B.swift');
  assert.equal(await page.locator('.map-node').count(), 4);
  assert.equal(await page.locator('.map-wires > path').count(), 1, 'a hidden duplicate still makes a name ambiguous');
  await page.locator('#map-search').fill('nothing');
  assert.equal(await page.locator('.map-node').count(), 0);
  assert.ok(await page.locator('#map-zoom').isHidden());
  await page.locator('#map-search').clear();
  await page.keyboard.press('Escape');
  await settled(page);
  assert.ok(await page.locator('#map-dialog').isHidden());
  assert.equal(await page.evaluate(() => lens.shown.length), 5);
  await page.evaluate(() => lens.run({ do: 'filter', path: 'Payment.swift' }));
  assert.ok(await page.locator('#map-btn').isHidden());
});

test('boundaries regroup the same references and follow a file into the minimap', async t => {
  if (!browser) return t.skip('Chrome is required');
  const patch = path.join(folder, 'boundaries.patch'), output = path.join(folder, 'boundaries.html');
  const files = {
    'cart/checkout.ts': 'import "./total";\nimport "../common/price.js";',
    'cart/total.tsx': 'import "../common/labels";',
    'common/price.js': 'import "./labels";',
    'common/labels.ts': 'export const name = "price";',
    'notes <b>&/change.md': '# Notes',
  };
  await writeFile(patch, Object.entries(files).map(([file, body]) => {
    const lines = body.split('\n');
    return `diff --git a/${file} b/${file}\nnew file mode 100644\n--- /dev/null\n+++ b/${file}\n@@ -0,0 +1,${lines.length} @@\n+${lines.join('\n+')}\n`;
  }).join(''));
  await runLens(['--repo', repo, patch, '--no-gh', '--no-open', '--top', '0', '-o', output],
    { env: testEnvironment(path.join(folder, 'cache')) });
  const page = await newPage(browser, pathToFileURL(output).href, t);
  const toggle = key => page.locator(`#map-boundaries [data-boundary="${key}"]`);
  const groups = page.locator('#map-graph .map-region');
  const arrows = page.locator('#map-graph .map-wires > path');
  const across = page.locator('#map-graph .map-wires > path.across');
  await page.locator('#map-btn').click();
  assert.equal(await toggle('off').getAttribute('aria-pressed'), 'true');
  assert.equal(await arrows.count(), 4);
  const original = await arrows.evaluateAll(paths => paths.map(p => p.getAttribute('d')));
  await toggle('module').click();
  assert.equal(await groups.count(), 3);
  assert.equal(await page.locator('.map-region-title b').count(), 0, 'module labels are text');
  assert.ok((await groups.allTextContents()).some(s => s.includes('notes <b>&')));
  assert.equal(await across.count(), 2);
  assert.match(await page.locator('#map-detail').innerText(), /2 links between modules/);
  await card(page, 'checkout.ts').focus();
  assert.equal(await page.locator('.map-node.lit').count(), 3);
  assert.equal(await page.locator('#map-graph path.across.lit').count(), 1);
  await toggle('language').focus();
  await page.keyboard.press('Enter');
  assert.equal(await toggle('language').getAttribute('aria-pressed'), 'true');
  assert.equal(await groups.count(), 3);
  assert.match(await groups.filter({ hasText: 'TypeScript' }).innerText(), /3 files/, 'TS and TSX belong together');
  assert.equal(await across.count(), 2);
  await card(page, 'price.js').hover();
  assert.equal(await page.locator('#map-graph path.across.lit').count(), 2, 'crossings reflect the chosen dimension');
  await toggle('off').click();
  assert.equal(await groups.count(), 0);
  assert.equal(await across.count(), 0);
  assert.deepEqual(await arrows.evaluateAll(paths => paths.map(p => p.getAttribute('d'))), original);

  await toggle('module').click();
  await page.locator('#map-search').fill('cart/');
  assert.ok(await page.locator('#map-boundaries').isHidden());
  assert.equal(await groups.count(), 0);
  await page.locator('#map-search').clear();
  assert.equal(await groups.count(), 3);
  await page.locator('#visual-views [data-view=folders]').click();
  assert.ok(await page.locator('#map-boundaries').isHidden());
  await page.locator('#visual-views [data-view=graph]').click();
  assert.equal(await toggle('module').getAttribute('aria-pressed'), 'true');
  await page.setViewportSize({ width: 390, height: 844 });
  await settled(page);
  await page.locator('#map-fit').click();
  await toggle('language').click();
  assert.ok(await page.locator('#map-viewport').evaluate(el =>
    el.scrollWidth <= el.clientWidth + 1 && el.scrollHeight <= el.clientHeight + 1));
  assert.ok(await page.locator('#map-graph').evaluate(graph => {
    const boxes = [...graph.querySelectorAll('.map-region')].map(r => r.getBoundingClientRect());
    return [...graph.querySelectorAll('.map-node')].every(node => {
      const rect = node.getBoundingClientRect();
      return boxes.filter(b => b.left <= rect.left && b.right >= rect.right && b.top <= rect.top && b.bottom >= rect.bottom).length === 1;
    });
  }), 'each card fits inside exactly one boundary');
  await card(page, 'price.js').click();
  assert.equal(await page.locator('#map-mini .map-region').count(), 3);
  assert.equal(await page.locator('#map-mini path.across').count(), 2);
  assert.equal(await page.locator('#map-mini [aria-current]').getAttribute('aria-label'), 'common/price.js');
  await page.keyboard.press('Shift+M');
  assert.equal(await toggle('language').getAttribute('aria-pressed'), 'true');
  assert.equal(await page.evaluate(() => lens.shown.length), 5);
});

test('large maps can reach files beyond the first window without changing the diff', async t => {
  if (!browser) return t.skip('Chrome is required');
  const patch = path.join(folder, 'large.patch'), output = path.join(folder, 'large.html');
  await writeFile(patch, Array.from({ length: 205 }, (_, i) => {
    const file = 'docs/example-' + String(i).padStart(3, '0') + '.md';
    return `diff --git a/${file} b/${file}\nnew file mode 100644\n--- /dev/null\n+++ b/${file}\n@@ -0,0 +1 @@\n+# Example\n`;
  }).join(''));
  await runLens(['--repo', repo, patch, '--no-gh', '--no-open', '--top', '0', '-o', output],
    { env: testEnvironment(path.join(folder, 'cache')) });
  const page = await newPage(browser, pathToFileURL(output).href, t);
  await page.setViewportSize({ width: 390, height: 844 });
  await page.keyboard.press('Shift+M');
  assert.match(await page.locator('#map-count').innerText(), /First 200 of 205/);
  assert.equal(await page.locator('.map-node').count(), 200);
  await page.locator('#map-fit').click();
  assert.ok(await page.locator('#map-viewport').evaluate(el =>
    el.scrollWidth <= el.clientWidth + 1 && el.scrollHeight <= el.clientHeight + 1));
  await page.locator('#map-search').fill('example-20');
  assert.equal(await page.locator('.map-node').count(), 5);
  assert.equal(await page.locator('.map-wires > path').count(), 0);
  await card(page, 'example-204.md').click();
  assert.equal(await page.locator('.file.cur .fh .path').getAttribute('title'), 'docs/example-204.md');
  assert.equal(await page.evaluate(() => lens.shown.length), 205);
});
