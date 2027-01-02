//go:build testhooks

package sight_test

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
)

func publicAnswerFault(public, missing *httptest.ResponseRecorder, as *strings.Replacer) string {
	return strings.Join(apitest.AnswerDifferences(public, missing, as), "; ")
}

func hiddenDocumentCallers(t *testing.T, rig *testserver.PrivateDocumentRig) (callers []apitest.DocumentCaller, spells map[string]bool) {
	t.Helper()
	people, credentials := rig.DeniedCallers(t), rig.CredentialCallers(t)
	return append(people, credentials...), map[string]bool{people[0].Name: true, credentials[0].Name: true}
}

func answerAt(t *testing.T, rig *testserver.PrivateDocumentRig, table []core.ApiRouteForTest, route core.ApiRouteForTest, caller apitest.DocumentCaller, target, body, key string) *httptest.ResponseRecorder {
	t.Helper()
	if !route.Ref.Entry {
		return rig.Answer(caller, route.Method, target, body, key)
	}
	written := body
	if !json.Valid([]byte(body)) {
		written = testserver.RouteProbeBody(route)
	}
	asked := testserver.AtPublicAddress(t, table, route, target, json.RawMessage(written))
	if route.Method != http.MethodGet && written == body {
		encoded, err := json.Marshal(asked.Body)
		if err != nil {
			t.Fatalf("encode the body of a request to %s: %v", asked.Target, err)
		}
		body = string(encoded)
	}
	return rig.Answer(caller, asked.Method, asked.Target, body, key)
}

// TestAPrivateProjectsDocumentAnswersAsAMissingOne: each GET of the table that names a document,
// test hooks out, answers the unlisted person - at a browser and by their personal token -, a
// request with no credential and each agent credential that does not read the private project
// (credentialCallers) a read of the private project's document as it answers a read of a document,
// an issue or a project that does not exist: the status, every header and the body, once the
// missing target is read as the private one in them (answerDifferences). Each is read plainly and
// with a query value the route refuses or ignores (include_deleted=x), and a route that names a
// version by number with version 0 too. A route whose path names the document by its id answers
// every input exactly as for a missing id, whatever it refuses before it reads the document; one
// that names it by its issue's or its project's key may answer an input a missing target is refused
// for before it is read with that route's refusal of a missing target instead (hiddenAnswerFault),
// a residual row security closes. A request with no credential is answered for the public
// project's document as for a missing one too. A route whose path names the document by its id is
// read with the id in each of apitest.DocumentIDSpellings by the two callers of
// hiddenDocumentCallers that send them, so no spelling tells a private document from a missing one.
// If this test fails because it is brittle, delete it.
func TestAPrivateProjectsDocumentAnswersAsAMissingOne(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateDocumentRig(t, testserver.TestServerOptions{Register: apptest.RegisterModules})
	callers, spells := hiddenDocumentCallers(t, rig)
	compared, residuals := 0, 0
	visits := apptest.VisitsOfEntries(t, false, func(route core.ApiRouteForTest) bool {
		return route.Method == http.MethodGet && testserver.NamesADocument(route)
	})
	table := apptest.Table(false)
	for _, caller := range callers {
		for _, route := range core.RoutesAndEntries(table) {
			if route.Method != http.MethodGet || !testserver.NamesADocument(route) {
				continue
			}
			spellings := apitest.DocumentIDSpellings
			if !strings.Contains(route.Pattern, "{id}") || !spells[caller.Name] {
				spellings = apitest.DocumentIDSpellings[:1]
			}
			inputs := []struct{ name, number, query string }{{"plainly", "1", ""}, {"with include_deleted=x", "1", "?include_deleted=x"}}
			if strings.Contains(route.Pattern, "{number}") {
				inputs = append(inputs, struct{ name, number, query string }{"at version 0", "0", ""})
			}
			notFound := answerAt(t, rig, table, route, callers[0], testserver.MissingPlace.Path(route.Pattern), "", "")
			visits.Add(route)
			for _, spelling := range spellings {
				for _, input := range inputs {
					compared++
					name := route.Method + " " + route.Pattern + " " + input.name + ", the id in " + spelling.Name + ", " + caller.Name
					private, public, missing := rig.Private, rig.Public, testserver.MissingPlace
					private.Document, public.Document, missing.Document = spelling.Spell(rig.Private.Document), spelling.Spell(rig.Public.Document), spelling.Spell(apitest.MissingDocument)
					private.Number, public.Number, missing.Number = input.number, input.number, input.number
					hidden := answerAt(t, rig, table, route, caller, private.Path(route.Pattern)+input.query, "", "")
					answer := answerAt(t, rig, table, route, caller, missing.Path(route.Pattern)+input.query, "", "")
					fault, residual := apitest.HiddenAnswerFault(hidden, answer, notFound, missing.As(private, rig.Private, ""), testserver.MissingPlace.As(private, rig.Private, ""),
						testserver.TargetWildcard(route) == "id")
					if residual {
						residuals++
					}
					if fault != "" {
						t.Errorf("%s: the private project's document %s", name, fault)
					}
					if !caller.Anonymous {
						continue
					}
					shown := answerAt(t, rig, table, route, caller, public.Path(route.Pattern)+input.query, "", "")
					if fault := publicAnswerFault(shown, answer, missing.As(public, rig.Public, "")); fault != "" {
						t.Errorf("%s: the public project's document %s", name, fault)
					}
				}
			}
		}
	}
	if compared == 0 {
		t.Fatal("compared no GET route that names a document")
	}
	t.Logf("compared %d GET reads of routes that name a document, %d of them answered as a missing target refused for its input", compared, residuals)
}

