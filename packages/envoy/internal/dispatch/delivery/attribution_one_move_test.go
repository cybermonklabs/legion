package delivery

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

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

func (m *everyMove) copyDeliveryRow(number int, spelling string) {
	m.t.Helper()
	if _, err := m.pool.Exec(m.ctx, `
		insert into delivery_pull_requests
		select (jsonb_populate_record(null::delivery_pull_requests, to_jsonb(d) || jsonb_build_object('repo', $2::text))).*
		from delivery_pull_requests d where d.repo = 'acme/gadgets' and d.number = $1`, number, spelling); err != nil {
		m.t.Fatalf("store #%d again under %s: %v", number, spelling, err)
	}
}

func (m *everyMove) spelledIssue(number int, spelling string) string {
	m.t.Helper()
	got := storedIssueKey(m.t, m.ctx, m.pool, spelling, number)
	if got == "none" {
		return ""
	}
	return got
}

func TestAStoredPassThatWaitedMovesNothingOnceTheCauseIsGone(t *testing.T) {
	t.Parallel()
	m := newEveryMove(t)
	const number = 2321
	storeFirstSourceDelivery(t, m.ctx, m.pool, number, firstSourcePull{
		title: "feat: the work", body: "Works on it.", branch: "legion/gdgt-48", commits: []string{"Do the work"}, merged: true,
	}, &m.issues.own)
	before := m.moves()
	m.defaultRepository(nil)
	holder := holdIssueOwnerLock(t, m.ctx, m.pool, m.issues.own)
	passed := make(chan error, 1)
	go func() {
		_, err := NewAttributor().AttributePullRequests(m.ctx, m.pool, m.broker, AttributionResolveBatch)
		passed <- err
	}()
	testwait.Eventually(t, "the pass to wait for the issue that it moves the pull request from", func() bool {
		select {
		case err := <-passed:
			t.Fatalf("the pass ended (%v) while the test held %s", err, m.issues.own)
		default:
		}
		return advisoryWaiter(t, m.ctx, m.pool)
	})
	gadgets := "acme/gadgets"
	m.defaultRepository(&gadgets)
	if err := holder.Commit(m.ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the pass", passed); err != nil {
		t.Fatal(err)
	}
	if got := m.spelledIssue(number, gadgets); got != m.issues.own || !sameCounts(m.moves(), before) {
		t.Errorf("after the pass the pull request is credited to %q with %v events, want %s and %v: its project has its repository again",
			got, m.moves(), m.issues.own, before)
	}
}

