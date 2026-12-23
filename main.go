package main

import (
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

var errHelp = errors.New("help requested")
var errVersion = errors.New("version requested")

const cliHelp = `review-lens: review a code change in one standalone HTML page

Usage: review-lens [revision|range|PR|patch ...] [options]
       review-lens --staged | --worktree
       review-lens prs [repository] [options]
       review-lens mcp
       review-lens extension-server [--jev|--ai]
       review-lens wait --browser [--timeout SECONDS] [--json]
       review-lens elf [--target NAME] [--task ENTRY[:BYTES]] [--base FILE | --save-baseline | --clear-baseline] [--json] FILE
       review-lens render DATA.json -o PAGE.html
       review-lens wait|say|do|lines|state|files|notes|js|find|history|status|stop|commands
       review-lens threads|thread|reply|draft|run

Source: --repo PATH --pr REF --base REV -U/--context N -w/--ignore-whitespace
        --no-renames --no-gh --staged --worktree/--uncommitted
Filter: --include GLOB --exclude GLOB --ext EXT --module NAME --path PATH --kind KIND
        --no-tests --only-tests --no-generated (value filters can repeat)
Output: -o/--output FILE --json FILE --title TITLE --top N --embed-limit MB --open --no-open
View:   --view unified|split --group-by tree|module|kind|ext|commit|none
        --sort path|risk|size --threshold N --theme auto|light|dark
AI:     --ai --ai-model MODEL --ai-effort low|medium|high|xhigh|max --ai-thinking auto|off
        --ai-batch --ai-batch-id ID --ai-concurrency N --ai-context N --ai-max-cost USD
        --ai-skip KINDS --ai-max-file-lines N --ai-refresh --no-ai-plan --no-ai-fallback
        --jev --jev-model MODEL --estimate -y/--yes
Server: --serve --port N --serve-origin HTTPS_ORIGIN
Other:  --timings FILE --cpu-profile FILE --help --version

AI scoring sends code to the selected provider and costs money. --estimate previews cost.
Without a source, compare this branch with its default base. '-' reads a patch from stdin.
Run by an agent (CLAUDECODE, AI_AGENT or CODEX_THREAD_ID set), it serves the page with its chat,
from the agent's review-lens MCP server if it has one, and prints how to take part.
REVIEW_LENS_AGENT=0 turns that off; --no-open only writes the page.
`

func ParseArgs(argv []string) (*Args, error) {
	a := &Args{Context: 3, Top: 8, EmbedLimit: 8, AIModel: "claude-opus-5-5", AIEffort: "low", AIThinking: "auto", AIConcurrency: 6, AIContext: 8, AIMaxCost: 3, AISkip: "gen,asset", AIMaxFileLines: 2000, JevModel: "jev-1.14.0"}
	stringsAt := map[string]*string{"--pr": &a.PR, "--base": &a.Base, "--repo": &a.Repo, "--output": &a.Output, "-o": &a.Output, "--title": &a.Title, "--json": &a.JSON, "--view": &a.View, "--group-by": &a.GroupBy, "--sort": &a.Sort, "--theme": &a.Theme, "--ai-model": &a.AIModel, "--ai-effort": &a.AIEffort, "--ai-thinking": &a.AIThinking, "--ai-batch-id": &a.AIBatchID, "--ai-skip": &a.AISkip, "--jev-model": &a.JevModel, "--serve-origin": &a.ServeOrigin}
	stringsAt["--timings"], stringsAt["--cpu-profile"] = &a.Timings, &a.CPUProfile
	intsAt := map[string]*int{"--context": &a.Context, "-U": &a.Context, "--top": &a.Top, "--ai-concurrency": &a.AIConcurrency, "--ai-context": &a.AIContext, "--ai-max-file-lines": &a.AIMaxFileLines}
	floatsAt := map[string]*float64{"--embed-limit": &a.EmbedLimit, "--ai-max-cost": &a.AIMaxCost}
	listsAt := map[string]*[]string{"--include": &a.Include, "--exclude": &a.Exclude, "--ext": &a.Ext, "--module": &a.Module, "--path": &a.Path, "--kind": &a.Kind}
	boolsAt := map[string]*bool{"--staged": &a.Staged, "--worktree": &a.Worktree, "--uncommitted": &a.Worktree, "--ignore-whitespace": &a.IgnoreWhitespace, "-w": &a.IgnoreWhitespace, "--no-renames": &a.NoRenames, "--no-gh": &a.NoGH, "--no-tests": &a.NoTests, "--only-tests": &a.OnlyTests, "--no-generated": &a.NoGenerated, "--ai": &a.AI, "--ai-batch": &a.AIBatch, "--ai-refresh": &a.AIRefresh, "--no-ai-plan": &a.NoAIPlan, "--no-ai-fallback": &a.NoAIFallback, "--estimate": &a.Estimate, "--yes": &a.Yes, "-y": &a.Yes, "--jev": &a.Jev, "--serve": &a.Serve}
	for i := 0; i < len(argv); i++ {
		arg := argv[i]
		if arg == "--" {
			a.Sources = append(a.Sources, argv[i+1:]...)
			break
		}
		if arg == "-h" || arg == "--help" {
			return nil, errHelp
		}
		if arg == "--version" {
			return nil, errVersion
		}
		if arg == "-" || !strings.HasPrefix(arg, "-") {
			a.Sources = append(a.Sources, arg)
			continue
		}
		name, value, hasValue := strings.Cut(arg, "=")
		if strings.HasPrefix(name, "-U") && len(name) > 2 {
			value, hasValue, name = name[2:], true, "-U"
		}
		if p := boolsAt[name]; p != nil {
			if hasValue {
				return nil, fmt.Errorf("%s takes no value", name)
			}
			*p = true
			continue
		}
		if name == "--open" || name == "--no-open" {
			if hasValue {
				return nil, fmt.Errorf("%s takes no value", name)
			}
			b := name == "--open"
			a.Open = &b
			continue
		}
		_, strOK := stringsAt[name]
		_, intOK := intsAt[name]
		_, floatOK := floatsAt[name]
		_, listOK := listsAt[name]
		if !strOK && !intOK && !floatOK && !listOK && name != "--port" && name != "--threshold" {
			return nil, fmt.Errorf("unknown argument: %s", name)
		}
		if !hasValue {
			i++
			if i >= len(argv) {
				return nil, fmt.Errorf("%s needs a value", name)
			}
			value = argv[i]
		}
		switch {
		case strOK:
			*stringsAt[name] = value
		case listOK:
			p := listsAt[name]
			*p = append(*p, value)
		case floatOK:
			n, err := strconv.ParseFloat(value, 64)
			if err != nil {
				return nil, fmt.Errorf("%s needs a number", name)
			}
			*floatsAt[name] = n
		default:
			n, err := strconv.Atoi(value)
			if err != nil {
				return nil, fmt.Errorf("%s needs an integer", name)
			}
			if name == "--port" {
				a.Port = &n
			} else if name == "--threshold" {
				a.Threshold = &n
			} else {
				*intsAt[name] = n
			}
		}
	}
	for _, c := range []struct{ name, value, allowed string }{{"--view", a.View, "unified split"}, {"--group-by", a.GroupBy, "tree module kind ext commit none"}, {"--sort", a.Sort, "path risk size"}, {"--theme", a.Theme, "auto light dark"}, {"--ai-effort", a.AIEffort, "low medium high xhigh max"}, {"--ai-thinking", a.AIThinking, "auto off"}} {
		if c.value != "" && !strings.Contains(" "+c.allowed+" ", " "+c.value+" ") {
			return nil, fmt.Errorf("%s must be one of: %s", c.name, c.allowed)
		}
	}
	if a.Jev && (a.AI || a.AIBatchID != "") {
		return nil, errors.New("--ai and --jev both score the lines; pick one")
	}
	if a.AIBatchID != "" {
		a.AI = true
	}
	if a.Context < 0 || a.AIContext < 0 || a.EmbedLimit < 0 || a.AIMaxCost < 0 {
		return nil, errors.New("context and size/cost limits must not be negative")
	}
	if math.IsNaN(a.EmbedLimit) || math.IsInf(a.EmbedLimit, 0) || math.IsNaN(a.AIMaxCost) || math.IsInf(a.AIMaxCost, 0) {
		return nil, errors.New("size and cost limits must be finite numbers")
	}
	if a.Port != nil && (*a.Port < 0 || *a.Port > 65535) {
		return nil, errors.New("port must be between 0 and 65535")
	}
	if a.ServeOrigin != "" {
		var err error
		a.ServeOrigin, err = ServeOrigin(a.ServeOrigin)
		if err != nil {
			return nil, err
		}
	}
	return a, nil
}

func Build(argv []string) (*Built, error) {
	return BuildWithOutput(argv, os.Stderr)
}

func BuildWithOutput(argv []string, log io.Writer) (built *Built, err error) {
	a, err := ParseArgs(argv)
	if err != nil {
		return nil, err
	}
	a.Log = log
	stopProfile, err := startCPUProfile(a.CPUProfile)
	if err != nil {
		return nil, err
	}
	defer stopProfile()
	measure := newBuildMeasurement(a.Timings)
	a.measure = measure
	defer func() { err = errors.Join(err, measure.finish()) }()
	s, err := ResolveSource(a)
	measure.record("source")
	if err != nil {
		return nil, err
	}
	files, err := LoadFiles(s, a)
	measure.record("load")
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return nil, errors.New("no changed files to review after the filters")
	}
	ScoreHeuristics(files)
	measure.record("heuristics")
	ai := map[string]any{}
	if a.Jev {
		ai, err = ScoreWithJev(s, files, a)
	} else if a.AI || a.Estimate {
		ai, err = ScoreWithAI(s, files, a)
	}
	measure.record("ai")
	if err != nil {
		return nil, err
	}
	if a.Estimate {
		return nil, nil
	}
	data := BuildPageData(s, files, a, ai)
	measure.record("data")
	payload, err := encodeReport(data)
	if err != nil {
		return nil, err
	}
	page, err := renderPageJSON(data, payload)
	measure.record("render")
	if err != nil {
		return nil, err
	}
	out := a.Output
	if out == "" {
		out = DefaultOutput(s)
	}
	if err = writeArtifact(out, page); err != nil {
		return nil, err
	}
	if a.JSON != "" {
		if e := writeArtifact(a.JSON, payload.raw); e != nil {
			return nil, e
		}
	}
	out, err = filepath.Abs(expandHome(out))
	if err != nil {
		return nil, err
	}
	measure.record("write")
	return &Built{Source: s, Files: files, Args: a, Data: data, Page: out, Argv: argv}, nil
}

