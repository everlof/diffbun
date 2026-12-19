(() => {
  "use strict";

  const $ = selector => document.querySelector(selector);
  const bar = (width, extra = "") => `<span class="load-bar ${extra}" style="width:${width}"></span>`;
  // In the browser extension this page's bar stands for the extension's own, from the start. Safari gives the extension
  // a new address each time it starts, so the page tells the one it is in.
  const viewer = window.parent !== window && location.ancestorOrigins?.[0] || "";
  const tell = message => { if (/^(chrome|safari-web)-extension:\/\//.test(viewer)) window.parent.postMessage(message, viewer); };
  tell({type: "review-lens-page"});
  $("#title").textContent = "review-lens";
  $("#view-seg").innerHTML = bar("100%", "tall");
  $("#threshold-out").textContent = "40";
  $("#load-status").hidden = false;
  $("#load-status").textContent = "Reading the change…";
  $("#overview").innerHTML = `<div class="ov-head">${bar("68px", "tall")}${bar("43%")}</div>`;
  $("#facets").innerHTML = [0, 1, 2].map((_, i) =>
    `<div class="load-facet">${bar(i === 2 ? "80px" : "60px")}` +
    `<div class="load-chips">${bar("90px")}${bar("76px")}${bar("83px")}</div></div>`).join("");
  $("#progress").innerHTML = bar("100%", "load-progress");
  $("#tree").innerHTML = Array.from({length: 12}, (_, i) =>
    `<div class="load-tree-row">${bar(`${60 + (i * 13) % 28}%`)}</div>`).join("");
  $("#files").innerHTML = [0, 1].map(() =>
    `<div class="load-file-card">${bar("38%", "tall")}${["72%", "86%", "54%", "65%", "42%", "66%", "50%"].map(w => bar(w)).join("")}</div>`).join("");
  if ($("#toolbar .nav").offsetTop > $("#toolbar .tb-group").offsetTop) $("#toolbar").classList.add("compact", "tight");

  async function get(path, kind) {
    const response = await fetch(path, {headers: {"X-Lens-Token":"__TOKEN__"}});
    if (!response.ok) {
      if (kind === "page" && response.status === 500) throw Error((await response.text()).trim());
      throw Error(`${kind} request failed (${response.status})`);
    }
    return kind === "page" ? response.text() : response.json();
  }

  function loading() { return document.body.classList.contains("loading"); }

  get("/api/meta", "meta").then(meta => {
    if (!loading()) return;
    $("#title").textContent = meta.title || "review-lens";
    $("#subtitle").textContent = meta.subtitle || "";
    document.title = `${meta.title || "Review"} · review-lens`;
    tell({type: "review-lens-page", title: document.title});
    if (meta.pr?.url) {
      // As the page has them, so what is there stays where it is.
      const state = meta.pr.draft ? "draft" : String(meta.pr.state || "open").toLowerCase();
      const mark = (cls, text) => Object.assign(document.createElement("span"), {className: cls, textContent: text});
      $("#title").append(" ", mark("pr-num", `#${meta.pr.number}`));
      $("#subtitle").prepend(mark(`pill ${state}`, state));
      $("#github-link").href = meta.pr.url + "?review-lens=off";
      $("#github-link").hidden = false;
    }
    $("#load-status").textContent = "Reading files…";
  }).catch(showError);

  get("/api/files", "files").then(preview => {
    if (!loading()) return;
    $("#load-status").textContent = "Scoring lines…";
    // As the page says it, so it stays where it is.
    const n = v => v.toLocaleString("en-US");
    $("#stats").textContent = `${n(preview.count)} file${preview.count === 1 ? "" : "s"} +${n(preview.adds)} −${n(preview.dels)}`;
    const tree = $("#tree"), rows = document.createDocumentFragment();
    for (const file of [...preview.files].sort((a, b) => a.path.localeCompare(b.path)).slice(0, 80)) {
      const row = document.createElement("div"), status = document.createElement("span");
      const name = document.createElement("span"), counts = document.createElement("span");
      row.className = "tr leaf";
      status.className = `stc ${file.status}`;
      status.textContent = file.status;
      name.className = "nm";
      name.textContent = file.path;
      counts.className = "mini";
      counts.textContent = `+${file.adds} −${file.dels}`;
      row.append(status, name, counts);
      rows.append(row);
    }
    tree.replaceChildren(rows);
  }).catch(showError);

  get("/api/page", "page").then(html => {
    const next = new DOMParser().parseFromString(html, "text/html");
    const data = next.querySelector("#data");
    const style = next.head.querySelector("style");
    const scripts = [...next.body.querySelectorAll("script")];
    const appScripts = scripts.filter(script => !script.type || script.type === "text/javascript");
    if (!data || !style || !appScripts.length) throw Error("Review page is incomplete");

    document.querySelector("style").replaceWith(style);
    document.title = next.title;
    $("#data").replaceWith(data);
    for (const script of scripts) {
      if (script === data || appScripts.includes(script)) continue;
      document.body.append(script);
    }
    for (const selector of ["#overview", "#tree", "#facets", "#progress", "#files", "#stats", "#source-seg", "#view-seg"]) {
      $(selector).replaceChildren();
    }
    $("#loading-css").remove();
    document.body.classList.remove("loading");
    document.body.removeAttribute("aria-busy");
    const live = document.createElement("script");
    live.textContent = appScripts.map(script => script.textContent).join("\n;\n");
    document.body.append(live);
    $("#loading-script").remove();
  }).catch(error => {
    showError(error);
    tell({type: "review-lens-load-error", message: error.message});
  });

  function showError(error) {
    if (loading()) $("#load-status").textContent = error.message;
  }
})();
