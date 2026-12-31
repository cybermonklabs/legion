package legion

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/santhosh-tekuri/jsonschema/v6/kind"

	"github.com/cybermonklabs/legion/packages/envoy/contractshape"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/testcheckout"
)

var daemonStateSchemaNames = []string{"state", "observed-state", "state-message"}

var daemonStateChangeFieldsNotRead = []string{"old", "step"}

var daemonStateRankFieldsNotRead = []string{"revision"}

func daemonStateSchemaPath(t testing.TB, name string) string {
	t.Helper()
	return filepath.Join(testcheckout.RepositoryRoot(t), "packages/contracts/schemas/daemon-state", name+".schema.json")
}

func TestDaemonStateSchemasMatchProducer(t *testing.T) {
	committed := make(map[string][]byte, len(daemonStateSchemaNames))
	for _, name := range daemonStateSchemaNames {
		body, err := os.ReadFile(daemonStateSchemaPath(t, name))
		if err != nil {
			t.Fatalf("%s.schema.json: read the producer contract: %v", name, err)
		}
		committed[name] = body
	}
	binary := cmdtest.BuildCommand(t, cmdtest.Command{
		Name:   "legion-state-contract",
		Dir:    filepath.Join(testcheckout.RepositoryRoot(t), "packages/daemon"),
		Target: "./cmd/legion-state-contract",
	})
	out := t.TempDir()
	command := exec.CommandContext(t.Context(), binary, "--out", out)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("export the producer contract: %v\n%s", err, output)
	}
	for _, name := range daemonStateSchemaNames {
		generated, err := os.ReadFile(filepath.Join(out, name+".schema.json"))
		if err != nil {
			t.Fatalf("%s.schema.json: read the exported contract: %v", name, err)
		}
		if bytes.Equal(committed[name], generated) {
			continue
		}
		want, got := daemonContractJSON(t, generated), daemonContractJSON(t, committed[name])
		if differences := daemonContractDifferences("", want, got); len(differences) != 0 {
			for _, difference := range differences {
				t.Errorf("%s.schema.json%s", name, difference)
			}
		} else {
			t.Errorf("%s.schema.json/: producer schema bytes differ", name)
		}
	}
}

func daemonContractJSON(t testing.TB, body []byte) any {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		t.Fatalf("read contract JSON: %v", err)
	}
	return value
}

func daemonContractPointer(path, key string) string {
	return path + "/" + strings.ReplaceAll(strings.ReplaceAll(key, "~", "~0"), "/", "~1")
}

func daemonContractDifferences(path string, want, got any) []string {
	if reflect.DeepEqual(want, got) {
		return nil
	}
	switch expected := want.(type) {
	case map[string]any:
		if actual, ok := got.(map[string]any); ok {
			var differences []string
			for _, key := range slices.Sorted(maps.Keys(expected)) {
				child := daemonContractPointer(path, key)
				if value, present := actual[key]; present {
					differences = append(differences, daemonContractDifferences(child, expected[key], value)...)
				} else {
					differences = append(differences, child+": missing producer field")
				}
			}
			for _, key := range slices.Sorted(maps.Keys(actual)) {
				if _, present := expected[key]; !present {
					differences = append(differences, daemonContractPointer(path, key)+": unexpected field")
				}
			}
			return differences
		}
	case []any:
		if actual, ok := got.([]any); ok {
			var differences []string
			for index := range min(len(expected), len(actual)) {
				differences = append(differences, daemonContractDifferences(daemonContractPointer(path, strconv.Itoa(index)), expected[index], actual[index])...)
			}
			if len(expected) != len(actual) {
				differences = append(differences, fmt.Sprintf("%s: got %d elements, want %d", path, len(actual), len(expected)))
			}
			return differences
		}
	}
	return []string{fmt.Sprintf("%s: got %v (%T), want %v (%T)", path, got, got, want, want)}
}

func daemonContractSchema(t testing.TB, name string) *jsonschema.Schema {
	t.Helper()
	compiler := jsonschema.NewCompiler()
	for _, artifact := range daemonStateSchemaNames {
		path := daemonStateSchemaPath(t, artifact)
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("%s.schema.json: read the producer contract: %v", artifact, err)
		}
		document, err := jsonschema.UnmarshalJSON(bytes.NewReader(body))
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		if err := compiler.AddResource(path, document); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
	}
	schema, err := compiler.Compile(daemonStateSchemaPath(t, name))
	if err != nil {
		t.Fatalf("%s.schema.json: compile the producer contract: %v", name, err)
	}
	return schema
}

