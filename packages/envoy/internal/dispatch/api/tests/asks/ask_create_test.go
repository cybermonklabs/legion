//go:build testhooks

package asks_test

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
)

type createdAskV2 struct {
	createdAsk
	Question   string  `json:"question"`
	IssueKey   *string `json:"issue_key"`
	ArtifactID *string `json:"artifact_id"`
	Issue      *struct {
		Key string `json:"key"`
	} `json:"issue"`
	Under  *string `json:"under"`
	Advice *struct {
		Suggestions map[string]any `json:"suggestions"`
	} `json:"advice"`
}

func refusedWith(t *testing.T, response *httptest.ResponseRecorder, code apicode.Code, member string) {
	t.Helper()
	refused := apitest.DecodeBody[struct{ Code, Error string }](t, response)
	if response.Code != code.Status() || refused.Code != code.Name() || !strings.Contains(refused.Error, member) {
		t.Errorf("answered %d %s, want %d %s with %q in its words", response.Code, response.Body.String(), code.Status(), code.Name(), member)
	}
}

// TestCreateAskOpensAQuestionOnThePlaceThatItsBodyNames: the answer is the question as its own address reads
// it, with its place. A member that the body does not have is ignored, dry_run among them.
func TestCreateAskOpensAQuestionOnThePlaceThatItsBodyNames(t *testing.T) {
	t.Parallel()
	w := newComparisonWorld(t, modeltest.Reply{Text: settlesNone})
	document := testserver.CreateProjectDocument(t, w.handler, "DEMO", "Handbook", "# Handbook\n\nHow the tools are kept.\n").ID
	for _, test := range []struct {
		name, issue, document string
		more                  map[string]any
	}{
		{name: "an issue", issue: w.next},
		{name: "a node of an issue", issue: w.next, more: map[string]any{"under": "dispatch://" + w.next}},
		{name: "a document of a project", document: document},
		{name: "a quote of a document of a project", document: document, more: map[string]any{"anchor": map[string]any{"artifact": document, "quote": "the tools"}}},
		{name: "a body with members that it does not have", issue: w.next, more: map[string]any{"dry_run": true, "colour": "red"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			at, asked := theOneAddressFor("issues/"+test.issue), w.count("asks")
			if test.document != "" {
				at = theOneAddressFor("artifacts/" + test.document)
			}
			response := w.send(http.MethodPost, at.target, w.bodyAt(at, test.more))
			apitest.RequireTaken(t, "the create", response, http.StatusCreated)
			created := apitest.DecodeBody[createdAskV2](t, response)
			if onIssue := test.issue != ""; onIssue != (created.Issue != nil && created.Issue.Key == test.issue && *created.IssueKey == test.issue) ||
				onIssue == (created.ArtifactID != nil && *created.ArtifactID == test.document) {
				t.Errorf("the answer names the place %v, %v and %v: %s", created.Issue, created.IssueKey, created.ArtifactID, response.Body.String())
			}
			if created.Question != askedAgain || created.Advice == nil || created.Advice.Suggestions == nil {
				t.Errorf("the answer is %s, want the question, with what is related beside it", response.Body.String())
			}
			read := apitest.DecodeBody[createdAskV2](t, apitest.DispatchRequest(t, w.handler, http.MethodGet, "/api/v2/asks/"+created.ID, nil, "alice"))
			if read.ID != created.ID || read.Question != created.Question {
				t.Errorf("the question reads back as %+v, want %+v", read, created)
			}
			if now := w.count("asks"); now != asked+1 {
				t.Errorf("the create left %d new questions, want one", now-asked)
			}
		})
	}
}

