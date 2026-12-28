package mergestate

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
)

// recordMessages counts the messages the bucket's stream keeps for record keys: every subject but
// the listeners' heartbeat, which each scan writes.
func recordMessages(info *nats.StreamInfo) uint64 {
	var n uint64
	for subject, count := range info.State.Subjects {
		if subject != "$KV."+bus.MergeStateBucket+"."+HeartbeatKey {
			n += count
		}
	}
	return n
}

type mergeConnection struct {
	conn *nats.Conn
	js   nats.JetStreamContext
}

func (c mergeConnection) Connection() *nats.Conn    { return c.conn }
func (c mergeConnection) JS() nats.JetStreamContext { return c.js }

func TestReviewMergeIdentityRetentionAndQuietScan(t *testing.T) {
	conn := testnats.Connect(t, testnats.URL(t))
	defer conn.Close()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	connection := mergeConnection{conn, js}
	if err := Open(context.Background(), connection, 1); err != nil {
		t.Fatal(err)
	}
	info, err := js.StreamInfo("KV_" + bus.MergeStateBucket)
	if err != nil {
		t.Fatal(err)
	}
	if info.Config.MaxAge != 0 {
		t.Fatalf("notification identity expires after %s, want no expiry", info.Config.MaxAge)
	}
	bound := &Bound{Client: connection}
	listener := &Listener{Bucket: bound, Subscribers: staticSubscribers{testPR: {"s1"}}}
	if err := listener.Scan(); err != nil {
		t.Fatal(err)
	}
	kv, err := js.KeyValue(bus.MergeStateBucket)
	if err != nil {
		t.Fatal(err)
	}
	first, err := kv.Get(Key(testPR))
	if err != nil {
		t.Fatal(err)
	}
	if err := listener.Scan(); err != nil {
		t.Fatal(err)
	}
	second, err := kv.Get(Key(testPR))
	if err != nil {
		t.Fatal(err)
	}
	if second.Revision() != first.Revision() {
		t.Fatalf("a second scan of a quiet subscribed record wrote it again: revision %d -> %d", first.Revision(), second.Revision())
	}
	t.Logf("bucket=%s max-age=%s; a second scan left revision %d", bus.MergeStateBucket, info.Config.MaxAge, second.Revision())
}

func TestReviewCanonicalAndTopicRepositoryHaveSeparateIdentity(t *testing.T) {
	canonical := PullRequest{Owner: "acme", Repo: "site.io", Number: "1"}
	subject := PullRequest{Owner: "acme", Repo: "site_io", Number: "1", TopicOnly: true}
	if Key(canonical) == Key(subject) {
		t.Fatalf("canonical and topic records collide: %s", Key(canonical))
	}
	listener, bucket, publisher := newTestListener(nil)
	listener.Subscribers = namespaceSubscribers{subject: subject, session: "s2"}
	_, _, err := update(bucket, canonical, true, func(r *Record) error {
		*r = confirmedRecord(time.Unix(100, 0))
		r.PullRequest = canonical
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := listener.Scan(); err != nil {
		t.Fatal(err)
	}
	if len(publisher.stored) != 1 {
		t.Fatalf("got %d copies, want 1", len(publisher.stored))
	}
	for _, envelope := range publisher.stored {
		var payload Payload
		if err := json.Unmarshal([]byte(envelope.Payload), &payload); err != nil {
			t.Fatal(err)
		}
		if payload.Repo != "acme/site.io" || payload.URL != "https://github.com/acme/site.io/pull/1" {
			t.Fatalf("copy guessed canonical name: %+v", payload)
		}
	}
}

func TestReviewRetirementCompactsClosedStateWithoutDeletingAnObservedReopen(t *testing.T) {
	for _, reopen := range []bool{false, true} {
		t.Run(fmt.Sprintf("reopen=%t", reopen), func(t *testing.T) {
			conn := testnats.Connect(t, testnats.URL(t))
			defer conn.Close()
			js, err := conn.JetStream(testnats.MaxWait(t))
			if err != nil {
				t.Fatal(err)
			}
			connection := mergeConnection{conn, js}
			if err := Open(context.Background(), connection, 1); err != nil {
				t.Fatal(err)
			}
			bound := &Bound{Client: connection}
			now := time.Unix(100, 0)
			subs := staticSubscribers{}
			listener := &Listener{Bucket: bound, Subscribers: subs, Now: func() time.Time { return now }, Log: slog.New(slog.DiscardHandler)}
			if _, _, err := update(bound, testPR, true, func(r *Record) error { *r = confirmedRecord(now); return nil }); err != nil {
				t.Fatal(err)
			}
			observeRetirementClose(t, listener, false)
			now = now.Add(ClosedRetention)
			if reopen {
				subs[testPR] = []string{"s1"}
				race := &retirementRaceBucket{Bucket: bound}
				race.beforeRetire = func() {
					if err := listener.Observe(context.Background(), "pull_request", pullRequestBody("reopened", "open", "main")); err != nil {
						t.Fatal(err)
					}
				}
				listener.Bucket = race
			}
			if err := listener.Scan(); err != nil {
				t.Fatal(err)
			}
			info, err := js.StreamInfo("KV_"+bus.MergeStateBucket, &nats.StreamInfoRequest{SubjectsFilter: ">"})
			if err != nil {
				t.Fatal(err)
			}
			if reopen {
				value, _, err := bound.Get(Key(testPR))
				if err != nil {
					t.Fatalf("observed reopen was removed: %v", err)
				}
				r, err := decode(Key(testPR), value)
				if err != nil || !r.Owed || r.ClosedAt != 0 {
					t.Fatalf("observed reopen lost its generation: %+v err=%v", r, err)
				}
			} else if n := recordMessages(info); n != 1 {
				t.Fatalf("closed identity needs one compact retained message, got %d (subjects %v)", n, info.State.Subjects)
			}
		})
	}
}
