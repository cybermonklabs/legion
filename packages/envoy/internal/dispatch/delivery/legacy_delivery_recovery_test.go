package delivery

import (
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
)

func (r *wholeHistoryRig) legacyDelivery(t *testing.T) {
	t.Helper()
	r.refresh(t)
	storeListedDelivery(t, r, &r.issues.own)
	r.wantBothRows(t, "after the refresh and the legacy delivery write", r.issues.own)
	unread, err := ListUnreadAttributionPullRequests(r.ctx, r.pool, attributionBackfillRows)
	if err != nil || len(unread) != 0 {
		t.Fatalf("the legacy delivery's inputs are listed unread: %v, %v; want them complete", unread, err)
	}
	if r.legacyProved(t) {
		t.Fatal("the legacy delivery already holds whole-history proof")
	}
}

func (r *wholeHistoryRig) legacyProved(t *testing.T) bool {
	t.Helper()
	return count(t, r.ctx, r.pool, `select count(*) from delivery_pull_requests
		where repo = $1 and number = $2 and attribution_keys_version = $3 and attribution_keys_head = $4 and attribution_keys_base = 'main'
			and attribution_keys_repository_id = $5 and attribution_keys_pull_request_id = $6`,
		gadgetsRepo, r.h.number, wholeHistoryKeysVersion, r.h.headSHA(), testRepositoryID(gadgetsRepo), testPullRequestID(gadgetsRepo, r.h.number)) == 1
}

func (r *wholeHistoryRig) legacyBackedOff(t *testing.T) bool {
	t.Helper()
	return count(t, r.ctx, r.pool, `select count(*) from delivery_pull_requests
		where repo = $1 and number = $2 and attribution_retry_after > now()`, gadgetsRepo, r.h.number) == 1
}

func (r *wholeHistoryRig) legacyExec(t *testing.T, statement string) {
	t.Helper()
	tag, err := r.pool.Exec(r.ctx, statement, gadgetsRepo, r.h.number)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("%s: %d rows, %v; want one", statement, tag.RowsAffected(), err)
	}
}

func (r *wholeHistoryRig) legacyReconcile() *Reconcile {
	reconcile := NewReconcile(r.pool, r.client, events.NewBroker(), NewAttributor())
	reconcile.clock = noPageWaits{}
	return reconcile
}

func (r *wholeHistoryRig) legacyBackfill(t *testing.T) historyCallCounts {
	t.Helper()
	before := r.calls.counts()
	if err := r.legacyReconcile().reconcileAttributionInputs(r.ctx); err != nil {
		t.Fatalf("read the attribution inputs: %v", err)
	}
	got := r.calls.counts()
	return historyCallCounts{pull: got.pull - before.pull, first: got.first - before.first, list: got.list - before.list,
		compare: got.compare - before.compare, commitPulls: got.commitPulls - before.commitPulls}
}

func (r *wholeHistoryRig) legacyWalk(t *testing.T, step string) {
	t.Helper()
	if _, err := NewAttributor().AttributePullRequests(r.ctx, r.pool, events.NewBroker(), AttributionResolveBatch); err != nil {
		t.Fatalf("%s: attribute the stored rows: %v", step, err)
	}
	r.wantBothRows(t, step+" and the stored walk", r.issues.own)
}

