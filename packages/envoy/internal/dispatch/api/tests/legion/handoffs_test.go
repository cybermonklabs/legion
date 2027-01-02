//go:build testhooks

package legion_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func sameHandoff(a, b model.HandoffSummary) bool {
	return a.ID == b.ID && a.IssueKey == b.IssueKey && a.Phase == b.Phase && a.Version == b.Version &&
		a.Author.SameAs(b.Author) && a.CreatedAt.Equal(b.CreatedAt)
}

func handoffIDs(handoffs []model.HandoffSummary) []string {
	ids := make([]string, len(handoffs))
	for index, handoff := range handoffs {
		ids[index] = handoff.ID
	}
	return ids
}

func fortyKilobyteHandoff() string {
	var body strings.Builder
	body.WriteString("{\n  \"schemaVersion\": 1,\n  \"note\": \"a < b && c > d, \\u00e9 é \\/ \\\"quoted\\\"\",\n  \"proof\": [")
	for i := 0; body.Len() < 40<<10; i++ {
		if i > 0 {
			body.WriteString(",")
		}
		fmt.Fprintf(&body, "\n    {\"criterion\": \"criterion %d\",   \"evidence\": \"seen\"}", i)
	}
	body.WriteString("\n  ],\n  \"phase\": \"implement\", \"phase\": \"implement\"\n}\n")
	return body.String()
}

// A session's writes to one phase are versions 1 and 2, another phase counts from 1 on its own,
// and each write answers its metadata with no body, under the session that wrote it, and the
// write's recipients beside it (write_recipients).
func TestHandoffWritesNumberVersionsPerIssueAndPhase(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Handoff versions", "spec")

	first := apitest.RecordedHandoff(t, handler, issue.Key, "implement", `{"round":1}`)
	second := apitest.RecordedHandoff(t, handler, issue.Key, "implement", `{"round":2}`)
	plan := apitest.RecordedHandoff(t, handler, issue.Key, "plan", `{}`)
	if first.Version != 1 || second.Version != 2 || plan.Version != 1 {
		t.Fatalf("versions = %d, %d, %d (plan); want 1, 2, 1", first.Version, second.Version, plan.Version)
	}
	if first.IssueKey != issue.Key || first.Phase != "implement" || first.ID == second.ID {
		t.Fatalf("first = %#v, second = %#v", first, second)
	}
	if first.Author.Kind != "session" || first.Author.ID != apitest.SessionActor()["id"] {
		t.Fatalf("author = %#v, want the writing session", first.Author)
	}
	raw := apitest.PostHandoff(t, handler, issue.Key, "implement", `{"round":3}`)
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw.Body.Bytes(), &fields); err != nil {
		t.Fatalf("decode write answer: %v", err)
	}
	keys := make([]string, 0, len(fields))
	for key := range fields {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	if want := []string{"author", "created_at", "id", "issue_key", "phase", "version", "write_recipients"}; !reflect.DeepEqual(keys, want) {
		t.Fatalf("write answer keys = %v, want %v", keys, want)
	}
}

// Writes racing on one issue and phase each take their own version: the issue's row lock orders
// them, so none collides on the unique version.
func TestConcurrentHandoffWritesTakeDistinctVersions(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Concurrent handoffs", "spec")
	const writers = 5
	responses := make(chan *httptest.ResponseRecorder, writers)
	var wait sync.WaitGroup
	for i := range writers {
		wait.Go(func() {
			responses <- apitest.PostHandoff(t, handler, issue.Key, "test", fmt.Sprintf(`{"writer":%d}`, i))
		})
	}
	wait.Wait()
	close(responses)
	var got []int
	for response := range responses {
		if response.Code != http.StatusCreated {
			t.Fatalf("concurrent write: status=%d body=%s", response.Code, response.Body.String())
		}
		got = append(got, apitest.DecodeBody[model.HandoffSummary](t, response).Version)
	}
	sort.Ints(got)
	if want := []int{1, 2, 3, 4, 5}; !reflect.DeepEqual(got, want) {
		t.Fatalf("versions = %v, want %v", got, want)
	}
}

// A 40 KB body reads back byte for byte, from the phase's latest and by id alike.
func TestHandoffBodyReadsBackExactlyAsWritten(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Handoff round trip", "spec")
	body := fortyKilobyteHandoff()
	if len(body) < 40<<10 {
		t.Fatalf("fixture body is %d bytes, want at least 40 KB", len(body))
	}
	written := apitest.RecordedHandoff(t, handler, issue.Key, "implement", body)

	for _, path := range []string{
		"/api/v1/issues/" + issue.Key + "/handoffs/implement/latest",
		"/api/v2/handoffs/" + written.ID,
	} {
		response := apitest.SessionRequest(t, handler, http.MethodGet, path, nil)
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%s", path, response.Code, response.Body.String())
		}
		read := apitest.DecodeBody[model.Handoff](t, response)
		if read.Body != body {
			t.Fatalf("GET %s body differs from the bytes written (%d read, %d written)", path, len(read.Body), len(body))
		}
		if !sameHandoff(read.HandoffSummary, written) {
			t.Fatalf("GET %s metadata = %#v, want %#v", path, read.HandoffSummary, written)
		}
	}
}

// TestAHandoffIsReadByEachFormOfItsID holds that an id in another form of a uuid is the same handoff, and that a
// part of an id is none.
func TestAHandoffIsReadByEachFormOfItsID(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Forms of an id", "spec")
	id := apitest.RecordedHandoff(t, handler, issue.Key, "implement", `{"summary":"Done"}`).ID
	read := func(form string) *httptest.ResponseRecorder {
		t.Helper()
		return apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/handoffs/"+url.PathEscape(form), nil, "alice")
	}
	want := apitest.WantStatus(t, "the whole id", read(id), http.StatusOK).Body.String()
	for name, form := range map[string]string{
		"in upper case": strings.ToUpper(id), "without dashes": strings.ReplaceAll(id, "-", ""), "in braces": "{" + id + "}", "as a urn": "urn:uuid:" + id,
	} {
		if answer := read(form); answer.Code != http.StatusOK || answer.Body.String() != want {
			t.Errorf("the id %s answers %d %s, want %s", name, answer.Code, answer.Body, want)
		}
	}
	for _, part := range []string{id[:8], id[:len(id)-1]} {
		if answer := read(part); answer.Code != http.StatusNotFound || apitest.ResponseCode(t, answer) != "HANDOFF_NOT_FOUND" {
			t.Errorf("the part %s of an id answers %d %s, want 404 HANDOFF_NOT_FOUND", part, answer.Code, answer.Body)
		}
	}
}

