//go:build testhooks

package checks_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/cirecord"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiMoveDelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/cichecks"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/verification"
	"github.com/sjawhar/envoy/internal/logtest"
)

func gateHeadOf(number int) string {
	if number == 70 {
		return apitest.HeadCommit
	}
	return fmt.Sprintf("7%039d", number)
}

var gateTwelveHeads = []int{70, 71, 72, 73, 74, 75, 76, 77, 78, 79, 80, 81}

func newTwelveHeadGateRig(t *testing.T) gateRig {
	t.Helper()
	r := newGateRig(t, ciEachHeadVerification)
	for _, number := range gateTwelveHeads {
		if number != 70 {
			apitest.WriteHead(t, api.ServerDepsForTest(r.served).Store, r.repo, number, gateHeadOf(number), "open", r.issue)
		}
	}
	return r
}

type countedEvidence struct {
	inner cievents.HeadsReader
	err   error
	mu    sync.Mutex
	reads map[string]int
	calls int
}

func (c *countedEvidence) Read(ctx context.Context, repo, sha string) (cievents.Head, error) {
	c.mu.Lock()
	c.calls++
	c.reads[repo+"@"+sha]++
	c.mu.Unlock()
	if c.err != nil {
		return cievents.Head{}, c.err
	}
	return c.inner.Read(ctx, repo, sha)
}

func (c *countedEvidence) ReadHeads(ctx context.Context, refs []cievents.HeadRef) ([]cievents.Head, error) {
	c.mu.Lock()
	c.calls++
	for _, ref := range refs {
		c.reads[ref.Repo+"@"+ref.SHA]++
	}
	c.mu.Unlock()
	if c.err != nil {
		return nil, c.err
	}
	return c.inner.ReadHeads(ctx, refs)
}

func (r gateRig) counted(err error) (gateRig, *countedEvidence, *logtest.Buffer) {
	evidence := &countedEvidence{inner: cievents.StoreReader{Queryer: api.ServerDepsForTest(r.served).Store.Pool}, err: err, reads: map[string]int{}}
	logs := &logtest.Buffer{}
	deps := (*api.ServerDepsForTest(r.served))
	deps.CIEvidence, deps.Logger = evidence, slog.New(slog.NewJSONHandler(logs, nil))
	r.gate = apiMoveDelivery.NewGateReader(deps, nil)
	return r, evidence, logs
}

func (r gateRig) gateCheckAt(t *testing.T, head, blockID string) displaymodel.CheckBlock {
	t.Helper()
	body, _, err := api.ServerReadIssueChecksForTest(api.GateReaderSForTest(r.gate), t.Context(), r.issue, head, false, apiMoveDelivery.NewCIGateForTest(r.repo, 70), nil)
	if err != nil {
		t.Fatalf("the gate's read of %s at %s: %v", r.issue, head, err)
	}
	for _, check := range body.Checks {
		if check.BlockID == blockID {
			return check
		}
	}
	t.Fatalf("the gate's read of %s at %s holds no check %s", r.issue, head, blockID)
	return displaymodel.CheckBlock{}
}

// TestTheGateAnswersCIFromTheRecordAndAsksGitHubForNone reads c1 at three of twelve open heads,
// each head's record holding the run of the row. The answer comes from Dispatch's CI record: a
// success passes, and a failure or a run still running fails, and GitHub is asked for no CI. No read
// writes the line that counts the reads of the listener's CI record, which only legacy serving reads.
func TestTheGateAnswersCIFromTheRecordAndAsksGitHubForNone(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		run     func(number int) map[string]any
		failing []string
	}{
		{"a success in the record", func(number int) map[string]any {
			return apitest.CompletedRun(int64(900+number), "go-checks", "success")
		}, nil},
		{"a failure in the record", func(number int) map[string]any {
			return apitest.CompletedRun(int64(900+number), "go-checks", "failure")
		}, []string{"c1"}},
		{"a run the record holds running", func(number int) map[string]any {
			return apitest.PendingRun(int64(900+number), "go-checks", "in_progress")
		}, []string{"c1"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, logs := newTwelveHeadGateRig(t).Logged()
			for _, number := range []int{70, 71, 72} {
				apitest.DeliverCIRuns(t, r.github.record, r.repo, gateHeadOf(number), []map[string]any{row.run(number)})
			}
			for _, number := range []int{70, 71, 72} {
				got, err := r.gate.ResultsAt(t.Context(), r.issue, gateHeadOf(number), r.repo, r.base, number)
				if err != nil || !got.Read || !slices.Equal(got.Failing, row.failing) {
					t.Errorf("#%d at its head: the gate answers %+v (%v); want read, failing %v", number, got, err, row.failing)
				}
			}
			if held := logs.Lines("dispatch: merge gate: read the listener's CI record at a head"); held != "" {
				t.Errorf("three reads at a head in event serving wrote the listener's read line: %s", held)
			}
			r.github.requireNoCIRead(t, "three reads at a head")
		})
	}
}

