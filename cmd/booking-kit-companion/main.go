// Command booking-kit-companion consumes the booking-kit outbox and automates reminders, signed
// webhooks (with retries and a dead-letter queue) and an iCalendar feed.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	bookingclient "github.com/manustik/booking-kit-companion/internal/booking"
	"github.com/manustik/booking-kit-companion/internal/companion"
	"github.com/manustik/booking-kit-companion/internal/state"
)

// version is overridden at build time with -ldflags "-X main.version=vX.Y.Z".
var version = "dev"

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func run() error {
	bookingURL := flag.String("booking-url", envOr("BOOKING_URL", "http://127.0.0.1:8080"), "bookingd base URL (env BOOKING_URL)")
	apiKey := flag.String("api-key", os.Getenv("BOOKING_API_KEY"), "bookingd API key (env BOOKING_API_KEY; required)")
	webhookURL := flag.String("webhook-url", os.Getenv("WEBHOOK_URL"), "webhook target URL; empty disables webhook deliveries (env WEBHOOK_URL)")
	webhookSecret := flag.String("webhook-secret", os.Getenv("WEBHOOK_SECRET"), "HMAC-SHA256 secret(s) for webhook signatures, comma-separated newest first for rotation (env WEBHOOK_SECRET)")
	webhookEvents := flag.String("webhook-events", os.Getenv("WEBHOOK_EVENTS"), "comma-separated event kinds to deliver (exact match or prefix*, e.g. booking.*); empty delivers all (env WEBHOOK_EVENTS)")
	webhookTargetsFile := flag.String("webhook-targets-file", os.Getenv("WEBHOOK_TARGETS_FILE"), "JSON file with multiple webhook targets (id, url, secret/secret_env, events); replaces WEBHOOK_URL (env WEBHOOK_TARGETS_FILE)")
	webhookTargetsJSON := flag.String("webhook-targets", os.Getenv("WEBHOOK_TARGETS"), "JSON array/object with multiple webhook targets, alternative to -webhook-targets-file (env WEBHOOK_TARGETS)")
	reminderURL := flag.String("reminder-url", os.Getenv("REMINDER_URL"), "reminder target URL; empty logs reminders (env REMINDER_URL)")
	reminderSecret := flag.String("reminder-secret", os.Getenv("REMINDER_SECRET"), "HMAC-SHA256 secret(s) for reminder signatures, comma-separated newest first for rotation (env REMINDER_SECRET)")
	remindersFlag := flag.String("reminders", envOr("REMINDERS", "24h,1h"), "comma-separated lead times for reminders, e.g. 24h,1h (env REMINDERS)")
	listen := flag.String("listen", envOr("LISTEN_ADDR", "127.0.0.1:8090"), "HTTP listen address for the API and iCal feed (env LISTEN_ADDR)")
	statePath := flag.String("state", envOr("STATE_FILE", "companion-state.json"), "state file path (JSON file or SQLite database); empty keeps JSON state in memory (env STATE_FILE)")
	stateBackend := flag.String("state-backend", envOr("STATE_BACKEND", "json"), "state backend: json or sqlite (sqlite requires a binary built with -tags sqlite) (env STATE_BACKEND)")
	workers := flag.Int("workers", envInt("DELIVERY_WORKERS", 4), "concurrent workers for due webhook and reminder deliveries (env DELIVERY_WORKERS)")
	pollInterval := flag.Duration("poll-interval", envDuration("POLL_INTERVAL", 5*time.Second), "event poll interval (env POLL_INTERVAL)")
	retryBase := flag.Duration("retry-base", envDuration("RETRY_BASE", 30*time.Second), "base retry backoff for webhooks and reminders (env RETRY_BASE)")
	maxAttempts := flag.Int("max-attempts", envInt("MAX_ATTEMPTS", 5), "attempts before a delivery moves to the DLQ or a reminder fails (env MAX_ATTEMPTS)")
	logFormat := flag.String("log-format", envOr("LOG_FORMAT", "text"), "log format: text or json (env LOG_FORMAT)")
	adminToken := flag.String("admin-token", os.Getenv("ADMIN_TOKEN"), "bearer token protecting /api/*; empty leaves it open (env ADMIN_TOKEN)")
	icalToken := flag.String("ical-token", os.Getenv("ICAL_TOKEN"), "secret path token for /ical/<token>.ics (env ICAL_TOKEN)")
	once := flag.Bool("once", false, "run one sync + dispatch cycle and exit")
	showVersion := flag.Bool("version", false, "print version and exit")
	flag.Parse()

	if *showVersion {
		fmt.Println("booking-kit-companion " + version)
		return nil
	}
	if strings.TrimSpace(*apiKey) == "" {
		return errors.New("BOOKING_API_KEY (or -api-key) is required")
	}
	if *pollInterval <= 0 {
		return errors.New("poll interval must be positive")
	}
	if *maxAttempts <= 0 {
		return errors.New("max attempts must be positive")
	}
	if *workers <= 0 {
		return errors.New("workers must be positive")
	}
	offsets, err := parseOffsets(*remindersFlag)
	if err != nil {
		return err
	}
	eventKinds, err := parseEventFilters(*webhookEvents)
	if err != nil {
		return err
	}
	webhookTargets, err := loadWebhookTargets(*webhookTargetsFile, *webhookTargetsJSON)
	if err != nil {
		return err
	}

	logger, err := newLogger(*logFormat, os.Stdout)
	if err != nil {
		return err
	}
	source, err := bookingclient.NewClient(*bookingURL, *apiKey)
	if err != nil {
		return err
	}
	store, err := openStateBackend(*stateBackend, *statePath)
	if err != nil {
		return err
	}
	defer func() { _ = store.Close() }()
	if len(webhookTargets) > 0 {
		if *webhookURL != "" {
			logger.Warn("WEBHOOK_URL is ignored because webhook targets are configured; remove it or unset WEBHOOK_TARGETS_FILE/WEBHOOK_TARGETS")
		}
		targetIDs := make([]string, 0, len(webhookTargets))
		for _, target := range webhookTargets {
			targetIDs = append(targetIDs, target.ID)
		}
		logger.Info("webhook targets configured", "count", len(webhookTargets), "targets", strings.Join(targetIDs, ","))
	} else if *webhookURL != "" && len(parseSecrets(*webhookSecret)) == 0 {
		logger.Warn("WEBHOOK_SECRET is empty; webhook signatures use an empty key")
	} else if *webhookURL == "" {
		logger.Info("webhook deliveries disabled (set WEBHOOK_URL or WEBHOOK_TARGETS_FILE to enable)")
	}
	comp := companion.New(store, source, nil, companion.Config{
		WebhookURL:      *webhookURL,
		WebhookSecret:   *webhookSecret,
		WebhookSecrets:  parseSecrets(*webhookSecret),
		WebhookEvents:   eventKinds,
		Webhooks:        webhookTargets,
		ReminderURL:     *reminderURL,
		ReminderSecret:  *reminderSecret,
		ReminderSecrets: parseSecrets(*reminderSecret),
		ReminderOffsets: offsets,
		DeliveryWorkers: *workers,
		MaxAttempts:     *maxAttempts,
		RetryBase:       *retryBase,
		AdminToken:      *adminToken,
		ICalToken:       *icalToken,
		Logger:          logger,
	})
	logger.Info("state backend ready", "backend", strings.ToLower(strings.TrimSpace(*stateBackend)), "path", *statePath)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if *once {
		cycleCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		events, err := comp.SyncOnce(cycleCtx)
		if err != nil {
			return fmt.Errorf("sync events: %w", err)
		}
		comp.DispatchWebhooks(cycleCtx)
		comp.DispatchReminders(cycleCtx)
		logger.Info("sync cycle finished", "events", events)
		return nil
	}

	server := &http.Server{
		Addr:              *listen,
		Handler:           comp.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	serverErr := make(chan error, 1)
	go func() {
		logger.Info("HTTP API listening", "address", *listen)
		err := server.ListenAndServe()
		if errors.Is(err, http.ErrServerClosed) {
			err = nil
		}
		serverErr <- err
	}()

	runCycle := func() {
		cycleCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		events, err := comp.SyncOnce(cycleCtx)
		if err != nil {
			if ctx.Err() == nil {
				logger.Error("sync events failed", "error", err)
			}
		} else if events > 0 {
			logger.Info("processed events", "count", events)
		}
		comp.DispatchWebhooks(cycleCtx)
		comp.DispatchReminders(cycleCtx)
	}

	runCycle()
	ticker := time.NewTicker(*pollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			logger.Info("shutting down")
			shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = server.Shutdown(shutdownCtx)
			return nil
		case err := <-serverErr:
			if err != nil {
				return fmt.Errorf("HTTP server: %w", err)
			}
			return nil
		case <-ticker.C:
			runCycle()
		}
	}
}

