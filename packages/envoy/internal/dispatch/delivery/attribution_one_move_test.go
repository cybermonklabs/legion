package delivery

import (
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Each move of a pull request's issue is appended once, on each issue it left and reached (one
// event where either is nobody), whichever writer makes it and however many rows of the pull
// request it writes; a change the walk cannot see as a move appends none. These are the cases
// where a second writer, a second row or a lost read could record a move twice or record one that
// did not happen.

// TestAFirstHeadWriteDuringAWalkStopsItsMoveOfTheRowWithNoHeadRow: the walk judges a delivery row
// that has no head row, and before it takes the pull request's advisory lock, a first head row is
// written from GitHub and what the stored inputs name changes back. The walk reads under that lock
// whether the pull request has a head row now, and moves nothing: no event names a move that no
// row then holds.
func TestAFirstHeadWriteDuringAWalkStopsItsMoveOfTheRowWithNoHeadRow(t *testing.T) {
	t.Parallel()
	m := newEveryMove(t)
	const number, cited = 2301, "https://github.com/acme/gadgets/issues/795"
	pull := &firstSourcePull{
		title: "feat: the work", body: "Fixes " + cited + "\n\nDispatch: " + m.issues.bystander, branch: "topic",
		commits: []string{"Do the work"}, merged: true,
	}
	serveFirstSourcePull(t, m.fake, number, pull)
	storeFirstSourceDelivery(t, m.ctx, m.pool, number, *pull, &m.issues.bystander)
	m.link(m.issues.own, cited)

	attributor := NewAttributor()
	pause := &pauseAfterQuery{sql: attributor.batchQuery, paused: make(chan struct{}), release: make(chan struct{})}
	traced := storetest.Traced(t, m.pool, pause, nil)
	walked := make(chan error, 1)
	go func() {
		_, err := attributor.AttributePullRequests(m.ctx, traced, m.broker, AttributionResolveBatch)
		walked <- err
	}()
	select {
	case <-pause.paused:
	case err := <-walked:
		t.Fatalf("the walk ended before its judgement paused: %v", err)
	}
	m.unlink(m.issues.own, cited)
	m.refresh(number)
	close(pause.release)
	if err := <-walked; err != nil {
		t.Fatalf("the paused walk: %v", err)
	}
	m.credited(number, "the paused walk", m.issues.bystander)
	none := map[string]int{}
	if got := m.moves(); !sameCounts(got, none) {
		t.Fatalf("after the paused walk the issues carry %v attribution events, want none: nothing moved", got)
	}
	m.pass()
	m.credited(number, "a pass after it", m.issues.bystander)
	if got := m.moves(); !sameCounts(got, none) {
		t.Fatalf("after a pass the issues carry %v attribution events, want none", got)
	}
}

// copyDeliveryRow stores pull request number's delivery row a second time, under spelling, as a
// rename of the repository between two writes leaves it.
func (m *everyMove) copyDeliveryRow(number int, spelling string) {
	m.t.Helper()
	if _, err := m.pool.Exec(m.ctx, `
		insert into delivery_pull_requests
		select (jsonb_populate_record(null::delivery_pull_requests, to_jsonb(d) || jsonb_build_object('repo', $2::text))).*
		from delivery_pull_requests d where d.repo = 'acme/gadgets' and d.number = $1`, number, spelling); err != nil {
		m.t.Fatalf("store #%d again under %s: %v", number, spelling, err)
	}
}

// spelledIssue is the issue pull request number's delivery row under spelling credits, "" for
// nobody.
func (m *everyMove) spelledIssue(number int, spelling string) string {
	m.t.Helper()
	got := storedIssueKey(m.t, m.ctx, m.pool, spelling, number)
	if got == "none" {
		return ""
	}
	return got
}

// TestAPullRequestStoredUnderTwoSpellingsRecordsOneMove: one pull request has a delivery
// row under acme/gadgets and one under Acme/Gadgets. A reparent moves it, and every row of it takes
// the move, while the pull request's events record the move once: from its owner row
// (ownerRowJoin, Acme/Gadgets, first in byte order) where it has no head row, and from the row of
// the head row's own spelling where it has one. A second pass records nothing more.
func TestAPullRequestStoredUnderTwoSpellingsRecordsOneMove(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		number int
		headed bool
	}{
		{"no head row", 2311, false},
		{"one head row", 2312, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := newEveryMove(t)
			pull := &firstSourcePull{
				title: "feat: the work", body: "Works on it.", branch: "legion/gdgt-48", commits: []string{"Do the work"},
				merged: true,
			}
			if tc.headed {
				m.merge(tc.number, pull)
			} else {
				storeFirstSourceDelivery(t, m.ctx, m.pool, tc.number, *pull, &m.issues.own)
			}
			m.copyDeliveryRow(tc.number, "Acme/Gadgets")
			before := m.moves()

			elsewhere := "GDGT-649"
			m.reparentOwn(&elsewhere)
			m.pass()
			m.pass()
			for _, spelling := range []string{"acme/gadgets", "Acme/Gadgets"} {
				if got := m.spelledIssue(tc.number, spelling); got != "" {
					t.Errorf("after the reparent %s#%d is credited to %q, want nobody", spelling, tc.number, got)
				}
			}
			want := map[string]int{m.issues.own: before[m.issues.own] + 1}
			for issue, count := range before {
				if issue != m.issues.own {
					want[issue] = count
				}
			}
			if got := m.moves(); !sameCounts(got, want) {
				t.Fatalf("after the reparent and two passes the issues carry %v attribution events, want %v: one move", got, want)
			}
			found := attributionEvents(t, m.ctx, m.pool, m.issues.own)
			move := found[len(found)-1].Payload
			wantRepo := "acme/gadgets"
			if !tc.headed {
				wantRepo = "Acme/Gadgets"
			}
			if move.Repo != wantRepo || creditedTo(move.From) != m.issues.own || move.To != nil {
				t.Fatalf("the move = %+v, want %s#%d from %s to nobody", move, wantRepo, tc.number, m.issues.own)
			}
		})
	}
}

