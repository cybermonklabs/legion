//go:build testhooks

package checks_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	dependencyCommitPulls        = "a commit's pull requests"
	dependencyHistory            = "a pull request's history"
	dependencyOnBranch           = "a commit on a branch"
	dependencyHolds              = "a merge a commit holds"
	dependencyDefaultBranch      = "the repository's default branch"
	dependencyCheckRuns          = "a head's check runs"
	dependencyStoredHeads        = "the pull request heads stored at a commit"
	dependencyIssueRepository    = "the repository an issue resolves to"
	dependencyIssueHeads         = "the pull request heads of an issue"
	dependencyIssueMerges        = "the merges of an issue"
	dependencyLinkedRepositories = "the repositories an issue links"
	dependencyLanding            = "the landing of a branch"
	dependencyMergedPull         = "a merged pull request"
	dependencyDeploys            = "the current deploys of a repository"
	resultsCauseMessage          = "dispatch: a results read could not learn a fact its answer rests on"
	stillUnprovenCause           = "no read of the pull request has proved its credit"
	noMergeTimeCause             = "the merged pull request holds no time of merge, and the current rule already read it"
)

type earlierWant struct {
	id        string
	from, to  time.Time
	errorPart string
}

func earlierAt(id string, at time.Time, errorPart string) earlierWant {
	return earlierWant{id: id, from: at, to: at, errorPart: errorPart}
}

func wantEarlier(t *testing.T, lines []map[string]any, logID string, want causeWant, earlier earlierWant) {
	t.Helper()
	for _, line := range causeLines(lines, logID, want) {
		at, err := time.Parse(time.RFC3339Nano, fmt.Sprint(line["earlier_at"]))
		text, _ := line["earlier_error"].(string)
		if line["earlier_log_id"] == earlier.id && err == nil && !at.Before(earlier.from.Truncate(time.Microsecond)) &&
			!at.After(earlier.to) && strings.Contains(text, earlier.errorPart) {
			return
		}
	}
	var written []string
	for _, line := range lines {
		written = append(written, fmt.Sprint(line))
	}
	t.Errorf("no line at Info or above names log_id %s, the dependency %q, %v and an error holding %q, and the earlier read %s "+
		"made from %v to %v whose error holds %q; the read wrote:\n%s",
		logID, want.dependency, want.fields, want.errorPart, earlier.id, earlier.from, earlier.to, earlier.errorPart, strings.Join(written, "\n"))
}

type diagnosticsRig struct {
	*discoveryRig
	logged *logtest.Buffer
}

func newDiagnosticsRig(t *testing.T, appKey, project string, configure func(*testserver.TestServerOptions)) *diagnosticsRig {
	t.Helper()
	logged := &logtest.Buffer{}
	logger := slog.New(slog.NewJSONHandler(logged, nil))
	rig := newDiscoveryRigWith(t, appKey, project, func(options *testserver.TestServerOptions) {
		options.Logger = logger
		if configure != nil {
			configure(options)
		}
	})
	return &diagnosticsRig{discoveryRig: rig, logged: logged}
}

func legacyServing(configure func(*testserver.TestServerOptions)) func(*testserver.TestServerOptions) {
	return func(options *testserver.TestServerOptions) {
		options.StagedCI = true
		if configure != nil {
			configure(options)
		}
	}
}

func (r *diagnosticsRig) another(t *testing.T, project, verification string) *diagnosticsRig {
	t.Helper()
	other := *r.discoveryRig
	other.issue = testserver.IssueInRepository(t, r.stack.rig.Handler, project, parityRepo, "Other work whose commits GitHub is asked about").Key
	other.ids, other.names = map[string]string{}, map[string]string{}
	other.Upload(t, verification)
	return &diagnosticsRig{discoveryRig: &other, logged: r.logged}
}

func (r *diagnosticsRig) readLogged(t *testing.T, caller discoveryCaller, what string) (apitest.IssueResults, string, []map[string]any) {
	t.Helper()
	mark := r.logged.Len()
	read, _ := r.Read(t, caller, what)
	lines := logtest.JSONLines(t, r.logged.String()[mark:])
	return read, r.logID(t, lines), lines
}

func (r *diagnosticsRig) beside(t *testing.T) *diagnosticsRig {
	t.Helper()
	logged := &logtest.Buffer{}
	stack := r.identity.stackWith(t, "the second Dispatch", parityWriterToken, func(options *testserver.TestServerOptions) {
		options.Store, options.Logger = r.stack.rig.Database, slog.New(slog.NewJSONHandler(logged, nil))
	})
	github := &discoveryGitHub{asked: map[string]int{}, answers: map[string]discoveryAnswer{}}
	stack.github.intercepts(github.intercept)
	return &diagnosticsRig{
		discoveryRig: &discoveryRig{
			identity: r.identity, stack: stack, served: stack.rig.Served, caller: r.caller, clock: r.clock,
			github: github, issue: r.issue, ids: r.ids, names: r.names,
		},
		logged: logged,
	}
}

func (r *diagnosticsRig) logID(t *testing.T, lines []map[string]any) string {
	t.Helper()
	path := "/api/v1/issues/" + r.issue + "/results"
	for _, line := range slices.Backward(lines) {
		if line["msg"] != accesslog.Message || line["path"] != path {
			continue
		}
		id, _ := line["log_id"].(string)
		if id == "" {
			t.Fatalf("the request line of the read of %s names no log_id: %v", r.issue, line)
		}
		return id
	}
	t.Fatalf("the log holds no request line of a read of %s", r.issue)
	return ""
}

func wantCause(t *testing.T, lines []map[string]any, logID string, want causeWant) {
	t.Helper()
	if len(causeLines(lines, logID, want)) > 0 {
		return
	}
	var written []string
	for _, line := range lines {
		written = append(written, fmt.Sprint(line))
	}
	t.Errorf("no line at Info or above names log_id %s, the dependency %q, %v and an error holding %q; the read wrote:\n%s",
		logID, want.dependency, want.fields, want.errorPart, strings.Join(written, "\n"))
}

