package companion

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/manustik/booking-kit-companion/internal/state"
)

// Handler builds the companion's HTTP surface: /healthz, token-protected /api/* JSON endpoints
// and the iCalendar feed at /ical.ics (or /ical/<ICAL_TOKEN>.ics when ICAL_TOKEN is configured).
func (c *Companion) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "service": "booking-kit-companion"})
	})
	mux.HandleFunc("GET /{$}", c.handleDashboard)
	mux.HandleFunc("GET /dashboard", c.handleDashboard)
	mux.HandleFunc("GET /metrics", c.handleMetrics)
	mux.HandleFunc("GET /api/status", c.admin(c.handleStatus))
	mux.HandleFunc("GET /api/bookings", c.admin(c.handleBookings))
	mux.HandleFunc("GET /api/reminders", c.admin(c.handleReminders))
	mux.HandleFunc("GET /api/deliveries", c.admin(c.handleDeliveries))
	mux.HandleFunc("GET /api/dlq", c.admin(c.handleDLQ))
	mux.HandleFunc("POST /api/dlq/{id}/retry", c.admin(c.handleRetry))
	mux.HandleFunc("GET /ical.ics", c.handleICal)
	mux.HandleFunc("GET /ical/{file}", c.handleICal)
	return mux
}

func (c *Companion) admin(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if c.cfg.AdminToken == "" {
			next(w, r)
			return
		}
		token := bearerToken(r)
		if subtle.ConstantTimeCompare([]byte(token), []byte(c.cfg.AdminToken)) != 1 {
			writeError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		next(w, r)
	}
}

func bearerToken(r *http.Request) string {
	header := r.Header.Get("Authorization")
	const prefix = "Bearer "
	if !strings.HasPrefix(header, prefix) {
		return ""
	}
	return strings.TrimSpace(strings.TrimPrefix(header, prefix))
}

func (c *Companion) handleStatus(w http.ResponseWriter, _ *http.Request) {
	snapshot := c.store.Snapshot()
	reminders := map[string]int{}
	for _, reminder := range snapshot.Reminders {
		reminders[reminder.Status]++
	}
	deliveries := map[string]int{}
	for _, delivery := range snapshot.Deliveries {
		deliveries[delivery.Status]++
	}
	confirmed := 0
	for _, booking := range snapshot.Bookings {
		if booking.Status == "confirmed" {
			confirmed++
		}
	}
	targetIDs := make([]string, 0, len(c.cfg.Webhooks))
	for _, target := range c.cfg.Webhooks {
		if target.ID != "" {
			targetIDs = append(targetIDs, target.ID)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"cursor":                snapshot.Cursor,
		"bookings":              len(snapshot.Bookings),
		"confirmed_bookings":    confirmed,
		"reminders":             reminders,
		"deliveries":            deliveries,
		"webhook_enabled":       len(c.cfg.Webhooks) > 0,
		"webhook_targets":       len(c.cfg.Webhooks),
		"webhook_target_ids":    targetIDs,
		"reminder_http_enabled": c.cfg.ReminderURL != "",
		"ical_token_required":   c.cfg.ICalToken != "",
		"admin_token_required":  c.cfg.AdminToken != "",
	})
}

