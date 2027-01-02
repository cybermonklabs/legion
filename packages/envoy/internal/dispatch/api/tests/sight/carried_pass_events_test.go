//go:build testhooks

package sight_test

import (
	"encoding/json"
	"maps"
	"net/url"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestTheEventsOfACarriedPassFollowTheRuleOfTheLists(t *testing.T) {
	t.Parallel()
	results := newHiddenResults(t, testserver.TestServerOptions{})
	results.record(t, results.child, "hidden", hiddenResultRun)
	results.record(t, results.child, "both", shownResultRun)
	ordinary := results.record(t, results.parent, "both", shownResultRun).ID
	seen := results.record(t, results.parent, "both", shownResultRun).ID
	unseen := results.record(t, results.parent, "hidden", hiddenResultRun).ID
	apitest.SeedExec(t, results.Rig.Database, "make two results carried passes", `update check_results set carried_from = commit_sha where id = any($1::uuid[])`, []string{seen, unseen})

	type cutEvent struct {
		plantedEvent
		cut map[string]any
	}
	var rows []cutEvent
	plant := func(kind, name string, payload, cut map[string]any) {
		rows = append(rows, cutEvent{plantedEvent{name: kind + " of " + name, issue: results.parent, kind: kind, payload: payload}, cut})
	}
	for name, id := range map[string]string{"an ordinary result": ordinary, "a carried pass of a seen pass": seen, "a carried pass of an unseen pass": unseen} {
		stays := map[string]any{"result_id": id, "check_issue": results.parent, "check_block_id": "b-" + name}
		with := func(more map[string]any) map[string]any {
			whole := maps.Clone(stays)
			maps.Copy(whole, more)
			return whole
		}
		recorded := with(map[string]any{"issue": results.parent, "verdict": "pass", "role": "tester", "commit_sha": apitest.FormerA})
		retracted := with(map[string]any{"issue": results.parent, "commit_sha": apitest.FormerA, "reason": "It ran on the wrong host."})
		superseded := map[string]any{"result_id": ordinary, "supersedes": id, "check_block_id": "b-" + name}
		explained := maps.Clone(superseded)
		explained["role"] = "tester"
		state := map[string]any{"issue": results.parent, "state": "yes", "roles": []any{"tester"}, "results": []any{id}}
		unproven := map[string]any{"issue": results.parent, "state": "yes", "roles": []any{}, "results": []any{}}
		if id != unseen {
			stays, superseded, unproven = nil, nil, nil
		}
		plant("result.recorded", name, recorded, stays)
		plant("result.retracted", name, retracted, stays)
		plant(model.ResultSuperseded.Type(), name, explained, superseded)
		plant(model.CheckStateChangedEventType, name, state, unproven)
	}
	planted := make([]plantedEvent, len(rows))
	for index := range rows {
		planted[index] = rows[index].plantedEvent
	}
	plantEvents(t, results.SightFixture, planted)
	apitest.SeedExec(t, results.Rig.Database, "count the planted events", `update issues set last_seq = 2000 where key = $1`, results.parent)

	text := func(value any) string {
		encoded, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return string(encoded)
	}
	lists := "/issues/" + results.parent + "/events?after=999"
	past := "/api/v1" + lists + "&as_of=" + url.QueryEscape(time.Now().UTC().Format(time.RFC3339Nano))
	requireEvents := func(reader eventReader, path string, whole bool) {
		t.Helper()
		_, got := eventRows(t, results.SightFixture, path, reader)
		for index, event := range planted {
			want := event.payload
			if !whole && rows[index].cut != nil {
				want = rows[index].cut
			}
			var row struct {
				Payload map[string]any `json:"payload"`
			}
			if err := json.Unmarshal([]byte(got[event.id]), &row); err != nil {
				t.Errorf("%s as %s does not hold %s: %v", path, reader.name, event.name, err)
			} else if text(row.Payload) != text(want) {
				t.Errorf("%s as %s gives %s as\n%s\nwant\n%s", path, reader.name, event.name, text(row.Payload), text(want))
			}
		}
	}
	outsider := personReader(t, apitest.SightOutsider)
	for _, path := range []string{"/api/v1" + lists, "/api/v2" + lists, past} {
		requireEvents(personReader(t, apitest.SightControl), path, true)
		requireEvents(outsider, path, false)
		requireEvents(agentReader(t, results.SightFixture, apitest.SightSeen), path, false)
	}
	results.HiddenNoLonger(t)
	requireEvents(outsider, past, true)
}
