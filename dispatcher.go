package main

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"
)

type queuedUpdate struct {
	ctx      context.Context
	update   update
	queuedAt time.Time
	commit   chan error
}

type updateDispatcher struct {
	app     bot
	ctx     context.Context
	workers *sync.WaitGroup
	mu      sync.Mutex
	queues  map[int64]chan queuedUpdate
}

func (d *updateDispatcher) accept(ctx context.Context, u update) error {
	id := u.privateUser()
	if id <= 0 {
		logFor(ctx).Info("update.skipped", "reason", "not_private_user")
		return nil
	}
	item := queuedUpdate{ctx: ctx, update: u, queuedAt: time.Now()}
	// A request button can write to the durable queue.
	if c := u.Callback; c != nil && strings.HasSuffix(c.Data, ":contact") {
		item.commit = make(chan error, 1)
	}

	d.mu.Lock()
	queue := d.queues[id]
	if queue == nil {
		queue = make(chan queuedUpdate, 32)
		d.queues[id] = queue
		d.workers.Go(func() { d.runUser(id, queue) })
	}
	select {
	case queue <- item:
		d.mu.Unlock()
	default:
		d.mu.Unlock()
		logFor(ctx).Warn("update.queue_full", "reason", "chat_busy")
		if item.commit != nil {
			return errors.New("chat queue is full")
		}
		return nil
	}
	if item.commit == nil {
		return nil
	}
	select {
	case err := <-item.commit:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (d *updateDispatcher) runUser(id int64, queue chan queuedUpdate) {
	var s session
	const idleTimeout = 30 * time.Minute
	idle := time.NewTimer(idleTimeout)
	defer idle.Stop()
	for {
		select {
		case <-d.ctx.Done():
			return
		case <-idle.C:
			d.mu.Lock()
			if len(queue) == 0 {
				delete(d.queues, id)
				d.mu.Unlock()
				return
			}
			d.mu.Unlock()
			idle.Reset(idleTimeout)
		case item := <-queue:
			idle.Stop()
			stage := s.stage
			start := time.Now()
			ctx, cancel := context.WithTimeout(item.ctx, 60*time.Second)
			logFor(ctx).Info("update.processing", "stage", stage, "queue_ms", elapsedMS(item.queuedAt))
			err := d.app.handle(ctx, id, &s, item.update)
			if item.commit != nil {
				item.commit <- err
			}
			cancel()
			logFor(ctx).Info("update.processed", "stage_before", stage, "stage_after", s.stage, "duration_ms", elapsedMS(start))
			idle.Reset(idleTimeout)
		}
	}
}
