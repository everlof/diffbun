package main

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

//go:embed ai_prompts.json
var aiPromptsJSON []byte
var aiPrompts = func() map[string]any {
	var m map[string]any
	if err := json.Unmarshal(aiPromptsJSON, &m); err != nil {
		panic(err)
	}
	return m
}()
var aiHTTPClient = &http.Client{Timeout: 180 * time.Second, CheckRedirect: func(req *http.Request, via []*http.Request) error { return http.ErrUseLastResponse }}
var jevAPI = "https://api.typesafe.ai/v1/systemone"

const JevPrice = 0.042
const JevContext = 20

func aiLog(a *Args) io.Writer {
	if a.Log != nil {
		return a.Log
	}
	return os.Stderr
}

func CacheKey(params map[string]any) string {
	data := cloneMap(params)
	data["v"] = 1
	h := sha256.Sum256([]byte(canonicalJSON(data)))
	return hex.EncodeToString(h[:])
}
func cachePath(key string) string {
	if len(key) < 2 {
		return ""
	}
	return filepath.Join(CacheDir(), "ai", key[:2], key+".json")
}
func ReadCache(key string) map[string]any {
	b, e := os.ReadFile(cachePath(key))
	if e != nil {
		return nil
	}
	var m map[string]any
	if json.Unmarshal(b, &m) != nil || asMap(m["reply"]) == nil {
		return nil
	}
	return m
}
func WriteCache(key string, reply, usage map[string]any) {
	path := cachePath(key)
	if path == "" {
		return
	}
	b, e := compactJSON(map[string]any{"reply": reply, "usage": usage})
	if e != nil {
		return
	}
	if os.MkdirAll(filepath.Dir(path), 0700) != nil {
		return
	}
	f, e := os.CreateTemp(filepath.Dir(path), ".reply-*")
	if e != nil {
		return
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	_, e = f.Write(b)
	ce := f.Close()
	if e == nil && ce == nil {
		_ = os.Rename(tmp, path)
	}
}

type apiError struct {
	Status int
	Detail string
}

func (e *apiError) Error() string { return fmt.Sprintf("HTTP %d: %s", e.Status, e.Detail) }
func apiRequest(method, url string, body any, headers map[string]string) ([]byte, error) {
	var payload []byte
	var err error
	if body != nil {
		payload, err = compactJSON(body)
		if err != nil {
			return nil, err
		}
	}
	for attempt := 0; attempt < 6; attempt++ {
		req, e := http.NewRequest(method, url, bytes.NewReader(payload))
		if e != nil {
			return nil, e
		}
		req.Header.Set("Content-Type", "application/json")
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, e := aiHTTPClient.Do(req)
		if e != nil {
			return nil, fmt.Errorf("couldn't reach API: %w", e)
		}
		data, e := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
		resp.Body.Close()
		if e != nil {
			return nil, e
		}
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			return data, nil
		}
		detail := clipText(string(data), 300)
		for _, name := range []string{"Authorization", "X-Api-Key"} {
			v := headers[name]
			if v != "" {
				detail = strings.ReplaceAll(detail, v, "[redacted]")
				detail = strings.ReplaceAll(detail, strings.TrimPrefix(v, "Bearer "), "[redacted]")
			}
		}
		err = &apiError{resp.StatusCode, detail}
		if resp.StatusCode != 429 && resp.StatusCode < 500 {
			return nil, err
		}
		if attempt == 5 {
			break
		}
		wait := float64(int(1) << attempt)
		if n, e := strconv.ParseFloat(resp.Header.Get("Retry-After"), 64); e == nil {
			wait = n
		}
		time.Sleep(time.Duration(min(30, max(0, wait)) * float64(time.Second)))
	}
	return nil, err
}
func JevCall(body map[string]any, key string) (map[string]any, error) {
	if key == "" {
		return nil, fmt.Errorf("Jev needs TYPESAFE_API_KEY")
	}
	b, e := apiRequest("POST", jevAPI, body, map[string]string{"Authorization": "Bearer " + key})
	if e != nil {
		return nil, e
	}
	var data map[string]any
	if e = json.Unmarshal(b, &data); e != nil {
		return nil, fmt.Errorf("TypeSafe returned invalid JSON: %w", e)
	}
	return data, nil
}
func anthropicRequest(method, path string, body map[string]any, beta bool) ([]byte, error) {
	headers := map[string]string{"Anthropic-Version": "2023-06-01"}
	if key := os.Getenv("ANTHROPIC_API_KEY"); key != "" {
		headers["X-Api-Key"] = key
	} else if token := os.Getenv("ANTHROPIC_AUTH_TOKEN"); token != "" {
		headers["Authorization"] = "Bearer " + token
	} else {
		return nil, fmt.Errorf("--ai needs ANTHROPIC_API_KEY or ANTHROPIC_AUTH_TOKEN")
	}
	if beta {
		headers["Anthropic-Beta"] = "server-side-fallback-2026-07-01"
	}
	base := os.Getenv("ANTHROPIC_BASE_URL")
	if base == "" {
		base = "https://api.anthropic.com"
	}
	return apiRequest(method, strings.TrimRight(base, "/")+path, body, headers)
}
