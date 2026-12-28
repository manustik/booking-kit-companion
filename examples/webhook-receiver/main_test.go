package main

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func testReceiver() http.Handler {
	rec := &receiver{
		webhookSecret:  "webhook-secret",
		reminderSecret: "reminder-secret",
		logger:         slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	return rec.handler()
}

func signature(secret string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func TestHealthz(t *testing.T) {
	response := httptest.NewRecorder()
	testReceiver().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"status":"ok"`) {
		t.Fatalf("healthz = %d %s", response.Code, response.Body.String())
	}
}

func TestEventsSignatureAndPayload(t *testing.T) {
	body := []byte(`{"seq":7,"id":"evt-7","kind":"booking.created","payload":{}}`)
	valid := func() *http.Request {
		request := httptest.NewRequest(http.MethodPost, "/events", bytes.NewReader(body))
		request.Header.Set("X-Booking-Signature", signature("webhook-secret", body))
		request.Header.Set("X-Booking-Delivery", "evt-7")
		return request
	}

	response := httptest.NewRecorder()
	testReceiver().ServeHTTP(response, valid())
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"ok":true`) {
		t.Fatalf("valid event = %d %s", response.Code, response.Body.String())
	}

	invalid := httptest.NewRequest(http.MethodPost, "/events", bytes.NewReader(body))
	invalid.Header.Set("X-Booking-Signature", signature("wrong-secret", body))
	response = httptest.NewRecorder()
	testReceiver().ServeHTTP(response, invalid)
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("invalid event signature = %d", response.Code)
	}

	noSignature := httptest.NewRequest(http.MethodPost, "/events", bytes.NewReader(body))
	response = httptest.NewRecorder()
	testReceiver().ServeHTTP(response, noSignature)
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("missing event signature = %d", response.Code)
	}

	signedBadPayload := []byte(`{"nope":true}`)
	bad := httptest.NewRequest(http.MethodPost, "/events", bytes.NewReader(signedBadPayload))
	bad.Header.Set("X-Booking-Signature", signature("webhook-secret", signedBadPayload))
	response = httptest.NewRecorder()
	testReceiver().ServeHTTP(response, bad)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("bad event payload = %d", response.Code)
	}
}

func TestRemindersSignatureAndPayload(t *testing.T) {
	body := []byte(`{"type":"reminder.due","reminder_id":"r-1","booking_id":"b-1","summary":"Haircut"}`)
	valid := func() *http.Request {
		request := httptest.NewRequest(http.MethodPost, "/reminders", bytes.NewReader(body))
		request.Header.Set("X-Booking-Signature", signature("reminder-secret", body))
		return request
	}
	response := httptest.NewRecorder()
	testReceiver().ServeHTTP(response, valid())
	if response.Code != http.StatusOK {
		t.Fatalf("valid reminder = %d %s", response.Code, response.Body.String())
	}

	invalid := httptest.NewRequest(http.MethodPost, "/reminders", bytes.NewReader(body))
	invalid.Header.Set("X-Booking-Signature", signature("webhook-secret", body))
	response = httptest.NewRecorder()
	testReceiver().ServeHTTP(response, invalid)
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("invalid reminder signature = %d", response.Code)
	}
}

func TestSignatureRotationListAccepted(t *testing.T) {
	body := []byte(`{"seq":8,"id":"evt-8","kind":"booking.created","payload":{}}`)
	rotated := signature("new-secret", body) + "," + signature("webhook-secret", body)

	// The receiver still holds the old secret: the second signature must verify.
	request := httptest.NewRequest(http.MethodPost, "/events", bytes.NewReader(body))
	request.Header.Set("X-Booking-Signature", rotated)
	response := httptest.NewRecorder()
	testReceiver().ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("rotated signature = %d %s", response.Code, response.Body.String())
	}

	// Whitespace around comma-separated values is tolerated.
	spaced := signature("other", body) + ", " + signature("webhook-secret", body)
	if !verifySignature("webhook-secret", spaced, body) {
		t.Fatal("spaced rotated signature should verify")
	}
	if verifySignature("webhook-secret", signature("new-secret", body)+","+signature("other", body), body) {
		t.Fatal("signature list without a matching secret must not verify")
	}
}

func TestEmptySecretRejects(t *testing.T) {
	rec := &receiver{logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	body := []byte(`{"seq":1,"kind":"booking.created"}`)
	request := httptest.NewRequest(http.MethodPost, "/events", bytes.NewReader(body))
	request.Header.Set("X-Booking-Signature", signature("", body))
	response := httptest.NewRecorder()
	rec.handler().ServeHTTP(response, request)
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("empty secret status = %d", response.Code)
	}
}

func TestBodyLimit(t *testing.T) {
	body := bytes.Repeat([]byte("a"), maxBodyBytes+1)
	request := httptest.NewRequest(http.MethodPost, "/events", bytes.NewReader(body))
	request.Header.Set("X-Booking-Signature", "sha256=00")
	response := httptest.NewRecorder()
	testReceiver().ServeHTTP(response, request)
	if response.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized body status = %d", response.Code)
	}
}
