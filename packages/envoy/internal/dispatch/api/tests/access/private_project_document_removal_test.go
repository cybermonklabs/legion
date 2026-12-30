//go:build testhooks

// document to (withinSeenDocument): a caller who does not read a private project is answered for
package access_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/callerheadertest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

type hiddenDocumentCase struct {
	route, state, document string
	short                  bool
	status                 int
	code                   apicode.Code
}

func (c hiddenDocumentCase) spelled(id string) string {
	if c.short {
		return shortDocumentID(id)
	}
	return id
}

func (c hiddenDocumentCase) Path(id string) string {
	_, pattern, _ := strings.Cut(c.route, " ")
	return strings.Replace(pattern, "{id}", c.spelled(id), 1)
}

func (c hiddenDocumentCase) Name() string {
	spelling := "whole"
	if c.short {
		spelling = "short"
	}
	return c.route + " of " + c.state + ", the id written " + spelling
}

func shortDocumentID(id string) string {
	return id[:32]
}

func tableRoute(t *testing.T, name string) core.ApiRouteForTest {
	t.Helper()
	for _, route := range api.ServerRoutesForTest((&api.ServerForTest{Server: &core.Server{}})) {
		if route.Method+" "+route.Pattern == name {
			return route
		}
	}
	t.Fatalf("the table holds no route %s", name)
	return core.ApiRouteForTest{}
}

