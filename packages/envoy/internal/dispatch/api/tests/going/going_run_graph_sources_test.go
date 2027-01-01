//go:build testhooks

package going_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/going"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
)

const graphSourcesCarol = "carol@d.example"

func takeOffProject(t *testing.T, w testserver.CommandWitness, project, login string) {
	t.Helper()
	apitest.AccessWrite(t, w.Db, "take "+login+" off "+project, func(tx pgx.Tx) error {
		_, _, err := access.RemovePrincipal(t.Context(), tx, api.ServerDepsForTest(w.Server).Events, project, access.PrincipalPerson, login, model.Actor{Kind: "user", ID: apitest.CommandWitnessAlice})
		return err
	})
}

func TestAnAnswerMadeFromALensIsKeptWhileItsReaderSeesTheLensAndItsAuthor(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, author string
		lose         func(*testing.T, testserver.CommandWitness)
	}{
		{name: "a full member, until the lens's project is private", author: apitest.CommandWitnessAlice,
			lose: func(t *testing.T, w testserver.CommandWitness) {
				w.SetVisibility(t, "VAULT", model.ProjectPrivate, apitest.CommandWitnessAlice)
			}},
		{name: "a full member, whatever projects the author is on", author: graphSourcesCarol},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")
			testserver.CreateTestIssue(t, w.Alice, "VAULT", "Vault work")
			testserver.CreateTestIssue(t, w.Alice, "HARBOUR", "Harbour work")
			spec := apitest.CreateSpecIssue(t, w.Alice, "VAULT", "The harbour code is "+apitest.HarbourCode+".\n")
			authors := map[string]http.Handler{apitest.CommandWitnessAlice: w.Alice}
			if tc.author == graphSourcesCarol {
				if err := peoplestore.NewPgPeopleStore(w.Db.Pool, apitest.TestSigningKey, nil).SignIn(t.Context(), graphSourcesCarol, "fixture-refresh-token", graphSourcesCarol); err != nil {
					t.Fatal(err)
				}
				authors[graphSourcesCarol], _ = signInAgain(t, w, graphSourcesCarol)
			}
			invoked := apitest.DispatchRequest(t, authors[tc.author], http.MethodPost, "/api/v1/issues/"+spec.Key+"/lenses", map[string]any{
				"on": "dispatch://" + spec.Key + "/spec", "kind": "trade-off", "verdict": "Keep one quay.", "findings": []string{"A second quay doubles the cost."},
			}, "")
			apitest.RequireCommandStatus(t, "invoke a lens on the spec", invoked, http.StatusCreated)
			lens := apitest.DecodeBody[apiissues.LensInvokedForTest](t, invoked)
			if tc.author == graphSourcesCarol {
				testserver.SeedMember(t, w.Db, (*api.ServerDepsForTest(w.Server)), graphSourcesCarol, "restricted", "HARBOUR")
			}

			run := w.Claimed(t, w.Bob, "what does the lens on the vault spec say, and who wrote it")
			run.Reads(t, "/api/v2/references?"+url.Values{"from": {lens.Address}}.Encode(), `"kind":"person","id":"`+tc.author+`"`)
			run.Finishes(t, "The lens keeps one quay at code "+apitest.HarbourCode+"; "+tc.author+" wrote it.")
			if reply := barRunReply(t, w.Bob, run.RunField.ID); !strings.Contains(reply, tc.author) {
				var madeFrom string
				if err := w.Db.Pool.QueryRow(t.Context(), `select coalesce(string_agg((body->'made_from')::text, ' '), '') from going_run_steps
					where run_id = $1::uuid and body ? 'made_from'`, run.RunField.ID).Scan(&madeFrom); err != nil {
					t.Fatal(err)
				}
				t.Fatalf("a reader who sees the lens and its author reads %q; the answer is made from %s", reply, madeFrom)
			}
			if tc.lose == nil {
				return
			}
			tc.lose(t, w)
			if reply := barRunReply(t, w.Bob, run.RunField.ID); strings.Contains(reply, tc.author) || strings.Contains(reply, apitest.HarbourCode) {
				t.Errorf("after the loss the reader reads %q", reply)
			}
		})
	}
}

func TestALinkedPersonWithholdsAnAnswerOnlyFromAReaderTheGraphWouldNotShowThePerson(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	for _, project := range []string{apitest.CommandWitnessProject, "VAULT", "HARBOUR"} {
		testserver.CreateTestIssue(t, w.Alice, project, project+" work")
	}
	testserver.SeedMember(t, w.Db, (*api.ServerDepsForTest(w.Server)), graphSourcesCarol, "restricted", "HARBOUR")
	bob := model.Actor{Kind: "user", ID: apitest.CommandWitnessBob, Credential: core.PersonCredentialForTest, Proven: true}
	shown := func(name, person string, want bool) {
		t.Helper()
		hidden, err := going.Of(w.Server.Server).HiddenSources(t.Context(), bob, going.GoingSourcesForTest{*going.NewGoingSourceForTest(going.GoingSourceFieldsForTest{Kind: going.SourcePersonForTest, Id: person}): true})
		if err != nil {
			t.Fatal(err)
		}
		if seen := !hidden[*going.NewGoingSourceForTest(going.GoingSourceFieldsForTest{Kind: going.SourcePersonForTest, Id: person})]; seen != want || len(hidden) > 1 {
			t.Errorf("%s: %s is shown %v (hidden %v), want shown %v", name, person, seen, hidden, want)
		}
	}
	shown("a full member", graphSourcesCarol, true)
	testserver.SeedMember(t, w.Db, (*api.ServerDepsForTest(w.Server)), apitest.CommandWitnessBob, "restricted", "VAULT")
	testserver.SeedMember(t, w.Db, (*api.ServerDepsForTest(w.Server)), apitest.CommandWitnessBob, "restricted", "HARBOUR")
	shown("a restricted member on a project of the person", graphSourcesCarol, true)
	shown("a restricted member, of themself", apitest.CommandWitnessBob, true)
	takeOffProject(t, w, "HARBOUR", apitest.CommandWitnessBob)
	shown("a restricted member on no project of the person", graphSourcesCarol, false)
	shown("a restricted member on no project of the person, of themself", apitest.CommandWitnessBob, true)
}
