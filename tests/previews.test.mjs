import assert from 'node:assert/strict';
import { execFile } from 'node:child_process';
import { after, before, test } from 'node:test';
import { mkdtemp, mkdir, readFile, rm, writeFile } from 'node:fs/promises';
import os from 'node:os';
import path from 'node:path';
import { pathToFileURL } from 'node:url';
import { promisify } from 'node:util';
import { deflateSync } from 'node:zlib';
import { assertCardGeometry, crowded, launchBrowser, newPage, NO_BROWSER, runLens, testEnvironment } from './helpers.mjs';

const exec = promisify(execFile);
let browser, unavailable, folder, report;
const pdfPath = 'arrow "left".pdf';
const beforePDF = arrowPDF('0 0 0'), afterPDF = arrowPDF('0.2 0.4 0.8', 2);

// Real vector PDFs, with binary content streams as in an asset catalog.
function arrowPDF(color, pages = 1) {
  const stream = deflateSync(`${color} RG 5 w 24 48 m 120 48 l S 48 24 m 24 48 l 48 72 l S`);
  const objects = [
    '<< /Type /Catalog /Pages 2 0 R >>',
    `<< /Type /Pages /Kids [${Array.from({ length: pages }, (_, i) => `${3 + i * 2} 0 R`).join(' ')}] /Count ${pages} >>`,
  ];
  for (let i = 0; i < pages; i++) objects.push(
    `<< /Type /Page /Parent 2 0 R /MediaBox [0 0 144 96] /Resources << >> /Contents ${4 + i * 2} 0 R >>`,
    Buffer.concat([Buffer.from(`<< /Length ${stream.length} /Filter /FlateDecode >>\nstream\n`), stream, Buffer.from('\nendstream')]),
  );
  let pdf = Buffer.from('%PDF-1.4\n%\x80\x81\x82\x83\n', 'latin1');
  const offsets = [0];
  objects.forEach((object, i) => {
    offsets.push(pdf.length);
    pdf = Buffer.concat([pdf, Buffer.from(`${i + 1} 0 obj\n`), Buffer.from(object), Buffer.from('\nendobj\n')]);
  });
  const xref = pdf.length;
  const entries = offsets.slice(1).map(offset => `${String(offset).padStart(10, '0')} 00000 n \n`).join('');
  return Buffer.concat([pdf, Buffer.from(`xref\n0 ${objects.length + 1}\n0000000000 65535 f \n${entries}trailer\n<< /Size ${objects.length + 1} /Root 1 0 R >>\nstartxref\n${xref}\n%%EOF\n`)]);
}

