//go:build testhooks

package access_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

const hiddenAncestors = 2

var hiddenRowsCounted = map[string]string{
	"GET /api/v1/priorities": ".priorities[].work.by_status.triage",
	"GET /api/v2/priorities": ".items[].work.by_status.triage",
}

func TestV1ReadsKeepValuesBelowAHiddenParent(t *testing.T) {
	t.Parallel()
	compareReadsBelowAHiddenParent(t, false, 0)
}

func TestV1ReadsKeepValuesBelowAHiddenParentPart2(t *testing.T) {
	t.Parallel()
	compareReadsBelowAHiddenParent(t, false, 1)
}

func TestV2ReadsKeepValuesBelowAHiddenParent(t *testing.T) {
	t.Parallel()
	compareReadsBelowAHiddenParent(t, true, 0)
}

func TestV2ReadsKeepValuesBelowAHiddenParentPart2(t *testing.T) {
	t.Parallel()
	compareReadsBelowAHiddenParent(t, true, 1)
}

func compareReadsBelowAHiddenParent(t *testing.T, v2 bool, part int) {
	world := testserver.NewWorldBelowAnotherProject(t)
	pair := newAllPublicPair(t, world)
	drives := maps.Clone(testserver.ReadRowDrives)
	maps.Copy(drives, apitest.GetWriteDrives)
	senders := []apitest.DriveSend{world.BrokerSend("a session's token", world.Writer), testserver.PersonalSend("a person's token", world.PersonalWriter)}
	var names []string
	for _, route := range api.ServerRoutesForTest(pair.Request.Served) {
		name := route.Method + " " + route.Pattern
		if _, driven := drives[name]; driven && name != apitest.IntrospectionDocument && route.Method == http.MethodGet && strings.HasPrefix(route.Pattern, "/api/v2/") == v2 {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	half, driven := len(names)/2, names
	names = [][]string{names[:half], names[half:]}[part]
	compare := func(report func(route, path string, got, want any)) (answered int, inherited map[string]bool) {
		inherited = map[string]bool{}
		for _, name := range names {
			drive := drives[name]
			for _, sender := range senders {
				target := world.Fill(t, drive.Target)
				owner := pair.Owner.Serve(t, sender.Request(t, target))
				pair.Owner.AwaitWork(t)
				request := pair.Request.Serve(t, sender.Request(t, target))
				pair.Request.AwaitWork(t)
				if owner.Code != request.Code {
					report(name, "the status", request.Code, owner.Code)
					continue
				}
				if owner.Code < http.StatusMultipleChoices {
					answered++
				}
				var got, want any
				if json.Unmarshal(request.Body.Bytes(), &got) != nil || json.Unmarshal(owner.Body.Bytes(), &want) != nil {
					if request.Body.String() != owner.Body.String() {
						report(name, "the text", request.Body.String(), owner.Body.String())
					}
					continue
				}
				if strings.Contains(owner.Body.String(), `"resolved_priority":1`) {
					inherited[name] = true
				}
				if strings.HasSuffix(name, "/priorities") && !strings.Contains(owner.Body.String(), apitest.ParkedBelowTheHidden) {
					t.Errorf("%s holds no parked issue as the owner, so it compared none: %s", name, apitest.CutBody(owner.Body.String()))
				}
				for _, member := range drive.Volatile {
					apitest.DropMember(got, strings.Split(member.Path, "."))
					apitest.DropMember(want, strings.Split(member.Path, "."))
				}
				walkDifferences("", got, want, func(path string, got, want any) { report(name, path, got, want) })
			}
		}
		return answered, inherited
	}

	compare(func(route, path string, got, want any) {
		t.Errorf("while every project is public, %s answers %s = %s, and %s as the owner", route, path, apitest.CutBody(apitest.JsonOf(got)), apitest.CutBody(apitest.JsonOf(want)))
	})
	apitest.SeedExec(t, world.Raw, "admit the hidden project's holder", `insert into people (email, member_kind) values ($1, 'full')`, apitest.EveryProjectsHolder)
	apitest.MakeProjectPrivateTo(t, world.Raw, world.Rig.Deps.Events, apitest.HiddenAncestorsProject, apitest.EveryProjectsHolder)
	answered, inherited := compare(func(route, path string, got, want any) {
		if namesOnlyTheHidden(got, want) || hiddenRowsCounted[route] == path && countsOnlyTheHidden(got, want) {
			return
		}
		t.Errorf("%s answers %s = %s as the request role, and %s as the owner", route, path, apitest.CutBody(apitest.JsonOf(got)), apitest.CutBody(apitest.JsonOf(want)))
	})
	for _, route := range []string{
		"GET /api/v1/asks/open", "GET /api/v1/inbox", "GET /api/v1/issues", "GET /api/v1/issues/{key}", "GET /api/v1/me/replies",
		"GET /api/v1/projects/{key}/architecture", "GET /api/v2/issues", "GET /api/v2/me/inbox", "GET /api/v2/me/threads",
		"GET /api/v2/projects/{key}/issues", "GET /api/v2/projects/{key}/legion/board",
	} {
		if strings.Contains(route, " /api/v2/") == v2 && !slices.Contains(driven, route) {
			t.Errorf("no request drives %s, so nothing compares its inherited priority", route)
		}
		if slices.Contains(names, route) && !inherited[route] {
			t.Errorf("%s answers no inherited priority as the owner, so it compared none", route)
		}
	}
	t.Logf("%d reads answered, %d routes with an inherited priority", answered, len(inherited))
}

func walkDifferences(path string, got, want any, report func(path string, got, want any)) {
	switch wanted := want.(type) {
	case map[string]any:
		if have, ok := got.(map[string]any); ok {
			keys := maps.Clone(wanted)
			maps.Copy(keys, have)
			for _, key := range slices.Sorted(maps.Keys(keys)) {
				walkDifferences(path+"."+key, have[key], wanted[key], report)
			}
			return
		}
	case []any:
		if have, ok := got.([]any); ok && len(have) == len(wanted) {
			for index := range wanted {
				walkDifferences(path+"[]", have[index], wanted[index], report)
			}
			return
		}
	}
	if apitest.JsonOf(got) != apitest.JsonOf(want) {
		report(path, got, want)
	}
}

func namesOnlyTheHidden(got, want any) bool {
	named, ok := want.(string)
	return ok && strings.HasPrefix(named, apitest.HiddenAncestorsProject) && !strings.Contains(apitest.JsonOf(got), apitest.HiddenAncestorsProject)
}

func countsOnlyTheHidden(got, want any) bool {
	have, haveNumber := got.(float64)
	wanted, wantedNumber := want.(float64)
	return haveNumber && wantedNumber && have <= wanted && wanted-have <= hiddenAncestors
}

func TestInboxMarksFollowAPriorityFromAHiddenParent(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	apitest.SeedIssueWriteProjects(t, database)
	mounted := testserver.NewRLSServer(t, database, true, testserver.TestServerOptions{})
	apitest.SeedIssueWriteRow(t, database, "PRIV-1", "", "triage", "A", new(1))
	apitest.SeedIssueWriteRow(t, database, "PUB-1", "PRIV-1", "triage", "B", nil)
	apitest.SeedIssueWriteRow(t, database, "PUB-2", "", "triage", "C", nil)
	inherits := apitest.SeedUnreadThread(t, mounted.Handler, "/api/v1/issues/PUB-1/comments", "Inherits P1?")
	plain := apitest.SeedUnreadThread(t, mounted.Handler, "/api/v1/issues/PUB-2/comments", "No priority?")
	apitest.MakeProjectPrivateTo(t, database, api.ServerDepsForTest(mounted.Served).Events, "PRIV", "bob")

	taken := func() map[string]string {
		t.Helper()
		states := map[string]string{}
		for thread, name := range map[string]string{inherits: "inherited P1", plain: "no priority"} {
			_, unread := apitest.ThreadMark(t, database, "alice", thread)
			states[name] = fmt.Sprintf("read %t, dismissed %t", !unread, apitest.ThreadDismissal(t, database, "alice", thread) != nil)
		}
		return states
	}
	const untouched = "read false, dismissed false"
	for _, step := range []struct {
		filter string
		want   map[string]string
	}{
		{"none", map[string]string{"inherited P1": untouched, "no priority": "read true, dismissed true"}},
		{"P1", map[string]string{"inherited P1": "read true, dismissed true", "no priority": "read true, dismissed true"}},
	} {
		narrowed := map[string]any{"priority": []string{step.filter}}
		marked := apitest.MarkedThrough(t, mounted.Handler, "alice", time.Now(), narrowed)
		dismissed := apitest.DismissThrough(t, mounted.Handler, "alice", time.Now(), narrowed)
		if got := taken(); !maps.Equal(got, step.want) || marked != 1 || dismissed != 1 {
			t.Errorf("filter %s marked %d and dismissed %d threads and left %v, want one of each and %v", step.filter, marked, dismissed, got, step.want)
		}
	}
}

// PostgreSQL expects ten rows of a page and may join them by a loop. A few rows hash, so these settings
// leave a small test the plan that a large page can get.
var joinsByLoopsAlone = []string{"set local enable_hashjoin = off", "set local enable_mergejoin = off", "set local enable_material = off"}

func tracedRead(t *testing.T, mounted *testserver.RlsServer, person, path string) *httptest.ResponseRecorder {
	t.Helper()
	request := apitest.WithPerson(apitest.BrokerRequest(t, http.MethodGet, path, nil, "", ""), person)
	return mounted.Serve(t, request.WithContext(context.WithValue(request.Context(), apitest.CountedRead{}, true)))
}

func TestTheInboxAsksOnceForTheValuesAboveHiddenParents(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	apitest.SeedIssueWriteProjects(t, database)
	trace := &testserver.SpeedTrace{}
	mounted := testserver.NewRLSServer(t, database, true, testserver.TestServerOptions{Tracer: trace})
	apitest.SeedIssueWriteRow(t, database, "PRIV-1", "", "triage", "A", new(1))
	const questions = 12
	for number := range questions {
		key := fmt.Sprintf("PUB-%d", number+1)
		apitest.SeedIssueWriteRow(t, database, key, "PRIV-1", "triage", fmt.Sprintf("B%02d", number), nil)
		apitest.CreateSessionAsk(t, mounted.Handler, key, "Which way?")
	}
	apitest.SeedExec(t, database, "refresh the statistics", `analyze`)
	apitest.MakeProjectPrivateTo(t, database, api.ServerDepsForTest(mounted.Served).Events, "PRIV", "bob")

	reader := store.WithViewer(context.Background(), store.Viewer{Sees: []string{"PUB"}, Person: "alice"})
	for _, path := range []string{"/api/v1/inbox", "/api/v2/me/inbox"} {
		trace.Take()
		inbox := tracedRead(t, mounted, "alice", path)
		apitest.RequireTaken(t, "read "+path, inbox, http.StatusOK)
		if held := strings.Count(inbox.Body.String(), `"resolved_priority":1`); held < questions {
			t.Errorf("%s answers %d priorities from above the hidden parent, want one for each of the %d questions: %s", path, held, questions, apitest.CutBody(inbox.Body.String()))
		}
		sent, _ := trace.Take()
		calls := 0
		for _, statement := range sent {
			if !strings.Contains(statement.Sql, inheritedValuesFunction) {
				continue
			}
			plan := explaintest.AnalyzedPlanUnder(t, reader, api.ServerDepsForTest(mounted.Served).Store.Pool, statement.Sql, joinsByLoopsAlone, statement.Arguments...)
			for _, node := range explaintest.Nodes(t, plan) {
				if node.FunctionName == inheritedValuesFunction {
					calls += int(node.Loops)
				}
			}
		}
		if calls != 1 {
			t.Errorf("%s asks %d times for the values above hidden parents, want once", path, calls)
		}
	}
}

func TestHistoryRootEndsBelowAHiddenParent(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	hidden := rig.Issue(t, apitest.PrivateTestProject, "Hidden parent", nil)
	child := rig.Issue(t, apitest.BrokerTestProject, "Visible child", map[string]any{"parent": hidden, "assignee": apitest.UnlistedPerson, "spec": "# Child\n"})
	asked := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+child+"/asks", map[string]any{"question": "Which root?"}, apitest.BrokerTestPerson)
	apitest.RequireTaken(t, "ask on the child", asked, http.StatusCreated)
	apitest.RequireTaken(t, "answer the ask", apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/asks/"+apitest.DecodeBody[model.Ask](t, asked).ID+"/answer", map[string]any{"text": "This one."}, apitest.UnlistedPerson), http.StatusOK)
	apitest.SeedExec(t, rig.Database, "record a parent owner's review", `insert into artifact_reviews (artifact_id, version, state, kind, actor, event_seq)
		select id, 1, 'approved', 'parent_owner', '{"kind":"session","id":"planner"}', 1 from artifacts where issue_key = $1 and is_primary`, child)

	requireRoots := func(stage, root string, found map[string]int) {
		t.Helper()
		for _, path := range []string{"/api/v1/me/answers", "/api/v1/me/reviews"} {
			for filter, want := range maps.All(found) {
				listed := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path+filter, nil, apitest.UnlistedPerson)
				apitest.RequireTaken(t, stage+": GET "+path+filter, listed, http.StatusOK)
				rows := apitest.DecodeBody[struct {
					Rows []struct {
						Root string `json:"root"`
					} `json:"rows"`
				}](t, listed).Rows
				if len(rows) != want || want == 1 && rows[0].Root != root {
					t.Errorf("%s: GET %s%s answers rows %+v, want %s with root %s", stage, path, filter, rows, strconv.Itoa(want), root)
				}
			}
		}
	}
	requireRoots("while public", hidden, map[string]int{"": 1, "?root=" + hidden: 1, "?root=" + child: 1})
	rig.MakePrivate(t)
	requireRoots("once private", child, map[string]int{"": 1, "?root=" + hidden: 0, "?root=" + child: 1})
}

func TestThePlanOfAnIssueEndsAtAHiddenDescendant(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	above := rig.Issue(t, apitest.BrokerTestProject, "Visible above", nil)
	hidden := rig.Issue(t, apitest.PrivateTestProject, "Hidden between", map[string]any{"parent": above})
	below := rig.Issue(t, apitest.BrokerTestProject, "Visible below", map[string]any{"parent": hidden})
	testserver.CreateIssueDocument(t, rig.Handler, below, "plan.md", ":::plan_task{#below-task}\nWork below the hidden issue.\n:::\n")
	rig.MakePrivate(t)
	for person, holds := range map[string]bool{apitest.UnlistedPerson: false, apitest.BrokerTestPerson: true} {
		plan := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/issues/"+above+"/tree?view=plan", nil, person)
		apitest.RequireTaken(t, "read the plan as "+person, plan, http.StatusOK)
		for _, name := range []string{hidden, below, "below-task"} {
			if strings.Contains(plan.Body.String(), name) != holds {
				t.Errorf("the plan %s reads names %s: %t, want %t: %s", person, name, !holds, holds, plan.Body)
			}
		}
	}
}

// Control: join priority_resolved to each thread in inboxsql.MyRepliesPageRestFor, and the plan groups it, or
// reads it, once for each of the 13 threads.
func TestAPageOfThreadsReadsItsPrioritiesOnce(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	apitest.SeedIssueWriteProjects(t, database)
	trace := &testserver.SpeedTrace{}
	mounted := testserver.NewRLSServer(t, database, true, testserver.TestServerOptions{Tracer: trace})
	apitest.SeedIssueWriteRow(t, database, "PRIV-1", "", "triage", "A", new(1))
	inherits := map[string]bool{}
	for number := range 12 {
		key := fmt.Sprintf("PUB-%d", number+1)
		apitest.SeedIssueWriteRow(t, database, key, "PRIV-1", "triage", fmt.Sprintf("B%02d", number), nil)
		inherits[apitest.SeedUnreadThread(t, mounted.Handler, "/api/v1/issues/"+key+"/comments", "Inherits P1?")] = true
	}
	apitest.SeedIssueWriteRow(t, database, "PUB-13", "", "triage", "C", nil)
	inherits[apitest.SeedUnreadThread(t, mounted.Handler, "/api/v1/issues/PUB-13/comments", "No priority?")] = false
	apitest.SeedExec(t, database, "refresh the statistics", `analyze`)

	type row struct {
		Thread   string  `json:"thread_id"`
		Priority *int    `json:"resolved_priority"`
		From     *string `json:"priority_from"`
	}
	rowsOf := map[string]func([]byte) []row{
		"/api/v1/me/replies?state=unread": func(body []byte) []row {
			var page struct{ Rows []row }
			if err := json.Unmarshal(body, &page); err != nil {
				t.Fatal(err)
			}
			return page.Rows
		},
		"/api/v2/me/inbox?state=unread": func(body []byte) []row {
			var page struct{ Items []struct{ Thread *row } }
			if err := json.Unmarshal(body, &page); err != nil {
				t.Fatal(err)
			}
			var rows []row
			for _, item := range page.Items {
				if item.Thread != nil {
					rows = append(rows, *item.Thread)
				}
			}
			return rows
		},
	}
	for _, reader := range []struct {
		name, source string
		viewer       store.Viewer
		calls        int
	}{
		{"a reader who sees every issue", "PRIV-1", store.Viewer{Person: "alice", Sees: []string{"PRIV", "PUB"}, Open: true}, 0},
		{"a reader who misses the parent", "", store.Viewer{Person: "alice", Sees: []string{"PUB"}}, 1},
	} {
		if reader.source == "" {
			apitest.MakeProjectPrivateTo(t, database, api.ServerDepsForTest(mounted.Served).Events, "PRIV", "bob")
		}
		for path, rows := range rowsOf {
			trace.Take()
			answer := tracedRead(t, mounted, "alice", path)
			apitest.RequireTaken(t, "read "+path, answer, http.StatusOK)
			sent, _ := trace.Take()
			read := rows(answer.Body.Bytes())
			if len(read) != len(inherits) {
				t.Fatalf("%s reads %d threads by %s, want %d: %s", reader.name, len(read), path, len(inherits), apitest.CutBody(answer.Body.String()))
			}
			for _, thread := range read {
				priority, from := 0, ""
				if thread.Priority != nil {
					priority = *thread.Priority
				}
				if thread.From != nil {
					from = *thread.From
				}
				if inherited := inherits[thread.Thread]; inherited && (priority != 1 || from != reader.source) || !inherited && (thread.Priority != nil || thread.From != nil) {
					t.Errorf("%s reads the priority %d from %q on a thread by %s, where it inherits: %t, want its source %q", reader.name, priority, from, path, inherited, reader.source)
				}
			}
			objects, calls := 0, 0
			for _, statement := range sent {
				if !strings.Contains(statement.Sql, "message_replies") {
					continue
				}
				plan := explaintest.AnalyzedPlanUnder(t, store.WithViewer(context.Background(), reader.viewer), api.ServerDepsForTest(mounted.Served).Store.Pool, statement.Sql, joinsByLoopsAlone, statement.Arguments...)
				nodes := explaintest.Nodes(t, plan)
				for index, node := range nodes {
					readsPriorities := node.CTE == "priority_resolved" || node.Type == "Aggregate" && slices.ContainsFunc(nodes, func(child explaintest.Node) bool {
						return child.Parent == index && child.Type == "CTE Scan" && strings.HasPrefix(child.CTE, "priority_resolved")
					})
					if node.FunctionName == inheritedValuesFunction {
						calls += int(node.Loops)
					}
					if !readsPriorities || node.Loops == 0 {
						continue
					}
					objects++
					if node.Loops != 1 {
						t.Errorf("%s: %s reads the priorities of its page %.0f times, want once:\n%s", reader.name, path, node.Loops, plan)
					}
				}
			}
			if objects == 0 || calls != reader.calls {
				t.Errorf("%s: %s reads its priorities at %d places and asks %d times for the values above hidden parents, want one place or more and %d", reader.name, path, objects, calls, reader.calls)
			}
		}
	}
}

const (
	hiddenParentTitle    = "Hidden parent of a visible child"
	hiddenParentQuestion = "Which way for the hidden parent?"
	hiddenParentMove     = " moved from `triage` to `done` (`include_children`)"
	hiddenParentIntro    = "Dispatch changed these issues.\n\n"
)

type readsBelowAHiddenParent struct {
	*testserver.PrivateProjectRig
	hidden, document, ask, status, quoting string
}

func newReadsBelowAHiddenParent(t *testing.T, options testserver.TestServerOptions) readsBelowAHiddenParent {
	t.Helper()
	rig := testserver.NewPrivateProjectRig(t, options)
	hidden := rig.Issue(t, apitest.PrivateTestProject, hiddenParentTitle, map[string]any{"priority": 1})
	visible := rig.Issue(t, apitest.BrokerTestProject, "Visible child", map[string]any{"parent": hidden})
	for issue, question := range map[string]string{hidden: hiddenParentQuestion, visible: "Which way for the child?"} {
		apitest.CreateSessionAsk(t, rig.Handler, issue, question)
		for _, person := range []string{apitest.BrokerTestPerson, apitest.UnlistedPerson} {
			root := apitest.CreateThreadComment(t, rig.Handler, issue, map[string]any{"body": "Is it urgent?"}, person)
			apitest.SessionComment(t, rig.Handler, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "Yes.", "reply_to": root.ID})
		}
	}
	document := testserver.CreateIssueDocument(t, rig.Handler, visible, "choices.md", ":::ask{#fork}\nLeft or right?\n:::\n").ID
	testserver.AwaitSettled(t, rig.Database, document)
	ask := apitest.RequireBlockAsk(t, rig.Handler, visible, document, "fork")
	status := testserver.StoreLegacyStatusComment(t, rig, visible, hiddenParentIntro+contracts.DispatchStatusCommentBulletPrefix+hidden+hiddenParentMove)
	indexed := rig.AsPerson(t, http.MethodGet, "/api/v2/comments/"+status+"/body", nil)
	apitest.RequireTaken(t, "read the status comment's blocks", indexed, http.StatusOK)
	blocks := apitest.DecodeBody[api.CommentBodyV2ForTest](t, indexed).Blocks
	if len(blocks) != 2 {
		t.Fatalf("the status comment has %d blocks, want its intro and its list: %s", len(blocks), indexed.Body)
	}
	comments := "/api/v1/issues/" + visible + "/comments"
	quoting := apitest.SessionComment(t, rig.Handler, comments, map[string]any{"body": "Noted.", "reply_to": status, "reply_to_block": blocks[1].ID}).ID
	replied := apitest.SessionComment(t, rig.Handler, comments, map[string]any{"body": "Left, as before.", "ask_id": ask}).ID
	apitest.SeedExec(t, rig.Database, "have the ask's reply quote the status comment",
		`update comments set replies_to_block = (select replies_to_block from comments where id = $1) where id = $2`, quoting, replied)
	testserver.AwaitBackgroundWrites(t, rig.Served)
	return readsBelowAHiddenParent{PrivateProjectRig: rig, hidden: hidden, document: document, ask: ask, status: status, quoting: quoting}
}

