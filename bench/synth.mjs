#!/usr/bin/env node
// Deterministic repositories for exercising parsing, scoring, rendering and git attribution.
import { createHash } from 'node:crypto';
import { execFileSync } from 'node:child_process';
import * as fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

export const GENERATOR = 3;
// Changed files, edit budget, commits, files in the base tree.
export const SIZES = {
  S: [24, 1200, 3, 120],
  M: [120, 13000, 6, 600],
  L: [480, 66000, 12, 2400],
  XL: [1600, 150000, 20, 8000],
};
export const cacheRoot = () => path.join(process.env.REVIEW_LENS_CACHE || path.join(os.homedir(), '.cache', 'review-lens'), 'bench');
const WORDS = ('account user session token cache item list view model state repo store event value index count limit ' +
  'offset page query filter result error status config option flag mode theme color size width height title ' +
  'label name path url request response client server handler manager service provider factory builder ' +
  'adapter controller presenter router screen card row cell header footer button input form field payment ' +
  'booking profile message thread device sync upload download badge timer retry delay schedule').split(' ');
const TYPES = ['String', 'Int', 'Long', 'Boolean', 'Double', 'List<Item>', 'Map<String, Any>', 'User', 'Session', 'Result'];
const SWEDISH = ['Åtgärden misslyckades', 'Försök igen', 'Spara ändringar', 'Välj en tid', 'Bokningen är klar 🎉'];
const title = value => value[0].toUpperCase() + value.slice(1);

