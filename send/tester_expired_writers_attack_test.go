package main

import (
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The architect's df70e4a1 rule at #12513's 691a4c3c, through the listener's routes: a role claim and
// a clean stop by a live, registered session move no time on its known-session record past the
// retention and change no field of it. The record is the session's own, written by its registration,
// with its last_seen moved back past the retention through the Go type, so its scope stays recorded
// (the scope's recorded_at moves with last_seen). Control: the same record moved back only two hours,
// inside the retention and past the refresh age: the act moves its last_seen, and keeps the topics of
// the registration that wrote it. The rule's other half: a full registration over the same record, past
// the retention or inside it, lands with its own title and topics and moves the time.
func TestTesterAttackAClaimAndACleanStopMoveNoTimeOnARecordPastTheRetention(t *testing.T) {
	t.Parallel()
	const topic, replacing = "notifications.team.tester-aged-writer", "notifications.team.tester-replacing"
	for _, act := range []string{"claim", "clean_stop", "registration"} {
		for _, expired := range []bool{true, false} {
			name := act + "/record_past_the_retention"
			if !expired {
				name = act + "/control_record_inside_the_retention"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				target := "ses_tester_aged_" + strings.NewReplacer("/", "", "_", "").Replace(name)
				rig, _ := newSnapshotRig(t, false)
				startSessionStandIn(t, rig.url, target, answerDone)
				rig.harness.sessionClock.Advance(7*time.Second + 13*time.Millisecond)
				registered := testerPersonToken(rig, target, "priv", "PRIV")
				requireStatus(t, rig.call(t, http.MethodPost, registered, "/v1/interests/subscribe", testerRegistration(target, "tester aged registration", "tester-aged-cap", topic)), http.StatusOK, "the registration of "+target)
				testwait.Eventually(t, "the listener's copy to hold "+target+"'s record", func() bool {
					_, found := rig.deps.known.Get(target)
					return found
				})
				kv, err := rig.harness.client.JS().KeyValue(bus.KnownSessionBucket)
				if err != nil {
					t.Fatal(err)
				}
				raw := func() map[string]json.RawMessage {
					entry, err := kv.Get(target)
					if err != nil {
						t.Fatalf("read the record of %s from the bucket: %v", target, err)
					}
					fields := map[string]json.RawMessage{}
					if err := json.Unmarshal(entry.Value(), &fields); err != nil {
						t.Fatalf("decode the record of %s: %v (%s)", target, err, entry.Value())
					}
					return fields
				}
				age := 2 * time.Hour
				if expired {
					age = session.KnownSessionRetention + time.Hour
				}
				entry, err := kv.Get(target)
				if err != nil {
					t.Fatalf("read the record of %s from the bucket: %v", target, err)
				}
				var record session.KnownSession
				if err := json.Unmarshal(entry.Value(), &record); err != nil {
					t.Fatalf("decode the record of %s: %v", target, err)
				}
				if !record.ScopeRecorded() {
					t.Fatalf("setup: the registration's record of %s holds no recorded scope: %s", target, entry.Value())
				}
				aged := time.Now().Add(-age).UnixMilli()
				record.LastSeen = aged
				encoded, err := json.Marshal(record)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := kv.Put(target, encoded); err != nil {
					t.Fatal(err)
				}
				testwait.Eventually(t, "the listener's copy to read the aged record", func() bool {
					got, found := rig.deps.known.Get(target)
					if expired {
						return !found
					}
					return found && got.LastSeen == aged
				})
				before := raw()
				switch act {
				case "claim":
					claim := rig.claimAs(t, registered, target, "lead-reviewer")
					t.Logf("%s: the claim answered %d %s", name, claim.Code, claim.Body.String())
				case "clean_stop":
					stop := rig.call(t, http.MethodDelete, registered, "/v1/sessions/"+target, "")
					t.Logf("%s: the clean stop answered %d %s", name, stop.Code, stop.Body.String())
				case "registration":
					requireStatus(t, rig.call(t, http.MethodPost, registered, "/v1/interests/subscribe", testerRegistration(target, "tester replacing registration", "tester-replacing-cap", replacing)), http.StatusOK, "the later registration of "+target)
				}
				after := raw()
				t.Logf("%s: before %s", name, mustJSON(t, before))
				t.Logf("%s: after  %s", name, mustJSON(t, after))
				if act == "registration" {
					var got session.KnownSession
					if err := json.Unmarshal(mustJSON(t, after), &got); err != nil {
						t.Fatal(err)
					}
					if got.Title != "tester replacing registration" || !slices.Contains(got.Topics, replacing) || got.LastSeen <= aged {
						t.Errorf("a full registration over the record (expired %t) left title %q topics %v last_seen %d (aged %d); want its own fields and a moved time", expired, got.Title, got.Topics, got.LastSeen, aged)
					}
					return
				}
				switch {
				case expired && !maps.EqualFunc(before, after, func(a, b json.RawMessage) bool { return string(a) == string(b) }):
					t.Errorf("the %s changed a record past the retention: before %s, after %s", act, mustJSON(t, before), mustJSON(t, after))
				case !expired && string(after["last_seen"]) == string(before["last_seen"]):
					t.Errorf("control: the %s left the last_seen of a record inside the retention at %s; the act writes nothing here, so the attack cannot fail", act, before["last_seen"])
				case !expired && string(after["topics"]) != string(before["topics"]):
					t.Errorf("control: the %s by the registration that wrote the record changed its topics from %s to %s", act, before["topics"], after["topics"])
				}
			})
		}
	}
}
