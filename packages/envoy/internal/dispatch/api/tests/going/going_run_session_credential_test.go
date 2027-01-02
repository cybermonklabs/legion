//go:build testhooks

package going_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestASessionThatOnlyItsCredentialPlacesInAPrivateProjectCountsAsInThatProject(t *testing.T) {
	t.Parallel()
	const keyed = "ses_keyed_to_the_vault"
	placeByCredential := func(t *testing.T, w testserver.CommandWitness) {
		apitest.SeedExec(t, w.Db, "mark the session pairs filled", `insert into session_projects_filled default values on conflict do nothing`)
		apitest.SeedExec(t, w.Db, "let the session use a credential held to VAULT", `insert into agent_sessions (id, target_project_keys) values ($1, '{VAULT}')`, keyed)
	}
	t.Run("the sources of a run", func(t *testing.T) {
		t.Parallel()
		w, withheld, loseVault := newVaultReader(t)
		placeByCredential(t, w)
		sources := withheld.record(t, "/api/v2/agents", []byte(`{"items":[{"session_id":"`+keyed+`","title":"Rekey the harbour"}],"total":1,"limit":50,"offset":0}`))
		vault := *going.NewGoingSourceForTest(going.GoingSourceFieldsForTest{Id: "VAULT", Kind: going.SourceProjectForTest})
		if !going.GoingSourceListAllForTest(sources)[vault] {
			t.Errorf("a run that read a session of VAULT records %v, without VAULT", going.GoingSourceListAllForTest(sources))
		}
		session := going.GoingSourcesForTest{*going.NewGoingSourceForTest(going.GoingSourceFieldsForTest{Id: keyed, Kind: going.SourceSessionForTest}): true}
		hides := func() bool {
			lost, err := api.ServerHiddenSourcesForTest(w.Server, t.Context(), withheld.reader, session)
			if err != nil {
				t.Fatal(err)
			}
			return len(lost) != 0
		}
		if hides() {
			t.Fatal("control: the session of VAULT hides an answer from bob while he sees VAULT")
		}
		loseVault(t)
		if !hides() {
			t.Error("after bob lost VAULT an answer made from its session is still given to him")
		}
	})
	t.Run("the rows of an open read", func(t *testing.T) {
		t.Parallel()
		w := testserver.NewCommandWitness(t)
		testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, publicRow.words)
		testserver.CreateTestIssue(t, w.Alice, "VAULT", privateRow.words)
		w.SetVisibility(t, "VAULT", model.ProjectPrivate, apitest.CommandWitnessAlice)
		placeByCredential(t, w)
		apitest.SeedExec(t, w.Db, "place the session of FERRY", `insert into session_projects (session_id, project_key) values ($1, $2)`, publicRow.session, publicRow.project)
		const path = "/api/v2/agents"
		body := fmt.Sprintf(`{"items":[{"session_id":%q,"title":%q},{"session_id":%q,"title":%q}],"total":2,"limit":50,"offset":0}`,
			publicRow.session, publicRow.words, keyed, privateRow.words)
		reads := api.ServerAgentReadsForTest(w.Server)
		routes := *reads
		*reads = http.HandlerFunc(func(out http.ResponseWriter, in *http.Request) {
			if in.URL.RequestURI() == path {
				out.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(out, body)
				return
			}
			routes.ServeHTTP(out, in)
		})
		run := w.Claimed(t, w.Bob, "which sessions work")
		read, err := run.Get(t.Context(), "Read the sessions", path)
		if err != nil {
			t.Fatal(err)
		}
		var kept struct {
			Items []struct {
				SessionID string `json:"session_id"`
			} `json:"items"`
		}
		if err := json.Unmarshal(read.Body, &kept); err != nil {
			t.Fatalf("%v: %s", err, read.Body)
		}
		if len(kept.Items) == 0 || kept.Items[0].SessionID != publicRow.session {
			t.Fatalf("control: bob is not given the session of %s: %s", publicRow.project, read.Body)
		}
		if strings.Contains(string(read.Body), keyed) || strings.Contains(string(read.Body), apitest.HarbourCode) {
			t.Errorf("bob, on no list of VAULT, is given the session that a credential of VAULT placed there: %s", read.Body)
		}
	})
}
