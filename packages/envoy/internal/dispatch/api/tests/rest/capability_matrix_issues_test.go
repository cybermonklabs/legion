//go:build testhooks

package rest_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/legion"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
)

const (
	matrixIssues        = "MXISS"
	matrixIssuesPrivate = "MXISSP"
	matrixIssuesUnruled = "MXISSU"
	matrixIssuesProven  = "MXISSPR"
)

const (
	matrixRenamed = iota + 1
	matrixOwnP0
	matrixPriorityTwo
	matrixDoneParent
	matrixMovedUnderDone
	matrixPrivateChildParent
	matrixAssigned
	matrixLabelCap
	matrixOpenParent
	matrixFreeClaim
	matrixPersonClaim
	matrixSessionClaim
	matrixClosed
	matrixPersonRelease
	matrixSessionRelease
	matrixNearCopied
	matrixLinkedIssue
	matrixLinkedPull
	matrixLinkedElsewhere
	matrixActorClaim
	matrixActorRelease
	matrixMoved
	matrixLegionRoot
	matrixLegionChild
	matrixLegionLabelled
	matrixClosedChild
	matrixMovedClose
	matrixValidMoveClose
	matrixLabelCapMoved
	matrixLegionMovedClose
	matrixArchitectChild
	matrixDeepRoot
)

const matrixDeepBottom = matrixDeepRoot + core.ParentDepthCapForTest

const (
	matrixCascadeParent = matrixDeepBottom + 1 + iota
	matrixCascadeChild
	matrixUnlinkParent
	matrixUnlinkChild
)

const (
	matrixUnprovenArchitectRoot = iota + 1
	matrixUnprovenArchitectChild
	matrixProvenArchitectRoot
	matrixProvenArchitectChild
)

func matrixProvenIssue(number int) string {
	return matrixIssuesProven + "-" + strconv.Itoa(number)
}

const (
	matrixUnruledParent = iota + 1
	matrixUnruledParentChild
	matrixUnruledClosed
	matrixUnruledClosedChild
	matrixUnruledDone
	matrixUnruledMoved
	matrixUnruledChecksParent
	matrixUnruledChecksStatusChange
	matrixUnruledUnmergedStatusChange
	matrixUnruledChecksClose
	matrixUnruledUnverifiedClose
	matrixUnruledBasisMoves
	matrixUnruledPassingStatusChange
	matrixUnruledPassingClose
	matrixUnruledUnreadStatusChange
	matrixUnruledUnreadClose
)

func matrixUnruledIssue(number int) string {
	return matrixIssuesUnruled + "-" + strconv.Itoa(number)
}

const (
	matrixCloseChecksRepo = "acme/matrix-close-checks"
	matrixElsewhereRepo   = "acme/matrix-elsewhere"
)

var (
	matrixCloseCheck       = apitest.CiCheckBlock("k1", `when="before_merge" `+apitest.CiCheckOrdinary)
	matrixUnreadCloseCheck = apitest.CiCheckBlock("k1", `when="after_merge" `+apitest.CiCheckOrdinary)
)

const (
	matrixTwiceLinkedRepo, matrixTwiceLinkedNumber = "acme/matrix", "7"
	matrixLinkedRef                                = "acme/matrix#9"
)

func matrixIssue(number int) string {
	return matrixIssues + "-" + strconv.Itoa(number)
}

var (
	matrixClaimPerson  = model.Actor{Kind: "user", ID: "matrix-claim-holder"}
	matrixClaimSession = model.Actor{Kind: "session", ID: "ses_matrix_claim_holder"}
)

const matrixNearCopiedTitle = "Rotate the signing keys of the matrix deployment every week"

var _ = registerCapabilityMatrixFamily(capabilityMatrixFamily{
	name:    "issues",
	private: matrixIssuesPrivate,
	public:  matrixIssues,
	options: func(*testing.T) testserver.TestServerOptions {
		return testserver.TestServerOptions{ParentStatusRuleProjects: []string{matrixIssues, matrixIssuesProven}, IssueCreateScope: true}
	},
	fill:  fillCapabilityMatrixIssues,
	cases: capabilityMatrixIssuesCases,
	tests: []func(*testing.T){TestCapabilityMatrixIssues1, TestCapabilityMatrixIssues2, TestCapabilityMatrixIssues3, TestCapabilityMatrixIssues4},
})

func TestCapabilityMatrixIssues1(t *testing.T) {
	fillCapabilityMatrixAlone(t, "issues")
	t.Parallel()
	runCapabilityMatrix(t, "issues")
}

func TestCapabilityMatrixIssues2(t *testing.T) {
	fillCapabilityMatrixAlone(t, "issues")
	t.Parallel()
	runCapabilityMatrix(t, "issues")
}

func TestCapabilityMatrixIssues3(t *testing.T) {
	fillCapabilityMatrixAlone(t, "issues")
	t.Parallel()
	runCapabilityMatrix(t, "issues")
}

func TestCapabilityMatrixIssues4(t *testing.T) {
	fillCapabilityMatrixAlone(t, "issues")
	t.Parallel()
	runCapabilityMatrix(t, "issues")
}

func TestACloseWhoseCheckCannotBeReadIsAnsweredUnreadableByItsCall(t *testing.T) {
	fillCapabilityMatrixAlone(t, "issues")
	t.Parallel()
	rig := newCapabilityMatrixRig(t, capabilityMatrixFamilies["issues"], "browser")
	closes := 0
	for _, each := range capabilityMatrixIssuesCases {
		if matrixWantOf(each, rig.class).Status != http.StatusServiceUnavailable {
			continue
		}
		closes++
		call := rig.MakeCall(t, rig.class, each.tool, callArguments(each.targets, each.policy), nil)
		if call.Status != http.StatusServiceUnavailable || call.Code != apitest.CloseCheckUnreadable {
			t.Errorf("%s on %s: the call answered %d %s, want 503 %s", each.tool, each.state, call.Status, call.Body, apitest.CloseCheckUnreadable)
		}
	}
	if closes != 2 {
		t.Errorf("%d cases of the issues family close an issue whose check cannot be read, want 2: a status change and an update", closes)
	}
}

type capabilityCloseLiveDocument struct {
	docs.API
	artifact string
	reads    atomic.Int64
}

func (d *capabilityCloseLiveDocument) Text(ctx context.Context, artifact string) (string, error) {
	if artifact == d.artifact {
		d.reads.Add(1)
		return "", docs.ErrServiceUnavailable
	}
	return d.API.Text(ctx, artifact)
}

