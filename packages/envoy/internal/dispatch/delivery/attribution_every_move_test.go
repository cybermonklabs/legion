package delivery

import (
	"cmp"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
)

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

func (m *everyMove) merge(number int, pull *firstSourcePull) {
	m.t.Helper()
	pull.merged = true
	serveFirstSourcePull(m.t, m.fake, number, pull)
	m.refresh(number)
	head := readHead(m.t, m.ctx, m.pool, "acme/gadgets", number).IssueKey
	storeFirstSourceDelivery(m.t, m.ctx, m.pool, number, *pull, head)
}

func (m *everyMove) refresh(number int) {
	m.t.Helper()
	if err := NewAttributor().RefreshPullRequestHead(m.ctx, m.pool, m.fake.newTestClient(), m.broker, nil, "acme/gadgets", number, time.Now()); err != nil {
		m.t.Fatalf("read #%d from GitHub: %v", number, err)
	}
}

func (m *everyMove) heads() {
	m.t.Helper()
	if err := NewReconcile(m.pool, m.fake.newTestClient(), m.broker, NewAttributor()).reconcilePullRequestHeads(m.ctx, time.Now()); err != nil {
		m.t.Fatalf("the head pass: %v", err)
	}
}

func (m *everyMove) backfill() {
	m.t.Helper()
	if err := NewReconcile(m.pool, m.fake.newTestClient(), m.broker, NewAttributor()).reconcileAttributionInputs(m.ctx); err != nil {
		m.t.Fatalf("read the unread attribution inputs: %v", err)
	}
}

func (m *everyMove) stored() {
	m.t.Helper()
	if _, err := NewAttributor().AttributePullRequests(m.ctx, m.pool, m.broker, AttributionResolveBatch); err != nil {
		m.t.Fatalf("the stored pass: %v", err)
	}
}

func (m *everyMove) pass() {
	m.t.Helper()
	m.heads()
	m.backfill()
	m.stored()
}