// TestAWriteToAPrivateProjectsDocumentAnswersAsAMissingOnePart1: each write of the table that names a
// document, test hooks out, answers the unlisted person - at a browser and by their personal token
// -, a request with no credential and each agent credential that does not read the private project
// (credentialCallers) a write to the private project's document as the same write to a document, an
// issue or a project that does not exist (answerDifferences), with each of its bodies: the write's
// probe body, a malformed one its handler or its decoder refuses, where the probe body is one the
// handler refuses first a body it takes (validBodies), and the body the credential's own write
// carries where it carries one (documentCaller.body). A route whose path names the
// document by its id answers each body exactly as for a missing id, whatever it refuses before it
// reads the document; one that names it by its issue's or its project's key may answer a body a
// missing target is refused for before it is read with that route's refusal of a missing target
// instead (hiddenAnswerFault), a residual row security closes. A request with no credential is
// answered for the public project's document as for a missing one too; it is sent with no
// Idempotency-Key, which the keyed layer would refuse before anything else for want of a caller.
// Every other write is sent with an
// Idempotency-Key, and the hidden write is sent again under its key: the keyed layer stores the
// refusal, so the replay is the same answer. A route whose path names the document by its id is
// written with the id in each of apitest.DocumentIDSpellings by the two callers of
// hiddenDocumentCallers that send them. A caller whose writes answer a hidden
// document as a missing one by its id alone (documentCaller.writesByIDAlone) is sent those routes
// alone. The three parts share the callers, and the spellings of a caller that sends them; each
// part visits every route.
// If this test fails because it is brittle, delete it.
func TestAWriteToAPrivateProjectsDocumentAnswersAsAMissingOnePart1(t *testing.T) {
	t.Parallel()
	writesToAHiddenDocumentAnswerAsAMissingOne(t)
}

func TestAWriteToAPrivateProjectsDocumentAnswersAsAMissingOnePart2(t *testing.T) {
	t.Parallel()
	writesToAHiddenDocumentAnswerAsAMissingOne(t)
}

func TestAWriteToAPrivateProjectsDocumentAnswersAsAMissingOnePart3(t *testing.T) {
	t.Parallel()
	writesToAHiddenDocumentAnswerAsAMissingOne(t)
}

func hiddenDocumentWriteTests() []func(*testing.T) {
	return []func(*testing.T){
		TestAWriteToAPrivateProjectsDocumentAnswersAsAMissingOnePart1,
		TestAWriteToAPrivateProjectsDocumentAnswersAsAMissingOnePart2,
		TestAWriteToAPrivateProjectsDocumentAnswersAsAMissingOnePart3,
	}
}

