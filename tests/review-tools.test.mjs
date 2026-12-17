import assert from 'node:assert/strict';
import {execFile} from 'node:child_process';
import {after, before, test} from 'node:test';
import {mkdtemp, mkdir, writeFile, rm} from 'node:fs/promises';
import os from 'node:os';
import path from 'node:path';
import {pathToFileURL} from 'node:url';
import {promisify} from 'node:util';
import {chromium} from 'playwright';
import {assertCardGeometry, newPage, runLens, testEnvironment} from './helpers.mjs';
const exec = promisify(execFile);
let browser, unavailable, folder, report;
const svg = '<svg xmlns="http://www.w3.org/2000/svg" width="400" height="200"><rect width="200" height="200" fill="red"/><rect x="200" width="200" height="200" fill="blue"/></svg>';
before(async () => {
  try { browser=await chromium.launch({channel:'chrome',headless:true}); }
  catch (error) { if (!/not found|Executable doesn't exist/.test(error.message)) throw error; unavailable='Google Chrome is not installed';return; }
  folder=await mkdtemp(path.join(os.tmpdir(),'review-lens-tools-'));const repo=path.join(folder,'repo');await mkdir(repo);
  const git=(...args)=>exec('git',['-C',repo,...args]);
  const write=async files=>{ for(const [name,text] of Object.entries(files)) await writeFile(path.join(repo,name),text); };
  await git('init','-q','-b','main');
  await write({
    'app.kt':'fun run() {\n    val greeting = hello(user)\n    return save(result)\n}\n',
    'spacing.kt':'val n  =  2\nval message = "a b"\n',
    'newline.txt':'value',
    'from.kt':'// source\nval retryLimit = 200\n',
    'to.kt':'// destination\n',
    'readme.md':'# Before\n\n| Name | Value |\n| --- | --- |\n| Size | Small |\n',
    'settings.json':'{"id":9007199254740992,"items":[1,2],"same":1}',
    'package-lock.json':'{"lockfileVersion":3,"packages":{"node_modules/pkg":{"version":"1.0.0"}}}',
    'image.svg':svg,
  });
  await git('add','-A');await git('-c','user.name=Review Test','-c','user.email=test@example.invalid','-c','commit.gpgsign=false','commit','-qm','Before');
  await write({
    'app.kt':'fun run() {\n    audit(user)\n    val greeting = hello(account)\n    return save(updated)\n}\n',
    'spacing.kt':'val n=2\nval message = "ab"\t  \n',
    'newline.txt':'value\n',
    'from.kt':'// source\n',
    'to.kt':'// destination\nval retryLimit = 201\n',
    'readme.md':'# After\n\n| Name | Value |\n| --- | --- |\n| Size | Large |\n\n<script>parent.previewEscaped=true</script>\n<img src="https://preview-invalid.example/pixel" onerror="parent.previewEscaped=true">\n[Bad](javascript:alert(1))\n',
    'settings.json':'{"same":1,"items":[2,1],"id":9007199254740993}',
    'package-lock.json':'{"lockfileVersion":3,"packages":{"node_modules/pkg":{"version":"2.0.0"},"node_modules/added":{"version":"1.0.0"}}}',
    'image.svg':'<!-- identical pixels -->'+svg,
    'broken.png':'not an image',
    'unknown.bin':Buffer.from([0,1,2]),
  });
  const output=path.join(folder,'report.html');
  await runLens(['--repo',repo,'--worktree','--no-renames','--no-gh','--no-open','--top','0','-o',output],{env:testEnvironment(path.join(folder,'cache'))});
  report=pathToFileURL(output).href;
}, {timeout:30000});
after(async()=>{ await browser?.close();if(folder) await rm(folder,{recursive:true,force:true}); });
async function card(page,name) {
  const id=await page.evaluate(name=>{const f=lens.files.find(f=>f.path===name);lens.goFile(f);return f.i;},name);
  const result=page.locator(`#file-${id}`);await result.locator('.fi').waitFor();return result;
}
async function imageCard(page) {
  const result=await card(page,'image.svg');await result.locator('.ic-status').waitFor({state:'attached'});
  await page.waitForFunction(()=>[...document.querySelectorAll('.ic-status')].every(el=>el.textContent!=='Loading preview…'));return result;
}
const pixel=(canvas,x,y)=>canvas.evaluate((c,[x,y])=>[...c.getContext('2d').getImageData(Math.floor(c.width*x),Math.floor(c.height*y),1,1).data],[x,y]);

test('split view pairs matching edits and leaves an insertion in its own row', async t=>{
  if(unavailable)return t.skip(unavailable);const page=await newPage(browser,report,t);
  await page.evaluate(()=>lens.run({do:'set',view:'split'}));const f=await card(page,'app.kt');
  const rows=await f.locator('.r2').evaluateAll(rows=>rows.map(row=>[...row.querySelectorAll('.cd')].map(cell=>cell.textContent)));
  assert.ok(rows.some(([old,current])=>old===''&&current.includes('audit(user)')));
  assert.ok(rows.some(([old,current])=>old.includes('hello(user)')&&current.includes('hello(account)')));
  assert.ok(rows.some(([old,current])=>old.includes('save(result)')&&current.includes('save(updated)')));
  await assertCardGeometry(page);
});
test('whitespace folds preserve literal changes, invisibles preserve copied text, and EOF markers survive', async t=>{
  if(unavailable)return t.skip(unavailable);const page=await newPage(browser,report,t);
  let f=await card(page,'spacing.kt');await page.locator('#whitespace-btn').click();
  assert.ok(await f.locator('.fold').filter({hasText:'Whitespace-only'}).count());
  assert.match(await f.locator('.fi').textContent(),/val message = "ab"/);
  await page.locator('#invisibles-btn').click();
  const code=f.locator('.r.a .cd').filter({hasText:'val message'});
  assert.equal(await code.textContent(),'val message = "ab"\t  ');
  assert.equal(await code.locator('.ws-trail').count(),3);
  assert.ok(await code.locator('.ws-tab').count());
  await page.evaluate(()=>lens.run({do:'set',hideWhitespace:false,showWhitespace:false}));
  assert.equal(await f.locator('.fold').filter({hasText:'Whitespace-only'}).count(),0);
  assert.equal(await f.locator('.ws-tab').count(),0);
  f=await card(page,'newline.txt');assert.equal(await f.locator('.eof-marker').count(),1);
  await assertCardGeometry(page);
});
test('edited move links reveal the counterpart and retain high heuristic scores', async t=>{
  if(unavailable)return t.skip(unavailable);const page=await newPage(browser,report,t);
  const f=await card(page,'to.kt');const link=f.getByRole('button',{name:/Moved with edits from from.kt:2/});
  assert.equal(await link.count(),1);
  const score=await page.evaluate(()=>lens.files.find(f=>f.path==='to.kt').changed.find(l=>l.x.includes('retryLimit')).h);
  assert.ok(score>=55);
  await link.click();assert.match(await page.locator('.r.cur, .r2.cur').textContent(),/200/);
  await assertCardGeometry(page);
});
test('Markdown tables render offline without active HTML or network requests', async t=>{
  if(unavailable)return t.skip(unavailable);const page=await newPage(browser,report,t);await page.context().setOffline(true);
  const requests=[];page.on('request',r=>{if(/^https?:/.test(r.url()))requests.push(r.url());});
  const f=await card(page,'readme.md');await f.locator('[data-markdown="new"] table').waitFor();
  assert.match(await f.locator('[data-markdown="old"] table').textContent(),/Small/);
  assert.match(await f.locator('[data-markdown="new"] table').textContent(),/Large/);
  assert.equal(await f.locator('.markdown-body script, .markdown-body img, .markdown-body [onerror], .markdown-body a[href^="javascript:"]').count(),0);
  assert.equal(await page.evaluate(()=>window.previewEscaped),undefined);assert.deepEqual(requests,[]);
  assert.ok(await f.locator('.r, .r2').count()>0);await assertCardGeometry(page);
});
test('JSON and dependency summaries preserve values beside their source diffs', async t=>{
  if(unavailable)return t.skip(unavailable);const page=await newPage(browser,report,t);
  let f=await card(page,'settings.json');const rows=await f.locator('.format-table tbody tr').allTextContents();
  assert.equal(rows.length,3);assert.ok(rows.some(row=>row.includes('/id')&&row.includes('9007199254740993')));
  assert.ok(rows.some(row=>row.includes('/items/0')));
  f=await card(page,'package-lock.json');assert.match(await f.locator('.format-table').textContent(),/pkg1.0.02.0.0/);
  assert.match(await f.locator('.format-table').textContent(),/addedAbsent1.0.0/);
  assert.ok(await f.locator('.r, .r2').count()>0);await assertCardGeometry(page);
});
test('image native size, shared panning, backgrounds and zoom survive rerendering', async t=>{
  if(unavailable)return t.skip(unavailable);const page=await newPage(browser,report,t);let f=await imageCard(page);
  const zoom=()=>f.locator('.ic-zoom-level').textContent();
  await f.locator('.ic-zoom-level').click();assert.equal(await zoom(),'100%');
  const dimensions=await f.locator('canvas').evaluate(canvas=>{const {data,width,height}=canvas.getContext('2d').getImageData(0,0,canvas.width,canvas.height);let first=width,last=0;for(let x=0;x<width;x++)if(data[(Math.floor(height/2)*width+x)*4+3]){first=Math.min(first,x);last=x;}return last-first+1;});
  assert.equal(dimensions,400);
  await f.getByRole('button',{name:'Side by side'}).click();for(let i=0;i<2;i++)await f.getByRole('button',{name:'Zoom in'}).click();assert.equal(await zoom(),'400%');
  await f.getByRole('button',{name:'Black background'}).click();assert.equal(await f.locator('.ic-paper').first().evaluate(p=>getComputedStyle(p).backgroundColor),'rgb(0, 0, 0)');
  // Zoomed past the panel, dragging pans both versions together.
  const canvas=f.locator('canvas');const box=await canvas.boundingBox();
  const before=await pixel(canvas,0.25,0.5);await page.mouse.move(box.x+box.width*.25,box.y+box.height*.5);await page.mouse.down();await page.mouse.move(box.x+box.width*.25+150,box.y+box.height*.5,{steps:5});await page.mouse.up();
  const left=await pixel(canvas,0.25,0.5),right=await pixel(canvas,0.75,0.5);assert.notDeepEqual(left,before);assert.deepEqual(left,right);
  await page.evaluate(()=>lens.renderCard(lens.files.find(f=>f.path==='image.svg')));f=await imageCard(page);
  assert.equal(await zoom(),'400%');assert.equal(await f.getByRole('button',{name:'Black background'}).getAttribute('aria-pressed'),'true');
  await f.locator('canvas').dispatchEvent('wheel',{ctrlKey:true,deltaY:-100});
  const zoomed=await zoom();assert.ok(parseInt(zoomed)>400,`Ctrl-wheel zooms in, to ${zoomed}`);
  await page.evaluate(()=>lens.renderCard(lens.files.find(f=>f.path==='image.svg')));f=await imageCard(page);
  assert.equal(await zoom(),zoomed);
  await f.locator('.ic-zoom-level').click();assert.equal(await zoom(),'Fit');await assertCardGeometry(page);
});
test('unsupported formats and decoding failures have readable preview explanations', async t=>{
  if(unavailable)return t.skip(unavailable);const page=await newPage(browser,report,t);
  let f=await card(page,'unknown.bin');assert.match(await f.locator('.binary').textContent(),/No preview renderer/);
  f=await card(page,'broken.png');await f.locator('.ic-status').waitFor({state:'attached'});await page.waitForFunction(()=>[...document.querySelectorAll('.ic-status')].every(el=>el.textContent!=='Loading preview…'));
  assert.match(await f.locator('.ic-status').textContent(),/After:/);assert.equal(await f.getByLabel('Comparison mode').isVisible(),false);
});