// The body cap is contracts.DispatchHandoffBodyMax bytes: a body of exactly that many is
// recorded, one byte more is 413 CAP_EXCEEDED naming the cap, and so is a request far past it.
func TestHandoffBodyCapIsEnforcedInBytes(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Handoff cap", "spec")
	wrapper := len(`{"a":""}`)
	atCap := `{"a":"` + strings.Repeat("x", contracts.DispatchHandoffBodyMax-wrapper) + `"}`
	if apitest.RecordedHandoff(t, handler, issue.Key, "review", atCap).Version != 1 {
		t.Fatal("a body at the cap was not version 1")
	}
	for name, body := range map[string]string{
		"one byte over":        `{"a":"` + strings.Repeat("x", contracts.DispatchHandoffBodyMax-wrapper+1) + `"}`,
		"past the request cap": `{"a":"` + strings.Repeat("<", 2*contracts.DispatchHandoffBodyMax) + `"}`,
	} {
		response := apitest.PostHandoff(t, handler, issue.Key, "review", body)
		if response.Code != http.StatusRequestEntityTooLarge || apitest.ResponseCode(t, response) != "CAP_EXCEEDED" ||
			!strings.Contains(response.Body.String(), fmt.Sprint(contracts.DispatchHandoffBodyMax)) {
			t.Fatalf("%s: status=%d body=%.300s, want 413 CAP_EXCEEDED naming the cap", name, response.Code, response.Body.String())
		}
	}
	if latest := apitest.DecodeBody[model.Handoff](t, apitest.SessionRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/handoffs/review/latest", nil)); latest.Version != 1 {
		t.Fatalf("a refused write was recorded: latest version %d", latest.Version)
	}
}

// What is not a handoff write is refused before anything is written: a body that is not one JSON
// object, a missing body, a phase that is not a slug, a bearer naming no session, and a person.
func TestHandoffWriteRefusals(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Handoff refusals", "spec")
	path := "/api/v2/issues/" + issue.Key + "/handoffs"
	for _, body := range []string{"[1]", `"text"`, "null", "{not json", "{} {}", ""} {
		response := apitest.PostHandoff(t, handler, issue.Key, "implement", body)
		if response.Code != http.StatusBadRequest || apitest.ResponseCode(t, response) != "HANDOFF_INPUT" {
			t.Fatalf("body %q: status=%d body=%s, want 400 HANDOFF_INPUT", body, response.Code, response.Body.String())
		}
	}
	for name, tc := range map[string]struct {
		response *httptest.ResponseRecorder
		status   int
		code     string
	}{
		"no body": {
			apitest.SessionRequest(t, handler, http.MethodPost, path, map[string]any{"phase": "implement", "actor": apitest.SessionActor()}),
			http.StatusBadRequest, "HANDOFF_INPUT",
		},
		"a phase that is not a slug": {
			apitest.PostHandoff(t, handler, issue.Key, "Implement", `{}`), http.StatusBadRequest, "HANDOFF_INPUT",
		},
		"a bearer naming no session": {
			apitest.SessionRequest(t, handler, http.MethodPost, path, map[string]any{"phase": "implement", "body": `{}`}),
			http.StatusBadRequest, "ACTOR_KIND",
		},
		"a bearer naming a user": {
			apitest.SessionRequest(t, handler, http.MethodPost, path, map[string]any{"phase": "implement", "actor": map[string]any{"kind": "user", "id": "alice"}, "body": `{}`}),
			http.StatusBadRequest, "ACTOR_KIND",
		},
		"a person's cookie": {
			apitest.DispatchRequest(t, handler, http.MethodPost, path, map[string]any{"phase": "implement", "body": `{}`}, "alice"),
			http.StatusForbidden, "HANDOFF_FORBIDDEN",
		},
		"an issue that does not exist": {
			apitest.PostHandoff(t, handler, "TEST-999", "implement", `{}`), http.StatusNotFound, "NOT_FOUND",
		},
	} {
		if tc.response.Code != tc.status || apitest.ResponseCode(t, tc.response) != tc.code {
			t.Fatalf("%s: status=%d body=%s, want %d %s", name, tc.response.Code, tc.response.Body.String(), tc.status, tc.code)
		}
	}
	read := apitest.WantStatus(t, "the handoffs", apitest.SessionRequest(t, handler, http.MethodGet, "/api/v2/issues/"+issue.Key+"/handoffs", nil), http.StatusOK)
	list := apitest.DecodeBody[core.PageForTest[model.HandoffSummary]](t, read).Items
	if len(list) != 0 {
		t.Fatalf("refused writes recorded %v", list)
	}
}

