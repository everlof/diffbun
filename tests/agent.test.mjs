import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import { mkdtemp, readdir, rm } from 'node:fs/promises';
import os from 'node:os';
import path from 'node:path';
import { after, before, describe, test } from 'node:test';
import { makeRepo } from '../bench/synth.mjs';
import { binary, requireBinary, runLens, sessionFiles, testEnvironment, waitFor } from './helpers.mjs';

// Run by an agent, `review-lens <change>` serves the page with its chat instead of only writing it: from the agent's
// own review-lens MCP server when it has one, and otherwise from a process of its own in the background. This test
// process stands in for the agent: both the MCP server and the command are its children.
describe('review-lens run by an agent', { concurrency: false }, () => {
  let folder, repo;

  before(async () => {
    await requireBinary();
    folder = await mkdtemp(path.join(os.tmpdir(), 'review-lens-agent-'));
    repo = await makeRepo('S', folder);
  }, { timeout: 120_000 });

  after(async () => {
    if (folder) await rm(folder, { recursive: true, force: true });
  });

  const agentEnvironment = cache => ({ ...testEnvironment(cache), REVIEW_LENS_AGENT: '1' });
  const change = ['--repo', () => repo, 'main...feature', '--no-gh', '--top', '0', '--serve', '--no-open'];
  const args = () => change.map(a => typeof a === 'function' ? a() : a);

  test('the review opens in the agent\'s MCP server', { timeout: 60_000 }, async t => {
    const cache = path.join(folder, 'handoff-cache');
    const env = agentEnvironment(cache);
    const mcp = spawn(binary, ['mcp'], { env, stdio: ['pipe', 'pipe', 'pipe'] });
    let replies = '';
    mcp.stdout.on('data', data => { replies += data; });
    mcp.stderr.resume();
    const exited = new Promise(resolve => mcp.once('exit', resolve));
    t.after(() => { mcp.stdin.end(); return exited; });
    await waitFor(async () => (await readdir(path.join(cache, 'mcp')).catch(() => [])).some(n => n.endsWith('.json')),
      { message: 'the MCP server did not list itself' });

    const out = await runLens(args(), { env, timeout: 30_000 });
    assert.match(out, /opened in your review-lens MCP server/);
    const url = /Serving (http:\/\/127\.0\.0\.1:\d+\/)/.exec(out)?.[1];
    assert.ok(url, out);
    assert.equal((await fetch(url)).status, 200);

    // The MCP server's own tools drive it.
    mcp.stdin.write(JSON.stringify({ jsonrpc: '2.0', id: 1, method: 'tools/call', params: { name: 'say', arguments: { text: 'Hello from the MCP tools' } } }) + '\n');
    await waitFor(() => replies.includes('"id":1'), { message: 'the MCP server did not answer' });
    const history = await runLens(['--session', new URL(url).port, 'history'], { env, timeout: 5_000 });
    assert.match(history, /agent: Hello from the MCP tools/);

    mcp.stdin.end();
    await exited;
    assert.deepEqual(await readdir(path.join(cache, 'mcp')), [], 'the MCP server takes itself off the list');
    assert.deepEqual(await sessionFiles(cache), [], 'and stops serving');
  });

  test('without an MCP server, it serves in the background and returns', { timeout: 60_000 }, async () => {
    const cache = path.join(folder, 'detached-cache');
    const env = agentEnvironment(cache);
    const out = await runLens(args(), { env, timeout: 30_000 });
    const port = /serving http:\/\/127\.0\.0\.1:(\d+)\//.exec(out)?.[1];
    assert.ok(port, out);
    assert.match(out, new RegExp(`review-lens wait --session ${port}`));
    assert.match(out, /stops by itself/);
    const status = JSON.parse(await runLens(['--session', port, 'status'], { env, timeout: 5_000 }));
    assert.equal(status.agent, 'joining', 'the page expects the agent that had it served, and asks for no other');
    await runLens(['--session', port, 'stop'], { env, timeout: 5_000 });
    await waitFor(async () => (await sessionFiles(cache)).length === 0, { message: 'the server did not stop' });
    await waitFor(async () => !(await readdir(path.join(cache, 'serve'))).some(n => n.endsWith('.log')),
      { message: 'the background server left its log' });
  });

  test('a script, and --no-open, still only write the page', { timeout: 30_000 }, async () => {
    const cache = path.join(folder, 'script-cache');
    const out = await runLens(['--repo', repo, 'main...feature', '--no-gh', '--top', '0', '--no-open', '-o', path.join(folder, 'page.html')],
      { env: agentEnvironment(cache), timeout: 30_000 });
    assert.doesNotMatch(out, /serving/i);
    assert.deepEqual(await sessionFiles(cache), []);
  });
});
