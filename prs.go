package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

var prURLRE = regexp.MustCompile(`^https?://(?:www\.)?github\.com/([\w.-]+)/([\w.-]+)/pull/(\d+)(?:[/?#].*)?$`)
var prRefRE = regexp.MustCompile(`^(?:(?:([\w.-]+)/)?([\w.-]+?)/?)?#(\d+)$`)
var prNumberRE = regexp.MustCompile(`^\d{1,6}$`)
var allDigitsRE = regexp.MustCompile(`^\d+$`)

func PRTarget(text string) []string {
	if prNumberRE.MatchString(text) {
		return []string{"", "", text}
	}
	for _, re := range []*regexp.Regexp{prURLRE, prRefRE} {
		if m := re.FindStringSubmatch(text); m != nil {
			return m[1:4]
		}
	}
	return nil
}

type GhUnavailable struct{ Reason string }

func (e *GhUnavailable) Error() string { return e.Reason }
func GH(cwd string, args ...string) (string, error) {
	raw, err := RunProcess(append([]string{"gh"}, args...), cwd, true, 60*time.Second)
	if err != nil {
		if err.Error() == "gh is not installed" {
			return "", &GhUnavailable{"gh isn't installed (brew install gh, then gh auth login)"}
		}
		if strings.Contains(err.Error(), "gh auth login") {
			return "", &GhUnavailable{"gh isn't signed in to GitHub (gh auth login)"}
		}
		return "", err
	}
	return decodeBytes(raw), nil
}
func ghPR(cwd, ref string, where []string) (map[string]any, error) {
	args := append([]string{"pr", "view", ref}, where...)
	args = append(args, "--json", PRFields)
	raw, err := GH(cwd, args...)
	if err != nil {
		return nil, err
	}
	var pr map[string]any
	if json.Unmarshal([]byte(raw), &pr) != nil || pr == nil {
		return nil, fmt.Errorf("gh returned invalid pull request metadata")
	}
	return pr, nil
}
func PullRequest(owner, name, number string, a *Args) (*Source, error) {
	repo, err := FindCheckout(owner, name, a.Repo)
	if err != nil {
		return nil, err
	}
	return pullRequestFromCheckout(repo, owner, name, number, a)
}

func pullRequestFromCheckout(repo *Repo, owner, name, number string, a *Args) (*Source, error) {
	if repo != nil {
		Remember(repo)
		if name != "" {
			where := repo.Root
			home, _ := os.UserHomeDir()
			if strings.HasPrefix(where, home) {
				where = "~" + strings.TrimPrefix(where, home)
			}
			slug := name
			if owner != "" {
				slug = owner + "/" + name
			}
			fmt.Fprintf(os.Stderr, "review-lens: %s#%s, read in %s\n", slug, number, where)
		}
		var slug []string
		if owner != "" {
			slug = []string{owner, name}
		}
		return PRSource(repo, number, a, slug)
	}
	if owner != "" {
		return RemotePRSource(owner, name, number)
	}
	return nil, fmt.Errorf("no clone of %s found: name its owner too, like someone/%s#%s or the PR's link, run review-lens once inside the clone, or set REVIEW_LENS_ROOTS to the folders clones are in", name, name, number)
}
func PRSource(repo *Repo, ref string, a *Args, slug []string) (*Source, error) {
	var where []string
	if len(slug) == 2 {
		where = []string{"-R", strings.Join(slug, "/")}
	}
	lookupDone := a.measure.timer("pr_lookup")
	pr, err := ghPR(repo.Root, ref, where)
	lookupDone()
	if err != nil {
		var unavailable *GhUnavailable
		if errors.As(err, &unavailable) && allDigitsRE.MatchString(ref) {
			fallback := slug
			if len(fallback) == 0 {
				fallback = repo.Github()
			}
			return GitPRSource(repo, ref, fallback, err.Error())
		}
		return nil, err
	}
	defer a.measure.timer("pr_local")()
	number := strconv.Itoa(asInt(pr["number"]))
	if len(slug) == 0 {
		if target := PRTarget(asString(pr["url"])); target != nil && target[0] != "" {
			slug = target[:2]
		} else {
			slug = repo.Github()
		}
	}
	head, baseTip := prCommits(repo, pr, number, slug, a.measure)
	s := sourceFromPR(pr, slug)
	s.Repo = repo
	base := ""
	if head != "" && baseTip != "" {
		if base, err = repo.MergeBase(baseTip, head); err != nil {
			fmt.Fprintf(os.Stderr, "review-lens: %v. Until then the patch and the files come from GitHub, and Analysis and running code don't work.\n", err)
		}
	}
	if base == "" {
		s.HeadMode = "patch"
		if err := AddPRPatches(s, ref, where, repo.Root); err != nil {
			return nil, err
		}
		return s, nil
	}
	s.Base = base
	s.Head = head
	s.HeadMode = "commit"
	s.DiffArgs = []string{base, head}
	s.Commits, err = repo.Log(base, head)
	return s, err
}

