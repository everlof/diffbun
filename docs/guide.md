# review-lens

`review-lens` turns a code change into one HTML page for reviewing it:
- the changed files in a filterable tree;
- the diff in unified or split view, with syntax colours and word-level changes;
- an importance score from 0 to 100 on every changed line, from heuristics and optionally from Claude or TypeSafe's Jev.

The page is a single file with its data, styles and script inline, and works offline. With `--serve` it is served on 127.0.0.1 with a chat beside the diff, where the reader talks to the agent that started it and to Jev. Both can drive the page: show and hide files, mark lines, change the view. Agents get all of this as tools from an MCP server, `review-lens mcp`.

Images (PNG, JPEG, GIF, WebP, AVIF, SVG, BMP and ICO), PDF pages, DOT/Graphviz (`.dot`, `.gv`, `.graphviz`) and Mermaid (`.mmd`, `.mermaid`) share an image comparison view: horizontal or vertical wipe, fade, difference, and side by side. Drag the divider, or the slider under it; the focused canvas also accepts arrow keys, Home/End, and Space to reset the position. Difference shows the changed pixels in magenta over a faded After, and every comparison says what share of the pixels changed, or that the versions render identically. Expand opens a larger comparison and preserves the mode and position when closed. Both sides use one scale, so size changes remain visible: images larger than the panel shrink to fit, and tiny ones are enlarged by a whole factor. PDF pages and diagrams are drawn on white paper. Added or deleted assets show their available side, and say why the other is missing.

SVGs and diagrams keep their source diff below the comparison. Markdown also previews top-level `mermaid`, `dot`, and `graphviz` fenced blocks, paired by position within each language. PDFs have page navigation and download links for the original versions; a page absent on one side is shown as absent.

Reports remain self-contained and offline. Bundled Mermaid, Graphviz/WASM and PDF.js render only visible previews in isolated frames that cannot access the report or network. Their compressed runtimes are included only when a report needs that format; ordinary code/image reports do not carry them. Images and PDFs must be smaller than 1.5 MB, with a shared embedding budget of about 10 MB. Diagram sources are capped at 100 KB each, and a file at 12 diagrams per side. Each graph of a DOT file is a diagram of its own. Invalid diagrams keep their source diff and show a rendering error. Reports of a patch file cannot include previews because their original file contents are unavailable.

The renderer versions and licenses are in `assets/vendor/`. To update their exact npm pins and regenerate the checked-in bundles, run `npm ci` followed by `npm run vendor:previews`. Normal Go builds and installed binaries do not need Node, Graphviz, Mermaid CLI, a CDN, or a network connection for previews.

## Install

### Open GitHub PRs in the browser extension

The browser extension, for Chrome and Safari, opens GitHub pull requests in Review Lens in the same tab. Press **Back** once to return to the page you came from, including any filters on the PR list. The local companion builds the report with the same Git, `gh`, scoring and chat code as the command line tool. A PR can be private if `gh` is signed in, and an existing clone supplies full file context. The extension does not send GitHub credentials or code to an extension service.

On macOS, install and start the companion at login, then load the extension:

```sh
./install-extension-companion.sh
./package-extension.sh
```

In `chrome://extensions`, turn on **Developer mode**, choose **Load unpacked**, and select this checkout's `extension/` folder. If the checkout is in a hidden folder, such as `~/.diffbun`, press <kbd>⌘⇧G</kbd> and type the path. The zip at `.build/review-lens-extension.zip` has the same extension files if you want to move or share the package. After updating the unpacked extension, click **Reload** on its card. The browser worker watches GitHub PR navigation even in tabs that were open before the update.

In Safari, turn on **Show features for web developers** in **Settings → Advanced**. Then, in **Settings → Developer**, turn on **Allow unsigned extensions**, choose **Add Temporary Extension…** and select the same `extension/` folder. Safari forgets both when it quits, and the extension after 24 hours, so add it again then. Review Lens must be on in **Settings → Extensions**, with access to `github.com`. Safari gives the extension a new address each time it starts, so the companion takes requests from any Safari extension's pages, where it knows Chrome's by its ID.

Open a PR URL such as `https://github.com/owner/repo/pull/123`. With the default scoring, the report fills in as the companion reads the PR. You can start reviewing the diff while commit history loads. The **GitHub** link under the title opens the original PR, and the extension's toolbar popup can disable automatic opening.

If a PR stays on GitHub, check that **Open PRs in Review Lens** is on and the extension has site access to `github.com`. The **GitHub** link adds `review-lens=off`, which keeps the tab on GitHub until it leaves that PR. Open the PR from the list again to use Review Lens.

