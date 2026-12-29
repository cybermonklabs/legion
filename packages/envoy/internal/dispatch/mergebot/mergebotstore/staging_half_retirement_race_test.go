package mergebotstore_test

import (
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
)

func TestHalfRetirementRechecksFactsAndConcurrentConsumption(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"unchanged_control", "changed_head_fact", "another_pod_started_half", "first_head_publication"} {
		t.Run(kind, func(t *testing.T) {
			s, p := openStore(t)
			g := group(t, p, "acme/widgets", day)
			record(t, s, g)
			parent := mergebot.Staging{Repo: g.Repo, ID: newID(t), Group: g.ID, BaseSHA: g.BaseSHA, Members: g.Members[:2]}
			if ok, err := s.StartStaging(t.Context(), parent, nil); err != nil || !ok {
				t.Fatal(ok, err)
			}
			half := []int{parent.Members[0].Number}
			if ok, err := s.EndStaging(t.Context(), g.Repo, parent.ID, 0, 0, mergebot.StagingSplits, nil, [][]int{half, {parent.Members[1].Number}}, mergebot.ModeLand); err != nil || !ok {
				t.Fatal(ok, err)
			}
			publish := func(head string) {
				var now time.Time
				if err := p.QueryRow(t.Context(), `select now()`).Scan(&now); err != nil {
					t.Fatal(err)
				}
				if err := delivery.UpsertPullRequestHead(t.Context(), p, nil, delivery.PullRequestHead{Repo: g.Repo, Number: half[0], HeadSHA: head, HeadRef: "work", BaseRef: "main", State: "open", CheckedAt: &now}); err != nil {
					t.Fatal(err)
				}
			}
			if kind != "first_head_publication" {
				publish("moved-head")
			}
			fact, err := s.RecordedStagingPull(t.Context(), g.Repo, half[0])
			if err != nil {
				t.Fatal(err)
			}
			if kind == "first_head_publication" {
				fact.State = mergebot.PullRequestState{Head: "freshly-observed-moved-head"}
				fact.Known = true
			}
			ready, release := make(chan struct{}), make(chan struct{})
			unlock := sync.OnceFunc(func() { close(release) })
			type result struct {
				changed bool
				err     error
			}
			done := make(chan result, 1)
			go func() {
				defer close(done)
				close(ready)
				<-release
				changed, err := s.RetireStagingHalf(t.Context(), g.Repo, parent.ID, half, []mergebot.StagingPullFact{fact})
				done <- result{changed, err}
			}()
			defer func() { unlock(); <-done }()
			<-ready
			if kind == "changed_head_fact" || kind == "first_head_publication" {
				publish(parent.Members[0].Head)
			}
			var child mergebot.Staging
			if kind == "another_pod_started_half" {
				child = mergebot.Staging{Repo: g.Repo, ID: newID(t), Group: g.ID, HalfOf: parent.ID, BaseSHA: g.BaseSHA, Members: parent.Members[:1]}
				if ok, err := s.StartStaging(t.Context(), child, nil); err != nil || !ok {
					t.Fatal(ok, err)
				}
			}
			unlock()
			got := <-done
			if got.err != nil || got.changed != (kind == "unchanged_control") {
				t.Fatalf("retirement %s = %v %v", kind, got.changed, got.err)
			}
			var consumed []int
			if err := p.QueryRow(t.Context(), `select consumed_halves from merge_bot_stagings where id=$1`, parent.ID).Scan(&consumed); err != nil {
				t.Fatal(err)
			}
			want := 0
			if kind == "unchanged_control" || kind == "another_pod_started_half" {
				want = 1
			}
			if len(consumed) != want {
				t.Fatalf("stale observation changed another pod's half: %v", consumed)
			}
		})
	}
}
