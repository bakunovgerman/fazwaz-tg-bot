package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestLargePhotoFitsTelegramUploadLimit(t *testing.T) {
	const width, height = 4032, 3024
	src := image.NewRGBA(image.Rect(0, 0, width, height))
	random := rand.New(rand.NewPCG(1, 2))
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			src.SetRGBA(x, y, color.RGBA{uint8(random.Uint32()), uint8(random.Uint32()), uint8(random.Uint32()), 255})
		}
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "large.jpg")
	var source bytes.Buffer
	if err := jpeg.Encode(&source, src, nil); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, source.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	data, err := (bot{images: root}).jpeg(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) > 512<<10 {
		t.Fatalf("photo exceeds upload limit: %d", len(data))
	}
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width > 1280 || cfg.Height > 1280 {
		t.Fatalf("invalid photo dimensions: %+v, %v", cfg, err)
	}
}

func TestResultsPrepareAllListingsBeforeSending(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pipe := filepath.Join(root, "slow.jpg")
	if err := syscall.Mkfifo(pipe, 0600); err != nil {
		t.Fatal(err)
	}
	var imageData bytes.Buffer
	if err := jpeg.Encode(&imageData, image.NewRGBA(image.Rect(0, 0, 2, 2)), nil); err != nil {
		t.Fatal(err)
	}
	opened := make(chan struct{})
	release := make(chan struct{})
	defer close(release)
	go func() {
		f, err := os.OpenFile(pipe, os.O_WRONLY, 0)
		if err != nil {
			return
		}
		defer f.Close()
		close(opened)
		<-release
		_, _ = f.Write(imageData.Bytes())
	}()
	respond := func(body string) *http.Response {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}
	}
	sent := make(chan string, 10)
	client := &http.Client{Transport: diagnosticTransport(func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "/sendPhoto") {
			sent <- "photo"
		} else if strings.HasSuffix(r.URL.Path, "/sendMessage") {
			var body struct{ Text string }
			_ = json.NewDecoder(r.Body).Decode(&body)
			if strings.HasPrefix(body.Text, "🏡 ") {
				sent <- strings.SplitN(body.Text, "\n", 2)[0]
			}
		}
		return respond(`{"ok":true,"result":{"message_id":10}}`), nil
	})}
	backend := &http.Client{Transport: diagnosticTransport(func(r *http.Request) (*http.Response, error) {
		page := listingPage{Total: 2, Items: []listing{{ID: 1, Title: "Slow", Photos: []photo{{Path: pipe}}}, {ID: 2, Title: "Fast"}}}
		data, _ := json.Marshal(page)
		return respond(string(data)), nil
	})}
	b := bot{images: root, client: telegram{http: client}, api: apiClient{base: "http://backend", http: backend}}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		b.results(ctx, 1, &session{page: 1}, false)
	}()
	select {
	case <-opened:
	case <-ctx.Done():
		t.Fatal("photo preparation did not start")
	}
	select {
	case <-sent:
		t.Error("listing sent while another photo was still being prepared")
	case <-time.After(100 * time.Millisecond):
	}
	// Unblock the decoder and wait for both listings to be delivered.
	release <- struct{}{}
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("results did not finish")
	}
	if len(sent) != 2 {
		t.Fatalf("sent %d listings, want 2", len(sent))
	}
	if first, second := <-sent, <-sent; first != "photo" || second != "🏡 Fast" {
		t.Fatalf("listings sent out of page order: %s, %s", first, second)
	}
}

