package cievents

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

var askedCommits = regexp.MustCompile(`h(\d+):object\(oid:\$(\w+)\)\{\.\.\. on Commit\{checkSuites\(first:100(?:,after:\$(\w+))?\)`)

type gitHubSuite struct {
	id, app    int64
	status     string
	at         time.Time
	conclusion string
}

type silentRig struct {
	*needsRig
	suites    map[string][]gitHubSuite
	refuse    func(shas []string) bool
	failed    string
	questions [][]string
	requests  []contracts.CIReadRequest
	listFails bool
}

func newSilentRig(t *testing.T) *silentRig {
	t.Helper()
	rig := &silentRig{needsRig: newNeedsRig(t), suites: map[string][]gitHubSuite{}, refuse: func([]string) bool { return false }}
	rig.needsRig.suitesOf = rig.answerSuites
	rig.step.ListenerRequests = func(context.Context) ([]contracts.CIReadRequest, error) {
		if rig.listFails {
			return nil, errors.New("the bucket does not answer")
		}
		return rig.requests, nil
	}
	return rig
}

func (rig *silentRig) answerSuites(query []byte) (int, []byte) {
	var request struct {
		Query     string            `json:"query"`
		Variables map[string]string `json:"variables"`
	}
	if err := json.Unmarshal(query, &request); err != nil {
		rig.t.Errorf("decode a question: %v", err)
	}
	commits, answer := map[string]any{}, map[string]any{}
	var shas []string
	var failures []any
	for _, asked := range askedCommits.FindAllStringSubmatch(request.Query, -1) {
		alias, sha := "h"+asked[1], request.Variables[asked[2]]
		shas = append(shas, sha)
		if sha == rig.failed {
			commits[alias] = nil
			failures = append(failures, map[string]any{"type": "INTERNAL", "message": "something went wrong", "path": []string{"r0", alias}})
			continue
		}
		suites, known := rig.suites[sha]
		if !known {
			suites = []gitHubSuite{{id: 1, app: testApp, status: "IN_PROGRESS", at: mins(0)}}
		}
		from, _ := strconv.Atoi(request.Variables[asked[3]])
		to := min(from+100, len(suites))
		nodes := []any{}
		for _, suite := range suites[from:to] {
			var conclusion any
			if suite.conclusion != "" {
				conclusion = suite.conclusion
			}
			nodes = append(nodes, map[string]any{"databaseId": suite.id, "status": suite.status, "conclusion": conclusion, "updatedAt": githubTime(suite.at),
				"app": map[string]any{"databaseId": suite.app}})
		}
		commits[alias] = map[string]any{"checkSuites": map[string]any{"nodes": nodes,
			"pageInfo": map[string]any{"hasNextPage": to < len(suites), "endCursor": strconv.Itoa(to)}}}
	}
	rig.mu.Lock()
	rig.questions = append(rig.questions, shas)
	rig.mu.Unlock()
	if rig.refuse(shas) {
		return http.StatusBadGateway, []byte(`{"message":"Server Error"}`)
	}
	answer["data"] = map[string]any{"r0": commits, "rateLimit": map[string]any{"cost": 1}}
	if failures != nil {
		answer["errors"] = failures
	}
	body, err := json.Marshal(answer)
	if err != nil {
		rig.t.Errorf("write an answer: %v", err)
	}
	return http.StatusOK, body
}

func (rig *silentRig) moved(sha string) {
	rig.t.Helper()
	rig.exec(`insert into ci_head_evidence (repo, head_sha, generation) values ($1, $2, 1)
		on conflict (repo, head_sha) do update set generation = ci_head_evidence.generation + 1`, testRepo, sha)
}

func (rig *silentRig) head(n int) string {
	rig.t.Helper()
	sha := headSHA(n)
	rig.openHead(testRepo, n, sha)
	return sha
}

func (rig *silentRig) goesOn(n int, sha, event string, at time.Time) {
	rig.t.Helper()
	id := int64(n) * 10
	rig.openRun(id+1, id, sha, testApp, at)
	rig.attempt(attemptSeed{run: id + 2, attempt: 1, suite: id, sha: sha, status: "in_progress", event: event, startedAt: &at, updatedAt: at,
		firstStored: at, firstDelivery: &at, lastDeliv: &at})
	rig.suite(suiteSeed{id: id, sha: sha, status: "in_progress", updatedAt: at, firstStored: at, firstDelivery: &at, lastDeliv: &at})
	rig.moved(sha)
}

