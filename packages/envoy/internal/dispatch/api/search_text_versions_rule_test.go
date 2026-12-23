package api

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The switches that run TestAPastTimeSearchAnswersTheSameWithTheSpecVectorStoredOnce as its
// negative controls, each when set to 1. Unset, as CI runs it, neither is on.
//
//   - r3StrippedSwitch narrows each replaced issue version the sweeps narrowed with no copy of its
//     spec's positions: the row stores its whole vector stripped (strip) and is marked 'row', so
//     the relation reads that vector as the whole one. A phrase then no longer matches it, and its
//     rank changes.
//   - r3StoredRankSwitch builds the keyword statement so that its keyword arms rank each match on
//     the vector its row stores (match_search) in place of its whole vector (search), so a
//     narrowed row ranks on its key and title alone.
const (
	r3StrippedSwitch   = "DISPATCH_R3_STRIPPED_SPEC_VECTORS"
	r3StoredRankSwitch = "DISPATCH_R3_RANK_ON_STORED_VECTORS"
)

// r3Project is the project of the fixture's issues.
const r3Project = "RULE"

// r3Reader is the credential each statement of the test is bound to, as the route binds the
// acting person's (searchParameters.who): alice, who reads every search of the test.
var r3Reader = model.Actor{Kind: "user", ID: "alice"}

// r3KeywordTables are the keyword table, its cursor and its marks, whose rows the dump that A and
// B are restored from leaves out, so each of them is filled from no row.
var r3KeywordTables = []string{"search_text_versions", "search_text_versions_fill", "search_text_versions_spec"}

// r3Issue is an issue of the fixture: its title; the title a retitle gives it, written just before
// its spec's version retitledBefore (no retitle where retitle is empty); how many versions its
// spec has; and the markdown of each (spec, from 1). halved is the version that holds the halved
// spec instead (textversionstest.HalvedSpec), and differing the version whose stored document
// vector is written apart from the one its trigger makes, as an older trigger wrote 7.1 % of
// production's (textversionstest.WriteDifferingSpecVector): the trigger's vector less its first
// lexeme. Each is 0 where the issue holds none.
type r3Issue struct {
	title, retitle    string
	retitledBefore    int
	versions          int
	halved, differing int
	spec              func(version int) string
}

// r3Paragraphs is the markdown of paragraphs, the empty ones left out.
func r3Paragraphs(paragraphs ...string) string {
	return strings.Join(slices.DeleteFunc(paragraphs, func(p string) bool { return p == "" }), "\n\n") + "\n"
}

// r3When is paragraph where held, and the empty paragraph otherwise.
func r3When(held bool, paragraph string) string {
	if held {
		return paragraph
	}
	return ""
}

