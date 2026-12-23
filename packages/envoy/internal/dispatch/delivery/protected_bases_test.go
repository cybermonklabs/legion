package delivery

import (
	"net/http"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/events"
)

func TestProtectedBasesSeedEveryConfiguredRepositoryThroughItsInstallation(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 622)
	seedProjectRepository(t, ctx, pool, "PDEF", "Default without issues", "acme/unrostered")
	seedProjectRepository(t, ctx, pool, "PNOA", "No installation", "acme/unreadable")
	if _, err := pool.Exec(ctx, `update issues set repo='acme/issue-override' where key=$1`, issue); err != nil {
		t.Fatal(err)
	}
	fake := newFakeGitHub(t)
	fake.answerInstallation("acme/unreadable", http.StatusNotFound)
	for _, repo := range []struct {
		name, branch string
		installation int64
	}{{"widgets", "main", 1}, {"unrostered", "trunk", 2}, {"issue-override", "integration", 3}, {"unreadable", "main", 0}} {
		full := "acme/" + repo.name
		if repo.installation != 0 {
			fake.handle("GET /repos/"+full+"/installation", func(w http.ResponseWriter, _ *http.Request) {
				mustEncode(t, w, map[string]any{"id": repo.installation, "app_slug": "delivery-test", "permissions": fake.permissions})
			})
		}
		fake.handle("GET /repos/"+full, func(w http.ResponseWriter, r *http.Request) {
			if id := installationIDFromToken(r); repo.installation == 0 || id != repo.installation {
				t.Errorf("repository %s requested with unauthorized token %q", full, r.Header.Get("Authorization"))
				w.WriteHeader(http.StatusForbidden)
				return
			}
			mustEncode(t, w, map[string]any{"full_name": full, "default_branch": repo.branch})
		})
	}
	NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor()).runOnce(ctx)
	rows, err := pool.Query(ctx, `select repo || ':' || base_ref from repository_protected_bases
		where repo in ('acme/widgets','acme/unrostered','acme/issue-override','acme/unreadable')
		and source='github_default' order by repo`)
	if err != nil {
		t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	want := []string{"acme/issue-override:integration", "acme/unrostered:trunk", "acme/widgets:main"}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("seeded defaults = %v (%v); want %v", got, err, want)
	}
}