func daemonContractValidate(schema *jsonschema.Schema, fixture string, body []byte) error {
	value, err := jsonschema.UnmarshalJSON(bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("%s/: %w", fixture, err)
	}
	if err := schema.Validate(value); err != nil {
		var validation *jsonschema.ValidationError
		if !errors.As(err, &validation) {
			return fmt.Errorf("%s/: %w", fixture, err)
		}
		var problems []string
		var visit func(*jsonschema.ValidationError)
		visit = func(problem *jsonschema.ValidationError) {
			path := ""
			for _, token := range problem.InstanceLocation {
				path = daemonContractPointer(path, token)
			}
			switch detail := problem.ErrorKind.(type) {
			case *kind.AdditionalProperties:
				for _, property := range detail.Properties {
					problems = append(problems, fixture+daemonContractPointer(path, property)+": unexpected frozen member")
				}
			case *kind.Required:
				for _, property := range detail.Missing {
					problems = append(problems, fixture+daemonContractPointer(path, property)+": missing producer field")
				}
			default:
				if len(problem.Causes) == 0 {
					problems = append(problems, fixture+path+": "+problem.Error())
				}
			}
			for _, cause := range problem.Causes {
				visit(cause)
			}
		}
		visit(validation)
		return errors.New(strings.Join(problems, "\n"))
	}
	return nil
}