func TestALegacyDeliveryIsProvedByOneRead(t *testing.T) {
	t.Parallel()
	for i, row := range []struct{ name, spoil string }{
		{name: "a row no release proved"},
		{name: "an older release's write of the same inputs", spoil: "attribution_title_keys = attribution_title_keys"},
		{name: "proof at another head", spoil: "attribution_keys_head = 'another-head'"},
		{name: "proof of another pull request", spoil: "attribution_keys_pull_request_id = attribution_keys_pull_request_id + 1"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newWholeHistoryRig(t, 22701+10*i, true)
			r.legacyDelivery(t)
			if row.spoil != "" {
				r.legacyBackfill(t)
				if !r.legacyProved(t) {
					t.Fatal("the first recovery left no proof to spoil")
				}
				r.legacyExec(t, `update delivery_pull_requests set `+row.spoil+` where repo = $1 and number = $2`)
			}
			moves := len(attributionEvents(t, r.ctx, r.pool, r.issues.own))
			r.legacyWalk(t, "before the recovery")
			if r.legacyProved(t) {
				t.Fatal("the stored walk proved the delivery without a read")
			}

			if got := r.legacyBackfill(t); got != (historyCallCounts{pull: 1}) {
				t.Errorf("the recovery made %+v calls, want one read of the pull request", got)
			}
			if !r.legacyProved(t) {
				t.Error("the recovery left the delivery unproved")
			}
			if row := deliveryReadOf(t, r.ctx, r.pool, gadgetsRepo, r.h.number); row.stale || !slices.Equal(row.trailers, r.wholeTrailers(true)) {
				t.Errorf("after the recovery the delivery is stale %t with trailers %v, want current with %v", row.stale, row.trailers, r.wholeTrailers(true))
			}
			r.legacyWalk(t, "after the recovery")
			if got := r.legacyBackfill(t); got != (historyCallCounts{}) {
				t.Errorf("the next pass made %+v calls of a proved delivery, want none", got)
			}
			if got := len(attributionEvents(t, r.ctx, r.pool, r.issues.own)); got != moves {
				t.Errorf("the recovery appended %d attribution events, want none", got-moves)
			}
		})
	}
}

func TestAnUnchangedRefreshThenALaterIssueMovesALegacyDeliveryOnce(t *testing.T) {
	t.Parallel()
	m := newEveryMove(t)
	const number = 2342
	m.merge(number, &firstSourcePull{
		title: "feat: the work", body: "Works on it.", branch: "legion/gdgt-98", commits: []string{"Do the work"},
	})
	before := headReadOf(t, m.ctx, m.pool, gadgetsRepo, number).digest
	m.refresh(number)
	if after := headReadOf(t, m.ctx, m.pool, gadgetsRepo, number).digest; before == nil || !sameText(before, after) {
		t.Fatalf("the refresh of the unchanged pull request changed its inputs from %q to %q", creditedTo(before), creditedTo(after))
	}
	m.credited(number, "the unchanged refresh", "")

	created := seedGadgetsIssue(t, m.ctx, m.pool, 98)
	m.stored()
	m.credited(number, "the stored pass before the recovery", "")
	for pass := 1; pass <= 2; pass++ {
		m.pass()
		m.credited(number, fmt.Sprintf("pass %d after the issue was created", pass), created)
		if got := len(attributionEvents(t, m.ctx, m.pool, created)); got != 1 {
			t.Fatalf("after pass %d %s carries %d attribution events, want 1", pass, created, got)
		}
	}
}

