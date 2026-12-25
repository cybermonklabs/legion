package mergestate

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
)

var testPR = PullRequest{Owner: "cybermonklabs", Repo: "legion", Number: "6058"}

type staticSubscribers map[PullRequest][]string

func (s staticSubscribers) Sessions(p PullRequest) []string { return s[p] }

func (s staticSubscribers) Subscriptions() ([]Subscription, error) {
	var out []Subscription
	for p, sessions := range s {
		out = append(out, Subscription{PullRequest: p, Sessions: sessions})
	}
	return out, nil
}

func newTestListener(subs staticSubscribers) (*Listener, *memBucket, *memStream) {
	b, s := newMemBucket(), &memStream{stored: map[string]contracts.Envelope{}}
	return &Listener{Bucket: b, Subscribers: subs, Publisher: s, Log: slog.New(slog.DiscardHandler)}, b, s
}

func pullRequestBody(action, state, base string) map[string]any {
	return map[string]any{
		"action":       action,
		"repository":   map[string]any{"name": testPR.Repo, "owner": map[string]any{"login": testPR.Owner}},
		"pull_request": map[string]any{"number": float64(6058), "state": state, "base": map[string]any{"ref": base}},
	}
}

func readRecord(t *testing.T, b *memBucket, p PullRequest) (Record, bool) {
	t.Helper()
	value, _, err := b.Get(Key(p))
	if err != nil {
		return Record{}, false
	}
	r, err := decode(Key(p), value)
	if err != nil {
		t.Fatal(err)
	}
	return r, true
}

func TestAPullRequestDeliveryOwesAReadOnlyWithASubscriber(t *testing.T) {
	for _, tc := range []struct {
		name    string
		subs    staticSubscribers
		body    map[string]any
		owesNow bool
	}{
		{"synchronize with a subscriber", staticSubscribers{testPR: {"s1"}}, pullRequestBody("synchronize", "open", "main"), true},
		{"opened with a subscriber", staticSubscribers{testPR: {"s1"}}, pullRequestBody("opened", "open", "main"), true},
		{"ready for review with a subscriber", staticSubscribers{testPR: {"s1"}}, pullRequestBody("ready_for_review", "open", "main"), true},
		{"synchronize with no subscriber", staticSubscribers{}, pullRequestBody("synchronize", "open", "main"), false},
		{"a closed pull request with a subscriber", staticSubscribers{testPR: {"s1"}}, pullRequestBody("closed", "closed", "main"), true},
		{"a label", staticSubscribers{testPR: {"s1"}}, pullRequestBody("labeled", "open", "main"), false},
		{"an edit of the title", staticSubscribers{testPR: {"s1"}}, pullRequestBody("edited", "open", "main"), false},
		{"an edit of the base", staticSubscribers{testPR: {"s1"}}, func() map[string]any {
			b := pullRequestBody("edited", "open", "release")
			b["changes"] = map[string]any{"base": map[string]any{"ref": map[string]any{"from": "main"}}}
			return b
		}(), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l, b, _ := newTestListener(tc.subs)
			if err := l.Observe(context.Background(), "pull_request", tc.body); err != nil {
				t.Fatal(err)
			}
			r, kept := readRecord(t, b, testPR)
			if kept != tc.owesNow || (kept && !r.Owed) {
				t.Fatalf("record kept %t (owed %t), want a record that owes a read: %t", kept, r.Owed, tc.owesNow)
			}
			if kept && r.Base != tc.body["pull_request"].(map[string]any)["base"].(map[string]any)["ref"] {
				t.Fatalf("record base %q, want the delivery's", r.Base)
			}
		})
	}
}

