package main

import (
	"encoding/json"
	"go/ast"
	"go/token"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

var (
	storedTimeCast   = regexp.MustCompile(`(\$\d+\s*::\s*)?([A-Za-z_]\w*|\x00|[)\]])((?:\s*(?:->>?|#>>?)\s*(?:'[^']*'|-?\d+))+)(?:\s*,\s*'[^']*')*\s*\)\s*::\s*(?:timestamptz|timestamp|date)\b`)
	storedTimeStep   = regexp.MustCompile(`'[^']*'|-?\d+`)
	storedTimeRecord = regexp.MustCompile(`(?i)jsonb?_to_record(?:set)?\s*\(([^()]*)\)\s*as\s+\w+\s*\(([^()]*)\)`)
	storedTimeColumn = regexp.MustCompile(`(\w+)\s+(?:timestamptz|timestamp|date)\b`)
)

var storedTimeAliases = map[string]string{
	"l":           "layers",
	"observation": "github_readiness",
}

var storedTimesOfNoColumn = map[string]string{
	"kept":   "a row that the search as of a time makes in its own statement, from created_at and updated_at",
	"p_view": "a parameter of the functions of the CI evidence of a merge window, whose caller makes it",
}

func storedTimesIn(text string) []string {
	var found []string
	add := func(document string, steps ...string) {
		if strings.ContainsAny(document, "\x00)]") {
			document = "?"
		}
		found = append(found, strings.Join(append([]string{document}, steps...), "."))
	}
	for _, m := range storedTimeCast.FindAllStringSubmatch(text, -1) {
		if m[1] != "" {
			continue
		}
		var steps []string
		for _, step := range storedTimeStep.FindAllString(m[3], -1) {
			steps = append(steps, strings.Split(strings.Trim(step, "'{}"), ",")...)
		}
		add(m[2], steps...)
	}
	for _, m := range storedTimeRecord.FindAllStringSubmatch(text, -1) {
		if strings.Contains(m[1], "$") || strings.HasPrefix(m[1], "\x00::") {
			continue
		}
		for _, column := range storedTimeColumn.FindAllStringSubmatch(m[2], -1) {
			add(m[1][strings.LastIndex(m[1], ".")+1:], column[1])
		}
	}
	return found
}

func storedTimesCast(t *testing.T) map[string][]string {
	t.Helper()
	type part struct{ text, constant string }
	type joined struct {
		parts []part
		site  string
	}
	var texts []joined
	consts := map[string]string{}
	walkServerSource(t, func(source serverSource) {
		source.stringConstants(consts)
		var read func(ast.Node) bool
		var join func(ast.Expr) []part
		join = func(e ast.Expr) []part {
			if sum, ok := e.(*ast.BinaryExpr); ok && sum.Op == token.ADD {
				return append(join(sum.X), join(sum.Y)...)
			}
			if text, ok := stringLiteral(e); ok {
				return []part{{text: text}}
			}
			ast.Inspect(e, read)
			return []part{{text: "\x00", constant: source.constantName(e)}}
		}
		read = func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.BinaryExpr:
				if n.Op == token.ADD {
					texts = append(texts, joined{join(n), source.site(n)})
					return false
				}
			case *ast.BasicLit:
				if text, ok := stringLiteral(n); ok {
					texts = append(texts, joined{[]part{{text: text}}, source.site(n)})
				}
			}
			return true
		}
		ast.Inspect(source.file, read)
	}, func(text, site string) {
		texts = append(texts, joined{[]part{{text: text}}, site})
	})
	found := map[string][]string{}
	for _, text := range texts {
		var whole strings.Builder
		for _, p := range text.parts {
			if value, ok := consts[p.constant]; ok {
				whole.WriteString(value)
			} else {
				whole.WriteString(p.text)
			}
		}
		for _, name := range storedTimesIn(whole.String()) {
			if !slices.Contains(found[name], text.site) {
				found[name] = append(found[name], text.site)
			}
		}
	}
	return found
}

