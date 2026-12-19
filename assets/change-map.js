// The map is built only when opened. Use the same captured text and tokenizer
// as the diff, so an offline report and a live review see the same evidence.
function changeMapData(files, tokens) {
  const edges = new Map(), labels = new Map();
  const web = /\.[cm]?[jt]sx?$/;
  let partial = false, budget = 4000000;
  const family = f => f.lang === "ts" ? "js" : f.lang;
  const declare = /\b(?:class|struct|interface|enum|protocol|typealias|type|object|trait|record|function|fun|func(?:\s*\([^)]*\))?|def|fn|export\s+const)\s+([A-Za-z_$][\w$]*)/g;

  function scan(f, old, lines, allowance) {
    const path = old && f.old || f.path;
    const names = new Set(), uses = new Set(), imports = new Set(), changed = new Set();
    const info = {f, path, names, uses, imports};
    if (!allowance) { if (f.lang === "c") partial = true; return info; }
    if (f.lang === "c") {
      const doc = f.c?.[old ? "old" : "new"];
      partial ||= !doc || !!f.c?.partial;
      for (const name of doc?.names || []) names.add(name);
      for (const name of doc?.uses || []) uses.add(name);
      for (const include of doc?.includes || []) imports.add(include);
      if (names.size) labels.set(f, [...names].slice(0, 3));
      return info;
    }
    const project = f.lang === "pbxproj";
    const matchNames = family(f) !== "js";
    const localImports = /^(?:c|cpp|objc|css|dart)$/.test(f.lang);
    let state = {}, left = allowance;
    function read(text, edit) {
      left -= text.length + 1;
      if (text.length > 3000 || left < 0) { partial = true; return; }
      if (project) {
        const name = text.match(/\b(?:path|CODE_SIGN_ENTITLEMENTS)\s*=\s*"?([^";]+)"?;/)?.[1];
        if (name) imports.add(name);
        return;
      }
      const spans = tokens(text, f.lang, state);
      // Quoted module specifiers are useful. Other strings and comments must
      // not manufacture declarations or callers.
      let code = "", end = 0;
      for (const [a, b, kind] of spans) {
        if (kind === "s" || kind === "c") {
          code += text.slice(end, a);
          if (kind === "s" && /(?:\b(?:from|import|require|include|use)\s*\(?\s*)$/.test(code)) {
            const spec = text.slice(a + 1, b - 1);
            if (spec.startsWith(".") || localImports) imports.add(spec);
          }
          code += " ";
          end = b;
        } else if (matchNames && (kind === "t" || kind === "f" && text[a - 1] !== ".")) {
          uses.add(text.slice(a, b));
        }
      }
      code += text.slice(end);
      if (/^\s*import\b/.test(code)) return;
      for (const [, name] of code.matchAll(declare)) {
        names.add(name);
        if (edit) changed.add(name);
      }
    }

    // Fill the gaps between hunks from the captured postimage when available.
    // The hunk's two sides supply the edits, even in a patch-only review.
    let at = 0;
    for (const h of f.hunks) {
      if (!lines) state = {};
      const start = h.nl ? h.ns - 1 : h.ns;
      if (lines) while (at < start && at < lines.length && left > 0) read(lines[at++], false);
      for (const l of h.lines) {
        if (l.t !== (old ? 1 : 2)) read(l.x, !!l.t);
        if (left <= 0) break;
      }
      at = start + h.nl;
      if (left <= 0) break;
    }
    if (lines) while (at < lines.length && left > 0) read(lines[at++], false);
    if (left <= 0) partial = true;
    budget -= allowance - Math.max(0, left);
    const show = changed.size ? changed : names;
    if (show.size) labels.set(f, [...show].slice(0, 3));
    return info;
  }

  // Give both revisions the same coverage. Running out of space while
  // reading the second side alone would manufacture removed references.
  const before = [], after = [];
  for (const f of files) {
    const code = !f.bin && f.kind !== "gen" && /^(?:swift|kotlin|java|scala|js|ts|go|python|ruby|rust|dart|c|cpp|objc|csharp|php|css|pbxproj)$/.test(f.lang);
    const allowance = code ? Math.min(160000, Math.floor(budget / 2)) : 0;
    const full = allowance ? f.content : null;
    const lines = full && full.length < allowance ? full.split("\n") : null;
    if (code && f.lang !== "c" && (!allowance || !lines && f.st !== "A" && f.st !== "D")) partial = true;
    if (f.st !== "A" && f.st !== "C") before.push(scan(f, true, lines, allowance));
    if (f.st !== "D") after.push(scan(f, false, lines, allowance));
  }

  // Resolve each side separately. A renamed file can keep a link even when
  // both its import path and its declaration changed.
  for (const side of [before, after]) {
    const paths = new Map(), modules = new Map(), names = new Map(), basenames = new Map();
    function index(map, key, file) {
      if (map.has(key) && map.get(key) !== file) map.set(key, null);
      else map.set(key, file);
    }
    for (const {f, path, names: declarations} of side) {
      index(paths, path, f);
      index(basenames, path.split("/").pop(), f);
      if (web.test(path)) index(modules, path.replace(web, ""), f);
      for (const name of declarations) index(names, family(f) + ":" + name, f);
    }
    for (const {f, path, imports, uses} of side) {
      function link(target, via) {
        if (!target || target === f) return;
        const key = f.i + ":" + target.i;
        if (!edges.has(key)) {
          if (edges.size >= 800) { partial = true; return; }
          edges.set(key, {from: f, to: target});
        }
        const edge = edges.get(key);
        if (side === before) edge.before ||= via;
        else edge.after ||= via;
      }
      for (const imported of imports) {
        const spec = typeof imported === "string" ? imported : imported.path;
        const parts = path.split("/").slice(0, -1);
        for (const bit of spec.split("/")) {
          if (bit === ".." && parts.length) parts.pop();
          else if (bit !== ".") parts.push(bit);
        }
        const key = parts.join("/");
        let target = imported.angle ? null : paths.get(key);
        if (!target && f.lang === "c") {
          target = paths.get(spec);
          if (!target) {
            const matches = [...paths.keys()].filter(p => p.endsWith("/" + spec));
            if (matches.length === 1) target = paths.get(matches[0]);
          }
        }
        if (!target && family(f) === "js") {
          const base = key.replace(web, "");
          target = modules.has(base) ? modules.get(base) : modules.get(base + "/index");
        }
        if (f.lang === "pbxproj") target = paths.get(spec) || basenames.get(spec.split("/").pop());
        link(target, spec);
      }
      for (const name of uses) link(names.get(family(f) + ":" + name), name);
    }
  }
  return {edges: [...edges.values()], labels, partial};
}

