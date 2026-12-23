package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
)

func runRender(argv []string) error {
	const usage = "usage: review-lens render DATA.json -o PAGE.html"
	var input, output string
	for i := 0; i < len(argv); i++ {
		arg := argv[i]
		switch {
		case arg == "--help" || arg == "-h":
			fmt.Println(usage)
			return nil
		case arg == "-o" || arg == "--output":
			i++
			if i >= len(argv) {
				return errors.New(usage)
			}
			output = argv[i]
		case strings.HasPrefix(arg, "--output="), strings.HasPrefix(arg, "-o="):
			_, output, _ = strings.Cut(arg, "=")
		case strings.HasPrefix(arg, "-") || input != "":
			return errors.New(usage)
		default:
			input = arg
		}
	}
	if input == "" || output == "" {
		return errors.New(usage)
	}
	raw, err := os.ReadFile(expandHome(input))
	if err != nil {
		return err
	}
	var data map[string]any
	if err := json.Unmarshal(raw, &data); err != nil {
		return fmt.Errorf("read report data: %w", err)
	}
	meta, ok := data["meta"].(map[string]any)
	if !ok {
		return errors.New("report data must contain a meta object")
	}
	if _, ok := data["files"].([]any); !ok {
		return errors.New("report data must contain a files array")
	}
	// A saved report must not reconnect to an old live session.
	delete(meta, "host")
	page, err := RenderPage(data)
	if err != nil {
		return err
	}
	return writeArtifact(output, page)
}
