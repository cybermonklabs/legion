package docs

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// If compaction folds a window class's stored prefix before measurement, the class must remain
// as the room's observer recorded it. There is no prefix left to reconstruct, so the measure
// takes its observed-class fallback and logs/counts `prefix folded`.
//
// Each row compares that case with a reference run using the same fixture but dropping its
// shadow between window capture and measurement (beforeFlushMeasure). Both paths must store
// the observed class and assign the same credit.
//
// The optional ShadowMeasureCausesForTest hook is reached by reflection. It returns JSON
// {"<cause>": N}, counting fallback classes by cause, with unused causes absent or zero.
func TestAWindowClassWhosePrefixWasFoldedStandsAsObserved(t *testing.T) {
	t.Parallel()
	// The departure path through a seam both trees have: the class the room's observer recorded.
	reference, _ := bobsWindowClass(t, "the shadow released under the flush", nil, dropTheShadow)
	// The row under test: the write's stored prefix is folded between its batch and its publish.
	folded, service := bobsWindowClass(t, "the stored prefix folded in the window", foldTheStoredPrefix, nil)

	if folded.changed != reference.changed {
		failAsExpectedAtBase(t, "a window class whose prefix was folded stands as observed", "the stored class",
			"the update is stored as a content change = %t; its room's observer recorded %t, which is what a measure with no document to measure on stores",
			folded.changed, reference.changed)
	}
	if !slices.Equal(folded.authors, reference.authors) {
		t.Errorf("the document's pending authors after the folded prefix are %v; the class its room's observer recorded credits %v",
			folded.authors, reference.authors)
	}
	counts, atHead := shadowMeasureCauses(t, service)
	if !atHead {
		t.Log("this tree's service counts no shadow measure cause, which is the base: the cause row is the head's")
		return
	}
	if counts["prefix folded"] < 1 {
		t.Errorf("the service counted the shadow's measure causes %v, want one `prefix folded`: the publish's rebuild found its prefix folded", counts)
	}
}

// foldTheStoredPrefix folds every stored row of the document into its newest one
// (PgVersioned.Compact with keep 1), which takes away the prefix a measure rebuilds the write's
// fork from. It runs between the write's commit and its publish, where the write holds the
// document's advisory lock no more (afterLiveCommit).
func foldTheStoredPrefix(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	versioned, isPg := service.persistence.(*PgVersioned)
	if !isPg {
		t.Fatalf("the service's persistence is %T, want the Postgres one a compaction runs on", service.persistence)
	}
	deleted, err := versioned.Compact(boundedContext(t, 30*time.Second), artifactID, 1)
	if err != nil {
		t.Fatalf("fold the document's stored rows in the write's window: %v", err)
	}
	if deleted == 0 {
		t.Fatal("the compaction in the write's window folded no row away, so the prefix still stands and this row measures nothing")
	}
}

// dropTheShadow drops the room's shadow and lets go of its document, between the flush's copy of
// the room's window and its measure (beforeFlushMeasure), as
// TestAFlushStoresTheRoomsOwnClassWhenTheShadowIsReleasedUnderIt does: the measure then has no
// document left and stores the class its room's observer recorded.
func dropTheShadow(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	state := service.room(artifactID)
	state.mu.Lock()
	dropped := state.shadow
	state.shadow = nil
	service.unlockState(artifactID, state)
	if dropped == nil {
		t.Fatal("no shadow was resident when the flush measured its class, so this run measures nothing")
	}
	dropped.release()
}

// windowClass is how one window update was stored: its class, and the document's pending authors
// once it landed, which is the credit the class took.
type windowClass struct {
	changed bool
	authors []model.Actor
}

// bobsWindowClass runs the fixture both of this test's runs share and answers how Bob's update
// was stored. The agent replaces the document with its first paragraph alone, and Bob types into
// the second paragraph - the one the replacement removes - between the write's commit and its
// publish, so the room's observer records a content change and the stored update changes nothing.
// inWindow, where there is one, runs in that same window before Bob types; beforeMeasure, where
// there is one, runs once the flush has copied the room's window and before it measures its
// classes.
func bobsWindowClass(
	t *testing.T,
	name string,
	inWindow func(t *testing.T, service *Service, artifactID string),
	beforeMeasure func(t *testing.T, service *Service, artifactID string),
) (windowClass, *Service) {
	t.Helper()
	service, artifactID := storedOrderService(t)
	if residentShadow(service, artifactID) != nil {
		t.Fatalf("%s: a shadow is resident before the write under test", name)
	}
	service.addConnection(artifactID, 1, storedOrderBob)
	defer service.removeConnection(artifactID, 1)
	if beforeMeasure != nil {
		service.beforeFlushMeasure = onFirst(artifactID, func() { beforeMeasure(t, service, artifactID) })
		defer func() { service.beforeFlushMeasure = nil }()
	}
	service.afterLiveCommit = onFirst(artifactID, func() {
		if inWindow != nil {
			inWindow(t, service, artifactID)
		}
		editAsPeer(t, service, artifactID, replaceRun("Second.", "Second, bob."))
	})
	defer func() { service.afterLiveCommit = nil }()

	if _, err := joinedReplaceText(service, artifactID, "First.\n", storedOrderAgent); err != nil {
		t.Fatalf("%s: the agent's replacement: %v", name, err)
	}
	waitForLandedAppends(t, service, artifactID)
	changes := storedContentChanges(t, service.store, artifactID)
	if len(changes) == 0 {
		t.Fatalf("%s: the document holds no stored update", name)
	}
	return windowClass{changed: changes[len(changes)-1], authors: pendingAuthorRows(t, service.store, artifactID)}, service
}

// shadowMeasureCauses reads fallback-class counts by cause, returning false if the hook is absent.
func shadowMeasureCauses(t *testing.T, service *Service) (map[string]int, bool) {
	t.Helper()
	method, held := serviceMethodForTest(service, "ShadowMeasureCausesForTest")
	if !held {
		return nil, false
	}
	if want := reflect.TypeOf(func() []byte { return nil }); method.Type() != want {
		t.Fatalf("ShadowMeasureCausesForTest is %v; the contract is %v", method.Type(), want)
	}
	encoded, _ := method.Call(nil)[0].Interface().([]byte)
	counts := map[string]int{}
	if err := json.Unmarshal(encoded, &counts); err != nil {
		t.Fatalf("decode the shadow's measure causes %s: %v", encoded, err)
	}
	return counts, true
}
