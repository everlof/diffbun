package main

import (
	"encoding/json"
	"fmt"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestParallelScoringMatchesSerial(t *testing.T) {
	makeFiles := func() []*FileDiff {
		files := []*FileDiff{}
		for i := 0; i < 80; i++ {
			f := &FileDiff{Path: fmt.Sprintf("src/auth/File%d.kt", i), Kind: "source", Lang: "kotlin"}
			h := &Hunk{}
			for j := 0; j < 20; j++ {
				h.Lines = append(h.Lines, &Line{T: 1 + i%2, Text: fmt.Sprintf("if (id == %d) return cache[value%d]!!", j, i%4)})
			}
			f.Hunks = []*Hunk{h}
			files = append(files, f)
		}
		return files
	}
	serial, parallel := makeFiles(), makeFiles()
	previous := runtime.GOMAXPROCS(1)
	defer runtime.GOMAXPROCS(previous)
	ScoreHeuristics(serial)
	runtime.GOMAXPROCS(4)
	ScoreHeuristics(parallel)
	if !reflect.DeepEqual(serial, parallel) {
		t.Fatal("parallel scoring changed the result")
	}
}

// Expected values are golden outputs of the original Python scoring implementation.
func TestHeuristicGoldenScores(t *testing.T) {
	var cases []struct {
		Path, Text string
		T, H, Risk int
		Reasons    []int
		Summary    string
	}
	if err := json.Unmarshal([]byte(scoreGolden), &cases); err != nil {
		t.Fatal(err)
	}
	for _, tc := range cases {
		t.Run(tc.Path+"/"+tc.Text, func(t *testing.T) {
			line := &Line{T: tc.T, Text: tc.Text}
			f := &FileDiff{Path: tc.Path, Hunks: []*Hunk{{Lines: []*Line{line}}}}
			f.Lang, f.Ext = LangOf(f.Path)
			f.Kind = KindOf(f.Path, f.Lang, f.Ext)
			ScoreHeuristics([]*FileDiff{f})
			if line.H == nil || *line.H != tc.H || !reflect.DeepEqual(line.Reasons, tc.Reasons) || f.HRisk != tc.Risk || f.HSum != tc.Summary {
				t.Fatalf("got score %v reasons %v risk %d summary %q; want %d %v %d %q", line.H, line.Reasons, f.HRisk, f.HSum, tc.H, tc.Reasons, tc.Risk, tc.Summary)
			}
		})
	}
}

func TestMovedAndWhitespaceScores(t *testing.T) {
	files := ParseDiff(kotlinPatch, nil)
	for _, f := range files {
		f.Lang, f.Ext = LangOf(f.Path)
		f.Kind = KindOf(f.Path, f.Lang, f.Ext)
	}
	ScoreHeuristics(files)
	for _, line := range files[0].Changed() {
		if line.Text == "    val x  = 1" || line.Text == "    val x = 1" {
			if *line.H != 1 || !reflect.DeepEqual(line.Reasons, []int{16}) {
				t.Fatal("whitespace pair not recognized")
			}
		}
	}
	moved := "    val endpoint = if (debug) \"https://staging\" else \"https://example.com\""
	old, new := &Line{T: 2, Text: moved}, &Line{T: 1, Text: moved}
	a, b := &FileDiff{Path: "a.kt", Kind: "source", Lang: "kotlin", Hunks: []*Hunk{{Lines: []*Line{old}}}}, &FileDiff{Path: "b.kt", Kind: "source", Lang: "kotlin", Hunks: []*Hunk{{Lines: []*Line{new}}}}
	ScoreHeuristics([]*FileDiff{a, b})
	for _, line := range []*Line{old, new} {
		if *line.H != 10 || !reflect.DeepEqual(line.Reasons, []int{15}) {
			t.Fatal("moved line not recognized")
		}
	}
	movedEdited := func(before, after string) (*Line, *Line) {
		old, new := &Line{T: 2, Text: before}, &Line{T: 1, Text: after}
		a, b := &FileDiff{Path: "a.kt", Kind: "source", Lang: "kotlin", Hunks: []*Hunk{{Lines: []*Line{old}}}}, &FileDiff{Path: "b.kt", Kind: "source", Lang: "kotlin", Hunks: []*Hunk{{Lines: []*Line{new}}}}
		ScoreHeuristics([]*FileDiff{a, b})
		if old.Detail.Move == nil || !old.Detail.Move.Edited {
			t.Fatalf("%q and %q not paired as a move with edits", before, after)
		}
		return old, new
	}
	old, new = movedEdited(moved, strings.Replace(moved, "example.com", "example.org", 1))
	for _, line := range []*Line{old, new} {
		if *line.H < 55 || !slices.Contains(line.Reasons, 24) {
			t.Fatalf("code moved with edits scored %d %v, want at least 55", *line.H, line.Reasons)
		}
	}
	old, new = movedEdited("import androidx.lifecycle.Lifecycle", "import androidx.lifecycle.lifecycleScope")
	for _, line := range []*Line{old, new} {
		if *line.H != 3 || !reflect.DeepEqual(line.Reasons, []int{18}) {
			t.Fatalf("import moved with edits scored %d %v, want 3 [18]", *line.H, line.Reasons)
		}
	}
}

func scoreLine(path, text string) (int, []int) {
	line := &Line{T: 1, Text: text}
	f := &FileDiff{Path: path, Hunks: []*Hunk{{Lines: []*Line{line}}}}
	f.Lang, f.Ext = LangOf(f.Path)
	f.Kind = KindOf(f.Path, f.Lang, f.Ext)
	ScoreHeuristics([]*FileDiff{f})
	return *line.H, line.Reasons
}

func TestCommentsAndImportsAreTold(t *testing.T) {
	const comment, imported = 17, 18
	for _, tc := range []struct {
		path, text string
		reason     int // 0 for code
	}{
		{"src/store.go", "*p = compute(input)", 0},
		{"src/store.go", "**p = next", 0},
		{"src/lib.rs", "*count += 1;", 0},
		{"src/tree.ts", "*[Symbol.iterator]() {", 0},
		{"src/Repo.kt", "* looks it up", comment},
		{"src/Repo.kt", "*/", comment},
		{"src/View.tsx", "{/* The header */}", comment},
		{"src/View.tsx", "{/* The name */ user.name}", 0},
		{"src/Cart.vue", "// Adds up the rows", comment},
		{"src/Store.cs", "using System.Text;", imported},
		{"src/Store.cs", "using Json = System.Text.Json;", imported},
		{"src/Store.cs", "using var stream = File.OpenRead(path);", 0},
		{"src/Store.cs", "using (var stream = Open(path))", 0},
		{"src/Cart.php", "use App\\Models\\Cart;", imported},
		{"src/Cart.php", "use function App\\total;", imported},
		{"src/lib.rs", "use crate::cart::*;", imported},
		{"src/lib.rs", "use std::io::Result as IoResult;", imported},
		{"src/theme.scss", "@use 'colors';", imported},
		{"lib/cart.rb", "require_relative 'item'", imported},
		{"src/read.js", "const { readFile } = require('fs')", imported},
	} {
		score, reasons := scoreLine(tc.path, tc.text)
		if tc.reason == 0 && (slices.Contains(reasons, comment) || slices.Contains(reasons, imported)) || tc.reason != 0 && !reflect.DeepEqual(reasons, []int{tc.reason}) {
			t.Errorf("%s %q scored %d %v, want reason %d", tc.path, tc.text, score, reasons, tc.reason)
		}
	}
}

func TestPermissionAccessScores(t *testing.T) {
	score := scoreLine
	// Asking for or checking a permission counts for more than naming one.
	mention, _ := score("src/Camera.kt", "helper: PermissionHelper,")
	for _, text := range []string{
		"requestPermissions(arrayOf(Manifest.permission.CAMERA), 1)",
		"setOf(Manifest.permission.READ_CONTACTS)",
		"ContextCompat.checkSelfPermission(context, Manifest.permission.CAMERA) == PackageManager.PERMISSION_GRANTED",
	} {
		if got, _ := score("src/Camera.kt", text); got < mention+15 {
			t.Errorf("%q scored %d, a mention of a permission %d", text, got, mention)
		}
	}
	// Access without the word reaches the default focus threshold of 40.
	for _, tc := range []struct{ path, text string }{
		{"src/Listener.kt", "startActivity(Intent(Settings.ACTION_NOTIFICATION_LISTENER_SETTINGS))"},
		{"src/Listener.kt", "return access.requestNotificationAccess()"},
		{"src/Status.kt", "val hasCameraAccess: Boolean = true,"},
		{"src/Location.swift", "manager.requestWhenInUseAuthorization()"},
		{"src/Contacts.swift", "store.requestAccess(for: .contacts) { granted, _ in"},
		{"src/Tracking.swift", "let status = ATTrackingManager.trackingAuthorizationStatus"},
		{"src/Settings.swift", "let url = URL(string: UIApplication.openSettingsURLString)"},
	} {
		if got, reasons := score(tc.path, tc.text); got < 40 || !slices.Contains(reasons, 7) {
			t.Errorf("%q scored %d %v, want security & privacy at 40 or more", tc.text, got, reasons)
		}
	}
	for _, text := range []string{"view.requestAccessibilityFocus()", "label.isAccessibilityElement = true"} {
		if _, reasons := score("src/View.kt", text); slices.Contains(reasons, 7) {
			t.Errorf("%q counted as access", text)
		}
	}
	// A string resource's name is its copy's, not the line's.
	for _, pair := range [][2]string{
		{"Text(stringResource(R.string.camera_permission_title))", "Text(stringResource(R.string.camera_title))"},
		{"Issue.Contacts -> Res.string.contacts_permission_required", "Issue.Contacts -> Res.string.contacts_required"},
		{"title = MR.strings.privacy_title.desc()", "title = MR.strings.intro_title.desc()"},
	} {
		got, reasons := score("src/Copy.kt", pair[0])
		want, wantReasons := score("src/Copy.kt", pair[1])
		if got != want || !reflect.DeepEqual(reasons, wantReasons) {
			t.Errorf("%q scored %d %v, like %q should: %d %v", pair[0], got, reasons, pair[1], want, wantReasons)
		}
	}
}

const scoreGolden = `[
  {"path":"src/Repo.kt","text":"if (id.isEmpty() || cache[id] == null) return null","t":1,"h":67,"reasons":[0,1,4],"risk":62,"summary":"control flow ×1 · condition ×1 · state & persistence ×1"},
  {"path":"src/Repo.kt","text":"if (id.isEmpty() || cache[id] == null) return null","t":2,"h":73,"reasons":[0,1,4,12],"risk":67,"summary":"control flow ×1 · condition ×1 · state & persistence ×1 · removed logic ×1"},
  {"path":"src/Repo.kt","text":"return cache[id]!!","t":1,"h":63,"reasons":[0,4,5],"risk":58,"summary":"control flow ×1 · state & persistence ×1 · null safety ×1"},
  {"path":"src/Repo.kt","text":"return cache[id]!!","t":2,"h":69,"reasons":[0,4,5,12],"risk":63,"summary":"control flow ×1 · state & persistence ×1 · null safety ×1 · removed logic ×1"},
  {"path":"src/Repo.kt","text":"import a.New","t":1,"h":3,"reasons":[18],"risk":4,"summary":""},
  {"path":"src/Repo.kt","text":"import a.New","t":2,"h":3,"reasons":[18],"risk":4,"summary":""},
  {"path":"src/Repo.kt","text":"// looks it up","t":1,"h":4,"reasons":[17],"risk":5,"summary":""},
  {"path":"src/Repo.kt","text":"// looks it up","t":2,"h":4,"reasons":[17],"risk":5,"summary":""},
  {"path":"src/Repo.kt","text":"// TODO protect the cache","t":1,"h":26,"reasons":[13],"risk":25,"summary":""},
  {"path":"src/Repo.kt","text":"// TODO protect the cache","t":2,"h":32,"reasons":[13,12],"risk":30,"summary":""},
  {"path":"src/Repo.kt","text":"}","t":1,"h":2,"reasons":null,"risk":3,"summary":""},
  {"path":"src/Repo.kt","text":"}","t":2,"h":2,"reasons":null,"risk":3,"summary":""},
  {"path":"src/Repo.kt","text":"","t":1,"h":0,"reasons":[16],"risk":1,"summary":""},
  {"path":"src/Repo.kt","text":"","t":2,"h":0,"reasons":[16],"risk":1,"summary":""},
  {"path":"src/Repo.kt","text":"fun load(id: String) = cache[id]","t":1,"h":48,"reasons":[4,9],"risk":44,"summary":"state & persistence ×1 · signature ×1"},
  {"path":"src/Repo.kt","text":"fun load(id: String) = cache[id]","t":2,"h":54,"reasons":[4,9,12],"risk":50,"summary":"state & persistence ×1 · signature ×1 · removed logic ×1"},
  {"path":"src/auth/Token.kt","text":"fun load(id: String) = cache[id]","t":1,"h":54,"reasons":[4,9],"risk":50,"summary":"state & persistence ×1 · signature ×1"},
  {"path":"src/auth/Token.kt","text":"fun load(id: String) = cache[id]","t":2,"h":60,"reasons":[4,9,12],"risk":55,"summary":"state & persistence ×1 · signature ×1 · removed logic ×1"},
  {"path":"src/database/Repo.kt","text":"fun load(id: String) = cache[id]","t":1,"h":52,"reasons":[4,9],"risk":48,"summary":"state & persistence ×1 · signature ×1"},
  {"path":"src/database/Repo.kt","text":"fun load(id: String) = cache[id]","t":2,"h":58,"reasons":[4,9,12],"risk":54,"summary":"state & persistence ×1 · signature ×1 · removed logic ×1"},
  {"path":"src/preview/Repo.kt","text":"fun load(id: String) = cache[id]","t":1,"h":40,"reasons":[4,9],"risk":37,"summary":"state & persistence ×1 · signature ×1"},
  {"path":"src/preview/Repo.kt","text":"fun load(id: String) = cache[id]","t":2,"h":46,"reasons":[4,9,12],"risk":43,"summary":"state & persistence ×1 · signature ×1 · removed logic ×1"},
  {"path":"src/test/RepoTest.kt","text":"fun check() { if (id.isEmpty() || cache[id] == null) return }","t":1,"h":39,"reasons":[0,1,2,4,9,23],"risk":35,"summary":"control flow ×1 · condition ×1 · error handling ×1 · state & persistence ×1"},
  {"path":"src/test/RepoTest.kt","text":"fun check() { if (id.isEmpty() || cache[id] == null) return }","t":2,"h":45,"reasons":[0,1,2,4,9,23,12],"risk":40,"summary":"control flow ×1 · condition ×1 · error handling ×1 · state & persistence ×1"},
  {"path":"src/Repo.kt","text":"fun check() { if (id.isEmpty() || cache[id] == null) return }","t":1,"h":76,"reasons":[0,1,2,4,9],"risk":70,"summary":"control flow ×1 · condition ×1 · error handling ×1 · state & persistence ×1"},
  {"path":"src/Repo.kt","text":"fun check() { if (id.isEmpty() || cache[id] == null) return }","t":2,"h":82,"reasons":[0,1,2,4,9,12],"risk":75,"summary":"control flow ×1 · condition ×1 · error handling ×1 · state & persistence ×1"},
  {"path":"src/Repo.kt","text":"@Inject","t":1,"h":52,"reasons":[7,10],"risk":48,"summary":"security & privacy ×1 · wiring ×1"},
  {"path":"src/Repo.kt","text":"@Inject","t":2,"h":58,"reasons":[7,10,12],"risk":54,"summary":"security & privacy ×1 · wiring ×1 · removed logic ×1"},
  {"path":"src/Repo.kt","text":"@Deprecated(\"old\")","t":1,"h":12,"reasons":null,"risk":12,"summary":""},
  {"path":"src/Repo.kt","text":"@Deprecated(\"old\")","t":2,"h":12,"reasons":null,"risk":12,"summary":""},
  {"path":"src/Repo.kt","text":"val label = \"copy\"","t":1,"h":26,"reasons":null,"risk":25,"summary":""},
  {"path":"src/Repo.kt","text":"val label = \"copy\"","t":2,"h":32,"reasons":[12],"risk":30,"summary":""},
  {"path":"src/Repo.kt","text":"Modifier.padding(12.dp).size(32.dp)","t":1,"h":28,"reasons":[6,20],"risk":26,"summary":""},
  {"path":"src/Repo.kt","text":"Modifier.padding(12.dp).size(32.dp)","t":2,"h":34,"reasons":[6,20,12],"risk":32,"summary":""},
  {"path":"src/Repo.kt","text":"logger.warn(\"oh\")","t":1,"h":10,"reasons":[19],"risk":10,"summary":""},
  {"path":"src/Repo.kt","text":"logger.warn(\"oh\")","t":2,"h":10,"reasons":[19],"risk":10,"summary":""},
  {"path":"src/Repo.kt","text":"launch { await saveToken(200) }","t":1,"h":68,"reasons":[3,4,6],"risk":62,"summary":"concurrency ×1 · state & persistence ×1 · timing & numbers ×1"},
  {"path":"src/Repo.kt","text":"launch { await saveToken(200) }","t":2,"h":74,"reasons":[3,4,6,12],"risk":68,"summary":"concurrency ×1 · state & persistence ×1 · timing & numbers ×1 · removed logic ×1"},
  {"path":"src/View.swift","text":"let text = foo!.name","t":1,"h":40,"reasons":[5],"risk":37,"summary":"null safety ×1"},
  {"path":"src/View.swift","text":"let text = foo!.name","t":2,"h":46,"reasons":[5,12],"risk":43,"summary":"null safety ×1 · removed logic ×1"},
  {"path":"src/View.swift","text":"let text = foo!","t":1,"h":40,"reasons":[5],"risk":37,"summary":"null safety ×1"},
  {"path":"src/View.swift","text":"let text = foo!","t":2,"h":46,"reasons":[5,12],"risk":43,"summary":"null safety ×1 · removed logic ×1"},
  {"path":"src/View.swift","text":"let text = foo!=bar","t":1,"h":36,"reasons":[1],"risk":34,"summary":"condition ×1"},
  {"path":"src/View.swift","text":"let text = foo!=bar","t":2,"h":42,"reasons":[1,12],"risk":39,"summary":"condition ×1 · removed logic ×1"},
  {"path":"src/View.swift","text":"let text = foo!+bar","t":1,"h":26,"reasons":null,"risk":25,"summary":""},
  {"path":"src/View.swift","text":"let text = foo!+bar","t":2,"h":32,"reasons":[12],"risk":30,"summary":""},
  {"path":"src/Repo.kt","text":"val limit = 100","t":1,"h":36,"reasons":[6],"risk":34,"summary":"timing & numbers ×1"},
  {"path":"src/Repo.kt","text":"val limit = 100","t":2,"h":42,"reasons":[6,12],"risk":39,"summary":"timing & numbers ×1 · removed logic ×1"},
  {"path":"src/Repo.kt","text":"val limit = .100","t":1,"h":26,"reasons":null,"risk":25,"summary":""},
  {"path":"src/Repo.kt","text":"val limit = .100","t":2,"h":32,"reasons":[12],"risk":30,"summary":""},
  {"path":"src/Repo.kt","text":"val limit = #100","t":1,"h":26,"reasons":null,"risk":25,"summary":""},
  {"path":"src/Repo.kt","text":"val limit = #100","t":2,"h":32,"reasons":[12],"risk":30,"summary":""},
  {"path":"src/Repo.kt","text":"val limit = abc100","t":1,"h":26,"reasons":null,"risk":25,"summary":""},
  {"path":"src/Repo.kt","text":"val limit = abc100","t":2,"h":32,"reasons":[12],"risk":30,"summary":""},
  {"path":"src/Repo.kt","text":"val limit = 00","t":1,"h":36,"reasons":[6],"risk":34,"summary":"timing & numbers ×1"},
  {"path":"src/Repo.kt","text":"val limit = 00","t":2,"h":42,"reasons":[6,12],"risk":39,"summary":"timing & numbers ×1 · removed logic ×1"},
  {"path":"src/Repo.kt","text":"éawait = 100","t":1,"h":36,"reasons":[6],"risk":34,"summary":"timing & numbers ×1"},
  {"path":"src/Repo.kt","text":"éawait = 100","t":2,"h":42,"reasons":[6,12],"risk":39,"summary":"timing & numbers ×1 · removed logic ×1"},
  {"path":"src/Repo.kt","text":"awaité = 100","t":1,"h":36,"reasons":[6],"risk":34,"summary":"timing & numbers ×1"},
  {"path":"src/Repo.kt","text":"awaité = 100","t":2,"h":42,"reasons":[6,12],"risk":39,"summary":"timing & numbers ×1 · removed logic ×1"},
  {"path":"build.gradle.kts","text":"implementation(libs.kotlin.stdlib)","t":1,"h":38,"reasons":[14],"risk":36,"summary":"config ×1"},
  {"path":"build.gradle.kts","text":"implementation(libs.kotlin.stdlib)","t":2,"h":44,"reasons":[14,12],"risk":41,"summary":"config ×1 · removed logic ×1"},
  {"path":"build.gradle.kts","text":"android { minSdk = 26; targetSdk = 35 }","t":1,"h":41,"reasons":[14],"risk":38,"summary":"config ×1"},
  {"path":"build.gradle.kts","text":"android { minSdk = 26; targetSdk = 35 }","t":2,"h":47,"reasons":[14,12],"risk":44,"summary":"config ×1 · removed logic ×1"},
  {"path":"build.gradle.kts","text":"versionCode = 100","t":1,"h":49,"reasons":[14],"risk":45,"summary":"config ×1"},
  {"path":"build.gradle.kts","text":"versionCode = 100","t":2,"h":55,"reasons":[14,12],"risk":51,"summary":"config ×1 · removed logic ×1"},
  {"path":"AndroidManifest.xml","text":"<uses-permission android:name=\"android.permission.CAMERA\" />","t":1,"h":46,"reasons":[7],"risk":43,"summary":"security & privacy ×1"},
  {"path":"AndroidManifest.xml","text":"<uses-permission android:name=\"android.permission.CAMERA\" />","t":2,"h":52,"reasons":[7,12],"risk":48,"summary":"security & privacy ×1 · removed logic ×1"},
  {"path":".github/workflows/ci.yml","text":"if: ${{ secrets.ENABLED }}","t":1,"h":46,"reasons":[14,0],"risk":41,"summary":"config ×1 · control flow ×1"},
  {"path":".github/workflows/ci.yml","text":"if: ${{ secrets.ENABLED }}","t":2,"h":52,"reasons":[14,0,12],"risk":47,"summary":"config ×1 · control flow ×1 · removed logic ×1"},
  {"path":"project.pbxproj","text":"IPHONEOS_DEPLOYMENT_TARGET = 15;","t":1,"h":38,"reasons":[14],"risk":36,"summary":"config ×1"},
  {"path":"project.pbxproj","text":"IPHONEOS_DEPLOYMENT_TARGET = 15;","t":2,"h":44,"reasons":[14,12],"risk":41,"summary":"config ×1 · removed logic ×1"},
  {"path":"project.pbxproj","text":"SWIFT_VERSION = 5;","t":1,"h":38,"reasons":[14],"risk":36,"summary":"config ×1"},
  {"path":"project.pbxproj","text":"SWIFT_VERSION = 5;","t":2,"h":44,"reasons":[14,12],"risk":41,"summary":"config ×1 · removed logic ×1"},
  {"path":"yarn.lock","text":"if password == 100 await save()","t":1,"h":2,"reasons":[22],"risk":2,"summary":""},
  {"path":"yarn.lock","text":"if password == 100 await save()","t":2,"h":2,"reasons":[22],"risk":2,"summary":""},
  {"path":"strings/en.strings","text":"\"password\" = \"secret\";","t":1,"h":10,"reasons":[21],"risk":9,"summary":""},
  {"path":"strings/en.strings","text":"\"password\" = \"secret\";","t":2,"h":10,"reasons":[21],"risk":9,"summary":""},
  {"path":"README.md","text":"TODO: add security","t":1,"h":20,"reasons":[13],"risk":18,"summary":""},
  {"path":"README.md","text":"TODO: add security","t":2,"h":20,"reasons":[13],"risk":18,"summary":""},
  {"path":"README.md","text":"if password == 100","t":1,"h":6,"reasons":null,"risk":5,"summary":""},
  {"path":"README.md","text":"if password == 100","t":2,"h":6,"reasons":null,"risk":5,"summary":""},
  {"path":"icon.png","text":"if password == 100","t":1,"h":4,"reasons":null,"risk":4,"summary":""},
  {"path":"icon.png","text":"if password == 100","t":2,"h":4,"reasons":null,"risk":4,"summary":""},
  {"path":"script.py","text":"# TODO: fix it","t":1,"h":26,"reasons":[13],"risk":25,"summary":""},
  {"path":"script.py","text":"# TODO: fix it","t":2,"h":32,"reasons":[13,12],"risk":30,"summary":""},
  {"path":"script.py","text":"from os import path","t":1,"h":3,"reasons":[18],"risk":4,"summary":""},
  {"path":"script.py","text":"from os import path","t":2,"h":3,"reasons":[18],"risk":4,"summary":""}
]`
