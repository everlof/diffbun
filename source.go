package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

func sourceInputs(a *Args) (patches, revisions, target []string) {
	for _, s := range a.Sources {
		info, err := os.Stat(s)
		if s == "-" || (err == nil && !info.IsDir()) {
			patches = append(patches, s)
		} else {
			revisions = append(revisions, s)
		}
	}
	if a.PR != "" {
		target = PRTarget(a.PR)
		if target == nil {
			target = []string{"", "", a.PR}
		}
	} else if len(revisions) == 1 {
		target = PRTarget(revisions[0])
	}
	return patches, revisions, target
}

func ResolveSource(a *Args) (*Source, error) {
	patches, revisions, target := sourceInputs(a)
	if len(patches) > 0 && (len(revisions) > 0 || target != nil || a.Staged || a.Worktree) {
		return nil, fmt.Errorf("pass either patch files or a git revision, not both")
	}
	if len(patches) > 0 {
		return PatchSource(patches, a)
	}
	if target != nil {
		return PullRequest(target[0], target[1], target[2], a)
	}
	repo, err := NewRepo(a.Repo)
	if err != nil {
		return nil, err
	}
	remembered := make(chan struct{})
	go func() {
		Remember(repo)
		close(remembered)
	}()
	defer func() { <-remembered }()
	if a.Staged || a.Worktree {
		return LocalSource(repo, a)
	}
	if len(revisions) > 1 {
		return nil, fmt.Errorf("pass one revision or range, like main...feature")
	}
	spec := ""
	if len(revisions) > 0 {
		spec = revisions[0]
	}
	return RangeSource(repo, spec, a)
}

func RangeSource(repo *Repo, spec string, a *Args) (*Source, error) {
	var base, head, baseLabel, headLabel string
	var err error
	if strings.Contains(spec, "...") {
		p := strings.SplitN(spec, "...", 2)
		baseLabel, headLabel = orHEAD(p[0]), orHEAD(p[1])
		var tip string
		head, tip, err = repo.needPair(headLabel, baseLabel)
		if err != nil {
			return nil, err
		}
		base, err = repo.MergeBase(tip, head)
	} else if strings.Contains(spec, "..") {
		p := strings.SplitN(spec, "..", 2)
		baseLabel, headLabel = orHEAD(p[0]), orHEAD(p[1])
		base, head, err = repo.needPair(baseLabel, headLabel)
	} else {
		ref := orHEAD(spec)
		head, err = repo.Need(ref)
		if err != nil {
			return nil, err
		}
		if spec != "" && ref != "HEAD" && a.Base == "" && !repo.IsBranch(ref) {
			raw, e := repo.Out("rev-list", "--parents", "-n", "1", head)
			if e != nil {
				return nil, e
			}
			parents := strings.Fields(raw)
			base = EmptyTree
			baseLabel = "(empty)"
			if len(parents) > 1 {
				base = parents[1]
				baseLabel = ref + "^"
			}
		} else {
			baseLabel = a.Base
			if baseLabel == "" {
				baseLabel, err = repo.DefaultBase()
				if err != nil {
					return nil, err
				}
			}
			tip, e := repo.Need(baseLabel)
			if e != nil {
				return nil, e
			}
			base, err = repo.MergeBase(tip, head)
		}
		headLabel = ref
		if spec == "" {
			headLabel = orHEAD(repo.CurrentBranch())
		}
	}
	if err != nil {
		return nil, err
	}
	if base == head {
		return nil, fmt.Errorf("%s has no changes against %s", headLabel, baseLabel)
	}
	commits, err := repo.Log(base, head)
	if err != nil {
		return nil, err
	}
	sep := "..."
	if !strings.Contains(spec, "...") && strings.Contains(spec, "..") {
		sep = ".."
	}
	label := baseLabel + sep + headLabel
	if len(commits) == 1 && !repo.IsBranch(headLabel) {
		label = shortSHA(head)
	}
	title, description := headLabel, ""
	if len(commits) == 1 {
		title, description = commits[0].Subject, commits[0].Body
	}
	s := &Source{Label: label, Key: "range:" + label, Title: title, Description: description, Repo: repo, Base: base, Head: head, HeadMode: "commit", DiffArgs: []string{base, head}, Commits: commits, Github: repo.Github(), BaseLabel: baseLabel, HeadLabel: headLabel}
	if !a.NoGH && len(s.Github) > 0 && repo.IsBranch(headLabel) {
		branch := headLabel
		if !repo.OK("show-ref", "--verify", "--quiet", "refs/heads/"+headLabel) {
			if i := strings.IndexByte(branch, '/'); i >= 0 {
				branch = branch[i+1:]
			}
		}
		AttachPR(s, branch)
	}
	return s, nil
}
func orHEAD(s string) string {
	if s == "" {
		return "HEAD"
	}
	return s
}
func LocalSource(repo *Repo, a *Args) (*Source, error) {
	base := repo.Commit("HEAD")
	if base == "" {
		base = EmptyTree
	}
	branch := orHEAD(repo.CurrentBranch())
	s := &Source{Repo: repo, Base: base, Github: repo.Github(), BaseLabel: "HEAD"}
	if a.Staged {
		s.Label = "staged"
		s.Key = "staged"
		s.Title = "Staged changes on " + branch
		s.HeadMode = "index"
		s.DiffArgs = []string{"--cached", base}
		s.HeadLabel = "index"
		return s, nil
	}
	raw, err := repo.Git("ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return nil, err
	}
	for _, p := range strings.Split(decodeBytes(raw), "\x00") {
		if p != "" && len(s.Untracked) < 300 {
			s.Untracked = append(s.Untracked, p)
		}
	}
	s.Label = "uncommitted"
	s.Key = "worktree"
	s.Title = "Uncommitted changes on " + branch
	s.HeadMode = "worktree"
	s.DiffArgs = []string{base}
	s.HeadLabel = "working tree"
	return s, nil
}

