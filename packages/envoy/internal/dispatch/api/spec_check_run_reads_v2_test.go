// spec_check_run_reads_v2_test.go tests GET /api/v2/projects/{key}/spec-check-run-reads, the
// /api/v2 read of the run_reads GET /api/v1/projects/{key}/results answers beside its results:
// every read Dispatch recorded of a CI-results run of the project at one commit, in the order the
// /api/v1 read answers them, paged in the envelope within the declared bound, of a commit named
// as 40 lowercase hex characters and of a project that exists, served to a read-only token and
// refused to a results token.
package api

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/specresults"
)

var runReadMembers = []string{"attempt", "event", "outcome", "read_at", "reason", "reason_code", "repository", "results", "run_id", "workflow_path"}

// v2RunReadsPath is the /api/v2 path of project's reads of CI-results runs.
func v2RunReadsPath(project string) string {
	return "/api/v2/projects/" + project + "/spec-check-run-reads"
}

// readRunReadsV2 is what the /api/v2 run-read route answers a person at query, which names the
// commit and anything else the request sends.
func (r *specResultsRig) readRunReadsV2(t *testing.T, project, query string) *httptest.ResponseRecorder {
	t.Helper()
	return r.asPerson(t, http.MethodGet, v2RunReadsPath(project)+"?"+query, nil)
}

// runReadsPageV2 is the page the /api/v2 run-read route answers a person at query, read as a
// client reads it, failing the test unless the status is 200 and each item holds every member of
// runReadMembers, the members of an entry of the /api/v1 read's run_reads, and no other.
func (r *specResultsRig) runReadsPageV2(t *testing.T, project, query string) page[wireRunRead] {
	t.Helper()
	response := r.readRunReadsV2(t, project, query)
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s?%s answered %d %s, want 200", v2RunReadsPath(project), query, response.Code, response.Body.String())
	}
	for index, item := range decodeBody[page[map[string]json.RawMessage]](t, response).Items {
		if names := slices.Sorted(maps.Keys(item)); !slices.Equal(names, runReadMembers) {
			t.Fatalf("GET %s?%s: items[%d] has the members %v, want %v", v2RunReadsPath(project), query, index, names, runReadMembers)
		}
	}
	return decodeBody[page[wireRunRead]](t, response)
}

// runReadSeed is one read of a CI-results run a test records: the run read and the time its row
// is set to have been written.
type runReadSeed struct {
	read specresults.RunRead
	at   time.Time
}

// runReadOf is the read of run and attempt of repository, a run of project at commit, of the
// push workflow of the CI-results reads.
func runReadOf(project, repository, commit string, run, attempt int64) specresults.RunRead {
	return specresults.RunRead{
		RunKey:  specresults.RunKey{Repository: repository, RunID: run, Attempt: attempt},
		Project: project, WorkflowPath: ".github/workflows/ci-results-push.yaml", Event: "push", HeadSHA: commit,
	}
}

