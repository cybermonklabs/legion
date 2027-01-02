package mergenews

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/ghrename"
	"github.com/sjawhar/envoy/internal/listener/mergenewstest"
	"github.com/sjawhar/envoy/internal/listener/parttest"
	"github.com/sjawhar/envoy/internal/mergestate"
)

//nolint:paralleltest // consumer.Fetch holds a 100 ms quiet window for a repeated receipt after the move.
func TestMergeStateMoveRetainsSentAndQueuedIdentity(t *testing.T) {
	for _, acknowledged := range []bool{true, false} {
		name := "crash-after-publish"
		if acknowledged {
			name = "recorded-send"
		}
		t.Run(name, func(t *testing.T) {
			client := parttest.OwningClient(t)
			old := mergestate.PullRequest{Owner: "sjawhar", Repo: "legion", Number: "6058"}
			current := mergestate.PullRequest{Owner: "cybermonklabs", Repo: "legion", Number: "6058"}
			const session = "ses_move"
			mergenewstest.StoreSessionList(t, client, session, mergestate.Topic(old))
			if err := mergestate.Open(t.Context(), client, 1); err != nil {
				t.Fatal(err)
			}
			bucket := &mergestate.Bound{Client: client}
			now := time.Unix(100, 0)
			event := mergestate.Event{Head: "head", Base: "main", ConfirmedAt: now.UnixMilli()}
			oldRecord := mergestate.Record{PullRequest: old, Told: []string{"head"}, Standing: &event}
			if acknowledged {
				oldRecord.Delivered = map[string][]string{"head": {session}}
				oldRecord.Reached = []string{session}
			} else {
				oldRecord.Pending = &event
				oldRecord.Queued = []mergestate.Delivery{{Event: event, Session: session}}
			}
			value, err := json.Marshal(oldRecord)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := bucket.Create(mergestate.Key(old), value); err != nil {
				t.Fatal(err)
			}
			consumer, err := client.JS().PullSubscribe(contracts.LegacyAgentSubject(session), "move-identity", nats.DeliverNew(), nats.ManualAck())
			if err != nil {
				t.Fatal(err)
			}
			if err := client.Publish(mergestate.Copy(old, event, session)); err != nil {
				t.Fatal(err)
			}
			first, err := consumer.Fetch(1, nats.MaxWait(time.Second))
			if err != nil {
				t.Fatal(err)
			}
			if err := first[0].AckSync(); err != nil {
				t.Fatal(err)
			}

			renames, err := ghrename.Parse("sjawhar/legion=cybermonklabs/legion")
			if err != nil {
				t.Fatal(err)
			}
			listener := &mergestate.Listener{Bucket: bucket, Subscribers: followsOf(t, client, renames), Publisher: client, Now: func() time.Time { return now }}
			reader := &mergestate.Reader{Bucket: func() (mergestate.Bucket, error) { return bucket, nil }, GitHub: &renameMergeGitHub{t: t}, Installation: mergenewstest.OneInstallation, Now: listener.Now,
				NewResolver: func() mergestate.RepositoryResolver {
					return func(context.Context, mergestate.PullRequest) ([]mergestate.PullRequest, error) {
						return []mergestate.PullRequest{current}, nil
					}
				}}
			if err := listener.Scan(); err != nil {
				t.Fatal(err)
			}
			reader.ResolveTopics(t.Context())
			reader.Pass(t.Context())
			now = now.Add(mergestate.ConfirmWait)
			reader.Pass(t.Context())
			for range 2 {
				if err := listener.PublishPending(t.Context()); err != nil {
					t.Fatal(err)
				}
				if err := listener.Scan(); err != nil {
					t.Fatal(err)
				}
			}
			if more, err := consumer.Fetch(1, nats.MaxWait(100*time.Millisecond)); len(more) != 0 || err != nats.ErrTimeout {
				t.Fatalf("repository move repeated the same head/session receipt: messages=%d err=%v", len(more), err)
			}
		})
	}
}
