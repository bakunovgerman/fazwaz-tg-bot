package main

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

const sendWithoutPhone = "Отправить без телефона"

var phonePattern = regexp.MustCompile(`^\+?[0-9]{5,20}$`)

func (b bot) beginRequest(ctx context.Context, id int64, s *session) {
	s.returnTo = s.stage
	s.request = rentalRequest{Key: key(), TelegramID: id, Filters: s.filters}
	if s.unit > 0 {
		unit := s.unit
		s.request.UnitID = &unit
		b.event(ctx, id, "contact_manager", map[string]any{"unit_id": unit})
	}
	s.stage = "request"
	b.screen(ctx, id, s, "Что удобнее указать для заявки?",
		[]button{{"Даты заезда и выезда", "dates"}, {"Желаемый срок аренды", "term"}},
		[]button{{"Назад", "back_request"}}, menuRow())
}

func (b bot) returnFromRequest(ctx context.Context, id int64, s *session) {
	if s.stage == "phone" {
		b.send(ctx, b.client, id, "Возвращаюсь к предыдущему экрану.", removeKeyboard)
	}
	s.request = rentalRequest{}
	switch s.returnTo {
	case "results":
		b.results(ctx, id, s, false)
	case "detail":
		s.stage = "detail"
		b.details(ctx, id, s)
	default:
		b.menu(ctx, id, s)
	}
}

func (b bot) requestAction(ctx context.Context, id int64, s *session, u user, action string) {
	switch action {
	case "dates":
		s.stage = "check_in"
		b.screen(ctx, id, s, "Введите дату заезда в формате ДД.ММ.ГГГГ.",
			[]button{{"Назад", "back_request"}}, menuRow())
	case "term":
		s.stage = "term"
		b.screen(ctx, id, s, "Введите желаемый срок аренды, например «3 месяца».",
			[]button{{"Назад", "back_request"}}, menuRow())
	case "send_request":
		if s.stage == "confirm_request" {
			b.saveRequest(ctx, id, s, u)
		}
	}
}

func rentalDate(text string) (time.Time, error) {
	for _, layout := range []string{"02.01.2006", time.DateOnly} {
		date, err := time.Parse(layout, text)
		if err == nil {
			return date, nil
		}
	}
	return time.Time{}, errors.New("некорректная дата")
}

func (b bot) requestInput(ctx context.Context, id int64, s *session, m *message) {
	text := strings.TrimSpace(m.Text)
	switch s.stage {
	case "check_in", "check_out":
		date, err := rentalDate(text)
		if err != nil {
			label := "заезда"
			if s.stage == "check_out" {
				label = "выезда"
			}
			b.send(ctx, b.client, id, "Введите существующую дату "+label+" в формате ДД.ММ.ГГГГ.", nil)
			return
		}
		iso := date.Format(time.DateOnly)
		if s.stage == "check_in" {
			today := time.Now().In(time.FixedZone("Asia/Bangkok", 7*60*60)).Format(time.DateOnly)
			if iso < today {
				b.send(ctx, b.client, id, "Дата заезда должна быть сегодня или позже по времени Пхукета.", nil)
				return
			}
			s.request.CheckIn = iso
			s.stage = "check_out"
			b.clearPrompt(ctx, id, s)
			b.screen(ctx, id, s, "Введите дату выезда в формате ДД.ММ.ГГГГ. Дата выезда должна быть позже даты заезда.",
				[]button{{"Назад", "back_request"}}, menuRow())
			return
		}
		if iso <= s.request.CheckIn {
			b.send(ctx, b.client, id, "Дата выезда должна быть позже даты заезда. Введите дату выезда в формате ДД.ММ.ГГГГ.", nil)
			return
		}
		s.request.CheckOut = iso
	case "term":
		text = strings.Join(strings.Fields(text), " ")
		if text == "" || utf8.RuneCountInString(text) > 120 {
			b.send(ctx, b.client, id, "Введите срок аренды длиной до 120 символов.", nil)
			return
		}
		s.request.Term = text
	case "phone":
		if m.Contact != nil && m.Contact.UserID == id {
			phone := strings.Join(strings.Fields(m.Contact.Number), "")
			if !phonePattern.MatchString(phone) {
				b.send(ctx, b.client, id, "Не удалось прочитать номер. Попробуйте ещё раз или отправьте заявку без телефона.", nil)
				return
			}
			s.request.Phone = phone
		} else if text != sendWithoutPhone {
			b.send(ctx, b.client, id, "Поделитесь своим номером с помощью кнопки или отправьте заявку без телефона.", nil)
			return
		}
		b.send(ctx, b.client, id, "Отправляю заявку.", removeKeyboard)
		b.saveRequest(ctx, id, s, m.From)
		return
	}
	if m.From.Username != "" {
		b.saveRequest(ctx, id, s, m.From)
		return
	}
	s.stage, s.nonce = "phone", ""
	b.send(ctx, b.client, id, "У вашего аккаунта нет @username. Поделитесь телефоном, чтобы менеджер мог связаться с вами.",
		map[string]any{
			"keyboard":        [][]map[string]any{{{"text": "Поделиться телефоном", "request_contact": true}}, {{"text": sendWithoutPhone}}},
			"resize_keyboard": true, "one_time_keyboard": true,
		})
}

