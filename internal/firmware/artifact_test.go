package firmware

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"
)

func fixture() Summary {
	return Summary{Schema: Schema, Build: Build{Target: Target{"acme/device", "demo", "control", "release", "cfg"}, Commit: strings.Repeat("a", 40), Kind: "commit", Time: time.Unix(100, 0).UTC(), Workflow: "Build", Artifact: "demo", Run: 1234, Attempt: 1, Digest: strings.Repeat("b", 64), Toolchain: "compiler 1", Optimization: "-Os", Analyzer: "size/1", Adapter: "portable/1"},
		Regions: []Region{{"rom", "flash", 10, nil}, {"ram", "ram", 20, nil}}, Sections: map[string]int64{"bss": 10, "retained": 10}, Coverage: []string{"issues", "symbols", "registry", "protocol", "stacks"}}
}
func raw(t *testing.T, s Summary) []byte {
	t.Helper()
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
func archive(t *testing.T, s Summary, image, pkg []byte) []byte {
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for _, x := range []struct {
		name string
		data []byte
	}{{"firmware.json", raw(t, s)}, {"firmware.elf", image}, {"package.bin", pkg}} {
		if x.data == nil {
			continue
		}
		f, err := w.Create(x.name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = f.Write(x.data); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}
func TestSummaryCacheAndEvidence(t *testing.T) {
	ctx := context.Background()
	s := fixture()
	o := Options{Repository: s.Build.Repository}
	a, err := Read(ctx, raw(t, s), o)
	if err != nil || len(a.Limits) < 3 {
		t.Fatal(err, a)
	}
	s.Regions[0].Used++
	b, err := Read(ctx, raw(t, s), o)
	if err != nil || a.ID == b.ID {
		t.Fatal("same-size substitution", err)
	}
	s.Schema++
	if _, err = Read(ctx, raw(t, s), o); err == nil {
		t.Fatal("accepted future evidence")
	}
	s = fixture()
	s.Build.Commit = "main"
	if _, err = Read(ctx, raw(t, s), o); err == nil {
		t.Fatal("moving identity")
	}
	s = fixture()
	s.Symbols = []Symbol{{Name: "x", Path: "../input.c", Section: "bss"}}
	if _, err = Read(ctx, raw(t, s), o); err == nil {
		t.Fatal("outside tree")
	}
	ctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err = Read(ctx, raw(t, fixture()), o); err == nil {
		t.Fatal("cancelled")
	}
}
func TestPackageIntegrity(t *testing.T) {
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pkg := []byte("synthetic package")
	s := fixture()
	s.Package = &Package{Digest: Digest(pkg), Signature: base64.StdEncoding.EncodeToString(ed25519.Sign(key, pkg))}
	o := Options{Repository: s.Build.Repository}
	data := archive(t, s, nil, pkg)
	read := func(b []byte) (Record, error) { return Read(context.Background(), b, o) }
	r, err := read(data)
	if err != nil || !strings.Contains(r.Signature, "unverified") {
		t.Fatal(err, r)
	}
	o.PublicKey = pub
	if r, err = read(data); err != nil || !strings.HasPrefix(r.Signature, "Ed25519 verified") {
		t.Fatal(err, r)
	}
	pkg[0] = 'X'
	if _, err = read(archive(t, s, nil, pkg)); err == nil {
		t.Fatal("mismatched package accepted")
	}
}
func sampleELF() []byte {
	// Minimal ELF32, one allocated text section, a string and a symbol table.
	data := make([]byte, 360)
	copy(data, "\x7fELF\x01\x01\x01")
	put := func(i, n int) { binary.LittleEndian.PutUint32(data[i:], uint32(n)) }
	put(16, 2)
	put(32, 64)
	put(46, 40)
	put(48, 4)
	put(50, 1)
	section := func(i, name, kind, flags, off, size int) {
		at := 64 + i*40
		put(at, name)
		put(at+4, kind)
		put(at+8, flags)
		put(at+16, off)
		put(at+20, size)
	}
	section(1, 1, 3, 0, 240, 40)
	section(2, 7, 1, 6, 280, 8)
	section(3, 13, 2, 0, 300, 32)
	copy(data[240:], "\x00.strs\x00.text\x00.symtab\x00read\x00")
	put(64+3*40+24, 1)
	put(316, 21)
	put(324, 8)
	put(328, 2<<16|0x12)
	return data
}
func TestFirmwareELF(t *testing.T) {
	data := sampleELF()
	s := fixture()
	s.Sections = nil
	s.Build.Digest = Digest(data)
	o := Options{Repository: s.Build.Repository}
	r, err := Read(context.Background(), archive(t, s, data, nil), o)
	if err != nil || r.Sections["code"] != 8 || len(r.Symbols) != 1 || r.Symbols[0].Name != "read" || r.Symbols[0].Bytes != 8 {
		t.Fatal(err, r)
	}
	binary.LittleEndian.PutUint32(data[32:], 1<<25)
	s.Build.Digest = Digest(data)
	if _, err = Read(context.Background(), archive(t, s, data, nil), o); err == nil {
		t.Fatal("invalid section table")
	}
}
func TestComparisonAndBaseline(t *testing.T) {
	a, b := Record{Summary: fixture(), ID: "a"}, Record{Summary: fixture(), ID: "b"}
	a.Entries = []Entry{{Kind: "registry", Name: "pin", Group: "events", Handler: "watch"}, {Kind: "protocol", Name: "read", Group: "command", Value: "3"}}
	b.Entries = []Entry{{Kind: "protocol", Name: "read", Group: "command", Value: "4"}}
	a.Issues = []Issue{{ID: "known", Severity: 1, Text: "existing"}, {ID: "worse", Severity: 2, Text: "same"}}
	b.Issues = []Issue{{ID: "known", Severity: 1, Text: "existing"}, {ID: "worse", Severity: 3, Text: "same"}}
	b.Sections["retained"] = 24
	b.Sections["bss"] = 16
	a.Symbols = []Symbol{{Name: "count", Path: "a.c", Scope: "static", Section: "bss", Bytes: 10}}
	b.Symbols = []Symbol{{Name: "count", Path: "b.c", Scope: "static", Section: "bss", Bytes: 16}}
	b.Stacks = []Stack{{Name: "worker", Context: "task", Complete: true, Unresolved: []string{"unknown"}, Frames: []Frame{{Name: "work"}}}}
	limit := int64(21)
	c := Compare(a, b, map[string]string{"a.c": "b.c"}, []Budget{{Target: b.Build.Target, Metric: "section/retained", Maximum: &limit}})
	for _, name := range []string{"events / pin", "command / read", "section/retained", "section/bss", "count", "worse"} {
		if !slices.ContainsFunc(c.Changes, func(d Delta) bool { return d.Name == name }) {
			t.Errorf("missing %s: %+v", name, c)
		}
	}
	if len(b.Point().Partial) != 1 || slices.ContainsFunc(c.Changes, func(d Delta) bool { return d.Name == "known" }) || !c.Changes[0].Regression || !c.Changes[1].Regression {
		t.Fatal(c)
	}
	b.Build.Variant = "debug"
	if a.Compatible(b) {
		t.Fatal("mixed variants")
	}
	p := Point{Commit: "base", Kind: "merge", ID: "merge"}
	history := []Point{p, {Commit: "near", Kind: "main", ID: "main"}, {Kind: "release", ID: "release"}}
	got := Baselines("base", a, history)
	if got["Exact base"] != "" || got["Main"] != "main" || got["Release"] != "release" {
		t.Fatal(got)
	}
}
func TestConstantEvidence(t *testing.T) {
	for s, want := range map[string]string{"#define RATE (48000000UL / 1000)": "48000 (0xBB80)", "#define MASK (1U << 4 | 3U)": "19 (0x13)", "#define UNKNOWN (~0U)": "", "#define BAD (1/0)": "", "#define BIG (1ULL<<64)": "", "#define WITH_CALL get()": ""} {
		_, got, ok := Constant(s)
		if ok != (want != "") || !strings.Contains(got, want) {
			t.Error(s, got)
		}
	}
}

func TestConstantSubstitution(t *testing.T) {
	defs := map[string]string{"RATE": "#define RATE (48U * MHZ)", "MHZ": "#define MHZ 1000000U", "STEPS": "#define STEPS 2 + 3", "LOOP": "#define LOOP LOOP", "CALL": "#define CALL(x) (x)"}
	for line, want := range map[string]string{
		"#define DIV (RATE / 1000U)": "48000 (0xBB80)",
		"#define VALUE (STEPS * 4U)": "14 (0xE)",
		"#define BAD LOOP":           "", "#define BAD UNKNOWN": "", "#define BAD CALL(3)": "",
	} {
		_, text, ok := ConstantWith(line, defs)
		if ok != (want != "") || ok && (!strings.Contains(text, want) || !strings.Contains(text, "Assumes")) {
			t.Fatal(line, text)
		}
	}
}
