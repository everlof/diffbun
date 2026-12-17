package main

import (
	"fmt"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// A dependency summary supplements the raw diff. Integrity, source and peer
// resolution changes remain visible there; this view compares package versions.
func lockPackages(path string, data []byte) (map[string]string, error) {
	result := map[string]string{}
	if data == nil {
		return result, nil
	}
	versions := map[string]map[string]bool{}
	add := func(name, version string) {
		if name == "" || version == "" {
			return
		}
		if versions[name] == nil {
			versions[name] = map[string]bool{}
		}
		versions[name][version] = true
	}
	name := filepath.Base(path)
	if name == "package-lock.json" || name == "npm-shrinkwrap.json" || name == "composer.lock" || name == "Package.resolved" {
		decoded, err := parseJSON(data)
		if err != nil {
			return nil, fmt.Errorf("invalid lockfile JSON; inspect the source diff")
		}
		root, ok := decoded.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("unrecognized lockfile structure")
		}
		recognized := false
		switch name {
		case "package-lock.json", "npm-shrinkwrap.json":
			if packages, ok := root["packages"].(map[string]any); ok {
				recognized = true
				for location, value := range packages {
					if location == "" {
						continue
					}
					pkg := asMap(value)
					n := asString(pkg["name"])
					if n == "" {
						_, n, _ = strings.Cut(location, "node_modules/")
						if i := strings.LastIndex(n, "node_modules/"); i >= 0 {
							n = n[i+13:]
						}
					}
					add(n, asString(pkg["version"]))
				}
			} else if packages, ok := root["dependencies"].(map[string]any); ok {
				recognized = true
				var visit func(map[string]any, int)
				visit = func(deps map[string]any, depth int) {
					if depth > 40 {
						return
					}
					for n, v := range deps {
						pkg := asMap(v)
						add(n, asString(pkg["version"]))
						visit(asMap(pkg["dependencies"]), depth+1)
					}
				}
				visit(packages, 0)
			}
		case "composer.lock":
			for _, key := range []string{"packages", "packages-dev"} {
				if packages, ok := root[key].([]any); ok {
					recognized = true
					for _, v := range packages {
						pkg := asMap(v)
						add(asString(pkg["name"]), asString(pkg["version"]))
					}
				}
			}
		case "Package.resolved":
			pins, ok := root["pins"].([]any)
			if !ok {
				pins, ok = asMap(root["object"])["pins"].([]any)
			}
			recognized = ok
			for _, v := range pins {
				pkg := asMap(v)
				n := asString(pkg["identity"])
				if n == "" {
					n = asString(pkg["package"])
				}
				state := asMap(pkg["state"])
				version := asString(state["version"])
				if version == "" {
					version = asString(state["revision"])
				}
				add(n, version)
			}
		}
		if !recognized {
			return nil, fmt.Errorf("unrecognized lockfile structure; inspect the source diff")
		}
	} else {
		text := strings.ReplaceAll(string(data), "\r\n", "\n")
		recognized := false
		switch name {
		case "Cargo.lock", "poetry.lock", "uv.lock":
			var n, v string
			flush := func() { add(n, v); n, v = "", "" }
			for line := range strings.SplitSeq(text, "\n") {
				line = strings.TrimSpace(line)
				if strings.HasPrefix(line, "[") {
					flush()
					if line == "[[package]]" {
						recognized = true
					}
					continue
				}
				key, value, ok := strings.Cut(line, "=")
				if !ok {
					continue
				}
				value = lockString(value)
				switch strings.TrimSpace(key) {
				case "name":
					n = value
				case "version":
					v = value
				}
			}
			flush()
		case "yarn.lock":
			var selectors []string
			for line := range strings.SplitSeq(text, "\n") {
				if strings.HasPrefix(line, "# yarn lockfile v1") || strings.HasPrefix(line, "__metadata:") {
					recognized = true
				}
				if len(line) > 0 && line[0] != ' ' && line[0] != '#' && strings.HasSuffix(line, ":") {
					heading := strings.TrimSuffix(line, ":")
					heading = lockString(heading)
					selectors = strings.Split(heading, ",")
					continue
				}
				trimmed := strings.TrimSpace(line)
				if strings.HasPrefix(trimmed, "version ") || strings.HasPrefix(trimmed, "version:") {
					version := lockString(strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(trimmed, "version"), ":")))
					for _, selector := range selectors {
						selector = lockString(selector)
						if len(selector) < 2 {
							continue
						}
						at := strings.Index(selector[1:], "@")
						if at >= 0 {
							add(selector[:at+1], version)
						}
					}
				}
			}
		case "pnpm-lock.yaml":
			packages := false
			for line := range strings.SplitSeq(text, "\n") {
				if strings.HasPrefix(line, "lockfileVersion:") {
					recognized = true
				}
				if line == "packages:" {
					packages = true
					continue
				}
				if len(line) > 0 && line[0] != ' ' && line[0] != '#' {
					packages = false
				}
				if !packages || !strings.HasPrefix(line, "  ") || strings.HasPrefix(line, "   ") || !strings.HasSuffix(line, ":") {
					continue
				}
				key := lockString(strings.TrimSuffix(strings.TrimSpace(line), ":"))
				n, version := pnpmPackage(key)
				add(n, version)
			}
		}
		if !recognized {
			return nil, fmt.Errorf("unrecognized lockfile version; inspect the source diff")
		}
	}
	for n, values := range versions {
		list := make([]string, 0, len(values))
		for v := range values {
			list = append(list, v)
		}
		sort.Strings(list)
		result[n] = strings.Join(list, ", ")
	}
	return result, nil
}

func pnpmPackage(key string) (string, string) {
	key = strings.TrimPrefix(key, "/")
	start := 0
	if strings.HasPrefix(key, "@") {
		scope := strings.IndexByte(key, '/')
		if scope < 0 {
			return "", ""
		}
		start = scope + 1
	}
	separator := strings.IndexAny(key[start:], "/@")
	if separator < 0 {
		return "", ""
	}
	separator += start
	version := key[separator+1:]
	if peer := strings.IndexAny(version, "(_"); peer >= 0 {
		version = version[:peer]
	}
	return key[:separator], version
}

func lockString(value string) string {
	value = strings.TrimSpace(value)
	if unquoted, err := strconv.Unquote(value); err == nil {
		return unquoted
	}
	if len(value) >= 2 && value[0] == '\'' && value[len(value)-1] == '\'' {
		return strings.ReplaceAll(value[1:len(value)-1], "''", "'")
	}
	return value
}
