//go:build testhooks

package search_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/textversions"
	"github.com/sjawhar/envoy/internal/dispatch/textversions/textversionstest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

const (
	r3StrippedSwitch   = "DISPATCH_R3_STRIPPED_SPEC_VECTORS"
	r3StoredRankSwitch = "DISPATCH_R3_RANK_ON_STORED_VECTORS"
)

const r3Project = "RULE"

var r3Reader = model.Actor{Kind: "user", ID: "alice"}

var r3KeywordTables = []string{"search_text_versions", "search_text_versions_fill", "search_text_versions_spec"}

type r3Issue struct {
	title, retitle    string
	retitledBefore    int
	versions          int
	halved, differing int
	spec              func(version int) string
}

func r3Paragraphs(paragraphs ...string) string {
	return strings.Join(slices.DeleteFunc(paragraphs, func(p string) bool { return p == "" }), "\n\n") + "\n"
}

func r3When(held bool, paragraph string) string {
	if held {
		return paragraph
	}
	return ""
}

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

var r3ExtraQueries = []string{
	"marsupial",
	"eucalyptus",
	"kookaburra",
	"marsupial quokka",
	`"signing keys"`,
	`"ridge survey"`,
	"dingo",
	"platypus",
	"quokka",
}

var r3RouteQueries = []string{"wombat", `"ridge survey"`, `"signing keys"`, "eucalyptus", "dingo", "quokka"}

func r3Queries() []string {
	return slices.Concat(r3ShapeQueries, r3ExtraQueries)
}

type r3World struct {
	searchAtCutWorld
	deps                          core.Deps
	keys, specs                   []string
	firstComments, messages, asks []string
}

func newR3World(t *testing.T) *r3World {
	t.Helper()
	database := storetest.Open(t)
	database.TextVersionsReachMargin = apitest.AsOfReachMargin
	handler, _, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Store: database})
	count := len(r3Issues)
	return &r3World{searchAtCutWorld: searchAtCutWorld{handler: handler, database: database, served: served}, deps: deps,
		keys: make([]string, count), specs: make([]string, count), firstComments: make([]string, count),
		messages: make([]string, count), asks: make([]string, count)}
}

const (
	r3Rounds = 7
	r3Half   = 4
)

