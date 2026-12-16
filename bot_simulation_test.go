package main

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
)

type simulatedTelegramCall struct {
	Method    string
	Text      string
	ParseMode string `json:"parse_mode"`
	Markup    struct {
		Rows [][]button `json:"inline_keyboard"`
	} `json:"reply_markup"`
}

type botSimulation struct {
	mu       sync.Mutex
	calls    []simulatedTelegramCall
	routes   []string
	requests []rentalRequest
}

func (sim *botSimulation) bot() bot {
	telegramHTTP := &http.Client{Transport: diagnosticTransport(func(r *http.Request) (*http.Response, error) {
		var call simulatedTelegramCall
		call.Method = r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		if err := json.NewDecoder(r.Body).Decode(&call); err != nil {
			return nil, err
		}
		sim.mu.Lock()
		sim.calls = append(sim.calls, call)
		sim.mu.Unlock()
		return conversationResponse(200, `{"ok":true,"result":{"message_id":10}}`), nil
	})}
	backendHTTP := &http.Client{Transport: diagnosticTransport(func(r *http.Request) (*http.Response, error) {
		sim.mu.Lock()
		defer sim.mu.Unlock()
		sim.routes = append(sim.routes, r.Method+" "+r.URL.RequestURI())
		switch r.URL.Path {
		case "/api/v1/clients/start", "/api/v1/events":
			return conversationResponse(200, `{}`), nil
		case "/api/v1/filters":
			return conversationResponse(200, `{"property_types":[{"value":"villa","label":"Вилла"},{"value":"condo","label":"Кондо"}],"districts":[{"value":1,"label":"Район 1"},{"value":2,"label":"Район 2"}],"subdistricts":[{"value":3,"label":"Подрайон 3"},{"value":4,"label":"Подрайон 4"}],"bedrooms":[{"value":2,"label":"2 спальни"},{"value":3,"label":"3 спальни"}]}`), nil
		case "/api/v1/listings":
			if r.URL.Query().Get("page") == "2" {
				return conversationResponse(200, `{"total":6,"items":[{"unit_id":6,"title":"Villa 6","price":60000}]}`), nil
			}
			return conversationResponse(200, `{"total":6,"items":[{"unit_id":1,"title":"Villa 1"},{"unit_id":2,"title":"Villa 2"},{"unit_id":3,"title":"Villa 3"},{"unit_id":4,"title":"Villa 4"},{"unit_id":5,"title":"Villa 5"}]}`), nil
		case "/api/v1/listings/6":
			return conversationResponse(200, `{"unit_id":6,"title":"Villa 6","price":60000,"address":"Phuket","bedrooms":2,"bathrooms":2,"floor_area":120,"min_lease_months":3,"furnishing":"fully_furnished","availability_status":"from_date","availability_date":"2030-01-01","deposit_amount":10000,"pet_policy":"dogs_allowed","amenities":["Pool"],"description":"Sea view"}`), nil
		case "/api/v1/requests":
			var req rentalRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				return nil, err
			}
			sim.requests = append(sim.requests, req)
			return conversationResponse(200, `{"id":12,"listing_title":"Villa 6","monthly_price":60000,"address":"Phuket"}`), nil
		}
		return conversationResponse(404, `{}`), nil
	})}
	return bot{client: telegram{token: "test", http: telegramHTTP}, manager: telegram{token: "manager", http: telegramHTTP}, api: apiClient{base: "http://backend", http: backendHTTP}, managers: []int64{42}}
}

func (sim *botSimulation) buttonData(t *testing.T, label string) string {
	t.Helper()
	sim.mu.Lock()
	defer sim.mu.Unlock()
	for i := len(sim.calls) - 1; i >= 0; i-- {
		for _, row := range sim.calls[i].Markup.Rows {
			for _, btn := range row {
				if btn.Text == label {
					return btn.Data
				}
			}
		}
	}
	t.Fatalf("button %q not found in Telegram calls", label)
	return ""
}

