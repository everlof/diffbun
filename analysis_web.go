package main

import (
	"path"
	"strings"
)

func webSites(sites []possibleCall, target string) []possibleCall {
	var out []possibleCall
	for _, s := range sites {
		if s.call.Module == "" || s.references(target) {
			out = append(out, s)
		}
	}
	return out
}

// Follow an explicit first-parameter type through a component into JSX.
// This is a bounded syntax lookup, never a project build. Restrict additional
// edges to the same file or a direct relative import. Re-exports, package
// aliases and inferred types remain outside this pass.
func webPropConsumers(src *Source, files []*FileDiff, findings []locatedFinding, owners []callTarget, keys []impactKey, targets map[impactKey]*impactResult, done <-chan struct{}, idx *callIndex, blobs *Blobs) map[callTarget]impactResult {
	type component struct {
		key  impactKey
		path string
	}
	uses := map[component][]callTarget{}
	next := map[impactKey]*impactResult{}
	seen := map[callTarget]bool{}
	for i, f := range findings {
		if f.FactKind != "webProperty" && f.FactKind != "webType" {
			continue
		}
		decl, sites := owners[i], targets[keys[i]]
		if sites == nil || seen[decl] {
			continue
		}
		seen[decl] = true
		for _, site := range sites.Calls {
			if site.call.Use != "Uses this parameter type" || site.Caller == "" || !site.references(decl.decl.Path) {
				continue
			}
			key := impactKey{keys[i].lang, site.caller.Name, ""}
			if key.name == "" || len(key.name) > 128 {
				continue
			}
			comp := component{key, site.Path}
			uses[comp] = append(uses[comp], decl)
			next[key] = &impactResult{}
		}
	}
	if len(next) == 0 {
		return nil
	}
	partial := scanCallTargets(src, files, next, done, idx, blobs)
	out := map[callTarget]impactResult{}
	for comp, decls := range uses {
		hits := next[comp.key]
		for _, decl := range decls {
			result := out[decl]
			result.Partial = result.Partial || partial || hits.Partial
			for _, group := range [][]possibleCall{hits.Calls, hits.Tests} {
				for _, site := range group {
					if site.call.Use == "Renders this component" && site.references(comp.path) {
						result.addSite(site)
					}
				}
			}
			out[decl] = result
		}
	}
	return out
}

func (site possibleCall) references(target string) bool {
	if site.call.Module == "" {
		return site.Path == target
	}
	imported := path.Join(path.Dir(site.Path), site.call.Module)
	if imported == target {
		return true
	}
	base := strings.TrimSuffix(target, path.Ext(target))
	if imported == base || path.Join(imported, "index") == base {
		return true
	}
	ext := path.Ext(imported)
	if strings.TrimSuffix(imported, ext) != base {
		return false
	}
	switch ext {
	case ".js", ".jsx":
		return path.Ext(target) == ".ts" || path.Ext(target) == ".tsx" || path.Ext(target) == ".jsx"
	case ".mjs":
		return path.Ext(target) == ".mts"
	case ".cjs":
		return path.Ext(target) == ".cts"
	}
	return false
}
