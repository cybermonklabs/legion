//go:build testhooks

package checks_test

import (
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var resultAddresses = []struct {
	name   string
	inBody bool
}{{"the issue's address", false}, {"/results", true}}

// resultWriteAt is where a result is sent and what is sent: the issue stands in the path of its own address,
// and in the body at /results.
func resultWriteAt(inBody, dry bool, issue string, body map[string]any) (path string, sent map[string]any) {
	old := "results"
	if _, carried := body["carried_from"]; carried {
		old = "result-carries"
	}
	switch {
	case !inBody && dry:
		return "/api/v2/issues/" + issue + "/" + old + "/dry-run", body
	case !inBody:
		return "/api/v2/issues/" + issue + "/" + old, body
	}
	sent = maps.Clone(body)
	sent["issue"] = issue
	if dry {
		return "/api/v2/results?dry_run=true", sent
	}
	return "/api/v2/results", sent
}

// storedResults are the results recorded on the issue with their events, in the order of their events, without what
// names one issue, one result or one instant.
func storedResults(t *testing.T, database *store.Store, issue string) []string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select (to_jsonb(r) - array['id', 'issue_key', 'check_issue_key', 'check_artifact_id', 'created_at', 'recorded_at', 'event_seq',
			'attempt_id', 'project_key', 'target_project_keys', 'copied_project_keys'])::text || ' ' ||
			coalesce((select e.type || ' ' || (e.payload - array['result_id', 'issue', 'check_issue', 'check_artifact_id', 'attempt_id'])::text || ' by ' || e.actor::text
				from events e where e.type = 'result.recorded' and e.payload->>'result_id' = r.id::text), 'no event')
		from check_results r where r.issue_key = $1 order by r.event_seq`, issue)
	if err != nil {
		t.Fatalf("read the results of %s: %v", issue, err)
	}
	stored, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the results of %s: %v", issue, err)
	}
	for index, row := range stored {
		stored[index] = strings.ReplaceAll(row, issue, "the issue")
	}
	return stored
}

type recordedRow struct {
	Line       string         `json:"line"`
	RoleNotice string         `json:"role_notice"`
	Result     map[string]any `json:"result"`
}

func issueWithChecks(t *testing.T, handler http.Handler, project, title string) string {
	t.Helper()
	issue := apitest.CreateInteractionIssue(t, handler, project, title, "spec").Key
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", apitest.TwoChecks)
	return issue
}

func TestAResultThatNamesItsIssueInItsBodyIsStoredAsAtTheIssuesAddress(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	written, lines := map[bool][]string{}, map[bool][]string{}
	for at, address := range resultAddresses {
		issue := issueWithChecks(t, handler, []string{"PATH", "BODY"}[at], "Recorded results")
		for index, fields := range []map[string]any{
			{"surface": "cli", "run": "go test ./...\r\n", "observed": "It passed.\r\nEach case ran."},
			{"verdict": "fail", "failed": 2, "skipped": 1, "excluded": 3, "observed": "Two cases failed.", "request_id": "step/abc-1"},
			{"verdict": "fail", "ran": false, "request_id": "step/abc-1"},
			{"check": "k2", "commit": apitest.MergeCommit, "run": "curl https://example.com", "run_branch": "main"},
		} {
			body := apitest.ResultBody("k1", "pass", apitest.HeadCommit, fields)
			body["actor"] = apitest.SessionActor()
			path, sent := resultWriteAt(address.inBody, false, issue, body)
			answer := apitest.DecodeBody[recordedRow](t, apitest.WantStatus(t, fmt.Sprintf("write %d at %s", index, address.name),
				apitest.SessionRequest(t, handler, http.MethodPost, path, sent), http.StatusCreated))
			lines[address.inBody] = append(lines[address.inBody], answer.Line, strings.ReplaceAll(answer.RoleNotice, issue, "the issue"))
			read := apitest.DecodeBody[map[string]any](t, apitest.WantStatus(t, "read the result",
				apitest.DispatchRequest(t, handler, http.MethodGet, fmt.Sprintf("/api/v2/results/%s", answer.Result["id"]), nil, "alice"), http.StatusOK))
			if address.inBody && !reflect.DeepEqual(read, answer.Result) {
				t.Errorf("write %d answers the result\n\t%v\nwant it as GET /api/v2/results/{id} answers it\n\t%v", index, answer.Result, read)
			}
		}
		written[address.inBody] = storedResults(t, database, issue)
	}
	if len(written[false]) != 4 || !strings.Contains(written[false][0], "result.recorded") || strings.Contains(written[false][0], `\r`) {
		t.Fatalf("the issue's address stored %q, want four results, each with its event, and line feeds alone", written[false])
	}
	if !slices.Equal(written[true], written[false]) {
		t.Errorf("/results stored\n\t%s\nwant what the issue's address stores\n\t%s", strings.Join(written[true], "\n\t"), strings.Join(written[false], "\n\t"))
	}
	if !slices.Equal(lines[true], lines[false]) {
		t.Errorf("/results answers the lines\n\t%q\nwant those of the issue's address\n\t%q", lines[true], lines[false])
	}
}

func TestAResultThatNamesItsIssueInItsBodyIsRefusedAsAtTheIssuesAddress(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := issueWithChecks(t, handler, "TEST", "Refused results")
	for _, refused := range []struct {
		name, issue string
		fields      map[string]any
		status      int
		code        string
		recordAlone bool
	}{
		{name: "an issue that does not exist", issue: "TEST-999", status: http.StatusNotFound, code: "ISSUE_NOT_FOUND"},
		{name: "a check that the document does not hold", fields: map[string]any{"check": "k9"}, status: http.StatusBadRequest, code: "UNKNOWN_CHECK"},
		{name: "another verdict", fields: map[string]any{"verdict": "maybe"}, status: http.StatusBadRequest, code: "RESULT_INPUT"},
		{name: "no verdict", fields: map[string]any{"verdict": ""}, status: http.StatusBadRequest, code: "RESULT_INPUT"},
		{name: "a short commit", fields: map[string]any{"commit": "1111111"}, status: http.StatusBadRequest, code: "RESULT_INPUT"},
		{name: "a negative count", fields: map[string]any{"failed": -1}, status: http.StatusBadRequest, code: "RESULT_INPUT"},
		{name: "a request of another form", fields: map[string]any{"request_id": "abc"}, status: http.StatusBadRequest, code: "RESULT_INPUT"},
		{name: "a branch that is none", fields: map[string]any{"run_branch": "a branch"}, status: http.StatusBadRequest, code: "RESULT_INPUT"},
		{name: "a pass with a failed case", fields: map[string]any{"failed": 1}, status: http.StatusBadRequest, code: "RESULT_CONTRADICTS"},
		{name: "a pass that did not run", fields: map[string]any{"ran": false}, status: http.StatusBadRequest, code: "RESULT_CONTRADICTS"},
		{name: "a pass with no negative control", fields: map[string]any{"negative_control": " "}, status: http.StatusBadRequest, code: "NEGATIVE_CONTROL_REQUIRED"},
		{name: "a bearer that names no session", fields: map[string]any{"actor": nil}, status: http.StatusBadRequest, code: "ACTOR_KIND"},
		{name: "a screenshot that is no document", fields: map[string]any{"screenshots": []string{"nothing"}}, status: http.StatusBadRequest, code: "RESULT_INPUT", recordAlone: true},
	} {
		t.Run(refused.name, func(t *testing.T) {
			for _, dry := range []bool{false, true} {
				if dry && refused.recordAlone {
					continue
				}
				said := map[bool]string{}
				for _, address := range resultAddresses {
					body := apitest.ResultBody("k1", "pass", apitest.HeadCommit, map[string]any{"actor": apitest.SessionActor()})
					maps.Copy(body, refused.fields)
					on := issue
					if refused.issue != "" {
						on = refused.issue
					}
					path, sent := resultWriteAt(address.inBody, dry, on, body)
					answer := apitest.SessionRequest(t, handler, http.MethodPost, path, sent)
					code, message := testserver.RefusalOf(t, answer)
					if answer.Code != refused.status || code != refused.code {
						t.Errorf("%s (dry run %t) answers %d %.300s, want %d %s", address.name, dry, answer.Code, answer.Body, refused.status, refused.code)
					}
					said[address.inBody] = message
				}
				if said[true] != said[false] {
					t.Errorf("/results (dry run %t) says %q, want the words of the issue's address, %q", dry, said[true], said[false])
				}
			}
		})
	}
	if stored := storedResults(t, database, issue); len(stored) != 0 {
		t.Errorf("the refused writes stored %q, want none", stored)
	}
}

func TestAResultWriteWithoutAMemberThatItNeedsIsRefused(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := issueWithChecks(t, handler, "TEST", "Results without a member")
	for _, member := range []string{"issue", "check", "commit"} {
		for name, change := range map[string]func(map[string]any){
			"left out": func(body map[string]any) { delete(body, member) },
			"null":     func(body map[string]any) { body[member] = nil },
			"empty":    func(body map[string]any) { body[member] = "" },
			"a number": func(body map[string]any) { body[member] = 1 },
		} {
			_, body := resultWriteAt(true, false, issue, apitest.ResultBody("k1", "pass", apitest.HeadCommit, map[string]any{"actor": apitest.SessionActor()}))
			change(body)
			want := "INVALID_INPUT"
			if name == "empty" && member != "issue" {
				want = "RESULT_INPUT"
			}
			answer := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/results", body)
			if code, message := testserver.RefusalOf(t, answer); answer.Code != http.StatusBadRequest || code != want || !strings.Contains(message, member) {
				t.Errorf("%s %s: %d %s %q, want 400 %s that names it", member, name, answer.Code, code, message, want)
			}
		}
	}
	if stored := storedResults(t, database, issue); len(stored) != 0 {
		t.Errorf("the refused writes stored %q, want none", stored)
	}
}

func TestAClosedIssueTakesAnAfterMergeResultAloneAtBothAddresses(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	for at, address := range resultAddresses {
		issue := issueWithChecks(t, handler, []string{"PATH", "BODY"}[at], "A closed issue at "+address.name)
		apitest.WantStatus(t, "close "+issue, apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue,
			map[string]any{"status": "done"}, "alice"), http.StatusOK)
		write := func(check string, dry bool) *httptest.ResponseRecorder {
			path, sent := resultWriteAt(address.inBody, dry, issue, apitest.ResultBody(check, "pass", apitest.MergeCommit, nil))
			return apitest.DispatchRequest(t, handler, http.MethodPost, path, sent, "alice")
		}
		apitest.RequireRefused(t, write("k1", false), http.StatusConflict, "ISSUE_CLOSED", "k1", "before_merge")
		apitest.WantStatus(t, "the dry run of a before_merge check at "+address.name, write("k1", true), http.StatusOK)
		apitest.WantStatus(t, "an after_merge result at "+address.name, write("k2", false), http.StatusCreated)
		if stored := storedResults(t, database, issue); len(stored) != 1 || !strings.Contains(stored[0], `"k2"`) {
			t.Errorf("%s stored %q, want the after_merge result alone", address.name, stored)
		}
	}
}

func TestACarriedPassIsStoredAlikeAtBothAddresses(t *testing.T) {
	t.Parallel()
	written := map[bool][]string{}
	for _, address := range resultAddresses {
		r := testserver.NewCarryRig(t, apitest.TwoChecks)
		r.CarrySourceResult(t, apitest.FormerA, "pass")
		r.WriteHead(t, apitest.MarksOwnRepo, 70, apitest.CarryIssue, apitest.PushOf(apitest.FormerA, apitest.FormerB, 10))
		send := func(dry bool, from string) *httptest.ResponseRecorder {
			path, sent := resultWriteAt(address.inBody, dry, apitest.CarryIssue, carryBody(from, apitest.FormerB))
			return apitest.BearerRequest(t, r.Handler, http.MethodPost, path, sent)
		}
		apitest.RequireRefused(t, send(false, apitest.FormerC), http.StatusConflict, "CARRY_SOURCE_NOT_IN_PULL_REQUEST", apitest.FormerC)
		apitest.RequireRefused(t, send(true, apitest.FormerC), http.StatusConflict, "CARRY_SOURCE_NOT_IN_PULL_REQUEST", apitest.FormerC)
		dry := apitest.DecodeBody[recordedRow](t, apitest.WantStatus(t, "the dry run at "+address.name, send(true, apitest.FormerA), http.StatusOK))
		r.RequireNoCarryWrite(t)
		carried := apitest.DecodeBody[recordedRow](t, apitest.WantStatus(t, "the carry at "+address.name, send(false, apitest.FormerA), http.StatusCreated))
		if dry.Line != carried.Line || dry.Result != nil || carried.Result["carried_from"] != apitest.FormerA {
			t.Errorf("%s: the dry run answers %+v, and the carry %+v, want the same line, and the result of the carry alone", address.name, dry, carried)
		}
		requireCarryAt(t, r.Handler, apitest.FormerB, carried.Result["id"].(string))
		written[address.inBody] = storedResults(t, r.Database, apitest.CarryIssue)
	}
	if len(written[false]) != 2 || !slices.Equal(written[true], written[false]) {
		t.Errorf("/results stored\n\t%s\nwant the pass and its carry as the issue's address stores them\n\t%s", strings.Join(written[true], "\n\t"), strings.Join(written[false], "\n\t"))
	}
}

func TestACarriedPassGivesNoWordsOfItsOwn(t *testing.T) {
	t.Parallel()
	r := testserver.NewCarryRig(t, apitest.TwoChecks)
	r.CarrySourceResult(t, apitest.FormerA, "pass")
	r.WriteHead(t, apitest.MarksOwnRepo, 70, apitest.CarryIssue, apitest.PushOf(apitest.FormerA, apitest.FormerB, 10))
	for _, dry := range []bool{true, false} {
		send := func(fields map[string]any, without ...string) *httptest.ResponseRecorder {
			body := carryBody(apitest.FormerA, apitest.FormerB)
			maps.Copy(body, fields)
			for _, member := range without {
				delete(body, member)
			}
			path, sent := resultWriteAt(true, dry, apitest.CarryIssue, body)
			return apitest.BearerRequest(t, r.Handler, http.MethodPost, path, sent)
		}
		for member, value := range map[string]any{
			"verdict": "fail", "surface": "cli", "run": "go test", "run_branch": "main", "observed": "It passed.", "negative_control": "A control.",
			"failed": 1, "skipped": 1, "excluded": 1, "request_id": "step/abc", "ran": true,
			"carried_from": "", "reason": "two\nlines",
		} {
			apitest.RequireRefused(t, send(map[string]any{member: value}), http.StatusBadRequest, "RESULT_INPUT", member)
		}
		apitest.RequireRefused(t, send(map[string]any{"carried_from": apitest.FormerB}), http.StatusBadRequest, "RESULT_INPUT", "carried_from")
		apitest.RequireRefused(t, send(nil, "reason"), http.StatusBadRequest, "RESULT_INPUT", "reason")
		apitest.RequireRefused(t, send(map[string]any{"verdict": "pass", "negative_control": "A control."}, "carried_from"), http.StatusBadRequest, "RESULT_INPUT", "reason", "carried_from")
		r.RequireNoCarryWrite(t)
		apitest.WantStatus(t, "a carry that says that it is a pass", send(map[string]any{"verdict": "pass"}), map[bool]int{true: http.StatusOK, false: http.StatusCreated}[dry])
	}
}

func TestADryRunOfAResultStoresNothing(t *testing.T) {
	t.Parallel()
	rig := testserver.NewDelegationAPIRig(t)
	issue := issueWithChecks(t, rig.Handler, "ACME", "A result that is tried")
	tables := func() string {
		t.Helper()
		var held string
		if err := rig.Database.Pool.QueryRow(t.Context(), `
			select format('%s results, %s events, %s kept answers', (select count(*) from check_results), (select count(*) from events),
				(select count(*) from request_keys))`).Scan(&held); err != nil {
			t.Fatal(err)
		}
		return held
	}
	body := apitest.ResultBody("k1", "pass", apitest.HeadCommit, map[string]any{"observed": "It passed."})
	path, sent := resultWriteAt(true, true, issue, body)
	key := uuid.NewString()
	bySession := maps.Clone(sent)
	bySession["actor"] = apitest.SessionActor()
	before := tables()
	for who, answer := range map[string]*httptest.ResponseRecorder{
		"a person":                      apitest.PressedAs(t, rig.Handler, http.MethodPost, path, sent, "alice", nil, key),
		"a session":                     apitest.PressedAs(t, rig.Handler, http.MethodPost, path, bySession, "agent-token", nil, key),
		"a token that may only compute": rig.Send(t, http.MethodPost, path, sent, key),
	} {
		tried := apitest.DecodeBody[map[string]any](t, apitest.WantStatus(t, "the dry run of "+who, answer, http.StatusOK))
		if line, _ := tried["line"].(string); len(tried) != 1 || !strings.HasPrefix(line, "- Check k1 (before_merge): pass at "+apitest.HeadCommit) || !strings.HasSuffix(line, "It passed.") {
			t.Errorf("the dry run of %s answers %v, want the line of the result and nothing else", who, tried)
		}
	}
	if after := tables(); after != before {
		t.Errorf("after the dry runs the store holds %s, want %s as before", after, before)
	}
	write, sent := resultWriteAt(true, false, issue, body)
	apitest.RequireRefused(t, rig.Send(t, http.MethodPost, write, sent, ""), http.StatusForbidden, apitest.DelegationOnlyCode)
	apitest.WantStatus(t, "the person's write under the key of the dry run", apitest.PressedAs(t, rig.Handler, http.MethodPost, write, sent, "alice", nil, key), http.StatusCreated)
	if stored := storedResults(t, rig.Database, issue); len(stored) != 1 {
		t.Errorf("the issue holds %q, want the one result that was recorded", stored)
	}
}

func TestAResultSentAgainUnderItsKeyIsStoredOnce(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue, other := issueWithChecks(t, handler, "KEY", "A repeated result"), issueWithChecks(t, handler, "ELSE", "Another issue under the key")
	key, refusedKey := uuid.NewString(), uuid.NewString()
	write := func(key string, inBody bool, issue, verdict string) *httptest.ResponseRecorder {
		path, sent := resultWriteAt(inBody, false, issue, apitest.ResultBody("k1", verdict, apitest.HeadCommit, map[string]any{"actor": apitest.SessionActor()}))
		return apitest.PressedAs(t, handler, http.MethodPost, path, sent, "agent-token", nil, key)
	}
	first := apitest.WantStatus(t, "the first write", write(key, true, issue, "pass"), http.StatusCreated)
	apitest.RequireAnswerAgain(t, "the same write under its key", first, write(key, true, issue, "pass"))
	for name, changed := range map[string]*httptest.ResponseRecorder{
		"another result":                    write(key, true, issue, "fail"),
		"the result on another issue":       write(key, true, other, "pass"),
		"the result at the issue's address": write(key, false, issue, "pass"),
	} {
		if changed.Code != http.StatusUnprocessableEntity || apitest.ResponseCode(t, changed) != contracts.IdempotencyKeyReused {
			t.Errorf("%s under the key answers %d %s, want 422 %s", name, changed.Code, changed.Body, contracts.IdempotencyKeyReused)
		}
	}
	refused := write(refusedKey, true, issue, "maybe")
	apitest.RequireRefused(t, refused, http.StatusBadRequest, "RESULT_INPUT", "verdict")
	apitest.RequireAnswerAgain(t, "the same refused write under its key", refused, write(refusedKey, true, issue, "maybe"))
	if stored := append(storedResults(t, database, issue), storedResults(t, database, other)...); len(stored) != 1 {
		t.Errorf("the writes under one key stored %q, want one result", stored)
	}
}

func TestAResultIsRecordedOnTheIssueThatItsBodyNames(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	parent := issueWithChecks(t, handler, "TEST", "The issue that holds the checks")
	child := apitest.CreateInteractionIssue(t, handler, "TEST", "The issue that records", "spec").Key
	apitest.WantStatus(t, "place the issue", apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v2/issues/"+child, map[string]any{"parent": parent}, "alice"), http.StatusOK)
	_, sent := resultWriteAt(true, false, child, apitest.ResultBody("k1", "pass", apitest.HeadCommit, map[string]any{
		"role": "tester", "undeclared": "a member that the write leaves out",
	}))
	recorded := apitest.DecodeBody[struct {
		Result struct {
			IssueKey      string `json:"issue_key"`
			CheckIssueKey string `json:"check_issue_key"`
			Role          string
			Actor         model.Actor
		}
	}](t, apitest.WantStatus(t, "record on the child", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/results", sent, "alice"), http.StatusCreated)).Result
	if recorded.IssueKey != child || recorded.CheckIssueKey != parent || recorded.Role != "" || recorded.Actor.ID != "alice" {
		t.Errorf("the result is %+v, want one of %s by alice with no role, for the check of %s", recorded, child, parent)
	}
}
