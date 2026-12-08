package api

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

var impactO5cVariants = []o5cChanges{o5cWalk, o5cDriver, o5cCount, o5cAll}

func impactO5cAnswer(t *testing.T, served *server, changes o5cChanges, p searchParameters) impactO5bAnswerOf {
	t.Helper()
	beforeB, beforeC := served.o5b, served.o5c
	served.o5c = changes
	served.o5b = o5bSettings{}
	if changes != 0 {
		served.o5b.changes = o5bAuthor | o5bFilter
	}
	defer func() { served.o5b, served.o5c = beforeB, beforeC }()
	response, err := served.runImpactSearch(t.Context(), p, SearchStatementBound, nil)
	if changes == 0 && errors.Is(searchFailed(t.Context(), err), errSearchTimedOut) {
		t.Logf("O5 control bounded timeout: test=%q query=%q bound=%s err=%v; running O5 once without a statement bound or added request deadline", t.Name(), p.text, SearchStatementBound, err)
		response, err = impactO5cReference(t, served, p)
	}
	if err != nil {
		t.Fatalf("%q with O5c %s: %v", p.text, changes, err)
	}
	p.countAnswer(&response)
	return impactO5bAnswerOf{rows: searchRowsOf(response), total: counted(response.Total), reachable: counted(response.Reachable), capped: response.TotalCapped}
}

// impactO5cReference obtains only the zero-change O5 control's expected answer.
// Keep the caller's cancellation and Job bound, but add no request deadline.
func impactO5cReference(t *testing.T, served *server, p searchParameters) (response model.SearchResponse, err error) {
	t.Helper()
	if served.o5b.changes != 0 || served.o5c != 0 {
		return model.SearchResponse{}, errors.New("untimed O5 reference requires no O5b or O5c changes")
	}
	tracer := &impactO5cReferenceTrace{stages: make(map[string]impactO5cReferenceStage)}
	database := storetest.TracedStore(t, served.deps.Store, tracer)
	// Deferred first so it runs last: the pool closes after the rollback and the logs below.
	defer testwait.Returns(t, "every connection of the untimed O5 reference's traced pool to come back, so the pool closes", database.Pool.Close)
	ctx := t.Context()
	started := time.Now()
	defer func() {
		t.Logf("O5 control untimed: test=%q query=%q elapsed=%s err=%v", t.Name(), p.text, time.Since(started), err)
		tracer.log(t, p.text)
	}()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return model.SearchResponse{}, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	// StatementTimeoutSetting(0) clamps to 1ms; PostgreSQL's literal 0 disables it.
	if _, err := tx.Exec(ctx, "set local statement_timeout = 0; "+strings.Join(searchKeywordScan, "; ")); err != nil {
		return model.SearchResponse{}, err
	}
	return served.readImpactSearch(ctx, tx, p, nil, nil)
}

var impactO5cReferenceMarkers = [...]string{
	impactMarkPrepare, impactMarkCount, impactMarkRarest, impactMarkGIN,
	impactMarkAuthorGIN, impactMarkProjects, impactMarkPosting, impactMarkQueryBest, impactMarkPage,
}

type impactO5cReferenceStarted struct{}

type impactO5cReferenceSpan struct {
	marker  string
	started time.Time
}

type impactO5cReferenceStage struct {
	ended   int
	failed  int
	elapsed time.Duration
	longest time.Duration
	err     error
}

// QueryEnd includes preparation, reading and scanning, not just server execution.
// Only the untimed reference's separate pool uses this tracer, and it records only
// statements that open with one of impactO5cReferenceMarkers.
type impactO5cReferenceTrace struct {
	mu     sync.Mutex
	stages map[string]impactO5cReferenceStage
}

func (r *impactO5cReferenceTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	for _, marker := range impactO5cReferenceMarkers {
		if strings.HasPrefix(data.SQL, marker) {
			return context.WithValue(ctx, impactO5cReferenceStarted{}, impactO5cReferenceSpan{marker: marker, started: time.Now()})
		}
	}
	return ctx
}

