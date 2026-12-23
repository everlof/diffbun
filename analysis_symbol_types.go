package main

import (
	"context"
	"path"
	"slices"

	"review-lens/internal/analysis"
)

type folderKey struct{ rev, dir, lang string }

type checkedFolder struct {
	files     map[string][]byte
	bindings  analysis.Bindings
	formatted bool
}

type symbolCheck struct {
	Files   int                    `json:"files"`
	Symbols []analysis.TypedSymbol `json:"symbols,omitempty"`
}

func symbolResolver(src *Source, entry string) *analysis.Resolver {
	if symbolFamily(entry) == "" || src.HeadMode != "commit" {
		return nil
	}
	lang, _ := LangOf(entry)
	r := analyzers.Adapters[lang].Resolver
	if r == nil || r.Compiler == "" || r.Manifest != "" || !checkerAvailable(src, r) {
		return nil
	}
	return r
}

// Run only on an explicit request. Both the inspected folder and the source
// revision come from the server's review, never from a client-supplied tree.
func (s *LensServer) checkSymbols(src *Source, entry, side string, r *analysis.Resolver) symbolCheck {
	pinned := *src
	if side == "old" {
		pinned.Head = src.Base
	}
	s.analysis.compiler.Lock()
	defer s.analysis.compiler.Unlock()
	ctx, cancel := s.typeCheckContext()
	defer cancel()
	folder := s.compileFolder(ctx, &pinned, entry, r)
	if folder == nil || len(folder.bindings.Symbols) == 0 {
		return symbolCheck{}
	}
	symbols := folder.bindings.Symbols
	if format := typeCompilers[r.Compiler].format; format != nil && !folder.formatted {
		// On a copy: when the time runs out, the next request finds the compiler's names as they were.
		symbols = slices.Clone(symbols)
		format(ctx, symbols)
		if ctx.Err() == nil {
			folder.bindings.Symbols, folder.formatted = symbols, true
		}
	}
	return symbolCheck{Files: len(folder.files), Symbols: symbols}
}

// The inspector and Blast radius share one compiler invocation per committed
// folder. The caller holds the compiler lock until the result is ready.
func (s *LensServer) compileFolder(ctx context.Context, src *Source, entry string, r *analysis.Resolver) *checkedFolder {
	if src.HeadMode != "commit" || !isObjectID(src.Head) {
		return nil
	}
	lang, _ := LangOf(entry)
	key := folderKey{src.Head, path.Dir(entry), lang}
	cache := &s.analysis
	if folder := cache.folders[key]; folder != nil {
		return folder
	}
	// Always read the pinned tree, especially when inspecting a deletion.
	dirs := map[string]bool{key.dir: true}
	sources, ok := loadCheckSources(ctx, src, nil, cache.index.Load(), lang, r, dirs, dirs)
	if !ok || sources.Partial || sources.Files[entry] == nil || ctx.Err() != nil {
		return nil
	}
	sources.Compile = typeCompilers[r.Compiler].compile
	bindings := r.Resolve(ctx, sources)
	if ctx.Err() != nil || len(bindings.Symbols) == 0 && len(bindings.Functions) == 0 {
		return nil
	}
	folder := &checkedFolder{files: sources.Files, bindings: bindings}
	if cache.folders == nil || len(cache.folders) >= 8 {
		cache.folders = make(map[folderKey]*checkedFolder)
	}
	cache.folders[key] = folder
	return folder
}