func TestARemovalRestoreOrTextReadOfAPrivateProjectsDocumentAnswersAsAMissingOne(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateDocumentRig(t, testserver.TestServerOptions{})
	open := rig.Issue(t, apitest.PrivateTestProject, "The documents a removal names", nil)
	closing := rig.Issue(t, apitest.PrivateTestProject, "A closed issue's documents", nil)
	written := apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+open, "Written notes", "# Written\n\nWritten in.\n").Artifact
	untouched := apitest.EmptyDocument(t, rig.Handler, open, "Untouched notes")
	closed := apitest.EmptyDocument(t, rig.Handler, closing, "Closed notes")
	apitest.CloseIssue(t, rig.Handler, closing)
	marked := apitest.EmptyDocument(t, rig.Handler, open, "Marked notes")
	apitest.MarkDeleted(t, rig.Database, marked.ID, 1)
	documents := []string{written.ID, untouched.ID, closed.ID, marked.ID, rig.Private.Document}

	var cases []hiddenDocumentCase
	for _, route := range []string{"DELETE /api/v1/artifacts/{id}", "DELETE /api/v2/artifacts/{id}"} {
		for _, short := range []bool{false, true} {
			removed := apitest.EmptyDocument(t, rig.Handler, open, "Untouched notes "+strconv.Itoa(len(cases)))
			documents = append(documents, removed.ID)
			cases = append(cases,
				hiddenDocumentCase{route, "an untouched document of an open issue", removed.ID, short, http.StatusNoContent, apicode.Code{}},
				hiddenDocumentCase{route, "a document written in", written.ID, short, http.StatusConflict, apicode.ArtifactNotUntouched},
				hiddenDocumentCase{route, "a closed issue's document", closed.ID, short, http.StatusConflict, apicode.IssueClosed},
				hiddenDocumentCase{route, "a project's document", rig.Private.Document, short, http.StatusBadRequest, apicode.ArtifactProjectDocument},
				hiddenDocumentCase{route, "a document an earlier build marked deleted", marked.ID, short, http.StatusNoContent, apicode.Code{}})
		}
	}
	for _, route := range []string{"POST /api/v1/artifacts/{id}/restores", "POST /api/v2/artifacts/{id}/restores"} {
		for _, short := range []bool{false, true} {
			cases = append(cases,
				hiddenDocumentCase{route, "a document written in", written.ID, short, http.StatusConflict, apicode.RestoreNotAvailable},
				hiddenDocumentCase{route, "an untouched document of an open issue", untouched.ID, short, http.StatusConflict, apicode.RestoreNotAvailable},
				hiddenDocumentCase{route, "a closed issue's document", closed.ID, short, http.StatusConflict, apicode.RestoreNotAvailable},
				hiddenDocumentCase{route, "a project's document", rig.Private.Document, short, http.StatusConflict, apicode.RestoreNotAvailable},
				hiddenDocumentCase{route, "a document an earlier build marked deleted", marked.ID, short, http.StatusConflict, apicode.RestoreNotAvailable})
		}
	}
	for _, short := range []bool{false, true} {
		const route = "GET /api/v1/artifacts/{id}/text"
		cases = append(cases,
			hiddenDocumentCase{route, "a document written in", written.ID, short, http.StatusOK, apicode.Code{}},
			hiddenDocumentCase{route, "an untouched document of an open issue", untouched.ID, short, http.StatusOK, apicode.Code{}},
			hiddenDocumentCase{route, "a closed issue's document", closed.ID, short, http.StatusOK, apicode.Code{}},
			hiddenDocumentCase{route, "a project's document", rig.Private.Document, short, http.StatusOK, apicode.Code{}},
			hiddenDocumentCase{route, "a document an earlier build marked deleted", marked.ID, short, http.StatusGone, apicode.ArtifactDeleted})
	}

	callers := append(rig.DeniedCallers(t), rig.CredentialCallers(t)...)
	owner := apitest.DocumentCaller{Name: "the project's owner", Present: func(r *http.Request) { r.Header.Set("X-Dispatch-User", apitest.BrokerTestPerson) }}
	keyOf := func(caller apitest.DocumentCaller, route core.ApiRouteForTest, key string) string {
		if caller.Anonymous || !core.KeyedMethodForTest(route) {
			return ""
		}
		return key
	}
	beforeShortIDs := func(code apicode.Code) bool { return code == apicode.OAuthScopeRequired }
	beforeTheGate := beforeShortIDs
	for _, caller := range callers {
		if caller.Anonymous {
			continue
		}
		if shown := rig.Answer(caller, http.MethodGet, "/api/v1/artifacts/"+rig.Public.Document, "", ""); shown.Code != http.StatusOK {
			t.Fatalf("%s's read of the public project's document: status=%d body=%s, want 200", caller.Name, shown.Code, shown.Body.String())
		}
		if hidden := rig.Answer(caller, http.MethodGet, "/api/v1/artifacts/"+rig.Private.Document, "", ""); hidden.Code != http.StatusNotFound {
			t.Fatalf("%s's read of the private project's document: status=%d body=%s, want 404", caller.Name, hidden.Code, hidden.Body.String())
		}
	}

	prefix := rig.Private.Document[:8]
	twin := prefix + "-0000-4000-8000-000000000001"
	apitest.SeedExec(t, rig.Database, "a public document whose id starts as the private handbook's does", `
		insert into artifacts
		select (jsonb_populate_record(null::artifacts, to_jsonb(a) || jsonb_build_object(
			'id', $2::text, 'slug', 'twin-md', 'name', 'twin.md', 'ref_key', a.project_key || '/twin-md'))).*
		from artifacts a where a.id = $1::uuid`, rig.Public.Document, twin)
	apitest.SeedExec(t, rig.Database, "the twin's versions", `
		insert into artifact_versions
		select (jsonb_populate_record(null::artifact_versions, to_jsonb(v) || jsonb_build_object(
			'id', gen_random_uuid(), 'artifact_id', $2::text))).*
		from artifact_versions v where v.artifact_id = $1::uuid`, rig.Public.Document, twin)

	state := func() string {
		var read string
		if err := rig.Database.Pool.QueryRow(context.Background(), `
			select concat_ws(E'\n',
				(select string_agg(to_jsonb(a)::text, ',' order by a.id) from artifacts a where a.id = any($1::uuid[])),
				(select string_agg(n.id || ':' || n.state, ',' order by n.id) from graph_nodes n
				 where n.kind = 'artifact' and n.id in (select ref_key from artifacts where id = any($1::uuid[]))),
				(select string_agg(to_jsonb(d)::text, ',' order by d.artifact_id) from artifact_deletions d where d.artifact_id = any($1::uuid[])),
				(select string_agg(i.key || ' ' || i.status || ' ' || i.last_seq, ',' order by i.key) from issues i where i.key = any($2)),
				(select count(*)::text from artifact_versions),
				(select count(*)::text from doc_updates),
				(select count(*)::text from events))
		`, documents, []string{open, closing}).Scan(&read); err != nil {
			t.Fatalf("read what a request could change of the documents: %v", err)
		}
		return read
	}
	before := state()

	compared := 0
	for _, c := range cases {
		route := tableRoute(t, c.route)
		for index, caller := range callers {
			hiddenKey := keyOf(caller, route, "hidden-"+strconv.Itoa(compared)+"-"+strconv.Itoa(index))
			missingKey := keyOf(caller, route, "absent-"+strconv.Itoa(compared)+"-"+strconv.Itoa(index))
			hidden := rig.Answer(caller, route.Method, c.Path(c.document), "", hiddenKey)
			missing := rig.Answer(caller, route.Method, c.Path(apitest.MissingDocument), "", missingKey)
			compared++
			as := strings.NewReplacer(apitest.MissingDocument, c.document, shortDocumentID(apitest.MissingDocument), shortDocumentID(c.document), missingKey, hiddenKey)
			if missingKey == "" {
				as = strings.NewReplacer(apitest.MissingDocument, c.document, shortDocumentID(apitest.MissingDocument), shortDocumentID(c.document))
			}
			if differences := apitest.AnswerDifferences(hidden, missing, as); len(differences) > 0 {
				t.Errorf("%s, %s: the private project's document %s", c.Name(), caller.Name, strings.Join(differences, "; "))
			}
			if code, refused := caller.Refuses[c.route]; refused && (!c.short || beforeShortIDs(code)) && (route.Sight != core.SightPathForTest || beforeTheGate(code)) {
				if fault := refusalFault(t, route, hidden, code); fault != "" {
					t.Errorf("%s, %s: %s", c.Name(), caller.Name, fault)
				}
			}
		}
	}

	for _, name := range []string{
		"GET /api/v1/artifacts/{id}", "GET /api/v1/artifacts/{id}/text", "DELETE /api/v1/artifacts/{id}", "DELETE /api/v2/artifacts/{id}",
		"POST /api/v1/artifacts/{id}/restores", "POST /api/v2/artifacts/{id}/restores",
	} {
		route := tableRoute(t, name)
		for index, caller := range callers {
			if caller.Anonymous {
				continue
			}
			shortKey := keyOf(caller, route, "twin-short-"+strconv.Itoa(compared)+"-"+strconv.Itoa(index))
			otherKey := keyOf(caller, route, "twin-other-"+strconv.Itoa(compared)+"-"+strconv.Itoa(index))
			short := rig.Answer(caller, route.Method, strings.Replace(route.Pattern, "{id}", prefix, 1), "", shortKey)
			other, as := twin, strings.NewReplacer(otherKey, shortKey)
			code, refused := caller.Refuses[name]
			if refused && beforeShortIDs(code) {
				other, as = apitest.MissingDocument[:8], strings.NewReplacer(apitest.MissingDocument[:8], prefix, otherKey, shortKey)
			}
			answer := rig.Answer(caller, route.Method, strings.Replace(route.Pattern, "{id}", other, 1), "", otherKey)
			compared++
			want := map[string]int{http.MethodGet: http.StatusOK, http.MethodDelete: http.StatusBadRequest, http.MethodPost: http.StatusConflict}[route.Method]
			switch {
			case refused:
				if fault := refusalFault(t, route, answer, code); fault != "" {
					t.Errorf("%s, %s: the twin's own answer: %s", name, caller.Name, fault)
				}
			case answer.Code != want:
				t.Errorf("%s, %s: the twin's own answer is %d %s, want %d", name, caller.Name, answer.Code, answer.Body.String(), want)
			}
			named := name + " by the short id " + prefix + ", which the private handbook shares with a public twin, " + caller.Name
			if differences := apitest.AnswerDifferences(short, answer, as); len(differences) > 0 {
				t.Errorf("%s: %s; want the twin's own answer", named, strings.Join(differences, "; "))
			}
			if trace := privateTrace(short, rig.Private.Document, callerOf(t, rig, caller)); trace != "" {
				t.Errorf("%s: the answer names the private project's document: %s", named, trace)
			}
		}
	}
	if read := rig.Answer(owner, http.MethodGet, "/api/v1/artifacts/"+prefix, "", ""); read.Code != http.StatusConflict ||
		!strings.Contains(read.Body.String(), rig.Private.Document) || !strings.Contains(read.Body.String(), twin) {
		t.Errorf("the owner's read by the short id %s: status=%d body=%s, want 409 ID_AMBIGUOUS listing the private handbook and its twin",
			prefix, read.Code, read.Body.String())
	}
	if after := state(); after != before {
		t.Errorf("the requests of the callers who do not read the project changed the documents from\n%s\nto\n%s\nwant nothing changed", before, after)
	}

	for index, c := range cases {
		route := tableRoute(t, c.route)
		answer := rig.Answer(owner, route.Method, c.Path(c.document), "", keyOf(owner, route, "owner-"+strconv.Itoa(index)))
		if c.code.IsZero() {
			if answer.Code != c.status {
				t.Errorf("%s, the owner: status=%d body=%s, want %d", c.Name(), answer.Code, answer.Body.String(), c.status)
			}
			continue
		}
		if code, _ := testserver.RefusalOf(t, answer); answer.Code != c.status || code != c.code.V1Name() {
			t.Errorf("%s, the owner: status=%d body=%s, want %d %s", c.Name(), answer.Code, answer.Body.String(), c.status, c.code.V1Name())
		}
	}
	t.Logf("compared %d requests of %d cases, each with an id no document has", compared, len(cases))
}

