//go:build testhooks

package going_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TestAnAnswerAboutAnIssueThatAnAgentHoldsArrivesWhole: the person gets the answer, and gets it again, whoever holds the
// issue. Its stored projects are those of the issue and of the agent. They wait, or close the answer, while Dispatch
// stores no such agent.
func TestAnAnswerAboutAnIssueThatAnAgentHoldsArrivesWhole(t *testing.T) {
	t.Parallel()
	const answer = "The pelican work has a claimant."
	answerer := &fakeAnswerer{searches: "pelican", frames: []going.Event{going.Text(answer), going.End(7, 0)}}
	rig := newGoingRoutesRig(t, answerer)
	issue, _ := testserver.SeedGoingProject(t, rig.Handler, "PEL")
	apitest.CreateTestProject(t, rig.Handler, "NEST")
	apitest.PlaceSession(t, rig.Database, "claimant", "NEST", "")
	for _, claim := range []struct {
		name, actor string
		projects    []string
	}{
		{"a person", `{"kind":"user","id":"alice"}`, []string{"PEL"}},
		{"an agent", `{"kind":"session","id":"claimant"}`, []string{"NEST", "PEL"}},
		{"an agent that Dispatch does not store", `{"kind":"session","id":"unknown-claimant"}`, nil},
	} {
		mustExecItemText(t, rig.Database.Pool, `update issues set claimed_by = $2::jsonb, claimed_at = now() where key = $1`, issue, claim.actor)
		response := rig.Ask(t, "alice", map[string]any{"words": "Who holds the pelican work?", "project": "PEL"})
		if response.Code != http.StatusCreated {
			t.Fatalf("%s: ask: %d %s", claim.name, response.Code, response.Body)
		}
		run := apitest.DecodeBody[apitest.AskedRun](t, response)
		rig.AwaitTerminal(t, run.ID)
		for range 2 {
			read := rig.Stream(t, run.ID, "alice", "")
			if read.Code != http.StatusOK || !strings.Contains(read.Body.String(), answer) || strings.Contains(read.Body.String(), contracts.GoingErrorAnswerWithdrawn) {
				t.Errorf("%s: the answer reads %d %s, want it whole", claim.name, read.Code, read.Body)
			}
		}
		projects := storedAnswerProjects(t, rig.Database, run.ID)
		waits := projects == nil || slices.Contains(projects, store.NobodyTarget)
		if waits != (claim.projects == nil) || !waits && !slices.Equal(projects, claim.projects) {
			t.Errorf("%s holds the issue: the answer belongs to %v, want %v", claim.name, projects, claim.projects)
		}
	}
}

func storedAnswerProjects(t *testing.T, database *store.Store, id string) []string {
	t.Helper()
	var projects []string
	if err := database.Pool.QueryRow(t.Context(), `select target_project_keys from going_requests where id = $1`, id).Scan(&projects); err != nil {
		t.Fatal(err)
	}
	return projects
}

const heldAnswerReader, heldAnswerWords = "bob@example.com", "The herons are counted."

type heldAnswer struct {
	rig       *testserver.PrivateProjectRig
	id, issue string
	fields    string
}

// store asks about the heron count and stores the words of an answer. take gives the sources that are stored for it.
func (a *heldAnswer) store(t *testing.T, take func(read func() []api.GoingSourceForTest) []api.GoingSourceForTest) {
	t.Helper()
	ctx := a.rig.Served.RequestContext(core.WithRequestViewer(t.Context(), model.BrowserActor(heldAnswerReader)))
	viewer, err := a.rig.Served.RequestViewer(ctx)
	if err != nil {
		t.Fatal(err)
	}
	request, err := api.ServerRecordGoingRequestForTest(a.rig.Served, ctx, model.BrowserActor(heldAnswerReader).Recorded(), apitest.BrokerTestProject, "How many herons are there?")
	if err != nil {
		t.Fatal(err)
	}
	a.id = request.ID
	hits := []going.Hit{{Kind: "issue", ID: a.issue, Href: "/issues/" + a.issue, Snippet: "The heron count"}}
	var given map[string]going.Body
	sources := take(func() []api.GoingSourceForTest {
		texts, read, _, err := api.GoingItemTextProtectedForTest(ctx, a.rig.Served.Deps.Store.Pool, viewer, hits, contracts.GoingHitRuneMax)
		if err != nil {
			t.Fatal(err)
		}
		if given == nil {
			given, a.fields = texts, texts[hits[0].Key()].Fields
		}
		return read
	})
	if err := api.ServerRecordGoingSourcesForTest(a.rig.Served, ctx, a.id, hits, given, sources); err != nil {
		t.Fatal(err)
	}
	if _, err := api.AppendGoingEventForTest(t.Context(), a.rig.Database.Pool, a.id, going.Text(heldAnswerWords)); err != nil {
		t.Fatal(err)
	}
	if _, err := api.EndGoingRunForTest(t.Context(), a.rig.Database.Pool, a.id, going.End(4, 0)); err != nil {
		t.Fatal(err)
	}
}

