package main

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Persist the target and typed inputs with the experiment. A rerun prepares
// a fresh program from the requested commit, never a saved copy of the code.
type integerProbe struct {
	Path   string  `json:"path"`
	Name   string  `json:"name"`
	Inputs []int64 `json:"inputs"`
}

func probeAvailable(src *Source) bool {
	if src == nil || src.HeadMode != "commit" || !isObjectID(src.Base) || !isObjectID(src.Head) || !sandboxAvailable() {
		return false
	}
	_, err := os.Stat("/usr/bin/swift")
	return err == nil
}

func (s *LensServer) runFinding(w http.ResponseWriter, r *http.Request, f locatedFinding) {
	body, err := readBody(w, r)
	if err != nil || f.Probe == "" || f.Path != asString(body["path"]) || f.Line != asInt(body["line"]) || f.Probe != asString(body["name"]) {
		serverError(w, 409, errors.New("reopen the finding to run this comparison"))
		return
	}
	inputs := make([]int64, 0, len(f.Cases)+1)
	for _, c := range f.Cases {
		inputs = append(inputs, c.Input)
	}
	if value := asString(body["input"]); value != "" {
		n, err := strconv.ParseInt(value, 10, 64)
		if err != nil || n < -9007199254740991 || n > 9007199254740991 {
			serverError(w, 400, errors.New("enter an integer within the supported range"))
			return
		}
		if !slices.Contains(inputs, n) {
			inputs = append(inputs, n)
		}
	}
	ts := s.Hub.Threads
	ts.mu.Lock()
	t, err := ts.openLocked(Anchor{Path: f.Path, Side: "new", Line: f.Line})
	ts.mu.Unlock()
	if err != nil {
		serverError(w, 409, err)
		return
	}
	probe := &integerProbe{f.Path, f.Probe, inputs}
	spec := RunSpec{New: true, Name: f.Probe, Method: "harness", Command: "swift main.swift", Timeout: 30 * time.Second, Probe: probe}
	entry, _, _, err := ts.Run(t.ID, spec)
	if err != nil {
		serverError(w, 409, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"thread": t.ID, "entry": entry.ID})
}

func (r *Runner) executeProbe(ctx context.Context, run *Run, spec RunSpec, progress func(string, string)) *Run {
	start := time.Now()
	fail := func(message string) *Run {
		run.State, run.Error = "error", message
		if ctx.Err() != nil {
			run.State, run.Error = "cancelled", ""
		}
		return run
	}
	p := spec.Probe
	lang, _ := LangOf(p.Path)
	prepare := analyzers.Adapters[lang].Probe
	if !probeAvailable(r.source) || spec.Network || prepare == nil || len(p.Inputs) == 0 || len(p.Inputs) > 7 || !isObjectID(run.Commit) {
		return fail("This comparison needs a supported function and the local macOS sandbox.")
	}
	data, ok := analysisGit(r.source.Repo, ctx.Done(), 64<<10, "cat-file", "blob", run.Commit+":"+p.Path)
	if !ok {
		return fail("The original source file is unavailable at this revision.")
	}
	program, ok := prepare(data, p.Inputs)
	if !ok || program.Name != p.Name {
		return fail("The function changed shape and can no longer run in isolation.")
	}
	work, err := os.MkdirTemp("", "review-lens-probe-")
	if err != nil {
		return fail("Could not create an isolated directory.")
	}
	defer os.RemoveAll(work)
	if err := os.WriteFile(filepath.Join(work, program.Filename), []byte(program.Contents), 0600); err != nil {
		return fail("Could not prepare the comparison.")
	}
	run = runCommand(ctx, spec, run, start, work, work, program.Argv, progress)
	if run.State != "passed" {
		return run
	}
	values := strings.Fields(run.Stdout)
	if len(values) != len(p.Inputs) {
		return fail("The program did not return one result per input.")
	}
	var cases []Case
	for i, v := range values {
		if _, err := strconv.ParseInt(v, 10, 64); err != nil && v != "true" && v != "false" {
			return fail("Unexpected return value.")
		}
		cases = append(cases, Case{Name: p.Name, Input: strconv.FormatInt(p.Inputs[i], 10), InputType: "json", Output: v, OutputType: "json"})
	}
	run.Cases = cases
	return run
}
