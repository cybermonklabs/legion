//go:build testhooks

package checks_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func ciCheckRefusal(id, rule string) string {
	return ciCheckRefusalOf(id, apitest.CiCheckRun, rule)
}

func ciCheckRefusalOf(id, value, rule string) string {
	return "check " + id + ` (ci_check "` + value + `"): ` + rule
}

const ciCheckSelfDependentRule = "ci_check names merge-bot or merge-window, which proves no check: its run waits on the decision it would gate"

var ciCheckSelfDependentBreaks = []struct {
	ciCheck    string
	markdown   string
	attributes map[string]any
}{
	{
		ciCheck:    checknames.MergeBotCheck,
		markdown:   `negative_control="` + apitest.CiCheckNegativeControl + `" ci_check="` + checknames.MergeBotCheck + `"`,
		attributes: map[string]any{"negative_control": apitest.CiCheckNegativeControl, "ci_check": checknames.MergeBotCheck},
	},
	{
		ciCheck:    checknames.MergeWindowCheck,
		markdown:   `negative_control="` + apitest.CiCheckNegativeControl + `" ci_check="` + checknames.MergeWindowCheck + `"`,
		attributes: map[string]any{"negative_control": apitest.CiCheckNegativeControl, "ci_check": checknames.MergeWindowCheck},
	},
}

var ciCheckBreaks = []struct {
	name       string
	markdown   string
	attributes map[string]any
	rule       string
}{
	{
		name:       "a run",
		markdown:   `run="go test ./..." ` + apitest.CiCheckKept,
		attributes: map[string]any{"run": "go test ./...", "negative_control": apitest.CiCheckNegativeControl, "ci_check": apitest.CiCheckRun},
		rule:       "a check proved by CI carries no run",
	},
	{
		name:       "a when of after_merge",
		markdown:   `when="after_merge" ` + apitest.CiCheckKept,
		attributes: map[string]any{"when": "after_merge", "negative_control": apitest.CiCheckNegativeControl, "ci_check": apitest.CiCheckRun},
		rule:       "ci_check takes when of before_merge",
	},
	{
		name:       "no negative control",
		markdown:   `ci_check="` + apitest.CiCheckRun + `"`,
		attributes: map[string]any{"ci_check": apitest.CiCheckRun},
		rule:       "a check proved by CI names its negative control",
	},
}

// Each rule a check carrying ci_check keeps is refused on every route that writes a document, 400
// INVALID_CI_CHECK naming the block and the rule, never INVALID_OP on the edit route: an issue
// whose spec holds it, a new document, a replacement, an inserted block, a retype setting its
// attributes and a rebuild from markdown. A ci_check naming merge-bot or merge-window is refused
// the same way. Nothing of a refused write is stored, and a check that keeps every rule is written
// and reads back with its ci_check.
func TestEveryDocumentWriteRefusesACICheckThatBreaksARule(t *testing.T) {
	t.Parallel()
	handler, _, broken := testserver.NewBrokenTestServer(t)
	issue := apitest.CreateInteractionIssue(t, handler, "CIC", "CI checks", "A spec\n")
	verification := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.CiCheckBlock("c1", apitest.CiCheckOrdinary))
	id := verification.Artifact.ID
	before := testserver.DocumentMarkdown(t, handler, id)

	refusesEveryWrite := func(t *testing.T, markdown string, attributes map[string]any, refusal func(blockID string) string) {
		t.Helper()
		added := before + "\n" + apitest.CiCheckBlock("c2", markdown)
		want := refusal("c2")
		apitest.RequireRefused(t, apitest.CreateIssueRequest(t, handler, map[string]any{
			"project": "CIC", "title": "Refused", "spec": apitest.CiCheckBlock("c2", markdown),
		}), http.StatusBadRequest, "INVALID_CI_CHECK", want)
		apitest.RequireRefused(t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
			"name": "other.md", "content": apitest.CiCheckBlock("c2", markdown),
		}, "alice"), http.StatusBadRequest, "INVALID_CI_CHECK", want)
		apitest.RequireRefused(t, apitest.UploadVerification(t, handler, issue.Key, added),
			http.StatusBadRequest, "INVALID_CI_CHECK", want)
		apitest.RequireRefused(t, apitest.ApplyOp(t, handler, id, map[string]any{
			"op": "insert", "after": "end", "markdown": apitest.CiCheckBlock("c2", markdown),
		}), http.StatusBadRequest, "INVALID_CI_CHECK", want)
		apitest.RequireRefused(t, apitest.ApplyOpFrom(t, handler, id, apitest.UploadBase(t, handler, id), map[string]any{
			"op": "retype", "block": "c1", "type": "check", "attributes": attributes,
		}), http.StatusBadRequest, "INVALID_CI_CHECK", refusal("c1"))
		broken.FailNextLoad(id)
		apitest.RequireRefused(t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+id+"/rebuild",
			map[string]any{"markdown": added}, "alice"), http.StatusBadRequest, "INVALID_CI_CHECK", want)
		if after := testserver.DocumentMarkdown(t, handler, id); after != before {
			t.Fatalf("verification.md after refused writes = %q, want %q unchanged", after, before)
		}
	}
	for _, test := range ciCheckBreaks {
		t.Run(test.name, func(t *testing.T) {
			refusesEveryWrite(t, test.markdown, test.attributes, func(blockID string) string { return ciCheckRefusal(blockID, test.rule) })
		})
	}
	for _, test := range ciCheckSelfDependentBreaks {
		t.Run("a ci_check of "+test.ciCheck, func(t *testing.T) {
			refusesEveryWrite(t, test.markdown, test.attributes, func(blockID string) string {
				return ciCheckRefusalOf(blockID, test.ciCheck, ciCheckSelfDependentRule)
			})
		})
	}

	if response := apitest.ApplyOp(t, handler, id, map[string]any{
		"op": "insert", "after": "end", "markdown": apitest.CiCheckBlock("c2", apitest.CiCheckKept),
	}); response.Code != http.StatusOK {
		t.Fatalf("insert a check that keeps every rule: status=%d body=%s, want 200", response.Code, response.Body.String())
	}
	if check := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "c2"); check.CICheck != apitest.CiCheckRun {
		t.Fatalf("the written check reads back %+v, want ci_check %q", check, apitest.CiCheckRun)
	}
}

