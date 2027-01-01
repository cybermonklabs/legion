//go:build testhooks

package projects_test

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/issuestest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"

	apiMoveIssues "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/benchtime"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/explaintest"
)

const backlogMoveIndex = "events_backlog_moves"

const dropBacklogMoveIndex = "drop index " + backlogMoveIndex

const backlogMoveProject = "BACK"

const (
	backlogMoveFleetPriority = "backlog-the-fleet"
	backlogMoveOwnPriority   = "backlog-on-its-own"
)

const (
	backlogMoveEventsFrom     = 300
	backlogMoveEventsSpan     = 200
	backlogMoveFleetInBacklog = 8
	backlogMoveOwnInBacklog   = 8
	backlogMoveUnplacedCount  = 3
	backlogMoveBystanders     = 120
)

const (
	backlogMoveMover      = `{"kind":"user","id":"bob"}`
	backlogMoveMoverLogin = "bob"
	backlogMoveOtherLogin = "alice"
)

var backlogMoveElsewhere = []string{"triage", "todo", "in_progress", "needs_review"}

var backlogMoveStatuses = slices.Concat(backlogMoveElsewhere, []string{"backlog", "icebox"})

type backlogMove struct {
	at    time.Time
	login string
}

type backlogMoveHistory struct {
	events        int
	backlogBefore bool
	recorded      bool
}

func (h backlogMoveHistory) Write(t testing.TB, random *rand.Rand, key, status string, start time.Time) ([][]any, *backlogMove) {
	t.Helper()
	actorColumn := slices.Index(apitest.SeededEventColumns, "actor")
	rows := make([][]any, 0, h.events)
	var newest *backlogMove
	current := "triage"
	add := func(seq int, kind, payload string, mover bool) {
		at := start.Add(time.Duration(seq) * time.Minute)
		row := apitest.SeededEvent(key, seq, kind, payload, at)
		if mover {
			row[actorColumn] = backlogMoveMover
		}
		rows = append(rows, row)
	}
	move := func(seq int, to string, mover bool, changed ...string) {
		current = to
		add(seq, "issue.updated", issuestest.SeededIssuePayload(t, to, changed...), mover)
		if slices.Contains(apiMoveIssues.PriorityBacklogStatusesForTest, to) {
			login := backlogMoveOtherLogin
			if mover {
				login = backlogMoveMoverLogin
			}
			newest = &backlogMove{at: start.Add(time.Duration(seq) * time.Minute), login: login}
		}
	}

	last := h.events - min(10+random.IntN(40), h.events/3)
	forced := map[int]string{}
	if h.backlogBefore {
		for index, to := range []string{"backlog", "todo", "icebox", "in_progress"} {
			forced[2+(index+1)*(last-2)/5] = to
		}
	}
	pool := backlogMoveElsewhere
	if h.backlogBefore {
		pool = backlogMoveStatuses
	}
	add(1, "issue.created", issuestest.SeededIssuePayload(t, current), false)
	for seq := 2; seq <= h.events; seq++ {
		forcedTo, isForced := forced[seq]
		switch {
		case seq == last && h.recorded:
			changed := []string{"status"}
			if random.IntN(2) == 0 {
				changed = append(changed, "assignee")
			}
			move(seq, status, true, changed...)
		case seq == last:
			current = status
			add(seq, "comment.created", `{}`, false)
		case seq == last-1 && current == status:
			away := "triage"
			if status == away {
				away = "todo"
			}
			move(seq, away, false, "status")
		case seq < last && (isForced || random.IntN(12) == 0):
			to := forcedTo
			if !isForced {
				to = pool[random.IntN(len(pool))]
			}
			if to == current {
				add(seq, "comment.created", `{}`, false)
				continue
			}
			move(seq, to, false, "status")
		case random.IntN(7) == 0:
			add(seq, "issue.updated", issuestest.SeededIssuePayload(t, current, "title"), false)
		default:
			add(seq, "comment.created", `{}`, false)
		}
	}
	return rows, newest
}

type backlogMoveCorpus struct {
	database   *store.Store
	priorities []string
	statuses   map[string]string
	moves      map[string]backlogMove
	backlog    []string
	unrecorded string
}