func wantCauseOnceFor(t *testing.T, lines []map[string]any, logID string, want causeWant, checks ...string) {
	t.Helper()
	found := causeLines(lines, logID, want)
	if len(found) != 1 {
		t.Errorf("%d lines at Info or above name log_id %s, the dependency %q, %v and an error holding %q, want one; they are:\n%v",
			len(found), logID, want.dependency, want.fields, want.errorPart, found)
		return
	}
	listed, _ := found[0]["checks"].([]any)
	named := make([]string, len(listed))
	for index, check := range listed {
		named[index] = fmt.Sprint(check)
	}
	slices.Sort(named)
	slices.Sort(checks)
	if !slices.Equal(named, checks) {
		t.Errorf("the line of the dependency %q whose error holds %q names the checks %q, want %q", want.dependency, want.errorPart, named, checks)
	}
}

func wantNotKnown(t *testing.T, read apitest.IssueResults, check string) {
	t.Helper()
	answered := apitest.CheckOf(t, read, check)
	if answered.PassStands.Answer == model.PassStandsUnknown || answered.CI != nil && answered.CI.State == model.CIStateUnread {
		return
	}
	for _, result := range answered.Results {
		if result.CommitStands != nil && result.CommitStands.Answer == model.CommitUnknown {
			return
		}
	}
	t.Errorf("%s reads known (pass %s), want it not known for the planted failure", check, passText(answered.PassStands))
}

func wantReadFailed(t *testing.T, read apitest.IssueResults, check string) {
	t.Helper()
	answered := apitest.CheckOf(t, read, check)
	stands := answered.PassStands
	if stands.Answer == model.PassStandsUnknown && stands.Reason == model.PassStandsReasonReadFailed {
		return
	}
	for _, subject := range stands.Subjects {
		if subject.Answer == model.PassStandsUnknown && subject.Reason == model.PassSubjectReasonReadFailed {
			return
		}
	}
	for _, result := range answered.Results {
		if result.CommitStands != nil && result.CommitStands.Answer == model.CommitUnknown && result.CommitStands.Reason == model.ReasonReadFailed {
			return
		}
	}
	t.Errorf("%s reads pass %s at %v, want it unknown for %s", check, passText(stands), subjectTexts(stands), model.ReasonReadFailed)
}

func holdUntilGivenUp(t *testing.T, rig *diagnosticsRig, matches func(r *http.Request, key string) bool) {
	ended := make(chan struct{})
	testcleanup.Add(t, func() { close(ended) })
	rig.github.Holds(func(_ http.ResponseWriter, r *http.Request, key string) bool {
		if !matches(r, key) {
			return false
		}
		select {
		case <-r.Context().Done():
		case <-ended:
		}
		return true
	})
}

func answerWith(rig *diagnosticsRig, answer discoveryAnswer, matches func(r *http.Request, key string) bool) {
	rig.github.Holds(func(w http.ResponseWriter, r *http.Request, key string) bool {
		if !matches(r, key) {
			return false
		}
		answer.Write(w)
		return true
	})
}

func failRead(rig *diagnosticsRig, dependency string) {
	rig.served.ResultsReadContext = func(ctx context.Context, read string) context.Context {
		if read != dependency {
			return ctx
		}
		failing, cancel := context.WithCancel(ctx)
		cancel()
		return failing
	}
}

func loopParentChain(t *testing.T, rig *diagnosticsRig) {
	t.Helper()
	ctx := context.Background()
	pool := rig.stack.rig.Database.Pool
	var project string
	if err := pool.QueryRow(ctx, `select project_key from issues where key = $1`, rig.issue).Scan(&project); err != nil {
		t.Fatalf("read the project of %s: %v", rig.issue, err)
	}
	response := apitest.DispatchRequest(t, rig.stack.rig.Handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": project, "title": "Its parent"}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create the parent of %s: status=%d body=%s", rig.issue, response.Code, response.Body.String())
	}
	other := apitest.DecodeBody[model.Issue](t, response).Key
	for _, link := range [][2]string{{rig.issue, other}, {other, rig.issue}} {
		if _, err := pool.Exec(ctx, `update issues set repo = null, parent_key = $2 where key = $1`, link[0], link[1]); err != nil {
			t.Fatalf("make %s the parent of %s: %v", link[1], link[0], err)
		}
	}
	if _, err := refs.IssueRepository(ctx, pool, rig.issue); err == nil {
		t.Fatalf("setup: the repository of %s resolved through a loop, want the resolve refused", rig.issue)
	}
}

func clearRepository(t *testing.T, rig *diagnosticsRig) {
	t.Helper()
	ctx := context.Background()
	pool := rig.stack.rig.Database.Pool
	for _, statement := range []string{
		`update projects set default_repo = null where key = (select project_key from issues where key = $1)`,
		`update issues set repo = null where key = $1`,
	} {
		if _, err := pool.Exec(ctx, statement, rig.issue); err != nil {
			t.Fatalf("clear the repository of %s: %v", rig.issue, err)
		}
	}
	if repo, err := refs.IssueRepository(ctx, pool, rig.issue); err != nil || repo != nil {
		t.Fatalf("setup: %s resolves to %v (%v), want no repository", rig.issue, repo, err)
	}
}

const diagnosticsTimeout = 2 * time.Second

var githubDeadlineCause = core.ErrResultsGitHubDeadline.Error()

const stoppedDeadline = 4 * time.Second

