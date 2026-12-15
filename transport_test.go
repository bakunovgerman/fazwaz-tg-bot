package main

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
)

func TestTransportFailureResponses(t *testing.T) {
	for _, tc := range []struct {
		name     string
		response *http.Response
		err      error
	}{
		{"network", nil, errors.New("secret")},
		{"invalid json", conversationResponse(200, "not json"), nil},
		{"api error", conversationResponse(429, `{"ok":false,"error_code":429,"description":"Too Many Requests","parameters":{"retry_after":1}}`), nil},
		{"invalid result", conversationResponse(200, `{"ok":true,"result":"wrong"}`), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := telegram{token: "test", http: &http.Client{Transport: diagnosticTransport(func(*http.Request) (*http.Response, error) { return tc.response, tc.err })}}
			_, err := client.send(context.Background(), 1, "hello", nil)
			if err == nil || strings.Contains(err.Error(), "secret") {
				t.Fatalf("unexpected error %v", err)
			}
		})
	}
	client := telegram{http: &http.Client{}}
	if err := client.call(context.Background(), "test", make(chan int), nil); err == nil {
		t.Fatal("invalid JSON value accepted")
	}
	for _, tc := range []struct {
		response *http.Response
		err      error
	}{
		{nil, errors.New("secret")}, {conversationResponse(500, ""), nil}, {conversationResponse(200, "bad"), nil},
	} {
		api := apiClient{base: "http://backend", http: &http.Client{Transport: diagnosticTransport(func(*http.Request) (*http.Response, error) { return tc.response, tc.err })}}
		var result map[string]any
		if err := api.call(context.Background(), "/test", nil, &result); err == nil {
			t.Fatal("expected backend error")
		}
	}
	api := apiClient{}
	if err := api.call(context.Background(), "/test", make(chan int), nil); err == nil {
		t.Fatal("invalid payload accepted")
	}
}

func TestMessageRoutingVariants(t *testing.T) {
	sim := &botSimulation{}
	b := sim.bot()
	ctx := context.Background()
	s := &session{}
	b.handle(ctx, 7, s, update{Message: &message{Text: "hello"}})
	if s.stage != "" {
		t.Fatal(s.stage)
	}
	b.handle(ctx, 7, s, update{})
	s.stage = "menu"
	b.handle(ctx, 7, s, update{Message: &message{Text: "hello"}})
	s.stage = "phone"
	b.handle(ctx, 7, s, update{Message: &message{Text: "/menu"}})
	if s.stage != "menu" {
		t.Fatal(s.stage)
	}
	s.stage = "phone"
	b.handle(ctx, 7, s, update{Message: &message{Text: "/start bad! ", From: user{ID: 7}}})
	if s.stage != "menu" || s.source != "" {
		t.Fatalf("%+v", s)
	}
	s.stage = "phone"
	b.handle(ctx, 7, s, update{Callback: &callback{Data: s.nonce + "menu"}})
	if s.stage != "menu" {
		t.Fatal(s.stage)
	}
	b.handle(ctx, 7, s, update{Callback: &callback{Data: s.nonce + "start"}})
}
