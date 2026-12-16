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
	"testing/synctest"
	"time"
)

func TestPollRetriesUncommittedUpdate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var offsets []int64
		client := telegram{http: &http.Client{Transport: diagnosticTransport(func(r *http.Request) (*http.Response, error) {
			var params struct {
				Offset int64 `json:"offset"`
			}
			if err := json.NewDecoder(r.Body).Decode(&params); err != nil {
				return nil, err
			}
			offsets = append(offsets, params.Offset)
			switch len(offsets) {
			case 1:
				return conversationResponse(429, `{"ok":false,"error_code":429,"parameters":{"retry_after":7}}`), nil
			case 2, 3:
				return conversationResponse(200, `{"ok":true,"result":[{"update_id":41}]}`), nil
			default:
				cancel()
				return conversationResponse(200, `{"ok":true,"result":[]}`), nil
			}
		})}}
		attempts := 0
		started := time.Now()
		client.pollWithCommit(ctx, "client", nil, func(context.Context, update) error {
			attempts++
			if attempts == 1 {
				return errors.New("disk temporarily busy")
			}
			return nil
		})
		if !reflect.DeepEqual(offsets, []int64{0, 0, 0, 42}) || time.Since(started) != 8*time.Second {
			t.Fatalf("offsets %v, elapsed %v", offsets, time.Since(started))
		}
	})
}

func TestSlowChatWithFullQueueDoesNotBlockOtherChat(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	var workers sync.WaitGroup
	defer func() { cancel(); workers.Wait() }()
	entered, other := make(chan struct{}), make(chan struct{})
	var once sync.Once
	app := bot{client: telegram{http: &http.Client{Transport: diagnosticTransport(func(r *http.Request) (*http.Response, error) {
		var data struct {
			ID int64 `json:"chat_id"`
		}
		if err := json.NewDecoder(r.Body).Decode(&data); err != nil {
			return nil, err
		}
		if data.ID == 7 {
			once.Do(func() { close(entered) })
			<-r.Context().Done()
			return nil, r.Context().Err()
		}
		close(other)
		return conversationResponse(200, `{"ok":true,"result":{"message_id":2}}`), nil
	})}}}
	d := &updateDispatcher{app: app, ctx: ctx, workers: &workers, queues: map[int64]chan queuedUpdate{}}
	dispatch := func(id int64) {
		t.Helper()
		if err := d.accept(ctx, update{Message: &message{From: user{ID: id}, Chat: chat{ID: id, Type: "private"}}}); err != nil {
			t.Fatal(err)
		}
	}
	dispatch(7)
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("slow chat never entered")
	}
	for range 35 {
		dispatch(7)
	}
	dispatch(23) // Previously these chats shared the same worker.
	select {
	case <-other:
	case <-ctx.Done():
		t.Fatal("other chat blocked behind full queue")
	}
}

func TestClosedStateStorePreventsPublishingOrAcknowledgingSubmission(t *testing.T) {
	sim := &botSimulation{}
	b := sim.bot()
	b.submissions = testSubmissions(t)
	b.submissions.db.Close()
	state := &session{stage: "term", request: rentalRequest{Key: key(), TelegramID: 7}}
	ctx := t.Context()
	err := b.requestInput(ctx, 7, state, &message{Text: "3 месяца", From: user{ID: 7, Username: "client"}})
	if err == nil || state.stage != "term" || len(sim.calls) != 0 {
		t.Fatalf("accepted a request without local commit: %v, %s, %+v", err, state.stage, sim.calls)
	}
	if _, err := openSubmissions(filepath.Join(t.TempDir(), "nonexistent", "db")); err == nil {
		t.Fatal("SQLite state opened in a nonexistent directory")
	}
}

func TestSubmissionRejectionIsVisibleAndNotRetried(t *testing.T) {
	for _, tc := range []struct{ code, want string }{
		{"past_check_in", "Дата заезда уже прошла"},
		{"submission_conflict", "ключ уже использован"},
		{"listing_not_found", "Заявка не принята"},
	} {
		t.Run(tc.code, func(t *testing.T) {
			sim := &botSimulation{}
			b := sim.bot()
			b.submissions = testSubmissions(t)
			b.api.http = &http.Client{Transport: diagnosticTransport(func(*http.Request) (*http.Response, error) {
				return conversationResponse(400, `{"error":{"code":"`+tc.code+`"}}`), nil
			})}
			req := rentalRequest{Key: key(), TelegramID: 7, Term: "3 месяца"}
			if err := b.submissions.enqueue(t.Context(), req); err != nil {
				t.Fatal(err)
			}
			deliverQueuedRequest(t, b)
			if len(sim.calls) != 1 || !strings.Contains(sim.calls[0].Text, tc.want) {
				t.Fatalf("rejection not shown: %+v", sim.calls)
			}
			due, err := b.submissions.due(t.Context(), time.Now().Add(24*time.Hour))
			if err != nil || len(due) != 0 {
				t.Fatalf("permanent rejection queued again: %+v, %v", due, err)
			}
		})
	}
}
