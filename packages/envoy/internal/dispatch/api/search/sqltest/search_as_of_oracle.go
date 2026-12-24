package sqltest

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	searchroutes "github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func CutMainMeaningQuery(versions store.TextVersions, ranksFirst bool, scope searchroutes.MeaningProjectScope) string {
	return searchroutes.SearchQOpener(12, false) + searchroutes.SearchAsOfVersions(versions, ranksFirst, searchroutes.SearchMeaningSeenParam, 0) +
		cutMainMeaningBody(searchroutes.SearchAsOfLiteral(versions), ranksFirst, scope, "", searchroutes.SearchMeaningSeenParam, 0)
}

func cutMainMeaningBody(cut string, ranksFirst bool, scope searchroutes.MeaningProjectScope, exclude string, seen int, kinds searchroutes.SearchKinds) string {
	project := searchroutes.MeaningOneProjectJoined.CandidateProject
	issueThen := func(optional bool) string {
		return cutMainRowThen(optional, "issues", "present_issue", "i", "key", asof.IssueUnchangedAfter("present_issue", cut),
			"key", "project_key", "title", "status", "created_by", "updated_at")
	}
	issue := `meaning_issue_candidates as (
  select w.item as issue_key, w.item as id, w.kept->>'title' as issue_title, w.kept->>'status' as issue_status,
         (w.kept->>'updated_at')::timestamptz as updated_at, w.distance
    from ` + cutMainWindows("issue", cut, `e.id`, scope,
		`jsonb_build_object('title', i.title, 'status', i.status, 'updated_at', i.updated_at)`, `
                from public.issues present_issue`+issueThen(false)+`
                join text_versions v on v.kind = 'issue' and v.id = i.key
                left join public.artifacts present_spec on present_spec.issue_key = present_issue.key and present_spec.is_primary, q
               where present_issue.key = e.id
                 and v.body = present_issue.title and v.spec_artifact_id is not distinct from present_spec.id
                 and v.spec_version is not distinct from (select max(n.number) from public.artifact_versions n where n.artifact_id = present_spec.id)
                 and `+refs.VisibleKind("issue", "i.key", searchroutes.SearchParam(seen))+
			project("i.project_key")+searchroutes.SearchRowFilters("i.status", "i.created_by", "i.updated_at", searchroutes.SearchSince), "limit $7") + `
),
` + searchroutes.SearchMeaningIssueProjection
	askThen := cutMainRowThen(false, "asks", "present_ask", "k", "id", cutMainAskUnchangedAfter("present_ask", cut),
		"id", "issue_key", "artifact_id", "block_artifact_id", "block_id", "author", "anchor", "edited_at", "created_at")
	ask := `meaning_ask_candidates as (
  select w.kept->>'issue_key' as issue_key, (w.kept->>'artifact_id')::uuid as artifact_id,
         (w.kept->>'block_artifact_id')::uuid as block_artifact_id, w.kept->'anchor' as anchor, w.item as id,
         w.kept->>'block_id' as block_id, w.window_id, w.covers, w.kept->>'issue_title' as issue_title,
         w.kept->>'issue_status' as issue_status, w.kept->>'owner_project' as owner_project, w.kept->>'owner_slug' as owner_slug,
         w.kept->>'owner_name' as owner_name, (w.kept->>'updated_at')::timestamptz as updated_at, w.distance
    from ` + cutMainWindows("ask_part", cut, searchroutes.WindowItemUUID, scope,
		`jsonb_build_object('issue_key', k.issue_key, 'artifact_id', k.artifact_id, 'block_artifact_id', k.block_artifact_id,
                   'anchor', k.anchor, 'block_id', `+searchroutes.AskBlockNodeSQL+`, 'issue_title', i.title, 'issue_status', i.status,
                   'owner_project', p.key, 'owner_slug', a.slug, 'owner_name', a.name, 'updated_at', coalesce(i.updated_at, k.created_at))`, `
                from public.asks present_ask`+askThen+`
                join `+searchroutes.SearchAsOfVersionThen("ask", "k", cut)+` on true
                left join public.issues present_issue on present_issue.key = k.issue_key`+issueThen(true)+`
                left join artifacts a on a.id = coalesce(k.artifact_id, k.block_artifact_id)
                left join projects p on p.key = a.project_key, q
               where present_ask.id = `+searchroutes.WindowItemUUID+`
                 and v.body = present_ask.question || ' ' || ask_search_suffix(present_ask.options, present_ask.answer)
                 and `+refs.VisibleKind("ask", "k.id::text", searchroutes.SearchParam(seen))+
			project("coalesce(i.project_key, p.key)")+searchroutes.SearchRowFilters("i.status", "k.author", "coalesce(k.edited_at, k.created_at)", searchroutes.SearchSince), searchroutes.SearchWindowLimit) + `
),
` + searchroutes.SearchMeaningAskProjection
	messageThen := cutMainRowThen(false, "messages", "present_message", "m", "id", cutMainMessageUnchangedAfter("present_message", cut),
		"id", "issue_key", "author", "edited_at", "created_at")
	message := `meaning_message_candidates as (
  select w.kept->>'issue_key' as issue_key, w.item as id, w.window_id, w.covers, w.kept->>'issue_title' as issue_title,
         w.kept->>'issue_status' as issue_status, (w.kept->>'updated_at')::timestamptz as updated_at, w.distance
    from ` + cutMainWindows("message_block", cut, searchroutes.WindowItemUUID, scope,
		`jsonb_build_object('issue_key', m.issue_key, 'issue_title', i.title, 'issue_status', i.status, 'updated_at', i.updated_at)`, `
                from public.messages present_message`+messageThen+`
                join `+searchroutes.SearchAsOfVersionThen("message", "m", cut)+` on true
                join public.issues present_issue on present_issue.key = m.issue_key`+issueThen(false)+`, q
               where present_message.id = `+searchroutes.WindowItemUUID+`
                 and present_message.deleted_at is null and v.body = present_message.body
                 and `+refs.VisibleKind("message", "m.id::text", searchroutes.SearchParam(seen))+
			project("i.project_key")+searchroutes.SearchRowFilters("i.status", "m.author", "coalesce(m.edited_at, m.created_at)", searchroutes.SearchSince), searchroutes.SearchWindowLimit) + `
),
` + searchroutes.SearchMeaningMessageProjection
	arms := kinds | searchroutes.SearchMeaningUnindexedKinds
	return "meaning_projects as materialized (select p.key from projects p),\n" +
		searchroutes.JoinMeaningSearchArms(arms, [...]string{issue, "", "", ask, message}) +
		searchroutes.SearchMeaningRankedPage(searchroutes.SearchAsOfKeywordLegs(cut, ranksFirst, kinds), searchroutes.SearchFusedSQL, exclude, searchroutes.SearchAsOfTexts, searchroutes.SearchAsOfShown, seen, arms)
}

