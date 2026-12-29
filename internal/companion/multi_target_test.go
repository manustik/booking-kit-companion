package companion

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/manustik/booking-kit-companion/internal/booking"
	"github.com/manustik/booking-kit-companion/internal/state"
)

func TestMultiTargetWebhooksFilteringRotationAndHeaders(t *testing.T) {
	now := time.Date(2026, 7, 14, 6, 0, 0, 0, time.UTC)
	clock := &testClock{now: now}
	source := &sliceSource{events: []booking.Event{
		makeEvent(now, 1, "booking.created", "b-1", "confirmed", now.Add(48*time.Hour), nil),
		makeEvent(now, 2, "hold.created", "b-2", "confirmed", now.Add(48*time.Hour), nil),
		makeEvent(now, 3, "booking.cancelled", "b-3", "confirmed", now.Add(48*time.Hour), nil),
	}}
	targets, err := ParseWebhookTargets([]byte(`[
		{"id": "crm", "url": "https://crm.example/hook", "secret": "crm-new,crm-old", "events": ["booking.created", "booking.cancelled"]},
		{"id": "ops", "url": "https://ops.example/hook", "secret": "ops-secret"}
	]`))
	if err != nil {
		t.Fatalf("ParseWebhookTargets: %v", err)
	}
	store, err := state.Open("")
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	poster := &fakePoster{}
	comp := New(store, source, poster, Config{
		Webhooks:        targets,
		DeliveryWorkers: 2,
		Now:             clock.Now,
		Logger:          quietLogger(),
	})
	if _, err := comp.SyncOnce(context.Background()); err != nil {
		t.Fatalf("SyncOnce: %v", err)
	}

	snapshot := comp.Snapshot()
	if len(snapshot.Deliveries) != 5 {
		t.Fatalf("deliveries = %d, want 5 (crm: booking.created + booking.cancelled, ops: all 3)", len(snapshot.Deliveries))
	}
	byID := map[string]state.Delivery{}
	for _, delivery := range snapshot.Deliveries {
		byID[delivery.ID] = delivery
	}
	for _, want := range []struct{ id, target string }{
		{"crm:evt-1", "crm"},
		{"crm:evt-3", "crm"},
		{"ops:evt-1", "ops"},
		{"ops:evt-2", "ops"},
		{"ops:evt-3", "ops"},
	} {
		delivery, ok := byID[want.id]
		if !ok || delivery.TargetID != want.target {
			t.Fatalf("delivery %s = %+v (present=%v), want target %s", want.id, delivery, ok, want.target)
		}
	}
	if _, ok := byID["crm:evt-2"]; ok {
		t.Fatal("crm target should not receive filtered hold.created event")
	}

	comp.DispatchWebhooks(context.Background())
	calls := poster.Calls()
	if len(calls) != 5 {
		t.Fatalf("poster calls = %d, want 5", len(calls))
	}
	crmSecrets := targets[0].Secrets
	opsSecrets := targets[1].Secrets
	for _, call := range calls {
		headers := call.headers
		targetID := headers["X-Booking-Target"]
		switch call.url {
		case "https://crm.example/hook":
			if targetID != "crm" {
				t.Fatalf("crm call target header = %q", targetID)
			}
			if got, want := headers["X-Booking-Signature"], SignMany(crmSecrets, call.body); got != want {
				t.Fatalf("crm signature = %q, want %q", got, want)
			}
			if !strings.Contains(headers["X-Booking-Signature"], ",") {
				t.Fatalf("crm rotated signature should list two signatures: %q", headers["X-Booking-Signature"])
			}
			if !strings.HasPrefix(headers["X-Booking-Delivery"], "crm:") {
				t.Fatalf("crm delivery id = %q, want crm:<event>", headers["X-Booking-Delivery"])
			}
			if headers["X-Booking-Event-ID"] == "" {
				t.Fatalf("crm call missing X-Booking-Event-ID: %+v", headers)
			}
		case "https://ops.example/hook":
			if targetID != "ops" {
				t.Fatalf("ops call target header = %q", targetID)
			}
			if got, want := headers["X-Booking-Signature"], SignMany(opsSecrets, call.body); got != want {
				t.Fatalf("ops signature = %q, want %q", got, want)
			}
			if got := headers["X-Booking-Event"]; got == "" {
				t.Fatal("ops call missing X-Booking-Event")
			}
		default:
			t.Fatalf("unexpected webhook url %q", call.url)
		}
	}
	for _, delivery := range comp.Snapshot().Deliveries {
		if delivery.Status != state.DeliveryDelivered || delivery.Attempts != 1 {
			t.Fatalf("delivery not delivered once: %+v", delivery)
		}
	}
}

