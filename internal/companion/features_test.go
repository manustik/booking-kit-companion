package companion

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/manustik/booking-kit-companion/internal/booking"
	"github.com/manustik/booking-kit-companion/internal/state"
)

func TestWebhookEventFilter(t *testing.T) {
	now := time.Date(2026, 7, 14, 6, 0, 0, 0, time.UTC)
	clock := &testClock{now: now}
	source := &sliceSource{}
	for i, kind := range []string{"booking.created", "booking.cancelled", "hold.created", "hold.released"} {
		source.events = append(source.events, makeEvent(now, int64(i+1), kind, fmt.Sprintf("b-%d", i+1), "confirmed", now.Add(48*time.Hour), nil))
	}
	store, err := state.Open("")
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	poster := &fakePoster{}
	comp := New(store, source, poster, Config{
		WebhookURL:    "http://example.test/hook",
		WebhookSecret: "s",
		WebhookEvents: []string{"booking.created", "hold.rel*"},
		Now:           clock.Now,
		Logger:        quietLogger(),
	})
	if _, err := comp.SyncOnce(context.Background()); err != nil {
		t.Fatalf("SyncOnce: %v", err)
	}
	snapshot := comp.Snapshot()
	if len(snapshot.Deliveries) != 2 {
		t.Fatalf("deliveries = %+v, want 2", snapshot.Deliveries)
	}
	kinds := map[string]bool{}
	for _, delivery := range snapshot.Deliveries {
		kinds[delivery.EventKind] = true
	}
	if !kinds["booking.created"] || !kinds["hold.released"] {
		t.Fatalf("unexpected delivered kinds: %+v", kinds)
	}
	if kinds["booking.cancelled"] || kinds["hold.created"] {
		t.Fatalf("filtered kinds were queued: %+v", kinds)
	}
	if snapshot.Cursor == nil || *snapshot.Cursor != 4 {
		t.Fatalf("cursor = %v, want 4 (all events applied)", snapshot.Cursor)
	}
	if len(poster.Calls()) != 0 {
		t.Fatal("SyncOnce must not deliver webhooks")
	}
}

func TestWebhookSecretRotationSignatures(t *testing.T) {
	now := time.Date(2026, 7, 14, 6, 0, 0, 0, time.UTC)
	clock := &testClock{now: now}
	source := &sliceSource{events: []booking.Event{makeEvent(now, 1, "hold.released", "", "", time.Time{}, nil)}}
	store, err := state.Open("")
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	poster := &fakePoster{}
	comp := New(store, source, poster, Config{
		WebhookURL:     "http://example.test/hook",
		WebhookSecrets: []string{"new-secret", "old-secret"},
		Now:            clock.Now,
		Logger:         quietLogger(),
	})
	if _, err := comp.SyncOnce(context.Background()); err != nil {
		t.Fatalf("SyncOnce: %v", err)
	}
	comp.DispatchWebhooks(context.Background())
	calls := poster.Calls()
	if len(calls) != 1 {
		t.Fatalf("calls = %d, want 1", len(calls))
	}
	want := Sign("new-secret", calls[0].body) + "," + Sign("old-secret", calls[0].body)
	if got := calls[0].headers["X-Booking-Signature"]; got != want {
		t.Fatalf("signature header = %q, want %q", got, want)
	}
	// A single secret keeps the legacy single-signature header.
	if got := SignMany([]string{"only"}, calls[0].body); got != Sign("only", calls[0].body) || strings.Contains(got, ",") {
		t.Fatalf("single-secret signature = %q", got)
	}
}

func TestConcurrentWebhookWorkersAndLatencyMetrics(t *testing.T) {
	now := time.Date(2026, 7, 14, 6, 0, 0, 0, time.UTC)
	clock := &testClock{now: now}
	source := &sliceSource{}
	for i := int64(1); i <= 8; i++ {
		source.events = append(source.events, makeEvent(now, i, "hold.released", "", "", time.Time{}, nil))
	}
	store, err := state.Open("")
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	var current, maxSeen atomic.Int64
	poster := &fakePoster{fn: func(_ postCall, _ int) (int, error) {
		cur := current.Add(1)
		for {
			prev := maxSeen.Load()
			if cur <= prev || maxSeen.CompareAndSwap(prev, cur) {
				break
			}
		}
		time.Sleep(25 * time.Millisecond)
		current.Add(-1)
		return http.StatusOK, nil
	}}
	comp := New(store, source, poster, Config{
		WebhookURL:      "http://example.test/hook",
		WebhookSecret:   "s",
		DeliveryWorkers: 4,
		Now:             clock.Now,
		Logger:          quietLogger(),
	})
	if _, err := comp.SyncOnce(context.Background()); err != nil {
		t.Fatalf("SyncOnce: %v", err)
	}
	comp.DispatchWebhooks(context.Background())

	if calls := len(poster.Calls()); calls != 8 {
		t.Fatalf("calls = %d, want 8", calls)
	}
	if max := maxSeen.Load(); max < 2 || max > 4 {
		t.Fatalf("max concurrent deliveries = %d, want between 2 and 4", max)
	}
	delivered := 0
	for _, delivery := range comp.Snapshot().Deliveries {
		if delivery.Status == state.DeliveryDelivered && delivery.Attempts == 1 {
			delivered++
		}
	}
	if delivered != 8 {
		t.Fatalf("delivered = %d, want 8", delivered)
	}
	metrics := comp.Metrics()
	for _, needle := range []string{
		"booking_companion_webhook_delivery_duration_seconds_count 8",
		"booking_companion_webhook_delivery_duration_seconds_bucket{le=\"+Inf\"} 8",
		"booking_companion_webhook_delivery_duration_seconds_sum ",
		"booking_companion_reminder_delivery_duration_seconds_count 0",
	} {
		if !strings.Contains(metrics, needle) {
			t.Fatalf("metrics missing %q:\n%s", needle, metrics)
		}
	}
}

