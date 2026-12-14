package delivery

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// windowSharedNameFixture is packages/contracts/fixtures/checks-settlement/shared-name-apps.json,
// which Envoy's listener test writes from its fold: two Apps' runs of one name, a neutral run and a
// pending status newer than a success, settled step by step on one head. Each step holds the check
// runs the listener's webhook took and the payload of the settlement that followed, every field as
// the listener wrote it.
type windowSharedNameFixture struct {
	Head struct {
		SHA string `json:"sha"`
	} `json:"head"`
	Steps []struct {
		SettledBy  string                     `json:"settledBy"`
		CheckRuns  []map[string]any           `json:"checkRuns"`
		Settlement map[string]json.RawMessage `json:"settlement"`
	} `json:"steps"`
}

func readWindowSharedNameFixture(t *testing.T) windowSharedNameFixture {
	t.Helper()
	encoded, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "contracts", "fixtures", "checks-settlement", "shared-name-apps.json"))
	if err != nil {
		t.Fatalf("read the shared fixture: %v", err)
	}
	var fixture windowSharedNameFixture
	if err := json.Unmarshal(encoded, &fixture); err != nil {
		t.Fatalf("decode the shared fixture: %v", err)
	}
	if len(fixture.Steps) < 2 {
		t.Fatalf("the shared fixture holds %d steps, want the shared-name sequence", len(fixture.Steps))
	}
	return fixture
}

// windowRunIDs is each check name of runs with its id.
func windowRunIDs(runs []cistore.CheckRunRef) map[string]uint64 {
	ids := make(map[string]uint64, len(runs))
	for _, run := range runs {
		ids[run.Name] = run.ID
	}
	return ids
}

