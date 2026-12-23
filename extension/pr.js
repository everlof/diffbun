// The pull request that a GitHub address is in.
function prOf(url) {
  const match = url.origin === "https://github.com" && /^\/([\w.-]+)\/([\w.-]+)\/pull\/(\d+)(?:\/.*)?$/.exec(url.pathname);
  return match ? `${match[1]}/${match[2]}#${match[3]}` : null;
}

function viewerFor(href) {
  const url = new URL(href), pr = prOf(url);
  if (!pr || url.searchParams.get("review-lens") === "off" || !chrome.runtime?.id) return;
  const viewer = new URL(chrome.runtime.getURL("viewer.html"));
  viewer.searchParams.set("pr", pr);
  viewer.searchParams.set("github", url.href);
  return viewer.href;
}

// Runs in the tab's isolated world from either entry point. The page and
// worker can race on a direct visit, so replace that history entry only once.
function replacePR(source, destination) {
  if (location.href !== source || globalThis.reviewLensDestination === destination) return;
  try {
    // The reader chose GitHub for this pull request in this tab, as redirect.js keeps.
    if (sessionStorage.getItem("review-lens-off") === new URL(destination).searchParams.get("pr")) return;
  } catch {} // A browser can deny the site its storage.
  globalThis.reviewLensDestination = destination;
  location.replace(destination);
}