// r3Issues is the fixture's six issues, RULE-1 to RULE-6 in order: one retitled between its spec's
// versions 2 and 3, whose spec starts with a word that makes a phrase with the last word of its
// first title; one with the halved spec at version 2, a word only its first version holds and one
// only its later versions hold; one whose version 3's stored document vector differs; one whose
// specs hold the tokens of r3ShapeQueries (paths whose words a quote and a doubled quote split,
// URLs, an email address, a key and the rest); one whose title's words stand next to each other
// only in its spec; and one whose title holds a word no other text does and whose spec holds a
// word comments hold too.
var r3Issues = []r3Issue{
	{title: "Wombat census of the eastern ridge", retitle: "Wombat census of the eastern ridge, counted twice", retitledBefore: 3, versions: 7,
		spec: func(v int) string {
			return r3Paragraphs(
				"Survey teams walk the ridge at dawn and count each wombat burrow.",
				fmt.Sprintf("The census tally of round %d is kept on the shared sheet.", v),
				r3When(v >= 3, "The quick brown fox was seen near the second burrow."),
				r3When(v <= 4, "Mark every collapsed burrow in chalk."),
				r3When(v >= 6, "Over the lazy dog's objections, the team counts again."))
		}},
	{title: "Map the gum trees along the creek", versions: 7, halved: 2,
		spec: func(v int) string {
			return r3Paragraphs(
				r3When(v == 1, "The eucalyptus stands line the north bank."),
				"Each tree gets a numbered tag.",
				r3When(v >= 3, "The survey crew logs each girth and height."),
				r3When(v >= 4, "Walkers with a lazy dog keep to the path."),
				r3When(v >= 5, "A kookaburra nests in tree fourteen."),
				r3When(v >= 6, "The red fox den sits under tree nine."))
		}},
	{title: "Inspect the lazy dog kennels", versions: 6, differing: 3,
		spec: func(v int) string {
			return r3Paragraphs(
				"The quick brown fox jumps over the lazy dog.",
				"Each kennel is checked for drafts.",
				r3When(v == 2 || v == 3, "Kennel four needs a new latch."),
				r3When(v >= 3, "The census of the dogs is due in spring."),
				r3When(v >= 4, "The latch of kennel four was fixed."),
				r3When(v >= 5, "A red fox was seen near kennel two."),
				r3When(v >= 6, "The lazy dog sleeps through every inspection."))
		}},
	{title: "Rewrite the link checker", versions: 6,
		spec: func(v int) string {
			return r3Paragraphs(
				"The checker keeps example.com/it's and x.org/o'neil''s as written.",
				r3When(v <= 3, "O'Brien wrote the first parser."),
				r3When(v >= 2, `It follows http://example.com/a'b''c and example.com/a\b'c without escaping them.`),
				r3When(v >= 3, "Reports go to user@example.com, and the service answers at dispatch.example.com."),
				r3When(v >= 4, "Track it under INFRA-7359 with the fox-cat fixtures."),
				r3When(v >= 5, "Café naïve spellings stay as written, and version 3.14 v2.0 parses them."),
				r3When(v >= 6, "Don't stop at the first a-b c token."))
		}},
	{title: "Keys rotate before the signing audit", versions: 6,
		spec: func(v int) string {
			paragraphs := []string{"Each region's audit confirms that the signing keys rotate on time."}
			for region := 2; region <= v; region++ {
				paragraphs = append(paragraphs, fmt.Sprintf("Region %d rotated its keys in week %d.", region, region+3))
			}
			return r3Paragraphs(paragraphs...)
		}},
	{title: "Marsupial tracking collars", versions: 6,
		spec: func(v int) string {
			return r3Paragraphs(
				"Fit each quokka with a light collar.",
				r3When(v <= 2, "The quick brown fox avoids the traps."),
				r3When(v >= 2, "The wombat census team shares the receivers."),
				r3When(v >= 3, "A red fox chewed the third collar."),
				r3When(v >= 4, "Patrols with a lazy dog scare the quokka off."),
				r3When(v >= 5, "The quick brown fox came back for the bait."))
		}},
}

// r3ShapeQueries are queries of the shapes websearch_to_tsquery writes: words, an or, negated
// words and phrases, quoted phrases, a phrase under two negations, tokens its parser splits into a
// phrase (a quote, a hyphenated word, a key, and paths and URLs that hold quotes or a backslash),
// a host, stop words alone, accented words, numbers and versions, the marks of a weight and of a
// prefix, which it reads as no operator, parentheses, an email address, and two phrases joined by
// an or beside a negated one.
var r3ShapeQueries = []string{
	`wombat`,
	`wombat census`,
	`wombat or census`,
	`-wombat`,
	`"wombat census"`,
	`"over the lazy dog"`,
	`-"quick brown"`,
	`fox -"quick brown"`,
	`fox or -"quick brown"`,
	`--"quick brown"`,
	`o'brien`,
	`fox-cat`,
	`INFRA-7359`,
	`dispatch.example.com`,
	`the of and`,
	`-wombat -census`,
	`"quick brown" "lazy dog"`,
	`example.com/it's`,
	`x.org/o'neil''s`,
	`http://example.com/a'b''c`,
	`example.com/a\b'c`,
	`don't stop`,
	`café naïve`,
	`3.14 v2.0`,
	`a:b c:*`,
	`(wombat census)`,
	`"a-b c"`,
	`user@example.com`,
	`"quick brown" or "lazy dog" -"red fox"`,
}

