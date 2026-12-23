package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
)

func GitDiff(s *Source, context int, a *Args) (string, error) {
	if s.Repo == nil {
		return "", fmt.Errorf("git source has no repository")
	}
	// The reader's git settings can hand a diff to other programs, convert the text it shows or write a submodule's as
	// prose. None of that is the change, and its lines aren't the files'.
	flags := []string{"--no-color", "--no-ext-diff", "--no-textconv", "--submodule=short", "--full-index", "--src-prefix=a/", "--dst-prefix=b/", fmt.Sprintf("-U%d", context)}
	args := append([]string{"diff"}, flags...)
	if a.NoRenames {
		args = append(args, "--no-renames")
	} else {
		args = append(args, "-M")
	}
	if a.IgnoreWhitespace {
		args = append(args, "-w")
	}
	args = append(args, s.DiffArgs...)
	raw, err := s.Repo.Git(args...)
	if err != nil {
		return "", err
	}
	if len(s.Untracked) == 0 {
		return decodeBytes(raw), nil
	}
	patches := make([]string, len(s.Untracked))
	runFileJobs(len(s.Untracked), func(i int) {
		patches[i] = untrackedPatch(s.Repo, s.Untracked[i], flags)
	})
	var text strings.Builder
	text.Grow(len(raw))
	text.WriteString(decodeBytes(raw))
	for _, patch := range patches {
		if patch == "" {
			continue
		}
		text.WriteByte('\n')
		text.WriteString(patch)
	}
	return text.String(), nil
}

// untrackedPatch adds an untracked file, as git's patch would once the file is staged. Git can't compare every one
// with nothing: it follows a link to a folder, and stops at a file it may not read. Those, and a very big file, are
// still part of the change, so they're listed without their text, and the page says why there's none.
func untrackedPatch(repo *Repo, path string, flags []string) string {
	info, err := os.Lstat(filepath.Join(repo.Root, path))
	if err != nil || info.IsDir() {
		// Gone since git listed it, or a repository of its own.
		return ""
	}
	old, new := quotePath("a/"+path), quotePath("b/"+path)
	header := "diff --git " + old + " " + new + "\nnew file mode "
	if info.Mode()&os.ModeSymlink != 0 {
		target, err := os.Readlink(filepath.Join(repo.Root, path))
		if err == nil && !strings.Contains(target, "\n") {
			return header + "120000\n--- /dev/null\n+++ " + new + "\n@@ -0,0 +1 @@\n+" + target + "\n\\ No newline at end of file\n"
		}
	} else if info.Size() <= 1500000 {
		args := append(append([]string{"diff", "--no-index"}, flags...), "--", "/dev/null", path)
		if patch := decodeBytes(repo.GitUnchecked(args...)); patch != "" {
			return patch
		}
	}
	return header + "100644\nBinary files /dev/null and " + new + " differ\n"
}

// quotePath writes a path as git does in a patch: one with a quote, a backslash or a control character in quotes.
func quotePath(path string) string {
	var out strings.Builder
	quoted := false
	for i := 0; i < len(path); i++ {
		switch c := path[i]; {
		case c == '"' || c == '\\':
			out.WriteByte('\\')
			out.WriteByte(c)
			quoted = true
		case c < ' ' || c == 0x7f:
			fmt.Fprintf(&out, "\\%03o", c)
			quoted = true
		default:
			out.WriteByte(c)
		}
	}
	if !quoted {
		return path
	}
	return `"` + out.String() + `"`
}

func runFileJobs(count int, work func(int)) {
	if count == 0 {
		return
	}
	if count == 1 {
		work(0)
		return
	}
	jobs := make(chan int)
	var workers sync.WaitGroup
	for i := 0; i < min(count, 16); i++ {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for index := range jobs {
				work(index)
			}
		}()
	}
	for i := 0; i < count; i++ {
		jobs <- i
	}
	close(jobs)
	workers.Wait()
}

func LoadFiles(s *Source, a *Args) ([]*FileDiff, error) {
	files, finish, err := loadFiles(s, a, false, nil)
	if err != nil {
		return nil, err
	}
	return files, finish()
}