func writesToAHiddenDocumentAnswerAsAMissingOne(t *testing.T) {
	t.Helper()
	tests := hiddenDocumentWriteTests()
	parts := len(tests)
	part := testPartOf(t, parts, tests)
	rig := testserver.NewPrivateDocumentRig(t, testserver.TestServerOptions{Register: apptest.RegisterModules})
	callers, spells := hiddenDocumentCallers(t, rig)
	compared, residuals := 0, 0
	visits := apptest.VisitsOfEntries(t, false, func(route core.ApiRouteForTest) bool {
		return route.Method != http.MethodGet && testserver.NamesADocument(route)
	})
	table := apptest.Table(false)
	for sent, caller := range callers {
		for index, route := range core.RoutesAndEntries(table) {
			if route.Method == http.MethodGet || !testserver.NamesADocument(route) || caller.WritesByIDAlone && !requestkit.ReadsDocumentByIDForTest(route, testserver.DocumentPathOf(route)) {
				continue
			}
			name := route.Method + " " + route.Pattern
			bodies := []string{string(testserver.RouteProbeBody(route)), "{"}
			taken, hasTaken := apitest.ValidBodies[name]
			if hasTaken {
				bodies = append(bodies, taken)
			}
			if caller.Body != "" {
				bodies = append(bodies, caller.Body)
			}
			spellings := apitest.DocumentIDSpellings
			if !strings.Contains(route.Pattern, "{id}") || !spells[caller.Name] {
				spellings = apitest.DocumentIDSpellings[:1]
			}
			first := (part - sent%parts + parts) % parts
			if first >= len(spellings) {
				continue
			}
			notFoundKey := fmt.Sprintf("not-found-%d-%d", sent, index)
			notFound := answerAt(t, rig, table, route, callers[0], testserver.MissingPlace.Path(route.Pattern), cmp.Or(taken, string(testserver.RouteProbeBody(route))), notFoundKey)
			visits.Add(route)
			for written, body := range bodies {
				for spelled := first; spelled < len(spellings); spelled += parts {
					spelling := spellings[spelled]
					compared++
					private, public, missing := rig.Private, rig.Public, testserver.MissingPlace
					private.Document, public.Document, missing.Document = spelling.Spell(rig.Private.Document), spelling.Spell(rig.Public.Document), spelling.Spell(apitest.MissingDocument)
					hiddenKey, missingKey := "", ""
					if !caller.Anonymous {
						hiddenKey = fmt.Sprintf("hidden-write-%d-%d-%d-%d", sent, index, written, spelled)
						missingKey = fmt.Sprintf("missing-write-%d-%d-%d-%d", sent, index, written, spelled)
					}
					hidden := answerAt(t, rig, table, route, caller, private.Path(route.Pattern), body, hiddenKey)
					answer := answerAt(t, rig, table, route, caller, missing.Path(route.Pattern), body, missingKey)
					keys := ""
					if !caller.Anonymous {
						keys = missingKey + "=" + hiddenKey
					}
					fault, residual := apitest.HiddenAnswerFault(hidden, answer, notFound, missing.As(private, rig.Private, keys),
						testserver.MissingPlace.As(private, rig.Private, notFoundKey+"="+hiddenKey), testserver.TargetWildcard(route) == "id")
					if residual {
						residuals++
					}
					if fault != "" {
						t.Errorf("%s with %s, the id in %s, %s: the private project's document %s", name, body, spelling.Name, caller.Name, fault)
					}
					if caller.Anonymous {
						shown := answerAt(t, rig, table, route, caller, public.Path(route.Pattern), body, "")
						if fault := publicAnswerFault(shown, answer, missing.As(public, rig.Public, "")); fault != "" {
							t.Errorf("%s with %s, the id in %s, %s: the public project's document %s", name, body, spelling.Name, caller.Name, fault)
						}
						continue
					}
					if replay := answerAt(t, rig, table, route, caller, private.Path(route.Pattern), body, hiddenKey); replay.Code != hidden.Code ||
						replay.Body.String() != hidden.Body.String() {
						t.Errorf("%s with %s, the id in %s, %s: the hidden write's replay under its key answers %d %s, want its first answer %d %s",
							name, body, spelling.Name, caller.Name, replay.Code, strings.TrimSpace(replay.Body.String()), hidden.Code,
							strings.TrimSpace(hidden.Body.String()))
					}
				}
			}
		}
	}
	if compared == 0 {
		t.Fatal("compared no write that names a document")
	}
	t.Logf("compared %d writes that name a document, %d of them answered as a missing target refused for its body", compared, residuals)
}

var graphDocumentReads = []string{
	"/api/v1/references?to={document}",
	"/api/v1/references?from={document}",
	"/api/v1/references?to={block}",
	"/api/v1/references?from={spec}",
	"/api/v2/references?to={document}",
	"/api/v2/references?from={block}",
	"/api/v1/reference-targets?ref={document}&ref={block}&ref={spec}",
	"/api/v2/reference-targets?ref={document}&ref={block}",
	"/api/v2/references?from={document}",
	"/api/v2/references?from={spec}",
	"/api/v1/references/questions?kind=artifact&id={id}",
	"/api/v1/references/questions?kind=comment&id={comment}",
	"/api/v2/asks?source=artifact:{id}",
	"/api/v2/asks?source=comment:{comment}",
}

var issueAddressReads = []string{
	"/api/v1/references?from={issue_document}",
	"/api/v2/references?from={issue_document}",
}

var issueIDReads = []string{
	"/api/v1/artifacts/{id}/references",
	"/api/v2/artifacts/{id}/references?direction=out",
}

