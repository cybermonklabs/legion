//go:build testhooks

package going_test

import (
	"bytes"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

// The transaction of an approved change holds a connection and a lock, so its body waits for nobody.
func TestAnApprovedChangeWithALargeBodyTakesNoRoom(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original ferry work")
	path := w.ApproveClose(t, issue)

	bodies := api.ServerLargeBodiesForTest(w.Server)
	leave, err := bodies.Enter(t.Context(), core.LargeBodyRoom)
	if err != nil {
		t.Fatal(err)
	}
	defer leave()
	bodies.Wait = time.Millisecond
	writes := api.ServerGoingWritesForTest(w.Server)
	canonical, padded := *writes, 0
	pad := http.NewServeMux()
	pad.HandleFunc("/", func(answer http.ResponseWriter, r *http.Request) {
		if r.Body != nil && r.Body != http.NoBody {
			padded++
			r.Body = io.NopCloser(io.MultiReader(r.Body, bytes.NewReader(bytes.Repeat([]byte(" "), core.LargeBodyBytes))))
			r.ContentLength += core.LargeBodyBytes
		}
		canonical.ServeHTTP(answer, r)
	})
	*writes = pad

	w.PlannerCarriesOut(t, 0)
	w.RequireClosedOnce(t, path, issue)
	if padded != 1 {
		t.Errorf("the change sent %d bodies, want one", padded)
	}
	if kept := bodies.Kept(); kept != 0 {
		t.Errorf("%d bytes are kept after the change, want none", kept)
	}
}
