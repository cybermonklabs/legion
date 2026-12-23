package main

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/loadtest/githubfake"
	"github.com/sjawhar/envoy/topology"
)

// productionRevisionsRow is the row of topology.Declared that production's topology apply makes
// the revisions stream and Dispatch's durable from.
func productionRevisionsRow(t *testing.T) topology.Store {
	t.Helper()
	for _, s := range topology.Declared() {
		if s.Stream != nil && s.Stream.Name == cievidence.RevisionsStream {
			return s
		}
	}
	t.Fatal("topology.Declared holds no revisions stream")
	return topology.Store{}
}

// The copy declares the revisions stream and Dispatch's durable from production's row, with the
// copy's replica count and byte limit and nothing else of its own: the same subjects, retention,
// discard, duplicate window and storage, and the same durable.
func TestTheCopysRevisionsStreamIsProductionsRowWithTheCopysReplicasAndLimit(t *testing.T) {
	t.Parallel()
	prod := productionRevisionsRow(t)
	row, err := ciRevisionsStore(1, 1<<30)
	if err != nil {
		t.Fatal(err)
	}
	s, p := row.Stream, prod.Stream
	if s.Name != p.Name || strings.Join(s.Subjects, ",") != strings.Join(p.Subjects, ",") || s.Retention != p.Retention ||
		s.Discard != p.Discard || s.Duplicates != p.Duplicates || s.Storage != p.Storage || s.MaxAge != p.MaxAge {
		t.Errorf("the copy's stream %+v differs from production's %+v beyond its replicas and limit", *s, *p)
	}
	if s.Replicas != 1 || s.MaxBytes != 1<<30 || p.Replicas == 1 || p.MaxBytes == 1<<30 {
		t.Errorf("the copy's stream has %d replicas and %d bytes, want 1 and 1 GiB (production's %d and %d)", s.Replicas, s.MaxBytes, p.Replicas, p.MaxBytes)
	}
	if len(row.Consumers) != 1 || len(prod.Consumers) != 1 {
		t.Fatalf("the copy declares %d consumers and production %d, want one each", len(row.Consumers), len(prod.Consumers))
	}
	c, pc := row.Consumers[0].Config, prod.Consumers[0].Config
	if c.Durable != cievidence.DispatchDurable || c.Durable != pc.Durable || c.AckPolicy != pc.AckPolicy ||
		c.FilterSubject != pc.FilterSubject || c.AckWait != pc.AckWait || c.Replicas != 1 {
		t.Errorf("the copy's durable %+v differs from production's %+v beyond its replicas", c, pc)
	}
	for _, bad := range []struct {
		replicas int
		maxBytes int64
	}{{0, 1 << 30}, {1, 0}} {
		if _, err := ciRevisionsStore(bad.replicas, bad.maxBytes); err == nil {
			t.Errorf("replicas %d and %d bytes made a stream, want a refusal", bad.replicas, bad.maxBytes)
		}
	}
}

// readRevisions binds Dispatch's durable as Dispatch's reader does, once the seed has declared
// it, and decodes and acknowledges each revision until ctx ends.
func readRevisions(ctx context.Context, t *testing.T, conn *natsgo.Conn) (func() []cievidence.Revision, func()) {
	js, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var got []cievidence.Revision
	done := make(chan struct{})
	go func() {
		defer close(done)
		var sub *natsgo.Subscription
		for sub == nil {
			if ctx.Err() != nil {
				return
			}
			if s, err := js.PullSubscribe(cievidence.RevisionsSubjects, cievidence.DispatchDurable, natsgo.Bind(cievidence.RevisionsStream, cievidence.DispatchDurable)); err == nil {
				sub = s
			} else {
				time.Sleep(20 * time.Millisecond)
			}
		}
		for ctx.Err() == nil {
			msgs, err := sub.Fetch(10, natsgo.MaxWait(200*time.Millisecond))
			if err != nil && !errors.Is(err, natsgo.ErrTimeout) {
				continue
			}
			for _, m := range msgs {
				rev, err := cievidence.DecodeRevision(m.Subject, m.Data)
				if err != nil {
					t.Errorf("the seed published no revision on %s: %v", m.Subject, err)
				}
				mu.Lock()
				got = append(got, rev)
				mu.Unlock()
				_ = m.Ack()
			}
		}
	}()
	return func() []cievidence.Revision {
		mu.Lock()
		defer mu.Unlock()
		return append([]cievidence.Revision(nil), got...)
	}, func() { <-done }
}

