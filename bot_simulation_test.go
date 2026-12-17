package main

import (
	"context"
	"encoding/json"
	"fmt"
	"image"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

type simulatedTelegramCall struct {
	Method    string
	MessageID int `json:"message_id"`
	Text      string
	ParseMode string `json:"parse_mode"`
	Markup    struct {
		Rows [][]button `json:"inline_keyboard"`
	} `json:"reply_markup"`
}

type botSimulation struct {
	mu        sync.Mutex
	calls     []simulatedTelegramCall
	routes    []string
	requests  []rentalRequest
	photos    []photo
	messageID int
}

func (sim *botSimulation) bot() bot {
	telegramHTTP := &http.Client{Transport: diagnosticTransport(func(r *http.Request) (*http.Response, error) {
		var call simulatedTelegramCall
		call.Method = r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		if call.Method != "sendMediaGroup" {
			if err := json.NewDecoder(r.Body).Decode(&call); err != nil {
				return nil, err
			}
		}
		sim.mu.Lock()
		defer sim.mu.Unlock()
		defer func() { sim.calls = append(sim.calls, call) }()
		switch call.Method {
		case "sendMediaGroup":
			sim.messageID += 2
			return conversationResponse(200, fmt.Sprintf(`{"ok":true,"result":[{"message_id":%d},{"message_id":%d}]}`, sim.messageID-1, sim.messageID)), nil
		case "sendMessage":
			sim.messageID++
			call.MessageID = sim.messageID
		}
		return conversationResponse(200, fmt.Sprintf(`{"ok":true,"result":{"message_id":%d}}`, call.MessageID)), nil
	})}
	backendHTTP := &http.Client{Transport: diagnosticTransport(func(r *http.Request) (*http.Response, error) {
		sim.mu.Lock()
		defer sim.mu.Unlock()
		sim.routes = append(sim.routes, r.Method+" "+r.URL.RequestURI())
		switch r.URL.Path {
		case "/api/v1/clients/start", "/api/v1/events":
			return conversationResponse(200, `{}`), nil
		case "/api/v1/filters":
			q := r.URL.Query()
			bedrooms := `[{"value":2,"label":"2 спальни"},{"value":3,"label":"3 спальни"}]`
			types := `[{"value":"villa","label":"Вилла"},{"value":"condo","label":"Кондо"}]`
			if q.Get("price_max") == "60000" {
				bedrooms = `[{"value":2,"label":"2 спальни"}]`
				types = `[{"value":"condo","label":"Кондо"}]`
			}
			districts := `[{"value":1,"label":"Район 1"},{"value":2,"label":"Район 2"}]`
			subdistricts := `[{"value":3,"label":"Подрайон 3","district_id":1}]`
			if q.Get("district_id") == "2" {
				subdistricts = `[{"value":4,"label":"Подрайон 4","district_id":2}]`
			}
			return conversationResponse(200, fmt.Sprintf(`{"bedrooms":%s,"property_types":%s,"districts":%s,"subdistricts":%s}`, bedrooms, types, districts, subdistricts)), nil
		case "/api/v1/listings":
			if r.URL.Query().Get("page") == "2" {
				return conversationResponse(200, `{"total":6,"items":[{"unit_id":6,"title":"Villa 6","price":60000}]}`), nil
			}
			return conversationResponse(200, `{"total":6,"items":[{"unit_id":1,"title":"Villa 1"},{"unit_id":2,"title":"Villa 2"},{"unit_id":3,"title":"Villa 3"},{"unit_id":4,"title":"Villa 4"},{"unit_id":5,"title":"Villa 5"}]}`), nil
		case "/api/v1/listings/6":
			photos, _ := json.Marshal(sim.photos)
			return conversationResponse(200, `{"photos":`+string(photos)+`, "unit_id":6,"title":"Villa 6","price":60000,"address":"Phuket","bedrooms":2,"bathrooms":2,"floor_area":120,"min_lease_months":3,"furnishing":"fully_furnished","availability_status":"from_date","availability_date":"2030-01-01","deposit_amount":10000,"pet_policy":"dogs_allowed","amenities":["Pool"],"description":"Sea view"}`), nil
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
	var err error
	b.images, err = filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	img, err := encodeTelegramPhoto(image.NewRGBA(image.Rect(0, 0, 2, 2)))
	if err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		path := filepath.Join(b.images, fmt.Sprintf("%d.jpg", i))
		if err := os.WriteFile(path, img, 0600); err != nil {
			t.Fatal(err)
		}
		sim.photos = append(sim.photos, photo{Path: path})
	}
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
	click("🔎 Поиск", "price_min")
	click("Назад", "menu")
	click("🔎 Поиск", "price_min")
	send("50000")
	send("80000")
	click("2 спальни", "bedrooms")
	click("3 спальни", "bedrooms")
	click("✅ 2 спальни", "bedrooms")
	click("2 спальни", "bedrooms")
	click("Назад", "price_max")
	if text := sim.calls[len(sim.calls)-1].Text; !strings.Contains(text, "50000 ₽/мес.") || !strings.Contains(text, "80000 ₽/мес.") {
		t.Fatalf("budget values missing: %s", text)
	}
	click("Оставить значение", "bedrooms")
	if data := sim.buttonData(t, "✅ 3 спальни"); !strings.HasPrefix(data, s.nonce) {
		t.Fatal("selected bedrooms did not survive back navigation")
	}
	click("Далее", "type")
	click("Вилла", "type")
	click("Кондо", "type")
	click("Далее", "results")
	click("Назад", "type")
	click("✅ Кондо", "type")
	click("Кондо", "type")
	click("Далее", "results")
	click("Следующая страница ➡️", "results")
	listNonce, listID := s.nonce, s.promptID
	start := len(sim.calls)
	click("📋 Подробнее", "detail")
	if s.unit != 6 {
		t.Fatalf("detail: %+v", s)
	}
	var lastID = sim.messageID
	if len(s.detailIDs) != 4 {
		t.Fatalf("expected heading, two photos and description: %v", s.detailIDs)
	}
	click("📝 Создать заявку", "detail")
	click("📝 Создать заявку", "detail")
	click("Назад", "results")
	var deleted []int
	for _, call := range sim.calls[start:] {
		if call.Method == "deleteMessage" {
			deleted = append(deleted, call.MessageID)
		}
	}
	slices.Sort(deleted)
	if !slices.Equal(deleted, []int{lastID - 5, lastID - 4, lastID - 3, lastID - 2, lastID - 1, lastID}) ||
		s.page != 2 || s.nonce != listNonce || s.promptID != listID || sim.messageID != lastID {
		t.Fatalf("detail cleanup = %v, last detail ID %d, session = %+v", deleted, lastID, s)
	}
	click("Настроить фильтры", "settings")
	click("Цена: 50000–80000 ₽/мес.", "price_min")
	click("Оставить значение", "price_max")
	send("60000")
	click("Назад", "results")
	if s.page != 2 || s.nonce != listNonce || !slices.Equal(s.filters.BedroomCounts, []int64{3, 2}) || len(s.filters.PropertyTypes) != 2 {
		t.Fatalf("draft settings affected the list: %+v", s)
	}
	click("Настроить фильтры", "settings")
	click("Район: любой", "district")
	click("Район 1", "settings")
	click("Подрайон: весь район", "subdistrict")
	click("Подрайон 3", "settings")
	click("Район: Район 1", "district")
	click("Район 2", "settings")
	if s.filters.SubdistrictID != nil {
		t.Fatal("subdistrict from the old district was retained")
	}
	click("Подрайон: весь район", "subdistrict")
	click("Подрайон 4", "settings")
	click("Цена: 50000–80000 ₽/мес.", "price_min")
	click("Оставить значение", "price_max")
	send("60000")
	if !slices.Equal(s.filters.BedroomCounts, []int64{2}) || !slices.Equal(s.filters.PropertyTypes, []string{"condo"}) || s.filters.SubdistrictID == nil {
		t.Fatalf("dependent filters not revalidated: %+v", s.filters)
	}
	click("Применить", "results")
	if s.page != 1 {
		t.Fatalf("applied filters should reset pagination: %d", s.page)
	}
	for i := range 2 {
		if i == 1 {
			send("/menu")
			click("💬 Оставить заявку", "menu")
			click("💬 Оставить заявку", "menu")
		}
		callsBefore := len(sim.calls)
		deliverQueuedRequest(t, b)
		if calls := sim.calls[callsBefore:]; len(calls) != 1 || calls[0].Method != "sendMessage" ||
			calls[0].Text != "✅ Заявка отправлена! Менеджер напишет Вам в Telegram в ближайшее время." {
			t.Fatalf("unexpected confirmation: %+v", calls)
		}
	}
	if len(sim.requests) != 2 || sim.requests[0].UnitID == nil || *sim.requests[0].UnitID != 6 || sim.requests[1].UnitID != nil {
		t.Fatalf("saved requests: %+v", sim.requests)
	}
	for _, req := range sim.requests {
		if req.Term != "" || req.CheckIn != "" || req.CheckOut != "" || req.Username != "tester" || strings.Contains(managerMessage(req, requestReceipt{ID: 1}), "📅") {
			t.Fatalf("unexpected request or manager notification: %+v", req)
		}
	}
	for _, want := range []string{
		"bedrooms=3&bedrooms=2&page=2&page_size=5&price_max=80000&price_min=50000&property_type=villa&property_type=condo&sort=price_asc",
		"bedrooms=2&district_id=2&page=1&page_size=5&price_max=60000&price_min=50000&property_type=condo&sort=price_asc&subdistrict_id=4",
	} {
		if !slices.Contains(sim.routes, "GET /api/v1/listings?"+want) {
			t.Fatalf("missing search %s in %v", want, sim.routes)
		}
	}
}