// r3ExtraQueries are the queries the test reads beside r3ShapeQueries, each a case of this fixture
// (r3Issues and r3World.writeRound) that those queries do not hold.
var r3ExtraQueries = []string{
	"marsupial",        // a word only in a title, RULE-6's
	"eucalyptus",       // a word only in an early spec version, RULE-2's first
	"kookaburra",       // a word only in a later one, RULE-2's fifth and after
	"marsupial quokka", // two words, one in RULE-6's title and one in its spec
	`"signing keys"`,   // a phrase of two of RULE-5's title words, which stand next to each other only in its spec
	`"ridge survey"`,   // a phrase across the end of RULE-1's first title and the start of its spec
	"dingo",            // a word of an edited message's old body
	"platypus",         // a word of an ask
	"quokka",           // a word that ranks issues and comments together
}

// r3RouteQueries are the queries that go through the search route's own request too, at the
// first, the middle and the last cut.
var r3RouteQueries = []string{"wombat", `"ridge survey"`, `"signing keys"`, "eucalyptus", "dingo", "quokka"}

// r3Queries is the test's query list: r3ShapeQueries, then r3ExtraQueries.
func r3Queries() []string {
	return slices.Concat(r3ShapeQueries, r3ExtraQueries)
}

// r3World is the database the fixture is written into, W, with the server that writes it, and what
// the fixture wrote that its later rounds name: each issue's key and spec, and each post.
type r3World struct {
	searchAtCutWorld
	deps                          Deps
	keys, specs                   []string
	firstComments, messages, asks []string
}

// newR3World starts the server on a new database whose keyword table computes its reach with
// asOfReachMargin.
func newR3World(t *testing.T) *r3World {
	t.Helper()
	database := storetest.Open(t)
	database.TextVersionsReachMargin = asOfReachMargin
	handler, _, deps, served := newRegisteredTestServer(t, testServerOptions{store: database})
	count := len(r3Issues)
	return &r3World{searchAtCutWorld: searchAtCutWorld{handler: handler, database: database, served: served}, deps: deps,
		keys: make([]string, count), specs: make([]string, count), firstComments: make([]string, count),
		messages: make([]string, count), asks: make([]string, count)}
}

// r3Rounds is how many rounds the fixture is written in (r3World.writeRound), and r3Half the
// rounds written before C's first fill and sweep.
const (
	r3Rounds = 7
	r3Half   = 4
)

// r3Database is one of the four databases the test reads at each cut, with a server on it for the
// route's own requests.
type r3Database struct {
	name  string
	world *searchAtCutWorld
}

// r3Cut is a cut the test reads at: the time of an event, at which the versions it started hold,
// and the newest event at that time.
type r3Cut struct {
	cut   asof.Cut
	event int64
}

// r3Query is one query as the route reads it at a cut (runSearch): whether it sends a statement at
// all (a query that names no issue's key and whose tsquery has no node sends none), whether the
// statement ranks each post kind first (searchParameters.ranksFirstAtACut), and its arguments.
type r3Query struct {
	text       string
	sent       bool
	ranksFirst bool
	arguments  []any
}

// r3AtCut is what one database answered at one cut: TextVersionsAt's refusal of the cut, or each
// query's answer, nil for a query the route sends no statement for.
type r3AtCut struct {
	refused error
	answers []*statementAnswer
}

// r3CountSent is how many of queries send a statement.
func r3CountSent(queries []r3Query) int {
	sent := 0
	for _, query := range queries {
		if query.sent {
			sent++
		}
	}
	return sent
}

