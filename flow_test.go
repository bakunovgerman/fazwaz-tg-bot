package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestSearchFilterChoices(t *testing.T) {
	for _, tc := range []struct {
		name     string
		bedrooms string
		stage    string
		value    string
		prompt   string
	}{
		{"one", `[{"value":3,"label":"3 спальни"}]`, "sort", "3", "Как отсортировать объявления?"},
		{"studio", `[{"value":0,"label":"Студия"}]`, "sort", "0", "Как отсортировать объявления?"},
		{"multiple", `[{"value":0,"label":"Студия"},{"value":3,"label":"3 спальни"}]`, "bedrooms", "", "Сколько спален нужно?"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var prompts, queries []string
			telegramHTTP := &http.Client{Transport: diagnosticTransport(func(r *http.Request) (*http.Response, error) {
				var body struct{ Text string }
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					return nil, err
				}
				if !strings.Contains(body.Text, "Загружаем параметры поиска") {
					prompts = append(prompts, body.Text)
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"ok":true,"result":{"message_id":10}}`))}, nil
			})}
			backendHTTP := &http.Client{Transport: diagnosticTransport(func(r *http.Request) (*http.Response, error) {
				queries = append(queries, r.URL.RawQuery)
				body := `{"property_types":[{"value":"villa","label":"Вилла"}],` +
					`"districts":[{"value":1,"label":"Район"}],` +
					`"subdistricts":[{"value":2,"label":"Подрайон","district_id":1}],"bedrooms":` + tc.bedrooms + `}`
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
			})}
			b := bot{client: telegram{token: "test", http: telegramHTTP}, api: apiClient{base: "http://backend", http: backendHTTP}}
			ctx := context.Background()
			s := &session{}
			b.promptFilter(ctx, 1, s, "type")
			if s.stage != "price_min" || len(prompts) != 1 || !strings.Contains(prompts[0], "Минимальный бюджет") {
				t.Fatalf("expected budget as the first prompt, got stage %s and prompts %v", s.stage, prompts)
			}
			b.chooseFilter(ctx, 1, s, "")
			if want := []string{"", "property_type=villa", "district_id=1&property_type=villa", "district_id=1&property_type=villa&subdistrict_id=2"}; !slices.Equal(queries, want) {
				t.Fatalf("filter queries = %v, want %v", queries, want)
			}
			if s.stage != tc.stage || len(prompts) != 2 || prompts[1] != tc.prompt || s.filters.query().Get("bedrooms") != tc.value {
				t.Fatalf("unexpected stage %s, prompts %v or filters %v", s.stage, prompts, s.filters.query())
			}
		})
	}
}

func TestSearchProgressAndParallelListings(t *testing.T) {
	var calls []string
	var mu sync.Mutex
	var started int
	allStarted := make(chan struct{})
	record := func(call string) {
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, call)
	}
	respond := func(body string) *http.Response {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}
	}
	telegramHTTP := &http.Client{Transport: diagnosticTransport(func(r *http.Request) (*http.Response, error) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			return nil, err
		}
		method := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		text, _ := body["text"].(string)
		record(method + " " + text)
		if method == "sendMessage" && strings.HasPrefix(text, "🏡 ") {
			if body["disable_notification"] != true {
				t.Error("listing notification must be silent")
			}
			mu.Lock()
			started++
			if started == listingsPerPage {
				close(allStarted)
			}
			mu.Unlock()
			select {
			case <-allStarted:
			case <-r.Context().Done():
				return nil, r.Context().Err()
			}
		}
		return respond(`{"ok":true,"result":{"message_id":10}}`), nil
	})}
	backendHTTP := &http.Client{Transport: diagnosticTransport(func(r *http.Request) (*http.Response, error) {
		record(r.URL.Path)
		switch r.URL.Path {
		case "/api/v1/filters":
			return respond(`{"property_types":[]}`), nil
		case "/api/v1/listings":
			return respond(`{"total":5,"items":[{"unit_id":1,"title":"A"},{"unit_id":2,"title":"B"},{"unit_id":3,"title":"C"},{"unit_id":4,"title":"D"},{"unit_id":5,"title":"E"}]}`), nil
		default:
			return respond(`{}`), nil
		}
	})}
	b := bot{client: telegram{token: "test", http: telegramHTTP}, api: apiClient{base: "http://backend", http: backendHTTP}}
	s := &session{promptID: 10}
	b.promptFilter(context.Background(), 1, s, "type")
	filterIndex := -1
	for i, call := range calls {
		if call == "/api/v1/filters" {
			filterIndex = i
			break
		}
	}
	if filterIndex < 1 || !strings.Contains(calls[0], "Загружаем параметры поиска") || filterIndex+1 >= len(calls) || !strings.Contains(calls[filterIndex+1], "Выберите тип жилья") {
		t.Fatalf("filter loading order: %v", calls)
	}
	calls = nil
	s.page = 1
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	b.results(ctx, 1, s, true)
	select {
	case <-allStarted:
	default:
		t.Fatal("listing sends did not overlap")
	}
	// Ignore animation updates while the search is running.
	filtered := make([]string, 0, len(calls))
	for _, call := range calls {
		if len(filtered) > 0 && strings.HasPrefix(call, "editMessageText ") && strings.Contains(call, "Ищем объявления") {
			continue
		}
		filtered = append(filtered, call)
	}
	calls = filtered
	if len(calls) < 9 || !strings.Contains(calls[0], "Ищем объявления") || calls[1] != "/api/v1/listings" {
		t.Fatalf("search loading order: %v", calls)
	}
	for _, title := range []string{"A", "B", "C", "D", "E"} {
		count := 0
		for _, call := range calls[3:8] {
			if strings.HasPrefix(call, "sendMessage 🏡 "+title+"\n") {
				count++
			}
		}
		if count != 1 {
			t.Fatalf("expected listing %s once: %v", title, calls)
		}
	}
	if calls[8] != "deleteMessage " {
		t.Fatalf("progress removed before listings were sent: %v", calls)
	}
}
