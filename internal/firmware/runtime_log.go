package firmware

import (
	"bytes"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

// This is an importer for existing CI output. Ignore stack dumps and
// absolute build-machine paths that cannot be linked to the checkout.
var runtimeLine = regexp.MustCompile("^([^:]+):([0-9]+):([0-9]+): runtime error: (.+)$")

func (r *Record) importRuntimeLog(data []byte) error {
	if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return errors.New("invalid diagnostic log")
	}
	seen := map[string]bool{}
	skipped := 0
	for line := range strings.SplitSeq(string(data), "\n") {
		if !strings.Contains(line, "runtime error:") {
			continue
		}
		m := runtimeLine.FindStringSubmatch(strings.TrimSuffix(line, "\r"))
		if m == nil {
			skipped++
			continue
		}
		path := strings.TrimPrefix(m[1], "./")
		n, err := strconv.Atoi(m[2])
		if err != nil || n < 1 || n > 100000000 || !Path(path) || !clean(m[4]) {
			skipped++
			continue
		}
		id := "ubsan-" + Identity([]string{path, m[2], m[3], m[4]})
		if seen[id] {
			continue
		}
		seen[id] = true
		if len(r.Issues) >= 2048 {
			return errors.New("too many diagnostic records")
		}
		r.Issues = append(r.Issues, Issue{ID: id, Tool: "UBSan", Text: m[4], Path: path, Line: n, Severity: 3})
	}
	if skipped > 0 {
		r.Limits = append(r.Limits, "Some runtime diagnostics lack a usable repository location")
	}
	if len(seen) == 0 {
		r.Limits = append(r.Limits, "No source-linked runtime diagnostics in the supplied log")
	}
	return nil
}
