//go:build !race && testhooks

package issues_test

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const priorityListPage = 50

type priorityListRequest struct {
	name    string
	query   string
	paged   bool
	v2      bool
	answers int
}

var priorityListRequests = []priorityListRequest{
	{name: "the list", answers: listCorpusLargest},
	{name: "the open list", query: "&open=true", answers: listCorpusLargestOpen},
	{name: "a page of 50", query: fmt.Sprintf("&limit=%d", priorityListPage), paged: true, answers: listCorpusLargest},
	{name: "a page of 50 on /api/v2", query: fmt.Sprintf("&limit=%d", priorityListPage), paged: true, v2: true, answers: listCorpusLargest},
}

func TestAPriorityListAnswersWithinItsBoundOnEveryPlan(t *testing.T) {
	t.Parallel()
	corpus := seedListCorpus(t)
	t.Log(corpus.String())
	forced := newForcedPlan(t, corpus.database, "force_custom_plan")
	for _, request := range priorityListRequests {
		t.Run(request.name, func(t *testing.T) {
			target := request.Target(corpus)
			answer, reads := listingStatementsSent(t, forced.handler, forced.trace, target)
			listed := request.listed(t, target, answer)
			logRankRevisionPlan(t, corpus, forced, request.name, listed)
			t.Run("buffers", func(t *testing.T) {
				warmed := forced.warm(t, target, time.Now(), time.Hour)
				readings := forced.explainReads(t, reads, warmed)
				reading := readingOf(readings)
				t.Logf("EXPLAIN (ANALYZE, BUFFERS, SERIALIZE) of the %d statements of %s (plan_cache_mode = %s, jit = %s; %.0f shared buffers sending their rows):\n%s",
					len(reads), request.name, reading.mode, reading.jit, reading.serialized, reading.plan)
				if over := request.runViolations(t, corpus, reads, readings, listed); len(over) != 0 {
					t.Errorf("%s reads more than its shape allows:\n%s", request.name, strings.Join(over, "\n"))
				}
			})
			t.Run("on a connection that forces the generic plan", func(t *testing.T) {
				requirePlannedForItsValues(t, corpus.database, target, listingReadStatements)
			})
		})
	}
}

func (p forcedPlan) explainReads(t *testing.T, reads []apitest.SpeedStatement, runs int) []forcedPlanReading {
	t.Helper()
	readings := make([]forcedPlanReading, len(reads))
	for index, read := range reads {
		readings[index] = p.explain(t, read, runs)
	}
	return readings
}

func readingOf(readings []forcedPlanReading) forcedPlanReading {
	whole := forcedPlanReading{jit: readings[0].jit, mode: readings[0].mode, top: apitest.AnalyzedNode{NodeType: "Statements"}}
	for _, reading := range readings {
		whole.top.Plans = append(whole.top.Plans, reading.top)
		whole.top.SharedHitBlocks += reading.top.SharedHitBlocks
		whole.top.SharedReadBlocks += reading.top.SharedReadBlocks
		whole.serialized += reading.serialized
		whole.plan += reading.plan + "\n"
	}
	return whole
}

func (request priorityListRequest) Target(corpus listCorpus) string {
	if request.v2 {
		return "/api/v2/issues?advances=" + corpus.priorities[0] + request.query
	}
	return "/api/v1/issues?advances=" + corpus.priorities[0] + request.query
}

