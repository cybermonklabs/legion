package delivery

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestPushMergedNumberReadsTheSubjectsGitHubsMergesWrite(t *testing.T) {
	t.Parallel()
	for subject, want := range map[string]int64{
		"fix(daemon): a forward merge after the approval asks no new review (#6192)":                   6192,
		"test(envoy): cmd/listener's role keep tests are fast at their cause (TICKET-1) (#6077)":       6077,
		"feat(loadtest): the load-test harness of #2402 lands on main (TICKET-2) (#6284)":              6284,
		"Merge pull request #6301 from example-org/no-open-pr-poll":                                    6301,
		"  fix: a subject GitHub's own trim leaves no space around (#77)  ":                            77,
		"feat(loadtest): the load-test harness of #2402 lands on main":                                 0,
		"Revert \"fix: the thing\"; see #6192":                                                         0,
		"chore: bump (#0)":                                                                             0,
		"Merge branch 'main' into topic":                                                               0,
		"":                                                                                             0,
		"fix: a number of ten digits is no pull request a link reads (#1234567890)":                    0,
		"Merge pull request #12 from a fork, and the squash suffix too (#13)":                          12,
		"docs: GitHub writes the number last, so a parenthesis before it names nothing (#14) and more": 0,
	} {
		if got := pushMergedNumber(subject); got != want {
			t.Errorf("pushMergedNumber(%q) = %d, want %d", subject, got, want)
		}
	}
}

func pushHeads(t *testing.T, ctx context.Context, pool *store.Pool) {
	t.Helper()
	read := time.Now().Add(-time.Hour)
	eventAt := time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)
	for _, row := range []struct {
		number      int
		state, base string
		head        string
	}{
		{81, "open", "main", "topic"},
		{82, "merged", "main", "topic-82"},
		{83, "open", "release", "topic-83"},
		{84, "closed", "main", "topic-84"},
		{85, "open", "main", "other"},
	} {
		if err := UpsertPullRequestHead(ctx, pool, nil, withReadInputs(PullRequestHead{
			Repo: "acme/widgets", Number: row.number, HeadSHA: fmt.Sprintf("%040d", row.number), HeadRef: row.head,
			BaseRef: row.base, State: row.state, AttributionSource: string(sourceNone), AttributionComplete: true,
			Title: "the work", URL: fmt.Sprintf("https://github.com/acme/widgets/pull/%d", row.number),
			EventAt: &eventAt, CheckedAt: &read,
		})); err != nil {
			t.Fatalf("store the %s row #%d: %v", row.state, row.number, err)
		}
	}
}

func unreadHeadNumbers(t *testing.T, ctx context.Context, pool *store.Pool) []int {
	t.Helper()
	rows, err := pool.Query(ctx, `select number from pull_request_heads where repo = 'acme/widgets' and checked_at is null order by number`)
	if err != nil {
		t.Fatalf("read the unread rows: %v", err)
	}
	defer rows.Close()
	var numbers []int
	for rows.Next() {
		var number int
		if err := rows.Scan(&number); err != nil {
			t.Fatalf("read an unread row: %v", err)
		}
		numbers = append(numbers, number)
	}
	return numbers
}