func (w *r3World) writeRound(t *testing.T, round int) {
	t.Helper()
	if round == 0 {
		apitest.AsOfWrite(t, w.handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": r3Project, "name": "The spec vector rule"}, "alice")
	}
	for n, issue := range r3Issues {
		if round == 0 {
			created := apitest.AsOfIssue(t, w.handler, map[string]any{"project": r3Project, "title": issue.title, "spec": issue.spec(1)})
			w.keys[n], w.specs[n] = created.Key, created.PrimaryArtifactID
			continue
		}
		key, version := w.keys[n], round+1
		if issue.retitle != "" && issue.retitledBefore == version {
			apitest.WantStatus(t, "retitle "+key, apitest.DispatchRequest(t, w.handler, http.MethodPatch, "/api/v1/issues/"+key,
				map[string]any{"title": issue.retitle}, "alice"), http.StatusOK)
		}
		if version <= issue.versions {
			w.writeSpecVersion(t, n, version)
		}
		plot := n + 1
		switch round {
		case 1:
			w.firstComments[n] = apitest.CreateThreadComment(t, w.handler, key, map[string]any{"body": fmt.Sprintf("A wombat burrow by fence %d.", plot)}, "alice").ID
		case 2:
			w.messages[n] = apitest.CreateIssueMessage(t, w.handler, key, map[string]any{"body": fmt.Sprintf("The dingo tracks reached plot %d.", plot)}, "alice").ID
		case 3:
			w.asks[n] = apitest.DecodeBody[model.Ask](t, apitest.WantStatus(t, "ask on "+key, apitest.SessionRequest(t, w.handler, http.MethodPost, "/api/v1/issues/"+key+"/asks", map[string]any{
				"question": fmt.Sprintf("Should the platypus count at plot %d wait for the flood?", plot),
				"options":  []map[string]string{{"label": "Yes"}, {"label": "No"}},
				"actor":    apitest.SessionActor(),
			}), http.StatusCreated)).ID
		case 4:
			body := fmt.Sprintf("The census forms of plot %d are in, and the quick brown fox stayed away.", plot)
			if plot%2 == 0 {
				body += " The quokka came back."
			}
			apitest.CreateThreadComment(t, w.handler, key, map[string]any{"body": body}, "alice")
		case 5:
			apitest.RequireEdit(t, "edit the first comment on "+key, apitest.EditCommentAs(t, w.handler, w.firstComments[n],
				fmt.Sprintf("A burrow by fence %d, which the wombat left to a quokka.", plot), nil, nil))
		case 6:
			apitest.EditIssueMessage(t, w.handler, w.messages[n], fmt.Sprintf("The tracks reached plot %d before noon.", plot), "alice")
			apitest.WantStatus(t, "edit the ask on "+key, apitest.SessionRequest(t, w.handler, http.MethodPatch, "/api/v1/asks/"+w.asks[n], map[string]any{
				"question": fmt.Sprintf("Should the platypus count at plot %d wait until the flood ends?", plot),
				"actor":    apitest.SessionActor(),
			}), http.StatusOK)
		}
	}
}

func (w *r3World) writeSpecVersion(t *testing.T, n, version int) {
	t.Helper()
	issue := r3Issues[n]
	markdown := issue.spec(version)
	if version == issue.halved {
		markdown = textversionstest.HalvedSpec()
	}
	apitest.AwaitOwingNothingOn(t, w.database, w.specs[n])
	written := textversionstest.WrittenIssue{N: n + 1, Key: w.keys[n], Title: issue.title, Artifact: w.specs[n]}
	textversionstest.Commit(t, w.database, func(tx pgx.Tx) {
		event := written.InsertVersion(t, tx, version, markdown)
		if version == issue.differing {
			textversionstest.WriteDifferingSpecVector(t, tx, textversionstest.SpecVersion{Issue: w.keys[n], Artifact: w.specs[n], Number: version})
		}
		textversionstest.AppendEvents(t, tx, w.deps.Events, event)
	})
}

type r3Database struct {
	name  string
	world *searchAtCutWorld
}

type r3Cut struct {
	cut   asof.Cut
	event int64
}

type r3Query struct {
	text       string
	sent       bool
	ranksFirst bool
	arguments  []any
}

type r3AtCut struct {
	refused error
	answers []r3Answer
}

type r3Answer struct {
	rows  []string
	items []string
}

func (a *r3Answer) Read(row pgx.CollectableRow) error {
	values, err := row.Values()
	if err != nil {
		return err
	}
	var total, reachable int64
	columns := make([]any, len(values))
	columns[0], columns[1] = &total, &reachable
	if err := row.Scan(columns...); err != nil {
		return fmt.Errorf("read the row's total and reachable counts: %w", err)
	}
	a.rows = append(a.rows, fmt.Sprint(values...))
	if values[2] == nil && values[14] == nil {
		return nil
	}
	kind, kindOK := values[2].(string)
	id, idOK := values[14].(string)
	if !kindOK || !idOK {
		return fmt.Errorf("read the row's kind and id: %T and %T", values[2], values[14])
	}
	a.items = append(a.items, kind+"/"+id)
	return nil
}

// TestAPastTimeSearchAnswersTheSameWithTheSpecVectorStoredOnce holds R3 under the rule: a search
// at a past time answers the same items in the same order at every cut
// it answers with every row whole, on a table the keyword fill's background pass narrowed, on one
// it narrowed twice over a log that grew between, and on a restore of the whole database.
//
// The fixture is written into a database W (r3World.writeRound): six issues of six or seven spec
// versions (r3Issues), each with two comments, one of them edited, a message, edited, and an ask,
// edited. Four databases hold it:
//
//   - A, filled with no sweep: every row whole, as the table is today. It is restored from a dump
//     of W that holds no row of the keyword table, its cursor or its marks (r3KeywordTables), B is
//     a file copy of it made before either is filled, and each is filled from no row.
//   - B, filled and then swept to its end (textversions.SweepToEnd).
//   - C, W itself: filled and swept after r3Half of its rounds, then filled to its end and swept
//     again, so a version the second half replaced is narrowed by the second sweep.
//   - D, B dumped with pg_dump -Fc and restored with pg_restore into a new database: the whole
//     database, artifact_versions with it, since a narrowed row gives its whole vector back only
//     from the artifact_versions.search it names, which a restore must bring with it.
//
// Each issue's last version stays its latest, whole, so a cut between an issue's first and last
// versions reaches a version B, C and D hold narrowed, and a cut after its last version the whole
// latest one. The four databases differ in their issue rows alone, and each row is ranked by
// itself, so a version whose answers agree at one cut agrees at every cut that reads it: the cuts
// are the fewest that read each issue version of A (r3Cuts), the log's last among them, and the
// test requires each of those versions in an answer of A. Both lists come from A, which no sweep
// touches, so a version that B lost is still read.
// At each cut and for each query of the list (r3Queries), the test builds the keyword statement at
// that cut as the route builds it on each database (TextVersionsAt, then searchAsOfQuery with
// ranksFirstAtACut as the route reads it), and runs it there. B, C and D must answer every row A
// answers, in A's order, and answer wherever A answers. The test counts the (cut, query) pairs
// whose answer on A holds an issue whose version at the cut B holds narrowed, and those whose
// answer holds an issue's whole latest version, and requires both above zero. Six of the queries
// (r3RouteQueries), at the first, the middle and the last cut, also go to each database through the
// search route with as_of, and must answer there what they answer on A.
//
// The restore runs a pg_dump and a pg_restore of the server's major version or later, the two PATH
// gives where both are, else the two of the newest /usr/lib/postgresql/<major>/bin that holds both,
// and the test fails, naming each pair it tried and the server's version, where none gives both
// (storetest.RequireClients). The two switches r3StrippedSwitch and r3StoredRankSwitch make it fail,
// naming the query and the cut.
// If this test fails because it is brittle, delete it.
func TestAPastTimeSearchAnswersTheSameWithTheSpecVectorStoredOnce(t *testing.T) {
	t.Parallel()
	began := time.Now()
	ctx := t.Context()
	stripped, storedRank := os.Getenv(r3StrippedSwitch) == "1", os.Getenv(r3StoredRankSwitch) == "1"
	w := newR3World(t)
	clients := storetest.RequireClients(t, w.database)

	for round := range r3Half {
		w.writeRound(t, round)
	}
	w.Settle(t)
	apitest.FillTextVersions(t, w.database)
	firstSweep, err := textversions.SweepToEnd(ctx, w.database)
	if err != nil {
		t.Fatalf("C's first sweep: %v", err)
	}
	for round := r3Half; round < r3Rounds; round++ {
		w.writeRound(t, round)
	}
	w.Settle(t)
	last := r3LastCut(t, w.database)
	written := time.Since(began)
	apitest.FillTextVersionsPast(t, w.database, last.cut)
	secondSweep, err := textversions.SweepToEnd(ctx, w.database)
	if err != nil {
		t.Fatalf("C's second sweep: %v", err)
	}
	if firstSweep.Narrowed == 0 || secondSweep.Narrowed == 0 {
		t.Fatalf("C's first sweep did %+v and its second %+v; want each to narrow a version, the second one the second half replaced", firstSweep, secondSweep)
	}

	keywordless := clients.Restore(t, clients.Dump(t, w.database, r3KeywordTables...))
	copied := storetest.CopyOf(t, keywordless)
	a, b := r3Open(t, keywordless, "A"), r3Open(t, copied, "B")
	apitest.FillTextVersionsPast(t, a, last.cut)
	apitest.FillTextVersionsPast(t, b, last.cut)
	swept, err := textversions.SweepToEnd(ctx, b)
	if err != nil {
		t.Fatalf("B's sweep: %v", err)
	}
	if swept.Narrowed == 0 || swept.KeptWhole == 0 || swept.Left != 0 {
		t.Fatalf("B's sweep did %+v; want rows narrowed and rows kept whole, and none left", swept)
	}
	requireR3Specials(t, w, b)
	cuts := r3Cuts(t, a, last)
	if stripped {
		r3Strip(t, b)
		r3Strip(t, w.database)
	}
	d := r3Open(t, clients.Restore(t, clients.Dump(t, b)), "D")
	built := time.Since(began)

	trace := &testserver.SpeedTrace{Settings: true}
	tracedB := &store.Store{Pool: storetest.Traced(t, b.Pool, trace, nil)}
	tracedB.FileSearch = b.FileSearch
	tracedB.TextVersionsReachMargin = b.TextVersionsReachMargin
	servedB := r3Served(t, tracedB)
	servedB.database = b
	databases := []r3Database{
		{"A (filled, no sweep)", r3Served(t, a)},
		{"B (filled and swept)", servedB},
		{"C (filled and swept at half its events, then at its end)", &w.searchAtCutWorld},
		{"D (B dumped with pg_dump -Fc and restored with pg_restore)", r3Served(t, d)},
	}
	for _, database := range databases {
		if err := testdb.ExecSetupMaintenance(ctx, database.world.database.Pool, "analyze"); err != nil {
			t.Fatalf("analyze %s: %v", database.name, err)
		}
	}
	queries := r3ReadQueries(t, w)
	t.Logf("the fixture: %d cuts, the last at event %d; C's first sweep %+v, its second %+v; B's sweep %+v; %d queries, %d of them sending a statement",
		len(cuts), last.event, firstSweep, secondSweep, swept, len(queries), r3CountSent(queries))

	statementsFrom := time.Now()
	answered := make([][]r3AtCut, len(databases))
	failures := make([]error, len(databases))
	var running sync.WaitGroup
	for index, database := range databases {
		running.Go(func() {
			answered[index], failures[index] = r3AnswersOn(ctx, database.world.database, cuts, queries, storedRank)
		})
	}
	running.Wait()
	for index, err := range failures {
		if err != nil {
			t.Fatalf("%s: %v", databases[index].name, err)
		}
	}
	statementsRan := time.Since(statementsFrom)

	mismatches, statements := 0, 0
	for index, at := range cuts {
		whole := answered[0][index]
		for other := 1; other < len(databases); other++ {
			got := answered[other][index]
			switch {
			case whole.refused != nil:
				continue
			case got.refused != nil:
				mismatches++
				t.Errorf("at the cut %s, of event %d, %s refused the cut A answers: %v", at.cut, at.event, databases[other].name, got.refused)
				continue
			}
			for q, query := range queries {
				if !query.sent {
					continue
				}
				statements++
				if want, have := whole.answers[q], got.answers[q]; !slices.Equal(have.rows, want.rows) {
					mismatches++
					if mismatches <= 10 {
						t.Errorf("at the cut %s, of event %d, the query %q on %s answered\n%s\nwant A's (%s)\n%s",
							at.cut, at.event, query.text, databases[other].name, strings.Join(have.rows, "\n"), databases[0].name, strings.Join(want.rows, "\n"))
					}
				}
			}
		}
	}
	if mismatches > 10 {
		t.Errorf("%d answers of B, C and D differed from A's, the first ten above", mismatches)
	}

	narrowed, latest, returned := 0, 0, map[string]bool{}
	for index, at := range cuts {
		if answered[0][index].refused != nil {
			continue
		}
		narrowedAt, latestAt, versionAt := r3IssueVersionsAt(t, b, at.cut)
		for q, query := range queries {
			if !query.sent {
				continue
			}
			items := answered[0][index].answers[q].items
			for _, item := range items {
				returned[versionAt[item]] = true
			}
			if slices.ContainsFunc(items, func(item string) bool { return narrowedAt[item] }) {
				narrowed++
			}
			if slices.ContainsFunc(items, func(item string) bool { return latestAt[item] }) {
				latest++
			}
		}
	}
	if narrowed == 0 || latest == 0 {
		t.Errorf("of the (cut, query) pairs A answered, %d answered an issue version B holds narrowed and %d an issue's whole latest version; want both above zero",
			narrowed, latest)
	}
	if missed := r3IssueVersionsNotIn(t, a, returned); len(missed) > 0 {
		t.Errorf("no answer of A holds the issue versions %s, want each one the keyword table holds in an answer", strings.Join(missed, ", "))
	}

	var samples = map[string]r3SplitInput{}
	worldB := databases[1].world
	handlerB := worldB.handler
	worldB.handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := context.WithValue(r.Context(), apitest.CountedRead{}, true)
		handlerB.ServeHTTP(w, r.WithContext(ctx))
	})
	routed := 0
	for _, index := range []int{0, len(cuts) / 2, len(cuts) - 1} {
		at := cuts[index]
		for _, query := range r3RouteQueries {
			want := r3RouteAnswer(t, databases[0].world, query, at.cut)
			for _, database := range databases[1:] {
				routed++
				if got := r3RouteAnswer(t, database.world, query, at.cut); !maps.Equal(got, want) {
					t.Errorf("at the cut %s, of event %d, the search route with as_of for %q on %s answered\n%v\nwant A's\n%v",
						at.cut, at.event, query, database.name, got, want)
				}
				if database.world == worldB {
					sent, _ := trace.Take()
					if index == len(cuts)-1 {
						r3CaptureSplit(last.cut, query, sent, samples)
					}
				}
			}
		}
	}
	t.Logf("%d statements of B, C and D compared with A's at %d cuts, and %d route requests; %d (cut, query) pairs answered from a narrowed version and %d from a whole latest one",
		statements, len(cuts), routed, narrowed, latest)
	t.Logf("the test took %s: %s to write the fixture, %s to fill, sweep, dump and restore, %s to start the servers and read the queries, %s for the statements on the four databases, %s for the comparison and the route's requests",
		time.Since(began).Round(time.Millisecond), written.Round(time.Millisecond), (built - written).Round(time.Millisecond),
		statementsFrom.Sub(began.Add(built)).Round(time.Millisecond), statementsRan.Round(time.Millisecond),
		time.Since(statementsFrom.Add(statementsRan)).Round(time.Millisecond))
	r3MeasureSplits(t, b, last.cut, samples)
}