func (rig *silentRig) ended(n int, sha, event string, at time.Time) {
	rig.t.Helper()
	id := int64(n) * 10
	rig.doneRun(id+1, id, sha, testApp, at)
	rig.attempt(attemptSeed{run: id + 2, attempt: 1, suite: id, sha: sha, status: "completed", event: event, startedAt: &at, updatedAt: at,
		firstStored: at, firstDelivery: &at, lastDeliv: &at})
	rig.doneSuite(id, sha, 1, 1, at)
	rig.moved(sha)
}

func (rig *silentRig) answered(id int64, sha, event string, at time.Time) {
	rig.t.Helper()
	rig.run(runRow{ID: id, HeadSHA: sha, runState: runState{AppID: testApp, AppSlug: "app", CheckSuiteID: id, Status: "in_progress", StartedAt: &at},
		FirstStoredAt: at, ReadAt: &at})
	rig.attempt(attemptSeed{run: id, attempt: 1, suite: id, sha: sha, status: "in_progress", event: event, startedAt: &at, updatedAt: at,
		firstStored: at, readAt: &at, readStatus: new(int32(http.StatusOK))})
	rig.moved(sha)
}

func (rig *silentRig) receiptOwed(sha string) {
	rig.t.Helper()
	rig.receipt(1, sha, contracts.GithubCheckRun, 99, "", 0)
	rig.exec(`update ci_receipt_debts set claimed_through = raw_seq, claimed_at = now()`)
}

func (rig *silentRig) settle() {
	rig.t.Helper()
	rig.exec(`update ci_receipt_debts set answered_through = raw_seq, claimed_at = 'infinity'`)
}

func (rig *silentRig) serves(serving bool) {
	rig.t.Helper()
	rig.exec(`update ci_lane_controls set serving = $1, backfill_completed_at = recorded_at`, serving)
}

func (rig *silentRig) requested(n int, sha string, revision uint64, created time.Time) contracts.CIReadRequest {
	owner, repo, _ := strings.Cut(testRepo, "/")
	return contracts.CIReadRequest{Head: contracts.CIHead{Owner: owner, Repo: repo, Number: strconv.Itoa(n), SHA: sha}, Revision: revision, Created: created}
}

func (rig *silentRig) pass(minute int) (questions [][]string) {
	rig.t.Helper()
	before := len(rig.questions)
	if read := rig.passAt(mins(minute), time.Minute); len(read) != 0 {
		rig.t.Errorf("the pass at %d minutes read %v, want questions about suites alone", minute, read)
	}
	return rig.questions[before:]
}

func (rig *silentRig) wantAsked(minute int, want ...string) {
	rig.t.Helper()
	got := slices.Concat(rig.pass(minute)...)
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		rig.t.Fatalf("the pass at %d minutes asks about %v, want %v\n%s", minute, got, want, rig.logs)
	}
}

func (rig *silentRig) fiveHundredDue(repo string, from int) {
	rig.t.Helper()
	rig.exec(`insert into pull_request_heads (repo, number, head_sha, state) select $1, g, lpad(to_hex(167772160 + g), 40, '0'), 'open' from generate_series($2::int, $2 + 499) g`, repo, from)
	rig.exec(`insert into ci_check_runs (check_run_id, repository_id, repo, head_sha, name, app_id, app_slug, check_suite_id, status, html_url, started_at, first_stored_at,
			first_delivery_at, last_delivery_at, last_message_at, stream_seq, stream_epoch, delivery)
		select g, $3, $1, lpad(to_hex(167772160 + g), 40, '0'), 'job', $4, 'app', g, 'in_progress', 'https://github.com/' || $1 || '/runs/' || g, $5, $5, $5, $5, $5, g, 1, 'd' || g
		from generate_series($2::int, $2 + 499) g`, repo, from, testRepoID, testApp, mins(0))
	rig.exec(`insert into ci_head_evidence (repo, head_sha, generation) select $1, lpad(to_hex(167772160 + g), 40, '0'), 1 from generate_series($2::int, $2 + 499) g`, repo, from)
	rig.exec(`insert into ci_silent_commits (repo, head_sha, message_at, counts_from, held, generation, judged_through, first_asked_at, asked_at)
		select $1, lpad(to_hex(167772160 + g), 40, '0'), $3, $3, true, 1, $4, $4, $4 from generate_series($2::int, $2 + 299) g`, repo, from, mins(0), mins(10))
}

