package main

import (
	"slices"
	"strings"
)

// These are syntax paths, not runtime stacks. Wrappers can originate in
// unchanged files. Only a direct edge can additionally be type-checked.
type callPath struct {
	Steps []string `json:"steps"`
	Path  string   `json:"path"`
	Line  int      `json:"line"`
	Test  bool     `json:"test,omitempty"`
}
type callerPaths struct {
	Paths       []callPath `json:"paths"`
	Partial     bool       `json:"partial"`
	ChangedOnly bool       `json:"changedOnly"`
}

func traceCallers(src *Source, files []*FileDiff, first impactResult, done <-chan struct{}, idx *callIndex) callerPaths {
	out := callerPaths{Partial: first.Partial, ChangedOnly: first.ChangedOnly}
	if first.Symbol == "" {
		return out
	}
	blobs := analysisBlobs(src, done)
	defer blobs.Close()
	type chain struct {
		site  possibleCall
		steps []string
	}
	var layer []chain
	for _, c := range first.Calls {
		if c.Caller != "" && c.Caller != first.Symbol {
			layer = append(layer, chain{c, []string{c.Caller, first.Symbol}})
		}
	}
	seen := map[string]bool{}
	for depth := 2; depth <= 3 && len(layer) > 0; depth++ {
		targets := map[impactKey]*impactResult{}
		keyFor := func(site possibleCall) impactKey {
			scope := strings.ToLower(site.caller.Scope)
			if first.target.lang == "go" {
				scope = ""
			}
			if first.target.lang == "c" && site.caller.FileLocal {
				scope = site.Path
			}
			return impactKey{analyzers.CallFamily(first.target.lang), site.caller.Name, scope}
		}
		for _, c := range layer {
			k := keyFor(c.site)
			if k.name == "" || len(k.name) > 128 {
				continue
			}
			targets[k] = &impactResult{}
		}
		if len(targets) == 0 {
			break
		}
		if scanCallTargets(src, files, targets, done, idx, blobs) {
			out.Partial = true
		}
		var next []chain
		for _, c := range layer {
			group := targets[keyFor(c.site)]
			if group == nil {
				continue
			}
			if group.Partial {
				out.Partial = true
			}
			for i, sites := range [][]possibleCall{group.Calls, group.Tests} {
				for _, site := range sites {
					if site.Caller == "" || slices.Contains(c.steps, site.Caller) {
						continue
					}
					steps := append([]string{site.Caller}, c.steps...)
					key := site.Path + "\x00" + strings.Join(steps, "\x00")
					if seen[key] {
						continue
					}
					seen[key] = true
					out.Paths = append(out.Paths, callPath{steps, site.Path, site.Line, i == 1})
					if len(out.Paths) >= 24 {
						out.Partial = true
						return out
					}
					if i == 0 {
						next = append(next, chain{site, steps})
					}
				}
			}
		}
		layer = next
	}
	return out
}
