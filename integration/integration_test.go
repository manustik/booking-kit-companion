// Package integration contains an end-to-end test against a real bookingd process.
//
// It is skipped unless BOOKINGD_BIN points to a bookingd binary:
//
//	BOOKINGD_BIN=/path/to/bookingd go test ./integration -count=1 -v
package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/manustik/booking-kit-companion/internal/booking"
	"github.com/manustik/booking-kit-companion/internal/companion"
	"github.com/manustik/booking-kit-companion/internal/state"
)

func freeAddr(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve port: %v", err)
	}
	addr := listener.Addr().String()
	_ = listener.Close()
	return addr
}

// nextMondayUTC returns the next Monday at 10:00 UTC that is at least 72 hours ahead. 10:00 UTC
// is 11:00/12:00 in Europe/Andorra all year round, inside the 09:00-17:00 local schedule.
func nextMondayUTC(now time.Time) time.Time {
	day := now.UTC().Truncate(24 * time.Hour)
	for i := 1; i <= 10; i++ {
		candidate := day.AddDate(0, 0, i).Add(10 * time.Hour)
		if candidate.Weekday() == time.Monday && candidate.After(now.Add(72*time.Hour)) {
			return candidate
		}
	}
	panic("no Monday found")
}

func TestCompanionAgainstRealBookingd(t *testing.T) {
	bin := os.Getenv("BOOKINGD_BIN")
	if bin == "" {
		t.Skip("BOOKINGD_BIN is not set; skipping real bookingd integration test")
	}
	if _, err := os.Stat(bin); err != nil {
		t.Fatalf("BOOKINGD_BIN %q: %v", bin, err)
	}

	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "booking.sqlite")
	tenant := "00000000-0000-4000-8000-0000000000aa"

	keyCmd := exec.Command(bin, "--database", dbPath, "api-key", "create", "--tenant", tenant, "--label", "integration")
	keyOutput, err := keyCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("create API key: %v\n%s", err, keyOutput)
	}
	match := regexp.MustCompile(`token \(shown once, store it securely\): (\S+)`).FindSubmatch(keyOutput)
	if match == nil {
		t.Fatalf("could not parse API key from:\n%s", keyOutput)
	}
	token := string(match[1])

	addr := freeAddr(t)
	serverCmd := exec.Command(bin, "--database", dbPath, "serve", "--bind", addr)
	serverCmd.Env = append(os.Environ(), "RUST_LOG=warn")
	var serverLog bytes.Buffer
	serverCmd.Stdout = &serverLog
	serverCmd.Stderr = &serverLog
	if err := serverCmd.Start(); err != nil {
		t.Fatalf("start bookingd: %v", err)
	}
	t.Cleanup(func() {
		_ = serverCmd.Process.Kill()
		_, _ = serverCmd.Process.Wait()
	})

	baseURL := "http://" + addr
	client := &http.Client{Timeout: 5 * time.Second}
	ready := false
	for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); {
		response, err := client.Get(baseURL + "/readyz")
		if err == nil {
			_ = response.Body.Close()
			if response.StatusCode == http.StatusOK {
				ready = true
				break
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !ready {
		t.Fatalf("bookingd did not become ready:\n%s", serverLog.String())
	}

	api := func(method, path string, body any) (int, map[string]any) {
		t.Helper()
		var reader io.Reader
		if body != nil {
			data, err := json.Marshal(body)
			if err != nil {
				t.Fatalf("encode request: %v", err)
			}
			reader = bytes.NewReader(data)
		}
		req, err := http.NewRequestWithContext(context.Background(), method, baseURL+path, reader)
		if err != nil {
			t.Fatalf("build request: %v", err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		defer resp.Body.Close()
		payload, _ := io.ReadAll(resp.Body)
		var decoded map[string]any
		if len(payload) > 0 {
			_ = json.Unmarshal(payload, &decoded)
		}
		return resp.StatusCode, decoded
	}
	expect := func(status int, want int, body any, what string) {
		t.Helper()
		if status != want {
			t.Fatalf("%s: status %d, want %d (%v)", what, status, want, body)
		}
	}

	status, resource := api(http.MethodPost, "/v1/resources", map[string]any{
		"kind": "staff",
		"name": "Ana",
		"policy": map[string]any{
			"capacity":        1,
			"buffer_after_ms": 600_000,
			"min_duration_ms": 1_800_000,
			"max_duration_ms": 7_200_000,
			"min_advance_ms":  1_800_000,
		},
		"metadata": map[string]any{"chair": 1},
	})
	expect(status, http.StatusCreated, resource, "create resource")
	resourceID, _ := resource["id"].(string)
	if resourceID == "" {
		t.Fatal("resource id missing")
	}

	windows := make([]map[string]any, 0, 5)
	for _, day := range []string{"monday", "tuesday", "wednesday", "thursday", "friday"} {
		windows = append(windows, map[string]any{"weekday": day, "start": "09:00:00", "end": "17:00:00"})
	}
	status, body := api(http.MethodPut, "/v1/resources/"+resourceID+"/schedule", map[string]any{
		"timezone": "Europe/Andorra",
		"windows":  windows,
	})
	expect(status, http.StatusOK, body, "set schedule")

	start := nextMondayUTC(time.Now())
	second := start.Add(24 * time.Hour)
	slot := func(at time.Time, duration time.Duration) map[string]any {
		return map[string]any{
			"resource_id": resourceID,
			"during": map[string]any{
				"start": at.Format(time.RFC3339),
				"end":   at.Add(duration).Format(time.RFC3339),
			},
			"units": 1,
		}
	}

	status, hold := api(http.MethodPost, "/v1/holds", map[string]any{
		"allocations": []any{slot(start, 45*time.Minute)},
		"ttl_ms":      600_000,
		"metadata":    map[string]any{"service": "Haircut", "customer": "Ada"},
	})
	expect(status, http.StatusCreated, hold, "create hold")
	holdID, _ := hold["id"].(string)
	if holdID == "" {
		t.Fatal("hold id missing")
	}

	status, confirmed := api(http.MethodPost, "/v1/holds/"+holdID+"/confirm", map[string]any{
		"metadata": map[string]any{"channel": "integration", "service": "Haircut", "customer": "Ada"},
	})
	expect(status, http.StatusCreated, confirmed, "confirm hold")
	confirmedID, _ := confirmed["id"].(string)
	if confirmedID == "" {
		t.Fatal("confirmed booking id missing")
	}

	status, direct := api(http.MethodPost, "/v1/bookings", map[string]any{
		"allocations": []any{slot(second, 60*time.Minute)},
		"metadata":    map[string]any{"service": "Colour", "customer": "Luis"},
	})
	expect(status, http.StatusCreated, direct, "create direct booking")
	directID, _ := direct["id"].(string)
	if directID == "" {
		t.Fatal("direct booking id missing")
	}
	status, cancelled := api(http.MethodPost, "/v1/bookings/"+directID+"/cancel", map[string]any{"reason": "integration"})
	expect(status, http.StatusOK, cancelled, "cancel direct booking")

	// Webhook/reminder receiver that verifies every signature.
	const webhookSecret = "integration-webhook-secret"
	const reminderSecret = "integration-reminder-secret"
	var mu sync.Mutex
	received := 0
	validSignatures := 0
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		_ = r.Body.Close()
		secret := webhookSecret
		if r.URL.Path == "/reminders" {
			secret = reminderSecret
		}
		valid := r.Header.Get("X-Booking-Signature") == companion.Sign(secret, body)
		mu.Lock()
		received++
		if valid {
			validSignatures++
		}
		mu.Unlock()
		if !valid {
			http.Error(w, "invalid signature", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer receiver.Close()

	source, err := booking.NewClient(baseURL, token)
	if err != nil {
		t.Fatalf("booking client: %v", err)
	}
	store, err := state.Open(filepath.Join(tmp, "companion-state.json"))
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	comp := companion.New(store, source, &companion.HTTPPoster{Client: receiver.Client()}, companion.Config{
		WebhookURL:      receiver.URL + "/events",
		WebhookSecret:   webhookSecret,
		ReminderURL:     receiver.URL + "/reminders",
		ReminderSecret:  reminderSecret,
		ReminderOffsets: []time.Duration{24 * time.Hour, time.Hour},
		MaxAttempts:     2,
		RetryBase:       10 * time.Millisecond,
		Logger:          slog.New(slog.NewTextHandler(io.Discard, nil)),
	})

	processed, err := comp.SyncOnce(context.Background())
	if err != nil {
		t.Fatalf("SyncOnce: %v", err)
	}
	if processed != 5 {
		t.Fatalf("processed %d events, want 5 (hold.created, hold.confirmed, booking.created x2, booking.cancelled)", processed)
	}
	snapshot := comp.Snapshot()
	if snapshot.Cursor == nil || *snapshot.Cursor != 5 {
		t.Fatalf("cursor = %v, want 5", snapshot.Cursor)
	}
	if len(snapshot.Bookings) != 2 {
		t.Fatalf("bookings = %d, want 2", len(snapshot.Bookings))
	}
	confirmedCount, pendingReminders, cancelledReminders := 0, 0, 0
	for _, b := range snapshot.Bookings {
		if b.Status == "confirmed" {
			confirmedCount++
		}
	}
	for _, reminder := range snapshot.Reminders {
		switch reminder.Status {
		case state.ReminderPending:
			pendingReminders++
		case state.ReminderCancelled:
			cancelledReminders++
		}
	}
	if confirmedCount != 1 || pendingReminders != 2 || cancelledReminders != 2 {
		t.Fatalf("projection: confirmed=%d pending_reminders=%d cancelled_reminders=%d; reminders=%+v",
			confirmedCount, pendingReminders, cancelledReminders, snapshot.Reminders)
	}
	if len(snapshot.Deliveries) != 5 {
		t.Fatalf("deliveries = %d, want 5", len(snapshot.Deliveries))
	}

	comp.DispatchWebhooks(context.Background())
	snapshot = comp.Snapshot()
	for _, delivery := range snapshot.Deliveries {
		if delivery.Status != state.DeliveryDelivered {
			t.Fatalf("delivery %s (%s) status = %s (%s)", delivery.ID, delivery.EventKind, delivery.Status, delivery.LastError)
		}
	}
	mu.Lock()
	gotReceived, gotValid := received, validSignatures
	mu.Unlock()
	if gotReceived != 5 || gotValid != 5 {
		t.Fatalf("receiver: received=%d valid_signatures=%d, want 5/5", gotReceived, gotValid)
	}

	calendar := comp.Calendar(time.Now())
	if !strings.Contains(calendar, "SUMMARY:Haircut") || strings.Contains(calendar, "SUMMARY:Colour") {
		t.Fatalf("unexpected iCal feed:\n%s", calendar)
	}
	for _, want := range []string{"UID:" + confirmedID + "@booking-kit", "BEGIN:VEVENT"} {
		if !strings.Contains(calendar, want) {
			t.Errorf("iCal missing %q:\n%s", want, calendar)
		}
	}

	// Metrics reflect both process counters and the current state.
	metrics := comp.Metrics()
	for _, want := range []string{
		"booking_companion_events_processed_total 5",
		"booking_companion_webhook_delivered_total 5",
		"booking_companion_confirmed_bookings 1",
		"booking_companion_reminders_pending 2",
		"booking_companion_deliveries_delivered 5",
	} {
		if !strings.Contains(metrics, want) {
			t.Errorf("metrics missing %q:\n%s", want, metrics)
		}
	}
}
