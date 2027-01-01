//go:build testhooks

package inbox_test

import (
	"crypto/md5"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/listseed"
)

const (
	testerPeople  = 30
	testerMembers = 6
	testerLimited = 28
)

func testerID(parts ...any) string {
	sum := md5.Sum([]byte("d331 " + fmt.Sprint(parts...)))
	return uuid.UUID(sum).String()
}

func testerAt(step int) string {
	return time.Date(2026, 5, 1, step, 0, 0, step*1000, time.UTC).Format(time.RFC3339Nano)
}

func testerLogin(n int) string { return fmt.Sprintf("p%02d@example.com", n) }

// testerTyped is the login as the person signs in: every third one with capitals.
func testerTyped(n int) string {
	if n%3 == 0 {
		return fmt.Sprintf("P%02d@Example.com", n)
	}
	return testerLogin(n)
}

// testerSeed runs statements in one transaction in which no trigger fires.
func testerSeed(t *testing.T, database *store.Store, statements map[string][]any, order ...string) {
	t.Helper()
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		run := func(statement string, arguments ...any) error {
			if _, err := tx.Exec(t.Context(), statement, arguments...); err != nil {
				return fmt.Errorf("%.300s: %w", statement, err)
			}
			return nil
		}
		for _, statement := range []string{`set local session_replication_role = replica`,
			`alter table comments disable trigger comments_watermark, disable trigger comments_scope_marks`} {
			if err := run(statement); err != nil {
				return err
			}
		}
		for _, statement := range order {
			if err := run(statement, statements[statement]...); err != nil {
				return err
			}
		}
		return run(`alter table comments enable always trigger comments_watermark, enable always trigger comments_scope_marks`)
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}
}

// testerVacuum waits until every page of a table is all-visible. A table without rows has no page to wait for.
func testerVacuum(t *testing.T, database *store.Store, table string) {
	t.Helper()
	var filled bool
	if err := database.Pool.QueryRow(t.Context(), `select exists (select from `+table+`)`).Scan(&filled); err != nil {
		t.Fatalf("seed: %s: %v", table, err)
	}
	if filled {
		apitest.VacuumUntilAllVisible(t, database, table)
	}
}

type testerRows []map[string]any

func (rows testerRows) json(t *testing.T) string {
	t.Helper()
	encoded, err := json.Marshal(rows)
	if err != nil {
		t.Fatalf("seed: encode rows: %v", err)
	}
	return string(encoded)
}

func testerPrivate(t *testing.T, database *store.Store, deps core.Deps, project string) {
	t.Helper()
	by := model.Actor{Kind: "user", ID: "alice"}
	apitest.AccessWrite(t, database, "make "+project+" private", func(tx pgx.Tx) error {
		if _, _, err := access.SetOwner(t.Context(), tx, deps.Events, project, by.ID, by); err != nil {
			return err
		}
		_, _, err := access.SetVisibility(t.Context(), tx, deps.Events, project, model.ProjectPrivate, by)
		return err
	})
}

type testerAgent struct {
	id, acted, used, reached, listed string
	owned                            bool
}

// testerAgents is one agent for each combination of what the access rule reads of it.
func testerAgents() []testerAgent {
	names := []string{"agent-%d", "Agent_%d", "ägent %d", "%d-agent", "zeta.%d", "AGENT-%d", "agent-%d.b"}
	var agents []testerAgent
	for _, acted := range []string{"", "pub", "priv", "both"} {
		for _, used := range []string{"no row", "", "pub", "priv", "both"} {
			for _, reached := range []string{"", "priv"} {
				for _, listed := range []string{"absent", "", "pub", "priv", "both"} {
					for _, owned := range []bool{false, true} {
						n := len(agents)
						agents = append(agents, testerAgent{fmt.Sprintf(names[n%len(names)], n), acted, used, reached, listed, owned})
					}
				}
			}
		}
	}
	return agents
}

func testerProjects(which string) []string {
	return map[string][]string{"pub": {countsPublicProject}, "priv": {countsPrivateProject}, "both": {countsPrivateProject, countsPublicProject}}[which]
}

type testerWorld struct {
	rig      *testserver.BrokerTokenRig
	corpus   listseed.Corpus
	agents   []testerAgent
	messages map[int][]string
	deleted  string
	// agentOfMessage is the agent that a marked direct post is addressed to; answers are one agent's answer to each person.
	agentOfMessage map[string]string
	answers        map[string]string
}

var testerRoutable = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

const testerCommentsInsert = `insert into comments (id, direct_session_id, issue_key, artifact_id, author, body, created_at, reply_to, deleted_at, deleted_by)
	select id, direct_session_id, issue_key, artifact_id, author, body, created_at, reply_to, deleted_at, case when deleted_at is not null then author end
	from jsonb_to_recordset($1::jsonb) r(id uuid, direct_session_id text, issue_key text, artifact_id uuid, author jsonb, body text, created_at timestamptz, reply_to uuid, deleted_at timestamptz)`

