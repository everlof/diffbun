package main

import (
	"bufio"
	"bytes"
	"crypto/sha1"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"html"
	"io"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed assets/report.html assets/report.css assets/report.js assets/icons.json assets/markdown.js assets/image-compare.js assets/image-compare.css assets/preview-renderer.js assets/formatted-diff.js assets/hex-diff.js assets/review-tools.css assets/symbols.js assets/firmware.js assets/change-map.js assets/visual-overview.js assets/visual-overview.css assets/vendor/*.gz assets/vendor/*.LICENSE
var pageAssets embed.FS

func shortHash(s string) string { h := sha1.Sum([]byte(s)); return hex.EncodeToString(h[:])[:12] }
func (l *Line) rowSize() int {
	size := 4
	switch {
	case l.Why != "":
		size = 10
	case l.WD != nil:
		size = 9
	case l.Commit != nil:
		size = 8
	case l.Reasons != nil:
		size = 7
	case l.A != nil:
		size = 6
	case l.H != nil:
		size = 5
	}
	return size
}
func (l *Line) Row() []any {
	size := l.rowSize()
	row := make([]any, size)
	row[0], row[1], row[2], row[3] = l.T, l.O, l.N, l.Text
	if l.H != nil {
		row[4] = *l.H
	}
	if l.A != nil {
		row[5] = *l.A
	}
	if l.Reasons != nil {
		row[6] = l.Reasons
	}
	if l.Commit != nil {
		row[7] = *l.Commit
	}
	if l.WD != nil {
		row[8] = l.WD
	}
	if l.Why != "" {
		row[9] = l.Why
	}
	return row
}
func FileJSON(f *FileDiff, s *Source) map[string]any {
	hunks := make([]any, 0, len(f.Hunks))
	hash := sha1.New()
	hashText := bufio.NewWriterSize(hash, 512)
	hashText.WriteString(f.Path)
	hashText.WriteByte('\n')
	if f.Binary {
		fmt.Fprintf(hashText, "%s|%s|%s|%s", f.Status, f.Mode, f.OldOID, f.NewOID)
	}
	changed, adds, dels := 0, 0, 0
	for _, h := range f.Hunks {
		for _, l := range h.Lines {
			if l.T != 0 {
				if changed > 0 {
					hashText.WriteByte('\n')
				}
				hashText.WriteString(strconv.Itoa(l.T))
				hashText.WriteString(l.Text)
				if l.Detail.NoNewline {
					hashText.WriteString("\x00no-newline")
				}
				changed++
			}
			if l.T == 1 {
				adds++
			} else if l.T == 2 {
				dels++
			}
		}
		hunks = append(hunks, []any{h.OS, h.OL, h.NS, h.NL, h.Section, reportLines(h.Lines)})
	}
	hashText.Flush()
	d := map[string]any{"path": f.Path, "st": f.Status, "lang": f.Lang, "ext": f.Ext, "ic": IconOf(f.Path, f.Ext), "kind": f.Kind, "mod": f.Module, "add": adds, "del": dels, "hrisk": f.HRisk, "hunks": hunks, "hash": hex.EncodeToString(hash.Sum(nil))[:12]}
	for k, v := range map[string]string{"old": f.OldPath, "pkg": f.Package, "set": f.SourceSet, "hsum": f.HSum, "anote": f.AINote, "mode": f.Mode} {
		if v != "" {
			d[k] = v
		}
	}
	if f.Binary {
		d["bin"] = true
	}
	if details := lineDetails(f); len(details) > 0 {
		d["details"] = details
	}
	d["aligned"] = true
	if len(f.PreviewIssues) > 0 {
		d["previewIssues"] = f.PreviewIssues
	}
	if f.CReview != nil {
		d["c"] = f.CReview
	}
	if f.Formatted != nil {
		d["formatted"] = f.Formatted
	}

	if f.AI != nil {
		d["ai"] = f.AI
		d["arisk"] = f.AI["risk"]
	}
	if f.Similarity != nil {
		d["sim"] = *f.Similarity
	}
	if f.Images != nil {
		d["img"] = f.Images
	}
	if f.PDFs != nil {
		d["pdf"] = f.PDFs
	}
	if len(f.Diagrams) > 0 {
		d["diagrams"] = f.Diagrams
	}
	if len(f.Commits) > 0 {
		c := make([]int, 0, len(f.Commits))
		for i := range f.Commits {
			c = append(c, i)
		}
		sort.Ints(c)
		d["commits"] = c
	}
	if adds+dels > 1500 {
		d["big"] = true
	}
	if s.PR != nil && len(s.Github) == 2 {
		h := sha256.Sum256([]byte(f.Path))
		d["ghd"] = hex.EncodeToString(h[:])
	}
	return d
}
func repoName(s *Source) string {
	if s.Repo != nil {
		return s.Repo.Name
	}
	if len(s.Github) > 1 {
		return s.Github[1]
	}
	return ""
}
func nullableString(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// ReopenArgs make this page again from any folder, so a saved page can ask an agent to serve it with its chat.
// Patches have none: their files may be gone.
func ReopenArgs(s *Source, a *Args) []string {
	var out []string
	switch {
	case strings.HasPrefix(s.Key, "pr:") && len(s.Github) == 2:
		out = []string{s.Github[0] + "/" + s.Github[1] + "#" + strings.TrimPrefix(s.Key, "pr:")}
	case s.Repo == nil || s.HeadMode == "patch":
		return nil
	case strings.HasPrefix(s.Key, "pr:"):
		out = []string{"--pr", strings.TrimPrefix(s.Key, "pr:"), "--repo", s.Repo.Root}
	case s.Key == "staged" || s.Key == "worktree":
		out = []string{"--" + s.Key, "--repo", s.Repo.Root}
	default:
		out = []string{s.Label, "--repo", s.Repo.Root}
	}
	for _, l := range []struct {
		name   string
		values []string
	}{{"--include", a.Include}, {"--exclude", a.Exclude}, {"--ext", a.Ext}, {"--module", a.Module}, {"--path", a.Path}, {"--kind", a.Kind}} {
		for _, v := range l.values {
			out = append(out, l.name, v)
		}
	}
	for _, f := range []struct {
		name string
		on   bool
	}{{"--no-tests", a.NoTests}, {"--only-tests", a.OnlyTests}, {"--no-generated", a.NoGenerated}, {"-w", a.IgnoreWhitespace}, {"--no-renames", a.NoRenames}, {"--no-gh", a.NoGH}, {"--ai", a.AI}, {"--jev", a.Jev}} {
		if f.on {
			out = append(out, f.name)
		}
	}
	defaults, _ := ParseArgs(nil)
	for _, v := range []struct {
		name, value, unless string
	}{{"-U", strconv.Itoa(a.Context), strconv.Itoa(defaults.Context)}, {"--title", a.Title, ""}, {"--view", a.View, ""}, {"--group-by", a.GroupBy, ""}, {"--sort", a.Sort, ""}, {"--theme", a.Theme, ""}} {
		if v.value != v.unless {
			out = append(out, v.name, v.value)
		}
	}
	if a.Threshold != nil {
		out = append(out, "--threshold", strconv.Itoa(*a.Threshold))
	}
	if a.AI && a.AIModel != defaults.AIModel {
		out = append(out, "--ai-model", a.AIModel)
	}
	if a.AI && a.AIEffort != defaults.AIEffort {
		out = append(out, "--ai-effort", a.AIEffort)
	}
	if a.Jev && a.JevModel != defaults.JevModel {
		out = append(out, "--jev-model", a.JevModel)
	}
	return out
}
func BuildPageData(s *Source, files []*FileDiff, a *Args, ai map[string]any) map[string]any {
	ordered := append([]*FileDiff(nil), files...)
	sort.SliceStable(ordered, func(i, j int) bool { return ordered[i].Path < ordered[j].Path })
	var github, pr, aiMeta any
	// A pull request read without a clone is a patch, and is on GitHub all the same.
	if len(s.Github) == 2 && (s.HeadMode == "commit" || s.HeadMode == "patch" && s.PR != nil) {
		var number any
		if s.PR != nil {
			number = s.PR["number"]
		}
		head, base := s.Head, s.Base
		if s.HeadMode == "patch" {
			head, base = asString(s.PR["headRefOid"]), asString(s.PR["baseRefOid"])
		}
		github = map[string]any{"owner": s.Github[0], "repo": s.Github[1], "head": nullableString(head), "base": nullableString(base), "pr": number}
	}
	if s.PR != nil {
		pr = map[string]any{"number": s.PR["number"], "url": s.PR["url"], "state": s.PR["state"], "draft": s.PR["isDraft"], "author": asMap(s.PR["author"])["login"]}
	}
	var sub []string
	if name := repoName(s); name != "" {
		sub = append(sub, name)
	}
	if s.BaseLabel != "" && s.HeadLabel != "" {
		sub = append(sub, shortRef(s.BaseLabel)+" → "+shortRef(s.HeadLabel))
	}
	if n := len(s.Commits); n > 0 {
		suffix := "s"
		if n == 1 {
			suffix = ""
		}
		sub = append(sub, fmt.Sprintf("%d commit%s", n, suffix))
	}
	if s.Unlisted > 0 {
		sub = append(sub, fmt.Sprintf("without %d %s that GitHub doesn't list", s.Unlisted, plural(s.Unlisted, "file")))
	}
	ui := map[string]any{}
	for k, v := range map[string]string{"view": a.View, "group": a.GroupBy, "sort": a.Sort, "theme": a.Theme} {
		if v != "" {
			ui[k] = v
		}
	}
	if a.Threshold != nil {
		ui["threshold"] = *a.Threshold
	}
	if len(ai) > 0 {
		aiMeta = ai
		if a.Jev {
			ui["source"] = "blend"
		}
	}
	title := s.Title
	if a.Title != "" {
		title = a.Title
	}
	meta := map[string]any{"title": title, "subtitle": strings.Join(sub, " · "), "label": s.Label, "key": shortHash(repoName(s) + "|" + s.Key), "repo": repoName(s), "base": nullableString(s.Base), "head": nullableString(s.Head), "mode": s.HeadMode, "description": s.Description, "pr": pr, "github": github, "ai": aiMeta, "ui": ui, "generated": time.Now().Format(time.RFC3339), "version": Version, "context": a.Context, "reopen": ReopenArgs(s, a)}
	commits := make([]any, 0, len(s.Commits))
	for _, c := range s.Commits {
		commits = append(commits, map[string]any{"sha": c.SHA, "short": c.SHA[:min(10, len(c.SHA))], "subj": c.Subject, "body": c.Body, "author": c.Author, "date": c.Date})
	}
	contents, types := map[string]any{}, map[string]any{}
	out := make([]any, 0, len(ordered))
	for i, f := range ordered {
		out = append(out, FileJSON(f, s))
		types[f.Ext] = FileType(f.Ext)
		if f.Content != nil {
			contents[strconv.Itoa(i)] = *f.Content
		}
	}
	return map[string]any{"meta": meta, "commits": commits, "reasons": Reasons, "files": out, "contents": contents, "types": types}
}
func RenderPage(data map[string]any) ([]byte, error) {
	payload, err := encodeReport(data)
	if err != nil {
		return nil, err
	}
	return renderPageJSON(data, payload)
}

var embeddedPage = sync.OnceValues(func() (map[string][]byte, error) {
	assets := make(map[string][]byte, 3)
	for _, ext := range []string{"html", "css", "js"} {
		content, err := pageAssets.ReadFile("assets/report." + ext)
		if err != nil {
			return nil, err
		}
		assets[ext] = content
	}
	for _, name := range []string{"markdown.js", "preview-renderer.js", "image-compare.js", "image-compare.css", "formatted-diff.js", "hex-diff.js", "review-tools.css", "symbols.js", "firmware.js", "change-map.js", "visual-overview.js", "visual-overview.css"} {
		content, err := pageAssets.ReadFile("assets/" + name)
		if err != nil {
			return nil, err
		}
		key := "js"
		if strings.HasSuffix(name, ".css") {
			key = "css"
		}
		assets[key] = append(append(content, '\n'), assets[key]...)
	}
	return assets, nil
})

var pageTokens = regexp.MustCompile(`__(CSS|JS|TITLE|DATA|CONTENTS|PREVIEWS)__`)

// Reuse the serialized data when the caller also writes a JSON report.
func renderPageJSON(data map[string]any, payload reportPayload) ([]byte, error) {
	assets, err := embeddedPage()
	if err != nil {
		return nil, err
	}
	icons := map[string]bool{"file": true}
	for _, v := range asSlice(data["files"]) {
		if name := asString(asMap(v)["ic"]); name != "" {
			icons[name] = true
		}
	}
	for _, v := range asMap(data["types"]) {
		arr := asSlice(v)
		if len(arr) > 0 {
			icons[asString(arr[0])] = true
		}
	}
	iconCSS, err := IconCSS(icons)
	if err != nil {
		return nil, err
	}
	title := html.EscapeString(asString(asMap(data["meta"])["title"]) + " · review-lens")
	template := assets["html"]
	var page bytes.Buffer
	raw := payload.raw
	escapedSize := len(raw) + bytes.Count(raw, []byte("</")) + 5*bytes.Count(raw, []byte("<!--"))
	page.Grow(len(template) + len(assets["css"]) + len(assets["js"]) + len(iconCSS) + len(title) + escapedSize + 5*len(payload.contentRows) + 64)
	end := 0
	for _, match := range pageTokens.FindAllIndex(template, -1) {
		page.Write(template[end:match[0]])
		switch string(template[match[0]:match[1]]) {
		case "__CSS__":
			page.Write(assets["css"])
			page.WriteString(iconCSS)
		case "__JS__":
			page.Write(assets["js"])
		case "__TITLE__":
			page.WriteString(title)
		case "__DATA__":
			// Write escaped JSON straight into the final page instead of making
			// multiple copies of a potentially large payload.
			payload.writeData(&page)
		case "__CONTENTS__":
			payload.writeContents(&page)
		case "__PREVIEWS__":
			if err := writePreviewRuntimes(&page, data); err != nil {
				return nil, err
			}
		}
		end = match[1]
	}
	page.Write(template[end:])
	return page.Bytes(), nil
}

func writeScriptJSON(out *bytes.Buffer, raw []byte) {
	start, search := 0, 0
	for search < len(raw) {
		relative := bytes.IndexByte(raw[search:], '<')
		if relative < 0 {
			break
		}
		at := search + relative
		switch {
		case bytes.HasPrefix(raw[at:], []byte("</")):
			out.Write(raw[start : at+1])
			out.WriteByte('\\')
			start = at + 1
		case bytes.HasPrefix(raw[at:], []byte("<!--")):
			out.Write(raw[start : at+1])
			out.WriteString(`\u0021`)
			start = at + 2
		}
		search = at + 1
	}
	out.Write(raw[start:])
}

var outputSlug = regexp.MustCompile(`[^\pL\pN_.-]+`)

func DefaultOutput(s *Source) string {
	name := s.Label
	if r := repoName(s); r != "" {
		name = r + "-" + name
	}
	name = strings.Trim(outputSlug.ReplaceAllString(name, "-"), "-")
	runes := []rune(name)
	if len(runes) > 90 {
		name = string(runes[:90])
	}
	if name == "" {
		name = "review"
	}
	return filepath.Join(CacheDir(), "reports", name+".html")
}
func PrintSummary(b *Built, w io.Writer) {
	adds, dels := 0, 0
	for _, f := range b.Files {
		adds += f.Count(1)
		dels += f.Count(2)
	}
	suffix := ""
	if n := len(b.Source.Commits); n > 0 {
		suffix = fmt.Sprintf(", %d %s", n, plural(n, "commit"))
	}
	fmt.Fprintf(w, "review-lens: %d %s, +%d -%d%s\n  %s\n", len(b.Files), plural(len(b.Files), "file"), adds, dels, suffix, b.Page)
	if b.Args.Top <= 0 {
		return
	}
	ranked := append([]*FileDiff(nil), b.Files...)
	risk := func(f *FileDiff) int {
		if f.AI != nil {
			return asInt(f.AI["risk"])
		}
		return f.HRisk
	}
	sort.SliceStable(ranked, func(i, j int) bool { return risk(ranked[i]) > risk(ranked[j]) })
	fmt.Fprintln(w, "Most important files:")
	for _, f := range ranked[:min(len(ranked), b.Args.Top)] {
		why := f.HSum
		if s := asString(f.AI["summary"]); s != "" {
			why = s
		}
		fmt.Fprintf(w, "  %3d  %s\n", risk(f), f.Path)
		if why != "" {
			fmt.Fprintf(w, "       %s\n", clipText(why, 140))
		}
	}
}

func clipText(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}
