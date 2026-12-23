package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed assets/loading.css assets/loading.js
var loadingAssets embed.FS

// progressiveServer serves the report frame, its data stages and one later update.
// It has no chat or persistent session; the saved HTML remains the durable copy.

type progressiveServer struct {
	listener   net.Listener
	http       *http.Server
	host       string // where the stages are served, as requests name it
	page       []byte
	pageErr    error
	pageReady  chan struct{}
	shellPage  []byte
	meta       progressiveMeta
	metaReady  chan struct{}
	files      progressiveFiles
	filesReady chan struct{}
	token      string
	ready      chan struct{}
	result     any
	resultErr  error
	delivered  chan struct{}
	once       sync.Once
}

func newProgressiveServer(token string) (*progressiveServer, error) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	s, err := newProgressiveStages(token, listener.Addr().String())
	if err != nil {
		listener.Close()
		return nil, err
	}
	s.listener = listener
	s.http = &http.Server{Handler: s, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 30 * time.Second}
	go func() { _ = s.http.Serve(listener) }()
	return s, nil
}

// newProgressiveStages serves the frame and the stages at a host. A change's own server shows them while it makes the
// page; it has more than one host and checks them itself, so it gives none.
func newProgressiveStages(token, host string) (*progressiveServer, error) {
	shell, err := renderLoadingPage(token, host == "")
	if err != nil {
		return nil, err
	}
	return &progressiveServer{host: host, token: token, shellPage: shell, pageReady: make(chan struct{}), metaReady: make(chan struct{}), filesReady: make(chan struct{}), ready: make(chan struct{}), delivered: make(chan struct{})}, nil
}

func (s *progressiveServer) URL() string { return "http://" + s.listener.Addr().String() + "/" }

func (s *progressiveServer) SetPage(page []byte, err error) {
	s.page, s.pageErr = page, err
	close(s.pageReady)
}

func (s *progressiveServer) SetMeta(meta progressiveMeta) {
	s.meta = meta
	close(s.metaReady)
}

func (s *progressiveServer) SetFiles(files progressiveFiles) {
	s.files = files
	close(s.filesReady)
}

// renderLoadingPage makes the frame. A change's own server has a chat, and the frame keeps its place.
func renderLoadingPage(token string, chat bool) ([]byte, error) {
	assets, err := embeddedPage()
	if err != nil {
		return nil, err
	}
	css, err := loadingAssets.ReadFile("assets/loading.css")
	if err != nil {
		return nil, err
	}
	js, err := loadingAssets.ReadFile("assets/loading.js")
	if err != nil {
		return nil, err
	}
	body := `<body class="loading" aria-busy="true">`
	if chat {
		body = `<body class="loading" aria-busy="true" data-chat>`
	}
	template := bytes.Replace(assets["html"], []byte("<body>"), []byte(body), 1)
	template = bytes.Replace(template, []byte("<style>"), []byte(`<script>try{const d=document.documentElement,own=JSON.parse(localStorage.getItem("review-lens:prefs")||"{}"),kept=JSON.parse(d.dataset.settings||"{}"),p=own.at>(kept.at||0)?own:{...own,...kept};if(p.theme==="light"||p.theme==="dark")d.dataset.theme=p.theme;if(p.sideW>0)d.style.setProperty("--side-w",p.sideW+"px");if(p.chatOpen===false)d.dataset.chat="closed"}catch(_){}</script><style>`), 1)
	template = bytes.Replace(template, []byte("<script>\n__JS__"), []byte("<script id=\"loading-script\">\n__JS__"), 1)
	var page bytes.Buffer
	page.Grow(len(template) + len(assets["css"]) + len(css) + len(js))
	end := 0
	for _, match := range pageTokens.FindAllIndex(template, -1) {
		page.Write(template[end:match[0]])
		switch string(template[match[0]:match[1]]) {
		case "__CSS__":
			page.Write(assets["css"])
			page.WriteString("\n</style><style id=\"loading-css\">\n")
			page.Write(css)
		case "__TITLE__":
			page.WriteString("Preparing review · review-lens")
		case "__DATA__":
			page.WriteString("{}")
		case "__JS__":
			page.WriteString(strings.ReplaceAll(string(js), "__TOKEN__", token))
		}
		end = match[1]
	}
	page.Write(template[end:])
	return page.Bytes(), nil
}

type progressiveMeta struct {
	Title    string `json:"title"`
	Subtitle string `json:"subtitle"`
	PR       any    `json:"pr"`
}