func storedTimeListed(name string) bool {
	document, path, _ := strings.Cut(name, ".")
	if column, ok := storedTimeAliases[document]; ok {
		document = column
	}
	if document != "?" {
		path = document + "." + path
	}
	for _, held := range slices.Concat(copyMovedTimes, copyStayingTimes) {
		for _, listed := range held.Paths {
			whole := "." + held.Column
			for step := range strings.SplitSeq(listed, ".") {
				if _, err := strconv.Atoi(step); err != nil && step != "*" {
					whole += "." + step
				}
			}
			if strings.HasSuffix(whole, "."+path) {
				return true
			}
		}
	}
	return false
}

// TestEveryStoredTimeThatTheServerCastsIsListed reads the server's SQL for each cast of a time out of
// a JSON document (storedTimesCast). Each is one that the copy's shift moves (copyMovedTimes) or one
// that stays with its reason (copyStayingTimes). The test does not see a time that Go parses, a time
// that SQL compares as text, or a cast of an expression that a Go function writes
// (asks.NodeAnsweredAtOf), and it knows a document by its column's name alone, whatever its table and
// whatever the type of its event: the reader of a new time of those kinds adds it to a list.
func TestEveryStoredTimeThatTheServerCastsIsListed(t *testing.T) {
	t.Parallel()
	found := storedTimesCast(t)
	if len(found) == 0 {
		t.Fatal("the server's SQL casts no time out of a document, so the test reads nothing")
	}
	documents := map[string]bool{}
	for _, name := range slices.Sorted(maps.Keys(found)) {
		document, _, _ := strings.Cut(name, ".")
		documents[document] = true
		if _, ok := storedTimesOfNoColumn[document]; !ok && !storedTimeListed(name) {
			t.Errorf("the server casts the time %q out of a document (%s), and neither copyMovedTimes nor copyStayingTimes names it", name, strings.Join(found[name], ", "))
		}
	}
	for _, document := range slices.Concat(slices.Sorted(maps.Keys(storedTimeAliases)), slices.Sorted(maps.Keys(storedTimesOfNoColumn))) {
		if !documents[document] {
			t.Errorf("the server casts no time out of a document that it names %s, which this test explains", document)
		}
	}
}

// TestTheScanOfCastsReadsEachFormOfOne reads one cast of each form that the server's SQL has, and
// finds that a time which no list names is on neither.
func TestTheScanOfCastsReadsEachFormOfOne(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ text, want string }{
		{`select (e.payload->>'closed_at')::timestamptz from events e`, "payload.closed_at"},
		{`(e.payload -> 'answer' ->> 'at') :: timestamptz`, "payload.answer.at"},
		{`(w.github_readiness#>>'{rules,policy_at}')::timestamptz`, "github_readiness.rules.policy_at"},
		{`nullif(payload->>'due_date', '')::date`, "payload.due_date"},
		{"(\x00->>'at')::timestamptz", "?.at"},
		{`cross join lateral jsonb_to_recordset(c.joined_approvals) as a(tree text, approved_at timestamptz)`, "joined_approvals.approved_at"},
		{`($6::jsonb->>'at')::timestamptz`, ""},
		{`from jsonb_to_recordset($1::jsonb) as w(id text, at timestamptz)`, ""},
		{`(payload->>'number')::int`, ""},
	} {
		if got := strings.Join(storedTimesIn(tc.text), " "); got != tc.want {
			t.Errorf("%q casts the times %q, want %q", tc.text, got, tc.want)
		}
	}
	for _, name := range []string{"payload.paused_at", "github_readiness.policy_at", "closed_at.at"} {
		if storedTimeListed(name) {
			t.Errorf("%s is on a list, want a time that no list names", name)
		}
	}
}

func openStoredTimes(t *testing.T) *store.Store {
	t.Helper()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(t.Context(), `create schema loadtest_copy; set check_function_bodies = off; `+copyFunctionsSQL+`; set check_function_bodies = on`, pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatalf("make the copy's functions: %v", err)
	}
	return database
}

func storedTimeDocument(t *testing.T, path, at string) string {
	t.Helper()
	if path == "" {
		return at
	}
	const unlisted = "2026-11-30T09:00:00Z"
	var value any = at
	for _, step := range slices.Backward(strings.Split(path, ".")) {
		place, err := strconv.Atoi(step)
		switch {
		case step == "*":
			value = []any{value, value}
		case err == nil:
			list := make([]any, place+1)
			list[0], list[place] = unlisted, value
			value = list
		default:
			value = map[string]any{step: value, "unlisted_at": unlisted}
		}
	}
	document, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(document)
}

