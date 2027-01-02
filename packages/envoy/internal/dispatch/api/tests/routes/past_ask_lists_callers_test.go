//go:build testhooks

package routes_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/apptest/callerfixture"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const madeAfterTheCut = "one made after the cut"

var pastAskLists = []struct{ of, old, now, missing string }{
	{of: "issue", old: "/api/v1/issues/$issue/asks", now: "/api/v2/issues/$issue/asks", missing: "404 ISSUE_NOT_FOUND"},
	{of: "document", old: "/api/v1/artifacts/$document/asks", now: "/api/v2/artifacts/$document/asks", missing: "404 ARTIFACT_NOT_FOUND"},
}

type pastAsked struct {
	names map[string]string
	asks  map[string]map[string][]string
}

func pastAskedIn(t *testing.T, w *callerfixture.CallerWorld, project, named string) (asked pastAsked, change func()) {
	t.Helper()
	asked = pastAsked{names: map[string]string{
		"issue":    apitest.AsOfIssue(t, w.Handler, map[string]any{"project": project, "title": named}).Key,
		"document": testserver.CreateProjectDocument(t, w.Handler, project, named+".md", "# Plan\n").ID,
	}, asks: map[string]map[string][]string{}}
	owners := map[string]string{"issue": "/api/v1/issues/" + asked.names["issue"], "document": "/api/v1/artifacts/" + asked.names["document"]}
	ask := func(of, question string) string {
		t.Helper()
		return apitest.DecodeBody[model.Ask](t, apitest.AsOfWrite(t, w.Handler, http.MethodPost, owners[of]+"/asks", map[string]any{"question": question, "asked_of": "alice"}, "alice")).ID
	}
	for of := range owners {
		open, answered, resolved := ask(of, "Is it open then?"), ask(of, "Is it answered then?"), ask(of, "Is it resolved then?")
		apitest.AnswerAskV2(t, w.Handler, answered, "alice", map[string]any{"text": "Yes."})
		apitest.AsOfWrite(t, w.Handler, http.MethodPut, "/api/v2/asks/"+resolved+"/state", map[string]any{"state": "resolved", "reason": "Settled."}, "alice")
		asked.asks[of] = map[string][]string{"all": {open, answered, resolved}, "open": {open}, "answered": {answered}, "resolved": {resolved}}
	}
	return asked, func() {
		t.Helper()
		for of := range owners {
			apitest.AnswerAskV2(t, w.Handler, asked.asks[of]["open"][0], "alice", map[string]any{"text": "Later."})
			ask(of, "Is it opened later?")
		}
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

// TestEachCallerReadsTheAsksOfAPastTimeAsInTheOldLists sends each kind of caller to the list of an
// issue's asks and to that of a document's asks at a past time, and to the old list of each: with as_of,
// and with a token that carries the time. Both answer the asks of that time, each with the members that
// the old list gives, or both refuse. Of an issue that does not exist, or was made after that time, the
// old list is empty, and the new one says 404. The lists of one issue and one document are read in every
// state, all others in the state open.
func TestEachCallerReadsTheAsksOfAPastTimeAsInTheOldLists(t *testing.T) {
	t.Parallel()
	for name, server := range map[string]callerfixture.CallerServer{"private projects": {}, "public projects": {Public: true}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := callerfixture.NewCallerReads(t, server, apitest.NewServiceTokenIssuer(t), callerfixture.NewCallerIAP(t), callerfixture.CallerQuiet)
			here, changeHere := pastAskedIn(t, w, apitest.DriveProject, "asked-here")
			there, changeThere := pastAskedIn(t, w, callerfixture.CallerOtherProject, "asked-there")
			cut := apitest.DatabaseCut(t, w.Database)
			w.Cut = cut.String()
			apitest.AwaitDatabasePast(t, w.Database, cut.Time())
			changeHere()
			changeThere()
			late, _ := pastAskedIn(t, w, apitest.DriveProject, "made-later")
			w.Privatize(t)
			missing := map[string]string{"issue": apitest.DriveProject + "-9999", "document": apitest.MissingDocument}
			things := map[string]pastAsked{
				replacedPresent: here, replacedElsewhere: there, madeAfterTheCut: {names: late.names}, replacedMissing: {names: missing},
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
				for thing, asked := range things {
					states := map[string]string{"open": "open"}
					if thing == replacedPresent {
						states = map[string]string{"all": "all", "open": "open", "answered": "answered", "resolved": "all"}
					}
					for _, list := range pastAskLists {
						for _, way := range ways {
							for state, held := range states {
								read := func(address, state string, names map[string]string) (*httptest.ResponseRecorder, string) {
									t.Helper()
									response := sendReplaced(t, w, caller, address+"?state="+state+way, names, "")
									reply := callerfixture.CallerReplyOf(t, "the read", response.Code, response.Header(), strings.NewReader(response.Body.String()), "").String()
									brief, _, _ := strings.Cut(reply, ",")
									return response, brief
								}
								old, was := read(list.old, held, asked.names)
								now, is := read(list.now, state, asked.names)
								what := fmt.Sprintf("%s reads the %s asks of %s, %s%s", caller.Id, state, list.of, thing, way)
								want, stood := asked.asks[list.of][state]
								switch {
								case is == "200" && was == is && stood:
									rows := pastAskRows(t, now)
									oldRows := slices.DeleteFunc(pastAskRows(t, old), func(ask map[string]any) bool { return state != "all" && ask["state"] != state })
									if len(rows) != len(want) || len(oldRows) != len(want) {
										t.Errorf("%s: the old list holds %d and the new one %d, want %d of that time", what, len(oldRows), len(rows), len(want))
										continue
									}
									for index, id := range want {
										if rows[index]["id"] != id || oldRows[index]["id"] != id {
											t.Errorf("%s: ask %d is %v in the old list and %v in the new one, want %s", what, index, oldRows[index]["id"], rows[index]["id"], id)
										}
										for member, value := range oldRows[index] {
											if !reflect.DeepEqual(rows[index][member], value) {
												t.Errorf("%s: %s of ask %s is %v, want %v as in the old list", what, member, id, rows[index][member], value)
											}
										}
									}
									listed[caller.Id]++
								case (thing == madeAfterTheCut || thing == replacedMissing) && list.of == "issue" && was == "200":
									if thing == madeAfterTheCut {
										emptied++
									}
									if is != list.missing || len(pastAskRows(t, old)) != 0 {
										t.Errorf("%s: the old list answers %s and the new one %s %s, want an empty list and %s", what, apitest.CutBody(old.Body.String()), is, apitest.CutBody(now.Body.String()), list.missing)
									}
								case was != is || is == "200":
									t.Errorf("%s: the old list answers %s %s and the new one %s %s, want the same", what, was, apitest.CutBody(old.Body.String()), is, apitest.CutBody(now.Body.String()))
								}
								if thing == madeAfterTheCut {
									if seen, _ := read(list.now, state, here.names); seen.Code == http.StatusOK {
										continue
									}
								}
								if now.Code == http.StatusNotFound && thing != replacedMissing {
									hidden++
									none, _ := read(list.now, state, missing)
									requireAnsweredAsMissing(t, what, now, none, strings.NewReplacer(missing[list.of], asked.names[list.of]))
								}
							}
						}
					}
				}
			}
			for _, id := range []string{"cookie", "session-own", "read-only", "read-only-cut", restrictedMember} {
				if listed[id] == 0 {
					t.Errorf("%s is shown no ask of the past time, so its refusals prove nothing", id)
				}
			}
			if hidden == 0 || emptied == 0 {
				t.Errorf("%d reads were refused as of what does not exist and %d old lists of an issue made later were empty, want some of both", hidden, emptied)
			}
		})
	}
}
