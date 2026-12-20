package cievents

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
	"github.com/sjawhar/envoy/internal/githubtest"
)

const readerSHA = "6dcb09b5b57875f334f61aebed695e2e4193db5e"

// readerRequest is one request a repair reader sent to the GitHub stand-in.
type readerRequest struct {
	method, path, query string
	body                []byte
}

// readerRig is an App client over a GitHub stand-in that answers each request with answer and
// keeps every request it took.
type readerRig struct {
	client *githubapp.Client
	mu     sync.Mutex
	sent   []readerRequest
}

func newReaderRig(t *testing.T, answer http.HandlerFunc) *readerRig {
	t.Helper()
	rig := &readerRig{}
	base := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read the request: %v", err)
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		rig.mu.Lock()
		rig.sent = append(rig.sent, readerRequest{method: r.Method, path: r.URL.Path, query: r.URL.RawQuery, body: body})
		rig.mu.Unlock()
		answer(w, r)
	}})
	_, key := githubtest.Key(t)
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.cievents", PEM: key}, base,
		githubapp.WithRequestDeadline(githubtest.RequestDeadlineAtTheGiveUp(t)))
	if err != nil {
		t.Fatalf("new GitHub client: %v", err)
	}
	rig.client = client
	return rig
}

func (rig *readerRig) requests() []readerRequest {
	rig.mu.Lock()
	defer rig.mu.Unlock()
	return slices.Clone(rig.sent)
}

// read reads o with the reader Readers holds for its kind.
func (rig *readerRig) read(t *testing.T, o lanerepair.Object) ([]lanerepair.Answer, error) {
	t.Helper()
	reader, ok := Readers()[o.Kind]
	if !ok {
		t.Fatalf("Readers holds no reader of %q", o.Kind)
	}
	return reader(t.Context(), rig.client, "ghs_repair", o)
}

// Readers holds one reader for each kind the repair reads, the check run's being lanerepair's.
func TestReadersHoldOneReaderOfEachRepairKind(t *testing.T) {
	readers := Readers()
	want := []string{contracts.GithubCheckRun, contracts.GithubCheckSuite, contracts.GithubStatusKind, contracts.GithubWorkflowRun, lanerepair.SuiteRuns}
	if got := slices.Sorted(maps.Keys(readers)); !slices.Equal(got, slices.Sorted(slices.Values(want))) {
		t.Fatalf("Readers holds %v, want %v", got, want)
	}
	if reflect.ValueOf(readers[contracts.GithubCheckRun]).Pointer() != reflect.ValueOf(lanerepair.ReadCheckRun).Pointer() {
		t.Fatal("Readers' check_run reader is not lanerepair.ReadCheckRun")
	}
}

// Each reader of one object sends exactly that object's request and answers one Answer of the
// object's kind and id with GitHub's 200 body byte for byte: a workflow run at attempt 0 is the run
// and at attempt 2 that attempt, both answered as the run.
func TestEachRepairReaderReadsItsOneObject(t *testing.T) {
	for _, row := range []struct {
		name         string
		object       lanerepair.Object
		method, path string
		kind         string
		id           int64
	}{
		{"check run", lanerepair.Object{Kind: contracts.GithubCheckRun, ID: 97}, http.MethodGet, "/repos/octo-org/octo-repo/check-runs/97", contracts.GithubCheckRun, 97},
		{"check suite", lanerepair.Object{Kind: contracts.GithubCheckSuite, ID: 9001}, http.MethodGet, "/repos/octo-org/octo-repo/check-suites/9001", contracts.GithubCheckSuite, 9001},
		{"workflow run", lanerepair.Object{Kind: contracts.GithubWorkflowRun, ID: 50405667600}, http.MethodGet, "/repos/octo-org/octo-repo/actions/runs/50405667600", contracts.GithubWorkflowRun, 50405667600},
		{"workflow run attempt", lanerepair.Object{Kind: contracts.GithubWorkflowRun, ID: 50405667600, Attempt: 2}, http.MethodGet, "/repos/octo-org/octo-repo/actions/runs/50405667600/attempts/2", contracts.GithubWorkflowRun, 50405667600},
	} {
		t.Run(row.name, func(t *testing.T) {
			answer := fmt.Sprintf(`{ "id" : %d,  "read": %q }`, row.id, row.name)
			rig := newReaderRig(t, func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, answer) })
			o := row.object
			o.Repo, o.HeadSHA = testRepo, readerSHA
			answers, err := rig.read(t, o)
			if err != nil {
				t.Fatalf("read: %v", err)
			}
			want := []lanerepair.Answer{{Kind: row.kind, ID: row.id, Status: http.StatusOK, Phase: contracts.RepairPhaseObject, Body: json.RawMessage(answer)}}
			if !reflect.DeepEqual(answers, want) {
				t.Fatalf("answers = %+v, want %+v", answers, want)
			}
			sent := rig.requests()
			if len(sent) != 1 || sent[0].method != row.method || sent[0].path != row.path || sent[0].query != "" {
				t.Fatalf("the reader sent %+v, want one %s %s", sent, row.method, row.path)
			}
		})
	}
}

