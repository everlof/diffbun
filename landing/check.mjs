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
}
console.log('Shared links: every page is under 1 MB and has its tags in its first 32 KB, and the picture and the icons are there.');
const browser = await chromium.launch({channel: 'chrome', headless: true});
try {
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
    assert.match(await (await context.request.get(new URL(await page.locator('.demo-source a[href="licenses.txt"]').getAttribute('href'), origin).href)).text(),
      new RegExp(`https://github\\.com/${example.repo}\n`));
    assert.equal(await page.evaluate(() => lens.files.length), example.files);
    assert.equal(await page.evaluate(() => lens.shown.length), example.files);
    assert.equal(await page.evaluate(() => lens.META.host), undefined);
    assert.equal(await page.evaluate(() => lens.COMMITS.length), example.historyCommits || 0);
    await page.locator('#demo-explore').click();
    assert.equal(await page.locator('#demo-welcome').isVisible(), false);
    assert.ok(await page.locator('#files > .file').count());
    await page.locator('#demo-tour').waitFor({state: 'visible'});
    const steps = example.analysis ? 7 : 6;
    for (let step = 1; step <= steps; step++) {
      assert.equal(await page.locator('#demo-tour').getAttribute('data-step'), String(step));
      assert.equal(await page.locator('#demo-tour-back').isVisible(), step > 1);
      assert.equal(await page.locator('#facets-box').evaluate(el => el.open), step === 2);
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
    await page.locator('#demo-menu').click();
    await page.locator('#demo-start').click();
    // Nobody has to fill anything in: until then the prompt and the commands open the example's own pull request.
    const pr = `https://github.com/${example.repo}/pull/${example.number}`, mine = 'https://github.com/owner/project/pull/12';
    const prompt = () => page.locator('#demo-prompt').innerText();
    assert.ok((await prompt()).startsWith(`Install diffbun from ${repository} `) && (await prompt()).includes(` open ${pr} `), await prompt());
    await page.locator('#demo-url').fill(`${mine}/files#diff-1`);
    assert.ok((await prompt()).includes(` open ${mine} `), await prompt());
    await page.locator('[data-method="cli"]').click();
    assert.deepEqual((await prompt()).split('\n'), [`git clone --depth 1 ${repository} ~/.diffbun`, '~/.diffbun/install.sh', `~/.local/bin/review-lens ${mine}`]);
    await page.locator('#demo-copy').click();
    await page.locator('#demo-copy-status').filter({hasText: /^Copied$|^Selected/}).waitFor();
    await page.locator('#demo-url').fill('not a pull request; rm -rf ~');
    assert.match(await page.locator('#demo-copy-status').innerText(), /isn’t a pull request/);
    assert.ok((await prompt()).endsWith(` ${pr}`), 'what was typed goes into a command only as a pull request');
    // The extension, from the welcome: its commands and the steps in Chrome, with no pull request to fill in.
    await page.locator('#demo-back').click();
    await page.locator('#demo-extension').click();
    assert.equal(await page.locator('[data-method="extension"]').getAttribute('aria-pressed'), 'true');
    assert.deepEqual((await prompt()).split('\n'), [`git clone --depth 1 ${repository} ~/.diffbun`, '~/.diffbun/install-extension-companion.sh']);
    assert.match(await page.locator('#demo-steps').innerText(), /chrome:\/\/extensions[^]*Load unpacked[^]*~\/\.diffbun\/extension/);
    assert.equal(await page.locator('#demo-url').isVisible(), false);
    assert.equal(await page.locator('#demo-copy-status').innerText(), '');

    for (const theme of ['light', 'dark']) {
      await page.setViewportSize({width: 1024, height: 768});
      await page.evaluate(theme => lens.run({do: 'set', theme}), theme);
      assert.equal(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), true);
      assert.equal(await page.locator('#demo-close').isVisible(), true);
    }
    for (const width of [390, 375]) {
      await page.setViewportSize({width, height: 812});
      assert.equal(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), true);
      for (const method of ['extension', 'cli', 'agent']) {
        await page.locator(`[data-method="${method}"]`).click();
        assert.equal(await page.locator('#demo-steps').isVisible(), method === 'extension');
        assert.equal(await page.locator('#demo-url').isVisible(), method !== 'extension');
        assert.equal(await page.locator('#demo-welcome').evaluate(el => el.scrollWidth <= el.clientWidth), true, `the ${method} panel fits ${width} pixels`);
      }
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
