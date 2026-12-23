package main

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// A change keeps one home between launches, in ~/.cache/review-lens/reviews/<id>/: the address its page is served
// at, the chat, the reader's notes and viewed files, and the threads. With the same address, a tab left open
// reconnects to the next server for the change and keeps its place, and the browser keeps what it stores for it.

// ReviewID names a change the same way at every launch: a pull request by its number, a range by its ends.
func ReviewID(s *Source) string { return shortHash(repoName(s) + "|" + s.Key) }

func isPullRequest(s *Source) bool { return strings.HasPrefix(s.Key, "pr:") }

func reviewHome(id string) string { return filepath.Join(CacheDir(), "reviews", id) }

type reviewAddress struct {
	Port  int    `json:"port"`
	Token string `json:"token"`
}

func loadReviewFile(id, name string, v any) bool {
	raw, err := os.ReadFile(filepath.Join(reviewHome(id), name))
	return err == nil && json.Unmarshal(raw, v) == nil
}

// saveReviewFile writes a file of the change's home whole, readable only by its owner: it holds a page's token,
// code, or what was said.
func saveReviewFile(id, name string, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return writeReviewFile(filepath.Join(reviewHome(id), name), raw)
}

func writeReviewFile(path string, raw []byte) error {
	folder := filepath.Dir(path)
	if err := os.MkdirAll(folder, 0700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(folder, ".save-")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err = tmp.Chmod(0600); err == nil {
		_, err = tmp.Write(raw)
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// saveShared writes a file of the change's home that a second server of the change may write as well, such as one for
// a trial with --port. was is this server's own version, as it last read or wrote it: what it changed since goes into
// the file, and what the other one wrote there stays. It gives what the file has now.
func saveShared(path string, v any, was *[]byte) ([]byte, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, err
	}
	lock, err := os.OpenFile(filepath.Join(filepath.Dir(path), ".lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return nil, err
	}
	out := raw
	if theirs, err := os.ReadFile(path); err == nil && !bytes.Equal(theirs, *was) {
		var before, here, there any
		_ = json.Unmarshal(*was, &before)
		if json.Unmarshal(raw, &here) == nil && json.Unmarshal(theirs, &there) == nil {
			if out, err = json.Marshal(merged(before, here, there)); err != nil {
				return nil, err
			}
		}
	}
	if err := writeReviewFile(path, out); err != nil {
		return nil, err
	}
	*was = raw
	return out, nil
}

// merged is a JSON value that two sides changed since base: what either changed, and mine where both changed the same.
// nil is a value that isn't there.
func merged(base, mine, theirs any) any {
	switch {
	case reflect.DeepEqual(base, theirs), reflect.DeepEqual(mine, theirs):
		return mine
	case reflect.DeepEqual(base, mine):
		return theirs
	}
	// A file that one side took the last note from still gets the note that the other put there.
	if holdsItems(base) && (mine == nil && holdsItems(theirs) || theirs == nil && holdsItems(mine)) {
		if left := mergedItems(asMap(base), asMap(mine), asMap(theirs)); len(left) > 0 {
			return left
		}
		return nil
	}
	switch mine := mine.(type) {
	case map[string]any:
		if theirs, ok := theirs.(map[string]any); ok {
			return mergedItems(asMap(base), mine, theirs)
		}
	case []any:
		if theirs, ok := theirs.([]any); ok {
			// By what each item is called, whichever place it has: its id, or the item itself.
			out, done := []any{}, map[string]bool{}
			before, here, there := itemsByName(asSlice(base)), itemsByName(mine), itemsByName(theirs)
			for _, item := range slices.Concat(mine, theirs) {
				name := itemName(item)
				if v := merged(before[name], here[name], there[name]); v != nil && !done[name] {
					out = append(out, v)
				}
				done[name] = true
			}
			return out
		}
	case float64:
		if theirs, ok := theirs.(float64); ok {
			return max(mine, theirs) // a counter goes on from the higher one, and a time is the later one
		}
	}
	return mine
}

func mergedItems(base, mine, theirs map[string]any) map[string]any {
	out := map[string]any{}
	for _, side := range []map[string]any{mine, theirs} {
		for key := range side {
			if v := merged(base[key], mine[key], theirs[key]); v != nil {
				out[key] = v
			}
		}
	}
	return out
}

// holdsItems says that a value is there only for what it holds by name, such as the notes of a file. An item, such as
// a note, has words and numbers of its own.
func holdsItems(v any) bool {
	items := asMap(v)
	for _, item := range items {
		if _, ok := item.(map[string]any); !ok {
			return false
		}
	}
	return len(items) > 0
}

func itemName(item any) string {
	if id, ok := asMap(item)["id"]; ok {
		return fmt.Sprint(id)
	}
	raw, _ := json.Marshal(item)
	return string(raw)
}

func itemsByName(items []any) map[string]any {
	out := map[string]any{}
	for _, item := range items {
		out[itemName(item)] = item
	}
	return out
}

// reviewPort is where a change is served first: the same port for it every time, spread over the 100 ports from
// ServePort so that two changes rarely ask for the same one.
func reviewPort(id string) int {
	sum := sha1.Sum([]byte(id))
	return ServePort + int(binary.BigEndian.Uint32(sum[:4])%100)
}

// claimAddress listens where the change was served before, or at its own port. A server of the same change still
// there is asked to stop, to hand over: it saved what it holds, and its tabs reconnect to this one. Aside, it leaves
// that server its address and takes another. It says whether the change had been served before, when a tab of it may
// still be open.
func claimAddress(id string, explicit *int, aside bool) (net.Listener, reviewAddress, bool, error) {
	var addr reviewAddress
	had := loadReviewFile(id, "address.json", &addr) && addr.Port > 0
	listen := func(port int) (net.Listener, error) {
		return net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", port))
	}
	if explicit != nil {
		l, err := listen(*explicit)
		if err != nil && *explicit > 0 && handOver(id, *explicit) {
			l, err = listen(*explicit)
		}
		if err != nil {
			return nil, addr, had, fmt.Errorf("port %d is unavailable: %w", *explicit, err)
		}
		return l, addr, had, nil
	}
	tried := map[int]bool{}
	first := []int{reviewPort(id)}
	if had {
		first = append([]int{addr.Port}, first...)
	}
	if aside {
		first = nil
	}
	for _, port := range first {
		if tried[port] {
			continue
		}
		tried[port] = true
		l, err := listen(port)
		if err != nil && handOver(id, port) {
			l, err = listen(port)
		}
		if err == nil {
			addr.Port = port
			return l, addr, had, nil
		}
	}
	for k := 0; k < 100; k++ {
		port := ServePort + (reviewPort(id)-ServePort+k)%100
		if tried[port] {
			continue
		}
		if l, err := listen(port); err == nil {
			addr.Port = port
			return l, addr, had, nil
		}
	}
	return nil, addr, had, fmt.Errorf("no free port from %d to %d; pass --port", ServePort, ServePort+99)
}

// keepAddress remembers where the change is served, for its next server and its tabs. A second server leaves the first
// one its address.
func keepAddress(id string, h *Hub) error {
	if h.beside {
		return nil
	}
	return saveReviewFile(id, "address.json", reviewAddress{Port: h.Port, Token: h.PageToken})
}

// handOver asks the server of the same change at the port to stop, and waits for the port to be free.
func handOver(id string, port int) bool {
	s, err := readSession(filepath.Join(CacheDir(), "serve", strconv.Itoa(port)+".json"))
	if err != nil || asString(s["review"]) != id || !ProcessAlive(asInt(s["pid"])) {
		return false
	}
	if _, err := AgentCall(context.Background(), s, "POST", "/agent/stop", map[string]any{}, 10*time.Second); err != nil {
		var gone *AgentGone
		if !errors.As(err, &gone) {
			return false
		}
	}
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if l, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", port)); err == nil {
			l.Close()
			return true
		}
	}
	return false
}

// LiveReview is the session of a server that serves the change now, if one does.
func LiveReview(id string) map[string]any {
	var addr reviewAddress
	if !loadReviewFile(id, "address.json", &addr) || addr.Port == 0 {
		return nil
	}
	s, err := readSession(filepath.Join(CacheDir(), "serve", strconv.Itoa(addr.Port)+".json"))
	if err != nil || asString(s["review"]) != id || !ProcessAlive(asInt(s["pid"])) {
		return nil
	}
	return s
}

// buildID tells one version of a page's diff from another: a tab whose page has another reloads.
func buildID(data map[string]any) string {
	meta := asMap(data["meta"])
	key := asString(meta["base"]) + "|" + asString(meta["head"])
	for _, f := range asSlice(data["files"]) {
		key += "|" + asString(asMap(f)["hash"])
	}
	return shortHash(key)
}