// TestAGraphReadOfAPrivateProjectsDocumentAnswersAsAMissingOne: each read of the reference graph
// that names a document of a project (graphDocumentReads) or a document of an issue beside its spec
// (issueAddressReads, issueIDReads) answers the unlisted person, at a browser and by a personal
// token, a private project's document exactly as it answers a document that does not exist
// (answerDifferences). Each of issueAddressReads answers them the same before the issue's document
// is written and after.
// The owner and the listed person read the private project's document, and the unlisted person reads
// the public project's, each with an answer that is not a missing document's.
func TestAGraphReadOfAPrivateProjectsDocumentAnswersAsAMissingOne(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateDocumentRig(t, testserver.TestServerOptions{})
	testserver.AwaitSettled(t, rig.Database, rig.Private.Document, rig.Public.Document)
	commentOn := func(place testserver.DocumentPlace) string {
		t.Helper()
		written := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/artifacts/"+place.Document+"/comments",
			map[string]any{"body": "A note on the handbook of " + place.Project + "."}, apitest.BrokerTestPerson)
		apitest.RequireTaken(t, "comment on "+place.Project+"'s handbook", written, http.StatusCreated)
		return apitest.DecodeBody[model.Comment](t, written).ID
	}
	comments := map[string]string{rig.Private.Project: commentOn(rig.Private), rig.Public.Project: commentOn(rig.Public),
		testserver.MissingPlace.Project: apitest.MissingComment}
	target := func(place testserver.DocumentPlace, pattern string) string {
		return strings.NewReplacer(
			"{document}", url.QueryEscape(place.Address()),
			"{block}", url.QueryEscape(place.Address()+"#b-"+apitest.HandbookQuestion),
			"{spec}", url.QueryEscape("dispatch://"+place.Issue+"/spec"),
			"{issue_document}", url.QueryEscape("dispatch://"+place.Issue+"/artifact/"+place.DocumentSlug),
			"{id}", place.Document,
			"{comment}", comments[place.Project],
		).Replace(pattern)
	}
	compare := func(patterns []string, private, public, none testserver.DocumentPlace) {
		t.Helper()
		for _, pattern := range patterns {
			for _, caller := range rig.DeniedCallers(t) {
				hidden := rig.Answer(caller, http.MethodGet, target(private, pattern), "", "")
				missing := rig.Answer(caller, http.MethodGet, target(none, pattern), "", "")
				for _, difference := range apitest.AnswerDifferences(hidden, missing, private.MissingAs(comments[private.Project])) {
					t.Errorf("GET %s, %s: the private project's document %s", pattern, caller.Name, difference)
				}
			}
			missing := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, target(none, pattern), nil, apitest.UnlistedPerson)
			missingBody := apitest.ReadTimeField.ReplaceAllString(missing.Body.String(), "")
			for _, reader := range []struct {
				who   string
				place testserver.DocumentPlace
				login string
			}{
				{"the private project's owner", private, apitest.BrokerTestPerson},
				{"the person its access list names", private, apitest.ListedPerson},
				{"the unlisted person, for the public project's document,", public, apitest.UnlistedPerson},
			} {
				read := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, target(reader.place, pattern), nil, reader.login)
				if read.Code == missing.Code && apitest.ReadTimeField.ReplaceAllString(read.Body.String(), "") ==
					reader.place.MissingAs(comments[reader.place.Project]).Replace(missingBody) {
					t.Errorf("GET %s: %s is answered as for a missing document: %d %s", pattern, reader.who, read.Code, strings.TrimSpace(read.Body.String()))
				}
			}
		}
	}
	compare(graphDocumentReads, rig.Private, rig.Public, testserver.MissingPlace)

	unwritten, missing := rig.Private, testserver.MissingPlace
	unwritten.DocumentSlug, missing.DocumentSlug = "verification-md", "verification-md"
	callers := rig.DeniedCallers(t)
	before := map[string]*httptest.ResponseRecorder{}
	for _, pattern := range issueAddressReads {
		for _, caller := range callers {
			before[pattern+caller.Name] = rig.Answer(caller, http.MethodGet, target(unwritten, pattern), "", "")
		}
	}
	verification := func(place testserver.DocumentPlace) testserver.DocumentPlace {
		t.Helper()
		written := apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+place.Issue, "verification.md", "# Verification\n\nThe checks of "+place.Project+" hold.\n")
		place.Document, place.DocumentSlug = written.Artifact.ID, written.Artifact.Slug
		return place
	}
	private, public := verification(rig.Private), verification(rig.Public)
	testserver.AwaitSettled(t, rig.Database, private.Document, public.Document)
	if private.DocumentSlug != unwritten.DocumentSlug {
		t.Fatalf("the issue's document has the slug %s, want %s, which was asked for before it was written", private.DocumentSlug, unwritten.DocumentSlug)
	}
	for _, pattern := range issueAddressReads {
		for _, caller := range callers {
			after := rig.Answer(caller, http.MethodGet, target(private, pattern), "", "")
			for _, difference := range apitest.AnswerDifferences(after, before[pattern+caller.Name], strings.NewReplacer()) {
				t.Errorf("GET %s, %s: the private project's document, once it is written, %s", pattern, caller.Name, difference)
			}
		}
	}
	compare(issueAddressReads, private, public, missing)
	compare(issueIDReads, private, public, missing)
}

