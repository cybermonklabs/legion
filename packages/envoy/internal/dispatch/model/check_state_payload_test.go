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

	"github.com/sjawhar/envoy/internal/contracts"
)

var checkStateChangedFixturePath = filepath.Join("..", "..", "..", "..", "contracts", "fixtures", "dispatch-events", "check-state-changed.json")

type checkStateChangedFixture struct {
	Type      string                        `json:"type"`
	Actor     Actor                         `json:"actor"`
	CheckForm CheckStateChangedEventPayload `json:"check_form"`
	SetForm   CheckStateChangedEventPayload `json:"set_form"`
}

func checkStateChangedForms() checkStateChangedFixture {
	return checkStateChangedFixture{
		Type:  CheckStateChangedEventType,
		Actor: CheckStatesActor,
		CheckForm: CheckStateChangedEventPayload{
			Issue:           "ACME-1",
			CheckArtifactID: new("0a3f6c1e-5b2d-4e8a-9c7f-1d2e3f4a5b6c"),
			Repo:            "acme/widgets",
			Head:            "1111111111111111111111111111111111111111",
			PullRequests:    []int{70},
			Checks:          []string{"k1", "k2"},
			Check:           new("k1"),
			CheckVersion:    new(1),
			State:           new("no"),
			Reason:          "fail",
			Roles:           []string{},
			Results:         []string{"7d1c2b3a-4e5f-4a6b-8c7d-9e0f1a2b3c4d"},
			CICase:          "",
			Serial:          1,
		},
		SetForm: CheckStateChangedEventPayload{
			Issue:           "ACME-2",
			CheckArtifactID: nil,
			Repo:            "acme/widgets",
			Head:            "2222222222222222222222222222222222222222",
			PullRequests:    []int{71},
			Checks:          []string{},
			Check:           nil,
			CheckVersion:    nil,
			State:           nil,
			Reason:          "",
			Roles:           []string{},
			Results:         []string{},
			CICase:          "",
			Serial:          1,
		},
	}
}

func TestCheckStateChangedEventPayloadGolden(t *testing.T) {
	encoded, err := json.MarshalIndent(checkStateChangedForms(), "", "  ")
	if err != nil {
		t.Fatalf("marshal the two forms: %v", err)
	}
	encoded = append(encoded, '\n')

	if os.Getenv("UPDATE_GOLDEN") == "1" {
		if err := os.MkdirAll(filepath.Dir(checkStateChangedFixturePath), 0o755); err != nil {
			t.Fatalf("create the fixture directory: %v", err)
		}
		if err := os.WriteFile(checkStateChangedFixturePath, encoded, 0o644); err != nil {
			t.Fatalf("write %s: %v", checkStateChangedFixturePath, err)
		}
		return
	}
	want, err := os.ReadFile(checkStateChangedFixturePath)
	if err != nil {
		t.Fatalf("read %s (run with UPDATE_GOLDEN=1 to write it): %v", checkStateChangedFixturePath, err)
	}
	if !bytes.Equal(encoded, want) {
		t.Fatalf("%s is not what the payload writes (run with UPDATE_GOLDEN=1 to write it)\n got: %s\nwant: %s",
			checkStateChangedFixturePath, encoded, want)
	}
}

func TestCheckStateChangedEventPayloadWritesEachListAsAList(t *testing.T) {
	unset := checkStateChangedForms().SetForm
	unset.PullRequests, unset.Checks, unset.Roles, unset.Results = nil, nil, nil, nil
	got, err := json.Marshal(unset)
	if err != nil {
		t.Fatalf("marshal the set form with its lists unset: %v", err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(got, &fields); err != nil {
		t.Fatalf("decode %s: %v", got, err)
	}
	for _, list := range []string{"pull_requests", "checks", "roles", "results"} {
		value, written := fields[list]
		if !written {
			t.Errorf("%s is not written, want []", list)
			continue
		}
		if string(value) != "[]" {
			t.Errorf("%s is written %s, want []", list, string(value))
		}
	}
}

func TestTheCICaseTagIsContractsList(t *testing.T) {
	field, _ := reflect.TypeFor[CheckStateChangedEventPayload]().FieldByName("CICase")
	want := "," + strings.Join(slices.Concat(contracts.CheckCICasesEnded, contracts.CheckCICasesNotEnded), ",")
	if got := field.Tag.Get("enum"); got != want {
		t.Fatalf("CheckStateChangedEventPayload.CICase names the enum %q, want %q: contracts.CheckCICasesEnded, then contracts.CheckCICasesNotEnded", got, want)
	}
}
