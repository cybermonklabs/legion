//go:build testhooks

package rest_test

import (
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func pooledDocumentHandler(t *testing.T, maxConns int32, settle time.Duration) (http.Handler, *docs.Service) {
	handler, service, _ := testserver.PooledDocumentHandlerWith(t, maxConns, docs.Deps{Settle: settle}, nil)
	return handler, service
}

// If this test fails because it is brittle, delete it.
func TestConditionalEditFloodDoesNotStarveSmallPool(t *testing.T) {
	t.Parallel()
	handler, _ := pooledDocumentHandler(t, 2, time.Hour)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Conditional flood", "alpha")
	for round := range 40 {
		read := apitest.ReadDocumentPrecondition(t, handler, issue.PrimaryArtifactID)
		var group sync.WaitGroup
		for index := range 6 {
			group.Add(1)
			go func(index int) {
				defer group.Done()
				body := map[string]any{
					"ops": []map[string]string{{
						"op":       "insert",
						"markdown": fmt.Sprintf("r%d-%d", round, index),
						"after":    "end",
					}},
					"precondition": map[string]string{"document": read.Token},
				}
				apitest.DispatchRequest(t, handler, http.MethodPost,
					"/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", body, "alice")
			}(index)
		}
		finished := make(chan struct{})
		go func() {
			group.Wait()
			close(finished)
		}()
		testwait.Receive(t, fmt.Sprintf("round %d's conditional edit flood to return (a wedged pool never returns it)", round), finished)
	}
}

// If this test fails because it is brittle, delete it.
func TestConcurrentConditionalAndUnconditionalEditsDoNotWedge(t *testing.T) {
	t.Parallel()
	handler, _ := pooledDocumentHandler(t, 8, time.Hour)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Mixed concurrency", "alpha")
	for round := range 40 {
		read := apitest.ReadDocumentPrecondition(t, handler, issue.PrimaryArtifactID)
		var group sync.WaitGroup
		for index := range 6 {
			group.Add(1)
			go func(index int) {
				defer group.Done()
				body := map[string]any{
					"ops": []map[string]string{{
						"op":       "insert",
						"markdown": fmt.Sprintf("mixed-%d-%d", round, index),
						"after":    "end",
					}},
				}
				if index%2 == 0 {
					body["precondition"] = map[string]string{"document": read.Token}
				}
				apitest.DispatchRequest(t, handler, http.MethodPost,
					"/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", body, "alice")
			}(index)
		}
		finished := make(chan struct{})
		go func() {
			group.Wait()
			close(finished)
		}()
		testwait.Receive(t, fmt.Sprintf("round %d's concurrent conditional and unconditional edits to return (a wedged pool never returns them)", round), finished)
	}
}
