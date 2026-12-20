#!/usr/bin/env python3
"""Build the landing from real, pinned public PR reports. No service or AI key needed."""
import argparse
import hashlib
import html
import json
import os
import shutil
from pathlib import Path
import re
import subprocess
import tempfile
import time
import urllib.parse
import urllib.request

ROOT = Path(__file__).resolve().parent.parent
SOURCE = ROOT / "landing"
CACHE = ROOT / ".build" / "landing-sources"
REPORTS = ROOT / ".build" / "landing-reports"
OUTPUT = ROOT / ".build" / "landing-site"
EXAMPLES = json.loads((SOURCE / "examples.json").read_text())
PAGE = "https://everlof.github.io/diffbun/"
REPOSITORY = "https://github.com/everlof/diffbun"
SLOGAN = "For the times you actually need to look at the code."
ABOUT = "A pull request as one page: what to read first, with your agent beside the diff. It runs on your own computer."
DATA = re.compile(r'(<script[^>]*id="data"[^>]*>)(.*?)(</script>)', re.S)


def command(args, **kwargs):
    return subprocess.run(args, check=True, **kwargs)


def repository(example):
    checkout = CACHE / example["id"]
    checkout.mkdir(parents=True, exist_ok=True)
    git = ["git", "-C", str(checkout)]
    if not (checkout / ".git").exists():
        command(git + ["init", "-q"])
        command(git + ["remote", "add", "origin", f'https://github.com/{example["repo"]}.git'])
    missing = [example[key] for key in ("base", "head") if subprocess.run(
        git + ["cat-file", "-e", example[key] + "^{commit}"],
        stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL).returncode]
    if missing:
        command(git + ["fetch", "--quiet", "--filter=blob:none", "--depth=1", "--no-tags", "origin", *missing])
    command(git + ["update-ref", "refs/heads/demo-base", example["base"]])
    command(git + ["update-ref", "refs/heads/demo-head", example["head"]])
    command(git + ["symbolic-ref", "HEAD", "refs/heads/demo-head"])
    if example.get("historyCommits"):
        # Fetch enough ancestry for the pinned range, without checking out or
        # executing project code. Refuse to present a partial commit timeline.
        if not complete_history(checkout, example):
            command(git + ["fetch", "--quiet", "--filter=blob:none", "--depth=32", "--no-tags", "origin", example["head"]])
        if not complete_history(checkout, example):
            raise ValueError(f'{example["id"]}: pinned commit history is incomplete')
    return checkout


def pull_request(example):
    """Who opened the pull request, and in what words: the page shows them as GitHub does. They're public, so this
    needs no account. What was read is kept, so a rebuild asks for nothing."""
    kept = CACHE / f'{example["id"]}.pull.json'
    if not kept.exists():
        request = urllib.request.Request(f'https://api.github.com/repos/{example["repo"]}/pulls/{example["number"]}',
                                         headers={"Accept": "application/vnd.github+json", "User-Agent": "diffbun-demo"})
        found = json.load(urllib.request.urlopen(request, timeout=60))
        kept.write_text(json.dumps({"title": found["title"], "author": found["user"]["login"], "body": found["body"] or ""}))
    pull = json.loads(kept.read_text())
    if pull["title"] != example["title"]:
        raise ValueError(f'{example["id"]}: GitHub calls it {pull["title"]!r}')
    return pull


def complete_history(checkout, example):
    git = ["git", "-C", str(checkout)]
    if subprocess.run(git + ["merge-base", "--is-ancestor", example["base"], example["head"]],
                      stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL).returncode:
        return False
    revisions = set(subprocess.check_output(git + ["rev-list", f'{example["base"]}..{example["head"]}'], text=True).splitlines())
    shallow = checkout / ".git" / "shallow"
    boundaries = set(shallow.read_text().splitlines()) if shallow.exists() else set()
    return len(revisions) == example["historyCommits"] and not revisions.intersection(boundaries)


