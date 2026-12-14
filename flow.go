package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

type bot struct {
	client   telegram
	manager  telegram
	api      apiClient
	managers []int64
	images   string
	decoder  string
	welcome  string
}

type session struct {
	stage        string
	nonce        string
	promptID     int
	filters      searchFilters
	page         int
	position     int
	total        int
	batchSize    int
	unit         int64
	request      rentalRequest
	returnTo     string
	source       string
	pendingStart bool
}

func key() string {
	var raw [16]byte
	rand.Read(raw[:])
	return hex.EncodeToString(raw[:])
}

var sourcePattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
var removeKeyboard = map[string]bool{"remove_keyboard": true}

func (b bot) send(ctx context.Context, t telegram, id int64, text string, markup any) bool {
	if _, err := t.send(ctx, id, text, markup); err != nil {
		slog.Warn("Отправка сообщения", "chat_id", id, "error", err)
		return false
	}
	return true
}

func (b bot) screen(ctx context.Context, id int64, s *session, text string, rows ...[]button) {
	nonce := key()[:12] + ":"
	b.screenWithNonce(ctx, id, s, nonce, text, rows...)
}

func (b bot) screenWithNonce(ctx context.Context, id int64, s *session, nonce, text string, rows ...[]button) {
	for _, row := range rows {
		for i := range row {
			row[i].Data = nonce + row[i].Data
		}
	}
	markup := map[string]any{"inline_keyboard": rows}
	if s.promptID != 0 {
		if edited, err := b.client.edit(ctx, id, s.promptID, text, markup); err == nil {
			if edited.ID != 0 {
				s.promptID = edited.ID
			}
			s.nonce = nonce
			return
		}
	}
	if sent, err := b.client.send(ctx, id, text, markup); err == nil {
		s.promptID = sent.ID
		s.nonce = nonce
	} else {
		slog.Warn("Отправка сообщения", "chat_id", id, "error", err)
	}
}

func menuRow() []button { return []button{{"Главное меню", "menu"}} }

func (b bot) menu(ctx context.Context, id int64, s *session) {
	*s = session{stage: "menu"}
	text := strings.TrimSpace(b.welcome)
	if text == "" {
		text = "🏝️ Аренда жилья на Пхукете"
	}
	b.screen(ctx, id, s, text, []button{{"🔎 Найти жильё", "search"}, {"💬 Заявка на подбор недвижимости", "contact"}}, menuRowForReset())
}

func menuRowForReset() []button { return []button{{"Сбросить поиск", "menu"}} }

func (b bot) register(ctx context.Context, id int64, s *session, u user) {
	if err := b.api.start(ctx, u, s.source); err != nil {
		slog.Warn("Регистрация клиента", "error", err)
		b.screen(ctx, id, s, "Не удалось открыть меню. Попробуйте ещё раз.", []button{{"Повторить", "start"}})
		return
	}
	b.menu(ctx, id, s)
}

