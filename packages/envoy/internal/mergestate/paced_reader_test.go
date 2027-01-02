package mergestate

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"
)

const lookLate = 6 * time.Second

type pacedQuery struct {
	at    time.Duration
	pulls []PullRequest
}

func (q pacedQuery) names(p PullRequest) bool { return slices.Contains(q.pulls, p) }

type pacedRig struct {
	t       *testing.T
	now     time.Time
	began   time.Time
	bucket  *lossyBucket
	reader  *Reader
	logs    bytes.Buffer
	queries []pacedQuery
	answer  func(pulls []PullRequest) (Read, error)
}

type lossyBucket struct {
	*memBucket
	slow    time.Duration
	left    int
	lost    bool
	refused int
}

var errLost = errors.New("nats: connection closed")

func (b *lossyBucket) Get(key string) ([]byte, uint64, error) {
	_ = loadWait(context.Background(), b.slow)
	if b.lost {
		b.refused++
		return nil, 0, errLost
	}
	return b.memBucket.Get(key)
}

func (b *lossyBucket) GetFromLeader(key string) ([]byte, uint64, error) { return b.Get(key) }

func (b *lossyBucket) Update(key string, value []byte, last uint64) (uint64, error) {
	_ = loadWait(context.Background(), b.slow)
	if b.left > 0 {
		b.left--
		b.lost = b.left == 0
	}
	if b.lost {
		b.refused++
		return 0, errLost
	}
	return b.memBucket.Update(key, value, last)
}

func newPacedRig(t *testing.T, pulls ...PullRequest) *pacedRig {
	t.Helper()
	began := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	r := &pacedRig{t: t, now: began, began: began, bucket: &lossyBucket{memBucket: newMemBucket()}}
	r.answer = func(pulls []PullRequest) (Read, error) { return r.all(pulls, Mergeable), nil }
	r.reader = &Reader{Bucket: func() (Bucket, error) { return r.bucket, nil }, GitHub: r, Installation: byOwner, Now: func() time.Time { return r.now }, Log: slog.New(slog.NewTextHandler(&r.logs, nil))}
	r.owe(pulls...)
	return r
}

func (r *pacedRig) all(pulls []PullRequest, mergeable string) Read {
	return readEach(pulls, Answer{State: "OPEN", Head: "h", Base: "main", Mergeable: mergeable})
}

func (r *pacedRig) MergeStates(ctx context.Context, _ int64, pulls []PullRequest) (Read, error) {
	if err := CheckPulls(pulls); err != nil {
		r.t.Error(err)
	}
	if err := ctx.Err(); err != nil {
		return Read{}, err
	}
	r.queries = append(r.queries, pacedQuery{r.at(), slices.Clone(pulls)})
	return r.answer(pulls)
}

func (r *pacedRig) at() time.Duration { return r.now.Sub(r.began) }

func (r *pacedRig) owe(pulls ...PullRequest) {
	r.t.Helper()
	for _, p := range pulls {
		if _, _, err := update(r.bucket, p, true, func(rec *Record) error { rec.oweAt("main", r.now); return nil }); err != nil {
			r.t.Fatal(err)
		}
	}
}

func (r *pacedRig) record(p PullRequest) Record {
	r.t.Helper()
	rec, kept := readRecord(r.t, r.bucket.memBucket, p)
	if !kept {
		r.t.Fatalf("no record of %s/%s#%s", p.Owner, p.Repo, p.Number)
	}
	return rec
}

func (r *pacedRig) pass() {
	if next := r.reader.Pass(r.t.Context()); next.After(r.now) {
		r.now = next
	}
}

func (r *pacedRig) query() pacedQuery {
	r.t.Helper()
	sent := len(r.queries)
	for limit := r.now.Add(time.Hour); len(r.queries) == sent; r.pass() {
		if r.now.After(limit) {
			r.t.Fatalf("no query in the hour after %s", r.at()-time.Hour)
		}
	}
	return r.queries[sent]
}

func (r *pacedRig) runUntil(at time.Duration, each func()) {
	for r.at() < at {
		r.pass()
		if each != nil {
			each()
		}
	}
}

func pullsOf(owner string, count int) []PullRequest {
	pulls := make([]PullRequest, count)
	for i := range pulls {
		pulls[i] = PullRequest{Owner: owner, Repo: "r", Number: strconv.Itoa(i + 1)}
	}
	return pulls
}

func requireBetween(t *testing.T, what string, got, least, most time.Duration) {
	t.Helper()
	if got < least || got > most {
		t.Errorf("%s: %s, want %s to %s", what, got, least, most)
	}
}

func TestAnInstallationRestsAsLongAsItsQueryTook(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		slot, took time.Duration
		want       []string
	}{
		{"a query of 6 s", 0, 6 * time.Second, []string{"acme 0s", "other 6s", "acme 12s"}},
		{"a query of no time", 0, 0, []string{"acme 0s", "other 0s", "acme 4s"}},
		{"a query of 1 s after 8 s for the slot", 8 * time.Second, time.Second, []string{"acme 0s", "other 9s", "acme 12s"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newPacedRig(t, append(pullsOf("acme", QueryChunk+1), pullsOf("other", 1)...)...)
			r.answer = func(pulls []PullRequest) (Read, error) {
				read := r.all(pulls, Mergeable)
				if pulls[0].Owner == "acme" {
					r.now, read.Took = r.now.Add(tc.slot+tc.took), tc.took
				}
				return read, nil
			}
			var got []string
			for range tc.want {
				q := r.query()
				got = append(got, fmt.Sprintf("%s %s", q.pulls[0].Owner, q.at))
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("queries %v, want %v", got, tc.want)
			}
		})
	}
}

func TestAnUnknownAnswerIsAskedAgainFirst(t *testing.T) {
	t.Parallel()
	r := newPacedRig(t, pullsOf("acme", 250)...)
	r.answer = func(pulls []PullRequest) (Read, error) {
		read := r.all(pulls, Unknown)
		r.now, read.Took = r.now.Add(5*time.Second), 5*time.Second
		return read, nil
	}
	first, second, third := r.query(), r.query(), r.query()
	if second.at != 10*time.Second || !slices.Equal(second.pulls, first.pulls) {
		t.Errorf("query 2 at %s reads %d pull requests, want those of query 1 again at 10s", second.at, len(second.pulls))
	}
	if third.at != 20*time.Second || len(third.pulls) != QueryChunk || slices.ContainsFunc(third.pulls, first.names) {
		t.Errorf("query 3 at %s reads %d pull requests, want %d that were never asked at 20s", third.at, len(third.pulls), QueryChunk)
	}

	alone := newPacedRig(t, pullsOf("acme", 1)...)
	alone.answer = func(pulls []PullRequest) (Read, error) { return alone.all(pulls, Unknown), nil }
	last := alone.query().at
	for _, wait := range []time.Duration{4 * time.Second, 8 * time.Second, 16 * time.Second, LadderWait, LadderWait} {
		next := alone.query().at
		requireBetween(t, "the ask after an UNKNOWN answer", next-last, wait, wait+lookLate)
		last = next
	}
}

