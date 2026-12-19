// Dedicated, short-lived worker. Only the trusted compiler and this file are
// executable. Project files are snapshots passed to the parser as strings.
"use strict";
let project, inspect, latest;
const folder = path => path.slice(0, path.lastIndexOf("/") + 1);
const inspectors = {js: webInspector, kotlin: mobileInspector, swift: mobileInspector, c: cInspector};
const limit = 60;
const locationKey = a => [a.path, a.line, a.column].join("\0");
const distinct = items => [...new Map(items.map(item => [locationKey(item), item])).values()];

self.onmessage = async ({data}) => {
  const {id, family, source, position} = data;
  latest = id;
  try {
    if (!project || project.side !== source.side || !project.files.has(source.entry) ||
        (project.partial && project.entry !== source.entry)) {
      const response = await fetch(source.url, {headers: {"X-Lens-Token": source.token}});
      if (!response.ok) throw Error();
      const p = await response.json();
      if (latest !== id) return;
      if (source.entry !== p.entry) throw Error();
      const files = new Map([[p.entry, p.files[p.entry]], ...Object.entries(p.files)]);
      const lines = new Map();
      const getLines = path => {
        if (!lines.has(path)) lines.set(path, files.get(path).split(/\r?\n/));
        return lines.get(path);
      };
      const resolve = inspectors[family](files, family, p.c);
      project = {files, getLines, partial: p.partial, captured: p.captured, side: source.side, entry: p.entry,
        checker: p.checker, checked: new Map()};
      inspect = resolve;
    }
    const dir = folder(position.path);
    const checker = !position.peek && dir === folder(source.entry) && project.checker;
    if (source.check && checker && !project.checked.has(dir)) {
      const url = new URL(source.url);
      url.searchParams.set("part", "types");
      const response = await fetch(url, {headers: {"X-Lens-Token": source.token}});
      const check = response.ok && await response.json();
      if (latest !== id) return;
      if (check?.symbols?.length && inspect.install(check.symbols)) project.checked.set(dir, check.files);
    }
    const result = position.peek ? {groups: {}} : inspect(position);
    const snippet = a => {
      const lines = project.getLines(a.path), start = Math.max(0, a.line - 11);
      const offset = Math.max(0, a.column - 320);
      return {...a, offset, first: start + 1, lines: lines.slice(start, a.line + 24).map((s, i) => {
        const from = start + i + 1 === a.line ? offset : 0;
        return s.slice(from, from + 1000);
      })};
    };
    const groups = {};
    for (const [key, items] of Object.entries(result.groups)) {
      const rows = distinct(items);
      if (!rows.length) continue;
      groups[key] = {count: rows.length, rows: rows.slice(0, limit).map(row => {
        const site = row.site || row;
        return {...row, excerpt: project.getLines(site.path)[site.line - 1].trim().slice(0, 240)};
      })};
    }
    self.postMessage({id, groups, preview: snippet(result.definition || position), info: result.info,
      checker, checked: project.checked.get(dir), confirmed: result.confirmed, inferred: result.inferred,
      resolved: !!result.definition, count: project.files.size, partial: project.partial || !!inspect.partial, captured: project.captured});
  } catch {
    self.postMessage({id, error: true});
  }
};

