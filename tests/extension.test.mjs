import assert from 'node:assert/strict';
import { after, before, test } from 'node:test';
import { cp, mkdtemp, readFile, rm, writeFile } from 'node:fs/promises';
import { createServer } from 'node:http';
import os from 'node:os';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { chromium } from 'playwright';

const extensionPath = fileURLToPath(new URL('../extension/', import.meta.url));
const extensionOrigin = 'chrome-extension://oapemilbnnlfkmoipbcljnffpjhmjbdi';
const origin = 'http://127.0.0.1';
let context;
let folder;
let report;
let unavailable;

function listen(server, port) {
  return new Promise((resolve, reject) => {
    server.once('error', reject);
    server.listen(port, '127.0.0.1', resolve);
  });
}

async function launchExtension(directory) {
  const browser = await chromium.launchPersistentContext('', {
    channel: 'chromium', executablePath: process.env.REVIEW_LENS_CHROMIUM || undefined, headless: true,
    args: [`--disable-extensions-except=${directory}`, `--load-extension=${directory}`],
  });
  await browser.route('http://127.0.0.1:7716/open', route => {
    assert.match(route.request().postDataJSON().pr, /^example\/project#4[23]$/);
    assert.equal(route.request().headers().origin, extensionOrigin);
    return route.fulfill({
      status: 200, contentType: 'application/json',
      headers: {'Access-Control-Allow-Origin': extensionOrigin},
      body: JSON.stringify({url: `${origin}:${report.address().port}/`}),
    });
  });
  return browser;
}

before(async () => {
  folder = await mkdtemp(path.join(os.tmpdir(), 'review-lens-extension-'));
  report = createServer((_request, response) => {
    response.writeHead(200, {'Content-Type': 'text/html', 'Content-Security-Policy': 'frame-ancestors chrome-extension: safari-web-extension:'});
    response.end('<!doctype html><title>Lens report</title><h1 id="proof">Review Lens report</h1>');
  });
  await listen(report, 0);
  try {
    context = await launchExtension(extensionPath);
  } catch (error) {
    if (!/Executable doesn't exist/.test(error.message)) throw error;
    unavailable = 'Playwright Chromium is not installed.';
  }
}, {timeout: 30_000});

after(async () => {
  await context?.close();
  await new Promise(resolve => report?.close(resolve) ?? resolve());
  if (folder) await rm(folder, {recursive: true, force: true});
});

test('the browser redirects PRs even when an existing GitHub tab has no content script', {timeout: 30_000}, async t => {
  if (unavailable) return t.skip(unavailable);
  // Simulate tabs left open across an extension update. The browser worker
  // is running but there is no listener in the list or the destination.
  await cp(extensionPath, folder, {recursive: true});
  const file = path.join(folder, 'manifest.json');
  const manifest = JSON.parse(await readFile(file, 'utf8'));
  delete manifest.content_scripts;
  await writeFile(file, JSON.stringify(manifest));
  const browser = await launchExtension(folder);
  t.after(() => browser.close());
  if (!browser.serviceWorkers().length) await browser.waitForEvent('serviceworker', {timeout: 10_000});
  const list = 'https://github.com/example/project/pulls?q=is%3Aopen';
  const body = `<a href="/example/project/pull/42">PR</a>
    <button onclick="history.pushState({}, '', '/example/project/pull/43/files')">Files</button>`;
  await browser.route('https://github.com/**', route => route.fulfill({contentType: 'text/html', body}));
  const page = await browser.newPage();
  await page.goto(list);
  for (const selector of ['a', 'button']) {
    await page.locator(selector).click({noWaitAfter: true});
    await page.waitForURL(`${extensionOrigin}/viewer.html?**`, {timeout: 8000});
    assert.equal(await page.frameLocator('#report').locator('#proof').textContent(), 'Review Lens report');
    await page.goBack();
    assert.equal(page.url(), list);
  }
});

test('a GitHub PR opens the embedded Review Lens report', {timeout: 30_000}, async t => {
  if (unavailable) return t.skip(unavailable);
  const page = await context.newPage();
  await page.route('https://github.com/**', route => route.fulfill({contentType: 'text/html', body: '<!doctype html><title>GitHub</title>'}));
  await page.goto('https://github.com/example/project/pull/42/files', {waitUntil: 'commit'});
  await page.waitForURL(/chrome-extension:\/\/.*\/viewer\.html\?/, {timeout: 10_000});
  assert.match(page.url(), /pr=example%2Fproject%2342/);
  assert.equal(await page.frameLocator('#report').locator('#proof').textContent(), 'Review Lens report');
  assert.match(await page.locator('#github').getAttribute('href'), /review-lens=off/);
  await page.locator('#github').click();
  await page.waitForURL(/github\.com\/example\/project\/pull\/42\/files\?review-lens=off/);
  await page.close();
});

test('a report with a bar of its own gets the whole tab and names it, and an error brings the bar back', {timeout: 30_000}, async t => {
  if (unavailable) return t.skip(unavailable);
  const page = await context.newPage();
  await page.route('https://github.com/**', route => route.fulfill({contentType: 'text/html', body: '<!doctype html><title>GitHub</title>'}));
  await page.route(`${origin}:${report.address().port}/`, route => route.fulfill({
    contentType: 'text/html',
    body: `<script>const tell = message => parent.postMessage(message, '${extensionOrigin}');
      tell({type: 'review-lens-page'}); tell({type: 'review-lens-page', title: 'Retry once'});</script>
      <button onclick="tell({type: 'review-lens-load-error', message: 'GitHub unavailable'})">Fail</button>`,
  }));
  await page.goto('https://github.com/example/project/pull/42', {waitUntil: 'commit'});
  await page.waitForURL(/viewer\.html\?/, {timeout: 10_000});
  const fail = page.frameLocator('#report').locator('button');
  await fail.waitFor();
  await page.waitForFunction(() => document.title === 'Retry once');
  assert.equal(await page.locator('#bar').isVisible(), false);
  assert.deepEqual(await page.locator('#report').evaluate(frame => { const r = frame.getBoundingClientRect(); return [r.top, r.height === innerHeight]; }), [0, true]);
  await fail.click();
  await page.locator('#retry:visible').waitFor();
  assert.match(await page.locator('#github:visible').getAttribute('href'), /review-lens=off/);
  await page.close();
});

test('without its companion it gives the command that starts it, and opens the review once that runs', {timeout: 30_000}, async t => {
  if (unavailable) return t.skip(unavailable);
  const page = await context.newPage();
  t.after(() => page.close());
  let running = false;
  await page.route('https://github.com/**', route => route.fulfill({contentType: 'text/html', body: '<!doctype html><title>GitHub</title>'}));
  await page.route('http://127.0.0.1:7716/open', route => running ? route.fallback() : route.abort());
  await page.goto('https://github.com/example/project/pull/42', {waitUntil: 'commit'});
  await page.locator('#start').waitFor();
  assert.match(await page.locator('#status').innerText(), /isn’t running on this computer\s+Paste this in a terminal, and the review opens here:\s+~\/\.local\/bin\/review-lens extension-server\s+Copy$/);
  assert.match(await page.locator('#bar').innerText(), /^example\/project #42\s+GitHub$/);
  running = true;
  assert.equal(await page.frameLocator('#report').locator('#proof').textContent(), 'Review Lens report');
  await page.locator('#status').waitFor({state: 'hidden'});
});

test('what comes before the page has the page\'s colours, in both themes', async () => {
  const [page, look] = await Promise.all(['../assets/report.css', '../extension/look.css'].map(name => readFile(new URL(name, import.meta.url), 'utf8')));
  const colours = [...look.matchAll(/(--[\w-]+): light-dark\((#\w+), (#\w+)\)/g)];
  assert.ok(colours.length > 8);
  for (const [, name, ...both] of colours) {
    assert.deepEqual([...page.matchAll(new RegExp(`^  ${name}: (#\\w+);`, 'gm'))].map(found => found[1]).slice(0, 2), both, name);
  }
});

for (const navigation of ['link', 'direct', 'pushState']) {
  test(`one Back returns to the filtered PR list after a GitHub ${navigation} navigation`, {timeout: 20_000}, async t => {
    if (unavailable) return t.skip(unavailable);
    const page = await context.newPage();
    const list = 'https://github.com/example/project/pulls?q=is%3Aopen+author%3Ame';
    const body = `<!doctype html><title>Pull requests</title>
      <a href="/example/project/pull/43/files">PR</a>
      <button onclick="history.pushState({}, '', '/example/project/pull/43/files')">PR</button>`;
    let prRequests = 0;
    await page.route('https://github.com/**', route => {
      if (route.request().url().includes('/pull/')) prRequests++;
      return route.fulfill({contentType: 'text/html', body});
    });
    await page.goto(list);
    if (navigation === 'direct') {
      await page.goto('https://github.com/example/project/pull/43/files', {waitUntil: 'commit'});
    } else {
      await page.locator(navigation === 'link' ? 'a' : 'button').click({noWaitAfter: true});
    }
    await page.waitForURL(`${extensionOrigin}/viewer.html?**`);
    assert.match(page.url(), /pr=example%2Fproject%2343/);
    assert.equal(await page.frameLocator('#report').locator('#proof').textContent(), 'Review Lens report');
    assert.equal(prRequests, navigation === 'direct' ? 1 : 0);
    await page.goBack();
    assert.equal(page.url(), list);
    assert.equal(await page.title(), 'Pull requests');
    await page.close();
  });
}

test('a PR kept on GitHub stays there through its pages, until the tab leaves it', {timeout: 30_000}, async t => {
  if (unavailable) return t.skip(unavailable);
  const page = await context.newPage();
  const pull = 'https://github.com/example/project/pull/42';
  await page.route('https://github.com/**', route => route.fulfill({contentType: 'text/html', body: `<!doctype html><title>GitHub</title>
    <a id="files" href="/example/project/pull/42/files">Files</a>
    <button id="commits" onclick="history.pushState({}, '', '/example/project/pull/42/commits')">Commits</button>
    <button id="list" onclick="history.pushState({}, '', '/example/project/pulls')">Pull requests</button>
    <a id="pr" href="/example/project/pull/42">PR</a>`}));
  await page.goto(`${pull}?review-lens=off`);
  const stays = async address => {
    await page.waitForTimeout(700);  // Time for the worker, which sees each navigation too
    assert.equal(page.url(), address);
  };
  await stays(`${pull}?review-lens=off`);
  await page.locator('#files').click();
  await stays(`${pull}/files`);
  await page.locator('#commits').click();
  await stays(`${pull}/commits`);
  await page.reload();
  await stays(`${pull}/commits`);
  await page.locator('#list').click();
  await page.locator('#pr').click({noWaitAfter: true});
  await page.waitForURL(`${extensionOrigin}/viewer.html?**`);
  await page.close();
});

test('turning off the extension leaves normal GitHub navigation alone', {timeout: 20_000}, async t => {
  if (unavailable) return t.skip(unavailable);
  const popup = await context.newPage();
  await popup.goto(`${extensionOrigin}/popup.html`);
  await popup.evaluate(() => chrome.storage.local.set({enabled: false}));
  await popup.reload();
  await popup.locator('label:visible').waitFor();
  assert.equal(await popup.locator('#enabled').isChecked(), false);
  const page = await context.newPage();
  t.after(async () => {
    await popup.evaluate(() => chrome.storage.local.set({enabled: true}));
    await popup.close();
    await page.close();
  });
  await page.route('https://github.com/**', route => route.fulfill({contentType: 'text/html', body: '<!doctype html><title>GitHub</title>'}));
  const url = 'https://github.com/example/project/pull/43/files';
  await page.goto(url, {waitUntil: 'networkidle'});
  assert.equal(page.url(), url);
  assert.equal(await page.title(), 'GitHub');
});

test('a late GitHub failure can be retried without adding a Back step', {timeout: 20_000}, async t => {
  if (unavailable) return t.skip(unavailable);
  const page = await context.newPage();
  const list = 'https://github.com/example/project/pulls';
  await page.route('https://github.com/**', route => route.fulfill({contentType: 'text/html', body: '<a href="/example/project/pull/42">PR</a>'}));
  await page.route(`${origin}:${report.address().port}/`, route => route.fulfill({
    contentType: 'text/html',
    body: `<script>parent.postMessage({type: 'review-lens-load-error', message: 'GitHub unavailable'}, '${extensionOrigin}')</script>`,
  }), {times: 1});
  await page.goto(list);
  await page.locator('a').click({noWaitAfter: true});
  await page.locator('#retry:visible').waitFor();
  assert.equal(await page.locator('#status-detail').textContent(), 'GitHub unavailable');
  await page.locator('#retry').click();
  assert.equal(await page.frameLocator('#report').locator('#proof').textContent(), 'Review Lens report');
  await page.goBack();
  assert.equal(page.url(), list);
  await page.close();
});
