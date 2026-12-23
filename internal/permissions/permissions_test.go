package permissions

import (
	"reflect"
	"strings"
	"testing"
)

func compare(t *testing.T, path, a, b string) []Change {
	t.Helper()
	read := func(value string) Snapshot {
		if value == "" {
			return Snapshot{}
		}
		s, ok := Detect(path).Read([]byte(value))
		if !ok {
			t.Fatalf("cannot read %s", path)
		}
		return s
	}
	return Compare(read(a), read(b))
}

func TestIAM(t *testing.T) {
	base := `{"Statement":[{"Sid":"Read","Effect":"Allow","Action":["s3:GetObject","s3:ListBucket"],"Resource":"*"}]}`
	reordered := `{"Statement":{"Effect":"Allow","Resource":["*"],"Action":["s3:ListBucket","s3:GetObject"]}}`
	if changes := compare(t, "arbitrary.json", base, reordered); len(changes) != 0 {
		t.Fatal(changes)
	}
	changed := strings.Replace(base, "s3:GetObject", "s3:*", 1)
	deny := `{"Effect":"Deny","Resource":"*","Action":"s3:DeleteObject"}`
	one := `{"Statement":` + deny + `}`
	two := `{"Statement":[` + deny + `,{"Effect":"Allow","Resource":"bucket","Action":"s3:GetObject"}]}`
	conditional := strings.Replace(base, `"Resource"`, `"Condition":{"Bool":{"aws:SecureTransport":"true"}},"Resource"`, 1)
	for _, tc := range []struct {
		a, b, title string
		high        bool
	}{
		{base, changed, "Wildcard allow introduced", true},
		{conditional, base, "Allow condition removed", true},
		{base, strings.Replace(base, `"Resource"`, `"Principal":{"AWS":"*"},"Resource"`, 1), "Wildcard principal", true},
		{one, "", "Explicit deny removed", true},
		{one, strings.Replace(one, "Deny", "Allow", 1), "Explicit deny removed", true},
		{strings.Replace(one, "Deny", "Allow", 1), one, "Allow changed to a deny", false},
		{one, two, "Allow added", false},
		{two, one, "Allow removed", false},
		{base, "", "Allow removed", false},
	} {
		changes := compare(t, "policy.json", tc.a, tc.b)
		if len(changes) != 1 || changes[0].High != tc.high || !strings.Contains(changes[0].Title, tc.title) {
			t.Errorf("%s: %+v", tc.title, changes)
		}
	}
}

func TestFirebase(t *testing.T) {
	base := `rules_version = '2';
service cloud.firestore {
 match /databases/{database}/documents {
  // allow read: if true;
  match /users/{uid} {
   allow read, write: if request.auth != null && request.auth.uid == uid;
  }
 }
}`
	head := strings.Replace(base, "request.auth != null && request.auth.uid == uid", "true", 1)
	changed := compare(t, "db.rules", base, head)
	if len(changed) != 2 {
		t.Fatal(changed)
	}
	for _, c := range changed {
		if !c.High || c.After.Line != 6 || !strings.Contains(c.Title, "/databases/{database}/documents/users/{uid}") || len(c.Cases) != 3 || c.Cases[0].Before != "No grant" || c.Cases[1].After != "Allows" || c.Cases[2].Before != "Allows" {
			t.Fatal(c)
		}
	}
	unknown := compare(t, "db.rules", base, strings.Replace(base, "request.auth.uid == uid", "isManager()", 1))
	if len(unknown) != 2 || unknown[0].Cases != nil || unknown[0].High || !strings.Contains(unknown[0].Detail, "unknown") {
		t.Fatal(unknown)
	}
	rt := compare(t, "database.rules.json", `{"rules":{"users":{"$uid":{".read":"auth.uid == $uid"}}}}`, `{"rules":{"users":{"$uid":{".read":"auth != null"}}}}`)
	if len(rt) != 1 || !rt[0].High || rt[0].Cases[1].After != "Allows" {
		t.Fatal(rt)
	}
	storageRules := `service firebase.storage { match /b/{bucket}/o { match /{allPaths=**} {allow write: if true;} } }`
	if c := compare(t, "storage.rules", "", storageRules); len(c) != 1 || c[0].Platform != storage || !c[0].High {
		t.Fatal(c)
	}
}

