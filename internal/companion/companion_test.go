package companion

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/manustik/booking-kit-companion/internal/booking"
	"github.com/manustik/booking-kit-companion/internal/state"
)

type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *testClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

type sliceSource struct {
	mu     sync.Mutex
	events []booking.Event
	calls  int
	fail   error
}

func (s *sliceSource) ListEvents(_ context.Context, after *int64, limit int) (booking.EventPage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	if s.fail != nil {
		return booking.EventPage{}, s.fail
	}
	if limit <= 0 {
		limit = 100
	}
	start := 0
	if after != nil {
		for start < len(s.events) && s.events[start].Seq <= *after {
			start++
		}
	}
	end := start + limit
	if end > len(s.events) {
		end = len(s.events)
	}
	page := append([]booking.Event(nil), s.events[start:end]...)
	var next *int64
	if len(page) > 0 {
		last := page[len(page)-1].Seq
		next = &last
	}
	return booking.EventPage{Events: page, NextAfter: next}, nil
}

type postCall struct {
	url     string
	body    []byte
	headers map[string]string
}

type fakePoster struct {
	mu    sync.Mutex
	calls []postCall
	fn    func(call postCall, n int) (int, error)
}

func (p *fakePoster) Post(_ context.Context, targetURL string, body []byte, headers map[string]string) (int, error) {
	call := postCall{
		url:     targetURL,
		body:    append([]byte(nil), body...),
		headers: headers,
	}
	p.mu.Lock()
	p.calls = append(p.calls, call)
	n := len(p.calls)
	fn := p.fn
	p.mu.Unlock()
	if fn != nil {
		return fn(call, n)
	}
	return http.StatusOK, nil
}

func (p *fakePoster) Calls() []postCall {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]postCall(nil), p.calls...)
}

func quietLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func makeEvent(now time.Time, seq int64, kind, bookingID, status string, start time.Time, metadata map[string]any) booking.Event {
	var payload []byte
	if strings.HasPrefix(kind, "booking.") {
		meta, err := json.Marshal(metadata)
		if err != nil || metadata == nil {
			meta = []byte("{}")
		}
		b := booking.Booking{
			ID:       bookingID,
			TenantID: "tenant",
			Status:   status,
			Allocations: []booking.Allocation{{
				ResourceID:   "staff-1",
				StartsAt:     start,
				EndsAt:       start.Add(45 * time.Minute),
				BlockedStart: start,
				BlockedEnd:   start.Add(55 * time.Minute),
				Units:        1,
			}},
			CreatedAt: now,
			UpdatedAt: now,
			Metadata:  meta,
		}
		payload, _ = json.Marshal(booking.BookingPayload{Source: "hold", Booking: b})
	} else {
		payload = []byte(`{"hold":{"id":"hold-1","status":"active"}}`)
	}
	return booking.Event{
		Seq:        seq,
		ID:         "evt-" + strconv.FormatInt(seq, 10),
		TenantID:   "tenant",
		Kind:       kind,
		OccurredAt: now,
		Payload:    payload,
	}
}