// Each of Dispatch's readers of the settled checks envelope reads the fields it orders and judges a
// head by from the shared-name fixture, as the listener's fold wrote it:
//
//   - decodeWindowSettlement reads each settlement's check runs, generation, snapshot, failed and
//     cancelled groups and statuses as the payload gives them, and refuses none for its
//     all_statuses, which names a pending status the window does not read;
//   - reduceWindowChecks takes each settlement, in the order the listener published them, as newer
//     than the view it holds, so no name's id goes down, the listener's settlement after the build
//     before's among them, which names the same runs at a higher generation; and its view fails the
//     shared name wherever the settlement does, App A's failure below App B's pass among them;
//   - WindowReconcile.readChecks reads the record of each pull request that carries the head, one SHA
//     on two pull requests, from a store this build's fold writes (cistore.Reader.Head): each view
//     names the shared name's run of highest id and fails it for App A's failure.
func TestEveryReaderOfTheSettlementDecodesTheFieldsItReads(t *testing.T) {
	t.Parallel()
	fixture := readWindowSharedNameFixture(t)

	t.Run("decodeWindowSettlement and reduceWindowChecks", func(t *testing.T) {
		t.Parallel()
		var held *cistore.Summary
		sawAllStatuses, sawSameRuns := false, false
		for i, step := range fixture.Steps {
			in, err := decodeWindowSettlement(step.Settlement)
			if err != nil {
				t.Fatalf("step %d (%s): the settlement was refused: %v", i, step.SettledBy, err)
			}
			encoded, err := json.Marshal(step.Settlement)
			if err != nil {
				t.Fatal(err)
			}
			var want cistore.Summary
			if err := json.Unmarshal(encoded, &want); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(in.CheckRuns, want.CheckRuns) || in.Generation != want.Generation || in.Snapshot != want.Snapshot ||
				!reflect.DeepEqual(in.Failed, want.Failed) || !reflect.DeepEqual(in.Cancelled, want.Cancelled) || !reflect.DeepEqual(in.Statuses, want.Statuses) {
				t.Fatalf("step %d (%s): decoded %+v, want the payload's %+v", i, step.SettledBy, in, want)
			}
			sawAllStatuses = sawAllStatuses || len(want.AllStatuses) > 0
			if held != nil && reflect.DeepEqual(windowRunIDs(held.CheckRuns), windowRunIDs(in.CheckRuns)) {
				sawSameRuns = true
			}
			view := reduceWindowChecks(held, in)
			if view.Generation != in.Generation || view.Snapshot != in.Snapshot || !reflect.DeepEqual(windowRunIDs(view.CheckRuns), windowRunIDs(in.CheckRuns)) {
				t.Fatalf("step %d (%s): the view %+v did not take the settlement %+v as newer", i, step.SettledBy, view, in)
			}
			failed, _, _, _ := windowCheckResults(view)
			if !slices.Equal(view.Failed.Checks, in.Failed.Checks) || !slices.Equal(failed, in.FailedChecks()) {
				t.Fatalf("step %d (%s): the view fails %v (failed %v), the settlement %v", i, step.SettledBy, view.Failed.Checks, failed, in.FailedChecks())
			}
			held = &view
		}
		if !sawAllStatuses || !sawSameRuns {
			t.Fatalf("the shared fixture holds all_statuses %t and the same runs at a higher generation %t, want both", sawAllStatuses, sawSameRuns)
		}
	})

	t.Run("WindowReconcile.readChecks", func(t *testing.T) {
		t.Parallel()
		pool, ctx := deliveryTestPool(t)
		conn := bustest.Connect(t, testnats.URL(t))
		js, err := jetstream.New(conn)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := js.CreateKeyValue(testwait.Context(t), jetstream.KeyValueConfig{Bucket: cievidence.EvidenceBucketName, Storage: jetstream.MemoryStorage}); err != nil {
			t.Fatalf("make the evidence bucket: %v", err)
		}
		legacy, err := conn.JetStream(testnats.MaxWait(t))
		if err != nil {
			t.Fatal(err)
		}
		evidence, err := bus.OpenKeyValue(ctx, conn, legacy, cievidence.EvidenceBucketName)
		if err != nil {
			t.Fatalf("open the evidence bucket: %v", err)
		}
		listener, err := cistore.Open(ctx, conn, logging.New("listener"), cistore.WithReplicas(1), cistore.WithTTL(time.Hour), cistore.WithEvidenceBucket(evidence))
		if err != nil {
			t.Fatalf("open the listener's store: %v", err)
		}
		if err := listener.WaitForCacheReady(testwait.Context(t)); err != nil {
			t.Fatal(err)
		}
		// The runs of the fixture's first two steps, App A's failure at id 100, the neutral run and
		// App B's pass at id 200, each delivered for both pull requests that carry the head, as the
		// webhook makes one observation of each pull request its pull_requests lists.
		numbers := []int{7, 8}
		for _, step := range fixture.Steps[:2] {
			for _, run := range step.CheckRuns {
				for _, number := range numbers {
					observation, ok := contracts.GithubCIObservation("check_run", run, "acme", "widgets", strconv.Itoa(number))
					if !ok {
						t.Fatalf("no observation of %v", run)
					}
					if err := listener.Record(ctx, observation); err != nil {
						t.Fatal(err)
					}
				}
			}
		}
		reader, err := cistore.OpenReader(conn, legacy)
		if err != nil {
			t.Fatal(err)
		}
		r := NewWindowReconcile(pool, nil, reader, []string{"acme/widgets"}, nil)
		repo := windowRepo{full: "acme/widgets", owner: "acme", name: "widgets"}
		for _, number := range numbers {
			if err := r.readChecks(ctx, repo, number, fixture.Head.SHA, &windowPassCost{}); err != nil {
				t.Fatalf("#%d: readChecks: %v", number, err)
			}
			var raw []byte
			if err := pool.QueryRow(ctx, `select settlement from pull_request_window_checks where repo = $1 and number = $2 and head_sha = $3`,
				repo.full, number, fixture.Head.SHA).Scan(&raw); err != nil {
				t.Fatalf("#%d: no checks of the head were read from its record: %v", number, err)
			}
			var view cistore.Summary
			if err := json.Unmarshal(raw, &view); err != nil {
				t.Fatal(err)
			}
			wantIDs := map[string]uint64{"dispatch-ui / dispatch-ui": 200, "pi-shared / pi-shared": 146583439684}
			if !reflect.DeepEqual(windowRunIDs(view.CheckRuns), wantIDs) || !slices.Equal(view.Failed.Checks, []string{"dispatch-ui / dispatch-ui"}) {
				t.Fatalf("#%d: the record's view %+v, want runs %v and the shared name failed for App A's failure", number, view, wantIDs)
			}
		}
	})
}