func (request priorityListRequest) listed(t *testing.T, target string, answer *httptest.ResponseRecorder) []displaymodel.IssueSummary {
	t.Helper()
	switch {
	case request.v2:
		listed := apitest.DecodeBody[core.LogPageForTest[displaymodel.IssueSummary]](t, answer)
		if len(listed.Items) != priorityListPage || listed.Total == nil || *listed.Total != request.answers {
			t.Fatalf("%s answers %d issues of %v, want %d of %d", target, len(listed.Items), listed.Total, priorityListPage, request.answers)
		}
		return listed.Items
	case request.paged:
		page := apitest.DecodeBody[displaymodel.IssueSummaryPage](t, answer)
		if len(page.Issues) != priorityListPage || page.Total != request.answers {
			t.Fatalf("%s answers %d issues of %d, want %d of %d", target, len(page.Issues), page.Total, priorityListPage, request.answers)
		}
		return page.Issues
	}
	issues := apitest.DecodeBody[[]displaymodel.IssueSummary](t, answer)
	if len(issues) != request.answers {
		t.Fatalf("%s answers %d issues, want %d", target, len(issues), request.answers)
	}
	return issues
}

const priorityListProbeBlocks = 3

const viewerProjectsReads = 3

const rankRevisionsFunction = "dispatch_issue_rank_revisions"

const rankRevisionsPlanningBlocks = 20

var rankRevisionsTables = []string{"delivery_rank_issue_revisions", "issues", "projects"}

var viewerProjectsPlan = regexp.MustCompile(`\((InitPlan \d+)\)\.col1 OR \(ANY \((?:\w+\.)?project_key = \(hashed SubPlan \d+\)\.col1\)\)`)

type relationShape struct {
	full   int
	walks  []string
	ranges int
	probes int
	links  int
	inside map[string]int
	plans  int
}

var priorityListShapes = map[bool]map[string]relationShape{
	false: {
		"issues":                        {full: 1, walks: []string{"issues_list_order"}, links: 1},
		"priority_members":              {full: 2, ranges: 1},
		"artifacts":                     {full: 1},
		"issue_resolved":                {full: 1},
		"priority_tuples":               {full: 1},
		"issue_links":                   {full: 1},
		"priority_nodes":                {full: 2},
		"projects":                      {full: 1 + viewerProjectsReads},
		"delivery_rank_issue_revisions": {probes: 1},
		rankRevisionsFunction:           {walks: []string{"issues_project_rank_order"}, inside: map[string]int{"delivery_rank_issue_revisions": 1, "projects": viewerProjectsReads}, plans: 1},
		"pull_request_heads":            {links: 1},
		"workflow_run_launches":         {links: 1},
		"workflow_run_reports":          {links: 1},
		"workflow_task_pull_requests":   {links: 1},
		"workflow_task_slots":           {links: 1},
		"events":                        {probes: 1, links: 1},
	},
	true: {
		"issues":                        {probes: 2, links: 1},
		"priority_members":              {walks: []string{"priority_members_order", "priority_members_pkey"}, ranges: 1, probes: 1},
		"artifacts":                     {probes: 1},
		"issue_resolved":                {probes: 1},
		"priority_tuples":               {full: 1},
		"issue_links":                   {full: 1},
		"priority_nodes":                {full: 3, probes: 1},
		"projects":                      {full: viewerProjectsReads, probes: 1},
		"delivery_rank_issue_revisions": {probes: 1},
		rankRevisionsFunction:           {probes: 1, inside: map[string]int{"delivery_rank_issue_revisions": 1, "projects": viewerProjectsReads}},
		"pull_request_heads":            {links: 1},
		"workflow_run_launches":         {links: 1},
		"workflow_run_reports":          {links: 1},
		"workflow_task_pull_requests":   {links: 1},
		"workflow_task_slots":           {links: 1},
		"events":                        {probes: 1, links: 1},
	},
}

var priorityListV2PageShape = func() map[string]relationShape {
	shape := maps.Clone(priorityListShapes[true])
	shape["issues"] = relationShape{walks: []string{"issues_list_order"}, probes: 2, links: 1}
	delete(shape, rankRevisionsFunction)
	return shape
}()

func readsFacts(read apitest.SpeedStatement) bool { return read.Sql == api.IssueFactsQueryForTest }