// TestTwoSpellingsWhoseStoredInputsDisagreeMoveNothing: the two rows of one pull request can hold
// different inputs, since the backfill's re-read names one spelling (StoreAttributionInputs), while
// an edit's stale mark reaches every spelling (ForgetAttributionInputs). Here the row of the head row's own spelling,
// its owner row, holds the inputs of the pull request as it stands, whose branch names the issue
// it belongs to, and the other row holds what a read before an edit stored, a body trailer naming
// the bystander and no branch key. Only the owner row's inputs move the head row, so the pull
// request rests where its branch puts it: every pass changes nothing and appends nothing, where
// without one owner each pass would move it to the other row's issue and back, two events a time.
func TestTwoSpellingsWhoseStoredInputsDisagreeMoveNothing(t *testing.T) {
	t.Parallel()
	m := newEveryMove(t)
	const number = 2313
	pull := &firstSourcePull{
		title: "feat: the work", body: "Dispatch: " + m.issues.bystander, branch: "legion/gdgt-48",
		commits: []string{"Do the work"},
	}
	m.merge(number, pull)
	m.credited(number, "the merge", m.issues.own)
	m.copyDeliveryRow(number, "Acme/Gadgets")
	if _, err := m.pool.Exec(m.ctx, `
		update delivery_pull_requests set attribution_branch_keys = '{}'
		where repo = 'Acme/Gadgets' and number = $1`, number); err != nil {
		t.Fatalf("store the other spelling's older inputs: %v", err)
	}
	before := m.moves()

	for pass := 1; pass <= 4; pass++ {
		m.pass()
		m.credited(number, fmt.Sprintf("pass %d", pass), m.issues.own)
		if got := m.moves(); !sameCounts(got, before) {
			t.Fatalf("after pass %d the issues carry %v attribution events, carried %v: the two spellings move the pull request", pass, got, before)
		}
	}
	for _, spelling := range []string{"acme/gadgets", "Acme/Gadgets"} {
		if got := m.spelledIssue(number, spelling); got != m.issues.own {
			t.Errorf("after four passes %s#%d is credited to %q, want %s", spelling, number, got, m.issues.own)
		}
	}
}

// TestAPullRequestMergedBeforeItsRepositoryWasRenamedKeepsItsIssue: GitHub answers the names a
// repository has now and redirects an old name to the new one, so a pull request Dispatch stores
// under the old name reads its own head as another repository. The attribution reads the head
// against the base of the same answer (headRepositoryOf), so a read after the rename, and the walk
// that judges what it stores, leave the pull request with the issue its title names. The control
// is the same answer with a fork's head, which both hold to nobody.
func TestAPullRequestMergedBeforeItsRepositoryWasRenamedKeepsItsIssue(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		number   int
		headRepo string
		credits  bool
	}{
		{"the repository renamed between the merge and the read", 2351, "acme-corp/gadgets", true},
		{"control: a fork's head under the new name", 2352, "someone/gadgets", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := newEveryMove(t)
			// GitHub answers the pull request under its new name, for the base and, where it is not
			// a fork's, for the head.
			pull := &firstSourcePull{
				title: m.issues.own + ": the work", body: "Works on it.", branch: "topic", commits: []string{"Do the work"},
				headRepo: tc.headRepo, baseRepo: "acme-corp/gadgets",
			}
			m.merge(tc.number, pull)
			want := ""
			if tc.credits {
				want = m.issues.own
			}
			m.credited(tc.number, "a read after the rename", want)
			before := m.moves()
			m.pass()
			m.pass()
			m.credited(tc.number, "two passes after it", want)
			if got := m.moves(); !sameCounts(got, before) {
				t.Fatalf("two passes after the rename appended moves: the issues carry %v, carried %v", got, before)
			}
		})
	}
}

// TestAnIncompleteFirstHeadWriteKeepsTheSourceThatNamedTheIssue: a pull request with no head row
// is credited by the walk from a link of the GitHub issue its body cites. Its first head row is
// then written by an incomplete write, as an envelope naming no head repository makes. The row
// keeps the pull request's issue, appends no move, and stores the source the walk's move named it
// by, not "none". The control is a record row credited by a release before this one, whose issue
// no move named: its head row takes the issue with the source "none".
func TestAnIncompleteFirstHeadWriteKeepsTheSourceThatNamedTheIssue(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		number int
		moved  bool
		source attributionSource
	}{
		{"a row the walk credited", 2321, true, sourceGitHubIssueLink},
		{"control: a row a release before credited", 2322, false, sourceNone},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := newEveryMove(t)
			cited := "https://github.com/acme/gadgets/issues/796"
			pull := &firstSourcePull{
				title: "feat: the work", body: "Fixes " + cited, branch: "topic", commits: []string{"Do the work"}, merged: true,
			}
			if tc.moved {
				storeFirstSourceDelivery(t, m.ctx, m.pool, tc.number, *pull, nil)
				m.link(m.issues.own, cited)
				m.stored()
			} else {
				storeFirstSourceDelivery(t, m.ctx, m.pool, tc.number, *pull, &m.issues.own)
			}
			before := m.moves()
			merged := time.Now()
			if err := UpsertPullRequestHead(m.ctx, m.pool, m.broker, PullRequestHead{
				Repo: "acme/gadgets", Number: tc.number, HeadSHA: firstSourceHead(tc.number), HeadRef: "topic", BaseRef: "main",
				State: "merged", URL: firstSourceURL(tc.number), EventAt: &merged,
			}); err != nil {
				t.Fatalf("write the first head row, incomplete: %v", err)
			}
			head := readHead(t, m.ctx, m.pool, "acme/gadgets", tc.number)
			if creditedTo(head.IssueKey) != m.issues.own || head.AttributionSource != string(tc.source) {
				t.Fatalf("the first head row holds %q from %q, want %s from %q", creditedTo(head.IssueKey), head.AttributionSource, m.issues.own, tc.source)
			}
			if got := m.moves(); !sameCounts(got, before) {
				t.Fatalf("the first head row appended moves: the issues carry %v, carried %v", got, before)
			}
		})
	}
}

