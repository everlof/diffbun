<p align="center"><img src="docs/img/diffbun.svg" width="64" alt=""></p>

<h1 align="center">diffbun</h1>

<p align="center">
  <b>For the times you actually need to look at the code.</b><br>
  A pull request as one page: what to read first, with your agent beside the diff.
</p>

<p align="center"><a href="https://everlof.github.io/diffbun/">Try it on a real pull request</a></p>

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/img/page-dark.webp">
    <img src="docs/img/page-light.webp" width="880" alt="A pull request in diffbun: the files with their scores, the diff with six lines the agent marked, and the chat where it says why">
  </picture>
</p>

Agents write much of the code now, and somebody still has to read the part that matters. diffbun shows where that is,
with the agent beside it to answer your questions.

- **What to read first.** Every changed line gets a score for how carefully to read it, from rules that run on your
  computer. The page opens at the file that scores highest, and <kbd>n</kbd> goes to the next place to look. Moved
  lines, imports, lock files and generated code score low. In 28 merged pull requests, a line that a reviewer had
  commented on scored above one without a comment 75% of the time.
- **Your agent in the page.** Claude Code, Codex or any agent with a shell can open a change and join its chat. Ask
  about the whole change or about one line. It marks lines, hides files and drafts your comments, and can run code
  before and after the change to settle a question.
- **The whole pull request.** The description, reviewers, checks and conversation are there, and you comment, review
  and merge from the page.
- **In place of GitHub's page.** With [the browser extension](#the-browser-extension), a pull request you click on
  GitHub opens in diffbun, in the same tab.
- **More than text.** Images, PDFs and diagrams are compared before and after. A map shows which changed files use
  each other.
- **[C and firmware](docs/c-firmware-roadmap.md).** Follow declarations through headers, see changes to public
  APIs and compare firmware builds. Check which revision each image came from before comparing memory use.
- **What the diff doesn't say.** Who calls the function that changed, which tests touch it, and who gained access
  when a workflow, an IAM policy or a security rule was edited.

It works on branches, commits, patches and uncommitted changes too.

## Quick start

Give this to Claude Code, Codex or another agent that runs on your Mac:

```
Help me get started with diffbun. Read https://github.com/everlof/diffbun/blob/main/AGENTS.md first,
then set it up with me, open one of my pull requests in it and show me what to read first.
```

It guides you from there. It asks before it installs anything, opens one of your pull requests with you, and stays to
answer your questions.

### In a terminal

Without an agent, you need macOS, [Go](https://go.dev/dl/) 1.25 or newer, Git, and
[GitHub's `gh`](https://cli.github.com), signed in with `gh auth login`.

```sh
git clone --depth 1 https://github.com/everlof/diffbun ~/.diffbun
~/.diffbun/install.sh
~/.local/bin/review-lens https://github.com/vitejs/vite/pull/21767
```

That builds one program and opens the pull request in your browser. The program is still called `review-lens`, the
project's first name. With `~/.local/bin` in your `PATH`:

| Command | What you review |
|---|---|
| `review-lens` | this branch against main |
| `review-lens 717` | a pull request of this repository |
| `review-lens owner/repo#717`, or its link | a pull request from any folder |
| `review-lens --worktree` | what isn't committed yet |
| `review-lens prs` | the pull requests that wait for you |

A pull request is read best with a clone of its repository on your computer: then the page can also analyse the change,
and run code before and after it. [The guide](docs/guide.md) has the rest.

### The browser extension

With it, the pull requests you click on GitHub open in diffbun instead of GitHub's own page, and **Back** takes you to
the list again. It reads GitHub through your `gh`, so private repositories work too.

Your agent can set it up with you. By hand:

1. After the quick start, install the small server it needs. It runs on your computer and starts at login:

   ```sh
   ~/.diffbun/install-extension-companion.sh
   ```
2. Add the extension to your browser. Its folder is hidden, so when you're asked for it, press <kbd>⌘⇧G</kbd> and
   enter `~/.diffbun/extension`.
   - **Chrome:** open `chrome://extensions`, turn on **Developer mode** and choose **Load unpacked**. Chrome lists it
     as Review Lens.
   - **Safari:** turn on **Show features for web developers** in **Settings → Advanced**. Then, in **Settings →
     Developer**, turn on **Allow unsigned extensions** and choose **Add Temporary Extension…**. Safari forgets both
     when it quits, and the extension after a day, so add it again then.

Every page links to the original on GitHub, and the extension's button in the browser's toolbar turns it off.

## Where your code goes

- The page is made on your computer and served to it alone, on `127.0.0.1`. diffbun has no account and no server, and
  it sends no statistics.
- GitHub is read and written with your own `gh`. Comments, reviews and merges go there when you press the button.
- Firmware review can read build artifacts from GitHub Actions. Local summaries can include file paths, symbol names
  and source locations. Saved HTML contains the reviewed code. Share it only with people allowed to read that code.
- An agent in the chat reads the code as it does elsewhere, through its own provider.
- Two kinds of AI scoring are off until you ask for them. `--ai` sends the changed code to Anthropic, and `--jev` and
  `find` send it to TypeSafe. Both use your own API key and cost money. With `TYPESAFE_API_KEY` set, TypeSafe's Jev
  also reads what you write in the chat.

## Works on

macOS, so far. It builds on Linux, where nobody has tried it, and it doesn't build on Windows. The sandbox that an
agent's test runs happen in is macOS's own.

## Update it, or take it away

```sh
git -C ~/.diffbun pull && ~/.diffbun/install.sh
```

With the browser extension, run `~/.diffbun/install-extension-companion.sh` in place of `install.sh`, so that its
server starts again with the update.

To take it away, delete these. The last one holds your notes, drafts and chats.

```sh
rm -rf ~/.diffbun ~/.local/bin/review-lens ~/.cache/review-lens
```

With the browser extension, stop its server first, and remove the extension in `chrome://extensions` (Safari removes
it by itself):

```sh
launchctl bootout gui/$(id -u)/com.review-lens.extension-server
rm ~/Library/LaunchAgents/com.review-lens.extension-server.plist
```

## License

[MIT](LICENSE). [NOTICES.md](NOTICES.md) lists other people's work in here. To work on diffbun itself, start with
[CONTRIBUTING.md](CONTRIBUTING.md).