func (m *everyMove) link(issue, url string) {
	m.t.Helper()
	if _, err := m.pool.Exec(m.ctx, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'github')`, issue, url); err != nil {
		m.t.Fatalf("link %s to %s: %v", url, issue, err)
	}
	if err := NewAttributor().LeaveLinkedHeadsUnread(m.ctx, m.pool, []string{url}); err != nil {
		m.t.Fatalf("leave the head of %s unread: %v", url, err)
	}
}

func (m *everyMove) unlink(issue, url string) {
	m.t.Helper()
	if _, err := m.pool.Exec(m.ctx, `delete from issue_external_links where issue_key = $1 and url = $2`, issue, url); err != nil {
		m.t.Fatalf("unlink %s from %s: %v", url, issue, err)
	}
	if err := NewAttributor().LeaveLinkedHeadsUnread(m.ctx, m.pool, []string{url}); err != nil {
		m.t.Fatalf("leave the head of %s unread: %v", url, err)
	}
}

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

func (m *everyMove) moves() map[string]int {
	m.t.Helper()
	counts := map[string]int{}
	for _, issue := range []string{m.issues.own, m.issues.bystander, m.issues.other} {
		counts[issue] = len(attributionEvents(m.t, m.ctx, m.pool, issue))
	}
	return counts
}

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

// A body's trailer names an issue only while the id of the repository the issue resolves to holds
// it, so a reparent under an issue of another repository takes the pull request from it, and the
// reparent back gives it back, each with one event. (A branch's or a title's one key would keep it:
// the project still names the pull request's repository, rule 22.)
func TestAReparentMovesTheMergedPullRequestWithOneEvent(t *testing.T) {
	t.Parallel()
	m := newEveryMove(t)
	const number = 2103
	m.merge(number, &firstSourcePull{
		title: "feat: the work", body: "Works on it.\n\nDispatch: " + m.issues.own, branch: "topic", commits: []string{"Do the work"},
	})
	m.credited(number, "the merge", m.issues.own)
	m.moved("the merge", number, "", m.issues.own, sourceTitleBody, map[string]int{m.issues.own: 1})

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
	m.moved("the reparent back", number, "", m.issues.own, sourceTitleBody, map[string]int{m.issues.own: 3})
}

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
		read := time.Now().Add(-time.Hour)
		head := withTestHeadIDs(PullRequestHead{
			Repo: "acme/gadgets", Number: tc.number, HeadSHA: firstSourceHead(tc.number), HeadRef: pull.branch, BaseRef: "main",
			State: "merged", IssueKey: &m.issues.bystander, AttributionSource: string(sourceTitleBody), AttributionComplete: true,
			AttributionReason: m.issues.bystander + " mentioned in the body", URL: firstSourceURL(tc.number),
			EventAt: &firstSourceMerged, CheckedAt: &read, MergeCommitSHA: firstSourceMerge(tc.number),
		})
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

func (m *everyMove) defaultRepository(repo *string) {
	m.t.Helper()
	if _, err := m.pool.Exec(m.ctx, `update projects set default_repo = $1 where key = 'GDGT'`, repo); err != nil {
		m.t.Fatalf("set GDGT's default repository to %q: %v", creditedTo(repo), err)
	}
}

func (m *everyMove) reparentOwn(parent *string) {
	m.t.Helper()
	elsewhere := seedGadgetsIssue(m.t, m.ctx, m.pool, 649)
	seedProjectRepositoryID(m.t, m.ctx, m.pool, "GDGT", "acme/elsewhere", testRepositoryID("acme/elsewhere"))
	if _, err := m.pool.Exec(m.ctx, `update issues set repo = 'acme/elsewhere' where key = $1`, elsewhere); err != nil {
		m.t.Fatalf("give %s a repository: %v", elsewhere, err)
	}
	if _, err := m.pool.Exec(m.ctx, `update issues set parent_key = $2 where key = $1`, m.issues.own, parent); err != nil {
		m.t.Fatalf("reparent %s under %v: %v", m.issues.own, parent, err)
	}
}

func TestTheEventsOfOneStoredPassShareItsCommitTime(t *testing.T) {
	t.Parallel()
	m := newEveryMove(t)
	const number = 2110
	m.merge(number, &firstSourcePull{
		title: "feat: the work", body: "Dispatch: " + m.issues.bystander, branch: "topic", commits: []string{"Do the work"},
	})
	reading := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	delivery := events.NewLiveDelivery(metrics.New(), clocktest.WithNow(clocktest.New(reading), func() time.Time {
		reading = reading.Add(time.Second)
		return reading
	}))
	m.broker.TimeDeliveries(delivery)
	pass := func(step string) time.Time {
		t.Helper()
		m.stored()
		times := storetest.CommitTimes{}
		delivery.SendLast(m.ctx, times)
		if len(times) < 2 {
			t.Fatalf("%s sent the commit times %v, want those of both issues' events", step, times)
		}
		var committed time.Time
		for _, at := range times {
			if committed.IsZero() {
				committed = at
			}
			if !at.Equal(committed) {
				t.Fatalf("%s sent the commit times %v, want one time for its one commit", step, times)
			}
		}
		return committed
	}
	m.link(m.issues.own, firstSourceURL(number))
	linked := pass("the pass after the link")
	m.unlink(m.issues.own, firstSourceURL(number))
	if unlinked := pass("the pass after the unlink"); !unlinked.After(linked) {
		t.Errorf("the second commit is timed at %v, want later than the first's %v", unlinked, linked)
	}
}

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

	var heads, recorded int
	if err := m.pool.QueryRow(m.ctx, `select (select count(*) from pull_request_heads where lower(repo) = 'acme/gadgets' and number = $1),
		(select count(*) from project_repository_ids where project = 'GDGT' and repo = 'acme/gadgets' and repository_id > 0)`,
		number).Scan(&heads, &recorded); err != nil || heads != 0 || recorded != 1 {
		t.Fatalf("#%d has %d head rows and GDGT %d recorded ids of acme/gadgets, %v; want no head row, so no GitHub id, and one recorded id", number, heads, recorded, err)
	}
	unmoved := m.moves()
	stays := func(step string) {
		t.Helper()
		m.stored()
		delivery(step, m.issues.own)
		if got := m.moves(); !sameCounts(got, unmoved) {
			t.Fatalf("after %s the issues carry %v attribution events, want %v", step, got, unmoved)
		}
	}
	elsewhere := "GDGT-649"
	m.reparentOwn(&elsewhere)
	stays("the reparent, with no head row to hold the pull request's GitHub id")
	m.reparentOwn(nil)
	stays("the reparent back")

	m.defaultRepository(nil)
	m.stored()
	delivery("the project's loss of its repository", "")
	m.moved("the project's loss of its repository", number, m.issues.own, "", sourceNone, map[string]int{m.issues.own: 1})

	m.stored()
	m.moved("a pass that changes nothing", number, m.issues.own, "", sourceNone, map[string]int{m.issues.own: 1})

	gadgets := "acme/gadgets"
	m.defaultRepository(&gadgets)
	m.stored()
	delivery("the repository back, with no GitHub id to credit the issue by", "")
	m.moved("the repository back", number, m.issues.own, "", sourceNone, map[string]int{m.issues.own: 1})

	pull.branch, pull.body = "topic", "Dispatch: "+m.issues.bystander
	serveFirstSourcePull(t, m.fake, number, pull)
	m.refresh(number)
	m.credited(number, "the first head row", m.issues.bystander)
	var heldID, recordedID int64
	if err := m.pool.QueryRow(m.ctx, `select coalesce((select pull_repository_id from pull_request_heads where repo = 'acme/gadgets' and number = $1), 0),
		coalesce((select repository_id from project_repository_ids where project = 'GDGT' and repo = 'acme/gadgets'), 0)`,
		number).Scan(&heldID, &recordedID); err != nil || heldID <= 0 || heldID != recordedID {
		t.Fatalf("#%d's head row holds GitHub repository id %d, GDGT recorded %d, %v; want the recorded id on the credited row", number, heldID, recordedID, err)
	}
	m.moved("the first head row", number, "", m.issues.bystander, sourceTitleBody,
		map[string]int{m.issues.own: 1, m.issues.bystander: 1})
}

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
		{"the pull request's own repository stored beside a head row of the fork (S11)", 2109, "acme/gadgets", false, false},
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

func TestReviewATaskBindingOfALegacyForkIsHeldByTheForksIdAlone(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, headRepo, source string }{
		{"control: a fork credited by its branch", "someone/gadgets", string(sourceBranch)},
		{"a fork credited by a task binding", "someone/gadgets", string(sourceTaskBinding)},
		{"control: the repository's own head credited by a task binding", "acme/gadgets", string(sourceTaskBinding)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := newEveryMove(t)
			const number = 2133
			issue := m.issues.own
			pull := firstSourcePull{title: "Tidy", branch: "legion/" + strings.ToLower(issue), merged: true, headRepo: tc.headRepo, commits: []string{"Tidy"}}
			at := firstSourceMerged
			if err := UpsertPullRequestHead(m.ctx, m.pool, nil, PullRequestHead{
				Repo: "acme/gadgets", Number: number, HeadSHA: firstSourceHead(number), HeadRef: pull.branch, BaseRef: "main",
				State: "merged", IssueKey: &issue, AttributionSource: tc.source, AttributionComplete: true, MergeCommitSHA: strings.Repeat("e", 40),
				Title: pull.title, URL: firstSourceURL(number), MergedAt: &at, EventAt: &at, CheckedAt: &at,
				PullRepositoryID: testRepositoryID("acme/gadgets"), PullRequestID: testPullRequestID("acme/gadgets", number),
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := m.pool.Exec(m.ctx, `update pull_request_heads set attribution_rule = 20 where repo = 'acme/gadgets' and number = $1`, number); err != nil {
				t.Fatal(err)
			}
			storeFirstSourceDelivery(t, m.ctx, m.pool, number, pull, &issue)
			m.stored()
			want := ""
			if tc.headRepo == "acme/gadgets" {
				want = issue
			}
			if head := creditedTo(readHead(t, m.ctx, m.pool, "acme/gadgets", number).IssueKey); head != want {
				t.Errorf("the head is credited to %q, want %q", head, want)
			}
		})
	}
}

// TestAnOwnRepositoryTaskBindingStandsWhereItsRepositoryIDIsUnheld shows the verdict main gives a
// merged pull request whose head is its own repository's and whose credit a task binding gave: it
// stands, with no check of the repository ID (main's lockStoredPullRequests and
// storeCompletedPullRequest). In the second case the issue's project records another GitHub ID for
// acme/gadgets, so RepositoryIDHeld answers false. The stored pass keeps the credit, and the
// merge's completion leaves the delivery row's inputs fresh, so no read of GitHub is owed. A fork's
// binding is held to the fork's ID (TestReviewATaskBindingOfALegacyForkIsHeldByTheForksIdAlone).
func TestAnOwnRepositoryTaskBindingStandsWhereItsRepositoryIDIsUnheld(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		unheld bool
	}{
		{name: "control: the project records the repository's ID"},
		{name: "the project records another ID for the repository", unheld: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := newEveryMove(t)
			const number = 2134
			issue := m.issues.own
			pull := firstSourcePull{title: "Tidy", branch: "topic", merged: true, headRepo: gadgetsRepo, commits: []string{"Tidy"}}
			at := firstSourceMerged
			if err := UpsertPullRequestHead(m.ctx, m.pool, nil, PullRequestHead{
				Repo: gadgetsRepo, Number: number, HeadSHA: firstSourceHead(number), HeadRef: pull.branch, BaseRef: "main",
				State: "merged", IssueKey: &issue, AttributionSource: string(sourceTaskBinding), AttributionComplete: true,
				MergeCommitSHA: strings.Repeat("e", 40), Title: pull.title, URL: firstSourceURL(number), MergedAt: &at, EventAt: &at,
				CheckedAt: &at, PullRepositoryID: testRepositoryID(gadgetsRepo), PullRequestID: testPullRequestID(gadgetsRepo, number),
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := m.pool.Exec(m.ctx, `update pull_request_heads set attribution_rule = 20 where repo = $1 and number = $2`, gadgetsRepo, number); err != nil {
				t.Fatal(err)
			}
			if tc.unheld {
				seedProjectRepositoryID(t, m.ctx, m.pool, "GDGT", gadgetsRepo, testRepositoryID(gadgetsRepo)+1)
			}
			held, _, err := RepositoryIDHeld(m.ctx, m.pool, issue, testRepositoryID(gadgetsRepo))
			if err != nil || held == tc.unheld {
				t.Fatalf("setup: RepositoryIDHeld(%s, %d) = %v, %v; want %v", issue, testRepositoryID(gadgetsRepo), held, err, !tc.unheld)
			}
			storeFirstSourceDelivery(t, m.ctx, m.pool, number, pull, &issue)
			m.stored()
			if head := creditedTo(readHead(t, m.ctx, m.pool, gadgetsRepo, number).IssueKey); head != issue {
				t.Errorf("after the stored pass the head is credited to %q, want %q: main keeps a binding's credit", head, issue)
			}
			inputs := attributionInputsFrom(attributionFacts{Repo: gadgetsRepo, URL: firstSourceURL(number), Title: pull.title, HeadRef: pull.branch, CommitMessages: pull.commits})
			inputs.HeadRepo = new(gadgetsRepo)
			if _, err := NewAttributor().storeCompletedPullRequest(m.ctx, m.pool, DeliveryPullRequest{
				Repo: gadgetsRepo, Number: number, Title: pull.title, URL: firstSourceURL(number), Author: "octocat",
				CreatedAt: &at, MergedAt: &at, Attribution: &inputs,
			}, &at); err != nil {
				t.Fatalf("store the merge of #%d: %v", number, err)
			}
			var stale bool
			if err := m.pool.QueryRow(m.ctx, `select attribution_inputs_stale from delivery_pull_requests where repo = $1 and number = $2`,
				gadgetsRepo, number).Scan(&stale); err != nil {
				t.Fatalf("read #%d's stale mark: %v", number, err)
			}
			if stale {
				t.Errorf("the merge's completion marked #%d's inputs stale, which owes a read of GitHub; want them fresh, as main leaves them", number)
			}
			if head := creditedTo(readHead(t, m.ctx, m.pool, gadgetsRepo, number).IssueKey); head != issue {
				t.Errorf("after the completion the head is credited to %q, want %q", head, issue)
			}
		})
	}
}
