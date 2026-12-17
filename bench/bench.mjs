#!/usr/bin/env node
// Build and browser benchmarks for review-lens. No API calls are made.
import { execFileSync, spawnSync } from 'node:child_process';
import * as fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { fileURLToPath, pathToFileURL } from 'node:url';
import { GENERATOR, SIZES, cacheRoot, makeRepo } from './synth.mjs';

export const HERE = path.dirname(fileURLToPath(import.meta.url));
export const ROOT = path.dirname(HERE);
export const RESULTS = path.join(HERE, 'results');
export const WORK = cacheRoot();
const VIEWPORT = { width: 1440, height: 900 };
const STAGES = ['source', 'load', 'heuristics', 'ai', 'data', 'render', 'write'];
const BUDGETS = { 'load.ready': 300, 'scroll.down.p95': 16.7, 'scroll.down.max': 50, 'scroll.down.over50': 0, 'scroll.down.dropped': 6, 'scroll.up.p95': 16.7, actions: 50 };
const INIT = `window.LENS_PERF = true;
document.addEventListener("DOMContentLoaded", () => {
  window.__lensLoaded = performance.now();
  requestAnimationFrame(start => {
    const ch = new MessageChannel();
    ch.port1.onmessage = () => { window.__lensFirstFrame = {start, end: performance.now()}; };
    ch.port2.postMessage(0);
  });
});`;
export const HELP = `review-lens benchmarks: report creation and browser responsiveness

Usage: node bench/bench.mjs [S M L XL] [options]
       node bench/synth.mjs [S M L XL]

Default: S M L, three runs each, using installed Chrome.
  --build-only             measure report creation only
  --browser-only           measure browser work only (--page-only is an alias)
  --report FILE            redraw a saved report with current assets; repeatable
  --runs N                 runs per size, reporting medians (default 3)
  --repeat N               repetitions per browser action (default 5)
  --browser NAME           chrome, chromium or msedge (default chrome)
  --headed                 show the browser
  --cpu N                  browser CPU throttle factor (default 1)
  --scroll-frames N        maximum frames per direction (default 600)
  --scroll-step N          pixels per frame (default 120)
  --save NAME              save bench/results/NAME.json in addition to last.json
  --compare NAME           compare with saved results (including last)
  --against REV            build a Go revision and alternate it with current code
  --profile                write a Go CPU profile for the first size, then stop
  --trace                  save Chrome traces from each page's first run
  --help                   show this help

Build timing includes process startup and report/JSON writes. Stages come from
review-lens --timings; load includes git diff, parsing, contents and attribution.
Browser work requires npm install; Chromium additionally needs
npx playwright install chromium. --build-only needs only Node, Go and git.
Results go to bench/results/; fixtures go to the review-lens cache.
`;

