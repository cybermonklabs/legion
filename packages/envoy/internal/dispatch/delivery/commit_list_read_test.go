package delivery

import (
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/githubtest"
)

type servedCommits struct {
	pages, pulls           atomic.Int32
	pullStatus, listStatus atomic.Int32
}

func (m *everyMove) serveCommits(number int, pull *firstSourcePull, total int, messages map[int]string) *servedCommits {
	m.t.Helper()
	commits := make([]any, total)
	for i := range commits {
		message := messages[i+1]
		if message == "" {
			message = "feat: a step"
		}
		sha := fmt.Sprintf("%040x", i+1)
		if i == total-1 {
			sha = firstSourceHead(number)
		}
		commits[i] = headReadCommit(sha, message)
	}
	var served servedCommits
	page := func(w http.ResponseWriter, r *http.Request, listed []any) []any {
		asked, err := strconv.Atoi(r.URL.Query().Get("page"))
		if err != nil {
			m.t.Errorf("GitHub was asked %s, want a page number", r.URL)
		}
		served.pages.Add(1)
		first := min((asked-1)*100, len(listed))
		last := min(first+100, len(listed))
		if last < len(listed) {
			githubtest.LinkNextPage(w, r, asked+1)
		}
		return listed[first:last]
	}
	path := fmt.Sprintf("GET /repos/acme/gadgets/pulls/%d", number)
	m.fake.handle(path, func(w http.ResponseWriter, _ *http.Request) {
		served.pulls.Add(1)
		if status := served.pullStatus.Load(); status != 0 {
			w.WriteHeader(int(status))
			return
		}
		mustEncode(m.t, w, firstSourcePullJSON(number, *pull))
	})
	m.fake.handle(path+"/commits", func(w http.ResponseWriter, r *http.Request) {
		if status := served.listStatus.Load(); status != 0 {
			w.WriteHeader(int(status))
			return
		}
		mustEncode(m.t, w, page(w, r, commits[:min(total, pullRequestCommitsGitHubLists)]))
	})
	m.fake.handle("GET /repos/acme/gadgets/compare/main..."+firstSourceHead(number), func(w http.ResponseWriter, r *http.Request) {
		mustEncode(m.t, w, map[string]any{"total_commits": total, "commits": page(w, r, commits)})
	})
	m.fake.handle("GET /repos/acme/gadgets/commits/"+firstSourceHead(number)+"/pulls", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(m.t, w, []any{firstSourcePullJSON(number, *pull)})
	})
	return &served
}

const pullRequestCommitsGitHubLists = 250

func (m *everyMove) event(number int, action string, pull firstSourcePull) {
	m.t.Helper()
	intake := newIntake(tuningFor(m.t), nil, m.pool, deliveryTestLeases(m.t, m.pool), m.fake.newTestClient(), m.broker, nil, NewAttributor())
	if _, err := intake.handlePullRequestEnvelope(m.ctx, nil, withTestIDs(firstSourceEnvelope(m.t, number, action, pull), "acme/gadgets", number)); err != nil {
		m.t.Fatalf("take #%d's %s event: %v", number, action, err)
	}
}

func (m *everyMove) commitListRead(number int) string {
	m.t.Helper()
	var read string
	if err := m.pool.QueryRow(m.ctx, `select coalesce(commit_list_read, 'unread') from pull_request_heads
		where repo = 'acme/gadgets' and number = $1`, number).Scan(&read); err != nil {
		m.t.Fatalf("read what #%d's row says of its commit list: %v", number, err)
	}
	return read
}

func (m *everyMove) holds(number int, step, issue string, source attributionSource, read string) {
	m.t.Helper()
	head := readHead(m.t, m.ctx, m.pool, "acme/gadgets", number)
	if creditedTo(head.IssueKey) != issue || head.AttributionSource != string(source) || m.commitListRead(number) != read {
		m.t.Errorf("after %s #%d is credited to %q by %s with its commit list %s, want %q by %s with it %s",
			step, number, creditedTo(head.IssueKey), head.AttributionSource, m.commitListRead(number), issue, source, read)
	}
}