func TestRemovedWebhookTargetMovesDeliveriesToDLQ(t *testing.T) {
	now := time.Date(2026, 7, 14, 6, 0, 0, 0, time.UTC)
	clock := &testClock{now: now}
	source := &sliceSource{events: []booking.Event{makeEvent(now, 1, "hold.released", "", "", time.Time{}, nil)}}
	store, err := state.Open("")
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	first := New(store, source, &fakePoster{}, Config{
		WebhookURL:    "https://gone.example/hook",
		WebhookSecret: "s",
		Now:           clock.Now,
		Logger:        quietLogger(),
	})
	if _, err := first.SyncOnce(context.Background()); err != nil {
		t.Fatalf("SyncOnce: %v", err)
	}
	// The legacy single target stored a delivery with ID "evt-1" and empty target id; switch to a
	// multi-target configuration whose targets do not include the legacy target.
	targets, err := ParseWebhookTargets([]byte(`[{"id": "other", "url": "https://other.example/hook", "secret": "s"}]`))
	if err != nil {
		t.Fatalf("ParseWebhookTargets: %v", err)
	}
	poster := &fakePoster{}
	second := New(store, source, poster, Config{Webhooks: targets, Now: clock.Now, Logger: quietLogger()})
	second.DispatchWebhooks(context.Background())

	if calls := len(poster.Calls()); calls != 0 {
		t.Fatalf("poster calls = %d, want 0", calls)
	}
	deliveries := second.Snapshot().Deliveries
	if len(deliveries) != 1 || deliveries[0].Status != state.DeliveryDLQ {
		t.Fatalf("delivery = %+v, want DLQ", deliveries)
	}
	if !strings.Contains(deliveries[0].LastError, "no longer configured") || deliveries[0].NextAttemptAt != nil {
		t.Fatalf("dlq delivery = %+v", deliveries[0])
	}
	if !strings.Contains(second.Metrics(), "booking_companion_webhook_dlq_total 1") {
		t.Fatalf("metrics missing DLQ counter:\n%s", second.Metrics())
	}
}

func TestStatusAndDeliveryTargetFilters(t *testing.T) {
	now := time.Date(2026, 7, 14, 6, 0, 0, 0, time.UTC)
	clock := &testClock{now: now}
	source := &sliceSource{events: []booking.Event{makeEvent(now, 1, "hold.released", "", "", time.Time{}, nil)}}
	targets, err := ParseWebhookTargets([]byte(`[
		{"id": "crm", "url": "https://crm.example/hook", "secret": "crm-secret"},
		{"id": "ops", "url": "https://ops.example/hook", "secret": "ops-secret"}
	]`))
	if err != nil {
		t.Fatalf("ParseWebhookTargets: %v", err)
	}
	store, err := state.Open("")
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	comp := New(store, source, &fakePoster{}, Config{Webhooks: targets, Now: clock.Now, Logger: quietLogger()})
	if _, err := comp.SyncOnce(context.Background()); err != nil {
		t.Fatalf("SyncOnce: %v", err)
	}
	// Fail only the crm delivery into the DLQ.
	comp.poster = &selectivePoster{failURL: "https://crm.example/hook"}
	comp.cfg.MaxAttempts = 1
	comp.DispatchWebhooks(context.Background())

	handler := comp.Handler()
	get := func(path string) map[string]any {
		t.Helper()
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s = %d %s", path, response.Code, response.Body.String())
		}
		var payload map[string]any
		if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
			t.Fatalf("GET %s body: %v", path, err)
		}
		return payload
	}

	status := get("/api/status")
	if status["webhook_targets"] != float64(2) || status["webhook_enabled"] != true {
		t.Fatalf("status = %v", status)
	}
	ids, _ := status["webhook_target_ids"].([]any)
	if len(ids) != 2 || ids[0] != "crm" || ids[1] != "ops" {
		t.Fatalf("webhook_target_ids = %v", ids)
	}

	crmDeliveries := get("/api/deliveries?target=crm")["items"].([]any)
	opsDeliveries := get("/api/deliveries?target=ops")["items"].([]any)
	if len(crmDeliveries) != 1 || len(opsDeliveries) != 1 {
		t.Fatalf("target filtered deliveries: crm=%d ops=%d", len(crmDeliveries), len(opsDeliveries))
	}
	if crmDeliveries[0].(map[string]any)["target_id"] != "crm" {
		t.Fatalf("crm delivery view = %v", crmDeliveries[0])
	}
	if got := get("/api/deliveries")["items"].([]any); len(got) != 2 {
		t.Fatalf("all deliveries = %d, want 2", len(got))
	}
	if got := get("/api/dlq?target=crm")["items"].([]any); len(got) != 1 {
		t.Fatalf("crm DLQ = %d, want 1", len(got))
	}
	if got := get("/api/dlq?target=ops")["items"].([]any); len(got) != 0 {
		t.Fatalf("ops DLQ = %d, want 0", len(got))
	}
}

// selectivePoster fails only for one URL and delegates everything else to a fakePoster.
type selectivePoster struct {
	failURL string
}

func (p *selectivePoster) Post(_ context.Context, targetURL string, _ []byte, _ map[string]string) (int, error) {
	if targetURL == p.failURL {
		return http.StatusInternalServerError, nil
	}
	return http.StatusOK, nil
}