// Use the report's module and language identifiers, independent of file
// extension (e.g. .ts and .tsx share a boundary).
function mapLanguage(f) {
  if (f.bin) return "Binary";
  const lang = f.lang || "text";
  const labels = {cpp: "C++", csharp: "C#", css: "CSS", html: "HTML", js: "JavaScript", json: "JSON",
    objc: "Objective-C", pbxproj: "Xcode project", php: "PHP", proto: "Protobuf", sql: "SQL", toml: "TOML",
    ts: "TypeScript", xml: "XML", yaml: "YAML", cmake: "CMake", dockerfile: "Dockerfile"};
  return Object.hasOwn(labels, lang) ? labels[lang] : lang[0].toUpperCase() + lang.slice(1);
}

// Keep the caller-first ordering inside each region. Short groups can share a
// row. Every row uses the same columns so a wire can pass between cards even
// when it spans several groups. The first column reserves room for the label.
function placeMapGroups(nodes, boundary, columns, dx, dy, h) {
  const groups = new Map();
  for (const n of nodes) {
    const name = boundary(n.f);
    if (!groups.has(name)) groups.set(name, {name, items: []});
    n.group = groups.get(name);
    n.group.items.push(n);
  }
  const bands = [];
  for (const group of groups.values()) {
    const cols = Math.min(columns, group.items.length);
    let band = bands.at(-1);
    if (!band || band.cols + cols > columns) {
      band = {cols: 0, groups: []};
      bands.push(band);
    }
    band.groups.push(group);
    band.cols += cols;
  }
  const cols = Math.max(...bands.map(b => b.cols));
  let y = 0, row = 0;
  for (const band of bands) {
    let x = Math.floor((cols - band.cols) / 2) * dx;
    const rows = Math.ceil(band.groups[0].items.length / columns);
    for (const group of band.groups) {
      group.x = x + 5;
      group.y = y;
      group.width = Math.min(group.items.length, columns) * dx - 10;
      group.height = 60 + (rows - 1) * dy + h + 18;
      group.items.forEach((n, i) => {
        n.row = row + Math.floor(i / columns);
        n.x = x + (i % columns + 0.5) * dx;
        n.y = y + 60 + Math.floor(i / columns) * dy;
      });
      x += group.width + 10;
    }
    y += band.groups[0].height + 16;
    row += rows;
  }
  return {groups: [...groups.values()], width: cols * dx, height: y - 16};
}

