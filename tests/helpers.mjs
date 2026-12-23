import assert from 'node:assert/strict';
import { execFile, spawn } from 'node:child_process';
import { access, mkdir, readdir, readFile, writeFile } from 'node:fs/promises';
import path from 'node:path';
import { setTimeout as delay } from 'node:timers/promises';
import { fileURLToPath } from 'node:url';
import { promisify } from 'node:util';
import { chromium } from 'playwright';

// Git as it comes, for the fixtures and for what's tested: without anybody's own settings, and without the upkeep that
// a commit starts, which still writes to the repository when a test removes it.
Object.assign(process.env, {
  GIT_CONFIG_GLOBAL: '/dev/null', GIT_CONFIG_NOSYSTEM: '1', GIT_CONFIG_COUNT: '2',
  GIT_CONFIG_KEY_0: 'maintenance.auto', GIT_CONFIG_VALUE_0: 'false', GIT_CONFIG_KEY_1: 'gc.auto', GIT_CONFIG_VALUE_1: '0',
});

const exec = promisify(execFile);
export const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..');
export const binary = path.join(root, '.build', 'review-lens');

export function testEnvironment(cache) {
  const env = { ...process.env, REVIEW_LENS_CACHE: cache, REVIEW_LENS_CHANNEL: '0', REVIEW_LENS_AGENT: '0' };
  delete env.ANTHROPIC_API_KEY;
  delete env.TYPESAFE_API_KEY;
  delete env.REVIEW_LENS_SESSION;
  return env;
}

