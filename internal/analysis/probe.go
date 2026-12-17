package analysis

import (
	"fmt"
	"regexp"
	"strings"
)

// Program is prepared from an immutable source blob. Only an adapter can
// choose the executable and arguments. Values come from validated integers.
type Program struct {
	Name, Filename, Contents string
	Argv                     []string
}

// Keep the first runner narrow enough to prove the input goes directly to
// this comparison. Accept one standalone Swift function, with an Int or Bool
// result. Recheck the entire file on reruns, including after a force push.
var swiftProbeSource = regexp.MustCompile(`\A(?:\s|//[^\r\n]*[\r\n])*(?:(?:public|internal|private)\s+)?func\s+([A-Za-z_][A-Za-z_0-9]*)\s*\(\s*_\s+([A-Za-z_][A-Za-z_0-9]*)\s*:\s*Int\s*\)\s*->\s*(Int|Bool)\s*\{\s*(?:return\s+)?([A-Za-z_][A-Za-z_0-9]*)\s*(?:<=?|>=?)\s*[0-9]+(?:\s+\?\s+(-?[0-9]+)\s*:\s*-?[0-9]+)?\s*;?\s*\}\s*\z`)

func swiftProbe(source []byte, inputs []int64) (Program, bool) {
	if len(source) > 64<<10 {
		return Program{}, false
	}
	parts := swiftProbeSource.FindSubmatch(source)
	if parts == nil || string(parts[2]) != string(parts[4]) || (string(parts[3]) == "Int") != (len(parts[5]) != 0) {
		return Program{}, false
	}
	name := string(parts[1])
	p := Program{Name: name, Filename: "main.swift", Argv: []string{"/usr/bin/swift", "main.swift"}}
	if len(inputs) > 0 {
		var code strings.Builder
		code.Write(source)
		for _, v := range inputs {
			fmt.Fprintf(&code, "\nSwift.print(%s(%d))\n", name, v)
		}
		p.Contents = code.String()
	}
	return p, true
}
