package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func cReviewFixture(t *testing.T, before, after string) *FileDiff {
	t.Helper()
	root := t.TempDir()
	old, current := filepath.Join(root, "before.c"), filepath.Join(root, "after.c")
	for path, text := range map[string]string{old: before, current: after} {
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	output, err := exec.Command("git", "diff", "--no-index", "--no-ext-diff", "--no-color", "--", old, current).CombinedOutput()
	if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 1 {
		t.Fatalf("expected a diff: %v %s", err, output)
	}
	files := ParseDiff(string(output), nil)
	if len(files) != 1 {
		t.Fatalf("expected one file, got %d", len(files))
	}
	f := files[0]
	f.Path, f.OldPath, f.Lang, f.Kind = "src/device.c", "", "c", "source"
	ScoreHeuristics(files)
	return f
}

func TestCReviewSignals(t *testing.T) {
	for _, tc := range []struct {
		text    string
		reason  int
		minimum int
	}{
		{"mutex_lock();", 3, 50},
		{"pthread_mutex_unlock(&state.mutex);", 3, 50},
		{"unsigned int key = irq_lock();", 3, 50},
		{"__disable_irq();", 3, 50},
		{"NVIC_SetPendingIRQ(TIMER_IRQn);", 3, 50},
		{"__atomic_signal_fence(__ATOMIC_SEQ_CST);", 3, 50},
		{"xSemaphoreTake(guard, wait);", 3, 50},
		{"memcpy(dst, src, count);", 26, 50},
		{"regs[index] = config->seconds * RATE_TO_HZ(RATE_25HZ);", 26, 50},
		{"ptr->length = count;", 26, 50},
		{"*ptr = value;", 26, 50},
		{"free(buffer);", 26, 50},
		{"ERR_RET(result);", 2, 50},
		{"return -ENOMEM;", 2, 50},
		{"BUILD_ASSERT(sizeof(packet) == 8);", 2, 50},
		{"vTaskStepTick(diff - 1);", 6, 50},
		{"TickType_t ticks = pdMS_TO_TICKS(1);", 6, 50},
		{"k_timeout_t timeout = K_MSEC(1);", 6, 50},
		{"uint32_t mask = 1U << bit;", 6, 50},
		{"#define TIMEOUT_TICKS 0x100U", 27, 50},
		{`#define DEVICE_NAME "demo"`, 27, 50},
		{"static uint32_t read_count(void)", 9, 40},
		{"int device_read(void *buffer, size_t count);", 9, 40},
		{"typedef void (*completion_t)(int result);", 8, 40},
	} {
		t.Run(tc.text, func(t *testing.T) {
			f := cReviewFixture(t, "", tc.text+"\n")
			line := f.Changed()[0]
			if *line.H < tc.minimum || !slices.Contains(line.Reasons, tc.reason) {
				t.Fatalf("score %d reasons %v for %q", *line.H, line.Reasons, tc.text)
			}
		})
	}
}

func TestCSignalsIgnoreCommentsAndLiterals(t *testing.T) {
	f := cReviewFixture(t, "", `/*
mutex_lock();
memcpy(dst, src, size);
*/
const char *message = "irq_lock(); free(buffer);";
printf("mutex_lock();");
LOG_INF("free(buffer)");
// irq_lock(); \
mutex_unlock();
`)
	for _, line := range f.Changed() {
		if slices.Contains(line.Reasons, 3) || slices.Contains(line.Reasons, 26) {
			t.Errorf("comment/literal generated a signal: %q %v", line.Text, line.Reasons)
		}
	}
}

func TestCCommentAndSignatureScores(t *testing.T) {
	for _, tc := range []struct {
		text   string
		reason int
		want   bool
	}{
		{"// TODO: check timer rollover", 13, true},
		{"/*\n TODO: check timer rollover\n*/", 13, true},
		{"// continued comment \\\r\nmutex_lock();", 3, false},
		{"return read_count();", 9, false},
		{"else if (ready)", 9, false},
		{"volatile uint32_t *reg;", 3, true},
	} {
		f := cReviewFixture(t, "", tc.text+"\n")
		found := false
		for _, line := range f.Changed() {
			found = found || slices.Contains(line.Reasons, tc.reason)
		}
		if found != tc.want {
			t.Errorf("%q: reason %d present=%v, want %v", tc.text, tc.reason, found, tc.want)
		}
	}
}

func TestCWhitespacePreservesPreprocessing(t *testing.T) {
	for _, tc := range []struct {
		name, before, after string
		quiet               bool
	}{
		{"spacing", "int value = 2;\n", "int value=2;\n", true},
		{"call wrapping", "write_packet(data, count, flags);\n", "write_packet(\n    data, count,\n    flags);\n", true},
		{"macro kind", "#define SCALE(x) ((x) * 2)\n", "#define SCALE (x) ((x) * 2)\n", false},
		{"comment before macro", "/* units */ #define SCALE(x) ((x) * 2)\n", "/* units */ #define SCALE (x) ((x) * 2)\n", false},
		{"digraph macro", "%:define SCALE(x) ((x) * 2)\n", "%:define SCALE (x) ((x) * 2)\n", false},
		{"macro line", "#define ENABLED 1\nint value;\n", "#define ENABLED 1 int value;\n", false},
		{"macro continuation", "#define VALUE a \\\n + b\n", "#define VALUE a \\ \n + b\n", false},
		{"comment line", "// explanation\nrun_task();\n", "// explanation run_task();\n", false},
		{"literal", "char *value = \"a b\";\n", "char *value = \"ab\";\n", false},
		{"operators", "int value = a + +b;\n", "int value = a++b;\n", false},
		{"token pasting", "#define JOIN(a, b) a ## b\n", "#define JOIN(a, b) a # # b\n", false},
		{"number tokens", "#define VALUE 1e + 2\n", "#define VALUE 1e+2\n", false},
		{"digit separator", "MACRO(1 '000);\n", "MACRO(1'000);\n", false},
		{"unicode identifiers", "MACRO(α β);\n", "MACRO(αβ);\n", false},
		{"unicode spacing", "int α = 2;\n", "int α=2;\n", true},
		{"escaped identifier", "MACRO(\\ u03B1);\n", "MACRO(\\u03B1);\n", false},
		{"literal prefix", "MACRO(L \"text\");\n", "MACRO(L\"text\");\n", false},
		{"final newline", "int value = 2;\n", "int value = 2;", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := cReviewFixture(t, tc.before, tc.after)
			allQuiet := true
			for _, line := range f.Changed() {
				allQuiet = allQuiet && line.Detail.Whitespace
			}
			if allQuiet != tc.quiet {
				t.Fatalf("all whitespace=%v, want %v", allQuiet, tc.quiet)
			}
		})
	}
}