func r3CountSent(queries []r3Query) int {
	sent := 0
	for _, query := range queries {
		if query.sent {
			sent++
		}
	}
	return sent
}

func r3LastCut(t *testing.T, database *store.Store) r3Cut {
	t.Helper()
	var at time.Time
	var last r3Cut
	if err := database.Pool.QueryRow(t.Context(), "select created_at, id from events order by created_at desc, id desc limit 1").Scan(&at, &last.event); err != nil {
		t.Fatalf("read the log's last event: %v", err)
	}
	last.cut = asof.CutAt(at)
	return last
}

func r3Cuts(t *testing.T, database *store.Store, last r3Cut) []r3Cut {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), "select id, started_at, event_id from public.search_text_versions where kind = 'issue' order by started_at, event_seq")
	if err != nil {
		t.Fatalf("read the issue versions' starts: %v", err)
	}
	defer rows.Close()
	var cuts []r3Cut
	var start r3Cut
	unread := map[string]bool{}
	for rows.Next() {
		var issue string
		var at time.Time
		var event int64
		if err := rows.Scan(&issue, &at, &event); err != nil {
			t.Fatalf("read the issue versions' starts: %v", err)
		}
		if unread[issue] {
			cuts = append(cuts, start)
			clear(unread)
		}
		unread[issue] = true
		start = r3Cut{cut: asof.CutAt(at), event: event}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the issue versions' starts: %v", err)
	}
	return append(cuts, last)
}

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

