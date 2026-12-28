// Command webhook-receiver is a tiny example webhook/reminder sink for booking-kit-companion.
//
// It verifies the `X-Booking-Signature` HMAC-SHA256 header on /events and /reminders, logs
// accepted payloads and returns 200. Use it to try the companion locally or as a starting point
// for your own webhook endpoint (emails, push notifications, chat messages, ...).
package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"time"
)

const maxBodyBytes = 1 << 20 // 1 MiB

type receiver struct {
	webhookSecret  string
	reminderSecret string
	logger         *slog.Logger
}

func main() {
	listen := flag.String("listen", envOr("LISTEN_ADDR", "127.0.0.1:9000"), "HTTP listen address (env LISTEN_ADDR)")
	webhookSecret := flag.String("webhook-secret", os.Getenv("WEBHOOK_SECRET"), "HMAC secret for /events (env WEBHOOK_SECRET)")
	reminderSecret := flag.String("reminder-secret", os.Getenv("REMINDER_SECRET"), "HMAC secret for /reminders (env REMINDER_SECRET)")
	flag.Parse()

	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	if *webhookSecret == "" {
		logger.Warn("WEBHOOK_SECRET is empty; /events will reject all requests")
	}
	if *reminderSecret == "" {
		logger.Info("REMINDER_SECRET is empty; /reminders will reject all requests")
	}
	rec := &receiver{webhookSecret: *webhookSecret, reminderSecret: *reminderSecret, logger: logger}
	server := &http.Server{
		Addr:              *listen,
		Handler:           rec.handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	logger.Info("webhook receiver listening", "address", *listen)
	if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		logger.Error("server error", "error", err)
		os.Exit(1)
	}
}

func (r *receiver) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "service": "webhook-receiver"})
	})
	mux.HandleFunc("POST /events", r.handleEvent)
	mux.HandleFunc("POST /reminders", r.handleReminder)
	return mux
}

func (r *receiver) handleEvent(w http.ResponseWriter, req *http.Request) {
	body, ok := readBody(w, req)
	if !ok {
		return
	}
	if !verifySignature(r.webhookSecret, req.Header.Get("X-Booking-Signature"), body) {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "invalid signature"})
		return
	}
	var event struct {
		Seq  int64  `json:"seq"`
		ID   string `json:"id"`
		Kind string `json:"kind"`
	}
	if err := json.Unmarshal(body, &event); err != nil || event.Kind == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid event payload"})
		return
	}
	r.logger.Info("event received",
		"event", event.Kind,
		"seq", event.Seq,
		"event_id", event.ID,
		"delivery", req.Header.Get("X-Booking-Delivery"),
	)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (r *receiver) handleReminder(w http.ResponseWriter, req *http.Request) {
	body, ok := readBody(w, req)
	if !ok {
		return
	}
	if !verifySignature(r.reminderSecret, req.Header.Get("X-Booking-Signature"), body) {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "invalid signature"})
		return
	}
	var reminder struct {
		Type      string `json:"type"`
		Reminder  string `json:"reminder_id"`
		BookingID string `json:"booking_id"`
		Summary   string `json:"summary"`
	}
	if err := json.Unmarshal(body, &reminder); err != nil || reminder.Type != "reminder.due" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid reminder payload"})
		return
	}
	r.logger.Info("reminder received",
		"reminder_id", reminder.Reminder,
		"booking_id", reminder.BookingID,
		"summary", reminder.Summary,
	)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func readBody(w http.ResponseWriter, req *http.Request) ([]byte, bool) {
	body, err := io.ReadAll(http.MaxBytesReader(w, req.Body, maxBodyBytes))
	if err != nil {
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"error": "body too large or unreadable"})
		return nil, false
	}
	return body, true
}

func verifySignature(secret, header string, body []byte) bool {
	if secret == "" || header == "" {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write(body)
	expected := []byte("sha256=" + hex.EncodeToString(mac.Sum(nil)))
	// While the sender rotates secrets it emits one signature per active secret, comma-separated
	// (newest first). Accept the request when any of them matches our secret.
	for _, candidate := range strings.Split(header, ",") {
		candidate = strings.TrimSpace(candidate)
		if candidate != "" && hmac.Equal([]byte(candidate), expected) {
			return true
		}
	}
	return false
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func envOr(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}
