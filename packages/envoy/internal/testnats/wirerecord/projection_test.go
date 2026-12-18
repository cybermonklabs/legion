//go:build unix

package wirerecord_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testnats/wirerecord"
)

func TestNormalizeKeepsFixedValuesAndTimeShapedCounts(t *testing.T) {
	t.Parallel()
	const fixedID = "0123456789abcdef0123456789abcdef"
	const fixedTime = "2026-12-12T18:00:00Z"
	capture := wirerecord.Capture{FixedValues: []string{fixedID, fixedTime, "1797000000000"}, Programs: map[string][]wirerecord.Operation{"program": {{Direction: "client", Verb: "PUB", Subject: "wire.one", Payload: `{"event_id":"` + fixedID + `","at":"` + fixedTime + `","issued_at":1797000000000,"count":1797000000001}`}}}}
	got := wirerecord.Normalize(capture).Programs["program"][0].Payload
	if !strings.Contains(got, `"event_id":"`+fixedID+`"`) || !strings.Contains(got, `"at":"`+fixedTime+`"`) || !strings.Contains(got, `"issued_at":1797000000000`) || !strings.Contains(got, `"count":1797000000001`) {
		t.Fatalf("fixed values or a count changed: %s", got)
	}
}

func TestCompareStoreProjectsOnlyResponseObservations(t *testing.T) {
	t.Parallel()
	original := syntheticStore(syntheticConsumer("wire-intake", time.Unix(10, 0), 1, "", 1, 1))
	for _, row := range []struct {
		name     string
		consumer bool
		path     []string
		value    any
		pass     bool
	}{
		{"stream response time", false, []string{"ts"}, "2026-12-12T20:00:00Z", true},
		{"stream response placement", false, []string{"cluster"}, map[string]any{"leader": "n2"}, true},
		{"stream first time", false, []string{"state", "first_ts"}, "2026-12-12T20:00:00Z", true},
		{"stream last time", false, []string{"state", "last_ts"}, "2026-12-12T20:00:00Z", true},
		{"consumer response time", true, []string{"ts"}, "2026-12-12T20:00:00Z", true},
		{"consumer response placement", true, []string{"cluster"}, map[string]any{"leader": "n2"}, true},
		{"consumer delivery activity", true, []string{"delivered", "last_active"}, "2026-12-12T20:00:00Z", true},
		{"consumer ack activity", true, []string{"ack_floor", "last_active"}, "2026-12-12T20:00:00Z", true},
		{"stream replicas", false, []string{"config", "num_replicas"}, 2, false},
		{"stream configured placement", false, []string{"config", "placement", "cluster"}, "other", false},
		{"stream metadata ts", false, []string{"config", "metadata", "ts"}, "other", false},
		{"stream metadata created", false, []string{"config", "metadata", "created"}, "other", false},
		{"stream sequence", false, []string{"state", "last_seq"}, 4, false},
		{"stream messages", false, []string{"state", "messages"}, 4, false},
		{"consumer configured ack wait", true, []string{"config", "ack_wait"}, 1000000000, false},
		{"consumer pending", true, []string{"num_pending"}, 1, false},
		{"consumer delivered count", true, []string{"delivered", "consumer_seq"}, 2, false},
		{"consumer ack count", true, []string{"num_ack_pending"}, 2, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			encoded, err := json.Marshal(original)
			if err != nil {
				t.Fatal(err)
			}
			var head wirerecord.StoreSnapshot
			if err := json.Unmarshal(encoded, &head); err != nil {
				t.Fatal(err)
			}
			raw := &head.Streams[0].Info
			if row.consumer {
				raw = &head.Streams[0].Consumers[0].Info
			}
			var fields map[string]any
			if err := json.Unmarshal(*raw, &fields); err != nil {
				t.Fatal(err)
			}
			parent := fields
			for _, name := range row.path[:len(row.path)-1] {
				if parent[name] == nil {
					parent[name] = map[string]any{}
				}
				parent = parent[name].(map[string]any)
			}
			parent[row.path[len(row.path)-1]] = row.value
			*raw, err = json.Marshal(fields)
			if err != nil {
				t.Fatal(err)
			}
			differences := wirerecord.CompareStore(original, original, head, wirerecord.StoreStarts{})
			if (len(differences) == 0) != row.pass {
				t.Fatalf("differences=%v, want pass=%t", differences, row.pass)
			}
		})
	}
}