// TestCreateAskRefusals sends each refused question to be opened and to be compared only: both answer the
// same refusal, and neither leaves a question or a comparison.
func TestCreateAskRefusals(t *testing.T) {
	t.Parallel()
	w := newComparisonWorld(t, modeltest.Reply{Text: settlesNone})
	closed := apitest.CreateSearchIssue(t, w.handler, "DEMO", "Closed work", "How it was closed.")
	apitest.SeedExec(t, w.database, "a closed issue", `update issues set status = 'done', closed_at = now() where key = $1`, closed)
	document := testserver.CreateProjectDocument(t, w.handler, "DEMO", "Handbook", "# Handbook\n\nHow the tools are kept, and where the tools are.\n").ID
	deleted := testserver.CreateProjectDocument(t, w.handler, "DEMO", "Old handbook", "# Old\n\nHow the tools were kept.\n").ID
	apitest.SeedExec(t, w.database, "a deleted document", `
		insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count) values ($1, now(), '{"kind":"user","id":"alice"}', 1)`, deleted)
	spec := testserver.CreateAdviceIssue(t, w.handler, "DEMO", "Has a spec", new("# Spec\n\nHow it is built.\n")).PrimaryArtifactID
	upload := func(target string) string {
		response := apitest.MultipartRequest(t, w.handler, target, map[string]string{"name": "shot.png"}, "shot.png", "image/png", []byte("png"), "alice")
		apitest.RequireTaken(t, "upload a picture", response, http.StatusCreated)
		return apitest.DecodeBody[model.Artifact](t, response).ID
	}
	picture, agents := upload("/api/v2/projects/DEMO/artifacts"), upload("/api/v2/agents/"+apitest.AgentSession+"/artifacts")
	absent, asked := "dispatch://"+w.next+"/comment/"+uuid.NewString(), w.count("asks")
	onIssue, onDocument := map[string]any{"issue": w.next}, map[string]any{"artifact": document}
	quoted := func(more map[string]any) map[string]any {
		anchor := map[string]any{"artifact": document}
		maps.Copy(anchor, more)
		return map[string]any{"anchor": anchor}
	}
	for _, c := range []struct {
		what        string
		place, more map[string]any
		code        apicode.Code
		member      string
	}{
		{"no place", nil, nil, apicode.InvalidInput, "issue"},
		{"two places", map[string]any{"issue": w.next, "artifact": document}, nil, apicode.InvalidInput, "issue"},
		{"a missing issue", map[string]any{"issue": "DEMO-999"}, nil, apicode.IssueNotFound, ""},
		{"a key that no issue can have", map[string]any{"issue": "no key"}, nil, apicode.IssueNotFound, ""},
		{"a closed issue", map[string]any{"issue": closed}, nil, apicode.IssueClosed, ""},
		{"a missing document", map[string]any{"artifact": uuid.NewString()}, nil, apicode.ArtifactNotFound, ""},
		{"an id that no document can have", map[string]any{"artifact": "no-id"}, nil, apicode.ArtifactNotFound, ""},
		{"a deleted document", map[string]any{"artifact": deleted}, nil, apicode.ArtifactDeleted, ""},
		{"an issue's document", map[string]any{"artifact": spec}, nil, apicode.InvalidInput, "body.artifact"},
		{"a picture", map[string]any{"artifact": picture}, nil, apicode.InvalidInput, "body.artifact"},
		{"a file of an agent's conversation", map[string]any{"artifact": agents}, nil, apicode.InvalidInput, "body.artifact"},
		{"a blank question", onIssue, map[string]any{"question": " "}, apicode.InvalidInput, "body.question"},
		{"no question", onIssue, map[string]any{"question": nil}, apicode.InvalidInput, "question"},
		{"a question past its length", onIssue, map[string]any{"question": strings.Repeat("a", 1001)}, apicode.CapExceeded, "question"},
		{"two options of one label", onIssue, map[string]any{"options": []map[string]string{{"label": "Yes"}, {"label": "Yes"}}}, apicode.InvalidInput, "body.options"},
		{"an option without a label", onIssue, map[string]any{"options": []map[string]string{{"label": ""}}}, apicode.InvalidInput, "options"},
		{"nine options", onIssue, map[string]any{"options": slices.Repeat([]map[string]string{{"label": "Yes"}}, 9)}, apicode.CapExceeded, "options"},
		{"an unknown urgency", onIssue, map[string]any{"urgency": "now"}, apicode.InvalidInput, "urgency"},
		{"a person who never signed in", onIssue, map[string]any{"asked_of": "nobody@example.com"}, apicode.InvalidInput, "body.asked_of"},
		{"a quote of a document that is not there", onIssue, map[string]any{"anchor": map[string]any{"artifact": uuid.NewString(), "quote": "the tools"}}, apicode.ArtifactNotFound, ""},
		{"a quote that is not there", onDocument, quoted(map[string]any{"quote": "the lantern"}), apicode.TargetNotFound, ""},
		{"a quote that is there twice", onDocument, quoted(map[string]any{"quote": "the tools"}), apicode.TargetAmbiguous, ""},
		{"a mark that is not there", onDocument, quoted(map[string]any{"mark_id": "no-mark"}), apicode.AnchorMissing, ""},
		{"a quote of a picture", map[string]any{"artifact": picture}, map[string]any{"anchor": map[string]any{"artifact": picture, "quote": "the tools"}}, apicode.InvalidInput, "body.a"},
		{"a place after a node and under none", onIssue, map[string]any{"after": "dispatch://" + w.next}, apicode.InvalidInput, "body.after"},
		{"a place under a node that is not there", onIssue, map[string]any{"under": absent}, apicode.NotFound, ""},
		{"a place after a node that is not there", onIssue, map[string]any{"under": "dispatch://" + w.next, "after": absent}, apicode.NotFound, ""},
		{"an answer to a node that is not there", onIssue, map[string]any{"responds_to": absent}, apicode.NotFound, ""},
		{"a place under a node on a document", onDocument, map[string]any{"under": "dispatch://" + w.next}, apicode.InvalidInput, "body.under"},
	} {
		t.Run(c.what, func(t *testing.T) {
			at := askAddress{target: theOneAddress, place: c.place}
			created, tried := w.send(http.MethodPost, at.target, w.bodyAt(at, c.more)), w.tryAt(at, uuid.NewString(), c.more)
			refusedWith(t, created, c.code, c.member)
			wantSameRefusal(t, created, tried)
		})
	}
	at := theOneAddressFor("issues/" + w.next)
	t.Run("a bearer that names no session", func(t *testing.T) {
		nested := w.send(http.MethodPost, "/api/v2/issues/"+w.next+"/asks", w.body(map[string]any{"actor": nil}))
		created, tried := w.send(http.MethodPost, at.target, w.bodyAt(at, map[string]any{"actor": nil})), w.tryAt(at, uuid.NewString(), map[string]any{"actor": nil})
		wantSameRefusal(t, nested, created)
		wantSameRefusal(t, created, tried)
	})
	t.Run("an unknown query key", func(t *testing.T) {
		refusedWith(t, w.send(http.MethodPost, at.target+"?dryrun=true", w.bodyAt(at, nil)), apicode.QueryKeyUnknown, "dryrun")
	})
	if now, rows := w.count("asks"), w.count("near_copy_checks where kind = 'ask'"); now != asked || rows != 0 {
		t.Errorf("there are %d new questions and %d comparisons, want none", now-asked, rows)
	}
}

