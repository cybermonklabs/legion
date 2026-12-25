package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
)

// The reviewer's set 2 item 1 against c4b6c982 (b0801a27 item 1): a damaged head's view can hold a
// synthesized wildcard no registration followed. A PUB registration of the session follows kept and
// two overlapping wildcard pairs; its record becomes a head whose chunk is lost and whose view holds
// the synthesized notifications.team.f.> (as ReduceFilterSubjects collapses such pairs); a PRIV
// registration of the same session adds exactly notifications.team.f.> to the row and stops before
// its entry and record; an unsubscribe of one pair runs the interest side; the entry is gone. A token
// without PRIV must see no notifications.team.f.>. Control: no PRIV row write.
func TestTesterAttackADamagedHeadsSynthesizedWildcardShowsAReaderWithoutPRIVNoPrivateTopic(t *testing.T) {
	t.Parallel()
	const (
		target   = "ses_tester_synthesized_wildcard"
		pairA    = "notifications.team.f.0001.*"
		pairB    = "notifications.team.f.*.0001"
		wildcard = "notifications.team.f.>"
	)
	for _, private := range []bool{true, false} {
		name := "a_priv_registration_adds_the_wildcard_to_the_row"
		if !private {
			name = "control_no_priv_row_write"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig, token := newSnapshotRig(t, false)
			pub := oneRegistrations["PUB"]
			requireStatus(t, pub.register(t, rig, target, pub.topic, pairA, pairB), http.StatusOK, "the PUB registration")
			known, err := rig.harness.client.JS().KeyValue(bus.KnownSessionBucket)
			if err != nil {
				t.Fatalf("open the known-session bucket: %v", err)
			}
			whole, err := known.Get(target)
			if err != nil {
				t.Fatalf("read the record of %s: %v", target, err)
			}
			var fields map[string]any
			if err := json.Unmarshal(whole.Value(), &fields); err != nil {
				t.Fatalf("decode the record of %s: %v", target, err)
			}
			fields["topics"] = []string{wildcard}
			view, err := json.Marshal(fields)
			if err != nil {
				t.Fatal(err)
			}
			head := fmt.Sprintf(`{"chunked":{"generation":"SYNTHWILDSYNTHWILDSYNTHWIL","chunks":1,"bytes":%d,"sha256":%q},%s`, len(whole.Value()), strings.Repeat("0", 64), view[1:])
			if _, err := known.Put(target, []byte(head)); err != nil {
				t.Fatalf("store the damaged head of %s: %v", target, err)
			}
			interests, err := rig.harness.client.JS().KeyValue(bus.InterestBucket)
			if err != nil {
				t.Fatalf("open the interest bucket: %v", err)
			}
			if private {
				entry, err := interests.Get(target)
				if err != nil {
					t.Fatalf("read the row of %s: %v", target, err)
				}
				var row map[string]any
				if err := json.Unmarshal(entry.Value(), &row); err != nil {
					t.Fatalf("decode the row of %s: %v", target, err)
				}
				topics, _ := row["topics"].([]any)
				row["topics"] = append(topics, wildcard)
				value, err := json.Marshal(row)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := interests.Put(target, value); err != nil {
					t.Fatalf("store the PRIV registration's row of %s: %v", target, err)
				}
			}
			unsubscribe := fmt.Sprintf(`{"session_id":%q,"topics":[%q]}`, target, pairA)
			requireStatus(t, rig.call(t, http.MethodPost, pub.token(rig, target), "/v1/interests/unsubscribe", unsubscribe), http.StatusOK, "the unsubscribe of "+pairA)
			deleteSessionEntry(t, rig, target)
			stored, err := known.Get(target)
			var value string
			if err == nil {
				value = string(stored.Value())
			}
			shown := rig.call(t, http.MethodGet, token, "/v1/registry/"+target+"?include=stopped", "")
			t.Logf("OBSERVE %s: the record reads %.400s (%v); a token without PRIV reads %d %.300s", name, value, err, shown.Code, shown.Body.String())
			requireNoneShown(t, rig, token, target, "after the interest change over the damaged head", []string{wildcard})
		})
	}
}
