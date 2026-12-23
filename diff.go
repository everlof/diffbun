package main

import (
	"regexp"
	"strconv"
	"strings"
)

var hunkPattern = regexp.MustCompile(`^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@ ?(.*)$`)

// A merge's hunk names a range in each parent, with an @ more for each.
var mergeHunkPattern = regexp.MustCompile(`^(@@@+) (-\d+(?:,\d+)?)(?: -\d+(?:,\d+)?)+ (\+\d+(?:,\d+)?) @@@+ ?(.*)$`)
var quotedPathsPattern = regexp.MustCompile(`"(?:[^"\\]|\\.)*"|\S+`)

func unquotePath(path string) string {
	path, _, _ = strings.Cut(path, "\t")
	if len(path) < 2 || path[0] != '"' || path[len(path)-1] != '"' {
		return path
	}
	raw := path[1 : len(path)-1]
	var out strings.Builder
	escapes := map[byte]byte{'n': '\n', 't': '\t', '"': '"', '\\': '\\', 'a': '\a', 'b': '\b', 'f': '\f', 'r': '\r', 'v': '\v'}
	for i := 0; i < len(raw); i++ {
		if raw[i] != '\\' || i+1 == len(raw) {
			out.WriteByte(raw[i])
			continue
		}
		i++
		if raw[i] >= '0' && raw[i] <= '7' {
			end := min(i+3, len(raw))
			v, err := strconv.ParseUint(raw[i:end], 8, 32)
			if err == nil {
				out.WriteByte(byte(v))
				i = end - 1
				continue
			}
		}
		if c, ok := escapes[raw[i]]; ok {
			out.WriteByte(c)
		} else {
			out.WriteByte(raw[i])
		}
	}
	return strings.ToValidUTF8(out.String(), "\ufffd")
}

func stripDiffPrefix(path string) string {
	if path == "/dev/null" {
		return ""
	}
	if len(path) > 2 && path[1] == '/' && strings.ContainsRune("abciow", rune(path[0])) {
		return path[2:]
	}
	return path
}

// startsGitFile says whether git starts a file here: its diff with one version, or a merge's with each parent.
func startsGitFile(line string) bool {
	return strings.HasPrefix(line, "diff --git ") || strings.HasPrefix(line, "diff --cc ") || strings.HasPrefix(line, "diff --combined ")
}

func pathsOfGitLine(line string) (string, string) {
	parts := strings.SplitN(line, " ", 3)
	if len(parts) != 3 {
		return "", ""
	}
	rest := parts[2]
	if parts[1] != "--git" {
		return unquotePath(rest), unquotePath(rest)
	}
	if strings.HasPrefix(rest, `"`) {
		paths := quotedPathsPattern.FindAllString(rest, -1)
		if len(paths) >= 2 {
			return stripDiffPrefix(unquotePath(paths[0])), stripDiffPrefix(unquotePath(paths[1]))
		}
	}
	half := (len(rest) - 1) / 2
	if len(rest)%2 == 1 && half >= 2 && rest[half] == ' ' && rest[2:half] == rest[half+3:] {
		return stripDiffPrefix(rest[:half]), stripDiffPrefix(rest[half+1:])
	}
	if i := strings.LastIndex(rest, " b/"); i >= 0 {
		return stripDiffPrefix(rest[:i]), rest[i+3:]
	}
	return "", ""
}

