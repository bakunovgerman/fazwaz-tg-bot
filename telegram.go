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
	token  string
	http   *http.Client
	role   string
	silent bool
}

type telegramError struct {
	method      string
	code        int
	retryAfter  int
	description string
}

func (e telegramError) Error() string {
	return fmt.Sprintf("Telegram %s: HTTP/API %d (%s)", e.method, e.code, e.description)
}

// Telegram descriptions may contain reflected input. Keep only known diagnostic phrases.
func telegramDescription(description string) string {
	lower := strings.ToLower(description)
	for _, phrase := range []string{
		"can't parse entities", "message is not modified", "message to edit not found",
		"message to delete not found", "message can't be deleted", "chat not found",
		"bot was blocked by the user", "user is deactivated", "bot can't initiate conversation",
		"wrong file identifier", "wrong type of the web page content", "message is too long",
		"can't find end tag", "unsupported start tag", "button_url_invalid", "button_data_invalid",
		"reply markup is too long", "message text is empty", "inline keyboard expected",
		"wrong remote file identifier", "failed to get http url content", "photo_invalid_dimensions",
		"too many requests", "terminated by other getupdates request",
		"can't use getupdates method while webhook is active", "unauthorized",
		"not enough rights", "query is too old",
		"bad request", "forbidden", "conflict",
	} {
		if strings.Contains(lower, phrase) {
			return phrase
		}
	}
	return "unrecognized response"
}

func (t telegram) logger(ctx context.Context) *slog.Logger {
	logger := logFor(ctx)
	if ctx.Value(updateLogKey{}) == nil {
		logger = logger.With("bot", t.role)
	}
	return logger.With("component", "telegram", "telegram_bot", t.role)
}

func (t telegram) call(ctx context.Context, method string, body any, out any) error {
	data, err := json.Marshal(body)
	if err != nil {
		return err
	}
	return t.request(ctx, method, "application/json", data, out)
}

