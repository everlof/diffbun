package firmware

import (
	"context"
	"strings"
	"testing"
)

func TestLCOVRecords(t *testing.T) {
	input := "TN:sample\r\nSF:./src/a.c\r\nFN:1,4,work\nFNDA:0,work\nDA:2,0\nDA:3,2,checksum\nend_of_record\n" +
		"SF:src/a.c\nFN:1,work\nFNDA:5,work\nFN:5,other\nFNDA:0,other\nDA:3,0\nend_of_record\n" +
		"SF:src/b.c\nFN:1,work\nFNDA:0,work\nend_of_record\n" +
		"SF:../src/a.c\nDA:2,1\nend_of_record\n" +
		"SF:/build/src/a.c\nDA:2,1\nend_of_record"
	x, err := ReadLCOV([]byte(input), "")
	if err != nil {
		t.Fatal(err)
	}
	a := x.Files["src/a.c"]
	if x.Skipped != 2 || len(x.Files) != 2 || len(a.Lines) != 2 || !a.Lines[3] || a.Lines[2] || !a.Functions["work"].Hit || a.Functions["other"].Hit || x.Files["src/b.c"].Functions["work"].Hit {
		t.Fatal("incorrect LCOV attribution", x)
	}
	if _, ok := a.Lines[4]; ok {
		t.Fatal("absent line treated as unexecuted")
	}
	if _, ok := a.Functions["other"]; !ok {
		t.Fatal("zero execution record missing")
	}
	input = "SF:a.c\nFN:1,work\nFN:10,work\nFNDA:3,work\nDA:2,1\nend_of_record"
	x, err = ReadLCOV([]byte(input), "")
	if err != nil || len(x.Files["a.c"].Functions) != 0 {
		t.Fatal("ambiguous function attributed", err)
	}
	for _, invalid := range []string{"", "DA:3,2\nend_of_record", "SF:x.c\nDA:1,-5\nend_of_record", "SF:x.c\nDA:1,1", "SF:x.c\nDA:1,0\nSF:y.c\nend_of_record", "SF:x.c\nFN:3,2,f\nFNDA:1,f\nend_of_record", strings.Repeat("x", MaxSummary+1)} {
		if _, err := ReadLCOV([]byte(invalid), ""); err == nil {
			t.Fatal("accepted invalid report")
		}
	}
}

func TestLCOVDemangledNames(t *testing.T) {
	long := strings.Repeat("Box<", 200)
	report, err := ReadLCOV([]byte("SF:a.cc\nFN:3,geo::area(int, int)\nFN:9,12,geo::scale(Shape&, 2)\nFN:20,"+long+"\n"+
		"FNDA:1,geo::area(int, int)\nFNDA:0,geo::scale(Shape&, 2)\nFNDA:4,"+long+"\nDA:3,1\nend_of_record\n"), "")
	if err != nil {
		t.Fatal(err)
	}
	f := report.Files["a.cc"].Functions
	if len(f) != 2 || f["geo::area(int, int)"] != (FunctionHit{3, true}) || f["geo::scale(Shape&, 2)"] != (FunctionHit{9, false}) || report.Skipped != 1 {
		t.Fatal(f, report.Skipped)
	}
}

func TestLCOVPortableEvidence(t *testing.T) {
	s := fixture()
	read := func(coverage string) Record {
		data := nativeArchive(t, map[string][]byte{"firmware.json": raw(t, s), "coverage.info": []byte(coverage)})
		r, err := Read(context.Background(), data, Options{Repository: s.Build.Repository})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	a := read("SF:main.c\nDA:2,1\nend_of_record")
	b := read("SF:main.c\nDA:2,0\nend_of_record")
	if a.ID == b.ID || !a.Execution.Files["main.c"].Lines[2] || b.Execution.Files["main.c"].Lines[2] {
		t.Fatal("coverage cache identity or counts lost")
	}
	if r := read("invalid"); r.Execution != nil || !strings.Contains(strings.Join(r.Limits, " "), "LCOV") || len(r.Regions) == 0 {
		t.Fatal("bad coverage should preserve other evidence")
	}
}

func TestLLVMTrace(t *testing.T) {
	input := []byte("SF:/build/workspace/counter.c\nFN:1,counter.c:count\nFNDA:1,counter.c:count\nBRDA:1,0,0,2\nBRDA:1,0,1,0\nBRDA:1,0,2,-\nDA:1,1\nend_of_record\n" +
		"SF:counter.c\nBRDA:1,0,0,0\nBRDA:1,0,2,1\nend_of_record\n" +
		"SF:/build/workspace-copy/counter.c\nBRDA:1,0,1,1\nend_of_record\n")
	report, err := ReadLCOV(input, "/build/workspace/")
	if err != nil {
		t.Fatal(err)
	}
	f := report.Files["counter.c"]
	if !f.Functions["count"].Hit || f.Branches[1] != (BranchHits{Hit: 2, Total: 3}) || report.Skipped != 1 {
		t.Fatal(report, f)
	}
	if _, err := ReadLCOV(input, "/build/../workspace"); err == nil {
		t.Fatal("ambiguous root")
	}
}
