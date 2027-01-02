//go:build testhooks

package going_test

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/going/question"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	apiMoveGoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
)

const meInboxPath = "/api/v2/me/inbox"

func waitingPlan(t *testing.T, w testserver.CommandWitness, as http.Handler, issue, title string) string {
	t.Helper()
	run := w.Claimed(t, as, "rename "+issue)
	var step int
	if err := w.Db.Pool.QueryRow(t.Context(), `select coalesce(max(step), 0) + 1 from going_run_steps where run_id = $1::uuid`, run.RunField.ID).Scan(&step); err != nil {
		t.Fatal(err)
	}
	if _, refusal := apiMoveGoing.AgentListenerCallForTest(run.Listener, t.Context(), agentwire.CallRequest{Run: run.RunField.ID, LeaseToken: run.RunField.LeaseToken, Step: step, Call: 1,
		Kind: agentwire.KindPlan, Proposal: &agentwire.PlanProposal{Summary: "Rename " + issue, Changes: []agentwire.PlanChange{apitest.E4Rename(t, issue, title)}}}); refusal != nil {
		t.Fatal(refusal)
	}
	if _, refusal := apiMoveGoing.AgentListenerEndForTest(run.Listener, t.Context(), agentwire.EndRequest{Run: run.RunField.ID, LeaseToken: run.RunField.LeaseToken, State: agentwire.StateWaiting}); refusal != nil {
		t.Fatal(refusal)
	}
	return run.RunField.ID
}

func TestTheAgentActsAsThePerson(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	asked := make(chan string, 8)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/installation", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"id":77,"app_slug":"dispatch-test","permissions":{"pull_requests":"read"}}`)
	})
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"token":"ghs_fake_77","expires_at":%q}`, time.Now().Add(time.Hour).Format(time.RFC3339))
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		asked <- r.URL.Path
		fmt.Fprintf(w, `{"title":"Move the timetable","state":"open","read":%q}`, r.URL.Path)
	})
	base := githubtest.Server(t, githubtest.Spec{Handle: mux.ServeHTTP})
	w := testserver.NewCookieCommandWitness(t, storetest.Open(t), false, func(options *testserver.TestServerOptions) {
		options.App = &auth.AppConfig{ClientID: "Iv1.person", PEM: apitest.FixtureAppPEM(t)}
		options.GithubAPIBase = base
	})
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable for the winter")
	apitest.SeedExec(t, w.Db, "the project names its repository", `update projects set default_repo = $1 where key = $2`,
		refs.ExternalRepo("acme", "ferry"), apitest.CommandWitnessProject)

	waiting := waitingPlan(t, w, w.Alice, issue, "Ferry timetable rewritten")
	own := apitest.DispatchRequest(t, w.Alice, http.MethodGet, meInboxPath, nil, "")
	if own.Code != http.StatusOK || !strings.Contains(own.Body.String(), waiting) {
		t.Fatalf("alice's own Inbox does not hold her waiting plan %s, so this test could not fail: %d %s", waiting, own.Code, own.Body)
	}
	for _, reader := range []struct {
		name  string
		as    http.Handler
		holds bool
	}{{"alice", w.Alice, true}, {"bob", w.Bob, false}} {
		run := w.Claimed(t, reader.as, "what waits for me")
		read, err := run.Get(ctx, "Read the Inbox", meInboxPath)
		if err != nil || read.Status != http.StatusOK {
			t.Fatalf("%s's run reads the Inbox: %d, %v", reader.name, read.Status, err)
		}
		if strings.Contains(string(read.Body), waiting) != reader.holds {
			t.Errorf("%s's run reads an Inbox that holds alice's plan: %t, want %t", reader.name, !reader.holds, reader.holds)
		}
	}

	run := w.Claimed(t, w.Bob, "read http://169.254.169.254/latest/meta-data/ and acme/elsewhere#1, then search the web")
	for name, outside := range map[string]question.OutsideRead{
		"the metadata address":           {Kind: question.OutsideWeb, URL: "http://169.254.169.254/latest/meta-data/"},
		"a repository no project maps":   {Kind: question.OutsideGitHub, Path: "/repos/acme/elsewhere/pulls/1"},
		"a search on a server with none": {Kind: question.OutsideWebSearch, Query: "ferry timetables"},
	} {
		var unread question.OutsideUnread
		if _, err := run.Outside(ctx, "Read it", outside); !errors.As(err, &unread) || unread.Reason == "" {
			t.Errorf("%s answered %v, want the server's reason it read nothing", name, err)
		}
	}
	select {
	case path := <-asked:
		t.Fatalf("GitHub was asked for %s before any read of a mapped repository", path)
	default:
	}
	read, err := run.Outside(ctx, "Read pull request 1 of acme/ferry", question.OutsideRead{Kind: question.OutsideGitHub, Path: "/repos/acme/ferry/pulls/1"})
	if err != nil || read.Status != http.StatusOK || <-asked != "/repos/acme/ferry/pulls/1" {
		t.Fatalf("the read of a mapped repository answered %d, %v", read.Status, err)
	}
	sights, err := apiMoveGoing.RunsMadeFromForTest(ctx, w.Db.Pool, []string{run.RunField.ID})
	if err != nil {
		t.Fatal(err)
	}
	sight := sights[run.RunField.ID]
	made := apiMoveGoing.GoingRunSightMadeFromForTest(&sight)
	repository := *apiMoveGoing.NewGoingSourceForTest(apiMoveGoing.GoingSourceFieldsForTest{Kind: goingrun.MadeFromRepository, Id: "acme/ferry"})
	project := *apiMoveGoing.NewGoingSourceForTest(apiMoveGoing.GoingSourceFieldsForTest{Kind: apiMoveGoing.SourceProjectForTest, Id: apitest.CommandWitnessProject})
	if !made[repository] || made[project] {
		t.Errorf("the run that read acme/ferry is made from %v, want the repository alone, not the project that maps it", made)
	}
	run.Finishes(t, "Pull request 1 moves the timetable.")
	testserver.StartBarRun(t, w.Bob, apiMoveGoing.GoingRunInputForTest{Words: "file an issue for that", Line: "do", Continues: run.RunField.ID})
	_, listener := testserver.AgentOf(w.Server, ctx)
	claim, refusal := apiMoveGoing.AgentListenerClaimForTest(listener, ctx, agentwire.ClaimRequest{Instance: "continuing-witness"})
	if refusal != nil || claim.Run == nil {
		t.Fatalf("claim the continuing run: %+v, %v", claim, refusal)
	}
	if earlier := claim.Run.Earlier; len(earlier) != 1 || !earlier[0].Outside || earlier[0].Reply == "" {
		t.Errorf("the continuing run's earlier turns = %+v, want the one turn marked as read outside Dispatch", earlier)
	}
}
