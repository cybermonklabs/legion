package mergebotgithub_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/brokertokens"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestMain(m *testing.M) { storetest.SetDefaultParallel(); os.Exit(storetest.Main(m)) }

func TestLandCheckWritesUseTheSharedWindowReservation(t *testing.T) {
	const scope = "broker:" + brokertokens.GITHUB_DISPATCH_CHECKS
	for _, quota := range []string{"free", "minute", "hour", "unreadable"} {
		t.Run(quota, func(t *testing.T) {
			database := storetest.Open(t)
			pool, budget := database.Pool, database.Pool
			if quota == "unreadable" {
				budget = storetest.SecondProcess(t, database).Pool
				budget.Close()
			}
			if quota == "minute" || quota == "hour" {
				count, age := mergewindow.PostsPerMinute, "0 seconds"
				if quota == "hour" {
					count, age = mergewindow.PostsPerHour, "30 minutes"
				}
				if _, err := pool.Exec(t.Context(), `insert into check_run_post_attempts(installation,attempted_at)
    select $1,clock_timestamp()-$3::interval from generate_series(1,$2::int)`, scope, count, age); err != nil {
					t.Fatal(err)
				}
			}
			writes := 0
			client := landClient(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "POST" || r.Header.Get("Authorization") != "Bearer "+placeholder(brokertokens.GITHUB_DISPATCH_CHECKS) {
					t.Errorf("unexpected %s %s with %q", r.Method, r.URL, r.Header.Get("Authorization"))
				}
				writes++
				if r.Method == "POST" {
					w.WriteHeader(http.StatusCreated)
				}
				_, _ = fmt.Fprint(w, `{"id":501}`)
			})
			writer := mergebotgithub.NewLandWrites(client, budget, &brokerGrants{})
			_, err := writer.PostCheck(t.Context(), repo, githubapp.CheckRunPost{Name: "merge-bot", HeadSHA: head, Conclusion: "success"}, nil)
			if quota == "free" {
				if err != nil || writes != 1 {
					t.Fatalf("free write requests=%d error=%v", writes, err)
				}
			} else if unsent := (*mergebot.CheckPostNotSent)(nil); !errors.As(err, &unsent) || writes != 0 {
				t.Fatalf("refused post %s quota sent %d requests with error %v, want none and an error that says so", quota, writes, err)
			}
			var reservations int
			if err := pool.QueryRow(t.Context(), `select count(*) from check_run_post_attempts where installation=$1`, scope).Scan(&reservations); err != nil {
				t.Fatal(err)
			}
			want := 1
			switch quota {
			case "unreadable":
				want = 0
			case "minute":
				want = mergewindow.PostsPerMinute
			case "hour":
				want = mergewindow.PostsPerHour
			}
			if reservations != want {
				t.Fatalf("shared reservations=%d want=%d", reservations, want)
			}
		})
	}
}

func TestLandCheckGuardCanRefuseAfterReservationWithoutSpendingIt(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	const scope = "broker:" + brokertokens.GITHUB_DISPATCH_CHECKS
	if _, err := pool.Exec(t.Context(), `insert into check_run_post_attempts(installation,attempted_at)
		select $1,clock_timestamp()-interval '30 minutes' from generate_series(1,$2::int)`, scope, mergewindow.PostsPerHour-1); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	client := landClient(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusCreated)
		_, _ = fmt.Fprint(w, `{"id":501}`)
	})
	write := mergebotgithub.NewLandWrites(client, pool, &brokerGrants{})
	post := githubapp.CheckRunPost{Name: "merge-bot", HeadSHA: head, Conclusion: "success"}
	wait := errors.New("the observed head changed")
	if _, err := write.PostCheck(t.Context(), repo, post, func(ctx context.Context) error {
		if attempt, _, err := mergewindow.ReserveCheckWrite(ctx, pool, scope); attempt != 0 || err != nil {
			t.Fatalf("while the guard runs, its write does not hold the hour's last place: attempt=%d err=%v", attempt, err)
		}
		return wait
	}); !errors.Is(err, wait) || calls.Load() != 0 {
		t.Fatalf("refused guard sent %d writes: %v", calls.Load(), err)
	}
	if id, err := write.PostCheck(t.Context(), repo, post, func(context.Context) error { return nil }); err != nil || id != 501 || calls.Load() != 1 {
		t.Fatalf("after a refused guard, the hour's last write: id=%d writes=%d err=%v", id, calls.Load(), err)
	}
}
