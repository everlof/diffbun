(() => {
  'use strict';
  const $ = selector => document.querySelector(selector);
  const {example} = JSON.parse($('#demo-data').textContent);
  const dialog = $('#demo-tour'), card = $('#demo-tour-card'), spotlight = $('#demo-tour-spotlight');
  const marker = 'diffbun:tour-seen';
  let step = 0, priorChat = false, priorSide = false, priorFilters = false, priorSideScroll = 0, focusBefore, frame;
  const steps = [
    {target: '#side', title: 'Find your way through the PR', text: 'Every changed file is here. Search by path, browse the folders, or click a file to jump to it.'},
    {target: '#facets-box', title: 'Filter out the noise', text: 'Choose a file type, kind, or module. Click a chip to include it; Shift-click to exclude it. Clear resets your filters.'},
    {target: '#main', title: example.question, text: example.description},
    {target: '#toolbar', title: 'Make the diff easier to read', text: 'Switch between split and unified views, wrap long lines, or fold quiet lines. Display has more ways to hide noise.'},
    ...(example.showcase === 'firmware' ? [{target: '#firmware-btn', title: 'How much memory changed?',
      text: 'Open C & firmware for two builds of the same I²C example. Compare flash, static RAM and the interrupt handler’s stack frame. Select a symbol to jump to the driver.'}] : []),
    {target: '#map-tools', title: 'See the shape of the change', text: example.apiAnswer
      ? 'Open Visuals → API surface to see changed C declarations. Follow a line number into the diff, or open Change map to trace connections between files.'
      : example.visuals
      ? 'Open Visuals for folders, code moves, file strips and API changes. Change map connects possible file references. Choose a file or line in a visual to jump to its diff.'
      : example.historyCommits ? 'Open Visuals for folders, file strips and the real commit timeline. Select a commit to explore its files, then jump to the image comparison.'
      : 'Open Visuals to explore folders and file strips. Change map shows possible references between files. Available views depend on the code and history in each PR.'},
    ...(example.analysis ? [{target: '#analysis-btn', title: 'Check the permission changes', text: 'Analysis shows real local checks captured for this PR. Compare the declared permissions, then jump to a finding or highlight it in the diff.'}] : []),
    {target: '#chat', title: 'Ask, and let the agent show you', text: 'Try a suggested request below. The prepared conversation highlights real code and drives the page. Each action has Undo. On your own PR, connect your agent for a live conversation.'},
  ];
  function seen() { try { return sessionStorage.getItem(marker) === '1'; } catch { return false; } }
  function position() {
    if (!dialog.open) return;
    const target = $(steps[step].target), box = target?.getBoundingClientRect();
    const gap = 12, vw = innerWidth, vh = innerHeight;
    // Keep the spotlight on the visible part of a pane, including on narrow screens.
    const left = Math.max(4, Math.min(vw - 4, (box?.left || 0) - 3));
    const top = Math.max(4, Math.min(vh - 4, (box?.top || 0) - 3));
    const right = Math.max(left, Math.min(vw - 4, (box?.right || 0) + 3));
    const bottom = Math.max(top, Math.min(vh - 4, (box?.bottom || 0) + 3));
    Object.assign(spotlight.style, {left: left + 'px', top: top + 'px', width: right - left + 'px', height: bottom - top + 'px'});
    const w = card.offsetWidth, h = card.offsetHeight;
    const clampX = x => Math.max(gap, Math.min(vw - w - gap, x));
    const clampY = y => Math.max(gap, Math.min(vh - h - gap, y));
    const options = [
      [right + gap, top + 24], [left - w - gap, top + 24],
      [left, bottom + gap], [left, top - h - gap],
      [vw - w - gap, vh - h - gap], [gap, vh - h - gap],
    ].map(([x, y]) => [clampX(x), clampY(y)]);
    const overlap = ([x, y]) => Math.max(0, Math.min(x + w, right) - Math.max(x, left)) * Math.max(0, Math.min(y + h, bottom) - Math.max(y, top));
    options.sort((a, b) => overlap(a) - overlap(b));
    const [x, y] = options[0];
    Object.assign(card.style, {left: x + 'px', top: y + 'px'});
  }
  function schedulePosition() { cancelAnimationFrame(frame); frame = requestAnimationFrame(position); }
  function show() {
    const item = steps[step];
    const filters = item.target === '#facets-box';
    window.lens.run({do: 'set', chat: item.target === '#chat'});
    document.body.classList.toggle('side-open', filters || ['#side', '#analysis-btn', '#firmware-btn', '#map-tools'].includes(item.target));
    window.lensDemo.filters(filters || priorFilters);
    $('#side-scroll').scrollTop = filters ? 0 : priorSideScroll;
    $('#demo-tour-count').textContent = `QUICK TOUR · ${step + 1} OF ${steps.length}`;
    $('#demo-tour-title').textContent = item.title;
    $('#demo-tour-text').textContent = item.text;
    $('#demo-tour-back').hidden = step === 0;
    $('#demo-tour-next').textContent = step === steps.length - 1 ? 'Start exploring' : 'Next';
    dialog.dataset.step = String(step + 1);
    if (!dialog.open) dialog.showModal();
    position();
    schedulePosition();
    $('#demo-tour-title').focus({preventScroll: true});
  }
  function stop(completed = false) {
    if (!dialog.open) return;
    dialog.close();
    // Completing leaves the suggested requests ready to try. Stopping restores the pane.
    window.lens.run({do: 'set', chat: completed || priorChat});
    document.body.classList.toggle('side-open', priorSide);
    window.lensDemo.filters(priorFilters);
    $('#side-scroll').scrollTop = priorSideScroll;
    const focus = completed ? $('[data-demo-scenario]') : focusBefore;
    (focus?.isConnected && !focus.closest('dialog:not([open])') ? focus : $('#demo-menu')).focus({preventScroll: true});
  }
  window.demoTour = {
    seen,
    start() {
      if (dialog.open) return;
      try { sessionStorage.setItem(marker, '1'); } catch {}
      focusBefore = document.activeElement;
      priorChat = document.body.classList.contains('chat-open');
      priorSide = document.body.classList.contains('side-open');
      priorFilters = $('#facets-box').open;
      priorSideScroll = $('#side-scroll').scrollTop;
      step = 0;
      show();
    },
  };
  $('#demo-tour-next').addEventListener('click', () => { if (step === steps.length - 1) stop(true); else { step++; show(); } });
  $('#demo-tour-back').addEventListener('click', () => { if (step > 0) { step--; show(); } });
  $('#demo-tour-stop').addEventListener('click', () => stop());
  dialog.addEventListener('cancel', event => { event.preventDefault(); stop(); });
  // Keep the report’s single-key shortcuts from firing while the tour has focus.
  dialog.addEventListener('keydown', event => event.stopPropagation());
  addEventListener('resize', schedulePosition);
  new ResizeObserver(schedulePosition).observe($('#shell') || $('.shell'));
})();
