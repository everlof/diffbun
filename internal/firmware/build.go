// Package firmware interprets build evidence. Inputs are data, never commands.
package firmware

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

func Digest(data []byte) string { return fmt.Sprintf("%x", sha256.Sum256(data)) }
func Identity(v any) string     { data, _ := json.Marshal(v); return Digest(data) }

type Command struct {
	Directory, File, Command, Output, Board, Variant, Root, CompilerID string
	Arguments                                                          []string
}
type Unit struct {
	Revision, Database, File, Directory, Compiler, CompilerID, Board, Variant, Target, Standard, CPU, ABI, Optimization, Config string
	Includes, Quote, System, Defines, Forced, Options, Limits                                                                   []string
}

func clean(s string) bool {
	return len(s) <= 4096 && !strings.ContainsAny(s, "\x00\r\n") && utf8.ValidString(s)
}
func Path(s string) bool {
	return clean(s) && s != "." && fs.ValidPath(s) && !strings.ContainsAny(s, "\\:")
}

// Parse POSIX quoting without performing expansion, substitution or redirection.
func words(s string) ([]string, error) {
	var args []string
	var word strings.Builder
	var q byte
	started := false
	flush := func() {
		if started {
			args = append(args, word.String())
			word.Reset()
			started = false
		}
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case q == 0 && (c == ' ' || c == '\t'):
			flush()
		case q != 0 && c == q:
			q = 0
		case q == 0 && (c == '\'' || c == '"'):
			q = c
			started = true
		case q != '\'' && c == '\\':
			i++
			if i >= len(s) {
				return nil, errors.New("unfinished escape")
			}
			if q == '"' && !strings.ContainsRune("\\\"$`", rune(s[i])) {
				word.WriteByte('\\')
			}
			word.WriteByte(s[i])
			started = true
		case q != '\'' && (c == '$' || c == '`') || q == 0 && strings.ContainsRune(";&|<>()*?[]{}~#", rune(c)):
			return nil, errors.New("shell syntax is unsupported")
		default:
			word.WriteByte(c)
			started = true
		}
	}
	if q != 0 {
		return nil, errors.New("unfinished quote")
	}
	flush()
	return args, nil
}

var atom = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9_.+-]{0,100}$")
var macro = regexp.MustCompile("^[a-zA-Z_][a-zA-Z0-9_]*(=.*)?$")
var standard = regexp.MustCompile("^(gnu|c)(89|90|99|11|17|18|2x|23)$")

func normalize(root, dir, file string) string {
	if !clean(file) || file == "" {
		return ""
	}
	if !path.IsAbs(file) {
		file = path.Join(dir, file)
	}
	file = path.Clean(file)
	if path.IsAbs(file) && root != "" && path.IsAbs(root) {
		root = path.Clean(root)
		if file == root {
			return "."
		}
		file = strings.TrimPrefix(file, root+"/")
	}
	if file != "." && !Path(file) {
		return ""
	}
	return file
}