// A check whose ci_check names ci-ok, the verdict over every job of a run, is refused on every
// route that writes a document, 400 INVALID_CI_CHECK naming the block and the rule, and nothing of
// the refused write is stored: the same routes as TestEveryDocumentWriteRefusesACICheckThatBreaksARule.
func TestEveryDocumentWriteRefusesACICheckNamingCIOK(t *testing.T) {
	t.Parallel()
	handler, _, broken := testserver.NewBrokenTestServer(t)
	issue := apitest.CreateInteractionIssue(t, handler, "CIOK", "CI checks naming ci-ok", "A spec\n")
	verification := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.CiCheckBlock("c1", apitest.CiCheckOrdinary))
	id := verification.Artifact.ID
	before := testserver.DocumentMarkdown(t, handler, id)
	const rule = "ci_check names the job that runs the check, never ci-ok, which judges every job of a run and passes on a run that tested nothing"
	for _, ciOK := range []string{"ci-ok", "ci-ok (dispatch)"} {
		t.Run(ciOK, func(t *testing.T) {
			markdown := `negative_control="` + apitest.CiCheckNegativeControl + `" ci_check="` + ciOK + `"`
			added := before + "\n" + apitest.CiCheckBlock("c2", markdown)
			refusal := func(block string) string { return "check " + block + ` (ci_check "` + ciOK + `"): ` + rule }
			want := refusal("c2")
			apitest.RequireRefused(t, apitest.CreateIssueRequest(t, handler, map[string]any{
				"project": "CIOK", "title": "Refused", "spec": apitest.CiCheckBlock("c2", markdown),
			}), http.StatusBadRequest, "INVALID_CI_CHECK", want)
			apitest.RequireRefused(t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
				"name": "other.md", "content": apitest.CiCheckBlock("c2", markdown),
			}, "alice"), http.StatusBadRequest, "INVALID_CI_CHECK", want)
			apitest.RequireRefused(t, apitest.UploadVerification(t, handler, issue.Key, added),
				http.StatusBadRequest, "INVALID_CI_CHECK", want)
			apitest.RequireRefused(t, apitest.ApplyOp(t, handler, id, map[string]any{
				"op": "insert", "after": "end", "markdown": apitest.CiCheckBlock("c2", markdown),
			}), http.StatusBadRequest, "INVALID_CI_CHECK", want)
			apitest.RequireRefused(t, apitest.ApplyOpFrom(t, handler, id, apitest.UploadBase(t, handler, id), map[string]any{
				"op": "retype", "block": "c1", "type": "check",
				"attributes": map[string]any{"negative_control": apitest.CiCheckNegativeControl, "ci_check": ciOK},
			}), http.StatusBadRequest, "INVALID_CI_CHECK", refusal("c1"))
			broken.FailNextLoad(id)
			apitest.RequireRefused(t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+id+"/rebuild",
				map[string]any{"markdown": added}, "alice"), http.StatusBadRequest, "INVALID_CI_CHECK", want)
			if after := testserver.DocumentMarkdown(t, handler, id); after != before {
				t.Fatalf("verification.md after refused writes = %q, want %q unchanged", after, before)
			}
		})
	}
}

// A check holding a result recorded by hand takes a ci_check on every route that writes a
// document: a replacement, a retype and a rebuild each store it, and so does a new block written
// under its id once it is deleted. The earlier result stays listed beside the ci_check, recorded
// against words that have moved, and the check reads as CI's. The rules of ci_check still hold for
// such a check: a ci_check beside a run is refused and stores nothing.
func TestACICheckOnACheckHoldingAResultIsWritten(t *testing.T) {
	t.Parallel()
	handler, _, broken := testserver.NewBrokenTestServer(t)
	issue := apitest.CreateInteractionIssue(t, handler, "CIR", "CI checks", "A spec\n")
	ordinary := apitest.CiCheckBlock("c1", apitest.CiCheckOrdinary)
	verification := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", ordinary)
	id := verification.Artifact.ID
	recorded := testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("c1", "pass", apitest.HeadCommit, nil))
	if recorded.Code != http.StatusCreated {
		t.Fatalf("record a result against c1: status=%d body=%s", recorded.Code, recorded.Body.String())
	}
	result := apitest.DecodeBody[apitest.RecordedResult](t, recorded).Result.ID
	before := testserver.DocumentMarkdown(t, handler, id)

	apitest.RequireRefused(t, apitest.UploadVerification(t, handler, issue.Key, apitest.CiCheckBlock("c1", ciCheckBreaks[0].markdown)),
		http.StatusBadRequest, "INVALID_CI_CHECK", ciCheckRefusal("c1", ciCheckBreaks[0].rule))
	if after := testserver.DocumentMarkdown(t, handler, id); after != before {
		t.Fatalf("verification.md after a refused ci_check beside a run = %q, want %q unchanged", after, before)
	}

	written := func(route string, response *httptest.ResponseRecorder) {
		t.Helper()
		if response.Code < 200 || response.Code > 299 {
			t.Fatalf("%s giving c1 a ci_check: status=%d body=%s, want it written", route, response.Code, response.Body.String())
		}
		check := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "c1")
		if check.CICheck != apitest.CiCheckRun || len(check.Results) != 1 || check.Results[0].ID != result {
			t.Fatalf("after %s c1 reads %+v, want ci_check %q and the result %s it held", route, check, apitest.CiCheckRun, result)
		}
		if moved := check.Results[0].CheckWordsMoved; check.CI == nil || moved == nil || !*moved {
			said := "nothing"
			if moved != nil {
				said = strconv.FormatBool(*moved)
			}
			t.Fatalf("after %s c1 reads ci %+v and its result says check_words_moved %s, want CI's answer and the result moved: it was recorded against c1's words before the ci_check",
				route, check.CI, said)
		}
		if restored := apitest.UploadVerification(t, handler, issue.Key, ordinary); restored.Code != http.StatusCreated {
			t.Fatalf("after %s, take the ci_check off c1: status=%d body=%s, want 201", route, restored.Code, restored.Body.String())
		}
	}
	written("a replacement", apitest.UploadVerification(t, handler, issue.Key, apitest.CiCheckBlock("c1", apitest.CiCheckKept)))
	written("a retype", apitest.ApplyOpFrom(t, handler, id, apitest.UploadBase(t, handler, id), map[string]any{
		"op": "retype", "block": "c1", "type": "check",
		"attributes": map[string]any{"negative_control": apitest.CiCheckNegativeControl, "ci_check": apitest.CiCheckRun},
	}))
	broken.FailNextLoad(id)
	written("a rebuild", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+id+"/rebuild",
		map[string]any{"markdown": apitest.CiCheckBlock("c1", apitest.CiCheckKept)}, "alice"))

	if response := apitest.ApplyOpFrom(t, handler, id, apitest.UploadBase(t, handler, id), map[string]any{"op": "delete", "block": "c1"}); response.Code != http.StatusOK {
		t.Fatalf("delete c1: status=%d body=%s, want 200", response.Code, response.Body.String())
	}
	written("a new block under c1's id", apitest.ApplyOp(t, handler, id, map[string]any{
		"op": "insert", "after": "end", "markdown": apitest.CiCheckBlock("c1", apitest.CiCheckKept),
	}))
}