// C syntax is supplied by the same bounded Go parser used by the report.
// This resolves lexical scopes and project include candidates, not target types.
function cInspector(files, family, documents = {}) {
  const definitions = new Map(), references = new Map(), visible = new Map();
  const add = (map, item) => { if (!map.has(item.name)) map.set(item.name, []); map.get(item.name).push(item); };
  for (const [path, doc] of Object.entries(documents)) {
    for (const d of doc.definitions || []) add(definitions, {...d, path});
    for (const u of doc.uses || []) add(references, {...u, path});
  }
  function includePath(path, include) {
    const parts = folder(path).split('/').filter(Boolean);
    for (const bit of include.path.split('/')) {
      if (bit === '..') parts.pop(); else if (bit && bit !== '.') parts.push(bit);
    }
    const relative = parts.join('/');
    if (!include.angle && files.has(relative)) return relative;
    if (files.has(include.path)) return include.path;
    const matches = [...files.keys()].filter(p => p.endsWith('/' + include.path));
    if (matches.length === 1) return matches[0];
  }
  function includes(path) {
    if (visible.has(path)) return visible.get(path);
    const paths = new Set([path]), queue = [path];
    while (queue.length) {
      const p = queue.pop();
      for (const include of documents[p]?.includes || []) {
        const next = includePath(p, include);
        if (next && !paths.has(next)) { paths.add(next); queue.push(next); }
      }
    }
    visible.set(path, paths);
    return paths;
  }
  const same = (a, b) => locationKey(a) === locationKey(b);
  function candidates(use) {
    const all = definitions.get(use.name) || [], paths = includes(use.path);
    if (use.member) return all.filter(d => d.kind === 'field' && paths.has(d.path));
    const locals = all.filter(d => d.path === use.path && d.owner && d.kind !== 'field' && d.kind !== 'enumerator' &&
      d.scopeStart <= use.offset && use.offset < d.scopeEnd && d.offset <= use.offset);
    if (locals.length) {
      const depth = Math.max(...locals.map(d => d.scopeStart));
      return locals.filter(d => d.scopeStart === depth);
    }
    let choices = all.filter(d => !d.owner || d.kind === 'enumerator');
    if (use.kind === 'type') choices = choices.filter(d => ['typedef', 'struct', 'union', 'enum'].includes(d.kind));
    const nearby = choices.filter(d => paths.has(d.path));
    // A visible macro, object or static declaration shadows a global function.
    const shadows = nearby.filter(d => d.kind !== 'function' || d.local);
    if (shadows.length) return shadows;
    return choices.filter(d => d.kind === 'function' && !d.local || paths.has(d.path));
  }
  function inspect(position) {
    const all = definitions.get(position.name) || [];
    const selected = all.find(d => same(d, position));
    const use = (references.get(position.name) || []).find(u => same(u, position));
    let choices;
    if (selected) {
      choices = selected.kind === 'function' && !selected.local && !selected.owner ?
        all.filter(d => d.kind === 'function' && !d.local && !d.owner) : [selected];
    } else choices = use ? candidates(use) : [];
    const ids = new Set(choices.map(locationKey));
    const groups = {Declarations: choices, Callers: [], References: [], 'Function references': [], 'Indirect calls': [], Tests: []};
    for (const ref of references.get(position.name) || []) {
      const targets = candidates(ref);
      if (!targets.some(d => ids.has(locationKey(d)))) continue;
      const indirect = ref.kind === 'call' && (ref.member || ref.indirect || targets.some(d => d.callback || d.kind === 'variable' || d.kind === 'parameter'));
      const call = ref.kind === 'call' && targets.every(d => d.kind === 'function') && !indirect;
      let row = ref;
      if (call && ref.owner) {
        const owner = (definitions.get(ref.owner) || []).find(d => d.path === ref.path && d.body && d.start <= ref.line && ref.line <= d.bodyEnd);
        if (owner) row = {...owner, site: ref};
      }
      if (/(?:^|\/)(?:tests?|testing)(?:\/|$)|(?:^|[_./])test[_./]|_test\.[ch]$/.test(ref.path)) groups.Tests.push(row);
      else if (indirect) groups['Indirect calls'].push(ref);
      else if (call) groups.Callers.push(row);
      else if (targets.some(d => d.kind === 'function')) groups['Function references'].push(ref);
      else groups.References.push(ref);
    }
    const bodies = choices.filter(d => d.body);
    if (bodies.length === 1) {
      const body = bodies[0];
      groups.Callees = [];
      for (const refs of references.values()) for (const ref of refs) {
        if (ref.path !== body.path || ref.line < body.start || ref.line > body.bodyEnd || ref.kind !== 'call') continue;
        const targets = candidates(ref);
        if (targets.length && targets.every(d => d.kind === 'macro')) {
          (groups['Macro uses'] ||= []).push(ref);
          continue;
        }
        if (ref.member || ref.indirect || targets.some(d => d.callback || d.kind === 'variable' || d.kind === 'parameter')) {
          groups['Indirect calls'].push(ref);
          continue;
        }
        if (!targets.length || targets.some(d => d.kind !== 'function')) {
          (groups['Unresolved calls'] ||= []).push(ref);
          continue;
        }
        const implementations = targets.filter(d => d.body);
        const target = implementations.length === 1 ? implementations[0] : targets.length === 1 ? targets[0] : undefined;
        if (target) groups.Callees.push({...target, site: ref});
      }
    }
    const definition = use?.member ? undefined : bodies.length === 1 ? bodies[0] : choices.length === 1 ? choices[0] : undefined;
    return {definition, info: definition?.text, groups};
  }
  inspect.partial = Object.values(documents).some(doc => doc.partial);
  return inspect;
}