type storedSilence struct {
	silentRow
	through time.Time
}

func (rig *silentRig) row(sha string) *storedSilence {
	rig.t.Helper()
	rows, err := collect(rig.t.Context(), rig.pool, `select r.repo, r.head_sha, `+silentRowColumns+`, r.judged_through from ci_silent_commits r where r.head_sha = $1`,
		func(r *storedSilence) []any {
			return slices.Concat([]any{&r.ref.Repo, &r.ref.SHA}, r.columns(), []any{&r.through})
		}, sha)
	if err != nil {
		rig.t.Fatal(err)
	}
	if len(rows) == 0 {
		return nil
	}
	return &rows[0]
}

func (rig *silentRig) judgedLast() int {
	rig.t.Helper()
	lines := strings.Split(strings.TrimSpace(rig.logs.Lines("dispatch ci repair: silent commits")), "\n")
	var line struct{ Judged int }
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &line); err != nil {
		rig.t.Fatalf("the last line about the silent commits: %v: %q", err, lines[len(lines)-1])
	}
	return line.Judged
}

func (rig *silentRig) named(sha string) int {
	return strings.Count(rig.logs.Lines("a silent commit is still held"), sha)
}

// A commit whose CI messages stopped, and that the record or the listener holds open, is asked about with up
// to 49 others in one GraphQL query, and nothing of it is read while GitHub calls a run of it running. The
// first question comes ten minutes after the newest message or answer, and the next ones at distances that
// double from there, up to six hours, for a day. Controls: need 9 in the view; an answer decided on its
// first page; the wait of a commit that the recovery owes counts as a question; the judging leaves out a
// check run whose job is open, or a present head that is also a former one; the newest message alone starts
// the ten minutes; a row ends after 24 hours at any commit; a pass writes its own time into the rows of a
// part of the silent commits; the search does not see a rise of the generation; the listener's request does
// not count; the silence counts up to the present time.
func TestOneQuestionAsksAboutFiftySilentCommits(t *testing.T) {
	t.Parallel()
	row := func(name string, run func(t *testing.T, rig *silentRig)) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			run(t, newSilentRig(t))
		})
	}

	row("120 commits whose runs go on", func(t *testing.T, rig *silentRig) {
		for n := range 120 {
			rig.goesOn(2000+n, rig.head(2000+n), "", mins(0))
		}
		for _, pass := range []struct{ minute, commits int }{{9, 0}, {10, 120}, {19, 0}, {20, 120}, {39, 0}, {40, 120}, {79, 0}, {80, 120}} {
			var sizes []int
			for _, question := range rig.pass(pass.minute) {
				sizes = append(sizes, len(question))
			}
			if want := map[int][]int{120: {50, 50, 20}}[pass.commits]; !slices.Equal(sizes, want) {
				t.Errorf("the pass at %d minutes sends questions about %v commits, want %v", pass.minute, sizes, want)
			}
		}
	})
	row("a run that goes on in silence for two hours", func(t *testing.T, rig *silentRig) {
		sha := rig.head(2001)
		rig.goesOn(2001, sha, "", mins(0))
		for minute := 5; minute <= 120; minute += 5 {
			if slices.Contains([]int{10, 20, 40, 80}, minute) {
				rig.wantAsked(minute, sha)
			} else {
				rig.wantAsked(minute)
			}
		}
	})
	row("a query that fails is halved", func(t *testing.T, rig *silentRig) {
		var all []string
		for n := range 50 {
			all = append(all, rig.head(2000+n))
			rig.goesOn(2000+n, all[n], "", mins(0))
		}
		rig.refuse = func(shas []string) bool { return len(shas) == 50 }
		if got := rig.pass(10); len(got) != 3 || len(got[1]) != 25 || len(got[2]) != 25 {
			t.Fatalf("after a 502 for 50 commits the pass asks %v, want two halves", got)
		}
		rig.wantAsked(19)
		if got := rig.pass(20); len(slices.Concat(got...)) != 100 {
			t.Errorf("the next pass asks %v, want about each commit again", got)
		}
	})
	row("a commit whose query fails alone", func(t *testing.T, rig *silentRig) {
		first, bad, last := rig.head(2001), rig.head(2002), rig.head(2003)
		for n, sha := range []string{first, bad, last} {
			rig.goesOn(2001+n, sha, "", mins(0))
		}
		rig.refuse = func(shas []string) bool { return slices.Contains(shas, bad) }
		want := [][]string{{first, bad, last}, {first, bad}, {first}, {bad}, {last}}
		if got := rig.pass(10); !slices.EqualFunc(got, want, slices.Equal) {
			t.Fatalf("the pass asks %v, want %v", got, want)
		}
		if lines := rig.logs.Lines("GitHub did not answer for a commit's suites"); strings.Count(lines, bad) != 1 || strings.Contains(lines, first) {
			t.Errorf("the pass logged %q, want one line about the commit whose query failed", lines)
		}
		rig.wantAsked(19)
		rig.refuse = func([]string) bool { return false }
		rig.wantAsked(20, first, bad, last)
	})
	row("a commit with 101 suites whose last one runs", func(t *testing.T, rig *silentRig) {
		sha := rig.head(2001)
		rig.goesOn(2001, sha, "", mins(0))
		for n := range 100 {
			rig.suites[sha] = append(rig.suites[sha], gitHubSuite{id: int64(n + 1), app: testApp, status: suiteCompleted, at: mins(5)})
		}
		rig.suites[sha] = append(rig.suites[sha], gitHubSuite{id: 101, app: testApp, status: "IN_PROGRESS", at: mins(5)})
		rig.wantAsked(10, sha, sha)
		if stored := rig.row(sha); stored.ended != nil {
			t.Errorf("the commit's runs count as ended at %v, want them to go on", stored.ended)
		}
		rig.wantAsked(20, sha, sha)
	})
	row("a queued suite of another App", func(t *testing.T, rig *silentRig) {
		empty, held := rig.head(2001), rig.head(2002)
		rig.goesOn(2001, empty, "", mins(0))
		rig.goesOn(2002, held, "", mins(0))
		rig.openRun(777, 7770, held, otherApp, mins(0))
		for n, sha := range []string{empty, held} {
			rig.suites[sha] = []gitHubSuite{{id: int64(2001+n) * 10, app: testApp, status: suiteCompleted, at: mins(9)}, {id: 7770, app: otherApp, status: "QUEUED", at: mins(0)}}
		}
		rig.wantAsked(10, empty, held)
		if stored := rig.row(empty); stored.ended == nil {
			t.Error("a suite of another App that holds no run keeps the commit waiting")
		}
		if stored := rig.row(held); stored.ended != nil {
			t.Error("the commit's runs count as ended while the record holds one of the queued suite's as not ended")
		}
	})
	row("a commit that waits for the recovery", func(t *testing.T, rig *silentRig) {
		sha := rig.head(2001)
		rig.goesOn(2001, sha, "", mins(0))
		rig.receiptOwed(sha)
		for minute := 10; minute <= 360; minute += 50 {
			rig.wantAsked(minute)
		}
		rig.settle()
		rig.wantAsked(365, sha)
	})
	row("a whole commit is judged once for each message", func(t *testing.T, rig *silentRig) {
		rig.serves(true)
		sha, bare := rig.head(2001), rig.head(2002)
		rig.ended(2001, sha, "", mins(0))
		judged := func(minute, want int) {
			t.Helper()
			rig.wantAsked(minute)
			if got := rig.judgedLast(); got != want {
				t.Errorf("the pass at %d minutes judges %d commits, want %d", minute, got, want)
			}
		}
		judged(10, 1)
		judged(15, 0)
		rig.exec(`update ci_check_runs set last_delivery_at = $1, last_message_at = $1 where head_sha = $2`, mins(20), sha)
		rig.moved(sha)
		rig.wantAsked(30)
		if stored := rig.row(sha); !stored.counts.Equal(mins(20)) {
			t.Errorf("after a new message the commit counts from %v, want %v", stored.counts, mins(20))
		}
		rig.requests = []contracts.CIReadRequest{rig.requested(2001, sha, 5, mins(0)), rig.requested(2002, bare, 6, mins(0))}
		rig.wantAsked(35, sha, bare)
		rig.requests = []contracts.CIReadRequest{rig.requested(2001, sha, 7, mins(36)), rig.requested(2002, bare, 8, mins(36))}
		rig.wantAsked(40)
		if held, none := rig.row(sha), rig.row(bare); !held.counts.Equal(mins(20)) || !none.counts.Equal(mins(35)) {
			t.Errorf("with new revisions of their requests the commits count from %v and %v, want %v and %v", held.counts, none.counts, mins(20), mins(35))
		}
	})
	row("the end of a merge group's job is lost in both messages", func(t *testing.T, rig *silentRig) {
		sha, at := headSHA(2001), mins(0)
		rig.ended(2001, sha, "merge_group", at)
		rig.openRun(20019, 20010, sha, testApp, at)
		rig.job(20019, 20012, 1, sha, "in_progress", at)
		rig.wantAsked(10, sha)
	})
	row("a present head that is a former one, and a head that the listener alone knows", func(t *testing.T, rig *silentRig) {
		rig.serves(true)
		present, missed := rig.head(2001), headSHA(2002)
		rig.formerHead(testRepo, 2001, present)
		rig.goesOn(2001, present, "", mins(0))
		rig.exec(`insert into pull_request_heads (repo, number, head_sha, state, event_at) values ($1, 2002, $2, 'open', $3)`, testRepo, headSHA(1999), mins(-60))
		rig.goesOn(2002, missed, "", mins(0))
		rig.wantAsked(10, present)
		rig.requests = []contracts.CIReadRequest{rig.requested(2002, missed, 1, mins(-30))}
		rig.wantAsked(15, missed)
	})
	row("only answers stored the commit", func(t *testing.T, rig *silentRig) {
		group, old := headSHA(2001), headSHA(2002)
		rig.answered(11, group, "merge_group", mins(0))
		rig.ended(2002, old, "merge_group", mins(-4000))
		rig.answered(12, old, "merge_group", mins(0))
		rig.wantAsked(9)
		rig.wantAsked(10, group, old)
	})
	row("an answer 40 hours after the last message", func(t *testing.T, rig *silentRig) {
		sha := rig.head(2001)
		rig.ended(2001, sha, "", mins(0))
		rig.ended(2002, rig.head(2002), "", mins(1400))
		rig.receiptOwed(sha)
		for _, minute := range []int{10, 1500, 2300} {
			rig.wantAsked(minute)
		}
		rig.exec(`update ci_check_runs set status = 'in_progress', conclusion = '', completed_at = null, read_at = $1, read_status = 200 where head_sha = $2`, mins(2400), sha)
		rig.exec(`update ci_workflow_runs set status = 'in_progress', conclusion = '', read_at = $1, read_status = 200 where head_sha = $2`, mins(2400), sha)
		rig.exec(`update ci_check_suites set status = 'in_progress', conclusion = '', read_at = $1, read_status = 200 where head_sha = $2`, mins(2400), sha)
		rig.moved(sha)
		rig.settle()
		rig.wantAsked(2405, sha)
	})
	row("a day of questions, and 30 hours of the recovery", func(t *testing.T, rig *silentRig) {
		running, waiting := rig.head(2001), rig.head(2002)
		rig.goesOn(2001, running, "", mins(0))
		rig.goesOn(2002, waiting, "", mins(0))
		rig.receiptOwed(waiting)
		for _, minute := range []int{10, 20, 40, 80, 160, 320, 640, 1000, 1360} {
			rig.wantAsked(minute, running)
		}
		if got := rig.named(running) + rig.named(waiting); got != 0 {
			t.Fatalf("%d lines name a commit before a day has passed", got)
		}
		for _, minute := range []int{1455, 1725, 1795} {
			rig.wantAsked(minute)
		}
		for _, sha := range []string{running, waiting} {
			if got := rig.named(sha); got != 1 {
				t.Errorf("%d lines name %s after a day, want one:\n%s", got, sha, rig.logs)
			}
		}
		if rig.row(running) != nil {
			t.Error("the row of the commit that was asked about for a day is still there")
		}
		rig.settle()
		rig.wantAsked(1805, waiting)
	})
	row("26 hours without a pass", func(t *testing.T, rig *silentRig) {
		rig.goesOn(2000, rig.head(2000), "", mins(-10))
		rig.wantAsked(0, headSHA(2000))
		var fell []string
		for n := 1; n <= 5; n++ {
			fell = append(fell, rig.head(2000+n))
			rig.goesOn(2000+n, fell[n-1], "", mins(20*n))
		}
		rig.step.silentGroup, rig.step.judgingLasts = 2, time.Nanosecond
		rig.wantAsked(1560, fell[:2]...)
		rig.wantAsked(1565, fell[2:4]...)
		rig.wantAsked(1569, fell[4])
	})
	row("a full backfill into an empty record, and no time for a second group", func(t *testing.T, rig *silentRig) {
		var filled []string
		for n := range 5 {
			filled = append(filled, rig.head(2001+n))
			rig.answered(int64(11+n), filled[n], "", mins(0))
		}
		rig.step.silentGroup, rig.step.judgingLasts = 2, time.Nanosecond
		rig.wantAsked(10, filled[:2]...)
		rig.wantAsked(13, filled[2:4]...)
		rig.wantAsked(16, filled[4])
	})
	row("an answer after the commit was judged whole", func(t *testing.T, rig *silentRig) {
		sha := rig.head(2001)
		rig.ended(2001, sha, "", mins(0))
		rig.wantAsked(10)
		rig.answered(11, sha, "", mins(60))
		rig.wantAsked(61, sha)
	})
	row("a request for a commit whose last message is two days old", func(t *testing.T, rig *silentRig) {
		rig.serves(true)
		sha := rig.head(2001)
		rig.ended(2001, sha, "", mins(-2880))
		rig.requests = []contracts.CIReadRequest{rig.requested(2001, sha, 1, mins(-5))}
		rig.wantAsked(0, sha)
	})
	row("500 commits are due, 200 of them never asked", func(t *testing.T, rig *silentRig) {
		rig.fiveHundredDue(testRepo, 3000)
		asked := slices.Concat(rig.pass(60)...)
		never := 0
		for n := 3300; n < 3500; n++ {
			if slices.Contains(asked, headSHA(n)) {
				never++
			}
		}
		if len(asked) != 400 || never != 200 {
			t.Errorf("the pass asks about %d commits, %d of them never asked before, want 400 with all 200", len(asked), never)
		}
	})
	row("500 commits are due in each of two installations", func(t *testing.T, rig *silentRig) {
		rig.fiveHundredDue(testRepo, 3000)
		rig.fiveHundredDue(secondInstallationsRepo, 4000)
		queries, commits := map[bool]int{}, map[bool]int{}
		for _, asked := range rig.pass(60) {
			second := asked[0] >= headSHA(4000)
			queries[second]++
			commits[second] += len(asked)
		}
		if queries[false] != 8 || queries[true] != 8 || commits[false] != 400 || commits[true] != 400 {
			t.Errorf("the pass sends %d and %d queries about %d and %d commits, want 8 queries about 400 commits for each installation",
				queries[false], queries[true], commits[false], commits[true])
		}
	})
	row("a suite that ended a minute ago", func(t *testing.T, rig *silentRig) {
		sha := rig.head(2001)
		rig.goesOn(2001, sha, "", mins(0))
		rig.suites[sha] = []gitHubSuite{{id: 20010, app: testApp, status: suiteCompleted, at: mins(9)}}
		rig.wantAsked(10, sha)
		if stored := rig.row(sha); stored.ended == nil || !stored.ended.Equal(mins(11)) {
			t.Errorf("the whole read is due at %v, want two minutes after the suite's end at %v", stored.ended, mins(9))
		}
		rig.showsCommit(sha, gitHubRun{id: 20012, suite: 20010, app: testApp, attempt: 1, status: "completed", checks: []gitHubCheck{{20011, "completed", 1}}})
		if read := rig.passAt(mins(12), time.Minute); !slices.Equal(read, threeListReads(sha)) {
			t.Errorf("the next pass reads %v, want the whole commit", read)
		}
	})
	row("the listener's request", func(t *testing.T, rig *silentRig) {
		first, second, third := rig.head(2001), rig.head(2002), rig.head(2003)
		for n, sha := range []string{first, second, third} {
			rig.ended(2001+n, sha, "", mins(0))
		}
		rig.requests = []contracts.CIReadRequest{rig.requested(2001, first, 1, mins(1))}
		rig.wantAsked(10)
		rig.wantAsked(15)
		rig.serves(true)
		rig.wantAsked(18, first)
		rig.requests = append(rig.requests, rig.requested(2002, second, 2, mins(19)))
		rig.wantAsked(20, second)
		rig.requests, rig.listFails = append(rig.requests, rig.requested(2003, third, 3, mins(21))), true
		rig.wantAsked(22)
		rig.listFails = false
		rig.wantAsked(24, third)
	})
	row("an intake that is 15 minutes behind", func(t *testing.T, rig *silentRig) {
		sha := rig.head(2001)
		rig.goesOn(2001, sha, "", mins(0))
		if _, err := rig.js.Publish(cievidence.CopiesSubjectPrefix+"octo-org.octo-repo.check_run.completed", []byte("waits")); err != nil {
			t.Fatal(err)
		}
		rig.position(0, mins(5), mins(20))
		rig.wantAsked(20)
		rig.position(0, mins(11), mins(26))
		rig.wantAsked(26, sha)
	})
	row("an error for one commit of 50", func(t *testing.T, rig *silentRig) {
		var all []string
		for n := range 50 {
			all = append(all, rig.head(2000+n))
			rig.goesOn(2000+n, all[n], "", mins(0))
			rig.suites[all[n]] = []gitHubSuite{{id: int64(2000+n) * 10, app: testApp, status: suiteCompleted, at: mins(9)}}
		}
		rig.failed = all[7]
		if got := rig.pass(10); len(got) != 1 {
			t.Fatalf("the pass sends %d questions, want one", len(got))
		}
		for _, sha := range all {
			stored := rig.row(sha)
			if stored.asked == nil || !stored.asked.Equal(mins(10)) || (stored.ended == nil) != (sha == rig.failed) {
				t.Errorf("the commit %s was asked at %v and ended at %v, want an answer for each but %s", sha, stored.asked, stored.ended, rig.failed)
			}
		}
	})
	for _, limit := range []struct {
		name string
		used int
		fail bool
	}{{"an unknown GraphQL limit", 1, true}, {"a GraphQL limit that is used up to the stop", 6875, false}} {
		row(limit.name, func(t *testing.T, rig *silentRig) {
			sha := rig.head(2001)
			rig.goesOn(2001, sha, "", mins(0))
			rig.step.CountRetryPace, rig.step.CountRetryFor = time.Millisecond, 5*time.Millisecond
			rig.graphQLUsed, rig.limitsFail = limit.used, limit.fail
			rig.wantAsked(10)
			rig.wantAsked(15)
			if limit.fail {
				rig.limitsFail = false
				rig.wantAsked(18, sha)
			}
		})
	}
}

