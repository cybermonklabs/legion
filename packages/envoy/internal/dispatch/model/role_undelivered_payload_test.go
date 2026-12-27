package model

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestARoleUndeliveredPayloadReadsAndWritesBothForms(t *testing.T) {
	path := filepath.Join("..", "..", "..", "..", "contracts", "fixtures", "dispatch-events", "role-undelivered.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var forms map[string]json.RawMessage
	if err := json.Unmarshal(raw, &forms); err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
	const role = "legion-acme-acme-7-planner"
	stoppedAt := time.Date(2026, 12, 29, 10, 1, 0, 0, time.UTC)
	want := map[string]RoleUndeliveredEventPayload{
		"kept_form": {
			EventID: 41, EventType: "comment.created", Role: role, Keeps: 3, Reason: RoleUndeliveredExpired,
			KeptAt:    time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC),
			DroppedAt: time.Date(2026, 12, 26, 13, 0, 0, 0, time.UTC),
		},
		"send_form": {
			EventID: 42, EventType: "comment.created", Role: role, Reason: "hold_expired",
			UndeliveredSend: &UndeliveredSend{
				Post:           &UndeliveredPost{Kind: "comment", ID: "5e0d2c1b-3a4f-4b6e-8d7c-9f8e7d6c5b4a", Attempt: 1},
				PublicationID:  "publication-42",
				FirstAttemptAt: new(time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)),
				StoppedAt:      stoppedAt,
			},
		},
		"notice_form": {
			EventID: 43, EventType: "issue.updated", Role: role, Reason: RoleUndeliveredExpired,
			UndeliveredSend: &UndeliveredSend{PublicationID: "publication-43", StoppedAt: stoppedAt, ReadState: "unknown"},
		},
	}
	if len(forms) != len(want) {
		t.Fatalf("%s holds %d forms, want %d", path, len(forms), len(want))
	}
	for name, record := range want {
		var read RoleUndeliveredEventPayload
		if err := json.Unmarshal(forms[name], &read); err != nil {
			t.Fatalf("decode the %s: %v", name, err)
		}
		if !reflect.DeepEqual(read, record) {
			t.Errorf("the %s reads as %+v, want %+v", name, read, record)
		}
		written, err := json.Marshal(record)
		if err != nil {
			t.Fatalf("encode the %s: %v", name, err)
		}
		var got, stored any
		if err := json.Unmarshal(written, &got); err != nil {
			t.Fatalf("decode the written %s: %v", name, err)
		}
		if err := json.Unmarshal(forms[name], &stored); err != nil {
			t.Fatalf("decode the stored %s: %v", name, err)
		}
		if !reflect.DeepEqual(got, stored) {
			t.Errorf("the %s is written as %s, want %s", name, written, forms[name])
		}
	}
}
