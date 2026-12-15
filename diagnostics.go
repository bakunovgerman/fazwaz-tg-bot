package main

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"strings"
	"time"
)

type updateLogKey struct{}

func withUpdateLog(ctx context.Context, bot string, u update) context.Context {
	return context.WithValue(ctx, updateLogKey{}, []any{"bot", bot, "update_id", u.ID, "update_type", updateKind(u)})
}

func updateKind(u update) string {
	if u.Callback != nil {
		return "callback"
	}
	if u.Message != nil {
		if _, ok := startCommand(u.Message.Text); ok {
			return "start"
		}
		if strings.TrimSpace(u.Message.Text) == "/menu" {
			return "menu"
		}
		return "message"
	}
	return "other"
}

func logFor(ctx context.Context) *slog.Logger {
	if attrs, ok := ctx.Value(updateLogKey{}).([]any); ok {
		return slog.Default().With(attrs...)
	}
	return slog.Default()
}

func configureLogging() {
	level := slog.LevelInfo
	if value := os.Getenv("LOG_LEVEL"); value != "" {
		if err := level.UnmarshalText([]byte(value)); err != nil {
			level = slog.LevelInfo
		}
	}
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: level})))
}

// HTTP errors can contain the request URL, including the Telegram token.
func networkFailure(err error) string {
	if errors.Is(err, context.Canceled) {
		return "canceled"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return "timeout"
	}
	return "connection"
}

func elapsedMS(start time.Time) int64 { return time.Since(start).Milliseconds() }

func fileFailure(err error) string {
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "not_found"
	case errors.Is(err, fs.ErrPermission):
		return "permission"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	default:
		return "decode_or_path"
	}
}