// r3Cuts is the cut at the time of each event of database's log, in order, each with the newest
// event at it.
func r3Cuts(t *testing.T, database *store.Store) []r3Cut {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `select created_at, max(id) from events group by created_at order by created_at`)
	if err != nil {
		t.Fatalf("read the events' times: %v", err)
	}
	cuts, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (r3Cut, error) {
		var at time.Time
		var cut r3Cut
		err := row.Scan(&at, &cut.event)
		cut.cut = asof.CutAt(at)
		return cut, err
	})
	if err != nil || len(cuts) == 0 {
		t.Fatalf("read the events' times: %v, %d cuts", err, len(cuts))
	}
	return cuts
}

// requireR3Specials fails t unless B's sweep kept whole the fixture's halved spec version and its
// differing one, which the rule must not narrow, so the fixture holds both.
func requireR3Specials(t *testing.T, w *r3World, b *store.Store) {
	t.Helper()
	for n, issue := range r3Issues {
		for _, version := range []int{issue.halved, issue.differing} {
			if version == 0 {
				continue
			}
			var marks []string
			if err := b.Pool.QueryRow(t.Context(), `
				select coalesce(array_agg(coalesce(s.spec_vector, 'none') order by v.event_seq), '{}')
				  from public.search_text_versions v
				  left join public.search_text_versions_spec s on s.id = v.id and s.event_seq = v.event_seq
				 where v.kind = 'issue' and v.id = $1 and v.spec_artifact_id = $2::uuid and v.spec_version = $3`,
				w.keys[n], w.specs[n], version).Scan(&marks); err != nil {
				t.Fatalf("read the marks of %s's spec version %d: %v", w.keys[n], version, err)
			}
			if len(marks) == 0 || slices.ContainsFunc(marks, func(mark string) bool { return mark != "row" }) {
				t.Fatalf("%s's rows of spec version %d, which the sweep must keep whole, are marked %v on B; want 'row'", w.keys[n], version, marks)
			}
		}
	}
}

// r3Strip is r3StrippedSwitch's rule on database: each issue row marked 'version' stores its whole
// vector stripped of its positions and is marked 'row', in one statement.
func r3Strip(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `
		with stripped as (
		  update public.search_text_versions v set search = strip(v.search)
		    from public.search_text_versions_spec s
		   where s.spec_vector = 'version' and v.kind = 'issue' and v.id = s.id and v.event_seq = s.event_seq
		  returning v.id, v.event_seq)
		update public.search_text_versions_spec s set spec_vector = 'row', spec_vector_bytes = null
		  from stripped x where s.id = x.id and s.event_seq = x.event_seq`); err != nil {
		t.Fatalf("narrow the replaced spec versions with no copy of their positions (%s): %v", r3StrippedSwitch, err)
	}
}

// r3Served starts a server on database for the route's own requests.
func r3Served(t *testing.T, database *store.Store) *searchAtCutWorld {
	t.Helper()
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{store: database})
	return &searchAtCutWorld{handler: handler, database: database, served: served}
}

// r3ReadQueries reads each query of r3Queries as the route reads it at a cut (runSearch): the keys
// it names (searchOwnIssueKeys), and, where it names none, the numnode of its tsquery and whether
// any plain word of it gives a lexeme, in the statement runSearch sends, which decide whether a
// statement is sent and whether it ranks each post kind first.
func r3ReadQueries(t *testing.T, w *r3World) []r3Query {
	t.Helper()
	ctx := t.Context()
	var queries []r3Query
	for _, text := range r3Queries() {
		reading := readSearchQuery(text)
		parameters := searchParameters{text: text, limit: searchDefaultLimit, keywordsOnly: true, reading: &reading, who: r3Reader, viewer: everyProjectViewer}
		keys, err := w.served.searchOwnIssueKeys(ctx, text, parameters.numberScope())
		if err != nil {
			t.Fatalf("resolve the keys %q names: %v", text, err)
		}
		parameters.ownKeys = keys
		query := r3Query{text: text, sent: true}
		if len(keys) == 0 {
			var nodes int
			var lexemes bool
			if err := w.database.Pool.QueryRow(ctx,
				"select numnode(websearch_to_tsquery('english', "+searchWebsearchText+")), exists (select from unnest($2::text[]) w where numnode(plainto_tsquery('english', w)) > 0)",
				text, parameters.queryReading().words).Scan(&nodes, &lexemes); err != nil {
				t.Fatalf("read the nodes of %q: %v", text, err)
			}
			parameters.stopWordsOnly = !lexemes
			query.sent = nodes > 0
		}
		query.ranksFirst, query.arguments = parameters.ranksFirstAtACut(), searchQueryArguments(t.Context(), parameters)
		queries = append(queries, query)
	}
	return queries
}

