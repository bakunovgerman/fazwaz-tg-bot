package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestCheckInSendsNewCheckOutPrompt(t *testing.T) {
	var methods []string
	var sentText string
	client := &http.Client{Transport: diagnosticTransport(func(r *http.Request) (*http.Response, error) {
		method := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		methods = append(methods, method)
		if method == "sendMessage" {
			var body struct {
				Text string `json:"text"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				return nil, err
			}
			sentText = body.Text
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"ok":true,"result":{"message_id":20}}`))}, nil
	})}
	b := bot{client: telegram{token: "test", http: client}}
	s := &session{stage: "check_in", promptID: 10, nonce: "old:"}
	date := time.Now().UTC().AddDate(1, 0, 0)
	b.requestInput(context.Background(), 1, s, &message{Text: date.Format("02.01.2006")})
	if s.stage != "check_out" || s.request.CheckIn != date.Format(time.DateOnly) {
		t.Fatalf("unexpected session: %+v", s)
	}
	if len(methods) != 2 || methods[0] != "deleteMessage" || methods[1] != "sendMessage" {
		t.Fatalf("expected a new prompt, got %v", methods)
	}
	if !strings.Contains(sentText, "Введите дату выезда") || !strings.Contains(sentText, "ДД.ММ.ГГГГ") {
		t.Fatalf("unexpected prompt: %q", sentText)
	}
	if s.promptID != 20 || s.nonce == "" || s.nonce == "old:" {
		t.Fatalf("new prompt not recorded: %+v", s)
	}
}

func TestSubmissionRequiresValidReceipt(t *testing.T) {
	for _, raw := range []string{`{}`, `{"id":0}`, `{"id":-3}`, `{"id":3} {}`} {
		t.Run(raw, func(t *testing.T) {
			sim := &botSimulation{}
			b := sim.bot()
			b.submissions = testSubmissions(t)
			b.api.http = &http.Client{Transport: diagnosticTransport(func(*http.Request) (*http.Response, error) {
				return conversationResponse(200, raw), nil
			})}
			req := rentalRequest{Key: key(), TelegramID: 7, Term: "3 месяца"}
			if err := b.submissions.enqueue(t.Context(), req); err != nil {
				t.Fatal(err)
			}
			deliverQueuedRequest(t, b)
			if len(sim.calls) != 0 {
				t.Fatalf("invalid receipt confirmed: %v", sim.calls)
			}
			pending, err := b.submissions.due(t.Context(), time.Now().Add(time.Minute))
			if err != nil || len(pending) != 1 || pending[0].request.Key != req.Key {
				t.Fatalf("pending = %+v, error = %v", pending, err)
			}
		})
	}
}

func TestBotAcceptsTodayAtPhuketMidnight(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sim := &botSimulation{}
		b := sim.bot()
		time.Sleep(17*time.Hour - time.Nanosecond)
		for _, tc := range []struct{ date, stage string }{
			{"2000-01-01", "check_out"}, {"1999-12-31", "check_in"},
		} {
			s := &session{stage: "check_in"}
			b.requestInput(t.Context(), 7, s, &message{Text: tc.date})
			if s.stage != tc.stage {
				t.Fatalf("just before midnight: %s gave %s", tc.date, s.stage)
			}
		}
		time.Sleep(time.Nanosecond)
		for _, tc := range []struct{ date, stage string }{
			{"2000-01-01", "check_in"}, {"2000-01-02", "check_out"},
		} {
			s := &session{stage: "check_in"}
			b.requestInput(t.Context(), 7, s, &message{Text: tc.date})
			if s.stage != tc.stage {
				t.Fatalf("at midnight: %s gave %s", tc.date, s.stage)
			}
		}
	})
}