func (m *everyMove) offered(number int) bool {
	m.t.Helper()
	heads, err := ListStalePullRequestHeads(m.ctx, m.pool, PullRequestHeadBatch)
	if err != nil {
		m.t.Fatalf("list the rows a pass reads: %v", err)
	}
	return slices.ContainsFunc(heads, func(head PullRequestHead) bool { return head.Number == number })
}

func (m *everyMove) forgetListRead(number int) {
	m.t.Helper()
	if _, err := m.pool.Exec(m.ctx, `update pull_request_heads set commit_list_read = null where repo = 'acme/gadgets' and number = $1`, number); err != nil {
		m.t.Fatalf("store #%d as a build before the column does: %v", number, err)
	}
}

// TestEachReadOfAPullRequestsCommitsRecordsWhetherTheListWasCut: GitHub lists 250 commits of a
// pull request, and Dispatch reads 500 of a comparison. Every writer of the row stores whether the
// list that credits it was all of the commits. The one webhook event of a merge does so alone, with
// no delivery settings and no pass.
func TestEachReadOfAPullRequestsCommitsRecordsWhetherTheListWasCut(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		total  int
		merged bool
		want   string
	}{
		{"an open pull request of one page", 40, false, "open"},
		{"an open pull request past its own list", 300, false, "open"},
		{"an open pull request whose comparison just fits", 500, false, "open"},
		{"an open pull request past the comparison", 501, false, "open_cut"},
		{"a merged pull request within its own list", 249, true, "merged"},
		{"a merged pull request that fills its own list", 250, true, "merged_cut"},
		{"a merged pull request past its own list", 300, true, "merged_cut"},
	} {
		for writer, learn := range map[string]func(m *everyMove, number int, pull firstSourcePull){
			"the event": func(m *everyMove, number int, pull firstSourcePull) {
				action := "opened"
				if pull.merged {
					action = "closed"
				}
				m.event(number, action, pull)
			},
			"the refresh": func(m *everyMove, number int, _ firstSourcePull) { m.refresh(number) },
			"the read-through": func(m *everyMove, number int, _ firstSourcePull) {
				if _, _, err := NewAttributor().ReadThroughCommitPulls(m.ctx, m.pool, m.fake.newTestClient(), m.broker, "acme/gadgets", firstSourceHead(number), time.Now()); err != nil {
					m.t.Fatalf("read #%d through its head: %v", number, err)
				}
			},
		} {
			t.Run(row.name+", "+writer, func(t *testing.T) {
				t.Parallel()
				m := newEveryMove(t)
				const number = 2601
				pull := &firstSourcePull{title: "Do the work", branch: "topic", merged: row.merged}
				m.serveCommits(number, pull, row.total, map[int]string{1: "feat: start\n\nDispatch: " + m.issues.own})
				learn(m, number, *pull)
				m.holds(number, writer, m.issues.own, sourceCommitMessage, row.want)
			})
		}
	}
}

// TestAMergeKeepsTheWholeListReadWhileThePullRequestWasOpen: the comparison of an open pull request
// can hold commits that GitHub's list of the merged one leaves out. The merge event decides by the
// keys that comparison stored, so the row says its list was whole. The walk of the stored rows
// decides again by the merged pull request's own list, so a move it makes says that list was cut.
func TestAMergeKeepsTheWholeListReadWhileThePullRequestWasOpen(t *testing.T) {
	t.Parallel()
	m := newEveryMove(t)
	const number = 2611
	pull := &firstSourcePull{title: "Do the work", branch: "topic"}
	mention, trailer := "feat: start on "+m.issues.bystander, "feat: end\n\nDispatch: "+m.issues.own
	served := m.serveCommits(number, pull, 300, map[int]string{1: mention, 290: trailer})
	m.refresh(number)
	m.holds(number, "the read of the open pull request", m.issues.own, sourceCommitMessage, "open")

	asked := served.pages.Load()
	pull.merged, pull.updated = true, "2026-11-28T13:30:00Z"
	m.event(number, "closed", *pull)
	m.holds(number, "the merge event", m.issues.own, sourceCommitMessage, "merged")
	if again := served.pages.Load() - asked; again != 0 {
		t.Errorf("the merge event read %d pages of #%d's commits, want none: the open read stored its keys", again, number)
	}

	listed := *pull
	listed.commits, listed.listCut = []string{mention}, new(true)
	storeFirstSourceDelivery(t, m.ctx, m.pool, number, listed, &m.issues.own)
	before := m.moves()
	m.stored()
	m.credited(number, "the walk of the stored rows", m.issues.bystander)
	m.holds(number, "the walk of the stored rows", m.issues.bystander, sourceCommitMessage, "merged_cut")
	before[m.issues.own]++
	before[m.issues.bystander]++
	m.moved("the walk of the stored rows", number, m.issues.own, m.issues.bystander, sourceCommitMessage, before)
}