before(async () => {
  browser = await launchBrowser();
  if (!browser) { unavailable = NO_BROWSER; return; }
  folder = await mkdtemp(path.join(os.tmpdir(), 'review-lens-previews-'));
  const repo = path.join(folder, 'repo');
  await mkdir(repo);
  const git = (...args) => exec('git', ['-C', repo, ...args]);
  await git('init', '-q', '-b', 'main');
  await writeFile(path.join(repo, pdfPath), beforePDF);
  await writeFile(path.join(repo, 'icon.svg'), '<svg xmlns="http://www.w3.org/2000/svg" width="64" height="64"><circle cx="32" cy="32" r="24" fill="red"/></svg>\n');
  await writeFile(path.join(repo, 'flow.mmd'), 'flowchart LR\n Request --> Save\n');
  await writeFile(path.join(repo, 'graph.dot'), 'digraph { rankdir=LR; Request -> Save; }\n');
  await writeFile(path.join(repo, 'design.md'), '# Design\n\n```mermaid\nsequenceDiagram\n  Client->>API: Send\n```\n');
  await writeFile(path.join(repo, 'alpha.svg'), '<svg xmlns="http://www.w3.org/2000/svg" width="64" height="64"><rect width="64" height="64" fill="red" opacity="0.5"/></svg>\n');
  await writeFile(path.join(repo, 'resize.svg'), '<svg xmlns="http://www.w3.org/2000/svg" width="64" height="64"><rect width="64" height="64" fill="red"/></svg>\n');
  await writeFile(path.join(repo, 'removed.svg'), '<svg xmlns="http://www.w3.org/2000/svg" width="32" height="32"><rect width="32" height="32" fill="red"/></svg>\n');
  await writeFile(path.join(repo, 'moved.svg'), '<svg xmlns="http://www.w3.org/2000/svg" width="64" height="64"><rect width="32" height="64" fill="red"/></svg>\n');
  // The same pixels, then with one more column of them.
  const tab = await browser.newPage();
  const [narrow, wide] = await tab.evaluate(() => [30, 31].map(width => {
    const canvas = Object.assign(document.createElement('canvas'), { width, height: 20 }), context = canvas.getContext('2d');
    for (let x = 0; x < width; x++) for (let y = 0; y < 20; y++) { context.fillStyle = (x * 7 + y * 5) % 3 ? '#222' : '#eee'; context.fillRect(x, y, 1, 1); }
    return canvas.toDataURL('image/png').split(',')[1];
  }));
  await tab.close();
  await writeFile(path.join(repo, 'wider.png'), Buffer.from(narrow, 'base64'));
  await git('add', '-A');
  await git('-c', 'user.name=Preview Test', '-c', 'user.email=test@example.invalid', '-c', 'commit.gpgsign=false', 'commit', '-qm', 'Base assets');
  await writeFile(path.join(repo, pdfPath), afterPDF);
  await writeFile(path.join(repo, 'icon.svg'), '<svg xmlns="http://www.w3.org/2000/svg" width="64" height="64"><circle cx="32" cy="32" r="24" fill="blue"/></svg>\n');
  await writeFile(path.join(repo, 'flow.mmd'), 'flowchart LR\n Request --> Validate --> Save\n');
  await writeFile(path.join(repo, 'graph.dot'), 'digraph { rankdir=LR; Request -> Validate -> Save; }\n');
  await writeFile(path.join(repo, 'design.md'), '# Design\n\n```mermaid\nsequenceDiagram\n  Client->>API: Send\n  API-->>Client: Done\n```\n');
  await writeFile(path.join(repo, 'alpha.svg'), '<!-- source changed, identical pixels -->\n<svg xmlns="http://www.w3.org/2000/svg" width="64" height="64"><rect width="64" height="64" fill="red" opacity="0.5"/></svg>\n');
  await writeFile(path.join(repo, 'resize.svg'), '<svg xmlns="http://www.w3.org/2000/svg" width="128" height="128"><rect width="128" height="128" fill="blue"/></svg>\n');
  await writeFile(path.join(repo, 'moved.svg'), '<svg xmlns="http://www.w3.org/2000/svg" width="64" height="64"><rect x="32" width="32" height="64" fill="blue"/></svg>\n');
  await writeFile(path.join(repo, 'wider.png'), Buffer.from(wide, 'base64'));
  await writeFile(path.join(repo, 'journey.mmd'), 'journey\n title My day\n section Work\n  Make tea: 5: Me\n section Evening\n  Read: 4: Me\n');
  await writeFile(path.join(repo, 'broken.mermaid'), 'flowchart ?? invalid diagram');
  await writeFile(path.join(repo, 'added.svg'), '<svg xmlns="http://www.w3.org/2000/svg" width="32" height="32"><rect width="32" height="32" fill="blue"/></svg>\n');
  await rm(path.join(repo, 'removed.svg'));
  await writeFile(path.join(repo, 'hostile.mmd'), `%%{init: {"securityLevel":"loose","htmlLabels":true}}%%\nflowchart LR\n A["<img src='https://preview-invalid.example/pixel' onerror='parent.previewEscaped=true'>"] --> B\n click B "javascript:parent.previewEscaped=true"\n`);
  const output = path.join(folder, 'previews.html');
  await runLens(['--repo', repo, '--worktree', '--no-gh', '--no-open', '--top', '0', '-o', output],
    { env: testEnvironment(path.join(folder, 'cache')) });
  report = pathToFileURL(output).href;
}, { timeout: 30_000 });

after(async () => {
  await browser?.close();
  if (folder) await rm(folder, { recursive: true, force: true });
});

async function preview(page, path) {
  const id = await page.evaluate(path => {
    const file = lens.files.find(file => file.path === path); lens.goFile(file); return file.i;
  }, path);
  const card = page.locator(`#file-${id}`);
  await card.locator('.ic-status').waitFor({ state: 'attached' });
  await page.waitForFunction(id => {
    const status = document.querySelector(`#file-${id} .ic-status`);
    return status && status.textContent !== 'Loading preview…';
  }, id);
  return card;
}

// Difference draws changed pixels in magenta.
async function highlighted(card) {
  return card.locator('canvas').evaluate(canvas => {
    const data = canvas.getContext('2d').getImageData(0, 0, canvas.width, canvas.height).data;
    for (let i = 0; i < data.length; i += 4) if (data[i] > 200 && data[i + 1] < 60 && data[i + 2] > 100 && data[i + 3] > 128) return true;
    return false;
  });
}

