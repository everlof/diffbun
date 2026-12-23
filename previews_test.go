package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAssetPreviewsAcrossSources(t *testing.T) {
	for _, mode := range []string{"commit", "index", "worktree"} {
		t.Run(mode, func(t *testing.T) {
			root := sourceFixture(t)
			oldPDF, newPDF := "%PDF-1.4\nbefore\n", "%PDF-1.4\nafter\n"
			deletedPDF, renamedPDF := "%PDF-1.5\ndeleted asset\n", "%PDF-1.6\nrenamed asset\n"
			oldSVG, newSVG := "<svg>before</svg>\n", "<svg>after</svg>\n"
			oldAVIF, newAVIF := "\x00before avif", "\x00after avif"
			sourceWrite(t, root, "changed.pdf", oldPDF)
			sourceWrite(t, root, "deleted.pdf", deletedPDF)
			sourceWrite(t, root, "old.pdf", renamedPDF)
			sourceWrite(t, root, "icon.svg", oldSVG)
			sourceWrite(t, root, "photo.avif", oldAVIF)
			sourceGit(t, root, "add", "-A")
			sourceGit(t, root, "commit", "-qm", "Base assets")
			base := sourceGit(t, root, "rev-parse", "HEAD")
			sourceWrite(t, root, "changed.pdf", newPDF)
			sourceWrite(t, root, "added.PDF", newPDF)
			sourceWrite(t, root, "icon.svg", newSVG)
			sourceWrite(t, root, "photo.avif", newAVIF)
			sourceGit(t, root, "mv", "old.pdf", "renamed.pdf")
			if err := os.Remove(filepath.Join(root, "deleted.pdf")); err != nil {
				t.Fatal(err)
			}
			a := sourceArgs(root)
			switch mode {
			case "commit":
				sourceGit(t, root, "add", "-A")
				sourceGit(t, root, "commit", "-qm", "Change assets")
				a.Sources = []string{base + "..HEAD"}
			case "index":
				sourceGit(t, root, "add", "-A")
				a.Staged = true
			case "worktree":
				a.Worktree = true
			}
			s, files := sourceLoad(t, a)
			for _, tc := range []struct{ path, status, old, new string }{
				{"changed.pdf", "M", oldPDF, newPDF},
				{"added.PDF", "A", "", newPDF},
				{"deleted.pdf", "D", deletedPDF, ""},
				{"renamed.pdf", "R", renamedPDF, renamedPDF},
			} {
				f := files[tc.path]
				if f == nil || f.Status != tc.status {
					t.Fatalf("%s: expected status %s, got %+v", tc.path, tc.status, f)
				}
				assertPreviewSides(t, f.PDFs, "application/pdf", tc.old, tc.new)
				if f.Images != nil || FileJSON(f, s)["pdf"] == nil {
					t.Fatalf("%s: PDF must be exported separately from images", tc.path)
				}
			}
			assertPreviewSides(t, files["photo.avif"].Images, "image/avif", oldAVIF, newAVIF)
			svg := files["icon.svg"]
			assertPreviewSides(t, svg.Images, "image/svg+xml", oldSVG, newSVG)
			if svg.Binary || len(svg.Hunks) == 0 || svg.Content == nil {
				t.Fatal("SVG preview must preserve its text diff and full content")
			}
		})
	}
}

func assertPreviewSides(t *testing.T, sides map[string]string, mime, old, new string) {
	t.Helper()
	for side, data := range map[string]string{"old": old, "new": new} {
		want := ""
		if data != "" {
			want = DataURI([]byte(data), mime)
		}
		if sides[side] != want {
			t.Errorf("%s preview does not match %s source bytes", side, mime)
		}
	}
}

func TestPDFPreviewSizeLimitAndPatchFallback(t *testing.T) {
	root := sourceFixture(t)
	sourceWrite(t, root, "large.pdf", strings.Repeat("x", 1500000))
	sourceWrite(t, root, "small.pdf", "%PDF-1.4\nsmall")
	repo, err := NewRepo(root)
	if err != nil {
		t.Fatal(err)
	}
	large := &FileDiff{Path: "large.pdf", Ext: "pdf", Status: "A", Binary: true}
	small := &FileDiff{Path: "small.pdf", Ext: "pdf", Status: "A", Binary: true}
	LoadContents(&Source{Repo: repo, HeadMode: "worktree"}, []*FileDiff{large, small}, &Args{})
	if large.PDFs != nil || small.PDFs["new"] == "" {
		t.Fatal("large PDFs should be skipped without preventing subsequent previews")
	}
	patch := &FileDiff{Path: "small.pdf", Ext: "pdf", Status: "A", Binary: true}
	LoadContents(&Source{Repo: repo, HeadMode: "patch"}, []*FileDiff{patch}, &Args{})
	if patch.PDFs != nil {
		t.Fatal("patch reports must not use unrelated worktree content as previews")
	}
}

func TestGitLFSPointerIsNotAPicture(t *testing.T) {
	f := &FileDiff{Path: "photo.png", Ext: "png", Status: "M"}
	budget := 10000000
	loadAssetPreviews(f, []byte("\x89PNG\r\n"), []byte("version https://git-lfs.github.com/spec/v1\noid sha256:"+strings.Repeat("a", 64)+"\nsize 12345\n"), &budget)
	if f.Images["old"] == "" || f.Images["new"] != "" || !strings.Contains(f.PreviewIssues["new"], "Git LFS") {
		t.Fatalf("a pointer isn't the picture: %v %v", f.Images, f.PreviewIssues)
	}
}