func seedBacklogMoveCorpus(t *testing.T) backlogMoveCorpus {
	t.Helper()
	_, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	base := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	random := rand.New(rand.NewPCG(5, 6))
	corpus := backlogMoveCorpus{
		database:   database,
		priorities: []string{backlogMoveFleetPriority, backlogMoveOwnPriority},
		statuses:   map[string]string{}, moves: map[string]backlogMove{},
	}
	var issues, eventRows, nodes, tuples [][]any
	backlogEvents := func() backlogMoveHistory {
		return backlogMoveHistory{events: backlogMoveEventsFrom + random.IntN(backlogMoveEventsSpan), backlogBefore: true, recorded: true}
	}
	addIssue := func(status string, parent *string, history backlogMoveHistory, priorities ...string) string {
		number := len(issues) + 1
		key := apitest.SeededIssueKey(backlogMoveProject, number)
		rows, move := history.Write(t, random, key, status, base.Add(time.Duration(number)*24*time.Hour))
		issues = append(issues, apitest.SeededIssueRow{
			Key: key, Project: backlogMoveProject, Number: number, Title: "Backlog move work " + key,
			Status: status, Parent: parent, Rank: apitest.SeededRank(number), At: base, LastSeq: len(rows),
		}.Values())
		eventRows = append(eventRows, rows...)
		corpus.statuses[key] = status
		if move != nil {
			corpus.moves[key] = *move
		}
		for _, priority := range priorities {
			tuples = append(tuples, apitest.SeededAdvancesTuple(key, priority, base))
		}
		return key
	}
	backlogStatus := func(index int) string {
		return apiMoveIssues.PriorityBacklogStatusesForTest[index%len(apiMoveIssues.PriorityBacklogStatusesForTest)]
	}

	root := addIssue("todo", nil, backlogMoveHistory{events: 60, recorded: true}, backlogMoveFleetPriority)
	for index := range backlogMoveFleetInBacklog {
		if index == 0 {
			corpus.backlog = append(corpus.backlog, addIssue(backlogStatus(index), &root, backlogEvents(), backlogMoveOwnPriority))
			continue
		}
		addIssue(backlogStatus(index), &root, backlogEvents())
	}
	for _, status := range []string{"todo", "in_progress"} {
		addIssue(status, &root, backlogEvents())
	}
	for index := range backlogMoveOwnInBacklog {
		corpus.backlog = append(corpus.backlog, addIssue(backlogStatus(index), nil, backlogEvents(), backlogMoveOwnPriority))
	}
	addIssue("needs_review", nil, backlogEvents(), backlogMoveOwnPriority)
	corpus.unrecorded = addIssue("backlog", nil,
		backlogMoveHistory{events: backlogMoveEventsFrom + random.IntN(backlogMoveEventsSpan)}, backlogMoveOwnPriority)
	corpus.backlog = append(corpus.backlog, corpus.unrecorded)
	for index := range backlogMoveUnplacedCount {
		addIssue(backlogStatus(index), nil, backlogEvents())
	}
	for index := range backlogMoveBystanders {
		addIssue(backlogMoveElsewhere[index%len(backlogMoveElsewhere)], nil, backlogMoveHistory{events: 20 + random.IntN(41), recorded: true})
	}

	for index, id := range corpus.priorities {
		nodes = append(nodes, apitest.SeededPriorityNode(t, id, "Priority "+id, "Work in backlog under it.",
			"alice", fmt.Sprintf("p%02d", index), base))
	}
	apitest.CopySeededRows(t, database, "projects", apitest.SeededProjectColumns, [][]any{apitest.SeededProject(backlogMoveProject, len(issues), base)})
	apitest.CopySeededRows(t, database, "issues", apitest.SeededIssueColumns, issues)
	apitest.CopySeededRows(t, database, "events", apitest.SeededEventColumns, eventRows)
	apitest.CopySeededRows(t, database, "priority_nodes", apitest.SeededNodeColumns, nodes)
	apitest.CopySeededRows(t, database, "priority_tuples", apitest.SeededTupleColumns, tuples)
	recorded := 0
	for _, key := range corpus.backlog {
		if _, moved := corpus.moves[key]; moved {
			recorded++
		}
	}
	if _, moved := corpus.moves[corpus.unrecorded]; moved || recorded != len(corpus.backlog)-1 {
		t.Fatalf("the corpus records a move of %d of the second fault's %d rows, want every one but %s", recorded, len(corpus.backlog), corpus.unrecorded)
	}
	t.Logf("the corpus holds %d issues and %d events; the second fault lists %d of the issues, %d of them with a recorded move",
		len(issues), len(eventRows), len(corpus.backlog), recorded)
	return corpus
}

