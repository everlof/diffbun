import assert from 'node:assert/strict';
import {execFile} from 'node:child_process';
import {after, before, test} from 'node:test';
import {mkdtemp, mkdir, writeFile, rm} from 'node:fs/promises';
import os from 'node:os';
import path from 'node:path';
import {pathToFileURL} from 'node:url';
import {promisify} from 'node:util';
import {assertCardGeometry, launchBrowser, newPage, NO_BROWSER, runLens, testEnvironment} from './helpers.mjs';
const exec = promisify(execFile);
let browser, unavailable, folder, report;
const svg = '<svg xmlns="http://www.w3.org/2000/svg" width="400" height="200"><rect width="200" height="200" fill="red"/><rect x="200" width="200" height="200" fill="blue"/></svg>';
// Bytes that don't repeat, so that what lines up is what was kept.
const noise = (n, seed) => Buffer.from(Array.from({length: n}, () => (seed = (seed * 1103515245 + 12345) >>> 0) >>> 24));
const firmware = noise(512, 1);
const hex = text => Buffer.from(text.replace(/ /g, ''), 'hex');
// More values than the tree shows of an object, and more items than it compares each with each.
const long = (n, value, indent) => JSON.stringify(Object.fromEntries(Array.from({length: n}, (_, i) => ['text' + i, value(i)])), null, indent);
const rolling = from => JSON.stringify(Array.from({length: 1100}, (_, i) => 'Entry ' + (i + from)), null, 1);
before(async () => {
  browser=await launchBrowser();
  if(!browser){unavailable=NO_BROWSER;return;}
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
    'flags.json':'{"version":1,"flags":{"dark":{"on":true,"owners":["design"]},"search":{"on":true}},"regions":["eu"]}',
    'strings.json':long(600,i=>'Value '+i,1),
    'rewritten.json':long(600,i=>i),
    'rolling.json':rolling(0),
    'guide.md':'\ufeff---\ntitle: Guide\n---\n\n# Guide\n\n3. Third\n',
    'package-lock.json':'{"lockfileVersion":3,"packages":{"node_modules/pkg":{"version":"1.0.0"}}}',
    'image.svg':svg,
    'firmware.bin':firmware,
    // {"n":1,"tags":["x"],"blob":<0102>}
    'profile.msgpack':hex('83 a1 6e 01 a4 74 61 67 73 91 a1 78 a4 62 6c 6f 62 c4 02 01 02'),
    // {"a":"b"}, with no zero byte: git diffs it as text
    'tiny.msgpack':hex('81 a1 61 a1 62'),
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
    'flags.json':'{"version":2,"flags":{"dark":{"on":true,"owners":["design"]},"search":{"on":false},"replies":{"on":false}},"regions":["eu","us"]}',
    'fixture.json':'[{"name":"a","profile":{"level":"INFO"}},{"name":"b","profile":{"level":"DEBUG"}}]\n',
    'strings.json':long(600,i=>i===570?'New value':'Value '+i,1),
    'rewritten.json':long(600,i=>-1-i),
    'rolling.json':rolling(1),
    'guide.md':'\ufeff---\ntitle: Full guide\n---\n\n# Guide\n\n3. Third\n4. About 10<sup>6</sup> rows\n',
    'package-lock.json':'{"lockfileVersion":3,"packages":{"node_modules/pkg":{"version":"2.0.0"},"node_modules/added":{"version":"1.0.0"}}}',
    'image.svg':'<!-- identical pixels -->'+svg,
    'broken.png':'not an image',
    'unknown.bin':Buffer.from([0,1,2]),
    // Four bytes changed in place in the second row, and three put in at 0x180
    'firmware.bin':Buffer.concat([firmware.subarray(0,16),hex('deadbeef'),firmware.subarray(20,0x180),hex('010203'),firmware.subarray(0x180)]),
    // The keys in another order, n written in 16 bits, a tag added and a byte of blob changed
    'profile.msgpack':hex('83 a4 74 61 67 73 92 a1 78 a1 79 a1 6e cd 00 01 a4 62 6c 6f 62 c4 02 01 03'),
    'tiny.msgpack':hex('81 a1 61 a1 63'),
    'bad.msgpack':hex('c1'),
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
  await link.click();assert.match(await page.locator('.file :is(.r, .r2)[aria-current]').textContent(),/200/);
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
test('JSON shows as a table, as a tree folded where nothing changed, or as its source diff alone', async t=>{
  if(unavailable)return t.skip(unavailable);const page=await newPage(browser,report,t);
  let f=await card(page,'flags.json');const row=id=>f.locator(`.jt-r[data-id="${id}"]`);
  await f.getByRole('button',{name:'Tree'}).click();assert.equal(await page.evaluate(()=>lens.S.jsonView),'tree');
  assert.match(await row('/version').getAttribute('class'),/\bmod\b/);assert.match(await row('/version').textContent(),/1→2/);
  // What didn't change is folded, with what it holds on its line; what changed is open.
  assert.equal(await row('/flags/dark').getAttribute('aria-expanded'),'false');assert.match(await row('/flags/dark').textContent(),/on: true/);
  assert.equal(await row('/flags/search').getAttribute('aria-expanded'),'true');assert.match(await row('/flags/search/on').getAttribute('class'),/\bmod\b/);
  assert.match(await row('/flags/replies').getAttribute('class'),/\badd\b/);assert.match(await row('/regions/>1').textContent(),/"us"/);
  await row('/flags/dark').click();assert.equal(await row('/flags/dark').getAttribute('aria-expanded'),'true');assert.equal(await row('/flags/dark/on').count(),1);
  // By keyboard: left folds, down goes to the next row; one row at a time is in the tab order.
  await row('/flags/dark').focus();await page.keyboard.press('ArrowLeft');assert.equal(await row('/flags/dark').getAttribute('aria-expanded'),'false');
  await page.keyboard.press('ArrowDown');assert.equal(await page.evaluate(()=>document.activeElement.dataset.id),'/flags/search');
  assert.equal(await f.locator('.jt-r[tabindex="0"]').count(),1);
  await page.evaluate(()=>lens.renderCard(lens.files.find(f=>f.path==='flags.json')));f=await card(page,'flags.json');
  assert.equal(await row('/flags/dark').getAttribute('aria-expanded'),'false','a card drawn again keeps its tree as it was');
  // The choice goes for every JSON file. An item moved in an array is one taken out and one put in.
  f=await card(page,'settings.json');assert.match(await row('/id').textContent(),/9007199254740992→9007199254740993/);
  assert.match(await row('/items/>0').getAttribute('class'),/\badd\b/);assert.match(await row('/items/1>').getAttribute('class'),/\bdel\b/);
  // In an added file every value would be marked: the note says so once.
  f=await card(page,'fixture.json');assert.equal(await f.locator('.jt-r.add').count(),0);assert.match(await f.locator('.format-note').textContent(),/Added file/);
  await f.getByRole('button',{name:'Table'}).click();assert.deepEqual(await f.locator('.format-table th[scope="col"], .format-table thead th').allTextContents(),['Path','After']);
  await f.getByRole('button',{name:'Raw'}).click();assert.equal(await f.locator('.format-table, .jt, .format-note').count(),0);assert.ok(await f.locator('.r').count()>0);
  f=await card(page,'flags.json');assert.equal(await f.locator('.formatted-diff [aria-pressed="true"]').textContent(),'Raw');
  assert.equal(await page.evaluate(()=>lens.run({do:'set',jsonView:'table'})).then(r=>r.ok),true);assert.equal(await f.locator('.format-table').count(),1);
  f=await card(page,'readme.md');await f.getByRole('button',{name:'Raw'}).click();assert.equal(await f.locator('.markdown-body').count(),0);
  await f.getByRole('button',{name:'Rendered'}).click();await f.locator('[data-markdown="new"] table').waitFor();
  await assertCardGeometry(page);
});
test('a long object shows what changed in it, and a long array that moved up by one shows the two ends that changed', async t=>{
  if(unavailable)return t.skip(unavailable);const page=await newPage(browser,report,t);
  await page.evaluate(()=>lens.run({do:'set',jsonView:'tree'}));
  let f=await card(page,'strings.json');
  assert.deepEqual(await f.locator('.jt-r.mod').allTextContents(),['~text570:"Value 570"→"New value"']);
  assert.deepEqual(await f.locator('.jt-more').allTextContents(),['74 more','26 more']);
  assert.equal(await f.locator('.jt-r:not(.jt-more)').count(),500);
  f=await card(page,'rewritten.json');assert.deepEqual(await f.locator('.jt-more').allTextContents(),['100 more, with 100 changes']);
  f=await card(page,'rolling.json');
  assert.deepEqual(await f.locator('.jt-r.add, .jt-r.del, .jt-r.mod').allTextContents(),['−0:"Entry 0"','+1099:"Entry 1100"']);
  await assertCardGeometry(page);
});
test('the keyboard stays on the button that drew a preview again', async t=>{
  if(unavailable)return t.skip(unavailable);const page=await newPage(browser,report,t);
  const f=await card(page,'flags.json'),press=async name=>{ await f.getByRole('button',{name}).focus();await page.keyboard.press('Enter');return page.evaluate(()=>document.activeElement.textContent); };
  assert.equal(await press('Tree'),'Tree');assert.equal(await press('Collapse all'),'Expand all');assert.equal(await press('Raw'),'Raw');
});
test('Markdown keeps its title, front matter, list numbers and superscripts', async t=>{
  if(unavailable)return t.skip(unavailable);const page=await newPage(browser,report,t);
  const f=await card(page,'guide.md'),body=f.locator('[data-markdown="new"]');await body.locator('li').first().waitFor();
  assert.equal(await body.locator('pre').textContent(),'title: Full guide');
  assert.deepEqual(await body.locator('h1, h2').allTextContents(),['Guide']);
  assert.equal(await body.locator('ol').evaluate(list=>list.start),3);assert.equal(await body.locator('sup').textContent(),'6');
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
test('binary files show their bytes as xxd does, lined up and folded where nothing changed', async t=>{
  if(unavailable)return t.skip(unavailable);const page=await newPage(browser,report,t);
  let f=await card(page,'unknown.bin');assert.equal(await f.locator('.formatted-diff .seg').count(),0,'one view is no choice');
  assert.equal(await f.locator('.format-note').textContent(),'Added file: 3 bytes.');
  assert.deepEqual(await f.locator('.hx-r').allTextContents(),['000000000001 02...']);
  f=await card(page,'firmware.bin');
  assert.equal(await f.locator('.format-note').textContent(),'512 → 515 bytes: 4 removed and 7 added, in 2 places. What didn’t change is folded.');
  // The bytes changed in place show before and after at the same offset; the three put in show once, and the rows after
  // them that only moved are not marked.
  assert.deepEqual(await f.locator('.hx-r.del .hx-o').allTextContents(),['00000010']);
  assert.deepEqual(await f.locator('.hx-r.add .hx-o').allTextContents(),['00000010','00000180']);
  assert.deepEqual(await f.locator('.hx-r.add .hx-h i').allTextContents(),['dead','beef','0102','03']);
  assert.deepEqual(await f.locator('.hx-fold').allTextContents(),['Show 288 bytes that didn’t change','Show 83 bytes that didn’t change']);
  const rows=await f.locator('.hx-r').count();await f.locator('.hx-fold').first().click();
  assert.equal(await f.locator('.hx-r').count(),rows+18);assert.equal(await f.locator('.hx-fold').count(),1);
  await page.evaluate(()=>lens.renderCard(lens.files.find(f=>f.path==='firmware.bin')));f=await card(page,'firmware.bin');
  assert.equal(await f.locator('.hx-r').count(),rows+18,'a card drawn again keeps what was unfolded');
  await assertCardGeometry(page);
});
test('MessagePack shows as a table, as a tree or as its bytes, by its values and not their encoding', async t=>{
  if(unavailable)return t.skip(unavailable);const page=await newPage(browser,report,t);
  let f=await card(page,'profile.msgpack');const row=id=>f.locator(`.jt-r[data-id="${id}"]`);
  assert.deepEqual(await f.locator('.format-table tbody th').allTextContents(),['/blob','/tags/1'],'key order and an integer\'s width are not changes');
  assert.deepEqual(await f.locator('.format-table tbody tr').first().locator('td').allTextContents(),['<0102>','<0103>']);
  await f.getByRole('button',{name:'Tree'}).click();assert.equal(await page.evaluate(()=>lens.S.msgpackView),'tree');
  assert.match(await row('/blob').getAttribute('class'),/\bmod\b/);assert.match(await row('/blob').textContent(),/<0102>→<0103>/);
  assert.match(await row('/tags/>1').getAttribute('class'),/\badd\b/);assert.equal(await row('/n').getAttribute('class'),'jt-r');
  await f.getByRole('button',{name:'Hex'}).click();assert.equal(await page.evaluate(()=>lens.S.msgpackView),'hex');
  assert.match(await f.locator('.format-note').textContent(),/^21 → 25 bytes/);assert.ok(await f.locator('.hx-r.add').count()>0);
  assert.equal(await page.evaluate(()=>lens.run({do:'set',msgpackView:'table'})).then(r=>r.ok),true);assert.equal(await f.locator('.format-table').count(),1);
  // MessagePack is binary whatever git makes of it: no diff of its bytes as text.
  f=await card(page,'tiny.msgpack');assert.equal(await f.locator('.fd-title').textContent(),'MessagePack changes');
  assert.deepEqual(await f.locator('.format-table tbody td').allTextContents(),['"b"','"c"']);assert.equal(await f.locator('.r').count(),0);
  // Bytes that aren't MessagePack show as bytes, and say why.
  f=await card(page,'bad.msgpack');assert.equal(await f.locator('.formatted-diff .seg').count(),0);
  assert.match(await f.locator('.format-note').first().textContent(),/^After: not MessagePack: byte 0 is 0xc1/);assert.equal(await f.locator('.hx-r').count(),1);
  await assertCardGeometry(page);
});
test('decoding failures have readable preview explanations', async t=>{
  if(unavailable)return t.skip(unavailable);const page=await newPage(browser,report,t);
  let f=await card(page,'broken.png');await f.locator('.ic-status').waitFor({state:'attached'});await page.waitForFunction(()=>[...document.querySelectorAll('.ic-status')].every(el=>el.textContent!=='Loading preview…'));
  assert.match(await f.locator('.ic-status').textContent(),/After:/);assert.equal(await f.getByLabel('Comparison mode').isVisible(),false);
});