func testerWorldOf(t *testing.T) *testerWorld {
	t.Helper()
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{})
	w := &testerWorld{rig: rig, agents: testerAgents(), messages: map[int][]string{}, agentOfMessage: map[string]string{}, answers: map[string]string{}}
	few := listseed.Person{Threads: 40, ThreadSessions: 20, IssueMarks: 10, DocumentMarks: 10, ThreadMarks: 10, MessageMarks: 9, AskMarks: 10}
	var err error
	if w.corpus, err = listseed.Seed(t.Context(), rig.Database.Pool, listseed.Sizes{
		Sessions: 120, SessionEvents: 200, Asks: 60, IssueComments: 320, IssueEvents: 120, DocumentComments: 320,
		People: []listseed.Person{few, few, few, few, few},
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	apitest.CreateTestProject(t, rig.Handler, countsPublicProject, countsPrivateProject)
	issues := map[string]string{}
	for _, project := range []string{countsPublicProject, countsPrivateProject} {
		issues[project] = apitest.RequireCreatedIssue(t, apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues",
			map[string]any{"project": project, "title": "The checklist of " + project, "force": true}, "alice")).Key
	}
	draw := rand.New(rand.NewPCG(7, 331))
	var acted, used, reached, owners, comments, reads, clears, pins, replyReads, dismissed, documents testerRows
	listed := map[string][]string{}
	for index, agent := range w.agents {
		for _, project := range testerProjects(agent.acted) {
			acted = append(acted, map[string]any{"session_id": agent.id, "project_key": project})
		}
		if agent.used != "no row" {
			row := map[string]any{"id": agent.id, "project_key": nil, "target_project_keys": []string{}}
			switch agent.used {
			case "pub", "priv":
				row["project_key"] = testerProjects(agent.used)[0]
			case "both":
				row["project_key"], row["target_project_keys"] = countsPublicProject, testerProjects("both")
			}
			used = append(used, row)
		}
		for _, project := range testerProjects(agent.reached) {
			reached = append(reached, map[string]any{"session_id": agent.id, "project_key": project})
		}
		if agent.listed != "absent" {
			listed[agent.id] = append([]string{}, testerProjects(agent.listed)...)
		}
		if agent.owned {
			owners = append(owners, map[string]any{"session_id": agent.id, "login": testerLogin(index % testerPeople)})
		}
		if index%40 == 3 {
			documents = append(documents, map[string]any{"id": testerID("file", agent.id), "slug": fmt.Sprintf("file-%d", index), "session_id": agent.id})
		}
	}
	for _, project := range []string{countsPublicProject, countsPrivateProject} {
		documents = append(documents, map[string]any{"id": testerID("document", project), "slug": "notes", "project_key": project})
	}
	w.deleted = testerID("deleted document")
	documents = append(documents, map[string]any{"id": w.deleted, "slug": "gone", "project_key": countsPublicProject})
	user := func(login string, extra map[string]any) map[string]any {
		author := map[string]any{"kind": "user", "id": login}
		maps.Copy(author, extra)
		return author
	}
	post := func(id string, author map[string]any, step int, fields map[string]any) {
		row := map[string]any{"id": id, "author": author, "body": "Ready?", "created_at": testerAt(step)}
		maps.Copy(row, fields)
		comments = append(comments, row)
	}
	anyAgent := func() string { return w.agents[draw.IntN(len(w.agents))].id }
	for person := range testerPeople {
		login, typed := testerLogin(person), testerTyped(person)
		mark := func(comment string) {
			w.messages[person] = append(w.messages[person], comment)
			dismissed = append(dismissed, map[string]any{"login": login, "comment_id": comment, "dismissed_at": testerAt(200 + draw.IntN(40))})
		}
		for _, agent := range w.agents {
			if draw.IntN(100) >= 45 {
				continue
			}
			if draw.IntN(100) < 40 {
				reads = append(reads, map[string]any{"login": login, "session_id": agent.id, "at": testerAt(draw.IntN(12))})
				if typed != login {
					reads = append(reads, map[string]any{"login": typed, "session_id": agent.id, "at": testerAt(draw.IntN(12))})
				}
			}
			if draw.IntN(100) < 30 {
				clears = append(clears, map[string]any{"login": typed, "session_id": agent.id, "at": testerAt(draw.IntN(12))})
			}
			if typed != login && draw.IntN(100) < 30 {
				clears = append(clears, map[string]any{"login": login, "session_id": agent.id, "at": testerAt(draw.IntN(12))})
			}
			if draw.IntN(100) < 15 {
				pins = append(pins, map[string]any{"login": login, "session_id": agent.id, "at": testerAt(draw.IntN(12))})
			}
			for root := range draw.IntN(4) {
				id, author := testerID("root", person, agent.id, root), user([]string{login, typed, strings.ToUpper(login)}[draw.IntN(3)], nil)
				if draw.IntN(100) < 15 {
					author["act"] = map[string]any{"session": anyAgent()}
				}
				fields := map[string]any{"direct_session_id": agent.id}
				if draw.IntN(100) < 6 {
					fields["deleted_at"] = testerAt(100)
				}
				post(id, author, draw.IntN(12), fields)
				w.agentOfMessage[id] = agent.id
				if draw.IntN(100) < 35 {
					mark(id)
				}
				for reply := range draw.IntN(5) {
					answer, by := testerID("answer", person, agent.id, root, reply), map[string]any{"kind": "session", "id": agent.id}
					switch roll := draw.IntN(100); {
					case roll < 12:
						by["id"] = anyAgent()
					case roll < 20:
						by = user(typed, nil)
					case roll < 25:
						by = user(testerLogin((person+1)%testerPeople), map[string]any{"act": map[string]any{"session": anyAgent()}})
					case roll < 28:
						by = map[string]any{"kind": "system", "id": "parent-status-rule"}
					}
					fields := map[string]any{"direct_session_id": agent.id, "reply_to": id}
					if draw.IntN(100) < 8 {
						fields["deleted_at"] = testerAt(100)
					}
					post(answer, by, draw.IntN(12), fields)
					w.agentOfMessage[answer] = agent.id
					if by["kind"] == "session" && by["id"] == agent.id && fields["deleted_at"] == nil {
						w.answers[fmt.Sprint(person, " ", agent.id)] = answer
					}
					if draw.IntN(100) < 15 {
						replyReads = append(replyReads, map[string]any{"login": login, "session_id": agent.id, "reply_id": answer})
					}
					if draw.IntN(100) < 2 {
						mark(answer)
					}
				}
			}
			if draw.IntN(100) < 4 {
				id := testerID("an agent's root", person, agent.id)
				w.agentOfMessage[id] = agent.id
				post(id, map[string]any{"kind": "session", "id": anyAgent(), "owner": login}, draw.IntN(12), map[string]any{"direct_session_id": agent.id})
				post(testerID("its answer", person, agent.id), map[string]any{"kind": "session", "id": agent.id}, 11, map[string]any{"direct_session_id": agent.id, "reply_to": id})
				mark(id)
			}
		}
		if person%7 == 0 || person == 1 || person == 9 {
			// Agents without any mark to whom the person wrote 1, 63, 64, 65 and 200 first posts, each answered by its last post alone.
			for index, posts := range []int{1, 63, 64, 65, 200, 1, 128} {
				agent := fmt.Sprintf("batch-%d", index)
				for root := range posts {
					id := testerID("batch", person, agent, root)
					post(id, user(typed, nil), root%12, map[string]any{"direct_session_id": agent})
					if root == posts-1 {
						post(testerID("batch answer", person, agent), map[string]any{"kind": "session", "id": agent}, 11, map[string]any{"direct_session_id": agent, "reply_to": id})
					}
				}
			}
		}
		for n := range 6 {
			for where, fields := range map[string]map[string]any{
				"public issue": {"issue_key": issues[countsPublicProject]}, "private issue": {"issue_key": issues[countsPrivateProject]},
				"public document": {"artifact_id": testerID("document", countsPublicProject)}, "private document": {"artifact_id": testerID("document", countsPrivateProject)},
			} {
				id := testerID("item comment", person, n, where)
				post(id, user(testerLogin((person+n)%testerPeople), nil), n, fields)
				w.messages[person] = append(w.messages[person], id)
				dismissed = append(dismissed, map[string]any{"login": login, "comment_id": id, "dismissed_at": testerAt(210 + n)})
			}
		}
		for _, document := range documents {
			if document["session_id"] != nil {
				id := testerID("file comment", person, document["id"])
				post(id, user(login, nil), 3, map[string]any{"artifact_id": document["id"]})
				w.messages[person] = append(w.messages[person], id)
				dismissed = append(dismissed, map[string]any{"login": login, "comment_id": id, "dismissed_at": testerAt(220)})
			}
		}
		slices.Sort(w.messages[person])
	}
	for index := range 7 {
		acted = append(acted, map[string]any{"session_id": fmt.Sprintf("batch-%d", index), "project_key": []string{countsPublicProject, countsPrivateProject}[index%2]})
		owners = append(owners, map[string]any{"session_id": fmt.Sprintf("batch-%d", index), "login": "carol"})
	}
	encodedList, err := json.Marshal(listed)
	if err != nil {
		t.Fatalf("seed: %v", err)
	}
	marksInsert := func(table, column string) string {
		return `insert into ` + table + ` (login, session_id, ` + column + `) select login, session_id, at from jsonb_to_recordset($1::jsonb) r(login text, session_id text, at timestamptz)`
	}
	statements := map[string][]any{}
	var order []string
	add := func(statement string, arguments ...any) {
		statements[statement] = arguments
		order = append(order, statement)
	}
	add(`insert into session_projects (session_id, project_key) select session_id, project_key from jsonb_to_recordset($1::jsonb) r(session_id text, project_key text)`, acted.json(t))
	add(`insert into agent_sessions (id, project_key, target_project_keys) select id, project_key, target_project_keys from jsonb_to_recordset($1::jsonb) r(id text, project_key text, target_project_keys text[])`, used.json(t))
	add(`insert into session_reached_projects (session_id, project_key) select session_id, project_key from jsonb_to_recordset($1::jsonb) r(session_id text, project_key text)`, reached.json(t))
	add(`insert into session_owners (session_id, login) select session_id, login from jsonb_to_recordset($1::jsonb) r(session_id text, login text)`, owners.json(t))
	add(`insert into session_projects_filled default values on conflict do nothing`)
	add(`insert into route_roster_session_projects (id, projects) values (true, $1::jsonb) on conflict (id) do update set projects = route_roster_session_projects.projects || excluded.projects`, string(encodedList))
	add(`update route_roster set expires_at = now() + interval '1 day'`)
	add(`insert into artifacts (id, slug, name, kind, created_by, created_at, session_id, project_key, subject_project, ref_key)
		select id, slug, slug || '.md', 'doc', '{"kind":"user","id":"alice"}', '2026-05-01', session_id, project_key, project_key, 'ref-' || slug || coalesce('-' || lower(project_key), '') from jsonb_to_recordset($1::jsonb) r(id uuid, slug text, session_id text, project_key text)`, documents.json(t))
	add(`insert into artifact_deletions (artifact_id, deleted_at, deleted_by) values ($1::uuid, '2026-06-01', '{"kind":"user","id":"alice"}')`, w.deleted)
	add(testerCommentsInsert, comments.json(t))
	add(marksInsert("user_agent_read", "read_through"), reads.json(t))
	add(marksInsert("user_agent_state", "cleared_before"), clears.json(t))
	add(marksInsert("user_agent_pin", "pinned_at"), pins.json(t))
	add(`insert into user_agent_reply_read (login, session_id, reply_id) select login, session_id, reply_id from jsonb_to_recordset($1::jsonb) r(login text, session_id text, reply_id uuid)`, replyReads.json(t))
	add(`insert into user_agent_comment_thread_dismissed (login, comment_id, dismissed_at) select login, comment_id, dismissed_at from jsonb_to_recordset($1::jsonb) r(login text, comment_id uuid, dismissed_at timestamptz)`, dismissed.json(t))
	add(`insert into user_issue_state (login, issue_key, pinned, last_read_seq) select login, key, true, 1 from jsonb_to_recordset($1::jsonb) r(login text, key text)`, func() string {
		var rows testerRows
		for person := range testerPeople {
			for _, project := range []string{countsPublicProject, countsPrivateProject} {
				rows = append(rows, map[string]any{"login": testerTyped(person), "key": issues[project]})
			}
		}
		return rows.json(t)
	}())
	testerSeed(t, rig.Database, statements, order...)
	if os.Getenv("TESTER_CHANGED") == "1" {
		tag, err := rig.Database.Pool.Exec(t.Context(), `insert into user_agent_reply_read (login, session_id, reply_id)
			select 'p07@example.com', reply.direct_session_id, reply.id from comments reply join comments root on root.id = reply.reply_to
			where root.author->>'kind' = 'user' and lower(root.author->>'id') = 'p07@example.com' and reply.author->>'kind' = 'session' and not root.author ? 'act'
			  and exists (select from session_projects acted where acted.session_id = reply.direct_session_id and acted.project_key = $1)
			  and not exists (select from user_agent_read r where r.login = 'p07@example.com' and r.session_id = reply.direct_session_id)
			  and not exists (select from user_agent_state r where r.login = 'p07@example.com' and r.session_id = reply.direct_session_id)
			  and not exists (select from user_agent_reply_read r where r.reply_id = reply.id) order by reply.id limit 1`, countsPublicProject)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("seed: the changed reply: %v, %d rows", err, tag.RowsAffected())
		}
		apitest.SeedExec(t, rig.Database, "the changed comment", `update comments set body = 'Changed words.' where id = $1::uuid`, w.corpus.IssueComments[0])
	}
	apitest.SeedExec(t, rig.Database, "the statistics", `analyze`)
	t.Logf("NOTE SEED %d agents, %d posts, %d read marks, %d clears, %d pins, %d replies read by id, %d dismissed", len(w.agents), len(comments), len(reads), len(clears), len(pins), len(replyReads), len(dismissed))
	return w
}