// A running tree crosses the conversion: an open pull request's head holds a pass and a retracted
// fail that a tester recorded by hand against c1, and c1 then takes ci_check through the documents
// API. The check reads as CI's from the version that carries ci_check: the results route still
// lists both earlier results, each with the check version and digest it was recorded against, and
// neither stands; a further hand result is refused; and the next CI run at the open head stands.
// Taking ci_check off again with other words leaves the earlier results moved. A return to the
// check's first words makes the pass stand at the head as it did before, and the retraction holds.
func TestACheckHoldingHandResultsBecomesCIsAcrossAnOpenPullRequest(t *testing.T) {
	t.Parallel()
	handler, database, rig, _ := testserver.ResultsGitHubCI(t)
	issue := testserver.IssueInRepository(t, handler, "CIG", "acme/widgets", "Converted")
	first := apitest.CiCheckBlock("c1", apitest.CiCheckOrdinary)
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", first)
	apitest.WriteHead(t, database, "acme/widgets", 7, apitest.HeadCommit, "open", issue.Key)
	recordByHand := func(verdict string, fields map[string]any) string {
		t.Helper()
		recorded := testserver.RecordResultAsRole(t, handler, issue.Key, "tester", apitest.ResultBody("c1", verdict, apitest.HeadCommit, fields))
		if recorded.Code != http.StatusCreated {
			t.Fatalf("record a tester's %s against c1: status=%d body=%s, want 201", verdict, recorded.Code, recorded.Body.String())
		}
		return apitest.DecodeBody[apitest.RecordedResult](t, recorded).Result.ID
	}
	withdrawn := recordByHand("fail", map[string]any{"failed": 1})
	if retracted := apitest.RetractAsPerson(t, handler, withdrawn, "The run was against the wrong branch."); retracted.Code != http.StatusCreated {
		t.Fatalf("retract the fail: status=%d body=%s, want 201", retracted.Code, retracted.Body.String())
	}
	prior := recordByHand("pass", nil)

	original := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "c1")
	if original.CI != nil || original.PassStands.Answer != model.PassStandsYes || original.Version == 0 || original.SHA256 == "" {
		t.Fatalf("before the conversion c1 reads %+v, want an ordinary check whose hand pass stands", original)
	}
	history := func(stage string, check displaymodel.CheckBlock, moved bool) {
		t.Helper()
		for _, id := range []string{withdrawn, prior} {
			at := slices.IndexFunc(check.Results, func(result displaymodel.CheckResult) bool { return result.ID == id })
			if at < 0 {
				t.Fatalf("%s: c1 lists %+v, want the earlier result %s listed", stage, check.Results, id)
			}
			result := check.Results[at]
			if result.CheckVersion != original.Version || result.CheckSHA256 != original.SHA256 {
				t.Fatalf("%s: result %s names check version %d and digest %s, want version %d and digest %s, the words it was recorded against",
					stage, id, result.CheckVersion, result.CheckSHA256, original.Version, original.SHA256)
			}
			if result.CheckWordsMoved == nil || *result.CheckWordsMoved != moved {
				t.Fatalf("%s: result %s says check_words_moved %v, want %v", stage, id, result.CheckWordsMoved, moved)
			}
			if (result.Retracted != nil) != (id == withdrawn) {
				t.Fatalf("%s: result %s carries retraction %+v, want one on %s alone", stage, id, result.Retracted, withdrawn)
			}
		}
	}
	history("before the conversion", original, false)

	if converted := apitest.UploadVerification(t, handler, issue.Key, apitest.CiCheckBlock("c1", apitest.CiCheckKept)); converted.Code != http.StatusCreated {
		t.Fatalf("give c1 a ci_check: status=%d body=%s, want 201", converted.Code, converted.Body.String())
	}
	check := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "c1")
	if check.CICheck != apitest.CiCheckRun || check.Version == original.Version || check.SHA256 == original.SHA256 {
		t.Fatalf("after the conversion c1 reads %+v, want ci_check %q at a new version and digest", check, apitest.CiCheckRun)
	}
	history("after the conversion", check, true)
	if check.CI == nil || check.CI.Run != apitest.CiCheckRun || check.PassStands.Answer == model.PassStandsYes {
		t.Fatalf("after the conversion c1 reads ci %+v and pass_stands %+v, want CI's answer for %q and the hand pass not standing: it was recorded against other words",
			check.CI, check.PassStands, apitest.CiCheckRun)
	}

	apitest.DeliverCIRuns(t, rig, "acme/widgets", apitest.HeadCommit, []map[string]any{apitest.CompletedRun(75, apitest.CiCheckRun, "success")})
	read := apitest.ReadResults(t, handler, issue.Key)
	check = apitest.CheckOf(t, read, "c1")
	apitest.AssertCI(t, check, apitest.CiCheckRun, model.CIStatePass, "success", apitest.CiVerdictLineOf("c1", apitest.CiCheckRun, "pass", apitest.HeadCommit))
	apitest.StandsAt(t, read, "c1", "ci-run:75", "the CI run at the open head", model.CommitAtBasis, false)
	if check.PassStands.Answer != model.PassStandsYes || !slices.Equal(check.PassStands.Roles, []string{"ci"}) {
		t.Fatalf("with a CI pass at the open head c1 pass_stands = %+v, want yes from ci", check.PassStands)
	}
	history("with the CI run at the head", check, true)
	refused := testserver.RecordResultAsRole(t, handler, issue.Key, "tester", apitest.ResultBody("c1", "pass", apitest.HeadCommit, nil))
	if code, _ := testserver.RefusalOf(t, refused); refused.Code != http.StatusConflict || code != "CHECK_PROVED_BY_CI" {
		t.Fatalf("a further hand result against c1: status=%d body=%s, want 409 CHECK_PROVED_BY_CI", refused.Code, refused.Body.String())
	}

	reworded := strings.Replace(first, "The server builds at the head.", "The server builds at the head, reworded.", 1)
	if back := apitest.UploadVerification(t, handler, issue.Key, reworded); back.Code != http.StatusCreated {
		t.Fatalf("take the ci_check off c1 with other words: status=%d body=%s, want 201", back.Code, back.Body.String())
	}
	check = apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "c1")
	if check.CICheck != "" || check.CI != nil || check.PassStands.Answer != model.PassStandsNo {
		t.Fatalf("without ci_check and with other words c1 reads %+v, want an ordinary check no pass stands for", check)
	}
	history("without ci_check, under other words", check, true)

	if back := apitest.UploadVerification(t, handler, issue.Key, first); back.Code != http.StatusCreated {
		t.Fatalf("return c1 to its first words: status=%d body=%s, want 201", back.Code, back.Body.String())
	}
	read = apitest.ReadResults(t, handler, issue.Key)
	check = apitest.CheckOf(t, read, "c1")
	if check.CICheck != "" || check.CI != nil || check.PassStands.Answer != model.PassStandsYes {
		t.Fatalf("back at its first words c1 reads %+v, want an ordinary check whose hand pass stands", check)
	}
	history("back at the first words", check, false)
	apitest.StandsAt(t, read, "c1", prior, "the hand pass back at the check's first words", model.CommitAtBasis, false)
}