func r3Served(t *testing.T, database *store.Store) *searchAtCutWorld {
	t.Helper()
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Store: database})
	return &searchAtCutWorld{handler: handler, database: database, served: served}
}

func r3ReadQueries(t *testing.T, w *r3World) []r3Query {
	t.Helper()
	ctx := t.Context()
	var queries []r3Query
	for _, text := range r3Queries() {
		reading := core.ReadSearchQueryForTest(text)
		parameters := *core.NewSearchParametersForTest(core.SearchParametersFieldsForTest{Text: text, Limit: core.SearchDefaultLimitForTest, KeywordsOnly: true, Reading: &reading, Who: r3Reader, Viewer: apitest.EveryProjectViewer})
		keys, err := core.SearchOwnIssueKeysForTest(ctx, w.database.Pool, text, core.SearchParametersNumberScopeForTest(parameters), (*core.SearchParametersViewerForTest(&parameters)))
		if err != nil {
			t.Fatalf("resolve the keys %q names: %v", text, err)
		}
		(*core.SearchParametersOwnKeysForTest(&parameters)) = keys
		query := r3Query{text: text, sent: true}
		if len(keys) == 0 {
			var nodes int
			var lexemes bool
			if err := w.database.Pool.QueryRow(ctx,
				"select numnode(websearch_to_tsquery('english', "+core.SearchWebsearchTextForTest+")), exists (select from unnest($2::text[]) w where numnode(plainto_tsquery('english', w)) > 0)",
				text, core.SearchReadingWordsOfForTest(core.SearchParametersQueryReadingForTest(parameters))).Scan(&nodes, &lexemes); err != nil {
				t.Fatalf("read the nodes of %q: %v", text, err)
			}
			(*core.SearchParametersStopWordsOnlyForTest(&parameters)) = !lexemes
			query.sent = nodes > 0
		}
		query.ranksFirst, query.arguments = core.SearchParametersRanksFirstAtACutForTest(parameters), core.SearchQueryArgumentsForTest(t.Context(), parameters)
		queries = append(queries, query)
	}
	return queries
}