func refusalFault(t *testing.T, route core.ApiRouteForTest, answer *httptest.ResponseRecorder, code apicode.Code) string {
	t.Helper()
	name, status := code.V1Name(), code.V1Status()
	if route.Version == core.ApiV2ForTest {
		name, status = code.Name(), code.Status()
	}
	if got, _ := testserver.RefusalOf(t, answer); answer.Code != status || got != name {
		return fmt.Sprintf("status=%d body=%s, want %d %s", answer.Code, strings.TrimSpace(answer.Body.String()), status, name)
	}
	return ""
}

func privateTrace(answer *httptest.ResponseRecorder, hidden, own string) string {
	var traces []string
	for _, mark := range []string{hidden, apitest.PrivateTestProject} {
		if strings.Contains(answer.Body.String(), mark) {
			traces = append(traces, "the body holds "+mark)
		}
		for key, values := range answer.Header() {
			if key == callerheadertest.Header && mark == apitest.PrivateTestProject && own != "" && slices.Equal(values, []string{own}) {
				continue
			}
			if strings.Contains(strings.Join(values, ", "), mark) {
				traces = append(traces, "the header "+key+" holds "+mark)
			}
		}
	}
	return strings.Join(traces, "; ")
}

func callerOf(t *testing.T, rig *testserver.PrivateDocumentRig, caller apitest.DocumentCaller) string {
	t.Helper()
	answer := rig.Answer(caller, http.MethodGet, "/api/v2/me", "", "")
	if answer.Code != http.StatusOK {
		return ""
	}
	return api.CallerHeaderValueForTest(apitest.DecodeBody[api.MeV2ForTest](t, answer))
}

