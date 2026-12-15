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

func TestRequestConfirmation(t *testing.T) {
	for _, tc := range []struct {
		name       string
		managerOK  bool
		username   string
		want       string
		unexpected string
	}{
		{"delivered", true, "client", "Менеджер скоро свяжется с вами", "№"},
		{"notification failed", false, "client", "не удалось уведомить менеджеров", "Менеджер скоро"},
		{"no contact", true, "", "Контакт для ответа не указан", "Менеджер скоро"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			respond := func(status int, body string) *http.Response {
				return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}
			}
			var clientText string
			client := &http.Client{Transport: diagnosticTransport(func(r *http.Request) (*http.Response, error) {
				var body struct {
					Text string `json:"text"`
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					return nil, err
				}
				clientText = body.Text
				return respond(200, `{"ok":true,"result":{"message_id":20}}`), nil
			})}
			manager := &http.Client{Transport: diagnosticTransport(func(r *http.Request) (*http.Response, error) {
				if !tc.managerOK {
					return respond(403, `{"ok":false,"error_code":403,"description":"Forbidden"}`), nil
				}
				return respond(200, `{"ok":true,"result":{"message_id":21}}`), nil
			})}
			backend := &http.Client{Transport: diagnosticTransport(func(r *http.Request) (*http.Response, error) {
				return respond(200, `{"id":3}`), nil
			})}
			b := bot{
				client:   telegram{token: "client", http: client},
				manager:  telegram{token: "manager", http: manager},
				api:      apiClient{base: "http://backend", http: backend},
				managers: []int64{42},
			}
			s := &session{stage: "confirm_request"}
			b.saveRequest(context.Background(), 1, s, user{Username: tc.username})
			if !strings.Contains(clientText, tc.want) || strings.Contains(clientText, tc.unexpected) || strings.Contains(clientText, "№") {
				t.Fatalf("unexpected confirmation: %q", clientText)
			}
		})
	}
}