func TestCapabilityCloseChecksReadStoredPlanRefusalsBeforeOutsideState(t *testing.T) {
	fillCapabilityMatrixAlone(t, "issues")
	t.Parallel()
	issue := matrixUnruledIssue(matrixUnruledChecksStatusChange)
	for _, row := range []struct {
		name              string
		approved          bool
		emptyVerification bool
		malformedPlan     bool
		newerVerification bool
		want              apitest.MatrixWant
		status            int
		code              string
		cases             []capabilityMatrixCase
	}{
		{name: "missing-selected-version", approved: true, want: apitest.WantDenied("NOT_FOUND"), status: http.StatusNotFound, code: "NOT_FOUND",
			cases: []capabilityMatrixCase{
				{tool: "dispatch_issue_update", state: "close-with-a-missing-selected-plan-version",
					targets: map[string]string{"issue": matrixUnruledIssue(matrixUnruledChecksStatusChange)}, policy: map[string]any{"status": "done"}},
				{tool: "dispatch_issue_update", state: "status-change-with-a-missing-selected-plan-version",
					targets: map[string]string{"issue": matrixUnruledIssue(matrixUnruledChecksStatusChange)}, policy: map[string]any{"status": "done", "include_children": true}},
			}},
		{name: "empty-approved-verification-still-loads-results", approved: true, emptyVerification: true,
			want: apitest.WantDenied("NOT_FOUND"), status: http.StatusNotFound, code: "NOT_FOUND",
			cases: []capabilityMatrixCase{
				{tool: "dispatch_issue_update", state: "close-with-empty-approved-checks-and-a-missing-selected-plan-version",
					targets: map[string]string{"issue": matrixUnruledIssue(matrixUnruledChecksStatusChange)}, policy: map[string]any{"status": "done"}},
				{tool: "dispatch_issue_update", state: "status-change-with-empty-approved-checks-and-a-missing-selected-plan-version",
					targets: map[string]string{"issue": matrixUnruledIssue(matrixUnruledChecksStatusChange)}, policy: map[string]any{"status": "done", "include_children": true}},
			}},
		{name: "malformed-selected-version", approved: true, malformedPlan: true,
			want: apitest.WantDenied("INVALID_MARKDOWN"), status: http.StatusBadRequest, code: "INVALID_MARKDOWN",
			cases: []capabilityMatrixCase{
				{tool: "dispatch_issue_update", state: "close-with-a-malformed-selected-plan-version",
					targets: map[string]string{"issue": matrixUnruledIssue(matrixUnruledChecksStatusChange)}, policy: map[string]any{"status": "done"}},
				{tool: "dispatch_issue_update", state: "status-change-with-a-malformed-selected-plan-version",
					targets: map[string]string{"issue": matrixUnruledIssue(matrixUnruledChecksStatusChange)}, policy: map[string]any{"status": "done", "include_children": true}},
			}},
		{name: "approved-verification-before-selected-plan", approved: true, newerVerification: true,
			want: apitest.WantDenied("DOC_NEWER_CONTENT"), status: http.StatusConflict, code: "DOC_NEWER_CONTENT",
			cases: []capabilityMatrixCase{
				{tool: "dispatch_issue_update", state: "close-with-an-unreadable-approved-verification-before-its-selected-plan",
					targets: map[string]string{"issue": matrixUnruledIssue(matrixUnruledChecksStatusChange)}, policy: map[string]any{"status": "done"}},
				{tool: "dispatch_issue_update", state: "status-change-with-an-unreadable-approved-verification-before-its-selected-plan",
					targets: map[string]string{"issue": matrixUnruledIssue(matrixUnruledChecksStatusChange)}, policy: map[string]any{"status": "done", "include_children": true}},
			}},
		{name: "live-verification-before-selected-plan", want: wantCloseChecksAtCall(http.StatusServiceUnavailable),
			status: http.StatusServiceUnavailable, code: "DOC_SERVICE_UNAVAILABLE",
			cases: []capabilityMatrixCase{
				{tool: "dispatch_issue_update", state: "close-with-a-live-verification-before-its-selected-plan",
					targets: map[string]string{"issue": matrixUnruledIssue(matrixUnruledChecksStatusChange)}, policy: map[string]any{"status": "done"}},
				{tool: "dispatch_issue_update", state: "status-change-with-a-live-verification-before-its-selected-plan",
					targets: map[string]string{"issue": matrixUnruledIssue(matrixUnruledChecksStatusChange)}, policy: map[string]any{"status": "done", "include_children": true}},
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := newCapabilityMatrixRig(t, capabilityMatrixFamilies["issues"], "browser")
			var documents []*capabilityCloseLiveDocument
			for _, twin := range []*testserver.BrokerTokenRig{rig.Check, rig.Call} {
				var verification, planArtifact string
				var planVersion int
				if err := twin.Database.Pool.QueryRow(t.Context(), `
					select id::text from artifacts where issue_key = $1 and slug = 'verification-md'`, issue).Scan(&verification); err != nil {
					t.Fatalf("read the close's Verification: %v", err)
				}
				if row.approved {
					apitest.RequireTaken(t, "approve the close's Verification", twin.Serve(rig.class.Request(t, http.MethodPost,
						"/api/v1/artifacts/"+verification+"/reviews", map[string]any{"state": "approved"})), http.StatusCreated)
				}
				testserver.PublishRoleHolders(t, twin.Handler, issue, []issues.IssueRoleHolderForTest{{Role: "reviewer", Session: apitest.BrokerTestSession}})
				result := apitest.RecordResultAsSession(t, twin.Handler, issue, apitest.BrokerTestSession,
					apitest.ResultBody("k1", "pass", fmt.Sprintf("%040d", matrixUnruledChecksStatusChange), map[string]any{"role": "reviewer"}))
				if result.Role != "reviewer" || result.CheckArtifactID != verification {
					t.Fatalf("the reviewer fixture recorded %+v, want the reviewer's result on Verification %s", result, verification)
				}
				apitest.SeedExec(t, twin.Database, "the reviewer's persisted absent-job result", `
					update check_results set ci_absent = true, commit_repo = $2 where id = $1::uuid`, result.ID, matrixCloseChecksRepo)
				if absent := apitest.CountRows(t, twin.Database, `select count(*) from check_results
					where id = $1::uuid and role = 'reviewer' and ci_absent and commit_repo = $2`,
					result.ID, matrixCloseChecksRepo); absent != 1 {
					t.Fatalf("the fixture holds %d absent-job reviewer results, want one", absent)
				}
				if err := twin.Database.Pool.QueryRow(t.Context(), `
					select a.id::text, v.number from artifacts a join artifact_versions v on v.artifact_id = a.id
					where a.issue_key = $1 and a.is_primary order by v.number desc limit 1`, issue).Scan(&planArtifact, &planVersion); err != nil {
					t.Fatalf("read a stored document for the selected plan: %v", err)
				}
				if !row.malformedPlan {
					planVersion++
				}
				apitest.PutPlanRecordOK(t, twin.Handler, issue, capabilityMissingID, map[string]any{
					"actor": apitest.DaemonSessionOf(matrixIssuesUnruled), "generation": 1, "source": "owner",
					"artifact_id": planArtifact, "version": planVersion,
					"tasks": []map[string]any{{"id": "default", "steps": []string{"checker", "reviewer"}}},
				})
				if row.malformedPlan {
					apitest.SeedExec(t, twin.Database, "the selected plan's malformed stored block pointer", `
						update artifact_versions set markdown = $3 where artifact_id = $1::uuid and number = $2`,
						planArtifact, planVersion, ":::plan_task{#default needs=\"not-a-block-reference\"}\nVerify the change.\n:::\n")
				}
				if row.emptyVerification {
					apitest.SeedExec(t, twin.Database, "the approved prose-only Verification retaining a historical result", `
						update artifact_versions set markdown = $2 where artifact_id = $1::uuid and number = 1`,
						verification, "# Verification\n\nNo checks remain applicable.\n")
				}
				if row.newerVerification {
					apitest.SeedExec(t, twin.Database, "the approved Verification's unreadable schema", `
						insert into artifact_version_forms (version_id, schema_version)
						select id, $2::integer from artifact_versions where artifact_id = $1::uuid and number = 1
						on conflict (version_id) do update set schema_version = excluded.schema_version`, verification, pmdoc.SchemaVersion()+1)
				}
				document := &capabilityCloseLiveDocument{API: api.ServerDepsForTest(twin.Served).Docs, artifact: verification}
				api.ServerDepsForTest(twin.Served).Docs = document
				documents = append(documents, document)
			}
			for _, each := range row.cases {
				t.Run(each.state, func(t *testing.T) {
					answer := rig.TracedAsk(t, rig.class, each.tool, each.targets, each.policy)
					step := apitest.OneStep(t, each.state, answer)
					if answer.Command != "dispatch_issue_update" || answer.Decision != row.want.Verdict || len(answer.Gaps) != 0 ||
						step.Method != http.MethodPatch || step.Route != "/api/v2/issues/{key}" || step.Path != "/api/v2/issues/"+issue ||
						step.Verdict != row.want.Verdict || step.Reason != row.want.Reason || step.Code != row.want.Code || step.Input != "" ||
						step.Message == "" || row.want.Reason == "RULE_AT_CALL" &&
						!strings.HasPrefix(step.Message, "the close reads its live Verification document through the documents service before stored results; ") {
						t.Errorf("the close capability answered %+v, want %s at PATCH /api/v2/issues/%s with the live-document boundary for an unapproved Verification", answer, row.want, issue)
					}
					if reads := documents[0].reads.Load(); reads != 0 {
						t.Fatalf("the capability read live Verification %d times, want none", reads)
					}
					call := rig.MakeCall(t, rig.class, each.tool, callArguments(each.targets, each.policy), nil)
					if call.Status != row.status || call.Code != row.code {
						t.Fatalf("the paired close answered %d %s, want %d %s", call.Status, call.Body, row.status, row.code)
					}
					apitest.RequireStepAsCall(t, each.state, step, call, row.want)
					if reads := documents[1].reads.Load(); row.approved && reads != 0 || !row.approved && reads == 0 {
						t.Errorf("the paired close read live Verification %d times with approval=%t", reads, row.approved)
					}
				})
			}
		})
	}
}

