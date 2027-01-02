//go:build testhooks

package issuelists_test

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/issuestest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestAPriorityAtACutListsTheIssuesThatItListedThen: the list of a priority at a cut is, issue for issue and in
// its order, the list that the present gave at that moment. The cut is the very time of the last write before
// it, which counts as past. After it issues get another parent, lose theirs or get one, a branch hangs elsewhere
// and its middle stands alone, an issue and a parent change their own priorities, an issue is only touched, and
// one is new. One issue had a parent of the priority long before the cut and had left it by then.
func TestAPriorityAtACutListsTheIssuesThatItListedThen(t *testing.T) {
	t.Parallel()
	handler, database, settle := issuestest.NewIssueAtCutServer(t)
	const project, queue, line = "APCT", "apct-cut-the-queue", "apct-hold-the-line"
	apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v2/projects", map[string]string{"key": project, "name": "Priorities at a cut"}, "alice")
	for _, priority := range []string{queue, line} {
		apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v2/priorities", map[string]any{"id": priority, "title": "The priority " + priority}, "alice")
	}
	issue := func(title, parent string, advances ...string) string {
		t.Helper()
		fields := map[string]any{}
		if parent != "" {
			fields["parent"] = parent
		}
		if len(advances) > 0 {
			fields["advances"] = advances
		}
		return apitest.CreateAtCutIssue(t, handler, project, title, fields)
	}
	change := func(key string, fields map[string]any) {
		t.Helper()
		apitest.AsOfWrite(t, handler, http.MethodPatch, "/api/v2/issues/"+key, fields, "alice")
	}
	root, other := issue("Advances the queue", "", queue), issue("Advances nothing", "")
	issue("A child that stays as it is", root)
	touched, moves, loses := issue("A child that is renamed", root), issue("A child that moves away", root), issue("A child that loses its parent", root)
	branch := issue("A branch that hangs elsewhere later", root)
	middle := issue("Its middle, which stands alone later", branch)
	issue("Its leaf", middle)
	gets, left := issue("A child of the other that moves here", other), issue("A child that had left before", root)
	change(left, map[string]any{"parent": other})
	drops, takes := issue("Drops the queue", "", queue), issue("Takes the queue", "")
	issue("The child of a parent that drops it", drops)
	issue("The child of a parent that takes it", takes)
	both := issue("Advances both", "", queue, line)
	issue("A child with a priority of its own", both, line)
	last := issue("Comes to the queue with the last write before the cut", other)
	settle()
	change(last, map[string]any{"parent": root})

	targets := []string{"advances=" + queue, "advances=" + line, "advances=" + queue + "&advances=" + line, "advances=none", "advances=any"}
	for _, target := range slices.Clone(targets) {
		if target != "advances=none" {
			targets = append(targets, target+"&own=true")
		}
	}
	list := func(target string, at *asof.Cut) []string {
		t.Helper()
		keys := []string{}
		for {
			sent := fmt.Sprintf("/api/v2/issues?project=%s&%s&limit=4&offset=%d", project, target, len(keys))
			if at != nil {
				sent = testserver.WithAsOf(t, sent, *at)
			}
			read, _ := issuestest.ReadAsAlice[issuePageAtCut](t, handler, sent)
			if keys = append(keys, read.keys()...); len(keys) >= read.Total || len(read.Items) == 0 {
				return keys
			}
		}
	}
	lists := map[string][]string{}
	for _, target := range targets {
		for _, order := range []string{"", "&sort=-rank", "&sort=created"} {
			if lists[target+order] = list(target+order, nil); len(lists[target+order]) == 0 {
				t.Fatalf("%s lists nothing before the cut, so the read at the cut would prove nothing", target+order)
			}
		}
	}
	if listed := lists["advances="+queue]; len(listed) <= 4 || !slices.Contains(listed, last) || slices.Contains(listed, left) {
		t.Fatalf("the queue lists %v before the cut, want more than a page, with %s and without %s", listed, last, left)
	}
	var written time.Time
	if err := database.Pool.QueryRow(t.Context(), `select max(created_at) from events where issue_key = $1`, last).Scan(&written); err != nil {
		t.Fatalf("read the time of the last write: %v", err)
	}
	cut := asof.CutAt(written)
	apitest.AwaitDatabasePast(t, database, cut.Time())

	change(touched, map[string]any{"title": "A child with another name"})
	change(left, map[string]any{"title": "Had left before, and has another name"})
	change(moves, map[string]any{"parent": other})
	change(loses, map[string]any{"parent": nil})
	change(gets, map[string]any{"parent": root})
	change(branch, map[string]any{"parent": other})
	change(middle, map[string]any{"parent": nil})
	change(drops, map[string]any{"advances": []string{}})
	change(takes, map[string]any{"advances": []string{queue}})
	change(both, map[string]any{"advances": []string{line}})
	issue("New after the cut", root)
	settle()

	for asked, then := range lists {
		if past := list(asked, &cut); !slices.Equal(past, then) {
			t.Errorf("%s at the cut lists %v, and the present listed %v at that moment", asked, past, then)
		}
	}
	if now := list("advances="+queue, nil); slices.Equal(now, lists["advances="+queue]) {
		t.Fatalf("the queue still lists %v, so nothing that the cut must leave out was written", now)
	}
}