func TestSyncRemindersAndCalendarLifecycle(t *testing.T) {
	now := time.Date(2026, 7, 14, 6, 0, 0, 0, time.UTC)
	bookingStart := now.Add(48 * time.Hour)
	clock := &testClock{now: now}
	source := &sliceSource{events: []booking.Event{
		makeEvent(now, 1, "hold.created", "", "", time.Time{}, nil),
		makeEvent(now, 2, "booking.created", "booking-1", "confirmed", bookingStart, map[string]any{"service": "Haircut", "customer": "Ada"}),
	}}
	poster := &fakePoster{}
	store, err := state.Open("")
	if err != nil {
		t.Fatal(err)
	}
	comp := New(store, source, poster, Config{
		WebhookURL:      "http://hooks.example/events",
		WebhookSecret:   "whsec",
		ReminderURL:     "http://reminders.example/due",
		ReminderSecret:  "remsec",
		ReminderOffsets: []time.Duration{24 * time.Hour, time.Hour},
		MaxAttempts:     3,
		RetryBase:       10 * time.Second,
		Now:             clock.Now,
		Logger:          quietLogger(),
	})

	processed, err := comp.SyncOnce(context.Background())
	if err != nil || processed != 2 {
		t.Fatalf("SyncOnce = %d, %v", processed, err)
	}
	snap := comp.Snapshot()
	if snap.Cursor == nil || *snap.Cursor != 2 {
		t.Fatalf("cursor = %v", snap.Cursor)
	}
	if len(snap.Deliveries) != 2 {
		t.Fatalf("deliveries = %d", len(snap.Deliveries))
	}
	if len(snap.Bookings) != 1 || snap.Bookings[0].Summary != "Haircut" || snap.Bookings[0].Status != "confirmed" {
		t.Fatalf("bookings = %+v", snap.Bookings)
	}
	if len(snap.Reminders) != 2 {
		t.Fatalf("reminders = %+v", snap.Reminders)
	}
	for _, reminder := range snap.Reminders {
		if reminder.Status != state.ReminderPending {
			t.Errorf("new reminder status = %q", reminder.Status)
		}
	}
	if got, want := snap.Reminders[0].DueAt, bookingStart.Add(-24*time.Hour); !got.Equal(want) {
		t.Errorf("first reminder due = %v, want %v", got, want)
	}
	if got, want := snap.Reminders[1].DueAt, bookingStart.Add(-time.Hour); !got.Equal(want) {
		t.Errorf("second reminder due = %v, want %v", got, want)
	}

	calendar := comp.Calendar(now)
	for _, want := range []string{"SUMMARY:Haircut", "UID:booking-1@booking-kit", "DTSTART:20260716T060000Z", "DTEND:20260716T064500Z"} {
		if !strings.Contains(calendar, want) {
			t.Errorf("calendar missing %q:\n%s", want, calendar)
		}
	}

	// Nothing is due yet.
	comp.DispatchReminders(context.Background())
	if calls := len(poster.Calls()); calls != 0 {
		t.Fatalf("unexpected early reminder calls: %d", calls)
	}

	// Advance to the 24h reminder.
	clock.Advance(24 * time.Hour)
	comp.DispatchReminders(context.Background())
	calls := poster.Calls()
	if len(calls) != 1 || calls[0].url != "http://reminders.example/due" {
		t.Fatalf("reminder calls = %+v", calls)
	}
	if got := calls[0].headers["X-Booking-Signature"]; got != Sign("remsec", calls[0].body) {
		t.Errorf("reminder signature = %q", got)
	}
	var reminderBody map[string]any
	if err := json.Unmarshal(calls[0].body, &reminderBody); err != nil {
		t.Fatalf("decode reminder body: %v", err)
	}
	if reminderBody["type"] != "reminder.due" || reminderBody["booking_id"] != "booking-1" {
		t.Errorf("reminder body = %v", reminderBody)
	}
	snap = comp.Snapshot()
	if snap.Reminders[0].Status != state.ReminderSent || snap.Reminders[1].Status != state.ReminderPending {
		t.Fatalf("reminder statuses after first dispatch = %+v", snap.Reminders)
	}

	// Advance to the 1h reminder.
	clock.Advance(23 * time.Hour)
	comp.DispatchReminders(context.Background())
	if calls := len(poster.Calls()); calls != 2 {
		t.Fatalf("reminder calls after second dispatch = %d", calls)
	}
	snap = comp.Snapshot()
	if snap.Reminders[1].Status != state.ReminderSent {
		t.Fatalf("second reminder status = %q", snap.Reminders[1].Status)
	}

	// Reschedule moves the booking and replaces pending reminders.
	newStart := bookingStart.Add(24 * time.Hour)
	source.events = append(source.events,
		makeEvent(now, 3, "booking.rescheduled", "booking-1", "confirmed", newStart, map[string]any{"service": "Haircut"}),
	)
	if processed, err := comp.SyncOnce(context.Background()); err != nil || processed != 1 {
		t.Fatalf("reschedule SyncOnce = %d, %v", processed, err)
	}
	snap = comp.Snapshot()
	if !snap.Bookings[0].StartsAt.Equal(newStart) {
		t.Errorf("rescheduled start = %v, want %v", snap.Bookings[0].StartsAt, newStart)
	}
	if len(snap.Reminders) != 4 {
		t.Fatalf("reminders after reschedule = %d", len(snap.Reminders))
	}
	pendingAfterReschedule := 0
	for _, reminder := range snap.Reminders[2:] {
		if reminder.Status == state.ReminderPending {
			pendingAfterReschedule++
		}
	}
	if pendingAfterReschedule != 2 {
		t.Fatalf("pending reminders after reschedule = %d", pendingAfterReschedule)
	}
	if calendar := comp.Calendar(clock.Now()); !strings.Contains(calendar, "DTSTART:20260717T060000Z") {
		t.Errorf("calendar was not updated after reschedule:\n%s", calendar)
	}

	// Cancel: pending reminders are cancelled, the booking leaves the calendar, no new sends.
	source.events = append(source.events,
		makeEvent(now, 4, "booking.cancelled", "booking-1", "cancelled", newStart, map[string]any{"service": "Haircut"}),
	)
	if processed, err := comp.SyncOnce(context.Background()); err != nil || processed != 1 {
		t.Fatalf("cancel SyncOnce = %d, %v", processed, err)
	}
	snap = comp.Snapshot()
	if snap.Bookings[0].Status != "cancelled" {
		t.Fatalf("booking status after cancel = %q", snap.Bookings[0].Status)
	}
	for _, reminder := range snap.Reminders {
		if reminder.Status == state.ReminderPending {
			t.Fatalf("pending reminder survived cancellation: %+v", reminder)
		}
	}
	clock.Advance(24 * time.Hour)
	comp.DispatchReminders(context.Background())
	if calls := len(poster.Calls()); calls != 2 {
		t.Fatalf("reminder calls after cancellation = %d", calls)
	}
	if strings.Contains(comp.Calendar(clock.Now()), "BEGIN:VEVENT") {
		t.Fatal("cancelled booking should not appear in the calendar")
	}
}