// ParseDiff accepts git patches and plain unified diffs, preserving original line numbers.
func ParseDiff(text string, commit *int) []*FileDiff {
	lines := strings.Split(text, "\n")
	files := []*FileDiff{}
	var cur *FileDiff
	var minus, plus, oldMode string
	var gitHeader, sawMinus, sawPlus bool
	finish := func() {
		if cur == nil {
			return
		}
		old, new := minus, plus
		_, oldTail, _ := strings.Cut(old, "/")
		_, newTail, _ := strings.Cut(new, "/")
		if !gitHeader && old != "" && new != "" && old != new && oldTail != "" && oldTail == newTail {
			old, new = newTail, newTail
		}
		if !gitHeader && cur.Status == "M" && len(cur.Hunks) > 0 {
			allOldEmpty, allNewEmpty := true, true
			for _, h := range cur.Hunks {
				allOldEmpty = allOldEmpty && h.OL == 0
				allNewEmpty = allNewEmpty && h.NL == 0
			}
			if allOldEmpty {
				cur.Status = "A"
			} else if allNewEmpty {
				cur.Status = "D"
			}
		}
		if old == "" && new != "" && cur.Status == "M" && sawMinus {
			cur.Status = "A"
		}
		if new == "" && old != "" && cur.Status == "M" && sawPlus {
			cur.Status = "D"
		}
		if cur.Status == "D" && old != "" {
			cur.Path = old
		} else if new != "" && (cur.Status != "R" && cur.Status != "C" || cur.Path == "") {
			cur.Path = new
		}
		if cur.Status == "M" && old != "" && new != "" && old != new {
			cur.OldPath, cur.Status = old, "R"
		}
	}
	for i := 0; i < len(lines); {
		line := lines[i]
		isGit := startsGitFile(line)
		isPlain := strings.HasPrefix(line, "--- ") && i+1 < len(lines) && strings.HasPrefix(lines[i+1], "+++ ") && (cur == nil || len(cur.Hunks) > 0 || sawMinus)
		if isGit || isPlain {
			finish()
			gitHeader, sawMinus, sawPlus = isGit, false, false
			minus, plus = "", ""
			if isGit {
				minus, plus = pathsOfGitLine(line)
			}
			path := plus
			if path == "" {
				path = minus
			}
			cur = &FileDiff{Path: path, Status: "M", Commit: commit, Lang: "text", Kind: "other", Commits: map[int]bool{}}
			files = append(files, cur)
			if isGit {
				i++
			}
			for i < len(lines) && !startsGitFile(lines[i]) && !strings.HasPrefix(lines[i], "@@ ") {
				h := lines[i]
				switch {
				case strings.HasPrefix(h, "--- "):
					minus, sawMinus = stripDiffPrefix(unquotePath(h[4:])), true
				case strings.HasPrefix(h, "+++ "):
					plus, sawPlus = stripDiffPrefix(unquotePath(h[4:])), true
					i++
					goto headerDone
				case strings.HasPrefix(h, "new file mode"):
					cur.Status = "A"
				case strings.HasPrefix(h, "deleted file mode"):
					cur.Status = "D"
				case strings.HasPrefix(h, "rename from "):
					cur.OldPath, cur.Status = unquotePath(h[12:]), "R"
				case strings.HasPrefix(h, "rename to "):
					cur.Path = unquotePath(h[10:])
					plus = cur.Path
				case strings.HasPrefix(h, "copy from "):
					cur.OldPath, cur.Status = unquotePath(h[10:]), "C"
				case strings.HasPrefix(h, "copy to "):
					cur.Path = unquotePath(h[8:])
					plus = cur.Path
				case strings.HasPrefix(h, "similarity index ") || strings.HasPrefix(h, "dissimilarity index "):
					v := 0
					for _, c := range h {
						if c >= '0' && c <= '9' {
							v = v*10 + int(c-'0')
						}
					}
					cur.Similarity = intPtr(v)
				case strings.HasPrefix(h, "index "):
					fields := strings.Fields(strings.TrimPrefix(h, "index "))
					if len(fields) > 0 {
						cur.OldOID, cur.NewOID, _ = strings.Cut(fields[0], "..")
					}
				case strings.HasPrefix(h, "old mode "):
					oldMode = h[9:]
				case strings.HasPrefix(h, "new mode "):
					cur.Mode = oldMode + " → " + h[9:]
				case strings.HasPrefix(h, "Binary files ") || strings.HasPrefix(h, "GIT binary patch"):
					cur.Binary = true
				default:
					if !isGit {
						goto headerDone
					}
				}
				i++
			}
		headerDone:
			continue
		}
		if m := hunkPattern.FindStringSubmatch(line); m != nil && cur != nil {
			i = parseHunk(cur, m, lines, i+1)
			continue
		}
		if m := mergeHunkPattern.FindStringSubmatch(line); m != nil && cur != nil {
			i = parseMergeHunk(cur, m, lines, i+1)
			continue
		}
		i++
	}
	finish()
	result := files[:0]
	for _, f := range files {
		if (f.Status == "R" || f.Status == "C") && f.OldPath == f.Path {
			f.OldPath, f.Status = "", "M"
		}
		if f.Path != "" {
			result = append(result, f)
		}
	}
	return result
}

