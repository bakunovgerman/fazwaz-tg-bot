package main

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestRequestRetryKeepsSubmissionKey(t *testing.T) {
	sim := &botSimulation{}
	b := sim.bot()
	var keys []string
	b.api.http = &http.Client{Transport: diagnosticTransport(func(r *http.Request) (*http.Response, error) {
		var req rentalRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			return nil, err
		}
		keys = append(keys, req.Key)
		if len(keys) == 1 {
			return conversationResponse(503, `{}`), nil
		}
		return conversationResponse(200, `{"id":12}`), nil
	})}
	s := &session{stage: "term", request: rentalRequest{Key: "submission-123"}}
	ctx := context.Background()
	b.requestInput(ctx, 7, s, &message{Text: "3 месяца", From: user{ID: 7, Username: "client"}})
	if s.stage != "confirm_request" {
		t.Fatalf("unexpected stage %s", s.stage)
	}
	data := sim.buttonData(t, "🔄 Повторить отправку")
	b.handle(ctx, 7, s, update{Callback: &callback{Data: data, From: user{ID: 7, Username: "client"}}})
	if s.stage != "request_sent" || len(keys) != 2 || keys[0] != "submission-123" || keys[1] != keys[0] {
		t.Fatalf("stage %s, keys %v", s.stage, keys)
	}
}

func TestEmptySearchAndSkippedFilters(t *testing.T) {
	sim := &botSimulation{}
	b := sim.bot()
	original := b.api.http
	b.api.http = &http.Client{Transport: diagnosticTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/api/v1/listings" {
			return conversationResponse(200, `{"total":0,"items":[]}`), nil
		}
		return original.Transport.RoundTrip(r)
	})}
	ctx := context.Background()
	s := &session{stage: "district"}
	b.chooseFilter(ctx, 7, s, "")
	if s.stage != "price_min" {
		t.Fatal(s.stage)
	}
	b.chooseFilter(ctx, 7, s, "")
	if s.stage != "bedrooms" {
		t.Fatal(s.stage)
	}
	b.chooseFilter(ctx, 7, s, "")
	if s.stage != "sort" {
		t.Fatal(s.stage)
	}
	b.chooseFilter(ctx, 7, s, "price_asc")
	if s.stage != "results" || s.total != 0 {
		t.Fatalf("%+v", s)
	}
	sim.mu.Lock()
	defer sim.mu.Unlock()
	for _, call := range sim.calls {
		if strings.Contains(call.Text, "ничего не найдено") {
			return
		}
	}
	t.Fatal("empty search screen missing")
}
