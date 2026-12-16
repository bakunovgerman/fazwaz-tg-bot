package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

func testSubmissions(t *testing.T) *submissions {
	t.Helper()
	pending, err := openSubmissions(filepath.Join(t.TempDir(), "pending.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pending.db.Close() })
	return pending
}

func deliverQueuedRequest(t *testing.T, b bot) {
	t.Helper()
	pending, err := b.submissions.due(t.Context(), time.Now())
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending = %+v, error = %v", pending, err)
	}
	b.deliverSubmission(t.Context(), pending[0])
}

func TestSubmissionResumesAfterRestart(t *testing.T) {
	sim := &botSimulation{}
	b := sim.bot()
	path := filepath.Join(t.TempDir(), "pending.db")
	open := func() {
		var err error
		b.submissions, err = openSubmissions(path)
		if err != nil {
			t.Fatal(err)
		}
	}
	open()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	screens := make(chan simulatedTelegramCall, 4)
	b.client.http = &http.Client{Transport: diagnosticTransport(func(r *http.Request) (*http.Response, error) {
		var call simulatedTelegramCall
		if err := json.NewDecoder(r.Body).Decode(&call); err != nil {
			return nil, err
		}
		if call.Text != "" {
			screens <- call
		}
		return conversationResponse(200, `{"ok":true,"result":{"message_id":10}}`), nil
	})}
	var workers sync.WaitGroup
	defer func() { cancel(); workers.Wait() }()
	dispatch := updateDispatcher{app: b, ctx: ctx, workers: &workers, queues: map[int64]chan queuedUpdate{}}
	client := user{ID: 7, Username: "client"}
	chat := chat{ID: 7, Type: "private"}
	send := func(id int64, text string) {
		t.Helper()
		if err := dispatch.accept(ctx, update{ID: id, Message: &message{Text: text, Chat: chat, From: client}}); err != nil {
			t.Fatal(err)
		}
	}
	click := func(label string) {
		t.Helper()
		var screen simulatedTelegramCall
		select {
		case screen = <-screens:
		case <-time.After(3 * time.Second):
			t.Fatalf("screen for %q was not sent", label)
		}
		for _, row := range screen.Markup.Rows {
			for _, btn := range row {
				if btn.Text == label {
					err := dispatch.accept(ctx, update{Callback: &callback{Data: btn.Data, From: client, Message: &message{Chat: chat}}})
					if err != nil {
						t.Fatal(err)
					}
					return
				}
			}
		}
		t.Fatalf("missing %q in %+v", label, screen)
	}
	send(39, "/start")
	click("💬 Заказать подбор")
	click("Желаемый срок аренды")
	send(41, "3 месяца")
	pending, err := b.submissions.due(ctx, time.Now())
	if err != nil || len(pending) != 1 || pending[0].request.Term != "3 месяца" {
		t.Fatalf("final update accepted before saving request: %+v, %v", pending, err)
	}
	requestKey := pending[0].request.Key
	if err := b.submissions.db.Close(); err != nil {
		t.Fatal(err)
	}
	open()
	defer b.submissions.db.Close()

	var requests []rentalRequest
	b.api.http = &http.Client{Transport: diagnosticTransport(func(r *http.Request) (*http.Response, error) {
		var req rentalRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			return nil, err
		}
		requests = append(requests, req)
		if len(requests) == 1 {
			return nil, errors.New("response lost")
		}
		return conversationResponse(200, `{"id":12}`), nil
	})}
	for _, when := range []time.Time{time.Now(), time.Now().Add(time.Minute)} {
		pending, err := b.submissions.due(ctx, when)
		if err != nil || len(pending) != 1 {
			t.Fatalf("pending = %+v, error = %v", pending, err)
		}
		b.deliverSubmission(ctx, pending[0])
	}
	if len(requests) != 2 || requests[0].Key != requestKey || !reflect.DeepEqual(requests[0], requests[1]) {
		t.Fatalf("requests: %+v", requests)
	}
	if len(screens) != 2 {
		t.Fatalf("expected the rental-term prompt and one confirmation, got %d remaining screens", len(screens))
	}
	if err := b.submissions.enqueue(ctx, requests[0]); err != nil {
		t.Fatal(err)
	}

	if due, err := b.submissions.due(ctx, time.Now().Add(time.Minute)); err != nil || len(due) != 0 {
		t.Fatalf("redelivery resubmitted a completed request: %+v, %v", due, err)
	}
}

func TestEmptySearchAndSkippedFilters(t *testing.T) {
	sim := &botSimulation{}
	b := sim.bot()
	original := b.api.http
	var attempts int
	b.api.http = &http.Client{Transport: diagnosticTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/api/v1/listings" {
			return conversationResponse(200, `{"total":0,"items":[]}`), nil
		}
		if r.URL.Path == "/api/v1/events" {
			var payload struct {
				UpdateID    int64  `json:"update_id"`
				ResultCount *int   `json:"result_count"`
				EventType   string `json:"event_type"`
			}
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				return nil, err
			}
			if payload.UpdateID != 81 || payload.ResultCount == nil || *payload.ResultCount != 0 || payload.EventType != "search" {
				t.Fatalf("empty search analytics = %+v", payload)
			}
			attempts++
			if attempts == 1 {
				return conversationResponse(503, `{}`), nil
			}
			return conversationResponse(201, `{}`), nil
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
	b.handle(ctx, 7, s, update{ID: 81, Callback: &callback{Data: s.nonce + "set:price_asc"}})
	if s.stage != "results" || s.total != 0 || attempts != 2 {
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
