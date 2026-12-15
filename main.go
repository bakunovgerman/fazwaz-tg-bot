package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"
)

type config struct {
	ClientToken  string  `json:"client_bot_token"`
	ManagerToken string  `json:"manager_bot_token"`
	Managers     []int64 `json:"manager_ids"`
	BackendURL   string  `json:"backend_url"`
	ImagesRoot   string  `json:"images_root"`
	Welcome      string  `json:"welcome_message"`
}

var tokenPattern = regexp.MustCompile(`^[0-9]+:[A-Za-z0-9_-]+$`)

func readConfig(path string) (config, error) {
	var cfg config
	file, err := os.Open(path)
	if err != nil {
		return cfg, err
	}
	defer file.Close()
	decoder := json.NewDecoder(file)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&cfg); err != nil {
		return cfg, errors.New("ошибка чтения JSON в файле настроек")
	}
	clientID, _, _ := strings.Cut(cfg.ClientToken, ":")
	managerID, _, _ := strings.Cut(cfg.ManagerToken, ":")
	if !tokenPattern.MatchString(cfg.ClientToken) || !tokenPattern.MatchString(cfg.ManagerToken) || clientID == managerID {
		return cfg, errors.New("укажите токены двух разных ботов")
	}
	if len(cfg.Managers) == 0 {
		return cfg, errors.New("укажите manager_ids")
	}
	seen := map[int64]bool{}
	for _, id := range cfg.Managers {
		if id <= 0 || seen[id] {
			return cfg, errors.New("manager_ids должен содержать уникальные положительные ID")
		}
		seen[id] = true
	}
	base, err := url.Parse(cfg.BackendURL)
	if err != nil || base.Scheme != "http" || base.User != nil || base.RawQuery != "" || base.Fragment != "" ||
		(base.Path != "" && base.Path != "/") ||
		(base.Hostname() != "127.0.0.1" && base.Hostname() != "::1") {
		return cfg, errors.New("backend_url должен указывать на локальный HTTP API")
	}
	if !filepath.IsAbs(cfg.ImagesRoot) {
		return cfg, errors.New("укажите абсолютный путь images_root")
	}
	cfg.BackendURL = strings.TrimRight(cfg.BackendURL, "/")
	return cfg, nil
}

func run(ctx context.Context, cfg config) error {
	return runWithClients(ctx, cfg, &http.Client{Timeout: 55 * time.Second}, &http.Client{Timeout: 12 * time.Second})
}

func runWithClients(ctx context.Context, cfg config, tgClient, backendClient *http.Client) error {
	images, err := filepath.EvalSymlinks(cfg.ImagesRoot)
	if err != nil {
		return err
	}
	info, err := os.Stat(images)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return errors.New("images_root должен быть каталогом")
	}
	decoder, err := exec.LookPath("dwebp")
	if err != nil {
		return errors.New("установите dwebp для преобразования фотографий WebP")
	}
	app := bot{
		client:   telegram{token: cfg.ClientToken, http: tgClient, role: "client"},
		manager:  telegram{token: cfg.ManagerToken, http: tgClient, role: "manager"},
		api:      apiClient{cfg.BackendURL, backendClient},
		managers: cfg.Managers, images: images, decoder: decoder,
		welcome:      cfg.Welcome,
		errorPreview: os.Getenv("BOT_ERROR_PREVIEW") == "1",
	}
	slog.Info("bot.starting", "workers", 16)
	if err := app.client.call(ctx, "setMyCommands", map[string]any{"commands": []map[string]string{
		{"command": "start", "description": "Открыть главное меню"},
		{"command": "menu", "description": "Вернуться в главное меню"},
	}}, nil); err != nil {
		slog.Warn("Настройка меню команд", "error", err)
	}
	var workers sync.WaitGroup
	type queuedUpdate struct {
		ctx      context.Context
		update   update
		queuedAt time.Time
	}
	var queues [16]chan queuedUpdate
	for i := range queues {
		queue := make(chan queuedUpdate, 32)
		queues[i] = queue
		workers.Go(func() {
			sessions := map[int64]*session{}
			for {
				select {
				case <-ctx.Done():
					return
				case item := <-queue:
					u := item.update
					id := u.privateUser()
					if sessions[id] == nil {
						sessions[id] = &session{}
					}
					stage := sessions[id].stage
					start := time.Now()
					logFor(item.ctx).Info("update.processing", "stage", stage, "queue_ms", elapsedMS(item.queuedAt))
					app.handle(item.ctx, id, sessions[id], u)
					logFor(item.ctx).Info("update.processed", "stage_before", stage, "stage_after", sessions[id].stage, "duration_ms", elapsedMS(start))
				}
			}
		})
	}
	workers.Go(func() {
		app.manager.poll(ctx, "manager", []string{"message"}, func(updateCtx context.Context, u update) {
			start := time.Now()
			defer func() { logFor(updateCtx).Info("update.processed", "duration_ms", elapsedMS(start)) }()
			id := u.privateUser()
			if id == 0 || u.Message == nil {
				return
			}
			if _, start := startCommand(u.Message.Text); !start {
				return
			}
			for _, manager := range app.managers {
				if id == manager {
					app.send(updateCtx, app.manager, id, "Вы будете получать заявки на аренду с витрины ThaiNest.", nil)
					return
				}
			}
			app.send(updateCtx, app.manager, id, "Доступ ограничен.", nil)
		})
	})
	app.client.poll(ctx, "client", []string{"message", "callback_query"}, func(updateCtx context.Context, u update) {
		id := u.privateUser()
		if id <= 0 {
			logFor(updateCtx).Info("update.skipped", "reason", "not_private_user")
			return
		}
		select {
		case <-ctx.Done():
		case queues[id%int64(len(queues))] <- queuedUpdate{updateCtx, u, time.Now()}:
		}
	})
	workers.Wait()
	return nil
}

func main() {
	configureLogging()
	path := flag.String("config", "bot.json", "путь к локальному файлу настроек")
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	cfg, err := readConfig(*path)
	if err == nil {
		err = run(ctx, cfg)
	}
	if err != nil {
		slog.Error("Запуск бота", "error", err)
		os.Exit(1)
	}
}