func (request priorityListRequest) runViolations(t *testing.T, corpus listCorpus, reads []apitest.SpeedStatement, readings []forcedPlanReading, listed []displaymodel.IssueSummary) []string {
	t.Helper()
	if request.v2 {
		links := 0
		for _, issue := range listed {
			links += len(issue.BlockedBy)
		}
		return corpus.bufferViolations(t, readingOf(readings), priorityListV2PageShape, len(listed), links)
	}
	linksByIssue := make(map[string]int, len(listed))
	for _, issue := range listed {
		linksByIssue[issue.Key] = len(issue.BlockedBy)
	}
	over, from := []string{}, 0
	for last := range reads {
		run := reads[from : last+1]
		facts := slices.IndexFunc(run, readsFacts)
		if last+1 < len(reads) && (!readsFacts(reads[last+1]) || facts < 0) {
			continue
		}
		if facts < 0 {
			t.Fatalf("%s has a run of %d statements without the facts read", request.name, len(run))
		}
		keys := run[facts].Arguments[0].([]string)
		links := 0
		for _, key := range keys {
			count, found := linksByIssue[key]
			if !found {
				t.Fatalf("%s read the facts of %s without returning it", request.name, key)
			}
			links += count
		}
		shape := priorityListShapes[len(keys) <= priorityListPage]
		over = append(over, corpus.bufferViolations(t, readingOf(readings[from:last+1]), shape, len(keys), links)...)
		from = last + 1
	}
	return over
}

func (c listCorpus) bufferViolations(t *testing.T, reading forcedPlanReading, shape map[string]relationShape, rows, links int) []string {
	t.Helper()
	touched, scanned := c.tableBlocks(t, reading)
	named := map[string]bool{}
	for table := range touched {
		named[table] = true
	}
	for table := range shape {
		named[table] = true
	}
	tables := slices.Sorted(maps.Keys(named))
	for _, row := range shape {
		for _, index := range row.walks {
			named[index] = true
		}
		for other := range row.inside {
			named[other] = true
		}
	}
	pages := c.pagesOf(t, slices.Collect(maps.Keys(named)))
	over := []string{}
	for _, table := range tables {
		row := shape[table]
		bound := int64(row.full)*pages[table] + int64((row.ranges+row.probes)*priorityListProbeBlocks*rows) + int64(row.links*priorityListProbeBlocks*links) + int64(row.plans*rankRevisionsPlanningBlocks)
		widest := int64(0)
		for _, index := range row.walks {
			widest = max(widest, pages[index])
		}
		bound += widest
		for other, reads := range row.inside {
			bound += int64(reads) * pages[other]
		}
		if touched[table] > float64(bound) {
			over = append(over, fmt.Sprintf("%s: %.0f blocks, over its bound of %d (%d full scans of its %d pages, a whole walk of the largest of %v (%d pages), %d range walks and %d probe nodes of %d rows, and %d probe nodes of %d blocker links, at %d blocks each; and inside the function full scans of %v and %d plans of its statement at %d blocks each)",
				table, touched[table], bound, row.full, pages[table], row.walks, widest, row.ranges, row.probes, rows, row.links, links, priorityListProbeBlocks, row.inside, row.plans, rankRevisionsPlanningBlocks))
		}
	}
	if outside := reading.buffers() + reading.serialized - scanned; outside > 0 {
		over = append(over, fmt.Sprintf("outside every scan of a table: %.0f blocks, over its bound of 0 (%.0f sending the rows read; the rest a node above every scan read: the TOAST of the values it reads, among them)", outside, reading.serialized))
	}
	return over
}