func TestCapabilityClosePreflightRedactsUnreadableDerivedChildren(t *testing.T) {
	fillCapabilityMatrixAlone(t, "issues")
	t.Parallel()
	parent, child := matrixIssue(matrixPrivateChildParent), matrixIssuesPrivate+"-1"
	for _, row := range []struct {
		name          string
		document      bool
		approved      bool
		newer         bool
		managed       bool
		staleSequence bool
		status        int
		code          string
	}{
		{name: "no-verification", status: http.StatusOK},
		{name: "live-verification", document: true, status: http.StatusConflict, code: "ISSUE_CHECKS_NOT_PASSING"},
		{name: "approved-verification", document: true, approved: true, status: http.StatusConflict, code: "ISSUE_CHECKS_NOT_PASSING"},
		{name: "unreadable-approved-verification", document: true, approved: true, newer: true, status: http.StatusConflict, code: "DOC_NEWER_CONTENT"},
		{name: "legion-managed-child-before-verification", managed: true, status: http.StatusForbidden, code: "STATUS_WRITE_NOT_PERMITTED"},
		{name: "named-stale-sequence-before-hidden-child", managed: true, staleSequence: true, status: http.StatusConflict, code: "ISSUE_CHANGED"},
	} {
		t.Run(row.name, func(t *testing.T) {
			family := capabilityMatrixFamilies["issues"]
			if row.managed {
				options := family.options
				family.options = func(t *testing.T) testserver.TestServerOptions {
					serving := options(t)
					serving.ParentStatusRuleProjects = append(serving.ParentStatusRuleProjects, matrixIssuesPrivate)
					return serving
				}
			}
			rig := newCapabilityMatrixRig(t, family, "project-scoped-unseen")
			browser := rig.CapabilityRig.Class(t, "browser")
			for _, twin := range []*testserver.BrokerTokenRig{rig.Check, rig.Call} {
				if row.managed {
					apitest.SeedExec(t, twin.Database, "the private child's own Legion label", `
						update issues set labels = array_append(labels, $2) where key = $1`, child, legion.Label)
				}
				apitest.SeedExec(t, twin.Database, "the private child's Verification gate", `
					update projects set gated_steps = $2 where key = $1`, matrixIssuesPrivate, []string{model.GatedStepCriteria})
				apitest.WritePullRequestHeads(t, twin.Database, apitest.PullRequestHead{
					Repo: matrixCloseChecksRepo, Number: 901, State: "merged", Issue: child, MergedAt: &apitest.MergedHeadsAt,
				})
				if row.document {
					uploaded := twin.Serve(browser.Request(t, http.MethodPost, "/api/v1/issues/"+child+"/artifacts",
						map[string]any{"name": "verification.md", "content": matrixCloseCheck}))
					apitest.RequireTaken(t, "upload the private child's Verification", uploaded, http.StatusCreated)
					document := apitest.DecodeBody[apitest.UploadedArtifact](t, uploaded)
					if row.approved {
						apitest.RequireTaken(t, "approve the private child's Verification", twin.Serve(browser.Request(t, http.MethodPost,
							"/api/v1/artifacts/"+document.Artifact.ID+"/reviews", map[string]any{"state": "approved"})), http.StatusCreated)
					}
					testserver.AwaitSettled(t, twin.Database, document.Artifact.ID)
					if row.newer {
						apitest.SeedExec(t, twin.Database, "the private child's unreadable approved schema", `
							insert into artifact_version_forms (version_id, schema_version)
							select id, $2::integer from artifact_versions where artifact_id = $1::uuid and number = 1
							on conflict (version_id) do update set schema_version = excluded.schema_version`,
							document.Artifact.ID, pmdoc.SchemaVersion()+1)
					}
				}
				apitest.RequireTaken(t, "read the public named parent", twin.Serve(rig.class.Request(t, http.MethodGet,
					"/api/v2/issues/"+parent, nil)), http.StatusOK)
				apitest.RequireTaken(t, "withhold the private derived child", twin.Serve(rig.class.Request(t, http.MethodGet,
					"/api/v2/issues/"+child, nil)), http.StatusNotFound)
			}
			targets := map[string]string{"issue": parent}
			policy := map[string]any{"status": "done", "include_children": true}
			if row.staleSequence {
				policy["expected_sequence"] = 0
			}
			answer := rig.TracedAsk(t, rig.class, "dispatch_issue_update", targets, policy)
			if answer.Command != "dispatch_issue_update" {
				t.Errorf("the derived close names command %q, want dispatch_issue_update", answer.Command)
			}
			step := apitest.OneStep(t, row.name, answer)
			want := wantTargetWritable()
			if row.staleSequence {
				want = apitest.WantDenied("ISSUE_CHANGED")
				if answer.Decision != "denied" || len(answer.Gaps) != 0 || step.Verdict != "denied" ||
					step.Method != http.MethodPatch || step.Route != "/api/v2/issues/{key}" || step.Path != "/api/v2/issues/"+parent ||
					step.Code != "ISSUE_CHANGED" || step.Reason != "" || step.Input != "" {
					t.Errorf("the named stale-sequence capability answered %+v, want denied ISSUE_CHANGED before derived-child visibility", answer)
				}
			} else {
				apitest.RequireUnreadableStep(t, "the private child's close preflight", answer, http.MethodPatch, "/api/v2/issues/{key}")
			}
			call := rig.MakeCall(t, rig.class, "dispatch_issue_update", callArguments(targets, policy), nil)
			if call.Method != http.MethodPatch || call.Path != "/api/v2/issues/"+parent || call.Status != row.status || call.Code != row.code {
				t.Fatalf("the paired derived close took %s %s and answered %d %s, want PATCH /api/v2/issues/%s answering %d %s",
					call.Method, call.Path, call.Status, call.Body, parent, row.status, row.code)
			}
			if row.managed && !row.staleSequence && !strings.Contains(call.Body, child+" stays ") {
				t.Errorf("the paired write did not retain its derived-child authorization refusal: %s", call.Body)
			}
			apitest.RequireStepAsCall(t, row.name, step, call, want)
		})
	}
}

func TestCapabilityApprovedEmptyChecksContinueToLaterRules(t *testing.T) {
	fillCapabilityMatrixAlone(t, "issues")
	t.Parallel()
	for _, row := range []struct {
		name, issue string
		children    bool
		want        apitest.MatrixWant
		status      int
		code        string
	}{
		{name: "later-parent-status-conflict", issue: matrixIssue(matrixDeepRoot + 1),
			want: apitest.WantDenied("PARENT_STATUS_CONFLICT"), status: http.StatusConflict, code: "PARENT_STATUS_CONFLICT"},
		{name: "close-with-no-later-refusal", issue: matrixIssue(matrixDeepBottom), want: apitest.WantAllowed(), status: http.StatusOK},
		{name: "status-change-with-no-later-refusal", issue: matrixIssue(matrixDeepBottom), children: true, want: apitest.WantAllowed(), status: http.StatusOK},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := newCapabilityMatrixRig(t, capabilityMatrixFamilies["issues"], "browser")
			for _, twin := range []*testserver.BrokerTokenRig{rig.Check, rig.Call} {
				uploaded := twin.Serve(rig.class.Request(t, http.MethodPost, "/api/v1/issues/"+row.issue+"/artifacts",
					map[string]any{"name": "verification.md", "content": "# Verification\n\nNo automated checks apply.\n"}))
				apitest.RequireTaken(t, "upload prose-only Verification", uploaded, http.StatusCreated)
				document := apitest.DecodeBody[apitest.UploadedArtifact](t, uploaded)
				apitest.RequireTaken(t, "approve prose-only Verification", twin.Serve(rig.class.Request(t, http.MethodPost,
					"/api/v1/artifacts/"+document.Artifact.ID+"/reviews", map[string]any{"state": "approved"})), http.StatusCreated)
				testserver.AwaitSettled(t, twin.Database, document.Artifact.ID)
				apitest.WritePullRequestHeads(t, twin.Database, apitest.PullRequestHead{
					Repo: matrixCloseChecksRepo, Number: 902, State: "merged", Issue: row.issue, MergedAt: &apitest.MergedHeadsAt,
				})
			}
			targets := map[string]string{"issue": row.issue}
			policy := map[string]any{"status": "done"}
			if row.children {
				policy["include_children"] = true
			}
			answer := rig.TracedAsk(t, rig.class, "dispatch_issue_update", targets, policy)
			step := apitest.OneStep(t, row.name, answer)
			if answer.Command != "dispatch_issue_update" || answer.Decision != row.want.Verdict || len(answer.Gaps) != 0 ||
				step.Method != http.MethodPatch || step.Route != "/api/v2/issues/{key}" || step.Path != "/api/v2/issues/"+row.issue ||
				step.Verdict != row.want.Verdict || step.Reason != "" || step.Code != row.want.Code || step.Input != "" ||
				row.want.Verdict == "allowed" && step.Message != "" {
				t.Errorf("the approved empty close capability answered %+v, want %s at PATCH /api/v2/issues/%s", answer, row.want, row.issue)
			}
			call := rig.MakeCall(t, rig.class, "dispatch_issue_update", callArguments(targets, policy), nil)
			if call.Method != http.MethodPatch || call.Path != "/api/v2/issues/"+row.issue || call.Status != row.status || call.Code != row.code {
				t.Fatalf("the paired empty close took %s %s and answered %d %s, want PATCH /api/v2/issues/%s answering %d %s",
					call.Method, call.Path, call.Status, call.Body, row.issue, row.status, row.code)
			}
			apitest.RequireStepAsCall(t, row.name, step, call, row.want)
		})
	}
}

const matrixOutsideAssignee = "matrix-outside-assignee@example.com"

var matrixRestrictedAssignee = capabilityMatrixCase{tool: "dispatch_issue_update", state: "assignee-outside-a-restricted-members-project",
	targets: map[string]string{"issue": matrixIssue(matrixAssigned)}, policy: map[string]any{"assignee": matrixOutsideAssignee},
	want: matrixIssuesWant(apitest.WantAllowed(), nil), restricted: new(apitest.WantDenied("ASSIGNEE_NOT_ALLOWED"))}

func TestCapabilityRestrictedMemberAssignsOnlyThePeopleOfItsProject(t *testing.T) {
	fillCapabilityMatrixAlone(t, "issues")
	t.Parallel()
	for _, class := range []string{"project-scoped", "project-scoped-restricted"} {
		t.Run(class, func(t *testing.T) {
			t.Parallel()
			rig := newCapabilityMatrixRig(t, capabilityMatrixFamilies["issues"], class)
			for _, twin := range []*testserver.BrokerTokenRig{rig.Check, rig.Call} {
				testserver.SeedMember(t, twin.Database, twin.Deps, matrixRestrictedPerson, string(model.MemberRestricted), matrixIssues)
				testserver.SeedMember(t, twin.Database, twin.Deps, matrixOutsideAssignee, "full", "")
			}
			rig.Run(t, matrixRestrictedAssignee)
		})
	}
}

