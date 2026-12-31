//go:build testhooks

package issuestate_test

import (
	"context"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A read follows every merge of an issue into one integration branch through the one set of that
// branch's landings it read: a landing stored while the read asks whether the branch's landing
// holds the first merge reaches no later merge, so an after_merge pass at that landing's merge
// does not stand, in the default read, the brief read and a status change's dry run.
func TestAReadFollowsEveryMergeIntoABranchThroughOneReadOfItsLandings(t *testing.T) {
	t.Parallel()
	const (
		integration = "integration/work"
		headY       = "c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1"
		mergeY      = "c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2"
		headX       = "c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3"
		mergeX      = "c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4"
		landingHead = "c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5"
		landed      = "c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6"
		later       = "c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7"
	)
	var armed atomic.Bool
	var database *store.Store
	rig := closeCompareRig(t, map[string]bool{apitest.CloseCheckRepo: true}, func(base, head string) (int, string) {
		if base == landingHead && head == mergeX && armed.CompareAndSwap(true, false) {
			if _, err := database.Pool.Exec(context.Background(), `
				insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, event_at, checked_at,
					merged_at, merge_commit_sha, attribution_rule)
				values ($1, 81, $2, $3, 'main', 'merged', now(), now(), $4, $5, $6)
			`, apitest.CloseCheckRepo, mergeY, integration, time.Date(2026, time.November, 20, 12, 0, 0, 0, time.UTC),
				later, delivery.AttributionRuleVersion); err != nil {
				t.Errorf("store a landing of %s whose head is %s: %v", integration, mergeY, err)
			}
		}
		return http.StatusOK, "diverged"
	})
	database = rig.database
	rig.open(t, "Two merges into an integration branch whose one landing holds neither", apitest.CiCheckBlock("k9", `when="after_merge"`))
	apitest.WriteKnownMergeOnBase(t, database, apitest.CloseCheckRepo, 70, headY, rig.issue, integration, mergeY)
	apitest.WriteKnownMergeOnBase(t, database, apitest.CloseCheckRepo, 71, headX, rig.issue, integration, mergeX)
	apitest.WriteKnownBranchLanding(t, database, 80, integration, "main", landingHead, landed)
	apitest.WriteBranchAnswer(t, database, apitest.CloseCheckRepo, "main", later, true)
	closeCheckRefuseWrites(t, database, "commit_holds", "true")
	testserver.RecordAfterMerge(t, rig.handler, rig.issue, "k9", "tester", "pass", later)

	notMerged := func(t *testing.T, read apitest.IssueResults) {
		t.Helper()
		if stands := apitest.CheckOf(t, read, "k9").PassStands; stands.Answer != model.PassStandsNo || stands.Reason != "no_result" {
			t.Errorf("k9 stands %+v, want no (no_result): the read follows %s through the landings it read for %s", stands, mergeY, mergeX)
		}
	}
	for _, read := range []struct {
		name string
		read func(t *testing.T)
	}{
		{"the default read", func(t *testing.T) { notMerged(t, apitest.ReadResults(t, rig.handler, rig.issue)) }},
		{"the brief read", func(t *testing.T) {
			response := apitest.DispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/issues/"+rig.issue+"/results?results=standing", nil, "alice")
			apitest.RequireTaken(t, "the brief read", response, http.StatusOK)
			notMerged(t, apitest.DecodeBody[apitest.IssueResults](t, response))
		}},
		{"a status change's dry run", func(t *testing.T) {
			answer := apitest.DispatchRequest(t, rig.handler, http.MethodPost, apitest.LegionStatusChangePath(rig.issue),
				map[string]any{"status": "done", "dry_run": true}, "alice")
			apitest.CloseCheckRefusal(t, answer, http.StatusConflict, apitest.CloseCheckNotPassing, "k9 (no, no_result)")
		}},
	} {
		apitest.SeedExec(t, database, "forget the landing the last read saw stored", `
			delete from pull_request_heads where repo = $1 and number = 81
		`, apitest.CloseCheckRepo)
		armed.Store(true)
		t.Run(read.name, read.read)
		if armed.Load() {
			t.Errorf("%s never asked whether %s's landing holds %s", read.name, integration, mergeX)
		}
	}
}
