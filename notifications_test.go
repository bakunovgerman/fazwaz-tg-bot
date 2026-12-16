package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
)

func TestManagerRateLimitPersistsOutcomeBeforeFetchingAgain(t *testing.T) {
	var fetches, records, messages int
	var result notificationResult
	b := bot{
		api: apiClient{base: "http://backend", http: &http.Client{Transport: diagnosticTransport(func(r *http.Request) (*http.Response, error) {
			switch r.URL.Path {
			case notificationsPath + "next":
				fetches++
				return conversationResponse(200, `{"id":2,"recipient_id":42,"attempts":3,"request":{"telegram_user_id":7,"rental_term":"3 месяца"},"receipt":{"id":12}}`), nil
			case notificationsPath + "2":
				records++
				if err := json.NewDecoder(r.Body).Decode(&result); err != nil {
					return nil, err
				}
				if records == 1 {
					return nil, errors.New("lost result response")
				}
				return conversationResponse(200, `{}`), nil
			default:
				t.Fatalf("unexpected route %s", r.URL.Path)
				return nil, nil
			}
		})}},
		manager: telegram{role: "manager", http: &http.Client{Transport: diagnosticTransport(func(r *http.Request) (*http.Response, error) {
			messages++
			var body struct {
				Recipient int64  `json:"chat_id"`
				Text      string `json:"text"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				return nil, err
			}
			if body.Recipient != 42 || !strings.Contains(body.Text, "№12") {
				t.Fatalf("manager message: %+v", body)
			}
			return conversationResponse(429, `{"ok":false,"error_code":429,"parameters":{"retry_after":19}}`), nil
		})}},
	}
	if !b.deliverNotification(t.Context()) {
		t.Fatal("failed to persist rate limit")
	}
	if fetches != 1 || messages != 1 || records != 2 ||
		result != (notificationResult{Attempts: 3, Status: "pending", DelaySeconds: 19, Error: "telegram_429"}) {
		t.Fatalf("fetches %d, sends %d, records %d, outcome %+v", fetches, messages, records, result)
	}
}

func TestPermanentManagerErrorKeepsRequestNumberAndRecipient(t *testing.T) {
	var result notificationResult
	b := bot{
		api: apiClient{base: "http://backend", http: &http.Client{Transport: diagnosticTransport(func(r *http.Request) (*http.Response, error) {
			if r.Method == http.MethodGet {
				return conversationResponse(200, `{"id":2,"recipient_id":42,"attempts":0,"request":{"telegram_user_id":7,"unit_id":5,"check_in":"2027-01-01","check_out":"2027-01-03","phone":"+66123456789","username":"guest"},"receipt":{"id":12,"listing_title":"<house>","monthly_price":123}}`), nil
			}
			if err := json.NewDecoder(r.Body).Decode(&result); err != nil {
				return nil, err
			}
			return conversationResponse(200, `{}`), nil
		})}},
		manager: telegram{http: &http.Client{Transport: diagnosticTransport(func(r *http.Request) (*http.Response, error) {
			var body struct {
				Text string `json:"text"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				return nil, err
			}
			for _, want := range []string{"№12", "№5: &lt;house&gt;", "адрес не указан", "01.01.2027", "@guest", "+66123456789"} {
				if !strings.Contains(body.Text, want) {
					t.Errorf("manager text missing %q: %s", want, body.Text)
				}
			}
			return conversationResponse(403, `{"ok":false,"error_code":403}`), nil
		})}},
	}
	if !b.deliverNotification(t.Context()) || result != (notificationResult{Status: "failed", Error: "telegram_403"}) {
		t.Fatalf("permanent result %+v", result)
	}
}