func (c backlogMoveCorpus) standingInBacklog() int {
	listed := 0
	for _, status := range c.statuses {
		if slices.Contains(apiMoveIssues.PriorityBacklogStatusesForTest, status) {
			listed++
		}
	}
	return listed
}

func projectListingArguments(project string, moved bool) []any {
	return []any{project, []string{}, "", (*time.Time)(nil), []string{}, false, []int16{}, false,
		(*time.Time)(nil), (*time.Time)(nil), []string{}, false, false, moved, false, "", ""}
}

var backlogMoveSchemas = []struct {
	name    string
	setup   []string
	control bool
}{
	{"with events_backlog_moves", nil, false},
	{"with events_backlog_moves dropped, as on main", []string{dropBacklogMoveIndex}, true},
	{"with an index of every event under the name events_backlog_moves", []string{
		dropBacklogMoveIndex,
		"create index " + backlogMoveIndex + " on events (issue_key, seq)",
	}, true},
	{"with a partial index of every issue.updated under the name events_backlog_moves", []string{
		dropBacklogMoveIndex,
		"create index " + backlogMoveIndex + " on events (issue_key, seq) where type = 'issue.updated'",
	}, true},
}

// If this test fails because it is brittle, delete it.
func TestTheBacklogMoveReadsTheNewestMoveThroughItsIndex(t *testing.T) {
	t.Parallel()
	corpus := seedBacklogMoveCorpus(t)
	apitest.SettleSpeedCorpus(t, corpus.database)
	checkedPlan := func(t testing.TB, plan json.RawMessage, part, subject string) json.RawMessage {
		if part == "" {
			return plan
		}
		return planSubplan(t, plan, part, subject)
	}
	ctx := context.Background()
	keys := explaintest.NewIndexKeys(corpus.database.Pool)
	connection, err := corpus.database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection for the generic plans: %v", err)
	}
	defer connection.Release()
	var listed []string
	if err := corpus.database.Pool.QueryRow(ctx, `select array_agg(key) from issues where project_key = $1`, backlogMoveProject).Scan(&listed); err != nil {
		t.Fatalf("read the keys of %s: %v", backlogMoveProject, err)
	}

	statements := []struct {
		name, sql, part string
		arguments       []any
		reads           int
	}{
		{"the second fault", apiMoveIssues.PriorityReadQueryForTest, priorityBacklogListCTE, []any{corpus.priorities, []string{}}, len(corpus.backlog)},
		{"a block with ?moved=true", apiMoveIssues.IssueRowsQueryForTest, "", []any{listed, true}, corpus.standingInBacklog()},
	}
	for statementNumber, statement := range statements {
		parameters, literals := benchtime.PreparedArguments(t, statement.name, statement.arguments...)
		for schemaNumber, schema := range backlogMoveSchemas {
			withSeqScansOff := append([]string{"set local enable_seqscan = off"}, schema.setup...)
			withBitmapScansOff := append([]string{"set local enable_seqscan = off", "set local enable_bitmapscan = off"}, schema.setup...)
			plans := []struct {
				name string
				plan json.RawMessage
			}{
				{"the generic plan", explaintest.AnalyzedGenericPlan(t, ctx, connection,
					fmt.Sprintf("backlog_move_%d_%d", statementNumber, schemaNumber), statement.sql,
					parameters, literals, withSeqScansOff...)},
				{"the plan for its values", explaintest.AnalyzedPlanUnder(t, ctx, corpus.database.Pool, statement.sql,
					withSeqScansOff, statement.arguments...)},
				{"the plan for its values with the default settings", explaintest.AnalyzedPlanUnder(t, ctx, corpus.database.Pool,
					statement.sql, schema.setup, statement.arguments...)},
				{"the plan for its values with bitmap scans off", explaintest.AnalyzedPlanUnder(t, ctx, corpus.database.Pool,
					statement.sql, withBitmapScansOff, statement.arguments...)},
			}
			for _, plan := range plans {
				subject := fmt.Sprintf("%s under %s %s", statement.name, plan.name, schema.name)
				read := checkedPlan(t, plan.plan, statement.part, subject)
				if !schema.control {
					requireBacklogMoveThroughItsIndex(t, keys, read, subject, statement.reads)
					continue
				}
				explaintest.RequireControlFails(t, subject, "a control",
					"a read through the partial index from a read of the issue's other events", read,
					func(t testing.TB) { requireBacklogMoveThroughItsIndex(t, keys, read, subject, statement.reads) })
			}
		}
	}
}

