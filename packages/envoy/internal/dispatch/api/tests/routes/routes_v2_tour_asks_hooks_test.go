//go:build testhooks

package routes_test

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

// If this test fails because it is brittle, delete it.
func TestTheAskListOfASourceAnswersItsQuestionMap(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	alice := testserver.TourPerson("alice")
	issue := tour.Issue(t)
	testserver.AwaitSettled(t, tour.Database, issue.Document)
	blockAsk := apitest.ChosenID("ca000001", 1)
	apitest.SeedExec(t, tour.Database, "a version declaring a question block and a copy of it", `
		insert into artifact_versions (artifact_id, number, markdown)
		values ($1::uuid, (select coalesce(max(number), 0) + 1 from artifact_versions where artifact_id = $1::uuid), $2)
	`, issue.Document, "# Spec\n\n:::ask{#q1}\nWhich way?\n:::\n\n:::ask{#q2 copied_from=\""+blockAsk+"\"}\nWhich way?\n:::\n")
	apitest.SeedExec(t, tour.Database, "the ask settled for the question block", `
		insert into asks (id, issue_key, author, question, block_artifact_id, block_id)
		values ($1::uuid, $2, $3::jsonb, 'Which way?', $4::uuid, 'q1')
	`, blockAsk, issue.Key, apitest.IdPrefixAuthor, issue.Document)
	apitest.SeedAskOpenedEvent(t, tour.Database, issue.Key, blockAsk)
	answered := tour.Ask(t, issue)
	facts.ExecItems(t, tour.Database.Pool, `update asks set block_artifact_id = $2::uuid, block_id = 'q3' where id = $1::uuid`, answered, issue.Document)
	facts.Settle(t, tour.Database.Pool, answered, "answered", `{"user":"alice","selected":[],"text":"Left.","at":"2026-11-17T09:00:00Z"}`, nil)
	apitest.SeedExec(t, tour.Database, "the third block", `
		update artifact_versions set markdown = markdown || $2
		where artifact_id = $1::uuid and number = (select max(number) from artifact_versions where artifact_id = $1::uuid)
	`, issue.Document, "\n:::ask{#q3}\nLeft or right?\n:::\n")

	v1 := apitest.DispatchRequest(t, tour.Handler, http.MethodGet, "/api/v1/references/questions?kind=artifact&id="+issue.Document, nil, "alice")
	if v1.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/references/questions: %d %s", v1.Code, v1.Body.String())
	}
	map1 := apitest.DecodeBody[displaymodel.ReferenceQuestions](t, v1)
	var want []questionRow
	for _, question := range map1.Questions {
		want = append(want, questionRow{question.BlockID, question.Ask, question.Reference})
	}
	if len(want) != 3 {
		t.Fatalf("the v1 question map holds %+v, want the block, its copy and the answered ask's block", want)
	}

	route := tour.RequireMounted(t, http.MethodGet, "/asks")
	for _, source := range []string{"artifact:" + issue.Document, "ask:" + blockAsk[:8]} {
		response := tour.Send(t, route, testserver.TourRequest{Query: url.Values{"source": {source}}, As: alice}, "")
		if response.Code != http.StatusOK {
			t.Fatalf("GET /api/v2/asks?source=%s: %d %s", source, response.Code, response.Body.String())
		}
		list := apitest.DecodeBody[askroutes.AskListV2](t, response)
		var got []questionRow
		for _, row := range list.Items {
			got = append(got, questionRow{row.QuestionBlockID, row.ID, row.Ref})
		}
		slices.SortFunc(got, func(left, right questionRow) int {
			return strings.Compare(left.block, right.block)
		})
		if !slices.Equal(got, want) || list.Total != len(want) || list.Document == nil || *list.Document != map1.Document {
			t.Fatalf("source=%s: rows %+v (total %d, document %v), want the v1 map %+v of document %s",
				source, got, list.Total, list.Document, want, map1.Document)
		}
	}

	message := uuid.NewString()
	if v1Nowhere := apitest.DispatchRequest(t, tour.Handler, http.MethodGet, "/api/v1/references/questions?kind=message&id="+message, nil, "alice"); v1Nowhere.Code != http.StatusNotFound {
		t.Fatalf("GET /api/v1/references/questions of a source on no document: %d %s, want 404 NOT_FOUND", v1Nowhere.Code, v1Nowhere.Body.String())
	} else if code, _ := testserver.RefusalOf(t, v1Nowhere); code != "NOT_FOUND" {
		t.Fatalf("GET /api/v1/references/questions of a source on no document: refused %s, want NOT_FOUND", code)
	}
	nowhere := tour.Send(t, route, testserver.TourRequest{Query: url.Values{"source": {"message:" + message}}, As: alice}, "")
	if code, _ := testserver.RefusalOf(t, nowhere); nowhere.Code != http.StatusNotFound || code != "NOT_FOUND" {
		t.Fatalf("a source on no document: %d %s, want 404 NOT_FOUND", nowhere.Code, nowhere.Body.String())
	}
	malformed := tour.Send(t, route, testserver.TourRequest{Query: url.Values{"source": {"issue:" + issue.Key}}, As: alice}, "")
	if code, _ := testserver.RefusalOf(t, malformed); malformed.Code != http.StatusBadRequest || code != "INVALID_QUERY" {
		t.Fatalf("a source of no source kind: %d %s, want 400 INVALID_QUERY", malformed.Code, malformed.Body.String())
	}
}