func TestCMovesAcrossReviewBoundaries(t *testing.T) {
	statement := "state.pending = false;"
	for _, tc := range []struct{ name, before, after string }{
		{"mutex", "if (state.pending) {\n" + statement + "\n}\n", "mutex_lock();\n" + statement + "\nmutex_unlock();\nif (state.pending) {\n}\n"},
		{"interrupt", statement + "\nirq_lock();\nwork();\nirq_unlock(key);\n", "irq_lock();\n" + statement + "\nwork();\nirq_unlock(key);\n"},
		{"condition", "if (ready) {\n" + statement + "\n}\n", statement + "\nif (ready) {\n}\n"},
		{"changed condition", "if (ready) {\n" + statement + "\n}\n", "if (failed) {\n" + statement + "\n}\n"},
		{"lifetime", statement + "\nfree(buffer);\n", "free(buffer);\n" + statement + "\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.name == "mutex" || tc.name == "condition" {
				// Different indentation makes Git show the statement on both sides,
				// instead of retaining it as context and moving its surrounding rows.
				tc.before = strings.ReplaceAll(tc.before, statement, "        "+statement)
				tc.after = strings.ReplaceAll(tc.after, statement, "    "+statement)
			}
			f := cReviewFixture(t, "void update(void) {\n"+tc.before+"}\n", "void update(void) {\n"+tc.after+"}\n")
			found := 0
			for _, line := range f.Changed() {
				if strings.TrimSpace(line.Text) != statement {
					continue
				}
				found++
				if line.Detail.Whitespace || *line.H < 50 || !slices.Contains(line.Reasons, 25) {
					t.Errorf("important move became quiet: %+v score=%d", line, *line.H)
				}
			}
			// Git can retain a statement as context when only its condition changes.
			// Such a row has no changed-line score; the changed condition is scored.
			if found == 0 && tc.name != "changed condition" {
				t.Fatal("missing changed statement")
			}
		})
	}
}