type testerReader struct {
	name   string
	person int
	all    bool
	send   func(t *testing.T, method, path string, headers map[string]string, body any) *httptest.ResponseRecorder
}

func (w *testerWorld) signedIn(login string) func(*testing.T, string, string, map[string]string, any) *httptest.ResponseRecorder {
	return func(t *testing.T, method, path string, headers map[string]string, body any) *httptest.ResponseRecorder {
		request := apitest.NewDispatchRequest(t, method, path, body, login)
		for name, value := range headers {
			request.Header.Set(name, value)
		}
		return w.rig.Serve(request)
	}
}

func (w *testerWorld) token(t *testing.T, login string, projects ...string) func(*testing.T, string, string, map[string]string, any) *httptest.ResponseRecorder {
	t.Helper()
	token := testserver.PersonalTokenOwnedBy(t, w.rig.Database, login, model.ScopePerson)
	if len(projects) > 0 {
		apitest.SeedExec(t, w.rig.Database, "the token's projects", `update agent_tokens set projects = $1 where id = $2::uuid`, projects, apitest.PersonalTokenID(t, w.rig.Database, token))
	}
	return func(t *testing.T, method, path string, headers map[string]string, body any) *httptest.ResponseRecorder {
		return apitest.BearerTokenRequest(t, http.HandlerFunc(func(out http.ResponseWriter, in *http.Request) {
			for name, value := range headers {
				in.Header.Set(name, value)
			}
			w.rig.Handler.ServeHTTP(out, in)
		}), method, path, token, body)
	}
}