func (c listCorpus) tableBlocks(t *testing.T, reading forcedPlanReading) (map[string]float64, float64) {
	t.Helper()
	touched, scanned := map[string]float64{}, 0.0
	indexes := []string{}
	for _, node := range reading.top.EveryNode() {
		if node.IndexName != "" && node.RelationName == "" {
			indexes = append(indexes, node.IndexName)
		}
	}
	tableOf := c.indexTables(t, indexes)
	viewerProjects := map[string]bool{}
	for _, node := range reading.top.EveryNode() {
		for _, named := range viewerProjectsPlan.FindAllStringSubmatch(node.Filter+node.IndexCond, -1) {
			viewerProjects[named[1]] = true
		}
	}
	for _, node := range reading.top.EveryNode() {
		table := node.RelationName
		if viewerProjects[node.SubplanName] {
			table = "projects"
		}
		if node.FunctionName == rankRevisionsFunction {
			table = rankRevisionsFunction
		}
		if table == "" && node.IndexName != "" {
			table = tableOf[node.IndexName]
		}
		if table == "" {
			continue
		}
		own := node.SharedHitBlocks + node.SharedReadBlocks
		for _, child := range node.Plans {
			own -= child.SharedHitBlocks + child.SharedReadBlocks
		}
		touched[table] += own
		scanned += own
	}
	return touched, scanned
}

func (c listCorpus) pagesOf(t *testing.T, names []string) map[string]int64 {
	t.Helper()
	rows, err := c.database.Pool.Query(context.Background(),
		"select relname, pg_relation_size(oid) / current_setting('block_size')::bigint from pg_class where relname = any($1) and relkind in ('r', 'i')", names)
	if err != nil {
		t.Fatalf("read the pages of %v: %v", names, err)
	}
	defer rows.Close()
	pages := map[string]int64{}
	for rows.Next() {
		var name string
		var held int64
		if err := rows.Scan(&name, &held); err != nil {
			t.Fatalf("read the pages of %v: %v", names, err)
		}
		pages[name] = held
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the pages of %v: %v", names, err)
	}
	return pages
}

func (c listCorpus) indexTables(t *testing.T, indexes []string) map[string]string {
	t.Helper()
	rows, err := c.database.Pool.Query(context.Background(),
		"select i.relname, r.relname from pg_index x join pg_class i on i.oid = x.indexrelid join pg_class r on r.oid = x.indrelid where i.relname = any($1)", indexes)
	if err != nil {
		t.Fatalf("read the tables of %v: %v", indexes, err)
	}
	defer rows.Close()
	tables := map[string]string{}
	for rows.Next() {
		var index, table string
		if err := rows.Scan(&index, &table); err != nil {
			t.Fatalf("read the tables of %v: %v", indexes, err)
		}
		tables[index] = table
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the tables of %v: %v", indexes, err)
	}
	return tables
}

const readEveryIssueInRankRevisions = `
	do $plant$
	declare
		held text := pg_get_functiondef('public.dispatch_read_issue_rank_revisions(text[])'::regprocedure);
		planted text := replace(held, 'join public.issues i on i.key = asked.key',
			'join public.issues i on i.key = asked.key and (select sum(length(every_issue.title)) from public.issues every_issue) >= 0');
	begin
		if held like '%every_issue%' then
			return;
		end if;
		if planted = held then
			raise exception 'the function has no place for the planted read: %', held;
		end if;
		execute planted;
	end
	$plant$`