type aroundStatement struct {
	text          string
	before, after func()
}

type inStatement struct{}

func (a *aroundStatement) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !strings.Contains(data.SQL, a.text) {
		return ctx
	}
	a.before()
	return context.WithValue(ctx, inStatement{}, true)
}

func (a *aroundStatement) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if ctx.Value(inStatement{}) != nil {
		a.after()
	}
}

func TestTheSearchForSilentCommitsHasALimitOfItsOwn(t *testing.T) {
	t.Parallel()
	const lock, search = `lock table ci_silent_commits in access exclusive mode`, `order by 3, 1, 2`
	t.Run("it takes longer than the statements of the role may", func(t *testing.T) {
		t.Parallel()
		rig := newSilentRig(t)
		sha := rig.head(2001)
		rig.goesOn(2001, sha, "", mins(0))
		rig.step.Pool = storetest.Traced(t, rig.pool, &aroundStatement{text: search, after: func() {}, before: func() {
			time.AfterFunc(3*time.Second, rig.lock(lock))
		}}, map[string]string{"statement_timeout": "2s"})
		if asked := rig.pass(20); !slices.EqualFunc(asked, [][]string{{sha}}, slices.Equal) {
			t.Errorf("the pass asked about %v, want the commit of the long search\n%s", asked, rig.logs)
		}
	})
	for _, out := range []struct {
		name      string
		at        int
		asksFirst bool
	}{{"it runs out", 23, true}, {"it runs out more than a day after the pass before", 1580, false}} {
		t.Run(out.name, func(t *testing.T) {
			t.Parallel()
			rig := newSilentRig(t)
			first, second := rig.head(2001), rig.head(2002)
			rig.goesOn(2001, first, "", mins(0))
			rig.pass(11)
			rig.goesOn(2002, second, "", mins(12))
			release := func() {}
			pool := rig.step.Pool
			rig.step.Pool = storetest.Traced(t, rig.pool, &aroundStatement{text: search, before: func() { release = rig.lock(lock) }, after: func() { release() }}, nil)
			rig.step.searchLasts = 500 * time.Millisecond
			var want [][]string
			if out.asksFirst {
				want = [][]string{{first}}
			}
			if asked := rig.pass(out.at); !slices.EqualFunc(asked, want, slices.Equal) {
				t.Errorf("the pass without a search asked about %v, want %v\n%s", asked, want, rig.logs)
			}
			if got := warnings(rig.logs, "the search for silent commits ran out of time"); got != 1 {
				t.Errorf("%d lines name the search, want one\n%s", got, rig.logs)
			}
			if lines := rig.logs.Lines(`"level":"ERROR"`); lines != "" {
				t.Errorf("the pass logged a failure:\n%s", lines)
			}
			rig.step.Pool, rig.step.searchLasts = pool, 0
			if asked := rig.pass(out.at + 5); !slices.EqualFunc(asked, [][]string{{second}}, slices.Equal) {
				t.Errorf("the next pass asked about %v, want the commit that the search did not find\n%s", asked, rig.logs)
			}
		})
	}
	t.Run("it runs out while a lost object is owed", func(t *testing.T) {
		t.Parallel()
		const lost, between, whole = 3001, 6 * time.Second, 14 * time.Second
		rig := newSilentRig(t)
		sha := rig.head(2001)
		rig.loseCopies(2)
		rig.receipt(1, sha, contracts.GithubCheckRun, lost, "", 0)
		rig.set(runRead(lost), needAnswer{status: http.StatusOK, body: runJSON(lost, 300, testApp, sha, "completed", "success", mins(15))})
		release := func() {}
		rig.step.Pool = storetest.Traced(t, rig.pool, &aroundStatement{text: search, before: func() { release = rig.lock(lock) }, after: func() {
			release()
			time.AfterFunc(between, rig.lock(`lock table ci_repair_outbox in access exclusive mode`))
		}}, nil)
		rig.step.searchLasts = 500 * time.Millisecond
		if read := rig.passAt(mins(20), whole); !slices.Contains(read, runRead(lost)) {
			t.Errorf("after a search that ran out the pass read %v, want the lost object\n%s", read, rig.logs)
		}
		if got := warnings(rig.logs, "the search for silent commits ran out of time"); got != 1 {
			t.Errorf("%d lines name the search, want one\n%s", got, rig.logs)
		}
	})
}

