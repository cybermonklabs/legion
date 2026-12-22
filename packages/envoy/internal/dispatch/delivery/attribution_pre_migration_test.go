package delivery

import (
	"fmt"
	"net/http"
	"slices"
	"testing"
)

// A delivery row stored before 20261215043907 holds no head repository (attribution_head_repo
// null): every merged pull request a deployment holds when this build rolls. The backfill reads
// such a row's inputs from GitHub again (attributionInputsUnread), and the walk writes nothing of
// it until then: it neither moves its head row, which it cannot judge without the head repository,
// nor writes the head row's issue over the delivery row's. After the read, the walk moves it where
// a link, a reparent, a project's default repository or a new issue changed what its inputs name,
// with the move's event. The link test and the old-pass test each have a control: the same row
// with its own repository stored, which the walk moves at once.

// storeHeadRepo writes pull request number's stored head repository, nil for none.
func (m *everyMove) storeHeadRepo(number int, headRepo *string) {
	m.t.Helper()
	if _, err := m.pool.Exec(m.ctx, `update delivery_pull_requests set attribution_head_repo = $2 where repo = 'acme/gadgets' and number = $1`,
		number, headRepo); err != nil {
		m.t.Fatalf("store #%d's head repository: %v", number, err)
	}
}

// rows fails the test unless pull request number's head row is credited to head and its delivery
// row to delivery ("" for nobody) after the step named step.
func (m *everyMove) rows(number int, step, head, delivery string) {
	m.t.Helper()
	gotHead := creditedTo(readHead(m.t, m.ctx, m.pool, "acme/gadgets", number).IssueKey)
	gotDelivery := storedIssueKey(m.t, m.ctx, m.pool, "acme/gadgets", number)
	if gotDelivery == "none" {
		gotDelivery = ""
	}
	if gotHead != head || gotDelivery != delivery {
		m.t.Fatalf("after %s #%d's head row is credited to %q and its delivery row to %q, want %q and %q",
			step, number, gotHead, gotDelivery, head, delivery)
	}
}

// storedHeadRepo is pull request number's stored head repository, "null" for none.
func (m *everyMove) storedHeadRepo(number int) string {
	m.t.Helper()
	var headRepo *string
	if err := m.pool.QueryRow(m.ctx, `select attribution_head_repo from delivery_pull_requests where repo = 'acme/gadgets' and number = $1`,
		number).Scan(&headRepo); err != nil {
		m.t.Fatalf("read #%d's head repository: %v", number, err)
	}
	if headRepo == nil {
		return "null"
	}
	return *headRepo
}

// unread reports whether the backfill lists pull request number (ListUnreadAttributionPullRequests).
func (m *everyMove) unread(number int) bool {
	m.t.Helper()
	listed, err := ListUnreadAttributionPullRequests(m.ctx, m.pool, 1000)
	if err != nil {
		m.t.Fatalf("list the unread attribution inputs: %v", err)
	}
	return slices.ContainsFunc(listed, func(pr DeliveryPullRequest) bool { return pr.Repo == "acme/gadgets" && pr.Number == number })
}

func ownRepository() *string {
	own := "acme/gadgets"
	return &own
}

var preMigrationRows = []struct {
	name     string
	headRepo *string
}{
	{"a row stored before the migration", nil},
	{"control: a row that stores its own repository", ownRepository()},
}

