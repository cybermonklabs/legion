//go:build testhooks

package inbox_test

import (
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

type listedMarks struct {
	Items []json.RawMessage `json:"items"`
	Total int               `json:"total"`
}

func (rig seenRig) marksList(t *testing.T, query url.Values) (listedMarks, string) {
	t.Helper()
	response := rig.send(t, http.MethodGet, "/api/v2/me/marks?"+query.Encode(), nil)
	apitest.RequireTaken(t, "GET /api/v2/me/marks?"+query.Encode(), response, http.StatusOK)
	return apitest.DecodeBody[listedMarks](t, response), response.Body.String()
}

func markIDs(t *testing.T, items []json.RawMessage) []string {
	t.Helper()
	ids := []string{}
	for _, item := range items {
		var mark struct{ ID string }
		if err := json.Unmarshal(item, &mark); err != nil {
			t.Fatalf("decode the mark %s: %v", item, err)
		}
		ids = append(ids, mark.ID)
	}
	return ids
}

// TestTheMarksListAnswersANamedTargetWithNoMarkInItsDefaultState names in one list, of each kind, a target that is gone, one
// of a project that the reader never reads, one of the private project, which the reader reads at first and their agent's
// token does not name, one of the public project and one that the reader marked. A target that the caller reads comes back at
// its place, in the state that the route of one mark answers for it, and no other target is in the items or in the total. An
// agent session is never told to be gone: the person gets the default state of every one, and their agent of those it reads.
func TestTheMarksListAnswersANamedTargetWithNoMarkInItsDefaultState(t *testing.T) {
	t.Parallel()
	rig := newSeenRig(t)
	const publicSession, privateSession, closedSession, closedProject = "s-open", "s-hidden", "s-closed", "VAULT"
	apitest.CreateTestProject(t, rig.handler, closedProject)
	apitest.SeedExec(t, rig.database, "three sessions that nobody marked", `insert into session_projects (session_id, project_key) values ($1, $2), ($3, $4), ($5, $6)`,
		publicSession, countsPublicProject, privateSession, countsPrivateProject, closedSession, closedProject)
	apitest.SeedExec(t, rig.database, "their people", `insert into session_owners (session_id, login) values ($1, 'carol'), ($2, 'alice'), ($3, 'alice')`,
		publicSession, privateSession, closedSession)
	type target struct{ private, closed, public, marked string }
	targets := map[string]*target{"issue": {}, "artifact": {}, "thread": {}, "message": {}, "ask": {}, "answer": {}, "agent": {privateSession, closedSession, publicSession, seenSessions[countsPublicProject]}}
	place := func(project string, of func(*target) *string) {
		t.Helper()
		issue := rig.issue(t, project)
		ask := apitest.CreateAnswerListAsk(t, rig.handler, issue, "Who lights the "+seenWords[project]+"?")
		apitest.AnswerPartAsk(t, rig.handler, ask, "alice", nil, "Carol does.")
		*of(targets["issue"]), *of(targets["ask"]) = issue, ask.ID
		*of(targets["artifact"]) = testserver.CreateIssueDocument(t, rig.handler, issue, "Notes", "# Notes\n\nStep one.\n").ID
		*of(targets["thread"]) = apitest.CreateThreadComment(t, rig.handler, issue, map[string]any{"body": "Is it lit?"}, "alice").ID
		*of(targets["answer"]) = strconv.FormatInt(apitest.AnswerEventIDsOf(t, rig.database, ask.ID)[0], 10)
	}
	place(countsPrivateProject, func(of *target) *string { return &of.private })
	place(closedProject, func(of *target) *string { return &of.closed })
	place(countsPublicProject, func(of *target) *string { return &of.public })
	place(countsPublicProject, func(of *target) *string { return &of.marked })
	sent := apitest.PostAgentMessage(t, rig.handler, closedSession, map[string]any{"body": "Is it lit?", "delivery": "aside"}, seenReader)
	apitest.RequireTaken(t, "the reader's direct message to "+closedSession, sent, http.StatusCreated)
	targets["message"] = &target{rig.direct(t, countsPrivateProject), apitest.DecodeBody[struct{ ID string }](t, sent).ID, rig.direct(t, countsPublicProject), rig.direct(t, countsPublicProject)}
	targets["thread"].marked = rig.comments(t, "/api/v1/issues/"+targets["issue"].marked+"/comments", "lamp", map[string]any{})
	rig.dismiss(t, "a direct message to an agent", targets["message"].marked)
	deleted := testserver.CreateIssueDocument(t, rig.handler, targets["issue"].public, "Plan", "# Plan\n\nStep one.\n").ID
	apitest.MarkDeleted(t, rig.database, deleted, 1)
	apitest.RequireTaken(t, "mark one target of each kind", rig.send(t, http.MethodPatch, "/api/v2/me/marks", map[string]any{"items": []map[string]any{
		seenMark("issue", targets["issue"].marked, map[string]any{"pinned": true}),
		seenMark("artifact", targets["artifact"].marked, map[string]any{"read_version": 1}),
		seenMark("ask", targets["ask"].marked, map[string]any{"snoozed_until": "2100-01-01T00:00:00Z"}),
		seenMark("answer", targets["answer"].marked, map[string]any{"agreed": true}),
		seenMark("agent", targets["agent"].marked, map[string]any{"pinned": true}),
	}}), http.StatusOK)
	rig.makePrivate(t)
	testserver.MakeProjectPrivate(t, rig.database, rig.deps, closedProject)

	gone := map[string][]string{"issue": {countsPublicProject + "-9999"}, "artifact": {uuid.NewString(), deleted}, "thread": {uuid.NewString(), "no-id"},
		"message": {uuid.NewString()}, "ask": {uuid.NewString()}, "answer": {"999999999", "no-number"}, "agent": {"no-such-session"}}
	require := func(rig seenRig, when string, reads bool) {
		t.Helper()
		person := rig.asAgent == nil
		for kind, target := range targets {
			named := append([]string{target.private, target.closed, target.marked}, append(slices.Clone(gone[kind]), target.public, target.public)...)
			want := []string{target.marked, target.public}
			hidden := []string{target.closed}
			if reads {
				want = slices.Insert(want, 0, target.private)
			} else {
				hidden = append(hidden, target.private)
			}
			if kind == "agent" && person {
				want = slices.Compact(slices.Clone(named))
			}
			page, body := rig.marksList(t, url.Values{"kind": {kind}, "ids": {strings.Join(named, ",")}})
			if got := markIDs(t, page.Items); !slices.Equal(got, want) || page.Total != len(want) {
				t.Errorf("%s, the %s marks by id are %v, total %d, want %v: %s", when, kind, got, page.Total, want, body)
				continue
			}
			for index, id := range want {
				if kind == "answer" {
					var mark struct {
						Agreed bool
						AskID  string `json:"ask_id"`
					}
					if err := json.Unmarshal(page.Items[index], &mark); err != nil || mark.Agreed != (id == target.marked) || mark.AskID == "" {
						t.Errorf("%s, the answer %s is listed as %s (%v), want its ask and agreed: %t", when, id, page.Items[index], err, id == target.marked)
					}
					continue
				}
				one := rig.send(t, http.MethodGet, "/api/v2/me/marks/"+kind+"/"+id, nil)
				apitest.RequireTaken(t, when+", the one mark on the "+kind, one, http.StatusOK)
				if want := strings.TrimSpace(one.Body.String()); string(page.Items[index]) != want {
					t.Errorf("%s, the %s %s is listed as %s, want the state that the route of one mark answers, %s", when, kind, id, page.Items[index], want)
				}
			}
			if last, _ := rig.marksList(t, url.Values{"kind": {kind}, "ids": {strings.Join(named, ",")}, "limit": {"1"}, "offset": {strconv.Itoa(len(want) - 1)}}); last.Total != len(want) || !slices.Equal(markIDs(t, last.Items), want[len(want)-1:]) {
				t.Errorf("%s, the last page of the %s marks is %v, total %d, want %s of %d", when, kind, markIDs(t, last.Items), last.Total, want[len(want)-1], len(want))
			}
			for _, id := range hidden {
				_, alone := rig.marksList(t, url.Values{"kind": {kind}, "ids": {id}})
				if _, absent := rig.marksList(t, url.Values{"kind": {kind}, "ids": {gone[kind][0]}}); strings.ReplaceAll(alone, `"`+id+`"`, `"`+gone[kind][0]+`"`) != absent {
					t.Errorf("%s, the hidden %s %s is answered %s, and one that is gone %s, want the same", when, kind, id, alone, absent)
				}
			}
			if kindless, body := rig.marksList(t, url.Values{"ids": {strings.Join(named, ",")}}); !slices.Contains(markIDs(t, kindless.Items), target.marked) || slices.Contains(markIDs(t, kindless.Items), target.public) {
				t.Errorf("%s, the marks by the ids of each %s and no kind are %s, want the stored ones alone, with %s", when, kind, body, target.marked)
			}
		}
		for has, want := range map[string][]string{"pinned": {targets["issue"].marked}, "unread_replies": {}} {
			if page, body := rig.marksList(t, url.Values{"kind": {"issue"}, "ids": {targets["issue"].public + "," + targets["issue"].marked}, "has": {has}}); !slices.Equal(markIDs(t, page.Items), want) || page.Total != len(want) {
				t.Errorf("%s, the issue marks by id with has=%s are %s, want %v", when, has, body, want)
			}
		}
	}
	require(rig, "while the reader reads both projects", true)
	require(rig.agent(t), "their agent for "+countsPublicProject, false)
	rig.revoke(t)
	require(rig, "after the reader lost "+countsPrivateProject, false)
}

// TestADeletedThreadIsPutAwayThroughTheMarks deletes the comment that begins a thread. The thread keeps its row, so the list
// names it still, and the same list of marks puts it away and back.
func TestADeletedThreadIsPutAwayThroughTheMarks(t *testing.T) {
	t.Parallel()
	rig := newSeenRig(t)
	issue := rig.issue(t, countsPublicProject)
	thread := rig.comments(t, "/api/v1/issues/"+issue+"/comments", "lamp", map[string]any{})
	apitest.DeleteThreadComment(t, rig.handler, thread, seenReader)
	stored := func() (mark struct {
		Dismissed bool
		Version   int64
	}) {
		t.Helper()
		page, body := rig.marksList(t, url.Values{"kind": {"thread"}, "ids": {thread}})
		if len(page.Items) != 1 || json.Unmarshal(page.Items[0], &mark) != nil {
			t.Fatalf("the deleted thread is listed as %s, want its one mark", body)
		}
		return mark
	}
	for _, dismissed := range []bool{true, false} {
		answer := rig.send(t, http.MethodPatch, "/api/v2/me/marks", map[string]any{"items": []map[string]any{
			seenMark("thread", thread, map[string]any{"dismissed": dismissed, "version": stored().Version}),
			seenMark("issue", issue, map[string]any{"pinned": dismissed}),
		}})
		apitest.RequireTaken(t, "mark the deleted thread and its issue", answer, http.StatusOK)
		if updated := apitest.DecodeBody[struct{ Updated int }](t, answer).Updated; updated != 2 {
			t.Errorf("dismissed %t on the deleted thread, beside its issue, changed %d marks, want 2", dismissed, updated)
		}
		if mark := stored(); mark.Dismissed != dismissed {
			t.Errorf("after dismissed %t the deleted thread's mark is %+v", dismissed, mark)
		}
	}
}

func TestTheMarksListGivesEachOf201PinsAndReadMarksOnce(t *testing.T) {
	t.Parallel()
	rig := newSeenRig(t)
	rig.makePrivate(t)
	apitest.SeedExec(t, rig.database, "pin 201 agents", `
		with placed as (
			insert into session_projects (session_id, project_key) select 'pinned-' || n, $2 from generate_series(1, 201) n returning session_id
		)
		insert into user_agent_pin (login, session_id, pinned_at) select $1, session_id, now() from placed`, seenReader, countsPublicProject)
	apitest.SeedExec(t, rig.database, "read 201 files of an agent", `
		with file as (
			insert into artifacts (session_id, slug, name, kind, created_by)
			select $2, 'shot-' || n, 'shot-' || n || '.png', 'image', jsonb_build_object('kind', 'session', 'id', $2::text) from generate_series(1, 201) n
			returning id
		)
		insert into user_document_reads (login, artifact_id, version) select $1, id, 1 from file`, seenReader, seenSessions[countsPublicProject])
	stored := func(statement string) []string {
		t.Helper()
		var ids []string
		if err := rig.database.Pool.QueryRow(t.Context(), statement, seenReader).Scan(&ids); err != nil {
			t.Fatalf("read the stored marks: %v", err)
		}
		return ids
	}
	pins := stored(`select array_agg(session_id) from user_agent_pin where login = $1`)
	reads := stored(`select array_agg(artifact_id::text) from user_document_reads where login = $1`)
	const limit = core.MaxListLimit
	for _, list := range []struct {
		query url.Values
		want  []string
	}{
		{url.Values{"kind": {"agent"}}, pins},
		{url.Values{"kind": {"artifact"}}, reads},
		{url.Values{"has": {"pinned"}}, pins},
		{url.Values{}, slices.Concat(pins, reads)},
	} {
		list.query.Set("limit", strconv.Itoa(limit))
		var got []string
		for len(got) < len(list.want) {
			list.query.Set("offset", strconv.Itoa(len(got)))
			page, body := rig.marksList(t, list.query)
			if want := min(limit, len(list.want)-len(got)); page.Total != len(list.want) || len(page.Items) != want {
				t.Fatalf("GET /api/v2/me/marks?%s answers %d rows and total %d, want %d rows of %d: %s", list.query.Encode(), len(page.Items), page.Total, want, len(list.want), apitest.CutBody(body))
			}
			got = append(got, markIDs(t, page.Items)...)
		}
		slices.Sort(got)
		if want := slices.Sorted(slices.Values(list.want)); !slices.Equal(got, want) {
			t.Errorf("the pages of GET /api/v2/me/marks?%s name %v, want each of %v once", list.query.Encode(), got, want)
		}
	}
	over := rig.send(t, http.MethodGet, "/api/v2/me/marks?limit="+strconv.Itoa(limit+1), nil)
	if over.Code != http.StatusBadRequest {
		t.Errorf("a page of %d marks answers %d %s, want 400: %d is the largest", limit+1, over.Code, over.Body.String(), limit)
	}
}

// TestTheMarksListLeavesOutAnIDOfTheWrongForm names, of each kind, an id that is empty and ids in no form of the kind, alone and
// before the id of something that the reader reads.
func TestTheMarksListLeavesOutAnIDOfTheWrongForm(t *testing.T) {
	t.Parallel()
	rig := newSeenRig(t)
	issue := rig.issue(t, countsPublicProject)
	answer := rig.answerIn(t, countsPublicProject)
	for kind, ids := range map[string]struct {
		good  string
		wrong []string
	}{
		"issue":    {issue, []string{"", "no issue", issue + "/1"}},
		"agent":    {"s-nobody-knows", []string{"", "bad/id", "bad id", "session:s1", "s1\n"}},
		"artifact": {rig.document(t, countsPublicProject), []string{"", "no-id"}},
		"thread":   {rig.comments(t, "/api/v1/issues/"+issue+"/comments", "lamp", map[string]any{}), []string{"", "no-id"}},
		"message":  {rig.direct(t, countsPublicProject), []string{"", "no-id"}},
		"ask":      {apitest.CreateAnswerListAsk(t, rig.handler, issue, "Who lights it?").ID, []string{"", "no-id"}},
		"answer":   {answer, []string{"", "no-number", "0" + answer, "-" + answer, "0"}},
	} {
		for _, wrong := range ids.wrong {
			if page, body := rig.marksList(t, url.Values{"kind": {kind}, "ids": {wrong}}); len(page.Items) != 0 || page.Total != 0 {
				t.Errorf("the %s marks of the id %q are %s, want none", kind, wrong, body)
			}
			if page, body := rig.marksList(t, url.Values{"kind": {kind}, "ids": {wrong + "," + ids.good}}); !slices.Equal(markIDs(t, page.Items), []string{ids.good}) || page.Total != 1 {
				t.Errorf("the %s marks of the ids %q and %s are %s, want the one of %s", kind, wrong, ids.good, body, ids.good)
			}
		}
	}
}