func (w *testerWorld) agentOf(t *testing.T, login, session string, projects ...string) func(*testing.T, string, string, map[string]string, any) *httptest.ResponseRecorder {
	t.Helper()
	caller := testserver.NewBrokerCaller(t)
	token := "an-agent-of-" + login + "-" + strings.Join(projects, "-") + "-" + caller.Jkt
	answer := apitest.PersonScopedTokenAnswer(caller.Jkt)
	answer.Person, answer.Projects = login, slices.Sorted(slices.Values(projects))
	if session != "" {
		answer.Session = session
	}
	w.rig.Broker.Says(token, answer)
	return func(t *testing.T, method, path string, headers map[string]string, body any) *httptest.ResponseRecorder {
		request := caller.Presenting(t, method, path, token, body)
		for name, value := range headers {
			request.Header.Set(name, value)
		}
		return w.rig.Serve(request)
	}
}

func (w *testerWorld) readers(t *testing.T) []testerReader {
	t.Helper()
	var readers []testerReader
	for person := range testerPeople {
		readers = append(readers, testerReader{fmt.Sprintf("person %02d", person), person, person < 2 || person == 7 || person == 9, w.signedIn(testerTyped(person))})
	}
	for n := range len(w.corpus.People) {
		readers = append(readers, testerReader{w.corpus.People[n].Login, -1, false, w.signedIn(w.corpus.People[n].Login)})
	}
	both := []string{countsPublicProject, countsPrivateProject}
	inHidden, inOpen := "", ""
	for _, agent := range w.agents {
		if agent.acted == "priv" && agent.owned && inHidden == "" {
			inHidden = agent.id
		}
		if agent.acted == "pub" && agent.owned && agent.listed == "pub" && inOpen == "" {
			inOpen = agent.id
		}
	}
	return append(readers,
		testerReader{"the member's token without a list", 1, true, w.token(t, testerLogin(1))},
		testerReader{"the member's token for the public project", 1, true, w.token(t, testerLogin(1), countsPublicProject)},
		testerReader{"the member's token for both projects", 1, true, w.token(t, testerLogin(1), both...)},
		testerReader{"an outsider's token for both projects", 7, true, w.token(t, testerLogin(7), both...)},
		testerReader{"the member's agent for the public project", 1, true, w.agentOf(t, testerLogin(1), "", countsPublicProject)},
		testerReader{"the member's agent for both projects", 1, true, w.agentOf(t, testerLogin(1), "", both...)},
		testerReader{"the member's agent that is a hidden agent they write to", 1, true, w.agentOf(t, testerLogin(1), inHidden, countsPrivateProject)},
		testerReader{"the outsider's agent that is an open agent they write to", 7, true, w.agentOf(t, testerLogin(7), inOpen, countsPublicProject)},
		testerReader{"the outsider's agent that is a hidden agent", 7, true, w.agentOf(t, testerLogin(7), inHidden, countsPublicProject)},
	)
}

var testerToday = regexp.MustCompile(`202(6-12|7-[0-9]{2})-[0-9]{2}T[0-9:.]+Z`)

type testerDump struct {
	lines, bodies []string
	counts        map[string]int
}

func (d *testerDump) keep(reader, phase, what string, answer *httptest.ResponseRecorder) *httptest.ResponseRecorder {
	values := []string{}
	for _, name := range []string{"Cache-Control", "Content-Type", "Vary", "Link", "Deprecation"} {
		values = append(values, name+"="+strings.Join(answer.Header().Values(name), ","))
	}
	body := testerToday.ReplaceAllString(answer.Body.String(), "<today>")
	line := fmt.Sprintf("%s | %s | %s | %d | %s | %v", reader, phase, what, answer.Code, testerToday.ReplaceAllString(strings.Join(values, "; "), "<today>"), slices.Sorted(maps.Keys(answer.Header())))
	d.lines = append(d.lines, fmt.Sprintf("%s | %x", line, sha256.Sum256([]byte(body))))
	d.bodies = append(d.bodies, line+" | "+strings.ReplaceAll(body, "\n", "\\n"))
	d.counts[fmt.Sprintf("%d", answer.Code)]++
	return answer
}

