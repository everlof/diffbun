package analysis

import (
	"slices"
	"strconv"
	"strings"
)

// Confidence describes the evidence for the reported edit. Even a direct
// change to a predicate says nothing about reachability at runtime.
const (
	Direct      = "direct"
	Likely      = "likely"
	Speculative = "speculative"
)

func (f *Finding) qualify() {
	if f.Confidence != "" {
		return
	}
	switch f.Kind {
	case "Authorization decision", "Authorization check removed":
		f.Confidence, f.Evidence = Likely, "The predicate name suggests an access decision."
	case "External input":
		f.Confidence, f.Evidence = Likely, "The call matches a known input source by name."
		if f.Subject == "FormValue" || f.Subject == "PostFormValue" || f.Subject == "Header.Get" {
			f.Confidence, f.Evidence = Speculative, "The receiver type is unknown. A local method could have the same name."
		}
	case "Guard removed", "Null check removed", "Error check removed", "Catch removed", "Assertion removed":
		f.Confidence, f.Evidence = Likely, "The original check is absent from this function. Other code may still handle it."
	default:
		f.Confidence = Direct
	}
}

func shadowedRead(s scopeFacts, k factKey) bool {
	if k.subject != "readln" && k.subject != "readLine" {
		return false
	}
	for _, scope := range []string{"", k.owner.scope} {
		key := factKey{ownerKey{scope: scope, name: k.subject}, "localRead", k.subject}
		if s.edits[key].line > 0 {
			return true
		}
	}
	return false
}

// A simple, unqualified declaration in this snapshot gives us stronger
// evidence than the name of the old variable. Avoid inferring the type of
// selectors, aliases and user-defined types. No compiler runs here.
func lastResult(s scopeFacts, binding Fact) string {
	result := s.edits[factKey{ownerKey{name: binding.Subject}, "result", "return"}].fact
	if result.Operator != "go" || strconv.Itoa(1+strings.Count(result.Operand, ", ")) != binding.Operator {
		return ""
	}
	typ := result.Operand[strings.LastIndexByte(result.Operand, ' ')+1:]
	switch typ {
	case "error":
		return "error"
	case "string", "bool", "int", "int8", "int16", "int32", "int64", "uint", "uint8", "uint16", "uint32", "uint64", "uintptr", "byte", "rune", "float32", "float64", "complex64", "complex128":
		return "scalar"
	}
	return ""
}

func discardEvidence(f *Finding, a, b scopeFacts, binding Fact) bool {
	before, after := lastResult(a, binding), lastResult(b, binding)
	if after == "scalar" {
		return false
	}
	if before == "error" && after == "error" {
		f.Confidence, f.Evidence = Direct, "A matching declaration returns error in this position on both sides."
	} else if after == "error" {
		f.Confidence, f.Evidence = Likely, "A matching declaration now returns error in this position."
	} else {
		f.Confidence, f.Evidence = Speculative, "The old variable name suggests an error. The result type is unconfirmed."
	}
	return true
}

// Index only new helpers whose caller used to check the same operation.
// Matching syntax is a reason to demote a warning, never proof that every
// path still handles the error.
func extractedChecks(a, b scopeFacts) map[factKey]bool {
	moved := map[factKey]bool{}
	for k, call := range b.edits {
		if k.kind != "errorResult" || call.line == 0 || call.fact.Operand == "_" {
			continue
		}
		helper := ownerKey{name: k.subject}
		if _, existed := a.owners[helper]; existed || b.owners[helper] == 0 {
			continue
		}
		check := factKey{k.owner, "checkedResult", call.fact.Operand}
		old := a.edits[check]
		if _, stillPresent := b.edits[factKey{k.owner, "errorResult", old.fact.Operator}]; old.line == 0 || stillPresent {
			continue
		}
		inside := b.edits[factKey{helper, "checkedResult", check.subject}]
		if inside.line > 0 && inside.fact == old.fact {
			moved[check] = true
		}
	}
	return moved
}

type checkSite struct {
	owner, variable string
	line            int
}

// Merge only when both findings survived the diff filter. Keep the discard
// as the primary anchor so the caller trace follows the actual operation.
func combineChecks(findings []Finding, bindings map[checkSite]int) []Finding {
	if len(bindings) == 0 {
		return findings
	}
	for i, f := range findings {
		if f.Kind != "Error check removed" {
			continue
		}
		index, ok := bindings[checkSite{f.Owner, f.Input, f.OldLine}]
		if !ok {
			continue
		}
		binding := &findings[index]
		if binding.Confidence == Speculative {
			binding.Confidence = Likely
		}
		binding.Evidence = "The caller now discards the result and removed its adjacent error check."
		binding.WhatIf.Before = "The caller checked the last result and returned early on failure."
		findings[i].Kind = ""
	}
	return slices.DeleteFunc(findings, func(f Finding) bool { return f.Kind == "" })
}
