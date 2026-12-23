package firmware

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
)

func nativeArchive(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	writer := zip.NewWriter(&buf)
	for name, data := range files {
		w, err := writer.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = w.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestFirmwareFolderIdentity(t *testing.T) {
	b := fixture().Build
	b.Artifact = "firmware--1234-1-build-folder-demo-release"
	o := Options{Repository: b.Repository, ArtifactID: 42}
	files := map[string][]byte{
		"version_demo_release_9.json":    []byte(`{"version":"9","target":"demo","fw_type":"release","commit":"aaaaaaa","gcc_version":"15"}`),
		"app_factory_demo_release_9.elf": []byte("different build"),
	}
	for _, part := range []string{"app", "bootloader"} {
		files[part+"_demo_release_9.elf"] = sampleELF()
		files["size_"+part+"_demo_release_9.json"] = []byte(fmt.Sprintf(`{"%s":{"ROM_FLASH":{"used":10,"total":12,"free":2},"APP_RAM":{"used":2,"total":6}}}`, part))
	}
	read := func() ([]Record, error) { return ReadFolder(context.Background(), nativeArchive(t, files), b, o) }
	records, err := read()
	if err != nil || len(records) != 2 {
		t.Fatal(err)
	}
	a, c := records[0], records[1]
	if a.Build.Commit != "" || a.Build.RevisionHint != "aaaaaaa" || a.ID == c.ID || a.Compatible(c) || a.Metrics()["flash"] != 10 || a.Metrics()["ram"] != 2 || len(a.Symbols) != 1 {
		t.Fatal("incorrect native attribution")
	}
	if Baselines("", a, []Point{c.Point()})["Exact base"] != "" {
		t.Fatal("unconfirmed revision matched")
	}
	const bootSizes = "size_bootloader_demo_release_9.json"
	saved := files[bootSizes]
	delete(files, bootSizes)
	if r, err := read(); err != nil || len(r) != 1 || r[0].Build.Component != "app" ||
		r[0].Metrics()["flash"] != 10 || !strings.Contains(strings.Join(r[0].Limits, " "), "Bootloader size report missing") {
		t.Fatal("missing optional report hid the application or implied bootloader coverage", err)
	}
	files[bootSizes] = []byte("{}")
	if _, err := read(); err == nil {
		t.Fatal("ignored a malformed bootloader report")
	}
	files[bootSizes] = saved
	const appSizes = "size_app_demo_release_9.json"
	saved = files[appSizes]
	files[appSizes] = []byte(`{"app":{"ROM_FLASH":{"used":3,"total":12},"OTHER":{"used":3,"total":4}}}`)
	partial, err := read()
	if err != nil || len(partial) != 2 || partial[0].Metrics()["region/ROM_FLASH"] != 3 {
		t.Fatal("lost individual measurement", err)
	}
	if _, ok := partial[0].Point().Metrics["flash"]; ok {
		t.Fatal("reported a partial sum as total flash")
	}
	if diff := Compare(a, partial[0], nil, nil); slices.ContainsFunc(diff.Changes, func(d Delta) bool {
		return d.Kind == "Bytes" && (d.Name == "flash" || d.Name == "ram")
	}) {
		t.Fatal("unclassified region produced a total memory delta", diff)
	}
	files[appSizes] = []byte(`{"app":{"BOOTLOADER_FLASH":{"used":3,"total":12},"other_bootloader_ram":{"used":2,"total":4}}}`)
	mismatch, err := read()
	if err != nil || len(mismatch) != 2 || len(mismatch[0].Regions) != 0 || mismatch[0].Has("regions") ||
		!mismatch[0].Has("symbols") || !mismatch[1].Has("regions") || !strings.Contains(strings.Join(mismatch[0].Limits, " "), "only bootloader") {
		t.Fatal("wrong component supplied application measurements or hid the ELF", err)
	}
	if diff := Compare(a, mismatch[0], nil, nil); len(diff.Changes) != 0 {
		t.Fatal("reported changes for an unrelated memory map", diff.Changes)
	}
	files[appSizes] = []byte(`{"app":{"OTP":{"used":1,"total":2},"CCM":{"used":1,"total":2},"FUSES":{"used":1,"total":2},"BACKUP":{"used":1,"total":2}}}`)
	for range 20 {
		r, err := read()
		if err != nil {
			t.Fatal(err)
		}
		names := slices.DeleteFunc(slices.Clone(r[0].Limits), func(s string) bool { return !strings.HasPrefix(s, "Unclassified") })
		if len(names) != 4 || !slices.IsSorted(names) {
			t.Fatal("limits change their order", names)
		}
	}
	files[appSizes] = saved
	b.Artifact = "firmware-1234-1-build-folder-demo-release"
	files["version_demo_release_9.json"] = bytes.ReplaceAll(files["version_demo_release_9.json"], []byte("aaaaaaa"), []byte(b.Commit))
	if r, err := read(); err != nil || r[0].Build.Commit != b.Commit {
		t.Fatal("full revision missing", err)
	}
	b.Attempt = 2
	if _, err := read(); err == nil {
		t.Fatal("wrong run attempt accepted")
	}
	b.Attempt = 1
	delete(files, "app_demo_release_9.elf")
	if _, err := read(); err == nil {
		t.Fatal("factory image substituted")
	}
}

func TestFirmwareInsight(t *testing.T) {
	image, pkg := sampleELF(), []byte("sample package")
	c := Catalog{Repo: "acme/device", Packages: []CatalogPackage{{ID: "build1", Target: "demo", Variant: "release", Date: 1000, Kind: "release", Ref: "v1", Version: "1"}}}
	raw := []byte(fmt.Sprintf(`{"id":"build1","target":"demo","date":1000,"version":"1","variant":"release","elfSize":%d,"insight":{
 "elf":{"size":%d,"sha256":"%s"},"analyzer":3,"summary":{"flashUsed":13,"flashFree":7,"ramUsed":4,"keptUsed":1},
 "units":["src/demo.c"],"symbols":[{"name":"read","unit":0,"size":12,"section":".text","next":1,"frame":5,"frameFrom":"debug","nextTail":true},{"name":"fetch","section":".text","size":8,"frame":10,"frameFrom":"code"}],
 "stack":{"tasks":[{"name":"idle","size":90,"depth":27,"entry":0,"partial":true}]},
 "registries":[{"section":"commands","entries":[{"symbol":"start","label":"run","refs":["read"],"unit":0}]}],
 "hardware":{"vectors":[{"slot":1,"name":"timer","handler":"read"}],"peripherals":[{"name":"bus","functions":[1]}]},
 "protocol":{"maps":[{"id":1,"name":"buttons","entries":[{"id":2,"name":"press"}]}],"capabilities":[{"id":2,"name":"lights"}]},
 "checks":[{"id":"room","status":"warning","title":"Low capacity"}],"init":{"hwVersion":2,"isDebug":false}
 }}`, len(image), len(image), Digest(image)))
	meta := []byte(fmt.Sprintf(`{"id":"build1","target":"demo","variant":"release","date":1000,"version":"1","fileSha256":"%s","analysis":{"packageSha256":"%s","integrity":"valid","signature":"valid"}}`, Digest(pkg), Digest(pkg)))
	read := func() (Record, error) {
		return ReadInsight(context.Background(), c, raw, image, meta, pkg, Options{Repository: c.Repo})
	}
	r, err := read()
	if err != nil {
		t.Fatal(err)
	}
	if r.RunURL() != "" || r.Build.Commit != "" || r.Build.Release != "v1" || r.Metrics()["file/src/demo.c"] != 12 || *r.Regions[0].Capacity != 20 || len(r.Entries) != 6 || len(r.Issues) != 1 || !r.Has("protocol") || !strings.Contains(r.Signature, "not independently verified") {
		t.Fatal("catalog evidence lost")
	}
	if n, ok := r.Stacks[0].Estimate(); ok || n != 27 || len(r.Stacks[0].Frames) != 2 {
		t.Fatal("incorrect partial stack depth")
	}
	pkg[0] = 'X'
	if _, err := read(); err == nil {
		t.Fatal("wrong package accepted")
	}
	pkg[0] = 's'
	image[10]++
	if _, err := read(); err == nil {
		t.Fatal("wrong image accepted")
	}
	image[10]--
	c.Packages[0].Variant = "debug"
	if _, err := read(); err == nil {
		t.Fatal("wrong variant accepted")
	}
}

func TestCatalogOmittedAndEmptyInventories(t *testing.T) {
	record := func(fields string) Record {
		var x binaryInsight
		data := `{"summary":{"flashUsed":5,"ramUsed":6},` + fields + `}`
		if err := json.Unmarshal([]byte(data), &x); err != nil {
			t.Fatal(err)
		}
		r := Record{Summary: fixture()}
		if err := x.populate(context.Background(), &r); err != nil {
			t.Fatal(err)
		}
		return r
	}
	old := record(`"registries":[{"section":"events","entries":[{"symbol":"start"}]}],"protocol":{"maps":[{"id":1,"name":"input","entries":[]}],"capabilities":[{"id":1,"name":"buttons"}]}`)
	for _, fields := range []string{`"protocol":{}`, `"protocol":{"maps":[{"id":1,"name":"input"}]},"registries":[{"section":"events"}]`} {
		r := record(fields)
		if r.Has("capability") || r.Has("protocol") || r.Has("registry") || !slices.Contains(r.Limits, "Hardware capabilities unknown") {
			t.Fatal("omitted lists claimed coverage", r)
		}
		if c := Compare(old, r, nil, nil); len(c.Changes) != 0 {
			t.Fatal(c)
		}
	}
	empty := record(`"registries":[],"protocol":{"maps":[],"capabilities":[]}`)
	c := Compare(old, empty, nil, nil)
	for _, kind := range []string{"registry", "protocol", "capability"} {
		if !slices.ContainsFunc(c.Changes, func(d Delta) bool { return d.Removed && d.Kind == kind }) {
			t.Fatal(c)
		}
	}
}

func TestFirmwareRuntimeLog(t *testing.T) {
	s := fixture()
	s.Tests = []TestResult{{Path: "src/clock.c", Function: "wait", Name: "clock test", Line: 2, Result: "covered"}}
	log := "./src/clock.c:2:10: runtime error: recorded diagnostic\n"
	read := func() (Record, error) {
		return Read(context.Background(), nativeArchive(t, map[string][]byte{"firmware.json": raw(t, s), "ubsan.log": []byte(log + log + "/absolute.c:3:4: runtime error: omitted\n")}), Options{Repository: s.Build.Repository})
	}
	r, err := read()
	if err != nil || len(r.Issues) != 1 || r.Issues[0].Tool != "UBSan" || r.Issues[0].Path != "src/clock.c" || r.Issues[0].Line != 2 || r.Has("ubsan") {
		t.Fatal("bad diagnostic attribution", err)
	}
	if len(Compare(Record{Summary: s}, r, nil, nil).Changes) > 0 {
		t.Fatal("unmeasured baseline reported a regression")
	}
	s.Tests[0].Result = "unknown"
	if _, err := read(); err == nil {
		t.Fatal("invalid test result accepted")
	}
}

func TestFirmwareDWARFLines(t *testing.T) {
	h := []byte{2, 1, 251, 14, 13, 0, 1, 1, 1, 1, 0, 0, 0, 1, 0, 0, 1}
	h = append(h, []byte("src\x00\x00unit.c\x00\x01\x00\x00\x00")...)
	unit := make([]byte, 10)
	binary.LittleEndian.PutUint16(unit[4:], 3)
	binary.LittleEndian.PutUint32(unit[6:], uint32(len(h)))
	unit = append(unit, h...)
	unit = append(unit, 0, 5, 2, 100, 0, 0, 0, 3, 9, 1, 0, 1, 1)
	binary.LittleEndian.PutUint32(unit, uint32(len(unit)-4))
	r := Record{Summary: Summary{Symbols: make([]Symbol, 2)}}
	index := map[uint64][]int{100: {0}, 101: {1}}
	r.sourceLines(context.Background(), unit, index)
	if r.Symbols[0].Line != 10 || r.Symbols[0].Path != "src/unit.c" || r.Symbols[1].Line != 0 {
		t.Fatal(r.Symbols)
	}
	for i := range unit {
		r.sourceLines(context.Background(), unit[:i], index)
	}
}

func TestFolderRevisionEvidence(t *testing.T) {
	b := fixture().Build
	b.Artifact = "firmware-1234-1-build-folder-demo-release"
	o := Options{Repository: b.Repository, ArtifactID: 42}
	read := func(hint, stamp string, v FolderRevision) Record {
		t.Helper()
		o.ResolveFolder = func(s string) FolderRevision {
			if s != hint {
				t.Fatalf("unexpected hint %s", s)
			}
			return v
		}
		data := nativeArchive(t, map[string][]byte{
			"version_demo_release_9.json":  []byte(fmt.Sprintf(`{"version":"9","target":"demo","fw_type":"release","commit":%q,"commit_date":%q}`, hint, stamp)),
			"app_demo_release_9.elf":       sampleELF(),
			"size_app_demo_release_9.json": []byte(`{"app":{"FLASH":{"used":8,"total":10}}}`),
		})
		records, err := ReadFolder(context.Background(), data, b, o)
		if err != nil || len(records) != 1 {
			t.Fatal(err)
		}
		return records[0]
	}
	hint := b.Commit[:8]
	confirmed := FolderRevision{SHA: b.Commit, Committed: 100}
	head := read(hint, "100", confirmed)
	if head.Build.Commit != b.Commit || head.Build.RevisionHint != hint || head.Build.Revision.SHA != b.Commit {
		t.Fatal("commit evidence lost")
	}
	for _, r := range []Record{
		read(hint, "101", confirmed),
		read(hint, "", confirmed),
		read(hint, "100", FolderRevision{}),
		read(hint, "100", FolderRevision{SHA: hint + strings.Repeat("b", 32), Committed: 100}),
		read(strings.Repeat("f", 8), "100", confirmed),
	} {
		if r.Build.Commit != "" || r.ID == head.ID || !strings.Contains(strings.Join(r.Limits, " "), "revision unconfirmed") {
			t.Fatal("unconfirmed image received an exact checkout")
		}
	}
	merge := FolderRevision{SHA: strings.Repeat("c", 40), Committed: 100, PR: 2, Head: b.Commit, Base: strings.Repeat("b", 40), SameTree: true}
	r := read(merge.SHA[:8], "100", merge)
	if r.Build.Kind != "merge" || r.Build.Commit != merge.SHA || r.Build.PR != 2 || !r.Build.Revision.SameTree {
		t.Fatal("merge incorrectly identified")
	}
	r.Build.Commit = b.Commit
	if r.Validate() == nil {
		t.Fatal("merge provenance accepted under a different commit")
	}
}
