importScripts("pr.js");

// A GitHub tab can outlive an extension reload. Observe the navigation in
// the browser so opening a PR doesn't depend on a listener in that tab.
async function openPR({tabId, frameId, documentId, url}) {
  if (frameId !== 0) return;
  const viewer = viewerFor(url);
  if (!viewer || !(await chrome.storage.local.get({enabled: true})).enabled) return;
  try {
    await chrome.scripting.executeScript({
      target: documentId ? {tabId, documentIds: [documentId]} : {tabId},
      injectImmediately: true,
      func: replacePR,
      args: [url, viewer],
    });
  } catch {
    // Some browsers can navigate a tab but cannot inject into its document.
    const current = await chrome.webNavigation.getFrame({tabId, frameId});
    if (current?.url === url && current.documentId === documentId) {
      await chrome.tabs.update(tabId, {url: viewer});
    }
  }
}

for (const event of [chrome.webNavigation.onCommitted, chrome.webNavigation.onHistoryStateUpdated]) {
  event.addListener(details => openPR(details).catch(() => {}), {
    url: [{schemes: ["https"], hostEquals: "github.com", pathContains: "/pull/"}],
  });
}
