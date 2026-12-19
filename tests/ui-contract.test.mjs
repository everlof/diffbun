// The page's look, measured on a rendered page (AGENTS.md says why): one height for each kind of control, a toolbar
// that keeps to one row, and lists and cards that stay where they are while the reader works.
import assert from 'node:assert/strict';
import { execFile } from 'node:child_process';
import { after, before, test } from 'node:test';
import { mkdtemp, mkdir, readFile, rm, writeFile } from 'node:fs/promises';
import os from 'node:os';
import path from 'node:path';
import { pathToFileURL } from 'node:url';
import { promisify } from 'node:util';
import { chromium } from 'playwright';
import { newPage, root, runLens, testEnvironment } from './helpers.mjs';

const exec = promisify(execFile);
let browser, unavailable, folder, report;

before(async () => {
  try {
    browser = await chromium.launch({ channel: 'chrome', headless: true });
  } catch (error) {
    if (!/Chromium distribution 'chrome' is not found|Executable doesn't exist/.test(error.message)) throw error;
    unavailable = 'Browser checks require installed Google Chrome.';
    return;
  }
  folder = await mkdtemp(path.join(os.tmpdir(), 'review-lens-ui-'));
  const repo = path.join(folder, 'repo');
  const git = (...args) => exec('git', ['-C', repo, ...args]);
  const write = async files => {
    for (const [name, text] of Object.entries(files)) {
      await mkdir(path.dirname(path.join(repo, name)), { recursive: true });
      await writeFile(path.join(repo, name), text);
    }
  };
  const lines = (edits = {}) => Array.from({ length: 80 }, (_, i) => edits[i] ?? `export const value${i} = ${i};`).join('\n') + '\n';
  const state = retries => Buffer.concat([Buffer.from('82a3706164c50190', 'hex'), Buffer.from(Array.from({ length: 400 }, (_, i) => i & 255)),
    Buffer.from('a772657472696573', 'hex'), Buffer.from([retries])]);
  const svg = fill => `<svg xmlns="http://www.w3.org/2000/svg" width="64" height="64"><circle cx="32" cy="32" r="24" fill="${fill}"/></svg>\n`;
  await mkdir(repo);
  await git('init', '-q', '-b', 'main');
  await write({
    'src/app/deep/util.ts': lines(),
    'src/app/main.ts': 'export function main() {\n  return 1;\n}\n',
    'docs/icon.svg': svg('red'),
    'docs/notes.md': '# Notes\n\nFirst.\n',
    'config.json': '{"retries": 2}\n',
    // {"pad": <400 bytes>, "retries": 2}
    'data/state.msgpack': state(2),
  });
  await git('add', '-A');
  await git('-c', 'user.name=UI Test', '-c', 'user.email=test@example.invalid', '-c', 'commit.gpgsign=false', 'commit', '-qm', 'Base');
  await write({
    'src/app/deep/util.ts': lines({ 20: 'export const value20 = fetch("/api/secret");', 60: 'export const value60 = await retry(() => save());' }),
    'src/app/main.ts': 'export async function main() {\n  try { return await run(); } catch (error) { throw new Error("main failed"); }\n}\n',
    'src/app/added.ts': 'export const added = true;\n',
    'docs/icon.svg': svg('blue'),
    'docs/notes.md': '# Notes\n\nFirst.\n\nSecond.\n',
    'config.json': '{"retries": 3}\n',
    'data/state.msgpack': state(3),
  });
  const output = path.join(folder, 'ui.html');
  await runLens(['--repo', repo, '--worktree', '--no-gh', '--no-open', '--top', '0', '-o', output],
    { env: testEnvironment(path.join(folder, 'cache')) });
  report = pathToFileURL(output).href;
}, { timeout: 30_000 });

after(async () => {
  await browser?.close();
  if (folder) await rm(folder, { recursive: true, force: true });
});

// Scrolls to a file and waits for the previews on screen to load.
async function show(page, file) {
  await page.evaluate(file => lens.goFile(lens.files.find(f => f.path === file)), file);
  await page.waitForFunction(() => document.querySelector('.ic-canvas') &&
    !document.querySelector('.image-compare.ic-pending, .image-compare.ic-busy'));
}

// Text set as a link, and the segments of a hunk header, as tall as its row, aren't boxed controls.
const UNBOXED = '.link, .hh button';

test('controls come in two heights and badges in one', { timeout: 30_000 }, async t => {
  if (unavailable) return t.skip(unavailable);
  const page = await newPage(browser, report, t);
  await show(page, 'docs/icon.svg');
  const wrong = await page.evaluate(unboxed => {
    const out = [], seen = el => { const r = el.getBoundingClientRect(); return r.width && r.height && r.bottom > 0 && r.top < innerHeight; };
    const describe = el => el.outerHTML.slice(0, 90);
    for (const el of document.querySelectorAll('button, select, input, summary, label.viewed, a.icon-btn')) {
      if (!seen(el) || el.matches(unboxed) || ['checkbox', 'range'].includes(el.type)) continue;
      const want = el.matches('.chip') || el.closest('.file, .lens-bar, .update-bar') ? 24 : 28, height = Math.round(el.getBoundingClientRect().height);
      if (height !== want) out.push(`${describe(el)}: ${height}px, not ${want}px`);
    }
    for (const el of document.querySelectorAll('.tag, .risk, .fh .st')) {
      const height = Math.round(el.getBoundingClientRect().height);
      if (seen(el) && height !== 20) out.push(`${describe(el)}: ${height}px, not 20px`);
    }
    return out;
  }, UNBOXED);
  assert.deepEqual(wrong, [], 'see AGENTS.md: sizes come from the tokens');
});

test('the toolbar keeps to one row, dropping its words before it wraps', { timeout: 30_000 }, async t => {
  if (unavailable) return t.skip(unavailable);
  const page = await newPage(browser, report, t);
  const oneRow = () => page.waitForFunction(() => {
    const row = [...document.getElementById('toolbar').children].filter(el => !el.hidden && !el.matches('#lens-bar, #update-bar'));
    return Math.max(...row.map(el => el.offsetTop)) < Math.min(...row.map(el => el.offsetTop + el.offsetHeight));
  }, null, { timeout: 2000 });
  for (const width of [1440, 1024]) {
    await page.setViewportSize({ width, height: 900 });
    await oneRow();
  }
  assert.match(await page.locator('#toolbar').getAttribute('class'), /compact/);
  assert.ok(await page.getByRole('button', { name: 'Fold quiet' }).isVisible(), 'a button without its word keeps it for screen readers');
  await page.setViewportSize({ width: 1366, height: 900 });
  await page.locator('#chat-btn').click();
  await oneRow();
});

test('the top bar has the title, what is said of the change under it, and only buttons at the right', { timeout: 30_000 }, async t => {
  if (unavailable) return t.skip(unavailable);
  const page = await newPage(browser, report, t);
  assert.match(await page.locator('.top-sub').innerText(), /7 files\s*\+\d+ −\d+$/);
  const others = await page.locator('.top-actions').evaluate(el => [...el.querySelectorAll('*')]
    .filter(x => x.getClientRects().length && x.textContent.trim() && !x.closest('button, [popover]') && !x.matches('.tog-group')).map(x => x.outerHTML.slice(0, 90)));
  assert.deepEqual(others, [], 'see AGENTS.md: what is said of the change goes under the title');
  // A count of 0 says nothing.
  assert.equal(await page.locator('.top-actions .count:visible').count(), 0);
  await page.evaluate(() => lens.run({ do: 'note', path: 'config.json', line: 1, text: 'Why three?' }));
  assert.deepEqual(await page.locator('.top-actions .count:visible').allInnerTexts(), ['1']);
  // The panels' buttons say which is open, and the notes and the threads have one place.
  const notes = page.locator('#notes-btn');
  await notes.click();
  assert.equal(await notes.getAttribute('aria-pressed'), 'true');
  assert.match(await notes.getAttribute('class'), /\bon\b/);
  await page.keyboard.press('Escape');
  assert.equal(await notes.getAttribute('aria-pressed'), 'false');
});

test('filter chips keep their places while their counts change', { timeout: 30_000 }, async t => {
  if (unavailable) return t.skip(unavailable);
  const page = await newPage(browser, report, t);
  await page.locator('#facets-box summary').click();
  assert.ok(await page.locator('#facets .chip').count() > 10, 'the chips are drawn as the box opens');
  const places = () => page.locator('#facets .chip').evaluateAll(chips => chips.map(chip => {
    const r = chip.getBoundingClientRect();
    return `${chip.dataset.facet}:${chip.dataset.v} ${Math.round(r.left)},${Math.round(r.top)},${Math.round(r.width)}`;
  }));
  const before = await places();
  await page.locator('#facets .chip[data-facet="st"][data-v="A"]').click();
  assert.deepEqual(await places(), before);
  await page.locator('#facets-clear').click();
  assert.deepEqual(await places(), before);
});

test('the file list keeps one column for counts and scores', { timeout: 30_000 }, async t => {
  if (unavailable) return t.skip(unavailable);
  const page = await newPage(browser, report, t);
  const edges = await page.locator('#tree .tr .risk').evaluateAll(pills => [...new Set(pills.map(pill => Math.round(pill.getBoundingClientRect().right)))]);
  assert.equal(edges.length, 1, `the scores end at ${edges.join(', ')}`);
});

test('a view switch draws the cards again without moving them or loading previews again', { timeout: 30_000 }, async t => {
  if (unavailable) return t.skip(unavailable);
  const page = await newPage(browser, report, t);
  await show(page, 'docs/icon.svg');
  const frames = await page.evaluate(() => new Promise(resolve => {
    const snap = () => [...document.querySelectorAll('#files > .file')]
      .map(card => `${card.id} ${Math.round(card.getBoundingClientRect().top)} ${card.offsetHeight}`).join(' | ') +
      ` · ${document.querySelectorAll('.ic-canvas').length} previews, ${document.querySelectorAll('.image-compare.ic-pending').length} loading`;
    const out = [snap()];
    document.getElementById('invisibles-btn').click();
    out.push(snap());
    let n = 0;
    const tick = () => { out.push(snap()); if (++n < 4) requestAnimationFrame(tick); else resolve(out); };
    requestAnimationFrame(tick);
  }));
  assert.ok(frames.every(frame => frame === frames[0]), frames.join('\n'));
});

test('titles show as quick tooltips, with their shortcut as a key', { timeout: 30_000 }, async t => {
  if (unavailable) return t.skip(unavailable);
  const page = await newPage(browser, report, t);
  const wrap = page.locator('#wrap-btn'), tip = page.locator('#tip.hint');
  await wrap.hover();
  assert.equal(await wrap.getAttribute('title'), null, 'the browser shows no tooltip of its own');
  await tip.waitFor({ timeout: 1000 });
  assert.equal(await tip.locator('kbd').textContent(), 'w');
  assert.ok((await tip.boundingBox()).y >= (await wrap.boundingBox()).y + (await wrap.boundingBox()).height, 'under its control');
  await page.locator('#nums-btn').hover();
  await page.waitForFunction(() => /score beside each line/.test(document.getElementById('tip').textContent), null, { timeout: 200 });
  await page.locator('#title').hover();
  await tip.waitFor({ state: 'hidden' });
  assert.match(await wrap.getAttribute('title'), /Wrap long lines/);
});

const STYLESHEETS = ['report.css', 'image-compare.css', 'review-tools.css', 'visual-overview.css'];
const SIZES = [11, 12, 13, 16, 22];

test('type comes in five sizes', { timeout: 30_000 }, async t => {
  if (unavailable) return t.skip(unavailable);
  // In the stylesheets: every font size outside the tokens is a token, or em in a rendered document.
  const loose = [];
  for (const name of STYLESHEETS) {
    const css = (await readFile(path.join(root, 'assets', name), 'utf8')).replace(/:root\s*\{[^}]*\}/, '');
    css.split('\n').forEach((line, i) => {
      for (const [, value] of line.matchAll(/font(?:-size)?:\s*((?:\d{3}\s+)?[^;/}]*?)(?:\/[^;]*)?;/g)) {
        if (/inherit|var\(--fs-|^[\d.]+em$/.test(value) || /^(?:normal|\d{3})$/.test(value)) continue;
        if (/\d(px|rem|pt)/.test(value)) loose.push(`${name}:${i + 1}: ${line.trim()}`);
      }
    });
  }
  assert.deepEqual(loose, [], 'see AGENTS.md: font sizes come from the --fs tokens');
  // On the page: the text drawn, including any a script sets.
  const page = await newPage(browser, report, t);
  await page.evaluate(() => lens.run({ do: 'set', overview: true }));
  const drawn = await page.evaluate(sizes => {
    const out = new Set(), walker = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT);
    for (let node = walker.nextNode(); node; node = walker.nextNode()) {
      const el = node.parentElement;
      if (!node.textContent.trim() || !el || el.closest('.markdown-body, script, style')) continue;
      const r = el.getBoundingClientRect();
      const size = parseFloat(getComputedStyle(el).fontSize);
      if (r.width && r.height && !sizes.includes(size)) out.add(`${el.outerHTML.slice(0, 70)}: ${size}px`);
    }
    return [...out];
  }, SIZES);
  assert.deepEqual(drawn, []);
});

