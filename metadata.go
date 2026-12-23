package main

import (
	"regexp"
	"sort"
	"strings"
)

func stringSet(values ...string) map[string]bool {
	result := make(map[string]bool, len(values))
	for _, value := range values {
		result[value] = true
	}
	return result
}

func LangOf(path string) (string, string) {
	name := path[strings.LastIndex(path, "/")+1:]
	ext := ""
	if strings.Contains(strings.TrimLeft(name, "."), ".") {
		ext = strings.ToLower(name[strings.LastIndex(name, ".")+1:])
	}
	if lang := namedLanguages[name]; lang != "" {
		return lang, ext
	}
	if lang := firmwareLanguage(path); lang != "" {
		return lang, ext
	}
	if lang := languages[ext]; lang != "" {
		return lang, ext
	}
	return "text", ext
}

func IconOf(path, ext string) string {
	name := path[strings.LastIndex(path, "/")+1:]
	if icon := namedIcons[name]; icon != "" {
		return icon
	}
	if lang := firmwareLanguage(path); lang != "" {
		if lang == "make" {
			return "make"
		}
		return "settings"
	}
	for _, rule := range iconPaths {
		if rule.pattern.MatchString(path) {
			return rule.icon
		}
	}
	if value, ok := extensionTypes[ext]; ok {
		return value[0]
	}
	return "file"
}

func FileType(ext string) []string {
	value, ok := extensionTypes[ext]
	if !ok {
		value[0] = "file"
	}
	if value[1] == "" {
		if ext == "" {
			value[1] = "No extension"
		} else {
			value[1] = "." + ext
		}
	}
	return []string{value[0], value[1]}
}

var docsPathPattern = regexp.MustCompile(`(^|/)docs?/`)
var scriptPathPattern = regexp.MustCompile(`(^|/)(scripts?|tools|bin)/`)

func KindOf(path, lang, ext string) string {
	name := path[strings.LastIndex(path, "/")+1:]
	switch {
	case generatedPattern.MatchString(path):
		return "gen"
	case testPattern.MatchString(path):
		return "test"
	case ciPattern.MatchString(path):
		return "ci"
	case stringsPattern.MatchString(path):
		return "strings"
	case assetPattern.MatchString(path):
		return "asset"
	case buildNames[name] || buildExtensions[ext] || firmwareLanguage(path) != "" || strings.HasPrefix(name, "requirements") && lang != "markdown" && !codeLanguages[lang] || strings.HasPrefix(name, ".eslintrc"):
		return "build"
	case ext == "md" || ext == "markdown" || ext == "rst" || ext == "adoc" || ext == "txt" || docsPathPattern.MatchString(path) && (lang == "text" || lang == "markdown"):
		return "docs"
	case lang == "shell" || lang == "powershell" || lang == "make" || (lang == "python" || lang == "js" || lang == "ruby") && scriptPathPattern.MatchString(path):
		return "script"
	case codeLanguages[lang]:
		return "source"
	case dataLanguages[lang]:
		return "data"
	default:
		return "other"
	}
}

// Recognize firmware conventions without treating every .conf as a build file.
func firmwareLanguage(path string) string {
	name := path[strings.LastIndex(path, "/")+1:]
	switch {
	case name == "Kconfig" || strings.HasPrefix(name, "Kconfig.") || name == "defconfig" || strings.HasSuffix(name, "_defconfig"):
		return "kconfig"
	case name == "GNUmakefile" || name == "makefile" || strings.HasPrefix(name, "Makefile.") || strings.HasSuffix(name, ".mk") || strings.HasSuffix(name, ".mak"):
		return "make"
	case strings.HasSuffix(name, ".dts") || strings.HasSuffix(name, ".dtsi") || strings.HasSuffix(name, ".overlay"):
		return "devicetree"
	case strings.HasSuffix(name, ".ld") || strings.HasSuffix(name, ".lds") || strings.HasSuffix(name, ".ld.S") || strings.HasSuffix(name, ".lds.S"):
		return "linker"
	case name == "prj.conf" || name == "sysbuild.conf" || strings.HasPrefix(name, "prj_") && strings.HasSuffix(name, ".conf"):
		return "kconfig"
	case strings.HasSuffix(name, ".conf") && (strings.Contains("/"+path, "/boards/") || strings.Contains("/"+path, "/soc/") || strings.Contains("/"+path, "/snippets/")):
		return "kconfig"
	}
	return ""
}