// TestTheGateReadsTheRecordByTheOneSelection: the gate answers c1 at #70's head from Dispatch's CI
// record alone, through the selection: a run of another App than the CI App proves nothing, the CI
// App's run passes, a pull request of the issue in another repository at the asked commit is read
// in that repository's record, a record that lacks the run's suite's facts or holds no row of the
// head reads no pass for record_undecided with the results still read, two runs of one suite that
// concluded otherwise with no recorded attempt read ambiguous, and a failed read of the record is a
// failed read, read_failed, which leaves the results not read. Each answer the record could not
// decide is logged with the head and the fact it lacks, and no other is; the failed read is logged
// once, with the check, the read that decided it and the CI read's failure. No row asks GitHub for
// CI.
func TestTheGateReadsTheRecordByTheOneSelection(t *testing.T) {
	t.Parallel()
	const line = "dispatch: merge gate: Dispatch's CI record cannot decide a check"
	const unreadLine = "dispatch: merge gate: a read that failed decides a check, so the issue's results are not read"
	otherApp := func() map[string]any {
		run := apitest.CompletedRun(81, "go-checks", "success")
		run["app"] = map[string]any{"id": 57789, "slug": "another-app"}
		return run
	}
	inSuite := func(run map[string]any, suite int64) map[string]any {
		run["check_suite"] = map[string]any{"id": suite}
		return run
	}
	for _, row := range []struct {
		name     string
		arrange  func(t *testing.T, r gateRig)
		readErr  error
		read     bool
		failing  []string
		ciCase   string
		reason   string
		fact     string
		infraHit bool
	}{
		{name: "another App's run of the name, and none of the CI App's", read: true, failing: []string{"c1"}, ciCase: core.CiCaseAbsentForTest,
			arrange: func(t *testing.T, r gateRig) {
				apitest.DeliverCIRuns(t, r.github.record, r.repo, apitest.HeadCommit, []map[string]any{otherApp()})
			}},
		{name: "the CI App's run of the name", read: true,
			arrange: func(t *testing.T, r gateRig) {
				apitest.DeliverCIRuns(t, r.github.record, r.repo, apitest.HeadCommit, []map[string]any{apitest.CompletedRun(81, "go-checks", "success")})
			}},
		{name: "a pull request in another repository at the asked commit, whose record holds a failure", read: true, failing: []string{"c1"}, infraHit: true,
			arrange: func(t *testing.T, r gateRig) {
				apitest.DeliverCIRuns(t, r.github.record, r.repo, apitest.HeadCommit, []map[string]any{apitest.CompletedRun(81, "go-checks", "success")})
				apitest.WriteHead(t, api.ServerDepsForTest(r.served).Store, "acme/infra", 9, apitest.HeadCommit, "merged", r.issue)
				apitest.DeliverCIRuns(t, r.github.record, "acme/infra", apitest.HeadCommit, []map[string]any{apitest.CompletedRun(82, "go-checks", "failure")})
			}},
		{name: "a record that lacks the run's suite's facts", read: true, failing: []string{"c1"}, ciCase: core.CiCaseRecordUndecidedForTest, reason: core.PassStandsReasonRecordUndecidedForTest,
			fact: "a gap of the record",
			arrange: func(t *testing.T, r gateRig) {
				deliverCIRunsAlone(t, r.github.record, r.repo, apitest.HeadCommit, []map[string]any{apitest.CompletedRun(81, "go-checks", "success")})
			}},
		{name: "no record of the head", read: true, failing: []string{"c1"}, ciCase: core.CiCaseRecordUndecidedForTest, reason: core.PassStandsReasonRecordUndecidedForTest,
			fact: "a gap of the record", arrange: func(*testing.T, gateRig) {}},
		{name: "two runs of one suite that concluded otherwise, with no recorded attempt", read: true, failing: []string{"c1"}, ciCase: cichecks.CaseAmbiguous,
			fact: "earlier attempts not recorded",
			arrange: func(t *testing.T, r gateRig) {
				apitest.DeliverCIRuns(t, r.github.record, r.repo, apitest.HeadCommit, []map[string]any{
					inSuite(apitest.CompletedRun(81, "go-checks", "failure"), 500), inSuite(apitest.CompletedRun(82, "go-checks", "success"), 500)})
			}},
		{name: "a failed read of the record", readErr: errors.New("the database did not answer"), failing: []string{"c1"},
			ciCase: core.CiCaseReadFailedForTest, reason: model.PassStandsReasonReadFailed,
			arrange: func(t *testing.T, r gateRig) {
				apitest.DeliverCIRuns(t, r.github.record, r.repo, apitest.HeadCommit, []map[string]any{apitest.CompletedRun(81, "go-checks", "success")})
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newGateRig(t, ciEachHeadVerification, "acme/infra")
			row.arrange(t, r)
			r, records, logs := r.counted(row.readErr)
			got, err := r.gate.ResultsAt(t.Context(), r.issue, apitest.HeadCommit, r.repo, r.base, 70)
			written := logs.String()
			if err != nil || got.Read != row.read || !slices.Equal(got.Failing, row.failing) {
				t.Errorf("the gate answers %+v (%v); want read %t, failing %v", got, err, row.read, row.failing)
			}
			if row.ciCase != "" {
				check := r.gateCheckAt(t, apitest.HeadCommit, "c1")
				if check.CI == nil || check.CI.Case != row.ciCase {
					t.Errorf("c1's ci at the head is %+v; want the case %s", check.CI, row.ciCase)
				}
				if row.reason != "" && (check.PassStands.Answer != model.PassStandsUnknown || check.PassStands.Reason != row.reason) {
					t.Errorf("c1's pass_stands at the head is %+v; want unknown for %s", check.PassStands, row.reason)
				}
			}
			if infra := records.reads["acme/infra@"+apitest.HeadCommit]; row.infraHit && infra != 1 {
				t.Errorf("the gate read acme/infra's record at the asked commit %d times; want once", infra)
			}
			var facts []string
			for _, logged := range logtest.JSONLines(t, written) {
				if logged["msg"] == line && logged["head"] == apitest.HeadCommit && logged["check_run"] == "go-checks" {
					facts = append(facts, fmt.Sprint(logged["fact"]))
				}
			}
			if row.fact == "" && len(facts) != 0 || row.fact != "" && !slices.Equal(facts, []string{row.fact}) {
				t.Errorf("the gate logged %q with the facts %v at the head; want %q", line, facts, row.fact)
			}
			var causes []string
			for _, logged := range logtest.JSONLines(t, written) {
				if logged["msg"] == unreadLine && logged["head"] == apitest.HeadCommit && logged["check"] == "c1" && logged["read"] == apiMoveDelivery.GateReadAtHeadForTest {
					causes = append(causes, fmt.Sprint(logged["cause"]))
				}
			}
			if row.read && len(causes) != 0 || !row.read && (len(causes) != 1 || !strings.HasPrefix(causes[0], "ci "+string(core.CiCaseReadFailedForTest)+" at "+apitest.HeadCommit)) {
				t.Errorf("the gate logged %q at the head with the causes %v; want none where the results are read, and one naming the CI read's failure where not", unreadLine, causes)
			}
			r.github.requireNoCIRead(t, "the gate's read at #70's head")
		})
	}
}

// TestTheGateReadsAnOldNameThroughTheMap: c1 names ciMapOldJob, a job CI renamed, and #70's record
// holds a passing run of its new name alone. While the CI checks map gives the old name no new one,
// the gate reads c1 absent and fails it; once the map in force gives it ciMapUnit, the new job's
// run passes c1 at the gate, as it does in the routes' reads.
func TestTheGateReadsAnOldNameThroughTheMap(t *testing.T) {
	t.Parallel()
	r := newGateRig(t, ciMapCheck)
	apitest.DeliverCIRuns(t, r.github.record, r.repo, apitest.HeadCommit, []map[string]any{apitest.CompletedRun(51, ciMapUnit, "success")})
	if got, err := r.gate.ResultsAt(t.Context(), r.issue, apitest.HeadCommit, r.repo, r.base, 70); err != nil || !got.Read || !slices.Equal(got.Failing, []string{"c1"}) {
		t.Fatalf("with no map the gate answers %+v (%v); want c1 failing, as no run of the old name is recorded", got, err)
	}
	storeCIJobMap(t, api.ServerDepsForTest(r.served).Store, ciMapUnit)
	if got, err := r.gate.ResultsAt(t.Context(), r.issue, apitest.HeadCommit, r.repo, r.base, 70); err != nil || !got.Read || len(got.Failing) != 0 {
		t.Fatalf("with the map the gate answers %+v (%v); want c1 passing through the renamed job's run", got, err)
	}
}

