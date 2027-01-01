//go:build testhooks

package legion_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/graph/graphkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/modelpace"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/modeltest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/reviewer"
)

func TestADefineStoresItsSelectionsAndTheModelsDefinitionsWithLineFeeds(t *testing.T) {
	t.Parallel()
	const (
		modelSelection = "lone-carriage-return"
		selected       = "the node.\rThe store"
		words          = "the\rstore"
		meaning        = "The table where a held text waits\runtil it posts."
		link           = "dispatch://RWD-1\r"
	)
	reply, err := json.Marshal(map[string]any{"definitions": []map[string]any{
		{"words": words, "meaning": meaning, "links": []string{link}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	rig := testserver.NewRewriteRig(t, []string{"steer"}, modeltest.Rule{
		Match: func(request modeltest.Request) bool {
			return strings.Contains(request.Text, apitest.DefineMarker) && strings.Contains(request.Text, modelSelection)
		},
		Reply: modeltest.Reply{Text: string(reply)},
	})
	askID := rig.Ask(apitest.RewriteQuestion)
	define := func(t *testing.T, selection string) graphkit.DefinitionReadForTest {
		t.Helper()
		response := apitest.WantStatus(t, "alice's Define", apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v2/definitions",
			map[string]any{"ask_id": askID, "words": []string{selection}}, "alice"), http.StatusCreated)
		return apitest.DecodeBody[graphkit.DefinitionReadForTest](t, response)
	}
	t.Run("selection", func(t *testing.T) {
		id := define(t, selected).ID
		var kept, asked []string
		if err := rig.Database.Pool.QueryRow(t.Context(), `select words from definitions where id = $1::uuid`, id).Scan(&kept); err != nil {
			t.Fatalf("read the definition's words: %v", err)
		}
		if err := rig.Database.Pool.QueryRow(t.Context(), `
			select words from word_questions where source = 'define' and text_key = 'define:' || $1`, id).Scan(&asked); err != nil {
			t.Fatalf("read the word question's words: %v", err)
		}
		for what, stored := range map[string][]string{"the definition's words": kept, "the word question's words": asked} {
			if len(stored) != 1 {
				t.Fatalf("%s are %q, want the one selection", what, stored)
			}
			requireLineFeeds(t, what, stored[0], selected)
		}
	})
	t.Run("definitions", func(t *testing.T) {
		id := rig.CompletedDefinition("alice", define(t, modelSelection)).ID
		var encoded []byte
		if err := rig.Database.Pool.QueryRow(t.Context(), `select definitions from definitions where id = $1::uuid`, id).Scan(&encoded); err != nil {
			t.Fatalf("read the definition's definitions: %v", err)
		}
		var stored []reviewer.Definition
		if err := json.Unmarshal(encoded, &stored); err != nil {
			t.Fatalf("decode the definition's definitions %s: %v", encoded, err)
		}
		if len(stored) != 1 || len(stored[0].Links) != 1 {
			t.Fatalf("the definition's definitions are %+v, want the model's one definition with its one link", stored)
		}
		requireLineFeeds(t, "the definition's words", stored[0].Words, words)
		requireLineFeeds(t, "the definition's meaning", stored[0].Meaning, meaning)
		requireLineFeeds(t, "the definition's link", stored[0].Links[0], link)
	})
}

func TestTheServedModelIsStoredWithLineFeeds(t *testing.T) {
	t.Parallel()
	const served = "reviewer-2026-11\rserved"
	rig := testserver.NewRewriteRigWith(t, []string{"steer"}, apitest.RewriteRigOptions{Served: served})
	requireCalls := func(t *testing.T, what, encoded string) {
		t.Helper()
		var calls []conversationkit.ReviewerCallForTest
		if err := json.Unmarshal([]byte(encoded), &calls); err != nil {
			t.Fatalf("decode %s %s: %v", what, encoded, err)
		}
		if len(calls) == 0 {
			t.Fatalf("%s are %s, want the model's calls", what, encoded)
		}
		for _, call := range calls {
			if call.Deployment != "reviewer" {
				t.Errorf("%s name the deployment %q, want reviewer, as the model group configures it", what, call.Deployment)
			}
			requireLineFeeds(t, what+"' served model", call.Served, served)
		}
	}
	askID := rig.Ask(apitest.RewriteQuestion)
	rig.Rewrite(askID)
	rig.WaitRewrite(askID, model.RewriteRewritten)
	requireCalls(t, "the rewrite's calls", apitest.StoredText(t, rig.Database, "the rewrite's calls",
		`select calls::text from ask_rewrites where ask_id = $1::uuid`, askID))

	defined := rig.Define("alice", map[string]any{"ask_id": askID, "words": []string{"store"}})
	requireCalls(t, "the definition's calls", apitest.StoredText(t, rig.Database, "the definition's calls",
		`select calls::text from definitions where id = $1::uuid`, defined.ID))
	requireLineFeeds(t, "the Define use's model", apitest.StoredText(t, rig.Database, "the Define use's model", `
		select coalesce(model, '') from word_questions where source = 'define' and text_key = 'define:' || $1`, defined.ID), served)
}

func TestADefineUseWithNoReplyNamesTheDeploymentWithLineFeeds(t *testing.T) {
	t.Parallel()
	const deployment = "reviewer\rcanary"
	start := time.Now()
	pacer := modelpace.New(modelpace.Config{
		Now:   func() time.Time { return start },
		Sleep: func(context.Context, time.Duration) error { return errors.New("the wait was cut short") },
	})
	share := pacer.Join(modelpace.Share{
		Deployment:      modelpace.Deployment{Kind: "openai-chat", Host: "stand-in", Name: deployment},
		TokensPerMinute: 2 * reviewer.DefaultOutputTokens,
	})
	if _, err := share.Reserve(t.Context(), 0, 2*reviewer.DefaultOutputTokens); err != nil {
		t.Fatalf("spend the share's minute of tokens: %v", err)
	}
	rig := testserver.NewRewriteRigWith(t, []string{"steer"}, apitest.RewriteRigOptions{Deployment: deployment, Pace: share, Timeout: 10 * time.Minute})
	defined := rig.Define("alice", map[string]any{"ask_id": rig.Ask(apitest.RewriteQuestion), "words": []string{"store"}})
	if defined.Failure == "" {
		t.Fatalf("the Define recorded the definitions %+v and no failure, want the failed call's failure", defined.Definitions)
	}
	if requests := len(rig.Stand.Requests()); requests != 0 {
		t.Fatalf("the stand-in got %d requests, want none", requests)
	}
	encoded := apitest.StoredText(t, rig.Database, "the definition's calls", `select calls::text from definitions where id = $1::uuid`, defined.ID)
	var calls []conversationkit.ReviewerCallForTest
	if err := json.Unmarshal([]byte(encoded), &calls); err != nil {
		t.Fatalf("decode the definition's calls %s: %v", encoded, err)
	}
	if len(calls) != 1 || calls[0].Purpose != reviewer.PurposeDefine || calls[0].Deployment != deployment || calls[0].Served != "" {
		t.Fatalf("the definition's calls are %+v, want the one define call, naming the deployment %q and no served model", calls, deployment)
	}
	requireLineFeeds(t, "the Define use's model", apitest.StoredText(t, rig.Database, "the Define use's model", `
		select coalesce(model, '') from word_questions where source = 'define' and text_key = 'define:' || $1`, defined.ID), deployment)
}