// again sends the tag of an answer back, which has to be answered 304 while nothing changed.
func (d *testerDump) again(t *testing.T, reader testerReader, phase, path string, headers map[string]string, answer *httptest.ResponseRecorder) {
	t.Helper()
	tag := answer.Header().Get("Etag")
	if tag == "" || answer.Code != http.StatusOK {
		return
	}
	sent := map[string]string{"If-None-Match": tag}
	maps.Copy(sent, headers)
	second := reader.send(t, http.MethodGet, path, sent, nil)
	line := fmt.Sprintf("%s | %s | GET %s with its tag and %d more headers | %d | %d bytes", reader.name, phase, path, len(headers), second.Code, second.Body.Len())
	d.lines, d.bodies = append(d.lines, line), append(d.bodies, line)
	d.counts[fmt.Sprintf("%d with its tag", second.Code)]++
}

type testerPage struct {
	Items []struct {
		Kind, ID string
		Unread   int `json:"unread_replies"`
	}
	Total int
}

func (w *testerWorld) read(t *testing.T, reader testerReader, phase string, d *testerDump) {
	t.Helper()
	trees := map[string]string{"Dispatch-Trees": "1"}
	get := func(path string, headers map[string]string) *httptest.ResponseRecorder {
		what := "GET " + path
		if headers != nil {
			what += " with trees"
		}
		answer := d.keep(reader.name, phase, what, reader.send(t, http.MethodGet, path, headers, nil))
		if !strings.Contains(path, "/marks/") {
			d.again(t, reader, phase, path, headers, answer)
		}
		return answer
	}
	for _, query := range []string{"", "?as_of=" + url.QueryEscape("2026-05-01T08:00:00Z")} {
		get("/api/v1/me/agents/state"+query, nil)
		get("/api/v1/me/agents/state"+query, trees)
	}
	page := func(query string, headers map[string]string) testerPage {
		answer, listed := get("/api/v2/me/marks?"+query, headers), testerPage{}
		if answer.Code == http.StatusOK {
			if err := json.Unmarshal(answer.Body.Bytes(), &listed); err != nil {
				t.Errorf("decode %s: %v", query, err)
			}
		}
		return listed
	}
	totals, border := map[string]int{}, 0
	for _, kind := range []string{"issue", "agent", "document", "thread", "message", "ask"} {
		for offset := 0; ; offset += 37 {
			listed := page(fmt.Sprintf("kind=%s&limit=37&offset=%d", kind, offset), nil)
			totals[kind] = listed.Total
			for _, item := range listed.Items {
				d.counts[phase+" "+kind+" listed"]++
				if item.Unread > 0 {
					d.counts[phase+" agents with new replies"]++
				}
			}
			if offset >= listed.Total {
				break
			}
		}
		border += totals[kind]
		for _, limit := range []int{1, 2, 50} {
			page(fmt.Sprintf("limit=%d&offset=%d", limit, max(0, border-1)), nil)
		}
	}
	for offset := 0; offset <= border; offset += 200 {
		page(fmt.Sprintf("limit=200&offset=%d", offset), map[string]string{"Dispatch-Trees": "1"})
	}
	page("", nil)
	named, mixed := url.Values{"kind": {"agent"}}, url.Values{}
	for n := 0; n < len(w.agents); n += 11 {
		named.Add("id", w.agents[n].id)
		if n%3 == 0 {
			named.Add("id", w.agents[n].id)
			mixed.Add("id", w.agents[n].id)
		}
	}
	named.Add("id", "no such agent")
	named.Add("id", "batch-3")
	named.Add("id", "batch-4")
	messages := w.messages[max(0, reader.person)]
	for n := 0; n < len(messages); n += 9 {
		id := messages[n]
		if n%2 == 0 {
			id = strings.ToUpper(id)
		}
		mixed.Add("id", id)
	}
	page(named.Encode(), nil)
	page(named.Encode()+"&limit=3&offset=4", nil)
	page(mixed.Encode(), nil)
	page(mixed.Encode()+"&kind=message", nil)
	page(mixed.Encode()+"&limit=5&offset=6", nil)
	if !reader.all {
		return
	}
	for _, agent := range w.agents {
		get("/api/v2/me/marks/agent/"+url.PathEscape(agent.id), nil)
	}
	for n := 0; n < len(messages); n += 4 {
		get("/api/v2/me/marks/message/"+messages[n], nil)
	}
}

func (w *testerWorld) write(t *testing.T, reader testerReader, d *testerDump) {
	t.Helper()
	send := func(method, path string, body any) {
		encoded, _ := json.Marshal(body)
		d.keep(reader.name, "writes", method+" "+path+" "+string(encoded), reader.send(t, method, path, nil, body))
	}
	step := 0
	for n := reader.person; n < len(w.agents); n++ {
		id := w.agents[n].id
		answer := w.answers[fmt.Sprint(reader.person, " ", id)]
		if !testerRoutable.MatchString(id) || n%4 != 0 && answer == "" || n%3 != 0 {
			continue
		}
		body := []map[string]any{{"read_through": testerAt(6)}, {"cleared_before": testerAt(5)}, {"pinned": true}, {"pinned": false}, {"read_replies": []string{answer}}, {"read_through": testerAt(2), "pinned": true}}[step%6]
		if answer == "" && step%6 == 4 {
			body = map[string]any{"cleared_before": testerAt(3), "read_through": testerAt(9)}
		}
		if step%4 < 2 {
			send(http.MethodPatch, "/api/v2/me/marks/agent/"+id, body)
		} else {
			send(http.MethodPut, "/api/v1/me/agents/"+id+"/state", body)
		}
		step++
	}
	for n := 0; n < len(w.messages[reader.person]); n += 7 {
		id := w.messages[reader.person][n]
		if agent, direct := w.agentOfMessage[id]; !direct || testerRoutable.MatchString(agent) {
			send(http.MethodPatch, "/api/v2/me/marks/message/"+id, map[string]any{"dismissed": false})
		}
	}
}