// TestALinkAddedAfterTheDeployMovesAPullRequestMergedBeforeIt: the body cites a GitHub issue no
// issue links, so its trailer decides; after the deploy an issue of the pull request's repository
// links that GitHub issue, which by the rule credits that issue (source 2). A row with no head
// repository waits, unchanged, for the backfill's read, and the walk after it moves the pull
// request with the move's event.
func TestALinkAddedAfterTheDeployMovesAPullRequestMergedBeforeIt(t *testing.T) {
	t.Parallel()
	for i, row := range preMigrationRows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			m := newEveryMove(t)
			number := 2121 + i
			cited := fmt.Sprintf("https://github.com/acme/gadgets/issues/%d", 770+i)
			m.merge(number, &firstSourcePull{
				title: "feat: the work", body: "Fixes " + cited + "\n\nDispatch: " + m.issues.bystander, branch: "topic",
				commits: []string{"Do the work"},
			})
			m.credited(number, "the merge", m.issues.bystander)
			m.storeHeadRepo(number, row.headRepo)

			m.link(m.issues.own, cited)
			moved := map[string]int{m.issues.bystander: 2, m.issues.own: 1}
			if row.headRepo == nil {
				// A pass whose backfill has not reached the row yet: its budget went to newer merges.
				m.heads()
				m.stored()
				m.rows(number, "a pass before the read", m.issues.bystander, m.issues.bystander)
				m.moved("a pass before the read", number, "", m.issues.bystander, sourceTitleBody, map[string]int{m.issues.bystander: 1})
			}
			// A whole pass: the head pass, the backfill, then the walk of the stored rows, in the
			// order the reconcile runs them.
			m.pass()
			m.credited(number, "a link of the cited issue added after the deploy, and a whole pass", m.issues.own)
			m.moved("a link of the cited issue added after the deploy, and a whole pass", number, m.issues.bystander, m.issues.own, sourceGitHubIssueLink, moved)
			if got := m.storedHeadRepo(number); got != "acme/gadgets" {
				t.Fatalf("after a whole pass #%d stores head repository %q, want acme/gadgets", number, got)
			}
			if m.unread(number) {
				t.Fatalf("after a whole pass the backfill still lists #%d", number)
			}

			m.pass()
			m.moved("a pass that changes nothing", number, m.issues.bystander, m.issues.own, sourceGitHubIssueLink, moved)
		})
	}
}

// TestAForkMergedBeforeTheDeployStaysWithNobody: a fork's pull request stored before the
// migration, whose title names an issue of the pull request's repository, is credited to nobody by
// a read of GitHub; a pass whose backfill has not reached it, and whole passes after, leave it
// there with no event. It holds whatever lets the rows above move: a pass that judged such a row
// without the head repository would credit the title's issue.
func TestAForkMergedBeforeTheDeployStaysWithNobody(t *testing.T) {
	t.Parallel()
	m := newEveryMove(t)
	const number = 2142
	m.merge(number, &firstSourcePull{
		title: m.issues.own + ": the work", body: "Works on it.", branch: "topic", commits: []string{"Do the work"},
		headRepo: "someone/gadgets",
	})
	m.credited(number, "the merge", "")
	m.storeHeadRepo(number, nil)
	before := m.moves()
	m.heads()
	m.stored()
	m.credited(number, "a pass before the read", "")
	m.pass()
	m.pass()
	m.credited(number, "two whole passes after it", "")
	if got := m.moves(); !sameCounts(got, before) {
		t.Fatalf("the passes after the deploy appended moves: the issues carry %v, carried %v", got, before)
	}
	if got := m.storedHeadRepo(number); got != "someone/gadgets" {
		t.Fatalf("after the passes #%d stores head repository %q, want someone/gadgets", number, got)
	}
}