var seriesRE = regexp.MustCompile(`(?m)^From ([0-9a-f]{40}) Mon Sep 17 00:00:00 2001$`)
var patchSubjectRE = regexp.MustCompile(`^\[PATCH[^\]]*\]\s*`)

func PatchSource(paths []string, a *Args) (*Source, error) {
	var names []string
	for _, p := range paths {
		if p == "-" {
			names = append(names, "stdin")
		} else {
			names = append(names, filepath.Base(p))
		}
	}
	label := strings.Join(names, ", ")
	s := &Source{Label: label, Key: "patch:" + label, Title: label, HeadMode: "patch"}
	s.Repo, _ = NewRepo(a.Repo)
	if s.Repo != nil {
		s.Github = s.Repo.Github()
	}
	for _, p := range paths {
		var raw []byte
		var err error
		if p == "-" {
			raw, err = io.ReadAll(os.Stdin)
		} else {
			raw, err = os.ReadFile(p)
		}
		if err != nil {
			return nil, err
		}
		AddSeries(s, decodeBytes(raw))
	}
	if len(s.Commits) == 1 {
		s.Title, s.Description = s.Commits[0].Subject, s.Commits[0].Body
	}
	return s, nil
}
func AddSeries(s *Source, text string) {
	starts := seriesRE.FindAllStringSubmatchIndex(text, -1)
	if len(starts) == 0 {
		s.Patches = append(s.Patches, Patch{Text: text})
		return
	}
	for i, m := range starts {
		end := len(text)
		if i+1 < len(starts) {
			end = starts[i+1][0]
		}
		chunk := text[m[0]:end]
		headers, rest, _ := strings.Cut(chunk, "\n\n")
		fields := map[string]string{}
		last := ""
		for _, line := range strings.Split(headers, "\n")[1:] {
			if len(line) > 0 && (line[0] == ' ' || line[0] == '\t') && last != "" {
				fields[last] += " " + strings.TrimSpace(line)
			} else if key, value, ok := strings.Cut(line, ":"); ok {
				last = key
				fields[key] = strings.TrimSpace(value)
			}
		}
		body := ""
		if b, _, ok := strings.Cut(rest, "\n---\n"); ok {
			body = strings.TrimSpace(b)
		}
		s.Commits = append(s.Commits, Commit{SHA: text[m[2]:m[3]], Subject: patchSubjectRE.ReplaceAllString(fields["Subject"], ""), Body: body, Author: fields["From"], Date: fields["Date"]})
		s.Patches = append(s.Patches, Patch{Text: rest, Commit: intPtr(len(s.Commits) - 1)})
	}
}

