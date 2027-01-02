package mergewindow_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

type verdictSeed struct {
	h          *mergewindowtest.Harness
	intake     map[int]bool
	bulk       []int
	reference  int
	runIDs     map[int]int64
	approvedAt time.Time
	tables     []string
	before     verdictSeedRows
}

func newVerdictSeed(t *testing.T, h *mergewindowtest.Harness, intake []int) *verdictSeed {
	t.Helper()
	rows, err := h.Store.Pool.Query(t.Context(), `select format('%I.%I', n.nspname, c.relname)
		from pg_catalog.pg_class c join pg_catalog.pg_namespace n on n.oid = c.relnamespace
		where c.relkind = 'r' and n.nspname not in ('pg_catalog', 'information_schema') and n.nspname not like 'pg\_%'
		order by 1`)
	if err != nil {
		t.Fatal(err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(tables) == 0 {
		t.Fatalf("verdict seed: catalog tables UNKNOWN: got %d tables: %v", len(tables), err)
	}
	s := &verdictSeed{h: h, intake: make(map[int]bool, len(intake)), reference: intake[0], tables: tables}
	for _, n := range intake {
		s.intake[n] = true
	}
	s.before = s.snapshot(t, tables)
	return s
}

func setVerdictApproval(h *mergewindowtest.Harness, number int, head string, submittedAt time.Time) {
	h.GitHub.Edit(number, func(p *mergewindowtest.Pull) {
		p.Mergeable = mergewindow.MergeableYes
		p.ReviewDecision = "APPROVED"
		p.Approvals = []mergewindowtest.Review{{Reviewer: "alice", Commit: head, WriteAccess: true, ID: int64(number), SubmittedAt: submittedAt}}
	})
}

const verdictSeedInputs = `with pulls as (
	select n, run_id, (n - $2::int) * interval '1 microsecond' as shift, lpad(to_hex(n), 40, '0') as head,
		'ACME-' || n as issue, 'https://github.com/' || $3::text || '/pull/' || n as url
	from unnest($1::int[], $4::bigint[]) as seeds(n, run_id)
)`

func (s *verdictSeed) fill(t *testing.T, numbers []int) {
	t.Helper()
	const repo = mergewindowtest.Repo
	s.runIDs = make(map[int]int64, len(numbers))
	seen := make(map[int64]bool, len(numbers))
	for _, n := range numbers {
		head := fmt.Sprintf("%040x", n)
		record, err := s.h.CI.Read(t.Context(), repo, head)
		if err != nil || !record.Known || len(record.Runs) != 1 {
			t.Fatalf("verdict seed: want one CI check run for pull request #%d at %s: %v", n, head, err)
		}
		id := record.Runs[0].ID
		if id <= 0 || seen[id] {
			t.Fatalf("verdict seed: pull request #%d has invalid or repeated CI run ID %d", n, id)
		}
		s.runIDs[n], seen[id] = id, true
	}
	bulkRunIDs := make([]int64, 0, len(s.bulk))
	for _, n := range s.bulk {
		bulkRunIDs = append(bulkRunIDs, s.runIDs[n])
	}
	for _, statement := range []string{
		`insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key,
			attribution_source, attribution_rule, title, url, checked_at, facts_at, attribution_complete,
			pull_repository_id, pull_request_id, base_sha_ref, base_sha_head, verified_head_repository, verified_repository_head_sha,
			verified_repository_pull_repository_id, verified_repository_pull_request_id)
		select p.repo, n, head, 'b' || n, 'main', 'open', issue, '', p.attribution_rule, 'feat: pull request ' || n, pulls.url,
			p.checked_at + shift, p.facts_at + shift, true, p.pull_repository_id,
			p.pull_repository_id * 1000000000 + n, 'main', head, p.verified_head_repository, head,
			p.verified_repository_pull_repository_id, p.verified_repository_pull_repository_id * 1000000000 + n
		from pulls cross join pull_request_heads p where p.repo = $3 and p.number = $2 order by n`,
		`insert into pull_request_window_facts (repo, number, head_sha, draft, unread_causes, updated_at,
			github_readiness_fence, github_readiness_invalidated_at)
		select f.repo, n, head, false, '{}', f.updated_at + shift,
			jsonb_set(f.github_readiness_fence, '{head}', to_jsonb(head), false), f.github_readiness_invalidated_at + shift
		from pulls cross join pull_request_window_facts f where f.repo = $3 and f.number = $2 order by n`,
		`insert into issue_external_links (issue_key, url, kind)
		select issue, url, 'url' from pulls order by n`,
		`insert into merge_window_events (repo, number, head, kind, source, source_id, event_at, recorded_at)
		select e.repo, p.n, p.head, 'check_run', 'github', p.run_id::text, e.event_at + shift, e.recorded_at + shift
		from pulls p cross join merge_window_events e where e.repo = $3 and e.number = $2 order by p.n`,
		`insert into pull_request_event_window_checks (repo, number, head_sha, settlement, failed_checks, updated_at)
		select c.repo, n, head,
			jsonb_set(jsonb_set(c.settlement, '{check_runs,0,id}', to_jsonb(run_id)), '{check_runs_by_app,0,id}', to_jsonb(run_id)),
			'{}', c.updated_at + shift
		from pulls cross join pull_request_event_window_checks c where c.repo = $3 and c.number = $2 order by n`,
		`update check_states_owed o set due_at = seeded.due_at + seeded.shift
		from (
			select distinct_marks.id, originals.due_at, distinct_marks.shift
			from (
				select m.id, p.shift, row_number() over (partition by m.issue_key order by m.id) as mark
				from pulls p join check_states_owed m on m.issue_key = p.issue
			) distinct_marks join (
				select due_at, row_number() over (order by id) as mark
				from check_states_owed where issue_key = 'ACME-' || $2
			) originals using (mark)
		) seeded where o.id = seeded.id`,
	} {
		s.h.Exec(verdictSeedInputs+statement, s.bulk, s.reference, repo, bulkRunIDs)
	}
	s.h.ReadGitHub(s.bulk...)
	if err := s.h.Store.SettleItemClaimMarks(t.Context(), ""); err != nil {
		t.Fatal(err)
	}

	var firstRead string
	if err := s.h.Store.Pool.QueryRow(t.Context(), `select records #>> '{runs,ci-ok,15368}'
		from pull_request_window_check_first_reads where repo = $1 and number = $2`, repo, s.reference).Scan(&firstRead); err != nil {
		t.Fatal(err)
	}
	readAt, err := time.Parse(time.RFC3339Nano, firstRead)
	if err != nil {
		t.Fatal(err)
	}
	readTimes := make([]string, 0, len(s.bulk))
	for _, n := range s.bulk {
		shift := time.Duration(n-s.reference) * time.Microsecond
		readTimes = append(readTimes, readAt.Add(shift).Format(time.RFC3339Nano))
		setVerdictApproval(s.h, n, fmt.Sprintf("%040x", n), s.approvedAt.Add(shift))
	}
	s.h.Exec(verdictSeedInputs+`insert into pull_request_window_check_first_reads
		(repo, number, head_sha, records, updated_at, required_check_started_at)
		select f.repo, p.n, head, jsonb_set(f.records, '{runs,ci-ok,15368}', to_jsonb(times.first_read)),
			f.updated_at + shift, f.required_check_started_at + shift
		from pulls p join unnest($1::int[], $5::text[]) times(n, first_read) using (n)
		cross join pull_request_window_check_first_reads f where f.repo = $3 and f.number = $2 order by p.n`, s.bulk, s.reference, repo, bulkRunIDs, readTimes)
}

type verdictSeedRows map[string]map[string]int

type verdictSeedRow map[string]any

func (s *verdictSeed) snapshot(t *testing.T, tables []string) verdictSeedRows {
	t.Helper()
	statements := make([]string, 0, len(tables))
	var out = make(verdictSeedRows, len(tables))
	for _, table := range tables {
		out[table] = make(map[string]int)
		statements = append(statements, fmt.Sprintf("select '%s', to_jsonb(r)::text from only %s r", strings.ReplaceAll(table, "'", "''"), table))
	}
	rows, err := s.h.Store.Pool.Query(t.Context(), strings.Join(statements, " union all "))
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var table, row string
		if err := rows.Scan(&table, &row); err != nil {
			t.Fatal(err)
		}
		out[table][row]++
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func (s *verdictSeed) requireEqual(t *testing.T, numbers []int) {
	after := s.snapshot(t, s.tables)
	checked := 0
	for _, table := range s.tables {
		if s.requireTable(t, table, s.before[table], after[table], numbers) {
			checked++
		}
	}
	if checked == 0 {
		t.Fatal("verdict seed: no pull-request tables changed; fixture equivalence UNKNOWN")
	}
	t.Logf("verdict seed: compared all columns in %d pull-request tables and counted rows in all %d catalog tables for %d set-based and %d intake pull requests", checked, len(s.tables), len(s.bulk), len(s.intake))
}

func (s *verdictSeed) requireReconciled(t *testing.T, numbers []int) {
	rows, err := s.h.Store.Pool.Query(t.Context(), `select number from pull_request_window_facts
		where repo = $1 and number = any($2::int[]) and github_readiness->>'head' = head_sha
			and github_readiness->>'base_ref' = 'main' and github_readiness->>'review' = 'APPROVED'
			and github_readiness->>'conflict' = 'MERGEABLE'
		order by number`, mergewindowtest.Repo, numbers)
	if err != nil {
		t.Fatal(err)
	}
	read, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(read, numbers) {
		t.Fatalf("verdict seed: reconciliation recorded GitHub's approval and mergeability at the current head for %d of %d pull requests", len(read), len(numbers))
	}
}

func (s *verdictSeed) requireTable(t *testing.T, table string, before, after map[string]int, numbers []int) bool {
	for row, count := range before {
		if after[row] < count {
			t.Fatalf("verdict seed: %s removed or changed a baseline row: %s", table, row)
		}
	}
	byPull := make(map[int][]verdictSeedRow)
	var intakeReference []verdictSeedRow
	var idColumn string
	switch table {
	case "public.check_states_owed", "public.merge_window_events":
		idColumn = "id"
	case "public.pull_request_event_window_checks":
		idColumn = "version"
	}
	seenIDs := make(map[int64]bool)
	added := 0
	for encoded, count := range after {
		count -= before[encoded]
		if count == 0 {
			continue
		}
		row := decodeVerdictSeedRow(t, encoded)
		var owner string
		switch table {
		case "public.check_state_pull_scope_owed", "public.check_states_owed", "public.issue_external_links":
			owner = strings.TrimPrefix(fmt.Sprint(row["issue_key"]), "ACME-")
		case "public.pull_request_heads", "public.pull_request_items", "public.pull_request_item_heads",
			"public.pull_request_window_facts", "public.merge_window_events",
			"public.pull_request_event_window_checks", "public.pull_request_window_check_first_reads", "public.pull_request_reviews":
			owner = fmt.Sprint(row["number"])
		default:
			t.Fatalf("verdict seed: new row in unaccounted catalog table %s: %s", table, encoded)
		}
		n, err := strconv.Atoi(owner)
		if err != nil || !slices.Contains(numbers, n) {
			t.Fatalf("verdict seed: %s row has no fixture pull request: %s", table, encoded)
		}
		if idColumn != "" {
			checkVerdictGeneratedID(t, table, idColumn, row[idColumn], count, seenIDs)
			delete(row, idColumn)
		}
		if n == s.reference {
			reference := decodeVerdictSeedRow(t, encoded)
			delete(reference, idColumn)
			intakeReference = append(intakeReference, slices.Repeat([]verdictSeedRow{reference}, count)...)
		}
		byPull[n] = append(byPull[n], slices.Repeat([]verdictSeedRow{row}, count)...)
		added += count
	}
	if added == 0 {
		return false
	}
	wantPerPull := len(byPull[s.reference])
	if wantPerPull == 0 || added != wantPerPull*len(numbers) {
		t.Fatalf("verdict seed: %s added %d rows, want %d per pull request from intake #%d across %d pulls", table, added, wantPerPull, s.reference, len(numbers))
	}
	var referenceShift time.Duration
	wantSeeded := s.shape(t, table, s.reference, &referenceShift, byPull[s.reference])
	wantIntake := s.shape(t, table, s.reference, nil, intakeReference)
	for _, n := range numbers {
		if len(byPull[n]) != wantPerPull {
			t.Fatalf("verdict seed: %s pull request #%d has %d rows, want %d from intake #%d", table, n, len(byPull[n]), wantPerPull, s.reference)
		}
		if n == s.reference {
			continue
		}
		want := wantSeeded
		offset := time.Duration(n-s.reference) * time.Microsecond
		shift := &offset
		if s.intake[n] {
			want = wantIntake
			shift = nil
		}
		got := s.shape(t, table, n, shift, byPull[n])
		if !slices.Equal(got, want) {
			t.Fatalf("verdict seed: %s pull request #%d differs from intake #%d\ngot  %s\nwant %s", table, n, s.reference, got, want)
		}
	}
	return true
}

func decodeVerdictSeedRow(t *testing.T, encoded string) verdictSeedRow {
	t.Helper()
	decoder := json.NewDecoder(strings.NewReader(encoded))
	decoder.UseNumber()
	var row verdictSeedRow
	if err := decoder.Decode(&row); err != nil {
		t.Fatal(err)
	}
	return row
}

func checkVerdictGeneratedID(t *testing.T, table, field string, value any, count int, seen map[int64]bool) {
	t.Helper()
	id, err := strconv.ParseInt(fmt.Sprint(value), 10, 64)
	if err != nil || id <= 0 || count != 1 || seen[id] {
		t.Fatalf("verdict seed: %s has invalid or repeated %s %v", table, field, value)
	}
	seen[id] = true
}

func (s *verdictSeed) shape(t *testing.T, table string, number int, shift *time.Duration, rows []verdictSeedRow) []string {
	t.Helper()
	out := make([]string, 0, len(rows))
	head := fmt.Sprintf("%040x", number)
	url := fmt.Sprintf("https://github.com/%s/pull/%d", mergewindowtest.Repo, number)
	n := strconv.Itoa(number)
	for _, row := range rows {
		match := func(fields map[string]any, key string, want any) {
			t.Helper()
			if fields[key] != want {
				t.Fatalf("verdict seed: %s pull request #%d: %s = %v, want %v", table, number, key, fields[key], want)
			}
			delete(fields, key)
		}
		readTime := func(fields map[string]any, key string) {
			t.Helper()
			if _, err := time.Parse(time.RFC3339Nano, fmt.Sprint(fields[key])); err != nil {
				t.Fatalf("verdict seed: %s pull request #%d: %s has no timestamp: %v", table, number, key, fields[key])
			}
			fields[key] = true
		}
		moveTime := func(fields map[string]any, key string) {
			t.Helper()
			at, err := time.Parse(time.RFC3339Nano, fmt.Sprint(fields[key]))
			if err != nil {
				t.Fatalf("verdict seed: %s pull request #%d: %s has no timestamp: %v", table, number, key, fields[key])
			}
			if shift == nil {
				fields[key] = true
				return
			}
			fields[key] = at.Add(-*shift).UTC().Format(time.RFC3339Nano)
		}
		matchClaims := func() {
			t.Helper()
			if keys, _ := row["item_claim_issue_keys"].([]any); !slices.Equal(keys, []any{"ACME-" + n}) {
				t.Fatalf("verdict seed: %s pull request #%d is claimed by %v, want its linked issue alone", table, number, row["item_claim_issue_keys"])
			}
			delete(row, "item_claim_issue_keys")
		}
		if row["number"] != nil {
			match(row, "number", json.Number(n))
			match(row, "repo", mergewindowtest.Repo)
		}
		switch table {
		case "public.pull_request_heads":
			match(row, "head_sha", head)
			match(row, "base_sha_head", head)
			match(row, "verified_repository_head_sha", head)
			match(row, "head_ref", "b"+n)
			match(row, "issue_key", "ACME-"+n)
			match(row, "url", url)
			match(row, "title", "feat: pull request "+n)
			match(row, "pull_request_id", json.Number(strconv.FormatInt(mergewindowtest.PullRequestID(number), 10)))
			match(row, "verified_repository_pull_request_id", json.Number(strconv.FormatInt(mergewindowtest.PullRequestID(number), 10)))
			matchClaims()
			moveTime(row, "checked_at")
			moveTime(row, "facts_at")
		case "public.pull_request_items":
			matchClaims()
			readTime(row, "first_unread_at")
		case "public.pull_request_item_heads":
			match(row, "head_sha", head)
			match(row, "head_ref", "b"+n)
		case "public.issue_external_links":
			match(row, "issue_key", "ACME-"+n)
			match(row, "url", url)
		case "public.check_state_pull_scope_owed":
			match(row, "issue_key", "ACME-"+n)
			if id, err := strconv.ParseUint(fmt.Sprint(row["generation"]), 10, 64); err != nil || id == 0 {
				t.Fatalf("verdict seed: %s pull request #%d has invalid transaction ID %v", table, number, row["generation"])
			}
			delete(row, "generation")
		case "public.check_states_owed":
			match(row, "issue_key", "ACME-"+n)
			moveTime(row, "due_at")
		case "public.pull_request_window_facts":
			match(row, "head_sha", head)
			readTime(row, "updated_at")
			moveTime(row, "github_readiness_invalidated_at")
			fence, _ := row["github_readiness_fence"].(map[string]any)
			match(fence, "head", head)
			readiness, _ := row["github_readiness"].(map[string]any)
			match(readiness, "head", head)
			readTime(readiness, "read_at")
			rules, _ := readiness["rules"].(map[string]any)
			readTime(rules, "read_at")
			headChecks, _ := readiness["head_checks"].(map[string]any)
			match(headChecks, "commit", head)
			contexts, _ := headChecks["contexts"].([]any)
			if len(contexts) != 1 {
				t.Fatalf("verdict seed: %s pull request #%d has %d head check contexts, want one ci-ok run", table, number, len(contexts))
			}
			run, _ := contexts[0].(map[string]any)
			match(run, "run", json.Number(strconv.FormatInt(s.runIDs[number], 10)))
			mergeChecks, _ := readiness["merge_checks"].(map[string]any)
			if commit, _ := mergeChecks["commit"].(string); commit == "" {
				t.Fatalf("verdict seed: %s pull request #%d has no merge checks commit: %v", table, number, readiness["merge_checks"])
			}
			delete(mergeChecks, "commit")
		case "public.merge_window_events":
			match(row, "head", head)
			match(row, "source_id", strconv.FormatInt(s.runIDs[number], 10))
			moveTime(row, "event_at")
			moveTime(row, "recorded_at")
		case "public.pull_request_event_window_checks":
			match(row, "head_sha", head)
			moveTime(row, "updated_at")
			for _, key := range []string{"check_runs", "check_runs_by_app"} {
				settlement, _ := row["settlement"].(map[string]any)
				runs, _ := settlement[key].([]any)
				if len(runs) != 1 {
					t.Fatalf("verdict seed: %s pull request #%d has %d %s, want one ci-ok run", table, number, len(runs), key)
				}
				run, _ := runs[0].(map[string]any)
				match(run, "id", json.Number(strconv.FormatInt(s.runIDs[number], 10)))
			}
		case "public.pull_request_window_check_first_reads":
			match(row, "head_sha", head)
			moveTime(row, "updated_at")
			moveTime(row, "required_check_started_at")
			records, _ := row["records"].(map[string]any)
			runs, _ := records["runs"].(map[string]any)
			ciOK, _ := runs["ci-ok"].(map[string]any)
			moveTime(ciOK, "15368")
		case "public.pull_request_reviews":
			match(row, "commit_sha", head)
			match(row, "review_id", json.Number(n))
			moveTime(row, "submitted_at")
		}
		encoded, err := json.Marshal(row)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, string(encoded))
	}
	slices.Sort(out)
	return out
}
