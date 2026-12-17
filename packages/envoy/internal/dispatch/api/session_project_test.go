package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// sessionRow is a session's own row as agent_sessions holds it.
type sessionRow struct {
	project *string
	listed  []string
	at      *time.Time
}

// readSessionRow reads session's row of agent_sessions, and whether there is one.
func readSessionRow(t *testing.T, database *store.Store, session string) (sessionRow, bool) {
	t.Helper()
	var row sessionRow
	err := database.Pool.QueryRow(context.Background(),
		`select project_key, listed_projects, listed_at from agent_sessions where id = $1`, session).Scan(&row.project, &row.listed, &row.at)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return sessionRow{}, false
		}
		t.Fatalf("read the row of session %s: %v", session, err)
	}
	return row, true
}

// seedSessionProjects makes the projects a token of these tests names, beside the server's own.
func seedSessionProjects(t *testing.T, database *store.Store, keys ...string) {
	t.Helper()
	for _, key := range keys {
		if _, err := database.Pool.Exec(context.Background(),
			`insert into projects (key, name, default_assignee) values ($1, $1, 'alice') on conflict (key) do nothing`, key); err != nil {
			t.Fatalf("make project %s: %v", key, err)
		}
	}
}

// presentWhoami presents token on GET /api/v1/whoami, a route every live credential reaches,
// failing t unless it is answered 200.
func presentWhoami(t *testing.T, rig *brokerTokenRig, caller *brokerCaller, token string) {
	t.Helper()
	if response := rig.serve(caller.presenting(t, http.MethodGet, "/api/v1/whoami", token, nil)); response.Code != http.StatusOK {
		t.Fatalf("whoami under %s: status=%d body=%s", token, response.Code, response.Body.String())
	}
}