type Modules struct{ markers map[string]map[string]bool }

var xcodeModulePattern = regexp.MustCompile(`(.*?)(?:^|/)([^/]+)\.xcodeproj/`)

func NewModules(paths []string) *Modules {
	m := &Modules{markers: map[string]map[string]bool{}}
	add := func(dir, name string) {
		if m.markers[dir] == nil {
			m.markers[dir] = map[string]bool{}
		}
		m.markers[dir][name] = true
	}
	for _, path := range paths {
		dir, name := "", path
		if i := strings.LastIndex(path, "/"); i >= 0 {
			dir, name = path[:i], path[i+1:]
		}
		if moduleMarkers[name] {
			add(dir, name)
		}
		if strings.Contains(path, ".xcodeproj/") {
			if match := xcodeModulePattern.FindStringSubmatch(path); match != nil {
				add(match[1], "xcodeproj:"+match[2])
			}
		}
	}
	return m
}

func (m *Modules) gradleRoot(dir string) (string, bool) {
	parts := []string{}
	if dir != "" {
		parts = strings.Split(dir, "/")
	}
	for depth := len(parts); depth >= 0; depth-- {
		parent := strings.Join(parts[:depth], "/")
		found := m.markers[parent]
		if found["settings.gradle"] || found["settings.gradle.kts"] {
			return parent, true
		}
	}
	return "", false
}

func (m *Modules) Of(path string) string {
	parts := strings.Split(path, "/")
	for depth := len(parts) - 1; depth >= 0; depth-- {
		dir := strings.Join(parts[:depth], "/")
		found := m.markers[dir]
		if len(found) == 0 {
			continue
		}
		rest := parts[depth:]
		name := "(root)"
		if depth > 0 {
			name = parts[depth-1]
		}
		if found["Package.swift"] {
			if len(rest) >= 3 && (rest[0] == "Sources" || rest[0] == "Tests") {
				return rest[1]
			}
			return name
		}
		if found["build.gradle"] || found["build.gradle.kts"] || found["settings.gradle"] || found["settings.gradle.kts"] {
			root, ok := m.gradleRoot(dir)
			if ok && root != dir {
				return ":" + strings.ReplaceAll(strings.TrimLeft(dir[len(root):], "/"), "/", ":")
			}
			if depth == 0 {
				return "(root)"
			}
			if ok && root == dir {
				name += " (root)"
			}
			return name
		}
		xcodes := []string{}
		for marker := range found {
			if strings.HasPrefix(marker, "xcodeproj:") {
				xcodes = append(xcodes, marker)
			}
		}
		if len(xcodes) > 0 {
			sort.Strings(xcodes)
			name = xcodes[0][10:]
			if len(rest) > 1 && !strings.HasSuffix(rest[0], ".xcodeproj") {
				name += "/" + rest[0]
			}
			return name
		}
		return name
	}
	if len(parts) > 1 {
		return parts[0]
	}
	return "(root)"
}

var packagePattern = regexp.MustCompile(`(?m)^\s*package\s+([\pL\pN_.]+)`)
var packagePathPattern = regexp.MustCompile(`/(?:kotlin|java|scala)/(.+)/[^/]+$`)
var sourceSetPattern = regexp.MustCompile(`/src/([A-Za-z0-9]+)/`)

