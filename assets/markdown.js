// Markdown as the page draws it: what people and bots write on GitHub, what the agent writes in the chat, and commit
// messages. All of it comes from elsewhere, so every character is escaped and every element is made here: no comment
// can bring a tag, an attribute or an address of its own. A Markdown file in the change is drawn by another renderer,
// which only the pages that have one carry (formatted-diff.js).
function markdownRenderer({esc, clamp, uiIcon, colourCode, keepDetails}) {
  // A finished piece of HTML waits outside the text, as its number between two characters that no text keeps (they're
  // for private use), so that what comes after leaves it alone. The others stand for what HTML says and Markdown can't:
  // a line break, and where a fold, its words and a quote start and end.
  const [PIECE, BLOCK, END, BREAK, FOLD, FOLD_OPEN, FOLD_END, WORDS, WORDS_END, QUOTE, QUOTE_END] =
    Array.from({length: 11}, (_, i) => String.fromCharCode(0xE000 + i));
  const OWN = new RegExp(`[${PIECE}-${QUOTE_END}]`, "g");
  const PIECES = new RegExp(`[${PIECE}${BLOCK}](\\d+)${END}`, "g");
  const hold = (R, html, raw = "", mark = PIECE) => {
    R.raw.push(raw);
    return mark + (R.pieces.push(html) - 1) + END;
  };
  // Puts the pieces back, and those inside them. plain gives the text they were made from.
  const release = (R, html) => html.replace(PIECES, (m, n) => release(R, R.pieces[n]));
  const plain = (R, text) => text.replace(PIECES, (m, n) => R.raw[n]).replace(OWN, " ");

  const ENTITIES = {amp: "&", lt: "<", gt: ">", quot: '"', apos: "'", nbsp: "\xa0"};
  const decode = text => text.replace(/&(?:#(\d{1,7})|#x([\da-f]{1,6})|(amp|lt|gt|quot|apos|nbsp));/gi, (m, dec, hex, name) => {
    if (name) return ENTITIES[name.toLowerCase()];
    const code = dec ? +dec : parseInt(hex, 16);
    return code > 0 && code <= 0x10ffff ? String.fromCodePoint(code) : m;
  }).replace(OWN, "");
  // GitHub's names for the emoji that bots and reviewers write most; another name stays as it is.
  const EMOJI = new Map((":+1: 👍 :-1: 👎 :thumbsup: 👍 :thumbsdown: 👎 :white_check_mark: ✅ :heavy_check_mark: ✔️ :x: ❌ " +
    ":ballot_box_with_check: ☑️ :heavy_minus_sign: ➖ :heavy_plus_sign: ➕ :warning: ⚠️ :no_entry: ⛔ :no_entry_sign: 🚫 " +
    ":rotating_light: 🚨 :hourglass: ⌛ :hourglass_flowing_sand: ⏳ :construction: 🚧 :bug: 🐛 :memo: 📝 :pencil: 📝 :pencil2: ✏️ " +
    ":book: 📖 :books: 📚 :link: 🔗 :tada: 🎉 :rocket: 🚀 :sparkles: ✨ :star: ⭐ :star2: 🌟 :fire: 🔥 :boom: 💥 :zap: ⚡ :sunny: ☀️ " +
    ":heart: ❤️ :broken_heart: 💔 :100: 💯 :eyes: 👀 :bulb: 💡 :mag: 🔍 :lock: 🔒 :key: 🔑 :package: 📦 :recycle: ♻️ :wrench: 🔧 " +
    ":hammer: 🔨 :gear: ⚙️ :computer: 💻 :robot: 🤖 :art: 🎨 :label: 🏷️ :pushpin: 📌 :chart_with_upwards_trend: 📈 " +
    ":chart_with_downwards_trend: 📉 :arrow_up: ⬆️ :arrow_down: ⬇️ :arrow_right: ➡️ :information_source: ℹ️ :question: ❓ " +
    ":exclamation: ❗ :red_circle: 🔴 :green_circle: 🟢 :yellow_circle: 🟡 :large_blue_circle: 🔵 :thinking: 🤔 :smile: 😄 " +
    ":smiley: 😃 :wink: 😉 :pray: 🙏 :clap: 👏 :wave: 👋 :ok_hand: 👌 :muscle: 💪 :slightly_smiling_face: 🙂 :sweat_smile: 😅 " +
    ":joy: 😂 :sob: 😭 :see_no_evil: 🙈 :ship: 🚢 :test_tube: 🧪").match(/\S+ \S+/g).map(pair => pair.split(" ")));

  // Code and comments ------------------------------------------------------------------------------------------------

  // Code, which nothing else may touch, and in GitHub's text the comments, which GitHub doesn't show, and what HTML
  // says is code. They're found from left to right: a comment can quote code, and code can hold a comment.
  const FENCE = /^([ \t>]*(?:(?:[-*+]|\d{1,9}[.)])[ \t]+)*)(`{3,}(?![^\n]*`)|~{3,})([^\n]*)([\s\S]*?)(?:\n[ \t>]*\2[`~]*[ \t]*$|(?![\s\S]))/;
  const SPAN = /(?<!`)(`+)(?!`)([\s\S]*?[^`])\5(?!`)/;
  const TAGGED = /<pre\b[^<>]*>([\s\S]*?)<\/pre>|<(code|kbd|samp|tt)\b[^<>]*>([\s\S]*?)<\/\8>|<!--[\s\S]*?-->|^ {0,3}<!--[\s\S]*/;
  const APART = new RegExp(`${FENCE.source}|${SPAN.source}`, "gim"), APART_HTML = new RegExp(`${APART.source}|${TAGGED.source}`, "gim");
  // Where the words of a paragraph end, which code in them doesn't cross: an empty line, or a line that starts a block.
  const NEXT_BLOCK = /\n[ \t>]*(?:\n|[-*+][ \t]|\d{1,9}[.)][ \t]|#{1,6}[ \t]|\||`{3})/;

  function setApart(src, R) {
    const find = R.html ? APART_HTML : APART;
    let out = "", at = 0;
    find.lastIndex = 0;
    for (let m; (m = find.exec(src));) {
      const [all, lead, fence, info, body, ticks, code, pre, tag, words] = m;
      let piece = "";  // a comment's
      if (fence) {
        const lines = body ? unled(body, lead) : [], lang = ((/^\s*\{?\.?([\w+#-]+)/.exec(info) || [])[1] || "").toLowerCase();
        piece = lead + hold(R, R.fence?.(lang, lines) || `<pre>${colourCode(lines, lang)}</pre>`, lines.join("\n"), BLOCK);
      } else if (ticks) {
        // Marks with a block's start between them don't pair, nor do those on either side of a pipe in a table's row.
        // A mark after a backslash is a character.
        const slashes = m.index - src.slice(0, m.index).replace(/\\+$/, "").length;
        if (slashes % 2) { find.lastIndex = m.index + 1; continue; }
        if (NEXT_BLOCK.test(code) || (/^\s*\||\|\s*$/.test(code) && /^[ \t>]*\|/.test(src.slice(src.lastIndexOf("\n", m.index) + 1, m.index)))) {
          find.lastIndex = m.index + ticks.length;
          continue;
        }
        piece = codeSpan(code.replace(/\n[ \t>]*/g, " ").replace(/^ (.*[^ ].*) $/, "$1"), R);
      } else if (pre != null) {
        const text = decode(plain(R, pre).replace(/<[^>]*>/g, "")).replace(/^\n|\n$/g, "");
        piece = `\n\n${hold(R, `<pre>${esc(text)}</pre>`, text, BLOCK)}\n\n`;
      } else if (words != null) {
        const text = decode(plain(R, words).replace(/<[^>]*>/g, ""));
        piece = tag.toLowerCase() === "kbd" ? hold(R, `<kbd>${esc(text)}</kbd>`, text) : codeSpan(text, R);
      }
      out += src.slice(at, m.index) + piece;
      at = m.index + all.length;
    }
    return out + src.slice(at);
  }

  // Lines indented by four after an empty one are code too, unless they belong to a list.
  function indented(text, R) {
    if (!/^(?: {4}|\t)/m.test(text)) return text;
    const lines = text.split("\n"), out = [];
    let fence = "", tagged = false, list = false, empty = true;
    for (let i = 0; i < lines.length; i++) {
      const line = lines[i], mark = (/^[ \t>]*(?:(?:[-*+]|\d{1,9}[.)])[ \t]+)*(`{3,}(?![^\n]*`)|~{3,})/.exec(line) || [])[1] || "";
      if (fence ? mark.startsWith(fence) : mark) fence = fence ? "" : mark;
      if (/<pre\b/i.test(line)) tagged = true;
      if (/<\/pre>/i.test(line)) tagged = false;
      if (empty && !fence && !mark && !tagged && !list && /^(?: {4}|\t)\s*\S/.test(line)) {
        let end = i + 1;
        for (let j = end; j < lines.length && (!lines[j].trim() || /^(?: {4}|\t)/.test(lines[j])); j++) if (lines[j].trim()) end = j + 1;
        const code = lines.slice(i, end).map(row => row.replace(/^(?: {1,4}|\t)/, "")).join("\n");
        out.push(hold(R, `<pre>${esc(code)}</pre>`, code, BLOCK));
        i = end - 1;
        empty = false;
        continue;
      }
      if (line.trim() && !fence) list = /^\s*(?:[-*+]|\d{1,9}[.)])[ \t]/.test(line) || (list && !(empty && !/^[ \t]/.test(line)));
      empty = !line.trim();
      out.push(line);
    }
    return out.join("\n");
  }

  // The lines of a fenced block, without the quote marks and the indent of the list that it's in.
  function unled(body, lead) {
    const quotes = lead.split(">").length - 1;
    const indent = lead.slice(lead.lastIndexOf(">") + 1).replace(/\t/g, "    ").length - (quotes ? 1 : 0);
    return body.slice(1).split("\n").map(line => {
      for (let i = 0; i < quotes; i++) line = line.replace(/^ {0,3}> ?/, "");
      return line.replace(/^ */, spaces => spaces.slice(Math.max(0, indent)));
    });
  }

  // Code that names a file or a commit of the change is a link to it.
  function codeSpan(text, R) {
    const html = `<code>${esc(text)}</code>`, to = R.file?.(text), sha = !to && R.commit?.(text);
    return hold(R, to ? fileLink(to, html) : sha ? anchor(commitURL(R, sha), html) : html, text);
  }
  const fileLink = (to, html) => `<a href="#" data-goto="${esc(to)}" title="Go to ${esc(to.replace(/:(\d+)$/, " line $1"))}">${html}</a>`;

  // HTML ------------------------------------------------------------------------------------------------------------

  // What GitHub's text says in HTML, as Markdown or as marks of its own: bots fold and tabulate with it, and a picture
  // that someone pastes is an <img>. Tags that say nothing here go, and what isn't HTML, such as Map<String>, stays.
  const TAGS = "details summary blockquote hr br h1 h2 h3 h4 h5 h6 p div section center dl dt dd ul ol li".split(" ");
  const ATTRS = `((?:[^<>"']|"[^"]*"|'[^']*')*)`;  // what's in a tag after its name
  const STRUCTURE = new RegExp(`<(/?)(${TAGS.join("|")})\\b${ATTRS}>`, "gi");
  const GONE = new RegExp(`</?(?:${TAGS.join("|")}|a|b|strong|i|em|s|del|strike|u|ins|mark|sub|sup|small|big|span|font|code|kbd|samp|tt|` +
    "pre|img|picture|source|video|audio|table|thead|tbody|tfoot|tr|td|th|caption|colgroup|col|relative-time|g-emoji|wbr|abbr|q|cite)\\b" + ATTRS + ">", "gi");
  const IMG = new RegExp(`<img\\b${ATTRS}>`, "gi"), LINKED = new RegExp(`<a\\b${ATTRS}>([\\s\\S]{0,4000}?)</a\\s*>`, "gi");
  const PICTURE = new RegExp(`<picture\\b${ATTRS}>([\\s\\S]{0,4000}?)</picture>`, "gi");
  const STYLES = {b: "b", strong: "b", i: "i", em: "i", s: "s", del: "s", strike: "s", sub: "sub", sup: "sup"};
  const attr = (R, tag, name) => decode(plain(R, (new RegExp(`\\s${name}\\s*=\\s*(?:"([^"]*)"|'([^']*)'|([^\\s"'>]+))`, "i").exec(tag) || [])
    .slice(1).find(value => value != null) || ""));
  // Pictures that people attached. Others are a bot's icons and badges, which their words stand for.
  const ATTACHED = /^https:\/\/(?:github\.com\/(?:user-attachments|[\w.-]+\/[\w.-]+)\/assets\/|(?:private-)?user-images\.githubusercontent\.com\/)/;
  // A picture is a link to it: the page loads nothing from elsewhere, and GitHub shows a private repository's pictures
  // only to a browser that's signed in there.
  const pictureLink = (alt, url) => `<a class="md-pic" href="${esc(url)}" target="_blank" rel="noopener">` +
    uiIcon('<rect x="2" y="3" width="12" height="10" rx="1.5"/><circle cx="5.5" cy="6.5" r="1"/><path d="m2.5 12 3.5-3 2 1.5 3-3L14 10"/>') +
    `${!alt.trim() || /^image$/i.test(alt) ? "Picture" : esc(alt)}</a>`;
  // Whether these words are part of one paragraph, so that a tag around them can be too.
  const inPlace = words => !/\n[ \t>]*\n/.test(words) && !words.split("\n").slice(1).some(starts) && words.search(STRUCTURE) < 0;

  function fromHTML(text, R) {
    text = text.replace(PICTURE, (m, attrs, inner) => (inner.match(IMG) || [""])[0]);
    for (const names of ["i|em", "b|strong", "s|del|strike", "sub|sup"]) {
      text = text.replace(new RegExp(`<(${names})(?:\\s[^<>]*)?>([\\s\\S]{0,4000}?)</\\1\\s*>`, "gi"), (m, name, words) => {
        const tag = STYLES[name.toLowerCase()];
        return words.trim() && inPlace(words) ? hold(R, `<${tag}>`) + words + hold(R, `</${tag}>`) : words;
      });
    }
    text = text.replace(LINKED, (m, attrs, words) => {
      const said = words.replace(IMG, img => attr(R, img, "alt") || "Picture").replace(GONE, "");
      return said.trim() ? linked(attr(R, attrs, "href"), said, R) : "";
    }).replace(IMG, tag => {
      const alt = attr(R, tag, "alt").replace(/\s+/g, " ").trim(), src = attr(R, tag, "src");
      return ATTACHED.test(src) ? hold(R, pictureLink(alt, src), alt || "Picture") : hold(R, esc(alt), alt);
    });
    // The innermost table first, as a cell can hold another.
    for (let before = null, times = 0; before !== text && times < 8; times++) {
      before = text;
      text = text.replace(/<table\b[^>]*>((?:(?!<table\b)[\s\S])*?)<\/table>/gi, (m, inner) => `\n\n${hold(R, htmlTable(inner, R), "", BLOCK)}\n\n`);
    }
    text = text.replace(/^[ >]*\|.*<details\b.*$/gim, row => row.replace(/<details\b([^>]*)>\s*(?:<summary\b[^>]*>(.*?)<\/summary>)?(.*?)<\/details>/gi,
      (m, attrs, words, rest) => hold(R, folded(words || "", inline(inCell(rest), R), plain(R, m), /\sopen\b/i.test(attrs), R), words)));
    return structure(text).replace(GONE, "");
  }

  // A cell of a Markdown table is one line, so what HTML puts on lines of their own is parted by breaks.
  const inCell = text => text.replace(STRUCTURE, (m, close, tag) => /^li$/i.test(tag) ? (close ? "" : BREAK + "• ") : /^(?:br|hr|p|div)$/i.test(tag) ? BREAK : "");

  function htmlTable(inner, R) {
    const rows = [...inner.matchAll(/<tr\b[^>]*>([\s\S]*?)(?=<tr\b|<\/tr>|(?![\s\S]))/gi)].map(([, row]) =>
      "<tr>" + [...row.matchAll(/<(t[dh])\b([^>]*)>([\s\S]*?)(?=<t[dh]\b|<\/t[dh]>|(?![\s\S]))/gi)].map(([, tag, attrs, cell]) => {
        const wide = clamp(+attr(R, attrs, "colspan") || 1, 1, 50), name = tag.toLowerCase();
        return `<${name}${wide > 1 ? ` colspan="${wide}"` : ""}>${tight(blocks(structure(cell).replace(GONE, "").split("\n"), R, 1))}</${name}>`;
      }).join("") + "</tr>");
    return `<div class="md-table"><table><tbody>${rows.join("")}</tbody></table></div>`;
  }

  // Each block's tag goes on a line of its own, after the quote marks and the indent of the line it was on.
  function structure(text) {
    const lists = [];
    let start = 0, seen = 0;
    return text.replace(STRUCTURE, (m, close, tag, attrs, at) => {
      const from = text.slice(seen, at).lastIndexOf("\n");
      if (from >= 0) start = seen + from + 1;
      seen = at;
      if (/^[ >]*\|/.test(text.slice(start, Math.min(at, start + 200)))) return inCell(m);
      const line = "\n" + /^[ \t>]*(?:(?:[-*+]|\d{1,9}[.)]) +)?/.exec(text.slice(start, Math.min(at, start + 200)))[0].replace(/[^\s>]/g, " ");
      const alone = mark => line + mark + line;
      tag = tag.toLowerCase();
      if (tag === "br") return BREAK;
      if (tag === "hr") return line + alone("---") + line;
      if (tag === "details") return alone(close ? FOLD_END : /\sopen\b/i.test(attrs) ? FOLD_OPEN : FOLD);
      if (tag === "summary") return alone(close ? WORDS_END : WORDS);
      if (tag === "blockquote") return alone(close ? QUOTE_END : QUOTE);
      if (/^h\d/.test(tag)) return line + line + (close ? "" : "#".repeat(+tag[1]) + " ");
      if (tag === "ul" || tag === "ol") {
        if (close) lists.pop(); else lists.push({tag, n: +attr({raw: []}, attrs, "start") || 1});
        return lists.length > (close ? 0 : 1) ? line : line + line;
      }
      if (tag !== "li") return line + line;
      const list = lists.at(-1);
      return close ? "" : line + "   ".repeat(clamp(lists.length - 1, 0, 24)) + (list?.tag === "ol" ? list.n++ + ". " : "- ");
    });
  }

  // Blocks ----------------------------------------------------------------------------------------------------------

  const RULE = /^\s*([-*_])(?:[ \t]*\1){2,}[ \t]*$/;
  const QUOTED = /^\s*> ?/;
  const ITEM = /^(\s*)([-*+]|(\d{1,9})[.)])(?:([ \t]+)(?=\S)|\s*$)/;
  const HELD = new RegExp(`^\\s*${BLOCK}\\d+${END}\\s*$`), MARKED = new RegExp(`^\\s*[${FOLD}-${QUOTE_END}]`);
  const CLOSES = {[FOLD]: FOLD_END, [FOLD_OPEN]: FOLD_END, [QUOTE]: QUOTE_END};
  const indentOf = line => line.length - line.trimStart().length;
  // Whether a line ends the paragraph above it. A number does only as 1, so a year at a line's start stays text.
  function starts(line) {
    if (HELD.test(line) || MARKED.test(line) || QUOTED.test(line) || RULE.test(line) || /^\s*#{1,6}\s/.test(line)) return true;
    const item = ITEM.exec(line);
    return !!item && item[4] !== undefined && (!item[3] || +item[3] === 1);
  }

  const ALERTS = {note: "Note", tip: "Tip", important: "Important", warning: "Warning", caution: "Caution"};
  const joined = parts => parts.map(part => part.p == null ? part.html : `<p>${part.p}</p>`).join("");
  // In a list or a cell, a lone paragraph is only its words.
  const tight = parts => parts.filter(part => part.p != null).length > 1 ? joined(parts) : parts.map(part => part.p ?? part.html).join("");

  // The blocks in these lines, each as {html}, and a paragraph as {p}.
  function blocks(lines, R, depth = 0) {
    // Past this depth the text goes on without its blocks: nobody writes it, though a script could.
    if (depth > 24) return [{p: inline(lines.join("\n"), R)}];
    const out = [];
    let para = [];
    const flush = () => {
      const html = para.length ? release(R, inline(para.join("\n"), R)) : "";
      if (html.trim()) out.push({p: html});
      para = [];
    };
    for (let i = 0; i < lines.length;) {
      const line = lines[i], text = line.trim();
      if (!text) { flush(); i++; continue; }
      if (HELD.test(line)) { flush(); out.push({html: text}); i++; continue; }
      if (MARKED.test(line)) {
        flush();
        const close = CLOSES[text];
        let end = i + 1;
        if (close) {
          for (let level = 1; end < lines.length; end++) {
            const mark = lines[end].trim();
            if (CLOSES[mark] === close) level++;
            else if (mark === close && --level === 0) break;
          }
          const inner = lines.slice(i + 1, end++);
          out.push({html: close === FOLD_END ? foldHTML(inner, text === FOLD_OPEN, R, depth) : quoteHTML(inner, R, depth)});
        }
        i = end;
        continue;
      }
      const table = tableHTML(lines, i, R);
      if (table) { flush(); out.push({html: table.html}); i = table.end; continue; }
      if (para.length && /^\s*(?:=+|-+)\s*$/.test(line)) {  // a line under the words makes them a heading
        out.push({html: `<h4>${inline(para.join("\n"), R)}</h4>`});
        para = [];
        i++;
        continue;
      }
      if (RULE.test(line)) { flush(); out.push({html: "<hr>"}); i++; continue; }
      const heading = /^(#{1,6})(?:\s+(.*))?$/.exec(text);
      if (heading) {
        const tag = heading[1].length > 2 ? "h5" : "h4", words = inline((heading[2] || "").replace(/(?:^|\s)#+$/, ""), R);
        flush();
        if (words) out.push({html: `<${tag}>${words}</${tag}>`});
        i++;
        continue;
      }
      if (QUOTED.test(line)) {
        const inner = [];
        flush();
        while (i < lines.length && (QUOTED.test(lines[i]) || (lines[i].trim() && inner.at(-1).trim() && !starts(lines[i])))) {
          inner.push(lines[i++].replace(QUOTED, ""));
        }
        out.push({html: quoteHTML(inner, R, depth)});
        continue;
      }
      if (ITEM.test(line) && (!para.length || starts(line))) {
        flush();
        const list = listHTML(lines, i, R, depth);
        out.push({html: list.html});
        i = list.end;
        continue;
      }
      para.push(text.replace(/\\$/, BREAK) + (/ {2}$/.test(line) ? BREAK : ""));
      i++;
    }
    flush();
    return out;
  }

  // An alert is what the writer says, and a quote is what somebody else said.
  function quoteHTML(lines, R, depth) {
    const first = lines.findIndex(line => line.trim()), alert = /^\s*\[!(\w+)\]\s*$/.exec(lines[first] || "");
    const kind = alert ? alert[1].toLowerCase() : "";
    if (!Object.hasOwn(ALERTS, kind)) return R.own ? "" : `<blockquote>${joined(blocks(lines, R, depth + 1))}</blockquote>`;
    return `<blockquote class="alert al-${kind}"><b class="alert-t">${ALERTS[kind]}</b>${joined(blocks(lines.slice(first + 1), R, depth + 1))}</blockquote>`;
  }

  // What GitHub folds stays folded here, under its own words, and stays as the reader leaves it when the text is drawn
  // again: its text is its key.
  function foldHTML(lines, open, R, depth) {
    const from = lines.findIndex(line => line.trim() === WORDS), to = lines.findIndex(line => line.trim() === WORDS_END);
    const named = from >= 0 && to > from, words = named ? lines.slice(from + 1, to).map(line => line.trim().replace(/^#+ /, "")) : [];
    const rest = named ? [...lines.slice(0, from), ...lines.slice(to + 1)] : lines;
    return folded(words.filter(Boolean).join(" "), joined(blocks(rest, R, depth + 1)), plain(R, lines.join("\n")), open, R);
  }
  function folded(words, html, text, open, R) {
    let key = 5381;
    for (let i = 0; i < text.length; i++) key = (key * 33 ^ text.charCodeAt(i)) >>> 0;
    return keepDetails(`md:${key.toString(36)}`, inline(words, R) || "Details", html, "", open);
  }

  // An item is what's indented under its mark, and holds blocks of its own. Two spaces are enough under a number too,
  // as people write it.
  function listHTML(lines, i, R, depth) {
    const first = ITEM.exec(lines[i]), numbered = !!first[3], items = [];
    while (i < lines.length) {
      const m = ITEM.exec(lines[i]);
      if (!m || !!m[3] !== numbered || RULE.test(lines[i]) || m[1].length > first[1].length + 1) break;
      const width = m[1].length + m[2].length + Math.min((m[4] || " ").length, 4), inner = [lines[i].slice(m[0].length)];
      let blank = false;
      for (i++; i < lines.length; i++) {
        const line = lines[i], indent = indentOf(line);
        if (!line.trim()) { inner.push(""); blank = true; continue; }
        if (indent >= m[1].length + 2) inner.push(line.slice(Math.min(indent, width)));
        else if (!blank && !starts(line) && !ITEM.test(line)) inner.push(line.trim());
        else break;
        blank = false;
      }
      const task = /^\[([ x])\]\s+/i.exec(inner[0]);
      if (task) inner[0] = inner[0].slice(task[0].length);
      items.push(`<li${task ? ' class="task"' : ""}>${task ? (task[1] === " " ? "☐ " : "☑ ") : ""}${tight(blocks(inner, R, depth + 1))}</li>`);
    }
    const tag = numbered ? "ol" : "ul", from = numbered && +first[3] !== 1 ? ` start="${+first[3]}"` : "";
    return {end: i, html: `<${tag}${from}>${items.join("")}</${tag}>`};
  }

  // The outer pipes are optional, and an escaped pipe is part of the cell, as is one in code, which is set apart.
  function cellsOf(line) {
    const text = line.trim(), cells = [];
    let start = 0;
    for (const match of text.matchAll(/\\.|\|/g)) {
      if (match[0] !== "|") continue;
      if (match.index > 0) cells.push(text.slice(start, match.index));
      start = match.index + 1;
    }
    if (!start) return [];
    if (start < text.length) cells.push(text.slice(start));
    return cells.map(cell => cell.trim().replace(/\\\|/g, "|"));
  }

  function tableHTML(lines, at, R) {
    if (!lines[at].includes("|") || !lines[at + 1]?.includes("-")) return null;
    const dividers = cellsOf(lines[at + 1]);
    if (!dividers.length || !dividers.every(cell => /^:?-+:?$/.test(cell))) return null;
    const headers = cellsOf(lines[at]);
    if (headers.length !== dividers.length) return null;
    const align = dividers.map(d => !d.endsWith(":") ? "" : d.startsWith(":") ? ' class="center"' : ' class="right"');
    // A row's missing cells are empty, and more than the header has aren't shown, as on GitHub.
    const row = (cells, tag) => {
      for (const [, n] of cells.join("").matchAll(PIECES)) R.pieces[n] = R.pieces[n].replaceAll("\\|", "|");
      return `<tr>${align.map((side, i) => `<${tag}${side}>${inline(cells[i] || "", R)}</${tag}>`).join("")}</tr>`;
    };
    const body = [];
    let end = at + 2;
    while (end < lines.length && lines[end].includes("|") && !HELD.test(lines[end])) body.push(row(cellsOf(lines[end++]), "td"));
    return {end, html: `<div class="md-table"><table><thead>${row(headers, "th")}</thead><tbody>${body.join("")}</tbody></table></div>`};
  }

  // Words -----------------------------------------------------------------------------------------------------------

  const NESTED = "((?:[^[\\]]|\\[[^[\\]]*\\])*)";  // words in brackets, with brackets of their own
  const LINK = new RegExp(`(!?)\\[${NESTED}\\]\\(\\s*(<[^<>\\n]*>|[^\\s()<>]*(?:\\([^\\s()]*\\)[^\\s()<>]*)*)` +
    `(?:\\s+(?:"[^"]*"|'[^']*'|\\([^()]*\\)))?\\s*\\)`, "g");
  const REFERENCE = new RegExp(`(!?)\\[${NESTED}\\](?:\\[([^[\\]]*)\\])?`, "g");
  const BARE = new RegExp(`(^|[^\\w/"'=@.-])(https?://[^\\s<>"${PIECE}-${QUOTE_END}]+)`, "gi");
  const NUMBER = new RegExp(`(^|[\\s([,;:*_~${END}${BREAK}])((?:[\\w-]+/[\\w.-]+)?)#(\\d{1,9})(?![\\w-])`, "g");
  const COMMIT = /(^|[^\w/.=#@-]|\.{2,3})(?=[a-f]*\d)([\da-f]{7,40})(?![\w/-])/g;
  const BREAKS = new RegExp(`\\s*${BREAK}\\s*`, "g");
  const isWeb = url => /^https?:\/\/[^\s/]/i.test(url);
  const anchor = (url, html) => `<a href="${esc(url)}" target="_blank" rel="noopener">${html}</a>`;
  const commitURL = (R, sha) => `https://github.com/${R.repo}/commit/${sha}`;

  // A link by its address and its words: to the web, to a file of the change, or else the words and where they led.
  function linked(url, words, R) {
    for (const [, n] of words.matchAll(PIECES)) R.pieces[n] = R.pieces[n].replace(/^<a [^>]*>([\s\S]*)<\/a>$/, "$1");  // no link inside a link
    // In a pull request's text, ../issues/7 is that of its repository.
    if (R.repo) url = url.replace(/^\.\.\/(?=(?:issues|pull|discussions|commit|compare|blob|tree|releases|security|wiki)\b)/, `https://github.com/${R.repo}/`);
    if (isWeb(url) && plain(R, words).trim() === url) return hold(R, address(url, R), url);
    const said = inline(words, R, true) || esc(url), raw = plain(R, words), to = R.file?.(url.replace(/^\.?\//, ""));
    if (to || isWeb(url)) return hold(R, to ? fileLink(to, said) : anchor(url, said), raw);
    const led = url.replace(/^(?:mailto:|#.*|diffhunk:.*)/, "");
    return hold(R, said + (!led || esc(led) === said ? "" : ` (${esc(led)})`), raw);
  }

  // A bare address as GitHub writes it: an issue, a pull request or a commit by its number, a file by its path, and
  // the rest as it is.
  const PLACE = new RegExp("^https://github\\.com/(?!orgs/)([\\w.-]+/[\\w.-]+)/(?:(?:issues|pull|discussions)/(\\d+)|commit/([\\da-f]{7,40})|compare/([\\w./-]+)|" +
    "blob/([\\w.-]+)/([^\\s?#]+))/?(?:\\?[^#]*)?(#[\\w-]+)?$");
  const readable = path => { try { return decodeURI(path); } catch (e) { return path; } };
  function address(url, R) {
    const to = R.file?.(url), m = PLACE.exec(url);
    if (to) return fileLink(to, `<code>${esc(to)}</code>`);
    if (ATTACHED.test(url)) return pictureLink("Attachment", url);
    if (!m) return anchor(url, esc(url));
    const [, name, number, sha, range, ref, path, hash = ""] = m, repo = name === R.repo ? "" : name;
    const part = !hash ? "" : /review/.test(hash) ? " (review)" : /comment|discussion/.test(hash) ? " (comment)" : hash;
    if (number) return anchor(url, esc(`${repo}#${number}${part}`));
    if (sha) return anchor(url, `${repo && esc(repo) + "@"}<code>${sha.slice(0, 7)}</code>${esc(part)}`);
    if (range) return anchor(url, `${repo && esc(repo) + "@"}<code>${esc(range.replace(/[\da-f]{40}/g, sha => sha.slice(0, 7)))}</code>`);
    const lines = /^#L(\d+)(?:C\d+)?(?:-L(\d+)(?:C\d+)?)?$/.exec(hash), file = readable(path);
    return anchor(url, `${repo && esc(repo) + " "}<code>${esc(file + (lines ? ":" + lines[1] + (lines[2] ? "–" + lines[2] : "") : hash))}</code>${/^[\da-f]{40}$/.test(ref) ? "" : esc(` (${ref})`)}`);
  }

  // Where an address in a sentence ends: its last stop or comma isn't part of it, nor a bracket that opened before it.
  function addressEnd(url) {
    let end = url.length, open = url.split(")").length - url.split("(").length;
    for (;; end--) {
      if (url[end - 1] === ")" && open > 0) open--;
      else if (!".,:;!?'*_~]".includes(url[end - 1])) return end;
    }
  }

  function toLink(picture, words, to, R, inLink) {
    if (!picture) return inLink ? words : linked(to, words, R);
    const alt = plain(R, words).trim();
    return hold(R, inLink || !isWeb(to) ? esc(alt || "Picture") : pictureLink(alt, to), alt);
  }

  function trimmed(html) {
    html = html.trim();
    while (html.startsWith("<br>")) html = html.slice(4).trimStart();
    while (html.endsWith("<br>")) html = html.slice(0, -4).trimEnd();
    return html;
  }

  function inline(text, R, inLink = false) {
    // GitHub writes ***@***.*** for an address in a reply that came by mail.
    text = text.replace(/\\([!-/:-@[-`{-~])|\*{3}@\*{3}\.\*{3}/g, (m, c = m) => hold(R, esc(c), c))
      .replace(LINK, (m, picture, words, to) => toLink(picture, words, plain(R, to).replace(/^<(.*)>$/, "$1"), R, inLink));
    if (R.refs.size) {
      text = text.replace(REFERENCE, (m, picture, words, name) => {
        const to = R.refs.get(plain(R, name || words).trim().toLowerCase());
        return to ? toLink(picture, words, to, R, inLink) : m;
      });
    }
    if (!inLink) {
      text = text.replace(/<(https?:\/\/[^\s<>]+)>/gi, (m, url) => hold(R, address(plain(R, url), R), url))
        .replace(BARE, (m, before, found) => {
          const url = found.slice(0, addressEnd(found));
          return before + (isWeb(url) ? hold(R, address(url, R), url) : url) + found.slice(url.length);
        });
      if (R.repo) {
        // A commit is known by its whole hash, which bots write, or if it's one of the change's own.
        text = text.replace(NUMBER, (m, before, repo, n) =>
          before + hold(R, anchor(`https://github.com/${repo || R.repo}/issues/${n}`, esc(`${repo === R.repo ? "" : repo}#${n}`)), `${repo}#${n}`))
          .replace(COMMIT, (m, before, sha) => {
            const known = sha.length === 40 ? sha : R.commit?.(sha);
            return known ? before + hold(R, address(commitURL(R, known), R), sha) : m;
          });
      }
    }
    return trimmed(emphasis(esc(text).replace(/&amp;(#\d{1,7}|#x[\da-f]{1,6}|[a-z][a-z\d]{1,31});/gi, "&$1;"))
      .replace(/:[\w+-]+:/g, name => EMOJI.get(name) || name)
      .replace(BREAKS, "<br>").replace(/\n/g, R.breaks ? "<br>" : " "));
  }

  // Bold, italic and struck text by CommonMark's rule: marks open before a word and close after one, underscores not
  // inside one, and an inner pair closes first. It's one pass, however many marks nobody closes.
  const fits = (o, n, both) => !(o.both || both) || (o.size + n) % 3 > 0 || (o.size % 3 === 0 && n % 3 === 0);
  function emphasis(text) {
    const out = [], open = {"*": [], "_": [], "~": []};
    const space = c => !c || c === BREAK || /\s/.test(c), sign = c => /[\p{P}\p{S}]/u.test(c);
    let from = 0;
    for (const m of text.matchAll(/\*+|_+|~{1,2}(?!~)/g)) {
      const c = m[0][0], before = text[m.index - 1], after = text[m.index + m[0].length];
      const left = !space(after) && (!sign(after) || space(before) || sign(before));
      const right = !space(before) && (!sign(before) || space(after) || sign(after));
      const both = left && right;
      let n = m[0].length, closed = "";
      out.push(text.slice(from, m.index));
      from = m.index + n;
      while (n && open[c].length && right && (c !== "_" || !left || sign(after))) {
        const o = open[c].slice(-9).findLast(x => c === "~" ? x.n === n : fits(x, m[0].length, both));
        if (!o) break;
        const size = c === "~" ? n : Math.min(2, n, o.n), tag = c === "~" ? "s" : size === 2 ? "b" : "i";
        for (const others of Object.values(open)) while (others.length && others.at(-1).at > o.at) others.pop();
        o.tags = `<${tag}>` + o.tags;
        o.n -= size;
        out[o.at] = c.repeat(o.n) + o.tags;
        if (!o.n) open[c].pop();
        closed += `</${tag}>`;
        n -= size;
      }
      out.push(closed);
      if (n && left && (c !== "_" || !right || sign(before))) open[c].push({at: out.length, n, size: m[0].length, both, tags: ""});
      out.push(c.repeat(n));
    }
    return out.join("") + text.slice(from);
  }

  // The whole -------------------------------------------------------------------------------------------------------

  // options is what the caller knows about the text. breaks keeps single line breaks, as GitHub does in descriptions
  // and comments, though not in commit messages. html reads the HTML that GitHub's text can have; elsewhere a tag is
  // text. repo, such as acme/app, makes #12 a link, file gives the file of the change that a name or an address means,
  // commit the whole hash of one of its commits, and fence draws a kind of fenced block its own way.
  function html(src, options = {}) {
    const R = {pieces: [], raw: [], refs: new Map(), ...options};
    const text = String(src || "").replace(OWN, "").replace(/\r\n?/g, "\n");
    let body = setApart(indented(text, R), R).replace(/^[ >]*\t[ \t]*/gm, lead => lead.replace(/\t/g, "    "))
      .replace(/^ {0,3}\[([^\]^\n][^\]\n]*)\]:[ \t]*(<[^<>\n]*>|[^\s<]\S*)(?:[ \t]+(?:"[^"\n]*"|'[^'\n]*'|\([^()\n]*\)))?[ \t]*$/gm, (m, name, url) => {
        const key = plain(R, name).trim().toLowerCase();
        if (!R.refs.has(key)) R.refs.set(key, plain(R, url).replace(/^<(.*)>$/, "$1"));
        return "";
      });
    // A footnote is a small number where it's called and before its own words.
    const notes = [...new Set([...body.matchAll(/^\[\^([^\]\s]+)\]:/gm)].map(m => m[1]))];
    if (notes.length) {
      body = body.replace(/\[\^([^\]\s]+)\](:?)/g, (m, name, own) => notes.includes(name) ? hold(R, `<sup>${notes.indexOf(name) + 1}</sup>`) + (own && " ") : m);
    }
    return release(R, joined(blocks((R.html ? fromHTML(body, R) : body).split("\n"), R)));
  }

  // GitHub's text on one line, without marks: a link or a picture is its words, and a heading ends in a colon. What a
  // comment quotes is left out, unless it's all there is.
  function line(src, options) {
    const say = own => {
      const box = document.createElement("template");
      box.innerHTML = html(src, {...options, html: true, own}).replace(/([?!.]?)[\s:]*<\/h\d>/g, (m, end) => end || ":")
        .replace(/<(?!\/?(?:a|b|i|s|code|kbd|sub|sup|span)\b)/g, " <");
      return box.content.textContent.replace(/\s+/g, " ").trim();
    };
    return say(true) || say(false);
  }

  return {html, line};
}
