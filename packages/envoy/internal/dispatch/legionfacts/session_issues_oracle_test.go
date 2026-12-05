package legionfacts

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
)

// baseCommit is the commit of cybermonklabs/legion whose statements this package's oracle tests
// freeze: main at fa1a7917, the base of dispatch://INFRA-7958, which bounds the slow reads of a
// Legion facts pass.
const baseCommit = "fa1a7917"

// baseSessionIssuesStatement is sessionIssues' statement at fa1a7917 of cybermonklabs/legion
// (legionfacts/feeds.go), frozen verbatim: the oracle a rewrite of the read answers the same
// issues and filings as, and the control TestEachGrowingTableReadOfAPassStaysWithinItsBound holds
// its bound check to failing. It reads every event of every session of the page once, in the
// materialized `written` CTE, for both the issues the retitled sessions worked and the sessions'
// filings.
const baseSessionIssuesStatement = `
		with written as materialized (
			select event.id, event.type, event.issue_key, event.actor ->> 'id' as session
			from events event
			where event.actor ->> 'id' = any($1::text[])
			  and event.actor ->> 'kind' = 'session'
			  and event.issue_key is not null
		)
		select false as filed, issue.project_key, issue.key, '' as session, '' as role, '' as filer, 0::bigint as id
		from written
		join issues issue on issue.key = written.issue_key
		join issue_facts fact on fact.project_key = issue.project_key and fact.issue_key = issue.key
		where written.session = any($3::text[])
		union
		select false, issue.project_key, issue.key, '', '', '', 0
		from issues issue
		where issue.key = any($2::text[])
		union all
		select true, coalesce(filing.project_key, ''), written.issue_key, written.session,
		       coalesce(filing.filer_role, ''), coalesce(filing.filer_issue, ''), written.id
		from written
		left join issue_filings filing on filing.issue_key = written.issue_key
		where written.type = 'issue.created'
		order by filed, key, id
	`

// baseSessionIssues is sessionIssues at fa1a7917 of cybermonklabs/legion, its Go and its
// statement (baseSessionIssuesStatement) both frozen: the issues the page's titles name, the guard
// that reads nothing where no session and no named issue stands, and the loop that splits the
// statement's rows into the worked issues and the filings, in the order the statement answers
// them.
func baseSessionIssues(ctx context.Context, q Querier, sessions, retitled, titles []string) ([]touch, []sessionFiling, error) {
	named := make([]string, 0, len(titles))
	for _, title := range titles {
		if worked, worker := legion.WorkerTitle(title); worker {
			named = append(named, worked.Issue)
		}
	}
	if len(sessions) == 0 && len(named) == 0 {
		return nil, nil, nil
	}
	rows, err := q.Query(ctx, baseSessionIssuesStatement, sessions, named, retitled)
	if err != nil {
		return nil, nil, fmt.Errorf("read the issues %d sessions can have moved: %w", len(sessions), err)
	}
	worked := []touch{}
	var filed []sessionFiling
	var isFiling bool
	var touched touch
	var one sessionFiling
	if _, err := pgx.ForEachRow(rows, []any{&isFiling, &touched.project, &touched.issue, &one.session, &one.role, &one.filer, new(int64)}, func() error {
		if !isFiling {
			worked = append(worked, touched)
			return nil
		}
		one.project, one.issue = touched.project, touched.issue
		filed = append(filed, one)
		return nil
	}); err != nil {
		return nil, nil, fmt.Errorf("read the issues %d sessions can have moved: %w", len(sessions), err)
	}
	return worked, filed, nil
}

// sessionActorJSON is the actor of an event a session wrote under title, or under no title where
// title is "", as Dispatch stores it.
func sessionActorJSON(id, title string) string {
	if title == "" {
		return fmt.Sprintf(`{"kind":"session","id":%q}`, id)
	}
	return fmt.Sprintf(`{"kind":"session","id":%q,"origin":{"session_title":%q}}`, id, title)
}

