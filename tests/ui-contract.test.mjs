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
import { crowded, launchBrowser, newPage, NO_BROWSER, root, runLens, settled, testEnvironment } from './helpers.mjs';

const exec = promisify(execFile);
let browser, unavailable, folder, report;

before(async () => {
  browser = await launchBrowser();
  if (!browser) { unavailable = NO_BROWSER; return; }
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
  await settled(page);  // the cards below take their places in the next frame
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
  // What's typed in the search box can be read, beside the number of hits.
  const search = page.locator('#code-search'), hits = page.locator('#search-hits');
  await search.fill('export');
  await hits.filter({ hasText: /^\d+ hits$/ }).waitFor({ timeout: 2000 });
  await search.press('Enter');
  await hits.filter({ hasText: /^1\/\d+$/ }).waitFor({ timeout: 2000 });
  for (const width of [1440, 1300, 1200, 1120, 1040, 901, 860, 768, 620, 390, 320]) {
    await page.setViewportSize({ width, height: 900 });
    await settled(page);
    const left = await search.evaluate(el => {
      const pen = document.createElement('canvas').getContext('2d'), style = getComputedStyle(el);
      pen.font = `${style.fontSize} ${style.fontFamily}`;
      const inside = el.offsetWidth - parseFloat(style.paddingLeft) - parseFloat(style.paddingRight) - 16;
      return inside - pen.measureText('fetchDraft').width;
    });
    assert.ok(left >= 0, `a word fits the search box at ${width}px, ${left}px over`);
    assert.ok(await hits.evaluate(el => el.offsetWidth + 8 <= parseFloat(getComputedStyle(el.previousElementSibling).paddingRight)), 'and the hits beside it');
  }
  await search.fill('');
  await page.setViewportSize({ width: 1024, height: 900 });
  await oneRow();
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
  await page.evaluate(() => lens.run({ do: 'note', path: 'config.json', line: 1, text: 'Why `three`?' }));
  assert.deepEqual(await page.locator('.top-actions .count:visible').allInnerTexts(), ['1']);
  // The panels' buttons say which is open, and the notes and the threads have one place.
  const notes = page.locator('#notes-btn');
  await notes.click();
  assert.equal(await notes.getAttribute('aria-pressed'), 'true');
  assert.match(await notes.getAttribute('class'), /\bon\b/);
  assert.equal(await page.locator('#notes-list .tl-where').innerText(), 'Line 1');
  assert.equal(await page.locator('#notes-list .tx code').innerText(), 'three', 'code in a note looks like code');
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
  const silent = await page.locator('.icon-btn:not([title])').evaluateAll(all => all.map(el => el.id || el.outerHTML.slice(0, 90)));
  assert.deepEqual(silent, [], 'an icon alone needs its title');
  // A dialog covers the rest of the page, so the tooltip shows in it.
  await page.keyboard.press('?');
  await page.locator('#help-close').hover();
  await page.locator('#help #tip.hint').waitFor({ timeout: 1000 });
  await page.keyboard.press('Escape');
  await wrap.hover();
  await page.locator('body > #tip.hint').waitFor({ timeout: 1000 });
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
  const rings = new Map(), cut = [];
  for (let i = 0; i < 45; i++) {
    await page.keyboard.press('Tab');
    const [what, ring, over] = await page.evaluate(() => {
      const el = document.activeElement, r = el.getBoundingClientRect(), style = getComputedStyle(el);
      if (!r.width || el === document.body) return [null];
      // How far the ring reaches past what clips it: a pane that scrolls, a card with round corners.
      const reach = parseFloat(style.outlineWidth) + parseFloat(style.outlineOffset);
      let over = 0;
      for (let box = el.parentElement; box && box !== document.body; box = box.parentElement) {
        const clips = getComputedStyle(box), b = box.getBoundingClientRect(), left = b.left + box.clientLeft, top = b.top + box.clientTop;
        if (/auto|scroll|hidden|clip/.test(clips.overflow)) {
          over = Math.max(over, left - r.left + reach, r.right + reach - left - box.clientWidth, top - r.top + reach, r.bottom + reach - top - box.clientHeight);
        }
        if (clips.position === 'fixed') break;
      }
      const probe = document.body.appendChild(Object.assign(document.createElement('i'), { style: 'color: var(--accent)' }));
      const accent = getComputedStyle(probe).color;
      probe.remove();
      return [el.outerHTML.slice(0, 60), `${style.outlineStyle} ${style.outlineWidth} ${style.outlineColor === accent ? 'accent' : style.outlineColor}`, over];
    });
    if (what) rings.set(what, ring);
    if (over > 0.5) cut.push(`${what}: ${over.toFixed(1)}px`);
  }
  assert.ok(rings.size > 20, `focus reached ${rings.size} controls`);
  const odd = [...rings].filter(([, ring]) => ring !== 'solid 2px accent');
  assert.deepEqual(odd, [], 'see AGENTS.md: one focus ring');
  assert.deepEqual(cut, [], 'a ring is there whole; what reaches its pane\'s edge has it inside');
});