type questionRow struct{ block, ask, ref string }

// dryRunQuery is the query of a dry run of an ask write.
var dryRunQuery = url.Values{"dry_run": {"true"}}

// planned is one image upload that a dry run plans, as the upload of the test image would send it.
func planned() []map[string]any {
	content := apitest.PngBytes("plan.png")
	return []map[string]any{{"name": "plan.png", "size": len(content), "mime": "image/png", "header": base64.StdEncoding.EncodeToString(content)}}
}

// dryRunHeaders are the headers that could turn a dry run into a keyed or negotiated write: those
// of a step of an invocation, which turn an unkeyed mode back into a keyed one, and a Prefer for
// recipients, which turns a bodiless answer into a value.
func dryRunHeaders(invocation string) map[string]http.Header {
	return map[string]http.Header{
		"invocation headers": {
			contracts.DispatchInvocationIDHeader:     {invocation},
			contracts.DispatchInvocationDigestHeader: {strings.Repeat("b", 64)},
		},
		"a Prefer for recipients": {"Prefer": {core.RecipientPreference}},
	}
}

// dryRunAnswer is the answer of a dry run that passed its checks, with what it is.
type dryRunAnswer struct {
	what string
	is   func(*httptest.ResponseRecorder) bool
}

// compared is the answer of a create's dry run: 200 with the verdict of the comparison.
var compared = dryRunAnswer{"200 with the comparison's verdict", func(response *httptest.ResponseRecorder) bool {
	var verdict struct{ ID, Outcome string }
	return response.Code == http.StatusOK && json.Unmarshal(response.Body.Bytes(), &verdict) == nil && verdict.ID != "" && verdict.Outcome != ""
}}

// bodiless is the answer of an edit's dry run: 204 with no body.
var bodiless = dryRunAnswer{"204 without a body", func(response *httptest.ResponseRecorder) bool {
	return response.Code == http.StatusNoContent && response.Body.Len() == 0
}}

// requireUnkeyedDryRuns sends each request as a dry run with each of dryRunHeaders under key, and
// requires the answer of a dry run with no request-key or preference header, and no invocation or
// invocation step stored.
func requireUnkeyedDryRuns(t *testing.T, tour *testserver.RouteTour, route core.ApiRouteForTest, sent []testserver.TourRequest, answer dryRunAnswer, invocation, key string) {
	t.Helper()
	for what, header := range dryRunHeaders(invocation) {
		for _, request := range sent {
			request.Query, request.Header = dryRunQuery, header
			response := tour.Send(t, route, request, key)
			if !answer.is(response) ||
				len(response.Header().Values(contracts.IdempotencyKeyHeader)) != 0 ||
				len(response.Header().Values(contracts.IdempotencyReplayedHeader)) != 0 ||
				len(response.Header().Values("Preference-Applied")) != 0 {
				t.Errorf("dry run %v with %s under key %q: status=%d headers=%v body=%s, want %s, with no request-key or preference headers",
					request.Body, what, key, response.Code, response.Header(), response.Body.String(), answer.what)
			}
		}
	}
	if count := apitest.CountRows(t, tour.Database, `select count(*) from request_invocations where invocation_id = $1`, invocation); count != 0 {
		t.Errorf("the dry runs under invocation %s stored %d invocations, want none", invocation, count)
	}
	if count := apitest.CountRows(t, tour.Database, `select count(*) from request_invocation_steps where step_key = $1`, key); count != 0 {
		t.Errorf("the dry runs under key %s stored %d invocation steps, want none", key, count)
	}
}

