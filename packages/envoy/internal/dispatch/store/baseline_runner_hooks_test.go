//go:build testhooks

package store

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testpg/testdb"
)

func TestTwoBootsOnAnEmptyTableRunTheBaselineOnce(t *testing.T) {
	t.Parallel()
	set, _ := baselineRunnerSet(t)
	without := pgmigrate.WithoutBaselines(set, "migrations")
	for name, tc := range map[string]struct {
		first func(ctx context.Context, store *Store) error
		ran   []int
	}{
		"the first boot migrates the whole set": {first: func(ctx context.Context, store *Store) error { return store.migrate(ctx, set) }, ran: []int{70}},
		"an earlier release records an ordinary version": {first: func(ctx context.Context, store *Store) error {
			return store.migrateThrough(ctx, without, 10)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			adminURL := adminDatabaseURL(t)
			url := testdb.DatabaseOn(t, adminURL.String(), "", "dispatch_test")
			first, second := openStoreAt(t, url), openStoreAt(t, url)
			reached, proceed := make(chan struct{}), make(chan struct{})
			second.beforeBaseline = func(context.Context) {
				close(reached)
				<-proceed
			}
			done := make(chan error, 1)
			go func() { done <- second.migrate(ctx, set) }()
			select {
			case <-reached:
			case err := <-done:
				t.Fatalf("the second boot returned %v before it planned the baseline", err)
			}
			if err := tc.first(ctx, first); err != nil {
				t.Fatalf("the first boot: %v", err)
			}
			close(proceed)
			if err := <-done; err != nil {
				t.Fatalf("the second boot: %v", err)
			}
			if ran := checkpointsRan(t, first); !slices.Equal(ran, append([]int{}, tc.ran...)) {
				t.Errorf("baselines that ran: %v, want %v", ran, tc.ran)
			}
			requireEveryFileOnce(t, first, baselineRunnerOrdinary...)
			if got, want := versionsOfRows(readVersionRows(t, first)), []int64{10, 20, 25, 30, 40, 50, 60, 70, 80}; !slices.Equal(got, want) {
				t.Errorf("schema_migrations records %v, want %v", got, want)
			}
		})
	}
}

// The second of two boots that planned the baseline from one empty table reads the table again
// under the migration key, once the first boot's baseline has committed, never before it waits for
// the key. The first boot is held inside its baseline's transaction, its statements and records
// written and the key held, until the second boot has armed its first pause for the key on its
// fake clock; only then does the first boot commit, and the test moves the second boot's clock
// once the first boot has returned. A second boot that read the table before it waited would read
// it empty and run the baseline again, failing on its first CREATE.
func TestASecondBootReadsTheTableAgainUnderTheKeyTheFirstHeld(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	set, _ := baselineRunnerSet(t)
	adminURL := adminDatabaseURL(t)
	url := testdb.DatabaseOn(t, adminURL.String(), "", "dispatch_test")
	first, second := openStoreAt(t, url), openStoreAt(t, url)
	fake := clocktest.New(time.Unix(0, 0).UTC())
	second.locking.Clock = fake
	gate := func() (chan struct{}, func()) {
		ch, closed := make(chan struct{}), false
		open := func() {
			if !closed {
				closed = true
				close(ch)
			}
		}
		t.Cleanup(open)
		return ch, open
	}
	planned := make(chan struct{})
	proceed, openProceed := gate()
	second.beforeBaseline = func(context.Context) {
		close(planned)
		<-proceed
	}
	held := make(chan struct{})
	release, openRelease := gate()
	first.inBaseline = func(context.Context) {
		close(held)
		<-release
	}
	secondDone, firstDone := make(chan error, 1), make(chan error, 1)
	go func() { secondDone <- second.migrate(ctx, set) }()
	select {
	case <-planned:
	case err := <-secondDone:
		t.Fatalf("the second boot returned %v before it planned the baseline", err)
	}
	go func() { firstDone <- first.migrate(ctx, set) }()
	select {
	case <-held:
	case err := <-firstDone:
		t.Fatalf("the first boot returned %v before it held its baseline's transaction", err)
	}
	openProceed()
	pause := migrationLockBackoff.Next(0)
	fake.AwaitArmedAt(t, "the second boot's first pause for the migration key the first boot holds", fake.Now().Add(pause))
	openRelease()
	if err := <-firstDone; err != nil {
		t.Fatalf("the first boot: %v", err)
	}
	fake.Advance(pause)
	if err := <-secondDone; err != nil {
		t.Fatalf("the second boot: %v", err)
	}
	if ran := checkpointsRan(t, first); !slices.Equal(ran, []int{70}) {
		t.Errorf("baselines that ran: %v, want [70]", ran)
	}
	requireEveryFileOnce(t, first, baselineRunnerOrdinary...)
	if got, want := versionsOfRows(readVersionRows(t, first)), []int64{10, 20, 25, 30, 40, 50, 60, 70, 80}; !slices.Equal(got, want) {
		t.Errorf("schema_migrations records %v, want %v", got, want)
	}
}

func countBaselineRuns(store *Store) *int {
	runs := new(int)
	store.beforeBaseline = func(context.Context) {
		*runs++
	}
	return runs
}