func expandHome(path string) string {
	if path == "~" || strings.HasPrefix(path, "~/") {
		h, _ := os.UserHomeDir()
		if path == "~" {
			return h
		}
		return filepath.Join(h, strings.TrimPrefix(path, "~/"))
	}
	return path
}

// isTerminal says whether somebody sees the output. /dev/null is a character device too, but nobody does there.
func isTerminal() bool {
	s, err := os.Stdout.Stat()
	if err != nil || s.Mode()&os.ModeCharDevice == 0 {
		return false
	}
	null, err := os.Stat(os.DevNull)
	return err != nil || !os.SameFile(s, null)
}

func runCLI(argv []string) error {
	if len(argv) > 0 && argv[0] == "elf" {
		return elfCLI(argv[1:], os.Stdout)
	}
	if len(argv) > 0 && argv[0] == "render" {
		return runRender(argv[1:])
	}
	if len(argv) > 0 && argv[0] == "mcp" {
		return RunMCP(argv[1:])
	}
	if len(argv) > 0 && argv[0] == "extension-server" {
		return RunExtensionServer(argv[1:])
	}
	if len(argv) > 0 && (argv[0] == "--session" || IsAgentCommand(argv[0])) {
		return RunAgent(argv)
	}
	picks := len(argv) > 0 && argv[0] == "prs"
	if picks {
		argv = argv[1:]
	}
	if picks || (len(argv) == 0 && !InRepo()) {
		var err error
		argv, err = PickPR(argv)
		if err != nil {
			return err
		}
		if argv == nil {
			return nil
		}
	}
	a, err := ParseArgs(argv)
	if err != nil {
		return err
	}
	if RunByAgent() && AgentServes(a) {
		return ServeForAgent(argv, a)
	}
	if a.Serve && os.Getenv(stagedEnv) == "1" && os.Getenv("REVIEW_LENS_DETACHED") != "" {
		return serveStaged(argv, a)
	}
	// Opened from a terminal, a review is served by the change's own server in the background, with its chat,
	// notes and threads, at the address its tab knows. Only a patch on stdin, which nothing else can read, opens
	// the one-off loader.
	opening := (a.Open != nil && *a.Open) || (a.Open == nil && isTerminal())
	if opening && !a.Serve && !a.Estimate {
		if !slices.Contains(a.Sources, "-") {
			if a.AI || a.Jev {
				return ServeDetached(argv, true)
			}
			return ServeStaged(argv, true)
		}
		if !a.AI && !a.Jev {
			return runProgressive(a, OpenBrowser)
		}
	}
	b, err := Build(argv)
	if err != nil {
		return err
	}
	if b == nil {
		return nil
	}
	PrintSummary(b, os.Stdout)
	if b.Args.Serve {
		return Serve(b)
	}
	if (b.Args.Open != nil && *b.Args.Open) || (b.Args.Open == nil && isTerminal()) {
		return OpenBrowser(b.Page)
	}
	return nil
}

func main() {
	if err := runCLI(os.Args[1:]); err != nil {
		var exit interface{ ExitCode() int }
		if errors.As(err, &exit) {
			if err.Error() != "" {
				fmt.Fprintln(os.Stderr, "review-lens:", err)
			}
			os.Exit(exit.ExitCode())
		}
		switch {
		case errors.Is(err, errHelp):
			fmt.Print(cliHelp)
		case errors.Is(err, errVersion):
			fmt.Printf("review-lens %s\n", Version)
		default:
			fmt.Fprintln(os.Stderr, "review-lens:", err)
			os.Exit(1)
		}
	}
}