// r3AnswersOn answers each query at each cut on database, as the route builds the statement there:
// the relation at the cut from database's own TextVersionsAt, and searchAsOfQuery for each query's
// ranksFirstAtACut, bound to the cut (asof.Bind) as the store binds a statement at a cut. With
// storedRank the statements rank on match_search (r3RankOnStored).
func r3AnswersOn(ctx context.Context, database *store.Store, cuts []r3Cut, queries []r3Query, storedRank bool) ([]r3AtCut, error) {
	answered := make([]r3AtCut, len(cuts))
	for index, at := range cuts {
		versions, err := database.TextVersionsAt(ctx, at.cut.Time())
		if err != nil {
			answered[index].refused = err
			continue
		}
		bound := map[bool]string{}
		for _, ranksFirst := range []bool{true, false} {
			statement := searchAsOfQuery(versions, ranksFirst, 0)
			if storedRank {
				if statement, err = r3RankOnStored(statement); err != nil {
					return nil, err
				}
			}
			if bound[ranksFirst], err = asof.Bind(statement, at.cut); err != nil {
				return nil, fmt.Errorf("bind the statement at the cut %s: %w", at.cut, err)
			}
		}
		answers, err := r3AnswersAt(ctx, database, bound, queries)
		if err != nil {
			return nil, fmt.Errorf("at the cut %s, of event %d: %w", at.cut, at.event, err)
		}
		answered[index].answers = answers
	}
	return answered, nil
}

// r3Statements names the two statements of a cut (r3AnswersAt), by the ranksFirst each is built
// for, as they are prepared on a database's connection.
var r3Statements = map[bool]string{true: "r3_ranking_first", false: "r3_reading_whole"}