// A stream source's active is the time since its last activity, read at the moment of the
// request, so a time of 0 or more is no difference; -1, a source the server never heard from, and
// every other field of the source and of the configured sources stay compared.
func TestCompareStoreOmitsOnlyASourcesTimeSinceActivity(t *testing.T) {
	t.Parallel()
	withSource := func(change func(info map[string]any, source map[string]any)) wirerecord.StoreSnapshot {
		store := syntheticStore(syntheticConsumer("wire-intake", time.Unix(10, 0), 1, "", 1, 1))
		var info map[string]any
		if err := json.Unmarshal(store.Streams[0].Info, &info); err != nil {
			t.Fatal(err)
		}
		source := map[string]any{"name": "SOURCE", "lag": 0, "active": 813451648, "subject_transforms": []any{map[string]any{"src": "source.*", "dest": "wire.*"}}}
		info["sources"] = []any{source}
		info["config"].(map[string]any)["sources"] = []any{map[string]any{"name": "SOURCE"}}
		change(info, source)
		encoded, err := json.Marshal(info)
		if err != nil {
			t.Fatal(err)
		}
		store.Streams[0].Info = encoded
		return store
	}
	base := withSource(func(map[string]any, map[string]any) {})
	for _, row := range []struct {
		name   string
		base   func(info, source map[string]any)
		head   func(info, source map[string]any)
		passes bool
	}{
		{"another time since activity", nil, func(_, source map[string]any) { source["active"] = 975223917 }, true},
		{"a source never heard from on both sides", func(_, source map[string]any) { source["active"] = -1 }, func(_, source map[string]any) { source["active"] = -1 }, true},
		{"another lag", nil, func(_, source map[string]any) { source["lag"] = 1 }, false},
		{"other subject transforms", nil, func(_, source map[string]any) {
			source["subject_transforms"] = []any{map[string]any{"src": "source.>", "dest": "wire.>"}}
		}, false},
		{"other configured sources", nil, func(info, _ map[string]any) {
			info["config"].(map[string]any)["sources"] = []any{map[string]any{"name": "OTHER"}}
		}, false},
		{"a source the head never heard from", nil, func(_, source map[string]any) { source["active"] = -1 }, false},
		{"a source the base never heard from", func(_, source map[string]any) { source["active"] = -1 }, nil, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			before, head := base, withSource(func(map[string]any, map[string]any) {})
			if row.base != nil {
				before = withSource(row.base)
			}
			if row.head != nil {
				head = withSource(row.head)
			}
			differences := wirerecord.CompareStore(before, before, head, wirerecord.StoreStarts{})
			if (len(differences) == 0) != row.passes {
				t.Fatalf("differences=%v, want none=%t", differences, row.passes)
			}
		})
	}
}

func TestCompareCountsAStepsAPICalls(t *testing.T) {
	t.Parallel()
	for _, subject := range []string{"$JS.API.STREAM.INFO.WIRE", "$JS.API.CONSUMER.MSG.NEXT.WIRE.intake"} {
		operation := wirerecord.Operation{Step: "step 02 register", Direction: "client", Verb: "PUB", Subject: subject, Reply: "_INBOX.First"}
		base := wirerecord.Capture{Programs: map[string][]wirerecord.Operation{"program": {operation}}}
		head := wirerecord.Capture{Programs: map[string][]wirerecord.Operation{"program": {operation, operation}}}
		if differences := wirerecord.Compare(base, head, wirerecord.Deltas{}); len(differences) == 0 {
			t.Errorf("a duplicated API call to %s inside a fixture step compared equal", subject)
		}
	}
}

func TestCompareStoreRequiresTheRecordedDeliverInbox(t *testing.T) {
	t.Parallel()
	snapshot := syntheticStore(syntheticConsumer("wire-intake", time.Unix(10, 0), 1, "_INBOX.Bound", 1, 1))
	starts := func(subject string) wirerecord.StoreStarts {
		return wirerecord.StoreStarts{Head: wirerecord.Capture{Programs: map[string][]wirerecord.Operation{"program": {{Direction: "client", Verb: "SUB", Subject: subject, SID: "1"}}}}}
	}
	if differences := wirerecord.CompareStore(snapshot, snapshot, snapshot, starts("_INBOX.Bound")); len(differences) != 0 {
		t.Fatalf("the recorded inbox differs: %v", differences)
	}
	if differences := wirerecord.CompareStore(snapshot, snapshot, snapshot, starts("_INBOX.Other")); len(differences) == 0 {
		t.Fatal("the snapshot's unrecorded deliver inbox compared equal")
	}
}
