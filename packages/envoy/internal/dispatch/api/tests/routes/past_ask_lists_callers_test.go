//go:build testhooks

package routes_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/apptest/callerfixture"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const madeAfterTheCut = "one made after the cut"

type pastAskList struct {
	of, old, now, missing, refusal string
	emptyWhereMissing              bool
	create                         func(t *testing.T, w *callerfixture.CallerWorld, project, named string) string
}

type pastAsked struct {
	id   string
	asks []string
}

func (list pastAskList) askedIn(t *testing.T, w *callerfixture.CallerWorld, project, named string) (asked pastAsked, change func()) {
	t.Helper()
	asked.id = list.create(t, w, project, named)
	ask := func(question string) string {
		t.Helper()
		address := strings.ReplaceAll(list.old, "$"+list.of, asked.id)
		return apitest.DecodeBody[model.Ask](t, apitest.AsOfWrite(t, w.Handler, http.MethodPost, address, map[string]any{"question": question, "asked_of": "alice"}, "alice")).ID
	}
	open, answered, resolved := ask("Is it open then?"), ask("Is it answered then?"), ask("Is it resolved then?")
	apitest.AnswerAskV2(t, w.Handler, answered, "alice", map[string]any{"text": "Yes."})
	apitest.AsOfWrite(t, w.Handler, http.MethodPut, "/api/v2/asks/"+resolved+"/state", map[string]any{"state": "resolved", "reason": "Settled."}, "alice")
	asked.asks = []string{open, answered, resolved}
	return asked, func() {
		t.Helper()
		apitest.AnswerAskV2(t, w.Handler, open, "alice", map[string]any{"text": "Later."})
		ask("Is it opened later?")
	}
}

