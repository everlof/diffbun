// The pictures of the page: the README's (docs/img), the one a shared link shows (landing/og.png) and the icons, also
// the extension's.
//
//   ./build.sh && python3 landing/build.py && node landing/pictures.mjs
//
// It serves Bun's pull request with the built command, asks in its chat as a reader does, and answers with the commands
// an agent uses. Everything in the pictures is the page itself, set in Inter and JetBrains Mono, which have to be
// installed: a Mac's own fonts may not be used in pictures. They're made rarely, so look at each one before committing it.
import assert from 'node:assert/strict';
import { execFile, spawn } from 'node:child_process';
import { mkdir, mkdtemp, readFile, readdir, rm, writeFile } from 'node:fs/promises';
import os from 'node:os';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { promisify } from 'node:util';
import { chromium } from 'playwright';

const root = path.dirname(path.dirname(fileURLToPath(import.meta.url)));
const command = path.join(root, '.build', 'review-lens');
const example = JSON.parse(await readFile(path.join(root, 'landing', 'examples.json'), 'utf8')).find(e => e.id === 'bun');
const cache = await mkdtemp(path.join(os.tmpdir(), 'diffbun-pictures-'));
const env = { ...process.env, REVIEW_LENS_CACHE: cache, REVIEW_LENS_AGENT: '0', REVIEW_LENS_CHANNEL: '0' };
for (const name of ['ANTHROPIC_API_KEY', 'ANTHROPIC_AUTH_TOKEN', 'TYPESAFE_API_KEY', 'REVIEW_LENS_SESSION']) delete env[name];
const FONTS = ':root { --sans: Inter; --mono: "JetBrains Mono"; } code, pre, .cd { font-variant-ligatures: none; }';

const server = spawn(command, ['--repo', path.join(root, '.build', 'landing-sources', example.id), `${example.base}..${example.head}`,
  '--no-gh', '--no-open', '--serve', '--port', '0', '--top', '0', '--title', example.title, '--theme', 'auto', '--view', 'unified'],
{ env, stdio: 'ignore' });
const browser = await chromium.launch({ channel: 'chrome', headless: true });
try {
  let session;
  for (let tries = 0; !session; tries++) {
    assert.ok(tries < 300, 'the server did not start');
    await new Promise(resolve => setTimeout(resolve, 100));
    const names = await readdir(path.join(cache, 'serve')).catch(() => []);
    const file = names.find(name => name.endsWith('.json'));
    if (file) session = await readFile(path.join(cache, 'serve', file), 'utf8').then(JSON.parse).catch(() => null);
  }
  const port = new URL(session.url).port;
  const agent = (...args) => promisify(execFile)(command, [...args, '--session', port], { env });

  const context = await browser.newContext({ viewport: { width: 1440, height: 900 }, deviceScaleFactor: 2, colorScheme: 'light' });
  const page = await context.newPage();
  await page.goto(session.url);
  await page.addStyleTag({ content: FONTS });
  await page.waitForFunction(() => window.lens && lens.shown.length === 2);
  const fonts = await page.evaluate(async () => {
    const width = family => { const c = document.createElement('canvas').getContext('2d'); c.font = `40px ${family}`; return c.measureText('Review #0 {}').width; };
    return width('Inter, monospace') !== width('monospace') && width('"JetBrains Mono", serif') !== width('serif');
  });
  assert.ok(fonts, 'install Inter and JetBrains Mono first');

  await page.evaluate(() => lens.run({ do: 'set', chat: true, overview: false }));
  const listening = agent('wait', '--timeout', '60');
  await page.locator('#chat-form textarea').fill('Why did a cached install hang?');
  await page.locator('#chat-form textarea').press('Enter');
  await listening;
  await agent('do', JSON.stringify([
    { do: 'lens', name: 'The check that moved', lines: [{ path: example.core, line: 2393, to: 2398, note: 'Runs for every connection now, through a proxy or not.' }] },
    { do: 'goto', path: example.core, line: 2393 },
  ]));
  await agent('say', 'A 304 has no body. Through a proxy, the check that says so was skipped, so the client waited for bytes that never came.\n\n'
    + `The fix moves it out of the proxy guard, at \`${example.core}:2396\`. Keep-alive stays inside.`);
  agent('wait', '--timeout', '60').catch(() => {});  // an agent that goes on listening
  await page.waitForTimeout(1500);

  const pictures = path.join(root, 'docs', 'img');
  await mkdir(pictures, { recursive: true });
  // The page has the colour of GitHub's own, so the README's pictures get an edge.
  const frame = await browser.newPage({ viewport: { width: 1442, height: 902 }, deviceScaleFactor: 2 });
  for (const [theme, edge] of [['light', '#d1d9e0'], ['dark', '#3d444d']]) {
    await page.emulateMedia({ colorScheme: theme });
    await page.waitForTimeout(500);
    const shot = (await page.screenshot()).toString('base64');
    await frame.setContent(`<body style="margin:0"><img style="display:block;width:1440px;border:1px solid ${edge};border-radius:12px" src="data:image/png;base64,${shot}">`);
    await frame.waitForFunction(() => document.images[0].complete);
    await writeFile(path.join(cache, `page-${theme}.png`), await frame.screenshot({ omitBackground: true }));
    await promisify(execFile)('cwebp', ['-quiet', '-q', '82', path.join(cache, `page-${theme}.png`), '-o', path.join(pictures, `page-${theme}.webp`)]);
  }

  await page.emulateMedia({ colorScheme: 'light' });
  await page.setViewportSize({ width: 1180, height: 760 });
  await page.waitForTimeout(600);
  const small = await page.screenshot();
  const card = await browser.newPage({ viewport: { width: 1200, height: 630 } });
  await card.setContent((await readFile(path.join(root, 'landing', 'og.html'), 'utf8')).replace('{{page}}', `data:image/png;base64,${small.toString('base64')}`));
  await card.waitForFunction(() => document.images[0].complete);
  await writeFile(path.join(root, 'landing', 'og.png'), await card.screenshot());

  // The icon an app shows beside a shared link takes a picture, not an SVG, as does a browser's for an extension. It's
  // the README's logo; Apple's has it on white to the edges, since Apple rounds the corners itself.
  const logo = await readFile(path.join(root, 'docs', 'img', 'diffbun.svg'), 'utf8');
  for (const [name, size, svg, clear] of [['landing/icon.png', 32, logo, true],
    ...[16, 32, 48, 128].map(size => [`extension/icon-${size}.png`, size, logo, true]),
    ['landing/apple-touch-icon.png', 180, logo.replace(/<rect [^>]*\/>/, '<rect width="24" height="24" fill="#fff"/>'), false]]) {
    const icon = await browser.newPage({ viewport: { width: size, height: size } });
    await icon.setContent(`<body style="margin:0"><img style="display:block;width:${size}px" src="data:image/svg+xml,${encodeURIComponent(svg)}">`);
    await icon.waitForFunction(() => document.images[0].complete);
    await writeFile(path.join(root, name), await icon.screenshot({ omitBackground: clear }));
  }
  console.log('docs/img/page-light.webp, docs/img/page-dark.webp, landing/og.png, landing/icon.png, landing/apple-touch-icon.png, extension/icon-*.png');
} finally {
  await browser.close();
  server.kill();
  await rm(cache, { recursive: true, force: true });
}