async function pixel(card, x, y) {
  return card.locator('canvas').evaluate((canvas, [x, y]) => [...canvas.getContext('2d').getImageData(
    Math.floor(canvas.width * x), Math.floor(canvas.height * y), 1, 1).data], [x, y]);
}

test('PDF versions are embedded offline and download the exact source bytes', { timeout: 30_000 }, async t => {
  if (unavailable) return t.skip(unavailable);
  const page = await newPage(browser, report, t);
  const card = await preview(page, pdfPath);
  assert.equal(await card.locator('.ic-status').textContent(), '');
  assert.ok(await card.locator('canvas').isVisible());
  assert.match(await card.locator('.ic-dimensions').textContent(), /144 × 96/);
  assert.ok(!(await card.textContent()).includes('no preview'));
  for (const [index, bytes] of [beforePDF, afterPDF].entries()) {
    const link = card.getByRole('link', { name: `Download the ${index ? 'After' : 'Before'} PDF` });
    assert.equal(await link.getAttribute('href'), `data:application/pdf;base64,${bytes.toString('base64')}`);
    const downloadEvent = page.waitForEvent('download');
    await link.click();
    const download = await downloadEvent;
    assert.equal(download.suggestedFilename(), `${index ? 'after' : 'before'}-arrow _left_.pdf`);
    assert.deepEqual(await readFile(await download.path()), bytes);
  }
  await assertCardGeometry(page);
  await page.setViewportSize({ width: 800, height: 900 });
  await assertCardGeometry(page);
  const bounds = await card.locator('.image-compare').boundingBox(), box = await card.locator('canvas').boundingBox();
  assert.ok(box.x >= bounds.x && box.x + box.width <= bounds.x + bounds.width + 1, 'PDF fits the preview panel');
  await card.getByRole('button', { name: 'Difference' }).click();
  assert.equal(await highlighted(card), true, 'the changed PDF stroke appears in the pixel difference');
  assert.match(await card.locator('.ic-stats').textContent(), /% of pixels changed/);
  await card.getByRole('button', { name: 'Next PDF page' }).click();
  await preview(page, pdfPath);
  assert.match(await card.locator('.ic-captions').textContent(), /Page 2 is only in After/);
  assert.equal(await card.locator('.ic-dimensions').textContent(), '144 × 96 pt');
  assert.equal(await card.getByLabel('Comparison mode').isVisible(), false, 'a page added on one side is not compared with an unrelated page');
});

test('SVG previews render alongside the source diff and survive folding', { timeout: 30_000 }, async t => {
  if (unavailable) return t.skip(unavailable);
  const page = await newPage(browser, report, t);
  let card = await preview(page, 'icon.svg');
  assert.equal(await card.locator('.ic-status').textContent(), '');
  assert.match(await card.locator('.fi').textContent(), /fill="blue"/);
  await page.evaluate(() => lens.run({ do: 'set', threshold: 100, fold: true }));
  await card.locator('.fold').first().waitFor();
  card = await preview(page, 'icon.svg');
  assert.ok(await card.locator('canvas').isVisible());
  await assertCardGeometry(page);
});

test('all comparison modes preserve pixels, scrub position and expanded state', { timeout: 30_000 }, async t => {
  if (unavailable) return t.skip(unavailable);
  const page = await newPage(browser, report, t);
  let card = await preview(page, 'icon.svg');
  assert.deepEqual(await crowded(page, '.image-compare', [390, 320]), []);
  card = await preview(page, 'icon.svg');
  assert.deepEqual((await pixel(card, 0.25, 0.5)).slice(0, 3), [255, 0, 0]);
  assert.deepEqual((await pixel(card, 0.75, 0.5)).slice(0, 3), [0, 0, 255]);
  await card.getByRole('button', { name: 'Wipe down' }).click();
  assert.deepEqual((await pixel(card, 0.5, 0.25)).slice(0, 3), [255, 0, 0]);
  assert.deepEqual((await pixel(card, 0.5, 0.75)).slice(0, 3), [0, 0, 255]);
  await card.getByRole('button', { name: 'Fade' }).click();
  await card.locator('canvas').focus(); await page.keyboard.press('End');
  assert.deepEqual((await pixel(card, 0.5, 0.5)).slice(0, 3), [0, 0, 255]);
  await page.keyboard.press('Home');
  assert.deepEqual((await pixel(card, 0.5, 0.5)).slice(0, 3), [255, 0, 0]);
  await card.getByRole('button', { name: 'Side by side' }).click();
  assert.deepEqual((await pixel(card, 0.25, 0.5)).slice(0, 3), [255, 0, 0]);
  assert.deepEqual((await pixel(card, 0.75, 0.5)).slice(0, 3), [0, 0, 255]);
  await card.getByRole('button', { name: 'Expand image comparison' }).click();
  const expanded = page.getByRole('dialog');
  await expanded.getByRole('button', { name: 'Wipe across' }).click();
  await expanded.locator('canvas').focus(); await page.keyboard.press('ArrowRight');
  assert.equal(await expanded.getByLabel('Comparison position').inputValue(), '5');
  await page.keyboard.press('Escape');
  assert.equal(await page.getByRole('dialog').count(), 0);
  card = await preview(page, 'icon.svg');
  assert.equal(await card.getByLabel('Comparison position').inputValue(), '5');
  await page.evaluate(() => lens.renderCard(lens.files.find(file => file.path === 'icon.svg')));
  card = await preview(page, 'icon.svg');
  assert.equal(await card.getByLabel('Comparison position').inputValue(), '5');
});

