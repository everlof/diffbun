// What a pull request's page shows from GitHub: who reviews it, whether it can be merged and its conversation above the
// files, opened by its description, and its checks in the top bar. gh is a script that answers with what the test wrote,
// so the page is the real one, served and saved, and a merge happens only there.
import assert from 'node:assert/strict';
import { execFile } from 'node:child_process';
import { chmod, mkdir, mkdtemp, readFile, rm, writeFile } from 'node:fs/promises';
import os from 'node:os';
import path from 'node:path';
import { pathToFileURL } from 'node:url';
import { promisify } from 'node:util';
import { after, before, describe, test } from 'node:test';
import { chromium } from 'playwright';
import { newPage, requireBinary, runLens, settled, startServer, testEnvironment, waitFor } from './helpers.mjs';

const exec = promisify(execFile);
const BODY = [
  '<!-- Say what changed, and `why` -->', '## What', '', 'Adds a retry.', 'Stacked on the cache change.', '',
  '- Wraps `<img src="a">` in `<span>`', '- One more try', '',
  '<img width="400" height="300" alt="image" src="https://github.com/user-attachments/assets/1-2-3" />', '',
  '<img alt="badge" src="https://bot.example/badge.svg">',
].join('\r\n');
const at = minute => new Date(Date.UTC(2026, 11, 1, 10, minute)).toISOString();
const comment = (id, login, body, minute) => ({ id, databaseId: 1, author: { login }, body, createdAt: at(minute), url: `https://github.com/acme/app/pull/7#${id}` });
const review = (id, login, state, body, minute) => ({ id, databaseId: 2, author: { login }, body, state, submittedAt: at(minute), url: `https://github.com/acme/app/pull/7#${id}` });

const thread = (id, login, path, line, isResolved) => ({ id, isResolved, isOutdated: false, path, line, originalLine: line, diffSide: 'RIGHT', subjectType: 'LINE', viewerCanReply: true, viewerCanResolve: true,
  comments: { nodes: [{ ...comment(`${id}-1`, login, 'Here too.', 4), outdated: false, diffHunk: '@@ -1 +1 @@', originalCommit: { oid: 'a' }, pullRequestReview: { id: 'R', state: 'COMMENTED' } }] } });

const job = (name, status, conclusion, seconds, more = {}) => ({ databaseId: 1, name, title: null, status, conclusion, startedAt: at(0),
  completedAt: conclusion && new Date(Date.parse(at(0)) + seconds * 1000).toISOString(), detailsUrl: `https://github.com/acme/app/actions/runs/1/job/${name}`,
  checkSuite: { app: { name: 'GitHub Actions' }, workflowRun: { event: 'pull_request', workflow: { id: 'W1', name: 'Build' } } }, ...more });

