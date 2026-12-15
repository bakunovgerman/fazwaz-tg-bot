package main

import (
	"bytes"
	"context"
	"fmt"
	"html"
	"image"
	"image/jpeg"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf16"
)

func (b bot) details(ctx context.Context, id int64, s *session) {
	stopProgress := b.progress(ctx, id, s, func(dots int) string {
		return "📋 <b>Загружаем объявление" + strings.Repeat(".", dots) + "</b>\n\nПодготавливаем все фотографии и описание."
	})
	var item listing
	if err := b.api.call(ctx, detailPath(s.unit), nil, &item); err != nil {
		stopProgress()
		logFor(ctx).Warn("listing.load_failed", "unit_id", s.unit, "error", err)
		rows := detailPageRows(s)
		rows = append(rows, []button{{"🔄 Повторить", "detail"}}, menuRow())
		b.screen(ctx, id, s, "Не удалось загрузить объявление.", rows...)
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
	photos, photosFailed := b.preparePhotos(ctx, item.Photos)
	stopProgress()
	if ctx.Err() != nil {
		return
	}
	b.clearPrompt(ctx, id, s)
	title := html.EscapeString(truncateUTF16(item.Title, 3900))
	header := fmt.Sprintf("📋 <b>Подробная информация</b>\n\n🏡 %s\n💰 %d ₽ в месяц", title, item.Price)
	if err := b.client.sendHTML(ctx, id, header); err != nil {
		logFor(ctx).Warn("listing.header_failed", "error", err)
	}
	b.photos(ctx, id, photos, photosFailed)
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
	rows := detailPageRows(s)
	rows = append(rows, []button{{"📝 Создать заявку", "contact"}}, []button{{"🏠 Главное меню", "menu"}})
	b.screen(ctx, id, s, "Выберите действие с объявлением:", rows...)
}

func detailPageRows(s *session) [][]button {
	var rows [][]button
	for _, nav := range pageButtons(s) {
		rows = append(rows, []button{nav})
	}
	return rows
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

type preparedListing struct {
	caption string
	markup  any
	photos  [][]byte
}

func (b bot) prepareListing(ctx context.Context, item listing, nonce string) preparedListing {
	card := preparedListing{
		caption: listingCaption(item),
		markup:  map[string]any{"inline_keyboard": [][]button{{{"📋 Подробнее", nonce + "detail:" + number(item.ID)}}}},
	}
	const maxListingPhotos = 5
	card.photos = make([][]byte, 0, min(maxListingPhotos, len(item.Photos)))
	for _, photo := range item.Photos {
		if ctx.Err() != nil {
			break
		}
		data, err := b.jpeg(ctx, photo.Path)
		if err != nil {
			logFor(ctx).Warn("photo.read_failed", "reason", fileFailure(err))
			continue
		}
		card.photos = append(card.photos, data)
		if len(card.photos) == maxListingPhotos {
			break
		}
	}
	return card
}

func (b bot) sendListing(ctx context.Context, id int64, card preparedListing) {
	if ctx.Err() != nil {
		return
	}
	if len(card.photos) == 1 {
		if err := b.client.sendPhotos(ctx, id, card.photos, card.caption, card.markup); err == nil {
			return
		} else {
			logFor(ctx).Warn("photo.send_failed", "error", err)
		}
	} else if len(card.photos) > 1 {
		// Telegram albums do not support inline keyboards.
		if err := b.client.sendPhotos(ctx, id, card.photos, "", nil); err != nil {
			logFor(ctx).Warn("photo.album_failed", "error", err)
		}
	}
	b.send(ctx, b.client, id, card.caption, card.markup)
}

// Prepare the entire gallery before sending anything, preserving the backend order.
// Limit concurrent decoders so large galleries do not launch a process per photo.
func (b bot) preparePhotos(ctx context.Context, paths []photo) ([][]byte, bool) {
	photos := make([][]byte, len(paths))
	var workers sync.WaitGroup
	const concurrency = 4
	for worker := 0; worker < min(concurrency, len(paths)); worker++ {
		workers.Go(func() {
			for i := worker; i < len(paths) && ctx.Err() == nil; i += concurrency {
				data, err := b.jpeg(ctx, paths[i].Path)
				if err != nil {
					logFor(ctx).Warn("photo.read_failed", "reason", fileFailure(err))
					continue
				}
				photos[i] = data
			}
		})
	}
	workers.Wait()
	ready := photos[:0]
	failed := false
	for _, data := range photos {
		if data == nil {
			failed = true
			continue
		}
		ready = append(ready, data)
	}
	return ready, failed
}

func (b bot) photos(ctx context.Context, id int64, photos [][]byte, failed bool) {
	const albumSize = 10
	for offset := 0; offset < len(photos) && ctx.Err() == nil; offset += albumSize {
		album := photos[offset:min(offset+albumSize, len(photos))]
		if err := b.client.sendPhotos(ctx, id, album, "", nil); err != nil {
			logFor(ctx).Warn("photo.album_failed", "error", err)
			failed = true
		}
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