def render(example):
    checkout = repository(example)
    env = dict(os.environ, REVIEW_LENS_CACHE=str(ROOT / ".build" / "landing-cache"),
               REVIEW_LENS_AGENT="0", REVIEW_LENS_CHANNEL="0")
    for key in ("ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "TYPESAFE_API_KEY", "REVIEW_LENS_SESSION"):
        env.pop(key, None)
    args = [str(ROOT / ".build" / "review-lens"), "--repo", str(checkout),
             f'{example["base"]}..{example["head"]}', "--no-gh", "--no-open", "--top", "0",
             "--title", example["title"], "--theme", "auto", "--view", "split",
             "-o", str(REPORTS / f'{example["id"]}.html')]
    command(args, env=env)
    if example.get("analysis"):
        capture_analysis(example, args, env)


def capture_analysis(example, args, env):
    # Keep the temporary server's session credentials private. Only the analyzer's
    # public-source findings are saved; no example code or workflow is executed.
    with tempfile.TemporaryDirectory(prefix="landing-analysis-", dir=ROOT / ".build") as folder:
        cache = Path(folder)
        env = dict(env, REVIEW_LENS_CACHE=str(cache))
        args = args[:-2] + ["--serve", "--port", "0", "-o", str(cache / "report.html")]
        process = subprocess.Popen(args, env=env, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        try:
            deadline = time.monotonic() + 120
            while True:
                sessions = list((cache / "serve").glob("*.json"))
                if sessions:
                    try:
                        url = json.loads(sessions[0].read_text()).get("url", "")
                        if re.fullmatch(r"http://127\.0\.0\.1:[0-9]+/", url):
                            break
                    except (ValueError, OSError):
                        pass
                if process.poll() is not None or time.monotonic() > deadline:
                    raise RuntimeError("Local analysis server did not become ready")
                time.sleep(0.1)
            page = urllib.request.urlopen(url, timeout=30).read().decode()
            data = json.loads(DATA.search(page)[2])
            host = data["meta"]["host"]
            if not host.get("analysis"):
                raise ValueError("Pinned PR is not eligible for local analysis")
            query = urllib.parse.urlencode({"build": host["build"], "focus": example["core"]})
            request = urllib.request.Request(url + "api/analysis?" + query, headers={"X-Lens-Token": host["token"]})
            report = json.load(urllib.request.urlopen(request, timeout=120))
            if not report.get("findings") or not all(f.get("permission") for f in report["findings"]):
                raise ValueError("Expected real permission findings for this demo")
            snapshot = {key: report[key] for key in ("checked", "skipped", "permissionFiles", "truncated", "findings", "incompletePermissions", "skippedPermissions") if key in report}
            snapshot["context"] = False  # live context/access requests require a local server
            (REPORTS / f'{example["id"]}.analysis.json').write_text(script_json(snapshot))
            print(f'{example["name"]}: {len(snapshot["findings"])} actual local permission findings', flush=True)
        finally:
            process.terminate()
            try:
                process.wait(timeout=10)
            except subprocess.TimeoutExpired:
                process.kill()
                process.wait()


def script_json(value):
    return json.dumps(value, ensure_ascii=False, separators=(",", ":")).replace("<", "\\u003c")


def detach(page, name):
    """Apple's link previews (Messages, Mail, Notes) show nothing for a page over 1 MB, and a big review's data is most
    of its page. The data and the files' contents go to <name>.data.js, which comes right after them and puts their
    text back, so the report's script, after it, finds them as before."""
    blocks = list(re.finditer(r'<script id="(data|contents)" type="[^"]+">(.*?)</script>', page, re.S))
    if [block[1] for block in blocks] not in (["data"], ["data", "contents"]):
        raise ValueError("The report's data changed; inspect the renderer before rebuilding")
    script = "".join(f'document.getElementById("{block[1]}").textContent = {json.dumps(block[2])};\n' for block in blocks)
    (OUTPUT / f"{name}.data.js").write_text(script)
    end = blocks[-1].end()
    page = page[:end] + f'\n<script src="{name}.data.js?v={hashlib.sha256(script.encode()).hexdigest()[:12]}"></script>' + page[end:]
    for block in reversed(blocks):
        page = page[:block.start(2)] + page[block.end(2):]
    return page


def head_tags(example, front):
    """What a shared link and a search result show, and the page's icon. They go first in the head, before the report's
    style: Slack reads only the first 32 KB of a page, and the style alone is bigger than that."""
    title = f"diffbun: {SLOGAN[0].lower()}{SLOGAN[1:-1]}" if front else f'diffbun · {example["name"]} #{example["number"]}'
    about = ABOUT if front else example["description"]
    address = PAGE if front or example["id"] == "vite" else f'{PAGE}{example["id"]}.html'
    mark = re.search(r'<span class="demo-brand-mark"><svg viewBox="0 0 24 24" aria-hidden="true">(.*?)</svg>',
                     (SOURCE / "welcome.html").read_text(), re.S)[1]
    icon = ('<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24"><style>.old{stroke:#cf222e}.new{stroke:#1a7f37}</style>'
            '<rect width="24" height="24" rx="5.5" fill="#fff"/><g fill="none" stroke="#1f2328" stroke-width="1.8" '
            f'stroke-linecap="round" stroke-linejoin="round">{mark}</g></svg>')
    # The picture's address changes with the picture, so an app that keeps what it fetched once shows the new one.
    picture = f'{PAGE}og.png?v={hashlib.sha256((SOURCE / "og.png").read_bytes()).hexdigest()[:12]}'
    alt = f"diffbun: {SLOGAN} Beside the words, a pull request open in diffbun."
    tags = [("name", "description", about), ("property", "og:type", "website"), ("property", "og:site_name", "diffbun"),
            ("property", "og:title", title), ("property", "og:description", about), ("property", "og:url", address),
            ("property", "og:image", picture), ("property", "og:image:type", "image/png"),
            ("property", "og:image:width", "1200"), ("property", "og:image:height", "630"), ("property", "og:image:alt", alt),
            ("name", "twitter:card", "summary_large_image"), ("name", "twitter:image:alt", alt)]
    return title, "\n".join(
        [f'<meta {kind}="{name}" content="{html.escape(value)}">' for kind, name, value in tags] +
        # The apps that show a site's icon beside a shared link take a picture; browsers take the SVG.
        [f'<link rel="canonical" href="{address}">', '<link rel="icon" href="icon.png" sizes="32x32">',
         f'<link rel="icon" href="data:image/svg+xml,{urllib.parse.quote(icon)}" type="image/svg+xml">',
         '<link rel="apple-touch-icon" href="apple-touch-icon.png">'])


def licenses():
    """The pages hold code from the example projects, and the page's own libraries. Their licenses go with them."""
    parts = [("diffbun", (ROOT / "LICENSE").read_text())]
    parts += [(f"In the page: {path.stem}", path.read_text()) for path in sorted((ROOT / "assets" / "vendor").glob("*.LICENSE"))]
    for repo in dict.fromkeys(example["repo"] for example in EXAMPLES):
        example = next(item for item in EXAMPLES if item["repo"] == repo)
        git = ["git", "-C", str(CACHE / example["id"])]
        names = subprocess.check_output(git + ["ls-tree", "--name-only", example["head"]], text=True).split()
        name = next((name for name in names if re.fullmatch(r"LICEN[CS]E(\.md|\.txt)?", name)), None)
        if not name and "COPYING" in names:
            name = "COPYING"
        if not name:
            raise ValueError(f"{repo}: missing license at the pinned revision")
        text = subprocess.check_output(git + ["show", f'{example["head"]}:{name}'], text=True)
        parts.append((f"The example from https://github.com/{repo}", text))
    return "\n\n".join(f"{'=' * 80}\n{title}\n{'=' * 80}\n\n{text.strip()}" for title, text in parts) + "\n"


def picker_item(example):
    """Include just enough of each pinned diff for the welcome panel."""
    page = (REPORTS / f'{example["id"]}.html').read_text()
    files = json.loads(DATA.search(page)[2])["files"]
    # Keep one small, contiguous excerpt. Include the old side of a
    # replacement when it immediately precedes the selected line.
    core = next(f for f in files if f["path"] == example["core"])
    line = example["firstLine"]
    rows, start = next((h[5], i) for h in core["hunks"] for i, row in enumerate(h[5]) if row[2] == line)
    if start and rows[start - 1][0] == 2:
        start -= 1
    snippet = [row[:4] for row in rows[start:start + 6]]
    while snippet and not snippet[-1][3].strip():
        snippet.pop()
    keys = ("id", "name", "language", "repo", "number", "files", "label", "question", "description")
    return {**{key: example[key] for key in keys},
            "showcase": example.get("showcase"),
            "added": sum(f["add"] for f in files), "removed": sum(f["del"] for f in files),
            "location": f'{Path(core["path"]).name}:{line}', "snippet": snippet}


def firmware_snapshot(example, files):
    # This file is a small, deliberately public extract. Never read a local
    # firmware catalog or embed an executable or a live server configuration.
    snapshot = json.loads((SOURCE / "ch32fun.json").read_text())
    if example["repo"] != "cnlohr/ch32fun" or example["number"] != 289 or set(snapshot) != {"Base", "Head", "Symbols"}:
        raise ValueError("Unexpected firmware example")
    for side in ("Base", "Head"):
        build = snapshot[side]
        if set(build) != {"Commit", "Digest", "Flash", "RAM", "HandlerFrame"} or any(
                type(build[k]) is not int or build[k] < 0 for k in ("Flash", "RAM", "HandlerFrame")):
            raise ValueError(f"{side}: unexpected public firmware measurements")
        if build["Commit"] != example[side.lower()] or not re.fullmatch("[0-9a-f]{64}", build["Digest"]):
            raise ValueError(f"{side}: rebuild the firmware snapshot for this revision")
    # Every bar must open a real location in the new side of this diff.
    lines = {(f["path"], row[2]): row[3] for f in files for h in f["hunks"] for row in h[5] if row[2]}
    for symbol in snapshot["Symbols"]:
        if set(symbol) != {"Name", "Path", "Line", "Scope", "Section", "Before", "After", "Change"} or (
                symbol["Scope"] != "global" or symbol["Section"] not in ("code", "bss") or
                not re.fullmatch(r"[a-zA-Z_]\w*", symbol["Name"])):
            raise ValueError("Unexpected public firmware symbol")
        if symbol["Name"] not in lines.get((symbol["Path"], symbol["Line"]), ""):
            raise ValueError(f'No matching line for {symbol["Name"]}')
        if symbol["Change"] != symbol["After"] - (symbol["Before"] or 0):
            raise ValueError("Inconsistent firmware symbol sizes")
    return snapshot


def decorate(example, picker):
    page = (REPORTS / f'{example["id"]}.html').read_text()
    if "function createVisualOverview(" not in page or "function createChangeMap(" not in page:
        raise ValueError("Cached reports predate the visualizations; rebuild without --reuse-reports")
    match = DATA.search(page)
    if not match:
        raise ValueError("Report data was not found; the renderer contract changed")
    data = json.loads(match[2])
    if len(data["files"]) != example["files"]:
        raise ValueError(f'{example["id"]}: unexpected file count')
    if example.get("historyCommits"):
        if not complete_history(CACHE / example["id"], example) or len(data["commits"]) != example["historyCommits"]:
            raise ValueError(f'{example["id"]}: regenerate the report with complete commit history')
    else:
        # These shallow snapshots have the complete diff, but not the PR's
        # history. Do not present their fetched head as the entire timeline.
        data["commits"] = []
        for file in data["files"]:
            file["commits"] = []
            for hunk in file["hunks"]:
                for row in hunk[5]:
                    if len(row) > 7:
                        row[7] = None
    url = f'https://github.com/{example["repo"]}/pull/{example["number"]}'
    pull = pull_request(example)
    meta = data["meta"]
    if meta.get("host") or meta.get("progressive"):
        raise ValueError("Public examples must be static reports without server credentials")
    meta.update(title=example["title"], label=f'PR #{example["number"]}',
                description=pull["body"], reopen=["--pr", url],
                subtitle=f'{example["repo"]} · PR #{example["number"]} · public demo',
                pr={"number": example["number"], "url": url, "state": "MERGED", "draft": False, "author": pull["author"]})
    owner, repo = example["repo"].split("/", 1)
    meta["github"] = {"owner": owner, "repo": repo, "pr": example["number"],
                      "base": example["base"], "head": example["head"]}
    if str(ROOT) in json.dumps(meta):
        raise ValueError("Local checkout details remain in the public report metadata")
    page = page[:match.start(2)] + script_json(data) + page[match.end(2):]
    # These are the renderer's real message, saved-lens, command and Undo functions.
    # Expose them only in the generated demo, leaving the product assets unchanged.
    hook = "window.lens = API;"
    if page.count(hook) != 1:
        raise ValueError("Demo hook changed; inspect the renderer before rebuilding")
    page = page.replace(hook, hook + """
window.lensDemo = {
  setFirmwareEvidence,
  message: addMsg, card: addSet, act: cmds => runRemote({from: 'agent', cmds}), open: () => setChatOpen(true), filters: openFilters,
  analysis(report) {
    analysisReport = report;
    analysisButton.hidden = false;
    const count = $('#analysis-count');
    count.textContent = plural(report.findings.length, 'finding');
    count.dataset.base = count.textContent;
    const button = $('#permissions-btn');
    button.querySelector('.count').textContent = report.findings.length;
    button.classList.toggle('high', report.findings.some(f => f.permission?.high));
    button.title = 'Review the saved permission findings for this public PR';
    button.setAttribute('aria-label', button.title);
    button.hidden = false;
  }
};""")
    if example.get("imageDiff"):
        # Black SVG strokes read clearly on white in either page theme. Start with
        # both versions visible; all of the native comparison controls still work.
        image_hook = "const preferred = { mode: 'wipeHorizontal', background: 'checker' };"
        if page.count(image_hook) != 1:
            raise ValueError("Image defaults changed; inspect the renderer before rebuilding")
        page = page.replace(image_hook, "const preferred = { mode: 'sideBySide', background: 'white' };")
    payload = {"example": example, "repository": REPOSITORY, "examples": picker}
    if example.get("showcase") == "firmware":
        payload["firmware"] = firmware_snapshot(example, data["files"])
    if example.get("analysis"):
        payload["analysis"] = json.loads((REPORTS / f'{example["id"]}.analysis.json').read_text())
    extra = (SOURCE / "welcome.html").read_text().replace("{{repository}}", REPOSITORY) + '\n<script id="demo-data" type="application/json">' + script_json(payload) + '</script>\n<script src="tour.js"></script>\n<script src="demo.js"></script>\n'
    page = detach(page.replace("</body>", extra + "</body>", 1), example["id"])
    for name, front in [(example["id"], False)] + ([("index", True)] if example["id"] == "vite" else []):
        title, tags = head_tags(example, front)
        named = re.sub(r"<title>.*?</title>", lambda _: f"<title>{html.escape(title)}</title>\n{tags}", page, count=1)
        (OUTPUT / f"{name}.html").write_text(named.replace("</head>", '<link rel="stylesheet" href="demo.css">\n</head>', 1))
    print(f'{example["name"]}: {len(data["files"])} real files, {len(page.encode()) / 1048576:.2f} MiB', flush=True)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--reuse-reports", action="store_true", help="Rebuild only the welcome panel and demo chats")
    args = parser.parse_args()
    for folder in (CACHE, REPORTS, OUTPUT):
        folder.mkdir(parents=True, exist_ok=True)
    if not args.reuse_reports:
        command([str(ROOT / "build.sh")], cwd=ROOT)
        for example in EXAMPLES:
            render(example)
    picker = [picker_item(example) for example in EXAMPLES]
    for example in EXAMPLES:
        decorate(example, picker)
    for name in ("demo.js", "tour.js", "demo.css", "og.png", "icon.png", "apple-touch-icon.png"):
        shutil.copyfile(SOURCE / name, OUTPUT / name)
    (OUTPUT / "licenses.txt").write_text(licenses())
    print(f'Preview: python3 -m http.server 64305 --bind 127.0.0.1 --directory {OUTPUT}')


if __name__ == "__main__":
    main()
