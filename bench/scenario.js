// The page half of bench/bench.mjs: measures the review-lens page it runs in. It opens a page with #perf, so the page
// traces its own steps, and then runs lensBench(). It works by hand too: open a page with #perf at the end of its
// address, paste this file into the console, and run: await lensBench()
//
// Every time here is main-thread time, which is what makes a page feel slow: a frame that takes more than 16.7 ms
// drops a frame at 60 Hz, and a click that takes more than 100 ms feels late.
window.lensBench = async function lensBench(opts = {}) {
  const o = Object.assign({repeat: 5, scrollStep: 120, scrollFrames: 600, jumps: 12}, opts);
  const lens = window.lens;
  const main = document.getElementById("main");
  const sleep = ms => new Promise(r => setTimeout(r, ms));
  // The next frame: when it starts, and when its style, layout and paint are done and the main thread is free.
  const frame = () => new Promise(resolve => requestAnimationFrame(start => {
    const ch = new MessageChannel();
    ch.port1.onmessage = () => resolve({start, end: performance.now()});
    ch.port2.postMessage(0);
  }));
  // Waits until the page has nothing more to do: its debounced redraws come within 120 ms.
  const settle = async () => { await sleep(150); await frame(); };
  const key = k => document.dispatchEvent(new KeyboardEvent("keydown", {key: k, bubbles: true, cancelable: true}));
  const sorted = a => [...a].sort((x, y) => x - y);
  const pct = (a, p) => { const s = sorted(a); return s.length ? s[Math.min(s.length - 1, Math.floor(p * s.length))] : null; };
  const r1 = n => n == null ? null : Math.round(n * 10) / 10;
  // The page's own steps, and with reset true, a fresh start; page code from before lens.perf has none
  const perf = reset => lens.perf ? lens.perf(reset) : {};
  const out = {load: {}, scroll: {}, actions: {}, page: {}};

  // Opening: the main thread's work until the first view is painted. The page has been read and its script run when
  // the document is loaded (bench.mjs notes when, before the page's script), and then comes the first frame's style,
  // layout and paint, without the wait for the frame. Measured from outside the page, any page code is measured
  // alike. The page's own steps say where the time went: reading the HTML and compiling the script come before the
  // script's first line, then the data and the first draw.
  const steps = perf();
  const first = window.__lensFirstFrame;
  const ms = name => steps[name] ? steps[name].ms : null;
  const frameMs = first ? first.end - first.start : 0;
  out.load = {boot: r1(ms("boot")), data: r1(ms("data")), start: r1(ms("start")), frame: first ? r1(frameMs) : null,
    steps};
  out.load.ready = r1(window.__lensLoaded != null ? window.__lensLoaded + frameMs
    : ms("boot") + ms("data") + ms("start") + frameMs);  // pasted into the console, from the page's own steps
  if (out.load.boot != null) {
    out.load.other = r1(out.load.ready - out.load.boot - out.load.data - out.load.start - (out.load.frame || 0));
  }
  perf(true);

  // Scrolling: down through the page in steps, as fast as a quick flick, and back up
  async function scroll(dir) {
    const busy = [], gaps = [];
    let last = (await frame()).start, moved = 0;
    for (let k = 0; k < o.scrollFrames; k++) {
      const before = main.scrollTop;
      main.scrollTop = before + dir * o.scrollStep;
      const f = await frame();
      busy.push(f.end - f.start);
      gaps.push(f.start - last);
      last = f.start;
      if (main.scrollTop === before) break;
      moved += Math.abs(main.scrollTop - before);
    }
    const dropped = gaps.reduce((n, g) => n + Math.max(0, Math.round(g / 16.67) - 1), 0);
    return {frames: busy.length, px: Math.round(moved), p50: r1(pct(busy, 0.5)), p95: r1(pct(busy, 0.95)),
      max: r1(Math.max(...busy)), over16: busy.filter(b => b > 16.7).length, over50: busy.filter(b => b > 50).length, dropped};
  }
  main.scrollTop = 0;
  await settle();
  out.scroll.down = await scroll(1);
  out.scroll.downSteps = perf(true);
  await settle();
  out.scroll.up = await scroll(-1);
  perf(true);

  // Actions: the main thread's time from the key or command until the next frame is painted, without the wait for
  // that frame to come round; the median of several
  async function time(name, fn, repeat = o.repeat) {
    const runs = [];
    for (let k = 0; k < repeat; k++) {
      await settle();
      const t = performance.now();
      await fn(k);
      const s = performance.now();
      const f = await frame();
      runs.push(s - t + f.end - Math.max(f.start, s));
    }
    out.actions[name] = {ms: r1(pct(runs, 0.5)), max: r1(Math.max(...runs))};
  }
  const changed = [];
  for (const f of lens.files) for (const h of f.hunks) for (const l of h.lines) {
    if (l.t && changed.length < 300) changed.push({path: f.path, line: l.t === 2 ? l.o : l.n, side: l.t === 2 ? "old" : "new"});
  }
  main.scrollTop = 0;
  await time("threshold ±5", k => key(k % 2 ? "[" : "]"));
  await time("split / unified", () => key("s"), 4);
  await time("fold quiet", () => key("f"), 4);
  await time("wrap", () => key("w"), 4);
  await time("heat", () => key("h"), 3);
  await time("score column", () => key("#"), 4);
  await time("theme", () => key("t"), 3);
  await time("next file (j)", () => key("j"), o.jumps);
  await time("next focus (n)", () => key("n"), o.jumps);
  await time("collapse all (O)", () => key("O"), 2);
  await time("group by module", k => lens.run({do: "set", group: k % 2 ? "tree" : "module"}), 4);
  await time("sort by importance", k => lens.run({do: "set", sort: k % 2 ? "path" : "risk"}), 4);
  await time("search", k => lens.run({do: "search", query: k % 2 ? "" : "return"}), 4);
  await time("filter path", k => lens.run({do: "filter", path: k % 2 ? "" : "kt"}), 4);
  await time("filter kind", k => lens.run({do: "filter", clear: "kind", inc: k % 2 ? {} : {kind: ["source"]}}), 4);
  if (changed.length) await time("mark 300 lines", k => k % 2 ? key("x") : lens.run({do: "lens", name: "Bench", lines: changed}), 4);
  await time("mark viewed (r)", () => key("r"), 3);
  out.actions.steps = perf(true);

  out.page = {
    files: lens.files.length, nodes: document.getElementsByTagName("*").length,
    heapMB: performance.memory ? r1(performance.memory.usedJSHeapSize / 1048576) : null,
    height: main.scrollHeight,
  };
  return out;
};