func TestABranchPushThatSaysAPullRequestClosedLeavesItsOpenRowUnread(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	pushHeads(t, ctx, pool)
	const moved = "1111111111111111111111111111111111111111"
	for _, c := range []struct {
		name, repository, branch, after, subject string
		want                                     []int
	}{
		{"a squash merge on the base branch", "acme/widgets", "main", moved, "fix: the work (#81)", []int{81}},
		{"a merge commit on the base branch", "acme/widgets", "main", moved, "Merge pull request #81 from acme/topic", []int{81}},
		{"the repository spelled in GitHub's casing", "Acme/Widgets", "main", moved, "fix: the work (#81)", []int{81}},
		{"a squash merge on another branch than the row's base", "acme/widgets", "release", moved, "fix: the work (#81)", nil},
		{"a subject that mentions the number and merges another", "acme/widgets", "main", moved, "feat: the harness of #81 lands (#99)", nil},
		{"a merge of a pull request already merged", "acme/widgets", "main", moved, "fix: the work (#82)", nil},
		{"a merge of a pull request already closed", "acme/widgets", "main", moved, "fix: the work (#84)", nil},
		{"the head branch deleted", "acme/widgets", "topic", strings.Repeat("0", 40), "", []int{81}},
		{"the head branch of a SHA-256 repository deleted", "acme/widgets", "topic", strings.Repeat("0", 64), "", []int{81}},
		{"the head branch pushed on", "acme/widgets", "topic", moved, "fix: more work", nil},
		{"another repository's branch deleted", "acme/gadgets", "topic", strings.Repeat("0", 40), "", nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			if _, err := pool.Exec(ctx, `update pull_request_heads set checked_at = now() - interval '1 hour'`); err != nil {
				t.Fatalf("stamp every row read again: %v", err)
			}
			left, err := NewAttributor().LeaveClosedHeadsUnread(ctx, pool, c.repository, c.branch, c.after, c.subject)
			if err != nil {
				t.Fatalf("the push's check: %v", err)
			}
			got := unreadHeadNumbers(t, ctx, pool)
			if len(got) != len(c.want) || int(left) != len(c.want) || (len(got) == 1 && got[0] != c.want[0]) {
				t.Fatalf("the push left %d rows unread, %v, want %v", left, got, c.want)
			}
		})
	}
}

func TestAPushEnvelopeLeavesAnOpenRowUnreadUntilItsClosedEventStampsIt(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	pushHeads(t, ctx, pool)
	intake := newIntake(tuningFor(t), nil, pool, deliveryTestLeases(t, pool), newFakeGitHub(t).newTestClient(), nil, nil, NewAttributor())
	if _, failures := intake.eventApply().push(ctx, nil, map[string]string{
		"repo": "acme/widgets", "ref": "refs/heads/main", "after": "2222222222222222222222222222222222222222",
		"head_subject": "fix: the work (#81)",
	}); failures != nil {
		t.Fatalf("the push envelope: %v", failures)
	}
	if got := unreadHeadNumbers(t, ctx, pool); len(got) != 1 || got[0] != 81 {
		t.Fatalf("after the push the unread rows are %v, want [81]", got)
	}
	stale, err := ListStalePullRequestHeads(ctx, pool, PullRequestHeadBatch)
	if err != nil || len(stale) != 1 || stale[0].Number != 81 {
		t.Fatalf("the reconcile's batch after the push is %+v (%v), want #81 alone", stale, err)
	}

	read := time.Now()
	eventAt := time.Date(2026, 11, 30, 1, 0, 0, 0, time.UTC)
	if err := UpsertPullRequestHead(ctx, pool, nil, withTestHeadIDs(PullRequestHead{
		Repo: "acme/widgets", Number: 81, HeadSHA: fmt.Sprintf("%040d", 81), HeadRef: "topic", BaseRef: "main",
		State: "merged", AttributionSource: string(sourceNone), AttributionComplete: true, Title: "the work",
		URL: "https://github.com/acme/widgets/pull/81", EventAt: &eventAt, CheckedAt: &read, FromEvent: true,
		MergeCommitSHA: fmt.Sprintf("%040d", 8181),
	})); err != nil {
		t.Fatalf("the closed event's write: %v", err)
	}
	if got := unreadHeadNumbers(t, ctx, pool); len(got) != 0 {
		t.Fatalf("after the closed event the unread rows are %v, want none", got)
	}
	if stale, err := ListStalePullRequestHeads(ctx, pool, PullRequestHeadBatch); err != nil || len(stale) != 0 {
		t.Fatalf("the reconcile's batch after the closed event is %+v (%v), want none", stale, err)
	}
}

func markedPull(number int, updated string, merged bool) map[string]any {
	pull := linkTestPull(number, "the work")
	pull["head"].(map[string]any)["ref"], pull["head"].(map[string]any)["sha"] = "topic", fmt.Sprintf("%040d", number)
	pull["updated_at"] = updated
	if merged {
		pull["state"], pull["merged"], pull["merged_at"] = "closed", true, updated
	}
	return pull
}