// TestAStoredMoveWithNoWordOnItsListIsReadOnceMore: a delivery row an earlier build wrote does not
// say whether its list was cut. A move it decides leaves the head row saying nothing, never that the
// list was whole, and the next pass reads the list.
func TestAStoredMoveWithNoWordOnItsListIsReadOnceMore(t *testing.T) {
	t.Parallel()
	m := newEveryMove(t)
	const number = 2612
	pull := &firstSourcePull{title: "Do the work", branch: "topic", merged: true}
	served := m.serveCommits(number, pull, 300, map[int]string{1: "feat: start\n\nDispatch: " + m.issues.own})
	m.refresh(number)
	if _, err := m.pool.Exec(m.ctx, `update pull_request_heads set issue_key = $2, commit_list_read = 'merged' where number = $1`, number, m.issues.bystander); err != nil {
		t.Fatalf("credit #%d to another issue: %v", number, err)
	}
	listed := *pull
	listed.commits = []string{"feat: start\n\nDispatch: " + m.issues.own}
	storeFirstSourceDelivery(t, m.ctx, m.pool, number, listed, &m.issues.bystander)
	m.stored()
	m.holds(number, "the walk of the stored rows", m.issues.own, sourceCommitMessage, "unread")
	pages, pulls := served.pages.Load(), served.pulls.Load()
	m.pass()
	if pages, pulls = served.pages.Load()-pages, served.pulls.Load()-pulls; pages != 3 || pulls != 1 {
		t.Errorf("the pass asked for %d pages of #%d's commits and %d times for the pull request, want 3 and once", pages, number, pulls)
	}
	m.holds(number, "the next pass", m.issues.own, sourceCommitMessage, "merged_cut")
	if m.offered(number) {
		t.Errorf("a pass still offers #%d after the read that answered for its list", number)
	}
}

// TestALinkEndsACutCredit: a person links a pull request that GitHub no longer shows to the issue
// its commits already credit. The issue does not move, but the row's credit rests on the link from
// then on, and no attribution event says so.
func TestALinkEndsACutCredit(t *testing.T) {
	t.Parallel()
	m := newEveryMove(t)
	const number = 2613
	pull := &firstSourcePull{title: "Do the work", branch: "topic", merged: true}
	served := m.serveCommits(number, pull, 300, map[int]string{1: "feat: start\n\nDispatch: " + m.issues.own})
	m.refresh(number)
	listed := *pull
	listed.commits, listed.listCut = []string{"feat: start\n\nDispatch: " + m.issues.own}, new(true)
	storeFirstSourceDelivery(t, m.ctx, m.pool, number, listed, &m.issues.own)
	before := m.moves()
	m.stored()
	m.holds(number, "a walk with no link", m.issues.own, sourceCommitMessage, "merged_cut")

	served.pullStatus.Store(http.StatusNotFound)
	m.link(m.issues.own, firstSourceURL(number))
	m.pass()
	head := readHead(t, m.ctx, m.pool, "acme/gadgets", number)
	if creditedTo(head.IssueKey) != m.issues.own || head.AttributionSource != string(sourceExternalLink) {
		t.Errorf("after the link #%d is credited to %q by %s, want %q by %s",
			number, creditedTo(head.IssueKey), head.AttributionSource, m.issues.own, sourceExternalLink)
	}
	if got := m.moves(); !sameCounts(got, before) {
		t.Errorf("the link to the credited issue recorded moves: %v, were %v", got, before)
	}
}