func cutMainWindows(kind, cut, item string, scope searchroutes.MeaningProjectScope, kept, check, limit string) string {
	walk := ""
	if scope == searchroutes.MeaningOneProject {
		walk = " and x.project_key = $2"
	}
	return `(
      select tested.window_id, tested.covers, tested.item, tested.distance, tested.kept
        from (
          select e.id as window_id, e.covers, ` + item + ` as item, e.distance,
                 (select ` + kept + check + `
                   limit 1) as kept
            from (
              select x.id, x.covers, x.embedding <=> $9::vector as distance
                from embeddings x
               where x.kind = '` + kind + `' and x.embedding is not null and x.model = $11 and x.embedded_at <= ` + cut + walk + `
               order by x.embedding <=> $9::vector
              offset 0
            ) e
          offset 0
        ) tested
       where tested.kept is not null
       ` + limit + `
    ) w`
}

func cutMainRowThen(optional bool, table, present, as, key, unchanged string, columns ...string) string {
	now := make([]string, len(columns))
	then := make([]string, len(columns))
	for index, column := range columns {
		now[index] = present + "." + column
		then[index] = "x." + column
	}
	alias := as + "_unchanged"
	held := alias + ".unchanged"
	join, on := "cross join", ""
	if optional {
		join, on = "left join", " on true"
	}
	return `
                cross join lateral (select ` + unchanged + ` as unchanged offset 0) ` + alias + `
                ` + join + ` lateral (
                  select ` + strings.Join(now, ", ") + ` where ` + held + `
                  union all
                  select ` + strings.Join(then, ", ") + ` from ` + table + ` x where x.` + key + ` = ` + present + `.` + key + ` and not ` + held + `
                ) ` + as + on
}

const (
	cutMainAskStateList     = `('ask.opened', 'ask.answered', 'ask.edited', 'ask.resolved', 'ask.handed_back', 'ask.asked_of', 'ask.anchor_refreshed')`
	cutMainMessageStateList = `('message.created', 'message.answered', 'message.edited', 'message.deleted')`
)

