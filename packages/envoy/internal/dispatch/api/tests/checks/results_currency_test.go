//go:build testhooks

package checks_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/checkkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

type rawCheckResults struct {
	Issue  string `json:"issue"`
	Checks []struct {
		BlockID string                       `json:"block_id"`
		When    string                       `json:"when"`
		Text    string                       `json:"text"`
		Results []map[string]json.RawMessage `json:"results"`
	} `json:"checks"`
}

func readRawResults(t *testing.T, handler http.Handler, issue, at string) rawCheckResults {
	t.Helper()
	target := "/api/v1/issues/" + issue + "/results"
	if at != checkkit.NoCommitNamedForTest {
		target += "?at=" + at
	}
	response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read %s: status=%d body=%s", target, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[rawCheckResults](t, response)
}

func rawResult(t *testing.T, read rawCheckResults, blockID, resultID string) map[string]json.RawMessage {
	t.Helper()
	for _, check := range read.Checks {
		if check.BlockID != blockID {
			continue
		}
		for _, result := range check.Results {
			var id string
			if err := json.Unmarshal(result["id"], &id); err == nil && id == resultID {
				return result
			}
		}
	}
	t.Fatalf("check %s holds no result %s", blockID, resultID)
	return nil
}

func currencyIs(
	t *testing.T, read rawCheckResults, blockID, resultID, what, stands string, moved, retracted bool, want string,
) {
	t.Helper()
	result := rawResult(t, read, blockID, resultID)
	var commitStands model.ResultCommitStands
	if err := json.Unmarshal(result["commit_stands"], &commitStands); err != nil || commitStands.Answer != stands {
		t.Fatalf("%s: commit_stands=%s, want answer %q", what, result["commit_stands"], stands)
	}
	if got, want := string(result["check_words_moved"]), fmt.Sprint(moved); got != want {
		t.Fatalf("%s: check_words_moved=%s, want %s", what, got, want)
	}
	if _, held := result["retracted"]; held != retracted {
		t.Fatalf("%s: retracted=%s, want a retraction %v", what, result["retracted"], retracted)
	}
	raw, held := result["currency"]
	switch {
	case want == "" && held:
		t.Errorf("%s: currency=%s, want the key left out", what, raw)
	case want != "" && !held:
		t.Errorf("%s: currency left out, want %q", what, want)
	case want != "" && string(raw) != fmt.Sprintf("%q", want):
		t.Errorf("%s: currency=%s, want %q", what, raw, want)
	}
}

