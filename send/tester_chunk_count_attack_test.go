package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// The reviewer's item 3 at #12513's 691a4c3c, through the publish route: a session registers past
// the server's max payload, so its known-session record is stored in chunks, and its interest row is
// then deleted, so a publish counts it from the record the listener cached. Once a chunk of that
// record is deleted from the bucket, the listener's copy must answer no record and a publish on one
// of its topics must count nobody, as a listener reading the bucket afresh would. Control: no chunk
// deleted, and the same later write to the bucket, so the copy keeps the record and the publish
// still counts the session.
func TestTesterAttackADeletedChunkOfACachedRecordEndsItsCount(t *testing.T) {
	t.Parallel()
	const counted = "notifications.team.tester-chunk-counted"
	for _, damaged := range []bool{true, false} {
		name := "a_chunk_of_the_cached_record_deleted"
		if !damaged {
			name = "control_no_chunk_deleted"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			target := "ses_tester_chunk_damaged"
			if !damaged {
				target = "ses_tester_chunk_control"
			}
			client, url := recordSizeBus(t, 0)
			rig := newRecipientRigOn(t, client, url)
			rig.stillClock()
			rig.register(t, recipientSender, []string{"notifications.team.tester-sender"})
			wide := append(wideTopics(recordTestTopicCount, recordTestLongToken, "legion-controller"), counted)
			if size, maxPayload := len(mustJSON(t, wide)), int(client.Conn.MaxPayload()); size <= maxPayload {
				t.Fatalf("UNKNOWN: the topics take %d bytes against the max payload of %d; the attack needs a chunked record", size, maxPayload)
			}
			encoded, err := json.Marshal(map[string]any{
				"session_id": target, "self_subscribed": true, "title": "tester chunked session", "topics": wide,
				"delivery": map[string]any{"consumer": true, "epoch": "epoch-" + target},
			})
			if err != nil {
				t.Fatal(err)
			}
			answered := routeAnswer(t, rig.mux.ServeHTTP, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", bytes.NewReader(encoded)))
			if recorder := testwait.Receive(t, "the registration of "+target, answered); recorder.Code != http.StatusOK {
				t.Fatalf("the registration of %s answered %d: %s", target, recorder.Code, recorder.Body.String())
			}
			testwait.Eventually(t, "the listener's copy to hold "+target+"'s chunked record", func() bool {
				got, ok := rig.known.Get(target)
				return ok && slices.Contains(got.Topics, wide[1])
			})
			knownKV, err := client.JS().KeyValue(bus.KnownSessionBucket)
			if err != nil {
				t.Fatal(err)
			}
			keys, err := knownKV.Keys()
			if err != nil {
				t.Fatalf("list the known-session bucket: %v", err)
			}
			chunks := slices.DeleteFunc(keys, func(key string) bool { return !kvchunk.IsChunkKey(key) })
			slices.Sort(chunks)
			if len(chunks) < 2 {
				t.Fatalf("UNKNOWN: the known-session bucket holds chunks %v; the attack needs a record stored in two or more", chunks)
			}
			interestKV, err := client.JS().KeyValue(bus.InterestBucket)
			if err != nil {
				t.Fatal(err)
			}
			if err := interestKV.Delete(target); err != nil {
				t.Fatalf("delete %s's interest row: %v", target, err)
			}
			testwait.Eventually(t, "the listener's copy of the interest bucket to lose "+target+"'s row", func() bool {
				_, cached := rig.harness.registry.CachedInterest(target)
				return !cached
			})
			recipients := func(what string) int {
				recorder := rig.publish(t, counted, what+"-"+target)
				var answer listenerwire.PublishResponse
				if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil || answer.Recipients == nil {
					t.Fatalf("%s: decode the publish answer %s: %v", what, recorder.Body.String(), err)
				}
				t.Logf("%s: the publish on %s answered %s", what, counted, recorder.Body.String())
				return *answer.Recipients
			}
			if n := recipients("before"); n != 1 {
				t.Fatalf("setup: with the row deleted and the chunked record cached the publish counts %d, want 1 (the record)", n)
			}
			if damaged {
				if err := knownKV.Delete(chunks[len(chunks)/2]); err != nil {
					t.Fatalf("delete a chunk: %v", err)
				}
			}
			const after = "ses_tester_chunk_after"
			if _, err := knownKV.Put(after, []byte(fmt.Sprintf(`{"session_id":%q,"last_seen":%d}`, after, time.Now().UnixMilli()))); err != nil {
				t.Fatal(err)
			}
			testwait.Eventually(t, "the listener's copy to read a record written after the change", func() bool {
				_, ok := rig.known.Get(after)
				return ok
			})
			got, found := rig.known.Get(target)
			n := recipients("after")
			t.Logf("%s: the copy answers found %t with %d topics; the publish counts %d", name, found, len(got.Topics), n)
			switch {
			case damaged && (found || n != 0):
				t.Errorf("after a chunk of the cached record was deleted the listener's copy answers found %t (%d topics) and the publish counts %d; want no record and 0", found, len(got.Topics), n)
			case !damaged && (!found || n != 1):
				t.Errorf("control: with no chunk deleted the copy answers found %t and the publish counts %d; want the record and 1", found, n)
			}
		})
	}
}