func (rig *silentRig) storesAnswers(n int) {
	rig.t.Helper()
	rig.storedAnswer("stored-0", headSHA(2001))
	rig.exec(`insert into ci_repair_outbox select o.* from generate_series(1, $1::int) g, ci_repair_outbox s,
		jsonb_populate_record(s, jsonb_build_object('message_id', 'stored-' || g)) o`, n-1)
}

func (rig *silentRig) answersLeft() (left int) {
	rig.t.Helper()
	if err := rig.pool.QueryRow(rig.t.Context(), `select count(*) from ci_repair_outbox where published_at is null`).Scan(&left); err != nil {
		rig.t.Fatal(err)
	}
	return left
}

// The stored answers get a quarter of what is left of the pass when their turn comes, however long the search before
// them took. Control: the quarter counts from the start of the pass.
func TestALongSearchLeavesTheStoredAnswersTheirQuarter(t *testing.T) {
	t.Parallel()
	rig := newSilentRig(t)
	rig.storesAnswers(2*outboxAnswersPerCheck + 1)
	rig.step.Pool = storetest.Traced(t, rig.pool, &aroundStatement{text: `order by 3, 1, 2`, before: func() { time.Sleep(6 * time.Second) }, after: func() {}}, nil)
	rig.passAt(mins(20), 20*time.Second)
	if left := rig.answersLeft(); left != 0 {
		t.Errorf("after a search that took more than a quarter of the pass %d stored answers still wait, want none", left)
	}
}

// Control: the pass ends after the first portion.
func TestAPassPublishesEveryPortionOfTheStoredAnswers(t *testing.T) {
	t.Parallel()
	rig := newSilentRig(t)
	rig.storesAnswers(outboxAnswersPerPortion + 200)
	rig.passAt(mins(20), 5*time.Minute)
	if left := rig.answersLeft(); left != 0 {
		t.Errorf("after a pass with time for all %d stored answers still wait, want both portions published", left)
	}
}