func cutMainAskUnchangedAfter(ask, cut string) string {
	return `coalesce((select bool_and(e.created_at <= ` + cut + `)
		from public.events e
		where e.payload->>'id' = ` + ask + `.id::text and e.type in ` + cutMainAskStateList + ` and e.created_at > '-infinity'), false)`
}

func cutMainMessageUnchangedAfter(message, cut string) string {
	return `(` + message + `.created_at <= ` + cut + ` and coalesce((select bool_and(e.created_at <= ` + cut + `)
		from public.events e
		where e.payload->>'id' = ` + message + `.id::text and e.type in ` + cutMainMessageStateList + `), true))`
}

func cutReadArrays(t *testing.T, database *store.Store, statement explaintest.Statement, columns int) [][]string {
	t.Helper()
	read := make([][]string, columns)
	targets := make([]any, columns)
	for at := range read {
		targets[at] = &read[at]
	}
	rows := 0
	RunSearchStatement(t, t.Context(), database, statement.SQL, statement.Args, searchroutes.SearchScanSettings(searchroutes.SearchMeaningScan, time.Minute),
		func(row pgx.CollectableRow) error {
			rows++
			return row.Scan(targets...)
		})
	if rows != 1 {
		t.Fatalf("the statement that reads %d arrays gave %d rows, want 1", columns, rows)
	}
	for at := range read {
		if read[at] == nil {
			read[at] = []string{}
		}
	}
	return read
}

var cutReadsChangeEveries = []int{0, 20, 2}

type CutReadsCase struct {
	Every int
	Few   bool
}

func CutReadsCasesOf(every int) []CutReadsCase {
	return []CutReadsCase{{Every: every}, {Every: every, Few: true}}
}

func (c CutReadsCase) reader() string {
	if c.Few {
		return "few"
	}
	return "all"
}

func (c CutReadsCase) Name() string {
	return fmt.Sprintf("changed_1_in_%d/%s", c.Every, c.reader())
}

func (c CutReadsCase) Label() string {
	return fmt.Sprintf("changed=1/%d reader=%s", c.Every, c.reader())
}

func CutReadsEachCase(t *testing.T, database *store.Store, run func(t *testing.T, c CutReadsCase)) {
	t.Helper()
	CutReadsSchedule(t, database, func(c CutReadsCase) bool {
		t.Run(c.Name(), func(t *testing.T) { run(t, c) })
		return true
	})
}

func CutReadsSchedule(t *testing.T, database *store.Store, visit func(c CutReadsCase) bool) {
	t.Helper()
	for _, every := range cutReadsChangeEveries {
		if every > 0 {
			cutReadsChangeEvery(t, database, every)
		}
		for _, c := range CutReadsCasesOf(every) {
			if c.Few {
				cutReadsFewItems(t, database, true)
			}
			if !visit(c) {
				return
			}
			if c.Few {
				cutReadsFewItems(t, database, false)
			}
		}
	}
}

func cutReadsChangeEvery(t *testing.T, database *store.Store, every int) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `
		update public.search_text_versions set body = body || ' (then)'
		where hashtext(id) % $1 = 0 and body not like '% (then)'`, every); err != nil {
		t.Fatal(err)
	}
	if err := testdb.ExecSetupMaintenance(t.Context(), database.Pool, "vacuum analyze public.search_text_versions"); err != nil {
		t.Fatal(err)
	}
}