// The list is every handoff's metadata, newest first and without bodies; latest answers a phase's
// newest, and a phase or id with none is 404 HANDOFF_NOT_FOUND.
func TestHandoffReadsListNewestFirstAndRefuseWhatIsAbsent(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Handoff reads", "spec")
	planned := apitest.RecordedHandoff(t, handler, issue.Key, "plan", `{"step":"plan"}`)
	implemented := apitest.RecordedHandoff(t, handler, issue.Key, "implement", `{"step":"implement"}`)
	again := apitest.RecordedHandoff(t, handler, issue.Key, "implement", `{"step":"implement again"}`)

	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+issue.Key+"/handoffs", nil, "alice")
	if response.Code != http.StatusOK || strings.Contains(response.Body.String(), `"body"`) {
		t.Fatalf("list: status=%d body=%s, want 200 with no bodies", response.Code, response.Body.String())
	}
	list := apitest.DecodeBody[core.PageForTest[model.HandoffSummary]](t, response).Items
	if !reflect.DeepEqual(handoffIDs(list), []string{again.ID, implemented.ID, planned.ID}) || !sameHandoff(list[0], again) {
		t.Fatalf("list = %#v, want newest first", list)
	}
	latest := apitest.DecodeBody[model.Handoff](t, apitest.SessionRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/handoffs/implement/latest", nil))
	if !sameHandoff(latest.HandoffSummary, again) || latest.Body != `{"step":"implement again"}` {
		t.Fatalf("latest = %#v, want version 2", latest)
	}

	for name, tc := range map[string]struct {
		path   string
		status int
		code   string
	}{
		"a phase with no handoff":  {"/api/v1/issues/" + issue.Key + "/handoffs/review/latest", http.StatusNotFound, "HANDOFF_NOT_FOUND"},
		"an issue with no handoff": {"/api/v1/issues/TEST-999/handoffs/plan/latest", http.StatusNotFound, "HANDOFF_NOT_FOUND"},
		"an id with no handoff":    {"/api/v2/handoffs/00000000-0000-0000-0000-000000000001", http.StatusNotFound, "HANDOFF_NOT_FOUND"},
		"an id that is not a uuid": {"/api/v2/handoffs/not-a-uuid", http.StatusNotFound, "HANDOFF_NOT_FOUND"},
		"a phase that is not slug": {"/api/v1/issues/" + issue.Key + "/handoffs/Plan/latest", http.StatusBadRequest, "HANDOFF_INPUT"},
	} {
		response := apitest.SessionRequest(t, handler, http.MethodGet, tc.path, nil)
		if response.Code != tc.status || apitest.ResponseCode(t, response) != tc.code {
			t.Fatalf("%s: status=%d body=%s, want %d %s", name, response.Code, response.Body.String(), tc.status, tc.code)
		}
	}
}

