package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"review-lens/internal/analysis"
)

// Adapters request a compiler by ID. Only the host chooses executables,
// isolation requirements and what input can be handed to the compiler.
var typeCompilers = map[string]struct {
	available func(*Source) bool
	compile   func(context.Context, map[string][]byte) ([]byte, bool)
	format    func(context.Context, []analysis.TypedSymbol)
}{
	"swiftc": {swiftCheckerAvailable, compileTree, formatSwiftTypes},
}

func checkerAvailable(src *Source, r *analysis.Resolver) bool {
	if r.Compiler == "" {
		return true
	}
	c, ok := typeCompilers[r.Compiler]
	return ok && c.available(src)
}

func swiftCheckerAvailable(src *Source) bool {
	if src.HeadMode != "commit" || !isObjectID(src.Head) || !sandboxAvailable() {
		return false
	}
	_, err := os.Stat("/usr/bin/swiftc")
	return err == nil
}

// Compile only to the type-checked syntax tree. The driver receives fixed
// flags and synthetic filenames in a fresh directory, never a build manifest,
// dependency command, plugin path or a command supplied by the page.
func compileTree(ctx context.Context, inputs map[string][]byte) ([]byte, bool) {
	if !sandboxAvailable() || len(inputs) == 0 || ctx.Err() != nil {
		return nil, false
	}
	work, err := os.MkdirTemp("", "review-lens-types-")
	if err != nil {
		return nil, false
	}
	defer os.RemoveAll(work)
	var names []string
	for name, data := range inputs {
		if filepath.Base(name) != name || !strings.HasPrefix(name, "f") || !strings.HasSuffix(name, ".swift") {
			return nil, false
		}
		if err := os.WriteFile(filepath.Join(work, name), data, 0600); err != nil {
			return nil, false
		}
		names = append(names, name)
	}
	slices.Sort(names)
	args := []string{"/usr/bin/swiftc", "-dump-ast", "-j", "1", "-suppress-warnings", "-Xfrontend", "-dump-ast-format", "-Xfrontend", "json", "-module-name", "ReviewLens"}
	cmdline := sandboxCommand(append(args, names...), work, work, false)
	return runTypeTool(ctx, work, cmdline, "")
}

func runTypeTool(ctx context.Context, work string, cmdline []string, input string) ([]byte, bool) {
	if len(cmdline) == 0 {
		return nil, false
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(ctx, cmdline[0], cmdline[1:]...)
	cmd.Dir = work
	cmd.Stdin = strings.NewReader(input)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + work, "TMPDIR=" + work, "LC_ALL=C"}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = time.Second
	// Swift driver versions use different streams for the JSON trees. A
	// diagnostic mixed into either stream invalidates the entire result.
	result := &treeOutput{cancel: cancel}
	cmd.Stdout, cmd.Stderr = result, result
	if cmd.Run() != nil || ctx.Err() != nil {
		return nil, false
	}
	return result.buf.Bytes(), true
}

// Turn compiler-generated type strings into display text in one invocation.
// Never pass source text as arguments or display unrecognized manglings.
func formatSwiftTypes(ctx context.Context, symbols []analysis.TypedSymbol) {
	var names []string
	original := make([]string, len(symbols))
	seen := map[string]bool{}
	for i := range symbols {
		name := symbols[i].Type
		original[i] = name
		symbols[i].Type = ""
		if !strings.HasPrefix(name, "$s") || len(name) > 1024 || strings.ContainsAny(name, "\n\r\x00") {
			continue
		}
		if !seen[name] && len(names) < 2048 {
			seen[name] = true
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return
	}
	work, err := os.MkdirTemp("", "review-lens-display-")
	if err != nil {
		return
	}
	defer os.RemoveAll(work)
	argv := sandboxCommand([]string{"/usr/bin/xcrun", "swift-demangle", "--compact"}, work, work, false)
	out, ok := runTypeTool(ctx, work, argv, strings.Join(names, "\n")+"\n")
	lines := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
	if !ok || len(lines) != len(names) {
		return
	}
	display := map[string]string{}
	trim := strings.NewReplacer("ReviewLens.", "", "Swift.", "")
	for i, line := range lines {
		if len(line) <= 512 && !strings.Contains(line, "$s") {
			display[names[i]] = trim.Replace(line)
		}
	}
	for i := range symbols {
		symbols[i].Type = display[original[i]]
	}
}

type treeOutput struct {
	buf    bytes.Buffer
	cancel context.CancelFunc
}

func (o *treeOutput) Write(p []byte) (int, error) {
	if o.buf.Len()+len(p) > 6<<20 {
		o.cancel()
		return len(p), nil
	}
	return o.buf.Write(p)
}
