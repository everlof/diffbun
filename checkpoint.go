package main

import (
	"errors"
	"io"
	"net/http"
)

// Each review already has a stable home. Keep the revision separate from the browser's
// notes and viewed flags so an old tab syncing its state cannot move the comparison point.
func (s *LensServer) checkpointSource() (*Source, *Args, string) {
	j := s.Hub.Jev
	if j == nil || j.Source == nil || j.Source.Repo == nil || j.Source.HeadMode != "commit" || !isObjectID(j.Source.Head) {
		return nil, nil, ""
	}
	a := j.Args
	// Reviewing just the tests shouldn't set the baseline for an unfiltered review.
	scope, _ := compactJSON([]any{j.Source.Repo.Root, a.Include, a.Exclude, a.Ext, a.Module, a.Path, a.Kind,
		a.NoTests, a.OnlyTests, a.NoGenerated, a.IgnoreWhitespace, a.NoRenames})
	return j.Source, a, "checkpoint-" + shortHash(string(scope)) + ".json"
}

func (s *LensServer) checkpoint(w http.ResponseWriter, r *http.Request) {
	src, _, name := s.checkpointSource()
	if src == nil {
		serverError(w, 409, errors.New("review points require a Git revision in a local clone"))
		return
	}
	var head string
	if r.Method == http.MethodPost {
		body, err := readBody(w, r)
		if err != nil {
			serverError(w, 400, err)
			return
		}
		if asString(body["head"]) != src.Head || asString(body["build"]) != s.Hub.Build {
			serverError(w, 409, errors.New("this review has changed, reload before saving"))
			return
		}
		head = src.Head
		if err := saveReviewFile(s.Hub.Review, name, head); err != nil {
			serverError(w, 500, errors.New("could not save the reviewed revision"))
			return
		}
	} else {
		loadReviewFile(s.Hub.Review, name, &head)
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 200, map[string]any{"head": head})
}

func (s *LensServer) sinceReview(w http.ResponseWriter) {
	src, args, name := s.checkpointSource()
	var base string
	if src == nil || !loadReviewFile(s.Hub.Review, name, &base) || !isObjectID(base) {
		serverError(w, 409, errors.New("no reviewed revision has been saved for this change"))
		return
	}
	if src.Repo.Commit(base) != base {
		serverError(w, 409, errors.New("the reviewed revision is no longer available in this clone"))
		return
	}
	page, err := s.comparisonPage(src, args, base)
	if err != nil {
		serverError(w, 500, errors.New("could not compare these Git revisions"))
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if page == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(page)
}

// Compare the two trees directly, even across a rebase. Filtering today's PR hunks
// would miss edits reverted to the original base and files since removed from the PR.
func (s *LensServer) comparisonPage(src *Source, args *Args, base string) ([]byte, error) {
	commits, err := src.Repo.Log(base, src.Head)
	if err != nil {
		return nil, err
	}
	title := src.Title // the window around it says that these are the changes since the last review
	if args.Title != "" {
		title = args.Title
	}
	change := &Source{
		Title: title, Key: "since:" + src.Key + ":" + base + ":" + src.Head,
		Label: base + ".." + src.Head, BaseLabel: shortSHA(base), HeadLabel: shortSHA(src.Head),
		Repo: src.Repo, Base: base, Head: src.Head, HeadMode: "commit", DiffArgs: []string{base, src.Head},
		Commits: commits, Github: src.Github,
	}
	// Reuse the normal diff renderer, without writing a report or invoking an AI provider.
	a := *args
	a.measure, a.Log, a.Title = nil, io.Discard, ""
	a.AI, a.Jev, a.Serve = false, false, false
	files, err := LoadFiles(change, &a)
	if err != nil || len(files) == 0 {
		return nil, err
	}
	ScoreHeuristics(files)
	data := BuildPageData(change, files, &a, nil)
	meta := asMap(data["meta"])
	meta["comparison"] = true
	// An unrelated follow-up push can still have outstanding findings
	// from the original review that belong in the comparison.
	local := s.Hub.ShareURL == ""
	symbols := local && hasSymbols(change, files)
	analysis := hasAnalysis(&JevChat{Source: change, Files: files}, local) || local && hasAnalysis(s.Hub.Jev, true)
	firmware := local && hasFirmware(change, files)
	if analysis || symbols || firmware {
		previous := s.comparison.Load()
		if previous == nil || previous.source.Base != base {
			s.comparison.Store(&reviewComparison{source: change, files: files})
		}
		host := map[string]any{"token": s.Hub.PageToken, "build": s.Hub.Build, "since": base}
		if firmware {
			meta["comparisonFirmware"] = host
		}
		if analysis {
			meta["comparisonAnalysis"] = host
		}
		if symbols {
			host["symbols"] = symbolInspectors()
			meta["comparisonSymbols"] = host
		}
	}
	return RenderPage(data)
}
