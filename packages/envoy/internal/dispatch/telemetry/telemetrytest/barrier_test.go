package telemetrytest

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/eventstoreimage/helper"
)

// A slow answer to Await's read of the held insert's elapsed time moves HeldUntil earlier, never
// past the moment the barrier lets the insert go, so a kill that requireHeldAtKill (TestNoLoss)
// accepts met the insert held. The server answers each of Await's three reads as ClickHouse
// would: the trigger's insert, its elapsed time, read as the request arrives and answered
// answerDelay later, and its keys. The insert began barrierHold less 20 ms before the test, so the
// barrier lets it go while the elapsed time's answer is on its way, and Await returns after that
// release. The control: the case is that one, Await returning after the release.
func TestAHeldInsertsHeldUntilIsNoLaterThanItsRelease(t *testing.T) {
	const answerDelay = 100 * time.Millisecond
	began := time.Now().Add(-barrierHold + 20*time.Millisecond)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		switch statement := string(body); {
		case strings.HasPrefix(statement, "SELECT query_id FROM control.barrier_seen WHERE key = 250 "):
			fmt.Fprintln(w, "held-insert")
		case strings.HasPrefix(statement, "SELECT elapsed FROM system.processes WHERE query_id = 'held-insert' "):
			elapsed := time.Since(began).Seconds()
			select {
			case <-time.After(answerDelay):
			case <-r.Context().Done():
				return
			}
			fmt.Fprintf(w, "%.6f\n", elapsed)
		case strings.HasPrefix(statement, "SELECT key FROM control.barrier_seen WHERE query_id = 'held-insert' ORDER BY key "):
			fmt.Fprint(w, "249\n250\n")
		default:
			http.Error(w, "no answer to "+statement, http.StatusBadRequest)
		}
	}))
	t.Cleanup(server.Close)
	store := &Store{servers: []helper.Server{{Name: "clickhouse-1", URL: server.URL}}, down: map[string]bool{}}

	held := (&InsertBarrier{store: store, trigger: 250}).Await(t, time.Now().Add(time.Minute))
	returned := time.Now()
	release := began.Add(barrierHold)
	if !returned.After(release) {
		t.Fatalf("control: Await returned at %s, not after the release at %s, so the case does not put a kill after the release", returned.Format(time.RFC3339Nano), release.Format(time.RFC3339Nano))
	}
	if held.QueryID != "held-insert" || fmt.Sprint(held.Keys) != "[249 250]" {
		t.Fatalf("Await answered %+v, want the insert held-insert of the keys [249 250]", held)
	}
	if held.HeldUntil().After(release) {
		t.Errorf("HeldUntil is %s, %s after the release at %s: a kill at %s, after the release, would count as meeting the held insert", held.HeldUntil().Format(time.RFC3339Nano), held.HeldUntil().Sub(release), release.Format(time.RFC3339Nano), returned.Format(time.RFC3339Nano))
	}
}