func TestLegacyDeliveriesTakeOnlyWhatTheUnreadRowsLeave(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		unread int
		served bool
		proved int
	}{
		{name: "one row left", unread: attributionBackfillRows - 1, proved: 1},
		{name: "no row left", unread: attributionBackfillRows},
		{name: "no call left", unread: attributionBackfillRows - 1, served: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := newEveryMove(t)
			const newer, older, first = 3500, 3501, 3600
			for _, number := range []int{newer, older} {
				m.merge(number, &firstSourcePull{title: "feat: the work", body: "Works on it.", branch: "topic", commits: []string{"Do the work"}})
			}
			pull := firstSourcePull{
				title: "feat: the work", body: "Dispatch: " + m.issues.own, branch: "topic", commits: []string{"Do the work"}, merged: true,
			}
			var asked, calls atomic.Int32
			m.fake.handle("GET /repos/acme/gadgets/pulls/{number}", func(w http.ResponseWriter, r *http.Request) {
				asked.Add(1)
				calls.Add(1)
				number, err := strconv.Atoi(r.PathValue("number"))
				if err != nil || !tc.served {
					w.WriteHeader(http.StatusNotFound)
					fmt.Fprint(w, `{"message":"Not Found"}`)
					return
				}
				mustEncode(t, w, firstSourcePullJSON(number, pull))
			})
			m.fake.handle("GET /repos/acme/gadgets/pulls/{number}/commits", func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				number, err := strconv.Atoi(r.PathValue("number"))
				if err != nil {
					t.Errorf("the commit list names pull request %q", r.PathValue("number"))
				}
				mustEncode(t, w, firstSourceCommitsJSON(number, pull))
			})
			for number := first; number < first+tc.unread; number++ {
				storeFirstSourceDelivery(t, m.ctx, m.pool, number, pull, &m.issues.own)
				if err := ForgetAttributionInputs(m.ctx, m.pool, gadgetsRepo, number); err != nil {
					t.Fatalf("mark #%d's inputs stale: %v", number, err)
				}
			}
			if _, err := m.pool.Exec(m.ctx, `
				update delivery_pull_requests set merged_at = now() - case number when $2 then interval '0' when $3 then interval '1 hour' else interval '365 days' end
				where repo = $1`, gadgetsRepo, newer, older); err != nil {
				t.Fatalf("merge the legacy deliveries after the unread ones: %v", err)
			}
			proved := func(number int) int {
				t.Helper()
				return count(t, m.ctx, m.pool, `select count(*) from delivery_pull_requests
					where repo = $1 and number = $2 and attribution_keys_version = $3 and attribution_keys_head = $4`,
					gadgetsRepo, number, wholeHistoryKeysVersion, firstSourceHead(number))
			}

			m.backfill()
			if got := int(asked.Load()); !tc.served && got != tc.unread {
				t.Errorf("the pass asked for %d of the %d unread rows, want every one before a legacy row", got, tc.unread)
			}
			if got := int(calls.Load()) + proved(newer) + proved(older); got > attributionBackfillCalls {
				t.Errorf("the pass made %d calls, past its budget of %d", got, attributionBackfillCalls)
			}
			if got := proved(newer); got != tc.proved {
				t.Errorf("the pass proved the newer legacy row %d times, want %d", got, tc.proved)
			}
			if proved(older) != 0 {
				t.Error("the pass proved the older legacy row past what the unread rows left")
			}
			if n := count(t, m.ctx, m.pool, `select count(*) from delivery_pull_requests
				where repo = $1 and number in ($2, $3) and attribution_retry_after is not null`, gadgetsRepo, newer, older); n != 0 {
				t.Errorf("%d legacy rows back off a read the pass never made", n)
			}
			m.backfill()
			if proved(newer) != 1 || proved(older) != 1 {
				t.Error("the next pass, with the unread rows read or backed off, left a legacy row unproved")
			}
		})
	}
}

func TestALegacyDeliveryKeepsTheRetryItsFailureHas(t *testing.T) {
	t.Parallel()
	for i, row := range []struct {
		name     string
		fail     func(t *testing.T, r *wholeHistoryRig)
		calls    historyCallCounts
		backsOff bool
	}{
		{
			name:  "gone",
			fail:  func(_ *testing.T, r *wholeHistoryRig) { r.h.fail = failing("pull", 1, http.StatusNotFound) },
			calls: historyCallCounts{pull: 1}, backsOff: true,
		},
		{
			name: "refused for good",
			fail: func(t *testing.T, r *wholeHistoryRig) {
				r.legacyExec(t, `update pull_request_heads set commit_keys_head = null, commit_keys_base = null, commit_keys_version = null
					where repo = $1 and number = $2`)
				r.legacyExec(t, fmt.Sprintf(`update pull_request_heads set credit_origin = %d where repo = $1 and number = $2`, creditWhole))
				r.refuseTheWholeHistory()
			},
			calls: historyCallCounts{pull: 1, list: 3, compare: 1}, backsOff: true,
		},
		{
			name:  "an outage",
			fail:  func(_ *testing.T, r *wholeHistoryRig) { r.h.fail = failing("pull", 1, http.StatusBadGateway) },
			calls: historyCallCounts{pull: githubPageAttempts},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newWholeHistoryRig(t, 22751+10*i, true)
			r.legacyDelivery(t)
			listed := deliveryReadOf(t, r.ctx, r.pool, gadgetsRepo, r.h.number).trailers
			row.fail(t, r)

			if got := r.legacyBackfill(t); got != row.calls {
				t.Errorf("the failed recovery made %+v calls, want %+v", got, row.calls)
			}
			if got := r.legacyBackedOff(t); got != row.backsOff {
				t.Errorf("after the failed recovery the delivery backs off %t, want %t", got, row.backsOff)
			}
			if got := deliveryReadOf(t, r.ctx, r.pool, gadgetsRepo, r.h.number); r.legacyProved(t) || got.stale || !slices.Equal(got.trailers, listed) {
				t.Errorf("the failed recovery left the delivery %+v, proved %t; want its stored inputs, unproved", got, r.legacyProved(t))
			}
			r.legacyWalk(t, "after the failed recovery")
			again := row.calls
			if row.backsOff {
				again = historyCallCounts{}
			}
			if got := r.legacyBackfill(t); got != again {
				t.Errorf("the next pass made %+v calls, want %+v", got, again)
			}

			r.h.fail, r.h.commits, r.h.total = nil, nil, nil
			if row.backsOff {
				r.legacyExec(t, `update delivery_pull_requests set attribution_retry_after = now() - interval '1 second' where repo = $1 and number = $2`)
			}
			r.legacyBackfill(t)
			if !r.legacyProved(t) {
				t.Error("GitHub's answer after the failure left the delivery unproved")
			}
			r.legacyWalk(t, "after GitHub answers")
		})
	}
}

