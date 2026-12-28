package main

import (
	"testing"
	"time"
)

func TestParseOffsets(t *testing.T) {
	offsets, err := parseOffsets(" 24h, 1h,24h , 15m ")
	if err != nil {
		t.Fatalf("parseOffsets: %v", err)
	}
	want := []time.Duration{24 * time.Hour, time.Hour, 15 * time.Minute}
	if len(offsets) != len(want) {
		t.Fatalf("offsets = %v, want %v", offsets, want)
	}
	for i := range want {
		if offsets[i] != want[i] {
			t.Errorf("offsets[%d] = %v, want %v", i, offsets[i], want[i])
		}
	}
}

func TestParseOffsetsRejectsInvalid(t *testing.T) {
	for _, raw := range []string{"", "  ", "24h,bad", "0s", "-1h"} {
		if _, err := parseOffsets(raw); err == nil {
			t.Errorf("parseOffsets(%q) should fail", raw)
		}
	}
}

func TestEnvFallbacks(t *testing.T) {
	t.Setenv("TEST_COMPANION_DURATION", "2m")
	if got := envDuration("TEST_COMPANION_DURATION", time.Hour); got != 2*time.Minute {
		t.Errorf("envDuration = %v", got)
	}
	t.Setenv("TEST_COMPANION_DURATION", "invalid")
	if got := envDuration("TEST_COMPANION_DURATION", time.Hour); got != time.Hour {
		t.Errorf("invalid envDuration fallback = %v", got)
	}
	t.Setenv("TEST_COMPANION_INT", "7")
	if got := envInt("TEST_COMPANION_INT", 5); got != 7 {
		t.Errorf("envInt = %d", got)
	}
	t.Setenv("TEST_COMPANION_INT", "bad")
	if got := envInt("TEST_COMPANION_INT", 5); got != 5 {
		t.Errorf("invalid envInt fallback = %d", got)
	}
	if got := envOr("TEST_COMPANION_MISSING", "fallback"); got != "fallback" {
		t.Errorf("envOr fallback = %q", got)
	}
}
