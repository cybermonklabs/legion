package cievents

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const noStatusHeld = "no status"

var (
	queryField    = regexp.MustCompile(`(?:(\w+):)?(repository|object|context)\(([^)]*)\)`)
	queryArgument = regexp.MustCompile(`(\w+):\$(\w+)`)
)

type askedStatus struct {
	repo, sha, context string
	path               [3]string
}

func askedStatuses(t *testing.T, body []byte) []askedStatus {
	t.Helper()
	var request struct {
		Query     string            `json:"query"`
		Variables map[string]string `json:"variables"`
	}
	if err := json.Unmarshal(body, &request); err != nil {
		t.Errorf("decode a GraphQL query: %v", err)
	}
	var asked []askedStatus
	var at askedStatus
	for _, field := range queryField.FindAllStringSubmatch(request.Query, -1) {
		of := map[string]string{}
		for _, argument := range queryArgument.FindAllStringSubmatch(field[3], -1) {
			of[argument[1]] = request.Variables[argument[2]]
		}
		key := field[1]
		if key == "" {
			key = field[2]
		}
		switch field[2] {
		case "repository":
			at.repo, at.path[0] = of["owner"]+"/"+of["name"], key
		case "object":
			at.sha, at.path[1] = of["oid"], key
		case "context":
			at.context, at.path[2] = of["name"], key
			asked = append(asked, at)
		}
	}
	if len(asked) == 0 {
		t.Errorf("a GraphQL query asks for no status context: %s", request.Query)
		asked = []askedStatus{{}}
	}
	return asked
}

func statusesAnswer(asked []askedStatus, refused func(askedStatus) string) []byte {
	return statusesAnswerOf(asked, func(of askedStatus) (any, string) {
		return map[string]any{"context": of.context, "state": "SUCCESS", "description": of.repo + " " + of.sha,
			"targetUrl": "https://ci.example/1", "createdAt": "2026-12-19T10:00:00Z"}, refused(of)
	})
}

func statusesAnswerOf(asked []askedStatus, statusOf func(askedStatus) (status any, refused string)) []byte {
	data := map[string]any{"rateLimit": map[string]any{"cost": 1}}
	var errors []any
	child := func(of map[string]any, key string) map[string]any {
		if of[key] == nil {
			of[key] = map[string]any{}
		}
		return of[key].(map[string]any)
	}
	for _, of := range asked {
		status := child(child(child(data, of.path[0]), of.path[1]), "status")
		switch held, reason := statusOf(of); reason {
		case "":
			status[of.path[2]] = held
		case noStatusHeld:
			status[of.path[2]] = nil
		default:
			status[of.path[2]] = nil
			errors = append(errors, map[string]any{"type": reason, "message": "something went wrong",
				"path": []string{of.path[0], of.path[1], "status", of.path[2]}})
		}
	}
	answer := map[string]any{"data": data}
	if errors != nil {
		answer["errors"] = errors
	}
	body, err := json.Marshal(answer)
	if err != nil {
		panic(err)
	}
	return body
}

func (rig *budgetRig) setGitHub(change func(*budgetGitHub)) {
	rig.github.mu.Lock()
	defer rig.github.mu.Unlock()
	change(rig.github)
}

func (rig *budgetRig) queries() [][]string {
	rig.github.mu.Lock()
	defer rig.github.mu.Unlock()
	return slices.Clone(rig.github.queried)
}

