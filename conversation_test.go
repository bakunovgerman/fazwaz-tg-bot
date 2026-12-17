package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

func conversationResponse(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}
}

func TestConversationStartAndStaleButton(t *testing.T) {
	var methods []string
	var registration map[string]any
	var answer map[string]any
	client := &http.Client{Transport: diagnosticTransport(func(r *http.Request) (*http.Response, error) {
		method := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		methods = append(methods, method)
		if method == "answerCallbackQuery" {
			if err := json.NewDecoder(r.Body).Decode(&answer); err != nil {
				return nil, err
			}
		}
		return conversationResponse(200, `{"ok":true,"result":{"message_id":10}}`), nil
	})}
	backend := &http.Client{Transport: diagnosticTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path != "/api/v1/clients/start" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		if err := json.NewDecoder(r.Body).Decode(&registration); err != nil {
			return nil, err
		}
		return conversationResponse(200, `{}`), nil
	})}
	b := bot{client: telegram{token: "test", http: client}, api: apiClient{base: "http://backend", http: backend}}
	s := &session{}
	ctx := context.Background()
	b.handle(ctx, 7, s, update{Message: &message{Text: "/start campaign_1", From: user{ID: 7, Username: "client"}}})
	if s.stage != "menu" || s.nonce == "" || registration["source"] != "campaign_1" || registration["telegram_user_id"] != float64(7) {
		t.Fatalf("unexpected session %+v or registration %v", s, registration)
	}
	nonce := s.nonce
	b.handle(ctx, 7, s, update{Callback: &callback{ID: "old", Data: "obsolete:contact"}})
	if s.stage != "menu" || s.nonce != nonce || answer["text"] == nil || len(methods) != 2 || methods[1] != "answerCallbackQuery" {
		t.Fatalf("stale button changed session: %+v, methods %v, answer %v", s, methods, answer)
	}
}

func TestBudgetValidation(t *testing.T) {
	client := &http.Client{Transport: diagnosticTransport(func(*http.Request) (*http.Response, error) {
		return conversationResponse(200, `{"ok":true,"result":{"message_id":10}}`), nil
	})}
	b := bot{client: telegram{token: "test", http: client}}
	s := &session{stage: "price_min"}
	ctx := context.Background()
	b.budget(ctx, 1, s, "-1")
	if s.stage != "price_min" || s.filters.PriceMin != nil {
		t.Fatalf("invalid minimum accepted: %+v", s)
	}
	b.budget(ctx, 1, s, "75 000")
	if s.stage != "price_max" || s.priceMin == nil || *s.priceMin != 75000 {
		t.Fatalf("minimum not saved: %+v", s)
	}
	b.budget(ctx, 1, s, "74000")
	if s.stage != "price_max" || s.filters.PriceMax != nil {
		t.Fatalf("invalid maximum accepted: %+v", s)
	}
}

func TestBudgetScreensFollowUserMessages(t *testing.T) {
	type call struct {
		method string
		id     int
		text   string
	}
	var calls []call
	nextID := 10
	client := &http.Client{Transport: diagnosticTransport(func(r *http.Request) (*http.Response, error) {
		var body struct {
			ID   int    `json:"message_id"`
			Text string `json:"text"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			return nil, err
		}
		method := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		calls = append(calls, call{method, body.ID, body.Text})
		if method == "sendMessage" {
			nextID++
			return conversationResponse(200, fmt.Sprintf(`{"ok":true,"result":{"message_id":%d}}`, nextID)), nil
		}
		return conversationResponse(200, `{"ok":true,"result":true}`), nil
	})}
	backend := &http.Client{Transport: diagnosticTransport(func(*http.Request) (*http.Response, error) {
		return conversationResponse(200, `{"bedrooms":[{"value":2,"label":"2 спальни"}]}`), nil
	})}
	b := bot{client: telegram{token: "test", http: client}, api: apiClient{base: "http://backend", http: backend}}
	s := &session{stage: "price_min", promptID: nextID}
	for _, step := range []struct {
		input  string
		prompt string
	}{
		{"30000", "Максимальный бюджет"},
		{"5000", "Максимальный бюджет должен быть не ниже минимального"},
		{"50000", "Сколько спален нужно?"},
	} {
		calls = nil
		oldID := s.promptID
		nextID++
		userMessageID := nextID
		if err := b.handle(t.Context(), 7, s, update{Message: &message{ID: userMessageID, Text: step.input}}); err != nil {
			t.Fatal(err)
		}
		if s.promptID <= userMessageID || len(calls) != 2 || calls[0].method != "sendMessage" ||
			!strings.Contains(calls[0].text, step.prompt) || calls[1].method != "deleteMessage" || calls[1].id != oldID {
			t.Fatalf("input %q: prompt ID %d after user ID %d, calls %+v", step.input, s.promptID, userMessageID, calls)
		}
	}
}
