package session

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
)

func TestDecodeEntryReadsOnlyARecordBoundToItsKey(t *testing.T) {
	t.Parallel()
	updated := strconv.FormatInt(time.Now().UnixMilli(), 10)
	const info = `{"type":"io.nats.jetstream.api.v1.stream_info_response","config":{"name":"KV_envoy_sessions"},"created":"2026-11-21T00:00:00Z"}`
	for _, tc := range []struct {
		name      string
		value     string
		unbound   bool
		malformed bool
		machine   string
		key       string
		// told is the told resume point the entry decodes with (SessionEntry.ToldResumeGap).
		told *ToldResumePoint
	}{
		{name: "a record naming its key", value: `{"session_id":"ses_k","machine_id":"m","updated_at":` + updated + `,"projects":["PRIV"]}`, machine: "m", key: "ses_k"},
		{name: "a record naming its key and null projects", value: `{"session_id":"ses_k","machine_id":"m","updated_at":` + updated + `,"projects":null}`, machine: "m", key: "ses_k"},
		{name: "a record naming its key and the resume point whose gap was told", value: `{"session_id":"ses_k","machine_id":"m","updated_at":` + updated + `,"projects":[],"told_resume_gap":{"stream_id":"stream-s","seq":7}}`,
			machine: "m", key: "ses_k", told: &ToldResumePoint{StreamID: "stream-s", Seq: 7}},
		{name: "an older build's record naming no key", value: `{"machine_id":"m","updated_at":` + updated + `}`, machine: "m"},
		{name: "a stream info answer, which names no key", value: info},
		{name: "a record naming another key", value: `{"session_id":"ses_other","machine_id":"m","updated_at":` + updated + `,"projects":[]}`, unbound: true},
		{name: "a record naming the empty key", value: `{"session_id":"","machine_id":"m","updated_at":` + updated + `,"projects":[]}`, unbound: true},
		{name: "a record naming a null key", value: `{"session_id":null,"machine_id":"m","updated_at":` + updated + `,"projects":[]}`, unbound: true},
		{name: "a record naming its key and no machine", value: `{"session_id":"ses_k","updated_at":` + updated + `,"projects":[]}`, unbound: true},
		{name: "a record naming its key and no registration time", value: `{"session_id":"ses_k","machine_id":"m","projects":[]}`, unbound: true},
		{name: "a record naming its key and a negative registration time", value: `{"session_id":"ses_k","machine_id":"m","updated_at":-1,"projects":[]}`, unbound: true},
		{name: "the session's own interest row", value: `{"session_id":"ses_k","machine_id":"m","dir":"","topics":["notifications.agent.ses_k"],"updated_at":` + updated + `}`, unbound: true},
		{name: "an empty value", value: ``, malformed: true},
		{name: "a value that is not JSON", value: `not json`, malformed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			entry, err := DecodeEntry("ses_k", []byte(tc.value))
			switch {
			case tc.unbound:
				if !errors.Is(err, ErrEntryUnbound) {
					t.Fatalf("DecodeEntry(ses_k, %s) = %+v, %v; want ErrEntryUnbound", tc.value, entry, err)
				}
			case tc.malformed:
				if err == nil || errors.Is(err, ErrEntryUnbound) {
					t.Fatalf("DecodeEntry(ses_k, %q) = %+v, %v; want the JSON decode error", tc.value, entry, err)
				}
			default:
				if err != nil || entry.MachineID != tc.machine || entry.SessionID != tc.key || !sameToldPoint(entry.ToldResumeGap, tc.told) {
					t.Fatalf("DecodeEntry(ses_k, %s) = %+v, %v; want the record, machine %q, naming key %q, told resume point %+v", tc.value, entry, err, tc.machine, tc.key, tc.told)
				}
			}
		})
	}
}

func putOlderBuildRecord(t *testing.T, conn *natsgo.Conn, key string) {
	t.Helper()
	js, err := conn.JetStream()
	if err != nil {
		t.Fatalf("JetStream: %v", err)
	}
	kv, err := js.KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatalf("open %s: %v", bus.SessionBucket, err)
	}
	value, err := json.Marshal(map[string]any{"machine_id": "shared-a", "title": key, "updated_at": time.Now().UnixMilli(), "projects": []string{"PUB"}})
	if err != nil {
		t.Fatalf("encode %s: %v", key, err)
	}
	if _, err := kv.Put(key, value); err != nil {
		t.Fatalf("store %s: %v", key, err)
	}
}

