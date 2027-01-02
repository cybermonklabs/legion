//go:build testhooks

package delivery_test

import (
	"maps"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestPullRequestSightsGoByRowsThatTheRequestDoesNotRead hides every stored head and every link from the role of requests. In each
// state of row security, a member of VAULT, a full member who isn't on its list and a limited member get the sights that the stored
// rows give, from the request pool and in a transaction of it.
func TestPullRequestSightsGoByRowsThatTheRequestDoesNotRead(t *testing.T) {
	t.Parallel()
	const limited = "limited@d.example"
	for _, state := range []struct {
		name, role string
		limits     bool
		open       func(testing.TB, *store.Store) *store.Store
	}{
		{"row security is off and nobody is limited", store.OpenRole, false, storetest.RequestAsReleased},
		{"row security is off and a member is limited", store.RequestRole, true, storetest.RequestAsReleased},
		{"row security is on", store.RequestRole, true, storetest.Request},
	} {
		t.Run(state.name, func(t *testing.T) {
			t.Parallel()
			database := newVaultAndHub(t)
			numbers, outside, inside := seedEachTie(t, database)
			if state.limits {
				apitest.SeedExec(t, database, "a limited member", `insert into people (email, member_kind) values ($1, 'restricted')`, limited)
			}
			requests := state.open(t, database).Pool
			storetest.HideFromRequests(t, database, "pull_request_heads", "true")
			storetest.HideFromRequests(t, database, "issue_external_links", "true")
			for _, reader := range []struct {
				name    string
				viewer  model.Viewer
				want    map[int]core.PullRequestSight
				limited bool
			}{
				{"a member of VAULT", insideVault, inside, false},
				{"a full member who isn't on its list", outsideVault, outside, false},
				{"a limited member", model.Viewer{Person: limited, Restricted: true, AnyPrivate: true, Sees: outsideVault.Sees}, outside, true},
			} {
				if reader.limited && !state.limits {
					continue
				}
				ctx := store.WithViewer(t.Context(), store.Viewer{Person: reader.viewer.Person, Sees: reader.viewer.Sees, Open: reader.viewer.Open})
				var role string
				var reads bool
				if err := requests.QueryRow(ctx, `select current_user, exists (select 1 from pull_request_heads) or exists (select 1 from issue_external_links)`).Scan(&role, &reads); err != nil {
					t.Fatal(err)
				}
				if role != state.role || reads != (state.role == store.OpenRole) {
					t.Fatalf("the request of %s runs as %s and reads a head or a link: %v, want %s and %v", reader.name, role, reads, state.role, state.role == store.OpenRole)
				}
				require := func(where string, q store.Queryer) {
					t.Helper()
					got, err := core.RepositoryPullRequestSights(ctx, q, reader.viewer, "Acme/Web", numbers)
					if err != nil {
						t.Fatalf("%s, %s: %v", reader.name, where, err)
					}
					if !maps.Equal(got, reader.want) {
						t.Errorf("to %s the pull requests are, %s, %+v, want %+v", reader.name, where, got, reader.want)
					}
				}
				require("from the pool", requests)
				if err := requests.InSnapshot(ctx, func(tx pgx.Tx) error {
					require("in a transaction", tx)
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}