// TestTheGateReadsTheOneRecordOfAHeadTwoPullRequestsShare: #70 and #71 of the issue are both open
// at headCommit, and Dispatch's CI record of that head holds c1's passing run. The record keys a
// head by repository and commit alone, so each gate read at that head passes c1 and reads the
// record of acme/widgets at headCommit once for both pull requests (deriveCIResults keeps one head
// per repository and commit): a read that kept a head per pull request reads it twice (fails). An
// issue with no check CI proves reads no record: a read of the record at each head of an issue
// whatever its checks reads it once (fails).
func TestTheGateReadsTheOneRecordOfAHeadTwoPullRequestsShare(t *testing.T) {
	t.Parallel()
	r := newGateRig(t, ciEachHeadVerification)
	apitest.WriteHead(t, api.ServerDepsForTest(r.served).Store, r.repo, 71, apitest.HeadCommit, "open", r.issue)
	r.github.Deliver(t, r.repo, apitest.HeadCommit, apitest.CompletedRun(81, "go-checks", "success"))
	r, evidence, _ := r.counted(nil)
	for read := 1; read <= 2; read++ {
		if got, err := r.gate.ResultsAt(t.Context(), r.issue, apitest.HeadCommit, r.repo, r.base, 70); err != nil || !got.Read || len(got.Failing) != 0 {
			t.Fatalf("the gate answers %+v (%v); want c1 passing", got, err)
		}
		if want := map[string]int{r.repo + "@" + apitest.HeadCommit: read}; !maps.Equal(evidence.reads, want) {
			t.Errorf("after %d gate reads the record was read %v; want %v, one read of the head each", read, evidence.reads, want)
		}
	}

	none, noneEvidence, _ := newGateRig(t, gateCheck).counted(nil)
	if _, err := none.gate.ResultsAt(t.Context(), none.issue, apitest.HeadCommit, none.repo, none.base, 70); err != nil {
		t.Fatalf("the gate's answer of an issue with no check CI proves: %v", err)
	}
	if len(noneEvidence.reads) != 0 {
		t.Fatalf("an issue with no check CI proves read the record %v; want no read", noneEvidence.reads)
	}
}

// TestTheGateReadsARecordGapAtABranchCheckAsUndecided: on the part rig, whose checks name
// branches, #70's record lacks the facts of its go-checks run's suite. The gate's read at #70's
// head, where c1 applies, reads c1 record_undecided, so c1 fails and the results stay read: a lower
// pull request that conflicts with #70 is judged. A failed read of the record leaves the results
// not read.
func TestTheGateReadsARecordGapAtABranchCheckAsUndecided(t *testing.T) {
	t.Parallel()
	r := newPartCIGateRigOf(t, true)
	if got, err := r.gate.ResultsAt(t.Context(), r.issue, apitest.HeadCommit, r.repo, r.base, 70); err != nil || !got.Read || !slices.Equal(got.Failing, []string{"c1"}) {
		t.Fatalf("with #70's record lacking its suite's facts the gate answers %+v (%v); want read, c1 failing", got, err)
	}
	failed, _, _ := r.counted(errors.New("the database did not answer"))
	if got, err := failed.gate.ResultsAt(t.Context(), r.issue, apitest.HeadCommit, r.repo, r.base, 70); err != nil || got.Read || !slices.Equal(got.Failing, []string{"c1"}) {
		t.Fatalf("with the record's reads failing the gate answers %+v (%v); want not read, c1 failing", got, err)
	}
}

// TestTheGateReadsTheRecordAtTheAskedHeadAlone: c1 names two parts' branches, so it applies to
// #70 and #72, open on them, and only the record of #70's head holds c1's run. Asked at #70's head,
// the gate reads the checks at that commit alone, so it reads no record of #72's head and logs no
// gap of it.
func TestTheGateReadsTheRecordAtTheAskedHeadAlone(t *testing.T) {
	t.Parallel()
	const first, second = "legion/GATE-1-p1", "legion/GATE-1-p2"
	r := newGateRig(t, ":::check{#c1 negative_control=\"A build whose server does not build.\" ci_check=\"go-checks\" branches=\""+first+" "+second+"\"}\n"+
		"Each part's server builds at its head.\n:::\n")
	r.Head(t, 70, first, apitest.HeadCommit, nil)
	r.Head(t, 72, second, ciEachHeadH3, nil)
	r.github.Deliver(t, r.repo, apitest.HeadCommit, apitest.CompletedRun(70, "go-checks", "success"))
	r, records, logs := r.counted(nil)
	got, err := r.gate.ResultsAt(t.Context(), r.issue, apitest.HeadCommit, r.repo, r.base, 70)
	if err != nil || !got.Read || len(got.Failing) != 0 {
		t.Fatalf("at #70's head the gate answers %+v (%v); want read, c1 passing", got, err)
	}
	if read := records.reads[r.repo+"@"+apitest.HeadCommit]; read == 0 {
		t.Errorf("the gate read the record of #70's head %d times; want it read: %v", read, records.reads)
	}
	if read := records.reads[r.repo+"@"+ciEachHeadH3]; read != 0 {
		t.Errorf("the gate read the record of #72's head %d times; want none, as the gate reads #70's head alone: %v", read, records.reads)
	}
	if held := logs.Lines("dispatch: merge gate: Dispatch's CI record cannot decide a check"); held != "" {
		t.Errorf("the gate logged a gap of a record of another head: %s", held)
	}
}

// TestTheRoutesReadsOfTwelveHeadsAskGitHubForNoCI: each read of c1 on the twelve-head rig answers,
// whether it names no commit, names #70's head, on either version of the route, or names a commit no
// pull request heads, where c1's `ci` is not_derived_at and names each of the twelve heads; no read
// asks GitHub for CI.
func TestTheRoutesReadsOfTwelveHeadsAskGitHubForNoCI(t *testing.T) {
	t.Parallel()
	r := newTwelveHeadGateRig(t)
	for _, row := range []struct{ name, path string }{
		{"v1 naming no commit", "/api/v1/issues/" + r.issue + "/results"},
		{"v1 at #70's head", "/api/v1/issues/" + r.issue + "/results?at=" + apitest.HeadCommit},
		{"v2 at #70's head", "/api/v2/issues/" + r.issue + "/checks?at=" + apitest.HeadCommit},
		{"v1 at a commit no pull request heads", "/api/v1/issues/" + r.issue + "/results?at=" + apitest.MergeCommit},
	} {
		if response := apitest.DispatchRequest(t, r.handler, http.MethodGet, row.path, nil, "alice"); response.Code != http.StatusOK {
			t.Fatalf("%s: status=%d body=%s", row.name, response.Code, response.Body.String())
		}
	}
	ci := apitest.CheckOf(t, readResultsAt(t, r.handler, r.issue, apitest.MergeCommit), "c1").CI
	if ci == nil || ci.Case != core.CiCaseNotDerivedAtForTest {
		t.Fatalf("c1's ci at a commit no pull request heads is %+v; want %s", ci, core.CiCaseNotDerivedAtForTest)
	}
	for _, number := range gateTwelveHeads {
		if named := fmt.Sprintf("at %s, the head of %s#%d", gateHeadOf(number), r.repo, number); !strings.Contains(ci.Detail, named) {
			t.Errorf("c1's ci at a commit no pull request heads says %q; want it to name %q", ci.Detail, named)
		}
	}
	r.github.requireNoCIRead(t, "the routes' reads of c1")
}