// TestCreateAskSaysNoMoreOfAHiddenPlaceThanOfAMissingOne: a person gets the words for a place that is not
// there, and a token that is tied to another project gets one refusal for both.
func TestCreateAskSaysNoMoreOfAHiddenPlaceThanOfAMissingOne(t *testing.T) {
	t.Parallel()
	w := newComparisonWorld(t, modeltest.Reply{Text: settlesNone})
	apitest.CreateSuggestionProject(t, w.handler, "ELDER")
	hidden := apitest.CreateSearchIssue(t, w.handler, "ELDER", "Release the tool", "How the tool is released.")
	document := testserver.CreateProjectDocument(t, w.handler, "ELDER", "Handbook", "# Handbook\n\nHow the tools are kept.\n").ID
	missing := uuid.NewString()
	const member = "robin@example.com"
	testserver.SeedMember(t, w.database, w.deps, member, "restricted", "DEMO")
	token := w.tokenInDemo(member)
	for _, pair := range []struct {
		name            string
		hidden, missing askAddress
		names           []string
		code            apicode.Code
	}{
		{"an issue", theOneAddressFor("issues/" + hidden), theOneAddressFor("issues/ELDER-999"), []string{hidden, "ELDER-999"}, apicode.IssueNotFound},
		{"a document", theOneAddressFor("artifacts/" + document), theOneAddressFor("artifacts/" + missing), []string{document, missing}, apicode.ArtifactNotFound},
	} {
		for _, query := range []string{"", "?dry_run=true"} {
			for by, send := range map[string]struct {
				code apicode.Code
				send func(at askAddress) *httptest.ResponseRecorder
			}{
				"a person": {pair.code, func(at askAddress) *httptest.ResponseRecorder {
					body := w.bodyAt(at, nil)
					delete(body, "actor")
					return apitest.DispatchRequest(t, w.handler, http.MethodPost, at.target+query, body, member)
				}},
				"a token of another project": {apicode.ProjectScope, func(at askAddress) *httptest.ResponseRecorder {
					return apitest.AgentRequest(t, w.handler, http.MethodPost, at.target+query, w.bodyAt(at, nil), token)
				}},
			} {
				t.Run(pair.name+" to "+by+query, func(t *testing.T) {
					seen, absent := send.send(pair.hidden), send.send(pair.missing)
					refusedWith(t, seen, send.code, "")
					if a, b := strings.ReplaceAll(seen.Body.String(), pair.names[0], "it"), strings.ReplaceAll(absent.Body.String(), pair.names[1], "it"); a != b || seen.Code != absent.Code {
						t.Errorf("the hidden place is refused with %d %s and the missing one with %d %s, want the same words", seen.Code, a, absent.Code, b)
					}
				})
			}
		}
	}
	if asked := w.count("asks"); asked != 0 {
		t.Errorf("there are %d questions, want none", asked)
	}
}