// listedStatus is a status of context as a commit's status list lists it, by the creator whose id
// is creator (null for 0), with blanks GitHub's encoder never writes.
func listedStatus(id int, context string, creator int) string {
	by := "null"
	if creator != 0 {
		by = fmt.Sprintf(`{"login":"app-%d[bot]",  "id" : %d,"type":"Bot"}`, creator, creator)
	}
	return fmt.Sprintf(`{"id":%d,  "context" : %q,"state":"success","created_at":"2026-12-19T10:00:00Z","creator":%s}`, id, context, by)
}

// statusPages answers page n of the status list with pages[n-1], a 404 past them.
func statusPages(pages ...[]string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		if page < 1 || page > len(pages) {
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
			return
		}
		if pages[page-1] == nil {
			http.Error(w, `{"message":"Server Error"}`, http.StatusBadGateway)
			return
		}
		fmt.Fprintf(w, "[%s]", strings.Join(pages[page-1], ","))
	}
}

// statusAnswerIDs reads a status read's one answer: its statuses' ids in order and whether the read
// reached the list's end.
func statusAnswerIDs(t *testing.T, answers []lanerepair.Answer) ([]string, bool) {
	t.Helper()
	if len(answers) != 1 || answers[0].Kind != contracts.GithubStatusKind || answers[0].Status != http.StatusOK || answers[0].ID != 0 {
		t.Fatalf("the read answered %+v, want one 200 status answer under id 0", answers)
	}
	answer, err := contracts.DecodeStatusListAnswer(answers[0].Body)
	if err != nil {
		t.Fatalf("decode the answer: %v", err)
	}
	ids := []string{}
	for _, status := range answer.Statuses {
		ids = append(ids, status.ID+"/"+status.CreatorID)
	}
	return ids, answer.Complete
}

// A status read lists the commit's statuses, 100 to a page, newest first, to the list's end, and
// answers one status answer holding each creator's newest status of the context: on a list of 120
// statuses, creator 77's newest of ci/marked on page 1 (not its older one), creator 5's on page 2,
// and the one with no creator, complete. A list holding no status of the context answers none,
// complete; a failed second page ends the read with creator 77's status, not complete. Mutants: the
// context's newest status alone, as GraphQL's status.context(name:) gives it (creator 5's and the
// unknown creator's statuses lost; fails); the first page alone (fails).
func TestTheStatusReadAnswersEachCreatorsNewestStatusOfTheContext(t *testing.T) {
	var first, second []string
	first = append(first, listedStatus(300, "ci/marked", 77), listedStatus(299, "ci/other", 5), listedStatus(298, "ci/marked", 77))
	for id := 297; len(first) < 100; id-- {
		first = append(first, listedStatus(id, "ci/other", 77))
	}
	second = append(second, listedStatus(150, "ci/marked", 5), listedStatus(149, "ci/marked", 0), listedStatus(148, "ci/marked", 5))
	for id := 147; len(second) < 20; id-- {
		second = append(second, listedStatus(id, "ci/other", 5))
	}
	object := lanerepair.Object{Kind: contracts.GithubStatusKind, Repo: testRepo, HeadSHA: readerSHA, Name: "ci/marked"}
	rig := newReaderRig(t, statusPages(first, second))
	answers, err := rig.read(t, object)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if ids, complete := statusAnswerIDs(t, answers); !slices.Equal(ids, []string{"300/77", "150/5", "149/"}) || !complete {
		t.Errorf("the read answered statuses %v, complete %t; want each creator's newest of ci/marked, 300/77, 150/5 and 149/, complete",
			ids, complete)
	}
	sent := rig.requests()
	if len(sent) != 2 {
		t.Fatalf("the read sent %d requests, want the list's two pages", len(sent))
	}
	for i, request := range sent {
		if request.method != http.MethodGet || request.path != "/repos/octo-org/octo-repo/commits/"+readerSHA+"/statuses" ||
			request.query != fmt.Sprintf("per_page=100&page=%d", i+1) {
			t.Errorf("request %d is %+v, want page %d of the commit's status list", i+1, request, i+1)
		}
	}

	none := newReaderRig(t, statusPages([]string{listedStatus(1, "ci/other", 77)}))
	answers, err = none.read(t, object)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if ids, complete := statusAnswerIDs(t, answers); len(ids) != 0 || !complete {
		t.Errorf("a list with no status of the context answered %v, complete %t; want none, complete", ids, complete)
	}
	failed := newReaderRig(t, statusPages(first, nil))
	answers, err = failed.read(t, object)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if ids, complete := statusAnswerIDs(t, answers); !slices.Equal(ids, []string{"300/77"}) || complete {
		t.Errorf("a list whose second page failed answered %v, complete %t; want creator 77's status, not complete", ids, complete)
	}
}