// loadWebhookTargets reads multi-target webhook configuration from a file or an inline JSON
// value (mutually exclusive). Both empty returns nil, meaning "use the legacy WEBHOOK_URL".
func loadWebhookTargets(file, inline string) ([]companion.WebhookTarget, error) {
	file = strings.TrimSpace(file)
	inline = strings.TrimSpace(inline)
	if file != "" && inline != "" {
		return nil, errors.New("set either WEBHOOK_TARGETS_FILE or WEBHOOK_TARGETS, not both")
	}
	if file == "" && inline == "" {
		return nil, nil
	}
	data := []byte(inline)
	if file != "" {
		var err error
		data, err = os.ReadFile(file)
		if err != nil {
			return nil, fmt.Errorf("read webhook targets file: %w", err)
		}
	}
	return companion.ParseWebhookTargets(data)
}

func openStateBackend(name, path string) (state.Backend, error) {
	var store state.Backend
	var err error
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "", "json":
		store, err = state.Open(path)
	case "sqlite":
		store, err = state.OpenSQLite(path)
	default:
		return nil, fmt.Errorf("unknown state backend %q (use json or sqlite)", name)
	}
	if err != nil {
		return nil, err
	}
	return store, nil
}

// parseSecrets splits a comma-separated secret list (newest first), trimming whitespace and
// dropping empty entries and duplicates while preserving order.
func parseSecrets(raw string) []string {
	var secrets []string
	seen := map[string]bool{}
	for _, part := range strings.Split(raw, ",") {
		secret := strings.TrimSpace(part)
		if secret == "" || seen[secret] {
			continue
		}
		seen[secret] = true
		secrets = append(secrets, secret)
	}
	return secrets
}

