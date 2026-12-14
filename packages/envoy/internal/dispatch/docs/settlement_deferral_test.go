package docs

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// A settlement's version and a named version index their blocks in their own request only up to
// the service's bound, as an upload does: above it, each records the version's block listing and
// leaves the block index owed to the reconciliation, and at the bound each indexes the version
// itself. The bound here is a few blocks, so a short list crosses it.
func TestASettlementAndANamedVersionAboveTheBoundLeaveTheirBlocksToTheReconciliation(t *testing.T) {
	t.Parallel()
	const bound = 4
	for _, write := range []string{"settlement", "named version"} {
		for _, items := range []int{bound - 1, bound} {
			// A list of items paragraphs is items+1 blocks, so bound-1 items stand at the bound.
			blocks := items + 1
			t.Run(write+" of "+strconv.Itoa(blocks)+" blocks", func(t *testing.T) {
				t.Parallel()
				service, id := newTestService(t)
				service.blockIndexBound = bound
				seedServiceText(t, service, id, "First.\n")
				editLiveTree(t, service, id, func(tree *pmdoc.Node) *pmdoc.Node {
					list, err := pmdoc.Parse(strings.Repeat("- item\n", items))
					if err != nil {
						t.Fatal(err)
					}
					tree.Children = list.Children
					return tree
				})
				switch write {
				case "settlement":
					settleBrowserWrite(t, service, id)
				case "named version":
					joined(t, service, func(ctx context.Context, tx pgx.Tx) error {
						_, err := service.NamedVersion(ctx, id, "Named by the agent", model.Actor{Kind: "session", ID: "session-0123456789abcdef"})
						return err
					})
				}
				var version int
				var owed, listed bool
				if err := service.store.Pool.QueryRow(context.Background(), `
					select v.number,
					       coalesce((select b.version is null from document_block_versions b where b.artifact_id = v.artifact_id), false),
					       exists (select 1 from document_version_listings l where l.artifact_id = v.artifact_id and l.version = v.number and not l.carried)
					from artifact_versions v where v.artifact_id = $1 order by v.number desc limit 1
				`, id).Scan(&version, &owed, &listed); err != nil {
					t.Fatal(err)
				}
				if version < 2 {
					t.Fatalf("the %s wrote no version after the seed: newest is %d", write, version)
				}
				if above := blocks > bound; owed != above || listed != above {
					t.Fatalf("the %s's version %d of %d blocks (bound %d): block index owed %t, own listing %t; want both %t",
						write, version, blocks, bound, owed, listed, above)
				}
			})
		}
	}
}
