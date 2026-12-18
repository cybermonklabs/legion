package mergebotgithub_test

import (
	"fmt"
	"net/http"
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestMain(m *testing.M) { storetest.SetDefaultParallel(); os.Exit(storetest.Main(m)) }

func TestLandCheckWritesUseTheSharedWindowReservation(t *testing.T) {
	for _, operation := range []string{"post", "completion"} {
		for _, quota := range []string{"free", "minute", "hour"} {
			t.Run(operation+"/"+quota, func(t *testing.T) {
				pool := storetest.Open(t).Pool
				if quota != "free" {
					count, age := 60, "0 seconds"
					if quota == "hour" {
						count, age = 400, "30 minutes"
					}
					if _, err := pool.Exec(t.Context(), `insert into merge_window_post_attempts(installation,attempted_at)
    select $1,clock_timestamp()-$3::interval from generate_series(1,$2::int)`, githubapp.InstallationScope(7), count, age); err != nil {
						t.Fatal(err)
					}
				}
				writes := 0
				client := landClient(t, func(w http.ResponseWriter, r *http.Request) {
					if r.Method != "POST" && r.Method != "PATCH" {
						t.Errorf("unexpected %s %s", r.Method, r.URL)
					}
					writes++
					if r.Method == "POST" {
						w.WriteHeader(http.StatusCreated)
					}
					_, _ = fmt.Fprint(w, `{"id":501}`)
				})
				writer := mergebotgithub.NewLandWrites(client, client, pool)
				var err error
				if operation == "post" {
					_, err = writer.PostCheck(t.Context(), repo, githubapp.CheckRunPost{Name: "merge-bot", HeadSHA: head, Status: "completed", Conclusion: "success"})
				} else {
					err = writer.CompleteCheck(t.Context(), repo, 501, "success", "tested", "tested")
				}
				if quota == "free" {
					if err != nil || writes != 1 {
						t.Fatalf("free write requests=%d error=%v", writes, err)
					}
				} else if err == nil || writes != 0 {
					t.Fatalf("refused %s %s quota sent %d requests with error %v", operation, quota, writes, err)
				}
				var reservations int
				if err := pool.QueryRow(t.Context(), `select count(*) from merge_window_post_attempts where installation=$1`, githubapp.InstallationScope(7)).Scan(&reservations); err != nil {
					t.Fatal(err)
				}
				want := 1
				switch quota {
				case "minute":
					want = 60
				case "hour":
					want = 400
				}
				if reservations != want {
					t.Fatalf("shared reservations=%d want=%d", reservations, want)
				}
			})
		}
	}
}