// TestANamedTokenGivesItsSessionItsProject: a broker token scoped to one named project gives the
// session it proves that project on its first request (agent_sessions, recordSessionProject), with
// the token's list, and GET /api/v1/agents answers it as the session's project; a limited member's
// token whose list names one project gives its session that project too, a full member's such
// token gives none, and a token held to no project writes a row with none. The session's second
// request on one token writes nothing (its row's listed_at, set aside, stays), and a new token with
// another list writes that list.
//
// Control: recordSessionProject not called from brokerTokenActor fails it at the first row's read.
func TestANamedTokenGivesItsSessionItsProject(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRig(t)
	seedSessionProjects(t, rig.database, brokerTestProject, "SOLO")
	if _, err := rig.database.Pool.Exec(context.Background(), `
		insert into people (email, member_kind) values ('carol', 'restricted'), ('dave', 'full')
		on conflict (email) do update set member_kind = excluded.member_kind`); err != nil {
		t.Fatalf("seed a limited and a full member: %v", err)
	}
	caller := newBrokerCaller(t)

	rig.broker.Says("named-token", liveNamedToken(caller.jkt))
	presentWhoami(t, rig, caller, "named-token")
	row, ok := readSessionRow(t, rig.database, brokerTestSession)
	if !ok || row.project == nil || *row.project != brokerTestProject {
		t.Fatalf("after a named token's first request agent_sessions holds %v (a row: %t) for %s, want project %s", row.project, ok, brokerTestSession, brokerTestProject)
	}
	if !slices.Equal(row.listed, []string{brokerTestProject}) {
		t.Errorf("the session's listed projects are %v, want the token's list %v", row.listed, []string{brokerTestProject})
	}

	// The second request on the same token writes nothing: the row's listed_at, set aside by
	// hand, stays where it was put.
	setAside := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	if _, err := rig.database.Pool.Exec(context.Background(), `update agent_sessions set listed_at = $2 where id = $1`, brokerTestSession, setAside); err != nil {
		t.Fatalf("set the row's listed_at aside: %v", err)
	}
	presentWhoami(t, rig, caller, "named-token")
	if row, _ := readSessionRow(t, rig.database, brokerTestSession); row.at == nil || !row.at.Equal(setAside) {
		t.Errorf("the session's second request on one token moved its row's listed_at to %v, want it left at %v: a process writes a session's row once per token", row.at, setAside)
	}
	// A new token with another list writes again, and its list replaces the row's.
	widened := liveNamedToken(caller.jkt)
	widened.ProjectScope, widened.Projects = ciphertoken.ProjectScopePerson, []string{brokerTestProject, "SOLO"}
	rig.broker.Says("person-token", widened)
	presentWhoami(t, rig, caller, "person-token")
	if row, _ := readSessionRow(t, rig.database, brokerTestSession); !slices.Equal(row.listed, []string{brokerTestProject, "SOLO"}) || row.at == nil || row.at.Equal(setAside) {
		t.Errorf("a new token's list wrote listed %v at %v, want %v at a new time", row.listed, row.at, []string{brokerTestProject, "SOLO"})
	}

	// A later token whose list is the one an earlier token wrote still writes: the memory holds
	// one state per session, the newest, not every state the session ever had.
	rig.broker.Says("narrowed-token", liveNamedToken(caller.jkt))
	presentWhoami(t, rig, caller, "narrowed-token")
	if row, _ := readSessionRow(t, rig.database, brokerTestSession); !slices.Equal(row.listed, []string{brokerTestProject}) {
		t.Errorf("a token listing one project after one listing two left the session's listed projects %v, want the newest token's list [%s]",
			row.listed, brokerTestProject)
	}

	// A token naming a project Dispatch does not hold is refused by the row's foreign key, and the
	// refusal is not remembered: once the project exists, the next request writes the row.
	unknown := liveNamedToken(caller.jkt)
	unknown.Session, unknown.Projects = "ses_late_project", []string{"LATE"}
	rig.broker.Says("late-token", unknown)
	presentWhoami(t, rig, caller, "late-token")
	if _, ok := readSessionRow(t, rig.database, "ses_late_project"); ok {
		t.Errorf("a token naming the project LATE, which no project row holds, wrote a row for ses_late_project")
	}
	seedSessionProjects(t, rig.database, "LATE")
	presentWhoami(t, rig, caller, "late-token")
	if row, ok := readSessionRow(t, rig.database, "ses_late_project"); !ok || row.project == nil || *row.project != "LATE" {
		t.Errorf("after LATE was made, ses_late_project holds %v (a row: %t), want LATE: a refused write is not remembered as written", row.project, ok)
	}

	for _, member := range []struct {
		person, session string
		limited         bool
	}{
		{"carol", "ses_limited_member", true},
		{"dave", "ses_full_member", false},
	} {
		token := personScopedTokenAnswer(caller.jkt)
		token.Person, token.Session, token.Projects = member.person, member.session, []string{"SOLO"}
		rig.broker.Says("token-of-"+member.person, token)
		presentWhoami(t, rig, caller, "token-of-"+member.person)
		row, ok := readSessionRow(t, rig.database, member.session)
		switch {
		case !ok:
			t.Errorf("%s's token listing SOLO alone wrote no row for %s", member.person, member.session)
		case member.limited && (row.project == nil || *row.project != "SOLO"):
			t.Errorf("a limited member's token listing SOLO alone gave %s the project %v, want SOLO", member.session, row.project)
		case !member.limited && row.project != nil:
			t.Errorf("a full member's token listing SOLO alone gave %s the project %s, want none: only a limited member's token is held to its one project", member.session, *row.project)
		}
	}

	none := serviceOnlyToken(caller.jkt)
	none.Session = "ses_no_project"
	rig.broker.Says("service-token", none)
	presentWhoami(t, rig, caller, "service-token")
	if row, ok := readSessionRow(t, rig.database, "ses_no_project"); !ok || row.project != nil {
		t.Errorf("a token held to no project wrote %v (a row: %t), want a row with no project", row.project, ok)
	}

	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`[{"session_id":"` + brokerTestSession + `","title":"worker","last_seen":200},{"session_id":"ses_no_project","title":"other","last_seen":100}]`))
	}))
	defer listener.Close()
	response := dispatchRequest(t, agentsHandlerWithStore(t, listener.URL, rig.database), http.MethodGet, "/api/v1/agents", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/agents: status %d: %s", response.Code, response.Body.String())
	}
	rows := decodeBody[[]map[string]any](t, response)
	projects := map[any]any{}
	for _, agent := range rows {
		projects[agent["session_id"]] = agent["project"]
	}
	if projects[brokerTestSession] != brokerTestProject {
		t.Errorf("GET /api/v1/agents answers %s's project as %v, want %s", brokerTestSession, projects[brokerTestSession], brokerTestProject)
	}
	project, listed := projects["ses_no_project"]
	switch {
	case !listed:
		t.Errorf("GET /api/v1/agents lists no row for ses_no_project, so its project reads absent for want of a row, which is no reading of a session of no project")
	case project != nil:
		t.Errorf("GET /api/v1/agents answers a session of no project with the project %v, want none", project)
	}
}

