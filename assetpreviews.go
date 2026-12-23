package main

import (
	"bytes"
	"crypto/sha256"
	"fmt"
)

func markUnavailablePreviews(files []*FileDiff, reason string) {
	for _, f := range files {
		if f.Binary || previewMIME(f.Ext) != "" || diagramKind(f.Ext) != "" || formattedKind(f) != "" {
			previewIssue(f, "source", reason)
		}
	}
}
func loadAssetPreviews(f *FileDiff, old, current []byte, budget *int) {
	mime := previewMIME(f.Ext)
	if mime == "" {
		// A binary file without a picture shows its bytes (loadFormattedPreview).
		return
	}
	previews := map[string]string{}
	for _, side := range []string{"old", "new"} {
		data, absent := old, f.Status == "A"
		oid := &f.OldOID
		if side == "new" {
			data, absent, oid = current, f.Status == "D", &f.NewOID
		}
		if absent {
			continue
		}
		if data != nil && *oid == "" {
			*oid = fmt.Sprintf("sha256:%x", sha256.Sum256(data))
		}
		if reason := f.PreviewIssues[side]; reason != "" {
			continue
		}
		switch {
		case *budget <= 0:
			previewIssue(f, side, "The report's preview budget is exhausted.")
		case data == nil:
			previewIssue(f, side, "Source contents could not be loaded.")
		case len(data) == 0:
			previewIssue(f, side, "The source file is empty.")
		case bytes.HasPrefix(data, []byte("version https://git-lfs.github.com/spec/v1\n")):
			previewIssue(f, side, "Git LFS has the file; the repository has only a pointer to it.")
		case len(data) >= 1500000:
			previewIssue(f, side, "The file exceeds the 1.5 MB image/PDF preview limit.")
		default:
			uri := DataURI(data, mime)
			if len(uri) > *budget {
				previewIssue(f, side, "The report's preview budget is exhausted.")
				continue
			}
			previews[side] = uri
			*budget -= len(uri)
		}
	}
	if len(previews) > 0 {
		if f.Ext == "pdf" {
			f.PDFs = previews
		} else {
			f.Images = previews
		}
	}
}