func (a *heldAnswer) requireReadable(t *testing.T, when string, readable bool) {
	t.Helper()
	response := apitest.DispatchRequest(t, a.rig.Handler, http.MethodGet, "/api/v2/going-requests/"+a.id+"/stream", nil, heldAnswerReader)
	if shown := strings.Contains(response.Body.String(), heldAnswerWords); shown != readable {
		t.Errorf("%s, the asker reads the answer as %d %s, want it readable: %t", when, response.Code, response.Body, readable)
	}
}

func (a *heldAnswer) namedAgents(t *testing.T) []string {
	t.Helper()
	var agents []string
	if err := a.rig.Database.Pool.QueryRow(t.Context(), `select array(select item_id from going_request_sources where request_id = $1 and kind = 'session' order by item_id)`, a.id).Scan(&agents); err != nil {
		t.Fatal(err)
	}
	return agents
}

// TestAnAnswerBelongsToTheHolderThatItRead: the asker sees the agent that holds the issue, so the model reads its name, and
// the answer goes once the asker loses the agent's project. That holds too where the agent lets the issue go between the
// read and the save. The controls store another holder than the one that was read: the one at the save, or the mark that no
// name was read. Both leave the asker an answer that can name an agent whom they no longer see. Without either, the answer
// is unfinished, and only a reader of every project has it, as the asker is at first.
func TestAnAnswerBelongsToTheHolderThatItRead(t *testing.T) {
	t.Parallel()
	const agent = apitest.BrokerTestSession
	both, issueAlone := []string{apitest.BrokerTestProject, apitest.PrivateTestProject}, []string{apitest.BrokerTestProject}
	type reads = func() []api.GoingSourceForTest
	for _, answer := range []struct {
		name                 string
		take                 func(read reads, release func(), issue string) []api.GoingSourceForTest
		agents, projects     []string
		readable, afterwards bool
	}{
		{name: "the agent still holds the issue", agents: []string{agent}, projects: both, readable: true,
			take: func(read reads, _ func(), _ string) []api.GoingSourceForTest { return read() }},
		{name: "the agent lets the issue go before the save", agents: []string{agent}, projects: both, readable: true,
			take: func(read reads, release func(), _ string) []api.GoingSourceForTest {
				sources := read()
				release()
				return sources
			}},
		{name: "control: the holder at the save", projects: issueAlone, readable: true, afterwards: true,
			take: func(read reads, release func(), _ string) []api.GoingSourceForTest {
				read()
				release()
				return read()
			}},
		{name: "control: the mark beside a name", projects: issueAlone, readable: true, afterwards: true,
			take: func(read reads, _ func(), issue string) []api.GoingSourceForTest {
				read()
				return []api.GoingSourceForTest{api.GoingIssueSourceForTest(issue, true)}
			}},
		{name: "neither the agent nor the mark, as an earlier server stores it", readable: true,
			take: func(read reads, _ func(), _ string) []api.GoingSourceForTest {
				read()
				return nil
			}},
	} {
		t.Run(answer.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
			held := &heldAnswer{rig: rig, issue: heldByAnAgentOfThePrivateProject(t, rig)}
			rig.MakePrivate(t)
			testserver.SeedMember(t, rig.Database, rig.Deps, heldAnswerReader, "full", apitest.PrivateTestProject)
			held.store(t, func(read func() []api.GoingSourceForTest) []api.GoingSourceForTest {
				return answer.take(read, func() {
					apitest.SeedExec(t, rig.Database, "the agent lets the issue go", `update issues set claimed_by = null, claimed_at = null where key = $1`, held.issue)
				}, held.issue)
			})
			if !strings.Contains(held.fields, "; claimed by: session "+agent+";") {
				t.Fatalf("the model reads %q, want the agent's name", held.fields)
			}
			if agents := held.namedAgents(t); !slices.Equal(agents, answer.agents) {
				t.Errorf("the answer stores the agents %v, want %v", agents, answer.agents)
			}
			if projects := storedAnswerProjects(t, rig.Database, held.id); !slices.Equal(projects, answer.projects) || (projects == nil) != (answer.projects == nil) {
				t.Errorf("the answer belongs to %v, want %v", projects, answer.projects)
			}
			held.requireReadable(t, "while the asker sees the agent", answer.readable)
			apitest.SeedExec(t, rig.Database, "take the project from the asker", `delete from project_access where project_key = $1 and principal = $2`, apitest.PrivateTestProject, heldAnswerReader)
			held.requireReadable(t, "once the asker lost the agent's project", answer.afterwards)
		})
	}
}

