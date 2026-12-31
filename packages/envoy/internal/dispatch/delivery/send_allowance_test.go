package delivery

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
)

func hourSends(t *testing.T, ctx context.Context, pool *store.Pool, name string) []time.Time {
	t.Helper()
	var sends []time.Time
	if err := pool.QueryRow(ctx, `
		select array(select send from unnest(sends) send order by send) from github_send_allowances where name = $1
	`, name).Scan(&sends); err != nil {
		t.Fatalf("read the sends of %s: %v", name, err)
	}
	return sends
}

// permitsAcrossPools asks asked permits of the share allowance makes, at once, half of them on each
// of pools, and answers how many it admitted. It fails the test on any answer that is neither an
// admission nor a spent hour, and on a refusal whose FreeAt is not an hour after the share's first
// send.
func permitsAcrossPools(t *testing.T, ctx context.Context, pools []*store.Pool, allowance func(*store.Pool) *SendAllowance, asked int) int {
	t.Helper()
	answers := make([]error, asked)
	var wg sync.WaitGroup
	for index := range asked {
		wg.Go(func() {
			answers[index] = allowance(pools[index%len(pools)]).Permit(ctx)
		})
	}
	wg.Wait()
	share := allowance(pools[0])
	sends := hourSends(t, ctx, pools[0], share.Name)
	admitted := 0
	for _, err := range answers {
		var spent *AllowanceSpentError
		switch {
		case err == nil:
			admitted++
		case errors.As(err, &spent) && errors.Is(err, ErrSendAllowanceSpent) && spent.Name == share.Name:
			if !spent.FreeAt.Equal(sends[0].Add(time.Hour)) {
				t.Errorf("a refused permit of %s is free at %s, want %s, an hour after its first send", share.Name, spent.FreeAt, sends[0].Add(time.Hour))
			}
		default:
			t.Errorf("a permit of %s = %v, want an admission or a spent hour", share.Name, err)
		}
	}
	return admitted
}

// Each results share admits its own hour across two pools, and counts none of another's sends:
// installation 7's fact share, then its comparison share, then the lookup share of the sends that
// name no installation; and with installation 7's fact share spent, installation 8's still admits.
// Each share starts with all but its last few sends of the hour taken a minute ago, in one insert,
// so that the two pools race for the last ones without thousands of permits.
func TestEachResultsShareAdmitsItsOwnHourAcrossPools(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	other := storetest.Reopened(t, database, func(*pgxpool.Config) {})
	ctx := t.Context()
	pools := []*store.Pool{database.Pool, other.Pool}
	const past, fresh, installation = 10, 20, 7
	shares := []struct {
		share   string
		perHour int
	}{{ResultsFactShare, ResultsFactSendsPerHour}, {ResultsComparisonShare, ResultsComparisonSendsPerHour}, {ResultsLookupShare, ResultsLookupSendsPerHour}}
	for _, share := range shares {
		allowance := func(pool *store.Pool) *SendAllowance { return ResultsAllowance(pool, share.share, installation) }
		if _, err := database.Pool.Exec(ctx, `
			insert into github_send_allowances (name, sends)
			select $1, array(select clock_timestamp() - interval '1 minute' from generate_series(1, $2::int))`,
			allowance(database.Pool).Name, share.perHour-fresh); err != nil {
			t.Fatalf("take all but %d sends of %s: %v", fresh, allowance(database.Pool).Name, err)
		}
		if admitted := permitsAcrossPools(t, ctx, pools, allowance, fresh+past); admitted != fresh {
			t.Fatalf("with the shares before it spent, the two pools admitted %d of %d permits of %s, want its last %d: the shares count none of each other's sends",
				admitted, fresh+past, allowance(database.Pool).Name, fresh)
		}
	}
	for _, share := range shares {
		name := ResultsAllowance(database.Pool, share.share, installation).Name
		if counted := len(hourSends(t, ctx, database.Pool, name)); counted != share.perHour {
			t.Errorf("the hour of %s counts %d sends, want %d", name, counted, share.perHour)
		}
	}
	var spent *AllowanceSpentError
	if err := ResultsAllowance(other.Pool, ResultsFactShare, installation).Permit(ctx); !errors.As(err, &spent) || spent.Name != "results-facts:7" {
		t.Fatalf("a permit of installation 7's fact share after the other shares filled = %v, want its share results-facts:7 still spent", err)
	}
	if err := ResultsAllowance(other.Pool, ResultsFactShare, installation+1).Permit(ctx); err != nil {
		t.Fatalf("a permit of installation 8's fact share with installation 7's spent = %v, want it admitted", err)
	}
}

func TestARefusedPermitSendsNothing(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	const commit, merge = "7070707070707070707070707070707070707070", "7171717171717171717171717171717171717171"
	allowance := &SendAllowance{Pool: database.Pool, Name: ResultsFactShare, PerHour: 1}
	if err := allowance.Permit(ctx); err != nil {
		t.Fatalf("take the hour's one permit: %v", err)
	}
	var sent atomic.Int32
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/compare/{basehead}", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, map[string]any{"status": "behind"})
	})
	client := newAppClient(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		sent.Add(1)
		fake.mux.ServeHTTP(w, r)
	}})

	// askHolds asks GitHub whether merge holds commit, as commitHolds does, and stores nothing.
	askHolds := func(ctx context.Context, client *githubapp.Client, repoFull, commit, merge string) (bool, error) {
		owner, repo, token, err := repositoryRead(ctx, client, repoFull)
		if err != nil {
			return false, err
		}
		return client.CommitOnBranch(ctx, token, owner, repo, commit, merge)
	}
	before := sent.Load()
	_, err := askHolds(githubapp.WithRESTRequestPermit(ctx, allowance.Permit), client, "acme/widgets", commit, merge)
	if !errors.Is(err, ErrSendAllowanceSpent) {
		t.Fatalf("a compare under a spent allowance = %v, want %v", err, ErrSendAllowanceSpent)
	}
	if got := sent.Load() - before; got != 0 {
		t.Fatalf("GitHub received %d requests under a spent allowance, want none", got)
	}
	if _, err := askHolds(ctx, client, "acme/widgets", commit, merge); err != nil {
		t.Fatalf("the control compare with no permit: %v", err)
	}
	if got := sent.Load() - before; got == 0 {
		t.Fatal("GitHub received no request for the control compare with no permit, so the count could not have seen one")
	}
}
