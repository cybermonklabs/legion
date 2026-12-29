package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
)

const (
	modelA = "anthropic/claude-opus-5-5"
	modelB = "anthropic/claude-opus-5"
	modelX = "anthropic/claude-sonnet-4-5"
)

const modelsAgent = "legion-acme-acme-1-implementer"

func modelCalls(model string, calls int) map[string]any {
	return map[string]any{"model": model, "calls": calls}
}

func rawStepRecords(t *testing.T, handler http.Handler, issue string) map[string]map[string]json.RawMessage {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue+"/steps", nil, "alice")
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
	handler := newTestHandler(t)
	issue := createTestIssue(t, handler, "ACME", "A step record's models")
	daemon := daemonSessionOf("ACME")

	type written struct {
		name string
		end  map[string]any
		want map[string]string
	}
	records := []written{
		{"record 1, which names its last model alone", map[string]any{"model": modelX, "session": "ses_record_one"},
			map[string]string{"set_model": `""`, "answers": `null`, "model": `"` + modelX + `"`, "profile": `null`}},
		{"record 2, which still runs", nil,
			map[string]string{"set_model": `""`, "answers": `null`, "ended_at": `null`, "result": `""`, "profile": `null`}},
		{"record 3, which does not know its counts", map[string]any{"set_model": modelA, "profile": "rebuilt"},
			map[string]string{"set_model": `"` + modelA + `"`, "answers": `null`, "profile": `"rebuilt"`}},
		{"record 4, which A and B answered", map[string]any{"set_model": modelA, "model": modelB,
			"answers": []map[string]any{modelCalls(modelA, 41), modelCalls(modelB, 3)}},
			map[string]string{"set_model": `"` + modelA + `"`, "model": `"` + modelB + `"`,
				"answers": `[{"model":"` + modelA + `","calls":41},{"model":"` + modelB + `","calls":3}]`, "profile": `null`}},
		{"record 5, which made no call", map[string]any{"set_model": modelA, "answers": []map[string]any{}, "profile": "legacy"},
			map[string]string{"set_model": `"` + modelA + `"`, "answers": `[]`, "profile": `"legacy"`}},
	}
	ids := make([]string, len(records))
	for index, record := range records {
		ids[index] = uuid.NewString()
		started := stepStart.Add(time.Duration(index) * time.Hour)
		identity := stepIdentity(daemon)
		putStepOK(t, handler, issue, ids[index], withFields(identity, map[string]any{"agent": modelsAgent, "started_at": started}))
		if record.end != nil {
			end := withFields(identity, map[string]any{"result": "passed", "ended_at": started.Add(25 * time.Minute)})
			putStepOK(t, handler, issue, ids[index], withFields(end, record.end))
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
	handler := newTestHandler(t)
	issue := createTestIssue(t, handler, "ACME", "A step record's answers")
	end := withFields(stepIdentity(daemonSessionOf("ACME")), map[string]any{
		"agent": modelsAgent, "result": "passed", "ended_at": stepEnd, "model": modelA, "set_model": modelA,
	})
	seventeen := make([]map[string]any, 17)
	for index := range seventeen {
		seventeen[index] = modelCalls(fmt.Sprintf("anthropic/model-%d", index+1), 1)
	}

	for _, row := range []struct {
		name string
		body map[string]any
	}{
		{"17 entries", withFields(end, map[string]any{"answers": seventeen})},
		{"a count of 0", withFields(end, map[string]any{"answers": []map[string]any{modelCalls("anthropic/y", 2), modelCalls("anthropic/x", 0)}})},
		{"a model listed twice", withFields(end, map[string]any{"answers": []map[string]any{modelCalls("anthropic/x", 1), modelCalls("anthropic/x", 2)}})},
		{"a model with a space", withFields(end, map[string]any{"answers": []map[string]any{modelCalls("a b", 1)}})},
		{"a set model with a space", withFields(end, map[string]any{"set_model": "a b", "answers": []map[string]any{}})},
	} {
		t.Run(row.name, func(t *testing.T) {
			id := uuid.NewString()
			expectRefusal(t, row.name, putStep(t, handler, issue, id, row.body), http.StatusBadRequest, contracts.StepInputCode)
			if held, listed := rawStepRecords(t, handler, issue)[id]; listed {
				t.Fatalf("the refused write of %s left the record %s, want none", row.name, asJSON(t, held))
			}
		})
	}
	if read := rawStepRecords(t, handler, issue); len(read) != 0 {
		t.Fatalf("the refused writes left %d records, want none", len(read))
	}
}