func TestTheLongestUnaskedComesFirst(t *testing.T) {
	t.Parallel()
	pulls := pullsOf("acme", 250)
	r := newPacedRig(t, pulls...)
	asked := map[PullRequest]bool{}
	for range 3 {
		for _, p := range r.query().pulls {
			asked[p] = true
		}
		r.owe(pulls[:150]...)
	}
	if len(asked) != len(pulls) {
		t.Errorf("3 queries asked for %d of %d pull requests, while 150 were owed again after each", len(asked), len(pulls))
	}
}

func TestAPushDuringAQueryIsReadInTheNextOne(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		fails error
	}{{"an answer", nil}, {"a failure of the one alone", errors.New("502")}} {
		t.Run(tc.name, func(t *testing.T) {
			r := newPacedRig(t, testPR)
			listener := &Listener{Bucket: r.bucket, Subscribers: staticSubscribers{testPR: {"s1"}}, Now: r.reader.Now, Log: r.reader.Log}
			push := map[string]any{"ref": "refs/heads/main", "repository": map[string]any{"name": testPR.Repo, "owner": map[string]any{"login": testPR.Owner}}}
			r.answer = func(pulls []PullRequest) (Read, error) {
				if len(r.queries) == 1 {
					if err := errors.Join(listener.Observe(t.Context(), "push", push), listener.WorkPushes(t.Context())); err != nil {
						t.Error(err)
					}
				}
				if tc.fails != nil {
					return Read{Sent: true}, tc.fails
				}
				return r.all(pulls, Conflicting), nil
			}
			r.query()
			if got := r.record(testPR); got.First != nil || !got.Owed {
				t.Errorf("after an answer from before the push: %+v, want it dropped and the read owed", got)
			}
			if next := r.query(); next.at != QuerySpacing || !next.names(testPR) {
				t.Errorf("the next query came at %s for %v, want the pull request at %s", next.at, next.pulls, QuerySpacing)
			}
		})
	}
}

func TestALoneFailureGoesToTheBackOfTheLine(t *testing.T) {
	t.Parallel()
	bad, other := pullsOf("acme", 2)[0], pullsOf("acme", 2)[1]
	for _, tc := range []struct {
		name          string
		fails, probed bool
		first         PullRequest
	}{{"it answered UNKNOWN", false, false, bad}, {"it then failed alone", true, false, other}, {"it then failed as a probe", true, true, other}} {
		t.Run(tc.name, func(t *testing.T) {
			r := newPacedRig(t, other)
			r.query()
			r.owe(bad)
			r.answer = func(pulls []PullRequest) (Read, error) { return r.all(pulls, Unknown), nil }
			r.query()
			if tc.fails {
				if tc.probed {
					r.reader.streak[ownerID("acme")] = probeAfter
				}
				r.answer = func([]PullRequest) (Read, error) { return Read{Sent: true}, errors.New("502") }
				r.query()
				r.now = r.reader.tried[bad].next
			}
			r.owe(other)
			if got := r.query(); got.pulls[0] != tc.first {
				t.Errorf("the next query asks for %v, want it to start with #%s", got.pulls, tc.first.Number)
			}
		})
	}
}

func TestAFailingPullRequestBlocksNoOtherInASmallSet(t *testing.T) {
	t.Parallel()
	sizes := []int{QueryChunk}
	for n := 2; n <= 30; n++ {
		sizes = append(sizes, n)
	}
	for _, size := range sizes {
		for _, at := range []int{0, size / 2, size - 1} {
			pulls := pullsOf("acme", size)
			bad := pulls[at]
			r := newPacedRig(t, pulls...)
			left := map[PullRequest]bool{}
			for _, p := range pulls {
				left[p] = p != bad
			}
			delete(left, bad)
			r.answer = func(asked []PullRequest) (Read, error) {
				if slices.Contains(asked, bad) {
					return Read{Sent: true}, errors.New("502")
				}
				for _, p := range asked {
					delete(left, p)
				}
				return r.all(asked, Mergeable), nil
			}
			for len(r.queries) < 20 && len(left) > 0 {
				r.query()
			}
			if len(left) > 0 {
				t.Errorf("of %d with #%s failing, %d others have no answer after 20 queries", size, bad.Number, len(left))
			}
		}
	}
}

func TestAFailingPullRequestIsAskedAloneAndLessOften(t *testing.T) {
	t.Parallel()
	for _, size := range []int{200, 1} {
		t.Run(strconv.Itoa(size), func(t *testing.T) {
			pulls := pullsOf("acme", size)
			bad := pulls[min(56, size-1)]
			r := newPacedRig(t, pulls...)
			answered := map[PullRequest]bool{}
			var alone []time.Duration
			fails := true
			r.answer = func(asked []PullRequest) (Read, error) {
				if fails && slices.Contains(asked, bad) {
					if len(asked) == 1 {
						alone = append(alone, r.at())
					}
					return Read{Sent: true}, errors.New("502")
				}
				for _, p := range asked {
					answered[p] = true
				}
				return r.all(asked, Mergeable), nil
			}
			waits := []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute, FailedWait}
			for len(alone) <= len(waits) && r.at() < 3*time.Hour {
				r.pass()
				if len(r.queries) == 20 && len(answered) != size-1 {
					t.Fatalf("20 queries answered %d of the %d others", len(answered), size-1)
				}
			}
			if len(alone) <= len(waits) {
				t.Fatalf("#%s was asked alone %d times in %s, want %d", bad.Number, len(alone), r.at(), len(waits)+1)
			}
			for i, wait := range waits {
				requireBetween(t, fmt.Sprintf("the wait after failure %d alone", i+1), alone[i+1]-alone[i], wait, wait+lookLate)
			}
			fails = false
			r.owe(bad)
			r.query()
			r.owe(pulls...)
			for range (size + QueryChunk - 1) / QueryChunk {
				if q := r.query(); q.names(bad) && len(q.pulls) != min(size, QueryChunk) {
					t.Errorf("once it answered, #%s is asked among %d, want a full query", bad.Number, len(q.pulls))
				}
			}
			if !r.queries[len(r.queries)-1].names(bad) && !r.queries[len(r.queries)-2].names(bad) {
				t.Errorf("once it answered, #%s is in none of the next full queries", bad.Number)
			}
		})
	}
}