// A push can report a merge whose event never comes, and no event reports a link. The mark that each
// leaves on an open row is then the only cause of the read that learns of it, so a read of GitHub that
// began before the mark must not end it, whatever GitHub answered.
func TestAReadThatBeganBeforeAMarkLeavesTheRowUnread(t *testing.T) {
	t.Parallel()
	const number, unread = 81, `update pull_request_heads set checked_at = null where number = 81`
	head := fmt.Sprintf("%040d", number)
	pass := func(ctx context.Context, r *Reconcile) error { return r.reconcilePullRequestHeads(ctx, time.Now()) }
	resultsRead := func(ctx context.Context, r *Reconcile) error {
		_, _, err := r.attributor.ReadThroughCommitPulls(ctx, r.pool, r.github, r.events, deliveryRepo, head, time.Now())
		return err
	}
	push := func(t *testing.T, ctx context.Context, pool *store.Pool) {
		t.Helper()
		left, err := NewAttributor().LeaveClosedHeadsUnread(ctx, pool, deliveryRepo, "main", strings.Repeat("1", 40), "fix: the work (#81)")
		if err != nil || left != 1 {
			t.Fatalf("the push that merged #%d marked %d rows (%v), want 1", number, left, err)
		}
	}
	link := func(t *testing.T, ctx context.Context, pool *store.Pool) {
		t.Helper()
		if err := NewAttributor().LeaveLinkedHeadsUnread(ctx, pool, []string{"https://github.com/acme/widgets/pull/81"}); err != nil {
			t.Fatalf("the mark of #%d's link: %v", number, err)
		}
	}
	for _, row := range []struct {
		name       string
		attributor *Attributor
		before     string
		read       func(context.Context, *Reconcile) error
		mark       func(*testing.T, context.Context, *store.Pool)
		refused    bool
		windowOwed int
	}{
		{"a push marks a read row", NewAttributor(), `update pull_request_heads set attribution_rule = 0 where number = 81`, pass, push, false, 0},
		{"a push marks an unread row", NewAttributor(), unread, pass, push, false, 0},
		{"a push marks a row a results read reads", NewAttributor(), unread, resultsRead, push, false, 0},
		{"a push marks a row stored during a results read", NewAttributor(), `delete from pull_request_heads where number = 81`, resultsRead,
			func(t *testing.T, ctx context.Context, pool *store.Pool) {
				t.Helper()
				pushHeads(t, ctx, pool)
				push(t, ctx, pool)
			}, false, 0},
		{"a push marks a row whose read GitHub refuses", NewAttributor(), unread, pass, push, true, 0},
		{"a push marks a row of the merge window whose read GitHub refuses", windowAttributor(), unread, pass, push, true, 0},
		{"a link marks a row whose read GitHub refuses", NewAttributor(), unread, pass, link, true, 0},
		{"a link marks a row of the merge window", windowAttributor(), unread, pass, link, false, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			pushHeads(t, ctx, pool)
			if _, err := pool.Exec(ctx, row.before); err != nil {
				t.Fatalf("set how #%d stands before the read: %v", number, err)
			}
			entered, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			var merged atomic.Bool
			answer := func(w http.ResponseWriter, wrap func(map[string]any) any) {
				pull := markedPull(number, "2026-11-30T00:05:00Z", false)
				if merged.Load() {
					pull = markedPull(number, "2026-11-30T00:10:00Z", true)
				}
				once.Do(func() {
					close(entered)
					<-release
				})
				if row.refused {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				mustEncode(t, w, wrap(pull))
			}
			fake := newFakeGitHub(t)
			answerGitHub(t, fake, map[string]http.HandlerFunc{
				"GET /repos/acme/widgets/pulls/81": func(w http.ResponseWriter, _ *http.Request) {
					answer(w, func(pull map[string]any) any { return pull })
				},
				"GET /repos/acme/widgets/commits/" + head + "/pulls": func(w http.ResponseWriter, _ *http.Request) {
					answer(w, func(pull map[string]any) any { return []any{pull} })
				},
				"GET /repos/acme/widgets/pulls/81/commits": func(w http.ResponseWriter, _ *http.Request) {
					mustEncode(t, w, []any{headReadCommit(head, "fix: the work")})
				},
			})
			reconcile := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), row.attributor)
			done := make(chan error, 1)
			go func() { done <- row.read(ctx, reconcile) }()
			letGo := sync.OnceFunc(func() { close(release) })
			t.Cleanup(letGo)
			testwait.Receive(t, "the read of #81 at GitHub", entered)
			merged.Store(true)
			row.mark(t, ctx, pool)
			newest, err := unreadMarksMade(ctx, pool)
			if err != nil {
				t.Fatal(err)
			}
			letGo()
			if err := testwait.Receive(t, "the read that began before the mark", done); err != nil {
				t.Fatalf("the read that began before the mark: %v", err)
			}
			if after, err := unreadMarksMade(ctx, pool); err != nil || after != newest {
				t.Fatalf("the read that began before mark %d left mark %d the newest (%v): a read that began between the two would leave the row unread for nothing", newest, after, err)
			}
			if got := unreadHeadNumbers(t, ctx, pool); !slices.Equal(got, []int{number}) {
				t.Fatalf("after the read that began before the mark the unread rows are %v, want [%d]: no pass would read it again", got, number)
			}
			var owed int
			if err := pool.QueryRow(ctx, `select count(*) from pull_request_link_reads where repo = $1 and number = $2 and due_at <= now()`,
				deliveryRepo, number).Scan(&owed); err != nil {
				t.Fatalf("read what the merge window is owed: %v", err)
			}
			if owed != row.windowOwed {
				t.Fatalf("the merge window is owed %d reads of #%d after the read that began before the mark, want %d: it judges no unread row", owed, number, row.windowOwed)
			}

			if err := pass(ctx, reconcile); err != nil {
				t.Fatalf("the pass after the mark: %v", err)
			}
			want := "merged"
			if row.refused {
				want = "open"
			}
			if got := readHead(t, ctx, pool, deliveryRepo, number); got.State != want || got.CheckedAt == nil {
				t.Fatalf("after the pass that began after the mark #%d is %s, read at %v; want %s and read", number, got.State, got.CheckedAt, want)
			}
		})
	}
}