func TestASupersededLegacyRecoveryIsReadAgain(t *testing.T) {
	t.Parallel()
	r := newWholeHistoryRig(t, 22791, true)
	r.legacyDelivery(t)
	var superseded atomic.Bool
	r.h.fail = func(_ http.ResponseWriter, _ *http.Request, what string, _ int) bool {
		if what == "pull" && superseded.CompareAndSwap(false, true) {
			if _, err := r.pool.Exec(r.ctx, `update delivery_pull_requests set updated_at = updated_at + interval '1 second'
				where repo = $1 and number = $2`, gadgetsRepo, r.h.number); err != nil {
				t.Errorf("write the delivery during its read: %v", err)
			}
		}
		return false
	}
	if got := r.legacyBackfill(t); got != (historyCallCounts{pull: 1}) || !superseded.Load() {
		t.Fatalf("the superseded recovery made %+v calls, superseded %t; want one read overtaken by a write", got, superseded.Load())
	}
	if r.legacyProved(t) || r.legacyBackedOff(t) {
		t.Errorf("after a superseded read the delivery is proved %t, backed off %t; want neither", r.legacyProved(t), r.legacyBackedOff(t))
	}
	if got := r.legacyBackfill(t); got != (historyCallCounts{pull: 1}) || !r.legacyProved(t) {
		t.Errorf("the next pass made %+v calls, proved %t; want one read and proof", got, r.legacyProved(t))
	}
}

func TestALegacyDeliveryWaitsForItsHeadsIdentity(t *testing.T) {
	t.Parallel()
	for i, row := range []struct {
		name, identity string
		calls          historyCallCounts
		read           bool
	}{
		{name: "no identity", identity: "pull_repository_id = null, pull_request_id = null, attribution_rule = 0", read: true},
		{name: "another repository's identity", identity: "pull_repository_id = pull_repository_id + 1", calls: historyCallCounts{pull: 1, list: 3, compare: 2}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newWholeHistoryRig(t, 22801+10*i, true)
			r.legacyDelivery(t)
			r.legacyExec(t, `update pull_request_heads set `+row.identity+` where repo = $1 and number = $2`)
			r.legacyExec(t, fmt.Sprintf(`update pull_request_heads set credit_origin = %d where repo = $1 and number = $2`, creditWhole))

			if got := r.legacyBackfill(t); got != row.calls {
				t.Errorf("the backfill made %+v calls, want %+v", got, row.calls)
			}
			if head := headReadOf(t, r.ctx, r.pool, gadgetsRepo, r.h.number); head.issue != r.issues.own || head.read != row.read {
				t.Errorf("the backfill left the head %+v, want its credit and read %t", head, row.read)
			}
			if r.legacyProved(t) || r.legacyBackedOff(t) {
				t.Errorf("under a head of %s the delivery is proved %t, backed off %t; want neither", row.name, r.legacyProved(t), r.legacyBackedOff(t))
			}
			if got := r.legacyBackfill(t); got != (historyCallCounts{}) {
				t.Errorf("the next backfill made %+v calls before the head's refresh, want none", got)
			}

			if err := r.legacyReconcile().reconcilePullRequestHeads(r.ctx, time.Now()); err != nil {
				t.Fatalf("refresh the due head: %v", err)
			}
			if got := r.legacyBackfill(t); got != (historyCallCounts{pull: 1}) || !r.legacyProved(t) {
				t.Errorf("after the head's refresh the backfill made %+v calls, proved %t; want one read and proof", got, r.legacyProved(t))
			}
			r.legacyWalk(t, "after the head's refresh")
			if got := r.legacyBackfill(t); got != (historyCallCounts{}) {
				t.Errorf("the pass after the proof made %+v calls, want none", got)
			}
		})
	}
}

