package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"html"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

type bot struct {
	client       telegram
	manager      telegram
	api          apiClient
	managers     []int64
	images       string
	decoder      string
	welcome      string
	errorPreview bool
	submissions  *submissions
}

type session struct {
	stage         string
	nonce         string
	promptID      int
	lastMessageID int
	filters       searchFilters
	page          int
	total         int
	unit          int64
	requestKey    string
	requestSent   bool
	settings      bool
	applied       searchFilters
	priceMin      *int64
	filterValues  []string
	filterLabels  map[string]map[string]string
	resultsScreen screenRef
	detailIDs     []int
	source        string
	pendingStart  bool
	startUpdateID int64
}

func key() string {
	var raw [16]byte
	rand.Read(raw[:])
	return hex.EncodeToString(raw[:])
}

var sourcePattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

const listingsPerPage = 5

const serverErrorText = "⚠️ <b>Произошла ошибка</b>\n\nМы уже работаем над её устранением. Попробуйте ещё раз немного позже."

func (b bot) serverError(ctx context.Context, id int64, s *session, rows ...[]button) {
	b.screenHTML(ctx, id, s, serverErrorText, append(rows, menuRow())...)
}

func (b bot) send(ctx context.Context, t telegram, id int64, text string, markup any) bool {
	if _, err := t.send(ctx, id, text, markup); err != nil {
		logFor(ctx).Warn("message.send_failed", "target_bot", t.role, "error", err)
		return false
	}
	return true
}

func (b bot) screen(ctx context.Context, id int64, s *session, text string, rows ...[]button) {
	nonce := key()[:12] + ":"
	b.screenWithNonce(ctx, id, s, nonce, text, rows)
}

func (b bot) screenHTML(ctx context.Context, id int64, s *session, text string, rows ...[]button) {
	b.screenWithNonce(ctx, id, s, key()[:12]+":", text, rows, "HTML")
}

func (b bot) screenWithNonce(ctx context.Context, id int64, s *session, nonce, text string, rows [][]button, parseMode ...string) {
	for _, row := range rows {
		for i := range row {
			row[i].Data = nonce + row[i].Data
		}
	}
	if rows == nil {
		rows = [][]button{}
	}
	markup := map[string]any{"inline_keyboard": rows}
	// Editing leaves a message in place. After text input, send a new
	// screen below the user's message and then remove the previous screen.
	if s.promptID > s.lastMessageID {
		if edited, err := b.client.edit(ctx, id, s.promptID, text, markup, parseMode...); err == nil {
			if edited.ID != 0 {
				s.promptID = edited.ID
			}
			s.nonce = nonce
			return
		}
	}
	if sent, err := b.client.send(ctx, id, text, markup, parseMode...); err == nil {
		b.clearPrompt(ctx, id, s)
		s.promptID = sent.ID
		s.nonce = nonce
	} else {
		logFor(ctx).Warn("screen.send_failed", "error", err)
	}
}

func (b bot) clearPrompt(ctx context.Context, id int64, s *session) {
	if s.promptID != 0 {
		if err := b.client.delete(ctx, id, s.promptID); err != nil {
			logFor(ctx).Debug("screen.delete_failed", "error", err)
		}
		s.promptID = 0
	}
}

func (b bot) clearListingProgress(ctx context.Context, id int64, s *session) {
	if s.promptID == 0 {
		return
	}
	err := b.client.delete(ctx, id, s.promptID)
	var apiErr telegramError
	if err == nil || (errors.As(err, &apiErr) && apiErr.description == "message to delete not found") {
		s.promptID = 0
		return
	}
	if _, err := b.client.edit(ctx, id, s.promptID, "Загрузка завершена.", nil); err != nil {
		logFor(ctx).Warn("listing.progress_cleanup_failed", "error", err)
	}
}

func menuRow() []button { return []button{{"Главное меню", "menu"}} }

func (b bot) menu(ctx context.Context, id int64, s *session) {
	*s = session{stage: "menu", promptID: s.promptID, lastMessageID: s.lastMessageID}
	text := strings.TrimSpace(b.welcome)
	if text == "" {
		text = "🏝️ Аренда жилья на Пхукете"
	}
	text = "<b>" + html.EscapeString(text) + "</b>\n\n" +
		"🔎 Найдите жилье с помощью нашего бота.\n\n" +
		"💬 Или оставьте заявку, и менеджер подберёт варианты под ваши пожелания."
	b.screenHTML(ctx, id, s, text,
		[]button{{"🔎 Поиск", "search"}},
		[]button{{"💬 Оставить заявку", "contact"}})
}

func (b bot) register(ctx context.Context, id int64, s *session, u user) {
	if err := b.api.start(ctx, u, s.source, s.startUpdateID); err != nil {
		logFor(ctx).Warn("client.register_failed", "error", err)
		b.serverError(ctx, id, s, []button{{"🔄 Повторить", "start"}})
		return
	}
	b.menu(ctx, id, s)
}

