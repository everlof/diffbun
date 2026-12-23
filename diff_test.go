package main

import (
	"reflect"
	"testing"
)

const kotlinPatch = `diff --git a/app/src/main/kotlin/a/Repo.kt b/app/src/main/kotlin/a/Repo.kt
index 1111111..2222222 100644
--- a/app/src/main/kotlin/a/Repo.kt
+++ b/app/src/main/kotlin/a/Repo.kt
@@ -1,5 +1,9 @@ package a
-import a.Old
+import a.New
 class Repo {
-    val x  = 1
+    val x = 1
-    fun load(id: String) = cache[id]
+    fun load(id: String): Item? {
+        if (id.isEmpty() || cache[id] == null) return null
+        // looks it up
+        return cache[id]!!
+    }
 }
`

func TestParseDiffLineNumbers(t *testing.T) {
	files := ParseDiff(kotlinPatch, intPtr(3))
	if len(files) != 1 {
		t.Fatalf("got %d files", len(files))
	}
	f := files[0]
	if f.Path != "app/src/main/kotlin/a/Repo.kt" || f.OldPath != "" || f.Status != "M" || *f.Commit != 3 {
		t.Fatalf("unexpected metadata: %+v", f)
	}
	h := f.Hunks[0]
	if h.OS != 1 || h.OL != 5 || h.NS != 1 || h.NL != 9 || h.Section != "package a" {
		t.Fatalf("unexpected hunk: %+v", h)
	}
	got := [][3]int{}
	for _, l := range h.Lines[:6] {
		got = append(got, [3]int{l.T, l.O, l.N})
	}
	want := [][3]int{{2, 1, 0}, {1, 0, 1}, {0, 2, 2}, {2, 3, 0}, {1, 0, 3}, {2, 4, 0}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("numbers: %v", got)
	}
	last := h.Lines[len(h.Lines)-1]
	if last.T != 0 || last.O != 5 || last.N != 9 || last.Text != "}" || f.Count(1) != 7 || f.Count(2) != 3 {
		t.Fatalf("wrong final lines: %+v", last)
	}
}

func TestParseDiffMetadata(t *testing.T) {
	patch := `diff --git a/new.txt b/new.txt
new file mode 100644
--- /dev/null
+++ b/new.txt
@@ -0,0 +1,2 @@
+hello
+world
diff --git a/gone.py b/gone.py
deleted file mode 100644
--- a/gone.py
+++ /dev/null
@@ -1 +0,0 @@
-print("bye")
diff --git a/old/Name.swift b/new/Name.swift
similarity index 100%
rename from old/Name.swift
rename to new/Name.swift
diff --git a/img/logo.png b/img/logo.png
Binary files a/img/logo.png and b/img/logo.png differ
diff --git a/run.sh b/run.sh
old mode 100644
new mode 100755
`
	files := ParseDiff(patch, nil)
	if len(files) != 5 {
		t.Fatalf("got %d files", len(files))
	}
	if files[0].Status != "A" || files[0].Count(1) != 2 || files[1].Status != "D" || files[1].Path != "gone.py" {
		t.Fatal("added/deleted files")
	}
	if files[2].Status != "R" || files[2].Path != "new/Name.swift" || files[2].OldPath != "old/Name.swift" || *files[2].Similarity != 100 {
		t.Fatalf("rename: %+v", files[2])
	}
	if !files[3].Binary || files[4].Mode != "100644 → 100755" {
		t.Fatal("binary or mode")
	}
}

func TestParseDiffQuotedPlainAndSpecialPaths(t *testing.T) {
	tests := []struct{ patch, path, status string }{
		{"diff --git \"a/docs/sv\\303\\244rd.md\" \"b/docs/sv\\303\\244rd.md\"\n--- \"a/docs/sv\\303\\244rd.md\"\n+++ \"b/docs/sv\\303\\244rd.md\"\n@@ -1 +1 @@\n-a\n+b\n", "docs/svärd.md", "M"},
		{"diff --git a/my dir/a file.txt b/my dir/a file.txt\n--- a/my dir/a file.txt\t\n+++ b/my dir/a file.txt\t\n@@ -1 +1 @@\n-x\n+y\n", "my dir/a file.txt", "M"},
		{"--- old/config.yml\t2026-01-01\n+++ new/config.yml\t2026-01-02\n@@ -1 +1 @@\n-a\n+b\n", "config.yml", "M"},
		{"--- old/added.txt\t1970-01-01\n+++ new/added.txt\t2026-01-02\n@@ -0,0 +1 @@\n+fresh\n", "added.txt", "A"},
		{"diff --git a/a b/a\n--- a/a\n+++ b/a\n@@ -1 +1 @@\n-old\r\n\\ No newline at end of file\n+new\r\n\\ No newline at end of file\n", "a", "M"},
		{"diff --git a/my b/file b/my b/file\nBinary files a/my b/file and b/my b/file differ\n", "my b/file", "M"},
	}
	for _, tc := range tests {
		t.Run(tc.path, func(t *testing.T) {
			files := ParseDiff(tc.patch, nil)
			if len(files) != 1 || files[0].Path != tc.path || files[0].Status != tc.status {
				t.Fatalf("got %+v", files)
			}
			for _, l := range files[0].Changed() {
				for _, c := range l.Text {
					if c == '\r' {
						t.Fatal("carriage return retained")
					}
				}
			}
		})
	}
}

func TestParseDiffOfAMerge(t *testing.T) {
	patch := "commit 1111111\nMerge: 2222222 3333333\n\n    Merge the branch\n\n" +
		"diff --cc \"say \\\"hi\\\".txt\"\nindex 4444444,5555555..6666666\n--- \"a/say \\\"hi\\\".txt\"\n+++ \"b/say \\\"hi\\\".txt\"\n" +
		"@@@ -1,4 -1,4 +1,4 @@@ greeting\n  one\n- ours\n -theirs\n++both\n +kept\n  three\n -four\n\\ No newline at end of file\n" +
		"diff --cc logo.png\nindex 7777777,8888888..9999999\nBinary files differ\n" +
		"diff --cc new.txt\nindex 0000000,0000000..1111111\nnew file mode 100644\n--- /dev/null\n+++ b/new.txt\n@@@ -1,0 -1,0 +1,1 @@@\n++only here\n"
	files := ParseDiff(patch, nil)
	if len(files) != 3 || files[0].Path != "say \"hi\".txt" || files[1].Path != "logo.png" || !files[1].Binary || files[2].Path != "new.txt" || files[2].Status != "A" {
		t.Fatalf("files: %+v", files)
	}
	h := files[0].Hunks[0]
	if h.OS != 1 || h.OL != 4 || h.NS != 1 || h.NL != 4 || h.Section != "greeting" {
		t.Fatalf("hunk: %+v", h)
	}
	// Against the first parent: what only the second one had was never there.
	want := []Line{{O: 1, N: 1, Text: "one"}, {T: 2, O: 2, Text: "ours"}, {T: 1, N: 2, Text: "both"}, {O: 3, N: 3, Text: "kept"}, {O: 4, N: 4, Text: "three"}}
	got := []Line{}
	for _, l := range h.Lines {
		got = append(got, *l)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("lines: %+v", got)
	}
}