func daemonContractFixture(t testing.TB, name string) []byte {
	t.Helper()
	body, err := os.ReadFile(filepath.Join(testcheckout.RepositoryRoot(t), "packages/contracts/fixtures/daemon-api", name))
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func daemonContractEncode(t testing.TB, value any) json.RawMessage {
	t.Helper()
	body, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func daemonContractObject(t testing.TB, body []byte) map[string]json.RawMessage {
	t.Helper()
	var value map[string]json.RawMessage
	if err := json.Unmarshal(body, &value); err != nil {
		t.Fatal(err)
	}
	return value
}

func daemonContractSelected(t testing.TB, fixture, path string, source map[string]json.RawMessage, values map[string]any) []string {
	t.Helper()
	var differences []string
	for _, key := range slices.Sorted(maps.Keys(values)) {
		want, present := source[key]
		if !present {
			continue
		}
		got := daemonContractEncode(t, values[key])
		wantShape, gotShape := contractshape.Shape(want, nil), contractshape.Shape(got, nil)
		for pair := range wantShape {
			if !gotShape[pair] {
				differences = append(differences, fmt.Sprintf("%s%s: lost %s", fixture, daemonContractPointer(path, key), pair))
			}
		}
		for _, difference := range daemonContractDifferences(daemonContractPointer(path, key), daemonContractJSON(t, want), daemonContractJSON(t, got)) {
			differences = append(differences, fixture+difference)
		}
	}
	return differences
}

func daemonContractAdmission(t testing.TB, fixture, path string, raw []byte, admission *Admission) []string {
	t.Helper()
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		if admission != nil {
			return []string{fixture + path + ": null admission became an object"}
		}
		return nil
	}
	if admission == nil {
		return []string{fixture + path + ": admission was lost"}
	}
	source := daemonContractObject(t, raw)
	if body, present := source["rank"]; present && !bytes.Equal(bytes.TrimSpace(body), []byte("null")) {
		rank := daemonContractObject(t, body)
		for _, field := range daemonStateRankFieldsNotRead {
			delete(rank, field)
		}
		source["rank"] = daemonContractEncode(t, rank)
	}
	differences := daemonContractSelected(t, fixture, path, source, map[string]any{
		"cap": admission.Cap, "p0Holders": admission.P0Holders, "active": admission.Active,
		"waiting": admission.Waiting, "trees": admission.Trees, "rank": admission.Rank,
	})
	for _, field := range []string{"blocked", "held"} {
		body, present := source[field]
		if !present {
			continue
		}
		var entries []json.RawMessage
		if err := json.Unmarshal(body, &entries); err != nil {
			t.Fatal(err)
		}
		count := len(admission.Blocked)
		if field == "held" {
			count = len(admission.Held)
		}
		if len(entries) != count {
			differences = append(differences, fixture+path+"/"+field+": entry count changed")
			continue
		}
		for index, entry := range entries {
			var values map[string]any
			if field == "blocked" {
				values = map[string]any{"issue": admission.Blocked[index].Issue, "blockedBy": admission.Blocked[index].BlockedBy}
			} else {
				values = map[string]any{"issue": admission.Held[index].Issue, "reason": admission.Held[index].Reason}
			}
			differences = append(differences, daemonContractSelected(t, fixture, fmt.Sprintf("%s/%s/%d", path, field, index), daemonContractObject(t, entry), values)...)
		}
	}
	return differences
}

func daemonContractWait(t testing.TB, fixture, path string, raw []byte) []string {
	t.Helper()
	if trimmed := bytes.TrimSpace(raw); len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	wait, read := ParseWait(raw)
	if !read {
		return []string{fixture + path + ": the board and the stored facts do not read the wait"}
	}
	var answer WaitAnswer
	if err := json.Unmarshal(raw, &answer); err != nil {
		return []string{fixture + path + ": the metrics do not read the answer: " + err.Error()}
	}
	var detail WaitDetail
	if err := json.Unmarshal(raw, &detail); err != nil {
		return []string{fixture + path + ": the issue read does not read the wait: " + err.Error()}
	}
	detailAlone := []string{"answeredBy", "artifactId", "ask", "gateVersion"}
	var differences []string
	for _, reader := range []struct {
		name   string
		read   any
		leaves []string
	}{
		{"the board", wait, detailAlone},
		{"the metrics", answer, append([]string{"kind", "since"}, detailAlone...)},
		{"the issue read", detail, nil},
	} {
		selected := daemonContractObject(t, raw)
		for _, field := range reader.leaves {
			delete(selected, field)
		}
		for _, difference := range daemonContractDifferences(path, daemonContractJSON(t, daemonContractEncode(t, selected)), daemonContractJSON(t, daemonContractEncode(t, reader.read))) {
			differences = append(differences, reader.name+": "+fixture+difference)
		}
	}
	return differences
}

func daemonContractSnapshot(t testing.TB, fixture string, body []byte, state State) []string {
	t.Helper()
	source := daemonContractObject(t, body)
	var differences []string
	if state.Daemon == nil {
		differences = append(differences, fixture+"/daemon: daemon was lost")
	} else {
		differences = append(differences, daemonContractSelected(t, fixture, "/daemon", daemonContractObject(t, source["daemon"]), map[string]any{
			"project": state.Daemon.Project, "schemaVersion": state.Daemon.SchemaVersion,
			"stateSeq": state.Daemon.StateSeq, "stateId": state.Daemon.StateID, "stateRun": state.Daemon.StateRun,
		})...)
	}
	differences = append(differences, daemonContractSelected(t, fixture, "", source, map[string]any{"settings": state.Settings})...)
	differences = append(differences, daemonContractAdmission(t, fixture, "/admission", source["admission"], state.Admission)...)
	issues := daemonContractObject(t, source["issues"])
	if len(issues) != len(state.Issues) {
		differences = append(differences, fixture+"/issues: issue count changed")
	}
	for _, key := range slices.Sorted(maps.Keys(issues)) {
		raw := daemonContractObject(t, issues[key])
		issue := state.Issues[key]
		path := daemonContractPointer("/issues", key)
		differences = append(differences, daemonContractSelected(t, fixture, path, raw, map[string]any{
			"key": issue.Key, "phase": issue.Phase, "generation": issue.Generation,
			"stepRole": issue.StepRole, "tree": issue.Tree, "waitingOn": issue.WaitingOn,
		})...)
		differences = append(differences, daemonContractWait(t, fixture, path+"/waitingOn", raw["waitingOn"])...)
		if slot, present := raw["slot"]; present && !bytes.Equal(slot, []byte("null")) {
			if issue.Slot == nil {
				differences = append(differences, fixture+path+"/slot: slot was lost")
			} else {
				differences = append(differences, daemonContractSelected(t, fixture, path+"/slot", daemonContractObject(t, slot), map[string]any{"index": issue.Slot.Index})...)
			}
		}
		if claim, present := raw["architect"]; present && !bytes.Equal(claim, []byte("null")) {
			if issue.Architect == nil {
				differences = append(differences, fixture+path+"/architect: claim was lost")
			} else {
				differences = append(differences, daemonContractSelected(t, fixture, path+"/architect", daemonContractObject(t, claim), map[string]any{
					"state": issue.Architect.State, "inTurn": issue.Architect.InTurn,
				})...)
			}
		}
		if workers, present := raw["workers"]; present && !bytes.Equal(workers, []byte("null")) {
			for role, worker := range daemonContractObject(t, workers) {
				claim := daemonContractObject(t, daemonContractObject(t, worker)["claim"])
				differences = append(differences, daemonContractSelected(t, fixture, daemonContractPointer(path+"/workers", role)+"/claim", claim, map[string]any{
					"state": issue.Workers[role].Claim.State, "inTurn": issue.Workers[role].Claim.InTurn,
				})...)
			}
		}
	}
	return differences
}

type daemonContractTrace struct {
	Steps []struct {
		Name     string            `json:"name"`
		Messages []json.RawMessage `json:"messages"`
		State    json.RawMessage   `json:"state"`
	} `json:"steps"`
}

func TestDaemonStateDecoderMatchesProducerContract(t *testing.T) {
	full := daemonContractSchema(t, "state")
	observed := daemonContractSchema(t, "observed-state")
	messageSchema := daemonContractSchema(t, "state-message")
	for _, fixture := range []struct {
		name   string
		schema *jsonschema.Schema
	}{
		{"state.json", full}, {"observed-state.json", observed}, {"state-narrowed-repositories.json", full},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			body := daemonContractFixture(t, fixture.name)
			validated := body
			if fixture.name == "state-narrowed-repositories.json" {
				document := daemonContractObject(t, body)
				contract := daemonContractObject(t, document["contract"])
				if contract["caller"] == nil || contract["daemon"] != nil {
					t.Fatal("the narrowed golden must retain caller and scrub only the daemon contract mark")
				}
				contract["daemon"] = json.RawMessage("0")
				document["contract"] = daemonContractEncode(t, contract)
				validated = daemonContractEncode(t, document)
			}
			if err := daemonContractValidate(fixture.schema, fixture.name, validated); err != nil {
				t.Fatal(err)
			}
			state, _, err := New(stateServer(t, string(body)).URL).State(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			for _, problem := range daemonContractSnapshot(t, fixture.name, body, state) {
				t.Error(problem)
			}
			daemonContractObservations(t, fixture.name, body, state)
		})
	}
	var trace daemonContractTrace
	if err := json.Unmarshal(daemonContractFixture(t, "state-events.json"), &trace); err != nil {
		t.Fatal(err)
	}
	if len(trace.Steps) == 0 {
		t.Fatal("state-events.json/steps: producer trace has no steps")
	}
	changes := 0
	for stepIndex, step := range trace.Steps {
		name := fmt.Sprintf("state-events.json/steps/%d", stepIndex)
		if err := daemonContractValidate(full, name+"/state", step.State); err != nil {
			t.Error(err)
		}
		var state State
		if err := json.Unmarshal(step.State, &state); err != nil {
			t.Fatal(err)
		}
		for _, problem := range daemonContractSnapshot(t, name+"/state", step.State, state) {
			t.Error(problem)
		}
		daemonContractObservations(t, name+"/state", step.State, state)
		for messageIndex, envelope := range step.Messages {
			path := fmt.Sprintf("%s/messages/%d/payload", name, messageIndex)
			var transport struct {
				Payload string `json:"payload"`
			}
			if err := json.Unmarshal(envelope, &transport); err != nil {
				t.Fatal(err)
			}
			if err := daemonContractValidate(messageSchema, path, []byte(transport.Payload)); err != nil {
				t.Error(err)
			}
			message, err := decodeStateMessage(nil, envelope)
			if err != nil {
				t.Fatalf("%s: %v", path, err)
			}
			for _, event := range message.Events {
				changes += len(event.Changes)
			}
			for _, problem := range daemonContractMessage(t, path, []byte(transport.Payload), message) {
				t.Error(problem)
			}
		}
	}
	if changes == 0 {
		t.Fatal("state-events.json/: no producer field changes")
	}
	t.Run("live additive members and optional values", daemonContractLive)
}