// loadFiles can leave commit attribution until after the first page is rendered.
// The returned function must be called once after that page stops reading files.
func loadFiles(s *Source, a *Args, deferAttribution bool, onIndexed func([]*FileDiff)) ([]*FileDiff, func() error, error) {
	var history *attributionHistory
	var historyErr error
	historyDone := make(chan struct{})
	go func() {
		done := a.measure.timer("history_read")
		history, historyErr = loadAttributionHistory(s)
		done()
		close(historyDone)
	}()
	type trackedResult struct {
		paths []string
		blobs map[string]string
		err   error
	}
	tracked := make(chan trackedResult, 1)
	go func() {
		done := a.measure.timer("tracked_tree")
		paths, blobs, err := trackedFiles(s)
		done()
		tracked <- trackedResult{paths, blobs, err}
	}()
	var files []*FileDiff
	if len(s.Patches) > 0 {
		parseDone := a.measure.timer("diff_parse")
		for _, p := range s.Patches {
			files = append(files, ParseDiff(p.Text, p.Commit)...)
		}
		parseDone()
	} else {
		readDone := a.measure.timer("diff_read")
		text, err := GitDiff(s, a.Context, a)
		readDone()
		if err != nil {
			<-tracked
			return nil, nil, err
		}
		parseDone := a.measure.timer("diff_parse")
		files = ParseDiff(text, nil)
		parseDone()
	}
	indexDone := a.measure.timer("file_index")
	for _, f := range files {
		if why := s.LeftOut[f.Path]; why != "" {
			previewIssue(f, "lines", why)
		}
		f.Lang, f.Ext = LangOf(f.Path)
		// MessagePack is binary even where git finds no zero byte and diffs it as text, which says nothing: its
		// preview shows its values and its bytes.
		if formattedKind(f) == "msgpack" && !f.Binary {
			f.Binary, f.Hunks = true, nil
		}
		f.Kind = KindOf(f.Path, f.Lang, f.Ext)
		f.SourceSet = SourceSetOf(f.Path)
	}
	indexDone()
	waitDone := a.measure.timer("tracked_wait")
	tree := <-tracked
	waitDone()
	if tree.err != nil {
		return nil, nil, tree.err
	}
	paths := tree.paths
	if len(paths) == 0 {
		for _, f := range files {
			paths = append(paths, f.Path)
		}
	}
	modulesDone := a.measure.timer("modules_filter")
	modules := NewModules(paths)
	filter := newFileFilter(a)
	kept := make([]*FileDiff, 0, len(files))
	for _, f := range files {
		f.Module = modules.Of(f.Path)
		if filter.keep(f) {
			kept = append(kept, f)
		}
	}
	modulesDone()
	if onIndexed != nil {
		onIndexed(kept)
	}
	finish := func() error {
		waitDone := a.measure.timer("attribution_wait_history")
		<-historyDone
		waitDone()
		computeDone := a.measure.timer("attribution_compute")
		err := attributeCommits(s, kept, history, historyErr, tree.blobs, a.measure)
		computeDone()
		return err
	}
	var attributed chan error
	if !deferAttribution {
		attributed = make(chan error, 1)
		go func() { attributed <- finish() }()
	}
	contentsDone := a.measure.timer("contents_read")
	var deferred []func()
	if deferAttribution {
		captureContents(s, kept, a, tree.blobs, &deferred)
	} else {
		loadContents(s, kept, a, tree.blobs)
	}
	contentsDone()
	for _, f := range kept {
		f.Package = PackageOf(f)
	}
	if deferAttribution {
		return kept, func() error {
			for _, parse := range deferred {
				parse()
			}
			return finish()
		}, nil
	}
	return kept, func() error { return <-attributed }, nil
}
func TrackedPaths(s *Source) ([]string, error) {
	paths, _, err := trackedFiles(s)
	return paths, err
}

func trackedFiles(s *Source) ([]string, map[string]string, error) {
	if s.Repo == nil {
		return nil, nil, nil
	}
	args := []string{"ls-files", "-z"}
	if s.Head != "" {
		args = []string{"ls-tree", "-r", "-z", s.Head}
	}
	raw, err := s.Repo.Git(args...)
	if err != nil {
		return nil, nil, err
	}
	var paths []string
	var blobs map[string]string
	if s.Head != "" {
		blobs = make(map[string]string)
	}
	for _, entry := range strings.Split(decodeBytes(raw), "\x00") {
		if entry == "" {
			continue
		}
		if s.Head == "" {
			paths = append(paths, entry)
			continue
		}
		header, path, found := strings.Cut(entry, "\t")
		if !found {
			continue
		}
		paths = append(paths, path)
		fields := strings.Fields(header)
		if len(fields) == 3 && fields[1] == "blob" {
			blobs[path] = fields[2]
		}
	}
	return paths, blobs, nil
}
func SplitList(values []string) []string {
	var out []string
	for _, v := range values {
		for _, part := range strings.Split(v, ",") {
			if s := strings.TrimSpace(part); s != "" {
				out = append(out, s)
			}
		}
	}
	return out
}
func KeepFile(f *FileDiff, a *Args) bool {
	return newFileFilter(a).keep(f)
}

