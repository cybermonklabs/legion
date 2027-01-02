package session

import (
	"errors"
	"reflect"
	"strconv"
	"testing"
	"time"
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
		told      *ToldResumePoint
	}{
		{name: "a record naming its key", value: `{"session_id":"ses_k","machine_id":"m","updated_at":` + updated + `,"projects":["PRIV"]}`, machine: "m", key: "ses_k"},
		{name: "a record naming its key and null projects", value: `{"session_id":"ses_k","machine_id":"m","updated_at":` + updated + `,"projects":null}`, machine: "m", key: "ses_k"},
		{name: "a record naming its key and the resume point whose gap was told", value: `{"session_id":"ses_k","machine_id":"m","updated_at":` + updated + `,"projects":[],"told_resume_gap":{"stream_id":"stream-s","seq":7}}`,
			machine: "m", key: "ses_k", told: &ToldResumePoint{StreamID: "stream-s", Seq: 7}},
		{name: "a record naming its key and a field that a newer build writes", value: `{"session_id":"ses_k","machine_id":"m","updated_at":` + updated + `,"projects":["PRIV"],"a_field_a_newer_build_writes":{"nested":[1,2]}}`, machine: "m", key: "ses_k"},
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
				if err != nil || entry.MachineID != tc.machine || entry.SessionID != tc.key || !reflect.DeepEqual(entry.ToldResumeGap, tc.told) {
					t.Fatalf("DecodeEntry(ses_k, %s) = %+v, %v; want the record, machine %q, naming key %q, told resume point %+v", tc.value, entry, err, tc.machine, tc.key, tc.told)
				}
			}
		})
	}
}
