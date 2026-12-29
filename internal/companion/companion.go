// Package companion implements the event-consuming automation service: it polls bookingd's
// outbox, schedules reminders, delivers signed webhooks with retries and a dead-letter queue,
// keeps a confirmed-booking projection and renders an iCalendar feed.
package companion

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/manustik/booking-kit-companion/internal/booking"
	"github.com/manustik/booking-kit-companion/internal/ical"
	"github.com/manustik/booking-kit-companion/internal/state"
)

const (
	pageLimit          = 100
	defaultMaxAttempts = 5
	defaultRetryBase   = 30 * time.Second
	defaultMaxBackoff  = time.Hour
	defaultReminder24h = 24 * time.Hour
	defaultReminder1h  = time.Hour
)

var (
	// ErrNotFound is returned when a delivery id does not exist.
	ErrNotFound = errors.New("not found")
	// ErrNotInDLQ is returned when retry is requested for a delivery that is not in the DLQ.
	ErrNotInDLQ = errors.New("delivery is not in the dead-letter queue")
)

// Config holds the runtime options of the companion.
type Config struct {
	WebhookURL    string
	WebhookSecret string
	// WebhookSecrets enables secret rotation: the first entry signs deliveries, and every entry
	// is emitted as an accepted signature (X-Booking-Signature: sig1,sig2). When empty,
	// WebhookSecret is used as the single secret.
	WebhookSecrets []string
	ReminderURL    string
	ReminderSecret string
	// ReminderSecrets mirrors WebhookSecrets for reminder payloads.
	ReminderSecrets []string
	ReminderOffsets []time.Duration
	// WebhookEvents optionally restricts webhook deliveries to these event kinds (exact match,
	// or a trailing `*` prefix match such as `booking.*`). Empty delivers every event kind.
	WebhookEvents []string
	// Webhooks configures multiple independent webhook destinations. When empty, WebhookURL /
	// WebhookSecrets / WebhookEvents are used as a single legacy target.
	Webhooks []WebhookTarget
	// DeliveryWorkers is the number of concurrent workers for due webhook/reminder deliveries.
	DeliveryWorkers int
	MaxAttempts     int
	RetryBase       time.Duration
	MaxBackoff      time.Duration
	AdminToken      string
	ICalToken       string
	Now             func() time.Time
	Logger          *slog.Logger
}

// Companion is the event consumer and automation engine.
type Companion struct {
	store  state.Backend
	source booking.EventSource
	poster Poster
	cfg    Config
	now    func() time.Time
	logger *slog.Logger

	eventsProcessed  atomic.Int64
	syncErrors       atomic.Int64
	webhookDelivered atomic.Int64
	webhookFailures  atomic.Int64
	webhookDLQ       atomic.Int64
	remindersSent    atomic.Int64
	reminderFailures atomic.Int64

	webhookLatency  latencyHistogram
	reminderLatency latencyHistogram
	syncLatency     latencyHistogram
}