func TestCFormattingAndQuietMoves(t *testing.T) {
	var before, after strings.Builder
	for i := 0; i < 120; i++ {
		fmt.Fprintf(&before, "static int read_%d(int value) { if (value > 0) { return value; } return 0; }\n", i)
		fmt.Fprintf(&after, "static int read_%d(int value)\n{\n    if (value > 0) {\n        return value;\n    }\n    return 0;\n}\n", i)
	}
	f := cReviewFixture(t, before.String(), after.String())
	for _, line := range f.Changed() {
		if !line.Detail.Whitespace || *line.H != 1 {
			t.Fatalf("formatting noise: %q score=%d", line.Text, *line.H)
		}
	}
	f = cReviewFixture(t, "void update(void) {\nint first_value = 1;\nint second_value = 2;\n}\n", "void update(void) {\nint second_value = 2;\nint first_value = 1;\n}\n")
	for _, line := range f.Changed() {
		if line.Detail.Move == nil || *line.H > 10 {
			t.Fatalf("simple move lost its quiet score: %q %d", line.Text, *line.H)
		}
	}
}

func TestCMovesAcrossUnknownContext(t *testing.T) {
	for _, acrossFiles := range []bool{false, true} {
		old := &Line{T: 2, O: 10, Text: "state.pending = false;"}
		current := &Line{T: 1, N: 100, Text: old.Text}
		a := &FileDiff{Path: "src/first.c", Lang: "c", Kind: "source", Hunks: []*Hunk{{Lines: []*Line{old}}}}
		b := &Hunk{Lines: []*Line{current}}
		files := []*FileDiff{a}
		if acrossFiles {
			files = append(files, &FileDiff{Path: "src/second.c", Lang: "c", Kind: "source", Hunks: []*Hunk{b}})
		} else {
			a.Hunks = append(a.Hunks, b)
		}
		ScoreHeuristics(files)
		for _, line := range []*Line{old, current} {
			if line.Detail.Move == nil || *line.H < 55 || !slices.Contains(line.Reasons, 25) {
				t.Fatalf("unverified move became quiet: acrossFiles=%v score=%d reasons=%v", acrossFiles, *line.H, line.Reasons)
			}
		}
	}
}

func TestFirmwareBuildScores(t *testing.T) {
	for path, text := range map[string]string{
		"app/prj.conf":           "CONFIG_TIMER=y",
		"drivers/sensor/Kconfig": "depends on GPIO",
		"boards/demo.overlay":    "status = \"disabled\";",
		"linker/memory.ld":       "RAM (rwx) : ORIGIN = 0x20000000, LENGTH = 64K",
		"app/build.mk":           "APP_SRCS += drivers/timer.c",
		"app/CMakeLists.txt":     "target_sources(app PRIVATE src/main.c)",
	} {
		line := &Line{T: 1, Text: text}
		f := &FileDiff{Path: path, Hunks: []*Hunk{{Lines: []*Line{line}}}}
		f.Lang, f.Ext = LangOf(path)
		f.Kind = KindOf(path, f.Lang, f.Ext)
		ScoreHeuristics([]*FileDiff{f})
		if *line.H < 50 || !slices.Contains(line.Reasons, 14) {
			t.Errorf("%s: score %d reasons %v", path, *line.H, line.Reasons)
		}
	}
}