// A read at a cut judges a check by its words at the cut. c1 holds a pass recorded by hand and then
// takes ci_check: a read at a cut before the conversion reads c1 as an ordinary check, and a read at
// a cut after it reads c1 as CI's, as the present read does, with the earlier pass still listed.
func TestAReadAtACutAfterTheConversionReadsTheCheckAsCIs(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "CIA", "CI checks", "A spec\n")
	owner := "/api/v1/issues/" + issue.Key
	apitest.UploadDocument(t, handler, owner, "verification.md", apitest.CiCheckBlock("c1", apitest.CiCheckOrdinary))
	recorded := testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("c1", "pass", apitest.HeadCommit, nil))
	if recorded.Code != http.StatusCreated {
		t.Fatalf("record a pass against c1: status=%d body=%s, want 201", recorded.Code, recorded.Body.String())
	}
	pass := apitest.DecodeBody[apitest.RecordedResult](t, recorded).Result.ID
	before := testserver.SettledResultsCut(t, database, served)
	if converted := apitest.UploadVerification(t, handler, issue.Key, apitest.CiCheckBlock("c1", apitest.CiCheckKept)); converted.Code != http.StatusCreated {
		t.Fatalf("give c1 a ci_check: status=%d body=%s, want 201", converted.Code, converted.Body.String())
	}
	after := testserver.SettledResultsCut(t, database, served)
	if live := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "c1"); live.CICheck != apitest.CiCheckRun || live.CI == nil {
		t.Fatalf("control: the present read of c1 after the conversion reads %+v, want the check CI proves", live)
	}

	for _, at := range []struct {
		what string
		cut  asof.Cut
		ci   bool
	}{
		{"before the conversion", before, false},
		{"after the conversion", after, true},
	} {
		checks, absent := testserver.ReadChecksAtTheCut(t, handler, owner+"/results", at.cut)
		check, held := checks["c1"]
		if !held || len(check.Results) != 1 || check.Results[0]["id"] != pass {
			t.Fatalf("the read at the cut %s holds c1 %+v, want the pass %s listed", at.what, check, pass)
		}
		for _, pointer := range []string{"/checks/*/ci", "/checks/*/ci_unread"} {
			if named := slices.Contains(strings.Split(absent, ","), pointer); named != at.ci {
				t.Errorf("the read at the cut %s names %q as left out; it names %s: %t, want %t", at.what, absent, pointer, named, at.ci)
			}
		}
	}
}

const ciCheckRecordedRule = "a result recorded by hand against these same words makes this check ordinary, so it does not become CI's; change its words, and the results recorded before stay as its history"

// A read at a cut judges a check carrying ci_check that holds a result recorded by hand against
// its words as the present read does: c1 reads as an ordinary check at the cut, so the read leaves
// out no CI answer for it.
func TestAReadAtACutReadsACICheckHoldingAHandResultAgainstItsWordsAsOrdinary(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "CIP", "CI checks", "A spec\n")
	owner := "/api/v1/issues/" + issue.Key
	verification := apitest.UploadDocument(t, handler, owner, "verification.md", apitest.CiCheckBlock("c1", apitest.CiCheckKept))
	testserver.SettlePendingDocuments(t, database, served)
	version, sum := apitest.IndexedCheckWords(t, database, verification.Artifact.ID, "c1")
	apitest.SeedHandResult(t, database, issue.Key, verification.Artifact.ID, "c1", version, sum)
	cut := testserver.SettledResultsCut(t, database, served)
	if live := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "c1"); live.CICheck != apitest.CiCheckRun || live.CI != nil {
		t.Fatalf("control: the present read of c1 reads %+v, want an ordinary check carrying ci_check %q", live, apitest.CiCheckRun)
	}

	checks, absent := testserver.ReadChecksAtTheCut(t, handler, owner+"/results", cut)
	if check, held := checks["c1"]; !held || len(check.Results) != 1 {
		t.Fatalf("the read at the cut holds c1 %+v, want the hand result listed", check)
	}
	for _, pointer := range []string{"/checks/*/ci", "/checks/*/ci_unread"} {
		if slices.Contains(strings.Split(absent, ","), pointer) {
			t.Errorf("the read at the cut names %q as left out, %s among them; want c1 read as an ordinary check, with no CI answer left out", absent, pointer)
		}
	}
}

