package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

type submissions struct {
	db *sql.DB
}

func openSubmissions(path string) (*submissions, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	file, err := os.OpenFile(abs, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := file.Close(); err != nil {
		return nil, err
	}
	uri := url.URL{Scheme: "file", Path: abs, RawQuery: "_pragma=journal_mode%28WAL%29&_pragma=synchronous%28FULL%29&_pragma=busy_timeout%282000%29"}
	db, err := sql.Open("sqlite", uri.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS submissions (
        key TEXT PRIMARY KEY NOT NULL,
        telegram_id INTEGER NOT NULL,
        payload TEXT,
        state TEXT NOT NULL DEFAULT 'draft' CHECK (state IN ('draft','pending','done')),
        attempts INTEGER NOT NULL DEFAULT 0,
        next_attempt_ns INTEGER NOT NULL DEFAULT 0,
        updated_at_ns INTEGER NOT NULL,
        notice TEXT NOT NULL DEFAULT ''
    );
    CREATE INDEX IF NOT EXISTS pending_submissions ON submissions (next_attempt_ns) WHERE state = 'pending';
    CREATE UNIQUE INDEX IF NOT EXISTS draft_by_user ON submissions (telegram_id) WHERE state = 'draft';`); err != nil {
		db.Close()
		return nil, err
	}
	return &submissions{db}, nil
}

// Persist the request before acknowledging the Telegram update that completed it.
func (s *submissions) enqueue(ctx context.Context, req rentalRequest) error {
	payload, err := json.Marshal(req)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO submissions (key, telegram_id, payload, state, updated_at_ns)
		VALUES (?, ?, ?, 'pending', ?) ON CONFLICT(key) DO NOTHING`,
		req.Key, req.TelegramID, string(payload), time.Now().UnixNano())
	return err
}

type pendingSubmission struct {
	request  rentalRequest
	attempts int
}

func (s *submissions) due(ctx context.Context, now time.Time) ([]pendingSubmission, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT payload, attempts FROM submissions
        WHERE state = 'pending' AND next_attempt_ns <= ? ORDER BY next_attempt_ns, updated_at_ns LIMIT 4`, now.UnixNano())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var due []pendingSubmission
	for rows.Next() {
		var item pendingSubmission
		var payload string
		if err := rows.Scan(&payload, &item.attempts); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(payload), &item.request); err != nil {
			return nil, err
		}
		due = append(due, item)
	}
	return due, rows.Err()
}

func retryDelay(attempts int) time.Duration {
	return min(time.Duration(1<<min(attempts, 6))*time.Second, time.Minute)
}

func (b bot) processSubmissions(ctx context.Context) {
	for ctx.Err() == nil {
		now := time.Now()
		if _, err := b.submissions.db.ExecContext(ctx, `DELETE FROM submissions
            WHERE (state = 'draft' AND updated_at_ns < ?) OR (state = 'done' AND updated_at_ns < ?)`,
			now.Add(-24*time.Hour).UnixNano(), now.Add(-7*24*time.Hour).UnixNano()); err != nil && ctx.Err() == nil {
			logFor(ctx).Warn("rental_request.cleanup_failed", "error", err)
		}
		due, err := b.submissions.due(ctx, now)
		if err != nil && ctx.Err() == nil {
			logFor(ctx).Error("rental_request.queue_read_failed", "error", err)
		}
		var batch sync.WaitGroup
		for _, item := range due {
			batch.Go(func() { b.deliverSubmission(ctx, item) })
		}
		batch.Wait()
		wait(ctx, 500*time.Millisecond)
	}
}

func (b bot) deliverSubmission(ctx context.Context, item pendingSubmission) {
	req := item.request
	var receipt requestReceipt
	body := struct {
		rentalRequest
		Recipients []int64 `json:"manager_ids"`
	}{req, b.managers}
	attempt, cancel := context.WithTimeout(ctx, 5*time.Second)
	err := b.api.call(attempt, "/api/v1/requests", body, &receipt)
	cancel()
	if err == nil && receipt.ID <= 0 {
		err = errors.New("backend: invalid request receipt ID")
	}
	if ctx.Err() != nil {
		return
	}
	now := time.Now()
	saved := err == nil
	var notice string
	var status backendError
	errors.As(err, &status)
	if status.code == "unknown_client" {
		// /menu can open a fresh session before the client has registered.
		if err := b.api.start(ctx, user{ID: req.TelegramID, Username: req.Username,
			FirstName: req.FirstName, LastName: req.LastName}, "", 0); err != nil {
			logFor(ctx).Warn("client.register_failed", "error", err)
		}
	}
	terminal := status.code == "past_check_in" || status.code == "submission_conflict" ||
		status.code == "invalid_body" || status.code == "listing_not_found"
	if err != nil && !terminal {
		logFor(ctx).Warn("rental_request.save_retry", "attempt", item.attempts+1, "error", err)
		_, err = b.submissions.db.ExecContext(ctx, `UPDATE submissions SET attempts = attempts + 1, next_attempt_ns = ?
            WHERE key = ? AND state = 'pending'`, now.Add(retryDelay(item.attempts)).UnixNano(), req.Key)
		if err != nil {
			logFor(ctx).Error("rental_request.queue_write_failed", "error", err)
		}
		return
	}
	if err != nil {
		logFor(ctx).Warn("rental_request.rejected", "error", err, "code", status.code)
		notice = "Заявка не принята. Откройте /menu и заполните новую форму."
		switch status.code {
		case "past_check_in":
			notice = "Дата заезда уже прошла по времени Пхукета. Откройте /menu и укажите новые даты."
		case "submission_conflict":
			notice = "Этот ключ уже использован для заявки с другими данными. Откройте /menu и заполните новую форму."
		}
	}
	if _, err := b.submissions.db.ExecContext(ctx, `UPDATE submissions
        SET state = 'done', notice = ?, payload = NULL, updated_at_ns = ? WHERE key = ? AND state = 'pending'`,
		notice, now.UnixNano(), req.Key); err != nil {
		logFor(ctx).Error("rental_request.queue_write_failed", "error", err)
		return
	}
	sendCtx, stop := context.WithTimeout(ctx, 4*time.Second)
	defer stop()
	if saved {
		const confirmation = "<b>✅ Заявка успешно создана</b>\n\nМенеджер скоро свяжется с вами."
		if err := b.client.sendHTML(sendCtx, req.TelegramID, confirmation); err != nil {
			logFor(ctx).Warn("rental_request.confirmation_failed", "error", err)
		}
		return
	}
	b.send(sendCtx, b.client, req.TelegramID, notice+"\n\nГлавное меню — /menu.", nil)
}