func describeBacklogMoveRead(node apitest.AnalyzedNode) string {
	described := node.NodeType
	if node.ScanDirection == "Backward" {
		described += " Backward"
	}
	if node.IndexName != "" {
		described += " using " + node.IndexName
	}
	if node.RelationName != "" {
		described += " on " + node.RelationName
	}
	var bitmap []string
	for _, child := range node.Plans {
		for _, under := range child.EveryNode() {
			if under.NodeType == "Bitmap Index Scan" {
				bitmap = append(bitmap, under.IndexName)
			}
		}
	}
	if len(bitmap) > 0 {
		described += " through a bitmap of " + strings.Join(bitmap, " and ")
	}
	return described
}

type backlogMoveRead struct {
	node  apitest.AnalyzedNode
	under string
}

func backlogMoveReads(t testing.TB, plan json.RawMessage) []backlogMoveRead {
	t.Helper()
	var root apitest.AnalyzedNode
	if err := json.Unmarshal(plan, &root); err != nil {
		t.Fatalf("decode the plan: %v\n%s", err, plan)
	}
	var reads []backlogMoveRead
	var visit func(node apitest.AnalyzedNode, under string)
	visit = func(node apitest.AnalyzedNode, under string) {
		if node.IsBacklogMoveRead() {
			reads = append(reads, backlogMoveRead{node: node, under: under})
		}
		if node.NodeType != "Result" {
			under = node.NodeType
		}
		for _, child := range node.Plans {
			visit(child, under)
		}
	}
	visit(root, "")
	return reads
}

func requireBacklogMoveThroughItsIndex(t testing.TB, keys *explaintest.IndexKeys, plan json.RawMessage, subject string, reads int) {
	t.Helper()
	keys.RequireIndexKeyed(t, plan, backlogMoveIndex, subject, explaintest.CondRequired)
	var loops float64
	for _, read := range backlogMoveReads(t, plan) {
		node, described := read.node, describeBacklogMoveRead(read.node)
		loops += node.Loops
		t.Logf("%s reads events by %s under a %s, on `%s`, with the Filter `%s`: %v times, %v rows each time, %v rows removed by its Filter and %v by a recheck each time",
			subject, described, read.under, node.IndexCond, node.Filter, node.Loops, node.Rows, node.RemovedByFilter, node.RemovedByRecheck)
		if node.NodeType != "Index Scan" || node.ScanDirection != "Backward" || node.IndexName != backlogMoveIndex {
			t.Errorf("%s reads events by %s, want only an Index Scan Backward using %s:\n%s", subject, described, backlogMoveIndex, plan)
			continue
		}
		if read.under != "Limit" {
			t.Errorf("%s reads %s under a %s, want it right under the lateral's Limit, so it stops at the first entry it reads:\n%s",
				subject, described, read.under, plan)
		}
		if node.Filter != "" {
			t.Errorf("%s reads %s with the Filter `%s`, so the index holds events the lateral does not want:\n%s",
				subject, described, node.Filter, plan)
		}
		if node.Rows > 1 || node.RemovedByFilter > 0 || node.RemovedByRecheck > 0 {
			t.Errorf("%s reads %s for %v rows each time it runs, and removes %v by its Filter and %v by a recheck each time, want at most one row and none removed:\n%s",
				subject, described, node.Rows, node.RemovedByFilter, node.RemovedByRecheck, plan)
		}
	}
	if loops == 0 {
		t.Errorf("%s ran no read of events, so its plan shows nothing of how it reads them:\n%s", subject, plan)
	} else if loops != float64(reads) {
		t.Errorf("%s reads events %v times in all, want once for each of the %d rows in backlog or icebox it reads the move of:\n%s",
			subject, loops, reads, plan)
	}
}

