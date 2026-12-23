package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

// RunProcess captures child output; errors identify the program without repeating potentially sensitive arguments.
func RunProcess(argv []string, cwd string, check bool, timeout time.Duration) ([]byte, error) {
	if len(argv) == 0 {
		return nil, fmt.Errorf("empty command")
	}
	ctx := context.Background()
	cancel := func() {}
	if timeout > 0 {
		ctx, cancel = context.WithTimeout(ctx, timeout)
	}
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir = cwd
	if argv[0] == "gh" {
		cmd.Env = ghEnv()
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if errors.Is(err, exec.ErrNotFound) || errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("%s is not installed", argv[0])
	}
	if ctx.Err() != nil {
		if check {
			return nil, fmt.Errorf("%s timed out", argv[0])
		}
		return nil, nil
	}
	if err != nil && check {
		detail := strings.TrimSpace(stderr.String())
		if detail == "" {
			detail = err.Error()
		}
		return nil, fmt.Errorf("%s failed: %s", argv[0], detail)
	}
	return out, nil
}

// With one of these set, gh colours what it prints into a pipe too, and neither JSON nor a diff reads with colours in it.
func ghEnv() []string { return append(os.Environ(), "CLICOLOR_FORCE=0", "GH_FORCE_TTY=") }

func decodeBytes(data []byte) string { return strings.ToValidUTF8(string(data), "�") }

type Repo struct {
	Root, Name, Home string
	githubOnce       sync.Once
	githubSlug       []string
}

func NewRepo(path string) (*Repo, error) {
	if path == "" {
		path = "."
	}
	raw, err := RunProcess([]string{"git", "-C", path, "rev-parse", "--path-format=absolute", "--show-toplevel", "--git-common-dir"}, "", false, 0)
	if err != nil {
		return nil, err
	}
	root, common, found := strings.Cut(strings.TrimSpace(decodeBytes(raw)), "\n")
	if !found || root == "" || common == "" {
		return nil, fmt.Errorf("%s is not inside a git repository", path)
	}
	if strings.Contains(common, "\n") {
		// Newlines in checkout paths make the combined response ambiguous.
		raw, err = RunProcess([]string{"git", "-C", path, "rev-parse", "--show-toplevel"}, "", false, 0)
		if err != nil {
			return nil, err
		}
		root = strings.TrimSpace(decodeBytes(raw))
		common, err = (&Repo{Root: root}).Out("rev-parse", "--path-format=absolute", "--git-common-dir")
		if err != nil {
			return nil, err
		}
	}
	r := &Repo{Root: root}
	home := common
	if filepath.Base(common) == ".git" {
		home = filepath.Dir(common)
	}
	r.Name = filepath.Base(home)
	r.Home = root
	if filepath.Base(common) == ".git" {
		r.Home = home
	}
	return r, nil
}
func (r *Repo) command(args []string) []string {
	// log.showSignature puts what gpg says before each commit's own text.
	return append([]string{"git", "-C", r.Root, "-c", "core.quotePath=false", "-c", "log.showSignature=false"}, args...)
}
func (r *Repo) Git(args ...string) ([]byte, error) { return RunProcess(r.command(args), "", true, 0) }
func (r *Repo) GitUnchecked(args ...string) []byte {
	b, _ := RunProcess(r.command(args), "", false, 0)
	return b
}
func (r *Repo) Out(args ...string) (string, error) {
	b, e := r.Git(args...)
	return strings.TrimSpace(decodeBytes(b)), e
}
func (r *Repo) OutUnchecked(args ...string) string {
	return strings.TrimSpace(decodeBytes(r.GitUnchecked(args...)))
}
func (r *Repo) OK(args ...string) bool {
	cmd := exec.Command("git", append([]string{"-C", r.Root}, args...)...)
	return cmd.Run() == nil
}
func (r *Repo) Commit(rev string) string {
	return r.OutUnchecked("rev-parse", "--verify", "--quiet", rev+"^{commit}")
}
func (r *Repo) Need(rev string) (string, error) {
	s := r.Commit(rev)
	if s == "" {
		return "", fmt.Errorf("unknown revision: %s", rev)
	}
	return s, nil
}

func (r *Repo) needPair(first, second string) (string, string, error) {
	resolved := strings.Fields(r.OutUnchecked("rev-parse", "--revs-only", "--end-of-options", first+"^{commit}", second+"^{commit}"))
	if len(resolved) == 2 && isObjectID(resolved[0]) && isObjectID(resolved[1]) {
		return resolved[0], resolved[1], nil
	}
	// Retain the single-revision validation and error order for invalid input.
	a, err := r.Need(first)
	if err != nil {
		return "", "", err
	}
	b, err := r.Need(second)
	return a, b, err
}