func (r *impactO5cReferenceTrace) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	span, ok := ctx.Value(impactO5cReferenceStarted{}).(impactO5cReferenceSpan)
	if !ok {
		return
	}
	elapsed := time.Since(span.started)
	r.mu.Lock()
	defer r.mu.Unlock()
	stage := r.stages[span.marker]
	stage.ended++
	stage.elapsed += elapsed
	stage.longest = max(stage.longest, elapsed)
	if data.Err != nil {
		stage.failed++
		stage.err = data.Err
	}
	r.stages[span.marker] = stage
}

func (r *impactO5cReferenceTrace) log(t *testing.T, query string) {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, marker := range impactO5cReferenceMarkers {
		stage, ok := r.stages[marker]
		if !ok {
			continue
		}
		name := strings.TrimSuffix(strings.TrimPrefix(marker, "/* "), " */\n")
		t.Logf("O5 control untimed pgx/client stage: test=%q query=%q stage=%s ended=%d elapsed_sum=%s elapsed_max=%s errors=%d err=%v",
			t.Name(), query, name, stage.ended, stage.elapsed, stage.longest, stage.failed, stage.err)
	}
}

func impactO5cSameAnswers(t *testing.T, served *server, p searchParameters) {
	t.Helper()
	for _, offset := range []int{0, 50, 100} {
		p.offset = offset
		want := impactO5cAnswer(t, served, 0, p)
		for _, changes := range impactO5cVariants {
			if got := impactO5cAnswer(t, served, changes, p); !impactO5bEqual(got, want) {
				t.Fatalf("%q offset %d with O5c %s: %+v; O5: %+v", p.text, offset, changes, got, want)
			}
		}
	}
}

