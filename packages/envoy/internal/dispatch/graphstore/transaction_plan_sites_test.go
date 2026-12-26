package graphstore

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphstoretest"
)

var reasoningStateAndRunSites = []string{
	"api/reasoning_write.go#writeReasoningNodes", "api/reasoning_write.go#writeReasoningPointer",
	"api/reasoning_write.go#writeNodeState", "api/going.go#recordGoingRequest",
	"api/issue_patch.go#writeIssueAttempt", "api/asks.go#writeAskEdit",
	"api/comment_actions.go#editCommentAs", "api/comment_delete.go#deleteCommentAs",
	"api/message_corrections.go#editMessageAs", "api/message_corrections.go#deleteMessageAs",
	"api/artifact_removal.go#removeArtifactAttempt", "graphcensus/backfill.go#writeEndedPreventions",
	"graphcensus/orphans.go#StateStaleLensesGone", "graphstore/lens_catalogue.go#AddLensKind",
	"api/going.go#appendGoingEvent", "api/going.go#lockGoingRun", "api/going.go#goRunGone",
	"graphcensus/backfill.go#writeOwedRun", "graphcensus/backfill.go#writeRunFrames",
	"graphcensus/backfill.go#writeGoneRun", "graphstore/interaction.go#WriteRun",
	"graphstore/reasoning.go#Retarget",
}

func reasoningPlanCoverage(registered map[string]string) error {
	for _, site := range reasoningStateAndRunSites {
		if registered[site] == "" {
			return fmt.Errorf("%s has no registered lock-order driver", site)
		}
	}
	return nil
}

func TestEveryReasoningStateAndRunWriterHasATransactionPlan(t *testing.T) {
	t.Run("a writer missing from the registry fails by name", func(t *testing.T) {
		registered := graphstoretest.StoreWriteCallSites()
		const omitted = "api/reasoning_write.go#writeNodeState"
		delete(registered, omitted)
		if err := reasoningPlanCoverage(registered); err == nil || !strings.Contains(err.Error(), omitted) {
			t.Fatalf("omitted writer control = %v; want a refusal naming %s", err, omitted)
		}
	})
	if err := reasoningPlanCoverage(graphstoretest.StoreWriteCallSites()); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(graphstoretest.WriteFunctions(), "WriteState") {
		t.Fatal("WriteState is missing from graphstoretest.WriteFunctions")
	}
	t.Run("WriteState", requireStateTransactionPlan)
	t.Run("AddLensKind", requireCatalogueTransactionPlan)
}

func TestEveryPriorLockWriterHasATransactionPlan(t *testing.T) {
	t.Run("WriteFunctions", requirePriorLockPlanRefusals)
	for _, name := range []string{"Retarget", "QueueFrameTuple", "WriteRun"} {
		if !slices.Contains(graphstoretest.WriteFunctions(), name) {
			t.Errorf("WriteFunctions no longer names prior-lock writer %s", name)
		}
	}
	registered := graphstoretest.StoreWriteCallSites()
	t.Run("an empty prior-lock registry fails", func(t *testing.T) {
		if err := priorLockPlanCoverage(registered, nil); err == nil {
			t.Fatal("an empty registry supplied no prior-lock plans and passed")
		}
	})
	if err := priorLockPlanCoverage(registered, graphstoretest.PlanBeforeWrite()); err != nil {
		t.Fatal(err)
	}
}

func priorLockPlanCoverage(registered map[string]string, prior map[string][2]string) error {
	if len(prior) == 0 {
		return fmt.Errorf("the prior-lock registry supplies no plans")
	}
	for _, site := range slices.Sorted(maps.Keys(prior)) {
		if registered[site] == "" {
			return fmt.Errorf("prior-lock producer %s has no registered lock-order driver", site)
		}
		if plan, write := prior[site][0], prior[site][1]; plan == "" || write == "" || plan == write {
			return fmt.Errorf("prior-lock producer %s needs distinct plan and write calls, got %q then %q", site, plan, write)
		}
	}
	return nil
}

func TestTheRetargetAndRunLockOrderHoldsUnderTheTransactionPlan(t *testing.T) {
	t.Run("has-kind-and-retarget-rows", func(t *testing.T) {
		for _, unsorted := range []bool{false, true} {
			t.Run(fmt.Sprintf("unsorted-lens-locks=%t", unsorted), func(t *testing.T) { priorLensRows(t, unsorted) })
		}
	})
	t.Run("ownerless-run-frames", func(t *testing.T) {
		for _, reversed := range []bool{false, true} {
			t.Run(fmt.Sprintf("run-row-first=%t", reversed), func(t *testing.T) { priorRunRows(t, reversed) })
		}
	})
}
