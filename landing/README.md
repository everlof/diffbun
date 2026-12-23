# diffbun public demo landing

The landing **is the real review page**, with a welcome panel over it.

**The panel is for getting started, and there is one way in: a prompt that the reader hands to their agent.** The prompt points the agent to `AGENTS.md`, and the agent takes them from there: what is missing on their Mac, installing, picking a pull request, how the page works, and later the browser extension. So a new way in goes in `AGENTS.md`, not in the panel. The panel has no choices to make and no field to fill in. The prompt is its one coloured box and Copy its one filled button, in the first screen at every size. Those without an agent have a link to the README's commands. The prompt is in `welcome.html`, and the README has the same one; `check.mjs` compares them.

Whoever would rather see it first has two buttons under that. **Show me around** starts the tour of the page behind the panel, and **Examples** lists nine pinned public GitHub PRs in the panel. Every way through the demo ends at the prompt again: the Get started button in the top bar and the one under the chat's requests both open it. Nothing starts by itself: closing the panel shows the page, and an example opens without the panel for the rest of the browser session.

The chips above the list of examples filter by the primary language or format being demonstrated. Opening a PR keeps the filter. All restores the full list. An address with a language opens the list: `ch32fun.html?lang=C` shows the four C examples. A filter with one result shows a short extract from the pinned diff. The list keeps its top edge while it gets shorter, so the chips stay under the pointer.

Each C row has two destinations. The row opens the review. The shortcut opens a specific view in one click. Use `ch32fun.html?lang=C&demo=firmware` for the build comparison, `redis.html?lang=C&demo=api` for prototypes and definitions, `littlefs.html?lang=C&demo=api` for version macros and `lvgl.html?lang=C&demo=graph` for the change map.

Write the brand as **diffbun**, always lowercase. The slogan is “For the times you actually need to look at the code.”

The panel is one column, with a sticky header on mobile for closing it. PR rows extend their native links over the full row. Hover feedback changes color and borders without shifting the layout; transitions respect reduced motion.

The panel has no palette of its own. Type, controls and colors are the report's tokens, and what is particular to diffbun takes the diff's red and green: the bunny's ears are a removed and an added line, and the slogan's second line is marked as added. The bunny is drawn in `welcome.html`, `demo.js`, `og.html`, `assets/report.html` (the tab's icon) and `docs/img/diffbun.svg` (the icons beside a shared link and the extension's are made from it); change them together.

The tour is a short one with a spotlight. Next and Back navigate between the files, expanded Filters section, diff, review tools, Visuals / Change map buttons and chat; the permission example adds an Analysis step. Filters opens with its real chips visible and explains including, excluding and clearing filters. Leaving that step or stopping restores the prior expansion and sidebar scroll position without changing any filters. Stop or Escape dismisses the tour immediately.

Build and preview:

```sh
python3 landing/build.py
python3 -m http.server 64305 --bind 127.0.0.1 --directory .build/landing-site
```

With that server running, `node landing/check.mjs` checks the prompt and copying it, the language filters, switching PRs, real reports, tour navigation and dismissal, scripted actions, native Undo, visual views and source navigation, complete commit timeline, image comparison modes, permission findings and responsive layout, in installed Chrome or else in Playwright's Chromium. `npm test` checks the product's existing UI contract.

The builder fetches the exact public base/head revisions in `examples.json` into `.build/landing-sources`, generates full reports with the current renderer, and adds the welcome panel and prepared chat examples. It does not check out or execute code from the example projects. Generated output stays in `.build/landing-site`. After changing only the panel or chat scripts, use `python3 landing/build.py --reuse-reports`. Changes to the product renderer require a full rebuild; cached reports missing the visualization modules are rejected.

The example conversations use the renderer's real message rendering, line links, saved lens cards, command execution and Undo. Suggested requests highlight actual diff lines, filter actual tests, compare Lucide's actual SVG versions, open Vite's permission analysis, or change the view. Vite also opens the actual folder treemap, moves, file strips, API surface and reference map; Lucide opens its real two-commit timeline. Visualizations use the renderer's native dialog, local path filter and links back to the diff. The requests are one box of rows under “Try asking”; each row's title is the question it sends, and a request already asked trades its arrow for a check without moving. They are labeled scripted and do not accept free text or call an AI service. The ordinary review controls, notes, search, preview and navigation remain usable.