// The original impact fixtures share one database here; their words and ids remain disjoint.
// Each switch alone and all three compare complete pages and both count fields with O5.
func TestImpactO5cAnswersKeepO5sOnTheO5bFixtures(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	seedSearchItemsParent(t, db)
	searchItemsCommit(t, db, "add the newer owner", []searchItemsStatement{insertSearchIssue("SRCH-2", 2, "Newer owner")})
	impactExec(t, db, `update issues set updated_at = case key when 'SRCH-1' then '2026-01-01'::timestamptz
	  else '2026-02-01'::timestamptz end, status = case key when 'SRCH-1' then 'todo' else 'done' end`)
	for _, statement := range []string{
		`insert into messages(id,issue_key,author,body) select ('00000000-0000-4000-8000-'||lpad(n::text,12,'0'))::uuid,
		 'SRCH-1',$1::jsonb,case when n<=300 then repeat('aurora ',25)||'tidewater'
		 when n<=600 then 'aurora '||repeat('tidewater ',25) else repeat('aurora tidewater ',8) end from generate_series(1,601) n`,
		`insert into messages(id,issue_key,author,body) select ('00000000-0000-4000-8001-'||lpad(n::text,12,'0'))::uuid,
		 case when n<=200 then 'SRCH-1' else 'SRCH-2' end,$1::jsonb,'quillon' from generate_series(1,300) n`,
		`insert into messages(id,issue_key,author,body) select ('00000000-0000-4000-8002-'||lpad(n::text,12,'0'))::uuid,
		 'SRCH-1',$1::jsonb,'alpha beta gamma' from generate_series(1,5000) n`,
		`insert into messages(id,issue_key,author,body) select ('00000000-0000-4000-8006-'||lpad(n::text,12,'0'))::uuid,
		 'SRCH-1',$1::jsonb,case when n<=400 then repeat('silver ',25)||'distant '||repeat('compass ',25)
		 when n<=800 then repeat('silver compass ',25)||'forbidden' else 'silver compass' end from generate_series(1,920) n`,
		`insert into messages(id,issue_key,author,body,created_at) select ('00000000-0000-4000-8004-'||lpad(n::text,12,'0'))::uuid,
		 'SRCH-1',$1::jsonb,'pangolin','2026-01-01'::timestamptz+n*interval '1 second' from generate_series(1,10002) n`,
		`insert into messages(id,issue_key,author,body,created_at) select ('00000000-0000-4000-8007-'||lpad(n::text,12,'0'))::uuid,
		 case when n<=400 then 'SRCH-1' else 'SRCH-2' end,$1::jsonb,
		 case when n<=400 then repeat('quadrant ',25) else 'quadrant' end,
		 case when n<=400 then '2026-01-01'::timestamptz else '2026-02-01'::timestamptz end from generate_series(1,520) n`,
		// zebra is the rarest positive word, not alpha (which is first in C order).
		`insert into messages(id,issue_key,author,body) select ('00000000-0000-4000-8010-'||lpad(n::text,12,'0'))::uuid,
		 'SRCH-1',$1::jsonb,case when n<=200 then 'alpha zebra' else 'alpha' end from generate_series(1,600) n`,
	} {
		impactExec(t, db, statement, searchItemsAuthorJSON)
	}
	others := []searchItemsStatement{insertSearchComment("00000000-0000-4000-8011-000000000001", "aurora tidewater"),
		insertSearchAsk("00000000-0000-4000-8011-000000000002", "aurora tidewater")}
	others = append(others, insertSearchDocument("00000000-0000-4000-8011-000000000003", "SRCH-2", "notes", "notes.md", "aurora tidewater")...)
	searchItemsCommit(t, db, "add every other kind", others)
	impactRefill(t, db)
	impactO5bBuild(t, db)
	served := impactO5bServer(t, db)
	for _, query := range []string{"aurora tidewater", "quillon", "alpha beta gamma", `"silver compass" -forbidden`,
		"silver -forbidden", "pangolin", "alpha zebra", "alpha -zebra", "alpha OR zebra"} {
		t.Run(query, func(t *testing.T) { impactO5cSameAnswers(t, served, impactParameters(query)) })
	}
	for _, filter := range []string{"status", "since", "until"} {
		p := impactParameters("quadrant")
		since, until := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 1, 15, 0, 0, 0, 0, time.UTC)
		switch filter {
		case "status":
			p.status = "done"
		case "since":
			p.since = &since
		case "until":
			p.until = &until
		}
		impactO5cSameAnswers(t, served, p)
	}
	p := impactParameters("aurora tidewater")
	p.kinds, p.project = 0, ""
	impactO5cSameAnswers(t, served, p)
	p.project, p.projects = "", []string{"SRCH", "ABSENT"}
	impactO5cSameAnswers(t, served, p)
	// The hidden 5001st row changes the original GIN/posting choice, but not the reader's answer.
	id := "00000000-0000-4000-8002-000000005001"
	searchItemsCommit(t, db, "cross the path boundary", []searchItemsStatement{insertSearchMessage(id, "alpha beta gamma")})
	if err := pgx.BeginFunc(t.Context(), db.Pool, func(tx pgx.Tx) error { return reserveSearchItemNode(t.Context(), tx, "message", id) }); err != nil {
		t.Fatal(err)
	}
	impactRefill(t, db)
	impactO5cSameAnswers(t, served, impactParameters("alpha beta gamma"))
}

