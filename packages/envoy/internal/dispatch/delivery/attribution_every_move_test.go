package delivery

import (
	"cmp"
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A pull request's issue is its head row's (pull_request_heads.issue_key), and its delivery row
// (delivery_pull_requests.issue_key) follows it: every move of that issue appends
// issue.pull_request_attribution_changed on the issue it left and on the issue it reached, in the
// transaction that moves it, whichever writer moves it. The writers are the head write
// (UpsertPullRequestHead), which reads GitHub, and the reconcile's database-only pass
// (AttributePullRequests), which reads the stored inputs again whenever Dispatch changes what they
// name: a link added or removed, a reparent, a project's default repository. The pull requests
// here are merged pull requests of acme/gadgets (seedFirstSourceIssues names the issues).

// everyMove is one test's merged pull requests: their database, the broker every writer appends
// through, and GitHub as the fake answers it.
type everyMove struct {
	t      *testing.T
	ctx    context.Context
	pool   *store.Pool
	broker *events.Broker
	fake   *fakeGitHub
	issues firstSourceIssues
}

func newEveryMove(t *testing.T) *everyMove {
	t.Helper()
	pool, ctx := deliveryTestPool(t)
	return &everyMove{
		t: t, ctx: ctx, pool: pool, broker: events.NewBroker(), fake: newFakeGitHub(t),
		issues: seedFirstSourceIssues(t, ctx, pool),
	}
}

// merge stores pull as merged pull request number the way the merge stores it: the head row read
// from GitHub through the broker, which appends the event that first credits it, and the delivery
// row completed from the same answer, credited to the issue the head row holds. GitHub answers
// from pull as it stands at each read.
func (m *everyMove) merge(number int, pull *firstSourcePull) {
	m.t.Helper()
	pull.merged = true
	serveFirstSourcePull(m.t, m.fake, number, pull)
	m.refresh(number)
	head := readHead(m.t, m.ctx, m.pool, "acme/gadgets", number).IssueKey
	storeFirstSourceDelivery(m.t, m.ctx, m.pool, number, *pull, head)
}

// refresh reads pull request number from GitHub and writes its head row, as the reconcile's
// refresh does.
func (m *everyMove) refresh(number int) {
	m.t.Helper()
	if err := NewAttributor().RefreshPullRequestHead(m.ctx, m.pool, m.fake.newTestClient(), m.broker, nil, "acme/gadgets", number, time.Now()); err != nil {
		m.t.Fatalf("read #%d from GitHub: %v", number, err)
	}
}

// heads runs the reconcile's head pass: each row a write left unread, and each a rule older than
// this build's judged, read from GitHub (reconcilePullRequestHeads).
func (m *everyMove) heads() {
	m.t.Helper()
	if err := NewReconcile(m.pool, m.fake.newTestClient(), m.broker, NewAttributor()).reconcilePullRequestHeads(m.ctx, time.Now()); err != nil {
		m.t.Fatalf("the head pass: %v", err)
	}
}

// backfill runs the reconcile's backfill of unread attribution inputs (reconcileAttributionInputs).
func (m *everyMove) backfill() {
	m.t.Helper()
	if err := NewReconcile(m.pool, m.fake.newTestClient(), m.broker, NewAttributor()).reconcileAttributionInputs(m.ctx); err != nil {
		m.t.Fatalf("read the unread attribution inputs: %v", err)
	}
}

// stored runs the reconcile's database-only pass over the stored rows (AttributePullRequests).
func (m *everyMove) stored() {
	m.t.Helper()
	if _, err := NewAttributor().AttributePullRequests(m.ctx, m.pool, m.broker, AttributionResolveBatch); err != nil {
		m.t.Fatalf("the stored pass: %v", err)
	}
}

// pass runs one reconcile pass's three attribution steps in the order runOnce runs them: the head
// pass, the backfill of unread inputs, then the database-only pass.
func (m *everyMove) pass() {
	m.t.Helper()
	m.heads()
	m.backfill()
	m.stored()
}

// link adds a GitHub link to issue, as an issue write does, and leaves unread the head row of the
// pull request whose own URL it is, as the issue write does after its commit.
func (m *everyMove) link(issue, url string) {
	m.t.Helper()
	if _, err := m.pool.Exec(m.ctx, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'github')`, issue, url); err != nil {
		m.t.Fatalf("link %s to %s: %v", url, issue, err)
	}
	if err := NewAttributor().LeaveLinkedHeadsUnread(m.ctx, m.pool, []string{url}); err != nil {
		m.t.Fatalf("leave the head of %s unread: %v", url, err)
	}
}

// unlink removes that link, as an issue write does.
func (m *everyMove) unlink(issue, url string) {
	m.t.Helper()
	if _, err := m.pool.Exec(m.ctx, `delete from issue_external_links where issue_key = $1 and url = $2`, issue, url); err != nil {
		m.t.Fatalf("unlink %s from %s: %v", url, issue, err)
	}
	if err := NewAttributor().LeaveLinkedHeadsUnread(m.ctx, m.pool, []string{url}); err != nil {
		m.t.Fatalf("leave the head of %s unread: %v", url, err)
	}
}

// credited is the issue pull request number's head row and its delivery row credit ("" for
// nobody), after the step named step; they must agree.
func (m *everyMove) credited(number int, step, want string) {
	m.t.Helper()
	head := creditedTo(readHead(m.t, m.ctx, m.pool, "acme/gadgets", number).IssueKey)
	delivery := storedIssueKey(m.t, m.ctx, m.pool, "acme/gadgets", number)
	if delivery == "none" {
		delivery = ""
	}
	if head != want || delivery != want {
		m.t.Fatalf("after %s #%d's head row is credited to %q and its delivery row to %q, want both %q", step, number, head, delivery, want)
	}
}

// moves is how many attribution events each of the three issues carries.
func (m *everyMove) moves() map[string]int {
	m.t.Helper()
	counts := map[string]int{}
	for _, issue := range []string{m.issues.own, m.issues.bystander, m.issues.other} {
		counts[issue] = len(attributionEvents(m.t, m.ctx, m.pool, issue))
	}
	return counts
}

// moved fails the test unless the newest event on each of from and to (where not "") is the move
// of pull request number from from to to, decided by source, and each issue carries want events.
func (m *everyMove) moved(step string, number int, from, to string, source attributionSource, want map[string]int) {
	m.t.Helper()
	if got := m.moves(); !sameCounts(got, want) {
		m.t.Fatalf("after %s the issues carry %v attribution events, want %v", step, got, want)
	}
	for _, issue := range []string{from, to} {
		if issue == "" {
			continue
		}
		found := attributionEvents(m.t, m.ctx, m.pool, issue)
		event := found[len(found)-1]
		if event.Payload.Number != number || creditedTo(event.Payload.From) != from || creditedTo(event.Payload.To) != to ||
			event.Payload.Source != string(source) || event.Payload.Reason == "" || event.Actor != AttributionEventActor {
			m.t.Errorf("after %s %s's newest move = %+v by %+v, want #%d from %q to %q by %s with a reason, by %+v",
				step, issue, event.Payload, event.Actor, number, from, to, source, AttributionEventActor)
		}
	}
}

func sameCounts(got, want map[string]int) bool {
	for issue, count := range want {
		if got[issue] != count {
			return false
		}
	}
	for issue, count := range got {
		if want[issue] != count {
			return false
		}
	}
	return true
}

func TestCommitChainTrailerKeepsPullRequestAttribution(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"title and branch name the issue", "only the title names the issue", "commit trailer fallback"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := newEveryMove(t)
			seedProjectRepository(t, m.ctx, m.pool, "INFRA", "Infrastructure", gadgetsRepo)
			if _, err := m.pool.Exec(m.ctx, `
				insert into issues (key, project_key, number, title, status, created_by, rank) values
					('INFRA-6469', 'INFRA', 6469, 'The pull request issue', 'todo', '{"kind":"system","id":"test"}', 'a'),
					('INFRA-3663', 'INFRA', 3663, 'The commit trailer issue', 'todo', '{"kind":"system","id":"test"}', 'b')
			`); err != nil {
				t.Fatalf("seed the pull request and commit trailer issues: %v", err)
			}
			m.issues.own, m.issues.bystander = "INFRA-6469", "INFRA-3663"
			const number = 399
			pull := firstSourcePull{title: "test: update the merge group", branch: "merge-group/topic"}
			fallback := name == "commit trailer fallback"
			if !fallback {
				pull.title += " (" + m.issues.own + ")"
				pull.body = "Follows " + m.issues.bystander + " and " + m.issues.other
			}
			if name == "title and branch name the issue" {
				pull.branch = m.issues.own + "/topic"
			}
			m.merge(number, &pull)
			before := m.moves()
			pull.commits = make([]string, 250)
			for i := range pull.commits {
				pull.commits[i] = "Update the merge group"
			}
			pull.commits[44] += "\n\nDispatch: " + m.issues.bystander
			m.refresh(number)
			if fallback {
				m.credited(number, "reading only the commit trailer", m.issues.bystander)
				m.moved("reading only the commit trailer", number, "", m.issues.bystander, sourceCommitMessage,
					map[string]int{m.issues.bystander: 1})
				if got := attributionEvents(t, m.ctx, m.pool, m.issues.bystander)[0].Payload.Reason; got != `the trailer "Dispatch: INFRA-3663" of commit 45 of 250` {
					t.Errorf("the fallback event gives reason %q, want the trailer of commit 45 of 250", got)
				}
				return
			}
			if got := m.moves(); !sameCounts(got, before) {
				t.Errorf("refresh appended attribution changes: before %v, after %v", before, got)
			}
			m.credited(number, "refreshing with a commit-chain trailer", m.issues.own)
			storeFirstSourceDelivery(t, m.ctx, m.pool, number, pull, &m.issues.own)
			m.stored()
			m.credited(number, "judging the stored commit-chain trailer", m.issues.own)
			if got := m.moves(); !sameCounts(got, before) {
				t.Fatalf("refresh and stored pass appended attribution changes: before %v, after %v", before, got)
			}
		})
	}
}

func TestTheIssueInBothTitleAndBranchDoesNotMove(t *testing.T) {
	t.Parallel()
	m := newEveryMove(t)
	seedProjectRepository(t, m.ctx, m.pool, "INFRA", "Infrastructure", gadgetsRepo)
	if _, err := m.pool.Exec(m.ctx, `
		insert into issues (key, project_key, number, title, status, created_by, rank) values
			('INFRA-4521', 'INFRA', 4521, 'The pull request issue', 'todo', '{"kind":"system","id":"test"}', 'a'),
			('INFRA-4586', 'INFRA', 4586, 'Related work', 'todo', '{"kind":"system","id":"test"}', 'b'),
			('INFRA-5373', 'INFRA', 5373, 'Other work', 'todo', '{"kind":"system","id":"test"}', 'c')
	`); err != nil {
		t.Fatalf("seed incident issues: %v", err)
	}
	m.issues = firstSourceIssues{own: "INFRA-4521", bystander: "INFRA-4586", other: "INFRA-5373"}
	const number = 8295
	pull := firstSourcePull{
		title: "test: exercise generated programs (INFRA-4521)", branch: "INFRA-4521/programgen-test-files",
		body:    "See INFRA-4586 and INFRA-5373.",
		commits: []string{"Follow INFRA-5373"},
	}
	m.merge(number, &pull)
	m.credited(number, "reading the merge", m.issues.own)
	m.refresh(number)
	m.stored()
	m.credited(number, "refreshing and rejudging the merge", m.issues.own)
	want := map[string]int{m.issues.own: 1}
	if got := m.moves(); !sameCounts(got, want) {
		t.Errorf("attribution events = %v, want only the initial credit to %s", got, m.issues.own)
	}
}

func TestRejudgedTitleAttributionDoesNotMoveBackBeforeBackfill(t *testing.T) {
	t.Parallel()
	m := newEveryMove(t)
	const number = 398
	pull := firstSourcePull{
		title: "Fix the rollout", branch: "merge-group/topic",
		commits: []string{"Merge work\n\nDispatch: " + m.issues.bystander},
	}
	m.merge(number, &pull)
	pull.title += " (" + m.issues.own + ")"
	storeFirstSourceDelivery(t, m.ctx, m.pool, number, pull, &m.issues.bystander)
	if err := ForgetAttributionInputs(m.ctx, m.pool, gadgetsRepo, number); err != nil {
		t.Fatalf("forget inputs as both releases do on edit: %v", err)
	}
	if _, err := m.pool.Exec(m.ctx, `
		update delivery_pull_requests set attribution_inputs_stale = false
		where repo = 'acme/gadgets' and number = $1
	`, number); err != nil {
		t.Fatalf("finish an old release's backfill without writing title-only keys: %v", err)
	}
	if _, err := m.pool.Exec(m.ctx, `
		update pull_request_heads set attribution_rule = 16
		where repo = 'acme/gadgets' and number = $1
	`, number); err != nil {
		t.Fatalf("stamp the previous attribution rule: %v", err)
	}
	m.heads()
	m.credited(number, "refreshing the head under the new rule", m.issues.own)
	m.moved("refreshing the head under the new rule", number, m.issues.bystander, m.issues.own, sourceTitleBody,
		map[string]int{m.issues.bystander: 2, m.issues.own: 1})
	for _, key := range []string{m.issues.own, m.issues.bystander} {
		events := attributionEvents(t, m.ctx, m.pool, key)
		if got := events[len(events)-1].Payload.Reason; got != m.issues.own+" mentioned in the title" {
			t.Errorf("event on %s gives reason %q, want the title and its key", key, got)
		}
	}
	// At rollout, the missing singleton input can be the only fact that leaves the row unread.
	if _, err := m.pool.Exec(m.ctx, `
		update delivery_pull_requests set attribution_inputs_stale = false
		where repo = 'acme/gadgets' and number = $1
	`, number); err != nil {
		t.Fatalf("leave only the new attribution input unread: %v", err)
	}
	before := m.moves()
	m.stored()
	m.credited(number, "judging before the backfill", m.issues.own)
	unread, err := ListUnreadAttributionPullRequests(m.ctx, m.pool, 1)
	if err != nil || len(unread) != 1 || unread[0].Number != number || unread[0].Attribution == nil {
		t.Fatalf("find #%d for backfill: %v, %v", number, unread, err)
	}
	pr := unread[0]
	if err := StoreGoneAttributionInputs(m.ctx, m.pool, pr.Repo, number, pr.UpdatedAt, *pr.Attribution, pr.Sessions); err != nil {
		t.Fatalf("record GitHub's gone answer: %v", err)
	}
	var backedOff bool
	if err := m.pool.QueryRow(m.ctx, `
		select attribution_title_only_keys is null and coalesce(attribution_retry_after > now(), false)
		from delivery_pull_requests where repo = $1 and number = $2
	`, pr.Repo, number).Scan(&backedOff); err != nil || !backedOff {
		t.Fatalf("gone answer left the title unread with a delayed retry = %t (%v), want true", backedOff, err)
	}
	if _, err := m.pool.Exec(m.ctx, `
		update delivery_pull_requests set attribution_retry_after = now()
		where repo = $1 and number = $2
	`, pr.Repo, number); err != nil {
		t.Fatalf("move past the retry wait: %v", err)
	}
	m.backfill()
	m.stored()
	m.credited(number, "judging after the backfill", m.issues.own)
	var keys []string
	if err := m.pool.QueryRow(m.ctx, `
		select attribution_title_only_keys from delivery_pull_requests
		where repo = 'acme/gadgets' and number = $1
	`, number).Scan(&keys); err != nil || len(keys) != 1 || keys[0] != m.issues.own {
		t.Errorf("the backfill stored title keys %v (%v), want [%s]", keys, err, m.issues.own)
	}
	if got := m.moves(); !sameCounts(got, before) {
		t.Errorf("backfilling appended attribution changes: before %v, after %v", before, got)
	}
}

// TestALinkToACitedIssueMovesTheMergedPullRequestWithOneEvent: the body cites a GitHub issue no
// issue links, so its trailer decides. A link of that GitHub issue added to an issue of the pull
// request's repository credits that issue (source 2), and removing it gives the pull request back
// to the trailer's issue. No head write is owed either change, since neither link is the pull
// request's own URL, so the stored pass is the one writer that sees them: each pass that moves
// the pull request appends one event on each issue, and a pass that moves nothing appends none.
func TestALinkToACitedIssueMovesTheMergedPullRequestWithOneEvent(t *testing.T) {
	t.Parallel()
	m := newEveryMove(t)
	const number, cited = 2101, "https://github.com/acme/gadgets/issues/77"
	m.merge(number, &firstSourcePull{
		title: "feat: the work", body: "Fixes " + cited + "\n\nDispatch: " + m.issues.bystander, branch: "topic",
		commits: []string{"Do the work"},
	})
	m.credited(number, "the merge", m.issues.bystander)
	m.moved("the merge", number, "", m.issues.bystander, sourceTitleBody, map[string]int{m.issues.bystander: 1})

	m.link(m.issues.own, cited)
	m.pass()
	m.credited(number, "a link of the cited issue added", m.issues.own)
	m.moved("a link of the cited issue added", number, m.issues.bystander, m.issues.own, sourceGitHubIssueLink,
		map[string]int{m.issues.bystander: 2, m.issues.own: 1})

	m.pass()
	m.moved("a pass that changes nothing", number, m.issues.bystander, m.issues.own, sourceGitHubIssueLink,
		map[string]int{m.issues.bystander: 2, m.issues.own: 1})

	m.unlink(m.issues.own, cited)
	m.pass()
	m.credited(number, "the link removed", m.issues.bystander)
	m.moved("the link removed", number, m.issues.own, m.issues.bystander, sourceTitleBody,
		map[string]int{m.issues.bystander: 3, m.issues.own: 2})
}

// TestALinkToThePullRequestMovesItWithOneEventWhicheverPassReadsItFirst: a link of the pull
// request's own URL leaves its head row unread, so both writers see it: the stored pass from the
// database, and the head pass from GitHub. The stored pass here runs first, as it does when the
// head pass's batch is full, and the move is still appended once, by whichever writer moves the
// head row, with the delivery row agreeing at every step.
func TestALinkToThePullRequestMovesItWithOneEventWhicheverPassReadsItFirst(t *testing.T) {
	t.Parallel()
	m := newEveryMove(t)
	const number = 2102
	m.merge(number, &firstSourcePull{
		title: "feat: the work", body: "Dispatch: " + m.issues.bystander, branch: "topic", commits: []string{"Do the work"},
	})
	m.credited(number, "the merge", m.issues.bystander)

	m.link(m.issues.own, firstSourceURL(number))
	m.stored()
	m.credited(number, "the link added and the stored pass", m.issues.own)
	want := map[string]int{m.issues.bystander: 2, m.issues.own: 1}
	m.moved("the link added and the stored pass", number, m.issues.bystander, m.issues.own, sourceExternalLink, want)
	m.heads()
	m.credited(number, "the head pass after it", m.issues.own)
	m.moved("the head pass after it", number, m.issues.bystander, m.issues.own, sourceExternalLink, want)

	m.unlink(m.issues.own, firstSourceURL(number))
	m.stored()
	m.credited(number, "the link removed and the stored pass", m.issues.bystander)
	want = map[string]int{m.issues.bystander: 3, m.issues.own: 2}
	m.moved("the link removed and the stored pass", number, m.issues.own, m.issues.bystander, sourceTitleBody, want)
	m.heads()
	m.moved("the head pass after it", number, m.issues.own, m.issues.bystander, sourceTitleBody, want)
}

// TestAReparentMovesTheMergedPullRequestWithOneEvent: the branch names an issue of the pull
// request's repository. Reparented under an issue that names another repository, that issue
// resolves there, so the branch names no issue of the pull request's repository and the walk
// credits nobody; reparented back, it credits the issue again. A reparent leaves no head row
// unread, so the stored pass is the one writer that sees it.
func TestAReparentMovesTheMergedPullRequestWithOneEvent(t *testing.T) {
	t.Parallel()
	m := newEveryMove(t)
	const number = 2103
	m.merge(number, &firstSourcePull{
		title: "feat: the work", body: "Works on it.", branch: "legion/gdgt-48", commits: []string{"Do the work"},
	})
	m.credited(number, "the merge", m.issues.own)
	m.moved("the merge", number, "", m.issues.own, sourceBranch, map[string]int{m.issues.own: 1})

	elsewhere := "GDGT-649"
	m.reparentOwn(&elsewhere)
	m.pass()
	m.credited(number, "the reparent", "")
	m.moved("the reparent", number, m.issues.own, "", sourceNone, map[string]int{m.issues.own: 2})

	m.pass()
	m.moved("a pass that changes nothing", number, m.issues.own, "", sourceNone, map[string]int{m.issues.own: 2})

	m.reparentOwn(nil)
	m.pass()
	m.credited(number, "the reparent back", m.issues.own)
	m.moved("the reparent back", number, "", m.issues.own, sourceBranch, map[string]int{m.issues.own: 3})
}

// TestARuleRejudgeAppendsItsMoveOnce: a merged head row an older rule credited is read again once
// by the head pass (ListStalePullRequestHeads), and the stored pass judges its delivery row by
// this build's rule on every walk. Whichever of the two reaches it first moves the pull request
// and appends the move; the other finds it where this rule puts it and appends nothing.
func TestARuleRejudgeAppendsItsMoveOnce(t *testing.T) {
	t.Parallel()
	m := newEveryMove(t)
	for _, tc := range []struct {
		name   string
		number int
		first  func()
		second func()
	}{
		{"the stored pass first", 2104, m.stored, m.heads},
		{"the head pass first", 2105, m.heads, m.stored},
	} {
		// Not parallel: both rows count the events of the test's shared issues.
		pull := firstSourcePull{
			title: "feat: the work", body: "Follows " + m.issues.bystander, branch: "legion/gdgt-48",
			commits: []string{"Do the work"}, merged: true,
		}
		serveFirstSourcePull(t, m.fake, tc.number, &pull)
		// The row as the older rule left it: credited to the issue the body mentions, though the
		// branch, which this rule ranks above the body, names the issue it belongs to.
		read := time.Now().Add(-time.Hour)
		head := PullRequestHead{
			Repo: "acme/gadgets", Number: tc.number, HeadSHA: firstSourceHead(tc.number), HeadRef: pull.branch, BaseRef: "main",
			State: "merged", IssueKey: &m.issues.bystander, AttributionSource: string(sourceTitleBody), AttributionComplete: true,
			AttributionReason: m.issues.bystander + " mentioned in the body", URL: firstSourceURL(tc.number),
			EventAt: &firstSourceMerged, CheckedAt: &read,
		}
		if err := UpsertPullRequestHead(m.ctx, m.pool, nil, head); err != nil {
			t.Fatalf("%s: store the head the older rule judged: %v", tc.name, err)
		}
		stampLegacyAttributionRule(t, m.ctx, m.pool, "acme/gadgets", tc.number)
		storeFirstSourceDelivery(t, m.ctx, m.pool, tc.number, pull, &m.issues.bystander)
		before := m.moves()

		tc.first()
		m.credited(tc.number, tc.name, m.issues.own)
		want := map[string]int{
			m.issues.own: before[m.issues.own] + 1, m.issues.bystander: before[m.issues.bystander] + 1, m.issues.other: 0,
		}
		m.moved(tc.name, tc.number, m.issues.bystander, m.issues.own, sourceBranch, want)
		tc.second()
		m.credited(tc.number, tc.name+" and the other after it", m.issues.own)
		m.moved(tc.name+" and the other after it", tc.number, m.issues.bystander, m.issues.own, sourceBranch, want)
	}
}

// TestTheDeliveryRowFollowsAHeadWritesMove: a head write that moves the pull request writes its
// delivery row in the same transaction, so the Delivery timeline shows the issue the move's event
// names without waiting for the stored pass.
func TestTheDeliveryRowFollowsAHeadWritesMove(t *testing.T) {
	t.Parallel()
	m := newEveryMove(t)
	const number = 2106
	pull := &firstSourcePull{
		title: "feat: the work", body: "Dispatch: " + m.issues.bystander, branch: "topic", commits: []string{"Do the work"},
	}
	m.merge(number, pull)
	m.credited(number, "the merge", m.issues.bystander)

	pull.body, pull.updated = "Dispatch: "+m.issues.own, "2026-11-28T13:30:00Z"
	m.refresh(number)
	m.credited(number, "a read of the edited body", m.issues.own)
	m.moved("a read of the edited body", number, m.issues.bystander, m.issues.own, sourceTitleBody,
		map[string]int{m.issues.bystander: 2, m.issues.own: 1})
}

// reparentOwn makes issues.own a child of parent (nil for a root) after making sure GDGT-649
// names acme/elsewhere as its repository, so a child of it resolves there and not to acme/gadgets.
func (m *everyMove) reparentOwn(parent *string) {
	m.t.Helper()
	elsewhere := seedGadgetsIssue(m.t, m.ctx, m.pool, 649)
	if _, err := m.pool.Exec(m.ctx, `update issues set repo = 'acme/elsewhere' where key = $1`, elsewhere); err != nil {
		m.t.Fatalf("give %s a repository: %v", elsewhere, err)
	}
	if _, err := m.pool.Exec(m.ctx, `update issues set parent_key = $2 where key = $1`, m.issues.own, parent); err != nil {
		m.t.Fatalf("reparent %s under %v: %v", m.issues.own, parent, err)
	}
}

// TestAMoveOfAPullRequestWithNoHeadRowIsRecordedFromItsDeliveryRow: a merged pull request with a
// delivery row and no head row, as one merged before head rows existed is, has its delivery row as
// its only record. A reparent that moves it appends the move from the delivery row's issue, a
// reparent back appends that move too, and the first head row written for it later moves it from
// the issue the delivery row holds, so a reader of the moves holds the issue the head row now
// holds and the issue it left knows it left.
func TestAMoveOfAPullRequestWithNoHeadRowIsRecordedFromItsDeliveryRow(t *testing.T) {
	t.Parallel()
	m := newEveryMove(t)
	const number = 2107
	pull := &firstSourcePull{
		title: "feat: the work", body: "Works on it.", branch: "legion/gdgt-48", commits: []string{"Do the work"}, merged: true,
	}
	storeFirstSourceDelivery(t, m.ctx, m.pool, number, *pull, &m.issues.own)
	delivery := func(step, want string) {
		t.Helper()
		if got := storedIssueKey(t, m.ctx, m.pool, "acme/gadgets", number); got != cmp.Or(want, "none") {
			t.Fatalf("after %s #%d's delivery row is credited to %q, want %q", step, number, got, cmp.Or(want, "none"))
		}
	}

	elsewhere := "GDGT-649"
	m.reparentOwn(&elsewhere)
	m.stored()
	delivery("the reparent", "")
	m.moved("the reparent", number, m.issues.own, "", sourceNone, map[string]int{m.issues.own: 1})

	m.stored()
	m.moved("a pass that changes nothing", number, m.issues.own, "", sourceNone, map[string]int{m.issues.own: 1})

	m.reparentOwn(nil)
	m.stored()
	delivery("the reparent back", m.issues.own)
	m.moved("the reparent back", number, "", m.issues.own, sourceBranch, map[string]int{m.issues.own: 2})

	// GitHub now names the body's trailer and a branch of no issue: the first head row's read
	// credits the bystander, and the move is from the issue the delivery row holds.
	pull.branch, pull.body = "topic", "Dispatch: "+m.issues.bystander
	serveFirstSourcePull(t, m.fake, number, pull)
	m.refresh(number)
	m.credited(number, "the first head row", m.issues.bystander)
	m.moved("the first head row", number, m.issues.own, m.issues.bystander, sourceTitleBody,
		map[string]int{m.issues.own: 3, m.issues.bystander: 1})
}

// TestAForkPullRequestIsMovedByNeitherAPassNorARead: a merged pull request whose head branch is in
// another repository, or in a deleted fork, which GitHub names no repository for, is credited to
// nobody by a read of GitHub (headInOwnRepository), whatever its title names. Its delivery row
// stores that head repository (an empty string for the deleted fork), so the stored pass judges it to nobody
// too, and passes and reads leave it there with no event. The control stores the pull request's
// own repository as its head repository, which a pass that knew no head repository judged by: the
// pass then credits the title's issue and the read takes it back, each with its event. The read's
// copy to the delivery row marks the stored inputs stale (followHeadIssue), so the backfill stores
// the fork's head repository and the pass after it moves nothing: the flap ends after one round.
func TestAForkPullRequestIsMovedByNeitherAPassNorARead(t *testing.T) {
	t.Parallel()
	m := newEveryMove(t)
	for _, tc := range []struct {
		name    string
		number  int
		stored  string
		deleted bool
		credits bool
	}{
		{"the fork's head repository stored", 2108, "someone/gadgets", false, false},
		{"a deleted fork's head stored", 2113, "", true, false},
		{"control: the pull request's own repository stored", 2109, "acme/gadgets", false, true},
	} {
		// Not parallel: both rows count the events of the test's shared issues.
		pull := &firstSourcePull{
			title: m.issues.own + ": the work", body: "Works on it.", branch: "topic", commits: []string{"Do the work"},
			headRepo: "someone/gadgets", forkDeleted: tc.deleted,
		}
		before := m.moves()
		m.merge(tc.number, pull)
		m.credited(tc.number, tc.name+": the merge", "")
		if _, err := m.pool.Exec(m.ctx, `update delivery_pull_requests set attribution_head_repo = $2 where repo = 'acme/gadgets' and number = $1`,
			tc.number, tc.stored); err != nil {
			t.Fatalf("%s: store the head repository: %v", tc.name, err)
		}

		m.pass()
		afterPass := m.moves()
		m.refresh(tc.number)
		afterRead := m.moves()
		m.pass()
		afterSecondPass := m.moves()

		passMoved := afterPass[m.issues.own] - before[m.issues.own]
		readMoved := afterRead[m.issues.own] - afterPass[m.issues.own]
		againMoved := afterSecondPass[m.issues.own] - afterRead[m.issues.own]
		if tc.credits {
			if passMoved != 1 || readMoved != 1 || againMoved != 0 {
				t.Errorf("%s: the pass, the read and the pass again appended %d, %d and %d moves on %s, want 1, 1 and 0",
					tc.name, passMoved, readMoved, againMoved, m.issues.own)
			}
			m.credited(tc.number, tc.name+": the passes and the read", "")
			if got := m.storedHeadRepo(tc.number); got != "someone/gadgets" {
				t.Errorf("%s: after the read and the pass again #%d stores head repository %q, want someone/gadgets", tc.name, tc.number, got)
			}
			continue
		}
		if passMoved != 0 || readMoved != 0 || againMoved != 0 {
			t.Errorf("%s: the pass, the read and the pass again appended %d, %d and %d moves on %s, want none",
				tc.name, passMoved, readMoved, againMoved, m.issues.own)
		}
		m.credited(tc.number, tc.name+": the passes and the read", "")
	}
}

// TestTheBackfillStoresTheHeadRepository: a delivery row stored without a head repository, as one
// stored before 20261215043907 is, stores the one GitHub names when the backfill reads its inputs
// again, a fork's included, so the stored pass can judge it as a read of GitHub does.
func TestTheBackfillStoresTheHeadRepository(t *testing.T) {
	t.Parallel()
	m := newEveryMove(t)
	const number = 2110
	pull := &firstSourcePull{
		title: m.issues.own + ": the work", body: "Works on it.", branch: "topic", commits: []string{"Do the work"},
		merged: true, headRepo: "someone/gadgets",
	}
	serveFirstSourcePull(t, m.fake, number, pull)
	storeFirstSourceDelivery(t, m.ctx, m.pool, number, *pull, nil)
	if _, err := m.pool.Exec(m.ctx, `update delivery_pull_requests set attribution_head_repo = null where repo = 'acme/gadgets' and number = $1`, number); err != nil {
		t.Fatalf("store #%d as a row with no head repository: %v", number, err)
	}
	if err := ForgetAttributionInputs(m.ctx, m.pool, "acme/gadgets", number); err != nil {
		t.Fatalf("mark #%d's inputs stale: %v", number, err)
	}
	m.backfill()
	var headRepo *string
	if err := m.pool.QueryRow(m.ctx, `select attribution_head_repo from delivery_pull_requests where repo = 'acme/gadgets' and number = $1`,
		number).Scan(&headRepo); err != nil {
		t.Fatalf("read #%d's head repository: %v", number, err)
	}
	if creditedTo(headRepo) != "someone/gadgets" {
		t.Fatalf("after the backfill #%d's head repository is %q, want someone/gadgets", number, creditedTo(headRepo))
	}
}
