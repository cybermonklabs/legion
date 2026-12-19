package graphstore

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphstoretest"
)

// Reasoning, state and run-only sites are partitioned between these drivers and
// graphstoretest.PlanBeforeWrite's sites, which take a prior node row lock. The conversion calls
// existing writers, so it adds no key. Behavioral rows live in ./integration to keep api/refs
// initialization out of this package's closed-registry binary. The code rule storewriters holds
// each driver to a test of its package, and each prior-lock site to registering its plan before
// it writes (graphstoretest.PlanBeforeWrite).
var reasoningStateAndRunPlanDrivers = map[string]string{
	"api/reasoning_write.go#writeReasoningNodes":    "api#TestEveryApiStoreWriterTakesTheStoreLockOrder",
	"api/reasoning_write.go#writeReasoningPointer":  "api#TestEveryApiStoreWriterTakesTheStoreLockOrder",
	"api/reasoning_write.go#writeNodeState":         "api#TestEveryApiStoreWriterTakesTheStoreLockOrder",
	"api/going.go#recordGoingRequest":               "api#TestEveryApiStoreWriterTakesTheStoreLockOrder",
	"api/issue_patch.go#writeIssueAttempt":          "api#TestEveryApiStoreWriterTakesTheStoreLockOrder",
	"api/asks.go#writeAskEdit":                      "api#TestEveryApiStoreWriterTakesTheStoreLockOrder",
	"api/comment_actions.go#editCommentAs":          "api#TestEveryApiStoreWriterTakesTheStoreLockOrder",
	"api/comment_delete.go#deleteCommentAs":         "api#TestEveryApiStoreWriterTakesTheStoreLockOrder",
	"api/message_corrections.go#editMessageAs":      "api#TestEveryApiStoreWriterTakesTheStoreLockOrder",
	"api/message_corrections.go#deleteMessageAs":    "api#TestEveryApiStoreWriterTakesTheStoreLockOrder",
	"api/artifact_removal.go#removeArtifactAttempt": "api#TestEveryObjectNodeWriterTakesTheStoreLockOrder",
	"graphcensus/backfill.go#writeEndedPreventions": "graphcensus#TestEveryBackfillBatchTakesTheStoreLockOrder",
	"graphcensus/orphans.go#StateStaleLensesGone":   "graphcensus#TestTheStaleLensSweepTakesTheStoreLockOrder",
	"graphstore/lens_catalogue.go#AddLensKind":      "graphstore#TestEveryStoreWriteTakesOneLockOrder",
}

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

func reasoningPlanCoverage(drivers map[string]string, prior map[string][2]string) error {
	registered := graphstoretest.StoreWriteCallSites()
	for _, site := range reasoningStateAndRunSites {
		_, current := drivers[site]
		_, previous := prior[site]
		if !current && !previous {
			return fmt.Errorf("%s has no declaration owner", site)
		}
		if current && previous {
			return fmt.Errorf("%s belongs to both declaration owners", site)
		}
		if _, listed := registered[site]; !listed {
			return fmt.Errorf("%s is missing from the store writer registry", site)
		}
	}
	return nil
}

// This inventory supplements, rather than substitutes for, the real writer executions in
// integration's identically named test.
func TestEveryReasoningStateAndRunWriterHasATransactionPlan(t *testing.T) {
	if err := reasoningPlanCoverage(reasoningStateAndRunPlanDrivers, graphstoretest.PlanBeforeWrite()); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(graphstoretest.WriteFunctions(), "WriteState") {
		t.Fatal("WriteState is missing from graphstoretest.WriteFunctions")
	}
	registered := graphstoretest.StoreWriteCallSites()
	for _, site := range slices.Sorted(maps.Keys(reasoningStateAndRunPlanDrivers)) {
		t.Run(site, func(t *testing.T) {
			driver := reasoningStateAndRunPlanDrivers[site]
			if registered[site] != driver {
				t.Errorf("%s's lock driver is %s; want its transaction-plan driver %s", site, registered[site], driver)
			}
			if site == "graphstore/lens_catalogue.go#AddLensKind" {
				requireCatalogueTransactionPlan(t)
			}
		})
	}
	t.Run("WriteState", requireStateTransactionPlan)
	t.Run("a key omitted from every list fails by name", func(t *testing.T) {
		drivers := maps.Clone(reasoningStateAndRunPlanDrivers)
		const omitted = "api/reasoning_write.go#writeNodeState"
		delete(drivers, omitted)
		if err := reasoningPlanCoverage(drivers, graphstoretest.PlanBeforeWrite()); err == nil || !strings.Contains(err.Error(), omitted) {
			t.Fatalf("omitted-key control = %v; want a refusal naming %s", err, omitted)
		}
	})
}

// The database assertions for the prior-lock sites execute in api's owning test binary, which
// loads the production read registry (api#TestEveryPriorLockWriterOpensBeforeItsRowLock); the code
// rule storewriters holds each to registering its plan before its write. These rows hold the
// register to them.
func TestEveryPriorLockWriterHasATransactionPlan(t *testing.T) {
	t.Run("WriteFunctions", requirePriorLockPlanRefusals)
	for _, name := range []string{"Retarget", "QueueFrameTuple", "WriteRun"} {
		if !slices.Contains(graphstoretest.WriteFunctions(), name) {
			t.Errorf("WriteFunctions no longer names prior-lock writer %s", name)
		}
	}
	registered := graphstoretest.StoreWriteCallSites()
	for site := range graphstoretest.PlanBeforeWrite() {
		if _, listed := registered[site]; !listed {
			t.Errorf("prior-lock producer %s is absent from the writer inventory", site)
		}
	}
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
