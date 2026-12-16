package main

import (
	"bytes"
	"context"
	"fmt"
	"html"
	"image"
	"image/jpeg"
	_ "image/png"
	"io"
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
		return "📋 <b>Загружаем объявление" + strings.Repeat(".", dots) + "</b>\n\nПодготавливаем фотографии и описание."
	})
	var item listing
	if err := b.api.call(ctx, detailPath(s.unit), nil, &item); err != nil {
		stopProgress()
		logFor(ctx).Warn("listing.load_failed", "unit_id", s.unit, "error", err)
		rows := detailPageRows(s)
		rows = append(rows, []button{{"🔄 Повторить", "detail"}})
		b.serverError(ctx, id, s, rows...)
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
	photoCtx, cancelPhotos := context.WithTimeout(ctx, 25*time.Second)
	defer cancelPhotos()
	release, available := reserveGallery(photoCtx, len(item.Photos) > 0)
	defer release()
	var photos [][]byte
	photosFailed := !available
	if available {
		photos, photosFailed = b.preparePhotos(photoCtx, item.Photos)
	}
	stopProgress()
	if ctx.Err() != nil {
		return
	}
	b.clearListingProgress(ctx, id, s)
	title := html.EscapeString(truncateUTF16(item.Title, 3900))
	header := fmt.Sprintf("📋 <b>Подробная информация</b>\n\n🏡 %s\n💰 %d ₽ в месяц", title, item.Price)
	if err := b.client.sendHTML(ctx, id, header); err != nil {
		logFor(ctx).Warn("listing.header_failed", "error", err)
	}
	uploadCtx, cancelUpload := context.WithTimeout(ctx, 15*time.Second)
	defer cancelUpload()
	if !b.photos(uploadCtx, id, photos) || photosFailed {
		b.send(ctx, b.client, id, "Часть фотографий сейчас недоступна.", nil)
	}
	release()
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
	unitID         int64
	caption        string
	markup         any
	photos         [][]byte
	expectedPhotos int
}

const maxListingPhotos = 5

