//go:build testhooks

package roundtrips_test

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/documents"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

//nolint:paralleltest // the round-trip tests append to one ROUND_TRIP_REPORT file.
func TestTheAnswersAboutAnArtifactComeInOneStatement(t *testing.T) {
	table, counts := roundTripTable(t, false), map[string]readCounts{}
	for _, n := range []int{1, 20} {
		t.Run(fmt.Sprintf("n=%d", n), func(t *testing.T) {
			database := storetest.Open(t)
			seed, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Store: database, Settle: time.Hour})
			issue := apitest.CreateInteractionIssue(t, seed, "RGIVEN", "Reviews of one artifact", "Scale fixture.")
			for range n {
				apitest.ReviewDocument(t, seed, issue.PrimaryArtifactID, "bob", "approved", "")
			}
			testserver.AwaitBackgroundWrites(t, served)
			names, descriptions := testserver.RoundTripStatementNames(t, asof.Cut{})
			names[documents.NewestArtifactAnswersStatementForTest] = "documents.artifactAnswersStatement"
			row := roundTripRoute{http.MethodGet, "/api/v2/answers", "sort=-event_seq&artifact=" + issue.PrimaryArtifactID, []apitest.ReadStage{{"documents.artifactAnswersStatement"}}}
			stages, status, code := row.expected("present")
			rig := testserver.NewReadWireRig(t, database, 2, testserver.TestServerOptions{Register: apptest.RegisterModules})
			first, second := rig.Acquire(t), rig.Acquire(t)
			first.Release()
			second.Release()
			runRoundTripRead(t, rig, table, row, "GET /api/v2/answers?artifact=", apitest.SightGateStages, stages, status, code, row.Target(threadCorpus{}), n, "present", names, descriptions, counts)
		})
	}
}
