package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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
	// Each token the broker answers for carries the iat it was minted at, which the row orders by.
	minted := time.Now().Truncate(time.Second)
	named := liveNamedToken(caller.jkt)
	named.IssuedAt = brokerIssuedAt(minted)
	rig.broker.Says("named-token", named)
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
	widened.IssuedAt = brokerIssuedAt(minted.Add(time.Minute))
	rig.broker.Says("person-token", widened)
	presentWhoami(t, rig, caller, "person-token")
	if row, _ := readSessionRow(t, rig.database, brokerTestSession); !slices.Equal(row.listed, []string{brokerTestProject, "SOLO"}) || row.at == nil || row.at.Equal(setAside) {
		t.Errorf("a new token's list wrote listed %v at %v, want %v at a new time", row.listed, row.at, []string{brokerTestProject, "SOLO"})
	}

	narrowed := liveNamedToken(caller.jkt)
	narrowed.IssuedAt = brokerIssuedAt(minted.Add(2 * time.Minute))
	rig.broker.Says("narrowed-token", narrowed)
	presentWhoami(t, rig, caller, "narrowed-token")
	if row, _ := readSessionRow(t, rig.database, brokerTestSession); !slices.Equal(row.listed, []string{brokerTestProject}) {
		t.Errorf("a token listing one project after one listing two left the session's listed projects %v, want the newest token's list [%s]",
			row.listed, brokerTestProject)
	}

	// A token naming a project Dispatch does not hold is refused by the row's foreign key, and the
	// refusal is not remembered: once the project exists, the next request writes the row.
	unknown := liveNamedToken(caller.jkt)
	unknown.Session, unknown.Projects = "ses_late_project", []string{"LATE"}
	unknown.IssuedAt = brokerIssuedAt(minted.Add(3 * time.Minute))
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

