package api

import (
	"maps"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestASkippedUseHidesTheSessionOnceItsProjectIsPrivate: while everything is public, a request goes on although the use
// of its session was not recorded. The session gets the project when that process tries again, and once the project is
// private, a member outside it does not read the session. Where the process ended before that, the use is lost, and the
// session counts as one whose projects are not all known.
func TestASkippedUseHidesTheSessionOnceItsProjectIsPrivate(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, atHub(t, ""))
	seedSessionProjects(t, database, "OPEN", "LATER")
	seedExec(t, database, "the deployment has no broker to hear", `update session_use_state set broker_configured = false`)
	issues := map[string]string{}
	tokens := map[string]string{}
	for _, project := range []string{"OPEN", "LATER"} {
		issues[project] = createProjectIssue(t, handler, project, "An issue that sessions write on", "")
		tokens[project] = mintPersonalToken(t, handler, "alice", "agent of "+project, nil, project).Token
	}
	uses := func(session, project string) {
		t.Helper()
		requireTaken(t, session+" writes on "+project, agentRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issues[project]+"/comments",
			map[string]any{"body": "Words of an agent.", "actor": model.Actor{Kind: "session", ID: session}}, tokens[project]), http.StatusCreated)
	}
	const recorded, lost, retried = "ses_recorded", "ses_never_recorded", "ses_recorded_before"
	uses(recorded, "OPEN")
	uses(retried, "OPEN")
	mend := breakSessionUse(t, database, useCommitRefused, "")
	defer mend()
	uses(lost, "LATER")
	uses(retried, "LATER")
	mend()
	service := served.deps.SessionUses
	requireComplete := func(when string, want bool) {
		t.Helper()
		if complete, err := service.Complete(t.Context(), database.Pool); err != nil || complete != want {
			t.Errorf("the uses count as complete %s: %t (%v), want %t", when, complete, err, want)
		}
	}
	maps.DeleteFunc(service.pending, func(_ string, use *pendingSessionUse) bool { return use.session == lost })
	if len(service.pending) != 1 {
		t.Fatalf("%d uses wait for another try, want the one of %s", len(service.pending), retried)
	}

	storetest.TurnRowSecurityOn(t, database)
	seedMember(t, database, served.deps, "bob", "full", "")
	seedExec(t, database, "make the later project private", `update projects set visibility = 'private', owner = 'alice' where key = 'LATER'`)
	uses(lost, "OPEN")
	requireComplete("while one waits for another try", false)
	service.RetryPending(t.Context())
	requireComplete("once it is recorded", true)
	viewer, err := access.Resolve(store.WithSystemWork(t.Context()), database.Pool, model.BrowserActor("bob"))
	if err != nil {
		t.Fatal(err)
	}
	for session, want := range map[string]bool{recorded: true, retried: false} {
		var reads bool
		if err := database.Pool.QueryRow(t.Context(), `select `+access.SessionContentClause("$1::text", "$2"), session, access.VisibilityArgument(viewer)).Scan(&reads); err != nil {
			t.Fatal(err)
		}
		if reads != want {
			t.Errorf("a member outside the private project reads %s: %t, want %t", session, reads, want)
		}
	}
	for session, want := range map[string]bool{recorded: false, lost: true, retried: false} {
		var unknown bool
		if err := database.Pool.QueryRow(t.Context(), `select projects_unknown from session_use_facts($1)`, session).Scan(&unknown); err != nil {
			t.Fatal(err)
		}
		if unknown != want {
			t.Errorf("a project of %s can be missing: %t, want %t", session, unknown, want)
		}
	}
}
