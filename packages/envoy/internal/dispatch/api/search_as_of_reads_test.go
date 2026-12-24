package api

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"text/tabwriter"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	searchroutes "github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/sqltest"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

var cutReadsPerWindow = map[string]float64{"issue": 14.4, "ask": 4.2, "message": 5.2}

var cutReadsWalk = map[string]float64{"issue": 3482, "ask": 3799, "message": 3977}

var cutReadsChecked = map[string]int{"issue": 100, "ask": 1000, "message": 1000}

func TestASearchAtACutReadsNoMoreBlocksPerArmThanThePresent(t *testing.T) {
	t.Parallel()
	built := sqltest.NewCutReadsCorpus(t, sqltest.CutReadsCounts, false)
	database, cut, project := built.Database, built.Cut, built.Project
	embedder := &sqltest.FakeEmbedder{Vectors: map[string][]float32{sqltest.SearchAtCutQuery: sqltest.QueryVector()}}
	t.Logf("the project searched, %s, holds these windows: %s", project, cutReadsWindowCounts(t, database, project))

	statements := &statementCounter{}
	handler, _, _, _ := newRegisteredTestServer(t, testServerOptions{store: database, tracer: statements, embedder: embedder, cutStatementBound: cutRoutedStatementBound})
	target := "/api/v1/search/results?" + url.Values{"q": {sqltest.SearchAtCutQuery}, "project": {project}}.Encode()
	atCut := cutReadsMeaningStatement(t, statements, handler, target, cut)

	arms := sqltest.CutReadsArmBlocks(t, database, atCut)
	var table strings.Builder
	writer := tabwriter.NewWriter(&table, 0, 0, 2, ' ', 0)
	fmt.Fprintln(writer, "arm\tblocks\trows\twalk\twalk bound\twindows checked\twindows expected\tper window\tper-window bound")
	var problems []string
	for _, kind := range sqltest.SearchKindsAsked(searchroutes.SearchMeaningUnindexedKinds) {
		bound, bounded := cutReadsPerWindow[kind]
		if !bounded {
			t.Fatalf("cutReadsPerWindow holds no bound for the %s arm", kind)
		}
		walkBound, walkBounded := cutReadsWalk[kind]
		if !walkBounded {
			t.Fatalf("cutReadsWalk holds no bound for the %s arm", kind)
		}
		want, counted := cutReadsChecked[kind]
		if !counted {
			t.Fatalf("cutReadsChecked holds no count for the %s arm", kind)
		}
		arm := cutReadsArmOf(t, arms, kind)
		fmt.Fprintf(writer, "%s\t%.0f\t%.0f\t%.0f\t%v\t%.0f\t%d\t%.2f\t%v\n",
			kind, arm.Blocks, arm.Rows, arm.Walk, walkBound, arm.Checked, want, arm.PerWindow(), bound)
		if found := arm.Problems(kind, want, walkBound, bound); len(found) > 0 {
			problems = append(problems, found...)
			t.Logf("what the %s arm read, by scan, at the cut:\n%s", kind, arm.Reads)
		}
	}
	for _, kind := range sqltest.SearchKindsAsked(searchroutes.SearchNoKind &^ searchroutes.SearchMeaningUnindexedKinds) {
		if _, held := arms[sqltest.SearchMeaningArmKinds[kind]]; held {
			problems = append(problems, fmt.Sprintf("the cut's plan holds a %s meaning arm, want keyword matching alone for that kind", kind))
		}
	}
	_ = writer.Flush()
	t.Logf("shared buffers hit and read by each meaning arm, the search of %s at the cut %s:\n%s", project, cut, table.String())
	if len(problems) > 0 {
		t.Errorf("at the cut %s", strings.Join(problems, "; "))
	}
	cutReadsWalkControl(t, database, atCut)
}

var cutReadsWalkPlants = []string{"ask", "message"}