func pastAskRows(t *testing.T, response *httptest.ResponseRecorder) []map[string]any {
	t.Helper()
	var rows []map[string]any
	if json.Unmarshal(response.Body.Bytes(), &rows) == nil {
		return rows
	}
	var page struct {
		Items []map[string]any `json:"items"`
		Total int              `json:"total"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil || page.Total != len(page.Items) {
		t.Fatalf("the list %s is no whole page: %v", apitest.CutBody(response.Body.String()), err)
	}
	return page.Items
}

// TestEachCallerReadsTheAsksOfAnIssueAtAPastTimeAsInTheOldList sends each kind of caller to the list of
// an issue's asks at a past time and to the old list: with as_of, and with a token that carries the time.
// Both answer the asks of that time, each with the members that the old list gives, or both refuse. Of an
// issue that does not exist, or was made after that time, the old list is empty, and the new one says 404.
func TestEachCallerReadsTheAsksOfAnIssueAtAPastTimeAsInTheOldList(t *testing.T) {
	t.Parallel()
	requireEachCallerReadsAsInTheOldList(t, asksOfAnIssue("/api/v2/issues/$issue/asks?state=all"))
}

// TestEachCallerReadsTheAsksOfAnIssueInTheListOfAsksAtAPastTime is the same for issue= of the list of asks.
func TestEachCallerReadsTheAsksOfAnIssueInTheListOfAsksAtAPastTime(t *testing.T) {
	t.Parallel()
	requireEachCallerReadsAsInTheOldList(t, asksOfAnIssue("/api/v2/asks?issue=$issue"))
}

// TestEachCallerReadsTheAsksOfADocumentAtAPastTimeAsInTheOldList is the same for the list of the asks of
// a project's document. Of one that does not exist, or was made after that time, both lists say 404.
func TestEachCallerReadsTheAsksOfADocumentAtAPastTimeAsInTheOldList(t *testing.T) {
	t.Parallel()
	requireEachCallerReadsAsInTheOldList(t, asksOfADocument("/api/v2/artifacts/$document/asks?state=all"))
}

// TestEachCallerReadsTheAsksOfADocumentInTheListOfAsksAtAPastTime is the same for artifact= of the list of
// asks.
func TestEachCallerReadsTheAsksOfADocumentInTheListOfAsksAtAPastTime(t *testing.T) {
	t.Parallel()
	requireEachCallerReadsAsInTheOldList(t, asksOfADocument("/api/v2/asks?artifact=$document"))
}

func asksOfAnIssue(now string) pastAskList {
	return pastAskList{
		of: "issue", old: "/api/v1/issues/$issue/asks", now: now,
		missing: apitest.DriveProject + "-9999", refusal: "404 ISSUE_NOT_FOUND", emptyWhereMissing: true,
		create: func(t *testing.T, w *callerfixture.CallerWorld, project, named string) string {
			t.Helper()
			return apitest.AsOfIssue(t, w.Handler, map[string]any{"project": project, "title": named}).Key
		},
	}
}

func asksOfADocument(now string) pastAskList {
	return pastAskList{
		of: "document", old: "/api/v1/artifacts/$document/asks", now: now,
		missing: apitest.MissingDocument, refusal: "404 ARTIFACT_NOT_FOUND",
		create: func(t *testing.T, w *callerfixture.CallerWorld, project, named string) string {
			t.Helper()
			return testserver.CreateProjectDocument(t, w.Handler, project, named+".md", "# Plan\n").ID
		},
	}
}

func requireEachCallerReadsAsInTheOldList(t *testing.T, list pastAskList) {
	t.Helper()
	for name, server := range map[string]callerfixture.CallerServer{"private projects": {}, "public projects": {Public: true}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := callerfixture.NewCallerReads(t, server, apitest.NewServiceTokenIssuer(t), callerfixture.NewCallerIAP(t), callerfixture.CallerQuiet)
			here, changeHere := list.askedIn(t, w, apitest.DriveProject, "asked-here")
			there, changeThere := list.askedIn(t, w, callerfixture.CallerOtherProject, "asked-there")
			cut := apitest.DatabaseCut(t, w.Database)
			w.Cut = cut.String()
			apitest.AwaitDatabasePast(t, w.Database, cut.Time())
			changeHere()
			changeThere()
			late, _ := list.askedIn(t, w, apitest.DriveProject, "made-later")
			w.Privatize(t)
			things := map[string]pastAsked{
				replacedPresent: here, replacedElsewhere: there, madeAfterTheCut: {id: late.id}, replacedMissing: {id: list.missing},
			}
			listed, hidden, emptied := map[string]int{}, 0, 0
			for _, caller := range callerfixture.CapturedCallers() {
				if caller.Only != nil {
					continue
				}
				ways := []string{"&as_of=" + w.Cut}
				if caller.Id == "read-only-cut" {
					ways = append(ways, "")
				}
				for _, way := range ways {
					read := func(address, id string) (*httptest.ResponseRecorder, string) {
						t.Helper()
						response := sendReplaced(t, w, caller, address+way, map[string]string{list.of: id}, "")
						reply := callerfixture.CallerReplyOf(t, "the read", response.Code, response.Header(), strings.NewReader(response.Body.String()), "").String()
						brief, _, _ := strings.Cut(reply, ",")
						return response, brief
					}
					answers := map[string]*httptest.ResponseRecorder{}
					for thing, asked := range things {
						old, was := read(list.old+"?state=all", asked.id)
						now, is := read(list.now, asked.id)
						answers[thing] = now
						what := fmt.Sprintf("%s reads the asks of %s, %s%s", caller.Id, list.of, thing, way)
						switch {
						case is == "200" && was == is && asked.asks != nil:
							requireRowsOfTheOldList(t, what, pastAskRows(t, old), pastAskRows(t, now), asked.asks)
							listed[caller.Id]++
						case list.emptyWhereMissing && asked.asks == nil && was == "200":
							if thing == madeAfterTheCut {
								emptied++
							}
							if is != list.refusal || len(pastAskRows(t, old)) != 0 {
								t.Errorf("%s: the old list answers %s and the new one %s %s, want an empty list and %s", what, apitest.CutBody(old.Body.String()), is, apitest.CutBody(now.Body.String()), list.refusal)
							}
						case was != is || is == "200" || asked.asks == nil && now.Code == http.StatusNotFound && is != list.refusal:
							t.Errorf("%s: the old list answers %s %s and the new one %s %s, want the same", what, was, apitest.CutBody(old.Body.String()), is, apitest.CutBody(now.Body.String()))
						}
					}
					for thing, answer := range answers {
						if thing == replacedMissing || answer.Code != http.StatusNotFound {
							continue
						}
						hidden++
						requireAnsweredAsMissing(t, fmt.Sprintf("%s reads the asks of %s, %s%s", caller.Id, list.of, thing, way), answer, answers[replacedMissing],
							strings.NewReplacer(list.missing, things[thing].id))
					}
				}
			}
			for _, id := range []string{"cookie", "session-own", "read-only", "read-only-cut", restrictedMember} {
				if listed[id] == 0 {
					t.Errorf("%s is shown no ask of the past time, so its refusals prove nothing", id)
				}
			}
			if hidden == 0 || list.emptyWhereMissing && emptied == 0 {
				t.Errorf("%d reads were refused as of what does not exist and %d old lists of an issue made later were empty, want some of each", hidden, emptied)
			}
		})
	}
}

func requireRowsOfTheOldList(t *testing.T, what string, was, is []map[string]any, want []string) {
	t.Helper()
	if len(is) != len(want) || len(was) != len(want) {
		t.Errorf("%s: the old list holds %d and the new one %d, want %d of that time", what, len(was), len(is), len(want))
		return
	}
	for index, id := range want {
		if is[index]["id"] != id || was[index]["id"] != id {
			t.Errorf("%s: ask %d is %v in the old list and %v in the new one, want %s", what, index, was[index]["id"], is[index]["id"], id)
		}
		apitest.RequireSameMembers(t, what+", ask "+id, was[index], is[index], apitest.AddedToAskRows)
	}
}

// TestEachCallerReadsTheAsksOfADocumentOfAnIssueAsInTheOldList sends each kind of caller to artifact= of the
// list of asks with an issue's document, and to document= of the issue's old list. Both answer the asks on
// the document, or both refuse. At a past time artifact= refuses such a document by name.
func TestEachCallerReadsTheAsksOfADocumentOfAnIssueAsInTheOldList(t *testing.T) {
	t.Parallel()
	for name, server := range map[string]callerfixture.CallerServer{"private projects": {}, "public projects": {Public: true}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := callerfixture.NewCallerReads(t, server, apitest.NewServiceTokenIssuer(t), callerfixture.NewCallerIAP(t), callerfixture.CallerQuiet)
			type specAsked struct{ issue, document, ask string }
			askedIn := func(project string) specAsked {
				t.Helper()
				made := apitest.AsOfWrite(t, w.Handler, http.MethodPost, "/api/v2/issues", map[string]any{
					"project": project, "title": "Asked about its spec", "spec": "The quick brown fox", "force": true,
				}, "alice")
				issue := apitest.DecodeBody[struct {
					Key      string `json:"key"`
					Document string `json:"primary_artifact_id"`
				}](t, made)
				ask := func(body map[string]any) string {
					t.Helper()
					return apitest.DecodeBody[model.Ask](t, apitest.AsOfWrite(t, w.Handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", body, "alice")).ID
				}
				ask(map[string]any{"question": "Is it about the issue?", "asked_of": "alice"})
				return specAsked{issue.Key, issue.Document, ask(map[string]any{
					"question": "Is it about the spec?", "asked_of": "alice", "anchor": map[string]any{"artifact": "spec", "quote": "quick"},
				})}
			}
			places := map[string]specAsked{replacedPresent: askedIn(apitest.DriveProject), replacedElsewhere: askedIn(callerfixture.CallerOtherProject)}
			cut := apitest.DatabaseCut(t, w.Database)
			w.Cut = cut.String()
			apitest.AwaitDatabasePast(t, w.Database, cut.Time())
			w.Privatize(t)
			listed, hidden := map[string]int{}, 0
			for _, caller := range callerfixture.CapturedCallers() {
				if caller.Only != nil {
					continue
				}
				for thing, asked := range places {
					read := func(address string) *httptest.ResponseRecorder {
						t.Helper()
						return sendReplaced(t, w, caller, address, map[string]string{"issue": asked.issue, "document": asked.document}, "")
					}
					old, now := read("/api/v1/issues/$issue/asks?state=all&document=$document"), read("/api/v2/asks?artifact=$document")
					past := read("/api/v2/asks?artifact=$document&as_of=" + w.Cut)
					what := fmt.Sprintf("%s reads the asks of the spec of an issue, %s", caller.Id, thing)
					wantNow, wantPast := old.Code, old.Code
					if old.Code == http.StatusOK {
						wantPast = http.StatusBadRequest
						if caller.Id == "read-only-cut" {
							wantNow = http.StatusBadRequest
						}
					}
					if now.Code != wantNow || past.Code != wantPast {
						t.Errorf("%s: the old list answers %d %s, artifact= %d %s, and at a past time %d %s, want %d and %d", what, old.Code,
							apitest.CutBody(old.Body.String()), now.Code, apitest.CutBody(now.Body.String()), past.Code, apitest.CutBody(past.Body.String()), wantNow, wantPast)
						continue
					}
					for _, refused := range []*httptest.ResponseRecorder{now, past} {
						if refused.Code == http.StatusBadRequest {
							apitest.RequireRefused(t, refused, http.StatusBadRequest, "AS_OF_NOT_SERVED", "artifact")
						}
					}
					switch now.Code {
					case http.StatusOK:
						requireRowsOfTheOldList(t, what, pastAskRows(t, old), pastAskRows(t, now), []string{asked.ask})
						listed[caller.Id]++
					case http.StatusNotFound:
						hidden++
					}
				}
			}
			for _, id := range []string{"cookie", "session-own", "read-only", restrictedMember} {
				if listed[id] == 0 {
					t.Errorf("%s is shown no ask of a spec, so its refusals prove nothing", id)
				}
			}
			if hidden == 0 && !server.Public {
				t.Error("no read was refused as of a document that does not exist, want some")
			}
		})
	}
}
