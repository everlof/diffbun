(async () => {
  'use strict';
  const {example, examples, analysis, firmware, repository} = JSON.parse(document.getElementById('demo-data').textContent);
  const api = window.lens;
  const chat = window.lensDemo;
  const $ = selector => document.querySelector(selector);
  const dialog = $('#demo-welcome');
  const log = $('#chat-log');
  const params = new URLSearchParams(location.search);
  const languages = [...new Set(examples.map(item => item.language))].sort();
  let language = languages.includes(params.get('lang')) ? params.get('lang') : '';
  let selected = example;
  const sourceURL = () => `https://github.com/${selected.repo}/pull/${selected.number}`;
  const marker = 'diffbun:welcome-dismissed';
  let method = 'agent', messageId = 1000;
  const icons = {
    bun: '<path class="old" d="M5 7C2 1 5 0 6 3l2 4"/><path class="new" d="M10 7c0-6 4-7 4-4 0 2-2 4-3 5"/><path d="M14 11c0 3-2 4-6 4s-6-2-6-4 3-4 6-4 6 1 6 4Z"/>',
    focus: '<circle cx="8" cy="8" r="6"/><circle cx="8" cy="8" r="2.5"/>',
    test: '<path d="m3 8 3 3 7-7M3 2h10v12H3Z"/>',
    image: '<path d="M2 2h12v12H2zM3 12l4-5 3 4 2-2 2 3"/><circle cx="11" cy="5" r="1"/>',
    fold: '<path d="M2 2h12M2 14h12M5 5l3 3 3-3M5 11l3-3 3 3"/>',
    audit: '<path d="M8 1.5 14 4v4c0 3-3 5.5-6 7-3-1.5-6-4-6-7V4Z"/><path d="m5 8 2 2 4-4"/>',
    bolt: '<path d="m9 1-7 8h5l-1 6 8-9H9Z"/>',
    code: '<path d="m5 4-4 4 4 4m6-8 4 4-4 4M9 2 7 14"/>',
    layers: '<path d="m8 1 7 4-7 4-7-4Zm-7 8 7 4 7-4M1 12l7 4 7-4"/>',
    arrow: '<path d="M3 8h10M9 4l4 4-4 4"/>',
    check: '<path d="m3 8.5 3 3 7-7"/>',
    visuals: '<rect x="1.5" y="2" width="13" height="12" rx="1.5"/><path d="M7 2v12m0-7h7.5"/>',
    map: '<rect x="5" y="1" width="6" height="4" rx="1"/><path d="M8 5v3H3v2m5-2h5v2"/><rect x="1" y="10" width="5" height="4" rx="1"/><rect x="10" y="10" width="5" height="4" rx="1"/>',
    timeline: '<path d="M2 3v10M5 4h7M5 8h9M5 12h5"/><circle cx="2" cy="4" r="1"/><circle cx="2" cy="12" r="1"/>',
    chip: '<rect x="3" y="3" width="10" height="10" rx="2"/><path d="M6 1v2m4-2v2M6 13v2m4-2v2M1 6h2m-2 4h2m10-4h2m-2 4h2M6 6h4v4H6z"/>',
    array: '<rect x="1" y="4" width="14" height="8" rx="2"/><path d="M6 4v8m4-8v8"/>',
    disk: '<rect x="1.5" y="2.5" width="13" height="11" rx="2"/><path d="M2 8h12M5 11h1m2 0h1"/>',
    database: '<ellipse cx="8" cy="4" rx="6" ry="2.5"/><path d="M2 4v8c0 3.3 12 3.3 12 0V4M2 8c0 3.3 12 3.3 12 0"/>',
  };
  const icon = key => `<svg viewBox="0 0 16 16" aria-hidden="true">${icons[key]}</svg>`;

  function rememberDismissal() { try { sessionStorage.setItem(marker, '1'); } catch {} }
  function showWelcome(start = false) {
    $('#demo-intro').hidden = start;
    $('#demo-get-started').hidden = !start;
    dialog.setAttribute('aria-labelledby', start ? 'demo-start-title' : 'demo-title');
    if (!dialog.open) dialog.showModal();
    $(start ? (method === 'extension' ? '#demo-copy' : '#demo-url') : '#demo-explore').focus({preventScroll: true});
  }
  function closeWelcome(tour = true) {
    const intro = !$('#demo-intro').hidden;
    rememberDismissal(); dialog.close();
    if (tour && intro && !window.demoTour.seen()) window.demoTour.start();
  }
  $('#demo-get-started h2').id = 'demo-start-title';
  $('#demo-close').addEventListener('click', () => closeWelcome());
  function demoURL(item, action) {
    const url = new URL(item.id + '.html', location.href);
    if (language) url.searchParams.set('lang', language);
    if (action) url.searchParams.set('demo', action);
    return url;
  }
  function updateAddress() {
    if (location.protocol === 'file:') return;
    const url = new URL(location.href);
    if (language) url.searchParams.set('lang', language);
    else url.searchParams.delete('lang');
    url.searchParams.delete('demo');
    history.replaceState(history.state, '', url);
  }
  function explore(action) {
    if (selected.id !== example.id) {
      rememberDismissal();
      location.assign(demoURL(selected, action));
      return;
    }
    closeWelcome(action === 'explore');
    if (action === 'chat') chat.open();
    if (action === 'tour') window.demoTour.start();
  }
  $('#demo-explore').addEventListener('click', () => explore('explore'));
  dialog.addEventListener('cancel', event => { event.preventDefault(); closeWelcome(); });
  dialog.addEventListener('keydown', event => event.stopPropagation());
  $('#demo-chat-start').addEventListener('click', () => explore('chat'));
  $('#demo-tour-start').addEventListener('click', () => explore('tour'));
  $('#demo-start').addEventListener('click', () => { renderPrompt(); showWelcome(true); });
  $('#demo-extension').addEventListener('click', () => { method = 'extension'; renderPrompt(); showWelcome(true); });
  $('#demo-back').addEventListener('click', () => showWelcome());

  const menu = document.createElement('button');
  menu.id = 'demo-menu'; menu.className = 'btn';
  menu.title = 'About diffbun, choose an example, or use your own PR';
  menu.innerHTML = `${icon('bun')}<span class="lbl">diffbun</span>`;
  menu.addEventListener('click', () => showWelcome());
  $('.top-actions').prepend(menu);
  const number = new Intl.NumberFormat('en');
  const shortcuts = {firmware: 'Compare builds', api: 'View API', graph: 'Change map'};
  function preview(item) {
    $('#demo-project').textContent = item.name + ' #' + item.number;
    $('#demo-added').textContent = '+' + number.format(item.added);
    $('#demo-removed').textContent = '−' + number.format(item.removed);
    $('#demo-question').textContent = item.question;
    $('#demo-location').textContent = item.location;
  }
  const rows = examples.map(item => {
    const row = document.createElement('div'); row.className = 'demo-example';
    row.setAttribute('role', 'listitem');
    const symbol = {vite: 'bolt', ch32fun: 'chip', redis: 'database', littlefs: 'disk', lvgl: 'array', tailwind: 'layers', security: 'audit', lucide: 'image'}[item.id] || 'code';
    row.innerHTML = `<span class="demo-example-icon" aria-hidden="true">${icon(symbol)}</span>
      <div class="demo-example-copy"><b>${api.esc(item.name)} <span class="demo-language">${api.esc(item.language)}</span></b>
        <span class="demo-example-detail">${api.esc(item.label)}</span>
        <span class="demo-example-description">${api.esc(item.description)}</span></div>
      <span class="demo-example-count">${item.files} files</span>`;
    const link = document.createElement('a');
    link.className = 'icon-btn demo-example-open';
    link.title = `Explore ${item.name} #${item.number} · ${item.language} · ${item.label}`;
    link.setAttribute('aria-label', link.title);
    link.innerHTML = icon('arrow');
    if (item.id === example.id) link.setAttribute('aria-current', 'page');
    row.addEventListener('mouseenter', () => preview(item));
    row.addEventListener('mouseleave', () => preview(selected));
    row.addEventListener('focusin', () => preview(item));
    row.addEventListener('focusout', () => preview(selected));
    link.addEventListener('click', event => {
      if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
      rememberDismissal();
      if (item.id === example.id) { event.preventDefault(); closeWelcome(); }
    });
    let shortcut;
    if (item.showcase) {
      shortcut = document.createElement('a');
      shortcut.className = 'btn demo-shortcut';
      shortcut.textContent = item.id === 'littlefs' ? 'View macros' : shortcuts[item.showcase];
      shortcut.setAttribute('aria-label', shortcut.textContent + ' · ' + item.name);
      row.querySelector('.demo-example-count').replaceWith(shortcut);
    }
    row.append(link); $('#demo-examples').append(row);
    return {item, row, link, shortcut};
  });
  function filterExamples() {
    const matches = examples.filter(item => !language || item.language === language);
    selected = matches.find(item => item.id === example.id) || matches[0];
    preview(selected);
    $('#demo-examples').classList.toggle('filtered', !!language);
    for (const button of $('#demo-languages').children) {
      const active = button.dataset.language === language;
      button.classList.toggle('inc', active);
      button.setAttribute('aria-pressed', String(active));
    }
    for (const {item, row, link, shortcut} of rows) {
      row.hidden = !matches.includes(item);
      row.classList.toggle('selected', item === selected);
      link.href = demoURL(item);
      if (shortcut) shortcut.href = demoURL(item, item.showcase);
    }
    $('#demo-results').textContent = `${matches.length} of ${examples.length} PRs`;
    const snippet = $('#demo-snippet');
    snippet.hidden = matches.length !== 1;
    if (!snippet.hidden) {
      snippet.innerHTML = `<div>${api.esc(selected.location)}</div>` + selected.snippet.map(([kind, old, line, code]) =>
        `<code data-kind="${kind}"><span>${line || old} ${[' ', '+', '−'][kind]}</span>${api.esc(code)}</code>`).join('');
    }
    $('#demo-explore span').textContent = 'Explore ' + selected.name;
    $('#demo-original').href = sourceURL();
    $('#demo-original').textContent = `${selected.name} #${selected.number} on GitHub`;
  }
  for (const value of ['', ...languages]) {
    const button = document.createElement('button');
    button.className = 'chip';
    button.dataset.language = value;
    button.textContent = value || 'All';
    button.setAttribute('aria-controls', 'demo-examples');
    button.addEventListener('click', () => {
      language = value;
      updateAddress();
      filterExamples();
    });
    $('#demo-languages').append(button);
  }
  filterExamples();

  // Until there's a pull request of the reader's own, the prompt and the commands open this example's, so both can be
  // copied and tried as they are.
  const typed = () => $('#demo-url').value.trim();
  const own = () => (/^https:\/\/github\.com\/[\w.-]+\/[\w.-]+\/pull\/[1-9]\d*/.exec(typed()) || [''])[0];
  const about = {
    agent: 'Paste this to Claude Code, Codex or another agent on your computer.',
    cli: 'It opens in your browser, with a chat that your agent can join.',
    extension: 'Pull requests you click on GitHub open in diffbun, private ones too. The extension needs a small server on your own computer. This installs it and starts it at login.',
  };
  function prompt() {
    const ref = own() || sourceURL();
    const clone = `git clone --depth 1 ${repository} ~/.diffbun`;
    return method === 'extension' ? `${clone}\n~/.diffbun/install-extension-companion.sh`
      : method === 'cli' ? `${clone}\n~/.diffbun/install.sh\n~/.local/bin/review-lens ${ref}`
      : `Install diffbun from ${repository} unless it’s already here. Its AGENTS.md says how. Then open ${ref} with it, show me the changes that matter most, and stay in its chat to answer my questions.`;
  }
  function renderPrompt() {
    const extension = method === 'extension';
    $('#demo-prompt').textContent = prompt();
    $('#demo-method-about').textContent = about[method];
    $('#demo-own').hidden = extension;
    $('#demo-steps').hidden = !extension;
    $('#demo-copy-status').textContent = !extension && typed() && !own() ? 'That isn’t a pull request on GitHub.' : '';
    $('#demo-copy').textContent = method === 'agent' ? 'Copy prompt' : 'Copy commands';
    for (const button of $('#demo-method').children) {
      const active = button.dataset.method === method;
      button.classList.toggle('on', active);
      button.setAttribute('aria-pressed', String(active));
    }
  }
  $('#demo-method').addEventListener('click', event => {
    const button = event.target.closest('[data-method]');
    if (button) { method = button.dataset.method; renderPrompt(); }
  });
  $('#demo-url').addEventListener('input', renderPrompt);
  $('#demo-copy').addEventListener('click', async () => {
    try { await navigator.clipboard.writeText(prompt()); $('#demo-copy-status').textContent = 'Copied'; }
    catch {
      const range = document.createRange(); range.selectNodeContents($('#demo-prompt'));
      const selection = getSelection(); selection.removeAllRanges(); selection.addRange(range);
      $('#demo-copy-status').textContent = 'Selected. Copy with your keyboard.';
    }
  });
  renderPrompt();

  // Use the report's native saved chat, messages, links, lens cards and command log.
  // There is no live agent or message endpoint in this static site.
  $('#chat').classList.remove('saved');
  $('#chat-connect').hidden = true;
  $('#chat-form').hidden = true;
  $('#chat-to').hidden = true;
  log.hidden = false;
  $('#chat-status').textContent = 'Scripted demo';
  $('#chat-btn').title = 'Try the example AI conversations (c)';
  const intro = document.createElement('div'); intro.className = 'demo-chat-intro';
  intro.innerHTML = '<p>Prepared conversations, real actions. Try a suggestion below. Nothing is sent to an AI service.</p>';
  log.before(intro);

  const core = api.findFile(example.core);
  const coreLines = core.hunks.flatMap(h => h.lines).filter(line => line.t !== 2 && line.n >= example.firstLine && line.n <= example.lastLine);
  if (!coreLines.length) throw new Error('The pinned demo lines are missing');
  const coreSpec = {name: 'The core change', from: 'agent', only: false,
    lines: coreLines.map((line, i) => ({path: core.path, line: line.n, side: 'new',
      ...(i === coreLines.length - 1 ? {note: example.note} : {})}))};
  const say = (from, text) => chat.message({id: ++messageId, from, text});
  say('you', 'Where should I start with this PR?');
  say('agent', `${example.summary}\n\nSee \`${example.core}:${coreLines[0].n}\` in the diff.`);
  chat.card({id: 101, name: coreSpec.name, from: 'agent', lens: coreSpec, lines: coreLines.length, files: 1});
  const suggestions = document.createElement('div'); suggestions.className = 'demo-suggestions';
  // The requests are one box of rows, like the welcome's list of PRs. Each says what it sends in its title, and a
  // request already asked keeps its row and trades its arrow for a check.
  suggestions.innerHTML = '<h3 class="demo-suggestion-title" id="demo-suggestion-title">Try asking</h3>' +
    '<div class="demo-prompts" role="group" aria-labelledby="demo-suggestion-title"></div>' +
    '<div class="demo-own"><span>Your own PR?</span></div>';
  const prompts = suggestions.querySelector('.demo-prompts');
  const reset = [{do: 'clearLens'}, {do: 'filter', clear: true}, {do: 'set', overview: false, hideViewed: false, onlyFocus: false, fold: false}];
  // The static demo has one pinned comparison. Reuse the report's firmware
  // drawer, symbol bars and inline evidence without starting a live session.
  function prepareFirmware() {
    const {Base: before, Head: after, Symbols: symbols} = firmware;
    const drawer = $('#firmware-dialog'), body = $('#firmware-body');
    const trigger = $('#firmware-btn');
    const bytes = n => number.format(n) + ' B';
    const delta = n => (n > 0 ? '+' : '') + bytes(n);
    const metric = (key, label) => `<div class="fw-box"><strong>${label}</strong>
      <b>${delta(after[key] - before[key])}</b><span>${bytes(before[key])} → ${bytes(after[key])}</span></div>`;
    const scale = Math.max(...symbols.map(s => Math.abs(s.Change)));
    const bar = (s, i) => `<div class="fw-contribution">
      <button class="fw-symbol" data-symbol="${i}" title="Open ${api.esc(s.Path)}:${s.Line}">
        <code>${api.esc(s.Name)}</code>
        <span class="fw-track"><i class="${s.Change < 0 ? 'shrink' : ''}" style="width:${100 * Math.abs(s.Change) / scale}%"></i></span>
        <strong>${delta(s.Change)}</strong>
      </button>
      <p class="fw-muted">${s.Section === 'bss' ? 'Static RAM' : 'Code'} · ${s.Before == null ? 'New' : bytes(s.Before)} → ${bytes(s.After)}
        · ${api.esc(s.Path.split('/').pop())}:${s.Line}</p></div>`;
    const identity = (title, b) => `<div class="fw-box"><strong>${title}</strong>
      <a href="https://github.com/${example.repo}/commit/${b.Commit}" target="_blank" rel="noopener">${b.Commit.slice(0, 12)}</a>
      <p class="fw-muted">ELF SHA-256 · <code>${b.Digest}</code></p></div>`;
    $('#firmware-title').textContent = 'C & firmware · ch32fun #289';
    body.innerHTML = `<p class="demo-build-target">CH32V003 · I²C slave · RISC-V GCC 15.2.0 · -Os</p>
      <div class="demo-build-metrics">${metric('Flash', 'Flash')}${metric('RAM', 'Static RAM')}${metric('HandlerFrame', 'Interrupt stack frame')}</div>
      <p class="fw-muted">Two local cross-builds of the same example. The stack figure covers the interrupt handler’s own frame. Calls and nested interrupts can use more.</p>
      <h3>What changed in the driver?</h3>
      <p class="fw-muted">Select a symbol to open its definition. Alignment and other sections can affect the final image size.</p>
      ${symbols.map(bar).join('')}
      <details><summary>Build revisions and evidence</summary>
      <p>Both builds use the project’s linker script and the same compiler flags, with link-time optimization off. Flash and static RAM come from the linker, symbol sizes from the ELF files and the frame estimate from GCC’s -fstack-usage output.</p>
      <p>These are saved measurements. No hardware tests or runtime coverage were collected. The C parser has partial coverage of the driver header.</p>
      ${identity('Before', before)}${identity('After', after)}</details>`;
    trigger.hidden = false;
    trigger.title = 'Compare two saved CH32V003 builds';
    $('#firmware-count').textContent = '2 builds';
    trigger.onclick = () => drawer.showModal();
    $('#firmware-close').onclick = () => drawer.close();
    body.addEventListener('click', async event => {
      const button = event.target.closest('[data-symbol]');
      if (!button) return;
      const symbol = symbols[button.dataset.symbol];
      drawer.close();
      await api.run({do: 'set', chat: false});
      await api.run({do: 'goto', path: symbol.Path, line: symbol.Line});
    });
    chat.setFirmwareEvidence({Symbols: symbols.filter(s => s.Section === 'code').map(s => ({...s, Bytes: s.After}))},
      'CH32V003 · ' + after.Commit.slice(0, 10));
  }
  if (firmware) prepareFirmware();
  function showVisual(view, path = '') {
    $('#visual-btn').click();
    const tab = $(`#visual-views [data-view="${view}"]`);
    if (!tab) throw new Error(`The pinned example has no ${view} visualization`);
    tab.click();
    if (path) {
      $('#map-search').value = path;
      $('#map-search').dispatchEvent(new Event('input', {bubbles: true}));
    }
  }
  const scenarios = [
    ...(firmware ? [{key: 'firmware', label: 'Compare firmware builds', question: 'Where did the extra flash and RAM go?',
      answer: 'The interrupt handler grew by 198 bytes. The full 32-byte increase in static RAM is in i2c_slave_state. Select a symbol to jump to the line that defines it.',
      commands: [...reset], after: () => $('#firmware-btn').click()}] : []),
    ...(example.apiAnswer ? [
      {key: 'api', label: 'Show the C API', question: 'What changed in the C API?',
        answer: example.apiAnswer, commands: [...reset], after: () => showVisual('api')},
      {key: 'map', label: 'Map the file relationships', question: 'How do these files fit together?',
        answer: example.mapAnswer, commands: [...reset], after: () => showVisual('graph')},
    ] : []),
    ...(example.visuals ? [
      {key: 'visuals', label: 'Show the change visually', question: 'Can you give me a visual overview of this refactor?',
        answer: 'The folder view shows where the edited lines are concentrated. Switch to Moves to compare code relocations, File strips to find changes within a file, or API surface to inspect likely public declaration changes. Every view is built from this real PR, and its file links lead back to the diff.',
        commands: [...reset], after: () => showVisual('folders')},
      {key: 'map', label: 'Map the file relationships', question: 'Show me how the changed files relate to each other.',
        answer: 'The change map follows possible references in the captured source. I narrowed it to the server files; clear the map’s path filter to see the whole PR. Green is new, dashed red is removed, and grey is existing. Hover or focus a file to trace its connections; click it to open the diff. Aliases and missing context can leave gaps.',
        commands: [...reset], after: () => showVisual('graph', example.mapPath)},
    ] : []),
    ...(example.historyCommits ? [{key: 'timeline', label: 'Walk through the commit timeline', question: 'How did this change develop across commits?',
      answer: `This PR has ${example.historyCommits} commits. The timeline shows them oldest first, with files touched and added lines still present in the final diff. Select a commit to explore its files, then jump back to their image comparisons.`,
      commands: [...reset], after: () => showVisual('timeline')}] : []),
    {key: 'focus', label: example.focusLabel || 'Explain and highlight the core change', question: example.question,
      answer: example.explanation,
      commands: [...reset, {do: 'lens', ...coreSpec, card: 102}, {do: 'goto', path: example.core, line: coreLines[0].n}]},
    ...(example.test ? [{key: 'test', label: 'Show me the test changes', question: 'Show me the test changes.', answer: `${example.testExplanation}\n\n\`${example.test}\``,
      commands: [...reset, {do: 'filter', files: [example.test]}, {do: 'goto', path: example.test, line: example.testLine}]}] : []),
    ...(example.asset ? [{key: 'image', label: example.imageDiff ? 'Compare the images before and after' : 'Show the architecture diagram', question: example.imageDiff ? 'Show me what changed in the image.' : 'Can you show me the architecture diagram?',
      answer: example.imageDiff ? `Here are both real versions of \`${example.asset}\`. Try Wipe to drag between them, Fade to overlay them, or Difference to see the changed pixels. The SVG source is available too.` : `The PR includes a real SVG diagram at \`${example.asset}\`. I've opened its rendered preview; the source diff and image controls are available on the file card.`,
      commands: [...reset, {do: 'filter', files: [example.asset]}, {do: 'goto', path: example.asset}]}] : []),
    ...(analysis ? [{key: 'audit', label: 'Review the permission changes', question: 'What changed in the workflow permissions?',
      answer: 'The agent jobs request read access; separate follow-up jobs request the write access needed to apply labels and post results. Open the saved local analysis to inspect the declared token scopes and jump to their lines. These checks describe the workflow declarations; repository and event settings can affect the final token.',
      commands: [...reset], after: () => $('#permissions-btn').click()}] : []),
    {key: 'fold', label: 'Hide the noise and focus the diff', question: 'Hide the tests and imports, and fold the quiet lines.',
      answer: 'I hid test and generated files, and folded imports and quiet lines. Use Undo below to restore your previous view.',
      commands: [...reset, {do: 'filter', exc: {kind: ['test', 'gen']}}, {do: 'set', hideImports: true, fold: true}]},
  ];
  let running = false;
  for (const scenario of scenarios) {
    const button = document.createElement('button'); button.className = 'demo-prompt'; button.type = 'button';
    button.dataset.demoScenario = scenario.key;
    button.title = scenario.question;
    button.innerHTML = `<span class="demo-prompt-icon">${icon(({api: 'code', firmware: 'chip'})[scenario.key] || scenario.key)}</span>` +
      `<span class="demo-prompt-label">${api.esc(scenario.label)}</span><span class="demo-prompt-go">${icon('arrow')}</span>`;
    button.addEventListener('click', async () => {
      if (running) return;
      running = true;
      try {
        say('you', scenario.question); say('agent', scenario.answer);
        await chat.act(scenario.commands);
        scenario.after?.();
        log.scrollTop = log.scrollHeight;
        if (!('asked' in button.dataset)) {
          button.dataset.asked = '';
          button.querySelector('.demo-prompt-go').innerHTML = icon('check');
        }
      } finally { running = false; }
    });
    prompts.append(button);
  }
  const bring = document.createElement('button'); bring.className = 'link demo-own-pr';
  bring.innerHTML = `Try this with your agent${icon('arrow')}`;
  bring.addEventListener('click', () => {
    if (selected.id !== example.id) {
      language = '';
      updateAddress();
      filterExamples();
    }
    renderPrompt();
    showWelcome(true);
  });
  suggestions.querySelector('.demo-own').append(bring);
  $('#chat').append(suggestions);
  // Reopening a demo starts with the complete PR, matching the initial conversation.
  // The C examples start on new declarations. Keep them on the left where
  // they remain visible when the demo chat covers the right of the page.
  const view = example.language === 'C' || innerWidth < 760 ? 'unified' : 'split';
  for (const command of [
    {do: 'clearLens'}, {do: 'filter', clear: true}, {do: 'search', query: ''},
    {do: 'set', overview: false, chat: false, onlyFocus: false, hideViewed: false, fold: false, hideImports: false, view},
    {do: 'goto', path: example.start || example.core, ...(example.imageDiff ? {} : {line: example.startLine || coreLines[0].n})},
  ]) {
    const result = await api.run(command);
    if (!result.ok) throw new Error(result.error);
  }
  api.S.filtersOpen = false;
  $('#facets-box').open = false;
  $('#side-scroll').scrollTop = 0;
  if (analysis) {
    chat.analysis(analysis);
    const note = document.createElement('p'); note.className = 'demo-analysis-note';
    note.textContent = 'Saved local analysis of this public PR. Checks declared permissions, not live access.';
    $('#analysis-dialog .drawer-head').after(note);
  }
  let dismissed = false; try { dismissed = sessionStorage.getItem(marker) === '1'; } catch {}
  const action = params.get('demo');
  if (action && action === example.showcase) {
    rememberDismissal();
    if (firmware) $('#firmware-btn').click();
    else showVisual(action);
  } else if (['chat', 'tour', 'explore'].includes(action)) {
    updateAddress();
    explore(action);
  } else if (!dismissed) showWelcome();
  else if (!window.demoTour.seen()) window.demoTour.start();
})();