// TestAQuestionMapTagAnswersAsAMissingDocumentOnceItsReaderLeavesTheProject: a reader's sealed ETag
// of a document's question map answers 304 while they read the document's project, and once they no
// longer do the same If-None-Match is answered exactly as the read of a document that does not exist
// (answerDifferences), with no 304. The listed person is taken off the private project's list,
// which also moves the project's revision every tag of its documents seals; the unlisted person,
// a full member who reads the public project, is made a restricted member, which moves no revision,
// so the owner's tag of the public project's document still answers 304 after it and the refusal
// is the check of the project's rule alone.
func TestAQuestionMapTagAnswersAsAMissingDocumentOnceItsReaderLeavesTheProject(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateDocumentRig(t, testserver.TestServerOptions{})
	testserver.AwaitSettled(t, rig.Database, rig.Private.Document, rig.Public.Document)
	questions := func(document, login, tag string) *httptest.ResponseRecorder {
		request := apitest.NewDispatchRequest(t, http.MethodGet, "/api/v1/references/questions?kind=artifact&id="+document, nil, login)
		if tag != "" {
			request.Header.Set("If-None-Match", tag)
		}
		response := httptest.NewRecorder()
		rig.Handler.ServeHTTP(response, request)
		return response
	}
	tagOf := func(place testserver.DocumentPlace, login string) string {
		t.Helper()
		read := questions(place.Document, login, "")
		tag := read.Header().Get("ETag")
		if read.Code != http.StatusOK || tag == "" {
			t.Fatalf("%s reads %s's document's question map %d with ETag %q, want 200 and a tag", login, place.Project, read.Code, tag)
		}
		if again := questions(place.Document, login, tag); again.Code != http.StatusNotModified {
			t.Fatalf("%s's tag of %s's document answers %d, want 304", login, place.Project, again.Code)
		}
		return tag
	}
	listedTag, unlistedTag, ownerTag := tagOf(rig.Private, apitest.ListedPerson), tagOf(rig.Public, apitest.UnlistedPerson), tagOf(rig.Public, apitest.BrokerTestPerson)
	apitest.AccessWrite(t, rig.Database, "take the listed person off the private project's list", func(tx pgx.Tx) error {
		_, _, err := access.RemovePrincipal(context.Background(), tx, rig.Deps.Events, apitest.PrivateTestProject, access.PrincipalPerson, apitest.ListedPerson,
			model.Actor{Kind: "user", ID: apitest.BrokerTestPerson})
		return err
	})
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.UnlistedPerson, "restricted", "")
	if owned := questions(rig.Public.Document, apitest.BrokerTestPerson, ownerTag); owned.Code != http.StatusNotModified {
		t.Fatalf("the owner's tag of the public project's document answers %d after the unlisted person is made restricted, want 304", owned.Code)
	}
	for _, reader := range []struct {
		who, login, tag string
		place           testserver.DocumentPlace
	}{
		{"the person taken off the private project's list", apitest.ListedPerson, listedTag, rig.Private},
		{"the person made a restricted member", apitest.UnlistedPerson, unlistedTag, rig.Public},
	} {
		hidden, missing := questions(reader.place.Document, reader.login, reader.tag), questions(apitest.MissingDocument, reader.login, reader.tag)
		for _, difference := range apitest.AnswerDifferences(hidden, missing, reader.place.MissingAs(apitest.MissingComment)) {
			t.Errorf("%s's tag of %s's document's question map: %s", reader.who, reader.place.Project, difference)
		}
	}
}