func TestPublicIssueHandoffsHideIdentitiesFromAnUnreadableExecutingTeam(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	issue := rig.Issue(t, apitest.BrokerTestProject, "Public handoff owner", nil)
	private := rig.Issue(t, apitest.PrivateTestProject, "Private executing team", nil)
	rig.MakePrivate(t)
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.ListedPerson, "full", apitest.PrivateTestProject)
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.SightOutsider, "full", "")

	const foreignAuthor = "private-handoff-author"
	const foreignTitle = "Private handoff author's title"
	const privateStep = "private-handoff-step"
	const unknownSession = "unrecorded-handoff-session"
	const body = `{"summary":"Public handoff body"}`
	const privateBody = `{"summary":"Private owning issue's handoff body"}`
	daemon := core.LegionDaemonSessionPrefixForTest + apitest.BrokerTestProject
	apitest.SeedExec(t, rig.Database, "place the executing step and the handoff's author in the private team",
		`insert into session_projects (session_id, project_key) values ($1, $3), ($2, $3)`, privateStep, foreignAuthor, apitest.PrivateTestProject)
	apitest.SeedExec(t, rig.Database, "tie the step to the private project owner",
		`insert into session_owners (session_id, login) values ($1, $2)`, privateStep, apitest.BrokerTestPerson)
	apitest.SeedExec(t, rig.Database, "mark session projects complete",
		`insert into session_projects_filled default values on conflict do nothing`)

	plant := func(owner, phase, content, author, project string, title, step *string) string {
		t.Helper()
		var id string
		if err := rig.Database.Pool.QueryRow(t.Context(), `
			insert into handoffs (issue_key, phase, version, body, author, step_session)
			values ($1, $2, 1, $3, jsonb_strip_nulls(jsonb_build_object(
				'kind', 'session', 'id', $4::text, 'project', $5::text, 'proven', true,
				'origin', case when $6::text is not null then jsonb_build_object('session_title', $6::text) end)), $7::text)
			returning id::text`, owner, phase, content, author, project, title, step).Scan(&id); err != nil {
			t.Fatalf("plant the %s handoff: %v", phase, err)
		}
		return id
	}
	implement := plant(issue, "implement", body, foreignAuthor, apitest.PrivateTestProject, new(foreignTitle), nil)
	test := plant(issue, "test", body, daemon, apitest.BrokerTestProject, nil, new(privateStep))
	privateHandoff := plant(private, "review", privateBody, foreignAuthor, apitest.PrivateTestProject, new(foreignTitle), nil)
	checkStored := func() {
		t.Helper()
		if n := apitest.CountRows(t, rig.Database, `
			select count(*) from handoffs where issue_key = $1 and body = $2 and (
				(id = $3::uuid and author->>'id' = $4 and author->>'project' = $5 and author->'origin'->>'session_title' = $6 and step_session is null)
				or (id = $7::uuid and author->>'id' = $8 and step_session = $9))`,
			issue, body, implement, foreignAuthor, apitest.PrivateTestProject, foreignTitle, test, daemon, privateStep); n != 2 {
			t.Fatalf("stored handoffs with the planted identities = %d, want 2", n)
		}
		if n := apitest.CountRows(t, rig.Database, `
			select count(*) from handoffs where id = $1::uuid and issue_key = $2 and body = $3
				and author->>'id' = $4 and author->>'project' = $5`,
			privateHandoff, private, privateBody, foreignAuthor, apitest.PrivateTestProject); n != 1 {
			t.Fatalf("stored handoffs of the private issue with the planted identity = %d, want 1", n)
		}
	}
	checkStored()

	check := func(t *testing.T, login string, granted bool) {
		t.Helper()
		get := func(t *testing.T, path string, status int) *httptest.ResponseRecorder {
			t.Helper()
			return apitest.WantStatus(t, "read "+path+" as "+login,
				apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, login), status)
		}
		v1, v2 := "/api/v1/issues/"+issue+"/handoffs", "/api/v2/issues/"+issue+"/handoffs"
		get(t, "/api/v2/issues/"+issue, http.StatusOK)
		privateStatus := http.StatusNotFound
		if granted {
			privateStatus = http.StatusOK
		}
		get(t, "/api/v2/issues/"+private, privateStatus)

		viewer, err := access.Resolve(t.Context(), rig.Database.Pool, model.Actor{
			Kind: "user", ID: login, Credential: &model.Credential{Scopes: model.Scopes},
		})
		if err != nil {
			t.Fatal(err)
		}
		for session, want := range map[string]bool{privateStep: granted, unknownSession: false} {
			var seen bool
			if err := rig.Database.Pool.QueryRow(t.Context(), `select `+access.SessionContentClause("$1::text", "$2"),
				session, access.VisibilityArgument(viewer)).Scan(&seen); err != nil || seen != want {
				t.Fatalf("conversation access to %q = %t, %v, want %t", session, seen, err, want)
			}
		}

		wantIdentity := func(t *testing.T, row model.HandoffSummary) {
			t.Helper()
			switch row.ID {
			case implement:
				if granted {
					if row.Author.ID != foreignAuthor || core.Deref(row.Author.Project) != apitest.PrivateTestProject ||
						row.Author.Origin == nil || row.Author.Origin.SessionTitle != foreignTitle {
						t.Errorf("approved author = %+v, want %s of %s with title %q", row.Author, foreignAuthor, apitest.PrivateTestProject, foreignTitle)
					}
				} else if want := (model.Actor{Kind: "system", ID: contracts.DispatchHiddenWorkflowActorID}); !reflect.DeepEqual(row.Author, want) {
					t.Errorf("concealed author = %+v, want %+v", row.Author, want)
				}
			case test:
				want := ""
				if granted {
					want = privateStep
				}
				if row.Author.ID != daemon || core.Deref(row.StepSession) != want || (!granted && row.StepSession != nil) {
					t.Errorf("public author = %q, step_session = %q (present %t), want author %q and step_session %q",
						row.Author.ID, core.Deref(row.StepSession), row.StepSession != nil, daemon, want)
				}
			default:
				t.Fatalf("unexpected handoff: %+v", row)
			}
		}
		wantList := func(t *testing.T, rows []model.HandoffSummary) {
			t.Helper()
			ids := handoffIDs(rows)
			sort.Strings(ids)
			want := []string{implement, test}
			sort.Strings(want)
			if !reflect.DeepEqual(ids, want) {
				t.Fatalf("public handoffs = %v, want %v", ids, want)
			}
			for _, row := range rows {
				wantIdentity(t, row)
			}
		}
		t.Run("v1-list", func(t *testing.T) {
			wantList(t, apitest.DecodeBody[[]model.HandoffSummary](t, get(t, v1, http.StatusOK)))
		})
		t.Run("v2-list", func(t *testing.T) {
			page := apitest.DecodeBody[core.PageForTest[model.HandoffSummary]](t, get(t, v2, http.StatusOK))
			if page.Total != 2 {
				t.Fatalf("total = %d, want 2", page.Total)
			}
			wantList(t, page.Items)
		})
		t.Run("v1-latest", func(t *testing.T) {
			for phase, id := range map[string]string{"implement": implement, "test": test} {
				row := apitest.DecodeBody[model.Handoff](t, get(t, v1+"/"+phase+"/latest", http.StatusOK))
				if row.ID != id || row.Body != body {
					t.Fatalf("latest %s handoff = %+v, want %s with its public body", phase, row, id)
				}
				wantIdentity(t, row.HandoffSummary)
			}
			missing := get(t, v1+"/review/latest", http.StatusNotFound)
			if code := apitest.ResponseCode(t, missing); code != "HANDOFF_NOT_FOUND" {
				t.Fatalf("missing phase = %s, want HANDOFF_NOT_FOUND", code)
			}
		})
		t.Run("v2-latest", func(t *testing.T) {
			for phase, id := range map[string]string{"implement": implement, "test": test, "review": ""} {
				path := v2 + "?phase=" + phase + "&sort=-version&limit=1&include=body"
				page := apitest.DecodeBody[core.PageForTest[model.Handoff]](t, get(t, path, http.StatusOK))
				if id == "" {
					if page.Total != 0 || len(page.Items) != 0 {
						t.Fatalf("missing phase = %+v, want an empty page", page)
					}
					continue
				}
				if page.Total != 1 || len(page.Items) != 1 || page.Items[0].ID != id || page.Items[0].Body != body {
					t.Fatalf("latest %s handoff = %+v, want %s with its public body", phase, page, id)
				}
				wantIdentity(t, page.Items[0].HandoffSummary)
			}
		})
		for _, version := range []string{"v1", "v2"} {
			t.Run(version+"-by-id", func(t *testing.T) {
				path := "/api/" + version + "/handoffs/"
				for _, id := range []string{implement, test} {
					row := apitest.DecodeBody[model.Handoff](t, get(t, path+id, http.StatusOK))
					if row.ID != id || row.Body != body {
						t.Fatalf("handoff %s = %+v, want its public body", id, row)
					}
					wantIdentity(t, row.HandoffSummary)
				}
				missing := get(t, path+"00000000-0000-0000-0000-000000000001", http.StatusNotFound)
				if code, _ := testserver.RefusalOf(t, missing); code != "HANDOFF_NOT_FOUND" {
					t.Fatalf("missing handoff = %s, want HANDOFF_NOT_FOUND", code)
				}
			})
			t.Run(version+"-private-owner-by-id", func(t *testing.T) {
				path := "/api/" + version + "/handoffs/"
				if granted {
					row := apitest.DecodeBody[model.Handoff](t, get(t, path+privateHandoff, http.StatusOK))
					if row.ID != privateHandoff || row.IssueKey != private || row.Body != privateBody || row.Author.ID != foreignAuthor {
						t.Fatalf("handoff of the private issue = %+v, want %s on %s with its body and author", row, privateHandoff, private)
					}
					return
				}
				missing := get(t, path+"00000000-0000-0000-0000-000000000001", http.StatusNotFound)
				want, _ := testserver.RefusalOf(t, missing)
				if want != "HANDOFF_NOT_FOUND" {
					t.Fatalf("unknown handoff = %s, want HANDOFF_NOT_FOUND", want)
				}
				denied := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path+privateHandoff, nil, login)
				if denied.Code != missing.Code {
					t.Fatalf("handoff of the private issue = %d %s, want %d %s as for an unknown handoff",
						denied.Code, denied.Body.String(), missing.Code, want)
				}
				if code, _ := testserver.RefusalOf(t, denied); code != want {
					t.Fatalf("handoff of the private issue = %s, want %s as for an unknown handoff", code, want)
				}
			})
		}
	}
	t.Run("granted", func(t *testing.T) { check(t, apitest.ListedPerson, true) })
	t.Run("never-granted", func(t *testing.T) { check(t, apitest.SightOutsider, false) })
	apitest.AccessWrite(t, rig.Database, "revoke the reader's access to the executing team", func(tx pgx.Tx) error {
		_, _, err := access.RemovePrincipal(t.Context(), tx, rig.Deps.Events, apitest.PrivateTestProject,
			access.PrincipalPerson, apitest.ListedPerson, model.Actor{Kind: "user", ID: apitest.BrokerTestPerson})
		return err
	})
	t.Run("revoked", func(t *testing.T) { check(t, apitest.ListedPerson, false) })
	checkStored()
}

