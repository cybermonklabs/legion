//go:build testhooks

package sight_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func TestTheRepeatOfARecordedCarryFollowsTheSightOfItsReader(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"v1", "v2"} {
		route := "POST /api/" + version + "/issues/{key}/result-carries"
		for pool, handlerOf := range map[string]func(t *testing.T, results *hiddenResults) http.Handler{
			"on the system pool": func(_ *testing.T, results *hiddenResults) http.Handler { return results.Rig.Handler },
			"on a request pool":  func(t *testing.T, results *hiddenResults) http.Handler { return results.onRequests(t, route) },
		} {
			t.Run(version+" "+pool, func(t *testing.T) {
				t.Parallel()
				results := newHiddenResults(t, testserver.TestServerOptions{})
				results.record(t, results.child, "hidden", hiddenResultRun)
				results.record(t, results.child, "both", shownResultRun)
				results.record(t, results.parent, "both", shownResultRun)
				apitest.WriteHeadOf(t, results.Rig.Database, hiddenResultsRepo, 7, results.parent, apitest.PushOf(apitest.FormerA, apitest.FormerB, 10))
				results.HiddenNoLonger(t)
				handler := handlerOf(t, results)
				carry := func(check, key string) *httptest.ResponseRecorder {
					return apitest.KeyedRequest(t, handler, http.MethodPost, "/api/"+version+"/issues/"+results.parent+"/result-carries",
						map[string]any{"check": check, "commit": apitest.FormerB, "carried_from": apitest.FormerA, "reason": "The push changes a comment alone."},
						apitest.SightOutsider, key)
				}
				first, keys := map[string]*httptest.ResponseRecorder{}, map[string]string{"both": uuid.NewString(), "hidden": uuid.NewString()}
				for check, key := range keys {
					first[check] = carry(check, key)
					apitest.RequireTaken(t, "carry the pass of "+check, first[check], http.StatusCreated)
					apitest.RequireAnswerAgain(t, "the repeat of the carry of "+check+" while its earlier pass is seen", first[check], carry(check, key))
				}
				apitest.SeedExec(t, results.Rig.Database, "make HIDDEN private again", `update projects set visibility = 'private' where key = $1`, apitest.SightHidden)
				apitest.RequireAnswerAgain(t, "the repeat of a carry whose words an earlier pass that the caller sees has", first["both"], carry("both", keys["both"]))
				repeat := carry("hidden", keys["hidden"])
				apitest.RequireRefused(t, repeat, http.StatusCreated, "ANSWER_NOT_KEPT")
				results.hides(t, "the repeat of a carry whose words the caller sees nowhere", repeat)
			})
		}
	}
}
