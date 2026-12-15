package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
)

type diagnosticTransport func(*http.Request) (*http.Response, error)

func (f diagnosticTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func captureDiagnosticLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	previous := slog.Default()
	var buf bytes.Buffer
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	return &buf
}

func TestTelegramDiagnosticsProtectInput(t *testing.T) {
	logs := captureDiagnosticLogs(t)
	client := telegram{
		token: "123456:secret_token",
		role:  "client",
		http: &http.Client{Transport: diagnosticTransport(func(*http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: 400,
				Body:       io.NopCloser(strings.NewReader(`{"ok":false,"error_code":400,"description":"Bad Request: can't parse entities: private_input"}`)),
			}, nil
		})},
	}
	ctx := withUpdateLog(context.Background(), "client", update{ID: 42, Message: &message{Text: "/start private_input"}})
	_, err := client.send(ctx, 123, "private_input", nil)
	if err == nil || !strings.Contains(err.Error(), "can't parse entities") {
		t.Fatalf("expected diagnostic Telegram error, got %v", err)
	}
	for _, want := range []string{`"update_id":42`, `"update_type":"start"`, `"telegram_bot":"client"`, `"method":"sendMessage"`, "can't parse entities"} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("missing %q in %s", want, logs.String())
		}
	}
	for _, secret := range []string{"secret_token", "private_input", "123456"} {
		if strings.Contains(logs.String(), secret) {
			t.Errorf("log contains sensitive value %q", secret)
		}
	}
}

func TestBackendDiagnosticsDoNotLogURLOrBody(t *testing.T) {
	logs := captureDiagnosticLogs(t)
	api := apiClient{base: "http://127.0.0.1", http: &http.Client{Transport: diagnosticTransport(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("private_input")
	})}}
	ctx := withUpdateLog(context.Background(), "client", update{ID: 77})
	err := api.call(ctx, "/api/v1/clients/start?private_input", map[string]string{"phone": "private_input"}, nil)
	if err == nil {
		t.Fatal("expected connection error")
	}
	for _, want := range []string{`"update_id":77`, `"component":"backend"`, `"route":"/api/v1/clients/start"`, "backend: connection"} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("missing %q in %s", want, logs.String())
		}
	}
	if strings.Contains(logs.String(), "private_input") {
		t.Fatal("log contains request data")
	}
}