// TestAProjectsDefaultRepositoryMovesAMergedPullRequestWithItsEvents: the branch names an issue
// of a project whose default repository is the pull request's. When the project's default
// repository changes, the issue resolves elsewhere and the walk uncredits the pull request; when it
// changes back, the walk credits it again. A project's default repository leaves no head row
// unread, so the walk is the one writer that sees it.
func TestAProjectsDefaultRepositoryMovesAMergedPullRequestWithItsEvents(t *testing.T) {
	t.Parallel()
	m := newEveryMove(t)
	const number = 2331
	m.merge(number, &firstSourcePull{
		title: "feat: the work", body: "Works on it.", branch: "legion/gdgt-48", commits: []string{"Do the work"},
	})
	m.credited(number, "the merge", m.issues.own)
	defaultRepository := func(repo string) {
		t.Helper()
		if _, err := m.pool.Exec(m.ctx, `update projects set default_repo = $1 where key = 'GDGT'`, repo); err != nil {
			t.Fatalf("set GDGT's default repository to %s: %v", repo, err)
		}
	}
	defaultRepository("acme/elsewhere")
	m.pass()
	m.credited(number, "the default repository moved", "")
	m.moved("the default repository moved", number, m.issues.own, "", sourceNone, map[string]int{m.issues.own: 2})
	m.pass()
	m.moved("a pass that changes nothing", number, m.issues.own, "", sourceNone, map[string]int{m.issues.own: 2})
	defaultRepository("acme/gadgets")
	m.pass()
	m.credited(number, "the default repository back", m.issues.own)
	m.moved("the default repository back", number, "", m.issues.own, sourceBranch, map[string]int{m.issues.own: 3})
}

// TestAnIssueCreatedLaterCreditsAMergedPullRequestWithOneEvent: the branch names GDGT-99, which no
// issue is when the pull request merges, so it is credited to nobody. When GDGT-99 is created, the
// walk credits the pull request to it, with one event, on the issue it reached.
func TestAnIssueCreatedLaterCreditsAMergedPullRequestWithOneEvent(t *testing.T) {
	t.Parallel()
	m := newEveryMove(t)
	const number = 2341
	m.merge(number, &firstSourcePull{
		title: "feat: the work", body: "Works on it.", branch: "legion/gdgt-99", commits: []string{"Do the work"},
	})
	m.credited(number, "the merge", "")
	created := seedGadgetsIssue(t, m.ctx, m.pool, 99)
	m.pass()
	m.credited(number, "the issue created", created)
	if got := len(attributionEvents(t, m.ctx, m.pool, created)); got != 1 {
		t.Fatalf("after the issue was created %s carries %d attribution events, want 1", created, got)
	}
	m.pass()
	if got := len(attributionEvents(t, m.ctx, m.pool, created)); got != 1 {
		t.Fatalf("after a pass that changes nothing %s carries %d attribution events, want 1", created, got)
	}
}

