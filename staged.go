package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// A review launched from a terminal is served by the change's own server, in the background: at the change's
// address, with its chat, notes and threads, so launching it again finds them and the tab it left open. While it
// makes the page, the server shows the frame that fills in as the change is read, as the one-off loader did.

// stagedEnv marks a detached server that makes its page in stages.
const stagedEnv = "REVIEW_LENS_STAGED"

// ServeStaged serves the change from a process of its own that shows the page as it's made, and returns once it
// listens. A change an agent's MCP server already serves goes back to that server, which keeps the chat.
func ServeStaged(argv []string, open bool) error {
	return serveDetached(argv, open, true)
}

func isStagePath(p string) bool {
	return p == "/api/meta" || p == "/api/files" || p == "/api/page" || p == "/api/attribution"
}

// A PR's review address only needs its repository and number. Find those before
// fetching PR metadata so the browser can show the frame during that request.
// The deferred lookup reuses the checkout, including a search that found no clone.
func stagedPRIdentity(a *Args) (*Source, func() (*Source, error)) {
	patches, _, target := sourceInputs(a)
	if len(patches) != 0 || len(a.Sources) > 1 || a.Staged || a.Worktree || len(target) != 3 || !allDigitsRE.MatchString(target[2]) {
		return nil, nil
	}
	number, err := strconv.Atoi(target[2])
	if err != nil {
		return nil, nil
	}
	checkoutDone := a.measure.timer("pr_checkout")
	repo, err := FindCheckout(target[0], target[1], a.Repo)
	checkoutDone()
	if err != nil || repo == nil && target[0] == "" {
		return nil, nil
	}
	source := &Source{Repo: repo, Key: "pr:" + strconv.Itoa(number), Label: "PR #" + strconv.Itoa(number)}
	if target[0] != "" {
		source.Github = target[:2]
	}
	return source, func() (*Source, error) {
		return pullRequestFromCheckout(repo, target[0], target[1], target[2], a)
	}
}

// serveStaged is the detached server's side: it listens at the change's address, shows the stages, then the page.
func serveStaged(argv []string, a *Args) (err error) {
	a.Log = os.Stderr
	measure := newBuildMeasurement(a.Timings)
	if measure != nil {
		measure.live = true
	}
	a.measure = measure
	defer func() { err = errors.Join(err, measure.finish()) }()
	source, loadPR := stagedPRIdentity(a)
	if loadPR == nil {
		source, err = ResolveSource(a)
		measure.record("source")
		if err != nil {
			return err
		}
	}
	id := ReviewID(source)
	open := a.Open != nil && *a.Open
	if live := LiveReview(id); live != nil && asString(asMap(live["owner"])["kind"]) == "mcp" {
		if handed, text := handBack(live, argv, open); handed {
			fmt.Println("review-lens: this change is open in an agent's review-lens MCP server; it updated it there.")
			fmt.Println(text)
			fmt.Println(DetachedReady)
			return nil
		}
	}
	s, err := newStagedServer(source, a)
	if err != nil {
		return err
	}
	hub := s.Hub
	defer s.Close()
	hub.Owner = map[string]any{"kind": "detached", "pid": os.Getpid()}
	hub.onUpdate = relaunch(hub, argv, a)
	if os.Getenv(joinsEnv) == "1" {
		hub.AgentJoins()
	}
	stopped := make(chan os.Signal, 1) // from before there is a session to take away again
	signal.Notify(stopped, stopSignals()...)
	defer signal.Stop(stopped)
	if err := s.saveSession(source); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- s.Run() }()
	fmt.Printf("review-lens: serving %s, at the change's own address; the page fills in as the change is read.\n", hub.URL)
	saved := a.Output
	if saved == "" {
		saved = DefaultOutput(source)
	}
	if saved, err := filepath.Abs(expandHome(saved)); err == nil {
		fmt.Printf("  The saved page goes to %s.\n", saved)
	}
	fmt.Println(DetachedReady)
	if log := os.Getenv("REVIEW_LENS_DETACHED"); log != "" && filepath.Dir(log) == filepath.Join(CacheDir(), "serve") {
		defer os.Remove(log)
	}
	go stopWhenIdle(s)
	if open {
		go s.OpenWhenAlone()
	}
	measure.record("shell_ready")
	loaded := make(chan error, 1)
	go func() { loaded <- s.loadStages(source, a, loadPR) }()
	for {
		select {
		case err := <-loaded:
			if err == nil {
				loaded = nil
				continue
			}
			s.stages.SetPage(nil, err)
			fmt.Fprintln(os.Stderr, "review-lens:", err)
			// The frame says why; give the tab a moment to show it.
			time.Sleep(5 * time.Second)
			return err
		case err := <-done:
			return err
		case <-stopped:
			s.Close()
			return <-done
		}
	}
}