func daemonContractMessage(t testing.TB, fixture string, body []byte, message stateMessage) []string {
	t.Helper()
	source := daemonContractObject(t, body)
	differences := daemonContractSelected(t, fixture, "", source, map[string]any{
		"project": message.Project, "run": message.Run, "stateId": message.StateID,
		"firstSeq": message.FirstSeq, "seq": message.Seq, "more": message.More,
		"events": message.RawEvents,
	})
	var at string
	if err := json.Unmarshal(source["at"], &at); err != nil {
		t.Fatal(err)
	}
	expectedAt, err := time.Parse(time.RFC3339Nano, at)
	if err != nil || !message.At.Equal(expectedAt) {
		differences = append(differences, fixture+"/at: commit time changed")
	}
	var events []json.RawMessage
	if err := json.Unmarshal(source["events"], &events); err != nil {
		t.Fatal(err)
	}
	if len(events) != len(message.Events) {
		return append(differences, fixture+"/events: event count changed")
	}
	for index, raw := range events {
		path := fmt.Sprintf("/events/%d", index)
		event := message.Events[index]
		object := daemonContractObject(t, raw)
		differences = append(differences, daemonContractSelected(t, fixture, path, object, map[string]any{
			"seq": event.Seq, "kind": event.Kind, "issue": event.Issue,
			"settings": event.Settings, "schemaVersion": event.SchemaVersion,
		})...)
		if admission, present := object["admission"]; present {
			differences = append(differences, daemonContractAdmission(t, fixture, path+"/admission", admission, event.Admission)...)
			if len(event.observations) != 1 {
				differences = append(differences, fixture+path+"/admission: no admission observation")
			} else {
				differences = append(differences, daemonContractAdmissionObservation(t, fixture, path+"/admission", admission, event.observations[0].Value)...)
			}
		}
		if settings, present := object["settings"]; present {
			if len(event.observations) != 1 {
				differences = append(differences, fixture+path+"/settings: no settings observation")
			} else {
				differences = append(differences, daemonContractDifferences(path+"/settings", daemonContractJSON(t, settings), daemonContractJSON(t, event.observations[0].Value))...)
			}
		}
		if changes, present := object["changes"]; present {
			var sourceChanges []json.RawMessage
			if err := json.Unmarshal(changes, &sourceChanges); err != nil {
				t.Fatal(err)
			}
			if len(sourceChanges) != len(event.Changes) {
				differences = append(differences, fixture+path+"/changes: change count changed")
				continue
			}
			for changeIndex, change := range sourceChanges {
				changePath := fmt.Sprintf("%s/changes/%d", path, changeIndex)
				got := daemonContractObject(t, daemonContractEncode(t, event.Changes[changeIndex]))
				for key, want := range daemonContractObject(t, change) {
					value, present := got[key]
					if slices.Contains(daemonStateChangeFieldsNotRead, key) {
						if present {
							differences = append(differences, fixture+daemonContractPointer(changePath, key)+": decoded, though nothing reads it")
						}
						continue
					}
					if !present {
						differences = append(differences, fixture+daemonContractPointer(changePath, key)+": field was lost")
						continue
					}
					for _, difference := range daemonContractDifferences(daemonContractPointer(changePath, key), daemonContractJSON(t, want), daemonContractJSON(t, value)) {
						differences = append(differences, fixture+difference)
					}
				}
				if event.Changes[changeIndex].Field == "waitingOn" {
					differences = append(differences, daemonContractWait(t, fixture, changePath+"/new", daemonContractObject(t, change)["new"])...)
				}
				daemonContractChangeObservation(t, fixture+changePath, change, event.observations)
			}
		}
	}
	return differences
}