// TestAMarkOfAPrivateProjectsDocumentAnswersAsAMissingDocument: PATCH /api/v2/me/marks, whose body
// names each mark's target, answers the unlisted person's mark of a private project's document,
// alone or after a mark it may write, exactly as the mark of a document that does not exist, and
// writes no mark of it; the owner and the listed person mark it.
func TestAMarkOfAPrivateProjectsDocumentAnswersAsAMissingDocument(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateDocumentRig(t, testserver.TestServerOptions{})
	marks := func(documents ...string) map[string]any {
		items := []map[string]any{}
		for _, document := range documents {
			items = append(items, map[string]any{"kind": "document", "id": document, "read_version": 1})
		}
		return map[string]any{"items": items}
	}
	for _, order := range []struct {
		name            string
		hidden, missing map[string]any
	}{
		{"alone", marks(rig.Private.Document), marks(apitest.MissingDocument)},
		{"after the public project's document", marks(rig.Public.Document, rig.Private.Document), marks(rig.Public.Document, apitest.MissingDocument)},
		{"in upper case", marks(strings.ToUpper(rig.Private.Document)), marks(strings.ToUpper(apitest.MissingDocument))},
		{"with a hyphen after every four digits", marks(apitest.HyphenatedEveryFour(rig.Private.Document)), marks(apitest.HyphenatedEveryFour(apitest.MissingDocument))},
	} {
		hidden := apitest.DispatchRequest(t, rig.Handler, http.MethodPatch, "/api/v2/me/marks", order.hidden, apitest.UnlistedPerson)
		missing := apitest.DispatchRequest(t, rig.Handler, http.MethodPatch, "/api/v2/me/marks", order.missing, apitest.UnlistedPerson)
		for _, difference := range apitest.AnswerDifferences(hidden, missing, rig.Private.MissingAs(apitest.MissingComment)) {
			t.Errorf("PATCH /api/v2/me/marks naming the private project's document %s: %s", order.name, difference)
		}
	}
	if written := apitest.CountRows(t, rig.Database, `select count(*) from user_document_reads where artifact_id = $1::uuid`, rig.Private.Document); written != 0 {
		t.Errorf("the refused marks wrote %d read marks of the private project's document, want none", written)
	}
	for _, login := range []string{apitest.BrokerTestPerson, apitest.ListedPerson} {
		marked := apitest.DispatchRequest(t, rig.Handler, http.MethodPatch, "/api/v2/me/marks", marks(rig.Private.Document), login)
		apitest.RequireTaken(t, login+" marks the private project's document", marked, http.StatusOK)
	}
}

// TestADefineOfAPrivateProjectsDocumentAnswersAsAMissingDocument: a Define of words in a document,
// named by its id, answers the unlisted person a private project's document exactly as a document
// that does not exist, before any model call; the owner's Define of it is not refused as one.
// If this test fails because it is brittle, delete it.
func TestADefineOfAPrivateProjectsDocumentAnswersAsAMissingDocument(t *testing.T) {
	t.Parallel()
	stand := modeltest.New(t)
	rig := testserver.NewPrivateDocumentRig(t, testserver.TestServerOptions{
		RewriteDefine: requestkit.NewRewriteDefine(core.RewriteDefineConfig{Model: apitest.StandInModel(stand.URL), Rules: reviewer.DefaultRules}),
	})
	const path = "/api/v2/definitions"
	define := func(document, login string) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, rig.Handler, http.MethodPost, path, map[string]any{"document": document, "words": []string{"handbook"}}, login)
	}
	before := len(stand.Requests())
	hidden, missing := define(rig.Private.Document, apitest.UnlistedPerson), define(apitest.MissingDocument, apitest.UnlistedPerson)
	for _, difference := range apitest.AnswerDifferences(hidden, missing, rig.Private.MissingAs(apitest.MissingComment)) {
		t.Errorf("POST %s of the private project's document: %s", path, difference)
	}
	if asked := len(stand.Requests()) - before; asked != 0 {
		t.Errorf("POST %s of the private project's document asked the model %d times, want none", path, asked)
	}
	owned := apitest.WantStatus(t, "the owner's Define of the private document",
		define(rig.Private.Document, apitest.BrokerTestPerson), http.StatusCreated)
	id := apitest.DecodeBody[graphkit.DefinitionReadForTest](t, owned).ID
	apitest.WaitUntil(t, "the owner's Define completes before the next privacy check", func() bool {
		read := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path+"/"+id, nil, apitest.BrokerTestPerson)
		return read.Code == http.StatusOK && apitest.DecodeBody[graphkit.DefinitionReadForTest](t, read).State != graphkit.DefinitionDefiningForTest
	})
}

