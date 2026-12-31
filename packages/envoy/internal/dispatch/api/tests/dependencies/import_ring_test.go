//go:build testhooks

package dependencies_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

//nolint:paralleltest // The rig turns on the process-wide writer of qualified plan needs.
func TestAnImportThatBindsAChildClosesNoRing(t *testing.T) {
	rig := newDependencyRig(t)
	ring := planting("issue", "source", "child").then(func(roles dependencyRoles) {
		roles.selects("source", apitest.GraphTask("work", issueNeed(roles, "issue")))
		roles.waits("child", "source")
	})

	t.Run("an issue that is no child is refused", func(t *testing.T) {
		roles := ring(t, rig, "RINGS")
		answer := rig.Serve(roles.importRequest("issue", delegated(roles)))
		apitest.WantStatus(t, "the import", answer, http.StatusBadRequest)
		apitest.WantCode(t, answer, "PLAN_INPUT")
		if want := "can bind " + roles.key("child") + " only if it is already a child of " + roles.key("issue"); !strings.Contains(answer.Body.String(), want) {
			t.Errorf("the refusal says %s, want %q", answer.Body, want)
		}
		plan, err := workflowstore.NewestPlan(t.Context(), rig.Database.Pool, roles.key("issue"))
		if err != nil || plan != nil {
			t.Errorf("the refused import stored the plan %+v (%v)", plan, err)
		}
	})
	t.Run("a child is bound", func(t *testing.T) {
		roles := planting("issue").then(func(roles dependencyRoles) { roles.plant("child", "issue") })(t, rig, "BINDS")
		roles.send("import a plan that binds a child", roles.importRequest("issue", delegated(roles)))
	})
}

//nolint:paralleltest // The rig turns on the process-wide writer of qualified plan needs.
func TestAnImportThatDropsATaskAnotherPlanNeedsIsAConflict(t *testing.T) {
	rig := newDependencyRig(t)
	roles := planting("issue", "waiter")(t, rig, "DROPS")
	roles.selects("issue", apitest.GraphTask("kept"), apitest.GraphTask("dropped"))
	roles.selects("waiter", apitest.GraphTask("work", taskNeed(roles, "issue", "dropped")))
	answer := rig.Serve(roles.importRequest("issue", apitest.GraphTask("kept")))
	apitest.WantStatus(t, "the import", answer, http.StatusConflict)
	apitest.WantCode(t, answer, "RUN_REPORT_CONFLICT")
}

//nolint:paralleltest // The rig turns on the process-wide writer of qualified plan needs.
func TestAnImportSentAgainReadsItsReceiptFirst(t *testing.T) {
	rig := newDependencyRig(t)
	kind := kindNamed(t, "an import of a plan that needs an issue")
	roles := kind.seed(t, rig, "AGAIN")
	request := repeated(t, kind.request(roles))
	saved := apitest.DecodeBody[workflowstore.TaskWorkflowImportReceipt](t, roles.send("import the plan", request()))
	holder := holdTree(t, rig.Database, roles.key("issue root"))
	answer := start(t, rig.Handler, request(), nil).answers(t)
	holder.release(t)
	apitest.WantStatus(t, "the import sent again", answer, http.StatusOK)
	if again := apitest.DecodeBody[workflowstore.TaskWorkflowImportReceipt](t, answer); again != saved {
		t.Errorf("the import sent again answered %+v, want %+v", again, saved)
	}
}