func (reads readsBelowAHiddenParent) Answer(t *testing.T, path string, request *http.Request) any {
	t.Helper()
	response := reads.Serve(request)
	apitest.RequireTaken(t, "read "+path, response, http.StatusOK)
	answer := apitest.DecodeBody[any](t, response)
	apitest.DropMember(answer, []string{"as_of"})
	apitest.DropMember(answer, []string{"asks", "*", "age_seconds"})
	return answer
}

func (reads readsBelowAHiddenParent) As(t *testing.T, person, path string) any {
	t.Helper()
	return reads.Answer(t, path, apitest.NewDispatchRequest(t, http.MethodGet, path, nil, person))
}

func withoutRowsOf(answer any, issue string) any {
	switch held := answer.(type) {
	case map[string]any:
		for name, member := range held {
			held[name] = withoutRowsOf(member, issue)
		}
	case []any:
		return slices.DeleteFunc(held, func(row any) bool {
			text := apitest.JsonOf(row)
			return strings.Contains(text, `"key":"`+issue+`"`) || strings.Contains(text, `"issue_key":"`+issue+`"`)
		})
	}
	return answer
}

func differencesOf(got, before any) []string {
	var found []string
	walkDifferences("", got, before, func(path string, got, before any) {
		have, counts := got.(float64)
		had, counted := before.(float64)
		if counts && counted {
			path += fmt.Sprintf(" %v to %v", had, have)
		}
		found = append(found, path)
	})
	slices.Sort(found)
	return slices.Compact(found)
}