// TestOnlyARefusalForGoodAnswersThatNoListComes: a merged pull request whose list GitHub refuses for
// good is read once and not offered again. One that GitHub failed to answer now keeps no answer and
// is offered again, whichever of its two reads failed. A list already read outlives a later refusal.
func TestOnlyARefusalForGoodAnswersThatNoListComes(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		pull    int32
		list    int32
		read    string
		want    string
		offered bool
	}{
		{"its list refused", 0, http.StatusNotFound, "", "merged_unread", false},
		{"its list unanswered", 0, http.StatusServiceUnavailable, "", "unread", true},
		{"the pull request gone", http.StatusNotFound, 0, "", "merged_unread", false},
		{"the pull request unanswered", http.StatusServiceUnavailable, 0, "", "unread", true},
		{"its list refused after an answer about the open pull request", 0, http.StatusNotFound, "open_cut", "merged_unread", false},
		{"its list refused after a read", 0, http.StatusNotFound, "merged_cut", "merged_cut", false},
		{"the pull request gone after a read", http.StatusNotFound, 0, "merged_cut", "merged_cut", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			m := newEveryMove(t)
			const number = 2614
			pull := &firstSourcePull{title: "Do the work", branch: "topic", merged: true}
			served := m.serveCommits(number, pull, 300, map[int]string{1: "feat: start\n\nDispatch: " + m.issues.own})
			m.refresh(number)
			if _, err := m.pool.Exec(m.ctx, `update pull_request_heads set commit_list_read = nullif($2, '') where number = $1`, number, row.read); err != nil {
				t.Fatalf("store what #%d's row says of its list: %v", number, err)
			}
			if want := row.read != "merged_cut"; m.offered(number) != want {
				t.Fatalf("before the read a pass offers #%d = %t, want %t", number, !want, want)
			}
			served.pullStatus.Store(row.pull)
			served.listStatus.Store(row.list)
			err := NewAttributor().RefreshPullRequestHead(m.ctx, m.pool, m.fake.newTestClient(), m.broker, nil, "acme/gadgets", number, time.Now())
			if failed := row.pull == http.StatusServiceUnavailable; (err != nil) != failed {
				t.Fatalf("the refresh answered %v, want an error %t", err, failed)
			}
			m.holds(number, "the refresh", m.issues.own, sourceCommitMessage, row.want)
			if got := m.offered(number); got != row.offered {
				t.Errorf("after the refresh a pass offers #%d = %t, want %t", number, got, row.offered)
			}
		})
	}
}

// TestRowsWhoseReadKeepsFailingHoldNoOtherRowBack: more rows than one pass takes keep failing with
// no write that moves them, and the one that sorts after them is still offered.
func TestRowsWhoseReadKeepsFailingHoldNoOtherRowBack(t *testing.T) {
	t.Parallel()
	m := newEveryMove(t)
	const first, rows = 2700, UnreadCommitListsPerPass + 2
	for number := first; number < first+rows; number++ {
		if _, err := m.pool.Exec(m.ctx, `
			insert into pull_request_heads (repo, number, head_sha, base_ref, state, issue_key, attribution_source, checked_at, attribution_rule)
			values ('acme/gadgets', $1, $2, 'main', 'merged', $3, 'commit_message', now(), $4)`,
			number, firstSourceHead(number), m.issues.own, AttributionRuleVersion); err != nil {
			t.Fatalf("store #%d: %v", number, err)
		}
	}
	const last, passes = first + rows - 1, 200
	for range passes {
		heads, err := ListStalePullRequestHeads(m.ctx, m.pool, PullRequestHeadBatch)
		if err != nil {
			t.Fatalf("list the rows a pass reads: %v", err)
		}
		if len(heads) != UnreadCommitListsPerPass {
			t.Fatalf("a pass offers %d rows, want %d", len(heads), UnreadCommitListsPerPass)
		}
		if slices.ContainsFunc(heads, func(head PullRequestHead) bool { return head.Number == last }) {
			return
		}
	}
	t.Errorf("%d passes offered the same rows and never #%d", passes, last)
}

