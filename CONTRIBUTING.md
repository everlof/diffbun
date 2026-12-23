# Working on review-lens

These are the rules for people and agents who change the code. The guide says what it does, and its "Develop" part
where things are and how to test them. The guide is `README.md` where the work is done and `docs/guide.md` in the
published copy.

**The code is published**, as [diffbun](https://github.com/everlof/diffbun), in a copy that a tool makes from the
repository where the work is done. No file, test, example or commit message names a person, a client, a private project
or a folder on somebody's computer. Make the names up, such as `acme/mobile-app`. A change made in the published copy
is carried over by hand, since the next publication replaces its files.

## The page's look

The review page, its dialogs and previews (`assets/*.js`, `assets/*.css`) keep to one small design system.
`tests/ui-contract.test.mjs` measures a rendered page and `tests/steady.test.mjs` that nothing in it moves by itself.
Both fail when a change breaks that, so run `npm test` before you call UI work done, and look at the page in the light
and the dark theme, at 1024 pixels wide and as narrow as a phone.

- **Sizes come from the tokens** in `:root` in `report.css`. Buttons, segmented buttons, toggles, inputs, menus and
  the Filters header are `--ctl` tall: 28px in the top bar, the toolbar and the sidebar, and 24px inside cards (a
  file's, a thread's) and the lens and update bars, which set `--ctl: var(--ctl-sm)`. Filter chips are `--ctl-sm`.
  Badges (tags, scores, status letters, counts) are `--badge`, 20px. Don't give a control its own height, padding or
  font size in pixels, and don't add a size.
- **Type comes in five sizes**, the `--fs-xs` to `--fs-xl` tokens: 11, 12, 13, 16 and 22px. Every font size in the
  stylesheets is one of them; a rendered document (`.markdown-body`) sizes its headings in `em`.
- **Text is readable**: every text colour (`--fg`, `--fg2`, `--fg3`, the accent and status colours) has at least 4.5:1
  contrast on `--bg` and `--bg2`, in both themes. Pick a new colour by that, not by eye.
- **Use the components there are**: `.btn`, `.icon-btn`, `.tog` (a switch, `.on` when on), `.tog-group` (switches that
  belong together, joined into one strip so a row of them reads as a few groups; each is still on or off by itself),
  `.seg` (one of a few), `.chip` (a filter), `.tag`, `.risk`, `.count`, `.link` for an action set in text, and
  `<lens-select>` for a choice from a list; never a native `<select>`, which every browser draws its own way. For the
  same reason `report.css` draws checkboxes, sliders and a `<summary>`'s chevron; the first two take another colour
  from `--tone`. A row that goes somewhere is a `div` with `role="button"` and `tabindex="0"`, which Enter and Space
  press. A menu under a button, such as Display and the checks, is a `popover` that `dropBelow()` places. A new kind of
  control needs a reason, and a line here.
- **A formatted preview has views.** The JSON, Markdown, lock-file and MessagePack previews above a diff put their
  views in a `.seg` in their header, Raw last, and the reader's choice goes for every file of the kind (`jsonView`,
  `markdownView`, `lockView`, `msgpackView`). A binary file has no source diff: Hex (`HexDiff`) is its raw view, and the
  only one of a binary without a picture or a format, which then has no `.seg`. Switching draws only the preview again
  (`FormattedDiff.redraw`), never the diff under it. The JSON tree's rows fold like the file list's folders, Hex folds
  what didn't change as the diff does, and both use the diff's colours.
- **Change map nodes are file links.** The whole card follows the file link so the arrows and their targets stay
  aligned when zooming. Keep the same positions and links in the sidebar miniature.
- **Visual overviews** use the chart marks themselves as targets. File links jump to the diff, folder tiles drill
  down and keyboard-selectable SVG bands compare moves. Keep chart geometry independent of control heights.
- **Things in files are listed one way.** `byPath()` groups a list by file and keeps its order, `pathHTML()` draws the
  path (the folder muted, the name bold and whole), and the file's things sit under it in a `.file-card`, or in a
  `.file-group` inside a card or a panel. Under its path a row names only its line, "Line 12" or "Old line 6", with
  the path in its title. A before and after is `changeRowsHTML()`, a small diff with a row for each part.
- **Cards above the files are cards like theirs.** The reviewers and the conversation line up with the files at both
  edges and keep their gap. Text keeps to 900px, so lines stay readable on a wide window; tables and code may use the
  whole width. The description opens the conversation, so nothing else on the page repeats it. Whom it's assigned to and
  its labels have a line of their own above it, so an entry's buttons stay in its first line. A reviewer's row has only
  the start of what they wrote and leads to the rest there, and those who haven't answered share one row.
- **Whether it can be merged is said in one place**, the foot of the Reviewers card, also when that's folded:
  `mergeSays()` joins what stands in the way, and `mergeStep()` gives the reader's one next step at its right. A label
  is a `.tb` with GitHub's colour as a `.dot`; as a background that colour would break the contrast rule above.
