package main

import (
	"context"
	"fmt"
	"strings"
	"time"
)

func (b bot) beginRequest(ctx context.Context, id int64, s *session, from user) error {
	if s.requestSent || (s.stage != "menu" && s.stage != "detail") {
		return nil
	}
	if s.requestKey == "" {
		s.requestKey = key()
	}
	req := rentalRequest{
		Key: s.requestKey, TelegramID: id,
		Username: from.Username, FirstName: from.FirstName, LastName: from.LastName,
	}
	if s.stage == "detail" && s.unit > 0 {
		unit := s.unit
		req.UnitID, req.Filters = &unit, s.filters
	}
	if err := b.submissions.enqueue(ctx, req); err != nil {
		logFor(ctx).Error("rental_request.queue_write_failed", "error", err)
		return err
	}
	s.requestSent = true
	if req.UnitID != nil {
		b.event(ctx, id, "contact_manager", map[string]any{"unit_id": *req.UnitID})
	}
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
		checkIn, inErr := time.Parse(time.DateOnly, req.CheckIn)
		checkOut, outErr := time.Parse(time.DateOnly, req.CheckOut)
		if inErr == nil && outErr == nil {
			interest += fmt.Sprintf("\n📅 Заезд: %s · выезд: %s", checkIn.Format("02.01.2006"), checkOut.Format("02.01.2006"))
		}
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