// If this test fails because it is brittle, delete it.
func TestEachResultAnswersTheCurrencyOfTheClientBeforeTheResultsContract(t *testing.T) {
	t.Parallel()
	handler, database := testserver.ResultsGitHub(t, map[string]bool{"acme/widgets": true},
		func(string, string) string { return "diverged" })
	issue := testserver.IssueInRepository(t, handler, "RESCW", "acme/widgets", "Currency")
	owner := "/api/v1/issues/" + issue.Key
	apitest.UploadDocument(t, handler, owner, "verification.md", siblingChecks)
	apitest.WriteHead(t, database, "acme/widgets", 7, apitest.HeadCommit, "open", issue.Key)

	first := apitest.DecodeBody[apitest.RecordedResult](t, testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil)))
	currencyIs(t, readRawResults(t, handler, issue.Key, checkkit.NoCommitNamedForTest), "k1", first.Result.ID,
		"a result at the open head", model.CommitAtBasis, false, false, "current")

	apitest.WriteHead(t, database, "acme/widgets", 7, apitest.NewHeadCommit, "open", issue.Key)
	moved := apitest.DecodeBody[apitest.RecordedResult](t, testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("k1", "pass", apitest.NewHeadCommit, nil)))
	failed := apitest.DecodeBody[apitest.RecordedResult](t, testserver.RecordResult(t, handler, issue.Key,
		apitest.ResultBody("k3", "fail", apitest.NewHeadCommit, map[string]any{"failed": 1})))
	read := readRawResults(t, handler, issue.Key, checkkit.NoCommitNamedForTest)
	currencyIs(t, read, "k1", first.Result.ID,
		"a result at the head a push replaced", model.CommitOtherCommit, false, false, "older")
	currencyIs(t, read, "k1", moved.Result.ID,
		"a result at the new head", model.CommitAtBasis, false, false, "current")
	currencyIs(t, read, "k3", failed.Result.ID,
		"a fail at the new head", model.CommitAtBasis, false, false, "current")

	apitest.UploadDocument(t, handler, owner, "verification.md", siblingChecksReworded)
	read = readRawResults(t, handler, issue.Key, checkkit.NoCommitNamedForTest)
	currencyIs(t, read, "k1", moved.Result.ID,
		"a result at the head under words that moved", model.CommitAtBasis, true, false, "older")
	currencyIs(t, read, "k1", first.Result.ID,
		"a result at another commit under words that moved", model.CommitOtherCommit, true, false, "older")
	if response := apitest.RetractAsPerson(t, handler, moved.Result.ID, "The run was against the wrong branch."); response.Code != http.StatusCreated {
		t.Fatalf("retract %s: status=%d body=%s", moved.Result.ID, response.Code, response.Body.String())
	}
	currencyIs(t, readRawResults(t, handler, issue.Key, checkkit.NoCommitNamedForTest), "k1", moved.Result.ID,
		"a retracted result at the head under words that moved", model.CommitAtBasis, true, true, "older")
	currencyIs(t, read, "k3", failed.Result.ID,
		"the sibling check's result", model.CommitAtBasis, false, false, "current")
	apitest.UploadDocument(t, handler, owner, "verification.md", siblingChecks)

	retractedAtHead := apitest.DecodeBody[apitest.RecordedResult](t, testserver.RecordResult(t, handler, issue.Key,
		apitest.ResultBody("k3", "pass", apitest.NewHeadCommit, nil)))
	for _, id := range []string{retractedAtHead.Result.ID, first.Result.ID} {
		if response := apitest.RetractAsPerson(t, handler, id, "The run was against the wrong branch."); response.Code != http.StatusCreated {
			t.Fatalf("retract %s: status=%d body=%s", id, response.Code, response.Body.String())
		}
	}
	read = readRawResults(t, handler, issue.Key, checkkit.NoCommitNamedForTest)
	currencyIs(t, read, "k3", retractedAtHead.Result.ID,
		"a retracted result at the head", model.CommitAtBasis, false, true, "")
	currencyIs(t, read, "k1", first.Result.ID,
		"a retracted result at another commit", model.CommitOtherCommit, false, true, "older")
	currencyIs(t, read, "k3", failed.Result.ID,
		"the fail at the head beside the retractions", model.CommitAtBasis, false, false, "current")

	pinned := readRawResults(t, handler, issue.Key, apitest.NewHeadCommit)
	currencyIs(t, pinned, "k1", moved.Result.ID,
		"a result at the commit the reader named", model.CommitAtBasis, false, true, "")
	currencyIs(t, pinned, "k1", first.Result.ID,
		"a result at another commit than the one the reader named", model.CommitOtherCommit, false, true, "")
}

