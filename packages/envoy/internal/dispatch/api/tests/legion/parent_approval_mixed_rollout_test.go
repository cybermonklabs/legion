//go:build testhooks

package legion_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/poolguard"
)

func TestOlderCheckSettlementCannotConsumeParentVerificationRepair(t *testing.T) {
	t.Parallel()
	const check = "receipt"
	rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesBlock(check, apitest.CiCheckOrdinary, "The command exits successfully."))
	ctx := poolguard.WithTransactionTracking(t.Context())
	apitest.PublishGatedSteps(t, rig.Handler, apitest.CiJobProject, []string{})
	apitest.ApproveVersion(t, rig.Handler, rig.Verification, "alice", 1)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
	testserver.EachHeadResult(t, rig.Handler, rig.Issue, check, "tester", "pass", apitest.EachHeadH1)
	apitest.WantEvents(t, "the v1 pass", testserver.SettleOwed(t, rig), apitest.StateWant{Check: check, Head: apitest.EachHeadH1, State: "yes", Reason: ""})

	assertPublished := func(phase string, wantVersion int, wantState, wantReason string) {
		t.Helper()
		var version int
		var state, reason string
		if err := rig.Database.Pool.QueryRow(ctx, `
			select check_version, state, reason from check_states
			where issue_key = $1 and repo = $2 and head_sha = $3 and check_block_id = $4 and event_seq > 0
		`, rig.Issue, apitest.CiJobRepository, apitest.EachHeadH1, check).Scan(&version, &state, &reason); err != nil {
			t.Fatalf("%s: read the published check: %v", phase, err)
		}
		if version != wantVersion || state != wantState || reason != wantReason {
			t.Fatalf("%s: published v%d %s %q, want v%d %s %q", phase, version, state, reason, wantVersion, wantState, wantReason)
		}
	}
	readPublication := func(wantLag int64) (serial int64, basisOwed, parentOwed *string) {
		t.Helper()
		var verificationSerial int64
		if err := rig.Database.Pool.QueryRow(ctx, `
			select s.serial, s.verification_serial, s.basis_owed::text, s.parent_verification_owed::text
			from check_state_serials s join check_state_sets sets using (issue_key)
			where s.issue_key = $1 and sets.repo = $2 and sets.head_sha = $3
				and sets.event_seq > 0 and sets.verification_serial is not null
		`, rig.Issue, apitest.CiJobRepository, apitest.EachHeadH1).Scan(&serial, &verificationSerial, &basisOwed, &parentOwed); err != nil {
			t.Fatalf("read the check-state publication and its repair stamps: %v", err)
		}
		if serial-verificationSerial != wantLag {
			t.Fatalf("publication serial = %d, Verification serial = %d; want a lag of %d", serial, verificationSerial, wantLag)
		}
		return serial, basisOwed, parentOwed
	}

	rig.Upload(t, rig.Issue, apitest.CheckStatesBlock(check, apitest.CiCheckOrdinary, "The command exits successfully and prints a receipt."))
	testserver.SettleOwed(t, rig)
	assertPublished("before the upgrade", 2, "no", "no_result")
	before, _, _ := readPublication(0)

	// While the issue is still an ungated root, compute the draft as the previous release does for an ungated child.
	testserver.EachHeadResult(t, rig.Handler, rig.Issue, check, "tester", "fail", apitest.EachHeadH1)
	liveDraft, err := delivery.CheckStatesSettlerComputeForTest(rig.Settler, ctx, rig.Issue)
	if err != nil {
		t.Fatalf("compute the live draft's result: %v", err)
	}
	parent := rig.FileIssue(t, "Parent of the ungated issue")
	apitest.RequireTaken(t, "make the standing approval apply to the new child", apitest.DispatchRequest(t, rig.Handler,
		http.MethodPatch, "/api/v1/issues/"+rig.Issue, map[string]any{"parent": parent}, "alice"), http.StatusOK)

	// Give the old writer a repair it knows about, beside the separate repair left by the upgrade.
	rig.Exec(t, `update check_state_serials set basis_owed = pg_current_xact_id() where issue_key = $1`, rig.Issue)
	rig.Exec(t, `update check_state_serials set parent_verification_owed = pg_current_xact_id() where issue_key = $1`, rig.Issue)
	_, legacyOwed, parentOwed := readPublication(0)
	if legacyOwed == nil || parentOwed == nil {
		t.Fatal("the old publication needs an old repair stamp and a separate parent Verification repair stamp")
	}
	(*delivery.CheckStatesComputedBasisOwedForTest(&liveDraft)) = legacyOwed
	marks, failures, err := delivery.DueMarksOfForTest(ctx, rig.Database.Pool, rig.Issue)
	if err != nil || len(marks) == 0 {
		t.Fatalf("read the previous release's marks: %v, err = %v", marks, err)
	}
	if _, err := delivery.CheckStatesSettlerPublishForTest(rig.Settler, ctx, rig.Issue, marks, failures, liveDraft); err != nil {
		t.Fatalf("publish the previous release's settlement: %v", err)
	}
	assertPublished("after the previous release publishes", 2, "no", "fail")
	serial, oldOwed, stillOwed := readPublication(0)
	if serial <= before || oldOwed != nil || stillOwed == nil || *stillOwed != *parentOwed {
		t.Fatalf("the previous release published serial %d (was %d), old repair stamp present = %t, parent repair stamp unchanged = %t",
			serial, before, oldOwed != nil, stillOwed != nil && *stillOwed == *parentOwed)
	}
	if marks := apitest.MarksOf(t, rig.Database, rig.Issue); marks != 0 {
		t.Fatalf("the current settler must discover the repair without ordinary marks, got %d", marks)
	}

	delivery.CheckStatesSettlerPassForTest(rig.Settler, ctx)
	assertPublished("after the current release repairs", 1, "yes", "")
	repairedSerial, basisOwed, parentOwed := readPublication(0)
	if basisOwed != nil || parentOwed != nil {
		t.Fatal("the first repair left a Verification repair stamp")
	}

	rig.Exec(t, `select check_states_owe($1)`, rig.Issue)
	marks, _, err = delivery.DueMarksOfForTest(ctx, rig.Database.Pool, rig.Issue)
	if err != nil || len(marks) != 1 {
		t.Fatalf("read the later ordinary mark: %v, err = %v", marks, err)
	}
	publishLegacyCheckChange(t, ctx, rig, marks, liveDraft)
	assertPublished("after the legacy writer republishes the draft", 2, "no", "fail")
	legacySerial, basisOwed, parentOwed := readPublication(1)
	if legacySerial != repairedSerial+1 || basisOwed != nil || parentOwed != nil {
		t.Fatalf("legacy publication serial = %d, want %d with neither repair stamp", legacySerial, repairedSerial+1)
	}
	if marks := apitest.MarksOf(t, rig.Database, rig.Issue); marks != 0 {
		t.Fatalf("the legacy writer left %d ordinary marks, want none", marks)
	}

	after := apitest.LastEventID(t, rig.Database)
	repairs := 0
	(*core.CheckStatesHooksAfterComputeForTest(delivery.CheckStatesSettlerHooksForTest(rig.Settler))) = func(issue string) {
		if issue == rig.Issue {
			repairs++
		}
	}
	delivery.CheckStatesSettlerPassForTest(rig.Settler, ctx)
	assertPublished("after the current settler finds the serial mismatch", 1, "yes", "")
	if serial, basisOwed, parentOwed := readPublication(0); serial != legacySerial+1 || basisOwed != nil || parentOwed != nil {
		t.Fatalf("repair publication serial = %d, want %d with neither repair stamp", serial, legacySerial+1)
	}
	delivery.CheckStatesSettlerPassForTest(rig.Settler, ctx)
	apitest.WantEvents(t, "the serial mismatch is repaired once", apitest.CheckStateEventsAfter(t, rig.Database, after),
		apitest.StateWant{Check: check, Head: apitest.EachHeadH1, State: "yes", Reason: ""})
	if repairs != 1 {
		t.Fatalf("computes after the legacy publication = %d, want one", repairs)
	}
}