func TestWebhookRetriesBackoffAndSignature(t *testing.T) {
	now := time.Date(2026, 7, 14, 6, 0, 0, 0, time.UTC)
	clock := &testClock{now: now}
	source := &sliceSource{events: []booking.Event{
		makeEvent(now, 1, "booking.created", "booking-1", "confirmed", now.Add(48*time.Hour), map[string]any{"service": "Haircut"}),
	}}
	poster := &fakePoster{fn: func(_ postCall, n int) (int, error) {
		switch n {
		case 1:
			return http.StatusInternalServerError, nil
		case 2:
			return http.StatusBadGateway, nil
		default:
			return http.StatusNoContent, nil
		}
	}}
	store, _ := state.Open("")
	comp := New(store, source, poster, Config{
		WebhookURL:    "http://hooks.example/events",
		WebhookSecret: "whsec",
		MaxAttempts:   3,
		RetryBase:     10 * time.Second,
		MaxBackoff:    25 * time.Second,
		Now:           clock.Now,
		Logger:        quietLogger(),
	})
	if _, err := comp.SyncOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	delivery := comp.Snapshot().Deliveries[0]
	if delivery.Status != state.DeliveryPending || delivery.Attempts != 0 {
		t.Fatalf("initial delivery = %+v", delivery)
	}

	comp.DispatchWebhooks(context.Background())
	calls := poster.Calls()
	if len(calls) != 1 {
		t.Fatalf("calls after first dispatch = %d", len(calls))
	}
	firstCall := calls[0]
	if firstCall.url != "http://hooks.example/events" {
		t.Errorf("webhook url = %q", firstCall.url)
	}
	if got := firstCall.headers["X-Booking-Signature"]; got != Sign("whsec", firstCall.body) {
		t.Errorf("signature = %q", got)
	}
	if firstCall.headers["X-Booking-Event"] != "booking.created" || firstCall.headers["X-Booking-Delivery"] != "evt-1" || firstCall.headers["X-Booking-Event-Seq"] != "1" {
		t.Errorf("headers = %+v", firstCall.headers)
	}
	var eventBody booking.Event
	if err := json.Unmarshal(firstCall.body, &eventBody); err != nil {
		t.Fatalf("decode webhook body: %v", err)
	}
	if eventBody.Seq != 1 || eventBody.Kind != "booking.created" {
		t.Errorf("webhook body = %+v", eventBody)
	}
	delivery = comp.Snapshot().Deliveries[0]
	if delivery.Status != state.DeliveryPending || delivery.Attempts != 1 || delivery.LastStatusCode != 500 {
		t.Fatalf("delivery after first failure = %+v", delivery)
	}
	if delivery.NextAttemptAt == nil || !delivery.NextAttemptAt.Equal(now.Add(10*time.Second)) {
		t.Fatalf("next attempt = %v", delivery.NextAttemptAt)
	}

	// Not due yet.
	clock.Advance(9 * time.Second)
	comp.DispatchWebhooks(context.Background())
	if len(poster.Calls()) != 1 {
		t.Fatalf("delivery retried too early")
	}
	clock.Advance(time.Second)
	comp.DispatchWebhooks(context.Background())
	if len(poster.Calls()) != 2 {
		t.Fatalf("calls after 10s = %d", len(poster.Calls()))
	}
	delivery = comp.Snapshot().Deliveries[0]
	if delivery.Attempts != 2 || delivery.NextAttemptAt == nil || !delivery.NextAttemptAt.Equal(now.Add(30*time.Second)) {
		t.Fatalf("delivery after second failure = %+v", delivery)
	}

	clock.Advance(19 * time.Second)
	comp.DispatchWebhooks(context.Background())
	if len(poster.Calls()) != 2 {
		t.Fatalf("delivery retried before 30s")
	}
	clock.Advance(time.Second)
	comp.DispatchWebhooks(context.Background())
	if len(poster.Calls()) != 3 {
		t.Fatalf("calls after 30s = %d", len(poster.Calls()))
	}
	delivery = comp.Snapshot().Deliveries[0]
	if delivery.Status != state.DeliveryDelivered || delivery.Attempts != 3 || delivery.LastStatusCode != 204 {
		t.Fatalf("delivery after success = %+v", delivery)
	}
	if delivery.DeliveredAt == nil || !delivery.DeliveredAt.Equal(now.Add(30*time.Second)) || delivery.NextAttemptAt != nil || delivery.LastError != "" {
		t.Fatalf("delivered fields = %+v", delivery)
	}
}

