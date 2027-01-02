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

	"github.com/sjawhar/envoy/cipheroauth"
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

func wantSameAsk(t *testing.T, what string, first, repeat *httptest.ResponseRecorder) {
	t.Helper()
	readAnew := []string{"advice.suggestions", "write_recipients"}
	same := apitest.JsonEqual(t, apitest.WithoutMembers(t, repeat.Body.Bytes(), readAnew), string(apitest.WithoutMembers(t, first.Body.Bytes(), readAnew)))
	if !same || repeat.Code != first.Code || !apitest.Replayed(repeat) {
		t.Errorf("%s answers %d, replayed %t, %s, want the question of the first answer %s", what, repeat.Code, apitest.Replayed(repeat), repeat.Body.String(), first.Body.String())
	}
}

func uploadedPicture(t *testing.T, handler http.Handler, target string) string {
	t.Helper()
	response := apitest.MultipartRequest(t, handler, target, map[string]string{"name": "shot.png"}, "shot.png", "image/png", []byte("png"), "alice")
	apitest.RequireTaken(t, "upload a picture", response, http.StatusCreated)
	return apitest.DecodeBody[apitest.Uploaded](t, response).Artifact.ID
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
		{name: "a picture of a project", document: uploadedPicture(t, w.handler, "/api/v2/projects/DEMO/artifacts")},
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
// same refusal, and neither leaves a question or a comparison. The create alone looks for a quote or a mark in
// the document, so a dry run compares the question without it.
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
	picture := uploadedPicture(t, w.handler, "/api/v2/projects/DEMO/artifacts")
	agents := uploadedPicture(t, w.handler, "/api/v2/agents/"+apitest.AgentSession+"/artifacts")
	absent, asked := "dispatch://"+w.next+"/comment/"+uuid.NewString(), w.count("asks")
	onIssue, onDocument := map[string]any{"issue": w.next}, map[string]any{"artifact": document}
	quoted := func(more map[string]any) map[string]any {
		anchor := map[string]any{"artifact": document}
		maps.Copy(anchor, more)
		return map[string]any{"anchor": anchor}
	}
	unread := []apicode.Code{apicode.TargetNotFound, apicode.TargetAmbiguous, apicode.AnchorMissing}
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
		{"a quote of a picture", map[string]any{"artifact": picture}, map[string]any{"anchor": map[string]any{"artifact": picture, "quote": "the tools"}}, apicode.InvalidInput, "body.anchor"},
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
			if slices.Contains(unread, c.code) {
				apitest.RequireTaken(t, "the dry run", tried, http.StatusOK)
				return
			}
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
	if now, rows := w.count("asks"), w.count("near_copy_checks where kind = 'ask'"); now != asked || rows != len(unread) {
		t.Errorf("there are %d new questions and %d comparisons, want none and %d", now-asked, rows, len(unread))
	}
}

