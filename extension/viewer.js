const params = new URLSearchParams(location.search);
const pr = params.get("pr") || "";
const github = params.get("github") || "";
const original = /^https:\/\/github\.com\//.test(github) ? new URL(github) : null;
const path = original && /^\/([\w.-]+)\/([\w.-]+)\/pull\/(\d+)(?:\/.*)?$/.exec(original.pathname);
const valid = window.top === window && path && pr === `${path[1]}/${path[2]}#${path[3]}`;
const bar = document.getElementById("bar");
const name = document.getElementById("pr");
const githubLink = document.getElementById("github");
const status = document.getElementById("status");
const title = document.getElementById("status-title");
const detail = document.getElementById("status-detail");
const start = document.getElementById("start");
const command = document.getElementById("command");
const copy = document.getElementById("copy");
const retry = document.getElementById("retry");
const report = document.getElementById("report");
let failed = false;

if (valid) {
  document.title = pr;
  name.replaceChildren(`${path[1]}/${path[2]} `, Object.assign(document.createElement("span"), {textContent: `#${path[3]}`}));
  original.searchParams.set("review-lens", "off");
  githubLink.href = original.href;
  githubLink.hidden = false;
}

// What stands where the review will be: that it's on its way, or why it isn't there and what to do.
function say(heading, {text = "", why = "", run = ""} = {}) {
  report.hidden = true;
  bar.hidden = status.hidden = false;
  title.textContent = heading;
  detail.textContent = text || why;
  detail.className = why ? "why" : "";
  detail.hidden = !detail.textContent;
  start.hidden = !run;
  command.textContent = run;
  retry.hidden = !why;
}

function fail(why) {
  failed = true;
  say("This pull request can’t be shown", {why});
}

async function open() {
  if (!valid) return say("There’s no pull request here", {text: "Open one on GitHub, and it comes up in this tab."});
  let answer;
  try {
    answer = await fetch("http://127.0.0.1:7716/open", {
      method: "POST",
      headers: {"Content-Type": "application/json", "X-Review-Lens-Extension": "1"},
      body: JSON.stringify({pr}),
    });
  } catch {
    // Nothing answers there. Once the reader has started it, the review opens without them coming back to ask.
    if (start.hidden) say("Review Lens isn’t running on this computer", {text: "Paste this in a terminal, and the review opens here:", run: "~/.local/bin/review-lens extension-server"});
    setTimeout(open, 2000);
    return;
  }
  say("Opening the review…");
  try {
    const result = await answer.json();
    if (!answer.ok) throw new Error(result.error || `Local companion returned ${answer.status}`);
    const url = new URL(result.url);
    if (url.protocol !== "http:" || url.hostname !== "127.0.0.1" || !url.port || url.pathname !== "/") throw new Error("Unexpected report address");
    window.addEventListener("message", event => {
      if (event.origin !== url.origin || event.source !== report.contentWindow) return;
      if (event.data?.type === "review-lens-load-error") fail(event.data.message);
      // The page has a bar of its own, with the pull request's title and the link to GitHub, so it takes the whole tab.
      // A companion from before that doesn't say so, and keeps this one.
      if (event.data?.type === "review-lens-page") {
        bar.hidden = true;
        if (event.data.title) document.title = event.data.title;
      }
    });
    report.onload = () => {
      if (failed) return;
      status.hidden = true;
      report.hidden = false;
    };
    report.onerror = () => fail("Could not load the report");
    report.src = url.href;
  } catch (error) {
    fail(error.message);
  }
}

copy.addEventListener("click", async () => {
  await navigator.clipboard.writeText(command.textContent);
  copy.textContent = "Copied";
  setTimeout(() => { copy.textContent = "Copy"; }, 2000);
});
retry.addEventListener("click", () => location.reload());
open();