func TestConcurrentReminderWorkersRotationAndMetrics(t *testing.T) {
	now := time.Date(2026, 7, 14, 6, 0, 0, 0, time.UTC)
	clock := &testClock{now: now}
	store, err := state.Open("")
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	if err := store.Update(func(st *state.State) error {
		for i := 1; i <= 3; i++ {
			st.Reminders = append(st.Reminders, state.Reminder{
				ID:        fmt.Sprintf("reminder-%d", i),
				BookingID: "booking-1",
				DueAt:     now.Add(-time.Minute),
				StartsAt:  now.Add(time.Hour),
				Summary:   "Haircut",
				Status:    state.ReminderPending,
			})
		}
		return nil
	}); err != nil {
		t.Fatalf("seed reminders: %v", err)
	}
	var current, maxSeen atomic.Int64
	poster := &fakePoster{fn: func(_ postCall, _ int) (int, error) {
		cur := current.Add(1)
		for {
			prev := maxSeen.Load()
			if cur <= prev || maxSeen.CompareAndSwap(prev, cur) {
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
		current.Add(-1)
		return http.StatusOK, nil
	}}
	comp := New(store, &sliceSource{}, poster, Config{
		ReminderURL:     "http://example.test/reminders",
		ReminderSecrets: []string{"reminder-new", "reminder-old"},
		DeliveryWorkers: 3,
		Now:             clock.Now,
		Logger:          quietLogger(),
	})
	comp.DispatchReminders(context.Background())

	calls := poster.Calls()
	if len(calls) != 3 {
		t.Fatalf("calls = %d, want 3", len(calls))
	}
	for _, call := range calls {
		want := SignMany([]string{"reminder-new", "reminder-old"}, call.body)
		if got := call.headers["X-Booking-Signature"]; got != want {
			t.Fatalf("reminder signature = %q, want %q", got, want)
		}
	}
	if max := maxSeen.Load(); max < 2 || max > 3 {
		t.Fatalf("max concurrent reminders = %d, want between 2 and 3", max)
	}
	for _, reminder := range comp.Snapshot().Reminders {
		if reminder.Status != state.ReminderSent || reminder.Attempts != 1 {
			t.Fatalf("reminder not sent exactly once: %+v", reminder)
		}
	}
	metrics := comp.Metrics()
	for _, needle := range []string{
		"booking_companion_reminder_delivery_duration_seconds_count 3",
		"booking_companion_reminder_delivery_duration_seconds_bucket{le=\"+Inf\"} 3",
		"booking_companion_reminder_delivery_duration_seconds_sum ",
		"booking_companion_webhook_delivery_duration_seconds_count 0",
	} {
		if !strings.Contains(metrics, needle) {
			t.Fatalf("metrics missing %q:\n%s", needle, metrics)
		}
	}
}

func TestDashboardAndAPIAuth(t *testing.T) {
	store, err := state.Open("")
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	comp := New(store, &sliceSource{}, &fakePoster{}, Config{
		AdminToken: "secret-admin-token",
		Now:        time.Now,
		Logger:     quietLogger(),
	})
	handler := comp.Handler()

	for _, path := range []string{"/", "/dashboard"} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s = %d", path, response.Code)
		}
		if contentType := response.Header().Get("Content-Type"); !strings.HasPrefix(contentType, "text/html") {
			t.Fatalf("GET %s content-type = %q", path, contentType)
		}
		if csp := response.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'none'") || !strings.Contains(csp, "frame-ancestors 'none'") {
			t.Fatalf("GET %s CSP = %q", path, csp)
		}
		body := response.Body.String()
		for _, needle := range []string{"Dead-letter queue", "/api/status", "Retry", "sessionStorage", "auto (10s)"} {
			if !strings.Contains(body, needle) {
				t.Fatalf("dashboard missing %q", needle)
			}
		}
		if strings.Contains(body, "secret-admin-token") {
			t.Fatal("dashboard leaked the admin token")
		}
	}

	// /api/* still enforces the admin token.
	unauthorized := httptest.NewRecorder()
	handler.ServeHTTP(unauthorized, httptest.NewRequest(http.MethodGet, "/api/status", nil))
	if unauthorized.Code != http.StatusUnauthorized {
		t.Fatalf("status without token = %d, want 401", unauthorized.Code)
	}
	authorizedRequest := httptest.NewRequest(http.MethodGet, "/api/status", nil)
	authorizedRequest.Header.Set("Authorization", "Bearer secret-admin-token")
	authorized := httptest.NewRecorder()
	handler.ServeHTTP(authorized, authorizedRequest)
	if authorized.Code != http.StatusOK {
		t.Fatalf("status with token = %d, want 200", authorized.Code)
	}
	var payload map[string]any
	if err := json.Unmarshal(authorized.Body.Bytes(), &payload); err != nil {
		t.Fatalf("status payload: %v", err)
	}
	if payload["deliveries"] == nil || payload["reminders"] == nil {
		t.Fatalf("status payload = %v", payload)
	}
}
