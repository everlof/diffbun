// All six views share the review's filtered files and path search. Keep the
// expensive work behind the relevant tab, and keep only data in the caches.
function createVisualOverview({$, esc, fmt, plural, share, uiIcon, pathHTML, countsHTML, byPath, changeRowsHTML, contentLines,
  commits, files, threshold, version, goFile, revealLine}) {
  const dialog = $("#map-dialog"), tabs = $("#visual-views"), body = $("#visual-body"), key = $("#visual-key");
  const count = $("#map-count");
  const views = {
    folders: ["Folders", "Folder treemap", '<rect x="1.5" y="2" width="13" height="12" rx="1.5"/><path d="M7 2v12m0-7h7.5"/>'],
    moves: ["Moves", "Code moves", '<path d="M1.5 4h3c4 0 3 8 7 8h3m-3-3 3 3-3 3M1.5 12h3c4 0 3-8 7-8h3m-3-3 3 3-3 3"/>'],
    strips: ["File strips", "File strips", '<path d="M2 3h7m3 0h2M2 8h2m3 0h7M2 13h4m3 0h5" stroke-width="2.5"/>'],
    timeline: ["Timeline", "Commit timeline", '<circle cx="8" cy="8" r="3"/><path d="M1 8h4m6 0h4M8 1v1m0 12v1"/>'],
    api: ["API surface", "API surface", '<path d="m5 4-4 4 4 4m6-8 4 4-4 4M9 2 7 14"/>'],
    graph: ["Change map", "Change map", '<rect x="5" y="1.5" width="6" height="4" rx="1"/><path d="M8 6v2m-5 2V8h10v2"/><rect x="1" y="10.5" width="5" height="4" rx="1"/><rect x="10" y="10.5" width="5" height="4" rx="1"/>'],
  };
  const path = f => `<span class="vis-path" title="${esc(f.path)}">${pathHTML(f.path)}</span>`;
  const jump = (f, l) => `data-jump="${f.i}"` + (l ? ` data-row="${l.hi}:${l.li}"` : "");
  const lineLink = (f, l) => `<button class="link" ${jump(f, l)} title="${esc(f.path)}">${l.o ? "Old line " + l.o : "Line " + l.n}</button>`;
  const sum = (items, prop) => items.reduce((total, item) => total + item[prop], 0);
  const empty = text => `<div class="vis-empty">${text}</div>`;
  const swatch = (color, label) => `<span><i style="background:var(--${color})"></i>${label}</span>`;
  const changes = f => countsHTML(f.add, f.del);
  let active, scope, matches, page, stack, moveGroups, timeline, apiKind, apiFile, localMoves;
  let redraw, clearHint;
  function setHint(element, text) {
    if (element.textContent !== text) element.textContent = text;
  }
  const charts = {folders, moves, strips, timeline: historyView, api: surface};
  const narrow = matchMedia("(max-width: 580px)");
  narrow.addEventListener("change", () => { if (active === "folders" && dialog.open) paint(); });

  function select(next, shown) {
    const names = Object.keys(views).filter(name => {
      if (name === "graph") return shown.length > 1;
      if (name === "timeline") return commits.length && shown.some(f => f.commits.length);
      if (name === "moves") {
        const paths = new Set(shown.map(f => f.path));
        return shown.some(f => movesIn(f).some(({move}) => paths.has(move.path)));
      }
      if (name === "api") return shown.some(f => apiSource(f) && declarations(f).length);
      if (name === "strips") return shown.some(f => f.changed.length);
      return true;
    });
    if (!names.includes(next)) next = "folders";
    if (tabs.dataset.names !== names.join()) {
      tabs.dataset.names = names.join();
      tabs.hidden = names.length < 2;
      tabs.innerHTML = names.map(name => {
        const [label, title, icon] = views[name];
        return `<button data-view="${name}" title="${title}" aria-label="${title}">${uiIcon(icon)}<span class="lbl">${label}</span></button>`;
      }).join("");
    }
    for (const tab of tabs.children) {
      const current = tab.dataset.view === next;
      tab.classList.toggle("on", current);
      tab.setAttribute("aria-pressed", current);
    }
    $("#map-title").textContent = views[next][1];
    const close = next === "graph" ? "Close change map" : "Close visuals";
    $("#map-close").setAttribute("aria-label", close);
    $("#map-close").title = close + " (Esc)";
    body.hidden = next === "graph";
    if (body.hidden) clear();
    return next;
  }

  function clear() {
    observer.disconnect();
    redraw = clearHint = active = matches = scope = moveGroups = timeline = tiles = stack = null;
    body.replaceChildren();
    key.replaceChildren();
  }
  function render(view, filtered, shown) {
    active = view;
    matches = filtered;
    scope = shown;
    page = apiPage = 0;
    stack = [];
    localMoves = false;
    apiKind = apiFile = null;
    paint();
  }
  function paint() {
    observer.disconnect();
    redraw = clearHint = null;
    key.replaceChildren();
    count.textContent = plural(matches.length, "file");
    body.dataset.view = active;
    if (!matches.length) body.innerHTML = empty("No matching files. Try another path.");
    else charts[active]();
  }
  // The number of rendered paths, file rows and code excerpts is bounded
  // independently of the size of the diff. Paging never drops a file.
  function pager(total, size, index = page, attr = "page") {
    if (total <= size) return "";
    const arrow = (n, label, d) => n < 0 || n * size >= total ? "" :
      `<button class="icon-btn" data-${attr}="${n}" title="${label}" aria-label="${label}">${uiIcon(`<path d="${d}"/>`)}</button>`;
    return `<div class="vis-pages">${arrow(index - 1, "Previous page", "m10 3-5 5 5 5")}` +
      `${fmt(index * size + 1)}–${fmt(Math.min((index + 1) * size, total))} of ${fmt(total)}${arrow(index + 1, "Next page", "m6 3 5 5-5 5")}</div>`;
  }
  function list(title, html, footer = "") {
    return `<section class="vis-side"><div class="vis-head">${title}</div><div class="vis-scroll">${html}</div>${footer}</section>`;
  }

  // Split along the longer axis, near half the changed lines. When a single
  // directory dominates the comparison, expose its children on the same level.
  function tilesFor(group, compact) {
    const children = parent => {
      const dirs = new Map();
      for (const f of parent.files) {
        if (!f.size) continue;
        const end = f.path.indexOf("/", parent.prefix.length);
        const name = end < 0 ? f.path : f.path.slice(0, end + 1);
        // A path is there twice when a link replaced the file: one deleted and one added, each a tile of its own.
        const id = end < 0 ? f : name;
        if (!dirs.has(id)) dirs.set(id, {prefix: name, files: [], size: 0, focus: 0});
        const item = dirs.get(id);
        item.files.push(f);
        item.size += f.size;
        item.focus += f.focus;
      }
      return [...dirs.values()];
    };
    const bySize = (a, b) => b.size - a.size;
    let items = children(group).sort(bySize);
    const total = sum(items, "size");
    while (items[0]?.files.length > 1 && items[0].size > total * 0.32) {
      items = children(items[0]).concat(items.slice(1)).sort(bySize);
    }
    // A very small tile is impossible to point at. Give the tail a drill-down
    // of its own, preserving its actual total area.
    const cut = items.findIndex((g, i) => i >= (compact ? 7 : 16) || i >= 3 && g.size < total * (compact ? 0.04 : 0.017));
    if (cut > 0 && cut < items.length - 1) {
      const rest = items.splice(cut);
      items.push({other: true, prefix: group.prefix, size: sum(rest, "size"), focus: sum(rest, "focus"), files: rest.flatMap(g => g.files)});
    }
    return items;
  }
  function place(items, x, y, w, h) {
    if (items.length === 1) {
      Object.assign(items[0], {x, y, w, h});
      return;
    }
    const half = sum(items, "size") / 2;
    let n = 1, area = items[0].size;
    while (n + 1 < items.length && area + items[n].size / 2 < half) area += items[n++].size;
    const k = area / (2 * half);
    if (w >= h) {
      place(items.slice(0, n), x, y, w * k, h);
      place(items.slice(n), x + w * k, y, w * (1 - k), h);
    } else {
      place(items.slice(0, n), x, y, w, h * k);
      place(items.slice(n), x, y + h * k, w, h * (1 - k));
    }
  }
  let tiles;
  function folders() {
    const group = stack.at(-1) || {prefix: "", files: matches};
    const sorted = group.files.slice().sort((a, b) => b.size - a.size);
    const total = sum(sorted, "size");
    tiles = tilesFor(group, narrow.matches);
    count.textContent = plural(sorted.length, "file") + (total ? " · " + plural(total, "changed line") : "");
    const max = Math.max(0, ...tiles.map(t => t.focus / t.size));
    if (max) key.innerHTML = `Focus ≥ ${threshold()}<span>0% <b class="vis-ramp"></b> ${esc(share(max, 1))}</span>`;
    const crumbs = ["All files", ...stack.map(t => t.other ? "Other files" : t.prefix.slice(0, -1))].map((s, i) =>
      i === stack.length ? `<strong>${esc(s)}</strong>` : `<button class="link" data-level="${i}">${esc(s)}</button>`).join(" / ");
    const size = 40;
    const rows = sorted.slice(page * size, (page + 1) * size).map(f =>
      `<a class="vis-rank" ${jump(f)} href="#file=${encodeURIComponent(f.path)}">${path(f)}<span>${f.size ? changes(f) : f.bin ? "Binary" : "No line edits"}</span>` +
      (f.size ? `<span class="vis-meter"><i style="width:${100 * f.size / sorted[0].size}%;--split:${100 * f.add / f.size}%"></i></span>` : "") + "</a>").join("");
    const hint = "Area shows changed lines. " + (tiles.some(t => t.files.length > 1) ? "Select a folder to zoom in." : "Select a file to open its diff.");
    body.innerHTML = `<section class="vis-main"><div class="vis-head"><div class="vis-crumbs">${crumbs}</div>` +
      (max ? `<span>${plural(sum(sorted, "focus"), "focus line")}</span>` : "") +
      `</div><div id="vis-tree"></div><div class="vis-note" id="tree-info"></div></section>` +
      list("Files by changed lines", rows, pager(sorted.length, size));
    const tree = $("#vis-tree"), info = $("#tree-info");
    if (!total) {
      tree.innerHTML = empty("These files have no line edits. Open a file to see its diff.");
      return;
    }
    clearHint = () => { setHint(info, hint); };
    clearHint();
    drawChart(tree, (width, height) => {
      place(tiles, 0, 0, width, height);
      tree.innerHTML = tiles.map((t, i) => {
        const {x, y, w, h, files, size, focus} = t;
        const file = files.length === 1 ? files[0] : null;
        const name = t.other ? "Other files" : file ? file.name : t.prefix.split("/").at(-2);
        const parent = t.other ? "" : (file ? file.dir : t.prefix.slice(0, -name.length - 1)).slice(group.prefix.length);
        const heat = max ? Math.round(100 * focus / size / max) : 0;
        const label = file ? file.path : t.other ? "Other files" : t.prefix;
        t.hint = `${label} · ${plural(files.length, "file")} · ${fmt(size)} changed · ${fmt(focus)} in focus (${share(focus, size)})`;
        const large = w > 180 && h > 106;
        const attr = file ? `${jump(file)} href="#file=${encodeURIComponent(file.path)}"` : `href="#folder"`;
        // A name that would be cut after a few letters says less than none: the line under the map has the whole of it.
        const named = h > 19 && (w > 110 || w > 20 + 7.5 * name.length);
        const icon = !file && !t.other && w > 110 ? uiIcon('<path d="M1.5 4a1 1 0 0 1 1-1H6l1.5 2H14v8H1.5Z"/>') : "";
        return `<a class="vis-tile${large ? " large" : ""}" data-tile="${i}" ${attr} aria-label="${esc(t.hint)}"` +
          ` style="left:${x}px;top:${y}px;width:${w}px;height:${h}px;--heat:${heat}%">` +
          (large && parent ? `<small>${esc(parent)}</small>` : "") +
          (named ? `<b>${icon}<span>${esc(name)}</span></b>` : "") +
          (named && h > 53 ? `<span>${fmt(size)}${w > 144 ? " lines" : ""}${large && !file ? " · " + plural(files.length, "file") : ""}</span>` : "") + "</a>";
      }).join("");
    });
  }
  // Only geometry-dependent charts need a resize pass. Ignore notifications
  // from replaced charts and the observer's initial delivery.
  const observer = new ResizeObserver(() => redraw?.());
  function drawChart(element, draw) {
    observer.disconnect();
    let w, h;
    redraw = () => {
      if (!element.isConnected || !element.clientWidth || !element.clientHeight) return;
      if (w === element.clientWidth && h === element.clientHeight) return;
      draw(w = element.clientWidth, h = element.clientHeight);
    };
    redraw();
    observer.observe(element);
  }

  // A move has a record at both ends. Count only the new side, and allow a
  // path query to match either end of a route within the visible review.
  const moveCache = new WeakMap();
  function movesIn(f) {
    if (!moveCache.has(f)) {
      const pairs = [];
      for (const id in f.details) {
        const move = f.details[id].move;
        if (move?.side !== "o") continue;
        const [hi, li] = id.split(":");
        const line = f.hunks[hi]?.lines[li];
        if (line?.t === 1) pairs.push({line, move});
      }
      moveCache.set(f, pairs);
    }
    return moveCache.get(f);
  }
  let route, routePage;
  function moves() {
    const visible = new Set(matches), byPath = new Map(scope.map(f => [f.path, f]));
    const pairs = new Map();
    for (const to of scope) for (const {line, move} of movesIn(to)) {
      const from = byPath.get(move.path), old = from?.hunks[move.hunk]?.lines[move.row];
      if (!old || !visible.has(to) && !visible.has(from)) continue;
      const id = from.i + ":" + to.i;
      if (!pairs.has(id)) pairs.set(id, {from, to, edits: 0, rows: []});
      const pair = pairs.get(id);
      if (move.edited) pair.edits++;
      pair.rows.push({old, line});
    }
    const all = [...pairs.values()];
    const other = all.filter(t => t.from !== t.to), same = all.filter(t => t.from === t.to);
    moveGroups = (same.length && (!other.length || localMoves) ? same : other).sort((a, b) => b.rows.length - a.rows.length);
    if (!moveGroups.length) {
      body.innerHTML = empty("No matched moves for these paths.");
      return;
    }
    if (same.length && other.length) key.innerHTML = `<div class="seg">${["Between files", "Within files"].map((s, i) =>
      `<button data-local="${i}" aria-pressed="${localMoves === !!i}" class="${localMoves === !!i ? "on" : ""}">${s}</button>`).join("")}</div>`;
    const size = 8, start = page * size, groups = moveGroups.slice(start, start + size);
    count.textContent = plural(moveGroups.reduce((n, p) => n + p.rows.length, 0), "matched line") + " · " + plural(moveGroups.length, "file pair");
    body.innerHTML = `<section class="vis-main"><div class="vis-head vis-cols"><span>Original file</span><span>New location</span></div>` +
      `<div class="vis-flow-wrap"><div id="vis-flow"></div></div><div class="vis-note" id="flow-info"></div>` +
      pager(moveGroups.length, size) + '</section><div id="vis-inspector"></div>';
    route = start;
    routePage = 0;
    const field = $("#vis-flow");
    field.style.setProperty("--routes", groups.length);
    const info = $("#flow-info");
    clearHint = () => { setHint(info, "Select a band to compare matched lines."); };
    clearHint();
    drawChart(field, (w, h) => {
      const left = new Map(), right = new Map();
      for (const pair of groups) for (const [map, f] of [[left, pair.from], [right, pair.to]]) {
        if (!map.has(f)) map.set(f, {f, lines: 0, links: []});
        const entry = map.get(f);
        entry.links.push(pair);
        entry.lines += pair.rows.length;
      }
      const col = Math.min(196, Math.round(w * 0.3)), end = w - col;
      const max = Math.max(left.size, right.size);
      const total = groups.reduce((n, g) => n + g.rows.length, 0);
      const dirs = max * 58 <= h && w > 530;
      const gapNeeded = dirs ? 38 : 20;
      // A few lines make a ribbon, not a wall.
      const unit = Math.min(12, h * 0.36 / groups[0].rows.length, h * 0.58 / total, (h - gapNeeded * max) / total);
      let labels = "";
      for (const [map, side] of [[left, "from"], [right, "to"]]) {
        const gap = (h - unit * total) / map.size;
        let y = gap / 2;
        for (const entry of map.values()) {
          const {f, links, lines} = entry;
          const center = y + lines * unit / 2;
          const sub = dirs ? `<small>${esc(f.dir.slice(0, -1))}</small>` : "";
          labels += `<a class="vis-end ${side}" ${jump(f)} href="#file=${encodeURIComponent(f.path)}" title="${esc(f.path)}"` +
            ` style="width:${col}px;top:${center}px"><span>${sub}<b>${esc(f.name)}</b></span><strong>${fmt(lines)}</strong></a>`;
          for (const link of links) {
            link[side + "Y"] = y + link.rows.length * unit / 2;
            y += link.rows.length * unit;
          }
          y += gap;
        }
      }
      const bands = groups.map((g, i) => {
        const a = g.fromY, b = g.toY, k = Math.max(2, unit * g.rows.length);
        const d = `M${col} ${a} C${w * 0.56} ${a} ${w * 0.44} ${b} ${end} ${b}`;
        const name = `${g.from.path} to ${g.to.path}, ${plural(g.rows.length, "matched line")}`;
        return `<g data-route="${start + i}" role="button" tabindex="0" aria-label="${esc(name)}" aria-pressed="${route === start + i}" style="--band:${colors[i % colors.length]}">` +
          `<path d="${d}" stroke-width="${k}"/><path d="${d}" stroke="transparent" stroke-width="${Math.max(14, k)}"/></g>`;
      }).join("");
      field.innerHTML = labels + `<svg width="${w}" height="${h}" fill="none">${bands}</svg>`;
    });
    routeDetail();
  }
  const colors = ["#437fdb", "#159e91", "#a46bd1", "#e08746", "#da6282", "#779a38"];
  function routeDetail() {
    for (const band of body.querySelectorAll("[data-route]")) band.setAttribute("aria-pressed", +band.dataset.route === route);
    const {from, to, rows, edits} = moveGroups[route];
    const size = 24;
    const loc = (f, label) => `<div class="vis-location">${label}<a ${jump(f)} href="#file=${encodeURIComponent(f.path)}">${path(f)}</a></div>`;
    const detail = `<div class="vis-summary">${loc(from, "From")}${loc(to, "To")}</div>` +
      rows.slice(routePage * size, (routePage + 1) * size).map(({old, line}) =>
        `<div class="vis-match"><div>${lineLink(from, old)}${lineLink(to, line)}</div>${changeRowsHTML([old.x.trim()], [line.x.trim()])}</div>`).join("");
    $("#vis-inspector").innerHTML = list(plural(rows.length, "matched line") + (edits ? `<span>${fmt(edits)} with edits</span>` : ""), detail,
      pager(rows.length, size, routePage, "route-page"));
  }

  // At most two paths per strip, independent of file length. Each bin keeps
  // the highest-scoring line so both clicks and keyboard jumps are exact.
  const stripCache = new WeakMap();
  const bins = 96;
  function stripsFor(f) {
    const cached = stripCache.get(f);
    if (cached?.version === version()) return cached;
    const last = f.hunks.at(-1), full = f.st !== "A" && f.st !== "D" ? contentLines(f) : null;
    const partial = !full && f.st !== "A" && f.st !== "D";
    const length = full ? full.length : f.st === "A" ? f.add : f.st === "D" ? 0 : last.ns + Math.max(0, last.nl - 1);
    const before = partial ? last.os + Math.max(0, last.ol - 1) : length + f.del - f.add;
    const result = {version: version(), partial};
    for (const [side, n] of [["o", before], ["n", length]]) {
      const peaks = [], count = Math.min(bins, n);
      let peak;
      for (const l of f.changed) {
        if (!l[side]) continue;
        const x = Math.floor((l[side] - 1) * count / n);
        if (!peaks[x] || (peaks[x].s ?? -1) < (l.s ?? -1)) peaks[x] = l;
        if (!peak || (peak.s ?? -1) < (l.s ?? -1)) peak = l;
      }
      const paths = ["", ""];
      peaks.forEach((l, i) => {
        paths[+(l.s != null && l.s >= threshold())] += `M${i} 0v1h1V0Z`;
      });
      result[side] = {peak, count, peaks, paths};
    }
    stripCache.set(f, result);
    return result;
  }
  function stripRow(f, focus) {
    const result = stripsFor(f);
    const pair = ["o", "n"].map(side => {
      const {peak, count, paths} = result[side], label = side === "o" ? "Before" : "After";
      const grid = `<svg viewBox="0 0 ${count || 1} 1" preserveAspectRatio="none" aria-hidden="true"><path d="${paths[0]}"/><path d="${paths[1]}"/></svg>`;
      if (!peak) return `<span class="vis-strip">${label}${count ? grid : "<i></i>"}</span>`;
      return `<a class="vis-strip" href="#file=${encodeURIComponent(f.path)}" ${jump(f, peak)} data-side="${side}"` +
        ` aria-label="${esc(f.path)}, ${label}, line ${peak[side]}">${label}${grid}</a>`;
    }).join("");
    const n = focus ? f.focus : f.size;
    return `<div class="vis-strip-row"><a ${jump(f)} href="#file=${encodeURIComponent(f.path)}">${path(f)}<span>${changes(f)}</span></a>` +
      `<div>${pair}</div><b>${n ? fmt(n) : ""}</b></div>`;
  }
  function strips() {
    const ranked = matches.filter(f => f.changed.length).sort((a, b) => b.focus - a.focus || b.size - a.size);
    if (!ranked.length) {
      body.innerHTML = empty("No edited lines in these files.");
      return;
    }
    const size = 32, rows = ranked.slice(page * size, (page + 1) * size);
    const partial = rows.some(f => stripsFor(f).partial), focus = sum(ranked, "focus");
    count.textContent = plural(ranked.length, "file") + " · " + (focus ? plural(focus, "focus line") : plural(sum(ranked, "size"), "changed line"));
    key.innerHTML = swatch("line", "Unchanged") + swatch("vis-blue", "Edited") + (focus ? swatch("vis-orange", "Focus ≥ " + threshold()) : "");
    body.innerHTML = `<section class="vis-main"><div class="vis-head vis-cols vis-strip-row">File<span>Start<span>End</span></span><span>${focus ? "Focus" : "Changed"}</span></div>` +
      `<div class="vis-scroll">${rows.map(f => stripRow(f, focus)).join("")}</div><div class="vis-note" id="strip-info"></div>${pager(ranked.length, size)}</section>`;
    clearHint = () => {
      setHint($("#strip-info"), "Click to jump to the nearest edit." + (partial ? " Files without full source end at the last diff hunk." : ""));
    };
    clearHint();
  }
  function stripTarget(strip, e) {
    const f = files[+strip.dataset.jump], side = strip.dataset.side;
    const {peak, count, peaks} = stripsFor(f)[side];
    if (e.type === "focusin" || e.type === "click" && !e.detail) return peak;
    const rect = $("svg", strip).getBoundingClientRect();
    const x = Math.min(count - 1, Math.max(0, Math.floor((e.clientX - rect.left) / rect.width * count)));
    for (let d = 0; d < count; d++) if (peaks[x - d] || peaks[x + d]) return peaks[x - d] || peaks[x + d];
    return peak;
  }

  // Attribution arrives separately in a served review. A new commits array
  // on a file invalidates its index without a second walk on every selection.
  const historyCache = new WeakMap();
  function fileHistory(f) {
    const cached = historyCache.get(f);
    if (cached?.ids === f.commits) return cached.rows;
    const rows = new Map(f.commits.map(i => [i, {f, lines: 0}]));
    for (const l of f.changed) {
      if (l.c == null || l.t !== 1) continue;
      if (!rows.has(l.c)) rows.set(l.c, {f, lines: 0});
      const row = rows.get(l.c);
      row.lines++;
      row.first ??= l;
    }
    historyCache.set(f, {ids: f.commits, rows});
    return rows;
  }
  let selectedCommit, commitPage;
  function historyView() {
    const index = new Map();
    for (const f of matches) for (const [i, file] of fileHistory(f)) {
      if (!commits[i]) continue;
      if (!index.has(i)) index.set(i, {commit: commits[i], i, files: [], lines: 0});
      const entry = index.get(i);
      entry.files.push(file);
      entry.lines += file.lines;
    }
    timeline = [...index.values()].sort((a, b) => a.i - b.i);
    if (!timeline.length) {
      body.innerHTML = empty("No commit history for these paths.");
      return;
    }
    const size = 40, start = size * page;
    const peak = timeline.reduce((n, item) => Math.max(n, item.lines), 0);
    const most = timeline.reduce((n, item) => Math.max(n, item.files.length), 0);
    count.textContent = plural(timeline.length, "commit") + " · " + plural(matches.filter(f => fileHistory(f).size).length, "file");
    key.innerHTML = swatch("vis-blue", "Files touched") + (peak ? swatch("vis-green", "Added lines still present") : "");
    const date = new Intl.DateTimeFormat(undefined, {dateStyle: "medium", timeStyle: "short"});
    const single = timeline.length === 1;
    const rows = timeline.slice(start, start + size).map(({commit: c, i, files, lines}, n) => {
      const when = new Date(c.date);
      const bar = (value, max, color) => `<div><i style="width:${100 * value / max}%;background:var(--vis-${color})"></i></div><b>${fmt(value)}</b>`;
      const link = single ? "div" : `a href="#commit-${i}"`;
      return `<${link} class="vis-commit" data-revision="${start + n}" aria-label="${esc(c.subj)}, ${plural(files.length, "file")}, ${plural(lines, "retained line")}">` +
        `<span class="vis-point">${i + 1}</span><span class="vis-subject"><strong>${esc(c.subj)}</strong><small><code>${esc(c.short)}</code>` +
        `${c.author ? " · " + esc(c.author) : ""}${!isNaN(when) ? " · " + esc(date.format(when)) : ""}</small></span>` +
        `<span class="vis-bars">${bar(files.length, most, "blue")}${peak ? bar(lines, peak, "green") : ""}</span></${single ? "div" : "a"}>`;
    }).join("");
    const note = single ? "The chart groups the changes in this commit by folder." : "Select a commit to explore its files. Each metric uses its own scale.";
    body.innerHTML = `<section class="vis-main"><div class="vis-head">${single ? "Commit" : "Commits, oldest first"}<span>Changes in the current diff</span></div>` +
      `<div class="vis-scroll">${rows}${timeline.length <= 4 ? '<div id="vis-areas"></div>' : ""}</div><div class="vis-note">${note}</div>` +
      pager(timeline.length, size) + '</section><div id="vis-inspector"></div>';
    selectedCommit = start;
    commitPage = 0;
    commitDetail();
  }
  function commitDetail() {
    for (const el of body.querySelectorAll("[data-revision]")) el.setAttribute("aria-current", +el.dataset.revision === selectedCommit);
    const {commit: c, files: touched, lines} = timeline[selectedCommit];
    const areas = $("#vis-areas");
    if (areas) {
      const folders = new Map();
      for (const {f, lines} of touched) {
        const name = f.dir || "/";
        if (!folders.has(name)) folders.set(name, {name, files: 0, lines: 0});
        const group = folders.get(name);
        group.files++;
        group.lines += lines;
      }
      const groups = [...folders.values()].sort((a, b) => b.lines - a.lines || b.files - a.files).slice(0, 10);
      const metric = lines ? "lines" : "files";
      areas.innerHTML = `<div class="vis-head">Top folders in ${esc(c.short)}<span>${lines ? "Retained additions" : "Files touched"}</span></div>` +
        groups.map(g => `<div class="vis-area"><code>${esc(g.name)}</code><span class="vis-meter"><i style="width:${100 * g[metric] / groups[0][metric]}%;background:var(--vis-${lines ? "green" : "blue"})"></i></span><b>${fmt(g[metric])}</b></div>`).join("");
    }
    const size = 40;
    const rows = touched.slice(commitPage * size, (commitPage + 1) * size).map(({f, lines, first}) =>
      `<a class="vis-rank" ${jump(f, first)} href="#file=${encodeURIComponent(f.path)}">${path(f)}` +
      (lines ? `<span class="plus">+${fmt(lines)}</span>` : "") + "</a>").join("");
    const summary = `<div class="vis-summary"><strong>${esc(c.subj)}</strong>${c.body ? `<p>${esc(c.body)}</p>` : ""}` +
      `<div>${plural(touched.length, "file")}${lines ? " · " + plural(lines, "retained line") : ""}</div></div>`;
    $("#vis-inspector").innerHTML = list("Touched files<code>" + esc(c.short) + "</code>", summary + rows,
      pager(touched.length, size, commitPage, "commit-page"));
  }

  // This is a diff-local index, not a package export resolver. Keep matching
  // conservative and bound signature continuation to the current hunk.
  const apiSource = f => !f.bin && f.kind !== "gen" && f.kind !== "test" && f.changed.length &&
    /^(?:js|ts|go|swift|kotlin|rust|python|java|csharp|php|c)$/.test(f.lang);
  function declarationName(lang, text) {
    switch (lang) {
      case "js": case "ts":
        return text.match(/^export\s+(?:(?:default|declare|abstract|async)\s+)*(?:function\s*\*?|class|interface|enum|type|const|let|var|namespace)\s+([\w$]+)/)?.[1];
      case "go": {
        const match = text.match(/^(?:func|type|const|var)\s+(?:\(([^)]+)\)\s*)?([A-Z]\w*)/);
        if (!match) return;
        return match[1] ? match[1].split(/\s+/).at(-1).replace(/^\*/, "") + "." + match[2] : match[2];
      }
      case "swift":
        return text.match(/^(?:public|open)\s+(?:(?:final|static|class|mutating|override|indirect)\s+)*(?:class|struct|enum|protocol|actor|typealias|var|let|func)\s+(\w+)/)?.[1];
      case "kotlin":
        return text.match(/^(?:(?:public|override|open|inline|suspend|sealed|abstract|data|enum|value|operator|actual|expect)\s+)*(?:class|interface|object|fun|typealias)\s+(?:<[^>]+>\s+)?([\w.]+)/)?.[1];
      case "rust":
        return text.match(/^pub\s+(?:(?:async|unsafe)\s+)*(?:fn|struct|enum|trait|type|mod|const|static)\s+(\w+)/)?.[1];
      case "python":
        return text.match(/^(?:async\s+)?(?:def|class)\s+([a-zA-Z]\w*)/)?.[1];
      default:
        return text.startsWith("public ") && text.match(/([\w$]+)(?:<[^>]*>)?\s*(?:\(|\{|:|=|;|extends\b|implements\b|$)/)?.[1];
    }
  }
  const apiCache = new WeakMap();
  function declarations(f) {
    if (apiCache.has(f)) return apiCache.get(f);
    if (f.lang === "c") {
      const rows = [];
      for (const change of f.c?.changes || []) {
        const anchor = (d, side) => d && f.changed.find(l => l.t === side &&
          (side === 2 ? l.o : l.n) >= d.start && (side === 2 ? l.o : l.n) <= d.end);
        const from = anchor(change.before, 2), to = anchor(change.after, 1);
        if (!from && !to) continue;
        rows.push({f, name: change.name, old: change.before ? change.before.text.split("\n") : [],
          now: change.after ? change.after.text.split("\n") : [], from, to,
          kind: !change.before ? "added" : !change.after ? "removed" : "modified"});
      }
      if (f.c) apiCache.set(f, rows);
      return rows;
    }
    const symbols = new Map();
    function add(name, side, l, text) {
      if (!symbols.has(name)) symbols.set(name, {name, before: [], after: []});
      symbols.get(name)[side].push({l, text});
    }
    function scan(lines, side) {
      let comment = false;
      for (let i = 0; i < lines.length; i++) {
        const l = lines[i];
        if (l.x.length > 2000) continue;
        let text = l.x.trim();
        if (comment || text.startsWith("/*")) {
          comment = !text.includes("*/");
          continue;
        }
        if (!text || f.lang === "python" && l.x[0] !== text[0]) continue;
        const name = declarationName(f.lang, text);
        if (!name) continue;
        let edit = l.t ? l : null;
        const start = i;
        let balance = 0;
        for (;;) {
          const part = lines[i].x;
          for (const char of part) balance += char === "(" ? 1 : char === ")" ? -1 : 0;
          if (balance <= 0 || !lines[i + 1] || i - start >= 18 || text.length + lines[i + 1].x.length > 2000) break;
          const next = lines[++i];
          if (next.t && !edit) edit = next;
          text += " " + next.x.trim();
        }
        // Don't mark a changed single-line function body as a new interface.
        text = text.replace(/\s+\/\/.*$/, "").replace(/\s*\{\s*$/, "").replace(/;$/, "");
        if (text.includes("(")) {
          let depth = 0;
          for (let p = text.indexOf("("); p < text.length; p++) {
            if (text[p] === "(") depth++;
            if (text[p] === ")") depth--;
            if (text[p] === "{" && !depth) {
              text = text.slice(0, p).trimEnd();
              break;
            }
          }
        }
        add(name, side, edit, text);
      }
    }
    for (const h of f.hunks) {
      if (h.ol) scan(h.lines.filter(l => l.t !== 1), "before");
      if (h.nl) scan(h.lines.filter(l => l.t !== 2), "after");
    }
    const rows = [];
    for (const {name, before, after} of symbols.values()) {
      const from = before.find(row => row.l)?.l, to = after.find(row => row.l)?.l;
      if (!from && !to) continue;
      const old = before.map(row => row.text), now = after.map(row => row.text);
      if (old.length === now.length && old.every((s, i) => s === now[i])) continue;
      rows.push({f, name, old, now, from, to,
        kind: !old.length ? "added" : !now.length ? "removed" : "modified"});
    }
    apiCache.set(f, rows);
    return rows;
  }
  const apiKinds = {added: "Added", modified: "Modified", removed: "Removed"};
  function surface() {
    const api = matches.filter(apiSource).flatMap(declarations);
    const kinds = Object.keys(apiKinds);
    if (!api.length) {
      body.innerHTML = empty(matches.some(f => f.lang === "c" && (!f.c || f.c.partial)) ?
        "No public declaration changes available. C source coverage is incomplete." : "No public declarations detected in these diff hunks.");
      return;
    }
    const selected = apiKind ? api.filter(r => r.kind === apiKind) : api;
    const groups = new Map();
    for (const row of selected) {
      if (!groups.has(row.f)) groups.set(row.f, []);
      groups.get(row.f).push(row);
    }
    const sorted = [...groups.keys()].sort((a, b) => groups.get(b).length - groups.get(a).length);
    const rows = apiFile ? groups.get(apiFile) : selected;
    const size = 30;
    count.textContent = plural(selected.length, "declaration") + " · " + plural(groups.size, "file");
    const filters = ["all", ...kinds].map(kind => {
      const n = kind === "all" ? api.length : api.filter(r => r.kind === kind).length;
      const on = (apiKind || "all") === kind;
      return n ? `<button data-kind="${kind}" aria-pressed="${on}" class="${on ? "on" : ""}">${apiKinds[kind] || "All"} ${fmt(n)}</button>` : "";
    });
    if (filters.filter(Boolean).length > 2) key.innerHTML = `<div class="seg">${filters.join("")}</div>`;
    const groupsHTML = [...byPath(rows.slice(page * size, (page + 1) * size), r => r.f.path)].map(([file, entries]) =>
      `<div class="file-group">${pathHTML(file)}${entries.map(r =>
        `<div class="vis-decl"><div><strong>${esc(r.name)}</strong><span class="${r.kind}">${apiKinds[r.kind]}</span>` +
        (r.from ? lineLink(r.f, r.from) : "") + (r.to ? lineLink(r.f, r.to) : "") +
        `</div>${changeRowsHTML(r.old, r.now)}</div>`).join("")}</div>`).join("");
    const bar = (items, max) => `<div class="vis-dist">${kinds.map(k => {
      const n = items.filter(t => t.kind === k).length;
      return n ? `<i class="${k}" style="width:${100 * n / max}%" title="${apiKinds[k]} ${fmt(n)}"></i>` : "";
    }).join("")}</div>`;
    const rank = sorted.slice(apiPage * size, (apiPage + 1) * size).map(f =>
      `<a href="#file=${encodeURIComponent(f.path)}" class="vis-rank" data-api-file="${f.i}" aria-current="${f === apiFile}">${path(f)}` +
      `<strong>${groups.get(f).length}</strong>${bar(groups.get(f), groups.get(sorted[0]).length)}</a>`).join("");
    const reset = apiFile ? '<button class="link" data-reset-api>All files</button>' : "";
    body.innerHTML = `<section class="vis-main"><div class="vis-head">Public declarations${reset}</div><div class="vis-scroll vis-code">${groupsHTML}</div>` +
      `<div class="vis-note">${matches.some(f => f.lang === "c") ?
        "C declarations use parsed snapshots; conditional compilation and target types are unresolved. " +
          (matches.some(f => f.lang === "c" && (!f.c || f.c.partial)) ? "C source coverage is incomplete. " : "") : ""}Inferred from the diff. Some exports may be missed.</div>${pager(rows.length, size)}</section>` +
      list("Changes by file", `<div class="vis-summary">${bar(selected, selected.length)}<div class="vis-kinds">` +
        kinds.map(k => {
          const n = selected.filter(t => t.kind === k).length;
          return n ? `<span class="${k}">${fmt(n)} ${k}</span>` : "";
        }).join("") + "</div></div>" + rank, pager(sorted.length, size, apiPage, "api-page"));
  }
  let apiPage = 0;

  body.addEventListener("click", e => {
    const target = e.target.closest("a, button, [data-route]");
    if (!target || e.metaKey || e.ctrlKey || e.shiftKey) return;
    e.preventDefault();
    const d = target.dataset;
    if (d.jump != null) {
      const f = files[+d.jump];
      const row = d.side ? stripTarget(target, e) : null;
      dialog.close();
      goFile(f);
      if (row) revealLine(f, row.hi, row.li, false);
      else if (d.row) {
        const [hi, li] = d.row.split(":").map(Number);
        revealLine(f, hi, li, false);
      }
      return;
    }
    if (d.route != null || d.routePage != null) {
      if (d.route != null) route = +d.route;
      routePage = +(d.routePage || 0);
      routeDetail();
      return;
    }
    if (d.revision != null || d.commitPage != null) {
      if (d.revision != null) selectedCommit = +d.revision;
      commitPage = +(d.commitPage || 0);
      commitDetail();
      return;
    }
    page = +(d.page || 0);
    if (d.tile != null) stack.push(tiles[+d.tile]);
    if (d.level != null) stack.length = +d.level;
    if (d.apiFile != null) apiFile = files[+d.apiFile];
    if (d.resetApi != null) apiFile = null;
    if (d.apiPage != null) apiPage = +d.apiPage;
    paint();
  });
  body.addEventListener("keydown", e => {
    if ((e.key === "Enter" || e.key === " ") && e.target.matches("[data-route]")) {
      e.preventDefault();
      route = +e.target.dataset.route;
      routePage = 0;
      routeDetail();
    }
  });
  key.addEventListener("click", e => {
    const button = e.target.closest("button");
    if (!button) return;
    const {local, kind} = button.dataset;
    if (local != null) localMoves = local === "1";
    if (kind) apiKind = kind === "all" ? null : kind;
    page = apiPage = 0;
    apiFile = null;
    paint();
    $(local != null ? `[data-local="${local}"]` : `[data-kind="${kind}"]`, key)?.focus({preventScroll: true});
  });
  function hint(e) {
    if (!clearHint) return;
    const target = e.target.closest("[data-tile], [data-side], [data-route]");
    if (!target) { clearHint(); return; }
    if (target.dataset.route != null) {
      const {from, to, rows} = moveGroups[+target.dataset.route];
      setHint($("#flow-info"), `${from.name} to ${to.name} · ${plural(rows.length, "matched line")}`);
    } else if (target.dataset.tile != null) {
      setHint($("#tree-info"), tiles[+target.dataset.tile].hint);
    } else {
      const l = stripTarget(target, e);
      setHint($("#strip-info"), `${files[+target.dataset.jump].path} · ${l.o ? "Old line " + l.o : "Line " + l.n}` +
        (l.s != null ? " · Score " + l.s : "") + " · " + l.x.trim().slice(0, 200));
    }
  }
  body.addEventListener("pointermove", hint);
  body.addEventListener("focusin", hint);
  body.addEventListener("pointerleave", () => clearHint?.());
  return {select, render, clear};
}