// parseEventFilters parses the optional WEBHOOK_EVENTS allowlist. Patterns are exact event kinds
// or prefix wildcards such as `booking.*`.
func parseEventFilters(raw string) ([]string, error) {
	var filters []string
	seen := map[string]bool{}
	for _, part := range strings.Split(raw, ",") {
		pattern := strings.TrimSpace(part)
		if pattern == "" {
			continue
		}
		for _, r := range pattern {
			if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '_' || r == '-' || r == '*') {
				return nil, fmt.Errorf("invalid webhook event filter %q (use event kinds or prefixes like booking.*)", pattern)
			}
		}
		if strings.Count(pattern, "*") > 1 || (strings.Contains(pattern, "*") && !strings.HasSuffix(pattern, "*")) {
			return nil, fmt.Errorf("invalid webhook event filter %q (only a trailing * is supported)", pattern)
		}
		if !seen[pattern] {
			seen[pattern] = true
			filters = append(filters, pattern)
		}
	}
	return filters, nil
}

func newLogger(format string, w io.Writer) (*slog.Logger, error) {
	options := &slog.HandlerOptions{Level: slog.LevelInfo}
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "", "text":
		return slog.New(slog.NewTextHandler(w, options)), nil
	case "json":
		return slog.New(slog.NewJSONHandler(w, options)), nil
	default:
		return nil, fmt.Errorf("unknown log format %q (use text or json)", format)
	}
}

func parseOffsets(raw string) ([]time.Duration, error) {
	var offsets []time.Duration
	seen := map[time.Duration]bool{}
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		offset, err := time.ParseDuration(part)
		if err != nil || offset <= 0 {
			return nil, fmt.Errorf("invalid reminder offset %q (use durations like 24h,1h)", part)
		}
		if !seen[offset] {
			seen[offset] = true
			offsets = append(offsets, offset)
		}
	}
	if len(offsets) == 0 {
		return nil, errors.New("at least one reminder offset is required")
	}
	return offsets, nil
}

func envOr(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}

func envDuration(key string, fallback time.Duration) time.Duration {
	value := os.Getenv(key)
	if value == "" {
		return fallback
	}
	parsed, err := time.ParseDuration(value)
	if err != nil {
		return fallback
	}
	return parsed
}

func envInt(key string, fallback int) int {
	value := os.Getenv(key)
	if value == "" {
		return fallback
	}
	parsed, err := strconv.Atoi(value)
	if err != nil {
		return fallback
	}
	return parsed
}