func TestALimitedMembersSingleProjectTokenGivesItsSessionItsProject(t *testing.T) {
	t.Parallel()
	const session = "ses_bob1"
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`[{"session_id":"ses_bob1","title":"worker","last_seen":200}]`))
	}))
	defer listener.Close()
	rig := newBrokerTokenRigOn(t, testServerOptions{envoyURL: listener.URL})
	issue := createInteractionIssue(t, rig.handler, "PRIV", "Private work", "A spec")
	seedSessionProjects(t, rig.database, "PUB")
	seedMember(t, rig.database, rig.deps, "bob", string(model.MemberRestricted), "PRIV")
	seedMember(t, rig.database, rig.deps, "bob", string(model.MemberRestricted), "PUB")
	accessWrite(t, rig.database, "make PRIV private", func(tx pgx.Tx) error {
		_, _, err := access.SetVisibility(t.Context(), tx, rig.deps.Events, "PRIV", model.ProjectPrivate, model.Actor{Kind: "user", ID: "alice"})
		return err
	})

	mint := func(t *testing.T, person, name string, projects ...string) string {
		t.Helper()
		res := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v2/me/agent-tokens", map[string]any{
			"name": name, "scopes": []string{model.ScopePerson}, "projects": projects,
		}, person)
		if res.Code != http.StatusCreated {
			t.Fatalf("mint %s's token listing %v: %d %s", person, projects, res.Code, res.Body.String())
		}
		return decodeBody[agentTokenResponse](t, res).Token
	}
	post := func(t *testing.T, token, session, query string) *httptest.ResponseRecorder {
		t.Helper()
		return agentRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments"+query, map[string]any{
			"body":  "The session's own comment.",
			"actor": map[string]any{"kind": "session", "id": session, "proven": true, "project": "PUB"},
		}, token)
	}
	comment := func(t *testing.T, token, session string) string {
		t.Helper()
		res := post(t, token, session, "")
		if res.Code != http.StatusCreated {
			t.Fatalf("post a comment as %s: %d %s", session, res.Code, res.Body.String())
		}
		return decodeBody[struct {
			ID string `json:"id"`
		}](t, res).ID
	}
	bob := mint(t, "bob", "one project", "PRIV")
	t.Run("limited member lists one project", func(t *testing.T) {
		id := comment(t, bob, session)
		row, ok := readSessionRow(t, rig.database, session)
		if !ok || row.project == nil || *row.project != "PRIV" || !slices.Equal(row.listed, []string{"PRIV"}) || row.at == nil {
			t.Fatalf("agent_sessions[%s] = %+v (found %t), want project PRIV and its recorded list [PRIV]", session, row, ok)
		}
		author := storedAuthor(t, rig.database, id)
		if author.Kind != "session" || author.ID != session || author.Owner == nil || *author.Owner != "bob" ||
			author.Project != nil || author.Proven || author.Act != nil {
			t.Errorf("stored comment author = %+v, want bob's named session without project, proof, or act", author)
		}
		res := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/agents", nil, "alice")
		if res.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/agents: %d %s", res.Code, res.Body.String())
		}
		agents := decodeBody[[]map[string]any](t, res)
		if len(agents) != 1 || agents[0]["session_id"] != session || agents[0]["project"] != "PRIV" {
			t.Errorf("GET /api/v1/agents = %v, want %s with project PRIV", agents, session)
		}
	})
	t.Run("limited member lists two projects", func(t *testing.T) {
		const named = "ses_bob2"
		comment(t, mint(t, "bob", "two projects", "PRIV", "PUB"), named)
		if row, ok := readSessionRow(t, rig.database, named); ok {
			t.Errorf("agent_sessions[%s] = %+v, want no row for a token listing two projects", named, row)
		}
	})
	t.Run("full member lists one project", func(t *testing.T) {
		const named = "ses_alice1"
		comment(t, mint(t, "alice", "one project", "PRIV"), named)
		if row, ok := readSessionRow(t, rig.database, named); ok {
			t.Errorf("agent_sessions[%s] = %+v, want no row for a full member", named, row)
		}
	})
	t.Run("an as-of request places nothing", func(t *testing.T) {
		const named = "ses_bob_as_of"
		res := post(t, bob, named, "?as_of=1")
		if res.Code != http.StatusBadRequest || decodeBody[refusalAnswer](t, res).Code != "AS_OF_NOT_SERVED" {
			t.Fatalf("as-of comment: %d %s, want 400 AS_OF_NOT_SERVED", res.Code, res.Body.String())
		}
		if row, ok := readSessionRow(t, rig.database, named); ok {
			t.Errorf("agent_sessions[%s] = %+v, want no row from an as-of request", named, row)
		}
	})
	t.Run("broker already placed the session", func(t *testing.T) {
		const named = "ses_pub"
		caller := newBrokerCaller(t)
		answer := liveNamedToken(caller.jkt)
		answer.Session, answer.Projects = named, []string{"PUB"}
		answer.IssuedAt = brokerIssuedAt(time.Now())
		rig.broker.Says("pub-placement", answer)
		presentWhoami(t, rig, caller, "pub-placement")
		before, ok := readSessionRow(t, rig.database, named)
		if !ok || before.project == nil || *before.project != "PUB" || !slices.Equal(before.listed, []string{"PUB"}) || before.at == nil {
			t.Fatalf("broker did not place %s in PUB before bob's request: %+v (found %t)", named, before, ok)
		}
		comment(t, bob, named)
		after, ok := readSessionRow(t, rig.database, named)
		if !ok || after.project == nil || *after.project != "PUB" || !slices.Equal(after.listed, []string{"PUB"}) ||
			after.at == nil || !after.at.Equal(*before.at) {
			t.Errorf("bob's PRIV token changed the broker's PUB placement of %s: before %+v, after %+v (found %t)", named, before, after, ok)
		}
	})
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
	minted := time.Now().Truncate(time.Second)

	first := liveNamedToken(caller.jkt)
	first.IssuedAt = brokerIssuedAt(minted)
	rig.broker.Says("first-token", first)
	presentWhoami(t, rig, caller, "first-token")
	moved := liveNamedToken(caller.jkt)
	moved.Projects = []string{"OTHER"}
	moved.IssuedAt = brokerIssuedAt(minted.Add(time.Minute))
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
// tokens, each on the server its turn names, and the row keeps the token the broker minted last,
// by the `iat` its answer carries (`oauthwire.Introspection.IssuedAt`). Server A records a narrow
// token (one project), server B a wide token minted a minute later, and server A a narrow token
// minted later still: the row then lists the newest token's narrow list, though server A had
// written that list once already and each server's memory names only its own tokens. A token
// minted before the newest, reaching server B last, changes nothing. A token's second request, on
// the server that wrote it, writes nothing.
//
// Each token here expires an hour after the same instant, so none of it turns on the expiry; the
// cases that the expiry would read wrong are TestTheSessionsListIgnoresTheTokensExpiry's.
//
// Control: the row's write without its newest-token condition
// (public.dispatch_session_token_is_newer) lets the late older token's wide list replace the
// newest token's.
func TestTheNewestTokenListsTheSessionAcrossServers(t *testing.T) {
	t.Parallel()
	first := newBrokerTokenRig(t)
	seedSessionProjects(t, first.database, brokerTestProject, "SOLO")
	secondHandler, _, _, _ := newRegisteredTestServer(t, testServerOptions{store: first.database, brokerTokens: stubBrokerTokens(t, first.broker)})
	second := &brokerTokenRig{handler: secondHandler, database: first.database, broker: first.broker}
	caller := newBrokerCaller(t)
	lives := time.Now()
	token := func(name string, minted time.Duration, projects ...string) string {
		answer := liveNamedTokenAt(caller.jkt, lives)
		answer.ProjectScope, answer.Projects = ciphertoken.ProjectScopePerson, projects
		answer.IssuedAt = brokerIssuedAt(lives.Add(minted))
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
	listed("server B's token, minted later", brokerTestProject, "SOLO")
	presentWhoami(t, first, caller, token("narrow-2", 2*time.Minute, brokerTestProject))
	listed("server A's newest token, whose list server A had written before", brokerTestProject)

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
	listed("a token minted before the newest, reaching server B last", brokerTestProject)
}

// brokerIssuedAt is an answer's `iat` for a token the broker minted at that instant: seconds since
// the epoch to the millisecond, as cipher/oauth's introspect writes it.
func brokerIssuedAt(minted time.Time) float64 {
	return float64(minted.UTC().UnixMilli()) / 1000
}

// TestTheSessionsListIgnoresTheTokensExpiry: the row keeps the token minted last whatever the
// tokens' expiries say, which an order by expiry would read wrong, and it keeps a token's list
// through an exact tie and an answer with no `iat` the same way on every server.
//
//   - Two tokens expiring within one second of each other, minted a millisecond apart, the newer
//     one arriving first: the row keeps it, where an order by whole-second expiry, which cannot
//     tell them apart, lets the older one replace it.
//   - A token minted later that lives a minute, after one minted earlier that lives an hour: the
//     row takes the newer one, where an order by expiry would keep the older.
//   - Two tokens with the same `iat`: the digest of the token decides, so both servers keep the
//     same one whichever order they see them in.
//   - A token whose answer carries no `iat`, which a broker built before
//     `oauthwire.Introspection.IssuedAt` sends: it fills a row with no list, and over a row that
//     holds one it writes nothing, so no order is guessed.
//
// Controls: an order by expiry (the session row's write at 815c9254, `exp >=` the stored one)
// fails the first two cases and the tie with the greater digest first; the newest-token condition
// always true fails the tie and lets the token with no `iat` replace a list.
func TestTheSessionsListIgnoresTheTokensExpiry(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRig(t)
	seedSessionProjects(t, rig.database, brokerTestProject, "SOLO")
	secondHandler, _, _, _ := newRegisteredTestServer(t, testServerOptions{store: rig.database, brokerTokens: stubBrokerTokens(t, rig.broker)})
	second := &brokerTokenRig{handler: secondHandler, database: rig.database, broker: rig.broker}
	caller := newBrokerCaller(t)
	base := time.Now().Truncate(time.Second)
	// A token named, minted at an instant, living for a while, listing projects.
	token := func(name string, minted time.Time, lives time.Duration, projects ...string) string {
		answer := liveNamedTokenAt(caller.jkt, base)
		answer.ProjectScope, answer.Projects = ciphertoken.ProjectScopePerson, projects
		answer.ExpiresAt = minted.Add(lives).Unix()
		answer.IssuedAt = brokerIssuedAt(minted)
		rig.broker.Says(name, answer)
		return name
	}
	listed := func(after string, want ...string) {
		t.Helper()
		if row, ok := readSessionRow(t, rig.database, brokerTestSession); !ok || !slices.Equal(row.listed, want) {
			t.Errorf("after %s the session's row lists %v (a row: %t), want %v", after, row.listed, ok, want)
		}
	}
	forget := func() {
		t.Helper()
		if _, err := rig.database.Pool.Exec(context.Background(), `delete from agent_sessions where id = $1`, brokerTestSession); err != nil {
			t.Fatalf("clear the session's row: %v", err)
		}
	}

	// Two tokens whose expiries fall in one second, minted a millisecond apart, the newer one
	// presented first: an order by expiry cannot tell them apart and lets the older one, arriving
	// second, replace the newer one's list; the order by iat keeps the newer one's.
	newer := token("same-second-newer", base.Add(time.Millisecond), time.Hour-time.Millisecond, brokerTestProject)
	older := token("same-second-older", base, time.Hour, brokerTestProject, "SOLO")
	presentWhoami(t, rig, caller, newer)
	presentWhoami(t, rig, caller, older)
	listed("two tokens expiring in one second, the one minted a millisecond earlier arriving second", brokerTestProject)

	// A token minted later that lives a minute, after one minted earlier that lives an hour.
	forget()
	presentWhoami(t, rig, caller, token("long-lived", base, time.Hour, brokerTestProject, "SOLO"))
	presentWhoami(t, rig, caller, token("short-lived", base.Add(time.Minute), time.Minute, brokerTestProject))
	listed("a newer token that lives a minute after an older one that lives an hour", brokerTestProject)

	// Two tokens with the same iat: the digest decides, the same way on both servers. Each
	// ordering takes its own pair of tokens, since a server writes a session's row once per token
	// and would pass over a token it had already served.
	tie := base.Add(2 * time.Minute)
	for _, order := range []struct {
		name          string
		lower, higher string
		first         *brokerTokenRig
	}{
		{"the greater digest second", "tie-a-aaa", "tie-a-zzz", rig},
		{"the greater digest first", "tie-b-aaa", "tie-b-zzz", second},
	} {
		forget()
		lower, higher := order.lower, order.higher
		if tokenDigest(lower) > tokenDigest(higher) {
			lower, higher = higher, lower
		}
		token(lower, tie, time.Hour, brokerTestProject, "SOLO")
		token(higher, tie, time.Hour, brokerTestProject)
		if order.first == rig {
			presentWhoami(t, rig, caller, lower)
			presentWhoami(t, second, caller, higher)
		} else {
			presentWhoami(t, second, caller, higher)
			presentWhoami(t, rig, caller, lower)
		}
		listed("an exact tie, "+order.name, brokerTestProject)
	}

	// A token whose answer carries no iat fills an empty row and replaces no list.
	forget()
	noIat := liveNamedTokenAt(caller.jkt, base)
	noIat.ProjectScope, noIat.Projects = ciphertoken.ProjectScopePerson, []string{brokerTestProject, "SOLO"}
	rig.broker.Says("no-iat", noIat)
	presentWhoami(t, rig, caller, "no-iat")
	listed("a token with no iat over a row with no list", brokerTestProject, "SOLO")
	presentWhoami(t, second, caller, token("minted", base.Add(3*time.Minute), time.Hour, brokerTestProject))
	listed("a token with an iat over a list a token with none wrote", brokerTestProject)
	widerNoIat := noIat
	widerNoIat.Projects = []string{brokerTestProject, "SOLO"}
	rig.broker.Says("no-iat-again", widerNoIat)
	presentWhoami(t, rig, caller, "no-iat-again")
	listed("a token with no iat over a list a minted token wrote", brokerTestProject)
}

// TestAnApproveOnlyTokenLeavesTheSessionsListAlone: the token the broker mints for a person's
// approve grant names no project (cipher/oauth's grantApprove drops the sign-in's projects), and
// the broker mints a new one through the grant's life, each newer by `iat` than the tokens that
// carry the session's real list. recordSessionProject therefore skips it as it skips a read-only
// credential, and the session keeps the list its ordinary token wrote.
//
// The ordinary token is the person-scoped token of the same session, the box's own, which the
// approve-only token stands beside in production; it is not a named token, so the control that
// stops recordSessionProject for named tokens leaves this test's first write in place. The
// recorder runs where a broker token is resolved (brokerTokenActor), before the route's own
// approve-only refusal, so the route the token is presented on decides nothing here.
//
// Control: `credential.ApproveOnly` taken out of recordSessionProject's skip empties the
// session's listed projects.
func TestAnApproveOnlyTokenLeavesTheSessionsListAlone(t *testing.T) {
	t.Parallel()
	rig := newApproveOnlyRig(t, testServerOptions{})
	seedSessionProjects(t, rig.database, brokerTestProject)
	minted := time.Now().Truncate(time.Second)

	ordinary := personScopedTokenAnswer(rig.caller.jkt)
	ordinary.Projects = []string{brokerTestProject}
	ordinary.IssuedAt = brokerIssuedAt(minted)
	rig.broker.Says(rig.person, ordinary)
	presentWhoami(t, rig.brokerTokenRig, rig.caller, rig.person)
	row, ok := readSessionRow(t, rig.database, brokerTestSession)
	if !ok || !slices.Equal(row.listed, []string{brokerTestProject}) || row.at == nil {
		t.Fatalf("after the person-scoped token's request %s lists %v at %v (a row: %t), want [%s]",
			brokerTestSession, row.listed, row.at, ok, brokerTestProject)
	}

	approve := approveOnlyAnswer(rig.caller.jkt)
	approve.IssuedAt = brokerIssuedAt(minted.Add(time.Minute))
	rig.broker.Says(rig.approveOnly, approve)
	response := rig.send(t, rig.approveOnly, http.MethodGet, "/api/v1/whoami", nil)
	after, ok := readSessionRow(t, rig.database, brokerTestSession)
	switch {
	case !ok:
		t.Fatalf("the approve-only token's request (answered %d) left %s no row at all", response.Code, brokerTestSession)
	case !slices.Equal(after.listed, []string{brokerTestProject}):
		t.Errorf("after the approve-only token's request (answered %d) %s lists %v, want the person-scoped token's list [%s]: a token of no project writes no list",
			response.Code, brokerTestSession, after.listed, brokerTestProject)
	case (after.project == nil) != (row.project == nil) || (after.project != nil && *after.project != *row.project):
		t.Errorf("the approve-only token's request (answered %d) changed %s's project from %v to %v",
			response.Code, brokerTestSession, row.project, after.project)
	case after.at == nil || !after.at.Equal(*row.at):
		t.Errorf("the approve-only token's request moved %s's listed_at from %v to %v, want it where the person-scoped token left it",
			brokerTestSession, row.at, after.at)
	}
}

// tokenDigest is the digest recordSessionProject keys a token by: the hex SHA-256 of the token the
// request presents, which the rigs here present as the token's own name.
func tokenDigest(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}