// metaOf is what the loading page says first, as the page will say it.
func metaOf(meta map[string]any, source *Source) progressiveMeta {
	return progressiveMeta{Title: asString(meta["title"]), Subtitle: asString(meta["subtitle"]), PR: meta["pr"]}
}

type progressiveFilePreview struct {
	Path   string `json:"path"`
	Status string `json:"status"`
	Adds   int    `json:"adds"`
	Dels   int    `json:"dels"`
}

type progressiveFiles struct {
	Count int                      `json:"count"`
	Adds  int                      `json:"adds"`
	Dels  int                      `json:"dels"`
	Files []progressiveFilePreview `json:"files"`
	// Whether the page will offer these, so their rows are there before the list that stands under them.
	Analysis bool `json:"analysis,omitempty"`
	Firmware bool `json:"firmware,omitempty"`
}

func previewFiles(files []*FileDiff) progressiveFiles {
	preview := progressiveFiles{Count: len(files), Files: make([]progressiveFilePreview, len(files))}
	for i, file := range files {
		row := &preview.Files[i]
		row.Path, row.Status = file.Path, file.Status
		for _, hunk := range file.Hunks {
			for _, line := range hunk.Lines {
				switch line.T {
				case 1:
					row.Adds++
				case 2:
					row.Dels++
				}
			}
		}
		preview.Adds += row.Adds
		preview.Dels += row.Dels
	}
	return preview
}

func (s *progressiveServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.serve(w, r, false, settingsAttribute())
}

