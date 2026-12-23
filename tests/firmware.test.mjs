import assert from 'node:assert/strict';
import { execFile } from 'node:child_process';
import { mkdtemp, mkdir, realpath, writeFile, rm } from 'node:fs/promises';
import os from 'node:os';
import path from 'node:path';
import { test } from 'node:test';
import { promisify } from 'node:util';
import { crowded, launchBrowser, NO_BROWSER, startServer, testEnvironment } from './helpers.mjs';

const exec = promisify(execFile);

test('C review pins both translation units and follows a firmware regression', {timeout: 90000}, async t => {
  const browser = await launchBrowser();
  if (!browser) return t.skip(NO_BROWSER);
  const folder = await mkdtemp(path.join(os.tmpdir(), 'lens-firmware-'));
  const repo = path.join(folder, 'device');
  let server;
  t.after(async () => {
    await browser.close();
    await server?.stop();
    await rm(folder, {recursive:true,force:true});
  });
  const git = (...args) => exec('git',['-C',repo,'-c','commit.gpgsign=false','-c','core.hooksPath=/dev/null',...args]);
  await mkdir(repo);
  await git('init','-q','-b','main');
  await git('config','user.email','test@example.invalid');
  await git('config','user.name','Test');
  await writeFile(path.join(repo,'main.c'),'#include "clock.h"\nint delay(int ticks) {return ticks / RATE;}\n');
  await writeFile(path.join(repo,'compile_commands.json'),JSON.stringify([{directory:'.',file:'main.c',command:'clang -std=c11 -c main.c',board:'demo',variant:'release'}]));
  let latest;
  for (const i of [1,2]) {
    if (i===2) {
      await git('checkout','-qb','feature');
      await writeFile(path.join(repo,'counter.c'),'static int count(int n) {return n ? n+1 : 0;}\nint reset(void) {return count(0); }\nint stop(void) {return 1;}\n');
    }
    await writeFile(path.join(repo,'clock.h'),'#define RATE (1U << '+(i+3)+')\n');
    await git('add','-A');
    await git('commit','-qm','Update clock');
    const commit=(await git('rev-parse','HEAD')).stdout.trim();
    if (i===2) await writeFile(path.join(folder,commit+'.lcov'),[
      'SF:'+path.join(await realpath(repo),'counter.c'),'FN:1,counter.c:count','FNDA:1,counter.c:count','BRDA:1,0,0,1','BRDA:1,0,1,0','FN:3,stop','FNDA:0,stop','DA:1,2','DA:3,0','end_of_record'
    ].join('\n'));
    const build={Repository:'local/device',Commit:commit,Kind:i===1?'main':'commit',Branch:i===1?'main':'feature',Board:'demo',
      Variant:'release',Component:'radio',Config:'small',Toolchain:'compiler 1',Optimization:'-Os',Analyzer:'demo/1',Adapter:'generic/1',
      Workflow:'firmware',Artifact:'board',Run:i,Attempt:1,Digest:'e'.repeat(64),Time:'2026-01-0'+i+'T00:00:00Z'};
    const summary={Schema:1,Build:build,Regions:[{Name:'rom',Space:'flash',Used:i*512,Capacity:2048}],
      Sections:{bss:20*i},Symbols:[{Name:'delay',Scope:'global',Path:'main.c',Section:'code',Bytes:i*40},
        ...Array.from({length:51},(_,n)=>({Name:'entry_'+String(n).padStart(2,'0'),Scope:'global',Path:'main.c',
          Section:'code',Bytes:4,Hash:String(i).repeat(64)}))],
      Tests:i===2?[{Path:'counter.c',Line:1,Function:'count',Name:'counter <b>case</b>',Result:'passed'}]:[],
      Coverage:['symbols','issues','ubsan','registry','instruction'],
      Entries:[{Kind:'instruction',Group:'delay',Name:'scale',Value:i===1?'shift 4':'shift 5'},
        ...(i===1?[{Kind:'registry',Group:'inputs',Name:'pin',Handler:'sample'}]:[])],
      Stacks:[{Context:'task',Name:'worker',Depth:32,Complete:true,Frames:[{Name:'delay',Bytes:32,Origin:i===1?'compiler':''}]},
        {Context:'task',Name:'idle',Depth:16,Complete:true,Frames:[{Name:'sleep',Bytes:16,Origin:'compiler'}]}],
      Issues:i===2?[{ID:'stack',Tool:'UBSan',Text:'<b>Inspect stack</b>',Path:'clock.h',Line:1,Severity:2}]:[]};
    if (i===2) latest={...summary,Build:{...build,Run:3,Commit:'a'.repeat(40),Kind:'commit',Branch:'main',
      Time:'2026-01-03T00:00:00Z'},Regions:[{Name:'rom',Space:'flash',Used:512,Capacity:2048}]};
    await writeFile(path.join(folder,i+'.firmware.json'),JSON.stringify(summary));
  }
  const env = {...testEnvironment(path.join(folder,'cache')),REVIEW_LENS_FIRMWARE:folder};
  server=await startServer(repo,folder,{env});
  const page=await browser.newPage({viewport:{width:1024,height:768}});
  page.setDefaultTimeout(10000);
  const errors=[];
  page.on('pageerror', e=>errors.push(e.message));
  await page.goto(server.url);
  const inline=page.locator('.fw-inline');
  await inline.getByText('New static function · count · 1 passed · Executed · Local LCOV',{exact:true}).waitFor();
  await inline.getByText(/New function in file · reset · No test data/).waitFor();
  await inline.getByText('UBSan',{exact:true}).waitFor();
  await inline.getByText('New function in file · stop · Not executed · Local LCOV',{exact:true}).waitFor();
  assert.equal(await page.locator('.ln[data-lcov=partial]').count(),1);
  assert.equal(await page.locator('.ln[data-lcov=miss]').count(),1);
  await inline.locator('summary').click();
  assert.match(await inline.locator('details').innerText(),/counter <b>case<\/b> · passed/);
  assert.equal(await inline.locator('b').count(),0);
  await page.locator('#view-seg [data-v=split]').click();
  await inline.getByText('New static function · count · 1 passed · Executed · Local LCOV',{exact:true}).waitFor();
  assert.equal(await inline.count(),4);
  assert.equal(await page.locator('.r2 .ln[data-lcov=miss]').count(),1);
  await page.locator('#firmware-btn').click();
  const panel=page.locator('#firmware-body');
  await panel.getByText(/32 \(0x20\)/).waitFor();
  await panel.getByText('Changed headers',{exact:true}).waitFor();
  await panel.getByText('Compare changed expressions',{exact:true}).click();
  assert.match(await panel.locator('.change-rows').innerText(),/RATE .*<< 4[\s\S]*RATE .*<< 5/);
  const consumer=panel.locator('[data-excerpt="main.c"]');
  await consumer.click();
  await panel.locator('pre strong').filter({hasText:'return ticks'}).waitFor();
  assert.match(await panel.locator('pre').innerText(),/#include "clock.h"/);
  await consumer.click();
  assert.equal(await panel.locator('pre').count(),0);
  await panel.getByText('Compare changed expressions',{exact:true}).click();
  await panel.getByText('Tests',{exact:true}).click();
  assert.match(await panel.innerText(),/1 of 2 measured lines executed/);
  assert.match(await panel.innerText(),/New functions · 3/);
  assert.match(await panel.innerText(),/1 of 2 reported branches taken/);
  await panel.getByText('Line 3',{exact:true}).first().click();
  await page.locator('#firmware-btn').click();
  await panel.getByText('Source',{exact:true}).click();
  await panel.getByText('Before',{exact:true}).click();
  await panel.getByText(/16 \(0x10\)/).waitFor();
  await panel.getByText('Builds',{exact:true}).click();
  await panel.getByText('Exact base',{exact:true}).waitFor();
  assert.match(await panel.innerText(),/flash · 1,024 B \(\+512 B\)/);
  await panel.locator('#fw-build button').click();
  await panel.locator('#fw-build [role=option]').filter({hasText:/^main ·/}).click();
  await page.locator('.ln[data-lcov]').first().waitFor({state:'detached'});
  assert.equal(await inline.getByText('UBSan',{exact:true}).count(),0);
  await panel.getByText('View 2 builds',{exact:true}).click();
  await panel.getByText('Largest recorded increase',{exact:true}).waitFor();
  assert.equal(await page.locator('.ln[data-lcov]').count(),2);
  await panel.getByText('Changes',{exact:true}).click();
  await panel.getByText('Regressions · 1',{exact:true}).waitFor();
  await panel.getByText('Instruction changes · 1',{exact:true}).waitFor();
  assert.match(await panel.innerText(),/shift 4[\s\S]*shift 5/);
  assert.match(await panel.innerText(),/32 B · Partial/);
  assert.match(await panel.innerText(),/inputs \/ pin/);
  assert.equal(await panel.locator('b').count(),0);
  assert.match(await panel.locator('.fw-contribution').innerText(),/delay[\s\S]*\+40 B/);
  // Drawn again, the view keeps which of its disclosures are open, and the keyboard its place.
  const evidence=panel.locator('details').filter({has:page.getByText('Frame evidence',{exact:true})});
  await evidence.first().locator('summary').click();
  await panel.getByText('Changes',{exact:true}).focus();
  await page.keyboard.press('Enter');
  assert.deepEqual(await evidence.evaluateAll(all=>all.map(el=>el.open)),[true,false]);
  assert.equal(await page.evaluate(()=>document.activeElement.textContent),'Changes');
  await evidence.first().locator('summary').click();
  const hashes=panel.locator('details').filter({has:page.getByText('Same-size symbols with changed bytes · 51',{exact:true})});
  assert.equal(await hashes.evaluate(el=>el.open),false);
  assert.doesNotMatch(await panel.innerText(),/Symbol · entry_/);
  await hashes.locator('summary').click();
  assert.match(await hashes.innerText(),/entry_00[\s\S]*1{64}[\s\S]*2{64}/);
  assert.equal(await hashes.locator('.change-rows').count(),50);
  await hashes.getByText('Next',{exact:true}).click();
  assert.match(await hashes.innerText(),/entry_50/);
  assert.equal(await hashes.locator('.change-rows').count(),1);
  await hashes.getByText('Previous',{exact:true}).click();
  await hashes.locator('summary').click();
  await panel.locator('.fw-symbol').click();
  await panel.getByText('Largest recorded increase',{exact:true}).waitFor();
  assert.match(await panel.innerText(),/\+40 B/);
  await panel.getByText('Changes',{exact:true}).click();
  await panel.getByText('Source and symbol sizes',{exact:true}).click();
  await panel.locator('details [data-series="symbol/main.c/global/delay"]').click();
  await panel.getByText('Largest recorded increase',{exact:true}).waitFor();
  assert.match(await panel.innerText(),/\+40 B/);
  await panel.getByText('Inspect change',{exact:true}).click();
  await panel.getByText('Regressions · 1',{exact:true}).waitFor();
  await panel.getByText('History',{exact:true}).click();
  assert.equal(await panel.locator('.fw-bar').count(),2);
  await panel.locator('#fw-metric button').click();
  await panel.locator('#fw-metric [role=option]').filter({hasText:'stack/task · worker'}).click();
  assert.equal(await panel.locator('.fw-bar.partial').count(),1);
  assert.doesNotMatch(await panel.innerText(),/Largest recorded increase/);
  await panel.locator('.fw-bar').first().click();
  await panel.getByText('Regressions · 1',{exact:true}).waitFor();
  await panel.getByText('Baseline evidence',{exact:true}).click();
  assert.match(await panel.innerText(),/Image SHA-256 · e{64}/);
  await writeFile(path.join(folder,'settings.json'),JSON.stringify({Budgets:[{
    Repository:'local/device',Board:'demo',Variant:'release',Component:'radio',Config:'small',Metric:'flash',Maximum:700
  }]}));
  await panel.getByText('Builds',{exact:true}).click();
  await panel.getByText('Refresh builds',{exact:true}).click();
  await page.locator('#firmware-count').filter({hasText:'2 regressions'}).waitFor();
  await panel.getByText('Changes',{exact:true}).click();
  await panel.getByText('Regressions · 2',{exact:true}).waitFor();
  assert.match(await panel.innerText(),/Limit 700 B/);
  // Findings leaves out what Regressions and Other changes list.
  assert.doesNotMatch(await panel.innerText(),/New · /);
  await panel.getByText('Builds',{exact:true}).click();
  // A more recent main build already has this diagnostic. The exact
  // merge base stays selectable, but only the budget regresses vs main.
  await writeFile(path.join(folder,'3.firmware.json'),JSON.stringify(latest));
  await panel.getByText('Refresh builds',{exact:true}).click();
  await panel.locator('.fw-box').filter({hasText:'aaaaaaaaaa'}).getByText('Default',{exact:true}).waitFor();
  await page.locator('#firmware-count').filter({hasText:'1 regression'}).waitFor();
  await panel.getByText('Changes',{exact:true}).click();
  await panel.getByText('Existing · 1',{exact:true}).waitFor();
  assert.doesNotMatch(await panel.innerText(),/New · /);
  assert.match(await panel.locator('#fw-base button').innerText(),/aaaaaaaaaa/);
  await panel.getByText('Builds',{exact:true}).click();
  await panel.getByText('Save as baseline',{exact:true}).click();
  await panel.getByText('Saved baseline',{exact:true}).waitFor();
  await page.reload();
  await page.locator('#firmware-count').filter({hasText:'Build ready'}).waitFor();
  await page.locator('#firmware-btn').click();
  await panel.getByText('Changes',{exact:true}).click();
  // The budget is still over. Other changes says so, and Findings keeps the diagnostic.
  await panel.getByText(/already over budget/).waitFor();
  await panel.getByText('Existing · 1',{exact:true}).waitFor();
  assert.doesNotMatch(await panel.innerText(),/Regressions ·|New · /);
  await panel.getByText('Builds',{exact:true}).click();
  await panel.getByText('Clear baseline',{exact:true}).click();
  await page.locator('#firmware-count').filter({hasText:'1 regression'}).waitFor();
  await panel.locator('.fw-box').filter({hasText:'aaaaaaaaaa'}).getByText('Default',{exact:true}).waitFor();
  // One Thumb function that saves two registers and calls a callback.
  const image=Buffer.alloc(360);
  image.write('\x7fELF\x01\x01\x01');
  for (const [at,n] of [[16,2],[18,40],[32,64],[46,40],[48,4],[50,1],
    [104,1],[108,3],[120,240],[124,40],[144,7],[148,1],[152,6],[160,280],[164,8],
    [184,13],[188,2],[200,300],[204,32],[208,1],[316,21],[320,1],[324,8],[328,0x20012],
    [280,0xb510],[282,0x4780],[284,0xbd10]]) image.writeUInt32LE(n,at);
  image.write('\0.strs\0.text\0.symtab\0main\0',240);
  await writeFile(path.join(folder,'sensor.main.firmware.elf'),image);
  await panel.getByText('Refresh builds',{exact:true}).click();
  await panel.locator('#fw-build [role=option]').filter({hasText:'sensor.main.firmware.elf'}).waitFor({state:'attached'});
  await panel.locator('#fw-build button').click();
  await panel.locator('#fw-build [role=option]').filter({hasText:'sensor.main.firmware.elf'}).click();
  await panel.locator('strong').filter({hasText:'sensor.main.firmware.elf'}).waitFor();
  await panel.getByText('Changes',{exact:true}).click();
  await panel.getByText('Call graph · Thumb',{exact:true}).waitFor();
  await panel.getByText('1 function · 1 indirect transfer',{exact:true}).waitFor();
  await panel.getByText('Uncompared · 1',{exact:true}).waitFor();
  await panel.getByText('Explore calls and frames',{exact:true}).click();
  await panel.locator('#fw-function').fill('other');
  await panel.getByText('No matching functions',{exact:true}).waitFor();
  await panel.locator('#fw-function').fill('main');
  assert.match(await panel.locator('#fw-nodes').innerText(),/main · 8 B · 1 indirect/);
  await panel.getByText('Changes',{exact:true}).click();
  await panel.locator('#fw-nodes').getByText(/main/).waitFor();
  assert.equal(await panel.locator('#fw-function').inputValue(),'main','a view drawn again keeps what was typed');
  await page.setViewportSize({width:390,height:844});
  assert.ok(await panel.evaluate(el=>el.scrollWidth<=el.clientWidth+1));
  assert.deepEqual(await crowded(page, '#firmware-dialog'), []);
  assert.deepEqual(errors,[]);
});