func daemonContractChangeObservation(t testing.TB, path string, raw []byte, observations []Observation) {
	t.Helper()
	change := daemonContractObject(t, raw)
	var field, role string
	if err := json.Unmarshal(change["field"], &field); err != nil {
		t.Fatal(err)
	}
	if len(change["role"]) != 0 {
		if err := json.Unmarshal(change["role"], &role); err != nil {
			t.Fatal(err)
		}
	}
	name, observed := map[string]string{
		"phase": "phase", "slot": "slot", "waitingOn": "waiting_on",
		"tree": "tree", "stepRole": "step_role", "generation": "generation",
		"claim": "claim." + role, "inTurn": "in_turn." + role,
	}[field]
	if !observed {
		return
	}
	want := change["new"]
	if len(want) == 0 || bytes.Equal(want, []byte(`""`)) && field != "phase" || field == "generation" && bytes.Equal(want, []byte("0")) {
		want = []byte("null")
	}
	for _, observation := range observations {
		if observation.Field != name {
			continue
		}
		for _, difference := range daemonContractDifferences("/new", daemonContractJSON(t, want), daemonContractJSON(t, observation.Value)) {
			t.Errorf("%s%s", path, difference)
		}
		return
	}
	t.Errorf("%s/new: no %s observation", path, name)
}

func daemonContractObservations(t testing.TB, fixture string, body []byte, state State) {
	t.Helper()
	object := daemonContractObject(t, body)
	observations := state.Observations()
	settingsFound, admissionFound := false, false
	for _, observation := range observations {
		if observation.IssueKey == "" {
			switch observation.Field {
			case "settings":
				settingsFound = true
				for _, difference := range daemonContractDifferences("/settings", daemonContractJSON(t, object["settings"]), daemonContractJSON(t, observation.Value)) {
					t.Errorf("%s%s", fixture, difference)
				}
			case "admission":
				admissionFound = true
				for _, problem := range daemonContractAdmissionObservation(t, fixture, "/admission", object["admission"], observation.Value) {
					t.Error(problem)
				}
			}
			continue
		}
		issue := daemonContractObject(t, daemonContractObject(t, object["issues"])[observation.IssueKey])
		rawField, ok := map[string]string{"phase": "phase", "step_role": "stepRole", "generation": "generation", "tree": "tree", "waiting_on": "waitingOn"}[observation.Field]
		if !ok {
			continue
		}
		want := issue[rawField]
		if len(want) == 0 || bytes.Equal(want, []byte(`""`)) && rawField != "phase" {
			want = []byte("null")
		}
		for _, difference := range daemonContractDifferences(daemonContractPointer(daemonContractPointer("/issues", observation.IssueKey), rawField), daemonContractJSON(t, want), daemonContractJSON(t, observation.Value)) {
			t.Errorf("%s%s", fixture, difference)
		}
	}
	if !settingsFound || !admissionFound {
		t.Errorf("%s/: missing project observations", fixture)
	}
	for key, raw := range daemonContractObject(t, object["issues"]) {
		issue := daemonContractObject(t, raw)
		path := daemonContractPointer("/issues", key)
		if claim, present := issue["architect"]; present && !bytes.Equal(bytes.TrimSpace(claim), []byte("null")) {
			daemonContractClaimObservations(t, fixture, path+"/architect", key, "architect", claim, observations)
		}
		if workers, present := issue["workers"]; present && !bytes.Equal(bytes.TrimSpace(workers), []byte("null")) {
			for role, worker := range daemonContractObject(t, workers) {
				daemonContractClaimObservations(t, fixture, daemonContractPointer(path+"/workers", role)+"/claim", key, role, daemonContractObject(t, worker)["claim"], observations)
			}
		}
	}
}