test('Fade ends on After alone, also where it is clear', { timeout: 30_000 }, async t => {
  if (unavailable) return t.skip(unavailable);
  const page = await newPage(browser, report, t);
  const card = await preview(page, 'moved.svg');
  await card.getByRole('button', { name: 'Fade' }).click();
  await card.locator('canvas').focus(); await page.keyboard.press('End');
  assert.equal((await pixel(card, 0.25, 0.5))[3], 0, 'nothing of Before is left');
  assert.deepEqual(await pixel(card, 0.75, 0.5), [0, 0, 255, 255]);
  await page.keyboard.press('Home');
  assert.deepEqual(await pixel(card, 0.25, 0.5), [255, 0, 0, 255]);
  assert.equal((await pixel(card, 0.75, 0.5))[3], 0);
});

test('an image one pixel wider differs in the new column and nowhere else', { timeout: 30_000 }, async t => {
  if (unavailable) return t.skip(unavailable);
  const page = await newPage(browser, report, t);
  const card = await preview(page, 'wider.png');
  assert.equal(await card.locator('.ic-dimensions').textContent(), '30 × 20 → 31 × 20 px');
  await card.getByRole('button', { name: 'Difference' }).click();
  assert.match(await card.locator('.ic-stats').textContent(), /^3\.2% of pixels changed/);
});

test('an expanded comparison closes on a click beside it, not on text selected past its edge', { timeout: 30_000 }, async t => {
  if (unavailable) return t.skip(unavailable);
  const page = await newPage(browser, report, t);
  const card = await preview(page, 'icon.svg');
  await card.getByRole('button', { name: 'Expand image comparison' }).click();
  const dialog = page.getByRole('dialog'), box = await dialog.boundingBox(), path = await dialog.locator('.ic-dialog-path').boundingBox();
  const y = path.y + path.height / 2;
  await page.mouse.move(path.x + 30, y); await page.mouse.down();
  await page.mouse.move(box.x - 10, y, { steps: 4 }); await page.mouse.up();
  assert.equal(await dialog.count(), 1);
  await page.mouse.click(box.x - 10, y);
  assert.equal(await dialog.count(), 0);
});

test('zoomed comparisons pan by dragging, the divider still drags, and choices carry over', { timeout: 30_000 }, async t => {
  if (unavailable) return t.skip(unavailable);
  const page = await newPage(browser, report, t);
  let card = await preview(page, 'resize.svg');
  await card.locator('.ic-show-difference').click();
  assert.equal(await card.getByRole('button', { name: 'Difference' }).getAttribute('aria-pressed'), 'true', 'the change count opens Difference');
  await card.getByRole('button', { name: 'Wipe across' }).click();
  for (let i = 0; i < 4; i++) await card.getByRole('button', { name: 'Zoom in' }).click();
  assert.equal(await card.locator('.ic-zoom-level').textContent(), '1600%');
  assert.equal(await card.locator('.ic-hint').textContent(), 'Drag to pan');
  const range = card.getByLabel('Comparison position'), box = await card.locator('canvas').boundingBox();
  await page.mouse.move(box.x + box.width / 2, box.y + 20); await page.mouse.down();
  await page.mouse.move(box.x + box.width * 0.75, box.y + 20, { steps: 4 }); await page.mouse.up();
  assert.equal(await range.inputValue(), '75', 'dragging the divider moves it');
  const before = await pixel(card, 0.05, 0.5);
  await page.mouse.move(box.x + box.width * 0.3, box.y + box.height / 2); await page.mouse.down();
  await page.mouse.move(box.x + box.width * 0.3 + 300, box.y + box.height / 2, { steps: 4 }); await page.mouse.up();
  assert.notDeepEqual(await pixel(card, 0.05, 0.5), before, 'dragging elsewhere pans');
  assert.equal(await range.inputValue(), '75', 'panning leaves the divider where it was');
  await card.locator('canvas').focus(); await page.keyboard.press('0');
  assert.equal(await card.locator('.ic-zoom-level').textContent(), 'Fit');
  await card.getByRole('button', { name: 'Side by side' }).click();
  card = await preview(page, 'icon.svg');
  assert.equal(await card.getByRole('button', { name: 'Side by side' }).getAttribute('aria-pressed'), 'true', 'a preview the reader has not set follows their last choice');
});