// A read GitHub answers with another status than 200 is one Answer with that status and no body,
// and a body past the client's limit one 200 Answer too large to keep, with no body.
func TestARepairReadOfAnotherStatusOrTooLargeIsAnAnswerWithNoBody(t *testing.T) {
	for _, kind := range []string{contracts.GithubCheckSuite, contracts.GithubWorkflowRun, contracts.GithubStatusKind} {
		for _, status := range []int{http.StatusForbidden, http.StatusNotFound, http.StatusBadGateway} {
			t.Run(kind+"/"+strconv.Itoa(status), func(t *testing.T) {
				rig := newReaderRig(t, func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(status)
					fmt.Fprint(w, `{"message":"no"}`)
				})
				answers, err := rig.read(t, lanerepair.Object{Kind: kind, Repo: testRepo, HeadSHA: readerSHA, ID: 9001, Name: "ci/marked"})
				if err != nil {
					t.Fatalf("read: %v", err)
				}
				if len(answers) != 1 || answers[0].Kind != kind || answers[0].Status != status || answers[0].Body != nil || answers[0].TooLarge {
					t.Fatalf("answers = %+v, want one %s answer with status %d and no body", answers, kind, status)
				}
			})
		}
		if kind == contracts.GithubStatusKind {
			continue // a status list page is read up to PollResponseLimit, as a suite's runs page is
		}
		t.Run(kind+"/too large", func(t *testing.T) {
			rig := newReaderRig(t, func(w http.ResponseWriter, _ *http.Request) {
				fmt.Fprintf(w, `{"pad":%q}`, strings.Repeat("x", 1<<20))
			})
			answers, err := rig.read(t, lanerepair.Object{Kind: kind, Repo: testRepo, HeadSHA: readerSHA, ID: 9001, Name: "ci/marked"})
			if err != nil {
				t.Fatalf("read: %v", err)
			}
			if len(answers) != 1 || answers[0].Kind != kind || answers[0].Status != http.StatusOK || !answers[0].TooLarge || answers[0].Body != nil {
				t.Fatalf("answers = %+v, want one 200 %s answer too large, with no body", answers, kind)
			}
		})
	}
}

// listedSuiteRun is check run id as one page of a suite's runs lists it, with blanks GitHub's
// encoder never writes, so a body re-encoded from it differs from the bytes GitHub sent.
func listedSuiteRun(id int) string {
	return fmt.Sprintf(`{"id":%d,  "name" : "job-%d", "status":"completed"}`, id, id)
}

// suiteRunsPages answers a suite's runs listing page by page: page n lists count(n) runs, each
// page's total_count is total, and pageStatus(n) is the page's status (200 where it is 0).
func suiteRunsPages(t *testing.T, total int, count, pageStatus func(page int) int) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		page, err := strconv.Atoi(r.URL.Query().Get("page"))
		if err != nil {
			t.Errorf("a listing request with no page: %s", r.URL)
		}
		if status := pageStatus(page); status != 0 {
			w.WriteHeader(status)
			fmt.Fprint(w, `{"message":"Server Error"}`)
			return
		}
		runs := make([]string, count(page))
		for i := range runs {
			runs[i] = listedSuiteRun((page-1)*100 + i + 1)
		}
		fmt.Fprintf(w, `{"total_count":%d,"check_runs":[%s]}`, total, strings.Join(runs, ","))
	}
}

// listSuiteRuns reads suite 9001's runs (lanerepair.SuiteRuns, counted at attempt 2).
func listSuiteRuns(t *testing.T, rig *readerRig) []lanerepair.Answer {
	t.Helper()
	answers, err := rig.read(t, lanerepair.Object{Kind: lanerepair.SuiteRuns, Repo: testRepo, HeadSHA: readerSHA, ID: 9001, Attempt: 2})
	if err != nil {
		t.Fatalf("list the suite's runs: %v", err)
	}
	return answers
}