// TestTheCopyMovesEachListedTimeAndNoOther shifts, for each path of both lists and each kind of row
// that can hold it, a value with a time there. A time of copyMovedTimes moves by the shift in the
// rows that its entry names, and stays in a row of another kind. A time of copyStayingTimes stays in
// each. Nothing else of the value changes.
func TestTheCopyMovesEachListedTimeAndNoOther(t *testing.T) {
	t.Parallel()
	database := openStoredTimes(t)
	ctx := t.Context()
	meta, err := loadCopyTableMeta(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	const at, later = "2026-12-01T12:00:00.5Z", "2026-12-04T12:00:00.5Z"
	shift := copyShiftLiteral((72 * time.Hour).Seconds())
	check := func(held copyStoredTime, by string, kinds []string, moves func(kind string) bool) {
		t.Helper()
		name := held.Table + "." + held.Column
		if meta[held.Table] == nil || meta[held.Table].column(held.Column).Name == "" {
			t.Errorf("a list names %s, which the server's schema lacks", name)
			return
		}
		if rule := copyRules[held.Table]; rule.Table != copyRuleReplicate && rule.Table != copyRuleGlobal {
			t.Errorf("a list names %s, whose rows the copy does not hold", name)
			return
		}
		column := meta[held.Table].column(held.Column)
		shifted, _, _ := copyShifted(held.Table, column, quoteIdent(column.Name), shift)
		query := `select (` + shifted + `)::text, ($2::text::` + column.UDT + `)::text
			from (select $1::text::` + column.UDT + ` as ` + quoteIdent(column.Name) + `, $3::text as ` + quoteIdent(by) + `) held`
		for _, path := range held.Paths {
			for _, kind := range kinds {
				left := at
				if moves(kind) {
					left = later
				}
				var got, want string
				if err := database.Pool.QueryRow(ctx, query, storedTimeDocument(t, path, at), storedTimeDocument(t, path, left), kind).Scan(&got, &want); err != nil {
					t.Fatalf("shift %s of %s %q: %v", path, name, kind, err)
				}
				if got != want {
					t.Errorf("the shift leaves %s of %s %q as %s, want %s", path, name, kind, got, want)
				}
			}
		}
	}
	for _, held := range copyMovedTimes {
		if held.By == "" {
			check(held, "no kind", []string{""}, func(string) bool { return true })
			continue
		}
		check(held, held.By, append(slices.Clone(held.Is), "another kind"), func(kind string) bool { return slices.Contains(held.Is, kind) })
	}
	for _, held := range copyStayingTimes {
		by, kinds := held.By, held.Is
		if by == "" {
			by, kinds = "no kind", []string{""}
			for _, moved := range copyMovedTimes {
				if moved.Table == held.Table && moved.Column == held.Column && moved.By != "" {
					by, kinds = moved.By, append(kinds, moved.Is...)
				}
			}
		}
		check(held, by, kinds, func(string) bool { return false })
	}
}

// TestAMovedTimeKeepsItsForm moves by three days a time in each form that a document holds one, and a
// document whose listed places hold no time.
func TestAMovedTimeKeepsItsForm(t *testing.T) {
	t.Parallel()
	database := openStoredTimes(t)
	ctx := t.Context()
	for _, tc := range []struct{ from, want string }{
		{"2026-12-01T12:00:00Z", "2026-12-04T12:00:00Z"},
		{"2026-12-01T12:00:10.5Z", "2026-12-04T12:00:10.5Z"},
		{"2026-12-30T23:59:59.123456Z", "2027-01-02T23:59:59.123456Z"},
		{"2026-12-01T12:00:00.123456789Z", "2026-12-04T12:00:00.123456789Z"},
		{"2026-12-01T12:00:00.25+00:00", "2026-12-04T12:00:00.25+00:00"},
		{"2026-12-01T02:00:00+05:30", "2026-12-04T02:00:00+05:30"},
		{"2026-12-01T22:00:00-08:00", "2026-12-04T22:00:00-08:00"},
		{"0001-01-01T00:00:00Z", "0001-01-01T00:00:00Z"},
		{"2026-12-01", "2026-12-01"},
		{"soon", "soon"},
		{"", ""},
	} {
		var got string
		if err := database.Pool.QueryRow(ctx, `select loadtest_copy.moved($1, 259200)`, tc.from).Scan(&got); err != nil {
			t.Fatalf("move %q: %v", tc.from, err)
		}
		if got != tc.want {
			t.Errorf("%q moves to %q, want %q", tc.from, got, tc.want)
		}
	}
	var kept, null bool
	if err := database.Pool.QueryRow(ctx, `select d = loadtest_copy.times(d, array['closed_at', 'claim.at', 'answer.at', 'since.*', 'gone', 'number', 'number.at'], 259200),
			loadtest_copy.times(null, array['at'], 259200) is null
		from (select '{"closed_at":null,"claim":null,"answer":{"user":"alice"},"since":{},"number":5}'::jsonb) held (d)`).Scan(&kept, &null); err != nil {
		t.Fatal(err)
	}
	if !kept || !null {
		t.Errorf("a document with no time at the listed places is left as it was: %t, and no document stays none: %t, want both", kept, null)
	}
}

const storedTimesReadiness = `
insert into workflow_task_slots (issue_key, task_key, task_id) values ('TIME-2', 'default/build', 'build');
insert into workflow_task_readiness_repositories (repo) values ('octo/app');
insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
values ('octo/app', 'main', repeat('a', 40), '{}', '2026-12-01T12:00:00Z');
insert into merge_window_readiness_policy_fences (repo, ruleset_id, recorded_at, witness)
values ('octo/app', 1, '2026-12-01T11:00:00.25Z', '{"updated_at":"2026-12-01T10:59:00Z"}');
insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, event_at, base_sha, base_sha_head, base_sha_ref, base_sha_event_at)
values ('octo/app', 7, repeat('b', 40), 'work', 'main', 'open', 'TIME-2', '2026-12-01T11:30:00Z', repeat('a', 40), repeat('b', 40), 'main', '2026-12-01T11:30:00Z');
insert into pull_request_window_facts (repo, number, head_sha, github_readiness_invalidated_at, github_readiness)
values ('octo/app', 7, repeat('b', 40), '2026-12-01T12:01:00Z', jsonb_build_object(
	'head', repeat('b', 40), 'base', repeat('a', 40), 'base_ref', 'main', 'review', 'approved', 'conflict', 'clean', 'read_at', '2026-12-01T12:02:00Z',
	'rules', '{"ref":"main","policy_at":"2026-12-01T11:00:00.25Z"}'::jsonb,
	'head_checks', '{"contexts":[{"name":"test","app":1,"run":1,"state":"completed","conclusion":"success","at":"2026-12-01T11:40:00Z"}]}'::jsonb));`

// TestTheCopyKeepsStoredTimesEqualToTheColumns copies at multiple 2, from a recovery point three days
// old, a closed issue, and an open one with an answered question and a pull request whose readiness is
// current and reported. Each closed issue of the copy equals its close event as the server compares
// the two, in Go and in SQL. Each answer has one time in its question, its event and its node. The
// readiness is still current, and the first write of it owes its issue no event.
func TestTheCopyKeepsStoredTimesEqualToTheColumns(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	exec := func(sql string) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", firstLine(strings.TrimSpace(sql)), err)
		}
	}
	read := func(sql string, args ...any) (value string) {
		t.Helper()
		if err := database.Pool.QueryRow(ctx, sql, args...).Scan(&value); err != nil {
			t.Fatalf("%s: %v", firstLine(sql), err)
		}
		return value
	}
	writeSmallCopySource(t, database, "TIME", 2)
	if !t.Run("close and answer", func(t *testing.T) {
		handler := newCopyTestServer(t, database)
		copyTestSend(t, handler, http.MethodPatch, "/api/v1/issues/TIME-1", `{"status":"done"}`)
		copyTestPost(t, handler, "/api/v1/issues/TIME-2/asks", `{"question":"Which lane runs last?","urgency":"low","options":[{"label":"Yes","description":"Go on"}]}`)
		copyTestPost(t, handler, "/api/v1/asks/"+read(`select id::text from asks where issue_key = 'TIME-2'`)+"/answer", `{"expected_edited_at":null,"selected":["Yes"]}`)
	}) {
		t.FailNow()
	}
	exec(storedTimesReadiness)
	exec(`update workflow_task_github_readiness_owed set pending = false`)
	const (
		owed    = `select concat_ws(' ', count(*), bool_or(pending)) from workflow_task_github_readiness_owed`
		current = `select concat_ws(' ', (w.github_readiness#>>'{rules,policy_at}')::timestamptz is not distinct from
				(select max(p.recorded_at) from merge_window_readiness_policy_fences p where p.repo = w.repo),
			(w.github_readiness->>'read_at')::timestamptz > w.github_readiness_invalidated_at) from pull_request_window_facts w`
		checked = `select github_readiness#>>'{head_checks,contexts,0,at}' from pull_request_window_facts`
	)
	if got := read(owed); got != "1 f" {
		t.Fatalf("the source holds the readiness (rows, pending) %q, want 1 reported one", got)
	}
	if got := read(current); got != "t t" {
		t.Fatalf("the source's readiness is (of the newest policy, read since it was invalidated) %q, want t t", got)
	}
	closes := func(when string) map[string]time.Time {
		t.Helper()
		rows, err := database.Pool.Query(ctx, `select i.key, i.closed_at, e.payload->>'closed_at', (e.payload->>'closed_at')::timestamptz = i.closed_at
			from issues i join events e on e.issue_key = i.key and e.type = 'issue.closed' where i.closed_at is not null`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		found := map[string]time.Time{}
		for rows.Next() {
			var key, recorded string
			var closed time.Time
			var equal bool
			if err := rows.Scan(&key, &closed, &recorded, &equal); err != nil {
				t.Fatal(err)
			}
			found[key] = closed
			if at, err := time.Parse(time.RFC3339Nano, recorded); err != nil || !at.Equal(closed) || !equal {
				t.Errorf("%s the close event of %s holds %q (%v), want the issue's %s", when, key, recorded, err, closed.Format(time.RFC3339Nano))
			}
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return found
	}
	before := closes("in the source")
	if len(before) != 1 {
		t.Fatalf("the source holds the closed issues %v, want TIME-1", before)
	}

	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		Multiple: 2, PrivateProjects: []string{}, RecoveryPoint: time.Now().Add(-72 * time.Hour).UTC(),
	}); err != nil {
		t.Fatalf("copyDatabase: %v", err)
	}

	after := closes("in the copy")
	if got, want := slices.Sorted(maps.Keys(after)), []string{"TIME-1", replicaKey(t, "TIME-1", 2, 1)}; !slices.Equal(got, want) {
		t.Errorf("the copy holds the closed issues %v, want %v", got, want)
	}
	for key, closed := range after {
		if moved := closed.Sub(before["TIME-1"]); moved < 71*time.Hour {
			t.Errorf("the close of %s moved %s, want three days", key, moved)
		}
	}
	if got := read(`select concat_ws(' ', count(*),
			count(*) filter (where (a.answer->>'at')::timestamptz > now() + interval '71 hours'),
			count(*) filter (where exists (select from events e where e.issue_key = a.issue_key and e.type = 'ask.answered' and e.payload#>>'{answer,at}' = a.answer->>'at')),
			count(*) filter (where exists (select from graph_tuples n where n.from_kind = 'ask' and n.from_id = a.id::text
				and n.kind = 'answered_at' and n.to_id is distinct from a.answer->>'at')))
		from asks a where a.answer is not null`); got != "2 2 2 0" {
		t.Errorf("the copy's answers are (all, moved, with the time of their event, with another time in their node) %q, want 2 2 2 0", got)
	}
	if got := read(current); got != "t t" {
		t.Errorf("the copy's readiness is (of the newest policy, read since it was invalidated) %q, want t t", got)
	}
	if got := read(checked); got != "2026-12-01T11:40:00Z" {
		t.Errorf("the copy holds GitHub's time of the check as %s, want it as GitHub gave it", got)
	}
	if got := read(owed); got != "1 f" {
		t.Errorf("the copy holds the readiness (rows, pending) %q, want 1 reported one", got)
	}
	exec(`update pull_request_window_facts set github_readiness = jsonb_set(github_readiness, '{read_at}', to_jsonb(now() + interval '4 days'))`)
	if got := read(owed); got != "1 f" {
		t.Errorf("the first write of the readiness after the copy leaves it (rows, pending) %q, want 1 reported one", got)
	}
}

