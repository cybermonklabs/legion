//go:build testhooks

package delivery

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TestTheRowsOfARepositoryAreClosedWhereNoProjectOfTheReaderOpensIt reads each repository as four readers.
func TestTheRowsOfARepositoryAreClosedWhereNoProjectOfTheReaderOpensIt(t *testing.T) {
	t.Parallel()
	const sealedRepo = "acme/sealed"
	rig := newItemProtectionRig(t)
	claimMarkExec(t, rig.pool, `update projects set default_repo = $1 where key = 'HIDE'`, sealedRepo)

	readers := []struct {
		name string
		RowReader
	}{
		{"a reader without HIDE", RowReader{Projects: []string{deliveryProject, "GDGT"}, Open: true}},
		{"a reader of HIDE", RowReader{Projects: []string{deliveryProject, "GDGT", "HIDE"}, Open: true}},
		{"a limited member of GDGT", RowReader{Projects: []string{"GDGT"}}},
		{"a reader of every project", RowReader{Projects: []string{deliveryProject, "GDGT", "HIDE", "SEALED"}, EveryProject: true, Open: true}},
	}
	for _, tc := range []struct {
		name, repo string
		closed     [4]bool
	}{
		{"a repository that GDGT opens", gadgetsRepo, [4]bool{false, false, false, false}},
		{"a repository that only HIDE names", sealedRepo, [4]bool{true, false, true, false}},
		{"its name with .git, in capitals", "Acme/Sealed.git", [4]bool{true, false, true, false}},
		{"a repository that no project names", "acme/nobodys", [4]bool{false, false, true, false}},
	} {
		for index, reader := range readers {
			viewer := store.Viewer{Person: "reader@example.com", Sees: reader.Projects, Open: reader.Open}
			ctx := store.WithOwnerRules(store.WithViewer(rig.ctx, viewer), t.Name(), []store.OwnerRule{store.OwnerListsDeploys})
			var closed bool
			if err := rig.requests.InSnapshot(ctx, func(tx pgx.Tx) error {
				return store.AsOwnerIn(ctx, tx, store.OwnerListsDeploys, func(q store.Queryer) (err error) {
					closed, err = RepositoryClosed(ctx, q, tc.repo, reader.RowReader)
					return err
				})
			}); err != nil {
				t.Fatalf("%s: %s: %v", tc.name, reader.name, err)
			}
			if closed != tc.closed[index] {
				t.Errorf("%s: closed to %s: %t, want %t", tc.name, reader.name, closed, tc.closed[index])
			}
		}
	}
}