func TestAStoredPassThatWaitedMovesNothingOnceTheCauseIsGone(t *testing.T) {
	t.Parallel()
	m := newEveryMove(t)
	const number = 2321
	storeFirstSourceDelivery(t, m.ctx, m.pool, number, firstSourcePull{
		title: "feat: the work", body: "Works on it.", branch: "legion/gdgt-48", commits: []string{"Do the work"}, merged: true,
	}, &m.issues.own)
	before := m.moves()
	m.defaultRepository(nil)
	holder := holdIssueOwnerLock(t, m.ctx, m.pool, m.issues.own)
	passed := make(chan error, 1)
	go func() {
		_, err := NewAttributor().AttributePullRequests(m.ctx, m.pool, m.broker, AttributionResolveBatch)
		passed <- err
	}()
	testwait.Eventually(t, "the pass to wait for the issue that it moves the pull request from", func() bool {
		select {
		case err := <-passed:
			t.Fatalf("the pass ended (%v) while the test held %s", err, m.issues.own)
		default:
		}
		return advisoryWaiter(t, m.ctx, m.pool)
	})
	gadgets := "acme/gadgets"
	m.defaultRepository(&gadgets)
	if err := holder.Commit(m.ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the pass", passed); err != nil {
		t.Fatal(err)
	}
	if got := m.spelledIssue(number, gadgets); got != m.issues.own || !sameCounts(m.moves(), before) {
		t.Errorf("after the pass the pull request is credited to %q with %v events, want %s and %v: its project has its repository again",
			got, m.moves(), m.issues.own, before)
	}
}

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

			if !tc.headed {
				elsewhere := "GDGT-649"
				m.reparentOwn(&elsewhere)
				m.pass()
				if got := m.spelledIssue(tc.number, "acme/gadgets"); got != m.issues.own || !sameCounts(m.moves(), before) {
					t.Fatalf("after the reparent, with no head row to hold a GitHub id, the pull request is credited to %q with %v events, want %s and %v",
						got, m.moves(), m.issues.own, before)
				}
				m.reparentOwn(nil)
			}
			m.defaultRepository(nil)
			m.pass()
			m.pass()
			for _, spelling := range []string{"acme/gadgets", "Acme/Gadgets"} {
				if got := m.spelledIssue(tc.number, spelling); got != "" {
					t.Errorf("after the project's loss of its repository %s#%d is credited to %q, want nobody", spelling, tc.number, got)
				}
			}
			want := map[string]int{m.issues.own: before[m.issues.own] + 1}
			for issue, count := range before {
				if issue != m.issues.own {
					want[issue] = count
				}
			}
			if got := m.moves(); !sameCounts(got, want) {
				t.Fatalf("after the project's loss of its repository and two passes the issues carry %v attribution events, want %v: one move", got, want)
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

func TestAnIncompleteFirstHeadWriteKeepsTheSourceThatNamedTheIssue(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		number int
		moved  bool
		source attributionSource
	}{
		{"a row the walk credited", 2321, true, sourceNone}, // ruling (a): name-only credit removed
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
			want := m.issues.own
			if tc.moved {
				want = "" // ruling (a): name-only credit removed
			}
			if creditedTo(head.IssueKey) != want || head.AttributionSource != string(tc.source) { // ruling (a): name-only credit removed
				t.Fatalf("the first head row holds %q from %q, want %q from %q", creditedTo(head.IssueKey), head.AttributionSource, want, tc.source) // ruling (a): name-only credit removed
			}
			if got := m.moves(); !sameCounts(got, before) {
				t.Fatalf("the first head row appended moves: the issues carry %v, carried %v", got, before)
			}
			if !tc.moved {
				return
			}
			// ruling (a): name-only credit removed. The walk credited the row by its link alone: neither
			// row held a GitHub id while GDGT recorded one, so the stored pass held nothing. Once the
			// head row carries the recorded ids, the same pass credits the issue by the link.
			var heldID, recordedID int64
			if err := m.pool.QueryRow(m.ctx, `select coalesce((select pull_repository_id from pull_request_heads where repo = 'acme/gadgets' and number = $1), 0),
				coalesce((select repository_id from project_repository_ids where project = 'GDGT' and repo = 'acme/gadgets'), 0)`,
				tc.number).Scan(&heldID, &recordedID); err != nil || heldID != 0 || recordedID <= 0 { // ruling (a): name-only credit removed
				t.Fatalf("#%d's head row holds GitHub repository id %d, GDGT recorded %d, %v; want no id on the row and one recorded", tc.number, heldID, recordedID, err) // ruling (a): name-only credit removed
			}
			later := merged.Add(time.Second)
			if err := UpsertPullRequestHead(m.ctx, m.pool, m.broker, PullRequestHead{
				Repo: "acme/gadgets", Number: tc.number, HeadSHA: firstSourceHead(tc.number), HeadRef: "topic", BaseRef: "main",
				State: "merged", URL: firstSourceURL(tc.number), EventAt: &later, MergedAt: &later,
				MergeCommitSHA:   fmt.Sprintf("%040x", 0xb000+tc.number),
				PullRepositoryID: recordedID, PullRequestID: testPullRequestID("acme/gadgets", tc.number),
			}); err != nil {
				t.Fatalf("write the head row with the recorded ids: %v", err)
			}
			m.stored()
			if head := readHead(t, m.ctx, m.pool, "acme/gadgets", tc.number); creditedTo(head.IssueKey) != m.issues.own ||
				head.AttributionSource != string(sourceGitHubIssueLink) { // ruling (a): name-only credit removed
				t.Fatalf("with the recorded ids the head row holds %q from %q, want %s from %q", creditedTo(head.IssueKey), head.AttributionSource, m.issues.own, sourceGitHubIssueLink) // ruling (a): name-only credit removed
			}
		})
	}
}