func storeDiagnosticBranch(t *testing.T, database *store.Store, repo, commit string, onBranch bool, at time.Time) {
	t.Helper()
	ctx := t.Context()
	const tip = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
	if err := delivery.RecordDefaultBranch(ctx, database.Pool, repo, "main", at, "push"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := delivery.RecordBranchTip(ctx, database.Pool, repo, "main", tip, at); err != nil {
		t.Fatal(err)
	}
	if err := delivery.RecordCommitOnBranch(ctx, database.Pool, repo, "main", commit, onBranch, tip, at); err != nil {
		t.Fatal(err)
	}
}

func storeTimelessMerge(t *testing.T, rig *diagnosticsRig) {
	t.Helper()
	apitest.WriteKnownMergeOnBase(t, rig.stack.rig.Database, parityRepo, 52, strings.Repeat("c7", 20), rig.issue, "main", strings.Repeat("c8", 20))
	if _, err := rig.stack.rig.Database.Pool.Exec(t.Context(),
		`update pull_request_heads set merged_at = null where repo = $1 and number = 52`, parityRepo); err != nil {
		t.Fatalf("store the merge of #52 with no time: %v", err)
	}
}

func storeDiagnosticUnread(t *testing.T, rig *diagnosticsRig, fact delivery.MissingFact, failure string) earlierWant {
	t.Helper()
	writer := "writer-of-" + rig.issue
	from := time.Now()
	if err := delivery.StoreUnread(t.Context(), rig.stack.rig.Database.Pool, fact, delivery.UnreadReadFailed,
		writer, errors.New(failure)); err != nil {
		t.Fatal(err)
	}
	return earlierWant{id: writer, from: from, to: time.Now(), errorPart: failure}
}

func recordDiagnosticKeyless(t *testing.T, rig *diagnosticsRig, name, check, commit string) {
	t.Helper()
	handler, _, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Store: rig.stack.rig.Database})
	result := testserver.RecordStored(t, handler, rig.issue, check, commit)
	rig.ids[name], rig.names[result.ID] = result.ID, name
}

func mints(_ *http.Request, key string) bool { return strings.HasPrefix(key, parityToken) }

const diagnosticsOnMain = "cacacacacacacacacacacacacacacacacacacaca"

