// For normal links in the current tab, skip downloading the GitHub PR page.
// The worker handles direct visits and GitHub's in-page navigation independently.
let enabled = false;
// review-lens=off keeps a pull request on GitHub, and its other pages have addresses without it: the tab remembers
// the pull request until it shows something else. Only the Navigation API tells when it does within a page.
let off = null;
function keepOff() {
  const url = new URL(location.href), pr = prOf(url);
  try {
    if (pr && window.navigation && url.searchParams.get("review-lens") === "off") sessionStorage.setItem("review-lens-off", pr);
    else if (sessionStorage.getItem("review-lens-off") !== pr) sessionStorage.removeItem("review-lens-off");
    off = sessionStorage.getItem("review-lens-off");
  } catch {} // Without storage, only the address says so.
}
keepOff();
window.navigation?.addEventListener("currententrychange", keepOff);
chrome.storage.local.get({enabled: true}).then(settings => {
  enabled = settings.enabled;
  // A direct visit may arrive while the browser is starting the worker.
  const viewer = enabled && viewerFor(location.href);
  if (viewer) replacePR(location.href, viewer);
});
chrome.storage.local.onChanged.addListener(changes => {
  if (changes.enabled) enabled = changes.enabled.newValue !== false;
});
window.navigation?.addEventListener("navigate", event => {
  if (!enabled || !event.cancelable || event.navigationType !== "push" ||
      !(event.sourceElement instanceof HTMLAnchorElement) || event.downloadRequest !== null) return;
  const viewer = viewerFor(event.destination.url);
  if (!viewer || off && off === prOf(new URL(event.destination.url))) return;
  event.preventDefault();
  location.assign(viewer);
});
