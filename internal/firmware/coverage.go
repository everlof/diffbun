package firmware

import (
	"bytes"
	"errors"
	"path"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Keep "executed at least once", not summed counters. Multiple test runs
// and duplicated records may describe the same executions. An absent key
// means no measurement, distinct from an explicit zero count.
type FunctionHit struct {
	Line int
	Hit  bool
}
type BranchHits struct{ Hit, Total int }
type FileHits struct {
	Branches  map[int]BranchHits
	Lines     map[int]bool
	Functions map[string]FunctionHit
}
type LCOV struct {
	Files   map[string]*FileHits
	Skipped int
}

func ReadLCOV(data []byte, root string) (*LCOV, error) {
	// The prefix is only a lexical mapping. Never open reported source files.
	if root != "" {
		root = strings.TrimSuffix(root, "/")
		if !strings.HasPrefix(root, "/") || !Path(root[1:]) {
			return nil, errors.New("invalid LCOV source root")
		}
	}
	invalid := errors.New("invalid or oversized LCOV report")
	if len(data) == 0 || len(data) > MaxSummary || !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return nil, invalid
	}
	out := &LCOV{Files: map[string]*FileHits{}}
	var file *FileHits
	open := false
	var starts map[string]int
	var calls map[string]bool
	lineNumber := func(v string) int {
		n, err := strconv.ParseUint(v, 10, 32)
		if err != nil || n > 100000000 {
			return 0
		}
		return int(n)
	}
	var current string
	type branchID struct {
		file       *FileHits
		line       int
		block, arm uint64
	}
	branches := map[branchID]bool{}
	ambiguous := map[string]map[string]bool{}
	lines, functions := 0, 0
	for line := range strings.SplitSeq(string(data), "\n") {
		line = strings.TrimSuffix(line, "\r")
		key, body, _ := strings.Cut(line, ":")
		switch {
		case key == "SF":
			if open {
				return nil, invalid
			}
			open = true
			current = strings.TrimPrefix(body, "./")
			if root != "" {
				current = strings.TrimPrefix(current, root+"/")
			}
			if !Path(current) || len(current) > 1024 {
				out.Skipped++
				continue
			}
			file = out.Files[current]
			if file == nil {
				if len(out.Files) >= 2048 {
					return nil, invalid
				}
				file = &FileHits{Branches: map[int]BranchHits{}, Lines: map[int]bool{}, Functions: map[string]FunctionHit{}}
				out.Files[current] = file
			}
			starts = map[string]int{}
			calls = map[string]bool{}
		case line == "end_of_record":
			if !open {
				return nil, invalid
			}
			if file != nil {
				for name, hit := range calls {
					n, ok := starts[name]
					if !ok || ambiguous[current][name] {
						out.Skipped++
						continue
					}
					prev, exists := file.Functions[name]
					if n == 0 || exists && prev.Line != n {
						// A function name alone cannot identify multiple definitions.

						if ambiguous[current] == nil {
							ambiguous[current] = map[string]bool{}
						}
						ambiguous[current][name] = true
						delete(file.Functions, name)
						out.Skipped++
						continue
					}
					file.Functions[name] = FunctionHit{Line: n, Hit: prev.Hit || hit}
				}
			}
			open = false
			file = nil
		case key == "BRDA" || key == "DA" || key == "FN" || key == "FNDA":
			if !open {
				return nil, invalid
			}
			if file == nil {
				continue
			}
			a, b, ok := strings.Cut(body, ",")
			if !ok || b == "" {
				return nil, invalid
			}
			if key == "BRDA" {
				fields := strings.SplitN(b, ",", 3)
				n := lineNumber(a)
				if len(fields) != 3 || n == 0 || len(branches) >= 50000 {
					return nil, invalid
				}
				block, e1 := strconv.ParseUint(fields[0], 10, 32)
				arm, e2 := strconv.ParseUint(fields[1], 10, 32)
				count, e3 := strconv.ParseUint(fields[2], 10, 64)
				if e1 != nil || e2 != nil || e3 != nil && fields[2] != "-" {
					out.Skipped++
					continue
				}
				key := branchID{file, n, block, arm}
				branches[key] = branches[key] || count > 0
			} else if key == "DA" {
				n := lineNumber(a)
				count, _, _ := strings.Cut(b, ",")
				hits, err := strconv.ParseUint(count, 10, 64)
				lines++
				if n == 0 || err != nil || lines > 100000 {
					return nil, invalid
				}
				file.Lines[n] = file.Lines[n] || hits > 0
			} else if key == "FN" {
				n := lineNumber(a)
				// A demangled C++ name can contain a comma as well.
				if end, name, found := strings.Cut(b, ","); found && lineNumber(end) > 0 {
					if lineNumber(end) < n {
						return nil, invalid
					}
					b = name
				}
				b = strings.TrimPrefix(b, path.Base(current)+":")
				functions++
				if n > 0 && len(b) > 512 {
					continue // a long template name, which its FNDA record counts as skipped
				}
				if n == 0 || !clean(b) || b == "" || functions > 8192 {
					return nil, invalid
				}
				if prev, exists := starts[b]; exists && prev != n {
					n = 0
				}
				starts[b] = n
			} else {
				b = strings.TrimPrefix(b, path.Base(current)+":")
				hits, err := strconv.ParseUint(a, 10, 64)
				if err == nil && len(b) > 512 {
					out.Skipped++
					continue
				}
				if err != nil || b == "" || !clean(b) || len(calls) >= 8192 {
					return nil, invalid
				}
				calls[b] = calls[b] || hits > 0
			}
		}
	}
	if open || len(out.Files) == 0 {
		return nil, invalid
	}
	for id, hit := range branches {
		counts := id.file.Branches[id.line]
		counts.Total++
		if hit {
			counts.Hit++
		}
		id.file.Branches[id.line] = counts
	}
	for p, f := range out.Files {
		if len(f.Lines)+len(f.Functions)+len(f.Branches) == 0 {
			delete(out.Files, p)
		}
	}
	if len(out.Files) == 0 {
		return nil, errors.New("no usable LCOV measurements")
	}
	return out, nil
}