// The CLI and the extension serve the same frame while GitHub and Git resolve the PR.
func newStagedServer(source *Source, a *Args) (*LensServer, error) {
	id := ReviewID(source)
	listener, addr, seen, err := claimAddress(id, a.Port, a.Aside)
	if err != nil {
		return nil, err
	}
	title := source.Title
	if title == "" {
		title = source.Label
	}
	hub, err := NewHub(nil, listener.Addr().(*net.TCPAddr).Port, title, a.ServeOrigin)
	if err != nil {
		listener.Close()
		return nil, err
	}
	if addr.Token != "" {
		hub.PageToken = addr.Token
	}
	hub.beside = LiveReview(id) != nil
	if err := keepAddress(id, hub); err != nil {
		listener.Close()
		return nil, err
	}
	hub.Restore(id)
	stages, err := newProgressiveStages(hub.PageToken, "")
	if err != nil {
		listener.Close()
		return nil, err
	}
	s := &LensServer{Listener: listener, Hub: hub, Seen: seen, stages: stages, pullRequest: isPullRequest(source)}
	s.building.Store(true)
	s.HTTP = &http.Server{Handler: s, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 1 << 20}
	return s, nil
}

// readAhead starts reading the pull request's conversation while its change is read, so the page opens with it instead
// of moving when it comes. It says which repository it looked in.
func readAhead(source *Source, a *Args) (slug []string, read func() (*GHConversation, error)) {
	slug = source.Github
	if len(slug) == 0 && source.Repo != nil {
		slug = source.Repo.Github()
	}
	number, _ := strconv.Atoi(strings.TrimPrefix(source.Key, "pr:"))
	if a.NoGH || len(slug) != 2 || number <= 0 {
		return nil, nil
	}
	read = conversationReader(source.Repo, slug, number)
	go read()
	return slug, read
}

func (s *LensServer) loadStages(source *Source, a *Args, loadPR func() (*Source, error)) error {
	if loadPR != nil {
		slug, ahead := readAhead(source, a)
		resolved, err := loadPR()
		a.measure.record("source")
		if err != nil {
			return err
		}
		if ReviewID(resolved) != s.Hub.Review {
			return errors.New("GitHub answered with another pull request than the one asked for")
		}
		// A pull request named by its number alone can be in another repository than the clone's own, such as a fork's.
		if ahead != nil && NamesRepo(resolved.Github, "", slug[0], slug[1]) {
			s.ahead = ahead
		}
		source = resolved
	}
	meta := asMap(BuildPageData(source, nil, a, nil)["meta"])
	s.Hub.SetTitle(asString(meta["title"]))
	if err := s.saveSession(source); err != nil {
		return err
	}
	return s.makePage(source, a, meta)
}

// makePage reads the change in stages and puts the page in place: first without commit history, then with it.
func (s *LensServer) makePage(source *Source, a *Args, meta map[string]any) error {
	stages, measure := s.stages, a.measure
	stages.SetMeta(metaOf(meta, source))
	measure.record("meta_ready")
	files, finish, err := loadFiles(source, a, true, func(indexed []*FileDiff) {
		preview, local := previewFiles(indexed), s.Hub.ShareURL == ""
		preview.Analysis = hasAnalysis(&JevChat{Source: source, Files: indexed}, local)
		preview.Firmware = local && hasFirmware(source, indexed)
		stages.SetFiles(preview)
		measure.record("files_ready")
	})
	measure.record("initial_load")
	if err != nil {
		return err
	}
	if len(files) == 0 {
		return errors.New("no changed files to review after the filters")
	}
	ScoreHeuristics(files)
	measure.record("heuristics")
	initial := BuildPageData(source, files, a, nil)
	asMap(initial["meta"])["progressive"] = map[string]any{"token": s.Hub.PageToken}
	page, err := s.install(source, files, a, initial)
	measure.record("initial_render")
	if err != nil {
		return err
	}
	stages.SetPage(page, nil)
	if err := finish(); err != nil {
		stages.Complete(nil, err)
		return nil
	}
	measure.record("attribution")
	final := BuildPageData(source, files, a, nil)
	out := a.Output
	if out == "" {
		out = DefaultOutput(source)
	}
	if out, err = filepath.Abs(expandHome(out)); err == nil {
		if err := saveProgressiveReport(out, a, final); err != nil {
			fmt.Fprintln(os.Stderr, "review-lens: the saved page couldn't be written:", err)
		}
	}
	measure.record("save")
	stages.Complete(makeAttributionUpdate(files), nil)
	// Later loads of the page get the commit history with it.
	if page, err := s.pageWithHost(final); err == nil {
		s.Hub.SetPage(string(page))
	}
	return nil
}

