package model

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

// checkStateChangedFixturePath is the file the contracts' Bun test reads: the bytes Go writes for
// a check.state_changed event, so that reader is held to what this struct writes rather than to
// its own copy of the shape.
var checkStateChangedFixturePath = filepath.Join("..", "..", "..", "..", "contracts", "fixtures", "dispatch-events", "check-state-changed.json")

// checkStateChangedFixture is the fixture's whole shape: the event's type and actor, and its
// payload in each of its two forms.
type checkStateChangedFixture struct {
	Type      string                        `json:"type"`
	Actor     Actor                         `json:"actor"`
	CheckForm CheckStateChangedEventPayload `json:"check_form"`
	SetForm   CheckStateChangedEventPayload `json:"set_form"`
}

// The check form is the state of one check at one head: here k1 at the head of #70 reads no,
// because a fail stands there. The set form names a head's set of checks with no check of its
// own, for an issue that has no Verification document and so no check at all.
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

// TestCheckStateChangedEventPayloadGolden holds
// packages/contracts/fixtures/dispatch-events/check-state-changed.json to the bytes this struct
// writes. `UPDATE_GOLDEN=1 go test ./internal/dispatch/model/ -run
// TestCheckStateChangedEventPayloadGolden` writes the file again.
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

// A writer that leaves a list unset writes it as [], never null: the contracts' schema reads each
// list as an array and refuses null, and a reader that joins the checks would fail on it.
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

// contractsIssuesPath is the contracts module that declares CHECK_CI_CASES_ENDED, the list of
// ended cases the event's schema closes ci_case to.
var contractsIssuesPath = filepath.Join("..", "..", "..", "..", "contracts", "src", "dispatch-api-issues.ts")

// ciCasesEndedList is the CHECK_CI_CASES_ENDED array literal, and tsStringLiteral one
// double-quoted element of it.
var (
	ciCasesEndedList = regexp.MustCompile(`(?s)export const CHECK_CI_CASES_ENDED = \[(.*?)\] as const;`)
	tsStringLiteral  = regexp.MustCompile(`"(?:[^"\\]|\\.)*"`)
)

// The CI case is a closed list: "" for a check no CI job runs, each case of
// CHECK_CI_CASES_ENDED in packages/contracts, each case of contracts.CheckCICasesNotEnded, then
// each of contracts.CheckCICasesTargetEnded and contracts.CheckCICasesTargetNotEnded, the cases of
// a check CI proves through a Bazel target: the lists @legion/contracts' schema closes `ci_case`
// to and the Legion daemon reads. The payload's enum tag names exactly those lists, in their
// order, so the struct never names a case the schema or the daemon refuses. The cicase package's
// test holds the ended list to cievidence's table, which Go reads the ended conclusions from.
func TestTheCICaseTagIsContractsList(t *testing.T) {
	field, _ := reflect.TypeFor[CheckStateChangedEventPayload]().FieldByName("CICase")
	cases := slices.Concat(contractsEndedCases(t), contracts.CheckCICasesNotEnded,
		contracts.CheckCICasesTargetEnded, contracts.CheckCICasesTargetNotEnded)
	want := "," + strings.Join(cases, ",")
	if got := field.Tag.Get("enum"); got != want {
		t.Fatalf("CheckStateChangedEventPayload.CICase names the enum %q, want %q: CHECK_CI_CASES_ENDED of %s, then contracts.CheckCICasesNotEnded, contracts.CheckCICasesTargetEnded and contracts.CheckCICasesTargetNotEnded",
			got, want, contractsIssuesPath)
	}
}

// contractsEndedCases is each word CHECK_CI_CASES_ENDED names, in its order. A list it cannot
// read, or one with an element that is not a string literal, fails the test at once, since a word
// it passed over would be a case it never compared.
func contractsEndedCases(t *testing.T) []string {
	t.Helper()
	source, err := os.ReadFile(contractsIssuesPath)
	if err != nil {
		t.Fatal(err)
	}
	found := ciCasesEndedList.FindSubmatch(source)
	if found == nil {
		t.Fatalf("%s declares no CHECK_CI_CASES_ENDED array literal", contractsIssuesPath)
	}
	body := string(found[1])
	if rest := strings.Trim(tsStringLiteral.ReplaceAllString(body, ""), ", \t\r\n"); rest != "" {
		t.Fatalf("CHECK_CI_CASES_ENDED in %s holds %q beside its string literals, want string literals alone", contractsIssuesPath, rest)
	}
	var words []string
	for _, literal := range tsStringLiteral.FindAllString(body, -1) {
		word, err := strconv.Unquote(literal)
		if err != nil {
			t.Fatalf("CHECK_CI_CASES_ENDED in %s holds %s, which is no string Go can read: %v", contractsIssuesPath, literal, err)
		}
		words = append(words, word)
	}
	if len(words) == 0 {
		t.Fatalf("CHECK_CI_CASES_ENDED in %s names no case", contractsIssuesPath)
	}
	return words
}
