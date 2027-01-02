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
	for _, quota := range []string{"free", "minute", "hour"} {
		t.Run(quota, func(t *testing.T) {
			pool := storetest.Open(t).Pool
			if quota != "free" {
				count, age := mergewindow.PostsPerMinute, "0 seconds"
				if quota == "hour" {
					count, age = mergewindow.PostsPerHour, "30 minutes"
				}
				if _, err := pool.Exec(t.Context(), `insert into merge_window_post_attempts(installation,attempted_at)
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
			writer := mergebotgithub.NewLandWrites(client, pool, &brokerGrants{})
			_, err := writer.PostCheck(t.Context(), repo, githubapp.CheckRunPost{Name: "merge-bot", HeadSHA: head, Conclusion: "success"}, nil)
			if quota == "free" {
				if err != nil || writes != 1 {
					t.Fatalf("free write requests=%d error=%v", writes, err)
				}
			} else if err == nil || writes != 0 {
				t.Fatalf("refused post %s quota sent %d requests with error %v", quota, writes, err)
			}
			var reservations int
			if err := pool.QueryRow(t.Context(), `select count(*) from merge_window_post_attempts where installation=$1`, scope).Scan(&reservations); err != nil {
				t.Fatal(err)
			}
			want := 1
			switch quota {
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
	var calls atomic.Int32
	client := landClient(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusCreated)
		_, _ = fmt.Fprint(w, `{"id":501}`)
	})
	write := mergebotgithub.NewLandWrites(client, pool, &brokerGrants{})
	post := githubapp.CheckRunPost{Name: "merge-bot", HeadSHA: head, Conclusion: "success"}
	reservations := func(ctx context.Context) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, `select count(*) from merge_window_post_attempts where installation=$1`, scope).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	wait := errors.New("the observed head changed")
	var unsent *mergebot.CheckPostNotSent
	if _, err := write.PostCheck(t.Context(), repo, post, func(ctx context.Context) error {
		if n := reservations(ctx); n != 1 {
			t.Fatalf("guard ran before its budget reservation: %d reservations", n)
		}
		return wait
	}); !errors.Is(err, wait) || !errors.As(err, &unsent) || calls.Load() != 0 || reservations(t.Context()) != 0 {
		t.Fatalf("refused guard sent %d writes, retained its budget reservation, or answered %v, which a caller does not read as not sent", calls.Load(), err)
	}
	if id, err := write.PostCheck(t.Context(), repo, post, func(context.Context) error { return nil }); err != nil || id != 501 || calls.Load() != 1 {
		t.Fatalf("authorized guard: id=%d writes=%d err=%v", id, calls.Load(), err)
	}
}

// TestLandCheckThatCannotReserveItsBudgetIsNotSent posts a check with no database for the budget
// reservation. Nothing reaches GitHub, and the writer answers an error that a caller reads as not
// sent, so the landing takes back its earlier successes at once.
func TestLandCheckThatCannotReserveItsBudgetIsNotSent(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	client := landClient(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusCreated)
		_, _ = fmt.Fprint(w, `{"id":501}`)
	})
	write := mergebotgithub.NewLandWrites(client, nil, &brokerGrants{})
	post := githubapp.CheckRunPost{Name: "merge-bot", HeadSHA: head, Conclusion: "success"}
	var unsent *mergebot.CheckPostNotSent
	if _, err := write.PostCheck(t.Context(), repo, post, nil); err == nil || !errors.As(err, &unsent) || calls.Load() != 0 {
		t.Fatalf("a check post with no budget reservation sent %d writes and answered %v; want none, and an error that a caller reads as not sent", calls.Load(), err)
	}
}