func TestWebhookDeadLetterAndRetry(t *testing.T) {
	now := time.Date(2026, 7, 14, 6, 0, 0, 0, time.UTC)
	clock := &testClock{now: now}
	source := &sliceSource{events: []booking.Event{
		makeEvent(now, 1, "booking.created", "booking-1", "confirmed", now.Add(48*time.Hour), nil),
	}}
	fail := true
	poster := &fakePoster{fn: func(_ postCall, _ int) (int, error) {
		if fail {
			return http.StatusInternalServerError, nil
		}
		return http.StatusOK, nil
	}}
	store, _ := state.Open("")
	comp := New(store, source, poster, Config{
		WebhookURL:    "http://hooks.example/events",
		WebhookSecret: "whsec",
		MaxAttempts:   2,
		RetryBase:     5 * time.Second,
		Now:           clock.Now,
		Logger:        quietLogger(),
	})
	if _, err := comp.SyncOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	comp.DispatchWebhooks(context.Background())
	clock.Advance(5 * time.Second)
	comp.DispatchWebhooks(context.Background())
	delivery := comp.Snapshot().Deliveries[0]
	if delivery.Status != state.DeliveryDLQ || delivery.Attempts != 2 || delivery.NextAttemptAt != nil {
		t.Fatalf("delivery should be in DLQ: %+v", delivery)
	}

	retried, err := comp.RetryDeadLetter("evt-1")
	if err != nil {
		t.Fatalf("RetryDeadLetter: %v", err)
	}
	if retried.Status != state.DeliveryPending || retried.Attempts != 0 || retried.NextAttemptAt == nil {
		t.Fatalf("retried delivery = %+v", retried)
	}
	if _, err := comp.RetryDeadLetter("missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing retry error = %v", err)
	}

	fail = false
	comp.DispatchWebhooks(context.Background())
	if got := comp.Snapshot().Deliveries[0].Status; got != state.DeliveryDelivered {
		t.Fatalf("status after retry = %q", got)
	}
	if _, err := comp.RetryDeadLetter("evt-1"); !errors.Is(err, ErrNotInDLQ) {
		t.Fatalf("retry of delivered item error = %v", err)
	}
}