// If this test fails because it is brittle, delete it.
func TestTheListsBufferBoundFailsEachPlantedRead(t *testing.T) {
	t.Parallel()
	corpus := seedListCorpus(t)
	forced := newForcedPlan(t, corpus.database, "force_custom_plan")
	for _, plant := range []struct {
		name       string
		request    priorityListRequest
		wrap       string
		names      string
		serialized bool
		function   string
	}{
		{"a second pass over the issues heap", priorityListRequests[0],
			"select listed.*, planted.read from (%s) listed cross join (select sum(length(title)) as read from issues) planted", "issues: ", false, ""},
		{"a read of every issue's TOAST above every scan", priorityListRequests[0],
			"select listed.*, planted.read from (%s) listed cross join (select sum(length(search)) as read from issues) planted", "outside every scan of a table: ", false, ""},
		{"a list that returns every issue's TOAST", priorityListRequests[0],
			"select listed.*, returned.search from (%s) listed join issues returned on returned.key = listed.key", "outside every scan of a table: ", true, ""},
		{"a page that reads every issue", priorityListRequests[2],
			"select listed.*, planted.read from (%s) listed cross join (select sum(length(title)) as read from issues) planted", "issues: ", false, ""},
		{"a rank-revision function that also reads every issue, for a page", priorityListRequests[2],
			"%s", rankRevisionsFunction + ": ", false, readEveryIssueInRankRevisions},
		{"a rank-revision function that also reads every issue, for the list", priorityListRequests[0],
			"%s", rankRevisionsFunction + ": ", false, readEveryIssueInRankRevisions},
	} {
		t.Run(plant.name, func(t *testing.T) {
			if plant.function != "" {
				apitest.SeedExec(t, corpus.database, plant.name, plant.function)
			}
			target := plant.request.Target(corpus)
			answer, reads := listingStatementsSent(t, forced.handler, forced.trace, target)
			listed := plant.request.listed(t, target, answer)
			readings := make([]forcedPlanReading, len(reads))
			for index, read := range reads {
				if index == len(reads)-1 {
					read.Sql = fmt.Sprintf(plant.wrap, read.Sql)
				}
				readings[index] = forced.explainPlanted(t, read)
			}
			reading := readingOf(readings)
			over := plant.request.runViolations(t, corpus, reads, readings, listed)
			if !slices.ContainsFunc(over, func(line string) bool { return strings.HasPrefix(line, plant.names) }) {
				t.Errorf("the planted read %q is not caught by the buffer arm by %q: its violations are %q; the plan:\n%s",
					plant.name, strings.TrimSuffix(plant.names, ": "), over, reading.plan)
			}
			if plant.serialized && reading.serialized == 0 {
				t.Errorf("the planted read %q returns every issue's search vector, and sending its rows read no shared buffer: the arm does not see the TOAST a read returns", plant.name)
			}
			t.Logf("%s is caught: %s", plant.name, strings.Join(over, "; "))
		})
	}
}

func TestAPriorityListAnswersWhileAWriterHoldsItsTables(t *testing.T) {
	t.Parallel()
	corpus := seedListCorpus(t)
	forced := newForcedPlan(t, corpus.database, "force_custom_plan")
	for _, request := range priorityListRequests {
		t.Run(request.name, func(t *testing.T) {
			target := request.Target(corpus)
			answer, reads := listingStatementsSent(t, forced.handler, forced.trace, target)
			listed := request.listed(t, target, answer)
			warmed := forced.warm(t, target, time.Now(), time.Hour)
			tables := corpus.planTables(t, readingOf(forced.explainReads(t, reads, warmed)))
			for _, read := range []struct {
				name    string
				planted bool
			}{
				{"the server's read", false},
				{"a read that first takes SHARE on issues", true},
			} {
				t.Run(read.name, func(t *testing.T) {
					serverRequest := apitest.NewDispatchRequest(t, http.MethodGet, target, nil, "alice")
					run := func() error {
						response := httptest.NewRecorder()
						forced.handler.ServeHTTP(response, serverRequest)
						if response.Code != http.StatusOK {
							return fmt.Errorf("read %s: status %d: %.300s", target, response.Code, response.Body.String())
						}
						return nil
					}
					if read.planted {
						run = forced.readTakingShare(reads[0])
					}
					blocked := corpus.readWhileAWriterHolds(t, forced, tables, listed[0].Key, run)
					switch {
					case read.planted && !strings.Contains(blocked, "ShareLock on issues"):
						t.Errorf("the planted read waits on %q, want the lock arm to name its ShareLock on issues", blocked)
					case !read.planted && blocked != "":
						t.Errorf("%s waits while a writer holds the tables its plan reads (%v): it waits on %s", request.name, tables, blocked)
					}
				})
			}
		})
	}
}

func (c listCorpus) planTables(t *testing.T, reading forcedPlanReading) []string {
	t.Helper()
	touched, _ := c.tableBlocks(t, reading)
	if _, called := touched[rankRevisionsFunction]; called {
		delete(touched, rankRevisionsFunction)
		for _, table := range rankRevisionsTables {
			touched[table] = 0
		}
	}
	return slices.Sorted(maps.Keys(touched))
}

