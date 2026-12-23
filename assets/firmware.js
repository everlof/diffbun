// Source and artifact work start independently. The selected record and
// baseline are immutable IDs. Opening a view never resolves a branch again.
function firmwarePanel(host, { setFirmwareEvidence, functionHit, $, esc, plural, fmt, signed, BY_PATH, BY_OLD_PATH, rowsAt, pathHTML, byPath, changeRowsHTML, goFile, revealLine }) {
  const button = $("#firmware-btn"), dialog = $("#firmware-dialog"), body = $("#firmware-body");
  const count = $("#firmware-count");
  const checks = new Map(), details = new Map();
  let sides, report, tab = "Source", side = 1, base = "", metric = "flash", selected = "", filter = "*";
  let message = "", page = 0, digestPage = 0;
  const pending = new Map();
  const unit = ["", ""];
  button.hidden = false;
  const list = a => a || [];
  const muted = s => `<p class="fw-muted">${esc(s)}</p>`;
  const box = html => `<div class="fw-box">${html}</div>`;
  const row = html => `<div class="fw-row">${html}</div>`;
  const btn = (key, value, text) => `<button class="btn" data-${key}="${esc(value)}">${esc(text)}</button>`;
  const disclosure = (label, html) => html ? `<details><summary>${esc(label)}</summary>${html}</details>` : "";
  const limits = a => list(a).map(muted).join("");
  const pick = (id, name, choices, choice) => {
    if (!choices.length) return "";
    const sorted = [...choices].sort(([a],[b]) => Number(b === choice) - Number(a === choice));
    return `<lens-select id="fw-${id}" aria-label="${name}">` + sorted.map(([v,t]) => `<option value="${esc(v)}">${esc(t)}</option>`).join("") + "</lens-select>";
  };
  const id = () => selected + ":" + base;
  const saved = () => report?.Defaults?.["Saved baseline"];
  const automatic = () => report?.Defaults?.[report.DefaultBaseline] || "";
  let manualBaseline = false;
  const build = key => key && key===saved() ? report.Saved : report?.Builds?.[report.IDs.indexOf(key)];
  function revisionEvidence(b) {
    let html=muted(b.Commit || "Exact checkout unconfirmed · historical evidence only");
    const v=b.Revision;
    if (!v?.SHA) return html;
    html+=muted("GitHub commit and committer time match the build manifest · "+b.RevisionHint);
    if (v.Head) {
      html+=muted("Merge parents · "+v.Base+" and "+v.Head);
      if (v.SameTree) html+=muted("The merge and the PR head have identical Git trees. The build remains attributed to the merge.");
    }
    return html;
  }
  const label = b => [b.Origin==="elf"?"ELF":b.Kind, b.Release || (b.Branch !== b.Kind && b.Branch), b.Board, b.Component, b.Variant, b.Commit.slice(0,10) || b.RevisionHint, b.Run ? "#"+b.Run+"."+b.Attempt : b.Artifact].filter(Boolean).join(" · ");
  async function get(part, params = {}, post = false) {
    const query = new URLSearchParams({part, build: host.build, since: host.since || "", ...params});
    const response = await fetch("/api/analysis/firmware?" + query, {
      method: post ? "POST" : "GET", headers: {"X-Lens-Token": host.token, "Content-Type":"application/json"}
    });
    const data = await response.json();
    if (!response.ok) throw Error(data.error || "Firmware unavailable");
    return data;
  }
  function countSummary() {
    const n = list(sides?.[1].Notes).length + list(sides?.[0].Notes).length;
    const issues = list(report?.Deltas?.[report.DefaultBaseline]).filter(d => d.Regression).length;
    count.textContent = issues ? plural(issues, "regression") : selected ? "Build ready" : n ? plural(n, "note") : report && sides ? "Review" : message ? "Unavailable" : "Checking…";
  }
  function location(p, old, revision, repository, captured = false) {
    if (!p.Path) return "";
    const f = (old && BY_OLD_PATH.get(p.Path)) || BY_PATH.get(p.Path);
    const text = p.Line ? (old ? "Old line " : "Line ") + p.Line : "Open file";
    const title = esc(p.Path + (p.Line ? ":"+p.Line : ""));
    const isDiff = revision == null || revision === (old ? report.Base : report.Head);
    if (f && isDiff && (!p.Line || rowsAt(f,p.Line,p.Line,old?"old":"new").length))
      return `<button class="link" data-fpath="${esc(f.path)}" data-line="${p.Line || 0}" data-old="${+old}" title="${title}">${text}</button>`;
    if (captured && p.Line)
      return `<button class="link" data-excerpt="${esc(p.Path)}" data-line="${p.Line}" data-side="${old?0:1}" title="${title}" aria-expanded="false">${text}</button>`;
    if (revision && repository && !repository.startsWith("local/"))
      return `<a target="_blank" rel="noreferrer" title="${title}" href="https://github.com/${esc(repository)}/blob/${revision}/${esc(p.Path.split("/").map(encodeURIComponent).join("/"))}${p.Line ? "#L"+p.Line : ""}">${text}</a>`;
    return p.Line ? esc(text) : "";
  }
  function notes(items, old) {
    const sourceLink = p => location(p,old,null,null,true);
    return [...byPath(list(items), n => n.Path)].map(([name,group]) => `<div class="file-group">${pathHTML(name)}` +
      group.map(n => box(row(sourceLink(n)+`<strong>${esc(n.Kind)}</strong>`)+`<code>${esc(n.Text)}</code>`+muted(n.Explanation)+
        list(n.Related).filter(p => p.Path!==name || p.Line!==n.Line).map(p=>row(pathHTML(p.Path)+sourceLink(p)+`<code>${esc(p.Text)}</code>`)).join(""))).join("")+"</div>").join("");
  }
  async function excerpt(button) {
    const {excerpt:path,line,side}=button.dataset;
    const target=button.closest(".fw-row");
    if (button.getAttribute("aria-expanded")==="true") {
      button.setAttribute("aria-expanded","false");
      target.nextElementSibling?.remove();
      return;
    }
    const pre=document.createElement("pre");
    pre.textContent="Reading captured lines…";
    target.after(pre);
    button.setAttribute("aria-expanded","true");
    try {
      const rows=await get("excerpt",{path,line,side});
      pre.innerHTML=rows.map(p=>{
        const code=esc(String(p.Line).padStart(4)+"  "+p.Text);
        return p.Line===+line ? "<strong>"+code+"</strong>" : code;
      }).join("\n");
    } catch (e) { pre.textContent=sentence(e); }
  }
  // Only group observations by their actual diff hunk. A similarly named
  // check elsewhere is not evidence that a removed check was replaced.
  function sourceComparison() {
    const hunks=new Map();
    sides.forEach((s,i)=>{
      for (const n of list(s.Notes)) {
        const f=(!i && BY_OLD_PATH.get(n.Path)) || BY_PATH.get(n.Path);
        const l=f && rowsAt(f,n.Line,n.Line,i?"new":"old")[0];
        if (!l) continue;
        const h=f.hunks[l.hi];
        if (!hunks.has(h)) hunks.set(h,{path:f.path,rows:[new Map(),new Map()]});
        hunks.get(h).rows[i].set(n.Line,n);
      }
    });
    const groups=[...hunks.values()].filter(g=>g.rows.every(m=>m.size));
    if (!groups.length) return "";
    return disclosure("Compare changed expressions",groups.map(({path,rows})=>{
      const [a,b]=rows.map(m=>[...m.values()].sort((x,y)=>x.Line-y.Line));
      return box(row(pathHTML(path)+location(a[0],true)+location(b[0],false))+
        changeRowsHTML(a.map(n=>n.Text),b.map(n=>n.Text)));
    }).join(""));
  }
  function layoutComparison() {
    const chosen = sides.map((s,i) => list(s.Units).find(u => u.Key === unit[i]));
    if (chosen.some(u => !u)) return "";
    const [a,b] = chosen;
    const before = checks.get(a.Key), after = checks.get(b.Key);
    if (!before?.Layouts || !after?.Layouts || a.File !== b.File) return "";
    const changed = changeRowsHTML(before.Layouts,after.Layouts);
    if (!changed || JSON.stringify(before.Layouts) === JSON.stringify(after.Layouts)) return "";
    return disclosure("Changed record layouts",muted("Clang output for the two selected translation units. Check their targets and options before interpreting offsets.")+changed);
  }
  function source() {
    if (!sides) return muted("Reading revision snapshots…");
    const s = sides[side], units = list(s.Units);
    const u = units.find(x => x.Key === unit[side]) || units[0];
    let html = row('<div class="seg" role="group" aria-label="Side of the change">'+[0,1].map(x => `<button class="${x===side?"on":""}" aria-pressed="${x===side}" data-side="${x}">${x?"After":"Before"}</button>`).join("")+
      `</div><code>${esc(s.Revision || "Source unavailable")}</code>`);
    html += limits(s.Limits);
    if (u) {
      unit[side] = u.Key;
      const checked = checks.get(u.Key);
      const touched = list(u.Headers).filter(path=>(side?BY_PATH:BY_OLD_PATH).has(path) || !side && BY_PATH.has(path));
      html += "<h3>Translation unit and build variant</h3>" +
        row(pick("unit","Translation unit",units.map(x=>[x.Key,[x.File,x.Board,x.Variant,x.Target,x.Config.slice(0,7)].filter(Boolean).join(" · ")]),u.Key)) +
        box(row(`<strong>${esc([u.Compiler,u.CompilerID,u.Standard,u.Target,u.CPU,u.ABI,u.Optimization].filter(Boolean).join(" · "))}</strong>`)+
        muted([u.Database,"directory "+u.Directory,...list(u.Defines),...list(u.Options)].join(" · "))+
        (touched.length ? row("<strong>Changed headers</strong>"+touched.map(pathHTML).join("")) : "")+
        disclosure("Include paths and captured headers", [...list(u.Quote),...list(u.Includes),...list(u.System),...list(u.Headers)].map(p=>row(pathHTML(p))).join(""))+
        limits(u.Limits)+(u.Missing?.length ? muted("Missing or conditional includes · "+u.Missing.join(", ")) : "")+
        (!u.Limits?.length && !checked ? btn("check",u.Key,"Check with Clang") : "")+
        (checked ? muted([checked.Compiler,checked.Status].filter(Boolean).join(" · "))+
          disclosure("Record layouts",list(checked.Layouts).map(x=>`<pre>${esc(x)}</pre>`).join(""))+
          layoutComparison()+disclosure("Types, conversions and bindings",notes(checked.Notes,!side)) : ""));
    }
    const outputs=list(report?.Builds).filter(b=>b.Commit && b.Commit===s.Revision && b.Kind!=="merge" &&
      (!u?.Board || b.Board===u.Board) && (!u?.Variant || b.Variant===u.Variant));
    if (outputs.length) html+=disclosure(u?.Board && u.Variant ? "Builds for this revision, board and variant" : "Builds for this revision",
      outputs.map(b=>row(btn("output",report.IDs[report.Builds.indexOf(b)],label(b)))).join(""));
    html+="<h3>Changed expressions and checks</h3>"+muted("Source spellings include conditional branches. Follow related lines to check which path applies.")+sourceComparison();
    return html + (notes(s.Notes,!side) || muted("No supported expressions found on this side."));
  }
  function tests() {
    const functions=[], files=[], partial=[];
    let executed=0, measured=0, added=0, taken=0, branches=0;
    for (const f of BY_PATH.values()) {
      if (f.lang!=="c") continue;
      for (const fn of list(f.c?.functions)) {
        if (!fn.new) continue;
        const outcomes=list(f._evidence?.get(fn.line)?.Tests).filter(t=>t.Function===fn.name);
        functions.push({Path:f.path,Line:fn.line,fn,outcomes,hit:functionHit(f,fn)});
      }
      if (!report?.Execution) continue;
      const misses=[];
      let hits=0;
      for (const hunk of f.hunks) for (const l of hunk.lines) {
        if (l.t!==1) continue;
        added++;
        const hit=f._execution?.Lines[l.n];
        if (hit===true) hits++;
        if (hit===false) misses.push(l.n);
        const counts=f._execution?.Branches?.[l.n];
        if (counts) {
          taken+=counts.Hit;
          branches+=counts.Total;
          if (counts.Hit<counts.Total) partial.push({Path:f.path,Line:l.n,...counts});
        }
      }
      measured+=hits+misses.length;
      executed+=hits;
      if (misses.length) files.push({path:f.path,misses});
    }
    let html="";
    if (report?.Execution) {
      const evidence=report.LocalCoverage?"Local LCOV · "+report.Head.slice(0,12):"LCOV · "+label(build(selected));
      html+="<h3>Changed C lines</h3>"+muted(evidence)+
        box(measured?`<strong>${fmt(executed)} of ${fmt(measured)} measured lines executed</strong>`:muted("No changed lines have execution counts."))+
        (branches?muted(fmt(taken)+" of "+fmt(branches)+" reported branches taken."):"")+
        (added>measured?muted(plural(added-measured,"added line")+" without counts, including any comments and declarations."):"")+
        (report.Execution.Skipped?muted(plural(report.Execution.Skipped,"unmatched coverage record")+" skipped."):"");
      if (partial.length) {
        html+="<h3>Untaken branches</h3>";
        for (const [path,items] of byPath(partial.slice(0,100),x=>x.Path)) {
          html+=`<div class="file-group">${pathHTML(path)}`+items.map(x=>row(location(x,false)+
            `<span>${fmt(x.Hit)} of ${fmt(x.Total)} taken</span>`)).join("")+"</div>";
        }
        if (partial.length>100) html+=muted("Showing the first 100 locations.");
      }
      if (files.length) html+="<h3>Lines with zero executions</h3>"+files.slice(0,100).map(({path,misses})=>
        `<div class="file-group">${pathHTML(path)}`+row(misses.slice(0,25).map(Line=>location({Path:path,Line},false)).join("")+
        (misses.length>25?muted(fmt(misses.length-25)+" more"):""))+"</div>").join("")+
        (files.length>100?muted("Showing the first 100 files."):"");
    }
    if (functions.length) {
      html+="<h3>New functions · "+fmt(functions.length)+"</h3>"+muted("Execution counts show which functions ran. A passing test requires a separate result.");
      const groups=byPath(functions.slice(0,250),x=>x.Path);
      for (const [path,items] of groups) {
        html+=`<div class="file-group">${pathHTML(path)}`+items.map(x=>{
          const status=x.hit===false?"Not executed":x.hit?"Executed":x.outcomes.length?"":"No test data";
          return box(row(location(x,false)+`<code>${esc(x.fn.name)}</code><strong class="${x.hit===false?"fw-bad":""}">${status}</strong>`)+
            x.outcomes.map(t=>row(`<span class="${t.Result==="failed"||t.Result==="uncovered"?"fw-bad":""}">${esc(t.Name)} · ${esc(t.Result)}</span>`)).join(""));
        }).join("")+"</div>";
      }
      if (functions.length>250) html+=muted("Showing the first 250 functions.");
    }
    const issues=list(report?.Inline?.Issues);
    if (issues.length) html+="<h3>Reported diagnostics</h3>"+issues.slice(0,100).map(x=>box(
      row(pathHTML(x.Path)+location(x,false))+`<strong>${esc(x.Tool||x.ID)}</strong> · ${esc(x.Text)}`)).join("")+
      (issues.length>100?muted("Showing the first 100 diagnostics."):"");
    return html;
  }

  function builds() {
    if (!report) return muted("Looking for compatible firmware…");
    const choices=list(report.Choices), loaded=new Set(list(report.Loaded));
    let html=row(btn("refresh",1,"Refresh builds")+`<span class="fw-muted">${esc(report.Head?.slice(0,12))}</span>`)+limits(report.Limits);
    if (report.Catalog) html+=row(btn("catalog",1,"Import local history")+muted("Verify cached reports and images · up to 128 MiB"));
    if (report.IDs?.length) html+=row(pick("build","Current build",[...(!selected?[["","Select a build"]]:[]),...report.IDs.map(key=>[key,label(build(key))])],selected));
    if (selected) {
      const b=build(selected);
      html+=box(`<strong>${esc(label(b))}</strong>`+muted([b.Toolchain,b.Optimization,b.Config,b.Workflow,b.Artifact].filter(Boolean).join(" · "))+
        (!b.Run || b.Repository.startsWith("local/") ? "" : `<a target="_blank" rel="noreferrer" href="https://github.com/${esc(b.Repository)}/actions/runs/${b.Run}/attempts/${b.Attempt}">Open workflow attempt</a>`)+
        disclosure("Build provenance",revisionEvidence(b)+muted("Image SHA-256 · "+b.Digest)+muted([b.Time,b.Analyzer,b.Adapter].filter(Boolean).join(" · "))));
      const pinned=saved()?.slice(6)||"";
      const save=b.Kind==="merge" || pinned===selected ? "" : btn("save",selected,pinned?"Replace saved baseline":"Save as baseline");
      // A button comes before its note, as with the other actions here. Clear sits in the saved baseline's own box.
      if (save) html+=row(save+muted("Kept on this computer for this repository and target"));
      if (b.Run && !b.Repository.startsWith("local/") && choices.some(c=>loaded.has(c.ID)&&c.Run===b.Run&&c.Name===b.Artifact)) {
        html+=row(btn("earlier",1,"Load earlier builds")+muted("Up to five matching archives · 64 MiB total"));
      }
      const options=Object.entries(report.Defaults || {}).sort(([a],[b])=>Number(b===report.DefaultBaseline)-Number(a===report.DefaultBaseline));
      for (const [k,v] of options) {
        const a=build(v);
        html+=box(row(`<strong>${esc(k)}</strong>`+(k===report.DefaultBaseline?'<span class="tag">Default</span>':"")+`<span>${esc(label(a))}</span>`+
          btn("compare",v,"Compare")+(v===saved()?btn("clear",pinned,"Clear baseline"):""))+
          list(report.Deltas[k]).map(d=>row(`<span class="${d.Regression?"fw-bad":""}">${esc(d.Name)} · ${esc(d.Removed?"Removed (was "+d.Before+")":d.After)}</span>`)).join(""));
      }
    }
    const groups=new Map();
    for (const key of list(report.IDs)) {
      const b=build(key);
      if (b.Kind==="merge") continue;
      const fields=[b.Board,b.Component,b.Variant,b.Config,b.Analyzer,b.Adapter];
      const group=JSON.stringify(fields);
      if (!groups.has(group)) groups.set(group,{key,fields,n:0});
      groups.get(group).n++;
    }
    const trends=[...groups.values()].filter(g=>g.n>1).sort((a,b)=>b.n-a.n);
    if (trends.length) html+="<h3>Available trends</h3>"+trends.map(g=>row(
      `<span>${esc(g.fields.filter(Boolean).join(" · "))}</span>`+btn("history",g.key,"View "+plural(g.n,"build")))).join("");
    if (choices.length) html+="<h3>Discovered artifacts</h3>"+choices.map(c=>row(`<span>${esc([c.Name,c.Commit.slice(0,10),fmt(c.Bytes)+" B"].filter(Boolean).join(" · "))}</span>`+
      (loaded.has(c.ID) ? "Loaded" : c.Expired ? "Expired" : c.Bytes>32*1024*1024 ? "Too large" : btn("import",c.ID,"Load")))).join("");
    if (report.Older) html+=row(btn("older",1,"Find older artifacts"));
    return html;
  }
  function trend() {
    const history=list(report.History);
    if (!history.length) return muted("No compatible history for this target.");
    const keys=[...new Set(history.flatMap(p=>Object.keys(p.Metrics)))].sort();
    if (!keys.length) return muted("No size measurements available.");
    if (!keys.includes(metric)) metric=keys[0];
    const points=history.slice(0,48).reverse(), max=Math.max(1,...points.map(p=>p.Metrics[metric]||0));
    const name=p=>[p.Release||p.Kind,p.Commit.slice(0,10),new Date(p.Time*1000).toISOString().slice(0,10),p.Metrics[metric]==null?"Gap":fmt(p.Metrics[metric])+" B",p.Partial?.includes(metric)?"partial estimate":""].filter(Boolean).join(" · ");
    const delta=(p,previous)=>{
      const x=p.Metrics[metric], y=previous?.Metrics[metric];
      if (x==null || y==null || p.Partial?.includes(metric) || previous.Partial?.includes(metric)) return "";
      const d=x-y;
      return !d?"No change":signed(d)+" B"+(y>0?" ("+(d>0?"+":"−")+(100*Math.abs(d)/y).toFixed(1)+"%)":"");
    };
    const growth=points.map((p,i)=>({p,prev:points[i-1],change:p.Metrics[metric]-points[i-1]?.Metrics[metric]}))
      .filter(x=>x.change>0&&!x.p.Partial?.includes(metric)&&!x.prev.Partial?.includes(metric)).sort((a,b)=>b.change-a.change)[0];
    return row(pick("metric","Trend metric",keys.map(k=>[k,k]),metric))+
      muted(label(build(selected)))+
      (growth?box(row("<strong>Largest recorded increase</strong> "+esc(delta(growth.p,growth.prev))+
        `<button class="btn" data-pair="${esc(growth.p.ID)}" data-from="${esc(growth.prev.ID)}">Inspect change</button>`)+muted(name(growth.prev)+" → "+name(growth.p))):"")+
      muted("Recorded builds, oldest first. Stripes indicate partial stack estimates. Select a build to compare it.")+
      '<div class="fw-plot">'+points.map(p=>`<button class="fw-bar${p.Partial?.includes(metric)?" partial":""}" title="${esc(name(p))}" aria-label="${esc(name(p))}" aria-pressed="${base===p.ID}" data-compare="${p.ID}">${p.Kind==="release"?"R":p.Kind==="main"?"M":""}${p.Metrics[metric]==null?"–":`<i style="height:${Math.max(1,90*p.Metrics[metric]/max)}%"></i>`}</button>`).join("")+
      "</div>"+history.map((p,i)=>row(btn("compare",p.ID,name(p))+(delta(p,history[i+1])?muted(delta(p,history[i+1])):"")+(!p.URL || build(p.ID).Repository.startsWith("local/") ? "" : `<a href="${esc(p.URL)}" target="_blank" rel="noreferrer">Run</a>`)+muted([p.Toolchain,p.Optimization].filter(Boolean).join(" · ")))).join("");
  }


  function symbolContributors(d,link) {
    const up=list(d.Comparison.Increases), down=list(d.Comparison.Decreases);
    if (!up.length && !down.length) return "";
    const scale=Math.max(up[0]?.Change||0, -(down[0]?.Change||0));
    const sizes=n=>n==null?"absent":fmt(n)+" B";
    const render=(x)=>{
      const detail=[x.Section,sizes(x.Before)+" → "+sizes(x.After)].join(" · ");
      const key=["symbol",x.Path,x.Scope,x.Name].join("/");
      const title="History for "+x.Name+" · "+detail;
      return `<div class="fw-contribution">
        <button class="fw-symbol" data-series="${esc(key)}" title="${esc(title)}">
          <code>${esc(x.Name)}</code>
          <span class="fw-track"><i class="${x.Change<0?"shrink":""}" style="width:${100*Math.abs(x.Change)/scale}%"></i></span>
          <strong>${signed(x.Change)} B</strong>
        </button>${muted(detail)}${link(x,x.After==null?d.Baseline?.Build:d.Current.Build)}</div>`;
    };
    return "<h3>Largest symbol changes</h3>"+muted("Select a bar for its history. Symbols can share space, so their changes may differ from region totals.")+
      up.map(render).join("")+down.map(render).join("");
  }

  function changes() {
    const d=details.get(id()), history=list(report.History);
    const pinned=saved()?[[saved(),"Saved baseline · "+label(report.Saved)]]:[];
    const select=row(pick("base","Pinned baseline",[["","No baseline"],...pinned,...history.filter(p=>p.ID!==selected).map(p=>[p.ID,label(build(p.ID))])],base));
    if (!d) return select+muted("Loading comparison…");
    const r=d.Current, b=r.Build;
    const link=(x,a)=>x.Path&&a ? row(pathHTML(x.Path)+(a.Commit?location(x,a.Commit===report.Base,a.Commit,a.Repository):"")) : "";
    let html=select+muted("Current · "+label(b))+limits(r.Limits)+limits(d.Comparison.Limits);
    if (d.Baseline) {
      const a=d.Baseline.Build;
      html+=disclosure("Baseline evidence",revisionEvidence(a)+
        muted([a.Time,a.Config,a.Toolchain,a.Optimization,a.Workflow,a.Artifact].filter(Boolean).join(" · "))+
        muted("Image SHA-256 · "+a.Digest)+limits(d.Baseline.Limits));
    }
    // Regressions and Other changes list the findings that changed. Findings keeps the rest.
    const findings=list(d.Comparison.Findings).filter(x=>!x.InChanges);
    if (findings.length) {
      html+="<h3>Findings</h3>";
      const finding=x=>{
        const a=x.BaselineOnly?d.Baseline?.Build:b;
        return box(row((a?.Commit?location(x,a.Commit===report.Base,a.Commit,a.Repository):"")+`<span><strong>${esc(x.Tool||x.ID)}</strong> · ${esc(x.Text)}</span>`)+
          (x.BaselineOnly && x.Status==="Uncompared"?muted("Only reported in the baseline"):""));
      };
      // Findings in files are listed by file, those without one first.
      for (const status of ["New","Worsened","Existing","Improved","Resolved","Uncompared"]) {
        const items=findings.filter(x=>x.Status===status);
        if (!items.length) continue;
        const files=[...byPath(items,x=>x.Path||"")].sort(([a],[b])=>Number(!!a)-Number(!!b));
        html+=disclosure(status+" · "+fmt(items.length),files.map(([path,group])=>path ?
          `<div class="file-group">${pathHTML(path)}${group.map(finding).join("")}</div>` : group.map(finding).join("")).join(""));
      }
    }
    const delta=list(d.Comparison.Changes);
    const digests=list(d.Comparison.DigestChanges);
    const renderDelta=x=>box(`<strong class="${x.Regression?"fw-bad":""}">${esc(x.Kind)} · ${esc(x.Name)}</strong>`+
      changeRowsHTML(x.Before?[x.Before]:[],x.After?[x.After]:[])+link(x,x.Removed?d.Baseline?.Build:b));
    const groups=[["Regressions",delta.filter(x=>x.Regression)],["Other changes",delta.filter(x=>!x.Regression && x.Kind!=="instruction")],["Instruction changes",delta.filter(x=>x.Kind==="instruction")]];
    for (const [title,items] of groups) {
      if (title==="Other changes") html+=symbolContributors(d,link);
      if (!items.length) continue;
      html+=`<h3>${title} · ${fmt(items.length)}</h3>`;
      const start=Math.min(page*50,Math.floor((items.length-1)/50)*50);
      html+=items.slice(start,start+50).map(renderDelta).join("");
    }
    const pages=Math.ceil(Math.max(...groups.map(x=>x[1].length))/50);
    if (pages>1) html+=row((page?btn("page",page-1,"Previous"):"")+(page+1<pages?btn("page",page+1,"Next"):""));
    if (digests.length) {
      const start=digestPage*50;
      const controls=digests.length>50 ? row((start ? btn("digest-page",digestPage-1,"Previous") : "")+
        `<span>${fmt(start+1)}–${fmt(Math.min(start+50,digests.length))} of ${fmt(digests.length)}</span>`+
        (start+50<digests.length ? btn("digest-page",digestPage+1,"Next") : "")) : "";
      html+=disclosure("Same-size symbols with changed bytes · "+fmt(digests.length),
        muted("Size and section stayed the same. Relinking can change addresses in the image.")+
        controls+digests.slice(start,start+50).map(renderDelta).join(""));
    }
    if (d.Baseline && !delta.length && !digests.length) html+=muted(d.Comparison.Limits?.length || r.Limits?.length || d.Baseline.Limits?.length ?
      "No differences established. Some evidence is unavailable or incomplete." : "No differences in comparable evidence.");
    html+="<h3>Memory</h3>"+list(r.Regions).map(x=>row(`<strong>${esc(x.Space)} · ${esc(x.Name)}</strong> ${fmt(x.Used)} B`+
      (x.Capacity==null?" · capacity unknown":` / ${fmt(x.Capacity)} B · `+(x.Used>x.Capacity ?
        `<strong class="fw-bad">${fmt(x.Used-x.Capacity)} B over</strong>` : `${fmt(x.Capacity-x.Used)} B free`)))).join("")+
      row(Object.entries(r.Sections||{}).map(([k,n])=>`<span>${esc(k)} · ${fmt(n)} B</span>`).join(""));
    const symbols=list(r.Symbols), files=new Map();
    for (const x of symbols) files.set(x.Path,(files.get(x.Path)||0)+x.Bytes);
    if (symbols.length) {
      const tiles=[...files].sort((a,b)=>b[1]-a[1]).slice(0,32);
      html+="<h3>Attributed symbols</h3>"+muted("Select a file to see its symbols. Aliases can overlap. Equal sizes alone do not establish equal code.")+
        '<div class="fw-map">'+tiles.map(([path,n])=>`<button class="fw-tile" style="flex:${n} 1 5%" data-filter="${esc(path)}" title="${esc(path||"Unknown source")} · ${fmt(n)} B">${esc(path||"Unknown")} · ${fmt(n)} B</button>`).join("")+"</div>"+
        row(pick("filter","Filter symbols",[["*","All files"],...[...files.keys()].map(p=>[p,p||"Unknown source"])],filter))+(filter&&filter!=="*"?btn("series","file/"+filter,"File history"):"")+
        disclosure("Source and symbol sizes", symbols.filter(x=>filter==="*"||filter===x.Path).sort((a,b)=>b.Bytes-a.Bytes).slice(0,200).map(x=>row(`<code>${esc(x.Name)}</code> ${fmt(x.Bytes)} B · ${esc(x.Scope)} · ${esc(x.Section)}`+link(x,b)+btn("series",["symbol",x.Path,x.Scope,x.Name].join("/"),"Trend"))).join(""));
    }
    if (r.Graph?.Nodes?.length) {
      const g=r.Graph;
      html+="<h3>Call graph · "+esc(g.ISA)+"</h3>"+muted([plural(g.Nodes.length,"function"),g.Direct?plural(g.Direct,"direct call")+(g.Tail?" ("+fmt(g.Tail)+" tail)":""):"",g.Indirect?plural(g.Indirect,"indirect transfer"):""].filter(Boolean).join(" · "))+
        '<details id="fw-calls"><summary>Explore calls and frames</summary>'+
        row('<div class="search-wrap"><input type="search" aria-label="Filter functions" placeholder="Filter functions" id="fw-function"></div>')+
        '<div id="fw-nodes"></div></details>';
    }
    if (r.Stacks?.length) html+="<h3>Stack paths</h3>"+muted("Partial paths cannot establish an upper bound. Static estimates cannot establish stack safety.")+
      r.Stacks.map(x=>{
        const frames=list(x.Frames), bytes=x.Depth??frames.reduce((n,f)=>n+(f.Bytes||0),0);
        const partial=!x.Complete||x.Recursive||x.Unresolved?.length||!frames.length||frames.some(f=>!f.Origin||f.Bytes==null);
        return box(`<strong>${esc(x.Context)} · ${esc(x.Name)}</strong> · ${x.Depth!=null||frames.some(f=>f.Bytes!=null)?fmt(bytes)+" B":"Unknown"}${x.Allocation!=null?" / "+fmt(x.Allocation)+" B allocated":""} · ${partial?"Partial":x.Native?"Static estimate":"Reported complete"}`+
          (x.Recursive?muted("Recursion reported"):"")+(x.Unresolved?.length?muted("Unresolved · "+x.Unresolved.join(", ")):"")+
          disclosure("Frame evidence",frames.map(f=>row(`<code>${esc(f.Name)}</code> ${f.Bytes==null?"Unknown":fmt(f.Bytes)+" B"} · ${esc(f.Origin||"Unknown origin")}`)).join("")));
      }).join("");
    if (r.Package) html+="<h3>Package</h3>"+box(esc(r.Integrity)+" · "+esc(r.Signature)+muted("Debug · "+(r.Package.Debug??"unknown")+" · Hardware · "+(r.Package.Hardware?.join(", ")||"unknown"))+muted("SHA-256 · "+r.Package.Digest));
    return html+disclosure("Function tests",list(r.Tests).map(t=>row(esc([t.Function,t.Name,t.Result].join(" · "))+link(t,b))).join(""))+
      disclosure("Platform entries and protocol values",list(r.Entries).map(e=>row(`<strong>${esc(e.Kind)} · ${esc(e.Group)}</strong> ${esc([e.Name,e.Value,e.Handler].filter(Boolean).join(" · "))}`+link(e,b))).join(""))+
      disclosure("Artifact identity",muted("Archive SHA-256 · "+r.ArchiveDigest)+muted("Schema "+r.Schema+" · "+(r.ArtifactID||"Local import")));
  }
  // Build just the visible page, on demand, even on large images.
  function showCalls(start=0) {
    const nodes=details.get(id())?.Current.Graph?.Nodes;
    if (!nodes) return;
    const term=$("#fw-function").value.trim().toLowerCase();
    const matches=term?nodes.filter(n=>n.Name.toLowerCase().includes(term)):nodes;
    const end=Math.min(start+40,matches.length);
    // A pager only when there is more than one page, as for the changed-bytes list.
    const pager=matches.length>40 ? row((start?btn("calls",start-40,"Previous"):"")+
      `<span>${fmt(start+1)}–${fmt(end)} of ${fmt(matches.length)}</span>`+(end<matches.length?btn("calls",end,"Next"):"")) : "";
    $("#fw-nodes").innerHTML=(matches.length?pager:muted("No matching functions"))+
      matches.slice(start,end).map(n=>box("<strong>"+esc(n.Name)+"</strong> · "+fmt(n.Frame)+" B"+
        (n.Uncertain?" · uncertain frame or control flow":"")+(n.Missing?" · unknown target":"")+(n.Indirect?" · "+n.Indirect+" indirect":"")+
        list(n.Calls).slice(0,40).map(e=>row(esc((e.Tail?"Tail call → ":"→ ")+(nodes[e.To]?.Name||"unknown"))+" · "+fmt(e.Live)+" B live")).join("")+
        (n.Calls?.length>40?muted("Showing 40 of "+fmt(n.Calls.length)+" direct calls"):""))).join("");
  }
  body.addEventListener("toggle",e=>{if(e.target.id==="fw-calls" && e.target.open) showCalls();},true);
  body.addEventListener("input",e=>{if(e.target.id==="fw-function") showCalls();});
  // The elements that a redraw replaces, each named by what it says and its number among those that say the same.
  function named(selector, says) {
    const seen=new Map();
    return [...body.querySelectorAll(selector)].map(x=>{
      const text=says(x), n=seen.get(text)||0;
      seen.set(text,n+1);
      return [text+"\n"+n,x];
    });
  }
  const summaries=()=>named("details > summary",s=>s.textContent);
  const controls=()=>named("a,button,input,summary",x=>x.closest("lens-select")?.id || x.id || Object.keys(x.dataset)+x.textContent);
  function draw() {
    countSummary();
    if (!dialog.open) return;
    const hasTests=report?.Execution || report?.Inline?.Issues?.length || [...BY_PATH.values()].some(f=>f.c?.functions?.some(fn=>fn.new));
    const tabs=["Source",...(hasTests?["Tests"]:[]),"Builds",...(selected?["Changes","History"]:[])];
    if (!tabs.includes(tab)) tab="Builds";
    const scroll=body.scrollTop;
    const open = new Set(summaries().filter(([,s])=>s.parentElement.open).map(([name])=>name));
    // What the reader typed stays, and the keyboard keeps its place: on the same control, or else on the view it led to.
    const typed=$("#fw-function")?.value, focused=controls().find(([,x])=>x===document.activeElement)?.[0];
    body.innerHTML='<div class="seg fw-tabs" role="group" aria-label="C and firmware: view">'+tabs.map(t=>`<button class="${t===tab?"on":""}" aria-pressed="${t===tab}" data-tab="${t}">${t}</button>`).join("")+"</div>"+
      (pending.size?muted("Working…"):"")+(message?muted(sentence(message)):"")+({Source:source,Tests:tests,Builds:builds,Changes:changes,History:trend})[tab]();
    if (typed && $("#fw-function")) $("#fw-function").value=typed;
    for (const [name,summary] of summaries()) if (open.has(name)) summary.parentElement.open=true;
    if (focused) (new Map(controls()).get(focused) || body.querySelector("[data-tab][aria-pressed=true]")).focus({preventScroll:true});
    body.scrollTop=scroll;
  }
  async function load(part, params = {}, {compareFrom, showHistory} = {}) {
    const group = part==="check" ? params.key : part==="details" ? "details" : "history";
    const token = Symbol();
    pending.set(group,token);
    message=""; draw();
    try {
      const edit=part==="save-baseline" || part==="clear-baseline";
      const result=await get(part,params,edit || ["refresh","import","check","older","catalog","earlier"].includes(part));
      if (token!==pending.get(group)) return;
      if (part==="check") checks.set(params.key,result);
      else if (part==="series") {
        if (selected!==params.selected) return;
        for (const p of list(report.History)) {
          for (const k of Object.keys(p.Metrics)) if (k.startsWith("file/")||k.startsWith("symbol/")) delete p.Metrics[k];
          if (Object.hasOwn(result,p.ID)) p.Metrics[params.metric]=result[p.ID];
        }
        if (!Object.keys(result).length) {
          message="No unambiguous measurements for this series.";
          return;
        }
        metric=params.metric;
        navigate("History");
      }
      else if (part==="details") {
        if (details.size>=4) details.delete(details.keys().next().value);
        details.set(params.selected+":"+params.base,result);
      }
      else {
        const keep=selected===result.Selected && part!=="refresh" && !edit;
        // Settings and imported coverage can change independently of the
        // image digest. Never reuse an earlier comparison after a refresh.
        if (edit || part==="refresh" || part==="catalog") {
          details.clear();
          pending.delete("details");
        }
        report=result; selected=result.Selected;
        if (!keep || base && base!==saved() && !list(report.IDs).includes(base)) manualBaseline=false;
        if (!manualBaseline && (!keep || base!==automatic())) {
          base=automatic();filter="*";page=digestPage=0;
        }
        setFirmwareEvidence(report.Inline,selected?label(build(selected)):"", report.Execution,report.LocalCoverage?"Local LCOV":"LCOV");
        if (showHistory && selected) { metric="flash"; navigate("History"); }
        if (compareFrom && list(report.History).some(p=>p.ID===compareFrom)) {
          manualBaseline=true; base=compareFrom; navigate("Changes");
        } else if (tab==="Changes" && selected && !details.has(id())) {
          load("details",{selected,base});
        }
      }
    } catch(e) { if (token===pending.get(group)) message=e.message; }
    finally { if (token===pending.get(group)) {pending.delete(group); draw();} }
  }
  function navigate(t) {
    tab=t; body.scrollTop=0; page=digestPage=0;
    if (tab==="Changes" && !details.has(id())) load("details",{selected,base});
    else draw();
  }
  body.addEventListener("change",e=>{
    const v=e.target.value;
    switch(e.target.id){
      case "fw-unit": unit[side]=v;break;
      case "fw-build": return load("history",{selected:v});
      case "fw-base": manualBaseline=true; base=v;return navigate("Changes");
      case "fw-metric":metric=v;break;
      case "fw-filter":filter=v;break;
      default:return;
    }
    draw();
  });
  body.addEventListener("click",e=>{
    const control=e.target.closest("button"), d=control?.dataset;
    if (!d) return;
    if (d.excerpt) return excerpt(control);
    if (d.tab) return navigate(d.tab);
    if (d.output) {
      navigate("Builds");
      return load("history",{selected:d.output});
    }
    if (d.check) return load("check",{key:d.check});
    if (d.import) return load("import",{id:d.import,selected});
    if (d.calls!=null) return showCalls(+d.calls);
    if (d.save) return load("save-baseline",{selected,expected:saved()?.slice(6)||""});
    if (d.clear) return load("clear-baseline",{selected,expected:d.clear});
    if (d.refresh) return load("refresh");
    if (d.earlier) return load("earlier",{selected});
    if (d.older) return load("older",{selected});
    if (d.catalog) return load("catalog",{selected});
    if (d.series) return load("series",{selected,metric:d.series});
    if (d.history) return load("history",{selected:d.history},{showHistory:true});
    if (d.pair) return load("history",{selected:d.pair},{compareFrom:d.from});
    if (d.compare) {
      if (d.compare===selected) return navigate("Builds");
      manualBaseline=true; base=d.compare;return navigate("Changes");
    }
    if (d.fpath) {
      const f=BY_PATH.get(d.fpath), l=rowsAt(f,+d.line,+d.line,+d.old?"old":"new")[0];
      dialog.close();goFile(f);if(l)revealLine(f,l.hi,l.li,false);
      return;
    }
    if (d.side!=null) side=+d.side;
    else if (d.digestPage!=null) digestPage=+d.digestPage;
    else if (d.page!=null) {page=+d.page;body.scrollTop=0;}
    else if (d.filter!=null) filter=d.filter;
    else return;
    draw();
  });
  $("#firmware-close").onclick=()=>dialog.close();
  button.onclick=()=>{dialog.showModal();draw();};
  requestAnimationFrame(()=>requestAnimationFrame(()=>{
    get("source").then(result=>{sides=result;draw();}).catch(e=>{message=e.message;draw();});
    load("history");
  }));
  return draw;
}
