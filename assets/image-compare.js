// Two versions of an image, compared: one shared scale, centred images, a
// persistent scrub fraction, and no captions over pixels.
const ImageCompare = (() => {
  const states = new Map(), mounted = new WeakMap(), containers = new WeakMap(), live = new Set();
  const icon = d => `<svg viewBox="0 0 16 16" aria-hidden="true"><path d="${d}"/></svg>`;
  // What each way is called, what it does, and what its button shows. On a phone the arrow says it without the word.
  const WIPE = '<span class="ic-word">Wipe</span>';
  const modes = [
    ['wipeHorizontal', 'Wipe across', 'Drag the divider: Before on its left, After on its right', icon('M5 5 2 8l3 3M11 5l3 3-3 3M2 8h12') + WIPE],
    ['wipeVertical', 'Wipe down', 'Drag the divider: Before above it, After below it', icon('M5 5l3-3 3 3M5 11l3 3 3-3M8 2v12') + WIPE],
    ['fade', 'Fade', 'Fade from Before to After with the slider'],
    ['difference', 'Difference', 'Changed pixels in magenta, over a faded After'],
    ['sideBySide', 'Side by side', 'Before and After next to each other'],
  ];
  const zooms = [0.25, 0.5, 1, 2, 4, 8, 16];
  const backgrounds = [['checker', 'Checkerboard'], ['white', 'White'], ['black', 'Black']];
  // The mode and background the reader chose last, which every preview they haven't set themselves follows.
  const preferred = { mode: 'wipeHorizontal', background: 'checker' };
  function prefer(key, value) {
    preferred[key] = value;
    for (const view of live) {
      if (view.state.own[key] || view.state[key] === value) continue;
      view.state[key] = value;
      // One still loading draws with the new value when it has loaded.
      if (!view.root.classList.contains('ic-pending')) view.update();
    }
  }
  // The slider's thumb width, the gap between side-by-side panes, and the size tiny images are enlarged towards.
  const THUMB = 14, GAP = 16, MAGNIFY = 128;
  const EXPAND = icon('M9.5 2.5h4v4M13.5 2.5 9 7M6.5 13.5h-4v-4M2.5 13.5 7 9'), CLOSE = icon('m4 4 8 8M12 4l-8 8');
  const esc = value => String(value).replace(/[&<>"']/g, c => ({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]));
  const scrubMode = mode => ['wipeHorizontal', 'wipeVertical', 'fade'].includes(mode);
  const clamp = value => Math.max(0, Math.min(1, value));
  const label = side => side === 'old' ? 'Before' : 'After';
  function specs(file) {
    const result = [];
    if (file.img) result.push({ kind: 'image', title: 'Image', ...file.img });
    if (file.pdf) result.push({ kind: 'pdf', title: 'PDF', ...file.pdf });
    // Markdown can hold several diagrams of a kind; number them so each comparison says which one it is.
    const diagrams = file.diagrams || [], counts = {}, seen = {};
    for (const diagram of diagrams) counts[diagram.kind] = (counts[diagram.kind] || 0) + 1;
    for (const diagram of diagrams) {
      seen[diagram.kind] = (seen[diagram.kind] || 0) + 1;
      result.push({ ...diagram, title: `${diagram.title} diagram${counts[diagram.kind] > 1 ? ` ${seen[diagram.kind]}` : ''}` });
    }
    return result;
  }
  function html(file) {
    return specs(file).map((spec, index) => `<section class="image-compare" style="min-height:300px" data-preview="${index}" aria-label="${esc(spec.title)} comparison">` +
      `<div class="ic-loading" role="status">Loading preview…</div></section>`).join('');
  }
  // Observed within the cards' scroller, whose margin then starts a preview before it scrolls into sight.
  const observer = new IntersectionObserver(entries => {
    for (const entry of entries) {
      const view = mounted.get(entry.target);
      if (entry.isIntersecting) view?.start();
      else view?.suspend();
    }
  }, { root: document.getElementById('main'), rootMargin: '300px' });
  function mount(container, file) {
    const sources = specs(file);
    const titled = sources.length > 1 || /^(md|markdown)$/i.test(file.ext || '');
    const views = [];
    for (const root of container.querySelectorAll('.image-compare')) {
      const index = +root.dataset.preview, key = `${file.i}:${index}`;
      // A body drawn again takes back its views, loaded and sized, instead of loading them again.
      let view = parked.get(key);
      if (view) {
        parked.delete(key);
        if (view.dialog) view.placeholder = root;
        else root.replaceWith(view.root);
      } else {
        if (!states.has(key)) states.set(key, { mode: preferred.mode, fraction: 0.5, page: 1, zoom: 'fit', background: preferred.background, panX: 0, panY: 0, own: {} });
        view = new CompareView(root, sources[index], file, states.get(key), titled);
        view.key = key;
        mounted.set(root, view); observer.observe(root);
      }
      views.push(view);
    }
    containers.set(container, views);
  }
  // Views of a body being cleared wait until the end of the task, in case it is drawn again at once (a toolbar
  // toggle draws every body on screen again); the ones not taken back are disposed of then.
  const parked = new Map();
  function dispose(container) {
    for (const view of containers.get(container) || []) parked.set(view.key, view);
    containers.delete(container);
    if (parked.size) queueMicrotask(sweep);
  }
  function sweep() {
    for (const view of parked.values()) { observer.unobserve(view.root); view.dispose(); mounted.delete(view.root); }
    parked.clear();
  }
  async function loadImage(source) {
    if (!/^data:image\/[a-z0-9.+-]+[;,]/i.test(source)) throw new Error('Unsupported image data.');
    const image = new Image(); image.src = source;
    await image.decode();
    if (!image.naturalWidth || !image.naturalHeight) throw new Error('Image could not be decoded.');
    return { image, width: image.naturalWidth, height: image.naturalHeight };
  }
  class CompareView {
    constructor(root, spec, file, state, titled) {
      Object.assign(this, { root, spec, file, state, titled, images: {}, errors: {}, generation: 0, dead: false });
    }
    // PDF pages and rendered diagrams lie on white paper; an image's background is the reader's choice.
    get paper() { return this.spec.kind !== 'image'; }
    get vector() { return this.paper || /^svg$/i.test(this.file.ext || ''); }
    start() {
      if (this.started || this.dead) return;
      this.started = true;
      live.add(this);
      for (const key of ['mode', 'background']) if (!this.state.own[key]) this.state[key] = preferred[key];
      this.events = new AbortController();
      const on = (target, type, handler, options = {}) => target.addEventListener(type, handler, { ...options, signal: this.events.signal });
      this.root.classList.add('ic-pending');
      this.root.innerHTML = `<div class="ic-toolbar">${this.titled ? `<span class="ic-title">${esc(this.spec.title)}</span>` : ''}` +
        `<div class="seg ic-modes" role="group" aria-label="Comparison mode">${modes.map(([value, name, tip, shown = name]) => `<button type="button" data-mode="${value}" title="${esc(tip)}" aria-label="${name}">${shown}</button>`).join('')}</div>` +
        `<div class="ic-tools"><div class="ic-pages" hidden><button type="button" class="btn ic-icon" data-page-step="-1" aria-label="Previous PDF page" title="Previous page">${icon('m10 3-5 5 5 5')}</button>` +
        `<input type="number" min="1" value="1" aria-label="PDF page"><span class="ic-page-count"></span>` +
        `<button type="button" class="btn ic-icon" data-page-step="1" aria-label="Next PDF page" title="Next page">${icon('m6 3 5 5-5 5')}</button></div>` +
        `<div class="seg ic-zoom" role="group" aria-label="Zoom"><button type="button" data-zoom="out" aria-label="Zoom out" title="Zoom out (−)">${icon('M3.5 8h9')}</button>` +
        `<button type="button" data-zoom="fit" class="ic-zoom-level"></button><button type="button" data-zoom="in" aria-label="Zoom in" title="Zoom in (+)">${icon('M3.5 8h9M8 3.5v9')}</button></div>` +
        (this.paper ? '' : `<div class="seg ic-backgrounds" role="group" aria-label="Background">${backgrounds.map(([value, name]) =>
          `<button type="button" data-background="${value}" aria-label="${name} background" title="${name} background"><i class="ic-swatch ${value}"></i></button>`).join('')}</div>`) +
        `<button type="button" class="btn ic-icon ic-expand" aria-label="Expand image comparison" title="Expand">${EXPAND}</button></div></div>` +
        `<div class="ic-view"><div class="ic-captions"></div><div class="ic-stage"><div class="ic-paper"></div><div class="ic-paper"></div>` +
        `<canvas class="ic-canvas" tabindex="0"></canvas></div>` +
        `<input class="ic-range" type="range" min="0" max="100" step="1" value="50" aria-label="Comparison position"></div>` +
        `<div class="ic-meta"><span class="ic-dimensions"></span><span class="ic-page-total"></span><span class="ic-stats"></span><span class="ic-hint"></span><span class="ic-downloads"></span></div>` +
        `<div class="ic-status" role="status">Loading preview…</div>`;
      const $ = selector => this.root.querySelector(selector);
      Object.assign(this, { canvas: $('canvas'), view: $('.ic-view'), stage: $('.ic-stage'), captions: $('.ic-captions'), range: $('.ic-range'),
        status: $('.ic-status'), zoomLevel: $('.ic-zoom-level'), papers: [...this.root.querySelectorAll('.ic-paper')] });
      if (this.spec.kind === 'pdf') {
        const links = ['old', 'new'].filter(side => /^data:application\/pdf;base64,/.test(this.spec[side] || '')).map(side => {
          const link = document.createElement('a'); link.textContent = label(side); link.href = this.spec[side];
          link.setAttribute('aria-label', `Download the ${label(side)} PDF`);
          link.download = `${label(side).toLowerCase()}-${(side === 'old' ? this.file.old || this.file.path : this.file.path).split('/').pop()}`;
          return link;
        });
        if (links.length) $('.ic-downloads').append('Download PDF: ', ...links.flatMap((link, i) => i ? [' · ', link] : [link]));
      }
      on(this.root, 'click', event => {
        const button = event.target.closest('button');
        if (!button) return;
        if (button.dataset.mode) this.choose('mode', button.dataset.mode);
        else if (button.dataset.background) this.choose('background', button.dataset.background);
        else if (button.dataset.zoom === 'fit') this.zoomTo(this.state.zoom === 'fit' ? 1 : 'fit');
        else if (button.dataset.zoom) this.step(button.dataset.zoom === 'in' ? 1 : -1);
        else if (button.dataset.pageStep) this.page(this.state.page + +button.dataset.pageStep);
        else if (button.classList.contains('ic-expand')) this.expand();
        else if (button.classList.contains('ic-show-difference')) this.choose('mode', 'difference');
      });
      on($('.ic-pages input'), 'change', event => this.page(+event.target.value));
      on(this.range, 'input', () => this.fraction(+this.range.value / 100));
      // Dragging moves the divider, or the fade at the pointer. Once zoomed past the panel it pans instead,
      // except on the divider itself; Shift-drag always pans.
      on(this.canvas, 'pointerdown', event => {
        const g = this.geometry;
        if (event.button !== 0 || !g) return;
        const scrub = scrubMode(g.mode);
        if (g.pannable && (event.shiftKey || !scrub || !this.nearSeam(event))) this.drag = { x: event.clientX, y: event.clientY, panX: this.state.panX, panY: this.state.panY };
        else if (!scrub) return;
        this.canvas.focus(); this.canvas.setPointerCapture(event.pointerId);
        if (this.drag) this.canvas.classList.add('panning');
        else this.scrub(event);
        event.preventDefault();
      });
      on(this.canvas, 'pointermove', event => {
        if (!this.canvas.hasPointerCapture(event.pointerId)) return this.hover(event);
        if (!this.drag) return this.scrub(event);
        this.state.panX = this.drag.panX + (event.clientX - this.drag.x) / this.geometry.scale;
        this.state.panY = this.drag.panY + (event.clientY - this.drag.y) / this.geometry.scale;
        this.paint();
      });
      const release = event => {
        this.drag = null; this.canvas.classList.remove('panning');
        if (this.canvas.hasPointerCapture(event.pointerId)) this.canvas.releasePointerCapture(event.pointerId);
      };
      on(this.canvas, 'pointerup', release); on(this.canvas, 'pointercancel', release);
      // ⌘- or Ctrl-scroll, and pinching, zoom at the pointer; plain scrolling still scrolls the page.
      on(this.canvas, 'wheel', event => {
        if ((!event.ctrlKey && !event.metaKey) || !this.geometry) return;
        event.preventDefault();
        const delta = Math.max(-50, Math.min(50, event.deltaMode ? event.deltaY * 16 : event.deltaY)), rect = this.canvas.getBoundingClientRect();
        this.zoomTo(this.geometry.scale * Math.exp(-delta * 0.006), { x: event.clientX - rect.left, y: event.clientY - rect.top });
      }, { passive: false });
      on(this.root, 'keydown', event => {
        // The report's n/s/f shortcuts must not activate while using these controls.
        event.stopPropagation();
        if (event.key === 'Escape' && this.dialog) { this.close(); event.preventDefault(); return; }
        const g = this.geometry, key = event.key;
        if (event.target !== this.canvas || !g) return;
        const scrub = scrubMode(g.mode), pdf = this.spec.kind === 'pdf';
        if (key === '+' || key === '=') this.step(1);
        else if (key === '-' || key === '_') this.step(-1);
        else if (key === '0') this.zoomTo('fit');
        else if (pdf && key === 'PageDown') this.page(this.state.page + 1);
        else if (pdf && key === 'PageUp') this.page(this.state.page - 1);
        else if (key.startsWith('Arrow') && g.pannable && (!scrub || event.altKey)) {
          const step = (event.shiftKey ? 100 : 25) / g.scale;
          if (key === 'ArrowLeft') this.state.panX += step;
          if (key === 'ArrowRight') this.state.panX -= step;
          if (key === 'ArrowUp') this.state.panY += step;
          if (key === 'ArrowDown') this.state.panY -= step;
          this.paint();
        }
        else if (scrub && (key === 'ArrowLeft' || key === 'ArrowUp')) this.fraction(this.state.fraction - 0.05);
        else if (scrub && (key === 'ArrowRight' || key === 'ArrowDown')) this.fraction(this.state.fraction + 0.05);
        else if (scrub && key === 'Home') this.fraction(0);
        else if (scrub && key === 'End') this.fraction(1);
        else if (scrub && key === ' ') this.fraction(0.5);
        else return;
        event.preventDefault();
      }, { signal: this.events.signal });
      on(window, 'resize', () => { if (this.dialog) this.paint(); });
      this.resize = new ResizeObserver(() => this.paintSoon()); this.resize.observe(this.root);
      this.load();
    }
    async load() {
      const generation = ++this.generation, active = () => !this.dead && generation === this.generation;
      // A page turn keeps the last page on screen, dimmed, until the next one is drawn.
      this.root.classList.toggle('ic-busy', !this.root.classList.contains('ic-pending'));
      this.status.textContent = 'Loading preview…';
      const images = {}, errors = {};
      await Promise.all(['old', 'new'].map(async side => {
        if (!this.spec[side]) return;
        try {
          if (this.spec.kind === 'image') images[side] = await loadImage(this.spec[side]);
          else {
            const rendered = await PreviewRenderer.render(this.spec.kind, this.spec[side], this.state.page, active);
            images[side] = rendered.missing ? rendered : { ...await loadImage(rendered.uri), ...rendered };
          }
        } catch (error) { errors[side] = error.message; }
      }));
      if (!active()) return;
      Object.assign(this, { images, errors, diff: undefined });
      this.root.classList.remove('ic-pending', 'ic-busy');
      this.root.style.minHeight = '';
      this.update();
      // Count the changed pixels when the browser is idle, so every mode can say how much changed.
      const count = () => { if (active() && this.started && this.comparable) { this.difference(); this.showStats(); } };
      if (this.comparable) window.requestIdleCallback ? requestIdleCallback(count, { timeout: 1000 }) : setTimeout(count, 50);
    }
    update() {
      const { old, new: current } = this.images, pdf = this.spec.kind === 'pdf';
      this.comparable = !!(old?.image && current?.image);
      const mode = this.comparable ? this.state.mode : 'single', present = old?.image ? 'old' : current?.image ? 'new' : null;
      this.root.dataset.layout = mode;
      this.root.classList.toggle('ic-failed', !present);
      for (const button of this.root.querySelectorAll('[data-mode]')) this.press(button, button.dataset.mode === this.state.mode);
      for (const button of this.root.querySelectorAll('[data-background]')) this.press(button, button.dataset.background === this.state.background);
      this.root.querySelector('.ic-modes').hidden = !this.comparable;
      const backgrounds = this.root.querySelector('.ic-backgrounds');
      if (backgrounds) backgrounds.hidden = mode === 'difference';
      const pages = Math.max(old?.pages || 1, current?.pages || 1), pager = this.root.querySelector('.ic-pages');
      this.pages = pages;
      pager.hidden = !pdf || pages < 2;
      pager.querySelector('.ic-page-count').textContent = `of ${pages}`;
      const input = pager.querySelector('input'); input.value = this.state.page; input.max = pages;
      for (const button of pager.querySelectorAll('[data-page-step]')) button.disabled = +button.dataset.pageStep < 0 ? this.state.page <= 1 : this.state.page >= pages;
      this.range.hidden = !scrubMode(mode);
      this.syncRange();
      this.captions.innerHTML = mode === 'single' ? `<span>${label(present)}</span><span class="ic-note">${esc(this.absence(present))}</span>`
        : mode === 'difference' ? '<span><i class="ic-swatch changed"></i>Changed pixels <span class="ic-note">over a faded After</span></span>'
        : mode === 'wipeVertical' ? '<span>Before (top)</span><span>After (bottom)</span>'
        : mode === 'sideBySide' ? '<span>Before</span><span></span><span>After</span>' : '<span>Before</span><span>After</span>';
      const size = image => image?.image ? `${Math.round(image.width)} × ${Math.round(image.height)}` : '';
      const before = size(old), after = size(current), unit = pdf ? 'pt' : 'px';
      this.root.querySelector('.ic-dimensions').innerHTML = before && after && before !== after
        ? `${before} → <span class="ic-changed">${after}</span> ${unit}` : before || after ? `${before || after} ${unit}` : '';
      this.root.querySelector('.ic-page-total').textContent = pdf && old?.pages && current?.pages && old.pages !== current.pages
        ? `${old.pages} → ${current.pages} pages` : '';
      this.canvas.setAttribute('aria-label', this.comparable ? `${modes.find(([value]) => value === mode)[1]} comparison` : `${this.spec.title} preview`);
      this.showIssues(present);
      this.showStats();
      this.paint();
    }
    press(button, on) { button.classList.toggle('on', on); button.setAttribute('aria-pressed', on); }
    choose(key, value) { this.state[key] = value; this.state.own[key] = true; this.update(); prefer(key, value); }
    // Why only one side is drawn.
    absence(present) {
      const missing = present === 'old' ? 'new' : 'old';
      if (this.images[missing]?.missing) return `Page ${this.state.page} is only in ${label(present)}`;
      if (this.errors[missing] || this.file.previewIssues?.[missing]) return `${label(missing)} has no preview`;
      if (this.file.st === 'A') return 'New file';
      if (this.file.st === 'D') return 'Deleted file';
      return missing === 'old' ? 'Added' : 'Removed';
    }
    showIssues(present) {
      const issues = Object.entries({ ...this.file.previewIssues, ...this.errors });
      this.status.replaceChildren(...issues.map(([side, error]) => {
        const item = document.createElement('div'), name = document.createElement('b');
        // Parser errors point at a column with a caret line, which needs a monospaced font.
        const text = document.createElement(/\n/.test(error) ? 'pre' : 'span');
        item.className = 'ic-issue'; name.textContent = `${side === 'old' ? 'Before' : side === 'new' ? 'After' : 'Preview'}:`; text.textContent = error;
        item.append(name, ' ', text);
        return item;
      }));
      if (!present && issues.length) {
        const heading = document.createElement('p'); heading.className = 'ic-empty-title';
        heading.textContent = `${this.spec.title} preview unavailable`;
        this.status.prepend(heading);
      }
    }
    showStats() {
      const stats = this.root.querySelector('.ic-stats');
      if (!stats) return;
      const diff = this.comparable && this.diff;
      stats.className = 'ic-stats';
      if (!diff) { stats.textContent = ''; return; }
      if (!diff.changed) {
        stats.classList.add('same');
        stats.textContent = !diff.exact ? 'No visible change' : this.paper || /^svg$/i.test(this.file.ext || '') ? 'Renders identically' : 'Identical pixels';
        return;
      }
      const share = diff.changed / diff.total * 100;
      const text = share < 0.1 ? 'Under 0.1% of pixels changed' : `${share < 10 ? share.toFixed(1) : Math.round(share)}% of pixels changed`;
      stats.innerHTML = this.state.mode === 'difference' ? esc(text) : `<button type="button" class="link ic-show-difference" title="Show the changed pixels">${esc(text)}</button>`;
    }
    syncRange() {
      this.range.value = Math.round(this.state.fraction * 100);
      this.range.title = this.state.mode === 'fade' ? 'Fade between Before and After' : 'Divider position';
    }
    step(direction) {
      const scale = this.geometry?.scale;
      if (!scale) return;
      this.zoomTo(direction > 0 ? zooms.find(zoom => zoom > scale * 1.001) ?? zooms.at(-1)
        : zooms.findLast(zoom => zoom < scale / 1.001) ?? Math.min(scale, zooms[0]));
    }
    zoomTo(value, anchor) {
      const g = this.geometry;
      if (value === 'fit') { this.state.zoom = 'fit'; this.state.panX = 0; this.state.panY = 0; }
      else {
        value = Math.max(0.05, Math.min(32, value));
        // Keep the point under the pointer where it is.
        if (anchor && g) {
          const offset = g.mode === 'sideBySide' && anchor.x > g.w + GAP / 2 ? g.w + GAP : 0, change = 1 / value - 1 / g.scale;
          this.state.panX += (anchor.x - offset - g.w / 2) * change;
          this.state.panY += (anchor.y - g.h / 2) * change;
        }
        this.state.zoom = String(value);
      }
      this.paint();
    }
    fraction(value) { this.state.fraction = clamp(value); this.syncRange(); this.paint(); }
    page(value) {
      const page = Math.max(1, Math.min(this.pages, Math.floor(value) || 1));
      if (page !== this.state.page) { this.state.page = page; this.load(); }
      else this.root.querySelector('.ic-pages input').value = page;
    }
    nearSeam(event) {
      const g = this.geometry;
      if (!g || !g.mode.startsWith('wipe')) return false;
      const rect = this.canvas.getBoundingClientRect();
      return g.mode === 'wipeVertical' ? Math.abs(event.clientY - rect.top - g.h * this.state.fraction) <= 14
        : Math.abs(event.clientX - rect.left - g.w * this.state.fraction) <= 14;
    }
    hover(event) {
      const g = this.geometry;
      if (!g) return;
      const seam = scrubMode(g.mode) && (!g.pannable || this.nearSeam(event));
      this.canvas.style.cursor = seam ? (g.mode === 'wipeVertical' ? 'ns-resize' : 'ew-resize') : g.pannable ? 'grab' : '';
    }
    scrub(event) {
      const g = this.geometry;
      if (!g || !scrubMode(g.mode)) return;
      const rect = this.canvas.getBoundingClientRect();
      this.fraction(g.mode === 'wipeVertical' ? (event.clientY - rect.top) / g.h : (event.clientX - rect.left) / g.w);
    }
    // One scale for both sides, so a change of size stays visible. Fit shrinks what is larger than the panel,
    // and enlarges what is tiny, by a whole factor for raster images to keep pixels sharp; expanded, as far as there is room.
    layout() {
      const { old, new: current } = this.images;
      const W = Math.max(old?.image ? old.width : 0, current?.image ? current.width : 0);
      const H = Math.max(old?.image ? old.height : 0, current?.image ? current.height : 0);
      if (!W || !H) return null;
      const mode = this.comparable ? this.state.mode : 'single', panes = mode === 'sideBySide' ? 2 : 1, gap = panes > 1 ? GAP : 0;
      const pane = (Math.max(60, this.view.clientWidth) - gap) / panes;
      const height = this.dialog
        ? Math.max(200, innerHeight * 0.94 - this.dialog.querySelector('.ic-dialog-head').offsetHeight - (this.root.offsetHeight - this.stage.offsetHeight) - 12)
        : Math.round(Math.max(240, Math.min(560, innerHeight * 0.6)));
      const room = Math.min(pane / W, height / H), enlarge = this.dialog ? room : MAGNIFY / Math.max(W, H);
      const fit = Math.min(room, Math.max(1, this.vector && this.dialog ? enlarge : Math.floor(enlarge)));
      const scale = this.state.zoom === 'fit' ? fit : +this.state.zoom;
      const w = Math.max(1, Math.min(W * scale, pane)), h = Math.max(1, Math.min(H * scale, height));
      return { W, H, mode, panes, w, h, scale, fit, total: w * panes + gap, pannable: W * scale > w + 0.5 || H * scale > h + 0.5 };
    }
    paintSoon() {
      if (this.frame) return;
      this.frame = requestAnimationFrame(() => {
        this.frame = 0;
        if (this.view?.clientWidth !== this.width) this.paint();
      });
    }
    paint() {
      try { this.draw(); } catch { this.status.textContent = 'Pixel comparison is unavailable for this image.'; }
    }
    draw() {
      if (this.dead || !this.canvas || this.root.classList.contains('ic-pending')) return;
      this.width = this.view.clientWidth;
      const g = this.geometry = this.layout();
      this.stage.hidden = !g;
      if (!g) return;
      const { w, h, total, scale } = g, { old, new: current } = this.images;
      // Size the captions, papers and slider to the canvas, so they line up with its pixels.
      for (const element of [this.stage, this.canvas]) { element.style.width = `${total}px`; element.style.height = `${h}px`; }
      this.captions.style.width = `${total}px`;
      this.captions.style.gridTemplateColumns = g.mode === 'sideBySide' ? `${w}px ${GAP}px ${w}px` : '';
      this.range.style.width = `${Math.max(total, 120) + THUMB}px`;
      const background = this.paper ? 'paper' : g.mode === 'difference' ? 'plain' : this.state.background;
      this.papers.forEach((paper, i) => {
        paper.hidden = i >= g.panes;
        Object.assign(paper.style, { left: `${i * (w + GAP)}px`, width: `${w}px` });
        paper.dataset.background = background;
      });
      const zoom = `${Math.round(scale * 100)}%`;
      this.zoomLevel.textContent = this.state.zoom === 'fit' ? 'Fit' : zoom;
      this.press(this.zoomLevel, this.state.zoom === 'fit');
      this.zoomLevel.title = this.state.zoom === 'fit' ? `Fitted at ${zoom}; click for actual size (0 fits again)` : 'Fit to the panel (0)';
      this.zoomLevel.setAttribute('aria-label', this.state.zoom === 'fit' ? `Zoom: fit, ${zoom}` : `Zoom: ${zoom}, fit`);
      this.root.querySelector('.ic-hint').textContent = g.pannable ? 'Drag to pan' : '';
      this.canvas.style.touchAction = scrubMode(g.mode) || g.pannable ? 'none' : '';
      const dpr = Math.min(devicePixelRatio || 1, 2), pixelWidth = Math.ceil(total * dpr), pixelHeight = Math.ceil(h * dpr);
      if (this.canvas.width !== pixelWidth || this.canvas.height !== pixelHeight) { this.canvas.width = pixelWidth; this.canvas.height = pixelHeight; }
      const ctx = this.canvas.getContext('2d'); ctx.setTransform(dpr, 0, 0, dpr, 0, 0); ctx.clearRect(0, 0, total, h);
      // From 200% on, raster pixels show as sharp squares.
      ctx.imageSmoothingEnabled = this.vector || scale < 2;
      const maxX = Math.max(0, (g.W * scale - w) / 2 / scale), maxY = Math.max(0, (g.H * scale - h) / 2 / scale);
      this.state.panX = Math.max(-maxX, Math.min(maxX, this.state.panX));
      this.state.panY = Math.max(-maxY, Math.min(maxY, this.state.panY));
      const place = (source, width, height, offset = 0) => {
        if (!source) return;
        const x = this.margin(g.W, width) - g.W / 2, y = this.margin(g.H, height) - g.H / 2;
        ctx.save(); ctx.beginPath(); ctx.rect(offset, 0, w, h); ctx.clip();
        ctx.drawImage(source, offset + w / 2 + (this.state.panX + x) * scale, h / 2 + (this.state.panY + y) * scale, width * scale, height * scale);
        ctx.restore();
      };
      const draw = (asset, offset) => place(asset?.image, asset?.width, asset?.height, offset);
      if (g.mode === 'difference') { const diff = this.difference(); place(diff.canvas, diff.W, diff.H); }
      else if (g.mode === 'sideBySide') { draw(old, 0); draw(current, w + GAP); }
      else if (g.mode === 'wipeHorizontal' || g.mode === 'wipeVertical') {
        const vertical = g.mode === 'wipeVertical', seam = (vertical ? h : w) * this.state.fraction;
        ctx.save(); ctx.beginPath(); ctx.rect(0, 0, vertical ? w : seam, vertical ? seam : h); ctx.clip(); draw(old, 0); ctx.restore();
        ctx.save(); ctx.beginPath(); ctx.rect(vertical ? 0 : seam, vertical ? seam : 0, vertical ? w : w - seam, vertical ? h - seam : h); ctx.clip(); draw(current, 0); ctx.restore();
        this.handle(ctx, g, seam);
      } else if (g.mode === 'fade') {
        // Each version by its share, added up: at either end nothing of the other is left where this one is clear or smaller.
        ctx.globalCompositeOperation = 'lighter';
        ctx.globalAlpha = 1 - this.state.fraction; draw(old, 0);
        ctx.globalAlpha = this.state.fraction; draw(current, 0);
        ctx.globalAlpha = 1; ctx.globalCompositeOperation = 'source-over';
      } else draw(old?.image ? old : current, 0);
    }
    // The divider and a knob on it to grab, in the accent colour.
    handle(ctx, g, seam) {
      const vertical = g.mode === 'wipeVertical', x = vertical ? g.w / 2 : seam, y = vertical ? seam : g.h / 2;
      const accent = getComputedStyle(this.root).getPropertyValue('--accent').trim() || '#0969da';
      ctx.save();
      ctx.beginPath();
      if (vertical) { ctx.moveTo(0, seam); ctx.lineTo(g.w, seam); } else { ctx.moveTo(seam, 0); ctx.lineTo(seam, g.h); }
      ctx.strokeStyle = accent; ctx.lineWidth = 2; ctx.stroke();
      ctx.beginPath(); ctx.arc(x, y, 11, 0, Math.PI * 2);
      ctx.shadowColor = 'rgba(0, 0, 0, 0.35)'; ctx.shadowBlur = 6; ctx.shadowOffsetY = 1;
      ctx.fillStyle = accent; ctx.fill();
      ctx.shadowColor = 'transparent'; ctx.strokeStyle = '#fff'; ctx.lineWidth = 1.5; ctx.stroke();
      ctx.translate(x, y); if (vertical) ctx.rotate(Math.PI / 2);
      ctx.fillStyle = '#fff';
      for (const s of [-1, 1]) { ctx.beginPath(); ctx.moveTo(s * 7, 0); ctx.lineTo(s * 2.5, -4); ctx.lineTo(s * 2.5, 4); ctx.closePath(); ctx.fill(); }
      ctx.restore();
    }
    // The space before a centred version. For an image made of pixels it is a whole number of them: half a pixel, where
    // the sizes differ by an odd number, would blend every pixel with the next and count all of them as changed.
    margin(room, size) {
      const space = (room - size) / 2;
      return this.vector ? space : Math.floor(space);
    }
    // Compared once per page at the sources' own resolution, so zooming and panning only redraw it.
    // Changed pixels are magenta; the rest is a faded, grey After for context.
    difference() {
      if (this.diff !== undefined) return this.diff;
      const { old, new: current } = this.images;
      if (!old?.image || !current?.image) return this.diff = null;
      const W = Math.max(old.width, current.width), H = Math.max(old.height, current.height);
      const density = this.paper ? Math.min(old.image.naturalWidth / old.width, current.image.naturalWidth / current.width) : /^svg$/i.test(this.file.ext || '') ? 2 : 1;
      const k = Math.min(density, Math.sqrt(4000000 / (W * H)), 4096 / Math.max(W, H));
      const width = Math.max(1, Math.round(W * k)), height = Math.max(1, Math.round(H * k));
      const [a, b] = [old, current].map(asset => {
        const layer = document.createElement('canvas'); layer.width = width; layer.height = height;
        const context = layer.getContext('2d', { willReadFrequently: true });
        if (this.paper) { context.fillStyle = '#fff'; context.fillRect(0, 0, width, height); }
        context.drawImage(asset.image, this.margin(W, asset.width) * k, this.margin(H, asset.height) * k, asset.width * k, asset.height * k);
        return context.getImageData(0, 0, width, height).data;
      });
      const output = new ImageData(width, height), o = output.data;
      let changed = 0;
      for (let i = 0; i < a.length; i += 4) {
        // Premultiplied, so a colour change under full transparency is no change.
        const alphaA = a[i + 3], alphaB = b[i + 3];
        let d = Math.abs(alphaA - alphaB) * 255;
        for (let c = 0; c < 3; c++) d = Math.max(d, Math.abs(a[i + c] * alphaA - b[i + c] * alphaB));
        if (d) {
          changed++;
          o[i] = 236; o[i + 1] = 0; o[i + 2] = 140; o[i + 3] = 150 + Math.round(105 * d / 65025);
        } else if (alphaB) {
          o[i] = o[i + 1] = o[i + 2] = 0.299 * b[i] + 0.587 * b[i + 1] + 0.114 * b[i + 2];
          o[i + 3] = alphaB * 0.3;
        }
      }
      const canvas = document.createElement('canvas'); canvas.width = width; canvas.height = height;
      canvas.getContext('2d').putImageData(output, 0, 0);
      this.diff = { canvas, W, H, changed, total: width * height, exact: k >= density };
      this.showStats();
      return this.diff;
    }
    expand() {
      if (this.dialog) return;
      this.placeholder = document.createElement('div'); this.placeholder.style.height = `${this.root.offsetHeight}px`;
      this.root.replaceWith(this.placeholder);
      const dialog = this.dialog = document.createElement('dialog');
      dialog.className = 'ic-dialog';
      dialog.setAttribute('aria-label', `${this.file.path} comparison`);
      dialog.innerHTML = `<div class="ic-dialog-head"><span class="ic-dialog-path"></span><button type="button" class="btn ic-icon ic-close" aria-label="Close expanded comparison" title="Close (Esc)">${CLOSE}</button></div>`;
      dialog.querySelector('.ic-dialog-path').textContent = this.titled ? `${this.file.path} · ${this.spec.title}` : this.file.path;
      dialog.append(this.root); document.body.append(dialog);
      dialog.querySelector('.ic-close').addEventListener('click', () => this.close());
      dialog.addEventListener('keydown', event => event.stopPropagation());
      dialog.addEventListener('cancel', event => { event.preventDefault(); this.close(); });
      // A click beside the dialog closes it. Selecting its text and letting go beside it is a click on the dialog too.
      let beside = false;
      dialog.addEventListener('pointerdown', event => { beside = event.target === dialog; });
      dialog.addEventListener('click', event => { if (beside && event.target === dialog) this.close(); });
      dialog.showModal(); this.canvas.focus(); this.paint();
    }
    close() {
      if (!this.dialog) return;
      this.placeholder.replaceWith(this.root); this.dialog.close(); this.dialog.remove(); this.dialog = null;
      this.root.querySelector('.ic-expand')?.focus(); this.paint();
    }
    suspend() {
      if (!this.started || this.dialog || this.dead) return;
      this.root.style.minHeight = `${this.root.offsetHeight}px`;
      this.generation++; this.resize?.disconnect(); this.events?.abort(); cancelAnimationFrame(this.frame); live.delete(this);
      Object.assign(this, { images: {}, errors: {}, diff: undefined, geometry: null, frame: 0, started: false });
      this.root.classList.remove('ic-pending', 'ic-busy', 'ic-failed');
      this.root.innerHTML = '<div class="ic-loading" role="status">Preview loads when visible.</div>';
    }
    dispose() { this.close(); this.suspend(); this.dead = true; }
  }
  return { html, mount, dispose, has: file => specs(file).length > 0 };
})();
