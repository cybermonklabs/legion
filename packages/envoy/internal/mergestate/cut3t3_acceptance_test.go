package mergestate

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
)

func cut3Scan(t *testing.T, l *Listener) {
	t.Helper()
	if err := l.Scan(); err != nil {
		t.Fatal(err)
	}
}

func TestCut3AcceptanceQuietScansOnJetStream(t *testing.T) {
	conn := testnats.Connect(t, testnats.URL(t))
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	client := mergeConnection{conn, js}
	if err := Open(t.Context(), client, 1); err != nil {
		t.Fatal(err)
	}
	kv, err := js.KeyValue(bus.MergeStateBucket)
	if err != nil {
		t.Fatal(err)
	}
	p := PullRequest{Owner: "acme", Repo: "site", Number: "993663"}
	l, _, _ := newTestListener(staticSubscribers{p: {"session"}})
	bound := &Bound{Client: client}
	l.Bucket = bound
	start := time.Unix(1_900_000_000, 0)
	now := start
	l.Now = func() time.Time { return now }
	cut3Scan(t, l)
	g := &namespaceGitHub{}
	r := Reader{Bucket: func() (Bucket, error) { return bound, nil }, GitHub: g, Now: l.Now}
	r.Pass(t.Context())
	if !slices.Equal(g.seen, []PullRequest{p}) {
		t.Fatalf("RESULT quiet UNKNOWN: reader calls %v, want one read of %v", g.seen, p)
	}
	entry := func() (Record, uint64) {
		t.Helper()
		e, err := kv.Get(Key(p))
		if err != nil {
			t.Fatal(err)
		}
		record, err := decode(e.Key(), e.Value())
		if err != nil {
			t.Fatal(err)
		}
		return record, e.Revision()
	}
	streamSequence := func() uint64 {
		t.Helper()
		info, err := js.StreamInfo("KV_" + bus.MergeStateBucket)
		if err != nil {
			t.Fatal(err)
		}
		return info.State.LastSeq
	}
	initial, revision := entry()
	baseline := streamSequence()
	if baseline == 0 || revision != baseline || initial.Owed || initial.InterestUntil <= now.UnixMilli() {
		t.Fatalf("RESULT quiet UNKNOWN: setup did not leave a settled subscribed record at the stream tip: seq=%d revision=%d record=%+v", baseline, revision, initial)
	}
	var writes []time.Duration
	var lapses int
	for scan := 1; scan <= 120; scan++ {
		now = start.Add(time.Duration(scan) * 30 * time.Second)
		cut3Scan(t, l)
		record, next := entry()
		if record.InterestUntil <= now.UnixMilli() {
			lapses++
		}
		if next != revision {
			writes = append(writes, now.Sub(start))
			revision = next
		}
	}
	minGap := time.Hour
	for i := 1; i < len(writes); i++ {
		minGap = min(minGap, writes[i]-writes[i-1])
	}
	messages := streamSequence() - baseline
	t.Logf("quiet scans=120 span=%s JetStream_messages=%d revision_delta=%d scans_with_writes=%d min_gap=%s lapses=%d", now.Sub(start), messages, revision-baseline, len(writes), minGap, lapses)
	if messages != uint64(len(writes)) || messages != revision-baseline {
		t.Fatalf("RESULT quiet FAIL: stream and per-key writes disagree or a scan wrote more than once: %v", writes)
	}
	if messages < 2 || messages > 12 || minGap < 5*time.Minute || lapses != 0 {
		t.Fatalf("RESULT quiet FAIL: writes=%d min_gap=%s lapses=%d, want 2–12 writes at least 5m apart and no lapses", messages, minGap, lapses)
	}
	t.Logf("RESULT quiet PASS: %d JetStream messages, minimum gap %s", messages, minGap)
}