func PackageOf(f *FileDiff) string {
	switch f.Lang {
	case "kotlin", "java", "scala", "go", "groovy":
		text := ""
		if f.Content != nil {
			text = *f.Content
		}
		if text == "" {
			var lines []string
			for _, h := range f.Hunks {
				for _, line := range h.Lines {
					if line.T != 2 {
						lines = append(lines, line.Text)
					}
				}
			}
			text = strings.Join(lines, "\n")
		}
		if match := packagePattern.FindStringSubmatch(text); match != nil {
			return match[1]
		}
		if match := packagePathPattern.FindStringSubmatch(f.Path); match != nil {
			return strings.ReplaceAll(match[1], "/", ".")
		}
	case "python":
		path := f.Path
		if i := strings.LastIndex(path, "."); i >= 0 {
			path = path[:i]
		}
		if strings.HasPrefix(path, "src/") {
			path = path[4:]
		} else if strings.HasPrefix(path, "lib/") {
			path = path[4:]
		}
		return strings.ReplaceAll(path, "/", ".")
	}
	return ""
}

func SourceSetOf(path string) string {
	if match := sourceSetPattern.FindStringSubmatch(path); match != nil {
		return match[1]
	}
	return ""
}

var languages = map[string]string{
	"kt":              "kotlin",
	"kts":             "kotlin",
	"swift":           "swift",
	"java":            "java",
	"py":              "python",
	"pyi":             "python",
	"js":              "js",
	"mjs":             "js",
	"cjs":             "js",
	"jsx":             "js",
	"ts":              "ts",
	"tsx":             "ts",
	"mts":             "ts",
	"cts":             "ts",
	"go":              "go",
	"rs":              "rust",
	"rb":              "ruby",
	"c":               "c",
	"h":               "c",
	"cc":              "cpp",
	"cpp":             "cpp",
	"cxx":             "cpp",
	"hpp":             "cpp",
	"hh":              "cpp",
	"m":               "objc",
	"mm":              "objc",
	"cs":              "csharp",
	"php":             "php",
	"scala":           "scala",
	"dart":            "dart",
	"sh":              "shell",
	"bash":            "shell",
	"zsh":             "shell",
	"fish":            "shell",
	"gradle":          "groovy",
	"groovy":          "groovy",
	"xml":             "xml",
	"plist":           "xml",
	"storyboard":      "xml",
	"xib":             "xml",
	"svg":             "xml",
	"entitlements":    "xml",
	"xcscheme":        "xml",
	"xcworkspacedata": "xml",
	"stringsdict":     "xml",
	"html":            "html",
	"htm":             "html",
	"vue":             "html",
	"svelte":          "html",
	"astro":           "html",
	"css":             "css",
	"scss":            "css",
	"less":            "css",
	"json":            "json",
	"jsonc":           "json",
	"json5":           "json",
	"resolved":        "json",
	"yaml":            "yaml",
	"yml":             "yaml",
	"toml":            "toml",
	"md":              "markdown",
	"markdown":        "markdown",
	"sql":             "sql",
	"proto":           "proto",
	"properties":      "properties",
	"xcconfig":        "properties",
	"pro":             "properties",
	"cfg":             "properties",
	"ini":             "properties",
	"env":             "properties",
	"strings":         "strings",
	"pbxproj":         "pbxproj",
	"txt":             "text",
	"lua":             "lua",
	"r":               "r",
	"cmake":           "cmake",
	"zig":             "zig",
	"sol":             "solidity",
	"ex":              "elixir",
	"exs":             "elixir",
	"erl":             "erlang",
	"hrl":             "erlang",
	"hs":              "haskell",
	"clj":             "clojure",
	"cljs":            "clojure",
	"cljc":            "clojure",
	"ml":              "ocaml",
	"mli":             "ocaml",
	"fs":              "fsharp",
	"fsx":             "fsharp",
	"jl":              "julia",
	"pl":              "perl",
	"pm":              "perl",
	"ps1":             "powershell",
	"psm1":            "powershell",
	"diff":            "text",
}