// Fetch missing refs in one round trip. A branch can advance during the fetch,
// so always resolve the exact commits reported by the PR lookup.
func prCommits(repo *Repo, pr map[string]any, number string, slug []string, measure *buildMeasurement) (string, string) {
	headOID, baseOID := asString(pr["headRefOid"]), asString(pr["baseRefOid"])
	head, base := repo.Commit(headOID), repo.Commit(baseOID)
	if head != "" && base != "" {
		return head, base
	}
	defer measure.timer("pr_fetch")()
	args := []string{"fetch", "--quiet", "--no-tags", repo.RemoteFor(slug)}
	if head == "" {
		args = append(args, "refs/pull/"+number+"/head")
	}
	if base == "" {
		args = append(args, "refs/heads/"+asString(pr["baseRefName"]))
	}
	if _, err := repo.Git(args...); err != nil && head == "" && base == "" {
		// If the base branch disappeared, the PR head may still contain both commits.
		repo.GitUnchecked(args[:len(args)-1]...)
	}
	return repo.Commit(headOID), repo.Commit(baseOID)
}

func sourceFromPR(pr map[string]any, slug []string) *Source {
	number := strconv.Itoa(asInt(pr["number"]))
	return &Source{Label: "PR #" + number, Key: "pr:" + number, Title: asString(pr["title"]), Description: asString(pr["body"]), PR: pr, Github: slug, BaseLabel: asString(pr["baseRefName"]), HeadLabel: asString(pr["headRefName"]), FileCommits: map[string][]int{}}
}
func RemotePRSource(owner, name, number string) (*Source, error) {
	slug := owner + "/" + name
	where := []string{"-R", slug}
	pr, err := ghPR("", number, where)
	if err != nil {
		return nil, err
	}
	fmt.Fprintf(os.Stderr, "review-lens: %s#%s from GitHub; no clone of %s found. The page has the files that changed; Analysis and running code need a clone. Run review-lens once in one and it's remembered.\n", slug, number, slug)
	s := sourceFromPR(pr, []string{owner, name})
	s.HeadMode = "patch"
	if err := AddPRPatches(s, number, where, ""); err != nil {
		return nil, err
	}
	return s, nil
}
func AddPRPatches(s *Source, ref string, where []string, cwd string) error {
	// Two answers of GitHub's, asked for at once: the patch of each commit, and the change as a whole.
	var raw [2]string
	var errs [2]error
	runFileJobs(2, func(i int) {
		args := append([]string{"pr", "diff", ref}, where...)
		if i == 0 {
			args = append(args, "--patch")
		}
		raw[i], errs[i] = GH(cwd, args...)
	})
	for i, err := range errs {
		if !refusedAsTooLarge(err) || len(s.Github) != 2 {
			if err != nil {
				return err
			}
			continue
		}
		if i == 0 {
			err = addListedCommits(s, cwd)
		} else {
			fmt.Fprintln(os.Stderr, "review-lens: GitHub gives no diff of a change this large, so the page is made from its list of the files.")
			raw[i], err = listedDiff(s, cwd)
		}
		if err != nil {
			return err
		}
	}
	s.Patches = append(s.Patches, Patch{Text: raw[1]})
	if s.FileCommits == nil {
		s.FileCommits = map[string][]int{}
	}
	if errs[0] != nil {
		return nil
	}
	series := &Source{}
	AddSeries(series, raw[0])
	s.Commits = series.Commits
	for _, p := range series.Patches {
		if p.Commit == nil {
			continue
		}
		for _, f := range ParseDiff(p.Text, p.Commit) {
			exists := false
			for _, k := range s.FileCommits[f.Path] {
				exists = exists || k == *p.Commit
			}
			if !exists {
				s.FileCommits[f.Path] = append(s.FileCommits[f.Path], *p.Commit)
			}
		}
	}
	return nil
}
func GitPRSource(repo *Repo, number string, slug []string, why string) (*Source, error) {
	remote := repo.RemoteFor(slug)
	baseLabel, err := repo.defaultBaseOf(remote)
	if err != nil {
		return nil, err
	}
	if strings.HasPrefix(baseLabel, remote+"/") {
		repo.GitUnchecked("fetch", "--quiet", "--no-tags", remote, strings.TrimPrefix(baseLabel, remote+"/"))
	}
	if _, err = repo.Git("fetch", "--quiet", "--no-tags", remote, "refs/pull/"+number+"/head"); err != nil {
		return nil, fmt.Errorf("%s, and git couldn't fetch PR #%s from %s: %w", why, number, remote, err)
	}
	head, err := repo.Need("FETCH_HEAD")
	if err != nil {
		return nil, err
	}
	tip, err := repo.Need(baseLabel)
	if err != nil {
		return nil, err
	}
	base, err := repo.MergeBase(tip, head)
	if err != nil {
		return nil, err
	}
	fmt.Fprintf(os.Stderr, "review-lens: %s; PR #%s read with git, against %s\n", why, number, baseLabel)
	commits, err := repo.Log(base, head)
	if err != nil {
		return nil, err
	}
	n, _ := strconv.Atoi(number)
	pr := map[string]any{"number": n, "url": nil}
	if len(slug) == 2 {
		pr["url"] = "https://github.com/" + strings.Join(slug, "/") + "/pull/" + number
	}
	title := "Pull request #" + number
	if len(commits) == 1 {
		title = commits[0].Subject
	}
	return &Source{Label: "PR #" + number, Key: "pr:" + number, Title: title, Repo: repo, Base: base, Head: head, HeadMode: "commit", DiffArgs: []string{base, head}, Commits: commits, PR: pr, Github: slug, BaseLabel: baseLabel, HeadLabel: "pull/" + number}, nil
}