// TestEachNotKnownAnswerNamesItsCause checks that an unknown answer logs the fact it
// needs and, for a stored failure, the writer that left it unread.
func TestEachNotKnownAnswerNamesItsCause(t *testing.T) {
	t.Parallel()
	appKey := apitest.FixtureAppPEM(t)
	unheaded := func(t *testing.T, project string, configure func(*testserver.TestServerOptions)) *diagnosticsRig {
		t.Helper()
		rig := newDiagnosticsRig(t, appKey, project, configure)
		rig.Upload(t, siblingChecks)
		storeParityHead(t, rig.stack.rig.Database, 41, apitest.HeadCommit, rig.issue, rig.clock.Now().Add(-time.Hour))
		rig.Record(t, passAtHead, "k1", "pass", apitest.HeadCommit)
		rig.Record(t, failAtHead, "k3", "fail", apitest.HeadCommit)
		recordDiagnosticKeyless(t, rig, passAtUnheaded, "k1", unheadedCommit)
		recordDiagnosticKeyless(t, rig, passAtSecond, "k1", secondUnheadedCommit)
		return rig
	}
	onMain := func(t *testing.T, project string, configure func(*testserver.TestServerOptions)) *diagnosticsRig {
		t.Helper()
		rig := newDiagnosticsRig(t, appKey, project, configure)
		rig.Upload(t, parityDefaultBranchCheck)
		if err := delivery.RecordDefaultBranch(t.Context(), rig.stack.rig.Database.Pool, parityRepo, "main", rig.clock.Now(), "push"); err != nil {
			t.Fatal(err)
		}
		recordDiagnosticKeyless(t, rig, "d1's pass on main", "d1", diagnosticsOnMain)
		return rig
	}
	withTimeout := func(options *testserver.TestServerOptions) { options.GitHubRequestTimeout = diagnosticsTimeout }
	stopped := func(options *testserver.TestServerOptions) {
		options.GitHubRequestTimeout, options.ResultsGitHubDeadline = githubapp.RequestTimeout, stoppedDeadline
	}
	compares := func(base string) func(*http.Request, string) bool {
		return func(r *http.Request, key string) bool {
			side, _ := compareSides(r)
			return key == parityCompare+" of "+parityRepo && side == base
		}
	}
	keyed := func(want string) func(*http.Request, string) bool {
		return func(_ *http.Request, key string) bool { return key == want }
	}
	unread := func(makeRig func(*testing.T) (*diagnosticsRig, string), fact delivery.MissingFact, failure string) func(*testing.T) (*diagnosticsRig, string, earlierWant) {
		return func(t *testing.T) (*diagnosticsRig, string, earlierWant) {
			rig, check := makeRig(t)
			return rig, check, storeDiagnosticUnread(t, rig, fact, failure)
		}
	}
	pulls := delivery.MissingFact{Kind: delivery.FactCommitPulls, Repo: parityRepo, Commit: unheadedCommit}
	branch := delivery.MissingFact{Kind: delivery.FactDefaultBranch, Repo: parityRepo}
	onBranch := delivery.MissingFact{Kind: delivery.FactOnBranch, Repo: parityRepo, Branch: "main", Commit: diagnosticsOnMain}
	commitPulls := causeWant{dependencyCommitPulls, map[string]any{"repo": parityRepo, "commit": unheadedCommit}, "stored the fact unread"}
	defaultBranch := causeWant{dependencyDefaultBranch, map[string]any{"repo": parityRepo}, "stored the fact unread"}
	branchCompare := causeWant{dependencyOnBranch, map[string]any{"repo": parityRepo, "branch": "main", "commit": diagnosticsOnMain}, "stored the fact unread"}
	history := causeWant{dependencyHistory, map[string]any{"repo": parityRepo, "number": float64(62)}, "proved its credit"}
	unheadedCheck := func(project string) func(*testing.T) (*diagnosticsRig, string) {
		return func(t *testing.T) (*diagnosticsRig, string) { return unheaded(t, project, nil), "k1" }
	}
	coveredCheck := func(project string) func(*testing.T) (*diagnosticsRig, string) {
		return func(t *testing.T) (*diagnosticsRig, string) {
			rig := unheaded(t, project, nil)
			for _, commit := range []string{unheadedCommit, secondUnheadedCommit} {
				if err := delivery.RecordCommitPullCoverage(t.Context(), rig.stack.rig.Database.Pool,
					parityRepo, commit, "read", rig.clock.Now()); err != nil {
					t.Fatal(err)
				}
			}
			return rig, "k1"
		}
	}
	mainCheck := func(project string) func(*testing.T) (*diagnosticsRig, string) {
		return func(t *testing.T) (*diagnosticsRig, string) { return onMain(t, project, nil), "d1" }
	}
	unreadHead := func(project, failure string) func(*testing.T) (*diagnosticsRig, string, earlierWant) {
		return func(t *testing.T) (*diagnosticsRig, string, earlierWant) {
			rig := unheaded(t, project, nil)
			storeUnattributedHead(t, rig.stack.rig.Database, 62, unheadedCommit)
			return rig, "k1", storeDiagnosticHeadFailure(t, rig, 62, "the-attribution-writer", failure)
		}
	}
	storedHead := causeWant{dependencyStoredHeads, map[string]any{"repo": parityRepo, "commit": unheadedCommit, "number": float64(62)}, "incomplete"}

	for _, row := range []struct {
		name         string
		caller       discoveryCaller
		plant        func(t *testing.T) (*diagnosticsRig, string)
		plantEarlier func(t *testing.T) (*diagnosticsRig, string, earlierWant)
		want         causeWant
		bound        time.Duration
	}{
		{name: "a writer's default branch read answered 500",
			plantEarlier: unread(coveredCheck("CDA"), branch, "GitHub answered 500"), want: defaultBranch},
		{name: "a writer's default branch read was rate-limited",
			plantEarlier: unread(coveredCheck("CDB"), branch, "GitHub rate-limited this read"), want: defaultBranch},
		{name: "a stored row at the commit an earlier read left incomplete",
			plantEarlier: func(t *testing.T) (*diagnosticsRig, string, earlierWant) {
				rig := newDiagnosticsRig(t, appKey, "CDD", nil)
				rig.Upload(t, siblingChecks)
				storeParityHead(t, rig.stack.rig.Database, 41, apitest.HeadCommit, rig.issue, rig.clock.Now().Add(-time.Hour))
				rig.Record(t, passAtHead, "k1", "pass", apitest.HeadCommit)
				rig.namesUnattributedPull()
				rig.github.Answer(messagesKey(parityRepo, 62), discoveryServerError)
				mark, at := rig.logged.Len(), rig.clock.Now()
				rig.Record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
				id := rig.logID(t, logtest.JSONLines(t, rig.logged.String()[mark:]))
				earlier := earlierAt(id, at, "PR #62")
				rig.github.Answer(pullsKey(parityRepo, unheadedCommit), discoveryAnswered("[]"))
				rig.clock.advance(time.Minute)
				return rig, "k1", earlier
			},
			want: storedHead},
		{name: "a writer's read of the commit's pull requests answered 502",
			plantEarlier: unread(unheadedCheck("CDF"), pulls, "GitHub answered 502"), want: commitPulls},
		{name: "a writer's read of the commit's pull requests was rate-limited",
			plantEarlier: unread(unheadedCheck("CDG"), pulls, "GitHub rate-limited this read"), want: commitPulls},
		{name: "a writer's read of the commit's pull requests timed out",
			plantEarlier: unread(unheadedCheck("CDH"), pulls, "deadline exceeded"), want: commitPulls},
		{name: "a writer's history read answered 502 at every attempt",
			plantEarlier: unreadHead("CDI", "GitHub answered 502"), want: storedHead},
		{name: "a writer's history read timed out",
			plantEarlier: unreadHead("CDJ", "deadline exceeded"), want: storedHead},
		{name: "a writer's history read behind a moved head answered 500",
			plantEarlier: unread(unheadedCheck("CDK"), pulls, "PR #62 commit list: GitHub answered 500"), want: commitPulls},
		{name: "a writer's history behind a moved head reached the commit cap",
			plantEarlier: unread(unheadedCheck("CEM"), pulls, "PR #62 history reached the cap of 10000"), want: commitPulls},
		{name: "a read-only caller reads the writer's failed coverage",
			caller: discoveryReadOnly, plantEarlier: unread(unheadedCheck("CDL"), pulls, "GitHub answered 502"), want: commitPulls},
		{name: "the read of the issue's pull request heads fails",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := unheaded(t, "CDN", nil)
				failRead(rig, dependencyIssueHeads)
				return rig, "k1"
			},
			want: causeWant{dependencyIssueHeads, map[string]any{}, "canceled"}},
		{name: "an unproven head whose writer's history read answered 502",
			plantEarlier: func(t *testing.T) (*diagnosticsRig, string, earlierWant) {
				rig := newDiagnosticsRig(t, appKey, "CDO", nil)
				rig.Upload(t, parityBeforeMergeCheck)
				rig.Record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
				storeUnprovenHead(t, rig.stack.rig.Database, parityRepo, 62, "open", unheadedCommit, rig.issue)
				return rig, "k1", storeDiagnosticHeadFailure(t, rig, 62, "the-attribution-writer", "GitHub answered 502")
			},
			want: history},
		{name: "the resolve of the issue's repository fails",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := unheaded(t, "CDQ", nil)
				loopParentChain(t, rig)
				return rig, "k1"
			},
			want: causeWant{dependencyIssueRepository, map[string]any{}, "deeper than"}},
		{name: "a check names no basis after the writer's repository read answered 500",
			plantEarlier: unread(func(t *testing.T) (*diagnosticsRig, string) {
				rig := newDiagnosticsRig(t, appKey, "CDR", nil)
				rig.Upload(t, parityBeforeMergeCheck)
				recordDiagnosticKeyless(t, rig, passAtUnheaded, "k1", unheadedCommit)
				if err := delivery.RecordCommitPullCoverage(t.Context(), rig.stack.rig.Database.Pool,
					parityRepo, unheadedCommit, "read", rig.clock.Now()); err != nil {
					t.Fatal(err)
				}
				return rig, "k1"
			}, branch, "GitHub answered 500"), want: defaultBranch},
		{name: "the read of the issue's merges fails",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := onMain(t, "CDS", nil)
				failRead(rig, dependencyIssueMerges)
				return rig, "d1"
			},
			want: causeWant{dependencyIssueMerges, map[string]any{"repo": parityRepo}, "canceled"}},
		{name: "the read of the repositories the issue links fails",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := onMain(t, "CDT", nil)
				failRead(rig, dependencyLinkedRepositories)
				return rig, "d1"
			},
			want: causeWant{dependencyLinkedRepositories, map[string]any{}, "canceled"}},
		{name: "the issue's merge names no base branch",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := onMain(t, "CDU", nil)
				apitest.WriteKnownMergeOnBase(t, rig.stack.rig.Database, parityRepo, 51, apitest.HeadCommit, rig.issue, "", apitest.MergeCommit)
				return rig, "d1"
			},
			want: causeWant{dependencyMergedPull, map[string]any{"repo": parityRepo, "number": float64(51)}, "base branch"}},
		{name: "the read of the landing of the branch the issue merged into fails",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := onMain(t, "CDV", nil)
				apitest.WriteKnownMergeOnBase(t, rig.stack.rig.Database, parityRepo, 51, apitest.HeadCommit, rig.issue, "release", apitest.MergeCommit)
				failRead(rig, dependencyLanding)
				return rig, "d1"
			},
			want: causeWant{dependencyLanding, map[string]any{"repo": parityRepo, "branch": "release"}, "canceled"}},
		{name: "whether the commit holds the issue's merge answers 502",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := onMain(t, "CDW", nil)
				storeDiagnosticBranch(t, rig.stack.rig.Database, parityRepo, diagnosticsOnMain, true, rig.clock.Now())
				apitest.WriteKnownMergeOnBase(t, rig.stack.rig.Database, parityRepo, 51, apitest.HeadCommit, rig.issue, "main", apitest.MergeCommit)
				answerWith(rig, discoveryBadGateway, compares(diagnosticsOnMain))
				return rig, "d1"
			},
			want: causeWant{dependencyHolds, map[string]any{"repo": parityRepo, "commit": diagnosticsOnMain, "merge": apitest.MergeCommit}, "502"}},
		{name: "a merge time the current rule already offered, after an earlier read GitHub answered 404",
			plantEarlier: func(t *testing.T) (*diagnosticsRig, string, earlierWant) {
				rig := onMain(t, "CEK", nil)
				storeDiagnosticBranch(t, rig.stack.rig.Database, parityRepo, diagnosticsOnMain, true, rig.clock.Now())
				if err := delivery.RecordCommitPullCoverage(t.Context(), rig.stack.rig.Database.Pool,
					parityRepo, diagnosticsOnMain, "read", rig.clock.Now()); err != nil {
					t.Fatal(err)
				}
				apitest.WriteKnownMergeOnBase(t, rig.stack.rig.Database, parityRepo, 51, apitest.HeadCommit, rig.issue, "main", apitest.MergeCommit)
				storeTimelessMerge(t, rig)
				stamp := storeDiagnosticUnread(t, rig, delivery.MissingFact{Kind: delivery.FactPullRequest, Repo: parityRepo, Number: 52},
					"GitHub answered 404: pull request not found")
				return rig, "d1", stamp
			},
			want: causeWant{dependencyMergedPull, map[string]any{"repo": parityRepo, "number": float64(52)}, "current rule"}},
		{name: "the branch answer read on a context that ended",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := onMain(t, "CDX", nil)
				failRead(rig, dependencyOnBranch)
				return rig, "d1"
			},
			want: causeWant{dependencyOnBranch, map[string]any{"repo": parityRepo, "branch": "main", "commit": diagnosticsOnMain}, "canceled"}},
		{name: "a writer's branch compare was refused",
			plantEarlier: unread(mainCheck("CEI"), onBranch, "GitHub cannot read the repository"), want: branchCompare},
		{name: "a writer's branch compare answered 502",
			plantEarlier: unread(mainCheck("CDY"), onBranch, "GitHub answered 502"), want: branchCompare},
		{name: "a writer's branch compare was rate-limited",
			plantEarlier: unread(mainCheck("CDZ"), onBranch, "GitHub rate-limited this read"), want: branchCompare},
		{name: "a writer's branch compare timed out",
			plantEarlier: unread(mainCheck("CEA"), onBranch, "deadline exceeded"), want: branchCompare},
		{name: "the head's check runs answer 500",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := newDiagnosticsRig(t, appKey, "CEB", legacyServing(nil))
				rig.Upload(t, apitest.CiCheckBlock("c1", apitest.CiCheckKept))
				storeParityHead(t, rig.stack.rig.Database, 41, apitest.HeadCommit, rig.issue, rig.clock.Now().Add(-time.Hour))
				rig.github.Answer(parityCheckRuns+" of "+parityRepo, discoveryServerError)
				return rig, "c1"
			},
			want: causeWant{dependencyCheckRuns, map[string]any{"repo": parityRepo, "commit": apitest.HeadCommit}, "500"}},
		{name: "the head's check runs time out",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := newDiagnosticsRig(t, appKey, "CEC", legacyServing(withTimeout))
				rig.Upload(t, apitest.CiCheckBlock("c1", apitest.CiCheckKept))
				storeParityHead(t, rig.stack.rig.Database, 41, apitest.HeadCommit, rig.issue, rig.clock.Now().Add(-time.Hour))
				holdUntilGivenUp(t, rig, keyed(parityCheckRuns+" of "+parityRepo))
				return rig, "c1"
			},
			want: causeWant{dependencyCheckRuns, map[string]any{"repo": parityRepo, "commit": apitest.HeadCommit}, "deadline exceeded"}},
		{name: "the read of the repository's current deploys fails",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := newDiagnosticsRig(t, appKey, "CED", nil)
				rig.Upload(t, ":::check{#live when=\"default_branch\" subject=\"production\" program=\"worker\"}\nThe worker answers.\n:::\n")
				failRead(rig, dependencyDeploys)
				return rig, "live"
			},
			want: causeWant{dependencyDeploys, map[string]any{"repo": parityRepo}, "canceled"}},
		{name: "whether the commit holds the issue's merge never answers past the results read's GitHub deadline",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := onMain(t, "GDH", stopped)
				apitest.WriteKnownMergeOnBase(t, rig.stack.rig.Database, parityRepo, 51, apitest.HeadCommit, rig.issue, "main", apitest.MergeCommit)
				storeDiagnosticBranch(t, rig.stack.rig.Database, parityRepo, diagnosticsOnMain, true, rig.clock.Now())
				holdUntilGivenUp(t, rig, compares(diagnosticsOnMain))
				return rig, "d1"
			},
			bound: githubapp.RequestTimeout,
			want:  causeWant{dependencyHolds, map[string]any{"repo": parityRepo, "commit": diagnosticsOnMain, "merge": apitest.MergeCommit}, githubDeadlineCause}},
		{name: "the head's check runs never answer past the results read's GitHub deadline",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := newDiagnosticsRig(t, appKey, "GDI", legacyServing(stopped))
				rig.Upload(t, apitest.CiCheckBlock("c1", apitest.CiCheckKept))
				storeParityHead(t, rig.stack.rig.Database, 41, apitest.HeadCommit, rig.issue, rig.clock.Now().Add(-time.Hour))
				holdUntilGivenUp(t, rig, keyed(parityCheckRuns+" of "+parityRepo))
				return rig, "c1"
			},
			bound: core.CiReadDeadlineForTest, want: causeWant{dependencyCheckRuns, map[string]any{"repo": parityRepo, "commit": apitest.HeadCommit}, githubDeadlineCause}},
		{name: "the installation token the check runs' read waits on is never minted past the results read's GitHub deadline",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := newDiagnosticsRig(t, appKey, "GDJ", legacyServing(stopped))
				rig.Upload(t, apitest.CiCheckBlock("c1", apitest.CiCheckKept))
				storeParityHead(t, rig.stack.rig.Database, 41, apitest.HeadCommit, rig.issue, rig.clock.Now().Add(-time.Hour))
				holdUntilGivenUp(t, rig, mints)
				return rig, "c1"
			},
			bound: core.CiReadDeadlineForTest, want: causeWant{dependencyCheckRuns, map[string]any{"repo": parityRepo, "commit": apitest.HeadCommit}, githubDeadlineCause}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			caller := row.caller
			if caller.token == "" {
				caller = discoveryWriter
			}
			var rig *diagnosticsRig
			var check string
			var earlier *earlierWant
			if row.plantEarlier != nil {
				var named earlierWant
				rig, check, named = row.plantEarlier(t)
				earlier = &named
			} else {
				rig, check = row.plant(t)
			}
			began := time.Now()
			read, logID, lines := rig.readLogged(t, caller, "the read of "+row.name)
			if row.bound > 0 {
				if took := time.Since(began); took >= row.bound {
					t.Errorf("the read answered %s after it began, not before %s, the bound its dependency fails at without the results read's GitHub deadline (%s)",
						took.Round(time.Millisecond), row.bound, stoppedDeadline)
				}
			}
			if row.bound > 0 || earlier != nil {
				wantReadFailed(t, read, check)
			} else {
				wantNotKnown(t, read, check)
			}
			want := row.want
			if want.dependency == dependencyIssueHeads || want.dependency == dependencyIssueRepository ||
				want.dependency == dependencyIssueMerges || want.dependency == dependencyLinkedRepositories {
				want.fields["issue"] = rig.issue
			}
			if earlier == nil {
				wantCause(t, lines, logID, want)
				return
			}
			if logID == earlier.id {
				t.Fatalf("the read and the earlier read it rests on name one log_id %s, want one each", logID)
			}
			wantEarlier(t, lines, logID, want, *earlier)
		})
	}
	t.Run("two reads at once of two issues each name their own cause under their own log_id", func(t *testing.T) {
		t.Parallel()
		twoReadsAtOnce(t, appKey)
	})
	t.Run("a read GitHub answers before the results read's GitHub deadline meets no stop", func(t *testing.T) {
		t.Parallel()
		rig := onMain(t, "GDK", stopped)
		storeDiagnosticBranch(t, rig.stack.rig.Database, parityRepo, diagnosticsOnMain, true, rig.clock.Now())
		apitest.WriteKnownMergeOnBase(t, rig.stack.rig.Database, parityRepo, 51, apitest.HeadCommit, rig.issue, "main", apitest.MergeCommit)
		answerWith(rig, discoveryAnswered(`{"status":"behind"}`), compares(diagnosticsOnMain))
		before := rig.github.Snapshot()
		read, logID, lines := rig.readLogged(t, discoveryWriter, "the read GitHub answers in time")
		wantAsked(t, rig.github.Since(before), parityCompare+" of "+parityRepo, 1)
		if stands := apitest.CheckOf(t, read, "d1").PassStands; stands.Answer != model.PassStandsYes {
			t.Errorf("d1's pass stands %s, want yes: GitHub answered each read of it before the deadline", passText(stands))
		}
		for _, line := range lines {
			if text, _ := line["error"].(string); line["log_id"] == logID && strings.Contains(text, githubDeadlineCause) {
				t.Errorf("the read wrote a line naming the deadline's cause: %v", line)
			}
		}
	})
}

