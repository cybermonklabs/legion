//go:build testhooks

package projects_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

var issueWriteRoutes = []string{
	"PATCH /api/v1/issues/{key}", "PATCH /api/v2/issues/{key}", "PUT /api/v2/issues/{key}/state",
	"POST /api/v2/issues/{key}/status-writes", "POST /api/v1/issues/{key}/status-change",
}

var closedToRequestsLater = []string{
	"workflow_task_slots", "workflow_task_attempts", "workflow_task_ci_failures", "workflow_task_failure_rounds",
	"deploys", "branch_commits", "project_repository_ids", "workflow_merge_inclusions", "pull_request_link_reads",
}

func closeToRequests(t *testing.T, database *store.Store, tables ...string) {
	t.Helper()
	for _, table := range tables {
		apitest.SeedExec(t, database, "close "+table+" to requests",
			`revoke all on public.`+table+` from public, `+store.RequestRole+`, `+store.OpenRole)
	}
}

type writtenTree map[string]string

var hiddenInWrittenTree = []string{
	"parent", "hidden blocker", "hidden child", "hidden waiter", "closed top", "waits for the closed top", "hidden neighbour", "hidden in a tie",
}

func plantWrittenTree(t *testing.T, rig *testserver.PrivateProjectRig) writtenTree {
	t.Helper()
	tree := writtenTree{}
	const public, private = apitest.BrokerTestProject, apitest.PrivateTestProject
	file := func(name, project, parent string, blockers ...string) {
		t.Helper()
		keys := make([]string, 0, len(blockers))
		for _, blocker := range blockers {
			keys = append(keys, tree[blocker])
		}
		fields := map[string]any{"blocked_by": keys}
		if parent != "" {
			fields["parent"] = tree[parent]
		}
		tree[name] = rig.Issue(t, project, "It is the "+name, fields)
	}
	move := func(name, status string) {
		t.Helper()
		apitest.RequireTaken(t, "move the "+name+" to "+status,
			rig.AsPerson(t, http.MethodPatch, "/api/v2/issues/"+tree[name], map[string]any{"status": status}), http.StatusOK)
	}
	file("parent", private, "")
	file("other parent", public, "")
	file("hidden blocker", private, "")
	file("seen blocker", public, "")
	file("written", public, "parent", "hidden blocker", "seen blocker")
	file("hidden child", private, "written")
	file("seen child", public, "written")
	file("closing", public, "")
	file("hidden waiter", private, "", "closing")
	file("seen waiter", public, "", "closing")
	file("closed top", private, "")
	file("closed middle", public, "closed top")
	file("closed low", public, "closed middle")
	file("waits for the closed top", private, "", "closed top")
	file("neighbour", public, "")
	file("hidden neighbour", private, "")
	file("next neighbour", public, "")
	file("first in a tie", public, "")
	file("hidden in a tie", private, "")
	file("last in a tie", public, "")
	apitest.SeedExec(t, rig.Database, "give three issues one rank", `update issues set rank = (select rank from issues where key = $1) where key in ($2, $3)`,
		tree["first in a tie"], tree["hidden in a tie"], tree["last in a tie"])
	apitest.CreateSessionAsk(t, rig.Handler, tree["closed top"], "Is the top still needed?")
	posted := rig.AsPerson(t, http.MethodPost, "/api/v1/issues/"+tree["closed top"]+"/comments", map[string]any{"body": "Report on the top here."})
	apitest.RequireTaken(t, "comment on the closed top", posted, http.StatusCreated)
	apitest.SeedExec(t, rig.Database, "have a session report on the closed top", `insert into check_ins
		(issue_key, thread_id, owner_login, session_id, prompt, interval_hours, state, anchor_at, created_at, updated_at)
		values ($1, $2, 'alice', 'session-that-reports', 'Report here.', 2, 'active', now() - interval '1 day', now() - interval '1 day', now())`,
		tree["closed top"], apitest.DecodeBody[model.Comment](t, posted).ID)
	for _, name := range []string{"written", "hidden child", "seen child", "closing"} {
		move(name, "in_progress")
	}
	for _, name := range []string{"closed low", "closed middle", "closed top"} {
		move(name, "done")
	}
	return tree
}

type issueWrite struct {
	what, route, on string
	body            func(t *testing.T, rig *testserver.PrivateProjectRig, tree writtenTree) map[string]any
}

