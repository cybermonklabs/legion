//go:build testhooks

package going_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestAnApprovalWhoseSignInEndsBeforeItsCommitIsRefusedAsAnEndedSignIn(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	lapse := &lapsingStatement{marker: "update going_plans set approver_kind", at: 1}
	lapse.lapse = func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 10*time.Second)
		defer cancel()
		if err := peoplestore.NewPgSessionStore(w.Db.Pool).RevokeSessions(ctx, apitest.CommandWitnessAlice); err != nil {
			t.Errorf("sign alice out: %v", err)
		}
	}
	api.ServerDepsForTest(w.Server).Store = storetest.TracedStore(t, w.Db, lapse)
	path, plan, _ := w.ProposeByToken(t)
	reviews := func() int64 {
		t.Helper()
		return apitest.CountRows(t, w.Db, `select count(*) from going_run_steps where run_id = $1::uuid and kind = 'person'`, plan.Run)
	}
	before := reviews()

	moved := plan
	moved.Version = "a version the plan no longer has"
	stale := w.ApproveUnderKey(t, path, moved, "approve-a-plan-that-changed")
	if code, told := testserver.RefusalOf(t, stale); stale.Code != http.StatusConflict || code != apicode.GoingPlanChanged.Name() {
		t.Fatalf("control: the approval of a plan that changed answers HTTP %d %s %q, want 409 %s", stale.Code, code, told, apicode.GoingPlanChanged.Name())
	}

	lapse.armed.Store(true)
	ended := w.ApproveUnderKey(t, path, plan, "approve-as-the-sign-in-ends")
	lapse.armed.Store(false)
	if got := lapse.seen.Load(); got != 1 {
		t.Fatalf("the approval wrote its approver %d times, want once, with the sign-out before its commit: HTTP %d %s", got, ended.Code, ended.Body)
	}
	if code, told := testserver.RefusalOf(t, ended); ended.Code != http.StatusUnauthorized || code != apicode.NoIdentity.Name() {
		t.Errorf("the approval whose sign-in ended before its commit answers HTTP %d %s %q, want 401 %s, the refusal of an ended sign-in", ended.Code, code, told, apicode.NoIdentity.Name())
	}
	if got := reviews(); got != before {
		t.Errorf("the refused approval left %d records of a review, want %d", got, before)
	}

	again := testserver.NewCookieCommandWitness(t, w.Db, false)
	if left := again.ReadPlan(t, path); left.State != "waiting" || left.Version != plan.Version {
		t.Fatalf("after a new sign-in the plan is %s at %s, want it waiting at %s", left.State, left.Version, plan.Version)
	}
	approved := again.ApproveUnderKey(t, path, plan, "approve-after-a-new-sign-in")
	apitest.RequireCommandStatus(t, "approve again after a new sign-in", approved, http.StatusOK)
	if got := apitest.DecodeBody[goingplan.Plan](t, approved); got.State != "approved" {
		t.Errorf("the approval after a new sign-in left the plan %s, want approved", got.State)
	}
}