func (rig *budgetRig) applied() int {
	t := rig.t
	t.Helper()
	last, answers := answersAfter(t, rig.jetStream(), rig.appliedThrough)
	rig.appliedThrough = last
	for _, msg := range answers {
		applied := applyEach(t, rig.pool, msg)
		tx, err := rig.pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if err := finishReceipt(t.Context(), tx, msg, []Applied{applied}); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	return rig.count(`select count(*) from ci_receipt_debts d where answered_through >= raw_seq and (kind <> 'status' or exists (
		select 1 from ci_commit_statuses c where c.repo = d.repo and c.head_sha = d.head_sha and c.context = d.context
			and c.description = d.repo || ' ' || d.head_sha))`)
}

func (rig *budgetRig) count(query string, arguments ...any) (n int) {
	rig.t.Helper()
	if err := rig.pool.QueryRow(rig.t.Context(), query, arguments...).Scan(&n); err != nil {
		rig.t.Fatal(err)
	}
	return n
}

func (rig *budgetRig) openClaims() int {
	rig.t.Helper()
	return rig.count(`select count(*) from ci_receipt_debts where claimed_through > answered_through and claimed_at < 'infinity'`)
}

func (rig *budgetRig) newProcess(a *budgetAccount) {
	rig.t.Helper()
	rig.startProcess()
	rig.seen(a)
	rig.step.ReadPace = time.Millisecond
}

func claimsAtTheStop(t *testing.T, pool *store.Pool) (putBack func()) {
	exec := func(statement string) {
		if _, err := pool.Exec(t.Context(), statement); err != nil {
			t.Errorf("%s: %v", statement, err)
		}
	}
	exec(`create table claims_at_the_stop as select * from ci_receipt_debts`)
	return func() {
		exec(`delete from ci_receipt_debts`)
		exec(`insert into ci_receipt_debts select * from claims_at_the_stop`)
	}
}

func (rig *budgetRig) cutPassAt(id string, stops bool) []string {
	rig.t.Helper()
	ctx, cancel := context.WithCancel(rig.t.Context())
	defer cancel()
	putBack := func() {}
	rig.setGitHub(func(g *budgetGitHub) {
		g.cutAt = func(at string) bool {
			if at == id {
				if stops {
					putBack = claimsAtTheStop(rig.t, rig.pool)
				}
				cancel()
			}
			return at == id
		}
	})
	read := rig.pass(ctx)
	putBack()
	if ctx.Err() == nil {
		rig.t.Fatalf("no request of the pass asked first for %s", id)
	}
	rig.setGitHub(func(g *budgetGitHub) { g.cutAt = nil })
	return read
}

func budgetIDs(from, n int) []string {
	ids := make([]string, n)
	for i := range ids {
		ids[i] = strconv.Itoa(70000 + from + i)
	}
	return ids
}

func everyStatus(int) bool { return true }

func ofTwoRepositories(n int) (repo, sha string) {
	return []string{"acme/app", "acme/tools"}[n%2], headSHA(n % 14)
}

func newBatchRig(t *testing.T, objects int, isStatus func(n int) bool, cuts []int, placeOf func(n int) (repo, sha string)) (*budgetRig, *budgetAccount) {
	t.Helper()
	acme := &budgetAccount{name: "acme", id: 101, objects: objects, isStatus: isStatus, placeOf: placeOf, used: 1,
		reset: time.Now().Add(50 * time.Minute).Truncate(time.Second)}
	rig := newBudgetRig(t, budgetSetup{cuts: cuts}, acme)
	if placeOf != nil {
		if _, err := rig.client.RepositoryToken(t.Context(), "acme", "tools"); err != nil {
			t.Fatal(err)
		}
	}
	rig.seen(acme)
	rig.step.ReadPace = time.Millisecond
	return rig, acme
}

// The commit statuses that a pass owes go to GitHub 20 to a query, each query in one of the pass's
// hundred places, and each status keeps its own claim and its own answer.
//
//   - A hundred statuses of two repositories take 5 queries and 5 places, and each of them is applied
//     with the answer of its own repository and commit. Over eight ranges they take at most 13, because
//     no query spans two ranges, and so do 50 statuses that take turns with 50 REST objects.
//   - The first query fails where more is owed than can go alone. Its 20 statuses and the next ones go
//     alone, no further query asks for several, and the pass sends its hundred, the failed one among
//     them. What is left is owed, and no claim holds it.
//   - 13 statuses wait for a full query while 99 REST objects behind them take the other places. All 112
//     are read before the pass ends.
//   - 100 statuses that GitHub always answers with nothing stand before others: the next pass reads the
//     others, and asks for none of the 100. A status that GitHub answers with an error waits like them,
//     and is asked again once its claim lapsed.
//   - A deploy cuts the pass while a query is on its way, or the process stops there and gives no claim
//     back. The next pass applies all hundred, with no wait for a claim, also with 10,000 other answers of
//     the repository in the stream.
//   - The release before read an object, and GitHub answered with a 404. Once the lease of that claim is
//     over, the object is read one more time and then never again.
//   - Every query fails. 65 minutes hold at most 621 points, also over a new process. Four passes send
//     single reads. The fifth sends one query, and leaves the rest owed with no claim on it.
//
// The controls, each of which fails a case: each status goes alone; a failed query drops its statuses;
// further queries for several go out after a failure; the claims are written as those of a single read;
// they stay one lease back after an answer without the status; the passes with single reads are not
// counted.
func TestStatusesOfAPassGoInBatches(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		objects  int
		isStatus func(n int) bool
		cuts     []int
		placeOf  func(n int) (repo, sha string)
		queries  int
	}{
		{name: "a hundred statuses of two repositories", objects: 100, isStatus: everyStatus, placeOf: ofTwoRepositories, queries: 5},
		{name: "a hundred statuses over eight ranges", objects: 100, isStatus: everyStatus,
			cuts: []int{12, 25, 37, 50, 62, 75, 87}, queries: 8},
		{name: "fifty statuses that take turns with fifty REST objects", objects: 100, isStatus: func(n int) bool { return n%2 == 0 }, queries: 3},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig, acme := newBatchRig(t, row.objects, row.isStatus, row.cuts, row.placeOf)
			rig.pass(t.Context())
			got := rig.github.taken()[acme.name]
			if got.queries != row.queries || requests(got) != got.queries+got.reads {
				t.Errorf("the pass sent %+v, want %d queries, each in one place", got, row.queries)
			}
			if applied := rig.applied(); applied != row.objects || rig.openClaims() != 0 {
				t.Errorf("%d of %d objects are applied and %d claims are open, want all applied and none open", applied, row.objects, rig.openClaims())
			}
		})
	}
	t.Run("the first query fails", func(t *testing.T) {
		t.Parallel()
		rig, acme := newBatchRig(t, 250, everyStatus, nil, nil)
		rig.setGitHub(func(g *budgetGitHub) {
			g.failQuery = func([]string) bool { return len(g.queried) == 1 }
		})
		rig.pass(t.Context())
		queries := rig.queries()
		if got := rig.github.taken()[acme.name]; requests(got) != CIRepairReadsPerPass || len(queries) != CIRepairReadsPerPass {
			t.Fatalf("the pass sent %+v, want %d queries, the failed one among them", got, CIRepairReadsPerPass)
		}
		if !slices.Equal(queries[0], budgetIDs(0, statusesPerQuery)) {
			t.Errorf("the first query asked for %v, want the oldest %d", queries[0], statusesPerQuery)
		}
		for i, alone := range queries[1:] {
			if want := budgetIDs(i, 1); !slices.Equal(alone, want) {
				t.Fatalf("query %d asked for %v, want %v alone", i+2, alone, want)
			}
		}
		if applied, owed := rig.applied(), rig.owed(acme.name, 0); applied != 99 || owed != 151 || rig.openClaims() != 0 {
			t.Errorf("%d statuses are applied, %d are owed and %d claims are open, want 99, 151 and none", applied, owed, rig.openClaims())
		}
		if place := rig.place(); !place.before(100) {
			t.Errorf("the stored place is %+v, want it before the first status that is left", place)
		}
	})
	t.Run("thirteen statuses before ninety-nine REST objects", func(t *testing.T) {
		t.Parallel()
		const objects = 13 + CIRepairReadsPerPass - 1
		rig, acme := newBatchRig(t, objects, func(n int) bool { return n < 13 }, nil, nil)
		rig.pass(t.Context())
		if got := rig.github.taken()[acme.name]; got.queries != 1 || got.reads != CIRepairReadsPerPass-1 {
			t.Errorf("the pass sent %+v, want one query and %d reads", got, CIRepairReadsPerPass-1)
		}
		if applied := rig.applied(); applied != objects {
			t.Errorf("%d of %d objects are applied after one pass", applied, objects)
		}
	})
	t.Run("a hundred statuses without an answer stand before others", func(t *testing.T) {
		t.Parallel()
		const objects, failing = 250, "70007"
		rig, acme := newBatchRig(t, objects, func(n int) bool { return n < 100 }, nil, nil)
		rig.setGitHub(func(g *budgetGitHub) {
			g.noStatus, g.statusError = map[string]bool{}, map[string]bool{failing: true}
			for _, id := range budgetIDs(0, 100) {
				g.noStatus[id] = id != failing
			}
		})
		if read := rig.pass(t.Context()); len(read) != 195 {
			t.Fatalf("the first pass read %d objects, want the 100 statuses in 5 queries and 95 others", len(read))
		}
		if read, want := rig.pass(t.Context()), budgetIDs(195, 55); !slices.Equal(read, want) {
			t.Errorf("the second pass read %v, want the %d objects that are left, %v", read, len(want), want)
		}
		if applied, open := rig.applied(), rig.openClaims(); applied != 150 || open != 100 {
			t.Errorf("%d objects are applied and %d claims are open, want 150 and the 100 without an answer", applied, open)
		}
		rig.setGitHub(func(g *budgetGitHub) { delete(g.statusError, failing) })
		if _, err := rig.pool.Exec(t.Context(), `update ci_receipt_debts set claimed_at = claimed_at - $1::bigint * interval '1 microsecond'
			where context = 'ci/' || $2`, CIRepairClaimLease.Microseconds(), failing); err != nil {
			t.Fatal(err)
		}
		if read := rig.pass(t.Context()); !slices.Equal(read, []string{failing}) {
			t.Errorf("once the claim of %s lapsed a pass read %v, want that status alone", failing, read)
		}
		if applied := rig.applied(); applied != 151 || rig.github.taken()[acme.name].queries != 6 {
			t.Errorf("%d objects are applied after %d queries, want 151 after 6", applied, rig.github.taken()[acme.name].queries)
		}
	})
	for _, c := range []struct {
		name   string
		stops  bool
		others int
	}{{"a deploy cuts the pass", false, 0}, {"the process stops", true, 0}, {"the process stops", true, 10000}} {
		t.Run(fmt.Sprintf("%s while a query is on its way, with %d other answers in the stream", c.name, c.others), func(t *testing.T) {
			t.Parallel()
			rig, acme := newBatchRig(t, 100, everyStatus, nil, nil)
			if read := rig.cutPassAt("70040", c.stops); !slices.Equal(read, budgetIDs(0, 60)) {
				t.Fatalf("the cut pass asked for %v, want the first 60 statuses", read)
			}
			rig.applied()
			rig.appliedThrough = storeOtherAnswers(t, rig.jetStream(), "acme/app", c.others)
			rig.newProcess(acme)
			if read := rig.pass(t.Context()); !slices.Equal(read, budgetIDs(40, 60)) {
				t.Errorf("the repeated pass asked for %v, want the 20 that were on their way and the 40 behind them", read)
			}
			if applied := rig.applied(); applied != 100 {
				t.Errorf("%d statuses are applied after the repeated pass, want all 100", applied)
			}
		})
	}
	t.Run("a claim of the release before with its 404 in the stream", func(t *testing.T) {
		t.Parallel()
		rig, _ := newLeaseRig(t, 1)
		rig.setGitHub(func(g *budgetGitHub) { g.deleted = map[string]bool{"70000": true} })
		rig.readAsThePreviousRelease()
		rig.wantOneMoreRead()
	})
	t.Run("every query fails", func(t *testing.T) {
		t.Parallel()
		const mostInAnHour, objects = 621, 500
		rig, acme := newBatchRig(t, objects, everyStatus, nil, nil)
		rig.setGitHub(func(g *budgetGitHub) { g.failQuery = func([]string) bool { return true } })
		for n := 1; n <= CIRepairPassesPerHour+1; n++ {
			want := []int{1, 0}
			if n <= passesWithStatusesAlone {
				want = []int{1, CIRepairReadsPerPass - 1}
			}
			if n > CIRepairPassesPerHour {
				want = []int{0, 0}
			}
			before := len(rig.queries())
			rig.pass(t.Context())
			got := []int{0, 0}
			for _, asked := range rig.queries()[before:] {
				got[min(len(asked), 2)%2]++
			}
			if !slices.Equal(got, want) {
				t.Fatalf("pass %d sent %d queries for several statuses and %d for one, want %v", n, got[0], got[1], want)
			}
			if n == 2 || n == passesWithStatusesAlone {
				rig.newProcess(acme)
			}
		}
		if points := len(rig.queries()); points > mostInAnHour {
			t.Errorf("65 minutes took %d points, want at most %d", points, mostInAnHour)
		}
		alone := passesWithStatusesAlone * (CIRepairReadsPerPass - 1)
		if owed, open := rig.owed(acme.name, 0), rig.openClaims(); owed != objects-alone || open != alone {
			t.Errorf("%d statuses are owed with no claim and %d claims are open, want %d and %d", owed, open, objects-alone, alone)
		}
		if place := rig.place(); !place.before(int64(alone) + 1) {
			t.Errorf("the stored place is %+v, want it before the first status that is left", place)
		}
	})
}

