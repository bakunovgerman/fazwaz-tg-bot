package main

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestReadConfigValidation(t *testing.T) {
	valid := config{ClientToken: "123:abc", ManagerToken: "456:def", Managers: []int64{42}, BackendURL: "http://127.0.0.1:8080/", ImagesRoot: t.TempDir()}
	cases := []struct {
		name   string
		change func(*config)
		valid  bool
	}{
		{"valid", func(*config) {}, true},
		{"ipv6", func(c *config) { c.BackendURL = "http://[::1]:8080" }, true},
		{"same bot", func(c *config) { c.ManagerToken = "123:other" }, false},
		{"invalid token", func(c *config) { c.ClientToken = "bad" }, false},
		{"no managers", func(c *config) { c.Managers = nil }, false},
		{"duplicate managers", func(c *config) { c.Managers = []int64{42, 42} }, false},
		{"invalid manager", func(c *config) { c.Managers = []int64{0} }, false},
		{"remote backend", func(c *config) { c.BackendURL = "http://example.com" }, false},
		{"https backend", func(c *config) { c.BackendURL = "https://127.0.0.1" }, false},
		{"backend path", func(c *config) { c.BackendURL = "http://127.0.0.1/api" }, false},
		{"backend query", func(c *config) { c.BackendURL = "http://127.0.0.1/?x=1" }, false},
		{"backend user", func(c *config) { c.BackendURL = "http://user@127.0.0.1" }, false},
		{"relative images", func(c *config) { c.ImagesRoot = "images" }, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := valid
			tc.change(&cfg)
			data, err := json.Marshal(cfg)
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(t.TempDir(), "config.json")
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			got, err := readConfig(path)
			if (err == nil) != tc.valid {
				t.Fatalf("config error = %v", err)
			}
			if tc.valid && strings.HasSuffix(got.BackendURL, "/") {
				t.Fatalf("URL not normalized: %s", got.BackendURL)
			}
		})
	}
	path := filepath.Join(t.TempDir(), "bad.json")
	if _, err := readConfig(path); err == nil {
		t.Fatal("missing file accepted")
	}
	for _, data := range []string{"{", `{"unknown":true}`} {
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := readConfig(path); err == nil {
			t.Fatal("invalid JSON accepted")
		}
	}
}

func TestRunWithSimulatedPolling(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "dwebp"), []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", root)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var mu sync.Mutex
	polled := map[string]bool{}
	delivered := make(chan string, 4)
	client := &http.Client{Transport: diagnosticTransport(func(r *http.Request) (*http.Response, error) {
		method := filepath.Base(r.URL.Path)
		role := "client"
		if strings.Contains(r.URL.Path, "bot456:") {
			role = "manager"
		}
		if method == "getUpdates" {
			mu.Lock()
			first := !polled[role]
			polled[role] = true
			mu.Unlock()
			if !first {
				<-r.Context().Done()
				return nil, r.Context().Err()
			}
			if role == "manager" {
				return conversationResponse(200, `{"ok":true,"result":[{"update_id":2,"message":{"chat":{"id":42,"type":"private"},"from":{"id":42},"text":"/start"}}]}`), nil
			}
			return conversationResponse(200, `{"ok":true,"result":[{"update_id":1,"message":{"chat":{"id":7,"type":"private"},"from":{"id":7},"text":"/start"}},{"update_id":3,"message":{"chat":{"id":9,"type":"group"},"from":{"id":9},"text":"/start"}}]}`), nil
		}
		if method == "sendMessage" {
			delivered <- role
		}
		return conversationResponse(200, `{"ok":true,"result":{"message_id":10}}`), nil
	})}
	backend := &http.Client{Transport: diagnosticTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == notificationsPath+"next" {
			return conversationResponse(200, `null`), nil
		}
		if r.URL.Path != "/api/v1/clients/start" {
			t.Errorf("unexpected backend path %s", r.URL.Path)
		}
		return conversationResponse(200, `{}`), nil
	})}
	cfg := config{ClientToken: "123:abc", ManagerToken: "456:def", Managers: []int64{42}, BackendURL: "http://backend", ImagesRoot: root, StateDB: filepath.Join(root, "state.db")}
	done := make(chan error, 1)
	go func() { done <- runWithClients(ctx, cfg, client, backend) }()
	roles := map[string]bool{}
	for len(roles) < 2 {
		select {
		case role := <-delivered:
			roles[role] = true
		case <-ctx.Done():
			t.Fatal("polling did not deliver both messages")
		}
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestRunInvalidEnvironment(t *testing.T) {
	root := t.TempDir()
	t.Setenv("PATH", root)
	file := filepath.Join(root, "file")
	if err := os.WriteFile(file, []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{filepath.Join(root, "missing"), file, root} {
		if err := runWithClients(context.Background(), config{ImagesRoot: path}, nil, nil); err == nil {
			t.Errorf("expected startup error for %s", path)
		}
	}
}
