package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func installerWrite(t *testing.T, path, text string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), mode); err != nil {
		t.Fatal(err)
	}
}

func installerRead(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func installerNativeFixture(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	installerWrite(t, filepath.Join(dir, "go.mod"), "module review-lens\n\ngo 1.25\n", 0644)
	installerWrite(t, filepath.Join(dir, "main.go"), "package main\nimport(\"fmt\";\"os\")\nfunc main(){fmt.Println(\"review-lens fixture\");for _,arg:=range os.Args[1:]{fmt.Println(arg)}}\n", 0644)
	binary := filepath.Join(dir, "review-lens")
	cmd := exec.Command("go", "build", "-o", binary, ".")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOTOOLCHAIN=local", "GOPROXY=off", "GOSUMDB=off")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build installer fixture: %v\n%s", err, output)
	}
	return binary
}

type installerFixture struct{ src, home, target, binary, path string }

func newInstallerFixture(t *testing.T, binary string) installerFixture {
	t.Helper()
	root := t.TempDir()
	src := filepath.Join(root, "checkout with spaces")
	home := filepath.Join(root, "test home")
	script := string(installerRead(t, "install.sh"))
	// Redirect only the copied script's destination; never change the process's HOME or run the real installer.
	if strings.Count(script, `dest="$HOME/.local/bin"`) != 1 {
		t.Fatal("installer destination changed; update sandbox substitution")
	}
	script = strings.Replace(script, `dest="$HOME/.local/bin"`, `dest="$INSTALLER_TEST_HOME/.local/bin"`, 1)
	installerWrite(t, filepath.Join(src, "install.sh"), script, 0755)
	installerWrite(t, filepath.Join(src, "bin", "review-lens"), "#!/bin/sh\nprintf '%s\\n' old-launcher\n", 0755)
	installerWrite(t, filepath.Join(src, "build.sh"), `#!/bin/sh
set -eu
src=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
mkdir -p "$src/.build"
cp "$INSTALLER_TEST_BINARY" "$src/.build/review-lens"
`, 0755)
	target := filepath.Join(home, ".local", "bin", "review-lens")
	if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
		t.Fatal(err)
	}
	return installerFixture{src: src, home: home, target: target, binary: binary}
}

func (f installerFixture) run(args ...string) ([]byte, error) {
	cmd := exec.Command("/bin/sh", append([]string{filepath.Join(f.src, "install.sh")}, args...)...)
	cmd.Env = append(os.Environ(), "INSTALLER_TEST_HOME="+f.home, "INSTALLER_TEST_BINARY="+f.binary)
	if f.path != "" {
		cmd.Env = append(cmd.Env, "PATH="+f.path+string(os.PathListSeparator)+os.Getenv("PATH"))
	}
	return cmd.CombinedOutput()
}

func TestInstallerSaysWhenTheCommandIsNotInPath(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell installer")
	}
	f := newInstallerFixture(t, installerNativeFixture(t))
	bin := filepath.Dir(f.target)
	if output, err := f.run(); err != nil || !strings.Contains(string(output), bin+" is not in your PATH") {
		t.Fatalf("nothing said about PATH: %v\n%s", err, output)
	}
	f.path = bin
	if output, err := f.run(); err != nil || strings.Contains(string(output), "PATH") {
		t.Fatalf("said something about a PATH that has it: %v\n%s", err, output)
	}
}