// refuseRunReads records each seed as a read Dispatch refused, through the writer the CI-results
// read writes a refusal with (specresults.RefuseRead), and sets when its row was written to the
// seed's time, all in one transaction.
func refuseRunReads(t *testing.T, rig *specResultsRig, seeds ...runReadSeed) {
	t.Helper()
	ctx := context.Background()
	if err := pgx.BeginFunc(ctx, rig.database.Pool, func(tx pgx.Tx) error {
		for _, seed := range seeds {
			words := fmt.Sprintf("run %d attempt %d: ci-results-push.yaml holds 2 jobs, and the caller holds one job, ci-results", seed.read.RunID, seed.read.Attempt)
			if alreadyRead, err := specresults.RefuseRead(ctx, tx, seed.read, "CALLER_NOT_THE_SHAPE", words); err != nil || alreadyRead {
				return fmt.Errorf("refuse run %d attempt %d of %s = already read %v, %v: want it recorded", seed.read.RunID, seed.read.Attempt, seed.read.Repository, alreadyRead, err)
			}
			if err := runReadAtSet(ctx, tx, seed); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("record the refused reads: %v", err)
	}
}

// setRunReadAt sets when the row of seed's read was written to seed's time.
func setRunReadAt(t *testing.T, rig *specResultsRig, seed runReadSeed) {
	t.Helper()
	if err := runReadAtSet(context.Background(), rig.database.Pool, seed); err != nil {
		t.Fatal(err)
	}
}

// runReadAtSet sets, through q, when the row of seed's read was written to seed's time, failing
// unless it updates that one row.
func runReadAtSet(ctx context.Context, q interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}, seed runReadSeed) error {
	tag, err := q.Exec(ctx,
		`update spec_check_run_reads set read_at = $1 where repository = $2 and run_id = $3 and attempt = $4`,
		seed.at, strings.ToLower(seed.read.Repository), seed.read.RunID, seed.read.Attempt)
	if err != nil || tag.RowsAffected() != 1 {
		return fmt.Errorf("set read_at of %+v: rows=%d err=%v, want 1 row updated", seed.read.RunKey, tag.RowsAffected(), err)
	}
	return nil
}

// runReadKey is the key of an entry of run_reads, as a failure names it.
func runReadKey(read wireRunRead) string {
	return fmt.Sprintf("%s run %s attempt %d", read.Repository, read.RunID, read.Attempt)
}

// TestTheV2RunReadsAnswerEachCommitsV1RunReadsInOrderPageByPage: for a project with recorded
// reads of CI-results runs at two commits, the /api/v2 route answers for each commit the run_reads
// GET /api/v1/projects/{key}/results answers at that commit, item for item and in the same order,
// read page by page at a limit below the commit's count, so a page bound is crossed, each page
// within the limit it names and carrying the total, which counts them; a page at the end answers
// no read and the same total; and the read that names no limit answers them all at the default
// limit. The reads are newest first by read_at, then the higher run, then the higher attempt, and
// by repository where two reads share all three: the eight reads at the first commit tie on each
// key in turn and were written in another order, one of them a recorded read with the one result
// it wrote. Each commit answers its own reads alone, and another project's read at the first
// commit is answered by neither, so a read of another commit or project fails the test.
func TestTheV2RunReadsAnswerEachCommitsV1RunReadsInOrderPageByPage(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newSpecResultsRig(t)
	const another = "Example-Org/Another-Repo"
	early := time.Date(2026, 12, 3, 10, 0, 0, 500_000_000, time.UTC)
	middle := time.Date(2026, 12, 3, 10, 5, 0, 0, time.UTC)
	late := time.Date(2026, 12, 3, 10, 10, 0, 0, time.UTC)

	workflow := ".github/workflows/ci-results.yaml"
	recorded := runReadOf(specResultsProject, specResultsRepository, specResultsCommit, 9, 1)
	row := specresults.Row{
		Project: specResultsProject, Check: probeCheck, ProcedureDigest: specCheckDigest(t, probeCheck), Job: "go-checks",
		Run: oauthwire.Run{
			Repository: specResultsRepository, WorkflowRef: specResultsRepository + "/" + workflow + "@refs/heads/main",
			Ref: "refs/heads/main", SHA: specResultsCommit, JobWorkflowSHA: specResultsCommit, EventName: "push",
			RunnerEnvironment: "github-hosted", Workflow: workflow, ID: 9, Attempt: 1, CheckRun: 99,
		},
		Verdict: "pass", Test: model.SpecCheckTest{Runner: "go", Selector: "example.com/m/p TestP", Job: "go-checks"},
	}
	if err := pgx.BeginFunc(ctx, rig.database.Pool, func(tx pgx.Tx) error {
		results, alreadyRead, err := specresults.RecordRead(ctx, tx, recorded, []specresults.Row{row})
		if err != nil || alreadyRead || len(results) != 1 {
			return fmt.Errorf("the recorded read = %d results, already read %v, %v: want its one result written", len(results), alreadyRead, err)
		}
		return nil
	}); err != nil {
		t.Fatalf("record the read of run 9: %v", err)
	}
	setRunReadAt(t, rig, runReadSeed{recorded, early})

	at := func(commit string, run, attempt int64, when time.Time) runReadSeed {
		return runReadSeed{runReadOf(specResultsProject, specResultsRepository, commit, run, attempt), when}
	}
	refuseRunReads(t, rig,
		at(specResultsCommit, 3, 1, middle),
		at(specResultsCommit, 10, 1, early),
		at(specResultsCommit, 1, 1, late),
		at(specResultsCommit, 8, 2, middle),
		runReadSeed{runReadOf(specResultsProject, another, specResultsCommit, 8, 2), middle},
		at(specResultsCommit, 2, 3, late),
		at(specResultsCommit, 8, 1, middle),
		at(specResultsOtherCommit, 6, 1, middle),
		at(specResultsOtherCommit, 7, 1, middle),
		runReadSeed{runReadOf("OTHER", specResultsRepository, specResultsCommit, 5, 1), late},
	)

	const limit = 3
	answered := map[string][]wireRunRead{}
	for _, commit := range []struct {
		sha  string
		keys []string
	}{
		{specResultsCommit, []string{
			specResultsRepository + " run 2 attempt 3", specResultsRepository + " run 1 attempt 1",
			strings.ToLower(another) + " run 8 attempt 2", specResultsRepository + " run 8 attempt 2",
			specResultsRepository + " run 8 attempt 1", specResultsRepository + " run 3 attempt 1",
			specResultsRepository + " run 10 attempt 1", specResultsRepository + " run 9 attempt 1",
		}},
		{specResultsOtherCommit, []string{specResultsRepository + " run 7 attempt 1", specResultsRepository + " run 6 attempt 1"}},
	} {
		_, _, v1 := rig.readWhole(t, specResultsProject, commit.sha, "")
		keys := make([]string, 0, len(v1))
		for _, read := range v1 {
			keys = append(keys, runReadKey(read))
		}
		if !slices.Equal(keys, commit.keys) {
			t.Fatalf("the /api/v1 run_reads at %s are %q, want the reads seeded at it %q", commit.sha, keys, commit.keys)
		}

		var paged []wireRunRead
		for offset := 0; offset < len(v1); offset += limit {
			query := fmt.Sprintf("commit=%s&limit=%d&offset=%d", commit.sha, limit, offset)
			page := rig.runReadsPageV2(t, specResultsProject, query)
			if want := min(limit, len(v1)-offset); page.Total != len(v1) || page.Limit != limit || page.Offset != offset || len(page.Items) != want {
				t.Fatalf("?%s answered %d items, total %d, limit %d, offset %d; want %d items, total %d, limit %d, offset %d",
					query, len(page.Items), page.Total, page.Limit, page.Offset, want, len(v1), limit, offset)
			}
			paged = append(paged, page.Items...)
		}
		if !slices.Equal(paged, v1) {
			t.Fatalf("the /api/v2 pages at %s, read %d at a time, answer\n%+v\nwant the /api/v1 run_reads\n%+v", commit.sha, limit, paged, v1)
		}

		end := fmt.Sprintf("commit=%s&limit=%d&offset=%d", commit.sha, limit, len(v1))
		if page := rig.runReadsPageV2(t, specResultsProject, end); page.Total != len(v1) || len(page.Items) != 0 || page.Offset != len(v1) {
			t.Fatalf("?%s, a page at the end, answered %+v, want no item and total %d", end, page, len(v1))
		}
		whole := rig.runReadsPageV2(t, specResultsProject, "commit="+commit.sha)
		if whole.Total != len(v1) || whole.Limit != defaultListLimit || whole.Offset != 0 || !slices.Equal(whole.Items, v1) {
			t.Fatalf("?commit=%s answered %+v, want every /api/v1 run_read at limit %d from 0:\n%+v", commit.sha, whole, defaultListLimit, v1)
		}
		answered[commit.sha] = paged
	}
	if slices.Equal(answered[specResultsCommit], answered[specResultsOtherCommit]) {
		t.Fatalf("both commits answered the same reads %+v, want each its own", answered[specResultsCommit])
	}
}

// TestTheV2RunReadsRefuseABadCommitAMissingProjectAndALimitPastTheBound: the read is of one
// commit, named as 40 lowercase hex characters (400 INVALID_QUERY), and of a project that exists
// (404 PROJECT_NOT_FOUND), and pages at most 200 reads at a time, as the results read pages its
// results: limit 200 is answered and 201 refused 400 INVALID_LIMIT.
func TestTheV2RunReadsRefuseABadCommitAMissingProjectAndALimitPastTheBound(t *testing.T) {
	t.Parallel()
	rig := newSpecResultsRig(t)
	for _, row := range []struct{ name, query string }{
		{"no commit at all", ""},
		{"a commit of 39 characters", "commit=" + specResultsCommit[:39]},
		{"a commit of 64 characters", "commit=" + strings.Repeat("a", 64)},
		{"a commit in capitals", "commit=" + strings.ToUpper(specResultsCommit)},
		{"a commit that is no hex", "commit=" + strings.Repeat("g", 40)},
	} {
		t.Run(row.name, func(t *testing.T) {
			response := rig.readRunReadsV2(t, specResultsProject, row.query)
			if refusal := decodeBody[refusalAnswer](t, response); response.Code != http.StatusBadRequest || refusal.Code != apicode.InvalidQuery.Name() {
				t.Fatalf("answered %d %s, want 400 %s", response.Code, response.Body.String(), apicode.InvalidQuery.Name())
			}
		})
	}
	missing := rig.readRunReadsV2(t, "NOPE", "commit="+specResultsCommit)
	if refusal := decodeBody[refusalAnswer](t, missing); missing.Code != http.StatusNotFound || refusal.Code != apicode.ProjectNotFound.Name() {
		t.Fatalf("a project that does not exist answered %d %s, want 404 %s",
			missing.Code, missing.Body.String(), apicode.ProjectNotFound.Name())
	}
	if most := rig.runReadsPageV2(t, specResultsProject, fmt.Sprintf("commit=%s&limit=%d", specResultsCommit, maxListLimit)); most.Limit != maxListLimit {
		t.Fatalf("at limit %d the read answered limit %d", maxListLimit, most.Limit)
	}
	past := rig.readRunReadsV2(t, specResultsProject, fmt.Sprintf("commit=%s&limit=%d", specResultsCommit, maxListLimit+1))
	if refusal := decodeBody[refusalAnswer](t, past); past.Code != http.StatusBadRequest || refusal.Code != apicode.InvalidLimit.Name() {
		t.Fatalf("at limit %d the read answered %d %s, want 400 %s", maxListLimit+1, past.Code, past.Body.String(), apicode.InvalidLimit.Name())
	}
}

// TestAReadOnlyTokenReadsTheV2RunReadsAndAResultsTokenIsRefusedThem: the read is a read of the
// read class, so a read-only token is served it, as it is the /api/v2 results read; a results
// token writes results and reads nothing, so the route refuses it 403 RESULTS_ONLY_TOKEN before
// its handler, as every /api/v2 route but the results write does, its own project's reads
// included.
func TestAReadOnlyTokenReadsTheV2RunReadsAndAResultsTokenIsRefusedThem(t *testing.T) {
	t.Parallel()
	rig := newSpecResultsRig(t)
	seed := runReadSeed{runReadOf(specResultsProject, specResultsRepository, specResultsCommit, 4, 1), time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)}
	refuseRunReads(t, rig, seed)
	path := fmt.Sprintf("%s?commit=%s", v2RunReadsPath(specResultsProject), specResultsCommit)

	reader := newBrokerCaller(t)
	const token = "a-read-only-token-of-the-run-reads"
	rig.broker.Says(token, readOnlyToken(reader.jkt))
	response := rig.serve(reader.presenting(t, http.MethodGet, path, token, nil))
	if response.Code != http.StatusOK {
		t.Fatalf("a read-only token's read answered %d %s, want 200", response.Code, response.Body.String())
	}
	read := decodeBody[page[wireRunRead]](t, response)
	if read.Total != 1 || len(read.Items) != 1 || read.Items[0].RunID != strconv.FormatInt(seed.read.RunID, 10) {
		t.Fatalf("a read-only token read %+v, want the one recorded read, run %d", read, seed.read.RunID)
	}

	refused := rig.serve(rig.caller.presenting(t, http.MethodGet, path, rig.token(nil), nil))
	if why := notTheGatesRefusal(refused, apicode.ResultsOnlyToken.Name(), ""); why != "" {
		t.Fatalf("a results token's read %s, want 403 %s", why, apicode.ResultsOnlyToken.Name())
	}
}