func cutReadsWalkControl(t *testing.T, database *store.Store, statement explaintest.Statement) {
	t.Helper()
	planted := statement
	for _, kind := range cutReadsWalkPlants {
		visible := searchroutes.SearchAsOfVisibleItem(kind, searchroutes.WindowItemUUIDOf("x")+"::text", searchroutes.SearchMeaningSeenParam)
		if count := strings.Count(planted.SQL, visible); count != 1 {
			t.Fatalf("the meaning statement holds %d of the %s arm's walk test of a window's post %q, want 1: the control has nothing to plant on", count, kind, visible)
		}
		planted.SQL = strings.Replace(planted.SQL, visible, visible+" and "+visible, 1)
	}
	arms := sqltest.CutReadsArmBlocks(t, database, planted)
	for _, kind := range cutReadsWalkPlants {
		arm := cutReadsArmOf(t, arms, kind)
		over := fmt.Sprintf("the %s arm's walk read %.0f blocks, over %v", kind, arm.Walk, cutReadsWalk[kind])
		if !slices.Contains(arm.Problems(kind, cutReadsChecked[kind], cutReadsWalk[kind], cutReadsPerWindow[kind]), over) {
			t.Errorf("the control read the hidden nodes twice in the %s arm's walk, and the walk's bound found nothing: the walk read %.0f blocks, against a bound of %v; by scan:\n%s",
				kind, arm.Walk, cutReadsWalk[kind], arm.Reads)
			continue
		}
		t.Logf("the control read the hidden nodes twice in the %s arm's walk, and the walk's bound found it: %s", kind, over)
	}
}

var cutReadsSharedIssuesCounts = func() sqltest.AsOfSyntheticCounts {
	counts := sqltest.CutReadsCounts
	counts.Issues, counts.IssueWindows = 80, 80
	counts.IssueCloses, counts.IssueClaims, counts.IssueReleases = 40, 20, 10
	return counts
}()

// If this test fails because it is brittle, delete it.
func TestASearchAtACutReadsEachChangedIssueOnceForAllItsWindows(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	built := newUnsharedCutReadsCorpus(t, cutReadsSharedIssuesCounts)
	database, cut, project, issues := built.Database, built.Cut, built.Project, built.Issues
	if _, err := database.Pool.Exec(ctx, `update public.issues set updated_at = $1`, cut.Time().Add(time.Minute)); err != nil {
		t.Fatalf("set every issue's updated_at after the cut: %v", err)
	}
	if err := testdb.ExecSetupMaintenance(ctx, database.Pool, "vacuum analyze public.issues"); err != nil {
		t.Fatalf("vacuum public.issues: %v", err)
	}
	t.Logf("the project searched, %s, holds %d issues and these windows: %s", project, issues, cutReadsWindowCounts(t, database, project))
	t.Logf("the tables the cut's plan weighs, as the planner reads them: %s", cutReadsTableStates(t, database))

	embedder := &sqltest.FakeEmbedder{Vectors: map[string][]float32{sqltest.SearchAtCutQuery: sqltest.QueryVector()}}
	statements := &statementCounter{}
	handler, _, _, _ := newRegisteredTestServer(t, testServerOptions{store: database, tracer: statements, embedder: embedder, cutStatementBound: cutRoutedStatementBound})
	posts, others := cutReadsProjectPosts(t, database, project)
	for kind, count := range others {
		if count == 0 {
			t.Fatalf("the corpus holds no %s outside %s: a map of every project's posts would read no more than the project's, so no check of the %s arm's map could fail", kind, project, kind)
		}
	}
	var issueless int
	if err := database.Pool.QueryRow(ctx, `select count(*) from public.asks where issue_key is null`).Scan(&issueless); err != nil {
		t.Fatalf("count the asks of no issue: %v", err)
	}
	if issueless != 0 {
		t.Fatalf("the corpus holds %d asks of no issue, want none: the ask arm's item map reads the project of such an ask at the cut, from its document (searchAsOfAskDocumentProject), which its check of reading no row at the cut would take for a filter's read",
			issueless)
	}
	status, since := cutReadsFilters(t, database, project, cut)
	for _, search := range []struct {
		name       string
		narrowed   url.Values
		statusRead bool
		control    func(statement explaintest.Statement)
	}{
		{name: "the search with no filter",
			control: func(statement explaintest.Statement) { cutReadsMapControl(t, database, statement, posts, project) }},
		{name: "the search narrowed by the status " + status, narrowed: url.Values{"status": {status}}, statusRead: true,
			control: func(statement explaintest.Statement) {
				cutReadsMapReadControl(t, database, statement, cut, posts["ask"], project)
			}},
		{name: "the search narrowed by the updated_since " + since.Format(time.RFC3339Nano),
			narrowed: url.Values{"updated_since": {since.Format(time.RFC3339Nano)}}},
	} {
		query := url.Values{"q": {sqltest.SearchAtCutQuery}, "project": {project}}
		maps.Copy(query, search.narrowed)
		statement := cutReadsMeaningStatement(t, statements, handler, "/api/v1/search/results?"+query.Encode(), cut)
		arms := sqltest.CutReadsArmBlocks(t, database, statement)
		for _, kind := range []string{"ask", "message"} {
			arm := cutReadsArmOf(t, arms, kind)
			own, mapped := posts[kind]
			mapReads := ""
			if mapped {
				mapReads = fmt.Sprintf("; its item map tested %.0f posts, of the %.0f %s holds, and read an issue as it stood then %.0f times and a shadow's events %.0f times",
					arm.PostRows, own, project, arm.MapIssueReads, arm.MapEventReads)
			}
			t.Logf("%s: at the cut the %s arm read %.0f blocks, %.0f of them in its walk, for %.0f windows checked, %.2f blocks a window beyond its walk%s; it read an issue as it stood then %.0f times in all, for the %d issues of %s; by scan:\n%s",
				search.name, kind, arm.Blocks, arm.Walk, arm.Checked, arm.PerWindow(), mapReads, arm.IssueReads, issues, project, arm.Reads)
			most, each := float64(issues), fmt.Sprintf("the %d issues of %s", issues, project)
			if search.statusRead {
				most += arm.Checked
				each += fmt.Sprintf(" and the %.0f windows it checked", arm.Checked)
			}
			if arm.IssueReads > most {
				t.Errorf("%s: at the cut the %s arm read an issue as it stood then %.0f times for the %.0f windows it checked, more than once for each of %s: it read the issue once for each window or each post",
					search.name, kind, arm.IssueReads, arm.Checked, each)
			}
			if arm.IssueReads == 0 {
				t.Errorf("%s: at the cut the %s arm read no issue as it stood then for the %.0f windows it checked, though every issue of %s changed after the cut: it took each issue's present row",
					search.name, kind, arm.Checked, project)
			}
			if mapped {
				for _, problem := range cutReadsMapProblems(kind, arm, own, project) {
					t.Errorf("%s: at the cut %s", search.name, problem)
				}
			}
		}
		if search.control != nil {
			search.control(statement)
		}
	}
}

