package model

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
)

func TestDeclaredEventPayloadKeepsStoredMembers(t *testing.T) {
	t.Parallel()
	raw := []byte(`{"repo":"acme/widgets","program":"worker","commit":"abc","deployed_at":"2026-01-02T03:04:05Z","source":"route","future":{"count":9007199254740993}}`)
	payload, err := DecodeEventPayload("deploy.recorded", raw)
	if err != nil {
		t.Fatal(err)
	}
	event := Event{Type: "deploy.recorded", Payload: payload}
	value, err := DeployRecorded.Payload(event)
	if err != nil || value.Repo != "acme/widgets" || value.Program != "worker" || !value.DeployedAt.Equal(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)) {
		t.Fatalf("decoded payload = %+v (%v)", value, err)
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	if string(encoded) != string(raw) {
		t.Fatalf("stored payload changed: %s", encoded)
	}
}

func TestDeclaredEventPayloadRejectsWrongShape(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{`{"repo":7}`, `null`, `[]`, `"deploy"`} {
		if _, err := DecodeEventPayload("deploy.recorded", []byte(raw)); err == nil {
			t.Errorf("decoded %s as deploy.recorded", raw)
		}
	}
	owner := Event{IssueKey: new("TEST-1")}
	event := DeployRecorded.New(owner, Actor{Kind: "system", ID: "deploy"}, DeployRecordedEventPayload{Repo: "acme/widgets"})
	if event.Type != "deploy.recorded" || event.IssueKey != owner.IssueKey {
		t.Fatalf("constructed event = %+v", event)
	}
	if err := CheckEventPayload(event.Type, event.Payload); err != nil {
		t.Fatal(err)
	}
	if err := CheckEventPayload(event.Type, map[string]any{"repo": "acme/widgets"}); err == nil {
		t.Fatal("accepted a map for deploy.recorded")
	}
}

func TestDeployWrittenHoldsEachStoredMemberOfADeploy(t *testing.T) {
	t.Parallel()
	answerOnly := map[string]bool{"Receipt": true, "OrderOutcome": true}
	row, payload := reflect.TypeFor[Deploy](), reflect.TypeFor[DeployWrittenEventPayload]()
	for index := range row.NumField() {
		field := row.Field(index)
		held, holds := payload.FieldByName(field.Name)
		switch {
		case answerOnly[field.Name] && holds:
			t.Errorf("deploy.written holds %s, which only a route's answer carries", field.Name)
		case !answerOnly[field.Name] && (!holds || held.Type != field.Type || held.Tag != field.Tag):
			t.Errorf("deploy.written holds Deploy.%s as %v `%s`, want %v `%s`", field.Name, held.Type, held.Tag, field.Type, field.Tag)
		}
	}
	if want := row.NumField() - len(answerOnly) + 1; payload.NumField() != want {
		t.Errorf("deploy.written has %d members, want %d: each stored member of a deploy, and current", payload.NumField(), want)
	}
}

var retiredPayloadMembers = map[reflect.Type][]string{
	reflect.TypeFor[CommentEventPayload]():               {"suppressed_authors"},
	reflect.TypeFor[ProjectUpdatedEventPayload]():        {ProjectRankOrderField},
	reflect.TypeFor[CheckResultSupersededEventPayload](): {"commit_sha"},
}

