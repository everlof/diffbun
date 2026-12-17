package main

import (
	"context"
	"crypto/sha1"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

// A change keeps one home between launches, in ~/.cache/review-lens/reviews/<id>/: the address its page is served
// at, the chat, the reader's notes and viewed files, and the threads. With the same address, a tab left open
// reconnects to the next server for the change and keeps its place, and the browser keeps what it stores for it.

// ReviewID names a change the same way at every launch: a pull request by its number, a range by its ends.
func ReviewID(s *Source) string { return shortHash(repoName(s) + "|" + s.Key) }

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
	folder := reviewHome(id)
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
	return os.Rename(tmp.Name(), filepath.Join(folder, name))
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

// keepAddress remembers where the change is served, for its next server and its tabs.
func keepAddress(id string, h *Hub, aside bool) error {
	if aside {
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
