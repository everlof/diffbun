package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestLiveMeasurementsAppearBeforeServerExit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "timings.json")
	m := newBuildMeasurement(path)
	m.live = true
	m.record("shell_ready")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var stages map[string]float64
	if err := json.Unmarshal(raw, &stages); err != nil {
		t.Fatal(err)
	}
	if _, ok := stages["shell_ready"]; !ok || stages["total"] <= 0 {
		t.Fatalf("missing live milestone: %v", stages)
	}
}
