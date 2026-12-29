package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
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

func TestParseSecrets(t *testing.T) {
	got := parseSecrets(" new-secret , old-secret,new-secret ,, ")
	want := []string{"new-secret", "old-secret"}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("parseSecrets = %#v, want %#v", got, want)
	}
	if empty := parseSecrets(" , "); len(empty) != 0 {
		t.Fatalf("parseSecrets(blank) = %#v, want empty", empty)
	}
}

func TestParseEventFilters(t *testing.T) {
	got, err := parseEventFilters(" booking.created, hold.* , booking.created ")
	if err != nil {
		t.Fatalf("parseEventFilters: %v", err)
	}
	if len(got) != 2 || got[0] != "booking.created" || got[1] != "hold.*" {
		t.Fatalf("parseEventFilters = %#v", got)
	}
	if none, err := parseEventFilters("  "); err != nil || len(none) != 0 {
		t.Fatalf("parseEventFilters(blank) = %#v, %v", none, err)
	}
	for _, raw := range []string{"bad kind", "booking.*.created", "book*ing", "a*b"} {
		if _, err := parseEventFilters(raw); err == nil {
			t.Errorf("parseEventFilters(%q) should fail", raw)
		}
	}
}

func TestLoadWebhookTargets(t *testing.T) {
	if targets, err := loadWebhookTargets("", ""); err != nil || targets != nil {
		t.Fatalf("empty config = %v, %v; want nil, nil", targets, err)
	}
	inline := `[{"id":"crm","url":"https://crm.example/hook","secret":"s"}]`
	targets, err := loadWebhookTargets("", inline)
	if err != nil || len(targets) != 1 || targets[0].ID != "crm" {
		t.Fatalf("inline targets = %+v, %v", targets, err)
	}
	file := filepath.Join(t.TempDir(), "targets.json")
	if err := os.WriteFile(file, []byte(`{"targets":[{"id":"ops","url":"https://ops.example/hook","secret":"s"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	targets, err = loadWebhookTargets(file, "")
	if err != nil || len(targets) != 1 || targets[0].ID != "ops" {
		t.Fatalf("file targets = %+v, %v", targets, err)
	}
	if _, err := loadWebhookTargets(file, inline); err == nil {
		t.Fatal("setting both file and inline targets should fail")
	}
	if _, err := loadWebhookTargets(filepath.Join(t.TempDir(), "missing.json"), ""); err == nil {
		t.Fatal("missing file should fail")
	}
	if _, err := loadWebhookTargets("", `[{"id":"x"}]`); err == nil {
		t.Fatal("invalid inline targets should fail")
	}
}

func TestOpenStateBackendSelection(t *testing.T) {
	store, err := openStateBackend("json", "")
	if err != nil {
		t.Fatalf("open json backend: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if _, err := openStateBackend("bogus", ""); err == nil {
		t.Fatal("unknown backend should fail")
	}
}

func TestNewLogger(t *testing.T) {
	var text bytes.Buffer
	logger, err := newLogger("text", &text)
	if err != nil {
		t.Fatalf("text logger: %v", err)
	}
	logger.Info("hello", "answer", 42)
	if !strings.Contains(text.String(), "msg=hello") || !strings.Contains(text.String(), "answer=42") {
		t.Fatalf("text log = %q", text.String())
	}

	var jsonOut bytes.Buffer
	logger, err = newLogger("JSON", &jsonOut)
	if err != nil {
		t.Fatalf("json logger: %v", err)
	}
	logger.Info("hello", "answer", 42)
	var decoded map[string]any
	if err := json.Unmarshal(jsonOut.Bytes(), &decoded); err != nil {
		t.Fatalf("json log is not valid JSON: %v (%q)", err, jsonOut.String())
	}
	if decoded["msg"] != "hello" || decoded["answer"] != float64(42) {
		t.Fatalf("json log = %v", decoded)
	}
	if _, err := newLogger("xml", &text); err == nil {
		t.Fatal("unknown log format should fail")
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