// TestARecordedResultsReadThroughEndsAtItsGitHubDeadline: a result recorded at a commit that heads
// no pull request Dispatch holds reads GitHub through for that commit's pull requests
// (readThroughPullRequests), and GitHub never answers that read, on a server whose GitHub client
// keeps production's bound of one call and whose GitHub deadline is stoppedDeadline, as the rows of
// TestEachNotKnownAnswerNamesItsCause in which GitHub never answers one route. The deadline cuts
// the one try in flight and no other starts, so the record answers before that bound, where three
// tries would hold it past the client's.
func TestARecordedResultsReadThroughEndsAtItsGitHubDeadline(t *testing.T) {
	t.Parallel()
	rig := newDiagnosticsRig(t, apitest.FixtureAppPEM(t), "GDM", func(options *testserver.TestServerOptions) {
		options.GitHubRequestTimeout, options.ResultsGitHubDeadline = githubapp.RequestTimeout, stoppedDeadline
	})
	rig.Upload(t, parityBeforeMergeCheck)
	pulls := pullsKey(parityRepo, unheadedCommit)
	holdUntilGivenUp(t, rig, func(_ *http.Request, key string) bool { return key == pulls })
	began := time.Now()
	rig.Record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
	if took := time.Since(began); took >= githubapp.RequestTimeout {
		t.Errorf("the record answered %s after it began, not before %s, one try's bound of the commit's pull requests, "+
			"which the read-through's GitHub deadline (%s) comes before", took.Round(time.Millisecond), githubapp.RequestTimeout, stoppedDeadline)
	}
	if asked := rig.github.Snapshot()[pulls]; asked != 1 {
		t.Errorf("the read-through asked GitHub for the commit's pull requests %d times, want 1: no try starts past its deadline", asked)
	}
}