// The old writer can publish a changed result without replacing the check set.
func publishLegacyCheckChange(t *testing.T, ctx context.Context, rig *testserver.CheckStatesRig, marks []int64, draft delivery.CheckStatesComputedForTest) {
	t.Helper()
	if len(delivery.CheckStatesComputedHeadsForTest(&draft)) != 1 || len((*delivery.HeadStatesStatesForTest(&delivery.CheckStatesComputedHeadsForTest(&draft)[0]))) != 1 || delivery.CheckStatesComputedRetryForTest(&draft) || !delivery.CheckStatesComputedExpiresAtForTest(&draft).IsZero() {
		t.Fatal("legacy publication fixture needs one check change without a CI retry or expiry")
	}
	head := delivery.CheckStatesComputedHeadsForTest(&draft)[0]
	state := (*delivery.HeadStatesStatesForTest(&head))[0]
	tx, err := rig.Database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	owner := core.IssueOwnerForTest(rig.Issue)
	broker := delivery.CheckStatesSettlerEventsForTest(rig.Settler)
	if err := broker.LockOwners(ctx, tx, core.OwnerEventForTest(owner, model.CheckStateChangedEventType, model.CheckStatesActor, nil)); err != nil {
		t.Fatal(err)
	}
	serial, err := delivery.CheckStatesSerialForTest(ctx, tx, rig.Issue)
	if err != nil {
		t.Fatal(err)
	}
	serial++
	event, err := broker.Append(ctx, tx, core.OwnerEventForTest(owner, model.CheckStateChangedEventType, model.CheckStatesActor, model.CheckStateChangedEventPayload{
		Issue: rig.Issue, CheckArtifactID: delivery.CheckStatesComputedArtifactForTest(&draft), Repo: delivery.HeadStatesRepoForTest(&head), Head: delivery.HeadStatesHeadForTest(&head), Serial: serial,
		PullRequests: (*delivery.HeadStatesPullRequestsForTest(&head)), Checks: (*delivery.HeadStatesChecksForTest(&head)), Check: &(*delivery.CheckStateAtCheckForTest(&state)), CheckVersion: &(*delivery.CheckStateAtVersionForTest(&state)),
		State: &(*delivery.CheckStateAtStateForTest(&state)), Reason: (*delivery.CheckStateAtReasonForTest(&state)), Roles: (*delivery.CheckStateAtRolesForTest(&state)), Results: delivery.CheckStateAtResultsForTest(&state), CICase: delivery.CheckStateAtCiCaseForTest(&state),
	}))
	if err != nil {
		t.Fatal(err)
	}
	key := *delivery.NewCheckStateKeyForTest(delivery.CheckStateKeyFieldsForTest{Repo: delivery.HeadStatesRepoForTest(&head), Head: delivery.HeadStatesHeadForTest(&head), Check: (*delivery.CheckStateAtCheckForTest(&state))})
	if err := delivery.UpsertCheckStateForTest(ctx, tx, rig.Issue, key, delivery.CheckStatesComputedArtifactForTest(&draft), state, int64(event.Seq)); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `
		insert into check_state_serials (issue_key, serial) values ($1, $2)
		on conflict (issue_key) do update set serial = excluded.serial`, rig.Issue, serial); err != nil {
		t.Fatalf("store the legacy publication serial: %v", err)
	}
	if _, err := tx.Exec(ctx, `delete from check_states_owed where id = any($1)`, marks); err != nil {
		t.Fatalf("delete the marks settled by the legacy writer: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	broker.Publish(event)
}