// A closed issue refuses a handoff write with 409 ISSUE_CLOSED, and its handoffs still read.
func TestClosedIssueRefusesHandoffWritesAndKeepsItsReads(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Closed handoffs", "spec")
	written := apitest.RecordedHandoff(t, handler, issue.Key, "review", `{"verdict":"approve"}`)
	if closed := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "done"}, "alice"); closed.Code != http.StatusOK {
		t.Fatalf("close issue: status=%d body=%s", closed.Code, closed.Body.String())
	}

	refused := apitest.PostHandoff(t, handler, issue.Key, "review", `{"verdict":"again"}`)
	if refused.Code != http.StatusConflict || apitest.ResponseCode(t, refused) != "ISSUE_CLOSED" {
		t.Fatalf("write on a closed issue: status=%d body=%s, want 409 ISSUE_CLOSED", refused.Code, refused.Body.String())
	}
	for _, path := range []string{
		"/api/v2/issues/" + issue.Key + "/handoffs",
		"/api/v1/issues/" + issue.Key + "/handoffs/review/latest",
		"/api/v2/handoffs/" + written.ID,
	} {
		if response := apitest.SessionRequest(t, handler, http.MethodGet, path, nil); response.Code != http.StatusOK {
			t.Fatalf("GET %s on a closed issue: status=%d body=%s", path, response.Code, response.Body.String())
		}
	}
	if list := apitest.DecodeBody[core.PageForTest[model.HandoffSummary]](t, apitest.SessionRequest(t, handler, http.MethodGet, "/api/v2/issues/"+issue.Key+"/handoffs", nil)).Items; len(list) != 1 || !sameHandoff(list[0], written) {
		t.Fatalf("closed issue's handoffs = %#v, want only the one written before the close", list)
	}
}

// Each write appends one handoff.recorded on the issue, under the writing session: its payload is
// exactly {handoff_id, phase, version} for a body that names no wait, never the body, and it
// notifies no one.
func TestHandoffWriteAppendsHandoffRecordedWithoutTheBody(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Handoff event", "spec")
	const secret = "the body never rides on the event"
	first := apitest.RecordedHandoff(t, handler, issue.Key, "test", `{"note":"`+secret+`"}`)
	second := apitest.RecordedHandoff(t, handler, issue.Key, "test", `{"note":"`+secret+` again"}`)

	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/events?after=0&limit=200", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read events: status=%d body=%s", response.Code, response.Body.String())
	}
	if strings.Contains(response.Body.String(), secret) {
		t.Fatalf("an event carries the handoff body: %s", response.Body.String())
	}
	type recordedEvent struct {
		Type    string                     `json:"type"`
		Actor   model.Actor                `json:"actor"`
		Notify  bool                       `json:"notify"`
		Payload map[string]json.RawMessage `json:"payload"`
	}
	var recorded []recordedEvent
	for _, event := range apitest.DecodeBody[[]recordedEvent](t, response) {
		if event.Type == "handoff.recorded" {
			recorded = append(recorded, event)
		}
	}
	if len(recorded) != 2 {
		t.Fatalf("handoff.recorded events = %d, want 2: %s", len(recorded), response.Body.String())
	}
	for index, handoff := range []model.HandoffSummary{first, second} {
		event := recorded[index]
		want := map[string]json.RawMessage{
			"handoff_id": json.RawMessage(fmt.Sprintf("%q", handoff.ID)),
			"phase":      json.RawMessage(`"test"`),
			"version":    json.RawMessage(fmt.Sprint(handoff.Version)),
		}
		if !reflect.DeepEqual(event.Payload, want) {
			t.Fatalf("event %d payload = %s, want exactly handoff_id, phase and version of %#v", index, event.Payload, handoff)
		}
		if event.Actor.Kind != "session" || event.Actor.ID != handoff.Author.ID || event.Notify {
			t.Fatalf("event %d actor = %#v notify = %v, want the writing session and no notification", index, event.Actor, event.Notify)
		}
	}
}

