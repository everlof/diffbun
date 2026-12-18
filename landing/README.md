# diffbun public demo landing

The landing **is the real review page**. A dismissible welcome panel introduces it and explains that local reviews do not upload code to diffbun; optional AI uses the reader's chosen agent/provider. The diffbun button reopens the panel and switches between five pinned public GitHub PRs.

Write the brand as **diffbun**, always lowercase. The slogan is “For the times you actually need to look at the code.”

The welcome panel uses two columns on desktop and a single column on mobile, with a sticky mobile header for dismissal. PR rows extend their native links over the full row. Hover feedback changes color and borders without shifting the layout; transitions respect reduced motion.

The panel has no palette of its own. Type, controls and colors are the report's tokens, and what is particular to diffbun takes the diff's red and green: the bunny's ears are a removed and an added line, and the slogan's second line is marked as added. The bunny is drawn in `welcome.html` (the tab's icon is made from it), `demo.js`, `og.html` and `docs/img/diffbun.svg` (the icons beside a shared link are made from it); change them together.

“Use on your PR” has three ways in: a prompt for an agent, commands for a terminal, and the Chrome extension with its commands and the steps in `chrome://extensions`. “Set it up” on the welcome leads straight to the extension.

Closing the introduction starts a short spotlight tour once per browser session. Next and Back navigate between the files, expanded Filters section, diff, review tools, Visuals / Change map buttons and chat; the permission example adds an Analysis step. Filters opens with its real chips visible and explains including, excluding and clearing filters. Leaving that step or stopping restores the prior expansion and sidebar scroll position without changing any filters. Stop or Escape dismisses the tour immediately. “Show me around” replays it. The direct demo-chat button opens chat without the tour.

Build and preview:

```sh
python3 landing/build.py
python3 -m http.server 64305 --bind 127.0.0.1 --directory .build/landing-site
```

With that server running, `node landing/check.mjs` checks the real reports, tour navigation/dismissal, scripted actions, native Undo, visual views and source navigation, complete commit timeline, image comparison modes, permission findings, prompt and responsive layout in installed Chrome. `npm test` checks the product's existing UI contract.

The builder fetches the exact public base/head revisions in `examples.json` into `.build/landing-sources`, generates full reports with the current renderer, and adds the welcome panel and prepared chat examples. It does not check out or execute code from the example projects. Generated output stays in `.build/landing-site`. After changing only the panel or chat scripts, use `python3 landing/build.py --reuse-reports`. Changes to the product renderer require a full rebuild; cached reports missing the visualization modules are rejected.

The example conversations use the renderer's real message rendering, line links, saved lens cards, command execution and Undo. Suggested requests highlight actual diff lines, filter actual tests, compare Lucide's actual SVG versions, open Vite's permission analysis, or change the view. Vite also opens the actual folder treemap, moves, file strips, API surface and reference map; Lucide opens its real two-commit timeline. Visualizations use the renderer's native dialog, local path filter and links back to the diff. They are labeled scripted and do not accept free text or call an AI service. The ordinary review controls, notes, search, preview and navigation remain usable.

The site is static and needs no server tokens or AI credentials. For the permission example, the builder briefly starts a local review server, captures its actual analysis, and removes the private session files. Only the public-source findings are embedded. The native analysis dialog, source jumps and highlighting work offline; live context/access queries are omitted. Findings are labeled as saved local checks of declared permissions, not proof of live access or a comprehensive security audit. Live AI conversations require an agent, while fresh local analysis needs the local review server, with no AI provider required. The get-started prompt and commands install diffbun from its public repository, and open the example's own pull request until the reader pastes theirs.

Each example shows who opened it and their own description, read from GitHub's public API once and kept in `.build/landing-sources`. `licenses.txt` holds the licenses of the example projects and of the libraries in the page.

`node landing/pictures.mjs` draws the picture a shared link shows (`landing/og.png`), the icons beside it and the README's two pictures (`docs/img`) from the served page. It needs Inter and JetBrains Mono, and `cwebp`. Look at each picture before committing it, and put back a README picture that only changed in its bytes.

What a shared link shows comes first in each page's head, before the report's style, since Slack reads only the first 32 KB of a page. Apple's previews (Messages, Mail, Notes) show nothing for a page over 1 MB, so the review's data and the files' contents go to `<example>.data.js`, which puts them back before the report's script reads them. The picture's address changes with the picture (`og.png?v=…`), so an app that kept the old one fetches the new one. `check.mjs` reads every page the way Slack does and checks all of this.

All snapshots contain complete file diffs and source previews. Lucide includes its complete pinned two-commit history and attribution so the timeline is meaningful; the builder verifies ancestry, expected count and absence of shallow boundaries within that range. The other examples omit commit history and attribution because their shallow snapshots do not contain the full history.

Sources:

- [Vite #16471](https://github.com/vitejs/vite/pull/16471), 165 files, Environment API. Default example; folder, move, strip, API and change-map visualizations.
- [Bun #28006](https://github.com/oven-sh/bun/pull/28006), 2 files, cached HTTP proxy request fix.
- [Tailwind #20292](https://github.com/tailwindlabs/tailwindcss/pull/20292), 6 files, Firefox iframe focus selector fix.
- [Vite #21767](https://github.com/vitejs/vite/pull/21767), 2 files, separate agent evaluation from write-capable workflow jobs. Six actual local permission findings.
- [Lucide #1902](https://github.com/lucide-icons/lucide/pull/1902), 3 modified SVGs, brain icon redesigns. Real before/after image comparisons and a two-commit timeline.

The generated demo adds a small bridge to existing renderer functions at `window.lens = API`; the builder fails if that hook changes. The product assets themselves are not patched.