var namedLanguages = map[string]string{
	"Makefile":       "make",
	"GNUmakefile":    "make",
	"makefile":       "make",
	"Dockerfile":     "dockerfile",
	"Podfile":        "ruby",
	"Gemfile":        "ruby",
	"Fastfile":       "ruby",
	"Appfile":        "ruby",
	"Matchfile":      "ruby",
	"Jenkinsfile":    "groovy",
	"Brewfile":       "ruby",
	"CMakeLists.txt": "cmake",
	".gitignore":     "properties",
	".gitattributes": "properties",
	".editorconfig":  "properties",
}

var namedIcons = map[string]string{
	"Dockerfile":                "docker",
	"Containerfile":             "docker",
	".dockerignore":             "docker",
	"package.json":              "npm",
	"package-lock.json":         "npm",
	".npmrc":                    "npm",
	"yarn.lock":                 "yarn",
	".yarnrc.yml":               "yarn",
	"pnpm-lock.yaml":            "pnpm",
	"pnpm-workspace.yaml":       "pnpm",
	".nvmrc":                    "nodedotjs",
	".node-version":             "nodedotjs",
	"tsconfig.json":             "typescript",
	"Cargo.toml":                "rust",
	"Cargo.lock":                "rust",
	"go.mod":                    "go",
	"go.sum":                    "go",
	"go.work":                   "go",
	"pyproject.toml":            "python",
	"requirements.txt":          "python",
	"setup.cfg":                 "python",
	"poetry.lock":               "python",
	"Pipfile":                   "python",
	"Pipfile.lock":              "python",
	"uv.lock":                   "python",
	".python-version":           "python",
	"Gemfile":                   "ruby",
	"Gemfile.lock":              "ruby",
	"Rakefile":                  "ruby",
	".ruby-version":             "ruby",
	"Podfile":                   "cocoapods",
	"Podfile.lock":              "cocoapods",
	"Brewfile":                  "homebrew",
	"Package.swift":             "swift",
	"Package.resolved":          "swift",
	".swiftlint.yml":            "swift",
	".swiftformat":              "swift",
	".swift-version":            "swift",
	"build.gradle":              "gradle",
	"build.gradle.kts":          "gradle",
	"settings.gradle":           "gradle",
	"settings.gradle.kts":       "gradle",
	"gradle.properties":         "gradle",
	"gradlew":                   "gradle",
	"gradlew.bat":               "gradle",
	"libs.versions.toml":        "gradle",
	"gradle-wrapper.properties": "gradle",
	"gradle.lockfile":           "gradle",
	"AndroidManifest.xml":       "android",
	"proguard-rules.pro":        "android",
	"google-services.json":      "firebase",
	"GoogleService-Info.plist":  "firebase",
	"firebase.json":             "firebase",
	".firebaserc":               "firebase",
	".gitignore":                "git",
	".gitattributes":            "git",
	".gitmodules":               "git",
	".gitkeep":                  "git",
	"CMakeLists.txt":            "cmake",
	"Makefile":                  "make",
	"makefile":                  "make",
	"GNUmakefile":               "make",
	"pom.xml":                   "apachemaven",
	"Jenkinsfile":               "jenkins",
	".gitlab-ci.yml":            "gitlab",
	"bitrise.yml":               "bitrise",
	".editorconfig":             "editorconfig",
	"renovate.json":             "renovate",
	"Fastfile":                  "fastlane",
	"Appfile":                   "fastlane",
	"Matchfile":                 "fastlane",
	"Pluginfile":                "fastlane",
}

var codeLanguages = stringSet("c", "clojure", "cpp", "csharp", "css", "dart", "elixir", "erlang", "fsharp", "go", "groovy", "haskell", "html", "java", "js", "julia", "kotlin", "lua", "objc", "ocaml", "perl", "php", "proto", "python", "r", "ruby", "rust", "scala", "solidity", "sql", "swift", "ts", "zig")