// TestCreateAskSaysNoMoreOfAHiddenPlaceThanOfAMissingOne: a person, and a token that lists its projects, get the
// words for a place that is not there.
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
				"a token that lists another project": {pair.code, func(at askAddress) *httptest.ResponseRecorder {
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

// TestCreateAskUnderAKey: a repeat answers the question of the first request as it reads now, also where the first answer
// was lost, and it opens, tells and sends nothing more. Another body under the key is refused. A dry run compares again
// each time and leaves its key free for the create, and a member dry_run asks for no dry run.
func TestCreateAskUnderAKey(t *testing.T) {
	t.Parallel()
	w := newComparisonWorld(t, modeltest.Reply{Text: settlesNone})
	document := testserver.CreateProjectDocument(t, w.handler, "DEMO", "Handbook", "# Handbook\n\nHow the tools are kept.\n").ID
	stored := func() [3]int { return [3]int{w.count("asks"), w.count("events"), w.count("event_delivery_state")} }
	const reworded = "Which branch may I push?"
	for _, owner := range []string{"issues/" + w.next, "artifacts/" + document} {
		at, key, asked := theOneAddressFor(owner), uuid.NewString(), w.count("asks")
		compared := map[string]bool{}
		for range 2 {
			tried := w.keyed("agent-token", at.target+"?dry_run=true", key, w.bodyAt(at, nil))
			apitest.RequireTaken(t, "the dry run", tried, http.StatusOK)
			if apitest.Replayed(tried) {
				t.Errorf("%s: the dry run answers a kept verdict: %s", owner, tried.Body.String())
			}
			compared[apitest.DecodeBody[comparisonVerdict](t, tried).ID] = true
		}
		if len(compared) != 2 {
			t.Errorf("%s: two dry runs made the comparisons %v, want one each", owner, compared)
		}
		if kept := w.count("request_keys where idempotency_key = $1", key); kept != 0 {
			t.Errorf("%s: the dry run holds %d keys, want none", owner, kept)
		}
		repeat := func(what, key string, more map[string]any) *httptest.ResponseRecorder {
			t.Helper()
			before := stored()
			again := w.keyed("agent-token", at.target, key, w.bodyAt(at, more))
			if now := stored(); now != before {
				t.Errorf("%s: %s left %v questions, events and deliveries, want the %v before it", owner, what, now, before)
			}
			return again
		}
		first := w.keyed("agent-token", at.target, key, w.bodyAt(at, nil))
		apitest.RequireTaken(t, "the create", first, http.StatusCreated)
		if apitest.Replayed(first) {
			t.Errorf("%s: the create after the dry runs is answered as a repeat: %s", owner, first.Body.String())
		}
		wantSameAsk(t, owner+": the repeat", first, repeat("the repeat", key, nil))
		refusedWith(t, repeat("another body", key, map[string]any{"question": "Another question?"}), apicode.KeyReused, "")
		opened := apitest.DecodeBody[createdAskV2](t, first).ID
		apitest.RequireTaken(t, "the edit of the question", w.send(http.MethodPatch, "/api/v2/asks/"+opened,
			map[string]any{"question": reworded, "actor": w.body(nil)["actor"]}), http.StatusOK)
		for _, state := range []string{"kept", "lost"} {
			if state == "lost" {
				apitest.LoseAnswer(t, w.database, key)
			}
			again := repeat("the repeat after the edit, the answer "+state, key, nil)
			if now := apitest.DecodeBody[createdAskV2](t, again); again.Code != http.StatusCreated || !apitest.Replayed(again) || now.ID != opened || now.Question != reworded {
				t.Errorf("%s: after the edit, its answer %s, the repeat is %d, replayed %t, %s, want 201 replayed with ask %s in its new words",
					owner, state, again.Code, apitest.Replayed(again), again.Body.String(), opened)
			}
		}
		key = uuid.NewString()
		member := map[string]any{"dry_run": true}
		first = w.keyed("agent-token", at.target, key, w.bodyAt(at, member))
		apitest.RequireTaken(t, "the create with a member dry_run", first, http.StatusCreated)
		wantSameAsk(t, owner+": the repeat with a member dry_run", first, repeat("the repeat with a member dry_run", key, member))
		apitest.LoseAnswer(t, w.database, key)
		wantSameAsk(t, owner+": the repeat of a lost answer", first, repeat("the repeat of a lost answer", key, member))
		if now := w.count("asks"); now != asked+2 {
			t.Errorf("%s: %d new questions, want one of each create", owner, now-asked)
		}
	}
}

// TestCreateAskRepeatedByOneWhoLostItsPlace: who no longer reads the place gets, word for word, what a new request of
// theirs gets, whether the first answer is kept or was lost.
func TestCreateAskRepeatedByOneWhoLostItsPlace(t *testing.T) {
	t.Parallel()
	w := newComparisonWorld(t, modeltest.Reply{Text: settlesNone})
	const member = "robin@example.com"
	testserver.SeedMember(t, w.database, w.deps, member, "restricted", "DEMO")
	document := testserver.CreateProjectDocument(t, w.handler, "DEMO", "Handbook", "# Handbook\n\nHow the tools are kept.\n").ID
	type repeated struct {
		what, key string
		code      apicode.Code
		send      func(key string) *httptest.ResponseRecorder
	}
	var repeats []repeated
	for code, owner := range map[apicode.Code]string{apicode.IssueNotFound: "issues/" + w.next, apicode.ArtifactNotFound: "artifacts/" + document} {
		at := theOneAddressFor(owner)
		body := w.bodyAt(at, nil)
		delete(body, "actor")
		send := func(key string) *httptest.ResponseRecorder {
			return apitest.KeyedRequest(t, w.handler, http.MethodPost, at.target, body, member, key)
		}
		for _, state := range []string{"kept", "lost", "kept without its point"} {
			ask := repeated{"the repeat on " + owner + ", its answer " + state, uuid.NewString(), code, send}
			first := send(ask.key)
			apitest.RequireTaken(t, "the create on "+owner, first, http.StatusCreated)
			switch state {
			case "lost":
				apitest.LoseAnswer(t, w.database, ask.key)
			case "kept without its point":
				apitest.SeedExec(t, w.database, "a key without its point", `update request_keys set recovery = null where idempotency_key = $1`, ask.key)
			}
			wantSameAsk(t, ask.what, first, send(ask.key))
			repeats = append(repeats, ask)
		}
	}
	apitest.AccessWrite(t, w.database, "take "+member+" off DEMO", func(tx pgx.Tx) error {
		_, _, err := access.RemovePrincipal(t.Context(), tx, w.deps.Events, "DEMO", access.PrincipalPerson, member, model.Actor{Kind: "user", ID: "alice"})
		return err
	})
	for _, ask := range repeats {
		again, fresh := ask.send(ask.key), ask.send(uuid.NewString())
		refusedWith(t, again, ask.code, "")
		if again.Code != fresh.Code || again.Body.String() != fresh.Body.String() || apitest.Replayed(again) {
			t.Errorf("%s is %d, replayed %t, %s, want what a new request gets: %d %s", ask.what, again.Code, apitest.Replayed(again), again.Body.String(), fresh.Code, fresh.Body.String())
		}
	}
	if asked := w.count("asks"); asked != len(repeats) {
		t.Errorf("there are %d questions, want the %d of the creates", asked, len(repeats))
	}
}

func newComputeOnlyRig(t *testing.T) (rig *testserver.ApproveOnlyRig, token string) {
	t.Helper()
	rig = &testserver.ApproveOnlyRig{
		BrokerTokenRig: testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{}, apitest.ServeDelegationForTest),
		Caller:         testserver.NewBrokerCaller(t),
	}
	token = "a token tied to one project"
	tied := apitest.PersonScopedTokenAnswer(rig.Caller.Jkt)
	tied.Subject, tied.Scope = apitest.BrokerTestSession, ""
	tied.ProjectScope, tied.Projects = cipheroauth.ProjectScopeDelegated, []string{"APT"}
	tied.Act = &cipheroauth.Actor{Subject: cipheroauth.LegionDaemonSessionPrefix + "APT"}
	rig.Broker.Says(token, tied)
	return rig, token
}

// TestCreateAskOnlyComparesForATokenThatMayOnlyCompute: the token gets the comparison for a place that its person reads,
// one refusal for a place that its person does not read and for one that is not there, and opens nothing.
func TestCreateAskOnlyComparesForATokenThatMayOnlyCompute(t *testing.T) {
	t.Parallel()
	rig, token := newComputeOnlyRig(t)
	own := apitest.CreateInteractionIssue(t, rig.Handler, "APT", "Work of the token's project", "How it is done.\n")
	other := apitest.CreateInteractionIssue(t, rig.Handler, "APO", "Work of another project", "How it is done.\n")
	document := testserver.CreateProjectDocument(t, rig.Handler, "APO", "Handbook", "# Handbook\n").ID
	public := apitest.CreateInteractionIssue(t, rig.Handler, "APP", "Work of a public project", "How it is done.\n")
	const owner = "robin@example.com"
	testserver.SeedMember(t, rig.Database, rig.Deps, owner, "full", "")
	testserver.MakeProjectPrivateFor(t, rig.Database, rig.Deps, "APO", owner)
	send := func(query string, body map[string]any) *httptest.ResponseRecorder {
		body["question"] = askedAgain
		return rig.Serve(rig.Caller.Presenting(t, http.MethodPost, theOneAddress+query, token, body))
	}
	apitest.RequireTaken(t, "the comparison in its own project", send("?dry_run=true", map[string]any{"issue": own.Key}), http.StatusOK)
	apitest.RequireTaken(t, "the comparison in a public project", send("?dry_run=true", map[string]any{"issue": public.Key}), http.StatusOK)
	refusedWith(t, send("", map[string]any{"issue": own.Key}), apicode.DelegationOnlyToken, "")
	for _, pair := range [][2]map[string]any{
		{{"issue": other.Key}, {"issue": "APO-999"}},
		{{"artifact": document}, {"artifact": uuid.NewString()}},
	} {
		var words []string
		for _, body := range pair {
			response := send("?dry_run=true", body)
			refusedWith(t, response, apicode.ProjectScope, "")
			words = append(words, response.Body.String())
		}
		if words[0] != words[1] {
			t.Errorf("the place of another project is refused with %s and the missing one with %s, want the same words", words[0], words[1])
		}
	}
	var asked int
	if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*) from asks`).Scan(&asked); err != nil || asked != 0 {
		t.Errorf("there are %d questions (%v), want none", asked, err)
	}
}

// TestCreateAskDryRunStoresNothing: a dry run under a key, by a person or by a token that may only compute, leaves no
// ask, no event, no delivery and no kept answer. The person's same request without dry_run leaves each of them.
func TestCreateAskDryRunStoresNothing(t *testing.T) {
	t.Parallel()
	rig, token := newComputeOnlyRig(t)
	issue := apitest.CreateInteractionIssue(t, rig.Handler, "APT", "Work of the token's project", "How it is done.\n")
	body := map[string]any{"issue": issue.Key, "question": askedAgain}
	kinds := []string{"asks", "events", "event_delivery_state", "request_keys"}
	stored := func() (rows [4]int) {
		t.Helper()
		if err := rig.Database.Pool.QueryRow(t.Context(), `
			select (select count(*) from asks), (select count(*) from events), (select count(*) from event_delivery_state), (select count(*) from request_keys)`,
		).Scan(&rows[0], &rows[1], &rows[2], &rows[3]); err != nil {
			t.Fatal(err)
		}
		return rows
	}
	byPerson := func(query string) *httptest.ResponseRecorder {
		return apitest.KeyedRequest(t, rig.Handler, http.MethodPost, theOneAddress+query, body, "alice", uuid.NewString())
	}
	byToken := func(query string) *httptest.ResponseRecorder {
		request := rig.Caller.Presenting(t, http.MethodPost, theOneAddress+query, token, body)
		request.Header.Set("Idempotency-Key", uuid.NewString())
		return rig.Serve(request)
	}
	before := stored()
	apitest.RequireTaken(t, "the dry run of a person", byPerson("?dry_run=true"), http.StatusOK)
	apitest.RequireTaken(t, "the dry run of a token that may only compute", byToken("?dry_run=true"), http.StatusOK)
	if now := stored(); now != before {
		t.Errorf("the dry runs left the counts %v of %v, want %v", now, kinds, before)
	}
	apitest.RequireTaken(t, "the same request without dry_run", byPerson(""), http.StatusCreated)
	now := stored()
	for index, kind := range kinds {
		if now[index] <= before[index] {
			t.Errorf("the create left %d rows of %s, want more than %d", now[index], kind, before[index])
		}
	}
}

// TestCreateAskRefusesATokenThatMayOnlyApprove: the token opens nothing, compares nothing and holds no key.
// The same body opens a question for a session.
func TestCreateAskRefusesATokenThatMayOnlyApprove(t *testing.T) {
	t.Parallel()
	rig := testserver.NewApproveOnlyRig(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, rig.Handler, "APT", "Asks at the one address", "How it is asked.\n")
	body := map[string]any{"issue": issue.Key, "question": askedAgain, "options": []map[string]string{{"label": "Yes"}, {"label": "No"}}, "actor": apitest.SessionActor()}
	stored := func() (rows int) {
		t.Helper()
		if err := rig.Database.Pool.QueryRow(t.Context(), `
			select (select count(*) from asks) + (select count(*) from near_copy_checks) + (select count(*) from request_keys)`).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		return rows
	}
	before := stored()
	for _, query := range []string{"", "?dry_run=true"} {
		request := rig.Caller.Presenting(t, http.MethodPost, theOneAddress+query, rig.ApproveOnly, body)
		request.Header.Set("Idempotency-Key", uuid.NewString())
		refusedWith(t, rig.Serve(request), apicode.ApproveOnlyToken, "")
	}
	if now := stored(); now != before {
		t.Errorf("the refused requests stored %d rows, want none", now-before)
	}
	apitest.RequireTaken(t, "the same body from a session", apitest.SessionRequest(t, rig.Handler, http.MethodPost, theOneAddress, body), http.StatusCreated)
}