// The intake-record seed publishes each head's revision on its head's subject, holding the check
// runs the GitHub fake answers for it and no status, settled and complete, and returns once
// Dispatch's durable has taken every one; with no reader on the durable it fails, naming it.
func TestTheIntakeSeedPublishesEachHeadsRevisionAndWaitsForDispatchsDurable(t *testing.T) {
	t.Parallel()
	sample, err := githubfake.DefaultSample()
	if err != nil {
		t.Fatal(err)
	}
	heads := []prHead{
		{Repo: "acme/widgets", Number: 1001, SHA: githubfake.HeadSHA("acme/widgets", 1001), State: "open"},
		{Repo: "acme/widgets", Number: 1002, SHA: githubfake.HeadSHA("acme/widgets", 1002), State: "merged"},
		{Repo: "acme/gears.go", Number: 7, SHA: "0123456789abcdef0123456789abcdef01234567", State: "closed"},
	}

	_, url := testnats.Start(t)
	conn := testnats.Connect(t, url)
	ctx, cancel := context.WithCancel(context.Background())
	got, stopped := readRevisions(ctx, t, conn)
	published, err := seedCIRevisions(context.Background(), conn, heads, sample, ciSeedOptions{Replicas: 1, MaxBytes: 1 << 30, Wait: 30 * time.Second})
	cancel()
	stopped()
	if err != nil {
		t.Fatalf("seed: %v", err)
	}
	if published.Published != len(heads) {
		t.Errorf("the seed published %d revisions, want %d", published.Published, len(heads))
	}
	revisions := got()
	if len(revisions) != len(heads) {
		t.Fatalf("Dispatch's durable delivered %d revisions, want %d", len(revisions), len(heads))
	}
	for _, h := range heads {
		owner, repo, _ := strings.Cut(h.Repo, "/")
		var rev *cievidence.Revision
		for i := range revisions {
			if revisions[i].Head() == (cievidence.Head{Owner: owner, Repo: repo, SHA: h.SHA}) {
				rev = &revisions[i]
			}
		}
		if rev == nil {
			t.Errorf("no revision of %s@%s", h.Repo, h.SHA)
			continue
		}
		want := sample.HeadCheckRuns(h.Repo, h.SHA)
		if !rev.Settled || !rev.Complete || len(rev.Record.Statuses) != 0 || len(rev.Record.CheckRuns) != len(want) || len(want) == 0 {
			t.Errorf("the revision of %s holds %d runs and %d statuses (settled %t, complete %t), want the %d runs the fake answers, no status, settled and complete",
				h.Repo, len(rev.Record.CheckRuns), len(rev.Record.Statuses), rev.Settled, rev.Complete, len(want))
			continue
		}
		for i, run := range rev.Record.CheckRuns {
			if run.ID != want[i].ID || run.Name != want[i].Name || string(run.Conclusion) != want[i].Conclusion || run.CheckSuiteID != want[i].CheckSuiteID {
				t.Errorf("run %d of %s is %+v, want the fake's %+v", i, h.Repo, run, want[i])
			}
		}
	}

	_, unread := testnats.Start(t)
	_, err = seedCIRevisions(context.Background(), testnats.Connect(t, unread), heads, sample, ciSeedOptions{Replicas: 1, MaxBytes: 1 << 30, Wait: 2 * time.Second})
	if err == nil || !strings.Contains(err.Error(), cievidence.DispatchDurable) {
		t.Errorf("with no reader the seed returned %v, want an error naming %s", err, cievidence.DispatchDurable)
	}
}

// The read-back passes when a results read answers a published head from the copy, fails a head
// it answers read_failed (the copy holds no revision of it), and fails when no read named a
// published head, which shows nothing.
func TestTheReadBackFailsAHeadTheCopyHoldsNoRevisionOf(t *testing.T) {
	t.Parallel()
	const head = "1111111111111111111111111111111111111111"
	published := map[string]bool{head: true}
	answer := func(cases ...string) ciResultsAnswer {
		var a ciResultsAnswer
		for _, c := range cases {
			a.Checks = append(a.Checks, ciResultsCheck{CI: &ciResultsCI{Case: c, Commit: head}})
		}
		a.Checks = append(a.Checks, ciResultsCheck{}, ciResultsCheck{CI: &ciResultsCI{Case: "read_failed", Commit: "2222222222222222222222222222222222222222"}})
		return a
	}
	if err := ciReadBackVerdict(published, []ciResultsAnswer{answer("absent"), answer("pass")}); err != nil {
		t.Errorf("reads answered from the copy: %v, want a pass", err)
	}
	if err := ciReadBackVerdict(published, []ciResultsAnswer{answer("absent"), answer("read_failed")}); err == nil || !strings.Contains(err.Error(), head) {
		t.Errorf("a read_failed answer at a published head: %v, want an error naming it", err)
	}
	if err := ciReadBackVerdict(published, []ciResultsAnswer{answer()}); err == nil {
		t.Error("no read named a published head, and the read-back passed")
	}
}
