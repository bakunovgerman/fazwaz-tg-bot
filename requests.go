package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

var phuket = time.FixedZone("Asia/Bangkok", 7*60*60)

func (b bot) beginRequest(ctx context.Context, id int64, s *session) {
	s.returnTo = s.stage
	s.request = rentalRequest{Key: key(), TelegramID: id, Filters: s.filters}
	if s.stage == "detail" && s.unit > 0 {
		unit := s.unit
		s.request.UnitID = &unit
		b.event(ctx, id, "contact_manager", map[string]any{"unit_id": unit})
	}
	s.stage = "request"
	b.screen(ctx, id, s, "Что удобнее указать для заявки? Она отправится сразу после ввода даты выезда или срока аренды.",
		[]button{{"Даты заезда и выезда", "dates"}},
		[]button{{"Желаемый срок аренды", "term"}},
		[]button{{"Назад", "back_request"}}, menuRow())
}

func (b bot) returnFromRequest(ctx context.Context, id int64, s *session) {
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

func (b bot) requestAction(ctx context.Context, id int64, s *session, action string) {
	switch action {
	case "dates":
		s.stage = "check_in"
		b.screen(ctx, id, s, "Введите дату заезда в формате ДД.ММ.ГГГГ.",
			[]button{{"Назад", "back_request"}}, menuRow())
	case "term":
		s.stage = "term"
		b.screen(ctx, id, s, "Введите желаемый срок аренды, например «3 месяца».",
			[]button{{"Назад", "back_request"}}, menuRow())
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

func (b bot) requestInput(ctx context.Context, id int64, s *session, m *message) error {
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
			return nil
		}
		iso := date.Format(time.DateOnly)
		if s.stage == "check_in" {
			today := time.Now().In(phuket).Format(time.DateOnly)
			if iso < today {
				b.send(ctx, b.client, id, "Дата заезда должна быть сегодня или позже по времени Пхукета.", nil)
				return nil
			}
			s.request.CheckIn = iso
			s.stage = "check_out"
			b.clearPrompt(ctx, id, s)
			b.screen(ctx, id, s, "Введите дату выезда в формате ДД.ММ.ГГГГ. Дата выезда должна быть позже даты заезда.",
				[]button{{"Назад", "back_request"}}, menuRow())
			return nil
		}
		if iso <= s.request.CheckIn {
			b.send(ctx, b.client, id, "Дата выезда должна быть позже даты заезда. Введите дату выезда в формате ДД.ММ.ГГГГ.", nil)
			return nil
		}
		s.request.CheckOut = iso
	case "term":
		text = strings.Join(strings.Fields(text), " ")
		if text == "" || strings.HasPrefix(text, "/") || utf8.RuneCountInString(text) > 120 {
			b.send(ctx, b.client, id, "Введите срок аренды длиной до 120 символов.", nil)
			return nil
		}
		s.request.Term = text
	default:
		return nil
	}
	s.request.Username, s.request.FirstName, s.request.LastName = m.From.Username, m.From.FirstName, m.From.LastName
	if err := b.submissions.enqueue(ctx, s.request); err != nil {
		logFor(ctx).Error("rental_request.queue_write_failed", "error", err)
		return err
	}
	*s = session{stage: "submitted", promptID: s.promptID}
	return nil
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
