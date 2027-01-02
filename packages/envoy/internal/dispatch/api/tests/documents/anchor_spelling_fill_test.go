//go:build testhooks

package documents_test

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func TestAnAnchorAfterTheSpellingFillStaysOnItsText(t *testing.T) {
	t.Parallel()
	const seed = "Intro.\n\nAlpha beta.\n\nOutro.\n"

	t.Run("an open comment", func(t *testing.T) {
		rig := testserver.NewAnchorRig(t, testserver.TestServerOptions{}, seed)
		comment := rig.Comment(t, "On beta.", "beta", nil)
		held := *comment.Anchor.BlockID
		storeLegacyAnchorSpelling(t, rig, "comments", comment.ID)
		runAnchorSpellingFill(t, rig)
		requireCanonicalAnchorSpelling(t, rig, "after the fill", "comments", comment.ID)

		rig.EditFrom(t, "delete the anchored block", apitest.UploadBase(t, rig.Handler, rig.Spec), map[string]any{"op": "delete", "block": held})
		stood := apitest.Placement{Quote: "beta", Orphaned: true}
		rig.RequireComment(t, "after the anchored block was deleted", comment.ID, stood)
		rig.RequireCleared(t, "after the anchored block was deleted", "comments", comment.ID, held)

		rig.Edit(t, "write a callout under the deleted block's id",
			map[string]any{"op": "insert", "markdown": apitest.CalloutHolding(held, "beta"), "after": "end"})
		rig.RequireComment(t, "after a callout was written under the deleted block's id", comment.ID, stood)
	})

	t.Run("a closed ask", func(t *testing.T) {
		rig := testserver.NewAnchorRig(t, testserver.TestServerOptions{}, seed)
		ask := rig.Ask(t, "Is beta right?", "beta")
		held := *ask.Anchor.BlockID
		rig.Post(t, "resolve the ask", "/api/v1/asks/"+ask.ID+"/resolve",
			map[string]any{"kind": "resolved", "reason": "Decided elsewhere."})
		storeLegacyAnchorSpelling(t, rig, "asks", ask.ID)
		runAnchorSpellingFill(t, rig)
		requireCanonicalAnchorSpelling(t, rig, "after the fill", "asks", ask.ID)

		rig.EditFrom(t, "delete the resolved ask's block", apitest.UploadBase(t, rig.Handler, rig.Spec), map[string]any{"op": "delete", "block": held})
		rig.RequireAsk(t, "after the resolved ask's block was deleted", ask.ID, apitest.Placement{Quote: "beta", Orphaned: true})
		rig.RequireCleared(t, "after the resolved ask's block was deleted", "asks", ask.ID, held)

		rig.Edit(t, "write a callout under the deleted block's id",
			map[string]any{"op": "insert", "markdown": apitest.CalloutHolding(held, "beta"), "after": "end"})
		rig.RequireAsk(t, "after a callout was written under the resolved ask's block id", ask.ID,
			apitest.Placement{Quote: "beta", Orphaned: true})
	})
}

func storeLegacyAnchorSpelling(t *testing.T, rig *testserver.AnchorRig, table, id string) {
	t.Helper()
	if _, err := rig.Database.Pool.Exec(context.Background(), `
		update `+table+` set anchor = jsonb_set(anchor, '{artifact_id}', to_jsonb($2::text)) where id = $1
	`, id, "{"+rig.Spec+"}"); err != nil {
		t.Fatalf("store the %s row's document in a legacy spelling: %v", table, err)
	}
}

func runAnchorSpellingFill(t *testing.T, rig *testserver.AnchorRig) {
	t.Helper()
	if _, err := rig.Documents.FillAnchorArtifactSpellings(context.Background()); err != nil {
		t.Fatalf("run the anchor artifact spelling fill: %v", err)
	}
}

func requireCanonicalAnchorSpelling(t *testing.T, rig *testserver.AnchorRig, when, table, id string) {
	t.Helper()
	var held string
	if err := rig.Database.Pool.QueryRow(context.Background(),
		`select anchor->>'artifact_id' from `+table+` where id = $1`, id).Scan(&held); err != nil {
		t.Fatalf("read the artifact_id of the %s row %s: %v", table, id, err)
	}
	if held != rig.Spec {
		t.Fatalf("%s: the %s row names the document %q, want the canonical %q", when, table, held, rig.Spec)
	}
}