var buildNames = stringSet(".editorconfig", ".swiftlint.yml", "AndroidManifest.xml", "CMakeLists.txt", "Cargo.toml", "Cartfile", "Dockerfile", "Gemfile", "Info.plist", "Makefile", "Package.swift", "Podfile", "babel.config.js", "build.gradle", "build.gradle.kts", "build.xml", "detekt.yml", "go.mod", "gradle-wrapper.properties", "gradle.properties", "libs.versions.toml", "lint.xml", "package.json", "pom.xml", "proguard-rules.pro", "pyproject.toml", "settings.gradle", "settings.gradle.kts", "setup.cfg", "setup.py", "tsconfig.json", "vite.config.ts", "webpack.config.js")

var buildExtensions = stringSet("cmake", "entitlements", "pbxproj", "pro", "xcconfig", "xcscheme", "xcworkspacedata")

var dataLanguages = stringSet("json", "properties", "text", "toml", "xml", "yaml")

var moduleMarkers = stringSet("CMakeLists.txt", "Makefile", "makefile", "GNUmakefile", "Kconfig", "Cargo.toml", "Package.swift", "build.gradle", "build.gradle.kts", "go.mod", "package.json", "pom.xml", "pyproject.toml", "settings.gradle", "settings.gradle.kts", "setup.py")

var Kinds = []string{"source", "test", "build", "ci", "script", "data", "strings", "docs", "asset", "gen", "other"}