func Commands(ctx context.Context, data []byte, rev, db string, known map[string]int) ([]Unit, []string) {
	var list []Command
	if len(data) > 2<<20 || !utf8.Valid(data) || json.Unmarshal(data, &list) != nil || len(list) == 0 || len(list) > 2048 {
		return nil, []string{"Invalid or oversized compilation database"}
	}
	var units []Unit
	var limits []string
	for i, c := range list {
		if ctx.Err() != nil {
			return nil, []string{"Build inspection cancelled"}
		}
		issue := func(s string) {
			if len(limits) < 20 {
				limits = append(limits, fmt.Sprintf("Entry %d · %s", i+1, s))
			}
		}
		if len(c.Command) > 32768 || !clean(c.File) || !clean(c.Directory) || !clean(c.Root) || !clean(c.CompilerID) || !clean(c.Board) || !clean(c.Variant) || !clean(c.Output) {
			issue("Invalid command metadata")
			continue
		}
		args := c.Arguments
		if args == nil {
			var err error
			if args, err = words(c.Command); err != nil {
				issue(err.Error())
				continue
			}
		}
		if len(args) < 2 || len(args) > 512 || slices.ContainsFunc(args, func(s string) bool { return !clean(s) }) {
			issue("Missing or oversized arguments")
			continue
		}
		// Absolute build paths are mapped only through an explicit root or a
		// unique tracked source suffix. No host paths are opened.
		root := c.Root
		abs := c.File
		if !path.IsAbs(abs) {
			abs = path.Join(c.Directory, abs)
		}
		if root == "" && path.IsAbs(abs) {
			for rest := strings.TrimPrefix(abs, "/"); rest != ""; {
				if _, ok := known[rest]; ok {
					if root != "" {
						root = ""
						break
					}
					root = strings.TrimSuffix(abs, rest)
				}
				_, rest, _ = strings.Cut(rest, "/")
			}
		}
		dir := normalize(root, ".", first(c.Directory, "."))
		file := normalize(root, c.Directory, c.File)
		if _, ok := known[file]; !ok || dir == "" || !strings.HasSuffix(file, ".c") {
			issue("Translation unit or directory unavailable in this revision")
			continue
		}
		u := Unit{Revision: rev, Database: db, File: file, Directory: dir, Compiler: path.Base(args[0]), CompilerID: c.CompilerID, Board: c.Board, Variant: c.Variant}
		u.Config = Identity([]any{c, args, db})
		input := false
		limit := func(msg string) {
			if len(u.Limits) < 12 && !slices.Contains(u.Limits, msg) {
				u.Limits = append(u.Limits, msg)
			}
		}
		if !strings.Contains(u.Compiler, "clang") && u.Compiler != "cc" && !strings.HasSuffix(u.Compiler, "gcc") {
			limit("Unsupported compiler driver")
		}
		for j := 1; j < len(args); j++ {
			a := args[j]
			if strings.HasPrefix(a, "@") {
				limit("Response files are not expanded")
				continue
			}
			if !strings.HasPrefix(a, "-") && normalize(root, c.Directory, a) == file {
				input = true
				continue
			}
			if a == "-c" || a == "-g" || a == "-Wall" || a == "-Wextra" || a == "-Werror" || a == "-MD" || a == "-MMD" || a == "-MP" || a == "-nostdinc" {
				continue
			}
			if slices.Contains([]string{"-ffreestanding", "-fno-builtin", "-fsigned-char", "-funsigned-char", "-fshort-enums", "-fshort-wchar", "-fwrapv", "-mthumb", "-fpack-struct"}, a) {
				u.Options = append(u.Options, a)
				continue
			}
			if slices.Contains([]string{"-O0", "-O1", "-O2", "-O3", "-Os", "-Oz", "-Og"}, a) {
				u.Optimization = a
				continue
			}
			k, v, eq := strings.Cut(a, "=")
			if !eq || strings.HasPrefix(a, "-D") {
				k = a
				for _, prefix := range []string{"-isystem", "-iquote", "-I", "-D", "-U", "-o", "-MF", "-MT", "-MQ"} {
					if strings.HasPrefix(a, prefix) && len(a) > len(prefix) {
						k, v, eq = prefix, a[len(prefix):], true
						break
					}
				}
			}
			if !slices.Contains([]string{"-o", "-MF", "-MT", "-MQ", "-x", "-std", "--target", "-target", "-mcpu", "-mabi", "-I", "-isystem", "-iquote", "-include", "-D", "-U"}, k) {
				limit("Unsupported option or input " + clip(k, 48))
				continue
			}
			if !eq {
				j++
				if j >= len(args) {
					limit("Missing argument for " + k)
					break
				}
				v = args[j]
			}
			switch k {
			case "-o", "-MF", "-MT", "-MQ":
			case "-x":
				if v != "c" {
					limit("Unsupported language mode")
				}
			case "-D", "-U":
				if !macro.MatchString(v) || k == "-U" && strings.Contains(v, "=") {
					limit("Unsupported macro")
					continue
				}
				u.Defines = append(u.Defines, k+v)
				if name, value, ok := strings.Cut(v, "="); k == "-D" && ok && name == "BOARD" && u.Board == "" {
					u.Board = strings.Trim(value, "\"")
				}
			case "-I", "-iquote", "-isystem", "-include":
				p := normalize(root, c.Directory, v)
				if p == "" {
					limit("Include outside the captured tree")
					continue
				}
				switch k {
				case "-I":
					u.Includes = append(u.Includes, p)
				case "-iquote":
					u.Quote = append(u.Quote, p)
				case "-isystem":
					u.System = append(u.System, p)
				default:
					u.Forced = append(u.Forced, p)
				}
			default:
				if !atom.MatchString(v) {
					limit("Invalid value for " + k)
					continue
				}
				switch k {
				case "-std":
					if !standard.MatchString(v) {
						limit("Unsupported C standard")
					}
					u.Standard = v
				case "-mcpu":
					u.CPU = v
				case "-mabi":
					u.ABI = v
				default:
					u.Target = v
				}
			}
		}
		if !input {
			limit("Source argument differs from the translation unit")
		}
		units = append(units, u)
	}
	return units, limits
}
func first(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
func clip(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

func (u Unit) Resolve(from, name string, angle bool, sizes map[string]int) string {
	if path.IsAbs(name) || !clean(name) {
		return ""
	}
	roots := []string{}
	if !angle {
		roots = append(roots, path.Dir(from))
		roots = append(roots, u.Quote...)
	}
	roots = append(roots, u.Includes...)
	roots = append(roots, u.System...)
	for _, root := range roots {
		p := path.Join(root, name)
		if _, ok := sizes[p]; ok && Path(p) {
			return p
		}
	}
	return ""
}