- **Say a thing once.** A tag or a caveat that every row would carry goes once above the rows instead: Direct when
  every finding is direct, Confirmed when the type check confirmed every call, a caveat every finding shares. A tag
  beside a row is for a list that mixes them.
- **A dialog is a `.modal-card`**: a `.drawer-head` with its title and the button that closes it, and under that one
  body that scrolls and has the keyboard first (`tabindex="-1" autofocus`). Its views are a `.seg`.
- **Words and figures are written one way.** Labels are in sentence case: `cap()` makes one of a word from the data,
  `kindName()` of a kind of file. `countsHTML()` writes lines added and deleted and leaves out a zero, and `signed()` a
  difference. Both have thousands apart and a real minus sign, as `firmware.Digits()` does in Go. A size has its unit,
  "1,024 B". What somebody wrote between backticks looks like code, also in a note (`ticked()`).
- **What went wrong is a sentence**, and says what to do about it when there is something: `reason()` in a toast,
  `sentence()` in a paragraph with `role="alert"`. `reach()` asks the page's server, and says so when that has stopped.
  The keyboard is then where the reader can put it right, never at the button that posts or merges.
- **Actions end on the right.** In a composer or a dialog, Cancel comes first and the main action last, at the right,
  after the others it goes with. A button's key is in its title, not written beside the buttons.
- **Keyboard focus looks one way**: the `:focus-visible` ring in `report.css`. Don't style focus per control, and don't
  remove it. It shows whole: what fills its pane from edge to edge is in the one rule there that puts the ring inside,
  and a pane that scrolls has `scroll-padding`, so what Tab reaches isn't left under its edge or what sticks there.
- **A button's icon is drawn**, as 16 by 16 SVG lines in `currentColor` (`uiIcon()` in `report.js`), never an emoji or
  a text glyph such as ▾ ⧉ ↗ ◐ ✕. What CSS draws, such as a chevron, has a mask from the `--i-` tokens, in the same
  lines.
- **The top bar is the title and the buttons.** What is said about the change (its state, branches and size, the AI that
  scored it, what is still loading) goes in the line under the title, where the branches' names give way first. At the
  right are only buttons, in three groups: what the checks and the permissions say, the panels as one `.tog-group`, and
  Review. Anything new goes in the page or in a menu; a title cut short is the sign that something has to go.
- **Toolbar buttons** have an icon and a word in `.lbl`. Short of room, `fitToolbar()` drops the words and keeps the
  row; it wraps only as a last resort. Change a word with `setLabel()`; `textContent` wipes the icon.
- **Every icon-only control has a `title`** (or an `aria-label`). Titles show as the page's quick tooltips, and a
  shortcut at the end, as in "Wrap long lines (w)", shows as a key.
- **Everything has room**, down to 320 pixels wide and with the longest path, count or title. `crowded()` in
  `tests/helpers.mjs` finds what lies over something else, sticks out of its row or is cut off without an ellipsis: call
  it in the test of what you add, with a long path among its data.
- **Nothing moves by itself.** Drawing a card again keeps its measured height and its loaded previews (`ImageCompare`
  takes its views back) and the control the keyboard is at (`redraw()`); lists keep their order while their counts
  change; numbers that change are `tabular-nums` and keep their width; rows in one list keep one column for their
  counts and scores. A bar that comes under the toolbar takes its height from what has scrolled past (`showBar()`), so
  the line being read stays. A tooltip answers a pointer that moves, not a page that moves under it.
- **Motion shows where something came from, and is short.** What opens over the page comes in with `--come`, a control
  changes with `--quick`, and those two are all the times there are. Only what waits pulses: an agent that is
  answering, a page that is loading. What was there already is drawn again without motion, and a new theme shows at
  once (`standStill()`). For a reader who asked for less motion there is none.
- **What stands between the lines starts where their code does.** Hunk headers, folds and marks leave the line numbers'
  room, `--gutter`, in both views and with scores shown.
- **The page that is loading looks like the page.** `renderLoadingPage()` and `assets/loading.*` have the same bars,
  buttons and panes in the same places, so nothing jumps when the change is there. When it can't be, the reason stands
  in its place. The extension's own pages look like it too: `extension/look.css` has the page's colours and controls.
- **One scroller per pane.** The sidebar scrolls as one (`#side-scroll`, with the Filters box above the file list);
  don't give a part of it a scroller of its own. Closed, the Filters box and the progress stay at its top while the
  list scrolls under them; open, the box scrolls with the list, as it can be taller than the pane.
- **The sidebar has a box at each end.** Filters is at its top; Change map and Visuals share one at its foot. Both
  have one border, 8px corners and a `--ctl` row for each thing in them, at any width.
- **A control that can't do anything isn't shown**, rather than shown disabled, and a figure that says nothing isn't
  either: the score switch and the AI scoring card are hidden without AI scores, the commits card without commits, a
  button's count at 0, and Start here shows what changed rather than "0 focus lines".
- **Don't loosen the contract test to make a change pass.** Change the change, or the design here first, with a reason.