func TestDetailsPreparesGalleryBeforeDelivery(t *testing.T) {
	for _, count := range []int{0, 1, 23} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			item := listing{ID: 1, Title: "Test", Description: "Полное описание"}
			var expected [][]byte
			for i := 0; i < count; i++ {
				path := filepath.Join(root, fmt.Sprintf("%d.jpg", i))
				f, err := os.Create(path)
				if err != nil {
					t.Fatal(err)
				}
				img := image.NewRGBA(image.Rect(0, 0, 2, 2))
				img.Set(0, 0, color.RGBA{R: uint8(i * 10), A: 255})
				err = jpeg.Encode(f, img, nil)
				f.Close()
				if err != nil {
					t.Fatal(err)
				}
				item.Photos = append(item.Photos, photo{Path: path})
				data, err := (bot{images: root}).jpeg(context.Background(), path)
				if err != nil {
					t.Fatal(err)
				}
				expected = append(expected, data)
			}
			// An unavailable photo must not prevent the rest of the gallery or description.
			if len(item.Photos) >= maxGalleryPhotos {
				// The missing image falls within the album that will actually be prepared.
				item.Photos[maxGalleryPhotos-1] = photo{Path: filepath.Join(root, "missing.jpg")}
				expected = expected[:maxGalleryPhotos-1]
			} else {
				item.Photos = append(item.Photos, photo{Path: filepath.Join(root, "missing.jpg")})
			}
			var calls []string
			var received [][]byte
			var albumSizes []int
			respond := func(body string) *http.Response {
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}
			}
			client := &http.Client{Transport: diagnosticTransport(func(r *http.Request) (*http.Response, error) {
				method := filepath.Base(r.URL.Path)
				if method == "sendMediaGroup" || method == "sendPhoto" {
					if err := r.ParseMultipartForm(1 << 20); err != nil {
						t.Fatal(err)
					}
					defer r.MultipartForm.RemoveAll()
					size := len(r.MultipartForm.File)
					albumSizes = append(albumSizes, size)
					for i := 0; i < size; i++ {
						name := fmt.Sprintf("photo%d", i)
						if size == 1 {
							name = "photo"
						}
						f, _, err := r.FormFile(name)
						if err != nil {
							t.Fatal(err)
						}
						data, err := io.ReadAll(f)
						f.Close()
						if err != nil {
							t.Fatal(err)
						}
						received = append(received, data)
					}
					calls = append(calls, method)
				} else {
					var body struct{ Text string }
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Fatal(err)
					}
					calls = append(calls, method+" "+body.Text)
					if count == 1 && method == "deleteMessage" {
						return respond(`{"ok":false,"error_code":400,"description":"Bad Request: message can't be deleted"}`), nil
					}
					if strings.Contains(body.Text, "Подробная информация") {
						// Sending starts only after every source file has been read.
						for _, p := range item.Photos[:min(count, len(expected))] {
							if err := os.Remove(p.Path); err != nil {
								t.Fatal(err)
							}
						}
					}
				}
				return respond(`{"ok":true,"result":{"message_id":10}}`), nil
			})}
			backend := &http.Client{Transport: diagnosticTransport(func(r *http.Request) (*http.Response, error) {
				if len(calls) == 0 || !strings.Contains(calls[0], "Загружаем объявление") {
					t.Error("loading message must precede backend request")
				}
				data, _ := json.Marshal(item)
				return respond(string(data)), nil
			})}
			b := bot{images: root, client: telegram{http: client}, api: apiClient{base: "http://backend", http: backend}}
			b.details(context.Background(), 1, &session{unit: 1, stage: "results", page: 1})
			if !reflect.DeepEqual(received, expected) {
				t.Fatal("gallery contents or order changed")
			}
			if count == 23 && !reflect.DeepEqual(albumSizes, []int{maxGalleryPhotos - 1}) {
				t.Fatalf("album sizes = %v", albumSizes)
			}
			joined := strings.Join(calls, "\n")
			if !strings.Contains(joined, "Часть фотографий сейчас недоступна") || !strings.Contains(joined, "Полное описание") || !strings.Contains(calls[len(calls)-1], "Выберите действие") {
				t.Fatalf("incomplete detail delivery: %v", calls)
			}
			lastPhoto := max(strings.LastIndex(joined, "sendMediaGroup"), strings.LastIndex(joined, "sendPhoto"))
			cleanup := "deleteMessage "
			if count == 1 {
				cleanup = "editMessageText Загрузка завершена."
			}
			if index := strings.Index(joined, cleanup); lastPhoto >= 0 && (index < 0 || index > lastPhoto) {
				t.Fatalf("progress must be cleared before photos are sent: %v", calls)
			}
			if strings.Index(joined, "Полное описание") < lastPhoto {
				t.Fatal("description arrived before gallery completed")
			}
		})
	}
}
