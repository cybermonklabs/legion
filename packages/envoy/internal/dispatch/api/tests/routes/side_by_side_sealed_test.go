//go:build testhooks

package routes_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/graph"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/github"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githuboauth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/sidebyside"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

// The run opens the GitHub tokens a world's server stores with the key the world names, as the server
// would: for the connection and the kind each was sealed for, and no other.
func TestTheWorldsKeyOpensTheGitHubTokensItsServerSeals(t *testing.T) {
	t.Parallel()
	ctx, database := t.Context(), storetest.Open(t)
	apitest.SeedPeople(t, database, apitest.DrivePerson)
	connections, nonce := github.NewConnections(database.Pool, apitest.TestSigningKey), uuid.NewString()
	if err := connections.StartLink(ctx, nonce, apitest.DrivePerson, apitest.DrivePrincipal, time.Hour); err != nil {
		t.Fatal(err)
	}
	claim, err := connections.ClaimLink(ctx, nonce, apitest.DrivePerson, apitest.DrivePrincipal, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if err := connections.CompleteLink(ctx, claim, githuboauth.User{ID: 7001, Login: "ada-on-github"},
		githuboauth.Tokens{AccessToken: "an access token", RefreshToken: "a refresh token", AccessExpiresIn: time.Hour, RefreshExpiresIn: time.Hour}, nil); err != nil {
		t.Fatal(err)
	}
	var of sidebyside.GitHubConnection
	var access, refresh string
	if err := database.Pool.QueryRow(ctx, `select issuer, subject, github_user_id::text, access_token, refresh_token from github_connections`).
		Scan(&of.Issuer, &of.Subject, &of.UserID, &access, &refresh); err != nil {
		t.Fatalf("read the stored connection: %v", err)
	}
	for _, stored := range []struct{ kind, sealed, holds string }{{"access", access, "an access token"}, {"refresh", refresh, "a refresh token"}} {
		if token, err := sidebyside.OpenGitHubToken(sideBySideTokenKey(), stored.kind, of, stored.sealed); err != nil || token != stored.holds {
			t.Errorf("the stored %s token opens as %q (%v), want %q", stored.kind, token, err, stored.holds)
		}
	}
	if token, err := sidebyside.OpenGitHubToken(sideBySideTokenKey(), "access", of, refresh); err == nil {
		t.Errorf("the refresh token opens as an access token, %q", token)
	}
}

func TestAQuestionMapTagOpensWithItsCapturedProducerContext(t *testing.T) {
	t.Parallel()
	key := apitest.TestSigningKey.Derive(graph.QuestionMapETagKeyInfo)[0]
	served := api.NewServerForTest(core.ServerFieldsForTest{ServerQuestionsState: core.ServerQuestionsStateFieldsForTest{QuestionMapSeal: graph.NewQuestionMapETagSeal([][]byte{key})}})
	captured := captureSideBySideQuestionMaps(served)
	state := core.QuestionMapTagStateForTest{DocID: "b719d43c-110a-4abc-87b2-602d56cde614", DocRev: 4}
	aad := graph.ServerQuestionMapAADForTest(&graph.Server{Server: served.Server}, true, "artifact", state.DocID, model.Actor{Kind: "user", ID: "alice"})

	tag, err := core.QuestionMapETagSealSealForTest(*api.ServerQuestionMapSealForTest(served), aad, state)
	if err != nil {
		t.Fatal("the producer could not seal the fixture")
	}
	found, err := captured.context(tag)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(found.AAD, aad) {
		t.Fatal("the capture changed the producer's associated data")
	}
	opened, err := sidebyside.OpenQuestionMapTag(key, found.AAD, tag)
	if err != nil {
		t.Fatal(err)
	}
	var got core.QuestionMapTagStateForTest
	if err := json.Unmarshal(opened, &got); err != nil || got.DocID != state.DocID || got.DocRev != state.DocRev {
		t.Fatal("the authenticated state differs from the fixture")
	}

	again, err := core.QuestionMapETagSealSealForTest(*api.ServerQuestionMapSealForTest(served), aad, state)
	if err != nil {
		t.Fatal("the producer could not seal the fixture a second time")
	}
	if again == tag {
		t.Fatal("sealing one state twice returned identical tags")
	}
	foundAgain, err := captured.context(again)
	if err != nil {
		t.Fatal(err)
	}
	openedAgain, err := sidebyside.OpenQuestionMapTag(key, foundAgain.AAD, again)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(opened, openedAgain) {
		t.Fatal("one state sealed twice opened to different JSON")
	}

	otherTag, err := core.QuestionMapETagSealSealForTest(*api.ServerQuestionMapSealForTest(served), aad, core.QuestionMapTagStateForTest{DocID: state.DocID, DocRev: 5})
	if err != nil {
		t.Fatal("the producer could not seal the changed state")
	}
	foundOther, err := captured.context(otherTag)
	if err != nil {
		t.Fatal(err)
	}
	openedOther, err := sidebyside.OpenQuestionMapTag(key, foundOther.AAD, otherTag)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(opened, openedOther) {
		t.Fatal("two different states opened to equal JSON")
	}

	priorSeal := graph.NewQuestionMapETagSeal([][]byte{key})
	priorTag, err := core.QuestionMapETagSealSealForTest(priorSeal, aad, state)
	if err != nil {
		t.Fatal("the unwrapped producer could not seal the conditional fixture")
	}
	if _, err := core.QuestionMapETagSealOpenOpaqueForTest(*api.ServerQuestionMapSealForTest(served), aad, strings.Trim(priorTag, `"`)); err != nil {
		t.Fatal("the wrapper changed the producer's authenticated decoding")
	}
	foundPrior, err := captured.context(priorTag)
	if err != nil {
		t.Fatal(err)
	}
	openedPrior, err := sidebyside.OpenQuestionMapTag(key, foundPrior.AAD, priorTag)
	if err != nil || !bytes.Equal(opened, openedPrior) {
		t.Fatal("a tag captured through Open did not authenticate to the same state")
	}

	if _, err := captured.context(`"qm3.unknown"`); err == nil {
		t.Fatal("a tag the producer never used acquired associated data")
	}
}

func TestAQuestionMapTagRefusesAlteredAuthenticatedInput(t *testing.T) {
	t.Parallel()
	key := apitest.TestSigningKey.Derive(graph.QuestionMapETagKeyInfo)[0]
	served := api.NewServerForTest(core.ServerFieldsForTest{ServerQuestionsState: core.ServerQuestionsStateFieldsForTest{QuestionMapSeal: graph.NewQuestionMapETagSeal([][]byte{key})}})
	captured := captureSideBySideQuestionMaps(served)
	const document = "b719d43c-110a-4abc-87b2-602d56cde614"
	aad := graph.ServerQuestionMapAADForTest(&graph.Server{Server: served.Server}, false, "artifact", document, model.Actor{Kind: "user", ID: "alice"})
	tag, err := core.QuestionMapETagSealSealForTest(*api.ServerQuestionMapSealForTest(served), aad, core.QuestionMapTagStateForTest{DocID: document, DocRev: 4})
	if err != nil {
		t.Fatal("the producer could not seal the fixture")
	}
	found, err := captured.context(tag)
	if err != nil {
		t.Fatal(err)
	}
	opened, err := sidebyside.OpenQuestionMapTag(key, found.AAD, tag)
	if err != nil {
		t.Fatal("the unaltered fixture did not authenticate")
	}
	var control core.QuestionMapTagStateForTest
	if err := json.Unmarshal(opened, &control); err != nil || control.DocID != document || control.DocRev != 4 {
		t.Fatal("the unaltered fixture did not return its state")
	}
	held, err := base64.RawURLEncoding.DecodeString(strings.TrimSuffix(strings.TrimPrefix(tag, `"qm3.`), `"`))
	if err != nil {
		t.Fatal("the fixture tag is not base64url")
	}
	held[len(held)-1] ^= 1
	altered := `"qm3.` + base64.RawURLEncoding.EncodeToString(held) + `"`
	keyText := base64.RawURLEncoding.EncodeToString(key)
	aadText := base64.RawURLEncoding.EncodeToString(aad)
	const authenticationError = "the question-map ETag does not open for its key and associated data"
	for _, tc := range []struct {
		name     string
		key, aad []byte
		tag      string
		want     string
	}{
		{"altered tag", key, found.AAD, altered, authenticationError},
		{"another associated data", key, append(bytes.Clone(found.AAD), 'x'), tag, authenticationError},
		{"another key", bytes.Repeat([]byte{'x'}, 32), found.AAD, tag, authenticationError},
		{"missing key", nil, found.AAD, tag, "the question-map ETag needs a 32-byte key"},
		{"missing associated data", key, nil, tag, "the question-map ETag needs its captured associated data"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			opened, err := sidebyside.OpenQuestionMapTag(tc.key, tc.aad, tc.tag)
			if err == nil || len(opened) != 0 {
				t.Fatal("invalid authenticated input returned a state")
			}
			msg := err.Error()
			for _, secret := range []string{string(key), keyText, string(aad), aadText, "alice", document} {
				if strings.Contains(msg, secret) {
					t.Fatal("the authentication error leaked key, associated data or plaintext")
				}
			}
			if msg != tc.want {
				t.Fatal("the fixture was rejected by a different branch")
			}
		})
	}
}