func TestImpactO5cDriverAndCheckKeepExactScores(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	seedSearchItemsParent(t, db)
	impactExec(t, db, `insert into messages(id,issue_key,author,body) select
	  ('00000000-0000-4000-8012-'||lpad(n::text,12,'0'))::uuid,'SRCH-1',$1::jsonb,
	  case when n<=160 then 'alpha zebra gamma' else 'alpha gamma' end from generate_series(1,350) n`, searchItemsAuthorJSON)
	impactRefill(t, db)
	impactO5bBuild(t, db)
	impactReadFor(t, db, impactParameters("alpha gamma zebra -forbidden"), func(r impactRead, tx pgx.Tx) {
		work := &o5cWork{}
		terms, err := r.o5cTerms(t.Context(), tx, []string{"SRCH"}, work)
		if err != nil {
			t.Fatal(err)
		}
		if terms[o5cRarest(terms)].word != "zebra" {
			t.Fatalf("driver terms: %+v", terms)
		}
		if !slices.Equal(o5cNegativeWords(r.tsq, r.words), []string{"forbidden"}) {
			t.Fatal("negative word was not looked up")
		}
		got, err := r.o5cRank(t.Context(), tx, []string{"SRCH"}, true, work)
		if err != nil {
			t.Fatal(err)
		}
		if work.driverWord != "zebra" || work.lookups == 0 || work.rowsChecked == 0 || work.rounds == 0 || work.tiedGroup < 100 {
			t.Fatalf("driver and work: %+v", work)
		}
		if strings.Contains(r.o5cCheckStatement(o5cMarkCheck), "o5_score") {
			t.Fatal("check still computes o5_score")
		}
		want, err := r.best(t.Context(), tx, "search_items s")
		if err != nil {
			t.Fatal(err)
		}
		byID := make(map[string]float64)
		for _, c := range got {
			byID[c.id] = c.score
		}
		for _, c := range want {
			if score, found := byID[c.id]; !found || math.Float64bits(score) != math.Float64bits(c.score) {
				t.Fatalf("stored-impact score for %s is %v, want %v", c.id, score, c.score)
			}
		}
	})
	// Synthetic stored terms reproduce the non-associative-sum control from O5's path-switch
	// test. Lookup order must remain C lexeme order, including zero terms.
	impactExec(t, db, `update o5_impact_postings set impact = case lexeme when 'alpha' then 1::float8
	  else 0.1::float8 end where kind='message' and item='00000000-0000-4000-8012-000000000001'`)
	impactO5cSameAnswers(t, impactO5bServer(t, db), impactParameters("alpha gamma zebra"))
}