// A check that held a result recorded by hand against words carrying ci_check, and then lost the
// ci_check, does not take it back under those words: an upload of the same words is refused 400
// INVALID_CI_CHECK, and so is one that changes only their branches, which the results read counts
// as the same words. Nothing of either refused upload is stored.
func TestACICheckBackUnderTheSameWordsButForBranchesIsRefused(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "CIW", "CI checks", "A spec\n")
	verification := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.CiCheckBlock("c1", apitest.CiCheckKept))
	id := verification.Artifact.ID
	testserver.SettlePendingDocuments(t, database, served)
	version, sum := apitest.IndexedCheckWords(t, database, id, "c1")
	apitest.SeedHandResult(t, database, issue.Key, id, "c1", version, sum)
	if ordinary := apitest.UploadVerification(t, handler, issue.Key, apitest.CiCheckBlock("c1", apitest.CiCheckOrdinary)); ordinary.Code != http.StatusCreated {
		t.Fatalf("take c1's ci_check off: status=%d body=%s, want 201", ordinary.Code, ordinary.Body.String())
	}
	before := testserver.DocumentMarkdown(t, handler, id)

	for _, words := range []struct{ name, attributes string }{
		{"the same words", apitest.CiCheckKept},
		{"the same words but for branches", `branches="main" ` + apitest.CiCheckKept},
	} {
		apitest.RequireRefused(t, apitest.UploadVerification(t, handler, issue.Key, apitest.CiCheckBlock("c1", words.attributes)),
			http.StatusBadRequest, "INVALID_CI_CHECK", ciCheckRefusalOf("c1", apitest.CiCheckRun, ciCheckRecordedRule))
		if after := testserver.DocumentMarkdown(t, handler, id); after != before {
			t.Fatalf("verification.md after the refused upload of %s = %q, want %q unchanged", words.name, after, before)
		}
	}
}

// A write that keeps a check's ci_check and changes only its words is held to the rule of a hand
// result: c1 holds a result recorded by hand against words carrying ci_check, is reworded with its
// ci_check kept, in its body or in an attribute no rule of ci_check reads, which is written, and an
// upload that gives it back the words of the hand result, again with its ci_check kept, is refused
// 400 INVALID_CI_CHECK with nothing of it stored.
func TestACICheckRewordedBackToTheWordsOfAHandResultIsRefused(t *testing.T) {
	t.Parallel()
	recorded := apitest.CiCheckBlock("c1", `surface="cli" `+apitest.CiCheckKept)
	for _, row := range []struct{ name, reworded string }{
		{"its body", strings.Replace(recorded, "The server builds at the head.", "The server builds at each head.", 1)},
		{"its surface", strings.Replace(recorded, `surface="cli"`, `surface="api"`, 1)},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
			issue := apitest.CreateInteractionIssue(t, handler, "CIR", "CI checks", "A spec\n")
			verification := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", recorded)
			id := verification.Artifact.ID
			testserver.SettlePendingDocuments(t, database, served)
			version, sum := apitest.IndexedCheckWords(t, database, id, "c1")
			apitest.SeedHandResult(t, database, issue.Key, id, "c1", version, sum)
			if response := apitest.UploadVerification(t, handler, issue.Key, row.reworded); response.Code != http.StatusCreated {
				t.Fatalf("reword c1 with its ci_check kept: status=%d body=%s, want 201", response.Code, response.Body.String())
			}
			testserver.SettlePendingDocuments(t, database, served)
			before := testserver.DocumentMarkdown(t, handler, id)

			apitest.RequireRefused(t, apitest.UploadVerification(t, handler, issue.Key, recorded),
				http.StatusBadRequest, "INVALID_CI_CHECK", ciCheckRefusalOf("c1", apitest.CiCheckRun, ciCheckRecordedRule))
			if after := testserver.DocumentMarkdown(t, handler, id); after != before {
				t.Fatalf("verification.md after the refused upload = %q, want %q unchanged", after, before)
			}
		})
	}
}

// A hand result is refused as CI's to prove only where the results read finds no result recorded
// by hand against the check's words. c1 carries ci_check and holds a result recorded by hand at the
// version its words last changed in, under a sum the block index has since respelled; c2 holds one
// recorded against its words before a change of its branches alone. The read finds each result
// recorded against its check's words, so each check reads ordinary, and a further hand result
// against each is recorded.
func TestAHandResultIsRecordedOnACheckTheReadFindsOrdinary(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "CIH", "CI checks", "A spec\n")
	c1 := apitest.CiCheckBlock("c1", apitest.CiCheckKept)
	verification := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", c1+"\n"+apitest.CiCheckBlock("c2", apitest.CiCheckKept))
	id := verification.Artifact.ID
	testserver.SettlePendingDocuments(t, database, served)
	c2Version, c2Sum := apitest.IndexedCheckWords(t, database, id, "c2")
	if branched := apitest.UploadVerification(t, handler, issue.Key, c1+"\n"+apitest.CiCheckBlock("c2", `branches="main" `+apitest.CiCheckKept)); branched.Code != http.StatusCreated {
		t.Fatalf("change the branches of c2 alone: status=%d body=%s, want 201", branched.Code, branched.Body.String())
	}
	testserver.SettlePendingDocuments(t, database, served)
	c1Version, _ := apitest.IndexedCheckWords(t, database, id, "c1")
	apitest.SeedHandResult(t, database, issue.Key, id, "c1", c1Version, "the sum of c1's words before the block index respelled them")
	apitest.SeedHandResult(t, database, issue.Key, id, "c2", c2Version, c2Sum)

	read := apitest.ReadResults(t, handler, issue.Key)
	for _, block := range []string{"c1", "c2"} {
		check := apitest.CheckOf(t, read, block)
		if len(check.Results) != 1 || check.Results[0].CheckWordsMoved == nil || *check.Results[0].CheckWordsMoved || check.CI != nil {
			t.Fatalf("control: %s reads %+v, want an ordinary check whose hand result was recorded against its words", block, check)
		}
		recorded := testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody(block, "pass", apitest.HeadCommit, nil))
		if recorded.Code != http.StatusCreated {
			t.Errorf("a further hand result against %s, which reads ordinary: status=%d body=%s, want 201", block, recorded.Code, recorded.Body.String())
		}
	}
}