The site is static and needs no server tokens or AI credentials. For the permission example, the builder briefly starts a local review server, captures its actual analysis, and removes the private session files. Only the public-source findings are embedded. The native analysis dialog, source jumps and highlighting work offline; live context/access queries are omitted. Findings are labeled as saved local checks of declared permissions, not proof of live access or a comprehensive security audit. Live AI conversations require an agent, while fresh local analysis needs the local review server, with no AI provider required.
Each example shows who opened it and their own description, read from GitHub's public API once and kept in `.build/landing-sources`. `licenses.txt` holds the licenses of the example projects and of the libraries in the page.

## Reproducing the firmware comparison

The public page reads `landing/ch32fun.json`. This small extract contains the two Git revisions, ELF digests, linker totals, compiler frame sizes and five symbol changes. The build rejects stale revisions and source links. It never needs a firmware service, a local artifact directory or a cross-compiler.

To verify the extract after the ordinary landing build, put the tools from [xPack RISC-V GCC 15.2.0-1](https://github.com/xpack-dev-tools/riscv-none-elf-gcc-xpack/releases/tag/v15.2.0-1) on PATH and run the following from the repository root.

```sh
LC_ALL=C go run landing/capture.go > .build/ch32fun.json
diff -u landing/ch32fun.json .build/ch32fun.json
```

The capture reads the same six public source and linker inputs from each revision with Git. It cross-compiles the I²C example directly for CH32V003 with `-Os`, DWARF 4 and link-time optimization off. It runs no project scripts and never flashes or executes the firmware. These are local comparison builds. A different toolchain can change sizes and ELF digests.

The linker measures flash and static RAM. GCC's `-fstack-usage` measures only the event handler's own frame. Nested calls and interrupts can consume additional stack. The diffbun firmware reader checks each ELF digest and reads its symbol sizes. GNU nm supplies source locations for both images, including data objects. The firmware comparison then ranks the symbol changes. The header has partial syntax coverage, so its symbol links use the build information. No test or hardware results are implied.

## Link previews

`node landing/pictures.mjs` draws the picture a shared link shows (`landing/og.png`), the icons beside it, the extension's icons and the README's two pictures (`docs/img`) from the served page. It needs Inter and JetBrains Mono, and `cwebp`. Look at each picture before committing it, and put back a README picture that only changed in its bytes.

What a shared link shows comes first in each page's head, before the report's style, since Slack reads only the first 32 KB of a page. Apple's previews (Messages, Mail, Notes) show nothing for a page over 1 MB, so the review's data and the files' contents go to `<example>.data.js`, which puts them back before the report's script reads them. The picture's address changes with the picture (`og.png?v=…`), so an app that kept the old one fetches the new one. `check.mjs` reads every page the way Slack does and checks all of this.

All snapshots contain complete file diffs and source previews. Lucide includes its complete pinned two-commit history and attribution so the timeline is meaningful; the builder verifies ancestry, expected count and absence of shallow boundaries within that range. The other examples omit commit history and attribution because their shallow snapshots do not contain the full history.

## Sources

- [Vite #16471](https://github.com/vitejs/vite/pull/16471), 165 files, Environment API. Default example; folder, move, strip, API and change-map visualizations.
- [ch32fun #289](https://github.com/cnlohr/ch32fun/pull/289), 3 files. Compare two I²C builds, then follow the event handler and state structure back to the driver.
- [Redis #11245](https://github.com/redis/redis/pull/11245), 2 files. Match three iterator declarations in the header to their definitions, then trace cleanup for caller-owned storage.
- [Bun #28006](https://github.com/oven-sh/bun/pull/28006), 2 files, cached HTTP proxy request fix.
- [littlefs #16](https://github.com/littlefs-project/littlefs/pull/16), 3 files. Follow six version macros to the on-disk compatibility check at mount time.
- [Tailwind #20292](https://github.com/tailwindlabs/tailwindcss/pull/20292), 6 files, Firefox iframe focus selector fix.
- [LVGL #9339](https://github.com/lvgl/lvgl/pull/9339), 3 files. Follow unordered array removal into the test. The API view finds the definition in the implementation and flags partial header coverage. The scripted answer links directly to the declaration.
- [Vite #21767](https://github.com/vitejs/vite/pull/21767), 2 files, separate agent evaluation from write-capable workflow jobs. Six actual local permission findings.
- [Lucide #1902](https://github.com/lucide-icons/lucide/pull/1902), 3 modified SVGs, brain icon redesigns. Real before/after image comparisons and a two-commit timeline.

The generated demo adds a small bridge to existing renderer functions at `window.lens = API`; the builder fails if that hook changes. The product assets themselves are not patched.