func (c *Companion) handleBookings(w http.ResponseWriter, r *http.Request) {
	status := r.URL.Query().Get("status")
	snapshot := c.store.Snapshot()
	items := make([]state.Booking, 0, len(snapshot.Bookings))
	for _, booking := range snapshot.Bookings {
		if status != "" && booking.Status != status {
			continue
		}
		items = append(items, booking)
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (c *Companion) handleReminders(w http.ResponseWriter, r *http.Request) {
	status := r.URL.Query().Get("status")
	snapshot := c.store.Snapshot()
	items := make([]state.Reminder, 0, len(snapshot.Reminders))
	for _, reminder := range snapshot.Reminders {
		if status != "" && reminder.Status != status {
			continue
		}
		items = append(items, reminder)
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

type deliveryView struct {
	ID              string     `json:"id"`
	TargetID        string     `json:"target_id,omitempty"`
	EventSeq        int64      `json:"event_seq"`
	EventID         string     `json:"event_id"`
	EventKind       string     `json:"event_kind"`
	EventOccurredAt time.Time  `json:"event_occurred_at"`
	Status          string     `json:"status"`
	Attempts        int        `json:"attempts"`
	NextAttemptAt   *time.Time `json:"next_attempt_at,omitempty"`
	LastAttemptAt   *time.Time `json:"last_attempt_at,omitempty"`
	DeliveredAt     *time.Time `json:"delivered_at,omitempty"`
	LastStatusCode  int        `json:"last_status_code,omitempty"`
	LastError       string     `json:"last_error,omitempty"`
	CreatedAt       time.Time  `json:"created_at"`
}

func toDeliveryView(d state.Delivery) deliveryView {
	return deliveryView{
		ID:              d.ID,
		TargetID:        d.TargetID,
		EventSeq:        d.EventSeq,
		EventID:         d.EventID,
		EventKind:       d.EventKind,
		EventOccurredAt: d.EventOccurredAt,
		Status:          d.Status,
		Attempts:        d.Attempts,
		NextAttemptAt:   d.NextAttemptAt,
		LastAttemptAt:   d.LastAttemptAt,
		DeliveredAt:     d.DeliveredAt,
		LastStatusCode:  d.LastStatusCode,
		LastError:       d.LastError,
		CreatedAt:       d.CreatedAt,
	}
}

func (c *Companion) handleDeliveries(w http.ResponseWriter, r *http.Request) {
	c.writeDeliveries(w, r, r.URL.Query().Get("status"))
}

func (c *Companion) handleDLQ(w http.ResponseWriter, r *http.Request) {
	c.writeDeliveries(w, r, state.DeliveryDLQ)
}

func (c *Companion) writeDeliveries(w http.ResponseWriter, r *http.Request, status string) {
	targetFilter := ""
	if r != nil {
		targetFilter = r.URL.Query().Get("target")
	}
	snapshot := c.store.Snapshot()
	items := make([]deliveryView, 0, len(snapshot.Deliveries))
	for _, delivery := range snapshot.Deliveries {
		if status != "" && delivery.Status != status {
			continue
		}
		if targetFilter != "" && delivery.TargetID != targetFilter {
			continue
		}
		items = append(items, toDeliveryView(delivery))
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (c *Companion) handleRetry(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	updated, err := c.RetryDeadLetter(id)
	switch {
	case errors.Is(err, ErrNotFound):
		writeError(w, http.StatusNotFound, "delivery not found")
	case errors.Is(err, ErrNotInDLQ):
		writeError(w, http.StatusConflict, "delivery is not in the dead-letter queue")
	case err != nil:
		c.logger.Error("retry DLQ delivery", "delivery_id", id, "error", err)
		writeError(w, http.StatusInternalServerError, "could not update state")
	default:
		writeJSON(w, http.StatusOK, toDeliveryView(updated))
	}
}

func (c *Companion) handleMetrics(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, c.Metrics())
}

func (c *Companion) handleICal(w http.ResponseWriter, r *http.Request) {
	if c.cfg.ICalToken != "" {
		file := r.PathValue("file")
		if !strings.HasSuffix(file, ".ics") {
			writeError(w, http.StatusNotFound, "not found")
			return
		}
		token := strings.TrimSuffix(file, ".ics")
		if subtle.ConstantTimeCompare([]byte(token), []byte(c.cfg.ICalToken)) != 1 {
			writeError(w, http.StatusNotFound, "not found")
			return
		}
	} else if r.PathValue("file") != "" {
		writeError(w, http.StatusNotFound, "not found")
		return
	}
	w.Header().Set("Content-Type", "text/calendar; charset=utf-8")
	w.Header().Set("Content-Disposition", `inline; filename="booking-kit.ics"`)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, c.Calendar(c.now()))
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]any{"error": message})
}
