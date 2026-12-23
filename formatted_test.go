package main

import (
	"strings"
	"testing"
)

func TestJSONSummaryPreservesPrecisionOrderAndMissingValues(t *testing.T) {
	f := &FileDiff{Path: "settings.json", Ext: "json", Status: "M"}
	budget := 100000
	loadFormattedPreview(f, []byte(`{"same":1,"id":9007199254740992,"null":null,"list":[1,2],"a/b":true}`), []byte(`{"list":[2,1],"id":9007199254740993,"same":1,"a/b":false}`), &budget)
	p := f.Formatted
	if p.Note != "" || len(p.Rows) != 5 {
		t.Fatalf("unexpected summary: %+v", p)
	}
	rows := map[string]SummaryRow{}
	for _, r := range p.Rows {
		rows[r.Path] = r
	}
	if *rows["/id"].After != "9007199254740993" || *rows["/null"].Before != "null" || rows["/null"].After != nil || *rows["/a~1b"].After != "false" {
		t.Fatal("precision, null, or escaped key lost")
	}
	budget = 100000
	loadFormattedPreview(f, []byte(`{"b":2,"a":1}`), []byte("{\n\"a\":1,\"b\":2}"), &budget)
	if len(f.Formatted.Rows) != 0 {
		t.Fatal("formatting/key order should not create JSON value changes")
	}
	budget = 100000
	loadFormattedPreview(f, []byte(`{"a":1}`), []byte(`{"a":`), &budget)
	if !strings.Contains(f.Formatted.Note, "invalid JSON") {
		t.Fatal("invalid JSON needs a readable fallback")
	}
	budget = 100000
	loadFormattedPreview(f, []byte(`{"check":"tsc"}`), []byte("\xef\xbb\xbf{\"check\":\"tsc && eslint <src>\"}"), &budget)
	if rows := f.Formatted.Rows; len(rows) != 1 || *rows[0].After != `"tsc && eslint <src>"` {
		t.Fatalf("a byte order mark, or characters HTML escapes: %+v", f.Formatted)
	}
}
func TestDependencySummaries(t *testing.T) {
	for _, tc := range []struct{ path, source, pkg, version string }{
		{"package-lock.json", `{"packages":{"":{},"node_modules/@scope/name":{"version":"2.1.0"}}}`, "@scope/name", "2.1.0"},
		{"package-lock.json", `{"dependencies":{"name":{"version":"2.1.0"}}}`, "name", "2.1.0"},
		{"composer.lock", `{"packages":[{"name":"scope/name","version":"2.1.0"}],"packages-dev":[]}`, "scope/name", "2.1.0"},
		{"Package.resolved", `{"pins":[{"identity":"name","state":{"version":"2.1.0","revision":"sha"}}],"version":2}`, "name", "2.1.0"},
		{"yarn.lock", "# yarn lockfile v1\n\"@scope/name@^2.0.0\":\n  version \"2.1.0\"\n", "@scope/name", "2.1.0"},
		{"yarn.lock", "__metadata:\n  version: 8\n\"name@npm:^2.0.0\":\n  version: 2.1.0\n", "name", "2.1.0"},
		{"pnpm-lock.yaml", "lockfileVersion: '9.0'\npackages:\n  '@scope/name@2.1.0':\n    resolution: {}\nsnapshots:\n  '@scope/name@2.1.0': {}\n", "@scope/name", "2.1.0"},
		{"pnpm-lock.yaml", "lockfileVersion: 5.4\npackages:\n  /name/2.1.0:\n    resolution: {}\n", "name", "2.1.0"},
		{"pnpm-lock.yaml", "lockfileVersion: 5.4\npackages:\n  /@scope/my_name/2.1.0_peer@3.0.0:\n    resolution: {}\n", "@scope/my_name", "2.1.0"},
		{"pnpm-lock.yaml", "lockfileVersion: '9.0'\npackages:\n  'my_name@2.1.0(peer@3.0.0)':\n    resolution: {}\n", "my_name", "2.1.0"},
		{"Cargo.lock", "version = 4\n[[package]]\nname = \"name\"\nversion = \"2.1.0\"\n", "name", "2.1.0"},
		{"poetry.lock", "[[package]]\nname = \"name\"\nversion = \"2.1.0\"\n", "name", "2.1.0"},
		{"uv.lock", "version = 1\n[[package]]\nname = \"name\"\nversion = \"2.1.0\"\n", "name", "2.1.0"},
	} {
		t.Run(tc.path+tc.pkg, func(t *testing.T) {
			got, err := lockPackages(tc.path, []byte(tc.source))
			if err != nil || len(got) != 1 || got[tc.pkg] != tc.version {
				t.Fatalf("got %v, %v", got, err)
			}
		})
	}
}
