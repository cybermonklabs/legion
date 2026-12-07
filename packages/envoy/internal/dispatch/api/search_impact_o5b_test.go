package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// impactO5bVariants is each O5b change alone, then all four together: the sets every equality
// test compares with O5's answer, which no change gives.
var impactO5bVariants = []o5bChanges{o5bCount, o5bAuthor, o5bBatch, o5bFilter, o5bAll}

// impactO5bBuild builds O5's objects and then O5b's, as `seedspeed-impact build` does.
func impactO5bBuild(t *testing.T, db *store.Store) store.ImpactO5bBuildReport {
	t.Helper()
	conn, err := db.Pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	report, err := store.BuildImpactO5bPostings(t.Context(), conn.Conn())
	if err != nil {
		t.Fatal(err)
	}
	return report
}

// impactO5bServer is a server on db whose searches run the O5 prototype, with no O5b change on
// until a test sets one.
func impactO5bServer(t *testing.T, db *store.Store) *server {
	t.Helper()
	_, _, _, served := newRegisteredTestServer(t, testServerOptions{store: db, impactSearch: true})
	return served
}

// impactO5bAnswerOf is what the equality tests compare of an answer: the page's rows in order,
// total and reachable as the statement answers them, and total_capped as the route answers it.
type impactO5bAnswerOf struct {
	rows             []string
	total, reachable int
	capped           bool
}

func impactO5bEqual(a, b impactO5bAnswerOf) bool {
	return slices.Equal(a.rows, b.rows) && a.total == b.total && a.reachable == b.reachable && a.capped == b.capped
}

// impactO5bAnswer runs the search of the present that served runs for p (runImpactSearch) with
// changes on.
func impactO5bAnswer(t *testing.T, served *server, changes o5bChanges, p searchParameters) impactO5bAnswerOf {
	t.Helper()
	kept := served.o5b
	served.o5b.changes = changes
	defer func() { served.o5b = kept }()
	response, err := served.runImpactSearch(t.Context(), p, SearchStatementBound, nil)
	if err != nil {
		t.Fatalf("%q with %s: %v", p.text, changes, err)
	}
	answer := impactO5bAnswerOf{rows: searchRowsOf(response), total: *response.Total, reachable: *response.Reachable}
	p.countAnswer(&response)
	answer.capped = response.TotalCapped
	return answer
}

// impactO5bSameAnswers checks that every variant answers p's first two pages as O5 does, and
// answers O5's first page.
func impactO5bSameAnswers(t *testing.T, served *server, p searchParameters) impactO5bAnswerOf {
	t.Helper()
	var first impactO5bAnswerOf
	for _, offset := range []int{0, 50} {
		p.offset = offset
		want := impactO5bAnswer(t, served, 0, p)
		if offset == 0 {
			first = want
		}
		for _, changes := range impactO5bVariants {
			if got := impactO5bAnswer(t, served, changes, p); !impactO5bEqual(got, want) {
				t.Fatalf("%q offset %d with %s answered %+v, want O5's %+v", p.text, offset, changes, got, want)
			}
		}
	}
	return first
}

// impactO5bStatement is one statement a selection sent, with its arguments as sent.
type impactO5bStatement struct {
	sql  string
	args []any
}

// impactO5bLog passes every statement to its transaction and keeps it, its string-slice
// arguments copied, since O5's walk reuses its id slice between batches.
type impactO5bLog struct {
	pgx.Tx
	statements []impactO5bStatement
}

func (l *impactO5bLog) note(sql string, args []any) {
	kept := make([]any, len(args))
	for i, arg := range args {
		if values, ok := arg.([]string); ok {
			arg = slices.Clone(values)
		}
		kept[i] = arg
	}
	l.statements = append(l.statements, impactO5bStatement{sql: sql, args: kept})
}

func (l *impactO5bLog) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	l.note(sql, args)
	return l.Tx.Query(ctx, sql, args...)
}

func (l *impactO5bLog) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	l.note(sql, args)
	return l.Tx.QueryRow(ctx, sql, args...)
}

func (l *impactO5bLog) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	l.note(sql, args)
	return l.Tx.Exec(ctx, sql, args...)
}

// count is how many statements opened with mark.
func (l *impactO5bLog) count(mark string) int {
	n := 0
	for _, statement := range l.statements {
		if strings.HasPrefix(statement.sql, mark) {
			n++
		}
	}
	return n
}

// impactO5bSelectBy runs selectFrom on p's read in a transaction of its own at one snapshot, as
// runImpactSearch reads, and answers its selection with every statement the read and the
// selection sent.
func impactO5bSelectBy(t *testing.T, db *store.Store, p searchParameters, selectFrom func(impactRead, pgx.Tx) (impactSelection, error)) (impactSelection, *impactO5bLog) {
	t.Helper()
	tx, err := db.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
	if _, err := tx.Exec(t.Context(), impactSnapshotSQL); err != nil {
		t.Fatal(err)
	}
	log := &impactO5bLog{Tx: tx}
	r, err := newImpactRead(t.Context(), log, p)
	if err != nil {
		t.Fatal(err)
	}
	selection, err := selectFrom(r, log)
	if err != nil {
		t.Fatal(err)
	}
	return selection, log
}

