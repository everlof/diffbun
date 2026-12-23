import assert from 'node:assert/strict';
import { execFile } from 'node:child_process';
import { chmod, mkdir, mkdtemp, rm, writeFile } from 'node:fs/promises';
import os from 'node:os';
import path from 'node:path';
import { promisify } from 'node:util';
import { after, before, describe, test } from 'node:test';
import { launchBrowser, NO_BROWSER, requireBinary, startServer, testEnvironment } from './helpers.mjs';

const exec = promisify(execFile);

// While a change is read, its server shows the page's frame. The git here keeps the diff back until the test lets it
// go, or can't give it.
describe('the page while the change is read', { concurrency: false }, () => {
  let browser, unavailable, folder, repo, bin;

  before(async () => {
    browser = await launchBrowser();
    if (!browser) { unavailable = NO_BROWSER; return; }
    await requireBinary();
    folder = await mkdtemp(path.join(os.tmpdir(), 'review-lens-loading-'));
    repo = path.join(folder, 'repo');
    const git = (...args) => exec('git', ['-C', repo, '-c', 'commit.gpgsign=false', '-c', 'core.hooksPath=/dev/null', ...args]);
    await mkdir(path.join(repo, 'src'), { recursive: true });
    await git('init', '-q', '-b', 'main');
    await git('config', 'user.email', 'test@example.com');
    await git('config', 'user.name', 'Test');
    await writeFile(path.join(repo, 'src/a.ts'), 'export function a(n: number) {\n  return n;\n}\n');
    await git('add', '-A');
    await git('commit', '-qm', 'base');
    await git('checkout', '-qb', 'feature');
    await writeFile(path.join(repo, 'src/a.ts'), 'export function a(n: number) {\n  if (n < 0) throw new Error("negative");\n  return n;\n}\n');
    await git('commit', '-qam', 'feature');
    bin = path.join(folder, 'bin');
    await mkdir(bin);
    const real = (await exec('sh', ['-c', 'command -v git'])).stdout.trim();
    await writeFile(path.join(bin, 'git'), `#!/bin/sh
case " $* " in *" diff "*)
  until [ -e "$HELD_BY/go" ] || [ -e "$HELD_BY/broken" ]; do sleep 0.05; done
  if [ -e "$HELD_BY/broken" ]; then echo 'fatal: unable to read tree' >&2; exit 128; fi ;;
esac
exec '${real}' "$@"
`);
    await chmod(path.join(bin, 'git'), 0o755);
  }, { timeout: 60_000 });

  after(async () => {
    if (browser) await browser.close();
    if (folder) await rm(folder, { recursive: true, force: true });
  });

  // The server a terminal starts in the background, which listens before it has read the change.
  const serve = async (t, name) => {
    const held = path.join(folder, name);
    await mkdir(held);
    const env = { ...testEnvironment(path.join(held, 'cache')), PATH: `${bin}:${process.env.PATH}`, HELD_BY: held, REVIEW_LENS_STAGED: '1', REVIEW_LENS_DETACHED: '1' };
    const { url, stop } = await startServer(repo, held, { env });
    t.after(stop);
    return { url, release: what => writeFile(path.join(held, what), '') };
  };
  const open = async (t, width, prefs) => {
    const context = await browser.newContext({ viewport: { width, height: 900 } });
    t.after(() => context.close());
    if (prefs) await context.addInitScript(own => localStorage.setItem('review-lens:prefs', JSON.stringify(own)), prefs);
    const page = await context.newPage();
    page.errors = [];
    page.on('pageerror', error => page.errors.push(error.message));
    return page;
  };

  test('nothing moves when the change arrives', { timeout: 90_000 }, async t => {
    if (unavailable) return t.skip(unavailable);
    const { url, release } = await serve(t, 'moves');
    const kept = ['#path-filter', '#group-by', '#sort-by', '#analysis-btn', '#facets-box', '#progress', '#threshold', '#view-seg', '#fold-btn', '#wrap-btn', '#display-btn', '#code-search',
      '#prev-focus', '#next-focus', '#help-btn', '#rail', '#chat-close', '#chat-input'];
    const places = page => page.evaluate(names => names.map(name => {
      const r = document.querySelector(name).getBoundingClientRect();
      return [name, Math.round(r.left), Math.round(r.top)];
    }), kept);
    const pages = [];
    for (const width of [1440, 1920]) {
      const page = await open(t, width);
      let show;
      const held = new Promise(resolve => { show = resolve; });
      await page.route('**/api/page', async route => { await held; await route.continue(); });
      await page.goto(url);
      assert.equal(await page.locator('body.loading #chat').isVisible(), true, 'the chat has its place from the start');
      assert.deepEqual(await page.locator('.top-actions button').evaluateAll(all => all.filter(b => getComputedStyle(b).visibility === 'visible' && b.offsetWidth).map(b => b.id)), ['help-btn'],
        'a button that would move comes with the page');
      pages.push({ page, show, width });
    }
    const closed = await open(t, 1440, { chatOpen: false, at: Date.now() });
    await closed.goto(url);
    assert.equal(await closed.locator('body.loading').count(), 1);
    assert.equal(await closed.locator('#chat').isVisible(), false, 'kept closed, it stays closed');

    await release('go');
    for (const { page, show, width } of pages) {
      await page.waitForSelector('#tree .tr.leaf');
      assert.match(await page.locator('#tree .tr.leaf').innerText(), /src\/a\.ts\s*\+1$/, 'a side without lines is left out, as on the page');
      const before = await places(page);
      show();
      await page.waitForFunction(() => typeof lens !== 'undefined' && !document.body.classList.contains('loading'), null, { timeout: 30_000 });
      await page.waitForSelector('#files .file');
      const now = await places(page);
      for (const [i, was] of before.entries()) {
        assert.ok(was.slice(1).every((at, k) => Math.abs(at - now[i][k + 1]) <= 1), `at ${width}px ${was[0]} stays: ${was.slice(1)} became ${now[i].slice(1)}`);
      }
      assert.deepEqual(page.errors, []);
    }
    await closed.waitForFunction(() => typeof lens !== 'undefined', null, { timeout: 30_000 });
    assert.equal(await closed.locator('#chat').isVisible(), false);
  });

  test('a change that cannot be read says why, and nothing looks as if it were on its way', { timeout: 60_000 }, async t => {
    if (unavailable) return t.skip(unavailable);
    const { url, release } = await serve(t, 'fails');
    const page = await open(t, 1440);
    await page.goto(url);
    assert.ok(await page.locator('.load-bar:visible').count() > 10);
    await release('broken');
    const why = page.getByRole('alert');
    await why.waitFor();
    assert.match(await why.innerText(), /This change can’t be shown\s+[^]*unable to read tree[^]*run review-lens again/);
    assert.equal(await page.locator('.load-bar:visible, .side:visible, .toolbar:visible, .chat:visible, #load-status:visible').count(), 0);
    assert.deepEqual(page.errors, []);
  });
});