// TestAnEditUnderAnotherSpellingIsNotRevertedByTheWalk: after a case-only rename, a pull request's
// delivery row holds the old spelling of its repository and its head row the new one, which GitHub
// sends. An `edited` envelope names the new spelling: it marks the stored inputs stale
// (ForgetAttributionInputs) and its head write moves the head row to the issue the edited text
// names, with its events. The delivery row is the head row's owner, being the pull request's only
// one, so its stale mark must be set though its spelling is not the envelope's; else the walk
// judges the old stored text and moves the head row back, with a second event pair. Whole passes
// after the edit leave the head row at the edited issue, with the head write's events alone.
func TestAnEditUnderAnotherSpellingIsNotRevertedByTheWalk(t *testing.T) {
	t.Parallel()
	m := newEveryMove(t)
	const number, renamed = 2361, "Acme/Gadgets"
	pull := &firstSourcePull{
		title: "feat: the work", body: "Dispatch: " + m.issues.bystander, branch: "topic", commits: []string{"Do the work"},
	}
	m.merge(number, pull)
	m.credited(number, "the merge", m.issues.bystander)
	if _, err := m.pool.Exec(m.ctx, `update pull_request_heads set repo = $2 where repo = 'acme/gadgets' and number = $1`,
		number, renamed); err != nil {
		t.Fatalf("store #%d's head row under the new spelling: %v", number, err)
	}

	// The edit, as the `edited` envelope's intake writes it: the stale mark under the envelope's
	// spelling, then a complete head write of the edited text. GitHub answers from pull as it
	// stands at each read (serveFirstSourcePull), so the backfill's re-read sees the edited text.
	pull.body, pull.updated = "Dispatch: "+m.issues.own, "2026-11-28T13:30:00Z"
	if err := ForgetAttributionInputs(m.ctx, m.pool, renamed, number); err != nil {
		t.Fatalf("mark #%d's inputs stale under %s: %v", number, renamed, err)
	}
	edited := time.Now()
	if err := UpsertPullRequestHead(m.ctx, m.pool, m.broker, PullRequestHead{
		Repo: renamed, Number: number, HeadSHA: firstSourceHead(number), HeadRef: pull.branch, BaseRef: "main",
		State: "merged", IssueKey: &m.issues.own, AttributionSource: string(sourceTitleBody), AttributionComplete: true,
		AttributionReason: `the body's trailer "Dispatch: ` + m.issues.own + `"`, URL: firstSourceURL(number),
		EventAt: &edited, CheckedAt: &edited,
	}); err != nil {
		t.Fatalf("write the edit's head row: %v", err)
	}
	head := func(step string) {
		t.Helper()
		if got := creditedTo(readHead(t, m.ctx, m.pool, renamed, number).IssueKey); got != m.issues.own {
			t.Fatalf("after %s #%d's head row is credited to %q, want %s", step, number, got, m.issues.own)
		}
		if got := m.spelledIssue(number, "acme/gadgets"); got != m.issues.own {
			t.Fatalf("after %s #%d's delivery row is credited to %q, want %s", step, number, got, m.issues.own)
		}
	}
	head("the edit")
	want := map[string]int{m.issues.bystander: 2, m.issues.own: 1}
	if got := m.moves(); !sameCounts(got, want) {
		t.Fatalf("after the edit the issues carry %v attribution events, want %v", got, want)
	}

	for pass := 1; pass <= 2; pass++ {
		m.pass()
		head(fmt.Sprintf("pass %d after the edit", pass))
		if got := m.moves(); !sameCounts(got, want) {
			t.Fatalf("after pass %d the issues carry %v attribution events, want %v: the walk moved the edit back", pass, got, want)
		}
	}

	// A second edit, back to the bystander, whose head write is incomplete: an envelope that names
	// no head repository keeps the head row's issue (upsertHeadRow). Only the forget's mark, which
	// must reach the delivery row under the old spelling, has the backfill read the edited text, and
	// the walk then makes the move, with its events.
	pull.body, pull.updated = "Dispatch: "+m.issues.bystander, "2026-11-28T14:30:00Z"
	if err := ForgetAttributionInputs(m.ctx, m.pool, renamed, number); err != nil {
		t.Fatalf("mark #%d's inputs stale under %s again: %v", number, renamed, err)
	}
	reedited := time.Now()
	if err := UpsertPullRequestHead(m.ctx, m.pool, m.broker, PullRequestHead{
		Repo: renamed, Number: number, HeadSHA: firstSourceHead(number), HeadRef: pull.branch, BaseRef: "main",
		State: "merged", URL: firstSourceURL(number), EventAt: &reedited,
	}); err != nil {
		t.Fatalf("write the second edit's head row, incomplete: %v", err)
	}
	m.pass()
	if got := creditedTo(readHead(t, m.ctx, m.pool, renamed, number).IssueKey); got != m.issues.bystander {
		t.Fatalf("after the incomplete edit and a pass #%d's head row is credited to %q, want %s: the forget missed the delivery row",
			number, got, m.issues.bystander)
	}
	want = map[string]int{m.issues.bystander: 3, m.issues.own: 2}
	if got := m.moves(); !sameCounts(got, want) {
		t.Fatalf("after the incomplete edit and a pass the issues carry %v attribution events, want %v", got, want)
	}
}

// TestANewerReadOfTheHeadRowIsNotUndoneByOlderStoredInputs: an edit whose webhook never reached
// Dispatch leaves the delivery row's stored inputs at the text from before the edit. A later full
// read of the head row (here the reconcile's refresh) moves the head row to the issue the edited
// text names and copies it to the delivery row. That copy marks the stored inputs stale, so the
// walk waits for the backfill's re-read of the edited text rather than judge the old text and move
// the head row back. Two whole passes leave the head row at the edited issue, with the read's
// events alone.
func TestANewerReadOfTheHeadRowIsNotUndoneByOlderStoredInputs(t *testing.T) {
	t.Parallel()
	m := newEveryMove(t)
	const number = 2371
	pull := &firstSourcePull{
		title: "feat: the work", body: "Dispatch: " + m.issues.bystander, branch: "topic", commits: []string{"Do the work"},
	}
	m.merge(number, pull)
	m.credited(number, "the merge", m.issues.bystander)

	// The edit, whose envelope never arrives: only GitHub's answer changes.
	pull.body, pull.updated = "Dispatch: "+m.issues.own, "2026-11-28T13:30:00Z"
	m.refresh(number)
	m.credited(number, "a full read of the edited pull request", m.issues.own)
	want := map[string]int{m.issues.bystander: 2, m.issues.own: 1}
	if got := m.moves(); !sameCounts(got, want) {
		t.Fatalf("after the read the issues carry %v attribution events, want %v", got, want)
	}
	for pass := 1; pass <= 2; pass++ {
		m.pass()
		m.credited(number, fmt.Sprintf("pass %d after the read", pass), m.issues.own)
		if got := m.moves(); !sameCounts(got, want) {
			t.Fatalf("after pass %d the issues carry %v attribution events, want %v: older stored inputs undid the read", pass, got, want)
		}
	}
}