// A stale posting can become readable through its live issue without moving stored projects.
// Its non-driver impact must raise the bound even though its stored project selects no driver.
func TestImpactO5cGINDriverBoundsStoredProjectsAfterAnIssueMovesIn(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	seedSearchItemsParent(t, db)
	impactExec(t, db, `insert into projects(key,name,default_assignee,visibility,owner)
	  values('HIDN','Hidden','alice','private','alice')`)
	impactExec(t, db, `insert into issues(key,project_key,number,title,created_by,rank) values
	  ('HIDN-1','HIDN',1,'Moving owner',$1::jsonb,'0001'),
	  ('HIDN-2','HIDN',2,'Hidden owner',$1::jsonb,'0002')`, searchItemsAuthorJSON)
	impactExec(t, db, `insert into messages(id,issue_key,author,body) select
	  ('00000000-0000-4000-8022-'||lpad(n::text,12,'0'))::uuid,'SRCH-1',$1::jsonb,
	  case when n<=256 then 'alpha zebra' else 'alpha' end from generate_series(1,456) n`, searchItemsAuthorJSON)
	impactExec(t, db, `insert into messages(id,issue_key,author,body) select
	  ('00000000-0000-4000-8023-'||lpad(n::text,12,'0'))::uuid,
	  case when n<=2 then 'HIDN-1' else 'HIDN-2' end,$1::jsonb,
	  case when n<=2 then 'alpha zebra' else 'zebra' end from generate_series(1,602) n`, searchItemsAuthorJSON)
	impactRefill(t, db)
	impactO5bBuild(t, db)
	// The first 128 driver entries give a 3.5 cutoff but a readable-only bound of 3.
	// The later moved rows score 4.5 and 3.5: one wins, and one joins the boundary tie.
	impactExec(t, db, `update o5_impact_postings set impact = case
	  when project_key='SRCH' then case when lexeme='alpha' then 1::float8
	    when right(item,12)::int<=100 then 2.5::float8 else 2::float8 end
	  when right(item,12)::int<=2 then case when lexeme='zebra' then 0.5::float8
	    when right(item,12)::int=1 then 4::float8 else 3::float8 end
	  else 0.1::float8 end where kind='message'`)
	impactExec(t, db, `update issues set project_key='SRCH',number=2,updated_at='2026-02-01'
	  where key='HIDN-1'`)
	impactExec(t, db, `update issues set updated_at='2026-01-01' where key='SRCH-1'`)
	p := impactParameters("alpha zebra")
	p.project = ""
	impactReadFor(t, db, p, func(r impactRead, tx pgx.Tx) {
		var stale bool
		if err := tx.QueryRow(t.Context(), `select s.project_key='HIDN' and p.project_key='HIDN'
		  and i.project_key='SRCH' from search_items s
		  join o5_impact_postings p on p.kind=s.kind and p.item=s.id and p.lexeme='zebra'
		  join messages m on m.id::text=s.id join issues i on i.key=m.issue_key
		  where s.kind='message' and s.id='00000000-0000-4000-8023-000000000001'`).Scan(&stale); err != nil {
			t.Fatal(err)
		}
		if !stale {
			t.Fatal("the moved row no longer exercises a stored unreadable project")
		}
		want, err := r.selectCandidates(t.Context(), tx)
		if err != nil {
			t.Fatal(err)
		}
		if want.path != "gin" || want.rarest > impactGINCutover || len(want.candidates) != 100 ||
			want.candidates[0].id != "00000000-0000-4000-8023-000000000001" ||
			want.candidates[1].id != "00000000-0000-4000-8023-000000000002" {
			t.Fatalf("the GIN control lost the moved winner or boundary tie: %+v", want)
		}
		for _, changes := range []o5cChanges{o5cDriver, o5cAll} {
			work := &o5cWork{}
			got, err := r.selectCandidatesO5c(t.Context(), tx, changes, work)
			if err != nil {
				t.Fatal(err)
			}
			// Stored HIDN has 602 zebra postings but only two alpha postings. Including
			// it in driver selection would incorrectly choose alpha instead of zebra.
			if work.driverWord != "zebra" || got.total != want.total {
				t.Fatalf("changes=%s driver=%q total=%d, want zebra and %d",
					changes, work.driverWord, got.total, want.total)
			}
			kinds, ids, _ := impactCandidateArrays(got.candidates)
			ordered, err := r.best(t.Context(), tx,
				`(select si.* from search_items si join unnest($10::text[],$11::text[]) c(kind,id) using(kind,id)) s`, kinds, ids)
			if err != nil {
				t.Fatal(err)
			}
			impactSameCandidates(t, ordered, want.candidates)
		}
	})
	impactO5cSameAnswers(t, impactO5bServer(t, db), p)
}

func TestImpactO5cCountStopsAndReferenceIsUncapped(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	seedSearchItemsParent(t, db)
	impactExec(t, db, `insert into messages(id,issue_key,author,body) select
	  ('00000000-0000-4000-8013-'||lpad(n::text,12,'0'))::uuid,'SRCH-1',$1::jsonb,'capword'
	  from generate_series(1,10500) n`, searchItemsAuthorJSON)
	impactRefill(t, db)
	impactO5bBuild(t, db)
	impactReadFor(t, db, impactParameters("capword"), func(r impactRead, tx pgx.Tx) {
		work := &o5cWork{}
		total, err := r.o5cCountMatches(t.Context(), tx, work)
		if err != nil {
			t.Fatal(err)
		}
		if total != 10001 || work.countRowsChecked != 10001 {
			t.Fatalf("count=%d work=%+v", total, work)
		}
		var full int
		if err := tx.QueryRow(t.Context(), r.o5cReferenceCountStatement(), r.args...).Scan(&full); err != nil {
			t.Fatal(err)
		}
		if full != 10500 {
			t.Fatalf("uncapped count=%d", full)
		}
		var outside int
		if err := tx.QueryRow(t.Context(), r.o5cOutsideCountStatement(), r.args...).Scan(&outside); err != nil {
			t.Fatal(err)
		}
		if outside != 0 {
			t.Fatalf("outside candidates=%d", outside)
		}
	})
}