func (b bot) prepareListing(ctx context.Context, item listing, nonce string) preparedListing {
	card := preparedListing{
		unitID:         item.ID,
		caption:        listingCaption(item),
		markup:         map[string]any{"inline_keyboard": [][]button{{{"📋 Подробнее", nonce + "detail:" + number(item.ID)}}}},
		expectedPhotos: min(maxListingPhotos, len(item.Photos)),
	}
	card.photos = make([][]byte, 0, card.expectedPhotos)
	for index, photo := range item.Photos {
		if ctx.Err() != nil {
			break
		}
		data, err := b.jpeg(ctx, photo.Path)
		if err != nil {
			logFor(ctx).Warn("photo.read_failed", "unit_id", item.ID, "photo_index", index+1, "reason", fileFailure(err))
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
	b.sendListingWithPhotos(ctx, ctx, id, card)
}

func (b bot) sendListingWithPhotos(ctx, photoCtx context.Context, id int64, card preparedListing) bool {
	if ctx.Err() != nil {
		return false
	}
	logger := logFor(ctx).With("unit_id", card.unitID, "prepared_photos", len(card.photos), "expected_photos", card.expectedPhotos)
	photoSent := true
	if len(card.photos) == 1 {
		if err := b.client.sendPhotos(photoCtx, id, card.photos, card.caption, card.markup); err == nil {
			logger.Info("listing.photos_sent")
			return len(card.photos) == card.expectedPhotos
		} else {
			logger.Warn("photo.send_failed", "error", err)
			photoSent = false
		}
	} else if len(card.photos) > 1 {
		// Telegram albums do not support inline keyboards.
		if err := b.client.sendPhotos(photoCtx, id, card.photos, "", nil); err != nil {
			logger.Warn("photo.album_failed", "error", err)
			photoSent = false
		} else {
			logger.Info("listing.photos_sent")
		}
	}
	b.send(ctx, b.client, id, card.caption, card.markup)
	return photoSent && len(card.photos) == card.expectedPhotos
}

const maxGalleryPhotos = 10

var gallerySlots = make(chan struct{}, 4)
var decoderSlots = make(chan struct{}, 3)

func reserveGallery(ctx context.Context, hasPhotos bool) (release func(), available bool) {
	if !hasPhotos {
		return func() {}, true
	}
	select {
	case gallerySlots <- struct{}{}:
		return sync.OnceFunc(func() { <-gallerySlots }), true
	case <-ctx.Done():
		logFor(ctx).Warn("photo.gallery_slot_timeout")
		return func() {}, false
	}
}

// Retain the first album in catalog order and preserve the text on photo errors.
func (b bot) preparePhotos(ctx context.Context, paths []photo) ([][]byte, bool) {
	paths = paths[:min(maxGalleryPhotos, len(paths))]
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

func (b bot) photos(ctx context.Context, id int64, photos [][]byte) bool {
	if len(photos) == 0 {
		return true
	}
	if err := b.client.sendPhotos(ctx, id, photos, "", nil); err != nil {
		logFor(ctx).Warn("photo.album_failed", "error", err)
		return false
	}
	return true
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
	select {
	case decoderSlots <- struct{}{}:
		defer func() { <-decoderSlots }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	var img image.Image
	switch strings.ToLower(filepath.Ext(path)) {
	case ".webp":
		cmd := exec.CommandContext(ctx, b.decoder, path, "-resize", "960", "0", "-quiet", "-o", "-")
		pngData := boundedPhotoBuffer{remaining: 16 << 20}
		cmd.Stdout = &pngData
		if err := cmd.Run(); err != nil {
			return nil, err
		}
		img, err = decodePhoto(bytes.NewReader(pngData.Bytes()))
	case ".jpg", ".jpeg", ".png":
		file, openErr := os.Open(path)
		if openErr != nil {
			return nil, openErr
		}
		defer file.Close()
		img, err = decodePhoto(file)
	default:
		return nil, fmt.Errorf("неподдерживаемый формат фотографии")
	}
	if err != nil {
		return nil, err
	}
	return encodeTelegramPhoto(img)
}

func encodeTelegramPhoto(img image.Image) ([]byte, error) {
	const maxSide = 1280
	for {
		bounds := img.Bounds()
		width, height := bounds.Dx(), bounds.Dy()
		if longest := max(width, height); longest > maxSide {
			width = max(1, width*maxSide/longest)
			height = max(1, height*maxSide/longest)
			img = resizePhoto(img, width, height)
		}
		for _, quality := range []int{82, 70, 55} {
			out := boundedPhotoBuffer{remaining: 512 << 10}
			if err := jpeg.Encode(&out, img, &jpeg.Options{Quality: quality}); err == nil {
				return out.Bytes(), nil
			}
		}
		if width == 1 && height == 1 {
			return nil, fmt.Errorf("не удалось подготовить фотографию")
		}
		img = resizePhoto(img, max(1, width*3/4), max(1, height*3/4))
	}
}

func resizePhoto(src image.Image, width, height int) image.Image {
	dst := image.NewRGBA(image.Rect(0, 0, width, height))
	bounds := src.Bounds()
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			// Sample the center of each destination pixel.
			sx := bounds.Min.X + (2*x+1)*bounds.Dx()/(2*width)
			sy := bounds.Min.Y + (2*y+1)*bounds.Dy()/(2*height)
			dst.Set(x, y, src.At(sx, sy))
		}
	}
	return dst
}

func decodePhoto(file io.ReadSeeker) (image.Image, error) {
	cfg, _, err := image.DecodeConfig(file)
	if err != nil {
		return nil, err
	}
	const maxPixels = 8_000_000
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > maxPixels/cfg.Height {
		return nil, fmt.Errorf("фотография слишком большая")
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	img, _, err := image.Decode(file)
	return img, err
}

type boundedPhotoBuffer struct {
	buffer    bytes.Buffer
	remaining int
}

func (b *boundedPhotoBuffer) Bytes() []byte { return b.buffer.Bytes() }

func (b *boundedPhotoBuffer) Write(p []byte) (int, error) {
	if len(p) > b.remaining {
		return 0, fmt.Errorf("фотография превышает лимит размера")
	}
	b.remaining -= len(p)
	return b.buffer.Write(p)
}
