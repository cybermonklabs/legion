//go:build testhooks

package routes_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/requestkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

const (
	keyedAskPattern  = "/api/v2/issues/{key}/asks"
	keyedAskLogin    = "alice"
	keyedAskKey      = "open-an-ask"
	keyedAskQuestion = "Which version should we ship?"
	keyedAskBody     = `{"question":"` + keyedAskQuestion + `"}`
)

type keyedAskRig struct {
	handler  http.Handler
	database *store.Store
	issueKey string
}

func newKeyedAskRig(t *testing.T) keyedAskRig {
	t.Helper()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateReferenceAPIIssue(t, handler, "CORE")
	return keyedAskRig{handler: handler, database: database, issueKey: issue.Key}
}

func (rig keyedAskRig) Path() string {
	return "/api/v2/issues/" + rig.issueKey + "/asks"
}

func (rig keyedAskRig) Send(t *testing.T) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.KeyedRequest(t, rig.handler, http.MethodPost, rig.Path(), json.RawMessage(keyedAskBody), keyedAskLogin, keyedAskKey)
}

func (rig keyedAskRig) Count(t *testing.T) int {
	t.Helper()
	var count int
	if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from asks where issue_key = $1 and question = $2`,
		rig.issueKey, keyedAskQuestion).Scan(&count); err != nil {
		t.Fatalf("count the issue's asks with question %q: %v", keyedAskQuestion, err)
	}
	return count
}

func TestAKeyedAskWhoseAnswerIsLostAfterItsCommitIsStoredOnce(t *testing.T) {
	t.Parallel()
	rig := newKeyedAskRig(t)
	if first := rig.Send(t); first.Code != http.StatusCreated {
		t.Fatalf("first create: status=%d body=%s, want 201", first.Code, first.Body.String())
	}
	apitest.LoseAnswer(t, rig.database, keyedAskKey)

	repeat := rig.Send(t)
	if count := rig.Count(t); count != 1 {
		t.Errorf("repeat after the lost answer left %d ask rows with question %q, want 1", count, keyedAskQuestion)
	}
	if repeat.Code != http.StatusCreated || !apitest.Replayed(repeat) {
		t.Errorf("repeat after the lost answer: status=%d replayed=%v body=%s, want the first ask's 201 replayed", repeat.Code, apitest.Replayed(repeat), repeat.Body.String())
	}
}

func TestAKeyedAskWhoseHolderDiedBeforeItsCommitIsStoredOnceByItsRepeat(t *testing.T) {
	t.Parallel()
	rig := newKeyedAskRig(t)
	request := httptest.NewRequest(http.MethodPost, rig.Path(), nil)
	request.SetPathValue("key", rig.issueKey)
	request.Header.Set("Content-Type", "application/json")
	digest := sha256.New()
	requestkit.WriteRequestFieldsForTest(digest, request, request.Method, keyedAskPattern, core.PatternWildcards(keyedAskPattern))
	io.WriteString(digest, keyedAskBody)
	apitest.SeedExec(t, rig.database, "the dead ask holder's key", `
		insert into request_keys (login, idempotency_key, request_digest, method, path, leased_at)
		values ($1, $2, $3, $4, $5, now() - interval '2 minutes')
	`, keyedAskLogin, keyedAskKey, hex.EncodeToString(digest.Sum(nil)), request.Method, request.URL.Path)

	repeat := rig.Send(t)
	if count := rig.Count(t); count != 1 {
		t.Errorf("repeat after the holder died left %d ask rows with question %q, want 1", count, keyedAskQuestion)
	}
	if repeat.Code != http.StatusCreated || apitest.Replayed(repeat) {
		t.Errorf("repeat after the holder died: status=%d replayed=%v body=%s, want a new 201", repeat.Code, apitest.Replayed(repeat), repeat.Body.String())
	}
	var attempt int
	if err := rig.database.Pool.QueryRow(t.Context(), `select attempt from request_keys where login = $1 and idempotency_key = $2`,
		keyedAskLogin, keyedAskKey).Scan(&attempt); err != nil {
		t.Fatalf("read the repeat's attempt: %v", err)
	}
	if attempt != 2 {
		t.Errorf("repeat holds attempt %d, want attempt 2 on the admitted key", attempt)
	}
}