func TestImpactO5cFallbackAndCountersReachTheRequestLine(t *testing.T) {
	// Not parallel: the test captures the process-wide logger.
	logged := &logtest.Buffer{}
	logtest.SetDefault(t, slog.NewTextHandler(logged, nil))
	handler, db, _, served := newRegisteredTestServer(t, testServerOptions{impactSearch: true})
	issue := createInteractionIssue(t, handler, "COUN", "Neutral host", "")
	impactExec(t, db, `insert into messages(issue_key,author,body) select $1,$2::jsonb,'counterword'
	  from generate_series(1,150)`, issue.Key, searchItemsAuthorJSON)
	impactRefill(t, db)
	impactO5bBuild(t, db)
	served.o5b.changes, served.o5c = o5bAuthor|o5bFilter, o5cAll
	for _, query := range []string{"counterword -missing", "counterword OR missing", "-missing"} {
		start := logged.Len()
		rec := dispatchRequest(t, handler, http.MethodGet, "/api/v1/search/results?"+url.Values{"q": {query}, "keywords_only": {"true"}, "kind": {"message"}}.Encode(), nil, "bob")
		if rec.Code != http.StatusOK {
			t.Fatalf("%q: %d %s", query, rec.Code, rec.Body.String())
		}
		lines := accesslogtest.Lines(logged.String()[start:])
		if len(lines) != 1 {
			t.Fatalf("request lines: %v", lines)
		}
		line := lines[0]
		for _, name := range []string{"postings_read", "lookups", "rows_checked", "rounds", "statements", "tied_group", "count_rows_checked", "count_fallback"} {
			if !strings.Contains(line, "o5c_"+name+"=") {
				t.Fatalf("missing %s: %s", name, line)
			}
		}
		if query == "counterword -missing" {
			for _, name := range []string{"postings_read", "lookups", "rows_checked", "rounds", "statements", "tied_group", "count_rows_checked"} {
				if strings.Contains(line, "o5c_"+name+"=0 ") {
					t.Fatalf("zero %s: %s", name, line)
				}
			}
			if !strings.Contains(line, "o5c_count_fallback=false") {
				t.Fatalf("native count: %s", line)
			}
		} else if !strings.Contains(line, "o5c_count_fallback=true") {
			t.Fatalf("fallback %q: %s", query, line)
		}
	}
	// The error path also publishes partial work from runImpactSearch's defer.
	start := logged.Len()
	request := httptest.NewRequest(http.MethodGet, "/failed", nil)
	accesslog.Handler("/failed", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithCancel(r.Context())
		cancel()
		_, err := served.runImpactSearch(ctx, impactParameters("counterword"), SearchStatementBound, nil)
		if err == nil {
			t.Fatal("canceled search succeeded")
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	})).ServeHTTP(httptest.NewRecorder(), request)
	if lines := accesslogtest.Lines(logged.String()[start:]); len(lines) != 1 || !strings.Contains(lines[0], "o5c_changes=count,driver,walk") {
		t.Fatalf("failed search counters: %v", lines)
	}
}

func TestImpactO5cConstructionRefusesConflictingSettings(t *testing.T) {
	// Not parallel: NewDeps reads process environment variables.
	t.Setenv(o5bChangesVariable, "")
	t.Setenv(o5bReferenceBoundVariable, "")
	t.Setenv(o5cChangesVariable, "unknown")
	if _, err := NewDeps(DepsInput{}); err == nil || !strings.Contains(err.Error(), o5cChangesVariable) {
		t.Fatalf("unknown token: %v", err)
	}
	t.Setenv(o5cChangesVariable, "all")
	t.Setenv(o5bChangesVariable, "author")
	if _, err := NewDeps(DepsInput{}); err == nil || !strings.Contains(err.Error(), "cannot be set together") {
		t.Fatalf("conflict: %v", err)
	}
	t.Setenv(o5bChangesVariable, "")
	_, _, _, served := newRegisteredTestServer(t, testServerOptions{impactSearch: true})
	if served.o5c != o5cAll || served.o5b.changes != o5bAuthor|o5bFilter {
		t.Fatalf("settings: c=%s b=%s", served.o5c, served.o5b.changes)
	}
	for _, changes := range impactO5cVariants {
		got, err := o5cChangesFrom(func(name string) (string, bool) {
			if name == o5cChangesVariable {
				return changes.String(), true
			}
			return "", false
		})
		if err != nil || got != changes {
			t.Fatalf("%s: %s, %v", changes, got, err)
		}
	}
	if got := o5cAll.String(); got != "count,driver,walk" {
		t.Fatalf("sorted changes: %s", got)
	}
}