var extensionTypes = map[string][2]string{
	"swift":           {"swift", "Swift"},
	"kt":              {"kotlin", "Kotlin"},
	"kts":             {"kotlin", "Kotlin script"},
	"java":            {"openjdk", "Java"},
	"gradle":          {"gradle", "Gradle"},
	"groovy":          {"apachegroovy", "Groovy"},
	"py":              {"python", "Python"},
	"pyi":             {"python", "Python stubs"},
	"ipynb":           {"jupyter", "Jupyter notebook"},
	"js":              {"javascript", "JavaScript"},
	"mjs":             {"javascript", "JavaScript module"},
	"cjs":             {"javascript", "CommonJS"},
	"ts":              {"typescript", "TypeScript"},
	"mts":             {"typescript", "TypeScript module"},
	"cts":             {"typescript", "TypeScript"},
	"jsx":             {"react", "JSX"},
	"tsx":             {"react", "TSX"},
	"vue":             {"vuedotjs", "Vue"},
	"svelte":          {"svelte", "Svelte"},
	"astro":           {"astro", "Astro"},
	"go":              {"go", "Go"},
	"rs":              {"rust", "Rust"},
	"rb":              {"ruby", "Ruby"},
	"php":             {"php", "PHP"},
	"c":               {"c", "C"},
	"h":               {"c", "C header"},
	"cc":              {"cplusplus", "C++"},
	"cpp":             {"cplusplus", "C++"},
	"cxx":             {"cplusplus", "C++"},
	"hpp":             {"cplusplus", "C++ header"},
	"hh":              {"cplusplus", "C++ header"},
	"m":               {"code", "Objective-C"},
	"mm":              {"code", "Objective-C++"},
	"cs":              {"dotnet", "C#"},
	"fs":              {"fsharp", "F#"},
	"dart":            {"dart", "Dart"},
	"scala":           {"scala", "Scala"},
	"ex":              {"elixir", "Elixir"},
	"exs":             {"elixir", "Elixir script"},
	"erl":             {"erlang", "Erlang"},
	"hs":              {"haskell", "Haskell"},
	"clj":             {"clojure", "Clojure"},
	"cljs":            {"clojure", "ClojureScript"},
	"ml":              {"ocaml", "OCaml"},
	"lua":             {"lua", "Lua"},
	"pl":              {"perl", "Perl"},
	"r":               {"r", "R"},
	"jl":              {"julia", "Julia"},
	"zig":             {"zig", "Zig"},
	"sol":             {"solidity", "Solidity"},
	"sh":              {"gnubash", "Shell"},
	"bash":            {"gnubash", "Bash"},
	"zsh":             {"terminal", "Zsh"},
	"fish":            {"terminal", "Fish"},
	"bat":             {"terminal", "Batch"},
	"ps1":             {"terminal", "PowerShell"},
	"html":            {"html5", "HTML"},
	"htm":             {"html5", "HTML"},
	"css":             {"css", "CSS"},
	"scss":            {"sass", "SCSS"},
	"sass":            {"sass", "Sass"},
	"less":            {"less", "Less"},
	"svg":             {"svg", "SVG"},
	"md":              {"markdown", "Markdown"},
	"markdown":        {"markdown", "Markdown"},
	"mdx":             {"mdx", "MDX"},
	"json":            {"json", "JSON"},
	"jsonc":           {"json", "JSON with comments"},
	"json5":           {"json", "JSON5"},
	"yaml":            {"yaml", "YAML"},
	"yml":             {"yaml", "YAML"},
	"toml":            {"toml", "TOML"},
	"xml":             {"xml", "XML"},
	"graphql":         {"graphql", "GraphQL"},
	"gql":             {"graphql", "GraphQL"},
	"proto":           {"code", "Protocol Buffers"},
	"tf":              {"terraform", "Terraform"},
	"tfvars":          {"terraform", "Terraform variables"},
	"hcl":             {"terraform", "HCL"},
	"prisma":          {"prisma", "Prisma"},
	"nix":             {"nixos", "Nix"},
	"tex":             {"latex", "LaTeX"},
	"vim":             {"vim", "Vim script"},
	"cmake":           {"cmake", "CMake"},
	"mk":              {"make", "Makefile"},
	"mak":             {"make", "Makefile"},
	"dts":             {"settings", "Devicetree"},
	"dtsi":            {"settings", "Devicetree include"},
	"overlay":         {"settings", "Devicetree overlay"},
	"ld":              {"settings", "Linker script"},
	"lds":             {"settings", "Linker script"},
	"wasm":            {"webassembly", "WebAssembly"},
	"wat":             {"webassembly", "WebAssembly text"},
	"dockerfile":      {"docker", "Dockerfile"},
	"pbxproj":         {"xcode", "Xcode project"},
	"xcscheme":        {"xcode", "Xcode scheme"},
	"xcworkspacedata": {"xcode", "Xcode workspace"},
	"xcconfig":        {"xcode", "Xcode config"},
	"storyboard":      {"xcode", "Storyboard"},
	"xib":             {"xcode", "XIB"},
	"xcstrings":       {"xcode", "String catalog"},
	"plist":           {"apple", "Property list"},
	"entitlements":    {"apple", "Entitlements"},
	"strings":         {"apple", "Strings"},
	"stringsdict":     {"apple", "Strings dictionary"},
	"podspec":         {"cocoapods", "Podspec"},
	"sql":             {"database", "SQL"},
	"csv":             {"table", "CSV"},
	"tsv":             {"table", "TSV"},
	"properties":      {"settings", "Properties"},
	"ini":             {"settings", "INI"},
	"cfg":             {"settings", ""},
	"conf":            {"settings", ""},
	"env":             {"dotenv", ""},
	"txt":             {"text", "Text"},
	"rst":             {"text", "reStructuredText"},
	"adoc":            {"text", "AsciiDoc"},
	"log":             {"text", ""},
	"diff":            {"diff", "Diff"},
	"patch":           {"diff", "Patch"},
	"lock":            {"lock", ""},
	"lockfile":        {"lock", ""},
	"pem":             {"lock", ""},
	"p12":             {"lock", ""},
	"jks":             {"lock", ""},
	"keystore":        {"lock", ""},
	"png":             {"image", ""},
	"jpg":             {"image", ""},
	"jpeg":            {"image", ""},
	"gif":             {"image", ""},
	"webp":            {"image", ""},
	"heic":            {"image", ""},
	"avif":            {"image", ""},
	"ico":             {"image", ""},
	"icns":            {"image", ""},
	"bmp":             {"image", ""},
	"tif":             {"image", ""},
	"tiff":            {"image", ""},
	"ttf":             {"font", ""},
	"otf":             {"font", ""},
	"woff":            {"font", ""},
	"woff2":           {"font", ""},
	"mp3":             {"media", ""},
	"wav":             {"media", ""},
	"m4a":             {"media", ""},
	"aac":             {"media", ""},
	"ogg":             {"media", ""},
	"mp4":             {"media", ""},
	"mov":             {"media", ""},
	"webm":            {"media", ""},
	"lottie":          {"media", ""},
	"riv":             {"media", ""},
	"zip":             {"archive", ""},
	"gz":              {"archive", ""},
	"tgz":             {"archive", ""},
	"tar":             {"archive", ""},
	"jar":             {"archive", ""},
	"aar":             {"archive", ""},
}