func (b bot) handle(ctx context.Context, id int64, s *session, u update) {
	if m := u.Message; m != nil {
		if source, start := startCommand(m.Text); start {
			if s.stage == "phone" {
				b.send(ctx, b.client, id, "Открываю главное меню.", removeKeyboard)
			}
			*s = session{pendingStart: true}
			if sourcePattern.MatchString(source) {
				s.source = source
			}
			b.register(ctx, id, s, m.From)
			return
		}
		if strings.TrimSpace(m.Text) == "/menu" && !s.pendingStart && s.stage != "" {
			if s.stage == "phone" {
				b.send(ctx, b.client, id, "Открываю главное меню.", removeKeyboard)
			}
			b.menu(ctx, id, s)
			return
		}
		if s.stage == "" {
			b.send(ctx, b.client, id, "Нажмите /start, чтобы открыть витрину.", nil)
			return
		}
		switch s.stage {
		case "price_min", "price_max":
			b.budget(ctx, id, s, m.Text)
		case "check_in", "check_out", "term", "phone":
			b.requestInput(ctx, id, s, m)
		default:
			b.send(ctx, b.client, id, "Выберите действие с помощью кнопок или введите /menu.", nil)
		}
		return
	}
	c := u.Callback
	if c == nil {
		return
	}
	action, valid := strings.CutPrefix(c.Data, s.nonce)
	valid = valid && s.nonce != ""
	reply := map[string]any{"callback_query_id": c.ID}
	if !valid {
		reply["text"] = "Эта кнопка устарела. Используйте последнее сообщение или /start."
	}
	if err := b.client.call(ctx, "answerCallbackQuery", reply, nil); err != nil {
		slog.Debug("Подтверждение кнопки", "error", err)
	}
	if !valid {
		return
	}
	switch action {
	case "start":
		if s.pendingStart {
			b.register(ctx, id, s, c.From)
		}
	case "menu":
		if s.stage == "phone" {
			b.send(ctx, b.client, id, "Открываю главное меню.", removeKeyboard)
		}
		b.menu(ctx, id, s)
	case "search":
		s.filters = searchFilters{Sort: "price_asc"}
		s.page, s.position, s.unit, s.batchSize = 1, 0, 0, 0
		s.stage = "batch_prompt"
		b.screen(ctx, id, s, "Сколько объявлений показывать за раз?",
			[]button{{"1 объявление", "choose_batch1"}, {"5 объявлений", "choose_batch5"}}, menuRow())
	case "choose_batch1", "choose_batch5":
		if s.stage != "batch_prompt" {
			return
		}
		s.batchSize = 1
		if action == "choose_batch5" {
			s.batchSize = 5
		}
		b.promptFilter(ctx, id, s, "type")
	case "sort":
		b.promptSort(ctx, id, s)
	case "retry_search":
		b.results(ctx, id, s, true)
	case "retry_filter":
		b.promptFilter(ctx, id, s, s.stage)
	case "left", "right", "results", "item_left", "item_right", "batch1", "batch5":
		if action == "batch1" {
			s.batchSize, s.page, s.position = 1, 1, 0
		}
		if action == "batch5" {
			s.batchSize, s.page, s.position = 5, 1, 0
		}
		if action == "item_left" {
			if s.position > 0 {
				s.position--
			} else if s.page > 1 {
				s.page--
				s.position = 4
			}
		}
		if action == "item_right" {
			if s.position < 4 {
				s.position++
			} else if s.page < s.total {
				s.page++
				s.position = 0
			}
		}
		if action == "left" && s.page > 1 {
			s.page--
			s.position = 0
		}
		if action == "right" && s.page < s.total {
			s.page++
			s.position = 0
		}
		b.results(ctx, id, s, false)
	case "detail":
		b.details(ctx, id, s)
	case "contact":
		b.beginRequest(ctx, id, s)
	case "back_request":
		b.returnFromRequest(ctx, id, s)
	case "dates", "term", "send_request":
		b.requestAction(ctx, id, s, c.From, action)
	default:
		if value, ok := strings.CutPrefix(action, "detail:"); ok {
			if unit, err := strconv.ParseInt(value, 10, 64); err == nil && unit > 0 && s.stage == "results" {
				s.unit = unit
				b.details(ctx, id, s)
			}
			return
		}
		value, ok := strings.CutPrefix(action, "set:")
		if ok {
			b.chooseFilter(ctx, id, s, value)
		}
	}
}

func (b bot) promptFilter(ctx context.Context, id int64, s *session, stage string) {
	s.stage = stage
	q := s.filters.query()
	if stage == "type" {
		q.Del("property_type")
	}
	if stage == "district" {
		q.Del("district_id")
		q.Del("subdistrict_id")
	}
	if stage == "subdistrict" {
		q.Del("subdistrict_id")
	}
	if stage == "bedrooms" {
		q.Del("bedrooms")
	}
	var options filterOptions
	if err := b.api.call(ctx, "/api/v1/filters?"+q.Encode(), nil, &options); err != nil {
		slog.Warn("Получение фильтров", "error", err)
		b.screen(ctx, id, s, "Не удалось загрузить фильтры.", []button{{"Повторить", "retry_filter"}}, menuRow())
		return
	}
	var rows [][]button
	var prompt string
	switch stage {
	case "type":
		prompt = "Выберите тип жилья."
		rows = optionRows(options.PropertyTypes, func(v string) string { return v })
	case "district":
		prompt = "Выберите район Пхукета."
		rows = optionRows(options.Districts, number)
	case "subdistrict":
		prompt = "Выберите подрайон или ищите по всему району."
		rows = optionRows(options.Subdistricts, number)
	case "bedrooms":
		prompt = "Сколько спален нужно?"
		rows = optionRows(options.Bedrooms, number)
	}
	skip := "Пропустить"
	if stage == "subdistrict" {
		skip = "Весь район"
	}
	rows = append(rows, []button{{skip, "set:"}}, menuRow())
	b.screen(ctx, id, s, prompt, rows...)
}