function webInspector(files) {
  const options = {
    target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.ESNext, moduleResolution: ts.ModuleResolutionKind.Bundler,
    jsx: ts.JsxEmit.Preserve, allowJs: true, checkJs: true, strictNullChecks: true, skipLibCheck: true,
    types: [], noEmit: true,
  };
  // Keep the standard library in its own directory, outside the review root.
  const root = "/review/";
  const readFile = path => path.startsWith(root) ? files.get(path.slice(root.length))
    : path.startsWith("/lib/") && Object.hasOwn(self.lensLibs, path.slice(5)) ? self.lensLibs[path.slice(5)] : undefined;
  const snapshots = new Map();
  const service = ts.createLanguageService({
    getCompilationSettings: () => options,
    getScriptFileNames: () => Array.from(files.keys(), path => root + path),
    getScriptVersion: () => "1",
    getScriptSnapshot(path) {
      if (!snapshots.has(path)) {
        const text = readFile(path);
        if (typeof text !== "string") return undefined;
        snapshots.set(path, ts.ScriptSnapshot.fromString(text));
      }
      return snapshots.get(path);
    },
    getCurrentDirectory: () => root, getDefaultLibFileName: () => "/lib/lib.es2022.full.d.ts",
    readFile, fileExists: path => typeof readFile(path) === "string",
  });
  const program = service.getProgram(), checker = program.getTypeChecker();
  function point(node) {
    const file = node.getSourceFile();
    const {line, character} = file.getLineAndCharacterOfPosition(node.getStart());
    return {path: file.fileName.slice(root.length), line: line + 1, column: character, name: node.getText()};
  }
  function inProject(node) {
    return node && node.getSourceFile().fileName.startsWith(root);
  }
  function token(file, start) {
    const src = program.getSourceFile(file);
    return src && ts.getTokenAtPosition(src, start);
  }
  function declarations(node) {
    let symbol = checker.getSymbolAtLocation(node);
    if (symbol?.flags & ts.SymbolFlags.Alias) symbol = checker.getAliasedSymbol(symbol);
    return (symbol?.declarations || []).map(d => d.name).filter(n => inProject(n) && ts.isIdentifier(n));
  }
  function callable(name) {
    const d = name?.parent;
    if (!d) return;
    if (ts.isFunctionLike(d) && d.body) return d;
    let init = d.initializer;
    while (init && (ts.isParenthesizedExpression(init) || ts.isAsExpression(init) || ts.isSatisfiesExpression(init))) init = init.expression;
    if (init && ts.isFunctionLike(init)) return init;
  }
  function owner(node) {
    for (let p = node.parent; p; p = p.parent) {
      if (!ts.isFunctionLike(p)) continue;
      const name = p.name || p.parent.name;
      if (name && ts.isIdentifier(name)) return name;
    }
  }
  function callTarget(n) {
    let target;
    if (ts.isCallExpression(n) || ts.isNewExpression(n)) target = n.expression;
    if (ts.isJsxSelfClosingElement(n) || ts.isJsxOpeningElement(n)) target = n.tagName;
    if (!target) return;
    while (ts.isParenthesizedExpression(target) || ts.isNonNullExpression(target)) target = target.expression;
    if (ts.isPropertyAccessExpression(target)) target = target.name;
    return ts.isIdentifier(target) ? target : undefined;
  }
  function isInvocation(n) {
    let outer = n;
    while (ts.isPropertyAccessExpression(outer.parent) || ts.isParenthesizedExpression(outer.parent) ||
        ts.isNonNullExpression(outer.parent)) outer = outer.parent;
    return callTarget(outer.parent) === n;
  }
  function uses(name) {
    const refs = service.getReferencesAtPosition(name.getSourceFile().fileName, name.getStart()) || [];
    return refs.filter(r => r.fileName.startsWith(root)).map(r => token(r.fileName, r.textSpan.start))
      .filter(n => n && n !== name && ts.isIdentifier(n) && !ts.isJsxClosingElement(n.parent)
        && !ts.findAncestor(n, p => ts.isImportDeclaration(p) || ts.isExportDeclaration(p)));
  }
  function outgoing(fn) {
    const rows = [];
    function visit(n) {
      if (ts.isFunctionLike(n) && (n.name || ts.isVariableDeclaration(n.parent))) return;
      const target = callTarget(n);
      if (target) {
        const names = declarations(target);
        for (const name of names) rows.push({...point(name), site: point(target)});
      }
      ts.forEachChild(n, visit);
    }
    if (fn?.body) visit(fn.body);
    return rows;
  }

  // Follow only direct, symbol-bound prop reads and JSX forwarding. Spreads,
  // computed keys and arbitrary transformations do not imply a value edge.
  function propFlow(fn, selected) {
    const rows = [], visited = new Map();
    function trace(component, prop, depth) {
      const param = component?.parameters[0];
      if (!param || depth > 4 || visited.get(param)?.has(prop) || rows.length >= limit) return;
      if (!visited.has(param)) visited.set(param, new Set());
      visited.get(param).add(prop);
      const bindings = ts.isObjectBindingPattern(param.name) ? param.name.elements
        .filter(b => !b.dotDotDotToken && ts.isIdentifier(b.name))
        .map(b => ({name: b.name, key: (b.propertyName || b.name).text})) : [{name: param.name}];
      const bySymbol = new Map(bindings.map(b => [checker.getSymbolAtLocation(b.name), b]).filter(([symbol]) => symbol));
      function visit(n) {
        if (rows.length >= limit) return;
        const binding = ts.isIdentifier(n) && bySymbol.get(checker.getSymbolAtLocation(n));
        if (binding && binding.name !== n) {
          const value = binding.key ? n : ts.isPropertyAccessExpression(n.parent) && n.parent.expression === n ? n.parent : null;
          const key = binding.key || value?.name.text;
          if (value && (!prop || prop === key)) {
            const attr = ts.isJsxExpression(value.parent) && ts.isJsxAttribute(value.parent.parent) && value.parent.parent;
            const tag = attr && callTarget(attr.parent.parent);
            const label = key + (tag ? " → " + tag.text + "." + attr.name.getText() : " · read");
            rows.push({...point(binding.key ? n : value.name), label, depth});
            if (tag) {
              const targets = declarations(tag).map(callable).filter(Boolean);
              if (targets.length === 1) trace(targets[0], attr.name.getText(), depth + 1);
            }
          }
        }
        ts.forEachChild(n, visit);
      }
      if (component.body) visit(component.body);
    }
    if (ts.isJsxAttribute(selected.parent)) {
      const tag = callTarget(selected.parent.parent.parent);
      if (tag) trace(declarations(tag).map(callable).find(Boolean), selected.text, 0);
    } else if (fn && /^[A-Z]/.test((fn.name || fn.parent.name)?.getText() || "") && /\.[jt]sx$/.test(fn.getSourceFile().fileName)) {
      trace(fn, null, 0);
    }
    return rows;
  }

  return pos => {
    const file = program.getSourceFile(root + pos.path);
    const offset = file.getPositionOfLineAndCharacter(pos.line - 1, pos.column);
    const selected = ts.getTokenAtPosition(file, offset);
    if (!ts.isIdentifier(selected) || selected.getText() !== pos.name) throw Error();
    let names = declarations(selected);
    if (!names.length) {
      names = (service.getDefinitionAtPosition(file.fileName, offset) || [])
        .map(d => token(d.fileName, d.textSpan.start)).filter(n => inProject(n) && ts.isIdentifier(n));
    }
    const name = names.find(callable) || names[0];
    const fn = callable(name);
    const info = service.getQuickInfoAtPosition(file.fileName, offset);
    const callers = [], references = [];
    for (const n of uses(name || selected)) {
      if (names.includes(n)) continue;
      const site = point(n);
      if (isInvocation(n)) {
        const parent = owner(n);
        callers.push(parent ? {...point(parent), site} : {...site, label: "Top level", peek: true});
      } else references.push({...site, peek: true});
    }
    const local = hits => (hits || [])
      .map(d => token(d.fileName, d.textSpan.start)).filter(n => inProject(n) && ts.isIdentifier(n) && !names.includes(n)).map(point);
    const types = local(service.getTypeDefinitionAtPosition(file.fileName, offset));
    const contract = name && (ts.isInterfaceDeclaration(name.parent) || ts.isMethodSignature(name.parent) ||
      ts.isPropertySignature(name.parent) || name.parent.modifiers?.some(m => m.kind === ts.SyntaxKind.AbstractKeyword));
    const implementations = contract ? local(service.getImplementationAtPosition(name.getSourceFile().fileName, name.getStart())) : [];
    return {definition: name && point(name), info: info && ts.displayPartsToString(info.displayParts).slice(0, 800),
      groups: {Declarations: names.length > 1 ? names.map(point) : [], Callers: callers, Callees: outgoing(fn),
        Implementations: implementations, References: references, Types: types, "Prop flow": propFlow(fn, selected)}};
  };
}

