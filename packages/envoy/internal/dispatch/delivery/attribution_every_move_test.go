package delivery

import (
	"context"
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
	if head := creditedTo(readHead(m.t, m.ctx, m.pool, "acme/gadgets", number).IssueKey); head != want {
		m.t.Fatalf("after %s #%d's head row is credited to %q, want %q", step, number, head, want)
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
	m.credited(number, "reading the merge again", m.issues.own)
	want := map[string]int{m.issues.own: 1}
	if got := m.moves(); !sameCounts(got, want) {
		t.Errorf("attribution events = %v, want only the initial credit to %s", got, m.issues.own)
	}
}

func TestARejudgedTitleAttributionMovesTheMergedPullRequestOnce(t *testing.T) {
	t.Parallel()
	m := newEveryMove(t)
	const number = 398
	pull := firstSourcePull{
		title: "Fix the rollout", branch: "merge-group/topic",
		commits: []string{"Merge work\n\nDispatch: " + m.issues.bystander},
	}
	m.merge(number, &pull)
	pull.title += " (" + m.issues.own + ")"
	if _, err := m.pool.Exec(m.ctx, `
		update pull_request_heads set attribution_rule = 16
		where repo = 'acme/gadgets' and number = $1
	`, number); err != nil {
		t.Fatalf("stamp the previous attribution rule: %v", err)
	}
	m.heads()
	m.credited(number, "refreshing the head under the new rule", m.issues.own)
	want := map[string]int{m.issues.bystander: 2, m.issues.own: 1}
	m.moved("refreshing the head under the new rule", number, m.issues.bystander, m.issues.own, sourceTitleBody, want)
	for _, key := range []string{m.issues.own, m.issues.bystander} {
		events := attributionEvents(t, m.ctx, m.pool, key)
		if got := events[len(events)-1].Payload.Reason; got != m.issues.own+" mentioned in the title" {
			t.Errorf("event on %s gives reason %q, want the title and its key", key, got)
		}
	}
	m.heads()
	m.credited(number, "a second pass", m.issues.own)
	m.moved("a second pass", number, m.issues.bystander, m.issues.own, sourceTitleBody, want)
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
	m.refresh(number)
	m.credited(number, "a link of the cited issue added", m.issues.own)
	m.moved("a link of the cited issue added", number, m.issues.bystander, m.issues.own, sourceGitHubIssueLink,
		map[string]int{m.issues.bystander: 2, m.issues.own: 1})

	m.refresh(number)
	m.moved("a read that changes nothing", number, m.issues.bystander, m.issues.own, sourceGitHubIssueLink,
		map[string]int{m.issues.bystander: 2, m.issues.own: 1})

	m.unlink(m.issues.own, cited)
	m.refresh(number)
	m.credited(number, "the link removed", m.issues.bystander)
	m.moved("the link removed", number, m.issues.own, m.issues.bystander, sourceTitleBody,
		map[string]int{m.issues.bystander: 3, m.issues.own: 2})
}

func TestALinkToThePullRequestMovesTheMergedPullRequestWithOneEvent(t *testing.T) {
	t.Parallel()
	m := newEveryMove(t)
	const number = 2102
	m.merge(number, &firstSourcePull{
		title: "feat: the work", body: "Dispatch: " + m.issues.bystander, branch: "topic", commits: []string{"Do the work"},
	})
	m.credited(number, "the merge", m.issues.bystander)

	m.link(m.issues.own, firstSourceURL(number))
	m.heads()
	m.credited(number, "the link added", m.issues.own)
	want := map[string]int{m.issues.bystander: 2, m.issues.own: 1}
	m.moved("the link added", number, m.issues.bystander, m.issues.own, sourceExternalLink, want)
	m.heads()
	m.credited(number, "a second pass", m.issues.own)
	m.moved("a second pass", number, m.issues.bystander, m.issues.own, sourceExternalLink, want)

	m.unlink(m.issues.own, firstSourceURL(number))
	m.heads()
	m.credited(number, "the link removed", m.issues.bystander)
	want = map[string]int{m.issues.bystander: 3, m.issues.own: 2}
	m.moved("the link removed", number, m.issues.own, m.issues.bystander, sourceTitleBody, want)
	m.heads()
	m.moved("a second pass after it", number, m.issues.own, m.issues.bystander, sourceTitleBody, want)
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
	m.refresh(number)
	m.credited(number, "the reparent", "")
	m.moved("the reparent", number, m.issues.own, "", sourceNone, map[string]int{m.issues.own: 2})

	m.refresh(number)
	m.moved("a read that changes nothing", number, m.issues.own, "", sourceNone, map[string]int{m.issues.own: 2})

	m.reparentOwn(nil)
	m.refresh(number)
	m.credited(number, "the reparent back", m.issues.own)
	m.moved("the reparent back", number, "", m.issues.own, sourceTitleBody, map[string]int{m.issues.own: 3})
}

func TestARuleRejudgeAppendsItsMoveOnce(t *testing.T) {
	t.Parallel()
	m := newEveryMove(t)
	const number = 2105
	pull := firstSourcePull{
		title: "feat: the work", body: "Follows " + m.issues.bystander, branch: "legion/gdgt-48",
		commits: []string{"Do the work"}, merged: true,
	}
	serveFirstSourcePull(t, m.fake, number, &pull)
	read := time.Now().Add(-time.Hour)
	head := withTestHeadIDs(PullRequestHead{
		Repo: "acme/gadgets", Number: number, HeadSHA: firstSourceHead(number), HeadRef: pull.branch, BaseRef: "main",
		State: "merged", IssueKey: &m.issues.bystander, AttributionSource: string(sourceTitleBody), AttributionComplete: true,
		AttributionReason: m.issues.bystander + " mentioned in the body", URL: firstSourceURL(number),
		EventAt: &firstSourceMerged, CheckedAt: &read, MergeCommitSHA: firstSourceMerge(number),
	})
	if err := UpsertPullRequestHead(m.ctx, m.pool, nil, head); err != nil {
		t.Fatalf("store the head the older rule judged: %v", err)
	}
	stampLegacyAttributionRule(t, m.ctx, m.pool, "acme/gadgets", number)
	before := m.moves()
	want := map[string]int{
		m.issues.own: before[m.issues.own] + 1, m.issues.bystander: before[m.issues.bystander] + 1, m.issues.other: 0,
	}

	for _, pass := range []string{"the head pass", "the head pass again"} {
		m.heads()
		m.credited(number, pass, m.issues.own)
		m.moved(pass, number, m.issues.bystander, m.issues.own, sourceBranch, want)
	}
}

func TestAReadOfAnEditedBodyMovesTheMergedPullRequestWithOneEvent(t *testing.T) {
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

func TestAForkPullRequestIsMovedByNeitherAPassNorARead(t *testing.T) {
	t.Parallel()
	m := newEveryMove(t)
	for _, tc := range []struct {
		name    string
		number  int
		deleted bool
	}{
		{"a fork's head", 2108, false},
		{"a deleted fork's head", 2113, true},
	} {
		// Not parallel: both rows count the events of the test's shared issues.
		pull := &firstSourcePull{
			title: m.issues.own + ": the work", body: "Works on it.", branch: "topic", commits: []string{"Do the work"},
			headRepo: "someone/gadgets", forkDeleted: tc.deleted,
		}
		before := m.moves()
		m.merge(tc.number, pull)
		m.credited(tc.number, tc.name+": the merge", "")

		// A pass reads a merged row again only while an older rule judged it.
		stampLegacyAttributionRule(t, m.ctx, m.pool, "acme/gadgets", tc.number)
		m.heads()
		afterPass := m.moves()
		m.refresh(tc.number)
		afterRead := m.moves()
		stampLegacyAttributionRule(t, m.ctx, m.pool, "acme/gadgets", tc.number)
		m.heads()
		afterSecondPass := m.moves()

		passMoved := afterPass[m.issues.own] - before[m.issues.own]
		readMoved := afterRead[m.issues.own] - afterPass[m.issues.own]
		againMoved := afterSecondPass[m.issues.own] - afterRead[m.issues.own]
		if passMoved != 0 || readMoved != 0 || againMoved != 0 {
			t.Errorf("%s: the pass, the read and the pass again appended %d, %d and %d moves on %s, want none",
				tc.name, passMoved, readMoved, againMoved, m.issues.own)
		}
		m.credited(tc.number, tc.name+": the passes and the read", "")
	}
}