func TestEveryEventTypeHasStoredPayloadRecordings(t *testing.T) {
	t.Parallel()
	paths, err := filepath.Glob("testdata/event_payloads/*.json")
	if err != nil {
		t.Fatal(err)
	}
	known := map[string]bool{}
	for _, kind := range contracts.DispatchEventTypes {
		known[kind] = false
	}
	recordedMembers := map[reflect.Type]map[string]bool{}
	shapes := map[string]reflect.Type{}
	for _, path := range paths {
		if strings.HasSuffix(path, "event_payloads_sources.json") {
			continue
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var recorded struct {
			Type    string          `json:"type"`
			Payload json.RawMessage `json:"payload"`
		}
		if err := json.Unmarshal(raw, &recorded); err != nil {
			t.Errorf("%s: %v", path, err)
			continue
		}
		if _, exists := known[recorded.Type]; !exists {
			t.Errorf("%s: unknown event type %q", path, recorded.Type)
			continue
		}
		known[recorded.Type] = true
		payload, err := DecodeEventPayload(recorded.Type, recorded.Payload)
		if err != nil {
			t.Errorf("%s (%s): %v", path, recorded.Type, err)
			continue
		}
		stored := payload.(storedEventPayload)
		var members map[string]json.RawMessage
		if err := json.Unmarshal(recorded.Payload, &members); err != nil {
			t.Fatal(err)
		}
		shape := reflect.TypeOf(stored.value)
		shapes[recorded.Type] = shape
		if recordedMembers[shape] == nil {
			recordedMembers[shape] = map[string]bool{}
		}
		value, err := json.Marshal(stored.value)
		if err != nil {
			t.Fatal(err)
		}
		var roundTrip map[string]json.RawMessage
		if err := json.Unmarshal(value, &roundTrip); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(path, "-writer") && !reflect.DeepEqual(recordedJSON(t, recorded.Payload), recordedJSON(t, value)) {
			t.Errorf("%s (%s): the declared payload stores %s, not what its writer stored", path, recorded.Type, value)
		}
		for name, before := range members {
			recordedMembers[shape][name] = true
			if slices.Contains(retiredPayloadMembers[shape], name) {
				continue
			}
			if after, exists := roundTrip[name]; !exists || !keepsRecorded(recordedJSON(t, before), recordedJSON(t, after)) {
				t.Errorf("%s (%s): declared payload lost or changed stored member %s", path, recorded.Type, name)
			}
		}
		encoded, err := json.Marshal(payload)
		if err != nil {
			t.Errorf("%s: %v", path, err)
			continue
		}
		if !reflect.DeepEqual(recordedJSON(t, recorded.Payload), recordedJSON(t, encoded)) {
			t.Errorf("%s (%s): stored value changed on round trip", path, recorded.Type)
		}
	}
	for shape, members := range recordedMembers {
		for _, name := range declaredMembers(shape) {
			if !members[name] {
				t.Errorf("%s: no recording holds member %s", shape.Name(), name)
			}
		}
		for _, name := range retiredPayloadMembers[shape] {
			if !members[name] {
				t.Errorf("%s: no recording holds retired member %s", shape.Name(), name)
			}
		}
	}
	for kind, recorded := range known {
		if !recorded {
			t.Errorf("%s has no stored payload recording", kind)
		}
	}
	for _, stored := range storedPayloadShapes(t) {
		shape := shapes[stored.kind]
		if shape == nil {
			t.Errorf("%s: production stores a type with no declared payload", stored.kind)
			continue
		}
		for _, name := range stored.members {
			if !slices.Contains(declaredMembers(shape), name) && !slices.Contains(retiredPayloadMembers[shape], name) {
				t.Errorf("%s: %s declares no member %s, which production stores", stored.kind, shape.Name(), name)
			}
		}
	}
}

func declaredMembers(shape reflect.Type) []string {
	var names []string
	for _, field := range reflect.VisibleFields(shape) {
		if name, _, _ := strings.Cut(field.Tag.Get("json"), ","); name != "" && name != "-" {
			names = append(names, name)
		}
	}
	return names
}

type storedPayloadShape struct {
	kind    string
	members []string
}

func storedPayloadShapes(t *testing.T) []storedPayloadShape {
	t.Helper()
	raw, err := os.ReadFile("../asof/testdata/payload_shapes.tsv")
	if err != nil {
		t.Fatal(err)
	}
	rows := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if rows[0] != "type\tfirst_id\tfirst_at\tevents\tpayload_keys" || len(rows) == 1 {
		t.Fatalf("payload_shapes.tsv starts with %q and holds %d rows", rows[0], len(rows)-1)
	}
	var shapes []storedPayloadShape
	for _, row := range rows[1:] {
		columns := strings.Split(row, "\t")
		members := strings.Split(columns[4], ",")
		shapes = append(shapes, storedPayloadShape{kind: columns[0], members: slices.DeleteFunc(members, func(name string) bool { return name == "" || name == "_broken" })})
	}
	return shapes
}

func keepsRecorded(before, after any) bool {
	stored, object := before.(map[string]any)
	read, _ := after.(map[string]any)
	if !object || read == nil {
		return reflect.DeepEqual(before, after)
	}
	for name, value := range read {
		if was, held := stored[name]; !held && value != nil || held && !keepsRecorded(was, value) {
			return false
		}
	}
	for name := range stored {
		if _, kept := read[name]; !kept {
			return false
		}
	}
	return true
}

func TestAProjectsStoredRankOrderIsAnOrderOrTheRetiredWord(t *testing.T) {
	t.Parallel()
	order := &ProjectRankOrder{Revision: 7, Keys: []string{"ACME-2", "ACME-1"}}
	for stored, want := range map[string]*ProjectRankOrder{
		`{"key":"ACME"}`:                                                        nil,
		`{"key":"ACME","rank_order":null}`:                                      nil,
		`{"key":"ACME","rank_order":"board_rank_alone"}`:                        nil,
		`{"key":"ACME","rank_order":{"revision":7,"keys":["ACME-2","ACME-1"]}}`: order,
	} {
		payload, err := DecodeEventPayload("project.updated", []byte(stored))
		if err != nil {
			t.Errorf("%s: %v", stored, err)
			continue
		}
		update, err := ProjectUpdated.Payload(Event{Type: "project.updated", Payload: payload})
		if err != nil || update.Key != "ACME" || !reflect.DeepEqual(update.RankOrder, want) {
			t.Errorf("%s reads as %+v with the order %+v (%v), want the order %+v", stored, update, update.RankOrder, err, want)
		}
	}
	for _, stored := range []string{`{"key":"ACME","rank_order":7}`, `{"key":"ACME","rank_order":["ACME-1"]}`} {
		if payload, err := DecodeEventPayload("project.updated", []byte(stored)); err == nil {
			t.Errorf("%s decodes as %+v, want a refusal", stored, payload)
		}
	}
}

func recordedJSON(t *testing.T, raw []byte) any {
	t.Helper()
	var value any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&value); err != nil {
		t.Fatal(err)
	}
	return value
}

// TestAnEventThatNamesADeliverysSessionIsAReceipt reads every recorded payload: the types that name a delivery's target and the
// session that it reached are the ones that Dispatch and the listener withhold from a reader who may not see that session.
func TestAnEventThatNamesADeliverysSessionIsAReceipt(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob("testdata/event_payloads/*.*.json")
	if err != nil {
		t.Fatal(err)
	}
	recorded, named := map[string]bool{}, map[string]bool{}
	for _, file := range files {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		var event struct {
			Type    string                     `json:"type"`
			Payload map[string]json.RawMessage `json:"payload"`
		}
		if err := json.Unmarshal(raw, &event); err != nil {
			t.Fatalf("read %s: %v", file, err)
		}
		recorded[event.Type] = true
		if event.Payload["target"] != nil && event.Payload["session_id"] != nil {
			named[event.Type] = true
		}
	}
	for _, kind := range contracts.DispatchEventTypes {
		if !recorded[kind] {
			t.Errorf("%s has no recorded payload", kind)
		}
		if named[kind] != contracts.IsDispatchReceiptEvent(kind) {
			t.Errorf("%s names a delivery's target and session: %t, and is a receipt: %t", kind, named[kind], contracts.IsDispatchReceiptEvent(kind))
		}
	}
}
