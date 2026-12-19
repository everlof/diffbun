package analysis

import (
	"bytes"
	"regexp"
	"strings"
)

// An attribute before a static record can make the grammar accept the
// keyword "struct" as a function name, even without an error node.
var cStaticMarker = regexp.MustCompile(`(?m)^[ \t]*[A-Z_][A-Z_0-9]*[ \t]+static[ \t]+(struct|union|enum)\b`)

// A retry is allowed to hide macro syntax, never a preprocessor branch
// or a function body. Keep physical offsets into the original buffer.
type cProjection struct {
	text           []byte
	refs           [][2]int
	prefix, suffix map[uint32]int
}

var cUpper = regexp.MustCompile(`^[A-Z_][A-Z_0-9]*$`)
var cIndexLiteral = regexp.MustCompile(`^(?:[0-9]+|0[xX][a-fA-F0-9]+)[uUlL]*$`)

// Return matching delimiters in constant time, including nested macro
// arguments. Braces and directives terminate a candidate invocation.
func cPairs(src []byte, tokens [][]int) []int {
	end := make([]int, len(tokens))
	var pending []int
	for i, t := range tokens {
		switch src[t[0]] {
		case '(', '[':
			pending = append(pending, i)
		case ')', ']':
			if len(pending) == 0 {
				continue
			}
			j := pending[len(pending)-1]
			if (src[tokens[j][0]] == '(') != (src[t[0]] == ')') {
				pending = nil
				continue
			}
			pending = pending[:len(pending)-1]
			end[j] = i
		case '#', '{', '}', ';':
			pending = nil
		}
	}
	return end
}

func cAccessQualifier(s string) bool {
	switch s {
	case "__I", "__O", "__IO", "__IM", "__OM", "__IOM":
		return true
	}
	return false
}

// A suffix macro follows an object declarator. Keep uppercase function
// prototypes such as "static int READ(FLAGS)" intact during a retry.
func cObjectBeforeSuffix(before, prev string) bool {
	switch prev {
	case "]":
		return true
	case "void", "char", "int", "short", "long", "unsigned", "signed", "float", "double", "bool", "_Bool":
		return false
	}
	if before == "static" || before == "inline" || before == "extern" {
		return false
	}
	return cIdentifier.MatchString(prev) && (cIdentifier.MatchString(before) || before == "*")
}

// Embedded code sometimes selects an if header at preprocessing time,
// sharing the body between both variants. Other files independently guard
// the if and the else-if clauses. Accept only these adjacent, non-nested
// forms. The parser must still accept both conditions and every statement.
func cGuardDirectives(src []byte, tokens [][]int, pairs []int, at func(int) string) (map[int]bool, map[int]bool) {
	type directive struct {
		start, body int
		key         string
	}
	var dirs []directive
	for i := 0; i < len(tokens); i++ {
		t := tokens[i]
		if src[t[0]] != '#' || i > 0 && bytes.IndexByte(src[tokens[i-1][1]:t[0]], '\n') < 0 {
			continue
		}
		j := i + 1
		for j < len(tokens) && bytes.IndexByte(src[tokens[j-1][1]:tokens[j][0]], '\n') < 0 {
			j++
		}
		key := at(i + 1)
		if j <= i+1 || bytes.Contains(src[t[0]:tokens[j-1][1]], []byte("\n")) || at(j-1) == "\\" ||
			key == "endif" && j != i+2 || key != "endif" && j <= i+2 {
			key = ""
		}
		dirs = append(dirs, directive{i, j, key})
		i = j - 1
	}
	hidden, emptyBody := map[int]bool{}, map[int]bool{}
	header := func(start, end int) bool {
		return at(start) == "if" && at(start+1) == "(" && pairs[start+1] == end-2 && at(end-1) == "{"
	}
	for i := 0; i+2 < len(dirs); i++ {
		a, b, c := dirs[i], dirs[i+1], dirs[i+2]
		if a.key != "if" || at(a.body) != "if" {
			continue
		}
		switch {
		case b.key == "elif" && c.key == "endif" && header(a.body, b.start) && header(b.body, c.start):
			// Give the first guard an empty statement in the retry buffer
			// so both conditions are parsed and the shared body occurs once.
			emptyBody[b.start-1] = true
		case b.key == "endif" && b.body == c.start && c.key == "if" && at(c.body) == "else" &&
			at(c.body+1) == "if" && i+3 < len(dirs) && dirs[i+3].key == "endif" &&
			at(b.start-1) == "}" && at(dirs[i+3].start-1) == "}":
			hidden[dirs[i+3].start] = true
		default:
			continue
		}
		hidden[a.start], hidden[b.start], hidden[c.start] = true, true, true
	}
	return hidden, emptyBody
}

