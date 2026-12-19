package firmware

import (
	"fmt"
	"math/bits"
	"regexp"
	"strconv"
	"strings"
)

var define = regexp.MustCompile(`^\s*#\s*define\s+([A-Za-z_]\w*)\s+(.+)$`)
var number = regexp.MustCompile(`^(0[xX][a-fA-F0-9]+|0[bB][01]+|[0-9]+)(?:[uU](?:ll|LL|l|L)?|(?:ll|LL|l|L)[uU]?)?`)
var constantToken = regexp.MustCompile(`[0-9][A-Za-z0-9_]*|[A-Za-z_][A-Za-z0-9_]*`)
var opOrder = []string{"|", "^", "&", "<< >>", "+ -", "* / %"}

type expression struct{ rest string }

func (e *expression) trim() { e.rest = strings.TrimSpace(e.rest) }
func (e *expression) take(s string) bool {
	e.trim()
	if !strings.HasPrefix(e.rest, s) {
		return false
	}
	e.rest = e.rest[len(s):]
	return true
}
func (e *expression) parse(level int) (uint64, bool) {
	if level == len(opOrder) {
		if e.take("(") {
			x, ok := e.parse(0)
			return x, ok && e.take(")")
		}
		m := number.FindStringSubmatch(e.rest)
		if m == nil {
			return 0, false
		}
		e.rest = e.rest[len(m[0]):]
		v, err := strconv.ParseUint(m[1], 0, 64)
		return v, err == nil
	}
	v, ok := e.parse(level + 1)
	for ok {
		op := ""
		for _, s := range strings.Fields(opOrder[level]) {
			if e.take(s) {
				op = s
				break
			}
		}
		if op == "" {
			return v, true
		}
		var n uint64
		n, ok = e.parse(level + 1)
		if !ok {
			return 0, false
		}
		switch op {
		case "+":
			ok = v+n >= v
			v += n
		case "-":
			ok = v >= n
			v -= n
		case "*":
			var high uint64
			high, v = bits.Mul64(v, n)
			ok = high == 0
		case "/", "%":
			if n == 0 {
				return 0, false
			}
			if op == "/" {
				v /= n
			} else {
				v %= n
			}
		case "<<":
			ok = n < 64 && (v<<n)>>n == v
			v <<= n
		case ">>":
			ok = n < 64
			v >>= n
		case "&":
			v &= n
		case "|":
			v |= n
		case "^":
			v ^= n
		}
	}
	return 0, false
}

// A bounded mathematical preview. Do not infer units from identifiers or
// silently emulate the host's promotions and overflow on an unknown target.
func Constant(s string) (string, string, bool) {
	return ConstantWith(s, nil)
}

// ConstantWith uses only the supplied unique object definitions. Substitute
// their tokens before parsing so an unparenthesized replacement retains its
// precedence. This illustrates one spelling, not an active preprocessor branch.
func ConstantWith(s string, definitions map[string]string) (string, string, bool) {
	if len(s) > 400 {
		return "", "", false
	}
	m := define.FindStringSubmatch(s)
	if m == nil {
		return "", "", false
	}
	raw, _, _ := strings.Cut(m[2], "//")
	var assumed []string
	for {
		replaced := false
		for _, span := range constantToken.FindAllStringIndex(raw, -1) {
			token := raw[span[0]:span[1]]
			if token[0] >= '0' && token[0] <= '9' {
				continue
			}
			line := definitions[token]
			if token == m[1] || len(assumed) >= 12 || len(line) > 400 {
				return "", "", false
			}
			d := define.FindStringSubmatch(line)
			if d == nil || d[1] != token {
				return "", "", false
			}
			value, _, _ := strings.Cut(d[2], "//")
			raw = raw[:span[0]] + " " + value + " " + raw[span[1]:]
			if len(raw) > 400 {
				return "", "", false
			}
			assumed = append(assumed, token)
			replaced = true
			break
		}
		if !replaced {
			break
		}
	}
	if strings.ContainsAny(raw, "\"'") || strings.Contains(raw, "++") || strings.Count(raw, "(") > 20 {
		return "", "", false
	}
	e := expression{raw}
	v, ok := e.parse(0)
	e.trim()
	if !ok || e.rest != "" {
		return "", "", false
	}
	label := "bits"
	if bits.OnesCount64(v) == 1 {
		label = "bit"
	}
	description := fmt.Sprintf("Integer illustration · %d (0x%X) · %d set %s. C widths and overflow are excluded.", v, v, bits.OnesCount64(v), label)
	if len(assumed) > 0 {
		description += " Assumes the captured definitions of " + strings.Join(assumed, ", ") + " apply."
	}
	return m[1], description, true
}