func TestImpossibleLegacyDeliveriesLetAnOlderOneBeProved(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, spoil string
		renamed     bool
	}{
		{name: "the repository was renamed", renamed: true},
		{name: "the head names another commit", spoil: `head_sha = 'another-head'`},
		{name: "the head names another base", spoil: `base_ref = 'release'`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := newEveryMove(t)
			const older, first = 3700, 3800
			pulls := map[int]*firstSourcePull{}
			var mu sync.Mutex
			asked, listed := map[int]int{}, map[int]int{}
			served := func(r *http.Request, calls *map[int]int) (int, firstSourcePull) {
				number, err := strconv.Atoi(r.PathValue("number"))
				if err != nil {
					t.Errorf("the request names pull request %q", r.PathValue("number"))
				}
				mu.Lock()
				defer mu.Unlock()
				(*calls)[number]++
				return number, *pulls[number]
			}
			m.fake.handle("GET /repos/acme/gadgets/pulls/{number}", func(w http.ResponseWriter, r *http.Request) {
				number, pull := served(r, &asked)
				answer := firstSourcePullJSON(number, pull)
				if pull.baseRepo != "" {
					answer["id"] = testPullRequestID(pull.baseRepo, number)
				}
				mustEncode(t, w, answer)
			})
			m.fake.handle("GET /repos/acme/gadgets/pulls/{number}/commits", func(w http.ResponseWriter, r *http.Request) {
				number, pull := served(r, &listed)
				mustEncode(t, w, firstSourceCommitsJSON(number, pull))
			})
			reads := func() (map[int]int, map[int]int) {
				mu.Lock()
				defer mu.Unlock()
				gotAsked, gotListed := asked, listed
				asked, listed = map[int]int{}, map[int]int{}
				return gotAsked, gotListed
			}
			numbers := []int{older}
			for number := first; number < first+attributionBackfillRows; number++ {
				numbers = append(numbers, number)
			}
			for _, number := range numbers {
				pulls[number] = &firstSourcePull{title: "feat: the work", body: "Works on it.", branch: "topic", commits: []string{"Do the work"}, merged: true}
				m.refresh(number)
				storeFirstSourceDelivery(t, m.ctx, m.pool, number, *pulls[number], readHead(t, m.ctx, m.pool, gadgetsRepo, number).IssueKey)
			}
			if _, err := m.pool.Exec(m.ctx, `
				update delivery_pull_requests set merged_at = now() - case when number = $2 then interval '365 days' else interval '0' end
				where repo = $1`, gadgetsRepo, older); err != nil {
				t.Fatalf("merge the recoverable delivery before the impossible ones: %v", err)
			}
			if tc.renamed {
				for number := first; number < first+attributionBackfillRows; number++ {
					pulls[number].baseRepo, pulls[number].headRepo = "acme-corp/gadgets", "acme-corp/gadgets"
				}
			} else {
				if _, err := m.pool.Exec(m.ctx, `update pull_request_heads set `+tc.spoil+` where repo = $1 and number >= $2`, gadgetsRepo, first); err != nil {
					t.Fatalf("move the stored heads: %v", err)
				}
				if _, err := m.pool.Exec(m.ctx, `update pull_request_heads set credit_origin = $3 where repo = $1 and number >= $2`,
					gadgetsRepo, first, int(creditWhole)); err != nil {
					t.Fatalf("certify the moved heads' credit: %v", err)
				}
			}
			proved := func(from int) int {
				t.Helper()
				return count(t, m.ctx, m.pool, `select count(*) from delivery_pull_requests
					where repo = $1 and number >= $2 and attribution_keys_version = $3 and attribution_keys_head is not null`,
					gadgetsRepo, from, wholeHistoryKeysVersion)
			}
			reads()

			m.backfill()
			m.backfill()
			gotAsked, _ := reads()
			for number := first; number < first+attributionBackfillRows; number++ {
				if gotAsked[number] != 1 {
					t.Errorf("two passes asked for impossible #%d %d times, want once", number, gotAsked[number])
				}
			}
			if proved(older) != 1 || proved(first) != 0 {
				t.Errorf("two passes proved %d deliveries from #%d and %d impossible ones, want the older one alone", proved(older), older, proved(first))
			}
			backedOff := count(t, m.ctx, m.pool, `select count(*) from delivery_pull_requests
				where repo = $1 and number >= $2 and attribution_retry_after > now()`, gadgetsRepo, first)
			due := count(t, m.ctx, m.pool, `select count(*) from pull_request_heads
				where repo = $1 and number >= $2 and checked_at is null`, gadgetsRepo, first)
			wantBackedOff, wantDue := 0, attributionBackfillRows
			if tc.renamed {
				wantBackedOff, wantDue = attributionBackfillRows, 0
			}
			if backedOff != wantBackedOff || due != wantDue {
				t.Errorf("the refused reads left %d deliveries backed off and %d heads due, want %d and %d", backedOff, due, wantBackedOff, wantDue)
			}
			m.backfill()
			gotAsked, gotListed := reads()
			if len(gotAsked) != 0 || len(gotListed) != 0 {
				t.Errorf("a pass before the retry or refresh asked for pulls %v and commits %v, want none", gotAsked, gotListed)
			}

			if tc.renamed {
				for number := first; number < first+attributionBackfillRows; number++ {
					pulls[number].baseRepo, pulls[number].headRepo = "", ""
				}
				if _, err := m.pool.Exec(m.ctx, `update delivery_pull_requests set attribution_retry_after = now() - interval '1 second'
					where repo = $1 and number >= $2`, gadgetsRepo, first); err != nil {
					t.Fatalf("make the renamed deliveries' retry due: %v", err)
				}
			} else {
				m.heads()
				reads()
			}
			m.backfill()
			gotAsked, gotListed = reads()
			if got := proved(first); got != attributionBackfillRows || len(gotListed) != 0 {
				t.Errorf("after the retry or refresh one pass proved %d of %d deliveries with commit reads %v, want all from the stored keys", got, attributionBackfillRows, gotListed)
			}
			for number := first; number < first+attributionBackfillRows; number++ {
				if gotAsked[number] != 1 {
					t.Errorf("the pass after the retry or refresh asked for #%d %d times, want once", number, gotAsked[number])
				}
			}
		})
	}
}