func optionRows[T string | int64](options []filterOption[T], encode func(T) string) [][]button {
	var rows [][]button
	for _, option := range options {
		rows = append(rows, []button{{option.Label, "set:" + encode(option.Value)}})
	}
	return rows
}

func number(v int64) string { return strconv.FormatInt(v, 10) }

func optionalID(value string) *int64 {
	id, err := strconv.ParseInt(value, 10, 64)
	if err != nil {
		return nil
	}
	return &id
}

func (b bot) chooseFilter(ctx context.Context, id int64, s *session, value string) {
	switch s.stage {
	case "type":
		s.filters.PropertyType = value
		b.promptFilter(ctx, id, s, "district")
	case "district":
		s.filters.DistrictID, s.filters.SubdistrictID = optionalID(value), nil
		if s.filters.DistrictID != nil {
			b.promptFilter(ctx, id, s, "subdistrict")
			return
		}
		b.promptBudget(ctx, id, s, "price_min")
	case "subdistrict":
		s.filters.SubdistrictID = optionalID(value)
		b.promptBudget(ctx, id, s, "price_min")
	case "price_min", "price_max":
		s.filters.PriceMin, s.filters.PriceMax = nil, nil
		b.promptFilter(ctx, id, s, "bedrooms")
	case "bedrooms":
		s.filters.Bedrooms = optionalID(value)
		b.promptSort(ctx, id, s)
	case "sort":
		if value == "price_asc" || value == "price_desc" {
			s.filters.Sort = value
		}
		s.page = 1
		b.results(ctx, id, s, true)
	}
}

func (b bot) promptBudget(ctx context.Context, id int64, s *session, stage string) {
	s.stage = stage
	prompt := "💰 Минимальный бюджет (рублей в месяц). Введите целое число без пробелов и знака ₽, например: 75000."
	if stage == "price_max" {
		prompt = "💰 Максимальный бюджет (рублей в месяц). Введите целое число без пробелов и знака ₽, например: 120000."
	}
	b.screen(ctx, id, s, prompt, []button{{"Пропустить бюджет", "set:"}}, menuRow())
}

func (b bot) budget(ctx context.Context, id int64, s *session, input string) {
	input = strings.Join(strings.Fields(input), "")
	value, err := strconv.ParseInt(input, 10, 64)
	if err != nil || value < 0 {
		b.send(ctx, b.client, id, "Введите целое неотрицательное число в рублях без пробелов и знака ₽, например 75000.", nil)
		return
	}
	if s.stage == "price_min" {
		s.filters.PriceMin = &value
		b.promptBudget(ctx, id, s, "price_max")
		return
	}
	if value < *s.filters.PriceMin {
		b.send(ctx, b.client, id, "Максимальный бюджет должен быть не ниже минимального.", nil)
		return
	}
	s.filters.PriceMax = &value
	b.promptFilter(ctx, id, s, "bedrooms")
}

func (b bot) promptSort(ctx context.Context, id int64, s *session) {
	s.stage = "sort"
	b.screen(ctx, id, s, "Как отсортировать объявления?",
		[]button{{"Сначала дешевле", "set:price_asc"}, {"Сначала дороже", "set:price_desc"}}, menuRow())
}

func (b bot) event(ctx context.Context, id int64, eventType string, data map[string]any) {
	data["telegram_user_id"], data["event_type"] = id, eventType
	if err := b.api.call(ctx, "/api/v1/events", data, nil); err != nil {
		slog.Warn("Запись события", "type", eventType, "error", err)
	}
}