func InRepo() bool { _, err := NewRepo("."); return err == nil }

const PRListFields = "number,title,author,updatedAt,url,isDraft"

type PRRow struct {
	Slug, Title, Author, Updated, URL string
	Number                            int
	Draft                             bool
}
type PRSection struct {
	Title string
	Rows  []PRRow
}

func prRows(raw, slug string) ([]PRRow, error) {
	var listed []map[string]any
	if raw == "" {
		raw = "[]"
	}
	if json.Unmarshal([]byte(raw), &listed) != nil {
		return nil, fmt.Errorf("gh returned invalid pull request list")
	}
	rows := make([]PRRow, 0, len(listed))
	for _, r := range listed {
		s := slug
		if s == "" {
			s = asString(asMap(r["repository"])["nameWithOwner"])
		}
		rows = append(rows, PRRow{Slug: s, Number: asInt(r["number"]), Title: asString(r["title"]), Author: asString(asMap(r["author"])["login"]), Updated: asString(r["updatedAt"]), URL: asString(r["url"]), Draft: asBool(r["isDraft"])})
	}
	return rows, nil
}
func PRSections(where string) ([]PRSection, error) {
	if where != "" {
		owner, name := "", where
		if i := strings.LastIndexByte(where, '/'); i >= 0 {
			owner, name = where[:i], where[i+1:]
		} else {
			repo, err := FindCheckout("", name, "")
			if err != nil {
				return nil, err
			}
			if repo == nil || len(repo.Github()) != 2 {
				return nil, fmt.Errorf("no clone of %s with a GitHub remote found; name its owner too, like someone/%s", name, name)
			}
			slug := repo.Github()
			owner, name = slug[0], slug[1]
		}
		slug := owner + "/" + name
		raw, err := GH("", "pr", "list", "-R", slug, "--state", "open", "--limit", "60", "--json", PRListFields)
		if err != nil {
			return nil, err
		}
		rows, err := prRows(raw, slug)
		return []PRSection{{"Open in " + slug, rows}}, err
	}
	sections := []PRSection{{Title: "Waiting for your review"}, {Title: "Yours"}}
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i, q := range []struct{ who, limit string }{{"--review-requested=@me", "30"}, {"--author=@me", "20"}} {
		wg.Add(1)
		go func(i int, who, limit string) {
			defer wg.Done()
			raw, err := GH("", "search", "prs", who, "--state", "open", "--sort", "updated", "--limit", limit, "--json", PRListFields+",repository")
			if err == nil {
				sections[i].Rows, err = prRows(raw, "")
			}
			errs[i] = err
		}(i, q.who, q.limit)
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return nil, err
		}
	}
	return sections, nil
}
func sourceTerminal(f *os.File) bool {
	info, err := f.Stat()
	return err == nil && (info.Mode()&os.ModeCharDevice) != 0
}
func Age(stamp string) string {
	then, err := time.Parse(time.RFC3339, stamp)
	if err != nil {
		return ""
	}
	seconds := time.Since(then).Seconds()
	for _, u := range []struct {
		name string
		n    float64
	}{{"y", 31536000}, {"mo", 2592000}, {"w", 604800}, {"d", 86400}, {"h", 3600}, {"m", 60}} {
		if seconds >= u.n {
			return strconv.Itoa(int(seconds/u.n)) + u.name
		}
	}
	return "now"
}

