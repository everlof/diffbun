// A binary file's versions as xxd shows bytes: each row an offset, sixteen bytes in hex in pairs, and those bytes as
// text. The versions are lined up the way a diff lines up lines, so a byte put in or taken out is one change and not
// a change to every byte after it. A changed row shows before (−) and after (+), with the bytes that changed marked,
// and what didn't change is folded.
const HexDiff = (() => {
  const esc = value => String(value ?? '').replace(/[&<>"']/g, c => ({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]));
  const ROW = 16, CONTEXT = 2, FIRST = 400, MORE = 400, UNFOLD = 256;
  const HEX = Array.from({length: 256}, (_, i) => i.toString(16).padStart(2, '0'));
  const CHAR = Array.from({length: 256}, (_, i) => i >= 0x20 && i < 0x7f ? esc(String.fromCharCode(i)) : '.');
  const count = n => n.toLocaleString('en');
  const bytesText = n => `${count(n)} ${n === 1 ? 'byte' : 'bytes'}`;

  // Both versions' bytes, from the page's base64, once. A side the file doesn't have is null.
  function bytesOf(file) {
    if (file._bytes) return file._bytes;
    const b = file.formatted?.bytes || {};
    const decode = text => {
      if (text == null) return null;
      const raw = atob(text), out = new Uint8Array(raw.length);
      for (let i = 0; i < raw.length; i++) out[i] = raw.charCodeAt(i);
      return out;
    };
    return file._bytes = {old: decode(b.old), new: decode(b.new)};
  }
  const has = file => !!file.formatted?.bytes;

  // ---------------------------------------------------------------------------------------------------------------
  // Lining the versions up

  // What changed from a to b, in order: each change takes da bytes out of a at a and puts db bytes of b in at b, and
  // the bytes between two changes are the same. The shortest such list (Myers) when it is quick to find; when it
  // isn't, bytes are compared at the same offsets, which lines up changes made in place, and lined is false when the
  // versions' lengths differ too.
  function align(a, b) {
    const n = a.length, m = b.length;
    let s = 0, e = 0;
    while (s < n && s < m && a[s] === b[s]) s++;
    while (e < n - s && e < m - s && a[n - 1 - e] === b[m - 1 - e]) e++;
    const N = n - s - e, M = m - s - e;
    if (!N && !M) return {changes: [], lined: true};
    if (!N || !M) return {changes: [{a: s, da: N, b: s, db: M}], lined: true};
    const changes = shortest(a, b, s, N, M);
    return changes ? {changes: joined(changes, a, b), lined: true} : {changes: inPlace(a, b, s, N, M), lined: N === M};
  }

  // A shortest list can split one change around a byte that happens to match, as eight bytes taken out showing as
  // six and two. A run of bytes only taken out, or only put in, slides along while the byte it gives up is the one
  // it takes on; two changes a few bytes apart join when one can slide up to the other.
  function joined(changes, a, b) {
    const out = [];
    for (const next of changes) {
      const prev = out[out.length - 1];
      if (prev) {
        const gap = next.a - prev.a - prev.da;
        if (gap > 0 && gap <= 8) {
          // The bytes a run of one side (bytes, from at, length) would give up and take on, sliding by gap.
          const slides = (bytes, at, length, by) => {
            for (let k = 1; k <= Math.abs(by); k++) {
              const give = by < 0 ? at + length - k : at + k - 1, take = by < 0 ? at - k : at + length + k - 1;
              if (bytes[give] !== bytes[take]) return false;
            }
            return true;
          };
          const pure = c => c.da === 0 ? [b, c.b, c.db] : c.db === 0 ? [a, c.a, c.da] : null;
          if (pure(next) && slides(...pure(next), -gap)) { next.a -= gap; next.b -= gap; }
          else if (pure(prev) && slides(...pure(prev), gap)) { prev.a += gap; prev.b += gap; }
        }
        if (next.a === prev.a + prev.da && next.b === prev.b + prev.db) { prev.da += next.da; prev.db += next.db; continue; }
      }
      out.push({...next});
    }
    return out;
  }

  // The move into diagonal k at step d, from the furthest points of step d - 1 (get): down from k + 1, a byte put in,
  // or right from k - 1, a byte taken out, whichever gets further without leaving the versions. Null when neither
  // can.
  function move(get, k, d, N, M) {
    const right = k > -d ? get(k - 1) : -1, down = k < d ? get(k + 1) : -1;
    const rightOK = right >= 0 && right < N, downOK = down >= 0 && down - k <= M;
    if (downOK && (!rightOK || right < down)) return {x: down, down: true};
    return rightOK ? {x: right + 1, down: false} : null;
  }
  const MAX_D = 1000, MAX_WORK = 2e7;
  function shortest(a, b, s, N, M) {
    const limit = Math.min(N + M, MAX_D), off = limit + 1, V = new Int32Array(2 * limit + 3).fill(-1), trace = [];
    const get = k => V[off + k];
    let work = 0;
    for (let d = 0; d <= limit; d++) {
      trace.push(V.slice(off - d - 1, off + d + 2));
      for (let k = -d; k <= d; k += 2) {
        const step = d === 0 ? {x: 0} : move(get, k, d, N, M);
        if (!step) { V[off + k] = -1; continue; }
        let x = step.x, y = x - k;
        const from = x;
        while (x < N && y < M && a[s + x] === b[s + y]) { x++; y++; }
        work += x - from + 1;
        V[off + k] = x;
        if (x === N && y === M) return walkBack(trace, d, N, M, s);
      }
      if (work > MAX_WORK) return null;
    }
    return null;
  }
  // The changes on the way to (N, M), from the furthest points each step reached.
  function walkBack(trace, D, N, M, s) {
    const same = [];
    let x = N, y = M;
    for (let d = D; d > 0; d--) {
      const T = trace[d], k = x - y, step = move(j => T[j + d + 1], k, d, N, M);
      const mx = step.x, my = mx - k;
      if (x > mx) same.push([mx, my, x - mx]);
      if (step.down) { x = mx; y = my - 1; } else { x = mx - 1; y = my; }
    }
    if (x > 0) same.push([0, 0, x]);
    const changes = [];
    let cx = 0, cy = 0;
    for (const [sx, sy, length] of same.reverse()) {
      if (sx > cx || sy > cy) changes.push({a: s + cx, da: sx - cx, b: s + cy, db: sy - cy});
      cx = sx + length;
      cy = sy + length;
    }
    if (cx < N || cy < M) changes.push({a: s + cx, da: N - cx, b: s + cy, db: M - cy});
    return changes;
  }
  function inPlace(a, b, s, N, M) {
    const changes = [], L = Math.min(N, M);
    for (let i = 0; i < L;) {
      if (a[s + i] === b[s + i]) { i++; continue; }
      let j = i + 1;
      while (j < L && a[s + j] !== b[s + j]) j++;
      changes.push({a: s + i, da: j - i, b: s + i, db: j - i});
      i = j;
    }
    if (N !== M) changes.push({a: s + L, da: N - L, b: s + L, db: M - L});
    return changes;
  }

  // ---------------------------------------------------------------------------------------------------------------
  // Rows

  // The file's rows, worked out once: for a changed file, its blocks of changed rows in order and the rows between
  // them; for an added or a deleted one, the rows of the side it has.
  function model(file) {
    if (file._hex) return file._hex;
    const {old: a, new: b} = bytesOf(file);
    if (!a || !b) {
      const side = a ? 'old' : 'new', bytes = a || b;
      return file._hex = {plain: side, bytes, rows: Math.ceil(bytes.length / ROW),
        note: `${side === 'old' ? 'Deleted' : 'Added'} file: ${bytesText(bytes.length)}.`};
    }
    const {changes, lined} = align(a, b), cut = new Uint8Array(a.length), put = new Uint8Array(b.length);
    let removed = 0, added = 0;
    const blocks = [];
    for (const c of changes) {
      cut.fill(1, c.a, c.a + c.da);
      put.fill(1, c.b, c.b + c.db);
      removed += c.da;
      added += c.db;
      // The rows a change is in: those with bytes it took out or put in, and a row it split in two.
      const rows = (at, length) => length ? [Math.floor(at / ROW), Math.floor((at + length - 1) / ROW)] : at % ROW ? [Math.floor(at / ROW), Math.floor(at / ROW)] : null;
      const old = rows(c.a, c.da), cur = rows(c.b, c.db);
      // Where the change is among the after version's rows, which the rows that didn't change are counted in.
      const lo = cur ? cur[0] : c.b / ROW, hi = cur ? cur[1] + 1 : lo;
      const last = blocks[blocks.length - 1];
      if (last && (lo <= last.hi || old && last.old && old[0] <= last.old[1] + 1)) {
        if (old) last.old = last.old ? [Math.min(last.old[0], old[0]), Math.max(last.old[1], old[1])] : old;
        if (cur) last.cur = last.cur ? [Math.min(last.cur[0], cur[0]), Math.max(last.cur[1], cur[1])] : cur;
        last.hi = Math.max(last.hi, hi);
      } else blocks.push({old, cur, lo, hi});
    }
    const places = blocks.length;
    const what = [removed && `${count(removed)} removed`, added && `${count(added)} added`].filter(Boolean).join(' and ');
    const note = !changes.length ? 'No byte changes.'
      : `${count(a.length)} → ${bytesText(b.length)}: ${what}, in ${count(places)} ${places === 1 ? 'place' : 'places'}.` +
        (lined ? ' What didn’t change is folded.' : ' Too different to line up: bytes are compared at the same offsets.');
    return file._hex = {a, b, cut, put, blocks, rows: Math.ceil(b.length / ROW), note};
  }

  // What shows, in order: rows of the after version that didn't change (same), a block's rows before (old) and after
  // (new) in pairs, and folds where many rows didn't change, each with its id and the rows it hides.
  function items(m, unfolded) {
    const out = [];
    if (m.plain) {
      for (let r = 0; r < m.rows; r++) out.push({t: 'plain', r});
      return out;
    }
    const same = (from, to, id, lead, tail) => {
      // A gap shows CONTEXT rows next to a change on either side of it, and folds the rest; what the reader unfolded
      // shows from its top.
      const shown = unfolded[id] || 0;
      const head = lead ? 0 : CONTEXT, foot = tail ? 0 : CONTEXT;
      if (to - from <= head + foot + 1 + shown) { for (let r = from; r < to; r++) out.push({t: 'same', r}); return; }
      for (let r = from; r < from + head + shown; r++) out.push({t: 'same', r});
      out.push({t: 'fold', id, from: from + head + shown, to: to - foot});
      for (let r = to - foot; r < to; r++) out.push({t: 'same', r});
    };
    let at = 0;
    m.blocks.forEach((block, i) => {
      same(at, Math.ceil(block.lo), `g${i}`, i === 0, false);
      const old = block.old ? block.old[1] - block.old[0] + 1 : 0, cur = block.cur ? block.cur[1] - block.cur[0] + 1 : 0;
      for (let k = 0; k < Math.max(old, cur); k++) {
        if (k < old) out.push({t: 'old', r: block.old[0] + k});
        if (k < cur) out.push({t: 'new', r: block.cur[0] + k});
      }
      at = Math.ceil(block.hi);
    });
    same(at, m.rows, `g${m.blocks.length}`, false, true);
    return out;
  }

  // One row: its sign, its offset, its bytes in hex in pairs, and as text, with the marked bytes in runs.
  function rowHTML(kind, bytes, marked, r) {
    const from = r * ROW, to = Math.min(from + ROW, bytes.length);
    let hex = '', text = '', on = false;
    for (let i = from; i < to; i++) {
      const x = marked ? marked[i] : 0;
      if (i > from && i % 2 === 0) {
        if (on) { hex += '</i>'; text += '</i>'; on = false; }
        hex += ' ';
      }
      if (x && !on) { hex += '<i>'; text += '<i>'; on = true; }
      else if (!x && on) { hex += '</i>'; text += '</i>'; on = false; }
      hex += HEX[bytes[i]];
      text += CHAR[bytes[i]];
    }
    if (on) { hex += '</i>'; text += '</i>'; }
    const sign = kind === 'old' ? '−' : kind === 'new' ? '+' : '';
    return `<div class="hx-r${kind === 'old' ? ' del' : kind === 'new' ? ' add' : ''}"><span class="hx-sg">${sign}</span>` +
      `<span class="hx-o">${from.toString(16).padStart(8, '0')}</span><span class="hx-h">${hex}</span><span class="hx-t">${text}</span></div>`;
  }

  function rowsHTML(file, state) {
    const m = model(file), list = items(m, state.unfolded), shown = Math.min(list.length, state.shown);
    let html = '';
    for (let i = 0; i < shown; i++) {
      const it = list[i];
      if (it.t === 'fold') {
        // A click shows UNFOLD rows at most: a longer fold says how much of it.
        const bytes = Math.min(it.to * ROW, m.b.length) - it.from * ROW, part = it.to - it.from > UNFOLD ? `${count(UNFOLD * ROW)} of ` : '';
        html += `<button type="button" class="hx-fold" data-hx-gap="${it.id}">Show ${part}${bytesText(bytes)} that didn’t change</button>`;
      }
      else if (it.t === 'plain') html += rowHTML('plain', m.bytes, null, it.r);
      else if (it.t === 'old') html += rowHTML('old', m.a, m.cut, it.r);
      else html += rowHTML(it.t, m.b, m.put, it.r);
    }
    if (shown < list.length) {
      const rest = list.length - shown;
      html += `<button type="button" class="hx-fold" data-hx-more>Show ${count(rest)} more ${rest === 1 ? 'row' : 'rows'}</button>`;
    }
    return html;
  }

  // The view: what changed, then the rows. state keeps what the reader unfolded while the card is drawn again.
  function html(file, state, title) {
    if (!state.hex) state.hex = {unfolded: {}, shown: FIRST};
    const m = model(file);
    return `<p class="format-note">${esc(m.note)}</p><div class="format-scroll hx" role="region" aria-label="${esc(title)}" tabindex="0">${rowsHTML(file, state.hex)}</div>`;
  }

  function mount(section, file, state) {
    const list = section.querySelector('.hx');
    if (!list) return;
    list.addEventListener('click', e => {
      const fold = e.target.closest('.hx-fold');
      if (!fold) return;
      const hex = state.hex, gap = fold.dataset.hxGap;
      if (gap) hex.unfolded[gap] = (hex.unfolded[gap] || 0) + UNFOLD;
      else hex.shown += MORE;
      // What was unfolded stays where it was, and the next fold takes the focus the button had.
      const top = list.scrollTop, index = [...list.querySelectorAll('.hx-fold')].indexOf(fold), focused = document.activeElement === fold;
      list.innerHTML = rowsHTML(file, hex);
      list.scrollTop = top;
      if (focused) (list.querySelectorAll('.hx-fold')[index] || list).focus({preventScroll: true});
    });
  }

  return {has, html, mount, bytesOf, align};
})();