func TestReminderFailureRetries(t *testing.T) {
	now := time.Date(2026, 7, 14, 6, 0, 0, 0, time.UTC)
	bookingStart := now.Add(48 * time.Hour)
	clock := &testClock{now: now}
	source := &sliceSource{events: []booking.Event{
		makeEvent(now, 1, "booking.created", "booking-1", "confirmed", bookingStart, nil),
	}}
	poster := &fakePoster{fn: func(_ postCall, n int) (int, error) {
		if n == 1 {
			return http.StatusServiceUnavailable, nil
		}
		return http.StatusOK, nil
	}}
	store, _ := state.Open("")
	comp := New(store, source, poster, Config{
		ReminderURL:     "http://reminders.example/due",
		ReminderOffsets: []time.Duration{24 * time.Hour},
		MaxAttempts:     2,
		RetryBase:       10 * time.Second,
		Now:             clock.Now,
		Logger:          quietLogger(),
	})
	if _, err := comp.SyncOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	clock.Advance(24 * time.Hour)
	comp.DispatchReminders(context.Background())
	reminder := comp.Snapshot().Reminders[0]
	if reminder.Status != state.ReminderPending || reminder.Attempts != 1 || reminder.NextAttemptAt == nil {
		t.Fatalf("reminder after failure = %+v", reminder)
	}
	clock.Advance(9 * time.Second)
	comp.DispatchReminders(context.Background())
	if len(poster.Calls()) != 1 {
		t.Fatal("reminder retried too early")
	}
	clock.Advance(time.Second)
	comp.DispatchReminders(context.Background())
	reminder = comp.Snapshot().Reminders[0]
	if reminder.Status != state.ReminderSent || reminder.Attempts != 2 || reminder.SentAt == nil {
		t.Fatalf("reminder after retry = %+v", reminder)
	}
}