func TestAProjectsDefaultRepositoryMovesAMergedPullRequestWithItsEvents(t *testing.T) {
	t.Parallel()
	m := newEveryMove(t)
	const number = 2331
	m.merge(number, &firstSourcePull{
		title: "feat: the work", body: "Works on it.", branch: "legion/gdgt-48", commits: []string{"Do the work"},
	})
	m.credited(number, "the merge", m.issues.own)
	seedProjectRepositoryID(t, m.ctx, m.pool, "GDGT", "acme/elsewhere", testRepositoryID("acme/elsewhere"))
	gadgets, elsewhere := "acme/gadgets", "acme/elsewhere"
	m.defaultRepository(&elsewhere)
	m.pass()
	m.credited(number, "the default repository moved", "")
	m.moved("the default repository moved", number, m.issues.own, "", sourceNone, map[string]int{m.issues.own: 2})
	m.pass()
	m.moved("a pass that changes nothing", number, m.issues.own, "", sourceNone, map[string]int{m.issues.own: 2})
	m.defaultRepository(&gadgets)
	m.pass()
	m.credited(number, "the default repository back", m.issues.own)
	m.moved("the default repository back", number, "", m.issues.own, sourceBranch, map[string]int{m.issues.own: 3})
}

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

	pull.body, pull.updated = "Dispatch: "+m.issues.own, "2026-11-28T13:30:00Z"
	if err := ForgetAttributionInputs(m.ctx, m.pool, renamed, number); err != nil {
		t.Fatalf("mark #%d's inputs stale under %s: %v", number, renamed, err)
	}
	edited := time.Now()
	if err := UpsertPullRequestHead(m.ctx, m.pool, m.broker, withTestHeadIDs(PullRequestHead{
		Repo: renamed, Number: number, HeadSHA: firstSourceHead(number), HeadRef: pull.branch, BaseRef: "main",
		State: "merged", IssueKey: &m.issues.own, AttributionSource: string(sourceTitleBody), AttributionComplete: true,
		AttributionReason: `the body's trailer "Dispatch: ` + m.issues.own + `"`, URL: firstSourceURL(number),
		EventAt: &edited, CheckedAt: &edited, MergeCommitSHA: firstSourceMerge(number),
	})); err != nil {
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

	pull.body, pull.updated = "Dispatch: "+m.issues.bystander, "2026-11-28T14:30:00Z"
	if err := ForgetAttributionInputs(m.ctx, m.pool, renamed, number); err != nil {
		t.Fatalf("mark #%d's inputs stale under %s again: %v", number, renamed, err)
	}
	reedited := time.Now()
	if err := UpsertPullRequestHead(m.ctx, m.pool, m.broker, withTestHeadIDs(PullRequestHead{
		Repo: renamed, Number: number, HeadSHA: firstSourceHead(number), HeadRef: pull.branch, BaseRef: "main",
		State: "merged", URL: firstSourceURL(number), EventAt: &reedited, MergeCommitSHA: firstSourceMerge(number),
	})); err != nil {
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

func TestANewerReadOfTheHeadRowIsNotUndoneByOlderStoredInputs(t *testing.T) {
	t.Parallel()
	m := newEveryMove(t)
	const number = 2371
	pull := &firstSourcePull{
		title: "feat: the work", body: "Dispatch: " + m.issues.bystander, branch: "topic", commits: []string{"Do the work"},
	}
	m.merge(number, pull)
	m.credited(number, "the merge", m.issues.bystander)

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

func TestAGoneReadAfterAnEditKeepsTheEditsIssue(t *testing.T) {
	t.Parallel()
	m := newEveryMove(t)
	const number = 2381
	pull := &firstSourcePull{
		title: "feat: the work", body: "Dispatch: " + m.issues.bystander, branch: "topic", commits: []string{"Do the work"},
	}
	m.merge(number, pull)
	m.credited(number, "the merge", m.issues.bystander)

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

func (m *everyMove) stale(number int) bool {
	m.t.Helper()
	var stale bool
	if err := m.pool.QueryRow(m.ctx, `select attribution_inputs_stale from delivery_pull_requests where repo = 'acme/gadgets' and number = $1`,
		number).Scan(&stale); err != nil {
		m.t.Fatalf("read #%d's stale mark: %v", number, err)
	}
	return stale
}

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
	if _, err := NewAttributor().completePullRequest(m.ctx, clock.Real(), m.pool, client, "acme", "gadgets", "acme/gadgets", number,
		fetched, pull.commits, nil); err != nil {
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