// TestAHolderWithoutAProjectCostsNoAnswer: an agent that holds an issue has no project in Dispatch, so nobody could read an
// answer that names it once something can be hidden from the asker. The model then reads no name, and the asker keeps the
// answer. Where everything is public, a full member's model reads the name.
func TestAHolderWithoutAProjectCostsNoAnswer(t *testing.T) {
	t.Parallel()
	const agent = "an-unplaced-agent"
	for _, asker := range []struct {
		name, role, project    string
		private, stored, named bool
	}{
		{name: "a full member while everything is public", role: "full", stored: true, named: true},
		{name: "a full member while another project is private", role: "full", private: true, stored: true},
		{name: "a full member, of an agent without a row", role: "full", private: true},
		{name: "a limited member, of their own agent", role: "restricted", project: apitest.BrokerTestProject, stored: true},
		{name: "a limited member, of their own agent while another project is private", role: "restricted", project: apitest.BrokerTestProject, private: true, stored: true},
	} {
		t.Run(asker.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
			held := &heldAnswer{rig: rig, issue: rig.Issue(t, apitest.BrokerTestProject, "The heron count", nil)}
			if asker.stored {
				apitest.SeedExec(t, rig.Database, "the agent", `insert into agent_sessions (id, person) values ($1, $2)`, agent, heldAnswerReader)
			}
			apitest.SeedExec(t, rig.Database, "the agent holds the issue", `update issues set claimed_at = now(),
				claimed_by = jsonb_build_object('kind', 'session', 'id', $2::text, 'owner', $3::text) where key = $1`, held.issue, agent, heldAnswerReader)
			if asker.private {
				rig.MakePrivate(t)
			}
			testserver.SeedMember(t, rig.Database, rig.Deps, heldAnswerReader, asker.role, asker.project)
			held.store(t, func(read func() []api.GoingSourceForTest) []api.GoingSourceForTest { return read() })
			if named := strings.Contains(held.fields, agent); named != asker.named || !named && !strings.Contains(held.fields, "claimed by: system "+contracts.DispatchHiddenWorkflowActorID+";") {
				t.Errorf("the model reads %q, want the agent named in it: %t", held.fields, asker.named)
			}
			if agents := held.namedAgents(t); (len(agents) != 0) != asker.named {
				t.Errorf("the answer stores the agents %v, want one: %t", agents, asker.named)
			}
			held.requireReadable(t, "after the answer", true)
		})
	}
}