// A block another writer left breaking a rule - a browser's, which settlement repairs - refuses no
// write that leaves it as it is: an edit of another block and a replacement that carries it on
// unchanged are both written. A write that changes it is held to the rules.
func TestAnEditBesideABrokenCICheckIsNotRefused(t *testing.T) {
	t.Parallel()
	documents, handler, _ := testserver.BrowserDocumentService(t)
	issue := apitest.CreateInteractionIssue(t, handler, "CIB", "CI checks", "A spec\n")
	verification := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", "Intro.\n\n"+apitest.CiCheckBlock("c1", apitest.CiCheckOrdinary))
	id := verification.Artifact.ID
	apitest.WriteBrowserDocument(t, documents, id, "Intro.\n\n"+apitest.CiCheckBlock("c1", ciCheckBreaks[0].markdown))

	if response := apitest.ApplyOp(t, handler, id, map[string]any{"op": "replace", "find": "Intro.", "with": "Introduction."}); response.Code != http.StatusOK {
		t.Fatalf("an edit beside the broken check: status=%d body=%s, want 200", response.Code, response.Body.String())
	}
	current := testserver.DocumentMarkdown(t, handler, id)
	if !strings.Contains(current, `ci_check="`+apitest.CiCheckRun+`"`) || !strings.Contains(current, "Introduction.") {
		t.Fatalf("verification.md after the edit = %q, want the edit beside the broken check", current)
	}
	if response := apitest.UploadVerification(t, handler, issue.Key, strings.Replace(current, "Introduction.", "Intro again.", 1)); response.Code != http.StatusCreated {
		t.Fatalf("a replacement carrying the broken check on: status=%d body=%s, want 201", response.Code, response.Body.String())
	}

	apitest.RequireRefused(t, apitest.ApplyOpFrom(t, handler, id, apitest.UploadBase(t, handler, id), map[string]any{
		"op": "retype", "block": "c1", "type": "check",
		"attributes": map[string]any{"run": "go test ./internal/...", "negative_control": apitest.CiCheckNegativeControl, "ci_check": apitest.CiCheckRun},
	}), http.StatusBadRequest, "INVALID_CI_CHECK", ciCheckRefusal("c1", ciCheckBreaks[0].rule))
}

// A check carrying neither ci_check nor a run, one whose ci_check is blank, which names no
// check run, and one whose run and negative control carry spaces around them store and take a
// result as every check did before ci_check: the spaces the rules trim from what they read stay
// in what the results read shows (spec R7). None of them carries ci_repo, and the results read
// serves none for any of them.
func TestACheckWithNeitherCICheckNorRunStoresAsToday(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "CIN", "Ordinary checks", "A spec\n")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
		":::check{#c1}\nThe server builds at the head.\n:::\n\n"+apitest.CiCheckBlock("c2", `run="go test ./..." ci_check=" "`)+"\n"+
			apitest.CiCheckBlock("c3", `run="  go test ./...  " negative_control=" Break it. "`))
	read := apitest.ReadResults(t, handler, issue.Key)
	if check := apitest.CheckOf(t, read, "c1"); check.CICheck != "" || check.Run != "" || check.NegativeControl != "" || check.When != "before_merge" {
		t.Fatalf("the bare check reads %+v, want no ci_check, run or negative control, when before_merge", check)
	}
	if check := apitest.CheckOf(t, read, "c2"); strings.TrimSpace(check.CICheck) != "" || check.Run != "go test ./..." {
		t.Fatalf("the check with a blank ci_check reads %+v, want its run and a blank ci_check", check)
	}
	if check := apitest.CheckOf(t, read, "c3"); check.Run != "  go test ./...  " || check.NegativeControl != " Break it. " {
		t.Fatalf("the check with spaced attributes reads %+v, want its run and negative control as written", check)
	}
	served := servedCheckMembers(t, handler, issue.Key)
	for _, id := range []string{"c1", "c2", "c3"} {
		requireCheckMember(t, served, id, "ci_repo", "")
	}
	for _, id := range []string{"c1", "c2", "c3"} {
		if recorded := testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody(id, "pass", apitest.HeadCommit, nil)); recorded.Code != http.StatusCreated {
			t.Fatalf("record a result against %s: status=%d body=%s, want 201", id, recorded.Code, recorded.Body.String())
		}
	}
}

type ciCheckRefusalEvent struct {
	BlockID   string `json:"block_id"`
	Reason    string `json:"reason"`
	BlockType string `json:"block_type"`
}

func ciCheckRefusalEvents(t *testing.T, handler http.Handler, issueKey string) []ciCheckRefusalEvent {
	t.Helper()
	var found []ciCheckRefusalEvent
	for _, event := range apitest.IssueEventsOfType(t, handler, issueKey, "block.invalid") {
		var payload ciCheckRefusalEvent
		if err := json.Unmarshal(event.Payload, &payload); err != nil {
			t.Fatalf("decode block.invalid payload %s: %v", event.Payload, err)
		}
		found = append(found, payload)
	}
	return found
}

// A browser peer's write is never refused, so the room's settlement refuses it: each check block
// the peer wrote with a ci_check that breaks a rule - a run, a when of after_merge, no negative
// control, and a ci_check naming merge-bot or merge-window - reads back without its ci_check, and
// one block.invalid names the block, the rule and block_type check. A check keeping every rule
// keeps its ci_check, and so does c1, whose result was recorded by hand against its words from
// before the ci_check. A second settlement, after the peer edits elsewhere, repairs nothing again.
func TestSettlementRefusesEachBrokenCICheckABrowserPeerWrites(t *testing.T) {
	t.Parallel()
	documents, handler, _ := testserver.BrowserDocumentService(t)
	issue := apitest.CreateInteractionIssue(t, handler, "CIS", "CI checks", "A spec\n")
	verification := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.CiCheckBlock("c1", apitest.CiCheckOrdinary))
	id := verification.Artifact.ID
	if recorded := testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("c1", "pass", apitest.HeadCommit, nil)); recorded.Code != http.StatusCreated {
		t.Fatalf("record a result against c1: status=%d body=%s", recorded.Code, recorded.Body.String())
	}
	written := []string{apitest.CiCheckBlock("c1", apitest.CiCheckKept)}
	var want []ciCheckRefusalEvent
	for index, test := range ciCheckBreaks {
		blockID := "c" + string(rune('2'+index))
		written = append(written, apitest.CiCheckBlock(blockID, test.markdown))
		want = append(want, ciCheckRefusalEvent{BlockID: blockID, Reason: test.rule, BlockType: "check"})
	}
	for index, test := range ciCheckSelfDependentBreaks {
		blockID := "c" + string(rune('6'+index))
		written = append(written, apitest.CiCheckBlock(blockID, test.markdown))
		want = append(want, ciCheckRefusalEvent{BlockID: blockID, Reason: ciCheckSelfDependentRule, BlockType: "check"})
	}
	written = append(written, apitest.CiCheckBlock("c5", apitest.CiCheckKept))
	apitest.WriteBrowserDocument(t, documents, id, strings.Join(written, "\n"))

	assertSettled := func(stage string) {
		t.Helper()
		if err := documents.SettleIssueDocuments(context.Background(), issue.Key); err != nil {
			t.Fatalf("%s: settle the issue's documents: %v", stage, err)
		}
		if got := ciCheckRefusalEvents(t, handler, issue.Key); !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: block.invalid events = %+v, want %+v", stage, got, want)
		}
		read := apitest.ReadResults(t, handler, issue.Key)
		for _, blockID := range []string{"c2", "c3", "c4", "c6", "c7"} {
			if check := apitest.CheckOf(t, read, blockID); check.CICheck != "" {
				t.Fatalf("%s: %s reads %+v, want it without its ci_check", stage, blockID, check)
			}
		}
		for _, blockID := range []string{"c1", "c5"} {
			if check := apitest.CheckOf(t, read, blockID); check.CICheck != apitest.CiCheckRun {
				t.Fatalf("%s: %s reads %+v, want its ci_check %q kept", stage, blockID, check, apitest.CiCheckRun)
			}
		}
		if text := testserver.DocumentMarkdown(t, handler, id); strings.Count(text, "ci_check=") != 2 {
			t.Fatalf("%s: verification.md = %q, want the ci_checks of c1 and c5 alone", stage, text)
		}
	}
	assertSettled("the browser's write settled")

	apitest.WriteBrowserDocument(t, documents, id, testserver.DocumentMarkdown(t, handler, id)+"\nLater.\n")
	assertSettled("an edit elsewhere settled")
}

