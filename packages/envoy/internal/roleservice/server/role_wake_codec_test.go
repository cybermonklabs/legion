package server

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/rolelease"
)

func TestRoleWakeUsesListenerReportContract(t *testing.T) {
	t.Parallel()
	record := rolelease.SendRecord{
		Role:        "INFRA.legion-infra-infra-12-implementer",
		Project:     "INFRA",
		CreatedAt:   time.Date(2026, 11, 2, 9, 0, 0, 123000000, time.UTC),
		WakePending: true,
		WakeID:      "5555555566666666777777778888888a",
	}
	subject, body, err := roleWake(t.Context(), record)
	if err != nil {
		t.Fatal(err)
	}
	if subject != "notifications.legion.wake" {
		t.Fatalf("wake subject = %q, want notifications.legion.wake", subject)
	}
	var envelope contracts.Envelope
	if err := json.Unmarshal(body, &envelope); err != nil {
		t.Fatalf("decode the produced envelope: %v", err)
	}
	if envelope.Topic != subject {
		t.Fatalf("envelope topic = %q, want its publication subject %q", envelope.Topic, subject)
	}
	if envelope.EventID != record.WakeID {
		t.Fatalf("wake event id = %q, want the recorded wake id %q", envelope.EventID, record.WakeID)
	}
	var report struct {
		Kind string `json:"kind"`
		Role string `json:"role"`
		At   int64  `json:"at"`
		Kept bool   `json:"kept"`
	}
	if err := json.Unmarshal([]byte(envelope.Payload), &report); err != nil {
		t.Fatalf("decode the produced wake report: %v", err)
	}
	if report.Kind != "role_message" || report.Role != record.Role || report.At != record.CreatedAt.UnixMilli() || !report.Kept {
		t.Fatalf("wake report = %+v, want a kept role_message for %s at %d", report, record.Role, record.CreatedAt.UnixMilli())
	}
}
