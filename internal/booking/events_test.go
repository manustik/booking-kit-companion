package booking

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestClientListEvents(t *testing.T) {
	var gotPath, gotQuery, gotAuth string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotQuery = r.URL.RawQuery
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"events": [{
				"seq": 5,
				"id": "0198c3b0-0000-7000-8000-000000000005",
				"tenant_id": "00000000-0000-4000-8000-0000000000de",
				"kind": "booking.created",
				"booking_id": "0198c3c4-0000-7000-8000-000000000001",
				"occurred_at": "2026-07-14T06:00:00Z",
				"payload": {"source":"hold","booking":{"id":"0198c3c4-0000-7000-8000-000000000001","status":"confirmed"}}
			}],
			"next_after": 5
		}`))
	}))
	defer server.Close()

	client, err := NewClient(server.URL+"/base/", "test-api-key")
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	after := int64(4)
	page, err := client.ListEvents(context.Background(), &after, 2)
	if err != nil {
		t.Fatalf("ListEvents: %v", err)
	}
	if gotPath != "/base/v1/events" {
		t.Errorf("path = %q", gotPath)
	}
	if gotQuery != "after=4&limit=2" {
		t.Errorf("query = %q", gotQuery)
	}
	if gotAuth != "Bearer test-api-key" {
		t.Errorf("authorization header = %q", gotAuth)
	}
	if len(page.Events) != 1 || page.Events[0].Seq != 5 || page.Events[0].Kind != "booking.created" {
		t.Fatalf("unexpected page: %+v", page)
	}
	if page.NextAfter == nil || *page.NextAfter != 5 {
		t.Fatalf("next_after = %v", page.NextAfter)
	}
	if page.Events[0].BookingID == nil || *page.Events[0].BookingID != "0198c3c4-0000-7000-8000-000000000001" {
		t.Errorf("booking id not parsed: %+v", page.Events[0].BookingID)
	}
	payload, ok := page.Events[0].BookingPayload()
	if !ok || payload.Booking.ID != "0198c3c4-0000-7000-8000-000000000001" {
		t.Fatalf("BookingPayload = %+v, %v", payload, ok)
	}
}

func TestClientListEventsProblem(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"type":"https://booking-kit.dev/problems/unauthorized","title":"Unauthorized","status":401,"code":"unauthorized","detail":"invalid API key"}`))
	}))
	defer server.Close()

	client, err := NewClient(server.URL, "super-secret-api-key")
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	_, err = client.ListEvents(context.Background(), nil, 100)
	if err == nil {
		t.Fatal("expected an error")
	}
	if !strings.Contains(err.Error(), "401") || !strings.Contains(err.Error(), "unauthorized") || !strings.Contains(err.Error(), "invalid API key") {
		t.Fatalf("unexpected error: %v", err)
	}
	if strings.Contains(err.Error(), "super-secret-api-key") {
		t.Fatalf("error leaked the API key: %v", err)
	}
}

func TestNewClientRejectsInvalidURL(t *testing.T) {
	if _, err := NewClient("not-a-url", "key"); err == nil {
		t.Fatal("expected invalid URL error")
	}
}

func TestHoldEventHasNoBookingPayload(t *testing.T) {
	event := Event{
		Kind:    "hold.created",
		Payload: json.RawMessage(`{"hold":{"id":"hold-1"}}`),
	}
	if payload, ok := event.BookingPayload(); ok || payload != nil {
		t.Fatalf("hold.created should not decode as booking payload: %+v", payload)
	}
}

func TestBookingPayloadRequiresBookingID(t *testing.T) {
	event := Event{
		Kind:    "booking.created",
		Payload: json.RawMessage(`{"booking":{"status":"confirmed"}}`),
	}
	if _, ok := event.BookingPayload(); ok {
		t.Fatal("payload without booking.id should not decode")
	}
}