// New builds a companion over a persistent state backend and an event source.
func New(store state.Backend, source booking.EventSource, poster Poster, cfg Config) *Companion {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if len(cfg.WebhookSecrets) == 0 {
		cfg.WebhookSecrets = []string{cfg.WebhookSecret}
	}
	if len(cfg.ReminderSecrets) == 0 {
		cfg.ReminderSecrets = []string{cfg.ReminderSecret}
	}
	if cfg.DeliveryWorkers <= 0 {
		cfg.DeliveryWorkers = 1
	}
	if len(cfg.Webhooks) == 0 && cfg.WebhookURL != "" {
		cfg.Webhooks = []WebhookTarget{{
			URL:     cfg.WebhookURL,
			Secrets: cfg.WebhookSecrets,
			Events:  cfg.WebhookEvents,
		}}
	}
	for i := range cfg.Webhooks {
		if len(cfg.Webhooks[i].Secrets) == 0 {
			cfg.Webhooks[i].Secrets = []string{""}
		}
	}
	if cfg.MaxAttempts <= 0 {
		cfg.MaxAttempts = defaultMaxAttempts
	}
	if cfg.RetryBase <= 0 {
		cfg.RetryBase = defaultRetryBase
	}
	if cfg.MaxBackoff <= 0 {
		cfg.MaxBackoff = defaultMaxBackoff
	}
	if len(cfg.ReminderOffsets) == 0 {
		cfg.ReminderOffsets = []time.Duration{defaultReminder24h, defaultReminder1h}
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	if poster == nil {
		poster = &HTTPPoster{Client: &http.Client{Timeout: 10 * time.Second}}
	}
	return &Companion{
		store:  store,
		source: source,
		poster: poster,
		cfg:    cfg,
		now:    cfg.Now,
		logger: cfg.Logger,
	}
}

// Snapshot returns a copy of the persistent state.
func (c *Companion) Snapshot() state.State {
	return c.store.Snapshot()
}

// SyncOnce fetches and applies all available event pages. It returns the number of events read.
func (c *Companion) SyncOnce(ctx context.Context) (int, error) {
	started := time.Now()
	defer func() { c.syncLatency.Observe(time.Since(started)) }()
	total := 0
	for {
		cursor := c.store.Snapshot().Cursor
		page, err := c.source.ListEvents(ctx, cursor, pageLimit)
		if err != nil {
			c.syncErrors.Add(1)
			return total, err
		}
		if len(page.Events) == 0 {
			return total, nil
		}
		for _, event := range page.Events {
			if err := c.processEvent(event); err != nil {
				return total, err
			}
			c.eventsProcessed.Add(1)
			total++
		}
		if len(page.Events) < pageLimit || page.NextAfter == nil {
			return total, nil
		}
		if cursor != nil && *page.NextAfter <= *cursor {
			return total, nil
		}
	}
}

func (c *Companion) processEvent(event booking.Event) error {
	return c.store.Update(func(st *state.State) error {
		if st.Cursor != nil && event.Seq <= *st.Cursor {
			return nil
		}
		now := c.now()

		var body []byte
		for _, target := range c.cfg.Webhooks {
			if !kindAllowed(target.Events, event.Kind) {
				continue
			}
			if body == nil {
				var err error
				body, err = json.Marshal(event)
				if err != nil {
					return fmt.Errorf("encode event %d: %w", event.Seq, err)
				}
			}
			deliveryID := eventDeliveryID(event, target.ID)
			seen := false
			for _, existing := range st.Deliveries {
				if existing.ID == deliveryID {
					seen = true
					break
				}
			}
			if !seen {
				next := now
				st.Deliveries = append(st.Deliveries, state.Delivery{
					ID:              deliveryID,
					TargetID:        target.ID,
					EventSeq:        event.Seq,
					EventID:         event.ID,
					EventKind:       event.Kind,
					EventOccurredAt: event.OccurredAt,
					Body:            body,
					Status:          state.DeliveryPending,
					NextAttemptAt:   &next,
					CreatedAt:       now,
				})
			}
		}

		if payload, ok := event.BookingPayload(); ok {
			c.applyBookingEvent(st, event.Seq, payload, now)
		}

		seq := event.Seq
		st.Cursor = &seq
		return nil
	})
}

func (c *Companion) applyBookingEvent(st *state.State, seq int64, payload *booking.BookingPayload, now time.Time) {
	b := payload.Booking
	summary := bookingSummary(b)
	startsAt, endsAt, hasBounds := bookingBounds(b)

	switch b.Status {
	case "confirmed":
		c.cancelPendingReminders(st, b.ID)
		if !hasBounds {
			return
		}
		upsertBooking(st, state.Booking{
			ID:         b.ID,
			Status:     b.Status,
			StartsAt:   startsAt,
			EndsAt:     endsAt,
			Summary:    summary,
			UpdatedSeq: seq,
			UpdatedAt:  now,
		})
		for _, offset := range c.cfg.ReminderOffsets {
			due := startsAt.Add(-offset)
			if !due.After(now) {
				continue
			}
			dueCopy := due
			st.Reminders = append(st.Reminders, state.Reminder{
				ID:            fmt.Sprintf("%s-%d-%d", b.ID, int64(offset.Seconds()), seq),
				BookingID:     b.ID,
				OffsetSeconds: int64(offset.Seconds()),
				DueAt:         due,
				StartsAt:      startsAt,
				Summary:       summary,
				Status:        state.ReminderPending,
				NextAttemptAt: &dueCopy,
			})
		}
	default:
		c.cancelPendingReminders(st, b.ID)
		if !hasBounds {
			return
		}
		upsertBooking(st, state.Booking{
			ID:         b.ID,
			Status:     b.Status,
			StartsAt:   startsAt,
			EndsAt:     endsAt,
			Summary:    summary,
			UpdatedSeq: seq,
			UpdatedAt:  now,
		})
	}
}

func (c *Companion) cancelPendingReminders(st *state.State, bookingID string) {
	for i := range st.Reminders {
		reminder := &st.Reminders[i]
		if reminder.BookingID == bookingID && reminder.Status == state.ReminderPending {
			reminder.Status = state.ReminderCancelled
			reminder.NextAttemptAt = nil
		}
	}
}

func upsertBooking(st *state.State, booking state.Booking) {
	for i := range st.Bookings {
		if st.Bookings[i].ID == booking.ID {
			st.Bookings[i] = booking
			return
		}
	}
	st.Bookings = append(st.Bookings, booking)
}

func bookingBounds(b booking.Booking) (time.Time, time.Time, bool) {
	if len(b.Allocations) == 0 {
		return time.Time{}, time.Time{}, false
	}
	start := b.Allocations[0].StartsAt
	end := b.Allocations[0].EndsAt
	for _, allocation := range b.Allocations[1:] {
		if allocation.StartsAt.Before(start) {
			start = allocation.StartsAt
		}
		if allocation.EndsAt.After(end) {
			end = allocation.EndsAt
		}
	}
	if !end.After(start) {
		return time.Time{}, time.Time{}, false
	}
	return start, end, true
}

func bookingSummary(b booking.Booking) string {
	var metadata map[string]any
	if len(b.Metadata) > 0 && json.Unmarshal(b.Metadata, &metadata) == nil {
		for _, key := range []string{"service", "title", "name"} {
			if value, ok := metadata[key].(string); ok && strings.TrimSpace(value) != "" {
				return strings.TrimSpace(value)
			}
		}
	}
	return "Booking " + shortID(b.ID)
}

func shortID(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

// eventDeliveryID returns the state key for one event/target pair. The legacy single target
// keeps the historical "<event id>" key; multi-target setups use "<target id>:<event id>".
func eventDeliveryID(event booking.Event, targetID string) string {
	base := event.ID
	if base == "" {
		base = fmt.Sprintf("seq-%d", event.Seq)
	}
	if targetID == "" {
		return base
	}
	return targetID + ":" + base
}

// forEachConcurrent runs fn(0..n-1) on up to DeliveryWorkers goroutines and waits for all of them.
func (c *Companion) forEachConcurrent(n int, fn func(int)) {
	if n <= 0 {
		return
	}
	workers := c.cfg.DeliveryWorkers
	if workers < 1 {
		workers = 1
	}
	if workers > n {
		workers = n
	}
	if workers == 1 {
		for i := 0; i < n; i++ {
			fn(i)
		}
		return
	}
	jobs := make(chan int)
	var wg sync.WaitGroup
	wg.Add(workers)
	for w := 0; w < workers; w++ {
		go func() {
			defer wg.Done()
			for i := range jobs {
				fn(i)
			}
		}()
	}
	for i := 0; i < n; i++ {
		jobs <- i
	}
	close(jobs)
	wg.Wait()
}

// DispatchWebhooks attempts every pending delivery that is due at the current clock time,
// using up to Config.DeliveryWorkers concurrent workers.
func (c *Companion) DispatchWebhooks(ctx context.Context) {
	if len(c.cfg.Webhooks) == 0 {
		return
	}
	now := c.now()
	snapshot := c.store.Snapshot()
	due := make([]state.Delivery, 0, len(snapshot.Deliveries))
	for _, delivery := range snapshot.Deliveries {
		if delivery.Status != state.DeliveryPending {
			continue
		}
		if delivery.NextAttemptAt != nil && delivery.NextAttemptAt.After(now) {
			continue
		}
		due = append(due, delivery)
	}
	targets := make(map[string]WebhookTarget, len(c.cfg.Webhooks))
	for _, target := range c.cfg.Webhooks {
		targets[target.ID] = target
	}
	c.forEachConcurrent(len(due), func(i int) {
		target, found := targets[due[i].TargetID]
		c.deliverWebhook(ctx, due[i], target, found)
	})
}

func (c *Companion) deliverWebhook(ctx context.Context, delivery state.Delivery, target WebhookTarget, targetFound bool) {
	if !targetFound {
		attemptNow := c.now()
		reason := fmt.Sprintf("webhook target %q is no longer configured", delivery.TargetID)
		updateErr := c.store.Update(func(st *state.State) error {
			for i := range st.Deliveries {
				item := &st.Deliveries[i]
				if item.ID != delivery.ID || item.Status != state.DeliveryPending {
					continue
				}
				item.Attempts++
				item.LastAttemptAt = &attemptNow
				item.NextAttemptAt = nil
				item.Status = state.DeliveryDLQ
				item.LastError = reason
				break
			}
			return nil
		})
		if updateErr != nil {
			c.logger.Error("persist removed webhook target", "delivery_id", delivery.ID, "error", updateErr)
		}
		c.webhookFailures.Add(1)
		c.webhookDLQ.Add(1)
		c.logger.Warn("webhook delivery moved to DLQ", "delivery_id", delivery.ID, "target", delivery.TargetID, "reason", reason)
		return
	}
	headers := map[string]string{
		"X-Booking-Event":     delivery.EventKind,
		"X-Booking-Delivery":  delivery.ID,
		"X-Booking-Event-Seq": strconv.FormatInt(delivery.EventSeq, 10),
		"X-Booking-Signature": SignMany(target.Secrets, delivery.Body),
	}
	if delivery.EventID != "" {
		headers["X-Booking-Event-ID"] = delivery.EventID
	}
	if target.ID != "" {
		headers["X-Booking-Target"] = target.ID
	}
	started := time.Now()
	statusCode, sendErr := c.poster.Post(ctx, target.URL, delivery.Body, headers)
	c.webhookLatency.Observe(time.Since(started))
	attemptNow := c.now()
	movedToDLQ := false
	updateErr := c.store.Update(func(st *state.State) error {
		for i := range st.Deliveries {
			item := &st.Deliveries[i]
			if item.ID != delivery.ID || item.Status != state.DeliveryPending {
				continue
			}
			item.Attempts++
			item.LastAttemptAt = &attemptNow
			item.LastStatusCode = statusCode
			if sendErr == nil && statusCode >= 200 && statusCode < 300 {
				item.Status = state.DeliveryDelivered
				item.DeliveredAt = &attemptNow
				item.NextAttemptAt = nil
				item.LastError = ""
			} else {
				if sendErr != nil {
					item.LastError = sendErr.Error()
				} else {
					item.LastError = fmt.Sprintf("unexpected HTTP status %d", statusCode)
				}
				if item.Attempts >= c.cfg.MaxAttempts {
					item.Status = state.DeliveryDLQ
					item.NextAttemptAt = nil
					movedToDLQ = true
				} else {
					next := attemptNow.Add(Backoff(c.cfg.RetryBase, item.Attempts, c.cfg.MaxBackoff))
					item.NextAttemptAt = &next
				}
			}
			break
		}
		return nil
	})
	if updateErr != nil {
		c.logger.Error("persist webhook result", "delivery_id", delivery.ID, "error", updateErr)
	}
	if sendErr != nil || statusCode < 200 || statusCode >= 300 {
		c.webhookFailures.Add(1)
		if movedToDLQ {
			c.webhookDLQ.Add(1)
		}
		c.logger.Warn("webhook delivery failed",
			"delivery_id", delivery.ID,
			"event", delivery.EventKind,
			"status_code", statusCode,
			"error", errorText(sendErr, statusCode),
		)
	} else {
		c.webhookDelivered.Add(1)
		c.logger.Info("webhook delivered", "delivery_id", delivery.ID, "event", delivery.EventKind)
	}
}

// DispatchReminders emits every pending reminder that is due. With ReminderURL configured it
// posts a signed JSON payload to it; otherwise it logs the reminder.
func (c *Companion) DispatchReminders(ctx context.Context) {
	now := c.now()
	snapshot := c.store.Snapshot()
	due := make([]state.Reminder, 0, len(snapshot.Reminders))
	for _, reminder := range snapshot.Reminders {
		if reminder.Status != state.ReminderPending {
			continue
		}
		at := reminder.DueAt
		if reminder.NextAttemptAt != nil {
			at = *reminder.NextAttemptAt
		}
		if at.After(now) {
			continue
		}
		due = append(due, reminder)
	}
	c.forEachConcurrent(len(due), func(i int) { c.deliverReminder(ctx, due[i]) })
}

func (c *Companion) deliverReminder(ctx context.Context, reminder state.Reminder) {
	statusCode := 0
	var sendErr error
	started := time.Now()
	if c.cfg.ReminderURL != "" {
		payload := map[string]any{
			"type":           "reminder.due",
			"reminder_id":    reminder.ID,
			"booking_id":     reminder.BookingID,
			"offset_seconds": reminder.OffsetSeconds,
			"due_at":         reminder.DueAt,
			"starts_at":      reminder.StartsAt,
			"summary":        reminder.Summary,
		}
		body, err := json.Marshal(payload)
		if err != nil {
			sendErr = err
		} else {
			headers := map[string]string{
				"X-Booking-Reminder":  reminder.ID,
				"X-Booking-Signature": SignMany(c.cfg.ReminderSecrets, body),
			}
			statusCode, sendErr = c.poster.Post(ctx, c.cfg.ReminderURL, body, headers)
		}
	} else {
		c.logger.Info("reminder due",
			"reminder_id", reminder.ID,
			"booking_id", reminder.BookingID,
			"starts_at", reminder.StartsAt.Format(time.RFC3339),
			"summary", reminder.Summary,
		)
	}
	c.reminderLatency.Observe(time.Since(started))

	attemptNow := c.now()
	updateErr := c.store.Update(func(st *state.State) error {
		for i := range st.Reminders {
			item := &st.Reminders[i]
			if item.ID != reminder.ID || item.Status != state.ReminderPending {
				continue
			}
			item.Attempts++
			if sendErr == nil && (c.cfg.ReminderURL == "" || (statusCode >= 200 && statusCode < 300)) {
				item.Status = state.ReminderSent
				item.SentAt = &attemptNow
				item.NextAttemptAt = nil
				item.LastError = ""
			} else {
				if sendErr != nil {
					item.LastError = sendErr.Error()
				} else {
					item.LastError = fmt.Sprintf("unexpected HTTP status %d", statusCode)
				}
				if item.Attempts >= c.cfg.MaxAttempts {
					item.Status = state.ReminderFailed
					item.NextAttemptAt = nil
				} else {
					next := attemptNow.Add(Backoff(c.cfg.RetryBase, item.Attempts, c.cfg.MaxBackoff))
					item.NextAttemptAt = &next
				}
			}
			break
		}
		return nil
	})
	if updateErr != nil {
		c.logger.Error("persist reminder result", "reminder_id", reminder.ID, "error", updateErr)
	}
	if sendErr != nil || (c.cfg.ReminderURL != "" && (statusCode < 200 || statusCode >= 300)) {
		c.reminderFailures.Add(1)
		c.logger.Warn("reminder delivery failed",
			"reminder_id", reminder.ID,
			"status_code", statusCode,
			"error", errorText(sendErr, statusCode),
		)
	} else {
		c.remindersSent.Add(1)
	}
}

// RetryDeadLetter moves a DLQ delivery back to pending with a fresh attempt budget.
func (c *Companion) RetryDeadLetter(id string) (state.Delivery, error) {
	var updated state.Delivery
	err := c.store.Update(func(st *state.State) error {
		for i := range st.Deliveries {
			item := &st.Deliveries[i]
			if item.ID != id {
				continue
			}
			if item.Status != state.DeliveryDLQ {
				return ErrNotInDLQ
			}
			now := c.now()
			item.Status = state.DeliveryPending
			item.Attempts = 0
			item.NextAttemptAt = &now
			item.LastAttemptAt = nil
			item.DeliveredAt = nil
			item.LastStatusCode = 0
			item.LastError = ""
			updated = *item
			return nil
		}
		return ErrNotFound
	})
	return updated, err
}

// Calendar renders the confirmed-booking projection as an iCalendar feed.
func (c *Companion) Calendar(now time.Time) string {
	snapshot := c.store.Snapshot()
	events := make([]ical.Event, 0, len(snapshot.Bookings))
	for _, b := range snapshot.Bookings {
		if b.Status != "confirmed" {
			continue
		}
		events = append(events, ical.Event{
			UID:         b.ID + "@booking-kit",
			Summary:     b.Summary,
			Description: fmt.Sprintf("Booking %s", b.ID),
			Start:       b.StartsAt,
			End:         b.EndsAt,
		})
	}
	return ical.Render(events, now, "booking-kit bookings")
}

// Backoff returns base * 2^(attempts-1), capped at max.
func Backoff(base time.Duration, attempts int, max time.Duration) time.Duration {
	if base <= 0 {
		base = time.Second
	}
	if attempts < 1 {
		attempts = 1
	}
	delay := base
	for i := 1; i < attempts; i++ {
		if max > 0 && delay >= max/2 {
			delay = max
			break
		}
		delay *= 2
	}
	if max > 0 && delay > max {
		delay = max
	}
	return delay
}

func errorText(err error, statusCode int) string {
	if err != nil {
		return err.Error()
	}
	if statusCode != 0 {
		return fmt.Sprintf("unexpected HTTP status %d", statusCode)
	}
	return "unknown error"
}
