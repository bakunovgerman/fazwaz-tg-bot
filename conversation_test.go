package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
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
	if s.stage != "price_max" || s.filters.PriceMin == nil || *s.filters.PriceMin != 75000 {
		t.Fatalf("minimum not saved: %+v", s)
	}
	b.budget(ctx, 1, s, "74000")
	if s.stage != "price_max" || s.filters.PriceMax != nil {
		t.Fatalf("invalid maximum accepted: %+v", s)
	}
}

func TestRequestDatesAndContactValidation(t *testing.T) {
	var saved rentalRequest
	var saves int
	client := &http.Client{Transport: diagnosticTransport(func(*http.Request) (*http.Response, error) {
		return conversationResponse(200, `{"ok":true,"result":{"message_id":10}}`), nil
	})}
	backend := &http.Client{Transport: diagnosticTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path != "/api/v1/requests" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		if err := json.NewDecoder(r.Body).Decode(&saved); err != nil {
			return nil, err
		}
		saves++
		return conversationResponse(200, `{"id":1}`), nil
	})}
	b := bot{client: telegram{token: "test", http: client}, api: apiClient{base: "http://backend", http: backend}}
	s := &session{stage: "check_in", request: rentalRequest{Key: "stable", TelegramID: 7}}
	ctx := context.Background()
	input := func(m message) { m.From.ID = 7; b.requestInput(ctx, 7, s, &m) }
	input(message{Text: "31.02.2030"})
	if s.stage != "check_in" {
		t.Fatalf("invalid date accepted: %+v", s)
	}
	checkIn := time.Now().UTC().AddDate(1, 0, 0)
	input(message{Text: checkIn.Format(time.DateOnly)})
	if s.stage != "check_out" {
		t.Fatalf("expected checkout: %+v", s)
	}
	input(message{Text: checkIn.Format(time.DateOnly)})
	if s.stage != "check_out" || s.request.CheckOut != "" {
		t.Fatalf("invalid checkout accepted: %+v", s)
	}
	input(message{Text: checkIn.AddDate(0, 0, 7).Format(time.DateOnly)})
	if s.stage != "phone" {
		t.Fatalf("expected contact prompt: %+v", s)
	}
	input(message{Contact: &contact{UserID: 99, Number: "+66123456789"}})
	if s.stage != "phone" || s.request.Phone != "" || saves != 0 {
		t.Fatalf("foreign contact accepted: %+v", s)
	}
	input(message{Contact: &contact{UserID: 7, Number: "+66 123456789"}})
	if s.stage != "request_sent" || saves != 1 || saved.Key != "stable" || saved.Phone != "+66123456789" || saved.CheckIn != checkIn.Format(time.DateOnly) {
		t.Fatalf("unexpected result: session %+v, saved %+v, saves %d", s, saved, saves)
	}
}
