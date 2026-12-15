package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"mime/multipart"
	"net/http"
	"strconv"
	"strings"
	"time"
)

type user struct {
	ID        int64  `json:"id"`
	Username  string `json:"username"`
	FirstName string `json:"first_name"`
	LastName  string `json:"last_name"`
}

type chat struct {
	ID   int64  `json:"id"`
	Type string `json:"type"`
}

type contact struct {
	UserID int64  `json:"user_id"`
	Number string `json:"phone_number"`
}

type message struct {
	ID      int      `json:"message_id"`
	From    user     `json:"from"`
	Chat    chat     `json:"chat"`
	Text    string   `json:"text"`
	Contact *contact `json:"contact"`
}

type callback struct {
	ID      string   `json:"id"`
	From    user     `json:"from"`
	Message *message `json:"message"`
	Data    string   `json:"data"`
}

type update struct {
	ID       int64     `json:"update_id"`
	Message  *message  `json:"message"`
	Callback *callback `json:"callback_query"`
}

func (u update) privateUser() int64 {
	if u.Message != nil && u.Message.Chat.Type == "private" && u.Message.Chat.ID == u.Message.From.ID {
		return u.Message.From.ID
	}
	if c := u.Callback; c != nil && c.Message != nil && c.Message.Chat.Type == "private" && c.Message.Chat.ID == c.From.ID {
		return c.From.ID
	}
	return 0
}

type button struct {
	Text string `json:"text"`
	Data string `json:"callback_data"`
}

type telegram struct {
	token string
	http  *http.Client
}

type telegramError struct {
	method     string
	code       int
	retryAfter int
}

func (e telegramError) Error() string {
	return fmt.Sprintf("Telegram %s: HTTP/API %d", e.method, e.code)
}

func (t telegram) call(ctx context.Context, method string, body any, out any) error {
	data, err := json.Marshal(body)
	if err != nil {
		return err
	}
	return t.request(ctx, method, "application/json", data, out)
}

func (t telegram) request(ctx context.Context, method, contentType string, data []byte, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.telegram.org/bot"+t.token+"/"+method, bytes.NewReader(data))
	if err != nil {
		return fmt.Errorf("Telegram %s: не удалось создать запрос", method)
	}
	req.Header.Set("Content-Type", contentType)
	res, err := t.http.Do(req)
	if err != nil {
		return fmt.Errorf("Telegram %s: ошибка подключения", method)
	}
	defer res.Body.Close()
	var reply struct {
		OK         bool            `json:"ok"`
		Code       int             `json:"error_code"`
		Result     json.RawMessage `json:"result"`
		Parameters struct {
			RetryAfter int `json:"retry_after"`
		} `json:"parameters"`
	}
	if err := json.NewDecoder(res.Body).Decode(&reply); err != nil {
		return telegramError{method: method, code: res.StatusCode}
	}
	if !reply.OK || res.StatusCode != 200 {
		code := reply.Code
		if code == 0 {
			code = res.StatusCode
		}
		return telegramError{method, code, reply.Parameters.RetryAfter}
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(reply.Result, out)
}

func (t telegram) send(ctx context.Context, id int64, text string, markup any) (message, error) {
	args := map[string]any{"chat_id": id, "text": text, "link_preview_options": map[string]bool{"is_disabled": true}}
	if markup != nil {
		args["reply_markup"] = markup
	}
	var sent message
	err := t.call(ctx, "sendMessage", args, &sent)
	return sent, err
}

func (t telegram) edit(ctx context.Context, id int64, messageID int, text string, markup any) (message, error) {
	args := map[string]any{"chat_id": id, "message_id": messageID, "text": text, "link_preview_options": map[string]bool{"is_disabled": true}}
	if markup != nil {
		args["reply_markup"] = markup
	}
	var edited message
	err := t.call(ctx, "editMessageText", args, &edited)
	return edited, err
}

func (t telegram) delete(ctx context.Context, id int64, messageID int) error {
	return t.call(ctx, "deleteMessage", map[string]any{"chat_id": id, "message_id": messageID}, nil)
}

func (t telegram) sendHTML(ctx context.Context, id int64, text string) error {
	return t.call(ctx, "sendMessage", map[string]any{
		"chat_id": id, "text": text, "parse_mode": "HTML",
		"link_preview_options": map[string]bool{"is_disabled": true},
	}, nil)
}

func (t telegram) sendPhotos(ctx context.Context, id int64, photos [][]byte, caption string, markup any) error {
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	if err := w.WriteField("chat_id", strconv.FormatInt(id, 10)); err != nil {
		return err
	}
	var media []map[string]string
	method := "sendPhoto"
	if len(photos) == 1 && caption != "" {
		if err := w.WriteField("caption", caption); err != nil {
			return err
		}
	}
	if len(photos) == 1 && markup != nil {
		encoded, err := json.Marshal(markup)
		if err != nil {
			return err
		}
		if err := w.WriteField("reply_markup", string(encoded)); err != nil {
			return err
		}
	}
	for i, data := range photos {
		name := "photo" + strconv.Itoa(i)
		if len(photos) == 1 {
			name = "photo"
		}
		part, err := w.CreateFormFile(name, name+".jpg")
		if err != nil {
			return err
		}
		if _, err := part.Write(data); err != nil {
			return err
		}
		mediaItem := map[string]string{"type": "photo", "media": "attach://" + name}
		if i == 0 && caption != "" && len(photos) > 1 {
			mediaItem["caption"] = caption
		}
		media = append(media, mediaItem)
	}
	if len(photos) > 1 {
		method = "sendMediaGroup"
		encoded, err := json.Marshal(media)
		if err != nil {
			return err
		}
		if err := w.WriteField("media", string(encoded)); err != nil {
			return err
		}
	}
	if err := w.Close(); err != nil {
		return err
	}
	err := t.request(ctx, method, w.FormDataContentType(), body.Bytes(), nil)
	var apiErr telegramError
	if errors.As(err, &apiErr) && apiErr.code == 429 && apiErr.retryAfter > 0 &&
		wait(ctx, time.Duration(apiErr.retryAfter)*time.Second) {
		return t.request(ctx, method, w.FormDataContentType(), body.Bytes(), nil)
	}
	return err
}

func (t telegram) poll(ctx context.Context, name string, allowed []string, dispatch func(update)) {
	var offset int64
	for ctx.Err() == nil {
		var updates []update
		err := t.call(ctx, "getUpdates", map[string]any{"timeout": 25, "offset": offset, "allowed_updates": allowed}, &updates)
		if err != nil {
			if ctx.Err() == nil {
				slog.Warn("Telegram polling", "bot", name, "error", err)
			}
			wait(ctx, 3*time.Second)
			continue
		}
		for _, u := range updates {
			dispatch(u)
			offset = u.ID + 1
		}
	}
}

func wait(ctx context.Context, duration time.Duration) bool {
	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func startCommand(text string) (string, bool) {
	command, args, _ := strings.Cut(strings.TrimSpace(text), " ")
	command, _, _ = strings.Cut(command, "@")
	return strings.TrimSpace(args), command == "/start"
}