// TestAStoredIncompleteRowNamesTheReadThatLeftIt checks that a second server reports
// the result writer's failed history read from the stored head and does not retry it.
func TestAStoredIncompleteRowNamesTheReadThatLeftIt(t *testing.T) {
	t.Parallel()
	first := newDiagnosticsRig(t, apitest.FixtureAppPEM(t), "CEM", nil)
	first.Upload(t, siblingChecks)
	storeParityHead(t, first.stack.rig.Database, 41, apitest.HeadCommit, first.issue, first.clock.Now().Add(-time.Hour))
	first.Record(t, passAtHead, "k1", "pass", apitest.HeadCommit)
	first.namesUnattributedPull()
	first.github.Answer(messagesKey(parityRepo, 62), discoveryServerError)
	mark, at := first.logged.Len(), first.clock.Now()
	first.Record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
	id := first.logID(t, logtest.JSONLines(t, first.logged.String()[mark:]))
	earlier := earlierAt(id, at, "PR #62")
	if asked := first.github.Snapshot()[messagesKey(parityRepo, 62)]; asked != 1 {
		t.Fatalf("the writer made %d history reads of #62, want one 500 response", asked)
	}
	settleAndQuiesce(t, first.stack.rig, first.stack.documentClock)

	second := first.beside(t)
	first.clock.advance(time.Minute)
	read, bID, bLines := second.readLogged(t, discoveryWriter, "the second Dispatch's read")
	wantReadFailed(t, read, "k1")
	wantEarlier(t, bLines, bID, causeWant{dependencyStoredHeads,
		map[string]any{"repo": parityRepo, "commit": unheadedCommit, "number": float64(62)}, "incomplete"}, earlier)
	if asked := second.github.Snapshot()[pullsKey(parityRepo, unheadedCommit)]; asked != 0 {
		t.Errorf("the second Dispatch asked GitHub for the pull requests of the commit %d times, want none", asked)
	}
}

