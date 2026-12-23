(() => {
"use strict";

// With #perf in the address, or window.LENS_PERF set before the page loads, the steps traced at the end of this
// section show in the browser's Performance panel as lens:<step>, and lens.perf() adds them up. bench/bench.mjs reads
// them too.
const PERF = !!window.LENS_PERF || /[#?&]perf\b/.test(location.href);
const T0 = performance.now();

// ---------------------------------------------------------------------------------------------------------------
// Data

const DATA = JSON.parse(document.getElementById("data").textContent);
const META = DATA.meta;
const COMMITS = DATA.commits || [];
// Each extension's icon and name, from review-lens; a page made before them gives every file the plain file icon.
const TYPES = DATA.types || {};
const REASONS = DATA.reasons || [];
const CONTENTS = DATA.contents || {};
// Full files are only needed as their cards appear. Keep their JSON strings separate from the eagerly parsed diff.
const CONTENT_ROWS = storedContentRows();
const CONTENT_SLOT = {get: fileContent, set: setFileContent, enumerable: true, configurable: true};

function storedContentRows() {
  const el = document.getElementById("contents");
  if (!el) return null;
  const text = el.textContent;
  el.textContent = "";
  return text ? text.split("\n") : null;
}

function fileContent() {
  const encoded = CONTENT_ROWS[this.i];
  const value = encoded == null ? null : JSON.parse(encoded);
  setFileContent.call(this, value);
  return value;
}

function setFileContent(value) {
  CONTENT_ROWS[this.i] = null;
  Object.defineProperty(this, "content", {value, writable: true, enumerable: true, configurable: true});
}
const STATUS = {A: "Added", M: "Modified", D: "Deleted", R: "Renamed", C: "Copied", T: "Type changed"};
const FILES = DATA.files.map(prepFile);
// The prepared rows replace the wire representation; retaining both doubles the row objects in a large review.
DATA.files = FILES;
document.getElementById("data").textContent = "";
const BY_PATH = new Map(FILES.map(f => [f.path, f]));
const BY_OLD_PATH = new Map();
for (const f of FILES) if (f.old && !BY_OLD_PATH.has(f.old)) BY_OLD_PATH.set(f.old, f);
const HAS_AI = FILES.some(f => f.hasAI);
const KEY = "review-lens:" + META.key;
// Set when review-lens --serve serves the page: then it has a chat with the agent that started it and with Jev.
const HOST = META.host || null;

function prepFile(raw, i) {
  const f = raw;
  f.i = i;
  const slash = f.path.lastIndexOf("/");
  f.dir = slash >= 0 ? f.path.slice(0, slash + 1) : "";
  f.name = f.path.slice(slash + 1);
  f.ico = icon(raw.ic || typeOf(f.ext)[0]);
  const wireHunks = raw.hunks || [], hunks = new Array(wireHunks.length), changed = [];
  let hasAI = false, weight = 2;
  for (let hi = 0; hi < wireHunks.length; hi++) {
    const h = wireHunks[hi], rows = h[5], lines = new Array(rows.length);
    for (let li = 0; li < rows.length; li++) {
      const r = rows[li];
      const l = lines[li] = {t: r[0], o: r[1], n: r[2], x: r[3], h: r[4] ?? null, a: r[5] ?? null, rs: r[6] || null, c: r[7] ?? null,
        detail: raw.details?.[hi + ":" + li] || {}, wd: r[8] || null, why: r[9] || null, hi, li, s: null};
      if (l.t) { changed.push(l); if (l.a != null) hasAI = true; }
    }
    hunks[hi] = {os: h[0], ol: h[1], ns: h[2], nl: h[3], sec: h[4] || "", lines};
    weight += lines.length + 1;
  }
  f.hunks = hunks;
  f.changed = changed;
  f.hasAI = hasAI;
  f.commits = raw.commits || [];
  if (CONTENT_ROWS && CONTENT_ROWS[i] != null && CONTENT_ROWS[i] !== "null") Object.defineProperty(f, "content", CONTENT_SLOT);
  else f.content = CONTENTS[String(i)] ?? null;
  f.size = (f.add || 0) + (f.del || 0);
  f.weight = weight;
  return f;
}

// A step's time as a performance measure; a string argument, like refresh's level, goes in its name.
function traced(name, fn) {
  return function (...args) {
    const t = performance.now();
    try {
      return fn.apply(this, args);
    } finally {
      performance.measure(`lens:${name}${typeof args[0] === "string" ? ":" + args[0] : ""}`, {start: t});
    }
  };
}
if (PERF) {
  performance.measure("lens:boot", {start: 0, end: T0});
  performance.measure("lens:data", {start: T0});
  start = traced("start", start);
  refresh = traced("refresh", refresh);
  recomputeScores = traced("recomputeScores", recomputeScores);
  computeOrder = traced("computeOrder", computeOrder);
  layoutCards = traced("layoutCards", layoutCards);
  renderNear = traced("renderNear", renderNear);
  renderCard = traced("renderCard", renderCard);
  bodyHTML = traced("bodyHTML", bodyHTML);
  renderTree = traced("renderTree", renderTree);
  drawFacets = traced("drawFacets", drawFacets);
  renderOverview = traced("renderOverview", renderOverview);
  drawRail = traced("drawRail", drawRail);
  runSearch = traced("runSearch", runSearch);
  updateCurrentFromScroll = traced("updateCurrentFromScroll", updateCurrentFromScroll);
  keepAnchor = traced("keepAnchor", keepAnchor);
  undrawFar = traced("undrawFar", undrawFar);
  invalidateBodies = traced("invalidateBodies", invalidateBodies);
  buildHitList = traced("buildHitList", buildHitList);
  renderFacets = traced("renderFacets", renderFacets);
  renderProgress = traced("renderProgress", renderProgress);
  renderLensBar = traced("renderLensBar", renderLensBar);
  railModel = traced("railModel", railModel);
  renderFocusNav = traced("renderFocusNav", renderFocusNav);
  highlightTree = traced("highlightTree", highlightTree);
  scrollTreeToCurrent = traced("scrollTreeToCurrent", scrollTreeToCurrent);
}

// ---------------------------------------------------------------------------------------------------------------
// Small helpers

const $ = (sel, root = document) => root.querySelector(sel);
const $$ = (sel, root = document) => Array.from(root.querySelectorAll(sel));
// The page's own icons: 16 by 16, drawn as lines in the text's colour.
const uiIcon = d => `<svg viewBox="0 0 16 16" aria-hidden="true">${d}</svg>`;
const ESC = {"&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;"};
const esc = s => String(s ?? "").replace(/[&<>"']/g, c => ESC[c]);
const fmt = n => Number(n || 0).toLocaleString("en-US");
const signed = n => (n > 0 ? "+" : n < 0 ? "−" : "") + fmt(Math.abs(n));
const clamp = (v, a, b) => Math.max(a, Math.min(b, v));
const bucket = s => s == null ? 0 : Math.min(9, Math.floor(s / 10));
// The browser extension opens a pull request's address here again, unless it says that GitHub's own page is wanted.
function onGitHub(address) {
  if (!/^https:\/\/github\.com\/[^/]+\/[^/]+\/pull\//.test(address)) return address;
  const url = new URL(address);
  url.searchParams.set("review-lens", "off");
  return url.href;
}
// A name as the page writes it, with its first letter large. Filters and commands take the value behind it as it is.
const cap = s => s.charAt(0).toUpperCase() + s.slice(1);
const kindName = kind => ({ci: "CI", gen: "Generated"})[kind] || cap(kind);
// What went wrong, as the page says it: the program's errors start small. A path or a command keeps its letters.
const reason = e => String((e && e.message) || e).replace(/^(?!(?:gh|git) )[a-z]+(?=[ ',;])/, word => cap(word));
// The same in a paragraph, with its full stop.
const sentence = e => reason(e).replace(/[^.!?…]$/, "$&.");
// Lines added and deleted. A side that has none isn't said.
const countsHTML = (add, del) => [add && `<span class="plus">+${fmt(add)}</span>`, del && `<span class="minus">−${fmt(del)}</span>`].filter(Boolean).join(" ");
const plural = (n, word, many) => `${fmt(n)} ${n === 1 ? word : (many || word + "s")}`;
// A share of a whole as a percentage that never shows a non-zero part as 0%, nor less than all of it as 100%.
const share = (n, total) => !total || !n ? "0%" : n * 100 < total ? "<1%" :
  Math.min(Math.round(100 * n / total), n < total ? 99 : 100) + "%";
// What a browser can't store, as it lets nothing be stored or is full, is known until the page closes.
const UNSTORED = new Map();
const store = {
  get(k, d) { try { const v = UNSTORED.get(k) ?? localStorage.getItem(k); return v == null ? d : JSON.parse(v); } catch (e) { return d; } },
  set(k, v) {
    const text = JSON.stringify(v);
    try { localStorage.setItem(k, text); UNSTORED.delete(k); } catch (e) { UNSTORED.set(k, text); }
  },
};
// A folder's, a card's or a menu's chevron: it points right, and turns down while its thing is open.
const CHEVRON = uiIcon('<path d="m6 3.5 4.5 4.5L6 12.5"/>');
// What marks a line of a set, everywhere it's said.
const DOT = '<span class="lens-dot" aria-hidden="true"></span>';
// Lists of things in files share these pieces (AGENTS.md). A path as a heading: the folder muted, the name bold and
// kept whole, breaking only after a slash.
const pathHTML = path => {
  const slash = path.lastIndexOf("/") + 1;
  return `<span class="file-path"><span class="dir">${esc(path.slice(0, slash)).replaceAll("/", "/<wbr>")}</span>` +
    `<span class="name">${esc(path.slice(slash))}</span></span>`;
};
// Items by their file, the files in the order of their first item, so a ranked list keeps its ranking.
const byPath = (items, pathOf = item => item.path) => {
  const files = new Map();
  for (const item of items) files.set(pathOf(item), [...files.get(pathOf(item)) || [], item]);
  return files;
};
// Before and after as rows of a small diff: a part per row, the unchanged ones plain and the others marked − and +.
// Parts named "name: level", such as a token's scopes, line up by name, so issues: write sits above issues: read.
function changeRowsHTML(before, after) {
  const name = part => part.split(": ")[0];
  const rows = [...before, ...after].every(part => /^[\w.-]+: [\w-]+$/.test(part)) ?
    [...new Set([...before, ...after].map(name))].sort().flatMap(key => {
      const old = before.find(part => name(part) === key), now = after.find(part => name(part) === key);
      return old === now ? [["", old]] : [old && ["del", old], now && ["add", now]].filter(Boolean);
    }) :
    [...before.map(part => [after.includes(part) ? "" : "del", part]), ...after.filter(part => !before.includes(part)).map(part => ["add", part])];
  return !rows.length ? "" : '<div class="change-rows">' + rows.map(([kind, text]) =>
    `<code${kind ? ` class="${kind}"` : ""}>${kind === "del" ? "−" : kind === "add" ? "+" : " "} ${esc(text)}</code>`).join("") + "</div>";
}

// <lens-select>: a choice from a list, drawn like the page's other controls, as a <select> looks different in every
// browser. Its <option>s are its choices; like a <select> it has a value and fires change. The menu opens below it, or
// above it where the window ends sooner: arrows and Home/End move, Enter or Space chooses, Escape closes.
class LensSelect extends HTMLElement {
  connectedCallback() {
    if (this.button) return;
    this.choices = $$("option", this).map(o => ({value: o.value, text: o.textContent}));
    const name = this.getAttribute("aria-label") || "";
    this.button = Object.assign(document.createElement("button"), {type: "button", className: "btn lens-select-btn"});
    this.button.setAttribute("aria-haspopup", "listbox");
    this.button.setAttribute("aria-expanded", "false");
    this.list = Object.assign(document.createElement("div"), {className: "lens-menu", tabIndex: -1});
    this.list.setAttribute("role", "listbox");
    this.list.setAttribute("popover", "auto");
    this.list.setAttribute("aria-label", name);
    this.list.innerHTML = this.choices.map((c, k) => `<div role="option" id="${esc(this.id)}-${k}" data-value="${esc(c.value)}">${esc(c.text)}</div>`).join("");
    this.replaceChildren(this.button, this.list);
    this.value = this._value ?? this.choices[0]?.value;
    // A press on the button shuts its open menu, as one anywhere else does, and the click that ends it doesn't open it again.
    this.button.addEventListener("pointerdown", () => { this.shut = this.list.matches(":popover-open"); });
    this.button.addEventListener("click", () => { if (!this.shut) this.open(); this.shut = false; });
    this.button.addEventListener("keydown", e => {
      if (["ArrowDown", "ArrowUp", "Enter", " "].includes(e.key)) { e.preventDefault(); this.open(); }
    });
    this.list.addEventListener("click", e => { const o = e.target.closest('[role="option"]'); if (o) this.choose(o.dataset.value); });
    this.list.addEventListener("mousemove", e => { const o = e.target.closest('[role="option"]'); if (o) this.activate([...this.list.children].indexOf(o)); });
    this.list.addEventListener("keydown", e => {
      e.stopPropagation();  // the page's shortcuts wait while the menu is open
      const k = this.active, last = this.choices.length - 1;
      if (e.key === "ArrowDown") this.activate(Math.min(k + 1, last));
      else if (e.key === "ArrowUp") this.activate(Math.max(k - 1, 0));
      else if (e.key === "Home") this.activate(0);
      else if (e.key === "End") this.activate(last);
      else if (e.key === "Enter" || e.key === " ") this.choose(this.choices[k].value);
      else if (e.key === "Escape" || e.key === "Tab") this.close();
      else return;
      if (e.key !== "Tab") e.preventDefault();
    });
    this.list.addEventListener("toggle", e => {
      this.button.setAttribute("aria-expanded", e.newState === "open");
      if (e.newState === "closed" && this.list.contains(document.activeElement)) this.button.focus();
    });
  }
  get value() { return this._value; }
  set value(v) {
    this._value = v;
    if (!this.button) return;
    const choice = this.choices.find(c => c.value === v) || this.choices[0];
    this.button.innerHTML = `<span>${esc(choice?.text)}</span>${CHEVRON}`;
    this.button.setAttribute("aria-label", `${this.getAttribute("aria-label")}: ${choice?.text}`);
    for (const o of this.list.children) o.setAttribute("aria-selected", o.dataset.value === v);
  }
  activate(k) {
    this.active = k;
    [...this.list.children].forEach((o, i) => o.classList.toggle("active", i === k));
    this.list.setAttribute("aria-activedescendant", this.list.children[k].id);
    this.list.children[k].scrollIntoView({block: "nearest"});
  }
  open() {
    const r = this.button.getBoundingClientRect(), below = innerHeight - 12 - r.bottom, above = r.top - 12, {style} = this.list;
    Object.assign(style, {minWidth: `${r.width}px`, maxHeight: ""});
    this.list.showPopover();
    const h = this.list.offsetHeight, up = h > below && above > below;
    Object.assign(style, {maxHeight: `${Math.max(80, up ? above : below)}px`, left: `${clamp(r.left, 8, Math.max(8, innerWidth - this.list.offsetWidth - 8))}px`,
      top: `${up ? r.top - 4 - Math.min(h, above) : r.bottom + 4}px`});
    this.list.classList.toggle("up", up);
    this.activate(Math.max(0, this.choices.findIndex(c => c.value === this._value)));
    this.list.focus();
  }
  close() { if (this.list.matches(":popover-open")) this.list.hidePopover(); }
  choose(v) {
    const changed = v !== this._value;
    this.value = v;
    this.close();
    this.button.focus();
    if (changed) this.dispatchEvent(new Event("change", {bubbles: true}));
  }
}
customElements.define("lens-select", LensSelect);
function debounce(fn, ms) {
  let t = 0;
  return (...a) => { clearTimeout(t); t = setTimeout(() => fn(...a), ms); };
}
// An open dialog covers the rest of the page, so what has to show over it goes into it.
const raise = el => {
  const at = $$("dialog[open]").at(-1) || document.body;
  if (el.parentNode !== at) at.append(el);
};
// A short message, for as long as it takes to read. One that offers something to do about it stays longer.
function toast(msg, label, act) {
  const el = $("#toast");
  raise(el);
  el.textContent = msg;
  if (act) {
    const b = document.createElement("button");
    b.className = "link";
    b.textContent = label;
    b.addEventListener("click", () => { el.hidden = true; act(); });
    el.append(b);
  }
  el.hidden = false;
  clearTimeout(toast.t);
  toast.t = setTimeout(() => { el.hidden = true; }, act ? 8000 : Math.max(1600, String(msg).length * 60));
}
async function copyText(text) {
  try {
    await navigator.clipboard.writeText(text);
  } catch (e) {
    const ta = document.createElement("textarea");
    ta.value = text;
    document.body.appendChild(ta);
    ta.select();
    try { document.execCommand("copy"); } catch (e2) { /* nothing else to try */ }
    ta.remove();
  }
}
function riskPill(r, title) {
  if (r == null) return `<span class="risk" title="${esc(title || "Not scored")}">–</span>`;
  return `<span class="risk rk${bucket(r)}" title="${esc(title || "Importance " + r)}">${r}</span>`;
}
function commitLabel(i) {
  const c = COMMITS[i];
  return c ? `${i + 1}. ${c.subj}` : `#${i + 1}`;
}

// ---------------------------------------------------------------------------------------------------------------
// Settings: global ones follow the reader across reports, the rest belong to this report. A browser keeps them by
// address, and each change is served at its own, so the server has the global ones too, for every change: they come on
// the page's root element, and go back as the reader changes them. What changed last wins.

const GLOBAL_KEYS = ["theme", "view", "heat", "wrap", "fold", "hideImports", "hideWhitespace", "showWhitespace", "nums", "sideW", "filtersOpen",
  "chatOpen", "jsonView", "markdownView", "lockView", "msgpackView"];
const DEFAULTS = {
  theme: "auto", view: "unified", heat: "strip", wrap: false, fold: false, hideImports: false, hideWhitespace: false, showWhitespace: false, nums: false, sideW: 320,
  // How a JSON, Markdown, lock or MessagePack file is shown above its source diff (FormattedDiff's views).
  jsonView: "table", markdownView: "rendered", lockView: "table", msgpackView: "table",
  source: HAS_AI ? "auto" : "heur", threshold: 40, group: "tree", sort: "risk", onlyFocus: false,
  hideViewed: false, ovOpen: false,
  // The Filters box starts closed, so the file list is right under it; it stays as the reader leaves it.
  filtersOpen: false,
  // Whether a served change opens with its chat, where there's room for it beside the diff.
  chatOpen: true,
};
const globals = from => Object.fromEntries(GLOBAL_KEYS.filter(k => k in from).map(k => [k, from[k]]));
const OWN = store.get("review-lens:prefs", {}), KEPT = JSON.parse(document.documentElement.dataset.settings || "{}");
const UNSENT = OWN.at > (KEPT.at || 0);  // changed here while the server was gone
const S = Object.assign({}, DEFAULTS, globals(UNSENT ? KEPT : OWN), globals(UNSENT ? OWN : KEPT));
const saved = store.get(KEY + ":ui", {});
Object.assign(S, saved.s || {});
// A freshly generated report opens the way its command line asked for.
if (saved.generated !== META.generated) {
  for (const [k, v] of Object.entries(META.ui || {})) if (v != null) S[k] = v;
}
if (!HAS_AI) S.source = "heur";
S.threshold = clamp(+(S.threshold ?? 40), 0, 100);

// The setting that keeps the reader's view of each kind of formatted preview, and the view a file is drawn with.
const FORMAT_VIEWS = {json: "jsonView", markdown: "markdownView", lock: "lockView", msgpack: "msgpackView"};
const formattedView = f => FormattedDiff.view(f, S[FORMAT_VIEWS[f.formatted?.kind]]);

const F = Object.assign({path: "", inc: {}, exc: {}}, saved.filters || {});
let QUERY = "";

let GLOBALS = globals(S), GLOBALS_AT = OWN.at;
function save() {
  const g = globals(S), changed = GLOBAL_KEYS.filter(k => g[k] !== GLOBALS[k]);
  if (changed.length) {
    GLOBALS = g;
    GLOBALS_AT = Date.now() / 1000;
    sendSettings(Object.fromEntries(changed.map(k => [k, g[k]])));
  }
  store.set("review-lens:prefs", {...g, at: GLOBALS_AT});
  const s = {};
  for (const k of Object.keys(S)) if (!GLOBAL_KEYS.includes(k)) s[k] = S[k];
  store.set(KEY + ":ui", {generated: META.generated, s, filters: F});
}
const saveSoon = debounce(save, 300);

// Only the reader's own browser gets the server's settings, so someone who sees the page through a proxy keeps theirs.
function sendSettings(changed) {
  if (!HOST || !("settings" in document.documentElement.dataset)) return;
  fetch("/api/settings", {method: "POST", keepalive: true, headers: {"Content-Type": "application/json", "X-Lens-Token": HOST.token},
    body: JSON.stringify(changed)}).catch(() => { /* the next page from this address sends them */ });
}
if (UNSENT) sendSettings(globals(OWN));

let VIEWED = store.get(KEY + ":viewed", {});
let NOTES = store.get(KEY + ":notes", {});
let LATER = new Set(store.get(KEY + ":later-files", []));
function saveViewed() {
  store.set(KEY + ":viewed", VIEWED);
  store.set(KEY + ":later-files", [...LATER]);
  keptLocally();
}
const saveNotes = () => { store.set(KEY + ":notes", NOTES); keptLocally(); };
// Another tab with this page kept a note or a viewed file. This tab takes them over: it keeps all of its own at once,
// so its next one would undo them.
window.addEventListener("storage", e => {
  if (e.key === KEY + ":notes") NOTES = store.get(e.key, {});
  else if (e.key === KEY + ":viewed") VIEWED = store.get(e.key, {});
  else if (e.key === KEY + ":later-files") LATER = new Set(store.get(e.key, []));
  else if (e.key === KEY + ":parked") { PARKED.clear(); for (const [at, text] of store.get(e.key, [])) PARKED.set(at, text); }
  else return;
  HEADS++;
  refresh("filters", true);
  renderNotesCount();
  if (!$("#notes-drawer").hidden) renderNotes();
});

// What a file is marked viewed by: its path. One that became a link is two files with one path, the old one deleted and
// the link added, and each has a mark of its own.
const viewedKey = f => BY_PATH.get(f.path) === f ? f.path : `${f.st} ${f.path}`;

function reviewState(f) {
  const v = VIEWED[viewedKey(f)];
  return v == null ? "todo" : v === f.hash ? "done" : "stale";
}

// ---------------------------------------------------------------------------------------------------------------
// Scores

function score(l) {
  if (!l.t) return null;
  const a = l.a, h = l.h;
  switch (S.source) {
    case "ai": return a;
    case "heur": return h;
    case "blend": return a == null ? h : h == null ? a : Math.round(0.65 * a + 0.35 * h);
    default: return a ?? h;
  }
}

function fileRisk(f) {
  const a = f.arisk ?? null, h = f.hrisk ?? 0;
  switch (S.source) {
    case "ai": return a;
    case "heur": return h;
    case "blend": return a == null ? h : Math.round(0.65 * a + 0.35 * h);
    default: return a ?? h;
  }
}

let SCORED = null;  // the source of the scores the rows show
let scoreVersion = 0;

function recomputeScores() {
  const T = S.threshold;
  SCORED = S.source;
  scoreVersion++;
  for (const f of FILES) {
    let max = null, focus = 0;
    const signals = new Set();
    for (const l of f.changed) {
      l.s = score(l);
      if (l.s != null && (max == null || l.s > max)) max = l.s;
      if (l.s != null && l.s >= T) {
        focus++;
        if (l.rs) for (const r of l.rs) signals.add(REASONS[r]);
      }
    }
    f.max = max;
    f.focus = focus;
    f.signals = signals;
    f.risk = fileRisk(f);
  }
}

// ---------------------------------------------------------------------------------------------------------------
// Filtering, grouping and order

const QUIET_SIGNALS = new Set(["test", "whitespace", "moved", "comment", "import", "logging", "copy text"]);
const FACETS = [
  {id: "st", title: "Status", values: f => [f.st], label: v => STATUS[v] || v},
  {id: "kind", title: "Kind", values: f => [f.kind], text: kindName, tip: kindName},
  {id: "ext", title: "File type", values: f => [f.ext ? "." + f.ext : "(none)"], label: v => extName(v),
    icon: v => typeOf(extOf(v))[0], tip: v => v === "(none)" || extName(v).includes(v) ? extName(v) : `${extName(v)} (${v})`},
  {id: "mod", title: "Module", values: f => [f.mod || "(root)"]},
  {id: "set", title: "Source set", values: f => [f.set || "(none)"], text: v => v === "(none)" ? "No source set" : v, hide: () => !FILES.some(f => f.set)},
  // A commit is a row of its own, numbered, the subject as long as the list is wide.
  {id: "commit", title: "Commit", values: f => f.commits.map(String), label: v => commitLabel(+v),
    rows: true, card: true, num: v => +v + 1, text: v => COMMITS[+v] ? COMMITS[+v].subj : `#${+v + 1}`,
    hide: () => COMMITS.length < 2, order: (a, b) => +a - +b},
  {id: "sig", title: "Signals at focus", values: f => [...f.signals].filter(s => !QUIET_SIGNALS.has(s)), text: cap, tip: cap},
  // Its values come and go as the reader reviews, so it's there from the start.
  {id: "rev", title: "Review", always: true, values: f => LATER.has(f.path) ? [reviewState(f), "later"] : [reviewState(f)],
    label: v => ({todo: "Not viewed", done: "Viewed", stale: "Changed since viewed", later: "Review later"})[v] || v},
  // Picked by the agent, Jev or a script rather than from chips, so only the picked values are listed.
  {id: "dir", title: "Folder", values: f => folders(f), pinned: true},
  {id: "file", title: "File", values: f => [f.path], pinned: true},
];

function typeOf(ext) {
  return TYPES[ext || ""] || ["file", ext ? "." + ext : "No extension"];
}
// The classes that draw an icon from review-lens's icon_css; one it didn't draw falls back to the plain file icon.
function icon(name) {
  return "ico ic-" + String(name).replace(/[^\w-]/g, "");
}

// What the File type filter calls an extension: its type's name, and the extension too when two have one name, like
// yml and yaml.
let EXT_NAMES = null;
const extOf = v => v === "(none)" ? "" : v.slice(1);
function extName(v) {
  const ext = extOf(v);
  if (!EXT_NAMES) {
    const exts = [...new Set(FILES.map(f => f.ext || ""))], uses = new Map();
    for (const e of exts) uses.set(typeOf(e)[1], (uses.get(typeOf(e)[1]) || 0) + 1);
    EXT_NAMES = new Map(exts.map(e => [e, typeOf(e)[1] + (e && uses.get(typeOf(e)[1]) > 1 ? ` (.${e})` : "")]));
  }
  return EXT_NAMES.get(ext) || typeOf(ext)[1];
}

function folders(f) {
  if (!f._dirs) {
    f._dirs = [];
    for (let k = f.dir.indexOf("/"); k >= 0; k = f.dir.indexOf("/", k + 1)) f._dirs.push(f.dir.slice(0, k + 1));
  }
  return f._dirs;
}

function globRe(p) {
  let re = "";
  for (let i = 0; i < p.length; i++) {
    const c = p[i];
    if (c === "*") {
      if (p.startsWith("**/", i) && (!i || p[i - 1] === "/")) { re += "(?:.*/)?"; i += 2; }  // any folders, or none
      else if (p[i + 1] === "*") { re += ".*"; i++; } else re += "[^/]*";
    } else if (c === "?") re += "[^/]";
    else re += c.replace(/[.+^${}()|[\]\\]/g, "\\$&");
  }
  return new RegExp("^" + re + "$", "i");
}

function pathTerms(text = F.path) {
  return String(text).trim().split(/\s+/).filter(Boolean).map(t => {
    const neg = t.startsWith("!");
    const p = neg ? t.slice(1) : t;
    if (!p) return null;
    if (/[*?]/.test(p)) {
      const re = globRe(p), below = globRe(p + "/**"), slash = p.includes("/");
      return {neg, test: f => re.test(f.path) || (!slash && re.test(f.name)) || below.test(f.path)};
    }
    const lower = p.toLowerCase();
    return {neg, test: f => f.path.toLowerCase().includes(lower)};
  }).filter(Boolean);
}

function passesFacet(f, facet) {
  const inc = F.inc[facet.id], exc = F.exc[facet.id];
  if (!(inc && inc.length) && !(exc && exc.length)) return true;
  const vals = facet.values(f);
  if (inc && inc.length && !vals.some(v => inc.includes(v))) return false;
  if (exc && exc.length && vals.some(v => exc.includes(v))) return false;
  return true;
}

function passesBasics(f, terms, ignoreLens) {
  for (const t of terms) if (t.test(f) === t.neg) return false;
  if (S.onlyFocus && !f.focus) return false;
  if (S.hideViewed && reviewState(f) === "done") return false;
  if (QUERY && !HITS.has(f.i)) return false;
  if (!ignoreLens && LENS && LENS.only && !lensFile(f)) return false;
  return true;
}

function filterFiles(skipFacet, ignoreLens) {
  const terms = pathTerms();
  return FILES.filter(f => passesBasics(f, terms, ignoreLens) && FACETS.every(x => x === skipFacet || passesFacet(f, x)));
}

function compareFiles(a, b) {
  if (S.sort === "risk") {
    const d = (b.risk ?? -1) - (a.risk ?? -1);
    if (d) return d;
    if (b.focus !== a.focus) return b.focus - a.focus;
  } else if (S.sort === "size" && b.size !== a.size) {
    return b.size - a.size;
  }
  return a.path < b.path ? -1 : a.path > b.path ? 1 : 0;
}

let SHOWN = [];      // files that pass the filters
let ORDER = [];      // the same files in the order the sidebar and the diff show them
let GROUPS = null;   // what the sidebar draws

function computeOrder() {
  SHOWN = filterFiles(null);
  const files = SHOWN.slice().sort(compareFiles);
  if (S.group === "tree") {
    GROUPS = {tree: buildTree(files)};
    ORDER = [];
    (function walk(node) {
      for (const item of node.children) {
        if (item.children) walk(item);
        else ORDER.push(item);
      }
    })(GROUPS.tree);
  } else if (S.group === "none") {
    GROUPS = {flat: files};
    ORDER = files;
  } else {
    const map = new Map();
    const add = (key, label, f) => {
      if (!map.has(key)) map.set(key, {key, label, files: []});
      map.get(key).files.push(f);
    };
    for (const f of files) {
      if (S.group === "module") add(f.mod || "(root)", f.mod || "(root)", f);
      else if (S.group === "kind") add(f.kind, kindName(f.kind), f);
      else if (S.group === "ext") add(f.ext || "", extName(f.ext ? "." + f.ext : "(none)"), f);
      else if (S.group === "commit") {
        if (!f.commits.length) add("~", "(no commit)", f);
        for (const c of f.commits) add(String(c).padStart(5, "0"), commitLabel(c), f);
      }
    }
    const groups = [...map.values()];
    for (const g of groups) {
      g.max = Math.max(-1, ...g.files.map(f => f.risk ?? -1));
      g.size = g.files.reduce((n, f) => n + f.size, 0);
    }
    if (S.group === "commit") groups.sort((a, b) => a.key < b.key ? -1 : 1);
    else if (S.sort === "risk") groups.sort((a, b) => b.max - a.max || (a.key < b.key ? -1 : 1));
    else if (S.sort === "size") groups.sort((a, b) => b.size - a.size || (a.key < b.key ? -1 : 1));
    else groups.sort((a, b) => a.key < b.key ? -1 : 1);
    GROUPS = {groups};
    const seen = new Set();
    ORDER = [];
    for (const g of groups) for (const f of g.files) if (!seen.has(f.i)) { seen.add(f.i); ORDER.push(f); }
  }
  ORDER.forEach((f, k) => { f.pos = k; });
  changeMap.update(SHOWN, scoreVersion);
}

function buildTree(files) {
  const root = {name: "", path: "", dirs: [], files: [], map: new Map()};
  for (const f of files) {
    let node = root;
    const parts = f.path.split("/");
    for (let k = 0; k < parts.length - 1; k++) {
      const path = parts.slice(0, k + 1).join("/");
      if (!node.map.has(parts[k])) {
        const d = {name: parts[k], path, dirs: [], files: [], map: new Map()};
        node.map.set(parts[k], d);
        node.dirs.push(d);
      }
      node = node.map.get(parts[k]);
    }
    node.files.push(f);
  }
  (function finish(node) {
    for (const d of node.dirs) finish(d);
    // Folders with a single folder inside read better as one row.
    node.dirs = node.dirs.map(d => {
      while (d.dirs.length === 1 && !d.files.length) {
        const only = d.dirs[0];
        d = Object.assign({}, only, {name: d.name + "/" + only.name});
      }
      return d;
    });
    // Each child's totals are already known; do not collect every descendant again at each folder level.
    node.max = -1;
    node.size = 0;
    node.count = node.files.length;
    node.viewed = 0;
    for (const f of node.files) {
      node.max = Math.max(node.max, f.risk ?? -1);
      node.size += f.size;
      if (reviewState(f) === "done") node.viewed++;
    }
    for (const d of node.dirs) {
      node.max = Math.max(node.max, d.max);
      node.size += d.size;
      node.count += d.count;
      node.viewed += d.viewed;
    }
    if (S.sort === "size") node.dirs.sort((a, b) => b.size - a.size || (a.name < b.name ? -1 : 1));
    else node.dirs.sort((a, b) => a.name < b.name ? -1 : 1);
    // Compare each folder by its highest-ranked descendant. A root file can outrank a folder.
    node.children = [...node.dirs, ...node.files];
    if (S.sort === "risk") {
      node.children.sort((a, b) => compareFiles(a.first || a, b.first || b));
      node.first = node.children[0]?.first || node.children[0];
    }
  })(root);
  return root;
}

// ---------------------------------------------------------------------------------------------------------------
// Code search

let HITS = new Map();   // file index -> Map("hunk:line" -> [[start, end], ...])
let HITLIST = [];
let HCUR = -1;

function searchMatcher(q) {
  const m = /^\/(.+)\/([a-z]*)$/.exec(q);
  if (m) {
    let re;
    try { re = new RegExp(m[1], (m[2] || "").replace(/g/g, "") + "g"); } catch (e) { return null; }
    return text => {
      const out = [];
      re.lastIndex = 0;
      let x;
      while ((x = re.exec(text)) && out.length < 50) {
        if (!x[0].length) { re.lastIndex++; continue; }
        out.push([x.index, x.index + x[0].length]);
      }
      return out;
    };
  }
  const sensitive = q !== q.toLowerCase();
  // Of all letters only İ becomes two characters, which would move the hits behind it.
  const lower = s => { const low = s.toLowerCase(); return low.length === s.length ? low : s.replaceAll("İ", "i").toLowerCase(); };
  const needle = sensitive ? q : lower(q);
  return text => {
    const hay = sensitive ? text : lower(text);
    const out = [];
    let k = hay.indexOf(needle);
    while (k >= 0 && out.length < 50) {
      out.push([k, k + needle.length]);
      k = hay.indexOf(needle, k + needle.length);
    }
    return out;
  };
}

function runSearch() {
  HITS = new Map();
  HCUR = -1;
  if (!QUERY) return;
  const match = searchMatcher(QUERY);
  if (!match) return;
  for (const f of FILES) {
    let m = null;
    for (const h of f.hunks) {
      for (const l of h.lines) {
        const r = match(l.x);
        if (r.length) (m || (m = new Map())).set(l.hi + ":" + l.li, r);
      }
    }
    if (m) HITS.set(f.i, m);
  }
}

// Searches for QUERY, and draws again the cards whose highlights change: those with hits before or now.
function search() {
  const changed = new Set(HITS.keys());
  runSearch();
  for (const i of HITS.keys()) changed.add(i);
  refresh("filters", changed);
}

function buildHitList() {
  const cur = HITLIST[HCUR];
  HITLIST = [];
  for (const f of ORDER) {
    const m = HITS.get(f.i);
    if (!m) continue;
    // Search inserts these keys in row order, so sorting files only needs to concatenate the actual hits.
    for (const [key, ranges] of m) {
      const [hi, li] = key.split(":").map(Number);
      for (let k = 0; k < ranges.length; k++) HITLIST.push({f, hi, li, k});
    }
  }
  // A filter or another order moves the hit the reader is at, or takes it away.
  HCUR = cur ? HITLIST.findIndex(h => h.f === cur.f && h.hi === cur.hi && h.li === cur.li && h.k === cur.k) : -1;
}

const hitsText = () => !QUERY ? "" : !HITLIST.length ? "no hits" : HCUR < 0 ? plural(HITLIST.length, "hit") : `${fmt(HCUR + 1)}/${fmt(HITLIST.length)}`;
// Beside what was typed, which leaves room for it at its longest and so doesn't move as the reader goes through them.
function showHits() {
  const el = $("#search-hits"), room = String(2 * fmt(HITLIST.length).length + 1), box = el.parentElement;
  el.textContent = hitsText();
  if (box.style.getPropertyValue("--hits") !== room) box.style.setProperty("--hits", room);
}

// ---------------------------------------------------------------------------------------------------------------
// Lenses: lines, and whole files, that the agent, Jev or a script marked, such as "every hardcoded string"

let LENS = null;  // {name, from, only, keys: Map(file index -> Map("hunk:line" -> note)), files: Set, count, card}
// Every set of marks the agent or Jev made in the chat, by its card's id: {id, name, from, spec, lines, files}. The
// server keeps them with the chat, so they come back after a reload, and the reader can show any of them again.
const SETS = new Map();

function lensNote(f, l) {
  const m = LENS && LENS.keys.get(f.i);
  return m ? m.get(l.hi + ":" + l.li) : undefined;
}
const inLens = (f, l) => lensNote(f, l) !== undefined;
const lensFile = f => !!LENS && (LENS.keys.has(f.i) || LENS.files.has(f.i));
const lensCount = f => LENS && LENS.keys.has(f.i) ? LENS.keys.get(f.i).size : 0;

// The rows that matter now: the lens's while there is one, else the changed lines at the focus threshold.
function isHot(f, l) {
  if (LENS) return inLens(f, l) || (!!l.t && LENS.files.has(f.i));
  return !!l.t && l.s != null && l.s >= S.threshold;
}

// A file by its path, the end of its path or its name, as long as only one file fits.
function findFile(p) {
  p = String(p ?? "").trim().replace(/^\.?\//, "");
  if (!p) return null;
  const exact = BY_PATH.get(p) || BY_OLD_PATH.get(p);
  if (exact) return exact;
  const lower = "/" + p.toLowerCase();
  for (const fits of [f => f.path.endsWith("/" + p), f => f.name === p, f => ("/" + f.path.toLowerCase()).endsWith(lower)]) {
    const found = FILES.filter(fits);
    if (found.length === 1) return found[0];
    if (found.length > 1) throw new Error(`"${p}" fits ${found.length} files, like ${found.slice(0, 3).map(f => f.path).join(", ")}`);
  }
  return null;
}

function needFile(p) {
  const f = findFile(p);
  if (!f) throw new Error(`no file "${p}" in this change`);
  return f;
}

// Rows by line number. "new" counts in the new file and "old" in the old one; with no side, a deleted line counts
// by its old number when no row of the new file has the number.
function rowsAt(f, from, to, side) {
  if (from === to) {
    // Agent marking commonly names hundreds of individual lines in the same file. Build its lookup once.
    if (!f._lineIndex) {
      const index = {old: new Map(), new: new Map(), deleted: new Map()};
      const add = (map, n, l) => {
        if (n == null) return;
        if (!map.has(n)) map.set(n, []);
        map.get(n).push(l);
      };
      for (const h of f.hunks) for (const l of h.lines) {
        if (l.t !== 1) add(index.old, l.o, l);
        if (l.t !== 2) add(index.new, l.n, l);
        if (l.t === 2) add(index.deleted, l.o, l);
      }
      f._lineIndex = index;
    }
    const rows = f._lineIndex[side === "old" ? "old" : "new"].get(from);
    return rows || (!side && f._lineIndex.deleted.get(from)) || [];
  }
  const out = [];
  const num = (l, s) => s === "old" ? (l.t !== 1 ? l.o : null) : (l.t !== 2 ? l.n : null);
  for (const h of f.hunks) for (const l of h.lines) {
    const n = num(l, side === "old" ? "old" : "new");
    if (n != null && n >= from && n <= to) out.push(l);
  }
  if (!out.length && !side) {
    for (const h of f.hunks) for (const l of h.lines) if (l.t === 2 && l.o >= from && l.o <= to) out.push(l);
  }
  return out;
}

const lineNumber = l => l.t === 2 ? l.o : l.n;
const lineSide = l => l.t === 2 ? "old" : "new";

function makeLens(spec) {
  const keys = new Map(), files = new Set(), missing = [];
  let count = 0;
  for (const x of spec.lines || []) {
    let f = null;
    try { f = findFile(x.path); } catch (e) { missing.push(e.message); continue; }
    const from = parseInt(x.line, 10), to = Math.max(from, parseInt(x.to ?? x.line, 10) || from);
    const rows = f && from > 0 ? rowsAt(f, from, to, x.side) : [];
    if (!rows.length) { missing.push(`${x.path}:${x.line}`); continue; }
    if (!keys.has(f.i)) keys.set(f.i, new Map());
    const m = keys.get(f.i);
    // A note on a range shows once, under its last row.
    rows.forEach((l, k) => {
      const key = l.hi + ":" + l.li;
      if (!m.has(key)) count++;
      const note = k === rows.length - 1 && x.note ? String(x.note) : "";
      m.set(key, note || m.get(key) || "");
    });
  }
  for (const p of spec.files || []) {
    let f = null;
    try { f = findFile(p); } catch (e) { missing.push(e.message); continue; }
    if (f) files.add(f.i); else missing.push(String(p));
  }
  if (!keys.size && !files.size) {
    throw new Error(missing.length ? `none of those lines are in the diff: ${missing.slice(0, 5).join(", ")}` : "no lines or files given");
  }
  const card = spec.card == null ? null : +spec.card;
  return {lens: {name: String(spec.name || "Marked lines"), from: spec.from || null, only: !!spec.only, keys, files, count, card}, missing};
}

function lensFileCount() {
  return LENS ? new Set([...LENS.keys.keys(), ...LENS.files]).size : 0;
}

function lensWhat() {
  const parts = [];
  if (LENS.count) parts.push(plural(LENS.count, "line"));
  if (LENS.files.size) parts.push(plural(LENS.files.size, "whole file"));
  return `${parts.join(" and ")} in ${plural(lensFileCount(), "file")}`;
}

// The marks and a newer version each have a bar under the toolbar's row. One that comes or goes takes its height from
// what has scrolled past, so what the reader looks at stays put. Only at the very top it pushes the page down.
function showBar(bar, on, draw) {
  const toolbar = $("#toolbar"), held = mainEl.scrollTop > 0 && bar.hidden === on, before = held ? toolbar.offsetHeight : 0;
  bar.hidden = !on;
  if (on) draw();
  const grown = held ? toolbar.offsetHeight - before : 0;
  if (!grown) return;
  const jumped = fileJump && fileJump.y === mainEl.scrollTop;
  mainEl.scrollTop += grown;
  if (jumped) fileJump.y = mainEl.scrollTop;
}

function renderLensBar() {
  const bar = $("#lens-bar");
  renderSetCards();
  if (!LENS) { showBar(bar, false); return; }
  const from = {jev: "Jev", agent: "the agent"}[LENS.from] || LENS.from;
  const hidden = ORDER.length < lensFileCount() ? ` · ${fmt(lensFileCount() - ORDER.length)} hidden by filters` : "";
  // With other sets in the chat, the name picks between them. The toolbar has the way to the next mark.
  const sets = [...SETS.values()].reverse(), picked = String(LENS.card ?? "");
  const name = sets.length > 1 || (sets.length && LENS.card == null)
    ? `<lens-select id="lens-pick" aria-label="Marks" title="Show another set of marks from the chat">` +
      (LENS.card == null ? `<option value="">${esc(LENS.name)}</option>` : "") +
      sets.map(s => `<option value="${s.id}">${esc(s.name)}</option>`).join("") + `</lens-select>`
    : `<span class="lens-name" title="${esc(LENS.name)}">${esc(LENS.name)}</span>`;
  const html = DOT + name + `<span class="lens-what">${lensWhat()}${from ? " · from " + esc(from) : ""}${hidden}</span>` +
    `<label class="lens-only" title="Hide the files and fold the rows that aren't marked"><input type="checkbox" data-lens="only"${LENS.only ? " checked" : ""}> Only these</label>` +
    `<button class="link" data-lens="clear" title="Hide the marks; the chat keeps them (x)">Hide</button>`;
  if (html + picked === bar._html && !bar.hidden) return;
  bar._html = html + picked;
  showBar(bar, true, () => redraw(bar, html));
  if ($("#lens-pick")) $("#lens-pick").value = picked;
}

function setLens(lens) {
  const before = LENS;
  LENS = lens;
  rememberSet();
  // Folded, or with only the marked files shown, every file's rows depend on what's marked, and so they do when a set
  // comes again changed in place. Otherwise only the rows of the files that either set marks lines in change.
  refresh("filters", S.fold || before === lens || (before && before.only) || (lens && lens.only) ? true
    : new Set([...(before ? before.keys.keys() : []), ...(lens ? lens.keys.keys() : [])]),
    before === lens || !!(before?.only || lens?.only));
}

function setWhat(set) {
  return set.lines ? `${plural(set.lines, "line")} in ${plural(set.files, "file")}` : plural(set.files, "whole file");
}

function showSet(id, only) {
  const set = SETS.get(id);
  if (!set) return null;
  const {lens} = makeLens(Object.assign({}, set.spec, {from: set.from, card: set.id}, only === undefined ? {} : {only: !!only}));
  setLens(lens);
  if (lens.only) mainEl.scrollTo({top: 0});
  return set;
}

// A set by its card's id, or by its name or part of it, the newest first.
function findSet(key) {
  const sets = [...SETS.values()].reverse();
  if (key == null || key === "") throw new Error("say which set: its name or id");
  const k = String(key).toLowerCase();
  const set = SETS.get(+key) || sets.find(s => s.name.toLowerCase() === k) || sets.find(s => s.name.toLowerCase().includes(k));
  if (set) return set;
  throw new Error(sets.length ? `no set called "${key}"; the chat has ${sets.map(s => `"${s.name}"`).join(", ")}` : "the chat has no sets of marks yet");
}

// The chat's card for each set says whether it's the one showing.
function renderSetCards() {
  for (const el of $$(".set-card", $("#chat-log"))) {
    const on = !!LENS && LENS.card === +el.dataset.set;
    el.classList.toggle("on", on);
    const b = $("button", el);
    b.textContent = on ? "Hide" : "Show";
    b.title = on ? "Hide these marks" : "Mark these lines again";
  }
}

// Which set is showing, so a reload of a served page shows it again.
function rememberSet() {
  if (HOST && CHAT.session) store.set(KEY + ":set", LENS && LENS.card != null ? `${CHAT.session}:${LENS.card}` : "");
}

// ---------------------------------------------------------------------------------------------------------------
// Syntax colours: a small scanner per language family, carried across lines for comments and long strings

const words = s => new Set(s.split(/\s+/).filter(Boolean));
const KW = {
  kotlin: words(`as break class continue do else for fun if in interface is object package return super this throw
    try typealias typeof val var when while by catch constructor finally get import init set where actual abstract
    annotation companion const crossinline data enum expect external final infix inline inner internal lateinit
    noinline open operator out override private protected public reified sealed suspend tailrec vararg value`),
  swift: words(`associatedtype class deinit enum extension fileprivate func import init inout internal let open
    operator private precedencegroup protocol public rethrows static struct subscript typealias var break case catch
    continue default defer do else fallthrough for guard if in repeat return throw switch where while as is try await
    async throws some any self Self super convenience dynamic final indirect lazy mutating nonmutating optional
    override required unowned weak willSet didSet get set actor nonisolated isolated consuming borrowing package
    macro`),
  java: words(`abstract assert boolean break byte case catch char class const continue default do double else enum
    extends final finally float for goto if implements import instanceof int interface long native new package
    private protected public return short static strictfp super switch synchronized this throw throws transient try
    void volatile while var record yield sealed permits def trait in as`),
  js: words(`break case catch class const continue debugger default delete do else export extends finally for
    function if import in instanceof let new return super switch this throw try typeof var void while with yield
    async await of static get set as from type interface enum implements private protected public readonly declare
    namespace module abstract keyof infer satisfies`),
  go: words(`break case chan const continue default defer else fallthrough for func go goto if import interface map
    package range return select struct switch type var`),
  rust: words(`as async await break const continue crate dyn else enum extern fn for if impl in let loop match mod
    move mut pub ref return self Self static struct super trait type unsafe use where while`),
  c: words(`auto break case char const continue default do double else enum extern float for goto if inline int long
    register restrict return short signed sizeof static struct switch typedef union unsigned void volatile while
    class namespace template typename public private protected virtual override new delete this using try catch
    throw bool self super id instancetype nonatomic strong weak assign copy readonly readwrite string foreach in out
    ref is as base internal sealed async await get set var`),
  python: words(`and as assert async await break class continue def del elif else except finally for from global if
    import in is lambda nonlocal not or pass raise return try while with yield match case self cls`),
  ruby: words(`alias and begin break case class def do else elsif end ensure for if in module next not or redo rescue
    retry return self super then undef unless until when while yield require require_relative lane desc private`),
  shell: words(`if then else elif fi case esac for while until do done in function return local export readonly
    declare set unset shift exit break continue source alias eval exec trap`),
  sql: words(`select from where and or not insert into values update set delete create table index view drop alter
    add column primary key foreign references join left right inner outer on group by order having limit offset as
    distinct union all exists in is like between case when then else end begin commit rollback default unique if`),
  dart: words(`abstract as assert async await break case catch class const continue covariant default deferred do
    dynamic else enum export extends extension external factory final finally for get if implements import in
    interface is late library mixin new on operator part required rethrow return set static super switch sync this
    throw try typedef var void while with yield`),
  lua: words(`and break do else elseif end for function goto if in local not or repeat return then until while`),
  zig: words(`align and anytype asm break catch comptime const continue defer else enum errdefer error export extern fn
    for if inline noalias opaque or orelse packed pub return struct switch test threadlocal try union unreachable
    usingnamespace var volatile while`),
  solidity: words(`abstract address as assembly bool break bytes calldata catch constant constructor continue contract
    delete do else emit enum error event external fallback for function if immutable import indexed interface internal
    is library mapping memory modifier new override payable pragma private public pure receive require return returns
    revert storage string struct try type uint uint256 unchecked using view virtual while`),
  elixir: words(`after alias and case catch cond def defimpl defmacro defmacrop defmodule defp defprotocol defstruct do
    else end fn for if import in not or quote raise receive require rescue super throw try unless unquote use when with`),
  erlang: words(`after and andalso begin case catch end fun if not of or orelse receive try when`),
  haskell: words(`as case class data deriving do else family forall foreign hiding if import in infix infixl infixr
    instance let mdo module newtype of qualified then type where`),
  ocaml: words(`abstract and as assert async base begin class constraint default do done downto elif else end exception
    external finally for fun function functor if in include inherit inline interface internal lazy let match member
    method module mutable namespace new object of open or override private public rec return sig static struct then to
    try type use val virtual when while with yield`),
  julia: words(`abstract baremodule begin break catch const continue do else elseif end export finally for function global
    if import in isa let local macro module mutable primitive quote return struct try type using where while`),
  perl: words(`and die else elsif eval for foreach if last local my next no not or our package print require return sub
    undef unless until use wantarray while`),
  clojure: words(`case cond def defmacro defmethod defmulti defn defn- defprotocol defrecord do doseq fn for if if-let let
    loop ns recur require throw try when when-let`),
  powershell: words(`begin break catch class continue data do dynamicparam else elseif end enum exit filter finally for
    foreach from function if in param process return switch throw trap try until using while`),
};
const LIT = words("true false null nil None True False undefined NaN Infinity YES NO");
const C_LIKE = {line: "//", block: ["/*", "*/"], str: "\"'", types: true, ann: "@"};
// dot has the words that stay keywords after a dot. Any other is the name of a member there, such as in state.value or
// map.get(key), and with arrow after -> too. In a language with glue, a dot puts two strings together.
const JVM_DOT = words("class this super");
const LANGDEF = {
  kotlin: Object.assign({}, C_LIKE, {kw: KW.kotlin, triple: ['"""']}),
  swift: Object.assign({}, C_LIKE, {kw: KW.swift, dot: words("self init"), triple: ['"""'], str: '"', ann: "@#"}),
  java: Object.assign({}, C_LIKE, {kw: KW.java, dot: JVM_DOT, triple: ['"""']}),
  scala: Object.assign({}, C_LIKE, {kw: KW.java, dot: JVM_DOT, triple: ['"""']}),
  groovy: Object.assign({}, C_LIKE, {kw: KW.java, dot: JVM_DOT, triple: ['"""', "'''"]}),
  js: Object.assign({}, C_LIKE, {kw: KW.js, str: "\"'`", multi: "`", regex: true}),
  ts: Object.assign({}, C_LIKE, {kw: KW.js, str: "\"'`", multi: "`", regex: true}),
  go: Object.assign({}, C_LIKE, {kw: KW.go, str: "\"'`", multi: "`", raw: "`", ann: ""}),
  rust: Object.assign({}, C_LIKE, {kw: KW.rust, dot: words("await"), str: '"', ann: "#"}),
  c: Object.assign({}, C_LIKE, {kw: KW.c, arrow: true, ann: "#@"}),
  cpp: Object.assign({}, C_LIKE, {kw: KW.c, arrow: true, ann: "#@"}),
  objc: Object.assign({}, C_LIKE, {kw: KW.c, arrow: true, ann: "#@"}),
  csharp: Object.assign({}, C_LIKE, {kw: KW.c, ann: "#@", triple: ['"""']}),
  php: Object.assign({}, C_LIKE, {kw: KW.js, arrow: true, glue: true, ann: "$"}),
  dart: Object.assign({}, C_LIKE, {kw: KW.dart, triple: ['"""', "'''"]}),
  proto: Object.assign({}, C_LIKE, {kw: words("syntax package import option message enum service rpc returns repeated optional required oneof map reserved")}),
  css: {block: ["/*", "*/"], str: "\"'", keys: "css"},
  python: {kw: KW.python, line: "#", str: "\"'", triple: ['"""', "'''"], types: true, ann: "@"},
  ruby: {kw: KW.ruby, line: "#", str: "\"'", types: true, ann: ":"},
  shell: {kw: KW.shell, line: "#", str: "\"'`", vars: true},
  make: {kw: KW.shell, line: "#", str: "\"'", vars: true},
  dockerfile: {kw: words("FROM RUN CMD LABEL EXPOSE ENV ADD COPY ENTRYPOINT VOLUME USER WORKDIR ARG ONBUILD SHELL AS"), line: "#", str: "\"'", vars: true},
  cmake: {line: "#", str: '"', vars: true},
  lua: {kw: KW.lua, line: "--", str: "\"'"},
  zig: {kw: KW.zig, line: "//", str: "\"'", types: true, ann: "@"},
  solidity: Object.assign({}, C_LIKE, {kw: KW.solidity, ann: ""}),
  elixir: {kw: KW.elixir, line: "#", str: '"', triple: ['"""'], types: true, ann: "@"},
  erlang: {kw: KW.erlang, line: "%", str: '"', types: true},
  haskell: {kw: KW.haskell, line: "--", block: ["{-", "-}"], str: '"', types: true},
  ocaml: {kw: KW.ocaml, block: ["(*", "*)"], str: '"', types: true},
  fsharp: {kw: KW.ocaml, line: "//", block: ["(*", "*)"], str: '"', triple: ['"""'], types: true},
  julia: {kw: KW.julia, line: "#", block: ["#=", "=#"], str: '"', triple: ['"""'], types: true, ann: "@"},
  perl: {kw: KW.perl, arrow: true, glue: true, line: "#", str: "\"'", vars: true},
  clojure: {kw: KW.clojure, line: ";", str: '"'},
  powershell: {kw: KW.powershell, ci: true, line: "#", block: ["<#", "#>"], str: "\"'", vars: true},
  r: {line: "#", str: "\"'"},
  sql: {kw: KW.sql, ci: true, line: "--", block: ["/*", "*/"], str: "'\""},
  json: {line: "//", block: ["/*", "*/"], str: '"', keys: "json"},
  yaml: {line: "#", str: "\"'", keys: "yaml"},
  toml: {line: "#", str: "\"'", keys: "ini"},
  properties: {line: "#", str: "\"'", keys: "ini"},
  strings: {line: "//", block: ["/*", "*/"], str: '"', keys: "strings"},
  pbxproj: {line: "//", block: ["/*", "*/"], str: '"', keys: "ini"},
  xml: {markup: true},
  html: {markup: true},
  markdown: {md: true},
};

const NUM_RE = /0[xX][\da-fA-F_]+[uUlL]*|0[bB][01_]+[uUlL]*|\d[\d_]*(?:\.\d[\d_]*)?(?:[eE][+-]?\d+)?[fFdDlLuU]*/y;
const isIdStart = c => (c >= 65 && c <= 90) || (c >= 97 && c <= 122) || c === 95 || c > 127;
const isId = c => isIdStart(c) || (c >= 48 && c <= 57);

function closeQuote(text, i, q, raw) {
  for (let k = i; k < text.length; k++) {
    const c = text[k];
    if (c === "\\" && !raw) { k++; continue; }
    if (text.startsWith(q, k)) return k + q.length;
  }
  return -1;
}

// isMember says that the word at i is a member of what stands before it. Two dots or three make a range or a spread.
const isMember = (text, i, L) => text[i - 1] === "." ? !L.glue && text[i - 2] !== "." : !!L.arrow && text[i - 1] === ">" && text[i - 2] === "-";

function nextChar(text, i) {
  while (i < text.length && (text[i] === " " || text[i] === "\t")) i++;
  return text[i];
}

// A pattern between slashes, as long as it is on one line.
const REGEX_RE = /\/(?![*/>])(?:[^\\/[]|\\.|\[(?:[^\]\\]|\\.)*\])+\/[a-z]*/y;
const BEFORE_REGEX = /(?:^|[(,=:[!&|?{;+*%~^-]|=>|\b(?:return|typeof|case|in|of|do|else|void|delete|throw|new|await|yield))\s*$/;

function tokenize(text, L, st) {
  if (!L || text.length > 3000) return [];
  if (L.markup) return tokenizeMarkup(text, st);
  if (L.md) return tokenizeMarkdown(text, st);
  const out = [], n = text.length;
  let i = 0;
  if (st.blk) {
    const e = text.indexOf(L.block[1]);
    if (e < 0) return [[0, n, "c"]];
    out.push([0, e + L.block[1].length, "c"]);
    i = e + L.block[1].length;
    st.blk = false;
  } else if (st.str) {
    const e = closeQuote(text, 0, st.str, st.str.length === 3 || L.raw === st.str);
    if (e < 0) return [[0, n, "s"]];
    out.push([0, e, "s"]);
    i = e;
    st.str = null;
  }
  if (L.keys === "yaml" || L.keys === "ini") {
    const m = /^(\s*(?:-\s+)?)((?:"[^"]*"|'[^']*'|[\w.\-/$@\[\]]+))(?=\s*[:=])/.exec(text.slice(i));
    if (m && (L.keys === "ini" || /^\s*:/.test(text.slice(i + m[0].length)))) {
      out.push([i + m[1].length, i + m[0].length, "y"]);
      i += m[0].length;
    }
  }
  while (i < n) {
    const code = text.charCodeAt(i), c = text[i];
    if (code === 32 || code === 9) { i++; continue; }
    if (L.block && text.startsWith(L.block[0], i)) {
      const e = text.indexOf(L.block[1], i + L.block[0].length);
      if (e < 0) { out.push([i, n, "c"]); st.blk = true; return out; }
      out.push([i, e + L.block[1].length, "c"]);
      i = e + L.block[1].length;
      continue;
    }
    if (L.line && text.startsWith(L.line, i) && (L.line !== "#" || i === 0 || /\s/.test(text[i - 1]))) {
      out.push([i, n, "c"]);
      return out;
    }
    if (L.regex && c === "/") {
      REGEX_RE.lastIndex = i;
      const m = REGEX_RE.exec(text);
      if (m && BEFORE_REGEX.test(text.slice(0, i))) { out.push([i, i + m[0].length, "s"]); i += m[0].length; continue; }
    }
    if (L.triple) {
      const q = L.triple.find(t => text.startsWith(t, i));
      if (q) {
        const e = closeQuote(text, i + 3, q, true);
        if (e < 0) { out.push([i, n, "s"]); st.str = q; return out; }
        out.push([i, e, "s"]);
        i = e;
        continue;
      }
    }
    if (L.str && L.str.includes(c)) {
      const e = closeQuote(text, i + 1, c, L.raw === c);
      if (e < 0) {
        if (L.multi && L.multi.includes(c)) { out.push([i, n, "s"]); st.str = c; return out; }
        if (c === "'") { i++; continue; }
        out.push([i, n, "s"]);
        return out;
      }
      let cls = "s";
      if (L.keys === "json" && nextChar(text, e) === ":") cls = "y";
      else if (L.keys === "strings" && nextChar(text, e) === "=") cls = "y";
      out.push([i, e, cls]);
      i = e;
      continue;
    }
    if (L.ann && L.ann.includes(c) && i + 1 < n && isIdStart(text.charCodeAt(i + 1))) {
      let e = i + 1;
      while (e < n && (isId(text.charCodeAt(e)) || text[e] === ".")) e++;
      out.push([i, e, "a"]);
      i = e;
      continue;
    }
    if (L.vars && c === "$") {
      const m = /^\$(\{[^}]*\}|\w+|[@#?$!*0-9-])/.exec(text.slice(i));
      if (m) { out.push([i, i + m[0].length, "y"]); i += m[0].length; continue; }
    }
    if (code >= 48 && code <= 57 && (i === 0 || !isId(text.charCodeAt(i - 1)))) {
      NUM_RE.lastIndex = i;
      const m = NUM_RE.exec(text);
      if (m) { out.push([i, i + m[0].length, "n"]); i += m[0].length; continue; }
    }
    if (isIdStart(code)) {
      let e = i + 1;
      while (e < n && isId(text.charCodeAt(e))) e++;
      const w = text.slice(i, e);
      let cls = null;
      if (L.keys === "css") {
        if (nextChar(text, e) === ":" && !/^\s*[{]/.test(text.slice(e))) cls = "y";
      } else if (LIT.has(w)) cls = "n";
      else if (L.kw && L.kw.has(L.ci ? w.toLowerCase() : w) && (!isMember(text, i, L) || L.dot && L.dot.has(w))) cls = "k";
      else if (L.types && code >= 65 && code <= 90 && w.length > 1) cls = "t";
      else if (nextChar(text, e) === "(") cls = "f";
      if (cls) out.push([i, e, cls]);
      i = e;
      continue;
    }
    i++;
  }
  return out;
}

function tokenizeMarkup(text, st) {
  const out = [];
  let i = 0;
  if (st.blk) {
    const e = text.indexOf("-->");
    if (e < 0) return [[0, text.length, "c"]];
    out.push([0, e + 3, "c"]);
    i = e + 3;
    st.blk = false;
  }
  const re = /<!--|"[^"]*"|'[^']*'|<\/?[\w:.-]+|\/?>|[\w:.-]+(?==)|&[#\w]+;/g;
  re.lastIndex = i;
  let m;
  while ((m = re.exec(text))) {
    const t = m[0];
    if (t === "<!--") {
      const e = text.indexOf("-->", m.index + 4);
      if (e < 0) { out.push([m.index, text.length, "c"]); st.blk = true; return out; }
      out.push([m.index, e + 3, "c"]);
      re.lastIndex = e + 3;
    } else if (t[0] === '"' || t[0] === "'") out.push([m.index, m.index + t.length, "s"]);
    else if (t[0] === "<") out.push([m.index, m.index + t.length, "k"]);
    else if (t[0] === "/" || t[0] === ">") continue;
    else if (t[0] === "&") out.push([m.index, m.index + t.length, "n"]);
    else out.push([m.index, m.index + t.length, "y"]);
  }
  return out;
}

function tokenizeMarkdown(text, st) {
  if (st.fence) {
    if (/^\s*(```|~~~)/.test(text)) st.fence = false;
    return [[0, text.length, "s"]];
  }
  if (/^\s*(```|~~~)/.test(text)) { st.fence = true; return [[0, text.length, "s"]]; }
  if (/^#{1,6}\s/.test(text)) return [[0, text.length, "k"]];
  const out = [];
  const m = /^(\s*)([-*+]|\d+[.)])\s/.exec(text);
  if (m) out.push([m[1].length, m[1].length + m[2].length, "k"]);
  const re = /`[^`]+`|\]\([^)]*\)|\*\*[^*]+\*\*/g;
  let x;
  while ((x = re.exec(text))) {
    const cls = x[0][0] === "`" ? "s" : x[0][0] === "]" ? "y" : "t";
    out.push([x.index + (cls === "y" ? 1 : 0), x.index + x[0].length, cls]);
  }
  return out;
}

// The lines of the new file that begin inside a comment, a string or a fence from further up, with that state. A file
// that ends inside one was misread somewhere, so then none of its lines is known to.
function openLines(f, L) {
  if (f._open) return f._open;
  const open = f._open = new Map(), st = {};
  const starts = L.markup ? ["<!--"] : L.md ? ["```", "~~~"] : [...(L.block ? [L.block[0]] : []), ...(L.triple || []), ...(L.multi || "")];
  if (f.content == null || !starts.some(s => f.content.includes(s))) return open;
  contentLines(f).forEach((line, i) => {
    const inside = st.blk || st.str || st.fence;
    if (inside) open.set(i + 1, {...st});
    if (inside || starts.some(s => line.includes(s))) tokenize(line, L, st);
  });
  if (st.blk || st.str) open.clear();
  return open;
}

function tokenizeFile(f) {
  if (f._tok) return;
  f._tok = true;
  const L = LANGDEF[f.lang];
  if (!L) return;
  const open = openLines(f, L);
  // A change can begin a comment or a string on one side only, and then a line that both sides have is read for each.
  const same = () => !so.blk === !sn.blk && (so.str || "") === (sn.str || "") && !so.fence === !sn.fence;
  let so = {}, sn = {}, next = 1;
  for (const h of f.hunks) {
    const first = h.nl > 0 ? h.ns : h.ns + 1;
    if (!open.size || same()) so = {...open.get(first)};
    else for (; next < first; next++) tokenize(contentLines(f)[next - 1] ?? "", L, so);
    sn = {...open.get(first)};
    for (const l of h.lines) {
      if (l.t === 2) l.tk = tokenize(l.x, L, so);
      else if (l.t === 1) l.tk = tokenize(l.x, L, sn);
      else if (same()) { l.tk = tokenize(l.x, L, sn); so = {...sn}; }
      else { l.tk = tokenize(l.x, L, sn); tokenize(l.x, L, so); }
    }
    next = first + h.nl;
  }
}

// Backend ranges count code points; JavaScript strings count UTF-16 units.
function toUnits(text, ranges) {
  if (!ranges || !/[\uD800-\uDBFF]/.test(text)) return ranges;
  const map = [];
  let u = 0;
  for (const ch of text) { map.push(u); u += ch.length; }
  map.push(u);
  return ranges.map(([s, e]) => [map[s] ?? u, map[e] ?? u]);
}

function codeText(text, offset, trailing) {
  if (!S.showWhitespace) return esc(text);
  return text.split("").map((c, i) => c === " " || c === "\t"
    ? `<span class="ws ws-${c === " " ? "space" : "tab"}${trailing >= 0 && i + offset >= trailing ? " ws-trail" : ""}">${c}</span>` : esc(c)).join("");
}

function paint(text, toks, overlays) {
  const trailing = text.search(/[ \t]+$/);
  if (!overlays.length) {
    let out = "", p = 0;
    for (const [s, e, c] of toks) {
      if (s < p) continue;
      if (s > p) out += codeText(text.slice(p, s), p, trailing);
      out += `<span class="sy-${c}">${codeText(text.slice(s, e), s, trailing)}</span>`;
      p = e;
    }
    return out + codeText(text.slice(p), p, trailing);
  }
  const cuts = new Set([0, text.length]);
  for (const t of toks) { cuts.add(t[0]); cuts.add(t[1]); }
  for (const o of overlays) { cuts.add(clamp(o[0], 0, text.length)); cuts.add(clamp(o[1], 0, text.length)); }
  const pts = [...cuts].sort((a, b) => a - b);
  // One box for a mark, round the syntax colours in it: a box for each would show seams within a mark.
  let out = "", ti = 0, open = "";
  for (let k = 0; k + 1 < pts.length; k++) {
    const s = pts[k], e = pts[k + 1];
    if (s >= e) continue;
    while (ti < toks.length && toks[ti][1] <= s) ti++;
    const on = overlays.filter(o => o[0] <= s && o[1] >= e), id = on.map(o => overlays.indexOf(o)).join();
    if (id !== open) {
      if (open) out += "</span>";
      if (id) out += `<span class="${on.map(o => o[2]).join(" ")}">`;
      open = id;
    }
    const t = codeText(text.slice(s, e), s, trailing);
    out += ti < toks.length && toks[ti][0] <= s ? `<span class="sy-${toks[ti][2]}">${t}</span>` : t;
  }
  return open ? out + "</span>" : out;
}

// Where something else changed too, in a line or in the one it stands against, its indentation isn't what to look at.
const indentOf = text => text.length - text.trimStart().length;
const beyondIndent = l => !!l?.wd?.some(r => r[1] > indentOf(l.x));
function counterpart(f, l) {
  const {move, pair} = l.detail;
  return move ? BY_PATH.get(move.path)?.hunks[move.hunk]?.lines[move.row] : pair == null ? null : f.hunks[l.hi].lines[pair];
}

function lineCode(f, l) {
  const text = l.x;
  const overlays = [];
  if (l.wd) {
    const from = !S.showWhitespace && (beyondIndent(l) || beyondIndent(counterpart(f, l))) ? indentOf(text) : 0;
    for (const [s, e] of toUnits(text, l.wd)) if (e > from) overlays.push([Math.max(s, from), e, "wd"]);
  }
  // On a blank line the spaces are what changed, and nothing else would show it.
  else if (l.t && text && !text.trim()) overlays.push([0, text.length, "wd"]);
  const hits = HITS.get(f.i);
  if (hits) {
    const r = hits.get(l.hi + ":" + l.li);
    if (r) {
      const cur = HCUR >= 0 ? HITLIST[HCUR] : null;
      r.forEach((x, k) => {
        const isCur = cur && cur.f === f && cur.hi === l.hi && cur.li === l.li && cur.k === k;
        overlays.push([x[0], x[1], isCur ? "hit cur-hit" : "hit"]);
      });
    }
  }
  let html = paint(text, l.tk || [], overlays);
  if (l.detail.noNewline) html += '<span class="eof-marker">No final newline</span>';
  const move = l.detail.move;
  if (move) html += `<button class="move-link${move.edited ? " edited" : ""}" data-move="${l.hi}:${l.li}" title="Jump to the other location">${move.edited ? "Moved with edits" : "Moved"} ${l.t === 1 ? "from" : "to"} ${move.path === f.path || move.path === f.old ? `line ${move.line}` : `${esc(move.path)}:${move.line}`}</button>`;
  return html;
}

// ---------------------------------------------------------------------------------------------------------------
// Rendering a file's diff

const EXP = new Map();       // file index -> {gap: [lines shown below the previous hunk, lines shown above the next]}
const FOLDOPEN = new Map();  // file index -> Set of fold keys the reader opened
const FOLDS = new Map();     // file index -> folds in the last render, to find hidden lines
let DIMSET = null;           // commits picked in the filters; lines from other commits fade
let EDITING = null;          // {fi, nk} while a note is being written

function contentLines(f) {
  if (f.content == null) return null;
  if (!f._lines) {
    const a = f.content.split("\n");
    if (a.length && a[a.length - 1] === "") a.pop();
    f._lines = a;
  }
  return f._lines;
}

function gaps(f) {
  if (f._gaps) return f._gaps;
  const lines = contentLines(f);
  const out = [];
  let nextNew = 1, nextOld = 1;
  for (const h of f.hunks) {
    const firstNew = h.nl > 0 ? h.ns : h.ns + 1;
    const firstOld = h.ol > 0 ? h.os : h.os + 1;
    out.push({from: nextNew, to: firstNew - 1, delta: firstOld - firstNew});
    nextNew = h.nl > 0 ? h.ns + h.nl : h.ns + 1;
    nextOld = h.ol > 0 ? h.os + h.ol : h.os + 1;
  }
  out.push({from: nextNew, to: lines ? lines.length : 0, delta: nextOld - nextNew, tail: true});
  f._gaps = out;
  return out;
}

const noteKey = l => l.t === 2 ? "o" + l.o : "n" + l.n;
const noteOf = (f, nk) => (NOTES[f.path] || {})[nk];

// A short text, with its `code` as code.
const ticked = text => esc(text).replace(/`([^`\n]+)`/g, "<code>$1</code>");

function lensNoteHTML(f, l) {
  const note = l && lensNote(f, l);
  return note ? `<div class="lnote">${DOT}${ticked(note)}</div>` : "";
}

function noteHTML(f, nk) {
  const note = noteOf(f, nk);
  if (EDITING && EDITING.fi === f.i && EDITING.nk === nk && !EDITING.thread) return composerHTML(f, nk, note);
  if (!note) return "";
  const said = (note.by ? ` · by ${esc(note.by)}` : "") + (lineChanged(f, nk, note) ? " · its line changed since" : "");
  return `<div class="note" data-nk="${nk}"><div class="meta"><span>Note on ${noteWhere(nk, note)}${said}</span>` +
    `<button class="link" data-note="edit">Edit</button><button class="link" data-note="delete">Delete</button></div>` +
    `${ticked(note.text)}</div>`;
}

// Keep annotations outside .cd, so selecting code and looking up the
// identifier at the caret always operate on the original source.
let evidenceFiles = new Set();
function setFirmwareEvidence(data, build, execution, coverageLabel) {
  const previous = evidenceFiles;
  for (const f of previous) {
    delete f._evidence;
    delete f._execution;
  }
  evidenceFiles = new Set();
  for (const category of ["Tests", "Issues", "Symbols"]) {
    for (const x of data?.[category] || []) {
      const f = BY_PATH.get(x.Path);
      if (!f || !x.Line) continue;
      evidenceFiles.add(f);
      const lines = f._evidence ||= new Map();
      if (!lines.has(x.Line)) lines.set(x.Line, {build, Tests:[], Issues:[], Symbols:[]});
      lines.get(x.Line)[category].push(x);
    }
  }
  for (const [path, file] of Object.entries(execution?.Files || {})) {
    const f = BY_PATH.get(path);
    if (!f) continue;
    evidenceFiles.add(f);
    f._execution = { ...file, label: coverageLabel };
  }
  const dirty = new Set([...previous, ...evidenceFiles].map(f => f.i));
  if (dirty.size) rerenderBodies(dirty);
}

function functionHit(f, fn) {
  const functions = f._execution?.Functions;
  if (!functions || !Object.hasOwn(functions, fn.name)) return;
  const entry = functions[fn.name];
  if (entry.Line >= (fn.start || fn.line) && entry.Line <= fn.line) return entry.Hit;
}

function coverageAttribute(f, l) {
  if (l.t !== 1 || !f._execution) return "";
  const hit = f._execution.Lines[l.n];
  const branches = f._execution.Branches?.[l.n];
  if (hit == null && !branches) return "";
  const parts = [f._execution.label];
  if (hit != null) parts.push(hit ? "Line executed" : "Line not executed");
  if (branches) parts.push(`${branches.Hit} of ${branches.Total} branches taken`);
  const partial = branches && branches.Hit < branches.Total;
  const state = hit === false ? "miss" : partial ? "partial" : "hit";
  return ` data-lcov="${state}" title="${esc(parts.join(" · "))}"`;
}

function cLineEvidence(f, l) {
  if (!l || l.t === 2 || (!f.c?.functions && !f._evidence)) return "";
  if (f._functionSource !== f.c?.functions) {
    f._functionSource = f.c?.functions;
    f._functions = new Map();
    for (const fn of f._functionSource || []) {
      if (!f._functions.has(fn.line)) f._functions.set(fn.line, []);
      f._functions.get(fn.line).push(fn);
    }
  }
  const data = f._evidence?.get(l.n);
  const items = [];
  for (const fn of f._functions?.get(l.n) || []) {
    const tests = data?.Tests.filter(t => t.Function === fn.name) || [];
    const size = data?.Symbols.filter(x => x.Name === fn.name) || [];
    const hit = functionHit(f, fn);
    if (!fn.new && !tests.length && !size.length && (hit == null || l.t !== 1)) continue;
    const label = fn.new ? (fn.local ? "New static function" : "New function in file") : "Function";
    const tags = [label, fn.name];
    if (size.length === 1) tags.push(fmt(size[0].Bytes) + " B");
    if (tests.length) {
      for (const result of ["failed","uncovered","passed","covered","skipped"]) {
        const n = tests.filter(t => t.Result === result).length;
        if (n) tags.push(n + " " + result);
      }
    } else if (fn.new && hit == null) tags.push("No test data");
    if (hit != null) tags.push((hit ? "Executed" : "Not executed") + " · " + f._execution.label);
    const bad = hit === false || tests.some(t => t.Result === "failed" || t.Result === "uncovered");
    const content = `<strong class="${bad ? "fw-bad" : ""}">${esc(tags.join(" · "))}</strong>`;
    items.push(tests.length ? `<details><summary>${content}</summary>${tests.map(t => `<div>${esc(t.Name)} · ${esc(t.Result)}</div>`).join("")}</details>` : content);
  }
  for (const x of data?.Issues || []) {
    items.push(`<div><strong class="fw-bad">${esc(x.Tool || x.ID)}</strong> · ${esc(x.Text)}</div>`);
  }
  if (!items.length) return "";
  return `<aside class="fw-inline" aria-label="C review, line ${l.n}">${items.join("")}${data ? `<span>${esc(data.build)}</span>` : ""}</aside>`;
}

function rowUnified(f, l, blocks) {
  const nk = noteKey(l);
  const keys = THREADS.size ? rowKeys(l) : null, talk = keys && threadsAt(f, keys).length > 0;
  const hasNote = noteOf(f, nk) ? " has-note" : talk ? " has-thread" : "";
  const b = l.t ? bucket(l.s) : 0;
  const kind = l.t === 1 ? "a" : l.t === 2 ? "d" : "c";
  const dim = DIMSET && l.t === 1 && l.c != null && !DIMSET.has(l.c) ? " dim" : "";
  const mark = (inLens(f, l) ? " lens" : "") + (EDITING && EDITING.range && inPick(f, l) ? " pick" : "");
  const k = l.hi + ":" + l.li;
  const row = `<div class="r ${kind}${dim}${mark}" data-k="${k}">` +
    `<span class="ln o${hasNote}" data-nk="${nk}">${l.t === 1 ? "" : l.o}</span>` +
    `<span class="ln n${hasNote}" data-nk="${nk}"${coverageAttribute(f, l)}>${l.t === 2 ? "" : l.n}</span>` +
    `<span class="sc i${b}" data-k="${k}">${l.t && l.s != null ? l.s : ""}</span>` +
    `<span class="im i${b}" data-k="${k}"></span>` +
    `<span class="sg">${l.t === 1 ? "+" : l.t === 2 ? "−" : ""}</span>` +
    `<span class="cd i${b}">${lineCode(f, l)}</span></div>`;
  const extra = cLineEvidence(f, l) + lensNoteHTML(f, l) + noteHTML(f, nk) +
    (talk ? threadsHTML(f, keys) : "");
  if (blocks) return blocks.add(l, row, extra);
  return row + extra;
}

function halfSplit(f, l, side) {
  if (!l) return `<span class="ln e"></span><span class="sc e"></span><span class="im e"></span><span class="cd e"></span>`;
  const nk = noteKey(l);
  const hasNote = noteOf(f, nk) ? " has-note" : THREADS.size && threadsAt(f, rowKeys(l)).length ? " has-thread" : "";
  const b = l.t ? bucket(l.s) : 0;
  const kind = l.t === 1 ? " a" : l.t === 2 ? " d" : "";
  const dim = DIMSET && l.t === 1 && l.c != null && !DIMSET.has(l.c) ? " dim" : "";
  const mark = (inLens(f, l) ? " lens" : "") + (EDITING && EDITING.range && inPick(f, l) ? " pick" : "");
  const k = l.hi + ":" + l.li;
  const num = side === "o" ? l.o : l.n;
  return `<span class="ln${kind}${hasNote}${mark}" data-nk="${nk}"${side === "n" ? coverageAttribute(f, l) : ""}>${num}</span>` +
    `<span class="sc${kind} i${b}" data-k="${k}">${l.t && l.s != null ? l.s : ""}</span>` +
    `<span class="im${kind} i${b}" data-k="${k}"></span>` +
    `<span class="cd${kind}${dim} i${b}${mark}">${lineCode(f, l)}</span>`;
}

function rowSplit(f, left, right) {
  const k = (left || right).hi + ":" + (left || right).li;
  let html = `<div class="r2" data-k="${k}">${halfSplit(f, left, "o")}${halfSplit(f, right, "n")}</div>`;
  html += cLineEvidence(f, right);
  html += lensNoteHTML(f, left) + (right !== left ? lensNoteHTML(f, right) : "");
  const keys = new Set();
  if (left) keys.add(noteKey(left));
  if (right) keys.add(noteKey(right));
  for (const nk of keys) html += noteHTML(f, nk);
  if (THREADS.size) html += threadsHTML(f, [...new Set([...rowKeys(left), ...rowKeys(right)])]);
  return html;
}

function splitPairs(lines, aligned) {
  const rows = [];
  let i = 0;
  while (i < lines.length) {
    const l = lines[i];
    if (!l.t) { rows.push([l, l]); i++; continue; }
    const dels = [], adds = [];
    while (i < lines.length && lines[i].t === 2) dels.push(lines[i++]);
    while (i < lines.length && lines[i].t === 1) adds.push(lines[i++]);
    if (!aligned) {
      for (let k = 0; k < Math.max(dels.length, adds.length); k++) rows.push([dels[k] || null, adds[k] || null]);
      continue;
    }
    let a = 0, b = 0;
    while (a < dels.length || b < adds.length) {
      const old = dels[a], current = adds[b];
      if (old && current && old.detail.pair === current.li) { rows.push([old, current]); a++; b++; }
      else if (!old || current && old.detail.pair != null && old.detail.pair > current.li) { rows.push([null, current]); b++; }
      else { rows.push([old, null]); a++; }
    }
  }
  return rows;
}

function expandedRow(f, n, o, split) {
  const lines = contentLines(f);
  const text = (lines[n - 1] ?? "").replace(/\r$/, "");
  if (!f._xtok) f._xtok = new Map();
  let tk = f._xtok.get(n);
  if (!tk) {
    const L = LANGDEF[f.lang];
    tk = L ? tokenize(text, L, {...openLines(f, L).get(n)}) : [];
    f._xtok.set(n, tk);
  }
  const code = paint(text, tk, []);
  const nk = "n" + n;
  const keys = THREADS.size ? [nk, "o" + o] : null, talk = keys && threadsAt(f, keys).length > 0;
  const hasNote = noteOf(f, nk) ? " has-note" : talk ? " has-thread" : "";
  const row = split
    ? `<div class="r2 x"><span class="ln${hasNote}" data-nk="${nk}">${o}</span><span class="sc"></span><span class="im"></span><span class="cd">${code}</span>` +
      `<span class="ln${hasNote}" data-nk="${nk}">${n}</span><span class="sc"></span><span class="im"></span><span class="cd">${code}</span></div>`
    : `<div class="r c x"><span class="ln o${hasNote}" data-nk="${nk}">${o}</span><span class="ln n${hasNote}" data-nk="${nk}">${n}</span>` +
      `<span class="sc"></span><span class="im"></span><span class="sg"></span><span class="cd">${code}</span></div>`;
  return row + noteHTML(f, nk) + (talk ? threadsHTML(f, keys) : "");
}

// data-to is the way the lines open, which the button's icon shows.
function gapButtons(g, remaining, tail, cut) {
  const b = (dir, to, title) => `<button data-x="${g}:${dir}" data-to="${to}" title="${title}" aria-label="${title}"></button>`;
  if (remaining <= 20) return b("all", tail ? "down" : "both", `Show ${plural(remaining, "more line")}`);
  let html = "";
  if (g > 0 && !cut) html += b("down", "down", "Show 20 lines below the previous change");
  if (!tail) html += b("up", "up", "Show 20 lines above this change");
  return html + b("all", "both", `Show all ${fmt(remaining)} lines`);
}

// What Git names a hunk by is the nearest line above it that starts at the margin. An import or the line that names the
// package says nothing about where it is.
function hunkPlace(f, h) {
  const place = h.sec || "";
  return /^(package|namespace)\s+[\w.\\]+\s*[;{]?$/.test(place) || importStep(importsOf(f) || (() => false), place)[0] ? "" : place;
}
const hunkHead = (f, h, buttons) => `<div class="hh"><span class="xb">${buttons}</span>` +
  `<span class="ht">@@ -${h.os},${h.ol} +${h.ns},${h.nl} @@ <b>${esc(hunkPlace(f, h))}</b></span></div>`;

// `cut`: the change above is left out, so lines opened here only grow upwards from this one.
function gapHTML(f, g, gap, state, split, hunk, cut = false) {
  const size = Math.max(0, gap.to - gap.from + 1);
  if (cut) state = [0, state[0] + state[1]];
  const top = Math.min(state[0], size);
  const bottom = Math.min(state[1], size - top);
  const remaining = size - top - bottom;
  let html = "";
  for (let n = gap.from; n < gap.from + top; n++) html += expandedRow(f, n, n + gap.delta, split);
  if (hunk && (remaining > 0 || !size)) {
    html += hunkHead(f, hunk, remaining > 0 ? gapButtons(g, remaining, false, cut) : "");
  } else if (!hunk && remaining > 0) {
    html += `<div class="hh tail"><span class="xb">${gapButtons(g, remaining, true)}</span>` +
      `<span class="ht">${plural(remaining, "more line")} to the end of the file</span></div>`;
  }
  for (let n = gap.to - bottom + 1; n <= gap.to; n++) html += expandedRow(f, n, n + gap.delta, split);
  return html;
}

// Imports: the lines that bring in other code. "Hide imports" folds each run of them into one row, and leaves out
// hunks that change nothing else.

// What starts an import in each language: true when it ends on the same line, or else what ends it, as for Go's
// import ( … ), a JS or Python import whose names wrap, or a Rust use with braces. That is the pattern of the line
// that ends it, or a function of each next line that gives what still ends it, or null once it has ended.
function jvmImport(t) {
  return /^import\s+(static\s+)?[\w.`*]/.test(t) && (/\{[^}]*$/.test(t) ? /\}/ : true);
}
function jsImport(t) {
  if (/^import\s*(type\s+)?['"]/.test(t)) return true;
  if (/^(import|export)\b(?!\s*[(.])/.test(t) && /\bfrom\s*['"]/.test(t)) return true;
  if (/^import\s+[\w$]+\s*=\s*require\(/.test(t) || /^(const|let|var)\s+[\w${}\s,:]+=\s*require\(/.test(t)) return true;
  return /^import\s+(type\s+)?([\w$]+\s*,\s*)?\{[^}]*$/.test(t) ? /\}/ : false;
}
function cImport(t) {
  return /^#\s*(include|import)\b/.test(t) || /^@import\s+[\w.]+\s*;/.test(t) || /^(export\s+)?import\s+[\w.:<"]/.test(t);
}
const untilSemicolon = t => t.includes(";") || /;/;
const untilBrace = t => /\{[^}]*$/.test(t) ? /\}/ : true;
const untilParen = t => /\([^)]*$/.test(t) ? /\)/ : true;
// A Lisp form ends where its parentheses balance: `depth` is how many it has left open.
const parens = t => (t.match(/\(/g) || []).length - (t.match(/\)/g) || []).length;
const balanced = depth => t => depth + parens(t) > 0 ? balanced(depth + parens(t)) : null;
function lispImport(t) {
  return /^\(:?(require|use|import|load)\b/.test(t) && (parens(t) > 0 ? balanced(parens(t)) : true);
}
const IMPORTS = {
  kotlin: jvmImport, java: jvmImport, scala: jvmImport, groovy: jvmImport, gradle: jvmImport,
  swift: t => /^(@\w+(\([^)]*\))?\s+)*import\s+((typealias|struct|class|enum|protocol|let|var|func)\s+)?[\w.]+\s*(\/\/.*)?$/.test(t),
  js: jsImport, ts: jsImport, html: jsImport,
  go: t => /^import\s*\($/.test(t) ? /^\)/ : /^import\s+([\w.]+\s+)?"/.test(t),
  python: t => /^(c?import\s+[\w.]|from\s+[\w.]+\s+c?import\s)/.test(t) &&
    (/\([^)]*$/.test(t) ? /\)/ : /\\$/.test(t) ? /(^|[^\\])$/ : true),
  rust: t => /^(pub(\([\w:\s]+\))?\s+)?use\s+[\w:{*]/.test(t) ? untilSemicolon(t) : /^extern\s+crate\s+\w+/.test(t),
  c: cImport, cpp: cImport, objc: cImport,
  csharp: t => /^(global\s+)?using\s+(static\s+)?[\w.]+(\s*=\s*[\w.<>, ]+)?\s*;/.test(t),
  php: t => /^use\s+(function\s+|const\s+)?\\?[A-Za-z_][\w\\]*/.test(t) ? (/\{[^}]*$/.test(t) ? /\}/ : true)
    : /^(require|include)(_once)?[\s(]/.test(t),
  dart: t => /^(import|export|part)\s+['"]/.test(t) ? untilSemicolon(t) : /^part\s+of\s/.test(t),
  proto: t => /^import\s+(public\s+|weak\s+)?"/.test(t),
  css: t => /^@(import|use|forward)\s/.test(t),
  ruby: t => /^require(_relative)?[\s(]/.test(t),
  lua: t => /^(local\s+[\w,\s]+=\s*)?require\s*[(\s'"]/.test(t),
  r: t => /^(library|require|requireNamespace|source)\(/.test(t),
  shell: t => /^(source|\.)\s+(["'$~./]|[\w.-]+\/|[\w.-]+\.(sh|bash|zsh|env)\b)/.test(t),  // a path, not SQL's `source AS (`
  make: t => /^-?s?include\s/.test(t),
  cmake: t => /^include\s*\(/i.test(t),
  elixir: t => /^(import|alias|require|use)\s+[A-Z:]/.test(t) && untilBrace(t),
  erlang: t => /^-(include|include_lib|import)\s*\(/.test(t) && (t.includes(").") || /\)\./),
  haskell: t => /^import\s+(qualified\s+|safe\s+)*[A-Z]/.test(t) && untilParen(t),
  lisp: lispImport,
  ocaml: t => /^open!?\s+[A-Z]/.test(t),
  fsharp: t => /^open\s+[A-Z]/.test(t) || /^#(r|load)\s+"/.test(t),
  perl: t => (/^(use|no|require)\s+[A-Za-z]/.test(t) && untilSemicolon(t)) || /^:-\s*(use_module|ensure_loaded)\(/.test(t),  // and Prolog
  julia: t => /^(using|import)\s+[\w.:]/.test(t) && (/,$/.test(t) ? /(^|[^,])$/ : true),
  zig: t => /^(pub\s+)?const\s+\w+\s*=\s*@import\(/.test(t),
  solidity: t => /^import\s/.test(t) && untilBrace(t),
  powershell: t => /^(import-module|using\s+(module|namespace|assembly))\b/i.test(t) || /^\.\s+['"$\w./\\]/.test(t),
  graphql: t => /^#import\s+["']/.test(t),
  latex: t => /^\\(usepackage|RequirePackage)\b/.test(t),
  vim: t => /^(source|runtime!?|packadd!?)\s/.test(t),
  starlark: t => /^load\(/.test(t) && untilParen(t),
  nim: t => /^(import|include|from\s+\S+\s+import)\s/.test(t) && (/\[[^\]]*$/.test(t) ? /\]/ : true),
  crystal: t => /^require\s+"/.test(t),
  gleam: t => /^import\s+[\w/]/.test(t) && untilBrace(t),
  d: t => /^((public|static|private)\s+)*import\s+[\w.]/.test(t) && untilSemicolon(t),
  haxe: t => /^(import|using)\s+[\w.]/.test(t),
  odin: t => /^import\s+(\w+\s+)?"/.test(t),
  cue: t => /^import\s*\($/.test(t) ? /^\)/ : /^import\s+(\w+\s+)?"/.test(t),
  jsonnet: t => /^local\s+\w+\s*=\s*import(str|bin)?\s+['"]/.test(t),
  bicep: t => /^import\s/.test(t),
  thrift: t => /^(include|cpp_include)\s+["']/.test(t),
  capnp: t => /^using\s+(\w+\s*=\s*)?import\s+"/.test(t),
  fortran: t => /^(use\b|include\s+['"])/i.test(t) && (/&$/.test(t) ? /(^|[^&])$/ : true),
  ada: t => /^((limited|private)\s+)*with\s+[\w.]/i.test(t) || /^use\s+(all\s+)?(type\s+)?[\w.]+\s*[;,]/i.test(t),
  pas: t => /^uses\b/i.test(t) && untilSemicolon(t),
  vb: t => /^imports\s+[\w.]/i.test(t),
  tcl: t => /^(package\s+require|source)\s/.test(t),
};
// Files the page has no language for, by extension or name, and the language whose imports they have.
const IMPORT_LANGS = {
  ex: "elixir", exs: "elixir", erl: "erlang", hrl: "erlang",
  hs: "haskell", lhs: "haskell", elm: "haskell", purs: "haskell", idr: "haskell",
  clj: "lisp", cljs: "lisp", cljc: "lisp", rkt: "lisp", scm: "lisp", ss: "lisp", sld: "lisp", lisp: "lisp", cl: "lisp",
  el: "lisp", fnl: "lisp", janet: "lisp",
  ml: "ocaml", mli: "ocaml", re: "ocaml", res: "ocaml", resi: "ocaml", fs: "fsharp", fsi: "fsharp", fsx: "fsharp",
  pl: "perl", pm: "perl", jl: "julia", zig: "zig", sol: "solidity", ps1: "powershell", psm1: "powershell",
  sass: "css", styl: "css", graphql: "graphql", gql: "graphql", tex: "latex", sty: "latex", vim: "vim", mk: "make",
  bzl: "starlark", bazel: "starlark", star: "starlark", BUILD: "starlark", WORKSPACE: "starlark",
  nim: "nim", nims: "nim", cr: "crystal", gleam: "gleam", d: "d", hx: "haxe", odin: "odin", cue: "cue",
  jsonnet: "jsonnet", libsonnet: "jsonnet", bicep: "bicep", thrift: "thrift", capnp: "capnp",
  f90: "fortran", f95: "fortran", f03: "fortran", f08: "fortran", adb: "ada", ads: "ada",
  pas: "pas", dpr: "pas", lpr: "pas", vb: "vb", tcl: "tcl",
  mojo: "python", pyx: "python", pxd: "python", as: "java", vala: "csharp", hack: "php",
};

// One line on: whether it belongs to an import, and what ends the import it leaves open, if any.
function importStep(starts, text, end) {
  const t = text.trim();
  if (end) return [true, typeof end === "function" ? end(t) : end.test(t) ? null : end];
  const start = t ? starts(t) : false;
  return start ? [true, start === true ? null : start] : [false, null];
}

const importsOf = f => IMPORTS[f.lang] || IMPORTS[IMPORT_LANGS[f.ext] || IMPORT_LANGS[f.name]];

// Marks the file's lines that belong to an import, as l.imp, the first time it's asked. A hunk can start inside an
// import block; where the page has the new file, the lines above the hunk say so.
function markImports(f) {
  if (f._imports) return;
  f._imports = true;
  const starts = importsOf(f);
  if (!starts) return;
  const full = contentLines(f);
  const open = [];
  if (full) for (let i = 0, end = null; i < full.length; i++) open[i] = end = importStep(starts, full[i], end)[1];
  for (const h of f.hunks) {
    let oldEnd = (h.ns > 1 && open[h.ns - 2]) || null, newEnd = oldEnd;
    for (const l of h.lines) {
      const [imp, end] = importStep(starts, l.x, l.t === 2 ? oldEnd : newEnd);
      l.imp = imp;
      if (l.t !== 2) newEnd = end;
      if (l.t !== 1) oldEnd = end;
    }
  }
}

// Runs of rows that are all imports, with the blank rows between and around them, as [first, last] row indexes.
// Marked lines stay out of them.
function importRuns(f, units) {
  markImports(f);
  const kinds = units.map(u => {
    if (LENS && u.some(l => l && inLens(f, l))) return 0;
    if (u.some(l => spoken(f, l))) return 0;
    if (u.every(l => !l || l.imp)) return 2;
    return u.every(l => !l || !l.x.trim()) ? 1 : 0;
  });
  const runs = [];
  for (let k = 0; k < kinds.length; k++) {
    if (kinds[k] !== 2) continue;
    let first = k, last = k;
    while (first > 0 && kinds[first - 1] === 1) first--;
    while (last + 1 < kinds.length && kinds[last + 1]) last++;
    runs.push([first, last]);
    k = last;
  }
  return runs;
}

// A hunk that changes only imports and blank lines, with no marked line in it.
function importsOnly(f, lines) {
  markImports(f);
  return lines.some(l => l.t && l.imp) && !lines.some(l => (l.t && !l.imp && l.x.trim()) || (LENS && inLens(f, l)) || spoken(f, l));
}

// Fold runs of rows below the focus threshold, or outside the lens, keeping two rows around every row that counts.
// The rows of `imports` runs fold on their own.
function foldRuns(f, units, imports = []) {
  const hot = units.map(u => u.some(l => l && (isHot(f, l) || spoken(f, l))));
  const keep = hot.slice();
  hot.forEach((h, k) => { if (h) for (let d = -2; d <= 2; d++) if (k + d >= 0 && k + d < keep.length) keep[k + d] = true; });
  for (const [first, last] of imports) for (let k = first; k <= last; k++) keep[k] = true;
  const runs = [];
  let start = -1;
  for (let k = 0; k <= keep.length; k++) {
    if (k < keep.length && !keep[k]) { if (start < 0) start = k; continue; }
    if (start >= 0 && k - start >= 4) runs.push([start, k - 1]);
    start = -1;
  }
  return runs;
}

// Runs of rows that change only whitespace, as [first, last] row indexes. Marked rows, and ones with a note, stay out.
function whitespaceRuns(f, units) {
  const quiet = u => u.every(l => !l || l.t && l.detail.whitespace) && !u.some(l => l && (inLens(f, l) || spoken(f, l)));
  const runs = [];
  for (let k = 0; k < units.length; k++) {
    if (!quiet(units[k])) continue;
    const first = k;
    while (k + 1 < units.length && quiet(units[k + 1])) k++;
    runs.push([first, k]);
  }
  return runs;
}

// With quiet lines folded, a hunk with no line that counts is left out, and with imports hidden, a hunk that only
// changes imports. Opening "h<n>", or "*" for all of a file's hunks, in FOLDOPEN brings it back.
function hunkShown(f, hi) {
  const open = FOLDOPEN.get(f.i);
  if (open && (open.has("*") || open.has("h" + hi))) return true;
  const lines = f.hunks[hi].lines;
  if (S.hideWhitespace && lines.some(l => l.t) && lines.every(l => !l.t || l.detail.whitespace) &&
    !lines.some(l => inLens(f, l) || spoken(f, l))) return false;
  if (S.hideImports && importsOnly(f, lines)) return false;
  return !(S.fold || (LENS && LENS.only)) || lines.some(l => isHot(f, l) || spoken(f, l));
}

// A single long hunk can span many screens. Keep every line in the DOM
// for selection, search and direct jumps, but let the browser defer layout
// of ordinary fixed-height rows. Leave the widest row in normal flow so
// horizontal scrolling stays stable as blocks enter and leave the viewport.
function rowBlocks(lines) {
  let widest, width = -1;
  for (const l of lines) {
    if (/[^\t -~]/.test(l.x)) continue;
    let columns = 0;
    for (const ch of l.x) columns += ch === "\t" ? 4 - columns % 4 : 1;
    if (columns > width) { widest = l; width = columns; }
  }
  let rows = "", count = 0;
  const flush = () => {
    const html = count < 8 ? rows : `<div class="row-block" style="--rows:${count}">${rows}</div>`;
    rows = ""; count = 0;
    return html;
  };
  return {flush, add(l, row, extra) {
    if (extra || l === widest || l.detail.move || l.detail.noNewline || /[^\t -~]/.test(l.x)) return flush() + row + extra;
    rows += row;
    return ++count === 48 ? flush() : "";
  }};
}

// Rows left out, as one that shows them.
const foldHTML = (key, what) => `<div class="fold" role="button" tabindex="0" data-fold="${key}">${what}<span class="muted">click to show</span></div>`;

function hunkRows(f, h, split) {
  const units = split ? splitPairs(h.lines, f.aligned) : h.lines.map(l => [l]);
  const spaces = S.hideWhitespace ? whitespaceRuns(f, units) : [];
  const imports = S.hideImports ? importRuns(f, units) : [];
  const runs = S.fold || (LENS && LENS.only) ? foldRuns(f, units, imports) : [];
  const open = FOLDOPEN.get(f.i);
  const folds = FOLDS.get(f.i);
  const blocks = !split && !S.hideWhitespace && !imports.length && !runs.length && h.lines.length >= 192
    ? rowBlocks(h.lines) : null;
  let html = "", r = 0, ir = 0, wr = 0;
  for (let k = 0; k < units.length; k++) {
    while (wr < spaces.length && spaces[wr][1] < k) wr++;
    const space = spaces[wr] && spaces[wr][0] <= k ? spaces[wr] : null;
    if (space) {
      const lines = units.slice(k, space[1] + 1).flat().filter(Boolean), hi = lines[0].hi;
      const from = Math.min(...lines.map(l => l.li)), to = Math.max(...lines.map(l => l.li));
      const key = `w${hi}:${units[space[0]].find(Boolean).li}`;  // the whole run's, so opening it shows all of it
      if (!open?.has(key)) {
        folds.push({hi, from, to, key});
        html += foldHTML(key, "Whitespace-only changes");
        k = space[1]; continue;
      }
    }
    while (ir < imports.length && imports[ir][1] < k) ir++;
    while (r < runs.length && runs[r][1] < k) r++;
    // A run folds from here on when whitespace took its first rows.
    const imp = !space && imports[ir] && k >= imports[ir][0];
    const run = space ? null : imp ? imports[ir++] : runs[r] && k >= runs[r][0] ? runs[r++] : null;
    if (run) {
      const lines = new Set();
      for (let q = k; q <= run[1]; q++) for (const l of units[q]) if (l) lines.add(l);
      const lis = [...lines].map(l => l.li);
      const hi = h.lines[0].hi, from = Math.min(...lis), to = Math.max(...lis);
      const key = (imp ? "i" : "") + hi + ":" + from;
      if (!(open && open.has(key)) && !(imp && [...lines].every(l => !l.imp))) {
        const counted = imp ? [...lines].filter(l => l.imp) : [...lines];  // not the blank lines around imports
        const changed = counted.filter(l => l.t);
        const max = changed.reduce((m, l) => l.s != null && l.s > m ? l.s : m, -1);
        folds.push({hi, from, to, key});
        const what = plural(counted.length, imp ? "import line" : LENS ? "unmarked line" : "quiet line");
        html += foldHTML(key, what + (changed.length ? ` · ${fmt(changed.length)} changed` : "") + (max >= 0 ? ` · highest ${riskPill(max)}` : ""));
        k = run[1];
        continue;
      }
    }
    html += split ? rowSplit(f, units[k][0], units[k][1]) : rowUnified(f, units[k][0], blocks);
  }
  return blocks ? html + blocks.flush() : html;
}

function maxLineNumber(f) {
  let m = 1;
  for (const h of f.hunks) m = Math.max(m, h.os + h.ol, h.ns + h.nl);
  const lines = contentLines(f);
  if (lines) m = Math.max(m, lines.length);
  return m;
}


function bodyHTML(f) {
  if (!THREADS.size) return bodyRows(f);
  DRAWN_THREADS = new Set();
  try {
    const rows = bodyRows(f);
    return awayThreadsHTML(f) + rows;
  } finally {
    DRAWN_THREADS = null;
  }
}

function bodyRows(f) {
  const issues = !ImageCompare.has(f) && !f.formatted && f.previewIssues
    ? `<div class="binary">${esc(Object.entries(f.previewIssues).map(([side, reason]) => `${side === "old" ? "Before: " : side === "new" ? "After: " : ""}${reason}`).join(" · "))}</div>` : "";
  const preview = FormattedDiff.html(f, formattedView(f)) + ImageCompare.html(f) + issues;
  if (f.bin) return preview || `<div class="binary">${esc(Object.entries(f.previewIssues || {}).map(([side, why]) => `${side === "old" ? "Before: " : side === "new" ? "After: " : ""}${why}`).join(" · ") || "No preview renderer is available for this file format.")}</div>`;
  if (!f.hunks.length) {
    const what = [f.st === "R" ? `Renamed from ${esc(f.old)}${f.sim != null ? ` (${f.sim}% similar)` : ""}` : "",
      f.mode ? `Mode ${esc(f.mode)}` : ""].filter(Boolean).join(" · ");
    return preview + (what || !f.previewIssues?.lines ? `<div class="binary">${what || "No changes to the content"}</div>` : "");
  }
  tokenizeFile(f);
  const split = S.view === "split";
  FOLDS.set(f.i, []);
  const g = f.content != null ? gaps(f) : null;
  const ex = EXP.get(f.i) || {};
  const shown = f.hunks.map((h, hi) => hunkShown(f, hi));
  if (!shown.some(Boolean)) {
    const why = S.hideWhitespace && f.changed.length && f.changed.every(l => l.detail.whitespace) ? "Only whitespace changed"
      : S.hideImports && f.hunks.every(h => importsOnly(f, h.lines)) ? "Only imports changed"
      : LENS ? "No marked lines" : `No lines at ${S.threshold} or more`;
    return preview + foldHTML("*", `${why}: ${plural(f.hunks.length, "hunk")} folded`);
  }
  let html = preview;
  f.hunks.forEach((h, hi) => {
    if (!shown[hi]) return;
    if (g) html += gapHTML(f, hi, g[hi], ex[hi] || [0, 0], split, h, hi > 0 && !shown[hi - 1]);
    else html += hunkHead(f, h, "");
    html += hunkRows(f, h, split);
  });
  if (g && shown[f.hunks.length - 1]) html += gapHTML(f, f.hunks.length, g[f.hunks.length], ex[f.hunks.length] || [0, 0], split, null);
  return html;
}

// ---------------------------------------------------------------------------------------------------------------
// File cards

const CARDS = new Map();  // file index -> {el, body, rendered}
const DRAWN = new Set();
const MOUNTED = new Set();
const filesEl = $("#files");
const mainEl = $("#main");
let cardOffsets = new Float64Array(1), cardLayoutDirty = true;
let viewportWidth = 0, readingAnchor = null;
const cardResize = new ResizeObserver(entries => {
  let changed = false;
  for (const entry of entries) {
    const f = FILES[+entry.target.dataset.i], c = CARDS.get(f.i);
    const box = entry.borderBoxSize && entry.borderBoxSize[0];
    const height = box ? Math.round(box.blockSize) : c.el.offsetHeight;
    if (height !== cardHeight(f) || (box && c.observedWidth != null && box.inlineSize !== c.observedWidth)) changed = true;
    if (box) c.observedWidth = box.inlineSize;
  }
  if (changed) {
    // Position neighbours before this frame is painted, including after an image finishes loading.
    measureCards();
    renderNearSoon();
  }
});

function isCollapsed(f) {
  return f._collapsed ?? reviewState(f) === "done";
}

function cardHeight(f) {
  const c = CARDS.get(f.i);
  if (isCollapsed(f)) return c && c.height || 44;
  if (c && c.height) return c.height;
  if (f._estimatedHeight == null) f._estimatedHeight = 44 + (extraHTML(f) ? 36 : 0) + estimateHeight(f);
  return f.big && !(c && c.bigOK) ? 138 : f._estimatedHeight;
}

function positionCards() {
  if (!cardLayoutDirty) return;
  cardLayoutDirty = false;
  cardOffsets = new Float64Array(ORDER.length + 1);
  for (let k = 0; k < ORDER.length; k++) cardOffsets[k + 1] = cardOffsets[k] + cardHeight(ORDER[k]) + 14;
  filesEl.style.height = cardOffsets[ORDER.length] + 20 + "px";
  for (const f of MOUNTED) {
    if (ORDER[f.pos] === f) CARDS.get(f.i).el.style.top = cardOffsets[f.pos] + 4 + "px";
  }
}

function fileTop(f) {
  positionCards();
  return filesEl.offsetTop + 4 + cardOffsets[f.pos];
}

function fileAt(y) {
  let lo = 0, hi = ORDER.length;
  while (lo < hi) {
    const mid = (lo + hi) >> 1;
    if (cardOffsets[mid + 1] <= y) lo = mid + 1;
    else hi = mid;
  }
  return Math.min(lo, ORDER.length - 1);
}

function mountCard(f) {
  const c = getCard(f);
  if (ORDER[f.pos] !== f) return c;
  if (!MOUNTED.has(f)) {
    positionCards();
    c.el.style.top = cardOffsets[f.pos] + 4 + "px";
    // Keep document order for text selection and accessibility, even after jumping backwards.
    const next = [...MOUNTED].filter(x => x.pos > f.pos).sort((a, b) => a.pos - b.pos)[0];
    filesEl.insertBefore(c.el, next ? CARDS.get(next.i).el : null);
    MOUNTED.add(f);
    cardResize.observe(c.el);
  }
  return c;
}

function measureCards(keepFile) {
  const origin = filesEl.offsetTop + 4;
  const scroll = mainEl.scrollTop;
  const anchor = keepFile || ORDER[fileAt(scroll + toolbarHeight() + 8 - origin)];
  const before = anchor ? cardOffsets[anchor.pos] : 0;
  let changed = false;
  // Read every size before changing positions: there is at most one layout for the whole window.
  for (const f of MOUNTED) {
    const c = CARDS.get(f.i), height = c.el.offsetHeight;
    if (height && height !== cardHeight(f)) { c.height = height; changed = true; }
  }
  if (!changed) return false;
  cardLayoutDirty = true;
  positionCards();
  if (anchor) mainEl.scrollTop = scroll + cardOffsets[anchor.pos] - before;
  return true;
}

function githubLink(f) {
  const gh = META.github;
  if (!gh) return null;
  const base = `https://github.com/${gh.owner}/${gh.repo}`, at = path => path.split("/").map(encodeURIComponent).join("/");
  if (gh.pr && f.ghd) return `${base}/pull/${gh.pr}/files#diff-${f.ghd}`;
  if (f.st === "D") return `${base}/blob/${gh.base}/${at(f.old || f.path)}`;
  return `${base}/blob/${gh.head}/${at(f.path)}`;
}

const FLAG = uiIcon('<path d="M3 14.5V2m0 .5C6 0 9 5 13 2v7c-4 3-7-2-10 .5"/>');

function cardHeader(f) {
  const st = reviewState(f);
  const gh = githubLink(f);
  const later = LATER.has(f.path);
  const tags = [];
  if (f.mod && f.mod !== "(root)") tags.push(`<span class="tag" title="Module">${esc(f.mod)}</span>`);
  if (f.set) tags.push(`<span class="tag" title="Source set">${esc(f.set)}</span>`);
  tags.push(`<span class="tag kind-${esc(f.kind)}" title="Kind">${esc(kindName(f.kind))}</span>`);
  const riskTitle = `File importance ${f.risk ?? "–"}` + (f.arisk != null ? ` · AI ${f.arisk}` : "") +
    ` · heuristics ${f.hrisk}` + (f.focus ? ` · ${plural(f.focus, "focus line")}` : "");
  const folds = isCollapsed(f) ? "Expand" : "Collapse";
  return `<button class="chev" data-act="toggle" title="${folds} (o)" aria-label="${folds}">${CHEVRON}</button>` +
    `<span class="st ${f.st}" title="${esc(STATUS[f.st] || f.st)}">${f.st}</span>` +
    // The folder is drawn right to left so a narrow header cuts its start, not the file name.
    `<span class="path ${f.ico}" data-act="toggle" title="${esc(f.path)}${f.old ? " ← " + esc(f.old) : ""}">` +
    (f.dir ? `<span class="dir">${esc(f.dir)}</span>` : "") + `<span class="name">${esc(f.name)}</span>` +
    (f.old ? `<span class="from">← ${esc(f.old)}</span>` : "") + `</span>` +
    `<span class="tags" data-act="toggle">${tags.join("")}</span>` +
    riskPill(f.risk, riskTitle) +
    `<span class="counts">${countsHTML(f.add, f.del)}</span>` +
    (THREADS.size ? threadPill(f) : "") + `<span class="acts">` + (gh ? `<a class="icon-btn" href="${esc(onGitHub(gh))}" target="_blank" rel="noopener" title="Open on GitHub" aria-label="Open on GitHub">` +
    uiIcon('<path d="M9.5 2.5h4v4M13.5 2.5l-6 6M11.5 9.5v3a1 1 0 0 1-1 1h-7a1 1 0 0 1-1-1v-7a1 1 0 0 1 1-1h3"/>') + `</a>` : "") +
    (symbols?.supports(f) ? `<button class="icon-btn" data-act="inspect" title="Inspect symbols · Ctrl or Cmd-click a name (F12)" aria-label="Inspect symbols">` +
      uiIcon('<circle cx="4" cy="8" r="2"/><circle cx="12" cy="4" r="2"/><circle cx="12" cy="12" r="2"/><path d="m6 7 4-2M6 9l4 2"/>') + "</button>" : "") +
    `<button class="icon-btn" data-act="copy" title="Copy path" aria-label="Copy path">` +
    uiIcon('<rect x="5.5" y="5.5" width="8" height="8" rx="1.5"/><path d="M10.5 5.5V4A1.5 1.5 0 0 0 9 2.5H4A1.5 1.5 0 0 0 2.5 4v5A1.5 1.5 0 0 0 4 10.5h1.5"/>') + `</button></span>` +
    `<button class="icon-btn later${later ? " on" : ""}" data-act="later" aria-pressed="${later}" title="${later ? "Remove from Review later" : "Review later"} (l)">${FLAG}</button>` +
    `<label class="viewed${st === "done" ? " on" : st === "stale" ? " stale" : ""}" title="${st === "stale" ? "Changed since you marked it viewed" : "Mark as viewed (r)"}">` +
    `<input type="checkbox" data-act="viewed"${st === "done" ? " checked" : ""}><span class="lbl">${st === "stale" ? "Changed" : "Viewed"}</span></label>`;
}

function extraHTML(f) {
  const parts = [];
  if (f.ai && (f.ai.summary || (f.ai.checks && f.ai.checks.length))) {
    parts.push(`<div class="ai-sum"><b>AI</b><div>${esc(f.ai.summary || "")}` +
      (f.ai.checks && f.ai.checks.length ? `<ul>${f.ai.checks.map(c => `<li>${esc(c)}</li>`).join("")}</ul>` : "") + `</div></div>`);
  }
  if (f.anote) parts.push(`<div class="warn">${esc(f.anote)}</div>`);
  if (!f.ai && f.hsum) parts.push(`<div class="sig">Signals: ${esc(f.hsum)}</div>`);
  return parts.join("");
}

function getCard(f) {
  if (!CARDS.has(f.i)) makeCards([f]);
  return CARDS.get(f.i);
}

// The cards of these files, waiting to be drawn, made from one piece of HTML: a page of a thousand files opens
// faster parsing it once than a thousand times.
function makeCards(files) {
  const box = document.createElement("div");
  box.innerHTML = files.map(f => {
    const extra = extraHTML(f), big = f.big ? bigHTML(f) : "";
    return `<section class="file${isCollapsed(f) ? " collapsed" : ""}" id="file-${f.i}" data-i="${f.i}">` +
      `<div class="fh"></div><div class="fx"${extra ? "" : " hidden"}>${extra}</div>` +
      `<div class="fb"${big ? "" : ` style="height: ${estimateHeight(f)}px"`}><div class="fi">${big}</div></div></section>`;
  }).join("");
  let el = box.firstElementChild;
  for (const f of files) {
    CARDS.set(f.i, {el, head: el.children[0], extra: el.children[1], body: el.children[2],
      inner: el.children[2].firstChild, rendered: false, collapsed: el.classList.contains("collapsed")});
    el = el.nextElementSibling;
  }
}

const bigHTML = f => `<div class="placeholder">A large diff: ${plural(f.add + f.del, "changed line")}.` +
  `<button class="btn" data-act="render">Show it</button></div>`;

// Headers are drawn as their cards come near the screen, and again after a change to what they show (HEADS).
let HEADS = 0;

function updateCardHead(f) {
  const c = CARDS.get(f.i);
  if (!c) return;
  c.heads = HEADS;
  const html = cardHeader(f);
  if (html !== c.headHTML) redraw(c.head, c.headHTML = html);
}

function estimateHeight(f) {
  const bytes = f.formatted?.bytes;
  if (bytes && formattedView(f) === "hex" && Object.keys(bytes).length === 1) {
    // An added or a deleted file shows all its rows, in a box that scrolls past 600px, under the header and the note.
    return 100 + Math.min(600, Math.ceil(Object.values(bytes)[0].length * 3 / 4 / 16) * 20);
  }
  if (ImageCompare.has(f) || f.formatted && formattedView(f) !== "raw") return 400;
  if (f.bin) return 44;
  if (!f.hunks.length) return 44;
  return (f.formatted ? 42 : 0) + f.hunks.reduce((n, h) => n + 26 + h.lines.length * 20, 0);
}

// The reader's choice of view for one file goes for every file of its kind. Only the previews are drawn again, not
// the diffs under them, and the file keeps its place on screen.
function setFormattedView(f, view) {
  const key = FORMAT_VIEWS[f.formatted?.kind];
  if (!key || S[key] === view) return;
  S[key] = view;
  for (const x of DRAWN) if (x.formatted?.kind === f.formatted.kind) FormattedDiff.redraw(CARDS.get(x.i).inner, x, formattedView(x));
  measureCards(f);
  renderNear();
  railModel();
  drawRailSoon();
  saveSoon();
}

// A body drawn before keeps its height while it waits to be drawn again (height), so the cards around it stay put.
function setPlaceholder(f, c, height) {
  ImageCompare.dispose(c.inner);
  c.rendered = false;
  DRAWN.delete(f);
  c.body.classList.remove("drawn", "shifted");
  if (f.big && !c.bigOK) {
    c.inner.innerHTML = bigHTML(f);
    c.body.style.height = "";
    return;
  }
  c.inner.innerHTML = "";
  c.body.style.height = (height || estimateHeight(f)) + "px";
}

// A note being written survives the body being drawn again.
function keepDraft(f, c) {
  if (!EDITING || EDITING.fi !== f.i || !c.rendered) return;
  const ta = $(".note textarea", c.inner);
  if (!ta) return;
  EDITING.draft = ta.value;
  EDITING.caret = document.activeElement === ta ? [ta.selectionStart, ta.selectionEnd] : null;
}

function renderCard(f) {
  const c = mountCard(f);
  if (c.collapsed || (f.big && !c.bigOK)) return;
  if (c.heads !== HEADS) updateCardHead(f);
  keepDraft(f, c);
  if (!c.nw) {  // the width of the line numbers, which only rows use; worked out at first, it split every file's lines
    c.nw = true;
    c.inner.style.setProperty("--nw", `calc(${String(maxLineNumber(f)).length}ch + 14px)`);
  }
  ImageCompare.dispose(c.inner);
  c.inner.innerHTML = bodyHTML(f);
  seatBoxes(f, c.inner);
  c.body.style.height = "";
  c.body.classList.add("drawn");
  ImageCompare.mount(c.inner, f);
  FormattedDiff.mount(c.inner, f, formattedView(f));
  c.rendered = true;
  DRAWN.add(f);
  if (CURSOR && CURSOR.f === f) markCursor();
  if (EDITING && EDITING.fi === f.i && EDITING.caret) {
    const ta = $(".note textarea", c.inner);
    if (ta) { ta.focus({preventScroll: true}); ta.setSelectionRange(...EDITING.caret); }
  }
}

// The scroll range is a height index. Only the viewport's cards are attached to the document; sorting thousands of
// files changes numbers in this index rather than moving thousands of elements through browser layout.
function layoutCards() {
  for (const f of [...MOUNTED]) {
    if (ORDER[f.pos] !== f) unmountCard(f);
  }
  cardLayoutDirty = true;
  positionCards();
  let at = filesEl.firstChild;
  for (const f of [...MOUNTED].sort((a, b) => a.pos - b.pos)) {
    const el = CARDS.get(f.i).el;
    if (el === at) at = at.nextSibling;
    else filesEl.insertBefore(el, at);
  }
}

function unmountCard(f) {
  const c = CARDS.get(f.i);
  keepDraft(f, c);
  cardResize.unobserve(c.el);
  c.el.remove();
  MOUNTED.delete(f);
  c.head.innerHTML = c.headHTML = "";
  c.heads = -1;
  if (c.rendered) setPlaceholder(f, c);
}

// Let go of distant cards, retaining their measured heights. Keep an editor and selected text attached while the
// reader scrolls, so virtualization never discards a draft or interrupts copying.
function undrawFar(top, bottom) {
  const sel = getSelection(), origin = filesEl.offsetTop + 4;
  for (const f of [...MOUNTED]) {
    const c = CARDS.get(f.i);
    const y = origin + cardOffsets[f.pos];
    if (ORDER[f.pos] === f && y + cardHeight(f) > top && y < bottom) continue;
    if (EDITING && EDITING.fi === f.i) continue;
    if (sel.rangeCount && !sel.isCollapsed && sel.containsNode(c.el, true)) continue;
    unmountCard(f);
  }
}

function nearScreen() {
  return [mainEl.scrollTop - 400, mainEl.scrollTop + mainEl.clientHeight + 600];
}

// Render the viewport and a small buffer. Read sizes once per batch, then update the height index and positions.
function renderNear() {
  positionCards();
  if (!ORDER.length) return;
  const width = mainEl.clientWidth;
  const anchor = viewportWidth && width !== viewportWidth && readingAnchor &&
    ORDER[readingAnchor.f.pos] === readingAnchor.f ? readingAnchor : null;
  viewportWidth = width;
  if (anchor) mainEl.scrollTop = fileTop(anchor.f) - toolbarHeight() + anchor.offset;
  for (let pass = 0; pass < 3; pass++) {
    const [top, bottom] = nearScreen(), origin = filesEl.offsetTop + 4;
    undrawFar(top - 400, bottom + 400);
    const first = Math.max(0, fileAt(top - origin));
    let added = false;
    for (let k = first; k < ORDER.length && cardOffsets[k] + origin <= bottom; k++) {
      const f = ORDER[k], c = mountCard(f);
      if (c.heads !== HEADS) updateCardHead(f);
      if (!c.rendered && !c.collapsed && !(f.big && !c.bigOK)) { renderCard(f); added = true; }
    }
    if (!measureCards(anchor && anchor.f) || !added) break;
    // Folding may make the first batch much shorter than estimated. Fill the newly exposed space as one batch.
    if (pass === 2) renderNearSoon();
  }
  if (anchor && anchor.at) keepRow(anchor.at);
}

let nearQueued = false;
function renderNearSoon() {
  if (nearQueued) return;
  nearQueued = true;
  requestAnimationFrame(() => { nearQueued = false; renderNear(); });
}

function invalidateBodies(only) {
  const files = [...DRAWN].filter(f => !only || only.has(f.i));
  // Every height is read before any body changes: one layout, not one per card.
  const heights = files.map(f => CARDS.get(f.i).body.offsetHeight);
  files.forEach((f, k) => {
    const c = CARDS.get(f.i);
    keepDraft(f, c);
    setPlaceholder(f, c, heights[k]);
  });
}

// Keeps what the reader looks at in place while the page above it changes. With `rows`, the rows of their file change
// too, so the line they're at keeps its place, and not only the top of its card.
function keepAnchor(fn, rows) {
  const at = rows ? readingRow() : null;
  const f = currentFile();
  const c = f && CARDS.get(f.i);
  const before = c && c.el.isConnected ? c.el.getBoundingClientRect().top : null;
  fn();
  positionCards();
  if (before != null && c.el.isConnected) {
    const after = c.el.getBoundingClientRect().top;
    mainEl.scrollTop += after - before;
  }
  if (at) keepRow(at);
  renderNear(true);
}

// The line the reader is at, the selected one or else the top one, and where on the screen it is.
function readingRow(f = currentFile()) {
  if (cursorOnScreen()) {
    const {f, hi, li} = CURSOR, nk = noteKey(f.hunks[hi].lines[li]);
    return {f, hi, li, nk, top: $(`.im[data-k="${hi}:${li}"]`, CARDS.get(f.i).inner).getBoundingClientRect().top};
  }
  const row = f && topRow(f, ".r, .r2"), ln = row && $(".ln[data-nk]", row);
  if (!ln) return null;
  // A line shown between the hunks goes before the next one's first.
  const nk = ln.dataset.nk, n = +nk.slice(1), before = () => [gaps(f).findIndex(x => n >= x.from && n <= x.to), -1];
  const [hi, li] = row.dataset.k ? row.dataset.k.split(":").map(Number) : before();
  return {f, hi, li, nk, top: ln.getBoundingClientRect().top};
}

// Puts that line back where it was. With it folded away the next one takes its place, or the last; a file without any,
// as when it's collapsed from its middle, has its header at the top.
function keepRow({f, hi, li, nk, top}) {
  if (ORDER[f.pos] !== f) return;
  const c = getCard(f);
  if (!c.rendered) renderCard(f);  // its new height may have left it off the screen
  measureCards(f);
  const later = im => { const [h, l] = im.dataset.k.split(":").map(Number); return h > hi || h === hi && l > li; };
  let cell = $(`.ln[data-nk="${nk}"]`, c.inner);
  if (!cell) { const ims = $$(".im[data-k]", c.inner); cell = ims.find(later) || ims.at(-1); }
  if (!cell) {
    if (c.el.getBoundingClientRect().top < mainEl.getBoundingClientRect().top + toolbarHeight()) scrollToCard(f);
    return;
  }
  for (let k = 0; k < 2; k++) {  // twice, since drawing the cards above changes their heights
    mainEl.scrollTop += cell.getBoundingClientRect().top - top;
    renderNear();
  }
}

// Draws the bodies again: every file's, or those of the files whose indexes are in only
function rerenderBodies(only) {
  keepAnchor(() => invalidateBodies(only), true);
}

function setCollapsed(f, collapsed) {
  f._collapsed = collapsed;
  cardLayoutDirty = true;
  const c = CARDS.get(f.i);
  if (!c) return;
  c.collapsed = collapsed;
  c.height = null;
  c.el.classList.toggle("collapsed", collapsed);
  const arrow = $(".chev", c.head), folds = collapsed ? "Expand" : "Collapse";
  if (arrow) { arrow.title = `${folds} (o)`; arrow.setAttribute("aria-label", folds); }
  // Collapsed, it lets go of its rows; expanded, it's drawn when near the screen: expanding every file mustn't draw
  // them all.
  if (collapsed && c.rendered) { keepDraft(f, c); setPlaceholder(f, c); }
  else if (!collapsed && !c.rendered) renderNearSoon();
  drawRailSoon();
}

// ---------------------------------------------------------------------------------------------------------------
// Sidebar

const closedDirs = new Set(store.get(KEY + ":closed", []));
const treeEl = $("#tree"), sideScroll = $("#side-scroll"), sideFilters = $(".side-filters");
// The file list scrolls with the Filters box above it: the rows in view are the scroller's, less what's above the list.
function treeView() {
  return {top: Math.max(0, sideScroll.scrollTop - treeEl.offsetTop), height: sideScroll.clientHeight};
}
// How much of the scroller's top the Filters box and the progress cover: all of them while the box is closed, when
// they stay there over the list (.side-filters in report.css), and nothing while it's open and scrolls with the list.
function sidePinned() {
  return getComputedStyle(sideFilters).position === "sticky" ? sideFilters.offsetHeight : 0;
}
let treeRows = [], treeOffsets = [0], treeFiles = new Map(), treeWindow = null;

const TREE_FOLDER = uiIcon('<path d="M2.5 4.5a1 1 0 0 1 1-1h2.8l1.5 1.6h4.7a1 1 0 0 1 1 1v6.4a1 1 0 0 1-1 1h-9a1 1 0 0 1-1-1Z"/>');

function fileRow(f, depth, showDir) {
  const st = reviewState(f);
  const tick = LATER.has(f.path) ? `<span class="tick later" title="Review later">${FLAG}</span>`
    : `<span class="tick${st === "done" ? ` done" title="Viewed` : st === "stale" ? ` stale" title="Changed since viewed` : ""}"></span>`;
  return `<div class="tr leaf${st === "done" ? " seen" : ""}" data-i="${f.i}" style="--d:${depth}" title="${esc(f.path)}">` +
    `<span class="stc ${f.st}">${f.st}</span><span class="nm ${f.ico}">${esc(f.name)}` +
    (showDir && f.dir ? ` <span class="dim-name">${esc(f.dir.replace(/\/$/, ""))}</span>` : "") + `</span>` +
    `<span class="mini">${countsHTML(f.add, f.del)}</span>` +
    (lensFile(f) ? `<span class="lens-n" title="${esc(lensCount(f) ? plural(lensCount(f), "marked line") : "Marked as a whole")}">${DOT}${lensCount(f) || ""}</span>` : "") +
    riskPill(f.risk) + tick + `</div>`;
}

function renderTree() {
  const rows = [], files = new Map();
  const addFile = (f, depth, showDir) => {
    if (!files.has(f.i)) files.set(f.i, rows.length);
    rows.push({f, depth, showDir});
  };
  if (GROUPS.tree) {
    (function walk(node, depth) {
      for (const d of node.children) {
        if (!d.children) { addFile(d, depth, false); continue; }
        const closed = closedDirs.has("d:" + d.path);
        rows.push({html: `<div class="tr dir${closed ? " closed" : ""}" data-dir="d:${esc(d.path)}" style="--d:${depth}" title="${esc(d.path)}">` +
          `<span class="chev">${CHEVRON}</span><span class="dir-ico">${TREE_FOLDER}</span><span class="nm">${esc(d.name)}</span>` +
          `<span class="mini">${d.viewed}/${d.count}</span>${riskPill(d.max >= 0 ? d.max : null)}</div>`});
        if (!closed) walk(d, depth + 1);
      }
    })(GROUPS.tree, 0);
  } else if (GROUPS.flat) {
    for (const f of GROUPS.flat) addFile(f, 0, true);
  } else {
    for (const g of GROUPS.groups) {
      const closed = closedDirs.has("g:" + S.group + ":" + g.key);
      rows.push({group: true, html: `<div class="tr grp dir${closed ? " closed" : ""}" data-dir="g:${esc(S.group + ":" + g.key)}">` +
        `<span class="chev">${CHEVRON}</span><span class="nm${S.group === "ext" ? " " + icon(typeOf(g.key)[0]) : ""}">${esc(g.label)}</span><span class="mini">${g.files.length}</span>${riskPill(g.max >= 0 ? g.max : null)}</div>`});
      if (!closed) for (const f of g.files) addFile(f, 1, true);
    }
  }
  // The page beside it has the way to see them again.
  if (!rows.length) rows.push({html: `<div class="tree-empty">${FILES.every(f => reviewState(f) === "done") ? "All files viewed" : "No files match"}</div>`});
  treeRows = rows;
  treeFiles = files;
  treeOffsets = new Float64Array(rows.length + 1);
  for (let k = 0; k < rows.length; k++) treeOffsets[k + 1] = treeOffsets[k] + 26 + (rows[k].group ? 6 : 0);
  if (!treeWindow) {
    treeEl.innerHTML = '<div class="tree-space" aria-hidden="true"></div><div class="tree-window"></div><div class="tree-space" aria-hidden="true"></div>';
    treeWindow = {before: treeEl.children[0], body: treeEl.children[1], after: treeEl.children[2], first: 0, last: 0};
  }
  renderTreeWindow(true);
}

// Only the visible tree rows and a buffer exist in the DOM. File positions come from the row model, so keyboard
// navigation can reveal any file without asking the browser to lay out thousands of hidden rows.
function renderTreeWindow(force = false) {
  if (!treeWindow) return;
  const total = treeOffsets[treeRows.length];
  const {top: scrolled, height} = treeView();
  const top = Math.min(scrolled, Math.max(0, total + 30 - height));
  const {first, last} = treeWindow;
  if (!force && (first === 0 || treeOffsets[first] < top - 150) &&
      (last === treeRows.length || treeOffsets[last] > top + height + 150)) return;
  let lo = 0, hi = treeRows.length;
  while (lo < hi) {
    const mid = (lo + hi) >> 1;
    if (treeOffsets[mid + 1] < top - 450) lo = mid + 1;
    else hi = mid;
  }
  let end = lo;
  const html = [];
  while (end < treeRows.length && treeOffsets[end] < top + height + 450) {
    const row = treeRows[end++];
    html.push(row.f ? fileRow(row.f, row.depth, row.showDir) : row.html);
  }
  treeWindow.first = lo;
  treeWindow.last = end;
  treeWindow.before.style.height = treeOffsets[lo] + "px";
  treeWindow.after.style.height = total - treeOffsets[end] + "px";
  const content = html.join("");
  if (content !== treeWindow.html) treeWindow.body.innerHTML = treeWindow.html = content;
  highlightTree();
}

let treeQueued = false;
sideScroll.addEventListener("scroll", () => {
  if (treeQueued) return;
  treeQueued = true;
  requestAnimationFrame(() => { treeQueued = false; renderTreeWindow(); });
}, {passive: true});
const treeResize = new ResizeObserver(() => renderTreeWindow());
treeResize.observe(sideScroll);
treeResize.observe($(".side-filters"));  // the Filters box opening or closing moves the list

function highlightTree() {
  const f = currentFile();
  for (const el of $$(".tr.cur", treeEl)) el.classList.remove("cur");
  if (!f) return;
  for (const el of $$(`.tr.leaf[data-i="${f.i}"]`, treeEl)) el.classList.add("cur");
}

function scrollTreeToCurrent() {
  const f = currentFile();
  const index = f && treeFiles.get(f.i);
  if (index == null) return;
  const base = treeEl.offsetTop + 6, top = base + treeOffsets[index], bottom = base + treeOffsets[index + 1];
  const y = sideScroll.scrollTop, height = sideScroll.clientHeight, pinned = sidePinned();
  if (top < y + pinned) sideScroll.scrollTop = top - pinned;
  else if (bottom > y + height) sideScroll.scrollTop = bottom - height;
  renderTreeWindow();
}

// Progress belongs to the whole change. A filter changes the working set, never the denominator.
function renderProgress() {
  const total = FILES.length;
  let done = 0, lines = 0, doneLines = 0, later = 0;
  for (const f of FILES) {
    lines += f.size;
    if (reviewState(f) === "done") { done++; doneLines += f.size; }
    if (LATER.has(f.path)) later++;
  }
  const pct = lines ? share(doneLines, lines) : share(done, total);
  const hidden = total - SHOWN.length;
  const detail = [later ? `${fmt(later)} for later` : "", hidden ? `${fmt(hidden)} hidden` : ""].filter(Boolean).join(" · ");
  $("#progress").innerHTML = `<div class="totals"><span><strong>${fmt(done)} of ${fmt(total)}</strong> ${total === 1 ? "file" : "files"} viewed</span>` +
    (doneLines ? `<span class="line-count">${esc(pct)} of lines</span>` : "") +
    `<button class="link summary-link" data-summary title="Review summary">Summary</button></div>` +
    `<div class="bar"><i style="width:${100 * (lines ? doneLines / lines : done / (total || 1))}%"></i></div>` +
    (detail ? `<span class="hidden-count">${detail}</span>` : "");
  const end = $("#completion"), finished = done === total && total > 0;
  end.hidden = !finished && !(later && done + later === total);
  if (!end.hidden) {
    const message = finished ? "All files viewed" : `${plural(later, "file")} saved for later`;
    end.innerHTML = `<strong>${message}</strong><span>${outstandingText()}</span><button class="btn" data-summary>Review summary</button>`;
  }
  $("#empty").hidden = ORDER.length > 0 || finished;
  if (summaryDialog.open) renderSummary();
}

// The chips are drawn while the Filters box is open, and when it opens; the count of active filters always.
const facetsBox = $("#facets-box");
let FACETS_STALE = true, facetsHTML = "";

function renderFacets(changed = true) {
  if (changed) FACETS_STALE = true;
  if (!FACETS_STALE) return;
  let active = 0;
  for (const facet of FACETS) active += (F.inc[facet.id] || []).length + (F.exc[facet.id] || []).length;
  $("#active-filters").textContent = active || "";
  $("#facets-clear").hidden = !active;
  facetsBox.classList.toggle("on", active > 0);
  facetsBox.querySelector("summary").title = (active ? plural(active, "filter") + " on. " : "") +
    "Filter the files by type, commit, kind and more (F)";
  if (facetsBox.open) drawFacets();
}
// Opens the box with its chips drawn already: drawn by the toggle event, which comes a task later, they'd show a frame
// late. Clicking its header does the same before the browser opens it. Closed, the box stays at the top of the sidebar
// over the list; open, it scrolls with the list from the list's top, so opening it goes back there.
function openFilters(open = true) {
  if (open && FACETS_STALE) drawFacets();
  if (open && !facetsBox.open) sideScroll.scrollTop = 0;
  facetsBox.open = open;
}
facetsBox.querySelector("summary").addEventListener("click", () => {
  if (facetsBox.open) return;
  if (FACETS_STALE) drawFacets();
  sideScroll.scrollTop = 0;
});
facetsBox.addEventListener("toggle", () => {
  if (facetsBox.open && FACETS_STALE) drawFacets();
  if (S.filtersOpen !== facetsBox.open) { S.filtersOpen = facetsBox.open; saveSoon(); }
});

function drawFacets() {
  FACETS_STALE = false;
  // Each chip counts the files the other filters let through. A file counts for a facet when it fails no facet, or
  // fails only that one.
  const terms = pathTerms();
  const fails = new Map();  // file -> the one facet it fails, or null
  for (const f of FILES) {
    if (!passesBasics(f, terms)) continue;
    let failed = null, n = 0;
    for (const x of FACETS) if (!passesFacet(f, x) && ++n === 1) failed = x;
    if (n <= 1) fails.set(f, failed);
  }
  const html = [];
  let active = 0;
  for (const facet of FACETS) {
    const inc = F.inc[facet.id] || [], exc = F.exc[facet.id] || [];
    if (!inc.length && !exc.length && (facet.pinned || facet.hide && facet.hide())) continue;
    // A picked value is listed though no file has it any more, or nothing would say why no file shows.
    const counts = new Map([...inc, ...exc].map(v => [v, 0])), totals = new Map();
    if (!facet.pinned) for (const f of FILES) for (const v of facet.values(f)) { counts.set(v, 0); totals.set(v, (totals.get(v) || 0) + 1); }
    for (const [f, failed] of fails) {
      if (failed === null || failed === facet) for (const v of facet.values(f)) if (counts.has(v)) counts.set(v, counts.get(v) + 1);
    }
    // One choice that every file has is no choice.
    if (!counts.size || !facet.always && !inc.length && !exc.length && totals.size === 1 && [...totals.values()][0] === FILES.length) continue;
    active += inc.length + exc.length;
    // Ordered by the files with each value whatever the filters, and each count as wide as its largest, so a chip
    // keeps its place and size while the filters change the counts.
    // The files without one come last.
    const total = v => totals.get(v) || 0, none = v => v === "(none)";
    const vals = [...counts.keys()].sort(facet.order || ((a, b) => none(a) - none(b) || total(b) - total(a) || (a < b ? -1 : 1)));
    html.push(`<div class="facet"><h3><span>${esc(facet.title)}</span>` +
      (inc.length || exc.length ? `<button class="link" data-clear="${facet.id}">Clear</button>` : "") + `</h3>` +
      `<div class="chips${facet.rows ? " rows" : ""}">` +
      vals.map(v => {
        const n = counts.get(v);
        const cls = (inc.includes(v) ? " inc" : exc.includes(v) ? " exc" : n ? "" : " zero") + (facet.icon ? " " + icon(facet.icon(v)) : "");
        const label = facet.label ? facet.label(v) : v;
        const tip = facet.tip ? facet.tip(v) : label;
        return `<button class="chip${cls}" data-facet="${facet.id}" data-v="${esc(v)}"` +
          (facet.card ? "" : ` title="${esc(tip)}&#10;Click to include, Shift-click to exclude"`) + `>` +
          (facet.num ? `<span class="num">${facet.num(v)}</span>` : "") +
          `<span class="lb">${esc(facet.text ? facet.text(v) : label)}</span><span class="n" style="min-width:${String(Math.max(n, total(v))).length}ch">${n}</span></button>`;
      }).join("") + `</div></div>`);
  }
  const content = html.join("");
  if (content !== facetsHTML) $("#facets").innerHTML = facetsHTML = content;
}

// ---------------------------------------------------------------------------------------------------------------
// Overview

// Fenced code in the page's colours, by the language that its fence names. A diff keeps its added and removed lines.
const FENCES = {bash: "shell", sh: "shell", zsh: "shell", console: "shell", javascript: "js", jsx: "js", mjs: "js", typescript: "ts",
  tsx: "ts", py: "python", rb: "ruby", golang: "go", rs: "rust", kt: "kotlin", kts: "kotlin", yml: "yaml", md: "markdown", "c++": "cpp",
  h: "c", cs: "csharp", "c#": "csharp", m: "objc", "objective-c": "objc", docker: "dockerfile", makefile: "make", jsonc: "json", json5: "json",
  vue: "html", svelte: "html", svg: "xml", scss: "css", less: "css", ini: "properties", ex: "elixir", hs: "haskell", ps1: "powershell",
  protobuf: "proto"};
function colourCode(lines, name) {
  if (name === "diff" || name === "patch") {
    return lines.map(line => `<span class="${line[0] === "+" ? "add" : line[0] === "-" ? "del" : "same"}">${esc(line)}\n</span>`).join("");
  }
  const lang = Object.hasOwn(FENCES, name) ? FENCES[name] : name, L = Object.hasOwn(LANGDEF, lang) ? LANGDEF[lang] : null, state = {};
  return lines.map(line => {
    let html = "", at = 0;
    for (const [start, end, cls] of tokenize(line, L, state)) {
      if (start < at) continue;
      html += esc(line.slice(at, start)) + `<span class="sy-${cls}">${esc(line.slice(start, end))}</span>`;
      at = end;
    }
    return html + esc(line.slice(at));
  }).join("\n");
}

const REPO = META.github ? `${META.github.owner}/${META.github.repo}` : "";
// The file of the change that a name such as File.kt:42 means, with its line, if it fits only one. An address of this
// pull request's diff on GitHub means one too, by its path's hash.
const NAMED = new Map();
const IN_DIFF = /^(?:diffhunk:\/\/|https:\/\/github\.com\/([^/]+\/[^/]+)\/pull\/(\d+)\/(?:files|changes)[^#]*)#diff-([\da-f]{64})(?:-?R(\d+))?/;
function namedFile(name) {
  if (!NAMED.has(name)) {
    const m = /^([^\s:#]+)(?:(?::|#L)(\d+))?(?:[-–]L?\d+)?$/.exec(name.trim()), at = IN_DIFF.exec(name);
    let f = null, line = m && m[2];
    if (at) {
      if (!at[1] || (at[1] === REPO && +at[2] === META.github.pr)) f = FILES.find(x => x.ghd === at[3]);
      line = at[4];
    } else {
      try { f = m && (BY_PATH.get(m[1]) || (/[./]/.test(m[1]) && findFile(m[1]))); } catch (e) { /* it fits several */ }
    }
    NAMED.set(name, f ? f.path + (line ? ":" + line : "") : "");
  }
  return NAMED.get(name);
}
// The whole hash of one of the change's commits, by its start.
const namedCommit = text => (/^[\da-f]{7,40}$/.test(text) && COMMITS.find(c => c.sha && c.sha.startsWith(text))?.sha) || "";

const Markdown = markdownRenderer({esc, clamp, uiIcon, colourCode, keepDetails});
// What the agent and Jev write. GitHub's own text has its HTML and its line breaks too.
const renderMarkdown = (src, breaks = false) => Markdown.html(src, {breaks, file: namedFile});
const ON_GITHUB = {repo: REPO, file: namedFile, commit: REPO ? namedCommit : null};
const commitWords = src => Markdown.html(src, ON_GITHUB);
const githubWords = (src, fence) => Markdown.html(src, {...ON_GITHUB, breaks: true, html: true, fence});
// The same on one line of plain text, for a list, a folded thread or a review.
const ON_A_LINE = new Map();
function githubLine(src) {
  if (!ON_A_LINE.has(src)) ON_A_LINE.set(src, Markdown.line(src, {repo: REPO, file: namedFile}));
  return ON_A_LINE.get(src);
}

// Scores change much less often than filters, sorting, marks or viewed state. Reuse each file's overview totals.
function fileOverview(f) {
  if (f._overviewVersion === scoreVersion) return f._overview;
  const bins = new Array(10).fill(0), signals = new Map(), hunks = new Map();
  for (const l of f.changed) {
    if (l.s == null) continue;
    bins[bucket(l.s)]++;
    const hot = l.s >= S.threshold;
    let h = hunks.get(l.hi);
    if (!h) hunks.set(l.hi, h = {f, h: f.hunks[l.hi], top: l, count: 0});
    if (l.s > h.top.s) h.top = l;
    if (!hot) continue;
    h.count++;
    for (const r of l.rs || []) {
      const name = REASONS[r];
      if (!QUIET_SIGNALS.has(name)) signals.set(name, (signals.get(name) || 0) + 1);
    }
  }
  f._overviewVersion = scoreVersion;
  return f._overview = {bins, signals, hunks: [...hunks.values()].filter(h => h.count)};
}

function histogram(files, mini = false) {
  const bins = new Array(10).fill(0);
  for (const f of files) {
    const counts = fileOverview(f).bins;
    for (let k = 0; k < bins.length; k++) bins[k] += counts[k];
  }
  const total = bins.reduce((n, count) => n + count, 0);
  const max = Math.max(1, ...bins);
  const T = S.threshold;
  const bars = bins.map((n, k) => {
    const lo = k * 10, hi = k === 9 ? 100 : k * 10 + 9;
    const h = n ? Math.max(2, Math.round(100 * n / max)) : 0;
    return `<div class="b b${k}${hi < T ? " below" : ""}" data-thr="${lo}" data-tip="${esc(`${plural(n, "line")} scored ${lo}–${hi}` + (total ? ` (${share(n, total)})` : "") + ` · click to focus on ${lo} and up`)}"><i style="height:${h}%"></i></div>`;
  }).join("");
  if (mini) return `<div class="hist">${bars}</div>`;
  return `<div class="hist">${bars}<div class="thr" style="left:calc(${T}% - 1px)"></div></div>` +
    `<div class="hist-axis"><span>0</span><span>25</span><span>50</span><span>75</span><span>100</span></div>`;
}

let ovHTML = "", ovKey = null;
// What a file in Start here is about: its summary, else its focus lines, else how much it changed.
function startLine(f) {
  const summary = (f.ai && f.ai.summary) || f.hsum;
  if (summary) return esc(cap(summary));
  return f.focus ? plural(f.focus, "focus line") : countsHTML(f.add, f.del);
}

function overviewBrief() {
  const count = focusStops().length;
  if (!SHOWN.length) return "";
  if (LENS) return `<strong>${esc(LENS.name)}</strong> · ${plural(count, "stop")}`;
  let lines = 0, files = 0;
  for (const file of SHOWN) {
    lines += file.focus;
    if (file.focus) files++;
  }
  if (!lines) return `<strong>${plural(SHOWN.length, "file")}</strong> · No lines scored ${S.threshold} or higher`;
  return `<strong>${plural(lines, "focus line")}</strong> grouped into ${plural(count, "stop")} across ${plural(files, "file")}`;
}

function renderOverview() {
  const el = $("#overview");
  el.hidden = !SHOWN.length;
  el.classList.toggle("closed", !S.ovOpen);
  // Sorting and searching often leave the overview unchanged. Check its inputs before walking every changed line.
  const key = LENS ? null : `${S.ovOpen}|${S.source}|${S.threshold}|${F.inc.sig || []}|` +
    (S.ovOpen ? FILES.filter(f => reviewState(f) === "done").length : "") + "|" + SHOWN.map(f => f.i).join(",");
  if (key !== null && key === ovKey) return;
  ovKey = key;
  const chart = !S.ovOpen && SHOWN.some(f => f.max != null) && !LENS ? histogram(SHOWN, true) : "";
  const html = `<div class="ov-head">${chart}<span class="brief">${overviewBrief()}</span>` +
    `<button class="link" data-visuals aria-haspopup="dialog" title="Explore the visible changes (V)">` +
    uiIcon('<rect x="1.5" y="2" width="13" height="12" rx="1.5"/><path d="M7 2v12m0-7h7.5"/>') + `Visuals</button>` +
    `<button class="link" data-ov="toggle" aria-expanded="${S.ovOpen}">${S.ovOpen ? "Hide overview" : "Full overview"}` +
    uiIcon('<path d="m4 6 4 4 4-4"/>') + `</button></div>` + (S.ovOpen ? overviewBody() : "");
  if (html !== ovHTML) el.innerHTML = ovHTML = html;
}

function overviewBody() {
  const files = SHOWN;
  const T = S.threshold;
  let adds = 0, dels = 0, focus = 0, focusFiles = 0, scored = 0;
  const viewed = FILES.filter(f => reviewState(f) === "done").length;
  for (const f of files) {
    adds += f.add;
    dels += f.del;
    focus += f.focus;
    if (f.focus) focusFiles++;
    scored += f.changed.length;
  }
  const ai = META.ai;
  // Only figures that say something: no count of no commits, and no card for AI scores there aren't (the foot says
  // where the scores come from). Each is a number and its name, and what else there is to say about it is its tooltip.
  const word = (n, one) => n === 1 ? one : one + "s";
  const kpis = [
    [fmt(files.length), FILES.length !== files.length ? `of ${plural(FILES.length, "file")}` : word(files.length, "file")],
    ...adds + dels ? [[countsHTML(adds, dels), word(adds + dels, "line")]] : [],
    [fmt(focus), word(focus, "focus line"), `${T} or more: ${share(focus, scored)} of the changed lines, in ${plural(focusFiles, "file")}`],
    ...COMMITS.length ? [[fmt(COMMITS.length), word(COMMITS.length, "commit")]] : [],
    [`${fmt(viewed)}/${fmt(FILES.length)}`, "viewed"],
    ...ai ? [[ai.cost != null ? "$" + ai.cost.toFixed(ai.cost < 0.1 ? 3 : 2) : "Cached", "AI scoring" + (ai.failed ? `, ${fmt(ai.failed)} failed` : ""), `${ai.model}, ${plural(ai.requests, "request")}`]] : [],
  ];
  const parts = [];
  parts.push(`<div class="ov-body"><div class="kpis">` + kpis.map(([v, l, tip]) =>
    `<div class="kpi"${tip ? ` title="${esc(tip)}"` : ""}><div class="v">${v}</div><div class="l">${esc(l)}</div></div>`).join("") + `</div><div class="cards">`);

  if (ai && ai.plan) {
    parts.push(`<div class="card plan wide"><h3>Review plan <small>${esc(ai.model)}</small></h3><p>${esc(ai.plan.overview || "")}</p>` +
      (ai.plan.plan && ai.plan.plan.length ? `<ol>${ai.plan.plan.map(s => `<li>${linkFiles(s)}</li>`).join("")}</ol>` : "") + `</div>`);
  }

  if (LENS) {
    const marked = [];
    for (const f of ORDER) for (const h of f.hunks) for (const l of h.lines) if (inLens(f, l)) marked.push({f, l});
    const shown = marked.slice(0, 12);
    parts.push(`<div class="card lens-card wide"><h3>${DOT} ${esc(LENS.name)} <small>${lensWhat()}</small></h3>` +
      (shown.length ? `<div class="list">` + shown.map(({f, l}) =>
        `<div role="button" tabindex="0" data-line="${f.i}:${l.hi}:${l.li}">${riskPill(l.s)}<div class="main-text"><div class="t1">${esc(f.name)}:${lineNumber(l)}` +
        ` <span class="muted small">${esc(f.dir)}</span></div><code class="t2">${esc(l.x.trim().slice(0, 140))}</code>` +
        (lensNote(f, l) ? `<div class="t2">${ticked(lensNote(f, l))}</div>` : "") + `</div></div>`).join("") + `</div>` : "") +
      (marked.length > shown.length ? `<p class="muted small">and ${plural(marked.length - shown.length, "more line")}; n and N step through them all.</p>` : "") +
      (!marked.length ? `<p class="muted small">${LENS.files.size ? "Whole files are marked; they're listed in the sidebar." : "No marked lines in the files shown."}</p>` : "") + `</div>`);
  }

  const start = files.filter(f => f.changed.length).sort((a, b) => ((b.risk ?? -1) - (a.risk ?? -1)) || (b.focus - a.focus)).slice(0, 7);
  parts.push(`<div class="card"><h3>Start here <small>most important files</small></h3><div class="list">` + start.map(f =>
    `<div role="button" tabindex="0" data-go="${f.i}">${riskPill(f.risk)}<div class="main-text"><div class="t1"><b>${esc(f.name)}</b> <span class="muted small">${esc(f.dir)}</span></div>` +
    `<div class="t2">${startLine(f)}</div></div></div>`).join("") + `</div></div>`);

  parts.push(`<div class="card"><h3>Line importance <small>${S.source === "heur" ? "heuristics" : S.source === "ai" ? "AI" : S.source === "blend" ? "blend" : HAS_AI ? "AI where scored" : "heuristics"}</small></h3>` +
    histogram(files) + `<div class="hist-note">${plural(focus, "line")} at ${T} or more, in ${plural(focusFiles, "file")}. Click a bar to move the threshold.</div></div>`);

  const hunks = [];
  for (const f of files) for (const h of fileOverview(f).hunks) hunks.push(h);
  hunks.sort((a, b) => b.top.s - a.top.s || b.count - a.count);
  if (hunks.length) {
    parts.push(`<div class="card"><h3>Hottest changes <small>top line of each hunk</small></h3><div class="list">` + hunks.slice(0, 8).map(x =>
      `<div role="button" tabindex="0" data-line="${x.f.i}:${x.top.hi}:${x.top.li}">${riskPill(x.top.s)}<div class="main-text"><div class="t1">${esc(x.f.name)}:${x.top.t === 2 ? x.top.o : x.top.n}` +
      ` <span class="muted small">${esc(hunkPlace(x.f, x.h))}</span></div><code class="t2">${esc(x.top.x.trim().slice(0, 140))}</code>` +
      (x.top.why ? `<div class="t2">${esc(x.top.why)}</div>` : "") + `</div></div>`).join("") + `</div></div>`);
  }

  const mods = new Map();
  for (const f of files) {
    const k = f.mod || "(root)";
    const m = mods.get(k) || {k, files: 0, add: 0, del: 0, focus: 0, max: -1};
    m.files++;
    m.add += f.add;
    m.del += f.del;
    m.focus += f.focus;
    m.max = Math.max(m.max, f.risk ?? -1);
    mods.set(k, m);
  }
  const modRows = [...mods.values()].sort((a, b) => b.max - a.max || b.focus - a.focus);
  if (modRows.length > 1) {
    parts.push(`<div class="card"><h3>Modules <small>click to filter</small></h3><table class="mods"><thead><tr><th>Module</th><th class="num">Files</th><th class="num">Lines</th><th class="num">Focus</th><th class="num">Top</th></tr></thead><tbody>` +
      modRows.map(m => `<tr data-mod="${esc(m.k)}" tabindex="0"><td class="nm">${esc(m.k)}</td><td class="num">${m.files}</td>` +
        `<td class="num">${countsHTML(m.add, m.del)}</td><td class="num">${fmt(m.focus)}</td><td class="num">${riskPill(m.max >= 0 ? m.max : null)}</td></tr>`).join("") + `</tbody></table></div>`);
  }

  const counts = COMMITS.map((c, k) => files.filter(f => f.commits.includes(k)).length);
  if (COMMITS.length > 1 && counts.some(Boolean)) {  // only the commits the files shown come from
    parts.push(`<div class="card"><h3>Commits <small>click to review one</small></h3><div class="list">` + COMMITS.map((c, k) => counts[k] ?
      `<div role="button" tabindex="0" data-commit="${k}"><code class="muted">${esc(c.short)}</code><div class="main-text"><div class="subj">${esc(c.subj)}</div>` +
      `<div class="t2">${plural(counts[k], "file")}${c.author ? " · " + esc(c.author) : ""}</div></div></div>` : "").join("") + `</div></div>`);
  }

  const sig = new Map();
  for (const f of files) for (const [name, count] of fileOverview(f).signals) sig.set(name, (sig.get(name) || 0) + count);
  if (sig.size) {
    parts.push(`<div class="card"><h3>Signals in focus lines <small>click to filter files</small></h3><div class="reasons">` +
      [...sig.entries()].sort((a, b) => b[1] - a[1]).map(([name, n]) =>
        `<button class="chip${(F.inc.sig || []).includes(name) ? " inc" : ""}" data-facet="sig" data-v="${esc(name)}"><span class="lb">${esc(cap(name))}</span><span class="n">${n}</span></button>`).join("") +
      `</div><p class="muted small" style="margin-top:8px">From the heuristics: what made a line score high. ${HAS_AI ? "AI scores add a reason on hover." : ""}</p></div>`);
  }

  parts.push(`</div></div>`);
  return parts.join("");
}

function linkFiles(text) {
  const names = new Map();
  for (const f of FILES) if (!names.has(f.name)) names.set(f.name, f);
  const found = [...names.keys()].filter(n => n.length > 3 && text.includes(n)).sort((a, b) => b.length - a.length);
  if (!found.length) return esc(text);
  const re = new RegExp(found.map(n => n.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")).join("|"), "g");
  let html = "", p = 0, m;
  while ((m = re.exec(text))) {
    const f = names.get(m[0]);
    html += esc(text.slice(p, m.index)) + `<a href="#file-${f.i}" data-go="${f.i}">${esc(m[0])}</a>`;
    p = m.index + m[0].length;
  }
  return html + esc(text.slice(p));
}

// ---------------------------------------------------------------------------------------------------------------
// Header and footer

function renderHeader() {
  const pr = META.pr;
  $("#title").innerHTML = esc(META.title) + (pr ? ` <span class="pr-num">#${pr.number}</span>` : "");
  const sub = [];
  if (pr) {
    const state = pr.draft ? "draft" : String(pr.state || "").toLowerCase();
    sub.push(`<span class="pill ${esc(state)}">${esc(cap(state || "open"))}</span>`, esc(META.subtitle));
  } else {
    sub.push(esc(META.subtitle || META.label));
  }
  $("#subtitle").innerHTML = sub.join("");
  $("#github-link").hidden = !(pr && pr.url);
  if (pr && pr.url) $("#github-link").href = onGitHub(pr.url);
  const adds = FILES.reduce((n, f) => n + f.add, 0), dels = FILES.reduce((n, f) => n + f.del, 0);
  $("#stats").innerHTML = `${plural(FILES.length, "file")} ${countsHTML(adds, dels)}`;
  const badge = $("#ai-badge");
  badge.hidden = !META.ai;
  if (META.ai) {
    badge.textContent = `AI · ${META.ai.model.replace(/^claude-/, "")}`;
    badge.title = `Line scores from ${META.ai.model}` + (META.ai.effort ? ` (effort ${META.ai.effort})` : "") +
      (META.ai.cost != null ? `, $${META.ai.cost.toFixed(META.ai.cost < 0.1 ? 3 : 2)}` : "");
  }
  $("#foot").innerHTML = `Made by review-lens ${esc(META.version)}, ${esc(new Date(META.generated).toLocaleString(undefined, {dateStyle: "medium", timeStyle: "short"}))}` +
    (META.head ? ` · ${esc(META.base ? META.base.slice(0, 10) + ".." : "")}${esc(META.head.slice(0, 10))}` : "") +
    ` · ${META.ai ? "scores" : `<span title="Run review-lens with --ai or --jev to add AI line scores">heuristic scores</span>`} say how carefully to read a line, not whether it is wrong`;
}

// ---------------------------------------------------------------------------------------------------------------
// The checks on the pull request's commit: a button in the top bar says how they went, and its menu has a row for each

let CHECKS = null;  // {list, fetched, error}, once the server has read them on GitHub
let checkRows = [];  // the order of the menu's rows
const RING = '<circle cx="8" cy="8" r="6.25"/>';
// The groups they count in, as the menu lists them, each with GitHub's words for a state and the page's.
const CHECK_GROUPS = [
  {name: "failed", icon: RING + '<path d="m5.75 5.75 4.5 4.5M10.25 5.75l-4.5 4.5"/>', says: {failure: ["Failed", "after"], error: ["Failed"],
    timed_out: ["Timed out", "after"], startup_failure: ["Didn't start"], action_required: ["Needs action"]}},
  {name: "cancelled", icon: RING + '<path d="M5.25 8h5.5"/>', says: {cancelled: ["Cancelled"], stale: ["Went stale"]}},
  {name: "running", icon: '<path d="M8 1.75A6.25 6.25 0 1 1 1.75 8"/>', says: {in_progress: ["Running", "for"]}},
  {name: "queued", icon: RING + '<path d="M8 4.75V8l2.25 1.5"/>', says: {}},
  {name: "passed", icon: RING + '<path d="m5.25 8.25 2 2 3.5-4.25"/>', says: {success: ["Passed", "in"]}},
  {name: "skipped", icon: RING + '<path d="m3.75 12.25 8.5-8.5"/>', says: {skipped: ["Skipped"], neutral: ["Neutral"]}},
];
// Any other state, such as waiting or pending, is one that's still to start.
const checkGroup = c => CHECK_GROUPS.find(g => g.says[c.state]) || CHECK_GROUPS.find(g => g.name === "queued");
const checkName = c => (c.workflow ? c.workflow + " / " : "") + c.name;
const checkCounts = () => CHECK_GROUPS.map(g => ({...g, list: CHECKS ? CHECKS.list.filter(c => checkGroup(c) === g) : []})).filter(g => g.list.length);
const checksSaid = counts => counts.map(g => `${g.list.length} ${g.name}`).join(", ");

function checkSaid(c) {
  const [word, lead] = checkGroup(c).says[c.state] || [c.state.charAt(0).toUpperCase() + c.state.slice(1).replaceAll("_", " ")];
  const s = lead && c.started ? Math.round((c.ended || Date.now() / 1000) - c.started) : 0;
  return s <= 0 ? word : `${word} ${lead} ` + (s < 60 ? `${s}s` : s < 3600 ? `${Math.floor(s / 60)}m` : `${Math.floor(s / 3600)}h ${Math.floor(s % 3600 / 60)}m`);
}

function renderChecks() {
  const button = $("#checks-btn"), menu = $("#checks-menu"), open = menu.matches(":popover-open");
  const list = CHECKS ? CHECKS.list : [], counts = checkCounts(), said = checksSaid(counts);
  button.hidden = !list.length && !(CHECKS && CHECKS.error);
  if (button.hidden) { if (open) menu.hidePopover(); return; }
  // A failure is said at once, and a cancelled check when no other is still to finish.
  const first = ["failed", "running", "queued", "cancelled", "passed", "skipped"].map(name => counts.find(g => g.name === name)).find(Boolean);
  button.dataset.check = first ? first.name : "unknown";
  button.title = `Checks on GitHub: ${said || "they couldn't be read"}`;
  button.innerHTML = uiIcon(first ? first.icon : RING + '<path d="M8 4.75v4M8 11.2v.01"/>') + `<span class="lbl">${!first ? "Checks unknown"
    : /failed|cancelled/.test(first.name) ? `${plural(first.list.length, "check")} ${first.name}` : `Checks ${first.name}`}</span>`;
  // The menu opens with what failed at its top. While it's open each check keeps its row.
  const key = c => [c.workflow, c.name, c.event].join("\n"), order = open ? checkRows : [];
  const place = c => { const at = order.indexOf(key(c)); return at < 0 ? order.length : at; };
  const rows = counts.flatMap(g => g.list.map(c => ({c, g})).sort((a, b) => checkName(a.c).localeCompare(checkName(b.c))))
    .sort((a, b) => place(a.c) - place(b.c));
  checkRows = rows.map(({c}) => key(c));
  // What set a workflow off tells two rows apart when it ran for more than one thing.
  const events = new Set(list.map(c => c.event).filter(Boolean)).size > 1;
  const html = `<div class="checks-head">${said ? `<b>${said}</b>` : ""}${readFrom(CHECKS)}` +
    `<a class="link out" href="${esc(onGitHub(META.pr.url + "/checks"))}" target="_blank" rel="noopener">GitHub${OUT}</a></div>` + rows.map(({c, g}) => {
    const body = uiIcon(g.icon) + `<span class="nm">${c.workflow ? `<span>${esc(c.workflow)} /</span> ` : ""}<b>${esc(c.name)}</b>` +
      (events && c.event ? ` <span>(${esc(c.event)})</span>` : "") + (c.note ? `<span class="said">${esc(c.note)}</span>` : "") + `</span><span class="said">${esc(checkSaid(c))}</span>`;
    return c.url ? `<a class="check" data-check="${g.name}" href="${esc(c.url)}" target="_blank" rel="noopener">${body}</a>` : `<div class="check" data-check="${g.name}">${body}</div>`;
  }).join("");
  if (html === menu._html) return;
  const at = $$("a", menu).indexOf(document.activeElement);
  menu._html = html;
  menu.innerHTML = html;
  if (at >= 0) $$("a", menu)[at]?.focus();
}

const THEMES = ["auto", "light", "dark"];
function applyTheme() {
  const root = document.documentElement, was = root.dataset.theme || "auto";
  if (S.theme === "auto") root.removeAttribute("data-theme");
  else root.setAttribute("data-theme", S.theme);
  for (const button of $$("#theme-seg button")) {
    button.classList.toggle("on", button.dataset.v === S.theme);
    button.setAttribute("aria-pressed", button.dataset.v === S.theme);
  }
  if (!FIRST && was !== S.theme) standStill();
}

// Another theme shows on the whole page at once: controls that fade from colour to colour would follow it one by one.
function standStill() {
  for (const fade of document.getAnimations()) if (fade instanceof CSSTransition) fade.finish();
}

function setTheme(theme) {
  S.theme = theme;
  applyTheme();
  saveSoon();
  setTimeout(drawRail, 30);
}

function applyViewClasses() {
  const b = document.body.classList;
  // These change the height of rows, so the line the reader is at is kept in place.
  const rows = Object.entries({wrap: !!S.wrap, split: S.view === "split", "show-scores": !!S.nums});
  const show = () => { for (const [name, on] of rows) b.toggle(name, on); };
  if (FIRST || rows.every(([name, on]) => b.contains(name) === on)) show(); else keepAnchor(show, true);
  b.toggle("heat-full", S.heat === "full");
  b.toggle("heat-off", S.heat === "off");
  $("#wrap-btn").classList.toggle("on", !!S.wrap);
  $("#nums-btn").classList.toggle("on", !!S.nums);
  $("#fold-btn").classList.toggle("on", !!S.fold);
  $("#imports-btn").classList.toggle("on", !!S.hideImports);
  $("#whitespace-btn").classList.toggle("on", !!S.hideWhitespace);
  $("#invisibles-btn").classList.toggle("on", !!S.showWhitespace);
  for (const button of $$("#display-menu [data-shortcut]")) {
    button.classList.toggle("on", $("#" + button.dataset.shortcut).classList.contains("on"));
  }
  for (const button of $$("#toolbar .tog")) button.setAttribute("aria-pressed", button.classList.contains("on"));
  for (const [id, value] of [["view", S.view], ["source", S.source], ["heat", S.heat]]) for (const button of $$(`#${id}-seg button`)) {
    button.classList.toggle("on", button.dataset.v === value);
    button.setAttribute("aria-pressed", button.dataset.v === value);
  }
  showThreshold();
  $("#group-by").value = S.group;
  $("#sort-by").value = S.sort;
  $("#only-focus").checked = !!S.onlyFocus;
  $("#hide-reviewed").checked = !!S.hideViewed;
  document.documentElement.style.setProperty("--side-w", clamp(S.sideW, 220, 640) + "px");
}

// The slider, its number, and its track, which is grey as far as the lines don't count.
function showThreshold() {
  const slider = $("#threshold");
  slider.value = S.threshold;
  slider.style.setProperty("--at", S.threshold / 100);
  $("#threshold-out").textContent = S.threshold;
}

// A menu opens below its button, inside the window. It's placed before it's first painted: its toggle event can come later.
function dropBelow(menu, button) {
  menu.addEventListener("beforetoggle", e => {
    if (e.newState === "open") requestAnimationFrame(() => {
      const rect = button.getBoundingClientRect();
      menu.style.top = rect.bottom + 5 + "px";
      menu.style.left = clamp(rect.left, 8, innerWidth - menu.offsetWidth - 8) + "px";
    });
  });
}

function buildControls() {
  // A wide window has shortcuts to three of the display settings. The menu always has the complete set.
  const menu = $("#display-menu");
  for (const shortcut of $$(".quick-display .tog")) {
    const copy = shortcut.cloneNode(true);
    copy.dataset.shortcut = shortcut.id;
    copy.removeAttribute("id");
    $("#heat-group").before(copy);
  }
  dropBelow(menu, $("#display-btn"));
  dropBelow($("#checks-menu"), $("#checks-btn"));
  $("#checks-menu").addEventListener("beforetoggle", e => { if (e.newState === "open") renderChecks(); });
  const src = [["auto", "Auto", "AI where scored, heuristics elsewhere"], ["ai", "AI", "Only the model's scores"],
    ["heur", "Heuristics", "Pattern-based scores"], ["blend", "Blend", "65% AI and 35% heuristics"]];
  $("#source-seg").innerHTML = src.map(([v, l, t]) =>
    `<button data-v="${v}" title="${t}"${!HAS_AI && v !== "heur" ? " disabled" : ""}>${l}</button>`).join("");
  // Without AI scores there is nothing to switch between; the foot says how to add them.
  $("#source-group").hidden = !HAS_AI;
  $("#view-seg").innerHTML =
    `<button data-v="unified" title="Unified view (s)">${uiIcon('<rect x="2.5" y="2.5" width="11" height="11" rx="1.5"/><path d="M5 6h6M5 8.5h6M5 11h4"/>')}<span class="lbl">Unified</span></button>` +
    `<button data-v="split" title="Side by side (s)">${uiIcon('<rect x="2.5" y="2.5" width="11" height="11" rx="1.5"/><path d="M8 2.5v11"/>')}<span class="lbl">Split</span></button>`;
  // The keys by what they're for. A key that can't do anything on this page, such as the score source without AI
  // scores, isn't listed.
  const groups = [
    ["Move", [["j / k", "Next / previous file"], ["n / N", "Next / previous focus line or mark"], ["g", "Back to the top"],
      ["b", "Show the file list"], ["o", "Collapse or expand the file"], ["O", "Collapse or expand all"]]],
    ["Filter and search", [["/", "Search the code"], ["Enter / ⇧ Enter", "Next / previous match"], ["p", "Filter files by path"],
      ["F", "Filters"], ["X", "Clear all filters and the search"], ["x", "Hide the marked lines; the chat keeps them"]]],
    ["View", [["[ / ]", "Focus threshold down / up"], ["f", "Fold quiet lines"], ["i", "Hide imports"],
      ...(HAS_AI ? [["a", "Score source"]] : []), ["h", "Heat: strip, lines or off"], ["s", "Unified / split"], ["w", "Wrap lines"],
      ["#", "Show scores"], ["t", "Theme"], ["V", "Visual overviews"], ...(FILES.length > 1 ? [["M", "Change map"]] : [])]],
    ["Review", [["r", "Mark viewed, go to next"], ["l", "Toggle Review later"], ["m", "Note on the selected line"],
      ...(symbols ? [["F12", "Inspect symbols (or ⌘-click a name)"]] : []),
      ...(META.comparison ? [] : [["c", !HOST ? "Chat: bring in an agent" : HOST.jev ? "Chat with the agent and Jev" : "Chat with the agent"]]), ["Esc", "Close, clear the selection"], ["?", "This help"]]],
  ];
  // The file list has a key where it isn't there all the time.
  $("#help-grid").innerHTML = groups.map(([title, keys]) => `<section class="help-group"><h3>${title}</h3>` +
    keys.map(([k, d]) => `<div${k === "b" ? ' class="narrow-row"' : ""}><span>${esc(d)}</span><span class="keys">${k.split(" / ").map(x => `<kbd>${esc(x)}</kbd>`).join("")}</span></div>`).join("") +
    `</section>`).join("");
  if (HOST) $("#help-foot").textContent += " In the chat, Enter sends and Shift+Enter starts a new line.";
  $("#path-filter").value = F.path || "";
  // The example takes this change's commonest folder name and extension.
  const commonest = xs => [...xs.reduce((m, x) => m.set(x, (m.get(x) || 0) + 1), new Map())].sort((a, b) => b[1] - a[1])[0]?.[0];
  const dir = commonest(FILES.filter(f => f.dir).map(f => f.dir.split("/").at(-2)));
  const ext = commonest(FILES.filter(f => f.ext).map(f => f.ext));
  $("#path-filter").placeholder = `Filter files: ${dir || "src"}  ${ext ? "*." + ext : "*.md"}  !test`;
}

// ---------------------------------------------------------------------------------------------------------------
// Where the reader is

let CUR_FILE = null, fileJump = null;
const changeMap = createChangeMap({$, esc, plural, pathHTML, pathTerms, goFile, currentFile, typeOf, status: STATUS,
  tokens: (text, lang, state) => tokenize(text, LANGDEF[lang], state),
  visuals: createVisualOverview({$, esc, fmt, plural, share, uiIcon, pathHTML, countsHTML, byPath, changeRowsHTML, contentLines,
    commits: COMMITS, files: FILES, threshold: () => S.threshold, version: () => scoreVersion, goFile, revealLine})});

function currentFile() {
  if (CUR_FILE && CUR_FILE.pos != null && ORDER[CUR_FILE.pos] === CUR_FILE) return CUR_FILE;
  return ORDER[0] || null;
}

function updateCurrentFromScroll() {
  positionCards();
  const y = mainEl.scrollTop + toolbarHeight() + 8;
  // A short card at the end cannot reach the top. Keep a direct jump selected until the reader scrolls.
  if (fileJump && (fileJump.y !== mainEl.scrollTop || ORDER[fileJump.f.pos] !== fileJump.f)) fileJump = null;
  if (CURSOR && !cursorOnScreen()) clearCursor();
  const found = Math.max(0, fileAt(y - filesEl.offsetTop - 4));
  const f = CURSOR?.f || fileJump?.f || ORDER[found] || null;
  // Where rows wrap, another width moves the lines in the file too.
  readingAnchor = f && y >= filesEl.offsetTop + 4 ? {f, offset: mainEl.scrollTop + toolbarHeight() - fileTop(f),
    at: S.wrap || S.view === "split" ? readingRow(f) : null} : null;
  if (f === CUR_FILE) return;
  if (CUR_FILE) CARDS.get(CUR_FILE.i)?.el.classList.remove("cur");
  CUR_FILE = f;
  changeMap.mark(f);
  if (f) getCard(f).el.classList.add("cur");
  highlightTree();
  scrollTreeToCurrent();
}

// On phones the toolbar scrolls away with the page, so nothing sits above the file headers.
function toolbarHeight() {
  const tb = $("#toolbar");
  return getComputedStyle(tb).position === "sticky" ? tb.offsetHeight : 0;
}

// A toolbar button's word, beside its icon. A longer word may no longer fit the row.
function setLabel(button, text) {
  const label = $(".lbl", button);
  if (label.textContent === text) return;
  label.textContent = text;
  fitToolbar(true);
}

// The toolbar keeps to one row: short of room its buttons drop their words and keep their icons, then the slider
// and the search box narrow, and only then does it wrap.
let toolbarWidth = -1;
function fitToolbar(force) {
  const tb = $("#toolbar"), width = tb.clientWidth;
  // The lens and update bars are rows of their own, under the toolbar's.
  const row = [...tb.children].filter(el => !el.hidden && !el.matches("#lens-bar, #update-bar"));
  const oneRow = () => Math.max(...row.map(el => el.offsetTop)) < Math.min(...row.map(el => el.offsetTop + el.offsetHeight));
  // Called as the toolbar resizes: a new width, or the same one with contents that no longer fit.
  if (!force && width === toolbarWidth && oneRow()) return;
  toolbarWidth = width;
  tb.classList.remove("compact", "tight", "mini");
  for (const step of ["compact", "tight", "mini"]) {
    if (oneRow()) break;
    tb.classList.add(step);
  }
  $("#code-search").placeholder = tb.classList.contains("tight") ? "Search" : "Search code";
  $("#code-search").title = "Search code or /regex/ (/)";
}

// The sticky card headers sit below the toolbar. Set on the scroller they're in, as a change restyles all it holds,
// and only when it changes.
function setToolbarHeight() {
  const h = toolbarHeight() + "px";
  if (mainEl.style.getPropertyValue("--tb-h") !== h) mainEl.style.setProperty("--tb-h", h);
}

function scrollToCard(f, smooth) {
  mainEl.scrollTo({top: fileTop(f) - toolbarHeight() - 4, behavior: smooth ? "smooth" : "auto"});
}

const isHidden = f => f.pos == null || ORDER[f.pos] !== f;
// A file that the filters or the marks leave out can still be asked for: what hides it goes when the reader says so.
function offerHidden(f, go) {
  const marks = !!(LENS && LENS.only && !lensFile(f));
  toast(`${f.name} is hidden by the ${marks ? "marks" : "filters"}`, "Show it", () => {
    if (marks) { LENS.only = false; setLens(LENS); }
    if (isHidden(f)) clearAllFilters();
    go();
  });
}

function goFile(f, opts = {}) {
  if (!f) return;
  if (isHidden(f)) { offerHidden(f, () => goFile(f, opts)); return; }
  const c = getCard(f);
  if (c.collapsed && opts.expand !== false) setCollapsed(f, false);
  scrollToCard(f);
  renderNear();
  scrollToCard(f);
  clearCursor();
  fileJump = {f, y: mainEl.scrollTop};
  updateCurrentFromScroll();
  if (window.innerWidth <= 900) document.body.classList.remove("side-open");
}

let CURSOR = null;  // {f, hi, li}

function clearCursor() {
  const had = CURSOR;
  CURSOR = null;
  markCursor();  // also a row outside the hunks, which CURSOR has no name for (revealContext)
  if (had) renderFocusNav();
}

// The row the reader is at says so to a screen reader too. It isn't marked with .cur, as the current file is: the style
// for what's in the row would then be worked out for every line of a card whenever another file becomes the current one.
const markRow = row => row.setAttribute("aria-current", "true");

function markCursor() {
  for (const el of $$(":is(.r, .r2)[aria-current]", filesEl)) el.removeAttribute("aria-current");
  if (!CURSOR) return;
  const c = CARDS.get(CURSOR.f.i);
  if (!c || !c.rendered) return;
  const im = $(`.im[data-k="${CURSOR.hi}:${CURSOR.li}"]`, c.inner);
  if (im) markRow(im.closest(".r, .r2"));
}

function revealLine(f, hi, li, smooth) {
  if (isHidden(f)) { offerHidden(f, () => revealLine(f, hi, li, smooth)); return false; }
  const c = getCard(f);
  if (c.collapsed) setCollapsed(f, false);
  if (f.big && !c.bigOK) { c.bigOK = true; }
  if (!c.rendered) renderCard(f);
  if (f.hunks[hi] && !hunkShown(f, hi)) {  // a hunk folding left out
    if (!FOLDOPEN.has(f.i)) FOLDOPEN.set(f.i, new Set());
    FOLDOPEN.get(f.i).add("h" + hi);
    renderCard(f);
  }
  // Until the line is there: one fold can hold another, as quiet lines do whitespace, and in split view two can span it.
  const at = `.im[data-k="${hi}:${li}"]`, over = x => x.hi === hi && li >= x.from && li <= x.to;
  for (let fold; !$(at, c.inner) && (fold = (FOLDS.get(f.i) || []).find(over));) {
    if (!FOLDOPEN.has(f.i)) FOLDOPEN.set(f.i, new Set());
    FOLDOPEN.get(f.i).add(fold.key);
    renderCard(f);
  }
  mountCard(f);
  measureCards();
  fileJump = null;
  CURSOR = {f, hi, li};
  markCursor();
  const im = $(at, c.inner);
  if (!im) return false;
  scrollToRow(im.closest(".r, .r2"), smooth);
  updateCurrentFromScroll();
  renderFocusNav();
  return true;
}

// A third of the way down the window, so what comes before the row shows too.
function scrollToRow(row, smooth) {
  const rect = row.getBoundingClientRect(), mr = mainEl.getBoundingClientRect();
  const target = mainEl.scrollTop + rect.top - mr.top - mainEl.clientHeight * 0.35;
  mainEl.scrollTo({top: Math.max(0, target), behavior: smooth ? "smooth" : "auto"});
  renderNear();
}

// Shows a line of the new file that is in none of the hunks, opening the lines between them as far as it, from the
// nearer end. Gives its row, or null when the page doesn't have the file's text or the file no such line.
function openContext(f, n) {
  if (ORDER[f.pos] !== f || f.content == null || !f.hunks.length) return null;
  const all = gaps(f), g = all.findIndex(x => n >= x.from && n <= x.to), next = Math.min(g, f.hunks.length - 1);
  if (g < 0) return null;
  const c = getCard(f), ex = EXP.get(f.i) || {}, [down, up] = ex[g] || [0, 0];
  if (c.collapsed) setCollapsed(f, false);
  c.bigOK = true;
  if (!hunkShown(f, next)) {  // the lines before a hunk show with it
    if (!FOLDOPEN.has(f.i)) FOLDOPEN.set(f.i, new Set());
    FOLDOPEN.get(f.i).add("h" + next);
  }
  const below = n - all[g].from + 3, above = all[g].to - n + 3, cut = g > 0 && g === next && !hunkShown(f, g - 1);
  ex[g] = below < above && !cut ? [Math.max(down, below), up] : [down, Math.max(up, above)];
  EXP.set(f.i, ex);
  renderCard(f);
  measureCards();
  return $(`.ln[data-nk="n${n}"]`, c.inner)?.closest(".r, .r2") || null;
}

// Goes to such a line. False when there is none.
function revealContext(f, n) {
  const row = openContext(f, n);
  if (!row) return false;
  clearCursor();
  scrollToRow(row);
  markRow(row);
  fileJump = {f, y: mainEl.scrollTop};
  updateCurrentFromScroll();
  return true;
}

// Focus changes: runs of focus lines close together count as one stop.
let FOCUS = null;

function fileFocusStops(f) {
  // Filtering and sorting change which stops are listed, not which lines in a file matter. Keep that expensive
  // scan until scores change. Marked sets remain uncached because agent scripts may edit their maps in place.
  if (!LENS && f._focusVersion === scoreVersion) return f._focusStops;
  const stops = [];
  let offset = 2;
  for (const h of f.hunks) {
    let last = -10;
    for (const l of h.lines) {
      if (!isHot(f, l)) continue;
      const s = l.s ?? 0;
      if (l.li - last > 3) stops.push({f, hi: l.hi, li: l.li, s, len: 1, lens: !!LENS, offset: offset + l.li});
      else { const stop = stops[stops.length - 1]; stop.len++; stop.s = Math.max(stop.s, s); }
      last = l.li;
    }
    offset += h.lines.length + 1;
  }
  if (!LENS) { f._focusVersion = scoreVersion; f._focusStops = stops; }
  return stops;
}

function focusStops() {
  if (FOCUS) return FOCUS;
  FOCUS = [];
  for (const f of ORDER) for (const stop of fileFocusStops(f)) FOCUS.push(stop);
  return FOCUS;
}

// With a lens, n and N step through its marks instead of the focus lines.
function renderFocusNav() {
  const stops = focusStops(), n = stops.length;
  const k = CURSOR ? stops.findIndex(s => s.f === CURSOR.f && s.hi === CURSOR.hi && s.li === CURSOR.li) : -1;
  const pos = $("#focus-pos");
  const refit = pos.parentElement.hidden !== (n === 0);
  pos.textContent = k < 0 ? plural(n, "stop") : `Stop ${fmt(k + 1)} of ${fmt(n)}`;
  pos.style.minWidth = (5.5 + 2 * fmt(n).length) + "ch";
  pos.parentElement.hidden = !n;
  fitToolbar(refit);
  setLabel($("#next-focus"), LENS ? "Next mark" : "Next focus");
  $("#next-focus").title = LENS ? "Next marked line (n)" : "Next focus line (n)";
  $("#prev-focus").title = LENS ? "Previous marked line (N)" : "Previous focus line (N)";
}

function cursorOnScreen() {
  if (!CURSOR || ORDER[CURSOR.f.pos] !== CURSOR.f) return false;
  const c = CARDS.get(CURSOR.f.i);
  const im = c && c.rendered && $(`.im[data-k="${CURSOR.hi}:${CURSOR.li}"]`, c.inner);
  if (!im) return false;
  const r = im.getBoundingClientRect(), m = mainEl.getBoundingClientRect();
  return r.bottom > m.top + toolbarHeight() && r.top < m.bottom;
}

// Just under the header of the file the reader is in, which stays at the top of the window.
const readingTop = () => mainEl.getBoundingClientRect().top + toolbarHeight() + 52;

// The first row of file f from there on. Above it there may be a hunk's header, a fold, a note or a preview. A block of
// rows off the screen isn't laid out until something asks where one of them is, so the block is found first.
function topRow(f, rows) {
  const c = CARDS.get(f.i), y = readingTop();
  const from = all => {
    let lo = 0, hi = all.length;
    while (lo < hi) {
      const mid = (lo + hi) >> 1;
      if (all[mid].getBoundingClientRect().bottom <= y) lo = mid + 1;
      else hi = mid;
    }
    return all.slice(lo);
  };
  if (!c || !c.rendered) return null;
  for (const part of from([...c.inner.children].filter(el => el.matches(".row-block, .r, .r2")))) {
    const row = part.matches(rows) ? part : from($$(rows, part))[0];
    if (row) return row;
  }
  return null;
}

// Where the reader is, as [file position, hunk, line]: the selected line if it is on screen, else the top row. A fourth
// number, above 0, says that they haven't come to that row yet.
function readingKey() {
  if (cursorOnScreen()) return [CURSOR.f.pos, CURSOR.hi, CURSOR.li, 0];
  const f = currentFile(), row = f && topRow(f, ".r[data-k], .r2[data-k]");
  if (row) return [f.pos, ...row.dataset.k.split(":").map(Number), row.getBoundingClientRect().top > readingTop() ? 0.5 : 0];
  // They're past its last row, or it isn't drawn.
  return [f ? f.pos : 0, f && CARDS.get(f.i)?.rendered ? Infinity : -1, -1, 0];
}

function stepFocus(dir) {
  const stops = focusStops();
  if (!stops.length) { toast(LENS ? "No marked lines in the files shown" : `No lines at ${S.threshold} or more`); return; }
  const [pos, hi, li, ahead] = readingKey();
  const cmp = s => (s.f.pos - pos) || (s.hi - hi) || (s.li - li + ahead);
  let k = -1;
  if (dir > 0) {
    k = stops.findIndex(s => cmp(s) > 0);
    if (k < 0) k = 0;
  } else {
    for (let q = stops.length - 1; q >= 0; q--) if (cmp(stops[q]) < 0) { k = q; break; }
    if (k < 0) k = stops.length - 1;
  }
  const s = stops[k];
  revealLine(s.f, s.hi, s.li, false);
}

function stepHit(dir) {
  if (!HITLIST.length) return;
  const prev = HCUR >= 0 ? HITLIST[HCUR].f : null;
  HCUR = HCUR < 0 ? (dir > 0 ? 0 : HITLIST.length - 1) : (HCUR + dir + HITLIST.length) % HITLIST.length;
  const h = HITLIST[HCUR];
  if (prev && prev !== h.f && getCard(prev).rendered) renderCard(prev);
  if (getCard(h.f).rendered) renderCard(h.f);
  revealLine(h.f, h.hi, h.li, false);
  showHits();
}

// ---------------------------------------------------------------------------------------------------------------
// The rail: focus lines across the whole change, at a glance

const rail = $("#rail"), canvas = $("#rail-canvas"), railView = $("#rail-view");
let RAIL = {marks: [], starts: [], total: 1}, railPaint = null;

function railModel() {
  const focus = focusStops();
  if (RAIL.order === ORDER && RAIL.focus === focus) return;
  const starts = [], marks = [];
  let total = 0;
  for (const f of ORDER) {
    starts.push(total);
    total += f.weight;
  }
  total = Math.max(1, total);
  for (const s of focus) {
    marks.push({y: (starts[s.f.pos] + s.offset) / total, h: s.len / total, s: s.s, stop: s});
  }
  RAIL = {marks, starts, total, order: ORDER, focus, paintMarks: marks.slice().sort((a, b) => a.s - b.s)};
}

function drawRail() {
  const dpr = window.devicePixelRatio || 1;
  const w = rail.clientWidth, h = rail.clientHeight;
  if (!w || !h) return;
  const css = getComputedStyle(document.documentElement);
  const lineColor = css.getPropertyValue("--line2").trim() || "#ddd";
  const colors = {};
  for (let k = 3; k <= 9; k++) colors[k] = css.getPropertyValue("--h" + k).trim();
  const lensColor = css.getPropertyValue("--lens").trim();
  const palette = [lineColor, lensColor, ...Object.values(colors)].join("|");
  if (railPaint && railPaint.model === RAIL && railPaint.w === w && railPaint.h === h &&
      railPaint.dpr === dpr && railPaint.palette === palette) { updateRailView(); return; }
  railPaint = {model: RAIL, w, h, dpr, palette};
  const width = Math.round(w * dpr), height = Math.round(h * dpr);
  if (canvas.width !== width) canvas.width = width;
  if (canvas.height !== height) canvas.height = height;
  const ctx = canvas.getContext("2d");
  ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
  ctx.clearRect(0, 0, w, h);
  ctx.fillStyle = lineColor;
  for (const st of RAIL.starts) ctx.fillRect(0, Math.floor(st / RAIL.total * h), w, 1);
  let color = lineColor;
  for (const m of RAIL.paintMarks) {
    const next = m.stop.lens ? lensColor : colors[Math.max(3, bucket(m.s))];
    if (next !== color) ctx.fillStyle = color = next;
    ctx.fillRect(2, Math.floor(m.y * h), w - 4, Math.max(3, Math.round(m.h * h)));
  }
  updateRailView();
}
const drawRailSoon = debounce(drawRail, 60);

function updateRailView() {
  if (!ORDER.length) { railView.hidden = true; return; }
  railView.hidden = false;
  positionCards();
  const origin = filesEl.offsetTop + 4;
  const pos = y => {
    const k = Math.max(0, fileAt(y - origin));
    const f = ORDER[k];
    const frac = clamp((y - origin - cardOffsets[k]) / Math.max(1, cardHeight(f)), 0, 1);
    const w = isCollapsed(f) ? 2 : f.weight;
    return (RAIL.starts[k] + frac * w) / RAIL.total;
  };
  const top = pos(mainEl.scrollTop), bottom = pos(mainEl.scrollTop + mainEl.clientHeight);
  const h = rail.clientHeight;
  railView.style.top = Math.floor(top * h) + "px";
  railView.style.height = Math.max(4, Math.ceil((bottom - top) * h)) + "px";
}

rail.addEventListener("click", e => {
  const r = rail.getBoundingClientRect();
  const y = (e.clientY - r.top) / r.height;
  let best = null, bestD = 8 / r.height;
  for (const m of RAIL.marks) {
    const d = Math.abs(m.y - y);
    if (d < bestD) { best = m; bestD = d; }
  }
  if (best) {
    revealLine(best.stop.f, best.stop.hi, best.stop.li, false);
    return;
  }
  const units = y * RAIL.total;
  let k = 0;
  while (k + 1 < RAIL.starts.length && RAIL.starts[k + 1] <= units) k++;
  if (ORDER[k]) goFile(ORDER[k]);
});

rail.addEventListener("mousemove", e => {
  const r = rail.getBoundingClientRect();
  const y = (e.clientY - r.top) / r.height;
  const units = y * RAIL.total;
  let k = 0;
  while (k + 1 < RAIL.starts.length && RAIL.starts[k + 1] <= units) k++;
  const f = ORDER[k];
  // The bar says what it is, under the file at the pointer.
  showTip((f ? `<b>${esc(f.name)}</b><div class="rs">${esc(f.dir)}</div>${f.focus ? `<div>${plural(f.focus, "focus line")}</div>` : ""}` : "") +
    `<div class="rs">The whole change, top to bottom: marks are focus lines, the box is what's on screen. Click to jump.</div>`, e.clientX - 280, e.clientY + 12);
});
rail.addEventListener("mouseleave", hideTip);

// ---------------------------------------------------------------------------------------------------------------
// Tooltips

const tip = $("#tip");
let tipGone = 0;  // when the last one went
// The first one comes in; one that follows another at once is just there.
function drawTip(html, isHint = false) {
  raise(tip);
  tip.innerHTML = html;
  if (tip.hidden) tip.classList.toggle("warm", Date.now() - tipGone < 600);
  tip.classList.toggle("hint", isHint);
  tip.hidden = false;
}
function showTip(html, x, y) {
  drawTip(html);
  const w = tip.offsetWidth, h = tip.offsetHeight;
  tip.style.left = clamp(x, 8, window.innerWidth - w - 8) + "px";
  tip.style.top = (y + h > window.innerHeight - 8 ? y - h - 24 : y) + "px";
}
function hideTip() {
  if (tip.hidden) return;
  tip.hidden = true;
  tipGone = Date.now();
}
// Beside an element rather than at the pointer, so a card stays put while the pointer moves over its row.
function showTipBeside(html, el) {
  const r = el.getBoundingClientRect();
  drawTip(html);
  const w = tip.offsetWidth, h = tip.offsetHeight;
  if (r.right + 10 + w <= window.innerWidth - 8) {
    tip.style.left = r.right + 10 + "px";
    tip.style.top = clamp(r.top, 8, window.innerHeight - h - 8) + "px";
  } else {
    tip.style.left = clamp(r.left, 8, window.innerWidth - w - 8) + "px";
    tip.style.top = (r.bottom + 8 + h <= window.innerHeight - 8 ? r.bottom + 8 : Math.max(8, r.top - h - 8)) + "px";
  }
}

// Titles show as tooltips of our own, under their control: soon after the pointer stops, and at once while it moves on
// to the next control, where the browser's wait a second or so each time. While one shows, its title is set aside so
// the browser's doesn't show as well. A shortcut at its end, as in "(f)" or "([ and ])", shows as keys. Rows in the
// file list and the paths of cards keep the browser's: the pointer passes over them all the time.
const hint = {el: null, timer: 0, shown: false, warm: 0};
const HINT_SKIP = ".tr, .fh .path, #rail";
function hintTarget(t) {
  const el = t.closest("[title], [data-title]");
  return el && !el.closest(HINT_SKIP) ? el : null;
}
function hintHTML(text) {
  const keys = text.match(/\s*\(([^\s(),]+(?:(?:, | and )[^\s(),]+)*)\)$/);
  const body = keys ? text.slice(0, keys.index) : text;
  return `<span class="hint-text">${esc(body)}</span>` +
    (keys ? `<span class="hint-keys">${keys[1].split(/, | and /).map(k => `<kbd>${esc(k)}</kbd>`).join("")}</span>` : "");
}
function showHint(el) {
  if (hint.el !== el || !el.isConnected || !el.dataset.title) return;
  const r = el.getBoundingClientRect();
  drawTip(hintHTML(el.dataset.title), true);
  const w = tip.offsetWidth, h = tip.offsetHeight;
  tip.style.left = clamp(r.left + r.width / 2 - w / 2, 8, window.innerWidth - w - 8) + "px";
  tip.style.top = (r.bottom + 6 + h <= window.innerHeight - 8 ? r.bottom + 6 : Math.max(8, r.top - h - 6)) + "px";
  hint.shown = true;
}
// A title the page sets again while its tooltip shows goes aside too, and into the tooltip.
const hintTitles = new MutationObserver(() => {
  const el = hint.el;
  if (!el || !el.hasAttribute("title")) return;
  el.dataset.title = el.getAttribute("title");
  el.removeAttribute("title");
  if (hint.shown) showHint(el);
});
function hoverHint(el) {
  if (hint.el === el) return;
  leaveHint();
  hint.el = el;
  if (el.hasAttribute("title")) { el.dataset.title = el.title; el.removeAttribute("title"); }
  hintTitles.observe(el, {attributes: true, attributeFilter: ["title"]});
  hint.timer = setTimeout(() => showHint(el), Date.now() - hint.warm < 600 ? 0 : 350);
}
function leaveHint() {
  clearTimeout(hint.timer);
  const el = hint.el;
  if (!el) return;
  hintTitles.disconnect();
  if (el.dataset.title != null && !el.hasAttribute("title")) el.setAttribute("title", el.dataset.title);
  delete el.dataset.title;
  if (hint.shown) { hideTip(); hint.warm = Date.now(); }
  hint.el = null;
  hint.shown = false;
}
// Pressing, typing or scrolling puts it away until the pointer moves to another control.
for (const type of ["pointerdown", "keydown", "wheel"]) {
  document.addEventListener(type, () => { clearTimeout(hint.timer); if (hint.shown) { hideTip(); hint.shown = false; } }, {capture: true, passive: true});
}
window.addEventListener("blur", leaveHint);
document.addEventListener("close", leaveHint, true);  // a dialog's: it takes the tooltip with it

// What each commit did in this change: the files it touched, and the added lines that are still its own.
let COMMIT_STATS = null;
function commitStats(k) {
  if (!COMMIT_STATS) {
    COMMIT_STATS = COMMITS.map(() => ({files: 0, lines: 0}));
    for (const f of FILES) {
      for (const c of f.commits) if (COMMIT_STATS[c]) COMMIT_STATS[c].files++;
      for (const l of f.changed) if (l.c != null && COMMIT_STATS[l.c]) COMMIT_STATS[l.c].lines++;
    }
  }
  return COMMIT_STATS[k];
}

function ago(when) {
  const s = (Date.now() - when) / 1000;
  for (const [unit, n] of [["year", 31536000], ["month", 2592000], ["week", 604800], ["day", 86400], ["hour", 3600], ["minute", 60]]) {
    if (s >= n) return new Intl.RelativeTimeFormat("en", {numeric: "auto"}).format(-Math.floor(s / n), unit);
  }
  return "just now";
}

function commitTip(k, hint) {
  const c = COMMITS[k], st = commitStats(k);
  const when = new Date(c.date);
  const date = isNaN(when) ? "" : ` · ${esc(ago(when))}, ${esc(when.toLocaleString(undefined, {dateStyle: "medium", timeStyle: "short"}))}`;
  const body = (c.body || "").trim();
  return `<div class="ct"><div class="ct-h"><span class="num">${k + 1}</span><b>${esc(c.subj)}</b></div>` +
    `<div class="ct-m"><code>${esc(c.short)}</code>${c.author ? " · " + esc(c.author) : ""}${date}</div>` +
    (body ? `<div class="ct-b md">${commitWords(body)}</div>` : "") +
    `<div class="ct-s">${plural(st.files, "file")}${st.lines ? ` · +${fmt(st.lines)} ${st.lines === 1 ? "line" : "lines"}` : ""}</div>` +
    (hint ? `<div class="ct-k">${hint}</div>` : "") + `</div>`;
}

function lineTip(f, l) {
  const parts = [];
  const head = l.s == null ? "Not scored" : `<span class="sc-big">${l.s}</span>`;
  // The two scores behind it, where there are two.
  parts.push(`<div>${head}${l.a != null && l.h != null ? ` <span class="says">AI ${l.a} · heuristics ${l.h}</span>` : ""}</div>`);
  if (inLens(f, l)) parts.push(`<div class="why">${DOT} ${esc(LENS.name)}${lensNote(f, l) ? ": " + esc(lensNote(f, l)) : ""}</div>`);
  if (l.why) parts.push(`<div class="why">${esc(l.why)}</div>`);
  if (l.rs && l.rs.length) parts.push(`<div class="says">${esc(cap(l.rs.map(r => REASONS[r]).join(" · ")))}</div>`);
  if (l.c != null && COMMITS[l.c]) parts.push(`<div class="says"><code>${esc(COMMITS[l.c].short)}</code> ${esc(COMMITS[l.c].subj)}</div>`);
  return parts.join("");
}

// Scrolling and drawing again put other things under a pointer at rest. That asks for nothing, so it shows no tooltip
// until the pointer moves.
let pointerAt = null, slid = false;
function pointerMoved(e) {
  const at = `${e.screenX} ${e.screenY}`, moved = at !== pointerAt;
  pointerAt = at;
  return moved;
}
document.addEventListener("mousemove", e => { if (pointerMoved(e) && slid) { slid = false; tipAt(e); } }, {passive: true});
document.addEventListener("mouseover", e => {
  // The very first can be the page opening under the pointer. If a move brought it here, that comes right after.
  if (pointerAt == null) { slid = true; pointerAt = ""; return; }
  slid = !pointerMoved(e);
  if (!slid) { tipAt(e); return; }
  leaveHint();
  if (!e.target.closest?.("#rail")) hideTip();
});
function tipAt(e) {
  const t = e.target;
  if (!(t instanceof Element)) return;
  const cell = t.closest(".im[data-k], .sc[data-k]");
  if (cell) {
    const card = cell.closest(".file");
    const f = FILES[+card.dataset.i];
    const [hi, li] = cell.dataset.k.split(":").map(Number);
    const l = f.hunks[hi] && f.hunks[hi].lines[li];
    if (l && l.t) { leaveHint(); showTip(lineTip(f, l), e.clientX + 14, e.clientY + 14); return; }
  }
  const bar = t.closest("[data-tip]");
  if (bar) { leaveHint(); showTip(esc(bar.dataset.tip), e.clientX + 14, e.clientY + 14); return; }
  // A commit, in the filters, the overview or a heading when grouped by commit: its card.
  const row = t.closest('.chip[data-facet="commit"], [data-commit], .tr.grp[data-dir^="g:commit:"]');
  const k = row ? +(row.dataset.v ?? row.dataset.commit ?? row.dataset.dir.slice(9)) : NaN;
  if (COMMITS[k]) {
    leaveHint();
    showTipBeside(commitTip(k, row.dataset.facet ? "Click to include it, Shift-click to exclude it"
      : row.dataset.commit ? "Click to show only its files" : ""), row);
    return;
  }
  const titled = hintTarget(t);
  if (titled) { hoverHint(titled); return; }
  leaveHint();
  if (!t.closest("#rail")) hideTip();
}

// ---------------------------------------------------------------------------------------------------------------
// Notes

function lineForNote(f, nk) {
  const side = nk[0], num = +nk.slice(1);
  for (const h of f.hunks) for (const l of h.lines) {
    if (side === "o" && l.t === 2 && l.o === num) return l;
    if (side === "n" && l.t !== 2 && l.n === num) return l;
  }
  return null;
}

// The text of a line, as a note keeps it. Null when the page doesn't have it.
function noteText(f, nk) {
  const l = lineForNote(f, nk), lines = contentLines(f);
  const text = l ? l.x : nk[0] === "n" && lines ? lines[+nk.slice(1) - 1] || "" : null;
  return text == null ? null : text.trim().slice(0, 200);
}
const lineChanged = (f, nk, note) => { const now = noteText(f, nk); return !!note.line && now != null && now !== note.line; };
const noteWhere = (nk, note) => (nk[0] === "o" ? "old " : "") + (note.from ? `lines ${note.from}–${note.to}` : `line ${nk.slice(1)}`);

// New commits move lines. A note goes with its line where that's elsewhere in the file now, as a thread does. When it
// isn't, or there are more like it, the note stays and says that its line changed.
function followLines() {
  let moved = false;
  for (const [path, notes] of Object.entries(NOTES)) {
    const f = BY_PATH.get(path), kept = {};
    if (!f || !Object.entries(notes).some(([nk, note]) => lineChanged(f, nk, note))) continue;
    const put = (nk, note) => { kept[nk] = kept[nk] ? {...kept[nk], text: `${kept[nk].text}\n\n${note.text}`} : note; };
    for (const [nk, note] of Object.entries(notes)) {
      const at = lineChanged(f, nk, note) ? linesLike(f, nk[0], note.line) : [], by = at.length === 1 ? at[0] - nk.slice(1) : 0;
      put(by ? nk[0] + at[0] : nk, by && note.from ? {...note, from: note.from + by, to: note.to + by} : note);
      moved = moved || !!by;
    }
    NOTES[path] = kept;
  }
  if (moved) store.set(KEY + ":notes", NOTES);  // not as a change of the reader's: every browser moves them alike
}

// The numbers of the lines with this text, in the old or the new file as far as the page has it.
function linesLike(f, side, text) {
  const at = new Set(), like = x => x.trim().slice(0, 200) === text;
  if (side === "n") (contentLines(f) || []).forEach((x, i) => { if (like(x)) at.add(i + 1); });
  for (const h of f.hunks) for (const l of h.lines) if ((l.t === 2) === (side === "o") && like(l.x)) at.add(side === "o" ? l.o : l.n);
  return [...at];
}

function commitNote(f, nk, text, by, span) {
  const notes = NOTES[f.path] || (NOTES[f.path] = {});
  if (text.trim()) notes[nk] = Object.assign({text: text.trim(), line: noteText(f, nk) || "", ts: Date.now()}, by ? {by} : {}, span);
  else delete notes[nk];
  if (!Object.keys(notes).length) delete NOTES[f.path];
  saveNotes();
  renderNotesCount();
  if (!$("#notes-drawer").hidden) renderNotes();
}

// A box about several lines goes under the last of them, so it doesn't part them. It's drawn with the line that keeps it, and
// stays there where the last one doesn't show.
function seatBoxes(f, inner) {
  for (const box of $$(".note[data-nk]", inner)) {
    const {nk} = box.dataset, to = box.matches(".composer") ? EDITING?.range?.[2] : noteOf(f, nk)?.to;
    if (!to || to <= +nk.slice(1)) continue;
    const [l] = rowsAt(f, to, to, nk[0] === "o" ? "old" : "new");
    let at = $(`.ln[data-nk="${l ? noteKey(l) : nk[0] + to}"]`, inner)?.closest(".r, .r2");
    if (!at) continue;
    while (at.nextElementSibling?.matches(".lnote, .fw-inline")) at = at.nextElementSibling;
    at.after(box);
  }
}

function openNote(f, nk) {
  const top = () => $(`.ln[data-nk="${nk}"]`, getCard(f).inner)?.getBoundingClientRect().top, at = top();
  // Opening another note keeps what was written in the first one.
  const pf = leaveEditing();
  if (pf && pf !== f) renderCard(pf);
  const had = noteOf(f, nk);
  EDITING = {fi: f.i, nk, range: had && had.from ? [nk[0], had.from, had.to] : undefined};
  renderCard(f);
  // The line stays under the pointer, though a composer above it has gone, and what's written under it is in view.
  measureCards();
  if (at != null) mainEl.scrollTop += top() - at;
  focusComposer(f);
  $(".note.composer", getCard(f).inner)?.scrollIntoView({block: "nearest"});
}

// Keeps what was written at a line, or at a range of them, as its note. One that's as it was stays as it is, also in
// who wrote it.
function keepNote(f, E, text) {
  const had = noteOf(f, E.nk) || {text: ""}, [, from, to] = E.range || [], span = from < to ? {from, to} : {};
  if (text.trim() !== had.text || span.from !== had.from || span.to !== had.to) commitNote(f, E.nk, text, null, span);
}

function closeNote(f, text) {
  const E = EDITING;
  EDITING = null;
  if (text != null && E && E.nk) keepNote(f, E, text);
  renderCard(f);
}

function deleteNote(f, nk) {
  const notes = NOTES[f.path];
  if (notes) { delete notes[nk]; if (!Object.keys(notes).length) delete NOTES[f.path]; }
  saveNotes();
  if (EDITING && EDITING.fi === f.i && EDITING.nk === nk) EDITING = null;
  renderNotesCount();
  if (!$("#notes-drawer").hidden) renderNotes();
  renderCard(f);
}

function allNotes() {
  const out = [];
  for (const [path, notes] of Object.entries(NOTES)) {
    const f = BY_PATH.get(path);
    for (const [nk, note] of Object.entries(notes)) out.push({f, path, nk, note, num: +nk.slice(1)});
  }
  out.sort((a, b) => (a.path < b.path ? -1 : a.path > b.path ? 1 : a.num - b.num));
  return out;
}

function renderNotesCount() {
  $("#notes-count").textContent = allNotes().length || "";
  if (!$("#completion").hidden || summaryDialog.open) renderProgress();
}

function renderNotes() {
  const notes = allNotes();
  for (const id of ["#notes-copy", "#notes-save"]) $(id).hidden = !notes.length;
  if (!notes.length) {
    $("#notes-list").innerHTML = `<p class="muted">No notes yet. Click a line number in the diff to write one. Notes are for you: they aren't posted.</p>`;
    return;
  }
  let html = "", last = null;
  for (const n of notes) {
    if (n.path !== last) { html += `<div class="nl-file">${pathHTML(n.path)}${n.f ? "" : ' <span class="muted">(not in this change any more)</span>'}</div>`; last = n.path; }
    html += `<div class="nl-item" role="button" tabindex="0" data-path="${esc(n.path)}" data-nk="${n.nk}"><div class="tl-head"><span class="tl-where">${cap(noteWhere(n.nk, n.note))}</span>` +
      `${n.note.line ? `<code>${esc(n.note.line)}</code>` : ""}</div><div class="tx">${ticked(n.note.text)}</div></div>`;
  }
  redraw($("#notes-list"), html);
}

function notesMarkdown() {
  const notes = allNotes();
  const lines = [`# Review notes: ${META.title}`, "", `${META.label}${META.pr && META.pr.url ? " · " + META.pr.url : ""}`, ""];
  let last = null;
  for (const n of notes) {
    if (n.path !== last) { lines.push(`## ${n.path}`, ""); last = n.path; }
    lines.push(`- **${noteWhere(n.nk, n.note)}**${n.note.line ? ` \`${n.note.line.replace(/`/g, "'")}\`` : ""}`);
    for (const t of n.note.text.split("\n")) lines.push(`  ${t}`);
  }
  return lines.join("\n") + "\n";
}

// ---------------------------------------------------------------------------------------------------------------
// Threads: on a served page, what the reader, the agent and GitHub say about lines of the change. At a line the
// reader asks the agent, has it write a comment, or drafts one; the agent answers in the thread, runs experiments
// there and drafts. Every entry can be asked about in turn: a comment, an answer, an experiment. The server keeps
// the threads with the change.

const THREADS = new Map();   // id -> thread, as the server sent it
let THREAD_AT = null;        // path -> Map(row key -> [threads]), made again after a change
let DRAWN_THREADS = null;    // while a body is drawn: the threads its rows showed
const KEEP_OPEN = new Map(); // the details in threads by their key: whether the reader has them open, for when a thread is drawn again
const FOLDED_THREADS = new Set(store.get(KEY + ":folded-threads", []));
// What the reader wrote in a thread, in the summary of their review or in the chat, and hasn't sent. It waits there
// while they are elsewhere, and when the page loads again.
const PARKED = new Map(store.get(KEY + ":parked", []));
function park(key, text) {
  if (text && text.trim()) PARKED.set(key, text); else PARKED.delete(key);
  store.set(KEY + ":parked", [...PARKED]);
}
// Resolved threads start folded, as GitHub shows them; these are the ones the reader opened.
const OPENED_THREADS = new Set(store.get(KEY + ":opened-threads", []));
const RUN_STATES = {queued: ["wait", "Queued"], running: ["wait", "Running"], passed: ["ok", "Passed"],
  failed: ["bad", "Failed"], timeout: ["bad", "Timed out"], cancelled: ["off", "Stopped"], error: ["off", "Couldn't run"]};
const EVIDENCE = {executed: "Ran", reasoned: "Reasoned", assumed: "Assumed"};
// Where to start: what-ifs at lines of code, and doubts about what was said there.
const WHAT_IFS = ["What if this is null?", "What if it's called twice?", "What if it's cancelled halfway?",
  "What if the list is empty?", "What if it throws?"];
const DOUBTS = {description: ["Does the change do what it says?", "What does it leave out?"],
  comment: ["Is this comment right?", "Show it with a test", "What would you reply?"],
  answer: ["Are you sure? Run it", "What else could break?"], experiment: ["What does this show?", "Is the harness fair?"]};

const threadKey = t => (t.side === "old" ? "o" : "n") + (t.line || 0);
// The row keys a line answers to: its own, and an unchanged line's old number too.
const rowKeys = l => !l ? [] : l.t === 1 ? ["n" + l.n] : l.t === 2 ? ["o" + l.o] : ["n" + l.n, "o" + l.o];
const canTalk = () => !!HOST && !CHAT.offline;
const canPost = () => !!(META.pr && META.pr.number);
const actBtn = (what, label, entry, title) => `<button class="link" data-th="${what}"` +
  (entry ? ` data-entry="${esc(entry)}"` : "") + (title ? ` title="${esc(title)}"` : "") + `>${label}</button>`;
const clip = (s, n) => (s = String(s || "").replace(/\s+/g, " ").trim()).length > n ? s.slice(0, n - 1) + "…" : s;

function threadIndex() {
  if (THREAD_AT) return THREAD_AT;
  THREAD_AT = new Map();
  for (const t of [...THREADS.values()].sort((a, b) => a.created - b.created)) {
    if (!t.path) continue;
    if (!THREAD_AT.has(t.path)) THREAD_AT.set(t.path, new Map());
    // An outdated thread's numbers belong to an older version, GitHub's or the reader's: it shows above the file's rows.
    const m = THREAD_AT.get(t.path), key = (t.github && t.github.outdated) || t.moved ? "x" + (t.line || 0) : threadKey(t);
    if (!m.has(key)) m.set(key, []);
    m.get(key).push(t);
  }
  return THREAD_AT;
}

function threadsAt(f, keys) {
  const m = THREADS.size ? threadIndex().get(f.path) : null;
  return m ? keys.flatMap(k => m.get(k) || []) : [];
}

function fileThreads(f) {
  const m = THREADS.size ? threadIndex().get(f.path) : null;
  return m ? [...m.values()].flat() : [];
}

// A row with a note, a thread or the reader's open composer stays out of folds.
function spoken(f, l) {
  if (!l) return false;
  const keys = rowKeys(l);
  return keys.some(k => noteOf(f, k)) || threadsAt(f, keys).length > 0 ||
    !!(EDITING && EDITING.fi === f.i && !EDITING.thread && keys.includes(EDITING.nk));
}

// The rows of the range the reader picks for a new thread, with Shift-click.
function inPick(f, l) {
  const E = EDITING;
  if (!E || !E.range || E.fi !== f.i || !l) return false;
  const [side, lo, hi] = E.range;
  const n = side === "o" ? (l.t === 1 ? null : l.o) : (l.t === 2 ? null : l.n);
  return n != null && n >= lo && n <= hi;
}

function threadsHTML(f, keys) {
  let html = "";
  for (const t of threadsAt(f, keys)) {
    if (DRAWN_THREADS) {
      if (DRAWN_THREADS.has(t.id)) continue;
      DRAWN_THREADS.add(t.id);
    }
    html += threadHTML(f, t, false);
  }
  return html;
}

// Threads that no row showed: on the file as a whole, on lines outside the diff, or on lines folded away.
function awayThreadsHTML(f) {
  const rest = fileThreads(f).filter(t => !DRAWN_THREADS || !DRAWN_THREADS.has(t.id));
  return rest.length ? `<div class="away-threads">${rest.map(t => threadHTML(f, t, true)).join("")}</div>` : "";
}

function threadWhere(t) {
  if (!t.path) return "The change as a whole";
  if (!t.line) return "The file";
  const at = t.start && t.start !== t.line ? `Lines ${t.start}–${t.line}` : `Line ${t.line}`;
  return at + (t.side === "old" ? " of the old file" : "");
}

function aboutWhat(e) {
  if (!e) return "";
  return describes(e) ? "the description" : e.kind === "comment" ? `${e.author === "you" ? "your" : esc("@" + e.author) + "'s"} comment`
    : e.kind === "answer" ? "the agent's answer" : e.kind === "experiment" ? "the experiment" : "your question";
}

function statusBadges(t) {
  const st = t.status || {}, out = [];
  const b = (cls, text, title) => out.push(`<span class="tb ${cls}"${title ? ` title="${esc(title)}"` : ""}>${text}</span>`);
  if (st.resolved) b("off", "Resolved");
  if (st.outdated) b("warn", "Outdated", "GitHub says these lines changed after the comment");
  if (st.reply === "unanswered") b("warn", "Waiting for the author");
  else if (st.reply === "answered") b("info", "The author answered");
  else if (st.reply === "fixed") b("info", "The author says it's fixed");
  if (st.asking) b("wait", `<span class="typing" aria-hidden="true"><i></i><i></i><i></i></span>Waiting for the agent`);
  if (st.running) b("wait", "Running");
  const checks = {fails: ["bad", "Fails at the head", "The newest experiment fails at the change's head"],
    passes: ["ok", "Passes at the head", "The newest experiment passes at the change's head"],
    fixed: ["ok strong", "Fix verified", "The experiment failed at an earlier head and passes at this one"],
    "still-fails": ["bad", "Still fails", "The experiment fails at this head too"],
    changed: ["warn", "Result changed", "The experiment returned a different result for the same inputs"],
    matched: ["info", "Results match", "The results match on the inputs tried"],
    incomplete: ["warn", "Incomplete", "The experiment did not produce comparable results"],
    rerun: ["warn", "Run it again", "The head moved since this experiment ran"]};
  if (checks[st.check]) b(...checks[st.check]);
  if (st.draft) b("draft", "Draft");
  return out.join("");
}

// The conversation on the pull request as a whole, and the entry that opens it: the pull request's description.
const isConversation = t => !!(t.github && t.github.id === "conversation");
const describes = e => !!(e.github && e.github.kind === "description");
// What the reader folded, opened or wrote in is kept by the thread's id. Each server gives GitHub's threads and
// comments ids of its own, so those go by the ones they have on GitHub, and the conversation by its name.
const lastingId = x => x.github ? x.github.id : x.id;
const isFolded = t => (FOLDED_THREADS.has(lastingId(t)) || (t.status && t.status.resolved && !OPENED_THREADS.has(lastingId(t)))) &&
  !(EDITING && EDITING.thread === t.id);
function setFolded(t, folded) {
  (folded ? FOLDED_THREADS : OPENED_THREADS).add(lastingId(t));
  (folded ? OPENED_THREADS : FOLDED_THREADS).delete(lastingId(t));
}

function threadHTML(f, t, away) {
  const folded = isFolded(t), st = t.status || {};
  const where = !t.path ? "" : away || !t.line ? threadWhere(t) + (away && t.line ? (st.outdated ? ", before the lines changed" : ", not in the rows shown") : "")
    : t.start && t.start !== t.line ? `Lines ${t.start}–${t.line}` : "";
  let html = `<div class="thread${t.github ? " gh" : ""}${away ? " away" : ""}${folded ? " folded" : ""}${st.resolved ? " resolved" : ""}" data-thread="${esc(t.id)}">` +
    `<div class="th-head"><span class="th-kind">${isConversation(t) ? conversationName(t) : t.github ? "GitHub thread" : t.path ? "Thread" : "On the change as a whole"}</span>` +
    (where ? `<span class="th-where">${esc(where)}</span>` : "") + (isConversation(t) ? readFrom(GH) : "") + statusBadges(t) +
    `<span class="th-acts">${isConversation(t) && GH && canTalk() && META.pr ? actBtn("refresh", "Read GitHub again") : ""}` +
    actBtn("fold", folded ? "Show" : "Hide") +
    // Discarding the draft of a thread that is nothing else does the same.
    (!t.github && canTalk() && (t.entries.length || !t.draft) ? actBtn("delete-thread", "Delete", null, "Delete the thread: its questions, answers, experiments and draft") : "") +
    `</span></div>`;
  if (folded) {
    const last = [...t.entries].reverse().find(e => e.body || e.experiment);
    if (last) html += `<div class="th-sum">${last.author || last.kind !== "comment" ? `<b>${esc(entryWho(last))}</b> ` : ""}` +
      `${esc(last.body ? clip(githubLine(last.body), 160) : clip(last.experiment.name || last.experiment.command, 160))}</div>`;
    return html + `</div>`;
  }
  // A thread away from its lines shows the code it was about, as GitHub kept it or as the reader started it.
  const was = away && t.code && (st.outdated || (t.github && t.github.outdated)) ? codeBefore(t) : "";
  html += `<div class="th-body">${was}${t.entries.map(e => entryHTML(f, t, e)).join("")}${draftHTML(f, t)}${threadFoot(f, t)}</div>`;
  return html + `</div>`;
}

// GitHub keeps the change from the start of its hunk to the lines commented on, so the end of it is what shows.
function codeBefore(t) {
  const lines = t.code.split("\n"), about = clamp(t.start ? t.line - t.start + 3 : 4, 4, 20);
  if (!lines[0].startsWith("@@ ")) return `<pre class="th-code">${esc(t.code)}</pre>`;
  const from = lines.length - about > 4 ? lines.length - about : 1, rows = (a, b) => `<pre>${colourCode(lines.slice(a, b), "diff")}</pre>`;
  return `<div class="th-code">${from > 1 ? keepDetails("code:" + t.id, plural(from - 1, "line") + " above", rows(1, from)) : ""}${rows(from)}</div>`;
}

function entryWho(e) {
  return e.kind === "comment" ? "@" + e.author : e.kind === "ask" ? "You" : e.kind === "experiment" ? "Experiment" : "Agent";
}

function stamp(at) {
  return at ? `<span class="muted" title="${esc(new Date(at * 1000).toLocaleString())}">${ago(at * 1000)}</span>` : "";
}

// Who wrote an entry, as a round mark beside it: a person by their initial, in a colour of their own; the agent as AI.
function avatar(name, ai) {
  if (ai) return `<span class="av ai" aria-hidden="true">AI</span>`;
  const s = String(name || "?");
  let hue = 0;
  for (const c of s) hue = (hue * 31 + c.codePointAt(0)) % 360;
  return `<span class="av" style="--av-h: ${hue}" aria-hidden="true">${esc(s[0].toUpperCase())}</span>`;
}

const me = () => (GH && GH.viewer) || "You";

// What a commenter is to the pull request: the reader, or its author.
function roleTag(login) {
  if (GH && GH.viewer && GH.viewer === login) return `<span class="role">You</span>`;
  const author = (GH && GH.author) || (META.pr && META.pr.author);
  return author && login === author ? `<span class="role" title="Wrote the pull request">Author</span>` : "";
}

const OUT = uiIcon('<path d="M6 3.5H3.5v9h9V10M9 2.5h4.5V7M13.5 2.5 7 9"/>');  // opens on another site
const TALK = uiIcon('<path d="M2 2.5h12v8H7L3 14v-3.5H2zM5 5.5h6M5 8h3"/>');
const entryBox = (cls, id, mark, head, body) =>
  `<div class="en ${cls}" data-entry="${esc(id)}">${mark}<div class="en-main"><div class="en-head">${head}</div>${body}</div></div>`;

function entryHTML(f, t, e) {
  const when = stamp(e.at);
  if (e.kind === "comment") {
    const opens = describes(e);
    // A commit's message, for a change that isn't a pull request: the top bar says whose it is.
    if (opens && !e.author) return `<div class="en opens words"><div class="en-main"><div class="md">${commitWords(e.body)}</div>${actBtn("more", "Show all")}</div></div>`;
    // An approval without words is a row of its own, with nothing to ask about or to answer.
    const said = !!githubLine(e.body), filed = opens ? filedUnder() : "", acts = said && canTalk() && THREADS.has(t.id) ?
      [actBtn("ask", "Ask AI", e.id, opens ? "Ask the agent about the description: does the change do what it says?" : "Ask the agent about this comment: is it right?"),
        actBtn("reply", "Reply", e.id)] : [];
    if (e.github && e.github.url) acts.push(`<a class="link out" href="${esc(onGitHub(e.github.url))}" target="_blank" rel="noopener">GitHub${OUT}</a>`);
    return entryBox("comment" + (opens ? " opens" : "") + (said || filed || opens ? "" : " brief") + (e.github && e.github.outdated ? " outdated" : ""), e.id, avatar(e.author),
      `<b>${esc("@" + e.author)}</b>${opens ? `<span>opened this pull request</span>` : roleTag(e.author)}${when}${e.github && e.github.outdated ? `<span class="muted">· on an older version</span>` : ""}` +
      (e.github && e.github.review === "APPROVED" ? `<span class="tb ok">Approved</span>` : "") +
      (e.github && e.github.review === "CHANGES_REQUESTED" ? `<span class="tb bad">Requested changes</span>` : "") +
      (e.github && e.github.review === "PENDING" ? `<span class="tb draft" title="Your pending review on GitHub: only you see it until you submit it">Pending on GitHub</span>` : "") +
      `<span class="en-acts">${acts.join("")}</span>`,
      filed + (said ? `<div class="md">${suggestedHTML(f, t, e.body)}</div>` + (opens ? actBtn("more", "Show all") : "") : opens ? `<div class="muted">No description</div>` : ""));
  }
  if (e.kind === "ask") {
    const about = e.about ? t.entries.find(x => x.id === e.about) : null;
    const what = (e.mode === "write" ? "asked for a comment" : "asked the agent") +
      (about ? " about " + (about.kind === "answer" ? "its answer" : aboutWhat(about)) : "");
    return entryBox("ask", e.id, avatar(me()), `<b>You</b><span class="muted">${what}</span>${when}` +
      `<span class="en-acts">${canTalk() ? actBtn("delete", "Delete", e.id) : ""}</span>`,
      `<div class="tx">${esc(e.body)}</div>` + (e.waiting ? `<div class="en-wait">${waitingText()}</div>` : ""));
  }
  if (e.kind === "answer") {
    const acts = canTalk() ? [actBtn("ask", "Ask AI", e.id, "Ask a follow-up, or doubt the answer")] : [];
    if (canTalk() && (canPost() || t.github)) acts.push(actBtn("use", t.github ? "Use as reply" : "Use as comment", e.id, "Start a draft for GitHub from this answer"));
    if (canTalk()) acts.push(actBtn("delete", "Delete", e.id));
    return entryBox("answer", e.id, avatar(null, true), `<b>Agent</b>${evidenceSummary(e)}${when}<span class="en-acts">${acts.join("")}</span>`,
      `<div class="md">${renderMarkdown(e.body || "")}</div>${evidenceHTML(e)}`);
  }
  if (e.kind === "experiment" && e.experiment) return experimentHTML(t, e, when);
  return "";
}

function waitingText() {
  const status = CHAT.status.agent;
  if (!canTalk()) return "Not sent: the page's server has stopped.";
  if (status === "joining") return "The agent gets this when it joins the chat.";
  return status === "none" || status === "away" ? "No agent is listening yet. It gets this when one checks the chat; c shows how to bring one in."
    : `<span class="typing" aria-hidden="true"><i></i><i></i><i></i></span>The agent has it`;
}

function evidenceSummary(e) {
  const ev = e.evidence || [];
  if (!ev.length) return `<span class="evb reasoned" title="The agent gave no evidence: the answer comes from reading the code, not from running it">Reasoning only</span>`;
  const n = k => ev.filter(x => x.kind === k).length;
  return ["executed", "reasoned", "assumed"].filter(n).map(k => `<span class="evb ${k}">${n(k)} ${EVIDENCE[k].toLowerCase()}</span>`).join("");
}

function evidenceHTML(e) {
  const ev = e.evidence || [];
  if (!ev.length) return "";
  return `<ul class="evidence">${ev.map(x => `<li class="ev ${esc(x.kind)}"><span class="evk">${EVIDENCE[x.kind] || esc(x.kind)}</span><span class="evt">` +
    ticked(x.text) + (x.run ? ` ${actBtn("show-run", esc(x.run), x.run, "Show the run")}` : "") +
    (x.unbacked ? ` <span class="muted" title="The agent said it ran this, but no run of this thread shows it">(said to be run; no recorded run)</span>` : "") +
    `</span></li>`).join("")}</ul>`;
}

// The newest head the change has: GitHub's, read again after the author pushed, or the one the page shows.
const newestHead = () => (GH && GH.head && META.mode === "commit" ? GH.head : META.head) || null;

function runLabel(r) {
  const head = newestHead();
  const at = r.at === "base" ? "Base" : !head || !r.commit || r.commit === head ? "Head" : r.commit === META.head ? "Page's head" : "Earlier head";
  return `${at}${r.commit ? ` <code>${esc(r.commit.slice(0, 7))}</code>` : ""}`;
}

function secondsText(s) {
  const whole = Math.round(s);
  return s == null ? "" : s < 10 ? `${s.toFixed(1)} s` : whole < 120 ? `${whole} s` : `${Math.floor(whole / 60)} min ${whole % 60} s`;
}

function runOutcome(r, observation = false) {
  const [cls, label] = observation && r.state === "passed" ? ["", "Completed"] : RUN_STATES[r.state] || ["off", esc(r.state)];
  const busy = r.state === "queued" || r.state === "running";
  const extra = r.state === "error" ? esc(r.error || "") : busy ? (r.started ? secondsText(Date.now() / 1000 - r.started) : "")
    : `exit ${r.exit} · ${secondsText(r.seconds)}`;
  return `<span class="rs ${cls}">${label}</span> <span class="muted">${extra}</span>`;
}

function keepDetails(key, summary, body, cls = "", open = false) {
  return `<details${cls ? ` class="${cls}"` : ""} data-keep="${esc(key)}"${KEEP_OPEN.get(key) ?? open ? " open" : ""}><summary>${summary}</summary>${body}</details>`;
}

function caseValue(value, kind) {
  return esc(kind === "string" ? JSON.stringify(value || "") : value || "");
}

function caseHTML(c, key) {
  return (c.output || c.outputType ? `<div><span class="muted">output</span> <code>${caseValue(c.output, c.outputType)}</code></div>` : "") +
    (c.error ? `<div class="err"><span class="muted">error</span> <code>${esc(c.error.split("\n")[0])}</code></div>` : "") +
    (c.trace ? keepDetails(key, "Trace", `<pre>${esc(c.trace)}</pre>`) : "") +
    (!c.output && !c.outputType && !c.error ? `<span class="muted">nothing returned</span>` : "");
}

// Each run can report the same name for multiple inputs, in any order.
// Keep duplicates visible but don't claim they correspond across revisions.
function experimentRows(runs, key) {
  const rows = new Map(), duplicates = new Set();
  for (const [ri, run] of runs.entries()) {
    for (const c of run.cases || []) {
      const id = JSON.stringify([c.name, c.inputType, c.input]);
      if (!rows.has(id)) rows.set(id, {id, sample: c, cases: []});
      let row = rows.get(id);
      if (row.cases[ri]) {
        duplicates.add(id);
        row = {id, sample: c, cases: []};
        rows.set(rows.size, row);
      }
      row.cases[ri] = c;
    }
  }
  const last = runs.length - 1;
  const previous = runs.findLastIndex((r, i) => i < last && r.commit !== runs[last].commit && ["passed", "failed"].includes(r.state));
  const ready = previous >= 0 && ["passed", "failed"].includes(runs[last].state);
  return [...rows.values()].map(({id, sample, cases}, ci) => {
    const complete = !duplicates.has(id) && [previous, last].every(i => {
      const c = cases[i];
      return c && !c.incomplete && (c.outputType || c.output || c.error);
    });
    const result = c => JSON.stringify([c.outputType, c.output, c.error]);
    const different = ready && complete && result(cases[previous]) !== result(cases[last]);
    const label = different ? "Result changed" : !complete && ready ? "Incomplete" : "";
    return `<tr class="case${different ? " changed" : ""}"><th scope="row">${esc(sample.name || "Case")}` +
      (sample.input || sample.inputType ? `<div class="in"><span class="muted">input</span> <code>${caseValue(sample.input, sample.inputType)}</code></div>` : "") +
      (label ? `<div><strong>${label}</strong></div>` : "") + "</th>" +
      runs.map((r, i) => `<td data-run="${esc(r.id)}">${cases[i] ? caseHTML(cases[i], `${key}:${r.id}:${ci}`) : '<span class="muted">—</span>'}</td>`).join("") + "</tr>";
  }).join("");
}

// An experiment: its newest attempt's runs side by side, base and head, with the cases a harness reported, what it
// assumed, how it ran, and the earlier attempts.
function experimentHTML(t, e, when) {
  const x = e.experiment;
  const runs = x.runs.filter(r => r.attempt === x.attempt);
  const older = x.runs.filter(r => r.attempt !== x.attempt);
  const busy = runs.some(r => r.state === "queued" || r.state === "running");
  const k = `${t.id}:${e.id}`;
  const acts = [];
  if (canTalk() && busy) acts.push(actBtn("stop", "Stop"));
  if (canTalk() && !busy && x.command && META.mode !== "patch" && (!x.probe || HOST.local)) {
    const moved = newestHead() && !runs.some(r => r.at !== "base" && r.commit === newestHead());
    acts.push(actBtn("rerun", moved ? "Run at the new head" : "Run again", e.id, moved
      ? "The head moved since this ran: run the newest attempt at the head as it is now"
      : "Run the newest attempt again at the change's head"));
  }
  if (canTalk()) acts.push(actBtn("ask", "Ask AI", e.id, "Ask the agent about this experiment"));
  let table = `<thead><tr><th></th>${runs.map(r => `<th data-run="${esc(r.id)}">${runLabel(r)}</th>`).join("")}</tr></thead><tbody>` +
    `<tr><th scope="row">Result</th>${runs.map(r => `<td data-run="${esc(r.id)}">${runOutcome(r, !!x.probe)}</td>`).join("")}</tr>`;
  table += experimentRows(runs, k) + "</tbody>";
  const output = runs.filter(r => r.stdout || r.stderr).map(r => `<div class="xp-o"><b>${runLabel(r)}</b>` +
    (r.stdout ? `<pre>${esc(r.stdout)}</pre>` : "") + (r.stderr ? `<pre class="err">${esc(r.stderr)}</pre>` : "") + `</div>`).join("");
  const files = Object.entries(x.files || {}).map(([p, text]) => keepDetails(`${k}:f:${p}`, `<code>${esc(p)}</code>`, `<pre>${esc(text)}</pre>`)).join("");
  const sandbox = (runs.find(r => r.sandbox) || {}).sandbox;
  const how = `<div class="xp-cmd"><code>${esc(x.command)}</code></div>${files}` +
    `<div class="muted small">${sandbox ? esc(sandbox.replace(/\.$/, "")) + "." : ""}${x.network ? " Network was on." : ""}${x.timeout ? ` Up to ${secondsText(x.timeout)} a run.` : ""}</div>`;
  const earlier = older.length ? keepDetails(`${k}:older`, `${plural(new Set(older.map(r => r.attempt)).size, "earlier attempt")}`,
    `<ul class="xp-older">${older.map(r => `<li>Attempt ${r.attempt} · ${runLabel(r)} · ${runOutcome(r)}</li>`).join("")}</ul>`) : "";
  return `<div class="en experiment" data-entry="${esc(e.id)}">${x.probe ? avatar(me()) : avatar(null, true)}<div class="en-main xp-card"><div class="en-head"><b>${x.probe ? "Comparison" : "Experiment"}</b>` +
    (x.name ? `<span class="xp-name">${esc(x.name)}</span>` : "") + (x.method ? `<span class="tag">${esc(x.method)}</span>` : "") +
    (x.attempt > 1 ? `<span class="muted">attempt ${x.attempt}</span>` : "") + when +
    `<span class="en-acts">${acts.join("")}</span></div>` +
    `<div class="xp-wrap"><table class="xp">${table}</table></div>` +
    [...new Set(runs.map(r => r.note).filter(Boolean))].map(n => `<div class="muted small">${ticked(n)}</div>`).join("") +
    ((x.assumptions || []).length ? `<ul class="evidence">${x.assumptions.map(a => `<li class="ev assumed"><span class="evk">Assumed</span><span class="evt">${ticked(a)}</span></li>`).join("")}</ul>` : "") +
    keepDetails(`${k}:how`, "How it ran", how, "xp-how") + (output ? keepDetails(`${k}:out`, "Output", output, "xp-out") : "") + earlier + `</div></div>`;
}

// GitHub's text, with a ```suggestion block as GitHub shows it: the lines it replaces, and what it proposes instead.
function suggestedHTML(f, t, body) {
  return githubWords(body, (kind, added) => {
    if (kind !== "suggestion") return "";
    const from = t.start || t.line, to = t.line, past = t.status && t.status.outdated;
    const content = f && t.side !== "old" && t.line ? contentLines(f) : null;
    // An outdated one replaces lines that have changed since: they're the last of the ones GitHub kept with it.
    const old = !t.line || t.side === "old" ? [] : past ? (t.github && t.code || "").split("\n").filter(l => /^[ +]/.test(l)).slice(from - to - 1).map(l => l.slice(1))
      : !f ? [] : content ? content.slice(from - 1, to).map(s => s.replace(/\r$/, "")) : rowsAt(f, from, to, "new").map(l => l.x);
    return `<div class="sugg"><div class="sugg-h">Suggested change</div>` +
      old.map(l => `<div class="sg-d"><span>−</span>${esc(l)}</div>`).join("") +
      added.map(l => `<div class="sg-a"><span>+</span>${esc(l)}</div>`).join("") + `</div>`;
  });
}

function draftHTML(f, t) {
  const d = t.draft;
  if (!d || (EDITING && EDITING.thread === t.id && EDITING.editDraft)) return "";
  const what = t.github ? "Reply for GitHub" : !canPost() ? "Comment" : t.path ? "Comment for GitHub" : "Review comment";
  return `<div class="en draft">${d.by === "agent" ? avatar(null, true) : avatar(me())}<div class="en-main th-draft">` +
    `<div class="en-head"><b>${what}</b><span class="muted">draft by ${d.by === "agent" ? "the agent" : "you"}` +
    `${d.resolve ? ", resolves the thread" : ""}</span><span class="en-acts">` +
    (canTalk() ? actBtn("edit-draft", PARKED.has(lastingId(t) + ":draft") ? "Go on editing…" : "Edit") : "") + actBtn("copy-draft", "Copy") + (canTalk() ? actBtn("discard", "Discard") : "") +
    `</span></div><div class="md">${suggestedHTML(f, t, d.body)}</div></div></div>`;
}

function threadFoot(f, t) {
  if (EDITING && EDITING.thread === t.id) return composerHTML(f, null, null);
  if (!canTalk() || !THREADS.has(t.id)) return "";
  return `<div class="th-foot">${actBtn("compose", PARKED.has(lastingId(t)) ? "Go on writing…" : t.github ? "Reply or ask…" : "Ask or comment…")}</div>`;
}

function rangeLabel(E) {
  const side = (E.range ? E.range[0] : E.nk[0]) === "o" ? " of the old file" : "";
  if (E.range && E.range[1] !== E.range[2]) return `Lines ${E.range[1]}–${E.range[2]}${side}`;
  return `Line ${E.range ? E.range[2] : E.nk.slice(1)}${side}`;
}

// What the reader writes at a line, or in a thread: a note for themselves, a question for the agent, a request
// for a written comment, or a draft for GitHub.
function composerHTML(f, nk, note) {
  const E = EDITING;
  const t = E.thread ? THREADS.get(E.thread) : null;
  const about = t && E.about ? t.entries.find(e => e.id === E.about) : null;
  const talk = canTalk(), posting = canPost() || !!(t && t.github);
  const text = E.draft ?? (note ? note.text : "");
  const head = about ? `About ${aboutWhat(about)} <button class="icon-btn" data-cmp="unabout" title="Ask about the lines instead" ` +
      `aria-label="Ask about the lines instead">${uiIcon('<path d="m4 4 8 8M12 4l-8 8"/>')}</button>`
    : E.editDraft ? (t && t.github ? "Your reply for GitHub" : "Your comment for GitHub")
    : t ? ""  // the thread above it says where it goes
    : `<b>${esc(rangeLabel(E))}</b><span class="muted">Shift-click another line number for a range</span>`;
  const placeholder = about ? "Ask about it: is it right? What would break?" : E.editDraft ? "What to post"
    : t ? (t.github ? "Reply in the thread, or ask the agent…" : "Ask the agent, or comment…") : talk ? "Write a note or a comment, or ask the agent about these lines…" : "What should change, or what to ask?";
  const draftLabel = t && t.github ? "Reply" : "Comment";
  const btn = (cmd, label, primary, title) => `<button class="btn${primary ? " primary" : ""}" data-cmp="${cmd}"` +
    (title ? ` title="${esc(title)}"` : "") + `>${label}</button>`;
  // Cancel comes first; at the end, what to keep (a note, a draft for GitHub), then what to ask the agent, with the
  // main action last. Each button's title gives its key.
  let keep = "", ask = "";
  if (E.editDraft) keep = talk ? btn("draft", "Save draft", true, "Keep it for your review (⌘Enter)") : "";
  else {
    keep = (!t ? btn("note", "Note", !talk, "A note for yourself, which isn't posted (⌘Enter)") : "") +
      (talk && posting ? btn("draft", draftLabel, false, `A draft for your GitHub review${t ? " (⌘Enter)" : ""}`) : "");
    ask = talk ? btn("write", "Write it for me", false, "The agent writes the comment from your words, as a draft you edit (⌥⌘Enter)") +
      btn("ask", "Ask AI", true, "The agent answers here, and runs code when that settles it (⌘⇧Enter)") : "";
  }
  const start = btn("cancel", "Cancel", false, "Close it (Esc)") + (note && !t ? btn("delete", "Delete note", false, "Delete the note") : "");
  const chips = !talk || E.editDraft ? [] : about ? DOUBTS[describes(about) ? "description" : about.kind] || [] : t && isConversation(t) ? [] : WHAT_IFS;
  const hint = talk ? "" : `<div class="muted small cmp-hint">${HOST ? "The page's server has stopped, so the agent can't be asked."
    : "Asking the agent needs the page served with its chat: c shows how."}</div>`;
  return `<div class="note composer"${nk ? ` data-nk="${nk}"` : ""}>${head && `<div class="meta">${head}</div>`}` +
    `<textarea placeholder="${esc(placeholder)}">${esc(text)}</textarea>` +
    (chips.length ? `<div class="cmp-chips">${chips.map(c => `<button class="chip" data-cmp-chip="${esc(c)}">${esc(c)}</button>`).join("")}</div>` : "") +
    `<div class="cmp-foot">${start}<span class="cmp-acts">${keep ? `<span class="cmp-group">${keep}</span>` : ""}` +
    `${ask ? `<span class="cmp-group">${ask}</span>` : ""}</span></div>${hint}</div>`;
}

// Where a thread is drawn: in its file's card, or, for the change as a whole, in the conversation above the files.
const threadBox = f => f ? getCard(f).inner : convEl;
const redrawAt = f => f ? renderCard(f) : renderConversation();

function focusComposer(f, end = true) {
  const ta = $(".note.composer textarea", threadBox(f));
  if (!ta) return;
  ta.focus({preventScroll: true});
  if (end) ta.setSelectionRange(ta.value.length, ta.value.length);
  // The conversation can be taller than the window, and what's written goes at its end.
  if (!f) ta.closest(".note").scrollIntoView({block: "nearest"});
}

// Keeps the words of what's being written, on a line as a note and in a thread until the reader comes back to it. The
// thread's draft is edited beside what else they write there.
const parkedAt = E => E.key + (E.editDraft ? ":draft" : "");
function keepWriting() {
  const E = EDITING, f = E.fi == null ? null : FILES[E.fi];
  const ta = $(".note.composer textarea", threadBox(f)), text = ta ? ta.value : E.draft;
  if (E.thread) park(parkedAt(E), text === E.was ? "" : text);
  else if (text != null && text.trim()) keepNote(f, E, text);
  return f;
}

function leaveEditing() {
  if (!EDITING) return null;
  const f = keepWriting();
  EDITING = null;
  // The box goes at once: one that opens in the same file next would take over its words as the card is drawn again.
  $(".note.composer", threadBox(f))?.remove();
  if (!f) renderConversation();
  return f;
}

// The composer in a thread, about an entry of it or nothing. It has what the reader left there, or else the draft they
// edit, and after it what they add.
function openThreadComposer(f, t, about, editDraft, add) {
  const pf = leaveEditing(), was = editDraft && t.draft ? t.draft.body : "";
  EDITING = {fi: f ? f.i : null, nk: null, thread: t.id, key: lastingId(t), about: about ? about.id : null, aboutKey: about && lastingId(about),
    editDraft: !!editDraft, was};
  const left = PARKED.get(parkedAt(EDITING)) ?? was;
  EDITING.draft = [left, left.endsWith(add) ? "" : add].filter(Boolean).join("\n\n");
  setFolded(t, false);
  if (pf && pf !== f) renderCard(pf);
  redrawAt(f);
  focusComposer(f);
}

// Shift-click on another line number makes the new thread a range, on one side.
function pickRange(f, nk) {
  const E = EDITING;
  if (nk[0] !== E.nk[0]) { toast("A range is on one side: pick lines of the same version of the file"); return; }
  keepDraft(f, getCard(f));
  const a = +E.nk.slice(1), b = +nk.slice(1);
  E.range = [nk[0], Math.min(a, b), Math.max(a, b)];
  // The line that was clicked stays under the pointer as the box goes under it.
  const top = () => $(`.ln[data-nk="${nk}"]`, getCard(f).inner)?.getBoundingClientRect().top, at = top();
  renderCard(f);
  measureCards();
  if (at != null) mainEl.scrollTop += top() - at;
  focusComposer(f);
  $(".note.composer", getCard(f).inner)?.scrollIntoView({block: "nearest"});
}

function anchorOf(f, E) {
  const [side, lo, hi] = E.range || [E.nk[0], 0, +E.nk.slice(1)];
  return {path: f.path, side: side === "o" ? "old" : "new", line: hi, start: lo && lo !== hi ? lo : 0};
}

// The thread that what's written goes to: its own, or the one the reader started at the lines before.
function threadFor(E, at) {
  if (E.thread) return THREADS.get(E.thread);
  return [...THREADS.values()].find(t => !t.github && t.path === at.path && t.side === at.side && t.line === at.line && (t.start || 0) === at.start);
}

// Asks the page's server, with a body or without. What goes wrong is said in its words, or that it's gone.
async function reach(path, body) {
  const r = await fetch(path, {method: body ? "POST" : "GET", headers: {"Content-Type": "application/json", "X-Lens-Token": HOST.token},
    body: body && JSON.stringify(body)}).catch(() => { throw new Error("the page's server has stopped"); });
  if (!r.ok) throw new Error((await r.json().catch(() => ({}))).error || `HTTP ${r.status}`);
  return r;
}
const threadOp = async body => (await reach("/api/thread", body)).json().catch(() => ({}));

async function composeSend(f, box, cmd) {
  const E = EDITING;
  if (!E || !box) return;
  const ta = $("textarea", box);
  const text = ta ? ta.value : "";
  if (cmd === "note") { closeNote(f, text); return; }
  if (cmd === "delete") { deleteNote(f, E.nk); return; }
  if (cmd === "cancel") {
    if (E.thread) { park(parkedAt(E), ""); EDITING = null; redrawAt(f); } else closeNote(f, null);
    return;
  }
  if (cmd === "unabout") { E.about = null; E.draft = text; redrawAt(f); focusComposer(f); return; }
  if (!text.trim() && !(cmd === "draft" && E.editDraft)) { toast("Write something first"); if (ta) ta.focus(); return; }
  if (E.sending) return;  // drawn again while it's on its way, with buttons that work
  const body = {op: cmd, text};
  if (E.thread) {
    body.thread = E.thread;
    if (E.about && cmd !== "draft") body.about = E.about;
  } else body.anchor = anchorOf(f, E);
  if (cmd === "ask" || cmd === "write") body.state = chatState();
  // A thread has one draft: what isn't an edit of it goes after it. It resolves the thread as before.
  const {draft} = (cmd === "draft" && threadFor(E, body.anchor)) || {};
  if (draft) Object.assign(body, {resolve: !!draft.resolve}, E.editDraft ? {} : {text: draft.body + "\n\n" + text});
  const buttons = $$("button", box);
  for (const b of buttons) b.disabled = true;
  E.sending = true;
  try {
    await threadOp(body);
    if (E.thread) park(parkedAt(E), "");
    if (EDITING === E) EDITING = null;
    redrawAt(f);
    if (cmd !== "draft") { CHAT.awaiting = true; renderBusy(); }
  } catch (err) {
    E.sending = false;
    for (const b of buttons) b.disabled = false;
    toast(`Couldn't send it: ${err.message}`);
  }
}

// ⌘Enter does what the composer is mostly for: a note at a line, a reply in a GitHub thread; ⌘⇧Enter asks the
// agent, and ⌥⌘Enter has it write the comment.
function composeKey(f, box, e) {
  const E = EDITING;
  let cmd = e.shiftKey ? "ask" : e.altKey ? "write" : E && E.editDraft ? "draft" : E && E.thread ? "draft" : "note";
  const button = $(`[data-cmp="${cmd}"]`, box);
  if (cmd === "draft" && !button) cmd = "ask";
  const b = $(`[data-cmp="${cmd}"]`, box);
  if (b && !b.disabled) composeSend(f, box, cmd);
}

async function threadAction(f, id, what, entry, el) {
  const t = THREADS.get(id) || (id === "conversation" ? conversation() : id === REVIEWERS.id ? REVIEWERS : null);
  if (!t) return;
  if (what === "more") {
    store.set(KEY + ":description", !WHOLE);
    showDescription(!WHOLE);
    if (!WHOLE) el.scrollIntoView({block: "nearest"});
    return;
  }
  if (what === "fold") {
    const folded = isFolded(t);
    if (EDITING && EDITING.thread === id) leaveEditing();  // a thread that's written in stays open
    setFolded(t, !folded);
    store.set(KEY + ":folded-threads", [...FOLDED_THREADS]);
    store.set(KEY + ":opened-threads", [...OPENED_THREADS]);
    convEl._html = null;
    redrawThread(f, id);
    return;
  }
  if (what === "compose") { openThreadComposer(f, t, null, false); return; }
  if (what === "reply" || what === "edit-draft") { openThreadComposer(f, t, null, !!t.draft); return; }
  if (what === "ask") {
    if (!canTalk()) { toast(HOST ? "The page's server has stopped" : "Asking the agent needs the page served with its chat: c shows how"); return; }
    openThreadComposer(f, t, t.entries.find(x => x.id === entry), false);
    return;
  }
  if (what === "use") {
    const e = t.entries.find(x => x.id === entry);
    openThreadComposer(f, t, null, true, e && e.body);
    return;
  }
  if (what === "copy-draft") { if (t.draft) { copyText(t.draft.body); toast("Copied the draft"); } return; }
  if (what === "show-run") { showRun(f, id, entry); return; }
  const ops = {discard: {op: "draft", text: ""}, delete: {op: "delete", entry}, "delete-thread": {op: "delete"},
    rerun: {op: "rerun", entry}, stop: {op: "stop"}};
  if (!ops[what]) return;
  const sure = {discard: "Discard it?", delete: "Delete it?", "delete-thread": "Delete it all?"}[what];
  if (sure && el.dataset.sure !== "1") {
    const label = el.textContent;
    el.dataset.sure = "1";
    el.textContent = sure;
    setTimeout(() => { if (el.isConnected) { el.dataset.sure = ""; el.textContent = label; } }, 3000);
    return;
  }
  el.disabled = true;
  try {
    await threadOp(Object.assign({thread: id}, ops[what]));
  } catch (e) {
    el.disabled = false;
    toast(reason(e));
  }
}

function showRun(f, id, run) {
  const el = $(`.thread[data-thread="${CSS.escape(id)}"]`, threadBox(f));
  const cells = el ? $$(`[data-run="${CSS.escape(run)}"]`, el) : [];
  if (!cells.length) { toast(`Run ${run} isn't in the newest attempt`); return; }
  cells[0].scrollIntoView({block: "nearest"});
  for (const c of cells) c.classList.add("flash");
  setTimeout(() => { for (const c of cells) c.classList.remove("flash"); }, 1400);
}

// A thread changed on the server: draw it again in place, or the whole card when the rows around it change.
function redrawThread(f, id) {
  if (!f) { renderConversation(); return; }
  const c = CARDS.get(f.i);
  if (c) updateCardHead(f);
  if (!c || !c.rendered || c.collapsed) return;
  const el = $(`.thread[data-thread="${CSS.escape(id)}"]`, c.inner);
  const t = THREADS.get(id);
  if (el && t && !(EDITING && EDITING.fi === f.i)) el.outerHTML = threadHTML(f, t, el.classList.contains("away"));
  else renderCard(f);
}

// The thread that the reader writes in is gone, as when its only draft is discarded: they write on at its lines.
function writeAtLines(t) {
  const f = t.path && BY_PATH.get(t.path), side = t.side === "old" ? "o" : "n";
  const ta = f && $(".note.composer textarea", threadBox(f)), text = ta ? ta.value : EDITING.draft;
  EDITING = f && t.line && text && text.trim() && rowsAt(f, t.line, t.line, t.side).length
    ? {fi: f.i, nk: side + t.line, range: t.start ? [side, t.start, t.line] : undefined, draft: text} : null;
}

function onThreadEvent(ev) {
  const t = ev.thread;
  if (!t || !t.id) return;
  const before = THREADS.get(t.id);
  if (ev.deleted) THREADS.delete(t.id); else THREADS.set(t.id, t);
  THREAD_AT = null;
  if (!t.draft && PARKED.has(lastingId(t) + ":draft")) park(lastingId(t) + ":draft", "");  // posted or discarded
  if (ev.deleted && EDITING && EDITING.thread === t.id) writeAtLines(t);
  for (const path of new Set([t.path, before && before.path])) {
    const f = path && BY_PATH.get(path);
    if (f) redrawThread(f, t.id);
  }
  if (!t.path || (before && !before.path)) renderConversation();
  if (LENS && LENS.threads) threadsLens(true);
  renderThreadsButton();
}

function setThreads(list) {
  const paths = new Set([...THREADS.values()].map(t => t.path));
  THREADS.clear();
  for (const t of list || []) { THREADS.set(t.id, t); paths.add(t.path); }
  THREAD_AT = null;
  const E = EDITING;
  if (E && E.thread && !THREADS.has(E.thread)) {
    // The change's next server gives GitHub's threads other ids, once it has read them. The reader writes on in theirs.
    const same = (list, key) => [...list].find(x => lastingId(x) === key), t = same(THREADS.values(), E.key);
    if (t) Object.assign(E, {thread: t.id, about: E.about && (same(t.entries, E.aboutKey) || {}).id});
    else if (GH) leaveEditing();
  }
  const only = new Set([...paths].map(p => p && BY_PATH.get(p)).filter(Boolean).map(f => f.i));
  if (only.size) rerenderBodies(only);
  for (const i of only) if (CARDS.has(i)) updateCardHead(FILES[i]);
  renderConversation();
  if (LENS && LENS.threads) threadsLens(true);
  renderThreadsButton();
}

// The conversation on the pull request as a whole, opened by its description, and the threads on the whole change,
// above the files: with where it came from, and a way to read GitHub again.
let GH = null;  // {viewer, author, pending, fetched}, once GitHub was read, or {error}
let WHOLE = store.get(KEY + ":description", false);  // a long description shows all of it
const convEl = $("#conversation");

// GitHub's conversation. Until it's read, and on a page without a server, it holds the description the page was made
// with; a commit or a patch has its message there. A pull request says who opened it, with or without words.
function conversation() {
  for (const t of THREADS.values()) if (isConversation(t)) return t;
  const pr = META.pr, body = githubLine(META.description) ? META.description : "";
  return {id: "conversation", github: {id: "conversation"}, created: 0, entries: pr || body ? [{id: "description", kind: "comment",
    author: pr ? pr.author || "ghost" : "", body, github: {kind: "description", url: pr && pr.url}}] : []};
}

// On GitHub: whom the pull request is assigned to, and its labels. They have a line of their own, so the buttons stay in
// the first one with any number of them.
function filedUnder() {
  if (!PULL) return "";
  const who = (PULL.assigned || []).map(login => GH && login === GH.viewer ? "you" : esc("@" + login));
  const html = (who.length ? `<span>Assigned to ${inWords(who)}</span>` : "") + (PULL.labels || []).map(l =>
    `<span class="tb"${l.note ? ` title="${esc(l.note)}"` : ""}>${/^[0-9a-f]{6}$/i.test(l.color) ? `<span class="dot" style="background: #${l.color}"></span>` : ""}${esc(l.name)}</span>`).join("");
  return html && `<div class="en-filed">${html}</div>`;
}

// Without a server to read it, a page knows the description alone, and doesn't call it a conversation.
const conversationName = t => META.pr && (HOST || t.entries.some(e => !describes(e))) ? "Conversation" : "Description";
const readFrom = read => read && read.error ? `<span class="err">GitHub couldn't be read: ${esc(read.error.replace(/^GitHub: /, ""))}</span>`
  : read && read.fetched ? `<span class="muted">Read from GitHub ${ago(read.fetched * 1000)}</span>` : "";

// A long description shows its start, with the rest a click away: the files come first on this page.
function fitDescription() {
  const md = $(".en.opens .md", convEl), more = $('[data-th="more"]', convEl);
  if (!md || !more) return;
  more.hidden = md.scrollHeight <= 600;
  more.textContent = WHOLE ? "Show less" : "Show all";
  md.classList.toggle("cut", !more.hidden && !WHOLE);
}

function showDescription(whole) {
  WHOLE = whole;
  fitDescription();
  renderNear();
  drawRailSoon();
}
// The keyboard reaches the links in the part that's cut off, so it opens all of it.
convEl.addEventListener("focusin", e => { if (e.target.matches(".md.cut :focus-visible")) showDescription(true); });
// What opens there is drawn below the cut, too.
convEl.addEventListener("click", e => { if (e.target.closest(".md.cut details:not([open]) > summary")) showDescription(true); });

// Who reviews the pull request, above its conversation: a row for each reviewer, then whom it still waits for. A row is
// the sum of a review; what was written is in the conversation and the threads, a click away.
const reviewersEl = $("#reviewers"), REVIEWERS = {id: "reviewers"};  // the card folds as a thread does
const VERDICTS = {CHANGES_REQUESTED: ["Requested changes", "bad"], APPROVED: ["Approved", "ok"], DISMISSED: ["Dismissed", ""], COMMENTED: ["Commented", ""]};
// Only a verdict can be out of date.
const isOlder = r => !!r.older && r.state !== "COMMENTED" && r.state !== "DISMISSED";
const threadsBy = login => [...THREADS.values()].filter(t => t.github && t.path && t.entries.find(e => e.kind === "comment")?.author === login);

// What a reviewer said: in the review, or else the newest they wrote on the pull request as a whole.
function reviewWords(r) {
  const theirs = conversation().entries.filter(e => e.github && e.author === r.by && githubLine(e.body));
  return theirs.find(e => e.github.id === r.id) || theirs[theirs.length - 1];
}

function reviewHTML(r) {
  const [verdict, tone] = VERDICTS[r.state] || [r.state, ""], words = reviewWords(r);
  const threads = threadsBy(r.by), open = threads.filter(t => !(t.status && t.status.resolved)).length;
  return `<div class="rv">${avatar(r.by)}<span class="rv-who" title="${esc("@" + r.by)}"><b>${esc("@" + r.by)}</b>${roleTag(r.by)}</span><span class="tb ${tone}">${esc(verdict)}</span>` +
    `<span class="rv-says">${isOlder(r) ? `<span>on an older version</span>` : ""}` +
    (words ? `<button class="link rv-said" data-said="${esc(words.id)}" title="Show it in the conversation"><span>${esc(clip(githubLine(words.body), 400))}</span></button>` : "") + `</span>` +
    (threads.length ? `<button class="link rv-threads" data-by="${esc(r.by)}" title="Show the threads they started">${open ? plural(open, "open thread") : plural(threads.length, "resolved thread")}</button>` : "") +
    `<span class="rv-when">${stamp(r.at)}</span></div>`;
}

function reviewersHTML() {
  const all = GH && GH.reviewers;
  if (!all) return "";
  // Nobody waits for a review of what is merged or closed, though GitHub still lists who was asked.
  const over = !!META.pr && ["CLOSED", "MERGED"].includes(META.pr.state);
  const {reviews, waiting = [], unnamed = 0} = all, asked = over ? 0 : waiting.length + unnamed;
  const bare = !reviews.length && !asked, folded = bare || isFolded(REVIEWERS);
  const sum = bare ? [all.error ? "" : META.pr && META.pr.state === "OPEN" ? "No one is asked to review" : "No one reviewed it"] : !folded ? [] :
    [...Object.entries(VERDICTS).map(([state, [word]]) => [reviews.filter(r => r.state === state).length, word.toLowerCase()]).filter(([n]) => n).map(([n, word]) => `${n} ${word}`),
      asked ? `waiting for ${asked}` : ""];
  const says = sum.filter(Boolean).join(", ");
  const names = [...waiting.includes(GH.viewer) ? ["<b>you</b>"] : [], ...waiting.filter(who => who !== GH.viewer).map(who => esc("@" + who)),
    ...unnamed ? [`<span title="GitHub doesn't name ${unnamed === 1 ? "it" : "them"} to you">${unnamed === 1 ? "a team" : `${unnamed} teams`}</span>`] : []];
  return `<div class="thread gh${folded ? " folded" : ""}" data-thread="${REVIEWERS.id}"><div class="th-head"><span class="th-kind">Reviewers</span>` +
    (says ? `<span class="muted">${says}</span>` : "") + (all.error ? readFrom(all) : "") +
    `<span class="th-acts">${bare ? "" : actBtn("fold", folded ? "Show" : "Hide")}</span></div>` +
    (folded ? "" : `<div class="th-body rvs">${reviews.map(reviewHTML).join("")}` +
      (asked ? `<div class="rv rv-wait">${uiIcon(RING + '<path d="M8 4.75V8l2.25 1.5"/>')}<span>Waiting for ${inWords(names)}</span></div>` : "") + `</div>`) + mergeHTML() + `</div>`;
}

// redraw gives a box new content, and the keyboard back to the control it was at.
function redraw(box, html) {
  const name = el => JSON.stringify(el.dataset), on = box.contains(document.activeElement) && name(document.activeElement);
  box.innerHTML = html;
  if (on) $$("a, button, input, [tabindex]", box).find(el => name(el) === on)?.focus({preventScroll: true});
}

function renderReviewers() {
  const html = reviewersHTML();
  if (html === (reviewersEl._html || "")) return;
  const next = convEl.hidden ? filesEl : convEl, past = mainEl.scrollTop + toolbarHeight() > next.offsetTop;
  const top = next.getBoundingClientRect().top;
  reviewersEl._html = html;
  reviewersEl.hidden = !html;
  redraw(reviewersEl, html);
  // Someone reading further down keeps their place.
  if (past) mainEl.scrollTop += next.getBoundingClientRect().top - top;
  if (FIRST) return;
  renderNear();
  drawRailSoon();
}

reviewersEl.addEventListener("click", e => {
  if (!(e.target instanceof Element)) return;
  const on = name => e.target.closest(`[data-${name}]`), said = on("said"), by = on("by"), file = on("go"), step = on("merge");
  if (said) goThread(conversation().id, said.dataset.said);
  else if (by) pickThreads(esc("@" + by.dataset.by), () => threadsBy(by.dataset.by));
  else if (file) { e.preventDefault(); goFile(FILES[+file.dataset.go]); }
  else if (step) ({threads: () => pickThreads("To resolve", unresolved), update: () => updatePage(step), merge: openMerge})[step.dataset.merge]();
  else threadClick(null, e.target);
});

// The threads' panel with some of them, as they are whenever it's drawn.
function pickThreads(label, pick) {
  THREAD_FILTERS.by = [label, t => pick().includes(t)];
  THREAD_FILTER = "by";
  openThreadsDrawer();
}

// Whether the pull request can be merged, as GitHub says it: what stands in the way, and beside it the next step.
let PULL = null;  // {state, base, labels, assigned, status, ways, ...}, once the server has read it
const MERGED = '<circle cx="4.25" cy="3.75" r="1.75"/><circle cx="4.25" cy="12.25" r="1.75"/><circle cx="11.75" cy="9.25" r="1.75"/><path d="M4.25 5.5v5M4.5 5.5c.4 2.3 2.3 3.75 5.5 3.75"/>';
const inWords = parts => new Intl.ListFormat("en-GB").format(parts);
const unresolved = () => [...THREADS.values()].filter(t => t.github && t.path && !(t.status && t.status.resolved));

function setPull(pull) {
  const filed = filedUnder();
  PULL = pull || PULL;
  if (!PULL) return;
  if (PULL.state && (META.pr.state !== PULL.state || !!META.pr.draft !== !!PULL.draft)) {
    Object.assign(META.pr, {state: PULL.state, draft: !!PULL.draft});
    renderHeader();
  }
  if (filedUnder() === filed) renderReviewers(); else renderConversation();
  // A merge that was refused shows what has changed.
  if (MERGING && MERGING.error && !MERGING.busy) { keepMergeWords(); renderMerge(); }
}

// Names in a sentence: the first two, and how many more.
function fewOf(names, draw, what) {
  const more = names.length - 2;
  return inWords(more > 1 ? [...names.slice(0, 2).map(draw), `<span title="${esc(names.slice(2).join(", "))}">${more} more ${what}</span>`] : names.map(draw));
}

function conflictHTML(path) {
  const f = BY_PATH.get(path), name = esc(path.slice(path.lastIndexOf("/") + 1));
  return f ? `<a class="link" href="#file-${f.i}" data-go="${f.i}" title="${esc(path)}">${name}</a>` : `<span title="${esc(path)}">${name}</span>`;
}

// What GitHub says about merging it, with a mark for how that looks; nothing when there's nothing to say.
function mergeSays() {
  const {state, status, draft, decision, checks = [], conflicts = []} = PULL || {}, base = esc(PULL && PULL.base);
  const group = name => CHECK_GROUPS.find(g => g.name === name), mark = (name, ...says) => ({tone: name, icon: group(name).icon, says: says.join(" · ")});
  if (state === "MERGED") return {tone: "merged", icon: MERGED, says: `Merged into ${base} by ${GH && PULL.mergedBy === GH.viewer ? "you" : esc("@" + PULL.mergedBy)} ${stamp(PULL.mergedAt)}`};
  if (state !== "OPEN") return null;
  if (status === "UNKNOWN") return mark("running", "GitHub is working out whether it can be merged");
  if (status === "CLEAN" || status === "UNSTABLE") {
    const ready = `Ready to merge into ${base}${PULL.queue ? " through its merge queue" : ""}`, counts = checkCounts();
    if (status === "CLEAN") return mark("passed", ready);
    const bad = counts.find(g => /failed|cancelled/.test(g.name)), n = bad ? bad.list.length : 0;
    const left = counts.filter(g => /running|queued/.test(g.name)).reduce((sum, g) => sum + g.list.length, 0);
    return {...mark("running", ready + (n ? `, though ${plural(n, "check")} ${bad.name === "failed" ? "failed" : n === 1 ? "was cancelled" : "were cancelled"}`
      : left ? `, while ${plural(left, "check")} still ${left === 1 ? "runs" : "run"}` : ", though not every check passed")), icon: RING + '<path d="M8 4.75v4M8 11.2v.01"/>'};
  }
  const says = [];
  if (status === "DIRTY") says.push(`Conflicts with ${base}${conflicts.length ? ` in ${fewOf(conflicts, conflictHTML, "files")}` : ""}`);
  if (draft) return says.length ? mark("failed", ...says) : null;
  const lost = checks.filter(name => CHECKS && CHECKS.list.some(c => c.name === name && /failed|cancelled/.test(checkGroup(c).name))), open = unresolved().length;
  if (decision === "CHANGES_REQUESTED") says.push("Requested changes block the merge");
  if (decision === "REVIEW_REQUIRED") says.push(`Needs ${GH && GH.reviewers && GH.reviewers.reviews.some(r => r.state === "APPROVED") ? "another" : "an"} approval`);
  if (PULL.threads) says.push(`<button class="link" data-merge="threads">${open ? plural(open, "open thread") : "Open threads"}</button> to resolve`);
  if (checks.length) says.push(`${fewOf(checks, name => `<b>${esc(name)}</b>`, "checks")} ${checks.length === 1 ? "has" : "have"} to pass`);
  if (status === "BEHIND") says.push(`Has to be brought up to date with ${base}`);
  if (!says.length) says.push(`The rules of ${base} block the merge`);
  if (PULL.auto) says.push("GitHub merges it once it can");
  return mark(status === "DIRTY" || decision === "CHANGES_REQUESTED" || lost.length ? "failed" : "queued", ...says);
}

// The reader's own next step: to merge, when GitHub lets them, or what comes before it.
const goesAround = pull => pull.status === "BLOCKED" || pull.status === "BEHIND";
function mergeStep() {
  const {state, status, draft, moved, queue, anyway, ways = []} = PULL;
  const out = (label, at) => `<a class="link out" href="${esc(onGitHub(META.pr.url + at))}" target="_blank" rel="noopener">${label}${OUT}</a>`;
  if (state !== "OPEN" || !ways.length || status === "UNKNOWN" || draft && status !== "DIRTY") return "";
  if (status === "DIRTY") return out("Resolve on GitHub", "/conflicts");
  if (goesAround(PULL) && !anyway) return status === "BEHIND" ? out("Update on GitHub", "") : "";
  if (queue) return out("Merge on GitHub", "");
  if (!canTalk() || !HOST.local) return "";
  if (moved) return CHAT.updates ? `<button class="btn" data-merge="update" title="The pull request has commits that this page doesn't show: make it again with them">Update the page</button>`
    : `<span class="muted">There are newer commits</span>`;
  return `<button class="btn" data-merge="merge">${goesAround(PULL) ? "Merge anyway" : "Merge"}</button>`;
}

function mergeHTML() {
  const merge = mergeSays();
  if (!merge) return PULL && PULL.error ? `<div class="mg">${readFrom(PULL)}</div>` : "";
  return `<div class="mg" data-check="${merge.tone}">${uiIcon(merge.icon)}<span class="mg-says">${merge.says}</span>${PULL.error ? readFrom(PULL) : ""}${mergeStep()}</div>`;
}

// The merge as the reader prepares it: how, in which words, and how the pull request stood when they were shown it.
const mergeDialog = $("#merge-dialog");
let MERGING = null;  // {seen, method, words, error, busy}
const WAYS = {MERGE: ["Merge commit", "Merge", base => `Adds its commits to ${base}, with a merge commit.`],
  SQUASH: ["Squash", "Squash and merge", base => `Makes one commit of it on ${base}.`],
  REBASE: ["Rebase", "Rebase and merge", base => `Adds its commits to ${base} one by one, without a merge commit.`]};

function openMerge() {
  if (!MERGING) MERGING = {method: PULL.ways[0].method, words: Object.fromEntries(PULL.ways.map(({method, title = "", body = ""}) => [method, {title, body}])), error: ""};
  renderMerge();
  mergeDialog.showModal();
}

// While what a dialog says is on its way to GitHub, nothing in it changes. It can be closed.
const holdStill = (dialog, busy) => { for (const el of $$(".rv-item, .rv-sum, .seg", dialog)) el.inert = !!busy; };

// Keeps what the reader wrote, before the dialog is drawn again or sent.
function keepMergeWords() {
  const title = $("#merge-words", mergeDialog), body = $("#merge-more", mergeDialog);
  if (title) MERGING.words[MERGING.method] = {title: title.value, body: body.value};
}

function renderMerge() {
  const seen = MERGING.seen = PULL, {method, words, error, busy} = MERGING, ways = (seen.ways || []).map(w => w.method), [, act, what] = WAYS[method], base = esc(seen.base);
  const merge = mergeSays(), can = ways.includes(method) && /data-merge="merge"/.test(mergeStep()), drafts = draftThreads().length;
  const keep = mergeDialog.contains(document.activeElement) && document.activeElement.id;
  mergeDialog.innerHTML = `<div class="drawer-head"><h2 id="merge-title">Merge into ${base}</h2><button class="icon-btn" data-mg="close" title="Close (Esc)" aria-label="Close" autofocus>${uiIcon('<path d="m4 4 8 8M12 4l-8 8"/>')}</button></div>` +
    `<div class="rv-body"><p class="muted">Merges ${prTarget()}${asViewer()}.</p>` +
    (seen.status !== "CLEAN" && merge ? `<p class="warn">${merge.says.replace(/<(?!\/?b\b)[^>]*>/g, "")}.${can && goesAround(seen) ? " You may merge it all the same." : ""}</p>` : "") +
    (drafts && can ? `<p class="warn">${plural(drafts, "draft")} of yours ${drafts === 1 ? "isn't" : "aren't"} posted.</p>` : "") +
    (!can ? "" : (ways.length > 1 ? `<div class="seg" role="group" aria-label="How to merge">${ways.map(w => `<button data-way="${w}" class="${w === method ? "on" : ""}" aria-pressed="${w === method}">${WAYS[w][0]}</button>`).join("")}</div>` : "") +
      `<p class="muted">${what(base)}</p>` + (method === "REBASE" ? "" :
        `<label class="rv-sum"><span>Title</span><input id="merge-words" type="text" value="${esc(words[method].title)}" autocomplete="off"></label>` +
        `<label class="rv-sum"><span>Message</span><textarea id="merge-more" rows="6">${esc(words[method].body)}</textarea></label>`)) +
    (error ? `<p class="err" role="alert">${esc(sentence(error))}</p>` : "") +
    `<div class="rv-foot"><button class="btn" data-mg="close">Cancel</button>${can ? `<button class="btn primary" data-mg="merge"${busy ? " disabled>Merging…" : `>${act}${goesAround(seen) ? " anyway" : ""}`}</button>` : ""}</div></div>`;
  holdStill(mergeDialog, busy);
  if (keep) document.getElementById(keep)?.focus();
}

async function merge() {
  keepMergeWords();
  const {seen, method, words} = MERGING;
  Object.assign(MERGING, {error: "", busy: true});
  renderMerge();
  try {
    await threadOp({op: "merge", method, ...words[method], seen});
    MERGING = null;
    mergeDialog.close();
    toast(`Merged into ${seen.base}`);
  } catch (e) {
    Object.assign(MERGING, {error: e.message, busy: false});
    // The keyboard goes to the button that closes it, as when it opened: no key merges by accident.
    if (mergeDialog.open) { renderMerge(); $("[data-mg='close']", mergeDialog).focus(); }
    else { MERGING = null; toast(reason(e)); }  // closed meanwhile
  }
}

mergeDialog.addEventListener("close", () => { if (MERGING && !MERGING.busy) MERGING = null; });
mergeDialog.addEventListener("click", e => {
  const on = name => e.target.closest(`[data-${name}]`), way = on("way"), act = on("mg");
  if (act && act.dataset.mg === "close") mergeDialog.close();
  else if (way) { keepMergeWords(); MERGING.method = way.dataset.way; renderMerge(); $(`[data-way="${way.dataset.way}"]`, mergeDialog).focus(); }
  else if (act && e.isTrusted) merge();  // the reader's own click: an agent's js command can click too
});

function renderConversation() {
  renderReviewers();
  const main = conversation(), list = [...THREADS.values()].filter(t => !t.path && t !== main).sort((a, b) => a.created - b.created);
  if (main.entries.length || GH) list.unshift(main);
  const here = EDITING && EDITING.fi == null && EDITING.thread;
  const ta = here && $(".note.composer textarea", convEl);
  if (ta) { EDITING.draft = ta.value; EDITING.caret = document.activeElement === ta ? [ta.selectionStart, ta.selectionEnd] : null; }
  const html = list.map(t => threadHTML(null, t, false)).join("");
  if (html === convEl._html && !here) return;
  const below = readingAnchor && filesEl.offsetTop;
  convEl._html = html;
  convEl.hidden = !html;
  convEl.innerHTML = html;
  fitDescription();
  // Comments that arrive while the reader is in a file don't move it.
  if (readingAnchor) mainEl.scrollTop += filesEl.offsetTop - below;
  if (here && EDITING.caret) {
    const box = $(".note.composer textarea", convEl);
    if (box) { box.focus({preventScroll: true}); box.setSelectionRange(...EDITING.caret); }
  }
  if (FIRST) return;  // the files are drawn once the reader is back where they were
  renderNear();
  drawRailSoon();
}

async function refreshGitHub(btn) {
  if (btn) btn.disabled = true;
  try { await threadOp({op: "refresh"}); } catch (e) { toast(reason(e)); }
  if (btn && btn.isConnected) btn.disabled = false;
}

// Clicks in threads and composers, in a file's card or in the conversation.
function threadClick(f, t) {
  const cmp = t.closest("[data-cmp]");
  if (cmp) { if (!cmp.disabled) composeSend(f, cmp.closest(".note"), cmp.dataset.cmp); return true; }
  const chip = t.closest("[data-cmp-chip]");
  if (chip) {
    // It goes after the reader's own words, and in place of another chip's.
    const box = chip.closest(".note"), ta = $("textarea", box), text = chip.dataset.cmpChip, own = ta.value.trim();
    ta.value = !own || $$("[data-cmp-chip]", box).some(c => c.dataset.cmpChip === own) ? text : `${own} ${text}`;
    ta.focus();
    return true;
  }
  const th = t.closest("[data-th]");
  if (!th) return false;
  if (th.dataset.th === "refresh") refreshGitHub(th);
  else threadAction(f, th.closest(".thread").dataset.thread, th.dataset.th, th.dataset.entry, th);
  return true;
}

// Shows a thread at its lines or in the conversation, and there an entry of it.
let THREAD_SHOWN = null;
function goThread(id, entry) {
  const t = THREADS.get(id);
  if (!t) { toast("That thread is gone"); return false; }
  THREAD_SHOWN = id;
  setFolded(t, false);
  if (!t.path) {
    convEl._html = null;
    renderConversation();
    const el = $(entry ? `.en[data-entry="${CSS.escape(entry)}"]` : `.thread[data-thread="${CSS.escape(id)}"]`, convEl);
    if (el) { el.scrollIntoView({block: "start"}); el.classList.add("flash"); setTimeout(() => el.classList.remove("flash"), 1400); }
    return !!el;
  }
  const f = BY_PATH.get(t.path);
  if (!f) {
    const url = t.entries.find(e => e.github?.url)?.github.url;
    openThreadsDrawer();
    toast(`${t.path} isn't in this change`, "See it on GitHub", url && (() => window.open(onGitHub(url), "_blank", "noopener")));
    return false;
  }
  if (isHidden(f)) { offerHidden(f, () => goThread(id, entry)); return false; }
  if (isCollapsed(f)) setCollapsed(f, false);
  const [l] = t.line ? rowsAt(f, t.line, t.line, t.side) : [];
  if (l) revealLine(f, l.hi, l.li, false); else goFile(f);
  renderCard(f);
  const el = $(`.thread[data-thread="${CSS.escape(id)}"]`, getCard(f).inner);
  if (el) {
    el.scrollIntoView({block: "nearest"});
    el.classList.add("flash");
    setTimeout(() => el.classList.remove("flash"), 1400);
  }
  return true;
}

function threadPill(f) {
  const list = fileThreads(f);
  if (!list.length) return "";
  const waiting = list.filter(t => t.status && (t.status.asking || t.status.running)).length;
  const says = `${plural(list.length, "thread")} in this file` + (waiting ? `, ${waiting} waiting for the agent` : "");
  return `<button class="btn th-pill${waiting ? " wait" : ""}" data-act="threads" title="${says}" aria-label="${says}">${TALK}${fmt(list.length)}</button>`;
}

// Goes from one of the file's threads to the next, from its first.
function stepThread(f) {
  const list = fileThreads(f).sort((a, b) => (a.line || 0) - (b.line || 0));
  if (list.length) goThread(list[(list.findIndex(t => t.id === THREAD_SHOWN) + 1) % list.length].id);
}

// The threads drawer: every thread on the change, and which wait for someone.
const THREAD_FILTERS = {all: ["All", () => true],
  waiting: ["Open questions", t => waitingForReply(t)],
  author: ["Waiting for the author", t => t.status && t.status.reply === "unanswered"],
  agent: ["Waiting for the agent", t => t.status && (t.status.asking || t.status.running)],
  drafts: ["Drafts", t => t.status && t.status.draft],
  checks: ["Experiments", t => t.entries.some(e => e.experiment)],
  resolved: ["Resolved", t => t.status && t.status.resolved]};
let THREAD_FILTER = "all";

// The threads alone in the diff, as a set of marks: files without one hide, other rows fold, and n and N step from
// thread to thread.
function threadsLens(on) {
  if (!on) { if (LENS && LENS.threads) setLens(null); return; }
  const lines = [], files = [];
  for (const t of THREADS.values()) {
    if (!t.path || !BY_PATH.has(t.path)) continue;
    const f = BY_PATH.get(t.path);
    // A thread whose lines no row of the diff shows marks its file as a whole.
    if (!t.line || (t.status && t.status.outdated) || !rowsAt(f, t.line, t.line, t.side).length) files.push(t.path);
    else lines.push({path: t.path, line: t.start || t.line, to: t.line, side: t.side});
  }
  // As threads come and go, the reader's choice of whether the rest shows stays.
  const showing = LENS && LENS.threads;
  let made;
  try { made = makeLens({name: "Threads", lines, files, only: showing ? LENS.only : true}); }
  catch (e) { if (showing) setLens(null); toast("No thread is at lines of the diff"); return; }
  made.lens.threads = true;
  setLens(made.lens);
}

// The review the reader posts: their drafts, a summary and a verdict, as one review on GitHub. What's posted is what
// the dialog showed; the server checks that each draft is still that. What the reader wrote and chose stays until it is
// posted, also when they close the dialog.
const reviewDialog = $("#review-dialog");
let REVIEW = null;  // {items: Map(thread id -> {body, resolve, off}), event, summary, error, busy}

// The threads to count and list: a description that nobody answered isn't one.
const spokenThreads = () => [...THREADS.values()].filter(t => t.draft || !t.entries.every(describes));
const draftThreads = () => [...THREADS.values()].filter(t => t.draft && t.draft.body.trim())
  .sort((a, b) => (a.path || "") < (b.path || "") ? -1 : (a.path || "") > (b.path || "") ? 1 : (a.line || 0) - (b.line || 0));

// GitHub takes a new comment only on lines its diff shows. One whose lines a later commit changed has only their old
// numbers, which other lines have now.
function outsideDiff(t) {
  if (t.github || !t.path || !t.line) return false;
  const f = BY_PATH.get(t.path);
  return !f || !!t.moved || !rowsAt(f, t.line, t.line, t.side).length;
}

// The page requests the immutable review's analysis only after a paint.
// Completing it updates one fixed-height control, never the diff or its order.
const analysisDialog = $("#analysis-dialog");
const symbolHost = META.comparisonSymbols || (HOST?.symbols ? HOST : null);
const symbols = symbolHost && symbolInspector(symbolHost, {esc, tokenizeFile, paint, mainEl,
  fileAt: index => FILES[index],
  tokens: (text, family, state) => tokenize(text, LANGDEF[family], state),
  layout() { renderNear(); updateRailView(); },
  locate(point, side) {
    const f = (side === "old" && BY_OLD_PATH.get(point.path)) || BY_PATH.get(point.path);
    const line = f && rowsAt(f, point.line, point.line, side)[0];
    if (!line) return null;
    return () => {
      if (analysisDialog.open) analysisDialog.close();
      goFile(f);
      revealLine(f, line.hi, line.li, false);
    };
  }
});
const analysisButton = $("#analysis-btn");
const analysisHost = META.comparisonAnalysis || (HOST?.analysis ? HOST : null);
let analysisReport = null, analysisFilter = "", includeSpeculative = false;

function visibleFinding(f) {
  return (includeSpeculative || f.confidence !== "speculative") && (!analysisFilter || analysisFilter === f.kind);
}

function confidenceTag(level) {
  const label = {direct: "Direct", likely: "Likely", speculative: "Speculative"}[level];
  if (!label) return "";
  const title = level === "direct" ? "The compared expressions or declarations show this edit directly." :
    level === "likely" ? "Syntax suggests this interpretation. Check the surrounding code." : "This interpretation relies on incomplete evidence.";
  return `<span class="tag confidence" title="${title}">${label}</span>`;
}

function scheduleAnalysis() {
  // Two animation frames can still precede Chrome's first visible paint.
  // Some browsers don't expose paint entries, including in embedded views.
  const afterFrame = () => requestAnimationFrame(() => requestAnimationFrame(loadAnalysis));
  if (!window.PerformanceObserver?.supportedEntryTypes?.includes("paint") ||
      performance.getEntriesByName("first-contentful-paint").length) return afterFrame();
  const observer = new PerformanceObserver(entries => {
    if (!entries.getEntriesByName("first-contentful-paint").length) return;
    clearTimeout(fallback);
    observer.disconnect();
    loadAnalysis();
  });
  const fallback = setTimeout(() => { observer.disconnect(); afterFrame(); }, 1000);
  observer.observe({type: "paint", buffered: true});
}

async function loadAnalysis() {
  const count = $("#analysis-count");
  count.textContent = "Checking…";
  try {
    const query = analysisQuery({focus: currentFile()?.path || ""});
    const response = await fetch("/api/analysis?" + query, {headers: {"X-Lens-Token": analysisHost.token}});
    if (!response.ok) throw new Error();
    const report = await response.json();
    if (report.build !== analysisHost.build || report.since !== analysisHost.since || !Array.isArray(report.findings)) throw new Error();
    analysisReport = report;
    const permissions = report.findings.filter(f => f.permission);
    if (permissions.length) {
      const button = $("#permissions-btn");
      const high = permissions.filter(f => f.permission.high).length;
      const label = plural(permissions.length, "permission change") + (high ? ", " + high + " high risk" : "");
      button.title = "Review " + label;
      button.setAttribute("aria-label", button.title);
      button.querySelector(".count").textContent = permissions.length;
      button.classList.toggle("high", !!high);
      button.hidden = false;
    }
    const main = report.findings.filter(f => f.confidence !== "speculative").length;
    count.textContent = main ? (report.truncated ? `First ${main}` : plural(main, "finding")) :
      report.skipped || report.incompletePermissions?.length ? "Incomplete" :
      report.findings.length ? `${report.findings.length} speculative` :
      report.checked ? "No findings" : "No eligible edits";
    count.dataset.base = count.textContent;
    if (report.context && report.hasProtections) updateProtected({checks: true});
  } catch {
    analysisReport = {error: true};
    count.textContent = "Unavailable";
  }
  if (analysisDialog.open) renderAnalysis();
}

function analysisQuery(params) {
  const query = new URLSearchParams({build: analysisHost.build, ...params});
  if (analysisHost.since) query.set("since", analysisHost.since);
  return query;
}

const checkedImpacts = new Map();
function impactHTML(impact, attempted = false) {
  if (!impact.symbol) return "<p>No enclosing function could be identified.</p>";
  // The type check confirms calls, or leaves the ones it couldn't resolve as possible. When it did either to every
  // call, the headline says so once, and a call carries a tag only in a list that mixes the two.
  const sites = [...impact.calls || [], ...impact.tests || []];
  const confirmed = sites.filter(site => site.confirmed).length;
  const outcome = !impact.checked || !sites.length ? "" : confirmed === sites.length ? "all" : !confirmed ? "none" : "mixed";
  const group = (title, items) => !items?.length ? "" : `<strong>${title}</strong>` +
    [...byPath(items)].map(([path, inFile]) => `<div class="file-group">${pathHTML(path)}<ul>` + inFile.map(site => {
      const label = "Line " + site.line;
      const link = BY_PATH.has(site.path) ?
        `<button class="link" data-jump="${esc(site.path)}" data-line="${site.line}" title="Go to ${esc(site.path)}:${site.line}">${label}</button>` : label;
      const omitted = site.usesDefault ? ` · Uses the default for <strong>${esc(site.usesDefault)}</strong>` :
        site.omits ? ` · Omits <strong>${esc(site.omits)}</strong>` : site.dynamic ? " · Interface call" : "";
      const evidence = outcome !== "mixed" ? "" : site.confirmed ?
        '<span class="tag confirmed" title="The type checker resolved this call to the edited declaration">Confirmed</span> ' :
        '<span class="tag" title="The name matches, but the target is unresolved">Possible</span> ';
      const effect = site.effect ? `<p><strong>${esc(site.effect)}</strong></p>` : "";
      return `<li>${evidence}${link}${omitted}<code>${esc(site.code)}</code>${effect}</li>`;
    }).join("") + "</ul></div>").join("");
  const scope = impact.changedOnly ? "Captured changed files only." : "Searched the reviewed revision.";
  const limited = impact.partial ? " Results are partial." : "";
  const defaults = (impact.calls || []).filter(site => site.omits);
  const count = defaults.length ? `<p>${defaults.length === 1 ? "One listed call omits" : defaults.length + " listed calls omit"} ` +
    `<strong>${esc(defaults[0].omits)}</strong> and may use the new default.</p>` : "";
  const compiler = esc(impact.checker || "");
  const subject = `<code>${esc(impact.symbol)}</code>`;
  const headline = impact.web ? `Possible uses of ${subject} from names, JSX and explicit types. No project type check ran.` :
    outcome === "all" ? `Calls to ${subject}, each confirmed by the ${compiler} type check.` :
    outcome === "none" ? `Possible calls to ${subject}: the names match, but the ${compiler} type check could not resolve them.` :
    impact.checked ? `Calls to ${subject} after the ${compiler} type check.` :
    `Possible calls to ${subject} based on names in the source.`;
  const check = !impact.checker || impact.checked ? "" : attempted ?
    `<p>${compiler} could not resolve this declaration in the available files. Showing name matches.</p>` :
    `<div data-check-status role="status">` + (impact.explicit ?
      `<p>Check this folder with the local ${compiler} compiler in the macOS sandbox.</p><button class="btn" data-check-types>Check ${compiler} types</button>` :
      `<p>Checking ${compiler} types…</p>`) + "</div>";
  return `<p>${headline} ${scope}${limited}</p>` + check +
    count + (group(impact.web ? "References" : "Call sites", impact.calls) + group("Tests", impact.tests) || "<p>No matching references found in the files checked.</p>") +
    (impact.calls?.some(c => c.caller) && (!impact.checker || impact.checked || impact.explicit || attempted) ?
      '<div data-paths><button class="btn" data-trace-paths>Trace callers</button></div>' : "");
}

const flowLabels = {input: "Trace external input", decision: "Trace decision", error: "Trace error"};
function valueFlowHTML(result, item) {
  const missing = item.nullFlow;
  const mode = item.flowKind;
  if (result.unavailable) return "<p>The captured source could not establish this trace.</p>";
  const paths = result.paths || [];
  const scope = result.typed ? "Go types checked where available." : "Possible calls matched by name in the same folder and scope.";
  const limit = (result.changedOnly ? " Captured changed files only." : "") +
    (result.partial ? " Some paths could not be followed." : "");
  const intro = `<p>${scope}${limit} No project code ran.</p>`;
  const step = s => {
    const label = esc(s.path) + ":" + s.line;
    const link = BY_PATH.has(s.path) ?
      `<button class="link" data-jump="${esc(s.path)}" data-line="${s.line}">${label}</button>` : label;
    return `<li><code>${esc(s.detail)}</code><span>${link}</span></li>`;
  };
  if (mode) {
    if (!paths.length) return intro + "<p>No supported use could be traced in the available source.</p>";
    const guard = item.kind === "Authorization check removed";
    const title = guard ? "Callers and remaining code" :
      ({decision: "Where the decision is used", input: "Where the input goes", error: "How the error is handled"})[mode];
    const note = guard ? "The missing check alone cannot establish whether access is granted." :
      mode === "input" ? "The source is identified by its spelling. Other validation may apply." :
      mode === "error" ? "The trace describes a possible error path." : "The decision is inferred from names in the code.";
    return paths.map(p => `<div class="value-flow"><strong>${esc(title)}</strong><ol>${p.steps.map(step).join("")}</ol></div>`).join("") +
      `<p>${note}</p>` + intro;
  }
  if (!paths.length) {
    const stop = result.barrier ? `<div class="value-flow"><strong>With ${esc(missing)} on entry</strong><ol>${step(result.barrier)}</ol></div>` : "";
    return stop + intro + `<p>Could not trace ${esc(missing)} through this parameter to a dereference. Other paths may exist.</p>`;
  }
  return paths.map(p => {
    const description = p.hypothetical ?
      `<strong>What if ${esc(missing)} enters this function?</strong><p>No caller supplying that value was traced.</p>` :
      `<strong>Possible path from a supplied ${esc(missing)}</strong>`;
    return `<div class="value-flow reaches-access">${description}<ol>${p.steps.map(step).join("")}</ol></div>`;
  }).join("") + intro;
}

function historyHTML(history) {
  const gh = META.github;
  const recent = (history.recent || []).map(c => {
    const sha = esc(c.sha.slice(0, 8));
    const link = gh ? `<a class="link" target="_blank" rel="noopener noreferrer" href="https://github.com/${esc(gh.owner)}/${esc(gh.repo)}/commit/${esc(c.sha)}">${sha}</a>` : sha;
    return `<li><span class="muted">${esc(c.date)} · <code>${link}</code></span> ${esc(c.subject)}</li>`;
  }).join("");
  const companions = (history.companions || []).map(c =>
    `<li>${esc(c.path)} · ${c.together} of ${history.eligible} edits</li>`).join("");
  return `<p>${history.edits} of the last ${plural(history.window, "commit")} through the base touched this path.</p>` +
    (recent ? `<ul>${recent}</ul>` : "") + (companions ? `<strong>Often changed together</strong>` +
    `<p>Outside this diff. Counts exclude commits touching more than 60 files.</p><ul>${companions}</ul>` : "");
}

// Each lookup can finish independently. Update only its own open disclosure,
// preserving the reader's input and selection in the rest of the dialog.
async function loadFindingContext(details, part) {
  const target = details.querySelector("[data-part=" + part + "]");
  if (part === "impact" && checkedImpacts.has(details.dataset.context)) {
    target.innerHTML = impactHTML(checkedImpacts.get(details.dataset.context), true);
    return;
  }
  const query = analysisQuery({part, finding: details.dataset.context});
  try {
    const response = await fetch("/api/analysis/context?" + query, {headers: {"X-Lens-Token": analysisHost.token}});
    if (!response.ok) throw new Error();
    const result = await response.json();
    if (!details.isConnected) return;
    if (part === "flow") {
      target.innerHTML = valueFlowHTML(result, analysisReport.findings[details.dataset.context]);
      return;
    }
    target.innerHTML = part === "impact" ? impactHTML(result) : historyHTML(result);
    if (part === "impact" && result.checker && !result.explicit) checkTypes(details);
  } catch {
    delete details.dataset.requested;
    target.textContent = part === "flow" ? "Value trace unavailable. Reopen to retry." :
      part === "impact" ? "Call sites unavailable." : "Base history unavailable.";
  }
}

async function checkTypes(details) {
  const target = details.querySelector("[data-part=impact]");
  const status = target.querySelector("[data-check-status]");
  const finding = details.dataset.context;
  if (!status || status.dataset.pending) return;
  status.dataset.pending = "true";
  status.innerHTML = "<p>Checking types…</p>";
  try {
    const response = await fetch("/api/analysis/context?" + analysisQuery({part: "bindings", finding}),
      {headers: {"X-Lens-Token": analysisHost.token}});
    if (!response.ok) throw new Error();
    const result = await response.json();
    checkedImpacts.set(finding, result);
    if (details.isConnected) target.innerHTML = impactHTML(result, true);
  } catch {
    status.textContent = "Type check unavailable. Showing name matches.";
  }
}

function jumpFromAnalysis(path, line, side = "new") {
  const file = BY_PATH.get(path);
  if (!file) return;
  analysisDialog.close();
  if (ORDER[file.pos] !== file) {
    if (LENS?.only) setLens(null);
    clearAllFilters();
  }
  run({do: "goto", path, line, side}).then(r => { if (!r.ok) toast(reason(r.error)); });
}

function logicHTML({left, right, rows}) {
  const result = rows.find(row => row.before !== row.after)?.after;
  return `<details><summary>What if only one condition is true?</summary>` +
    `<p>The result changes from <strong>${!result}</strong> to <strong>${result}</strong> in the highlighted rows. No project code ran.</p>` +
    `<table aria-label="Boolean comparison"><thead><tr><th>${esc(left)}</th><th>${esc(right)}</th><th>Before</th><th>After</th></tr></thead><tbody>` +
    rows.map(row => `<tr class="${row.before !== row.after ? "changed" : ""}">` +
      `<td>${row.left}</td><td>${row.right}</td><td>${row.before}</td><td>${row.after}</td></tr>`).join("") +
    "</tbody></table></details>";
}

// Match IAM globs without compiling untrusted input into a RegExp.
// Iterate Unicode code points so '?' agrees with the static comparison.
function patternMatches(pattern, value) {
  pattern = Array.from(pattern);
  let i = 0, j = 0, star = -1, restart = 0;
  while (j < value.length) {
    if (pattern[i] === "*") {
      star = i++;
      restart = j;
    } else if (pattern[i] === "?" || pattern[i] === value[j]) {
      i++;
      j++;
    } else if (star >= 0) {
      i = star + 1;
      j = ++restart;
    } else return false;
  }
  while (pattern[i] === "*") i++;
  return i === pattern.length;
}

function patternResult(patterns, resource, text) {
  const {before, after, exceptBefore, exceptAfter} = patterns;
  if (!text || (resource ? /[*?]/.test(text) : !/^[a-z0-9-]+:[a-z0-9-]+$/i.test(text))) return null;
  const value = Array.from(resource ? text : text.toLowerCase());
  const match = (list, except) => {
    if (!list) return "No statement";
    const included = list.some(p => patternMatches(p, value)) !== !!except;
    return included ? "Matches" : "No match";
  };
  return [match(before, exceptBefore), match(after, exceptAfter)];
}

// Only search for a concrete example when the reviewer opens this row.
// Leave the field blank unless the example actually distinguishes the sides.
function patternExample(patterns, resource) {
  if (!patterns.before || !patterns.after) return "";
  const parts = [...patterns.after, ...patterns.before];
  if (parts.length > 32 || parts.some(p => p.length > 256)) return "";
  const candidates = resource ? [] : ["s3:PutObject", "s3:GetObject", "lambda:InvokeFunction"];
  for (const p of parts.slice(0, 8)) {
    if (!/[*?]/.test(p)) candidates.push(p);
    else if (resource) candidates.push(p.replaceAll("?", "x").replaceAll("*", p.endsWith("/*") ? "example" : "-example"));
  }
  for (const text of candidates) {
    const result = patternResult(patterns, resource, text);
    if (result && result[0] !== result[1]) return text;
  }
  return "";
}

function comparePattern(input, suggest = false) {
  const permission = analysisReport.findings[input.dataset.pattern].permission;
  const patterns = permission[input.dataset.field];
  const resource = input.dataset.field === "resources";
  // The queued toggle can arrive after the reviewer has started editing.
  if (suggest && !input.value && input !== document.activeElement) input.value = patternExample(patterns, resource);
  const text = input.value.trim();
  const result = patternResult(patterns, resource, text);
  const row = input.closest("tr");
  input.setAttribute("aria-invalid", String(!!text && !result));
  row.cells[1].textContent = result ? result[0] : text ? "Invalid" : "—";
  row.cells[2].textContent = result ? result[1] : "—";
  row.classList.toggle("changed", !!result && result[0] !== result[1]);
}

function patternPreview(index, field) {
  const resource = field === "resources";
  const kind = resource ? "resource" : "action";
  const example = resource ? "Resource ARN" : "s3:PutObject";
  const note = resource ? "Tests case-sensitive Resource patterns. Template references stay symbolic." :
    "Tests Action patterns and NotAction exclusions. Resource applicability is unchecked.";
  return `<details data-pattern-example><summary>What if I request a different ${kind}?</summary>` +
    `<p>${note} A match can appear in either an Allow or a Deny statement. No AWS request is sent.</p>` +
    `<table class="iam-patterns" aria-label="IAM ${kind} patterns"><thead><tr><th>${resource ? "Resource" : "Action"}</th><th>Before</th><th>After</th></tr></thead><tbody>` +
    `<tr><td class="search-wrap"><input data-pattern="${index}" data-field="${field}" maxlength="2048" autocomplete="off" aria-label="Try an IAM ${kind}" placeholder="${example}"></td>` +
    '<td aria-live="polite">—</td><td aria-live="polite">—</td></tr></tbody></table></details>';
}

function permissionPreview({cases, actions, resources, lambda}, index) {
  if (actions || resources) return (actions ? patternPreview(index, "actions") : "") +
    (resources ? patternPreview(index, "resources") : "");
  if (!cases) return "";
  const question = lambda ? "What if the invocation target changes?" : "What if the caller changes?";
  return `<details><summary>${question}</summary>` +
    (lambda ? '<p>Each example tests the changed ARN pattern in isolation. Other statements and conditions can affect access.</p>' : "") +
    `<table aria-label="Rule comparison"><thead><tr><th>${lambda ? "Target" : "Caller"}</th><th>Before</th><th>After</th></tr></thead><tbody>` +
    cases.map(row => `<tr class="${row.before !== row.after ? "changed" : ""}">` +
      `<td>${esc(row.actor)}</td><td>${esc(row.before)}</td><td>${esc(row.after)}</td></tr>`).join("") +
    "</tbody></table></details>";
}

// A declaration shows one part per line, such as a token's scopes, so a long list never breaks
// inside a part, and an added or removed part stands on a line of its own. Other values stay whole.
function changeParts(value) {
  if (!value || value === "No declaration") return [];
  const own = value.replace(/^Inherited · /, ""), note = own === value ? "" : " · inherited";
  const parts = own.split(", ");
  return (parts.every(part => /^[\w.-]+(: [\w-]+)?$/.test(part)) ? parts : [own]).map(part => part + note);
}

function findingPair(item) {
  const change = item.permission?.lambda;
  if (!change) {
    const parts = item.permission ? changeParts : value => value ? [value] : [];
    return changeRowsHTML(parts(item.before), parts(item.after));
  }
  const condition = change.condition ? " if " + esc(change.condition) : "";
  const patterns = (sign, broad) => change.targets.map(base =>
    `${sign} ${esc(base)}<strong>${broad ? "*" : ":*"}</strong>`).join("<br>");
  return `<p class="permission-subject"><b>${esc(change.operation)}</b> for ${esc(change.identity)}${condition}</p>` +
    `<div class="finding-pair"><code>${patterns("−", !change.wider)}</code><code>${patterns("+", change.wider)}</code></div>`;
}

// The file's path heads its findings, so a finding names only its line. A caveat said once for
// several findings isn't repeated here, and Direct shows only beside a weaker level.
function findingHTML(item, index, said, direct) {
  const changed = item.cases?.find(c => c.before !== c.after);
  const scenario = item.whatIf;
  const preview = item.logic ? logicHTML(item.logic) : scenario ? `<details><summary>What if ${esc(scenario.condition)}?</summary>` +
    `<p><strong>Before</strong> ${esc(scenario.before)}</p><p><strong>After</strong> ${esc(scenario.after)}</p>` +
    `<p>No project code ran.</p></details>` :
    item.cases?.length ? `<details data-cases="${index}"><summary>` +
      (changed ? `What if the value is ${changed.input}?` : "Try an integer") + "</summary></details>" : "";
  const permission = item.permission;
  const impact = permission ? "" : `<details data-context="${index}"><summary>Blast radius</summary>` +
    (symbols?.supports(BY_PATH.get(item.path)) ? `<button class="btn" data-inspect="${index}">Inspect symbols</button>` : "") +
    `<div data-part="impact"><p>Looking for call sites…</p></div></details>`;
  const traceLabel = item.nullFlow ? "Trace " + item.nullFlow + " value" : flowLabels[item.flowKind];
  const flow = traceLabel ? `<details data-context="${index}"><summary>${esc(traceLabel)}</summary>` +
    '<div data-part="flow"><p>Following assignments and calls…</p></div></details>' : "";
  const context = analysisReport.context ? flow + impact : "";
  const location = item.removed ? "Old line " + item.oldLine : "Line " + item.line;
  const badge = permission?.high ? '<span class="tag high">High risk</span>' : "";
  return `<section class="finding"><div class="finding-head">${badge}<strong>${esc(permission?.title || item.kind)}</strong>` +
    (direct || item.confidence !== "direct" ? confidenceTag(item.confidence) : "") +
    `<button class="link" data-finding="${index}" title="Go to the changed line in ${esc(item.path)}">${location}</button></div>` +
    findingPair(item) + (item.evidence ? `<p>${esc(item.evidence)}</p>` : "") +
    (permission ? (permission.detail === said ? "" : `<p>${esc(permission.detail)}</p>`) + permissionPreview(permission, index) : "") +
    preview + context + "</section>";
}

// The access graph is requested only when opened. Requests carry no source
// paths or revisions other than the existing pinned comparison token.
async function accessRequest(body) {
  const response = await fetch("/api/analysis/access?" + analysisQuery({}), {
    method: "POST", headers: {"Content-Type": "application/json", "X-Lens-Token": analysisHost.token},
    body: JSON.stringify(body)
  });
  if (!response.ok) throw new Error("Could not compare this request.");
  return response.json();
}

function accessSelect(id, caption, labels) {
  return `<div class="access-field"><span>${esc(caption)}</span><lens-select id="${id}" aria-label="${esc(caption)}">` +
    labels.map((label, i) => `<option value="${i}">${esc(label)}</option>`).join("") + "</lens-select></div>";
}

function accessEvidenceHTML(rule, side) {
  const label = esc(rule.path) + ":" + rule.line;
  const source = BY_PATH.has(rule.path) ?
    `<button type="button" class="link" data-jump="${esc(rule.path)}" data-side="${side}" data-line="${rule.line}">${label}</button>` : label;
  return `<li>${esc(rule.label)}<br>${source}</li>`;
}

function decisionHTML(label, decision, side) {
  return `<div><span class="muted">${label}</span> <strong>${esc(decision.result)}</strong><p>${esc(decision.reason)}</p>` +
    (decision.evidence?.length ? `<ol>${decision.evidence.map(e => accessEvidenceHTML(e, side)).join("")}</ol>` : "") + "</div>";
}

// Recheck saved requests after first paint. Keep this independent of the
// simulator so a delayed result cannot replace the form being edited.
let protectionVersion = 0, protectedChecks = [], checksUnavailable = false;
function protectedHTML() {
  if (checksUnavailable) return '<p>Saved access checks are unavailable. <button class="link" data-check-retry>Retry</button></p>';
  if (!protectedChecks.length) return "";
  const changed = protectedChecks.filter(c => c.status !== "Passed").length;
  return `<details class="access-panel"${changed ? " open" : ""}><summary>Protected behavior · ${changed ?
    plural(changed, "check") + " to review" : plural(protectedChecks.length, "check") + " passed"}</summary>` +
    protectedChecks.map(c => `<div class="protected-item"><strong class="${c.status === "Passed" ? "access-lost" : "access-gained"}">${esc(c.status)}</strong> ` +
      `${esc(c.identity)} · ${esc(c.action)} on ${esc(c.resource)}<p>${esc(c.scope)} · Expected ${esc(c.expected)} · Observed ${esc(c.actual)}</p>` +
      (c.context ? "<details><summary>Request context</summary>" +
        Object.entries(c.context).map(([k, v]) => `<p><code>${esc(k)} = ${esc(v)}</code></p>`).join("") + "</details>" : "") +
      (c.evidence?.length ? `<ol>${c.evidence.map(e => accessEvidenceHTML(e, "new")).join("")}</ol>` : "") +
      `<button class="link" data-forget="${esc(c.id)}">Stop checking</button></div>`).join("") + "</details>";
}

async function updateProtected(body) {
  const version = ++protectionVersion;
  try {
    const results = await accessRequest(body);
    if (version !== protectionVersion) return;
    protectedChecks = results;
    checksUnavailable = false;
  } catch {
    if (version !== protectionVersion) return;
    if (!body.checks) throw new Error("Could not update this local check.");
    checksUnavailable = true;
  }
  const area = $("#analysis-body [data-protections]");
  if (area) area.innerHTML = protectedHTML();
  const issues = protectedChecks.filter(c => c.status !== "Passed").length;
  const count = $("#analysis-count");
  if (issues || checksUnavailable) {
    count.textContent = issues ? plural(issues, "check") + " to review" : "Checks unavailable";
    count.classList.add("access-gained");
  } else {
    count.textContent = protectedChecks.length && !analysisReport.findings.length ?
      plural(protectedChecks.length, "check") + " passed" : count.dataset.base;
    count.classList.remove("access-gained");
  }
}

function protectButtons(output, result, index, query) {
  const options = ["before", "after"].filter(side => result[side].result !== "Unknown" &&
    (side === "after" || result.before.result !== result.after.result));
  if (!options.length) return;
  output.insertAdjacentHTML("beforeend", '<div class="access-save"><p>Save this request and its context on this computer. Recheck it in future local reviews of this repository.</p>' +
    '<div class="access-actions">' + options.map(side =>
      `<button type="button" class="btn" data-protect="${side}">Protect ${esc(result[side].result)}</button>`).join("") +
      '</div><p role="status"></p></div>');
  const status = output.querySelector("[role=status]");
  for (const button of output.querySelectorAll("[data-protect]")) button.addEventListener("click", async () => {
    const side = button.dataset.protect;
    status.textContent = "Saving…";
    try {
      await updateProtected({scope: index, query, protect: side});
      status.textContent = "Saved. Expected " + result[side].result + " in future reviews.";
    } catch (e) { status.textContent = sentence(e); }
  });
}

async function analysisContext(part, finding) {
  const params = finding == null ? {part} : {part, finding};
  const response = await fetch("/api/analysis/context?" + analysisQuery(params), {headers: {"X-Lens-Token": analysisHost.token}});
  if (!response.ok) throw new Error();
  return response.json();
}

async function traceAnalysisPaths(button) {
  const area = button.closest("[data-paths]");
  if (area.dataset.pending) return;
  area.dataset.pending = "true";
  button.textContent = "Tracing…";
  try {
    const result = await analysisContext("paths", button.closest("[data-context]").dataset.context);
    const paths = result.paths || [];
    area.innerHTML = "<strong>Possible caller paths</strong><p>Up to three calls deep. Names alone cannot confirm a path." +
      (result.changedOnly ? " Captured files only." : "") + (result.partial ? " Results are partial." : "") + "</p>" +
      (paths.length ? "<ul>" + paths.map(p => {
        const label = esc(p.path) + ":" + p.line;
        const source = BY_PATH.has(p.path) ? `<button class="link" data-jump="${esc(p.path)}" data-line="${p.line}">${label}</button>` : label;
        return `<li>${p.test ? "Test · " : ""}${source}<code>${p.steps.map(esc).join(" → ")}</code></li>`;
      }).join("") + "</ul>" : "<p>No further callers found in the files checked.</p>");
  } catch {
    delete area.dataset.pending;
    button.textContent = "Retry caller search";
  }
}

let behaviorHistoryRequest;
async function renderBehaviorHistory(area) {
  try {
    behaviorHistoryRequest ||= analysisContext("changes");
    const result = await behaviorHistoryRequest;
    if (!area.isConnected) return;
    const rows = result.updates || [];
    const direct = rows.some(row => row.confidence !== "direct");
    const counts = new Map();
    for (const row of rows) counts.set(row.state, (counts.get(row.state) || 0) + 1);
    const text = [...counts].map(([key, n]) => n + " " + key.toLowerCase()).join(" · ");
    area.innerHTML = '<details class="access-panel"><summary>Behavior since last review' + (text ? " · " + esc(text) : "") + '</summary>' +
      '<p>Compared both pushes to the same base. ' + plural(result.checked, "source file") + ' checked. ' +
      (result.quiet ? plural(result.quiet, "edited file") + " with no detected behavior change. " : "") +
      (result.skipped ? plural(result.skipped, "file") + " skipped. " : "") + (result.partial ? "Results are partial." : "") + "</p>" +
      // As in the findings: by file, before and after as rows, and Direct only beside a weaker level.
      [...byPath(rows)].map(([path, changes]) => `<div class="file-group">${pathHTML(path)}` + changes.map(row =>
        `<div class="behavior-change"><strong>${esc(row.state)}</strong> · ${esc(row.kind)} · ${esc(row.owner)}` +
        (direct || row.confidence !== "direct" ? " " + confidenceTag(row.confidence) : "") +
        changeRowsHTML(row.before ? [row.before] : [], row.after ? [row.after] : []) + "</div>").join("") + "</div>").join("") + "</details>";
  } catch {
    behaviorHistoryRequest = null;
    area.textContent = "Behavior comparison unavailable. Reopen Analysis to retry.";
  }
}

async function compareAccess(form, scope, index) {
  const output = form.querySelector("[data-decision]");
  const message = ++form.requestSequence;
  const query = {identity: scope.identities[+form.querySelector("lens-select").value],
    action: form.elements.operation.value.trim(), resource: form.elements.resource.value.trim(), context: Object.create(null)};
  for (const input of form.querySelectorAll("[data-guard]")) {
    if (input.value.trim()) query.context[input.dataset.guard] = input.value.trim();
  }
  if (!query.resource || !query.action || /[*?]/.test(query.resource + query.action)) {
    output.textContent = "Enter an operation and resource without wildcards.";
    return;
  }
  output.textContent = "Comparing policies…";
  try {
    const result = await accessRequest({scope: index, query});
    if (message !== form.requestSequence || !form.isConnected) return;
    output.innerHTML = decisionHTML("Before", result.before, "old") + decisionHTML("After", result.after, "new");
    protectButtons(output, result, index, query);
  } catch {
    if (message === form.requestSequence) output.textContent = "Comparison unavailable. Check your inputs or reopen the review.";
  }
}

function accessForm(root, scope, index) {
  const sample = scope.examples || [];
  const assignment = ["Google Cloud IAM", "Azure RBAC", "Terraform / OpenTofu"].includes(scope.platform);
  const field = (name, label, extra = "") => `<label class="access-field search-wrap"><span>${esc(label)}</span>` +
    `<input autocomplete="off" name="${name}" maxlength="2048" ${extra}></label>`;
  const examples = sample.map((row, i) =>
    `<li><strong class="access-${row.change.toLowerCase()}">${esc(row.change)}</strong> ` +
    `<button class="link" type="button" data-example="${i}">${esc(row.identity)} · ${esc(row.action)} on ${esc(row.resource)}</button></li>`).join("");
  const note = scope.platform === "Kubernetes RBAC" ? "Resources use namespace/group/resource. Related role manifests are limited to the same folder." :
    scope.platform === "GitHub Actions" ? "Compares requested token scopes. Event and repository restrictions can change the final token." :
    assignment ? "This checks role assignments only. No operations inside external roles are inferred." :
    scope.platform === "AWS IAM" ? "Checks the statements in this file. Missing condition values can make a result unknown. References stay symbolic." :
    "Checks the selected caller and declared rule path. Other matching paths can grant access.";
  root.innerHTML = `<p>${esc(note)}</p>` +
    (scope.partial ? "<p>Coverage is partial. Some declarations or examples could not be checked.</p>" : "") +
    (examples ? `<ul class="access-examples">${examples}</ul>` : "") +
    '<form class="access-form">' + accessSelect("access-identity", "Identity", scope.identities) +
    field("operation", assignment ? "Role" : "Operation", "required") + field("resource", assignment ? "Scope" : "Resource", "required") +
    (scope.keys || []).map((key, i) => field("context" + i, key, `data-guard="${esc(key)}"`)).join("") +
    '<div class="access-submit"><button type="submit" class="btn primary">Compare access</button></div>' +
    '<div data-decision aria-live="polite"></div></form>';
  const form = root.querySelector("form");
  form.requestSequence = 0;
  const update = () => compareAccess(form, scope, index);
  const choose = row => {
    form.querySelector("lens-select").value = String(scope.identities.indexOf(row.identity));
    form.elements.operation.value = row.action;
    form.elements.resource.value = row.resource;
    for (const input of form.querySelectorAll("[data-guard]")) input.value = row.context?.[input.dataset.guard] ?? "";
    update();
  };
  const reset = () => {
    form.requestSequence++;
    form.querySelector("[data-decision]").textContent = "Compare again to see the result for these inputs.";
  };
  form.addEventListener("input", reset);
  form.addEventListener("change", e => { if (e.target.matches("lens-select")) reset(); });
  form.addEventListener("submit", e => { e.preventDefault(); update(); });
  for (const button of root.querySelectorAll("[data-example]")) button.addEventListener("click", () => choose(sample[+button.dataset.example]));
  if (sample.length) choose(sample[0]);
}

async function openAccess(panel) {
  const root = panel.querySelector("[data-access]");
  root.textContent = "Following permission references…";
  try {
    const report = await accessRequest({});
    if (!root.isConnected) return;
    const scopes = report.scopes || [];
    const changes = scopes.flatMap(s => (s.examples || []).map(e => ({...e, key: s.label + "\n" + e.identity})));
    const count = status => new Set(changes.filter(e => e.change === status).map(e => e.key)).size;
    const updates = report.updates?.length ? "<strong>Since last review</strong><ul class=\"access-examples\">" +
      report.updates.map(u => `<li><strong>${esc(u.state)}</strong> ${esc(u.label)} · ${esc(u.path)}</li>`).join("") + "</ul>" : "";
    const totals = [count("Gained") ? count("Gained") + " gained" : "", count("Lost") ? count("Lost") + " lost" : ""].filter(Boolean).join(" · ");
    root.innerHTML = updates + (report.partial ? "<p>Some files could not be checked. Risk history may be incomplete.</p>" : "") +
      (scopes.length ? (totals ? `<p><strong>${totals}</strong> · Identities in sampled requests, per scope</p>` : "") +
        `<p>Local examples only. Results describe the captured policies and may differ from live access.</p>` +
        (scopes.length > 1 ? accessSelect("access-scope", "Policy scope", scopes.map(s => s.platform + " · " + s.label)) :
          `<strong>${esc(scopes[0].platform)} · ${esc(scopes[0].label)}</strong>`) + "<div data-access-form></div>" :
          "<p>No supported requests could be assembled for this comparison.</p>");
    if (!scopes.length) return;
    const select = root.querySelector("#access-scope");
    const display = () => {
      const index = select ? +select.value : 0;
      accessForm(root.querySelector("[data-access-form]"), scopes[index], index);
    };
    select?.addEventListener("change", display);
    display();
  } catch {
    root.textContent = "Access comparison unavailable. Close and reopen this section to retry.";
    delete panel.dataset.loaded;
  }
}

// Build tables on demand so opening a long list stays cheap.
$("#analysis-body").addEventListener("toggle", e => {
  const details = e.target;
  if (details.open && details.querySelector(":scope > [data-access]") && !details.dataset.loaded) {
    details.dataset.loaded = "true";
    return openAccess(details);
  }
  if (details.open && details.hasAttribute("data-pattern-example")) {
    details.removeAttribute("data-pattern-example");
    return comparePattern(details.querySelector("input"), true);
  }
  if (details.open && details.hasAttribute("data-context") && !details.dataset.requested) {
    details.dataset.requested = "true";
    loadFindingContext(details, details.querySelector("[data-part]").dataset.part);
    return;
  }
  if (!details.open || !details.matches("details[data-cases]") || details.querySelector("table")) return;
  const index = details.dataset.cases;
  const {cases, probe} = analysisReport.findings[index];
  details.insertAdjacentHTML("beforeend",
    `<p>Integer comparisons only. Highlighted inputs change the result. No project code ran.</p>` +
    `<table aria-label="Integer comparison preview"><thead><tr><th>Input</th><th>Before</th><th>After</th></tr></thead><tbody>` +
    cases.map(c => `<tr class="${c.before !== c.after ? "changed" : ""}"><td>${esc(c.input)}</td>` +
      `<td>${esc(c.before)}</td><td>${esc(c.after)}</td></tr>`).join("") +
    `</tbody><tfoot><tr><td class="search-wrap"><input data-probe="${index}" aria-label="Try an integer" placeholder="Try a value" ` +
    `inputmode="numeric" autocomplete="off"></td><td aria-live="polite">—</td><td aria-live="polite">—</td></tr></tfoot></table>` +
    (probe ? `<div class="probe-actions"><p>Run <code>${esc(probe)}</code> in the macOS sandbox with these inputs and save the results in a thread.</p>` +
      `<button class="btn" data-run-finding="${index}">Run both versions</button></div>` : ""));
}, true);

$("#analysis-body").addEventListener("input", e => {
  const input = e.target;
  if (input.hasAttribute("data-pattern")) return comparePattern(input);
  if (!input.hasAttribute("data-probe")) return;
  const {cases} = analysisReport.findings[input.dataset.probe];
  const text = input.value.trim(), value = Number(text);
  const valid = /^[+-]?\d+$/.test(text) && Number.isSafeInteger(value);
  // The rule includes each threshold and its two neighbors. Neither predicate
  // can change between adjacent samples, or outside the sampled range.
  const sample = valid && (cases.findLast(c => c.input <= value) || cases[0]);
  const row = input.closest("tr");
  input.setAttribute("aria-invalid", String(!!text && !valid));
  const button = input.closest("details").querySelector("[data-run-finding]");
  if (button) button.hidden = !!text && !valid;
  row.classList.toggle("changed", valid && sample.before !== sample.after);
  row.cells[1].textContent = valid ? sample.before : text ? "Invalid" : "—";
  row.cells[2].textContent = valid ? sample.after : "—";
});

async function runFinding(button) {
  if (button.dataset.running) return;
  const finding = button.dataset.runFinding, item = analysisReport.findings[finding];
  const input = button.closest("details").querySelector("input").value.trim();
  button.dataset.running = "true";
  try {
    const response = await fetch("/api/analysis/run?" + analysisQuery({finding}), {method: "POST",
      headers: {"Content-Type": "application/json", "X-Lens-Token": analysisHost.token},
      body: JSON.stringify({path: item.path, line: item.line, name: item.probe, input})});
    const result = await response.json();
    if (!response.ok) throw new Error(result.error || "Could not start the comparison");
    if (!button.isConnected || !analysisDialog.open) return;
    jumpFromAnalysis(item.path, item.line);
    if (THREADS.has(result.thread)) goThread(result.thread);
  } catch (error) {
    button.previousElementSibling.textContent = error.message;
  } finally { delete button.dataset.running; }
}

function permissionIssueFiles(files) {
  // Show a shared folder once. Each link still names and opens the full path.
  let folder = "";
  if (files.length > 1) {
    for (const part of files[0].path.split("/").slice(0, -1)) {
      const next = folder + part + "/";
      if (!files.every(f => f.path.startsWith(next))) break;
      folder = next;
    }
  }
  const file = ({path}) => {
    const label = pathHTML(path.slice(folder.length));
    return BY_PATH.has(path) ? `<button class="link" data-jump="${esc(path)}" title="Go to ${esc(path)}" aria-label="${esc(path)}">${label}</button>` : label;
  };
  const limit = 5;
  const more = files.length > limit ? `<details><summary>${plural(files.length - limit, "more file")}</summary>` +
    files.slice(limit).map(file).join("") + "</details>" : "";
  return (folder ? pathHTML(folder) : "") + files.slice(0, limit).map(file).join("") + more;
}

function permissionIssuesHTML({incompletePermissions = [], skippedPermissions = 0}) {
  if (!incompletePermissions.length) return "";
  const groups = byPath(incompletePermissions, issue => issue.reason);
  const reasons = {
    partial: "Only readable declarations were compared",
    syntax: "Invalid or unsupported syntax",
    unavailable: "Source unavailable in this review",
    size: "File exceeds the 512 KiB limit",
    limit: "Review limit reached",
  };
  // The server caps the paths it sends. Files beyond that cap were all skipped.
  const total = skippedPermissions + (groups.get("partial")?.length || 0);
  const rows = [...groups].map(([reason, files]) =>
    `<div class="file-group"><strong>${reasons[reason]}</strong>${permissionIssueFiles(files)}</div>`).join("");
  return `<details class="permission-issues"><summary>Permission checks incomplete in ${plural(total, "file")}</summary>` +
    rows + (total > incompletePermissions.length ? `<p>Showing the first ${plural(incompletePermissions.length, "file")}.</p>` : "") +
    "</details>";
}

function renderAnalysis() {
  const body = $("#analysis-body"), report = analysisReport;
  $("#analysis-title").textContent = analysisFilter === "Permissions" ? "Permission changes" : "Static analysis";
  $("#analysis-show").parentElement.hidden = true;
  if (!report || report.error) {
    body.innerHTML = !report ? "<p>Checking behavior and permissions…</p>" :
      '<p>Could not load this review’s analysis. <button class="link" data-retry>Try again</button></p>';
    return;
  }
  const {findings, checked, skipped, truncated} = report;
  const speculative = findings.filter(f => f.confidence === "speculative").length;
  const total = findings.length - (includeSpeculative ? 0 : speculative);
  const counts = new Map([["", total]]);
  for (const f of findings) {
    if (!includeSpeculative && f.confidence === "speculative") continue;
    counts.set(f.kind, (counts.get(f.kind) || 0) + 1);
  }
  if (!counts.has(analysisFilter) || counts.size <= 2) analysisFilter = "";
  $("#analysis-show").parentElement.hidden = !total;
  const kinds = counts.size > 2 ? [...counts].map(([key, n]) =>
    `<button class="chip${analysisFilter === key ? " inc" : ""}" data-kind="${esc(key)}" ` +
    `aria-pressed="${analysisFilter === key}"><span class="lb">${esc(cap(key || "All"))}</span><span class="n">${n}</span></button>`).join("") : "";
  const toggle = speculative ? `<button class="chip${includeSpeculative ? " inc" : ""}" data-speculative aria-pressed="${includeSpeculative}">` +
    `<span class="lb">Include speculative</span><span class="n">${speculative}</span></button>` : "";
  const chips = kinds || toggle ? `<div class="analysis-filters">${kinds}${toggle}</div>` : "";
  const shown = findings.flatMap((f, i) => visibleFinding(f) ? [[f, i]] : []);
  // A caveat that every finding repeats is said once above them all, and one that a file's findings repeat, once in its card.
  const caveat = items => items.length > 1 && items.every(([f]) => f.permission?.detail === items[0][0].permission?.detail) ?
    items[0][0].permission?.detail || "" : "";
  const common = caveat(shown);
  const direct = shown.some(([f]) => f.confidence !== "direct");
  // A file's findings stay together, and its history is the file's, so it's there once.
  const files = byPath(shown, ([f]) => f.path);
  const fileHTML = ([path, items]) => {
    const platforms = [...new Set(items.map(([f]) => f.permission?.platform).filter(Boolean))];
    const note = common ? "" : caveat(items);
    const history = report.context ? `<details data-context="${items[0][1]}"><summary>File history</summary>` +
      '<div data-part="history"><p>Reading file history…</p></div></details>' : "";
    return `<section class="file-card finding-file"><h3>${pathHTML(path)}${platforms.map(p => `<span class="tag">${esc(p)}</span>`).join("")}</h3>` +
      items.map(([f, i]) => findingHTML(f, i, common || note, direct)).join("") +
      (note ? `<p class="finding-note">${esc(note)}</p>` : "") + history + "</section>";
  };
  const checkedFiles = !report.permissionFiles ? "" : checked === report.permissionFiles ? plural(checked, "permission file") :
    `${plural(checked, "file")}, including ${plural(report.permissionFiles, "permission file")}`;
  const scope = report.permissionFiles ? `Checked ${checkedFiles}. ${common || "Live access can depend on other rules and settings."}` :
    `Checked edits in ${plural(checked, "file")} for changes to behavior and declarations.`;
  const incomplete = permissionIssuesHTML(report);
  const skippedSource = skipped - (report.skippedPermissions || 0);
  const access = report.context && report.access && (!analysisFilter || analysisFilter === "Permissions") ?
    '<details class="access-panel"><summary>Who gained access?</summary><div data-access></div></details>' : "";
  body.innerHTML = `<p class="muted">` + (checked ? scope :
    skipped ? "No files could be checked." : "No eligible edits in supported source files.") +
    (skippedSource ? ` Skipped ${plural(skippedSource, "source file")} due to missing source, unsupported syntax or a size limit.` : "") +
    (truncated ? ` Results limited to ${findings.length} findings.` : "") + "</p>" + incomplete +
    (report.context ? `<div data-protections>${protectedHTML()}</div>` : "") +
    (report.context && report.since ? '<div data-behavior-history>Comparing pushes…</div>' : "") + chips + access +
    (total ? [...files].map(fileHTML).join("")
      : speculative ? "<p>Only speculative matches were found. Include them to inspect the evidence.</p>"
      : checked && !incomplete ? "<p>No matching changes found.</p>" : "");
  const historyArea = body.querySelector("[data-behavior-history]");
  if (historyArea) renderBehaviorHistory(historyArea);
}

$("#permissions-btn").addEventListener("click", () => {
  analysisFilter = "Permissions";
  renderAnalysis();
  analysisDialog.showModal();
});
analysisButton.addEventListener("click", () => {
  renderAnalysis();
  analysisDialog.showModal();
});
$("#analysis-close").addEventListener("click", () => analysisDialog.close());
$("#analysis-body").addEventListener("click", e => {
  const b = e.target.closest("button");
  if (!b) return;
  if (b.hasAttribute("data-inspect")) {
    const item = analysisReport.findings[+b.dataset.inspect];
    const f = BY_PATH.get(item.path), n = item.removed ? item.oldLine : item.line;
    analysisDialog.close();
    symbols.choose(f, rowsAt(f, n, n, item.removed ? "old" : "new")[0]);
  } else if (b.hasAttribute("data-forget")) {
    updateProtected({forget: b.dataset.forget}).catch(e => toast(reason(e)));
  } else if (b.hasAttribute("data-check-retry")) {
    updateProtected({checks: true});
  } else if (b.hasAttribute("data-trace-paths")) {
    traceAnalysisPaths(b);
  } else if (b.hasAttribute("data-check-types")) {
    checkTypes(b.closest("details"));
  } else if (b.hasAttribute("data-run-finding")) {
    runFinding(b);
  } else if (b.hasAttribute("data-retry")) {
    analysisReport = null;
    renderAnalysis();
    loadAnalysis();
  } else if (b.hasAttribute("data-speculative")) {
    includeSpeculative = !includeSpeculative;
    renderAnalysis();
    $("#analysis-body [data-speculative]").focus({preventScroll: true});
  } else if (b.hasAttribute("data-kind")) {
    analysisFilter = b.dataset.kind;
    renderAnalysis();
    $("[data-kind][aria-pressed=true]").focus({preventScroll: true});
  } else if (b.hasAttribute("data-finding")) {
    const item = analysisReport.findings[+b.dataset.finding];
    if (item.removed) jumpFromAnalysis(item.path, item.oldLine, "old");
    else jumpFromAnalysis(item.path, item.line);
  } else if (b.hasAttribute("data-jump")) {
    jumpFromAnalysis(b.dataset.jump, +b.dataset.line, b.dataset.side || "new");
  }
});
$("#analysis-show").addEventListener("click", () => {
  const lines = analysisReport.findings.filter(visibleFinding)
    .map(f => ({path: f.path, line: f.removed ? f.oldLine : f.line, side: f.removed ? "old" : "new",
      note: f.permission?.title || f.before + " → " + f.after}));
  const {lens} = makeLens({name: analysisFilter || "Static analysis", lines, only: true});
  analysisDialog.close();
  setLens(lens);
  if (!ORDER.length) toast("The current filters hide all findings");
  else mainEl.scrollTo({top: 0});
});

// The summary stays separate from the posting dialog. Looking at progress must never submit a review.
const summaryDialog = $("#summary-dialog");
const waitingForReply = t => t.status && !t.status.resolved &&
  (t.status.asking || t.status.running || t.status.reply === "unanswered");

function outstandingText() {
  const counts = [
    [[...THREADS.values()].filter(waitingForReply).length, "open question"],
    [draftThreads().length, "draft"],
    [allNotes().length, "note"],
  ];
  return counts.filter(([n]) => n).map(([n, label]) => plural(n, label)).join(" · ");
}

function renderSummary() {
  const left = FILES.filter(f => reviewState(f) !== "done");
  const later = left.filter(f => LATER.has(f.path));
  const next = ORDER.find(f => reviewState(f) !== "done" && !LATER.has(f.path)) || left.find(f => !LATER.has(f.path));
  const waiting = [...THREADS.values()].filter(waitingForReply);
  const drafts = draftThreads();
  const notes = allNotes();
  const row = (label, action, text) => `<div class="summary-row">${label}<button class="link" data-summary-action="${action}">${text}</button></div>`;
  const fileRow = (f, label) => row(`<code>${esc(f.path)}</code>`, `file-${f.i}`, label);
  const post = drafts.length && canTalk() && canPost();
  $("#summary-title").textContent = left.length ? "Review summary" : "All files viewed";
  $("#summary-body").innerHTML =
    (left.length ? `<p><b>${plural(FILES.length - left.length, "file")} viewed</b> · ${fmt(left.length)} remaining</p>` : "") +
    (next ? fileRow(next, "Continue review") : "") +
    (later.length ? `<h3>Review later · ${later.length}</h3>` + later.map(f => fileRow(f, "Open")).join("") : "") +
    (waiting.length ? row(plural(waiting.length, "open question"), "waiting", "Show threads") : "") +
    (drafts.length ? row(plural(drafts.length, "draft"), "drafts", "Show drafts") : "") +
    (notes.length ? row(plural(notes.length, "note"), "notes", "Show notes") : "") +
    (!waiting.length && !drafts.length ? `<p class="muted">No outstanding questions or drafts.</p>` : "") +
    checkpointSummary() +
    `<div class="summary-actions"><button class="btn" data-summary-action="close">Close</button>` +
    (post ? `<button class="btn primary" data-summary-action="review">Review drafts</button>` : "") + `</div>`;
}

// A review point is the head of a served Git change. The server alone chooses the revisions.
const canCompare = !!(HOST && META.mode === "commit" && META.head);
let checkpoint = "", checkpointError = "", savingCheckpoint = false;

function checkpointSummary() {
  if (!canCompare) return "";
  const failure = checkpointError ? `<p class="err" role="alert">${esc(sentence(checkpointError))}</p>` : "";
  if (savingCheckpoint) return `<p>Saving review point…</p>`;
  if (checkpoint === META.head) return `<p class="muted">Review point saved at <code>${esc(checkpoint.slice(0, 8))}</code>.</p>`;
  return failure + (checkpoint ? `<div class="summary-row">Reviewed at ${esc(checkpoint.slice(0, 8))}` +
    `<button class="link" data-summary-action="since">Changes since last review</button></div>` : "") +
    `<div class="summary-row"><span>Compare future updates with ${esc(META.head.slice(0, 8))}</span>` +
    `<button class="btn" data-summary-action="save">Save review point</button></div>`;
}

async function syncCheckpoint(save = false) {
  if (!canCompare || savingCheckpoint || (save && checkpoint === META.head)) return;
  savingCheckpoint = save;
  if (save && summaryDialog.open) renderSummary();
  try {
    const result = await (await reach("/api/checkpoint", save ? {head: META.head, build: HOST.build} : null)).json();
    if (!save && (savingCheckpoint || checkpoint === META.head)) return;
    checkpoint = result.head;
    checkpointError = "";
    $("#since-review").hidden = !checkpoint || checkpoint === META.head;
  } catch (e) {
    checkpointError = e.message;
    if (save && !summaryDialog.open) toast("Could not save the review point");
  } finally {
    if (save) savingCheckpoint = false;
    if (summaryDialog.open) renderSummary();
  }
}

const sinceDialog = $("#since-dialog");
async function showSinceReview() {
  const box = $("#since-content");
  const message = document.createElement("p");
  message.textContent = "Comparing revisions…";
  box.replaceChildren(message);
  sinceDialog.showModal();
  try {
    const r = await reach("/api/since-review");
    if (r.status === 204) { message.textContent = "No changes in this review since the saved revision."; return; }
    // A separate report keeps its line numbers, notes and progress distinct from the full diff.
    const frame = document.createElement("iframe");
    frame.ariaLabel = "Changes since last review";  // not a title, which would show as a tooltip
    frame.srcdoc = await r.text();
    if (message.isConnected) box.replaceChildren(frame);
  } catch (e) { message.textContent = sentence(e); }
}
$("#since-review").addEventListener("click", showSinceReview);
$("#since-close").addEventListener("click", () => sinceDialog.close());
sinceDialog.addEventListener("close", () => $("#since-content").replaceChildren());

function openSummary() {
  renderSummary();
  summaryDialog.showModal();
}

$("#summary-close").addEventListener("click", () => summaryDialog.close());
document.addEventListener("click", e => {
  if (e.target.closest("[data-summary]")) openSummary();
});
$("#summary-body").addEventListener("click", e => {
  const action = e.target.closest("[data-summary-action]")?.dataset.summaryAction;
  if (!action) return;
  if (action === "save") { syncCheckpoint(true); return; }
  summaryDialog.close();
  if (action.startsWith("file-")) {
    const file = FILES[+action.slice(5)];
    if (ORDER[file.pos] !== file) {
      if (LENS?.only) setLens(null);
      clearAllFilters();
    }
    goFile(file);
  } else if (action === "waiting" || action === "drafts") {
    THREAD_FILTER = action;
    openThreadsDrawer();
  } else if (action === "review") openReview();
  else if (action === "notes") setDrawer("notes", true);
  else if (action === "since") showSinceReview();
});

// The pull request as GitHub writes it, such as acme/app#7, and who the reader is there.
function prTarget() {
  const slug = /github\.com\/([^/]+\/[^/]+)\/pull\//.exec((META.pr && META.pr.url) || "");
  return slug ? `${esc(slug[1])}#${esc(META.pr.number)}` : "the pull request";
}
const asViewer = () => GH && GH.viewer ? ` as @${esc(GH.viewer)}` : "";

function openReview() {
  REVIEW = REVIEW || {items: new Map(), event: "COMMENT", summary: PARKED.get("review") || "", error: "", busy: false};
  renderReview();
  reviewDialog.showModal();
}

function renderReview() {
  // The drafts as they are now, each ticked or not as the reader left it.
  const list = draftThreads(), gone = t => outsideDiff(t) && !!t.moved, off = t => gone(t) || (REVIEW.items.get(t.id) || {off: outsideDiff(t)}).off;
  REVIEW.items = new Map(list.map(t => [t.id, {body: t.draft.body, resolve: !!t.draft.resolve, off: off(t)}]));
  const own = GH && GH.viewer && GH.viewer === GH.author;
  const what = t => !t.path ? "In the summary" : t.github ? `Reply to ${esc(t.entries.filter(e => e.kind === "comment").map(e => "@" + e.author)[0] || "the thread")}`
    : `New comment`;
  const items = list.map(t => `<label class="rv-item"><input type="checkbox" data-rv-item="${esc(t.id)}"${gone(t) ? " disabled" : REVIEW.items.get(t.id).off ? "" : " checked"}>` +
    `<div><div class="rv-where"><b>${what(t)}</b>${t.path ? ` <code>${esc(t.path)}${t.line ? ":" + (t.start ? t.start + "–" : "") + t.line : ""}</code>` : ""}` +
    (t.draft.resolve ? ` <span class="tb info">resolves it</span>` : "") +
    (!outsideDiff(t) ? "" : gone(t) ? ` <span class="tb warn" title="A later commit changed them: write it at the lines as they are now, or put it in the summary">Its lines changed</span>`
      : ` <span class="tb warn" title="GitHub takes comments only on lines in the diff: move it, or put it in the summary">Not in the diff</span>`) +
    `</div><div class="md">${suggestedHTML(t.path ? BY_PATH.get(t.path) : null, t, t.draft.body)}</div></div></label>`).join("");
  const ev = (k, label, title) => `<button data-ev="${k}" class="${REVIEW.event === k ? "on" : ""}" aria-pressed="${REVIEW.event === k}"${own && k !== "COMMENT" ? ` disabled title="GitHub doesn't let you ${title} your own pull request"` : ""}>${label}</button>`;
  $("#review-card").innerHTML = `<div class="drawer-head"><h2 id="review-title">Post your review</h2><button class="icon-btn" data-rv="close" title="Close (Esc)" aria-label="Close">${uiIcon('<path d="m4 4 8 8M12 4l-8 8"/>')}</button></div>` +
    `<div class="rv-body" tabindex="-1" autofocus><p class="muted">Posts${asViewer()} on ${prTarget()}, as one review.</p>` +
    (GH && GH.pending ? `<p class="warn">You have a pending review on GitHub: what's in it is posted with this one.</p>` : "") +
    (items || `<p class="muted">No drafts yet. Write a comment at a line, or have the agent write one, and it waits here.</p>`) +
    `<label class="rv-sum"><span>Summary</span><textarea id="rv-summary" placeholder="What you think of the change as a whole (optional)">${esc(REVIEW.summary)}</textarea></label>` +
    (REVIEW.error ? `<p class="err" role="alert">${esc(sentence(REVIEW.error))}</p>` : "") +
    `<div class="rv-foot"><div class="seg" id="rv-event" role="group" aria-label="What the review says">${ev("COMMENT", "Comment")}${ev("APPROVE", "Approve", "approve")}${ev("REQUEST_CHANGES", "Request changes", "request changes on")}</div>` +
    `<button class="btn" data-rv="close">Cancel</button><button class="btn primary" data-rv="post"${REVIEW.busy ? " disabled>Posting…" : ">Post review"}</button></div></div>`;
  holdStill(reviewDialog, REVIEW.busy);
}

const keepSummary = () => { park("review", REVIEW.summary = $("#rv-summary").value); };

async function postReview() {
  const items = [...REVIEW.items.entries()].filter(([, v]) => !v.off).map(([thread, v]) => ({thread, body: v.body, resolve: v.resolve}));
  Object.assign(REVIEW, {busy: true, error: ""});
  renderReview();
  try {
    const r = await threadOp({op: "post", event: REVIEW.event, summary: REVIEW.summary, items});
    REVIEW = null;
    park("review", "");
    reviewDialog.close();
    toast(reason(r.warning || "Posted to GitHub"));
    syncCheckpoint(true);
  } catch (e) {
    Object.assign(REVIEW, {busy: false, error: e.message});
    renderReview();
    // The keyboard goes where it can be put right, and not to the button that posts it again.
    if (reviewDialog.open) $(items.length || REVIEW.summary.trim() ? ".rv-body" : "#rv-summary", reviewDialog).focus();
    else toast(reason(e));  // closed meanwhile
  }
}

$("#review-btn").addEventListener("click", openReview);
reviewDialog.addEventListener("close", () => {
  if (!REVIEW) return;
  keepSummary();
  if (!REVIEW.busy) REVIEW.error = "";  // read, unlike what goes wrong once it's closed
});
reviewDialog.addEventListener("click", e => {
  const t = e.target, ev = t.closest("[data-ev]"), post = t.closest("[data-rv='post']");
  if (t === reviewDialog || t.closest("[data-rv='close']")) reviewDialog.close();
  else if (ev) { keepSummary(); Object.assign(REVIEW, {event: ev.dataset.ev, error: ""}); renderReview(); $(`[data-ev="${REVIEW.event}"]`, reviewDialog).focus(); }
  else if (post && e.isTrusted) { keepSummary(); postReview(); }  // the reader's own click, as for a merge
});
reviewDialog.addEventListener("change", e => {
  const box = e.target.closest("[data-rv-item]");
  if (box) REVIEW.items.get(box.dataset.rvItem).off = !box.checked;
});

function renderThreadsButton() {
  const btn = $("#threads-btn");
  if (!btn) return;
  const drafts = draftThreads().length, count = spokenThreads().length;
  // Somebody else's open pull request can be approved without a word at its lines.
  const theirs = META.pr && META.pr.state === "OPEN" && GH && GH.viewer && GH.viewer !== GH.author;
  $("#review-btn").hidden = !(canTalk() && canPost()) || (!drafts && !count && !theirs);
  $("#review-count").textContent = drafts || "";
  btn.hidden = !HOST && !count;
  const waiting = [...THREADS.values()].filter(t => t.status && t.status.asking).length;
  $("#threads-count").textContent = count || "";
  btn.classList.toggle("waiting", waiting > 0);
  if (!$("#threads-drawer").hidden) renderThreadsDrawer();
  if (!$("#completion").hidden || summaryDialog.open) renderProgress();
}

// The notes and the threads open in one place, so one closes the other.
const drawerOpen = name => !$(`#${name}-drawer`).hidden;
function setDrawer(name, open) {
  for (const which of ["notes", "threads"]) {
    const on = which === name ? open : !open && drawerOpen(which), button = $(`#${which}-btn`);
    $(`#${which}-drawer`).hidden = !on;
    button.classList.toggle("on", on);
    button.setAttribute("aria-pressed", on);
  }
  if (open) (name === "notes" ? renderNotes : renderThreadsDrawer)();
}
const openThreadsDrawer = () => setDrawer("threads", true);

function renderThreadsDrawer() {
  const list = spokenThreads().sort((a, b) => (a.path || "") < (b.path || "") ? -1 : (a.path || "") > (b.path || "") ? 1 : (a.line || 0) - (b.line || 0));
  const showing = !!(LENS && LENS.threads);
  $("#threads-show").classList.toggle("on", showing);
  $("#threads-show").hidden = !list.some(t => t.path);
  const filters = Object.entries(THREAD_FILTERS).map(([k, [label, fn]]) => [k, label, list.filter(fn).length])
    .filter(([k, , n]) => n || k === "all" || k === THREAD_FILTER);
  $("#threads-filter").hidden = filters.length < 2;
  redraw($("#threads-filter"), filters.map(([k, label, n]) => `<button class="chip${k === THREAD_FILTER ? " inc" : ""}" data-tf="${k}" aria-pressed="${k === THREAD_FILTER}">` +
    `<span class="lb">${label}</span><span class="n">${n}</span></button>`).join(""));
  const shown = list.filter(THREAD_FILTERS[THREAD_FILTER][1]);
  if (!shown.length) {
    $("#threads-list").innerHTML = `<p class="muted">${list.length ? "No threads like that." : HOST
      ? "No threads yet. Click a line number in the diff to ask the agent about the lines, or to write a comment."
      : "No threads. Serve the page with its chat to ask the agent about lines: c shows how."}</p>`;
    return;
  }
  let html = "", last = null;
  for (const t of shown) {
    if (t.path !== last) { html += `<div class="nl-file">${t.path ? pathHTML(t.path) : "<strong>The change as a whole</strong>"}</div>`; last = t.path; }
    const entries = t.entries.filter(e => !describes(e)), lastEntry = [...entries].reverse().find(e => e.body);
    const where = !t.path ? (t.github ? "On the pull request" : "Not at lines") : threadWhere(t), st = t.status || {};
    const people = [...new Map(entries.map(e => e.kind === "comment" ? [e.author, avatar(e.author)] : e.kind === "ask" || e.experiment?.probe ? ["", avatar(me())] : ["AI", avatar(null, true)])).values()];
    const said = entries.filter(e => e.kind !== "experiment").length, ran = entries.filter(e => e.experiment).length;
    html += `<div class="nl-item tl-item${t.github ? " gh" : ""}${st.resolved ? " resolved" : ""}" role="button" tabindex="0" data-thread-go="${esc(t.id)}"><div class="tl-head"><span class="tl-where">${esc(where)}</span>${statusBadges(t)}</div>` +
      (said || ran ? `<div class="tl-who"><span class="avs">${people.slice(0, 5).join("")}</span><span class="muted">${plural(said, "comment")}` +
        `${ran ? ` · ${plural(ran, "experiment")}` : ""}</span></div>` : "") +
      (lastEntry ? `<div class="tx"><b>${esc(entryWho(lastEntry))}</b> ${esc(clip(githubLine(lastEntry.body), 180))}</div>` : "") +
      (t.draft ? `<div class="tx">${lastEntry ? '<span class="muted">Draft:</span> ' : ""}${esc(clip(t.draft.body, 120))}</div>` : "") + `</div>`;
  }
  redraw($("#threads-list"), html);
}

// ---------------------------------------------------------------------------------------------------------------
// Refreshing

let FIRST = true;

function refresh(level, only, facetsChanged = true) {
  // level: "scores" (threshold or source), "filters", "bodies" (view, fold, search highlight). With "bodies", only
  // limits the bodies drawn again to those of these files. With the others, it adds bodies to draw again in the same
  // pass, rather than a second one after: true for all of them, or a Set of the files'.
  // Only callers that leave all facet inputs unchanged (sorting, grouping and nonexclusive marks) can reuse them.
  let redraw = only === true;
  if (level === "scores") {
    // The rows show each line's score, and with quiet lines folded, which lines reach the threshold.
    redraw = redraw || SCORED !== S.source || (S.fold && !LENS);
    recomputeScores();
  }
  if (level === "scores" || level === "filters") {
    FOCUS = null;
    computeOrder();
    buildHitList();
    keepAnchor(() => {
      layoutCards();
      HEADS++;
      if (redraw) invalidateBodies();
      else if (only) invalidateBodies(only);
      renderOverview();
    }, redraw || !!only);
    renderTree();
    renderFacets(facetsChanged);
    renderProgress();
    renderLensBar();
    railModel();
    drawRailSoon();
    updateCurrentFromScroll();
    renderFocusNav();
    showHits();
  } else if (level === "bodies") {
    rerenderBodies(only);
    railModel();
    drawRailSoon();
  }
  if (!FIRST) saveSoon();
}

// Dims the lines of other commits than the commit filter's. Says whether that changed, so the rows need drawing again.
function setDim() {
  const inc = F.inc.commit || [];
  const before = DIMSET ? [...DIMSET].join() : "";
  DIMSET = inc.length ? new Set(inc.map(Number)) : null;
  return (DIMSET ? [...DIMSET].join() : "") !== before;
}

// ---------------------------------------------------------------------------------------------------------------
// Events

$("#toolbar").addEventListener("click", e => {
  const b = e.target.closest("button");
  if (!b) return;
  if (b.dataset.shortcut) { $("#" + b.dataset.shortcut).click(); return; }
  if (b.parentElement.id === "source-seg") { S.source = b.dataset.v; applyViewClasses(); refresh("scores"); }
  else if (b.parentElement.id === "heat-seg") { S.heat = b.dataset.v; applyViewClasses(); saveSoon(); }
  else if (b.parentElement.id === "view-seg") { S.view = b.dataset.v; applyViewClasses(); refresh("bodies"); }
  else if (b.id === "fold-btn") { S.fold = !S.fold; applyViewClasses(); refresh("bodies"); }
  else if (b.id === "imports-btn") { S.hideImports = !S.hideImports; applyViewClasses(); refresh("bodies"); }
  else if (b.id === "whitespace-btn") { S.hideWhitespace = !S.hideWhitespace; applyViewClasses(); refresh("bodies"); }
  else if (b.id === "invisibles-btn") { S.showWhitespace = !S.showWhitespace; applyViewClasses(); refresh("bodies"); }
  else if (b.id === "wrap-btn") { S.wrap = !S.wrap; applyViewClasses(); saveSoon(); drawRailSoon(); }
  else if (b.id === "nums-btn") { S.nums = !S.nums; applyViewClasses(); saveSoon(); }
  else if (b.id === "next-focus") stepFocus(1);
  else if (b.id === "prev-focus") stepFocus(-1);
});

const onThreshold = debounce(() => refresh("scores"), 120);
$("#threshold").addEventListener("input", e => {
  S.threshold = +e.target.value;
  showThreshold();
  onThreshold();
});

$("#group-by").addEventListener("change", e => { S.group = e.target.value; refresh("filters", undefined, false); });
$("#sort-by").addEventListener("change", e => { S.sort = e.target.value; refresh("filters", undefined, false); });
$("#only-focus").addEventListener("change", e => { S.onlyFocus = e.target.checked; refresh("filters"); });
$("#hide-reviewed").addEventListener("change", e => { S.hideViewed = e.target.checked; refresh("filters"); });
$("#path-filter").addEventListener("input", debounce(e => { F.path = e.target.value; refresh("filters"); }, 140));

// Enter doesn't wait for the search that typing starts a moment later, which then has nothing left to do.
function searchTyped() {
  const typed = $("#code-search").value.trim();
  if (typed === QUERY) return;
  QUERY = typed;
  search();
}
const onSearch = debounce(searchTyped, 200);
$("#code-search").addEventListener("input", onSearch);
$("#code-search").addEventListener("keydown", e => {
  if (e.key === "Enter") { e.preventDefault(); searchTyped(); stepHit(e.shiftKey ? -1 : 1); }
  else if (e.key === "Escape") { e.target.value = ""; onSearch(); e.target.blur(); }
});

// A new current file can scroll the tree, especially with the minimap open.
// While picking filters, keep the chips under the pointer instead.
function refreshFromFacets() {
  const top = sideScroll.scrollTop;
  refresh("filters", setDim());
  sideScroll.scrollTop = top;
}

function toggleFacet(id, v, exclude) {
  const from = exclude ? F.exc : F.inc, other = exclude ? F.inc : F.exc;
  const list = from[id] || (from[id] = []);
  const k = list.indexOf(v);
  if (k >= 0) list.splice(k, 1); else list.push(v);
  if (other[id]) other[id] = other[id].filter(x => x !== v);
  refreshFromFacets();
}

// X, and the button of a list that came out empty: every file again. The Filters box's chips, the path filter, focus
// files only and hide viewed go, and so does the code search, which also shows only the files with a match.
function clearAllFilters() {
  const had = filterSummary().length > 0;
  const lit = new Set(HITS.keys());
  QUERY = "";
  $("#code-search").value = "";
  runSearch();
  F.inc = {}; F.exc = {}; F.path = ""; $("#path-filter").value = ""; S.onlyFocus = false; S.hideViewed = false;
  applyViewClasses();
  const dim = setDim();
  refresh("filters", dim || (lit.size ? lit : false));
  toast(had ? `Filters cleared: ${plural(ORDER.length, "file")} shown` : "No filters to clear");
}

function clearFilters(id) {
  if (id === "*") { F.inc = {}; F.exc = {}; F.path = ""; $("#path-filter").value = ""; S.onlyFocus = false; S.hideViewed = false; applyViewClasses(); }
  else { delete F.inc[id]; delete F.exc[id]; }
  refreshFromFacets();
}

document.addEventListener("click", e => {
  const t = e.target;
  if (!(t instanceof Element)) return;
  const chip = t.closest("[data-facet]");
  if (chip) { toggleFacet(chip.dataset.facet, chip.dataset.v, e.shiftKey || e.altKey); return; }
  const clear = t.closest("[data-clear]");
  if (clear) { e.preventDefault(); clearFilters(clear.dataset.clear); return; }
  if (t.closest("#clear-filters")) { clearAllFilters(); return; }
});

$("#facets").addEventListener("contextmenu", e => {
  const chip = e.target.closest("[data-facet]");
  if (chip) { e.preventDefault(); toggleFacet(chip.dataset.facet, chip.dataset.v, true); }
});

treeEl.addEventListener("click", e => {
  const row = e.target.closest(".tr");
  if (!row) return;
  if (row.dataset.dir) {
    const key = row.dataset.dir;
    if (closedDirs.has(key)) closedDirs.delete(key); else closedDirs.add(key);
    store.set(KEY + ":closed", [...closedDirs]);
    renderTree();
    return;
  }
  goFile(FILES[+row.dataset.i]);
});

$("#overview").addEventListener("click", e => {
  const t = e.target;
  if (t.closest("[data-visuals]")) { changeMap.explore(); return; }
  const tog = t.closest("[data-ov]");
  if (tog) {
    S.ovOpen = !S.ovOpen;
    renderOverview();
    $("#overview [data-ov]").focus({preventScroll: true});
    saveSoon();
    renderNear();
    updateCurrentFromScroll();
    drawRailSoon();
    return;
  }
  const go = t.closest("[data-go]");
  if (go) { e.preventDefault(); goFile(FILES[+go.dataset.go]); return; }
  const line = t.closest("[data-line]");
  if (line) { const [fi, hi, li] = line.dataset.line.split(":").map(Number); revealLine(FILES[fi], hi, li, false); return; }
  const bar = t.closest("[data-thr]");
  if (bar) { S.threshold = +bar.dataset.thr; applyViewClasses(); refresh("scores"); return; }
  const mod = t.closest("[data-mod]");
  if (mod) { F.inc.mod = [mod.dataset.mod]; F.exc.mod = []; refresh("filters"); openFilters(); return; }
  const commit = t.closest("[data-commit]");
  if (commit) {
    F.inc.commit = [commit.dataset.commit];
    F.exc.commit = [];
    const dim = setDim();
    refresh("filters", dim);
    openFilters();
  }
});

filesEl.addEventListener("click", e => {
  const t = e.target;
  const card = t.closest(".file");
  if (!card) return;
  const f = FILES[+card.dataset.i];
  if ((e.metaKey || e.ctrlKey) && symbols?.click(e, f)) return;
  const moveButton = t.closest("[data-move]");
  if (moveButton) {
    const [hi, li] = moveButton.dataset.move.split(":").map(Number), move = f.hunks[hi]?.lines[li]?.detail.move;
    const target = move && BY_PATH.get(move.path);
    if (target) { goFile(target); revealLine(target, move.hunk, move.row, false); }
    return;
  }
  const formatted = t.closest("[data-fview]");
  if (formatted) { setFormattedView(f, formatted.dataset.fview); return; }
  const act = t.closest("[data-act]");
  if (act) {
    const what = act.dataset.act;
    if (what === "toggle") keepAnchor(() => setCollapsed(f, !getCard(f).collapsed), true);
    else if (what === "inspect") symbols.choose(f);
    else if (what === "copy") { copyText(f.path); toast("Copied the path"); }
    else if (what === "threads") stepThread(f);
    else if (what === "later") toggleLater(f);
    else if (what === "viewed") {
      setViewed(f, act.checked);
      if (act.checked && FILES.every(x => reviewState(x) === "done")) finishPass();
    }
    else if (what === "render") { getCard(f).bigOK = true; renderCard(f); }
    return;
  }
  const x = t.closest("[data-x]");
  if (x) {
    const [g, dir] = x.dataset.x.split(":");
    const ex = EXP.get(f.i) || {};
    const cur = ex[g] || [0, 0];
    if (dir === "down") cur[0] += 20;
    else if (dir === "up") cur[1] += 20;
    else cur[0] = 1e9;
    ex[g] = cur;
    EXP.set(f.i, ex);
    // Lines shown above a change push it down; keep the change where it was on screen.
    const sel = +g < f.hunks.length ? `.im[data-k="${+g}:0"]` : null;
    const first = sel && $(sel, getCard(f).inner);
    const before = first ? first.getBoundingClientRect().top : null;
    renderCard(f);
    measureCards(f);  // by its old height, the page would take the file for passed and leave the reader in the next one
    const after = sel && $(sel, getCard(f).inner);
    if (before != null && after && dir !== "down") mainEl.scrollTop += after.getBoundingClientRect().top - before;
    return;
  }
  const fold = t.closest("[data-fold]");
  if (fold) {
    if (!FOLDOPEN.has(f.i)) FOLDOPEN.set(f.i, new Set());
    FOLDOPEN.get(f.i).add(fold.dataset.fold);
    renderCard(f);
    return;
  }
  if (threadClick(f, t)) return;
  const ln = t.closest(".ln[data-nk]");
  if (ln) {
    if (e.shiftKey && EDITING && !EDITING.thread && EDITING.fi === f.i) pickRange(f, ln.dataset.nk);
    else openNote(f, ln.dataset.nk);
    return;
  }
  const noteBtn = t.closest("[data-note]");
  if (noteBtn) {
    const box = noteBtn.closest(".note");
    const nk = box.dataset.nk;
    const what = noteBtn.dataset.note;
    if (what === "delete") deleteNote(f, nk);
    else if (what === "edit") openNote(f, nk);
    return;
  }
  const im = t.closest(".im[data-k], .sc[data-k]");
  if (im) {
    const [hi, li] = im.dataset.k.split(":").map(Number);
    fileJump = null;
    CURSOR = {f, hi, li};
    markCursor();
    updateCurrentFromScroll();
    renderFocusNav();
  }
});

// A selection side by side stays on the side it starts on, so one version of the code is copied and not both.
filesEl.addEventListener("pointerdown", e => {
  const cell = e.target.closest(".r2 > .cd"), side = cell && (cell.nextElementSibling ? "old" : "new");
  if (!side || side === filesEl.dataset.side) return;
  // What was selected spans the rows, both sides of them, and a press on a selection drags its text.
  if (!e.shiftKey) getSelection().removeAllRanges();
  filesEl.dataset.side = side;
});

filesEl.addEventListener("keydown", e => {
  if (e.target.tagName !== "TEXTAREA") return;
  const card = e.target.closest(".file");
  const f = FILES[+card.dataset.i];
  const box = e.target.closest(".note");
  if (e.key === "Enter" && (e.metaKey || e.ctrlKey)) { e.preventDefault(); e.stopPropagation(); composeKey(f, box, e); }
  else if (e.key === "Escape") { e.preventDefault(); e.stopPropagation(); composeSend(f, box, "cancel"); }
});

// A file of the change that's named in the chat, a thread or the description is a link to it.
document.addEventListener("click", e => {
  const link = e.target instanceof Element && e.target.closest("a[data-goto]");
  if (!link) return;
  e.preventDefault();
  const [, path, line] = /^(.*?)(?::(\d+))?$/.exec(link.dataset.goto);
  run({do: "goto", path, line}).then(r => { if (!r.ok) toast(reason(r.error)); });
});

// Details the reader opens in a thread stay open when the thread is drawn again, as its runs report.
const keepToggle = e => {
  const key = e.target.dataset && e.target.dataset.keep;
  if (key) KEEP_OPEN.set(key, e.target.open);
};
filesEl.addEventListener("toggle", keepToggle, true);
convEl.addEventListener("toggle", keepToggle, true);
convEl.addEventListener("click", e => { if (e.target instanceof Element) threadClick(null, e.target); });
convEl.addEventListener("keydown", e => {
  if (e.target.tagName !== "TEXTAREA") return;
  const box = e.target.closest(".note");
  if (e.key === "Enter" && (e.metaKey || e.ctrlKey)) { e.preventDefault(); e.stopPropagation(); composeKey(null, box, e); }
  else if (e.key === "Escape") { e.preventDefault(); e.stopPropagation(); composeSend(null, box, "cancel"); }
});

function updateViewed(f, on) {
  if (on) {
    VIEWED[viewedKey(f)] = f.hash;
    LATER.delete(f.path);
  } else delete VIEWED[viewedKey(f)];
  updateCardHead(f);
  setCollapsed(f, on);
}

function setViewed(f, on) {
  updateViewed(f, on);
  saveViewed();
  if (on) {
    const c = getCard(f);
    const top = c.el.getBoundingClientRect().top, mr = mainEl.getBoundingClientRect().top + toolbarHeight();
    if (top < mr) scrollToCard(f);
  }
  refresh("filters");
}

function setFilesViewed(files, on) {
  const changed = files.filter(f => (reviewState(f) === "done") !== on);
  if (!changed.length) return;
  if (changed.length === 1) { setViewed(changed[0], on); return; }
  // Save and refresh once for a batch. Unseen cards need only their collapse state, not a mounted DOM element.
  for (const f of changed) updateViewed(f, on);
  saveViewed();
  refresh("filters");
}

function moveThreshold(d) {
  S.threshold = clamp(S.threshold + d, 0, 100);
  applyViewClasses();
  refresh("scores");
}

function toggleLater(f) {
  if (LATER.has(f.path)) LATER.delete(f.path);
  else {
    LATER.add(f.path);
    if (reviewState(f) === "done") updateViewed(f, false);
  }
  saveViewed();
  refresh("filters");
  toast(LATER.has(f.path) ? "Saved for later" : "Removed from Review later");
}

function markAndAdvance(f) {
  if (!f) return;
  if (reviewState(f) === "done") { setViewed(f, false); return; }
  // Capture the order before Hide viewed removes this file. Wrap to earlier files, leaving flags for last.
  let next = null;
  for (let step = 1; step < ORDER.length; step++) {
    const candidate = ORDER[(f.pos + step) % ORDER.length];
    if (reviewState(candidate) === "done") continue;
    if (!LATER.has(candidate.path)) { next = candidate; break; }
    next ||= candidate;
  }
  setViewed(f, true);
  if (next && ORDER[next.pos] === next) goFile(next);
  else finishPass();
}

function finishPass() {
  openSummary();
  if (FILES.every(f => reviewState(f) === "done")) syncCheckpoint(true);
}

$("#notes-btn").addEventListener("click", () => setDrawer("notes", !drawerOpen("notes")));
$("#notes-close").addEventListener("click", () => setDrawer("notes", false));
$("#notes-copy").addEventListener("click", () => { copyText(notesMarkdown()); toast("Copied the notes as Markdown"); });
$("#notes-save").addEventListener("click", () => {
  const blob = new Blob([notesMarkdown()], {type: "text/markdown;charset=utf-8"});
  const a = document.createElement("a");
  a.href = URL.createObjectURL(blob);
  a.download = `review-notes-${(META.label || "change").replace(/[^\w.-]+/g, "-")}.md`;
  document.body.appendChild(a);
  a.click();
  setTimeout(() => { URL.revokeObjectURL(a.href); a.remove(); }, 500);
});
$("#notes-list").addEventListener("click", e => {
  const item = e.target.closest(".nl-item");
  if (!item) return;
  const nk = item.dataset.nk, at = FILES.filter(x => x.path === item.dataset.path);
  const f = at.find(x => lineForNote(x, nk)) || at[0];
  if (!f) return;
  const l = lineForNote(f, nk);
  if (l) revealLine(f, l.hi, l.li, false);
  else if (nk[0] === "o" || !revealContext(f, +nk.slice(1))) goFile(f);
});

$("#theme-seg").addEventListener("click", e => {
  const b = e.target.closest("button");
  if (b) setTheme(b.dataset.v);
});
const helpDialog = $("#help");
$("#help-btn").addEventListener("click", () => helpDialog.showModal());
$("#help-close").addEventListener("click", () => helpDialog.close());
helpDialog.addEventListener("click", e => { if (e.target === helpDialog) helpDialog.close(); });
$("#menu").addEventListener("click", () => document.body.classList.toggle("side-open"));
// Narrow, the sidebar lies over the page, and what shows of the page beside it closes it.
$(".shell").addEventListener("click", e => { if (e.target === e.currentTarget) document.body.classList.remove("side-open"); });

// Resizing the sidebar
(() => {
  const handle = $("#side-resize");
  // A pending save for another preference can fire during a drag.
  // Only commit the preview width when the reader releases the handle.
  let startX = 0, startW = 0, preview = 0;
  const move = e => {
    preview = clamp(startW + e.clientX - startX, 220, 640);
    document.documentElement.style.setProperty("--side-w", preview + "px");
  };
  const up = () => {
    S.sideW = preview;
    handle.classList.remove("drag");
    window.removeEventListener("mousemove", move);
    window.removeEventListener("mouseup", up);
    saveSoon();
    drawRailSoon();
  };
  handle.addEventListener("mousedown", e => {
    startX = e.clientX;
    preview = startW = $("#side").offsetWidth;
    handle.classList.add("drag");
    window.addEventListener("mousemove", move);
    window.addEventListener("mouseup", up);
    e.preventDefault();
  });
})();

let scrollQueued = false;
mainEl.addEventListener("scroll", () => {
  if (scrollQueued) return;
  scrollQueued = true;
  requestAnimationFrame(() => {
    scrollQueued = false;
    renderNear();
    updateCurrentFromScroll();
    updateRailView();
    rememberPlace();
  });
}, {passive: true});

// A body scrolled sideways keeps its gutter in view, sticky (report.css). At the start, where sticky and not look the
// same, it's left out: sticky cells cost every frame.
filesEl.addEventListener("scroll", e => {
  const fb = e.target;
  if (fb.classList && fb.classList.contains("fb")) fb.classList.toggle("shifted", fb.scrollLeft > 0);
}, {capture: true, passive: true});

const rememberPlace = debounce(() => {
  const f = currentFile();
  if (!f) return;
  const {nk, top} = readingRow() || {};
  store.set(KEY + ":place", {path: f.path, off: mainEl.scrollTop - fileTop(f), nk, top});
}, 400);

window.addEventListener("resize", debounce(() => {
  setToolbarHeight();
  drawRail();
  renderNear();
}, 120));
new ResizeObserver(() => { fitToolbar(); setToolbarHeight(); }).observe($("#toolbar"));

// While an input method makes a word, Enter and Escape are its own. Safari tells the Enter that ends one by its code
// alone.
document.addEventListener("keydown", e => {
  if ((e.isComposing || e.keyCode === 229) && !e.metaKey && !e.ctrlKey) e.stopPropagation();
}, true);

document.addEventListener("keydown", e => {
  const tag = e.target.tagName;
  // A row that goes somewhere is pressed as a button is.
  if ((e.key === "Enter" || e.key === " ") && !e.defaultPrevented && !e.metaKey && !e.ctrlKey && e.target.matches?.('div[role="button"], tr[tabindex]')) {
    e.preventDefault();
    e.target.click();
    return;
  }
  if (e.key === "?" && helpDialog.open) { helpDialog.close(); return; }
  if ($("dialog[open]")) return; // Modal dialogs own their keyboard, including Escape.
  if (symbols?.key(e)) return;
  if (e.key === "Escape") {
    if ($(":popover-open")) return;
    const drawer = ["notes", "threads"].find(drawerOpen);
    if (drawer) { setDrawer(drawer, false); return; }
    if (tag === "INPUT" || tag === "SELECT") { e.target.blur(); return; }
    if (document.body.classList.contains("side-open") && window.innerWidth <= 900) { document.body.classList.remove("side-open"); return; }
    // The chat covers the diff on narrow windows; on wide ones it sits beside it and stays.
    if (CHAT.open && window.innerWidth <= 1200) { toggleChat(false); return; }
    clearCursor();
    updateCurrentFromScroll();
    return;
  }
  // Alt stays allowed: on Swedish and other layouts [ ] need Option. A checkbox and the slider take no text, so the keys
  // go on working after them.
  const typing = tag === "TEXTAREA" || tag === "SELECT" || tag === "INPUT" && !["checkbox", "radio", "range"].includes(e.target.type);
  if (typing || e.metaKey || e.ctrlKey) return;
  const f = currentFile();
  const key = e.key;
  // The files scroll and the window doesn't, so with nothing focused these keys would do nothing.
  if (e.target === document.body && !e.altKey && (!e.shiftKey || key === " ")) {
    const page = mainEl.clientHeight - toolbarHeight() - 84;  // less a file's header and two lines
    const by = {ArrowDown: 40, ArrowUp: -40, PageDown: page, PageUp: -page, " ": e.shiftKey ? -page : page, Home: -1e9, End: 1e9}[key];
    if (by) { e.preventDefault(); mainEl.scrollBy({top: by}); return; }
  }
  // Held down, a key goes on through files, stops and the threshold, but doesn't mark file after file as viewed.
  if (e.repeat && !"jknN[]-+=".includes(key)) return;
  if (key === "F12" && symbols?.supports(f)) {
    e.preventDefault();
    symbols.choose(f, CURSOR?.f === f ? f.hunks[CURSOR.hi].lines[CURSOR.li] : null);
    return;
  }
  const act = {
    "j": () => { const n = f && ORDER[f.pos + 1]; if (n) goFile(n, {expand: false}); },
    "k": () => {
      if (!f) return;
      const atTop = Math.abs(fileTop(f) - toolbarHeight() - 4 - mainEl.scrollTop) < 6;
      const p = atTop ? ORDER[f.pos - 1] : f;
      if (p) goFile(p, {expand: false});
    },
    "n": () => stepFocus(1),
    "N": () => stepFocus(-1),
    "r": () => markAndAdvance(f),
    "l": () => { if (f) toggleLater(f); },
    "o": () => {
      if (!f) return;
      keepAnchor(() => setCollapsed(f, !getCard(f).collapsed), true);
      if (!getCard(f).collapsed) { scrollToCard(f); renderNear(); }
    },
    "O": () => {
      const anyOpen = ORDER.some(x => !isCollapsed(x));
      keepAnchor(() => { for (const x of ORDER) setCollapsed(x, anyOpen); }, true);
    },
    "m": () => { if (CURSOR) { const l = CURSOR.f.hunks[CURSOR.hi].lines[CURSOR.li]; openNote(CURSOR.f, noteKey(l)); } else toast("Select a line first: n, or click its importance strip"); },
    "M": () => changeMap.open(),
    "V": () => changeMap.explore(),
    "/": () => { $("#code-search").focus(); $("#code-search").select(); },
    "p": () => { if (window.innerWidth <= 900) document.body.classList.add("side-open"); $("#path-filter").focus(); },
    "F": () => {
      if (window.innerWidth <= 900) document.body.classList.add("side-open");
      openFilters(!facetsBox.open);
      if (facetsBox.open) facetsBox.querySelector("summary").focus();
    },
    "[": () => moveThreshold(-5),
    "]": () => moveThreshold(5),
    "-": () => moveThreshold(-5),
    "+": () => moveThreshold(5),
    "=": () => moveThreshold(5),
    "a": () => {
      if (!HAS_AI) { toast("No AI scores in this report"); return; }
      const order = ["auto", "ai", "heur", "blend"];
      S.source = order[(order.indexOf(S.source) + 1) % order.length];
      applyViewClasses();
      refresh("scores");
      toast(`Scores: ${{auto: "auto", ai: "AI only", heur: "heuristics", blend: "blend"}[S.source]}`);
    },
    "f": () => { S.fold = !S.fold; applyViewClasses(); refresh("bodies"); },
    "i": () => { S.hideImports = !S.hideImports; applyViewClasses(); refresh("bodies"); },
    "h": () => { S.heat = {strip: "full", full: "off", off: "strip"}[S.heat]; applyViewClasses(); saveSoon(); },
    "s": () => { S.view = S.view === "split" ? "unified" : "split"; applyViewClasses(); refresh("bodies"); },
    "w": () => { S.wrap = !S.wrap; applyViewClasses(); saveSoon(); drawRailSoon(); },
    "#": () => { S.nums = !S.nums; applyViewClasses(); saveSoon(); },
    "t": () => { setTheme(THEMES[(THEMES.indexOf(S.theme) + 1) % 3]); toast(`Theme: ${S.theme}`); },
    "g": () => mainEl.scrollTo({top: 0}),
    "b": () => document.body.classList.toggle("side-open"),
    "x": () => { if (LENS) setLens(null); },
    "X": () => clearAllFilters(),
    "c": () => { if (META.comparison) return; toggleChat(true); (HOST ? inputEl : $("#chat-connect-copy")).focus(); },
    "?": () => helpDialog.showModal(),
  }[key];
  if (act) { e.preventDefault(); act(); }
});

// ---------------------------------------------------------------------------------------------------------------
// Control: a command for everything the reader can change, for the agent, for Jev and for scripts (window.lens)

const CHOICES = {
  view: ["unified", "split"], heat: ["strip", "full", "off"], theme: THEMES, source: ["auto", "ai", "heur", "blend"],
  group: ["tree", "module", "kind", "ext", "commit", "none"], sort: ["path", "risk", "size"],
  jsonView: ["table", "tree", "raw"], markdownView: ["rendered", "raw"], lockView: ["table", "raw"], msgpackView: ["table", "tree", "hex"],
};
const SWITCHES = ["fold", "hideImports", "hideWhitespace", "showWhitespace", "wrap", "nums", "onlyFocus", "hideViewed"];
const SETTINGS = [...Object.keys(CHOICES), ...SWITCHES, "threshold"];
const SOURCE_NAMES = {auto: "AI where scored", ai: "AI only", heur: "heuristic", blend: "blended"};
// Commands that change nothing, so they get no line in the chat and nothing to undo.
const QUIET = new Set(["state", "files", "lines", "notes", "toast", "lenses"]);
// What a setting needs drawn again once it changes.
const REDRAW = {source: "scores", threshold: "scores", group: "filters", sort: "filters", onlyFocus: "filters",
  hideViewed: "filters", view: "bodies", fold: "bodies", hideImports: "bodies", hideWhitespace: "bodies", showWhitespace: "bodies",
  jsonView: "bodies", markdownView: "bodies", lockView: "bodies", msgpackView: "bodies"};

function describeSetting(k, v) {
  switch (k) {
    case "threshold": return `focus ≥ ${v}`;
    case "view": return v === "split" ? "side by side" : "unified view";
    case "source": return `${SOURCE_NAMES[v]} scores`;
    case "heat": return {strip: "heat as a strip", full: "heat on whole lines", off: "heat off"}[v];
    case "theme": return `${v} theme`;
    case "group": return `files grouped by ${({tree: "folder", ext: "file type", none: "nothing"})[v] || v}`;
    case "sort": return `files sorted by ${({risk: "importance"})[v] || v}`;
    case "fold": return v ? "quiet lines folded" : "quiet lines unfolded";
    case "hideImports": return v ? "imports hidden" : "imports shown";
    case "hideWhitespace": return v ? "whitespace-only changes hidden" : "whitespace-only changes shown";
    case "showWhitespace": return v ? "whitespace characters visible" : "whitespace characters unmarked";
    case "wrap": return v ? "long lines wrapped" : "long lines unwrapped";
    case "nums": return v ? "scores shown" : "scores hidden";
    case "onlyFocus": return v ? "only files with focus lines" : "files with or without focus lines";
    case "hideViewed": return v ? "viewed files hidden" : "viewed files shown";
    case "jsonView": return {table: "JSON changes as a table", tree: "JSON as a tree", raw: "JSON as its source diff only"}[v];
    case "markdownView": return v === "raw" ? "Markdown as its source diff only" : "Markdown rendered";
    case "lockView": return v === "raw" ? "lock files as their source diff only" : "package versions as a table";
    case "msgpackView": return {table: "MessagePack changes as a table", tree: "MessagePack as a tree", hex: "MessagePack as its bytes"}[v];
    case "overview": return v ? "overview open" : "overview closed";
    case "chat": return v ? "chat open" : "chat closed";
  }
  return `${k} ${v}`;
}

function facetValues(id) {
  const facet = FACETS.find(x => x.id === id);
  const counts = new Map();
  for (const f of FILES) for (const v of facet.values(f)) counts.set(v, (counts.get(v) || 0) + 1);
  return [...counts.entries()].sort((a, b) => b[1] - a[1]).map(([v]) => v);
}

function filterSummary() {
  const out = [];
  if (F.path.trim()) out.push(`path "${F.path.trim()}"`);
  for (const facet of FACETS) {
    const label = v => facet.label ? facet.label(v) : v;
    const inc = F.inc[facet.id] || [], exc = F.exc[facet.id] || [];
    if (inc.length) out.push(`${facet.title.toLowerCase()} ${inc.map(label).join(" or ")}`);
    if (exc.length) out.push(`${facet.title.toLowerCase()} not ${exc.map(label).join(" or ")}`);
  }
  if (S.onlyFocus) out.push("only files with focus lines");
  if (S.hideViewed) out.push("viewed files hidden");
  if (QUERY) out.push(`code matching "${QUERY}"`);
  return out;
}

function selectedLine() {
  const l = CURSOR && CURSOR.f.hunks[CURSOR.hi] && CURSOR.f.hunks[CURSOR.hi].lines[CURSOR.li];
  return l ? {path: CURSOR.f.path, line: lineNumber(l), side: lineSide(l), text: l.x, score: l.s} : null;
}

function readingLine() {
  const [pos, hi, li] = readingKey();
  const f = ORDER[pos];
  if (!f) return null;
  const l = hi >= 0 && f.hunks[hi] ? f.hunks[hi].lines[li] : null;
  return {path: f.path, line: l ? lineNumber(l) : null, side: l ? lineSide(l) : null};
}

function pageState() {
  let focus = 0;
  for (const f of SHOWN) focus += f.focus;
  return {
    title: META.title, label: META.label,
    files: {shown: SHOWN.length, total: FILES.length, viewed: FILES.filter(f => reviewState(f) === "done").length},
    settings: Object.fromEntries(SETTINGS.map(k => [k, S[k]])),
    filters: {path: F.path, inc: F.inc, exc: F.exc, search: QUERY || null, described: filterSummary()},
    lens: LENS ? {name: LENS.name, from: LENS.from, only: LENS.only, lines: LENS.count, files: lensFileCount(), set: LENS.card} : null,
    sets: [...SETS.values()].map(s => ({id: s.id, name: s.name})),
    focusLines: focus, stops: focusStops().length, at: readingLine(), selected: selectedLine(), notes: allNotes().length,
    threads: spokenThreads().length,
    reviewers: GH && GH.reviewers ? {reviewed: Object.fromEntries(GH.reviewers.reviews.map(r => [r.by, (VERDICTS[r.state] || [r.state])[0] + (isOlder(r) ? ", on an older version" : "")])),
      waiting: GH.reviewers.waiting || [], unnamedTeams: GH.reviewers.unnamed || 0} : null,
    pull: PULL && PULL.state ? {state: PULL.draft && PULL.state === "OPEN" ? "DRAFT" : PULL.state, labels: (PULL.labels || []).map(l => l.name), assigned: PULL.assigned || [],
      merge: $(".mg-says", reviewersEl)?.textContent || null} : null,
    checks: CHECKS && CHECKS.list.length ? {said: checksSaid(checkCounts()), failed: CHECKS.list.filter(c => checkGroup(c).name === "failed").map(c => ({name: checkName(c), url: c.url}))} : null,
    scores: HAS_AI ? `${META.ai ? META.ai.model : "AI"} and heuristics` : "heuristics",
    facets: {ext: facetValues("ext"), kind: facetValues("kind"), mod: facetValues("mod")},
    chat: !!HOST,
  };
}

// One line on where the reader is, sent along with what they write.
function stateSummary() {
  const flt = filterSummary();
  const parts = [`${fmt(SHOWN.length)} of ${plural(FILES.length, "file")} shown` + (flt.length ? ` (${flt.join("; ")})` : "")];
  parts.push(`focus ≥ ${S.threshold}, ${SOURCE_NAMES[S.source]} scores, ${S.view === "split" ? "side by side" : "unified view"}` +
    (S.hideImports ? ", imports hidden" : ""));
  parts.push(LENS ? `marked: "${LENS.name}", ${lensWhat()}${LENS.only ? ", only these shown" : ""}` : "nothing marked");
  const sel = selectedLine(), at = readingLine();
  if (sel) parts.push(`selected line: ${sel.path}:${sel.line}${sel.side === "old" ? " (old side)" : ""}`);
  else if (at) parts.push(`reading ${at.path}${at.line ? ":" + at.line : ""}`);
  return parts.join("; ");
}

function applySettings(changes) {
  const levels = new Set(Object.keys(changes).map(k => REDRAW[k]).filter(Boolean));
  applyTheme();
  applyViewClasses();
  if (levels.has("scores")) refresh("scores", levels.has("bodies"));
  else if (levels.has("filters")) refresh("filters", levels.has("bodies"), Object.keys(changes).some(k => k !== "group" && k !== "sort"));
  else if (levels.has("bodies")) refresh("bodies");
  if ("overview" in changes) { renderOverview(); renderNear(); }
  saveSoon();
  drawRailSoon();
}

function facetValue(id, v) {
  v = String(v).trim();
  if (id === "ext" && v !== "(none)" && !v.startsWith(".")) return "." + v;
  if (id === "dir") return v.replace(/^\.?\//, "").replace(/\/?$/, "/");
  if (id === "file") return needFile(v).path;
  if (id === "commit" && /^[0-9a-f]{7,40}$/i.test(v)) {
    const k = COMMITS.findIndex(c => c.sha.startsWith(v.toLowerCase()));
    if (k < 0) throw new Error(`no commit ${v} in this change`);
    return String(k);
  }
  return v;
}

// A script's result as JSON, without cycles or page elements, and cut short past about 200 kB.
function plain(value) {
  const seen = new WeakSet();
  const json = JSON.stringify(value, (k, v) => {
    if (typeof v === "function") return undefined;
    if (v instanceof Element) return `<${v.tagName.toLowerCase()}>`;
    if (v instanceof Map) return Object.fromEntries(v);
    if (v instanceof Set) return [...v];
    if (v && typeof v === "object") {
      if (seen.has(v)) return "[seen]";
      seen.add(v);
    }
    return v;
  });
  if (json === undefined) return null;
  return json.length > 200000 ? {cut: true, length: json.length, start: json.slice(0, 4000)} : JSON.parse(json);
}

const COMMANDS = {
  set(c) {
    const changes = {};
    for (const [k, v] of Object.entries(c)) {
      if (k === "do") continue;
      if (k === "threshold") {
        const t = typeof v === "string" && /^[+-]/.test(v.trim()) ? S.threshold + parseInt(v, 10) : Number(v);
        if (!Number.isFinite(t)) throw new Error("threshold takes 0 to 100, or a change like +10 or -10");
        changes.threshold = clamp(Math.round(t), 0, 100);
      } else if (CHOICES[k]) {
        if (!CHOICES[k].includes(v)) throw new Error(`${k} takes ${CHOICES[k].join(", ")}`);
        if (k === "source" && !HAS_AI && v !== "heur") throw new Error("this page has no AI scores");
        changes[k] = v;
      } else if (SWITCHES.includes(k) || k === "overview" || k === "chat") {
        changes[k] = !!v;
      } else {
        throw new Error(`unknown setting "${k}"; settings: ${[...SETTINGS, "overview", "chat"].join(", ")}`);
      }
    }
    for (const [k, v] of Object.entries(changes)) {
      if (k === "overview") S.ovOpen = v;
      else if (k === "chat") setChatOpen(v);
      else S[k] = v;
    }
    applySettings(changes);
    return {said: Object.entries(changes).map(([k, v]) => describeSetting(k, v)).join(", ") || "nothing to change"};
  },

  filter(c) {
    const ids = FACETS.map(x => x.id);
    const next = {path: F.path, inc: Object.assign({}, F.inc), exc: Object.assign({}, F.exc)};
    if (c.clear === true || c.clear === "*") Object.assign(next, {path: "", inc: {}, exc: {}});
    else if (c.clear) {
      for (const id of [].concat(c.clear)) {
        if (id === "path") next.path = "";
        else { delete next.inc[id]; delete next.exc[id]; }
      }
    }
    if (c.path != null) next.path = String(c.path);
    const pick = (mode, id, vals) => {
      if (!ids.includes(id)) throw new Error(`unknown facet "${id}"; facets: ${ids.join(", ")}`);
      const list = [].concat(vals).filter(v => v != null && v !== "").map(v => facetValue(id, v));
      const other = mode === "inc" ? "exc" : "inc";
      next[mode][id] = list;
      if (next[other][id]) next[other][id] = next[other][id].filter(v => !list.includes(v));
    };
    for (const [id, vals] of Object.entries(c.inc || {})) pick("inc", id, vals);
    for (const [id, vals] of Object.entries(c.exc || {})) pick("exc", id, vals);
    if (c.files) pick("inc", "file", c.files);
    if (c.dirs) pick("inc", "dir", c.dirs);
    Object.assign(F, next);
    $("#path-filter").value = F.path;
    const dim = setDim();
    refresh("filters", dim);
    if (Object.values(F.inc).some(v => v.length) || Object.values(F.exc).some(v => v.length)) openFilters();
    const desc = filterSummary();
    return {said: `${desc.length ? desc.join("; ") : "no filters"}: ${fmt(SHOWN.length)} of ${plural(FILES.length, "file")} shown`, shown: SHOWN.length};
  },

  search(c) {
    const q = String(c.query ?? "").trim();
    if (q && !searchMatcher(q)) throw new Error(`"${q}" isn't a valid /regex/`);
    QUERY = q;
    $("#code-search").value = QUERY;
    search();
    return {said: QUERY ? `code search "${QUERY}": ${plural(HITLIST.length, "hit")} in ${plural(HITS.size, "file")}` : "code search cleared", hits: HITLIST.length};
  },

  lens(c) {
    const {lens, missing} = makeLens(c);
    if (lens.card != null) {  // made through the chat, which keeps it as a set to show again
      const {do: _do, card: _card, from: _from, ...spec} = c;
      SETS.set(lens.card, {id: lens.card, name: lens.name, from: lens.from, spec, lines: lens.count,
        files: new Set([...lens.keys.keys(), ...lens.files]).size});
    }
    setLens(lens);
    if (lens.only) mainEl.scrollTo({top: 0});
    return {
      said: `marked ${lensWhat()}: "${lens.name}"${lens.only ? ", only these shown" : ""}` +
        (missing.length ? `; not in the diff: ${missing.slice(0, 4).join(", ")}${missing.length > 4 ? ` and ${missing.length - 4} more` : ""}` : ""),
      lines: lens.count, files: lensFileCount(), missing,
    };
  },

  clearLens() {
    setLens(null);
    return {said: "marks hidden"};
  },

  showLens(c) {
    const set = showSet(findSet(c.id ?? c.name).id, c.only);
    return {said: `showing "${set.name}" again: ${lensWhat()}`};
  },

  lenses() {
    return {sets: [...SETS.values()].map(s => ({id: s.id, name: s.name, from: s.from, lines: s.lines, files: s.files,
      showing: !!LENS && LENS.card === s.id}))};
  },

  goto(c) {
    if (c.thread) {
      if (!THREADS.has(String(c.thread))) throw new Error(`no thread ${c.thread}`);
      if (!goThread(String(c.thread))) throw new Error(`thread ${c.thread} can't be shown: its file is hidden or isn't in this change`);
      return {said: `went to thread ${c.thread}`};
    }
    if (c.to) {
      const f = currentFile();
      const step = {next: () => stepFocus(1), prev: () => stepFocus(-1), top: () => mainEl.scrollTo({top: 0}),
        next_file: () => { const n = f && ORDER[f.pos + 1]; if (n) goFile(n); },
        prev_file: () => { const p = f && ORDER[f.pos - 1]; if (p) goFile(p); }}[c.to];
      if (!step) throw new Error("to takes next, prev, top, next_file or prev_file");
      step();
      const at = readingLine();
      return {said: `went to the ${c.to.replace("_", " ")}` + (at && c.to !== "top" ? `: ${at.path}${at.line ? ":" + at.line : ""}` : "")};
    }
    const f = needFile(c.path);
    if (isHidden(f)) throw new Error(`${f.path} is hidden by the filters or the marks`);
    const n = parseInt(c.line, 10);
    if (n > 0) {
      const [l] = rowsAt(f, n, n, c.side);
      if (l) {
        revealLine(f, l.hi, l.li, false);
        return {said: `went to ${f.name}:${lineNumber(l)}`};
      }
      goFile(f);
      return {said: `went to ${f.name}; line ${n} isn't in the diff`};
    }
    goFile(f);
    return {said: `went to ${f.name}`};
  },

  note(c) {
    const f = needFile(c.path);
    const n = parseInt(c.line, 10), to = parseInt(c.to, 10);
    if (!(n > 0)) throw new Error("a note needs a line");
    commitNote(f, (c.side === "old" ? "o" : "n") + n, String(c.text ?? ""), c.by || null, to > n ? {from: n, to} : {});
    if (getCard(f).rendered) renderCard(f);
    return {said: c.text ? `wrote a note on ${f.name}:${n}` : `removed the note on ${f.name}:${n}`};
  },

  viewed(c) {
    const files = c.paths === "all" ? ORDER.slice() : [].concat(c.paths ?? c.path ?? []).map(needFile);
    const on = c.on !== false;
    setFilesViewed(files, on);
    return {said: `${plural(files.length, "file")} marked ${on ? "viewed" : "not viewed"}`};
  },

  collapse(c) {
    const files = c.paths == null || c.paths === "all" ? ORDER.slice() : [].concat(c.paths).map(needFile);
    const on = c.on !== false;
    keepAnchor(() => { for (const f of files) setCollapsed(f, on); }, true);
    return {said: `${plural(files.length, "file")} ${on ? "collapsed" : "expanded"}`};
  },

  state() {
    return {state: pageState()};
  },

  files(c) {
    const list = (c.all ? FILES : ORDER).map(f => ({
      path: f.path, status: f.st, kind: f.kind, ext: f.ext || null, module: f.mod || null, add: f.add, del: f.del,
      risk: f.risk, focus: f.focus, viewed: reviewState(f), later: LATER.has(f.path), marked: lensFile(f) ? lensCount(f) || "whole file" : 0,
      shown: f.pos != null && ORDER[f.pos] === f,
    }));
    return {files: list.slice(0, parseInt(c.limit, 10) || 2000), total: list.length};
  },

  lines(c) {
    const match = c.match ? searchMatcher(String(c.match)) : null;
    if (c.match && !match) throw new Error(`"${c.match}" isn't a valid /regex/`);
    const terms = c.path ? pathTerms(c.path) : [];
    const kinds = c.kind ? [].concat(c.kind) : null;
    const limit = clamp(parseInt(c.limit, 10) || 300, 1, 5000);
    const out = [];
    let total = 0;
    for (const f of c.all ? FILES : filterFiles(null, true)) {
      if (terms.some(t => t.test(f) === t.neg) || (kinds && !kinds.includes(f.kind))) continue;
      for (const h of f.hunks) for (const l of h.lines) {
        if ((!l.t && !c.context) || (c.side && lineSide(l) !== c.side)) continue;
        if ((c.min != null && (l.s ?? -1) < c.min) || (c.max != null && (l.s ?? 0) > c.max)) continue;
        if ((c.marked && !inLens(f, l)) || (match && !match(l.x).length)) continue;
        total++;
        if (out.length < limit) {
          out.push({path: f.path, line: lineNumber(l), side: lineSide(l), change: l.t === 1 ? "+" : l.t === 2 ? "-" : " ", score: l.s, text: l.x});
        }
      }
    }
    return {lines: out, total, more: total > out.length};
  },

  notes() {
    return {notes: allNotes().map(n => ({path: n.path, line: n.num, side: n.nk[0] === "o" ? "old" : "new",
      text: n.note.text, code: n.note.line || "", by: n.note.by || null}))};
  },

  css(c) {
    let el = $("#agent-css");
    if (!el) {
      el = document.createElement("style");
      el.id = "agent-css";
      document.head.appendChild(el);
    }
    el.textContent = String(c.css ?? "");
    drawRailSoon();
    return {said: c.css ? "changed the page's styles" : "took the added styles away"};
  },

  async js(c) {
    const AsyncFunction = Object.getPrototypeOf(async function () {}).constructor;
    const value = await new AsyncFunction("lens", String(c.code ?? ""))(API);
    return {said: "ran a script", value: plain(value)};
  },

  toast(c) {
    toast(String(c.text ?? ""));
    return {};
  },
};

async function run(cmd) {
  try {
    if (!cmd || typeof cmd !== "object" || Array.isArray(cmd)) throw new Error('a command is an object, like {"do": "state"}');
    const fn = Object.prototype.hasOwnProperty.call(COMMANDS, cmd.do) ? COMMANDS[cmd.do] : null;
    if (!fn) throw new Error(`unknown command "${cmd.do}"; commands: ${Object.keys(COMMANDS).join(", ")}`);
    return Object.assign({ok: true}, await fn(cmd));
  } catch (e) {
    return {ok: false, error: String((e && e.message) || e)};
  }
}

// What the reader can get back with Undo, each by a name of its own: settings, filters, the search, the marks and added
// styles.
function snapshot() {
  const flat = (name, values) => Object.fromEntries(Object.entries(values).filter(([, v]) => !Array.isArray(v) || v.length).map(([k, v]) => [name + k, JSON.stringify(v)]));
  return {...flat("S.", S), ...flat("inc.", F.inc), ...flat("exc.", F.exc), path: F.path, QUERY, LENS, css: ($("#agent-css") || {}).textContent || ""};
}

// Takes back what one action changed, and leaves what the reader or a later action changed since. When a later one
// changed the same, that one's Undo goes back to before this one.
function undo(id) {
  const {before, after, keys} = CHAT.undo.get(id), now = snapshot();
  CHAT.undo.delete(id);
  for (const k of keys) {
    const later = [...CHAT.undo.entries()].find(([n, a]) => n > id && a.keys.includes(k));
    if (!later) { if (now[k] === after[k]) now[k] = before[k]; } else if (later[1].before[k] === after[k]) later[1].before[k] = before[k];
  }
  restore(now);
}

function restore(snap) {
  const part = name => Object.fromEntries(Object.entries(snap).filter(([k, v]) => k.startsWith(name) && v !== undefined).map(([k, v]) => [k.slice(name.length), JSON.parse(v)]));
  Object.assign(S, part("S."));
  Object.assign(F, {path: snap.path, inc: part("inc."), exc: part("exc.")});
  QUERY = snap.QUERY;
  LENS = snap.LENS;
  rememberSet();
  $("#code-search").value = QUERY;
  $("#path-filter").value = F.path;
  const css = $("#agent-css");
  if (css) css.textContent = snap.css;
  setDim();
  runSearch();
  applyTheme();
  applyViewClasses();
  refresh("scores", true);
}

// The traced steps so far, added up by name; true starts the count again.
function perfSummary(reset) {
  const out = {};
  for (const m of performance.getEntriesByType("measure")) {
    if (!m.name.startsWith("lens:")) continue;
    const s = out[m.name.slice(5)] || (out[m.name.slice(5)] = {count: 0, ms: 0, max: 0});
    s.count++;
    s.ms += m.duration;
    s.max = Math.max(s.max, m.duration);
  }
  for (const s of Object.values(out)) { s.ms = Math.round(s.ms * 10) / 10; s.max = Math.round(s.max * 10) / 10; }
  if (reset) performance.clearMeasures();
  return PERF ? out : "off: add #perf to the address and reload";
}

const API = {
  run, commands: Object.keys(COMMANDS), state: pageState, perf: perfSummary,
  get files() { return FILES; }, get shown() { return ORDER; }, get lens() { return LENS; }, get notes() { return NOTES; },
  get threads() { return [...THREADS.values()]; },
  S, F, META, COMMITS, REASONS, findFile, refresh, renderCard, revealLine, goFile, setCollapsed, setViewed,
  applyViewClasses, applyTheme, renderMarkdown, githubWords, githubLine, Markdown, namedFile, toast, $, $$, esc,
};
window.lens = API;

// ---------------------------------------------------------------------------------------------------------------
// Chat, on a served page: the reader writes to the agent that started the server or to Jev, and both drive the
// page with the commands above

const chatEl = $("#chat"), logEl = $("#chat-log"), inputEl = $("#chat-input");
const CHAT = {open: false, to: "auto", status: {agent: "none", jev: false}, offline: false, busy: "",
  scope: "browser", awaiting: false, msgs: new Map(), heard: [], undo: new Map(), n: 0, queue: Promise.resolve()};
const WHO = {you: "You", agent: "Agent", jev: "Jev"};
const AGENT_STATES = {listening: ["ok", "Agent listening"], working: ["busy", "Agent working"],
  joining: ["busy", "Agent joining"], away: ["off", "Agent away"], none: ["off", "No agent yet"]};

function startChat() {
  $("#chat-btn").hidden = false;
  CHAT.to = store.get("review-lens:chat-to", "auto");
  // Where chat would cover the diff, wait for the reader to ask for it.
  showChat(store.get(KEY + ":chat", S.chatOpen && window.innerWidth > 1200));
  inputEl.value = PARKED.get("chat") || "";
  sizeInput();
  renderChatHead();
  listen();
}

// The browser tries again by itself when the server is away, but gives up when another change's server answers at its
// address, which can be gone again in a moment.
function listen() {
  const events = new EventSource("/api/events?t=" + encodeURIComponent(HOST.token));
  events.onmessage = e => {
    let ev = null;
    try { ev = JSON.parse(e.data); } catch (x) { return; }
    onChatEvent(ev);
  };
  events.onerror = () => {
    CHAT.offline = true;
    renderChatHead();
    if (events.readyState === EventSource.CLOSED) setTimeout(listen, 3000);
  };
  events.onopen = () => { CHAT.offline = false; renderChatHead(); };
}

// A saved page has no server, so its chat only says how to get one: what to paste to an agent.
function startSavedChat() {
  $("#chat-btn").hidden = false;
  chatEl.classList.add("saved");
  for (const el of [$("#chat-to"), $("#chat-form"), logEl]) el.hidden = true;
  $("#chat-status").innerHTML = `<span class="dot off"></span><span>Not connected</span>`;
  $("#chat-btn").title = "Chat: bring in an agent (c)";
  renderConnect();
  showChat(store.get(KEY + ":chat", false));
}

// Shown while no agent is in the chat: what to paste to one with a shell on this computer, so it joins the chat
// of this server, or serves the change with a chat when there is no server.
function renderConnect() {
  const live = HOST && !CHAT.offline;
  const status = CHAT.status.agent;
  const box = $("#chat-connect");
  const browser = live && CHAT.status.browserSession;
  $("#chat-browser").hidden = !browser || !CHAT.status.connected;
  $("#chat-connect-scope").hidden = !browser;
  box.hidden = live && (!CHAT.session || status !== "none" && status !== "away");  // the server says which, first
  if (box.hidden) return;
  if (browser && CHAT.scope === "browser") {
    $("#chat-connect-title").textContent = "Connect one agent";
    $("#chat-connect-text").textContent = "Paste the prompt once into Codex or Claude Code. The same agent gets your questions from current and future browser PRs. Disconnect from any review.";
    $("#chat-connect-prompt").textContent = browserPrompt(browser);
    return;
  }
  const agent = "Claude Code, Codex or another agent with a shell on this computer";
  const [title, text] = !HOST ? ["Serve this page with its chat", `This is a saved file, so its chat isn't live. Paste the prompt to ${agent}, and it serves the change with its chat.`]
    : !live ? ["Serve the page again", `Its server has stopped. Paste the prompt to ${agent}, and it serves the page again, with this chat.`]
    : status === "away" ? ["Bring the agent back", "It stopped listening. Paste the prompt to it again, and it comes back."]
    : ["Bring in an agent", `Copy the prompt and paste it to ${agent}. It joins this chat.`];
  $("#chat-connect-title").textContent = title;
  $("#chat-connect-text").textContent = text;
  $("#chat-connect-prompt").textContent = live ? joinPrompt() : servePrompt();
}

function browserPrompt(session) {
  return [
    "Listen for my questions across Review Lens browser PRs in this session. Keep each PR's chat and work separate.",
    "",
    `Run \`review-lens wait --session ${session}\` in the background. If needed, use --timeout 100 and repeat on timeout.`,
    "Each batch names the PR and its port. Use that exact --session PORT for every reply and page command, even if I open another PR. Answer line questions in their original threads.",
    "After answering, run the same browser wait again. If disconnected, stop and wait for me to reconnect you.",
  ].join("\n");
}

function shellWord(s) {
  return /^[\w@%+=:,./-][\w@%+=:,./#-]*$/.test(s) ? s : `'${s.replace(/'/g, `'\\''`)}'`;
}

function promptTitle() {
  return `"${META.title}"` + (META.label && META.label !== META.title ? ` (${META.label})` : "");
}

function joinPrompt() {
  const at = HOST.port ? ` --session ${HOST.port}` : "";
  return [
    `Join the chat in my review-lens page for ${promptTitle()}, served at ${location.origin}/. I write to you there, and you answer there and drive the page.`,
    "",
    `1. Run \`review-lens wait${at}\` in the background. It returns with what I write. Without a background, add --timeout 100 and run it again when it times out.`,
    `2. Answer with \`review-lens say${at} "…"\`, in Markdown. \`File.kt:42\` links to that line.`,
    `3. Change the page with \`review-lens do${at} '<JSON>'\`: show, hide and mark lines, filter files, change the view. \`review-lens commands\` lists the commands.`,
    "4. Then wait again.",
  ].join("\n");
}

function servePrompt() {
  const where = location.protocol === "file:" ? decodeURIComponent(location.pathname) : location.href;
  const run = META.reopen ? `\`review-lens ${META.reopen.map(shellWord).join(" ")} --serve --open\``
    : `review-lens on ${META.label || "the same change"} with --serve --open (\`review-lens --help\` shows how)`;
  return [
    `Serve my review-lens page for ${promptTitle()} with its chat, and join the chat. I have it open at ${where}.`,
    "",
    `1. Run ${run}. It opens the live page in my browser and keeps serving it. If it doesn't return, run it in the background.`,
    "2. It prints the page's address and the commands for its chat: listen for what I write, answer, and change the page. Follow them.",
  ].join("\n");
}

function showChat(open) {
  CHAT.open = open;
  chatEl.hidden = !open;
  document.body.classList.toggle("chat-open", open);
  $("#chat-btn").classList.toggle("on", open);
  $("#chat-btn").setAttribute("aria-pressed", open);
  countUnread();
  requestAnimationFrame(() => { drawRail(); renderNear(); });
}

function setChatOpen(open) {
  showChat(open);
  store.set(KEY + ":chat", open);
}

// The reader's own choice also goes for the changes they open next, except where the chat would cover the diff.
function toggleChat(open) {
  setChatOpen(open);
  if (window.innerWidth > 1200) { S.chatOpen = open; saveSoon(); }
}

// The chat's button counts what the agent and Jev wrote since the reader last had the chat open.
function countUnread() {
  const key = KEY + ":chat-seen", newest = Math.max(0, ...CHAT.heard);
  if (CHAT.open && newest) store.set(key, newest);
  const seen = store.get(key, 0);
  $("#chat-count").textContent = CHAT.heard.filter(at => at > seen).length || "";
}

function chatTarget() {
  return !CHAT.status.jev && CHAT.to === "jev" ? "auto" : CHAT.to;
}

function renderChatHead() {
  const s = CHAT.status;
  const [cls, text] = CHAT.offline ? ["off", "Server stopped"] : AGENT_STATES[s.agent] || AGENT_STATES.none;
  $("#chat-status").innerHTML = `<span class="dot ${cls}"></span><span>${text}${s.jev && !CHAT.offline ? " · Jev ready" : ""}</span>`;
  $("#chat-btn .dot").className = "dot " + cls;
  const to = chatTarget();
  $("#chat-to").hidden = !s.jev;  // without Jev everything goes to the agent
  for (const b of $$("#chat-to button")) b.classList.toggle("on", b.dataset.v === to);
  inputEl.placeholder = {
    auto: s.jev ? "Ask anything: Jev changes the page, the agent answers the rest" : "Message the agent",
    agent: "Message the agent", jev: "Ask Jev to show, hide, mark or find lines",
  }[to];
  renderBusy();
  renderConnect();
}

function renderBusy() {
  const el = $("#chat-busy");
  const on = CHAT.awaiting && CHAT.status.agent === "working" && !CHAT.offline;  // and hasn't answered yet
  const text = CHAT.busy || (on ? "The agent is on it" : "");
  el.hidden = !text;
  el.innerHTML = text ? `<span class="typing" aria-hidden="true"><i></i><i></i><i></i></span>${esc(text)}` : "";
}

// The reader's notes and viewed files are kept with the change on its server as well as in this browser, so the
// change's page finds them at another address or in another browser. :state-since is the version that both had last,
// and :state-new when the reader last changed it here since. The server puts that together with what was changed in
// another browser meanwhile.
let STATE_PUSH = 0;

function keptLocally() {
  store.set(KEY + ":state-new", Date.now());
  if (!HOST) return;
  clearTimeout(STATE_PUSH);
  STATE_PUSH = setTimeout(() => pushState(), 600);
}

function savedReviewState() {
  return JSON.stringify({notes: NOTES, viewed: VIEWED, later: [...LATER], since: store.get(KEY + ":state-since", "")});
}

// A page that opens takes in what the server has from elsewhere. Later on it stays as the reader sees it.
async function pushState(opening) {
  STATE_PUSH = 0;
  const sent = store.get(KEY + ":state-new", 0);
  try {
    const r = await fetch("/api/state", {method: "POST", headers: {"Content-Type": "application/json", "X-Lens-Token": HOST.token},
      body: savedReviewState()});
    if (!r.ok) return;
    const {version, state} = await r.json();
    store.set(KEY + ":state-since", version);
    if (store.get(KEY + ":state-new", 0) !== sent) return;  // changed again meanwhile, which goes next
    store.set(KEY + ":state-new", 0);
    if (state && opening) takeState(state);
  } catch (e) { /* the server has gone: the next one gets them */ }
}

// What wasn't sent yet goes as the tab closes or reloads, and what the reader was writing waits for them.
window.addEventListener("pagehide", () => {
  if (EDITING) keepWriting();
  if (REVIEW) keepSummary();
  if (HOST) park("chat", inputEl.value);
  if (!HOST || !STATE_PUSH) return;
  clearTimeout(STATE_PUSH);
  navigator.sendBeacon("/api/state?t=" + encodeURIComponent(HOST.token),
    new Blob([savedReviewState()], {type: "application/json"}));
});

// adoptState gets what the server keeps, as the page opens or finds its server again.
function adoptState(state) {
  const some = Object.keys(NOTES).length + Object.keys(VIEWED).length + LATER.size > 0;
  if (store.get(KEY + ":state-new", some) || !state && some) pushState(true);
  else if (state && state.version !== store.get(KEY + ":state-since", "")) takeState(state);
}

function takeState(state) {
  NOTES = state.notes || {};
  followLines();
  VIEWED = state.viewed || {};
  LATER = new Set(state.later || []);
  store.set(KEY + ":later-files", [...LATER]);
  store.set(KEY + ":notes", NOTES);
  store.set(KEY + ":viewed", VIEWED);
  store.set(KEY + ":state-since", state.version);
  store.set(KEY + ":state-new", 0);
  HEADS++;
  refresh("filters", true);
  renderNotesCount();
  if (!$("#notes-drawer").hidden) renderNotes();
}

// The pull request has commits on GitHub that the page lacks: Update makes the page again with them, keeping the
// notes, viewed files, chat and threads. A page that is served in a terminal is started again there.
function showUpdate(head) {
  const bar = $("#update-bar");
  if (!head || !META.head || head === META.head || store.get(KEY + ":later", "") === head) { showBar(bar, false); return; }
  showBar(bar, true, () => {
    bar.innerHTML = `<span>The pull request has newer commits on GitHub (<code>${esc(head.slice(0, 7))}</code>).` +
      `${CHAT.updates ? "" : " Run <code>review-lens</code> again to see them."}</span><button class="link" data-update="later">Later</button>` +
      (CHAT.updates ? `<button class="btn primary" data-update="now">Update</button>` : "");
  });
}

$("#update-bar").addEventListener("click", e => {
  const b = e.target.closest("[data-update]");
  if (!b) return;
  if (b.dataset.update === "now") { updatePage(b); return; }
  const bar = $("#update-bar"), head = (bar.querySelector("code") || {}).textContent;
  store.set(KEY + ":later", GH && GH.head ? GH.head : head);
  showBar(bar, false);
});

async function updatePage(button) {
  const bar = $("#update-bar");
  button.disabled = true;
  try {
    await reach("/api/update", {});
    bar.innerHTML = `<span>Making the page again with the new commits; it reloads by itself.</span>`;
    bar.hidden = false;
  } catch (err) {
    button.disabled = false;
    toast(reason(err));
  }
}

function onChatEvent(ev) {
  if (ev.type === "hello") {
    // The change's next server, after a relaunch: a page with another version of the diff loads it.
    if (HOST.build && ev.build && ev.build !== HOST.build) { location.reload(); return; }
    if (CHAT.session && ev.session !== CHAT.session && LENS) LENS.card = null;  // a new server numbers its sets afresh
    CHAT.session = ev.session;
    logEl.replaceChildren();
    CHAT.msgs.clear();
    CHAT.heard = [];
    SETS.clear();
    CHAT.awaiting = false;
    for (const m of ev.history || []) {
      if (m.kind === "lens") { addSet(m); continue; }
      addMsg(m);
      if (m.from === "agent") CHAT.awaiting = false;
      else if (m.from === "you" && m.routed === "agent") CHAT.awaiting = true;
    }
    if (!(ev.history || []).length) showHints();
    countUnread();
    CHAT.status = ev.status || CHAT.status;
    renderChatHead();
    CHAT.updates = !!ev.updates;
    GH = ev.github || null;
    CHECKS = ev.checks || CHECKS;  // the change's next server reads them again in a moment
    setPull(ev.pull);
    if (ev.threads) setThreads(ev.threads);
    renderChecks();
    adoptState(ev.state);
    showUpdate(ev.newHead);
    // The set that was showing before a reload.
    const [session, card] = String(store.get(KEY + ":set", "")).split(":");
    if (!LENS && session === ev.session && SETS.has(+card)) showSet(+card);
    else renderLensBar();
  } else if (ev.type === "msg") {
    hideHints();
    addMsg(ev.msg);
    countUnread();
    if (ev.msg.from === "agent") { CHAT.awaiting = false; renderBusy(); }
  } else if (ev.type === "status") {
    CHAT.status = ev;
    renderChatHead();
  } else if (ev.type === "busy") {
    CHAT.busy = ev.text || "";
    renderBusy();
  } else if (ev.type === "routed") {
    routeTag(ev);
    if (ev.to === "agent") { CHAT.awaiting = true; renderBusy(); }
  } else if (ev.type === "do") {
    // One after the other. A script that never ends holds up the next ones for as long as its sender waits for it.
    CHAT.queue = CHAT.queue.then(() => Promise.race([runRemote(ev), new Promise(go => setTimeout(go, 30000))]));
  } else if (ev.type === "thread") {
    onThreadEvent(ev);
  } else if (ev.type === "reload") {
    location.reload();
  } else if (ev.type === "newHead") {
    showUpdate(ev.head);
  } else if (ev.type === "build") {
    // The change's server made its page while this tab waited with an earlier one.
    if (HOST.build && ev.build && ev.build !== HOST.build) location.reload();
  } else if (ev.type === "threads") {
    GH = ev.github || GH;
    setThreads(ev.threads);
  } else if (ev.type === "checks") {
    CHECKS = ev.checks;
    renderChecks();
    renderReviewers();
  } else if (ev.type === "pull") {
    setPull(ev.pull);
  } else if (ev.type === "github") {
    GH = Object.assign({}, GH, {error: ev.error});
    convEl._html = null;
    renderConversation();
  }
}

function appendLog(el) {
  const atEnd = logEl.scrollHeight - logEl.scrollTop - logEl.clientHeight < 60;
  logEl.appendChild(el);
  if (atEnd) logEl.scrollTop = logEl.scrollHeight;
}

function addMsg(m) {
  const el = document.createElement("div");
  const from = WHO[m.from] ? m.from : "sys";
  if (m.kind === "thread") {
    el.className = "act thread-act";
    el.innerHTML = `<b>${esc(WHO[m.from] || "review-lens")}</b> ${esc(String(m.text || "").replace(/ at `[^`]*`$/, "").toLowerCase())} at ` +
      `<a href="#" data-thread-go="${esc(m.thread)}">${esc(m.where || "the thread")}</a>`;
    CHAT.msgs.set(m.id, el);
    appendLog(el);
    return;
  }
  // Who speaks is said when it changes.
  el.className = `msg ${from}${logEl.lastElementChild?.matches(`.msg.${from}`) ? " more" : ""}`;
  if (from === "agent" || from === "jev") CHAT.heard.push(m.at || 0);
  const at = m.thread ? ` · ${m.mode === "write" ? "write a comment" : "ask"} at <a href="#" data-thread-go="${esc(m.thread)}">${esc(m.where || "a thread")}</a>` : "";
  el.innerHTML = `<div class="who">${esc(WHO[m.from] || "review-lens")}${at}<span class="to"></span></div>` +
    (from === "you" ? `<div class="body">${esc(m.text)}</div>` : `<div class="body md">${renderMarkdown(m.text)}</div>`);
  CHAT.msgs.set(m.id, el);
  appendLog(el);
  if (m.routed) routeTag({id: m.id, to: m.routed, label: m.label});
}

// Who a message went to, where there are two who could have it.
function routeTag(ev) {
  const el = CHAT.msgs.get(ev.id);
  if (!el || !HOST?.jev) return;
  $(".to", el).textContent = ` → ${ev.to === "agent" ? "the agent" : "Jev"}${ev.label ? " · " + ev.label : ""}`;
  el.classList.remove("more");
}

function showHints() {
  const names = new Map();
  for (const f of FILES) if (f.lang && f.kind === "source") names.set(typeOf(f.ext)[1], (names.get(typeOf(f.ext)[1]) || 0) + 1);
  const [name] = [...names.entries()].sort((a, b) => b[1] - a[1])[0] || [];
  const hints = ["Show me all hardcoded strings", name ? `Only ${name} files` : "Hide the tests", "Side by side, and fold quiet lines",
    "What does this change do?"];
  const el = document.createElement("div");
  el.className = "chat-hints";
  el.innerHTML = `<p class="muted small">${HOST.jev ? "Jev turns requests about the page into changes to it, and finds the lines you describe. The agent answers questions and can change anything on the page." : "The agent answers questions and can change anything on the page."} Undo puts the page back.</p>` +
    `<div class="chips">${hints.map(h => `<button class="chip" data-hint="${esc(h)}"><span class="lb">${esc(h)}</span></button>`).join("")}</div>`;
  logEl.appendChild(el);
}

function hideHints() {
  const el = $(".chat-hints", logEl);
  if (el) el.remove();
}

async function runRemote(ev) {
  const cmds = [].concat(ev.cmds || []).map(c => {
    if (c && c.do === "lens" && !c.from) return Object.assign({}, c, {from: ev.from});
    if (c && c.do === "note" && c.by === undefined && ev.from === "agent") return Object.assign({}, c, {by: "the agent"});
    return c;
  });
  const changes = cmds.some(c => !(c && QUIET.has(c.do)));
  const snap = changes ? snapshot() : null;
  const results = [];
  for (const c of cmds) results.push(await run(c));
  if (changes || results.some(r => !r.ok)) logAction(ev, cmds, results, snap);
  if (ev.id) {
    try {
      await fetch("/api/reply", {method: "POST", headers: {"Content-Type": "application/json", "X-Lens-Token": HOST.token},
        body: JSON.stringify({id: ev.id, results})});
    } catch (e) { /* the server has gone, so nobody waits for the answer */ }
  }
}

function logAction(ev, cmds, results, snap) {
  hideHints();
  // A set of marks gets a card of its own, to show it again later; the rest of the batch gets a line with Undo.
  const sets = cmds.map((c, k) => c && c.do === "lens" && results[k].ok && c.card != null ? SETS.get(+c.card) : null);
  const said = results.map((r, k) => sets[k] ? "" : r.ok ? esc(r.said || "")
    : `<span class="err">${esc((cmds[k] && cmds[k].do) || "command")} failed: ${esc(r.error)}</span>`).filter(Boolean);
  const scripts = cmds.filter(c => c && (c.do === "js" || c.do === "css")).map(c => c.code ?? c.css);
  if (said.length || scripts.length || !sets.some(Boolean)) {
    const id = ++CHAT.n;
    const after = snap && snapshot(), keys = snap ? Object.keys({...snap, ...after}).filter(k => snap[k] !== after[k]) : [];
    if (keys.length) CHAT.undo.set(id, {before: snap, after, keys});
    const el = document.createElement("div");
    el.className = "act";
    el.innerHTML = `<b>${esc(WHO[ev.from] || "A script")}</b>${ev.label ? ` <span class="muted">(${esc(ev.label)})</span>` : ""}: ${said.join("; ") || "done"}` +
      (keys.length ? ` <button class="link" data-undo="${id}" title="Put back the settings, filters, search, marks and styles that this changed">Undo</button>` : "") +
      (scripts.length ? `<details><summary>What it ran</summary><pre>${esc(scripts.join("\n\n"))}</pre></details>` : "");
    appendLog(el);
  }
  for (const set of sets) if (set) appendLog(setCard(set));
  renderSetCards();
}

function addSet(m) {
  const set = {id: m.id, name: m.name || "Marked lines", from: m.from, spec: m.lens || {}, lines: m.lines || 0, files: m.files || 0};
  SETS.set(set.id, set);
  appendLog(setCard(set));
}

function setCard(set) {
  const el = document.createElement("div");
  el.className = "set-card";
  el.dataset.set = set.id;
  el.innerHTML = `${DOT}<div class="set-main"><div class="set-name">${esc(set.name)}</div>` +
    `<div class="set-what">${setWhat(set)} · ${esc(WHO[set.from] || set.from || "marked")}</div></div>` +
    `<button class="btn" data-set="${set.id}">Show</button>`;
  return el;
}

async function sendChat(text) {
  text = String(text || "").trim();
  if (!text) return;
  inputEl.value = "";
  sizeInput();
  try {
    await reach("/api/chat", {text, to: chatTarget(), state: chatState()});
  } catch (e) {
    inputEl.value = [text, inputEl.value].filter(Boolean).join("\n");  // before what was written since
    sizeInput();
    toast(`Couldn't send it: ${e.message}`);
  }
}

// Sent along with each message: Jev looks for lines in the files the filters show, whatever is marked.
function chatState() {
  const scope = filterFiles(null, true);
  return {summary: stateSummary(), shown: scope.length < FILES.length ? scope.map(f => f.path) : null,
    settings: Object.fromEntries(SETTINGS.map(k => [k, S[k]])), lens: LENS ? LENS.name : null};
}

function sizeInput() {
  inputEl.style.height = "auto";
  inputEl.style.height = Math.min(160, inputEl.scrollHeight + 2) + "px";
}

$("#chat-form").addEventListener("submit", e => { e.preventDefault(); sendChat(inputEl.value); });
inputEl.addEventListener("input", sizeInput);
inputEl.addEventListener("keydown", e => {
  if (e.key === "Enter" && !e.shiftKey && !e.isComposing) { e.preventDefault(); sendChat(inputEl.value); }
  else if (e.key === "Escape") { e.preventDefault(); e.stopPropagation(); inputEl.blur(); }
});
$("#chat-to").addEventListener("click", e => {
  const b = e.target.closest("button");
  if (!b) return;
  CHAT.to = b.dataset.v;
  store.set("review-lens:chat-to", CHAT.to);
  renderChatHead();
  inputEl.focus();
});
$("#chat-btn").addEventListener("click", () => { toggleChat(!CHAT.open); if (CHAT.open) inputEl.focus(); });
$("#chat-close").addEventListener("click", () => toggleChat(false));
$("#chat-connect-scope").addEventListener("click", e => {
  const selected = e.target.closest("button[data-scope]");
  if (!selected) return;
  CHAT.scope = selected.dataset.scope;
  for (const button of $$("#chat-connect-scope button")) {
    button.classList.toggle("on", button === selected);
    button.setAttribute("aria-pressed", String(button === selected));
  }
  renderConnect();
});
$("#chat-disconnect").addEventListener("click", async () => {
  try {
    await reach("/api/disconnect", {session: CHAT.status.browserSession});
    toast("Agent disconnected from all browser PRs");
  } catch (error) {
    toast(`Couldn't disconnect the agent: ${error.message}`);
  }
});
$("#chat-connect-copy").addEventListener("click", e => {
  const button = e.currentTarget;
  copyText($("#chat-connect-prompt").textContent);
  setLabel(button, "Copied");
  clearTimeout(button.copied);
  button.copied = setTimeout(() => setLabel(button, "Copy the prompt"), 1600);
});
$("#chat-connect-show").addEventListener("click", e => {
  const prompt = $("#chat-connect-prompt"), show = prompt.hidden;
  prompt.hidden = !show;
  e.currentTarget.textContent = show ? "Hide it" : "Show it";
  e.currentTarget.setAttribute("aria-expanded", String(show));
});
logEl.addEventListener("click", e => {
  const back = e.target.closest("[data-undo]");
  if (back) {
    undo(+back.dataset.undo);
    back.replaceWith(Object.assign(document.createElement("span"), {className: "muted", textContent: "undone"}));
    return;
  }
  const thread = e.target.closest("[data-thread-go]");
  if (thread) { e.preventDefault(); goThread(thread.dataset.threadGo); return; }
  const card = e.target.closest("button[data-set]");
  if (card) {
    if (LENS && LENS.card === +card.dataset.set) setLens(null);
    else showSet(+card.dataset.set);
    return;
  }
  const hint = e.target.closest("[data-hint]");
  if (hint) { hideHints(); sendChat(hint.dataset.hint); }  // gone at once, so a second click doesn't send it again
});

$("#threads-btn").addEventListener("click", () => setDrawer("threads", !drawerOpen("threads")));
$("#threads-close").addEventListener("click", () => setDrawer("threads", false));
$("#threads-show").addEventListener("click", () => { threadsLens(!(LENS && LENS.threads)); renderThreadsDrawer(); });
$("#threads-filter").addEventListener("click", e => {
  const b = e.target.closest("[data-tf]");
  if (b) { THREAD_FILTER = b.dataset.tf; renderThreadsDrawer(); }
});
$("#threads-list").addEventListener("click", e => {
  const item = e.target.closest("[data-thread-go]");
  if (item && goThread(item.dataset.threadGo) && window.innerWidth <= 900) setDrawer("threads", false);
});

$("#lens-bar").addEventListener("click", e => {
  if (LENS && e.target.closest('[data-lens="clear"]')) setLens(null);
});
$("#lens-bar").addEventListener("change", e => {
  if (e.target.dataset.lens === "only" && LENS) { LENS.only = e.target.checked; setLens(LENS); }
  else if (e.target.id === "lens-pick" && e.target.value) showSet(+e.target.value);
});

// ---------------------------------------------------------------------------------------------------------------
// Start

// The file that the address names, as #file=<path>. A % that starts no escape stands for itself.
function linkedFile() {
  let hash = location.hash.slice(1);
  try { hash = decodeURIComponent(hash); } catch (e) { /* as it is */ }
  return hash.startsWith("file=") ? FILES.find(f => f.path === hash.slice(5)) : null;
}
window.addEventListener("hashchange", () => goFile(linkedFile()));

function start() {
  analysisButton.hidden = !analysisHost;
  applyTheme();
  buildControls();
  applyViewClasses();
  renderHeader();
  fitToolbar(true);
  setToolbarHeight();  // before the cards and the tree: measured now, it lays out a page of a few elements
  setDim();
  followLines();
  recomputeScores();
  computeOrder();
  layoutCards();
  renderOverview();
  renderConversation();
  renderTree();
  renderFacets();
  renderProgress();
  renderNotesCount();
  railModel();
  if (S.filtersOpen || Object.values(F.inc).some(v => v && v.length) || Object.values(F.exc).some(v => v && v.length)) openFilters();
  const place = store.get(KEY + ":place", null);
  const fromHash = linkedFile();
  if (fromHash) goFile(fromHash);
  else if (place) {
    // Back where the reader left off; twice, since drawing the cards above changes their heights.
    const f = FILES.find(x => x.path === place.path);
    if (f && f.pos != null && ORDER[f.pos] === f) {
      for (let k = 0; k < 2; k++) {
        mainEl.scrollTop = fileTop(f) + (place.off || 0);
        renderNear();
      }
      // The line itself, as what was opened in the file above it is closed again, and new commits move it.
      const l = place.nk && lineForNote(f, place.nk), n = place.nk && place.nk[0] === "n" ? +place.nk.slice(1) : 0;
      if (l || openContext(f, n)) keepRow({f, hi: l?.hi, li: l?.li, nk: place.nk, top: place.top});
    }
  }
  if (window.matchMedia) window.matchMedia("(prefers-color-scheme: dark)").addEventListener("change", () => { standStill(); drawRail(); });
  renderNear();
  updateCurrentFromScroll();
  drawRail();
  renderFocusNav();
  if (HOST) { startChat(); syncCheckpoint(); }
  else if (!META.comparison) startSavedChat();
  if (DATA.threads && DATA.threads.length && !HOST) setThreads(DATA.threads);
  renderThreadsButton();
  FIRST = false;
}

start();
// In the browser extension this page's bar stands for the extension's own.
const viewer = HOST && window.parent !== window && location.ancestorOrigins?.[0] || "";
if (/^(chrome|safari-web)-extension:\/\//.test(viewer)) window.parent.postMessage({type: "review-lens-page", title: document.title}, viewer);
if (analysisHost) scheduleAnalysis();
const firmwareHost = META.comparisonFirmware || (HOST?.firmware ? HOST : null);
const updateFirmware = firmwareHost && firmwarePanel(firmwareHost, { setFirmwareEvidence, functionHit, $, esc, plural, fmt, signed, BY_PATH, BY_OLD_PATH, rowsAt, pathHTML, byPath, changeRowsHTML, goFile, revealLine });
if (META.progressive) loadProgressiveAttribution();

async function loadProgressiveAttribution() {
  const status = $("#load-status");
  status.hidden = false;
  status.textContent = "Loading commit history…";
  try {
    const response = await fetch("/api/attribution", {headers: {"X-Lens-Token": META.progressive.token}});
    if (!response.ok) throw new Error(`Commit history request failed (${response.status})`);
    const update = await response.json();
    if (!Array.isArray(update.files) || update.files.length !== FILES.length) throw new Error("Incomplete commit history");
    for (let i = 0; i < FILES.length; i++) {
      const file = FILES[i], row = update.files[i];
      if (row.c) file.c = row.c;
      file.commits = row.commits || [];
      for (const [hi, li, commit] of row.lines || []) file.hunks[hi].lines[li].c = commit < 0 ? null : commit;
    }
    COMMIT_STATS = null;
    changeMap.attributed(update.files.some(row => row.c));
    if (updateFirmware) updateFirmware();
    refresh("filters", true);
    status.hidden = true;
  } catch (error) {
    status.textContent = "Commit history unavailable; open the saved report";
    console.error("review-lens:", error);
  }
}
})();