// TestAnAnswerKeepsNothingOfAHolderThatItsAskerMayNotSee: the model reads that some agent holds the issue, and no name. The
// asker keeps the answer, and what is stored of it says nothing of the agent. The issue has a child in another project,
// which the text counts; the agent holds that one too, and the text does not say so.
func TestAnAnswerKeepsNothingOfAHolderThatItsAskerMayNotSee(t *testing.T) {
	t.Parallel()
	const agent, open = apitest.BrokerTestSession, "OPEN"
	for role, project := range map[string]string{"full": "", "restricted": apitest.BrokerTestProject} {
		t.Run("a "+role+" member", func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
			held := &heldAnswer{rig: rig, issue: claimedByAHiddenAgent(t, rig)}
			apitest.RequireTaken(t, "create a public project", rig.AsPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": open, "name": open}), http.StatusCreated)
			child := rig.Issue(t, open, "The heron nests", map[string]any{"parent": held.issue})
			apitest.SeedExec(t, rig.Database, "the agent holds the child too",
				`update issues set claimed_by = (select claimed_by from issues where key = $2), claimed_at = now() where key = $1`, child, held.issue)
			rig.MakePrivate(t)
			testserver.SeedMember(t, rig.Database, rig.Deps, heldAnswerReader, role, project)
			held.store(t, func(read func() []api.GoingSourceForTest) []api.GoingSourceForTest { return read() })

			want, sources, projects := "; open children: 1; ", []string{held.issue + " true", child + " true"}, []string{apitest.BrokerTestProject, open}
			if role == "restricted" {
				want, sources, projects = "; open children: 0; ", sources[:1], projects[:1]
			}
			if want += "claimed by: system " + contracts.DispatchHiddenWorkflowActorID + ";"; !strings.Contains(held.fields, want) || strings.Contains(held.fields, agent) {
				t.Fatalf("the model reads %q, want %q and no agent's name", held.fields, want)
			}
			held.requireReadable(t, "after the answer", true)
			if stored := storedAnswerProjects(t, rig.Database, held.id); !slices.Equal(stored, projects) {
				t.Errorf("the answer belongs to %v, want %v", stored, projects)
			}
			var stored []string
			var rows string
			if err := rig.Database.Pool.QueryRow(t.Context(), `select array(select item_id || ' ' || coalesce(holder_unnamed::text, '') from going_request_sources where request_id = $1 order by item_id),
				(select string_agg(to_jsonb(r)::text, ' ') from going_requests r where id = $1)
				|| (select string_agg(to_jsonb(s)::text, ' ') from going_request_sources s where request_id = $1)
				|| (select string_agg(to_jsonb(e)::text, ' ') from going_events e where request_id = $1)`, held.id).Scan(&stored, &rows); err != nil {
				t.Fatal(err)
			}
			if slices.Sort(sources); !slices.Equal(stored, sources) {
				t.Errorf("the answer stores the sources %v, want %v", stored, sources)
			}
			for _, secret := range []string{agent, apitest.PrivateTestProject} {
				if strings.Contains(rows, secret) {
					t.Errorf("the stored answer holds %q: %s", secret, rows)
				}
			}
		})
	}
}

// TestAnAnswerAboutAnIssueThatItsAskerLostIsNotStored: the search finds an issue, and the asker loses it before its text is
// read. The model has the passage that was found, so the asker gets no answer, and no row is left that waits for the name
// of an agent whom nobody read.
func TestAnAnswerAboutAnIssueThatItsAskerLostIsNotStored(t *testing.T) {
	t.Parallel()
	for name, claimed := range map[string]*string{"an agent holds it": new(`{"kind":"session","id":"` + apitest.BrokerTestSession + `"}`), "nobody holds it": nil} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
			lost := rig.Issue(t, apitest.PrivateTestProject, "The nest count", nil)
			if claimed != nil {
				apitest.SeedExec(t, rig.Database, "an agent takes the issue", `update issues set claimed_by = $2::jsonb, claimed_at = now() where key = $1`, lost, *claimed)
			}
			rig.MakePrivate(t)
			testserver.SeedMember(t, rig.Database, rig.Deps, heldAnswerReader, "full", "")
			ctx := rig.Served.RequestContext(core.WithRequestViewer(t.Context(), model.BrowserActor(heldAnswerReader)))
			viewer, err := rig.Served.RequestViewer(ctx)
			if err != nil {
				t.Fatal(err)
			}
			request, err := api.ServerRecordGoingRequestForTest(rig.Served, ctx, model.BrowserActor(heldAnswerReader).Recorded(), apitest.BrokerTestProject, "How many nests are there?")
			if err != nil {
				t.Fatal(err)
			}
			hits := []going.Hit{{Kind: "issue", ID: lost, Href: "/issues/" + lost, Snippet: "The nest count"}}
			texts, read, _, err := api.GoingItemTextProtectedForTest(ctx, rig.Served.Deps.Store.Pool, viewer, hits, contracts.GoingHitRuneMax)
			if err != nil || len(read) != 0 {
				t.Fatalf("the text of the lost issue gives the sources %v, %v, want none", read, err)
			}
			refused := api.ServerRecordGoingSourcesForTest(rig.Served, ctx, request.ID, hits, texts, read)
			var stored int
			if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*) from going_request_sources where request_id = $1`, request.ID).Scan(&stored); err != nil {
				t.Fatal(err)
			}
			if refused == nil || stored != 0 {
				t.Errorf("the save answers %v and leaves %d sources, want it refused with none", refused, stored)
			}
		})
	}
}