func (b bot) closePrompt(ctx context.Context, id int64, s *session) {
	cleanup, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	b.clearPrompt(cleanup, id, s)
}

func (b bot) handle(ctx context.Context, id int64, s *session, u update) error {
	ctx = context.WithValue(ctx, analyticsUpdateKey{}, u.ID)
	if m := u.Message; m != nil {
		s.lastMessageID = max(s.lastMessageID, m.ID)
		if b.errorPreview && strings.TrimSpace(m.Text) == "/test_error" {
			b.serverError(ctx, id, s)
			return nil
		}
		if source, start := startCommand(m.Text); start {
			b.closeDetail(ctx, id, s)
			b.closePrompt(ctx, id, s)
			*s = session{pendingStart: true, startUpdateID: u.ID, lastMessageID: s.lastMessageID}
			if sourcePattern.MatchString(source) {
				s.source = source
			}
			b.register(ctx, id, s, m.From)
			return nil
		}
		if menuCommand(m.Text) {
			b.closeDetail(ctx, id, s)
			b.closePrompt(ctx, id, s)
			b.menu(ctx, id, s)
			return nil
		}
		if s.stage == "" {
			b.send(ctx, b.client, id, "Нажмите /start, чтобы открыть витрину.", nil)
			return nil
		}
		switch s.stage {
		case "price_min", "price_max":
			b.budget(ctx, id, s, m.Text)
		default:
			b.send(ctx, b.client, id, "Выберите действие с помощью кнопок или введите /start.", nil)
		}
		return nil
	}
	c := u.Callback
	if c == nil {
		return nil
	}
	action, valid := strings.CutPrefix(c.Data, s.nonce)
	valid = valid && s.nonce != ""
	reply := map[string]any{"callback_query_id": c.ID}
	if !valid {
		reply["text"] = "Эта кнопка устарела. Используйте последнее сообщение или /start."
	}
	if err := b.client.call(ctx, "answerCallbackQuery", reply, nil); err != nil {
		logFor(ctx).Debug("callback.answer_failed", "error", err)
	}
	if !valid {
		return nil
	}
	switch action {
	case "start":
		if s.pendingStart {
			b.register(ctx, id, s, c.From)
		}
	case "menu":
		b.closeDetail(ctx, id, s)
		b.menu(ctx, id, s)
	case "search":
		s.filters = searchFilters{Sort: "price_asc"}
		s.page = 1
		b.promptBudget(ctx, id, s, "price_min", "")
	case "back":
		b.back(ctx, id, s)
	case "settings":
		b.openSettings(ctx, id, s)
	case "edit:price":
		b.promptBudget(ctx, id, s, "price_min", "")
	case "edit:bedrooms", "edit:type", "edit:district", "edit:subdistrict":
		b.promptFilter(ctx, id, s, strings.TrimPrefix(action, "edit:"))
	case "apply":
		b.closePrompt(ctx, id, s)
		s.restoreResultsScreen()
		s.settings, s.page = false, 1
		b.results(ctx, id, s, true)
	case "keep_price":
		if s.stage == "price_min" && s.priceMin != nil {
			b.budget(ctx, id, s, number(*s.priceMin))
		} else if s.stage == "price_max" && s.filters.PriceMax != nil {
			b.budget(ctx, id, s, number(*s.filters.PriceMax))
		}
	case "next", "skip":
		b.finishFilter(ctx, id, s, action == "skip")
	case "retry_search":
		b.results(ctx, id, s, true)
	case "retry_filter":
		b.promptFilter(ctx, id, s, s.stage)
	case "left", "right", "results":
		if action == "left" && s.page > 1 {
			s.page--
		}
		if action == "right" && s.page < s.total {
			s.page++
		}
		b.results(ctx, id, s, false)
	case "detail":
		b.details(ctx, id, s)
	case "contact":
		return b.beginRequest(ctx, id, s, c.From)
	default:
		if value, ok := strings.CutPrefix(action, "detail:"); ok {
			if unit, err := strconv.ParseInt(value, 10, 64); err == nil && unit > 0 && s.stage == "results" {
				s.unit = unit
				b.details(ctx, id, s)
			}
			return nil
		}
		if value, ok := strings.CutPrefix(action, "set:"); ok {
			b.chooseFilter(ctx, id, s, value)
		}
	}
	return nil
}

func number(v int64) string { return strconv.FormatInt(v, 10) }

func (b bot) event(ctx context.Context, id int64, eventType string, data map[string]any) {
	data["telegram_user_id"], data["event_type"] = id, eventType
	if updateID, _ := ctx.Value(analyticsUpdateKey{}).(int64); updateID > 0 {
		data["update_id"] = updateID
	}
	if err := b.api.analytics(ctx, "/api/v1/events", data); err != nil {
		logFor(ctx).Warn("event.record_failed", "event_type", eventType, "error", err)
	}
}

