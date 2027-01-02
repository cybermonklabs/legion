//go:build testhooks

package search_test

import (
	"net/url"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func TestZZAVectorOfZeros(t *testing.T) {
	for _, arms := range []core.MeaningVectorArms{core.MeaningVectorArmsOn, core.MeaningVectorArmsAll} {
		for _, late := range []bool{false, true} {
			for _, zeros := range []bool{false, true} {
				w := &armsWorld{vectorArmWorld: buildVectorArmWorld(t, "PZER", testserver.TestServerOptions{ForceMeaningVectorWalk: true, MeaningVectorArms: arms})}
				w.served.MeaningArmsAcquire = armsAcquireForTest
				graphs(t, w.database)
				w.prewarm(t, "PZER")
				embedder := newGatedQueryEmbedder("varnish", nil)
				if zeros {
					vector := make([]float32, 1536)
					vector[1100] = 1
					embedder.Vectors["varnish"] = vector
				}
				api.ServerDepsForTest(w.served).Embedder = embedder
				if late {
					time.AfterFunc(400*time.Millisecond, func() { close(embedder.gate) })
				} else {
					close(embedder.gate)
				}
				response := apitest.ServeSearch(w.handler, apitest.SearchAs(armsTarget("/api/v1/search/results", url.Values{"q": {"varnish"}, "project": {"PZER"}}), "alice", ""))
				api.ServerDetachedForTest(w.served).Wait()
				t.Logf("ZERO arms %v, late %t, zeros %t: %d %.160s", arms, late, zeros, response.Code, response.Body.String())
			}
		}
	}
}