func TestABasePushEnablesReadsOnlyForSubscribedPullRequestsOnThatBase(t *testing.T) {
	onMain, onRelease, closed, gone := testPR, PullRequest{Owner: "cybermonklabs", Repo: "legion", Number: "1"}, PullRequest{Owner: "cybermonklabs", Repo: "legion", Number: "2"}, PullRequest{Owner: "cybermonklabs", Repo: "legion", Number: "3"}
	subs := staticSubscribers{onMain: {"s1"}, onRelease: {"s2"}, closed: {"s3"}}
	l, b, _ := newTestListener(subs)
	for p, base := range map[PullRequest]string{onMain: "main", onRelease: "release", closed: "main", gone: "main"} {
		if _, _, err := update(b, p, true, func(r *Record) error {
			r.Base, r.Closed = base, p == closed
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	push := map[string]any{"ref": "refs/heads/main", "repository": map[string]any{"name": "legion", "owner": map[string]any{"login": "cybermonklabs"}}}
	if err := l.Observe(context.Background(), "push", push); err != nil {
		t.Fatal(err)
	}
	for p, want := range map[PullRequest]bool{onMain: true, onRelease: false, closed: false, gone: false} {
		r, _ := readRecord(t, b, p)
		if due := r.Due(l.now()); due != want {
			t.Errorf("pull request %s has an enabled read %t after a push to main, want %t", p.Number, due, want)
		}
		if wantOwed := p == onMain || p == gone; r.Owed != wantOwed {
			t.Errorf("pull request %s retained read work %t, want %t", p.Number, r.Owed, wantOwed)
		}
	}
}

func TestTheRecordDecidesOneEventForEachConfirmedHead(t *testing.T) {
	t0 := time.Date(2026, 11, 29, 3, 54, 33, 0, time.UTC)
	answer := func(head, mergeable string, seq uint64) Answer {
		return Answer{PullRequest: testPR, State: "OPEN", Head: head, Base: "main", Mergeable: mergeable, Seq: seq}
	}
	var r Record
	r.Owe("main")
	if r.Apply(answer("h1", Conflicting, 1), t0) || r.First == nil {
		t.Fatalf("the first CONFLICTING read decided an event or left no first read: %+v", r)
	}
	if r.Apply(answer("h1", Conflicting, 1), t0.Add(59*time.Second)) {
		t.Fatal("a second read 59 seconds after the first decided an event")
	}
	r.Apply(answer("h1", Mergeable, 1), t0.Add(70*time.Second))
	if r.Apply(answer("h1", Conflicting, 1), t0.Add(80*time.Second)) {
		t.Fatal("a CONFLICTING read after a MERGEABLE one confirmed across it")
	}
	if !r.Apply(answer("h1", Conflicting, 1), t0.Add(140*time.Second)) || r.Pending == nil || r.Standing == nil {
		t.Fatalf("two CONFLICTING reads a minute apart decided no event: %+v", r)
	}
	r.Published("h1", []string{"s1"})
	r.Owe("")
	if r.Apply(answer("h1", Conflicting, 2), t0.Add(10*time.Minute)) || r.Pending != nil {
		t.Fatalf("a told head was decided again: %+v", r)
	}
	if !slices.Equal(r.Told, []string{"h1"}) || r.Owed {
		t.Fatalf("told %v owed %t, want [h1] and no read owed", r.Told, r.Owed)
	}
}

func TestTheRecordKeepsATriggerAndWaitsOnUnknown(t *testing.T) {
	t0 := time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC)
	var r Record
	r.Owe("main")
	claim := r.Take(t0)
	r.Owe("")
	r.Apply(Answer{PullRequest: testPR, State: "OPEN", Head: "h", Mergeable: Mergeable, Seq: claim.Seq}, t0)
	if !r.Owed || !r.Due(t0) {
		t.Fatalf("an answer read before the push cleared the push's read: %+v", r)
	}
	r = Record{}
	r.Owe("main")
	for i := range 25 {
		if !r.Owed {
			t.Fatalf("the read was given up after %d unknown answers", i)
		}
		now := t0.Add(time.Duration(i) * LadderWait)
		if !r.Due(now) {
			t.Fatalf("the read is not due %s after the last unknown answer", LadderWait)
		}
		r.Apply(Answer{PullRequest: testPR, State: "OPEN", Head: "h", Mergeable: Unknown, Seq: r.Take(now).Seq}, now)
		if r.Due(now.Add(LadderWait - time.Second)) {
			t.Fatal("a read is due before LadderWait after an unknown answer")
		}
	}
	if !r.Owed {
		t.Fatal("the read was abandoned before GitHub computed the merge state")
	}
	r.Owe("")
	r.Apply(Answer{PullRequest: testPR, State: "MERGED", Head: "h", Seq: r.Take(t0).Seq}, t0)
	if !r.Closed || r.Due(t0.Add(time.Hour)) {
		t.Fatalf("a merged pull request is read again: %+v", r)
	}
}

func TestTheQueryReadsEachPullRequestUnderItsAlias(t *testing.T) {
	numbers := []string{"4206", "4230", "6058"}
	query := Query(numbers)
	for _, n := range numbers {
		if !strings.Contains(query, "p"+n+": pullRequest(number: "+n+") { "+pullFields+" }") {
			t.Fatalf("the query %q reads no alias of %s", query, n)
		}
	}
	body := []byte(`{"data":{"repository":{"p4206":{"number":4206,"state":"OPEN","headRefOid":"d03c37e174","baseRefName":"main","mergeable":"CONFLICTING"},"p4230":null,"p6058":{"number":6058,"state":"OPEN","headRefOid":"8f59019a90","baseRefName":"main","mergeable":"UNKNOWN"}}},"errors":[{"message":"not found","path":["repository","p4230"]}]}`)
	answers, err := ParseAnswer("cybermonklabs", "legion", numbers, body)
	if err != nil {
		t.Fatal(err)
	}
	if len(answers) != 2 || answers["4206"].Mergeable != Conflicting || answers["4206"].Head != "d03c37e174" || answers["6058"].Mergeable != Unknown {
		t.Fatalf("answers %+v", answers)
	}
	if _, err := ParseAnswer("cybermonklabs", "legion", numbers, []byte(`{"data":{"repository":null},"errors":[{"message":"Could not resolve"}]}`)); err == nil {
		t.Fatal("a refused repository answered no error")
	}
	for _, bad := range [][]string{nil, {"1", "2", "3", "4", "5", "6"}, {"1) { x } p2: y(number: 2"}} {
		if CheckNumbers(bad) == nil {
			t.Errorf("CheckNumbers(%q) refused nothing", bad)
		}
	}
}

func TestTheReaderReadsDueRecordsFiveToAQuery(t *testing.T) {
	now := time.Date(2026, 11, 29, 3, 54, 33, 0, time.UTC)
	b := newMemBucket()
	var numbers []string
	for n := 1; n <= 12; n++ {
		p := PullRequest{Owner: "cybermonklabs", Repo: "legion", Number: strconv.Itoa(n)}
		numbers = append(numbers, p.Number)
		if _, _, err := update(b, p, true, func(r *Record) error { r.Owe("main"); return nil }); err != nil {
			t.Fatal(err)
		}
	}
	gh := &countingGitHub{fail: numbers[0]}
	reader := &Reader{Bucket: func() (Bucket, error) { return b, nil }, GitHub: gh, Now: func() time.Time { return now }, Log: slog.New(slog.DiscardHandler)}
	reader.Pass(context.Background())
	if !slices.Equal(gh.sizes, []int{5, 5, 2}) {
		t.Fatalf("query sizes %v, want [5 5 2]", gh.sizes)
	}
	failed, _ := readRecord(t, b, PullRequest{Owner: "cybermonklabs", Repo: "legion", Number: numbers[0]})
	if !failed.Owed || failed.Due(now) || !failed.Due(now.Add(LadderWait)) || failed.Claim != nil {
		t.Fatalf("the record GitHub did not answer: %+v", failed)
	}
	read, _ := readRecord(t, b, PullRequest{Owner: "cybermonklabs", Repo: "legion", Number: numbers[1]})
	if read.Owed || read.First == nil || read.Claim != nil {
		t.Fatalf("a record GitHub answered CONFLICTING: %+v", read)
	}
}

type countingGitHub struct {
	sizes []int
	fail  string
}

func (g *countingGitHub) MergeStates(_ context.Context, owner, repo string, numbers []string) (map[string]Answer, error) {
	if err := CheckNumbers(numbers); err != nil {
		return nil, err
	}
	g.sizes = append(g.sizes, len(numbers))
	out := map[string]Answer{}
	for _, n := range numbers {
		if n != g.fail {
			out[n] = Answer{PullRequest: PullRequest{Owner: owner, Repo: repo, Number: n}, State: "OPEN", Head: "h" + n, Base: "main", Mergeable: Conflicting}
		}
	}
	return out, nil
}

func TestTheEventAndItsCopyCarryKeysTheStreamDeduplicatesBy(t *testing.T) {
	e := Event{Head: "8f59019a90", Base: "main", ConfirmedAt: 1764388473000}
	env := Envelope(testPR, e)
	if env.Topic != "notifications.github.cybermonklabs.legion.pr.6058.merge_state" {
		t.Fatalf("topic %q", env.Topic)
	}
	if err := env.Validate(); err != nil || !contracts.DedupeKeyNamesTheUpstreamEvent(env) {
		t.Fatalf("the event %+v is invalid (%v) or not deduplicated by the stream", env, err)
	}
	if again := Envelope(testPR, e); again.DedupeKey != env.DedupeKey {
		t.Fatalf("two publishes of one head carry two keys: %q and %q", env.DedupeKey, again.DedupeKey)
	}
	if other := Envelope(testPR, Event{Head: "6147380a04", Base: "main", ConfirmedAt: 1}); other.DedupeKey == env.DedupeKey {
		t.Fatal("two heads share one dedupe key")
	}
	copied := Copy(testPR, e, "ses_late")
	if copied.Topic != contracts.LegacyAgentSubject("ses_late") || !contracts.DedupeKeyNamesTheUpstreamEvent(copied) || copied.Validate() != nil {
		t.Fatalf("the copy %+v is not a deduplicated direct message to the session", copied)
	}
	if Copy(testPR, e, "ses_late").DedupeKey != copied.DedupeKey || Copy(testPR, e, "ses_other").DedupeKey == copied.DedupeKey {
		t.Fatal("a copy's key does not name its session and head")
	}
}

func TestASubscriptionNamesAPullRequestByItsNumber(t *testing.T) {
	for pattern, want := range map[string]bool{
		"notifications.github.cybermonklabs.legion.pr.6058.>":           true,
		"notifications.github.cybermonklabs.legion.pr.6058.*":           true,
		"notifications.github.cybermonklabs.legion.pr.6058.merge_state": true,
		"notifications.github.cybermonklabs.legion.pr.6058.checks":      false,
		"notifications.github.cybermonklabs.legion.pr.*.>":              false,
		"notifications.github.cybermonklabs.legion.pr.>":                false,
		"notifications.github.>":                                        false,
		"notifications.github.cybermonklabs.legion.pr.06058.>":          false,
		"notifications.github.*.legion.pr.6058.>":                       false,
	} {
		p, ok := NamesPullRequest(pattern)
		if ok != want || (ok && p != testPR) {
			t.Errorf("NamesPullRequest(%q) = %+v, %t; want %t", pattern, p, ok, want)
		}
	}
}

func TestALateSubscriberGetsOneCopy(t *testing.T) {
	now := time.Date(2026, 11, 29, 5, 2, 42, 0, time.UTC)
	l, b, s := newTestListener(staticSubscribers{testPR: {"s1"}})
	if _, _, err := update(b, testPR, true, func(r *Record) error {
		r.Owe("main")
		r.Apply(Answer{PullRequest: testPR, State: "OPEN", Head: "h", Base: "main", Mergeable: Conflicting, Seq: r.Take(now).Seq}, now)
		r.Apply(Answer{PullRequest: testPR, State: "OPEN", Head: "h", Base: "main", Mergeable: Conflicting, Seq: r.Take(now).Seq}, now.Add(ConfirmWait))
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := l.PublishPending(context.Background()); err != nil {
		t.Fatal(err)
	}
	l.Subscribers = staticSubscribers{testPR: {"s1", "s2"}}
	for range 2 {
		if err := l.Scan(); err != nil {
			t.Fatal(err)
		}
	}
	var topics []string
	for _, env := range s.stored {
		topics = append(topics, env.Topic)
	}
	slices.Sort(topics)
	want := []string{contracts.LegacyAgentSubject("s1"), contracts.LegacyAgentSubject("s2")}
	slices.Sort(want)
	if !slices.Equal(topics, want) {
		t.Fatalf("stored %v, want the event and one copy to s2: %v", topics, want)
	}
	if _, _, err := update(b, testPR, false, func(r *Record) error {
		r.Owe("")
		r.Apply(Answer{PullRequest: testPR, State: "OPEN", Head: "h", Base: "main", Mergeable: Mergeable, Seq: r.Take(now).Seq}, now)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	l.Subscribers = staticSubscribers{testPR: {"s1", "s2", "s3"}}
	if err := l.Scan(); err != nil {
		t.Fatal(err)
	}
	if len(s.stored) != 2 {
		t.Fatalf("a head read clean was copied to a later session: %d stored", len(s.stored))
	}
}

func TestAFailedPublishKeepsTheEventPending(t *testing.T) {
	l, b, _ := newTestListener(staticSubscribers{testPR: {"s1"}})
	l.Publisher = failingPublisher{}
	if _, _, err := update(b, testPR, true, func(r *Record) error {
		r.Pending = &Event{Head: "h", Base: "main", ConfirmedAt: 1}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := l.PublishPending(context.Background()); err == nil {
		t.Fatal("a failed publish answered no error")
	}
	if r, _ := readRecord(t, b, testPR); r.Pending == nil {
		t.Fatal("a failed publish cleared the pending event")
	}
}

type failingPublisher struct{}

func (failingPublisher) Publish(contracts.Envelope) error { return errors.New("the bus refused it") }

func TestTheRecordKeyIsItsOwn(t *testing.T) {
	key := Key(PullRequest{Owner: "a.b", Repo: "c", Number: "7"})
	if key != "merge.a=b.c.pr7.state" || !IsKey(key) {
		t.Fatalf("key %q", key)
	}
	for _, other := range []string{"merge.c.pr7.abc", "verify.a.c.pr7.abc", "merge.c.pr7.abc.def"} {
		if IsKey(other) {
			t.Errorf("IsKey(%q) is true", other)
		}
	}
	if !keyMatches(RepositoryKeys("a.b", "c"), key) || !keyMatches(AllKeys, key) {
		t.Fatalf("the filters do not name %q", key)
	}
}

func TestAStartupRefreshReadsOnlySubscribedCanonicalRecords(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                                       string
		subscribed, standing, closed, moved, topic bool
	}{
		{"standing", true, true, false, false, false},
		{"clean", true, false, false, false, false},
		{"closed", true, false, true, false, false},
		{"unsubscribed", false, true, false, false, false},
		{"moved", true, true, false, true, false},
		{"resolved discovery", true, false, false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := testPR
			p.TopicOnly = tc.topic
			subs := staticSubscribers{}
			if tc.subscribed {
				subs[p] = []string{"s1"}
			}
			l, bucket, _ := newTestListener(subs)
			now := time.Unix(100, 0)
			l.Now = func() time.Time { return now }
			_, _, err := update(bucket, p, true, func(r *Record) error {
				r.OwedSeq, r.Closed, r.Resolved = 9, tc.closed, tc.topic
				r.Told = []string{"old-head"}
				r.Delivered = map[string][]string{"old-head": {"s1"}}
				r.InterestUntil = now.Add(-time.Minute).UnixMilli()
				if tc.standing {
					r.Standing = &Event{Head: "old-head", Base: "main"}
				}
				if tc.moved {
					to := testPR
					to.Repo = "renamed"
					r.MovedTo = &to
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := l.RefreshSubscribed(t.Context()); err != nil {
				t.Fatal(err)
			}
			r, kept := readRecord(t, bucket, p)
			wantRead := tc.subscribed && !tc.moved && !tc.topic
			if !kept || r.Owed != wantRead || r.Due(now) != wantRead {
				t.Fatalf("kept=%t owed=%t due=%t, want a fresh read=%t", kept, r.Owed, r.Due(now), wantRead)
			}
			wantSeq := uint64(9)
			if wantRead {
				wantSeq++
			}
			if r.OwedSeq != wantSeq || !slices.Equal(r.Told, []string{"old-head"}) || !slices.Equal(r.Delivered["old-head"], []string{"s1"}) {
				t.Fatalf("startup changed sent identity or did not advance the owed sequence: %+v", r)
			}
		})
	}
}

type countedScans struct {
	staticSubscribers
	scans chan struct{}
}

func (s countedScans) Subscriptions() ([]Subscription, error) {
	select {
	case s.scans <- struct{}{}:
	default:
	}
	return s.staticSubscribers.Subscriptions()
}

func TestRunScansAtScanEveryInPlaceOfScanInterval(t *testing.T) {
	t.Parallel()
	subs := countedScans{staticSubscribers{}, make(chan struct{}, 1)}
	l, _, _ := newTestListener(nil)
	l.Subscribers, l.ScanEvery, l.PublishEvery = subs, 10*time.Millisecond, time.Hour
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		l.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	bound := time.After(5 * time.Second)
	for scan := 1; scan <= 2; scan++ {
		select {
		case <-subs.scans:
		case <-bound:
			t.Fatalf("Run made %d scans in 5s with ScanEvery 10ms, want 2: it scans at ScanInterval (%s)", scan-1, ScanInterval)
		}
	}
}

func TestAReaderPassSchedulesTheNextAtPassEvery(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_800_000_000, 0)
	for _, row := range []struct {
		name  string
		every time.Duration
		want  time.Duration
	}{
		{name: "PassEvery unset", want: PassInterval},
		{name: "PassEvery 3s", every: 3 * time.Second, want: 3 * time.Second},
	} {
		r := &Reader{PassEvery: row.every, Now: func() time.Time { return now }, Log: slog.New(slog.DiscardHandler),
			Bucket: func() (Bucket, error) { return nil, errors.New("the bucket is not bound") }}
		if next := r.Pass(t.Context()); !next.Equal(now.Add(row.want)) {
			t.Errorf("%s: the next pass is due %s after this one, want %s", row.name, next.Sub(now), row.want)
		}
	}
}