func (b bot) results(ctx context.Context, id int64, s *session, newSearch bool) {
	s.stage = "results"
	stopProgress := b.searchProgress(ctx, id, s)
	q := s.filters.query()
	q.Set("sort", "price_asc")
	q.Set("page_size", strconv.Itoa(listingsPerPage))
	var page listingPage
	var pages int
	for {
		q.Set("page", strconv.Itoa(s.page))
		if err := b.api.call(ctx, "/api/v1/listings?"+q.Encode(), nil, &page); err != nil {
			stopProgress()
			logFor(ctx).Warn("listings.load_failed", "error", err)
			action := "results"
			if newSearch {
				action = "retry_search"
			}
			b.screenHTML(ctx, id, s, serverErrorText, []button{{"🔄 Повторить", action}}, menuRow(), backRow())
			return
		}
		pages = (page.Total + listingsPerPage - 1) / listingsPerPage
		if len(page.Items) > 0 || page.Total == 0 || s.page <= 1 || pages >= s.page {
			break
		}
		s.page = pages
	}
	s.stage, s.total, s.unit = "results", pages, 0
	if newSearch {
		b.event(ctx, id, "search", map[string]any{"filters": s.filters, "result_count": page.Total})
	}
	controls := []button{{"Настроить фильтры", "settings"}}
	if len(page.Items) == 0 {
		s.page = 1
		stopProgress()
		b.screen(ctx, id, s, "😕 По этим фильтрам ничего не найдено.", controls, menuRow(), backRow())
		return
	}
	var rows [][]button
	if nav := pageButtons(s); len(nav) > 0 {
		rows = append(rows, nav)
	}
	rows = append(rows, controls, menuRow(), backRow())
	detailNonce := key()[:12] + ":"
	s.nonce = detailNonce
	photoCtx, cancelPhotos := context.WithTimeout(ctx, 25*time.Second)
	defer cancelPhotos()
	hasPhotos := false
	for _, item := range page.Items {
		hasPhotos = hasPhotos || len(item.Photos) > 0
	}
	release, available := reserveGallery(photoCtx, hasPhotos)
	defer release()
	prepared := make([]preparedListing, min(listingsPerPage, len(page.Items)))
	var preparation sync.WaitGroup
	for i := range prepared {
		item := page.Items[i]
		if !available {
			item.Photos = nil
		}
		preparation.Go(func() {
			prepared[i] = b.prepareListing(photoCtx, item, detailNonce)
			prepared[i].expectedPhotos = min(maxListingPhotos, len(page.Items[i].Photos))
		})
	}
	preparation.Wait()
	cancelPhotos()
	stopProgress()
	if ctx.Err() != nil {
		return
	}
	b.clearListingProgress(ctx, id, s)
	cards := b
	cards.client.silent = true
	missingPhotos := false
	for _, card := range prepared {
		uploadCtx, cancelUpload := context.WithTimeout(ctx, 15*time.Second)
		if !cards.sendListingWithPhotos(ctx, uploadCtx, id, card) {
			missingPhotos = true
		}
		cancelUpload()
	}
	release()
	offset := (s.page - 1) * listingsPerPage
	message := fmt.Sprintf("🏠 Объявления %d–%d из %d · страница %d из %d", offset+1, offset+len(prepared), page.Total, s.page, s.total)
	if missingPhotos {
		message += "\n\nЧасть фотографий не удалось загрузить."
	}
	b.screenWithNonce(ctx, id, s, detailNonce, message, rows)
}

func pageButtons(s *session) []button {
	var buttons []button
	if s.page > 1 {
		buttons = append(buttons, button{"⬅️ Предыдущая страница", "left"})
	}
	if s.page < s.total {
		buttons = append(buttons, button{"Следующая страница ➡️", "right"})
	}
	return buttons
}

func searchProgressText(dots int) string {
	return "🔎 <b>Ищем объявления" + strings.Repeat(".", dots) +
		"</b>\n\nПодбираем варианты по вашим параметрам."
}

func (b bot) searchProgress(ctx context.Context, id int64, s *session) func() {
	return b.progress(ctx, id, s, searchProgressText)
}

func (b bot) progress(ctx context.Context, id int64, s *session, text func(int) string) func() {
	s.nonce = ""
	b.screenHTML(ctx, id, s, text(1))
	messageID := s.promptID
	if s.nonce == "" || messageID == 0 {
		return func() {}
	}
	progressCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		dots := 2
		for {
			select {
			case <-progressCtx.Done():
				return
			case <-ticker.C:
				_, err := b.client.edit(progressCtx, id, messageID, text(dots), nil, "HTML")
				if err != nil {
					return
				}
				dots++
				if dots > 3 {
					dots = 1
				}
			}
		}
	}()
	return func() {
		cancel()
		<-done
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