func TestImpactO5cMergedThresholdAndTies(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	seedSearchItemsParent(t, db)
	impactExec(t, db, `insert into projects(key,name,default_assignee) values('MRGE','Merged','alice')`)
	impactExec(t, db, `insert into issues(key,project_key,number,title,created_by,rank)
	  values('MRGE-1','MRGE',1,'Neutral owner',$1::jsonb,'0001')`, searchItemsAuthorJSON)
	impactExec(t, db, `update issues set updated_at = case key when 'SRCH-1' then '2026-01-01'::timestamptz
	  else '2026-02-01'::timestamptz end`)
	impactExec(t, db, `insert into messages(id,issue_key,author,body) select
	  ('00000000-0000-4000-8020-'||lpad(n::text,12,'0'))::uuid,
	  case when n % 2 = 0 then 'SRCH-1' else 'MRGE-1' end,$1::jsonb,
	  case when n<=300 then repeat('aurora ',25)||'tidewater'
	    when n<=600 then 'aurora '||repeat('tidewater ',25) else repeat('aurora tidewater ',8) end
	  from generate_series(1,601) n`, searchItemsAuthorJSON)
	impactExec(t, db, `insert into messages(id,issue_key,author,body) select
	  ('00000000-0000-4000-8021-'||lpad(n::text,12,'0'))::uuid,
	  case when n<=200 then 'SRCH-1' else 'MRGE-1' end,$1::jsonb,'quillon'
	  from generate_series(1,300) n`, searchItemsAuthorJSON)
	impactRefill(t, db)
	impactO5bBuild(t, db)
	p := impactParameters("aurora tidewater")
	p.project, p.viewer = "", model.Viewer{Sees: []string{"SRCH", "MRGE"}}
	impactReadFor(t, db, p, func(r impactRead, tx pgx.Tx) {
		want, err := r.best(t.Context(), tx, "search_items s")
		if err != nil {
			t.Fatal(err)
		}
		if want[0].id != "00000000-0000-4000-8020-000000000601" {
			t.Fatal("the balanced-winner control does not defeat a maximum-frontier stop")
		}
		for _, driver := range []bool{false, true} {
			work := &o5cWork{}
			got, err := r.o5cRank(t.Context(), tx, []string{"MRGE", "SRCH"}, driver, work)
			if err != nil {
				t.Fatal(err)
			}
			kinds, ids, _ := impactCandidateArrays(got)
			ordered, err := r.best(t.Context(), tx,
				`(select si.* from search_items si join unnest($10::text[],$11::text[]) c(kind,id) using(kind,id)) s`, kinds, ids)
			if err != nil {
				t.Fatal(err)
			}
			impactSameCandidates(t, ordered, want)
			if work.rounds < 2 {
				t.Fatalf("driver=%t did not exercise a continued threshold walk: %+v", driver, work)
			}
		}
	})
	served := impactO5bServer(t, db)
	impactO5cSameAnswers(t, served, p)
	p.text = "quillon"
	impactO5cSameAnswers(t, served, p)
}