const ciRepoWidgets = `ci_repo="acme/widgets"`

const ciRepoRuleRepository = "ci_repo names one GitHub repository as owner/repo"

func ciRepoRefusal(id, repo, rule string) string {
	return "check " + id + ` (ci_repo "` + repo + `"): ` + rule
}

var ciRepoBreaks = []struct {
	name       string
	repo       string
	markdown   string
	attributes map[string]any
	rule       string
}{
	{
		name:       "an owner alone",
		repo:       "acme",
		markdown:   apitest.CiCheckKept + ` ci_repo="acme"`,
		attributes: map[string]any{"negative_control": apitest.CiCheckNegativeControl, "ci_check": apitest.CiCheckRun, "ci_repo": "acme"},
		rule:       ciRepoRuleRepository,
	},
	{
		name:       "a path past the name",
		repo:       "acme/widgets/extra",
		markdown:   apitest.CiCheckKept + ` ci_repo="acme/widgets/extra"`,
		attributes: map[string]any{"negative_control": apitest.CiCheckNegativeControl, "ci_check": apitest.CiCheckRun, "ci_repo": "acme/widgets/extra"},
		rule:       ciRepoRuleRepository,
	},
	{
		name:       "a name of ..",
		repo:       "acme/..",
		markdown:   apitest.CiCheckKept + ` ci_repo="acme/.."`,
		attributes: map[string]any{"negative_control": apitest.CiCheckNegativeControl, "ci_check": apitest.CiCheckRun, "ci_repo": "acme/.."},
		rule:       ciRepoRuleRepository,
	},
}

// Each rule of ci_repo is refused on every route that writes a document, as each rule of a check
// CI proves is (TestEveryDocumentWriteRefusesACICheckThatBreaksARule): 400 INVALID_CI_CHECK
// naming the block, its ci_repo and the rule. Nothing of a refused write is stored, and a check
// whose ci_check and ci_repo keep every rule reads back under this build's own manifest.
func TestEveryDocumentWriteRefusesACIRepoThatBreaksARule(t *testing.T) {
	t.Parallel()
	handler, _, broken := testserver.NewBrokenTestServer(t)
	issue := apitest.CreateInteractionIssue(t, handler, "CIP", "CI repositories", "A spec\n")
	verification := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.CiCheckBlock("c1", apitest.CiCheckOrdinary))
	id := verification.Artifact.ID
	before := testserver.DocumentMarkdown(t, handler, id)

	for _, test := range ciRepoBreaks {
		t.Run(test.name, func(t *testing.T) {
			added := before + "\n" + apitest.CiCheckBlock("c2", test.markdown)
			want := ciRepoRefusal("c2", test.repo, test.rule)
			apitest.RequireRefused(t, apitest.CreateIssueRequest(t, handler, map[string]any{
				"project": "CIP", "title": "Refused", "spec": apitest.CiCheckBlock("c2", test.markdown),
			}), http.StatusBadRequest, "INVALID_CI_CHECK", want)
			apitest.RequireRefused(t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
				"name": "other.md", "content": apitest.CiCheckBlock("c2", test.markdown),
			}, "alice"), http.StatusBadRequest, "INVALID_CI_CHECK", want)
			apitest.RequireRefused(t, apitest.UploadVerification(t, handler, issue.Key, added),
				http.StatusBadRequest, "INVALID_CI_CHECK", want)
			apitest.RequireRefused(t, apitest.ApplyOp(t, handler, id, map[string]any{
				"op": "insert", "after": "end", "markdown": apitest.CiCheckBlock("c2", test.markdown),
			}), http.StatusBadRequest, "INVALID_CI_CHECK", want)
			apitest.RequireRefused(t, apitest.ApplyOpFrom(t, handler, id, apitest.UploadBase(t, handler, id), map[string]any{
				"op": "retype", "block": "c1", "type": "check", "attributes": test.attributes,
			}), http.StatusBadRequest, "INVALID_CI_CHECK", ciRepoRefusal("c1", test.repo, test.rule))
			broken.FailNextLoad(id)
			apitest.RequireRefused(t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+id+"/rebuild",
				map[string]any{"markdown": added}, "alice"), http.StatusBadRequest, "INVALID_CI_CHECK", want)
			if after := testserver.DocumentMarkdown(t, handler, id); after != before {
				t.Fatalf("verification.md after refused writes = %q, want %q unchanged", after, before)
			}
		})
	}

	if response := apitest.ApplyOp(t, handler, id, map[string]any{
		"op": "insert", "after": "end", "markdown": apitest.CiCheckBlock("c2", apitest.CiCheckKept+" "+ciRepoWidgets),
	}); response.Code != http.StatusOK {
		t.Fatalf("insert a check whose ci_check and ci_repo keep every rule: status=%d body=%s, want 200", response.Code, response.Body.String())
	}

	checks := servedCheckMembers(t, handler, issue.Key)
	requireCheckMember(t, checks, "c2", "ci_repo", `"acme/widgets"`)
	requireCheckMember(t, checks, "c2", "ci_check", `"`+apitest.CiCheckRun+`"`)
	requireCheckMember(t, checks, "c1", "ci_repo", "")
}

