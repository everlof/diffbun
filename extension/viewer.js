const params = new URLSearchParams(location.search);
const pr = params.get("pr") || "";
const github = params.get("github") || "";
const original = /^https:\/\/github\.com\//.test(github) ? new URL(github) : null;
const path = original && /^\/([\w.-]+)\/([\w.-]+)\/pull\/(\d+)(?:\/.*)?$/.exec(original.pathname);
const valid = window.top === window && path && pr === `${path[1]}/${path[2]}#${path[3]}`;
const githubLink = document.getElementById("github");
const status = document.getElementById("status");
const title = document.getElementById("status-title");
const detail = document.getElementById("status-detail");
const retry = document.getElementById("retry");
const report = document.getElementById("report");
const bar = document.getElementById("bar");

document.getElementById("pr").textContent = pr;
if (pr) document.title = pr;
if (valid) {
  original.searchParams.set("review-lens", "off");
  githubLink.href = original.href;
} else {
  githubLink.hidden = true;
}

function showError(message) {
  report.hidden = true;
  bar.hidden = false;
  status.hidden = false;
  title.textContent = "Could not open Review Lens";
  detail.textContent = message;
  retry.hidden = false;
}

async function open() {
  if (!valid) {
    title.textContent = "Invalid pull request";
    detail.textContent = "Open Review Lens from a GitHub pull request.";
    return;
  }
  title.textContent = "Opening review…";
  detail.textContent = "The local companion is preparing this pull request.";
  retry.hidden = true;
  try {
    const response = await fetch("http://127.0.0.1:7716/open", {
      method: "POST",
      headers: {"Content-Type": "application/json", "X-Review-Lens-Extension": "1"},
      body: JSON.stringify({pr}),
    });
    const result = await response.json();
    if (!response.ok) throw new Error(result.error || `Local companion returned ${response.status}`);
    const url = new URL(result.url);
    if (url.protocol !== "http:" || url.hostname !== "127.0.0.1" || !url.port || url.pathname !== "/") throw new Error("Unexpected report address");
    window.addEventListener("message", event => {
      if (event.origin !== url.origin || event.source !== report.contentWindow) return;
      if (event.data?.type === "review-lens-load-error") showError(event.data.message);
      // The page has a bar of its own, with the pull request's title and the link to GitHub, so it takes the whole tab.
      // A companion from before that doesn't say so, and keeps this one.
      if (event.data?.type === "review-lens-page") {
        bar.hidden = true;
        if (event.data.title) document.title = event.data.title;
      }
    });
    report.onload = () => {
      if (!retry.hidden) return;
      status.hidden = true;
      report.hidden = false;
    };
    report.onerror = () => showError("Could not load the report");
    report.src = url.href;
  } catch (error) {
    showError(error instanceof TypeError
      ? "Start the local companion with ‘review-lens extension-server’, then try again."
      : error.message);
  }
}

retry.addEventListener("click", () => location.reload());
open();
