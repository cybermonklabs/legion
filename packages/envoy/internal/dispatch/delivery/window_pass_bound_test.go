package delivery

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// windowReviewsRead reports, for each of repos, whether a complete read of this release recorded
// its review rules (merge_window_repositories.reviews_read), false for one with no complete read.
func windowReviewsRead(t *testing.T, r *WindowReconcile, repos ...string) map[string]bool {
	t.Helper()
	read := map[string]bool{}
	for _, repo := range repos {
		read[repo] = false
	}
	rows, err := r.pool.Query(t.Context(), `select repo, reviews_read from merge_window_repositories where repo = any($1)`, repos)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var repo string
		var reviews bool
		if err := rows.Scan(&repo, &reviews); err != nil {
			t.Fatal(err)
		}
		read[repo] = reviews
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return read
}

// A repository whose read always exhausts the deadline must not starve another, even when the
// next pass is run by a new replica taking the same lease. The attempt record, not process-local
// state or a successful read of the first repository, orders the second pass. A repository the
// deadline left unstarted is a named failure of the pass, never a silent success.
func TestEachRepositoryTakesItsTurnAtTheHeadOfAPass(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true}, "acme/widgets", "acme/other")
	onInstallationTwo(t, r, fake)
	clock := r.clock.(*clocktest.Fake)
	fake.mu.Lock()
	fake.beforeQueueOf = func(repo string) {
		if repo == "acme/widgets" {
			clock.Advance(windowPassTimeout)
		}
	}
	fake.mu.Unlock()
	replica := NewWindowReconcile(r.pool, r.github, r.ci, r.repos, nil)
	replica.clock = r.clock
	leasesA, leasesB := storetest.Leases(t, r.pool), storetest.Leases(t, r.pool)
	for i, instance := range []*WindowReconcile{r, replica} {
		leases := leasesA
		if i == 1 {
			leases = leasesB
		}
		var passErr error
		if !duty.Exclusive(t.Context(), instance.logger, leases, windowReconcileLease, time.Time{}, 0, func(ctx context.Context) {
			passErr = instance.Pass(ctx)
		}) {
			t.Fatalf("replica %d did not take the lease", i+1)
		}
		err := ""
		if passErr != nil {
			err = passErr.Error()
		}
		widgets := strings.Contains(err, "merge window acme/widgets: ") && strings.Contains(err, "queue") && strings.Contains(err, "POST /graphql")
		otherSkipped := strings.Contains(err, "merge window acme/other: not started")
		if want := i == 0; !widgets || otherSkipped != want || (!want && strings.Contains(err, "acme/other")) {
			t.Fatalf("pass %d = %v; want the deadline at acme/widgets' queue POST /graphql, and acme/other not started %t", i+1, passErr, want)
		}
	}
	if read := windowReviewsRead(t, r, "acme/widgets", "acme/other"); read["acme/widgets"] || !read["acme/other"] {
		t.Fatalf("after two passes the complete reads are %v; want acme/other's recorded and acme/widgets' none", read)
	}
}

type windowSlowCI struct{ clock *clocktest.Fake }

func (c windowSlowCI) Head(_ context.Context, _, repo, _, _ string) (cistore.State, bool, error) {
	if repo == "widgets" {
		c.clock.Advance(237 * time.Second)
	} else {
		c.clock.Advance(5 * time.Second)
	}
	return windowGreenRecord, true, nil
}

// A repository entered with only seconds left must lead the next pass, even if the first
// repository completed. A new reconcile instance shares only the database and its lease.
func TestRepositoryStartedAtDeadlineGetsFirstTurnAfterHandoff(t *testing.T) {
	t.Parallel()
	clock := clocktest.New(windowTestStart)
	r, fake := newWindowTestReconcile(t, windowSlowCI{clock}, "acme/widgets", "acme/other")
	r.clock = clock
	onInstallationTwo(t, r, fake)
	for pass := 1; pass <= 2; pass++ {
		_ = r.Pass(t.Context())
		if pass == 1 {
			var started bool
			var first *time.Time
			if err := r.pool.QueryRow(t.Context(), `select attempted_at is not null, first_at from merge_window_reconcile_attempts where repo = 'acme/other'`).Scan(&started, &first); err != nil {
				t.Fatalf("acme/other's attempt after pass 1: %v; want it started", err)
			}
			if read := windowReviewsRead(t, r, "acme/widgets", "acme/other"); !started || first != nil || !read["acme/widgets"] || read["acme/other"] {
				t.Fatalf("after pass 1 acme/other started %t with first turn %v, complete reads %v; want acme/widgets read and acme/other started, unread, with no first turn", started, first, read)
			}
			next := NewWindowReconcile(r.pool, r.github, r.ci, r.repos, nil)
			next.clock = clock
			r = next
		}
	}
	if read := windowReviewsRead(t, r, "acme/widgets", "acme/other"); !read["acme/other"] {
		t.Fatalf("after two passes, reviews_read = %v; acme/other must finish when it takes the first turn", read)
	}
}

// A repository whose attempt record cannot be written is still read and logs its outcome; the
// pass names the failed record, and the rotation of the other repositories goes on.
func TestAPassReadsARepositoryWhoseAttemptWriteFails(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true}, "acme/widgets", "acme/other")
	onInstallationTwo(t, r, fake)
	if _, err := r.pool.Exec(t.Context(), `
		create function refuse_other_attempt() returns trigger language plpgsql as $$
		begin
			if new.repo = 'acme/other' then raise exception 'attempt refused for the test'; end if;
			return new;
		end $$;
		create trigger refuse_other_attempt before insert or update on merge_window_reconcile_attempts
			for each row execute function refuse_other_attempt()`); err != nil {
		t.Fatal(err)
	}
	err := r.Pass(t.Context())
	if err == nil || !strings.Contains(err.Error(), "merge window acme/other: record attempt") {
		t.Fatalf("the pass = %v; want acme/other's attempt record named as failed", err)
	}
	if read := windowReviewsRead(t, r, "acme/widgets", "acme/other"); !read["acme/widgets"] || !read["acme/other"] {
		t.Fatalf("after a failed attempt record the complete reads are %v; want both repositories read", read)
	}
}