const unreadRunsCommit = "cbcbcbcbcbcbcbcbcbcbcbcbcbcbcbcbcbcbcbcb"

// TestANotKnownSubjectsCheckRunFailureWritesItsCause checks that an unread subject names its
// cause even when another subject decides the check, but a pass and fail at one head is not a read failure.
func TestANotKnownSubjectsCheckRunFailureWritesItsCause(t *testing.T) {
	t.Parallel()
	appKey := apitest.FixtureAppPEM(t)
	failed := fmt.Sprintf("pull request 42 at %.7s", apitest.HeadCommit)
	t.Run("a subject whose check runs answer 500", func(t *testing.T) {
		records := apitest.NewListenerCIRig(t)
		rig := newDiagnosticsRig(t, appKey, "NSA", legacyServing(func(options *testserver.TestServerOptions) {
			options.CiRecords = records.Reader
		}))
		rig.Upload(t, apitest.CiCheckBlock("c1", apitest.CiCheckKept))
		storeParityHead(t, rig.stack.rig.Database, 42, apitest.HeadCommit, rig.issue, rig.clock.Now().Add(-time.Hour))
		storeParityHead(t, rig.stack.rig.Database, 41, unreadRunsCommit, rig.issue, rig.clock.Now().Add(-time.Hour))
		run := apitest.CompletedRun(1, apitest.CiCheckRun, "failure")
		rig.stack.github.listsRuns(apitest.HeadCommit, run)
		apitest.DeliverListenerCIRuns(t, records, parityRepo, 42, apitest.HeadCommit, []map[string]any{run})
		rig.github.Holds(func(w http.ResponseWriter, r *http.Request, key string) bool {
			if key != parityCheckRuns+" of "+parityRepo || r.PathValue("sha") != unreadRunsCommit {
				return false
			}
			discoveryServerError.Write(w)
			return true
		})
		read, logID, lines := rig.readLogged(t, discoveryWriter, "the read whose second subject's check runs answer 500")
		wantPass(t, read, "c1", model.PassStandsNo, failed+": no (fail)",
			fmt.Sprintf("pull request 41 at %.7s: unknown (read_failed)", unreadRunsCommit))
		wantCause(t, lines, logID, causeWant{dependencyCheckRuns, map[string]any{"repo": parityRepo, "commit": unreadRunsCommit}, "500"})
	})
	t.Run("an unproven subject with no result at its head", func(t *testing.T) {
		rig := newDiagnosticsRig(t, appKey, "NSB", nil)
		rig.Upload(t, parityBeforeMergeCheck)
		storeParityHead(t, rig.stack.rig.Database, 42, apitest.HeadCommit, rig.issue, rig.clock.Now().Add(-time.Hour))
		rig.Record(t, "k1's fail at 42's head", "k1", "fail", apitest.HeadCommit)
		storeUnprovenHead(t, rig.stack.rig.Database, parityRepo, 62, "open", unheadedCommit, rig.issue)
		stamp := storeDiagnosticHeadFailure(t, rig, 62, "the-history-writer", "GitHub answered 500")
		read, logID, lines := rig.readLogged(t, discoveryWriter, "the read whose second subject stays unproven")
		wantPass(t, read, "k1", model.PassStandsNo, failed+": no (fail)",
			fmt.Sprintf("pull request 62 at %.7s: unknown (read_failed)", unheadedCommit))
		wantEarlier(t, lines, logID, causeWant{dependencyHistory, map[string]any{"repo": parityRepo, "number": float64(62)}, "proved its credit"}, stamp)
	})
	t.Run("control: a subject unknown for pass_and_fail", func(t *testing.T) {
		rig := newDiagnosticsRig(t, appKey, "NSC", nil)
		rig.Upload(t, parityBeforeMergeCheck)
		storeParityHead(t, rig.stack.rig.Database, 42, apitest.HeadCommit, rig.issue, rig.clock.Now().Add(-time.Hour))
		storeParityHead(t, rig.stack.rig.Database, 62, unheadedCommit, rig.issue, rig.clock.Now().Add(-time.Hour))
		rig.Record(t, "k1's fail at 42's head", "k1", "fail", apitest.HeadCommit)
		rig.Record(t, "k1's pass at 62's head", "k1", "pass", unheadedCommit)
		rig.Record(t, "k1's fail at 62's head", "k1", "fail", unheadedCommit)
		loopParentChain(t, rig)
		read, logID, lines := rig.readLogged(t, discoveryWriter, "the read whose second subject holds a pass and a fail")
		wantPass(t, read, "k1", model.PassStandsNo, failed+": no (fail)",
			fmt.Sprintf("pull request 62 at %.7s: unknown (%s)", unheadedCommit, model.PassStandsReasonPassAndFail))
		for _, line := range lines {
			if line["msg"] == resultsCauseMessage && line["log_id"] == logID {
				t.Errorf("the read writes a cause line though no answer of k1 rests on a read that failed: %v", line)
			}
		}
		body, reader, err := rig.served.ReadIssueChecksView(t.Context(), rig.issue, core.NoCommitNamedForTest, false, nil, nil, core.ResultsView{})
		if err != nil || len(body.Checks) != 1 || reader == nil {
			t.Fatalf("read the issue's checks again: %+v, %v", body.Checks, err)
		}
		met, err := core.ComparisonAnswerMetIssueRepositoryCauseForTest(t.Context(), reader, &body.Checks[0], rig.issue)
		if err != nil || !met {
			t.Errorf("setup: k1's answer must encounter the failed resolve of %s: met=%t, err=%v", rig.issue, met, err)
		}
	})
}