// TestCreateAskUnderAKey: a repeat gets the first answer, another body under the key is refused, and a dry run
// leaves its key free for the create.
func TestCreateAskUnderAKey(t *testing.T) {
	t.Parallel()
	w := newComparisonWorld(t, modeltest.Reply{Text: settlesNone})
	document := testserver.CreateProjectDocument(t, w.handler, "DEMO", "Handbook", "# Handbook\n\nHow the tools are kept.\n").ID
	for _, owner := range []string{"issues/" + w.next, "artifacts/" + document} {
		at, key, asked := theOneAddressFor(owner), uuid.NewString(), w.count("asks")
		tried := w.keyed("agent-token", at.target+"?dry_run=true", key, w.bodyAt(at, nil))
		apitest.RequireTaken(t, "the dry run", tried, http.StatusOK)
		if kept := w.count("request_keys where idempotency_key = $1", key); kept != 0 {
			t.Errorf("%s: the dry run holds %d keys, want none", owner, kept)
		}
		first := w.keyed("agent-token", at.target, key, w.bodyAt(at, nil))
		apitest.RequireTaken(t, "the create", first, http.StatusCreated)
		again := w.keyed("agent-token", at.target, key, w.bodyAt(at, nil))
		if apitest.Replayed(first) || !apitest.Replayed(again) || again.Code != first.Code || again.Body.String() != first.Body.String() {
			t.Errorf("%s: the repeat answers %d, replayed %t, %s, want the first answer %s", owner, again.Code, apitest.Replayed(again), again.Body.String(), first.Body.String())
		}
		refusedWith(t, w.keyed("agent-token", at.target, key, w.bodyAt(at, map[string]any{"question": "Another question?"})), apicode.KeyReused, "")
		if now := w.count("asks"); now != asked+1 {
			t.Errorf("%s: %d new questions, want one", owner, now-asked)
		}
	}
}

// TestCreateAskRepeatedByOneWhoLostItsPlace: who no longer reads the place gets the refusal of a place that is
// not there, from a kept answer and from a lost one.
func TestCreateAskRepeatedByOneWhoLostItsPlace(t *testing.T) {
	t.Parallel()
	const member = "robin@example.com"
	for _, test := range []struct {
		name       string
		onDocument bool
		lost       bool
		code       apicode.Code
	}{
		{"an issue, the answer kept", false, false, apicode.IssueNotFound},
		{"an issue, the answer lost", false, true, apicode.IssueNotFound},
		{"a document, the answer kept", true, false, apicode.ArtifactNotFound},
		{"a document, the answer lost", true, true, apicode.ArtifactNotFound},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			w := newComparisonWorld(t, modeltest.Reply{Text: settlesNone})
			testserver.SeedMember(t, w.database, w.deps, member, "restricted", "DEMO")
			at := theOneAddressFor("issues/" + w.next)
			if test.onDocument {
				at = theOneAddressFor("artifacts/" + testserver.CreateProjectDocument(t, w.handler, "DEMO", "Handbook", "# Handbook\n\nHow the tools are kept.\n").ID)
			}
			key, body := uuid.NewString(), w.bodyAt(at, nil)
			delete(body, "actor")
			send := func() *httptest.ResponseRecorder {
				return apitest.KeyedRequest(t, w.handler, http.MethodPost, at.target, body, member, key)
			}
			apitest.RequireTaken(t, "the create", send(), http.StatusCreated)
			if test.lost {
				apitest.LoseAnswer(t, w.database, key)
			}
			apitest.AccessWrite(t, w.database, "take "+member+" off DEMO", func(tx pgx.Tx) error {
				_, _, err := access.RemovePrincipal(t.Context(), tx, w.deps.Events, "DEMO", access.PrincipalPerson, member, model.Actor{Kind: "user", ID: "alice"})
				return err
			})
			again := send()
			refusedWith(t, again, test.code, "")
			if strings.Contains(again.Body.String(), askedAgain) {
				t.Errorf("the repeat still tells the question: %s", again.Body.String())
			}
			if asked := w.count("asks"); asked != 1 {
				t.Errorf("there are %d questions, want the one of the create", asked)
			}
		})
	}
}
