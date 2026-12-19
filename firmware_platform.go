package main

import (
	"context"
	"regexp"
	"strings"

	"review-lens/internal/analysis"
)

// Each adapter recognizes a small set of explicit registrations. It does
// not turn a function name ending in ISR into proof of interrupt context.
type registration struct {
	kind    string
	pattern *regexp.Regexp
}

var registrations = []registration{
	{"Zephyr interrupt", regexp.MustCompile(`\b(?:IRQ_CONNECT|IRQ_DIRECT_CONNECT|irq_connect_dynamic)\s*\(\s*[^,()]+,\s*[^,()]+,\s*&?([A-Za-z_]\w*)\s*,`)},
	{"Zephyr thread", regexp.MustCompile(`\bK_THREAD_DEFINE\s*\(\s*[^,()]+,\s*[^,()]+,\s*&?([A-Za-z_]\w*)\s*,`)},
	{"FreeRTOS task", regexp.MustCompile(`\bxTaskCreate(?:Static)?\s*\(\s*&?([A-Za-z_]\w*)\s*,`)},
	{"CMSIS thread", regexp.MustCompile(`\bosThreadNew\s*\(\s*&?([A-Za-z_]\w*)\s*,`)},
	{"Zephyr callback", regexp.MustCompile(`\b(?:k_work_init|gpio_init_callback|k_timer_init)\s*\(\s*[^,()]+,\s*&?([A-Za-z_]\w*)\s*[,)]`)},
}
var timingCall = regexp.MustCompile(`\b(K_MSEC|K_USEC|K_NSEC|K_SECONDS|K_TICKS|pdMS_TO_TICKS)\s*\(\s*([0-9]+)\s*\)`)
var unitNames = map[string]string{"K_MSEC": "milliseconds", "K_USEC": "microseconds", "K_NSEC": "nanoseconds", "K_SECONDS": "seconds", "K_TICKS": "ticks", "pdMS_TO_TICKS": "milliseconds before tick conversion"}
var directWrite = regexp.MustCompile(`^\s*(?:\+\+|--|[+*/%&|^-]=|=(?:[^=]|$))`)

type cRegistration struct {
	kind, fn string
	site     cLocation
}

func (p *cSources) platform(ctx context.Context, names []string, lines map[string][]string, edits map[string]map[int]bool) []cNote {
	var notes []cNote
	handlers := map[string][]cRegistration{}
	functions := map[string][]cLocation{}
	for _, name := range names {
		doc := p.docs[name]
		if doc == nil {
			continue
		}
		for _, d := range doc.Definitions {
			if d.Kind == "function" && d.Body && len(functions[d.Name]) < 2 {
				functions[d.Name] = append(functions[d.Name], cLocation{name, d.Line, shortC(d.Text)})
			}
		}
		mask := cMask{}
		for i, s := range lines[name] {
			if ctx.Err() != nil {
				return notes
			}
			code := mask.code(s)
			if !strings.Contains(code, "(") {
				continue
			}
			for _, rule := range registrations {
				m := rule.pattern.FindStringSubmatch(code)
				if m != nil && len(handlers[m[1]]) < 6 {
					handlers[m[1]] = append(handlers[m[1]], cRegistration{rule.kind, m[1], cLocation{name, i + 1, shortC(s)}})
				}
			}
			if edits[name][i+1] && len(notes) < 100 {
				if m := timingCall.FindStringSubmatch(code); m != nil {
					notes = append(notes, cNote{cLocation{name, i + 1, shortC(s)}, "Time unit", m[1] + " takes " + m[2] + " " + unitNames[m[1]] + " under the platform convention.", nil})
				}
			}
		}
	}
	if len(handlers) == 0 {
		return notes
	}
	for _, name := range names {
		doc := p.docs[name]
		if doc == nil || ctx.Err() != nil {
			continue
		}
		vars := map[string][]analysis.CDefinition{}
		for _, d := range doc.Definitions {
			if d.Kind == "variable" || d.Kind == "parameter" {
				vars[d.Name] = append(vars[d.Name], d)
			}
			if !d.Body || d.Kind != "function" || len(functions[d.Name]) != 1 {
				continue
			}
			for _, r := range handlers[d.Name] {
				if len(notes) < 100 && (!d.Local || name == r.site.Path) && edits[r.site.Path][r.site.Line] {
					notes = append(notes, cNote{r.site, "Registration", r.kind + " · possible handler " + r.fn, functions[d.Name]})
				}
			}
		}
		// Restrict access comparisons to a single file with one unshadowed
		// declaration. Ambiguous symbols stay in the regular syntax inspector.
		uses := map[string][]analysis.CUse{}
		for _, u := range doc.Uses {
			ds := vars[u.Name]
			if len(ds) == 1 && ds[0].ScopeStart == 0 && !u.Member && u.Kind == "reference" && u.Owner != "" && len(uses[u.Name]) < 64 {
				uses[u.Name] = append(uses[u.Name], u)
			}
		}
		for _, u := range doc.Uses {
			if len(notes) >= 100 {
				return notes
			}
			if !edits[name][u.Line] || len(uses[u.Name]) == 0 || u.Member || u.Kind != "reference" || len(functions[u.Owner]) != 1 {
				continue
			}
			ds := vars[u.Name]
			loc := cLocation{name, u.Line, shortC(lines[name][u.Line-1])}
			related := []cLocation{{name, ds[0].Line, shortC(ds[0].Text)}}
			var contexts []string
			seen := map[string]bool{}
			for _, v := range uses[u.Name] {
				if seen[v.Owner] || len(functions[v.Owner]) != 1 {
					continue
				}
				seen[v.Owner] = true
				for _, r := range handlers[v.Owner] {
					if r.site.Path != name || len(contexts) >= 4 {
						continue
					}
					contexts = append(contexts, r.kind+" via "+r.fn)
					related = append(related, r.site)
					if v.Line != u.Line {
						related = append(related, cLocation{name, v.Line, shortC(lines[name][v.Line-1])})
					}
				}
			}
			if len(contexts) == 0 {
				continue
			}
			action := "access"
			if directWrite.MatchString(p.texts[name][u.Offset+len(u.Name):]) {
				action = "write"
			}
			notes = append(notes, cNote{loc, "Possible shared state", u.Name + " · " + action + " in " + u.Owner + " · " + strings.Join(contexts, ", "), related})
		}
	}
	return notes
}