// An edit from before a merge can be handled after the push that merged. It says open, so where the
// merge's own event never comes, only the read that the push's mark causes learns of the merge. A mark
// that a read has answered holds no later event back.
func TestAnEventThatSaysOpenLeavesAMarkedRowUnread(t *testing.T) {
	t.Parallel()
	const number = 81
	head := fmt.Sprintf("%040d", number)
	for _, state := range []string{"merged", "open"} {
		t.Run("GitHub says "+state, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			fake := newFakeGitHub(t)
			answerGitHub(t, fake, map[string]http.HandlerFunc{
				"GET /repos/acme/widgets/pulls/81": func(w http.ResponseWriter, _ *http.Request) {
					mustEncode(t, w, markedPull(number, "2026-11-30T00:10:00Z", state == "merged"))
				},
				"GET /repos/acme/widgets/pulls/81/commits": func(w http.ResponseWriter, _ *http.Request) {
					mustEncode(t, w, []any{headReadCommit(head, "fix: the work")})
				},
			})
			client, attributor := fake.newTestClient(), windowAttributor()
			intake := newIntake(tuningFor(t), nil, pool, deliveryTestLeases(t, pool), client, events.NewBroker(), nil, attributor)
			event := func(action, updated string) {
				t.Helper()
				if _, err := intake.handlePullRequestEnvelope(ctx, nil, envelopePayload(t, map[string]any{
					"action": action, "repository": map[string]any{"full_name": deliveryRepo}, "pull_request": markedPull(number, updated, false),
				})); err != nil {
					t.Fatalf("the %s event of %s: %v", action, updated, err)
				}
			}

			event("opened", "2026-11-30T00:00:00Z")
			if _, failures := intake.eventApply().push(ctx, nil, map[string]string{
				"repo": deliveryRepo, "ref": "refs/heads/main", "after": strings.Repeat("2", 40), "head_subject": "fix: the work (#81)",
			}); failures != nil {
				t.Fatalf("the push envelope: %v", failures)
			}
			if got := unreadHeadNumbers(t, ctx, pool); !slices.Equal(got, []int{number}) || linkReadOwed(t, ctx, pool, deliveryRepo, number) {
				t.Fatalf("after the push the unread rows are %v, and the merge window may be owed a read; want [%d] and none", got, number)
			}
			event("edited", "2026-11-30T00:05:00Z")
			if got := unreadHeadNumbers(t, ctx, pool); !slices.Equal(got, []int{number}) {
				t.Fatalf("after an edit from before the merge the unread rows are %v, want [%d]: no pass would read it again", got, number)
			}
			if !linkReadOwed(t, ctx, pool, deliveryRepo, number) {
				t.Fatalf("the merge window is owed no read of #%d after the edit: it judges no unread row", number)
			}

			if err := NewReconcile(pool, client, events.NewBroker(), attributor).reconcilePullRequestHeads(ctx, time.Now()); err != nil {
				t.Fatalf("the pass after the edit: %v", err)
			}
			event("edited", "2026-11-30T00:15:00Z")
			if got := readHead(t, ctx, pool, deliveryRepo, number); got.State != state || got.CheckedAt == nil {
				t.Fatalf("after the pass and a later edit #%d is %s, read at %v; want %s and read", number, got.State, got.CheckedAt, state)
			}
		})
	}
}