func TestAnOutageLeavesTheSetsWhole(t *testing.T) {
	t.Parallel()
	const outage = 10 * time.Minute
	pulls := pullsOf("acme", 458)
	r := newPacedRig(t, pulls...)
	left := map[PullRequest]bool{}
	for _, p := range pulls {
		left[p] = true
	}
	sinceAnswer := 0
	r.answer = func(asked []PullRequest) (Read, error) {
		if r.at() < outage {
			return Read{Sent: true}, errors.New("502")
		}
		sinceAnswer++
		for _, p := range asked {
			delete(left, p)
		}
		return r.all(asked, Mergeable), nil
	}
	pushed := time.Duration(0)
	r.runUntil(outage, func() {
		if r.at() >= pushed+20*time.Second {
			pushed = r.at()
			r.owe(pulls...)
		}
	})
	for i, q := range r.queries {
		if i >= probeAfter && len(q.pulls) != 1 {
			t.Fatalf("query %d of the outage asks for %d pull requests, want one from the third failure on", i+1, len(q.pulls))
		}
	}
	if len(r.queries) < 100 {
		t.Fatalf("%d queries in the outage, want one each 4 s", len(r.queries))
	}
	for sinceAnswer < 20 && len(left) > 0 {
		r.query()
	}
	if len(left) > 0 {
		t.Errorf("20 queries after the outage %d of %d pull requests have no answer", len(left), len(pulls))
	}
}

func TestLostAnswersChargeNobody(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		fails     error
		landed    int
		unwritten string
		most      int
		failures  int
	}{
		{"GitHub answered", nil, 39, "61 of 100 records not written", 0, 0},
		{"the query failed", errors.New("502"), 0, "100 of 100 records not written", QueryChunk / 2, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pulls := pullsOf("acme", QueryChunk)
			r := newPacedRig(t, pulls...)
			r.answer = func(asked []PullRequest) (Read, error) {
				r.bucket.left, r.bucket.refused = tc.landed+1, 0
				if tc.fails != nil {
					return Read{Sent: true}, tc.fails
				}
				return r.all(asked, Mergeable), nil
			}
			claimed := r.query().at
			if r.bucket.refused != 1 {
				t.Errorf("%d writes were tried on the lost bucket, want none after the first", r.bucket.refused)
			}
			logged := r.logs.String()
			if strings.Count(logged, "merge state read failed") != 1 || !strings.Contains(logged, tc.unwritten) {
				t.Errorf("the log has\n%s\nwant one failed read with %q", logged, tc.unwritten)
			}
			for _, p := range pulls {
				if last := r.reader.tried[p]; last.most != tc.most || last.alone != 0 || !last.next.IsZero() {
					t.Errorf("#%s is charged %+v, want a next query of at most %d and nothing alone", p.Number, last, tc.most)
				}
			}
			if r.reader.failures.inRow != tc.failures {
				t.Errorf("the query and the loss count %d failures, want %d", r.reader.failures.inRow, tc.failures)
			}
			r.bucket.lost = false
			r.answer = func(asked []PullRequest) (Read, error) { return r.all(asked, Mergeable), nil }
			again := r.query()
			requireBetween(t, "the ask after the lost answers", again.at-claimed, ClaimWait, ClaimWait+lookLate)
			if want := min(QueryChunk-tc.landed, cmp.Or(tc.most, QueryChunk)); len(again.pulls) != want {
				t.Errorf("it asks for %d pull requests, want %d of those whose answer was lost", len(again.pulls), want)
			}
		})
	}
}

func TestARateLimitRestsTheInstallationUntilItEnds(t *testing.T) {
	t.Parallel()
	const limit = 40 * time.Minute
	r := newPacedRig(t, append(pullsOf("held", QueryChunk), pullsOf("well", 1)...)...)
	r.answer = func(pulls []PullRequest) (Read, error) {
		if pulls[0].Owner == "held" && r.at() < limit {
			return Read{Sent: true}, &HeldError{Wait: limit, Err: errors.New("rate limited")}
		}
		return r.all(pulls, Unknown), nil
	}
	var owed time.Duration
	r.runUntil(limit-time.Second, func() {
		if r.at()-owed >= LadderWait {
			owed = r.at()
			r.owe(pullsOf("well", 1)...)
		}
	})
	asked := map[string]int{}
	for _, q := range r.queries {
		asked[q.pulls[0].Owner]++
	}
	if asked["held"] != 1 || asked["well"] < 60 {
		t.Errorf("in the limit the held installation was asked %d times and the other %d, want 1 and at least 60", asked["held"], asked["well"])
	}
	for p, last := range r.reader.tried {
		if p.Owner == "held" && (last.most != 0 || last.alone != 0) {
			t.Errorf("#%s is charged for the rate limit: %+v", p.Number, last)
		}
	}
	if r.reader.streak[ownerID("held")] != 0 || r.reader.failures.inRow != 0 {
		t.Errorf("the rate limit counts a streak of %d and %d failures, want none", r.reader.streak[ownerID("held")], r.reader.failures.inRow)
	}
	for {
		q := r.query()
		if q.pulls[0].Owner != "held" {
			continue
		}
		requireBetween(t, "the first ask after the limit", q.at, limit, limit+lookLate)
		if len(q.pulls) != QueryChunk {
			t.Errorf("it asks for %d pull requests, want all %d", len(q.pulls), QueryChunk)
		}
		return
	}
}

func TestAQueryThatWasNotSentChargesNobody(t *testing.T) {
	t.Parallel()
	r := newPacedRig(t, pullsOf("acme", QueryChunk)...)
	r.answer = func([]PullRequest) (Read, error) { return Read{}, errors.New("no slot in time") }
	first := r.query()
	if r.reader.failures.inRow != 1 || r.reader.streak[ownerID("acme")] != 0 {
		t.Errorf("a query that was not sent counts %d failures and a streak of %d, want 1 and 0", r.reader.failures.inRow, r.reader.streak[ownerID("acme")])
	}
	second := r.query()
	if second.at != LadderWait || !slices.Equal(second.pulls, first.pulls) {
		t.Errorf("the next query came at %s for %d pull requests, want the same full one at %s", second.at, len(second.pulls), LadderWait)
	}
}

