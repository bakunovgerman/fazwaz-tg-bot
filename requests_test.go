package main

import (
	"net/http"
	"testing"
	"time"
)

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
