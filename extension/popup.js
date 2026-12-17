const enabled = document.getElementById("enabled");
chrome.storage.local.get({enabled: true}).then(result => { enabled.checked = result.enabled; });
enabled.addEventListener("change", () => chrome.storage.local.set({enabled: enabled.checked}));