func TestARepositoryWithoutTheAppWaitsAlone(t *testing.T) {
	t.Parallel()
	gone, well := PullRequest{Owner: "acme", Repo: "gone", Number: "1"}, PullRequest{Owner: "acme", Repo: "well", Number: "1"}
	r := newPacedRig(t, gone, well)
	r.answer = func(pulls []PullRequest) (Read, error) {
		if pulls[0] == gone {
			return Read{}, fmt.Errorf("%w: suspended", ErrNoInstalledRepository)
		}
		return r.all(pulls, Mergeable), nil
	}
	if first := r.query(); !slices.Equal(first.pulls, []PullRequest{gone, well}) {
		t.Fatalf("the first query asks for %v, want both", first.pulls)
	}
	if r.reader.failures.inRow != 0 || r.reader.streak[ownerID("acme")] != 0 {
		t.Errorf("a missing App counts %d failures and a streak of %d, want none", r.reader.failures.inRow, r.reader.streak[ownerID("acme")])
	}
	second := r.query()
	requireBetween(t, "the ask for the other repository", second.at, QuerySpacing, QuerySpacing+lookLate)
	if !slices.Equal(second.pulls, []PullRequest{well}) {
		t.Errorf("it asks for %v, want %v alone", second.pulls, well)
	}
	third := r.query()
	requireBetween(t, "the next ask for the repository without the App", third.at, UnresolvedWait, UnresolvedWait+lookLate)
}

func TestAFailingLookupFailsItsRepositoryAlone(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		cause    error
		wait     time.Duration
		failures int
	}{
		{"GitHub fails", errors.New("503"), LadderWait, 1},
		{"a rate limit holds it", &HeldError{Wait: time.Hour, Err: errors.New("rate limited")}, LadderWait, 0},
		{"the App is not installed", fmt.Errorf("%w: 404", ErrNoInstalledRepository), UnresolvedWait, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			first, second := PullRequest{Owner: "acme", Repo: "first", Number: "1"}, PullRequest{Owner: "acme", Repo: "second", Number: "1"}
			well := PullRequest{Owner: "acme", Repo: "well", Number: "1"}
			r := newPacedRig(t, first, second, well)
			looked := 0
			r.reader.Installation = func(_ context.Context, _, repo string) (int64, error) {
				if repo == well.Repo {
					return 1, nil
				}
				looked++
				return 0, tc.cause
			}
			if q := r.query(); q.at != 0 || !slices.Equal(q.pulls, []PullRequest{well}) {
				t.Errorf("the first query came at %s for %v, want %v alone at once", q.at, q.pulls, well)
			}
			if r.reader.failures.inRow != 0 {
				t.Errorf("two failed lookups before an answer count %d failures, want none", r.reader.failures.inRow)
			}
			for _, p := range []PullRequest{first, second} {
				if next := later(r.reader.tried[p].next, time.UnixMilli(r.record(p).NextReadAt)).Sub(r.began); next != tc.wait {
					t.Errorf("%s waits %s, want %s", p.Repo, next, tc.wait)
				}
			}
			r.runUntil(tc.wait, nil)
			if looked != 2 {
				t.Errorf("the two repositories were looked up %d times before their wait ended, want 2", looked)
			}
			r.pass()
			if looked != 4 || r.reader.failures.inRow != tc.failures {
				t.Errorf("%d lookups in all, and the last two count %d failures, want 4 and %d", looked, r.reader.failures.inRow, tc.failures)
			}
		})
	}
}

type runQuery struct {
	reader     int
	start, end time.Duration
	pulls      []PullRequest
}

type runRig struct {
	t      *testing.T
	began  time.Time
	bucket *loadBucket
	shared loadShared
	mu     sync.Mutex
	asked  []runQuery
	taken  []runQuery
	ended  []runQuery
}

func newRunRig(t *testing.T, pulls ...PullRequest) *runRig {
	r := &runRig{t: t, began: time.Now(), bucket: &loadBucket{values: map[string]memValue{}}}
	r.owe(pulls...)
	return r
}

func (r *runRig) owe(pulls ...PullRequest) {
	for _, p := range pulls {
		if _, _, err := update(r.bucket, p, true, func(rec *Record) error { rec.Owe("main"); return nil }); err != nil {
			r.t.Error(err)
		}
	}
}

func (r *runRig) record(p PullRequest) Record {
	rec, _, err := update(r.bucket, p, false, func(*Record) error { return ErrUnchanged })
	if err != nil {
		r.t.Error(err)
	}
	return rec
}

func (r *runRig) queries(keep func(runQuery) bool) []runQuery {
	return slices.DeleteFunc(r.noted(&r.asked), func(q runQuery) bool { return !keep(q) })
}

func (r *runRig) noted(list *[]runQuery) []runQuery {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(*list)
}

func (r *runRig) note(list *[]runQuery, q runQuery) {
	r.mu.Lock()
	defer r.mu.Unlock()
	*list = append(*list, q)
}

type runGitHub struct {
	rig    *runRig
	reader int
	took   time.Duration
	answer func(pulls []PullRequest) (Read, error)
}

func (g *runGitHub) MergeStates(ctx context.Context, _ int64, pulls []PullRequest) (Read, error) {
	start := time.Since(g.rig.began)
	waitErr := loadWait(ctx, g.took)
	g.rig.note(&g.rig.asked, runQuery{g.reader, start, time.Since(g.rig.began), slices.Clone(pulls)})
	if waitErr != nil {
		return Read{Sent: true}, waitErr
	}
	read, err := g.answer(pulls)
	read.Sent, read.Took = true, g.took
	return read, err
}

type notedHold struct {
	Hold
	rig    *runRig
	reader int
}

func (h notedHold) Release(ctx context.Context) error {
	h.rig.note(&h.rig.ended, runQuery{reader: h.reader, start: time.Since(h.rig.began)})
	return h.Hold.Release(ctx)
}