// TestARowThatRefusesGitHubsAnswerIsNotOfferedForItsListForEver: a merged row refuses the answer of
// an open pull request under its name. While that can be a late copy the row keeps no answer on its
// list and is offered again; after that the pass settles it as one whose list never comes.
func TestARowThatRefusesGitHubsAnswerIsNotOfferedForItsListForEver(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		age     time.Duration
		want    string
		offered bool
	}{
		{"a late copy", 0, "unread", true},
		{"another pull request", 2 * lateCopyLimit, "merged_unread", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			m := newEveryMove(t)
			const number = 2741
			pull := &firstSourcePull{title: "Do the work", branch: "topic", merged: true}
			served := m.serveCommits(number, pull, 40, map[int]string{1: "feat: start\n\nDispatch: " + m.issues.own})
			m.refresh(number)
			m.forgetListRead(number)
			if _, err := m.pool.Exec(m.ctx, `update pull_request_heads set event_at = now() - $2::interval where number = $1`, number, row.age); err != nil {
				t.Fatalf("date #%d's own event: %v", number, err)
			}
			pull.merged = false
			asked := served.pulls.Load()
			m.heads()
			if got := served.pulls.Load() - asked; got != 1 {
				t.Fatalf("the pass read #%d %d times, want once", number, got)
			}
			m.holds(number, "the pass", m.issues.own, sourceCommitMessage, row.want)
			if got := m.offered(number); got != row.offered {
				t.Errorf("after the pass the next one offers #%d = %t, want %t", number, got, row.offered)
			}
		})
	}
}

// TestAPullRequestReadThroughAForkIsNotReadAgainForItsList: the parent pass reads such a row, and a
// merged one that it has read stays as it is.
func TestAPullRequestReadThroughAForkIsNotReadAgainForItsList(t *testing.T) {
	t.Parallel()
	m := newEveryMove(t)
	const own, parents = 2751, 2752
	for number, via := range map[int]*string{own: nil, parents: new("acme/gadgets-fork")} {
		if _, err := m.pool.Exec(m.ctx, `
			insert into pull_request_heads (repo, number, head_sha, base_ref, state, issue_key, attribution_source, checked_at, attribution_rule, read_via)
			values ('acme/gadgets', $1, $2, 'main', 'merged', $3, 'commit_message', now() - interval '1 year', $4, $5)`,
			number, firstSourceHead(number), m.issues.own, AttributionRuleVersion, via); err != nil {
			t.Fatalf("store #%d: %v", number, err)
		}
	}
	if !m.offered(own) || m.offered(parents) {
		t.Errorf("a pass offers #%d = %t and #%d, read through a fork, = %t, want the first alone", own, m.offered(own), parents, m.offered(parents))
	}
	due, err := listDueParentPullRequests(m.ctx, m.pool, time.Now(), PullRequestHeadBatch)
	if err != nil || len(due) != 0 {
		t.Errorf("the parent pass is due %+v (%v), want no row", due, err)
	}
}

