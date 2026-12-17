package main

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"io"
)

func writePreviewRuntimes(out *bytes.Buffer, data map[string]any) error {
	needed := map[string]bool{}
	for _, value := range asSlice(data["files"]) {
		file := asMap(value)
		switch formatted := file["formatted"].(type) {
		case *FormattedPreview:
			if formatted.Kind == "markdown" && formatted.Note == "" {
				needed["markdown"] = true
			}
		case map[string]any:
			if formatted["kind"] == "markdown" && asString(formatted["note"]) == "" {
				needed["markdown"] = true
			}
		}
		if file["pdf"] != nil {
			needed["pdf"], needed["pdf-worker"] = true, true
		}
		// BuildData holds structs, while `render` reads ordinary JSON maps.
		switch diagrams := file["diagrams"].(type) {
		case []DiagramPreview:
			for _, diagram := range diagrams {
				needed[diagram.Kind] = true
			}
		case []any:
			for _, diagram := range diagrams {
				needed[asString(asMap(diagram)["kind"])] = true
			}
		}
	}
	licenses := map[string]string{}
	for _, name := range []string{"dot", "mermaid", "pdf", "pdf-worker", "markdown"} {
		if !needed[name] {
			continue
		}
		data, err := pageAssets.ReadFile("assets/vendor/" + name + ".js.gz")
		if err != nil {
			return err
		}
		if name == "markdown" {
			// Render Markdown on the first pass, before measuring cards. A late module
			// import would move the next file while the reader is already looking at it.
			reader, err := gzip.NewReader(bytes.NewReader(data))
			if err != nil {
				return err
			}
			out.WriteString(`<script id="preview-runtime-markdown">`)
			_, err = io.Copy(out, reader)
			reader.Close()
			if err != nil {
				return err
			}
			out.WriteByte('\n')
		} else {
			out.WriteString(`<script type="application/octet-stream" id="preview-runtime-` + name + `">`)
			out.WriteString(base64.StdEncoding.EncodeToString(data))
		}
		out.WriteString("</script>\n")
		license, err := pageAssets.ReadFile("assets/vendor/" + name + ".LICENSE")
		if err != nil {
			return err
		}
		licenses[name] = string(license)
	}
	if len(licenses) > 0 {
		raw, err := json.Marshal(licenses)
		if err != nil {
			return err
		}
		out.WriteString(`<script type="application/json" id="preview-licenses">`)
		writeScriptJSON(out, raw)
		out.WriteString("</script>\n")
	}
	return nil
}