// The initial index is purely lexical. An explicit type check can attach
// compiler identities to exact tokens in this immutable snapshot.
function mobileInspector(files, family) {
  const functions = family === "swift" ? "func" : "fun";
  const typeWords = new Set(["class", "struct", "protocol", "interface", "object", "enum", "actor", "typealias"]);
  const values = new Set(["val", "var", "let"]);
  const tokens = new Map(), declarations = new Map(), positions = new Map();
  const point = ({path, line, column, name}) => ({path, line, column, name});
  const add = (map, t) => {
    if (!map.has(t.name)) map.set(t.name, []);
    map.get(t.name).push(t);
  };
  // Kotlin puts generic parameters before the name, Swift after it.
  // Scan only declaration headers so comparisons cannot open type lists.
  function afterGenerics(words, i) {
    let depth = 1;
    for (let j = i + 1; j < Math.min(i + 80, words.length); j++) {
      if (words[j].name === "<") depth++;
      if (words[j].name === ">" && words[j - 1].name !== "-" && --depth === 0) return words[j + 1];
    }
  }
  let tokenBudget = 450000;
  for (const [path, text] of files) {
    const words = [], stack = [];
    let line = 0, depth = 0, literal = false;
    const lines = text.split("\n");
    scan: for (const row of lines) {
      line++;
      const scanner = /\/\*|\*\/|\/\/|"""|"|'|[\p{ID_Start}_][\p{ID_Continue}]*|[^\s]/gu;
      for (let m; (m = scanner.exec(row));) {
        const name = m[0];
        if (literal) {
          if (name === '"""') literal = false;
          continue;
        }
        if (name === "/*") depth++;
        if (depth) {
          if (name === "*/") depth--;
          continue;
        }
        if (name === "//") break;
        if (name === '"""') { literal = true; continue; }
        if (name === '"' || name === "'") {
          while (scanner.lastIndex < row.length) {
            const c = row[scanner.lastIndex++];
            if (c === "\\") scanner.lastIndex++;
            else if (c === name) break;
          }
        }
        if (--tokenBudget < 0) break scan;
        const t = {path, line, column: m.index, name, i: words.length};
        words.push(t);
        if (name === "(" || name === "{") stack.push(t);
        if (name === ")" || name === "}") {
          const open = stack.pop();
          if (open) open.end = t.i;
        }
      }
    }
    const scopes = [], closures = [];
    for (const t of words) {
      const i = t.i, prev = words[i - 1]?.name, next = words[i + 1];
      while (scopes.length && scopes.at(-1).end < i) scopes.pop();
      while (closures.length && closures.at(-1).end < i) closures.pop();
      if (!/^[\p{ID_Start}_]/u.test(t.name)) continue;
      t.owner = scopes.at(-1)?.owner;
      t.scope = scopes.at(-1)?.scope;
      if (t.name === "fun" && family === "kotlin" && next?.name === "<") {
        const method = afterGenerics(words, next.i);
        if (method && words[method.i + 1]?.name === "(") method.genericFunction = true;
      }
      const fn = prev === functions || t.genericFunction;
      const params = fn && next?.name === "<" ? afterGenerics(words, next.i) : next;
      const parameter = prev === "{" && words[i - 1].end &&
        (family === "swift" ? next?.name === "in" : next?.name === "-" && words[i + 2]?.name === ">");
      if (parameter) closures.push({end: words[i - 1].end, binding: t});
      t.member = prev === ".";
      t.decl = fn || typeWords.has(prev) || values.has(prev) || t.parameter || parameter;
      if (!t.member && !t.decl) t.binding = closures.findLast(c => c.binding.name === t.name)?.binding;
      if (t.decl && next?.name === ":" && words[i + 2]) t.type = words[i + 2].name;
      if (values.has(prev) && next?.name === "=" && words[i + 3]?.name === "(") t.type = words[i + 2].name;
      t.call = !t.decl && (next?.name === "(" || t.member && next?.name === "{");
      // Closure parameters are reachable only through their lexical binding.
      if (t.decl && !parameter) add(declarations, t);
      if (prev === ".") {
        const receiver = ["?", "!"].includes(words[i - 2]?.name) ? words[i - 3]?.name : words[i - 2]?.name;
        if (receiver && !["self", "this", "Self"].includes(receiver)) t.receiver = receiver;
      }
      if (fn || typeWords.has(prev) || prev === "extension") {
        let start = (params?.name === "(" && params.end || i) + 1;
        const header = words[start - 1].line;
        while (start < words.length && words[start].line === header &&
            !["{", "=", "}", ";", functions].includes(words[start].name)) start++;
        const open = words[start];
        if (open?.name === "{" && open.end) {
          scopes.push({end: open.end, scope: fn ? t.scope : t.name, owner: fn ? t : undefined});
        } else if (fn && open?.name === "=") {
          let end = start;
          while (words[end + 1]?.line === open.line && !["}", ";"].includes(words[end + 1].name)) end++;
          scopes.push({end, scope: t.scope, owner: t});
        }
      }
      if ((fn || t.call) && params?.name === "(" && params.end) {
        t.labels = [];
        for (let j = params.i + 1; j < params.end; j++) {
          if (fn && words[j + 1]?.name === ":") words[j].parameter = true;
          if (j === params.i + 1 || words[j - 1].name === ",") {
            t.labels.push(fn ? words[j].name : words[j + 1]?.name === ":" ? words[j].name : "_");
          }
          if (words[j].end) j = words[j].end;
        }
      }
      if (t.call && t.owner) (t.owner.calls ||= []).push(t);
      add(tokens, t);
      positions.set(locationKey(t), t);
    }
    if (tokenBudget < 0) break;
  }
  function candidates(t) {
    if (t.decl) return [t];
    if (t.proof?.symbol) return t.proof.symbol.decl ? [t.proof.symbol.decl] : [];
    if (t.binding) return [t.binding];
    let options = declarations.get(t.name) || [];
    // A dotted member cannot bind to a same-named local or parameter.
    if (t.member) options = options.filter(d => d.scope && !d.owner && !d.parameter);
    else if (t.proof) options = options.filter(d => d.path === t.path && d.owner === t.owner && !d.proof?.symbol);
    if (t.receiver) {
      const types = (declarations.get(t.receiver) || []).filter(d => d.type && d.path === t.path &&
        (d.owner === t.owner || !d.owner && d.scope && d.scope === t.scope));
      const receiver = types.length === 1 ? types[0].type : t.receiver;
      if (/^[A-Z]/.test(receiver)) options = options.filter(d => d.scope === receiver);
    } else if (!t.member && t.owner && options.some(d => d.owner === t.owner)) options = options.filter(d => d.owner === t.owner);
    else if (t.scope && options.some(d => d.scope === t.scope)) options = options.filter(d => d.scope === t.scope);
    if (t.labels && options.length > 1) {
      const exact = options.filter(d => d.labels?.length === t.labels.length &&
        (family !== "swift" || d.labels.every((v, i) => v === t.labels[i])));
      if (exact.length) options = exact;
    }
    return options;
  }
  function resolve(pos) {
    const selected = positions.get(locationKey(pos));
    if (!selected || selected.name !== pos.name) throw Error();
    const options = candidates(selected), d = options.length === 1 && options[0];
    const symbol = selected.proof?.symbol, type = selected.proof?.targetType;
    const confirmed = !!(d && symbol && symbol.decl === d);
    const callers = [], callees = [], references = [];
    for (const t of tokens.get(pos.name) || []) {
      if (t.decl || t.proof?.decl || (symbol ? t.proof?.symbol !== symbol : d && !candidates(t).includes(d))) continue;
      if (!d && !symbol && t.member !== selected.member) continue;
      const site = point(t);
      if (t.proof ? t.proof.call : t.call) callers.push(t.owner ? {...point(t.owner), site} : {...site, peek: true, label: "Top level"});
      else references.push({...site, peek: true});
    }
    for (const call of d?.calls || []) {
      if (confirmed && (!call.proof?.call || !call.proof.symbol?.decl)) continue;
      for (const target of candidates(call)) callees.push({...point(target), site: point(call)});
    }
    return {definition: d && point(d), confirmed, inferred: selected.proof?.type, groups: {
      Declarations: options.length > 1 ? options.map(point) : [], Callers: callers, Callees: callees, References: references,
      Types: type ? [point(type)] : [],
    }};
  }
  resolve.install = facts => {
    const symbols = new Map(), matches = [];
    for (const fact of facts) {
      const t = positions.get(locationKey(fact));
      if (!t || t.name !== fact.name) continue;
      if (fact.id && !symbols.has(fact.id)) symbols.set(fact.id, {});
      const symbol = symbols.get(fact.id);
      if (symbol && fact.decl) {
        if (symbol.decl && symbol.decl !== t) return false;
        symbol.decl = t;
      }
      matches.push({t, proof: {...fact, symbol}});
    }
    for (const {t, proof} of matches) {
      proof.targetType = symbols.get(proof.typeID)?.decl;
      t.proof = proof;
      if (proof.call && t.owner && !t.call) (t.owner.calls ||= []).push(t);
    }
    return matches.length > 0;
  };
  resolve.partial = tokenBudget < 0;
  return resolve;
}
