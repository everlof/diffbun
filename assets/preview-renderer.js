// Offline conversion of documents/diagrams to pixels. Source never executes in
// the report's origin; each renderer lives in a network-denied, opaque iframe.
const PreviewRenderer = (() => {
  const runtimes = new Map(), frames = new Map();
  let serial = 0;
  async function runtime(name) {
    if (!runtimes.has(name)) runtimes.set(name, (async () => {
      const element = document.getElementById(`preview-runtime-${name}`);
      if (!element) throw new Error('Renderer is not included in this report. Regenerate it with the current version.');
      const bytes = Uint8Array.from(atob(element.textContent.trim()), c => c.charCodeAt(0));
      return new Response(new Blob([bytes]).stream().pipeThrough(new DecompressionStream('gzip'))).text();
    })());
    return runtimes.get(name);
  }

  // This function is serialized into the isolated frame, including only our
  // bootstrap. Diagram and PDF input arrives later as structured message data.
  function rendererFrame() {
    let kind, engine, queue = Promise.resolve();
    const docs = new Map();
    const decode = value => Uint8Array.from(atob(value), c => c.charCodeAt(0));
    const scriptURL = source => URL.createObjectURL(new Blob([source], { type: 'text/javascript' }));
    function install(source) {
      const script = document.createElement('script');
      script.textContent = source;
      document.head.append(script);
    }
    function dotWorker() {
      const instance = Viz.instance();
      onmessage = async event => {
        try { postMessage({ svg: (await instance).renderString(event.data, { format: 'svg', engine: 'dot' }) }); }
        catch (error) { postMessage({ error: String(error.message || error) }); }
      };
    }
    async function init(message) {
      kind = message.kind;
      if (kind === 'pdf') {
        const url = scriptURL(message.runtime);
        engine = await import(url);
        URL.revokeObjectURL(url);
        const workerURL = scriptURL(message.worker);
        globalThis.pdfjsWorker = await import(workerURL);
        URL.revokeObjectURL(workerURL);
      } else if (kind === 'dot') {
        const url = scriptURL(message.runtime + `\n(${dotWorker.toString()})();`);
        const worker = new Worker(url);
        URL.revokeObjectURL(url);
        engine = { renderString: source => new Promise((resolve, reject) => {
          worker.onmessage = event => event.data.error ? reject(new Error(event.data.error)) : resolve(event.data.svg);
          worker.onerror = () => reject(new Error('DOT renderer failed.'));
          worker.postMessage(source);
        }) };
      } else {
        install(message.runtime);
        {
          engine = mermaid;
          engine.initialize({
            startOnLoad: false, securityLevel: 'strict', suppressErrorRendering: true,
            maxTextSize: 100000, maxEdges: 500, htmlLabels: false,
            theme: 'default', fontFamily: 'Arial, sans-serif', deterministicIds: true,
            deterministicIDSeed: 'review-lens', flowchart: { htmlLabels: false, useMaxWidth: false },
            // Without HTML labels, a journey's section names are text in the colour of the band under them.
            themeCSS: 'text.journey-section { fill: #333; }',
            secure: ['secure', 'securityLevel', 'startOnLoad', 'maxTextSize', 'maxEdges',
              'suppressErrorRendering', 'dompurifyConfig', 'htmlLabels', 'flowchart',
              'theme', 'themeVariables', 'themeCSS', 'fontFamily'],
          });
        }
      }
    }
    async function svgPixels(svg) {
      const xml = new DOMParser().parseFromString(svg, 'image/svg+xml');
      const root = xml.documentElement;
      if (root.localName !== 'svg') throw new Error('The diagram could not be rendered.');
      for (const element of root.querySelectorAll('script, foreignObject')) element.remove();
      for (const element of [root, ...root.querySelectorAll('*')]) {
        for (const attribute of [...element.attributes]) {
          if (/^on/i.test(attribute.name) || (/href$/i.test(attribute.name) && !attribute.value.startsWith('#'))) {
            element.removeAttribute(attribute.name);
          }
        }
      }
      const box = root.getAttribute('viewBox')?.trim().split(/[ ,]+/).map(Number);
      const width = box?.[2] || parseFloat(root.getAttribute('width'));
      const height = box?.[3] || parseFloat(root.getAttribute('height'));
      if (!(width > 0 && height > 0 && Number.isFinite(width + height))) throw new Error('Invalid diagram dimensions.');
      root.setAttribute('width', width); root.setAttribute('height', height);
      root.style.maxWidth = 'none';
      const image = new Image();
      image.src = 'data:image/svg+xml;base64,' + btoa(unescape(encodeURIComponent(new XMLSerializer().serializeToString(root))));
      await image.decode();
      const scale = Math.min(4, 2048 / Math.max(width, height), Math.sqrt(4000000 / (width * height)));
      const canvas = document.createElement('canvas');
      canvas.width = Math.max(1, Math.ceil(width * scale)); canvas.height = Math.max(1, Math.ceil(height * scale));
      const context = canvas.getContext('2d');
      context.fillStyle = '#fff'; context.fillRect(0, 0, canvas.width, canvas.height);
      context.drawImage(image, 0, 0, canvas.width, canvas.height);
      return { uri: canvas.toDataURL(), width, height };
    }
    async function pdfPixels(source, number) {
      if (!/^data:application\/pdf;base64,/.test(source)) throw new Error('Invalid PDF data.');
      let doc = docs.get(source);
      if (!doc) {
        doc = await engine.getDocument({ data: decode(source.split(',')[1]), isEvalSupported: false,
          disableWorkerRendering: true, useSystemFonts: true, stopAtErrors: true }).promise;
        docs.set(source, doc);
        if (docs.size > 4) {
          const first = docs.keys().next().value;
          await docs.get(first).destroy(); docs.delete(first);
        }
      }
      if (number > doc.numPages) return { pages: doc.numPages, missing: true };
      const page = await doc.getPage(number), size = page.getViewport({ scale: 1 });
      const scale = Math.min(8, 2048 / Math.max(size.width, size.height), Math.sqrt(4000000 / (size.width * size.height)));
      const viewport = page.getViewport({ scale }), canvas = document.createElement('canvas');
      canvas.width = Math.ceil(viewport.width); canvas.height = Math.ceil(viewport.height);
      await page.render({ canvasContext: canvas.getContext('2d'), viewport, intent: 'print' }).promise;
      page.cleanup();
      return { uri: canvas.toDataURL(), width: size.width, height: size.height, pages: doc.numPages };
    }
    async function render(message) {
      if (kind === 'pdf') return pdfPixels(message.source, message.page || 1);
      if (message.source.length > 100000) throw new Error('Diagram exceeds the preview size limit.');
      let svg;
      if (kind === 'dot') svg = await engine.renderString(message.source);
      else svg = (await engine.render('lens-diagram', message.source)).svg;
      const result = await svgPixels(svg);
      document.body.replaceChildren();
      return result;
    }
    addEventListener('message', event => {
      if (event.source !== parent || !event.data?.lensPreview) return;
      const message = event.data;
      queue = queue.catch(() => {}).then(async () => {
        try {
          const result = message.init ? await init(message) : await render(message);
          parent.postMessage({ lensPreview: true, id: message.id, result }, '*');
        } catch (error) {
          document.body.replaceChildren();
          parent.postMessage({ lensPreview: true, id: message.id, error: String(error.message || error).slice(0, 350) }, '*');
        }
      });
    });
    parent.postMessage({ lensPreviewReady: true }, '*');
  }
  async function frame(kind) {
    if (frames.has(kind)) return frames.get(kind);
    const promise = (async () => {
      const source = await runtime(kind), worker = kind === 'pdf' ? await runtime('pdf-worker') : null;
      const element = document.createElement('iframe');
      element.className = 'preview-render-sandbox'; element.setAttribute('sandbox', 'allow-scripts');
      element.setAttribute('aria-hidden', 'true'); element.tabIndex = -1;
      const pending = new Map();
      let readyResolve, readyTimer, disposed = false;
      const ready = new Promise((resolve, reject) => {
        readyResolve = resolve;
        readyTimer = setTimeout(() => { dispose(); reject(new Error('Preview renderer did not start.')); }, 20000);
      });
      const listener = event => {
        if (event.source !== element.contentWindow) return;
        if (event.data?.lensPreviewReady) { clearTimeout(readyTimer); readyResolve(); }
        if (!event.data?.lensPreview) return;
        const request = pending.get(event.data.id);
        if (!request) return;
        clearTimeout(request.timer); pending.delete(event.data.id);
        if (event.data.error) request.reject(new Error(event.data.error));
        else request.resolve(event.data.result);
      };
      addEventListener('message', listener);
      function dispose() {
        disposed = true; clearTimeout(readyTimer);
        element.remove(); removeEventListener('message', listener); frames.delete(kind);
        for (const request of pending.values()) { clearTimeout(request.timer); request.reject(new Error('Preview rendering timed out.')); }
        pending.clear();
      }
      function send(message) {
        if (disposed) return Promise.reject(new Error('Preview rendering timed out.'));
        return new Promise((resolve, reject) => {
          const id = ++serial, timer = setTimeout(dispose, 20000);
          pending.set(id, { resolve, reject, timer });
          element.contentWindow.postMessage({ lensPreview: true, id, ...message }, '*');
        });
      }
      element.srcdoc = `<!doctype html><meta http-equiv="Content-Security-Policy" content="default-src 'none'; script-src 'unsafe-inline' 'wasm-unsafe-eval' blob: data:; style-src 'unsafe-inline'; img-src data: blob:; font-src data: blob:; worker-src blob:; connect-src 'none'; base-uri 'none'; form-action 'none'"><body><script>(${rendererFrame.toString()})();<\/script>`;
      document.body.append(element);
      try {
        await ready;
        await send({ init: true, kind, runtime: source, worker });
      } catch (error) { dispose(); throw error; }
      let queue = Promise.resolve();
      return (source, page, active) => {
        const task = queue.catch(() => {}).then(() => {
          if (!active()) throw new Error('Preview no longer visible.');
          return send({ source, page });
        });
        queue = task;
        return task;
      };
    })();
    frames.set(kind, promise);
    promise.catch(() => frames.delete(kind));
    return promise;
  }
  return { async render(kind, source, page, active) { return (await frame(kind))(source, page, active); } };
})();