func (w *testerWorld) conversations(t *testing.T, reader testerReader, phase string, d *testerDump) {
	t.Helper()
	get := func(path string) *httptest.ResponseRecorder {
		answer := d.keep(reader.name, phase, "GET "+path, reader.send(t, http.MethodGet, path, nil, nil))
		d.again(t, reader, phase, path, nil, answer)
		return answer
	}
	documents := []string{w.corpus.BigDocument, testerID("document", countsPublicProject), testerID("document", countsPrivateProject), w.deleted, testerID("no document"), testerID("file", w.agents[3].id)}
	lists := []string{"/api/v2/issues/" + listseed.BigIssue + "/comments?", "/api/v2/issues/" + listseed.BigIssue + "/comments?artifact=" + w.corpus.AnchorDocument + "&"}
	for _, document := range documents {
		lists = append(lists, "/api/v2/artifacts/"+document+"/comments?")
		for _, version := range []string{"v1", "v2"} {
			for _, list := range []string{"comments", "events", "asks"} {
				get("/api/" + version + "/artifacts/" + document + "/" + list)
			}
		}
	}
	get("/api/v1/issues/" + listseed.BigIssue + "/comments")
	for _, list := range lists {
		for _, limit := range []int{1, 50, 200} {
			for offset := 0; offset <= 350; offset += max(49, limit-1) {
				get(fmt.Sprintf("%slimit=%d&offset=%d", list, limit, offset))
			}
		}
		get(list + "limit=0")
	}
}