// TestTheFirstPassAfterTheDeployKeepsTheMoveTheOldPassMade: before the deploy an issue linked the
// GitHub issue the body cites, and the old pass moved the delivery row to it with no event, leaving
// the head row at the trailer's issue. The rule still credits the linking issue, so this build
// moves the head row there with the move's event: at once for the control, and after the
// backfill's read for a row with no head repository. It never writes the delivery row back to the
// issue the head row was left at.
func TestTheFirstPassAfterTheDeployKeepsTheMoveTheOldPassMade(t *testing.T) {
	t.Parallel()
	for i, row := range preMigrationRows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			m := newEveryMove(t)
			number := 2131 + i
			cited := fmt.Sprintf("https://github.com/acme/gadgets/issues/%d", 780+i)
			m.merge(number, &firstSourcePull{
				title: "feat: the work", body: "Fixes " + cited + "\n\nDispatch: " + m.issues.bystander, branch: "topic",
				commits: []string{"Do the work"},
			})
			m.credited(number, "the merge", m.issues.bystander)
			// What the release before wrote: the link, and its pass's move of the delivery row alone.
			m.link(m.issues.own, cited)
			if _, err := m.pool.Exec(m.ctx, `update delivery_pull_requests set issue_key = $2 where repo = 'acme/gadgets' and number = $1`,
				number, m.issues.own); err != nil {
				t.Fatalf("move #%d's delivery row as the old pass did: %v", number, err)
			}
			m.storeHeadRepo(number, row.headRepo)

			m.stored()
			if row.headRepo == nil {
				m.rows(number, "the first pass after the deploy", m.issues.bystander, m.issues.own)
				m.moved("the first pass after the deploy", number, "", m.issues.bystander, sourceTitleBody, map[string]int{m.issues.bystander: 1})
				m.backfill()
				m.rows(number, "the backfill's read", m.issues.bystander, m.issues.own)
				m.stored()
			}
			m.credited(number, "the pass that judges the read inputs", m.issues.own)
			m.moved("the pass that judges the read inputs", number, m.issues.bystander, m.issues.own, sourceGitHubIssueLink,
				map[string]int{m.issues.bystander: 2, m.issues.own: 1})
		})
	}
}

// TestAGoneRowStoredBeforeTheMigrationIsReadOnce: a row with no head repository whose pull
// request GitHub answers gone (no installation for its repository) stores its inputs back with a
// head repository, so the backfill does not list it again at every pass. Which one its head row
// decides, since no read can name the head again: a head row that credits an issue was credited
// by a read that found its head in its own repository, or holds an issue an earlier writer gave
// it, so the row stores that repository and the walk judges it by its stored inputs; one that
// credits nobody may be a fork's, whatever write left it, so the row stores none (an empty string)
// and the walk keeps it with nobody, with no event. An envelope that names no head repository
// leaves such a head row incomplete (recordPullRequestHead), and it is the case that lets a fork's
// title credit it. Without a stored value the row would stay unread, and the backfill, newest
// merge first, would spend its calls on it at every pass for good.
func TestAGoneRowStoredBeforeTheMigrationIsReadOnce(t *testing.T) {
	t.Parallel()
	m := newEveryMove(t)
	const number, cited = 2141, "https://github.com/acme/gadgets/issues/790"
	m.merge(number, &firstSourcePull{
		title: "feat: the work", body: "Fixes " + cited + "\n\nDispatch: " + m.issues.bystander, branch: "topic",
		commits: []string{"Do the work"},
	})
	forks := map[string]int{"a head row a full read credited to nobody": 2143, "a head row an incomplete write left": 2144}
	for name, fork := range forks {
		pull := &firstSourcePull{
			title: m.issues.own + ": the work", body: "Works on it.", branch: "topic", commits: []string{"Do the work"},
			headRepo: "someone/gadgets",
		}
		m.merge(fork, pull)
		if fork == 2144 {
			// As an envelope that names no head repository leaves it: credited to nobody, by no
			// read of every source.
			if _, err := m.pool.Exec(m.ctx, `update pull_request_heads set attribution_complete = false where repo = 'acme/gadgets' and number = $1`,
				fork); err != nil {
				t.Fatalf("%s: leave #%d's head row incomplete: %v", name, fork, err)
			}
		}
		m.credited(fork, name+": the merge", "")
		m.storeHeadRepo(fork, nil)
	}
	m.storeHeadRepo(number, nil)
	m.fake.answerInstallation("acme/gadgets", http.StatusNotFound)
	before := m.moves()

	m.backfill()
	if got := m.storedHeadRepo(number); got != "acme/gadgets" {
		t.Fatalf("after a read GitHub answered gone #%d, whose head row credits %s, stores head repository %q, want acme/gadgets",
			number, m.issues.bystander, got)
	}
	for name, fork := range forks {
		if got := m.storedHeadRepo(fork); got != "" {
			t.Fatalf("after a read GitHub answered gone the fork's #%d, %s, stores head repository %q, want none", fork, name, got)
		}
		if m.unread(fork) {
			t.Fatalf("after a read GitHub answered gone the backfill still lists #%d, %s", fork, name)
		}
	}
	if m.unread(number) {
		t.Fatalf("after a read GitHub answered gone the backfill still lists #%d", number)
	}
	m.pass()
	m.pass()
	for name, fork := range forks {
		m.credited(fork, name+": two whole passes after the gone read", "")
	}
	if got := m.moves(); !sameCounts(got, before) {
		t.Fatalf("two whole passes after the gone reads appended moves: the issues carry %v, carried %v", got, before)
	}

	m.link(m.issues.own, cited)
	m.stored()
	m.credited(number, "a link of the cited issue after the gone read", m.issues.own)
	m.moved("a link of the cited issue after the gone read", number, m.issues.bystander, m.issues.own, sourceGitHubIssueLink,
		map[string]int{m.issues.bystander: 2, m.issues.own: 1})
}