// TestSessionIssuesAnswersTheBasesIssuesAndFilings (R2, the same filings): sessionIssues answers
// the worked issues and the filings, each list in its order, that the base's read
// (baseSessionIssues, fa1a7917) answers over one page's sessions, retitled sessions and titles:
//
//   - a retitled session that wrote on issues with a stored row (one of another project among
//     them) and without one, on its project with no issue, and filed an issue that holds an
//     issue_filings row;
//   - a session not retitled that wrote 500 events, among them old filings with an issue_filings
//     row and without one, one of an issue of another project;
//   - the daemon's session, which carries no title, wrote on issues with stored rows and filed an
//     issue;
//   - titles that name a stored issue, an issue with a stored row the retitled session also
//     worked, a key no issue holds, a controller and no Legion session;
//   - a retitled session with no event at all.
//
// A person's events, a filing by a person and the events of a session the page does not name
// stand beside them and are answered by neither. The base's answer is held to the issues and
// filings the fixture states first, so the comparison runs over every case above.
func TestSessionIssuesAnswersTheBasesIssuesAndFilings(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := factsDatabase(t)
	at := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	exec := func(what, statement string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}

	const (
		retitledSession = "s-retitled"
		busySession     = "s-busy"
		silentSession   = "s-silent"
		absentSession   = "s-not-on-the-page"
		busyEvents      = 500
	)
	daemonSession := ciphertoken.LegionDaemonSessionPrefix + "LEG"
	person := `{"kind":"user","id":"alice"}`
	retitledActor := sessionActorJSON(retitledSession, "Legion implementer · LEG-1")
	busyActor := sessionActorJSON(busySession, "Legion reviewer · LEG-3")
	daemonActor := sessionActorJSON(daemonSession, "")
	absentActor := sessionActorJSON(absentSession, "Legion tester · LEG-2")

	exec("write the projects", `
		insert into projects (key, name, default_assignee) values ('LEG', 'LEG', 'alice'), ('OTH', 'OTH', 'alice')`)
	exec("write the issues", `
		insert into issues (key, project_key, number, title, status, rank, created_by, created_at)
		select key, split_part(key, '-', 1), split_part(key, '-', 2)::int, 'Issue ' || key, 'in_progress',
			lpad(split_part(key, '-', 2), 8, '0'), $2::jsonb, $1::timestamptz
		from unnest(array['LEG-1', 'LEG-2', 'LEG-3', 'LEG-4', 'LEG-5', 'LEG-6', 'LEG-7', 'LEG-8', 'LEG-9',
			'OTH-1', 'OTH-2']) as key`, at, person)
	exec("write the stored rows", `
		insert into issue_facts (project_key, issue_key, opened_at)
		select split_part(key, '-', 1), key, $1::timestamptz
		from unnest(array['LEG-1', 'LEG-3', 'LEG-7', 'OTH-1']) as key`, at)
	exec("write the stored filings", `
		insert into issue_filings (issue_key, project_key, filed_at, filer_role, filer_issue, class) values
			('LEG-4', 'LEG', $1, 'implementer', 'LEG-1', 'in_tree_later'),
			('LEG-5', 'LEG', $1, 'reviewer', 'LEG-3', 'out_of_tree')`, at)

	// Each event takes its issue's next seq, or its project's for an event on no issue.
	event := func(issue, actor, kind string, when time.Time) {
		t.Helper()
		if issue == "" {
			exec("write an event on LEG", `
				insert into events (project_key, seq, type, actor, payload, notify, created_at)
				values ('LEG', (select coalesce(max(seq), 0) + 1 from events where project_key = 'LEG'),
				        $1, $2::jsonb, '{}'::jsonb, false, $3)`, kind, actor, when)
			return
		}
		exec("write an event of "+issue, `
			insert into events (issue_key, seq, type, actor, payload, notify, created_at)
			values ($1, (select coalesce(max(seq), 0) + 1 from events where issue_key = $1),
			        $2, $3::jsonb, '{"status":"triage"}'::jsonb, false, $4)`, issue, kind, actor, when)
	}
	minute := func(n int) time.Time { return at.Add(time.Duration(n) * time.Minute) }

	// The filings, each the first event of its issue.
	event("LEG-4", retitledActor, "issue.created", minute(1))
	event("LEG-5", busyActor, "issue.created", minute(2))
	event("LEG-6", busyActor, "issue.created", minute(3))
	event("OTH-2", busyActor, "issue.created", minute(4))
	event("LEG-8", daemonActor, "issue.created", minute(5))
	event("LEG-9", person, "issue.created", minute(6))
	event("LEG-2", absentActor, "issue.created", minute(7))

	// The retitled session's work: two issues with a stored row, one of them another project's, two
	// without, and its project, which is no issue.
	for index, issue := range []string{"LEG-1", "LEG-1", "LEG-2", "LEG-2", "OTH-1", "LEG-9"} {
		event(issue, retitledActor, "comment.created", minute(10+index))
	}
	event("", retitledActor, "comment.created", minute(20))
	// The daemon's session, on two issues with a stored row; a person, and a session the page does
	// not name, on issues of every kind.
	event("LEG-1", daemonActor, "comment.created", minute(21))
	event("LEG-3", daemonActor, "comment.created", minute(22))
	event("LEG-2", person, "comment.created", minute(23))
	event("LEG-3", absentActor, "comment.created", minute(24))
	event("LEG-7", absentActor, "comment.created", minute(25))

	// The busy session's other events, on issues with a stored row and without, to its 500.
	var written int
	if err := pool.QueryRow(ctx, `select count(*) from events where actor ->> 'id' = $1`, busySession).Scan(&written); err != nil {
		t.Fatalf("count the busy session's filings: %v", err)
	}
	exec("write the busy session's comments", `
		insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		select issue, coalesce((select max(seq) from events where issue_key = issue), 0)
			+ row_number() over (partition by issue order by g), 'comment.created', $1::jsonb, '{}'::jsonb, false,
			$2::timestamptz + g * interval '1 second'
		from generate_series(1, $3::int) as g,
			lateral (select (array['LEG-1', 'LEG-2', 'LEG-3', 'OTH-2'])[1 + g % 4] as issue) chosen`,
		busyActor, minute(30), busyEvents-written)
	if err := pool.QueryRow(ctx, `select count(*) from events where actor ->> 'id' = $1`, busySession).Scan(&written); err != nil {
		t.Fatalf("count the busy session's events: %v", err)
	}
	if written != busyEvents {
		t.Fatalf("the busy session wrote %d events, want %d", written, busyEvents)
	}

	sessions := []string{daemonSession, busySession, retitledSession, silentSession}
	retitled := []string{retitledSession, silentSession}
	titles := []string{
		"Legion architect · LEG-7",
		"Legion controller · LEG",
		"Legion implementer · LEG-1",
		"Legion tester · LEG-404",
		"A person's own session",
	}
	slices.Sort(sessions)

	wantWorked, wantFiled, err := baseSessionIssues(ctx, pool, sessions, retitled, titles)
	if err != nil {
		t.Fatalf("the base's read (%s): %v", baseCommit, err)
	}
	keys := func(worked []touch) []string {
		found := []string{}
		for _, one := range worked {
			found = append(found, one.issue)
		}
		return found
	}
	filedKeys := func(filed []sessionFiling) []string {
		found := []string{}
		for _, one := range filed {
			found = append(found, one.issue+"/"+one.session+"/"+one.project)
		}
		return found
	}
	if got, want := keys(wantWorked), []string{"LEG-1", "LEG-7", "OTH-1"}; !slices.Equal(got, want) {
		t.Fatalf("the base's read answers the worked issues %v, and the fixture states %v: it covers no case it claims", got, want)
	}
	if got, want := filedKeys(wantFiled), []string{
		"LEG-4/" + retitledSession + "/LEG",
		"LEG-5/" + busySession + "/LEG",
		"LEG-6/" + busySession + "/",
		"LEG-8/" + daemonSession + "/",
		"OTH-2/" + busySession + "/",
	}; !slices.Equal(got, want) {
		t.Fatalf("the base's read answers the filings %v, and the fixture states %v: it covers no case it claims", got, want)
	}

	gotWorked, gotFiled, err := sessionIssues(ctx, pool, sessions, retitled, titles)
	if err != nil {
		t.Fatalf("sessionIssues: %v", err)
	}
	if !slices.Equal(gotWorked, wantWorked) {
		t.Errorf("sessionIssues answers the worked issues\n  %+v\nand the base's read (%s) answers\n  %+v", gotWorked, baseCommit, wantWorked)
	}
	if !slices.Equal(gotFiled, wantFiled) {
		t.Errorf("sessionIssues answers the filings\n  %+v\nand the base's read (%s) answers\n  %+v", gotFiled, baseCommit, wantFiled)
	}
	t.Logf("over %d sessions (%d retitled) and %d titles both reads answer the worked issues %v and the filings %v",
		len(sessions), len(retitled), len(titles), keys(gotWorked), filedKeys(gotFiled))
}