// TestTheWriterAndTheReadOnlyFoldKeepTheSameCommitListAnswer lays one write on one stored row
// both ways: through the upsert, and as an answer of a read-only request.
func TestTheWriterAndTheReadOnlyFoldKeepTheSameCommitListAnswer(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 701)
	whole, cut := new(false), new(true)
	const commit, title, none = "commit_message", "title_body", "none"
	for index, row := range []struct {
		name        string
		storedState string
		stored      string
		state       string
		list        *bool
		refused     bool
		incomplete  bool
		another     bool
		wantSource  string
		want        string
	}{
		{name: "a list read of the open pull request", storedState: "open", state: "open", list: whole, wantSource: title, want: "open"},
		{name: "a write that read none", storedState: "open", stored: "open", state: "open", wantSource: title, want: "open"},
		{name: "a complete merge after a whole read", storedState: "open", stored: "open", state: "merged", wantSource: title, want: "merged"},
		{name: "a complete merge after a cut read", storedState: "open", stored: "open_cut", state: "merged", wantSource: title, want: "merged_cut"},
		{name: "an incomplete merge after a cut read", storedState: "open", stored: "open_cut", state: "merged", incomplete: true, wantSource: commit, want: "open_cut"},
		{name: "a close without a merge", storedState: "open", stored: "open", state: "closed", wantSource: title, want: "open"},
		{name: "a merge whose list was cut", storedState: "open", stored: "open", state: "merged", list: cut, wantSource: title, want: "merged_cut"},
		{name: "a merge whose list was refused", storedState: "open", stored: "open_cut", state: "merged", refused: true, incomplete: true, wantSource: commit, want: "merged_unread"},
		{name: "a refusal with no answer before it", storedState: "merged", state: "merged", refused: true, incomplete: true, wantSource: commit, want: "merged_unread"},
		{name: "a refusal after a read", storedState: "merged", stored: "merged_cut", state: "merged", refused: true, incomplete: true, wantSource: commit, want: "merged_cut"},
		{name: "a refusal of an open pull request", storedState: "open", stored: "open", state: "open", refused: true, incomplete: true, wantSource: commit, want: "open"},
		{name: "a read after a refusal", storedState: "merged", stored: "merged_unread", state: "merged", list: whole, wantSource: title, want: "merged"},
		{name: "an incomplete write of another pull request", storedState: "open", stored: "open_cut", state: "open", incomplete: true, another: true, wantSource: none, want: "unread"},
	} {
		t.Run(row.name, func(t *testing.T) {
			number := 2801 + index
			stored := numbered(timed(credited(head(number, sha("1")), issue), at(1), read(10)), 501)
			stored.State, stored.AttributionSource = row.storedState, commit
			if row.storedState == "merged" {
				stored = merged(stored, "main", sha("m"))
			}
			if err := UpsertPullRequestHead(ctx, pool, nil, stored); err != nil {
				t.Fatalf("store the row: %v", err)
			}
			if _, err := pool.Exec(ctx, `update pull_request_heads set commit_list_read = nullif($2, '') where number = $1`, number, row.stored); err != nil {
				t.Fatalf("store what the row says of its list: %v", err)
			}
			pullID := int64(501)
			if row.another {
				pullID = 502
			}
			write := numbered(timed(credited(head(number, sha("2")), issue), at(2), read(20)), pullID)
			write.AttributionSource, write.CommitListCut, write.commitListRefused = title, row.list, row.refused
			if row.state != "open" {
				write.State = row.state
			}
			if row.state == "merged" {
				write = merged(write, "main", sha("m"))
			}
			if row.incomplete {
				write.IssueKey, write.AttributionSource, write.AttributionComplete, write.CheckedAt = nil, none, false, nil
			}
			var answers HeadAnswers
			answers.Add(CommitPulls{Heads: []PullRequestHead{write}})
			holds := func(path, statement string, args ...any) {
				var source, list string
				if err := pool.QueryRow(ctx, statement, append([]any{number}, args...)...).Scan(&source, &list); err != nil {
					t.Fatalf("read the row through %s: %v", path, err)
				}
				if source != row.wantSource || list != row.want {
					t.Errorf("%s holds source %s and list %s, want %s and %s", path, source, list, row.wantSource, row.want)
				}
			}
			const columns = `select attribution_source, coalesce(commit_list_read, 'unread') from pull_request_heads where number = $1`
			holds("the read-only fold", "with recursive "+answeredHeadsRelation(2, "")+"\n"+columns, answers.args()...)
			if err := UpsertPullRequestHead(ctx, pool, nil, write); err != nil {
				t.Fatalf("write the row: %v", err)
			}
			holds("the writer", columns)
		})
	}
}
