//go:build testhooks

package issues_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

func rawStepRecords(t *testing.T, handler http.Handler, issue string) map[string]map[string]json.RawMessage {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue+"/steps", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read the steps of %s: status=%d body=%s, want 200", issue, response.Code, response.Body.String())
	}
	var read struct {
		Tasks []struct {
			Steps []map[string]json.RawMessage `json:"steps"`
		} `json:"tasks"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &read); err != nil {
		t.Fatalf("decode the steps of %s: %v (%s)", issue, err, response.Body.String())
	}
	records := map[string]map[string]json.RawMessage{}
	for _, task := range read.Tasks {
		for _, record := range task.Steps {
			var id string
			if err := json.Unmarshal(record["id"], &id); err != nil {
				t.Fatalf("decode the id of a step of %s: %v (%s)", issue, err, response.Body.String())
			}
			records[id] = record
		}
	}
	return records
}

func TestAStepRecordHoldsItsSetModelAndAnswers(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := testserver.CreateTestIssue(t, handler, "ACME", "A step record's models")
	daemon := apitest.DaemonSessionOf("ACME")

	type written struct {
		name string
		end  map[string]any
		want map[string]string
	}
	records := []written{
		{"record 1, which names its last model alone", map[string]any{"model": apitest.ModelX, "session": "ses_record_one"},
			map[string]string{"set_model": `""`, "answers": `null`, "model": `"` + apitest.ModelX + `"`, "profile": `null`}},
		{"record 2, which still runs", nil,
			map[string]string{"set_model": `""`, "answers": `null`, "ended_at": `null`, "result": `""`, "profile": `null`}},
		{"record 3, which does not know its counts", map[string]any{"set_model": apitest.ModelA, "profile": "rebuilt"},
			map[string]string{"set_model": `"` + apitest.ModelA + `"`, "answers": `null`, "profile": `"rebuilt"`}},
		{"record 4, which A and B answered", map[string]any{"set_model": apitest.ModelA, "model": apitest.ModelB,
			"answers": []map[string]any{apitest.ModelCalls(apitest.ModelA, 41), apitest.ModelCalls(apitest.ModelB, 3)}},
			map[string]string{"set_model": `"` + apitest.ModelA + `"`, "model": `"` + apitest.ModelB + `"`,
				"answers": `[{"model":"` + apitest.ModelA + `","calls":41},{"model":"` + apitest.ModelB + `","calls":3}]`, "profile": `null`}},
		{"record 5, which made no call", map[string]any{"set_model": apitest.ModelA, "answers": []map[string]any{}, "profile": "legacy"},
			map[string]string{"set_model": `"` + apitest.ModelA + `"`, "answers": `[]`, "profile": `"legacy"`}},
	}
	ids := make([]string, len(records))
	for index, record := range records {
		ids[index] = uuid.NewString()
		started := apitest.StepStart.Add(time.Duration(index) * time.Hour)
		identity := apitest.StepIdentity(daemon)
		apitest.PutStepOK(t, handler, issue, ids[index], apitest.WithFields(identity, map[string]any{"agent": apitest.ModelsAgent, "started_at": started}))
		if record.end != nil {
			end := apitest.WithFields(identity, map[string]any{"result": "passed", "ended_at": started.Add(25 * time.Minute)})
			apitest.PutStepOK(t, handler, issue, ids[index], apitest.WithFields(end, record.end))
		}
	}

	read := rawStepRecords(t, handler, issue)
	if len(read) != len(records) {
		t.Fatalf("the read of %s lists %d records, want %d", issue, len(read), len(records))
	}
	for index, record := range records {
		held, listed := read[ids[index]]
		if !listed {
			t.Fatalf("the read of %s does not list %s, %s", issue, record.name, ids[index])
		}
		for member, want := range record.want {
			got, carried := held[member]
			if !carried {
				t.Errorf("%s carries no %s, want %s", record.name, member, want)
				continue
			}
			if string(got) != want {
				t.Errorf("%s carries %s %s, want %s", record.name, member, got, want)
			}
		}
	}
}

func TestAStepWriteRefusesAnswersOutsideTheirRules(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := testserver.CreateTestIssue(t, handler, "ACME", "A step record's answers")
	end := apitest.WithFields(apitest.StepIdentity(apitest.DaemonSessionOf("ACME")), map[string]any{
		"agent": apitest.ModelsAgent, "result": "passed", "ended_at": apitest.StepEnd, "model": apitest.ModelA, "set_model": apitest.ModelA,
	})
	seventeen := make([]map[string]any, 17)
	for index := range seventeen {
		seventeen[index] = apitest.ModelCalls(fmt.Sprintf("anthropic/model-%d", index+1), 1)
	}

	for _, row := range []struct {
		name string
		body map[string]any
	}{
		{"17 entries", apitest.WithFields(end, map[string]any{"answers": seventeen})},
		{"a count of 0", apitest.WithFields(end, map[string]any{"answers": []map[string]any{apitest.ModelCalls("anthropic/y", 2), apitest.ModelCalls("anthropic/x", 0)}})},
		{"a model listed twice", apitest.WithFields(end, map[string]any{"answers": []map[string]any{apitest.ModelCalls("anthropic/x", 1), apitest.ModelCalls("anthropic/x", 2)}})},
		{"a model with a space", apitest.WithFields(end, map[string]any{"answers": []map[string]any{apitest.ModelCalls("a b", 1)}})},
		{"a set model with a space", apitest.WithFields(end, map[string]any{"set_model": "a b", "answers": []map[string]any{}})},
	} {
		t.Run(row.name, func(t *testing.T) {
			id := uuid.NewString()
			apitest.ExpectRefusal(t, row.name, apitest.PutStep(t, handler, issue, id, row.body), http.StatusBadRequest, contracts.StepInputCode)
			if held, listed := rawStepRecords(t, handler, issue)[id]; listed {
				t.Fatalf("the refused write of %s left the record %s, want none", row.name, apitest.AsJSON(t, held))
			}
		})
	}
	if read := rawStepRecords(t, handler, issue); len(read) != 0 {
		t.Fatalf("the refused writes left %d records, want none", len(read))
	}
}