test('a file\'s preview switches views in place, with the controls and type of the rest', { timeout: 30_000 }, async t => {
  if (unavailable) return t.skip(unavailable);
  const page = await newPage(browser, report, t);
  // In path order, other files follow these two: the last file can't keep its place as it gets shorter, with the page
  // at its end.
  await page.evaluate(() => lens.run({ do: 'set', group: 'none', sort: 'path' }));
  for (const [file, views] of [['config.json', ['Tree', 'Raw', 'Table']], ['data/state.msgpack', ['Tree', 'Hex', 'Table']]]) {
    const id = await page.evaluate(file => { const f = lens.files.find(f => f.path === file); lens.goFile(f); return f.i; }, file);
    const card = page.locator(`#file-${id}`);
    await card.locator('.formatted-diff').waitFor();
    for (const view of views) {
      const top = await card.evaluate(el => Math.round(el.getBoundingClientRect().top));
      await card.getByRole('button', { name: view, exact: true }).click();
      assert.equal(await card.evaluate(el => Math.round(el.getBoundingClientRect().top)), top, `${file}: ${view} keeps the file where it was`);
      const wrong = await card.locator('.formatted-diff').evaluate((panel, { sizes, unboxed }) => {
        const out = [];
        for (const el of panel.querySelectorAll('button')) {
          const height = Math.round(el.getBoundingClientRect().height);
          if (!el.matches(unboxed) && height !== 24) out.push(`${el.outerHTML.slice(0, 70)}: ${height}px`);
        }
        const walker = document.createTreeWalker(panel, NodeFilter.SHOW_TEXT);
        for (let node = walker.nextNode(); node; node = walker.nextNode()) {
          const size = parseFloat(getComputedStyle(node.parentElement).fontSize);
          if (node.textContent.trim() && !sizes.includes(size)) out.push(`${node.parentElement.outerHTML.slice(0, 70)}: ${size}px`);
        }
        return out;
      }, { sizes: SIZES, unboxed: UNBOXED });
      assert.deepEqual(wrong, [], `${file}, ${view}: see AGENTS.md, sizes come from the tokens`);
      if (view === 'Hex') assert.equal(await card.locator('.hx-fold').count(), 1, 'what didn\'t change is folded');
    }
  }
});