func TestAQuestionMapTagFromTheRouteOpensWithItsCapturedContext(t *testing.T) {
	t.Parallel()
	srv := testserver.NewConditionalQuestionMapServer(t, testserver.TestServerOptions{})
	captured := captureSideBySideQuestionMaps(srv.Served)
	issue := testserver.QmCreateIssue(t, srv.Handler, srv.Database, "QM", "Question map tag", "# Spec")
	specID := issue.PrimaryArtifactID
	apitest.QmInsertVersion(t, srv.Database, specID, "# Spec\n\n"+apitest.QuestionBlockText("q1", "Q?"))
	res, _ := srv.Poll(t, "alice", "artifact", specID)
	if res.Code != http.StatusOK {
		t.Fatalf("first read: status %d, want 200", res.Code)
	}
	tag := res.Header().Get("ETag")
	found, err := captured.context(tag)
	if err != nil {
		t.Fatal(err)
	}
	key := sideBySideQuestionMapKey(api.ServerDepsForTest(srv.Served).QuestionMapETagKeys)
	opened, err := sidebyside.OpenQuestionMapTag(key, found.AAD, tag)
	if err != nil {
		t.Fatal(err)
	}
	var state core.QuestionMapTagStateForTest
	if err := json.Unmarshal(opened, &state); err != nil || state.DocID != specID {
		t.Fatal("the route's opened question-map ETag did not name the spec")
	}
	notModified, _ := srv.Poll(t, "alice", "artifact", specID, tag)
	if notModified.Code != http.StatusNotModified || notModified.Header().Get("ETag") != tag {
		t.Fatalf("conditional read: status %d, want 304", notModified.Code)
	}
}

