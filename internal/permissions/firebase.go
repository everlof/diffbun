package permissions

import (
	"bytes"
	"cmp"
	"regexp"
	"strconv"
	"strings"
)

// Tokenize strings and comments before walking nested match blocks. A match
// wildcard such as /{path=**} is part of the resource, not a new block.
var ruleTokens = regexp.MustCompile(`(?s)//[^\n]*|/\*.*?\*/|'(?:\\.|[^'\\])*'|"(?:\\.|[^"\\])*"|[a-zA-Z0-9_]+|==|!=|&&|\S`)

type token struct {
	text string
	line int
}

func readRules(data []byte) (Snapshot, bool) {
	var tokens []token
	pos, line := 0, 1
	matches := ruleTokens.FindAllIndex(data, 64001)
	if len(matches) > 64000 {
		return Snapshot{}, false
	}
	for _, p := range matches {
		line += bytes.Count(data[pos:p[0]], []byte{'\n'})
		pos = p[0]
		word := string(data[p[0]:p[1]])
		if strings.HasPrefix(word, "//") || strings.HasPrefix(word, "/*") {
			continue
		}
		if word == "'" || word == "\"" {
			return Snapshot{}, false
		}
		tokens = append(tokens, token{word, line})
	}
	var s Snapshot
	var scopes []*ruleScope
	var uses []ruleUse
	for i := 0; i < len(tokens); i++ {
		t := tokens[i]
		switch t.text {
		case "function":
			if len(scopes) == 0 {
				return Snapshot{}, false
			}
			end, ok := scopes[len(scopes)-1].define(tokens, i)
			if !ok {
				return Snapshot{}, false
			}
			i = end
		case "service", "match":
			isMatch := t.text == "match"
			i++
			if i >= len(tokens) {
				return Snapshot{}, false
			}
			var name strings.Builder
			for ; i < len(tokens); i++ {
				if tokens[i].text == "{" {
					if !isMatch || tokens[i-1].text != "/" {
						break
					}
					for i < len(tokens) && tokens[i].text != "}" {
						name.WriteString(tokens[i].text)
						i++
					}
					if i >= len(tokens) {
						return Snapshot{}, false
					}
				}
				name.WriteString(tokens[i].text)
			}
			if i >= len(tokens) || len(scopes) > 64 {
				return Snapshot{}, false
			}
			if t.text == "service" {
				if len(scopes) > 0 || s.Platform != "" {
					return Snapshot{}, false
				}
				switch name.String() {
				case "cloud.firestore":
					s = snapshot(firestore)
				case "firebase.storage":
					s = snapshot(storage)
				default:
					return Snapshot{}, false
				}
			}
			scope := ""
			if isMatch {
				if len(scopes) == 0 || !strings.HasPrefix(name.String(), "/") {
					return Snapshot{}, false
				}
				scope = scopes[len(scopes)-1].path + name.String()
				if len(scope) > 2048 {
					return Snapshot{}, false
				}
			}
			block := &ruleScope{path: scope}
			if len(scopes) > 0 {
				block.parent = scopes[len(scopes)-1]
			}
			scopes = append(scopes, block)
		case "{":
			return Snapshot{}, false
		case "}":
			if len(scopes) == 0 {
				return Snapshot{}, false
			}
			scopes = scopes[:len(scopes)-1]
		case "allow":
			if len(scopes) == 0 || s.Platform == "" {
				return Snapshot{}, false
			}
			scope := scopes[len(scopes)-1]
			if scope.path == "" {
				return Snapshot{}, false
			}
			var operations []string
			for i++; i < len(tokens) && tokens[i].text != ":"; i++ {
				switch op := tokens[i].text; op {
				case "read", "write", "get", "list", "create", "update", "delete":
					operations = append(operations, op)
				case ",":
				default:
					return Snapshot{}, false
				}
			}
			i++
			if len(operations) == 0 || i >= len(tokens) || tokens[i].text != "if" {
				return Snapshot{}, false
			}
			start := i + 1
			for i++; i < len(tokens) && tokens[i].text != ";"; i++ {
				if tokens[i].text == "}" || tokens[i].text == "allow" {
					return Snapshot{}, false
				}
			}
			if i == len(tokens) || i == start {
				return Snapshot{}, false
			}
			uses = append(uses, ruleUse{scope, operations, tokens[start:i], t.line})
		}
	}
	if len(scopes) > 0 || s.Platform == "" {
		return Snapshot{}, false
	}
	return s, s.resolveUses(uses)
}

