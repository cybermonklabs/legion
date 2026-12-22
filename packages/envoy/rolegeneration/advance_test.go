package rolegeneration_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"testing"

	"cloud.google.com/go/storage"
	"github.com/sjawhar/envoy/rolegeneration"
	"github.com/sjawhar/envoy/rolegeneration/rolegenerationtest"
)

func checkUpload(t *testing.T, requests []rolegenerationtest.Request, generationMatch string, status int) {
	t.Helper()
	var count int
	for _, req := range requests {
		if req.Kind == rolegenerationtest.KindUpload && req.IfGenerationMatch == generationMatch && req.Status == status {
			count++
		}
	}
	if count != 1 {
		t.Errorf("saw %d uploads with ifGenerationMatch=%q and HTTP %d, want one", count, generationMatch, status)
	}
}

func checkMovingBody(t *testing.T, raw []byte, generation int64, recoveryID string) {
	t.Helper()
	var body struct {
		Generation int64           `json:"generation"`
		RecoveryID string          `json:"recovery_id"`
		State      string          `json:"state"`
		From       json.RawMessage `json:"from"`
		Stamp      json.RawMessage `json:"stamp"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("decode stored object %s: %v", raw, err)
	}
	if body.Generation != generation || body.RecoveryID != recoveryID || body.State != "moving" ||
		string(body.From) != "null" || string(body.Stamp) != "null" {
		t.Errorf("stored %s, want generation %d, recovery ID %q, moving state, null from and stamp", raw, generation, recoveryID)
	}
}

// An advance whose recovery id the object already holds changes nothing and answers the current
// generation, so a recovery that runs its advance again makes no second step.
func TestAdvanceIsIdempotentOnItsRecoveryID(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newRig(t)
	r.put(t, moving(3, "A"))

	if got, err := r.object.Advance(ctx, "A"); err != nil || got != 3 {
		t.Fatalf("Advance(A) on {3, A} = %d, %v; want 3", got, err)
	}
	if n := uploads(r.server.Requests()); n != 0 {
		t.Fatalf("Advance(A) on {3, A} sent %d uploads, want none: %v", n, requestLines(r.server.Requests()))
	}

	if got, err := r.object.Advance(ctx, "B"); err != nil || got != 4 {
		t.Fatalf("Advance(B) on {3, A} = %d, %v; want 4", got, err)
	}
	raw, generation := r.stored(t)
	before := len(r.server.Requests())
	if got, err := r.object.Advance(ctx, "B"); err != nil || got != 4 {
		t.Fatalf("Advance(B) again on {4, B} = %d, %v; want 4", got, err)
	}
	if n := uploads(r.server.Requests()[before:]); n != 0 {
		t.Errorf("the repeated Advance(B) sent %d uploads, want none", n)
	}
	if again, againGeneration := r.stored(t); !bytes.Equal(again, raw) || againGeneration != generation {
		t.Fatalf("the repeated Advance(B) changed the object from %s (object generation %d) to %s (%d)", raw, generation, again, againGeneration)
	}
}

// Many advances with one recovery id, released together, make one step between them: one write
// lands, and every other reads it after its 412 and answers its generation.
func TestConcurrentAdvancesWithOneIDMakeOneStep(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newRig(t)
	r.put(t, moving(1, "Z"))

	const callers = 100
	var (
		results [callers]int64
		errs    [callers]error
		wg      sync.WaitGroup
	)
	start := make(chan struct{})
	for i := range callers {
		wg.Go(func() {
			<-start
			results[i], errs[i] = r.object.Advance(ctx, "A")
		})
	}
	close(start)
	wg.Wait()

	for i := range callers {
		if errs[i] != nil || results[i] != 2 {
			t.Errorf("caller %d: Advance(A) on {1, Z} = %d, %v; want 2", i, results[i], errs[i])
		}
	}
	if raw, _ := r.stored(t); !bytes.Equal(raw, encode(t, moving(2, "A"))) {
		t.Errorf("the object holds %s, want {2, A, moving, null, null}", raw)
	}
	if n := landedUploads(r.server.Requests()); n != 1 {
		t.Errorf("%d uploads landed, want exactly 1", n)
	}
	if versions := r.server.Versions(testBucket, testName); len(versions) != 2 {
		t.Errorf("the object has %d versions, want 2: the put and one advance", len(versions))
	}
}

// Two advances with different recovery ids, released together, make two steps, one after the
// other: the second reads the first's write, after its 412 or before its own read, and raises it.
// Across every round no landed write's generation falls below or skips past the one before it.
func TestConcurrentAdvancesWithTwoIDsMakeTwoSteps(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newRig(t)
	r.put(t, moving(1, "Z"))

	const rounds = 100
	g := int64(1)
	for round := range rounds {
		ids := [2]string{fmt.Sprintf("round-%d-a", round), fmt.Sprintf("round-%d-b", round)}
		before := len(r.server.Requests())
		var (
			results [2]int64
			errs    [2]error
			wg      sync.WaitGroup
		)
		start := make(chan struct{})
		for i := range ids {
			wg.Go(func() {
				<-start
				results[i], errs[i] = r.object.Advance(ctx, ids[i])
			})
		}
		close(start)
		wg.Wait()

		for i := range ids {
			if errs[i] != nil {
				t.Fatalf("round %d: Advance(%s) from %d: %v", round, ids[i], g, errs[i])
			}
		}
		sorted := slices.Sorted(slices.Values(results[:]))
		if !slices.Equal(sorted, []int64{g + 1, g + 2}) {
			t.Fatalf("round %d: the advances from %d answered %v, want %d and %d", round, g, results, g+1, g+2)
		}
		if n := landedUploads(r.server.Requests()[before:]); n != 2 {
			t.Fatalf("round %d: %d uploads landed, want exactly 2", round, n)
		}
		last := ids[0]
		if results[1] == g+2 {
			last = ids[1]
		}
		if got := r.storedBody(t); got.Generation != g+2 || got.RecoveryID != last {
			t.Fatalf("round %d: the object holds {%d, %s}, want {%d, %s}, the id whose advance answered %d", round, got.Generation, got.RecoveryID, g+2, last, g+2)
		}
		g += 2
	}

	versions := r.server.Versions(testBucket, testName)
	if len(versions) != 1+2*rounds {
		t.Fatalf("the object has %d versions, want %d: the put and two advances a round", len(versions), 1+2*rounds)
	}
	for i, v := range versions {
		b, err := rolegeneration.Decode(v.Raw)
		if err != nil {
			t.Fatalf("version %d (object generation %d) does not decode: %v", i, v.Generation, err)
		}
		if b.Generation != int64(i)+1 {
			t.Fatalf("version %d holds generation %d, want %d: each landed write is exactly 1 above the one before", i, b.Generation, i+1)
		}
	}
}

// An advance with no object refuses, naming the missing object, and writes nothing: only CreateAt
// creates.
func TestAdvanceRefusesAMissingObjectWithoutCreateAt(t *testing.T) {
	t.Parallel()
	r := newRig(t)

	_, err := r.object.Advance(t.Context(), "A")
	if !errors.Is(err, rolegeneration.ErrNoObject) || !errors.Is(err, storage.ErrObjectNotExist) {
		t.Fatalf("Advance(A) with no object = %v, want an error wrapping ErrNoObject and storage.ErrObjectNotExist", err)
	}
	if n := uploads(r.server.Requests()); n != 0 {
		t.Errorf("Advance(A) with no object sent %d uploads, want none", n)
	}
	if _, _, exists := r.server.Get(testBucket, testName); exists {
		t.Error("Advance(A) created a missing object")
	}
}

// CreateAt writes only when Cloud Storage accepts the create-only precondition.
// With an existing object it returns the stored generation without replacing it.
func TestCreateAtOnlyCreates(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newRig(t)

	if got, err := r.object.CreateAt(ctx, "A", 5); err != nil || got != 5 {
		t.Fatalf("CreateAt(A, 5) with no object = %d, %v; want 5", got, err)
	}
	checkUpload(t, r.server.Requests(), "0", http.StatusOK)
	raw, generation := r.stored(t)
	checkMovingBody(t, raw, 5, "A")
	versions := len(r.server.Versions(testBucket, testName))

	before := len(r.server.Requests())
	if got, err := r.object.CreateAt(ctx, "B", 1); err != nil || got != 5 {
		t.Fatalf("CreateAt(B, 1) on {5, A} = %d, %v; want 5, the existing generation", got, err)
	}
	checkUpload(t, r.server.Requests()[before:], "0", http.StatusPreconditionFailed)
	if again, againGeneration := r.stored(t); !bytes.Equal(again, raw) || againGeneration != generation {
		t.Fatalf("CreateAt(B, 1) changed the object from %s (object generation %d) to %s (%d)", raw, generation, again, againGeneration)
	}
	if n := len(r.server.Versions(testBucket, testName)); n != versions {
		t.Fatalf("CreateAt(B, 1) on an existing object landed %d writes, want none", n-versions)
	}
}

// An advance writes from and stamp as JSON null, whatever the move before it set.
func TestAdvanceClearsFromAndStamp(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	from, stamp := int64(6), "serving:7:t:n"
	r.put(t, rolegeneration.Body{Generation: 7, RecoveryID: "A", State: rolegeneration.Serving, From: &from, Stamp: &stamp})

	if got, err := r.object.Advance(t.Context(), "B"); err != nil || got != 8 {
		t.Fatalf("Advance(B) on {7, A, serving} = %d, %v; want 8", got, err)
	}
	raw, _ := r.stored(t)
	checkMovingBody(t, raw, 8, "B")
}

// rigWithCompetingAdvance is a rig holding {4, A} whose first upload finds {5, recoveryID} landed
// just before it, as another advance's write would; it also answers {4, A}'s object generation.
func rigWithCompetingAdvance(t *testing.T, recoveryID string) (rig, int64) {
	t.Helper()
	r := newRig(t)
	first := r.put(t, moving(4, "A"))
	conflict := encode(t, moving(5, recoveryID))
	var once sync.Once
	r.server.BeforeUpload(func(bucket, name string) {
		once.Do(func() { r.server.Put(bucket, name, conflict) })
	})
	return r, first
}

// An update whose copy another writer replaced before it landed is refused (412), and the advance
// reads again and raises the other writer's generation.
func TestAStaleUpdateMakesAdvanceReadAgain(t *testing.T) {
	t.Parallel()
	r, first := rigWithCompetingAdvance(t, "X")

	if got, err := r.object.Advance(t.Context(), "B"); err != nil || got != 6 {
		t.Fatalf("Advance(B) on {4, A}, with {5, X} landing before its update = %d, %v; want 6", got, err)
	}
	versions := r.server.Versions(testBucket, testName)
	if len(versions) != 3 {
		t.Fatalf("the object has %d versions, want 3: {4, A}, {5, X}, {6, B}", len(versions))
	}
	requests := r.server.Requests()
	checkUpload(t, requests, strconv.FormatInt(first, 10), http.StatusPreconditionFailed)
	checkUpload(t, requests, strconv.FormatInt(versions[1].Generation, 10), http.StatusOK)
	checkMovingBody(t, versions[0].Raw, 4, "A")
	checkMovingBody(t, versions[1].Raw, 5, "X")
	checkMovingBody(t, versions[2].Raw, 6, "B")
}

// An update refused because another advance with the same recovery id landed first ends at that
// advance's generation: the reread finds the id and the advance writes nothing more, so two
// advances with one id make one step.
func TestAnAdvanceWhoseIDLandedFirstMakesNoSecondStep(t *testing.T) {
	t.Parallel()
	r, first := rigWithCompetingAdvance(t, "B")

	if got, err := r.object.Advance(t.Context(), "B"); err != nil || got != 5 {
		t.Fatalf("Advance(B) on {4, A}, with {5, B} landing before its update = %d, %v; want 5", got, err)
	}
	checkUpload(t, r.server.Requests(), strconv.FormatInt(first, 10), http.StatusPreconditionFailed)
	if n := len(r.server.Versions(testBucket, testName)); n != 2 {
		t.Errorf("stored %d versions, want only the initial object and the competing advance", n)
	}
	if raw, _ := r.stored(t); !bytes.Equal(raw, encode(t, moving(5, "B"))) {
		t.Fatalf("the object holds %s, want the other advance's {5, B, moving, null, null}", raw)
	}
}