func TestInstallerReplacesOnlyReviewLens(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell installer")
	}
	binary := installerNativeFixture(t)
	for _, kind := range []string{"missing", "launcher", "relative-launcher", "native", "native-alias", "build-alias"} {
		t.Run(kind, func(t *testing.T) {
			f := newInstallerFixture(t, binary)
			launcher := filepath.Join(f.src, "bin", "review-lens")
			before := installerRead(t, launcher)
			switch kind {
			case "launcher":
				if err := os.Symlink(launcher, f.target); err != nil {
					t.Fatal(err)
				}
			case "relative-launcher":
				relative, err := filepath.Rel(filepath.Dir(f.target), launcher)
				if err != nil {
					t.Fatal(err)
				}
				if err = os.Symlink(relative, f.target); err != nil {
					t.Fatal(err)
				}
			case "native":
				if err := os.WriteFile(f.target, installerRead(t, binary), 0755); err != nil {
					t.Fatal(err)
				}
			case "native-alias":
				alias := filepath.Join(filepath.Dir(f.target), "review-lens-go")
				if err := os.WriteFile(alias, installerRead(t, binary), 0755); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink("review-lens-go", f.target); err != nil {
					t.Fatal(err)
				}
			case "build-alias":
				alias := filepath.Join(f.src, ".build", "review-lens-go")
				if err := os.MkdirAll(filepath.Dir(alias), 0755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(alias, installerRead(t, binary), 0755); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(alias, f.target); err != nil {
					t.Fatal(err)
				}
			}
			if output, err := f.run(); err != nil {
				t.Fatalf("install: %v\n%s", err, output)
			}
			info, err := os.Lstat(f.target)
			if err != nil {
				t.Fatal(err)
			}
			if !info.Mode().IsRegular() || info.Mode()&0111 == 0 {
				t.Fatal("installed command must be an executable regular file")
			}
			if !bytes.Equal(installerRead(t, f.target), installerRead(t, binary)) {
				t.Fatal("installed bytes differ")
			}
			if !bytes.Equal(installerRead(t, launcher), before) {
				t.Fatal("installer overwrote the launcher through its symlink")
			}
			if output, err := f.run(); err != nil {
				t.Fatalf("repeat install: %v\n%s", err, output)
			}
		})
	}
}

func TestInstallerRefusesUnrelatedDestinations(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell installer")
	}
	for _, kind := range []string{"file", "symlink", "dangling", "directory", "misnamed-alias"} {
		t.Run(kind, func(t *testing.T) {
			f := newInstallerFixture(t, "")
			other := filepath.Join(f.home, "unrelated")
			installerWrite(t, other, "keep this file\n", 0644)
			switch kind {
			case "file":
				installerWrite(t, f.target, "keep installed file\n", 0755)
			case "symlink":
				if err := os.Symlink(other, f.target); err != nil {
					t.Fatal(err)
				}
			case "dangling":
				if err := os.Symlink(filepath.Join(f.home, "missing"), f.target); err != nil {
					t.Fatal(err)
				}
			case "directory":
				if err := os.Mkdir(f.target, 0755); err != nil {
					t.Fatal(err)
				}
			case "misnamed-alias":
				alias := filepath.Join(filepath.Dir(f.target), "review-lens-go")
				installerWrite(t, alias, "unrelated despite its name\n", 0755)
				if err := os.Symlink(alias, f.target); err != nil {
					t.Fatal(err)
				}
			}
			before, err := os.Lstat(f.target)
			if err != nil {
				t.Fatal(err)
			}
			output, err := f.run()
			if err == nil || !strings.Contains(string(output), "Refusing to replace an unrelated") {
				t.Fatalf("unrelated destination accepted: %v\n%s", err, output)
			}
			after, err := os.Lstat(f.target)
			if err != nil || !os.SameFile(before, after) {
				t.Fatal("unrelated destination was replaced")
			}
			if string(installerRead(t, other)) != "keep this file\n" {
				t.Fatal("unrelated link target was changed")
			}
			if _, err := os.Stat(filepath.Join(f.src, ".build")); !os.IsNotExist(err) {
				t.Fatal("build ran before rejecting unrelated installation")
			}
		})
	}
}

func TestInstallerFailureLeavesInstalledCommand(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell installer")
	}
	f := newInstallerFixture(t, "")
	launcher := filepath.Join(f.src, "bin", "review-lens")
	if err := os.Symlink(launcher, f.target); err != nil {
		t.Fatal(err)
	}
	installerWrite(t, filepath.Join(f.src, "build.sh"), "#!/bin/sh\nexit 17\n", 0755)
	if _, err := f.run(); err == nil {
		t.Fatal("failed build installed successfully")
	}
	if link, err := os.Readlink(f.target); err != nil || link != launcher {
		t.Fatal("failed build changed installed command")
	}
	for _, args := range [][]string{{"--default"}, {"--help", "extra"}} {
		if _, err := f.run(args...); err == nil {
			t.Fatalf("unexpected arguments accepted: %v", args)
		}
	}
	if output, err := f.run("--help"); err != nil || !strings.Contains(string(output), "Usage: ./install.sh") {
		t.Fatal("installer help failed")
	}
}

