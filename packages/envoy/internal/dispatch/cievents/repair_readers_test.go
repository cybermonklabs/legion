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

type readerRequest struct {
	method, path, query string
	body                []byte
}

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
	want := []string{contracts.GithubCheckRun, contracts.GithubCheckSuite, contracts.GithubStatusKind, contracts.GithubWorkflowJob, contracts.GithubWorkflowRun, lanerepair.SuiteRuns}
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
		{"workflow job", lanerepair.Object{Kind: contracts.GithubWorkflowJob, ID: 50405667601}, http.MethodGet, "/repos/octo-org/octo-repo/actions/jobs/50405667601", contracts.GithubWorkflowJob, 50405667601},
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

func statusContextAnswer(context string) string {
	if context == "" {
		return `{"data":{"repository":{"object":{"status":{"context":null}}}}}`
	}
	return `{"data":{"repository":{"object":{"status":{"context":{"context":"` + context + `","state":"FAILURE",` +
		`"description":"2 failed","targetUrl":"https://ci.example/1","createdAt":"2026-12-19T10:00:00Z"}}}}}}`
}

// A status read is one GraphQL query of the context's newest status at the head, with the owner,
// name, commit and context as its variables, answered as one status answer: that status, its state
// lower-cased, its createdAt and texts, and no creator (INFRA-7179's spec v29 dropped it); a
// context GitHub names none of is no status. The answer body names no creator member. Mutant: the
// creator member kept in the answer (fails).
func TestTheStatusReadAsksForOneContextInOneGraphQLQuery(t *testing.T) {
	object := lanerepair.Object{Kind: contracts.GithubStatusKind, Repo: testRepo, HeadSHA: readerSHA, Name: "ci/marked"}
	for _, row := range []struct {
		name, answer string
		statuses     []string
	}{
		{"a status", statusContextAnswer("ci/marked"), []string{"failure 2026-12-19T10:00:00Z"}},
		{"no such context", statusContextAnswer(""), nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := newReaderRig(t, func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, row.answer) })
			answers, err := rig.read(t, object)
			if err != nil {
				t.Fatalf("read: %v", err)
			}
			if len(answers) != 1 || answers[0].Kind != contracts.GithubStatusKind || answers[0].Status != http.StatusOK {
				t.Fatalf("the read answered %+v, want one 200 status answer", answers)
			}
			answer, err := contracts.DecodeStatusListAnswer(answers[0].Body)
			if err != nil {
				t.Fatalf("decode the answer: %v", err)
			}
			var got []string
			for _, status := range answer.Statuses {
				got = append(got, status.State+" "+status.CreatedAt)
			}
			if !slices.Equal(got, row.statuses) {
				t.Errorf("the answer holds %v, want %v", got, row.statuses)
			}
			if strings.Contains(string(answers[0].Body), `"creator"`) {
				t.Errorf("the answer's body %s names a creator, want none", answers[0].Body)
			}
			sent := rig.requests()
			if len(sent) != 1 || sent[0].method != http.MethodPost || sent[0].path != "/graphql" {
				t.Fatalf("the read sent %+v, want one POST /graphql", sent)
			}
			var request struct {
				Query     string         `json:"query"`
				Variables map[string]any `json:"variables"`
			}
			if err := json.Unmarshal(sent[0].body, &request); err != nil {
				t.Fatalf("decode the GraphQL request: %v", err)
			}
			want := map[string]any{"owner": "octo-org", "name": "octo-repo", "oid": readerSHA, "context": "ci/marked"}
			if !strings.Contains(request.Query, "context(name:") || !reflect.DeepEqual(request.Variables, want) {
				t.Fatalf("the GraphQL request asked %q with %v, want a context(name:) query with %v", request.Query, request.Variables, want)
			}
		})
	}
}

func TestTheVersionedStatusReaderReadsOnlyTheFirstRESTPage(t *testing.T) {
	const page = `[
		{"id":301,"context":"ci/other","state":"success","created_at":"2026-12-19T10:00:01Z","target_url":null,"description":null},
		{"id":102,"context":"ci/marked","state":"failure","created_at":"2026-12-19T10:00:00Z","target_url":null,"description":null},
		{"id":101,"context":"ci/marked","state":"success","created_at":"2026-12-19T10:00:00Z","target_url":null,"description":null}
	]`
	for _, row := range []struct {
		name, context string
		ids           []string
	}{
		{name: "exact match", context: "ci/marked", ids: []string{"102", "101"}},
		{name: "missing context", context: "ci/missing"},
		{name: "different case", context: "CI/marked"},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := newReaderRig(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/graphql" {
					fmt.Fprint(w, statusContextAnswer(row.context))
					return
				}
				fmt.Fprint(w, page)
			})
			object := lanerepair.Object{Kind: contracts.GithubStatusKind, Repo: testRepo, HeadSHA: readerSHA, Name: row.context}
			answers, err := readStatusListFirst(t.Context(), rig.client, "ghs_repair", object)
			sent := rig.requests()
			path := "/repos/octo-org/octo-repo/commits/" + readerSHA + "/statuses"
			if len(sent) != 1 || sent[0].method != http.MethodGet || sent[0].path != path || sent[0].query != "per_page=100" {
				t.Fatalf("the reader sent %d requests (%+v), want one GET %s?per_page=100", len(sent), sent, path)
			}
			if err != nil || len(answers) != 1 || answers[0].Kind != contracts.GithubStatusKind || answers[0].Status != http.StatusOK {
				t.Fatalf("the read answered %+v, %v, want one 200 status answer", answers, err)
			}
			answer, err := contracts.DecodeStatusListAnswer(answers[0].Body)
			if err != nil {
				t.Fatalf("decode the answer: %v", err)
			}
			var ids []string
			for _, status := range answer.Statuses {
				if status.Context != row.context {
					t.Errorf("the answer includes context %q, want only %q", status.Context, row.context)
				}
				ids = append(ids, status.ID)
			}
			if !slices.Equal(ids, row.ids) {
				t.Errorf("the answer has status IDs %v, want %v", ids, row.ids)
			}
		})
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
			continue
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