func daemonContractClaimObservations(t testing.TB, fixture, path, issue, role string, raw []byte, observations []Observation) {
	t.Helper()
	claim := daemonContractObject(t, raw)
	for property, field := range map[string]string{"state": "claim." + role, "inTurn": "in_turn." + role} {
		want := claim[property]
		absent := property == "inTurn" && (len(want) == 0 || bytes.Equal(bytes.TrimSpace(want), []byte("null")))
		if len(want) == 0 || bytes.Equal(want, []byte(`""`)) {
			want = []byte("null")
		}
		found := false
		for _, observation := range observations {
			if observation.IssueKey != issue || observation.Field != field {
				continue
			}
			found = true
			if absent {
				t.Errorf("%s%s/%s: absent value produced a %s observation", fixture, path, property, field)
				continue
			}
			for _, difference := range daemonContractDifferences(daemonContractPointer(path, property), daemonContractJSON(t, want), daemonContractJSON(t, observation.Value)) {
				t.Errorf("%s%s", fixture, difference)
			}
		}
		if !absent && !found {
			t.Errorf("%s%s/%s: no %s observation", fixture, path, property, field)
		}
	}
}

func daemonContractLive(t *testing.T) {
	for _, body := range []string{
		`{"issues":{"A":{"key":"A","phase":"future_phase","workers":{"future_role":{"claim":{"state":"future_claim"}}}}}}`,
		`{"daemon":{"project":"A","schemaVersion":0,"stateSeq":0},"settings":{},"admission":{"cap":0,"p0Holders":0,"rank":{"revision":7,"order":null,"readAt":null,"unread":null},"held":[{"issue":"A","reason":"future"}]},"issues":{"A":{"key":"A","phase":"","generation":0,"stepRole":"","tree":"","slot":{"index":0},"waitingOn":{"detail":"raw\u0000value","future":[null,0,{},[]]}}},"future":true}`,
		`{"daemon":null,"settings":null,"admission":null,"issues":{"A":{"key":"A","phase":"held","tree":null,"slot":null,"waitingOn":null,"architect":null,"workers":{}}}}`,
	} {
		state, _, err := New(stateServer(t, body).URL).State(t.Context())
		if err != nil {
			t.Fatalf("tolerant live decode: %v", err)
		}
		for _, observation := range state.Observations() {
			if bytes.Contains(observation.Value, []byte(`\u0000`)) {
				t.Errorf("observation retains a NUL: %s", observation.Value)
			}
		}
		if state.Admission != nil {
			public := daemonContractObject(t, daemonContractEncode(t, state.Admission))
			if _, present := public["held"]; present {
				t.Error("public admission exposes held")
			}
			if rank := daemonContractObject(t, public["rank"]); !bytes.Equal(rank["order"], []byte("[]")) {
				t.Errorf("nil rank order = %s, want []", rank["order"])
			}
			stored := daemonContractObject(t, AdmissionValue(state.Admission))
			for _, shown := range []map[string]json.RawMessage{public, stored} {
				rank := daemonContractObject(t, shown["rank"])
				for _, field := range daemonStateRankFieldsNotRead {
					if _, present := rank[field]; present {
						t.Errorf("admission rank keeps %s, though nothing reads it: %s", field, shown["rank"])
					}
				}
			}
			if len(stored["held"]) == 0 || len(state.Admission.Held) != 1 {
				t.Error("public admission marshal removed held from stored observation or mutated its source")
			}
		}
	}
	for _, test := range []struct {
		name, member, want string
	}{
		{"absent", "", ""},
		{"null", `,"inTurn":null`, ""},
		{"false", `,"inTurn":false`, "false"},
		{"true", `,"inTurn":true`, "true"},
	} {
		t.Run("claim inTurn/"+test.name, func(t *testing.T) {
			body := fmt.Sprintf(`{"issues":{"A":{"key":"A","phase":"future_phase","architect":{"state":"running"%s,"future":true},"workers":{"future_role":{"claim":{"state":"future_claim"%s,"future":true}},"legacy":{"claim":{"state":"working"}}}}}}`, test.member, test.member)
			state, _, err := New(stateServer(t, body).URL).State(t.Context())
			if err != nil {
				t.Fatalf("tolerant claim decode: %v", err)
			}
			issue := state.Issues["A"]
			if issue.Architect == nil {
				t.Fatal("architect claim was lost")
			}
			for role, claim := range map[string]Claim{"architect": *issue.Architect, "future_role": issue.Workers["future_role"].Claim, "legacy": issue.Workers["legacy"].Claim} {
				want := test.want
				if role == "legacy" {
					want = ""
				}
				if want == "" {
					if claim.InTurn != nil {
						t.Errorf("%s: absent inTurn decoded as %v", role, *claim.InTurn)
					}
				} else if claim.InTurn == nil || strconv.FormatBool(*claim.InTurn) != want {
					t.Errorf("%s: inTurn = %v, want %s", role, claim.InTurn, want)
				}
			}
			fields := map[string]string{}
			for _, observation := range state.Observations() {
				if observation.IssueKey == "A" && (strings.HasPrefix(observation.Field, "claim.") || strings.HasPrefix(observation.Field, "in_turn.")) {
					fields[observation.Field] = string(observation.Value)
				}
			}
			want := map[string]string{"claim.architect": `"running"`, "claim.future_role": `"future_claim"`, "claim.legacy": `"working"`}
			if test.want != "" {
				want["in_turn.architect"], want["in_turn.future_role"] = test.want, test.want
			}
			if !maps.Equal(fields, want) {
				t.Errorf("claim observations = %v, want %v", fields, want)
			}
		})
	}
	t.Run("claim inTurn rejects a nonboolean", func(t *testing.T) {
		body := `{"issues":{"A":{"key":"A","phase":"held","architect":{"state":"running","inTurn":"running"}}}}`
		if _, _, err := New(stateServer(t, body).URL).State(t.Context()); err == nil {
			t.Fatal("a nonboolean claim inTurn decoded")
		}
	})
	envelope := []byte(`{"payload":"{\"project\":\"A\",\"stateId\":\"store\",\"run\":\"run\",\"firstSeq\":1,\"seq\":1,\"at\":\"2026-12-26T00:00:00Z\",\"events\":[{\"seq\":1,\"kind\":\"future_kind\",\"future\":true}],\"future\":true}"}`)
	message, err := decodeStateMessage(nil, envelope)
	if err != nil || len(message.Events) != 1 || len(message.Events[0].observations) != 0 {
		t.Fatalf("unknown live kind: message=%+v error=%v", message, err)
	}
	t.Run("a new form of a field that is not read", func(t *testing.T) {
		payload := `{"project":"A","stateId":"store","run":"run","firstSeq":1,"seq":2,"at":"2026-12-26T00:00:00Z","events":[` +
			`{"seq":1,"kind":"change","issue":"A-1","changes":[{"field":"phase","old":"admitted","new":"held"}]},` +
			`{"seq":2,"kind":"future_kind","issue":"A-1","changes":[{"field":"future","step":{"id":1},"old":[1],"new":{"id":2}}]}]}`
		message, err := decodeStateMessage(nil, daemonContractEncode(t, map[string]string{"payload": payload}))
		if err != nil {
			t.Fatalf("the message with a known change was refused: %v", err)
		}
		values := lastValues(message.Events)
		if len(values) != 1 || values[0].IssueKey != "A-1" || values[0].Field != FieldPhase || string(values[0].Value) != `"held"` {
			t.Fatalf("observations = %+v, want only A-1's phase held", values)
		}
	})
	t.Run("a new form of a wait's field that the board does not read", func(t *testing.T) {
		payload := `{"project":"A","stateId":"store","run":"run","firstSeq":1,"seq":1,"at":"2026-12-26T00:00:00Z","events":[` +
			`{"seq":1,"kind":"change","issue":"A-1","changes":[{"field":"waitingOn","new":{"kind":"gate","since":"2026-12-26T00:00:00Z",` +
			`"answeredAt":"2026-12-26T01:00:00Z","answeredBy":{"user":1},"ask":[1],"artifactId":2,"gateVersion":"three"}}]}]}`
		message, err := decodeStateMessage(nil, daemonContractEncode(t, map[string]string{"payload": payload}))
		if err != nil {
			t.Fatalf("the message was refused: %v", err)
		}
		values := lastValues(message.Events)
		if len(values) != 1 || values[0].Field != FieldWaitingOn {
			t.Fatalf("observations = %+v, want A-1's wait", values)
		}
		wait, read := ParseWait(values[0].Value)
		if !read || wait.Kind != "gate" || wait.Since == nil || wait.AnsweredAt == nil || wait.AnsweredAt.Sub(*wait.Since) != time.Hour {
			t.Fatalf("the stored wait %s reads as %+v, %t, want a gate answered after an hour", values[0].Value, wait, read)
		}
	})
}