// install gives the server the change's files: the chat's Jev, the threads, and the page, which tabs load from
// now on. A tab of an earlier launch with another version of the diff is told to reload.
func (s *LensServer) install(source *Source, files []*FileDiff, a *Args, data map[string]any) ([]byte, error) {
	h := s.Hub
	threads := NewThreadStore(source, files)
	threads.ahead, threads.mark = s.ahead, h.mark()
	threads.publish = func(t *Thread, deleted bool) {
		h.Publish(map[string]any{"type": "thread", "thread": t, "deleted": deleted})
	}
	h.mu.Lock()
	h.Jev = NewJevChat(source, files, a)
	h.Threads = threads
	h.Build = buildID(data)
	h.mu.Unlock()
	page, err := s.pageWithHost(data)
	if err != nil {
		return nil, err
	}
	h.SetPage(string(page))
	s.building.Store(false)
	if threads.CanFetchGitHub() && !a.NoGH {
		go func() { _ = h.RefreshGitHub() }()
		go h.WatchGitHub(GitHubWatch, source.Head)
	}
	h.Publish(map[string]any{"type": "build", "build": h.Build})
	return page, nil
}

// pageWithHost renders the page as this server serves it: with the token its tabs use, and the version of its diff.
func (s *LensServer) pageWithHost(data map[string]any) ([]byte, error) {
	h := s.Hub
	served := make(map[string]any, len(data))
	for k, v := range data {
		served[k] = v
	}
	meta := cloneObject(asMap(data["meta"]))
	meta["host"] = h.pageHost()
	served["meta"] = meta
	return RenderPage(served)
}

// handBack has the agent's MCP server that serves the change open it again, with this launch's arguments.
func handBack(live map[string]any, argv []string, open bool) (bool, string) {
	pid := asInt(asMap(live["owner"])["pid"])
	mcp, err := readSession(filepath.Join(CacheDir(), "mcp", strconv.Itoa(pid)+".json"))
	if err != nil || !ProcessAlive(pid) {
		return false, ""
	}
	cwd, err := os.Getwd()
	if err != nil {
		return false, ""
	}
	text, err := HandOff(mcp, argv, cwd, open, false)
	if err != nil {
		return false, ""
	}
	return true, text
}

// GitHubWatch is how often a served pull request is read again on GitHub while a page of it is open. As one opens, what
// was read within GitHubFresh is new enough.
var (
	GitHubWatch = 3 * time.Minute
	GitHubFresh = time.Minute
)

// relaunch makes the page again from the same arguments, in a server of its own that takes this one's place: the
// change's state goes with it, and its tabs reconnect and load the new page.
func relaunch(h *Hub, argv []string, a *Args) func() error {
	own := []string{}
	for _, arg := range argv {
		if arg != "--serve" && arg != "--open" {
			own = append(own, arg)
		}
	}
	argv = own
	return func() error {
		if !a.AI && !a.Jev {
			// The next server takes the address before it has read the pull request. When that can't be read now, this
			// page stays instead.
			again, err := ParseArgs(argv)
			if err != nil {
				return err
			}
			again.Log = io.Discard
			if _, loadPR := stagedPRIdentity(again); loadPR != nil {
				if _, err := loadPR(); err != nil {
					return err
				}
			}
		}
		env := []string{}
		if h.AgentThere() {
			env = append(env, joinsEnv+"=1")
		}
		go func() {
			said, err := startDetached(argv, false, !a.AI && !a.Jev, func(string) {}, env...)
			if why := strings.TrimPrefix(lastLine(said), "review-lens: "); err != nil && why != "" {
				err = errors.New(why)
			}
			if err != nil {
				h.UpdateFailed(err)
			}
		}()
		return nil
	}
}

// stillMaking answers what can't be done while the page is being made.
func stillMaking(w http.ResponseWriter) {
	serverError(w, 503, errors.New("the page is still being made; try again in a moment"))
}

var _ = context.Background