func (r *runRig) run(ctx context.Context, reader int, change func(*Reader, *runGitHub)) {
	github := &runGitHub{rig: r, reader: reader, answer: func(pulls []PullRequest) (Read, error) {
		return readEach(pulls, Answer{State: "OPEN", Head: "h", Base: "main", Mergeable: Unknown}), nil
	}}
	paced := &Reader{Bucket: func() (Bucket, error) { return r.bucket, nil }, GitHub: github, Installation: byOwner, Log: slog.New(slog.DiscardHandler)}
	if change != nil {
		change(paced, github)
	}
	if loadWait(ctx, time.Duration(reader)*time.Second) != nil {
		return
	}
	paced.Run(ctx, func(context.Context) (Hold, error) {
		hold := r.shared.take(func() bool { return false })
		if hold == nil {
			return nil, nil
		}
		r.note(&r.taken, runQuery{reader: reader, start: time.Since(r.began)})
		return notedHold{hold, r, reader}, nil
	})
}

func inBubble(t *testing.T, f func(t *testing.T, ctx context.Context)) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer synctest.Wait()
		defer cancel()
		f(t, ctx)
	})
}

func TestSlowClaimsShrinkTheQuery(t *testing.T) {
	t.Parallel()
	slowRig := func(t *testing.T) *pacedRig {
		r := newPacedRig(t, pullsOf("acme", QueryChunk)...)
		r.reader.Now, r.bucket.slow = time.Now, 200*time.Millisecond
		return r
	}
	inBubble(t, func(t *testing.T, ctx context.Context) {
		r := slowRig(t)
		asked := map[PullRequest]bool{}
		for end := time.Now().Add(10 * time.Minute); time.Now().Before(end) && len(asked) < QueryChunk; {
			pause(ctx, time.Until(r.reader.Pass(ctx)))
			for _, q := range r.queries {
				for _, p := range q.pulls {
					asked[p] = true
				}
			}
		}
		if len(r.queries) == 0 {
			t.Fatal("no query was sent in 10 minutes")
		}
		if first := len(r.queries[0].pulls); first >= QueryChunk {
			t.Errorf("the first query reads %d pull requests, want fewer than %d", first, QueryChunk)
		}
		if len(asked) != QueryChunk || len(r.queries) > 10 {
			t.Errorf("%d queries asked for %d pull requests, want all %d within 10", len(r.queries), len(asked), QueryChunk)
		}
	})
	inBubble(t, func(t *testing.T, ctx context.Context) {
		r := slowRig(t)
		ending, end := context.WithTimeout(ctx, time.Second)
		defer end()
		began := time.Now()
		r.reader.Pass(ending)
		if took := time.Since(began); took > 5*time.Second {
			t.Errorf("a pass took %s more after its context ended, want it to claim no further", took-time.Second)
		}
	})
}

func TestOneReaderAsksAndTheOtherStandsBy(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T, ctx context.Context) {
		r := newRunRig(t, pullsOf("acme", 3)...)
		leaving, leave := context.WithCancel(ctx)
		for reader, ctx := range []context.Context{leaving, ctx} {
			go r.run(ctx, reader, func(_ *Reader, g *runGitHub) { g.took = 3 * time.Second })
		}
		_ = loadWait(ctx, 2*time.Minute)
		if others := r.queries(func(q runQuery) bool { return q.reader != 0 }); len(others) != 0 {
			t.Fatalf("the process that stands by sent %d queries", len(others))
		}
		leave()
		_ = loadWait(ctx, time.Minute)
		first := r.queries(func(q runQuery) bool { return q.reader == 0 })
		second := r.queries(func(q runQuery) bool { return q.reader == 1 })
		if len(first) < 4 || len(second) == 0 {
			t.Fatalf("the two processes sent %d and %d queries", len(first), len(second))
		}
		requireBetween(t, "the other process's first query after the release", second[0].start-2*time.Minute, 10*time.Second, 20*time.Second)
		if rest := second[0].start - first[len(first)-1].end; rest < QueryTimeout {
			t.Errorf("it came %s after the last query's end, want at least %s", rest, QueryTimeout)
		}
	})
}

func TestFailingLookupsHideNoOtherInstallation(t *testing.T) {
	t.Parallel()
	for _, takes := range []time.Duration{0, 10 * time.Second} {
		for name, cause := range map[string]error{"503": errors.New("503"), "a rate limit": &HeldError{Wait: time.Hour, Err: errors.New("held")}} {
			t.Run(fmt.Sprintf("%s after %s", name, takes), func(t *testing.T) {
				inBubble(t, func(t *testing.T, ctx context.Context) {
					well := PullRequest{Owner: "healthy", Repo: "z", Number: "1"}
					pulls := []PullRequest{well}
					for i := range 19 {
						for n := range 5 {
							pulls = append(pulls, PullRequest{Owner: "acme", Repo: "r" + strconv.Itoa(i), Number: strconv.Itoa(n + 1)})
						}
					}
					r := newRunRig(t, pulls...)
					for reader := range 2 {
						go r.run(ctx, reader, func(paced *Reader, g *runGitHub) {
							g.answer = func(pulls []PullRequest) (Read, error) {
								return readEach(pulls, Answer{State: "OPEN", Head: "h", Base: "main", Mergeable: Mergeable}), nil
							}
							paced.Installation = func(ctx context.Context, owner, _ string) (int64, error) {
								if owner == well.Owner {
									return 1, nil
								}
								if err := loadWait(ctx, takes); err != nil {
									return 0, err
								}
								return 0, cause
							}
						})
					}
					for range 120 {
						_ = loadWait(ctx, 30*time.Second)
						r.owe(well)
					}
					asked := r.queries(func(q runQuery) bool { return q.names(well) })
					least := 12
					if takes == 0 {
						least = 100
						if taken := r.noted(&r.taken); len(taken) != 1 {
							t.Errorf("the hold was taken %d times, want once while the healthy installation answers", len(taken))
						}
					}
					if len(asked) < least || asked[0].start > 6*time.Minute {
						t.Errorf("the healthy installation was asked %d times in the hour, first %+v; want at least %d and the first within 6 minutes", len(asked), asked[:min(1, len(asked))], least)
					}
				})
			})
		}
	}
}

func (q runQuery) names(p PullRequest) bool { return slices.Contains(q.pulls, p) }

type unwritableBucket struct {
	*loadBucket
	counts string
	scans  atomic.Int64
}

func (b *unwritableBucket) Update(string, []byte, uint64) (uint64, error) {
	return 0, nats.ErrConnectionClosed
}