func TestImpactO5cHTTPFusionKeysPlacementAndBroadening(t *testing.T) {
	t.Parallel()
	const query, title, spec = "quillon", "Quillon forging", "Routine upkeep."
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
	for _, route := range []string{"/api/v1/search", "/api/v1/search/results"} {
		for _, values := range []url.Values{
			{"q": {query}, "keywords_only": {"true"}},
			{"q": {query}},
			{"q": {query}, "limit": {"2"}, "offset": {"2"}},
			{"q": {issue.Key + " absentword"}, "keywords_only": {"true"}},
			{"q": {query + " nonexistentword"}, "keywords_only": {"true"}},
			{"q": {`"quillon forging" -chipped`}},
			{"q": {query}, "count": {"none"}, "keywords_only": {"true"}},
		} {
			answer := func(changes o5cChanges) model.SearchResponse {
				served.o5c, served.o5b = changes, o5bSettings{}
				if changes != 0 {
					served.o5b.changes = o5bAuthor | o5bFilter
				}
				rec := dispatchRequest(t, handler, http.MethodGet, route+"?"+values.Encode(), nil, "alice")
				if rec.Code != http.StatusOK {
					t.Fatalf("%s with %s: %d %s", values.Encode(), changes, rec.Code, rec.Body.String())
				}
				return decodeBody[model.SearchResponse](t, rec)
			}
			want := answer(0)
			if len(want.Results) == 0 {
				t.Fatalf("empty control: %s", values.Encode())
			}
			for _, changes := range impactO5cVariants {
				got := answer(changes)
				if !slices.Equal(searchRowsOf(got), searchRowsOf(want)) ||
					counted(got.Total) != counted(want.Total) || counted(got.Reachable) != counted(want.Reachable) ||
					(got.Total == nil) != (want.Total == nil) || (got.Reachable == nil) != (want.Reachable == nil) ||
					got.TotalCapped != want.TotalCapped || got.Query.Broadened != want.Query.Broadened || got.Degraded != want.Degraded {
					t.Fatalf("%s with %s answered %+v; O5: %+v", values.Encode(), changes, got, want)
				}
			}
		}
	}
}

func TestImpactO5cEarlySearchResponsesNoteZeroCounters(t *testing.T) {
	// Not parallel: the test captures the process-wide logger.
	logged := &logtest.Buffer{}
	logtest.SetDefault(t, slog.NewTextHandler(logged, nil))
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{impactSearch: true})
	for _, route := range []string{"/api/v1/search", "/api/v1/search/results", "/api/v2/search-results"} {
		for _, row := range []struct {
			query  string
			status int
		}{{"the", http.StatusOK}, {"x", http.StatusBadRequest}} {
			served.o5c, served.o5b.changes = o5cAll, o5bAuthor|o5bFilter
			start := logged.Len()
			rec := dispatchRequest(t, handler, http.MethodGet, route+"?"+url.Values{"q": {row.query}}.Encode(), nil, "alice")
			if rec.Code != row.status {
				t.Fatalf("%s %q: %d %s", route, row.query, rec.Code, rec.Body.String())
			}
			lines := accesslogtest.Lines(logged.String()[start:])
			if len(lines) != 1 {
				t.Fatalf("request lines: %v", lines)
			}
			for _, field := range []string{"postings_read", "lookups", "rows_checked", "rounds", "statements", "tied_group", "count_rows_checked"} {
				if !strings.Contains(lines[0], "o5c_"+field+"=0") {
					t.Fatalf("missing zero %s: %s", field, lines[0])
				}
			}
			if !strings.Contains(lines[0], "o5c_count_fallback=false") {
				t.Fatal(lines[0])
			}
		}
		served.o5c = 0
		for _, mode := range []string{"ordinary", "O5", "O5b"} {
			served.impactSearch = mode != "ordinary"
			served.o5b.changes = 0
			if mode == "O5b" {
				served.o5b.changes = o5bAll
			}
			start := logged.Len()
			rec := dispatchRequest(t, handler, http.MethodGet, route+"?q=the", nil, "alice")
			if rec.Code != http.StatusOK {
				t.Fatalf("%s %s: %d", route, mode, rec.Code)
			}
			lines := accesslogtest.Lines(logged.String()[start:])
			if len(lines) != 1 || strings.Contains(lines[0], "o5c_") {
				t.Fatalf("%s %s: %v", route, mode, lines)
			}
		}
		served.impactSearch = true
	}
}