type backlogMoveAnswer struct {
	Count      int                         `json:"count"`
	ByPriority map[string]int              `json:"by_priority"`
	Backlog    []model.PriorityIssue       `json:"backlog"`
	Listing    []displaymodel.IssueSummary `json:"listing"`
}

func backlogMoveAnswers(t *testing.T, database *store.Store, priorities, setup []string) backlogMoveAnswer {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the read's transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	for _, statement := range setup {
		if _, err := tx.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	var answer backlogMoveAnswer
	var read apiMoveIssues.PriorityReadAnswerForTest
	if err := tx.QueryRow(ctx, apiMoveIssues.PriorityReadQueryForTest, priorities, []string{}).Scan(apiMoveIssues.PriorityReadAnswerTargetsForTest(&read)...); err != nil {
		t.Fatalf("run the priorities read's statement: %v", err)
	}
	answer.Count, answer.ByPriority, answer.Backlog = apiMoveIssues.PriorityFaultResolveForTest(apiMoveIssues.PriorityReadAnswerParkedForTest(&read), true)
	keys, err := apiMoveIssues.ReadIssueKeysForTest(ctx, tx, apiMoveIssues.ListingTextKeysForTest(apiMoveIssues.ListingTextPairEveryForTest(apiMoveIssues.ListingTextsNowForTest(&apiMoveIssues.ListingTextsV1ForTest))), projectListingArguments(backlogMoveProject, true)...)
	if err != nil {
		t.Fatalf("read the listing's keys: %v", err)
	}
	if answer.Listing, err = issuestest.ReadIssuesByKey(ctx, tx, keys, true); err != nil {
		t.Fatalf("read the listing's issues: %v", err)
	}
	return answer
}

func requireBacklogMoveCells(t *testing.T, read, key string, want *backlogMove, at *time.Time, by *model.Actor) bool {
	t.Helper()
	if want == nil {
		if at != nil || by != nil {
			t.Errorf("%s says %s was moved at %v by %v, want neither: no event of it records a move into backlog or icebox", read, key, at, by)
		}
		return false
	}
	if at == nil || !at.Equal(want.at) || by == nil || by.Kind != "user" || by.ID != want.login {
		t.Errorf("%s says %s was moved at %v by %v, want its newest move into backlog or icebox, at %v by %s",
			read, key, at, by, want.at, want.login)
	}
	return true
}

func TestTheBacklogMoveAnswersTheRowsItAnswersWithoutItsIndex(t *testing.T) {
	t.Parallel()
	corpus := seedBacklogMoveCorpus(t)
	apitest.SettleSpeedCorpus(t, corpus.database)
	withIndex := backlogMoveAnswers(t, corpus.database, corpus.priorities, nil)

	if withIndex.Count != len(corpus.backlog) || len(withIndex.Backlog) != len(corpus.backlog) {
		t.Fatalf("the second fault counts %d rows and lists %d, want all %d of its rows of the corpus listed",
			withIndex.Count, len(withIndex.Backlog), len(corpus.backlog))
	}
	movedIntoBacklog := 0
	for _, issue := range withIndex.Backlog {
		var want *backlogMove
		if move, moved := corpus.moves[issue.Key]; moved {
			want = &move
		}
		if requireBacklogMoveCells(t, "the second fault", issue.Key, want, issue.MovedAt, issue.MovedBy) {
			movedIntoBacklog++
		}
	}
	if len(withIndex.Listing) != len(corpus.statuses) {
		t.Fatalf("the listing answers %d rows, want the %d issues of the project", len(withIndex.Listing), len(corpus.statuses))
	}
	movedListed := 0
	for _, issue := range withIndex.Listing {
		var want *backlogMove
		if move, moved := corpus.moves[issue.Key]; moved && slices.Contains(apiMoveIssues.PriorityBacklogStatusesForTest, issue.Status) {
			want = &move
		}
		if requireBacklogMoveCells(t, "the listing with ?moved=true", issue.Key, want, issue.MovedAt, issue.MovedBy) {
			movedListed++
		}
	}
	if movedIntoBacklog != len(corpus.backlog)-1 || movedListed != corpus.standingInBacklog()-1 {
		t.Fatalf("the second fault answers a move for %d rows and the listing for %d, want %d and %d: every row but %s",
			movedIntoBacklog, movedListed, len(corpus.backlog)-1, corpus.standingInBacklog()-1, corpus.unrecorded)
	}
}