func isObjectID(value string) bool {
	if len(value) != 40 && len(value) != 64 {
		return false
	}
	for _, char := range value {
		if (char < '0' || char > '9') && (char < 'a' || char > 'f') {
			return false
		}
	}
	return true
}

func (r *Repo) MergeBase(a, b string) (string, error) {
	s := r.OutUnchecked("merge-base", a, b)
	if s == "" {
		if r.OutUnchecked("rev-parse", "--is-shallow-repository") == "true" {
			return "", fmt.Errorf("this clone is shallow, without the commit that %s and %s share; git fetch --unshallow gets it", shortSHA(a), shortSHA(b))
		}
		return "", fmt.Errorf("%s and %s have no common ancestor", shortSHA(a), shortSHA(b))
	}
	return s, nil
}
func shortSHA(s string) string {
	if len(s) > 10 {
		return s[:10]
	}
	return s
}

// A range can be given as full commit ids. Those are shown short, and a branch's name stays whole.
func shortRef(ref string) string {
	if isObjectID(ref) {
		return shortSHA(ref)
	}
	return ref
}
func (r *Repo) IsBranch(ref string) bool {
	return r.OK("show-ref", "--verify", "--quiet", "refs/heads/"+ref) || r.OK("show-ref", "--verify", "--quiet", "refs/remotes/"+ref)
}
func (r *Repo) CurrentBranch() string {
	return r.OutUnchecked("symbolic-ref", "--quiet", "--short", "HEAD")
}
func (r *Repo) DefaultBase() (string, error) { return r.defaultBaseOf("origin") }
func (r *Repo) defaultBaseOf(remote string) (string, error) {
	// The remote's HEAD goes on naming a default branch that was renamed or deleted, until somebody sets it again.
	if ref := r.OutUnchecked("symbolic-ref", "--quiet", "--short", "refs/remotes/"+remote+"/HEAD"); ref != "" && r.Commit(ref) != "" {
		return ref, nil
	}
	for _, ref := range []string{remote + "/main", remote + "/master", "main", "master", remote + "/develop", "develop"} {
		if r.Commit(ref) != "" {
			return ref, nil
		}
	}
	return "", fmt.Errorf("can't tell which branch to compare with; pass --base")
}

// GitHub's host can have a suffix, as the SSH alias GitHub suggests for a clone with a key of its own
// (github.com-app:acme/app), and a port, as SSH over HTTPS has.
var githubURLRE = regexp.MustCompile(`github\.com(?:-[\w.-]+)?(?::\d+)?[:/]+([^/\s]+)/([^/\s]+?)(?:\.git)?/?$`)

func githubSlug(url string) []string {
	m := githubURLRE.FindStringSubmatch(url)
	if m == nil {
		return nil
	}
	return []string{m[1], m[2]}
}
func (r *Repo) Github() []string {
	r.githubOnce.Do(func() {
		remotes := strings.Split(r.OutUnchecked("remote", "-v"), "\n")
		for _, remote := range []string{"origin", "upstream"} {
			for _, line := range remotes {
				name, rest, _ := strings.Cut(line, "\t")
				// A partial clone's filter comes after it: "… (fetch) [blob:none]".
				url, _, found := strings.Cut(rest, " (fetch)")
				if found && name == remote {
					if slug := githubSlug(url); slug != nil {
						r.githubSlug = slug
						return
					}
					break
				}
			}
		}
	})
	return r.githubSlug
}
func (r *Repo) RemoteFor(slug []string) string {
	for _, line := range strings.Split(r.OutUnchecked("remote", "-v"), "\n") {
		p := strings.Fields(line)
		if len(p) < 2 {
			continue
		}
		s := githubSlug(p[1])
		if len(slug) == 2 && len(s) == 2 && strings.EqualFold(s[0], slug[0]) && strings.EqualFold(s[1], slug[1]) {
			return p[0]
		}
	}
	return "origin"
}
func (r *Repo) Log(base, head string) ([]Commit, error) {
	args := []string{"log", "--format=%H%x1f%an%x1f%aI%x1f%s%x1f%b%x1e"}
	if base == EmptyTree {
		args = append(args, "-1", head)
	} else {
		args = append(args, "--reverse", base+".."+head)
	}
	raw, err := r.Out(args...)
	if err != nil {
		return nil, err
	}
	var commits []Commit
	for _, record := range strings.Split(raw, "\x1e") {
		record = strings.Trim(record, "\n")
		if record == "" {
			continue
		}
		p := strings.SplitN(record, "\x1f", 5)
		for len(p) < 5 {
			p = append(p, "")
		}
		commits = append(commits, Commit{SHA: p[0], Author: p[1], Date: p[2], Subject: p[3], Body: strings.TrimSpace(p[4])})
	}
	return commits, nil
}