describe('a pull request from GitHub', { concurrency: false }, () => {
  let browser, unavailable, folder, repo, env, server, git, github, checks, reviewers, pull;

  before(async () => {
    try {
      browser = await chromium.launch({ channel: 'chrome', headless: true });
    } catch (error) {
      if (!/Chromium distribution 'chrome' is not found|Executable doesn't exist/.test(error.message)) throw error;
      unavailable = 'Browser checks require installed Google Chrome (Playwright channel: chrome).';
      return;
    }
    await requireBinary();
    folder = await mkdtemp(path.join(os.tmpdir(), 'review-lens-pull-request-'));
    repo = path.join(folder, 'repo');
    git = async (...args) => (await exec('git', ['-C', repo, '-c', 'commit.gpgsign=false', '-c', 'core.hooksPath=/dev/null', ...args])).stdout.trim();
    await mkdir(path.join(repo, 'src'), { recursive: true });
    await git('init', '-q', '-b', 'main');
    await git('config', 'user.email', 'test@example.com');
    await git('config', 'user.name', 'Test');
    await git('remote', 'add', 'origin', 'https://github.com/acme/app.git');
    const lines = value => Array.from({ length: 60 }, (_, i) => `export const v${i} = ${i % 3 ? i : value};\n`).join('');
    for (const name of ['a', 'b', 'c']) await writeFile(path.join(repo, `src/${name}.js`), lines(1));
    await git('add', '-A');
    await git('commit', '-qm', 'base');
    await git('checkout', '-qb', 'feature');
    for (const name of ['a', 'b', 'c']) await writeFile(path.join(repo, `src/${name}.js`), lines(2));
    await git('commit', '-qam', 'Retry once', '-m', 'A commit message is wrapped\nby hand.');
    const pr = { number: 7, title: 'Retry once', body: BODY, url: 'https://github.com/acme/app/pull/7', author: { login: 'bob' }, state: 'OPEN', isDraft: false,
      baseRefName: 'main', headRefName: 'feature', baseRefOid: await git('rev-parse', 'main'), headRefOid: await git('rev-parse', 'feature') };
    const bin = path.join(folder, 'bin');
    await mkdir(bin);
    await writeFile(path.join(folder, 'pr.json'), JSON.stringify(pr));
    await writeFile(path.join(bin, 'gh'), `#!/bin/sh\ncase "$1" in\n  pr) cat '${folder}/pr.json' ;;\n  api)\n    asked=$(cat)\n    case "$asked" in\n      *mergePullRequest*) printf '%s\\n' "$asked" >> '${folder}/merges'; cp '${folder}/merged.json' '${folder}/pull.json'; cat '${folder}/merge.json' ;;\n      *mergeStateStatus*) cat '${folder}/pull.json' ;;\n      *requiresConversationResolution*) cat '${folder}/rules.json' ;;\n      *statusCheckRollup*) cat '${folder}/checks.json' ;;\n      *latestOpinionatedReviews*) cat '${folder}/reviewers.json' ;;\n      *) cat '${folder}/github.json' ;;\n    esac ;;\n  *) exit 1 ;;\nesac\n`);
    await chmod(path.join(bin, 'gh'), 0o755);
    // What GitHub answers from now on.
    github = ({ body = BODY, comments = [], reviews = [], threads = [] }) => writeFile(path.join(folder, 'github.json'), JSON.stringify({ data: { viewer: { login: 'carol' }, repository: { pullRequest: {
      id: 'PR_7', url: pr.url, body, createdAt: at(0), author: pr.author, headRefOid: pr.headRefOid, pending: { nodes: [] },
      reviewThreads: { pageInfo: { hasNextPage: false, endCursor: null }, nodes: threads }, comments: { nodes: comments }, reviews: { nodes: reviews } } } } }));
    checks = (...nodes) => writeFile(path.join(folder, 'checks.json'), JSON.stringify({ data: { repository: { object: { statusCheckRollup: nodes.length ? {
      contexts: { pageInfo: { hasNextPage: false, endCursor: null }, nodes } } : null } } } }));
    // Who reviews it: verdicts and comments by their review, on the newest commit unless it's named in older, and who is asked.
    reviewers = ({ verdicts = [], commented = [], older = [], asked = [], decision = null }) => {
      const on = r => ({ ...r, commit: { oid: older.includes(r.id) ? 'older' : pr.headRefOid } });
      return writeFile(path.join(folder, 'reviewers.json'), JSON.stringify({ data: { repository: { pullRequest: { state: 'OPEN', author: pr.author, headRefOid: pr.headRefOid, reviewDecision: decision,
        latestOpinionatedReviews: { nodes: verdicts.map(on) }, latestReviews: { nodes: commented.map(on) }, reviewRequests: { nodes: asked.map(login => ({ requestedReviewer: login && { login } })) } } } } }));
    };
    // How it stands, where that differs from one that's ready, and what the rules of its branch ask for.
    pull = async (more = {}, { rules = {}, repository = {} } = {}) => {
      const merged = { state: 'MERGED', mergedAt: new Date().toISOString(), mergedBy: { login: 'carol' } };
      const answer = (name, stands) => writeFile(path.join(folder, name), JSON.stringify({ data: { repository: { viewerPermission: 'WRITE', viewerDefaultMergeMethod: 'SQUASH', mergeCommitAllowed: true, squashMergeAllowed: true,
        rebaseMergeAllowed: true, ...repository, pullRequest: { id: 'PR_7', state: 'OPEN', isDraft: false, updatedAt: at(9), headRefOid: pr.headRefOid, baseRefName: 'main', baseRef: { target: { oid: pr.baseRefOid } },
          mergeable: 'MERGEABLE', mergeStateStatus: 'CLEAN', mergeTitle: 'Merge pull request #7 from acme/feature', mergeBody: 'Retry once', squashTitle: 'Retry once (#7)', squashBody: '* Retry once', ...more, ...stands } } } }));
      await answer('pull.json', {});
      await answer('merged.json', merged);
      await writeFile(path.join(folder, 'merge.json'), JSON.stringify({ data: { mergePullRequest: { pullRequest: merged } } }));
      await writeFile(path.join(folder, 'rules.json'), JSON.stringify({ data: { repository: { pullRequest: rules } } }));
    };
    await github({ reviews: [review('R1', 'alice', 'APPROVED', '', 5)] });
    await checks();
    await reviewers({});
    await pull();
    env = { ...testEnvironment(path.join(folder, 'cache')), PATH: `${bin}:${process.env.PATH}` };
    server = await startServer(repo, folder, { change: ['--pr', '7'], env });
  }, { timeout: 60_000 });

  after(async () => {
    if (server) await server.stop();
    if (browser) await browser.close();
    if (folder) await rm(folder, { recursive: true, force: true });
  });

  const entries = '#conversation .en';
  const open = async (t, count) => {
    const page = await newPage(browser, server.url, t);
    await waitFor(async () => await page.locator(entries).count() === count, { message: `the conversation doesn't have ${count} entries` });
    return page;
  };
  // Reads GitHub again without scrolling to the button, as the server does by itself. The button is off during a read.
  const refresh = async page => {
    await page.waitForFunction(() => document.querySelector('[data-th="refresh"]:enabled'));
    await page.evaluate(() => document.querySelector('[data-th="refresh"]').click());
  };
  const readAgain = async (page, count) => {
    await refresh(page);
    await waitFor(async () => await page.locator(entries).count() === count, { message: `GitHub's ${count} entries did not arrive` });
  };

  test('the description opens it as its author wrote it, and the card is as wide as the files', { timeout: 60_000 }, async t => {
    if (unavailable) return t.skip(unavailable);
    const page = await open(t, 2);
    const first = page.locator(entries).first();
    assert.match(await first.locator('.en-head').innerText(), /@bob\s+opened this pull request/);
    assert.deepEqual(await first.locator('.md').evaluate(md => ({
      heading: md.querySelector('h4').textContent, lines: md.querySelector('p').innerText.split('\n'), code: [...md.querySelectorAll('code')].map(c => c.textContent),
      pictures: [...md.querySelectorAll('a')].map(a => [a.textContent, a.href]), loaded: md.querySelectorAll('img').length, template: /Say what changed/.test(md.textContent),
    })), { heading: 'What', lines: ['Adds a retry.', 'Stacked on the cache change.'], code: ['<img src="a">', '<span>'],
      pictures: [['Picture', 'https://github.com/user-attachments/assets/1-2-3']], loaded: 0, template: false });
    assert.equal(await first.locator('[data-th="more"]').isVisible(), false, 'a short description shows all of itself');
    // The browser extension would open a pull request's address here again: the links to GitHub ask for its own page.
    assert.equal(await page.locator('#github-link').getAttribute('href'), 'https://github.com/acme/app/pull/7?review-lens=off');
    assert.equal(await page.locator(entries).nth(1).locator('.link.out').getAttribute('href'), 'https://github.com/acme/app/pull/7?review-lens=off#R1');
    // An approval without words has nothing to ask about or to answer.
    const approval = page.locator(entries).nth(1);
    assert.match(await approval.innerText(), /@alice[\s\S]*Approved/);
    assert.deepEqual(await approval.locator('.en-acts > *').allInnerTexts(), ['GitHub']);
    for (const width of [1024, 1440]) {
      await page.setViewportSize({ width, height: 900 });
      const [card, file] = await page.evaluate(() => ['#conversation .thread', '#files .file'].map(s => { const r = document.querySelector(s).getBoundingClientRect(); return [r.left, r.right]; }));
      assert.deepEqual(card, file, `at ${width}px the conversation lines up with the files`);
    }
    await page.locator('[data-ov="toggle"]').click();
    assert.equal(await page.locator('#overview .card h3', { hasText: 'Description' }).count(), 0, 'the overview does not say it again');
  });

  test('the reader asks about the description, and the agent hears what it is about', { timeout: 60_000 }, async t => {
    if (unavailable) return t.skip(unavailable);
    const page = await open(t, 2);
    await page.locator(entries).first().locator('[data-th="ask"]').click();
    const composer = page.locator('#conversation .note.composer');
    assert.match(await composer.innerText(), /About the description[\s\S]*Does the change do what it says\?/);
    await composer.locator('.chip').first().click();
    await composer.locator('[data-cmp="ask"]').click();
    const heard = await runLens(['--session', new URL(server.url).port, 'wait', '--timeout', '10'], { env, timeout: 60_000 });
    assert.match(heard, /It's about the pull request's description, by @bob \(e\d+\):\n> /);
    const id = /\(thread (t\d+)\)/.exec(heard)[1];
    const told = await runLens(['--session', new URL(server.url).port, 'thread', id], { env, timeout: 60_000 });
    assert.match(told, /@bob opened the pull request \(/);
    await page.locator('#conversation .en.ask [data-th="delete"]').click();
    await waitFor(async () => await page.locator(entries).count() === 2, { message: 'the question was not deleted' });
  });

  test('comments that arrive do not move the file being read, and a description alone is no thread', { timeout: 60_000 }, async t => {
    if (unavailable) return t.skip(unavailable);
    const page = await open(t, 2);
    assert.equal(await page.locator('#threads-count').innerText(), '1');
    await page.evaluate(() => lens.goFile(lens.files.find(f => f.path === 'src/b.js')));
    const top = () => page.locator('.file[data-i="1"]').evaluate(card => Math.round(card.getBoundingClientRect().top));
    await page.waitForFunction(() => document.querySelector('.file.cur')?.dataset.i === '1');
    const before = await top();
    await github({ comments: [comment('C1', 'alice', 'One.\n\nTwo.\n\nThree.', 6), comment('C2', 'bob', 'Done.', 7)], reviews: [review('R1', 'alice', 'APPROVED', '', 5)] });
    await readAgain(page, 4);
    assert.equal(await top(), before, 'the file stays where it was');
    await github({});
    await readAgain(page, 1);
    assert.equal(await top(), before);
    assert.equal(await page.locator('#threads-count').innerText(), '', 'a count of 0 says nothing');
    await github({ body: '<!-- Say what changed -->' });
    await refresh(page);
    await waitFor(async () => await page.locator('.en.opens .md').count() === 0, { message: 'the description did not go' });
    assert.match(await page.locator('#conversation').innerText(), /^Conversation\s+Read from GitHub just now\s+Read GitHub again\s+Hide\s+B\s+@bob\s+opened this pull request\s+[\w ]+\s+GitHub\s+Reply or ask…$/, 'without words it still says who opened it');
  });

  test('the reviewers stand above the conversation: who, what they said, and whom it waits for', { timeout: 60_000 }, async t => {
    if (unavailable) return t.skip(unavailable);
    const asks = review('R2', 'dave', 'CHANGES_REQUESTED', '> Is it safe?\n\n## No\n\nThe retry can charge **twice**: `pay()` has no key.', 8), approves = review('R1', 'alice', 'APPROVED', '', 5);
    await github({ comments: [comment('C1', 'alice', 'Nice and small.', 4), comment('C2', 'bob', 'Rebased.', 9)], reviews: [approves, asks],
      threads: [thread('T1', 'dave', 'src/a.js', 1, false), thread('T2', 'dave', 'src/b.js', 1, true), thread('T3', 'erin', 'src/c.js', 1, true)] });
    await reviewers({ verdicts: [approves, asks], older: ['R1'], commented: [review('R3', 'erin', 'COMMENTED', '', 7)], asked: ['dave', 'carol', null, 'acme/mobile'] });
    const page = await newPage(browser, server.url, t);
    const card = page.locator('#reviewers'), rows = card.locator('.rv');
    const read = async (heading, merge) => {
      await refresh(page);
      const text = async part => (await card.locator(part).innerText()).replace(/\s+/g, ' ');
      await waitFor(async () => heading.test(await text('.th-head')) && await text('.mg-says') === merge, { message: `the reviewers' card does not say ${heading} and "${merge}"` });
    };
    const blocks = { mergeStateStatus: 'BLOCKED', reviewDecision: 'CHANGES_REQUESTED' }, blocked = 'Requested changes block the merge';
    await pull(blocks);
    const said = () => rows.evaluateAll(all => all.map(row => row.innerText.replace(/\s+/g, ' ').trim()));
    await page.waitForSelector('[data-th="refresh"]');
    await read(/^Reviewers Hide$/, blocked);
    const ago = /(?:just now|yesterday|last \w+|\d+ \w+ ago|in \d+ \w+|tomorrow|next \w+)$/;
    const told = (await said()).map(row => row.replace(ago, '').trim());
    assert.deepEqual(told.slice(0, 3), ['D @dave Requested changes No: The retry can charge twice: pay() has no key. 1 open thread', 'A @alice Approved on an older version Nice and small.',
      'E @erin Commented 1 resolved thread'], 'the review, or the newest they said; a quote is not theirs');
    assert.equal(told[3], 'Waiting for you, @acme/mobile, @dave and a team');
    assert.equal(await page.locator('#overview .ov-body').count(), 0, 'they show without the charts');
    assert.deepEqual(JSON.parse(await page.evaluate(() => JSON.stringify(lens.state().reviewers))), { reviewed: { dave: 'Requested changes', alice: 'Approved, on an older version', erin: 'Commented' },
      waiting: ['acme/mobile', 'carol', 'dave'], unnamedTeams: 1 });
    for (const width of [1440, 1024, 560]) {
      await page.setViewportSize({ width, height: 900 });
      await settled(page);
      const [mine, below, file, wide] = await page.evaluate(() => [...['#reviewers .thread', '#conversation .thread', '#files .file'].map(s => document.querySelector(s).getBoundingClientRect()).map(r => [r.left, r.right, r.top, r.bottom]),
        [...document.querySelectorAll('#reviewers *')].some(el => el.getBoundingClientRect().right > document.querySelector('#reviewers .thread').getBoundingClientRect().right)]);
      assert.deepEqual(mine.slice(0, 2), file.slice(0, 2), `at ${width}px it lines up with the files`);
      assert.equal(Math.round(below[2] - mine[3]), 14, 'and keeps their gap');
      assert.equal(wide, false, `at ${width}px nothing sticks out`);
    }

    // Their words lead to all of it in the conversation, also when that's hidden, and the count to their threads.
    await page.setViewportSize({ width: 1440, height: 900 });
    await page.locator('#conversation [data-th="fold"]').click();
    await rows.first().locator('[data-said]').click();
    await waitFor(() => page.evaluate(() => {
      const r = document.querySelector('#conversation .en.flash')?.getBoundingClientRect();
      return !!r && r.top > 0 && r.bottom < innerHeight;
    }), { message: 'what dave said is not in view' });
    assert.match(await page.locator('#conversation .en.flash').innerText(), /@dave[\s\S]*has no key/);
    await rows.first().locator('[data-by]').click();
    assert.deepEqual(await page.locator('#threads-list .nl-file').allInnerTexts(), ['src/a.js', 'src/b.js']);
    assert.equal(await page.locator('#threads-filter .chip.inc .lb').innerText(), '@dave');
    await page.locator('#threads-close').click();

    // The reader keeps their place in a file and in the conversation, whatever comes in above.
    const approved = review('R4', 'dave', 'APPROVED', 'Thanks!', 12);
    await page.evaluate(() => lens.goFile(lens.files.find(f => f.path === 'src/b.js')));
    await page.waitForFunction(() => document.querySelector('.file.cur')?.dataset.i === '1');
    const top = el => el.evaluate(el => el.getBoundingClientRect().top);
    const stays = async (el, was) => assert.ok(Math.abs(await top(el) - was) < 1, `it moved from ${was} to ${await top(el)}`);
    const file = page.locator('.file[data-i="1"]'), last = page.locator(entries).last();
    let place = await top(file);
    await reviewers({ verdicts: [approves, approved] });
    await pull({ reviewDecision: 'APPROVED' });
    await read(/^Reviewers Hide$/, 'Ready to merge into main');
    await stays(file, place);
    await page.setViewportSize({ width: 1440, height: 400 });
    await last.evaluate(el => el.scrollIntoView({ block: 'start' }));
    await settled(page);
    place = await top(last);
    await reviewers({ verdicts: [approves, asks], commented: [review('R3', 'erin', 'COMMENTED', '', 7)], asked: ['carol'] });
    await pull(blocks);
    await read(/^Reviewers Hide$/, blocked);
    await stays(last, place);

    // Hidden, the card still says how it stands and whether it can be merged, and stays hidden.
    await card.locator('[data-th="fold"]').click();
    const sum = /^Reviewers\s+1 requested changes, 1 approved, 1 commented, waiting for 1\s+Show\s+Requested changes block the merge$/;
    assert.match(await card.innerText(), sum);
    await page.reload();
    await page.waitForSelector('#reviewers .folded .mg');
    assert.match(await card.innerText(), sum);
    await card.locator('[data-th="fold"]').click();
    assert.equal(await rows.count(), 4);

    // When GitHub doesn't say, the ones it named stay. Without any, one line says so.
    await rm(path.join(folder, 'reviewers.json'));
    await read(/^Reviewers GitHub couldn't be read: .* Hide$/, blocked);
    assert.equal(await rows.count(), 4);
    await reviewers({ asked: ['acme/mobile'] });
    await pull({ ...blocks, reviewDecision: 'REVIEW_REQUIRED' });
    await read(/^Reviewers Hide$/, 'Needs an approval');
    assert.deepEqual(await said(), ['Waiting for @acme/mobile']);
    await reviewers({});
    await pull();
    await read(/^Reviewers No one is asked to review$/, 'Ready to merge into main');
    assert.equal(await rows.count(), 0);
  });

  test('its labels and whom it is assigned to are under the line that says who opened it', { timeout: 60_000 }, async t => {
    if (unavailable) return t.skip(unavailable);
    await github({});
    const page = await newPage(browser, server.url, t);
    await page.waitForSelector('[data-th="refresh"]');
    await readAgain(page, 1);
    const line = async part => (await page.locator(`.en.opens ${part}`).innerText()).replace(/\s+/g, ' ');
    const opened = /^@bob opened this pull request [\w ]+ Ask AI Reply GitHub$/;
    assert.match(await line('.en-head'), opened);
    assert.equal(await page.locator('.en-filed').count(), 0, 'without labels and assignees there is no line for them');
    const height = () => page.locator('.en.opens .en-head').evaluate(el => el.offsetHeight), before = await height();
    const label = (name, color, description = null) => ({ name, color, description });
    await pull({ labels: { nodes: [label('bug', 'd73a4a', "Something isn't <b>working</b>"), label('needs "QA"', 'not a colour')] }, assignedActors: { nodes: [{ login: 'bob' }, { login: 'carol' }] } });
    await refresh(page);
    await page.waitForSelector('.en.opens .en-filed');
    assert.equal(await line('.en-filed'), 'Assigned to @bob and you bug needs "QA"');
    assert.match(await line('.en-head'), opened);
    assert.equal(await height(), before, 'the buttons stay in the first line');
    const tags = page.locator('.en.opens .en-filed .tb');
    assert.equal(await tags.first().getAttribute('title'), "Something isn't <b>working</b>");
    assert.equal(await tags.first().locator('.dot').evaluate(dot => getComputedStyle(dot).backgroundColor), 'rgb(215, 58, 74)');
    assert.equal(await tags.nth(1).locator('.dot').count(), 0);
    assert.deepEqual(JSON.parse(await page.evaluate(() => JSON.stringify(lens.state().pull))), { state: 'OPEN', labels: ['bug', 'needs "QA"'], assigned: ['bob', 'carol'], merge: 'Ready to merge into main' });
    await page.locator('[data-ov="toggle"]').click();
    await page.setViewportSize({ width: 560, height: 800 });
    await settled(page);
    assert.equal(await page.evaluate(() => [...document.querySelectorAll('.en.opens .en-head *, .en.opens .en-filed *')].some(el => el.getBoundingClientRect().right > document.querySelector('#conversation .thread').getBoundingClientRect().right)), false, 'nothing sticks out');
    await pull();
  });

  test('the card says what stands in the way of merging, and the reader merges from it', { timeout: 90_000 }, async t => {
    if (unavailable) return t.skip(unavailable);
    await github({ threads: [thread('T1', 'dave', 'src/a.js', 1, false), thread('T2', 'erin', 'src/b.js', 1, false), thread('T3', 'erin', 'src/c.js', 1, true)] });
    await reviewers({ verdicts: [review('R1', 'alice', 'APPROVED', '', 5)] });
    const page = await newPage(browser, server.url, t);
    await page.waitForSelector('[data-th="refresh"]');
    const row = page.locator('#reviewers .mg'), step = row.locator('[data-merge], .out').last();
    const says = async (text, next) => {
      await refresh(page);
      const now = async () => (await row.innerText()).replace(/\s+/g, ' ').trim();
      await waitFor(async () => await now() === [text, next].filter(Boolean).join(' '), { message: `the card does not say "${text}"${next ? ` with ${next}` : ''}` });
    };

    // It conflicts with the newest main, which the clone has. The clone's own branches stay out of it.
    await git('checkout', '-q', '-b', 'newer', 'main');
    for (const name of ['a', 'b', 'c']) await writeFile(path.join(repo, `src/${name}.js`), 'export const other = 1;\n');
    await writeFile(path.join(repo, 'src/fine.js'), '1;\n');
    await git('add', '-A');
    await git('commit', '-qm', 'newer');
    const tip = await git('rev-parse', 'HEAD');
    await git('checkout', '-q', 'feature');
    const refs = await git('for-each-ref');
    await pull({ mergeable: 'CONFLICTING', mergeStateStatus: 'DIRTY', baseRef: { target: { oid: tip } } });
    await says('Conflicts with main in a.js, b.js and c.js', 'Resolve on GitHub');
    assert.equal(await step.getAttribute('href'), 'https://github.com/acme/app/pull/7/conflicts?review-lens=off');
    assert.equal(await git('for-each-ref') + await git('status', '--porcelain'), refs, 'the clone is left as it was');
    await row.locator('a', { hasText: 'b.js' }).click();
    await page.waitForFunction(() => document.querySelector('.file.cur')?.dataset.i === '1');

    // What the rules of its branch ask for; someone who may go around them can.
    const required = (...checks) => ({ commits: { nodes: [{ commit: { statusCheckRollup: { contexts: { nodes: checks.map((name, i) => ({ databaseId: i, name, state: null, isRequired: true })) } } } }] } });
    const resolve = { baseRef: { refUpdateRule: { requiresConversationResolution: true } }, reviewThreads: { nodes: [{ isResolved: false }] } };
    await pull({ mergeStateStatus: 'BLOCKED', reviewDecision: 'REVIEW_REQUIRED' }, { rules: { ...resolve, ...required('unit', 'ui', 'lint', 'docs') } });
    await says('Needs another approval · 2 open threads to resolve · unit, ui and 2 more checks have to pass');
    await row.locator('[data-merge="threads"]').click();
    assert.deepEqual(await page.locator('#threads-list .nl-file').allInnerTexts(), ['src/a.js', 'src/b.js']);
    await page.locator('#threads-close').click();
    await pull({ mergeStateStatus: 'BLOCKED', viewerCanMergeAsAdmin: true });
    await says('The rules of main block the merge', 'Merge anyway');
    await pull({ mergeStateStatus: 'BEHIND' });
    await says('Has to be brought up to date with main', 'Update on GitHub');
    await pull({ isMergeQueueEnabled: true });
    await says('Ready to merge into main through its merge queue', 'Merge on GitHub');
    await pull({ headRefOid: 'f'.repeat(40) });
    await says('Ready to merge into main', 'Update the page');
    await pull({}, { repository: { viewerPermission: 'READ' } });
    await says('Ready to merge into main');
    await pull({ isDraft: true, mergeStateStatus: 'BLOCKED' });
    await refresh(page);
    await waitFor(async () => await row.count() === 0, { message: 'a draft says nothing of merging' });
    assert.equal(await page.locator('#subtitle .pill').innerText(), 'draft');

    // The reader chooses how and in which words. What has changed since they looked stops it, and is said.
    await checks(job('ios', 'COMPLETED', 'FAILURE', 60), job('android', 'COMPLETED', 'SUCCESS', 60));
    await pull({ mergeStateStatus: 'UNSTABLE' });
    await says('Ready to merge into main, though 1 check failed', 'Merge');
    await step.click();
    const dialog = page.locator('#merge-dialog'), title = dialog.locator('#merge-words'), ways = dialog.locator('[data-way]'), act = dialog.locator('[data-mg="merge"]');
    assert.match(await dialog.innerText(), /^Merge into main\s+Merges acme\/app#7 as @carol\.\s+Ready to merge into main, though 1 check failed\.\s+Squash\s+Merge commit\s+Rebase\s+Makes one commit of it on main\./);
    assert.equal(await page.evaluate(() => document.activeElement.dataset.mg), 'close', 'no key merges by accident');
    await title.fill('Retry <once> "more"');
    await ways.nth(1).click();
    assert.deepEqual([await title.inputValue(), await act.innerText()], ['Merge pull request #7 from acme/feature', 'Merge']);
    await ways.nth(2).click();
    assert.deepEqual([await title.count(), await act.innerText()], [0, 'Rebase and merge']);
    await ways.first().click();
    assert.equal(await title.inputValue(), 'Retry <once> "more"', 'the words stay with the way they were written for');
    await pull({ mergeStateStatus: 'BLOCKED', reviewDecision: 'CHANGES_REQUESTED', viewerCanMergeAsAdmin: true });
    await act.click();
    await waitFor(async () => /Requested changes block the merge\. You may merge it all the same\.[\s\S]*Something new stands in the way since you looked\./.test(await dialog.innerText()), { message: 'the dialog does not say what came in between' });
    assert.deepEqual([await title.inputValue(), await act.innerText()], ['Retry <once> "more"', 'Squash and merge anyway']);
    await assert.rejects(readFile(path.join(folder, 'merges')), 'nothing was merged');
    await page.keyboard.press('Escape');
    assert.equal(await dialog.isVisible(), false);
    await pull();
    await says('Ready to merge into main', 'Merge');
    await step.click();
    assert.doesNotMatch(await dialog.innerText(), /block|Something new|Ready/, 'nothing to warn of');
    await dialog.locator('#merge-more').fill('');
    await act.click();
    await waitFor(async () => /^Merged into main by you (?:just now|1 minute ago)$/.test((await row.innerText()).replace(/\s+/g, ' ')), { message: 'the card does not say that it is merged' });
    assert.equal(await dialog.isVisible(), false);
    assert.equal(await page.locator('#subtitle .pill').innerText(), 'merged');
    const { expectedHeadOid, ...sent } = JSON.parse((await readFile(path.join(folder, 'merges'), 'utf8')).trim()).variables.input;
    assert.deepEqual(sent, { pullRequestId: 'PR_7', mergeMethod: 'SQUASH', commitHeadline: 'Retry once (#7)', commitBody: '' });
    assert.equal(expectedHeadOid, await git('rev-parse', 'feature'));
    assert.match(await page.locator('#chat-log').innerText(), /You merged the pull request into main on GitHub/);
    await page.reload();
    await page.waitForSelector('#reviewers [data-check="merged"]');
    assert.equal(await page.locator('#subtitle .pill').innerText(), 'merged', 'a page that opens later hears it too');
    await pull();
    await checks();
  });

  test('a long description shows its start, and hiding the conversation is remembered', { timeout: 60_000 }, async t => {
    if (unavailable) return t.skip(unavailable);
    await github({ body: Array.from({ length: 60 }, (_, i) => `Paragraph ${i}.`).join('\n\n') + ' [The end](https://example.com)', comments: [comment('C1', 'alice', '- See ![shot](https://example.com/a.png)', 6)] });
    const page = await newPage(browser, server.url, t);
    await page.waitForSelector('[data-th="refresh"]');
    await readAgain(page, 2);
    const height = () => page.locator('.en.opens .md').evaluate(md => md.offsetHeight);
    const more = page.locator('[data-th="more"]');
    assert.equal(await more.innerText(), 'Show all');
    assert.equal(await height(), 480);
    await more.click();
    assert.equal(await more.innerText(), 'Show less');
    assert.ok(await height() > 1000);
    await more.click();
    assert.equal(await height(), 480);
    await page.locator('.en.opens .link.out').focus();
    await page.keyboard.press('Tab');
    assert.equal(await page.evaluate(() => document.activeElement.textContent), 'The end');
    assert.equal(await more.innerText(), 'Show less', 'the keyboard does not go where nobody sees it');
    await page.locator('#conversation [data-th="fold"]').click();
    assert.match(await page.locator('#conversation').innerText(), /Show\s+@alice See shot$/, 'folded, it says who spoke last, on one line');
    await page.reload();
    await page.waitForSelector('#conversation .thread.folded [data-th="refresh"]');
    await page.locator('#conversation [data-th="fold"]').click();
    assert.equal(await page.locator(entries).count(), 2);
  });

  test('the top bar says how the checks went, and its menu lists them', { timeout: 60_000 }, async t => {
    if (unavailable) return t.skip(unavailable);
    const page = await newPage(browser, server.url, t);
    await page.waitForSelector('[data-th="refresh"]');
    const button = page.locator('#checks-btn'), rows = page.locator('#checks-menu .check');
    const readChecks = async (label, ...nodes) => {
      await checks(...nodes);
      await refresh(page);
      await waitFor(async () => (await button.innerText()).trim() === label, { message: `the button does not say "${label}"` });
    };
    const said = () => rows.evaluateAll(all => all.map(row => `${row.dataset.check}: ${row.innerText.replace(/\s+/g, ' ').trim()}`));
    assert.equal(await button.isVisible(), false, 'a pull request without checks has no button for them');

    await readChecks('Checks passed', job('ios', 'COMPLETED', 'SUCCESS', 485), job('android', 'COMPLETED', 'SKIPPED', 0));
    assert.equal(await button.getAttribute('title'), 'Checks on GitHub: 1 passed, 1 skipped');
    // What failed comes first, then what isn't done.
    const lint = { context: 'ci/lint', description: '2 errors', state: 'FAILURE', targetUrl: null };
    const started = new Date(Date.now() - 125_000).toISOString();
    await readChecks('2 checks failed', job('ios', 'COMPLETED', 'SUCCESS', 485), job('android', 'COMPLETED', 'FAILURE', 3720), job('watch', 'QUEUED', null, 0),
      job('basket', 'IN_PROGRESS', null, 0, { startedAt: started }), lint);
    await button.click();
    assert.deepEqual(await said(), ['failed: Build / android Failed after 1h 2m', 'failed: ci/lint 2 errors Failed', 'running: Build / basket Running for 2m',
      'queued: Build / watch Queued', 'passed: Build / ios Passed in 8m']);
    assert.match(await page.locator('.checks-head').innerText(), /^2 failed, 1 running, 1 queued, 1 passed\s+Read from GitHub just now\s+GitHub$/);
    assert.equal(await rows.first().getAttribute('href'), 'https://github.com/acme/app/actions/runs/1/job/android');
    assert.equal(await rows.nth(1).evaluate(row => row.tagName), 'DIV', 'a check without an address is no link');
    assert.deepEqual(JSON.parse(await page.evaluate(() => JSON.stringify(lens.state().checks))), { said: '2 failed, 1 running, 1 queued, 1 passed',
      failed: [{ name: 'Build / android', url: 'https://github.com/acme/app/actions/runs/1/job/android' }, { name: 'ci/lint' }] });

    // While the menu is open a check keeps its row, and the keyboard its place, whatever becomes of them.
    await rows.nth(2).focus();
    await readChecks('1 check failed', job('ios', 'COMPLETED', 'SUCCESS', 485), job('android', 'COMPLETED', 'SUCCESS', 60), job('watch', 'IN_PROGRESS', null, 0, { startedAt: started }),
      job('basket', 'COMPLETED', 'SUCCESS', 12), lint);
    assert.deepEqual((await said()).map(row => row.replace(/ (?:Passed|Running|Failed).*/, '')), ['passed: Build / android', 'failed: ci/lint 2 errors', 'passed: Build / basket',
      'running: Build / watch', 'passed: Build / ios']);
    assert.match(await page.evaluate(() => document.activeElement.innerText), /basket\s+Passed in 12s/);
    await page.keyboard.press('Escape');
    assert.equal(await page.locator('#checks-menu').isVisible(), false);
    assert.equal(await page.evaluate(() => document.activeElement.id), 'checks-btn');
    await button.click();
    assert.match((await said())[0], /ci\/lint/, 'opened again, what failed is at the top');

    for (const width of [1440, 1024, 560]) {
      await page.setViewportSize({ width, height: 700 });
      await page.keyboard.press('Escape');
      await button.click();
      await settled(page);
      const fit = await page.evaluate(() => {
        const top = document.querySelector('.top'), menu = document.querySelector('#checks-menu').getBoundingClientRect(), button = document.querySelector('#checks-btn').getBoundingClientRect();
        const title = document.querySelector('.top-title').getBoundingClientRect().width / top.clientWidth;
        return { top: top.scrollWidth <= top.clientWidth, title: title > 0.3 || +title.toFixed(2), button: button.height, below: menu.top > button.bottom,
          inside: menu.left >= 0 && menu.right <= innerWidth && menu.bottom <= innerHeight };
      });
      assert.deepEqual(fit, { top: true, title: true, button: 28, below: true, inside: true }, `at ${width}px`);
    }

    // When GitHub can't be read, the page says so and keeps what it has.
    await page.setViewportSize({ width: 1440, height: 900 });
    await rm(path.join(folder, 'checks.json'));
    await refresh(page);
    await waitFor(async () => /GitHub couldn't be read/.test(await page.locator('.checks-head').innerText()), { message: 'the menu does not say that GitHub could not be read' });
    assert.equal(await rows.count(), 5);
    await readChecks('Checks running', job('ios', 'IN_PROGRESS', null, 0));
    await checks();
    await refresh(page);
    await waitFor(async () => !await button.isVisible(), { message: 'the button is still there without checks' });
    assert.equal(await page.locator('#checks-menu').isVisible(), false, 'its menu goes with it');
  });

  test('a saved page has the description, and a commit its message', { timeout: 60_000 }, async t => {
    if (unavailable) return t.skip(unavailable);
    const saved = async (name, ...change) => {
      const output = path.join(folder, `${name}.html`);
      await runLens(['--repo', repo, ...change, '--no-open', '--top', '0', '-o', output], { env, timeout: 60_000 });
      return newPage(browser, pathToFileURL(output).href, t);
    };
    const pull = await saved('pull', '--pr', '7');
    assert.equal(await pull.locator('#conversation .th-kind').innerText(), 'Description', 'nobody read the comments for it');
    assert.equal(await pull.locator('#checks-btn').isVisible(), false, 'nor the checks, which go out of date');
    assert.equal(await pull.locator('#reviewers').isVisible(), false, 'nor the reviewers');
    assert.match(await pull.locator(entries).innerText(), /@bob\s+opened this pull request\s+GitHub\s+What\s+Adds a retry\./);
    await pull.locator('#conversation [data-th="fold"]').click();
    assert.equal(await pull.locator('#conversation .thread.folded').count(), 1);
    const commit = await saved('commit', 'main...feature', '--no-gh');
    assert.match(await commit.locator('#conversation').innerText(), /^Description\s+Hide\s+A commit message is wrapped by hand\.$/);
  });
});