// Keep all initializer branches, including designators and nested lists.
// Mask balanced directive groups inside "= { ... }" and recognized file-scope
// macros. Preserve byte positions and physical line boundaries.
func cSyntaxProjection(src []byte) cProjection {
	type group struct {
		depth   int
		hasElse bool
	}
	var stack []group
	p := cProjection{prefix: map[uint32]int{}, suffix: map[uint32]int{}}
	blank := func(start, end int) {
		if p.text == nil {
			p.text = bytes.Clone(src)
		}
		for j := start; j < end; j++ {
			if p.text[j] != '\n' && p.text[j] != '\r' {
				p.text[j] = ' '
			}
		}
	}
	depth, init, skip := 0, 0, 0
	equal := false
	tokens := cTokens.FindAllIndex(src, 100001)
	if len(tokens) > 100000 {
		return cProjection{}
	}
	pairs := cPairs(src, tokens)
	at := func(i int) string {
		if i < 0 || i >= len(tokens) {
			return ""
		}
		return string(src[tokens[i][0]:tokens[i][1]])
	}
	guards, emptyBody := cGuardDirectives(src, tokens, pairs, at)
	reference := func(start, end int) {
		blank(start, end)
		skip = end
		p.refs = append(p.refs, [2]int{start, end})
		equal = false
	}
	for i, span := range tokens {
		start, end := span[0], span[1]
		if start < skip {
			continue
		}
		token := string(src[start:end])
		if strings.HasPrefix(token, "/*") || strings.HasPrefix(token, "//") {
			continue
		}
		first := i == 0 || bytes.IndexByte(src[tokens[i-1][1]:start], '\n') >= 0
		prev, next := at(i-1), at(i+1)
		upper := cUpper.MatchString(token)
		// Record qualifiers and attributes affect a declaration's key even
		// though the grammar cannot consume them as specifiers.
		if cAccessQualifier(token) && cIdentifier.MatchString(next) ||
			depth == 0 && first && upper && (next == "static" || next == "inline" ||
				cIdentifier.MatchString(next) && cIdentifier.MatchString(at(i+2)) && !cUpper.MatchString(at(i+2)) && at(i+3) == "(") {
			p.prefix[uint32(tokens[i+1][0])] = start
			reference(start, end)
			continue
		}
		if upper && prev == "if" && next == "(" && pairs[i+1] > 0 {
			// Branch-prediction wrappers such as if LIKELY(expr).
			reference(start, end)
			continue
		}
		if depth > 0 && upper && cUpper.MatchString(prev) && at(i-2) == "(" && (next == "," || next == ")") {
			// Adjacent macro fragments in an argument, e.g. ROOT FILENAME.
			reference(start, end)
			continue
		}
		if next == "(" && pairs[i+1] > 0 && cIdentifier.MatchString(token) {
			close := pairs[i+1]
			stop, after := tokens[close][1], at(close+1)
			switch {
			case depth == 0 && first && upper:
				// Registration, test and typed declaration macros can occupy
				// a whole line without a trailing semicolon.
				rest, _, _ := bytes.Cut(src[stop:], []byte("\n"))
				rest = bytes.TrimSpace(rest)
				typed := at(i+3) == "," && at(i+5) == "," && (at(i+6) == "struct" || at(i+6) == "const")
				if after != "{" && (after == ";" && typed || len(rest) == 0 || bytes.HasPrefix(rest, []byte("//"))) {
					if after == ";" {
						stop = tokens[close+1][1]
					}
					reference(start, stop)
					continue
				}
			case depth == 0 && after == ";" && (token == "__attribute__" ||
				upper && close == i+3 && cUpper.MatchString(at(i+2)) && cObjectBeforeSuffix(at(i-2), prev)):
				p.suffix[uint32(tokens[i-1][1])] = stop
				reference(start, stop)
				continue
			case depth > 0 && first && after == "{" && (upper || strings.Contains(token, "foreach") || strings.Contains(token, "for_each")):
				// The body of a macro-driven loop remains a compound statement.
				reference(start, stop)
				continue
			case depth > 0 && (strings.HasPrefix(prev, "\"") || strings.HasPrefix(after, "\"")) && close == i+3 && cUpper.MatchString(at(i+2)):
				// A stringification macro adjacent to a literal.
				reference(start, stop)
				continue
			case token == "offsetof" && at(i+3) == "," && cIdentifier.MatchString(at(i+4)):
				// The C grammar accepts a member name here but rejects
				// constant array subscripts in a member designator.
				j := i + 5
				for at(j) == "[" && pairs[j] == j+2 && cIndexLiteral.MatchString(at(j+1)) {
					j += 3
				}
				if j == close && j > i+5 {
					blank(tokens[i+5][0], tokens[close][0])
				}
			case upper && depth > 0 && at(i+3) == "," && at(i+4) == "struct" && cIdentifier.MatchString(at(i+5)) && at(i+6) == ",":
				// A type argument in a container macro. Keep the tag in place.
				blank(tokens[i+4][0], tokens[i+4][1])
			}
		}
		switch token {
		case "{":
			if emptyBody[i] && depth > 0 && init == 0 && p.text != nil {
				p.text[start] = ';'
				continue
			}
			depth++
			if equal && init == 0 {
				init = depth
			}
		case "}":
			if len(stack) > 0 && depth <= stack[len(stack)-1].depth {
				return cProjection{}
			}
			if depth == init {
				init = 0
			}
			depth--
		case "#":
			if i+1 == len(tokens) {
				return cProjection{}
			}
			line := bytes.LastIndexByte(src[:start], '\n') + 1
			if len(bytes.TrimSpace(src[line:start])) != 0 {
				return cProjection{}
			}
			// Skip macro bodies too. Braces there do not belong to C scopes.
			for skip = start; ; skip++ {
				n := bytes.IndexByte(src[skip:], '\n')
				if n < 0 {
					skip = len(src)
					break
				}
				skip += n
				if !bytes.HasSuffix(bytes.TrimSuffix(src[start:skip], []byte("\r")), []byte("\\")) {
					break
				}
			}
			if init == 0 {
				if guards[i] && depth > 0 {
					blank(start, skip)
					if at(i+1) != "endif" {
						p.refs = append(p.refs, [2]int{tokens[i+1][1], skip})
					}
				}
				equal = false
				continue
			}
			kw := tokens[i+1]
			if kw[1] > skip || bytes.Contains(src[start:skip], []byte("\n")) {
				return cProjection{}
			}
			key := string(src[kw[0]:kw[1]])
			switch key {
			case "if", "ifdef", "ifndef":
				stack = append(stack, group{depth: depth})
			case "else", "elif", "endif":
				if len(stack) == 0 || stack[len(stack)-1].depth != depth {
					return cProjection{}
				}
				if key == "endif" {
					stack = stack[:len(stack)-1]
				} else if stack[len(stack)-1].hasElse {
					return cProjection{}
				} else if key == "else" {
					stack[len(stack)-1].hasElse = true
				}
			default:
				return cProjection{}
			}
			arg := cKey(string(src[kw[1]:skip]))
			if key != "else" && key != "endif" {
				if arg == "" || (key == "ifdef" || key == "ifndef") && !cIdentifier.MatchString(arg) {
					return cProjection{}
				}
				p.refs = append(p.refs, [2]int{kw[1], skip})
			} else if arg != "" {
				return cProjection{}
			}
			blank(start, skip)
		}
		equal = token == "="
	}
	if len(stack) > 0 || init != 0 {
		return cProjection{}
	}
	return p
}
