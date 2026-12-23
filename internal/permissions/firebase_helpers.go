package permissions

import (
	"regexp"
	"strings"
)

// Helpers are visible in their declaring match block and its descendants.
// Collect definitions before resolving calls, including forward references.
type ruleScope struct {
	path      string
	parent    *ruleScope
	functions map[string]ruleFunction
}

type ruleFunction struct {
	scope      *ruleScope
	parameters []string
	body       []token
	simple     bool
}

type ruleUse struct {
	scope      *ruleScope
	operations []string
	expression []token
	line       int
}

func (s *ruleScope) lookup(name string) (ruleFunction, bool) {
	for scope := s; scope != nil; scope = scope.parent {
		if f, ok := scope.functions[name]; ok {
			return f, true
		}
	}
	return ruleFunction{}, false
}

// Return the tokens between matching brackets. String literals are already
// single tokens and cannot close a block.
func enclosed(tokens []token, start int, open, close string) ([]token, int, bool) {
	depth := 0
	for i := start; i < len(tokens); i++ {
		switch tokens[i].text {
		case open:
			depth++
		case close:
			depth--
			if depth == 0 {
				return tokens[start+1 : i], i, true
			}
		}
	}
	return nil, start, false
}

func (s *ruleScope) define(tokens []token, start int) (int, bool) {
	if start+3 >= len(tokens) || tokens[start+2].text != "(" {
		return start, false
	}
	name := tokens[start+1].text
	params, i, ok := enclosed(tokens, start+2, "(", ")")
	if !ok || i+1 >= len(tokens) || tokens[i+1].text != "{" {
		return start, false
	}
	body, end, ok := enclosed(tokens, i+1, "{", "}")
	if !ok || len(body) == 0 {
		return start, false
	}
	if len(params) > 0 && len(params)%2 == 0 {
		return start, false
	}
	f := ruleFunction{scope: s, body: body}
	for j, p := range params {
		if j%2 == 0 {
			if !namePattern.MatchString(p.text) {
				return start, false
			}
			f.parameters = append(f.parameters, p.text)
		} else if p.text != "," {
			return start, false
		}
	}
	if body[0].text == "return" && body[len(body)-1].text == ";" && len(body) > 2 {
		f.body = body[1 : len(body)-1]
		f.simple = true
	}
	if s.functions == nil {
		s.functions = map[string]ruleFunction{}
	}
	if _, exists := s.functions[name]; exists {
		return start, false
	}
	s.functions[name] = f
	return end, true
}

func expressionText(tokens []token) string {
	var text strings.Builder
	last := "."
	for _, word := range tokens {
		if text.Len()+len(word.text) > 4096 {
			return ""
		}
		if spaced(last, word.text) {
			text.WriteByte(' ')
		}
		text.WriteString(word.text)
		last = word.text
	}
	return text.String()
}

var ruleOperator = regexp.MustCompile(`^(&&|==|!=|in|is)$`)
var ruleWord = regexp.MustCompile(`^\w`)

// Some operators are words. Without a space "uid in members" reads as one name.
func spaced(a, b string) bool {
	return a != "." && b != "." && (ruleOperator.MatchString(a) || ruleOperator.MatchString(b) || ruleWord.MatchString(a) && ruleWord.MatchString(b))
}

// Inline only calls with simple identifier arguments. A compound body is
// compared as text, never executed or treated as a proved allow/deny.
// Both depth and total work are bounded even for cyclic or branching calls.
func expandHelpers(scope *ruleScope, tokens []token, bindings map[string]token, depth int, budget *int) ([]token, int, bool) {
	if depth > 12 || len(tokens) > *budget {
		return nil, 0, false
	}
	*budget -= len(tokens)
	line := 0
	var result []token
	for i := 0; i < len(tokens); i++ {
		t := tokens[i]
		member := i > 0 && tokens[i-1].text == "."
		if v, ok := bindings[t.text]; ok && !member {
			t = v
		}
		if member || i+1 == len(tokens) || tokens[i+1].text != "(" {
			result = append(result, t)
			continue
		}
		f, known := scope.lookup(t.text)
		if !known {
			result = append(result, t)
			continue
		}
		args, end, ok := enclosed(tokens, i+1, "(", ")")
		if !ok {
			return nil, 0, false
		}
		params := map[string]token{}
		simple := f.simple && len(args) == max(0, len(f.parameters)*2-1)
		for j, arg := range args {
			if !simple {
				break
			}
			if j%2 == 1 {
				simple = arg.text == ","
				continue
			}
			if v, ok := bindings[arg.text]; ok {
				arg = v
			}
			simple = namePattern.MatchString(arg.text)
			params[f.parameters[j/2]] = arg
		}
		expanded, inner, ok := expandHelpers(f.scope, f.body, params, depth+1, budget)
		if !ok || len(result)+len(expanded) > 2048 {
			return nil, 0, false
		}
		if line == 0 {
			line = f.body[0].line
			if inner != 0 {
				line = inner
			}
		}
		if !simple {
			result = append(result, tokens[i:end+1]...)
			result = append(result, token{" { ", t.line})
			result = append(result, expanded...)
			result = append(result, token{" }", t.line})
		} else if i == 0 && end == len(tokens)-1 {
			result = append(result, expanded...)
		} else {
			result = append(result, token{"(", t.line})
			result = append(result, expanded...)
			result = append(result, token{")", t.line})
		}
		i = end
	}
	return result, line, true
}

func (s Snapshot) resolveUses(uses []ruleUse) bool {
	remaining := 128000
	for _, use := range uses {
		limit := min(4096, remaining)
		budget := limit
		expanded, helper, ok := expandHelpers(use.scope, use.expression, nil, 0, &budget)
		remaining -= limit - budget
		original, expr := expressionText(use.expression), expressionText(expanded)
		if original == "" || expr == "" || helper != 0 && len(original)+len(expr) > 4080 {
			ok = false
		}
		for _, op := range use.operations {
			key := op + " " + use.scope.path
			if !ok {
				s.Unknown[key] = true
				continue
			}
			earlier, repeated := s.Rules[key]
			delete(s.Rules, key)
			if !addFirebase(s, use.scope.path, op, expr, use.line) {
				return false
			}
			r := s.Rules[key]
			if helper != 0 {
				r.Definition = original
				r.HelperLine = helper
				r.Value = original + " → " + strings.TrimPrefix(r.Value, "if ")
			}
			if repeated {
				r = either(earlier, r)
			}
			if len(r.Label)+len(r.Value) > 4096 {
				s.Unknown[key] = true
			}
			s.Rules[key] = r
		}
	}
	// What an unreadable rule adds to one for the same operation can't be told,
	// unless that already allows everybody.
	for key := range s.Unknown {
		if s.Rules[key].Level != "public" {
			delete(s.Rules, key)
		}
	}
	return len(s.Rules) > 0 || len(s.Unknown) == 0
}