func readDatabase(fields object) (Snapshot, bool) {
	s := snapshot(realtime)
	var walk func(object, string) bool
	walk = func(m object, scope string) bool {
		if len(scope) > 2048 {
			return false
		}
		for name, n := range m {
			if name == ".read" || name == ".write" {
				expr := n.text()
				if v, ok := n.value.(bool); ok {
					expr = strconv.FormatBool(v)
				}
				if expr == "" || !addFirebase(s, cmp.Or(scope, "/"), name[1:], expr, n.line) {
					return false
				}
			} else if !strings.HasPrefix(name, ".") && n.fields() != nil && !walk(n.fields(), scope+"/"+name) {
				return false
			}
		}
		return true
	}
	if !walk(fields, "") {
		return Snapshot{}, false
	}
	if len(s.Rules) == 0 {
		return Snapshot{}, true
	}
	return s, true
}

func addFirebase(s Snapshot, scope, op, expr string, line int) bool {
	auth := "request.auth"
	if s.Platform == realtime {
		auth = "auth"
	}
	level := "unknown"
	compact := strings.Join(strings.Fields(expr), "")
	signedIn := auth + "!=null"
	switch compact {
	case "true":
		level = "public"
	case "false":
		level = "never"
	case signedIn:
		level = "signed in"
	default:
		id, ok := strings.CutPrefix(strings.TrimPrefix(compact, signedIn+"&&"), auth+".uid==")
		if ok && namePattern.MatchString(id) && (strings.Contains(scope, "{"+id+"}") || s.Platform == realtime && strings.HasPrefix(id, "$") && strings.Contains(scope+"/", "/"+id+"/")) {
			level = "matching UID"
		}
	}
	label := op + " " + scope
	return s.add(label, Rule{Label: label, Value: "if " + expr, Line: line, Level: level})
}

var namePattern = regexp.MustCompile(`^\$?[A-Za-z_][A-Za-z_0-9]*$`)

func (c *Change) firebaseChange() {
	a, b := c.Before, c.After
	title := "Condition changed"
	if a.Definition != "" && a.Definition == b.Definition {
		c.Before.Line = a.HelperLine
		c.After.Line = b.HelperLine
	}
	switch {
	case b.Line == 0:
		title = "Rule removed"
	case b.Level == "public" && a.Level != "public":
		title = "Unconditional allow"
		c.High = true
	case b.Level == "never":
		title = "Condition is always false"
	case b.Level == "signed in" && a.Level == "matching UID":
		title = "UID check removed"
		c.High = true
	case b.Level == "unknown":
		title = "Review condition"
	case a.Line == 0:
		title = "Rule added"
	}
	c.Title = title + " · " + cmp.Or(b.Label, a.Label)
	c.Detail = "Only this rule is compared. Other matching rules can also grant access."
	if a.Level == "unknown" || b.Level == "unknown" {
		c.Detail = "This condition needs manual review. Its effect on access is unknown."
		return
	}
	actors := []string{"Signed out", "Signed in"}
	if a.Level == "matching UID" || b.Level == "matching UID" {
		actors = []string{"Signed out", "Different UID", "Matching UID"}
	}
	for i, actor := range actors {
		c.Cases = append(c.Cases, Case{actor, matchResult(a.Level, i), matchResult(b.Level, i)})
	}
}

func matchResult(level string, actor int) string {
	if level == "" {
		return "No rule"
	}
	if level == "public" || level == "signed in" && actor > 0 || level == "matching UID" && actor == 2 {
		return "Allows"
	}
	return "No grant"
}