test('what stands between the lines starts where their code does', { timeout: 30_000 }, async t => {
  if (unavailable) return t.skip(unavailable);
  const page = await newPage(browser, report, t);
  await page.evaluate(() => {
    lens.run({ do: 'lens', name: 'Read first', lines: [{ path: 'src/app/deep/util.ts', line: 21, note: 'What it fetches' }] });
    lens.goFile(lens.files.find(f => f.path === 'src/app/deep/util.ts'));
  });
  for (const [view, nums] of [['unified', false], ['unified', true], ['split', false]]) {
    await page.evaluate(([view, nums]) => lens.run({ do: 'set', view, nums }), [view, nums]);
    const starts = await page.locator('.file.cur').evaluate(card => {
      const range = document.createRange(), left = el => {
        const walker = document.createTreeWalker(el, NodeFilter.SHOW_TEXT, node => node.textContent.trim() ? NodeFilter.FILTER_ACCEPT : NodeFilter.FILTER_SKIP);
        range.selectNodeContents(walker.nextNode());
        return Math.round(range.getBoundingClientRect().left);
      };
      return { code: left(card.querySelector('.cd')), hunk: left(card.querySelector('.hh')), mark: left(card.querySelector('.lnote')) };
    });
    assert.deepEqual(starts, { code: starts.code, hunk: starts.code, mark: starts.code }, `${view}${nums ? ' with scores' : ''}`);
  }
});

test('a phone shows the whole page, and nothing sticks out at its side', { timeout: 30_000 }, async t => {
  if (unavailable) return t.skip(unavailable);
  const page = await newPage(browser, report, t);
  // The top bar at its fullest: checks, permissions, messages that weren't seen and drafts.
  await page.evaluate(() => {
    for (const el of document.querySelectorAll('.top button')) el.hidden = false;
    for (const el of document.querySelectorAll('.top-actions .count')) el.textContent = '12';
    document.querySelector('#checks-btn').innerHTML ||= '<svg viewBox="0 0 16 16"></svg><span class="lbl">12 checks failed</span>';
  });
  for (const width of [390, 360, 320]) {
    await page.setViewportSize({ width, height: 844 });
    const rows = await page.evaluate(() => {
      const bar = document.querySelector('.top').getBoundingClientRect(), all = [...document.querySelectorAll('.top button, .top h1, .top-sub')].filter(el => el.offsetWidth > 1);
      const out = all.filter(el => { const r = el.getBoundingClientRect(); return r.top < bar.top || r.bottom > bar.bottom || r.left < 0 || r.right > innerWidth; });
      return { cut: out.map(el => el.id || el.className || el.tagName), rows: new Set(all.filter(el => el.matches('button')).map(el => Math.round(el.getBoundingClientRect().top))).size };
    });
    assert.deepEqual(rows, { cut: [], rows: 1 }, `the top bar at ${width}px`);
  }
  await page.setViewportSize({ width: 390, height: 844 });
  await show(page, 'docs/icon.svg');
  const out = await page.evaluate(() => {
    const wrong = [...document.querySelectorAll('.top *, #toolbar *, .fh *')].filter(el => {
      const r = el.getBoundingClientRect();
      return el.matches('button, input, label, a') && r.width > 1 && r.height > 1 && el.checkVisibility({ visibilityProperty: true }) && (r.left < 0 || r.right > innerWidth + 0.5);
    }).map(el => el.outerHTML.slice(0, 90));
    if (document.documentElement.scrollWidth > innerWidth) wrong.push(`the page is ${document.documentElement.scrollWidth}px wide`);
    return wrong;
  });
  assert.deepEqual(out, []);
});