func TestADefineOfAHiddenAgentsFileAnswersAsAMissingOne(t *testing.T) {
	t.Parallel()
	const word = "cobaltlantern"
	stand := modeltest.New(t)
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{
		RewriteDefine: requestkit.NewRewriteDefine(core.RewriteDefineConfig{Model: apitest.StandInModel(stand.URL), Rules: reviewer.DefaultRules}),
	})
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.UnlistedPerson, "full", "")
	upload := func(name string) (id string) {
		t.Helper()
		if err := rig.Database.Pool.QueryRow(context.Background(), `
			insert into artifacts (session_id, slug, name, kind, created_by)
			values ('vaulted', $1::text || '-png', $1::text || '.png', 'image', '{"kind":"session","id":"vaulted"}')
			returning id::text`, name).Scan(&id); err != nil {
			t.Fatalf("store the session's file %s: %v", name, err)
		}
		return id
	}
	standing, deleted := upload("standing"), upload(word)
	apitest.SeedExec(t, rig.Database, "mark the file deleted", `insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count)
		values ($1::uuid, now(), '{"kind":"user","id":"alice"}', 1)`, deleted)
	apitest.SeedExec(t, rig.Database, "place the session in the private project",
		`insert into session_projects (session_id, project_key) values ('vaulted', $1)`, apitest.PrivateTestProject)
	apitest.SeedExec(t, rig.Database, "mark the session pairs filled", `insert into session_projects_filled default values`)
	apitest.SeedExec(t, rig.Database, "tie the session to a listed person", `insert into session_owners (session_id, login) values ('vaulted', $1)`, apitest.ListedPerson)
	define := func(document, login string) *httptest.ResponseRecorder {
		t.Helper()
		return apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v2/definitions",
			map[string]any{"document": document, "words": []string{"build"}}, login)
	}
	requireRead := func(login, when string) {
		t.Helper()
		if gone := define(deleted, login); gone.Code != http.StatusGone || !strings.Contains(gone.Body.String(), word) {
			t.Errorf("%s a deleted file answers %s %d %s, want 410 with its name", when, login, gone.Code, gone.Body.String())
		}
		if live := define(standing, login); live.Code != http.StatusBadRequest || !strings.Contains(live.Body.String(), "DEFINITION_INPUT") {
			t.Errorf("%s a standing file answers %s %d %s, want 400 DEFINITION_INPUT", when, login, live.Code, live.Body.String())
		}
	}
	requireRead(apitest.UnlistedPerson, "while no project is private")
	rig.MakePrivate(t)
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.ListedPerson, "full", apitest.PrivateTestProject)
	requireRead(apitest.ListedPerson, "while the project is private")
	missing := define(apitest.MissingDocument, apitest.UnlistedPerson)
	for what, document := range map[string]string{"standing": standing, "deleted": deleted} {
		for _, difference := range apitest.AnswerDifferences(define(document, apitest.UnlistedPerson), missing, strings.NewReplacer(apitest.MissingDocument, document)) {
			t.Errorf("the %s file %s", what, difference)
		}
	}
	if asked := len(stand.Requests()); asked != 0 {
		t.Errorf("the refused definitions asked the model %d times, want none", asked)
	}
}

