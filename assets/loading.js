(() => {
  "use strict";

  const $ = selector => document.querySelector(selector);
  const cap = text => text.charAt(0).toUpperCase() + text.slice(1);
  const bar = (width, extra = "") => `<span class="load-bar ${extra}" style="width:${width}"></span>`;
  // In the browser extension this page's bar stands for the extension's own, from the start. Safari gives the extension
  // a new address each time it starts, so the page tells the one it is in.
  const viewer = window.parent !== window && location.ancestorOrigins?.[0] || "";
  const tell = message => { if (/^(chrome|safari-web)-extension:\/\//.test(viewer)) window.parent.postMessage(message, viewer); };
  tell({type: "review-lens-page"});
  $("#title").textContent = "review-lens";
  $("#threshold-out").textContent = "40";
  $("#focus-pos").innerHTML = bar("42px");
  $("#load-status").hidden = false;
  $("#load-status").textContent = "Reading the change…";
  $("#overview").innerHTML = `<div class="ov-head">${bar("68px", "tall")}${bar("43%")}</div>`;
  $("#facets").innerHTML = [0, 1, 2].map((_, i) =>
    `<div class="load-facet">${bar(i === 2 ? "80px" : "60px")}` +
    `<div class="load-chips">${bar("90px")}${bar("76px")}${bar("83px")}</div></div>`).join("");
  $("#progress").innerHTML = `<div class="totals">${bar("52%")}</div><div class="bar"></div>`;
  $("#tree").innerHTML = Array.from({length: 12}, (_, i) =>
    `<div class="load-tree-row">${bar(`${60 + (i * 13) % 28}%`)}</div>`).join("");
  $("#files").innerHTML = [0, 1].map(() =>
    `<div class="load-file-card">${bar("38%", "tall")}${["72%", "86%", "54%", "65%", "42%", "66%", "50%"].map(w => bar(w)).join("")}</div>`).join("");
  // A served page opens with its chat, unless the reader keeps that closed, so its place is there from the start.
  if ("chat" in document.body.dataset && document.documentElement.dataset.chat !== "closed" && window.innerWidth > 1200) {
    $("#chat").hidden = false;
    document.body.classList.add("chat-open");
  }
  delete document.documentElement.dataset.chat;
  // As fitToolbar() does it.
  const toolbar = $("#toolbar");
  for (const step of ["compact", "tight", "mini"]) {
    if ($("#toolbar .nav").offsetTop < $("#toolbar .tb-group").offsetTop + $("#toolbar .tb-group").offsetHeight) break;
    toolbar.classList.add(step);
  }
  if (toolbar.classList.contains("tight")) $("#code-search").placeholder = "Search";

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
      $("#subtitle").prepend(mark(`pill ${state}`, cap(state)));
      $("#github-link").href = meta.pr.url + "?review-lens=off";
      $("#github-link").hidden = false;
    }
    $("#load-status").textContent = "Reading files…";
  }).catch(() => {}); // the page's own request says why

  get("/api/files", "files").then(preview => {
    if (!loading()) return;
    $("#load-status").textContent = "Scoring lines…";
    // As the page says it, so it stays where it is: in its colours, and without a side that has no lines.
    const n = v => v.toLocaleString("en-US");
    const changes = (adds, dels) => {
      const sides = [["plus", "+", adds], ["minus", "−", dels]].filter(side => side[2]);
      return sides.flatMap(([cls, sign, lines], i) => [i ? " " : "", Object.assign(document.createElement("span"), {className: cls, textContent: sign + n(lines)})]);
    };
    $("#stats").replaceChildren(`${n(preview.count)} file${preview.count === 1 ? "" : "s"} `, ...changes(preview.adds, preview.dels));
    $("#analysis-btn").hidden = !preview.analysis;
    $("#firmware-btn").hidden = !preview.firmware;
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
      counts.append(...changes(file.adds, file.dels));
      row.append(status, name, counts);
      rows.append(row);
    }
    tree.replaceChildren(rows);
  }).catch(() => {});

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
    for (const selector of ["#overview", "#tree", "#facets", "#progress", "#files", "#stats", "#focus-pos", "#source-seg", "#view-seg"]) {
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
    // A request that got no answer says so in each browser's own words.
    const reason = error instanceof TypeError ? "review-lens stopped before the page was ready." : error.message;
    if (loading()) sayWhy(reason);
    tell({type: "review-lens-load-error", message: reason});
  });

  // Why there is no page goes where the change would be, and nothing looks as if it were still on its way.
  function sayWhy(reason) {
    const line = (tag, cls, text) => Object.assign(document.createElement(tag), {className: cls, textContent: text});
    document.body.classList.add("failed");
    document.body.removeAttribute("aria-busy");
    $("#load-status").hidden = true;
    const box = line("div", "load-failed", "");
    box.setAttribute("role", "alert");
    box.append(line("h2", "", "This change can’t be shown"), line("p", "why", reason), line("p", "", "When that’s put right, run review-lens again."));
    $("#overview").replaceChildren(box);
    $("#files").replaceChildren();
  }
})();