// One reader keeps the hidden parent's project and one loses it. Each answer is compared with what the
// same person read while every project was public, now and at a past time, so a row or a value that is
// lost fails as one that is shown does. No route lets a reply in an ask's thread quote a comment of
// another thread, so the fixture writes that one quote into the row.
func TestReadsBelowAHiddenParentWithholdTheParentAlone(t *testing.T) {
	t.Parallel()
	reads := newReadsBelowAHiddenParent(t, testserver.TestServerOptions{})
	past := "as_of=" + url.QueryEscape(apitest.DatabaseCut(t, reads.Database).String())
	open := "/api/v1/asks/open?author_session=" + apitest.SessionActor()["id"].(string)
	stored := len(hiddenParentIntro + contracts.DispatchStatusCommentBulletPrefix + reads.hidden + hiddenParentMove)
	shown := len(hiddenParentIntro + contracts.DispatchStatusCommentHiddenMove)
	oneAskFewer := []string{".asks[].priority_from", ".count 2 to 1", ".waiting_on_human 2 to 1"}
	paths := []struct {
		path     string
		withheld []string
	}{
		{"/api/v2/asks?include=thread", []string{".count 3 to 2", ".items[].thread.replies[].reply_block.text", ".total 3 to 2", ".waiting_on_human 3 to 2"}},
		{"/api/v2/asks?include=thread&source=artifact:" + reads.document, []string{".items[].thread.replies[].reply_block.text"}},
		{"/api/v2/me/threads", []string{".items[].priority_from", ".total 2 to 1"}},
		{"/api/v2/comments/" + reads.status + "?include=blocks", []string{
			".blocks.blocks[].text", fmt.Sprintf(".blocks.blocks[].to %d to %d", stored, shown), ".body", ".replies[].reply_block.text",
		}},
		{open, oneAskFewer},
		{open + "&" + past, oneAskFewer},
		{"/api/v1/inbox", []string{"[].priority_from", "[].thread.replies[].reply_block.text"}},
		{"/api/v1/inbox?" + past, []string{"[].priority_from"}},
		{"/api/v1/asks/" + reads.ask, []string{".replies[].reply_block.text"}},
		{"/api/v1/asks/" + reads.ask + "?" + past, nil},
		{"/api/v1/comments/" + reads.status, []string{".comment.body", ".replies[].reply_block.text"}},
		{"/api/v1/comments/" + reads.status + "?" + past, []string{".comment.body"}},
		{"/api/v1/comments/" + reads.quoting, []string{".comment.reply_block.text"}},
		{"/api/v1/comments/" + reads.quoting + "?" + past, nil},
	}
	people := []string{apitest.BrokerTestPerson, apitest.UnlistedPerson}
	public := map[string]any{}
	for _, read := range paths {
		for _, person := range people {
			public[person+read.path] = reads.As(t, person, read.path)
		}
	}
	reads.MakePrivate(t)
	for _, read := range paths {
		for _, person := range people {
			got, before, want := reads.As(t, person, read.path), public[person+read.path], []string(nil)
			if person == apitest.UnlistedPerson {
				before, want = withoutRowsOf(before, reads.hidden), read.withheld
				for _, name := range []string{reads.hidden, hiddenParentTitle, hiddenParentQuestion} {
					if strings.Contains(apitest.JsonOf(got), name) {
						t.Errorf("GET %s as %s names %q: %s", read.path, person, name, apitest.CutBody(apitest.JsonOf(got)))
					}
				}
			}
			if found := differencesOf(got, before); !slices.Equal(found, want) {
				t.Errorf("GET %s as %s differs from its answer while every project was public at %q, want %q: %s", read.path, person, found, want, apitest.CutBody(apitest.JsonOf(got)))
			}
		}
	}
}