// checkSuiteRunsListing holds answers to runs 1 to runs, each one Answer of kind check_run under
// the run's id with status 200 and the run's own JSON byte for byte, and the requests to pages 1 to
// pages of suite 9001's runs, each with filter=latest and 100 to a page.
func checkSuiteRunsListing(t *testing.T, rig *readerRig, answers []lanerepair.Answer, runs, pages int) {
	t.Helper()
	if len(answers) < runs {
		t.Fatalf("the listing answered %d answers, want at least %d runs", len(answers), runs)
	}
	for i, answer := range answers[:runs] {
		want := lanerepair.Answer{Kind: contracts.GithubCheckRun, ID: int64(i + 1), Status: http.StatusOK, Phase: contracts.RepairPhaseObject, Body: json.RawMessage(listedSuiteRun(i + 1))}
		if !reflect.DeepEqual(answer, want) {
			t.Fatalf("answer %d = %+v, want %+v", i, answer, want)
		}
	}
	sent := rig.requests()
	if len(sent) != pages {
		t.Fatalf("the listing sent %d requests, want %d pages", len(sent), pages)
	}
	for i, request := range sent {
		query := "filter=latest&per_page=100&page=" + strconv.Itoa(i+1)
		if request.method != http.MethodGet || request.path != "/repos/octo-org/octo-repo/check-suites/9001/check-runs" || request.query != query {
			t.Fatalf("request %d = %s %s?%s, want GET /repos/octo-org/octo-repo/check-suites/9001/check-runs?%s", i, request.method, request.path, request.query, query)
		}
	}
}

// fullSuiteRunsPages lists 100 runs on every page, and noSuiteRunsPageFails answers every page 200.
func fullSuiteRunsPages(int) int   { return 100 }
func noSuiteRunsPageFails(int) int { return 0 }

// A suite's runs are listed with filter=latest, 100 to a page, up to the pages page 1's
// total_count needs: 250 runs are three pages and 250 answers.
func TestTheSuiteRunsListingReadsThePagesItsCountNeeds(t *testing.T) {
	rig := newReaderRig(t, suiteRunsPages(t, 250, func(page int) int { return min(100, 250-(page-1)*100) }, noSuiteRunsPageFails))
	answers := listSuiteRuns(t, rig)
	checkSuiteRunsListing(t, rig, answers, 250, 3)
	if len(answers) != 250 {
		t.Fatalf("the listing answered %d answers, want 250", len(answers))
	}
}

// A page GitHub answers with another status ends the listing: the runs listed before it, then one
// Answer of the suite with that status and no body, so the read is recorded as failed.
func TestAListingPageGitHubFailsEndsTheListingWithTheSuitesStatus(t *testing.T) {
	for _, row := range []struct {
		name           string
		failed, status int
	}{
		{"second page 502", 2, http.StatusBadGateway},
		{"first page 404", 1, http.StatusNotFound},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := newReaderRig(t, suiteRunsPages(t, 250, fullSuiteRunsPages, func(page int) int {
				if page == row.failed {
					return row.status
				}
				return 0
			}))
			answers := listSuiteRuns(t, rig)
			listed := (row.failed - 1) * 100
			checkSuiteRunsListing(t, rig, answers, listed, row.failed)
			want := []lanerepair.Answer{{Kind: contracts.GithubCheckSuite, ID: 9001, Status: row.status, Phase: contracts.RepairPhaseObject}}
			if !reflect.DeepEqual(answers[listed:], want) {
				t.Fatalf("the answers after the %d runs = %+v, want %+v", listed, answers[listed:], want)
			}
		})
	}
}

// A page shorter than 100 is the listing's last, whatever total_count said; a total_count of 0
// reads one page; and a listing reads at most 30 pages.
func TestTheSuiteRunsListingStopsAtAShortPageAndAtThirtyPages(t *testing.T) {
	t.Run("short page", func(t *testing.T) {
		rig := newReaderRig(t, suiteRunsPages(t, 250, func(page int) int { return map[int]int{1: 100, 2: 60}[page] }, noSuiteRunsPageFails))
		answers := listSuiteRuns(t, rig)
		checkSuiteRunsListing(t, rig, answers, 160, 2)
		if len(answers) != 160 {
			t.Fatalf("the listing answered %d answers, want 160", len(answers))
		}
	})
	t.Run("count 0", func(t *testing.T) {
		rig := newReaderRig(t, suiteRunsPages(t, 0, func(int) int { return 0 }, noSuiteRunsPageFails))
		answers := listSuiteRuns(t, rig)
		checkSuiteRunsListing(t, rig, answers, 0, 1)
		if len(answers) != 0 {
			t.Fatalf("the listing answered %+v, want none", answers)
		}
	})
	t.Run("thirty pages", func(t *testing.T) {
		rig := newReaderRig(t, suiteRunsPages(t, 5000, fullSuiteRunsPages, noSuiteRunsPageFails))
		answers := listSuiteRuns(t, rig)
		checkSuiteRunsListing(t, rig, answers, 3000, 30)
		if len(answers) != 3000 {
			t.Fatalf("the listing answered %d answers, want 3000", len(answers))
		}
	})
}