export function parseArgs(argv = process.argv.slice(2)) {
  const args = { sizes: [], report: [], runs: 3, buildOnly: false, browserOnly: false, browser: 'chrome', headed: false,
    cpu: 1, repeat: 5, scrollFrames: 600, scrollStep: 120, save: null, compare: null, against: null, profile: false, trace: false, help: false };
  const bools = { '--build-only': 'buildOnly', '--browser-only': 'browserOnly', '--page-only': 'browserOnly', '--headed': 'headed', '--profile': 'profile', '--trace': 'trace', '--help': 'help', '-h': 'help' };
  const values = { '--runs': 'runs', '--browser': 'browser', '--cpu': 'cpu', '--repeat': 'repeat', '--scroll-frames': 'scrollFrames', '--scroll-step': 'scrollStep', '--save': 'save', '--compare': 'compare', '--against': 'against', '--report': 'report' };
  const numbers = new Set(['runs', 'cpu', 'repeat', 'scrollFrames', 'scrollStep']);
  for (let i = 0; i < argv.length; i++) {
    const arg = argv[i];
    if (!arg.startsWith('-')) { args.sizes.push(arg.toUpperCase()); continue; }
    const equal = arg.indexOf('='), name = equal < 0 ? arg : arg.slice(0, equal);
    if (bools[name]) { if (equal >= 0) throw new Error(`${name} takes no value`); args[bools[name]] = true; continue; }
    const key = values[name];
    if (!key) throw new Error(`Unknown option: ${name}`);
    const value = equal < 0 ? argv[++i] : arg.slice(equal + 1);
    if (value === undefined || value === '') throw new Error(`${name} needs a value`);
    if (key === 'report') args.report.push(value);
    else args[key] = numbers.has(key) ? Number(value) : value;
  }
  if (args.compare && args.against) throw new Error('--compare and --against both choose a baseline; pick one');
  if (args.buildOnly && args.browserOnly) throw new Error('--build-only and --browser-only are mutually exclusive');
  for (const key of numbers) if (!Number.isFinite(args[key]) || args[key] < 1 || (key !== 'cpu' && !Number.isInteger(args[key]))) throw new Error(`${key} must be ${key === 'cpu' ? 'a number' : 'an integer'} of at least 1`);
  if (!['chrome', 'chromium', 'msedge'].includes(args.browser)) throw new Error('--browser must be chrome, chromium or msedge');
  for (const name of [args.save, args.compare].filter(Boolean)) if (!/^[A-Za-z0-9][A-Za-z0-9._-]*$/.test(name)) throw new Error('Saved result names may contain letters, numbers, dots, underscores and hyphens');
  for (const size of args.sizes) if (!SIZES[size]) throw new Error(`Unknown size ${size}; sizes: ${Object.keys(SIZES).join(', ')}`);
  if (!args.sizes.length && !args.report.length) args.sizes = ['S', 'M', 'L'];
  if (args.buildOnly && !args.sizes.length) throw new Error('--report supplies browser data; --build-only needs a synthetic size');
  return args;
}
function run(program, argv, options = {}) {
  try { return execFileSync(program, argv, { cwd: ROOT, encoding: 'utf8', stdio: ['ignore', 'pipe', 'pipe'], maxBuffer: 512 * 1024 * 1024, ...options }); }
  catch (error) { throw new Error(`${path.basename(program)} failed: ${String(error.stderr || error.code || 'command failed').trim()}`, { cause: error }); }
}
const round = value => Math.round(value * 10) / 10;
export function median(values) {
  const ordered = [...values].sort((a, b) => a - b), mid = Math.floor(ordered.length / 2);
  return ordered.length % 2 ? ordered[mid] : (ordered[mid - 1] + ordered[mid]) / 2;
}
export function medianOf(runs) {
  const first = runs[0];
  if (first && typeof first === 'object' && !Array.isArray(first)) return Object.fromEntries(Object.keys(first).map(key => [key, medianOf(runs.filter(r => r && Object.hasOwn(r, key)).map(r => r[key]))]));
  if (typeof first === 'number') return round(median(runs.filter(v => typeof v === 'number' && Number.isFinite(v))));
  return first;
}
export function buildArgv(size, work = WORK, tag = '') {
  const repo = makeRepo(size, work), stem = `${size}-g${GENERATOR}${tag}`;
  return ['--repo', repo, 'main...feature', '--no-gh', '--no-open', '--top', '0', '-o', path.join(work, `made-${stem}.html`), '--json', path.join(work, `data-${stem}.json`)];
}
function option(argv, name) { return argv[argv.indexOf(name) + 1]; }
export function timeBuild(size, runs, binary, { work = WORK, tag = '', stages = true } = {}) {
  const argv = buildArgv(size, work, tag), timingPath = path.join(work, `timings-${size}${tag}.json`), samples = [];
  for (let i = 0; i < runs; i++) {
    const start = performance.now();
    run(binary, stages ? [...argv, '--timings', timingPath] : argv);
    const total = performance.now() - start;
    const timing = stages ? JSON.parse(fs.readFileSync(timingPath, 'utf8')) : {};
    const row = { ...timing, total };
    if (typeof timing.total === 'number') { row.process = timing.total; row.startup = Math.max(0, total - timing.total); }
    samples.push(row);
  }
  const data = JSON.parse(fs.readFileSync(option(argv, '--json'), 'utf8'));
  return { ms: medianOf(samples), files: data.files.length, changed: data.files.reduce((sum, f) => sum + f.add + f.del, 0), commits: data.commits.length,
    pageMB: Math.round(fs.statSync(option(argv, '-o')).size / 10000) / 100 };
}
function startupMS(binary) {
  const samples = [];
  for (let i = 0; i < 5; i++) { const start = performance.now(); run(binary, ['--version']); samples.push(performance.now() - start); }
  return round(median(samples));
}
export function ensureBinary(root = ROOT) {
  run(path.join(root, 'build.sh'), [], { cwd: root });
  const binary = path.join(root, '.build', 'review-lens');
  if (!fs.existsSync(binary)) throw new Error(`build.sh did not produce ${binary}`);
  return binary;
}
export function loadRevision(revision, { root = ROOT, work = WORK } = {}) {
  const resolved = spawnSync('git', ['-C', root, 'rev-parse', '--verify', '--quiet', `${revision}^{commit}`], { encoding: 'utf8' });
  if (resolved.status !== 0) throw new Error(`No commit ${JSON.stringify(revision)} in ${root}`);
  const commit = resolved.stdout.trim(), sha = commit.slice(0, 10);
  if (spawnSync('git', ['-C', root, 'cat-file', '-e', `${commit}:go.mod`], { stdio: 'ignore' }).status !== 0) throw new Error(`${revision} (${sha}) predates the Go runtime; --against requires a Go revision`);
  const directory = path.join(work, 'against');
  fs.mkdirSync(directory, { recursive: true });
  const folder = fs.mkdtempSync(path.join(directory, `${sha}-`));
  const archive = run('git', ['-C', root, 'archive', '--format=tar', commit], { encoding: null });
  run('tar', ['-xf', '-', '-C', folder], { input: archive, stdio: ['pipe', 'pipe', 'pipe'] });
  const binary = path.join(folder, '.bench-review-lens');
  run('go', ['build', '-trimpath', '-ldflags=-s -w', '-o', binary, '.'], { cwd: folder, env: { ...process.env, CGO_ENABLED: '0', GOTOOLCHAIN: 'local', GOPROXY: 'off', GOSUMDB: 'off' } });
  return { sha, binary, folder, stages: /--timings\b/.test(run(binary, ['--help'])) };
}
export function dataFromReport(report) {
  const file = report.startsWith('~/') ? path.join(os.homedir(), report.slice(2)) : report;
  const text = fs.readFileSync(file, 'utf8'), match = text.match(/<script\s+id="data"\s+type="application\/json">([\s\S]*?)<\/script>/);
  if (!match) throw new Error(`${report} is not a review-lens page`);
  const data = JSON.parse(match[1]);
  const contents = text.match(/<script\s+id="contents"\s+type="application\/x-ndjson">([\s\S]*?)<\/script>/);
  if (contents) {
    data.contents = data.contents || {};
    contents[1].split('\n').forEach((row, i) => {
      const value = JSON.parse(row);
      if (value !== null) data.contents[String(i)] = value;
    });
  }
  if (data.meta) delete data.meta.host;
  return data;
}
function dataFor(size, binary) {
  const dataPath = path.join(WORK, `data-${size}-g${GENERATOR}.json`);
  if (!fs.existsSync(dataPath)) run(binary, buildArgv(size));
  return JSON.parse(fs.readFileSync(dataPath, 'utf8'));
}
export function draw(data, out, binary) {
  fs.mkdirSync(path.dirname(out), { recursive: true });
  const input = `${out}.data.json`;
  fs.writeFileSync(input, JSON.stringify(data));
  try { run(binary, ['render', input, '-o', out]); }
  finally { fs.rmSync(input, { force: true }); }
  return out;
}
async function timePages(pages, args, twins = null) {
  let chromium;
  try { ({ chromium } = await import('playwright')); }
  catch { throw new Error('Browser benchmarks need npm install (and npx playwright install chromium for --browser chromium); use --build-only to skip them'); }
  let browser;
  try { browser = await chromium.launch({ channel: args.browser === 'chromium' ? undefined : args.browser, headless: !args.headed }); }
  catch (error) { throw new Error(`Cannot start ${args.browser}: ${error.message.split('\n')[0]}; try --browser chromium`); }
  const results = {}, theirs = {}, scenario = fs.readFileSync(path.join(HERE, 'scenario.js'), 'utf8');
  try {
    for (const [name, file] of Object.entries(pages)) {
      const paths = [file, ...(twins ? [twins[name]] : [])], runs = paths.map(() => []);
      for (let k = 0; k < args.runs; k++) {
        const order = paths.map((_, i) => i); if (k % 2) order.reverse();
        for (const i of order) runs[i].push(await runPage(browser, paths[i], name, scenario, args, args.trace && k === 0 && i === 0));
        console.error(`  ${name}: browser run ${k + 1} of ${args.runs}`);
      }
      results[name] = medianOf(runs[0]);
      if (twins) theirs[name] = medianOf(runs[1]);
    }
    return [results, theirs, `${args.browser} ${browser.version()}`];
  } finally { await browser.close(); }
}
async function runPage(browser, file, name, scenario, args, trace) {
  const context = await browser.newContext({ viewport: VIEWPORT, deviceScaleFactor: 2 });
  let tracing = false;
  try {
    await context.addInitScript(INIT);
    const page = await context.newPage(), errors = [];
    page.on('pageerror', error => errors.push(error.message));
    if (args.cpu > 1) await (await context.newCDPSession(page)).send('Emulation.setCPUThrottlingRate', { rate: args.cpu });
    const tracePath = path.join(RESULTS, `trace-${name}.json`);
    if (trace) { await browser.startTracing(page, { path: tracePath, screenshots: true }); tracing = true; }
    await page.goto(pathToFileURL(file).href, { waitUntil: 'load' });
    await page.addScriptTag({ content: scenario });
    const result = await page.evaluate(o => window.lensBench(o), { repeat: args.repeat, scrollFrames: args.scrollFrames, scrollStep: args.scrollStep });
    if (trace) {
      await browser.stopTracing(); tracing = false;
      const summary = traceSummary(JSON.parse(fs.readFileSync(tracePath, 'utf8')));
      console.error(`  ${name}: main thread in ms: ${Object.entries(summary.kinds).map(([k, v]) => `${k} ${v}`).join(', ')}\n    biggest: ${Object.entries(summary.top).map(([k, v]) => `${k} ${v}`).join(', ')}\n    trace: ${tracePath} (DevTools > Performance > Load profile)`);
    }
    if (errors.length) throw new Error(`Browser errors in ${name}: ${errors.join('; ')}`);
    return result;
  } finally { if (tracing) await browser.stopTracing(); await context.close(); }
}
const TRACE_KINDS = {
  script: ['FunctionCall', 'EvaluateScript', 'TimerFire', 'FireAnimationFrame', 'EventDispatch', 'RunMicrotasks', 'v8.run', 'V8.Execute', 'v8.callFunction'],
  compile: ['v8.compile', 'V8.CompileCode', 'v8.compileModule', 'CompileScript', 'V8.CompileLazy'],
  'parse HTML': ['ParseHTML'],
  style: ['UpdateLayoutTree', 'RecalculateStyles', 'ScheduleStyleRecalculation', 'ParseAuthorStyleSheet', 'Document::recalcStyle', 'Document::rebuildLayoutTree', 'Document::updateStyle'],
  layout: ['Layout', 'UpdateLayout', 'IntersectionObserverController::computeIntersections', 'LocalFrameView::performLayout', 'InlineNode::ShapeTextIncludingFirstLine', 'LayoutView::layout'],
  paint: ['Paint', 'PrePaint', 'PaintImage', 'Layerize', 'UpdateLayer', 'CompositeLayers', 'Commit', 'UpdateLayerTree', 'Decode Image', 'Rasterize', 'Blink.PrePaint.UpdateTime', 'Blink.CompositingInputs.UpdateTime', 'Blink.Paint.UpdateTime', 'Blink.CompositeCommit.UpdateTime'],
  GC: ['MajorGC', 'MinorGC', 'V8.GCScavenger', 'V8.GCCompactor', 'V8.GCFinalizeMC', 'BlinkGC.AtomicPhase', 'V8.GC_MC_BACKGROUND_MARKING', 'V8.GCIncrementalMarking', 'V8.GCMarkCompactor', 'ThreadState::performIdleLazySweep'],
};
export function traceSummary(data) {
  const events = Array.isArray(data) ? data : data.traceEvents;
  const main = new Set(events.filter(e => e.ph === 'M' && e.name === 'thread_name' && e.args?.name === 'CrRendererMain').map(e => `${e.pid}:${e.tid}`));
  const byThread = new Map(), own = {};
  for (const e of events) {
    const thread = `${e.pid}:${e.tid}`;
    if (e.ph !== 'X' || e.dur === undefined || !main.has(thread)) continue;
    if (!byThread.has(thread)) byThread.set(thread, []);
    byThread.get(thread).push([e.ts, e.ts + e.dur, e.name]);
  }
  const add = item => { own[item[1]] = (own[item[1]] || 0) + Math.max(0, item[2]); };
  for (const spans of byThread.values()) {
    spans.sort((a, b) => a[0] - b[0] || b[1] - a[1]);
    const stack = [];
    for (const [start, end, name] of spans) {
      while (stack.length && stack.at(-1)[0] <= start) add(stack.pop());
      if (stack.length) stack.at(-1)[2] -= Math.min(end, stack.at(-1)[0]) - start;
      stack.push([end, name, end - start]);
    }
    for (const item of stack) add(item);
  }
  const kinds = {};
  for (const [name, us] of Object.entries(own)) {
    const kind = Object.keys(TRACE_KINDS).find(k => TRACE_KINDS[k].includes(name)) || 'other';
    kinds[kind] = (kinds[kind] || 0) + us;
  }
  const sorted = (values, limit) => Object.fromEntries(Object.entries(values).sort((a, b) => b[1] - a[1]).slice(0, limit).map(([key, us]) => [key, round(us / 1000)]));
  return { kinds: sorted(kinds), top: sorted(own, 12) };
}
function get(object, key) { return key.split('.').reduce((value, part) => value?.[part], object); }
function fmt(value, unit) {
  if (unit === 'ms') return value >= 1000 ? `${(value / 1000).toFixed(2)} s` : value >= 100 ? `${value.toFixed(0)} ms` : `${value.toFixed(1)} ms`;
  if (unit === 'MB') return `${value.toFixed(1)} MB`;
  return typeof value === 'number' ? value.toLocaleString('en-US', { maximumFractionDigits: 0 }) : String(value);
}
class Table {
  constructor(names, base, color) { this.names = names; this.base = base || {}; this.color = color; this.lines = []; }
  paint(text, code) { return this.color && code ? `\x1b[${code}m${text}\x1b[0m` : text; }
  head(title) {
    this.lines.push('', this.paint(title, '1'));
    if (this.lines.length === 2) this.lines.push(' '.repeat(36) + this.names.map(n => this.paint(n.padStart(18), '1')).join(''));
  }
  row(label, section, key, unit = 'ms', budget) {
    const cells = this.names.map(name => {
      const value = get(section[name], key);
      if (value === undefined || value === null) return '–'.padStart(18);
      const text = fmt(value, unit), old = get(this.base[name], key);
      let delta = '', rawDelta = '';
      if (typeof old === 'number' && old && typeof value === 'number') {
        const change = (value - old) / old * 100;
        if (Math.abs(change) >= 5 && Math.abs(value - old) >= (unit === 'ms' ? 1 : 0)) {
          rawDelta = ` ${change >= 0 ? '+' : ''}${change.toFixed(0)}%`; delta = this.paint(rawDelta, change < 0 ? '32' : '33');
        }
      }
      return ' '.repeat(Math.max(0, 18 - text.length - rawDelta.length)) + this.paint(text, budget !== undefined && value > budget ? '31' : '') + delta;
    });
    this.lines.push(`  ${label.padEnd(34)}${cells.join('')}${budget === undefined ? '' : this.paint(`  ≤ ${fmt(budget, unit)}`, '2')}`);
  }
  toString() { return this.lines.join('\n'); }
}
export function report(results, base = null, color = false) {
  const build = results.build || {}, page = results.page || {}, meta = results.meta, output = [];
  if (Object.keys(build).length) {
    const table = new Table(Object.keys(build).filter(n => n !== 'startup'), base?.build, color);
    table.head('Making the page');
    for (const [label, key, unit] of [['files', 'files', ''], ['changed lines', 'changed', ''], ['page size', 'pageMB', 'MB'], ['total (including startup)', 'ms.total', 'ms']]) table.row(label, build, key, unit);
    for (const stage of STAGES) table.row(`  ${stage}${stage === 'load' ? ' (diff, parse, contents, commits)' : ''}`, build, `ms.${stage}`);
    table.row('  startup and process overhead', build, 'ms.startup');
    output.push(String(table));
    if (build.startup !== undefined) output.push(`  ${'start-up (review-lens --version)'.padEnd(34)}${fmt(build.startup, 'ms').padStart(18)}`);
  }
  if (Object.keys(page).length) {
    const names = Object.keys(page), table = new Table(names, base?.page, color);
    table.head(`Opening (${meta.browser || ''}, ${VIEWPORT.width}×${VIEWPORT.height} @2x, CPU ${meta.cpu || 1}×)`);
    for (const [label, key] of [['until the first view', 'ready'], ['  HTML and script', 'boot'], ['  data: JSON and files', 'data'], ['  start: first draw', 'start'], ['  first frame', 'frame'], ['  other', 'other']]) table.row(label, page, `load.${key}`, 'ms', BUDGETS[`load.${key}`]);
    table.head(`Scrolling (${meta.scrollStep} px a frame, up to ${meta.scrollFrames} frames)`);
    for (const [direction, label] of [['down', 'down'], ['up', 'back up']]) {
      for (const [title, metric, unit] of [[`${label}: frames`, 'frames', ''], ['  frame p50', 'p50', 'ms'], ['  frame p95', 'p95', 'ms'], ['  frame max', 'max', 'ms'], ['  frames over 16.7 ms', 'over16', ''], ['  frames over 50 ms', 'over50', ''], ['  dropped frames', 'dropped', '']]) table.row(title, page, `scroll.${direction}.${metric}`, unit, BUDGETS[`scroll.${direction}.${metric}`]);
    }
    table.head('Actions (main thread until painted, median)');
    const actions = new Set(names.flatMap(name => Object.keys(page[name].actions || {})).filter(name => name !== 'steps'));
    for (const action of actions) table.row(action, page, `actions.${action}.ms`, 'ms', BUDGETS.actions);
    table.head('After the run'); table.row('DOM elements', page, 'page.nodes', ''); table.row('JS heap', page, 'page.heapMB', 'MB');
    output.push(String(table));
  }
  return output.join('\n');
}
function gitState() {
  const sha = run('git', ['-C', ROOT, 'rev-parse', '--short', 'HEAD']).trim();
  const dirty = run('git', ['-C', ROOT, 'status', '--porcelain', '--untracked-files=no']).trim();
  return sha + (dirty ? '+changes' : '');
}
function safeName(value) { return value.replace(/[^A-Za-z0-9_.-]/g, '-'); }
export async function main(argv = process.argv.slice(2)) {
  const args = parseArgs(argv);
  if (args.help) { console.log(HELP); return 0; }
  fs.mkdirSync(RESULTS, { recursive: true }); fs.mkdirSync(WORK, { recursive: true });
  let base = null;
  if (args.compare) {
    const file = path.join(RESULTS, `${args.compare}.json`);
    if (!fs.existsSync(file)) throw new Error(`No saved results called ${args.compare} in ${RESULTS}`);
    base = JSON.parse(fs.readFileSync(file, 'utf8'));
  }
  const then = args.against ? loadRevision(args.against) : null;
  const binary = ensureBinary();
  if (args.profile) {
    const size = args.sizes[0] || 'M', profile = path.join(RESULTS, `profile-${size}.prof`);
    run(binary, [...buildArgv(size), '--cpu-profile', profile]);
    console.log(run('go', ['tool', 'pprof', '-top', '-nodecount=20', binary, profile], { env: { ...process.env, GOTOOLCHAIN: 'local' } }));
    console.log(`Profile: ${profile}\nOpen with: go tool pprof -http=127.0.0.1:0 ${binary} ${profile}`);
    return 0;
  }
  if (then) base = { meta: { commit: then.sha } };
  const results = { meta: { when: new Date().toISOString(), commit: gitState(), machine: `${os.arch()} ${os.release()}, ${os.cpus().length} cores`,
    runtime: run(binary, ['--version']).trim(), node: process.version, runs: args.runs, cpu: args.cpu, scrollStep: args.scrollStep, scrollFrames: args.scrollFrames, generator: GENERATOR } };
  if (!args.browserOnly && args.sizes.length) {
    const build = {};
    for (const size of args.sizes) {
      console.error(`Making ${size}…`);
      if (!then) { build[size] = timeBuild(size, args.runs, binary); continue; }
      const runs = [[], []];
      for (let k = 0; k < args.runs; k++) for (const i of k % 2 ? [1, 0] : [0, 1]) runs[i].push(timeBuild(size, 1, i ? then.binary : binary, i ? { tag: `-${then.sha}`, stages: then.stages } : {}));
      build[size] = medianOf(runs[0]); (base.build ||= {})[size] = medianOf(runs[1]);
    }
    build.startup = startupMS(binary); results.build = build;
    if (then) base.build.startup = startupMS(then.binary);
  }
  if (!args.buildOnly) {
    const pages = {}, twins = {};
    const add = (name, data) => {
      let unique = safeName(name), suffix = 2;
      while (pages[unique]) unique = `${safeName(name)}-${suffix++}`;
      pages[unique] = draw(data, path.join(WORK, `page-${unique}.html`), binary);
      if (then) twins[unique] = draw(data, path.join(WORK, `page-${unique}-${then.sha}.html`), then.binary);
    };
    for (const size of args.sizes) add(size, dataFor(size, binary));
    for (const file of args.report) add(path.parse(file).name, dataFromReport(file));
    console.error(`Opening ${Object.keys(pages).length} pages in ${args.browser}${then ? `, alternating with ${args.against}` : ''}…`);
    const [page, theirs, browser] = await timePages(pages, args, then ? twins : null);
    results.page = page; results.meta.browser = browser;
    if (then) base.page = theirs;
  }
  if (then) results.against = { ...base, rev: args.against };
  const json = JSON.stringify(results, null, 1);
  fs.writeFileSync(path.join(RESULTS, 'last.json'), json);
  if (args.save) fs.writeFileSync(path.join(RESULTS, `${args.save}.json`), json);
  const meta = results.meta;
  console.log(`review-lens bench · ${meta.when} · ${meta.commit} · ${meta.machine} · ${meta.runtime} · medians of ${meta.runs} runs${args.compare ? ` · compared with ${args.compare} (${base.meta?.commit || 'unknown'})` : ''}${then ? ` · compared with ${args.against} (${then.sha}), alternating runs` : ''}`);
  if (args.compare && base.meta?.generator !== GENERATOR) console.log(`Fixture generator differs (${GENERATOR} here, ${base.meta?.generator ?? 'unknown'} in ${args.compare}); synthetic sizes contain different changes.`);
  console.log(report(results, base, !!process.stdout.isTTY && !process.env.NO_COLOR));
  console.log(`\nSaved in ${path.join(RESULTS, 'last.json')}${args.save ? ` and ${path.join(RESULTS, `${args.save}.json`)}` : ''}`);
  return 0;
}
if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  main().then(code => { process.exitCode = code; }).catch(error => { console.error(`review-lens bench: ${error.message}`); process.exitCode = 2; });
}
