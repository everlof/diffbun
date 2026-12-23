// End-to-end checks against the generated real reports, including the native Undo path.
import assert from 'node:assert/strict';
import {createHash} from 'node:crypto';
import {readFile} from 'node:fs/promises';
import {chromium} from 'playwright';

const origin = process.argv[2] || 'http://127.0.0.1:64305/';
const examples = JSON.parse(await readFile(new URL('./examples.json', import.meta.url), 'utf8'));

// What a shared link shows, read the way Slack reads a page: the first 32 KB of it, without running it.
const get = async address => {
  const response = await fetch(new URL(address, origin));
  assert.equal(response.status, 200, address);
  return {type: response.headers.get('content-type'), bytes: Buffer.from(await response.arrayBuffer())};
};
const size = ({type, bytes}) => (assert.equal(type, 'image/png'), [bytes.readUInt32BE(16), bytes.readUInt32BE(20)]);
const text = value => value.replace(/&(amp|lt|gt|quot|#x27);/g, (_, name) => ({amp: '&', lt: '<', gt: '>', quot: '"', '#x27': "'"})[name]);
for (const name of ['index', ...examples.map(example => example.id)]) {
  const {bytes} = await get(`${name}.html`);
  // Apple's previews (Messages, Mail, Notes) show nothing for a page over 1 MB.
  assert.ok(bytes.length < 1024 * 1024, `${name}.html is ${bytes.length} bytes`);
  const start = bytes.subarray(0, 32768).toString();
  const tags = Object.fromEntries([...start.matchAll(/<meta (?:property|name)="([^"]+)" content="([^"]*)">/g)].map(([, key, value]) => [key, text(value)]));
  for (const key of ['description', 'og:type', 'og:site_name', 'og:title', 'og:description', 'og:url', 'og:image', 'og:image:type',
    'og:image:width', 'og:image:height', 'og:image:alt', 'twitter:card', 'twitter:image:alt']) assert.ok(tags[key], `${name}.html: ${key}`);
  assert.equal(tags['og:title'], text(start.match(/<title>(.*?)<\/title>/)[1]));
  assert.equal(start.match(/<link rel="canonical" href="([^"]+)">/)?.[1], tags['og:url']);
  assert.ok(tags['og:url'].endsWith(['index', 'vite'].includes(name) ? '/' : `/${name}.html`), tags['og:url']);
  assert.equal(tags['twitter:card'], 'summary_large_image');
  // The picture's address is absolute and changes with the picture.
  const address = new URL(tags['og:image']);
  assert.equal(address.protocol, 'https:');
  const picture = await get(address.pathname.split('/').pop() + address.search);
  assert.equal(address.searchParams.get('v'), createHash('sha256').update(picture.bytes).digest('hex').slice(0, 12));
  assert.deepEqual(size(picture), [Number(tags['og:image:width']), Number(tags['og:image:height'])]);
  // Meta's limit for WhatsApp is 600 KB, and WhatsApp is reported to leave out pictures over 300.
  assert.ok(picture.bytes.length < 300 * 1024, `the picture is ${picture.bytes.length} bytes`);
  assert.deepEqual(size(await get(start.match(/<link rel="icon" href="([^"]+\.png)" sizes="32x32">/)[1])), [32, 32]);
  assert.deepEqual(size(await get(start.match(/<link rel="apple-touch-icon" href="([^"]+)">/)[1])), [180, 180]);
  assert.equal(start.match(/<link rel="icon" type="image\/svg\+xml"/g)?.length, 1, `${name}.html: one drawn icon, the report's`);
}
console.log('Shared links: every page is under 1 MB and has its tags in its first 32 KB, and the picture and the icons are there.');
// Chrome when it is installed, as for the review page's tests, and otherwise Playwright's own Chromium.
const browser = await chromium.launch({channel: 'chrome', headless: true}).catch(e => {
  if (!/Chromium distribution 'chrome' is not found|Executable doesn't exist/.test(e.message)) throw e;
  return chromium.launch({headless: true});
});

// The README and AGENTS.md as they are published, which a working repository can keep in public/.
const published = name => readFile(new URL(`../public/${name}`, import.meta.url), 'utf8')
  .catch(() => readFile(new URL(`../${name}`, import.meta.url), 'utf8'));

// Getting started is what the page is for: one prompt, there at once at any size, and one filled button, which copies it.
async function checkStart() {
  const flat = value => value.replace(/\s+/g, ' ').trim();
  const [readme, guide] = await Promise.all(['README.md', 'AGENTS.md'].map(published));
  for (const [width, height] of [[1440, 900], [1024, 768], [390, 844], [320, 568]]) {
    const context = await browser.newContext({viewport: {width, height}, permissions: ['clipboard-read', 'clipboard-write']});
    const page = await context.newPage();
    await page.goto(origin);
    const copy = page.locator('#demo-copy');
    await copy.waitFor();
    await page.evaluate(() => Promise.all(document.getAnimations().map(coming => coming.finished)));
    assert.equal(await page.locator('#demo-welcome .btn.primary:visible').count(), 1);
    const prompt = await page.locator('#demo-prompt').innerText();
    // The agent finds the rest in AGENTS.md, and the README hands over the same prompt.
    assert.ok(prompt.includes(` ${await page.locator('.demo-repository').getAttribute('href')}/blob/main/AGENTS.md `), prompt);
    assert.ok(flat(readme).includes(flat(prompt)), 'the README has another prompt');
    assert.ok(guide.includes('review-lens prs'), 'AGENTS.md says how to find a pull request');
    const before = await copy.boundingBox();
    assert.ok(before.y + before.height <= height, `at ${width} by ${height} the button is there without scrolling`);
    await copy.click();
    await page.locator('#demo-copy-status').filter({hasText: /^Copied/}).waitFor();
    assert.equal(await page.evaluate(() => navigator.clipboard.readText()), prompt);
    assert.deepEqual(await copy.boundingBox(), before, 'nothing moves when it was copied');
    await context.close();
  }
  // Where the page can't write to the clipboard, the prompt is selected to copy by hand.
  const page = await browser.newPage();
  await page.addInitScript(() => { navigator.clipboard.writeText = () => Promise.reject(new Error('not allowed')); });
  await page.goto(origin);
  await page.locator('#demo-copy').click();
  await page.locator('#demo-copy-status').filter({hasText: /^Selected/}).waitFor();
  assert.equal(flat(await page.evaluate(() => getSelection().toString())), flat(await page.locator('#demo-prompt').innerText()));
  await page.close();
  console.log('Getting started: one prompt, the README\'s, in the first screen at every size, and it can be copied.');
}

async function checkPicker() {
  const page = await browser.newPage({viewport: {width: 1024, height: 768}});
  const errors = [];
  page.on('pageerror', err => errors.push(err.message));
  const language = value => page.locator(`#demo-languages [data-language="${value}"]`);
  const links = page.locator('.demo-example-open:visible');
  const visible = () => links.evaluateAll(items => items.map(a => new URL(a.href).pathname.split('/').pop()));
  const examplesView = async () => { await page.locator('#demo-menu').click(); await page.locator('#demo-pick').click(); };
  await page.goto(origin);
  await page.locator('#demo-pick').click();
  assert.equal(await page.locator('#demo-start').isVisible(), false);
  assert.equal(await language('').getAttribute('aria-pressed'), 'true');
  const groups = [...new Set(examples.map(e => e.language))].sort();
  assert.deepEqual(groups, ['C', 'CSS', 'SVG', 'TypeScript', 'YAML', 'Zig']);
  const chips = await language('').boundingBox();
  for (const lang of [...groups, '']) {
    const matches = examples.filter(e => !lang || e.language === lang);
    await language(lang).click();
    assert.equal(new URL(page.url()).searchParams.get('lang'), lang || null);
    assert.equal(await language(lang).getAttribute('aria-pressed'), 'true');
    assert.equal(await page.locator('#demo-languages [aria-pressed=true]').count(), 1);
    assert.deepEqual(await visible(), matches.map(e => e.id + '.html'));
    assert.equal(await page.locator('#demo-results').innerText(), `${matches.length} of ${examples.length} PRs`);
    assert.equal(await page.locator('#demo-snippet').isVisible(), matches.length === 1);
    if (matches.length === 1) assert.ok(await page.locator('#demo-snippet code[data-kind="1"]').count());
    assert.deepEqual(await language('').boundingBox(), chips, 'a filter stays under the pointer');
    assert.ok(await page.locator('#demo-welcome').evaluate(el => el.scrollWidth <= el.clientWidth));
  }
  await language('C').press('Enter');
  assert.deepEqual(await visible(), ['ch32fun.html', 'redis.html', 'littlefs.html', 'lvgl.html']);
  await page.locator('#demo-back').click();
  assert.equal(await page.locator('#demo-prompt').isVisible(), true);
  await page.locator('#demo-pick').click();
  await links.first().click();
  // An example opens as it is: neither the panel nor the tour starts by itself.
  await page.waitForURL(/ch32fun\.html/);
  await page.locator('[data-demo-scenario=api]').waitFor({state: 'attached'});
  assert.equal(await page.evaluate(() => lens.S.view), 'unified');
  assert.equal(await page.evaluate(() => lens.state().selected.path), 'examples/i2c_slave/i2c_slave.h');
  assert.equal(await page.locator('dialog[open]').count(), 0);
  await examplesView();
  assert.equal(await language('C').getAttribute('aria-pressed'), 'true');
  await links.nth(2).click();
  await page.waitForURL(/littlefs\.html/);
  await examplesView();
  for (const width of [390, 375, 320]) {
    await page.setViewportSize({width, height: 812});
    for (const lang of ['', 'C', 'Zig']) {
      await language(lang).click();
      assert.ok(await page.locator('#demo-welcome').evaluate(el => el.scrollWidth <= el.clientWidth));
      assert.equal(await links.count(), lang === '' ? examples.length : lang === 'C' ? 4 : 1);
    }
  }
  await links.first().click();
  await page.waitForURL(/bun\.html/);
  await examplesView();
  assert.equal(await language('Zig').getAttribute('aria-pressed'), 'true');
  await language('C').click();
  await page.locator('#demo-close').click();
  for (const [id, view] of [['redis', 'api'], ['littlefs', 'api'], ['lvgl', 'graph'], ['ch32fun', 'firmware']]) {
    await examplesView();
    await page.locator(`.demo-shortcut[href*="/${id}.html"]`).click();
    await page.waitForURL(url => url.pathname.endsWith('/' + id + '.html') && url.searchParams.get('demo') === view);
    if (view === 'firmware') {
      await page.locator('.demo-build-metrics').waitFor();
      assert.ok(await page.locator('#firmware-body').evaluate(el => el.scrollWidth <= el.clientWidth));
      await page.locator('#firmware-close').click();
    } else {
      await page.locator(view === 'api' ? '.vis-decl' : '#map-graph .map-wires > path').first().waitFor({state:'attached'});
      await page.locator('#map-close').click();
    }
  }
  // A link to the examples in a language shows those, before anything was closed.
  const context = await browser.newContext();
  const linked = await context.newPage();
  await linked.goto(new URL('ch32fun.html?lang=C', origin).href);
  await linked.locator('#demo-picker').waitFor();
  assert.equal(await linked.locator('.demo-example-open:visible').count(), 4);
  await context.close();
  assert.deepEqual(errors, []);
  await page.close();
  console.log('Examples: language filters, mobile layouts and the way from one to another passed.');
}

try {
  await checkStart();
  await checkPicker();
  for (const example of examples) {
    const context = await browser.newContext({viewport: {width: 1440, height: 900}});
    const page = await context.newPage();
    const errors = [], apiRequests = [];
    page.on('pageerror', error => errors.push(error.message));
    page.on('request', request => { if (new URL(request.url()).pathname.startsWith('/api/')) apiRequests.push(request.url()); });
    await page.goto(new URL(`${example.id}.html`, origin).href);
    await page.locator('#demo-welcome').waitFor({state: 'visible'});
    // The way to the source, and whose pull request it is.
    const repository = await page.locator('.demo-repository').getAttribute('href');
    assert.match(repository, /^https:\/\/github\.com\/[\w-]+\/diffbun$/);
    assert.ok(await page.evaluate(() => lens.META.pr.author), 'the person who opened it');
    assert.match(await (await context.request.get(new URL(await page.locator('#demo-picker a[href="licenses.txt"]').getAttribute('href'), origin).href)).text(),
      new RegExp(`https://github\\.com/${example.repo}\n`));
    assert.equal(await page.evaluate(() => lens.files.length), example.files);
    assert.equal(await page.evaluate(() => lens.shown.length), example.files);
    assert.equal(await page.evaluate(() => lens.META.host), undefined);
    assert.equal(await page.evaluate(() => lens.COMMITS.length), example.historyCommits || 0);
    await page.locator('#demo-tour-start').click();
    assert.equal(await page.locator('#demo-welcome').isVisible(), false);
    assert.ok(await page.locator('#files > .file').count());
    await page.locator('#demo-tour').waitFor({state: 'visible'});
    const steps = example.analysis || example.showcase === 'firmware' ? 7 : 6;
    for (let step = 1; step <= steps; step++) {
      assert.equal(await page.locator('#demo-tour').getAttribute('data-step'), String(step));
      assert.equal(await page.locator('#demo-tour-back').isVisible(), step > 1);
      assert.equal(await page.locator('#facets-box').evaluate(el => el.open), step === 2);
      if (step === 3) assert.equal(await page.locator('#demo-tour-title').innerText(), example.question);
      if (step === 2) {
        assert.ok(await page.locator('#facets .chip').count() > 0);
        assert.equal(await page.evaluate(() => lens.shown.length), example.files);
        assert.equal(await page.locator('#side-scroll').evaluate(el => el.scrollTop), 0);
      }
      assert.equal(await page.evaluate(() => getComputedStyle(document.querySelector('.shell')).filter), 'none');
      assert.equal(await page.locator('#demo-tour-card').evaluate(el => { const r = el.getBoundingClientRect(); return r.left >= 0 && r.top >= 0 && r.right <= innerWidth && r.bottom <= innerHeight; }), true);
      await page.locator('#demo-tour-next').click();
    }
    assert.equal(await page.locator('#demo-tour').isVisible(), false);
    assert.equal(await page.locator('#facets-box').evaluate(el => el.open), false);
    assert.equal(await page.locator('#chat-status').innerText(), 'Scripted demo');
    assert.equal(await page.locator('#chat-form').isVisible(), false);
    if (example.visuals) {
      await page.locator('[data-demo-scenario="visuals"]').click();
      await page.locator('#map-dialog').waitFor({state: 'visible'});
      assert.deepEqual(await page.locator('#visual-views [data-view]').evaluateAll(tabs => tabs.map(t => t.dataset.view)), ['folders', 'moves', 'strips', 'api', 'graph']);
      assert.ok(await page.locator('.vis-tile').count() > 0);
      await page.locator('#map-search').fill('packages/vite/src/node');
      assert.equal(await page.evaluate(() => lens.shown.length), example.files);
      await page.locator('#map-search').fill('');
      await page.locator('[data-view="moves"]').click();
      assert.ok(await page.locator('[data-route]').count() > 0);
      await page.locator('[data-route]').first().click();
      assert.ok(await page.locator('.vis-match [data-row]').count() > 0);
      await page.locator('[data-view="strips"]').click();
      assert.ok(await page.locator('a.vis-strip').count() > 0);
      await page.locator('[data-view="api"]').click();
      assert.ok(await page.locator('.vis-decl').count() > 0);
      await page.locator('#map-close').click();
      await page.locator('[data-demo-scenario="map"]').click();
      assert.equal(await page.locator('#map-search').inputValue(), example.mapPath);
      assert.equal(await page.evaluate(() => lens.shown.length), example.files);
      assert.ok(await page.locator('#map-graph .map-wires > path').count() > 0);
      const file = page.locator('.map-node').first();
      const index = Number(await file.getAttribute('data-file'));
      await file.click();
      assert.equal(await page.locator('#map-dialog').isVisible(), false);
      assert.equal(await page.evaluate(() => Number(document.querySelector('.file.cur').dataset.i)), index);
    }
    if (example.showcase === 'firmware') {
      await page.locator('[data-demo-scenario=firmware]').click();
      await page.locator('.demo-build-metrics').waitFor();
      assert.deepEqual(await page.locator('.demo-build-metrics b').allTextContents(), ['+204 B', '+32 B', '+28 B']);
      assert.deepEqual(await page.locator('.demo-build-metrics span').allTextContents(),
        ['1,064 B → 1,268 B', '44 B → 76 B', '20 B → 48 B']);
      const tracks = await page.locator('#firmware-body .fw-track').evaluateAll(all => all.map(el => { const r = el.getBoundingClientRect(); return [r.left, r.right].map(Math.round).join('–'); }));
      assert.equal(new Set(tracks).size, 1, `the bars start and end together: ${tracks.join(', ')}`);
      await page.locator('#firmware-body summary').click();
      assert.deepEqual(await page.locator('#firmware-body details a').evaluateAll(as => as.map(a => a.href.split('/').pop())),
        [example.base, example.head]);
      const symbols = page.locator('#firmware-body .fw-symbol');
      assert.equal(await symbols.count(), 5);
      for (const [name, file, line] of [['I2C1_EV_IRQHandler', 'h', 132], ['i2c_slave_state', 'h', 54],
        ['onWrite', 'c', 11], ['main', 'c', 15], ['SetupI2CSlave', 'h', 56]]) {
        await symbols.filter({hasText: name}).click();
        await page.waitForFunction(([file, line]) => lens.state().selected?.path === 'examples/i2c_slave/i2c_slave.' + file &&
          lens.state().selected?.line === line, [file, line]);
        if (name === 'onWrite') await page.locator('.fw-inline').filter({hasText: 'onWrite · 30 B'}).first().waitFor();
        await page.locator('#firmware-btn').click();
      }
      await page.locator('#firmware-close').click();
      await page.locator('#chat-btn').click();
    }
    if (example.language === 'C') {
      const names = {
        ch32fun: ['onWrite'],
        redis: ['dictInitIterator', 'dictInitSafeIterator', 'dictResetIterator'],
        littlefs: ['LFS_DISK_VERSION', 'LFS_DISK_VERSION_MAJOR', 'LFS_DISK_VERSION_MINOR',
          'LFS_VERSION', 'LFS_VERSION_MAJOR', 'LFS_VERSION_MINOR'],
        lvgl: ['lv_array_remove_unordered'],
      }[example.id];
      await page.locator('[data-demo-scenario=api]').click();
      await page.locator('.vis-decl').first().waitFor();
      const actual = await page.locator('.vis-decl strong').allTextContents();
      assert.deepEqual(actual.sort(), (example.id === 'redis' ? names.concat(names) : names).sort());
      assert.equal((await page.locator('.vis-main').innerText()).includes('C source coverage is incomplete'),
        ['ch32fun', 'lvgl'].includes(example.id));
      await page.locator('.vis-decl').first().getByText(/^Line /).first().click();
      await page.locator('#map-dialog').waitFor({state: 'hidden'});
      assert.ok(await page.evaluate(() => lens.state().selected.path.match(/\.[ch]$/)));
      await page.locator('[data-demo-scenario=map]').click();
      await page.locator('#map-graph .map-wires > path').first().waitFor({state: 'attached'});
      await page.locator('#map-close').click();
    }
    if (example.historyCommits) {
      await page.locator('[data-demo-scenario="timeline"]').click();
      assert.equal(await page.locator('.vis-commit').count(), example.historyCommits);
      await page.locator('.vis-commit').last().click();
      assert.ok(await page.locator('#vis-inspector .vis-rank').count() > 0);
      await page.locator('#vis-inspector .vis-rank').first().click();
      assert.equal(await page.locator('#map-dialog').isVisible(), false);
    }
    await page.locator('[data-demo-scenario="focus"]').click();
    await page.waitForFunction(() => lens.lens?.count > 0);
    const count = await page.evaluate(() => lens.lens.count);
    assert.ok(count >= 1);
    assert.ok(await page.locator('#lens-bar').isVisible());

    if (example.test) {
      await page.locator('[data-demo-scenario="test"]').click();
      await page.waitForFunction(path => lens.shown.length === 1 && lens.shown[0].path === path, example.test);
      if (example.testLine) await page.waitForFunction(line => lens.state().selected?.line === line, example.testLine);
      assert.equal(await page.evaluate(() => lens.lens), null);
      await page.locator('#chat-log [data-undo]').last().click();
      await page.waitForFunction(total => lens.shown.length === total && lens.lens?.count > 0, example.files);
      assert.equal(await page.evaluate(() => lens.lens.count), count);
    }

    if (example.asset) {
      await page.locator('[data-demo-scenario="image"]').click();
      await page.waitForFunction(path => lens.shown.length === 1 && lens.shown[0].path === path, example.asset);
      await page.locator('.image-compare .ic-canvas').waitFor({state: 'visible'});
      await page.waitForFunction(() => !document.querySelector('.image-compare.ic-pending, .image-compare.ic-busy'));
      if (example.imageDiff) {
        for (const mode of ['wipeHorizontal', 'fade', 'difference', 'sideBySide']) {
          const button = page.locator(`.image-compare [data-mode="${mode}"]`);
          await button.click();
          assert.equal(await button.getAttribute('aria-pressed'), 'true');
        }
      }
    }
    if (example.analysis) {
      await page.locator('[data-demo-scenario="audit"]').click();
      await page.locator('#analysis-dialog').waitFor({state: 'visible'});
      assert.ok(await page.locator('.finding').count() > 0);
      assert.match(await page.locator('#analysis-body').innerText(), /GitHub Actions/);
      assert.match(await page.locator('.demo-analysis-note').innerText(), /Saved local analysis/);
      assert.equal(await page.locator('[data-access]').count(), 0);
      await page.locator('[data-finding]').first().click();
      assert.equal(await page.locator('#analysis-dialog').isVisible(), false);
      assert.ok(await page.evaluate(() => lens.state().selected.path.startsWith('.github/workflows/')));
      await page.locator('#analysis-btn').click();
      await page.locator('#analysis-show').click();
      assert.ok(await page.evaluate(() => lens.lens?.count > 0));
    }
    await page.locator('[data-demo-scenario="fold"]').click();
    await page.waitForFunction(() => lens.S.fold && lens.S.hideImports && !lens.shown.some(f => f.kind === 'test' || f.kind === 'gen'));
    assert.ok(await page.locator('#chat-log [data-undo]').last().isVisible());
    assert.equal(await page.locator('#chat-log .err').count(), 0);

    // Reload restores a usable full PR alongside the initial example conversation.
    await page.reload();
    await page.waitForFunction(total => lens.shown.length === total && !document.body.classList.contains('chat-open'), example.files);
    assert.equal(await page.locator('#demo-welcome').isVisible(), false);
    assert.equal(await page.locator('#demo-tour').isVisible(), false);
    assert.equal(await page.locator('#facets-box').getAttribute('open'), null);
    // The chat of the demo ends at the prompt, and so does the button in the top bar.
    await page.locator('#chat-btn').click();
    await page.locator('.demo-own-pr').click();
    assert.equal(await page.locator('#demo-prompt').isVisible(), true);
    await page.locator('#demo-close').click();
    await page.locator('#chat-close').click();
    await page.locator('#demo-menu').click();
    assert.ok((await page.locator('#demo-prompt').innerText()).includes(` ${repository}/blob/main/AGENTS.md `));

    for (const theme of ['light', 'dark']) {
      await page.setViewportSize({width: 1024, height: 768});
      await page.evaluate(theme => lens.run({do: 'set', theme}), theme);
      assert.equal(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), true);
      assert.equal(await page.locator('#demo-close').isVisible(), true);
    }
    for (const width of [390, 375]) {
      await page.setViewportSize({width, height: 812});
      assert.equal(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), true);
      assert.equal(await page.locator('#demo-welcome').evaluate(el => el.scrollWidth <= el.clientWidth), true, `the panel fits ${width} pixels`);
    }
    await page.locator('#demo-close').click();
    assert.equal(await page.locator('#demo-welcome').isVisible(), false);
    // The tour can be replayed and stopped, with usable positioning on mobile.
    await page.locator('#demo-menu').click();
    await page.locator('#demo-tour-start').click();
    assert.equal(await page.locator('#demo-tour').getAttribute('data-step'), '1');
    assert.equal(await page.locator('#demo-tour-spotlight').evaluate(el => el.getBoundingClientRect().width > 100), true);
    await page.locator('#demo-tour-next').click();
    await page.locator('#demo-tour-back').click();
    for (let step = 1; step <= steps; step++) {
      assert.equal(await page.locator('#facets-box').evaluate(el => el.open), step === 2);
      assert.equal(await page.locator('#demo-tour-spotlight').evaluate(el => { const r = el.getBoundingClientRect(); return r.width > 20 && r.height > 20; }), true, `${example.name}: mobile tour step ${step} has a visible target`);
      assert.equal(await page.locator('#demo-tour-card').evaluate(el => { const r = el.getBoundingClientRect(); return r.left >= 0 && r.top >= 0 && r.right <= innerWidth && r.bottom <= innerHeight; }), true);
      if (step < steps) await page.locator('#demo-tour-next').click();
    }
    await page.keyboard.press('Escape');
    assert.equal(await page.locator('#demo-tour').isVisible(), false);
    assert.equal(await page.evaluate(() => document.body.classList.contains('side-open')), false);
    assert.equal(await page.locator('#facets-box').evaluate(el => el.open), false);
    if (example.id === 'vite') {
      // Stopping on Filters preserves a reader's previously open, scrolled sidebar.
      await page.evaluate(() => { lensDemo.filters(true); document.querySelector('#side-scroll').scrollTop = 120; });
      const scroll = await page.locator('#side-scroll').evaluate(el => el.scrollTop);
      assert.ok(scroll > 0);
      await page.locator('#demo-menu').click();
      await page.locator('#demo-tour-start').click();
      await page.locator('#demo-tour-next').click();
      assert.equal(await page.locator('#side-scroll').evaluate(el => el.scrollTop), 0);
      await page.locator('#demo-tour-stop').click();
      assert.equal(await page.locator('#facets-box').evaluate(el => el.open), true);
      assert.equal(await page.locator('#side-scroll').evaluate(el => el.scrollTop), scroll);
    }
    assert.deepEqual(errors, []);
    assert.deepEqual(apiRequests, []);
    console.log(`${example.name}: real diff, tour, marks, ${example.visuals ? 'visuals and map, ' : ''}${example.historyCommits ? 'commit timeline, ' : ''}${example.test ? 'test filter and Undo, ' : ''}${example.asset ? 'image controls, ' : ''}${example.analysis ? 'permission findings, ' : ''}prompt and responsive checks passed; no API requests.`);
    await context.close();
  }
} finally {
  await browser.close();
}