func issueWrites() []issueWrite {
	fields := func(body map[string]any) func(*testing.T, *testserver.PrivateProjectRig, writtenTree) map[string]any {
		return func(*testing.T, *testserver.PrivateProjectRig, writtenTree) map[string]any { return body }
	}
	statusWrite := func(on, status string) func(*testing.T, *testserver.PrivateProjectRig, writtenTree) map[string]any {
		return func(t *testing.T, rig *testserver.PrivateProjectRig, tree writtenTree) map[string]any {
			return map[string]any{
				"status": status, "expected_sequence": apitest.IssueLastSeq(t, rig.Database, tree[on]), "write_id": uuid.NewString(),
			}
		}
	}
	after := func(neighbour string) func(*testing.T, *testserver.PrivateProjectRig, writtenTree) map[string]any {
		return func(_ *testing.T, _ *testserver.PrivateProjectRig, tree writtenTree) map[string]any {
			return map[string]any{"rank": map[string]any{"after": tree[neighbour]}}
		}
	}
	return []issueWrite{
		{"a new title", "PATCH /api/v2/issues/{key}", "written", fields(map[string]any{"title": "It has a new title"})},
		{"a new priority", "PATCH /api/v2/issues/{key}", "written", fields(map[string]any{"priority": 1})},
		{"a parking", "PATCH /api/v1/issues/{key}", "written", fields(map[string]any{"status": "backlog"})},
		{"another parent", "PATCH /api/v2/issues/{key}", "written", func(_ *testing.T, _ *testserver.PrivateProjectRig, tree writtenTree) map[string]any {
			return map[string]any{"parent": tree["other parent"]}
		}},
		{"other blockers", "PATCH /api/v2/issues/{key}", "written", func(_ *testing.T, _ *testserver.PrivateProjectRig, tree writtenTree) map[string]any {
			return map[string]any{"blocked_by": []string{tree["next neighbour"]}}
		}},
		{"a move on the board beside a hidden issue", "PATCH /api/v2/issues/{key}", "written", after("neighbour")},
		{"a move on the board into a tie", "PATCH /api/v1/issues/{key}", "written", after("first in a tie")},
		{"a linked pull request", "PATCH /api/v2/issues/{key}", "written", func(_ *testing.T, _ *testserver.PrivateProjectRig, tree writtenTree) map[string]any {
			_, number, _ := strings.Cut(tree["written"], "-")
			return map[string]any{"external_links": []map[string]string{{"url": "https://github.com/acme/widgets/pull/" + number, "kind": "github_pr"}}}
		}},
		{"a close by a state write", "PUT /api/v2/issues/{key}/state", "closing", fields(map[string]any{"state": "done"})},
		{"a reopening by a state write", "PUT /api/v2/issues/{key}/state", "closing", fields(map[string]any{"state": "todo"})},
		{"a close by a status write", "POST /api/v2/issues/{key}/status-writes", "closing", statusWrite("closing", "done")},
		{"a reopening by a status write", "POST /api/v2/issues/{key}/status-writes", "closing", statusWrite("closing", "todo")},
		{"a close by a status change", "POST /api/v1/issues/{key}/status-change", "closing", fields(map[string]any{"status": "done"})},
		{"a reopening by a status change", "POST /api/v1/issues/{key}/status-change", "closing", fields(map[string]any{"status": "todo"})},
		{"a close by a patch", "PATCH /api/v2/issues/{key}", "closing", fields(map[string]any{"status": "done"})},
		{"a reopening below closed issues", "PATCH /api/v2/issues/{key}", "closed low", fields(map[string]any{"status": "todo"})},
	}
}

var (
	issueKeyInText = regexp.MustCompile(`\b(?:` + apitest.BrokerTestProject + `|` + apitest.PrivateTestProject + `)-[0-9]+\b`)
	differsByWrite = regexp.MustCompile(strings.Join([]string{
		`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`,
		`[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9:.]+(?:Z|[+-][0-9:]+)`,
		`"(?:number|rank|rank_revision|opened_event_id|event_id|text_sha256|content_hash)": ?(?:"[^"]*"|[0-9]+)`,
		`"event_ids": ?\[[0-9, ]*\]`,
		`/pull/[0-9]+`,
	}, "|"))
)

func (tree writtenTree) named(text string) string {
	names := make(map[string]string, len(tree))
	for name, key := range tree {
		names[key] = "<" + name + ">"
	}
	text = issueKeyInText.ReplaceAllStringFunc(text, func(key string) string {
		if name, planted := names[key]; planted {
			return name
		}
		return "<an issue of no tree>"
	})
	return differsByWrite.ReplaceAllStringFunc(text, func(differs string) string {
		if member, _, isMember := strings.Cut(differs, ":"); isMember && strings.HasPrefix(differs, `"`) {
			return member + `: "~"`
		}
		return "~"
	})
}