func TestAnAskDryRunDoesNotClaimOrReplayARequestKey(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	for _, owner := range []struct {
		name, path string
		values     map[string]string
	}{
		{"issue", "/issues/{key}/asks", map[string]string{"key": tour.Issue(t).Key}},
		{"document", "/artifacts/{id}/asks", map[string]string{"id": tour.Document(t)}},
	} {
		t.Run(owner.name, func(t *testing.T) {
			create := tour.RequireMounted(t, http.MethodPost, owner.path)
			request := testserver.TourRequest{Path: owner.values, As: testserver.TourPerson("alice"),
				Body: map[string]string{"question": "Which route keeps a request key?"}}
			used := uuid.NewString()
			recorded := tour.Send(t, create, request, used)
			apitest.RequireTaken(t, "create the ask under a request key", recorded, http.StatusCreated)
			kept := apitest.RequestKeysNaming(t, tour.Database, used)[used]
			if kept == "" || recorded.Header().Get(contracts.IdempotencyKeyHeader) != used {
				t.Fatalf("the keyed create did not echo and store %q: headers=%v row=%s", used, recorded.Header(), kept)
			}
			countAsks := func() int64 {
				return apitest.CountRows(t, tour.Database, `select count(*) from asks where issue_key = $1 or artifact_id::text = $2`,
					owner.values["key"], owner.values["id"])
			}
			if count := countAsks(); count != 1 {
				t.Fatalf("the keyed create left %d asks on the %s, want one", count, owner.name)
			}

			dryRun := request
			dryRun.Query = dryRunQuery
			dryRun.Body = map[string]any{"question": "Which way should the next ask go?"}
			planning := dryRun
			planning.Body = map[string]any{"question": "Which way should the next ask go?", "uploads": planned()}
			fresh := uuid.NewString()
			for _, sent := range []testserver.TourRequest{dryRun, planning} {
				for _, key := range []string{"", used, fresh} {
					response := tour.Send(t, create, sent, key)
					if !compared.is(response) ||
						len(response.Header().Values(contracts.IdempotencyKeyHeader)) != 0 ||
						len(response.Header().Values(contracts.IdempotencyReplayedHeader)) != 0 {
						t.Errorf("dry run %v with key %q: status=%d headers=%v body=%s, want %s without request-key headers",
							sent.Body, key, response.Code, response.Header(), response.Body.String(), compared.what)
					}
				}
			}
			planning.Query = nil
			written := tour.Send(t, create, planning, uuid.NewString())
			if code, _ := testserver.RefusalOf(t, written); written.Code != http.StatusBadRequest || code != "INVALID_ASK" {
				t.Errorf("a create with uploads and no dry run: %d %s, want 400 INVALID_ASK", written.Code, written.Body.String())
			}
			if keys := apitest.RequestKeysNaming(t, tour.Database, used, fresh); len(keys) != 1 || keys[used] != kept {
				t.Errorf("the dry runs changed the request key store: rows=%v, want only the create's existing row", keys)
			}
			if count := countAsks(); count != 1 {
				t.Errorf("the dry runs and the refused create left %d asks on the %s, want only the existing ask", count, owner.name)
			}

			// Under invocation headers or a Prefer for recipients the dry runs stay unkeyed and
			// answer only the verdict, so the write that follows them under the same invocation and
			// key is its step's first claim.
			invoked, invocation := uuid.NewString(), "dry-run-"+owner.name
			requireUnkeyedDryRuns(t, tour, create, []testserver.TourRequest{dryRun, planning}, compared, invocation, invoked)
			write := request
			write.Header = dryRunHeaders(invocation)["invocation headers"]
			apitest.RequireTaken(t, "create the ask as the invocation's step under the dry runs' key", tour.Send(t, create, write, invoked), http.StatusCreated)
		})
	}
}

