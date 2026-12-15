package main

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf16"
)

func (b bot) details(ctx context.Context, id int64, s *session) {
	var item listing
	if err := b.api.call(ctx, detailPath(s.unit), nil, &item); err != nil {
		slog.Warn("Получение объявления", "unit_id", s.unit, "error", err)
		b.screen(ctx, id, s, "Не удалось загрузить объявление.",
			[]button{{"Повторить", "detail"}, {"К результатам", "results"}}, menuRow())
		return
	}
	if s.stage != "detail" {
		b.event(ctx, id, "listing_open", map[string]any{"unit_id": item.ID})
	}
	s.stage = "detail"
	lines := []string{"📌 ПАРАМЕТРЫ"}
	add := func(label, value string) {
		if strings.TrimSpace(value) != "" {
			lines = append(lines, "• "+label+": "+value)
		}
	}
	add("Адрес", item.Address)
	add("Тип жилья", item.PropertyType)
	bedrooms := number(item.Bedrooms)
	if item.Bedrooms == 0 {
		bedrooms = "студия"
	}
	add("Спальни", bedrooms)
	if item.Bathrooms > 0 {
		add("Ванные комнаты", fmt.Sprintf("%g", item.Bathrooms))
	}
	if item.FloorArea > 0 {
		add("Площадь", fmt.Sprintf("%g м²", item.FloorArea))
	}
	if item.MinLease != nil {
		add("Минимальный срок аренды", fmt.Sprintf("%d мес.", *item.MinLease))
	}
	add("Меблировка", map[string]string{
		"fully_furnished": "полностью меблировано", "partly_furnished": "частично меблировано", "unfurnished": "без мебели",
	}[item.Furnishing])
	switch item.Availability {
	case "available_now":
		add("Доступность", "доступно сейчас")
	case "from_date":
		if item.AvailableFrom != "" {
			add("Доступность", "с "+item.AvailableFrom)
		}
	case "check_availability":
		add("Доступность", "уточнить у менеджера")
	}
	if item.Deposit != nil {
		add("Депозит", fmt.Sprintf("%d RUB", *item.Deposit))
	}
	add("Питомцы", map[string]string{
		"not_allowed": "нельзя", "all_pets": "можно", "dogs_allowed": "разрешены собаки", "cats_allowed": "разрешены кошки",
	}[item.PetPolicy])
	if len(item.Amenities) > 0 {
		lines = append(lines, "\n✨ УДОБСТВА", "• "+strings.Join(item.Amenities, ", "))
	}
	details := strings.Join(lines, "\n")
	description := strings.TrimSpace(item.Description)
	caption := truncateUTF16(fmt.Sprintf("🏡 %s\n\n💰 %d ₽ в месяц", item.Title, item.Price), 1024)
	b.clearPrompt(ctx, id, s)
	b.photosWithCaption(ctx, id, item.Photos, caption)
	if description != "" {
		if details != "" {
			details += "\n\n"
		}
		details += "📝 ОПИСАНИЕ\n" + description
	}
	for _, chunk := range messageChunks(details, 3900) {
		if chunk != "" {
			b.send(ctx, b.client, id, chunk, nil)
		}
	}
	b.screen(ctx, id, s, "Выберите действие с объявлением:",
		[]button{{"📝 Создать заявку", "contact"}, {"К результатам", "results"}}, menuRow())
}

func messageChunks(text string, limit int) []string {
	chars := []rune(text)
	var chunks []string
	for len(chars) > 0 {
		n, units, lastBreak := 0, 0, 0
		for n < len(chars) {
			width := utf16.RuneLen(chars[n])
			if units+width > limit {
				break
			}
			units += width
			n++
			if chars[n-1] == '\n' || chars[n-1] == ' ' {
				lastBreak = n
			}
		}
		if n < len(chars) && lastBreak > n/2 {
			n = lastBreak
		}
		chunk := strings.TrimSpace(string(chars[:n]))
		if chunk != "" {
			chunks = append(chunks, chunk)
		}
		chars = chars[n:]
	}
	return chunks
}

