package main

import (
	"io"
	"os"
	"path/filepath"
)

const Version = "0.3.0"
const EmptyTree = "4b825dc642cb6eb9a060e54bf8d69288fbee4904"

type Args struct {
	Log                                                                io.Writer
	measure                                                            *buildMeasurement
	Sources                                                            []string
	PR, Base, Repo                                                     string
	Staged, Worktree, IgnoreWhitespace, NoRenames, NoGH                bool
	Context                                                            int
	Include, Exclude, Ext, Module, Path, Kind                          []string
	NoTests, OnlyTests, NoGenerated                                    bool
	Output, Title, JSON                                                string
	Timings, CPUProfile                                                string
	Open                                                               *bool
	Top                                                                int
	EmbedLimit                                                         float64
	View, GroupBy, Sort, Theme                                         string
	Threshold                                                          *int
	AI, AIBatch, AIRefresh, NoAIPlan, NoAIFallback, Estimate, Yes, Jev bool
	AIModel, AIEffort, AIThinking, AIBatchID, AISkip, JevModel         string
	AIConcurrency, AIContext, AIMaxFileLines                           int
	AIMaxCost                                                          float64
	Serve                                                              bool
	Port                                                               *int
	Aside                                                              bool // another program serves the change, and keeps its address
	ServeOrigin                                                        string
}

type Commit struct{ SHA, Subject, Body, Author, Date string }
type Patch struct {
	Text   string
	Commit *int
}
type Source struct {
	Label, Key, Title, Description string
	Repo                           *Repo
	Base, Head, HeadMode           string
	DiffArgs, Untracked            []string
	Patches                        []Patch
	Commits                        []Commit
	PR                             map[string]any
	Github                         []string
	BaseLabel, HeadLabel           string
	FileCommits                    map[string][]int
	// Of a pull request too large for GitHub's diff, read as a list of files: the commit it is compared with, how many
	// files the list doesn't have, and why some are without their lines, by path.
	MergeBase string
	Unlisted  int
	LeftOut   map[string]string
}

type Line struct {
	T, O, N int
	Text    string
	H, A    *int
	Reasons []int
	Commit  *int
	WD      [][2]int
	Why     string
	Detail  LineDetail
}

type Hunk struct {
	OS, OL, NS, NL int
	Section        string
	Lines          []*Line
}

type FileDiff struct {
	CReview                                     *cReviewData
	Path, OldPath, Status                       string
	Binary                                      bool
	OldOID, NewOID                              string
	PreviewIssues                               map[string]string
	Formatted                                   *FormattedPreview
	Hunks                                       []*Hunk
	Similarity                                  *int
	Mode                                        string
	Commit                                      *int
	Lang, Ext, Kind, Module, Package, SourceSet string
	Content                                     *string
	Images                                      map[string]string
	PDFs                                        map[string]string
	Diagrams                                    []DiagramPreview
	Commits                                     map[int]bool
	HRisk                                       int
	HSum                                        string
	AI                                          map[string]any
	AINote                                      string
}

func (f *FileDiff) Changed() []*Line {
	var result []*Line
	for _, h := range f.Hunks {
		for _, l := range h.Lines {
			if l.T != 0 {
				result = append(result, l)
			}
		}
	}
	return result
}
func (f *FileDiff) Count(t int) int {
	n := 0
	for _, h := range f.Hunks {
		for _, l := range h.Lines {
			if l.T == t {
				n++
			}
		}
	}
	return n
}

type Built struct {
	Source *Source
	Files  []*FileDiff
	Args   *Args
	Data   map[string]any
	Page   string
	Argv   []string // the arguments it was made from, to make it again
}

func CacheDir() string {
	if p := os.Getenv("REVIEW_LENS_CACHE"); p != "" {
		return p
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".cache", "review-lens")
}
func intPtr(n int) *int          { return &n }
func stringPtr(s string) *string { return &s }