type fileFilter struct {
	exts, kinds, modules, folders   []string
	include, exclude                []pathGlob
	noTests, onlyTests, noGenerated bool
}

func newFileFilter(a *Args) fileFilter {
	f := fileFilter{exts: SplitList(a.Ext), kinds: SplitList(a.Kind), modules: SplitList(a.Module), folders: SplitList(a.Path), noTests: a.NoTests, onlyTests: a.OnlyTests, noGenerated: a.NoGenerated}
	for i, ext := range f.exts {
		f.exts[i] = strings.TrimLeft(strings.ToLower(ext), ".")
	}
	for i, module := range f.modules {
		f.modules[i] = strings.TrimLeft(module, ":")
	}
	for i, folder := range f.folders {
		f.folders[i] = path.Clean(strings.Trim(folder, "/"))
	}
	for _, pattern := range a.Include {
		f.include = append(f.include, compileGlob(pattern))
	}
	for _, pattern := range a.Exclude {
		f.exclude = append(f.exclude, compileGlob(pattern))
	}
	return f
}

func (filter fileFilter) keep(f *FileDiff) bool {
	if len(filter.exts) > 0 && !stringIn(f.Ext, filter.exts) {
		return false
	}
	if len(filter.kinds) > 0 && !stringIn(f.Kind, filter.kinds) {
		return false
	}
	if (filter.noTests && f.Kind == "test") || (filter.onlyTests && f.Kind != "test") || (filter.noGenerated && f.Kind == "gen") {
		return false
	}
	if len(filter.modules) > 0 && !stringIn(strings.TrimLeft(f.Module, ":"), filter.modules) {
		return false
	}
	if len(filter.folders) > 0 {
		match := false
		for _, folder := range filter.folders {
			match = match || folder == "." || f.Path == folder || strings.HasPrefix(f.Path, folder+"/")
		}
		if !match {
			return false
		}
	}
	if len(filter.include) > 0 {
		match := false
		for _, glob := range filter.include {
			match = match || glob.match(f.Path)
		}
		if !match {
			return false
		}
	}
	for _, glob := range filter.exclude {
		if glob.match(f.Path) {
			return false
		}
	}
	return true
}
func stringIn(s string, items []string) bool {
	for _, item := range items {
		if item == s {
			return true
		}
	}
	return false
}