// A handoff whose body lists what it waits for (`waits_for`, a non-empty list of texts) carries
// that list on its handoff.recorded, in the body's order, and nothing else of the body; a body
// whose waits_for is empty, null, not a list, a list holding anything but texts, or a member of
// another name (`Waits_For`) carries no waits.
// A wait whose text holds an escaped U+0000 is taken, as the same escape in any other member is,
// and rides the event (jsonb, which holds no U+0000) with U+FFFD in its place.
func TestAHandoffThatWaitsCarriesItsWaitsOnItsEvent(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Handoff waits", "spec")
	const secret = "the rest of the body never rides on the event"
	cases := []struct {
		body string
		want []string
	}{
		{`{"verdict":"PLANNED","note":"` + secret + `","waits_for":["b/requests/TEST-2.md","a/requests/TEST-1.md"]}`,
			[]string{"b/requests/TEST-2.md", "a/requests/TEST-1.md"}},
		{`{"waits_for":["VLX-3163"]}`, []string{"VLX-3163"}},
		{`{"waits_for":[]}`, nil},
		{`{"waits_for":null}`, nil},
		{`{"waits_for":"VLX-3163"}`, nil},
		{`{"waits_for":["VLX-3163",2]}`, nil},
		{`{"waits_for":["VLX-3163",null]}`, nil},
		{`{"waits_for":["VLX-3163",true]}`, nil},
		{`{"waits_for":["VLX-3163",["VLX-3164"]]}`, nil},
		{`{"waits_for":["VLX-3163",{"key":"VLX-3164"}]}`, nil},
		{`{"waits_for":{"key":"VLX-3163"}}`, nil},
		{`{"waits_for":["","2","null","\ud83d\ude00","\ud83d"]}`, []string{"", "2", "null", "\U0001F600", "\uFFFD"}},
		{`{"waits_for":["VLX-1"],"waits_for":["VLX-2"]}`, []string{"VLX-2"}},
		{`{"Waits_For":["VLX-3163"]}`, nil},
		{`{"note":"a\u0000b","waits_for":["VLX-\u00003163"]}`, []string{"VLX-\uFFFD3163"}},
		{`{"note":"` + secret + `"}`, nil},
	}
	var written []model.HandoffSummary
	for _, c := range cases {
		written = append(written, apitest.RecordedHandoff(t, handler, issue.Key, "architect", c.body))
	}

	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/events?after=0&limit=200", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read events: status=%d body=%s", response.Code, response.Body.String())
	}
	if strings.Contains(response.Body.String(), secret) {
		t.Fatalf("an event carries the handoff body: %s", response.Body.String())
	}
	var recorded []map[string]any
	for _, event := range apitest.DecodeBody[[]struct {
		Type    string         `json:"type"`
		Payload map[string]any `json:"payload"`
	}](t, response) {
		if event.Type == "handoff.recorded" {
			recorded = append(recorded, event.Payload)
		}
	}
	if len(recorded) != len(cases) {
		t.Fatalf("handoff.recorded events = %d, want %d: %s", len(recorded), len(cases), response.Body.String())
	}
	for index, c := range cases {
		want := map[string]any{"handoff_id": written[index].ID, "phase": "architect", "version": float64(written[index].Version)}
		if c.want != nil {
			waits := make([]any, 0, len(c.want))
			for _, wait := range c.want {
				waits = append(waits, wait)
			}
			want["waits_for"] = waits
		}
		if !reflect.DeepEqual(recorded[index], want) {
			t.Errorf("the event of body %s carries %v, want %v", c.body, recorded[index], want)
		}
	}
}

func spilledHandoff(note string) string {
	return `{"note":"` + note + `","proof":"` + strings.Repeat("<", 200_000) + `"}`
}

// A handoff write is a keyed write: a retry under the same Idempotency-Key, which the `dispatch`
// command and the dashboard send with every attempt of one intent, is answered the first call's
// 201 as it stands, marked replayed, and records one version rather than a second. A changed
// handoff under that key is another request, 422 KEY_REUSED, read under the handoff write's own
// limit however large it is, and it records nothing.
func TestARetriedHandoffWriteReplaysItsAnswerAndRecordsOneVersion(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Keyed handoff write", "spec")
	const key = "11111111-2222-3333-4444-555555555555"
	const body = `{"schemaVersion":1,"phase":"implement"}`
	write := func(body string) *httptest.ResponseRecorder {
		t.Helper()
		return apitest.PressedAs(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/handoffs",
			map[string]any{"phase": "implement", "actor": apitest.SessionActor(), "body": body}, "agent-token", nil, key)
	}

	first := write(body)
	if first.Code != http.StatusCreated {
		t.Fatalf("first write: status=%d body=%s", first.Code, first.Body.String())
	}
	repeat := write(body)
	if repeat.Code != first.Code || repeat.Body.String() != first.Body.String() {
		t.Fatalf("repeat = %d %s, want the first answer %d %s", repeat.Code, repeat.Body.String(), first.Code, first.Body.String())
	}
	if replayed := repeat.Header().Get(contracts.IdempotencyReplayedHeader); replayed != "?1" {
		t.Fatalf("repeat's %s = %q, want ?1: the key answered it, the handler did not run again", contracts.IdempotencyReplayedHeader, replayed)
	}
	reused := write(spilledHandoff("rewritten"))
	if reused.Code != http.StatusUnprocessableEntity || apitest.ResponseCode(t, reused) != contracts.IdempotencyKeyReused {
		t.Fatalf("a changed handoff under the key: status=%d body=%.300s, want 422 %s",
			reused.Code, reused.Body.String(), contracts.IdempotencyKeyReused)
	}

	listed := apitest.DecodeBody[core.PageForTest[model.HandoffSummary]](t, apitest.SessionRequest(t, handler, http.MethodGet, "/api/v2/issues/"+issue.Key+"/handoffs", nil)).Items
	written := apitest.DecodeBody[model.HandoffSummary](t, first)
	if len(listed) != 1 || !sameHandoff(listed[0], written) {
		t.Fatalf("the issue holds %#v, want exactly the one record %#v the first write made", listed, written)
	}
}