func TestALegacyRecoveryJudgesTheHeadTheWalkFollows(t *testing.T) {
	t.Parallel()
	const other = "Acme/Gadgets"
	copyHead := func(t *testing.T, r *wholeHistoryRig) {
		t.Helper()
		if tag, err := r.pool.Exec(r.ctx, `
			insert into pull_request_heads
			select (jsonb_populate_record(null::pull_request_heads, to_jsonb(h) || jsonb_build_object('repo', $3::text))).*
			from pull_request_heads h where h.repo = $1 and h.number = $2`, gadgetsRepo, r.h.number, other); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("store #%d's head again under %s: %d rows, %v", r.h.number, other, tag.RowsAffected(), err)
		}
	}
	moveHead := func(t *testing.T, r *wholeHistoryRig, repo string) {
		t.Helper()
		for _, statement := range []string{
			`update pull_request_heads set head_sha = 'another-head' where repo = $1 and number = $2`,
			fmt.Sprintf(`update pull_request_heads set credit_origin = %d where repo = $1 and number = $2`, creditWhole),
		} {
			if _, err := r.pool.Exec(r.ctx, statement, repo, r.h.number); err != nil {
				t.Fatalf("move #%d's head under %s: %v", r.h.number, repo, err)
			}
		}
	}

	t.Run("a proved winner beside an unproved loser", func(t *testing.T) {
		t.Parallel()
		r := newWholeHistoryRig(t, 22861, true)
		r.legacyDelivery(t)
		r.legacyBackfill(t)
		if !r.legacyProved(t) {
			t.Fatal("the recovery left the winner unproved")
		}
		copyHead(t, r)
		moveHead(t, r, other)
		if got := r.legacyBackfill(t); got != (historyCallCounts{}) || !r.legacyProved(t) {
			t.Errorf("beside the loser the pass made %+v calls, proved %t; want no read and the winner's proof", got, r.legacyProved(t))
		}
	})
	t.Run("an impossible winner beside a sound loser", func(t *testing.T) {
		t.Parallel()
		r := newWholeHistoryRig(t, 22871, true)
		spelled := pullRequest300(r.h.number, r.issues.own, r.issues.bystander)
		spelled.repo = other
		serveHistory(t, r.fake, spelled)
		r.legacyDelivery(t)
		copyHead(t, r)
		moveHead(t, r, gadgetsRepo)
		if got := r.legacyBackfill(t); got.pull != 1 || r.legacyProved(t) || r.legacyBackedOff(t) {
			t.Errorf("the pass made %+v calls, proved %t, backed off %t; want one pull request read and neither", got, r.legacyProved(t), r.legacyBackedOff(t))
		}
		if due := count(t, r.ctx, r.pool, `select count(*) from pull_request_heads
			where lower(repo) = lower($1) and number = $2 and checked_at is null`, gadgetsRepo, r.h.number); due != 2 {
			t.Errorf("the impossible winner left %d head rows due, want both spellings", due)
		}
		if got := r.legacyBackfill(t); got != (historyCallCounts{}) {
			t.Errorf("before the head's refresh the next pass made %+v calls, want none", got)
		}
		if err := r.legacyReconcile().reconcilePullRequestHeads(r.ctx, time.Now()); err != nil {
			t.Fatalf("refresh the due heads: %v", err)
		}
		r.legacyBackfill(t)
		if !r.legacyProved(t) {
			t.Error("the pass after the head's refresh left the delivery unproved")
		}
		if got := r.legacyBackfill(t); got != (historyCallCounts{}) {
			t.Errorf("the pass after the proof made %+v calls, want none", got)
		}
	})
}