const storedTimesMerge = `
insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id)
values ('WHOLE-1', gen_random_uuid(), 1, 'build', 'implement', 0, 1, 'ses-whole', gen_random_uuid());
insert into workflow_run_reports (issue_key, run_id, launch, summary, verdict, commit_id, failed_tasks)
select issue_key, run_id, launch, 'Report', 'pass', '', '{}' from workflow_run_launches where issue_key = 'WHOLE-1';
insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, event_at, merged_at)
values ('octo/whole', 9, repeat('b', 40), 'work', 'main', 'merged', 'WHOLE-1', '2026-12-01T12:00:00Z', '2026-12-01T12:00:00Z');
insert into workflow_task_carried_heads (issue_key, receipt_id, repository, pull_request, base_ref, base_sha, head_sha, joined_approvals)
select issue_key, id, 'octo/whole', 9, 'main', repeat('a', 40), repeat('b', 40),
	'[{"approved_at":"2026-12-01T11:00:00Z","confirmed_at":"2026-12-01T11:00:01Z","ended_at":"2026-12-01T12:00:00.4Z"}]'
from workflow_run_reports where issue_key = 'WHOLE-1';`

// TestTheCopyKeepsTheOrderOfAWholeSecondMerge copies a pull request that GitHub merged at a whole
// second, and an approval that ended 0.4 seconds later. The server reads a whole-second merge as any
// moment of that second (joined_merge_time_upper_bound), so the approval does not count for it. The
// recovery point holds a fraction of a second, and the copy starts a whole number of seconds after it.
// So the copy's merge is at a whole second too, and the approval still does not count.
func TestTheCopyKeepsTheOrderOfAWholeSecondMerge(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	writeSmallCopySource(t, database, "WHOLE", 1)
	if _, err := database.Pool.Exec(ctx, storedTimesMerge); err != nil {
		t.Fatalf("write the merge: %v", err)
	}
	read := func() (held string) {
		t.Helper()
		if err := database.Pool.QueryRow(ctx, `select concat_ws(' ', count(*), bool_and(h.merged_at = date_trunc('second', h.merged_at)),
				bool_or(joined_approval_holds_at((a->>'confirmed_at')::timestamptz, (a->>'ended_at')::timestamptz, h.merged_at, false)))
			from workflow_task_carried_heads c join pull_request_heads h on h.repo = c.repository and h.number = c.pull_request
			cross join lateral jsonb_array_elements(c.joined_approvals) a`).Scan(&held); err != nil {
			t.Fatal(err)
		}
		return held
	}
	if got := read(); got != "1 t f" {
		t.Fatalf("the source's approvals are (all, of a whole-second merge, counted for it) %q, want 1 t f", got)
	}
	recovery := time.Now().Add(-72*time.Hour - 300*time.Millisecond).UTC()
	rec, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{Multiple: 2, PrivateProjects: []string{}, RecoveryPoint: recovery})
	if err != nil {
		t.Fatalf("copyDatabase: %v", err)
	}
	if elapsed := rec.StartedAt.Sub(recovery); elapsed%time.Second != 0 || elapsed.Seconds() != rec.TimeShiftSeconds {
		t.Errorf("the copy starts %s after its recovery point and moves its times by %v seconds, want one whole number of seconds", elapsed, rec.TimeShiftSeconds)
	}
	if got := read(); got != "2 t f" {
		t.Errorf("the copy's approvals are (all, of a whole-second merge, counted for it) %q, want 2 t f", got)
	}
}