// A keyed handoff write past the megabyte the keyed layer holds in memory is spooled to a
// temporary file and read back whole for its handler, and its retry replays the first answer: the
// layer reads the handoff write's own limit (routeRow.BodyLimit), not the megabyte every other JSON route
// reads.
func TestAKeyedHandoffWritePastAMegabyteSpillsAndReplays(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Spilled handoff write", "spec")
	const key = "22222222-3333-4444-5555-666666666666"
	body := spilledHandoff("spilled")
	wire, err := json.Marshal(map[string]any{"phase": "implement", "actor": apitest.SessionActor(), "body": body})
	if err != nil {
		t.Fatal(err)
	}
	if int64(len(wire)) <= requestkit.KeyedBodyInMemoryForTest || int64(len(wire)) > issues.HandoffRequestLimitForTest {
		t.Fatalf("the write is %d bytes on the wire, want one past the %d the keyed layer holds in memory and inside the handoff write's %d",
			len(wire), requestkit.KeyedBodyInMemoryForTest, issues.HandoffRequestLimitForTest)
	}
	write := func() *httptest.ResponseRecorder {
		t.Helper()
		return apitest.PressedAs(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/handoffs",
			map[string]any{"phase": "implement", "actor": apitest.SessionActor(), "body": body}, "agent-token", nil, key)
	}

	first := write()
	if first.Code != http.StatusCreated {
		t.Fatalf("first write: status=%d body=%.300s", first.Code, first.Body.String())
	}
	repeat := write()
	if repeat.Code != first.Code || repeat.Body.String() != first.Body.String() ||
		repeat.Header().Get(contracts.IdempotencyReplayedHeader) != "?1" {
		t.Fatalf("repeat = %d %s replayed=%q, want the first answer %d %s replayed",
			repeat.Code, repeat.Body.String(), repeat.Header().Get(contracts.IdempotencyReplayedHeader), first.Code, first.Body.String())
	}
	latest := apitest.DecodeBody[model.Handoff](t, apitest.SessionRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/handoffs/implement/latest", nil))
	if latest.Version != 1 || latest.Body != body {
		t.Fatalf("the record is version %d of %d bytes, want version 1 of the %d written whole", latest.Version, len(latest.Body), len(body))
	}
}

// An answer a handoff write gets before its body is read waits for that body, read and discarded up
// to the write's own limit (routeRow.BodyLimit). A signed-in person's write is refused that way: a
// body inside the limit arrives whole, past a JSON body's megabyte, before its 403, and a body past
// the limit is answered 413 REQUEST_TOO_LARGE in the 403's place, one byte past the limit read.
func TestAnEarlyHandoffAnswerDrainsUpToTheHandoffWritesLimit(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Drained handoff write", "spec")

	for _, early := range []struct {
		name     string
		size     int64
		status   int
		code     string
		wantRead int64
	}{
		{
			name: "a person's write past the handoff write's limit", size: issues.HandoffRequestLimitForTest + 1<<20,
			status: http.StatusRequestEntityTooLarge, code: "REQUEST_TOO_LARGE", wantRead: issues.HandoffRequestLimitForTest + 1,
		},
		{
			name: "a person's write past a megabyte and inside the limit", size: issues.HandoffRequestLimitForTest - 1,
			status: http.StatusForbidden, code: "HANDOFF_FORBIDDEN", wantRead: issues.HandoffRequestLimitForTest - 1,
		},
	} {
		t.Run(early.name, func(t *testing.T) {
			sent := apitest.EndlessBody(early.size)
			request := httptest.NewRequest(http.MethodPost, "/api/v2/issues/"+issue.Key+"/handoffs", sent)
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set("X-Dispatch-User", "alice")
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if code, _ := testserver.RefusalOf(t, response); response.Code != early.status || code != early.code {
				t.Fatalf("status=%d body=%.300s, want %d %s", response.Code, response.Body.String(), early.status, early.code)
			}
			if read := sent.ReadField.Load(); read != early.wantRead {
				t.Fatalf("read %d bytes of the %d-byte body, want %d", read, early.size, early.wantRead)
			}
		})
	}
}

// The Legion daemon of an issue's own project writes the handoff a step's completion carries as
// itself, its broker token proving legion-daemon:<the project>: the record's author is the daemon,
// proven, and step_session is the session that held the step, stored and read back on both routes.
// The access-log line names the daemon as the caller. Every other caller naming step_session is
// refused and records nothing: the daemon of another project (which may write this issue's other
// records as itself), a token that proves the daemon's session but holds no legion-status, one
// that holds legion-status but proves another session, and an ordinary session writing its own
// handoff. A blank step_session names no session and is refused the same way.
func TestTheIssuesDaemonWritesAStepsHandoffAsItselfNamingTheStepsSession(t *testing.T) {
	t.Parallel()
	logged, logger := apitest.ServerLog()
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Logger: logger})
	caller := testserver.NewBrokerCaller(t)
	for _, project := range []string{apitest.BrokerTestProject, "OTH"} {
		if created := rig.AsPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": project, "name": project}); created.Code != http.StatusCreated {
			t.Fatalf("create the project %s: status=%d body=%s", project, created.Code, created.Body.String())
		}
	}
	issue := apitest.CreatedIssue(t, "file the issue", rig.AsPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": apitest.BrokerTestProject, "title": "A handoff the daemon writes", "force": true,
	})).Key
	const daemonToken, otherDaemonToken, unscopedDaemonToken, roleToken, workerToken = "the-issues-daemon",
		"another-projects-daemon", "a-daemon-token-holding-no-legion-status", "a-role-token-holding-legion-status",
		"a-worker-token"
	rig.Broker.Says(daemonToken, testserver.LiveDaemonToken(caller.Jkt))
	other := apitest.LiveNamedToken(caller.Jkt)
	other.Session, other.Projects, other.Scope = core.LegionDaemonSessionPrefixForTest+"OTH", []string{"OTH"}, cipheroauth.ScopeLegionStatus
	rig.Broker.Says(otherDaemonToken, other)
	unscoped := testserver.LiveDaemonToken(caller.Jkt)
	unscoped.Scope = "dispatch.write"
	rig.Broker.Says(unscopedDaemonToken, unscoped)
	role := apitest.LiveNamedToken(caller.Jkt)
	role.Scope = cipheroauth.ScopeLegionStatus
	rig.Broker.Says(roleToken, role)
	rig.Broker.Says(workerToken, apitest.LiveNamedToken(caller.Jkt))
	write := func(token, version string, body map[string]any) *httptest.ResponseRecorder {
		if version == "v2" {
			sent := map[string]any{"phase": "test", "body": `{"head":"abc"}`}
			for key, value := range body {
				sent[key] = value
			}
			return rig.Serve(caller.Presenting(t, http.MethodPost, "/api/v2/issues/"+issue+"/handoffs", token, sent))
		}
		sent := map[string]any{"body": `{"head":"abc"}`}
		for key, value := range body {
			sent[key] = value
		}
		return rig.Serve(caller.Presenting(t, http.MethodPost, "/api/v1/issues/"+issue+"/handoffs/test", token, sent))
	}

	for _, refused := range []struct {
		name, token, version, code string
		status                     int
		body                       map[string]any
		says                       string
	}{
		{"another project's daemon", otherDaemonToken, "v1", "HANDOFF_FORBIDDEN", http.StatusForbidden, map[string]any{"step_session": "ses-tester"}, core.LegionDaemonSessionPrefixForTest + apitest.BrokerTestProject},
		{"another project's daemon on v2", otherDaemonToken, "v2", "HANDOFF_FORBIDDEN", http.StatusForbidden, map[string]any{"step_session": "ses-tester"}, core.LegionDaemonSessionPrefixForTest + apitest.BrokerTestProject},
		{"the daemon's session without legion-status", unscopedDaemonToken, "v1", "HANDOFF_FORBIDDEN", http.StatusForbidden, map[string]any{"step_session": "ses-tester"}, "legion-status"},
		{"the daemon's session without legion-status on v2", unscopedDaemonToken, "v2", "HANDOFF_FORBIDDEN", http.StatusForbidden, map[string]any{"step_session": "ses-tester"}, "legion-status"},
		{"legion-status on another session", roleToken, "v1", "HANDOFF_FORBIDDEN", http.StatusForbidden, map[string]any{"step_session": "ses-tester"}, "the Legion daemon of the issue's own project"},
		{"an ordinary session naming a step", roleToken, "v2", "HANDOFF_FORBIDDEN", http.StatusForbidden, map[string]any{"step_session": "ses-tester"}, "the Legion daemon of the issue's own project"},
		{"a worker's token holding no legion-status", workerToken, "v1", "HANDOFF_FORBIDDEN", http.StatusForbidden, map[string]any{"step_session": "ses-tester"}, "the Legion daemon of the issue's own project"},
		{"a worker's token holding no legion-status on v2", workerToken, "v2", "HANDOFF_FORBIDDEN", http.StatusForbidden, map[string]any{"step_session": "ses-tester"}, "the Legion daemon of the issue's own project"},
		{"the issue's daemon naming a blank step", daemonToken, "v1", "HANDOFF_INPUT", http.StatusBadRequest, map[string]any{"step_session": " "}, "step_session is blank"},
		{"the issue's daemon naming a blank step on v2", daemonToken, "v2", "HANDOFF_INPUT", http.StatusBadRequest, map[string]any{"step_session": " "}, "step_session is blank"},
	} {
		answer := write(refused.token, refused.version, refused.body)
		body := apitest.DecodeBody[apitest.RefusalAnswer](t, answer)
		if answer.Code != refused.status || body.Code != refused.code || !strings.Contains(body.Error, refused.says) {
			t.Errorf("%s: status=%d body=%s, want %d %s saying %q", refused.name, answer.Code, answer.Body.String(), refused.status, refused.code, refused.says)
		}
	}
	shared := rig.Serve(apitest.BrokerRequest(t, http.MethodPost, "/api/v2/issues/"+issue+"/handoffs", map[string]any{
		"phase": "test", "actor": map[string]any{"kind": "session", "id": core.LegionDaemonSessionPrefixForTest + apitest.BrokerTestProject},
		"body": `{"head":"abc"}`, "step_session": "ses-tester",
	}, "Bearer agent-token", ""))
	if body := apitest.DecodeBody[apitest.RefusalAnswer](t, shared); shared.Code != http.StatusForbidden || body.Code != "HANDOFF_FORBIDDEN" {
		t.Errorf("the shared token naming the daemon's session: status=%d body=%s, want 403 HANDOFF_FORBIDDEN", shared.Code, shared.Body.String())
	}
	if got := apitest.CountRows(t, rig.Database, "select count(*) from handoffs where issue_key = $1", issue); got != 0 {
		t.Fatalf("the refused writes stored %d handoffs, want none", got)
	}

	for i, version := range []string{"v1", "v2"} {
		before := len(apitest.AccessLines(t, logged))
		written := write(daemonToken, version, map[string]any{"step_session": "ses-tester"})
		if written.Code != http.StatusCreated {
			t.Fatalf("the daemon's %s write: status=%d body=%s, want 201", version, written.Code, written.Body.String())
		}
		handoff := apitest.DecodeBody[model.HandoffSummary](t, written)
		daemonSession := core.LegionDaemonSessionPrefixForTest + apitest.BrokerTestProject
		if handoff.Version != i+1 || handoff.Author.Kind != "session" || handoff.Author.ID != daemonSession || !handoff.Author.Proven {
			t.Fatalf("the daemon's %s write = %+v, want version %d by the proven session %s", version, handoff, i+1, daemonSession)
		}
		if handoff.StepSession == nil || *handoff.StepSession != "ses-tester" {
			t.Fatalf("the daemon's %s write stored step_session %v, want ses-tester", version, handoff.StepSession)
		}
		read := apitest.DecodeBody[model.Handoff](t, rig.Serve(caller.Presenting(t, http.MethodGet, "/api/v2/handoffs/"+handoff.ID, daemonToken, nil)))
		if read.StepSession == nil || *read.StepSession != "ses-tester" || read.Author.ID != daemonSession {
			t.Fatalf("the %s handoff read back = %+v, want step_session ses-tester by %s", version, read.HandoffSummary, daemonSession)
		}
		lines := apitest.AccessLines(t, logged)[before:]
		if len(lines) == 0 {
			t.Fatalf("the daemon's %s write wrote no access-log line", version)
		}
		apitest.Carries(t, lines[0], `caller_kind=session`, `caller=`+daemonSession, `credential=broker-token:`+apitest.BrokerTestPerson)
	}

	for _, version := range []string{"v1", "v2"} {
		own := write(roleToken, version, nil)
		if own.Code != http.StatusCreated {
			t.Fatalf("a session's own %s handoff: status=%d body=%s, want 201", version, own.Code, own.Body.String())
		}
		if handoff := apitest.DecodeBody[model.HandoffSummary](t, own); handoff.StepSession != nil {
			t.Fatalf("a session's own %s handoff stored step_session %q, want none", version, *handoff.StepSession)
		}
	}
}