func TestAGoneUnreadDeliveryIsReadOnceInAPass(t *testing.T) {
	t.Parallel()
	for i, row := range []struct{ name, spelling string }{
		{name: "one spelling"},
		{name: "a complete row under another spelling", spelling: "Acme/Gadgets"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newWholeHistoryRig(t, 22881+10*i, true)
			r.legacyDelivery(t)
			if row.spelling != "" {
				(&everyMove{t: t, ctx: r.ctx, pool: r.pool}).copyDeliveryRow(r.h.number, row.spelling)
			}
			eraseFirstSourceTrailerKeys(t, r.ctx, r.pool, r.h.number)
			r.h.fail = failing("pull", 1, http.StatusNotFound)
			for pass, want := range []historyCallCounts{{pull: 1}, {pull: 1}, {}} {
				if got := r.legacyBackfill(t); got != want {
					t.Errorf("pass %d made %+v calls, want %+v", pass+1, got, want)
				}
			}
			if n := count(t, r.ctx, r.pool, `select count(*) from delivery_pull_requests
				where lower(repo) = lower($1) and number = $2 and (attribution_retry_after is null or attribution_retry_after <= now())`,
				gadgetsRepo, r.h.number); n != 0 || r.legacyProved(t) {
				t.Errorf("after GitHub answered gone %d rows are still due, proved %t; want every row backed off and unproved", n, r.legacyProved(t))
			}
		})
	}
}

func TestOnlyACompleteDeliveryOfAWholeCreditIsRecovered(t *testing.T) {
	t.Parallel()
	for i, row := range []struct{ name, change string }{
		{"a partial delivery", `update delivery_pull_requests set partial = true where repo = $1 and number = $2`},
		{"an unfetchable delivery", `update delivery_pull_requests set unfetchable_at = now() where repo = $1 and number = $2`},
		{"a head with no certified credit", `update pull_request_heads set title = title where repo = $1 and number = $2`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newWholeHistoryRig(t, 22831+10*i, true)
			r.legacyDelivery(t)
			r.legacyExec(t, row.change)
			if got := r.legacyBackfill(t); got != (historyCallCounts{}) || r.legacyProved(t) {
				t.Errorf("the backfill made %+v calls of %s, proved %t; want none", got, row.name, r.legacyProved(t))
			}
			if row.name != "a partial delivery" {
				return
			}
			if err := r.legacyReconcile().reconcilePartialPullRequests(r.ctx); err != nil {
				t.Fatalf("complete the partial delivery: %v", err)
			}
			if !r.legacyProved(t) {
				t.Error("the partial queue completed the delivery without proof")
			}
		})
	}
}