func (p forcedPlan) readTakingShare(statement apitest.SpeedStatement) func() error {
	return func() error {
		ctx := context.Background()
		tx, err := beginAsRequest(p.server)
		if err != nil {
			return fmt.Errorf("begin the planted read: %w", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if _, err := tx.Exec(ctx, "lock table issues in share mode"); err != nil {
			return fmt.Errorf("take SHARE on issues: %w", err)
		}
		rows, err := tx.Query(ctx, statement.Sql, statement.Arguments...)
		if err != nil {
			return fmt.Errorf("run the planted read: %w", err)
		}
		rows.Close()
		return rows.Err()
	}
}

func (c listCorpus) readWhileAWriterHolds(t *testing.T, forced forcedPlan, tables []string, key string, read func() error) string {
	t.Helper()
	ctx := context.Background()
	reader := requestBackend(t, forced.server)
	writer, err := c.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the writer: %v", err)
	}
	ended := false
	end := func() {
		if !ended {
			ended = true
			if err := writer.Rollback(ctx); err != nil {
				t.Errorf("end the writer: %v", err)
			}
		}
	}
	defer end()
	for _, table := range tables {
		if _, err := writer.Exec(ctx, "lock table "+pgIdentifier(table)+" in row exclusive mode"); err != nil {
			t.Fatalf("take ROW EXCLUSIVE on %s: %v", table, err)
		}
	}
	var held int
	if err := writer.QueryRow(ctx, "select 1 from issues where key = $1 for no key update", key).Scan(&held); err != nil {
		t.Fatalf("take the row lock of issue %s: %v", key, err)
	}

	done := make(chan error, 1)
	go func() { done <- read() }()
	answered, early := storetest.WaitForQueuedBehind(t, writer, reader, done)
	if early {
		if answered != nil {
			t.Errorf("the read while a writer held its tables failed: %v", answered)
		}
		return ""
	}
	var blocked string
	if err := writer.QueryRow(ctx, `select coalesce(string_agg(mode || ' on ' || coalesce(relation::regclass::text, locktype), ', '), 'no lock')
		from pg_locks where pid = $1 and not granted`, reader).Scan(&blocked); err != nil {
		t.Fatalf("name what backend %d waits on: %v", reader, err)
	}
	end()
	if err := testwait.Receive(t, "the read's end once the writer ended", done); err != nil {
		t.Errorf("the read while a writer held its tables failed once the writer ended: %v", err)
	}
	return blocked
}

func pgIdentifier(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

func logRankRevisionPlan(t *testing.T, corpus listCorpus, forced forcedPlan, name string, listed []displaymodel.IssueSummary) {
	t.Helper()
	ctx := context.Background()
	keys := make([]string, 0, len(listed))
	for _, issue := range listed {
		keys = append(keys, issue.Key)
	}
	t.Errorf("BODY %s: pages %v", name, corpus.pagesOf(t, []string{"issues_project_rank_order", "issues_pkey", "delivery_rank_issue_revisions", "projects", "issues"}))
	tx, err := beginAsRequest(forced.server)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, "set local role none"); err != nil {
		t.Fatal(err)
	}
	for run := range 2 {
		rows, err := tx.Query(ctx, `explain (analyze, buffers, timing off) select i.key, coalesce(r.revision, 0)
			from unnest($1::text[]) asked(key) join public.issues i on i.key = asked.key
			left join public.delivery_rank_issue_revisions r on r.issue_key = i.key
			where (not (select public.dispatch_request_role())
				or i.project_key in (select unnest((select public.dispatch_viewer_projects()))))`, keys)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				t.Fatal(err)
			}
			if len(line) > 300 {
				line = line[:300]
			}
			t.Errorf("BODY %s run %d: %s", name, run, line)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		rows.Close()
	}
}
