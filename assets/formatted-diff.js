// Format-specific views of a file beside its source diff, with text-only values: a JSON change as a table of paths
// or as a tree, Markdown rendered, a lock file's package versions. Raw leaves the source diff on its own. A binary
// file has no source diff: Hex (HexDiff) shows its bytes, and MessagePack is a table or a tree as JSON is.
const FormattedDiff = (() => {
  const esc = value => String(value ?? '').replace(/[&<>"']/g, c => ({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]));
  const RAW = ['raw', 'Raw', 'Only the source diff'], HEX = ['hex', 'Hex', 'The bytes, as xxd shows them'];
  // Each kind's views, its default first; the third part is the button's tooltip.
  const VIEWS = {
    json: [['table', 'Table', 'Each changed value by its JSON Pointer path'], ['tree', 'Tree', 'The JSON as a tree, folded where nothing changed'], RAW],
    markdown: [['rendered', 'Rendered', 'Before and after, rendered'], RAW],
    lock: [['table', 'Table', 'Package versions before and after'], RAW],
    msgpack: [['table', 'Table', 'Each changed value by its path'], ['tree', 'Tree', 'The values as a tree, folded where nothing changed'], HEX],
    bytes: [HEX],
  };
  // Rebuild an allowlisted DOM in a detached fragment. No source attributes,
  // embedded resources, styles, IDs, handlers or executable HTML survive.
  function safeMarkdown(html) {
    const template = document.createElement('template'); template.innerHTML = html;
    const allowed = new Set('P BR HR H1 H2 H3 H4 H5 H6 BLOCKQUOTE PRE CODE EM STRONG DEL SUB SUP UL OL LI TABLE THEAD TBODY TR TH TD A INPUT'.split(' '));
    const drop = new Set('SCRIPT STYLE IFRAME OBJECT EMBED SVG MATH FORM TEMPLATE'.split(' '));
    let nodes = 0;
    function copy(node, depth) {
      if (++nodes > 30000 || depth > 80) return document.createTextNode('');
      if (node.nodeType === Node.TEXT_NODE) return document.createTextNode(node.textContent);
      if (node.nodeType !== Node.ELEMENT_NODE || drop.has(node.tagName)) return document.createTextNode('');
      if (node.tagName === 'IMG') return document.createTextNode(`[Image: ${node.getAttribute('alt') || 'image'}]`);
      const el = allowed.has(node.tagName) ? document.createElement(node.tagName.toLowerCase()) : document.createDocumentFragment();
      if (node.tagName === 'A') {
        const href = node.getAttribute('href') || '';
        try { const url = new URL(href); if (['https:', 'http:', 'mailto:'].includes(url.protocol)) { el.href=url.href; el.target='_blank'; el.rel='noopener noreferrer'; } } catch {}
      }
      if (node.tagName === 'OL' && node.start !== 1) el.start = node.start;
      if (node.tagName === 'INPUT') { el.type='checkbox';el.disabled=true;el.checked=node.hasAttribute('checked'); }
      for (const child of node.childNodes) el.append(copy(child, depth + 1));
      return el;
    }
    const result = document.createDocumentFragment();
    for (const node of template.content.childNodes) result.append(copy(node, 0));
    if (nodes > 30000) { const note=document.createElement('p');note.textContent='Rendered preview truncated; the complete source diff is below.';result.append(note); }
    return result;
  }

  // Markdown as it reads. Front matter is not Markdown, which takes it for a rule and a heading: it shows as written.
  function markdown(text) {
    const source = text.replace(/^\uFEFF/, ''), front = /^---[ \t]*\r?\n(?=[\p{L}\d_"'][^\n]*:\s)([\s\S]*?)\r?\n---[ \t]*(?:\r?\n|$)/u.exec(source);
    const result = safeMarkdown(window.marked.parse(front ? source.slice(front[0].length) : source, {gfm:true, async:false}));
    if (front) {
      const code = document.createElement('code'), pre = document.createElement('pre');
      code.textContent = front[1]; pre.append(code); result.prepend(pre);
    }
    return result;
  }

  // The views this file has: a tree needs both versions (sides), Hex their bytes, and MessagePack that doesn't decode
  // has only its bytes.
  const hasSides = file => file.formatted?.kind === 'msgpack' ? HexDiff.has(file)
    : file.st === 'A' || file.st === 'D' || file.content != null && file.hunks.length > 0;
  const viewsOf = file => (VIEWS[file.formatted?.kind] || []).filter(([v]) =>
    v === 'hex' ? HexDiff.has(file) : !file.formatted.invalid && (v !== 'tree' || hasSides(file)));
  // The view to draw: the reader's choice for this kind of file, when this file has it.
  function view(file, chosen) {
    const list = viewsOf(file);
    return (list.find(([v]) => v === chosen) || list[0] || [])[0];
  }
  // What the reader did in a view, by file and version, so drawing the card again keeps it: its scroll, and a tree's
  // open objects and arrays and the row it was on.
  const states = new Map();
  const stateOf = file => {
    const key = `${file.path}\n${file.hash || ''}`;
    if (!states.has(key)) states.set(key, {scroll: {}, open: null, at: null});
    return states.get(key);
  };

  function html(file, chosen) {
    const p = file.formatted;
    if (!p) return '';
    const head = extra => `<div class="fd-head"><span class="fd-title">${esc(p.title)}</span>${extra}</div>`;
    if (p.note) return `<section class="formatted-diff" aria-label="${esc(p.title)}">${head('')}<p class="format-note">${esc(p.note)}</p></section>`;
    const current = view(file, chosen), views = viewsOf(file);
    // One view is no choice: the header has the title alone.
    const seg = views.length < 2 ? '' : `<div class="seg" role="group" aria-label="${esc(p.title)}: view">${views.map(([v, name, tip]) =>
      `<button type="button" data-fview="${v}" title="${esc(tip)}" aria-pressed="${v === current}"${v === current ? ' class="on"' : ''}>${name}</button>`).join('')}</div>`;
    let content = '', tools = '';
    if (current === 'rendered') content = '<div class="format-markdown-pair"><div><b>Before</b><div class="markdown-body" data-markdown="old" role="region" aria-label="Before Markdown">Loading…</div></div><div><b>After</b><div class="markdown-body" data-markdown="new" role="region" aria-label="After Markdown">Loading…</div></div></div>';
    else if (current === 'table') content = tableHTML(p);
    else if (current === 'hex') content = (p.invalid ? `<p class="format-note">${esc(p.invalid)}</p>` : '') + HexDiff.html(file, stateOf(file), p.title);
    else if (current === 'tree') {
      const t = tree(file);
      if (t.error) content = `<p class="format-note">No tree: ${esc(t.error)}</p>`;
      else {
        const rows = rowsHTML(t);
        tools = `<span class="fd-tools">${toolsHTML(rows)}</span>`;
        content = `<p class="format-note">${esc(t.note)}</p><div class="format-scroll jt" role="tree" aria-label="${esc(p.title)}">${rows.html}</div>`;
      }
    }
    return `<section class="formatted-diff${current === 'raw' ? ' fd-raw' : ''}" aria-label="${esc(p.title)}">${head(seg + tools)}${content}</section>`;
  }

  const TABLE_NOTES = {
    lock: 'Package versions; integrity, source and resolution changes remain in the source diff.',
    json: 'JSON Pointer paths. Object key order and formatting are ignored; array order is preserved.',
    msgpack: 'Paths into the value, as JSON Pointers. Map key order and how a value is written are ignored; array order is preserved.',
  };
  function tableHTML(p) {
    const rows = p.rows || [], lock = p.kind === 'lock';
    let content = `<p class="format-note">${TABLE_NOTES[p.kind]}</p>`;
    if (!rows.length) return content + `<p>No ${lock ? 'package version' : p.kind === 'msgpack' ? 'MessagePack value' : 'JSON value'} changes.</p>`;
    // A side that no row has, as in an added or a deleted file, would say Absent in every row: its column goes.
    const before = rows.some(row => row.before != null), after = rows.some(row => row.after != null);
    const cell = (value, cls) => value == null ? '<td><em>Absent</em></td>' : `<td class="${cls}"><code>${esc(value)}</code></td>`;
    content += `<div class="format-scroll"><table class="format-table"><thead><tr><th>${lock ? 'Package' : 'Path'}</th>${before ? '<th>Before</th>' : ''}${after ? '<th>After</th>' : ''}</tr></thead><tbody>` +
      rows.map(row => `<tr><th scope="row">${esc(row.path)}</th>${before ? cell(row.before, 'format-old') : ''}${after ? cell(row.after, 'format-new') : ''}</tr>`).join('') + '</tbody></table></div>';
    if (p.truncated) content += `<p class="format-note">Showing the first 1,000 changes. ${p.kind === 'msgpack' ? 'Hex shows every byte.' : 'The complete source diff is below.'}</p>`;
    return content;
  }

  // ---------------------------------------------------------------------------------------------------------------
  // The tree

  // Both versions' text, from what the page has: an added or a deleted file is all in its hunks, and a changed file's
  // new text and hunks give back its old text. Null when the page doesn't have a changed file's new text.
  function sides(file) {
    if (file._sides !== undefined) return file._sides;
    const lines = skip => file.hunks.flatMap(h => h.lines.filter(l => l.t !== skip).map(l => l.x)).join('\n');
    let result = null;
    if (!hasSides(file)) result = null;
    else if (file.st === 'A') result = {old: null, new: lines(2)};
    else if (file.st === 'D') result = {old: lines(1), new: null};
    else {
      const next = file.content.split('\n'), old = [];
      let n = 1;
      for (const h of file.hunks) {
        for (const first = h.nl > 0 ? h.ns : h.ns + 1; n < first; n++) old.push(next[n - 1]);
        for (const l of h.lines) if (l.t !== 1) old.push(l.x);
        n = h.nl > 0 ? h.ns + h.nl : h.ns + 1;
      }
      for (; n <= next.length; n++) old.push(next[n - 1]);
      result = {old: old.join('\n'), new: file.content};
    }
    return file._sides = result;
  }

  // A JSON value as written: an object keeps its keys' order and a number its digits. {t: 'o', keys, vals},
  // {t: 'a', vals}, or a string {t: 's', v} with its value, a number {t: 'n', v} or true, false or null {t: 'l', v},
  // with their text.
  function parse(text) {
    const n = text.length, NUMBER = /-?(?:0|[1-9]\d*)(?:\.\d+)?(?:[eE][+-]?\d+)?/y;
    let i = 0;
    const fail = () => { throw new SyntaxError(i < n ? `unexpected “${text[i]}” at character ${i + 1}` : 'unexpected end'); };
    const space = () => { for (let c = text.charCodeAt(i); c === 32 || c === 10 || c === 13 || c === 9; c = text.charCodeAt(++i)); };
    function string() {
      let j = i + 1, escaped = false;
      for (;;) {
        if (j >= n) { i = n; fail(); }
        const c = text.charCodeAt(j);
        if (c === 34) break;
        if (c === 92) { escaped = true; j += 2; continue; }
        if (c < 32) { i = j; fail(); }
        j++;
      }
      const raw = text.slice(i, j + 1);
      i = j + 1;
      return escaped ? JSON.parse(raw) : raw.slice(1, -1);
    }
    function value(depth) {
      if (depth > 1000) throw new SyntaxError('nested too deeply');
      space();
      const c = text[i];
      if (c === '{' || c === '[') {
        const object = c === '{', close = object ? '}' : ']', node = object ? {t: 'o', keys: [], vals: []} : {t: 'a', vals: []};
        const at = new Map();
        i++;
        space();
        if (text[i] === close) { i++; return node; }
        for (;;) {
          if (object) {
            space();
            if (text[i] !== '"') fail();
            const key = string();
            space();
            if (text[i] !== ':') fail();
            i++;
            const v = value(depth + 1);
            // A key written twice keeps its first place and its last value, as JSON.parse gives it.
            if (at.has(key)) node.vals[at.get(key)] = v;
            else { at.set(key, node.keys.length); node.keys.push(key); node.vals.push(v); }
          } else node.vals.push(value(depth + 1));
          space();
          if (text[i] === ',') { i++; continue; }
          if (text[i] === close) { i++; return node; }
          fail();
        }
      }
      if (c === '"') return {t: 's', v: string()};
      for (const word of ['true', 'false', 'null']) if (text.startsWith(word, i)) { i += word.length; return {t: 'l', v: word}; }
      NUMBER.lastIndex = i;
      const number = NUMBER.exec(text);
      if (!number) fail();
      i = NUMBER.lastIndex;
      return {t: 'n', v: number[0]};
    }
    const result = value(0);
    space();
    if (i < n) fail();
    return result;
  }

  // MessagePack, read into the same nodes, as msgpack.go reads it for the summary: a map keeps its keys' order, a key
  // that isn't a string is named by its value's text, a float keeps a point (1.0), and binary data, extensions and
  // timestamps are values of their own, {t: 'x'}, shown short (v) and compared whole (c).
  const HEX2 = Array.from({length: 256}, (_, i) => i.toString(16).padStart(2, '0'));
  const groups = (raw, from, to) => {
    let text = '';
    for (let j = from; j < to; j++) text += (j > from && (j - from) % 4 === 0 ? ' ' : '') + HEX2[raw[j]];
    return text;
  };
  // Binary data as <0a1b2c3d 4e5f>, in groups of four bytes. Past 32 bytes, 32 of them and how many there are: the
  // first, or those around at, the first byte that differs from the other version's, when that is further on. As
  // msgpack.go writes it.
  function shortBytes(raw, at) {
    let from = 0, to = raw.length;
    if (raw.length > 32) {
      if (at >= 24) from = Math.max(0, Math.min(Math.floor(at / 4) * 4 - 8, raw.length - 32));
      to = from + 32;
    }
    return `<${from ? '… ' : ''}${groups(raw, from, to)}${to < raw.length ? ' …' : ''}>${to - from < raw.length ? ` ${raw.length.toLocaleString('en')} bytes` : ''}`;
  }
  // What a row shows of a value beside its other version's: binary data that changed shows from where it first
  // differs, so the two never read the same.
  function shown(v, other) {
    if (v.t !== 'x' || !v.raw) return v.v;
    let at = 0;
    if (other?.raw && other.prefix === v.prefix) while (at < v.raw.length && at < other.raw.length && v.raw[at] === other.raw[at]) at++;
    return v.prefix + shortBytes(v.raw, at);
  }
  function msgpack(bytes) {
    const n = bytes.length, view = new DataView(bytes.buffer, bytes.byteOffset, n), utf8 = new TextDecoder();
    let i = 0;
    if (!n) throw new SyntaxError('the file is empty');
    const take = k => {
      if (k > n - i) throw new SyntaxError(`the data ends inside a value, at byte ${n}`);
      i += k;
      return i - k;
    };
    const binary = (prefix, at, k) => { const raw = bytes.subarray(at, at + k); return {t: 'x', prefix, raw, v: prefix + shortBytes(raw, 0)}; };
    const num = v => ({t: 'n', v: String(v)});
    const str = k => { const at = take(k); return {t: 's', v: utf8.decode(bytes.subarray(at, at + k))}; };
    const float = (x, bits) => {
      let text;
      if (Number.isNaN(x)) return num('NaN');
      if (!Number.isFinite(x)) return num(x > 0 ? 'Infinity' : '-Infinity');
      if (Object.is(x, -0)) text = '-0';
      else if (bits === 32) {
        // The fewest digits that read back as the same 32-bit float.
        for (let p = 1; p <= 9; p++) { text = String(+x.toPrecision(p)); if (Math.fround(+text) === x) break; }
      } else text = String(x);
      return num(/[.e]/.test(text) ? text : text + '.0');
    };
    function stamp(sec, nsec) {
      const ms = Number(sec) * 1000;
      if (!Number.isSafeInteger(ms) || Math.abs(ms) > 8.64e15) return `${sec} s ${nsec} ns`;
      const iso = new Date(ms).toISOString(), fraction = nsec ? '.' + String(nsec).padStart(9, '0').replace(/0+$/, '') : '';
      return iso.slice(0, iso.lastIndexOf('.')) + fraction + 'Z';
    }
    function ext(type, k) {
      const at = take(k);
      if (type === -1 && (k === 4 || k === 8 || k === 12)) {
        let sec, nsec = 0;
        if (k === 4) sec = view.getUint32(at);
        else if (k === 8) { const v = view.getBigUint64(at); nsec = Number(v >> 34n); sec = v & 0x3ffffffffn; }
        else { nsec = view.getUint32(at); sec = view.getBigInt64(at + 4); }
        const text = stamp(sec, nsec);
        return {t: 'x', v: text, c: text};
      }
      return binary(`ext ${type} `, at, k);
    }
    function list(k, depth, pairs) {
      if (k * (pairs ? 2 : 1) > n - i) throw new SyntaxError(`${pairs ? `a map of ${k} ${k === 1 ? 'key' : 'keys'}` : `an array of ${k} ${k === 1 ? 'value' : 'values'}`} doesn’t fit in the ${n - i} bytes after byte ${i}`);
      const node = pairs ? {t: 'o', keys: [], vals: []} : {t: 'a', vals: []}, at = new Map();
      for (let j = 0; j < k; j++) {
        if (!pairs) { node.vals.push(value(depth + 1)); continue; }
        const key = value(depth + 1), name = key.t === 's' ? key.v : canon(key), v = value(depth + 1);
        // A key written twice keeps its first place and its last value, as a map in msgpack.go keeps its last.
        if (at.has(name)) node.vals[at.get(name)] = v;
        else { at.set(name, node.keys.length); node.keys.push(name); node.vals.push(v); }
      }
      return node;
    }
    function value(depth) {
      if (depth > 1000) throw new SyntaxError('values are nested too deeply');
      const c = bytes[take(1)];
      if (c <= 0x7f) return num(c);
      if (c >= 0xe0) return num(c - 256);
      if (c >= 0xa0 && c <= 0xbf) return str(c & 0x1f);
      if (c >= 0x90 && c <= 0x9f) return list(c & 0x0f, depth, false);
      if (c >= 0x80 && c <= 0x8f) return list(c & 0x0f, depth, true);
      switch (c) {
        case 0xc0: return {t: 'l', v: 'null'};
        case 0xc2: return {t: 'l', v: 'false'};
        case 0xc3: return {t: 'l', v: 'true'};
        case 0xc4: { const k = bytes[take(1)]; return binary('', take(k), k); }
        case 0xc5: { const k = view.getUint16(take(2)); return binary('', take(k), k); }
        case 0xc6: { const k = view.getUint32(take(4)); return binary('', take(k), k); }
        case 0xc7: { const k = bytes[take(1)]; return ext(view.getInt8(take(1)), k); }
        case 0xc8: { const k = view.getUint16(take(2)); return ext(view.getInt8(take(1)), k); }
        case 0xc9: { const k = view.getUint32(take(4)); return ext(view.getInt8(take(1)), k); }
        case 0xca: return float(view.getFloat32(take(4)), 32);
        case 0xcb: return float(view.getFloat64(take(8)), 64);
        case 0xcc: return num(bytes[take(1)]);
        case 0xcd: return num(view.getUint16(take(2)));
        case 0xce: return num(view.getUint32(take(4)));
        case 0xcf: return num(view.getBigUint64(take(8)));
        case 0xd0: return num(view.getInt8(take(1)));
        case 0xd1: return num(view.getInt16(take(2)));
        case 0xd2: return num(view.getInt32(take(4)));
        case 0xd3: return num(view.getBigInt64(take(8)));
        case 0xd4: case 0xd5: case 0xd6: case 0xd7: case 0xd8: return ext(view.getInt8(take(1)), 1 << (c - 0xd4));
        case 0xd9: return str(bytes[take(1)]);
        case 0xda: return str(view.getUint16(take(2)));
        case 0xdb: return str(view.getUint32(take(4)));
        case 0xdc: return list(view.getUint16(take(2)), depth, false);
        case 0xdd: return list(view.getUint32(take(4)), depth, false);
        case 0xde: return list(view.getUint16(take(2)), depth, true);
        case 0xdf: return list(view.getUint32(take(4)), depth, true);
      }
      throw new SyntaxError(`byte ${i - 1} is 0xc1, which MessagePack never uses`);
    }
    const result = value(0);
    if (i < n) throw new SyntaxError(`${(n - i).toLocaleString('en')} ${n - i === 1 ? 'byte' : 'bytes'} after the value, which ends at byte ${i}`);
    return result;
  }

  const box = v => v != null && (v.t === 'o' || v.t === 'a');
  // A value's text with its keys sorted: two values are the same when these are, whatever their key order and format.
  function canon(v) {
    if (v.c == null) {
      if (v.t === 'a') v.c = `[${v.vals.map(canon).join(',')}]`;
      else if (v.t === 'o') v.c = `{${v.keys.map((k, i) => [k, i]).sort((x, y) => x[0] < y[0] ? -1 : x[0] > y[0] ? 1 : 0)
        .map(([k, i]) => JSON.stringify(k) + ':' + canon(v.vals[i])).join(',')}}`;
      else v.c = v.t === 's' ? JSON.stringify(v.v) : v.t === 'x' && v.raw ? `${v.prefix}<${groups(v.raw, 0, v.raw.length)}>` : v.v;
    }
    return v.c;
  }
  const pointer = key => key.replace(/~/g, '~0').replace(/\//g, '~1');

  // A place in both versions, as one node, or as two when its value changed between an object, an array and a
  // value: the old one removed and the new one added. A node's state is same, add (only after), del (only before),
  // mod (a value changed in place) or in (an object or array with changes inside), and its changes count the nodes
  // under it that changed.
  function place(label, index, a, b, id) {
    if (a && b && a.t !== b.t && (box(a) || box(b))) return [node(label, index, a, null, id + '-'), node(label, index, null, b, id + '+')];
    return [node(label, index, a, b, id)];
  }
  function node(label, index, a, b, id) {
    const n = {id, label, index, a, b, kids: null, changes: 0, state: 'same'};
    if (a && b && canon(a) === canon(b)) return n;
    if (!a || !b) n.state = a ? 'del' : 'add';
    else if (box(a)) {
      n.state = 'in';
      n.kids = a.t === 'o' ? objectKids(a, b, id) : arrayKids(a, b, id);
      n.changes = n.kids.reduce((sum, kid) => sum + kid.changes, 0);
      return n;
    } else n.state = 'mod';
    n.changes = 1;
    return n;
  }
  const valueOf = n => n.state === 'del' ? n.a : n.b;
  // The new version's keys in its order, each removed key after the key it followed.
  function objectKids(a, b, id) {
    const inA = new Map(a.keys.map((k, i) => [k, i])), inB = new Map(b.keys.map((k, i) => [k, i])), after = new Map();
    let last = null;
    for (const k of a.keys) {
      if (inB.has(k)) last = k;
      else { if (!after.has(last)) after.set(last, []); after.get(last).push(k); }
    }
    const order = [...(after.get(null) || [])];
    for (const k of b.keys) {
      order.push(k);
      for (const gone of after.get(k) || []) order.push(gone);
    }
    return order.flatMap(k => place(k, false, inA.has(k) ? a.vals[inA.get(k)] : null, inB.has(k) ? b.vals[inB.get(k)] : null, `${id}/${pointer(k)}`));
  }
  // An array's items, matched by what they hold: an item put in or taken out is one change, not a change to every
  // item after it. Between the items both have, the ones taken out and put in pair up in order, as an edit.
  function arrayKids(a, b, id) {
    return align(a.vals.map(canon), b.vals.map(canon)).flatMap(([i, j]) =>
      place(String(j ?? i), true, i == null ? null : a.vals[i], j == null ? null : b.vals[j], `${id}/${i ?? ''}>${j ?? ''}`));
  }
  function align(x, y) {
    const out = [], pairs = (gone, come) => {
      for (let k = 0; k < Math.max(gone.length, come.length); k++) out.push([gone[k] ?? null, come[k] ?? null]);
    };
    let s = 0, ex = x.length, ey = y.length;
    for (; s < ex && s < ey && x[s] === y[s]; s++) out.push([s, s]);
    while (ex > s && ey > s && x[ex - 1] === y[ey - 1]) { ex--; ey--; }
    const m = ex - s, n = ey - s, range = (from, count) => Array.from({length: count}, (_, k) => from + k);
    if (m && n && m * n <= 1e6) {
      // The longest common subsequence of the middle: L[i * w + j] is its length from x[s + i] and y[s + j] on.
      const w = n + 1, L = new Uint32Array((m + 1) * w);
      for (let i = m - 1; i >= 0; i--) for (let j = n - 1; j >= 0; j--)
        L[i * w + j] = x[s + i] === y[s + j] ? L[(i + 1) * w + j + 1] + 1 : Math.max(L[(i + 1) * w + j], L[i * w + j + 1]);
      let i = 0, j = 0, gone = [], come = [];
      while (i < m || j < n) {
        if (i < m && j < n && x[s + i] === y[s + j]) { pairs(gone, come); gone = []; come = []; out.push([s + i++, s + j++]); }
        else if (j < n && (i === m || L[i * w + j + 1] >= L[(i + 1) * w + j])) come.push(s + j++);
        else gone.push(s + i++);
      }
      pairs(gone, come);
    } else if (m && n) {
      // Too many to compare each with each. The shortest list of changes, as for a binary file's bytes, is quick to
      // find when few items changed.
      const ids = new Map(), id = item => { if (!ids.has(item)) ids.set(item, ids.size); return ids.get(item); };
      let i = 0, j = 0;
      const same = to => { while (i < to) out.push([s + i++, s + j++]); };
      for (const c of HexDiff.align(x.slice(s, ex).map(id), y.slice(s, ey).map(id)).changes) {
        same(c.a);
        pairs(range(s + c.a, c.da), range(s + c.b, c.db));
        i = c.a + c.da; j = c.b + c.db;
      }
      same(m);
    } else pairs(range(s, m), range(s, n));
    for (let k = 0; k < x.length - ex; k++) out.push([ex + k, ey + k]);
    return out;
  }
  // The nodes in an object or array that didn't change, was added or was removed, made as it opens.
  function kidsOf(n) {
    if (n.kids) return n.kids;
    const v = valueOf(n);
    const pick = n.state === 'del' ? x => [x, null] : n.state === 'add' ? x => [null, x] : x => [x, x];
    const at = i => n.state === 'del' ? `${i}>` : n.state === 'add' ? `>${i}` : `${i}>${i}`;
    n.kids = !box(v) ? [] : v.t === 'o' ? v.keys.map((k, i) => node(k, false, ...pick(v.vals[i]), `${n.id}/${pointer(k)}`))
      : v.vals.map((x, i) => node(String(i), true, ...pick(x), `${n.id}/${at(i)}`));
    return n.kids;
  }

  // The file's tree, made once: its top rows, whether every row would carry the same mark, and what to say of it.
  function tree(file) {
    if (file._jt) return file._jt;
    const packed = file.formatted.kind === 'msgpack', both = packed ? HexDiff.bytesOf(file) : sides(file);
    if (!both) return file._jt = {error: 'the page doesn’t have both versions of this file.'};
    let a, b;
    try {
      const read = packed ? msgpack : parse;
      a = both.old == null ? null : read(both.old);
      b = both.new == null ? null : read(both.new);
    } catch (error) {
      return file._jt = {error: `${error.message}.`};
    }
    const roots = place(null, false, a, b, '');
    // An object or array at the top shows what it holds; a value there, or one that changed kind, shows itself.
    const top = roots.length === 1 && box(valueOf(roots[0])) ? kidsOf(roots[0]) : roots;
    // In an added or a deleted file, every row would carry the same mark; the note says it once instead.
    const state = roots.length === 1 ? roots[0].state : 'in', plain = state === 'add' || state === 'del';
    const note = state === 'add' ? 'Added file: every value is new.' : state === 'del' ? 'Deleted file: every value is gone.'
      : state === 'same' ? (packed ? 'No MessagePack value changes: only key order or how values are written.' : 'No JSON value changes: only formatting or key order.')
      : `Changes are marked: + added, − removed, ~ changed. What didn’t change is folded; ${packed ? 'key order and how values are written are' : 'key order and formatting are'} ignored.`;
    return file._jt = {top, plain, note, state: stateOf(file)};
  }

  // The objects and arrays to open, breadth first: those that want is true of, while the rows stay under limit.
  function opened(top, open, want, limit) {
    let rows = top.length;
    const count = nodes => { for (const n of nodes) if (open.has(n.id)) { rows += kidsOf(n).length; count(n.kids); } };
    count(top);
    for (let level = top; level.length;) {
      const next = [];
      for (const n of level) {
        if (!box(valueOf(n))) continue;
        if (!open.has(n.id)) {
          if (!want(n) || rows + kidsOf(n).length > limit) continue;
          open.add(n.id);
          rows += n.kids.length;
        }
        for (const kid of n.kids) next.push(kid);
      }
      level = next;
    }
    return open;
  }
  // At first the objects and arrays with changes inside are open, then the added and removed ones while the tree
  // stays short. What didn't change is folded.
  const firstOpen = top => opened(top, opened(top, new Set(), n => n.state === 'in', 400), n => n.state === 'add' || n.state === 'del', 150);
  const allOpen = top => opened(top, new Set(), () => true, 5000);

  const scalar = (v, other) => v.t === 's' ? `<span class="sy-s">${esc(JSON.stringify(v.v))}</span>` : `<span class="sy-n">${esc(shown(v, other))}</span>`;
  // What a folded object or array holds, on one line: its first values, with the objects and arrays in it as {…} and […].
  function preview(v) {
    const inner = x => x.t === 'o' ? (x.keys.length ? '{…}' : '{}') : x.t === 'a' ? (x.vals.length ? '[…]' : '[]')
      : x.t === 's' ? JSON.stringify(x.v.length > 40 ? x.v.slice(0, 40) + '…' : x.v) : x.v;
    const parts = v.t === 'o' ? v.keys.map((k, i) => `${k}: ${inner(v.vals[i])}`) : v.vals.map(inner);
    let text = '', cut = false;
    for (const part of parts) {
      if (text.length > 120) { cut = true; break; }
      text += (text ? ', ' : '') + part;
    }
    if (cut) text += ', …';
    return {text: v.t === 'o' ? `{${text}}` : `[${text}]`, cut};
  }
  // A folded object or array: what it holds, how many when that is cut short, and how many changes are inside.
  function folded(v, n) {
    const {text, cut} = preview(v), counts = [cut && size(v), n.state === 'in' && `${n.changes} ${n.changes === 1 ? 'change' : 'changes'}`].filter(Boolean);
    return `<span class="jt-pv">${esc(text)}</span>${counts.length ? `<span class="jt-n">${counts.join(' · ')}</span>` : ''}`;
  }
  const size = v => v.t === 'o' ? `${v.keys.length} ${v.keys.length === 1 ? 'key' : 'keys'}` : `${v.vals.length} ${v.vals.length === 1 ? 'item' : 'items'}`;
  const SIGNS = {add: '+', del: '−', mod: '~'};

  // An object or array shows 500 of its values at most: those that changed, then those beside them, then the first
  // ones. The source diff has the rest.
  const SHOWN = 500, BESIDE = 3;
  function picked(nodes) {
    const keep = new Set(), add = i => { if (i >= 0 && i < nodes.length && keep.size < SHOWN) keep.add(i); };
    const changed = [...nodes.keys()].filter(i => nodes[i].state !== 'same');
    changed.forEach(add);
    for (const i of changed) for (let k = i - BESIDE; k <= i + BESIDE; k++) add(k);
    for (let i = 0; i < nodes.length && keep.size < SHOWN; i++) add(i);
    return keep;
  }
  // The rows on show, and whether any object or array among them is open, or folded.
  function rowsHTML(t) {
    const open = t.state.open ??= firstOpen(t.top), out = [];
    let anyOpen = false, anyShut = false;
    const walk = (nodes, depth, parent) => {
      const keep = nodes.length > SHOWN ? picked(nodes) : null;
      // The values left out, counted in a row where they are.
      let left = [];
      const more = () => {
        if (!left.length) return;
        const changes = t.plain ? 0 : left.reduce((sum, n) => sum + n.changes, 0);
        out.push(`<div class="jt-r jt-more" role="treeitem" aria-level="${depth + 1}" tabindex="-1" data-id="${esc(parent)}/…${esc(left[0].id)}" style="--d:${depth}">` +
          `<span class="jt-sg"></span><span class="chev"></span><span class="jt-v">${left.length.toLocaleString('en')} more${changes ? `, with ${changes.toLocaleString('en')} ${changes === 1 ? 'change' : 'changes'}` : ''}</span></div>`);
        left = [];
      };
      for (const [i, n] of nodes.entries()) {
        if (keep && !keep.has(i)) { left.push(n); continue; }
        more();
        const v = valueOf(n), folds = box(v) && (v.t === 'o' ? v.keys.length : v.vals.length) > 0, isOpen = folds && open.has(n.id);
        if (folds) { if (isOpen) anyOpen = true; else anyShut = true; }
        const mark = t.plain || n.state === 'same' || n.state === 'in' ? '' : n.state;
        const key = n.label == null ? '' : `${n.index ? `<span class="jt-i">${esc(n.label)}</span>` : `<span class="jt-k">${esc(n.label || '""')}</span>`}<span class="jt-p">:</span>`;
        const what = n.state === 'mod' ? `<span class="jt-old">${scalar(n.a, n.b)}</span><span class="jt-to">→</span><span class="jt-new">${scalar(n.b, n.a)}</span>`
          : !box(v) ? scalar(v) : isOpen ? `<span class="jt-meta">${size(v)}</span>`
          : folded(v, n);
        out.push(`<div class="jt-r${mark ? ' ' + mark : ''}" role="treeitem" aria-level="${depth + 1}" tabindex="-1" data-id="${esc(n.id)}" style="--d:${depth}"` +
          `${folds ? ` aria-expanded="${isOpen}"` : ''}><span class="jt-sg">${SIGNS[mark] || ''}</span><span class="chev"></span>` +
          `${key}<span class="jt-v">${what}</span></div>`);
        if (isOpen) walk(kidsOf(n), depth + 1, n.id);
      }
      more();
    };
    walk(t.top, 0, '');
    return {html: out.join(''), anyOpen, anyShut};
  }
  const toolsHTML = rows => (rows.anyShut ? '<button type="button" class="link" data-jt-all="open">Expand all</button>' : '') +
    (rows.anyOpen ? '<button type="button" class="link" data-jt-all="shut">Collapse all</button>' : '');

  function mountTree(section, file) {
    const t = tree(file), list = section.querySelector('.jt'), tools = section.querySelector('.fd-tools');
    if (!list) return;
    // One row is in the tab order, the one the reader was on, and the arrows move between the rows.
    const roving = focus => {
      const row = (t.state.at != null && [...list.children].find(r => r.dataset.id === t.state.at)) || list.firstElementChild;
      if (!row) return;
      for (const other of list.querySelectorAll('.jt-r[tabindex="0"]')) if (other !== row) other.tabIndex = -1;
      row.tabIndex = 0;
      if (focus) row.focus();
    };
    const draw = focus => {
      const rows = rowsHTML(t);
      list.innerHTML = rows.html;
      tools.innerHTML = toolsHTML(rows);
      roving(focus);
    };
    const toggle = id => {
      if (t.state.open.has(id)) t.state.open.delete(id); else t.state.open.add(id);
      t.state.at = id;
    };
    roving(false);
    section.addEventListener('click', e => {
      const all = e.target.closest('[data-jt-all]');
      if (all) {
        const focused = document.activeElement === all;
        t.state.open = all.dataset.jtAll === 'open' ? allOpen(t.top) : new Set();
        draw(false);
        // The button is a new one, or its opposite when there is nothing left for it to do.
        if (focused) (tools.querySelector(`[data-jt-all="${all.dataset.jtAll}"]`) || tools.firstElementChild)?.focus({preventScroll: true});
        return;
      }
      const row = e.target.closest('.jt-r[aria-expanded]');
      // Selecting text in a row isn't folding it.
      if (!row || !getSelection().isCollapsed) return;
      toggle(row.dataset.id);
      draw(document.activeElement === row);
    });
    list.addEventListener('focusin', e => {
      const row = e.target.closest('.jt-r');
      if (row && row.dataset.id !== t.state.at) { t.state.at = row.dataset.id; roving(false); }
    });
    list.addEventListener('keydown', e => {
      const row = e.target.closest('.jt-r');
      if (!row || e.metaKey || e.ctrlKey || e.altKey) return;
      const rows = [...list.children], k = rows.indexOf(row), expanded = row.getAttribute('aria-expanded');
      const go = to => { if (to) { t.state.at = to.dataset.id; roving(true); } };
      const level = +row.getAttribute('aria-level');
      switch (e.key) {
        case 'ArrowDown': go(rows[k + 1]); break;
        case 'ArrowUp': go(rows[k - 1]); break;
        case 'Home': go(rows[0]); break;
        case 'End': go(rows[rows.length - 1]); break;
        case 'ArrowRight': if (expanded === 'false') { toggle(row.dataset.id); draw(true); } else if (expanded === 'true') go(rows[k + 1]); break;
        case 'ArrowLeft':
          if (expanded === 'true') { toggle(row.dataset.id); draw(true); }
          else go(rows.slice(0, k).reverse().find(r => +r.getAttribute('aria-level') < level));
          break;
        case 'Enter': case ' ': if (expanded) { toggle(row.dataset.id); draw(true); } break;
        default: return;
      }
      e.preventDefault();
      e.stopPropagation();
    });
  }

  // Draws a file's preview again in its card, for another view, and leaves the diff under it as it is.
  function redraw(container, file, chosen) {
    const section = container.querySelector('.formatted-diff');
    if (!section) return;
    const template = document.createElement('template'), pressed = section.contains(document.activeElement) && document.activeElement.dataset.fview;
    template.innerHTML = html(file, chosen);
    section.replaceWith(template.content);
    mount(container, file, chosen);
    // The button that chose the view keeps the keyboard's place.
    if (pressed) container.querySelector(`[data-fview="${pressed}"]`)?.focus({preventScroll: true});
  }

  function mount(container, file, chosen) {
    const p = file.formatted, section = container.querySelector('.formatted-diff');
    if (!p || p.note || !section) return;
    const current = view(file, chosen), state = stateOf(file);
    // A table or a tree drawn again is where the reader left it.
    const scroller = section.querySelector('.format-scroll');
    if (scroller) {
      scroller.scrollTop = state.scroll[current] || 0;
      scroller.addEventListener('scroll', () => { state.scroll[current] = scroller.scrollTop; }, {passive: true});
    }
    if (current === 'tree') mountTree(section, file);
    if (current === 'hex') HexDiff.mount(section, file, state);
    if (current !== 'rendered') return;
    const roots = [...section.querySelectorAll('[data-markdown]')];
    try {
      if (!window.marked) throw new Error('Markdown renderer is unavailable. Regenerate this report.');
      for (const root of roots) {
        if (!root.isConnected) continue;
        const source = p[root.dataset.markdown];
        if (source == null) { root.textContent = 'No file'; continue; }
        root.replaceChildren(markdown(source));
      }
    } catch (error) { for (const root of roots) if (root.isConnected) root.textContent = `Preview unavailable: ${error.message}`; }
  }
  return {html, mount, redraw, view};
})();