func TestADefinitionStreamRefusesAReaderWhoseProjectAccessWasRemoved(t *testing.T) {
	t.Parallel()
	stand := modeltest.New(t)
	rig := testserver.NewPrivateDocumentRig(t, testserver.TestServerOptions{
		RewriteDefine: requestkit.NewRewriteDefine(core.RewriteDefineConfig{Model: apitest.StandInModel(stand.URL), Rules: reviewer.DefaultRules}),
	})
	const path = "/api/v2/definitions"
	const key = "define-before-project-revocation"
	input := map[string]any{"document": rig.Private.Document, "words": []string{"handbook"}}
	posted := apitest.WantStatus(t, "the listed person's Define",
		apitest.KeyedRequest(t, rig.Handler, http.MethodPost, path, input, apitest.ListedPerson, key), http.StatusCreated)
	id := apitest.DecodeBody[graphkit.DefinitionReadForTest](t, posted).ID
	target := path + "/" + id
	apitest.WantStatus(t, "the listed person subscribes", apitest.DispatchRequest(t, rig.Handler, http.MethodGet, target+"/stream", nil, apitest.ListedPerson), http.StatusOK)
	writeDraft := func(meaning string) {
		t.Helper()
		if _, err := rig.Database.Pool.Exec(t.Context(), `update definitions set finished_at = null, heartbeat_at = now(),
			draft = jsonb_build_object('definitions', jsonb_build_array(jsonb_build_object('words', 'handbook', 'meaning', $2::text)))
			where id = $1`, id, meaning); err != nil {
			t.Fatal(err)
		}
	}
	writeDraft("first visible draft")
	stream := &apitest.DefinitionStreamRecorder{ResponseRecorder: httptest.NewRecorder(), OnFirstFrame: func() {
		apitest.AccessWrite(t, rig.Database, "revoke the reader's project access", func(tx pgx.Tx) error {
			_, _, err := access.RemovePrincipal(t.Context(), tx, rig.Deps.Events, apitest.PrivateTestProject, access.PrincipalPerson, apitest.ListedPerson,
				model.Actor{Kind: "user", ID: apitest.BrokerTestPerson})
			return err
		})
		writeDraft("draft after revocation")
	}}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	request := httptest.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	request.Header.Set("X-Dispatch-User", apitest.ListedPerson)
	apitest.Accepting(apitest.EventStream, request)
	rig.Handler.ServeHTTP(stream, request)
	body := stream.Body.String()
	if !strings.Contains(body, "first visible draft") || strings.Contains(body, "draft after revocation") {
		t.Errorf("the open stream must stop showing drafts at revocation, got %q", body)
	}
	apitest.WantStatus(t, "the removed person cannot read the document",
		apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v1/artifacts/"+rig.Private.Document, nil, apitest.ListedPerson), http.StatusNotFound)
	for _, url := range []string{target + "/stream", target} {
		apitest.WantStatus(t, "the removed person cannot read "+url,
			apitest.DispatchRequest(t, rig.Handler, http.MethodGet, url, nil, apitest.ListedPerson), http.StatusNotFound)
	}
	if _, err := rig.Database.Pool.Exec(t.Context(), `update definitions set heartbeat_at = now() - interval '20 seconds' where id = $1`, id); err != nil {
		t.Fatal(err)
	}
	apitest.WantStatus(t, "the removed person cannot resume the old Define",
		apitest.KeyedRequest(t, rig.Handler, http.MethodPost, path, input, apitest.ListedPerson, key), http.StatusNotFound)
	if attempts := apitest.CountRows(t, rig.Database, `select attempts from definitions where id = $1`, id); attempts != 1 {
		t.Errorf("denied resumption changed the attempt count from 1 to %d", attempts)
	}
	listed := apitest.WantStatus(t, "read the removed person's definition list",
		apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/definitions", nil, apitest.ListedPerson), http.StatusOK)
	if strings.Contains(listed.Body.String(), id) {
		t.Errorf("the list includes the removed person's private definition")
	}
}

// TestABlockPrefixOfAPrivateProjectsDocumentAnswersAsAMissingDocument: a block written as the
// prefix of a block id (8 hex digits and more, which the prefix layer looks up among the document's
// blocks) on a private project's document answers the unlisted person exactly as the same block
// prefix on a document that does not exist (answerDifferences), at each block read and at the
// block's keep, sent with no body and with one, and with the document's id in each of
// documentIDSpellings, so the prefix layer's lookup of the document's blocks tells that
// person nothing of the document. A body the keep refuses before it reads the document, no body at
// all, is refused for the hidden document exactly as for the missing one: the keep's handler reads
// the hidden document as a missing one.
func TestABlockPrefixOfAPrivateProjectsDocumentAnswersAsAMissingDocument(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateDocumentRig(t, testserver.TestServerOptions{})
	const blockPrefix = "0123abcd"
	for _, spelling := range apitest.DocumentIDSpellings {
		private, missing := rig.Private, testserver.MissingPlace
		private.Document, missing.Document = spelling.Spell(rig.Private.Document), spelling.Spell(apitest.MissingDocument)
		as := strings.NewReplacer(missing.Document, private.Document, apitest.MissingDocument, rig.Private.Document)
		for _, request := range []struct {
			method, pattern string
			body            any
		}{
			{http.MethodGet, "/api/v1/artifacts/{id}/blocks/" + blockPrefix, nil},
			{http.MethodGet, "/api/v2/artifacts/{id}/blocks/" + blockPrefix, nil},
			{http.MethodPost, "/api/v1/artifacts/{id}/blocks/" + blockPrefix + "/keep", nil},
			{http.MethodPost, "/api/v1/artifacts/{id}/blocks/" + blockPrefix + "/keep", map[string]string{"text_sha256": "0000"}},
		} {
			hidden := apitest.DispatchRequest(t, rig.Handler, request.method, private.Path(request.pattern), request.body, apitest.UnlistedPerson)
			answer := apitest.DispatchRequest(t, rig.Handler, request.method, missing.Path(request.pattern), request.body, apitest.UnlistedPerson)
			if differences := apitest.AnswerDifferences(hidden, answer, as); len(differences) > 0 {
				t.Errorf("%s %s with %v, the id in %s: the private project's document %s", request.method, request.pattern, request.body, spelling.Name,
					strings.Join(differences, "; "))
			}
		}
	}
}
