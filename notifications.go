package main

import (
	"context"
	"errors"
	"time"
)

const notificationsPath = "/api/v1/notifications/"

type notification struct {
	ID          int64          `json:"id"`
	RecipientID int64          `json:"recipient_id"`
	Attempts    int            `json:"attempts"`
	Request     rentalRequest  `json:"request"`
	Receipt     requestReceipt `json:"receipt"`
}

type notificationResult struct {
	Attempts     int    `json:"attempts"`
	Status       string `json:"status"`
	DelaySeconds int64  `json:"delay_seconds"`
	Error        string `json:"error"`
}

func (b bot) processNotifications(ctx context.Context) {
	// One delivery loop owns the queue, using the same single instance as polling.
	for ctx.Err() == nil {
		if !b.deliverNotification(ctx) {
			wait(ctx, time.Second)
		}
	}
}

func (b bot) deliverNotification(ctx context.Context) bool {
	var job *notification
	fetchCtx, stopFetch := context.WithTimeout(ctx, 5*time.Second)
	err := b.api.call(fetchCtx, notificationsPath+"next", nil, &job)
	stopFetch()
	if err != nil || job == nil {
		return false
	}
	sendCtx, stopSend := context.WithTimeout(ctx, 8*time.Second)
	sent, err := b.manager.send(sendCtx, job.RecipientID, managerMessage(job.Request, job.Receipt), nil, "HTML")
	stopSend()
	if err == nil && sent.ID <= 0 {
		err = errors.New("Telegram: invalid manager message ID")
	}
	if ctx.Err() != nil {
		return false
	}
	outcome := notificationResult{Attempts: job.Attempts, Status: "delivered"}
	if err != nil {
		outcome.Status, outcome.Error = "pending", "transport_or_invalid_response"
		outcome.DelaySeconds = int64(retryDelay(job.Attempts) / time.Second)
		var response telegramError
		if errors.As(err, &response) {
			outcome.Error = "telegram_" + number(int64(response.code))
			switch {
			case response.code == 429:
				outcome.DelaySeconds = max(outcome.DelaySeconds, int64(response.retryAfter))
			case response.code == 408 || response.code >= 500 || response.code < 400:
				// Timeouts, invalid successful responses, and server errors are retried.
			default:
				outcome.Status, outcome.DelaySeconds = "failed", 0
			}
		}
		logFor(ctx).Warn("rental_request.notify_failed", "request_id", job.Receipt.ID, "job_id", job.ID,
			"attempt", job.Attempts+1, "status", outcome.Status, "retry_seconds", outcome.DelaySeconds, "error", err)
	}
	// Keep the outcome until the API accepts it, including the rate-limit deadline.
	for ctx.Err() == nil {
		recordCtx, stopRecord := context.WithTimeout(ctx, 5*time.Second)
		err := b.api.call(recordCtx, notificationsPath+number(job.ID), outcome, nil)
		stopRecord()
		if err == nil {
			return true
		}
		wait(ctx, time.Second)
	}
	return false
}