func TestTesterD331TheAnswersStayTheSame(t *testing.T) {
	w := testerWorldOf(t)
	out := os.Getenv("TESTER_DUMP")
	if out == "" {
		t.Fatal("TESTER_DUMP names no folder")
	}
	apitest.SeedExec(t, w.rig.Database, "a limited member", `insert into people (email, member_kind) values ($1, 'restricted') on conflict (email) do update set member_kind = excluded.member_kind`, testerLogin(testerLimited))
	readers := w.readers(t)
	var lines, bodies []string
	counts := map[string]int{}
	collect := func(d *testerDump) {
		lines, bodies = append(lines, d.lines...), append(bodies, d.bodies...)
		for name, n := range d.counts {
			counts[name] += n
		}
	}
	round := func(phase string, among []testerReader, run func(testerReader, *testerDump)) {
		t.Helper()
		began := time.Now()
		dumps, slots := make([]*testerDump, len(among)), make(chan struct{}, 6)
		var wait sync.WaitGroup
		for index, reader := range among {
			dumps[index] = &testerDump{counts: map[string]int{}}
			wait.Go(func() {
				slots <- struct{}{}
				defer func() { <-slots }()
				run(reader, dumps[index])
			})
		}
		wait.Wait()
		for _, dump := range dumps {
			collect(dump)
		}
		t.Logf("NOTE ROUND %s: %d readers in %s", phase, len(among), time.Since(began).Round(time.Second))
	}
	talkers := append(slices.Clone(readers[:2]), readers[7], readers[len(readers)-1])
	for _, phase := range []string{"open", "private"} {
		if phase == "private" {
			testerPrivate(t, w.rig.Database, w.rig.Deps, countsPrivateProject)
			for person := range testerMembers {
				testserver.SeedMember(t, w.rig.Database, w.rig.Deps, testerLogin(person), "full", countsPrivateProject)
			}
			apitest.SeedExec(t, w.rig.Database, "the statistics", `analyze`)
		}
		round(phase, readers, func(reader testerReader, d *testerDump) { w.read(t, reader, phase, d) })
		round(phase+", comments", talkers, func(reader testerReader, d *testerDump) { w.conversations(t, reader, phase, d) })
	}
	catalog := &testerDump{counts: map[string]int{}}
	catalog.keep("anyone", "catalog", "GET /api/v1", readers[0].send(t, http.MethodGet, "/api/v1", nil, nil))
	collect(catalog)
	for _, reader := range []testerReader{readers[0], readers[1], readers[7], readers[9], readers[len(readers)-4]} {
		written := &testerDump{counts: map[string]int{}}
		w.write(t, reader, written)
		collect(written)
		after := &testerDump{counts: map[string]int{}}
		reader.all = false
		w.read(t, reader, "after writes", after)
		collect(after)
	}
	for name, content := range map[string][]string{"answers.dump": lines, "answers.bodies": bodies} {
		if err := os.WriteFile(filepath.Join(out, name), []byte(strings.Join(content, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(counts)) {
		t.Logf("NOTE COUNT %s: %d", name, counts[name])
	}
	if counts["500"]+counts["502"]+counts["503"] > 0 {
		t.Errorf("FAULT some answers are server errors")
	}
}

var testerTables = []string{"comments", "user_agent_read", "user_agent_state", "user_agent_pin", "user_agent_reply_read", "user_agent_comment_thread_dismissed"}

// TestTesterD331TheRowsDoNotGrow reads the rows that one request takes at two sizes of one person's old conversations and marks.
func TestTesterD331TheRowsDoNotGrow(t *testing.T) {
	const login, outside = "many@example.com", "outside@example.com"
	sent := &storetest.SentStatements{}
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Store: storetest.SentStore(t, storetest.Open(t), sent)})
	w := &testerWorld{rig: rig}
	apitest.CreateTestProject(t, rig.Handler, countsPublicProject, countsPrivateProject)
	people := `unnest(array['` + login + `', '` + outside + `']) person`
	agents := `(select 'marked-' || a as agent, a from generate_series(1, 300) a)`
	testerSeed(t, rig.Database, nil,
		`insert into session_projects (session_id, project_key) select agent, case when a % 2 = 0 then '`+countsPrivateProject+`' else '`+countsPublicProject+`' end
			from (select 'marked-' || a as agent, a from generate_series(1, 300) a union all select 'fresh-' || a, a from generate_series(1, 40) a union all select 'silent', 1) s`,
		`insert into session_owners (session_id, login) select session_id, 'carol' from session_projects`,
		`insert into session_projects_filled default values on conflict do nothing`,
		`insert into user_agent_read (login, session_id, read_through) select person, agent, '2026-06-01' from `+agents+` s, `+people,
		`insert into comments (id, direct_session_id, author, body, created_at) select md5('new ' || person || agent)::uuid, agent, jsonb_build_object('kind', 'user', 'id', person), 'Ready?', '2026-07-01'
			from (select 'marked-' || a as agent from generate_series(1, 60) a union all select 'fresh-' || a from generate_series(1, 40) a) s, `+people,
		`insert into comments (id, direct_session_id, author, body, created_at, reply_to) select md5('new answer ' || person || agent)::uuid, agent, jsonb_build_object('kind', 'session', 'id', agent), 'Yes.', '2026-07-02', md5('new ' || person || agent)::uuid
			from (select 'marked-' || a as agent from generate_series(1, 60) a union all select 'fresh-' || a from generate_series(1, 40) a) s, `+people)
	grow := func(from, to int) {
		testerSeed(t, rig.Database, nil,
			fmt.Sprintf(`insert into comments (id, direct_session_id, author, body, created_at) select md5('old ' || person || n)::uuid, 'marked-' || (1 + n %% 300), jsonb_build_object('kind', 'user', 'id', person), 'Ready?', timestamptz '2026-01-01' + n * interval '1 second' from generate_series(%d, %d) n, %s`, from, to, people),
			fmt.Sprintf(`insert into comments (id, direct_session_id, author, body, created_at, reply_to) select md5('old answer ' || person || n)::uuid, 'marked-' || (1 + n %% 300), jsonb_build_object('kind', 'session', 'id', 'marked-' || (1 + n %% 300)), 'Yes.', timestamptz '2026-01-02' + n * interval '1 second', md5('old ' || person || n)::uuid from generate_series(%d, %d) n, %s`, from, to, people),
			fmt.Sprintf(`insert into user_agent_comment_thread_dismissed (login, comment_id, dismissed_at) select person, md5('old ' || person || n)::uuid, timestamptz '2026-03-01' + n * interval '1 second' from generate_series(%d, %d) n, %s`, from, to, people))
		for _, table := range testerTables {
			testerVacuum(t, rig.Database, table)
		}
		apitest.SeedExec(t, rig.Database, "the statistics", `analyze`)
	}
	paths := []string{"/api/v1/me/agents/state", "/api/v2/me/marks?kind=agent&limit=50", "/api/v2/me/marks?kind=agent&limit=50&offset=300", "/api/v2/me/marks?kind=message&limit=50",
		"/api/v2/me/marks?kind=message&limit=50&offset=900", "/api/v2/me/marks/agent/marked-1", "/api/v2/me/marks/agent/fresh-1"}
	measure := func(when, person string) map[string]string {
		t.Helper()
		measured := map[string]string{}
		for _, path := range paths {
			var took []time.Duration
			for range 12 {
				began := time.Now()
				apitest.WantStatus(t, when+" "+path, w.signedIn(person)(t, http.MethodGet, path, nil, nil), http.StatusOK)
				took = append(took, time.Since(began))
			}
			before := sent.StatementCount()
			apitest.WantStatus(t, when+" "+path, w.signedIn(person)(t, http.MethodGet, path, nil, nil), http.StatusOK)
			rows, answered := map[string]float64{}, 0
			for _, statement := range sent.StatementsSince(before) {
				if !slices.ContainsFunc(testerTables, func(table string) bool { return strings.Contains(statement.SQL, table) }) || strings.Contains(statement.SQL, "pg_catalog") || !strings.Contains(strings.ToLower(statement.SQL), "select") {
					continue
				}
				answered += statement.Rows
				plan, _ := apitest.AnalyzeSent(t, rig.Database, statement)
				for _, table := range testerTables {
					if read := plan.RowsRead(table); read > 0 {
						rows[table] += read
					}
				}
			}
			measured[path] = fmt.Sprintf("%v, %d rows answered", rows, answered)
			slices.Sort(took)
			t.Logf("NOTE ROWS %s, %s: %s; median %s, slowest of 12 %s", when, path, measured[path], took[6].Round(100*time.Microsecond), took[11].Round(100*time.Microsecond))
		}
		return measured
	}
	grow(1, 1_000)
	small := measure("open, 1,000 old", login)
	grow(1_001, 10_000)
	large := measure("open, 10,000 old", login)
	for _, path := range paths {
		if small[path] != large[path] {
			t.Errorf("FAULT GROWS %s: %s with 1,000 old conversations, %s with 10,000", path, small[path], large[path])
		}
	}
	testerPrivate(t, rig.Database, rig.Deps, countsPrivateProject)
	measure("private, outside, 10,000 old", outside)
	for _, count := range []int{10, 1_000} {
		testerSeed(t, rig.Database, nil, fmt.Sprintf(`insert into comments (id, direct_session_id, author, body, created_at) select md5('unanswered ' || n)::uuid, 'silent', '{"kind":"user","id":"%s"}', 'Ready?', timestamptz '2026-04-01' + n * interval '1 second' from generate_series(1, %d) n on conflict do nothing`, login, count))
		testerVacuum(t, rig.Database, "comments")
		paths = []string{"/api/v1/me/agents/state", "/api/v2/me/marks?kind=agent&limit=50"}
		measure(fmt.Sprintf("private, %d posts to an agent without a mark that never answered", count), login)
	}
}

// TestTesterD331TheBar times the three reads at the load test's sizes, with one private project.
func TestTesterD331TheBar(t *testing.T) {
	every := 10
	if share := os.Getenv("TESTER_BEGUN_EVERY"); share != "" {
		var err error
		if every, err = strconv.Atoi(share); err != nil || every < 1 {
			t.Fatalf("TESTER_BEGUN_EVERY is %q", share)
		}
	}
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{})
	w := &testerWorld{rig: rig}
	people := []listseed.Person{
		{Threads: 10000, ThreadSessions: 10, IssueMarks: 1000, DocumentMarks: 1000, ThreadMarks: 1000, MessageMarks: 1000, AskMarks: 1000},
		{Threads: 10000, ThreadSessions: 10000, IssueMarks: 1000, DocumentMarks: 10600, ThreadMarks: 1000, MessageMarks: 7500, AskMarks: 1000},
		{Threads: 660, ThreadSessions: 412, IssueMarks: 20, DocumentMarks: 20, ThreadMarks: 20, MessageMarks: 300, AskMarks: 20},
	}
	corpus, err := listseed.Seed(t.Context(), rig.Database.Pool, listseed.Sizes{Sessions: 22890, SessionEvents: 30000, Asks: 1000, IssueComments: 2000, IssueEvents: 2000, DocumentComments: 2000, People: people})
	if err != nil {
		t.Fatalf("seed: %v", err)
	}
	projects := map[string][]string{}
	for n := range corpus.Sessions {
		projects[listseed.SessionID(n)] = []string{[]string{listseed.ListsProject, listseed.SecondProject}[n%2]}
	}
	encoded, err := json.Marshal(projects)
	if err != nil {
		t.Fatal(err)
	}
	insertList := `insert into route_roster_session_projects (id, projects) values (true, $1::jsonb) on conflict (id) do update set projects = excluded.projects`
	insertProjects := `insert into session_projects (session_id, project_key) select key, value->>0 from jsonb_each($1::jsonb) on conflict do nothing`
	testerSeed(t, rig.Database, map[string][]any{insertList: {string(encoded)}, insertProjects: {string(encoded)}}, insertList, insertProjects,
		`insert into session_owners (session_id, login) select session_id, 'carol' from session_projects on conflict do nothing`,
		`insert into session_projects_filled default values on conflict do nothing`,
		`update route_roster set expires_at = now() + interval '1 day'`,
		`delete from user_agent_read where login = 'person-2'`, `delete from user_agent_state where login = 'person-2'`,
		`insert into user_agent_read (login, session_id, read_through) select 'person-2', session_id, at from (
			select direct_session_id as session_id, percentile_disc(0.5) within group (order by created_at) as at, row_number() over (order by md5(direct_session_id)) as n
			from comments where direct_session_id is not null and reply_to is null and author->>'kind' = 'user' and author->>'id' = 'person-2' group by 1) s where n <= 133`,
		// Every tenth conversation of person-1, or what TESTER_BEGUN_EVERY says, picked without regard to its agent, was begun in their name by an agent of its own, one that they never wrote to.
		fmt.Sprintf(`update comments root set author = root.author || jsonb_build_object('act', jsonb_build_object('session', writer.session_id))
			from (select id, row_number() over (order by md5(id::text)) as n from comments
				where direct_session_id is not null and reply_to is null and author->>'kind' = 'user' and author->>'id' = 'person-1') begun
			join (select session_id, row_number() over (order by session_id) as n from session_projects
				where session_id not in (select direct_session_id from comments where direct_session_id is not null) group by session_id) writer on begun.n = writer.n * %d
			where root.id = begun.id`, every))
	var begun, writers, hidden, asked int
	if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*), count(distinct root.author->'act'->>'session'),
			count(*) filter (where exists (select from session_projects placed where placed.session_id = root.author->'act'->>'session' and placed.project_key = $1)),
			count(*) filter (where not exists (select from session_projects placed where placed.session_id = root.direct_session_id and placed.project_key = $1))
		from comments root where root.author->'act'->>'session' is not null and root.direct_session_id is not null and root.reply_to is null`, listseed.SecondProject).Scan(&begun, &writers, &hidden, &asked); err != nil {
		t.Fatal(err)
	}
	if begun != 10000/every || writers != begun || hidden == 0 || hidden == begun || asked < begun/5 {
		t.Fatalf("%d conversations begun by %d agents, %d of them of the private project, and %d of them with an agent outside it", begun, writers, hidden, asked)
	}
	t.Logf("NOTE BAR %d conversations of person-1 begun by %d agents, %d of them of the private project, and %d of them with an agent outside it", begun, writers, hidden, asked)
	for _, table := range append(slices.Clone(testerTables), "session_projects", "session_owners") {
		testerVacuum(t, rig.Database, table)
	}
	apitest.SeedExec(t, rig.Database, "the statistics", `analyze`)
	total := func(person, kind string) int {
		path := "/api/v2/me/marks?limit=1&kind=" + kind
		return apitest.DecodeBody[testerPage](t, apitest.WantStatus(t, path, w.signedIn(person)(t, http.MethodGet, path, nil, nil), http.StatusOK)).Total
	}
	// Postgres plans a prepared statement for its values five times and can then keep one plan for all: the first requests say nothing about the later ones.
	measure := func(phase, person string, paths []string) {
		t.Helper()
		for _, path := range paths {
			var took []int64
			for started := time.Now(); len(took) < 40 && (len(took) < 10 || time.Since(started) < 20*time.Second); {
				began := time.Now()
				apitest.WantStatus(t, path, w.signedIn(person)(t, http.MethodGet, path, nil, nil), http.StatusOK)
				took = append(took, time.Since(began).Microseconds())
			}
			first := slices.Clone(took[:8])
			later := took[6:]
			slices.Sort(later)
			ms := func(micro int64) string { return fmt.Sprintf("%.1f", float64(micro)/1000) }
			var early []string
			for _, one := range first {
				early = append(early, ms(one))
			}
			t.Logf("NOTE BAR %s, %s, %s: first eight %s ms; from the seventh on: median %s ms, slowest of %d %s ms", phase, person, path, strings.Join(early, " "), ms(later[len(later)/2]), len(later), ms(later[len(later)-1]))
		}
	}
	for _, phase := range []string{"open", "private, outside"} {
		if phase != "open" {
			testerPrivate(t, rig.Database, rig.Deps, listseed.SecondProject)
			apitest.SeedExec(t, rig.Database, "the statistics", `analyze`)
		}
		for _, person := range []string{"person-1", "person-0", "person-2"} {
			agents, messages := total(person, "agent"), total(person, "message")
			t.Logf("NOTE BAR %s, %s: %d marks of agents, %d of messages", phase, person, agents, messages)
			rig.Database.Pool.Reset()
			measure(phase, person, []string{"/api/v1/me/agents/state", "/api/v2/me/marks?kind=agent&limit=50", fmt.Sprintf("/api/v2/me/marks?kind=agent&limit=50&offset=%d", max(0, agents-50)),
				"/api/v2/me/marks?kind=message&limit=50", fmt.Sprintf("/api/v2/me/marks?kind=message&limit=50&offset=%d", max(0, messages-50)), "/api/v2/me/marks?limit=50"})
		}
	}
}