func TestAMarkOfAParentRowStoredUnderTheForkGoesToTheRowThatStays(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const number = 542
	head := fmt.Sprintf("%040x", number)
	stored, newer := formerHeadsAt(10), formerHeadsAt(20)
	storeForkKeyedRow(t, ctx, pool, number, parentURL(number), "open", "", stored)
	read := foldHead(parentRepo, number, head)
	read.EventAt, read.CheckedAt = &stored, &stored
	if err := UpsertPullRequestHead(ctx, pool, nil, read); err != nil {
		t.Fatalf("store the surviving %s#%d: %v", parentRepo, number, err)
	}
	now := time.Now()
	read.EventAt, read.CheckedAt, read.ReadVia = &newer, &now, forkRepo
	marks, err := unreadMarksMade(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	read.unreadMarks = marks
	if left, err := NewAttributor().LeaveClosedHeadsUnread(ctx, pool, forkRepo, "legion/work", strings.Repeat("0", 40), ""); err != nil || left != 1 {
		t.Fatalf("the deletion of %s#%d's branch marked %d rows (%v), want 1", forkRepo, number, left, err)
	}

	fake := newFakeGitHub(t)
	fake.answerInstallation(parentRepo, http.StatusNotFound)
	serveForkOf(t, fake, forkRepo, parentRepo)
	entered, release := make(chan struct{}), make(chan struct{})
	var reads atomic.Int32
	fake.handle(fmt.Sprintf("GET /repos/%s/pulls/%d", parentRepo, number), func(w http.ResponseWriter, _ *http.Request) {
		if reads.Add(1) == 2 {
			close(entered)
			<-release
		}
		pull := parentPullJSON(number, "the work", "legion/work", head, "open")
		pull["updated_at"] = newer.Format(time.RFC3339)
		mustEncode(t, w, pull)
	})
	fake.handle(fmt.Sprintf("GET /repos/%s/pulls/%d/commits", parentRepo, number), func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{})
	})
	reconcile := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor())
	letGo := sync.OnceFunc(func() { close(release) })
	t.Cleanup(letGo)
	done := make(chan error, 1)
	go func() { done <- reconcile.ReadParentPullRequests(ctx, now) }()
	testwait.Receive(t, "the parent read after the move", entered)

	if repos := headRepos(t, ctx, pool, number); !slices.Equal(repos, []string{parentRepo}) {
		t.Fatalf("#%d is stored under %v after the move, want %s alone", number, repos, parentRepo)
	}
	if got, held := readParentRow(t, ctx, pool, parentRepo, number); !held || got.readViaText() != forkRepo || got.checkedAt != nil {
		t.Fatalf("%s#%d after the move = %+v (held %v), want it unread through %s", parentRepo, number, got, held, forkRepo)
	}
	if err := UpsertPullRequestHead(ctx, pool, nil, read); err != nil {
		t.Fatalf("write the read of %s#%d that began before the mark: %v", parentRepo, number, err)
	}
	if got := readHead(t, ctx, pool, parentRepo, number); got.CheckedAt != nil {
		t.Fatalf("%s#%d stands read at %s after the read that began before the transferred mark, want it unread", parentRepo, number, got.CheckedAt)
	}

	letGo()
	if err := testwait.Receive(t, "the parent read that began after the mark", done); err != nil {
		t.Fatalf("the parent read that began after the mark: %v", err)
	}
	if got := readHead(t, ctx, pool, parentRepo, number); got.CheckedAt == nil {
		t.Fatalf("%s#%d is unread after the parent read that began after the mark, want it read", parentRepo, number)
	}
}