func TestTheQuestionMapTagControlReturnsOnlyCapturedContext(t *testing.T) {
	t.Parallel()
	key := apitest.TestSigningKey.Derive(graph.QuestionMapETagKeyInfo)[0]
	served := api.NewServerForTest(core.ServerFieldsForTest{ServerQuestionsState: core.ServerQuestionsStateFieldsForTest{QuestionMapSeal: graph.NewQuestionMapETagSeal([][]byte{key})}})
	captured := captureSideBySideQuestionMaps(served)
	aad := graph.ServerQuestionMapAADForTest(&graph.Server{Server: served.Server}, false, "artifact", "b719d43c-110a-4abc-87b2-602d56cde614", model.Actor{Kind: "user", ID: "alice"})
	tag, err := core.QuestionMapETagSealSealForTest(*api.ServerQuestionMapSealForTest(served), aad, core.QuestionMapTagStateForTest{DocID: "b719d43c-110a-4abc-87b2-602d56cde614", DocRev: 4})
	if err != nil {
		t.Fatal("the producer could not seal the fixture")
	}
	answer := httptest.NewRecorder()
	captured.Serve(answer, tag)
	if answer.Code != http.StatusOK {
		t.Fatalf("captured tag: status %d, want 200", answer.Code)
	}
	var found sidebyside.QuestionMapTagContext
	if err := json.Unmarshal(answer.Body.Bytes(), &found); err != nil {
		t.Fatal("the control answer is not a tag context")
	}
	if _, err := sidebyside.OpenQuestionMapTag(key, found.AAD, tag); err != nil {
		t.Fatal(err)
	}
	unknown := httptest.NewRecorder()
	captured.Serve(unknown, `"qm3.unknown"`)
	if unknown.Code != http.StatusBadRequest || bytes.Contains(unknown.Body.Bytes(), aad) {
		t.Fatal("an unknown tag did not fail without its associated data")
	}
}

func TestTheRecorderKeepsAQuestionMapTagsCapturedAssociatedData(t *testing.T) {
	t.Parallel()
	key := apitest.TestSigningKey.Derive(graph.QuestionMapETagKeyInfo)[0]
	served := api.NewServerForTest(core.ServerFieldsForTest{ServerQuestionsState: core.ServerQuestionsStateFieldsForTest{QuestionMapSeal: graph.NewQuestionMapETagSeal([][]byte{key})}})
	captured := captureSideBySideQuestionMaps(served)
	aad := graph.ServerQuestionMapAADForTest(&graph.Server{Server: served.Server}, false, "artifact", "b719d43c-110a-4abc-87b2-602d56cde614", model.Actor{Kind: "user", ID: "alice"})
	lines := recordStep(t, "", func(*store.Store) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			tag, err := core.QuestionMapETagSealSealForTest(*api.ServerQuestionMapSealForTest(served), aad, core.QuestionMapTagStateForTest{DocID: "b719d43c-110a-4abc-87b2-602d56cde614", DocRev: 4})
			if err != nil {
				t.Error("the producer could not seal the fixture")
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			w.Header().Set("ETag", tag)
			core.WriteJSON(w, http.StatusOK, map[string]any{"questions": []any{}})
		}
	}, func(_ *testing.T, rec *sideBySideRecording, send func(string, string, io.Reader)) {
		rec.tags = captured
		send(http.MethodGet, "/api/v1/references/questions", nil)
	})
	if len(lines) != 1 || lines[0].Answer == nil {
		t.Fatal("the recorder did not keep one answer")
	}
	answer := lines[0].Answer
	if !bytes.Equal(answer.QuestionMapAAD, aad) {
		t.Fatal("the recorder did not keep the producer's associated data")
	}
	if _, err := sidebyside.OpenQuestionMapTag(key, answer.QuestionMapAAD, answer.Header.Get("ETag")); err != nil {
		t.Fatal(err)
	}
}
