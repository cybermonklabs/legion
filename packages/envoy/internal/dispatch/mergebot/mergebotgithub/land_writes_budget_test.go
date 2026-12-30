package mergebotgithub_test

import (
	"fmt"
	"net/http"
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/brokertokens"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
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
			if fits, err := writer.CheckWritesFit(t.Context(), mergewindow.PostsPerMinute); err != nil || fits != (quota == "free") {
				t.Fatalf("%s quota, full minute batch fits = %t, %v", quota, fits, err)
			}
			if fits, err := writer.CheckWritesFit(t.Context(), mergewindow.PostsPerMinute+2); err != nil || fits {
				t.Fatalf("%s quota, oversized stack batch fits = %t, %v", quota, fits, err)
			}
			_, err := writer.PostCheck(t.Context(), repo, githubapp.CheckRunPost{Name: "merge-bot", HeadSHA: head, Status: "completed", Conclusion: "success"})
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