// This build creates ci_repo in a document that holds none. The repository scope survives edits
// beside the check and removal of CI derivation, while a malformed repository stays refused.
func TestThisBuildHoldsTheCIRepoRulesInADocumentThatHoldsOne(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "CIT", "Check repositories", "A spec\n")
	verification := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
		"Intro.\n\n"+apitest.CiCheckBlock("c1", apitest.CiCheckKept))
	id := verification.Artifact.ID
	before := testserver.DocumentMarkdown(t, handler, id)
	withRepo := before + "\n" + apitest.CiCheckBlock("c2", apitest.CiCheckKept+" "+ciRepoWidgets)
	if response := apitest.UploadVerification(t, handler, issue.Key, withRepo); response.Code != http.StatusCreated {
		t.Fatalf("this build adding ci_repo to a document that holds none: status=%d body=%s, want 201", response.Code, response.Body.String())
	}
	if response := apitest.ApplyOp(t, handler, id, map[string]any{"op": "replace", "find": "Intro.", "with": "Introduction."}); response.Code != http.StatusOK {
		t.Fatalf("edit beside scoped check: status=%d body=%s", response.Code, response.Body.String())
	}
	if response := apitest.ApplyOpFrom(t, handler, id, apitest.UploadBase(t, handler, id), map[string]any{
		"op": "retype", "block": "c2", "type": "check",
		"attributes": map[string]any{"run": "Read the source head.", "negative_control": apitest.CiCheckNegativeControl, "ci_repo": "acme/widgets"},
	}); response.Code != http.StatusOK {
		t.Fatalf("remove CI derivation while retaining applicability: status=%d body=%s", response.Code, response.Body.String())
	}
	held := testserver.DocumentMarkdown(t, handler, id)
	if !strings.Contains(held, "Introduction.") {
		t.Fatalf("the unrelated edit was lost: %s", held)
	}
	requireCheckMember(t, servedCheckMembers(t, handler, issue.Key), "c2", "ci_repo", `"acme/widgets"`)
	requireCheckMember(t, servedCheckMembers(t, handler, issue.Key), "c2", "ci_check", "")
	apitest.RequireRefused(t,
		apitest.UploadVerification(t, handler, issue.Key, strings.Replace(held, ciRepoWidgets, `ci_repo="acme"`, 1)),
		http.StatusBadRequest, "INVALID_CI_CHECK", ciRepoRefusal("c2", "acme", ciRepoRuleRepository))
	if after := testserver.DocumentMarkdown(t, handler, id); after != held {
		t.Fatalf("a refused write changed the document: %q, want %q", after, held)
	}
}

// Settlement validates repository scope independently: an ordinary check keeps its valid
// scope, a malformed repository is removed, and removing broken CI derivation leaves
// valid scope intact. A second settlement repairs nothing again.
func TestSettlementRefusesEachBrokenCIRepoABrowserPeerWrites(t *testing.T) {
	t.Parallel()
	documents, handler, _ := testserver.BrowserDocumentService(t)
	issue := apitest.CreateInteractionIssue(t, handler, "CIU", "CI repositories", "A spec\n")
	verification := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.CiCheckBlock("c1", apitest.CiCheckOrdinary))
	id := verification.Artifact.ID
	want := []ciCheckRefusalEvent{
		{BlockID: "c2", Reason: ciRepoRuleRepository, BlockType: "check"},
		{BlockID: "c3", Reason: ciCheckBreaks[0].rule, BlockType: "check"},
	}
	settle := func(stage string) {
		t.Helper()
		if err := documents.SettleIssueDocuments(context.Background(), issue.Key); err != nil {
			t.Fatalf("%s: settle the issue's documents: %v", stage, err)
		}
	}
	assertSettled := func(stage string) {
		t.Helper()
		if got := ciCheckRefusalEvents(t, handler, issue.Key); !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: block.invalid events = %+v, want %+v", stage, got, want)
		}
		checks := servedCheckMembers(t, handler, issue.Key)
		requireCheckMember(t, checks, "c2", "ci_repo", "")
		for _, blockID := range []string{"c1", "c3"} {
			requireCheckMember(t, checks, blockID, "ci_repo", `"acme/widgets"`)
		}
		requireCheckMember(t, checks, "c1", "ci_check", "")
		requireCheckMember(t, checks, "c2", "ci_check", `"`+apitest.CiCheckRun+`"`)
		requireCheckMember(t, checks, "c3", "ci_check", "")
		requireCheckMember(t, checks, "c4", "ci_check", `"`+apitest.CiCheckRun+`"`)
		requireCheckMember(t, checks, "c4", "ci_repo", `"acme/widgets"`)
		if text := testserver.DocumentMarkdown(t, handler, id); strings.Count(text, "ci_repo=") != 3 || strings.Count(text, "ci_check=") != 2 {
			t.Fatalf("%s: verification.md = %q, want c1, c3 and c4 scoped, and c2 and c4 CI-derived", stage, text)
		}
	}

	apitest.WriteBrowserDocument(t, documents, id, strings.Join([]string{
		apitest.CiCheckBlock("c1", apitest.CiCheckOrdinary+" "+ciRepoWidgets),
		apitest.CiCheckBlock("c2", apitest.CiCheckKept+` ci_repo="acme"`),
		apitest.CiCheckBlock("c3", ciCheckBreaks[0].markdown+" "+ciRepoWidgets),
		apitest.CiCheckBlock("c4", apitest.CiCheckKept+" "+ciRepoWidgets),
	}, "\n"))
	settle("the browser's write")
	assertSettled("the browser's write settled")

	apitest.WriteBrowserDocument(t, documents, id, testserver.DocumentMarkdown(t, handler, id)+"\nLater.\n")
	settle("an edit elsewhere")
	assertSettled("an edit elsewhere settled")
}