func (b bot) saveRequest(ctx context.Context, id int64, s *session, u user) {
	s.stage = "confirm_request"
	s.request.Username, s.request.FirstName, s.request.LastName = u.Username, u.FirstName, u.LastName
	var receipt requestReceipt
	if err := b.api.call(ctx, "/api/v1/requests", s.request, &receipt); err != nil {
		logFor(ctx).Warn("rental_request.save_failed", "error", err)
		var status backendError
		if errors.As(err, &status) && status.status == 404 {
			b.screen(ctx, id, s, "Запись не найдена. Откройте /start и попробуйте ещё раз.", menuRow())
		} else {
			b.screen(ctx, id, s, "Не удалось подтвердить сохранение заявки.",
				[]button{{"Повторить отправку", "send_request"}, {"Назад", "back_request"}}, menuRow())
		}
		return
	}
	text := managerMessage(s.request, receipt)
	s.nonce = ""
	delivered := false
	for _, managerID := range b.managers {
		if err := b.manager.sendHTML(ctx, managerID, text); err == nil {
			delivered = true
		} else {
			logFor(ctx).Warn("rental_request.notify_failed", "error", err)
		}
	}
	note := "✅ <b>Заявка отправлена!</b>\n\nСпасибо за обращение в ThaiNest. Менеджер скоро свяжется с вами и поможет с подбором жилья."
	if !delivered {
		note = "✅ <b>Заявка сохранена.</b>\n\nСейчас не удалось уведомить менеджеров."
	}
	noContact := s.request.Phone == "" && s.request.Username == ""
	if noContact {
		note = "✅ <b>Заявка сохранена.</b>\n\nКонтакт для ответа не указан."
		if !delivered {
			note += " Сейчас не удалось уведомить менеджеров."
		}
	}
	var rows [][]button
	if s.returnTo == "results" || s.returnTo == "detail" {
		rows = append(rows, []button{{"К результатам", "results"}})
	}
	*s = session{stage: "request_sent", filters: s.filters, page: s.page, total: s.total}
	b.screenHTML(ctx, id, s, note, append(rows, menuRow())...)
}

func managerMessage(req rentalRequest, receipt requestReceipt) string {
	escape := func(value string) string {
		return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", "\"", "&quot;").Replace(value)
	}
	interest := "Подбор жилья на Пхукете"
	if req.UnitID != nil {
		address := receipt.Address
		if strings.TrimSpace(address) == "" {
			address = "адрес не указан"
		}
		interest = fmt.Sprintf("Объявление №%d: %s\n💰 %d ₽/мес. · %s", *req.UnitID, escape(receipt.Title), receipt.Price, escape(address))
	}
	if req.Term != "" {
		interest += "\n📅 Срок аренды: " + escape(req.Term)
	} else {
		checkIn, _ := time.Parse(time.DateOnly, req.CheckIn)
		checkOut, _ := time.Parse(time.DateOnly, req.CheckOut)
		interest += fmt.Sprintf("\n📅 Заезд: %s · выезд: %s", checkIn.Format("02.01.2006"), checkOut.Format("02.01.2006"))
	}
	name := strings.TrimSpace(req.FirstName + " " + req.LastName)
	if name == "" {
		name = "не указано"
	}
	lines := []string{fmt.Sprintf("📩 <b>Новая заявка №%d</b>", receipt.ID), "", "🏠 " + interest, "",
		"👤 <b>Клиент</b>", "Имя: " + escape(name), "Telegram ID: " + number(req.TelegramID)}
	if req.Username != "" {
		lines = append(lines, "Telegram: @"+escape(req.Username))
	}
	if req.Phone != "" {
		lines = append(lines, "Телефон: "+escape(req.Phone))
	}
	if req.Username == "" && req.Phone == "" {
		lines = append(lines, "Контакт клиента отсутствует.")
	}
	return strings.Join(lines, "\n")
}
