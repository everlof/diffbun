// Rebuild the checked-in, offline renderers after updating the exact npm pins.
import { mkdir, readFile, readdir, writeFile } from 'node:fs/promises';
import { gzipSync } from 'node:zlib';
import { createHash } from 'node:crypto';

const out = new URL('../assets/vendor/', import.meta.url);
await mkdir(out, { recursive: true });
const entries = [
  ['markdown', 'marked', 'lib/marked.umd.js'],
  ['mermaid', 'mermaid', 'dist/mermaid.min.js'],
  ['dot', '@viz-js/viz', 'dist/viz-global.js'],
  ['pdf', 'pdfjs-dist', 'build/pdf.min.mjs'],
  ['pdf-worker', 'pdfjs-dist', 'build/pdf.worker.min.mjs'],
  ['typescript', 'typescript', 'lib/typescript.js'],
];
let notice = 'Offline preview renderers. Regenerate with npm ci && npm run vendor:previews.\n\n';
for (const [name, pkg, file] of entries) {
  const root = new URL(`../node_modules/${pkg}/`, import.meta.url);
  const metadata = JSON.parse(await readFile(new URL('package.json', root), 'utf8'));
  let bytes = await readFile(new URL(file, root));
  if (name === 'typescript') {
    // Only the inspector worker loads this bundle. Supply its standard library
    // in memory so the compiler never needs a filesystem or a network host.
    const libs = {};
    for (const entry of (await readdir(new URL('lib/', root))).sort()) {
      if (/^lib\.(es(5|201[5-9]|202[0-2])|decorators|dom)\b.*\.d\.ts$/.test(entry)) {
        libs[entry] = await readFile(new URL('lib/' + entry, root), 'utf8');
      }
    }
    bytes = Buffer.concat([bytes, Buffer.from('\nself.lensLibs = ' + JSON.stringify(libs) + ';\n')]);
  }
  if (name === 'markdown' && /<\/?script\b/i.test(bytes.toString())) throw new Error('Markdown bundle cannot be inlined safely');
  await writeFile(new URL(`${name}.js.gz`, out), gzipSync(bytes, { level: 9 }));
  notice += `${name}: ${pkg}@${metadata.version} (${metadata.license})\n${metadata.repository?.url}\n${file}\nSHA-256 ${createHash('sha256').update(bytes).digest('hex')}\n\n`;
  let license;
  for (const candidate of ['LICENSE', 'LICENSE.txt']) {
    try { license = await readFile(new URL(candidate, root)); break; } catch {}
  }
  // The Viz.js npm package omits full license texts. Its pinned upstream
  // Viz.js/Graphviz/Expat notices are kept alongside the generated bundle.
  if (license) await writeFile(new URL(`${name}.LICENSE`, out), license);
  else await readFile(new URL(`${name}.LICENSE`, out));
  console.log(`${name}: ${bytes.length} bytes, ${gzipSync(bytes).length} compressed`);
}
await writeFile(new URL('SOURCES.txt', out), notice.trimEnd() + '\n');