// Unlike filepath.Match, filter wildcards may span slashes.
func wildcardRE(pattern string) *regexp.Regexp {
	var b strings.Builder
	b.WriteString("(?s)^")
	chars := []rune(pattern)
	for i := 0; i < len(chars); i++ {
		switch chars[i] {
		case '*':
			// "**/" is any number of folders, none included.
			if i+2 < len(chars) && chars[i+1] == '*' && chars[i+2] == '/' && (i == 0 || chars[i-1] == '/') {
				b.WriteString("(?:.*/)?")
				i += 2
				continue
			}
			b.WriteString(".*")
		case '?':
			b.WriteByte('.')
		case '[':
			j := i + 1
			if j < len(chars) && (chars[j] == '!' || chars[j] == '^') {
				j++
			}
			if j < len(chars) && chars[j] == ']' {
				j++
			}
			for j < len(chars) && chars[j] != ']' {
				j++
			}
			if j == len(chars) {
				b.WriteString(`\[`)
				continue
			}
			contents := string(chars[i+1 : j])
			if strings.HasPrefix(contents, "!") {
				contents = "^" + contents[1:]
			} else if strings.HasPrefix(contents, "^") {
				contents = `\` + contents
			}
			b.WriteByte('[')
			b.WriteString(strings.ReplaceAll(contents, `\`, `\\`))
			b.WriteByte(']')
			i = j
		default:
			b.WriteString(regexp.QuoteMeta(string(chars[i])))
		}
	}
	b.WriteByte('$')
	re, err := regexp.Compile(b.String())
	if err != nil {
		return regexp.MustCompile(`a^`)
	}
	return re
}
func GlobMatch(path, pattern string) bool {
	return compileGlob(pattern).match(path)
}

type pathGlob struct {
	pattern, descendant *regexp.Regexp
}

func compileGlob(pattern string) pathGlob {
	pattern = strings.TrimRight(strings.TrimSpace(pattern), "/")
	if !strings.Contains(pattern, "/") {
		return pathGlob{pattern: wildcardRE(pattern)}
	}
	pattern = strings.TrimLeft(strings.TrimPrefix(pattern, "./"), "/")
	return pathGlob{pattern: wildcardRE(pattern), descendant: wildcardRE(pattern + "/*")}
}

func (glob pathGlob) match(path string) bool {
	if glob.descendant == nil {
		for part := range strings.SplitSeq(path, "/") {
			if glob.pattern.MatchString(part) {
				return true
			}
		}
		return false
	}
	return glob.pattern.MatchString(path) || glob.descendant.MatchString(path)
}

var ImageExts = map[string]string{"png": "image/png", "jpg": "image/jpeg", "jpeg": "image/jpeg", "gif": "image/gif", "webp": "image/webp", "avif": "image/avif", "svg": "image/svg+xml", "bmp": "image/bmp", "ico": "image/x-icon"}

func previewMIME(ext string) string {
	if ext == "pdf" {
		return "application/pdf"
	}
	return ImageExts[ext]
}

type Blobs struct {
	Source    *Source
	localOnly context.Context
	cancel    context.CancelFunc
	cmd       *exec.Cmd
	in        io.WriteCloser
	out       *bufio.Reader
	reader    io.ReadCloser
	broken    bool
	headBlobs map[string]string
	issues    map[string]string
	lastIssue string
}

func NewBlobs(s *Source) *Blobs { return &Blobs{Source: s, issues: map[string]string{}} }

type blobRequest struct {
	rev  *string
	path string
}

func (b *Blobs) object(rev *string, path string) string {
	s := b.Source
	revision := ""
	if rev != nil {
		revision = *rev
	} else {
		switch s.HeadMode {
		case "index":
			revision = ""
		default:
			revision = s.Head
			if revision == "" {
				return ""
			}
		}
	}
	if strings.Contains(path, "\n") {
		return ""
	}
	if revision == s.Head {
		if sha := b.headBlobs[path]; sha != "" {
			return sha
		}
	}
	return revision + ":" + path
}

// issue says why a version that was asked for isn't there.
func (b *Blobs) issue(r blobRequest) string {
	if r.rev == nil && b.Source.HeadMode == "worktree" {
		return b.issues["worktree:"+r.path]
	}
	return b.issues[b.object(r.rev, r.path)]
}

func (b *Blobs) start() bool {
	if b.Source.Repo == nil || b.broken {
		return false
	}
	if b.cmd == nil {
		args := []string{"-C", b.Source.Repo.Root, "cat-file", "--batch"}
		if b.localOnly != nil {
			b.cmd = exec.CommandContext(b.localOnly, "git", args...)
			b.cmd.Env = append(os.Environ(), "GIT_NO_LAZY_FETCH=1", "GIT_TERMINAL_PROMPT=0")
		} else {
			b.cmd = exec.Command("git", args...)
		}
		var err error
		b.in, err = b.cmd.StdinPipe()
		if err != nil {
			b.broken = true
			return false
		}
		b.reader, err = b.cmd.StdoutPipe()
		if err != nil {
			_ = b.in.Close()
			b.broken = true
			return false
		}
		b.out = bufio.NewReader(b.reader)
		if b.cmd.Start() != nil {
			_ = b.in.Close()
			_ = b.reader.Close()
			b.broken = true
			return false
		}
	}
	return true
}

// Read uses a nil revision for the new side, and a pointer to "" for the index.
func (b *Blobs) Read(rev *string, path string) []byte {
	if b.Source.Repo == nil || b.broken {
		return nil
	}
	if rev == nil && b.Source.HeadMode == "worktree" {
		name := filepath.Join(b.Source.Repo.Root, path)
		info, err := os.Lstat(name)
		if err != nil {
			b.issues["worktree:"+path] = "Source contents could not be loaded."
			return nil
		}
		if info.Mode()&os.ModeSymlink != 0 {
			// Git's version of a link is the path it names, not what is there, which can be outside the repository.
			target, err := os.Readlink(name)
			if err != nil {
				b.issues["worktree:"+path] = "Source contents could not be loaded."
				return nil
			}
			return []byte(target)
		}
		if info.Size() > 2000000 {
			b.issues["worktree:"+path] = "The source exceeds the 2 MB content read limit."
			return nil
		}
		data, err := os.ReadFile(name)
		if err != nil {
			b.issues["worktree:"+path] = "Source contents could not be loaded."
		}
		return data
	}
	object := b.object(rev, path)
	if object == "" || !b.start() {
		return nil
	}
	if _, err := io.WriteString(b.in, object+"\n"); err != nil {
		b.broken = true
		return nil
	}
	data := b.readResponse()
	b.issues[object] = b.lastIssue
	return data
}

// readMany keeps Git busy while Go consumes its output instead of waiting for
// one request/response round trip per blob. Callers bound the request batch.
func (b *Blobs) readMany(requests []blobRequest) [][]byte {
	results := make([][]byte, len(requests))
	if b.Source.Repo == nil || b.broken {
		return results
	}
	if len(requests) == 1 || b.Source.HeadMode == "worktree" {
		for i, request := range requests {
			results[i] = b.Read(request.rev, request.path)
		}
		return results
	}
	var input strings.Builder
	var indices []int
	for i, request := range requests {
		if object := b.object(request.rev, request.path); object != "" {
			input.WriteString(object)
			input.WriteByte('\n')
			indices = append(indices, i)
		}
	}
	if len(indices) == 0 || !b.start() {
		return results
	}
	written := make(chan error, 1)
	go func() {
		_, err := io.WriteString(b.in, input.String())
		if err != nil {
			_ = b.in.Close()
		}
		written <- err
	}()
	for _, i := range indices {
		results[i] = b.readResponse()
		b.issues[b.object(requests[i].rev, requests[i].path)] = b.lastIssue
		if b.broken {
			// Closing stdin also releases a writer blocked behind a full pipe.
			_ = b.in.Close()
			break
		}
	}
	if <-written != nil {
		b.broken = true
	}
	return results
}

func (b *Blobs) readResponse() []byte {
	b.lastIssue = "Source contents could not be loaded."
	header, err := b.out.ReadString('\n')
	if err != nil {
		b.broken = true
		return nil
	}
	parts := strings.Fields(header)
	if len(parts) != 3 || !isObjectID(parts[0]) {
		// "main:my notes.txt missing" has three words too.
		return nil
	}
	size, err := strconv.ParseInt(parts[2], 10, 64)
	if err != nil || size < 0 {
		b.broken = true
		return nil
	}
	if size > 2000000 {
		b.lastIssue = "The source exceeds the 2 MB content read limit."
		if _, err = io.CopyN(io.Discard, b.out, size+1); err != nil {
			b.broken = true
		}
		return nil
	}
	data := make([]byte, int(size))
	if _, err = io.ReadFull(b.out, data); err != nil {
		b.broken = true
		return nil
	}
	if _, err = b.out.ReadByte(); err != nil {
		b.broken = true
		return nil
	}
	if parts[1] != "blob" {
		return nil
	}
	b.lastIssue = ""
	return data
}
func (b *Blobs) Close() {
	if b.cancel != nil {
		defer b.cancel()
	}
	if b.in != nil {
		_ = b.in.Close()
	}
	if b.reader != nil {
		_ = b.reader.Close()
	}
	if b.cmd != nil && b.cmd.Process != nil {
		_ = b.cmd.Wait()
	}
}
func DataURI(data []byte, mime string) string {
	return "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(data)
}

// oldPath is what the file was called before the change.
func oldPath(f *FileDiff) string {
	if f.OldPath != "" {
		return f.OldPath
	}
	return f.Path
}

// wantedVersions says which versions of a file the page needs whole: both for its preview and for what a C file
// defines, and the new one for the lines around its changes.
func wantedVersions(f *FileDiff, previews, contents, c bool) (old, new bool) {
	whole := previews && (previewMIME(f.Ext) != "" || diagramKind(f.Ext) != "" || formattedKind(f) != "") || c && cReviewFile(f)
	old = whole && f.Status != "A"
	new = whole && f.Status != "D" || contents && !f.Binary && f.Status != "A" && f.Status != "D" && len(f.Hunks) > 0
	return old, new
}

func LoadContents(s *Source, files []*FileDiff, a *Args) {
	loadContents(s, files, a, nil)
}

func loadContents(s *Source, files []*FileDiff, a *Args, headBlobs map[string]string) {
	captureContents(s, files, a, headBlobs, nil)
}

// Capture immutable buffers once. Progressive pages publish their scored
// diff before parsing C, then receive the facts with the history update.
func captureContents(s *Source, files []*FileDiff, a *Args, headBlobs map[string]string, deferred *[]func()) {
	var blobs interface {
		readMany([]blobRequest) [][]byte
		issue(blobRequest) string
		Close()
	}
	if canReadGitHubFiles(s, a) {
		blobs = readGitHubFiles(s, files, a)
	} else if s.Repo == nil || s.HeadMode == "patch" {
		markUnavailablePreviews(files, "Source contents are unavailable in a patch-only report.")
		return
	} else {
		git := NewBlobs(s)
		git.headBlobs = headBlobs
		blobs = git
	}
	defer blobs.Close()
	budget := int64(a.EmbedLimit * 1000000)
	previewBudget := 10000000
	cBudget := 4 << 20
	type contentFile struct {
		file    *FileDiff
		changed int
	}
	ordered := make([]contentFile, len(files))
	for i, f := range files {
		changed := 0
		for _, h := range f.Hunks {
			for _, line := range h.Lines {
				if line.T == 1 || line.T == 2 {
					changed++
				}
			}
		}
		ordered[i] = contentFile{f, changed}
	}
	sort.SliceStable(ordered, func(i, j int) bool {
		return ordered[i].changed > ordered[j].changed
	})
	// Small batches bound speculative reads and memory when a budget runs out.
	const batchFiles = 8
	type contentRequest struct{ old, new int }
	for start := 0; start < len(ordered); start += batchFiles {
		batch := ordered[start:min(start+batchFiles, len(ordered))]
		requests := make([]blobRequest, 0, len(batch)*2)
		positions := make([]contentRequest, len(batch))
		for i, item := range batch {
			f := item.file
			positions[i] = contentRequest{-1, -1}
			before, after := wantedVersions(f, previewBudget > 0, budget > 0, cBudget > 0)
			if before && (s.Base != "" || s.HeadMode == "patch") {
				positions[i].old = len(requests)
				requests = append(requests, blobRequest{&s.Base, oldPath(f)})
			}
			if after {
				positions[i].new = len(requests)
				requests = append(requests, blobRequest{nil, f.Path})
			}
		}
		contents := blobs.readMany(requests)
		for i, item := range batch {
			f := item.file
			var old, blob []byte
			if positions[i].old >= 0 {
				old = contents[positions[i].old]
			}
			if positions[i].new >= 0 {
				blob = contents[positions[i].new]
			}
			for side, position := range map[string]int{"old": positions[i].old, "new": positions[i].new} {
				if position < 0 {
					continue
				}
				if reason := blobs.issue(requests[position]); reason != "" {
					previewIssue(f, side, reason)
				}
			}
			if cReviewFile(f) {
				size := len(old) + len(blob)
				if deferred != nil && size <= cBudget && max(len(old), len(blob)) <= symbolFileLimit && size > 0 {
					cBudget -= size
					*deferred = append(*deferred, func() { loadCReview(f, s, old, blob, &size) })
				} else {
					loadCReview(f, s, old, blob, &cBudget)
				}
			}
			loadAssetPreviews(f, old, blob, &previewBudget)
			loadDiagramPreviews(f, old, blob, &previewBudget)
			loadFormattedPreview(f, old, blob, &previewBudget)
			if f.Binary || f.Status == "A" || f.Status == "D" || len(f.Hunks) == 0 || budget <= 0 {
				continue
			}
			if blob == nil || len(blob) > 2000000 {
				continue
			}
			sample := blob
			if len(sample) > 8000 {
				sample = sample[:8000]
			}
			if bytes.IndexByte(sample, 0) >= 0 {
				continue
			}
			f.Content = stringPtr(decodeBytes(blob))
			budget -= int64(len(blob))
		}
	}
}

type attributionHistory struct {
	paths    map[string][]int
	parents  map[string][]string
	merges   []string
	ancestor bool
	linear   bool
}

func (h *attributionHistory) hasAncestor(commit, descendant string) bool {
	seen := map[string]bool{}
	stack := []string{descendant}
	for len(stack) > 0 {
		n := len(stack) - 1
		sha := stack[n]
		stack = stack[:n]
		if sha == commit {
			return true
		}
		if seen[sha] {
			continue
		}
		seen[sha] = true
		stack = append(stack, h.parents[sha]...)
	}
	return false
}

func loadAttributionHistory(s *Source) (*attributionHistory, error) {
	if len(s.Commits) == 0 || s.HeadMode != "commit" || s.Repo == nil || s.Base == "" || s.Base == EmptyTree {
		return nil, nil
	}
	index := map[string]int{}
	for i, c := range s.Commits {
		index[c.SHA] = i
	}
	raw, err := s.Repo.Git("log", "--format=%x00%H %P", "--name-only", "-M", s.Base+".."+s.Head)
	if err != nil {
		return nil, err
	}
	history := &attributionHistory{paths: make(map[string][]int), parents: make(map[string][]string)}
	for _, record := range strings.Split(decodeBytes(raw), "\x00") {
		var lines []string
		for _, l := range strings.Split(record, "\n") {
			if l != "" {
				lines = append(lines, l)
			}
		}
		if len(lines) == 0 {
			continue
		}
		header := strings.Fields(lines[0])
		if len(header) == 0 {
			continue
		}
		history.parents[header[0]] = header[1:]
		if len(header) > 2 {
			history.merges = append(history.merges, header[0])
		}
		if k, ok := index[header[0]]; ok {
			for _, name := range lines[1:] {
				path := unquotePath(name)
				history.paths[path] = append(history.paths[path], k)
			}
		}
	}
	history.ancestor = s.Repo.OK("merge-base", "--is-ancestor", s.Base, s.Head)
	history.linear = len(history.merges) == 0 && history.ancestor
	return history, nil
}

func AttributeCommits(s *Source, files []*FileDiff) error {
	if len(s.Commits) == 0 || len(files) == 0 {
		return nil
	}
	history, err := loadAttributionHistory(s)
	return attributeCommits(s, files, history, err, nil, nil)
}

func unchangedSingleCommitFiles(s *Source, files []*FileDiff, headBlobs map[string]string, history *attributionHistory) map[string]bool {
	type candidate struct {
		file   *FileDiff
		commit string
	}
	var candidates []candidate
	var input strings.Builder
	for _, f := range files {
		if f.Status == "D" || f.OldPath != "" || f.Binary || f.Count(1) == 0 || len(f.Commits) != 1 || headBlobs[f.Path] == "" || strings.ContainsAny(f.Path, "\r\n") {
			continue
		}
		for c := range f.Commits {
			if c < 0 || c >= len(s.Commits) {
				continue
			}
			sha := s.Commits[c].SHA
			input.WriteString(sha)
			input.WriteByte(':')
			input.WriteString(f.Path)
			input.WriteByte('\n')
			candidates = append(candidates, candidate{f, sha})
		}
	}
	if len(candidates) == 0 {
		return nil
	}
	cmd := exec.Command("git", "-C", s.Repo.Root, "cat-file", "--batch-check=%(objectname)")
	cmd.Stdin = strings.NewReader(input.String())
	raw, err := cmd.Output()
	if err != nil {
		return nil
	}
	rows := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	if len(rows) != len(candidates) {
		return nil
	}
	// A merge may have changed a file without appearing in log --name-only.
	// Compare each later merge tree with HEAD, using one tree diff for all files.
	mergeChanges := make(map[string]map[string]bool)
	for _, merge := range history.merges {
		if merge == s.Head {
			continue
		}
		raw, err := s.Repo.Git("diff", "--name-only", "--no-ext-diff", "--no-renames", "-z", merge, s.Head)
		if err != nil {
			return nil
		}
		changed := make(map[string]bool)
		for path := range strings.SplitSeq(decodeBytes(raw), "\x00") {
			if path != "" {
				changed[path] = true
			}
		}
		mergeChanges[merge] = changed
	}
	unchanged := make(map[string]bool)
	for i, candidate := range candidates {
		f := candidate.file
		if rows[i] != headBlobs[f.Path] {
			continue
		}
		same := true
		for merge, changed := range mergeChanges {
			if changed[f.Path] && history.hasAncestor(candidate.commit, merge) {
				same = false
				break
			}
		}
		if same {
			unchanged[f.Path] = true
		}
	}
	return unchanged
}

func attributeCommits(s *Source, files []*FileDiff, history *attributionHistory, historyErr error, headBlobs map[string]string, measure *buildMeasurement) error {
	if len(s.Commits) == 0 || len(files) == 0 {
		return nil
	}
	for _, f := range files {
		if f.Commits == nil {
			f.Commits = map[int]bool{}
		}
		if f.Commit != nil {
			f.Commits[*f.Commit] = true
			for _, h := range f.Hunks {
				for _, line := range h.Lines {
					if line.T != 0 {
						line.Commit = f.Commit
					}
				}
			}
		}
		for _, c := range s.FileCommits[f.Path] {
			f.Commits[c] = true
		}
	}
	if historyErr != nil {
		return historyErr
	}
	if history == nil {
		return nil
	}
	index := map[string]int{}
	for i, c := range s.Commits {
		index[c.SHA] = i
	}
	for _, f := range files {
		for _, c := range history.paths[f.Path] {
			f.Commits[c] = true
		}
		for _, c := range history.paths[f.OldPath] {
			f.Commits[c] = true
		}
	}
	cacheDone := measure.timer("attribution_cache_read")
	cache := readAttributionCache(s)
	cacheDone()
	var uncached []*FileDiff
	for _, f := range files {
		if f.Status == "D" || f.Binary || f.Count(1) == 0 {
			continue
		}
		saved := cache[f.Path]
		complete := len(saved) > 0
		for _, h := range f.Hunks {
			for _, line := range h.Lines {
				if line.T != 1 {
					continue
				}
				c, ok := saved[line.N]
				if !ok || c < -1 || c >= len(s.Commits) {
					complete = false
				}
			}
		}
		if !complete {
			uncached = append(uncached, f)
			continue
		}
		for _, h := range f.Hunks {
			for _, line := range h.Lines {
				if line.T == 1 {
					if c := saved[line.N]; c >= 0 {
						line.Commit = intPtr(c)
					} else {
						line.Commit = nil
					}
				}
			}
		}
	}
	var unchanged map[string]bool
	if history.ancestor && !history.linear && len(uncached) > 0 {
		shortcutDone := measure.timer("attribution_shortcut")
		unchanged = unchangedSingleCommitFiles(s, uncached, headBlobs, history)
		shortcutDone()
	}
	var targets []*FileDiff
	changed := false
	for _, f := range uncached {
		if len(f.Commits) == 1 && (history.linear || unchanged[f.Path]) {
			result := make(map[int]int)
			for c := range f.Commits {
				commit := intPtr(c)
				for _, h := range f.Hunks {
					for _, line := range h.Lines {
						if line.T == 1 {
							line.Commit = commit
							result[line.N] = c
						}
					}
				}
			}
			cache[f.Path] = result
			changed = true
		} else {
			targets = append(targets, f)
		}
	}
	if len(targets) == 0 {
		if changed {
			writeDone := measure.timer("attribution_cache_write")
			writeAttributionCache(s, cache)
			writeDone()
		}
		return nil
	}
	updates := make([]map[int]int, len(targets))
	blameDone := measure.timer("blame_elapsed")
	runFileJobs(len(targets), func(i int) {
		f := targets[i]
		var added []*Line
		for _, h := range f.Hunks {
			for _, line := range h.Lines {
				if line.T == 1 {
					line.Commit = nil
					added = append(added, line)
				}
			}
		}
		// Incremental blame emits one range per contiguous group, without file text.
		// Match only added lines; a large unchanged file need not become a line map.
		// The commits blame.ignoreRevsFile names wrote their lines too, when they're part of this change.
		args := []string{"blame", "--ignore-revs-file=", "--incremental"}
		args = append(args, blameRanges(added)...)
		args = append(args, s.Base+".."+s.Head, "--", f.Path)
		gitDone := measure.timer("blame_git_sum")
		measure.count("blame_calls")
		raw, err := s.Repo.Git(args...)
		if err != nil {
			// Set for every repository, that file is missing in most of them. It ends blame there, and no option leaves
			// it out.
			raw, err = RunProcess(append([]string{"env", "GIT_CONFIG_GLOBAL=" + os.DevNull}, s.Repo.command(args)...), "", true, 0)
		}
		gitDone()
		if err != nil {
			return
		}
		for row := range strings.SplitSeq(decodeBytes(raw), "\n") {
			if len(row) <= 40 || row[40] != ' ' {
				continue
			}
			k, ok := index[row[:40]]
			if !ok {
				continue
			}
			fields := strings.Fields(row[41:])
			if len(fields) != 3 {
				continue
			}
			start, err := strconv.Atoi(fields[1])
			if err != nil {
				continue
			}
			count, err := strconv.Atoi(fields[2])
			if err != nil || count <= 0 {
				continue
			}
			commit := intPtr(k)
			first := sort.Search(len(added), func(i int) bool { return added[i].N >= start })
			for j := first; j < len(added) && added[j].N < start+count; j++ {
				added[j].Commit = commit
			}
		}
		result := make(map[int]int, len(added))
		for _, line := range added {
			c := -1
			if line.Commit != nil {
				c = *line.Commit
			}
			result[line.N] = c
		}
		updates[i] = result
	})
	blameDone()
	for i, result := range updates {
		if result == nil {
			continue
		}
		changed = true
		path := targets[i].Path
		if cache[path] == nil {
			cache[path] = result
		} else {
			for line, commit := range result {
				cache[path][line] = commit
			}
		}
	}
	if changed {
		writeDone := measure.timer("attribution_cache_write")
		writeAttributionCache(s, cache)
		writeDone()
	}
	return nil
}

func blameRanges(added []*Line) []string {
	var args []string
	for i := 0; i < len(added); {
		start, end := added[i].N, added[i].N
		i++
		for i < len(added) && added[i].N == end+1 {
			end = added[i].N
			i++
		}
		// Fall back to whole-file blame for extremely fragmented changes.
		if len(args) == 128 {
			return nil
		}
		args = append(args, "-L", strconv.Itoa(start)+","+strconv.Itoa(end))
	}
	return args
}
