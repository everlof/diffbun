import assert from 'node:assert/strict';
import { after, before, describe, test } from 'node:test';
import { mkdtemp, mkdir, readFile, realpath, rm, writeFile } from 'node:fs/promises';
import os from 'node:os';
import path from 'node:path';
import { pathToFileURL } from 'node:url';
import { makeRepo } from '../bench/synth.mjs';
import {
  assertCardGeometry, importsRepo, launchBrowser, newPage, NO_BROWSER, requireBinary, runLens, sessionFiles, settled, startServer, testEnvironment, waitFor,
} from './helpers.mjs';

describe('review-lens browser', { concurrency: false }, () => {
  let browser;
  let unavailable;
  let folder;
  let repo;
  let report;
  let legacyReport;
  let contents;

  before(async () => {
    browser = await launchBrowser();
    if (!browser) { unavailable = NO_BROWSER; return; }
    await requireBinary();
    folder = await mkdtemp(path.join(os.tmpdir(), 'review-lens-browser-'));
    repo = await makeRepo('M', folder);
    const output = path.join(folder, 'page.html'), dataPath = path.join(folder, 'data.json');
    await runLens(['--repo', repo, 'main...feature', '--no-gh', '--no-open', '--top', '0', '-o', output, '--json', dataPath],
      { env: testEnvironment(path.join(folder, 'report-cache')) });
    report = pathToFileURL(output).href;
    const data = JSON.parse(await readFile(dataPath, 'utf8'));
    contents = data.contents;
    const legacy = path.join(folder, 'legacy.html');
    const json = JSON.stringify(data).replaceAll('</', '<\\/').replaceAll('<!--', '\\u003c!--');
    const html = (await readFile(output, 'utf8'))
      .replace(/<script id="contents"[^>]*>[\s\S]*?<\/script>\s*/, '')
      .replace(/<script id="data"[^>]*>[\s\S]*?<\/script>/, () => '<script id="data" type="application/json">' + json + '</script>');
    await writeFile(legacy, html);
    legacyReport = pathToFileURL(legacy).href;
  }, { timeout: 120_000 });

  after(async () => {
    await browser?.close();
    if (folder) await rm(folder, { recursive: true, force: true });
  });

  function browserTest(name, scenario) {
    test(name, { timeout: 30_000 }, async t => {
      if (unavailable) return t.skip(unavailable);
      const page = await newPage(browser, report, t);
      await scenario(page);
    });
  }

  browserTest('jumping and tree navigation keep only a window mounted', async page => {
    const count = await page.evaluate(() => lens.shown.length);
    assert.ok(count >= 100, 'the fixture exercises a substantial file list');
    for (const index of [count - 1, Math.floor(count / 2), 0]) {
      const id = await page.evaluate(index => {
        const file = lens.shown[index];
        lens.goFile(file);
        return file.i;
      }, index);
      await assertCardGeometry(page);
      assert.ok(await page.locator(`#file-${id} .fh`).isVisible());
      assert.ok(await page.locator(`#tree .leaf[data-i='${id}']`).isVisible());
      assert.ok(await page.locator('#tree .tr').count() < 100, 'the tree is also virtualized');
    }
    await page.locator('#side-scroll').evaluate(element => { element.scrollTop = element.scrollHeight; });
    await settled(page);
    const leaf = page.locator('#tree .leaf').last();
    const id = await leaf.getAttribute('data-i');
    await leaf.click();
    await assertCardGeometry(page);
    assert.ok(await page.locator(`#file-${id} .fh`).isVisible());
  });

  browserTest('the Filters box and the progress stay at the top of the sidebar while its list scrolls', async page => {
    const scroller = page.locator('#side-scroll');
    // What shows at the middle of an element: the element, or what covers it.
    const onTop = selector => page.locator(selector).first().evaluate(element => {
      const box = element.getBoundingClientRect();
      return element.contains(document.elementFromPoint(box.x + box.width / 2, box.y + box.height / 2));
    });
    await scroller.evaluate(element => { element.scrollTop = element.scrollHeight; });
    await settled(page);
    const pane = await scroller.boundingBox(), pinned = await page.locator('.side-filters').boundingBox();
    assert.ok(Math.abs(pinned.y - pane.y) < 1, 'the box is at the top of the sidebar');
    assert.ok(await onTop('#facets-box summary'), 'the Filters header shows over the list');
    assert.ok(await onTop('#progress'), 'the progress shows over the list');
    // A file gone to from below shows under them, not behind them.
    const id = await page.evaluate(() => {
      const file = lens.shown[Math.floor(lens.shown.length / 2)];
      lens.goFile(file);
      return file.i;
    });
    await settled(page);
    const row = await page.locator(`#tree .leaf[data-i='${id}']`).boundingBox();
    assert.ok(row.y >= pinned.y + pinned.height - 1, 'the current file is below the box');
    assert.ok(await onTop(`#tree .leaf[data-i='${id}']`));
    // Opened, the box can be taller than the pane, so it goes back to the top of the list and scrolls with it.
    await page.locator('#facets-box summary').click();
    await settled(page);
    assert.equal(await scroller.evaluate(element => element.scrollTop), 0);
    assert.ok(await onTop('#facets .facet'), 'the opened box shows');
    await scroller.evaluate(element => { element.scrollTop = element.scrollHeight; });
    await settled(page);
    const summary = await page.locator('#facets-box summary').boundingBox();
    assert.ok(summary.y + summary.height <= pane.y, 'the open box scrolls away with the list');
  });

  browserTest('sorting, filtering, folding and wrapping preserve card geometry', async page => {
    const id = await page.evaluate(() => {
      const file = lens.shown[Math.floor(lens.shown.length / 2)];
      lens.goFile(file);
      return file.i;
    });
    await settled(page);
    const before = await page.locator(`#file-${id}`).boundingBox();
    await page.evaluate(() => lens.run({ do: 'set', sort: 'risk' }));
    await settled(page);
    const after = await page.locator(`#file-${id}`).boundingBox();
    assert.ok(before && after && Math.abs(after.y - before.y) <= 1, 'sorting keeps the current file anchored');
    for (const settings of [
      { group: 'module', sort: 'risk' }, { group: 'commit' }, { view: 'split', wrap: true },
      { fold: true }, { fold: false, view: 'unified' },
    ]) {
      await page.evaluate(settings => lens.run({ do: 'set', ...settings }), settings);
      await page.evaluate(() => lens.goFile(lens.shown[Math.floor(lens.shown.length / 2)]));
      await assertCardGeometry(page);
    }
    await page.keyboard.press('O');
    await settled(page);
    assert.equal(await page.locator('#files > .file:not(.collapsed)').count(), 0);
    await page.keyboard.press('O');
    await assertCardGeometry(page);
    await page.evaluate(() => lens.run({ do: 'filter', path: 'no-such-file-xyz' }));
    await settled(page);
    assert.ok(await page.locator('#empty').isVisible());
    assert.equal(await page.locator('#files > .file').count(), 0);
    await page.evaluate(() => lens.run({ do: 'filter', path: '' }));
    await page.evaluate(() => lens.goFile(lens.shown[0]));
    await assertCardGeometry(page);
  });

  browserTest('note drafts and selected text survive distant navigation', async page => {
    const first = await page.evaluate(() => {
      const file = lens.shown.find(file => file.changed.length && !file.big);
      lens.goFile(file);
      return file.i;
    });
    await settled(page);
    await page.locator(`#file-${first} .ln[data-nk]`).first().click();
    const editor = page.locator(`#file-${first} textarea`);
    await editor.fill('Keep this unfinished review note');
    await page.evaluate(() => lens.goFile(lens.shown.at(-1)));
    await settled(page);
    assert.equal(await editor.inputValue(), 'Keep this unfinished review note');
    await page.evaluate(id => lens.goFile(lens.files[id]), first);
    await settled(page);
    await page.locator(`#file-${first} [data-cmp='note']`).click();
    assert.match(await page.locator(`#file-${first}`).innerText(), /Keep this unfinished review note/);
    let selected = page.locator(`#file-${first} .code`).first();
    if (!await selected.count()) selected = page.locator(`#file-${first} .r`).first();
    await selected.evaluate(element => {
      const range = document.createRange();
      range.selectNodeContents(element);
      getSelection().removeAllRanges();
      getSelection().addRange(range);
    });
    const text = await page.evaluate(() => getSelection().toString());
    assert.ok(text, 'the selection includes actual diff text');
    await page.evaluate(() => lens.goFile(lens.shown.at(-1)));
    await settled(page);
    assert.equal(await page.evaluate(() => getSelection().toString()), text);
  });

  browserTest('a long hunk keeps its width, line jumps and search results while scrolling', async page => {
    const patch = path.join(folder, 'table.patch'), output = path.join(folder, 'table.html');
    const lines = Array.from({length:1000}, (_,i) => '+value_' + (i+1));
    lines[500] += '\t' + 'x'.repeat(300);
    lines[800] += ' · wide';
    await writeFile(patch, 'diff --git a/table.txt b/table.txt\nnew file mode 100644\n--- /dev/null\n+++ b/table.txt\n@@ -0,0 +1,1000 @@\n' +
      lines.join('\n') + '\n');
    await runLens(['--repo', repo, patch, '--no-gh', '--no-open', '--top', '0', '-o', output],
      {env:testEnvironment(path.join(folder, 'table-cache'))});
    await page.goto(pathToFileURL(output).href);
    await page.evaluate(() => lens.run({do:'set', wrap:false, view:'unified'}));
    await settled(page);
    const rows = page.locator('#files .fi');
    const size = () => rows.evaluate(el => [el.scrollWidth, el.scrollHeight]);
    assert.ok(await rows.locator('.row-block').count() > 10);
    assert.equal(await rows.locator('.cd').count(),1000);
    const start = await size();
    assert.ok(start[0] > page.viewportSize().width);
    for (const line of [501, 950, 20]) {
      await page.evaluate(line => lens.run({do:'goto', path:'table.txt', side:'new', line}), line);
      await settled(page);
      assert.deepEqual(await size(), start);
      assert.ok(await rows.locator(`.r[data-k="0:${line-1}"]`).evaluate(el => {
        const box = el.getBoundingClientRect();
        return box.top >= 0 && box.bottom <= innerHeight;
      }));
    }
    await page.evaluate(() => lens.run({do:'search', query:'value_950'}));
    await settled(page);
    assert.match(await page.locator('#search-hits').innerText(), /^1\b/);
    await page.evaluate(() => lens.run({do:'set', wrap:true}));
    await settled(page);
    assert.ok((await size())[1] > start[1]);
    await assertCardGeometry(page);
  });

  browserTest('direct line navigation remains visible after a mobile resize', async page => {
    const target = await page.evaluate(() => {
      const file = lens.shown.filter(file => file.changed.length && !file.big).at(-1);
      const line = file.changed.at(-1);
      return { path: file.path, line: line.t === 2 ? line.o : line.n, side: line.t === 2 ? 'old' : 'new',
        i: file.i, hi: line.hi, li: line.li };
    });
    await page.evaluate(target => lens.run({ do: 'goto', ...target }), target);
    await assertCardGeometry(page);
    const cursor = page.locator(`#file-${target.i} .im[data-k='${target.hi}:${target.li}']`);
    assert.ok(await cursor.isVisible());
    await page.setViewportSize({ width: 390, height: 844 });
    await page.evaluate(() => lens.run({ do: 'set', theme: 'dark', wrap: true }));
    // The width-change handler settles after its resize debounce and observer pass.
    await page.waitForTimeout(160);
    await assertCardGeometry(page);
    assert.equal(await page.locator(`#file-${target.i}`).count(), 1);
    const card = await page.locator(`#file-${target.i}`).boundingBox();
    assert.ok(card && card.y < 844 && card.y + card.height > 55, 'the reading position remains onscreen');
    await page.evaluate(target => lens.run({ do: 'goto', ...target }), target);
    await settled(page);
    const box = await cursor.boundingBox();
    assert.ok(box && box.y >= 0 && box.y < 844, 'the requested line is visible');
  });

  browserTest('full-file contents load on demand, expand correctly and remain writable', async page => {
    const target = await page.evaluate(() => {
      const file = lens.files.find(file => Object.getOwnPropertyDescriptor(file, 'content')?.get &&
        !file.big && file.hunks[0]?.ns > 1);
      if (!file) return null;
      lens.goFile(file);
      return { i: file.i, loaded: !Object.getOwnPropertyDescriptor(file, 'content').get };
    });
    assert.ok(target, 'some full files remain deferred until navigation');
    assert.equal(target.loaded, true);
    await page.locator('#file-' + target.i + ' [data-x]').first().click();
    await assertCardGeometry(page);
    const expanded = await page.locator('#file-' + target.i + ' .r.x').first().evaluate(row => ({
      number: Number(row.querySelector('.ln.n').textContent), text: row.querySelector('.cd').textContent,
    }));
    assert.equal(expanded.text, contents[target.i].split('\n')[expanded.number - 1].replace(/\r$/, ''));

    const result = await page.evaluate(expected => {
      const deferred = lens.files.filter(file => Object.getOwnPropertyDescriptor(file, 'content')?.get);
      const file = deferred[0];
      file.content = 'Replacement with "quotes", </script> and 💥\n';
      const writable = file.content === 'Replacement with "quotes", </script> and 💥\n';
      file.content = expected[file.i];
      const roundTrip = lens.files.every(file => file.content === (expected[file.i] ?? null));
      return { deferred: deferred.length, writable, roundTrip,
        remaining: lens.files.filter(file => Object.getOwnPropertyDescriptor(file, 'content')?.get).length };
    }, contents);
    assert.ok(result.deferred > 0);
    assert.equal(result.writable, true);
    assert.equal(result.roundTrip, true, 'all content strings match the unchanged JSON report format');
    assert.equal(result.remaining, 0);
  });

  browserTest('legacy embedded contents still support file navigation', async page => {
    await page.goto(legacyReport);
    const matches = await page.evaluate(expected => lens.files.every(file => file.content === (expected[file.i] ?? null)), contents);
    assert.equal(matches, true);
    await page.evaluate(() => lens.goFile(lens.shown.at(-1)));
    await assertCardGeometry(page);
  });

  browserTest('facet counts stay current after filtering, scores, marks and viewed changes', async page => {
    await page.locator('#facets-box').evaluate(element => { element.open = true; });
    await settled(page);
    const targets = await page.evaluate(() => lens.files.filter(file => file.changed.length).slice(0, 3).map(file => {
      const line = file.changed[0];
      return { path: file.path, line: line.t === 2 ? line.o : line.n, side: line.t === 2 ? 'old' : 'new' };
    }));
    const check = async label => {
      await settled(page);
      const before = await page.locator('#facets').innerHTML();
      await page.evaluate(() => lens.refresh('filters'));
      assert.equal(await page.locator('#facets').innerHTML(), before, label + ' matches a full recount');
    };
    const commands = [
      { do: 'viewed', path: targets[0].path }, { do: 'set', group: 'module', sort: 'risk' },
      { do: 'viewed', path: targets[0].path, on: false }, { do: 'filter', path: '*.kt' },
      { do: 'set', sort: 'path' }, { do: 'filter', clear: true, inc: { commit: ['0'] } },
      { do: 'filter', clear: true, exc: { kind: ['test'] } }, { do: 'search', query: 'return' },
      { do: 'set', threshold: 70, onlyFocus: true }, { do: 'search', query: '' },
      { do: 'filter', clear: true }, { do: 'set', onlyFocus: false },
      { do: 'lens', name: 'Files', files: targets.map(target => target.path), only: true },
      { do: 'lens', name: 'Line', lines: [targets[1]], only: true },
    ];
    for (const command of commands) {
      const result = await page.evaluate(command => lens.run(command), command);
      assert.equal(result.ok, true, result.error);
      await check(JSON.stringify(command));
    }
    // The checkbox mutates the same lens object: turning exclusivity off must restore the full facet universe.
    await page.locator('#lens-bar [data-lens="only"]').uncheck();
    await check('turning off only these');
    await page.locator('#lens-bar [data-lens="only"]').check();
    await check('turning on only these');
    await page.evaluate(target => {
      const file = lens.findFile(target.path), line = file.changed[0];
      lens.lens.keys.clear();
      lens.lens.keys.set(file.i, new Map([[line.hi + ':' + line.li, '']]));
      lens.refresh('filters');
    }, targets[2]);
    await check('scripted lens keys');
    await page.evaluate(() => lens.run({ do: 'clearLens' }));
    await check('cleared marks');
    await page.evaluate(() => { lens.S.source = 'ai'; lens.refresh('scores'); });
    await check('changed score source');
    await page.evaluate(() => lens.run({ do: 'set', source: 'heur' }));
    await page.locator('#facets-box').evaluate(element => { element.open = false; });
    await page.evaluate(() => {
      lens.F.path = '*.swift';
      lens.refresh('filters');
      return lens.run({ do: 'set', group: 'tree' });
    });
    await page.locator('#facets-box').evaluate(element => { element.open = true; });
    await check('reopening after a script filter and regrouping');
  });

  browserTest('batch viewed commands preserve filtering, collapse state and saved progress', async page => {
    await page.locator('#facets-box').evaluate(element => { element.open = true; });
    const count = await page.evaluate(() => lens.shown.length);
    const command = async value => {
      const result = await page.evaluate(value => lens.run(value), value);
      assert.equal(result.ok, true, result.error);
      await settled(page);
    };
    await command({ do: 'viewed', paths: 'all' });
    assert.equal(await page.evaluate(async () => (await lens.run({ do: 'files', all: true })).files.filter(file => file.viewed === 'done').length), count);
    assert.equal(await page.locator('#facets [data-facet="rev"][data-v="done"] .n').textContent(), String(count));
    assert.equal(await page.locator('#files > .file:not(.collapsed)').count(), 0);
    await assertCardGeometry(page);
    await page.reload();
    assert.equal(await page.evaluate(async () => (await lens.run({ do: 'files', all: true })).files.filter(file => file.viewed === 'done').length), count);
    await command({ do: 'set', overview: false });
    await command({ do: 'viewed', paths: 'all', on: false });
    await assertCardGeometry(page);
    assert.equal(await page.locator('#files > .file.collapsed').count(), 0);

    await command({ do: 'filter', path: '*.kt' });
    const paths = await page.evaluate(() => lens.shown.map(file => file.path));
    assert.ok(paths.length > 1 && paths.length < count);
    await command({ do: 'set', hideViewed: true });
    await command({ do: 'viewed', paths: 'all' });
    assert.equal(await page.evaluate(() => lens.shown.length), 0);
    assert.ok(await page.locator('#empty').isVisible());
    await command({ do: 'set', hideViewed: false });
    await command({ do: 'filter', clear: true, inc: { rev: ['done'] } });
    assert.deepEqual(await page.evaluate(() => lens.shown.map(file => file.path).sort()), paths.sort());
    await command({ do: 'viewed', paths: 'all', on: false });
    assert.equal(await page.evaluate(() => lens.shown.length), 0);
    await command({ do: 'filter', clear: true });
    assert.equal(await page.evaluate(() => lens.shown.length), count);
    assert.equal(await page.evaluate(async () => (await lens.run({ do: 'files', all: true })).files.some(file => file.viewed === 'done')), false);
    await assertCardGeometry(page);
  });

  browserTest('overview, focus navigation and search stay current through repeated changes', async page => {
    await page.evaluate(() => lens.run({ do: 'set', overview: true }));
    const changes = [
      { do: 'set', threshold: 70 }, { do: 'set', group: 'module', sort: 'risk' },
      { do: 'filter', path: '*.kt' }, { do: 'filter', clear: true },
      { do: 'search', query: 'return' }, { do: 'set', sort: 'path' },
      { do: 'search', query: '' },
      { do: 'js', code: 'lens.S.source = "ai"; lens.refresh("scores");' },
      { do: 'set', source: 'heur', threshold: 30 }, { do: 'set', threshold: 100 },
    ];
    for (const command of changes) {
      const result = await page.evaluate(command => lens.run(command), command);
      assert.equal(result.ok, true, result.error);
      const values = await page.evaluate(() => {
        const bins = Array(10).fill(0), hunks = [], state = lens.state();
        let stops = 0, hits = 0;
        const shown = new Set(lens.shown);
        for (const file of lens.files.filter(file => shown.has(file))) for (const hunk of file.hunks) {
          let top = null, count = 0, last = -10;
          for (const line of hunk.lines) {
            if (state.filters.search) hits += (line.x.toLowerCase().match(/return/g) || []).length;
            if (!line.t || line.s == null) continue;
            bins[Math.min(9, Math.floor(line.s / 10))]++;
            if (!top || line.s > top.s) top = line;
            if (line.s < lens.S.threshold) continue;
            count++;
            if (line.li - last > 3) stops++;
            last = line.li;
          }
          if (count) hunks.push({ file, top, count });
        }
        hunks.sort((a, b) => b.top.s - a.top.s || b.count - a.count);
        const hot = [...document.querySelectorAll('#overview .card')].find(card => card.querySelector('h3')?.textContent.startsWith('Hottest changes'));
        return {
          expectedBins: bins,
          actualBins: [...document.querySelectorAll('.hist .b')].map(bar => Number(bar.dataset.tip.match(/^[\d,]+/)[0].replaceAll(',', ''))),
          expectedHot: hunks.slice(0, 8).map(({ file, top }) => [file.i, top.hi, top.li].join(':')),
          actualHot: hot ? [...hot.querySelectorAll('[data-line]')].map(row => row.dataset.line) : [],
          expectedStops: stops, actualStops: state.stops,
          expectedHits: hits, actualHits: Number(document.querySelector('#search-hits').textContent.match(/^[\d,]+/)?.[0].replaceAll(',', '') || 0),
        };
      });
      assert.deepEqual(values.actualBins, values.expectedBins, 'histogram follows scores and filters');
      assert.deepEqual(values.actualHot, values.expectedHot, 'hottest hunks follow scores and filters');
      assert.equal(values.actualStops, values.expectedStops, 'focus navigation follows scores and filters');
      assert.equal(values.actualHits, values.expectedHits, 'search navigation follows file ordering and filters');
    }
  });

  browserTest('batch line marks preserve old/new sides, ranges and focus navigation', async page => {
    const result = await page.evaluate(async () => {
      const files = lens.files.filter(file => file.changed.length > 10).slice(0, 3);
      const lines = files.flatMap(file => file.changed.slice(0, 30).map(line => ({ path: file.path,
        line: line.t === 2 ? line.o : line.n, side: line.t === 2 ? 'old' : 'new' })));
      const file = files[0], row = file.changed.find(line => line.t === 1);
      lines.push({ path: file.path, line: row.n, to: row.n + 4, note: 'Range note' });
      const expected = new Set();
      for (const spec of lines) for (const hunk of lens.findFile(spec.path).hunks) for (const line of hunk.lines) {
        const n = spec.side === 'old' ? line.t !== 1 && line.o : line.t !== 2 && line.n;
        if (n && n >= spec.line && n <= (spec.to || spec.line)) expected.add([lens.findFile(spec.path).i, line.hi, line.li].join(':'));
      }
      const reply = await lens.run({ do: 'lens', name: 'Indexed marks', lines });
      const actual = [...lens.lens.keys].flatMap(([i, keys]) => [...keys.keys()].map(key => i + ':' + key));
      let stops = 0;
      for (const file of lens.shown) for (const hunk of file.hunks) {
        let last = -10;
        for (const line of hunk.lines) if (expected.has([file.i, line.hi, line.li].join(':'))) {
          if (line.li - last > 3) stops++;
          last = line.li;
        }
      }
      const actualStops = lens.state().stops;
      await lens.run({ do: 'clearLens' });
      return { reply, actual: actual.sort(), expected: [...expected].sort(), stops, actualStops, cleared: lens.state().lens };
    });
    assert.equal(result.reply.ok, true);
    assert.deepEqual(result.actual, result.expected);
    assert.equal(result.actualStops, result.stops);
    assert.equal(result.cleared, null);
  });

  test('hiding imports folds them in each language and leaves out hunks of nothing else', { timeout: 40_000 }, async t => {
    if (unavailable) return t.skip(unavailable);
    const repo = await importsRepo(path.join(folder, 'imports-repo'));
    const output = path.join(folder, 'imports.html');
    await runLens(['--repo', repo, 'main...feature', '--no-gh', '--no-open', '--top', '0', '-o', output],
      { env: testEnvironment(path.join(folder, 'imports-cache')) });
    const page = await newPage(browser, pathToFileURL(output).href, t);
    await page.setViewportSize({ width: 1440, height: 4000 });
    // Tall enough for every card; the resize handler mounts them after its debounce.
    await page.waitForTimeout(160);
    await settled(page);
    const shown = () => page.evaluate(() => Object.fromEntries([...document.querySelectorAll('#files > .file')].map(card => [
      card.dataset.path || card.querySelector('.fh').textContent,
      { rows: [...card.querySelectorAll('.r .cd, .r2 .cd')].map(x => x.textContent),
        folds: [...card.querySelectorAll('.fold')].map(x => x.textContent) },
    ])));
    const text = cards => Object.values(cards).flatMap(c => c.rows).join('\n');
    const imports = ['import android.os.Bundle', 'requireNonNull;', '@testable import App', '"strings"', '  b,',
      'collections::HashMap', 'PurePath', 'require("fs")', 'from pathlib', 'import Ecto.Query', '    Accounts',
      '[clojure.set :as set]))', 'import qualified Data.Map', '    nubBy,', '    median', '"kt_jvm_library",',
      'import { x } from "./x.mjs"'];
    const code = ['if (id.isEmpty())', 'requireNonNull(2)', 'Text("b")', 'a() + b() + c()', 'Path(os.getcwd())', 'fn run() -> i32',
      'def run, do: 2', '(defn run [] 2)', 'main = print 2', 'run() = 2', 'kt_jvm_library(name = "app2")', 'export const y = 2'];

    const before = text(await shown());
    for (const line of [...imports.filter(x => x !== '"strings"'), ...code]) assert.ok(before.includes(line), line);
    await page.keyboard.press('i');
    await settled(page);
    const hidden = await shown();
    for (const line of imports) assert.ok(!text(hidden).includes(line), `${line} is still shown`);
    for (const line of code) assert.ok(text(hidden).includes(line), `${line} is hidden`);
    const folds = Object.values(hidden).flatMap(c => c.folds);
    assert.equal(folds.filter(x => x.includes('Only imports changed')).length, 2, 'Other.kt and main.go change only imports');
    assert.ok(folds.some(x => x.includes('7 import lines')), 'the TypeScript imports, wrapped ones too, fold as one run');
    assert.equal(await page.evaluate(() => lens.S.hideImports), true);

    await page.locator('.fold', { hasText: '7 import lines' }).click();
    await settled(page);
    assert.ok(text(await shown()).includes('  b,'), 'a folded run opens');
    await page.evaluate(() => lens.run({ do: 'set', hideImports: false }));
    await settled(page);
    assert.ok(text(await shown()).includes('import android.os.Bundle'));
  });

  browserTest('a saved page has a chat that says how to serve it for an agent', async page => {
    assert.equal(await page.locator('#chat').isHidden(), true, 'the chat starts closed on a saved page');
    await page.keyboard.press('c');
    await page.locator('#chat-connect').waitFor();
    assert.equal(await page.textContent('#chat-status'), 'Not connected');
    assert.equal(await page.locator('#chat-form').isHidden(), true);
    const prompt = await page.textContent('#chat-connect-prompt');
    assert.ok(prompt.includes(`\`review-lens main...feature --repo ${await realpath(repo)} --no-gh --serve --open\``), prompt);
  });

  browserTest('X shows every file again, and ? lists the keys by what they are for', async page => {
    const total = await page.evaluate(() => lens.files.length);
    await page.evaluate(async () => {
      await lens.run({ do: 'filter', clear: true, exc: { kind: ['test'] }, path: '*.kt' });
      await lens.run({ do: 'search', query: 'return' });
    });
    await settled(page);
    const narrowed = await page.evaluate(() => lens.shown.length);
    assert.ok(narrowed < total, `the filters and the search narrow the list (${narrowed} of ${total})`);
    await page.keyboard.press('Shift+X');
    await settled(page);
    assert.equal(await page.evaluate(() => lens.shown.length), total, 'every file shows again');
    const filters = await page.evaluate(() => lens.state().filters);
    assert.deepEqual(filters.described, []);
    assert.equal(filters.search, null);
    assert.equal(await page.inputValue('#code-search'), '');
    await page.keyboard.press('?');
    const help = await page.locator('#help-grid').innerText();
    assert.match(help, /Move[\s\S]*Filter and search[\s\S]*Clear all filters and the search[\s\S]*View[\s\S]*Review/);
    assert.doesNotMatch(help, /Score source/, 'without AI scores there is no score source to switch');
    // While it's open the page behind it hears no keys, and ? closes it as well.
    const files = await page.evaluate(() => lens.state().files);
    await page.keyboard.press('r');
    assert.deepEqual(await page.evaluate(() => lens.state().files), files);
    await page.keyboard.press('?');
    assert.equal(await page.locator('#help').isVisible(), false);
  });

  browserTest('an address with a % that stands for itself opens the page as any other', async page => {
    await page.goto('about:blank');
    await page.goto(`${report}#file=100%.kt`);
    await page.waitForFunction(() => typeof lens !== 'undefined' && lens.shown.length && !document.querySelector('#chat-btn').hidden);
  });

  test('the served page and agent commands exchange messages and page changes', { timeout: 40_000 }, async t => {
    if (unavailable) return t.skip(unavailable);
    const servedFolder = path.join(folder, 'served');
    await mkdir(servedFolder);
    const server = await startServer(repo, servedFolder);
    t.after(() => server.stop());
    const page = await newPage(browser, server.url, t);
    await page.evaluate(() => lens.run({ do: 'set', overview: false, chat: true }));
    const command = ['--session', server.sessionPath];
    await waitFor(async () => {
      const status = JSON.parse(await runLens([...command, 'status'], { env: server.env, timeout: 5_000 }));
      return status.pages > 0;
    }, { message: 'the browser did not connect to the event stream' });
    const port = new URL(server.url).port;
    await page.locator('#chat-connect').waitFor();
    assert.ok((await page.textContent('#chat-connect-prompt')).includes(`review-lens wait --session ${port}`));
    // Waiting by the port alone, the agent joins, and the page stops offering the prompt. It times out with
    // nothing heard, which runLens reports as a failure.
    const listening = runLens(['--session', port, 'wait', '--timeout', '1'], { env: server.env, timeout: 5_000 }).catch(() => {});
    await page.locator('#chat-connect').waitFor({ state: 'hidden' });
    await listening;

    await runLens([...command, 'say', 'Agent bridge smoke test'], { env: server.env, timeout: 5_000 });
    await page.getByText('Agent bridge smoke test', { exact: true }).waitFor();
    const result = JSON.parse(await runLens([
      ...command, 'do', JSON.stringify({ do: 'set', view: 'split', theme: 'dark' }),
    ], { env: server.env, timeout: 10_000 }));
    assert.equal(result.ok, true);
    assert.equal(await page.evaluate(() => lens.S.view), 'split');
    assert.equal(await page.evaluate(() => lens.S.theme), 'dark');

    // Undo takes back what an action changed, in any order, and leaves what the reader changed since.
    const act = cmd => runLens([...command, 'do', JSON.stringify(cmd)], { env: server.env, timeout: 10_000 });
    const undo = page.locator('#chat-log [data-undo]'), now = () => page.evaluate(() => [lens.S.view, lens.S.theme, lens.S.threshold, lens.S.wrap]);
    const [, , threshold, wrap] = await now();
    await act({ do: 'set', theme: 'light', threshold: 70 });
    await act({ do: 'note', path: await page.evaluate(() => lens.files[0].path), line: 1, text: 'By the agent' });
    await waitFor(async () => /wrote a note/.test(await page.locator('#chat-log').innerText()), { message: 'the note was not said' });
    assert.equal(await undo.count(), 2, 'a note is not taken back');
    await page.evaluate(wrap => lens.run({ do: 'set', wrap }), !wrap);
    await undo.first().click();
    assert.deepEqual(await now(), ['unified', 'light', 70, !wrap]);
    await undo.first().click();
    assert.deepEqual(await now(), ['unified', 'auto', threshold, !wrap]);

    await page.locator('#chat-input').fill('Can you see this?');
    const sent = page.waitForResponse(response => response.url().endsWith('/api/chat'));
    await page.locator('#chat-input').press('Enter');
    assert.equal((await sent).status(), 200);
    const heard = JSON.parse(await runLens([...command, 'wait', '--timeout', '2', '--json'],
      { env: server.env, timeout: 5_000 }));
    assert.equal(heard.messages[0].text, 'Can you see this?');
    await assertCardGeometry(page);

    await runLens([...command, 'stop'], { env: server.env, timeout: 5_000 });
    await server.done;
    assert.deepEqual(await sessionFiles(server.cache), [], 'shutdown removes the session file');
  });
});