// parseMergeHunk reads a hunk of a merge's combined diff as what the merge changed in its first parent. A line has a
// column for each parent: only the first one's counts, and a line that was in another parent alone is left out.
func parseMergeHunk(f *FileDiff, m, lines []string, i int) int {
	parents := len(m[1]) - 1
	var rows []string
	kept := false
	for ; i < len(lines); i++ {
		line := lines[i]
		if strings.HasPrefix(line, `\`) {
			if kept {
				rows = append(rows, line)
			}
			continue
		}
		if len(line) < parents || strings.Trim(line[:parents], " +-") != "" {
			break
		}
		kept = line[0] != ' ' || !strings.Contains(line[:parents], "-")
		if kept {
			rows = append(rows, line[:1]+line[parents:])
		}
	}
	if header := hunkPattern.FindStringSubmatch("@@ " + m[2] + " " + m[3] + " @@ " + m[4]); header != nil {
		parseHunk(f, header, rows, 0)
	}
	return i
}

func parseHunk(f *FileDiff, m, lines []string, i int) int {
	oldStart, _ := strconv.Atoi(m[1])
	newStart, _ := strconv.Atoi(m[3])
	oldLen, newLen := 1, 1
	if m[2] != "" {
		oldLen, _ = strconv.Atoi(m[2])
	}
	if m[4] != "" {
		newLen, _ = strconv.Atoi(m[4])
	}
	// Count the rows first, then allocate one contiguous block instead of one object per line.
	end, count, oldLeft, newLeft := i, 0, oldLen, newLen
	for end < len(lines) && (oldLeft > 0 || newLeft > 0) {
		raw := lines[end]
		tag := byte(0)
		if len(raw) > 0 {
			tag = raw[0]
		}
		switch tag {
		case '+':
			newLeft--
			count++
		case '-':
			oldLeft--
			count++
		case ' ', 0:
			oldLeft--
			newLeft--
			count++
		case '\\':
		default:
			goto counted
		}
		end++
	}
counted:
	h := &Hunk{OS: oldStart, OL: oldLen, NS: newStart, NL: newLen, Section: strings.TrimSpace(m[5]), Lines: make([]*Line, count)}
	rows := make([]Line, count)
	o, n, row := oldStart, newStart, 0
	for i < end {
		raw := lines[i]
		tag := byte(0)
		body := ""
		if len(raw) > 0 {
			tag, body = raw[0], strings.TrimSuffix(raw[1:], "\r")
		}
		switch tag {
		case '+':
			rows[row] = Line{T: 1, N: n, Text: body}
			n++
		case '-':
			rows[row] = Line{T: 2, O: o, Text: body}
			o++
		case ' ', 0:
			rows[row] = Line{O: o, N: n, Text: body}
			o++
			n++
		case '\\':
			if row > 0 {
				rows[row-1].Detail.NoNewline = true
			}
			i++
			continue
		}
		h.Lines[row] = &rows[row]
		row++
		i++
	}
	for i < len(lines) && strings.HasPrefix(lines[i], `\`) {
		if row > 0 {
			rows[row-1].Detail.NoNewline = true
		}
		i++
	}
	f.Hunks = append(f.Hunks, h)
	return i
}