// Routes enter a region through a column gap, keeping its header clear.
// Adjacent cards in the same row share a track just above their top edges.
function groupWire({from, to, start, finish, down}, dx, h, width, across, along) {
  const same = from.row === to.row;
  const a = from.y + (down ? h : 0), b = to.y + (down || same ? -3 : h + 3);
  const points = [[start, a]];
  if (same || from.group === to.group && Math.abs(from.row - to.row) === 1) {
    const mid = a + (same ? -20 : down ? 24 : -24) + along;
    points.push([start, mid], [finish, mid]);
  } else {
    const dir = down ? 1 : -1;
    const gap = to.x + (from.x < to.x || from.x === to.x && to.x > dx ? -dx / 2 : dx / 2);
    const lane = Math.max(3, Math.min(width - 3, gap + across));
    const leave = a + dir * 22 + along, enter = b - dir * 18 + along;
    points.push([start, leave], [lane, leave], [lane, enter], [finish, enter]);
  }
  points.push([finish, b]);
  let d = `M${start},${a}`;
  for (let i = 1; i < points.length - 1; i++) {
    const [x, y] = points[i], [px, py] = points[i - 1], [nx, ny] = points[i + 1];
    const r = Math.min(7, (Math.abs(px - x) + Math.abs(py - y)) / 2, (Math.abs(nx - x) + Math.abs(ny - y)) / 2);
    d += `L${x + Math.sign(px - x) * r},${y + Math.sign(py - y) * r}Q${x},${y} ${x + Math.sign(nx - x) * r},${y + Math.sign(ny - y) * r}`;
  }
  return d + `L${finish},${b}`;
}