func sourceExpandHome(path string) string {
	if path == "~" || strings.HasPrefix(path, "~/") {
		home, _ := os.UserHomeDir()
		if path == "~" {
			return home
		}
		return filepath.Join(home, strings.TrimPrefix(path, "~/"))
	}
	return path
}
func NamesRepo(slug []string, folder, owner, name string) bool {
	if owner != "" {
		return len(slug) == 2 && strings.EqualFold(slug[0], owner) && strings.EqualFold(slug[1], name)
	}
	return strings.EqualFold(folder, name) || (len(slug) == 2 && strings.EqualFold(slug[1], name))
}
func FindCheckout(owner, name, given string) (*Repo, error) {
	if info, err := os.Stat(sourceExpandHome(given)); given != "" && err == nil && info.IsDir() {
		return NewRepo(sourceExpandHome(given))
	}
	if given != "" && name == "" {
		if i := strings.LastIndexByte(given, '/'); i >= 0 {
			owner, name = given[:i], given[i+1:]
		} else {
			name = given
		}
	}
	here, err := NewRepo(".")
	if err != nil && name == "" {
		return nil, fmt.Errorf("not inside a git repository: name the repository too, like mobile-app#515")
	}
	if name == "" || (here != nil && NamesRepo(here.Github(), here.Name, owner, name)) {
		return here, nil
	}
	known := RememberedCheckouts()
	for i := len(known) - 1; i >= 0; i-- {
		p := known[i]
		if NamesRepo(strings.SplitN(p.key, "/", 2), "", owner, name) {
			if _, e := os.Lstat(filepath.Join(p.path, ".git")); e == nil {
				if r, e := NewRepo(p.path); e == nil {
					return r, nil
				}
			}
		}
	}
	var found []string
	for _, path := range ScanCheckouts(5000) {
		if NamesRepo(RemoteSlug(path), filepath.Base(path), owner, name) {
			found = append(found, path)
		}
	}
	sort.SliceStable(found, func(i, j int) bool {
		a, _ := os.Stat(filepath.Join(found[i], ".git"))
		b, _ := os.Stat(filepath.Join(found[j], ".git"))
		ad, bd := a != nil && a.IsDir(), b != nil && b.IsDir()
		if ad != bd {
			return ad
		}
		return strings.EqualFold(filepath.Base(found[i]), name) && !strings.EqualFold(filepath.Base(found[j]), name)
	})
	if len(found) > 0 {
		return NewRepo(found[0])
	}
	return nil, nil
}

var scanSkip = map[string]bool{"Applications": true, "Desktop": true, "Documents": true, "Downloads": true, "Library": true, "Movies": true, "Music": true, "Pictures": true, "Public": true, "Dropbox": true, "OneDrive": true, "node_modules": true}