// The companion's installer runs here with a home of its own and with a launchctl that only keeps a record, so the
// server of whoever runs the tests stays as it is.
func TestCompanionInstallerWaitsForTheOldServer(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("launchd is macOS")
	}
	root := t.TempDir()
	src, bin, home := filepath.Join(root, "checkout"), filepath.Join(root, "bin"), filepath.Join(root, "a home & more")
	installerWrite(t, filepath.Join(src, "install-extension-companion.sh"), string(installerRead(t, "install-extension-companion.sh")), 0755)
	installerWrite(t, filepath.Join(src, "install.sh"), "#!/bin/sh\n", 0755)
	// After bootout the old server is there for two more looks, and bootstrap fails while it is, as launchd's does.
	installerWrite(t, filepath.Join(bin, "launchctl"), `#!/bin/sh
printf '%s\n' "$1 $2" >> "$HOME/calls"
left=$(cat "$HOME/left" 2>/dev/null || printf 0)
case "$1" in
  bootout) [ -e "$HOME/runs" ] || exit 3; rm "$HOME/runs"; printf 2 > "$HOME/left" ;;
  print) [ "$left" -gt 0 ] || exit 113; printf '%s' $((left - 1)) > "$HOME/left" ;;
  bootstrap) [ "$left" -eq 0 ] || { printf 'Bootstrap failed: 5: Input/output error\n' >&2; exit 5; }; touch "$HOME/runs" ;;
esac
`, 0755)
	if err := os.MkdirAll(home, 0755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"first install", "update"} {
		cmd := exec.Command("/bin/sh", filepath.Join(src, "install-extension-companion.sh"))
		cmd.Env = append(os.Environ(), "HOME="+home, "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
		if output, err := cmd.CombinedOutput(); err != nil || !strings.Contains(string(output), "Started Review Lens companion") {
			t.Fatalf("%s: %v\n%s\n%s", name, err, output, installerRead(t, filepath.Join(home, "calls")))
		}
	}
	plist := string(installerRead(t, filepath.Join(home, "Library", "LaunchAgents", "com.review-lens.extension-server.plist")))
	if !strings.Contains(plist, "a home &amp; more/.local/bin/review-lens</string>") {
		t.Fatalf("the login item doesn't start the installed command:\n%s", plist)
	}
}

func TestCheckoutLauncherResolvesLinksAndArguments(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell launcher")
	}
	script := string(installerRead(t, filepath.Join("bin", "review-lens")))
	root := t.TempDir()
	src := filepath.Join(root, "checkout with spaces")
	launcher := filepath.Join(src, "bin", "review-lens")
	installerWrite(t, launcher, script, 0755)
	installerWrite(t, filepath.Join(src, ".build", "review-lens"), "#!/bin/sh\nprintf '%s\\n' \"$@\"\n", 0755)
	first := filepath.Join(root, "launcher")
	if err := os.Symlink(launcher, first); err != nil {
		t.Fatal(err)
	}
	second := filepath.Join(root, "relative-launcher")
	if err := os.Symlink("launcher", second); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{launcher, first, second} {
		cmd := exec.Command("/bin/sh", path, "--version", "quoted value", "$(literal)")
		cmd.Dir = root
		output, err := cmd.CombinedOutput()
		if err != nil || string(output) != "--version\nquoted value\n$(literal)\n" {
			t.Fatalf("launcher failed: %v\n%s", err, output)
		}
	}
}

func TestCheckoutLauncherDoesNotBuildAutomatically(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell launcher")
	}
	src := t.TempDir()
	launcher := filepath.Join(src, "bin", "review-lens")
	installerWrite(t, launcher, string(installerRead(t, filepath.Join("bin", "review-lens"))), 0755)
	installerWrite(t, filepath.Join(src, "build.sh"), "#!/bin/sh\nexit 17\n", 0755)
	output, err := exec.Command("/bin/sh", launcher, "--version").CombinedOutput()
	if err == nil || !strings.Contains(string(output), "run ./build.sh") {
		t.Fatalf("missing binary did not explain how to build: %v\n%s", err, output)
	}
}