// TestAGoneRowsEmptyHeadRepositoryEndsAtTheNextFullRead: a pull request whose head is in its own
// repository, stored before the migration, whose head row an incomplete write left crediting
// nobody, is answered gone (the App's installation removed): its row stores no head repository,
// since the head may be a fork's. Once the App is installed again, the next full read of the head
// row credits the issue the title names, and its copy to the delivery row marks the stored inputs
// stale, so the backfill reads them again and stores the head's own repository. Two whole passes
// then leave the head row at that issue, with the read's event alone; a stored empty repository
// would have the walk move it back to nobody at every later read.
func TestAGoneRowsEmptyHeadRepositoryEndsAtTheNextFullRead(t *testing.T) {
	t.Parallel()
	m := newEveryMove(t)
	const number = 2145
	m.merge(number, &firstSourcePull{
		title: m.issues.own + ": the work", body: "Works on it.", branch: "topic", commits: []string{"Do the work"},
	})
	// As an envelope naming no head repository left it before the deploy: incomplete, crediting
	// nobody, with a delivery row that follows it and stores no head repository.
	if _, err := m.pool.Exec(m.ctx, `update pull_request_heads set attribution_complete = false, issue_key = null where repo = 'acme/gadgets' and number = $1`,
		number); err != nil {
		t.Fatalf("leave #%d's head row incomplete: %v", number, err)
	}
	if _, err := m.pool.Exec(m.ctx, `update delivery_pull_requests set issue_key = null where repo = 'acme/gadgets' and number = $1`, number); err != nil {
		t.Fatalf("store #%d's delivery row crediting nobody: %v", number, err)
	}
	m.storeHeadRepo(number, nil)
	m.fake.answerInstallation("acme/gadgets", http.StatusNotFound)
	m.backfill()
	if got := m.storedHeadRepo(number); got != "" {
		t.Fatalf("after the gone read #%d stores head repository %q, want none", number, got)
	}
	before := m.moves()

	m.fake.answerInstallation("acme/gadgets", 0)
	m.refresh(number)
	m.credited(number, "a full read after the App was installed again", m.issues.own)
	want := map[string]int{m.issues.own: before[m.issues.own] + 1}
	for issue, count := range before {
		if issue != m.issues.own {
			want[issue] = count
		}
	}
	for pass := 1; pass <= 2; pass++ {
		m.pass()
		m.credited(number, fmt.Sprintf("pass %d after the read", pass), m.issues.own)
		if got := m.moves(); !sameCounts(got, want) {
			t.Fatalf("after pass %d the issues carry %v attribution events, want %v: the stored empty repository moved it back", pass, got, want)
		}
	}
	if got := m.storedHeadRepo(number); got != "acme/gadgets" {
		t.Fatalf("after the passes #%d stores head repository %q, want acme/gadgets", number, got)
	}
}
