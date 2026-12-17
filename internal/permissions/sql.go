package permissions

import (
	"regexp"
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
	line, start := 1, 0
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
			buf.WriteByte('?')
			i = j + 1
			continue
		}
		ch := raw[i]
		i++
		if ch == '\n' {
			line++
		}
		if ch == ';' {
			s.sqlStatement(buf.String(), start)
			start = 0
			buf.Reset()
			continue
		}
		if start == 0 && ch > ' ' {
			start = line
		}
		buf.WriteByte(ch)
	}
	s.sqlStatement(buf.String(), start)
	if len(s.Rules)+len(s.Unknown) == 0 {
		return Snapshot{}, true
	}
	return s, true
}

func (s Snapshot) sqlStatement(text string, line int) {
	q := strings.ToLower(strings.Join(strings.Fields(text), " "))
	if !sqlCandidate.MatchString(q) {
		return
	}
	unknown := func() { s.Unknown["sql:"+strconv.Itoa(line)] = true }
	if m := sqlSecurity.FindStringSubmatch(q); m != nil {
		key := "row security on " + m[1]
		if !s.add(key, Rule{Label: key, Line: line, Value: q, Level: m[2], Broad: m[2] == "disable" || m[2] == "no force"}) {
			unknown()
		}
		return
	}
	if m := sqlPolicy.FindStringSubmatch(q); m != nil {
		key := "policy " + m[2] + " on " + m[3]
		if strings.Contains(q, "?") {
			unknown()
			return
		}
		if !s.add(key, Rule{Label: key, Line: line, Value: q, Broad: strings.Contains(q, "(true)") || m[1] == "drop"}) {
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
		default:
			unknown()
			return
		}
	}
	if m[6] != "" {
		ops = append(ops, "with grant option")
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
	key := m[1] + " on " + m[3] + " for " + strings.Join(subjects, ", ")
	s.assignment(key, key, line, Assignment{Subjects: subjects, Operations: ops, Resources: []string{m[3]}, Kind: m[1]})
}
