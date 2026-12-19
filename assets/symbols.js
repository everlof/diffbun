// The diff keeps its original markup. Resolve a UTF-16 column only on
// demand, even if syntax colouring and search split a word across spans.
function symbolInspector(host, {esc, tokenizeFile, tokens, paint, mainEl, fileAt, layout, locate}) {
  const panel = document.querySelector("#symbol-dialog");
  const title = panel.querySelector("#symbol-title"), body = panel.querySelector("#symbol-body");
  const back = panel.querySelector("#symbol-back"), show = panel.querySelector("#symbol-show");
  const forward = panel.querySelector("#symbol-forward"), scope = panel.querySelector("#symbol-scope");
  const expand = panel.querySelector("#symbol-expand"), dismiss = panel.querySelector("#symbol-close");
  const families = host.symbols;
  const supports = f => !!(f && families[f.lang] && !f.bin && f.kind !== "gen" && f.changed.length &&
    !/(^|\/)(vendor|node_modules|\.git|\.build|Pods|\.gradle)\//.test(f.path));
  let session, current, version = 0, timeout, idle;
  const stack = [], future = [];
  let previousFocus, restoreScroll, origin;
  const filename = path => path.slice(path.lastIndexOf("/") + 1);
  const el = selector => body.querySelector(selector);
  function names(text, tokens = []) {
    const matches = text.matchAll(/[$_\p{ID_Start}][$\u200c\u200d\p{ID_Continue}]*/gu);
    const words = [];
    let i = 0;
    for (const match of matches) {
      const column = match.index;
      while (i < tokens.length && tokens[i][1] <= column) i++;
      if (i < tokens.length && tokens[i][0] <= column && ["k", "n", "s", "c"].includes(tokens[i][2])) continue;
      words.push({column, name: match[0]});
    }
    return words;
  }
  function atPointer(e, code) {
    const caret = document.caretPositionFromPoint?.(e.clientX, e.clientY);
    const range = caret || document.caretRangeFromPoint?.(e.clientX, e.clientY);
    const node = caret ? caret.offsetNode : range?.startContainer;
    if (!node || !code.contains(node)) return;
    const prefix = document.createRange();
    prefix.selectNodeContents(code);
    prefix.setEnd(node, caret ? caret.offset : range.startOffset);
    return prefix.toString().length;
  }
  function underPointer(e, f) {
    const code = e.target.closest(".cd");
    if (!code || !supports(f) || e.target.closest("button")) return;
    const row = code.parentElement, split = row.classList.contains("r2");
    const marker = split ? code.previousElementSibling : row.querySelector(".im");
    const [hi, li] = (marker?.dataset.k || "").split(":").map(Number);
    const l = f.hunks[hi]?.lines[li];
    const column = atPointer(e, code);
    const word = names(l?.x ?? code.textContent, l?.tk).find(w => w.column <= column && w.column + w.name.length >= column);
    if (!word) return;
    const left = split && row.querySelector(".cd") === code;
    const side = left || l?.t === 2 ? "old" : "new";
    const line = l ? (side === "old" ? l.o : l.n) : Number(marker?.previousElementSibling?.previousElementSibling?.textContent);
    if (line) return {code, point: {...word, line, side}};
  }
  // Highlight across word-diff and search spans without rewriting the diff.
  let hovered;
  function clearHover() {
    if (!hovered) return;
    hovered.classList.remove("symbol-hover");
    hovered = null;
    CSS.highlights.delete("symbol-hover");
  }
  if (window.CSS?.highlights && window.Highlight) {
    mainEl.addEventListener("pointermove", e => {
      if (!e.metaKey && !e.ctrlKey) return clearHover();
      const card = e.target.closest(".file");
      const hit = card && underPointer(e, fileAt(+card.dataset.i));
      clearHover();
      if (!hit) return;
      const {code, point} = hit;
      const walker = document.createTreeWalker(code, NodeFilter.SHOW_TEXT);
      const range = document.createRange();
      let pos = 0;
      const end = point.column + point.name.length;
      for (let node; (node = walker.nextNode()); pos += node.length) {
        if (pos <= point.column && point.column < pos + node.length) range.setStart(node, point.column - pos);
        if (pos + node.length < end) continue;
        range.setEnd(node, end - pos);
        if (!Array.from(range.getClientRects()).some(r => e.clientX >= r.left && e.clientX <= r.right && e.clientY >= r.top && e.clientY <= r.bottom)) return;
        hovered = code;
        code.classList.add("symbol-hover");
        CSS.highlights.set("symbol-hover", new Highlight(range));
        return;
      }
    }, {passive: true});
    mainEl.addEventListener("pointerleave", clearHover);
    window.addEventListener("blur", clearHover);
    window.addEventListener("keyup", e => { if (!e.metaKey && !e.ctrlKey) clearHover(); });
  }
  function click(e, f) {
    const hit = underPointer(e, f);
    if (!hit) return false;
    const {code, point} = hit;
    e.preventDefault();
    clearHover();
    origin?.classList.remove("symbol-origin");
    origin = code;
    origin.classList.add("symbol-origin");
    start(f, point);
    // A dock opened under the pointer must leave the triggering line visible.
    const delta = code.getBoundingClientRect().bottom - mainEl.getBoundingClientRect().bottom + 12;
    if (delta > 0) {
      const before = mainEl.scrollTop;
      mainEl.scrollTop += delta;
      restoreScroll = {before, after: mainEl.scrollTop};
    }
    return true;
  }
  function choose(f, focused) {
    tokenizeFile(f);
    const choices = [], seen = new Set();
    outer: for (const l of focused ? [focused] : f.changed) {
      const side = l.t === 2 ? "old" : "new", line = side === "old" ? l.o : l.n;
      for (const word of names(l.x, l.tk)) {
        const key = side + ":" + word.name;
        if (seen.has(key)) continue;
        seen.add(key);
        choices.push({...word, line, side, text: l.x.trim().slice(0, 180)});
        if (choices.length >= 500) break outer;
      }
    }
    open({f, choices});
  }
  function start(f, {name, column, line, side}) {
    const path = side === "old" ? f.old || f.path : f.path;
    open({family: families[f.lang], side, entry: path, file: f.path, point: {path, name, line, column}});
  }
  function endpoint(params) {
    const url = new URL("/api/analysis/symbols", location.href);
    url.search = new URLSearchParams({build: host.build, since: host.since || "", ...params});
    return url.href;
  }
  async function launch(family, signal) {
    const parts = family === "js" ? ["typescript", "worker"] : ["worker"];
    const scripts = await Promise.all(parts.map(async part => {
      const res = await fetch(endpoint({part}), {signal, headers: {"X-Lens-Token": host.token}});
      if (!res.ok) throw Error();
      return res.blob();
    }));
    signal.throwIfAborted();
    const url = URL.createObjectURL(new Blob(scripts, {type: "application/javascript"}));
    try {
      const worker = new Worker(url);
      signal.addEventListener("abort", () => worker.terminate(), {once: true});
      return worker;
    } finally { URL.revokeObjectURL(url); }
  }
  function stop() {
    session?.controller.abort();
    session = null;
  }
  function save(list) {
    if (!current) return;
    if (!current.choices && !current.result) { stop(); return; }
    const code = el(".symbol-code"), rows = el(".symbol-list");
    current.scroll = {x: code?.scrollLeft || 0, y: code?.scrollTop || 0, list: rows?.scrollTop || 0};
    list.push(current);
    if (list.length > 24) list.shift();
  }
  function history(from, to) {
    if (!from.length) return;
    version++;
    clearTimeout(timeout);
    save(to);
    current = from.pop();
    render();
    if (!current.choices) (back.hidden ? forward.hidden ? dismiss : forward : back).focus({preventScroll: true});
  }
  function open(state) {
    clearTimeout(idle);
    clearTimeout(timeout);
    version++;
    save(stack);
    future.length = 0;
    current = state;
    if (panel.hidden) {
      previousFocus = document.activeElement;
      panel.hidden = false;
      layout();
    }
    render();
    if (state.choices) return;
    if (!back.hidden) back.focus({preventScroll: true});
    lookup(state, false);
  }
  async function lookup(state, check) {
    const id = ++version;
    const {family, entry, file, point, side} = state;
    if (check) {
      const progress = document.createElement("span");
      progress.setAttribute("role", "status");
      progress.textContent = "Checking " + state.result.checker + " types…";
      el("[data-symbol-check]").replaceWith(progress);
    }
    if (session?.family !== family) {
      stop();
      const controller = new AbortController();
      session = {family, controller, worker: launch(family, controller.signal)};
    }
    function fail() {
      if (id !== version) return;
      version++;
      clearTimeout(timeout);
      stop();
      if (check) {
        state.checkFailed = true;
        render();
        return;
      }
      body.innerHTML = '<p class="symbol-note" role="status">This identifier could not be resolved in the available source.</p>';
    }
    timeout = setTimeout(fail, 15000);
    try {
      const worker = await session.worker;
      if (id !== version) return;
      worker.onerror = fail;
      worker.onmessage = ({data}) => {
        if (id !== version || data.id !== id) return;
        if (data.error) return fail();
        clearTimeout(timeout);
        state.result = data;
        state.checkFailed = check && !data.checked;
        if (!point.peek) state.groups = data.groups;
        if (!state.groups[state.tab]) state.tab = Object.keys(state.groups)[0];
        if (check) state.scroll = null;
        render();
      };
      worker.postMessage({id, family, position: point, source: {
        entry, side, check, url: endpoint({part: "project", path: file, side}), token: host.token,
      }});
    } catch { fail(); }
  }

  function choicesHTML() {
    const {choices, query = ""} = current;
    if (!choices.length) return '<p class="symbol-note">No identifiers on these lines.</p>';
    return `<div class="symbol-search search-wrap"><input type="search" aria-label="Filter symbols" placeholder="Filter symbols" value="${esc(query)}">` +
      '<span>Ctrl or Cmd-click a name in the diff to jump directly.</span></div><div class="symbol-list"></div>';
  }
  function filterChoices() {
    const input = el("input");
    current.query = input.value;
    const search = input.value.trim().toLowerCase();
    const matches = [];
    current.choices.forEach((w, index) => {
      if (matches.length >= 100 || !w.name.toLowerCase().includes(search)) return;
      matches.push(`<div class="symbol-choice"><button class="link" data-choice="${index}">${esc(w.name)}</button>` +
        `<code>${esc(w.text)}</code><span class="${w.side === "old" ? "minus" : "plus"}">${w.side === "old" ? "−" : "+"}${w.line}</span></div>`);
    });
    el(".symbol-list").innerHTML = matches.join("") || '<p class="symbol-note">No matching symbols.</p>';
  }
  function previewHTML(p) {
    const state = {};
    return '<div class="symbol-code" tabindex="0" aria-label="Source preview">' + p.lines.map((text, i) => {
      const line = p.first + i, active = line === p.line;
      const tk = tokens(text, current.family, state);
      const spans = names(text, tk).map(({column, name}) => [column, column + name.length,
        active && column === p.column - p.offset ? "symbol-name symbol-target" : "symbol-name"]);
      return `<div${active ? ' class="selected"' : ""}><span class="symbol-line">${line}</span>` +
        `<code data-source="${i}">${paint(text, tk, spans)}</code></div>`;
    }).join("") + "</div>";
  }
  function sourceHTML() {
    const {point, result, groups, family} = current;
    const p = result.preview;
    const kind = point.peek ? "Usage" : result.resolved ? "Declaration" : groups.Declarations ? "Multiple declarations" : "No local declaration";
    const path = esc(p.path) + ":" + p.line;
    const info = result.inferred ? point.name + ": " + result.inferred : family === "js" || family === "c" ? result.info : "";
    let action = "";
    if (current.checkFailed) {
      action = '<span role="status" title="This folder could not be checked as a standalone module. Showing syntax matches.">Type check unavailable</span>';
    } else if (result.checked) {
      action = `<span title="Swift checked this folder as a standalone module">${result.checked} file${result.checked === 1 ? "" : "s"} checked</span>`;
    } else if (result.checker) {
      action = `<button class="link" data-symbol-check title="Check this revision’s folder with the local compiler in the macOS sandbox">Check ${esc(result.checker)} types</button>`;
    }
    return `<div class="symbol-source"><div class="symbol-locus"><div class="symbol-location" title="${path}">` +
      `<strong>${kind}</strong> · ${esc(filename(p.path))}:${p.line}</div>${action}</div>` +
      (info ? `<code class="symbol-info" title="${esc(info)}">${esc(info.split("\n")[0])}</code>` : "") +
      previewHTML(p) + "</div>";
  }
  function relationsHTML() {
    const {groups, tab, family, peekIndex} = current;
    if (!tab) return "";
    const tabs = Object.keys(groups).length === 1 ?
      `<strong data-group="${tab}">${tab}<span class="count">${groups[tab].count}</span></strong>` :
      Object.entries(groups).map(([label, group]) =>
      `<button class="chip${label === tab ? " inc" : ""}" data-group="${label}" aria-pressed="${label === tab}">${label}<span class="n">${group.count}</span></button>`).join("");
    const group = groups[tab];
    const rows = group.rows.map((r, i) => {
      const site = r.site || r, label = `<span>${esc(filename(site.path))}</span>:${site.line}`;
      const path = esc(site.path) + ":" + site.line;
      const location = r.site ? `<button class="link" data-site="${i}" aria-label="${esc(filename(site.path))}:${site.line}" title="Peek at ${path}">${label}</button>`
        : `<span title="${path}">${label}</span>`;
      const text = paint(r.excerpt, tokens(r.excerpt, family, {}), []);
      return `<div class="symbol-row${peekIndex === i ? " selected" : ""}">` +
        `<button class="link" data-follow="${i}" title="${esc(r.path)}:${r.line}">${esc(r.label || r.name)}</button>${location}` +
        `<code title="${esc(r.excerpt)}">${text}</code></div>`;
    }).join("");
    return `<div class="symbol-relations"><div class="symbol-tabs">${tabs}</div><div class="symbol-list">${rows}` +
      (group.count > group.rows.length ? `<p class="symbol-note">Showing the first ${group.rows.length} matches.</p>` : "") +
      "</div></div>";
  }
  function render() {
    const {choices, point, side, result, f, scroll} = current;
    back.hidden = !stack.length;
    forward.hidden = !future.length;
    show.hidden = true;
    title.textContent = choices ? filename(f.path) : point.name;
    title.title = choices ? f.path : point.name;
    scope.replaceChildren();
    if (choices) {
      body.innerHTML = choicesHTML();
      if (el("input")) {
        filterChoices();
        el("input").focus({preventScroll: true});
        el(".symbol-list").scrollTop = scroll?.list || 0;
      }
      return;
    }
    if (!result) {
      body.innerHTML = '<p class="symbol-note" role="status">Looking up ' + esc(point.name) + '…</p>';
      return;
    }
    const p = result.preview;
    const target = locate(p, side);
    show.hidden = !target;
    show.onclick = target && (() => { close(); target(); });
    const mode = current.family === "c" ? "C syntax" : current.family === "js" ? "TypeScript" : result.confirmed ? "Swift compiler" : "Possible matches";
    const method = current.family === "c" ? "Syntax only; conditional compilation and target types unresolved" : current.family === "js" ? "TypeScript · local sources and standard library" :
      result.checked ? `Swift checked ${result.checked} file${result.checked === 1 ? "" : "s"} in this folder. ` +
        (result.confirmed ? "Declaration matched by compiler ID." : "Navigation uses syntax.") : "Syntax only";
    const count = result.count + (result.count === 1 ? " file" : " files");
    const coverage = result.captured ? "Captured changes only" : result.partial ? "Partial snapshot" : "";
    const detail = [method, count + " in snapshot", coverage].filter(Boolean).join(" · ");
    scope.innerHTML = `<span class="symbol-side">${side === "old" ? "Before" : "After"}</span>` +
      `<span class="symbol-method" title="${detail}">${mode}</span>` +
      (coverage ? `<span class="tag" title="${detail}">${coverage}</span>` : "");
    body.innerHTML = sourceHTML() + relationsHTML();
    const code = el(".symbol-code"), line = el(".symbol-code .selected"), mark = el(".symbol-target");
    if (scroll) {
      code.scrollLeft = scroll.x;
      code.scrollTop = scroll.y;
    } else {
      if (line) {
        const top = mark?.offsetTop ?? line.offsetTop;
        const above = Math.floor(code.clientHeight / line.clientHeight / 3);
        code.scrollTop = Math.max(0, top - Math.max(1, above) * line.clientHeight - 4);
      }
    }
    if (el(".symbol-list")) el(".symbol-list").scrollTop = scroll?.list || current.listTop || 0;
  }

  body.addEventListener("input", filterChoices);
  body.addEventListener("click", e => {
    const button = e.target.closest("button");
    const {choices, result, groups, tab, family, side, entry, file, f} = current;
    const follow = (point, peekIndex) => {
      const peek = point.peek ? {groups, tab, peekIndex, listTop: el(".symbol-list").scrollTop} : {};
      open({family, side, entry, file, point, ...peek});
    };
    if (button?.hasAttribute("data-symbol-check")) return lookup(current, true);
    if (button?.hasAttribute("data-choice")) return start(f, choices[+button.dataset.choice]);
    if (button?.dataset.group) {
      if (current.tab === button.dataset.group) return;
      current.tab = button.dataset.group;
      current.peekIndex = null;
      el(".symbol-relations").outerHTML = relationsHTML();
      el(".chip.inc").focus({preventScroll: true});
    } else if (button?.hasAttribute("data-follow")) {
      const i = +button.dataset.follow;
      follow(groups[tab].rows[i], i);
    } else if (button?.hasAttribute("data-site")) {
      const i = +button.dataset.site;
      follow({...groups[tab].rows[i].site, peek: true}, i);
    } else if (e.target.closest(".symbol-name") && window.getSelection()?.isCollapsed) {
      const code = e.target.closest("[data-source]"), p = result.preview;
      const column = atPointer(e, code);
      const word = names(code.textContent).find(w => w.column <= column && w.column + w.name.length >= column);
      const line = p.first + (+code.dataset.source);
      if (word) follow({...word, path: p.path, line, column: word.column + (line === p.line ? p.offset : 0)});
    }
  });
  back.onclick = () => history(stack, future);
  forward.onclick = () => history(future, stack);
  expand.onclick = () => {
    const expanded = panel.classList.toggle("expanded");
    expand.setAttribute("aria-pressed", expanded);
    expand.title = expanded ? "Shrink inspector" : "Expand inspector";
    expand.setAttribute("aria-label", expand.title);
    layout();
  };
  function close() {
    version++;
    clearTimeout(timeout);
    if (!current.result && !current.choices) stop();
    current = null;
    stack.length = future.length = 0;
    origin?.classList.remove("symbol-origin");
    origin = null;
    const restoreFocus = panel.contains(document.activeElement);
    const restorePlace = restoreScroll && Math.abs(mainEl.scrollTop - restoreScroll.after) < 1;
    panel.hidden = true;
    body.replaceChildren();
    if (restorePlace) mainEl.scrollTop = restoreScroll.before;
    restoreScroll = null;
    if (restoreFocus && previousFocus?.isConnected) previousFocus.focus({preventScroll: true});
    previousFocus = null;
    layout();
    idle = setTimeout(stop, 90000);
  }
  dismiss.onclick = close;
  function key(e) {
    if (panel.hidden || e.defaultPrevented) return false;
    const inside = panel.contains(e.target);
    if (!inside && (e.target.closest("input, textarea, [contenteditable], .drawer, .modal, .chat") ||
        document.querySelector(".modal:not([hidden]), .drawer:not([hidden]), :popover-open"))) return false;
    if (e.key === "Escape") close();
    else if (e.altKey && e.key === "ArrowLeft" && stack.length) back.click();
    else if (e.altKey && e.key === "ArrowRight" && future.length) forward.click();
    else if (inside && e.target.matches("input") && e.key === "Enter") el("[data-choice]")?.click();
    else if (inside && current.choices && (e.key === "ArrowDown" || e.key === "ArrowUp")) {
      const buttons = Array.from(body.querySelectorAll("[data-choice]"));
      const n = buttons.indexOf(e.target) + (e.key === "ArrowDown" ? 1 : -1);
      (n < 0 ? el("input") : buttons[n])?.focus();
    } else return false;
    e.preventDefault();
    return true;
  }
  return {supports, click, choose, key};
}