func TestSyncPaginatesAndIsIdempotent(t *testing.T) {
	now := time.Date(2026, 7, 14, 6, 0, 0, 0, time.UTC)
	events := make([]booking.Event, 0, 150)
	for seq := int64(1); seq <= 150; seq++ {
		events = append(events, makeEvent(now, seq, "hold.created", "", "", time.Time{}, nil))
	}
	source := &sliceSource{events: events}
	store, _ := state.Open("")
	comp := New(store, source, &fakePoster{}, Config{Logger: quietLogger(), Now: func() time.Time { return now }})
	processed, err := comp.SyncOnce(context.Background())
	if err != nil || processed != 150 {
		t.Fatalf("first SyncOnce = %d, %v", processed, err)
	}
	if source.calls != 2 {
		t.Fatalf("source calls for 150 events = %d, want 2", source.calls)
	}
	if snap := comp.Snapshot(); snap.Cursor == nil || *snap.Cursor != 150 {
		t.Fatalf("cursor = %v", snap.Cursor)
	}
	processed, err = comp.SyncOnce(context.Background())
	if err != nil || processed != 0 {
		t.Fatalf("second SyncOnce = %d, %v", processed, err)
	}
	if len(comp.Snapshot().Deliveries) != 0 {
		t.Fatal("webhook deliveries should be disabled without a webhook URL")
	}
	source2 := &sliceSource{fail: errors.New("boom")}
	comp2 := New(store, source2, nil, Config{Logger: quietLogger()})
	if _, err := comp2.SyncOnce(context.Background()); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("source error = %v", err)
	}
}

func TestBackoff(t *testing.T) {
	cases := []struct {
		base     time.Duration
		attempts int
		max      time.Duration
		want     time.Duration
	}{
		{10 * time.Second, 1, time.Hour, 10 * time.Second},
		{10 * time.Second, 2, time.Hour, 20 * time.Second},
		{10 * time.Second, 3, time.Hour, 40 * time.Second},
		{10 * time.Second, 10, 30 * time.Second, 30 * time.Second},
		{0, 1, time.Hour, time.Second},
	}
	for _, tc := range cases {
		if got := Backoff(tc.base, tc.attempts, tc.max); got != tc.want {
			t.Errorf("Backoff(%v, %d, %v) = %v, want %v", tc.base, tc.attempts, tc.max, got, tc.want)
		}
	}
}