// TestARowThatStartsFollowingAnotherHeadRowDuringAWalkMovesNothing: two delivery rows of one
// pull request, acme/gadgets and Acme/Gadgets, follow its one head row, under acme/gadgets, whose
// owner is the acme/gadgets row. The Acme/Gadgets row holds older inputs, which name the
// bystander, and a stale copy of that issue, so the walk judges it to copy the head row's issue.
// While the walk is paused after its judgement, a second head row is stored under Acme/Gadgets,
// which that row follows from then on and owns. A head write lands on the spelling a pull request
// is already stored under (storedHeadSpelling), so such a row is one stored before that rule, and
// the test inserts it directly. The walk's re-read under the lock must see the row no longer
// follows the head row it judged, and leave it: else it reads as that head row's owner and moves
// it to its own older verdict, with events, and the next pass moves it back.
func TestARowThatStartsFollowingAnotherHeadRowDuringAWalkMovesNothing(t *testing.T) {
	t.Parallel()
	m := newEveryMove(t)
	const number, other = 2372, "Acme/Gadgets"
	pull := &firstSourcePull{
		title: "feat: the work", body: "Works on it.", branch: "legion/gdgt-48", commits: []string{"Do the work"},
	}
	m.merge(number, pull)
	m.credited(number, "the merge", m.issues.own)
	m.copyDeliveryRow(number, other)
	if _, err := m.pool.Exec(m.ctx, `
		update delivery_pull_requests set attribution_branch_keys = '{}', attribution_body_trailer_keys = array[$2::text], issue_key = $2
		where repo = 'Acme/Gadgets' and number = $1`, number, m.issues.bystander); err != nil {
		t.Fatalf("store the other spelling's older inputs: %v", err)
	}
	before := m.moves()

	attributor := NewAttributor()
	pause := &pauseAfterQuery{sql: attributor.batchQuery, paused: make(chan struct{}), release: make(chan struct{})}
	traced := storetest.Traced(t, m.pool, pause, nil)
	walked := make(chan error, 1)
	go func() {
		_, err := attributor.AttributePullRequests(m.ctx, traced, m.broker, AttributionResolveBatch)
		walked <- err
	}()
	select {
	case <-pause.paused:
	case err := <-walked:
		t.Fatalf("the walk ended before its judgement paused: %v", err)
	}
	written := time.Now()
	if _, err := m.pool.Exec(m.ctx, insertHeadForAttribution, other, number, firstSourceHead(number), pull.branch, "main",
		"merged", &written, nil, AttributionRuleVersion, nil, string(sourceNone)); err != nil {
		t.Fatalf("store the second head row: %v", err)
	}
	close(pause.release)
	if err := <-walked; err != nil {
		t.Fatalf("the paused walk: %v", err)
	}
	if got := creditedTo(readHead(t, m.ctx, m.pool, "acme/gadgets", number).IssueKey); got != m.issues.own {
		t.Fatalf("after the paused walk the acme/gadgets head row is credited to %q, want %s", got, m.issues.own)
	}
	if got := m.moves(); !sameCounts(got, before) {
		t.Fatalf("after the paused walk the issues carry %v attribution events, carried %v: a row moved a head row it no longer follows", got, before)
	}
}

// TestAGoneReadAfterAnEditKeepsTheEditsIssue: an edit marks the stored inputs stale and its head
// write moves the pull request to the issue the edited text names. The backfill's re-read then
// gets a "gone" answer (the App's installation removed). The stored inputs are the text from
// before the edit, so the backfill must neither store them back nor end the mark: the row stays
// unread, the walk writes nothing of it, and the edit's issue stands, with no move appended. The
// gone answer backs the row off (attributionGoneBackOff), so it holds no slot of the backfill's
// list meanwhile. A reparent while GitHub is gone uncredits the pull request by the edited text,
// a move the walk cannot make from the older stored text; once the App is installed again and
// the back-off ends, the backfill reads the edited text and the walk makes that move, with its
// event.
func TestAGoneReadAfterAnEditKeepsTheEditsIssue(t *testing.T) {
	t.Parallel()
	m := newEveryMove(t)
	const number = 2381
	pull := &firstSourcePull{
		title: "feat: the work", body: "Dispatch: " + m.issues.bystander, branch: "topic", commits: []string{"Do the work"},
	}
	m.merge(number, pull)
	m.credited(number, "the merge", m.issues.bystander)

	// The edit, as its envelope writes it: the stale mark, then a full read of the edited text.
	pull.body, pull.updated = "Dispatch: "+m.issues.own, "2026-11-28T13:30:00Z"
	if err := ForgetAttributionInputs(m.ctx, m.pool, "acme/gadgets", number); err != nil {
		t.Fatalf("mark #%d's inputs stale: %v", number, err)
	}
	m.refresh(number)
	m.credited(number, "the edit", m.issues.own)
	want := map[string]int{m.issues.bystander: 2, m.issues.own: 1}
	if got := m.moves(); !sameCounts(got, want) {
		t.Fatalf("after the edit the issues carry %v attribution events, want %v", got, want)
	}

	m.fake.answerInstallation("acme/gadgets", http.StatusNotFound)
	for pass := 1; pass <= 2; pass++ {
		m.pass()
		m.credited(number, fmt.Sprintf("pass %d after a gone answer", pass), m.issues.own)
		if got := m.moves(); !sameCounts(got, want) {
			t.Fatalf("after pass %d the issues carry %v attribution events, want %v: the older inputs moved the edit back", pass, got, want)
		}
		if !m.stale(number) {
			t.Fatalf("after pass %d #%d's stale mark is gone, though its stored inputs are older than the edit", pass, number)
		}
		if m.unread(number) {
			t.Fatalf("after pass %d the backfill still lists #%d: a gone answer backs the row off", pass, number)
		}
	}

	// A reparent while GitHub is gone: under the edited text the pull request now credits nobody.
	elsewhere := "GDGT-649"
	m.reparentOwn(&elsewhere)
	m.pass()
	m.credited(number, "a reparent while GitHub is gone", m.issues.own)

	m.fake.answerInstallation("acme/gadgets", 0)
	if _, err := m.pool.Exec(m.ctx, `update delivery_pull_requests set attribution_retry_after = now() - interval '1 second'
		where repo = 'acme/gadgets' and number = $1`, number); err != nil {
		t.Fatalf("end #%d's back-off: %v", number, err)
	}
	m.pass()
	m.credited(number, "a pass after the App was installed again and the back-off ended", "")
	m.moved("a pass after the App was installed again and the back-off ended", number, m.issues.own, "", sourceNone,
		map[string]int{m.issues.bystander: 2, m.issues.own: 2})
	if m.stale(number) {
		t.Fatalf("after the App was installed again #%d is still marked stale", number)
	}
}