func cutReadsProjectPosts(t *testing.T, database *store.Store, project string) (own, others map[string]float64) {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select 'ask', count(*) filter (where coalesce(i.project_key, a.project_key) = $1),
		       count(*) filter (where coalesce(i.project_key, a.project_key) <> $1)
		  from public.asks k
		  left join public.issues i on i.key = k.issue_key
		  left join public.artifacts a on a.id = k.artifact_id
		union all
		select 'message', count(*) filter (where i.project_key = $1), count(*) filter (where i.project_key <> $1)
		  from public.messages m join public.issues i on i.key = m.issue_key
		 where m.deleted_at is null`, project)
	if err != nil {
		t.Fatalf("count the asks and the messages of %s: %v", project, err)
	}
	defer rows.Close()
	own, others = map[string]float64{}, map[string]float64{}
	for rows.Next() {
		var kind string
		var mine, theirs int64
		if err := rows.Scan(&kind, &mine, &theirs); err != nil {
			t.Fatalf("scan the asks and the messages of %s: %v", project, err)
		}
		own[kind], others[kind] = float64(mine), float64(theirs)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("count the asks and the messages of %s: %v", project, err)
	}
	return own, others
}

func cutReadsFilters(t *testing.T, database *store.Store, project string, cut asof.Cut) (status string, since time.Time) {
	t.Helper()
	ctx := t.Context()
	at := cut.Literal()
	statuses, err := asof.Bind(`
		with issue_status as (
		  select `+searchroutes.SearchAsOfIssueStatus("present_issue", at)+` as status
		    from public.issues present_issue
		   where present_issue.project_key = $1
		), most as (
		  select status from issue_status where status is not null group by 1 order by count(*) desc, 1 limit 1
		)
		select most.status, count(*) filter (where s.status = most.status), count(*) filter (where s.status <> most.status)
		  from most, issue_status s
		 group by most.status`, cut)
	if err != nil {
		t.Fatalf("bind the read of the statuses of %s's issues to the cut: %v", project, err)
	}
	var holding, other int
	if err := database.Pool.QueryRow(ctx, statuses, project).Scan(&status, &holding, &other); err != nil {
		t.Fatalf("read the status most issues of %s hold at the cut: %v", project, err)
	}
	if other == 0 {
		t.Fatalf("%d issues of %s hold the status %s at the cut and none holds another, want some: a search narrowed by it would drop no issue's windows",
			holding, project, status)
	}
	written, err := asof.Bind(`
		with written as (
		  select 'comment' as kind, coalesce(`+searchroutes.SearchAsOfEditedAt("comments", "c.id")+`, c.created_at) as at
		    from public.comments c
		    left join public.issues i on i.key = c.issue_key
		    left join public.artifacts a on a.id = c.artifact_id
		   where c.deleted_at is null and c.created_at <= `+at+` and coalesce(i.project_key, a.project_key) = $1
		  union all
		  select 'ask', coalesce(`+searchroutes.SearchAsOfEditedAt("asks", "k.id")+`, k.created_at)
		    from public.asks k
		    left join public.issues i on i.key = k.issue_key
		    left join public.artifacts a on a.id = k.artifact_id
		   where k.created_at <= `+at+` and coalesce(i.project_key, a.project_key) = $1
		  union all
		  select 'message', coalesce(`+searchroutes.SearchAsOfEditedAt("messages", "m.id")+`, m.created_at)
		    from public.messages m join public.issues i on i.key = m.issue_key
		   where m.deleted_at is null and m.created_at <= `+at+` and i.project_key = $1
		), median as (
		  select percentile_disc(0.5) within group (order by at) as at from written
		)
		select written.kind, median.at, count(*) filter (where written.at >= median.at), count(*) filter (where written.at < median.at)
		  from median, written
		 group by written.kind, median.at
		 order by written.kind`, cut)
	if err != nil {
		t.Fatalf("bind the read of the times the posts of %s were last written to the cut: %v", project, err)
	}
	rows, err := database.Pool.Query(ctx, written, project)
	if err != nil {
		t.Fatalf("read the median of the times the posts of %s were last written at the cut: %v", project, err)
	}
	defer rows.Close()
	var median time.Time
	split := map[string]bool{}
	for rows.Next() {
		var kind string
		var after, before int
		if err := rows.Scan(&kind, &median, &after, &before); err != nil {
			t.Fatalf("scan the times the posts of %s were last written at the cut: %v", project, err)
		}
		if after == 0 || before == 0 {
			t.Fatalf("%d %ss of %s were last written at or after %s at the cut and %d before it, want some of each: a search narrowed by it would keep every %s window or none",
				after, kind, project, median, before, kind)
		}
		split[kind] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the median of the times the posts of %s were last written at the cut: %v", project, err)
	}
	for _, kind := range []string{"comment", "ask", "message"} {
		if !split[kind] {
			t.Fatalf("%s holds no %s at the cut, want some written at or after the median of its posts' times and some before", project, kind)
		}
	}
	since, err = time.Parse(time.RFC3339, median.UTC().Format(time.RFC3339Nano))
	if err != nil {
		t.Fatalf("read %s back as the search route reads updated_since: %v", median, err)
	}
	return status, since
}

func cutReadsMapProblems(kind string, arm sqltest.CutReadsArm, own float64, project string) []string {
	var problems []string
	switch {
	case arm.PostRows == 0:
		problems = append(problems, fmt.Sprintf("the %s arm's item map read no post of its kind: no scan of %s's table in the map's plan hands its posts up to its test",
			kind, kind))
	case arm.PostRows > own:
		problems = append(problems, fmt.Sprintf("the %s arm's item map tested %.0f posts, more than the %.0f of its kind %s holds: it tested the posts of other projects",
			kind, arm.PostRows, own, project))
	}
	if read := cutReadsMapReads(kind, arm); read != "" {
		problems = append(problems, read)
	}
	return problems
}

func cutReadsMapReads(kind string, arm sqltest.CutReadsArm) string {
	if arm.MapIssueReads == 0 && arm.MapEventReads == 0 {
		return ""
	}
	return fmt.Sprintf("the %s arm's item map read an issue as it stood then %.0f times and a shadow's events %.0f times for the %.0f posts it tested: it read a filter's state at the cut for each post of its scope, and not in its test of each window",
		kind, arm.MapIssueReads, arm.MapEventReads, arm.PostRows)
}

func cutReadsMapControl(t *testing.T, database *store.Store, statement explaintest.Statement, own map[string]float64, project string) {
	t.Helper()
	planted := statement
	for _, test := range []string{searchroutes.SearchAsOfAsksOfProject, searchroutes.SearchAsOfMessagesOfProject} {
		if count := strings.Count(planted.SQL, test); count != 1 {
			t.Fatalf("the meaning statement holds %d of the item map's project test %q, want 1: the control has nothing to plant on", count, test)
		}
		planted.SQL = strings.Replace(planted.SQL, test, "true", 1)
	}
	arms := sqltest.CutReadsArmBlocks(t, database, planted)
	for _, kind := range []string{"ask", "message"} {
		arm := cutReadsArmOf(t, arms, kind)
		problems := cutReadsMapProblems(kind, arm, own[kind], project)
		if len(problems) == 0 {
			t.Errorf("the control made the %s arm's item map test every post of every project, and its bound found nothing: the map tested %.0f posts, and %s holds %.0f",
				kind, arm.PostRows, project, own[kind])
			continue
		}
		t.Logf("the control made the %s arm's item map test every post of every project, and its bound found it: %s", kind, problems[0])
	}
}

func cutReadsMapReadControl(t *testing.T, database *store.Store, statement explaintest.Statement, cut asof.Cut, own float64, project string) {
	t.Helper()
	if count := strings.Count(statement.SQL, searchroutes.SearchAsOfAsksOfProject); count != 1 {
		t.Fatalf("the meaning statement holds %d of the ask map's project test %q, want 1: the control has nothing to plant on", count, searchroutes.SearchAsOfAsksOfProject)
	}
	filter := searchroutes.SearchStatusFilter(searchroutes.SearchAsOfIssueStatusOf("k.issue_key", cut.Literal()))
	planted := statement
	planted.SQL = strings.Replace(statement.SQL, searchroutes.SearchAsOfAsksOfProject, searchroutes.SearchAsOfAsksOfProject+filter, 1)
	arm := cutReadsArmOf(t, sqltest.CutReadsArmBlocks(t, database, planted), "ask")
	read := cutReadsMapReads("ask", arm)
	if read == "" || !slices.Contains(cutReadsMapProblems("ask", arm, own, project), read) {
		t.Errorf("the control planted the status filter in the ask arm's item map, and its bound found no read of a row at the cut: the map tested %.0f posts and read an issue as it stood then %.0f times and a shadow's events %.0f times",
			arm.PostRows, arm.MapIssueReads, arm.MapEventReads)
		return
	}
	t.Logf("the control planted the status filter in the ask arm's item map, and its bound found it: %s", read)
}

func newUnsharedCutReadsCorpus(t *testing.T, counts sqltest.AsOfSyntheticCounts) sqltest.CutReadsCorpus {
	t.Helper()
	database := storetest.Open(t)
	sqltest.BuildCutReadsCorpus(t, database, counts, false)
	return sqltest.ReadCutReadsCorpus(t, database)
}

func cutReadsTableStates(t *testing.T, database *store.Store) string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select c.relname, c.relpages, c.reltuples::bigint, pg_relation_size(c.oid) / 8192, s.n_live_tup, s.n_dead_tup,
		       s.n_tup_upd, s.n_tup_hot_upd, s.vacuum_count, s.autovacuum_count, s.analyze_count, s.autoanalyze_count
		from pg_class c join pg_stat_user_tables s on s.relid = c.oid
		where s.schemaname = 'public'
		  and c.relname in ('artifacts', 'artifact_retirements', 'comments', 'embeddings', 'events', 'graph_nodes', 'issues', 'search_text_versions')
		order by c.relname`)
	if err != nil {
		t.Fatalf("read the tables' states: %v", err)
	}
	defer rows.Close()
	var states []string
	for rows.Next() {
		var name string
		var pages, tuples, blocks, live, dead, updates, hot, vacuums, autovacuums, analyzes, autoanalyzes int64
		if err := rows.Scan(&name, &pages, &tuples, &blocks, &live, &dead, &updates, &hot, &vacuums, &autovacuums, &analyzes, &autoanalyzes); err != nil {
			t.Fatalf("scan the tables' states: %v", err)
		}
		states = append(states, fmt.Sprintf("%s %d pages (%d on disk), %d rows (%d live, %d dead), %d updates (%d HOT), vacuumed %d+%d, analyzed %d+%d",
			name, pages, blocks, tuples, live, dead, updates, hot, vacuums, autovacuums, analyzes, autoanalyzes))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the tables' states: %v", err)
	}
	var holders string
	if err := database.Pool.QueryRow(t.Context(), `
		select coalesce(string_agg(backend_type || ' ' || coalesce(state, '') || ' xmin ' || backend_xmin::text, ', '), 'none')
		from pg_stat_activity
		where datname = current_database() and backend_xmin is not null and pid <> pg_backend_pid()`).Scan(&holders); err != nil {
		t.Fatalf("read the sessions that hold a horizon: %v", err)
	}
	return strings.Join(states, "; ") + "; sessions holding a horizon: " + holders
}