func cutReadsFewItems(t *testing.T, database *store.Store, few bool) {
	t.Helper()
	if !few {
		if _, err := database.Pool.Exec(t.Context(), `delete from graph_nodes where source_event = -7`); err != nil {
			t.Fatal(err)
		}
	} else {
		for _, part := range []struct{ kind, from string }{
			{"issue", "select key as id from public.issues"},
			{"artifact", "select ref_key as id from public.artifacts"},
			{"comment", "select id::text from public.comments"},
			{"ask", "select id::text from public.asks"},
			{"message", "select id::text from public.messages"},
		} {
			if _, err := database.Pool.Exec(t.Context(), `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
				select $1, s.id, $1, case when hashtext('visibility:' || s.id) % 10 = 0 then 'project' else 'author' end,
				       'live', now(), '{"kind":"user","id":"carol"}'::jsonb, -7
				  from (`+part.from+`) s on conflict (kind, id) do nothing`, part.kind); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := testdb.ExecSetupMaintenance(t.Context(), database.Pool, "vacuum analyze public.graph_nodes"); err != nil {
		t.Fatal(err)
	}
}

func CutWalkLimit(kind string) int {
	if kind == "issue" {
		return contracts.SearchKindDepth
	}
	return searchroutes.SearchWindowCandidates
}

const (
	CutArgProject = 1
	CutArgLimit   = 2
	CutArgOffset  = 5
	cutArgDepth   = 6
	cutArgVector  = 8
	cutArgModel   = 10
)

const cutMeaningColumns = "kind, list, issue_key, owner_artifact_id, artifact_id, id, block_id, window_id, covers, " +
	"issue_title, issue_status, owner_project, owner_slug, owner_name, updated_at, own, r"

func CutWalksHold(t *testing.T, database *store.Store, raw map[string]map[string]int, main explaintest.Statement, heads, mains map[string]CutWalkSide, label string) map[string]CutWalkArm {
	t.Helper()
	kinds := SearchKindsAsked(searchroutes.SearchMeaningUnindexedKinds)
	arms := make(map[string]CutWalkArm, len(kinds))
	for _, kind := range kinds {
		arm := CutWalkArmOfSides(t, database, raw[kind], main, kind, heads[kind], mains[kind], nil)
		eligibility := "the raw counts, which no full list falls short of"
		if arm.Unlimited != nil {
			eligibility = fmt.Sprintf("main's walk without its limit, %d windows", len(arm.Unlimited))
		}
		t.Logf("%s: the %s arm keeps %d windows on the head's side and %d on main's, against the limit of %d; its eligible windows are counted from %s",
			label, kind, len(arm.Head.Rows), len(arm.Main.Rows), arm.Limit, eligibility)
		for at, rows := range [...][]string{arm.Head.Rows, arm.Main.Rows} {
			breaks := cutWalkOrderBreaks(rows)
			t.Logf("%s: the %s arm's list on %s side breaks distance order at %d places: %q", label, kind, CutSides[at], len(breaks), breaks)
		}
		for _, problem := range CutWalkRules(kind, arm.Limit, arm.Head, arm.Main) {
			t.Errorf("%s: %s", label, problem.Text)
		}
		arms[kind] = arm
	}
	return arms
}

func CutWalkArmOfSides(t *testing.T, database *store.Store, raw map[string]int, main explaintest.Statement, kind string, head, mainSide CutWalkSide, unlimited []string) CutWalkArm {
	t.Helper()
	arm := CutWalkArm{Kind: kind, Limit: CutWalkLimit(kind), Head: head, Main: mainSide}
	eligible, unlimited := cutWalkEligible(t, database, main, kind, arm.Limit, raw, unlimited, arm.Head.Rows, arm.Main.Rows)
	arm.Head.eligible, arm.Main.eligible, arm.Unlimited = eligible, eligible, unlimited
	return arm
}

func CutWalkSides(t *testing.T, database *store.Store, statement explaintest.Statement, kinds []string) map[string]CutWalkSide {
	t.Helper()
	var arrays []string
	statement.SQL, arrays = CutWalkArrays(t, statement.SQL, kinds)
	for at, array := range arrays {
		arrays[at] = "array(" + array + ")"
	}
	return CutWalkSidesOf(t, kinds, cutReadArrays(t, database, cutReading(t, statement, "select "+strings.Join(arrays, ", ")), len(arrays)))
}

func CutWalkArrays(t *testing.T, sql string, kinds []string) (readied string, selects []string) {
	t.Helper()
	selects = make([]string, 0, 2*len(kinds))
	for _, kind := range kinds {
		var walk string
		sql, walk = cutWalkRead(t, sql, kind)
		selects = append(selects, walk, cutWalkRepresentativesOf(kind))
	}
	return sql, selects
}

func CutWalkSidesOf(t *testing.T, kinds []string, read [][]string) map[string]CutWalkSide {
	t.Helper()
	sides := make(map[string]CutWalkSide, len(kinds))
	for at, kind := range kinds {
		sides[kind] = CutWalkSide{Rows: cutWalkDistancesRead(t, kind, read[2*at]), Representatives: cutWalkByOwner(t, kind, read[2*at+1])}
	}
	return sides
}

func CutWalkWindows(t *testing.T, database *store.Store, statement explaintest.Statement, kind string) []string {
	t.Helper()
	var walk string
	statement.SQL, walk = cutWalkRead(t, statement.SQL, kind)
	return cutWalkDistancesRead(t, kind, cutReadStrings(t, database, cutReading(t, statement, walk)))
}

func cutWalkRead(t *testing.T, sql, kind string) (readied, walk string) {
	t.Helper()
	columns, from := "window_id || ':' || covers::text || ':' || distance::text", "meaning_"+kind+"_candidates"
	if kind == "issue" {
		columns = "id || ':' || distance::text"
	}
	if strings.Contains(sql, cutWalkOpener(kind)) {
		sql, from = cutWalkHoisted(t, sql, kind), "meaning_"+kind+"_walk"
	}
	return sql, "select " + columns + " from " + from
}

func cutWalkDistancesRead(t *testing.T, kind string, rows []string) []string {
	t.Helper()
	for _, row := range rows {
		if _, distance := CutWalkWindow(row); distance == "" {
			t.Fatalf("the %s arm's walk gave the row %q, with no distance", kind, row)
		} else if _, err := strconv.ParseFloat(distance, 64); err != nil {
			t.Fatalf("the %s arm's walk gave the row %q, whose distance does not read: %v", kind, row, err)
		}
	}
	return rows
}

func cutWalkOpener(kind string) string {
	return "meaning_" + kind + "_candidates as (\n  with meaning_" + kind + "_walk as materialized ("
}

func cutWalkTest(kind string) string {
	return "x.kind = '" + SearchMeaningArmKinds[kind] + "' and x.embedding is not null"
}

func cutWalkHoisted(t *testing.T, sql, kind string) string {
	t.Helper()
	candidates, walk, issues := "meaning_"+kind+"_candidates", "meaning_"+kind+"_walk", "meaning_"+kind+"_issues"
	opener := cutWalkOpener(kind)
	closer := "\n  ),\n  " + issues + " as materialized ("
	if strings.Count(sql, opener) != 1 || strings.Count(sql, closer) != 1 {
		t.Fatalf("the meaning statement no longer holds %s as a member of %s's own WITH list", walk, candidates)
	}
	sql = strings.Replace(sql, opener, walk+" as materialized (", 1)
	return strings.Replace(sql, closer, "\n  ),\n  "+candidates+" as (\n  with "+issues+" as materialized (", 1)
}

func cutWalkRepresentativesOf(kind string) string {
	return CutRelationSelect("(select kind, id, window_id, covers, r from meaning_"+kind+" m("+cutMeaningColumns+"))", "id")
}

func cutWalkByOwner(t *testing.T, kind string, rows []string) map[string]string {
	t.Helper()
	byOwner := make(map[string]string, len(rows))
	for _, row := range rows {
		var representative struct {
			ID       string  `json:"id"`
			WindowID *string `json:"window_id"`
		}
		if err := json.Unmarshal([]byte(row), &representative); err != nil {
			t.Fatalf("read the %s arm's representative window %s: %v", kind, row, err)
		}
		owner := representative.ID
		if representative.WindowID != nil {
			owner = CutWalkOwner(*representative.WindowID)
		}
		if held, repeated := byOwner[owner]; repeated {
			t.Fatalf("the %s arm gives %s two representative windows: %s and %s", kind, owner, held, row)
		}
		byOwner[owner] = row
	}
	return byOwner
}

func CutWalkRawCounts(t *testing.T, database *store.Store, cut asof.Cut, statement explaintest.Statement) map[string]map[string]int {
	t.Helper()
	kinds := SearchKindsAsked(searchroutes.SearchMeaningUnindexedKinds)
	arms := make(map[string]string, len(kinds))
	windowKinds := make([]string, 0, len(kinds))
	for _, arm := range kinds {
		window := SearchMeaningArmKinds[arm]
		arms[window] = arm
		windowKinds = append(windowKinds, window)
	}
	rows, err := database.Pool.Query(t.Context(), `select kind, (embedding <=> $1::vector)::text, count(*)
		from public.embeddings
		where kind = any($2) and embedding is not null and model = $3 and embedded_at <= $4 and ($5 = '' or project_key = $5)
		group by 1, 2`,
		statement.Args[cutArgVector], windowKinds, statement.Args[cutArgModel], cut.Time(), statement.Args[CutArgProject])
	if err != nil {
		t.Fatalf("count the windows of each distance: %v", err)
	}
	defer rows.Close()
	counts := make(map[string]map[string]int, len(arms))
	for rows.Next() {
		var kind, distance string
		var count int
		if err := rows.Scan(&kind, &distance, &count); err != nil {
			t.Fatalf("scan the windows of each distance: %v", err)
		}
		if counts[arms[kind]] == nil {
			counts[arms[kind]] = make(map[string]int)
		}
		counts[arms[kind]][distance] = count
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("count the windows of each distance: %v", err)
	}
	return counts
}

func cutWalkEligible(t *testing.T, database *store.Store, main explaintest.Statement, kind string, limit int, raw map[string]int, unlimited []string, sides ...[]string) (map[string]int, []string) {
	t.Helper()
	kept := make([]map[string]int, len(sides))
	distances := make(map[string]bool)
	for at, rows := range sides {
		kept[at] = cutWalkDistances(rows)
		for distance := range kept[at] {
			distances[distance] = true
		}
	}
	for at, rows := range sides {
		if len(rows) != limit {
			continue
		}
		for distance := range distances {
			if raw[distance] > kept[at][distance] {
				if unlimited == nil {
					unlimited = CutWalkWindows(t, database, cutWalkUnlimited(t, main, kind), kind)
				}
				return cutWalkDistances(unlimited), unlimited
			}
		}
	}
	return raw, nil
}

func cutWalkUnlimited(t *testing.T, main explaintest.Statement, kind string) explaintest.Statement {
	t.Helper()
	walk := cutWalkTest(kind)
	limit := searchroutes.SearchWindowLimit
	if kind == "issue" {
		limit = "limit $7"
	}
	start := strings.Index(main.SQL, walk)
	if start < 0 || strings.Count(main.SQL, walk) != 1 {
		t.Fatalf("main's statement holds %d walks of the %s arm, want 1", strings.Count(main.SQL, walk), kind)
	}
	end := strings.Index(main.SQL[start:], "\n       "+limit+"\n    ) w")
	if end < 0 {
		t.Fatalf("main's walk of the %s arm ends in no %s", kind, limit)
	}
	end += start + len("\n       ")
	main.SQL = main.SQL[:end] + main.SQL[end+len(limit):]
	return main
}

const CutPageSelect = "\nselect p.total,"

func cutReading(t *testing.T, statement explaintest.Statement, final string) explaintest.Statement {
	t.Helper()
	boundary := strings.Index(statement.SQL, CutPageSelect)
	if boundary < 0 {
		t.Fatal("the meaning statement has no final page select")
	}
	statement.SQL = statement.SQL[:boundary] + ", unused_page as (" + statement.SQL[boundary:] + ")\n" + final
	return statement
}

func cutReadStrings(t *testing.T, database *store.Store, statement explaintest.Statement) []string {
	t.Helper()
	read := []string{}
	RunSearchStatement(t, t.Context(), database, statement.SQL, statement.Args, searchroutes.SearchScanSettings(searchroutes.SearchMeaningScan, time.Minute),
		func(row pgx.CollectableRow) error {
			value, err := pgx.RowTo[string](row)
			if err != nil {
				return err
			}
			read = append(read, value)
			return nil
		})
	return read
}

func CutRelationSelect(relation, order string) string {
	return "select to_jsonb(cut_row)::text from " + relation + " cut_row order by " + order
}

var CutSides = [...]string{"the head's", "main's"}

func cutReadsCostProblems(t *testing.T, head, main map[string]CutReadsArm, label string) map[string]string {
	t.Helper()
	problems := make(map[string]string)
	for _, kind := range SearchKindsAsked(searchroutes.SearchMeaningUnindexedKinds) {
		headArm, mainArm := head[SearchMeaningArmKinds[kind]], main[SearchMeaningArmKinds[kind]]
		if headArm.Blocks == 0 || mainArm.Blocks == 0 {
			problems[kind] = fmt.Sprintf("rule 6: the %s arm has no measured reads (main's %.0f blocks, the head's %.0f)",
				kind, mainArm.Blocks, headArm.Blocks)
			continue
		}
		ratio := headArm.Blocks / mainArm.Blocks
		t.Logf("READ COST %s arm=%s main=%.0f head=%.0f ratio=%.3f main_walk=%.0f head_walk=%.0f checked=%.0f",
			label, kind, mainArm.Blocks, headArm.Blocks, ratio, mainArm.Walk, headArm.Walk, headArm.Checked)
		if headArm.Blocks > mainArm.Blocks {
			problems[kind] = fmt.Sprintf("rule 6: the %s arm reads %.0f blocks under the head's statement at the cut, %.3f times the %.0f it reads under main's",
				kind, headArm.Blocks, ratio, mainArm.Blocks)
			t.Logf("%s: the %s arm under the head's statement at the cut, by scan:\n%s", label, kind, headArm.Reads)
			t.Logf("%s: the %s arm under main's statement at the cut, by scan:\n%s", label, kind, mainArm.Reads)
		}
	}
	return problems
}

func CutReadsHold(t *testing.T, database *store.Store, live, main explaintest.Statement, label string) (headReads, mainReads map[string]CutReadsArm) {
	t.Helper()
	mainReads = CutReadsArmBlocks(t, database, main)
	headReads = CutReadsArmBlocks(t, database, live)
	problems := cutReadsCostProblems(t, headReads, mainReads, label)
	for _, kind := range SearchKindsAsked(searchroutes.SearchMeaningUnindexedKinds) {
		if problem, found := problems[kind]; found {
			t.Errorf("%s: %s", label, problem)
		}
	}
	return headReads, mainReads
}

func CutControlReadsMainAsHead(t *testing.T, database *store.Store, main explaintest.Statement, mainReads map[string]CutReadsArm, label string) {
	t.Helper()
	label += " control of rule 6 with main's statement as the head's"
	again := CutReadsArmBlocks(t, database, main)
	problems := cutReadsCostProblems(t, again, mainReads, label)
	unequal := cutReadsUnequalArms(again, mainReads)
	for _, kind := range SearchKindsAsked(searchroutes.SearchMeaningUnindexedKinds) {
		if problem, found := problems[kind]; found {
			t.Errorf("%s: the checker found a problem where both sides run main's statement: %s", label, problem)
		}
		if problem, found := unequal[kind]; found {
			t.Errorf("%s: %s", label, problem)
		}
	}
	cutControlReadsPlantedRead(t, database, main, mainReads, label)
}

func cutReadsUnequalArms(reads, mainReads map[string]CutReadsArm) map[string]string {
	problems := make(map[string]string)
	for _, kind := range SearchKindsAsked(searchroutes.SearchMeaningUnindexedKinds) {
		arm, mainArm := reads[SearchMeaningArmKinds[kind]], mainReads[SearchMeaningArmKinds[kind]]
		if arm.Blocks != mainArm.Blocks {
			problems[kind] = fmt.Sprintf("the %s arm reads %.0f blocks as the head's side and %.0f as main's, a ratio of %.3f, want exactly 1; the counted runs read %v blocks of the catalogs as the head's side and %v as main's",
				kind, arm.Blocks, mainArm.Blocks, arm.Blocks/mainArm.Blocks, arm.catalogReads, mainArm.catalogReads)
		}
	}
	return problems
}

const cutReadsPlantedRead = "(select count(*) from public.projects planted) >= 0"

func cutControlReadsPlantedRead(t *testing.T, database *store.Store, main explaintest.Statement, mainReads map[string]CutReadsArm, label string) {
	t.Helper()
	label += ", with a read of projects planted in each arm's walk"
	planted := main
	for _, kind := range SearchKindsAsked(searchroutes.SearchMeaningUnindexedKinds) {
		walk := cutWalkTest(kind)
		if count := strings.Count(planted.SQL, walk); count != 1 {
			t.Fatalf("%s: main's statement holds %d of the %s arm's walk test %q, want 1: the control has nothing to plant on", label, count, kind, walk)
		}
		planted.SQL = strings.Replace(planted.SQL, walk, walk+" and "+cutReadsPlantedRead, 1)
	}
	reads := CutReadsArmBlocks(t, database, planted)
	unequal := cutReadsUnequalArms(reads, mainReads)
	for _, kind := range SearchKindsAsked(searchroutes.SearchMeaningUnindexedKinds) {
		copied, mainArm := reads[SearchMeaningArmKinds[kind]], mainReads[SearchMeaningArmKinds[kind]]
		if problem, found := unequal[kind]; found && copied.Blocks > mainArm.Blocks {
			t.Logf("%s: the control planted a read of projects in the %s arm's walk, and the comparison found it, %.0f blocks more: %s", label, kind, copied.Blocks-mainArm.Blocks, problem)
			continue
		}
		t.Errorf("%s: the control planted a read of projects in the %s arm's walk, and the comparison did not find the arm reading more: the copy's arm reads %.0f blocks and main's %.0f",
			label, kind, copied.Blocks, mainArm.Blocks)
	}
}

const cutReadsPlantedScan = "(select count(*) from public.embeddings planted where vector_dims(planted.embedding) > 0) >= 0"

func CutControlReadsExtraScan(t *testing.T, database *store.Store, head explaintest.Statement, mainReads map[string]CutReadsArm, label string) {
	t.Helper()
	label += " control of rule 6 with an extra scan of embeddings in each arm's walk"
	planted := head
	for _, kind := range SearchKindsAsked(searchroutes.SearchMeaningUnindexedKinds) {
		walk := cutWalkTest(kind)
		if count := strings.Count(planted.SQL, walk); count != 1 {
			t.Fatalf("%s: the head's statement holds %d of the %s arm's walk test %q, want 1: the control has nothing to plant on", label, count, kind, walk)
		}
		planted.SQL = strings.Replace(planted.SQL, walk, walk+" and "+cutReadsPlantedScan, 1)
	}
	reads := CutReadsArmBlocks(t, database, planted)
	problems := cutReadsCostProblems(t, reads, mainReads, label)
	for _, kind := range SearchKindsAsked(searchroutes.SearchMeaningUnindexedKinds) {
		cutControlReadsFound(t, label, kind, "planted an extra scan of embeddings in the "+kind+" arm's walk", reads, mainReads, problems)
	}
}

func CutControlReadsDoubledCheck(t *testing.T, database *store.Store, head explaintest.Statement, headReads map[string]CutReadsArm, label string) {
	t.Helper()
	label += " control of the read count with the issue arm's check made twice for each window"
	visibility := searchroutes.SearchAsOfVisibleItem("issue", "e.id", searchroutes.SearchMeaningSeenParam)
	_, after, _ := strings.Cut(head.SQL, cutReadsCheckAnchor(visibility))
	check, _, found := strings.Cut(after, " end as kept")
	planted := head
	planted.SQL = CutReadsPlantBeforeCheck(t, head.SQL, visibility, check+" twice", label)
	if !found || !strings.HasPrefix(check, "(select ") || !strings.HasSuffix(check, ")") {
		t.Fatalf("%s: the issue arm's walk holds no check, a scalar subquery, between its test of a window's visibility and the end of kept: the control has nothing to plant on", label)
	}
	arm := SearchMeaningArmKinds["issue"]
	copied, own := CutReadsArmBlocks(t, database, planted)[arm], headReads[arm]
	t.Logf("READ COST %s arm=issue head=%.0f copy=%.0f rows=%.0f head_walk=%.0f copy_walk=%.0f",
		label, own.Blocks, copied.Blocks, own.Rows, own.Walk, copied.Walk)
	if own.Rows <= 0 || copied.Walk != own.Walk || copied.Blocks-own.Blocks < own.Rows {
		t.Errorf("%s: the copy's issue arm walks %.0f and reads %.0f blocks, want the head's walk of %.0f and at least one block more than the head's %.0f for each of its %.0f rows: the count does not see the check made twice",
			label, copied.Walk, copied.Blocks, own.Walk, own.Blocks, own.Rows)
	}
}

func cutReadsCheckAnchor(visibility string) string {
	return "case when " + visibility + " then "
}

func CutReadsPlantBeforeCheck(t *testing.T, sql, visibility, probe, label string) string {
	t.Helper()
	anchor := cutReadsCheckAnchor(visibility)
	if count := strings.Count(sql, anchor); count != 1 {
		t.Fatalf("%s: the statement holds %d of the arm's test of a window's visibility before its check, want 1: the control has nothing to plant on", label, count)
	}
	return strings.Replace(sql, anchor, strings.TrimSuffix(anchor, " then ")+" and (select count(*) from "+probe+") >= 0 then ", 1)
}

func cutControlReadsFound(t *testing.T, label, kind, fault string, reads, mainReads map[string]CutReadsArm, problems map[string]string) {
	t.Helper()
	copied, mainArm := reads[SearchMeaningArmKinds[kind]], mainReads[SearchMeaningArmKinds[kind]]
	if problem, found := problems[kind]; found && copied.Blocks > 0 && mainArm.Blocks > 0 {
		t.Logf("%s: the control %s, and the checker found it: %s", label, fault, problem)
		return
	}
	t.Errorf("%s: the control %s, and the checker did not find the arm reading more than main's: the copy's arm reads %.0f blocks, main's %.0f",
		label, fault, copied.Blocks, mainArm.Blocks)
}
