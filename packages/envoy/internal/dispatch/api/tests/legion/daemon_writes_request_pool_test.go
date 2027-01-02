//go:build testhooks

package legion_test

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const legionWriteRowsSQL = `
	select 'handoff ' || to_jsonb(held)::text from handoffs held where issue_key = $1
	union all select 'setting ' || to_jsonb(held)::text from legion_settings held
	union all select 'cursor ' || to_jsonb(held)::text from legion_event_cursors held
	union all select 'part ' || to_jsonb(held)::text from legion_event_parts held
	union all select 'event ' || (to_jsonb(held) - '{id,seq,published_at,attempt_count,next_attempt_at,published_destinations}'::text[])::text
		from events held where issue_key = $1 and type = 'handoff.recorded'
	order by 1`

// TestLegionWritesStoreTheSameInEachStateOfRowSecurity records the handoffs of a public issue, and names and removes the daemon
// of its project, beside a request pool: with row security off, with it off and members limited, and with it on. A full member
// outside the private project and the project's own daemon get the same answers and leave the same rows in all three, and a
// limited member of the project does as that full member; a repeat of a handoff gets its first answer and stores nothing. A write
// for a project that its writer doesn't see gets one refusal in every state, whoever the writer is, and stores nothing. At the
// end rows are hidden from the role of requests. A handoff still gets the number after the hidden one. No other write finds its
// hidden row: none was read or written as the owner.
func TestLegionWritesStoreTheSameInEachStateOfRowSecurity(t *testing.T) {
	t.Parallel()
	const (
		public, private     = apitest.BrokerTestProject, apitest.PrivateTestProject
		outsider            = apitest.UnlistedPerson
		inPublic, inPrivate = "dave@example.com", "carol@example.com"
		ownDaemon           = "the public project's own daemon"
		body                = `{"note":"One store for every answer","waits_for":["a review"]}`
		before, moved       = "https://before.invalid", "https://moved.invalid"
	)
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{
		Register: testserver.BesideRequests(t, roles.Load, storetest.RequestAsReleased, api.RegisterForTest),
	})
	sessions := map[string]string{outsider: "ses_a1a1a1a1a1a1", inPublic: "ses_b2b2b2b2b2b2", inPrivate: "ses_c3c3c3c3c3c3"}
	for login, project := range map[string]string{outsider: public, inPublic: public, inPrivate: private} {
		token := apitest.LiveNamedToken(rig.Caller.Jkt)
		token.Person, token.Session, token.Projects = login, sessions[login], []string{project}
		rig.Broker.Says(login, token)
	}
	daemon := testserver.LiveDaemonTokenOf(rig.Caller.Jkt, public)
	daemon.Person = outsider
	rig.Broker.Says(ownDaemon, daemon)
	hidden := rig.Issue(t, private, "An issue of the private project", nil)
	rig.MakePrivate(t)
	testserver.SeedMember(t, rig.Database, rig.Deps, outsider, "full", "")

	type write struct {
		method, path string
		byToken      bool
		body         map[string]any
	}
	handoffs := func(issue, writer string) []write {
		first := map[string]any{"body": body}
		second := map[string]any{"body": body, "phase": "implement"}
		if writer == ownDaemon {
			first["step_session"], second["step_session"] = apitest.BrokerTestSession, apitest.BrokerTestSession
		} else {
			first["actor"] = map[string]any{"kind": "session", "id": sessions[writer]}
		}
		return []write{
			{http.MethodPost, "/api/v1/issues/" + issue + "/handoffs/implement", true, first},
			{http.MethodPost, "/api/v2/issues/" + issue + "/handoffs", true, second},
		}
	}
	settings := func(project string) []write {
		v1, v2 := "/api/v1/projects/"+project+"/legion/daemon", "/api/v2/projects/"+project+"/legion/daemon"
		return []write{
			{http.MethodPut, v1, false, map[string]any{"state_url": before}},
			{http.MethodPut, v2, false, map[string]any{"state_url": moved}},
			{http.MethodDelete, v1, false, nil},
			{http.MethodPut, v2, false, map[string]any{"state_url": before}},
			{http.MethodDelete, v2, false, nil},
		}
	}
	send := func(write write, writer, key string) *httptest.ResponseRecorder {
		t.Helper()
		if !write.byToken {
			return apitest.KeyedRequest(t, rig.Handler, write.method, write.path, write.body, writer, key)
		}
		request := rig.Caller.Presenting(t, write.method, write.path, writer, write.body)
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
		return rig.Serve(request)
	}
	stored := func(issue string) string {
		t.Helper()
		rows, err := rig.Database.Pool.Query(t.Context(), legionWriteRowsSQL, issue)
		if err != nil {
			t.Fatalf("read what the writes stored: %v", err)
		}
		held, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read what the writes stored: %v", err)
		}
		return strings.Join(held, "\n")
	}
	followed := func() {
		t.Helper()
		apitest.SeedExec(t, rig.Database, "no daemon", `delete from legion_settings`)
		apitest.SeedExec(t, rig.Database, "where the daemon's events stood", `insert into legion_event_cursors (project, state_url, run, last_seq, state_id)
			values ($1, $2, 'a run', 7, 'a state') on conflict (project) do update
			set state_url = excluded.state_url, run = excluded.run, last_seq = excluded.last_seq, state_id = excluded.state_id, read_reasons = '{}',
			    previous_state_id = null, previous_state_url = null`, public, before)
		apitest.SeedExec(t, rig.Database, "a part of the daemon's events", `insert into legion_event_parts (project, first_seq, last_seq, run, state_id, at, bytes, events)
			values ($1, 6, 7, 'a run', 'a state', now(), 2, '[]') on conflict do nothing`, public)
	}
	masked := func(text, project, issue, writer string) string {
		names := []string{issue, "<issue>", project, "<project>", writer, "<writer>"}
		if session := sessions[writer]; session != "" {
			names = append(names, session, "<session>")
		}
		text = strings.NewReplacer(names...).Replace(text)
		return apitest.KeywordTime.ReplaceAllString(apitest.KeywordUUID.ReplaceAllString(text, "<id>"), "<time>")
	}
	first := map[string]string{}
	requireSame := func(what, got string) {
		t.Helper()
		if want, known := first[what]; !known {
			first[what] = got
		} else if got != want {
			t.Errorf("%s:\n%s\nwant\n%s", what, got, want)
		}
	}
	status := func(answer *httptest.ResponseRecorder) string {
		return strconv.Itoa(answer.Code) + " " + answer.Body.String()
	}
	limit := func() {
		testserver.SeedMember(t, rig.Database, rig.Deps, inPublic, "restricted", public)
		testserver.SeedMember(t, rig.Database, rig.Deps, inPrivate, "restricted", private)
	}
	testserver.InEachRowSecurityState(t, rig.Database, &roles, limit, func(state testserver.RowSecurityState) {
		members := []string{outsider}
		if state.Policies {
			members = append(members, inPublic)
		}
		for _, writer := range append([]string{ownDaemon}, members...) {
			issue, as := rig.Issue(t, public, "An issue that is built", nil), "a member"
			if writer == ownDaemon {
				as = writer
			}
			writes := handoffs(issue, writer)
			if writer != ownDaemon {
				writes = append(writes, settings(public)...)
			}
			followed()
			for at, write := range writes {
				state.RequireRole(t, write.method+" "+write.path+" by "+writer, func() {
					key := uuid.NewString()
					answer := send(write, writer, key)
					rows := stored(issue)
					if answer.Code >= http.StatusBadRequest {
						t.Errorf("%s sends %s %s while %s: %s", writer, write.method, write.path, state.Name, status(answer))
					}
					requireSame("write "+strconv.Itoa(at+1)+" of "+as+" in each state", masked(status(answer)+"\n"+rows, public, issue, writer))
					if !write.byToken {
						return
					}
					apitest.RequireAnswerAgain(t, "the repeat of "+write.path+" while "+state.Name, answer, send(write, writer, key))
					if again := stored(issue); again != rows {
						t.Errorf("the repeat of %s while %s stores\n%s\nwant\n%s", write.path, state.Name, again, rows)
					}
				})
			}
		}

		unseen := func(writer, project, issue string) {
			t.Helper()
			held := stored(issue)
			for at, write := range append(handoffs(issue, writer), settings(project)...) {
				answer := send(write, writer, uuid.NewString())
				if answer.Code < http.StatusBadRequest || answer.Code >= http.StatusInternalServerError {
					t.Errorf("%s sends %s %s while %s: %s, want a refusal", writer, write.method, write.path, state.Name, status(answer))
				}
				requireSame("write "+strconv.Itoa(at+1)+" for a project that its writer doesn't see", masked(status(answer), project, issue, writer))
			}
			if now := stored(issue); now != held {
				t.Errorf("the refused writes of %s while %s store\n%s\nwant\n%s", writer, state.Name, now, held)
			}
		}
		for _, writer := range members {
			unseen(writer, private, hidden)
		}
		if state.Policies {
			unseen(inPrivate, public, rig.Issue(t, public, "An issue that is built", nil))
		}
	})

	issue := rig.Issue(t, public, "An issue whose rows are hidden", nil)
	writes, daemons := handoffs(issue, outsider), settings(public)
	apitest.RequireTaken(t, "the first handoff", send(writes[0], outsider, uuid.NewString()), http.StatusCreated)
	storetest.HideFromRequests(t, rig.Database, "handoffs", `version = 1`)
	numbered := send(writes[1], outsider, uuid.NewString())
	apitest.RequireTaken(t, "a handoff after a hidden one", numbered, http.StatusCreated)
	if got := apitest.DecodeBody[struct{ Version int }](t, numbered).Version; got != 2 {
		t.Errorf("the handoff after a hidden one has the version %d, want 2", got)
	}
	storetest.HideFromRequests(t, rig.Database, "issues", `key = '`+issue+`'`)
	requireNothing := func(what string, write write, want int) {
		t.Helper()
		held := stored(issue)
		if answer := send(write, outsider, uuid.NewString()); answer.Code != want {
			t.Errorf("%s: %s, want %d", what, status(answer), want)
		}
		if now := stored(issue); now != held {
			t.Errorf("%s stores\n%s\nwant\n%s", what, now, held)
		}
	}
	for _, write := range writes {
		requireNothing(write.path+" of an issue that is hidden from the role of requests", write, http.StatusNotFound)
	}
	followed()
	storetest.HideFromRequests(t, rig.Database, "legion_event_cursors", "true")
	apitest.RequireTaken(t, "name the daemon while the cursor is hidden", send(daemons[1], outsider, uuid.NewString()), http.StatusOK)
	requireCursor(t, rig.Database, public, before)
	storetest.HideFromRequests(t, rig.Database, "legion_settings", "true")
	requireNothing("the removal of a daemon that is hidden from the role of requests", daemons[2], http.StatusNotFound)
	storetest.HideFromRequests(t, rig.Database, "projects", "true")
	requireNothing("a daemon for a project that is hidden from the role of requests", daemons[0], http.StatusNotFound)
}

func requireCursor(t *testing.T, database *store.Store, project, want string) {
	t.Helper()
	var got string
	if err := database.Pool.QueryRow(t.Context(), `select state_url from legion_event_cursors where project = $1 and run = 'a run'`, project).Scan(&got); err != nil || got != want {
		t.Errorf("the cursor that is hidden from the role of requests names %q (%v), want %q: the write moved it as the owner", got, err, want)
	}
}