func TestAResultDispatchCannotPlaceAnswersNoCurrency(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.ResultsGitHub(t, map[string]bool{"acme/widgets": true},
		func(string, string) string { return "diverged" })

	hidden := testserver.IssueInRepository(t, handler, "RESCX", "acme/hidden", "Unreadable")
	owner := "/api/v1/issues/" + hidden.Key
	apitest.UploadDocument(t, handler, owner, "verification.md", siblingChecks)
	unplaced := apitest.DecodeBody[apitest.RecordedResult](t, testserver.RecordResult(t, handler, hidden.Key, apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil)))
	currencyIs(t, readRawResults(t, handler, hidden.Key, checkkit.NoCommitNamedForTest), "k1", unplaced.Result.ID,
		"a result of a repository the App cannot read", model.CommitUnknown, false, false, "")
	apitest.UploadDocument(t, handler, owner, "verification.md", siblingChecksReworded)
	currencyIs(t, readRawResults(t, handler, hidden.Key, checkkit.NoCommitNamedForTest), "k1", unplaced.Result.ID,
		"a result of a repository the App cannot read, under words that moved", model.CommitUnknown, true, false, "")

	loose := apitest.CreateInteractionIssue(t, handler, "RESCZ", "No repository", "A spec\n")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+loose.Key, "verification.md", siblingChecks)
	nowhere := apitest.DecodeBody[apitest.RecordedResult](t, testserver.RecordResult(t, handler, loose.Key, apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil)))
	currencyIs(t, readRawResults(t, handler, loose.Key, checkkit.NoCommitNamedForTest), "k1", nowhere.Result.ID,
		"a result of an issue with no repository", model.CommitOtherCommit, false, false, "older")
}

func TestCurrencyAndTheGateAgreeOnEveryResultState(t *testing.T) {
	t.Parallel()
	unmoved, moved := false, true
	rows := []struct {
		commit            string
		wordsMoved        *bool
		currency          string
		retractedCurrency string
		passStands        string
	}{
		{"absent", nil, "", "", "no"},
		{"absent", &unmoved, "", "", "no"},
		{"absent", &moved, "", "", "no"},
		{"", nil, "", "", "no"},
		{"", &unmoved, "", "", "no"},
		{"", &moved, "", "", "no"},
		{"at_basis", nil, "", "", "no"},
		{"at_basis", &unmoved, "current", "", "yes"},
		{"at_basis", &moved, "older", "older", "no"},
		{"other_commit", nil, "", "", "no"},
		{"other_commit", &unmoved, "older", "older", "no"},
		{"other_commit", &moved, "older", "older", "no"},
		{"unknown", nil, "", "", "no"},
		{"unknown", &unmoved, "", "", "unknown"},
		{"unknown", &moved, "", "", "no"},
	}
	for _, row := range rows {
		for _, retracted := range []bool{false, true} {
			for _, verdict := range []string{"pass", "fail"} {
				words := "absent"
				if row.wordsMoved != nil {
					words = fmt.Sprint(*row.wordsMoved)
				}
				t.Run(fmt.Sprintf("commit=%s/moved=%s/retracted=%t/%s", row.commit, words, retracted, verdict), func(t *testing.T) {
					result := displaymodel.CheckResult{Verdict: verdict, Role: "tester", CheckWordsMoved: row.wordsMoved}
					if row.commit != "absent" {
						result.CommitStands = &model.ResultCommitStands{Answer: row.commit}
					}
					wantCurrency, wantPass := row.currency, row.passStands
					if retracted {
						result.Retracted = &model.CheckResultRetracted{}
						wantCurrency = row.retractedCurrency
					}
					if verdict != "pass" || retracted {
						wantPass = "no"
					}
					currency := issues.CompatibilityCurrencyForTest(result)
					if currency != wantCurrency {
						t.Errorf("currency=%q, want %q", currency, wantCurrency)
					}
					gate := checkkit.PassStandsOfForTest(displaymodel.CheckBlock{Results: []displaymodel.CheckResult{result}}, checkkit.ComparisonForTest{})
					if gate.Answer != wantPass {
						t.Errorf("pass_stands=%q, want %q", gate.Answer, wantPass)
					}
					if (gate.Answer == model.PassStandsYes) != (verdict == "pass" && currency == model.CurrencyCurrent) {
						t.Errorf("pass_stands=%q disagrees with verdict=%q currency=%q", gate.Answer, verdict, currency)
					}
				})
			}
		}
	}
}