// impactO5bSelect is the selection runImpactSearch runs with changes on.
func impactO5bSelect(t *testing.T, db *store.Store, p searchParameters, changes o5bChanges) (impactSelection, *impactO5bLog) {
	t.Helper()
	return impactO5bSelectBy(t, db, p, func(r impactRead, tx pgx.Tx) (impactSelection, error) {
		r.changes = changes
		return r.selectImpactCandidates(t.Context(), tx)
	})
}

// O5's threshold and tie fixtures (TestImpactThresholdMatchesExhaustiveAndKeepsTies): the batch
// change's walks equal O5's walks, the balanced winner an unsafe stop misses and the newer tied
// rows included, and every change answers each query as O5 does.
func TestImpactO5bThresholdAndTiesKeepO5sAnswer(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	seedSearchItemsParent(t, db)
	impactExec(t, db, `insert into messages (id,issue_key,author,body)
	  select ('00000000-0000-4000-8000-' || lpad(n::text,12,'0'))::uuid, 'SRCH-1', $1::jsonb,
	    case when n <= 300 then repeat('aurora ',25) || 'tidewater'
	         when n <= 600 then 'aurora ' || repeat('tidewater ',25)
	         else repeat('aurora tidewater ',8) end
	  from generate_series(1,601) n`, searchItemsAuthorJSON)
	searchItemsCommit(t, db, "add a newer owner", []searchItemsStatement{insertSearchIssue("SRCH-2", 2, "New owner")})
	impactExec(t, db, `update issues set updated_at = case key when 'SRCH-1' then '2026-01-01'::timestamptz else '2026-02-01'::timestamptz end where key in ('SRCH-1','SRCH-2')`)
	impactExec(t, db, `insert into messages (id,issue_key,author,body)
	  select ('00000000-0000-4000-8001-' || lpad(n::text,12,'0'))::uuid,
	    case when n<=200 then 'SRCH-1' else 'SRCH-2' end,$1::jsonb,'quillon'
	  from generate_series(1,300) n`, searchItemsAuthorJSON)
	impactRefill(t, db)
	impactO5bBuild(t, db)
	for _, query := range []string{"aurora tidewater", "quillon"} {
		impactReadFor(t, db, impactParameters(query), func(r impactRead, tx pgx.Tx) {
			want, err := r.walk(t.Context(), tx, "SRCH", "message")
			if err != nil {
				t.Fatal(err)
			}
			got, err := r.o5bWalks(t.Context(), tx, []string{"SRCH"})
			if err != nil {
				t.Fatal(err)
			}
			impactSameCandidates(t, got, want)
		})
	}
	served := impactO5bServer(t, db)
	for _, query := range []string{"aurora tidewater", "aurora", "tidewater", "quillon"} {
		if first := impactO5bSameAnswers(t, served, impactParameters(query)); first.total == 0 || len(first.rows) == 0 {
			t.Fatalf("%q answered nothing: %+v", query, first)
		}
	}
}

// O5's 5000-to-5001 fixture (TestImpactPathSwitchAt5000And5001KeepsExactOrder), whose
// synthetic postings make a reversed sum change the top row: the batch change's walk equals O5's,
// and every change answers as O5 does on both sides of the path switch, which a hidden row makes.
func TestImpactO5bPathSwitchAt5000And5001KeepsO5sAnswer(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	seedSearchItemsParent(t, db)
	searchItemsCommit(t, db, "add a more recent competing owner", []searchItemsStatement{insertSearchIssue("SRCH-2", 2, "Newer owner")})
	impactExec(t, db, `update issues set updated_at=case key when 'SRCH-1' then '2026-01-01'::timestamptz else '2026-02-01'::timestamptz end where key in ('SRCH-1','SRCH-2')`)
	impactExec(t, db, `insert into messages (id,issue_key,author,body)
	  select ('00000000-0000-4000-8002-' || lpad(n::text,12,'0'))::uuid,
	    case when n=2 then 'SRCH-2' else 'SRCH-1' end,$1::jsonb,'alpha beta gamma'
	  from generate_series(1,5000) n`, searchItemsAuthorJSON)
	impactRefill(t, db)
	impactO5bBuild(t, db)
	impactExec(t, db, `update o5_impact_postings set impact =
	  case right(item,12)::int when 1 then case lexeme when 'alpha' then 1::float8 else 0.1::float8 end
	    when 2 then case lexeme when 'alpha' then 1.2::float8 else 0::float8 end
	    else right(item,12)::int * 0.000001::float8 end where kind='message'`)
	p := impactParameters("alpha beta gamma")
	impactReadFor(t, db, p, func(r impactRead, tx pgx.Tx) {
		want, err := r.walk(t.Context(), tx, "SRCH", "message")
		if err != nil {
			t.Fatal(err)
		}
		got, err := r.o5bWalks(t.Context(), tx, []string{"SRCH"})
		if err != nil {
			t.Fatal(err)
		}
		impactSameCandidates(t, got, want)
	})
	served := impactO5bServer(t, db)
	before := impactO5bSameAnswers(t, served, p)
	if before.total != 5000 || len(before.rows) == 0 || before.rows[0] != "message 00000000-0000-4000-8002-000000000001" {
		t.Fatalf("at the cutover O5 answered %+v", before)
	}
	// The hidden row moves O5 from its GIN branch to the posting walk and the count change from
	// O5's count to its own walk; the trigger writes the row into no posting list.
	id := "00000000-0000-4000-8002-000000005001"
	searchItemsCommit(t, db, "add the path-only hidden row", []searchItemsStatement{insertSearchMessage(id, "alpha beta gamma")})
	if err := pgx.BeginFunc(t.Context(), db.Pool, func(tx pgx.Tx) error { return reserveSearchItemNode(t.Context(), tx, "message", id) }); err != nil {
		t.Fatal(err)
	}
	impactRefill(t, db)
	if after := impactO5bSameAnswers(t, served, p); !impactO5bEqual(after, before) {
		t.Fatalf("past the cutover the answer is %+v, want the one at it, %+v", after, before)
	}
	for _, changes := range []o5bChanges{0, o5bAll} {
		selection, log := impactO5bSelect(t, db, p, changes)
		if selection.path != "postings" || selection.rarest != 5001 || selection.total != 5000 {
			t.Fatalf("with %s past the cutover: path=%s rarest=%d total=%d", changes, selection.path, selection.rarest, selection.total)
		}
		if changes == o5bAll && (log.count(o5bMarkCount) == 0 || log.count(impactMarkCount) != 0) {
			t.Fatalf("the count change did not walk the postings past the cutover: %d o5b counts, %d O5 counts",
				log.count(o5bMarkCount), log.count(impactMarkCount))
		}
	}
}