func TestCut3AcceptanceDepartureWithinTenMinutes(t *testing.T) {
	start := time.Unix(1_900_000_000, 0)
	now := start
	topic := PullRequest{Owner: "acme", Repo: "unresolved", Number: "2", TopicOnly: true}
	stays := PullRequest{Owner: "acme", Repo: "stays", Number: "3"}
	subs := staticSubscribers{testPR: {"leaves"}, topic: {"leaves"}, stays: {"stays"}}
	l, b, _ := newTestListener(subs)
	l.Now = func() time.Time { return now }
	cut3Scan(t, l)
	for _, p := range []PullRequest{testPR, topic, stays} {
		if record, ok := readRecord(t, b, p); !ok || !record.Due(now) || !record.Owed {
			t.Fatalf("RESULT departure UNKNOWN: %v was not due with work owed before departure", p)
		}
	}
	delete(subs, testPR)
	delete(subs, topic)
	var canonicalStops, topicStops time.Duration
	for scan := 1; scan <= 21; scan++ {
		now = start.Add(time.Duration(scan) * 30 * time.Second)
		cut3Scan(t, l)
		canonical, kept := readRecord(t, b, testPR)
		if !kept || !canonical.Owed {
			t.Fatalf("RESULT departure FAIL: canonical record or its owed work disappeared at %s", now.Sub(start))
		}
		if !canonical.Due(now) && canonicalStops == 0 {
			canonicalStops = now.Sub(start)
		}
		if tr, ok := readRecord(t, b, topic); (!ok || !tr.Due(now)) && topicStops == 0 {
			topicStops = now.Sub(start)
		}
		if now.Sub(start) >= 10*time.Minute {
			if canonical.Due(now) {
				t.Errorf("RESULT departure FAIL: departed canonical record still due at %s", now.Sub(start))
			}
			if _, _, err := b.Get(Key(topic)); !errors.Is(err, nats.ErrKeyNotFound) {
				t.Errorf("RESULT departure FAIL: expired topic record remains at %s (get error %v)", now.Sub(start), err)
			}
		}
	}
	g := &namespaceGitHub{}
	r := Reader{Bucket: func() (Bucket, error) { return b, nil }, GitHub: g, Now: l.Now}
	r.Pass(t.Context())
	if !slices.Contains(g.seen, stays) {
		t.Fatalf("RESULT departure UNKNOWN: Reader.Pass could not read the control pull request that kept its subscriber: %v", g.seen)
	}
	if !slices.Equal(g.seen, []PullRequest{stays}) {
		t.Fatalf("RESULT departure FAIL: reader calls %v, want only %v", g.seen, stays)
	}
	if !t.Failed() {
		t.Logf("RESULT departure PASS: first scan with no read due, canonical=%s topic=%s; only the continuing subscription reached GitHub after 10m", canonicalStops, topicStops)
	}
}

type cut3FoldedSubscriber struct{ subject PullRequest }

func (s cut3FoldedSubscriber) Sessions(p PullRequest) []string {
	if strings.EqualFold(Topic(s.subject), Topic(p)) {
		return []string{"session"}
	}
	return nil
}

func (s cut3FoldedSubscriber) Subscriptions() ([]Subscription, error) {
	return []Subscription{{PullRequest: s.subject, Sessions: s.Sessions(s.subject)}}, nil
}

func TestCut3AcceptanceConfirmationAfterScan(t *testing.T) {
	for _, name := range []string{"site", "Site"} {
		t.Run(name, func(t *testing.T) {
			subject, ok := NamesPullRequest("notifications.github.acme.site.pr.4.>")
			if !ok {
				t.Fatalf("RESULT confirmation UNKNOWN: topic did not parse as a repository subscription: %+v", subject)
			}
			subject.TopicOnly = true
			canonical := PullRequest{Owner: "acme", Repo: name, Number: "4"}
			l, b, _ := newTestListener(nil)
			l.Subscribers = cut3FoldedSubscriber{subject}
			start := time.Unix(1_900_000_000, 0)
			now := start
			l.Now = func() time.Time { return now }
			cut3Scan(t, l)
			g := &namespaceGitHub{conflicts: true}
			catalog := &mergeCatalog{repositories: []string{"acme/" + name}}
			r := Reader{Bucket: func() (Bucket, error) { return b, nil }, GitHub: g, Now: l.Now,
				NewResolver: func() RepositoryResolver { return NewRepositoryResolver(catalog) }}
			r.Pass(t.Context())
			r.Pass(t.Context())
			first, _ := readRecord(t, b, canonical)
			if !slices.Equal(g.seen, []PullRequest{canonical}) || first.First == nil || first.Standing != nil || first.InterestUntil <= start.Add(time.Minute).UnixMilli() {
				t.Fatalf("RESULT confirmation UNKNOWN: first conflicting read did not leave enough interest to confirm: reads=%v record=%+v", g.seen, first)
			}
			now = start.Add(30 * time.Second)
			cut3Scan(t, l)
			mid, kept := readRecord(t, b, canonical)
			ahead := time.UnixMilli(mid.InterestUntil).Sub(now)
			now = start.Add(time.Minute)
			r.Pass(t.Context())
			confirmed, _ := readRecord(t, b, canonical)
			if !kept || ahead <= 0 || !slices.Equal(g.seen, []PullRequest{canonical, canonical}) || confirmed.Standing == nil || confirmed.Standing.Head != "head" {
				t.Fatalf("RESULT confirmation FAIL: canonical=%v kept=%v interest_after_scan=%s reads=%v standing=%+v", canonical, kept, ahead, g.seen, confirmed.Standing)
			}
			t.Logf("RESULT confirmation PASS: canonical=%v interest_after_scan=%s reads=%d confirmed_head=%s", canonical, ahead, len(g.seen), confirmed.Standing.Head)
		})
	}
}