test('difference cancels identical translucent images and shared scale preserves size changes', { timeout: 30_000 }, async t => {
  if (unavailable) return t.skip(unavailable);
  const page = await newPage(browser, report, t);
  let card = await preview(page, 'alpha.svg');
  await card.getByRole('button', { name: 'Difference' }).click();
  assert.equal(await highlighted(card), false);
  assert.equal(await card.locator('.ic-stats').textContent(), 'Renders identically');
  card = await preview(page, 'icon.svg');
  await card.getByRole('button', { name: 'Difference' }).click();
  assert.equal(await highlighted(card), true);
  card = await preview(page, 'resize.svg');
  assert.equal(await card.locator('.ic-dimensions').textContent(), '64 × 64 → 128 × 128 px');
  await card.getByRole('button', { name: 'Side by side' }).click();
  assert.equal((await pixel(card, 0.05, 0.5))[3], 0, 'old smaller asset keeps empty space around it');
  assert.equal((await pixel(card, 0.95, 0.5))[3], 255, 'new larger asset fills its half');
});

test('DOT, Mermaid and Markdown diagrams render offline; invalid source stays reviewable', { timeout: 60_000 }, async t => {
  if (unavailable) return t.skip(unavailable);
  const page = await newPage(browser, report, t);
  await page.context().setOffline(true);
  for (const file of ['graph.dot', 'flow.mmd', 'design.md']) {
    const card = await preview(page, file);
    assert.equal(await card.locator('.ic-status').textContent(), '');
    assert.ok(await card.locator('canvas').isVisible());
    assert.ok(await card.locator('.r, .r2').count() > 0, 'the source diff remains available');
    await card.getByRole('button', { name: 'Difference' }).click();
    assert.ok(await card.locator('canvas').isVisible());
  }
  // A journey names each section in its band, in a colour that shows there.
  const journey = await preview(page, 'journey.mmd');
  assert.ok(await journey.locator('canvas').evaluate(canvas => {
    const { width, height } = canvas, { data } = canvas.getContext('2d').getImageData(width * 0.24, height * 0.155, width * 0.16, height * 0.06);
    let dark = 0;
    for (let i = 0; i < data.length; i += 4) if (data[i + 3] > 200 && data[i] + data[i + 1] + data[i + 2] < 400) dark++;
    return dark;
  }) > 0, 'the section name shows');
  const broken = await preview(page, 'broken.mermaid');
  assert.match(await broken.locator('.ic-status').textContent(), /After:/);
  assert.match(await broken.locator('.fi').textContent(), /invalid diagram/);
  assert.equal(await broken.getByLabel('Comparison mode').isVisible(), false);
});

test('added and deleted images show a single side, and diagram input stays isolated', { timeout: 30_000 }, async t => {
  if (unavailable) return t.skip(unavailable);
  const page = await newPage(browser, report, t);
  for (const [file, caption, color] of [['added.svg', 'AfterNew file', [0, 0, 255]], ['removed.svg', 'BeforeDeleted file', [255, 0, 0]]]) {
    const card = await preview(page, file);
    assert.equal(await card.locator('.ic-captions').textContent(), caption);
    assert.equal(await card.getByLabel('Comparison mode').isVisible(), false);
    assert.deepEqual((await pixel(card, 0.5, 0.5)).slice(0, 3), color);
  }
  const requests = [];
  page.on('request', request => { if (/^https?:/.test(request.url())) requests.push(request.url()); });
  await preview(page, 'hostile.mmd');
  assert.equal(await page.evaluate(() => window.previewEscaped), undefined);
  assert.deepEqual(requests, [], 'diagram labels cannot initiate network requests');
  const sandboxes = await page.locator('.preview-render-sandbox').evaluateAll(elements => elements.map(frame => frame.getAttribute('sandbox')));
  assert.ok(sandboxes.length > 0);
  assert.ok(sandboxes.every(value => value === 'allow-scripts'), 'renderers never get the report origin');
});
