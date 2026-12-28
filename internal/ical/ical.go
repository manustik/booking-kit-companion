// Package ical renders confirmed bookings as an RFC 5545 calendar feed.
package ical

import (
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

// Event is one VEVENT to render.
type Event struct {
	UID         string
	Summary     string
	Description string
	Location    string
	Start       time.Time
	End         time.Time
}

const timeLayout = "20060102T150405Z"

// Render builds a complete VCALENDAR with CRLF line endings and RFC 5545 escaping/folding.
func Render(events []Event, now time.Time, calendarName string) string {
	sorted := append([]Event(nil), events...)
	sort.SliceStable(sorted, func(i, j int) bool {
		if !sorted[i].Start.Equal(sorted[j].Start) {
			return sorted[i].Start.Before(sorted[j].Start)
		}
		return sorted[i].UID < sorted[j].UID
	})

	lines := []string{
		"BEGIN:VCALENDAR",
		"VERSION:2.0",
		"PRODID:-//booking-kit-companion//EN",
		"CALSCALE:GREGORIAN",
		"METHOD:PUBLISH",
	}
	if calendarName != "" {
		lines = append(lines, "X-WR-CALNAME:"+escape(calendarName))
	}
	stamp := now.UTC().Format(timeLayout)
	for _, event := range sorted {
		lines = append(lines,
			"BEGIN:VEVENT",
			"UID:"+escape(event.UID),
			"DTSTAMP:"+stamp,
			"DTSTART:"+event.Start.UTC().Format(timeLayout),
			"DTEND:"+event.End.UTC().Format(timeLayout),
			"SUMMARY:"+escape(event.Summary),
		)
		if event.Description != "" {
			lines = append(lines, "DESCRIPTION:"+escape(event.Description))
		}
		if event.Location != "" {
			lines = append(lines, "LOCATION:"+escape(event.Location))
		}
		lines = append(lines, "STATUS:CONFIRMED", "END:VEVENT")
	}
	lines = append(lines, "END:VCALENDAR")

	var out []string
	for _, line := range lines {
		out = append(out, foldLine(line)...)
	}
	return strings.Join(out, "\r\n") + "\r\n"
}

func escape(value string) string {
	replacer := strings.NewReplacer(
		`\`, `\\`,
		`;`, `\;`,
		`,`, `\,`,
		"\r\n", `\n`,
		"\n", `\n`,
		"\r", `\n`,
	)
	return replacer.Replace(value)
}

// foldLine splits a content line into chunks of at most 75 octets, never cutting a UTF-8 rune.
func foldLine(line string) []string {
	if len(line) <= 75 {
		return []string{line}
	}
	var out []string
	first := true
	for len(line) > 0 {
		limit := 75
		if !first {
			limit = 74 // one octet is used by the leading space of continuation lines
		}
		if len(line) <= limit {
			if first {
				out = append(out, line)
			} else {
				out = append(out, " "+line)
			}
			break
		}
		cut := limit
		for cut > 0 && !utf8.RuneStart(line[cut]) {
			cut--
		}
		if cut == 0 {
			cut = limit
		}
		if first {
			out = append(out, line[:cut])
			first = false
		} else {
			out = append(out, " "+line[:cut])
		}
		line = line[cut:]
	}
	return out
}
