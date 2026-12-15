package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPhotoConversionAndPaths(t *testing.T) {
	root := t.TempDir()
	root, _ = filepath.EvalSymlinks(root)
	var pngData, jpegData bytes.Buffer
	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	if err := png.Encode(&pngData, img); err != nil {
		t.Fatal(err)
	}
	if err := jpeg.Encode(&jpegData, img, nil); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string][]byte{"a.png": pngData.Bytes(), "b.jpg": jpegData.Bytes(), "c.webp": pngData.Bytes(), "bad.png": []byte("bad"), "bad.jpg": []byte("bad"), "other.txt": []byte("x")} {
		if err := os.WriteFile(filepath.Join(root, name), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	decoder := filepath.Join(root, "decoder")
	if err := os.WriteFile(decoder, []byte("#!/bin/sh\n/bin/cat \"$1\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	b := bot{images: root, decoder: decoder}
	for _, name := range []string{"a.png", "b.jpg", "c.webp"} {
		data, err := b.jpeg(context.Background(), filepath.Join(root, name))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := jpeg.Decode(bytes.NewReader(data)); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"bad.png", "bad.jpg", "other.txt", "missing.jpg"} {
		if _, err := b.jpeg(context.Background(), filepath.Join(root, name)); err == nil {
			t.Errorf("accepted %s", name)
		}
	}
	outside := filepath.Join(t.TempDir(), "outside.jpg")
	if err := os.WriteFile(outside, jpegData.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := b.jpeg(context.Background(), outside); err == nil {
		t.Fatal("outside path accepted")
	}
	link := filepath.Join(root, "link.jpg")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	if _, err := b.jpeg(context.Background(), link); err == nil {
		t.Fatal("outside symlink accepted")
	}
	b.decoder = filepath.Join(root, "missing")
	if _, err := b.jpeg(context.Background(), filepath.Join(root, "c.webp")); err == nil {
		t.Fatal("missing decoder accepted")
	}
	b.decoder = "/bin/echo"
	if _, err := b.jpeg(context.Background(), filepath.Join(root, "c.webp")); err == nil {
		t.Fatal("invalid decoder output accepted")
	}
	if utf16Length("a🏡") != 3 {
		t.Fatal("incorrect UTF-16 length")
	}
}

func TestListingDeliveryFallbacks(t *testing.T) {
	for _, count := range []int{0, 1, 2} {
		for _, fail := range []bool{false, true} {
			t.Run(fmt.Sprintf("%d/%t", count, fail), func(t *testing.T) {
				var methods []string
				client := &http.Client{Transport: diagnosticTransport(func(r *http.Request) (*http.Response, error) {
					method := filepath.Base(r.URL.Path)
					methods = append(methods, method)
					if fail && strings.HasPrefix(method, "sendPhoto") || fail && method == "sendMediaGroup" {
						return conversationResponse(400, `{"ok":false,"description":"Bad Request"}`), nil
					}
					return conversationResponse(200, `{"ok":true,"result":{"message_id":10}}`), nil
				})}
				b := bot{client: telegram{http: client, token: "test"}}
				b.sendListing(context.Background(), 1, preparedListing{caption: "card", photos: make([][]byte, count)})
				expected := 1
				if count == 2 || count == 1 && fail {
					expected = 2
				}
				if len(methods) != expected {
					t.Fatalf("methods %v", methods)
				}
			})
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	(bot{}).sendListing(ctx, 1, preparedListing{})
}

func TestRequestNavigationAndValidation(t *testing.T) {
	sim := &botSimulation{}
	b := sim.bot()
	ctx := context.Background()
	s := &session{stage: "detail", unit: 6, page: 2, total: 2}
	b.beginRequest(ctx, 7, s)
	b.requestAction(ctx, 7, s, user{}, "dates")
	if s.stage != "check_in" {
		t.Fatal(s.stage)
	}
	b.returnFromRequest(ctx, 7, s)
	if s.stage != "detail" || s.request.Key != "" {
		t.Fatalf("%+v", s)
	}
	s.stage = "results"
	b.beginRequest(ctx, 7, s)
	b.returnFromRequest(ctx, 7, s)
	if s.stage != "results" {
		t.Fatal(s.stage)
	}
	s.stage = "menu"
	b.beginRequest(ctx, 7, s)
	b.returnFromRequest(ctx, 7, s)
	if s.stage != "menu" {
		t.Fatal(s.stage)
	}
	s.stage = "phone"
	b.returnFromRequest(ctx, 7, s)
	s.stage = "term"
	b.requestInput(ctx, 7, s, &message{Text: strings.Repeat("я", 121)})
	if s.stage != "term" {
		t.Fatal(s.stage)
	}
	s.stage = "phone"
	b.requestInput(ctx, 7, s, &message{Contact: &contact{UserID: 7, Number: "bad"}})
	b.requestInput(ctx, 7, s, &message{Text: "bad"})
	if s.stage != "phone" {
		t.Fatal(s.stage)
	}
	b.requestInput(ctx, 7, s, &message{Text: sendWithoutPhone, From: user{ID: 7}})
	if s.stage != "request_sent" {
		t.Fatal(s.stage)
	}
	b.requestAction(ctx, 7, s, user{}, "send_request")
}

func TestDiagnosticAndUpdateVariants(t *testing.T) {
	for _, tc := range []struct {
		u    update
		id   int64
		kind string
	}{
		{update{}, 0, "other"},
		{update{Message: &message{Text: "/menu", From: user{ID: 7}, Chat: chat{ID: 7, Type: "private"}}}, 7, "menu"},
		{update{Message: &message{Text: "hello", From: user{ID: 7}, Chat: chat{ID: 7, Type: "group"}}}, 0, "message"},
		{update{Callback: &callback{From: user{ID: 7}, Message: &message{Chat: chat{ID: 7, Type: "private"}}}}, 7, "callback"},
		{update{Callback: &callback{From: user{ID: 7}}}, 0, "callback"},
	} {
		if tc.u.privateUser() != tc.id || updateKind(tc.u) != tc.kind {
			t.Fatalf("unexpected update %+v", tc.u)
		}
	}
	for _, tc := range []struct {
		err  error
		want string
	}{
		{context.Canceled, "canceled"}, {context.DeadlineExceeded, "timeout"}, {errors.New("x"), "connection"},
	} {
		if got := networkFailure(tc.err); got != tc.want {
			t.Errorf("%s", got)
		}
	}
	for _, tc := range []struct {
		err  error
		want string
	}{
		{fs.ErrNotExist, "not_found"}, {fs.ErrPermission, "permission"}, {context.DeadlineExceeded, "timeout"}, {errors.New("x"), "decode_or_path"},
	} {
		if got := fileFailure(tc.err); got != tc.want {
			t.Errorf("%s", got)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if wait(ctx, time.Hour) || !wait(context.Background(), 0) {
		t.Fatal("unexpected wait result")
	}
	t.Setenv("LOG_LEVEL", "invalid")
	previous := slogDefaultForTest()
	defer previous()
	configureLogging()
}

func slogDefaultForTest() func() {
	previous := slog.Default()
	return func() { slog.SetDefault(previous) }
}
