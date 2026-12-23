const enabled = document.getElementById("enabled");
enabled.indeterminate = true;  // not shown before it's known
chrome.storage.local.get({enabled: true}).then(result => { Object.assign(enabled, {checked: result.enabled, indeterminate: false}); });
enabled.addEventListener("change", () => chrome.storage.local.set({enabled: enabled.checked}));