func TestSimulatedBotSearchAndRequest(t *testing.T) {
	sim := &botSimulation{}
	b := sim.bot()
	b.submissions = testSubmissions(t)
	s := &session{}
	ctx := context.Background()
	client := user{ID: 7, Username: "tester", FirstName: "Test"}
	send := func(text string) { b.handle(ctx, 7, s, update{Message: &message{Text: text, From: client}}) }
	click := func(label, stage string) {
		t.Helper()
		data := sim.buttonData(t, label)
		if !strings.HasPrefix(data, s.nonce) {
			t.Fatalf("button %q is stale", label)
		}
		b.handle(ctx, 7, s, update{Callback: &callback{ID: "click", From: client, Data: data}})
		if s.stage != stage {
			t.Fatalf("click %q: stage %q, want %q", label, s.stage, stage)
		}
	}
	send("/start campaign")
	if s.stage != "menu" {
		t.Fatalf("start: %+v", s)
	}
	click("🔎 Поиск по фильтрам", "type")
	click("Вилла", "district")
	click("Район 1", "subdistrict")
	click("Подрайон 3", "price_min")
	send("50000")
	if s.stage != "price_max" {
		t.Fatalf("minimum: %+v", s)
	}
	send("80000")
	if s.stage != "bedrooms" {
		t.Fatalf("maximum: %+v", s)
	}
	click("2 спальни", "sort")
	click("Сначала дороже", "results")
	if s.total != 2 || s.filters.Sort != "price_desc" {
		t.Fatalf("results: %+v", s)
	}
	click("Следующая страница ➡️", "results")
	if s.page != 2 {
		t.Fatalf("page: %+v", s)
	}
	click("📋 Подробнее", "detail")
	if s.unit != 6 {
		t.Fatalf("detail: %+v", s)
	}
	click("📝 Создать заявку", "request")
	click("Назад", "detail")
	b.results(ctx, 7, s, false)
	click("⬅️ Предыдущая страница", "results")
	click("↕️ Сортировка", "sort")
	click("Сначала дешевле", "results")
	click("Следующая страница ➡️", "results")
	click("📋 Подробнее", "detail")
	click("📝 Создать заявку", "request")
	click("Желаемый срок аренды", "term")
	send("3 месяца")
	if s.stage != "submitted" || len(sim.requests) != 0 {
		t.Fatalf("request should be queued automatically: %+v", s)
	}
	callsBeforeDelivery := len(sim.calls)
	deliverQueuedRequest(t, b)
	if calls := sim.calls[callsBeforeDelivery:]; len(calls) != 1 ||
		calls[0].Method != "sendMessage" || calls[0].ParseMode != "HTML" ||
		calls[0].Text != "<b>✅ Заявка успешно создана</b>\n\nМенеджер скоро свяжется с вами." {
		t.Fatalf("unexpected customer confirmation: %+v", calls)
	}
	if len(sim.requests) != 1 || sim.requests[0].UnitID == nil || *sim.requests[0].UnitID != 6 || sim.requests[0].Term != "3 месяца" || sim.requests[0].Username != "tester" {
		t.Fatalf("saved requests: %+v", sim.requests)
	}
	for _, command := range []string{"/menu", "/start", "/menu@test"} {
		send(command)
		if s.stage != "menu" || sim.calls[len(sim.calls)-1].Method != "sendMessage" {
			t.Fatalf("%s did not send a fresh menu: %+v", command, s)
		}
	}
	*s = session{}
	send("/menu")
	if s.stage != "menu" || sim.calls[len(sim.calls)-1].Method != "sendMessage" {
		t.Fatalf("/menu after session reset: %+v", s)
	}

	sim.mu.Lock()
	defer sim.mu.Unlock()
	var found bool
	for _, route := range sim.routes {
		if strings.Contains(route, "GET /api/v1/listings?") && strings.Contains(route, "price_min=50000") && strings.Contains(route, "subdistrict_id=3") {
			found = true
		}
	}
	if !found {
		t.Fatalf("search filters missing in routes: %v", sim.routes)
	}
}