func cutReadsWindowCounts(t *testing.T, database *store.Store, project string) string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select kind, count(*) filter (where project_key = $1), count(*) from public.embeddings group by kind order by kind`, project)
	if err != nil {
		t.Fatalf("count the windows of %s: %v", project, err)
	}
	defer rows.Close()
	var counts []string
	for rows.Next() {
		var kind string
		var own, all int
		if err := rows.Scan(&kind, &own, &all); err != nil {
			t.Fatalf("scan the windows of %s: %v", project, err)
		}
		counts = append(counts, fmt.Sprintf("%s %d of %d", kind, own, all))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("count the windows of %s: %v", project, err)
	}
	return strings.Join(counts, ", ")
}

func searchStatementSent(t *testing.T, statements *statementCounter, handler http.Handler, target, cut, what string,
	match func(sql string) bool, check func(answer displaymodel.SearchResponse) string) explaintest.Statement {
	t.Helper()
	mark := statements.mark()
	response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%.600s", target, response.Code, response.Body.String())
	}
	if named := response.Header().Get(contracts.DispatchAsOfHeader); named != cut {
		t.Fatalf("GET %s: %s is %q, want %q", target, contracts.DispatchAsOfHeader, named, cut)
	}
	if problem := check(decodeBody[displaymodel.SearchResponse](t, response)); problem != "" {
		t.Fatalf("GET %s %s", target, problem)
	}
	statements.mu.Lock()
	defer statements.mu.Unlock()
	var matched []sentStatement
	for _, sent := range statements.sent[mark:] {
		if match(sent.sql) {
			matched = append(matched, sent)
		}
	}
	if len(matched) != 1 {
		t.Fatalf("GET %s sent %d %s, want 1", target, len(matched), what)
	}
	args := slices.DeleteFunc(slices.Clone(matched[0].args), func(argument any) bool {
		_, mode := argument.(pgx.QueryExecMode)
		return mode
	})
	return explaintest.Statement{SQL: matched[0].sql, Args: args}
}

func cutReadsMeaningStatement(t *testing.T, statements *statementCounter, handler http.Handler, target string, cut asof.Cut) explaintest.Statement {
	t.Helper()
	return searchStatementSent(t, statements, handler, withAsOf(t, target, cut), cut.String(), "meaning statements",
		func(sql string) bool { return strings.Contains(sql, "meaning_message_candidates") },
		cutRoutedPageCheck(0))
}

func explainSearch(t *testing.T, database *store.Store, statement explaintest.Statement, scan []string, options, what string, runs int) json.RawMessage {
	t.Helper()
	plan, _ := sqltest.ExplainSearchSamples(t, database, statement, scan, options, what, runs-1, 1)
	return plan
}

func cutReadsArmOf(t *testing.T, arms map[string]sqltest.CutReadsArm, kind string) sqltest.CutReadsArm {
	t.Helper()
	arm := arms[sqltest.SearchMeaningArmKinds[kind]]
	if arm.Blocks == 0 || arm.Walk == 0 || arm.Checked == 0 {
		t.Fatalf("at the cut the %s arm reads %.0f blocks, its walk reads %.0f blocks and its test checks %.0f windows: an arm the plan lacks says nothing of its reads", kind, arm.Blocks, arm.Walk, arm.Checked)
	}
	return arm
}