// r3AnswersAt runs each query's statement of bound (by its ranksFirst) on database, all of them in
// one read-only transaction under the settings the route runs its statement under
// (searchScanSettings over searchKeywordScan), each setting in an Exec of its own as at a cut.
//
// The text holds its cut, so each statement is planned for its own cut, and the planning is the
// statement's cost here: on the pod's PostgreSQL 18.7, EXPLAIN (ANALYZE, SUMMARY) of
// a cut's statement on B read 37 to 66 ms of planning and 1.3 to 8.7 ms of execution, and the
// test, sending each statement as the store sends a bound one (pgx.QueryExecModeCacheDescribe,
// planned at each run), ran its statements for 6 m 29 s. So each of the cut's two statements is
// prepared once on the transaction's connection and runs under its generic plan
// (searchGenericPlanSetting), planned once for all the cut's queries, and both are deallocated
// before the next cut, so a connection keeps no plan of a cut it has passed. An answer does not
// depend on the plan, and the four databases run under the same one. A cut costs its settings'
// round trips and its two prepares once, and each statement one.
func r3AnswersAt(ctx context.Context, database *store.Store, bound map[bool]string, queries []r3Query) ([]*statementAnswer, error) {
	tx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, fmt.Errorf("begin the statements' transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	for _, setting := range append(searchScanSettings(searchKeywordScan, searchStatementBound), searchGenericPlanSetting) {
		if _, err := tx.Exec(ctx, setting); err != nil {
			return nil, fmt.Errorf("%s: %w", setting, err)
		}
	}
	for ranksFirst, statement := range bound {
		if _, err := tx.Prepare(ctx, r3Statements[ranksFirst], statement); err != nil {
			return nil, fmt.Errorf("prepare the statement %s: %w", r3Statements[ranksFirst], err)
		}
		defer func() { _ = tx.Conn().Deallocate(context.WithoutCancel(ctx), r3Statements[ranksFirst]) }()
	}
	answers := make([]*statementAnswer, len(queries))
	for index, query := range queries {
		if !query.sent {
			continue
		}
		rows, err := tx.Query(ctx, r3Statements[query.ranksFirst], query.arguments...)
		if err != nil {
			return nil, fmt.Errorf("the query %q: %w", query.text, err)
		}
		answer := &statementAnswer{rows: []string{}}
		for rows.Next() {
			if err := answer.read(rows); err != nil {
				rows.Close()
				return nil, fmt.Errorf("the query %q: read a row: %w", query.text, err)
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, fmt.Errorf("the query %q: %w", query.text, err)
		}
		answers[index] = answer
	}
	return answers, nil
}

// r3RankOnStored is statement with each keyword arm's match ranked on the vector its row stores
// (match_search) in place of its whole vector (search): each select of text_matched ranks on
// match_search, and each select's subquery carries match_search beside search for the select over
// it to rank on (searchAsOfVersions). It is r3StoredRankSwitch's statement, and refuses a
// statement that does not hold the subqueries' columns twice and text_matched's rank twice.
func r3RankOnStored(statement string) (string, error) {
	carried := "v.search from text_versions v"
	ranked := searchKeywordRank("v.search") + " as r\n"
	if strings.Count(statement, carried) != 2 || strings.Count(statement, ranked) != 2 {
		return "", fmt.Errorf("the keyword statement does not hold %q twice and %q twice, which %s rewrites (searchAsOfVersions)", carried, ranked, r3StoredRankSwitch)
	}
	statement = strings.ReplaceAll(statement, carried, "v.search, v.match_search from text_versions v")
	return strings.ReplaceAll(statement, ranked, searchKeywordRank("v.match_search")+" as r\n"), nil
}

// r3IssueVersionsAt is, of B's issue versions at cut, the items ("issue/<key>") whose version there
// is narrowed (marked 'version') and those whose version there is the issue's latest.
func r3IssueVersionsAt(t *testing.T, b *store.Store, cut asof.Cut) (narrowed, latest map[string]bool) {
	t.Helper()
	rows, err := b.Pool.Query(t.Context(), `
		select v.id,
		       coalesce((select s.spec_vector = 'version' from public.search_text_versions_spec s
		                  where s.id = v.id and s.event_seq = v.event_seq), false),
		       not exists (select from public.search_text_versions l
		                    where l.kind = 'issue' and l.id = v.id and l.event_seq > v.event_seq)
		  from `+(store.TextVersions{Cut: cut.Time()}).SQL()+` v
		 where v.kind = 'issue'`)
	if err != nil {
		t.Fatalf("read B's issue versions at the cut %s: %v", cut, err)
	}
	defer rows.Close()
	narrowed, latest = map[string]bool{}, map[string]bool{}
	for rows.Next() {
		var key string
		var isNarrowed, isLatest bool
		if err := rows.Scan(&key, &isNarrowed, &isLatest); err != nil {
			t.Fatalf("read B's issue versions at the cut %s: %v", cut, err)
		}
		narrowed["issue/"+key], latest["issue/"+key] = isNarrowed, isLatest
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read B's issue versions at the cut %s: %v", cut, err)
	}
	return narrowed, latest
}

// r3RouteAnswer is the search route's keyword answer to query at cut on world, as alice, each
// member of its body as Go syntax but the two each request makes its own: search_id, the record
// the search stored, and took_ms. Dispatch-As-Of-Absent's pointers are a member of their own.
func r3RouteAnswer(t *testing.T, world *searchAtCutWorld, query string, cut asof.Cut) map[string]string {
	t.Helper()
	answer := world.searchAt(t, keywords(query), cut)
	members := map[string]string{"Dispatch-As-Of-Absent": strings.Join(answer.absent, ",")}
	for name, value := range answer.raw {
		if name == "search_id" || name == "took_ms" {
			continue
		}
		members[name] = fmt.Sprintf("%#v", value)
	}
	return members
}

// r3RestoreTools are the paths of the pg_dump and the pg_restore the restore runs, one pair from
// one place (requireR3RestoreTools).
type r3RestoreTools struct {
	dump, restore string
}

// r3PostgresLibraries holds a directory <major>/bin for each major of PostgreSQL's client that
// Debian's and Ubuntu's postgresql-client-<major> installed, each with its pg_dump and pg_restore.
const r3PostgresLibraries = "/usr/lib/postgresql"

// requireR3RestoreTools answers the pg_dump and the pg_restore the restore runs, both of the
// server's major version or later, which a dump of the server needs ("pg_dump N dumps servers
// <= N", packages/envoy/deploy/scripts/autodeploy.sh). It takes the two PATH gives where both run
// and print such a major, else the two of the newest r3PostgresLibraries/<major>/bin where both
// run and print such a major: PATH can give an older major first, as on CI's runner, whose
// /usr/bin/pg_dump, postgresql-common's pg_wrapper, printed 16.16 after
// postgresql-client-18 installed its two in /usr/lib/postgresql/18/bin. It logs the two it takes,
// with their versions, and where no pair is it fails t, naming each pair it tried, with what each
// tool printed for --version or why it did not run, and the server's version.
func requireR3RestoreTools(t *testing.T, database *store.Store) r3RestoreTools {
	t.Helper()
	var serverVersion string
	if err := database.Pool.QueryRow(t.Context(), `show server_version_num`).Scan(&serverVersion); err != nil {
		t.Fatalf("read the server's version: %v", err)
	}
	number, err := strconv.Atoi(serverVersion)
	if err != nil {
		t.Fatalf("the server's version %q is no number: %v", serverVersion, err)
	}
	serverMajor := number / 10000
	major := regexp.MustCompile(`\(PostgreSQL\) (\d+)`)
	// version answers the tool at path and what it prints for --version, or why it does not run,
	// and whether it runs and prints a major of the server's or later.
	version := func(path string) (string, bool) {
		output, err := exec.CommandContext(t.Context(), path, "--version").Output()
		if err != nil {
			return fmt.Sprintf("%s, none that runs (%v)", path, err), false
		}
		printed := strings.TrimSpace(string(output))
		found := major.FindStringSubmatch(printed)
		if found == nil {
			return fmt.Sprintf("%s %q", path, printed), false
		}
		toolMajor, _ := strconv.Atoi(found[1])
		return fmt.Sprintf("%s %q", path, printed), toolMajor >= serverMajor
	}
	var tried []string
	// take answers whether both of tools run and print a major of the server's or later, and
	// logs them where they do; where they do not, it adds them to tried, as from's pair.
	take := func(from string, tools r3RestoreTools) bool {
		dump, dumpFits := version(tools.dump)
		restore, restoreFits := version(tools.restore)
		if dumpFits && restoreFits {
			t.Logf("the restore runs %s and %s, from %s, for a server of %d (server_version_num %d)",
				dump, restore, from, serverMajor, number)
			return true
		}
		tried = append(tried, fmt.Sprintf("%s gives %s and %s", from, dump, restore))
		return false
	}

	// A tool PATH does not give stays its bare name, which fails to run with exec.LookPath's error.
	onPath := func(tool string) string {
		if path, err := exec.LookPath(tool); err == nil {
			return path
		}
		return tool
	}
	if tools := (r3RestoreTools{dump: onPath("pg_dump"), restore: onPath("pg_restore")}); take("PATH", tools) {
		return tools
	}
	entries, err := os.ReadDir(r3PostgresLibraries)
	if err != nil {
		tried = append(tried, fmt.Sprintf("%s gives none (%v)", r3PostgresLibraries, err))
	}
	var majors []int
	for _, entry := range entries {
		if libraryMajor, err := strconv.Atoi(entry.Name()); err == nil {
			majors = append(majors, libraryMajor)
		}
	}
	slices.Sort(majors)
	slices.Reverse(majors)
	for _, libraryMajor := range majors {
		directory := filepath.Join(r3PostgresLibraries, strconv.Itoa(libraryMajor), "bin")
		tools := r3RestoreTools{dump: filepath.Join(directory, "pg_dump"), restore: filepath.Join(directory, "pg_restore")}
		if take(directory, tools) {
			return tools
		}
	}
	t.Fatalf("the restore needs a pg_dump and a pg_restore of the server's major version or later from one place, and none gives both: %s; for a server of %d (server_version_num %d)",
		strings.Join(tried, "; "), serverMajor, number)
	return r3RestoreTools{}
}

// r3Dump writes database whole, with tools' pg_dump, into a dump of pg_dump's custom format (-Fc)
// under t's own directory, the data of each of excludedData left out, and answers its path.
func r3Dump(t *testing.T, tools r3RestoreTools, database *store.Store, name string, excludedData ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name+".dump")
	arguments := []string{"--format=custom", "--file=" + path}
	for _, table := range excludedData {
		arguments = append(arguments, "--exclude-table-data=public."+table)
	}
	r3RunTool(t, tools.dump, database.Pool.Config().ConnString(), arguments...)
	return path
}