// TestAPartialRowUnderTheHeadRowsSpellingDoesNotOwnThePullRequest: a pull request's head row is
// under Acme/Gadgets, its complete delivery row under acme/gadgets, and a partial row that never
// completes (unfetchable) under Acme/Gadgets. The walk judges no partial row, so the partial row
// must not own the head row though it holds the head row's spelling: a link of the GitHub issue
// the body cites then moves the pull request, with its events, by the complete row's inputs.
func TestAPartialRowUnderTheHeadRowsSpellingDoesNotOwnThePullRequest(t *testing.T) {
	t.Parallel()
	m := newEveryMove(t)
	const number, renamed = 2373, "Acme/Gadgets"
	cited := "https://github.com/acme/gadgets/issues/797"
	m.merge(number, &firstSourcePull{
		title: "feat: the work", body: "Fixes " + cited + "\n\nDispatch: " + m.issues.bystander, branch: "topic",
		commits: []string{"Do the work"},
	})
	m.copyDeliveryRow(number, renamed)
	if _, err := m.pool.Exec(m.ctx, `
		update delivery_pull_requests set partial = true, unfetchable_at = now(), issue_key = null,
			attribution_title_keys = null, attribution_cited_issues = null, attribution_branch_keys = null,
			attribution_commit_keys = null, attribution_body_trailer_keys = null, attribution_commit_trailer_keys = null
		where repo = $2 and number = $1`, number, renamed); err != nil {
		t.Fatalf("store the partial row under %s: %v", renamed, err)
	}
	if _, err := m.pool.Exec(m.ctx, `update pull_request_heads set repo = $2 where repo = 'acme/gadgets' and number = $1`,
		number, renamed); err != nil {
		t.Fatalf("store #%d's head row under %s: %v", number, renamed, err)
	}
	before := m.moves()

	m.link(m.issues.own, cited)
	m.pass()
	m.pass()
	if got := creditedTo(readHead(t, m.ctx, m.pool, renamed, number).IssueKey); got != m.issues.own {
		t.Fatalf("after the link and two passes the head row is credited to %q, want %s", got, m.issues.own)
	}
	if got := m.spelledIssue(number, "acme/gadgets"); got != m.issues.own {
		t.Fatalf("after the link and two passes the complete row is credited to %q, want %s", got, m.issues.own)
	}
	want := map[string]int{m.issues.bystander: before[m.issues.bystander] + 1, m.issues.own: before[m.issues.own] + 1}
	for issue, count := range before {
		if _, set := want[issue]; !set {
			want[issue] = count
		}
	}
	if got := m.moves(); !sameCounts(got, want) {
		t.Fatalf("after the link and two passes the issues carry %v attribution events, want %v: one move", got, want)
	}
}

// stale reports whether pull request number's stored inputs are marked stale.
func (m *everyMove) stale(number int) bool {
	m.t.Helper()
	var stale bool
	if err := m.pool.QueryRow(m.ctx, `select attribution_inputs_stale from delivery_pull_requests where repo = 'acme/gadgets' and number = $1`,
		number).Scan(&stale); err != nil {
		m.t.Fatalf("read #%d's stale mark: %v", number, err)
	}
	return stale
}