func TestFirebaseOperations(t *testing.T) {
	rules := func(allow string) string {
		return "service cloud.firestore {\n match /databases/{database}/documents/users/{uid} {\n  " + allow + "\n }\n}"
	}
	for _, tc := range []struct{ a, b, titles string }{
		// read and write are names for groups of operations.
		{"allow read: if isOwner();", "allow get, list: if isOwner();", ""},
		{"allow write: if request.auth != null;", "allow create, update: if request.auth != null;", "Rule removed · delete"},
		{"allow read: if request.auth != null;", "allow list: if request.auth != null; allow get: if true;", "Unconditional allow · get"},
		{"allow get: if isOwner(); allow list: if true;", "allow get: if isOwner(); allow read: if true;", "Unconditional allow · get"},
		{"allow get: if isOwner(); allow list: if isMember();", "allow get: if isOwner(); allow read: if isMember();", "Review condition · get"},
		// Repeated rules add up, in any order.
		{"allow read: if isOwner(); allow read: if isOpen();", "allow read: if isOpen(); allow read: if isOwner();", ""},
		{"allow read, write: if isOwner();", "allow read, write: if isOwner(); allow read: if true;", "Unconditional allow · read"},
		// A rule without a condition always allows.
		{"allow read: if true;", "allow read;", ""},
		{"allow read: if false;", "allow read;", "Unconditional allow · read"},
		// Either side of the comparison may come first.
		{"allow read: if uid == request.auth.uid;", "allow read: if request.auth != null;", "UID check removed · read"},
	} {
		var titles []string
		for _, c := range compare(t, "db.rules", rules(tc.a), rules(tc.b)) {
			titles = append(titles, strings.TrimSuffix(c.Title, " /databases/{database}/documents/users/{uid}"))
			if c.High != !strings.HasPrefix(c.Title, "R") {
				t.Errorf("%s to %s: %+v", tc.a, tc.b, c)
			}
		}
		if got := strings.Join(titles, ", "); got != tc.titles {
			t.Errorf("%s to %s: got %q, want %q", tc.a, tc.b, got, tc.titles)
		}
	}
	added := compare(t, "db.rules", "", rules("allow read: if request.auth.uid in resource.data.members && resource.data.kind is string;"))
	if want := "if request.auth.uid in resource.data.members && resource.data.kind is string"; len(added) != 1 || added[0].After.Value != want {
		t.Fatal(added)
	}
	strict := compare(t, "database.rules.json", `{"rules":{"users":{"$uid":{".read":"auth !== null && auth.uid === $uid"}}}}`, `{"rules":{"users":{"$uid":{".read":"auth !== null"}}}}`)
	if len(strict) != 1 || !strings.HasPrefix(strict[0].Title, "UID check removed") || !strict[0].High {
		t.Fatal(strict)
	}
	if s, ok := Detect("99-usb.rules").Read([]byte(`SUBSYSTEM=="usb", MODE="0666"`)); !ok || s.Platform != "" {
		t.Fatal("rules of another tool", s)
	}
}

func TestWorkflow(t *testing.T) {
	a := `name: Test
permissions: read-all
jobs:
  build:
    permissions:
      contents: read
      issues: none
    steps:
      - run: |
          permissions: write-all
  deploy:
    permissions: {}
`
	b := strings.Replace(a, "contents: read", "contents: write # upload", 1)
	path := ".github/workflows/deploy.yml"
	edits := compare(t, path, a, b)
	if len(edits) != 1 || !edits[0].High || edits[0].Title != "Job build requests contents: write" || edits[0].Before.Value != "contents: read" {
		t.Fatal(edits)
	}
	inline := strings.Replace(a, "permissions:\n      contents: read\n      issues: none", "permissions: {issues: none, contents: read}", 1)
	if c := compare(t, path, a, inline); len(c) != 0 {
		t.Fatal(c)
	}
	if c := compare(t, path, "", a); len(c) != 3 || c[0].High || c[1].High || c[2].High {
		t.Fatal(c)
	}
	// One job split in two: the write access moved to a new job, and the old job is gone.
	split := "jobs:\n  label:\n    permissions:\n      issues: write\n"
	apart := "jobs:\n  evaluate:\n    permissions:\n      issues: read\n  apply:\n    permissions:\n      issues: write\n"
	titles := map[string]bool{}
	for _, c := range compare(t, path, split, apart) {
		titles[c.Title] = c.High
	}
	if want := map[string]bool{"Job apply added, requests issues: write": true, "Job evaluate added": false, "Job label removed": false}; !reflect.DeepEqual(titles, want) {
		t.Fatal(titles)
	}
}

func TestManifests(t *testing.T) {
	manifest := `<manifest xmlns:a="http://schemas.android.com/apk/res/android"><uses-permission a:name="android.permission.CAMERA"/></manifest>`
	plist := func(v string) string { return `<?xml version="1.0"?><plist><dict>` + v + `</dict></plist>` }
	for _, tc := range []struct{ path, data, label string }{
		{"app/src/main/AndroidManifest.xml", manifest, "android.permission.CAMERA"},
		{"app/App.entitlements", plist("<key>com.apple.security.network.client</key><true/>"), "network.client"},
		{"Info.plist", plist("<key>NSCameraUsageDescription</key><string>Use camera</string><key>CFBundleName</key><string>Foo</string>"), "NSCameraUsageDescription"},
		{"extension/manifest.json", `{"manifest_version":3,"host_permissions":["<all_urls>"]}`, "<all_urls>"},
	} {
		edits := compare(t, tc.path, "", tc.data)
		if len(edits) != 1 || !strings.Contains(edits[0].Title, tc.label) || edits[0].High != (tc.label == "<all_urls>") {
			t.Error(edits)
		}
	}
}

func TestUnsupportedAndUnrelated(t *testing.T) {
	for path, data := range map[string]string{
		"policy.json":               `{"Statement":{"Effect":"Allow","Action":"*","NotResource":"test"}}`,
		"broken.json":               `{"Statement":`,
		"duplicate.json":            `{"Statement":[],"Statement":[]}`,
		"firestore.rules":           "service cloud.firestore { match /docs/{id} { allow read: if true;",
		".github/workflows/ci.yaml": "permissions: *default",
		"AndroidManifest.xml":       "<manifest>",
		"App.entitlements":          strings.Repeat("x", MaxBytes+1),
	} {
		if _, ok := Detect(path).Read([]byte(data)); ok {
			t.Errorf("%s should be incomplete", path)
		}
	}
	if len(compare(t, "package.json", "", `{"permissions":["tabs"]}`)) != 0 || len(compare(t, "docs/ci.yml", "", "permissions: write-all")) != 0 {
		t.Fatal("unrelated manifests")
	}
}
