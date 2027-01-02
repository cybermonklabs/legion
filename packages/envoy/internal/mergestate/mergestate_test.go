package mergestate

import (
	"context"
	"encoding/json"
	"errors"
	"hash/fnv"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logtest"
)

var testPR = PullRequest{Owner: "cybermonklabs", Repo: "legion", Number: "6058"}

type staticSubscribers map[PullRequest][]string

func (s staticSubscribers) Read(context.Context, ...PullRequest) (Followers, error) { return s, nil }

func (staticSubscribers) Whole() bool { return true }

func (s staticSubscribers) Sessions(p PullRequest) []string { return s[p] }

func (s staticSubscribers) Subscriptions() ([]Subscription, error) {
	var out []Subscription
	for p, sessions := range s {
		out = append(out, Subscription{PullRequest: p, Sessions: sessions})
	}
	return out, nil
}

func everyFollower(l *Listener) func() (Followers, error) {
	return func() (Followers, error) { return l.Subscribers.Read(context.Background()) }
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

func readRecord(t testing.TB, b *memBucket, p PullRequest) (Record, bool) {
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
	if err := l.WorkPushes(context.Background()); err != nil {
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
	r.Published("h1")
	r.recordDelivery("h1", "s1")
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
	now := t0
	answerUnknown := func(after string, waits ...time.Duration) {
		t.Helper()
		for i, wait := range waits {
			r.Apply(Answer{PullRequest: testPR, State: "OPEN", Head: "h", Mergeable: Unknown, Seq: r.Take(now).Seq}, now)
			if early := now.Add(wait - time.Millisecond); r.Due(early) || !r.Due(now.Add(wait)) {
				t.Fatalf("unknown answer %d after %s: %+v, want a read due in %s", i+1, after, r, wait)
			}
			now = now.Add(wait)
		}
	}
	ladder := []time.Duration{4 * time.Second, 8 * time.Second, 16 * time.Second, LadderWait, LadderWait}
	for range 20 {
		ladder = append(ladder, LadderWait)
	}
	r.Owe("main")
	answerUnknown("a trigger", ladder...)
	r.Owe("main")
	answerUnknown("a second trigger", ladder[:2]...)
	r.Take(now)
	r.Fail(now, LadderWait)
	now = now.Add(LadderWait)
	answerUnknown("a read that failed", ladder[:2]...)
	r.Owe("")
	r.Apply(Answer{PullRequest: testPR, State: "MERGED", Head: "h", Seq: r.Take(t0).Seq}, t0)
	if !r.Closed || r.Due(t0.Add(time.Hour)) {
		t.Fatalf("a merged pull request is read again: %+v", r)
	}
}

func TestTheQueryReadsEachPullRequestUnderItsAlias(t *testing.T) {
	merged := PullRequest{Owner: "cybermonklabs", Repo: "legion", Number: "6932"}
	missing := PullRequest{Owner: "cybermonklabs", Repo: "legion", Number: "2147483647"}
	elsewhere := PullRequest{Owner: "cybermonklabs", Repo: "no-such-repo", Number: "1"}
	pulls := []PullRequest{merged, elsewhere, missing}
	query, variables := Query(pulls)
	want := map[string]any{"o0": "cybermonklabs", "n0": "legion", "o1": "cybermonklabs", "n1": "no-such-repo"}
	if !maps.Equal(variables, want) {
		t.Fatalf("variables %v, want %v", variables, want)
	}
	for _, part := range []string{
		"r0: repository(owner: $o0, name: $n0) { p6932: pullRequest(number: 6932) { " + pullFields + " } p2147483647: pullRequest(number: 2147483647) { " + pullFields + " } }",
		"r1: repository(owner: $o1, name: $n1) { p1: pullRequest(number: 1) { " + pullFields + " } }",
	} {
		if !strings.Contains(query, part) {
			t.Fatalf("the query %q lacks %q", query, part)
		}
	}
	if strings.Contains(query, "cybermonklabs") || strings.Contains(query, "legion") || strings.Contains(query, "no-such-repo") {
		t.Fatalf("the query's text names an owner or a repository: %q", query)
	}

	body := []byte(`{"data":{"r0":{"p6932":{"number":6932,"state":"MERGED","headRefOid":"ffa1fd7d725ae40aa2236e81bd762ef752b05bd9","baseRefName":"main","mergeable":"UNKNOWN"},"p2147483647":null},"r1":null},"errors":[{"type":"NOT_FOUND","path":["r1"],"locations":[{"line":1,"column":262}],"message":"Could not resolve to a Repository with the name 'cybermonklabs/no-such-repo'."},{"type":"NOT_FOUND","path":["r0","p2147483647"],"locations":[{"line":1,"column":170}],"message":"Could not resolve to a PullRequest with the number of 2147483647."}]}`)
	answers, err := ParseAnswer(pulls, body)
	if err != nil {
		t.Fatal(err)
	}
	if got := answers[merged]; got.Err != nil || got.PullRequest != merged || got.State != "MERGED" || got.Head != "ffa1fd7d725ae40aa2236e81bd762ef752b05bd9" || got.Base != "main" {
		t.Errorf("#6932 = %+v, want it merged at its head", got)
	}
	for p, message := range map[PullRequest]string{missing: "PullRequest with the number of 2147483647", elsewhere: "Repository with the name"} {
		if got := answers[p]; got.Err == nil || !strings.Contains(got.Err.Error(), message) || got.State != "" {
			t.Errorf("%s#%s = %+v, want GitHub's own reason %q and no state", p.Repo, p.Number, got, message)
		}
	}
	if answers, err := ParseAnswer(pulls, []byte(`{"data":null,"errors":[{"message":"Something went wrong"}]}`)); err == nil || answers != nil || !strings.Contains(err.Error(), "Something went wrong") {
		t.Errorf("a refused query answered %v, %v; want GitHub's error and no answers", answers, err)
	}
	for name, tc := range map[string]struct {
		errors  string
		refused bool
	}{
		"each does not exist": {`{"type":"NOT_FOUND","path":["r0","p6932"],"message":"no such"},{"type":"NOT_FOUND","path":["r0","p2147483647"],"message":"no such"},{"type":"NOT_FOUND","path":["r1"],"message":"no such"}`, false},
		"one is refused":      {`{"type":"NOT_FOUND","path":["r0","p6932"],"message":"no such"},{"type":"RESOURCE_LIMITS_EXCEEDED","path":["r0","p2147483647"],"message":"too much"},{"type":"NOT_FOUND","path":["r1"],"message":"no such"}`, true},
		"one has no error":    {`{"type":"NOT_FOUND","path":["r0","p6932"],"message":"no such"},{"type":"NOT_FOUND","path":["r1"],"message":"no such"}`, true},
	} {
		answers, err := ParseAnswer(pulls, []byte(`{"data":{"r0":{"p6932":null,"p2147483647":null},"r1":null},"errors":[`+tc.errors+`]}`))
		if refused := err != nil && answers == nil; refused != tc.refused || !refused && len(answers) != len(pulls) {
			t.Errorf("no pull request can be read and %s: %v, %v; want the query to fail: %t", name, answers, err, tc.refused)
		}
	}

	tooMany := make([]PullRequest, QueryChunk+1)
	for i := range tooMany {
		tooMany[i] = PullRequest{Owner: "acme", Repo: "widgets", Number: strconv.Itoa(i + 1)}
	}
	if err := CheckPulls(tooMany[:QueryChunk]); err != nil {
		t.Errorf("CheckPulls refused %d pull requests: %v", QueryChunk, err)
	}
	for name, bad := range map[string][]PullRequest{
		"none": nil, "one too many": tooMany, "a number that is a query": {{Owner: "acme", Repo: "widgets", Number: "1) { x } p2: y(number: 2"}},
	} {
		if CheckPulls(bad) == nil {
			t.Errorf("CheckPulls accepted %s", name)
		}
	}
}

func TestTheReaderReadsDueRecordsAHundredToAQuery(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 29, 3, 54, 33, 0, time.UTC)
	b := newMemBucket()
	other := PullRequest{Owner: "acme", Repo: "widgets", Number: "1"}
	pulls := []PullRequest{other}
	for n := 1; n <= QueryChunk+1; n++ {
		repo := "legion"
		if n%2 == 0 {
			repo = "infra"
		}
		pulls = append(pulls, PullRequest{Owner: "cybermonklabs", Repo: repo, Number: strconv.Itoa(n)})
	}
	for _, p := range pulls {
		if _, _, err := update(b, p, true, func(r *Record) error { r.Owe("main"); return nil }); err != nil {
			t.Fatal(err)
		}
	}
	unanswered := PullRequest{Owner: "cybermonklabs", Repo: "legion", Number: "1"}
	gh := &countingGitHub{fail: unanswered}
	reader := &Reader{Bucket: func() (Bucket, error) { return b, nil }, GitHub: gh, Installation: byOwner, Now: func() time.Time { return now }, Log: slog.New(slog.DiscardHandler)}
	for range 4 {
		now = now.Add(PassInterval)
		reader.Pass(context.Background())
	}
	sizes := []int{}
	for _, asked := range gh.asked {
		sizes = append(sizes, len(asked))
		for _, p := range asked {
			if p.Owner != asked[0].Owner {
				t.Errorf("one query names %s and %s, which have an installation each", asked[0].Owner, p.Owner)
			}
		}
	}
	slices.Sort(sizes)
	if !slices.Equal(sizes, []int{1, 1, QueryChunk}) {
		t.Fatalf("query sizes %v, want one of %d and two of 1", sizes, QueryChunk)
	}
	failed, _ := readRecord(t, b, unanswered)
	if !failed.Owed || failed.NextReadAt == 0 || failed.Claim != nil {
		t.Fatalf("the record GitHub did not answer: %+v", failed)
	}
	read, _ := readRecord(t, b, other)
	if read.Owed || read.First == nil || read.Claim != nil {
		t.Fatalf("a record GitHub answered CONFLICTING: %+v", read)
	}
}

type countingGitHub struct {
	asked [][]PullRequest
	fail  PullRequest
}

func (g *countingGitHub) MergeStates(_ context.Context, _ int64, pulls []PullRequest) (Read, error) {
	if err := CheckPulls(pulls); err != nil {
		return Read{}, err
	}
	g.asked = append(g.asked, slices.Clone(pulls))
	read := readEach(pulls, Answer{State: "OPEN", Head: "h", Base: "main", Mergeable: Conflicting})
	delete(read.Answers, g.fail)
	return read, nil
}

func ownerID(owner string) int64 {
	sum := fnv.New32a()
	_, _ = sum.Write([]byte(strings.ToLower(owner)))
	return int64(sum.Sum32()) + 1
}

func byOwner(_ context.Context, owner, _ string) (int64, error) { return ownerID(owner), nil }

func readEach(pulls []PullRequest, answer Answer) Read {
	read := Read{Answers: make(map[PullRequest]Answer, len(pulls)), Sent: true}
	for _, p := range pulls {
		answer.PullRequest = p
		read.Answers[p] = answer
	}
	return read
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
		"notifications.github.cybermonklabs.legion\x01.pr.6058.>":       false,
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

func pendingConflict(t *testing.T, b *memBucket, p PullRequest) Event {
	t.Helper()
	event := Event{Head: "h", Base: "main", ConfirmedAt: 1}
	if _, _, err := update(b, p, true, func(r *Record) error {
		r.Pending = &event
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return event
}

func TestAFailedPublishKeepsTheEventPending(t *testing.T) {
	for _, tc := range []struct {
		name string
		fail func(*Listener)
	}{
		{"on the agent subject", func(l *Listener) { l.Publisher = failingPublisher{} }},
		{"on the merge-state form", func(l *Listener) { l.Forms = failingPublisher{} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l, b, _ := newTestListener(staticSubscribers{testPR: {"s1"}})
			tc.fail(l)
			pendingConflict(t, b, testPR)
			if err := l.PublishPending(context.Background()); err == nil {
				t.Fatal("a failed publish answered no error")
			}
			if r, _ := readRecord(t, b, testPR); r.Pending == nil {
				t.Fatal("a failed publish cleared the pending event")
			}
		})
	}
}

type failingPublisher struct{}

func (failingPublisher) Publish(contracts.Envelope) error { return errors.New("the bus refused it") }

func (failingPublisher) PublishStoredAs(context.Context, string, contracts.Envelope, string) error {
	return errors.New("the bus refused it")
}

type formCopy struct {
	subject, msgID string
	item           contracts.Envelope
}

type formStream struct{ stored []formCopy }

func (s *formStream) PublishStoredAs(_ context.Context, subject string, item contracts.Envelope, msgID string) error {
	s.stored = append(s.stored, formCopy{subject: subject, msgID: msgID, item: item})
	return nil
}

// TestACopyOnItsFormIsTheAgentSubjectsCopy proves that a copy on the merge-state form keeps the topic,
// the payload and the message id of the copy on the agent subject. The stream therefore stores one of
// the two copies.
func TestACopyOnItsFormIsTheAgentSubjectsCopy(t *testing.T) {
	t.Parallel()
	dotted := PullRequest{Owner: "acme", Repo: "widgets.js", Number: "7"}
	l, b, agent := newTestListener(staticSubscribers{dotted: {"ses_dotted"}})
	forms := &formStream{}
	l.Forms = forms
	event := pendingConflict(t, b, dotted)

	if err := l.PublishPending(context.Background()); err != nil {
		t.Fatal(err)
	}

	if len(forms.stored) != 1 || len(agent.stored) != 0 {
		t.Fatalf("stored %d copies on the form and %d on the agent subject, want one on the form alone", len(forms.stored), len(agent.stored))
	}
	got, today := forms.stored[0], Copy(dotted, event, "ses_dotted")
	if want := "notifications.github._._.merge_state.ses_dotted.acme.widgets_js.7"; got.subject != want {
		t.Errorf("the copy lies on %s, want %s", got.subject, want)
	}
	if want := bus.KeyedMsgID(today, contracts.LegacyAgentSubject("ses_dotted")); got.msgID != want {
		t.Errorf("the copy's message id is %q, want the agent subject's copy's %q", got.msgID, want)
	}
	if got.item.Topic != contracts.LegacyAgentSubject("ses_dotted") || got.item.DedupeKey != today.DedupeKey || got.item.Payload != today.Payload {
		t.Errorf("the copy is %+v, want the topic, dedupe key and payload of %+v", got.item, today)
	}
	var payload Payload
	if err := json.Unmarshal([]byte(got.item.Payload), &payload); err != nil || payload.Repo != "acme/widgets.js" {
		t.Errorf("the payload names the repository %q (%v), want GitHub's own name acme/widgets.js", payload.Repo, err)
	}
}

// TestTheQueueGoesOnBehindACopyItsFormCannotName proves that a copy whose subject cannot be built ends
// in one ERROR line and leaves the queue, so the copies behind it are stored, each once.
func TestTheQueueGoesOnBehindACopyItsFormCannotName(t *testing.T) {
	t.Parallel()
	unnamed := PullRequest{Owner: "acme", Repo: "widgets", Number: "07"}
	const session = "ses:unnameable"
	l, b, agent := newTestListener(staticSubscribers{testPR: {"s1", session, "s3"}, unnamed: {"s4"}})
	logs, forms := &logtest.Buffer{}, &formStream{}
	l.Log, l.Forms = slog.New(slog.NewJSONHandler(logs, nil)), forms
	pendingConflict(t, b, testPR)
	pendingConflict(t, b, unnamed)

	for range 2 {
		if err := l.PublishPending(context.Background()); err != nil {
			t.Fatal(err)
		}
	}

	var subjects []string
	for _, stored := range forms.stored {
		subjects = append(subjects, stored.subject)
	}
	if want := []string{
		"notifications.github._._.merge_state.s1.cybermonklabs.legion.6058",
		"notifications.github._._.merge_state.s3.cybermonklabs.legion.6058",
	}; !slices.Equal(subjects, want) || len(agent.stored) != 0 {
		t.Errorf("stored %q and %d copies on agent subjects, want %q alone", subjects, len(agent.stored), want)
	}
	ended := map[[2]any]int{}
	for line := range strings.Lines(logs.String()) {
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("decode the line %q: %v", line, err)
		}
		if record["level"] == slog.LevelError.String() {
			ended[[2]any{record["pull_request"], record["session_id"]}]++
		}
	}
	if want := map[[2]any]int{{"cybermonklabs/legion#6058", session}: 1, {"acme/widgets#07", "s4"}: 1}; !maps.Equal(ended, want) {
		t.Errorf("the ERROR lines name %v, want %v:\n%s", ended, want, logs.String())
	}
	for _, p := range []PullRequest{testPR, unnamed} {
		if r, _ := readRecord(t, b, p); r.Pending != nil || len(r.Queued) != 0 {
			t.Errorf("%s/%s still owes %+v and queues %+v, want nothing left", p.Owner, p.Repo, r.Pending, r.Queued)
		}
	}
}

func TestAnUnnameableCopyLogsOneErrorOnceRemovedFromTheQueue(t *testing.T) {
	t.Parallel()
	const session = "ses:unnameable"
	b := &failMarkBucket{memBucket: newMemBucket()}
	logs, forms := &logtest.Buffer{}, &formStream{}
	l := &Listener{
		Bucket:      b,
		Subscribers: staticSubscribers{testPR: {session}},
		Publisher:   &memStream{stored: map[string]contracts.Envelope{}},
		Forms:       forms,
		Log:         slog.New(slog.NewJSONHandler(logs, nil)),
	}
	event := pendingConflict(t, b.memBucket, testPR)
	if _, err := l.queueCopies(testPR, event, []string{session}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := update(b, testPR, false, func(r *Record) error {
		r.Pending = nil
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	countErrors := func() int {
		n := 0
		for line := range strings.Lines(logs.String()) {
			var record map[string]any
			if err := json.Unmarshal([]byte(line), &record); err != nil {
				t.Fatalf("decode line %q: %v", line, err)
			}
			if record["level"] == slog.LevelError.String() {
				n++
			}
		}
		return n
	}

	queued, _ := readRecord(t, b.memBucket, testPR)
	b.fail = true
	for range 2 {
		if err := l.PublishPending(context.Background()); err == nil {
			t.Fatal("PublishPending succeeded while bucket Update failed, want an error")
		}
	}
	if got := countErrors(); got != 0 {
		t.Errorf("failed removals logged %d ERROR lines, want 0:\n%s", got, logs.String())
	}

	b.fail = false
	for range 2 {
		if err := l.PublishPending(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if got := countErrors(); got != 1 {
		t.Errorf("removal logged %d ERROR lines, want 1:\n%s", got, logs.String())
	}
	_, revision, err := b.Get(Key(testPR))
	if err != nil {
		t.Fatal(err)
	}
	if err := l.publishQueued(queued); err != nil {
		t.Fatal(err)
	}
	if got := countErrors(); got != 1 {
		t.Errorf("another listener that read the queue before the removal took the lines to %d, want 1:\n%s", got, logs.String())
	}
	if _, after, err := b.Get(Key(testPR)); err != nil || after != revision {
		t.Errorf("that listener took the record from revision %d to %d (%v), want no write", revision, after, err)
	}
	if r, _ := readRecord(t, b.memBucket, testPR); r.Pending != nil || len(r.Queued) != 0 {
		t.Errorf("record still owes %+v and queues %+v, want nothing left", r.Pending, r.Queued)
	}
	t.Run("another listener removes the record before the write", func(t *testing.T) {
		if _, _, err := update(b, testPR, true, func(r *Record) error {
			*r = queued
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		l.Bucket = &raceBucket{Bucket: b, key: Key(testPR), before: func() {
			if err := l.publishQueued(queued); err != nil {
				t.Fatal(err)
			}
			_, revision, err := b.Get(Key(testPR))
			if err != nil {
				t.Fatal(err)
			}
			if err := b.Delete(Key(testPR), revision); err != nil {
				t.Fatal(err)
			}
		}}
		if err := l.publishQueued(queued); err != nil {
			t.Fatal(err)
		}
		if got := countErrors(); got != 2 {
			t.Errorf("the removal and losing writer logged %d ERROR lines, want 2 total:\n%s", got, logs.String())
		}
	})
}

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
