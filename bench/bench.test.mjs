import assert from 'node:assert/strict';
import { test } from 'node:test';
import * as fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { execFileSync, spawnSync } from 'node:child_process';
import { ROOT, dataFromReport, draw, loadRevision, medianOf, parseArgs, report, timeBuild, traceSummary } from './bench.mjs';
import { git } from './synth.mjs';

const binary = path.join(ROOT, '.build', 'review-lens');
const temporary = t => {
  const folder = fs.mkdtempSync(path.join(os.tmpdir(), 'review-lens-bench-test-'));
  t.after(() => fs.rmSync(folder, { recursive: true, force: true }));
  return folder;
};

test('CLI keeps build, browser, saved comparison and profiling controls', () => {
  const args = parseArgs(['m', 'XL', '--runs=2', '--repeat', '1', '--cpu', '2.5', '--browser-only', '--trace', '--report', '/tmp/report.html', '--save', 'trial', '--compare', 'last']);
  assert.deepEqual(args.sizes, ['M', 'XL']); assert.equal(args.runs, 2); assert.equal(args.cpu, 2.5);
  assert.equal(args.browserOnly, true); assert.equal(args.trace, true);
  assert.deepEqual(parseArgs([]).sizes, ['S', 'M', 'L']);
  assert.equal(parseArgs(['--page-only']).browserOnly, true);
  assert.throws(() => parseArgs(['--compare', 'last', '--against', 'HEAD']), /pick one/);
  assert.throws(() => parseArgs(['--runs', '0']), /at least 1/);
  assert.throws(() => parseArgs(['--save', '../outside']), /Saved result names/);
  assert.throws(() => parseArgs(['--build-only', '--browser-only']), /mutually exclusive/);
  assert.throws(() => parseArgs(['--report', 'report.html', '--build-only']), /needs a synthetic size/);
});

test('medians and tables retain nested browser measurements', () => {
  assert.deepEqual(medianOf([{ ms: { total: 10, load: 2 }, label: 'S' }, { ms: { total: 20, load: 4 }, label: 'S' }]), { ms: { total: 15, load: 3 }, label: 'S' });
  const text = report({ meta: {}, build: { S: { files: 24, changed: 1000, pageMB: 1.5, ms: { total: 50, load: 20 } }, startup: 4 } }, { build: { S: { ms: { total: 100 } } } });
  assert.match(text, /total \(including startup\)/); assert.match(text, /-50%/); assert.match(text, /load \(diff, parse, contents, commits\)/);
});

test('trace summaries count exclusive duration separately per renderer thread', () => {
  const events = [1, 2].map(tid => ({ ph: 'M', name: 'thread_name', pid: 1, tid, args: { name: 'CrRendererMain' } }));
  events.push({ ph: 'X', name: 'FunctionCall', pid: 1, tid: 1, ts: 0, dur: 10000 },
    { ph: 'X', name: 'Layout', pid: 1, tid: 1, ts: 2000, dur: 3000 },
    { ph: 'X', name: 'Paint', pid: 1, tid: 1, ts: 5000, dur: 1000 },
    { ph: 'X', name: 'Layout', pid: 1, tid: 2, ts: 0, dur: 2000 },
    { ph: 'X', name: 'Paint', pid: 99, tid: 99, ts: 0, dur: 999999 });
  assert.deepEqual(traceSummary({ traceEvents: events }).kinds, { script: 6, layout: 5, paint: 1 });
});

test('report extraction removes server credentials and preserves escaped data', t => {
  const folder = temporary(t), file = path.join(folder, 'report.html');
  fs.writeFileSync(file, '<script id="data" type="application/json">' + JSON.stringify({ meta: { host: { token: 'test-token' }, title: '</script> & Å' }, files: [] }).replaceAll('<', '\\u003c') + '</script>');
  const data = dataFromReport(file);
  assert.equal(data.meta.title, '</script> & Å'); assert.equal(data.meta.host, undefined);
  fs.appendFileSync(file, '<script id="contents" type="application/x-ndjson">null\n"A\\nB\\u2028Å\\u003c/script>"</script>');
  assert.deepEqual(dataFromReport(file).contents, { '1': 'A\nB\u2028Å</script>' });
  fs.writeFileSync(file, '<p>not a report</p>'); assert.throws(() => dataFromReport(file), /not a review-lens page/);
});

test('build timing and redraw use the actual compiled runtime', { skip: !fs.existsSync(binary) && 'run ./build.sh first' }, t => {
  const work = temporary(t), result = timeBuild('S', 1, binary, { work });
  assert.ok(result.files >= 24); assert.ok(result.changed > 500); assert.ok(result.pageMB > 0);
  for (const stage of ['source', 'load', 'heuristics', 'data', 'render', 'write', 'total']) assert.ok(result.ms[stage] > 0, stage);
  const made = fs.readdirSync(work).find(name => /^made-S.*\.html$/.test(name)), data = dataFromReport(path.join(work, made));
  data.meta.host = { token: 'test-token-that-must-not-leak' };
  const redrawn = draw(data, path.join(work, 'redrawn.html'), binary);
  assert.ok(fs.readFileSync(redrawn, 'utf8').startsWith('<!doctype html>'));
  assert.equal(fs.readFileSync(redrawn, 'utf8').includes('test-token-that-must-not-leak'), false);
  assert.deepEqual(dataFromReport(redrawn).files, data.files);
});

test('--against builds a committed Go revision and redraws with its assets', { skip: spawnSync('go', ['version'], { stdio: 'ignore' }).status !== 0 && 'Go is not installed' }, t => {
  const work = temporary(t), repo = path.join(work, 'snapshot'); fs.mkdirSync(repo);
  git(repo, ['init', '-q', '-b', 'main']); fs.writeFileSync(path.join(repo, 'README.md'), 'before Go\n');
  git(repo, ['add', '-A']); git(repo, ['commit', '-q', '-m', 'Before Go']);
  assert.throws(() => loadRevision('HEAD', { root: repo, work }), /predates the Go runtime/);
  for (const name of fs.readdirSync(ROOT)) {
    if ((name.endsWith('.go') && !name.endsWith('_test.go')) || ['go.mod', 'ai_prompts.json', 'protocol_help.json', 'protocol_help.txt'].includes(name)) fs.copyFileSync(path.join(ROOT, name), path.join(repo, name));
  }
  for (const dir of ['assets', 'internal', 'vendor']) fs.cpSync(path.join(ROOT, dir), path.join(repo, dir), { recursive: true });
  const template = path.join(repo, 'assets/report.html'); fs.appendFileSync(template, '\n<!-- baseline-render-marker -->\n');
  git(repo, ['add', '-A']); git(repo, ['commit', '-q', '-m', 'Go snapshot'], 1);
  const then = loadRevision('HEAD', { root: repo, work });
  assert.match(execFileSync(then.binary, ['--version'], { encoding: 'utf8' }), /review-lens/);
  assert.equal(then.stages, true);
  const result = timeBuild('S', 1, then.binary, { work, tag: '-baseline', stages: then.stages });
  assert.ok(result.ms.total > 0);
  const made = fs.readdirSync(work).find(name => /^made-S.*-baseline\.html$/.test(name)), data = dataFromReport(path.join(work, made));
  const redrawn = draw(data, path.join(work, 'baseline.html'), then.binary);
  assert.match(fs.readFileSync(redrawn, 'utf8'), /baseline-render-marker/);
  assert.equal(git(repo, ['status', '--porcelain']), '');
});