func storeDiagnosticHeadFailure(t *testing.T, rig *diagnosticsRig, number int, writer, cause string) earlierWant {
	t.Helper()
	at := rig.clock.Now().Add(-time.Minute)
	stampStoredHead(t, rig.stack.rig.Database, parityRepo, number, writer, cause, at)
	return earlierAt(writer, at, cause)
}

func twoReadsAtOnce(t *testing.T, appKey string) {
	first := newDiagnosticsRig(t, appKey, "CEF", nil)
	first.Upload(t, parityBeforeMergeCheck)
	recordDiagnosticKeyless(t, first, passAtUnheaded, "k1", unheadedCommit)
	second := first.another(t, "CEG", parityBeforeMergeCheck)
	recordDiagnosticKeyless(t, second, passAtSecond, "k1", secondUnheadedCommit)
	firstStamp := storeDiagnosticUnread(t, first, delivery.MissingFact{
		Kind: delivery.FactCommitPulls, Repo: parityRepo, Commit: unheadedCommit}, "GitHub answered 502")
	secondStamp := storeDiagnosticUnread(t, second, delivery.MissingFact{
		Kind: delivery.FactCommitPulls, Repo: parityRepo, Commit: secondUnheadedCommit}, "GitHub answered 500")
	testserver.AwaitBackgroundWrites(t, first.served)
	arrived, release := make(chan struct{}, 2), make(chan struct{})
	free := sync.OnceFunc(func() { close(release) })
	defer free()
	first.served.ResultsReadContext = func(ctx context.Context, dependency string) context.Context {
		if dependency == dependencyCommitPulls {
			arrived <- struct{}{}
			select {
			case <-release:
			case <-ctx.Done():
			}
		}
		return ctx
	}
	mark := first.logged.Len()
	reads := []<-chan *httptest.ResponseRecorder{first.start(t, t.Context(), discoveryWriter), second.start(t, t.Context(), discoveryWriter)}
	for range 2 {
		testwait.Receive(t, "both readers to reach stored coverage", arrived)
	}
	free()
	for index, rig := range []*diagnosticsRig{first, second} {
		rig.Finish(t, testwait.Receive(t, "a read of the two", reads[index]), discoveryWriter, "a read of the two")
	}
	testserver.AwaitBackgroundWrites(t, first.served)
	lines := logtest.JSONLines(t, first.logged.String()[mark:])
	firstID, secondID := first.logID(t, lines), second.logID(t, lines)
	if firstID == secondID {
		t.Fatalf("the two reads name one log_id %s, want one each", firstID)
	}
	firstCause := causeWant{dependencyCommitPulls, map[string]any{"repo": parityRepo, "commit": unheadedCommit}, "stored the fact unread"}
	secondCause := causeWant{dependencyCommitPulls, map[string]any{"repo": parityRepo, "commit": secondUnheadedCommit}, "stored the fact unread"}
	wantEarlier(t, lines, firstID, firstCause, firstStamp)
	wantEarlier(t, lines, secondID, secondCause, secondStamp)
	if crossed := causeLines(lines, secondID, firstCause); len(crossed) > 0 {
		t.Errorf("the second read's log_id %s names the first read's cause: %v", secondID, crossed)
	}
	if crossed := causeLines(lines, firstID, secondCause); len(crossed) > 0 {
		t.Errorf("the first read's log_id %s names the second read's cause: %v", firstID, crossed)
	}
}
