package delivery

import (
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverydata"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverystore"
)

func (m *everyMove) storeHeadRepo(number int, headRepo *string) {
	m.t.Helper()
	if _, err := m.pool.Exec(m.ctx, `update delivery_pull_requests set attribution_head_repo = $2 where repo = 'acme/gadgets' and number = $1`,
		number, headRepo); err != nil {
		m.t.Fatalf("store #%d's head repository: %v", number, err)
	}
}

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

func (m *everyMove) unread(number int) bool {
	m.t.Helper()
	listed, err := deliverystore.ListUnreadAttributionPullRequests(m.ctx, m.pool, 1000)
	if err != nil {
		m.t.Fatalf("list the unread attribution inputs: %v", err)
	}
	return slices.ContainsFunc(listed, func(pr deliverydata.DeliveryPullRequest) bool {
		return pr.Repo == "acme/gadgets" && pr.Number == number
	})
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
				m.heads()
				m.stored()
				m.rows(number, "a pass before the read", m.issues.bystander, m.issues.bystander)
				m.moved("a pass before the read", number, "", m.issues.bystander, deliverydata.AttributionSourceTitleBody, map[string]int{m.issues.bystander: 1})
			}
			m.pass()
			m.credited(number, "a link of the cited issue added after the deploy, and a whole pass", m.issues.own)
			m.moved("a link of the cited issue added after the deploy, and a whole pass", number, m.issues.bystander, m.issues.own, deliverydata.AttributionSourceGitHubIssueLink, moved)
			if got := m.storedHeadRepo(number); got != "acme/gadgets" {
				t.Fatalf("after a whole pass #%d stores head repository %q, want acme/gadgets", number, got)
			}
			if m.unread(number) {
				t.Fatalf("after a whole pass the backfill still lists #%d", number)
			}

			m.pass()
			m.moved("a pass that changes nothing", number, m.issues.bystander, m.issues.own, deliverydata.AttributionSourceGitHubIssueLink, moved)
		})
	}
}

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
			m.link(m.issues.own, cited)
			if _, err := m.pool.Exec(m.ctx, `update delivery_pull_requests set issue_key = $2 where repo = 'acme/gadgets' and number = $1`,
				number, m.issues.own); err != nil {
				t.Fatalf("move #%d's delivery row as the old pass did: %v", number, err)
			}
			m.storeHeadRepo(number, row.headRepo)

			m.stored()
			if row.headRepo == nil {
				m.rows(number, "the first pass after the deploy", m.issues.bystander, m.issues.own)
				m.moved("the first pass after the deploy", number, "", m.issues.bystander, deliverydata.AttributionSourceTitleBody, map[string]int{m.issues.bystander: 1})
				m.backfill()
				m.rows(number, "the backfill's read", m.issues.bystander, m.issues.own)
				m.stored()
			}
			m.credited(number, "the pass that judges the read inputs", m.issues.own)
			m.moved("the pass that judges the read inputs", number, m.issues.bystander, m.issues.own, deliverydata.AttributionSourceGitHubIssueLink,
				map[string]int{m.issues.bystander: 2, m.issues.own: 1})
		})
	}
}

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
	m.moved("a link of the cited issue after the gone read", number, m.issues.bystander, m.issues.own, deliverydata.AttributionSourceGitHubIssueLink,
		map[string]int{m.issues.bystander: 2, m.issues.own: 1})
}

func TestAGoneRowsEmptyHeadRepositoryEndsAtTheNextFullRead(t *testing.T) {
	t.Parallel()
	m := newEveryMove(t)
	const number = 2145
	m.merge(number, &firstSourcePull{
		title: m.issues.own + ": the work", body: "Works on it.", branch: "topic", commits: []string{"Do the work"},
	})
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