func TestAShortIDOfAPrivateProjectsItemNamesNothingToACallerWhoDoesNotReadIt(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateDocumentRig(t, testserver.TestServerOptions{})
	callers := rig.DeniedCallers(t)
	owner := apitest.DocumentCaller{Name: "the project's owner", Present: func(r *http.Request) { r.Header.Set("X-Dispatch-User", apitest.BrokerTestPerson) }}
	read := func(caller apitest.DocumentCaller, path string) *httptest.ResponseRecorder {
		return rig.Answer(caller, http.MethodGet, path, "", "")
	}
	for _, kind := range []struct{ name, table, column, route, one, two, none string }{
		{"ask", "asks", "question", "/api/v1/asks/", "a1000001", "a1000002", "a1000009"},
		{"comment", "comments", "body", "/api/v1/comments/", "c1000001", "c1000002", "c1000009"},
		{"message", "messages", "body", "/api/v1/messages/", "d1000001", "d1000002", "d1000009"},
	} {
		alone, shared, twin := apitest.ChosenID(kind.one, 1), apitest.ChosenID(kind.two, 1), apitest.ChosenID(kind.two, 2)
		for _, row := range []struct{ id, issue, text string }{
			{alone, rig.Private.Issue, "The private " + kind.name + " no other carries the prefix of."},
			{shared, rig.Private.Issue, "The private " + kind.name + " that shares its prefix."},
			{twin, rig.Public.Issue, "The public " + kind.name + " that shares its prefix."},
		} {
			apitest.SeedExec(t, rig.Database, "a "+kind.name, `insert into `+kind.table+` (id, issue_key, author, `+kind.column+`) values ($1::uuid, $2, $3::jsonb, $4)`,
				row.id, row.issue, apitest.IdPrefixAuthor, row.text)
			if kind.name == "ask" {
				apitest.SeedAskOpenedEvent(t, rig.Database, row.issue, row.id)
			}
		}
		for _, caller := range callers {
			if caller.Anonymous {
				continue
			}
			named := kind.name + ", " + caller.Name
			short := read(caller, kind.route+kind.one)
			if differences := apitest.AnswerDifferences(short, read(caller, kind.route+kind.none), strings.NewReplacer(kind.none, kind.one)); len(differences) > 0 {
				t.Errorf("%s: the short id %s only a private %s carries %s; want the answer of a short id nothing carries",
					named, kind.one, kind.name, strings.Join(differences, "; "))
			}
			own := callerOf(t, rig, caller)
			if trace := privateTrace(short, alone, own); trace != "" {
				t.Errorf("%s: the answer to the short id %s names the private project's %s: %s", named, kind.one, kind.name, trace)
			}
			short = read(caller, kind.route+kind.two)
			if differences := apitest.AnswerDifferences(short, read(caller, kind.route+twin), strings.NewReplacer()); len(differences) > 0 {
				t.Errorf("%s: the short id %s a private %s shares with a public one %s; want the public one's own answer",
					named, kind.two, kind.name, strings.Join(differences, "; "))
			}
			if trace := privateTrace(short, shared, own); trace != "" {
				t.Errorf("%s: the answer to the short id %s names the private project's %s: %s", named, kind.two, kind.name, trace)
			}
		}
		if named := read(owner, kind.route+kind.one); named.Code != http.StatusOK || !strings.Contains(named.Body.String(), alone) {
			t.Errorf("%s, the owner: the short id %s: status=%d body=%s, want 200 naming %s", kind.name, kind.one, named.Code, named.Body.String(), alone)
		}
		if listed := read(owner, kind.route+kind.two); listed.Code != http.StatusConflict || !strings.Contains(listed.Body.String(), shared) ||
			!strings.Contains(listed.Body.String(), twin) {
			t.Errorf("%s, the owner: the short id %s: status=%d body=%s, want 409 ID_AMBIGUOUS listing %s and %s",
				kind.name, kind.two, listed.Code, listed.Body.String(), shared, twin)
		}
	}
}