// PickPR returns nil after listing/cancelling, or the selected PR URL followed by build flags.
func PickPR(argv []string) ([]string, error) {
	where := ""
	rest := argv
	if len(argv) > 0 && !strings.HasPrefix(argv[0], "-") {
		where = argv[0]
		rest = argv[1:]
	}
	sections, err := PRSections(where)
	if err != nil {
		return nil, err
	}
	var rows []PRRow
	for _, s := range sections {
		rows = append(rows, s.Rows...)
	}
	if len(rows) == 0 {
		if where != "" {
			fmt.Printf("review-lens: %s has no open pull requests\n", where)
		} else {
			fmt.Println("review-lens: nothing is waiting for your review, and you have no open pull requests")
		}
		return nil, nil
	}
	slugs := map[string]bool{}
	for _, r := range rows {
		slugs[r.Slug] = true
	}
	// Where nobody can type a number, an agent's shell or a script, each one has its whole title, and the name it opens by.
	terminal := sourceTerminal(os.Stdout)
	var refs []string
	refWidth := 0
	for _, r := range rows {
		ref := "#" + strconv.Itoa(r.Number)
		if !terminal {
			ref = r.Slug + ref
		} else if len(slugs) > 1 {
			_, name, ok := strings.Cut(r.Slug, "/")
			if !ok {
				name = r.Slug
			}
			ref = name + ref
		}
		refs = append(refs, ref)
		if n := utf8.RuneCountInString(ref); n > refWidth {
			refWidth = n
		}
	}
	if terminal && refWidth > 16 {
		refWidth = 16
	}
	width := 100
	if n, err := strconv.Atoi(os.Getenv("COLUMNS")); err == nil && n > 0 {
		width = n
	}
	color := terminal && os.Getenv("NO_COLOR") == ""
	dim := func(s string) string {
		if color {
			return "\033[2m" + s + "\033[0m"
		}
		return s
	}
	n := 0
	for _, s := range sections {
		if len(s.Rows) > 0 {
			fmt.Printf("\n  %s\n", s.Title)
		}
		for _, r := range s.Rows {
			ref := refs[n]
			n++
			meta := r.Author + " · " + Age(r.Updated)
			rw := refWidth
			if len(ref) > rw {
				rw = len(ref)
			}
			room := width - 12 - rw - utf8.RuneCountInString(meta)
			draft := ""
			if r.Draft {
				room -= 6
				draft = dim("draft ")
			}
			if room < 12 {
				room = 12
			}
			title := []rune(r.Title)
			if terminal && len(title) > room {
				title = append(title[:room-1], '…')
			}
			fmt.Printf("  %3d  %-*s  %s%s  %s\n", n, refWidth, ref, draft, string(title), dim(meta))
		}
	}
	if !terminal {
		fmt.Printf("\nOpen one by its name, as in: review-lens %s\n", refs[0])
		return nil, nil
	}
	if !sourceTerminal(os.Stdin) {
		return nil, nil
	}
	fmt.Printf("\nOpen which? [1-%d, Enter for 1]: ", len(rows))
	answer, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil {
		fmt.Println()
		return nil, nil
	}
	answer = strings.TrimSpace(answer)
	if stringIn(strings.ToLower(answer), []string{"q", "quit", "n", "no"}) {
		return nil, nil
	}
	if answer == "" {
		answer = "1"
	}
	selected, err := strconv.Atoi(answer)
	if err != nil || selected < 1 || selected > len(rows) {
		return nil, fmt.Errorf("%s isn't one of the numbers", answer)
	}
	return append([]string{rows[selected-1].URL}, rest...), nil
}
