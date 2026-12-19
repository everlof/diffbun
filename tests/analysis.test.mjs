import assert from 'node:assert/strict';
import { execFile } from 'node:child_process';
import { mkdtemp, mkdir, writeFile, rm } from 'node:fs/promises';
import { existsSync } from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { test } from 'node:test';
import { promisify } from 'node:util';
import { chromium } from 'playwright';
import { startServer, settled } from './helpers.mjs';

const exec = promisify(execFile);

test('analysis lands after navigation, compares inputs and follows a reverted change', {timeout: 90000}, async t => {
  let browser;
  try {
    browser = await chromium.launch({channel: 'chrome', headless: true});
  } catch (e) {
    if (!/Chromium distribution 'chrome' is not found|Executable doesn't exist/.test(e.message)) throw e;
    return t.skip('Chrome is required');
  }
  const folder = await mkdtemp(path.join(os.tmpdir(), 'lens-analysis-'));
  const repo = path.join(folder, 'repo');
  let server, resume;
  const delay = new Promise(resolve => { resume = resolve; });
  t.after(async () => {
    resume();
    await browser.close();
    await server?.stop();
    await rm(folder, {recursive: true, force: true});
  });
  const git = (...args) => exec('git', ['-C', repo, '-c', 'commit.gpgsign=false', '-c', 'core.hooksPath=/dev/null', ...args]);
  const write = async (op, access) => {
    await writeFile(path.join(repo, 'Fee.swift'), 'func fee(_ total: Int) -> Int { return total ' + op + ' 100 ? 0 : 5 }\n');
    await writeFile(path.join(repo, 'User.kt'), 'fun label(user: User?) = user' + access + 'name\n');
  };
  await mkdir(repo);
  await git('init', '-q', '-b', 'main');
  await git('config', 'user.email', 'test@example.invalid');
  await git('config', 'user.name', 'Test');
  await write('>=', '?.');
  await writeFile(path.join(repo, 'Cart.swift'), 'func checkout() { print(fee(123)) }\n// fee(321)\n');
  await writeFile(path.join(repo, 'FeeTests.swift'), 'func testFree() { assert(fee(100) == 0) }\n');
  await git('add', '-A');
  await git('commit', '-qm', 'Base');
  await git('checkout', '-qb', 'feature');
  await write('>', '!!.');
  await writeFile(path.join(repo, 'List.txt'), 'entry\n'.repeat(120));
  await git('add', '-A');
  await git('commit', '-qm', 'New limits');
  server = await startServer(repo, folder);
  const page = await browser.newPage({viewport: {width: 1024, height: 768}});
  const errors = [];
  const contextRequests = [];
  page.on('request', r => { if (r.url().includes('/api/analysis/context?')) contextRequests.push(r.url()); });
  page.on('pageerror', e => errors.push(e.message));
  const requested = page.waitForRequest('**/api/analysis?*');
  await page.route('**/api/analysis?*', async route => {
    await Promise.all([delay, new Promise(resolve => setTimeout(resolve, 250))]);
    await route.continue();
  });
  await page.goto(server.url);
  await requested;
  await page.locator('#analysis-btn').waitFor();
  await page.evaluate(() => lens.run({do: 'goto', path: 'List.txt', line: 85}));
  await settled(page);
  const place = () => page.evaluate(() => [document.querySelector('#main').scrollTop, lens.state().selected]);
  const before = await place();
  assert.ok(before[0] > 0);
  assert.equal(before[1].line, 85);
  assert.match(await page.locator('#analysis-count').innerText(), /Checking/);
  resume();
  await page.locator('#analysis-count').filter({hasText: '2 findings'}).waitFor();
  await settled(page);
  const afterPaint = await page.evaluate(() => {
    const paint = performance.getEntriesByName('first-contentful-paint')[0];
    const request = performance.getEntriesByType('resource').find(r => r.name.includes('/api/analysis?'));
    return request?.startTime >= paint?.startTime;
  });
  assert.ok(afterPaint, 'request begins after first contentful paint');
  assert.deepEqual(await place(), before);
  await page.locator('#analysis-btn').click();
  await page.locator('.finding summary').filter({hasText: '100'}).click();
  const input = page.getByLabel('Try an integer');
  await input.waitFor();
  assert.deepEqual(await page.locator('.finding tr.changed td').allTextContents(), ['100', 'true', 'false']);
  const values = () => page.locator('.finding tfoot td:not(:first-child)').allTextContents();
  for (const [value, expected] of [['-1', ['false', 'false']], ['100', ['true', 'false']],
    ['500', ['true', 'true']], ['100.5', ['Invalid', '—']], ['9007199254740993', ['Invalid', '—']]]) {
    await input.fill(value);
    assert.deepEqual(await values(), expected);
  }
  assert.equal(contextRequests.length, 0);
  const fee = page.locator('.finding-file').filter({hasText: 'Fee.swift'});
  await fee.getByText('Blast radius').click();
  // Call sites sit under their file, and a site names only its line.
  const sites = fee.locator('[data-part=impact] .file-group');
  await sites.filter({hasText: 'Cart.swift'}).getByText('Line 1').waitFor();
  await sites.filter({hasText: 'FeeTests.swift'}).getByText('Line 1').waitFor();
  assert.equal(contextRequests.length, 1);
  await fee.getByText('File history', {exact: true}).click();
  await fee.locator('[data-part=history]').getByText(/Base/).waitFor();
  assert.equal(contextRequests.length, 2);
  assert.equal(await input.inputValue(), '9007199254740993');
  assert.doesNotMatch(await fee.innerText(), /fee\(321\)|New limits/);
  await page.locator('[data-kind="Forced access"]').click();
  assert.equal(await page.locator('.finding').count(), 1);
  await page.getByText('What if user is null?').click();
  assert.match(await page.locator('.finding details[open]').innerText(), /NullPointerException/);
  await page.locator('.finding-head button').click();
  assert.equal(await page.evaluate(() => lens.state().selected.path), 'User.kt');
  await page.locator('#analysis-btn').click();
  await page.locator('[data-kind="Boundary"]').click();
  await page.locator('#analysis-show').click();
  assert.deepEqual(await page.evaluate(() => lens.shown.map(f => f.path)), ['Fee.swift']);
  assert.match(await page.locator('.lnote').first().innerText(), /total >= 100 → total > 100/);
  await page.keyboard.press('x');
  assert.equal(await page.evaluate(() => lens.shown.length), 3);
  const canRun = process.platform === 'darwin' && existsSync('/usr/bin/swift') && existsSync('/usr/bin/sandbox-exec');
  if (canRun) {
    await page.locator('#analysis-btn').click();
    await fee.getByText('What if the value is 100?').click();
    await input.fill('543');
    await fee.getByRole('button', {name: 'Run both versions'}).click();
    const table = page.locator('.thread .xp');
    await table.locator('tr.case.changed').waitFor({timeout: 60000});
    assert.match(await page.locator('.thread .th-head').innerText(), /Result changed/);
    assert.equal(await page.locator('.thread .experiment .av.ai').count(), 0);
    assert.equal(await table.locator('tr.case').count(), 4);
    assert.deepEqual(await table.locator('tr.changed code').allTextContents(), ['100', '0', '5']);
    assert.deepEqual(await table.locator('tr.case').last().locator('code').allTextContents(), ['543', '0', '0']);
  }
  await page.locator('#progress [data-summary]').click();
  await page.locator('[data-summary-action=save]').click();
  await page.getByText(/Review point saved at/).waitFor();
  await page.close();
  await server.stop();
  await write('>=', '!!.');
  await git('commit', '-qam', 'Revert just the boundary');
  server = await startServer(repo, folder);
  const next = await browser.newPage();
  next.on('pageerror', e => errors.push(e.message));
  await next.goto(server.url);
  await next.locator('#since-review').click();
  const frame = next.frameLocator('#since-content iframe');
  await frame.locator('#analysis-count').filter({hasText: '1 finding'}).waitFor();
  await frame.locator('#analysis-btn').click();
  await frame.getByText(/Behavior since last review/).click();
  const evolution = frame.locator('[data-behavior-history]');
  assert.match(await evolution.innerText(), /Resolved · Boundary · fee/);
  assert.match(await evolution.innerText(), /Unchanged · Forced access/);
  await frame.getByText('What if the value is 100?').click();
  await frame.locator('.finding tr.changed').waitFor();
  assert.equal(await frame.locator('[data-run-finding]').count(), 0);
  assert.deepEqual(await frame.locator('.finding tr.changed td').allTextContents(), ['100', 'false', 'true']);
  await frame.getByText('File history', {exact: true}).click();
  await frame.locator('[data-part=history]').getByText(/New limits/).waitFor();
  assert.equal(await next.evaluate(() => lens.files.some(f => f.path === 'Fee.swift')), false);
  if (canRun) {
    await next.close();
    await server.stop();
    await writeFile(path.join(repo, 'Fee.swift'), '// Updated pricing\nfunc fee(_ total: Int) -> Int { return total > 100 ? 0 : 7 }\n');
    await git('commit', '-qam', 'Adjust fee');
    server = await startServer(repo, folder);
    const updated = await browser.newPage();
    updated.on('pageerror', e => errors.push(e.message));
    await updated.goto(server.url);
    await updated.getByRole('button', {name: 'Run at the new head'}).click({timeout: 6000});
    const result = updated.locator('.thread .xp tr.case').filter({hasText: '100'});
    await result.locator('td').nth(2).getByText('7', {exact: true}).waitFor({timeout: 20000});
    assert.deepEqual(await result.locator('code').allTextContents(), ['100', '0', '5', '7']);
    assert.deepEqual(await updated.locator('.xp tr.case').last().locator('code').allTextContents(), ['543', '0', '0', '0']);
    assert.match(await updated.locator('.thread .th-head').innerText(), /Result changed/);
  }
  assert.deepEqual(errors, []);
});

async function behaviorFixture(t, write) {
  let browser;
  try {
    browser = await chromium.launch({channel: 'chrome', headless: true});
  } catch (e) {
    if (!/Chromium distribution 'chrome' is not found|Executable doesn't exist/.test(e.message)) throw e;
    return t.skip('Chrome is required');
  }
  const folder = await mkdtemp(path.join(os.tmpdir(), 'lens-behavior-'));
  const repo = path.join(folder, 'repo');
  let server;
  t.after(async () => {
    await browser.close();
    await server?.stop();
    await rm(folder, {recursive: true, force: true});
  });
  const git = (...args) => exec('git', ['-C', repo, '-c', 'commit.gpgsign=false', '-c', 'core.hooksPath=/dev/null', ...args]);
  await mkdir(repo);
  await git('init', '-q', '-b', 'main');
  await git('config', 'user.email', 'test@example.invalid');
  await git('config', 'user.name', 'Test');
  await write(repo, true);
  await git('add', '-A');
  await git('commit', '-qm', 'Base');
  await git('checkout', '-qb', 'feature');
  await write(repo, false);
  await git('commit', '-qam', 'Adjust checkout');
  server = await startServer(repo, folder);
  const page = await browser.newPage({viewport: {width: 1024, height: 768}});
  const errors = [];
  page.on('pageerror', e => errors.push(e.message));
  await page.goto(server.url);
  t.after(() => assert.deepEqual(errors, []));
  return page;
}

test('inspect declarations, callers, callees, prop forwarding and references on demand', {timeout: 60000}, async t => {
  const page = await behaviorFixture(t, async (repo, before) => {
    await writeFile(path.join(repo, 'pricing.ts'), [
      'const cents = (n: number) => Math.round(n * 100);',
      'export function subtotal(price: number) {',
      '  return cents(price * ' + (before ? '0.8' : '0.9') + ');',
      '}', '',
    ].join('\n'));
    await writeFile(path.join(repo, 'index.ts'), "export { subtotal as cost } from './pricing';\n");
    await writeFile(path.join(repo, 'contract.ts'), [
      'export interface Pricer { calculate(n: number): number }',
      'export class Standard implements Pricer { calculate(n: number) { return n * 2 } }',
      'export function due(pricer: Pricer) { return pricer.calculate(' + (before ? 10 : 30) + '); }', '',
    ].join('\n'));
    await writeFile(path.join(repo, 'cart.ts'), [
      "import { cost as charge } from './index';",
      'export function checkout() { return charge(' + (before ? 20 : 30) + '); }',
      'export const callback = charge;',
      'export const result = ' + (before ? '0' : 'checkout()') + ';', '',
    ].join('\n'));
    await writeFile(path.join(repo, 'view.jsx'), "import { cost } from './index';\nexport const total = () => cost(12);\n");
    await writeFile(path.join(repo, 'Profile.tsx'), [
      'const Badge = (props: {label: string}) => <b>{props.label}</b>;',
      'export function Profile({team}: {team: string}) {',
      '  return <Badge label={team} />;',
      '}',
      'export const Page = () => <Profile team="' + (before ? 'Blue' : 'Gold') + '" />;', '',
    ].join('\n'));
    await writeFile(path.join(repo, 'Pay.swift'), 'func pay() { print(fee(' + (before ? 7 : 9) + ')) }\n');
    await writeFile(path.join(repo, 'Fee.swift'), 'func fee(_ n: Int) -> Int { return roundUp(n) }\nfunc roundUp(_ n: Int) -> Int { n + 1 }\n// fee(9)\nfunc fee(amount: Int) -> Int { amount }\nfunc other() { print(fee(amount: 2)) }\n');
    await writeFile(path.join(repo, 'Pay.kt'), 'fun pay() = fee(' + (before ? 7 : 9) + ')\n');
    await writeFile(path.join(repo, 'Fee.kt'), 'fun fee(n: Int) = roundUp(n)\nfun roundUp(n: Int) = n + 1\nval callback = ::fee\nval str = "fee(0)"\n');
    await writeFile(path.join(repo, 'Rates.kt'), 'class Room { fun price() = 10 }\nclass Seat { fun price() = 20 }\n');
    await writeFile(path.join(repo, 'Book.kt'), 'fun book(item: Seat) = item.price() + ' + (before ? 1 : 2) + '\n' +
      'fun estimate(item: Any) = item.price() + ' + (before ? 2 : 3) + '\n');
  });
  if (!page) return;
  const dialog = page.locator('#symbol-dialog');
  const requests = [];
  page.on('request', r => {
    if (r.url().includes('/api/analysis/symbols?')) requests.push(new URL(r.url()).searchParams.get('part'));
  });
  const card = name => page.locator('.file').filter({has: page.locator('.name').filter({hasText: name})});
  const follow = async (path, name, side = 'a') => {
    await card(path).locator('.r.' + side + ' .cd, .r2 .cd.' + side).getByText(name, {exact: true}).first().click({modifiers: ['ControlOrMeta'], timeout: 5000});
    await dialog.locator('.symbol-location').waitFor({timeout: 8000});
  };
  assert.equal(await page.evaluate(() => performance.getEntriesByType('resource').some(r => r.name.includes('/api/analysis/symbols?'))), false);
  await follow('cart.ts', 'charge');
  assert.match(await dialog.innerText(), /Declaration · pricing.ts:2/);
  assert.match(await dialog.innerText(), /checkout/);
  assert.match(await dialog.innerText(), /total/);
  assert.match(await dialog.locator('.symbol-info').innerText(), /number/);
  await dialog.getByRole('button', {name: 'cart.ts:2'}).click();
  await dialog.locator('.symbol-location').filter({hasText: 'Usage · cart.ts:2'}).waitFor({timeout: 3000});
  await page.keyboard.press('Alt+ArrowLeft');
  await dialog.locator('[data-group="References"]').click();
  assert.match(await dialog.locator('.symbol-row').innerText(), /callback = charge/);
  await dialog.locator('[data-group="Callees"]').click();
  await dialog.getByRole('button', {name: 'cents', exact: true}).click();
  await dialog.getByText('Declaration · pricing.ts:1').waitFor({timeout: 3000});
  await dialog.getByRole('button', {name: 'Back'}).click();
  assert.match(await dialog.locator('.chip.inc').innerText(), /Callees/);
  await page.keyboard.press('Escape');
  await card('cart.ts').locator('[data-act="inspect"]').click();
  await dialog.locator('[data-choice]').filter({hasText: 'result'}).last().click();
  await dialog.locator('.symbol-info').filter({hasText: 'result: number'}).waitFor({timeout: 3000});
  await page.keyboard.press('Escape');
  await follow('contract.ts', 'calculate');
  assert.match(await dialog.innerText(), /Declaration · contract.ts:1/);
  await dialog.locator('[data-group="Implementations"]').click({timeout: 3000});
  await dialog.locator('[data-follow]').first().click();
  await dialog.locator('.symbol-location').filter({hasText: 'Declaration · contract.ts:2'}).waitFor({timeout: 3000});
  await page.keyboard.press('Escape');
  await card('Profile.tsx').locator('[data-act="inspect"]').click();
  await dialog.locator('[data-choice]').filter({hasText: 'Profile'}).last().click();
  await dialog.locator('[data-group="Prop flow"]').click({timeout: 5000});
  assert.match(await dialog.innerText(), /team → Badge.label/);
  assert.match(await dialog.innerText(), /label · read/);
  assert.deepEqual(requests.sort(), ['project', 'typescript', 'worker']);
  await page.keyboard.press('Escape');
  await follow('cart.ts', 'charge', 'd');
  assert.match(await dialog.innerText(), /Before/);
  assert.match(await dialog.innerText(), /0\.8/);
  await dialog.getByText('Show in diff').click();
  await settled(page);
  assert.equal((await page.evaluate(() => lens.state().selected)).path, 'pricing.ts');
  await page.locator('#view-seg [data-v=split]').click();
  await settled(page);
  for (const ext of ['kt', 'swift']) {
    await follow('Pay.' + ext, 'fee');
    assert.match(await dialog.innerText(), /Possible matches/);
    assert.ok((await dialog.innerText()).includes('Fee.' + ext + ':1'));
    assert.equal(await dialog.locator('.symbol-row').count(), 1);
    assert.match(await dialog.innerText(), /pay/);
    if (ext === 'kt') {
      await dialog.locator('[data-group="References"]').click();
      assert.equal(await dialog.locator('.symbol-row').count(), 1);
      assert.match(await dialog.locator('.symbol-row').innerText(), /::fee/);
    }
    await dialog.locator('[data-group="Callees"]').click();
    await dialog.getByRole('button', {name: 'roundUp'}).click();
    await dialog.locator('.symbol-location').filter({hasText: 'Fee.' + ext + ':2'}).waitFor({timeout: 3000});
    await page.keyboard.press('Escape');
  }
  await follow('Book.kt', 'price');
  assert.match(await dialog.innerText(), /Declaration · Rates.kt:2/);
  await page.keyboard.press('Escape');
  assert.equal(requests.filter(p => p === 'typescript').length, 1);
});

test('mobile trailing closures distinguish a method from a same-named parameter', {timeout: 30000}, async t => {
  const page = await behaviorFixture(t, async (repo, before) => {
    await writeFile(path.join(repo, 'Save.kt'), [
      'class Ledger { fun <T> record(work: (Int) -> T) = work(2) }',
      'fun save(store: Ledger) {',
      '    store.record { record -> record + ' + (before ? 1 : 2) + ' }',
      '}',
      'fun other() { val record = 0 }',
      '',
    ].join('\n'));
    await writeFile(path.join(repo, 'Save.swift'), [
      'struct Ledger { func record<T>(_ work: (Int) -> T) -> T { work(2) } }',
      'func save(store: Ledger) -> Int {',
      '    store.record { record in record + ' + (before ? 1 : 2) + ' }',
      '}',
      'func other() { let record = 0 }',
      '',
    ].join('\n'));
  });
  if (!page) return;
  const panel = page.locator('#symbol-dialog');
  for (const name of ['Save.kt', 'Save.swift']) {
    await page.locator('.file').filter({has: page.locator('.name').filter({hasText: name})}).locator('[data-act=inspect]').click();
    await panel.locator('[data-choice]').filter({hasText: /^record$/}).last().click();
    await panel.locator('.symbol-location').waitFor({timeout: 5000});
    assert.equal(await panel.locator('.symbol-location').innerText(), 'Declaration · ' + name + ':1');
    assert.equal(await panel.locator('[data-follow]').innerText(), 'save');
    assert.equal(await panel.locator('[data-group="References"]').count(), 0);
    await panel.locator('[data-source="2"] .symbol-name').filter({hasText: /^record$/}).last().click();
    await panel.locator('.symbol-location').filter({hasText: name + ':3'}).waitFor({timeout: 3000});
    assert.equal(await panel.locator('[data-group="Callers"]').count(), 0);
    assert.equal(await panel.locator('[data-group="References"] .count').innerText(), '1');
    await page.keyboard.press('Escape');
  }
});

test('Swift inspector checks overloads on demand and keeps inferred types separate from symbol identity', {timeout: 45000}, async t => {
  if (process.platform !== 'darwin' || !existsSync('/usr/bin/swiftc') || !existsSync('/usr/bin/sandbox-exec')) {
    return t.skip('requires Swift compiler and macOS sandbox');
  }
  const page = await behaviorFixture(t, async (repo, before) => {
    await writeFile(path.join(repo, 'Catalog.swift'), [
      'struct Basket {',
      '    func amount(_ count: Int) -> Int { count * 2 }',
      '    func amount(_ code: String) -> Int { code.count }',
      '    func transact(_ work: (Int) -> Int) -> Int { work(2) }',
      '}',
      'func makeBasket() -> Basket { Basket() }',
      'func sample() -> Int { makeBasket().amount("abc") }',
      '',
    ].join('\n'));
    await writeFile(path.join(repo, 'Checkout.swift'), [
      'func order() -> Int {',
      '    let cart = makeBasket()',
      '    return cart.transact { item in',
      '        cart.amount(' + (before ? '"x"' : 'item') + ')',
      '    }',
      '}',
      '',
    ].join('\n'));
    await mkdir(path.join(repo, 'Separate'), {recursive: true});
    await writeFile(path.join(repo, 'Separate', 'Other.swift'),
      '#if DEBUG\nfunc price() -> Int { 4 }\nfunc quote() -> Int { price() + ' + (before ? 1 : 2) + ' }\n#endif\n');
  });
  if (!page) return;
  const panel = page.locator('#symbol-dialog');
  const checks = [];
  page.on('request', request => {
    const url = new URL(request.url());
    if (url.pathname === '/api/analysis/symbols' && url.searchParams.get('part') === 'types') checks.push(url.searchParams.get('side'));
  });
  const clickName = async (side, name) => {
    await page.locator('.r.' + side + ' .cd').getByText(name, {exact: true}).first().click({modifiers: ['ControlOrMeta'], timeout: 5000});
    await panel.locator('[data-symbol-check]').waitFor({timeout: 5000});
  };
  await clickName('a', 'amount');
  assert.match(await panel.innerText(), /Multiple declarations/);
  assert.deepEqual(checks, []);
  await panel.locator('[data-symbol-check]').click();
  await panel.getByText('Swift compiler', {exact: true}).waitFor({timeout: 10000});
  assert.equal(await panel.locator('.symbol-location').innerText(), 'Declaration · Catalog.swift:2');
  assert.match(await panel.locator('.symbol-locus').innerText(), /2 files checked/);
  assert.equal(await panel.locator('[data-follow]').innerText(), 'order');
  await panel.locator('[data-follow]').click();
  await panel.locator('.symbol-location').filter({hasText: 'Checkout.swift:1'}).waitFor({timeout: 3000});
  assert.deepEqual((await panel.locator('[data-follow]').allInnerTexts()).sort(), ['amount', 'makeBasket', 'transact']);
  const follow = name => panel.locator('.symbol-name').filter({hasText: new RegExp('^' + name + '$')}).last().click({timeout: 3000});
  await follow('cart');
  await panel.getByText('cart: Basket', {exact: true}).waitFor({timeout: 3000});
  assert.equal(await panel.locator('.symbol-method').innerText(), 'Possible matches');
  await panel.locator('[data-group="Types"]').click({timeout: 3000});
  await panel.getByRole('button', {name: 'Basket', exact: true}).click();
  await panel.locator('.symbol-location').filter({hasText: 'Catalog.swift:1'}).waitFor({timeout: 3000});
  assert.equal(await panel.locator('.symbol-method').innerText(), 'Swift compiler');
  await page.keyboard.press('Alt+ArrowLeft');
  await follow('item');
  await panel.getByText('item: Int', {exact: true}).waitFor({timeout: 3000});
  assert.equal(await panel.locator('[data-symbol-check]').count(), 0);
  assert.deepEqual(checks, ['new']);
  await page.keyboard.press('Escape');
  await clickName('d', 'amount');
  await panel.locator('[data-symbol-check]').click();
  await panel.locator('.symbol-location').filter({hasText: 'Catalog.swift:3'}).waitFor({timeout: 10000});
  assert.deepEqual((await panel.locator('[data-follow]').allInnerTexts()).sort(), ['order', 'sample']);
  await page.keyboard.press('Escape');
  await clickName('a', 'price');
  const preview = await panel.locator('.symbol-code').innerText();
  await panel.locator('[data-symbol-check]').click();
  await panel.getByText('Type check unavailable', {exact: true}).waitFor({timeout: 5000});
  assert.equal(await panel.locator('.symbol-code').innerText(), preview);
  assert.deepEqual(checks, ['new', 'old', 'new']);
});

test('symbol inspector stays beside the review and keeps navigation, filters and long paths usable', {timeout: 45000}, async t => {
  const name = 'EventDeliveryCoordinator.kt';
  const base = 'Modules/events/src/main/kotlin/org/example/events';
  const page = await behaviorFixture(t, async (repo, before) => {
    await mkdir(path.join(repo, base), {recursive: true});
    await writeFile(path.join(repo, base, name), [
      'class EventDeliveryCoordinator(',
      '    private val resolveDestination: (String) -> DeliveryTarget,',
      ') {',
      '    fun sendBatch(channel: String) {',
      before ? '        send(channel)' : '        send(resolveDestination(channel))',
      '    }',
      '    fun send(target: DeliveryTarget) { }',
      '}', '',
    ].join('\n'));
  });
  if (!page) return;
  const panel = page.locator('#symbol-dialog');
  const src = page.locator('.r.a .cd');
  const word = src.getByText('resolveDestination', {exact: true});
  await page.keyboard.down('ControlOrMeta');
  await word.hover({timeout: 4000});
  assert.equal(await src.evaluate(el => el.classList.contains('symbol-hover')), true);
  await word.click();
  await page.keyboard.up('ControlOrMeta');
  const location = panel.locator('.symbol-location');
  await location.waitFor({timeout: 5000});
  assert.equal(await location.innerText(), 'Declaration · ' + name + ':2');
  assert.equal(await location.getAttribute('title'), base + '/' + name + ':2');
  assert.equal(await page.locator('dialog[open]').count(), 0);
  assert.equal(await panel.locator('.symbol-code .sy-k').count() > 0, true);
  assert.equal(await panel.locator('.symbol-target').innerText(), 'resolveDestination');
  const box = await panel.boundingBox();
  assert.ok((await word.boundingBox()).y < box.y);
  await panel.getByRole('button', {name: name + ':5'}).click();
  await location.filter({hasText: 'Usage'}).waitFor({timeout: 3000});
  assert.equal(await panel.locator('.symbol-row.selected').count(), 1);
  await page.keyboard.press('Alt+ArrowLeft');
  assert.match(await location.innerText(), /Declaration/);
  await page.keyboard.press('Alt+ArrowRight');
  assert.match(await location.innerText(), /Usage/);
  await panel.getByRole('button', {name: 'Expand inspector'}).click();
  assert.ok((await panel.boundingBox()).height > box.height);
  await panel.getByRole('button', {name: 'Shrink inspector'}).click();
  await src.getByText('send', {exact: true}).click({modifiers: ['ControlOrMeta']});
  await location.filter({hasText: name + ':7'}).waitFor({timeout: 3000});
  await panel.locator('.symbol-code .symbol-name').filter({hasText: 'sendBatch'}).click({timeout: 3000});
  await location.filter({hasText: name + ':4'}).waitFor({timeout: 3000});
  await page.keyboard.press('Escape');
  assert.ok(await panel.isHidden());
  await page.keyboard.press('F12');
  await panel.getByRole('searchbox').fill('destination', {timeout: 4000});
  assert.equal(await panel.locator('[data-choice]').count(), 1);
  await page.keyboard.press('Enter');
  await location.filter({hasText: name + ':2'}).waitFor({timeout: 3000});
  await page.setViewportSize({width: 390, height: 840});
  await settled(page);
  assert.equal(await panel.evaluate(el => el.scrollWidth <= el.clientWidth), true);
  await page.keyboard.press('Escape');
  assert.ok(await panel.isHidden());
});

test('React effect evidence and TS props lead to the right JSX usage and old line', {timeout: 45000}, async t => {
  const page = await behaviorFixture(t, async (repo, before) => {
    await writeFile(path.join(repo, 'types.ts'), 'export interface Props { id: number; team' + (before ? '?' : '') + ': string }\n');
    await writeFile(path.join(repo, 'Person.tsx'), [
      "import { useEffect } from 'react';",
      "import type { Props } from './types';",
      'export function Person({id, team}: Props) {',
      '  useEffect(() => {',
      '    load(id, team);',
      '  }, [',
      '    id,',
      ...(before ? ['    team,'] : []),
      '  ]);',
      '  return <article>{team}</article>;',
      '}',
      ''
    ].join('\n'));
    await writeFile(path.join(repo, 'Page.jsx'), "import { Person as Profile } from './Person';\nexport const Page = () => <Profile id={1} />;\n");
    await writeFile(path.join(repo, 'count.js'), 'export const limit = count => count ' + (before ? '??' : '||') + ' 10;\n');
  });
  if (!page) return;
  await page.locator('#analysis-count').filter({hasText: '3 findings'}).waitFor({timeout: 8000});
  await page.locator('#analysis-btn').click();
  const fallback = page.locator('.finding').filter({hasText: 'Fallback condition'});
  await fallback.getByText('What if count is 0, false or an empty string?').click();
  assert.match(await fallback.innerText(), /Evaluates the fallback 10/);
  const props = page.locator('.finding').filter({hasText: 'Required property'});
  await props.getByText('Blast radius').click();
  await props.getByText('Omits required prop team').waitFor({timeout: 8000});
  await props.locator('[data-part=impact] .file-group').filter({hasText: 'Page.jsx'}).getByText('Line 2').waitFor();
  assert.match(await props.innerText(), /No project type check ran/);
  await page.locator('[data-kind="Effect dependency removed"]').click();
  const effect = page.locator('.finding');
  assert.match(await effect.innerText(), /callback still references team/);
  await effect.getByText('What if only team changes?').click();
  assert.match(await effect.innerText(), /no longer triggers the effect/);
  await effect.getByText('Blast radius').click();
  await effect.getByText('Renders this component').waitFor({timeout: 5000});
  await effect.locator('[data-finding]').click();
  await settled(page);
  const selected = await page.evaluate(() => lens.state().selected);
  assert.equal(selected.path, 'Person.tsx');
  assert.equal(selected.side, 'old');
  assert.equal(selected.line, 8);
});

test('evidence ranks the list and speculative matches stay out of the default lens', {timeout: 45000}, async t => {
  const page = await behaviorFixture(t, async (repo, before) => {
    await writeFile(path.join(repo, 'Read.go'), [
      'package sample',
      'func read() int {',
      before ? '    n, err := source()' : '    n, _ := source()',
      ...(before ? ['    _ = err'] : []),
      '    return n',
      '}',
      ''
    ].join('\n'));
    await writeFile(path.join(repo, 'Submit.go'), [
      'package sample',
      'func save(isAdmin bool) {',
      ...(before ? ['    if !isAdmin { return }'] : []),
      '    store()',
      '}',
      ''
    ].join('\n'));
    await writeFile(path.join(repo, 'Limit.swift'), 'func allowed(_ n: Int) -> Bool { return n ' + (before ? '>=' : '>') + ' 8 }\n');
  });
  if (!page) return;
  await page.locator('#analysis-count').filter({hasText: '2 findings'}).waitFor();
  await page.locator('#analysis-btn').click();
  const levels = page.locator('.finding .confidence');
  assert.deepEqual(await levels.allTextContents(), ['Direct', 'Likely']);
  const toggle = page.locator('[data-speculative]');
  assert.equal(await toggle.getAttribute('aria-pressed'), 'false');
  await toggle.click();
  assert.deepEqual(await levels.allTextContents(), ['Direct', 'Likely', 'Speculative']);
  for (const width of [1024, 390]) {
    await page.setViewportSize({width, height: 768});
    assert.ok(await page.locator('#analysis-body').evaluate(el => el.scrollWidth <= el.clientWidth));
  }
  await page.setViewportSize({width: 1024, height: 768});
  await page.locator('[data-kind="Error result discarded"]').click();
  assert.deepEqual(await levels.allTextContents(), ['Speculative']);
  assert.match(await page.locator('.finding').innerText(), /type is unconfirmed/);
  await page.locator('[data-finding]').click();
  await settled(page);
  assert.equal((await page.evaluate(() => lens.state().selected)).path, 'Read.go');
  await page.locator('#analysis-btn').click();
  await toggle.click();
  assert.deepEqual(await levels.allTextContents(), ['Direct', 'Likely']);
  assert.equal(await page.locator('[data-kind=""]').getAttribute('aria-pressed'), 'true');
  await page.locator('#analysis-show').click();
  await settled(page);
  const notes = await page.locator('.lnote').allTextContents();
  assert.equal(notes.length, 2);
  assert.doesNotMatch(notes.join(' '), /source\(/);
});

test('a speculative-only report has no empty Show in diff action', {timeout: 45000}, async t => {
  const page = await behaviorFixture(t, async (repo, before) => {
    await writeFile(path.join(repo, 'Result.go'), 'package demo\nfunc save() {\n' +
      (before ? ' err := commit()\n _ = err' : ' _ = commit()') + '\n}\n');
  });
  if (!page) return;
  await page.locator('#analysis-count').filter({hasText: '1 speculative'}).waitFor();
  await page.locator('#analysis-btn').click();
  assert.equal(await page.locator('.finding').count(), 0);
  assert.equal(await page.locator('#analysis-show').isVisible(), false);
  await page.locator('[data-speculative]').click();
  assert.equal(await page.locator('.finding').count(), 1);
  assert.equal(await page.locator('#analysis-show').isVisible(), true);
});

test('behavior findings show a truth table, default usage and the removed line', {timeout: 45000}, async t => {
  const page = await behaviorFixture(t, async (repo, before) => {
    await writeFile(path.join(repo, 'Checkout.swift'), [
      'func eligible(member: Bool, verified: Bool) -> Bool {',
      before ? '    return member && verified' : '    return member || verified',
      '}',
      '',
      before ? 'func submit(timeout: Int = 30) {' : 'func submit(timeout: Int = 5) {',
      ...(before ? ['    guard ready else { return }'] : []),
      '    send(timeout)',
      '}',
      '',
      'func name(user: User?) -> String? {',
      before ? '    return user?.name ?? "Guest"' : '    return user?.name',
      '}', '',
    ].join('\n'));
  if (before) await writeFile(path.join(repo, 'Cart.swift'), 'func checkout() {\n    submit()\n    submit(timeout: 20)\n}\n');
  });
  if (!page) return;
  await page.locator('#analysis-count').filter({hasText: '4 findings'}).waitFor();
  await page.locator('#analysis-btn').click();
  await page.getByText('What if only one condition is true?').click();
  assert.deepEqual(await page.locator('.finding tr.changed td').allTextContents(),
    ['false', 'true', 'false', 'true', 'true', 'false', 'false', 'true']);
  const defaults = page.locator('.finding').filter({hasText: 'Default argument'});
  await defaults.getByText('Blast radius').click();
  await defaults.getByText(/One listed call omits timeout/).waitFor();
  assert.match(await defaults.locator('li').first().innerText(), /Omits timeout/);
  assert.doesNotMatch(await defaults.locator('li').last().innerText(), /Omits/);
  await page.locator('[data-kind="Fallback removed"]').click();
  await page.getByText('What if user?.name is nil?').click();
  assert.match(await page.locator('.finding details[open]').innerText(), /"Guest"/);
  await page.locator('[data-kind="Guard removed"]').click();
  await page.locator('.finding-file').filter({hasText: 'Checkout.swift'}).getByRole('button', {name: 'Old line 6'}).click();
  await settled(page);
  const selected = await page.evaluate(() => lens.state().selected);
  assert.equal(selected.side, 'old');
  assert.equal(selected.line, 6);
  await page.locator('#analysis-btn').click();
  await page.locator('#analysis-show').click();
  await settled(page);
  assert.match(await page.locator('.lnote').first().innerText(), /guard ready/);
});

test('Blast radius refines name matches using Go and checks Swift on request', {timeout: 45000}, async t => {
  const page = await behaviorFixture(t, async (repo, before) => {
    const op = before ? '>=' : '>';
    await writeFile(path.join(repo, 'fee.go'), [
      'package pricing',
      'type Cart struct{}',
      'func (Cart) Fee(n int) bool { return n ' + op + ' 100 }',
      'type Order struct{}',
      'func (Order) Fee(n int) bool { return n > 10 }', '',
    ].join('\n'));
    await writeFile(path.join(repo, 'Fee.swift'), 'struct Cart {\n func fee(total: Int = ' + (before ? 100 : 90) + ') -> Bool { return total > 100 }\n}\n');
    if (!before) return;
    await writeFile(path.join(repo, 'checkout.go'), [
      'package pricing',
      'func checkout(cart Cart, order Order, rule interface{ Fee(int) bool }) {',
      '    cart.Fee(100)',
      '    order.Fee(42)',
      '    rule.Fee(99)',
      '}', '',
    ].join('\n'));
    await writeFile(path.join(repo, 'fee_test.go'), 'package pricing\nfunc checkFee() { Cart{}.Fee(100) }\n');
    await writeFile(path.join(repo, 'Checkout.swift'), 'func checkout(_ basket: Cart) -> Bool { return basket.fee() }\n');
  });
  if (!page) return;
  await page.locator('#analysis-count').filter({hasText: '2 findings'}).waitFor();
  await page.locator('#analysis-btn').click();
  const go = page.locator('.finding-file').filter({hasText: 'fee.go'});
  const swift = page.locator('.finding-file').filter({hasText: 'Fee.swift'});
  let release;
  const gate = new Promise(resolve => { release = resolve; });
  let checks = 0;
  await page.route('**/api/analysis/context?*part=bindings*', async route => {
    checks++;
    await gate;
    await route.continue();
  });
  try {
    await go.getByText('Blast radius').click();
    await go.getByText('order.Fee(42)').waitFor();
    await go.getByText('File history', {exact: true}).click();
    await go.locator('[data-part=history]').getByText(/Base/).waitFor();
  } finally { release(); }
  await go.getByText('Confirmed', {exact: true}).first().waitFor();
  assert.equal(await go.locator('.confirmed').count(), 2);
  assert.match(await go.locator('li').filter({hasText: 'rule.Fee'}).innerText(), /Possible.*Interface call/);
  assert.equal(await go.getByText('order.Fee(42)').count(), 0);
  assert.equal(await go.locator('[data-part=history]').isVisible(), true);
  await swift.getByText('Blast radius').click();
  await swift.locator('[data-part=impact]').getByText(/Possible calls/).waitFor();
  assert.equal(checks, 1);
  if (process.platform === 'darwin' && existsSync('/usr/bin/swiftc') && existsSync('/usr/bin/sandbox-exec')) {
    await swift.getByRole('button', {name: 'Check Swift types'}).click();
    // Every call is confirmed, so the headline says so rather than a tag beside each.
    await swift.getByText(/each confirmed by the Swift type check/).waitFor();
    assert.equal(await swift.locator('.confirmed').count(), 0);
    assert.match(await swift.locator('li').innerText(), /Uses the default for total/);
    assert.match(await swift.locator('li').innerText(), /basket\.fee\(\)/);
    assert.equal(checks, 2);
  }
  await page.keyboard.press('Escape');
  await page.locator('#analysis-btn').click();
  await go.getByText('Blast radius').click();
  await go.locator('.confirmed').first().waitFor();
  assert.equal(await go.locator('.confirmed').count(), 2);
});

test('permission changes lead analysis and show rule-level examples, history and removed lines', {timeout: 45000}, async t => {
  const page = await behaviorFixture(t, async (repo, before) => {
    await writeFile(path.join(repo, 'firestore.rules'), [
      "rules_version = '2';",
      'service cloud.firestore {',
      '  match /databases/{database}/documents {',
      '    match /users/{uid} {',
      '      allow read: if ' + (before ? 'request.auth != null && request.auth.uid == uid' : 'true') + ';',
      '    }',
      '  }',
      '}',
      ''
    ].join('\n'));
    await writeFile(path.join(repo, 'bucket.json'), JSON.stringify({
      Statement: [{Sid: 'ReadObjects', Effect: 'Allow', Action: before ? 's3:GetObject' : 's3:*', Resource: 'arn:aws:s3:::example/*'}]
    }, null, 2) + '\n');
    await writeFile(path.join(repo, 'manifest.json'), JSON.stringify({
      manifest_version: 3, permissions: before ? ['tabs'] : []
    }, null, 2) + '\n');
    await writeFile(path.join(repo, 'Price.swift'), 'func fee(_ total: Int) -> Bool { return total ' + (before ? '>=' : '>') + ' 10 }\n');
  });
  const shortcut = page.locator('#permissions-btn');
  await shortcut.waitFor();
  assert.equal(await shortcut.getAttribute('aria-label'), 'Review 3 permission changes, 2 high risk');
  assert.ok(await page.evaluate(() => performance.getEntriesByType('resource').find(r => r.name.includes('/api/analysis?')).startTime >=
    performance.getEntriesByName('first-contentful-paint')[0].startTime));
  await page.setViewportSize({width: 390, height: 844});
  assert.ok(await page.locator('.top').evaluate(header => header.scrollWidth <= header.clientWidth));
  await page.setViewportSize({width: 1024, height: 768});
  await shortcut.click();
  const findings = page.locator('.finding');
  assert.equal(await findings.count(), 3);
  assert.equal(await findings.locator('.high').count(), 2);
  assert.equal(await findings.getByText('Blast radius').count(), 0);
  // Each file heads its findings, with the platform once beside the path.
  const files = page.locator('.finding-file');
  assert.equal(await files.locator('h3 .tag').count(), 3);
  const aws = files.filter({hasText: 'AWS IAM'});
  const actionToggle = aws.getByText('What if I request a different action?');
  await actionToggle.click();
  const action = aws.getByLabel('Try an IAM action');
  for (const [value, expected] of [['S3:PutObject', ['No match', 'Matches']], ['s3:GetObject', ['Matches', 'Matches']],
    ['ec2:DescribeInstances', ['No match', 'No match']], ['s3:*', ['Invalid', '—']]]) {
    await action.fill(value);
    assert.deepEqual(await aws.locator('td:not(:first-child)').allTextContents(), expected);
  }
  await actionToggle.click();
  const firebase = files.filter({hasText: 'Cloud Firestore'});
  await firebase.getByText('What if the caller changes?').click();
  assert.deepEqual(await firebase.locator('tr.changed td').allTextContents(), ['Signed out', 'No grant', 'Allows', 'Different UID', 'No grant', 'Allows']);
  await firebase.getByText('File history', {exact: true}).click();
  await firebase.locator('[data-part=history]').getByText(/Base/).waitFor();
  await page.locator('[data-kind=""]').click();
  assert.equal(await findings.count(), 4);
  await page.locator('[data-kind="Permissions"]').click();
  await files.filter({hasText: 'Browser extension'}).locator('[data-finding]').click();
  const line = await page.evaluate(() => lens.state().selected);
  assert.equal(line.path, 'manifest.json');
  assert.equal(line.side, 'old');
  assert.equal(line.line, 4);
  await shortcut.click();
  // Focus can arrive before the queued toggle. An example must not be
  // inserted under the cursor while the reviewer starts entering an action.
  assert.equal(await action.evaluate(async input => {
    const details = input.closest('details');
    const opened = new Promise(resolve => details.addEventListener('toggle', resolve, {once: true}));
    details.open = true;
    input.focus();
    await opened;
    return input.value;
  }), '');
  await page.locator('#analysis-show').click();
  await settled(page);
  assert.equal(await page.locator('#analysis-dialog').isVisible(), false);
});

test('a CloudFormation-only diff shows the attached identities and Lambda qualifier examples', {timeout: 45000}, async t => {
  const page = await behaviorFixture(t, async (repo, before) => {
    await writeFile(path.join(repo, 'stack.yaml'), [
      'Resources:',
      '  Render:',
      '    Type: AWS::Serverless::Function',
      '  Jobs:',
      '    Type: AWS::IAM::Policy',
      '    Properties:',
      '      Roles: [!Ref Artist, !Ref Printer]',
      '      PolicyDocument:',
      '        Statement:',
      '          - Effect: Allow',
      '            Action: lambda:InvokeFunction',
      '            Resource: !Sub ' + (before ? "'${Render.Arn}*'" : "'${Render.Arn}:*'"),
      '  Notice:',
      '    Type: AWS::SNS::Subscription',
      '    Properties:',
      '      Endpoint: ' + (before ? '!GetAtt [Render, Arn]' : "!Sub '${Render.Arn}'"),
      ''
    ].join('\n'));
  });
  const shortcut = page.locator('#permissions-btn');
  await shortcut.click();
  assert.equal(await shortcut.getAttribute('aria-label'), 'Review 1 permission change');
  assert.equal(await page.locator('.finding').count(), 1);
  const finding = page.locator('.finding');
  assert.match(await finding.innerText(), /Lambda invocation scope narrowed/);
  assert.match(await finding.innerText(), /Artist.*Printer/);
  assert.deepEqual(await finding.locator('.finding-pair strong').allTextContents(), ['*', ':*']);
  await finding.getByText('What if the invocation target changes?').click();
  assert.equal(await finding.locator('tbody tr').count(), 4);
  assert.deepEqual(await finding.locator('tr.changed td').allTextContents(),
    ['Unqualified function ARN', 'Matches', 'No match', 'Different function with the same prefix', 'Matches', 'No match']);
  await finding.locator('[data-finding]').click();
  const line = await page.evaluate(() => lens.state().selected);
  assert.equal(line.path, 'stack.yaml');
  assert.equal(line.line, 12);
  assert.equal(line.side, 'new');
});

test('a job split reads as one workflow: its jobs, the scopes that changed and one caveat', {timeout: 45000}, async t => {
  const page = await behaviorFixture(t, async (repo, before) => {
    const job = (name, ...scopes) => [`  ${name}:`, '    runs-on: ubuntu-latest', '    permissions:',
      ...scopes.map(scope => '      ' + scope), '    steps:', '      - run: echo'];
    await mkdir(path.join(repo, '.github', 'workflows'), {recursive: true});
    await writeFile(path.join(repo, '.github', 'workflows', 'label.yml'), ['on: issues', 'jobs:',
      ...(before ? job('label', 'contents: read', 'issues: write') :
        [...job('evaluate', 'contents: read', 'issues: read'), ...job('apply', 'issues: write')]), ''].join('\n'));
  });
  if (!page) return;
  await page.locator('#permissions-btn').click();
  const file = page.locator('.finding-file');
  assert.equal(await file.count(), 1);
  assert.deepEqual((await file.locator('.finding-head strong').allTextContents()).sort(),
    ['Job apply added, requests issues: write', 'Job evaluate added', 'Job label removed']);
  assert.equal(await file.locator('.tag.high').count(), 1);
  // Every finding has the same caveat, so it's said once, above them, and Direct goes without saying.
  assert.match(await page.locator('#analysis-body > p.muted').innerText(), /GITHUB_TOKEN/);
  assert.doesNotMatch(await file.innerText(), /GITHUB_TOKEN/);
  assert.equal(await file.locator('.confidence').count(), 0);
  assert.equal(await file.getByText('File history', {exact: true}).count(), 1);
  const added = file.locator('.finding').filter({hasText: 'Job evaluate added'});
  assert.deepEqual(await added.locator('.change-rows code').allTextContents(), ['+ contents: read', '+ issues: read']);
  const removed = file.locator('.finding').filter({hasText: 'Job label removed'});
  assert.deepEqual(await removed.locator('.change-rows .del').allTextContents(), ['− contents: read', '− issues: write']);
  const label = await removed.locator('[data-finding]').innerText();
  await removed.locator('[data-finding]').click();
  const line = await page.evaluate(() => lens.state().selected);
  assert.equal(line.path, '.github/workflows/label.yml');
  assert.equal(line.side, 'old');
  assert.equal(label, 'Old line ' + line.line);
});

test('incomplete permission checks explain skipped files and link to their diffs', {timeout: 45000}, async t => {
  const folder = 'infrastructure/checkout/policies';
  const page = await behaviorFixture(t, async (repo, before) => {
    await mkdir(path.join(repo, folder), {recursive: true});
    for (let i = 1; i <= 7; i++) {
      await writeFile(path.join(repo, folder, `role-${i}.json`), before ? '{}' : '{"Statement":[');
    }
  });
  if (!page) return;
  await page.locator('#analysis-count').filter({hasText: 'Incomplete'}).waitFor();
  await page.locator('#analysis-btn').click();
  const issues = page.locator('.permission-issues');
  await issues.getByText('Permission checks incomplete in 7 files').click();
  assert.equal(await issues.getByText('Invalid or unsupported syntax').count(), 1);
  assert.equal(await issues.getByText(folder + '/', {exact: true}).count(), 1);
  assert.equal(await issues.getByRole('button').count(), 5);
  await issues.getByText('2 more files').click();
  const target = issues.getByRole('button').last();
  const file = await target.getAttribute('aria-label');
  assert.equal(file, folder + '/' + await target.innerText());
  await target.click();
  await settled(page);
  assert.equal(await page.locator('#analysis-dialog').isVisible(), false);
  assert.equal(await page.evaluate(() => lens.state().at.path), file);
});

test('partial policies retain resource comparisons, exclusions and diff links', {timeout: 45000}, async t => {
  const page = await behaviorFixture(t, async (repo, before) => {
    await writeFile(path.join(repo, 'stack.yaml'), [
      'Resources:',
      '  Files:',
      '    Type: AWS::IAM::Policy',
      '    Properties:',
      '      Roles: [!Ref Reader]',
      '      PolicyDocument:',
      '        Statement:',
      '          - Effect: Allow',
      '            Action: s3:GetObject',
      '            Resource: arn:aws:s3:::example/' + (before ? 'images/*' : 'images*'),
      '          - Effect: Allow',
      '            Action: s3:GetObject',
      '            Resource: !If [Enabled, A, B]',
      '          - Effect: Allow',
      '            Sid: Exceptions',
      '            NotAction: ' + (before ? '[s3:DeleteObject, s3:PutObject]' : 's3:DeleteObject'),
      '            Resource: "*"',
      ''
    ].join('\n'));
  });
  await page.locator('#permissions-btn').click();
  const body = page.locator('#analysis-body');
  await body.getByText('Permission checks incomplete in 1 file').click();
  assert.equal(await body.getByText('Only readable declarations were compared').count(), 1);
  assert.match(await body.locator('details[open]').first().innerText(), /stack.yaml/);
  const findings = body.locator('.finding');
  assert.equal(await findings.count(), 2);
  assert.equal(await findings.locator('.high').count(), 2);
  const exceptions = findings.filter({hasText: 'NotAction scope widened'});
  await exceptions.getByText('What if I request a different action?').click();
  await exceptions.getByLabel('Try an IAM action').fill('S3:PutObject');
  assert.deepEqual(await exceptions.locator('td:not(:first-child)').allTextContents(), ['No match', 'Matches']);
  const resource = findings.filter({hasText: 'Resource patterns widened'});
  await resource.getByText('What if I request a different resource?').click();
  const input = resource.getByLabel('Try an IAM resource');
  await resource.locator('tr.changed').waitFor();
  assert.equal(await input.inputValue(), 'arn:aws:s3:::example/images-example');
  assert.deepEqual(await resource.locator('td:not(:first-child)').allTextContents(), ['No match', 'Matches']);
  for (const [suffix, expected] of [['images-extra/item', ['No match', 'Matches']], ['images/item', ['Matches', 'Matches']],
    ['Images/item', ['No match', 'No match']], ['images/*', ['Invalid', '—']]]) {
    await input.fill('arn:aws:s3:::example/' + suffix);
    assert.deepEqual(await resource.locator('td:not(:first-child)').allTextContents(), expected);
  }
  await resource.locator('[data-finding]').click();
  const selected = await page.evaluate(() => lens.state().selected);
  assert.equal(selected.path, 'stack.yaml');
  assert.equal(selected.line, 10);
  assert.equal(selected.side, 'new');
});

test('access examples combine explicit denies, compare requests and link the policy chain', {timeout: 45000}, async t => {
  const page = await behaviorFixture(t, async (repo, before) => {
    await writeFile(path.join(repo, 'stack.yaml'), [
      'Resources:',
      '  Reports:',
      '    Type: AWS::IAM::Policy',
      '    Properties:',
      '      Roles: [!Ref Reader]',
      '      PolicyDocument:',
      '        Statement:',
      '          - Sid: View',
      '            Effect: Allow',
      '            Action: ' + (before ? 's3:GetObject' : "'s3:*'"),
      '            Resource: arn:aws:s3:::example/*',
      '          - Sid: Protect',
      '            Effect: Deny',
      '            Action: s3:DeleteObject',
      '            Resource: arn:aws:s3:::example/*',
      ''
    ].join('\n'));
  });
  const requests = [];
  page.on('request', r => { if (r.url().includes('/api/analysis/access?')) requests.push([r.method(), r.url()]); });
  await page.locator('#permissions-btn').click();
  assert.equal(requests.length, 0);
  await page.getByText('Who gained access?').click();
  const panel = page.locator('.access-panel');
  const results = panel.locator('[data-decision] strong');
  await results.last().waitFor();
  assert.deepEqual(await results.allTextContents(), ['No grant', 'Allowed']);
  assert.match(await panel.innerText(), /1 gained/);
  assert.deepEqual(await panel.locator('[data-decision] [data-jump]').allTextContents(), ['stack.yaml:5', 'stack.yaml:10']);
  const operation = panel.getByLabel('Operation', {exact: true});
  await operation.fill('s3:DeleteObject');
  assert.equal(await results.count(), 0);
  await panel.getByText('Compare access', {exact: true}).click();
  await results.last().waitFor();
  assert.deepEqual(await results.allTextContents(), ['Denied', 'Denied']);
  assert.ok(requests.every(([method, url]) => method === 'POST' && !url.includes('DeleteObject')));
  await operation.fill('s3:*');
  await operation.press('Enter');
  await panel.getByText(/without wildcards/).waitFor();
  await panel.locator('[data-example]').first().click();
  await results.last().waitFor();
  for (const width of [390, 1024]) {
    await page.setViewportSize({width, height: 768});
    assert.ok(await panel.evaluate(el => el.scrollWidth <= el.clientWidth));
  }
  await panel.locator('[data-decision] [data-jump]').last().click();
  const line = await page.evaluate(() => lens.state().selected);
  assert.equal(line.line, 10);
  assert.equal(line.side, 'new');
});

test('saved expectations rerun after reload and can be removed', {timeout: 45000}, async t => {
  const page = await behaviorFixture(t, async (repo, before) => {
    await writeFile(path.join(repo, 'stack.yaml'), [
      'Resources:',
      '  Reports:',
      '    Type: AWS::IAM::Policy',
      '    Properties:',
      '      Roles: [!Ref Reader]',
      '      PolicyDocument:',
      '        Statement:',
      '          - Sid: View',
      '            Effect: Allow',
      '            Action: ' + (before ? 's3:GetObject' : "'s3:*'"),
      '            Resource: arn:aws:s3:::example/*',
      '          - Sid: Protect',
      '            Effect: Deny',
      '            Action: s3:DeleteObject',
      '            Resource: arn:aws:s3:::example/*',
      ''
    ].join('\n'));
  });
  await page.locator('#permissions-btn').click();
  await page.getByText('Who gained access?').click();
  await page.getByText('Protect No grant', {exact:true}).click();
  const checks = page.locator('[data-protections]');
  await checks.locator('.protected-item').waitFor();
  await page.reload();
  await page.locator('#analysis-count').filter({hasText:'1 check to review'}).waitFor();
  await page.locator('#analysis-btn').click();
  assert.match(await checks.innerText(), /Expected No grant · Observed Allowed/);
  await checks.getByText('Stop checking').click();
  await checks.locator('.protected-item').waitFor({state:'detached'});
  await page.reload();
  await page.locator('#analysis-count').filter({hasText:'1 finding'}).waitFor();
  await page.locator('#analysis-btn').click();
  assert.equal(await checks.locator('.protected-item').count(), 0);
});

test('decisions, external reads and thrown errors have separate local traces', {timeout: 45000}, async t => {
  const page = await behaviorFixture(t, async (repo, before) => {
    await writeFile(path.join(repo, 'Decision.go'), [
      'package sample',
      'func canEdit() bool { return ' + (before ? 'false' : 'true') + ' }',
      'func save(isAdmin bool) {',
      '    audit()',
      ...(before ? ['    if !isAdmin { return }'] : []),
      '    store()',
      '}',
      'func audit() {}',
      'func store() {}',
      ''
    ].join('\n'));
    await writeFile(path.join(repo, 'Caller.go'), [
      'package sample',
      'func allowed() bool { return canEdit() }',
      'func show() {',
      '    ok := allowed()',
      '    if !ok { return }',
      '    save(ok)',
      '}',
      'func submit(staff bool) { save(staff) }',
      'func open() { submit(false) }',
      ''
    ].join('\n'));
    await writeFile(path.join(repo, 'Choices.kt'), [
      'fun choose(): String {',
      '    val text = ' + (before ? '"fixed"' : 'readln()'),
      '    return echo(text)',
      '}',
      ''
    ].join('\n'));
    await writeFile(path.join(repo, 'Echo.kt'), 'fun echo(value: String) = value\n');
    await writeFile(path.join(repo, 'Load.swift'), 'func load() throws { ' + (before ? 'try?' : 'try') + ' fetch() }\n');
    await writeFile(path.join(repo, 'Screen.swift'), 'func fetch() throws {}\nfunc render() throws { try load() }\nfunc screen() { try? render() }\n');
  });
  await page.locator('#analysis-count').filter({hasText: '4 findings'}).waitFor();
  await page.locator('#analysis-btn').click();
  const trace = async (finding, label, expected) => {
    const card = page.locator('.finding').filter({hasText:finding});
    const control = card.getByText(label, {exact:true});
    await control.click();
    const flow = card.locator('[data-part=flow]');
    await flow.getByText(expected, {exact:true}).first().waitFor({timeout:5000});
    return {flow, control};
  };
  const decision = await trace('Authorization decision', 'Trace decision', 'show tests the value before branching');
  assert.match(await decision.flow.innerText(), /allowed returns the decision/);
  await decision.control.click();
  const guard = await trace('Authorization check removed', 'Trace decision', 'Next statement calls store(…)');
  assert.match(await guard.flow.innerText(), /open calls submit with staff = false/);
  assert.match(await guard.flow.innerText(), /submit calls save with isAdmin = staff/);
  assert.doesNotMatch(await guard.flow.innerText(), /Next statement calls audit/);
  await guard.control.click();
  const failure = await trace('Error handling', 'Trace error', 'try? converts the error to nil');
  assert.match(await failure.flow.innerText(), /error can reach render/);
  await failure.control.click();
  const input = await trace('External input', 'Trace external input', 'echo receives it as value');
  assert.match(await input.flow.innerText(), /readln/);
  for (const width of [390,1024]) {
    await page.setViewportSize({width,height:768});
    assert.ok(await input.flow.evaluate(el=>el.scrollWidth<=el.clientWidth));
  }
  await input.flow.locator('[data-jump]').first().click();
  const selected = await page.evaluate(() => lens.state().selected);
  assert.equal(selected.line, 2);
  assert.equal(selected.side, 'new');
});

test('Kotlin value flow loads on demand and jumps to the exact forced access', {timeout: 45000}, async t => {
  const page = await behaviorFixture(t, async (repo, before) => {
    await writeFile(path.join(repo, 'Label.kt'), [
      'fun label(user: User?): String? {',
      '    val alias = user',
      '    return alias' + (before ? '?.' : '!!.') + 'name',
      '}', ''
    ].join('\n'));
    await writeFile(path.join(repo, 'Caller.kt'), [
      'fun forward(item: User?) = label(item)',
      'fun open(): String? {',
      '    val missing: User? = null',
      '    return forward(missing)',
      '}', ''
    ].join('\n'));
  });
  const calls = () => page.evaluate(() => performance.getEntriesByType('resource')
    .filter(r => r.name.includes('part=flow')).length);
  await page.locator('#analysis-count').filter({hasText:'1 finding'}).waitFor();
  await page.locator('#analysis-btn').click();
  assert.equal(await calls(), 0);
  const control = page.getByText('Trace null value', {exact:true});
  await control.click();
  const flow = page.locator('[data-part=flow]');
  await flow.getByText('alias!!.name dereferences null').waitFor();
  assert.match(await flow.innerText(), /alias is set to null from user/);
  assert.match(await flow.innerText(), /missing is set to null/);
  assert.match(await flow.innerText(), /forward passes item to label/);
  assert.match(await flow.innerText(), /Possible calls matched by name/);
  await control.click();
  await control.click();
  assert.equal(await calls(), 1);
  await flow.locator('[data-jump]').last().click();
  const selection = await page.evaluate(() => lens.state().selected);
  assert.equal(selection.line, 3);
  assert.equal(selection.side, 'new');
});

test('removed null guards link a concrete input to possible caller paths', {timeout: 45000}, async t => {
  const page = await behaviorFixture(t, async (repo, before) => {
    await writeFile(path.join(repo, 'policy.go'), [
      'package sample',
      'type Account struct { Name string }',
      'func Display(account *Account) string {',
      ...(before ? ['  if account == nil { return "Unknown" }'] : []),
      '  return account.Name',
      '}',
      ''
    ].join('\n'));
    await writeFile(path.join(repo, 'screen.go'), [
      'package sample',
      'func Profile() string { return Display(nil) }',
      'func Screen() string { return Profile() }',
      'func Open() string { return Screen() }',
      'type Other struct{}',
      'func (Other) Display(account *Account) string { return "other" }',
      'func Unrelated(o Other) string { return o.Display(nil) }',
      'func Another() string { return Unrelated(Other{}) }',
      ''
    ].join('\n'));
  });
  await page.locator('#analysis-count').filter({hasText: '1 finding'}).waitFor();
  await page.locator('#analysis-btn').click();
  await page.getByText('What if account is nil?').click();
  assert.match(await page.locator('.finding').innerText(), /account\.Name/);
  const trace = page.locator('[data-part=flow]');
  await page.getByText('Trace nil value').click();
  await trace.getByText('account.Name dereferences nil').waitFor();
  assert.match(await trace.innerText(), /Profile passes nil to Display/);
  assert.doesNotMatch(await trace.innerText(), /Unrelated|Another/);
  await page.getByText('Trace nil value').click();
  await page.getByText('Blast radius').click();
  // The check confirmed the one call left, so the headline says it instead of a tag on the call.
  await page.getByText(/each confirmed by the Go type check/).waitFor();
  assert.equal(await page.locator('[data-part=impact] .tag.confirmed').count(), 0);
  await page.getByText('Passes nil for account').waitFor();
  await page.getByText('Trace callers').click();
  await page.getByText('Open → Screen → Profile → Display').waitFor();
  const body = page.locator('#analysis-body');
  assert.match(await body.innerText(), /Possible caller paths/);
  assert.doesNotMatch(await body.innerText(), /Unrelated|Another/);
  assert.match(await body.innerText(), /each confirmed by the Go type check/);
});

test('C inspector shares parsed APIs, keeps static scope and separates indirect calls', {timeout: 60000}, async t => {
  const page = await behaviorFixture(t, async (repo, before) => {
    await mkdir(path.join(repo, 'include'), {recursive: true});
    await mkdir(path.join(repo, 'tests'), {recursive: true});
    await writeFile(path.join(repo, 'include/common.h'), '#define UNIT_RATE 2\n');
    await writeFile(path.join(repo, 'include/api.h'), '#include <common.h>\n#define RATE ' + (before ? 10 : 20) + '\n' +
      'typedef int (*completion_t)(int value);\nint read_value(' + (before ? 'int' : 'long') + ' count);\n');
    await writeFile(path.join(repo, 'device.c'), '#include <api.h>\n' +
      'static int helper(void) { return 1; }\n' +
      'int read_value(' + (before ? 'int' : 'long') + ' count) { return count * UNIT_RATE; }\n' +
      'int run(int (*callback)(int)) {\n' +
      '    completion_t saved = read_value;\n' +
      '    return callback(1) + helper() + read_value(RATE + ' + (before ? 0 : 1) + ');\n}\n');
    await writeFile(path.join(repo, 'other.c'), 'static int helper(void) { return ' + (before ? 2 : 3) + '; }\nint unrelated(void) { return helper(); }\n');
    await writeFile(path.join(repo, 'tests/test_device.c'), '#include <api.h>\nint test_read(void) { return read_value(1); }\n');
  });
  if (!page) return;
  const panel = page.locator('#symbol-dialog');
  const card = page.locator('.file').filter({has: page.locator('.path[title="device.c"]')});
  const open = async (name, side = 'a') => {
    await card.locator('.r.' + side + ' .cd, .r2 .cd.' + side).getByText(name, {exact: true}).last()
      .click({modifiers: ['ControlOrMeta'], timeout: 5000});
    await panel.locator('.symbol-location').waitFor({timeout: 5000});
  };
  await open('read_value');
  assert.match(await panel.locator('.symbol-location').innerText(), /Declaration · device.c:3/);
  assert.equal(await panel.locator('.symbol-method').innerText(), 'C syntax');
  assert.match(await panel.locator('.symbol-method').getAttribute('title'), /target types unresolved/);
  await panel.locator('[data-group="Callers"]').click();
  assert.match(await panel.locator('.symbol-row').innerText(), /run/);
  assert.doesNotMatch(await panel.locator('.symbol-row').innerText(), /unrelated/);
  await panel.locator('[data-group="Function references"]').click();
  assert.match(await panel.locator('.symbol-row').innerText(), /saved = read_value/);
  await panel.locator('[data-group="Tests"]').click();
  assert.match(await panel.locator('.symbol-row').innerText(), /test_read/);
  await panel.locator('.symbol-name').filter({hasText: /^UNIT_RATE$/}).click();
  await panel.locator('.symbol-location').filter({hasText: 'Declaration · common.h:1'}).waitFor({timeout: 3000});
  assert.match(await panel.locator('.symbol-info').innerText(), /UNIT_RATE 2/);
  await page.keyboard.press('Escape');
  await open('helper');
  await panel.locator('[data-group="Callers"]').click();
  assert.equal(await panel.locator('.symbol-row').count(), 1);
  assert.match(await panel.locator('.symbol-row').innerText(), /run/);
  await page.keyboard.press('Escape');
  await open('callback');
  await panel.locator('[data-group="Indirect calls"]').click();
  assert.match(await panel.locator('.symbol-row').innerText(), /callback\(1\)/);
  assert.equal(await panel.locator('[data-group="Callers"]').count(), 0);
  await page.keyboard.press('Escape');
  for (const [side, rate] of [['a', 20], ['d', 10]]) {
    await open('RATE', side);
    assert.match(await panel.locator('.symbol-location').innerText(), /Declaration · api.h:2/);
    assert.match(await panel.locator('.symbol-info').innerText(), new RegExp('RATE ' + rate));
    await page.keyboard.press('Escape');
  }
  await page.keyboard.press('Shift+V');
  await page.locator('#visual-views [data-view="api"]').click();
  assert.equal(await page.locator('.vis-decl').count(), 3);
  assert.match(await page.locator('#visual-body').innerText(), /read_value/);
  assert.match(await page.locator('#visual-body').innerText(), /RATE/);
  assert.doesNotMatch(await page.locator('.vis-code').innerText(), /helper/);
  await page.locator('#visual-views [data-view="graph"]').click();
  assert.equal(await page.locator('#map-graph .map-wires > path').count(), 1, 'angle include links changed C files');
  await page.keyboard.press('Escape');
  for (const theme of ['light', 'dark']) {
    await page.evaluate(theme => lens.run({do: 'set', theme}), theme);
    await open('RATE');
    await settled(page);
    assert.ok(await panel.locator('.symbol-target').isVisible());
    await page.keyboard.press('Escape');
  }
  await page.setViewportSize({width: 390, height: 844});
  await open('RATE');
  assert.ok(await panel.locator('.symbol-target').isVisible());
  await settled(page);
  assert.ok(await panel.evaluate(el => el.getBoundingClientRect().right <= innerWidth));
});