func TestAnAskEditDryRunDoesNotClaimOrReplayARequestKey(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	askID := tour.Ask(t, tour.Issue(t))
	request := testserver.TourRequest{Path: map[string]string{"id": askID}, As: testserver.TourPerson("alice"),
		Body: map[string]string{"question": "Which way does the keyed tour go?"}}
	edit := tour.RequireMounted(t, http.MethodPatch, "/asks/{id}")
	used := uuid.NewString()
	recorded := tour.Send(t, edit, request, used)
	apitest.RequireTaken(t, "reword the ask under a request key", recorded, http.StatusOK)
	kept := apitest.RequestKeysNaming(t, tour.Database, used)[used]
	if kept == "" || recorded.Header().Get(contracts.IdempotencyKeyHeader) != used {
		t.Fatalf("the keyed reword did not echo and store %q: headers=%v row=%s", used, recorded.Header(), kept)
	}
	keptQuestion := func() int64 {
		return apitest.CountRows(t, tour.Database, `select count(*) from asks where id = $1 and question = $2`,
			askID, "Which way does the keyed tour go?")
	}
	if count := keptQuestion(); count != 1 {
		t.Fatalf("the keyed reword left %d asks with its question, want one", count)
	}

	dryRun := request
	dryRun.Query = dryRunQuery
	dryRun.Body = map[string]any{"question": "Which way should the tour go next?"}
	planning := dryRun
	planning.Body = map[string]any{"question": "Which way should the tour go next?", "uploads": planned()}
	fresh := uuid.NewString()
	for _, sent := range []testserver.TourRequest{dryRun, planning} {
		for _, key := range []string{"", used, fresh} {
			response := tour.Send(t, edit, sent, key)
			if !bodiless.is(response) ||
				len(response.Header().Values(contracts.IdempotencyKeyHeader)) != 0 ||
				len(response.Header().Values(contracts.IdempotencyReplayedHeader)) != 0 {
				t.Errorf("edit dry run %v with key %q: status=%d headers=%v body=%s, want %s without request-key headers",
					sent.Body, key, response.Code, response.Header(), response.Body.String(), bodiless.what)
			}
		}
	}
	planning.Query = nil
	written := tour.Send(t, edit, planning, uuid.NewString())
	if code, _ := testserver.RefusalOf(t, written); written.Code != http.StatusBadRequest || code != "INVALID_ASK" {
		t.Errorf("an edit with uploads and no dry run: %d %s, want 400 INVALID_ASK", written.Code, written.Body.String())
	}
	if keys := apitest.RequestKeysNaming(t, tour.Database, used, fresh); len(keys) != 1 || keys[used] != kept {
		t.Errorf("the edit dry runs changed the request key store: rows=%v, want only the reword's existing row", keys)
	}
	if count := keptQuestion(); count != 1 {
		t.Errorf("the edit dry runs and the refused edit changed the ask: %d asks keep the reword's question, want one", count)
	}

	// Under invocation headers or a Prefer for recipients the edit dry runs stay unkeyed and
	// bodiless, so the reword that follows them under the same invocation and key is its step's
	// first claim.
	invoked := uuid.NewString()
	requireUnkeyedDryRuns(t, tour, edit, []testserver.TourRequest{dryRun, planning}, bodiless, "dry-run-edit", invoked)
	write := request
	write.Body = map[string]string{"question": "Which way does the invoked tour go?"}
	write.Header = dryRunHeaders("dry-run-edit")["invocation headers"]
	apitest.RequireTaken(t, "reword the ask as the invocation's step under the dry runs' key", tour.Send(t, edit, write, invoked), http.StatusOK)
}