func (b *unwritableBucket) Scan(ctx context.Context, filter string, visit func(string, []byte) error) error {
	if filter == b.counts {
		b.scans.Add(1)
	}
	return b.loadBucket.Scan(ctx, filter, visit)
}

func TestAReaderThatCannotWriteWaits(t *testing.T) {
	t.Parallel()
	topic := testPR
	topic.TopicOnly = true
	const runs = 90 * time.Second
	for _, tc := range []struct {
		name    string
		due     []PullRequest
		listing string
		most    int64
		ends    int
	}{
		{"pull requests due", pullsOf("acme", 3), pullKeys, 2 * brokenMost, 1},
		{"a topic due", []PullRequest{topic}, topicKeys, int64(runs/PassInterval) + 1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inBubble(t, func(t *testing.T, ctx context.Context) {
				r := newRunRig(t, tc.due...)
				bucket := &unwritableBucket{loadBucket: r.bucket, counts: tc.listing}
				resolver := func() RepositoryResolver {
					return func(context.Context, PullRequest) ([]PullRequest, error) { return nil, errors.New("503") }
				}
				go r.run(ctx, 0, func(paced *Reader, _ *runGitHub) {
					paced.Bucket, paced.NewResolver = func() (Bucket, error) { return bucket, nil }, resolver
				})
				_ = loadWait(ctx, runs)
				if sent := r.queries(func(runQuery) bool { return true }); len(sent) != 0 {
					t.Errorf("%d queries were sent with no claim written", len(sent))
				}
				ended := r.noted(&r.ended)
				if len(ended) != tc.ends {
					t.Fatalf("the hold was given up %d times in %s, want %d", len(ended), runs, tc.ends)
				}
				for _, end := range ended {
					requireBetween(t, "the hold's end", end.start, (brokenMost-1)*PassInterval, brokenMost*PassInterval+QueryTimeout+lookLate)
				}
				if listed := bucket.scans.Load(); listed == 0 || listed > tc.most {
					t.Errorf("the bucket was listed %d times in %s, want 1 to %d", listed, runs, tc.most)
				}
			})
		})
	}
}

type shortHold struct {
	deadline time.Time
	lost     chan struct{}
}

func (h shortHold) Deadline() time.Time           { return h.deadline }
func (h shortHold) Lost() <-chan struct{}         { return h.lost }
func (h shortHold) Release(context.Context) error { return nil }

func TestAReaderAsksNothingOnceItsHoldIsShort(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                string
		deadline, lost, end time.Duration
	}{
		{"a hold that is not renewed", 40 * time.Second, 40 * time.Second, 15 * time.Second},
		{"a hold that is lost before its deadline", time.Hour, 21 * time.Second, 21 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inBubble(t, func(t *testing.T, ctx context.Context) {
				r := newRunRig(t, pullsOf("acme", 3*QueryChunk)...)
				github := &runGitHub{rig: r, answer: func(pulls []PullRequest) (Read, error) {
					return readEach(pulls, Answer{State: "OPEN", Head: "h", Base: "main", Mergeable: Unknown}), nil
				}}
				reader := &Reader{Bucket: func() (Bucket, error) { return r.bucket, nil }, GitHub: github, Installation: byOwner, Log: slog.New(slog.DiscardHandler)}
				taken := false
				go reader.Run(ctx, func(context.Context) (Hold, error) {
					if taken {
						return nil, nil
					}
					taken = true
					hold := shortHold{deadline: time.Now().Add(tc.deadline), lost: make(chan struct{})}
					time.AfterFunc(tc.lost, func() { close(hold.lost) })
					return hold, nil
				})
				_ = loadWait(ctx, 2*time.Minute)
				asked := r.queries(func(runQuery) bool { return true })
				if len(asked) == 0 || asked[len(asked)-1].start > tc.end {
					t.Errorf("%d queries, the last %+v; want some, and none after %s", len(asked), asked[max(0, len(asked)-1):], tc.end)
				}
			})
		})
	}
}

func TestAReaderThatIsCutOffGivesTheHoldUp(t *testing.T) {
	t.Parallel()
	refused := errors.New("connection refused")
	for name, cut := range map[string]func(*Reader, *runGitHub){
		"each query fails": func(_ *Reader, g *runGitHub) {
			g.answer = func([]PullRequest) (Read, error) { return Read{}, refused }
		},
		"each lookup fails": func(r *Reader, _ *runGitHub) {
			r.Installation = func(context.Context, string, string) (int64, error) { return 0, refused }
		},
		"its bucket is not bound": func(r *Reader, _ *runGitHub) {
			r.Bucket = func() (Bucket, error) { return nil, refused }
		},
	} {
		t.Run(name, func(t *testing.T) {
			inBubble(t, func(t *testing.T, ctx context.Context) {
				r := newRunRig(t, pullsOf("acme", 20)...)
				go r.run(ctx, 0, cut)
				go r.run(ctx, 1, nil)
				_ = loadWait(ctx, 6*time.Minute)
				if well := r.queries(func(q runQuery) bool { return q.reader == 1 }); len(well) == 0 {
					t.Errorf("the healthy process sent no query in 6 minutes; the hold was taken at %+v", r.noted(&r.taken))
				}
			})
			for _, processes := range []int{1, 2} {
				inBubble(t, func(t *testing.T, ctx context.Context) {
					r := newRunRig(t, pullsOf("acme", 20)...)
					for reader := range processes {
						go r.run(ctx, reader, cut)
					}
					_ = loadWait(ctx, 30*time.Minute)
					ended, taken := r.noted(&r.ended), r.noted(&r.taken)
					if len(ended) < 2 {
						t.Fatalf("%d processes that are cut off gave the hold up %d times in 30 minutes", processes, len(ended))
					}
					for _, end := range ended {
						for _, take := range taken {
							if take.reader == end.reader && take.start >= end.start && take.start < end.start+time.Minute {
								t.Errorf("of %d processes, process %d took the hold again %s after it gave it up", processes, take.reader, take.start-end.start)
							}
						}
					}
				})
			}
		})
	}
}