func (s *progressiveServer) serve(w http.ResponseWriter, r *http.Request, extensionFrame bool, settings string) {
	if s.host != "" && r.Host != s.host {
		http.Error(w, "unknown host", http.StatusMisdirectedRequest)
		return
	}
	reportHeaders(w, extensionFrame && r.URL.Path == "/")
	if r.Method == http.MethodGet && r.URL.Path == "/" {
		page := s.shellPage
		select {
		case <-s.pageReady:
			if s.pageErr == nil {
				page = s.page
			}
		default:
		}
		servePage(w, string(page), settings)
		return
	}
	if r.Method != http.MethodGet || (r.URL.Path != "/api/meta" && r.URL.Path != "/api/files" && r.URL.Path != "/api/page" && r.URL.Path != "/api/attribution") || !SecretMatches(r.Header.Get("X-Lens-Token"), s.token) {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	if origin := r.Header.Get("Origin"); s.host != "" && origin != "" && origin != "http://"+s.host {
		http.Error(w, "invalid origin", http.StatusForbidden)
		return
	}
	if r.URL.Path == "/api/page" {
		select {
		case <-s.pageReady:
		case <-r.Context().Done():
			return
		}
		if s.pageErr != nil {
			http.Error(w, s.pageErr.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Length", strconv.Itoa(len(s.page)))
		_, _ = w.Write(s.page)
		return
	}
	if r.URL.Path == "/api/meta" || r.URL.Path == "/api/files" {
		var ready <-chan struct{}
		var data any
		if r.URL.Path == "/api/meta" {
			ready = s.metaReady
		} else {
			ready = s.filesReady
		}
		select {
		case <-ready:
		case <-s.pageReady:
			if s.pageErr != nil {
				http.Error(w, s.pageErr.Error(), http.StatusInternalServerError)
				return
			}
			// A successful page publishes both previews before SetPage.
		case <-r.Context().Done():
			return
		}
		if r.URL.Path == "/api/meta" {
			data = s.meta
		} else {
			data = s.files
		}
		body, err := json.Marshal(data)
		if err != nil {
			http.Error(w, "could not encode preview", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		_, _ = w.Write(body)
		return
	}
	select {
	case <-s.ready:
	case <-r.Context().Done():
		return
	}
	status := http.StatusOK
	data := s.result
	if s.resultErr != nil {
		status = http.StatusInternalServerError
		data = map[string]string{"error": s.resultErr.Error()}
	}
	body, err := json.Marshal(data)
	if err != nil {
		http.Error(w, "could not encode update", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(status)
	if _, err := w.Write(body); err == nil {
		s.once.Do(func() { close(s.delivered) })
	}
}

func (s *progressiveServer) Complete(result any, err error) {
	s.result, s.resultErr = result, err
	close(s.ready)
}

func (s *progressiveServer) Close() {
	if s.http == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_ = s.http.Shutdown(ctx)
	_ = s.listener.Close()
}

type attributionFileUpdate struct {
	C       *cReviewData `json:"c,omitempty"`
	Commits []int        `json:"commits"`
	Lines   [][3]int     `json:"lines"`
}

type attributionUpdate struct {
	Files []attributionFileUpdate `json:"files"`
}

func makeAttributionUpdate(files []*FileDiff) attributionUpdate {
	ordered := append([]*FileDiff(nil), files...)
	sort.SliceStable(ordered, func(i, j int) bool { return ordered[i].Path < ordered[j].Path })
	update := attributionUpdate{Files: make([]attributionFileUpdate, len(ordered))}
	for i, f := range ordered {
		row := &update.Files[i]
		row.C = f.CReview
		for commit := range f.Commits {
			row.Commits = append(row.Commits, commit)
		}
		sort.Ints(row.Commits)
		for hi, hunk := range f.Hunks {
			for li, line := range hunk.Lines {
				if line.T != 1 {
					continue
				}
				commit := -1
				if line.Commit != nil {
					commit = *line.Commit
				}
				row.Lines = append(row.Lines, [3]int{hi, li, commit})
			}
		}
	}
	return update
}

func progressiveToken() (string, error) {
	raw := make([]byte, 24)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw), nil
}

func saveProgressiveReport(out string, a *Args, data map[string]any) error {
	payload, err := encodeReport(data)
	if err != nil {
		return err
	}
	page, err := renderPageJSON(data, payload)
	if err != nil {
		return err
	}
	if err := writeArtifact(out, page); err != nil {
		return err
	}
	if a.JSON != "" {
		return writeArtifact(a.JSON, payload.raw)
	}
	return nil
}

func runProgressive(a *Args, open func(string) error) (err error) {
	a.Log = os.Stderr
	stopProfile, err := startCPUProfile(a.CPUProfile)
	if err != nil {
		return err
	}
	defer stopProfile()
	measure := newBuildMeasurement(a.Timings)
	a.measure = measure
	defer func() { err = errors.Join(err, measure.finish()) }()
	started := time.Now()
	token, err := progressiveToken()
	if err != nil {
		return err
	}
	server, err := newProgressiveServer(token)
	if err != nil {
		return err
	}
	defer server.Close()
	pageSet := false
	defer func() {
		if !pageSet {
			server.SetPage(nil, err)
		}
	}()
	openErr := open(server.URL())
	measure.record("shell_open")
	if openErr == nil {
		fmt.Fprintf(os.Stderr, "review-lens: opened review shell at %s; reading the change\n", server.URL())
	} else {
		fmt.Fprintln(os.Stderr, "review-lens: browser did not open; building the saved report")
	}
	source, err := ResolveSource(a)
	measure.record("source")
	if err != nil {
		return err
	}
	sourceMeta := asMap(BuildPageData(source, nil, a, nil)["meta"])
	server.SetMeta(metaOf(sourceMeta, source))
	measure.record("meta_ready")
	files, finish, err := loadFiles(source, a, true, func(indexed []*FileDiff) {
		server.SetFiles(previewFiles(indexed))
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
	asMap(initial["meta"])["progressive"] = map[string]any{"token": token}
	page, err := RenderPage(initial)
	measure.record("initial_render")
	if err != nil {
		return err
	}
	out := a.Output
	if out == "" {
		out = DefaultOutput(source)
	}
	out, err = filepath.Abs(expandHome(out))
	if err != nil {
		return err
	}
	server.SetPage(page, nil)
	pageSet = true
	PrintSummary(&Built{Source: source, Files: files, Args: a, Data: initial, Page: out}, os.Stdout)
	fmt.Fprintf(os.Stderr, "review-lens: page ready in %.0f ms; loading commit attribution\n", float64(time.Since(started).Microseconds())/1000)
	if err := finish(); err != nil {
		server.Complete(nil, err)
		select {
		case <-server.delivered:
		case <-time.After(time.Second):
		}
		return err
	}
	measure.record("attribution")
	final := BuildPageData(source, files, a, nil)
	if err := saveProgressiveReport(out, a, final); err != nil {
		server.Complete(nil, err)
		select {
		case <-server.delivered:
		case <-time.After(time.Second):
		}
		return err
	}
	measure.record("save")
	server.Complete(makeAttributionUpdate(files), nil)
	if openErr != nil {
		return openErr
	}
	select {
	case <-server.delivered:
	case <-time.After(20 * time.Second):
		fmt.Fprintln(os.Stderr, "review-lens: browser did not request the update; the saved report is complete")
	}
	measure.record("delivery")
	fmt.Fprintf(os.Stderr, "review-lens: complete in %.0f ms; saved %s\n", float64(time.Since(started).Microseconds())/1000, out)
	return nil
}