func TestARecordNamingNoKeyIsReadAsBeforeAndNamesNoKey(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	registry := openBindingRegistry(t, client)
	if err := registry.Put("ses_bound", SessionEntry{MachineID: "edge-a", Title: "bound", Projects: []string{"PRIV"}}); err != nil {
		t.Fatalf("register ses_bound: %v", err)
	}
	putOlderBuildRecord(t, client.Conn, "ses_older")
	ctx := context.Background()

	entry, err := registry.Refresh(ctx, "ses_older")
	if err != nil || entry.MachineID != "shared-a" || entry.SessionID != "" {
		t.Fatalf("Refresh(ses_older) = %+v, %v; want the older build's record, naming no key", entry, err)
	}
	if _, state := registry.Lookup("ses_older"); state != Live {
		t.Fatalf("Lookup(ses_older) = %s, want live", state)
	}
	if entry, err := registry.Refresh(ctx, "ses_bound"); err != nil || entry.MachineID != "edge-a" || entry.SessionID != "ses_bound" || !slices.Equal(entry.Projects, []string{"PRIV"}) {
		t.Fatalf("Refresh(ses_bound) = %+v, %v; want its record, naming its key", entry, err)
	}
	if ids := listed(t, registry); !slices.Equal(ids, []string{"ses_bound", "ses_older"}) {
		t.Fatalf("the registry lists %v, want both sessions", ids)
	}
}

func TestAJetStreamAnswerAndAnEmptyRecordReadAbsent(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	registry := openBindingRegistry(t, client)
	for _, key := range []string{"ses_info", "ses_status"} {
		if err := registry.Put(key, SessionEntry{MachineID: "edge-a", Title: key, Projects: []string{"PRIV"}}); err != nil {
			t.Fatalf("register %s: %v", key, err)
		}
		if entry, err := registry.Refresh(context.Background(), key); err != nil || entry.MachineID != "edge-a" {
			t.Fatalf("Refresh(%s) before the write = %+v, %v; want its record", key, entry, err)
		}
	}

	info := testnats.ServerWritesKey(t, client.Conn, bus.SessionBucket, "ses_info", testnats.StreamInfo("KV_"+bus.SessionBucket), nil)
	request, data := testnats.NoWaitPull(t, client.Conn, bus.SessionBucket)
	status := testnats.ServerWritesKey(t, client.Conn, bus.SessionBucket, "ses_status", request, data)
	if value := storedValue(t, client.Conn, "ses_status"); len(value) != 0 {
		t.Fatalf("the pull's status answer stored %q under ses_status, want an empty record", value)
	}
	awaitApplied(t, registry, "ses_info", info)
	awaitApplied(t, registry, "ses_status", status)

	requireAbsent(t, registry, "ses_status", "a pull status answer onto its key")
	if entry, state := registry.Lookup("ses_info"); state != Gone || entry.MachineID != "" || entry.SessionID != "" || entry.Projects != nil {
		t.Errorf("Lookup(ses_info) = %+v, %s; want a record naming nothing, gone, as before", entry, state)
	}
}

// If this test fails because it is brittle, delete it.
func TestANewerBuildsFieldDoesNotHideARecord(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	registry := openBindingRegistry(t, client)
	js, err := client.Conn.JetStream()
	if err != nil {
		t.Fatalf("JetStream: %v", err)
	}
	kv, err := js.KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatalf("open %s: %v", bus.SessionBucket, err)
	}
	value := []byte(`{"session_id":"ses_newer","machine_id":"edge-a","updated_at":` + strconv.FormatInt(time.Now().UnixMilli(), 10) +
		`,"projects":["PRIV"],"a_field_a_newer_build_writes":{"nested":[1,2]}}`)
	if _, err := kv.Put("ses_newer", value); err != nil {
		t.Fatalf("store ses_newer: %v", err)
	}
	if decoded, err := DecodeEntry("ses_newer", value); err != nil || decoded.MachineID != "edge-a" {
		t.Fatalf("DecodeEntry(ses_newer) = %+v, %v; want the record", decoded, err)
	}
	entry, err := registry.Refresh(context.Background(), "ses_newer")
	if err != nil || entry.MachineID != "edge-a" || !slices.Equal(entry.Projects, []string{"PRIV"}) || entry.SessionID != "ses_newer" {
		t.Fatalf("Refresh(ses_newer) = %+v, %v; want its record", entry, err)
	}
	if _, state := registry.Lookup("ses_newer"); state != Live {
		t.Fatalf("Lookup(ses_newer) = %s, want live", state)
	}
}