func fillCapabilityMatrixIssues(t *testing.T, fill capabilityMatrixFill) error {
	for _, project := range []string{matrixIssues, matrixIssuesPrivate, matrixIssuesUnruled, matrixIssuesProven} {
		apitest.RequireTaken(t, "create project "+project, fill.AsPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": project, "name": project}), http.StatusCreated)
	}
	labels := make([]string, contracts.MaxIssueLabels)
	for index := range labels {
		labels[index] = fmt.Sprintf("matrix-label-%02d", index)
	}
	for number, issue := range []map[string]any{
		matrixRenamed:            {"title": "The issue the matrix renames"},
		matrixOwnP0:              {"title": "An issue whose own priority is 0", "priority": 0},
		matrixPriorityTwo:        {"title": "An issue whose own priority is 2", "priority": 2},
		matrixDoneParent:         {"title": "A parent the matrix closes"},
		matrixMovedUnderDone:     {"title": "An issue the matrix moves under a done parent"},
		matrixPrivateChildParent: {"title": "A parent of an open child of a private project"},
		matrixAssigned:           {"title": "An issue the matrix assigns"},
		matrixLabelCap:           {"title": "An issue that holds the label cap", "labels": labels},
		matrixOpenParent:         {"title": "An open parent the matrix files under"},
		matrixFreeClaim:          {"title": "An issue nobody claims"},
		matrixPersonClaim:        {"title": "An issue a person claimed"},
		matrixSessionClaim:       {"title": "An issue a session claimed"},
		matrixClosed:             {"title": "An issue the matrix closes"},
		matrixPersonRelease:      {"title": "A person's claim the matrix releases"},
		matrixSessionRelease:     {"title": "A session's claim the matrix releases"},
		matrixNearCopied:         {"title": matrixNearCopiedTitle},
		matrixLinkedIssue:        {"title": "An issue that links a GitHub issue"},
		matrixLinkedPull:         {"title": "An issue that links the pull request of the same number"},
		matrixLinkedElsewhere:    {"title": "An issue that links the GitHub issue another project imports"},
		matrixActorClaim:         {"title": "An issue a claim naming another session asks about"},
		matrixActorRelease:       {"title": "An issue a release naming another session asks about"},
		matrixMoved:              {"title": "An issue the matrix moves on the board"},
		matrixLegionRoot:         {"title": "The root of a tree Legion runs", "labels": []string{legion.Label}},
		matrixLegionChild:        {"title": "A child Legion runs", "parent": matrixIssue(matrixLegionRoot)},
		matrixLegionLabelled:     {"title": "An issue that carries the legion label", "labels": []string{legion.Label}},
		matrixClosedChild:        {"title": "A closed child the matrix reopens", "parent": matrixIssue(matrixOpenParent)},
		matrixMovedClose:         {"title": "An issue the matrix closes at priority 0 with a move next to itself"},
		matrixValidMoveClose:     {"title": "An issue the matrix closes with a move to a valid place"},
		matrixLabelCapMoved:      {"title": "An issue that holds the label cap, moved under a done parent", "labels": labels},
		matrixLegionMovedClose:   {"title": "An issue that carries the legion label, closed with a move and its labels replaced", "labels": []string{legion.Label}},
		matrixArchitectChild:     {"title": "An unstarted child whose architect was published without daemon proof", "parent": matrixIssue(matrixLegionRoot)},
	} {
		if number == 0 {
			continue
		}
		issue["project"], issue["force"] = matrixIssues, true
		if created := apitest.CreatedIssue(t, "file "+matrixIssue(number), fill.AsPerson(t, http.MethodPost, "/api/v1/issues", issue)); created.Key != matrixIssue(number) {
			return fmt.Errorf("filed %s, want %s", created.Key, matrixIssue(number))
		}
	}
	for number := matrixDeepRoot; number <= matrixDeepBottom; number++ {
		issue := map[string]any{"project": matrixIssues, "title": fmt.Sprintf("Level %d of a deep chain", number-matrixDeepRoot), "force": true}
		if number > matrixDeepRoot {
			issue["parent"] = matrixIssue(number - 1)
		}
		if created := apitest.CreatedIssue(t, "file "+matrixIssue(number), fill.AsPerson(t, http.MethodPost, "/api/v1/issues", issue)); created.Key != matrixIssue(number) {
			return fmt.Errorf("filed %s, want %s", created.Key, matrixIssue(number))
		}
	}
	for _, each := range []struct {
		number int
		issue  map[string]any
	}{
		{matrixCascadeParent, map[string]any{"title": "A parent the matrix closes with its open child"}},
		{matrixCascadeChild, map[string]any{"title": "An open child its parent's close closes", "parent": matrixIssue(matrixCascadeParent)}},
		{matrixUnlinkParent, map[string]any{"title": "A parent the matrix closes after it unlinks its open child"}},
		{matrixUnlinkChild, map[string]any{"title": "An open child its parent's close unlinks", "parent": matrixIssue(matrixUnlinkParent)}},
	} {
		each.issue["project"], each.issue["force"] = matrixIssues, true
		if created := apitest.CreatedIssue(t, "file "+matrixIssue(each.number), fill.AsPerson(t, http.MethodPost, "/api/v1/issues", each.issue)); created.Key != matrixIssue(each.number) {
			return fmt.Errorf("filed %s, want %s", created.Key, matrixIssue(each.number))
		}
	}
	apitest.UploadDocument(t, fill.handler, "/api/v1/issues/"+matrixIssue(matrixAssigned), "verification.md", matrixCloseCheck)
	apitest.CreatedIssue(t, "file the private child", fill.AsPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": matrixIssuesPrivate, "title": "An open child of a private project", "parent": matrixIssue(matrixPrivateChildParent), "force": true,
	}))
	for number, issue := range []map[string]any{
		matrixUnruledParent:       {"title": "A parent the matrix closes with its child where the rule does not hold"},
		matrixUnruledParentChild:  {"title": "An open child closed with its parent", "parent": matrixUnruledIssue(matrixUnruledParent)},
		matrixUnruledClosed:       {"title": "A parent the matrix closes over its open child"},
		matrixUnruledClosedChild:  {"title": "An open child its parent's close leaves open", "parent": matrixUnruledIssue(matrixUnruledClosed)},
		matrixUnruledDone:         {"title": "A done parent where the rule does not hold"},
		matrixUnruledMoved:        {"title": "An issue the matrix moves under a done parent where the rule does not hold"},
		matrixUnruledChecksParent: {"title": "A parent whose merged child's Verification check has no result"},
		matrixUnruledChecksStatusChange: {"title": "A merged issue whose Verification check has no result, which a status change closes",
			"parent": matrixUnruledIssue(matrixUnruledChecksParent)},
		matrixUnruledUnmergedStatusChange: {"title": "An issue with a Verification check and no merged pull request, which a status change closes"},
		matrixUnruledChecksClose:          {"title": "A merged issue whose Verification check has no result, which an update closes"},
		matrixUnruledUnverifiedClose:      {"title": "A merged issue with no Verification document, which an update closes"},
		matrixUnruledBasisMoves: {"title": "An issue that links a merged pull request of its own repository and holds a Verification check",
			"repo": matrixCloseChecksRepo},
		matrixUnruledPassingStatusChange: {"title": "A merged issue whose Verification check passes, which a status change closes"},
		matrixUnruledPassingClose:        {"title": "A merged issue whose Verification check passes, which an update closes"},
		matrixUnruledUnreadStatusChange: {"title": "A merged issue whose Verification check Dispatch cannot read, which a status change closes",
			"repo": matrixCloseChecksRepo},
		matrixUnruledUnreadClose: {"title": "A merged issue whose Verification check Dispatch cannot read, which an update closes",
			"repo": matrixCloseChecksRepo},
	} {
		if number == 0 {
			continue
		}
		issue["project"], issue["force"] = matrixIssuesUnruled, true
		if created := apitest.CreatedIssue(t, "file "+matrixUnruledIssue(number), fill.AsPerson(t, http.MethodPost, "/api/v1/issues", issue)); created.Key != matrixUnruledIssue(number) {
			return fmt.Errorf("filed %s, want %s", created.Key, matrixUnruledIssue(number))
		}
	}
	for number, check := range map[int]string{
		matrixUnruledChecksStatusChange: matrixCloseCheck, matrixUnruledUnmergedStatusChange: matrixCloseCheck, matrixUnruledChecksClose: matrixCloseCheck,
		matrixUnruledPassingStatusChange: matrixCloseCheck, matrixUnruledPassingClose: matrixCloseCheck,
		matrixUnruledUnreadStatusChange: matrixUnreadCloseCheck, matrixUnruledUnreadClose: matrixUnreadCloseCheck,
	} {
		apitest.UploadDocument(t, fill.handler, "/api/v1/issues/"+matrixUnruledIssue(number), "verification.md", check)
	}
	for _, number := range []int{matrixUnruledChecksStatusChange, matrixUnruledChecksClose, matrixUnruledUnverifiedClose, matrixUnruledPassingStatusChange,
		matrixUnruledPassingClose, matrixUnruledUnreadStatusChange, matrixUnruledUnreadClose} {
		apitest.WritePullRequestHeads(t, fill.database, apitest.PullRequestHead{
			Repo: matrixCloseChecksRepo, Number: number, State: "merged", Issue: matrixUnruledIssue(number), MergedAt: &apitest.MergedHeadsAt,
		})
	}
	for _, number := range []int{matrixUnruledPassingStatusChange, matrixUnruledPassingClose} {
		apitest.RecordResultAsSession(t, fill.handler, matrixUnruledIssue(number), apitest.BrokerTestSession, apitest.ResultBody("k1", "pass", fmt.Sprintf("%040d", number), nil))
	}
	basisMoves := matrixUnruledIssue(matrixUnruledBasisMoves)
	apitest.LinkPullRequests(t, fill.handler, basisMoves, "https://github.com/"+matrixCloseChecksRepo+"/pull/"+strconv.Itoa(matrixUnruledBasisMoves))
	apitest.UploadDocument(t, fill.handler, "/api/v1/issues/"+basisMoves, "verification.md", matrixCloseCheck)
	apitest.WritePullRequestHeads(t, fill.database, apitest.PullRequestHead{Repo: matrixCloseChecksRepo, Number: matrixUnruledBasisMoves, State: "merged", MergedAt: &apitest.MergedHeadsAt})
	for number, issue := range []map[string]any{
		matrixUnprovenArchitectRoot:  {"title": "A Legion root whose architect has no daemon publication proof", "labels": []string{legion.Label}},
		matrixUnprovenArchitectChild: {"title": "An unstarted child whose architect needs daemon republication", "parent": matrixProvenIssue(matrixUnprovenArchitectRoot)},
		matrixProvenArchitectRoot:    {"title": "A Legion root whose architect has daemon publication proof", "labels": []string{legion.Label}},
		matrixProvenArchitectChild:   {"title": "An unstarted child whose architect the daemon proved", "parent": matrixProvenIssue(matrixProvenArchitectRoot)},
	} {
		if number == 0 {
			continue
		}
		issue["project"], issue["force"] = matrixIssuesProven, true
		if created := apitest.CreatedIssue(t, "file "+matrixProvenIssue(number), fill.AsPerson(t, http.MethodPost, "/api/v1/issues", issue)); created.Key != matrixProvenIssue(number) {
			return fmt.Errorf("filed %s, want %s", created.Key, matrixProvenIssue(number))
		}
	}
	apitest.RequireTaken(t, "require proven sessions in "+matrixIssuesProven, fill.AsPerson(t, http.MethodPut,
		"/api/v1/projects/"+matrixIssuesProven+"/proven-sessions", map[string]any{}), http.StatusOK)
	for _, key := range []string{matrixIssue(matrixDoneParent), matrixIssue(matrixClosed), matrixIssue(matrixClosedChild), matrixUnruledIssue(matrixUnruledDone)} {
		apitest.RequireTaken(t, "close "+key, fill.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"status": "done"}), http.StatusOK)
	}
	tx, err := fill.database.Pool.Begin(fill.ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(fill.ctx) }()
	for number, holder := range map[int]model.Actor{
		matrixPersonClaim: matrixClaimPerson, matrixPersonRelease: matrixClaimPerson,
		matrixSessionClaim: matrixClaimSession, matrixSessionRelease: matrixClaimSession,
	} {
		if err := core.WriteIssueClaimForTest(fill.ctx, tx, matrixIssue(number), &holder); err != nil {
			return fmt.Errorf("claim %s: %w", matrixIssue(number), err)
		}
	}
	if _, err := tx.Exec(fill.ctx, `set local legion.role_holders_by_session = 'on'`); err != nil {
		return err
	}
	for _, holder := range []struct {
		key    string
		proven bool
	}{
		{matrixIssue(matrixLegionRoot), false},
		{matrixProvenIssue(matrixUnprovenArchitectRoot), false},
		{matrixProvenIssue(matrixProvenArchitectRoot), true},
	} {
		if _, err := tx.Exec(fill.ctx, `with published as (
			insert into issue_role_session_holders (issue_key, role, session, daemon_proven)
			values ($1, 'architect', $2, $3)
		)
		insert into issue_role_holders (issue_key, role, session) values ($1, 'architect', $2)`,
			holder.key, apitest.BrokerTestSession, holder.proven); err != nil {
			return fmt.Errorf("publish the architect of %s: %w", holder.key, err)
		}
	}
	for number, url := range map[int]string{
		matrixLinkedIssue:     core.ExternalURLForTest(matrixTwiceLinkedRepo, matrixTwiceLinkedNumber),
		matrixLinkedPull:      "https://github.com/" + matrixTwiceLinkedRepo + "/pull/" + matrixTwiceLinkedNumber,
		matrixLinkedElsewhere: "https://github.com/Acme/Matrix/pull/9",
	} {
		if _, err := tx.Exec(fill.ctx, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'github_issue')`, matrixIssue(number), url); err != nil {
			return fmt.Errorf("link %s: %w", matrixIssue(number), err)
		}
	}
	by := model.Actor{Kind: "user", ID: apitest.BrokerTestPerson}
	if _, _, err := access.SetOwner(fill.ctx, tx, fill.deps.Events, matrixIssuesPrivate, apitest.BrokerTestPerson, by); err != nil {
		return err
	}
	if _, _, err := access.SetVisibility(fill.ctx, tx, fill.deps.Events, matrixIssuesPrivate, model.ProjectPrivate, by); err != nil {
		return err
	}
	return tx.Commit(fill.ctx)
}

func matrixPrivateReaders(want apitest.MatrixWant) map[string]apitest.MatrixWant {
	return map[string]apitest.MatrixWant{"browser": want, "writing-personal": want}
}

var matrixBlockersPastTheCap = slices.Repeat([]any{matrixIssue(matrixRenamed)}, contracts.MaxIssueBlockers+1)

var matrixIssuesGate = map[string]apitest.MatrixWant{
	"read-only-broker":   apitest.WantDenied("READ_ONLY_TOKEN"),
	"cut":                apitest.WantDenied("READ_ONLY_TOKEN"),
	"read-only-personal": apitest.WantDenied("READ_ONLY_TOKEN"),
	"results-only":       apitest.WantDenied("RESULTS_ONLY_TOKEN"),
	"approve-only":       apitest.WantDenied("APPROVE_ONLY_TOKEN"),
	"service-broker":     apitest.WantDenied("SIGN_IN_REQUIRED"),
}

var matrixPersonScoped = map[string]apitest.MatrixWant{
	"browser": apitest.WantAllowed(), "person-broker": apitest.WantAllowed(), "box-sign-in": apitest.WantAllowed(), "writing-personal": apitest.WantAllowed(),
}

func matrixIssuesWant(writer apitest.MatrixWant, byClass map[string]apitest.MatrixWant) func(apitest.CredentialClass) apitest.MatrixWant {
	return func(class apitest.CredentialClass) apitest.MatrixWant {
		if gate, gated := matrixIssuesGate[class.Name]; gated {
			return gate
		}
		if want, named := byClass[class.Name]; named {
			return want
		}
		return writer
	}
}

func wantCloseMoveAtCall(status int) apitest.MatrixWant {
	want := apitest.WantRuleAtCall("RANK_INPUT")
	want.Status, want.Message = status, "a close plans its move on the board only after statements the check cannot read, "+
		"so only the call decides whether the plan refuses the move"
	return want
}

func wantCloseChecksAtCall(status int) apitest.MatrixWant {
	want := apitest.WantRuleAtCallAnswering("ISSUE_CHECKS_NOT_PASSING", status)
	want.Message = "the close's check results read GitHub-derived state (deploys, default branches, commit attribution and CI discovery) " +
		"on the call's own pool, which only the call reads"
	return want
}

var matrixCreateGate = map[string]apitest.MatrixWant{
	"project-scoped": apitest.WantDenied("ISSUE_CREATE_SCOPE_REQUIRED"),
	"shared-agent":   apitest.WantDenied("ISSUE_CREATE_SCOPE_REQUIRED"),
	"service-token":  apitest.WantDenied("ISSUE_CREATE_SCOPE_REQUIRED"),
}

func matrixCreateWant(writer apitest.MatrixWant, byClass map[string]apitest.MatrixWant) func(apitest.CredentialClass) apitest.MatrixWant {
	return func(class apitest.CredentialClass) apitest.MatrixWant {
		if gate, gated := matrixIssuesGate[class.Name]; gated {
			return gate
		}
		if gate, gated := matrixCreateGate[class.Name]; gated {
			return gate
		}
		if want, named := byClass[class.Name]; named {
			return want
		}
		return writer
	}
}

var capabilityMatrixIssuesCases = []capabilityMatrixCase{
	{tool: "dispatch_issue_update", state: "renamed",
		targets: map[string]string{"issue": matrixIssue(matrixRenamed)}, policy: map[string]any{"title": "Renamed by the matrix"},
		want: matrixIssuesWant(apitest.WantAllowed(), nil)},
	{tool: "dispatch_issue_update", state: "own-priority-0",
		targets: map[string]string{"issue": matrixIssue(matrixOwnP0)}, policy: map[string]any{"priority": 0},
		want: matrixIssuesWant(apitest.WantAllowed(), nil)},
	{tool: "dispatch_issue_update", state: "priority-2-to-0",
		targets: map[string]string{"issue": matrixIssue(matrixPriorityTwo)}, policy: map[string]any{"priority": 0},
		want:       matrixIssuesWant(apitest.WantDenied("OAUTH_SCOPE_REQUIRED"), map[string]apitest.MatrixWant{"browser": apitest.WantAllowed()}),
		restricted: new(wantTargetWritable())},
	{tool: "dispatch_issue_update", state: "under-a-done-parent",
		targets: map[string]string{"issue": matrixIssue(matrixMovedUnderDone)}, policy: map[string]any{"parent": matrixIssue(matrixDoneParent)},
		want: matrixIssuesWant(apitest.WantDenied("PARENT_STATUS_CONFLICT"), nil)},
	{tool: "dispatch_issue_update", state: "close-with-a-private-open-child",
		targets: map[string]string{"issue": matrixIssue(matrixPrivateChildParent)}, policy: map[string]any{"status": "done"},
		want: matrixIssuesWant(apitest.WantDenied("PARENT_STATUS_CONFLICT"), nil)},
	{tool: "dispatch_issue_update", state: "assignee-not-allowed",
		targets: map[string]string{"issue": matrixIssue(matrixAssigned)}, policy: map[string]any{"assignee": "matrix-nobody-allowed"},
		want: matrixIssuesWant(apitest.WantDenied("ASSIGNEE_NOT_ALLOWED"), nil)},
	{tool: "dispatch_issue_update", state: "labels-past-the-cap",
		targets: map[string]string{"issue": matrixIssue(matrixLabelCap)}, policy: map[string]any{"labels_add": []any{"matrix-label-past-the-cap"}},
		want: matrixIssuesWant(apitest.WantDenied("LABELS_INPUT"), nil)},
	{tool: "dispatch_issue_update", state: "blank-label",
		targets: map[string]string{"issue": matrixIssue(matrixAssigned)}, policy: map[string]any{"labels": []any{" "}},
		want:       matrixIssuesWant(apitest.WantDenied("LABELS_INPUT"), nil),
		restricted: matrixBodyBeforeTheTarget("LABELS_INPUT")},
	{tool: "dispatch_issue_update", state: "blank-title",
		targets: map[string]string{"issue": matrixIssue(matrixAssigned)}, policy: map[string]any{"title": "   "},
		want:       matrixIssuesWant(apitest.WantDenied("INVALID_ISSUE"), nil),
		restricted: matrixBodyBeforeTheTarget("INVALID_ISSUE")},
	{tool: "dispatch_issue_update", state: "stale-sequence",
		targets: map[string]string{"issue": matrixIssue(matrixAssigned)}, policy: map[string]any{"title": "Renamed past a stale read", "expected_sequence": 0},
		want: matrixIssuesWant(apitest.WantDenied("ISSUE_CHANGED"), nil)},
	{tool: "dispatch_issue_update", state: "status-change-on-a-stale-sequence",
		targets: map[string]string{"issue": matrixIssue(matrixAssigned)}, policy: map[string]any{"status": "done", "include_children": true, "expected_sequence": 0},
		want: matrixIssuesWant(apitest.WantDenied("ISSUE_CHANGED"), nil)},
	{tool: "dispatch_issue_update", state: "unknown-component",
		targets: map[string]string{"issue": matrixIssue(matrixAssigned)}, policy: map[string]any{"components": map[string]any{"mode": "explicit", "ids": []any{"matrix-no-such-component"}}},
		want: matrixIssuesWant(apitest.WantDenied("COMPONENTS_INPUT"), nil)},
	{tool: "dispatch_issue_update", state: "under-a-missing-parent",
		targets: map[string]string{"issue": matrixIssue(matrixAssigned)}, policy: map[string]any{"parent": matrixIssue(999)},
		want: matrixIssuesWant(apitest.WantDenied("PARENT_INPUT"), nil)},
	{tool: "dispatch_issue_update", state: "past-the-depth-cap",
		targets: map[string]string{"issue": matrixIssue(matrixAssigned)}, policy: map[string]any{"parent": matrixIssue(matrixDeepBottom)},
		want: matrixIssuesWant(apitest.WantDenied("PARENT_TOO_DEEP"), nil)},
	{tool: "dispatch_issue_update", state: "close-past-the-depth-cap-of-an-issue-with-a-check",
		targets: map[string]string{"issue": matrixIssue(matrixAssigned)}, policy: map[string]any{"status": "done", "parent": matrixIssue(matrixDeepBottom)},
		want: matrixIssuesWant(apitest.WantDenied("PARENT_TOO_DEEP"), nil)},
	{tool: "dispatch_issue_update", state: "advances-two-without-a-revision",
		targets: map[string]string{"issue": matrixIssue(matrixAssigned)}, policy: map[string]any{"advances": []any{capabilityMissingID, apitest.CapabilityPrivateComment}},
		want: matrixIssuesWant(apitest.WantRuleAtCall("ADVANCES_REVISION"), nil)},
	{tool: "dispatch_issue_update", state: "advances-a-missing-priority",
		targets: map[string]string{"issue": matrixIssue(matrixAssigned)}, policy: map[string]any{"advances": []any{capabilityMissingID}},
		want: matrixIssuesWant(apitest.WantDenied("ADVANCES_INPUT"), nil)},
	{tool: "dispatch_issue_update", state: "closed-issue-renamed",
		targets: map[string]string{"issue": matrixIssue(matrixClosed)}, policy: map[string]any{"title": "Renamed while closed"},
		want: matrixIssuesWant(apitest.WantDenied("ISSUE_CLOSED"), nil)},
	{tool: "dispatch_issue_update", state: "parent-in-a-private-project",
		targets: map[string]string{"issue": matrixIssue(matrixRenamed)}, policy: map[string]any{"parent": matrixIssuesPrivate + "-1"},
		want:   matrixIssuesWant(apitest.WantDenied("PARENT_INPUT"), matrixPrivateReaders(apitest.WantRuleAtCall("ISSUE_CYCLE"))),
		unseen: new(apitest.MatrixWant{Verdict: "at-call", Reason: "TARGET_NOT_READABLE", Status: http.StatusOK})},
	{tool: "dispatch_issue_update", state: "under-a-readable-parent",
		targets: map[string]string{"issue": matrixIssue(matrixRenamed)}, policy: map[string]any{"parent": matrixIssue(matrixPriorityTwo)},
		want: matrixIssuesWant(apitest.WantRuleAtCallAnswering("ISSUE_CYCLE", http.StatusOK), nil)},
	{tool: "dispatch_issue_update", state: "under-itself",
		targets: map[string]string{"issue": matrixIssue(matrixRenamed)}, policy: map[string]any{"parent": matrixIssue(matrixRenamed)},
		want: matrixIssuesWant(apitest.WantDenied("PARENT_INPUT"), nil)},
	{tool: "dispatch_issue_update", state: "blank-title-under-a-private-parent",
		targets: map[string]string{"issue": matrixIssue(matrixRenamed)}, policy: map[string]any{"title": "   ", "parent": matrixIssuesPrivate + "-1"},
		want:       matrixIssuesWant(apitest.WantDenied("INVALID_ISSUE"), nil),
		restricted: matrixBodyBeforeTheTarget("INVALID_ISSUE")},
	{tool: "dispatch_issue_update", state: "close-with-its-private-child",
		targets: map[string]string{"issue": matrixIssue(matrixPrivateChildParent)}, policy: map[string]any{"status": "done", "include_children": true},
		want:   matrixIssuesWant(apitest.WantDenied("PARENT_STATUS_CONFLICT"), matrixPrivateReaders(apitest.WantRuleAtCall("PARENT_STATUS_CONFLICT"))),
		unseen: new(wantTargetWritable())},
	{tool: "dispatch_issue_update", state: "actor-of-another-session",
		targets: map[string]string{"issue": matrixIssue(matrixRenamed)}, policy: map[string]any{"title": "Renamed naming another session", "actor": matrixOtherSession},
		added: map[string]any{"actor": matrixOtherSession},
		want:  matrixIssuesWant(apitest.WantAllowed(), matrixProvingSession)},
	{tool: "dispatch_issue_update", state: "moved-between-two-issues",
		targets: map[string]string{"issue": matrixIssue(matrixMoved)}, policy: map[string]any{"after": matrixIssue(matrixOwnP0), "before": matrixIssue(matrixPriorityTwo)},
		want: matrixIssuesWant(apitest.WantAllowed(), nil)},
	{tool: "dispatch_issue_update", state: "moved-next-to-itself",
		targets: map[string]string{"issue": matrixIssue(matrixMoved)}, policy: map[string]any{"before": matrixIssue(matrixMoved)},
		want: matrixIssuesWant(apitest.WantDenied("RANK_INPUT"), nil)},
	{tool: "dispatch_issue_update", state: "moved-between-unordered-neighbours",
		targets: map[string]string{"issue": matrixIssue(matrixMoved)}, policy: map[string]any{"after": matrixIssue(matrixPriorityTwo), "before": matrixIssue(matrixOwnP0)},
		want: matrixIssuesWant(apitest.WantDenied("RANK_INPUT"), nil)},
	{tool: "dispatch_issue_update", state: "moved-after-a-private-issue",
		targets: map[string]string{"issue": matrixIssue(matrixMoved)}, policy: map[string]any{"after": matrixIssuesPrivate + "-1", "before": matrixIssue(matrixOwnP0)},
		want: matrixIssuesWant(apitest.WantDenied("RANK_INPUT"), matrixPrivateReaders(apitest.WantAllowed()))},
	{tool: "dispatch_issue_update", state: "closed-issue-moved",
		targets: map[string]string{"issue": matrixIssue(matrixClosed)}, policy: map[string]any{"after": matrixIssue(matrixOwnP0), "before": matrixIssue(matrixPriorityTwo)},
		want: matrixIssuesWant(apitest.WantAllowed(), nil)},
	{tool: "dispatch_issue_update", state: "close-at-priority-0-moved-next-to-itself",
		targets:    map[string]string{"issue": matrixIssue(matrixMovedClose)},
		policy:     map[string]any{"status": "done", "priority": 0, "before": matrixIssue(matrixMovedClose)},
		want:       matrixIssuesWant(apitest.WantDenied("OAUTH_SCOPE_REQUIRED"), map[string]apitest.MatrixWant{"browser": wantCloseMoveAtCall(http.StatusBadRequest)}),
		restricted: new(wantTargetWritable())},
	{tool: "dispatch_issue_update", state: "close-moved-to-a-valid-place",
		targets:    map[string]string{"issue": matrixIssue(matrixValidMoveClose)},
		policy:     map[string]any{"status": "done", "after": matrixIssue(matrixOwnP0), "before": matrixIssue(matrixPriorityTwo)},
		want:       matrixIssuesWant(wantCloseMoveAtCall(0), nil),
		restricted: new(wantTargetWritable())},
	{tool: "dispatch_issue_update", state: "close-moved-replacing-the-legion-label",
		targets: map[string]string{"issue": matrixIssue(matrixLegionMovedClose)},
		policy: map[string]any{"status": "done", "labels": []any{"matrix-unlabelled"}, "after": matrixIssue(matrixOwnP0),
			"before": matrixIssue(matrixPriorityTwo)},
		want: matrixIssuesWant(apitest.WantDenied("LEGION_LABEL_NOT_PERMITTED"), map[string]apitest.MatrixWant{"browser": wantCloseMoveAtCall(0),
			"person-broker": wantCloseMoveAtCall(0), "box-sign-in": wantCloseMoveAtCall(0), "writing-personal": wantCloseMoveAtCall(0)}),
		pod: new(apitest.WantDenied("LEGION_LABEL_NOT_PERMITTED"))},
	{tool: "dispatch_issue_update", state: "labels-past-the-cap-under-a-done-parent",
		targets: map[string]string{"issue": matrixIssue(matrixLabelCapMoved)},
		policy:  map[string]any{"labels_add": []any{"matrix-label-past-the-cap"}, "parent": matrixIssue(matrixDoneParent)},
		want:    matrixIssuesWant(apitest.WantDenied("PARENT_STATUS_CONFLICT"), nil)},
	{tool: "dispatch_issue_update", state: "status-change-with-a-move",
		targets: map[string]string{"issue": matrixIssue(matrixAssigned)}, policy: map[string]any{"status": "done", "include_children": true, "before": matrixIssue(matrixOwnP0)},
		want:       matrixIssuesWant(apitest.WantDenied("STATUS_CHANGE_INPUT"), nil),
		restricted: matrixBodyBeforeTheTarget("STATUS_CHANGE_INPUT")},
	{tool: "dispatch_issue_update", state: "missing-issue",
		targets: map[string]string{"issue": matrixIssue(999)}, policy: map[string]any{"title": "Renamed where no issue stands"},
		want: matrixIssuesWant(wantTargetNotReadable(), matrixUnreadableTarget)},
	{tool: "dispatch_issue_update", state: "legion-child-started",
		targets: map[string]string{"issue": matrixIssue(matrixLegionChild)}, policy: map[string]any{"status": "in_progress"},
		want: matrixIssuesWant(apitest.WantDenied("STATUS_WRITE_NOT_PERMITTED"), matrixPersonScoped),
		pod:  new(apitest.WantDenied("STATUS_WRITE_NOT_PERMITTED"))},
	{tool: "dispatch_issue_update", state: "legion-child-todo-with-legacy-architect",
		targets: map[string]string{"issue": matrixIssue(matrixArchitectChild)}, policy: map[string]any{"status": "todo"},
		want: matrixIssuesWant(apitest.WantDenied("STATUS_WRITE_NOT_PERMITTED"), matrixPersonScoped),
		pod:  new(apitest.WantAllowed())},
	{tool: "dispatch_issue_update", state: "legion-child-todo-with-unproven-architect",
		targets: map[string]string{"issue": matrixProvenIssue(matrixUnprovenArchitectChild)}, policy: map[string]any{"status": "todo"},
		want: matrixIssuesWant(apitest.WantDenied("STATUS_WRITE_NOT_PERMITTED"), matrixPersonScoped),
		pod: new(apitest.MatrixWant{Verdict: "denied", Code: "STATUS_WRITE_NOT_PERMITTED",
			Message: "The daemon must republish MXISSPR-1's role holders with its own credential."}),
		restricted: new(apitest.WantDenied("PROJECT_SCOPE"))},
	{tool: "dispatch_issue_update", state: "legion-child-todo-with-daemon-proven-architect",
		targets: map[string]string{"issue": matrixProvenIssue(matrixProvenArchitectChild)}, policy: map[string]any{"status": "todo"},
		want:       matrixIssuesWant(apitest.WantDenied("STATUS_WRITE_NOT_PERMITTED"), matrixPersonScoped),
		pod:        new(apitest.WantAllowed()),
		restricted: new(apitest.WantDenied("PROJECT_SCOPE"))},
	{tool: "dispatch_issue_update", state: "legion-label-removed",
		targets: map[string]string{"issue": matrixIssue(matrixLegionLabelled)}, policy: map[string]any{"labels": []any{"matrix-unlabelled"}},
		want: matrixIssuesWant(apitest.WantDenied("LEGION_LABEL_NOT_PERMITTED"), matrixPersonScoped),
		pod:  new(apitest.WantDenied("LEGION_LABEL_NOT_PERMITTED"))},
	{tool: "dispatch_issue_update", state: "closed-child-reopened",
		targets: map[string]string{"issue": matrixIssue(matrixClosedChild)}, policy: map[string]any{"status": "todo"},
		want: matrixIssuesWant(apitest.WantDenied("STATUS_WRITE_NOT_PERMITTED"), matrixPersonScoped),
		pod:  new(apitest.WantDenied("STATUS_WRITE_NOT_PERMITTED"))},
	{tool: "dispatch_issue_update", state: "children-closed-where-the-rule-does-not-hold",
		targets: map[string]string{"issue": matrixUnruledIssue(matrixUnruledParent)}, policy: map[string]any{"status": "done", "include_children": true},
		want:       matrixIssuesWant(apitest.WantAllowed(), nil),
		restricted: new(apitest.WantDenied("PROJECT_SCOPE"))},
	{tool: "dispatch_issue_update", state: "close-with-an-open-child-where-the-rule-does-not-hold",
		targets: map[string]string{"issue": matrixUnruledIssue(matrixUnruledClosed)}, policy: map[string]any{"status": "done"},
		want:       matrixIssuesWant(apitest.WantAllowed(), nil),
		restricted: new(apitest.WantDenied("PROJECT_SCOPE"))},
	{tool: "dispatch_issue_update", state: "under-a-done-parent-where-the-rule-does-not-hold",
		targets: map[string]string{"issue": matrixUnruledIssue(matrixUnruledMoved)}, policy: map[string]any{"parent": matrixUnruledIssue(matrixUnruledDone)},
		want:       matrixIssuesWant(apitest.WantRuleAtCall("ISSUE_CYCLE"), nil),
		restricted: new(apitest.WantDenied("PROJECT_SCOPE"))},
	{tool: "dispatch_issue_update", state: "status-change-closing-a-merged-issue-whose-check-has-no-result",
		targets: map[string]string{"issue": matrixUnruledIssue(matrixUnruledChecksStatusChange)}, policy: map[string]any{"status": "done", "include_children": true},
		want:       matrixIssuesWant(wantCloseChecksAtCall(http.StatusConflict), nil),
		restricted: new(apitest.WantDenied("PROJECT_SCOPE"))},
	{tool: "dispatch_issue_update", state: "status-change-closing-an-issue-with-a-check-and-no-merged-pull-request",
		targets: map[string]string{"issue": matrixUnruledIssue(matrixUnruledUnmergedStatusChange)}, policy: map[string]any{"status": "done", "include_children": true},
		want:       matrixIssuesWant(apitest.WantAllowed(), nil),
		restricted: new(apitest.WantDenied("PROJECT_SCOPE"))},
	{tool: "dispatch_issue_update", state: "close-of-a-merged-issue-whose-check-has-no-result",
		targets: map[string]string{"issue": matrixUnruledIssue(matrixUnruledChecksClose)}, policy: map[string]any{"status": "done"},
		want:       matrixIssuesWant(wantCloseChecksAtCall(http.StatusConflict), nil),
		restricted: new(apitest.WantDenied("PROJECT_SCOPE"))},
	{tool: "dispatch_issue_update", state: "close-of-a-merged-issue-with-no-verification-document",
		targets: map[string]string{"issue": matrixUnruledIssue(matrixUnruledUnverifiedClose)}, policy: map[string]any{"status": "done"},
		want:       matrixIssuesWant(apitest.WantAllowed(), nil),
		restricted: new(apitest.WantDenied("PROJECT_SCOPE"))},
	{tool: "dispatch_issue_update", state: "close-whose-repository-moves-the-basis-of-its-checks",
		targets: map[string]string{"issue": matrixUnruledIssue(matrixUnruledBasisMoves)}, policy: map[string]any{"status": "done", "repo": matrixElsewhereRepo},
		want:       matrixIssuesWant(apitest.WantDenied("ISSUE_CLOSE_BASIS_CHANGED"), nil),
		restricted: new(apitest.WantDenied("PROJECT_SCOPE"))},
	{tool: "dispatch_issue_update", state: "status-change-closing-a-merged-issue-whose-check-passes",
		targets: map[string]string{"issue": matrixUnruledIssue(matrixUnruledPassingStatusChange)}, policy: map[string]any{"status": "done", "include_children": true},
		want:       matrixIssuesWant(wantCloseChecksAtCall(http.StatusOK), nil),
		restricted: new(apitest.WantDenied("PROJECT_SCOPE"))},
	{tool: "dispatch_issue_update", state: "close-of-a-merged-issue-whose-check-passes",
		targets: map[string]string{"issue": matrixUnruledIssue(matrixUnruledPassingClose)}, policy: map[string]any{"status": "done"},
		want:       matrixIssuesWant(wantCloseChecksAtCall(http.StatusOK), nil),
		restricted: new(apitest.WantDenied("PROJECT_SCOPE"))},
	{tool: "dispatch_issue_update", state: "status-change-closing-a-merged-issue-whose-check-cannot-be-read",
		targets: map[string]string{"issue": matrixUnruledIssue(matrixUnruledUnreadStatusChange)}, policy: map[string]any{"status": "done", "include_children": true},
		want:       matrixIssuesWant(wantCloseChecksAtCall(http.StatusServiceUnavailable), nil),
		restricted: new(apitest.WantDenied("PROJECT_SCOPE"))},
	{tool: "dispatch_issue_update", state: "close-of-a-merged-issue-whose-check-cannot-be-read",
		targets: map[string]string{"issue": matrixUnruledIssue(matrixUnruledUnreadClose)}, policy: map[string]any{"status": "done"},
		want:       matrixIssuesWant(wantCloseChecksAtCall(http.StatusServiceUnavailable), nil),
		restricted: new(apitest.WantDenied("PROJECT_SCOPE"))},
	{tool: "dispatch_issue_update", state: "closed-with-its-open-child",
		targets: map[string]string{"issue": matrixIssue(matrixCascadeParent)}, policy: map[string]any{"status": "done", "include_children": true},
		want: matrixIssuesWant(apitest.WantRuleAtCallAnswering("PARENT_STATUS_CONFLICT", http.StatusOK), nil)},
	{tool: "dispatch_issue_update", state: "closed-unlinking-its-open-child",
		targets: map[string]string{"issue": matrixIssue(matrixUnlinkParent)}, policy: map[string]any{"status": "done", "unlink_children": true},
		want: matrixIssuesWant(apitest.WantRuleAtCallAnswering("PARENT_STATUS_CONFLICT", http.StatusOK), nil)},

	{tool: "dispatch_issue", state: "near-copy",
		policy: map[string]any{"project": matrixIssues, "title": "Rotate the signing keys of the matrix deployment each week"},
		want:   matrixCreateWant(apitest.WantRuleAtCall("POSSIBLE_DUPLICATE"), nil)},
	{tool: "dispatch_issue", state: "forced",
		policy: map[string]any{"project": matrixIssues, "title": "A forced create of the matrix", "force": true},
		want:   matrixCreateWant(apitest.WantAllowed(), nil)},
	{tool: "dispatch_issue", state: "under-an-open-parent", traced: true,
		policy: map[string]any{"project": matrixIssues, "title": "A child the matrix files", "parent": matrixIssue(matrixOpenParent), "force": true},
		want:   matrixCreateWant(apitest.WantAllowed(), nil)},
	{tool: "dispatch_issue", state: "under-a-done-parent",
		policy: map[string]any{"project": matrixIssues, "title": "A child of a done parent", "parent": matrixIssue(matrixDoneParent), "force": true},
		want:   matrixCreateWant(apitest.WantDenied("PARENT_STATUS_CONFLICT"), nil)},
	{tool: "dispatch_issue", state: "under-a-done-parent-where-the-rule-does-not-hold",
		policy: map[string]any{"project": matrixIssuesUnruled, "title": "A child of a done parent where the rule does not hold", "parent": matrixUnruledIssue(matrixUnruledDone), "force": true},
		want:   matrixCreateWant(apitest.WantAllowed(), nil)},
	{tool: "dispatch_issue", state: "missing-project",
		policy: map[string]any{"project": "MXNONE", "title": "A create in a project no row holds", "force": true},
		want:   matrixCreateWant(wantTargetNotReadable(), nil)},
	{tool: "dispatch_issue", state: "private-project",
		policy: map[string]any{"project": matrixIssuesPrivate, "title": "A create in a private project", "force": true},
		want:   matrixCreateWant(wantTargetNotReadable(), matrixPrivateReaders(apitest.WantAllowed()))},
	{tool: "dispatch_issue", state: "assignee-not-allowed",
		policy: map[string]any{"project": matrixIssues, "title": "A create for a login nobody allowed", "assignee": "matrix-nobody-allowed", "force": true},
		want:   matrixCreateWant(apitest.WantDenied("ASSIGNEE_NOT_ALLOWED"), nil)},
	{tool: "dispatch_issue", state: "priority-0",
		policy: map[string]any{"project": matrixIssues, "title": "A create at priority 0", "priority": 0, "force": true},
		want:   matrixCreateWant(apitest.WantDenied("OAUTH_SCOPE_REQUIRED"), map[string]apitest.MatrixWant{"browser": apitest.WantAllowed()})},
	{tool: "dispatch_issue", state: "under-a-p0-parent",
		policy: map[string]any{"project": matrixIssues, "title": "A child of a P0 parent", "parent": matrixIssue(matrixOwnP0), "force": true},
		want:   matrixCreateWant(apitest.WantDenied("OAUTH_SCOPE_REQUIRED"), map[string]apitest.MatrixWant{"browser": apitest.WantAllowed()})},
	{tool: "dispatch_issue", state: "under-a-private-parent",
		policy: map[string]any{"project": matrixIssues, "title": "A child of a private project's issue", "parent": matrixIssuesPrivate + "-1", "force": true},
		want:   matrixCreateWant(apitest.WantDenied("PARENT_INPUT"), matrixPrivateReaders(apitest.WantAllowed()))},
	{tool: "dispatch_issue", state: "under-a-missing-parent",
		policy: map[string]any{"project": matrixIssues, "title": "A child of an issue nobody filed", "parent": matrixIssue(999), "force": true},
		want:   matrixCreateWant(apitest.WantDenied("PARENT_INPUT"), nil)},
	{tool: "dispatch_issue", state: "past-the-depth-cap",
		policy: map[string]any{"project": matrixIssues, "title": "A child past the depth cap", "parent": matrixIssue(matrixDeepBottom), "force": true},
		want:   matrixCreateWant(apitest.WantDenied("PARENT_TOO_DEEP"), nil)},
	{tool: "dispatch_issue", state: "blocked-by-a-missing-issue",
		policy: map[string]any{"project": matrixIssues, "title": "A create that waits on an issue nobody filed", "blocked_by": []any{matrixIssue(999)}, "force": true},
		want:   matrixCreateWant(apitest.WantDenied("BLOCKED_BY_INPUT"), nil)},
	{tool: "dispatch_issue", state: "blocked-by-more-issues-than-the-cap",
		policy: map[string]any{"project": matrixIssues, "title": "A create that waits on more issues than one may", "blocked_by": matrixBlockersPastTheCap, "force": true},
		want:   matrixCreateWant(apitest.WantDenied("BLOCKED_BY_INPUT"), nil)},
	{tool: "dispatch_issue", state: "advances-a-missing-priority",
		policy: map[string]any{"project": matrixIssues, "title": "A create that advances a priority nobody made", "advances": []any{capabilityMissingID}, "force": true},
		want:   matrixCreateWant(apitest.WantDenied("ADVANCES_INPUT"), nil)},
	{tool: "dispatch_issue", state: "unknown-component",
		policy: map[string]any{"project": matrixIssues, "title": "A create on a component nobody imported", "components": map[string]any{"mode": "explicit", "ids": []any{"matrix-no-such-component"}}, "force": true},
		want:   matrixCreateWant(apitest.WantDenied("COMPONENTS_INPUT"), nil)},
	{tool: "dispatch_issue", state: "external-linked-twice",
		policy: map[string]any{"project": matrixIssues, "title": "An import of a GitHub issue two issues link", "external": matrixTwiceLinkedRepo + "#" + matrixTwiceLinkedNumber, "force": true},
		want:   matrixCreateWant(apitest.WantDenied("AMBIGUOUS_ISSUE_REF"), nil)},
	{tool: "dispatch_issue", state: "external-of-another-project",
		policy: map[string]any{"project": apitest.BrokerTestProject, "title": "An import of a GitHub issue another project holds", "external": matrixLinkedRef, "force": true},
		want:   matrixCreateWant(apitest.WantDenied("EXTERNAL_PROJECT_MISMATCH"), nil)},
	{tool: "dispatch_issue", state: "external-with-no-title",
		policy:   map[string]any{"project": matrixIssues, "external": "acme/matrix#11", "force": true},
		withheld: map[string]any{"title": "An import of a GitHub issue no issue links"},
		want:     matrixCreateWant(apitest.WantAllowed(), nil)},
	{tool: "dispatch_issue", state: "blank-title",
		policy: map[string]any{"project": matrixIssues, "title": "   ", "force": true},
		want:   matrixCreateWant(apitest.WantDenied("INVALID_ISSUE"), nil)},
	{tool: "dispatch_issue", state: "actor-of-another-session",
		policy: map[string]any{"project": matrixIssues, "title": "A create naming another session", "force": true, "actor": matrixOtherSession},
		added:  map[string]any{"actor": matrixOtherSession},
		want:   matrixCreateWant(apitest.WantAllowed(), matrixProvingSession)},

	{tool: "dispatch_claim", state: "free",
		targets: map[string]string{"issue": matrixIssue(matrixFreeClaim)},
		want:    matrixIssuesWant(apitest.WantAllowed(), nil)},
	{tool: "dispatch_claim", state: "person-held",
		targets: map[string]string{"issue": matrixIssue(matrixPersonClaim)},
		want:    matrixIssuesWant(apitest.WantDenied("ISSUE_CLAIMED"), nil)},
	{tool: "dispatch_claim", state: "session-held",
		targets: map[string]string{"issue": matrixIssue(matrixSessionClaim)},
		want:    matrixIssuesWant(apitest.WantRuleAtCall("ISSUE_CLAIMED"), nil)},
	{tool: "dispatch_claim", state: "closed",
		targets: map[string]string{"issue": matrixIssue(matrixClosed)},
		want:    matrixIssuesWant(apitest.WantDenied("ISSUE_CLOSED"), nil)},
	{tool: "dispatch_claim", state: "release-person-held",
		targets: map[string]string{"issue": matrixIssue(matrixPersonRelease)}, policy: map[string]any{"release": true},
		want: matrixIssuesWant(apitest.WantDenied("ISSUE_CLAIMED"), matrixPersonScoped)},
	{tool: "dispatch_claim", state: "release-session-held",
		targets: map[string]string{"issue": matrixIssue(matrixSessionRelease)}, policy: map[string]any{"release": true},
		want: matrixIssuesWant(apitest.WantRuleAtCall("ISSUE_CLAIMED"), matrixPersonScoped)},
	{tool: "dispatch_claim", state: "actor-of-another-session",
		targets: map[string]string{"issue": matrixIssue(matrixActorClaim)}, policy: map[string]any{"actor": matrixOtherSession},
		added: map[string]any{"actor": matrixOtherSession},
		want:  matrixIssuesWant(apitest.WantAllowed(), matrixProvingSession)},
	{tool: "dispatch_claim", state: "release-actor-of-another-session",
		targets: map[string]string{"issue": matrixIssue(matrixActorRelease)}, policy: map[string]any{"release": true, "actor": matrixOtherSession},
		added: map[string]any{"actor": matrixOtherSession},
		want:  matrixIssuesWant(apitest.WantAllowed(), matrixProvingSession)},
	{tool: "dispatch_claim", state: "missing-issue",
		targets: map[string]string{"issue": matrixIssue(999)},
		want:    matrixIssuesWant(wantTargetNotReadable(), matrixUnreadableTarget)},
	{tool: "dispatch_claim", state: "release-missing-issue",
		targets: map[string]string{"issue": matrixIssue(999)}, policy: map[string]any{"release": true},
		want: matrixIssuesWant(wantTargetNotReadable(), matrixUnreadableTarget)},
}

var matrixOtherSession = map[string]any{"kind": "session", "id": "ses_matrix_other"}

var matrixProvingSession = map[string]apitest.MatrixWant{
	"person-broker": apitest.WantDenied("ACTOR_SESSION_MISMATCH"), "project-scoped": apitest.WantDenied("ACTOR_SESSION_MISMATCH"),
	"box-sign-in": apitest.WantDenied("ACTOR_SESSION_MISMATCH"),
}