func (b bot) photos(ctx context.Context, id int64, paths []photo) {
	b.photosWithCaption(ctx, id, paths, "")
}

func (b bot) sendListing(ctx context.Context, id int64, item listing, nonce string) {
	caption := listingCaption(item)
	markup := map[string]any{"inline_keyboard": [][]button{{{"📋 Подробнее", nonce + "detail:" + number(item.ID)}}}}
	if len(item.Photos) == 1 {
		path := item.Photos[0].Path
		data, err := b.jpeg(ctx, path)
		if err != nil {
			slog.Warn("Чтение фотографии", "file", filepath.Base(path), "error", err)
		} else if err := b.client.sendPhotos(ctx, id, [][]byte{data}, caption, markup); err == nil {
			return
		} else {
			slog.Warn("Отправка фотографии", "chat_id", id, "error", err)
		}
	} else if len(item.Photos) > 1 {
		// An album cannot have an inline keyboard. Send its description with the button below it.
		b.photos(ctx, id, item.Photos)
	}
	b.send(ctx, b.client, id, caption, markup)
}

func (b bot) photosWithCaption(ctx context.Context, id int64, paths []photo, caption string) {
	const albumSize = 10
	failed := false
	captionPending := caption
	for offset := 0; offset < len(paths) && ctx.Err() == nil; offset += albumSize {
		var album [][]byte
		for _, photo := range paths[offset:min(offset+albumSize, len(paths))] {
			data, err := b.jpeg(ctx, photo.Path)
			if err != nil {
				slog.Warn("Чтение фотографии", "file", filepath.Base(photo.Path), "error", err)
				failed = true
				continue
			}
			album = append(album, data)
		}
		if len(album) == 0 {
			continue
		}
		if err := b.client.sendPhotos(ctx, id, album, captionPending, nil); err != nil {
			slog.Warn("Отправка фотографий", "chat_id", id, "error", err)
			failed = true
		}
		captionPending = ""
	}
	if len(paths) == 0 && caption != "" {
		b.send(ctx, b.client, id, caption, nil)
	}
	if failed {
		b.send(ctx, b.client, id, "Часть фотографий сейчас недоступна.", nil)
	}
}

func utf16Length(text string) int {
	return len(utf16.Encode([]rune(text)))
}

func truncateUTF16(text string, limit int) string {
	var out strings.Builder
	units := 0
	for _, r := range text {
		width := utf16.RuneLen(r)
		if units+width > limit {
			break
		}
		out.WriteRune(r)
		units += width
	}
	return out.String()
}

func (b bot) jpeg(ctx context.Context, name string) ([]byte, error) {
	path, err := filepath.EvalSymlinks(name)
	if err != nil {
		return nil, err
	}
	if !filepath.IsAbs(path) || !strings.HasPrefix(path, b.images+string(filepath.Separator)) {
		return nil, fmt.Errorf("путь фотографии находится вне каталога")
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	var img image.Image
	switch strings.ToLower(filepath.Ext(path)) {
	case ".webp":
		pngData, err := exec.CommandContext(ctx, b.decoder, path, "-resize", "1600", "0", "-quiet", "-o", "-").Output()
		if err != nil {
			return nil, err
		}
		img, err = png.Decode(bytes.NewReader(pngData))
		if err != nil {
			return nil, err
		}
	case ".jpg", ".jpeg":
		file, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		img, err = jpeg.Decode(file)
		_ = file.Close()
		if err != nil {
			return nil, err
		}
	case ".png":
		file, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		img, err = png.Decode(file)
		_ = file.Close()
		if err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("неподдерживаемый формат фотографии")
	}
	var out bytes.Buffer
	if err := jpeg.Encode(&out, img, &jpeg.Options{Quality: 86}); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}