func (b bot) results(ctx context.Context, id int64, s *session, newSearch bool) {
	if newSearch {
		b.screen(ctx, id, s, "🔎 Ищу объявления по вашим фильтрам…")
	}
	q := s.filters.query()
	q.Set("sort", s.filters.Sort)
	q.Set("page_size", "5")
	var page listingPage
	for {
		q.Set("page", strconv.Itoa(s.page))
		if err := b.api.call(ctx, "/api/v1/listings?"+q.Encode(), nil, &page); err != nil {
			slog.Warn("Получение объявлений", "error", err)
			action := "results"
			if newSearch {
				action = "retry_search"
			}
			b.screen(ctx, id, s, "Не удалось загрузить объявления.", []button{{"Повторить", action}}, menuRow())
			return
		}
		pages := (page.Total + 4) / 5
		if len(page.Items) > 0 || page.Total == 0 || s.page <= 1 || pages >= s.page {
			break
		}
		s.page = pages
	}
	s.stage, s.total, s.unit = "results", (page.Total+4)/5, 0
	if newSearch {
		b.event(ctx, id, "search", map[string]any{"filters": s.filters})
	}
	controls := []button{{"⚙️ Фильтры", "search"}, {"↕️ Сортировка", "sort"}}
	if len(page.Items) == 0 {
		b.screen(ctx, id, s, "😕 По этим фильтрам ничего не найдено.", controls, menuRow())
		return
	}
	var nav []button
	if s.batchSize != 1 && s.page > 1 {
		nav = append(nav, button{"← Предыдущее", "left"})
	}
	if s.batchSize != 1 && s.page < s.total {
		nav = append(nav, button{"Следующее →", "right"})
	}
	rows := [][]button{{{"1 объявление", "batch1"}, {"5 объявлений", "batch5"}}}
	detailNonce := key()[:12] + ":"
	if s.batchSize == 1 {
		item := page.Items[min(s.position, len(page.Items)-1)]
		rows = append(rows, []button{{"📋 Подробнее", "detail:" + number(item.ID)}})
	}
	if s.batchSize == 1 {
		var itemNav []button
		if s.position > 0 || s.page > 1 {
			itemNav = append(itemNav, button{"← Предыдущее", "item_left"})
		}
		if s.position < len(page.Items)-1 || s.page < s.total {
			itemNav = append(itemNav, button{"Следующее →", "item_right"})
		}
		if len(itemNav) > 0 {
			rows = append(rows, itemNav)
		}
	}
	if len(nav) > 0 {
		rows = append(rows, nav)
	}
	rows = append(rows, controls, menuRow())
	start, end := 0, len(page.Items)
	if s.batchSize == 1 {
		start = min(s.position, len(page.Items)-1)
		end = start + 1
	}
	for i := start; i < end; i++ {
		item := page.Items[i]
		s.unit = item.ID
		caption := listingCaption(item)
		b.photosWithCaption(ctx, id, item.Photos, caption)
		if s.batchSize != 1 {
			numberInResults := (s.page-1)*5 + i + 1
			markup := map[string]any{"inline_keyboard": [][]button{{{Text: "📋 Подробнее", Data: detailNonce + "detail:" + number(item.ID)}}}}
			if _, err := b.client.send(ctx, id, fmt.Sprintf("Объявление %d", numberInResults), markup); err != nil {
				slog.Warn("Отправка кнопки подробностей", "chat_id", id, "error", err)
			}
		}
	}
	// Put controls after the listing media in chat. Telegram cannot move an edited
	// message, so remove the previous controls and send a fresh message below it.
	if s.promptID != 0 {
		if err := b.client.delete(ctx, id, s.promptID); err != nil {
			slog.Debug("Удаление прежней навигации", "error", err)
		}
		s.promptID = 0
	}
	if s.batchSize == 1 {
		s.unit = page.Items[start].ID
		b.screen(ctx, id, s, fmt.Sprintf("📍 Объявление %d из %d · страница %d из %d", (s.page-1)*5+start+1, page.Total, s.page, s.total), rows...)
	} else {
		b.screenWithNonce(ctx, id, s, detailNonce, fmt.Sprintf("🏠 Объявления %d–%d из %d · страница %d из %d", (s.page-1)*5+1, (s.page-1)*5+len(page.Items), page.Total, s.page, s.total), rows...)
	}
}

func listingCaption(item listing) string {
	lines := []string{"🏡 " + item.Title, fmt.Sprintf("💰 %s · %d ₽/мес.", location(item), item.Price)}
	if item.Excerpt != "" {
		lines = append(lines, "📝 "+item.Excerpt)
	}
	return truncateUTF16(strings.Join(lines, "\n\n"), 1024)
}

func location(item listing) string {
	if item.District == item.Subdistrict {
		return item.District
	}
	return strings.Trim(strings.Join([]string{item.District, item.Subdistrict}, ", "), ", ")
}

func detailPath(id int64) string { return "/api/v1/listings/" + url.PathEscape(number(id)) }
