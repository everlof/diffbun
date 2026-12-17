function viewerFor(href) {
  const url = new URL(href);
  if (url.origin !== "https://github.com" || url.searchParams.get("review-lens") === "off") return;
  const match = /^\/([\w.-]+)\/([\w.-]+)\/pull\/(\d+)(?:\/.*)?$/.exec(url.pathname);
  if (!match || !chrome.runtime?.id) return;
  const viewer = new URL(chrome.runtime.getURL("viewer.html"));
  viewer.searchParams.set("pr", `${match[1]}/${match[2]}#${match[3]}`);
  viewer.searchParams.set("github", url.href);
  return viewer.href;
}

// Runs in the tab's isolated world from either entry point. The page and
// worker can race on a direct visit, so replace that history entry only once.
function replacePR(source, destination) {
  if (location.href !== source || globalThis.reviewLensDestination === destination) return;
  globalThis.reviewLensDestination = destination;
  location.replace(destination);
}