func (tree writtenTree) stored(t *testing.T, database *store.Store, after map[string]int) map[string][]string {
	t.Helper()
	stored := map[string][]string{}
	read := func(what, name, sql string, args ...any) {
		t.Helper()
		rows, err := database.Pool.Query(t.Context(), sql, args...)
		if err != nil {
			t.Fatalf("read the %s of the %s: %v", what, name, err)
		}
		texts, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read the %s of the %s: %v", what, name, err)
		}
		for index := range texts {
			texts[index] = tree.named(texts[index])
		}
		stored[name+", "+what] = texts
	}
	for name, key := range tree {
		read("events", name, `select (to_jsonb(e) - '{id,created_at,tx,writer_person,writer_recorded}'::text[])::text from events e where issue_key = $1 and seq > $2 order by seq`, key, after[name])
		read("row", name, `select jsonb_build_object('status', status, 'closed', closed_at is not null, 'parent', parent_key, 'priority', priority, 'title', title)::text
			from issues where key = $1`, key)
		read("links", name, `select kind || ' ' || target_key from issue_links where issue_key = $1 order by kind, target_key`, key)
		read("asks", name, `select state from asks where issue_key = $1 order by created_at, id`, key)
		read("comments", name, `select body from comments where issue_key = $1 order by created_at, id`, key)
		read("check-ins", name, `select state || ', restarted ' || (anchor_at > created_at) from check_ins where issue_key = $1 order by created_at, id`, key)
	}
	read("board order", "tree", `select key || case when rank = lag(rank) over board then ', as the one before' else '' end from issues
		where key = any($1) window board as (order by rank, created_at, key collate "C") order by rank, created_at, key collate "C"`,
		slices.Collect(maps.Values(tree)))
	return stored
}

func (tree writtenTree) sequences(t *testing.T, database *store.Store) map[string]int {
	t.Helper()
	after := map[string]int{}
	for name, key := range tree {
		after[name] = apitest.IssueLastSeq(t, database, key)
	}
	return after
}

// TestAWriteOfAnIssueOnTheRequestPoolStoresWhatTheSystemPoolStores plants two equal trees in each state of row security and
// sends each write of an issue to one of them as its route stands, and to the other with the route on the request pool. The
// writer sees neither the parent, one blocker and one child of the issue that they write, nor an issue that waits for it, nor
// the closed issue at the top of the tree that they reopen. Both trees hold the same rows afterwards, and both answers say the
// same and name none of these issues.
func TestAWriteOfAnIssueOnTheRequestPoolStoresWhatTheSystemPoolStores(t *testing.T) {
	t.Parallel()
	const limited = "dave@example.com"
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{
		Register:                 testserver.BesideRequests(t, roles.Load, storetest.RequestAsReleased, api.RegisterForTest),
		ParentStatusRuleProjects: []string{apitest.BrokerTestProject, apitest.PrivateTestProject},
	})
	states := []string{"row security is off and nobody is limited", "row security is off and a member is limited", "row security is on"}
	writers := map[string]string{
		states[0]: "erin@example.com", states[1]: "erin@example.com", states[2]: limited,
	}
	trees := map[string][2]writtenTree{}
	for _, state := range states {
		trees[state] = [2]writtenTree{plantWrittenTree(t, rig), plantWrittenTree(t, rig)}
	}
	rig.MakePrivate(t)
	closeToRequests(t, rig.Database, closedToRequestsLater...)
	testserver.AwaitBackgroundWrites(t, rig.Served)
	onRequests := testserver.MovedToRequests(t, rig.Served, rig.Handler, &roles, issueWriteRoutes...)

	limit := func() {
		testserver.SeedMember(t, rig.Database, rig.Deps, limited, "restricted", apitest.BrokerTestProject)
	}
	testserver.InEachRowSecurityState(t, rig.Database, &roles, limit, func(state testserver.RowSecurityState) {
		writer := writers[state.Name]
		for _, write := range issueWrites() {
			what := fmt.Sprintf("while %s, %s by %s", state.Name, write.what, writer)
			method, pattern, _ := strings.Cut(write.route, " ")
			send := func(handler http.Handler, tree writtenTree) string {
				t.Helper()
				answer := apitest.DispatchRequest(t, handler, method, strings.Replace(pattern, "{key}", tree[write.on], 1), write.body(t, rig, tree), writer)
				apitest.RequireTaken(t, what, answer, http.StatusOK)
				testserver.AwaitBackgroundWrites(t, rig.Served)
				for _, name := range hiddenInWrittenTree {
					if slices.Contains(issueKeyInText.FindAllString(answer.Body.String(), -1), tree[name]) {
						t.Errorf("%s: the answer names the %s, which the writer does not see: %s", what, name, answer.Body)
					}
				}
				return tree.named(answer.Body.String())
			}
			system, request := trees[state.Name][0], trees[state.Name][1]
			systemAfter, requestAfter := system.sequences(t, rig.Database), request.sequences(t, rig.Database)
			systemAnswer := send(rig.Handler, system)
			var requestAnswer string
			state.RequireRole(t, what, func() { requestAnswer = send(onRequests, request) })
			if got, want := sortedJSON(t, requestAnswer), sortedJSON(t, systemAnswer); got != want {
				t.Errorf("%s: on the request pool the answer is\n%s\nwant that of the system pool\n%s", what, got, want)
			}
			want, got := system.stored(t, rig.Database, systemAfter), request.stored(t, rig.Database, requestAfter)
			requireWriterOfEvents(t, rig.Database, what, writer, request, requestAfter)
			for _, rows := range slices.Sorted(maps.Keys(want)) {
				if !slices.Equal(got[rows], want[rows]) {
					t.Errorf("%s: on the request pool the %s are\n  %s\nwant those of the system pool\n  %s", what, rows,
						strings.Join(got[rows], "\n  "), strings.Join(want[rows], "\n  "))
				}
			}
		}
		requireHiddenWritesHappened(t, rig.Database, state.Name, trees[state.Name][1])
	})
}

