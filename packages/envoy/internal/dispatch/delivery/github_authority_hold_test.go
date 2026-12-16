package delivery

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// authorityApplication names the pool of the GitHub authority event's transaction a test holds a
// lock against.
const authorityApplication = "github-authority"

// authorityHolding is a row another writer holds against an authority event's transaction, taken
// with SQL alone, the change that event ends, and what stands once it applied: the repository's
// generation row, as a snippet publication or a claim holds it, for a repository event; and the
// GitHub user's connection row, as a link, a refresh or an unlink holds it, for a revoked
// authorization.
type authorityHolding struct {
	name    string
	hold    storetest.InvocationHold
	change  store.GitHubAuthorityChange
	applied string
}

var authorityHoldings = []authorityHolding{
	{"the repository's generation row", storetest.InvocationRows(`select 1 from github_repository_generations where repository = 'acme/widgets' for update`),
		store.GitHubAuthorityChange{Repositories: []string{"acme/widgets"}},
		`select generation = 1 from github_repository_generations where repository = 'acme/widgets'`},
	{"the user's connection row", storetest.InvocationRows(`select 1 from github_connections where subject = 'alice' for update`),
		store.GitHubAuthorityChange{GitHubUserID: 10},
		`select state = 'reconnect_required' and connection_generation = 3 from github_connections where subject = 'alice'`},
}

// The sealed values stored as alice's token pair; no write here opens them.
const (
	authorityStoredAccess  = "gh1:access_not_a_secret"
	authorityStoredRefresh = "gh1:refresh_not_a_secret"
)

// authorityCase is a database of its own holding acme/widgets's generation row and alice's GitHub
// connection, of user 10 at connection generation 2, and an intake whose every connection shows
// authorityApplication.
func authorityCase(t *testing.T) (*store.Store, *Intake) {
	t.Helper()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(t.Context(), `insert into github_repository_generations (repository) values ('acme/widgets')`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(t.Context(), `insert into github_connections (issuer, subject, state, github_user_id, github_login, access_token, refresh_token, connection_generation, token_generation)
		values ('https://issuer.example', 'alice', 'connected', 10, 'alice', $1, $2, 2, 3)`, authorityStoredAccess, authorityStoredRefresh); err != nil {
		t.Fatal(err)
	}
	named := storetest.InvocationStore(t, database, authorityApplication)
	return database, &Intake{pool: named.Pool, events: events.NewBroker()}
}

// endAuthority applies holding's change as the delivery authority-1 through in.
func endAuthority(ctx context.Context, in *Intake, holding authorityHolding) error {
	_, _, err := in.endGitHubAuthority(withDeliveryID(ctx, "authority-1"), holding.change)
	return err
}

// requireAuthorityApplied fails t unless what holding's change ends stands.
func requireAuthorityApplied(t *testing.T, database *store.Store, holding authorityHolding) {
	t.Helper()
	var applied bool
	if err := database.Pool.QueryRow(t.Context(), holding.applied).Scan(&applied); err != nil || !applied {
		t.Fatalf("%s: %t, %v; want the change applied", holding.applied, applied, err)
	}
}

// A GitHub authority event's transaction, beside each row another writer holds against it for 6 s,
// waits for it outside the transaction (Verification v30, a moved lock wait's head test): from
// before the wait until the event's application commits, every transaction of it ends within 5 s,
// its bounded tries included; no transaction that waited is the one that wrote; that one began
// after the holder let go; and what the event ends stands.
func TestTheGitHubAuthorityEventWaitsForItsRowsOutsideItsTransaction(t *testing.T) {
	// Not parallel: the witness's samplers judge gaps of 100 ms between their reads, which the
	// package's tests beside it could stretch.
	for _, holding := range authorityHoldings {
		t.Run(holding.name, func(t *testing.T) {
			database, in := authorityCase(t)
			storetest.RecordInvocationWrites(t, database, "github_repository_generations", "github_connections")
			err, invocation := storetest.WitnessInvocation(t, database, authorityApplication, holding.hold, func(ctx context.Context) error {
				return endAuthority(ctx, in, holding)
			})
			if err != nil {
				t.Fatalf("endGitHubAuthority: %v", err)
			}
			invocation.RequireMovedWait(t)
			requireAuthorityApplied(t, database, holding)
		})
	}
}

// A GitHub authority event's transaction whose context ends while it waits behind each row answers
// the cancellation, leaves no transaction open and no lock held, and applies once the holder let
// go.
func TestTheGitHubAuthorityEventCancelledInItsWaitLeavesNothing(t *testing.T) {
	// Not parallel: the witness's samplers judge gaps of 100 ms between their reads, which the
	// package's tests beside it could stretch.
	for _, holding := range authorityHoldings {
		t.Run(holding.name, func(t *testing.T) {
			database, in := authorityCase(t)
			storetest.CancelledInvocation(t, database, authorityApplication, holding.hold, func(ctx context.Context) error {
				return endAuthority(ctx, in, holding)
			})
			if err := endAuthority(t.Context(), &Intake{pool: database.Pool, events: events.NewBroker()}, holding); err != nil {
				t.Fatalf("endGitHubAuthority once the holder let go: %v", err)
			}
			requireAuthorityApplied(t, database, holding)
		})
	}
}
