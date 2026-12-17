package main

import "testing"

func TestFileClassification(t *testing.T) {
	for _, tc := range []struct{ path, lang, kind, icon string }{
		{"app/src/main/kotlin/a/Foo.kt", "kotlin", "source", "kotlin"},
		{"Android/checkout/src/commonTest/kotlin/VmTest.kt", "kotlin", "test", "kotlin"},
		{"tools/test_lens.py", "python", "test", "python"},
		{"Android/checkout/build.gradle.kts", "kotlin", "build", "gradle"},
		{".github/workflows/ci.yml", "yaml", "ci", "githubactions"},
		{"Translations/checkout/en.jsonc", "json", "strings", "json"},
		{"app/src/main/res/values-sv/strings.xml", "xml", "strings", "xml"},
		{"iOS/Assets.xcassets/Logo.imageset/logo.png", "text", "asset", "image"},
		{"yarn.lock", "text", "gen", "yarn"},
		{"iOS/App.xcworkspace/xcshareddata/swiftpm/Package.resolved", "json", "gen", "swift"},
		{"docs/setup-flow-plan.md", "markdown", "docs", "markdown"},
		{"scripts/release.py", "python", "script", "python"},
		{"config/app.json", "json", "data", "json"},
		{".env.local", "text", "data", "dotenv"},
		{"src/http.zig", "zig", "source", "zig"},
		{"lib/shop/cart.ex", "elixir", "source", "elixir"},
		{"src/Parser.hs", "haskell", "source", "haskell"},
		{"contracts/Token.sol", "solidity", "source", "solidity"},
		{"test/cart_test.exs", "elixir", "test", "elixir"},
		{"deploy.ps1", "powershell", "script", "terminal"},
	} {
		t.Run(tc.path, func(t *testing.T) {
			lang, ext := LangOf(tc.path)
			kind := KindOf(tc.path, lang, ext)
			icon := IconOf(tc.path, ext)
			if lang != tc.lang || kind != tc.kind || icon != tc.icon {
				t.Fatalf("got %s/%s/%s", lang, kind, icon)
			}
		})
	}
}

func TestModulesAndPackages(t *testing.T) {
	m := NewModules([]string{"Android/settings.gradle.kts", "Android/build.gradle.kts", "Android/checkout/build.gradle.kts", "Android/core/domain/build.gradle.kts", "Packages/IconKit/Package.swift", "iOS/ShopApp/Basket.xcodeproj/project.pbxproj", "web/package.json"})
	for path, want := range map[string]string{
		"Android/checkout/src/commonMain/kotlin/a/Foo.kt":      ":checkout",
		"Android/core/domain/src/main/kotlin/D.kt":             ":core:domain",
		"Android/gradle/libs.versions.toml":                    "Android (root)",
		"Packages/IconKit/Sources/IconKit/Image.swift":         "IconKit",
		"Packages/IconKit/Tests/IconKitTests/ImageTests.swift": "IconKitTests",
		"iOS/ShopApp/Basket/Source/App.swift":                  "Basket/Basket",
		"iOS/ShopApp/Basket.xcodeproj/project.pbxproj":         "Basket",
		"web/src/index.ts":                                     "web", "docs/plan.md": "docs", "README.md": "(root)",
	} {
		if got := m.Of(path); got != want {
			t.Errorf("%s: %q, want %q", path, got, want)
		}
	}
	files := []*FileDiff{{Path: "Android/checkout/src/commonMain/kotlin/com/x/setup/Vm.kt", Lang: "kotlin", Content: stringPtr("// Copyright\npackage com.x.setup\n")}, {Path: "lib/src/main/java/org/acme/Util.java", Lang: "java"}, {Path: "src/tools/lens.py", Lang: "python"}}
	for i, want := range []string{"com.x.setup", "org.acme", "tools.lens"} {
		if got := PackageOf(files[i]); got != want {
			t.Errorf("package: %q, want %q", got, want)
		}
	}
	if SourceSetOf(files[0].Path) != "commonMain" {
		t.Fatal("source set")
	}
}

func TestFileTypes(t *testing.T) {
	for ext, want := range map[string][2]string{"kts": {"kotlin", "Kotlin script"}, "yml": {"yaml", "YAML"}, "png": {"image", ".png"}, "weird": {"file", ".weird"}, "": {"file", "No extension"}} {
		got := FileType(ext)
		if got[0] != want[0] || got[1] != want[1] {
			t.Errorf("%s: %v", ext, got)
		}
	}
}
