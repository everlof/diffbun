package main

import (
	"encoding/json"
	"html"
	"io"
	"net/http"
	"strconv"
	"sync"
)

// The settings that follow the reader from change to change, such as the theme and the side by side view. A browser
// keeps a page's settings by its address, and each change is served at its own, so the server keeps these for all of
// them, in ~/.cache/review-lens/reviews/settings.json. A page gets them on its root element, before it draws, and sends
// what the reader changes.

const settingsFile = "settings.json"

var settingsMu sync.Mutex

func loadSettings() map[string]any {
	var settings map[string]any
	if !loadReviewFile("", settingsFile, &settings) || settings == nil {
		return map[string]any{}
	}
	return settings
}

// keepSettings adds what a page changed to the rest, so pages open at the same time keep each other's.
func keepSettings(changed map[string]any) error {
	settingsMu.Lock()
	defer settingsMu.Unlock()
	settings := loadSettings()
	for name, value := range changed {
		switch value.(type) {
		case bool, float64, string:
			settings[name] = value
		}
	}
	settings["at"] = now()
	return saveReviewFile("", settingsFile, settings)
}

func settingsAttribute() string {
	raw, err := json.Marshal(loadSettings())
	if err != nil {
		return ""
	}
	return ` data-settings="` + html.EscapeString(string(raw)) + `"`
}

const pageStart = "<!doctype html>\n<html lang=\"en\"" // of every page, from assets/report.html

// servePage sends a page with the reader's settings on its root element.
func servePage(w http.ResponseWriter, page, settings string) {
	start := 0
	if settings != "" && len(page) > len(pageStart) && page[:len(pageStart)] == pageStart {
		start = len(pageStart)
	} else {
		settings = ""
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Length", strconv.Itoa(len(page)+len(settings)))
	_, _ = io.WriteString(w, page[:start]+settings)
	_, _ = io.WriteString(w, page[start:])
}
