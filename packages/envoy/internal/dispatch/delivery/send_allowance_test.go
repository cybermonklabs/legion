package delivery

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func priorityUntil(t *testing.T, ctx context.Context, pool *store.Pool, name string) time.Time {
	t.Helper()
	var until time.Time
	if err := pool.QueryRow(ctx, `select priority_until from github_send_allowances where name = $1`, name).Scan(&until); err != nil {
		t.Fatalf("read the priority of %s: %v", name, err)
	}
	return until
}

func passDatabaseClock(t *testing.T, ctx context.Context, pool *store.Pool, name string, by time.Duration) {
	t.Helper()
	if _, err := pool.Exec(ctx, `
		update github_send_allowances
		set priority_until = priority_until - $2::bigint * interval '1 microsecond',
			sends = array(select send - $2::bigint * interval '1 microsecond' from unnest(sends) send order by send)
		where name = $1
	`, name, by.Microseconds()); err != nil {
		t.Fatalf("move the database clock of %s on by %s: %v", name, by, err)
	}
}

func checkThenCount(ctx context.Context, a *SendAllowance) error {
	var held bool
	err := a.Pool.QueryRow(ctx, `
		select coalesce(priority_until > clock_timestamp(), false) from github_send_allowances where name = $1
	`, a.Name).Scan(&held)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if held {
		return &AllowanceSpentError{Name: a.Name, ByPriority: true}
	}
	return a.Permit(ctx)
}

func TestASendAllowanceAdmitsSixtyAnHourAcrossPools(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	other := storetest.Reopened(t, database, func(*pgxpool.Config) {})
	ctx := t.Context()
	pools := []*store.Pool{database.Pool, other.Pool}
	const asked = 70
	answers := make([]error, asked)
	var wg sync.WaitGroup
	for index := range asked {
		wg.Go(func() {
			answers[index] = (&SendAllowance{Pool: pools[index%2], Name: ResultsComparisonAllowance, PerHour: 60}).Permit(ctx)
		})
	}
	wg.Wait()

	var first time.Time
	var counted int
	if err := database.Pool.QueryRow(ctx, `
		select (select min(send) from unnest(sends) send), cardinality(sends) from github_send_allowances where name = $1
	`, ResultsComparisonAllowance).Scan(&first, &counted); err != nil {
		t.Fatalf("read the allowance's sends: %v", err)
	}
	admitted := 0
	for _, err := range answers {
		var spent *AllowanceSpentError
		switch {
		case err == nil:
			admitted++
		case errors.As(err, &spent) && errors.Is(err, ErrSendAllowanceSpent) && !spent.ByPriority:
			if !spent.FreeAt.Equal(first.Add(time.Hour)) {
				t.Errorf("a refused permit is free at %s, want %s, an hour after the first send", spent.FreeAt, first.Add(time.Hour))
			}
		default:
			t.Errorf("a permit = %v, want an admission or a spent hour", err)
		}
	}
	if admitted != 60 || counted != 60 {
		t.Fatalf("the two pools admitted %d of %d permits and the hour counts %d sends, want 60 of each", admitted, asked, counted)
	}
}

func TestARefusedPermitSendsNothing(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	const commit, merge = "7070707070707070707070707070707070707070", "7171717171717171717171717171717171717171"
	allowance := &SendAllowance{Pool: database.Pool, Name: ResultsRepairAllowance, PerHour: 1}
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

func TestRepairThatClaimsPriorityBetweenTheFillsCheckAndItsPermitWins(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		permitLast func(context.Context, *SendAllowance) error
		fillWins   bool
	}{
		{name: "the one statement", permitLast: func(ctx context.Context, a *SendAllowance) error { return a.PermitLast(ctx) }},
		{name: "a check and a count in two statements, the control", permitLast: checkThenCount, fillWins: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			fills := storetest.Reopened(t, database, func(*pgxpool.Config) {})
			ctx := t.Context()
			repair := &SendAllowance{Pool: database.Pool, Name: ResultsRepairAllowance, PerHour: 2}
			fill := &SendAllowance{Pool: fills.Pool, Name: ResultsRepairAllowance, PerHour: 2}
			if err := repair.Permit(ctx); err != nil {
				t.Fatalf("take the hour's first send: %v", err)
			}

			claim, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("open repair's claim: %v", err)
			}
			defer func() { _ = claim.Rollback(ctx) }()
			if err := holdPriority(ctx, claim, ResultsRepairAllowance, time.Minute); err != nil {
				t.Fatalf("claim priority in an open transaction: %v", err)
			}
			answered := make(chan error, 1)
			go func() { answered <- row.permitLast(ctx, fill) }()
			storetest.WaitForLockWaiters(t, claim, 1)
			if err := claim.Commit(ctx); err != nil {
				t.Fatalf("commit repair's claim: %v", err)
			}
			fillErr := testwait.Receive(t, "the fill's permit to answer once repair's claim committed", answered)
			repairErr := repair.Permit(ctx)

			var spent *AllowanceSpentError
			if row.fillWins {
				if fillErr != nil || !errors.As(repairErr, &spent) {
					t.Fatalf("the fill's permit = %v and repair's = %v, want the fill admitted and repair refused: a check apart from the count lets the fill take the last send",
						fillErr, repairErr)
				}
				return
			}
			if !errors.As(fillErr, &spent) || !spent.ByPriority || !errors.Is(fillErr, ErrSendAllowanceSpent) {
				t.Fatalf("the fill's permit = %v, want it refused by repair's priority", fillErr)
			}
			if until := priorityUntil(t, ctx, database.Pool, ResultsRepairAllowance); !spent.FreeAt.Equal(until) {
				t.Errorf("the fill's refusal is free at %s, want %s, when repair's priority ends", spent.FreeAt, until)
			}
			if repairErr != nil {
				t.Fatalf("repair's permit after its claim = %v, want the hour's last send admitted", repairErr)
			}
		})
	}
}

func TestPermitLastAdmitsOnceThePriorityHasPassed(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	allowance := &SendAllowance{Pool: database.Pool, Name: ResultsRepairAllowance, PerHour: 240}
	if err := allowance.HoldPriority(ctx, time.Minute); err != nil {
		t.Fatalf("hold the priority for a minute: %v", err)
	}
	until := priorityUntil(t, ctx, database.Pool, ResultsRepairAllowance)
	var spent *AllowanceSpentError
	if err := allowance.PermitLast(ctx); !errors.As(err, &spent) || !spent.ByPriority || !spent.FreeAt.Equal(until) {
		t.Fatalf("a last permit while the priority holds = %v, want it refused until %s", err, until)
	}
	if err := allowance.Permit(ctx); err != nil {
		t.Fatalf("a first permit while the priority holds = %v, want it admitted", err)
	}
	passDatabaseClock(t, ctx, database.Pool, ResultsRepairAllowance, time.Minute+time.Second)
	if err := allowance.PermitLast(ctx); err != nil {
		t.Fatalf("a last permit once the priority has passed with no release = %v, want it admitted", err)
	}
}