// r3Restore restores dump into a new database of the test's own (storetest.Empty: a file copy with
// JIT off, dropped when the test ends) with tools' pg_restore, and answers its connection string.
//
// The restore stops at its first error, writes no owner, and writes no comment: the new database
// is a copy of template1, which on a server can hold already an extension the dump creates, owned
// by another role, as the issue pods' test server holds vector, so the dump's COMMENT ON EXTENSION
// is refused to the role that restores it. No read reads a comment.
func r3Restore(t *testing.T, tools r3RestoreTools, dump string) string {
	t.Helper()
	target := storetest.Empty(t)
	r3RunTool(t, tools.restore, target, "--exit-on-error", "--no-owner", "--no-comments", dump)
	return target
}

// r3Open opens a store on databaseURL, a database r3Restore made or a copy of one, whose keyword
// table computes its reach with asOfReachMargin. what names the database in a failure.
func r3Open(t *testing.T, databaseURL, what string) *store.Store {
	t.Helper()
	database, err := store.Open(t.Context(), databaseURL)
	if err != nil {
		t.Fatalf("open the restored database %s: %v", what, err)
	}
	testcleanup.Add(t, database.Pool.Close)
	database.TextVersionsReachMargin = asOfReachMargin
	return database
}

// r3RunTool runs the pg_dump or pg_restore at the path tool, one requireR3RestoreTools answered,
// with arguments on the database databaseURL names, given as --dbname with no password and the
// password in PGPASSWORD for that one command, so no password is in a process's arguments. A
// failure names the tool by its path, the database's name and the tool's output, never the URL.
func r3RunTool(t *testing.T, tool, databaseURL string, arguments ...string) {
	t.Helper()
	parsed, err := url.Parse(databaseURL)
	if err != nil {
		// url.Parse's error can quote the URL's password, so none of it is printed.
		t.Fatalf("%s: the database URL does not parse", tool)
	}
	environment := os.Environ()
	if parsed.User != nil {
		if password, set := parsed.User.Password(); set {
			environment = append(environment, "PGPASSWORD="+password)
		}
		parsed.User = url.User(parsed.User.Username())
	}
	command := exec.CommandContext(t.Context(), tool, append([]string{"--dbname=" + parsed.String()}, arguments...)...)
	command.Env = environment
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("%s of the database %s: %v\n%s", tool, strings.TrimPrefix(parsed.Path, "/"), err, output)
	}
}

// awaitDocumentSettled waits until artifactID owes no settlement: its pending-settlement row is
// gone (documentOwesSettlement). Its one bound is the test binary's deadline (testwait.Until).
func awaitDocumentSettled(t *testing.T, database *store.Store, artifactID string) {
	t.Helper()
	testwait.Until(t, "the pending settlement of "+artifactID+" to be gone (owed at the last read)", func() (bool, bool) {
		owed := documentOwesSettlement(t, database, artifactID)
		return owed, !owed
	})
}