func ScanCheckouts(limit int) []string {
	type entry struct {
		path  string
		depth int
	}
	var q []entry
	for _, r := range filepath.SplitList(os.Getenv("REVIEW_LENS_ROOTS")) {
		if r != "" {
			q = append(q, entry{sourceExpandHome(r), 0})
		}
	}
	if len(q) == 0 {
		home, _ := os.UserHomeDir()
		q = append(q, entry{home, 0})
	}
	seen := 0
	var result []string
	for len(q) > 0 && seen < limit {
		node := q[0]
		q = q[1:]
		entries, err := os.ReadDir(node.path)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if !e.IsDir() || strings.HasPrefix(e.Name(), ".") || scanSkip[e.Name()] {
				continue
			}
			seen++
			path := filepath.Join(node.path, e.Name())
			if _, err := os.Lstat(filepath.Join(path, ".git")); err == nil {
				result = append(result, path)
			} else if node.depth < 2 {
				q = append(q, entry{path, node.depth + 1})
			}
			if seen >= limit {
				break
			}
		}
	}
	return result
}
func RemoteSlug(checkout string) []string {
	git := filepath.Join(checkout, ".git")
	if info, err := os.Stat(git); err == nil && !info.IsDir() {
		raw, err := os.ReadFile(git)
		if err != nil {
			return nil
		}
		_, dir, ok := strings.Cut(string(raw), ":")
		if !ok {
			return nil
		}
		git = strings.TrimSpace(dir)
		if !filepath.IsAbs(git) {
			git = filepath.Join(checkout, git)
		}
		if common, err := os.ReadFile(filepath.Join(git, "commondir")); err == nil {
			git = filepath.Join(git, strings.TrimSpace(string(common)))
		}
	}
	config, err := os.ReadFile(filepath.Join(git, "config"))
	if err != nil {
		return nil
	}
	for _, remote := range []string{"origin", "upstream"} {
		re := regexp.MustCompile(`(?s)\[remote "` + remote + `"\][^\[]*?\burl\s*=\s*(\S+)`)
		if m := re.FindStringSubmatch(string(config)); m != nil {
			if slug := githubSlug(m[1]); slug != nil {
				return slug
			}
		}
	}
	return nil
}

type rememberedCheckout struct{ key, path string }

func RememberedCheckouts() []rememberedCheckout {
	raw, err := os.ReadFile(filepath.Join(CacheDir(), "checkouts.json"))
	if err != nil {
		return nil
	}
	d := json.NewDecoder(strings.NewReader(string(raw)))
	token, err := d.Token()
	if err != nil || token != json.Delim('{') {
		return nil
	}
	var out []rememberedCheckout
	for d.More() {
		t, err := d.Token()
		if err != nil {
			return nil
		}
		key, ok := t.(string)
		if !ok {
			return nil
		}
		var path string
		if d.Decode(&path) != nil {
			return nil
		}
		out = append(out, rememberedCheckout{key, path})
	}
	if _, err = d.Token(); err != nil {
		return nil
	}
	return out
}
func Remember(repo *Repo) {
	slug := repo.Github()
	if len(slug) != 2 {
		return
	}
	key, path := strings.ToLower(strings.Join(slug, "/")), repo.Home
	known := RememberedCheckouts()
	if len(known) > 0 && known[len(known)-1] == (rememberedCheckout{key, path}) {
		return
	}
	var lines []string
	for _, p := range known {
		if p.key != key {
			k, _ := json.Marshal(p.key)
			v, _ := json.Marshal(p.path)
			lines = append(lines, string(k)+": "+string(v))
		}
	}
	k, _ := json.Marshal(key)
	v, _ := json.Marshal(path)
	lines = append(lines, string(k)+": "+string(v))
	if os.MkdirAll(CacheDir(), 0700) != nil {
		return
	}
	f, err := os.CreateTemp(CacheDir(), ".checkouts-*.tmp")
	if err != nil {
		return
	}
	tmp := f.Name()
	_, err = f.WriteString("{\n " + strings.Join(lines, ",\n ") + "\n}\n")
	closeErr := f.Close()
	if err == nil && closeErr == nil {
		_ = os.Rename(tmp, filepath.Join(CacheDir(), "checkouts.json"))
	}
	_ = os.Remove(tmp)
}

const PRFields = "number,title,body,url,author,state,isDraft,baseRefName,headRefName,baseRefOid,headRefOid"

func AttachPR(s *Source, branch string) {
	raw, err := RunProcess([]string{"gh", "pr", "view", branch, "--json", PRFields}, s.Repo.Root, false, 12*time.Second)
	if err != nil {
		return
	}
	var pr map[string]any
	if json.Unmarshal(raw, &pr) != nil || asString(pr["headRefOid"]) != s.Head {
		return
	}
	s.PR = pr
	s.Title = asString(pr["title"])
	s.Description = asString(pr["body"])
}