// TestASessionKeepsItsFirstProject: once a token held to one project has given a session that
// project, a later token held to another project changes it not, while its list still becomes the
// row's.
//
// Control: the upsert's coalesce of the stored project removed fails it on the project read.
func TestASessionKeepsItsFirstProject(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRig(t)
	seedSessionProjects(t, rig.database, brokerTestProject, "OTHER")
	caller := newBrokerCaller(t)

	rig.broker.Says("first-token", liveNamedToken(caller.jkt))
	presentWhoami(t, rig, caller, "first-token")
	moved := liveNamedToken(caller.jkt)
	moved.Projects = []string{"OTHER"}
	rig.broker.Says("second-token", moved)
	presentWhoami(t, rig, caller, "second-token")

	row, ok := readSessionRow(t, rig.database, brokerTestSession)
	if !ok || row.project == nil || *row.project != brokerTestProject {
		t.Fatalf("after a token naming OTHER, %s holds the project %v (a row: %t), want its first, %s", brokerTestSession, row.project, ok, brokerTestProject)
	}
	if !slices.Equal(row.listed, []string{"OTHER"}) {
		t.Errorf("after a token listing OTHER, %s's listed projects are %v, want the newest token's list [OTHER]", brokerTestSession, row.listed)
	}
}

// TestTheNewestTokenListsTheSessionAcrossServers: two servers on one store record one session's
// tokens, each token on the server its turn names. Server A records a narrow token (one project),
// server B a wide token the broker issued later (two projects), and server A a narrow token issued
// later still: the row then lists the newest token's narrow list, though server A had already
// written that list once, and each server's memory names only its own tokens. A token issued
// before the newest, reaching server B last, changes nothing. And a token's second request, on the
// server that wrote it, writes nothing.
//
// Control: the row's write without its newest-token condition lets the late older token's wide
// list replace the newest token's.
func TestTheNewestTokenListsTheSessionAcrossServers(t *testing.T) {
	t.Parallel()
	first := newBrokerTokenRig(t)
	seedSessionProjects(t, first.database, brokerTestProject, "SOLO")
	secondHandler, _, _, _ := newRegisteredTestServer(t, testServerOptions{store: first.database, brokerTokens: stubBrokerTokens(t, first.broker)})
	second := &brokerTokenRig{handler: secondHandler, database: first.database, broker: first.broker}
	caller := newBrokerCaller(t)
	issued := time.Now()
	token := func(name string, at time.Duration, projects ...string) string {
		answer := liveNamedTokenAt(caller.jkt, issued.Add(at))
		answer.ProjectScope, answer.Projects = ciphertoken.ProjectScopePerson, projects
		first.broker.Says(name, answer)
		return name
	}
	listed := func(after string, want ...string) {
		t.Helper()
		if row, ok := readSessionRow(t, first.database, brokerTestSession); !ok || !slices.Equal(row.listed, want) {
			t.Errorf("after %s the session's row lists %v (a row: %t), want %v", after, row.listed, ok, want)
		}
	}

	presentWhoami(t, first, caller, token("narrow-1", 0, brokerTestProject))
	listed("server A's first narrow token", brokerTestProject)
	presentWhoami(t, second, caller, token("wide", time.Minute, brokerTestProject, "SOLO"))
	listed("server B's later wide token", brokerTestProject, "SOLO")
	presentWhoami(t, first, caller, token("narrow-2", 2*time.Minute, brokerTestProject))
	listed("server A's newest narrow token, a list server A had written before", brokerTestProject)

	// The newest token's second request, on the server that wrote it, writes nothing.
	setAside := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	if _, err := first.database.Pool.Exec(context.Background(), `update agent_sessions set listed_at = $2 where id = $1`, brokerTestSession, setAside); err != nil {
		t.Fatalf("set the row's listed_at aside: %v", err)
	}
	presentWhoami(t, first, caller, "narrow-2")
	if row, _ := readSessionRow(t, first.database, brokerTestSession); row.at == nil || !row.at.Equal(setAside) {
		t.Errorf("the newest token's second request moved the row's listed_at to %v, want it left at %v: a process writes a session's row once per token", row.at, setAside)
	}

	presentWhoami(t, second, caller, token("late-older", 30*time.Second, brokerTestProject, "SOLO"))
	listed("a token issued before the newest, reaching server B last", brokerTestProject)
}
