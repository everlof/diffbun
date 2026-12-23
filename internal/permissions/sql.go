package permissions

import (
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

var sqlCandidate = regexp.MustCompile(`(?i)\b(grant|revoke|policy|row\s+level\s+security)\b`)
var sqlGrant = regexp.MustCompile(`^(grant|revoke) ([a-z, ]+) on (?:table )?([a-z_][a-z0-9_.]*) (to|from) ([a-z_][a-z0-9_, ]*?)( with grant option)?$`)
var sqlSecurity = regexp.MustCompile(`^alter table (?:only )?([a-z_][a-z0-9_.]*) (enable|disable|force|no force) row level security$`)
var sqlPolicy = regexp.MustCompile(`^(create|alter|drop) policy (?:if exists )?([a-z_][a-z0-9_]*) on ([a-z_][a-z0-9_.]*)( .*)?$`)
var sqlName = regexp.MustCompile(`^[a-z_][a-z0-9_]*$`)

func MayContainSQL(text string) bool { return sqlCandidate.MatchString(text) }

// Compare literal SQL declarations, never migration state. Skip procedural
// bodies, strings and comments so examples inside them cannot become grants.
func readSQL(data []byte) (Snapshot, bool) {
	if !sqlCandidate.Match(data) {
		return Snapshot{}, true
	}
	s := snapshot(postgres)
	raw := string(data)
	line, start, from := 1, 0, 0
	var buf strings.Builder
	for i := 0; i < len(raw); {
		rest := raw[i:]
		if strings.HasPrefix(rest, "--") {
			n := strings.IndexByte(rest, '\n')
			if n < 0 {
				break
			}
			i += n
			continue
		}
		if strings.HasPrefix(rest, "/*") {
			n := strings.Index(rest[2:], "*/")
			if n < 0 || strings.Contains(rest[2:n+2], "/*") {
				return Snapshot{}, false
			}
			line += strings.Count(rest[:n+4], "\n")
			buf.WriteByte(' ')
			i += n + 4
			continue
		}
		if raw[i] == '$' {
			return Snapshot{}, false
		}
		if raw[i] == '\'' || raw[i] == '"' {
			q := raw[i]
			j := i + 1
			for ; j < len(raw); j++ {
				if raw[j] == '\\' {
					return Snapshot{}, false
				}
				if raw[j] != q {
					continue
				}
				if j+1 < len(raw) && raw[j+1] == q {
					j++
					continue
				}
				break
			}
			if j >= len(raw) {
				return Snapshot{}, false
			}
			line += strings.Count(raw[i:j+1], "\n")
			// A plain name means the same with and without its quotes.
			if name := raw[i+1 : j]; q == '"' && sqlName.MatchString(name) {
				buf.WriteString(name)
			} else {
				buf.WriteByte('?')
			}
			i = j + 1
			continue
		}
		ch := raw[i]
		i++
		if ch == '\n' {
			line++
		}
		if ch == ';' {
			s.sqlStatement(buf.String(), raw[from:i], start)
			start, from = 0, i
			buf.Reset()
			continue
		}
		if start == 0 && ch > ' ' {
			start = line
		}
		buf.WriteByte(ch)
	}
	s.sqlStatement(buf.String(), raw[from:], start)
	if len(s.Rules)+len(s.Unknown) == 0 {
		return Snapshot{}, true
	}
	return s, true
}

// An unreadable statement may hold a declaration that seems to be missing, if
// it names the same policy, table and roles and the other side doesn't have it.
func withUnreadSQL(side, other Snapshot) Snapshot {
	words := func(s string) []string {
		return strings.FieldsFunc(s, func(r rune) bool { return strings.ContainsRune(" ,()", r) })
	}
	shared := map[string]bool{}
	for _, text := range other.Opaque["sql"] {
		shared[text] = true
	}
	var unread []map[string]bool
	for _, text := range side.Opaque["sql"] {
		if shared[text] {
			continue
		}
		named := map[string]bool{"on": true, "for": true, "forced": true}
		text, _, _ = strings.Cut(text, "\x00")
		for _, word := range words(text) {
			named[word] = true
		}
		unread = append(unread, named)
	}
	side.Unknown = maps.Clone(side.Unknown)
	for key := range other.Rules {
		if len(unread) == 0 || side.Rules[key].Line != 0 {
			continue
		}
		need := words(key)
		table := need[slices.Index(need, "on")+1]
		schema, _, _ := strings.Cut(table, ".")
		if slices.ContainsFunc(unread, func(named map[string]bool) bool {
			all := named["tables"] && (named[schema] || schema == table)
			return !slices.ContainsFunc(need, func(word string) bool { return !named[word] && !(all && word == table) })
		}) {
			side.Unknown[key] = true
		}
	}
	return side
}

func (s Snapshot) sqlStatement(text, raw string, line int) {
	q := strings.ToLower(strings.Join(strings.Fields(text), " "))
	if !sqlCandidate.MatchString(q) {
		return
	}
	unknown := func() {
		s.Unknown["sql:"+strconv.Itoa(line)] = true
		text := q
		if strings.Contains(q, "?") { // the strings tell two statements apart
			text += "\x00" + strings.TrimSpace(raw)
		}
		s.Opaque["sql"] = append(s.Opaque["sql"], text)
	}
	// The last statement decides. A migration often drops a policy to create it
	// again, and enables row security before it forces it on the owner too.
	if m := sqlSecurity.FindStringSubmatch(q); m != nil {
		key := "row security on " + m[1]
		if strings.HasSuffix(m[2], "force") {
			key = "forced " + key
		}
		delete(s.Rules, key)
		if !s.add(key, Rule{Label: key, Line: line, Value: q, Level: m[2], Broad: m[2] == "disable" || m[2] == "no force"}) {
			unknown()
		}
		return
	}
	if m := sqlPolicy.FindStringSubmatch(q); m != nil {
		key := "policy " + m[2] + " on " + m[3]
		old := s.Rules[key]
		delete(s.Rules, key)
		if strings.Contains(q, "?") {
			unknown()
			return
		}
		r := Rule{Label: key, Line: line, Value: q, Broad: strings.Contains(q, "(true)") || m[1] == "drop"}
		// ALTER leaves what it doesn't mention as it was.
		if m[1] == "alter" && old.Line != 0 {
			r.Value, r.Broad = old.Value+"; "+q, r.Broad || old.Broad
		}
		if !s.add(key, r) {
			unknown()
		}
		return
	}
	m := sqlGrant.FindStringSubmatch(q)
	if m == nil || (m[1] == "grant") != (m[4] == "to") {
		unknown()
		return
	}
	var ops []string
	for _, op := range strings.Split(m[2], ",") {
		op = strings.TrimSpace(op)
		switch op {
		case "select", "insert", "update", "delete", "truncate", "references", "trigger", "all", "all privileges", "maintain":
			ops = append(ops, op)
			if m[6] != "" {
				ops = append(ops, op+m[6])
			}
		default:
			unknown()
			return
		}
	}
	var subjects []string
	for _, subject := range strings.Split(m[5], ",") {
		subject = strings.TrimSpace(subject)
		if !sqlName.MatchString(subject) {
			unknown()
			return
		}
		subjects = append(subjects, subject)
	}
	key := m[1] + " on " + m[3] + " for " + sorted(subjects)
	s.assignment(key, key, line, Assignment{Subjects: subjects, Operations: ops, Resources: []string{m[3]}, Kind: m[1]})
}
