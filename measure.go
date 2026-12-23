package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime/pprof"
	"sync"
	"time"
)

// Measurements are opt-in so normal report builds do no clock reads per stage.
type buildMeasurement struct {
	mu          sync.Mutex
	path        string
	live        bool
	start, last time.Time
	stages      map[string]float64
}

func newBuildMeasurement(path string) *buildMeasurement {
	if path == "" {
		return nil
	}
	now := time.Now()
	return &buildMeasurement{path: path, start: now, last: now, stages: map[string]float64{}}
}

func (m *buildMeasurement) record(stage string) {
	if m == nil {
		return
	}
	now := time.Now()
	m.mu.Lock()
	m.stages[stage] = now.Sub(m.last).Seconds() * 1000
	m.last = now
	m.mu.Unlock()
	if m.live {
		_ = m.finish() // The detached server stays alive after its page is ready.
	}
}

func (m *buildMeasurement) timer(stage string) func() {
	if m == nil {
		return func() {}
	}
	start := time.Now()
	return func() {
		m.mu.Lock()
		m.stages[stage] += time.Since(start).Seconds() * 1000
		m.mu.Unlock()
	}
}

func (m *buildMeasurement) count(stage string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.stages[stage]++
	m.mu.Unlock()
}

func (m *buildMeasurement) finish() error {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	stages := make(map[string]float64, len(m.stages)+1)
	for name, value := range m.stages {
		stages[name] = value
	}
	stages["total"] = time.Since(m.start).Seconds() * 1000
	path := expandHome(m.path)
	raw, err := json.MarshalIndent(stages, "", "  ")
	m.mu.Unlock()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".timings-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err = tmp.Chmod(0644); err == nil {
		_, err = tmp.Write(append(raw, '\n'))
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

func startCPUProfile(path string) (func(), error) {
	if path == "" {
		return func() {}, nil
	}
	path = expandHome(path)
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return nil, err
	}
	f, err := os.Create(path)
	if err != nil {
		return nil, err
	}
	if err := pprof.StartCPUProfile(f); err != nil {
		f.Close()
		return nil, fmt.Errorf("start CPU profile: %w", err)
	}
	return func() { pprof.StopCPUProfile(); f.Close() }, nil
}

// writeArtifact writes a report whole, in the place of the one before: a tab that loads it, or another run that saves
// the same change, never leaves half of one. What isn't a plain file, such as a link or /dev/stdout, is written to.
func writeArtifact(path string, data []byte) error {
	path = expandHome(path)
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	mode := os.FileMode(0644)
	if info, err := os.Lstat(path); err == nil {
		if !info.Mode().IsRegular() || info.Mode().Perm()&0200 == 0 { // one that is read-only stays, with an error
			return os.WriteFile(path, data, mode)
		}
		mode = info.Mode().Perm()
	}
	name, err := randomToken(6, true)
	if err != nil {
		return err
	}
	temporary := filepath.Join(filepath.Dir(path), ".review-lens-"+name)
	defer os.Remove(temporary)
	if err := os.WriteFile(temporary, data, mode); errors.Is(err, os.ErrPermission) {
		return os.WriteFile(path, data, mode) // a file one may write in a folder one may not
	} else if err != nil {
		return err
	}
	return os.Rename(temporary, path)
}
