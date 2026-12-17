import assert from 'node:assert/strict';
import { test } from 'node:test';
import * as fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { inflateSync } from 'node:zlib';
import { GENERATOR, Random, git, makeRepo, png } from './synth.mjs';

const temporary = t => {
  const folder = fs.mkdtempSync(path.join(os.tmpdir(), 'review-lens-synth-test-'));
  t.after(() => fs.rmSync(folder, { recursive: true, force: true }));
  return folder;
};

test('fixtures have deterministic commits and preserve cached checkouts', t => {
  const root = temporary(t);
  const first = makeRepo('S', path.join(root, 'first')), second = makeRepo('S', path.join(root, 'second'));
  assert.equal(git(first, ['rev-parse', 'main', 'feature']), git(second, ['rev-parse', 'main', 'feature']));
  assert.equal(makeRepo('S', path.join(root, 'first')), first);
  assert.equal(fs.readFileSync(path.join(first, '.git', 'bench-done'), 'utf8'), `S ${GENERATOR}\n`);
  const status = git(first, ['diff', '-M', '--name-status', 'main...feature']);
  assert.match(status, /^A\t/m); assert.match(status, /^D\t/m); assert.match(status, /^R\d+\t/m);
  for (const ext of ['kt', 'swift', 'ts', 'go', 'png']) assert.match(status, new RegExp(`\\.${ext}(?:\\n|$)`));
  assert.match(git(first, ['diff', '--summary', 'main...feature']), /mode change 100644 => 100755/);
  assert.match(git(first, ['-c', 'core.quotePath=false', 'diff', '--name-only', 'main...feature']), /docs\/svärd\.md/);
  assert.equal(git(first, ['status', '--porcelain']), '');
  assert.equal(Number(git(first, ['rev-list', '--count', 'main..feature']).trim()), 4);
  assert.ok(status.trim().split('\n').length >= 24);
  const lock = git(first, ['show', 'main:web/package-lock.json']);
  assert.ok(lock.split('\n').some(line => line.length > 4000));
});

test('an incomplete cache is preserved and invalid sizes fail clearly', t => {
  const cache = temporary(t), occupied = path.join(cache, `repo-S-g${GENERATOR}`);
  fs.mkdirSync(occupied); fs.writeFileSync(path.join(occupied, 'keep.txt'), 'keep');
  assert.throws(() => makeRepo('S', cache), /Refusing to overwrite/);
  assert.equal(fs.readFileSync(path.join(occupied, 'keep.txt'), 'utf8'), 'keep');
  assert.throws(() => makeRepo('unknown', cache), /Unknown size/);
});

test('synthetic PNG bytes are deterministic and decode as RGB scanlines', () => {
  const first = png(new Random('png')), second = png(new Random('png'));
  assert.deepEqual(first, second);
  assert.equal(first.readUInt32BE(16), 24); assert.equal(first.readUInt32BE(20), 24);
  let offset = 8, compressed;
  while (offset < first.length) {
    const length = first.readUInt32BE(offset), name = first.toString('ascii', offset + 4, offset + 8);
    if (name === 'IDAT') compressed = first.subarray(offset + 8, offset + 8 + length);
    offset += length + 12;
  }
  const raw = inflateSync(compressed);
  assert.equal(raw.length, (24 * 3 + 1) * 24);
  for (let y = 0; y < 24; y++) assert.equal(raw[y * 73], 0);
});