test('nothing lies over anything else, sticks out of its row or is cut off, at any width', { timeout: 60_000 }, async t => {
  if (unavailable) return t.skip(unavailable);
  const page = await newPage(browser, report, t);
  await show(page, 'docs/icon.svg');
  await page.evaluate(() => lens.run({ do: 'lens', name: 'Read first, before the rest of it', lines: [{ path: 'docs/icon.svg', line: 1, note: 'The new colour' }] }));
  assert.deepEqual(await crowded(page, '.top, #toolbar, #side, .lens-bar, .file', [1440, 1024, 768, 390, 320]), []);
  await page.evaluate(() => lens.run({ do: 'set', overview: true }));
  assert.deepEqual(await crowded(page, '#overview'), []);
  for (const [key, id] of [['?', 'help'], ['Shift+V', 'map-dialog']]) {
    await page.keyboard.press(key);
    await page.locator(`#${id}`).waitFor();
    assert.deepEqual(await crowded(page, `#${id}`), []);
    await page.keyboard.press('Escape');
  }
});

test('no text is cut off by the box it stands in', { timeout: 30_000 }, async t => {
  if (unavailable) return t.skip(unavailable);
  const page = await newPage(browser, report, t);
  // The foot of a g or a y, in a line as low as its box.
  const cut = () => page.evaluate(() => {
    const out = new Set(), walker = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT), range = document.createRange();
    for (let node = walker.nextNode(); node; node = walker.nextNode()) {
      const el = node.parentElement;
      if (!node.textContent.trim() || !el.checkVisibility()) continue;
      let box = el;
      while (box && !/hidden|clip/.test(getComputedStyle(box).overflowY)) box = box.parentElement;
      // A label for screen readers alone is a box of one pixel.
      if (!box || box.clientHeight > 40 || box.clientWidth < 2) continue;
      range.selectNodeContents(node);
      const line = range.getClientRects()[0], edge = box.getBoundingClientRect();
      const over = line && Math.max(edge.top - line.top, line.bottom - edge.bottom);
      if (over > 0.6) out.add(`${box.outerHTML.slice(0, 80)}: ${over.toFixed(1)}px`);
    }
    return [...out];
  });
  assert.deepEqual(await cut(), []);
  await page.locator('#facets-box summary').click();
  assert.deepEqual(await cut(), [], 'in the filters');
  await page.evaluate(() => lens.run({ do: 'set', overview: true }));
  assert.deepEqual(await cut(), [], 'in the overview');
});

test('a dialog takes the keyboard, and its title stays while the rest scrolls', { timeout: 30_000 }, async t => {
  if (unavailable) return t.skip(unavailable);
  const page = await newPage(browser, report, t);
  await page.setViewportSize({ width: 1024, height: 380 });
  for (const [key, id] of [['?', 'help'], ['Shift+V', 'map-dialog']]) {
    await page.keyboard.press(key);
    const dialog = page.locator(`#${id}`), title = dialog.locator('h2').first();
    await dialog.waitFor();
    await dialog.evaluate(el => Promise.all(el.getAnimations().map(a => a.finished)));
    assert.equal(await page.evaluate(id => document.getElementById(id).contains(document.activeElement), id), true, `${id}: the keyboard is in it`);
    const place = await title.evaluate(el => [el.getBoundingClientRect().top, el.closest('dialog').scrollTop]);
    await dialog.evaluate(el => { for (const box of [el, ...el.querySelectorAll('*')]) box.scrollTop = 200; });
    assert.deepEqual(await title.evaluate(el => [el.getBoundingClientRect().top, el.closest('dialog').scrollTop]), place, `${id}: its title stays`);
    await page.keyboard.press('Escape');
    assert.equal(await dialog.isVisible(), false);
  }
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
