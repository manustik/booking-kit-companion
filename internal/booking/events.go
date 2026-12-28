// Package booking contains the subset of the booking-kit HTTP contract consumed by the companion:
// the outbox event feed and the booking/event payload shapes it needs.
package booking

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Event is one entry of GET /v1/events.
type Event struct {
	Seq        int64           `json:"seq"`
	ID         string          `json:"id"`
	TenantID   string          `json:"tenant_id"`
	Kind       string          `json:"kind"`
	BookingID  *string         `json:"booking_id,omitempty"`
	HoldID     *string         `json:"hold_id,omitempty"`
	OccurredAt time.Time       `json:"occurred_at"`
	Payload    json.RawMessage `json:"payload"`
}

// EventPage is the response of GET /v1/events.
type EventPage struct {
	Events    []Event `json:"events"`
	NextAfter *int64  `json:"next_after"`
}

// Allocation mirrors the stored allocation shape returned in holds/bookings.
type Allocation struct {
	ResourceID   string    `json:"resource_id"`
	StartsAt     time.Time `json:"starts_at"`
	EndsAt       time.Time `json:"ends_at"`
	BlockedStart time.Time `json:"blocked_start"`
	BlockedEnd   time.Time `json:"blocked_end"`
	Units        int       `json:"units"`
}

// Booking mirrors the fields of the booking object embedded in booking.* event payloads.
type Booking struct {
	ID           string          `json:"id"`
	TenantID     string          `json:"tenant_id"`
	Status       string          `json:"status"`
	Allocations  []Allocation    `json:"allocations"`
	CreatedAt    time.Time       `json:"created_at"`
	UpdatedAt    time.Time       `json:"updated_at"`
	CancelledAt  *time.Time      `json:"cancelled_at,omitempty"`
	CompletedAt  *time.Time      `json:"completed_at,omitempty"`
	NoShowAt     *time.Time      `json:"no_show_at,omitempty"`
	CancelReason *string         `json:"cancel_reason,omitempty"`
	Metadata     json.RawMessage `json:"metadata"`
	Quote        json.RawMessage `json:"quote,omitempty"`
}

// BookingPayload is the payload of booking.created, booking.cancelled, booking.completed,
// booking.no_show and booking.rescheduled events.
type BookingPayload struct {
	Source              string       `json:"source,omitempty"`
	Booking             Booking      `json:"booking"`
	PreviousAllocations []Allocation `json:"previous_allocations,omitempty"`
}

// BookingPayload decodes the event payload as a booking payload, if present.
func (e Event) BookingPayload() (*BookingPayload, bool) {
	if !strings.HasPrefix(e.Kind, "booking.") {
		return nil, false
	}
	var payload BookingPayload
	if err := json.Unmarshal(e.Payload, &payload); err != nil {
		return nil, false
	}
	if payload.Booking.ID == "" {
		return nil, false
	}
	return &payload, true
}

// EventSource fetches pages of outbox events.
type EventSource interface {
	ListEvents(ctx context.Context, after *int64, limit int) (EventPage, error)
}

// Problem is the RFC 9457 body returned by bookingd on errors.
type Problem struct {
	Type   string `json:"type"`
	Title  string `json:"title"`
	Status int    `json:"status"`
	Code   string `json:"code"`
	Detail string `json:"detail"`
}

// Client is a small HTTP client for the bookingd event feed.
type Client struct {
	base   *url.URL
	apiKey string
	http   *http.Client
}

// NewClient builds a client for the bookingd base URL (e.g. http://127.0.0.1:8080).
func NewClient(baseURL, apiKey string) (*Client, error) {
	parsed, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return nil, fmt.Errorf("invalid booking base URL %q", baseURL)
	}
	parsed.Path = strings.TrimSuffix(parsed.Path, "/")
	return &Client{
		base:   parsed,
		apiKey: apiKey,
		http: &http.Client{
			Timeout: 15 * time.Second,
		},
	}, nil
}

// ListEvents calls GET /v1/events?after=<after>&limit=<limit>.
func (c *Client) ListEvents(ctx context.Context, after *int64, limit int) (EventPage, error) {
	endpoint := *c.base
	endpoint.Path = endpoint.Path + "/v1/events"
	query := endpoint.Query()
	if after != nil {
		query.Set("after", strconv.FormatInt(*after, 10))
	}
	if limit > 0 {
		query.Set("limit", strconv.Itoa(limit))
	}
	endpoint.RawQuery = query.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return EventPage{}, err
	}
	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "booking-kit-companion/0.1")

	resp, err := c.http.Do(req)
	if err != nil {
		return EventPage{}, fmt.Errorf("booking API request failed: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return EventPage{}, fmt.Errorf("read booking API response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var problem Problem
		if json.Unmarshal(body, &problem) == nil && (problem.Detail != "" || problem.Title != "") {
			detail := problem.Detail
			if detail == "" {
				detail = problem.Title
			}
			return EventPage{}, fmt.Errorf("booking API returned %d (%s): %s", resp.StatusCode, problem.Code, detail)
		}
		return EventPage{}, fmt.Errorf("booking API returned %d", resp.StatusCode)
	}
	var page EventPage
	if err := json.Unmarshal(body, &page); err != nil {
		return EventPage{}, fmt.Errorf("decode booking API response: %w", err)
	}
	return page, nil
}
