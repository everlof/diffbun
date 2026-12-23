package permissions

import (
	"bytes"
	"cmp"
	"maps"
	"regexp"
	"slices"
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
	// Other tools have .rules files too, such as udev.
	if !bytes.Contains(data, []byte("cloud.firestore")) && !bytes.Contains(data, []byte("firebase.storage")) {
		return Snapshot{}, true
	}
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
			for i++; i < len(tokens) && tokens[i].text != ":" && tokens[i].text != ";"; i++ {
				switch op := tokens[i].text; op {
				case "read", "write", "get", "list", "create", "update", "delete":
					operations = append(operations, op)
				case ",":
				default:
					return Snapshot{}, false
				}
			}
			// Without a condition the rule always allows.
			if len(operations) > 0 && i < len(tokens) && tokens[i].text == ";" {
				uses = append(uses, ruleUse{scope, operations, []token{{"true", t.line}}, t.line})
				continue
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
	compact := strictOperators.Replace(strings.Join(strings.Fields(expr), ""))
	signedIn := auth + "!=null"
	switch compact {
	case "true":
		level = "public"
	case "false":
		level = "never"
	case signedIn:
		level = "signed in"
	default:
		test := strings.TrimPrefix(compact, signedIn+"&&")
		id, ok := strings.CutPrefix(test, auth+".uid==")
		if !ok {
			id, ok = strings.CutSuffix(test, "=="+auth+".uid")
		}
		if ok && namePattern.MatchString(id) && (strings.Contains(scope, "{"+id+"}") || s.Platform == realtime && strings.HasPrefix(id, "$") && strings.Contains(scope+"/", "/"+id+"/")) {
			level = "matching UID"
		}
	}
	label := op + " " + scope
	return s.add(label, Rule{Label: label, Value: "if " + expr, Line: line, Level: level})
}

// Realtime Database rules are JavaScript, where === is the usual comparison.
var strictOperators = strings.NewReplacer("===", "==", "!==", "!=")

var namePattern = regexp.MustCompile(`^\$?[A-Za-z_][A-Za-z_0-9]*$`)

// Firestore and Storage name whole groups of operations as read and write.
var operationParts = map[string][]string{"read": {"get", "list"}, "write": {"create", "update", "delete"}}

// Where one side has a rule for read and the other only for its parts, compare
// the parts. Splitting a rule is not a change, and leaving out a part is one.
func splitOperations(side, other Snapshot) Snapshot {
	rules, missing := maps.Clone(side.Rules), maps.Clone(side.Unknown)
	declared := func(key string) bool { return other.Rules[key].Line != 0 || other.Unknown[key] }
	parts := func(key string) []string {
		op, scope, _ := strings.Cut(key, " ")
		var keys []string
		for _, part := range operationParts[op] {
			keys = append(keys, part+" "+scope)
		}
		if declared(key) || !slices.ContainsFunc(keys, declared) {
			return nil
		}
		return keys
	}
	for key, r := range side.Rules {
		for _, part := range parts(key) {
			r.Label = part
			if own, exists := side.Rules[part]; exists {
				rules[part] = either(own, r)
			} else {
				rules[part] = r
			}
			delete(rules, key)
		}
	}
	for key := range side.Unknown {
		for _, part := range parts(key) {
			missing[part] = true
		}
	}
	side.Rules, side.Unknown = rules, missing
	return side
}

// Rules for one operation on one path add up: it is allowed where either is.
func either(a, b Rule) Rule {
	levels := []string{"never", "matching UID", "signed in", "public"}
	x, y := slices.Index(levels, a.Level), slices.Index(levels, b.Level)
	switch {
	case x == 3 || y == 0 || x >= y && y > 0:
		return a
	case y == 3 || x == 0 || x > 0 && y > 0:
		return b
	}
	tests := append(strings.Split(strings.TrimPrefix(a.Value, "if "), " || "), strings.Split(strings.TrimPrefix(b.Value, "if "), " || ")...)
	slices.Sort(tests)
	return Rule{Label: a.Label, Value: "if " + strings.Join(slices.Compact(tests), " || "), Line: a.Line, Level: "unknown"}
}

// {name} and $name stand for one segment of a path, {name=**} for any number.
// A Realtime Database rule also covers everything below its own path.
func rulePath(pattern, target string, database bool) bool {
	if database && pattern == "/" {
		return true
	}
	rest := func(name string) bool { return strings.HasSuffix(name, "=**}") }
	want, got := strings.Split(pattern, "/"), strings.Split(target, "/")
	i, j, star, restart := 0, 0, -1, 0
	for j < len(got) {
		switch {
		case i < len(want) && rest(want[i]):
			star, restart = i, j
			i++
		case i < len(want) && (want[i] == got[j] || strings.HasPrefix(want[i], "{") || database && strings.HasPrefix(want[i], "$")):
			i++
			j++
		case star >= 0:
			restart++
			i, j = star+1, restart
		default:
			return database && i == len(want)
		}
	}
	for i < len(want) && rest(want[i]) {
		i++
	}
	return i == len(want)
}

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