func requireWriterOfEvents(t *testing.T, database *store.Store, what, writer string, tree writtenTree, after map[string]int) {
	t.Helper()
	for name, key := range tree {
		var others int
		if err := database.Pool.QueryRow(t.Context(), `select count(*) from events where issue_key = $1 and seq > $2 and (not writer_recorded or writer_person is distinct from $3)`,
			key, after[name], writer).Scan(&others); err != nil || others != 0 {
			t.Errorf("%s: %d events of the %s record another writer (%v)", what, others, name, err)
		}
	}
}

func requireHiddenWritesHappened(t *testing.T, database *store.Store, state string, tree writtenTree) {
	t.Helper()
	for name, want := range map[string]map[string]int{
		"parent":                   {"child.status": 1, "child.removed": 1},
		"hidden child":             {"issue.stopped": 1, "issue.updated": 1},
		"hidden waiter":            {"issue.eligibility_changed": 7},
		"closed top":               {"issue.updated": 1, "child.status": 1},
		"waits for the closed top": {"issue.eligibility_changed": 1},
		"hidden in a tie":          {"issue.updated": 1},
	} {
		for event, least := range want {
			var got int
			if err := database.Pool.QueryRow(context.Background(), `select count(*) from events where issue_key = $1 and type = $2`, tree[name], event).Scan(&got); err != nil {
				t.Fatalf("count the %s of the %s: %v", event, name, err)
			}
			if got < least {
				t.Errorf("while %s, the %s has %d %s, want at least %d", state, name, got, event, least)
			}
		}
	}
	var status, ask string
	if err := database.Pool.QueryRow(context.Background(), `select i.status, a.state from issues i join asks a on a.issue_key = i.key where i.key = $1`,
		tree["closed top"]).Scan(&status, &ask); err != nil || status != "in_progress" || ask != "open" {
		t.Errorf("while %s, the closed top is %s and its ask %s (%v), want in_progress and open", state, status, ask, err)
	}
	var restarted bool
	if err := database.Pool.QueryRow(context.Background(), `select anchor_at > created_at from check_ins where issue_key = $1`, tree["closed top"]).Scan(&restarted); err != nil || !restarted {
		t.Errorf("while %s, the reopening did not restart the check-in on the closed top (%v)", state, err)
	}
	var unmet string
	if err := database.Pool.QueryRow(context.Background(), `select payload->>'unmet_blockers' from events
		where issue_key = $1 and type = 'issue.updated' and payload->'changed' ? 'title' order by seq desc limit 1`, tree["written"]).Scan(&unmet); err != nil ||
		!strings.Contains(unmet, tree["hidden blocker"]) {
		t.Errorf("while %s, the event of the written issue stores the unmet blockers %s (%v), want %s among them", state, unmet, err, tree["hidden blocker"])
	}
}

func sortedJSON(t *testing.T, text string) string {
	t.Helper()
	var value any
	if err := json.Unmarshal([]byte(text), &value); err != nil {
		t.Fatalf("read the answer %s: %v", text, err)
	}
	sorted, err := json.MarshalIndent(value, "", " ")
	if err != nil {
		t.Fatalf("write the answer %s: %v", text, err)
	}
	return string(sorted)
}
