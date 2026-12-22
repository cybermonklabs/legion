//go:build testhooks

package docs

import (
	"context"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
)

// Under a manifest where ask and poll both wait on a person, ask first, the copies of an ask are
// found by its block's opener whichever of the two types the block is: copyOpenerArgs takes the
// openers of each waiting type (pmdoc.WaitingOpeners), not only the first's or the last's.
//
//nolint:paralleltest // installs pmdoc's process-wide block schema.
func TestTheCopiesOfABlockOfEachWaitingTypeAreFound(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.BothWaitingSchema("poll"))
	if types := pmdoc.WaitingTypes(); !slices.Equal(types, []string{"ask", "poll"}) {
		t.Fatalf("the waiting types are %q, want ask then poll", types)
	}
	service, _ := newTestService(t)
	for _, typ := range []string{"ask", "poll"} {
		t.Run(typ, func(t *testing.T) {
			id := typ + "-block"
			block := ":::" + typ + "{#" + id + " urgency=\"med\" multiple=\"false\"}\nWhich region?\n:::\n"
			source := createIssueDocument(t, service.store, 1, "Context\n\n"+block)
			copied := createIssueDocument(t, service.store, 1, "Copy\n\n"+block)
			ctx := context.Background()
			tx, err := service.store.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin: %v", err)
			}
			defer tx.Rollback(ctx)
			issue := "DOC-1"
			found, err := copiesOf(ctx, tx, documentAsks{artifactID: source, owner: artifactOwner{IssueKey: &issue}, asks: []model.Ask{{BlockID: &id}}})
			if err != nil {
				t.Fatalf("copiesOf: %v", err)
			}
			if !slices.Equal(found, []string{copied}) {
				t.Fatalf("copies of the %s block %s = %v, want only %s", typ, id, found, copied)
			}
		})
	}
}