// Layer the files from callers to dependencies. Break cycles for ranking
// only. The arrows still follow the source, including links back up a layer.
function layoutChangeMap(files, links, boundary) {
  const w = 228, h = 76, dx = w + 40, dy = h + 48;
  const nodes = new Map(files.map(f => [f, {f, incoming: [], outgoing: [], top: [], bottom: [], rank: 0}]));
  const edges = links.map(link => {
    const from = nodes.get(link.from), to = nodes.get(link.to);
    from.outgoing.push(to);
    to.incoming.push(from);
    return {from, to, link};
  });
  const loose = [], order = [], rows = [];
  function visit(n) {
    if (n.seen) return;
    n.seen = true;
    for (const child of n.outgoing) visit(child);
    order.push(n);
  }
  for (const n of nodes.values()) if (!n.incoming.length && n.outgoing.length) visit(n);
  for (const n of nodes.values()) {
    if (n.incoming.length) visit(n);
    else if (!n.outgoing.length) loose.push(n);
  }
  for (let i = order.length - 1; i >= 0; i--) {
    const n = order[i];
    n.placed = true;
    for (const child of n.outgoing) {
      if (!child.placed) child.rank = Math.max(child.rank, n.rank + 1);
    }
  }
  // A test or helper with a single dependency can sit just above it,
  // instead of running a wire all the way from the first row.
  for (const n of order) {
    const target = n.outgoing[0];
    if (n.outgoing.length === 1 && target.rank > n.rank) n.rank = target.rank - 1;
    (rows[n.rank] ||= []).push(n);
  }

  // Put siblings near one another. Keep very broad layers and unrelated files
  // in short rows, leaving clear lanes for connections that skip a row.
  const columns = Math.max(4, Math.ceil(Math.sqrt(files.length)));
  const layers = [];
  for (const row of rows) {
    for (const n of row) {
      const parents = n.incoming.filter(p => p.rank < n.rank);
      n.order = parents.reduce((sum, p) => sum + p.order, 0) / (parents.length || 1);
    }
    row.sort((a, b) => a.order - b.order);
    row.forEach((n, i) => { n.order = i; });
    for (let i = 0; i < row.length; i += columns) layers.push(row.slice(i, i + columns));
  }
  const linked = layers.length;
  for (let i = 0; i < loose.length; i += columns) layers.push(loose.slice(i, i + columns));
  const ordered = layers.flat();
  let width, height = 0, groups = [];
  if (boundary) {
    const span = Math.max(3, Math.round(Math.sqrt(files.length)));
    ({groups, width, height} = placeMapGroups(ordered, boundary, span, dx, dy, h));
  } else {
    const cols = Math.max(...layers.map(row => row.length));
    width = cols * dx;
    layers.forEach((row, i) => {
      const center = (cols - row.length) / 2;
      const offset = i < linked && cols > 2 ? Math.floor(center) : center;
      row.forEach((n, j) => {
        n.row = i;
        n.x = (offset + j + 0.5) * dx;
        n.y = height;
      });
      height += i === layers.length - 1 ? h : i < linked ? dy : h + 20;
    });
  }

  // Separate arrowheads on the same border, including the two ends of
  // reciprocal references. Each long route passes through a gap in each row.
  for (const edge of edges) {
    const {from, to} = edge;
    edge.down = from.row < to.row;
    (edge.down ? from.bottom : from.top).push({edge, other: to, end: "start"});
    (from.row <= to.row ? to.top : to.bottom).push({edge, other: from, end: "finish"});
  }
  for (const n of nodes.values()) for (const ports of [n.top, n.bottom]) {
    ports.sort((a, b) => a.other.x - b.other.x);
    const step = Math.min(46, (w - 24) / ports.length);
    ports.forEach(({edge, end}, i) => { edge[end] = n.x + (i - (ports.length - 1) / 2) * step; });
  }
  for (const edge of edges) {
    const {from, to, down, start, finish, link} = edge;
    link.across = from.group !== to.group;
    // All coordinates live in the same space for the map and its miniature.
    const dir = down ? 1 : -1;
    // Stagger parallel routes in five tracks across the gutter.
    const across = ((from.f.i + to.f.i) % 5 - 2) * 5;
    const along = ((from.f.i * 3 + to.f.i) % 5 - 2) * 5;
    if (boundary) {
      link.d = groupWire(edge, dx, h, width, across, along);
      continue;
    }
    let x = start, path = `M${x},${from.y + (down ? h : 0)}`;
    for (let i = from.row + dir; i !== to.row + dir; i += dir) {
      const firstGap = layers[i][0].x - dx / 2;
      const lane = firstGap + Math.round((finish - firstGap) / dx) * dx;
      const next = i === to.row ? finish : Math.max(3, Math.min(width - 3, lane + across));
      if (next === x) continue;
      const mid = layers[i][0].y + (down ? -24 : h + 24) + along;
      const r = Math.min(7, Math.abs(next - x) / 2), bend = Math.sign(next - x) * r;
      path += `V${mid - dir * r}Q${x},${mid} ${x + bend},${mid}H${next - bend}Q${next},${mid} ${next},${mid + dir * r}`;
      x = next;
    }
    link.d = path + "V" + (to.y + (down ? -3 : h + 3));
  }
  return {nodes: groups.length ? groups.flatMap(g => g.items) : ordered, groups, width, height, w, h};
}

