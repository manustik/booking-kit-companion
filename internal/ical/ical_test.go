package ical

import (
	"strings"
	"testing"
	"time"
)

func TestRenderEscapesSortsAndFolds(t *testing.T) {
	now := time.Date(2026, 7, 14, 6, 0, 0, 0, time.UTC)
	startA := time.Date(2026, 7, 15, 9, 0, 0, 0, time.UTC)
	startB := time.Date(2026, 7, 16, 10, 30, 0, 0, time.UTC)
	longSummary := "Corte de pelo, lavado; secado — edición especial con un nombre muy largo que supera claramente los setenta y cinco octetos de RFC 5545"

	out := Render([]Event{
		{
			UID:         "booking-b",
			Summary:     longSummary,
			Description: "Line 1\nLine 2; with, commas\\and backslash",
			Location:    "Calle Falsa 123",
			Start:       startB,
			End:         startB.Add(45 * time.Minute),
		},
		{
			UID:     "booking-a",
			Summary: "Haircut",
			Start:   startA,
			End:     startA.Add(45 * time.Minute),
		},
	}, now, "booking-kit bookings")

	rawLines := strings.Split(out, "\r\n")
	for _, line := range rawLines {
		if len(line) > 75 {
			t.Errorf("physical line exceeds 75 octets (%d): %q", len(line), line)
		}
	}
	if strings.Count(out, "\n") != strings.Count(out, "\r\n") {
		t.Fatal("every LF must be part of CRLF")
	}
	if !strings.HasPrefix(out, "BEGIN:VCALENDAR\r\n") || !strings.HasSuffix(out, "END:VCALENDAR\r\n") {
		t.Fatalf("unexpected calendar framing:\n%s", out)
	}

	unfolded := unfold(out)
	if strings.Index(unfolded, "UID:booking-a") > strings.Index(unfolded, "UID:booking-b") {
		t.Error("events should be sorted by start time")
	}
	for _, want := range []string{
		"PRODID:-//booking-kit-companion//EN",
		"X-WR-CALNAME:booking-kit bookings",
		"UID:booking-a",
		"DTSTAMP:20260714T060000Z",
		"DTSTART:20260715T090000Z",
		"DTEND:20260716T111500Z",
		"SUMMARY:Haircut",
		"SUMMARY:" + escape(longSummary),
		`DESCRIPTION:Line 1\nLine 2\; with\, commas\\and backslash`,
		"LOCATION:Calle Falsa 123",
		"STATUS:CONFIRMED",
	} {
		if !strings.Contains(unfolded, want) {
			t.Errorf("missing %q in unfolded calendar:\n%s", want, unfolded)
		}
	}
}

func TestRenderEmptyCalendar(t *testing.T) {
	out := Render(nil, time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), "")
	if !strings.HasPrefix(out, "BEGIN:VCALENDAR\r\n") {
		t.Fatalf("missing header: %q", out)
	}
	if strings.Contains(out, "X-WR-CALNAME") || strings.Contains(out, "BEGIN:VEVENT") {
		t.Fatalf("empty calendar has unexpected content: %q", out)
	}
}

func unfold(value string) string {
	value = strings.ReplaceAll(value, "\r\n ", "")
	return strings.ReplaceAll(value, "\r\n", "\n")
}
