//go:build testhooks

package going_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestTheBarTakesOnlyAnUploadThatMadeANewDocument(t *testing.T) {
	t.Parallel()
	issue := "FERRY-1"
	ctx := context.WithValue(t.Context(), core.GoingMutationKeyForTest{}, core.NewGoingRouteMutationForTest(core.GoingRouteMutationFieldsForTest{Post: "dispatch_artifact", Item: issue}))
	target := core.ArtifactTargetForTest{IssueKey: &issue}
	if made, err := core.GoingMadeDocumentForTest(ctx, nil, true, "doc", target, model.Artifact{}, nil); err != nil || made == nil {
		t.Fatalf("the upload of a new document was refused: %v", err)
	}
	if _, err := core.GoingMadeDocumentForTest(ctx, nil, false, "doc", target, model.Artifact{}, nil); !errors.Is(err, core.ErrGoingMutationForTest) {
		t.Fatalf("an upload that wrote a new version of another document of that name was taken: %v", err)
	}
}

func TestUndoTellsAProjectsEffectByItsOwnerAlone(t *testing.T) {
	t.Parallel()
	if core.GoingOnProjectForTest(&goingplan.Effect{Kind: "document", Item: "FERRY-1", After: map[string]json.RawMessage{"project": core.GoingValueForTest("FERRY")}}) {
		t.Fatal("an issue's effect that holds a value named project was taken for a project's")
	}
	if !core.GoingOnProjectForTest(&goingplan.Effect{Kind: "document", Item: "FERRY", Owner: goingplan.OwnerProject}) {
		t.Fatal("a project's effect was taken for an issue's")
	}
}

func TestUndoDeletesOnlyTheDocumentItsEffectNames(t *testing.T) {
	t.Parallel()
	issue, gone := "FERRY-1", time.Now()
	effect := &goingplan.Effect{Kind: "document", Item: issue, Artifact: "made", Fields: []string{"document"},
		After: map[string]json.RawMessage{"name": core.GoingValueForTest("csv-fix-plan.md")}}
	for id, want := range map[string]error{"made": nil, "another": core.ErrGoingMutationForTest} {
		artifact := model.Artifact{ID: id, IssueKey: &issue, Kind: "doc", Name: "csv-fix-plan.md", DeletedAt: &gone}
		reason, err := api.ServerGoingDocumentRemovalForTest((&api.ServerForTest{Server: &core.Server{}}), t.Context(), nil, core.NewGoingRouteMutationForTest(core.GoingRouteMutationFieldsForTest{MadeDocument: effect}), artifact, true, "alice")
		if !errors.Is(err, want) || want == nil && reason != core.GoingDocumentGoneForTest {
			t.Errorf("document %s: reason %q, error %v; want error %v", id, reason, err, want)
		}
	}
}