func TestHTTPAPIAndCalendarFeed(t *testing.T) {
	now := time.Date(2026, 7, 14, 6, 0, 0, 0, time.UTC)
	clock := &testClock{now: now}
	source := &sliceSource{events: []booking.Event{
		makeEvent(now, 1, "booking.created", "booking-1", "confirmed", now.Add(48*time.Hour), map[string]any{"service": "Haircut"}),
	}}
	poster := &fakePoster{fn: func(_ postCall, _ int) (int, error) {
		return http.StatusInternalServerError, nil
	}}
	store, _ := state.Open("")
	comp := New(store, source, poster, Config{
		WebhookURL:    "http://hooks.example/events",
		WebhookSecret: "whsec",
		MaxAttempts:   1,
		RetryBase:     time.Second,
		AdminToken:    "admin-secret",
		ICalToken:     "feed-token",
		Now:           clock.Now,
		Logger:        quietLogger(),
	})
	if _, err := comp.SyncOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	comp.DispatchWebhooks(context.Background())

	server := httptest.NewServer(comp.Handler())
	defer server.Close()

	request := func(method, path, token string) (int, string, http.Header) {
		t.Helper()
		req, err := http.NewRequest(method, server.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(body), resp.Header
	}

	if status, body, _ := request(http.MethodGet, "/healthz", ""); status != 200 || !strings.Contains(body, `"status":"ok"`) {
		t.Fatalf("healthz = %d %s", status, body)
	}
	if status, _, _ := request(http.MethodGet, "/api/status", ""); status != 401 {
		t.Fatalf("status without token = %d", status)
	}
	if status, _, _ := request(http.MethodGet, "/api/status", "wrong"); status != 401 {
		t.Fatalf("status with wrong token = %d", status)
	}
	status, body, _ := request(http.MethodGet, "/api/status", "admin-secret")
	if status != 200 {
		t.Fatalf("status = %d %s", status, body)
	}
	var statusPayload map[string]any
	if err := json.Unmarshal([]byte(body), &statusPayload); err != nil {
		t.Fatal(err)
	}
	if statusPayload["cursor"] != float64(1) || statusPayload["confirmed_bookings"] != float64(1) {
		t.Errorf("status payload = %v", statusPayload)
	}
	if statusPayload["ical_token_required"] != true || statusPayload["admin_token_required"] != true {
		t.Errorf("status flags = %v", statusPayload)
	}

	status, body, _ = request(http.MethodGet, "/api/bookings?status=confirmed", "admin-secret")
	if status != 200 || !strings.Contains(body, `"id":"booking-1"`) || !strings.Contains(body, `"summary":"Haircut"`) {
		t.Fatalf("bookings = %d %s", status, body)
	}
	if status, body, _ = request(http.MethodGet, "/api/bookings?status=cancelled", "admin-secret"); status != 200 || strings.Contains(body, "booking-1") {
		t.Fatalf("cancelled bookings = %d %s", status, body)
	}

	if status, body, _ = request(http.MethodGet, "/api/dlq", ""); status != 401 {
		t.Fatalf("dlq without token = %d %s", status, body)
	}
	status, body, _ = request(http.MethodGet, "/api/dlq", "admin-secret")
	if status != 200 || !strings.Contains(body, `"id":"evt-1"`) || !strings.Contains(body, `"status":"dlq"`) {
		t.Fatalf("dlq = %d %s", status, body)
	}
	if strings.Contains(body, `"body"`) {
		t.Fatalf("dlq response should not include raw event bodies: %s", body)
	}
	if status, body, _ = request(http.MethodGet, "/api/deliveries?status=dlq", "admin-secret"); status != 200 || !strings.Contains(body, "evt-1") {
		t.Fatalf("deliveries filter = %d %s", status, body)
	}

	// Prometheus metrics are exposed without auth (like /healthz) and include state + counters.
	status, body, metricsHeaders := request(http.MethodGet, "/metrics", "")
	if status != 200 || !strings.HasPrefix(metricsHeaders.Get("Content-Type"), "text/plain") {
		t.Fatalf("metrics = %d %s", status, metricsHeaders.Get("Content-Type"))
	}
	for _, want := range []string{
		"booking_companion_events_processed_total 1",
		"booking_companion_webhook_failures_total 1",
		"booking_companion_webhook_dlq_total 1",
		"booking_companion_confirmed_bookings 1",
		"booking_companion_deliveries_dlq 1",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("metrics missing %q:\n%s", want, body)
		}
	}

	if status, body, _ = request(http.MethodPost, "/api/dlq/evt-1/retry", "admin-secret"); status != 200 || !strings.Contains(body, `"status":"pending"`) || !strings.Contains(body, `"attempts":0`) {
		t.Fatalf("retry = %d %s", status, body)
	}
	if status, _, _ = request(http.MethodPost, "/api/dlq/evt-1/retry", "admin-secret"); status != 409 {
		t.Fatalf("retry of non-dlq = %d", status)
	}
	if status, _, _ = request(http.MethodPost, "/api/dlq/missing/retry", "admin-secret"); status != 404 {
		t.Fatalf("retry missing = %d", status)
	}
	if status, _, _ = request(http.MethodPost, "/api/dlq/evt-1/retry", ""); status != 401 {
		t.Fatalf("retry without token = %d", status)
	}

	if status, _, _ = request(http.MethodGet, "/ical.ics", ""); status != 404 {
		t.Fatalf("ical without token = %d", status)
	}
	if status, _, _ = request(http.MethodGet, "/ical/wrong.ics", ""); status != 404 {
		t.Fatalf("ical wrong token = %d", status)
	}
	status, body, headers := request(http.MethodGet, "/ical/feed-token.ics", "")
	if status != 200 || !strings.HasPrefix(headers.Get("Content-Type"), "text/calendar") {
		t.Fatalf("ical = %d %s", status, headers.Get("Content-Type"))
	}
	for _, want := range []string{"BEGIN:VCALENDAR", "UID:booking-1@booking-kit", "SUMMARY:Haircut", "DTSTART:20260716T060000Z"} {
		if !strings.Contains(body, want) {
			t.Errorf("ical missing %q:\n%s", want, body)
		}
	}
}