// TestTheGateAnswersALaterFailedReadWithAnErrorAlone: the owner acceptance's carry from a pass at
// #71's head needs a conflict worker and a base head, and the rig gives the gate neither, so the
// read after the gate's read at #70's head fails. The gate answers that error and nothing else.
func TestTheGateAnswersALaterFailedReadWithAnErrorAlone(t *testing.T) {
	t.Parallel()
	r := newTwelveHeadGateRig(t)
	acceptancePlan(t, r, []string{"implementer", "acceptance:owner"}, 1)
	passOwnerAcceptance(t, r, gateHeadOf(71))
	got, err := r.gate.ResultsAt(t.Context(), r.issue, apitest.HeadCommit, r.repo, r.base, 70)
	if want := (mergebot.IssueResults{}); err == nil || !strings.Contains(err.Error(), "read acceptance carry") || !reflect.DeepEqual(got, want) {
		t.Fatalf("the gate answers %+v (%v); want the acceptance carry's error with %+v", got, err, want)
	}
}

// TestTheGateAnswersAFailedReadOfTheStoredHeadsWithAnErrorAlone: the gate places the checks of
// the asked pull request from its stored head among the issue's attributed heads (storedGateHead).
// A failed read of those heads (GateReader.faults) answers that error and nothing else, as the
// failed carry of the owner's acceptance does (TestTheGateAnswersALaterFailedReadWithAnErrorAlone).
func TestTheGateAnswersAFailedReadOfTheStoredHeadsWithAnErrorAlone(t *testing.T) {
	t.Parallel()
	r := newGateRig(t, ciEachHeadVerification)
	if got, err := r.gate.ResultsAt(t.Context(), r.issue, apitest.HeadCommit, r.repo, r.base, 70); err != nil || !got.Read {
		t.Fatalf("without a failed read the gate answers %+v (%v); want a read", got, err)
	}
	planted := errors.New("the stored heads read failed")
	(*apiMoveDelivery.GateReaderFaultsForTest(r.gate)) = map[string]error{"stored heads": planted}
	got, err := r.gate.ResultsAt(t.Context(), r.issue, apitest.HeadCommit, r.repo, r.base, 70)
	if want := (mergebot.IssueResults{}); !errors.Is(err, planted) || !reflect.DeepEqual(got, want) {
		t.Errorf("with the stored heads read failed the gate answers %+v (%v); want the planted error with %+v", got, err, want)
	}
}

// TestTheGateReadsFormerHeadsOnlyForAWaiver: the gate reads the pull request's former heads
// (pullHeadsOf) only where it would waive a check (NoBranchNoResult). With that read failed
// (GateReader.faults), a read where k1 passes at the head still answers with nothing failing, and
// a read where k1 has no result at the head answers the planted error and nothing else, so the bot
// waives nothing.
func TestTheGateReadsFormerHeadsOnlyForAWaiver(t *testing.T) {
	t.Parallel()
	planted := errors.New("the former heads read failed")
	passing := newGateRig(t, gateCheck)
	passing.Pass(t, "k1", apitest.HeadCommit)
	(*apiMoveDelivery.GateReaderFaultsForTest(passing.gate)) = map[string]error{"former heads": planted}
	if got, err := passing.gate.ResultsAt(t.Context(), passing.issue, apitest.HeadCommit, passing.repo, passing.base, 70); err != nil || !got.Read || len(got.Failing) != 0 {
		t.Fatalf("with k1 passing at the head the gate answers %+v (%v); want a read with nothing failing", got, err)
	}
	waived := newGateRig(t, gateCheck)
	if got, err := waived.gate.ResultsAt(t.Context(), waived.issue, apitest.HeadCommit, waived.repo, waived.base, 70); err != nil || !slices.Equal(got.NoBranchNoResult, []string{"k1"}) {
		t.Fatalf("without a failed read the gate answers %+v (%v); want k1 waived", got, err)
	}
	(*apiMoveDelivery.GateReaderFaultsForTest(waived.gate)) = map[string]error{"former heads": planted}
	got, err := waived.gate.ResultsAt(t.Context(), waived.issue, apitest.HeadCommit, waived.repo, waived.base, 70)
	if want := (mergebot.IssueResults{}); !errors.Is(err, planted) || !reflect.DeepEqual(got, want) {
		t.Errorf("with the former heads read failed the gate answers %+v (%v); want the planted error with %+v", got, err, want)
	}
}

