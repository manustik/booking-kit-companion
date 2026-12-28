package companion

import (
	"fmt"
	"strings"

	"github.com/manustik/booking-kit-companion/internal/state"
)

// Metrics renders process counters and state gauges in Prometheus text exposition format.
func (c *Companion) Metrics() string {
	snapshot := c.store.Snapshot()
	var cursor int64
	if snapshot.Cursor != nil {
		cursor = *snapshot.Cursor
	}
	confirmed := 0
	for _, booking := range snapshot.Bookings {
		if booking.Status == "confirmed" {
			confirmed++
		}
	}
	counts := map[string]int{}
	for _, reminder := range snapshot.Reminders {
		counts["reminders_"+reminder.Status]++
	}
	for _, delivery := range snapshot.Deliveries {
		counts["deliveries_"+delivery.Status]++
	}

	var out strings.Builder
	writeMetric := func(name, help, kind string, value int64) {
		fmt.Fprintf(&out, "# HELP %s %s\n", name, help)
		fmt.Fprintf(&out, "# TYPE %s %s\n", name, kind)
		fmt.Fprintf(&out, "%s %d\n", name, value)
	}
	writeMetric("booking_companion_events_processed_total", "Outbox events applied to the local state.", "counter", c.eventsProcessed.Load())
	writeMetric("booking_companion_sync_errors_total", "Failed event-feed polls.", "counter", c.syncErrors.Load())
	writeMetric("booking_companion_webhook_delivered_total", "Webhook deliveries that returned 2xx.", "counter", c.webhookDelivered.Load())
	writeMetric("booking_companion_webhook_failures_total", "Webhook delivery attempts that failed.", "counter", c.webhookFailures.Load())
	writeMetric("booking_companion_webhook_dlq_total", "Webhook deliveries moved to the dead-letter queue.", "counter", c.webhookDLQ.Load())
	writeMetric("booking_companion_reminders_sent_total", "Reminders delivered (HTTP or log sink).", "counter", c.remindersSent.Load())
	writeMetric("booking_companion_reminder_failures_total", "Reminder delivery attempts that failed.", "counter", c.reminderFailures.Load())
	writeMetric("booking_companion_cursor_seq", "Last processed outbox sequence.", "gauge", cursor)
	writeMetric("booking_companion_bookings", "Known bookings.", "gauge", int64(len(snapshot.Bookings)))
	writeMetric("booking_companion_confirmed_bookings", "Known confirmed bookings.", "gauge", int64(confirmed))
	writeMetric("booking_companion_reminders_pending", "Pending reminders.", "gauge", int64(counts["reminders_"+state.ReminderPending]))
	writeMetric("booking_companion_reminders_sent", "Reminders marked sent.", "gauge", int64(counts["reminders_"+state.ReminderSent]))
	writeMetric("booking_companion_reminders_failed", "Reminders marked failed.", "gauge", int64(counts["reminders_"+state.ReminderFailed]))
	writeMetric("booking_companion_reminders_cancelled", "Reminders cancelled by reschedule/cancel.", "gauge", int64(counts["reminders_"+state.ReminderCancelled]))
	writeMetric("booking_companion_deliveries_pending", "Webhook deliveries pending.", "gauge", int64(counts["deliveries_"+state.DeliveryPending]))
	writeMetric("booking_companion_deliveries_delivered", "Webhook deliveries delivered.", "gauge", int64(counts["deliveries_"+state.DeliveryDelivered]))
	writeMetric("booking_companion_deliveries_dlq", "Webhook deliveries in the DLQ.", "gauge", int64(counts["deliveries_"+state.DeliveryDLQ]))
	c.webhookLatency.render(&out, "booking_companion_webhook_delivery_duration_seconds", "Webhook delivery attempt latency in seconds.")
	c.reminderLatency.render(&out, "booking_companion_reminder_delivery_duration_seconds", "Reminder delivery attempt latency in seconds.")
	c.syncLatency.render(&out, "booking_companion_sync_duration_seconds", "Event sync cycle latency in seconds.")
	return out.String()
}
