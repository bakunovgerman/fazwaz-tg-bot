package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestBackendFailureScreens(t *testing.T) {
	for _, tc := range []struct {
		name   string
		retry  string
		invoke func(bot, *session)
	}{
		{"start", "start", func(b bot, s *session) {
			s.pendingStart = true
			b.register(context.Background(), 1, s, user{ID: 1})
		}},
		{"filters", "retry_filter", func(b bot, s *session) {
			b.promptFilter(context.Background(), 1, s, "type")
		}},
		{"search", "retry_search", func(b bot, s *session) {
			s.page = 1
			b.results(context.Background(), 1, s, true)
		}},
		{"detail", "detail", func(b bot, s *session) {
			s.unit = 1
			b.details(context.Background(), 1, s)
		}},
		{"request", "send_request", func(b bot, s *session) {
			b.saveRequest(context.Background(), 1, s, user{ID: 1})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			type screenPayload struct {
				Text      string `json:"text"`
				ParseMode string `json:"parse_mode"`
				Markup    struct {
					Rows [][]button `json:"inline_keyboard"`
				} `json:"reply_markup"`
			}
			var screen screenPayload
			telegramHTTP := &http.Client{Transport: diagnosticTransport(func(r *http.Request) (*http.Response, error) {
				var body screenPayload
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					return nil, err
				}
				if body.Text == serverErrorText {
					screen = body
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"ok":true,"result":{"message_id":10}}`))}, nil
			})}
			backendHTTP := &http.Client{Transport: diagnosticTransport(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: 500, Body: io.NopCloser(strings.NewReader("private backend details"))}, nil
			})}
			b := bot{client: telegram{token: "test", http: telegramHTTP}, api: apiClient{base: "http://backend", http: backendHTTP}}
			tc.invoke(b, &session{})
			if screen.Text != serverErrorText || screen.ParseMode != "HTML" {
				t.Fatalf("error screen = %+v", screen)
			}
			var retry, menu bool
			for _, row := range screen.Markup.Rows {
				for _, btn := range row {
					retry = retry || strings.HasSuffix(btn.Data, ":"+tc.retry)
					menu = menu || strings.HasSuffix(btn.Data, ":menu")
				}
			}
			if !retry || !menu {
				t.Fatalf("missing recovery buttons: %+v", screen.Markup.Rows)
			}
		})
	}
}

func TestErrorPreviewIsOptIn(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		var text string
		client := &http.Client{Transport: diagnosticTransport(func(r *http.Request) (*http.Response, error) {
			var body struct {
				Text string `json:"text"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				return nil, err
			}
			text = body.Text
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"ok":true,"result":{"message_id":10}}`))}, nil
		})}
		b := bot{client: telegram{token: "test", http: client}, errorPreview: enabled}
		b.handle(context.Background(), 1, &session{}, update{Message: &message{Text: "/test_error"}})
		if (text == serverErrorText) != enabled {
			t.Fatalf("preview enabled=%t, got %q", enabled, text)
		}
	}
}
