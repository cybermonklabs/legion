package mergenews

import (
	"context"
	"encoding/json"
	"log/slog"
	"reflect"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/ghrename"
	"github.com/sjawhar/envoy/internal/listener/mergenewstest"
	"github.com/sjawhar/envoy/internal/listener/parttest"
	"github.com/sjawhar/envoy/internal/mergestate"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAConflictReachesAFollowerWhoseListWasNotReadWhenTheConflictWasPublished(t *testing.T) {
	t.Parallel()
	client := parttest.OwningClient(t)
	renames, err := ghrename.Parse("acme/gadgets=acme/widgets")
	if err != nil {
		t.Fatal(err)
	}
	pull := mergestate.PullRequest{Owner: "Acme", Repo: "Widgets", Number: "7"}
	mergenewstest.StoreSessionList(t, client, "ses_follower", mergestate.Topic(pull))
	mergenewstest.StoreSessionList(t, client, "ses_former_name", "notifications.github.acme.gadgets.pr.7.>")
	mergenewstest.StoreSessionList(t, client, "ses_other_case", mergestate.Topic(mergestate.PullRequest{Owner: "acme", Repo: "widgets", Number: "7"}))
	ended, end := context.WithCancel(t.Context())
	end()
	unread := &Follows{renames: renames, logger: slog.Default(), lists: store.OpenListFollowers(ended, client, clock.Real(), slog.Default())}

	if err := mergestate.Open(t.Context(), client, 1); err != nil {
		t.Fatal(err)
	}
	bucket := &mergestate.Bound{Client: client}
	confirmed := time.Now()
	record := mergestate.Record{PullRequest: pull}
	record.Owe("main")
	conflict := mergestate.Answer{PullRequest: pull, State: "OPEN", Head: "head", Base: "main", Mergeable: mergestate.Conflicting, Seq: record.OwedSeq}
	record.Apply(conflict, confirmed.Add(-mergestate.ConfirmWait))
	if !record.Apply(conflict, confirmed) {
		t.Fatalf("control: the second answer left %+v, want a confirmed conflict", record)
	}
	if _, err := bucket.Create(mergestate.Key(pull), mustJSON(t, record)); err != nil {
		t.Fatal(err)
	}
	listener := &mergestate.Listener{Bucket: bucket, Subscribers: unread, Publisher: client}
	sessions := []string{"ses_follower", "ses_former_name", "ses_other_case"}
	told := func() map[string]uint64 {
		t.Helper()
		copies := map[string]uint64{}
		for _, session := range sessions {
			subject := contracts.LegacyAgentSubject(session)
			info, err := client.JS().StreamInfo(bus.Stream, &nats.StreamInfoRequest{SubjectsFilter: subject}, nats.Context(testwait.Context(t)))
			if err != nil {
				t.Fatal(err)
			}
			copies[session] = info.State.Subjects[subject]
		}
		return copies
	}

	if err := listener.PublishPending(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := listener.Scan(); err != nil {
		t.Fatal(err)
	}
	want := map[string]uint64{"ses_follower": 0, "ses_former_name": 0, "ses_other_case": 0}
	if got := told(); !reflect.DeepEqual(got, want) {
		t.Fatalf("with the lists of the log unread, the copies are %v, want %v", got, want)
	}
	listener.Subscribers = followsOf(t, client, renames)
	want["ses_follower"], want["ses_former_name"] = 1, 1
	testwait.Eventually(t, "a scan that reads the lists to copy the conflict", func() bool {
		if err := listener.Scan(); err != nil {
			t.Fatal(err)
		}
		return told()["ses_follower"] > 0
	})
	if err := listener.Scan(); err != nil {
		t.Fatal(err)
	}
	if got := told(); !reflect.DeepEqual(got, want) {
		t.Fatalf("once the lists are read, the copies are %v, want %v", got, want)
	}
}

func mustJSON(t *testing.T, value any) []byte {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encode %T: %v", value, err)
	}
	return encoded
}