// O5's hidden crowd and author-only rows (TestImpactLiveVisibilityAuthorGINAndHiddenCrowd): a row
// reserved before the build and 400 reserved after it. Every change answers the reader, the
// author and a reader of no project as O5 does.
func TestImpactO5bHiddenCrowdAndAuthorRowsKeepO5sAnswer(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	seedSearchItemsParent(t, db)
	impactExec(t, db, `insert into messages (id,issue_key,author,body)
	  select ('00000000-0000-4000-8003-'||lpad(n::text,12,'0'))::uuid,'SRCH-1',$1::jsonb,
	    case when n<=400 then repeat('astrolabe ',20) else 'astrolabe' end
	  from generate_series(1,520) n`, searchItemsAuthorJSON)
	privateID := "00000000-0000-4000-8003-000000000521"
	searchItemsCommit(t, db, "add a pre-build author-only item", []searchItemsStatement{insertSearchMessage(privateID, strings.Repeat("astrolabe ", 30))})
	if err := pgx.BeginFunc(t.Context(), db.Pool, func(tx pgx.Tx) error { return reserveSearchItemNode(t.Context(), tx, "message", privateID) }); err != nil {
		t.Fatal(err)
	}
	impactRefill(t, db)
	impactO5bBuild(t, db)
	if err := pgx.BeginFunc(t.Context(), db.Pool, func(tx pgx.Tx) error {
		for n := 1; n <= 400; n++ {
			if err := reserveSearchItemNode(t.Context(), tx, "message", fmt.Sprintf("00000000-0000-4000-8003-%012d", n)); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	served := impactO5bServer(t, db)
	p := impactParameters("astrolabe")
	if reader := impactO5bSameAnswers(t, served, p); reader.total != 120 || slices.Contains(reader.rows, "message "+privateID) {
		t.Fatalf("the reader's answer holds hidden rows: %+v", reader)
	}
	p.who = searchItemsAuthor
	if author := impactO5bSameAnswers(t, served, p); author.total != 521 || len(author.rows) == 0 || author.rows[0] != "message "+privateID {
		t.Fatalf("the author's answer lacks the author-only rows: %+v", author)
	}
	p.viewer = model.Viewer{}
	if none := impactO5bSameAnswers(t, served, p); none.total != 0 || len(none.rows) != 0 {
		t.Fatalf("a reader of no project was answered %+v", none)
	}
}

// O5's phrase, -word and capped-count fixtures (TestImpactPhraseAndMinusAreFilteredBeforeThresholdDepth,
// TestImpactVisibleCountsStopAt10001): every change answers as O5 does, the count change's walk
// counts what O5's count counts, and the batch change's phrase walk equals O5's.
func TestImpactO5bPhraseMinusAndCapsKeepO5sAnswer(t *testing.T) {
	t.Parallel()
	phrase := storetest.Open(t)
	seedSearchItemsParent(t, phrase)
	impactExec(t, phrase, `insert into messages(id,issue_key,author,body)
	  select ('00000000-0000-4000-8006-'||lpad(n::text,12,'0'))::uuid,'SRCH-1',$1::jsonb,
	    case when n<=400 then repeat('silver ',25)||'distant '||repeat('compass ',25)
	         when n<=800 then repeat('silver compass ',25)||'forbidden'
	         else 'silver compass' end
	  from generate_series(1,920) n`, searchItemsAuthorJSON)
	impactRefill(t, phrase)
	impactO5bBuild(t, phrase)
	const query = `"silver compass" -forbidden`
	impactReadFor(t, phrase, impactParameters(query), func(r impactRead, tx pgx.Tx) {
		want, err := r.walk(t.Context(), tx, "SRCH", "message")
		if err != nil {
			t.Fatal(err)
		}
		got, err := r.o5bWalks(t.Context(), tx, []string{"SRCH"})
		if err != nil {
			t.Fatal(err)
		}
		impactSameCandidates(t, got, want)
	})
	served := impactO5bServer(t, phrase)
	for _, row := range []struct {
		query string
		total int
	}{{query, 120}, {"silver -forbidden", 520}, {"compass", 920}} {
		if answer := impactO5bSameAnswers(t, served, impactParameters(row.query)); answer.total != row.total {
			t.Fatalf("%q total=%d, want %d", row.query, answer.total, row.total)
		}
	}

	capped := storetest.Open(t)
	seedSearchItemsParent(t, capped)
	impactExec(t, capped, `insert into messages (id,issue_key,author,body,created_at)
	  select ('00000000-0000-4000-8004-'||lpad(n::text,12,'0'))::uuid,'SRCH-1',$1::jsonb,'pangolin',
	    '2026-01-01'::timestamptz + n*interval '1 second' from generate_series(1,10002) n`, searchItemsAuthorJSON)
	if err := pgx.BeginFunc(t.Context(), capped.Pool, func(tx pgx.Tx) error {
		for n := 1; n <= 2; n++ {
			if err := reserveSearchItemNode(t.Context(), tx, "message", fmt.Sprintf("00000000-0000-4000-8004-%012d", n)); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	impactRefill(t, capped)
	impactO5bBuild(t, capped)
	served = impactO5bServer(t, capped)
	p := impactParameters("pangolin")
	for _, row := range []struct {
		since, total int
		capped       bool
	}{{0, 10000, false}, {4, 9999, false}, {10003, 0, false}} {
		p.since = nil
		if row.since != 0 {
			since := time.Date(2026, 1, 1, 0, 0, row.since, 0, time.UTC)
			p.since = &since
		}
		if answer := impactO5bSameAnswers(t, served, p); answer.total != row.total || answer.capped != row.capped {
			t.Fatalf("since %d: %+v, want total %d", row.since, answer, row.total)
		}
	}
	p.since = nil
	p.who = searchItemsAuthor
	if answer := impactO5bSameAnswers(t, served, p); answer.total != 10001 || !answer.capped {
		t.Fatalf("the author's count is not capped: %+v", answer)
	}
	for _, who := range []model.Actor{searchItemsReader, searchItemsAuthor} {
		p.who = who
		want, _ := impactO5bSelect(t, capped, p, 0)
		got, log := impactO5bSelect(t, capped, p, o5bCount)
		if got.total != want.total || log.count(o5bMarkCount) == 0 || log.count(impactMarkCount) != 0 {
			t.Fatalf("%s: the count change counted %d with %d walk statements and %d O5 counts, want O5's %d",
				who.ID, got.total, log.count(o5bMarkCount), log.count(impactMarkCount), want.total)
		}
	}
}

// A narrow status or time filter (TestImpactSingleWordFiltersReachPastUnkeyedCrowds' fixture,
// with every kind holding the word): the filter change reads the filtered rows alone, and every
// change answers as O5 does, over one kind and over every kind.
func TestImpactO5bNarrowStatusAndTimeFiltersKeepO5sAnswer(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	seedSearchItemsParent(t, db)
	searchItemsCommit(t, db, "add the filtered owner", []searchItemsStatement{insertSearchIssue("SRCH-2", 2, "Filtered owner")})
	impactExec(t, db, `update issues set status=case key when 'SRCH-2' then 'done' else 'todo' end where key in ('SRCH-1','SRCH-2')`)
	impactExec(t, db, `insert into messages(id,issue_key,author,body,created_at)
	  select ('00000000-0000-4000-8007-'||lpad(n::text,12,'0'))::uuid,
	    case when n<=400 then 'SRCH-1' else 'SRCH-2' end,
	    case when n<=400 then '{"kind":"user","id":"alice"}'::jsonb else '{"kind":"user","id":"bob"}'::jsonb end,
	    case when n<=400 then repeat('quadrant ',25) else 'quadrant' end,
	    case when n<=400 then '2026-01-01'::timestamptz else '2026-02-01'::timestamptz end
	  from generate_series(1,520) n`)
	others := []searchItemsStatement{
		insertSearchComment("00000000-0000-4000-800b-000000000001", "quadrant quadrant"),
		insertSearchAsk("00000000-0000-4000-800b-000000000002", "quadrant"),
	}
	others = append(others, insertSearchDocument("00000000-0000-4000-800b-000000000003", "SRCH-2", "quadrant-notes", "notes.md", "quadrant notes")...)
	searchItemsCommit(t, db, "add the other kinds", others)
	impactRefill(t, db)
	impactO5bBuild(t, db)
	served := impactO5bServer(t, db)
	since := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	until := time.Date(2026, 1, 15, 0, 0, 0, 0, time.UTC)
	for _, row := range []struct {
		name string
		set  func(*searchParameters)
	}{
		{"status", func(p *searchParameters) { p.status = "done" }},
		{"updated_since", func(p *searchParameters) { p.since = &since }},
		{"until", func(p *searchParameters) { p.until = &until }},
		{"status and updated_since", func(p *searchParameters) { p.status, p.since = "done", &since }},
	} {
		for _, kinds := range []searchKinds{searchNoKind &^ (1 << searchMessageKind), 0} {
			p := impactParameters("quadrant")
			p.kinds = kinds
			row.set(&p)
			if answer := impactO5bSameAnswers(t, served, p); answer.total == 0 {
				t.Fatalf("%s over kinds %b answered nothing", row.name, kinds)
			}
			selection, log := impactO5bSelect(t, db, p, o5bFilter)
			if selection.path != "filter" || log.count(o5bMarkFilterBest) != 1 || log.count(impactMarkCount) != 0 || log.count(impactMarkQueryBest) != 0 {
				t.Fatalf("%s over kinds %b: the filter change took path %q with %d filter-best, %d O5 counts and %d query-best",
					row.name, kinds, selection.path, log.count(o5bMarkFilterBest), log.count(impactMarkCount), log.count(impactMarkQueryBest))
			}
		}
	}
}

// The HTTP routes over every tier (TestImpactMeaningFusionCountsBothListsExactlyOnce's fixture):
// keyword-only and fused answers, a page past the first, an issue named by key, a broadened
// query, a time filter and a phrase with a -word each answer every change as O5 does.
func TestImpactO5bHTTPAnswersKeepO5sOnEveryTier(t *testing.T) {
	t.Parallel()
	const query = "quillon"
	const title, spec = "Quillon forging", "Routine upkeep."
	embedder := &fakeEmbedder{vectors: map[string][]float32{
		query: queryVector(), issueEmbeddingText(title, spec): angledVector(0.3, 2),
	}}
	handler, db, deps, served := newRegisteredTestServer(t, testServerOptions{embedder: embedder, impactSearch: true})
	issue := createInteractionIssue(t, handler, "FUSE", title, spec)
	host := createSearchIssue(t, handler, "FUSE", "Harbour logbook", "Nothing of note.")
	document := createProjectDocument(t, handler, "FUSE", "notes.md", "The quillon, the quillon and the quillon again.")
	comment := createThreadComment(t, handler, host, map[string]any{"body": "One quillon was chipped."}, "alice")
	ask := createSearchAsk(t, handler, host, "Which steel for the guard?", "Spring steel", "Mild steel")
	windowOwedOwners(t, deps)
	embedWindowsAs(t, db, embedder, "document_block", document.ID, angledVector(0.6, 3))
	embedWindowsAs(t, db, embedder, "comment_block", "comment/"+comment.ID, angledVector(0.9, 4))
	embedWindowsAs(t, db, embedder, "ask_part", "ask/"+ask, angledVector(0.8, 5))
	settleHiddenRowsRig(t, db, deps, embedder)
	impactO5bBuild(t, db)
	requests := []url.Values{
		{"q": {query}, "keywords_only": {"true"}},
		{"q": {query}},
		{"q": {query}, "limit": {"2"}, "offset": {"2"}},
		{"q": {issue.Key + " absentword"}, "keywords_only": {"true"}},
		{"q": {query + " nonexistentword"}, "keywords_only": {"true"}},
		{"q": {query}, "updated_since": {"2020-01-01T00:00:00Z"}},
		{"q": {`"quillon forging" -chipped`}},
	}
	for _, route := range []string{"/api/v1/search", "/api/v1/search/results"} {
		for _, values := range requests {
			answer := func(changes o5bChanges) model.SearchResponse {
				served.o5b.changes = changes
				defer func() { served.o5b.changes = 0 }()
				rec := dispatchRequest(t, handler, http.MethodGet, route+"?"+values.Encode(), nil, "alice")
				if rec.Code != http.StatusOK {
					t.Fatalf("%s?%s with %s: %d %s", route, values.Encode(), changes, rec.Code, rec.Body.String())
				}
				return decodeBody[model.SearchResponse](t, rec)
			}
			want := answer(0)
			if counted(want.Total) == 0 {
				t.Fatalf("%s?%s answered nothing", route, values.Encode())
			}
			for _, changes := range impactO5bVariants {
				got := answer(changes)
				if !slices.Equal(searchRowsOf(got), searchRowsOf(want)) || counted(got.Total) != counted(want.Total) ||
					counted(got.Reachable) != counted(want.Reachable) || got.TotalCapped != want.TotalCapped ||
					got.Query.Broadened != want.Query.Broadened || got.Degraded != want.Degraded {
					t.Fatalf("%s?%s with %s answered %v total=%d reachable=%d, want O5's %v total=%d reachable=%d",
						route, values.Encode(), changes, searchRowsOf(got), counted(got.Total), counted(got.Reachable),
						searchRowsOf(want), counted(want.Total), counted(want.Reachable))
				}
			}
		}
	}
}

// Each change replaces the O5 statements it changes with its own, and the batch change sends
// fewer ranking statements than O5's one query-best a walk.
func TestImpactO5bEachChangeRunsItsOwnStatements(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	seedSearchItemsParent(t, db)
	statements := []searchItemsStatement{insertSearchIssue("SRCH-2", 2, "aurora tidewater"),
		insertSearchComment("00000000-0000-4000-800c-000000000001", "aurora tidewater"),
		insertSearchAsk("00000000-0000-4000-800c-000000000002", "aurora tidewater"),
		insertSearchMessage("00000000-0000-4000-800c-000000000003", "aurora tidewater")}
	statements = append(statements, insertSearchDocument("00000000-0000-4000-800c-000000000004", "", "notes", "notes.md", "aurora tidewater")...)
	searchItemsCommit(t, db, "seed every kind", statements)
	impactRefill(t, db)
	impactO5bBuild(t, db)
	p := impactParameters("aurora")
	p.kinds = 0
	_, o5 := impactO5bSelect(t, db, p, 0)
	walks := o5.count(impactMarkQueryBest)
	if walks < 2 {
		t.Fatalf("O5 sent %d query-best statements, want one for each of several walks", walks)
	}
	for _, row := range []struct {
		changes       o5bChanges
		ran, replaced string
	}{
		{o5bCount, o5bMarkCount, impactMarkCount},
		{o5bAuthor, o5bMarkAuthor, impactMarkAuthorGIN},
		{o5bBatch, o5bMarkQueryBestBatch, impactMarkQueryBest},
		{o5bBatch, o5bMarkPostingBatch, impactMarkPosting},
	} {
		if _, log := impactO5bSelect(t, db, p, row.changes); log.count(row.ran) == 0 || log.count(row.replaced) != 0 {
			t.Fatalf("%s sent %d of %q and %d of %q", row.changes, log.count(row.ran), row.ran, log.count(row.replaced), row.replaced)
		}
	}
	if _, batch := impactO5bSelect(t, db, p, o5bBatch); batch.count(o5bMarkQueryBestBatch) >= walks {
		t.Fatalf("the batch change sent %d ranking statements, not fewer than O5's %d", batch.count(o5bMarkQueryBestBatch), walks)
	}
	since := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	p.since = &since
	_, filter := impactO5bSelect(t, db, p, o5bFilter)
	for _, mark := range []string{o5bMarkFilterCandidates, o5bMarkFilterCount, o5bMarkFilterBest} {
		if filter.count(mark) != 1 {
			t.Fatalf("the filter change sent %d of %q", filter.count(mark), mark)
		}
	}
	if filter.count(impactMarkCount) != 0 || filter.count(impactMarkAuthorGIN) != 0 || filter.count(impactMarkQueryBest) != 0 {
		t.Fatal("the filter change still sent O5's count, author-gin or query-best")
	}
}

// With no change on, the selection runImpactSearch runs sends O5's statements exactly, each the
// output of its O5 builder, with O5's arguments in O5's order; and O5's build SQL is the text of
// aca2a8e.
func TestImpactO5bWithNoChangeRunsO5sStatements(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	seedSearchItemsParent(t, db)
	impactExec(t, db, `insert into messages (id,issue_key,author,body)
	  select ('00000000-0000-4000-800f-' || lpad(n::text,12,'0'))::uuid, 'SRCH-1', $1::jsonb,
	    case when n <= 150 then repeat('aurora ',25) || 'tidewater' else 'aurora tidewater' end
	  from generate_series(1,300) n`, searchItemsAuthorJSON)
	impactRefill(t, db)
	impactO5bBuild(t, db)
	for _, query := range []string{"aurora", "aurora tidewater"} {
		p := impactParameters(query)
		_, dispatched := impactO5bSelect(t, db, p, 0)
		_, own := impactO5bSelectBy(t, db, p, func(r impactRead, tx pgx.Tx) (impactSelection, error) {
			return r.selectCandidates(t.Context(), tx)
		})
		if !reflect.DeepEqual(dispatched.statements, own.statements) {
			t.Fatalf("%q with no change sent %d statements that differ from O5's %d", query, len(dispatched.statements), len(own.statements))
		}
		impactReadFor(t, db, p, func(r impactRead, _ pgx.Tx) {
			builders := map[string]string{
				impactMarkPrepare:   impactPrepareSQL,
				impactMarkCount:     r.countStatement(),
				impactMarkRarest:    r.rarestStatement(),
				impactMarkGIN:       r.bestStatement(impactMarkGIN, "search_items s"),
				impactMarkAuthorGIN: r.bestStatement(impactMarkAuthorGIN, impactAuthorSource),
				impactMarkProjects:  r.projectsStatement(),
				impactMarkPosting:   impactPostingsSQL,
				impactMarkQueryBest: r.bestStatement(impactMarkQueryBest, impactBatchSource),
			}
			for i, statement := range dispatched.statements {
				mark, _, _ := strings.Cut(statement.sql, "\n")
				want, known := builders[mark+"\n"]
				if !known || statement.sql != want {
					t.Fatalf("%q statement %d opens %q and is not its O5 builder's output", query, i, mark)
				}
			}
			if first := dispatched.statements[0]; !reflect.DeepEqual(first.args, impactPrepareArguments(p)) {
				t.Fatalf("%q prepare arguments %v, want %v", query, first.args, impactPrepareArguments(p))
			}
			if second := dispatched.statements[1]; !strings.HasPrefix(second.sql, impactMarkCount) || !reflect.DeepEqual(second.args, r.args) {
				t.Fatalf("%q second statement is not O5's count with r.args", query)
			}
		})
	}
	sum := sha256.Sum256([]byte(store.ImpactSchema))
	if got := hex.EncodeToString(sum[:]); got != "a68931b16cc5853fdb5174dc190cd4d84b95701a5f5afd371e4c893f76cc36cc" {
		t.Fatalf("store.ImpactSchema's sha256 is %s, not aca2a8e's", got)
	}
}

// DISPATCH_O5B_CHANGES and DISPATCH_O5B_REFERENCE_BOUND: an unknown token and a reference bound
// with a change on each fail the server's construction (NewDeps), and a valid setting reaches the
// server. Not parallel: it sets the process's environment (t.Setenv).
func TestImpactO5bSettingsRefuseAnUnknownChangeAndAReferenceWithAChange(t *testing.T) {
	for _, row := range []struct {
		changes, reference string
		want               string
		bound              time.Duration
		refused            bool
	}{
		{"", "", "none", 0, false},
		{"count", "", "count", 0, false},
		{"filter,count", "", "count,filter", 0, false},
		{" batch , author ", "", "author,batch", 0, false},
		{"all", "", "author,batch,count,filter", 0, false},
		{"count,all", "", "author,batch,count,filter", 0, false},
		{"", "1800", "none", 30 * time.Minute, false},
		{"bogus", "", "", 0, true},
		{"count,", "", "", 0, true},
		{"Count", "", "", 0, true},
		{"count", "60", "", 0, true},
		{"", "0", "", 0, true},
		{"", "86401", "", 0, true},
		{"", "ten", "", 0, true},
	} {
		lookup := func(name string) (string, bool) {
			switch name {
			case o5bChangesVariable:
				return row.changes, row.changes != ""
			case o5bReferenceBoundVariable:
				return row.reference, row.reference != ""
			}
			return "", false
		}
		settings, err := o5bSettingsFrom(lookup)
		if row.refused {
			if err == nil {
				t.Fatalf("%q, %q was accepted as %+v", row.changes, row.reference, settings)
			}
			continue
		}
		if err != nil || settings.changes.String() != row.want || settings.referenceBound != row.bound {
			t.Fatalf("%q, %q read as %s and %v (%v), want %s and %v", row.changes, row.reference, settings.changes, settings.referenceBound, err, row.want, row.bound)
		}
	}
	if got := fmt.Sprint(o5bSettings{changes: o5bAll}.logAttributes()); got != "[o5b_changes author,batch,count,filter]" {
		t.Fatalf("INFO attributes %s", got)
	}
	if got := fmt.Sprint(o5bSettings{referenceBound: 30 * time.Minute}.logAttributes()); got != "[o5b_changes none o5b_reference_bound_s 1800]" {
		t.Fatalf("reference INFO attributes %s", got)
	}
	t.Setenv(o5bChangesVariable, "bogus")
	if _, err := NewDeps(DepsInput{}); err == nil || !strings.Contains(err.Error(), o5bChangesVariable) {
		t.Fatalf("an unknown change built the server's dependencies: %v", err)
	}
	t.Setenv(o5bChangesVariable, "count")
	t.Setenv(o5bReferenceBoundVariable, "60")
	if _, err := NewDeps(DepsInput{}); err == nil || !strings.Contains(err.Error(), o5bReferenceBoundVariable) {
		t.Fatalf("a reference bound with a change on built the server's dependencies: %v", err)
	}
	t.Setenv(o5bReferenceBoundVariable, "")
	t.Setenv(o5bChangesVariable, "filter,batch")
	if _, _, _, served := newRegisteredTestServer(t, testServerOptions{}); served.o5b.changes != o5bBatch|o5bFilter || served.o5b.referenceBound != 0 {
		t.Fatalf("the server holds %+v, want batch and filter", served.o5b)
	}
	t.Setenv(o5bChangesVariable, "")
	t.Setenv(o5bReferenceBoundVariable, "1800")
	if _, _, _, served := newRegisteredTestServer(t, testServerOptions{}); served.o5b.changes != 0 || served.o5b.referenceBound != 30*time.Minute {
		t.Fatalf("the server holds %+v, want the reference bound of 1800 s", served.o5b)
	}
}

// A row made author-only after the build stays in the postings; the author change finds it for
// its author, as O5's author-gin does, and for no other reader.
func TestImpactO5bAuthorFindsARowMadeAuthorOnlyAfterTheBuild(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	seedSearchItemsParent(t, db)
	impactExec(t, db, `insert into messages (id,issue_key,author,body)
	  select ('00000000-0000-4000-800d-'||lpad(n::text,12,'0'))::uuid,'SRCH-1',$1::jsonb,'sextant'
	  from generate_series(1,150) n`, searchItemsAuthorJSON)
	privateID := "00000000-0000-4000-800d-000000000151"
	searchItemsCommit(t, db, "add the row made author-only later", []searchItemsStatement{insertSearchMessage(privateID, strings.Repeat("sextant ", 30))})
	impactRefill(t, db)
	impactO5bBuild(t, db)
	if err := pgx.BeginFunc(t.Context(), db.Pool, func(tx pgx.Tx) error { return reserveSearchItemNode(t.Context(), tx, "message", privateID) }); err != nil {
		t.Fatal(err)
	}
	var posted int
	if err := db.Pool.QueryRow(t.Context(), `select count(*) from o5_impact_postings where kind = 'message' and item = $1`, privateID).Scan(&posted); err != nil {
		t.Fatal(err)
	}
	if posted == 0 {
		t.Fatal("the fixture's row has no postings, so it does not test a row made author-only after the build")
	}
	served := impactO5bServer(t, db)
	reader := impactParameters("sextant")
	author := reader
	author.who = searchItemsAuthor
	stranger := reader
	stranger.who = model.Actor{Kind: "user", ID: "carol"}
	outsider := author
	outsider.viewer = model.Viewer{}
	for _, row := range []struct {
		name  string
		p     searchParameters
		finds bool
	}{{"its author", author, true}, {"another reader", reader, false}, {"a third reader", stranger, false}, {"its author reading no project", outsider, false}} {
		got := impactO5bAnswer(t, served, o5bAuthor, row.p)
		if want := impactO5bAnswer(t, served, 0, row.p); !impactO5bEqual(got, want) {
			t.Fatalf("%s: the author change answered %+v, want O5's %+v", row.name, got, want)
		}
		if slices.Contains(got.rows, "message "+privateID) != row.finds {
			t.Fatalf("%s: the answer holds the author-only row: %t, want %t", row.name, !row.finds, row.finds)
		}
		impactReadFor(t, db, row.p, func(r impactRead, tx pgx.Tx) {
			leg, err := r.queryBest(t.Context(), tx, r.o5bAuthorStatement())
			if err != nil {
				t.Fatal(err)
			}
			found := slices.ContainsFunc(leg, func(c impactCandidate) bool { return c.id == privateID })
			if found != row.finds {
				t.Fatalf("%s: the author leg found the author-only row: %t, want %t", row.name, found, row.finds)
			}
		})
	}
}

// The upkeep trigger keeps the postings and o5b_unposted equal to a fresh build's after each
// insert, update and delete through search_items: a new row, a changed text, a changed project, a
// changed kind, a row with no project, a row reserved for its author before its write, and a
// deleted row. A search after each step answers what it answers after a fresh build.
func TestImpactO5bUpkeepKeepsThePostingsOfAFreshBuild(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	seedSearchItemsParent(t, db)
	searchItemsCommit(t, db, "add a second project", []searchItemsStatement{
		searchItemsSQL(`insert into projects (key, name, default_assignee) values ('SRC2', 'Second', 'alice@d.example')`)})
	impactExec(t, db, `insert into messages (id,issue_key,author,body)
	  select ('00000000-0000-4000-800e-'||lpad(n::text,12,'0'))::uuid,'SRCH-1',$1::jsonb,
	    case when n <= 10 then repeat('lantern ',10) else 'lantern harbour' end
	  from generate_series(1,40) n`, searchItemsAuthorJSON)
	impactRefill(t, db)
	impactO5bBuild(t, db)
	served := impactO5bServer(t, db)
	fingerprint := func() string {
		var postings, unposted string
		if err := db.Pool.QueryRow(t.Context(), `select
		    coalesce((select md5(string_agg(row(lexeme,project_key,kind,impact,item)::text, ',' order by kind,item,lexeme)) from o5_impact_postings), ''),
		    coalesce((select md5(string_agg(row(kind,item)::text, ',' order by kind,item)) from o5b_unposted), '')`).Scan(&postings, &unposted); err != nil {
			t.Fatal(err)
		}
		return postings + "|" + unposted
	}
	p := impactParameters("lantern")
	p.kinds = 0
	answers := func() []impactO5bAnswerOf {
		return []impactO5bAnswerOf{impactO5bAnswer(t, served, 0, p), impactO5bAnswer(t, served, o5bAll, p)}
	}
	const added, edited, reserved = "00000000-0000-4000-800e-000000000041", "00000000-0000-4000-800e-000000000001", "00000000-0000-4000-800e-000000000002"
	const noProject = "00000000-0000-4000-800e-000000000042"
	for _, step := range []struct {
		name  string
		write func()
	}{
		{"an inserted row", func() {
			searchItemsCommit(t, db, "add a message", []searchItemsStatement{insertSearchMessage(added, "lantern lantern")})
			impactRefill(t, db)
		}},
		{"a changed text", func() {
			impactExec(t, db, `update messages set body = 'lantern lantern lantern compass' where id = $1`, edited)
			impactRefill(t, db)
		}},
		{"a changed project", func() {
			impactExec(t, db, `update search_items set project_key = 'SRC2' where kind = 'message' and id = $1`, edited)
		}},
		{"a changed kind", func() {
			impactExec(t, db, `update search_items set kind = 'comment' where kind = 'message' and id = $1`, added)
		}},
		{"a row with no project", func() {
			impactExec(t, db, `insert into search_items (kind, id, project_key, issue_key, author, written_at, node_kind, node_id, text, search)
			  values ('comment', $1, null, null, $2::jsonb, now(), 'comment', $1, 'lantern', to_tsvector('english', 'lantern'))`,
				noProject, searchItemsAuthorJSON)
		}},
		{"a row reserved for its author before its write", func() {
			if err := pgx.BeginFunc(t.Context(), db.Pool, func(tx pgx.Tx) error { return reserveSearchItemNode(t.Context(), tx, "message", reserved) }); err != nil {
				t.Fatal(err)
			}
			impactExec(t, db, `update messages set body = 'lantern reserved' where id = $1`, reserved)
			impactRefill(t, db)
		}},
		{"a deleted row", func() {
			impactExec(t, db, `delete from messages where id = $1`, edited)
			impactRefill(t, db)
		}},
	} {
		step.write()
		upkept, before := fingerprint(), answers()
		impactO5bBuild(t, db)
		if fresh := fingerprint(); fresh != upkept {
			t.Fatalf("after %s the upkept postings %s differ from a fresh build's %s", step.name, upkept, fresh)
		}
		after := answers()
		for i := range after {
			if !impactO5bEqual(before[i], after[i]) {
				t.Fatalf("after %s the search answered %+v, and %+v after a fresh build", step.name, before[i], after[i])
			}
		}
	}
	var unposted int
	if err := db.Pool.QueryRow(t.Context(), `select count(*) from o5b_unposted where item = $1`, reserved).Scan(&unposted); err != nil {
		t.Fatal(err)
	}
	if unposted != 1 {
		t.Fatal("the row reserved for its author before its write is not listed as unposted")
	}
}