test('text colours are readable in both themes', async t => {
  const css = await readFile(path.join(root, 'assets', 'report.css'), 'utf8');
  const blocks = {
    light: css.match(/^:root \{([\s\S]*?)\n\}/m)[1],
    dark: css.match(/:root:not\(\[data-theme="light"\]\) \{([\s\S]*?)\n {2}\}/)[1],
    'dark, chosen': css.match(/:root\[data-theme="dark"\] \{([\s\S]*?)\n\}/)[1],
  };
  const luminance = hex => {
    const [r, g, b] = [1, 3, 5].map(i => parseInt(hex.slice(i, i + 2), 16) / 255)
      .map(c => c <= 0.03928 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4);
    return 0.2126 * r + 0.7152 * g + 0.0722 * b;
  };
  const contrast = (a, b) => { const [hi, lo] = [luminance(a), luminance(b)].sort((x, y) => y - x); return (hi + 0.05) / (lo + 0.05); };
  const low = [];
  for (const [theme, body] of Object.entries(blocks)) {
    const tokens = Object.fromEntries([...body.matchAll(/--([\w-]+):\s*(#[0-9a-f]{6});/gi)].map(m => [m[1], m[2]]));
    for (const text of ['fg', 'fg2', 'fg3', 'accent', 'ok', 'bad', 'warn', 'st-a', 'st-d', 'st-m', 'st-r']) {
      for (const surface of ['bg', 'bg2']) {
        if (!tokens[text] || !tokens[surface]) continue;
        const ratio = contrast(tokens[text], tokens[surface]);
        if (ratio < 4.5) low.push(`${theme}: --${text} on --${surface} is ${ratio.toFixed(2)}:1`);
      }
    }
  }
  assert.deepEqual(low, [], 'see AGENTS.md: text needs 4.5:1');
});

test('keyboard focus looks the same on every control', { timeout: 30_000 }, async t => {
  if (unavailable) return t.skip(unavailable);
  const page = await newPage(browser, report, t);
  const rings = new Map();
  for (let i = 0; i < 45; i++) {
    await page.keyboard.press('Tab');
    const [what, ring] = await page.evaluate(() => {
      const el = document.activeElement, r = el.getBoundingClientRect(), style = getComputedStyle(el);
      if (!r.width || el === document.body) return [null];
      const probe = document.body.appendChild(Object.assign(document.createElement('i'), { style: 'color: var(--accent)' }));
      const accent = getComputedStyle(probe).color;
      probe.remove();
      return [el.outerHTML.slice(0, 60), `${style.outlineStyle} ${style.outlineWidth} ${style.outlineColor === accent ? 'accent' : style.outlineColor}`];
    });
    if (what) rings.set(what, ring);
  }
  assert.ok(rings.size > 20, `focus reached ${rings.size} controls`);
  const odd = [...rings].filter(([, ring]) => ring !== 'solid 2px accent');
  assert.deepEqual(odd, [], 'see AGENTS.md: one focus ring');
});

test('the sidebar scrolls as one, and choices from a list are the page\'s own menus', { timeout: 30_000 }, async t => {
  if (unavailable) return t.skip(unavailable);
  const page = await newPage(browser, report, t);
  // Menus float over the page, so they don't count.
  const scrollers = await page.locator('#side *').evaluateAll(elements => elements
    .filter(el => !el.matches('[popover]') && /auto|scroll/.test(getComputedStyle(el).overflowY)).map(el => el.id || el.className));
  assert.deepEqual(scrollers, ['side-scroll']);
  assert.equal(await page.locator('select:visible').count(), 0, 'no native <select>');
  // The menu by keyboard: open, move to the next choice, choose it.
  const group = page.locator('#group-by button');
  assert.match(await group.textContent(), /Folders/);
  await group.focus();
  await page.keyboard.press('ArrowDown');
  await page.locator('#group-by [role="listbox"]:popover-open').waitFor();
  await page.keyboard.press('ArrowDown');
  await page.keyboard.press('Enter');
  assert.match(await group.textContent(), /Module/);
  assert.equal(await page.evaluate(() => lens.state().group ?? document.getElementById('group-by').value), 'module');
  assert.ok(await page.locator('#tree .tr.grp').count() > 0, 'the files are grouped by module');
  assert.equal(await page.evaluate(() => document.activeElement === document.querySelector('#group-by button')), true, 'focus goes back to the menu');
});

test('the overview shows only figures that say something', { timeout: 30_000 }, async t => {
  if (unavailable) return t.skip(unavailable);
  const page = await newPage(browser, report, t);
  await page.evaluate(() => lens.run({ do: 'set', overview: true }));
  const labels = await page.locator('.kpi .l').allTextContents();
  assert.ok(!labels.includes('AI scoring'), 'no AI scoring card without AI scores');
  assert.ok(!labels.some(label => /commit/.test(label)), 'no commits card without commits');
  assert.doesNotMatch(await page.locator('.ov-body').textContent(), /\b0 focus lines/);
});
