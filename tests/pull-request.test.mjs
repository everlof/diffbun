// What a pull request's page shows from GitHub: who reviews it, whether it can be merged and its conversation above the
// files, opened by its description, and its checks in the top bar. gh is a script that answers with what the test wrote,
// so the page is the real one, served and saved, and a merge or a review is posted only there.
import assert from 'node:assert/strict';
import { execFile } from 'node:child_process';
import { chmod, mkdir, mkdtemp, readFile, rm, writeFile } from 'node:fs/promises';
import os from 'node:os';
import path from 'node:path';
import { pathToFileURL } from 'node:url';
import { promisify } from 'node:util';
import { after, before, describe, test } from 'node:test';
import { crowded, launchBrowser, newPage, NO_BROWSER, requireBinary, runLens, settled, startServer, testEnvironment, waitFor } from './helpers.mjs';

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

const POSTED = { data: { addPullRequestReview: { pullRequestReview: { id: 'PRR_1' } }, addPullRequestReviewThread: { thread: { id: 'PRRT_1' } },
  submitPullRequestReview: { pullRequestReview: { id: 'PRR_1', url: 'https://github.com/acme/app/pull/7#pullrequestreview-1' } } } };

describe('a pull request from GitHub', { concurrency: false }, () => {
  let browser, unavailable, folder, repo, env, server, git, github, checks, reviewers, pull, posting;

  before(async () => {
    browser = await launchBrowser();
    if (!browser) { unavailable = NO_BROWSER; return; }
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
    await writeFile(path.join(bin, 'gh'), `#!/bin/sh\ncase "$1" in\n  pr) cat '${folder}/pr.json' ;;\n  api)\n    asked=$(cat)\n    case "$asked" in\n      *mergePullRequest*) printf '%s\\n' "$asked" >> '${folder}/merges'; sleep "$(cat '${folder}/slow')"; cp '${folder}/merged.json' '${folder}/pull.json'; cat '${folder}/merge.json' ;;\n      *mutation*) printf '%s\\n' "$asked" >> '${folder}/posts'; sleep "$(cat '${folder}/slow')"; cat '${folder}/posted.json' ;;\n      *mergeStateStatus*) cat '${folder}/pull.json' ;;\n      *requiresConversationResolution*) cat '${folder}/rules.json' ;;\n      *statusCheckRollup*) cat '${folder}/checks.json' ;;\n      *latestOpinionatedReviews*) cat '${folder}/reviewers.json' ;;\n      *) cat '${folder}/github.json' ;;\n    esac ;;\n  *) exit 1 ;;\nesac\n`);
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
    // What it answers when a review is posted, and how many seconds it takes for that or for a merge.
    posting = async (answer = POSTED, seconds = 0) => {
      await writeFile(path.join(folder, 'posted.json'), JSON.stringify(answer));
      await writeFile(path.join(folder, 'slow'), String(seconds));
    };
    await posting();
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
  const agent = (...args) => runLens(['--session', new URL(server.url).port, ...args], { env, timeout: 60_000 });
  // Clicks where the control is, whether or not it takes clicks.
  const clickAt = async control => {
    const { x, y, width, height } = await control.boundingBox();
    await control.page().mouse.click(x + width / 2, y + height / 2);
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
    // It's asked once more before a question goes, with what the agent may have answered.
    const remove = page.locator('#conversation .en.ask [data-th="delete"]');
    await remove.click();
    assert.equal(await remove.innerText(), 'Delete it?');
    assert.equal(await page.locator(entries).count(), 3);
    await remove.click();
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
    assert.match(await page.locator('#conversation').innerText(), /^Conversation\s+Read from GitHub just now\s+Read GitHub again\s+Hide\s+B\s+@bob\s+opened this pull request\s+[\w ]+\s+GitHub\s+No description\s+Reply or ask…$/, 'without words it still says who opened it');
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
    assert.deepEqual(await crowded(page, '#reviewers, #conversation'), []);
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
    // The bar that says so takes its room from what has scrolled past, and gives it back: the line being read stays.
    const line = () => page.evaluate(() => Math.round(document.querySelector('.file.cur .ln[data-nk="n40"]').getBoundingClientRect().top));
    await page.evaluate(() => { lens.goFile(lens.files[1]); document.querySelector('#main').scrollTop += 100; });
    await settled(page);
    const read = await line();
    await pull({ headRefOid: 'f'.repeat(40) });
    // This server runs in a terminal, where the reader starts it again themselves.
    await says('Ready to merge into main There are newer commits');
    assert.match(await page.locator('#update-bar').innerText(), /newer commits on GitHub \(f{7}\)\. Run review-lens again to see them\.\s+Later$/);
    assert.equal(await line(), read);
    await page.evaluate(() => document.querySelector('[data-update="later"]').click());
    assert.deepEqual([await page.locator('#update-bar').isVisible(), await line()], [false, read]);
    await pull({}, { repository: { viewerPermission: 'READ' } });
    await says('Ready to merge into main');
    await pull({ isDraft: true, mergeStateStatus: 'BLOCKED' });
    await refresh(page);
    await waitFor(async () => await row.count() === 0, { message: 'a draft says nothing of merging' });
    assert.equal(await page.locator('#subtitle .pill').innerText(), 'Draft');

    // The reader chooses how and in which words. What has changed since they looked stops it, and is said.
    await checks(job('ios', 'COMPLETED', 'FAILURE', 60), job('android', 'COMPLETED', 'SUCCESS', 60));
    await pull({ mergeStateStatus: 'UNSTABLE' });
    await says('Ready to merge into main, though 1 check failed', 'Merge');
    await step.click();
    const dialog = page.locator('#merge-dialog'), title = dialog.locator('#merge-words'), ways = dialog.locator('[data-way]'), act = dialog.locator('[data-mg="merge"]');
    assert.match(await dialog.innerText(), /^Merge into main\s+Merges acme\/app#7 as @carol\.\s+Ready to merge into main, though 1 check failed\.\s+Squash\s+Merge commit\s+Rebase\s+Makes one commit of it on main\./);
    assert.equal(await page.evaluate(() => document.activeElement.dataset.mg), 'close', 'no key merges by accident');
    assert.deepEqual(await crowded(page, '#merge-dialog, #reviewers'), []);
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
    await reviewers({ verdicts: [review('R1', 'alice', 'APPROVED', '', 5)], asked: ['dave'] });
    await pull();
    await says('Ready to merge into main', 'Merge');
    assert.match(await page.locator('#reviewers').innerText(), /Waiting for @dave/);
    await step.click();
    assert.doesNotMatch(await dialog.innerText(), /block|Something new|Ready/, 'nothing to warn of');
    await dialog.locator('#merge-more').fill('');
    // While GitHub merges it, neither another way nor closing the dialog and opening it again merges it twice.
    await posting(POSTED, 1.5);
    await act.click();
    await clickAt(ways.nth(2));
    assert.deepEqual([await act.innerText(), await act.isEnabled()], ['Merging…', false]);
    await page.keyboard.press('Escape');
    await step.click();
    assert.deepEqual([await act.innerText(), await act.isEnabled()], ['Merging…', false]);
    await waitFor(async () => /^Merged into main by you (?:just now|1 minute ago)$/.test((await row.innerText()).replace(/\s+/g, ' ')), { message: 'the card does not say that it is merged' });
    assert.equal(await dialog.isVisible(), false);
    assert.equal(await page.locator('#subtitle .pill').innerText(), 'Merged');
    assert.doesNotMatch(await page.locator('#reviewers').innerText(), /Waiting for/, 'nobody waits for a review of what is merged');
    const { expectedHeadOid, ...sent } = JSON.parse((await readFile(path.join(folder, 'merges'), 'utf8')).trim()).variables.input;
    assert.deepEqual(sent, { pullRequestId: 'PR_7', mergeMethod: 'SQUASH', commitHeadline: 'Retry once (#7)', commitBody: '' });
    assert.equal(expectedHeadOid, await git('rev-parse', 'feature'));
    assert.match(await page.locator('#chat-log').innerText(), /You merged the pull request into main on GitHub/);
    await page.reload();
    await page.waitForSelector('#reviewers [data-check="merged"]');
    assert.equal(await page.locator('#subtitle .pill').innerText(), 'Merged', 'a page that opens later hears it too');
    await posting();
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

  test('somebody else\'s pull request can be approved without a draft', { timeout: 60_000 }, async t => {
    if (unavailable) return t.skip(unavailable);
    await github({});
    const page = await newPage(browser, server.url, t);
    await refresh(page);
    const dialog = page.locator('#review-dialog');
    await page.locator('#review-btn').click();
    assert.equal(await page.locator('#review-count').innerText(), '');
    await dialog.locator('[data-ev="APPROVE"]').click();
    await rm(path.join(folder, 'posts'), { force: true });
    await dialog.locator('[data-rv="post"]').click();
    await dialog.waitFor({ state: 'hidden' });
    const sent = (await readFile(path.join(folder, 'posts'), 'utf8')).trim().split('\n').map(line => JSON.parse(line));
    assert.deepEqual(sent.map(({ variables }) => variables.input.event), [undefined, 'APPROVE']);
  });

  test('a review keeps what the reader wrote and chose until it is posted, and is posted once', { timeout: 90_000 }, async t => {
    if (unavailable) return t.skip(unavailable);
    await github({});
    const draft = text => agent('draft', '--path', 'src/b.js', '--line', '4', text);
    await draft('Why 2 here?');
    const page = await newPage(browser, server.url, t);
    const dialog = page.locator('#review-dialog'), post = dialog.locator('[data-rv="post"]');
    const show = () => page.locator('#review-btn').click();
    const kept = async () => [await dialog.locator('#rv-summary').inputValue(), await dialog.locator('#rv-event .on').innerText()];
    await show();
    // With nothing in it, it says what to write, and the keyboard is there. That goes once it was read.
    await dialog.locator('[data-rv-item]').uncheck();
    await post.click();
    await dialog.getByText("There's nothing to post: write a comment or a summary first.", { exact: true }).waitFor();
    assert.equal(await page.evaluate(() => document.activeElement.id), 'rv-summary');
    await page.keyboard.press('Escape');
    await show();
    assert.equal(await dialog.locator('.err').count(), 0);
    await dialog.locator('[data-rv-item]').check();
    await dialog.locator('#rv-summary').fill('Mostly fine.');
    await dialog.locator('[data-ev="REQUEST_CHANGES"]').click();
    assert.deepEqual(await crowded(page, '#review-dialog'), []);
    const closes = [() => page.keyboard.press('Escape'), () => dialog.locator('.drawer-head button').click(), () => dialog.locator('.rv-foot [data-rv="close"]').click(), () => page.mouse.click(4, 4)];
    for (const close of closes) {
      await close();
      assert.equal(await dialog.isVisible(), false);
      await show();
      assert.deepEqual(await kept(), ['Mostly fine.', 'Request changes']);
    }

    // The page behind it gets neither the keys nor the focus.
    await page.keyboard.press('r');
    assert.equal(await page.evaluate(() => lens.state().files.viewed), 0);
    for (let i = 0; i < 9; i++) {
      await page.keyboard.press('Tab');
      assert.ok(await page.evaluate(() => document.activeElement === document.body || document.activeElement.closest('dialog')), 'Tab stays in the dialog');
    }

    // GitHub refuses it once the reader has closed it: they hear so, and can post it again.
    await posting({ errors: [{ message: 'Something went wrong' }] }, 1.5);
    await post.click();
    await page.keyboard.press('Escape');
    await page.locator('#toast', { hasText: 'Something went wrong' }).waitFor();
    await show();
    assert.match(await dialog.locator('.err').innerText(), /Something went wrong/);
    assert.deepEqual(await kept(), ['Mostly fine.', 'Request changes']);

    // The draft has changed since the dialog showed it: it shows the new one, and then posts that.
    await posting(POSTED, 0.5);
    await draft('Why not 1?');
    await page.waitForFunction(() => lens.threads.some(t => t.draft && t.draft.body === 'Why not 1?'));
    await post.click();
    await dialog.locator('.err', { hasText: 'changed since' }).waitFor();
    assert.match(await dialog.locator('.rv-item').innerText(), /Why not 1\?/);
    await rm(path.join(folder, 'posts'));
    await post.click();
    await clickAt(dialog.locator('[data-ev="APPROVE"]'));
    assert.deepEqual([await post.innerText(), await post.isEnabled()], ['Posting…', false]);
    await dialog.waitFor({ state: 'hidden' });
    const sent = (await readFile(path.join(folder, 'posts'), 'utf8')).trim().split('\n').map(line => JSON.parse(line));
    assert.deepEqual(sent.map(({ query }) => /\b(\w+)\(input/.exec(query)[1]), ['addPullRequestReview', 'addPullRequestReviewThread', 'submitPullRequestReview']);
    assert.equal(sent[1].variables.input.body, 'Why not 1?');
    assert.equal(sent[2].variables.input.event, 'REQUEST_CHANGES');
    await posting();
  });

  test('a reply waits where it was written, and a comment goes after the draft that is there', { timeout: 60_000 }, async t => {
    if (unavailable) return t.skip(unavailable);
    await github({ threads: [thread('T1', 'dave', 'src/a.js', 1, false), thread('T2', 'erin', 'docs/gone.md', 3, false)] });
    const page = await newPage(browser, server.url, t);
    const reply = page.locator('.file[data-i="0"] .thread.gh'), act = name => reply.locator(`[data-th="${name}"]`), box = page.locator('.note.composer textarea');
    const line = n => page.locator(`.file[data-i="0"] .ln.n[data-nk="n${n}"]`);
    const draftAt = n => page.evaluate(n => lens.threads.find(t => t.path === 'src/a.js' && t.line === n).draft, n);
    await refresh(page);
    await act('compose').click();
    await box.fill('A long reply.');
    await line(7).click();
    assert.deepEqual([await act('compose').innerText(), await box.inputValue()], ['Go on writing…', '']);
    await page.reload();
    await act('compose').click();
    assert.equal(await box.inputValue(), 'A long reply.');
    await act('fold').click();
    assert.equal(await page.locator('.file[data-i="0"] .thread.gh.folded').count(), 1, 'a thread that is written in can be hidden');
    await act('fold').click();

    // The agent's draft resolves the thread, and so does what the reader makes of it.
    await agent('draft', await reply.getAttribute('data-thread'), 'Fixed.', '--resolve');
    await line(4).click();
    await box.fill('A note at line 4.');
    await act('edit-draft').click();
    assert.equal(await box.inputValue(), 'Fixed.', 'each box has its own words');
    await box.fill('Fixed, thanks.');
    await box.press('Meta+Enter');
    await waitFor(async () => (await draftAt(1)).body === 'Fixed, thanks.', { message: 'the edited draft was not kept' });
    await act('compose').click();
    await box.press('Meta+Enter');
    await waitFor(async () => await box.count() === 0, { message: 'the reply was not kept' });
    const { body, resolve } = await draftAt(1);
    assert.deepEqual({ body, resolve }, { body: 'Fixed, thanks.\n\nA long reply.', resolve: true });
    await agent('draft', '--path', 'src/a.js', '--line', '7', 'One.');
    await line(7).click();
    await box.fill('Two.');
    await page.locator('[data-cmp="draft"]').click();
    await waitFor(async () => (await draftAt(7)).body === 'One.\n\nTwo.', { message: 'the comment did not go after the draft' });

    // A thread whose file isn't in the change can't be shown, and the reader and the agent hear it.
    await page.locator('#threads-btn').click();
    await page.locator('#threads-list .tl-item', { hasText: 'Line 3' }).click();
    await page.locator('#toast', { hasText: "docs/gone.md isn't in this change" }).waitFor();
    await page.evaluate(() => { window.open = address => { window.opened = address; }; });
    await page.locator('#toast button', { hasText: 'See it on GitHub' }).click();
    assert.equal(await page.evaluate(() => window.opened), 'https://github.com/acme/app/pull/7?review-lens=off#T2-1');
    const went = await page.evaluate(() => lens.run({ do: 'goto', thread: lens.threads.find(t => t.path === 'docs/gone.md').id }));
    assert.match(went.error, /can't be shown/);
  });

  test('a suggestion shows the lines it replaces, also when those have changed since', { timeout: 60_000 }, async t => {
    if (unavailable) return t.skip(unavailable);
    const now = thread('T7', 'dave', 'src/a.js', 1, false), then = thread('T8', 'dave', 'src/a.js', null, false);
    now.comments.nodes[0].body = 'Shorter:\r\n```suggestion\r\nexport const v0 = 3;\r\n```';
    Object.assign(then, { isOutdated: true, originalStartLine: 11, originalLine: 12 });
    Object.assign(then.comments.nodes[0], { outdated: true, body: 'One will do:\n```suggestion\nconst both = 1;\n```',
      diffHunk: ['@@ -5,2 +5,8 @@', ' const a = 1;', '-const gone = 1;', ...Array.from({ length: 7 }, (_, i) => `+const c${i} = ${i};`)].join('\n') });
    await github({ threads: [now, then] });
    const page = await newPage(browser, server.url, t);
    await refresh(page);
    await page.locator('.sugg').nth(1).waitFor();
    const rows = text => page.locator('.thread.gh', { hasText: text }).evaluate(el => ['.th-code > pre span', '.sugg .sg-d', '.sugg .sg-a']
      .map(s => [...el.querySelectorAll(s)].map(x => x.textContent.trim())));
    assert.deepEqual(await rows('Shorter:'), [[], ['−export const v0 = 2;'], ['+export const v0 = 3;']]);
    assert.deepEqual(await rows('One will do:'), [['+const c3 = 3;', '+const c4 = 4;', '+const c5 = 5;', '+const c6 = 6;'],
      ['−const c5 = 5;', '−const c6 = 6;'], ['+const both = 1;']]);
    assert.equal(await page.locator('.th-code summary').innerText(), '5 lines above');
  });

  test('what is being written outlives the server and a new commit, which a draft at changed lines does not follow', { timeout: 90_000 }, async t => {
    if (unavailable) return t.skip(unavailable);
    await github({ threads: [thread('T3', 'dave', 'src/b.js', 1, false)] });
    await agent('draft', '--path', 'src/c.js', '--line', '4', 'Why 2 here?');
    const page = await newPage(browser, server.url, t);
    const reply = page.locator('.file', { hasText: 'b.js' }).locator('.thread.gh'), box = page.locator('.note.composer textarea'), chat = page.locator('#chat-input');
    const again = async () => {
      await server.stop();
      server = await startServer(repo, folder, { change: ['--pr', '7'], env, port: new URL(server.url).port });
    };
    await refresh(page);
    await page.evaluate(() => lens.goFile(lens.findFile('src/b.js')));
    await reply.locator('[data-th="compose"]').click();
    await box.fill('Still writing.');
    await chat.fill('Not sent yet.');
    const before = await reply.getAttribute('data-thread');
    await again();
    await waitFor(async () => await reply.getAttribute('data-thread') !== before, { timeout: 20_000, message: 'the tab did not find the server again' });
    assert.equal(await box.inputValue(), 'Still writing.', 'the reader writes on in the same thread');
    await page.locator('#review-btn').click();
    await page.locator('#rv-summary').fill('Not posted yet.');
    await page.keyboard.press('Escape');

    const file = path.join(repo, 'src/c.js'), pr = JSON.parse(await readFile(path.join(folder, 'pr.json'), 'utf8'));
    await writeFile(file, (await readFile(file, 'utf8')).replace('v3 = 2;', 'v3 = 77;'));
    await writeFile(path.join(repo, 'Makefile'), 'all:\n\techo one\n');
    await git('add', '-A');
    await git('commit', '-qm', 'Another value');
    await writeFile(path.join(folder, 'pr.json'), JSON.stringify({ ...pr, headRefOid: await git('rev-parse', 'HEAD') }));
    await again();
    await page.waitForFunction(() => typeof lens !== 'undefined' && lens.files.some(f => f.path === 'Makefile'), null, { timeout: 20_000 });
    assert.equal(await chat.inputValue(), 'Not sent yet.');
    await page.evaluate(() => lens.goFile(lens.findFile('src/b.js')));
    await reply.locator('[data-th="compose"]').click();
    assert.equal(await box.inputValue(), 'Still writing.');

    // Line 4 of c.js is other code now.
    await page.locator('#review-btn').click();
    assert.equal(await page.locator('#rv-summary').inputValue(), 'Not posted yet.');
    const item = page.locator('.rv-item', { hasText: 'Why 2 here?' }), tick = item.locator('input');
    assert.match(await item.innerText(), /src\/c\.js:4\s+Its lines changed/);
    assert.deepEqual([await tick.isChecked(), await tick.isEnabled()], [false, false]);
    await item.locator('.tb.warn').hover();
    await page.locator('#review-dialog #tip', { hasText: 'A later commit changed them' }).waitFor();
    await page.keyboard.press('Escape');

    await agent('say', 'See `Makefile:2`, and not `localhost:80`.');
    const link = page.locator('#chat-log .msg.agent .body a');
    await link.waitFor();
    assert.equal(await link.innerText(), 'Makefile:2', 'a file without an extension is linked by its line');
  });
});