// Google Chrome, as people have it, or else the Chromium that Playwright installs. Without either it's null, and the
// browser checks are skipped.
export async function launchBrowser() {
  for (const channel of ['chrome', undefined]) {
    try {
      return await chromium.launch({ channel, headless: true });
    } catch (error) {
      if (!/Chromium distribution 'chrome' is not found|Executable doesn't exist/.test(error.message)) throw error;
    }
  }
  return null;
}
export const NO_BROWSER = 'Browser checks need Google Chrome, or Chromium from: npx playwright install chromium';

export async function requireBinary() {
  try {
    await access(binary);
  } catch {
    throw new Error('Build review-lens before browser checks: ./build.sh');
  }
}

export async function runLens(args, { env, timeout = 20_000 } = {}) {
  try {
    const result = await exec(binary, args, { cwd: root, env, timeout, maxBuffer: 8 << 20 });
    return result.stdout;
  } catch (error) {
    const detail = typeof error.stderr === 'string' ? error.stderr.trim() : '';
    throw new Error(`review-lens failed (${error.code ?? 'terminated'})${detail ? `: ${detail}` : ''}`);
  }
}

export async function waitFor(check, { timeout = 10_000, message = 'condition did not become true' } = {}) {
  const deadline = performance.now() + timeout;
  while (performance.now() < deadline) {
    const result = await check();
    if (result) return result;
    await delay(25);
  }
  throw new Error(message);
}

export async function settled(page) {
  await page.evaluate(() => new Promise(resolve => {
    requestAnimationFrame(() => requestAnimationFrame(() => requestAnimationFrame(resolve)));
  }));
}

export async function assertCardGeometry(page) {
  await settled(page);
  const rects = await page.locator('#files > .file').evaluateAll(elements => elements.map(element => {
    const rect = element.getBoundingClientRect();
    return [rect.top, rect.bottom];
  }).sort((a, b) => a[0] - b[0]));
  assert.ok(rects.length > 0, 'the visible window contains file cards');
  assert.ok(rects.length < 45, `only nearby cards are mounted (got ${rects.length})`);
  for (let index = 1; index < rects.length; index++) {
    assert.ok(rects[index][0] >= rects[index - 1][1] + 13,
      `cards overlap or lose their gap: ${JSON.stringify(rects[index - 1])}, ${JSON.stringify(rects[index])}`);
  }
}

// What lies over something else, sticks out of its row or is cut off without an ellipsis in what the selector picks, at
// each of the widths: what an eye would find, and a list or a title at its longest brings about.
export async function crowded(page, selector, widths = [1024, 390, 320]) {
  const size = page.viewportSize(), found = [];
  for (const width of widths) {
    await page.setViewportSize({ width, height: size.height });
    await settled(page);
    found.push(...(await page.locator(selector).evaluateAll(roots => {
      const wrong = new Set(), name = el => el.outerHTML.slice(0, 80);
      const seen = el => {
        const r = el.getBoundingClientRect();
        return r.width > 1 && r.height > 1 && el.checkVisibility({ visibilityProperty: true }) && !/absolute|fixed/.test(getComputedStyle(el).position);
      };
      // Code scrolls, a file's tags leave when there's no room, and the faces of a thread lie over each other.
      for (const el of roots.flatMap(root => [root, ...root.querySelectorAll('*')])) {
        if (el.closest('svg, canvas, .r, .r2, .tags, .avs, #map-graph') || !seen(el)) continue;
        const style = getComputedStyle(el), box = el.getBoundingClientRect();
        if (/hidden|clip/.test(style.overflowX) && style.textOverflow !== 'ellipsis' && el.scrollWidth > el.clientWidth + 1) wrong.add(`cut off: ${name(el)}`);
        if (!/flex|grid/.test(style.display)) continue;
        const parts = [...el.children].filter(seen).map(part => [part, part.getBoundingClientRect()]);
        for (const [i, [part, r]] of parts.entries()) {
          if (!/auto|scroll/.test(style.overflow) && (r.left < box.left - 1 || r.right > box.right + 1)) wrong.add(`sticks out: ${name(part)}`);
          for (const [other, o] of parts.slice(i + 1)) {
            const over = Math.min(r.right, o.right) - Math.max(r.left, o.left) > 1.5 && Math.min(r.bottom, o.bottom) - Math.max(r.top, o.top) > 3.5;
            if (over) wrong.add(`${name(part)} lies over ${name(other)}`);
          }
        }
      }
      return [...wrong];
    })).map(what => `${width}px: ${what}`));
  }
  await page.setViewportSize(size);
  await settled(page);
  return found;
}

export async function newPage(browser, url, t) {
  const context = await browser.newContext({ viewport: { width: 1440, height: 900 } });
  const page = await context.newPage();
  const errors = [];
  page.on('pageerror', error => errors.push(error.message));
  t.after(async () => {
    await context.close();
    assert.deepEqual(errors, [], 'the report must not raise browser errors');
  });
  await page.goto(url);
  await page.waitForFunction(() => typeof lens !== 'undefined');
  await page.evaluate(() => lens.run({ do: 'set', overview: false }));
  return page;
}

export async function sessionFiles(cache) {
  const directory = path.join(cache, 'serve');
  try {
    return (await readdir(directory)).filter(name => name.endsWith('.json')).map(name => path.join(directory, name));
  } catch (error) {
    if (error.code === 'ENOENT') return [];
    throw error;
  }
}

export async function startServer(repo, folder, { change = ['main...feature', '--no-gh'], env = testEnvironment(path.join(folder, 'cache')), port = 0 } = {}) {
  const cache = env.REVIEW_LENS_CACHE;
  const child = spawn(binary, [
    ...(repo ? ['--repo', repo] : []), ...change, '--serve', '--port', String(port), '--no-open', '--top', '0',
    '-o', path.join(folder, 'served.html'),
  ], { cwd: root, env, stdio: ['ignore', 'pipe', 'pipe'] });
  // Drain both streams without exposing process arguments, environments, or session data.
  child.stdout.resume();
  child.stderr.resume();
  let ended = false;
  const done = new Promise((resolve, reject) => {
    child.once('error', error => { ended = true; reject(error); });
    child.once('exit', (code, signal) => { ended = true; resolve({ code, signal }); });
  });
  // Keep the rejection handled while waiting for the session file below.
  done.catch(() => {});
  const stop = async () => {
    if (ended) { await done; return; }
    child.kill('SIGTERM');
    const timeout = setTimeout(() => child.kill('SIGKILL'), 10_000);
    try { await done; } finally { clearTimeout(timeout); }
  };
  try {
    const sessionPath = await waitFor(async () => {
      if (ended) throw new Error('review-lens server exited before creating its session');
      return (await sessionFiles(cache))[0];
    }, { timeout: 20_000, message: 'review-lens did not create its session' });
    // Select only the non-secret URL. Tokens never belong in assertion output.
    let url;
    try { url = JSON.parse(await readFile(sessionPath, 'utf8')).url; }
    catch { throw new Error('review-lens wrote an invalid session file'); }
    assert.ok(typeof url === 'string' && /^http:\/\/127\.0\.0\.1:\d+\/$/.test(url), 'the server uses a local address');
    return { url, sessionPath, cache, env, stop, done };
  } catch (error) {
    await stop();
    throw error;
  }
}

// A repository whose feature branch changes imports in several languages: a Go hunk that starts inside an
// import ( … ) block, a TypeScript import whose names wrap, bracketed imports in Python, Rust, Elixir, Haskell and
// Bazel, a Clojure require that ends where its parentheses do, and a Kotlin file that changes nothing but an import.
export async function importsRepo(root) {
  const git = (...args) => exec('git', ['-C', root, '-c', 'commit.gpgsign=false', '-c', 'core.hooksPath=/dev/null', ...args]);
  const write = async files => {
    for (const [name, text] of Object.entries(files)) {
      await mkdir(path.dirname(path.join(root, name)), { recursive: true });
      await writeFile(path.join(root, name), text);
    }
  };
  const goImports = ['bufio', 'bytes', 'context', 'errors', 'fmt', 'io', 'os', 'path/filepath', 'sort'];
  const goFile = names => `package main\n\nimport (\n${names.map(n => `\t"${n}"\n`).join('')})\n\nfunc main() { fmt.Println("hi") }\n`;
  await mkdir(root, { recursive: true });
  await git('init', '-q', '-b', 'main');
  await git('config', 'user.email', 'test@example.com');
  await git('config', 'user.name', 'Test');
  await write({
    'app/Repo.kt': 'package com.example.app\n\nimport android.os.Bundle\nimport androidx.compose.runtime.Composable\nimport com.example.data.Item\n\nclass Repo {\n    fun load(id: String) = cache[id]\n}\n',
    'app/Other.kt': 'package com.example.app\n\nimport com.example.data.Item\n\nclass Other(val item: Item)\n',
    'app/Util.java': 'package app;\n\nimport java.util.List;\n\nclass Util {\n  int n() { return 1; }\n}\n',
    'ios/View.swift': 'import SwiftUI\n\nstruct V: View {\n    var body: some View { Text("a") }\n}\n',
    'web/app.ts': 'import { a } from "./a";\n\nexport function run() {\n  return a();\n}\n',
    'cmd/main.go': goFile(goImports),
    'tool/run.py': 'import os\n\n\ndef run():\n    return os.getcwd()\n',
    'core/lib.rs': 'use std::io;\n\npub fn run() -> i32 {\n    1\n}\n',
    'lib/app.ex': 'defmodule App do\n  def run, do: 1\nend\n',
    'src/core.clj': '(ns app.core)\n\n(defn run [] 1)\n',
    'src/Main.hs': 'module Main where\n\nmain = print 1\n',
    'src/run.jl': 'run() = 1\n',
    'BUILD': 'kt_jvm_library(name = "app")\n',
    'web/mod.mts': 'export const y = 1;\n',
  });
  await git('add', '-A');
  await git('commit', '-qm', 'base');
  await git('checkout', '-qb', 'feature');
  await write({
    'app/Repo.kt': 'package com.example.app\n\nimport android.os.Bundle\nimport androidx.compose.runtime.Composable\nimport com.example.data.Cache\nimport com.example.data.Item\nimport kotlinx.coroutines.flow.Flow as F\n\nclass Repo(private val cache: Cache) {\n    fun load(id: String): Item? = if (id.isEmpty()) null else cache[id]\n}\n',
    'app/Other.kt': 'package com.example.app\n\nimport com.example.data.Item\nimport com.example.data.Other\n\nclass Other(val item: Item)\n',
    'app/Util.java': 'package app;\n\nimport java.util.List;\nimport static java.util.Objects.requireNonNull;\n\nclass Util {\n  int n() { return requireNonNull(2); }\n}\n',
    'ios/View.swift': '@testable import App\nimport SwiftUI\n\nstruct V: View {\n    var body: some View { Text("b") }\n}\n',
    'web/app.ts': 'import { a } from "./a";\nimport {\n  b,\n  c,\n} from "./b";\nimport type { T } from "./t";\nconst fs = require("fs");\n\nexport function run(): T {\n  return a() + b() + c();\n}\n',
    'cmd/main.go': goFile([...goImports, 'strings']),
    'tool/run.py': 'import os\nfrom pathlib import (\n    Path,\n    PurePath,\n)\n\n\ndef run():\n    return Path(os.getcwd())\n',
    'core/lib.rs': 'use std::{\n    collections::HashMap,\n    io,\n};\n\npub fn run() -> i32 {\n    2\n}\n',
    'lib/app.ex': 'defmodule App do\n  alias App.{\n    Repo,\n    Accounts\n  }\n  import Ecto.Query\n\n  def run, do: 2\nend\n',
    'src/core.clj': '(ns app.core\n  (:require [clojure.string :as str]\n            [clojure.set :as set]))\n\n(defn run [] 2)\n',
    'src/Main.hs': 'module Main where\n\nimport qualified Data.Map as M\nimport Data.List (\n    sortOn,\n    nubBy,\n  )\n\nmain = print 2\n',
    'src/run.jl': 'using Statistics: mean,\n    median\n\nrun() = 2\n',
    'BUILD': 'load(\n    "@rules_kotlin//kotlin:jvm.bzl",\n    "kt_jvm_library",\n)\n\nkt_jvm_library(name = "app2")\n',
    'web/mod.mts': 'import { x } from "./x.mjs";\n\nexport const y = 2;\n',
  });
  await git('add', '-A');
  await git('commit', '-qm', 'feature');
  return root;
}