// A query for several statuses asks each of them at its own commit of its own repository, and gives
// each its own answer, in the order in which they were asked. The same context at three commits gets
// three answers. A status that GitHub does not hold and one that it answers with an error get an answer
// that holds no status, and the others keep theirs. An answer of GitHub without any data is an error.
func TestAQueryForSeveralStatusesAnswersEachOfThem(t *testing.T) {
	t.Parallel()
	const app, tools = "octo-org/app", "octo-org/tools"
	asked := []askedStatus{{repo: app, sha: headSHA(1), context: "ci/a"}, {repo: tools, sha: headSHA(1), context: "ci/a"}, {repo: app, sha: headSHA(2), context: "ci/a"},
		{repo: app, sha: headSHA(1), context: "ci/none"}, {repo: app, sha: headSHA(1), context: "ci/error"}, {repo: tools, sha: headSHA(3), context: "ci/b"}}
	objects := make([]lanerepair.Object, len(asked))
	for i, of := range asked {
		objects[i] = lanerepair.Object{Kind: contracts.GithubStatusKind, Repo: of.repo, HeadSHA: of.sha, Name: of.context}
	}
	refused := map[string]string{"ci/none": noStatusHeld, "ci/error": "NOT_FOUND"}
	rig := newReaderRig(t, func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		_, _ = w.Write(statusesAnswer(askedStatuses(t, body), func(of askedStatus) string { return refused[of.context] }))
	})
	answers, err := readStatusContexts(t.Context(), rig.client, "token", objects)
	if err != nil {
		t.Fatal(err)
	}
	if sent := rig.requests(); len(sent) != 1 || !strings.Contains(string(sent[0].body), "rateLimit{cost}") {
		t.Errorf("the read sent %d requests, want one query that asks for its own cost", len(sent))
	}
	for i, of := range asked {
		var got []string
		for _, answer := range answers[i] {
			list, err := contracts.DecodeStatusListAnswer(answer.Body)
			if err != nil {
				t.Fatal(err)
			}
			for _, status := range list.Statuses {
				got = append(got, status.Context+" "+status.State+" "+status.Description)
			}
		}
		want := []string{of.context + " success " + of.repo + " " + of.sha}
		if refused[of.context] != "" {
			want = nil
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s at %s of %s is answered with %q, want %q", of.context, of.sha, of.repo, got, want)
		}
	}
	for name, answer := range map[string]string{
		"no data":   `{"data":null,"errors":[{"type":"INTERNAL","message":"something went wrong"}]}`,
		"no answer": `{"errors":[{"message":"a variable is no commit"}]}`,
	} {
		rig := newReaderRig(t, func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, answer) })
		if answers, err := readStatusContexts(t.Context(), rig.client, "token", objects); err == nil {
			t.Errorf("%s: the read answers %v, want an error", name, answers)
		}
	}
}