func TestASetThatGitHubRefusesPullByPullIsHalved(t *testing.T) {
	t.Parallel()
	const most, queries = 50, 5
	left := QueryChunk
	r := newPacedRig(t, pullsOf("acme", QueryChunk)...)
	r.answer = func(pulls []PullRequest) (Read, error) {
		if len(pulls) <= most {
			left -= len(pulls)
			return r.all(pulls, Mergeable), nil
		}
		nulls, refusals := make([]string, len(pulls)), make([]string, len(pulls))
		for i, p := range pulls {
			nulls[i] = fmt.Sprintf(`"p%s":null`, p.Number)
			refusals[i] = fmt.Sprintf(`{"type":"RESOURCE_LIMITS_EXCEEDED","path":["r0","p%s"],"message":"Resource limits for this query exceeded."}`, p.Number)
		}
		answers, err := ParseAnswer(pulls, fmt.Appendf(nil, `{"data":{"r0":{%s}},"errors":[%s]}`, strings.Join(nulls, ","), strings.Join(refusals, ",")))
		return Read{Answers: answers, Sent: true}, err
	}
	for len(r.queries) < queries && left > 0 {
		r.query()
	}
	if left > 0 {
		t.Errorf("%d queries left %d of %d pull requests unread, while GitHub answers %d at a time", len(r.queries), left, QueryChunk, most)
	}
}

func TestAReaderThatLostGitHubLeavesTheHoldInTime(t *testing.T) {
	t.Parallel()
	const most = 6 * time.Minute
	refused := errors.New("connection refused")
	for name, lookupsLast := range map[string]time.Duration{"lookups work": loadForever, "lookups fail": 0, "lookups fail once their cache ends": 10 * time.Minute} {
		for _, slow := range []bool{false, true} {
			for _, due := range []int{1, 2, 3, 20} {
				t.Run(fmt.Sprintf("%s, slow %t, %d due", name, slow, due), func(t *testing.T) {
					inBubble(t, func(t *testing.T, ctx context.Context) {
						r := newRunRig(t, pullsOf("acme", due)...)
						var failures []runQuery
						fail := func() error {
							r.note(&failures, runQuery{start: time.Since(r.began)})
							return refused
						}
						go r.run(ctx, 0, func(paced *Reader, g *runGitHub) {
							if slow {
								g.took = 9 * time.Second
							}
							g.answer = func([]PullRequest) (Read, error) { return Read{}, fail() }
							paced.Installation = func(ctx context.Context, _, _ string) (int64, error) {
								if time.Since(r.began) < lookupsLast {
									return 1, nil
								}
								if slow {
									_ = loadWait(ctx, 10*time.Second)
								}
								return 0, fail()
							}
						})
						go r.run(ctx, 1, nil)
						_ = loadWait(ctx, 90*time.Minute)
						well := r.queries(func(q runQuery) bool { return q.reader == 1 })
						if len(failures) == 0 || len(well) == 0 {
							t.Fatalf("in 90 minutes the first process failed %d times and the healthy one asked %d times", len(failures), len(well))
						}
						if took := well[0].start - failures[0].start; took > most {
							t.Errorf("the healthy process first asked %s after the first failure, over %s", took, most)
						}
					})
				})
			}
		}
	}
}

func TestTwoProcessesWithoutGitHubKeepAsking(t *testing.T) {
	t.Parallel()
	const most, runs = FailedWait + time.Minute, 3 * time.Hour
	const asks = FailedMost + 2 + int(runs/FailedWait)
	for _, due := range []int{1, 2} {
		inBubble(t, func(t *testing.T, ctx context.Context) {
			pulls := pullsOf("acme", due)
			r := newRunRig(t, pulls...)
			for reader := range 2 {
				go r.run(ctx, reader, func(_ *Reader, g *runGitHub) {
					g.answer = func([]PullRequest) (Read, error) { return Read{}, errors.New("502") }
				})
			}
			_ = loadWait(ctx, runs)
			for _, p := range pulls {
				asked := r.queries(func(q runQuery) bool { return q.names(p) })
				if len(asked) > asks {
					t.Errorf("with %d due #%s was asked %d times in %s without GitHub, want at most %d", due, p.Number, len(asked), runs, asks)
				}
				last := time.Duration(0)
				for _, q := range append(asked, runQuery{start: runs}) {
					if gap := q.start - last; gap > most {
						t.Errorf("with %d due #%s was not asked for %s before %s", due, p.Number, gap, q.start)
					}
					last = q.start
				}
			}
		})
	}
}

func TestANewHoldStartsWithoutTheOldWaits(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T, ctx context.Context) {
		r := newRunRig(t, pullsOf("acme", 1)...)
		go r.run(ctx, 0, func(_ *Reader, g *runGitHub) {
			g.answer = func([]PullRequest) (Read, error) { return Read{}, errors.New("502") }
		})
		_ = loadWait(ctx, time.Hour)
		taken := r.noted(&r.taken)
		if len(taken) < 3 {
			t.Fatalf("the hold was taken %d times in an hour without GitHub", len(taken))
		}
		for _, take := range taken {
			if asked := r.queries(func(q runQuery) bool { return q.start >= take.start }); len(asked) > 0 {
				requireBetween(t, "the first ask of a new hold", asked[0].start-take.start, QueryTimeout, QueryTimeout+lookLate)
			}
		}
		asked := r.queries(func(runQuery) bool { return true })
		if len(asked) < FailedMost {
			t.Fatalf("GitHub was asked %d times in an hour without GitHub, want %d or more", len(asked), FailedMost)
		}
		parked := asked[FailedMost-1].start
		i := slices.IndexFunc(taken, func(take runQuery) bool { return take.start > parked })
		if i < 0 {
			t.Fatalf("the hold was not taken again after the failure at %s that parked the record", parked)
		}
		if !slices.ContainsFunc(asked, func(q runQuery) bool {
			return q.start >= taken[i].start && q.start <= taken[i].start+QueryTimeout+lookLate
		}) {
			t.Errorf("the hold taken at %s, after the failure at %s that parked the record, did not try it", taken[i].start, parked)
		}
	})
}

func TestShortLossesOfNATSKeepTheHold(t *testing.T) {
	t.Parallel()
	const runs, limit, every, lasts = 35 * time.Minute, 40 * time.Minute, 5 * time.Minute, 5 * time.Second
	inBubble(t, func(t *testing.T, ctx context.Context) {
		r := newRunRig(t, pullsOf("acme", 1)...)
		var losses atomic.Int64
		go r.run(ctx, 0, func(paced *Reader, g *runGitHub) {
			g.answer = func([]PullRequest) (Read, error) {
				return Read{}, &HeldError{Wait: limit, Err: errors.New("rate limited")}
			}
			paced.Bucket = func() (Bucket, error) {
				if since := time.Since(r.began); since > every && since%every < lasts {
					losses.Add(1)
					return nil, nats.ErrConnectionClosed
				}
				return r.bucket, nil
			}
		})
		_ = loadWait(ctx, runs)
		if ended := r.noted(&r.ended); len(ended) != 0 {
			t.Errorf("short losses of NATS ended the hold at %+v", ended)
		}
		if met := losses.Load(); met < int64(runs/every)-1 {
			t.Errorf("the reader met %d losses, want one each %s", met, every)
		}
	})
}

