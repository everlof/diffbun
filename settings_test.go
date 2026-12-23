package main

import (
	"encoding/json"
	"html"
	"regexp"
	"strings"
	"testing"
)

func pageSettings(t *testing.T, page string) map[string]any {
	t.Helper()
	m := regexp.MustCompile(`^<!doctype html>\s*<html lang="en" data-settings="([^"]*)">`).FindStringSubmatch(page)
	if m == nil {
		return nil
	}
	settings := map[string]any{}
	if err := json.Unmarshal([]byte(html.UnescapeString(m[1])), &settings); err != nil {
		t.Fatal(err)
	}
	return settings
}

func TestSettingsFollowTheReaderToEveryChange(t *testing.T) {
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	t.Setenv("TYPESAFE_API_KEY", "")
	one, two := testServer(t, ""), testServer(t, "https://review.example.ts.net")
	get := func(s *LensServer, headers map[string]string) map[string]any {
		t.Helper()
		w := serverRequest(t, s, "GET", "/", "", headers)
		if w.Code != 200 || !strings.Contains(w.Body.String(), "</html>") {
			t.Fatal(w.Code)
		}
		return pageSettings(t, w.Body.String())
	}
	keep := func(s *LensServer, body string, headers map[string]string) int {
		t.Helper()
		sent := map[string]string{"X-Lens-Token": s.Hub.PageToken}
		for k, v := range headers {
			sent[k] = v
		}
		return serverRequest(t, s, "POST", "/api/settings", body, sent).Code
	}
	if got := get(one, nil); got == nil || len(got) != 0 {
		t.Fatalf("a page knows that its server keeps settings before it has any: %v", got)
	}
	// Two pages, each with a change of its own: neither loses the other's.
	if a, b := keep(one, `{"theme": "dark", "wrap": true, "odd": {"x": 1}}`, nil), keep(two, `{"view": "split \"><i>", "wrap": false}`, nil); a != 200 || b != 200 {
		t.Fatal(a, b)
	}
	for _, s := range []*LensServer{one, two} {
		got := get(s, nil)
		if got["theme"] != "dark" || got["view"] != `split "><i>` || got["wrap"] != false || got["odd"] != nil || asFloat(got["at"]) <= 0 {
			t.Fatalf("settings: %v", got)
		}
	}
	// Someone who sees the page through a proxy has settings of their own.
	for name, headers := range map[string]map[string]string{"proxy": {"Host": "review.example.ts.net"}, "tailnet": {"Tailscale-User-Login": "person@example.com"}} {
		if got := get(two, headers); got != nil {
			t.Errorf("%s: got the reader's settings: %v", name, got)
		}
		if code := keep(two, `{"theme": "light"}`, headers); code != 404 {
			t.Errorf("%s: kept as the reader's settings: %d", name, code)
		}
	}
	if w := serverRequest(t, one, "POST", "/api/settings", `{"theme": "light"}`, nil); w.Code != 403 {
		t.Fatalf("kept without the page's token: %d", w.Code)
	}
	if got := get(one, nil)["theme"]; got != "dark" {
		t.Fatalf("theme: %v", got)
	}
	// The frame that shows while a page is made has them too.
	frame, err := renderLoadingPage("token", true)
	if err != nil || !strings.HasPrefix(string(frame), pageStart) {
		t.Fatal("the loading page can't carry the settings", err)
	}
}