function createChangeMap({$, esc, plural, pathHTML, pathTerms, goFile, currentFile, typeOf, status, tokens, visuals}) {
  const dialog = $("#map-dialog"), viewport = $("#map-viewport"), graph = $("#map-graph");
  const search = $("#map-search"), detail = $("#map-detail"), mini = $("#map-mini");
  const boundaries = $("#map-boundaries"), choices = $(".seg", boundaries);
  const groupBy = {module: f => f.mod || "(root)", language: mapLanguage};
  let preference = "off", boundary, fitAll = false;
  const palette = ["#3883d3", "#9d68d4", "#109d98", "#d88b30", "#ce6688", "#708f38"];
  const tints = {module: new Map(), language: new Map()};
  const limit = 200;
  let view = "graph", lastVisual = "folders", scores;
  let shown = [], sample, data, layout, links, scale, traced, hint, previewQuery = "";
  const type = link => !link.before ? "added" : !link.after ? "removed" : "kept";
  const color = {added: "var(--ok)", removed: "var(--bad)", kept: "var(--fg3)"};
  function boundaryControls(files) {
    const options = Object.keys(groupBy).filter(key => {
      const read = groupBy[key], first = files.length && read(files[0]);
      return files.some(f => read(f) !== first);
    });
    boundaries.hidden = !options.length;
    const mode = options.includes(preference) ? preference : "off";
    boundary = groupBy[mode];
    if (choices.dataset.options !== options.join()) {
      choices.dataset.options = options.join();
      choices.innerHTML = ["off", ...options].map(option =>
        `<button data-boundary="${option}">${option[0].toUpperCase() + option.slice(1)}</button>`).join("");
    }
    for (const button of choices.children) {
      const selected = button.dataset.boundary === mode;
      button.classList.toggle("on", selected);
      button.setAttribute("aria-pressed", selected);
    }
  }
  function regions(small) {
    const size = (n, extent) => small ? (100 * n / extent) + "%" : n + "px";
    const colors = tints[preference];
    return layout.groups.map(({x, y, width, height, name, items}) => {
      // Filtering and restoring a group should not change its colour.
      if (!colors.has(name)) colors.set(name, palette[colors.size % palette.length]);
      return `<div class="map-region" style="--region:${colors.get(name)};left:${size(x, layout.width)};top:${size(y, layout.height)};` +
        `width:${size(width, layout.width)};height:${size(height, layout.height)}">` +
        (small ? "" : `<div class="map-region-title"><strong title="${esc(name)}">${esc(name)}</strong><span>${plural(items.length, "file")}</span></div>`) +
        "</div>";
    }).join("");
  }
  function wires(small) {
    const markers = small ? "" : Object.entries(color).map(([kind, stroke]) =>
      `<marker id="map-${kind}" viewBox="0 0 10 10" refX="9" refY="5" markerWidth="8" markerHeight="8" orient="auto" markerUnits="userSpaceOnUse">` +
      `<path d="M1 1L9 5L1 9" stroke="${stroke}" stroke-width="1.8"/></marker>`).join("");
    return `<svg class="map-wires" viewBox="0 0 ${layout.width} ${layout.height}" fill="none" aria-hidden="true"><defs>${markers}</defs>` +
      links.map(link => `<path d="${link.d}" class="${type(link)}${link.across ? " across" : ""}" stroke="${color[type(link)]}"` +
        (small ? "" : ` marker-end="url(#map-${type(link)})"`) + "/>").join("") + "</svg>";
  }
  function card({f, x, y, group}) {
    const names = data.labels.get(f);
    const caption = names ? names.slice(0, 2).join(", ") + (names.length > 2 ? "…" : "") :
      f.bin ? "Binary" : f.old ? "From " + f.old : typeOf(f.ext)[1];
    const label = `${f.path}, ${status[f.st]}, +${f.add} −${f.del}` + (group ? `, ${preference} ${group.name}` : "");
    return `<a href="#file=${encodeURIComponent(f.path)}" class="map-node" data-file="${f.i}" data-status="${esc(f.st)}"` +
      ` aria-label="${esc(label)}" style="left:${x - layout.w / 2}px;top:${y}px">` +
      `<strong>${esc(f.st)}</strong><span class="map-lines">+${esc(f.add)} −${esc(f.del)}</span>` +
      pathHTML(f.path) + `<span class="map-caption">${esc(caption)}</span></a>`;
  }
  function mark(f) {
    for (const root of [mini, graph]) {
      if (root === mini ? mini.hidden : !dialog.open) continue;
      root.querySelector("[aria-current]")?.removeAttribute("aria-current");
      if (f) root.querySelector(`[data-file="${f.i}"]`)?.setAttribute("aria-current", "location");
    }
  }

  function trace(node) {
    if (!layout || node === traced) return;
    traced = node;
    const neighbors = new Map(), id = node && +node.dataset.file;
    let incoming = 0, outgoing = 0, crossings = 0;
    links.forEach(({from, to, after, before, across}, i) => {
      const match = id === from.i || id === to.i;
      layout.paths[i].classList.toggle("lit", match);
      if (!match) return;
      if (across) crossings++;
      const out = id === from.i;
      if (out) outgoing++; else incoming++;
      neighbors.set(out ? to : from, after || before);
    });
    graph.classList.toggle("tracing", !!node);
    for (const {f, element, group} of layout.nodes) {
      element.classList.toggle("lit", element === node || neighbors.has(f));
      if (element === node) detail.textContent = [group?.name, f.path, outgoing && "Uses " + outgoing, incoming && "Used by " + incoming,
        crossings && `${crossings} across ${preference}s`].filter(Boolean).join(" · ");
      const via = neighbors.get(f);
      if (via) element.dataset.via = via;
      else delete element.dataset.via;
    }
    if (!node) detail.textContent = hint;
  }

  function zoom(factor) {
    if (!layout) return;
    if (factor != null) fitAll = factor === 0;
    const fit = Math.max(0.01, Math.min((viewport.clientWidth - 50) / layout.width, (viewport.clientHeight - 50) / layout.height, 1));
    const old = scale;
    scale = factor ? Math.min(2, Math.max(Math.min(fit, 0.4), old * factor)) :
      fitAll ? fit : Math.max(0.65, fit);
    const x = viewport.scrollLeft + viewport.clientWidth / 2, y = viewport.scrollTop + viewport.clientHeight / 2;
    graph.style.zoom = scale;
    viewport.classList.toggle("pannable", viewport.scrollWidth > viewport.clientWidth || viewport.scrollHeight > viewport.clientHeight);
    if (factor) {
      viewport.scrollLeft = x * scale / old - viewport.clientWidth / 2;
      viewport.scrollTop = y * scale / old - viewport.clientHeight / 2;
    } else {
      viewport.scrollLeft = (viewport.scrollWidth - viewport.clientWidth) / 2;
      viewport.scrollTop = 0;
      graph.querySelector("[aria-current]")?.scrollIntoView({block: "nearest", inline: "nearest"});
    }
  }

  function render() {
    const terms = pathTerms(search.value);
    const matches = terms.length ? shown.filter(f => terms.every(t => t.test(f) !== t.neg)) : shown;
    if (view !== "graph") {
      visuals.render(view, matches, shown);
      return;
    }
    const files = matches.slice(0, limit);
    boundaryControls(files);
    const count = matches.length > limit ? `First ${limit} of ${plural(matches.length, "file")}` : plural(files.length, "file");
    $("#map-count").textContent = count;
    $("#map-zoom").hidden = !files.length;
    $("#map-key").textContent = "";
    graph.classList.remove("tracing");
    traced = null;
    if (!files.length) {
      layout = null;
      graph.replaceChildren();
      graph.removeAttribute("style");
      detail.textContent = "No matching files. Try another path.";
      return;
    }
    // Filtering a map must not turn a previously ambiguous name into a link.
    const scope = shown.length <= limit ? shown : files;
    if (!sample || scope.length !== sample.length || scope.some((f, i) => f !== sample[i])) {
      data = changeMapData(scope, tokens);
      sample = scope;
    }
    const visible = new Set(files);
    links = data.edges.filter(e => visible.has(e.from) && visible.has(e.to));
    layout = layoutChangeMap(files, links, boundary);
    graph.classList.toggle("grouped", !!boundary);
    graph.classList.toggle("dense", links.length > 100);
    graph.style.width = layout.width + "px";
    graph.style.height = layout.height + "px";
    graph.style.setProperty("--node-w", layout.w + "px");
    graph.style.setProperty("--node-h", layout.h + "px");
    graph.innerHTML = regions(false) + wires(false) + layout.nodes.map(card).join("");
    layout.paths = graph.querySelectorAll(".map-wires > path");
    const cards = graph.querySelectorAll(".map-node");
    layout.nodes.forEach((n, i) => { n.element = cards[i]; });
    if (boundary) $("#map-count").textContent += " · " + plural(layout.groups.length, preference);
    if (links.length) {
      $("#map-count").textContent += " · " + plural(links.length, "possible reference");
      const labels = {added: "New", removed: "Removed", kept: "Existing"};
      $("#map-key").innerHTML = Object.entries(labels).map(([kind, label]) => {
        const n = links.filter(e => type(e) === kind).length;
        return n ? `<span class="${kind}" style="--wire:${color[kind]}">${label} ${n}</span>` : "";
      }).join("");
    }
    hint = matches.length > limit ? "Filter by path to see other files." :
      links.length ? "Hover or focus to trace references. Click a file to open its diff." : "No references found between these files. Click a file to open its diff.";
    if (boundary && links.length) {
      const crossing = links.filter(link => link.across).length;
      const summary = crossing ? `${plural(crossing, "link")} between ${preference}s (thicker arrows).` :
        `No links between ${preference}s.`;
      hint = summary + (matches.length > limit ? " " + hint : " Hover or focus to trace references.");
    }
    if (data.partial) hint += " Results may be incomplete.";
    detail.textContent = hint;
    mark(currentFile());
    zoom();
  }

  function preview() {
    previewQuery = search.value;
    const {width, height, w, h, nodes} = layout;
    mini.innerHTML = `<div style="--ratio:${width / height}">` + regions(true) + wires(true) + nodes.map(({f, x, y}) =>
      `<a href="#file=${encodeURIComponent(f.path)}" data-file="${f.i}" data-status="${esc(f.st)}" aria-label="${esc(f.path)}" title="${esc(f.path)}"` +
      ` style="left:${100 * (x - w / 2) / width}%;top:${100 * y / height}%;width:${100 * w / width}%;height:${100 * h / height}%"></a>`
    ).join("") + "</div>";
    mini.hidden = $("#map-hide").hidden = false;
  }
  function hideMini() {
    previewQuery = "";
    mini.hidden = $("#map-hide").hidden = true;
    mini.replaceChildren();
  }
  function choose(next) {
    view = visuals.select(next, shown);
    const isGraph = view === "graph";
    if (!isGraph) lastVisual = view;
    viewport.hidden = $(".map-foot", dialog).hidden = $("#map-zoom").hidden = !isGraph;
    const label = isGraph ? "Filter map by path" : "Filter by path";
    search.placeholder = label;
    search.setAttribute("aria-label", label);
    if (!isGraph) {
      boundaries.hidden = true;
      graph.replaceChildren();
      layout = null;
    }
    if (!dialog.open) {
      dialog.append($("#tip"));
      dialog.showModal();
    }
    render();
  }
  function launch(next) {
    if (!shown.length || dialog.open || next === "graph" && shown.length < 2) return;
    fitAll = false;
    search.value = next === "graph" ? previewQuery : "";
    choose(next);
  }
  const open = () => launch("graph");
  const explore = () => launch(lastVisual);
  $("#visual-btn").addEventListener("click", explore);
  $("#visual-views").addEventListener("click", e => {
    const next = e.target.closest("[data-view]")?.dataset.view;
    if (next && next !== view) choose(next);
  });
  dialog.addEventListener("close", () => {
    if (dialog.open) return;
    document.body.append($("#tip"));
    graph.replaceChildren();
    visuals.clear();
    layout = null;
  });
  function update(files, version) {
    $("#map-tools").hidden = !files.length;
    $("#map-btn").hidden = files.length < 2;
    const changed = scores !== version;
    scores = version;
    if (shown.length === files.length && files.every((f, i) => f === shown[i])) {
      if (changed && dialog.open && (view === "folders" || view === "strips")) render();
      return;
    }
    shown = files;
    search.value = "";
    hideMini();
    if (dialog.open) {
      if (!shown.length) dialog.close();
      else choose(view);
    }
  }
  function attributed(cChanged) {
    if (cChanged) { sample = null; hideMini(); }
    if (!dialog.open) return;
    if (view === "timeline" || cChanged && (view === "graph" || view === "api")) choose(view);
    else visuals.select(view, shown);
  }
  for (const root of [graph, mini]) {
    root.addEventListener("click", e => {
      const node = e.target.closest("[data-file]");
      if (!node || e.metaKey || e.ctrlKey || e.shiftKey) return;
      e.preventDefault();
      const f = shown.find(f => f.i === +node.dataset.file);
      if (dialog.open) {
        dialog.close();
        preview();
      }
      goFile(f);
      mark(f);
    });
  }
  graph.addEventListener("pointerover", e => trace(e.target.closest("[data-file]")));
  graph.addEventListener("pointerleave", () => trace(graph.querySelector(":focus-visible")));
  graph.addEventListener("focusin", e => trace(e.target.closest("[data-file]")));
  graph.addEventListener("focusout", () => trace(null));
  // Touch and trackpads already scroll the viewport. Dragging its empty
  // space also lets a mouse reach distant nodes without a horizontal wheel.
  viewport.addEventListener("pointerdown", e => {
    if (e.pointerType !== "mouse" || e.button || e.target.closest("a") || !viewport.classList.contains("pannable")) return;
    const x = e.clientX + viewport.scrollLeft, y = e.clientY + viewport.scrollTop;
    viewport.setPointerCapture(e.pointerId);
    viewport.onpointermove = move => viewport.scrollTo(x - move.clientX, y - move.clientY);
    viewport.onlostpointercapture = () => { viewport.onpointermove = null; };
  });
  new ResizeObserver(() => { if (dialog.open && layout) zoom(); }).observe(viewport);
  $("#map-btn").addEventListener("click", open);
  $("#map-close").addEventListener("click", () => dialog.close());
  $("#map-hide").addEventListener("click", hideMini);
  choices.addEventListener("click", e => {
    const next = e.target.closest("[data-boundary]")?.dataset.boundary;
    if (!next || next === preference) return;
    preference = next;
    render();
    if (!mini.hidden) {
      preview();
      mark(currentFile());
    }
  });
  $("#map-out").addEventListener("click", () => zoom(0.8));
  $("#map-in").addEventListener("click", () => zoom(1.25));
  $("#map-fit").addEventListener("click", () => zoom(0));
  search.addEventListener("input", render);
  return {open, explore, update, mark, attributed};
}