// TestTheGateAnswersBranchlessCIForTheExplicitBodyClaim: #70's stored head names another issue
// by its branch, and the merge bot's claim of #70 names the rig's issue in its body alone. The gate
// takes #70 for the rig's issue from that explicit claim (gateOpenHeads), so c1, a check CI proves
// that names no branch, passes on the run Dispatch's CI record holds at #70's head; with the
// assignee's acceptance at that head the pull request is ready. GitHub is asked for no CI.
func TestTheGateAnswersBranchlessCIForTheExplicitBodyClaim(t *testing.T) {
	t.Parallel()
	r := newGateRig(t, ciEachHeadVerification)
	other := testserver.IssueInRepository(t, r.handler, "OTHER", r.repo, "The issue named by the branch")
	ctx, pool := t.Context(), api.ServerDepsForTest(r.served).Store.Pool
	const url = "https://github.com/acme/widgets/pull/70"
	if _, err := pool.Exec(ctx, `delete from issue_external_links where issue_key = $1 and url = $2`, r.issue, url); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `update pull_request_heads set issue_key = $1, head_ref = $2, checked_at = now() where repo = $3 and number = 70`,
		other.Key, "legion/"+other.Key, r.repo); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		insert into merge_bot_pull_request_claims (repo, number, head_sha, updated_at, body_issue_key, head_in_repo)
		select repo, number, head_sha, event_at, $2, true
		from pull_request_heads where repo = $1 and number = 70`, r.repo, r.issue); err != nil {
		t.Fatal(err)
	}
	r.github.Deliver(t, r.repo, apitest.HeadCommit, apitest.CompletedRun(81, "go-checks", "success"))
	recordAssigneeGateAcceptanceOf(t, r, 70, apitest.HeadCommit)
	results, ready := r.readinessAt(t, apitest.HeadCommit, 70)
	if !results.Read || len(results.Failing) != 0 || !ready.Ready {
		t.Fatalf("the passing branchless check of the body claim did not stand: results=%+v readiness=%+v", results, ready)
	}
	r.github.requireNoCIRead(t, "the gate's answer for the body claim")
}

func newTwelveHeadLegacyGateRig(t *testing.T) gateRig {
	t.Helper()
	r := newLegacyGateRig(t, ciEachHeadVerification)
	for _, number := range gateTwelveHeads {
		if number != 70 {
			apitest.WriteHead(t, api.ServerDepsForTest(r.served).Store, r.repo, number, gateHeadOf(number), "open", r.issue)
		}
		r.legacy.Set(r.repo, gateHeadOf(number), apitest.CompletedRun(int64(900+number), "go-checks", "success"))
	}
	return r
}

func (r gateRig) listed(numbers ...int) map[int]int {
	counts := make(map[int]int, len(numbers))
	for _, number := range numbers {
		counts[number] = r.legacy.Requests(r.repo, gateHeadOf(number))
	}
	return counts
}

func (r gateRig) listings() int {
	total := 0
	for _, count := range r.listed(gateTwelveHeads...) {
		total += count
	}
	return total
}

type countedRecords struct {
	inner delivery.CIRecords
	err   error
	mu    sync.Mutex
	reads map[string]int
}

func (c *countedRecords) Head(ctx context.Context, owner, repo, number, sha string) (cirecord.State, bool, error) {
	c.mu.Lock()
	c.reads[fmt.Sprintf("%s/%s#%s@%s", owner, repo, number, sha)]++
	c.mu.Unlock()
	if c.err != nil {
		return cirecord.State{}, false, c.err
	}
	return c.inner.Head(ctx, owner, repo, number, sha)
}

func (r gateRig) countedListener(err error) (gateRig, *countedRecords, *logtest.Buffer) {
	records := &countedRecords{inner: api.ServerDepsForTest(r.served).CIRecords, err: err, reads: map[string]int{}}
	logs := &logtest.Buffer{}
	deps := (*api.ServerDepsForTest(r.served))
	deps.CIRecords, deps.Logger = records, slog.New(slog.NewJSONHandler(logs, nil))
	r.gate = apiMoveDelivery.NewGateReader(deps, nil)
	return r, records, logs
}

func (r gateRig) Logged() (gateRig, *logtest.Buffer) {
	logs := &logtest.Buffer{}
	deps := (*api.ServerDepsForTest(r.served))
	deps.Logger = slog.New(slog.NewJSONHandler(logs, nil))
	r.gate = apiMoveDelivery.NewGateReader(deps, nil)
	return r, logs
}

func newLegacyPartCIGateRigOf(t *testing.T, gap bool) gateRig {
	t.Helper()
	const partBranch, wholeBranch, otherBranch = "legion/GATE-1-p1", "legion/GATE-1", "legion/GATE-1-other"
	r := newLegacyGateRig(t, ":::check{#p1 surface=\"cli\" run=\"go test ./...\" branches=\""+partBranch+"\"}\nThe part passes at its own head.\n:::\n\n"+
		":::check{#c1 negative_control=\"A build whose server does not build.\" ci_check=\"go-checks\" branches=\""+partBranch+"\"}\n"+
		"The part's server builds at its head.\n:::\n")
	r.Head(t, 70, partBranch, gatePartHeads[70], nil)
	r.Head(t, 71, wholeBranch, gatePartHeads[71], nil)
	r.Head(t, 72, otherBranch, gatePartHeads[72], nil)
	for number, head := range gatePartHeads {
		run := apitest.CompletedRun(int64(number), "go-checks", "success")
		r.legacy.Set(r.repo, head, run)
		if gap && number == 70 {
			apitest.RecordListenerCIRuns(t, r.legacy.record, r.repo, number, head, []map[string]any{run})
			continue
		}
		r.legacy.Deliver(t, r.repo, number, head)
	}
	r.Pass(t, "p1", apitest.HeadCommit)
	return r
}

// TestTheGateAnswersCIFromTheRecordAndListsNothing reads c1 at three of twelve open heads, each
// head's record holding the run of the row. The answer comes from the record: a success passes,
// and a failure or a run still running fails, while GitHub, which lists a success at every head, is
// asked nothing. A read that lists the check's heads lists all twelve each time and answers each
// row from GitHub's success.
func TestTheGateAnswersCIFromTheRecordAndListsNothing(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		run     func(number int) map[string]any
		failing []string
	}{
		{"a success in the record", func(number int) map[string]any {
			return apitest.CompletedRun(int64(900+number), "go-checks", "success")
		}, nil},
		{"a failure in the record", func(number int) map[string]any {
			return apitest.CompletedRun(int64(900+number), "go-checks", "failure")
		}, []string{"c1"}},
		{"a run the record holds running", func(number int) map[string]any {
			return apitest.PendingRun(int64(900+number), "go-checks", "in_progress")
		}, []string{"c1"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newTwelveHeadLegacyGateRig(t)
			for _, number := range []int{70, 71, 72} {
				apitest.DeliverListenerCIRuns(t, r.legacy.record, r.repo, number, gateHeadOf(number), []map[string]any{row.run(number)})
			}
			for _, number := range []int{70, 71, 72} {
				got, err := r.gate.ResultsAt(t.Context(), r.issue, gateHeadOf(number), r.repo, r.base, number)
				if err != nil || !got.Read || !slices.Equal(got.Failing, row.failing) {
					t.Errorf("#%d at its head: the gate answers %+v (%v); want read, failing %v", number, got, err, row.failing)
				}
			}
			if r.listings() != 0 {
				t.Fatalf("three reads at a head listed GitHub's check runs %v, by pull request; want no listing", r.listed(gateTwelveHeads...))
			}
		})
	}
}

// TestTheGateReadsTheRecordByTheOneSelectionInLegacyMode: GitHub lists a go-checks success at #70's head in
// every row, so a listing read that took a run of any App would pass c1. The gate reads the record
// alone, through the selection: a run of another App than the CI App proves nothing, the CI App's
// run passes, a pull request of the issue in another repository at the asked commit is read in its
// own record, a record that lacks the run's suite's facts, one that overflowed, or no record at
// all reads no pass for record_undecided with the results still read, two runs of one suite that
// concluded otherwise with no recorded attempt read ambiguous, and a failed read of the bucket is
// a failed read, read_failed, which leaves the results not read. Each answer the record could not
// decide is logged with the head and the fact it lacks, and no other is; the failed read is logged
// once, with the check, the read that decided it and the CI read's failure. No row lists GitHub.
// Each answer names the records the read folded (RecordKeys): #70's, and acme/infra#9's where that
// pull request is at the commit.
func TestTheGateReadsTheRecordByTheOneSelectionInLegacyMode(t *testing.T) {
	t.Parallel()
	const line = "dispatch: merge gate: the listener's CI record cannot decide a check"
	const unreadLine = "dispatch: merge gate: a read that failed decides a check, so the issue's results are not read"
	otherApp := func() map[string]any {
		run := apitest.CompletedRun(81, "go-checks", "success")
		run["app"] = map[string]any{"id": 57789, "slug": "another-app"}
		return run
	}
	inSuite := func(run map[string]any, suite int64) map[string]any {
		run["check_suite"] = map[string]any{"id": suite}
		return run
	}
	for _, row := range []struct {
		name     string
		arrange  func(t *testing.T, r gateRig)
		readErr  error
		read     bool
		failing  []string
		ciCase   string
		reason   string
		fact     string
		infraHit bool
	}{
		{name: "another App's run of the name, and none of the CI App's", read: true, failing: []string{"c1"}, ciCase: core.CiCaseAbsentForTest,
			arrange: func(t *testing.T, r gateRig) {
				apitest.DeliverListenerCIRuns(t, r.legacy.record, r.repo, 70, apitest.HeadCommit, []map[string]any{otherApp()})
			}},
		{name: "the CI App's run of the name", read: true,
			arrange: func(t *testing.T, r gateRig) {
				apitest.DeliverListenerCIRuns(t, r.legacy.record, r.repo, 70, apitest.HeadCommit, []map[string]any{apitest.CompletedRun(81, "go-checks", "success")})
			}},
		{name: "a pull request in another repository at the asked commit, whose record holds a failure", read: true, failing: []string{"c1"}, infraHit: true,
			arrange: func(t *testing.T, r gateRig) {
				apitest.DeliverListenerCIRuns(t, r.legacy.record, r.repo, 70, apitest.HeadCommit, []map[string]any{apitest.CompletedRun(81, "go-checks", "success")})
				apitest.WriteHead(t, api.ServerDepsForTest(r.served).Store, "acme/infra", 9, apitest.HeadCommit, "merged", r.issue)
				r.legacy.Set("acme/infra", apitest.HeadCommit, apitest.CompletedRun(82, "go-checks", "success"))
				apitest.DeliverListenerCIRuns(t, r.legacy.record, "acme/infra", 9, apitest.HeadCommit, []map[string]any{apitest.CompletedRun(82, "go-checks", "failure")})
			}},
		{name: "a record that lacks the run's suite's facts", read: true, failing: []string{"c1"}, ciCase: core.CiCaseRecordUndecidedForTest, reason: core.PassStandsReasonRecordUndecidedForTest,
			fact: "suite facts missing",
			arrange: func(t *testing.T, r gateRig) {
				apitest.RecordListenerCIRuns(t, r.legacy.record, r.repo, 70, apitest.HeadCommit, []map[string]any{apitest.CompletedRun(81, "go-checks", "success")})
			}},
		{name: "an overflowed record", read: true, failing: []string{"c1"}, ciCase: core.CiCaseRecordUndecidedForTest, reason: core.PassStandsReasonRecordUndecidedForTest,
			fact:    "record overflowed",
			arrange: func(_ *testing.T, r gateRig) { r.legacy.record.Overflow("acme", "widgets", 70, apitest.HeadCommit) }},
		{name: "no record of the head", read: true, failing: []string{"c1"}, ciCase: core.CiCaseRecordUndecidedForTest, reason: core.PassStandsReasonRecordUndecidedForTest,
			fact: "no record", arrange: func(*testing.T, gateRig) {}},
		{name: "two runs of one suite that concluded otherwise, with no recorded attempt", read: true, failing: []string{"c1"}, ciCase: cichecks.CaseAmbiguous,
			fact: "earlier attempts not recorded",
			arrange: func(t *testing.T, r gateRig) {
				apitest.DeliverListenerCIRuns(t, r.legacy.record, r.repo, 70, apitest.HeadCommit, []map[string]any{
					inSuite(apitest.CompletedRun(81, "go-checks", "failure"), 500), inSuite(apitest.CompletedRun(82, "go-checks", "success"), 500)})
			}},
		{name: "a failed read of the bucket", readErr: errors.New("the bus did not answer"), failing: []string{"c1"},
			ciCase: core.CiCaseReadFailedForTest, reason: model.PassStandsReasonReadFailed,
			arrange: func(t *testing.T, r gateRig) {
				apitest.DeliverListenerCIRuns(t, r.legacy.record, r.repo, 70, apitest.HeadCommit, []map[string]any{apitest.CompletedRun(81, "go-checks", "success")})
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newLegacyGateRig(t, ciEachHeadVerification, "acme/infra")
			r.legacy.Set(r.repo, apitest.HeadCommit, apitest.CompletedRun(81, "go-checks", "success"))
			row.arrange(t, r)
			r, records, logs := r.countedListener(row.readErr)
			got, err := r.gate.ResultsAt(t.Context(), r.issue, apitest.HeadCommit, r.repo, r.base, 70)
			written := logs.String()
			if err != nil || got.Read != row.read || !slices.Equal(got.Failing, row.failing) {
				t.Errorf("the gate answers %+v (%v); want read %t, failing %v", got, err, row.read, row.failing)
			}
			if undecided := row.reason == core.PassStandsReasonRecordUndecidedForTest; undecided != slices.Equal(got.RecordUndecided, []string{"c1"}) {
				t.Errorf("the gate's record_undecided checks are %v; want c1 named %t", got.RecordUndecided, undecided)
			}
			wantKeys := []string{cirecord.RevisionKey("acme", "widgets", "70", apitest.HeadCommit)}
			if row.infraHit {
				wantKeys = append(wantKeys, cirecord.RevisionKey("acme", "infra", "9", apitest.HeadCommit))
			}
			if keys := slices.Sorted(slices.Values(got.RecordKeys)); !slices.Equal(keys, slices.Sorted(slices.Values(wantKeys))) {
				t.Errorf("the gate's read folded the records %v; want %v", keys, wantKeys)
			}
			if row.ciCase != "" {
				check := r.gateCheckAt(t, apitest.HeadCommit, "c1")
				if check.CI == nil || check.CI.Case != row.ciCase {
					t.Errorf("c1's ci at the head is %+v; want the case %s", check.CI, row.ciCase)
				}
				if row.reason != "" && (check.PassStands.Answer != model.PassStandsUnknown || check.PassStands.Reason != row.reason) {
					t.Errorf("c1's pass_stands at the head is %+v; want unknown for %s", check.PassStands, row.reason)
				}
			}
			if infra := records.reads["acme/infra#9@"+apitest.HeadCommit]; row.infraHit && infra != 1 {
				t.Errorf("the gate read acme/infra#9's record at the asked commit %d times; want once", infra)
			}
			if widgets, infra := r.legacy.Requests(r.repo, apitest.HeadCommit), r.legacy.Requests("acme/infra", apitest.HeadCommit); widgets+infra != 0 {
				t.Errorf("the read listed GitHub's check runs %d times in acme/widgets and %d in acme/infra; want no listing", widgets, infra)
			}
			var facts []string
			for _, logged := range logtest.JSONLines(t, written) {
				if logged["msg"] == line && logged["head"] == apitest.HeadCommit && logged["check_run"] == "go-checks" {
					facts = append(facts, fmt.Sprint(logged["fact"]))
				}
			}
			if row.fact == "" && len(facts) != 0 || row.fact != "" && !slices.Equal(facts, []string{row.fact}) {
				t.Errorf("the gate logged %q with the facts %v at the head; want %q", line, facts, row.fact)
			}
			var causes []string
			for _, logged := range logtest.JSONLines(t, written) {
				if logged["msg"] == unreadLine && logged["head"] == apitest.HeadCommit && logged["check"] == "c1" && logged["read"] == apiMoveDelivery.GateReadAtHeadForTest {
					causes = append(causes, fmt.Sprint(logged["cause"]))
				}
			}
			if row.read && len(causes) != 0 || !row.read && (len(causes) != 1 || !strings.HasPrefix(causes[0], "ci "+string(core.CiCaseReadFailedForTest)+" at "+apitest.HeadCommit)) {
				t.Errorf("the gate logged %q at the head with the causes %v; want none where the results are read, and one naming the CI read's failure where not", unreadLine, causes)
			}
		})
	}
}

// TestTheGateReadsAnOldNameThroughTheMapInLegacyMode: c1 names ciMapOldJob, a job CI renamed, and #70's record
// holds a passing run of its new name alone. While the CI checks map gives the old name no new one,
// the gate reads c1 absent and fails it; once the map in force gives it ciMapUnit, the new job's
// run passes c1 at the gate, as it does in the routes' reads.
func TestTheGateReadsAnOldNameThroughTheMapInLegacyMode(t *testing.T) {
	t.Parallel()
	r := newLegacyGateRig(t, ciMapCheck)
	apitest.DeliverListenerCIRuns(t, r.legacy.record, r.repo, 70, apitest.HeadCommit, []map[string]any{apitest.CompletedRun(51, ciMapUnit, "success")})
	if got, err := r.gate.ResultsAt(t.Context(), r.issue, apitest.HeadCommit, r.repo, r.base, 70); err != nil || !got.Read || !slices.Equal(got.Failing, []string{"c1"}) {
		t.Fatalf("with no map the gate answers %+v (%v); want c1 failing, as no run of the old name is recorded", got, err)
	}
	storeCIJobMap(t, api.ServerDepsForTest(r.served).Store, ciMapUnit)
	if got, err := r.gate.ResultsAt(t.Context(), r.issue, apitest.HeadCommit, r.repo, r.base, 70); err != nil || !got.Read || len(got.Failing) != 0 {
		t.Fatalf("with the map the gate answers %+v (%v); want c1 passing through the renamed job's run", got, err)
	}
}

// TestTheGateLogsTheRecordReadsOfItsReadAtAHead: #70 and #71 of the issue are both open at
// headCommit, and the listener's record holds #70's runs there alone. Each gate read at that head
// writes one line, which names the head it selected and the reads of the record it made: one listing
// of the keys of each of the two pull requests and one get of the one key the listings found. An
// issue with no check CI proves reads no record and writes no line.
func TestTheGateLogsTheRecordReadsOfItsReadAtAHead(t *testing.T) {
	t.Parallel()
	const line = "dispatch: merge gate: read the listener's CI record at a head"
	r := newLegacyGateRig(t, ciEachHeadVerification)
	apitest.WriteHead(t, api.ServerDepsForTest(r.served).Store, r.repo, 71, apitest.HeadCommit, "open", r.issue)
	r.legacy.Set(r.repo, apitest.HeadCommit, apitest.CompletedRun(81, "go-checks", "success"))
	r.legacy.Deliver(t, r.repo, 70, apitest.HeadCommit)
	r, logs := r.Logged()
	for range 2 {
		if got, err := r.gate.ResultsAt(t.Context(), r.issue, apitest.HeadCommit, r.repo, r.base, 70); err != nil || !got.Read || len(got.Failing) != 0 {
			t.Fatalf("the gate answers %+v (%v); want c1 passing", got, err)
		}
	}
	var lines []map[string]any
	for _, logged := range logtest.JSONLines(t, logs.String()) {
		if logged["msg"] == line {
			lines = append(lines, logged)
		}
	}
	want := map[string]any{"issue": r.issue, "repo": r.repo, "number": float64(70), "head": apitest.HeadCommit,
		"ci_heads": float64(1), "listings": float64(2), "gets": float64(1)}
	if len(lines) != 2 {
		t.Fatalf("two gate reads wrote %d lines %q; want one each: %v", len(lines), line, lines)
	}
	for _, logged := range lines {
		for key, value := range want {
			if logged[key] != value {
				t.Errorf("the line says %s=%v; want %v: %v", key, logged[key], value, logged)
			}
		}
	}

	none, noneLogs := newLegacyGateRig(t, gateCheck).Logged()
	if _, err := none.gate.ResultsAt(t.Context(), none.issue, apitest.HeadCommit, none.repo, none.base, 70); err != nil {
		t.Fatalf("the gate's answer of an issue with no check CI proves: %v", err)
	}
	if held := noneLogs.Lines(line); held != "" {
		t.Fatalf("an issue with no check CI proves wrote %q", held)
	}
}

// TestTheVerificationReadLogsItsRecordReadsUnderItsOwnName reads #70's checks at headCommit through
// the verification reader: in legacy mode once where the listener's record holds #70's runs and
// once where no record of the head exists, a gap of the record, and in event mode where Dispatch's
// CI record holds no row of the head. Each read logs its reads of the record, and the gap, as
// Dispatch verification's, and writes no merge gate line, so an operator who counts the gate's
// reads counts none of it.
func TestTheVerificationReadLogsItsRecordReadsUnderItsOwnName(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		event   bool
		deliver bool
		line    string
	}{
		{name: "a record of the head", deliver: true, line: "dispatch: verification: read the listener's CI record at a head"},
		{name: "no record of the head", line: "dispatch: verification: the listener's CI record cannot decide a check"},
		{name: "no row of the head in Dispatch's record", event: true, line: "dispatch: verification: Dispatch's CI record cannot decide a check"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var r gateRig
			if row.event {
				r = newGateRig(t, ciEachHeadVerification)
			} else {
				r = newLegacyGateRig(t, ciEachHeadVerification)
				r.legacy.Set(r.repo, apitest.HeadCommit, apitest.CompletedRun(81, "go-checks", "success"))
			}
			if row.deliver {
				r.legacy.Deliver(t, r.repo, 70, apitest.HeadCommit)
			}
			logs := &logtest.Buffer{}
			deps := *api.ServerDepsForTest(r.served)
			deps.Logger = slog.New(slog.NewJSONHandler(logs, nil))
			pr := verification.PR{Repo: r.repo, Number: 70, Head: apitest.HeadCommit}
			if _, err := apiMoveDelivery.NewVerificationReader(deps).Checks(t.Context(), r.issue, pr); err != nil {
				t.Fatalf("the verification reader's checks at %s: %v", apitest.HeadCommit, err)
			}
			if held := logs.Lines("dispatch: merge gate:"); held != "" {
				t.Errorf("the verification read logged as the merge gate: %s", held)
			}
			if held := logs.Lines(row.line); held == "" {
				t.Errorf("the verification read logged no line %q: %s", row.line, logs.String())
			}
		})
	}
}

// TestTheGatesReadOfABranchCheckReadsARecordGapAsUndecided: on the part rig, whose checks name
// branches, #70's record lacks the facts of its go-checks run's suite. The gate's read at #70's
// head reads c1 record_undecided there, so c1 fails and the results stay read: a lower pull request
// that conflicts with #70 is judged. A failed read of the bucket leaves the results not read.
func TestTheGatesReadOfABranchCheckReadsARecordGapAsUndecided(t *testing.T) {
	t.Parallel()
	r := newLegacyPartCIGateRigOf(t, true)
	if got, err := r.gate.ResultsAt(t.Context(), r.issue, apitest.HeadCommit, r.repo, r.base, 70); err != nil || !got.Read || !slices.Equal(got.Failing, []string{"c1"}) {
		t.Fatalf("with #70's record lacking its suite's facts the gate answers %+v (%v); want read, c1 failing", got, err)
	}
	failed, _, _ := r.countedListener(errors.New("the bus did not answer"))
	if got, err := failed.gate.ResultsAt(t.Context(), r.issue, apitest.HeadCommit, r.repo, r.base, 70); err != nil || got.Read || !slices.Equal(got.Failing, []string{"c1"}) {
		t.Fatalf("with the bucket's reads failing the gate answers %+v (%v); want not read, c1 failing", got, err)
	}
}

// TestTheGatesReadReadsTheRecordAtTheAskedHeadAlone: c1 names two parts' branches, so #70 and #72,
// open on them, are both its subjects, and only #70's record holds c1's run. Asked at #70's head,
// the gate reads no record of #72, whose commit is not the asked head, and logs no gap of it.
func TestTheGatesReadReadsTheRecordAtTheAskedHeadAlone(t *testing.T) {
	t.Parallel()
	const first, second = "legion/GATE-1-p1", "legion/GATE-1-p2"
	r := newLegacyGateRig(t, ":::check{#c1 negative_control=\"A build whose server does not build.\" ci_check=\"go-checks\" branches=\""+first+" "+second+"\"}\n"+
		"Each part's server builds at its head.\n:::\n")
	r.Head(t, 70, first, apitest.HeadCommit, nil)
	r.Head(t, 72, second, ciEachHeadH3, nil)
	r.legacy.Set(r.repo, apitest.HeadCommit, apitest.CompletedRun(70, "go-checks", "success"))
	r.legacy.Deliver(t, r.repo, 70, apitest.HeadCommit)
	r, records, logs := r.countedListener(nil)
	got, err := r.gate.ResultsAt(t.Context(), r.issue, apitest.HeadCommit, r.repo, r.base, 70)
	if err != nil || !got.Read || len(got.Failing) != 0 {
		t.Fatalf("at #70's head the gate answers %+v (%v); want read, c1 passing", got, err)
	}
	if read := records.reads[r.repo+"#70@"+apitest.HeadCommit]; read == 0 {
		t.Errorf("the gate read #70's record %d times; want it read: %v", read, records.reads)
	}
	if read := records.reads[r.repo+"#72@"+ciEachHeadH3]; read != 0 {
		t.Errorf("the gate read #72's record %d times; want none, as the gate takes no subject of #72: %v", read, records.reads)
	}
	if held := logs.Lines("dispatch: merge gate: the listener's CI record cannot decide a check"); held != "" {
		t.Errorf("the gate logged a gap of a record it takes no subject from: %s", held)
	}
}

// TestTheRoutesReadsStillListEveryHead: the results routes are no gate's read, so each read of
// c1 on the twelve-head rig lists every open head once, whether it names no commit, names #70's
// head, on either version of the route, or names a commit no pull request heads, where c1's `ci`
// is not_derived_at and names each of the twelve heads.
func TestTheRoutesReadsStillListEveryHead(t *testing.T) {
	t.Parallel()
	r := newTwelveHeadLegacyGateRig(t)
	for _, row := range []struct{ name, path string }{
		{"v1 naming no commit", "/api/v1/issues/" + r.issue + "/results"},
		{"v1 at #70's head", "/api/v1/issues/" + r.issue + "/results?at=" + apitest.HeadCommit},
		{"v2 at #70's head", "/api/v2/issues/" + r.issue + "/checks?at=" + apitest.HeadCommit},
		{"v1 at a commit no pull request heads", "/api/v1/issues/" + r.issue + "/results?at=" + apitest.MergeCommit},
	} {
		before := r.listed(gateTwelveHeads...)
		if response := apitest.DispatchRequest(t, r.handler, http.MethodGet, row.path, nil, "alice"); response.Code != http.StatusOK {
			t.Fatalf("%s: status=%d body=%s", row.name, response.Code, response.Body.String())
		}
		after := r.listed(gateTwelveHeads...)
		for _, number := range gateTwelveHeads {
			if read := after[number] - before[number]; read != 1 {
				t.Errorf("%s listed #%d's head %d times; want once, as each head of the check", row.name, number, read)
			}
		}
	}
	ci := apitest.CheckOf(t, readResultsAt(t, r.handler, r.issue, apitest.MergeCommit), "c1").CI
	if ci == nil || ci.Case != core.CiCaseNotDerivedAtForTest {
		t.Fatalf("c1's ci at a commit no pull request heads is %+v; want %s", ci, core.CiCaseNotDerivedAtForTest)
	}
	for _, number := range gateTwelveHeads {
		if named := fmt.Sprintf("at %s, the head of %s#%d", gateHeadOf(number), r.repo, number); !strings.Contains(ci.Detail, named) {
			t.Errorf("c1's ci at a commit no pull request heads says %q; want it to name %q", ci.Detail, named)
		}
	}
}
