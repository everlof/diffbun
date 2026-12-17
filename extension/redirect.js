// For normal links in the current tab, skip downloading the GitHub PR page.
// The worker handles direct visits and GitHub's in-page navigation independently.
let enabled = false;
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
  if (!viewer) return;
  event.preventDefault();
  location.assign(viewer);
});