// TestManyGoneRowsDoNotStarveAnOlderUnreadRow: a row whose inputs are stale and whose pull
// request GitHub answers gone keeps its mark and stays unread (StoreGoneAttributionInputs), and
// the backfill lists unread rows newest merge first, attributionBackfillRows a pass. More such
// rows than that, all merged after an older unread row, must not hold every slot at every pass:
// each gone answer backs its row off, so the older row is read within a few passes.
func TestManyGoneRowsDoNotStarveAnOlderUnreadRow(t *testing.T) {
	t.Parallel()
	m := newEveryMove(t)
	const older, first = 3000, 3001
	gone := attributionBackfillRows + 1
	pull := firstSourcePull{
		title: "feat: the work", body: "Dispatch: " + m.issues.own, branch: "topic", commits: []string{"Do the work"}, merged: true,
	}
	for number := first; number < first+gone; number++ {
		m.fake.handle(fmt.Sprintf("GET /repos/acme/gadgets/pulls/%d", number), func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"Not Found"}`)
		})
		storeFirstSourceDelivery(t, m.ctx, m.pool, number, pull, &m.issues.own)
	}
	olderPull := pull
	serveFirstSourcePull(t, m.fake, older, &olderPull)
	storeFirstSourceDelivery(t, m.ctx, m.pool, older, olderPull, &m.issues.own)
	for number := older; number < first+gone; number++ {
		if err := ForgetAttributionInputs(m.ctx, m.pool, "acme/gadgets", number); err != nil {
			t.Fatalf("mark #%d's inputs stale: %v", number, err)
		}
	}
	if _, err := m.pool.Exec(m.ctx, `
		update delivery_pull_requests set merged_at = case when number = $1 then now() - interval '365 days' else now() end
		where repo = 'acme/gadgets'`, older); err != nil {
		t.Fatalf("merge the gone pull requests after #%d: %v", older, err)
	}

	for pass := 1; pass <= 3; pass++ {
		m.backfill()
		if !m.stale(older) {
			return
		}
	}
	t.Fatalf("after three backfill passes #%d is still unread: %d rows GitHub answers gone, merged after it, hold the backfill's %d slots",
		older, gone, attributionBackfillRows)
}

// TestACompletionOfTextOlderThanTheHeadRowDoesNotMoveItBack: a merge's completion fetches the
// pull request from GitHub, then an edit lands and a full read moves the head row to the issue the
// edited text names, while no delivery row exists for the read's copy to mark. The completion then
// stores the text it fetched before the edit, crediting the head row's issue. Its inputs disagree
// with the head row, so the completion marks them stale, and the backfill's read of the edited text
// settles it: whole passes leave the head row at the edited issue, with no move of their own.
func TestACompletionOfTextOlderThanTheHeadRowDoesNotMoveItBack(t *testing.T) {
	t.Parallel()
	m := newEveryMove(t)
	const number = 2391
	pull := &firstSourcePull{
		title: "feat: the work", body: "Dispatch: " + m.issues.bystander, branch: "topic", commits: []string{"Do the work"}, merged: true,
	}
	serveFirstSourcePull(t, m.fake, number, pull)
	m.refresh(number)
	client := m.fake.newTestClient()
	fetched, err := FetchPullRequest(m.ctx, clock.Real(), client, "acme", "gadgets", number)
	if err != nil {
		t.Fatalf("fetch #%d as the completion does: %v", number, err)
	}

	pull.body, pull.updated = "Dispatch: "+m.issues.own, "2026-11-28T13:30:00Z"
	m.refresh(number)
	before := m.moves()
	if err := NewAttributor().completePullRequest(m.ctx, clock.Real(), silentLog, m.pool, client, "acme", "gadgets", "acme/gadgets", number,
		fetched, pull.commits); err != nil {
		t.Fatalf("complete #%d with the text fetched before the edit: %v", number, err)
	}
	m.credited(number, "the completion", m.issues.own)
	for pass := 1; pass <= 2; pass++ {
		m.pass()
		m.credited(number, fmt.Sprintf("pass %d after the completion", pass), m.issues.own)
		if got := m.moves(); !sameCounts(got, before) {
			t.Fatalf("after pass %d the issues carry %v attribution events, carried %v: the completion's older text moved the head row back",
				pass, got, before)
		}
	}
}

// TestDroppingALegacyDuplicateHeadRowRecordsTheMove: a pull request has a head row under each
// spelling of its repository, stored before a write landed on one stored spelling, and the two
// credit different issues. A write under the spelling that does not survive lands on the one that
// does (storedHeadSpelling) and drops the other (rekeyAndDropHead). The issue the dropped
// row credited loses the pull request, so the drop appends the move from that issue to the
// surviving row's, once.
//
// The second case is a write that also moves the surviving row, to a third issue: the two moves
// are one chain, the dropped row's issue to the surviving row's and then to the write's, each
// appended once. A drop that read the surviving row after the write would read the write's own
// move as its own and append that pair a second time.
func TestDroppingALegacyDuplicateHeadRowRecordsTheMove(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		number int
		// moves is whether the write moves the surviving row to a third issue.
		moves bool
	}{
		{"the write keeps the surviving row's issue", 2392, false},
		{"the write moves the surviving row too", 2393, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := newEveryMove(t)
			pull := &firstSourcePull{
				title: "feat: the work", body: "Works on it.", branch: "legion/gdgt-48", commits: []string{"Do the work"},
			}
			m.merge(tc.number, pull)
			stored := time.Now().Add(-time.Hour)
			if _, err := m.pool.Exec(m.ctx, insertHeadForAttribution, "Acme/Gadgets", tc.number, firstSourceHead(tc.number), pull.branch, "main",
				"merged", &stored, &stored, AttributionRuleVersion, m.issues.bystander, string(sourceTitleBody)); err != nil {
				t.Fatalf("store the legacy head row: %v", err)
			}
			var survivor string
			if err := m.pool.QueryRow(m.ctx, `select repo from pull_request_heads where lower(repo) = 'acme/gadgets' and number = $1 order by repo limit 1`,
				tc.number).Scan(&survivor); err != nil {
				t.Fatalf("read which spelling survives: %v", err)
			}
			dropped := "Acme/Gadgets"
			if survivor == dropped {
				dropped = "acme/gadgets"
			}
			kept := readHead(t, m.ctx, m.pool, survivor, tc.number)
			left := readHead(t, m.ctx, m.pool, dropped, tc.number).IssueKey
			if sameText(kept.IssueKey, left) {
				t.Fatalf("the two head rows credit %q alike; the test needs them to differ", creditedTo(left))
			}
			writes := kept.IssueKey
			if tc.moves {
				third := m.issues.other
				writes = &third
			}
			before := m.moves()

			written := time.Now()
			if err := UpsertPullRequestHead(m.ctx, m.pool, m.broker, PullRequestHead{
				Repo: dropped, Number: tc.number, HeadSHA: firstSourceHead(tc.number), HeadRef: pull.branch, BaseRef: "main", State: "merged",
				IssueKey: writes, AttributionSource: string(sourceBranch), AttributionComplete: true,
				AttributionReason: "the head branch " + pull.branch, URL: firstSourceURL(tc.number), EventAt: &written, CheckedAt: &written,
			}); err != nil {
				t.Fatalf("write #%d under %s: %v", tc.number, dropped, err)
			}
			if got := headRepos(t, m.ctx, m.pool, tc.number); len(got) != 1 || got[0] != survivor {
				t.Fatalf("after the write the head rows are %v, want [%s]", got, survivor)
			}
			if got := creditedTo(readHead(t, m.ctx, m.pool, survivor, tc.number).IssueKey); got != creditedTo(writes) {
				t.Fatalf("after the write the surviving row is credited to %q, want %q", got, creditedTo(writes))
			}
			// The chain: the dropped row's issue to the surviving row's, then, where the write
			// moves it, the surviving row's to the write's. Each issue counts once a move it is in.
			want := map[string]int{}
			for issue, count := range before {
				want[issue] = count
			}
			want[creditedTo(left)]++
			want[creditedTo(kept.IssueKey)]++
			if tc.moves {
				want[creditedTo(kept.IssueKey)]++
				want[creditedTo(writes)]++
			}
			if got := m.moves(); !sameCounts(got, want) {
				t.Fatalf("after the drop the issues carry %v attribution events, want %v: the drop's move and the write's, each once", got, want)
			}
			found := attributionEvents(t, m.ctx, m.pool, creditedTo(left))
			move := found[len(found)-1].Payload
			if move.Repo != survivor || move.Number != tc.number || creditedTo(move.From) != creditedTo(left) ||
				creditedTo(move.To) != creditedTo(kept.IssueKey) || move.Reason == "" {
				t.Fatalf("the drop's move = %+v, want %s#%d from %s to %s with a reason", move, survivor, tc.number, creditedTo(left), creditedTo(kept.IssueKey))
			}
		})
	}
}

// TestADropBesideAnotherOwnerLockerDoesNotDeadlock: a write that drops a legacy second head row
// appends on the dropped row's issue, the surviving row's and its own, and locks all three owners
// in one call, sorted by lock key (store.LockOwners), as every writer that locks several owners
// does. A drop that locked its own pair and the write that locked its pair later would hold the
// dropped row's issue while it waited for its own; a second writer that locks those two in one
// sorted call, as the walk of the stored rows does for a move of another pull request between
// them, can hold the write's issue and wait for the dropped row's, and Postgres breaks that cycle
// by aborting one (deadlock detected). Here the write pauses after the drop, a second transaction
// locks the two issues in one call and queues behind it, and both then commit, with the chain
// recorded once. Each case gives the two issues the other's role, so whichever way their lock keys
// sort, one case has the second transaction take the write's issue first.
func TestADropBesideAnotherOwnerLockerDoesNotDeadlock(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		number int
		// swap gives the dropped row the issue the other case writes, and the write the other's.
		swap bool
	}{
		{"one role for each issue", 2396, false},
		{"the roles swapped", 2397, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := newEveryMove(t)
			pull := &firstSourcePull{
				title: "feat: the work", body: "Works on it.", branch: "legion/gdgt-48", commits: []string{"Do the work"},
			}
			m.merge(tc.number, pull)
			stored := time.Now().Add(-time.Hour)
			if _, err := m.pool.Exec(m.ctx, insertHeadForAttribution, "Acme/Gadgets", tc.number, firstSourceHead(tc.number), pull.branch, "main",
				"merged", &stored, &stored, AttributionRuleVersion, m.issues.bystander, string(sourceTitleBody)); err != nil {
				t.Fatalf("store the legacy head row: %v", err)
			}
			var survivor string
			if err := m.pool.QueryRow(m.ctx, `select repo from pull_request_heads where lower(repo) = 'acme/gadgets' and number = $1 order by repo limit 1`,
				tc.number).Scan(&survivor); err != nil {
				t.Fatalf("read which spelling survives: %v", err)
			}
			dropped := "Acme/Gadgets"
			if survivor == dropped {
				dropped = "acme/gadgets"
			}
			kept := readHead(t, m.ctx, m.pool, survivor, tc.number).IssueKey
			var others []string
			for _, issue := range []string{m.issues.own, m.issues.bystander, m.issues.other} {
				if !sameText(kept, &issue) {
					others = append(others, issue)
				}
			}
			if len(others) != 2 {
				t.Fatalf("the surviving row is credited to %q; the test needs two other issues, found %v", creditedTo(kept), others)
			}
			left, writes := others[0], others[1]
			if tc.swap {
				left, writes = writes, left
			}
			if _, err := m.pool.Exec(m.ctx, `update pull_request_heads set issue_key = $3, attribution_whole_read_at = clock_timestamp() where repo = $1 and number = $2`,
				dropped, tc.number, left); err != nil {
				t.Fatalf("credit the legacy head row to %s: %v", left, err)
			}
			before := m.moves()

			pause := &pauseAfterQuery{sql: `select check_states_rekey_former_heads($1, $2, $3)`, paused: make(chan struct{}), release: make(chan struct{})}
			release := sync.OnceFunc(func() { close(pause.release) })
			t.Cleanup(release)
			traced := storetest.Traced(t, m.pool, pause, nil)
			written := make(chan error, 1)
			go func() {
				now := time.Now()
				written <- UpsertPullRequestHead(m.ctx, traced, m.broker, PullRequestHead{
					Repo: dropped, Number: tc.number, HeadSHA: firstSourceHead(tc.number), HeadRef: pull.branch, BaseRef: "main", State: "merged",
					IssueKey: &writes, AttributionSource: string(sourceBranch), AttributionComplete: true,
					AttributionReason: "the head branch " + pull.branch, URL: firstSourceURL(tc.number), EventAt: &now, CheckedAt: &now,
				})
			}()
			testwait.Receive(t, "the write to pause after its drop", pause.paused)

			other, err := m.pool.Begin(m.ctx)
			if err != nil {
				t.Fatalf("open the second transaction: %v", err)
			}
			defer func() { _ = other.Rollback(m.ctx) }()
			var pid uint32
			if err := other.QueryRow(m.ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
				t.Fatalf("read the second transaction's backend: %v", err)
			}
			locked := make(chan error, 1)
			go func() {
				locked <- m.broker.LockOwners(m.ctx, other, model.Event{IssueKey: &left}, model.Event{IssueKey: &writes})
			}()
			testwait.Until(t, "the second transaction to queue behind the paused write", func() (bool, bool) {
				var waiting bool
				if err := m.pool.QueryRow(m.ctx, `select cardinality(pg_blocking_pids($1)) > 0`, pid).Scan(&waiting); err != nil {
					t.Fatal(err)
				}
				return waiting, waiting
			})
			release()
			if err := testwait.Receive(t, "the write", written); err != nil {
				t.Fatalf("the write under %s, with a second transaction locking %s and %s: %v", dropped, left, writes, err)
			}
			if err := testwait.Receive(t, "the second transaction's owner locks", locked); err != nil {
				t.Fatalf("the second transaction's lock of %s and %s: %v", left, writes, err)
			}
			if err := other.Commit(m.ctx); err != nil {
				t.Fatalf("commit the second transaction: %v", err)
			}
			want := map[string]int{}
			for issue, count := range before {
				want[issue] = count
			}
			want[left]++
			want[creditedTo(kept)] += 2
			want[writes]++
			if got := m.moves(); !sameCounts(got, want) {
				t.Fatalf("after the drop the issues carry %v attribution events, want %v: the chain %s to %s to %s, each move once",
					got, want, left, creditedTo(kept), writes)
			}
		})
	}
}