var iconPaths = []struct {
	pattern *regexp.Regexp
	icon    string
}{
	{regexp.MustCompile("(^|/)\\.github/workflows/"), "githubactions"},
	{regexp.MustCompile("(^|/)\\.github/dependabot\\.ya?ml$"), "dependabot"},
	{regexp.MustCompile("(^|/)\\.circleci/"), "circleci"},
	{regexp.MustCompile("(^|/)fastlane/"), "fastlane"},
	{regexp.MustCompile("\\.(xcodeproj|xcworkspace)/"), "xcode"},
	{regexp.MustCompile("(^|/)\\.env(\\.[^/]*)?$"), "dotenv"},
	{regexp.MustCompile("(^|/)(\\.eslintrc[^/]*|eslint\\.config\\.\\w+)$"), "eslint"},
	{regexp.MustCompile("(^|/)(\\.prettierrc[^/]*|prettier\\.config\\.\\w+)$"), "prettier"},
	{regexp.MustCompile("(^|/)((Dockerfile|Containerfile)\\.[^/]+|(docker-)?compose(\\.[\\w-]+)?\\.ya?ml)$"), "docker"},
}

var generatedPattern = regexp.MustCompile("(^|/)(package-lock\\.json|npm-shrinkwrap\\.json|yarn\\.lock|pnpm-lock\\.yaml|bun\\.lockb?|deno\\.lock|Podfile\\.lock|Package\\.resolved|Cartfile\\.resolved|Cargo\\.lock|poetry\\.lock|uv\\.lock|pdm\\.lock|Pipfile\\.lock|Gemfile\\.lock|composer\\.lock|pubspec\\.lock|mix\\.lock|flake\\.lock|packages\\.lock\\.json|\\.terraform\\.lock\\.hcl|gradle\\.lockfile|go\\.sum)$|(^|/)(generated|DerivedData|Pods|node_modules|dist)/|\\.(min\\.js|min\\.css|map|pb\\.go|g\\.dart)$|_pb2\\.py$|\\.generated\\.\\w+$")

var testPattern = regexp.MustCompile("(^|/)(test|tests|__tests__|spec|specs|androidTest|testFixtures|[A-Za-z]*Tests?|[a-z]+Test)/|(Test|Tests|Spec|_test|_spec|\\.test|\\.spec)\\.\\w+$|(^|/)test_[^/]+\\.py$")

var ciPattern = regexp.MustCompile("(^|/)(\\.github/workflows|\\.circleci|\\.buildkite|fastlane|ci)/|(^|/)(\\.gitlab-ci\\.yml|Jenkinsfile|bitrise\\.yml|azure-pipelines\\.yml|\\.travis\\.yml|codemagic\\.yaml|Fastfile)$")

var stringsPattern = regexp.MustCompile("(^|/)(values[^/]*/strings\\.xml|[^/]+\\.lproj/|[Tt]ranslations/|locales?/|i18n/|l10n/)|\\.(strings|stringsdict|xcstrings|po|arb)$")

var assetPattern = regexp.MustCompile("\\.(png|jpe?g|gif|webp|heic|ico|icns|bmp|tiff?|pdf|ttf|otf|woff2?|mp3|wav|m4a|mp4|mov|lottie|riv)$|\\.(imageset|colorset|appiconset|dataset|symbolset|xcassets)/|(^|/)(lotties?|animations)/[^/]+\\.json$")