func (t telegram) request(ctx context.Context, method, contentType string, data []byte, out any) (err error) {
	start := time.Now()
	if method != "getUpdates" {
		t.logger(ctx).Debug("telegram.request.started", "method", method)
	}
	defer func() {
		if method == "getUpdates" || ctx.Err() != nil {
			return
		}
		logger := t.logger(ctx)
		if err != nil {
			logger.Warn("telegram.request.failed", "method", method, "duration_ms", elapsedMS(start), "error", err)
		} else {
			logger.Info("telegram.request.ok", "method", method, "duration_ms", elapsedMS(start))
		}
	}()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.telegram.org/bot"+t.token+"/"+method, bytes.NewReader(data))
	if err != nil {
		return fmt.Errorf("Telegram %s: не удалось создать запрос", method)
	}
	req.Header.Set("Content-Type", contentType)
	res, err := t.http.Do(req)
	if err != nil {
		return fmt.Errorf("Telegram %s: %s", method, networkFailure(err))
	}
	defer res.Body.Close()
	var reply struct {
		OK          bool            `json:"ok"`
		Code        int             `json:"error_code"`
		Description string          `json:"description"`
		Result      json.RawMessage `json:"result"`
		Parameters  struct {
			RetryAfter int `json:"retry_after"`
		} `json:"parameters"`
	}
	if err := json.NewDecoder(res.Body).Decode(&reply); err != nil {
		return telegramError{method: method, code: res.StatusCode, description: "invalid JSON response"}
	}
	if !reply.OK || res.StatusCode != 200 {
		code := reply.Code
		if code == 0 {
			code = res.StatusCode
		}
		return telegramError{method: method, code: code, retryAfter: reply.Parameters.RetryAfter, description: telegramDescription(reply.Description)}
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(reply.Result, out); err != nil {
		return fmt.Errorf("Telegram %s: invalid result", method)
	}
	return nil
}

func (t telegram) send(ctx context.Context, id int64, text string, markup any, parseMode ...string) (message, error) {
	args := map[string]any{"chat_id": id, "text": text, "link_preview_options": map[string]bool{"is_disabled": true}}
	if t.silent {
		args["disable_notification"] = true
	}
	if len(parseMode) > 0 {
		args["parse_mode"] = parseMode[0]
	}
	if markup != nil {
		args["reply_markup"] = markup
	}
	var sent message
	err := t.call(ctx, "sendMessage", args, &sent)
	var apiErr telegramError
	if t.silent && errors.As(err, &apiErr) && apiErr.code == 429 && apiErr.retryAfter > 0 &&
		wait(ctx, time.Duration(apiErr.retryAfter)*time.Second) {
		err = t.call(ctx, "sendMessage", args, &sent)
	}
	return sent, err
}

func (t telegram) edit(ctx context.Context, id int64, messageID int, text string, markup any, parseMode ...string) (message, error) {
	args := map[string]any{"chat_id": id, "message_id": messageID, "text": text, "link_preview_options": map[string]bool{"is_disabled": true}}
	if len(parseMode) > 0 {
		args["parse_mode"] = parseMode[0]
	}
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
	_, err := t.send(ctx, id, text, nil, "HTML")
	return err
}

func (t telegram) sendPhotos(ctx context.Context, id int64, photos [][]byte, caption string, markup any, tracked ...*[]int) error {
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	if err := w.WriteField("chat_id", strconv.FormatInt(id, 10)); err != nil {
		return err
	}
	if t.silent {
		if err := w.WriteField("disable_notification", "true"); err != nil {
			return err
		}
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
	var single message
	var group []message
	var out any
	if len(tracked) > 0 {
		out = &single
		if len(photos) > 1 {
			out = &group
		}
	}
	err := t.request(ctx, method, w.FormDataContentType(), body.Bytes(), out)
	var apiErr telegramError
	if errors.As(err, &apiErr) && apiErr.code == 429 && apiErr.retryAfter > 0 &&
		wait(ctx, time.Duration(apiErr.retryAfter)*time.Second) {
		err = t.request(ctx, method, w.FormDataContentType(), body.Bytes(), out)
	}
	if err == nil && len(tracked) > 0 {
		if single.ID > 0 {
			*tracked[0] = append(*tracked[0], single.ID)
		}
		for _, sent := range group {
			if sent.ID > 0 {
				*tracked[0] = append(*tracked[0], sent.ID)
			}
		}
	}
	return err
}

func (t telegram) poll(ctx context.Context, name string, allowed []string, dispatch func(context.Context, update)) {
	t.pollWithCommit(ctx, name, allowed, func(ctx context.Context, u update) error {
		dispatch(ctx, u)
		return nil
	})
}

func (t telegram) pollWithCommit(ctx context.Context, name string, allowed []string, dispatch func(context.Context, update) error) {
	var offset int64
	connected := false
	backoff := 3 * time.Second
	logger := t.logger(ctx)
	for ctx.Err() == nil {
		var updates []update
		err := t.call(ctx, "getUpdates", map[string]any{"timeout": 25, "offset": offset, "allowed_updates": allowed}, &updates)
		if err != nil {
			delay := backoff
			var apiErr telegramError
			if errors.As(err, &apiErr) && apiErr.retryAfter > 0 {
				delay = max(delay, time.Duration(apiErr.retryAfter)*time.Second)
			}
			if ctx.Err() == nil {
				logger.Warn("telegram.poll.failed", "error", err, "retry_seconds", int64(delay/time.Second))
			}
			connected = false
			wait(ctx, delay)
			backoff = min(backoff*2, 60*time.Second)
			continue
		}
		backoff = 3 * time.Second
		if !connected {
			logger.Info("telegram.poll.connected")
			connected = true
		}
		for _, u := range updates {
			updateCtx := withUpdateLog(ctx, name, u)
			logFor(updateCtx).Info("update.received")
			if err := dispatch(updateCtx, u); err != nil {
				logFor(updateCtx).Error("update.commit_failed", "error", err)
				wait(ctx, time.Second)
				break
			}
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

func menuCommand(text string) bool {
	command, _, _ := strings.Cut(strings.TrimSpace(text), "@")
	return command == "/menu"
}