// A read whose caller loses a project between its gates and its snapshot starts again, so its gates and
// its snapshot agree. Here the read may not start again, and only its snapshot knows of the loss.
func TestReadsBelowAHiddenParentGoByTheReaderOfTheirSnapshot(t *testing.T) {
	t.Parallel()
	hook := &testserver.AfterTheViewerRead{}
	reads := newReadsBelowAHiddenParent(t, testserver.TestServerOptions{Tracer: hook})
	give := func(visibility string) {
		apitest.SeedExec(t, reads.Database, "make the parent's project "+visibility, `update projects set owner = $2, visibility = $3 where key = $1`,
			apitest.PrivateTestProject, apitest.BrokerTestPerson, visibility)
	}
	hook.Act = func() { give(model.ProjectPrivate) }
	for _, path := range []string{"/api/v2/asks?include=thread", "/api/v1/inbox", "/api/v2/me/threads"} {
		give(model.ProjectPublic)
		var late atomic.Int64
		request := apitest.NewDispatchRequest(t, http.MethodGet, path, nil, apitest.UnlistedPerson)
		ctx := context.WithValue(request.Context(), apitest.ExpectsLateSnapshots{}, &late)
		ctx = context.WithValue(ctx, core.ReadAttemptKeyForTest{}, core.NewReadAttemptForTest(core.ReadAttemptFieldsForTest{Began: true}))
		hook.Ran.Store(false)
		hook.Armed.Store(true)
		got := reads.Answer(t, path, request.WithContext(ctx))
		if !hook.Ran.Load() || late.Load() != 1 {
			t.Fatalf("GET %s lost the project after its gates: %t, and opened %d snapshots after that, want one", path, hook.Ran.Load(), late.Load())
		}
		if found := differencesOf(got, reads.As(t, apitest.UnlistedPerson, path)); len(found) != 0 {
			t.Errorf("GET %s, whose caller lost the project before its snapshot, differs from the answer without the project at %q: %s", path, found, apitest.CutBody(apitest.JsonOf(got)))
		}
	}
}