func TestDaemonStateContractRejectsFixtureFieldDrift(t *testing.T) {
	full, messageSchema := daemonContractSchema(t, "state"), daemonContractSchema(t, "state-message")
	snapshot := daemonContractFixture(t, "state.json")
	var trace daemonContractTrace
	if err := json.Unmarshal(daemonContractFixture(t, "state-events.json"), &trace); err != nil {
		t.Fatal(err)
	}
	var payload, waitPayload []byte
	for _, step := range trace.Steps {
		for _, envelope := range step.Messages {
			var transport struct {
				Payload string `json:"payload"`
			}
			if err := json.Unmarshal(envelope, &transport); err != nil {
				t.Fatal(err)
			}
			document := daemonContractJSON(t, []byte(transport.Payload)).(map[string]any)
			for _, event := range document["events"].([]any) {
				if changes, ok := event.(map[string]any)["changes"].([]any); ok && len(changes) != 0 {
					payload = []byte(transport.Payload)
					for _, change := range changes {
						if wait, ok := change.(map[string]any)["new"].(map[string]any); ok && wait["answeredAt"] != nil {
							waitPayload = payload
						}
					}
				}
			}
		}
	}
	if len(payload) == 0 || len(waitPayload) == 0 {
		t.Fatal("state-events.json/: no producer change, or no answered wait, for the drift control")
	}
	for _, level := range []string{"snapshot", "snapshot wait", "message", "event", "change", "change wait"} {
		for _, mutation := range []string{"rename", "add", "type"} {
			t.Run(level+"/"+mutation, func(t *testing.T) {
				original, schema, fixture, pointer := payload, messageSchema, "state-events.json", ""
				if strings.HasPrefix(level, "snapshot") {
					original, schema, fixture = snapshot, full, "state.json"
				} else if level == "change wait" {
					original = waitPayload
				}
				document := daemonContractJSON(t, original).(map[string]any)
				target, field := document, "project"
				switch level {
				case "snapshot":
					target, field, pointer = document["daemon"].(map[string]any), "project", "/daemon"
				case "snapshot wait":
					issues := document["issues"].(map[string]any)
					for _, key := range slices.Sorted(maps.Keys(issues)) {
						if wait, ok := issues[key].(map[string]any)["waitingOn"].(map[string]any); ok && wait["answeredAt"] != nil {
							target, field, pointer = wait, "answeredAt", daemonContractPointer("/issues", key)+"/waitingOn"
						}
					}
				case "change wait":
					for eventIndex, event := range document["events"].([]any) {
						changes, _ := event.(map[string]any)["changes"].([]any)
						for changeIndex, change := range changes {
							if wait, ok := change.(map[string]any)["new"].(map[string]any); ok && wait["answeredAt"] != nil {
								target, field, pointer = wait, "answeredAt", fmt.Sprintf("/events/%d/changes/%d/new", eventIndex, changeIndex)
							}
						}
					}
				case "event", "change":
					for eventIndex, event := range document["events"].([]any) {
						if changes, ok := event.(map[string]any)["changes"].([]any); ok && len(changes) != 0 {
							target, field, pointer = event.(map[string]any), "kind", fmt.Sprintf("/events/%d", eventIndex)
							if level == "change" {
								target, field, pointer = changes[0].(map[string]any), "field", pointer+"/changes/0"
							}
							break
						}
					}
				}
				if strings.HasSuffix(level, "wait") && field != "answeredAt" {
					t.Fatalf("%s holds no answered wait", fixture)
				}
				switch mutation {
				case "rename":
					target[field+"_renamed"] = target[field]
					delete(target, field)
					pointer += "/" + field + "_renamed"
				case "add":
					target["unexpectedFrozenMember"] = true
					pointer += "/unexpectedFrozenMember"
				case "type":
					target[field] = []any{1}
					pointer += "/" + field
				}
				err := daemonContractValidate(schema, fixture, daemonContractEncode(t, document))
				if err == nil || !strings.Contains(err.Error(), fixture) || !strings.Contains(err.Error(), pointer) {
					t.Fatalf("drift at %s%s: got %v, want fixture and JSON pointer", fixture, pointer, err)
				}
			})
		}
	}
	t.Run("the readers of a renamed answer", func(t *testing.T) {
		raw := []byte(`{"kind":"ask","since":"2026-12-26T00:00:00Z","answeredAt_renamed":"2026-12-26T01:00:00Z"}`)
		differences := daemonContractWait(t, "state.json", "/waitingOn", raw)
		for _, reader := range []string{"the board", "the metrics", "the issue read"} {
			if !slices.ContainsFunc(differences, func(difference string) bool {
				return strings.HasPrefix(difference, reader+": state.json/waitingOn/answeredAt_renamed")
			}) {
				t.Errorf("got %v, want %s to lose the renamed field", differences, reader)
			}
		}
	})
	t.Run("schema valid frozen value", func(t *testing.T) {
		var state State
		if err := json.Unmarshal(snapshot, &state); err != nil {
			t.Fatal(err)
		}
		document := daemonContractJSON(t, snapshot).(map[string]any)
		issues := document["issues"].(map[string]any)
		key := slices.Sorted(maps.Keys(issues))[0]
		issue := issues[key].(map[string]any)
		issue["phase"] = "held"
		if state.Issues[key].Phase == "held" {
			issue["phase"] = "step"
		}
		body := daemonContractEncode(t, document)
		if err := daemonContractValidate(full, "state.json", body); err != nil {
			t.Fatal(err)
		}
		differences := daemonContractSnapshot(t, "state.json", body, state)
		pointer := daemonContractPointer("/issues", key) + "/phase"
		if !slices.ContainsFunc(differences, func(difference string) bool { return strings.Contains(difference, "state.json"+pointer) }) {
			t.Fatalf("schema-valid value drift at %s: got %v", pointer, differences)
		}
	})
}

func daemonContractAdmissionObservation(t testing.TB, fixture, path string, source, observed []byte) []string {
	t.Helper()
	var admission *Admission
	if err := json.Unmarshal(observed, &admission); err != nil {
		return []string{fixture + path + ": stored admission does not decode: " + err.Error()}
	}
	return daemonContractAdmission(t, fixture, path, source, admission)
}
