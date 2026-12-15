package delivery

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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
// unread, the walk writes nothing of it, and the edit's issue stands, with no move appended. Once
// the App is installed again, the backfill reads the edited text and the walk agrees with the head
// row, still with no move.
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
		if !m.unread(number) {
			t.Fatalf("after pass %d the backfill no longer lists #%d, whose stored inputs are older than the edit", pass, number)
		}
	}

	m.fake.answerInstallation("acme/gadgets", 0)
	m.pass()
	m.credited(number, "a pass after the App was installed again", m.issues.own)
	if got := m.moves(); !sameCounts(got, want) {
		t.Fatalf("after the App was installed again the issues carry %v attribution events, want %v", got, want)
	}
	if m.unread(number) {
		t.Fatalf("after the App was installed again the backfill still lists #%d", number)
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