func r3AnswersOn(ctx context.Context, database *store.Store, cuts []r3Cut, queries []r3Query, storedRank bool) ([]r3AtCut, error) {
	answered := make([]r3AtCut, len(cuts))
	for index, at := range cuts {
		versions, err := database.TextVersionsAt(ctx, at.cut.Time(), store.RoleStatementTimeout)
		if err != nil {
			answered[index].refused = err
			continue
		}
		bound := map[bool]string{}
		for _, ranksFirst := range []bool{true, false} {
			statement := core.SearchAsOfQueryForTest(versions, ranksFirst, 0)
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

var r3Statements = map[bool]string{true: "r3_ranking_first", false: "r3_reading_whole"}

func r3AnswersAt(ctx context.Context, database *store.Store, bound map[bool]string, queries []r3Query) ([]r3Answer, error) {
	tx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, fmt.Errorf("begin the statements' transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	for _, setting := range append(core.SearchScanSettingsForTest((*core.SearchKeywordScanForTest), core.SearchStatementBoundForTest), searchGenericPlanSetting) {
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
	var batch pgx.Batch
	for _, query := range queries {
		if query.sent {
			batch.Queue(r3Statements[query.ranksFirst], query.arguments...)
		}
	}
	results := tx.SendBatch(ctx, &batch)
	defer func() { _ = results.Close() }()
	answers := make([]r3Answer, len(queries))
	for index, query := range queries {
		if !query.sent {
			continue
		}
		rows, err := results.Query()
		if err != nil {
			return nil, fmt.Errorf("the query %q: %w", query.text, err)
		}
		for rows.Next() {
			if err := answers[index].Read(rows); err != nil {
				rows.Close()
				return nil, fmt.Errorf("the query %q: read a row: %w", query.text, err)
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, fmt.Errorf("the query %q: %w", query.text, err)
		}
	}
	if err := results.Close(); err != nil {
		return nil, fmt.Errorf("close the batch: %w", err)
	}
	return answers, nil
}

func r3RankOnStored(statement string) (string, error) {
	carried := "v.search from text_versions v"
	const fromVersions = " as r\n    from (select "
	ranked := core.SearchKeywordRankForTest("v.search") + fromVersions
	if strings.Count(statement, carried) != 2 || strings.Count(statement, ranked) != 2 {
		return "", fmt.Errorf("the keyword statement does not hold %q twice and %q twice, which %s rewrites (searchAsOfVersions)", carried, ranked, r3StoredRankSwitch)
	}
	statement = strings.ReplaceAll(statement, carried, "v.search, v.match_search from text_versions v")
	return strings.ReplaceAll(statement, ranked, core.SearchKeywordRankForTest("v.match_search")+fromVersions), nil
}

func r3IssueVersionsNotIn(t *testing.T, database *store.Store, returned map[string]bool) []string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `select `+r3IssueVersionName+` from public.search_text_versions v where v.kind = 'issue' order by v.id, v.event_seq`)
	if err != nil {
		t.Fatalf("read the issue versions: %v", err)
	}
	held, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the issue versions: %v", err)
	}
	return slices.DeleteFunc(held, func(version string) bool { return returned[version] })
}

const r3IssueVersionName = `v.id || ' at ' || v.event_seq`

func r3IssueVersionsAt(t *testing.T, b *store.Store, cut asof.Cut) (narrowed, latest map[string]bool, version map[string]string) {
	t.Helper()
	rows, err := b.Pool.Query(t.Context(), `
		select v.id, `+r3IssueVersionName+`,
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
	narrowed, latest, version = map[string]bool{}, map[string]bool{}, map[string]string{}
	for rows.Next() {
		var key, name string
		var isNarrowed, isLatest bool
		if err := rows.Scan(&key, &name, &isNarrowed, &isLatest); err != nil {
			t.Fatalf("read B's issue versions at the cut %s: %v", cut, err)
		}
		narrowed["issue/"+key], latest["issue/"+key], version["issue/"+key] = isNarrowed, isLatest, name
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read B's issue versions at the cut %s: %v", cut, err)
	}
	return narrowed, latest, version
}

func r3RouteAnswer(t *testing.T, world *searchAtCutWorld, query string, cut asof.Cut) map[string]string {
	t.Helper()
	answer := world.searchAt(t, apitest.Keywords(query), cut)
	members := map[string]string{"Dispatch-As-Of-Absent": strings.Join(answer.absent, ",")}
	for name, value := range answer.raw {
		if name == "search_id" || name == "took_ms" {
			continue
		}
		members[name] = fmt.Sprintf("%#v", value)
	}
	return members
}

func r3Open(t *testing.T, databaseURL, what string) *store.Store {
	t.Helper()
	database, err := store.Open(t.Context(), databaseURL, store.WithDecorator(asof.Decorate))
	if err != nil {
		t.Fatalf("open the restored database %s: %v", what, err)
	}
	testcleanup.Add(t, database.Pool.Close)
	database.TextVersionsReachMargin = apitest.AsOfReachMargin
	return database
}

type r3SplitInput struct {
	query     string
	statement apitest.SpeedStatement
	settings  []apitest.SpeedStatement
}

func r3CaptureSplit(cut asof.Cut, query string, sent []apitest.SpeedStatement, samples map[string]r3SplitInput) {
	var settings []apitest.SpeedStatement
	for _, statement := range sent {
		head := strings.ToLower(strings.TrimSpace(statement.Sql))
		if strings.HasPrefix(head, "begin") || head == "commit" || head == "rollback" {
			settings = settings[:0]
			continue
		}
		if apitest.SettingSelect.MatchString(statement.Sql) || strings.HasPrefix(head, "set local ") {
			settings = append(settings, statement)
			continue
		}
		var shape string
		switch {
		case strings.Contains(statement.Sql, asof.Shadows(cut, "events", "issues")) &&
			strings.Contains(statement.Sql, "public.search_text_versions") && strings.Contains(statement.Sql, "@@"):
			shape = "search"
		case strings.HasPrefix(head, "with issues as not materialized") &&
			strings.Contains(statement.Sql, asof.Shadows(cut, "issues")):
			shape = "issue"
		default:
			continue
		}
		if _, already := samples[shape]; !already {
			samples[shape] = r3SplitInput{query: query, statement: statement, settings: slices.Clone(settings)}
		}
	}
}

func r3MeasureSplits(t *testing.T, b *store.Store, cut asof.Cut, samples map[string]r3SplitInput) {
	t.Helper()
	if len(samples) != 2 {
		t.Fatalf("R3SPLIT UNKNOWN: found shapes %v, want search and issue from B at the last cut %s", slices.Sorted(maps.Keys(samples)), cut)
	}
	ctx := t.Context()
	conn, err := b.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	t.Logf("R3SPLIT backend=%d cut=%s", conn.Conn().PgConn().PID(), cut)
	for _, shape := range []string{"search", "issue"} {
		tx, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		r3MeasureSplit(t, tx, cut, shape, samples[shape])
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
	}
	t.Log("R3SPLIT complete")
}

type r3SplitVariant struct {
	name, sql                 string
	planning, execution, wall []float64
}

func r3MeasureSplit(t *testing.T, tx pgx.Tx, cut asof.Cut, shape string, input r3SplitInput) {
	t.Helper()
	ctx := t.Context()
	for _, setting := range input.settings {
		if _, err := tx.Exec(ctx, setting.Sql, setting.Arguments...); err != nil {
			t.Fatalf("R3SPLIT %s replay route setting %q: %v", shape, setting.Sql, err)
		}
	}
	var timeout, readOnly, planMode string
	if err := tx.QueryRow(ctx, `select current_setting('statement_timeout'), current_setting('transaction_read_only'), current_setting('plan_cache_mode')`).Scan(&timeout, &readOnly, &planMode); err != nil {
		t.Fatal(err)
	}
	if readOnly != "on" || len(input.settings) == 0 {
		t.Fatalf("R3SPLIT %s UNKNOWN: read_only=%s, captured %d route settings", shape, readOnly, len(input.settings))
	}
	t.Logf("R3SPLIT %s query=%q statement_timeout=%s plan_cache_mode=%s settings=%d", shape, input.query, timeout, planMode, len(input.settings))
	if code := r3ShadowProbe(t, tx, `select * from (select 1 where (1/0)=1) x`, nil); code != "22012" {
		t.Fatalf("R3SPLIT %s UNKNOWN: read shadow control SQLSTATE %q, want 22012", shape, code)
	}
	if code := r3ShadowProbe(t, tx, `with x as not materialized (select 1 where (1/0)=1) select 1`, nil); code != "" {
		t.Fatalf("R3SPLIT %s UNKNOWN: named-only control SQLSTATE %q, want success", shape, code)
	}
	t.Logf("R3SPLIT %s controls read=22012 named-only=success", shape)

	bound := input.statement.Sql
	args := input.statement.Arguments
	for len(args) != 0 {
		if _, isMode := args[0].(pgx.QueryExecMode); !isMode {
			break
		}
		args = args[1:]
	}
	replayArgs := append([]any{pgx.QueryExecModeCacheDescribe}, args...)
	var named, read, unused []string
	for _, table := range asof.ShadowedTables() {
		if strings.Contains(bound, asof.Shadows(cut, table)) {
			named = append(named, table)
		}
	}
	list := asof.Shadows(cut, named...)
	if len(named) == 0 || strings.Count(bound, list) != 1 {
		t.Fatalf("R3SPLIT %s UNKNOWN: could not identify the shadow list (named %v)", shape, named)
	}
	bare := strings.Replace(bound, "with "+list+"\n", "", 1)
	if bare == bound {
		bare = strings.Replace(bound, " "+list+",", "", 1)
	}
	rebound, err := asof.Bind(bare, cut)
	if bare == bound || err != nil || rebound != bound {
		t.Fatalf("R3SPLIT %s UNKNOWN: binding the bare statement did not reconstruct the trace: %v", shape, err)
	}
	for _, table := range named {
		replacement := table + " as not materialized (select * from public." + table + " where (1/0) = 1)"
		probe := strings.Replace(bound, asof.Shadows(cut, table), replacement, 1)
		switch code := r3ShadowProbe(t, tx, probe, args); code {
		case "22012":
			read = append(read, table)
		case "":
			unused = append(unused, table)
		default:
			t.Fatalf("R3SPLIT %s UNKNOWN: %s returned SQLSTATE %s", shape, table, code)
		}
	}
	t.Logf("R3SPLIT %s Bind round-trip identical; read=%v named-only=%v", shape, read, unused)
	variants := []r3SplitVariant{{name: "bare", sql: bare}, {name: "bound", sql: bound}}
	add := func(name string, tables ...string) {
		sql := bare
		if len(tables) != 0 {
			sql = strings.Replace(bound, list, asof.Shadows(cut, tables...), 1)
		}
		variants = append(variants, r3SplitVariant{name: name, sql: sql})
	}
	add("read-shadows", read...)
	for _, table := range read {
		without := slices.DeleteFunc(slices.Clone(read), func(other string) bool { return other == table })
		add("leave-out-"+table, without...)
		add("add-"+table, table)
	}

	for round := 0; round <= 15; round++ {
		for i := range variants {
			v := &variants[(i+round)%len(variants)]
			var raw []byte
			start := time.Now()
			err := tx.QueryRow(ctx, "explain (analyze, timing off, summary, format json) "+v.sql, replayArgs...).Scan(&raw)
			wall := float64(time.Since(start)) / float64(time.Millisecond)
			if err != nil {
				t.Fatalf("R3SPLIT %s %s round %d: %v", shape, v.name, round, err)
			}
			var plan []struct {
				Planning  *float64 `json:"Planning Time"`
				Execution *float64 `json:"Execution Time"`
			}
			if err := json.Unmarshal(raw, &plan); err != nil || len(plan) != 1 || plan[0].Planning == nil || plan[0].Execution == nil {
				t.Fatalf("R3SPLIT %s %s round %d: no planning and execution summary: %v", shape, v.name, round, err)
			}
			if round != 0 {
				v.planning = append(v.planning, *plan[0].Planning)
				v.execution = append(v.execution, *plan[0].Execution)
				v.wall = append(v.wall, wall)
				t.Logf("R3SPLIT sample %s %s round=%d planning=%.3f execution=%.3f wall=%.3f", shape, v.name, round, *plan[0].Planning, *plan[0].Execution, wall)
			}
		}
	}
	for _, v := range variants {
		t.Logf("R3SPLIT summary %s %s bytes=%d n=%d planning=%s execution=%s wall=%s", shape, v.name, len(v.sql),
			len(v.planning), r3SplitStats(v.planning), r3SplitStats(v.execution), r3SplitStats(v.wall))
	}
}

func r3ShadowProbe(t *testing.T, tx pgx.Tx, sql string, args []any) string {
	t.Helper()
	ctx := t.Context()
	if _, err := tx.Exec(ctx, "savepoint r3_shadow_probe"); err != nil {
		t.Fatal(err)
	}
	var plan []byte
	err := tx.QueryRow(ctx, "explain (format json) "+sql, append([]any{pgx.QueryExecModeCacheDescribe}, args...)...).Scan(&plan)
	if err != nil {
		if _, rollback := tx.Exec(ctx, "rollback to savepoint r3_shadow_probe"); rollback != nil {
			t.Fatalf("R3SPLIT probe: %v; roll back savepoint: %v", err, rollback)
		}
	}
	if _, release := tx.Exec(ctx, "release savepoint r3_shadow_probe"); release != nil {
		t.Fatal(release)
	}
	if err == nil {
		return ""
	}
	var pgError interface{ SQLState() string }
	if !errors.As(err, &pgError) {
		t.Fatalf("R3SPLIT UNKNOWN: no SQLSTATE from probe: %v", err)
	}
	if pgError.SQLState() != "22012" {
		t.Logf("R3SPLIT unexpected probe error: %v", err)
	}
	return pgError.SQLState()
}

func r3SplitStats(samples []float64) string {
	slices.Sort(samples)
	return fmt.Sprintf("%.3f[%.3f,%.3f]", samples[len(samples)/2], samples[0], samples[len(samples)-1])
}
