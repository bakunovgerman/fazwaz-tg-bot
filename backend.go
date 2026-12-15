package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type apiClient struct {
	base string
	http *http.Client
}

type searchFilters struct {
	PropertyType  string `json:"property_type,omitempty"`
	DistrictID    *int64 `json:"district_id,omitempty"`
	SubdistrictID *int64 `json:"subdistrict_id,omitempty"`
	PriceMin      *int64 `json:"price_min,omitempty"`
	PriceMax      *int64 `json:"price_max,omitempty"`
	Bedrooms      *int64 `json:"bedrooms,omitempty"`
	Sort          string `json:"sort,omitempty"`
}

func (f searchFilters) query() url.Values {
	q := url.Values{}
	if f.PropertyType != "" {
		q.Set("property_type", f.PropertyType)
	}
	for key, value := range map[string]*int64{
		"district_id": f.DistrictID, "subdistrict_id": f.SubdistrictID,
		"price_min": f.PriceMin, "price_max": f.PriceMax, "bedrooms": f.Bedrooms,
	} {
		if value != nil {
			q.Set(key, strconv.FormatInt(*value, 10))
		}
	}
	return q
}

type photo struct {
	Path string `json:"path"`
}

type listing struct {
	ID            int64    `json:"unit_id"`
	Title         string   `json:"title"`
	Excerpt       string   `json:"description_excerpt"`
	Price         int64    `json:"price"`
	District      string   `json:"district"`
	Subdistrict   string   `json:"subdistrict"`
	Photos        []photo  `json:"photos"`
	Description   string   `json:"description"`
	Address       string   `json:"address"`
	PropertyType  string   `json:"property_type_label"`
	Bedrooms      int64    `json:"bedrooms"`
	Bathrooms     float64  `json:"bathrooms"`
	FloorArea     float64  `json:"floor_area"`
	MinLease      *int64   `json:"min_lease_months"`
	Furnishing    string   `json:"furnishing"`
	Availability  string   `json:"availability_status"`
	AvailableFrom string   `json:"availability_date"`
	Deposit       *int64   `json:"deposit_amount"`
	PetPolicy     string   `json:"pet_policy"`
	Amenities     []string `json:"amenities"`
}

type listingPage struct {
	Items []listing `json:"items"`
	Total int       `json:"total"`
}

type filterOption[T string | int64] struct {
	Value      T      `json:"value"`
	Label      string `json:"label"`
	DistrictID int64  `json:"district_id"`
}

type filterOptions struct {
	PropertyTypes []filterOption[string] `json:"property_types"`
	Districts     []filterOption[int64]  `json:"districts"`
	Subdistricts  []filterOption[int64]  `json:"subdistricts"`
	Bedrooms      []filterOption[int64]  `json:"bedrooms"`
}

type rentalRequest struct {
	TelegramID int64         `json:"telegram_user_id"`
	Username   string        `json:"username,omitempty"`
	FirstName  string        `json:"first_name,omitempty"`
	LastName   string        `json:"last_name,omitempty"`
	Key        string        `json:"submission_key"`
	UnitID     *int64        `json:"unit_id,omitempty"`
	Phone      string        `json:"phone,omitempty"`
	Filters    searchFilters `json:"filters"`
	CheckIn    string        `json:"check_in,omitempty"`
	CheckOut   string        `json:"check_out,omitempty"`
	Term       string        `json:"rental_term,omitempty"`
}

type requestReceipt struct {
	ID      int64  `json:"id"`
	Title   string `json:"listing_title"`
	Price   int64  `json:"monthly_price"`
	Address string `json:"address"`
}

type backendError struct{ status int }

func (e backendError) Error() string { return fmt.Sprintf("backend HTTP %d", e.status) }

func (a apiClient) call(ctx context.Context, path string, body, out any) error {
	method := http.MethodGet
	if body != nil {
		method = http.MethodPost
	}
	route, _, _ := strings.Cut(path, "?")
	logger := logFor(ctx).With("component", "backend", "method", method, "route", route)
	logger.Debug("backend.request.started")
	start := time.Now()
	err := a.doCall(ctx, path, body, out, method)
	logger = logger.With("duration_ms", elapsedMS(start))
	if err != nil {
		logger.Warn("backend.request.failed", "error", err)
	} else if method == http.MethodPost {
		logger.Info("backend.request.ok")
	} else {
		logger.Debug("backend.request.ok")
	}
	return err
}

func (a apiClient) doCall(ctx context.Context, path string, body, out any, method string) error {
	var payload []byte
	if body != nil {
		var err error
		payload, err = json.Marshal(body)
		if err != nil {
			return errors.New("backend: encode request")
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, a.base+path, bytes.NewReader(payload))
	if err != nil {
		return errors.New("backend: create request")
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := a.http.Do(req)
	if err != nil {
		return fmt.Errorf("backend: %s", networkFailure(err))
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return backendError{res.StatusCode}
	}
	if out == nil {
		return nil
	}
	if err := json.NewDecoder(res.Body).Decode(out); err != nil {
		return errors.New("backend: invalid JSON response")
	}
	return nil
}

func (a apiClient) start(ctx context.Context, u user, source string) error {
	input := map[string]any{"telegram_user_id": u.ID, "username": u.Username, "first_name": u.FirstName, "last_name": u.LastName}
	if source != "" {
		input["source"] = source
	}
	return a.call(ctx, "/api/v1/clients/start", input, nil)
}
