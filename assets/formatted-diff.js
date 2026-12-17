// Format-specific summaries supplement the source diff and use text-only values.
const FormattedDiff = (() => {
  const esc = value => String(value ?? '').replace(/[&<>"']/g, c => ({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]));
  // Rebuild an allowlisted DOM in a detached fragment. No source attributes,
  // embedded resources, styles, IDs, handlers or executable HTML survive.
  function safeMarkdown(html) {
    const template = document.createElement('template'); template.innerHTML = html;
    const allowed = new Set('P BR HR H1 H2 H3 H4 H5 H6 BLOCKQUOTE PRE CODE EM STRONG DEL UL OL LI TABLE THEAD TBODY TR TH TD A INPUT'.split(' '));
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
      if (node.tagName === 'INPUT') { el.type='checkbox';el.disabled=true;el.checked=node.hasAttribute('checked'); }
      for (const child of node.childNodes) el.append(copy(child, depth + 1));
      return el;
    }
    const result = document.createDocumentFragment();
    for (const node of template.content.childNodes) result.append(copy(node, 0));
    if (nodes > 30000) { const note=document.createElement('p');note.textContent='Rendered preview truncated; the complete source diff is below.';result.append(note); }
    return result;
  }
  function html(file) {
    const p = file.formatted;
    if (!p) return '';
    let content;
    if (p.note) content = `<p class="format-note">${esc(p.note)}</p>`;
    else if (p.kind === 'markdown') content = '<div class="format-markdown-pair"><div><b>Before</b><div class="markdown-body" data-markdown="old" role="region" aria-label="Before Markdown">Loading…</div></div><div><b>After</b><div class="markdown-body" data-markdown="new" role="region" aria-label="After Markdown">Loading…</div></div></div>';
    else {
      const rows = p.rows || [];
      content = p.kind === 'lock' ? '<p class="format-note">Package versions; integrity, source and resolution changes remain in the source diff.</p>' : '<p class="format-note">JSON Pointer paths. Object key order and formatting are ignored; array order is preserved.</p>';
      content += rows.length ? `<div class="format-table-wrap"><table class="format-table"><thead><tr><th>${p.kind === 'lock' ? 'Package' : 'Path'}</th><th>Before</th><th>After</th></tr></thead><tbody>${rows.map(row => `<tr><th scope="row">${esc(row.path)}</th><td class="format-old">${row.before == null ? '<em>Absent</em>' : `<code>${esc(row.before)}</code>`}</td><td class="format-new">${row.after == null ? '<em>Absent</em>' : `<code>${esc(row.after)}</code>`}</td></tr>`).join('')}</tbody></table></div>` : `<p>No ${p.kind === 'lock' ? 'package version' : 'JSON value'} changes.</p>`;
      if (p.truncated) content += '<p class="format-note">Showing the first 1,000 changes. The complete source diff is below.</p>';
    }
    return `<details class="formatted-diff" open><summary>${esc(p.title)}</summary>${content}</details>`;
  }
  function mount(container, file) {
    const p = file.formatted;
    if (p?.kind !== 'markdown' || p.note) return;
    const roots = [...container.querySelectorAll('[data-markdown]')];
    try {
      const {marked} = window;
      if (!marked) throw new Error('Markdown renderer is unavailable. Regenerate this report.');
      for (const root of roots) {
        if (!root.isConnected) continue;
        const source = p[root.dataset.markdown];
        if (source == null) { root.textContent = 'No file'; continue; }
        root.replaceChildren(safeMarkdown(marked.parse(source, {gfm:true, async:false})));
      }
    } catch (error) { for (const root of roots) if (root.isConnected) root.textContent = `Preview unavailable: ${error.message}`; }
  }
  return {html, mount};
})();