func TestAStopDuringALookupWritesNoWait(t *testing.T) {
	t.Parallel()
	const stop, most = time.Second, time.Second
	for _, tc := range []struct {
		name   string
		lookup func(context.Context) error
		waits  int
	}{
		{"the lookup ends by the stop", func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }, 0},
		{"the App is not installed", func(context.Context) error { return ErrNoInstalledRepository }, 51},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inBubble(t, func(t *testing.T, ctx context.Context) {
				pulls := pullsOf("acme", 458)
				r := newPacedRig(t, pulls...)
				r.reader.Now, r.bucket.slow = time.Now, 10*time.Millisecond
				r.reader.Installation = func(ctx context.Context, _, _ string) (int64, error) { return 0, tc.lookup(ctx) }
				stopping, cancel := context.WithTimeout(ctx, stop)
				defer cancel()
				began := time.Now()
				r.reader.Pass(stopping)
				if took := time.Since(began) - stop; took > most {
					t.Errorf("the pass ended %s after the stop, over %s", took, most)
				}
				waits := 0
				for _, p := range pulls {
					if r.record(p).NextReadAt != 0 {
						waits++
					}
				}
				if waits > tc.waits {
					t.Errorf("%d waits were written, want at most %d", waits, tc.waits)
				}
			})
		})
	}
}

type slowCatalog struct {
	accounts []string
	list     func(context.Context) ([]string, error)
}

func (c slowCatalog) ReadInstallations(context.Context) ([]Installation, error) {
	installations := make([]Installation, len(c.accounts))
	for i, account := range c.accounts {
		installations[i] = Installation{ID: int64(i + 1), AccountLogin: account}
	}
	return installations, nil
}

func (c slowCatalog) ReadInstallationRepositoriesByID(ctx context.Context, _ int64) ([]string, error) {
	return c.list(ctx)
}

func TestSlowTopicListsHoldBackNoPullRequest(t *testing.T) {
	t.Parallel()
	const most = 5 * time.Minute
	accounts := []string{"one", "two", "three", "four"}
	for name, list := range map[string]func(context.Context) ([]string, error){
		"each list times out": func(ctx context.Context) ([]string, error) {
			return nil, cmp.Or(loadWait(ctx, 10*time.Second), context.DeadlineExceeded)
		},
		"each list takes 40 s": func(ctx context.Context) ([]string, error) {
			return []string{"one/other"}, loadWait(ctx, 40*time.Second)
		},
	} {
		for _, due := range []int{1, 8, 458} {
			t.Run(fmt.Sprintf("%s, %d due", name, due), func(t *testing.T) {
				inBubble(t, func(t *testing.T, ctx context.Context) {
					pulls := pullsOf("acme", due)
					r := newRunRig(t)
					go r.run(ctx, 0, func(paced *Reader, g *runGitHub) {
						g.took = 5 * time.Second
						seen := map[PullRequest]bool{}
						g.answer = func(pulls []PullRequest) (Read, error) {
							read := readEach(pulls, Answer{State: "OPEN", Head: "h", Base: "main", Mergeable: Conflicting})
							for p, answer := range read.Answers {
								if !seen[p] {
									seen[p], answer.Mergeable = true, Unknown
									read.Answers[p] = answer
								}
							}
							return read, nil
						}
						paced.NewResolver = func() RepositoryResolver { return NewRepositoryResolver(slowCatalog{accounts, list}) }
					})
					go func() {
						for topics := 0; ctx.Err() == nil; _ = loadWait(ctx, 30*time.Second) {
							for range 5 {
								topics++
								r.owe(PullRequest{Owner: accounts[topics%len(accounts)], Repo: "site", Number: strconv.Itoa(topics), TopicOnly: true})
							}
						}
					}()
					_ = loadWait(ctx, 10*time.Minute)
					r.owe(pulls...)
					_ = loadWait(ctx, most)
					untold := slices.DeleteFunc(pulls, func(p PullRequest) bool { return r.record(p).Pending != nil })
					if len(untold) > 0 {
						t.Errorf("%s after the push %d of %d conflicts are not confirmed, after %d queries", most, len(untold), due, len(r.queries(func(runQuery) bool { return true })))
					}
				})
			})
		}
	}
}

func TestAFailedSetGetsItsTurnUnderAlternatingPushes(t *testing.T) {
	t.Parallel()
	const bases, pullsOfBase, unknowns, took, most = 4, 22, 2, 5 * time.Second, 10 * time.Minute
	bad := PullRequest{Owner: "acme", Repo: "bad", Number: "1"}
	unknown := map[PullRequest]int{}
	r := newPacedRig(t, bad)
	pushes := 0
	push := func() {
		for _, p := range pullsOf("acme", pullsOfBase) {
			p.Repo = "r" + strconv.Itoa(pushes%bases)
			unknown[p] = unknowns
			r.owe(p)
		}
		pushes++
	}
	r.answer = func(pulls []PullRequest) (Read, error) {
		r.now = r.now.Add(took)
		if slices.Contains(pulls, bad) {
			return Read{Sent: true, Took: took}, errors.New("502")
		}
		read := r.all(pulls, Mergeable)
		read.Took = took
		for p, answer := range read.Answers {
			if unknown[p] > 0 {
				unknown[p]--
				answer.Mergeable = Unknown
				read.Answers[p] = answer
			}
		}
		return read, nil
	}
	for range bases {
		push()
	}
	for r.reader.tried[bad].alone < aloneDoubles+1 {
		r.query()
	}
	failed := r.queries[len(r.queries)-1].at
	r.runUntil(failed+7*time.Minute, nil)
	for r.at() < failed+time.Hour {
		push()
		if q := r.query(); q.names(bad) {
			requireBetween(t, "the ask after the failure", q.at-failed, 8*time.Minute, most)
			return
		}
	}
	t.Errorf("the pull request that failed was not asked again in an hour, while %d pushes came", pushes)
}