export class Random {
  constructor(seed) { this.state = createHash('sha256').update(seed).digest().readUInt32LE(0) || 1; }
  random() {
    let x = this.state;
    x ^= x << 13; x ^= x >>> 17; x ^= x << 5;
    this.state = x >>> 0;
    return this.state / 4294967296;
  }
  int(low, high) { return low + Math.floor(this.random() * (high - low + 1)); }
  choice(values) { return values[this.int(0, values.length - 1)]; }
  sample(values, count) {
    const pool = [...values];
    for (let i = 0; i < count; i++) {
      const j = this.int(i, pool.length - 1);
      [pool[i], pool[j]] = [pool[j], pool[i]];
    }
    return pool.slice(0, count);
  }
  pareto(alpha) { return (1 - this.random()) ** (-1 / alpha); }
  hex96() { return Array.from({ length: 3 }, () => this.int(0, 0xffffffff).toString(16).padStart(8, '0')).join('').toUpperCase(); }
}
const camel = (r, count = 2, cap = false) => {
  const parts = Array.from({ length: count }, () => r.choice(WORDS));
  const name = parts[0] + parts.slice(1).map(title).join('');
  return cap ? title(name) : name;
};
const words = (r, count = r.int(3, 9)) => Array.from({ length: count }, () => r.choice(WORDS)).join(' ');
const longCall = (r, pad, named = ' = ', end = '') => [
  `${pad}${camel(r)}.${camel(r)}(${Array.from({ length: r.int(6, 9) }, () => `${camel(r)}${named}${camel(r)}`).join(', ')})${end}`,
];
function kotlinStatement(r, depth) {
  const p = '    '.repeat(depth);
  if (r.random() < 1 / 120) return longCall(r, p);
  return r.choice([
    () => [`${p}val ${camel(r)} = ${camel(r)}.${camel(r)}(${camel(r)}, ${r.int(2, 500)})`],
    () => [`${p}if (${camel(r)} == null || ${camel(r)}.isEmpty()) return ${r.choice(['null', 'Unit', 'false'])}`],
    () => [`${p}Log.d(TAG, "${words(r)}")`],
    () => [`${p}// ${words(r)}`],
    () => [`${p}${camel(r)}.value = ${camel(r)}.copy(${camel(r)} = ${camel(r)})`],
    () => [`${p}viewModelScope.launch {`, `${p}    repository.save${camel(r, 1, true)}(${camel(r)})`, `${p}}`],
    () => [`${p}when (${camel(r)}) {`, `${p}    is ${camel(r, 2, true)} -> ${camel(r)}()`, `${p}    else -> Unit`, `${p}}`],
    () => [`${p}Text(text = stringResource(R.string.${camel(r)}), modifier = Modifier.padding(${r.int(2, 24)}.dp))`],
    () => [`${p}return ${camel(r)}.map { it.${camel(r)} }.filter { it.${camel(r)} > ${r.int(1, 99)} }`],
    () => [`${p}val text = "${r.choice(SWEDISH)}"`],
  ])();
}
function swiftStatement(r, depth) {
  const p = '    '.repeat(depth);
  if (r.random() < 1 / 120) return longCall(r, p, ': ');
  return r.choice([
    () => [`${p}let ${camel(r)} = ${camel(r)}.${camel(r)}(for: ${camel(r)}, limit: ${r.int(2, 500)})`],
    () => [`${p}guard let ${camel(r)} = ${camel(r)} else { return }`],
    () => [`${p}logger.debug("${words(r)}")`],
    () => [`${p}// ${words(r)}`],
    () => [`${p}Task { await ${camel(r)}.${camel(r)}() }`],
    () => [`${p}if ${camel(r)}.isEmpty || ${camel(r)} > ${r.int(1, 99)} {`, `${p}    ${camel(r)} = nil`, `${p}}`],
    () => [`${p}.padding(.horizontal, ${r.int(2, 24)})`],
    () => [`${p}try await ${camel(r)}.save(${camel(r)})`],
    () => [`${p}self.${camel(r)} = ${camel(r)}.first { $0.${camel(r)} == ${camel(r)} }`],
    () => [`${p}Text("${r.choice(SWEDISH)}")`],
  ])();
}
function tsStatement(r, depth) {
  const p = '  '.repeat(depth);
  if (r.random() < 1 / 120) return longCall(r, p, ' ?? ', ';');
  return r.choice([
    () => [`${p}const ${camel(r)} = await ${camel(r)}.${camel(r)}(${camel(r)}, ${r.int(2, 500)});`],
    () => [`${p}if (!${camel(r)} || ${camel(r)}.length === 0) {`, `${p}  return null;`, `${p}}`],
    () => [`${p}console.log("${words(r)}");`],
    () => [`${p}// ${words(r)}`],
    () => [`${p}const res = await fetch(\`/api/${camel(r)}/\${${camel(r)}}\`);`],
    () => [`${p}return ${camel(r)}.map((x) => x.${camel(r)}).filter(Boolean);`],
    () => [`${p}setState((s) => ({ ...s, ${camel(r)}: ${camel(r)} }));`],
    () => [`${p}try {`, `${p}  await ${camel(r)}.save(${camel(r)});`, `${p}} catch (err) {`, `${p}  throw new Error("${words(r)}");`, `${p}}`],
  ])();
}
function goStatement(r, depth) {
  const p = '\t'.repeat(depth);
  if (r.random() < 1 / 120) return longCall(r, p, ', ');
  return r.choice([
    () => [`${p}${camel(r)} := ${camel(r)}.Load(ctx, ${r.int(2, 500)})`],
    () => [`${p}if ${camel(r)} == nil {`, `${p}\treturn nil, errors.New("${words(r)}")`, `${p}}`],
    () => [`${p}log.Printf("${words(r)}")`],
    () => [`${p}// ${words(r)}`],
    () => [`${p}for _, item := range ${camel(r)} {`, `${p}\t${camel(r)} = append(${camel(r)}, item)`, `${p}}`],
    () => [`${p}go func() {`, `${p}\tdefer wg.Done()`, `${p}\t${camel(r)}.Save(ctx)`, `${p}}()`],
    () => [`${p}if err := ${camel(r)}.Commit(); err != nil {`, `${p}\treturn nil, err`, `${p}}`],
  ])();
}
const STATEMENTS = { kotlin: kotlinStatement, swift: swiftStatement, ts: tsStatement, go: goStatement };
export function codeFile(r, lang, length) {
  const imports = {
    kotlin: () => [`package com.acme.${r.choice(WORDS)}`, '', ...Array.from({ length: r.int(3, 9) }, () => `import com.acme.${r.choice(WORDS)}.${camel(r, 2, true)}`)],
    swift: () => Array.from({ length: r.int(1, 3) }, () => `import ${r.choice(['SwiftUI', 'Foundation', 'Combine'])}`),
    ts: () => Array.from({ length: r.int(2, 7) }, () => `import { ${camel(r, 2, true)} } from "./${camel(r)}";`),
    go: () => ['package bench', '', 'import (', '\t"context"', '\t"errors"', '\t"log"', ')'],
  };
  const out = [...imports[lang](), ''];
  const cls = camel(r, 2, true);
  if (lang === 'go') out.push(`type ${cls} struct { Repository *Repository }`, '');
  else out.push({ kotlin: `class ${cls}(private val repository: Repository) {`, swift: `final class ${cls}: ObservableObject {`, ts: `export class ${cls} {` }[lang]);
  while (out.length < length) {
    const name = camel(r), typ = r.choice(TYPES);
    const signature = {
      kotlin: () => `    fun ${name}(${camel(r)}: ${typ}): ${r.choice(TYPES)} {`,
      swift: () => `    func ${name}(_ ${camel(r)}: ${typ}) async throws -> ${r.choice(TYPES)} {`,
      ts: () => `  async ${name}(${camel(r)}: ${typ}): Promise<${r.choice(TYPES)}> {`,
      go: () => `func (s *${cls}) ${title(name)}(ctx context.Context, ${camel(r)} string) (*Item, error) {`,
    };
    out.push(signature[lang]());
    const count = r.int(3, 18);
    for (let i = 0; i < count; i++) out.push(...STATEMENTS[lang](r, 2));
    out.push(lang === 'go' ? '}' : '    }', '');
  }
  if (lang !== 'go') out.push('}');
  return out;
}
function dataFile(r, kind, n) {
  const rows = fn => Array.from({ length: n }, (_, i) => fn(i));
  switch (kind) {
    case 'strings': return ['<?xml version="1.0" encoding="utf-8"?>', '<resources>', ...rows(i => `    <string name="${camel(r).toLowerCase()}_${i}">${r.choice([...SWEDISH, title(words(r))])}</string>`), '</resources>'];
    case 'json': return ['{', ...rows(i => `  "${camel(r)}${i}": {"enabled": ${r.choice(['true', 'false'])}, "limit": ${r.int(1, 900)}},`), '  "end": null', '}'];
    case 'yaml': return ['name: ci', 'on: [push]', 'jobs:', '  build:', '    runs-on: ubuntu-latest', '    steps:', ...rows(() => `      - run: ./gradlew ${camel(r)} --${r.choice(WORDS)}=${r.int(1, 9)}`)];
    case 'md': return [`# ${title(words(r, 3))}`, '', ...rows(() => r.choice([`## ${title(words(r, 3))}`, `- ${words(r)}`, `${words(r, 14)}.`, '']))];
    case 'gradle': return ['plugins {', '    id("com.android.library")', '}', 'android {', `    minSdk = ${r.int(21, 28)}`, '}', 'dependencies {', ...rows(() => `    implementation(libs.${r.choice(WORDS)}.${r.choice(WORDS)})`), '}'];
    case 'lock': return ['{', '  "packages": {', ...rows(i => `    "node_modules/${camel(r).toLowerCase()}-${i}": {"version": "${r.int(1, 9)}.${r.int(0, 40)}.${r.int(0, 9)}", "integrity": "sha512-${Array.from({ length: 64 }, () => r.choice('abcdef0123456789')).join('')}"},`), `    "x": {"blob": "${'ab'.repeat(2000)}"}`, '  }', '}'];
    default: throw new Error(`Unknown data kind: ${kind}`);
  }
}
function crc32(data) {
  let crc = 0xffffffff;
  for (const byte of data) {
    crc ^= byte;
    for (let bit = 0; bit < 8; bit++) crc = (crc >>> 1) ^ ((crc & 1) ? 0xedb88320 : 0);
  }
  return (crc ^ 0xffffffff) >>> 0;
}
export function png(r, width = 24, height = 24) {
  const raw = Buffer.alloc((width * 3 + 1) * height);
  for (let y = 0; y < height; y++) for (let x = 1; x <= width * 3; x++) raw[y * (width * 3 + 1) + x] = r.int(0, 255);
  if (raw.length > 65535) throw new Error('Synthetic PNG is limited to one deterministic deflate block');
  let a = 1, b = 0;
  for (const byte of raw) { a = (a + byte) % 65521; b = (b + a) % 65521; }
  const compressed = Buffer.alloc(raw.length + 11);
  compressed.set([0x78, 0x01, 0x01]);
  compressed.writeUInt16LE(raw.length, 3); compressed.writeUInt16LE(raw.length ^ 0xffff, 5);
  raw.copy(compressed, 7); compressed.writeUInt32BE(((b << 16) | a) >>> 0, raw.length + 7);
  const chunk = (tag, data) => {
    const output = Buffer.alloc(data.length + 12);
    output.writeUInt32BE(data.length); output.write(tag, 4); data.copy(output, 8);
    output.writeUInt32BE(crc32(output.subarray(4, -4)), output.length - 4);
    return output;
  };
  const header = Buffer.alloc(13);
  header.writeUInt32BE(width); header.writeUInt32BE(height, 4); header.set([8, 2, 0, 0, 0], 8);
  return Buffer.concat([Buffer.from([137, 80, 78, 71, 13, 10, 26, 10]), chunk('IHDR', header), chunk('IDAT', compressed), chunk('IEND', Buffer.alloc(0))]);
}
function baseTree(r, count) {
  const files = new Map();
  const modules = r.sample(WORDS, 12), packages = r.sample(WORDS, 8);
  files.set('Android/settings.gradle.kts', ['text', ['rootProject.name = "acme"', ...modules.map(m => `include(":${m}")`)]]);
  for (const m of modules) {
    files.set(`Android/${m}/build.gradle.kts`, ['gradle', dataFile(r, 'gradle', r.int(4, 20))]);
    files.set(`Android/${m}/src/main/res/values/strings.xml`, ['strings', dataFile(r, 'strings', r.int(20, 120))]);
  }
  for (const p of packages) files.set(`web/packages/${p}/package.json`, ['json', dataFile(r, 'json', r.int(5, 30))]);
  files.set('web/package-lock.json', ['lock', dataFile(r, 'lock', 900)]);
  files.set('.github/workflows/ci.yml', ['yaml', dataFile(r, 'yaml', 40)]);
  files.set('iOS/Acme.xcodeproj/project.pbxproj', ['text', Array.from({ length: 600 }, () => `\t\t${r.hex96()} /* ${camel(r, 2, true)}.swift in Sources */ = {isa = PBXBuildFile; fileRef = ${r.hex96()}; };`)]);
  files.set('services/go.mod', ['text', ['module example.invalid/bench', '', 'go 1.25']]);
  files.set('tools/check.sh', ['script', ['#!/bin/sh', 'set -eu', 'echo "checking fixture"']]);
  files.set('docs/svärd.md', ['md', ['# Svärd', '', ...SWEDISH]]);
  files.set('assets/gradient.png', ['png', null]);
  files.set(`Android/${modules[0]}/src/main/kotlin/com/acme/Example.kt`, ['kotlin', codeFile(r, 'kotlin', 100)]);
  files.set('iOS/Acme/Example.swift', ['swift', codeFile(r, 'swift', 100)]);
  files.set(`web/packages/${packages[0]}/src/example.ts`, ['ts', codeFile(r, 'ts', 100)]);
  files.set('services/example.go', ['go', codeFile(r, 'go', 100)]);
  files.set('services/example_test.go', ['go', codeFile(r, 'go', 100)]);
  while (files.size < count) {
    const roll = r.random(), size = Math.min(3000, Math.floor(r.pareto(1.4) * 60) + 20);
    const test = r.random() < 0.2;
    if (roll < 0.38) {
      const m = r.choice(modules);
      files.set(`Android/${m}/src/${test ? 'test' : 'main'}/kotlin/com/acme/${m}/${camel(r, 2, true)}${test ? 'Test' : ''}.kt`, ['kotlin', codeFile(r, 'kotlin', size)]);
    } else if (roll < 0.68) files.set(`iOS/${test ? 'AcmeTests' : 'Acme'}/${title(r.choice(WORDS))}/${camel(r, 2, true)}${test ? 'Tests' : ''}.swift`, ['swift', codeFile(r, 'swift', size)]);
    else if (roll < 0.86) files.set(`web/packages/${r.choice(packages)}/src/${camel(r)}${test ? '.test' : ''}.ts`, ['ts', codeFile(r, 'ts', size)]);
    else if (roll < 0.93) files.set(`services/${camel(r).toLowerCase()}${test ? '_test' : ''}.go`, ['go', codeFile(r, 'go', size)]);
    else if (roll < 0.97) files.set(`docs/${camel(r).toLowerCase()}.md`, ['md', dataFile(r, 'md', r.int(20, 120))]);
    else files.set(`iOS/Acme/Assets.xcassets/${camel(r)}.imageset/${camel(r)}.png`, ['png', null]);
  }
  return files;
}
function mutate(r, line) {
  const tokens = line.split(' '), index = r.int(0, tokens.length - 1), choice = r.random();
  if (choice < 0.45) {
    const fragment = tokens[index].replace(/^[(){}.,;:"']+|[(){}.,;:"']+$/g, '').slice(0, 4) || 'x';
    tokens[index] = tokens[index].replace(fragment, r.choice(WORDS));
  } else if (choice < 0.7) return /\d/.test(line) ? line.replace(/\d/g, () => String(r.int(2, 900))) : `${line} // ${r.choice(WORDS)}`;
  else tokens.splice(index, 0, r.choice(WORDS));
  return tokens.join(' ');
}
function editFile(r, lang, original, budget, moved) {
  const lines = [...original], statement = STATEMENTS[lang];
  let spent = 0;
  while (spent < budget) {
    const count = Math.max(1, Math.min(budget - spent, r.int(3, 24))), at = r.int(0, lines.length), kind = r.random();
    if (kind < 0.4 && lines.length) {
      for (let k = at; k < Math.min(lines.length, at + Math.max(1, Math.floor(count / 2))); k++) {
        if (lines[k].trim()) { lines[k] = mutate(r, lines[k]); spent += 2; }
      }
    } else if (kind < 0.72) {
      const added = [];
      while (added.length < count) added.push(...(statement ? statement(r, 2) : [words(r)]));
      lines.splice(at, 0, ...added); spent += added.length;
    } else if (kind < 0.84 && lines.length > 20) spent += lines.splice(at, Math.max(1, Math.floor(count / 2))).length;
    else if (kind < 0.9) {
      for (let k = at; k < Math.min(lines.length, at + Math.floor(count / 2) + 1); k++) if (lines[k].trim()) { lines[k] = `    ${lines[k]}`; spent += 2; }
    } else if (lines.length > 20) { const block = lines.splice(at, Math.max(2, Math.floor(count / 2))); moved.push(block); spent += block.length; }
    spent++;
  }
  if (moved.length && r.random() < 0.3) lines.splice(r.int(0, lines.length), 0, ...moved.shift());
  return lines;
}
function write(root, relative, kind, lines, r) {
  const full = path.join(root, relative);
  fs.mkdirSync(path.dirname(full), { recursive: true });
  fs.writeFileSync(full, kind === 'png' ? png(r) : `${lines.join('\n')}\n`);
}
export function git(root, args, date = 0) {
  const env = { ...process.env, GIT_AUTHOR_DATE: `${1760000000 + date} +0000`, GIT_COMMITTER_DATE: `${1760000000 + date} +0000`,
    GIT_AUTHOR_NAME: 'Bench', GIT_AUTHOR_EMAIL: 'bench@example.invalid', GIT_COMMITTER_NAME: 'Bench', GIT_COMMITTER_EMAIL: 'bench@example.invalid',
    GIT_CONFIG_GLOBAL: '/dev/null', GIT_CONFIG_NOSYSTEM: '1' };
  // The upkeep that a commit starts would still write to the folder when it gets its name, or is removed.
  return execFileSync('git', ['-C', root, '-c', 'commit.gpgsign=false', '-c', 'core.hooksPath=/dev/null', '-c', 'maintenance.auto=false', '-c', 'gc.auto=0', ...args], { env, encoding: 'utf8', stdio: ['ignore', 'pipe', 'pipe'] });
}
export function makeRepo(size, cache = cacheRoot()) {
  size = size.toUpperCase();
  if (!SIZES[size]) throw new Error(`Unknown size ${size}; sizes: ${Object.keys(SIZES).join(', ')}`);
  const root = path.join(cache, `repo-${size}-g${GENERATOR}`), marker = `${size} ${GENERATOR}\n`;
  if (fs.existsSync(root)) {
    const markerPath = path.join(root, '.git', 'bench-done');
    if (fs.existsSync(markerPath) && fs.readFileSync(markerPath, 'utf8') === marker) return root;
    throw new Error(`Refusing to overwrite an incomplete or unrelated fixture: ${root}`);
  }
  fs.mkdirSync(cache, { recursive: true });
  const temporary = fs.mkdtempSync(path.join(cache, `.repo-${size}-g${GENERATOR}-`));
  try {
    const [changed, budget, commits, baseCount] = SIZES[size], r = new Random(`review-lens-${size}-${GENERATOR}`);
    const tree = baseTree(r, baseCount);
    git(temporary, ['init', '-q', '-b', 'main']);
    for (const [file, [kind, lines]] of tree) write(temporary, file, kind, lines, r);
    git(temporary, ['add', '-A']); git(temporary, ['commit', '-q', '-m', 'Base']); git(temporary, ['checkout', '-q', '-b', 'feature']);
    const forced = [
      [...tree.keys()].find(p => p.endsWith('/Example.kt')),
      'iOS/Acme/Example.swift',
      [...tree.keys()].find(p => p.endsWith('/example.ts')),
      'services/example.go', 'services/example_test.go', 'assets/gradient.png', 'tools/check.sh', 'docs/svärd.md',
    ];
    const candidates = [...tree.keys()].filter(p => !forced.includes(p) && tree.get(p)[0] !== 'lock');
    const picked = [...forced, ...r.sample(candidates, Math.min(changed - 1 - forced.length, candidates.length))];
    const weights = picked.map(() => r.pareto(1.2)), sum = weights.reduce((a, b) => a + b, 0);
    const plan = picked.map((file, i) => {
      const roll = r.random();
      let op = roll < 0.72 ? 'edit' : roll < 0.84 ? 'add' : roll < 0.9 ? 'delete' : roll < 0.96 ? 'rename' : 'retouch';
      if (i < 5) op = ['retouch', 'add', 'delete', 'rename', 'edit'][i];
      if (tree.get(file)[0] === 'png') op = 'png';
      if (file === 'tools/check.sh') op = 'mode';
      if (file === 'docs/svärd.md') op = 'edit';
      return { file, op, budget: Math.max(2, Math.floor(budget * weights[i] / sum)) };
    });
    plan.push({ file: 'web/package-lock.json', op: 'lock', budget: 0 });
    const moved = [];
    for (let c = 0; c < commits; c++) {
      for (const item of plan.filter((_, i) => i % commits === c)) {
        const { file, op, budget: amount } = item, [kind, lines] = tree.get(file), lang = STATEMENTS[kind] ? kind : null;
        if (op === 'edit' || op === 'retouch') { const next = editFile(r, lang, lines, amount, moved); tree.set(file, [kind, next]); write(temporary, file, kind, next, r); }
        else if (op === 'add') {
          const ext = path.posix.extname(file), nextFile = `${file.slice(0, -ext.length)}${camel(r, 1, true)}${ext}`;
          const next = lang ? codeFile(r, lang, amount) : kind === 'md' ? dataFile(r, 'md', amount) : lines;
          tree.set(nextFile, [kind, next]); write(temporary, nextFile, kind, next, r);
        } else if (op === 'delete') { fs.unlinkSync(path.join(temporary, file)); tree.delete(file); }
        else if (op === 'rename') {
          const nextFile = path.posix.join(path.posix.dirname(file), camel(r, 1, true) + path.posix.basename(file));
          const next = editFile(r, lang, lines, Math.max(2, Math.floor(amount / 6)), moved);
          fs.unlinkSync(path.join(temporary, file)); tree.delete(file); tree.set(nextFile, [kind, next]); write(temporary, nextFile, kind, next, r);
        } else if (op === 'png') write(temporary, file, kind, lines, r);
        else if (op === 'mode') fs.chmodSync(path.join(temporary, file), 0o755);
        else if (op === 'lock') { const next = editFile(r, null, lines, 40 + Math.floor(changed / 2), []); tree.set(file, [kind, next]); write(temporary, file, kind, next, r); }
      }
      git(temporary, ['add', '-A']); git(temporary, ['commit', '-q', '--allow-empty', '-m', `${title(words(r, 4))}\n\n${words(r, 20)}.`], c + 1);
    }
    for (const { file, op, budget: amount } of plan.slice(0, Math.max(1, Math.floor(plan.length / 10)))) {
      if (op !== 'retouch' || !tree.has(file)) continue;
      const [kind, lines] = tree.get(file), next = editFile(r, kind, lines, Math.max(2, Math.floor(amount / 4)), []);
      tree.set(file, [kind, next]); write(temporary, file, kind, next, r);
    }
    git(temporary, ['add', '-A']); git(temporary, ['commit', '-q', '--allow-empty', '-m', 'Address review comments'], commits + 1);
    fs.writeFileSync(path.join(temporary, '.git', 'bench-done'), marker);
    try { fs.renameSync(temporary, root); }
    catch (error) {
      if (!fs.existsSync(path.join(root, '.git', 'bench-done')) || fs.readFileSync(path.join(root, '.git', 'bench-done'), 'utf8') !== marker) throw error;
    }
    return root;
  } finally { fs.rmSync(temporary, { recursive: true, force: true }); }
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  try { for (const size of process.argv.slice(2).length ? process.argv.slice(2) : ['S']) console.log(makeRepo(size)); }
  catch (error) { console.error(`review-lens synth: ${error.message}`); process.exitCode = 1; }
}