On other systems, build the binary and run `review-lens extension-server` while using the extension. The companion listens only on `127.0.0.1:7716`. Each PR has a loopback port of its own, as with [`--serve`](#serve-it-with-a-chat), so what you did and how you had the page come back with it. A new visit rebuilds the PR, so new commits appear. When an agent already serves the PR, the extension shows that page instead, with the agent's marks and its chat. By default it uses heuristic scores; start it manually with `--jev` or `--ai` to score each opened PR with that provider. Those options require the corresponding API key and may incur costs.

A browser cannot run the Go, Git and `gh` parts inside a Manifest V3 extension. The local companion is required for the full Review Lens view, including live chat and file context. If it is stopped, the extension shows the command that starts it, and opens the PR once it runs.

#### Keep one agent connected across browser PRs

Open **Chat** in a browser review, leave **All browser PRs** selected, and click **Copy the prompt**. Paste it once into the Codex or Claude Code session you want to use. Keep that session running. **This PR only** still gives you a prompt for the current page.

The same agent receives your questions from existing and future browser reviews, including line threads. It can wait with every review tab closed. Each batch names the PR and gives the agent a page-specific `--session PORT` for replies and commands. Questions from another PR wait their turn. Opening a PR alone doesn't send it to the agent. Terminal and MCP reviews stay separate.

Click **Disconnect** in any connected review to stop listening across all browser PRs. This cancels a pending wait and retires the copied prompt. It preserves chat history and queued questions. To reconnect, copy the new prompt. A question already delivered to the agent may still be answered.

From a shell, `review-lens wait --browser` starts listening even before the first PR opens. After each batch, continue with the printed `review-lens wait --session browser-…` command. With `--json`, `browserSession` identifies the next wait and `port` identifies the page to answer. The companion keeps its local agent credential separate from the page sessions. If the agent stops waiting, the connection expires after 90 seconds between polls or 15 minutes while answering.

### Install the command line tool

```
./install.sh
```

Requires installed **Go 1.25 or newer** to build. The installer builds and atomically copies the standalone
`review-lens` binary to `~/.local/bin/review-lens`. Add `~/.local/bin` to your `PATH` if needed. It recognizes an
existing review-lens installation and refuses to replace unrelated files or symlinks.

The Go runtime includes pinned parsers in `vendor/` for YAML, C and JavaScript/TypeScript with JSX. HTML, CSS, JavaScript, icons, prompts and protocol descriptions are
embedded in the binary, so it can be copied elsewhere without this checkout. Git is needed for repository
sources; `gh` supplies GitHub metadata and pull requests. `--ai` uses `ANTHROPIC_API_KEY` (or
`ANTHROPIC_AUTH_TOKEN`), and `--jev` uses `TYPESAFE_API_KEY`; neither needs a provider SDK.

To build and run from the checkout:

```sh
./build.sh
./bin/review-lens --version
./bin/review-lens main...feature --no-gh --no-open -o /tmp/review.html
```

The build writes `.build/review-lens` atomically and does not download dependencies or a toolchain. Rebuild after
changing code or embedded assets, then rerun `./install.sh` to update the installed command. The checkout launcher
uses the existing build and tells you to run `./build.sh` if it is missing.

To give an agent the MCP server:

```
claude mcp add --scope user review-lens -- ~/.local/bin/review-lens mcp
codex mcp add review-lens -- ~/.local/bin/review-lens mcp
```

## Make a page

```
review-lens [what] [filters]
```

It prints the page's absolute path and the most important files (`--top N`, `--top 0` for none). Pages go to `~/.cache/review-lens/reports/<repo>-<label>.html` unless `-o` says otherwise. Run in a terminal, it serves the page with its chat in the background, at the change's own address, and opens it there. The page fills in as the change is read, or says why it can't be. When a tab of the change is still open, that tab picks it up instead: see [Launch it again](#launch-it-again). `--no-open` only writes the page. Run by an agent, it serves the page with its chat and opens that: see [Bring in any agent](#bring-in-any-agent). From a script it opens the page only with `--open`.

### Say what to review

| Argument | What it reviews |
|---|---|
| nothing | this branch against `origin/HEAD`, then `main` or `master` (`--base` to change) |
| `main...feature` | the branch since it left main, as a PR shows it |
| `main..feature` | straight from one tip to the other |
| `abc1234` | one commit |
| `717` or `--pr 717` | a pull request of this clone through gh. Fetches the head if it is missing, and falls back to `gh pr diff --patch` for forks |
| `mobile-app#717`, `owner/repo#717`, the PR's link | a pull request from any folder: see [From any folder](#from-any-folder) |
| `--staged` / `--worktree` | staged changes / all uncommitted changes, untracked files included |
| `fix.patch`, `a.patch b.patch`, `-` | patch files or stdin. A `git format-patch` series keeps each commit |

- A branch with an open PR takes the PR's title and description through gh. `--no-gh` skips that.
- `-U` sets the context lines, `-w` ignores whitespace, `--no-renames` shows renames as a delete and an add.

### From any folder

```
review-lens mobile-app#717
review-lens https://github.com/acme/mobile-app/pull/717/files
review-lens prs              # the PRs waiting for your review, and yours: type a number to open one
review-lens prs mobile-app   # mobile-app's open PRs
```

- A pull request is read in a clone of its repository, so the page has its commits and the files around each change. review-lens looks in this folder, then in the clones it has run in before, then in the folders under your home folder, three levels down.
- It remembers each clone it finds or runs in, in `~/.cache/review-lens/checkouts.json`. The search skips Desktop, Documents, Downloads, Library and similar folders, where macOS would ask you first. `REVIEW_LENS_ROOTS=~/code:~/work` names other folders to search.
- It fetches the PR's commits into that clone. It doesn't check anything out or move your branches.
- Without a clone, `owner/repo#717` and the link still work. gh gives the diff, its commits and the files that changed, so the lines around a change open and images show. Analysis and running code need a clone. `--no-gh` leaves the files out.
- GitHub gives no diff of a change with more than 300 files or 20,000 lines. Without a clone, the page is then made from GitHub's list of the files, which has at most 3,000 of them and doesn't say which commit changed which file. When the list is without a file's lines, review-lens reads both versions and compares them, for up to 40 such files. A file that still has none says so.
- gh is how it reaches GitHub. Without gh, or when gh isn't signed in, a clone still works: git fetches `refs/pull/717/head` and compares it with the default branch, but the page has no PR title or description.
- Outside a terminal, `prs` only lists: an agent or a script gets each PR by the name that opens it, such as `acme/mobile-app#717`.
- Options after `prs` apply to the PR you pick, as in `review-lens prs --jev`. Plain `review-lens` outside a git repository is `review-lens prs`.
- In bash, `#717` on its own starts a comment, so in a clone write `717`.

### Narrow it down

These filters run before scoring, so they also cut the AI cost. The page has the same filters live.

| Option | Keeps |
|---|---|
| `--ext kt,swift` | these file extensions |
| `--module :checkout,Basket/Basket` | these modules. Modules come from the Gradle, SwiftPM, Xcode, package.json, CMake, Make and Kconfig files around each path |
| `--path Android/checkout` | files under this folder |
| `--kind source,build` | these kinds: source, test, build, ci, script, data, strings, docs, asset, gen, other |
| `--no-tests`, `--only-tests`, `--no-generated` | what the name says |
| `--include GLOB`, `--exclude GLOB` | matches, as in `.gitignore`: `*.kt`, `onboarding`, `iOS/ShopApp`. Both can repeat |

The page opens with the most important file first. Override the defaults with `--view split`, `--group-by module|kind|ext|commit|tree|none`, `--sort risk|size|path`, `--threshold 50` (the "focus" line score), `--theme dark`.

When opening a report in a browser, review-lens shows the report's actual layout immediately, using the saved light or dark theme. The title appears after source lookup; file names and counts appear after diff parsing; then scores, content and filters fill the same page. Commit attribution arrives last. The command saves the complete standalone HTML report and exits after delivering the update. The open tab remains usable; reopen the saved HTML file if you need to reload it later. `--no-open`, `--serve`, AI scoring and JSON-only runs keep the complete-build path.

## Line importance

Heuristics always run. They score each changed line from:
- the file's kind;
- risky paths (auth, storage, migrations…);
- what the line does: control flow, conditions, error handling, concurrency, persistence, null safety, security, API surface, lifecycle and wiring. Code that asks for access, checks it or opens the settings that grant it counts for more than a line that only names a permission. The name of a string resource, such as `R.string.camera_permission_title`, doesn't count.

Some lines score low:
- imports and comments;
- lines that only change whitespace;
- many unchanged moves;
- logging and copy text;
- lock files and generated code.

A file's risk mixes its top line, its top five, its 90th percentile and its size.

C scoring recognizes declarations, common interrupt and synchronization calls, memory writes and allocation, error macros, tick/unit conversions and preprocessor changes. Scoring masks visible comments and quoted text. CMake, Kconfig, devicetree, linker scripts, Make fragments and common target configurations use build scoring; nearby CMake, Make and Kconfig files also establish module groups. These are diff heuristics, without macro expansion or compiler validation. C declaration snapshots also feed the API overview and change map, including complete additions and deletions. Parsing is limited to 512 KiB per file and 4 MiB across changed files; incomplete or unavailable sources produce no inferred API removals. Function-body and formatting-only changes are excluded. See **C and firmware** below for build evidence and the artifact format.

`--ai` adds Claude's score to each line, plus a one-line reason on each risky line, a summary and checks for each file, and a plan for the whole review.
- **How it asks.** It sends one request per file, splitting big files at 300 changed lines. The change's title, description, commits and file list sit in a cached system prompt that every request shares. Replies are structured JSON.
- **Caching.** Replies are cached in `~/.cache/review-lens/ai/`, so a rerun costs nothing. `--ai-refresh` ignores the cache.
- **Default model.** Claude Opus 5.5 (`claude-opus-5-5`) at low effort. `--ai-model` and `--ai-effort` change them.
- **Thinking.** The model decides how much to think. `--ai-thinking off` turns it off for Haiku 5.5, Sonnet 5.5, Sonnet 5 and Opus 5, up to high effort. Other models from 5 on always think.

Cost: run `--estimate` first. It prints the cost for your model and the newest ones, and sends nothing as long as no API key is set. With a key, it counts tokens exactly through the API, and that sends the code.

For reference, a pull request with 4,526 changed lines (82 files sent, 84 requests):

| Model | Standard | `--ai-batch` |
|---|---|---|
| Claude Opus 5.6 or 5.5 | $2.05 | $1.02 |
| Claude Sonnet 5.6 or 5.5 | $1.02 | $0.51 |
| Claude Haiku 5.5 | $0.05 | $0.03 |

- `--ai-max-cost` (default $3) stops before anything is sent, as does a model whose price isn't known; `--yes` goes ahead anyway.
- `--ai-batch` halves the price and takes minutes. Ctrl-C leaves the batch running; `--ai-batch-id` collects it later.
- `--ai-skip` sets the kinds that are not sent (default `gen,asset`).

`--ai` costs money and sends the code to the Claude API.

`--jev` scores the lines with TypeSafe's Jev (`jev-1.14.0`), a decision model that answers questions about a JSON state instead of writing text, at $0.042 per million input tokens.
- **How it asks.** One score question per changed line, with five levels from "a mechanical edit" to "a subtle mistake here would cause wrong behaviour for users…". The state holds the line in its hunk with 20 rows around it, the file, the change's title and description, and the file's history: commits, bug fixes and authors in the six months before. Blank lines and lone brackets aren't asked about.
- **What it gives.** A score on each line, Jev's likeliest levels as the reason on lines at 50 or more, and a file risk from those scores. No summaries, checks or plan.
- **Cost.** About a cent per 1,000 changed lines. The pull request in the table above took 143 requests, 6 seconds and $0.05.
- **Options.** `--ai-concurrency`, `--ai-max-cost`, `--ai-skip`, `--ai-max-file-lines`, `--ai-refresh` and `--estimate` apply too. `--jev-model` picks another version.
- **Opening view.** The page opens in Blend, because that did best when tested.

How it was tested (December 2026). The test used 28 merged pull requests, taken as they stood when people reviewed them, and the 200 lines they commented on.
- **Ranking.** How often a commented line ranked above one that wasn't commented on:
  - heuristics: 75%
  - Jev: 77%
  - Blend: 78%
- **Top fifth.** The share of commented lines among the top fifth of lines: 59%, 64% and 67%.
- **Fresh PRs.** On 14 PRs not used to choose the setup, Blend beat the heuristics by 1 to 6 points across resamples.
- **What didn't help.** Splitting the question into "how easy to get wrong" and "how bad" did not help. 20 rows of context did a little better than 4.
- **Where they differ.**
  - Jev catches what a line means: a frame wait, a package override in an xcconfig, a saved field's name.
  - The heuristics catch conditions in UI code better.
  - Neither catches comments about naming or style.

`--jev` costs money too, though cents, and sends the code to TypeSafe's API.

## Read the page

A new review starts with the highest-ranked file in the folder tree. The compact overview shows the score distribution and groups nearby focus lines into stops. Click a histogram bar to change the threshold. **Full overview** opens the detailed charts, file suggestions and commits. The change's description comes next, above the files: a pull request's, with its reviewers first, or a commit's message. Your saved view and reading position carry over when you return.

**Filters** above the file tree picks files by status, kind, file type, module, source set, commit, signal and review state. Click a chip to include it or Shift-click to exclude it. The toolbar keeps navigation, search, folding, wrapping and the view switch close at hand. **Display** holds the score source when available, import and whitespace folding, invisible characters, heat, line scores and the theme. Wide windows also show shortcuts to common display settings.

### Visual overviews

Open **Visuals** from the overview or sidebar, or press `V`. The views use the visible files and work offline. Filter by path inside the dialog to narrow the results without changing the review. Select a file or a line to open it in the diff. The dialog reopens on the last visual you used.

- **Folders** sizes tiles by added and deleted lines. Warmer tiles have a larger share of lines at or above the current focus threshold. Select a folder to zoom in and use the breadcrumb to go back. The ranked list includes files without line edits.
- **Moves** connects the old and new locations of likely moves. Wider bands represent more matched lines. Select a band to compare the lines and jump to either end. When both kinds exist, switch between moves across files and moves within a file. A path can match either end of a move.
- **File strips** shows the old file above the new one. Each segment shows the highest score in that part of the file. Click near a change to open it, or focus a strip and press Enter to jump to its highest-scoring edit. Without full source, a strip ends at the last diff hunk.
- **Timeline** lists commits oldest first. Compare files touched and added lines still present in the diff, each scaled to its own maximum. Select a commit to explore its files. The counts reflect the current diff and can differ from the original commit totals.
- **API surface** compares likely public declarations by file and name. Filter to added, modified or removed declarations, or select a file to see its signatures. This is a heuristic for JavaScript, TypeScript, Go, Kotlin, Swift, Rust, Python, Java, C# and PHP. C uses complete declaration snapshots where available. It can miss re-exports, scope, overloads and edits outside the captured hunks. It skips tests and generated files.

The available views depend on the data in the review. For example, a patch without commit history has no timeline.

### Change map

With two or more files visible, open **Change map** in the sidebar or press `M`. Arrows run from a file to one it may use. Green marks a new reference, dashed red a removed one and grey an existing one. Hover over a file or focus it with Tab to see its direct connections and the matching import or name. Click a file or press Enter to open its diff. The sidebar keeps a small map for jumping between files. Use the minus button to hide it.

Under **Boundaries**, choose **Module** or **Language** to group files into labeled regions. Thicker arrows cross a boundary. The footer counts those links and shows the count for a single file when you hover or focus it. Modules match the sidebar’s Module filter. Languages use the report’s detection, so `.ts` and `.tsx` share a TypeScript region. Each option appears when the map contains at least two groups. Choose **Off** to return to the original layout.

The map uses the source already in the report and works offline. It matches relative imports in JavaScript and TypeScript, Xcode project paths and unambiguous declarations and calls in languages such as Swift, Kotlin and Go. These are possible references. Missing context, aliases and repeated names can hide or misidentify links. Files without a match stay on the map. The map shows up to 200 files and 800 links at a time. Use **Filter map by path** to narrow the diagram without changing the diff.

### Track a review

Use the flag in a file header or press `l` to save a file for **Review later**. Flagging a viewed file reopens it. Marking it viewed clears the flag. Choose **Review later** in Filters to see just those files. Progress always counts the whole report, even while a filter or **Hide viewed** is on.

Press `r` to mark the current file viewed. It visits the next unviewed file in the filtered list, wrapping to earlier files and leaving flagged files for last. **Summary** in the sidebar lists the files saved for later and links to unanswered questions, drafts and notes. Finishing the current list with `r` opens that summary. It shows what remains across the whole report, including hidden files.

For a served branch, range or pull request backed by a local Git clone, **Save review point** in Summary records the current commit. Marking the last file viewed in the page or posting a GitHub review also saves it. On a later revision, **Changes since last review** compares the two Git trees directly, including changes reverted since then. It uses the same command-line file filters and local heuristic scores. The comparison has its own notes and progress. **Back to full review** returns to the original page. Saving a point never posts a review. Standalone HTML, worktree, staged and patch-only reports have no Git comparison.

### Diff controls

- **Analysis.** In a served Git review, open Analysis in the sidebar to compare behavior in Go, Kotlin, Swift, JavaScript, TypeScript and React or inspect [permission changes](#permission-changes). Click a file and line to jump to the edit. Removed statements link to the old side. Filter by kind and choose **Show in diff** to step through the matches with `n` and `N`. Press `x` to clear the lens.
- **Score.** The source of the scores: Auto (AI where scored), AI, Heuristics, or Blend (65% AI, 35% heuristics).
- **Focus ≥.** The focus threshold.
- **Fold quiet.** Folds the lines below the threshold, and leaves out hunks with no line at or above it.
- **Hide imports.** Folds each run of import lines into one row, and leaves out hunks that change only imports. It knows the imports of about 70 languages: Kotlin, Swift, Java, TypeScript, Go, Python and Rust, Elixir, Haskell, Clojure, OCaml, F#, Julia, Zig and Perl, Bazel's `load`, shell's `source`, and more. That includes imports over several lines, such as Go's `import ( … )` blocks and Clojure's `(:require …)`.
- **Heat.** Shows importance as a strip beside the lines, as a tint on them, or not at all.
- **Unified / Split.**

Expand **What if** to see how an expression changes in isolation. These previews use no AI and run no project code.

**Static analysis** lists permission changes first, followed by direct edits with examples, other direct edits and likely changes. A file's findings sit together under its path. Confidence describes the evidence for the edit, and shows as a tag when the list mixes levels. A direct change can still be intentional or unreachable at runtime.

- **Direct** means the expressions or declarations show the change. A boundary example can show exactly which input flips the comparison.
- **Likely** means the syntax supports an interpretation, such as a removed early exit or a change to an access predicate. The finding explains the inference.
- **Include speculative** reveals weaker matches, such as an unverified error result or a check that may have moved into a helper. The default count and **Show in diff** leave those matches out. If only speculative matches exist, the sidebar says so.

The comparison recognizes some equivalent rewrites, including early exits joined into one condition, a Go entry guard inverted around the whole function body and a Kotlin null check replaced by a safe call with the same member and literal fallback. When a Go caller drops both a result and its adjacent error check, one finding keeps the trace anchored at the call. These checks use the captured file and can miss refactors across files or ambiguous declarations.

| Edit | What Analysis shows |
|---|---|
| Integer comparison | Try values on either side of the limit or type your own. Changing `total >= 100` to `total > 100` flips the result at 100. |
| Boolean AND changed to OR or vice versa | A truth table highlights which combinations of two Boolean inputs change the result. |
| JavaScript expression | Compare a change between `??` and `\|\|` for zero, false or an empty string. See a concrete coercion example when strict equality changes, or the result of reading a property after an optional chain is removed. |
| Async call | Inspect a dropped `await` or an awaited call that moved outside a local catch. The preview assumes the call returns a promise. |
| TypeScript declaration | Inspect newly required properties, optional parameters becoming required and changes to simple property types or type aliases. |
| React hook | Check whether a removed dependency is still read by an effect, memo or callback. Compare a removed cleanup return, a missing dependency array or a changed literal initial state. |
| JSX condition | Inspect a component that is no longer gated by its original inline condition. |
| Removed test assertion | Jump to a missing assertion when the matched function in a test file contains fewer recognized assertions. Equivalent checks may exist elsewhere. |
| Changed Swift or Kotlin default | Compare simple literal defaults. In **Blast radius**, see possible calls that omit the parameter when the argument labels are clear. |
| Removed Swift or Kotlin fallback, or newly forced access | See what happens when the receiver or optional value is missing. |
| Removed early exit | Inspect simple Go, Swift and Kotlin null checks, including Swift optional bindings and Kotlin `requireNotNull` or `?: return`. The local preview points out a remaining member access when it can identify one. |
| Changed access decision | A removed early exit, a changed Boolean return or a changed AND/OR condition can affect access. The analyzer uses names such as `canEdit` and `hasPermission` to identify possible decisions. |
| New external input | Find a newly introduced read in an existing function. The trace names the source and omits the literal request key. |
| Changed error handling | Inspect a removed Go error check, a Go result renamed from an error-like variable to `_`, a Swift `try?` changed to `try` or `try!`, or a Swift or Kotlin catch that stops rethrowing or loses its returning handler. |
| Changed return type | Compare simple explicit result types, including a result becoming optional. Inspect callers that return, use or discard it. |

#### C and firmware

Open **C & firmware** in the sidebar of a locally served review. Compare both
revisions, follow a macro to its uses or select a translation unit for a
sandboxed Clang check. **Builds** lists pinned artifacts, **Changes** compares
memory, symbols and findings, and **History** follows a metric across compatible
builds. In connected pull requests, the page looks for GitHub Actions artifacts
named `review-firmware-*` and native firmware build folders after the diff
opens. Use `--no-gh` to skip discovery. Open **Builds → Import local history**
to read an existing binary analysis catalog. The diff labels new functions
and shows recorded tests and runtime diagnostics for the exact revision.
**Tests** reads existing LCOV execution counts for changed lines, functions
and branches. **Changes** ranks symbol growth and shrinkage by byte count.
Set `REVIEW_LENS_FIRMWARE` to a separate local folder for captures, analyzer
summaries, public verification keys and target budgets. See [the C and firmware guide](https://github.com/everlof/diffbun/blob/main/docs/c-firmware-roadmap.md)
for the producer format, examples and coverage limits.

#### Follow a symbol

In a locally served Git review, **Cmd-click** (Mac) or **Ctrl-click** (Windows and Linux) a name on either side of the diff. **F12** opens a searchable list of names on the selected line or in the current file's edits. Type to filter and use the arrow keys and Enter to pick a name. You can also use **Inspect symbols** in a file header or under **Blast radius**. This works even when the file has no findings.

The inspector opens below the diff so you can keep reviewing. Its preview shows the declaration, including unchanged files. **Callers** shows who invokes it, **Callees** shows which local declarations it calls, and **References** shows other uses such as passing a callback. Click a name in the preview to follow it, or select a file and line to peek at a call site alongside the same results. Hover a filename for its full path. The expand button gives the code more room.

Use **Alt+Left** and **Alt+Right** to move through your history. **Show in diff** jumps to a diff row. Escape closes the inspector.

- JS, JSX, TS and TSX use the bundled TypeScript language service for inferred types, local imports, re-exports and references. **Implementations** finds local implementations of an interface or abstract member. **Prop flow** follows direct React prop reads and forwarding through named components for up to four hops. Spreads, dynamic calls and transformed values can break a trace. The worker uses local source and standard library declarations. It ignores project configuration, dependencies and plugins, so project aliases and external types can be unresolved.
- C uses a bounded parser shared with **API surface** and the **Change map**. Follow functions and prototypes, macros, typedefs, record fields, enums and callback declarations on either side. **Function references** includes callback assignments; **Indirect calls** stays separate from direct callers. File-local `static` functions stay separate. Project headers are found from quoted relative paths, exact repository paths or a unique include suffix, including angle-bracket includes. Ambiguous headers and conditional definitions stay unresolved. **C syntax** does not establish receiver types, macro expansion, target configuration or ABI compatibility.
- Kotlin and Swift first show possible matches using enclosing functions, receiver names, simple type annotations and argument lists. For a call like `store.record { record in … }`, the inspector separates the method from the closure parameter. Overloads can produce several candidates.
- In a committed Swift review on macOS, choose **Check Swift types** to resolve overloads and see inferred types for values and closure parameters. When Swift identifies a local type, open **Types** to follow its declaration. **Swift compiler** means the selected declaration matched by compiler identity. **Possible matches** means navigation still relies on syntax, even if Swift inferred the value’s type. Dynamic dispatch can still change the runtime target.
- The Swift check uses the selected revision, including the old side of a deletion or rename. It checks up to 16 Swift files and 256 KiB from that folder as a standalone module in the macOS sandbox. Confirmed callers and callees cover that folder only. The inspector and **Blast radius** share cached checks by folder and revision. If the folder needs build settings, other modules, macros or conditional compilation, or the installed compiler lacks JSON tree support, the syntax preview stays available.
- The first lookup starts a browser worker. It reads one language family on the selected side of the review, up to 200 files, 512 KiB per file and 4 MiB total. The inspector marks partial snapshots and shows up to 60 results per group. Staged and worktree changes use captured buffers on the new side. Switching sides replaces the snapshot. Closing the inspector keeps the worker warm for 90 seconds. No project code runs.

#### Review context

Local reviews offer more detail on demand. These lookups and runs are unavailable when sharing through `--serve-origin`.

- **Web references** in **Blast radius** connect JS, JSX, TS and TSX files, including the `.mjs`, `.cjs`, `.mts` and `.cts` module variants. When a property becomes required in a TypeScript interface, the lookup follows explicit parameter types to components, then shows JSX sites that may omit that prop. A spread suppresses the omission claim. This initial lookup uses names, syntax and direct relative imports. Open **Inspect symbols** for the TypeScript language service.
- **Blast radius** finds possible calls and tests in the reviewed revision, including unchanged files. Name and receiver matches appear first. A type check can then mark a call **Confirmed** when it resolves to the edited declaration, rule out calls to other declarations, and leave uncertain matches as **Possible**. A confirmed reference describes static binding. Runtime dispatch and whether the changed line actually runs can still depend on the input. The initial search checks up to 200 candidate files and 16 MiB, showing up to 12 call sites and 12 tests per function. Worktree and staged reviews use only captured changed files.
- When a caller supplies a literal input, **Blast radius** can flag an explicit `nil` or `null`, or show that the edited comparison flips for that number. This describes the call site and the predicate in isolation. A reassignment or an earlier exit can change what reaches the line.
- **Trace callers** follows up to two more levels of callers and tests, showing up to 24 possible paths. These paths use names and enclosing functions. Only individual direct calls can carry a type confirmation.
- On a removed null check or newly forced access involving a parameter, open **Trace nil value** or **Trace null value**. Follow a missing argument through local assignments, simple branches, direct calls and return values to the exact access in the current revision. The trace can point to an early return or replacement value. If it finds no caller supplying that value, it tries a separate hypothetical input and labels it. Each step includes a file and line. You can jump to steps inside the diff.
- Go traces use static type information for pointer field access and explicit dereferences. Swift and Kotlin traces use forced member access and tentative, uniquely named calls within the same folder and scope. Tracing searches up to three caller levels and shows up to four paths. Unknown conditions, loops, dynamic dispatch and unsupported expressions can stop a trace. A path describes what the captured code permits. It cannot establish runtime reachability or prove the absence of other paths. The analysis runs locally on demand, without executing project code.
- Use **Trace decision** to follow a changed Boolean result through callers to a branch. For a removed authorization check, the trace shows the call chain, simple Boolean arguments and the statement near the deletion. The application may have other access checks.
- Use **Trace external input** to follow a read through assignments, direct calls and returns. Recognized spellings include Go `os.Args`, `FormValue`, `PostFormValue`, `Header.Get` and `URL.Query().Get`, Swift `CommandLine.arguments`, Swift and Kotlin `readLine()`, Kotlin `readln()` and Android `intent.getStringExtra`. A spelling suggests a possible source. The trace cannot determine whether data is trusted or fully validated.
- Use **Trace error** to see where a returned error is checked, forwarded or discarded, or where a thrown error might encounter a catch, a trap or an optional result. Go result-discard findings use the old variable name as a hint. The trace can confirm a declared final `error` result for a resolved local function.
- These three traces share the local value model. They follow simple uses to a branch, reassignment, return or unsupported operation and show up to four paths. A missing match leaves the outcome open. No project code runs and no external compiler is launched for these traces.
- Open **Changes since last review** and expand **Behavior since last review** in **Analysis**. The comparison matches findings by declaration and expression against the same base. It separates introduced, unchanged, changed and resolved findings. **Expanded** means a wider set of integer inputs now differs from the base. An unmatched finding needs review unless the original expression returned. Edited files without detected changes count separately. The comparison checks up to 200 paths and 24 MiB of source, skipping additions, deletions and renames.
- **File history** shows the last three changes to this path within 300 first-parent commits ending at the base. A related file outside the diff appears when it changed alongside this file in at least 80% of five or more edits and at least twice as often as usual. These counts exclude commits touching more than 60 files.
- **Run both versions** runs the suggested inputs and your typed value in the macOS sandbox, then saves the return values in a thread. This first runner needs Swift and two Git commits. It accepts a file containing one standalone Swift function such as `func fee(_ total: Int) -> Int { return total >= 100 ? 0 : 5 }`. It supports a simple comparison returning `Bool` or a choice between two integer literals. **Run at the new head** rechecks the source and tries the saved inputs again.

Type checks start only when inspecting callers. They use no AI, run no project code and share results across findings in the served review.

- **Go** checks automatically when you expand **Blast radius**. The built-in Go type checker reads the edited and candidate packages in memory, up to 160 files and 4 MiB. It uses host build constraints and local module declarations. It never downloads dependencies. Missing imports and unsupported build configurations can leave partial results. A call through an interface stays possible.
- **Swift** offers **Check Swift types** for committed revisions on macOS with the sandbox and compiler available. This checks up to 16 Swift files and 256 KiB from the declaration's folder together as a standalone module. The compiler can identify a caller even when the receiver has a different name, and confirm that it uses a changed default. The check needs a compiler supporting JSON syntax trees. Folders requiring project configuration, other modules, macros or conditional compilation can fall back to name matches.
- **Kotlin** uses name and receiver matches. Aliases, overloads and indirect calls can lead to missing or unrelated matches in any language.

Use **Save review point** in the review summary before the next push. **Changes since last review** has its own Analysis panel comparing that saved revision with the current one. It can show a reverted condition even when the file has disappeared from the main diff.

The page requests analysis after it draws the diff. Tabs of the same served review share one result. Go uses its syntax tree. Kotlin and Swift use a token scanner. Analysis matches simple expressions within the same uniquely identified function, even when the edited lines move. Outside functions it needs a paired edit. These source checks skip ambiguous matches, added and deleted files, generated files and unsupported syntax. Saved HTML and patch-only reviews have no Analysis button.

The web adapter uses the TSX grammar (its license is `internal/analysis/tsx.LICENSE`) in [treesitter-go](https://github.com/dcosson/treesitter-go) with an offline, pure-Go build. It reads no project configuration and runs no application code. It skips partial trees, ambiguous syntax such as some angle-bracket assertions in plain TypeScript, inputs over 1 MiB and parses that exceed the time or tree limits. React checks focus on named functions and components with inline callbacks and explicit dependency lists. Dynamic lists and ambiguous repeated hooks can leave changes unreported.

Run `go test . ./internal/analysis -run '^TestWeb' -bench '^Benchmark(WebIndex|WarmWebReview120)$' -benchmem` to check the synthetic web cases, time a 100-component file and compare 120 cached TSX file pairs.

Committed files reuse parsed facts by repository, language and Git blob ID under `~/.cache/review-lens/analysis/` (or `REVIEW_LENS_CACHE/analysis/`). These private files may contain identifiers, literal values, assertion text and permission declarations. Editor and staged contents stay out of this cache. Local commit reviews with source findings also build a caller index in the background. New revisions reuse the call names of unchanged blobs, including renames. A build handles up to 64 MiB of new source and can resume on the next review. While the index is unavailable, **Blast radius** uses a bounded Git search. You can delete the analysis cache to rebuild it.

### Permission changes

In a local served Git review, **Permissions** appears in the header when a declaration changes. Open it for before and after evidence, file by file: each change has a link to its edited line, and each file its **File history**. A caveat that several changes share is said once, at the top. Files with high-risk findings come first. Use **Show in diff** to visit those changes or **Changes since last review** to compare against your saved point. These checks cover files added or deleted in the review as well as edited files.

Open **Who gained access?** to see example requests that changed. Choose an identity and edit the operation, resource and any condition values. **Compare access** checks both captured revisions. The numbered evidence follows the identity through its attachments to the matching grant or deny. Select a line in the diff to inspect it. Each example is a sample, so an unchanged example does not prove equivalence. The IAM example search also tries mixed condition values and overlapping resource patterns. It shows a gain or loss only after comparing the same request against both modeled scopes.

Choose **Protect No grant**, **Protect Allowed** or another known result to save an expectation from either side. **Protected behavior** rechecks it in subsequent local reviews of the same repository, including committed reviews that leave the policy unchanged. A missing policy, unavailable snapshot or unresolved decision shows **Needs review**. A changed decision shows the expected and observed results with the available evidence. Use **Stop checking** to remove a saved request.

Each repository can have up to 64 checks. The saved identity, operation, resource, context values and expected result are stored as owner-readable, unencrypted JSON in `~/.cache/review-lens/reviews/protected-…/` or the corresponding `REVIEW_LENS_CACHE` directory. Use synthetic values for sensitive requests. Ordinary simulations do not save the request. Saved checks stay off shared links.

- **Allowed** means the modeled scope contains a matching grant. **Denied** identifies an explicit deny. **No grant** means no matching grant was found in that scope. **Unknown** marks incomplete evidence, unsupported expressions or missing required context.
- IAM comparisons combine statements in one document or template and give matching explicit denies priority. GitHub Actions compares requested token permissions. Firebase compares simple callers at a declared path. The model cannot validate whether a provider accepts an operation on a given resource.
- Kubernetes comparisons link roles and bindings in the same folder. On demand, a committed review also checks up to 96 unchanged sibling manifests totaling 4 MiB. Resources use `namespace/group/resource`, such as `demo/core/pods`. Role assignments in other providers show **Assigned** for a matching role and scope.
- In **Changes since last review**, the panel compares high-risk declarations at both pushes against the same base. It marks introduced, resolved, unchanged and changed risks. **Expanded** means the comparison could establish a further widening of a supported IAM statement. Ambiguous changes can remain unknown.

| Format | What to look for |
|---|---|
| Standalone AWS IAM JSON | Compare grants and explicit denies, trust principals, [Action](https://docs.aws.amazon.com/IAM/latest/UserGuide/reference_policies_elements_action.html) and [NotAction](https://docs.aws.amazon.com/IAM/latest/UserGuide/reference_policies_elements_notaction.html), resource patterns and [conditions](https://docs.aws.amazon.com/IAM/latest/UserGuide/reference_policies_elements_condition_operators.html). Try a literal action or resource to see which patterns match in each revision. A match in a Deny statement can restrict access. |
| CloudFormation and SAM, YAML or JSON | Review IAM policies, role trust, [permissions boundaries](https://docs.aws.amazon.com/IAM/latest/UserGuide/access_policies_boundaries.html), [Lambda invocation permissions](https://docs.aws.amazon.com/AWSCloudFormation/latest/TemplateReference/aws-resource-lambda-permission.html), S3 bucket policies, SNS topic policies, SQS queue policies and KMS key policies. Follow local managed policies through groups to users and through execution roles to functions. Simple `Ref`, `GetAtt` and `Sub` expressions stay symbolic. Compare inline and named [SAM function policies](https://docs.aws.amazon.com/serverless-application-model/latest/developerguide/sam-resource-function.html#sam-function-policies). |
| Firestore and Storage `.rules`, Realtime Database JSON | Compare an operation and path, including changes inside simple [helper functions](https://firebase.google.com/docs/firestore/security/rules-conditions#custom_functions) in `.rules` files. For true, false, authentication and path UID checks, compare signed-out and signed-in callers. A “No grant” result applies only to this rule. [Other matching rules](https://firebase.google.com/docs/firestore/security/rules-structure#overlapping_match_statements) can grant access. |
| GitHub Actions | Compare workflow and job [token permissions](https://docs.github.com/en/actions/reference/workflows-and-actions/workflow-syntax#permissions), including `read-all` and `write-all`. See which jobs inherit a workflow setting and whether removing a job override introduces a write request. A job that is added or deleted is named so, with the scopes it requests or gave up. Repository defaults stay unknown. |
| Android and Apple | Manifest permission requests, XML entitlement values and the presence of privacy usage descriptions in `Info.plist`. These declarations alone cannot establish a device grant. |
| Browser extensions | Required and optional permission and host lists in extension manifest JSON. |
| [Kubernetes RBAC](https://kubernetes.io/docs/reference/access-authn-authz/rbac/) | Roles, ClusterRoles, bindings, subjects and namespace scope in JSON and YAML, including multi-document YAML. Aggregation and resource-name restrictions need manual review. |
| [Terraform](https://developer.hashicorp.com/terraform/language/syntax/json) and [OpenTofu](https://opentofu.org/docs/language/syntax/json/) | Literal IAM policy attachments for AWS roles, users and groups, Google project bindings and members, bucket members and Azure role assignments. Supports simple resource blocks and JSON. Modules, interpolated values and deployment plans are outside the comparison. |
| [Google Cloud IAM](https://cloud.google.com/iam/docs/policies) and [Azure RBAC](https://learn.microsoft.com/en-us/azure/role-based-access-control/role-assignments) | Direct allow-policy bindings and literal ARM role assignments. Conditional or computed assignments may be incomplete. |
| PostgreSQL | Compare simple table [GRANT](https://www.postgresql.org/docs/current/sql-grant.html) and REVOKE declarations and [row security](https://www.postgresql.org/docs/current/ddl-rowsecurity.html) settings and policies. Quoted and procedural SQL may be skipped. Migration order and live row access are outside the simulator. |

For example, widening an S3 resource from `images/*` to `images*` can include a sibling prefix. Enter a resource ending in `images-extra/item` under the same bucket to see the difference. For a [Lambda qualifier](https://docs.aws.amazon.com/lambda/latest/dg/lambda-api-permissions-ref.html) change from `FunctionName:*` to `FunctionName*`, the review compares an unqualified target, an alias, a version and a different name with the same prefix.

The checks run locally after the first paint without AI, provider credentials or project execution. They compare declarations. [Effective access](https://docs.aws.amazon.com/IAM/latest/UserGuide/reference_policies_evaluation-logic.html) also depends on other policies, deployment settings and runtime context. Review Lens compares wildcard sets within a fixed work budget and recognizes changes to common condition operators, keys and values. It cannot resolve external policies or evaluate arbitrary expressions.

Open **Permission checks incomplete** to see why checks stopped and jump to each file in the diff. An unsupported IAM statement, such as a conditional resource or `NotResource`, can leave other statements in the same file available for comparison. Invalid documents and YAML aliases can prevent the entire file from being checked.

The permission pass reads up to 128 candidate files and 8 MiB total, with at most 512 KiB per side and 2,048 declarations per snapshot. Analysis shows up to 500 findings across permissions and code. Policy evidence may include unchanged context, so permission checks stay off shared links.

The rail on the right shows focus lines across the whole change. Click a line number to write a note, and Shift-click another to take in a range. Notes go with their lines when new commits move them, and export as Markdown. Served, the same box asks the agent or drafts a comment: see [Ask at a line](#ask-at-a-line). Notes, flags, viewed files, filters and the reading position are kept in the browser for each change. On a served page, notes, flags and viewed files are kept with the change too, so they come back at another address or in another browser, together with what you did there. How you like the page, such as its theme, the side by side view, wrapping and whether the chat is open, goes with you to every change served on this computer.

| Key | Action |
|---|---|
| `j` / `k` | next / previous file |
| `n` / `N` | next / previous focus stop |
| `r` | mark viewed and go to the next unviewed file |
| `l` | toggle Review later for the current file |
| `o` / `O` | collapse or expand the file / all files |
| `m` | note on the selected line |
| `/` | search the code (`/regex/` for a regex) |
| `p` | filter files by path |
| `F` | the Filters box |
| `X` | clear all filters and the code search |
| `[` / `]` | focus threshold down / up |
| `a` | score source |
| `f` | fold quiet lines |
| `i` | hide imports |
| `h` | heat: strip, lines or off |
| `s` | unified / split |
| `w` | wrap lines |
| `#` | show scores |
| `t` | theme |
| `g` | back to the top |
| `x` | hide the marked lines; the chat keeps them |
| `V` / `M` | the visual overviews / the change map |
| `F12` | inspect the names on the selected line |
| `c` | the chat; on a saved page, what to paste to an agent |
| `?` | all keys |

## Serve it with a chat

```
review-lens --pr 717 --serve
```

`--serve` writes the page as usual, then serves it at the change's own address until Ctrl-C, the end of its terminal or `review-lens stop`. That's a port from 7717 to 7816 that stays the same each time the change is served, unless another program has taken it; `--port` picks one. The served page has a chat beside the diff. Where the chat would cover the diff, it starts closed. Click **Chat** or press `c` to open it. The file on disk works on its own, and its chat isn't live.

### Bring in any agent

Any agent with a shell on this computer can take part: Claude Code, Codex or another. Tell it, for example:

```
Run `review-lens mobile-app#717` and go through it with me in its chat.
```

Run by an agent, review-lens serves the page with its chat and opens it in the browser, where a terminal would only open the page. It returns at once, and the page stays served:
- **With the agent's review-lens MCP server**, the review opens in that server, as if the agent had called its `open` tool. The agent answers with its MCP tools, and the server stops when the agent's session ends. Each MCP server lists itself in `~/.cache/review-lens/mcp/`, readable only by its owner. The command picks the one whose parent process, the agent, is its own nearest ancestor.
- **Without one**, it serves the page from a process of its own, and prints the commands for its chat. That server stops after 30 minutes with no page open and no agent listening, or with `review-lens stop`.

It knows an agent by what agents set in their commands' environment: `CLAUDECODE` or `AI_AGENT` for Claude Code, `CODEX_THREAD_ID` for Codex. `REVIEW_LENS_AGENT=1` or `0` decides instead. With `--no-open`, `--estimate` or a patch on stdin, an agent gets what a script gets.

`--serve` prints the page's address and the commands for its chat, and `wait` prints the next steps with each message. While the chat is closed, its button counts the messages you haven't seen. When no agent is in the chat, the chat shows what to paste to one, with **Copy the prompt**. An agent that opened the page gets three minutes to join before it does:
- **Served page.** The prompt joins this server's chat.
- **Saved page.** The prompt serves the same change with its chat and opens it. The notes and viewed files kept with the change come back, and the page looks as you last had a served one.

The prompts name the server by its port, `--session 7717`, so they reach the right page when several are served. `--session` takes the port, the page's address or a session file. Without it, the commands use the page served last, and `status` names the others.

The agent answers the chat with these commands:

| Command | What it does |
|---|---|
| `review-lens wait` | waits until the reader writes, then prints it with where they are on the page. Run it in the background, or with `--timeout 100` and again when it times out. `--timeout 0` only looks. When the page is made again meanwhile, it goes on there |
| `review-lens say "…"` | writes in the chat, in Markdown. `` `File.kt:42` `` becomes a link to that line |
| `review-lens do '<JSON>'` | runs page commands: one JSON object or a list |
| `review-lens lines --match '/"[^"]{3,}"/' --path '*.kt'` | lists changed lines with their scores |
| `review-lens state`, `files`, `notes`, `history` | what the page shows, the reader's notes, the chat so far |
| `review-lens find "user-facing strings"` | has Jev check every changed line and mark the ones that fit |
| `review-lens commands` | every page command |
| `review-lens threads`, `thread t3` | the threads at lines, and one in full |
| `review-lens reply t3 "…" --evidence '[…]'` | answers in a thread, with each claim's evidence |
| `review-lens draft t3 "…"` | drafts the reader's comment; `--path` and `--line` start a thread |
| `review-lens run t3 --file PATH=LOCAL -- COMMAND` | runs code at the base and the head, sandboxed, and records it |
| `review-lens status`, `stop` | the server's state; stop it |

The page commands cover:
- **Settings and filters:** `set` changes any setting and `filter` picks files.
- **Moving and writing:** `search`, `goto`, `note` and `viewed` act as their names say.
- **Anything else:** `css` and `js`.
- **Marking lines:** `lens` marks lines as a named set. Each set gets a card in the chat. The reader switches between sets with the cards or the picker in the purple bar, and the agent with `showLens`.

Every change shows in the chat. Its Undo button puts back the settings, filters, search, marks and styles that it changed, and leaves what the reader changed since.

Jev joins the chat when `TYPESAFE_API_KEY` is set where the server runs. In Auto, Jev reads each message first:
- requests to show or hide files, change the view, go somewhere or reset become page changes at once;
- "show me the null checks" makes Jev check every changed line in the files shown and mark the ones that fit;
- anything else goes to the agent.

The server binds only to 127.0.0.1 and accepts local addresses by default:
- The page needs a token embedded in it.
- The agent commands need a second token, from the session file in `~/.cache/review-lens/serve/`, which only its owner can read.
- Other sites' requests are refused, and the page can't be framed.

### Ask at a line

On a served page, clicking a line number opens one box for everything you can do there. Shift-click a second line
number to take in a range, such as a whole function.
- **Note** keeps a note for yourself, which isn't posted (⌘Enter).
- **Ask AI** asks the agent about those lines (⌘⇧Enter). It answers in a thread at the lines. Buttons offer common
  what-ifs: a null, a second call, a cancellation halfway, an empty list, a throw.
- **Write it for me** has the agent write a review comment from your rough words, as a draft you edit (⌥⌘Enter).
- **Comment** drafts a comment for your GitHub review. A thread has one draft, so what you add goes after it.

What you write in a thread waits there while you look elsewhere, and after a reload: **Go on writing…** brings it back.

Every entry in a thread can be asked about in turn: a reviewer's comment ("is this comment right?"), the agent's
answer ("are you sure? run it") or an experiment. The agent gets the entry with the code around it. Each entry shows
who wrote it, and the pull request's author and you are marked as such.

The header's buttons are the overview: **Review** for your drafts, **Threads** for every thread and **Notes** for your
own notes. **Threads** filters them by what they wait for: the author, the agent, a draft, an experiment, or nothing
since they were resolved. **Only threads in the diff** hides the files without one and folds the other rows, and `n`
and `N` step from thread to thread.

**Experiments.** When running code would settle a question, the agent asks review-lens to run a command at the
change's base and its head:
- Each run happens in a checkout of its own at that commit. Checkouts are shared clones in
  `~/.cache/review-lens/sandboxes/`, so they add nothing to your repository, and they're kept between runs so build
  caches survive, until two weeks go by without a run. Staged and uncommitted changes run as a commit made of them
  that no branch points to. Git LFS files that your clone hasn't fetched stay pointers, and the run says so.
- On macOS each run is sandboxed. It may write only to its checkout, temporary folders and build tools' caches, but
  not to the programs and settings of yours among those, such as `~/.cargo/bin` and `~/.gradle/gradle.properties`.
  It can't read credentials such as `~/.ssh` or gh's token, nor what review-lens keeps, and its environment has no
  tokens. It can't use review-lens's pages, your ssh agent, Docker or your other apps, and it reaches no other computer
  unless the agent turns the network on for that experiment. What a run started ends with it. Gradle runs without its
  daemon, since one of yours would build outside the sandbox.
- macOS doesn't start a sandbox inside another, so `swift build` and `swift test` need `--disable-sandbox` in a run.
- On other systems there is no sandbox. A run has a checkout of its own and an environment without tokens, and can
  otherwise do what you can. The thread says which it was.
- The agent picks the project's type check, an existing test, or a harness it writes. A harness can write the inputs
  it tried and what came of them to `$REVIEW_LENS_RESULT` as JSON, `{"cases": [{"name", "input", "output", "error",
  "trace"}]}`. The thread shows them at the base beside the head, with the output, the exit code and what the
  harness assumed. Cases are matched by name and input. Different return values or errors are highlighted even when both commands exit successfully. Missing or ambiguous cases make the comparison incomplete.
- Every answer marks each claim as **Ran**, **Reasoned** or **Assumed**. A claim counts as run only when it cites a
  run of the thread that review-lens recorded. An answer without evidence shows as reasoning only.
- **Run again** runs the newest attempt at the head again. After the author pushes a fix, **Read GitHub again**:
  the thread says **Run it again**, and the run goes to the pull request's newest head, which review-lens fetches
  into the clone when it isn't there yet. Then the thread says **Fix verified**, **Still fails** or **Result
  changed**. That's separate from GitHub's **Outdated**, which only means the lines moved.

**The pull request's conversation.** A served pull request reads its conversation on GitHub through gh:
- Review threads appear at their lines, marked resolved or outdated. Resolved ones start folded, and outdated ones
  sit above their file's rows with the code the comment saw.
- **Reviewers**, above the files, has a row for each person who reviewed the pull request: whether they approved or
  requested changes, the start of what they said, and their open threads. Click the words to read all of it in the
  conversation, or the threads to list them. A verdict given before the newest commits is **on an older version**. The
  last row says whose review it still waits for, and the foot of the card whether the pull request can be merged.
- **Conversation**, below them, opens with who opened the pull request, whom it's assigned to, its labels and its
  description, as they are on GitHub now. The comments and reviews on the pull request as a whole follow, and you can
  ask the agent about any of them. A long description shows its start, with **Show all**. Pictures are links that open
  on GitHub, since the page loads nothing from elsewhere. **Hide** folds the card, and it stays folded. **Read GitHub
  again** reads all of it again.
- Each thread says whether it waits for the author, the author answered, or the author says it's fixed.
- The top bar says how the checks on the page's commit went, such as **Checks passed** or **2 checks failed**. Click it
  for the list: what failed comes first, and each check links to its details. A job that ran again counts by its newest
  run. The page reads the checks again every few minutes, and more often while some are running.

**Posting.** **Review** in the header shows every draft: new comments at lines, replies in GitHub's threads, and
suggestions as the lines they replace. Add a summary, pick Comment, Approve or Request changes, and post them as one
review. On somebody else's open pull request the button is there without a draft too, so you can approve what needs no
comment. The dialog shows exactly what is posted, and the server checks that each draft is still that. Your summary stays
until you post, also when you close the dialog. A comment whose lines a later commit changed can't be ticked: its line
number is other code now. When you already have a pending review on GitHub, its comments go out with this one. A reply
can resolve its thread. The agent drafts but can't post.

**Merging.** The foot of the **Reviewers** card says what stands in the way of a merge: the files that conflict, a
missing approval, requested changes, threads to resolve or checks that have to pass. Naming the files takes a clone,
whose branches and files stay as they are. When you may merge, **Merge** opens a dialog with the ways the repository
allows, and the title and message GitHub proposes. The server then reads the pull request once more. It refuses when
there are commits the page doesn't show, or when something new stands in the way since you looked. If you may go around
the branch's rules, the button says **Merge anyway** and the dialog names what isn't met. Resolving conflicts, updating
the branch and a merge queue are links to GitHub. You merge on the computer that serves the page, not over a shared
address, and the agent has no command for it.

Threads, experiments and drafts are kept with the change, so they come back when you open the change again: see
[Launch it again](#launch-it-again).

### Launch it again

Each change has a home in `~/.cache/review-lens/reviews/`, readable only by you. A pull request is known by its number,
so new commits keep the same home. It holds:
- the address the change is served at, and the token its page uses;
- the chat, with the messages that no agent has read yet;
- your notes, flags, viewed files and saved review point;
- the threads, with their experiments and drafts.

Launching the change again, from a terminal or by an agent, serves it at the same address:
- **A running server of the change hands over.** The new server asks it to stop, and takes its place. When the
  change is open in an agent's review-lens MCP server, a launch from a terminal updates it there instead, so the
  agent keeps the chat.
- **The tab you left open stays.** It reconnects within a second or two, and reloads only when the diff changed.
  If you closed the last tab before relaunching, the browser opens immediately. The server leaves a one-use
  `reconnect-<port>` marker in the review folder only when a tab was connected at shutdown.
- **What you did comes back.** The chat, notes, viewed files and threads are there. A file that changed since you
  viewed it says so.
- **`--port` can serve it a second time.** While the first server runs, the second one has a chat of its own. The
  notes and drafts of both are there the next time you open the change.
- **Threads follow their code.** A thread you started moves with its lines when new commits move them. When the
  lines are gone, it shows above the file's rows with the code it was about.

While a pull request's page is open, its server reads it on GitHub again every three minutes, and at once when you
open the page after a while without or press **Read GitHub again**. New comments come into their threads as they arrive.
When the author pushes, a bar offers **Update**, which serves the change again with the new commits, in place, and brings
you back to the line you were reading. **Later** puts the bar away until there are newer ones. When the update can't be
done, the page stays as it is and says why. A page served with `--serve` in a terminal asks you to run it there again
instead.

### Share a trial through ngrok

Allow the exact HTTPS address that ngrok will use, then proxy the local server:

```
review-lens --pr https://github.com/vitejs/vite/pull/16471 --serve --port 7717 \
  --serve-origin https://your-domain.ngrok.app
ngrok http http://127.0.0.1:7717 --url https://your-domain.ngrok.app --inspect=false
```

Use a domain available in your ngrok account. Run the second command in another terminal, then give your friend
the HTTPS URL. Anyone with that public URL can open the report and use its chat. `--serve-origin` allows that
address; it does not configure ngrok or expose the server itself. Stop the ngrok process to stop sharing.
For a private tailnet, the same option works with Tailscale Serve and its exact HTTPS address instead.

Your friend uses the chat in the browser. Jev runs where the server runs when `TYPESAFE_API_KEY` is supplied;
general conversation still needs an agent listening through MCP or `review-lens wait`. MCP remains local over
stdio, and the agent's HTTP commands stay local and require their separate token. Keep a separate server for the
trial, with a `--port` of its own: everyone connected to one server shares its chat and page commands.

## For agents: the MCP server

`review-lens mcp` is an MCP server on stdin and stdout. Its tools are:
- `open` makes and serves a page. It takes review-lens's arguments, such as `["--pr", "717"]`, and returns the URL. When the agent runs `review-lens` on a change in its shell, the page opens here the same way.
- `say`, `do`, `lines`, `state`, `files`, `notes`, `find`, `history` and `close` match the commands above.
- `threads`, `thread`, `reply`, `draft` and `run` work on threads, as the commands of the same names do.
- `wait` is for sessions that don't get the reader's messages pushed to them.

The reader's messages are pushed into the agent's session as channel events, `<channel source="review-lens" msg_id="12">…</channel>`, when the session loaded the server as a channel:

```
claude --dangerously-load-development-channels server:review-lens
```

Channels are a research preview of Claude Code:
- **Availability:** they need a claude.ai login or a Console API key, interactive sessions, and on Team or Enterprise plans an owner who turned them on.
- **No confirmation:** nothing tells the server whether a session took its events. Messages stay queued until the agent answers one, and `wait` returns any it never got.
- **Codex and other clients** have no channels and use `wait`.
- **Channel setup:** set `REVIEW_LENS_CHANNEL=1` when starting the MCP server in a client known to load it as a
  channel. Otherwise `wait` remains available; replies with `reply_to` identify pushed messages received without
  `wait`. Channel detection does not inspect parent process arguments.
- **Protocol:** channels don't work on MCP revision 2026-07-28. Claude Code 2.1.312 tries that revision first with `server/discover`. The server answers that it has no such method, so Claude Code falls back to `initialize` at 2025-11-25, where channels work.

## Develop

Go 1.25+ builds the runtime and runs its tests. Node.js 22+ and npm run the development tools. Browser tests and
benchmarks use Playwright with installed Chrome. Without Chrome, the tests take Playwright's own Chromium, which
`npx playwright install chromium` downloads.

```sh
./build.sh
go test -race ./...
npm ci
npm test
```

`npm run test:bench` tests the synthetic generator and benchmark tools. `npm run test:browser` checks the report
and served chat in Chrome. The tests use temporary repositories and local API substitutes; they do not call paid
providers.

`go test -run '^TestAnalysisNoiseCorpus$' -v .` checks expected findings, quiet edits, confidence and duplicate counts through the diff pipeline with cold and warm caches. Add a synthetic counterexample and a related real change when tuning a rule. Run `go test -run '^$' -bench 'Benchmark(AnalysisNoiseCorpus|WarmAnalysis120)$' -benchmem .` to time cached reviews. The curated cases test regressions and do not estimate precision on arbitrary repositories.

| File | What it holds |
|---|---|
| `main.go`, `source.go`, `git.go`, `prs.go` | the command, source resolution, Git and pull-request selection |
| `diff.go`, `metadata.go`, `sequence.go`, `diffanalysis.go`, `score.go`, `score_c.go` | parsing, file classification, modules, word changes and heuristic scores |
| `contents.go`, `page.go`, `reportdata.go`, `reportjson.go`, `icons.go` | file contents, report data and serialization, embedded assets and file icons |
| `internal/analysis/c.go`, `internal/analysis/c_changes.go`, `analysis_c.go` | Bounded C syntax, declaration comparisons and compact report facts. Source positions are physical lines and UTF-16 columns; compiler and target context remain separate. |
| `analysis_symbols.go`, `analysis_symbol_types.go`, `assets/symbols.js`, `assets/symbol-worker.js` | Local source snapshots, inspector UI and worker lookups. Set `Adapter.Inspector` to an existing worker key to share its snapshot and resolver. For a new resolver, register a function in `inspectors` that accepts the source map and returns a position lookup. A compiler-backed adapter can return `Bindings.Symbols` for the worker’s `install` hook. IDs are local to one check. Lines start at 1 and UTF-16 columns start at 0. |
| `ai.go`, `ai_http.go`, `ai_batch.go`, `jev.go`, `ai_prompts.json` | Claude and Jev requests, batching, caching and scoring |
| `server.go`, `hub.go`, `chat.go` | the local server and the reader, agent and Jev chat |
| `analysis*.go`, `internal/analysis/` | Snapshot loading, language adapters, persistent indexes and shared rules. Register an adapter in `analysis.New`. Its `Index` hook emits facts, function spans and calls from a single blob. Simple line-only adapters can use `Extract`. Optional hooks let `MayMatch` skip source reads, `Resolver` bind calls to declarations across files and `Probe` prepare a standalone program for an explicit run. Register external compiler services in `typeCompilers`. Bump the analysis cache version when stored facts change. |
| `analysis_permissions.go`, `internal/permissions/` | Add a permission format in `Detect` and `readers`. Emit a snapshot with stable keys, evidence and line numbers. Add platform-specific comparisons and examples in `Compare`. Keep effective-access assumptions within the platform and bump the permission cache version when snapshot interpretation changes. |
| `agent.go`, `mcp.go`, `protocol_help.json` | agent commands, the MCP server and command descriptions |
| `threads.go`, `agent_threads.go` | threads at lines: asks, answers with evidence, drafts, and the agent's thread tools |
| `sandbox.go` | experiments: checkouts at the base and the head, the macOS sandbox, runs and their cases |
| `github_diff.go`, `github_files.go` | a pull request read without a clone: its diff, also when it's too large for GitHub to give in one piece, and its files |
| `github_threads.go`, `github_reviewers.go`, `github_checks.go`, `github_merge.go` | the pull request's conversation, reviewers, checks and whether it can be merged, from GitHub; posting a review and merging |
| `reviews.go`, `settings.go` | each change's home and address, and the settings that follow the reader to every change |
| `assets/report.html`, `report.css`, `report.js` | the page. The data is embedded as JSON; `window.lens` runs the page commands |
| `progressive.go`, `staged.go`, `assets/loading.css`, `assets/loading.js` | the page while its change is still being read |
| `assets/markdown.js` | descriptions, comments, the chat and commit messages: Markdown and the HTML that GitHub allows in it, with every character escaped |
| `assets/change-map.js` | file references before and after the edit, graph layout and navigation |
| `assets/visual-overview.js`, `assets/visual-overview.css` | folder treemap, matched moves, file strips, commit history and API comparison |
| `assets/icons.json` | file icons: brand marks from [Simple Icons](https://simpleicons.org) (CC0), and outlines for the rest. A page carries only its own icons. The tables in `metadata.go` select icons and name extensions |
| `build.sh`, `install.sh`, `bin/review-lens` | build, install and run the standalone command |
| `bench/` | synthetic repositories, CLI and browser measurements, and `scenario.js` for browser interactions |

After changing the page:
1. Regenerate a real report.
2. Look at it in the browser in light and dark, and at phone width.
3. Serve it too, and check that the chat and the page commands still work.
4. Time it against the last commit: `node bench/bench.mjs --against HEAD` (see Speed).

### Speed

The file tree and diff mount only the rows and file cards near the viewport. A height index preserves scrolling and
direct navigation without keeping a placeholder element for every file. Measured heights replace estimates as
cards appear; open note editors and selected text stay mounted while scrolling. Sorting and searching reuse the
overview when its inputs have not changed.

Opening a PR from the terminal reuses the checkout found for the loading screen. If the PR head and the base tip
are both missing locally, one Git fetch requests both. The `--timings` file separates checkout discovery
(`pr_checkout`), GitHub metadata (`pr_lookup`) and any fetch (`pr_fetch`). The fetch time is included in `pr_local`.

Report generation overlaps independent Git reads, pipelines bounded batches of committed blobs, and asks Git
for attribution of added line ranges. A shared text scan narrows the scoring rules before their regular expressions
run. Compact rows serialize directly into one buffer shared by HTML and optional JSON output.

`--timings FILE` writes stage timings in milliseconds. A run from a terminal updates this file as each stage finishes, including `shell_ready`, `source`, `meta_ready`, `files_ready`, `initial_load`, `heuristics`, `initial_render`, `attribution` and `save`; a patch from stdin opened in the browser also records `shell_open` and `delivery`. The load breakdown includes `diff_read`, `diff_parse`, `tracked_tree`, `history_read`, `modules_filter` and `contents_read`; attribution includes cache, shortcut and blame times and `blame_calls`. Parallel stages overlap, and `blame_git_sum` adds time across concurrent Git processes, so these values need not sum to `total`.

The browser decodes full file contents as they are needed. It caches per-file summaries and navigation indexes,
keeps facet counts across sorting and grouping, and batches bulk viewed commands into one saved update and
refresh. Saved reports with inline contents still work, and JSON exports keep the same format. AI cache-key
serialization preserves existing keys.

`npm run test:browser` checks navigation, sorting, filtering, folding, notes, selection and mobile resizing in
Chrome, or in Playwright's Chromium, together with the served chat. Go tests need neither.

`bench/bench.mjs` times making a page, then opens it in Chrome and times opening it, scrolling it and using it. Its
synthetic changes are deterministic for each size. Generator 3 uses these targets; the results show the actual
diff's file and changed-line counts:

| Size | Changed file target | Line edit budget |
|---|---|---|
| S | 24 | 1,200 |
| M | 120 | 13,000 |
| L | 480 | 66,000 |
| XL | 1,600 | 150,000 |

```
node bench/bench.mjs                     # S, M and L
node bench/bench.mjs L --against HEAD    # the code now and at the last commit, by turns: what a change does
node bench/bench.mjs --save before       # keep this run, to compare with later
node bench/bench.mjs --compare before    # each value with how much it changed since that run
node bench/bench.mjs --report ~/.cache/review-lens/reports/REPO-PR-123.html   # a real page, with today's page code
go test -run '^$' -bench 'Benchmark(Core|BuildPageData|RenderPage|CacheKey)' -benchmem
```

Run `npm ci` to install the development dependencies. The browser half uses Playwright and installed Chrome, or
Playwright's own with `--browser chromium`.
`--build-only` skips the browser; `--browser-only` skips measuring report generation. Results go to
`bench/results/`, which git ignores, and synthetic repositories go to `~/.cache/review-lens/bench/`.

| Part | What it times |
|---|---|
| Making the page | source resolution, loading, heuristics, AI, data, rendering and writing, plus total command time including startup; the median of `--runs` |
| Opening | until the first view is painted: reading the page and running its script, then the first frame's work. The page's own steps break it down |
| Scrolling | each frame of 600 steps of 120 px down, then back up. Past 16.7 ms a frame is late at 60 Hz |
| Actions | from a key or a page command until the next frame is painted |

A value past its budget is red: 300 ms to open, 16.7 ms for the slowest 5% of frames, and 50 ms for an action.

To see why something is slow:
- `--profile` saves a Go CPU profile of report generation; inspect it with `go tool pprof`.
- `review-lens ... --cpu-profile cpu.prof --timings timings.json` records a CPU profile and stage timings directly.
- `--trace` saves a Chrome trace of the browser run for DevTools' Performance panel, and prints where the main thread's time went.
- `--cpu 4` makes Chrome's CPU four times slower, as on an older laptop.
- With `#perf` at the end of its address, a page traces its own steps: they show in the Performance panel as `lens:<step>`, and `lens.perf()` in the console adds them up. Pasting `bench/scenario.js` into the console and running `await lensBench()` runs the benchmark's part of it by hand.

Other work on the machine makes the numbers noisy, and a saved run may have met different conditions.
`--against` builds a git revision and alternates it with the current code, changing which runs first. Both versions
make their own report; the browser comparison draws the same data with each version's page code. The comparison
revision must contain the Go runtime and its embedded assets.

To redraw saved report data with the current frontend, use `review-lens render DATA.json -o PAGE.html`.

Measured on 2026-12-11 against `91348b8`, on a 10-core ARM64 Mac with Go 1.25.5. Five alternating runs per
size, including process startup and both HTML and JSON output:

| Changed files | Before | Optimized | Time saved |
|---|---:|---:|---:|
| 24 | 96 ms | 71 ms | 26% |
| 120 | 160 ms | 126 ms | 21% |
| 480 | 438 ms | 347 ms | 21% |
| 1,603 | 1,020 ms | 804 ms | 21% |

For the two largest reports, Git loading took 20–21% less time, scoring 14–16% less, data preparation 39–42%
less, and rendering 45% less. These measurements cover local work; they make no provider requests.
Full report JSON matched the baseline in 12 scenarios, excluding the generation timestamp.

Three alternating Chrome 159 runs on the largest report measured grouping 23% faster, line marking 16% faster,
and the viewed shortcut 20% faster. Scrolling's 95th-percentile frame was 10.6 ms down and 9.8 ms up, with no
dropped frames in the 120-frame runs. Other action results were mixed; all remained below 50 ms.

Opening results varied: the full scenario measured 9% slower opening, while seven separate alternating opens
favored the new build in every pair, with data preparation plus initialization taking 6.5% less time. No consistent
first-paint speedup is claimed; the benchmark's opening metric also includes overlapping frame time when the
frame timestamp precedes DOMContentLoaded.

An isolated two-pair Chrome probe measured marking all 1,603 files viewed at 6.6 seconds before batching and
16–18 ms afterward (about 390× faster). Unmarking all took 1.3 seconds before and 19–23 ms afterward. The
480-file report dropped from 2.1 seconds to 12 ms for marking all. These are command execution times, without
the wait for the next frame.

After the standard browser scenario and forced garbage collection, retained heap fell from 18.82 to 12.99 MB
for 480 files and from 39.48 to 26.98 MB for 1,603 files (31–32% less). Reading every deferred file afterward
brought the heap within 0.2% of baseline. All decoded contents matched their JSON exports.

Reproduce the full pipeline comparison with
`node bench/bench.mjs S M L XL --build-only --against 91348b8 --runs 5`, and the browser comparison with
`node bench/bench.mjs XL --browser-only --against 91348b8 --runs 3 --repeat 3 --scroll-frames 120`.

## Diff inspection

Split view aligns similar lines and leaves inserted or unrelated lines unpaired. Word highlights use the same pairs. **Hide whitespace** folds spacing-only changes while preserving quoted text and token boundaries; **Invisibles** shows spaces, tabs and trailing whitespace. Missing final newlines remain visible. C formatting detection also handles wrapped replacement blocks and preserves directive/comment line endings, macro continuations, literal prefixes and preprocessing tokens.

Moved lines link to their matching location. Unambiguous unchanged moves receive a low heuristic score; confidently matched moves with edits keep their normal signals and have a minimum heuristic score of 55, except imports, which stay low. Move detection is bounded and conservative: ambiguous matches and very large candidate sets can remain ordinary additions/deletions. AI scores still follow the selected score source.

C logic keeps a minimum score of 55 with the **review context** reason when the visible preceding control, synchronization or memory boundaries differ. Moves across hunks or files also keep this attention because their context cannot be compared from the diff. Ordinary comments, imports and logging remain quiet. This compares visible context, rather than proving that a move changes behavior.

Image comparisons zoom with − and +, with Ctrl/Cmd-scroll or pinching at the pointer, and with the + and − keys; the zoom button switches between Fit and 100%, and 0 fits again. Zoomed past the panel, dragging pans both versions together, except on the wipe divider; Shift-drag always pans, and arrow keys move the view (Alt-arrows in the wipe and fade modes). Images can be shown on a checkerboard, white or black. A comparison the reader hasn't set follows the mode and background they chose last.

Markdown has a rendered before/after view with tables. Active HTML and embedded resources are removed, and image alt text is shown without fetching external resources. JSON summaries compare values by JSON Pointer path, preserving numeric precision and array order while ignoring object key order and formatting. Dependency summaries show added, removed and changed package versions for npm, Yarn, pnpm, Cargo, Poetry, uv, Swift Package.resolved and Composer lockfiles; the source diff retains integrity, source and resolution changes. Formatted inputs are limited to 300 KB per side, and summaries to 1,000 changes.

Each of these sits above the file's source diff with a choice of views, and the page remembers the choice for every file of that kind. **Raw** shows only the source diff. JSON also has **Tree**: the document as a tree that folds and unfolds, with `+` for an added value, `−` for a removed one and `~` for one that changed, shown as old → new. Objects and arrays without changes start folded, with a preview of their contents on one line. Array items are matched by content, so one inserted item counts as one change. Click a row or use the arrow keys to fold and unfold, or use **Expand all** and **Collapse all**. An object or array shows up to 500 of its values, those that changed before others, and counts the rest where they are. A changed file needs its full text in the page for the tree, which the content budget can leave out.

Any other binary file shows its bytes as `xxd` does: an offset, sixteen bytes in hex and the same bytes as text. The two versions are lined up the way a diff lines up lines, so bytes put in or taken out count as one change rather than moving every row after them. A changed row shows before (`−`) and after (`+`) with the changed bytes marked, and what didn't change is folded behind a button that shows it. When the versions are too different to line up quickly, the bytes are compared at the same offsets, and the page says so. Hex shows versions of up to 512 KB each, within the shared preview budget. Images and PDFs keep their picture comparison and text files their source diff, so neither has a hex view.

MessagePack files (`.msgpack`, `.mpk`) have **Table**, **Tree** and **Hex**. The table and the tree compare values as they do for JSON, ignoring map key order and how a value is written: a 1 stored in one byte or in three is the same 1. Binary data shows as `<0a1b2c3d>`, an extension as `ext 5 <…>`, a timestamp as its UTC time, and a float keeps its point (`1.0`). Long binary data shows 32 bytes, from where it first changed. MessagePack counts as binary even when git diffs it as text, and data that doesn't decode shows only its bytes, with the reason.

Binary review fingerprints include the source object IDs, so new asset contents invalidate Viewed even when the preview is too large to embed. Unavailable previews explain missing sources, format support and size/budget limits.