// TestAPriorityAtACutReadsTheIssuesOfThePriorityAlone: a list of a priority at a cut walks from the issues that
// name it down to their children, and reads for it the events that name one of them as a parent and the rows of
// the issues of those events. PostgreSQL has no statistics of the parent in an event, and expects one event in
// two hundred for each. With thirty state events an issue it then takes all of `issues` for the cheaper way,
// wherever a step lets it choose, and reads it again for each issue of the walk. Twice as many issues stand
// beside the priority, and nobody touches one after the cut.
func TestAPriorityAtACutReadsTheIssuesOfThePriorityAlone(t *testing.T) {
	t.Parallel()
	sent := &storetest.SentStatements{}
	handler, database, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Store: storetest.SentStore(t, storetest.Open(t), sent)})
	const project, priority, below, others, states = "APCR", "apcr-a-wide-priority", 150, 300, 30
	apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v2/projects", map[string]string{"key": project, "name": "A walk at a cut"}, "alice")
	apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v2/priorities", map[string]any{"id": priority, "title": "Advanced by many"}, "alice")
	touched := apitest.CreateAtCutIssue(t, handler, project, "Advances nothing", nil)
	apitest.AsOfWrite(t, handler, http.MethodPatch, "/api/v2/issues/"+touched, map[string]any{"title": "Advances nothing at all"}, "alice")
	root := apitest.CreateAtCutIssue(t, handler, project, "Root", map[string]any{"advances": []string{priority}})
	cut := apitest.DatabaseCut(t, database)
	apitest.AwaitDatabasePast(t, database, cut.Time())
	template := readCutBulkTemplate(t, database)
	write := func(first, count int, title, parent string) {
		t.Helper()
		standing := make([]cutBulkState, states)
		for state := range standing {
			standing[state] = cutBulkState{at: fmt.Sprintf(`%s - interval '%d minutes'`, cut.Literal(), 180-state), parent: parent, blocked: `'{}'::text[]`}
		}
		cutBulk{project: project, first: first, count: count, title: title, states: standing}.Write(t, database, template)
	}
	write(1001, below, `'Below the root ' || n`, fmt.Sprintf(`case when n <= 1005 then '%s' else '%s-' || (1001 + (n - 1006) / 5) end`, root, project))
	write(2001, others, `'Another issue ' || n`, `null`)
	apitest.VacuumUntilAllVisible(t, database, "issues")
	apitest.VacuumUntilAllVisible(t, database, "events")

	before := sent.StatementCount()
	target := testserver.WithAsOf(t, "/api/v2/issues?advances="+priority, cut)
	if page, _ := issuestest.ReadAsAlice[issuePageAtCut](t, handler, target); page.Total != below+1 {
		t.Fatalf("GET %s lists %d issues, want the %d of the priority", target, page.Total, below+1)
	}
	walks := 0
	for _, statement := range sent.StatementsSince(before) {
		if !strings.Contains(statement.SQL, "advances_spread as (") {
			continue
		}
		plan, text := apitest.AnalyzeSent(t, database, statement)
		for _, node := range plan.EveryNode() {
			if node.SubplanName != "CTE advances_spread" {
				continue
			}
			walks++
			for relation, want := range map[string]float64{"issues": 3 * (below + 1), "events": (states + 6) * (below + 1)} {
				if read := node.RowsRead(relation); read == 0 || read > want {
					t.Errorf("the walk of a priority with %d issues reads %.0f rows of %s, want 1 to %.0f, with %d issues beside them:\n%s", below+1, read, relation, want, others, text)
				}
			}
		}
	}
	if walks != 1 {
		t.Fatalf("GET %s walks from the priority in %d statements, want 1", target, walks)
	}
}