func listedSuiteRun(id int) string {
	return fmt.Sprintf(`{"id":%d,  "name" : "job-%d", "status":"completed"}`, id, id)
}

func suiteRunsPages(t *testing.T, total, pages int, count, pageStatus func(page int) int) http.HandlerFunc {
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
		first := 1
		for before := 1; before < page; before++ {
			first += count(before)
		}
		runs := make([]string, count(page))
		for i := range runs {
			runs[i] = listedSuiteRun(first + i)
		}
		if page < pages {
			githubtest.LinkNextPage(w, r, page+1)
		}
		fmt.Fprintf(w, `{"total_count":%d,"check_runs":[%s]}`, total, strings.Join(runs, ","))
	}
}

func listSuiteRuns(t *testing.T, rig *readerRig) []lanerepair.Answer {
	t.Helper()
	answers, err := rig.read(t, lanerepair.Object{Kind: lanerepair.SuiteRuns, Repo: testRepo, HeadSHA: readerSHA, ID: 9001, Attempt: 2})
	if err != nil {
		t.Fatalf("list the suite's runs: %v", err)
	}
	return answers
}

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
		query := "filter=latest&page=" + strconv.Itoa(i+1) + "&per_page=100"
		if request.method != http.MethodGet || request.path != "/repos/octo-org/octo-repo/check-suites/9001/check-runs" || request.query != query {
			t.Fatalf("request %d = %s %s?%s, want GET /repos/octo-org/octo-repo/check-suites/9001/check-runs?%s", i, request.method, request.path, request.query, query)
		}
	}
}

func fullSuiteRunsPages(int) int   { return 100 }
func noSuiteRunsPageFails(int) int { return 0 }

// A suite's runs are listed with filter=latest, 100 to a page, over the pages each page's Link
// names: three linked pages of 250 runs are 250 answers, though page 1's total_count says 100.
func TestTheSuiteRunsListingReadsThePagesItsLinksName(t *testing.T) {
	rig := newReaderRig(t, suiteRunsPages(t, 100, 3, func(page int) int { return min(100, 250-(page-1)*100) }, noSuiteRunsPageFails))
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
			rig := newReaderRig(t, suiteRunsPages(t, 250, 3, fullSuiteRunsPages, func(page int) int {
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

// A page shorter than 100 whose Link names a next page is read past; a full page whose Link names
// none is the listing's last, whatever total_count said; a total_count of 0 reads one page and
// answers the suite's read, 200 with no body, so the read is recorded; and a listing reads at most
// 30 pages.
func TestTheSuiteRunsListingReadsPastAShortPageAndStopsAtThirtyPages(t *testing.T) {
	t.Run("short page with a next page", func(t *testing.T) {
		rig := newReaderRig(t, suiteRunsPages(t, 160, 3, func(page int) int { return map[int]int{1: 100, 2: 60, 3: 40}[page] }, noSuiteRunsPageFails))
		answers := listSuiteRuns(t, rig)
		checkSuiteRunsListing(t, rig, answers, 200, 3)
		if len(answers) != 200 {
			t.Fatalf("the listing answered %d answers, want 200", len(answers))
		}
	})
	t.Run("full page with no next page", func(t *testing.T) {
		rig := newReaderRig(t, suiteRunsPages(t, 250, 1, fullSuiteRunsPages, noSuiteRunsPageFails))
		answers := listSuiteRuns(t, rig)
		checkSuiteRunsListing(t, rig, answers, 100, 1)
		if len(answers) != 100 {
			t.Fatalf("the listing answered %d answers, want 100", len(answers))
		}
	})
	t.Run("count 0", func(t *testing.T) {
		rig := newReaderRig(t, suiteRunsPages(t, 0, 1, func(int) int { return 0 }, noSuiteRunsPageFails))
		answers := listSuiteRuns(t, rig)
		checkSuiteRunsListing(t, rig, answers, 0, 1)
		want := []lanerepair.Answer{{Kind: contracts.GithubCheckSuite, ID: 9001, Status: http.StatusOK, Phase: contracts.RepairPhaseObject}}
		if !reflect.DeepEqual(answers, want) {
			t.Fatalf("the listing answered %+v, want the suite's read %+v", answers, want)
		}
	})
	t.Run("thirty pages", func(t *testing.T) {
		rig := newReaderRig(t, suiteRunsPages(t, 5000, 50, fullSuiteRunsPages, noSuiteRunsPageFails))
		answers := listSuiteRuns(t, rig)
		checkSuiteRunsListing(t, rig, answers, 3000, 30)
		if len(answers) != 3000 {
			t.Fatalf("the listing answered %d answers, want 3000", len(answers))
		}
	})
}
