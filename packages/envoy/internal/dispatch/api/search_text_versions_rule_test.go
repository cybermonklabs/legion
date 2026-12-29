package api

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/textversions"
	"github.com/sjawhar/envoy/internal/dispatch/textversions/textversionstest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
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
	`wombat OR census`,
	`-wombat`,
	`"wombat census"`,
	`"over the lazy dog"`,
	`-"quick brown"`,
	`fox -"quick brown"`,
	`fox OR -"quick brown"`,
	`--"quick brown"`,
	`o'brien`,
	`fox-cat`,
	`dispatch.example.com`,
	`the of and`,
	`example.com/it's`,
	`http://example.com/a'b''c`,
	`café naïve`,
	`3.14 v2.0`,
	`a:b c:*`,
	`"a-b c"`,
	`user@example.com`,
	`"quick brown" OR "lazy dog" -"red fox"`,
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
	deps                          Deps
	keys, specs                   []string
	firstComments, messages, asks []string
}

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

const (
	r3Rounds = 7
	r3Half   = 4
)

func (w *r3World) writeRound(t *testing.T, round int) {
	t.Helper()
	if round == 0 {
		asOfWrite(t, w.handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": r3Project, "name": "The spec vector rule"}, "alice")
	}
	for n, issue := range r3Issues {
		if round == 0 {
			created := asOfIssue(t, w.handler, map[string]any{"project": r3Project, "title": issue.title, "spec": issue.spec(1)})
			w.keys[n], w.specs[n] = created.Key, created.PrimaryArtifactID
			continue
		}
		key, version := w.keys[n], round+1
		if issue.retitle != "" && issue.retitledBefore == version {
			wantStatus(t, "retitle "+key, dispatchRequest(t, w.handler, http.MethodPatch, "/api/v1/issues/"+key,
				map[string]any{"title": issue.retitle}, "alice"), http.StatusOK)
		}
		if version <= issue.versions {
			w.writeSpecVersion(t, n, version)
		}
		plot := n + 1
		switch round {
		case 1:
			w.firstComments[n] = createThreadComment(t, w.handler, key, map[string]any{"body": fmt.Sprintf("A wombat burrow by fence %d.", plot)}, "alice").ID
		case 2:
			w.messages[n] = createIssueMessage(t, w.handler, key, map[string]any{"body": fmt.Sprintf("The dingo tracks reached plot %d.", plot)}, "alice").ID
		case 3:
			w.asks[n] = decodeBody[model.Ask](t, wantStatus(t, "ask on "+key, sessionRequest(t, w.handler, http.MethodPost, "/api/v1/issues/"+key+"/asks", map[string]any{
				"question": fmt.Sprintf("Should the platypus count at plot %d wait for the flood?", plot),
				"options":  []map[string]string{{"label": "Yes"}, {"label": "No"}},
				"actor":    sessionActor(),
			}), http.StatusCreated)).ID
		case 4:
			body := fmt.Sprintf("The census forms of plot %d are in, and the quick brown fox stayed away.", plot)
			if plot%2 == 0 {
				body += " The quokka came back."
			}
			createThreadComment(t, w.handler, key, map[string]any{"body": body}, "alice")
		case 5:
			requireEdit(t, "edit the first comment on "+key, editCommentAs(t, w.handler, w.firstComments[n],
				fmt.Sprintf("A burrow by fence %d, which the wombat left to a quokka.", plot), nil, nil))
		case 6:
			editIssueMessage(t, w.handler, w.messages[n], fmt.Sprintf("The tracks reached plot %d before noon.", plot), "alice")
			wantStatus(t, "edit the ask on "+key, sessionRequest(t, w.handler, http.MethodPatch, "/api/v1/asks/"+w.asks[n], map[string]any{
				"question": fmt.Sprintf("Should the platypus count at plot %d wait until the flood ends?", plot),
				"actor":    sessionActor(),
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
	awaitOwingNothingOn(t, w.database, w.specs[n])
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

func (a *r3Answer) read(row pgx.CollectableRow) error {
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
// (requireR3RestoreTools). The two switches r3StrippedSwitch and r3StoredRankSwitch make it fail,
// naming the query and the cut.
// If this test fails because it is brittle, delete it.
func TestAPastTimeSearchAnswersTheSameWithTheSpecVectorStoredOnce(t *testing.T) {
	t.Parallel()
	began := time.Now()
	ctx := t.Context()
	stripped, storedRank := os.Getenv(r3StrippedSwitch) == "1", os.Getenv(r3StoredRankSwitch) == "1"
	var steps []string
	var stepFrom time.Duration
	step := func(name string) {
		now := time.Since(began)
		steps = append(steps, fmt.Sprintf("%s %s", (now-stepFrom).Round(time.Millisecond), name))
		stepFrom = now
	}
	w := newR3World(t)
	tools := requireR3RestoreTools(t, w.database)
	step("to open W and its server and find the restore tools")

	for round := range r3Half {
		w.writeRound(t, round)
	}
	w.settle(t)
	step(fmt.Sprintf("to write rounds 1 to %d", r3Half))
	fillTextVersions(t, w.database)
	firstSweep, err := textversions.SweepToEnd(ctx, w.database)
	if err != nil {
		t.Fatalf("C's first sweep: %v", err)
	}
	step("for C's first fill and sweep")
	for round := r3Half; round < r3Rounds; round++ {
		w.writeRound(t, round)
	}
	w.settle(t)
	last := r3LastCut(t, w.database)
	written := time.Since(began)
	step(fmt.Sprintf("to write rounds %d to %d", r3Half+1, r3Rounds))
	fillTextVersionsPast(t, w.database, last.cut)
	secondSweep, err := textversions.SweepToEnd(ctx, w.database)
	if err != nil {
		t.Fatalf("C's second sweep: %v", err)
	}
	if firstSweep.Narrowed == 0 || secondSweep.Narrowed == 0 {
		t.Fatalf("C's first sweep did %+v and its second %+v; want each to narrow a version, the second one the second half replaced", firstSweep, secondSweep)
	}
	step("for C's second fill and sweep")

	keywordless := r3Restore(t, tools, r3Dump(t, tools, w.database, "w", r3KeywordTables...))
	copied := storetest.CopyOf(t, keywordless)
	a, b := r3Open(t, keywordless, "A"), r3Open(t, copied, "B")
	step("to dump W without its keyword tables, restore the dump as A and copy A as B")
	filledA := make(chan error, 1)
	go func() { filledA <- r3FillPast(ctx, a, last.cut) }()
	fillTextVersionsPast(t, b, last.cut)
	swept, err := textversions.SweepToEnd(ctx, b)
	if err != nil {
		t.Fatalf("B's sweep: %v", err)
	}
	if err := <-filledA; err != nil {
		t.Fatalf("A's fill: %v", err)
	}
	step("to fill A beside B's fill and sweep")
	if swept.Narrowed == 0 || swept.KeptWhole == 0 || swept.Left != 0 {
		t.Fatalf("B's sweep did %+v; want rows narrowed and rows kept whole, and none left", swept)
	}
	requireR3Specials(t, w, b)
	cuts := r3Cuts(t, a, last)
	if stripped {
		r3Strip(t, b)
		r3Strip(t, w.database)
	}
	step("to check B's special versions and read the cuts")

	dumpOfB, d := filepath.Join(t.TempDir(), "b.dump"), storetest.Empty(t)
	restoredD := make(chan error, 1)
	var restoringD time.Duration
	go func() {
		from := time.Now()
		err := r3Tool(ctx, tools.dump, b.Pool.Config().ConnString(), "--format=custom", "--file="+dumpOfB)
		if err == nil {
			err = r3Tool(ctx, tools.restore, d, "--exit-on-error", "--no-owner", "--no-comments", dumpOfB)
		}
		restoringD = time.Since(from)
		restoredD <- err
	}()
	databases := []r3Database{
		{"A (filled, no sweep)", r3Served(t, a)},
		{"B (filled and swept)", r3Served(t, b)},
		{"C (filled and swept at half its events, then at its end)", &w.searchAtCutWorld},
		{"D (B dumped with pg_dump -Fc and restored with pg_restore)", nil},
	}
	analyze := func(database r3Database) {
		if err := testdb.ExecSetupMaintenance(ctx, database.world.database.Pool, "analyze"); err != nil {
			t.Fatalf("analyze %s: %v", database.name, err)
		}
	}
	for _, database := range databases[:3] {
		analyze(database)
	}
	queries := r3ReadQueries(t, w)
	routeCuts := []int{0, len(cuts) / 2, len(cuts) - 1}
	reads := newR3Reads(t, len(databases), cuts, queries, routeCuts, storedRank)
	step("to start A's and B's servers, analyze A, B and C and read the queries")
	t.Logf("the fixture: %d cuts, the last at event %d; C's first sweep %+v, its second %+v; B's sweep %+v; %d queries, %d of them sending a statement",
		len(cuts), last.event, firstSweep, secondSweep, swept, len(queries), r3CountSent(queries))
	t.Logf("the setup's steps: %s", strings.Join(steps, "; "))
	built := time.Since(began)

	readsFrom := time.Now()
	for index, database := range databases[:3] {
		reads.start(ctx, index, database.world)
	}
	if err := <-restoredD; err != nil {
		t.Fatal(err)
	}
	databases[3].world = r3Served(t, r3Open(t, d, "D"))
	analyze(databases[3])
	readsOfD := time.Since(readsFrom)
	reads.start(ctx, 3, databases[3].world)
	answered := reads.wait(t, databases)
	readsRan := time.Since(readsFrom)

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

	narrowed, latest, returned, answeredBy := 0, 0, map[string]bool{}, map[string]map[string]bool{}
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
				if version := versionAt[item]; version != "" {
					if answeredBy[version] == nil {
						answeredBy[version] = map[string]bool{}
					}
					answeredBy[version][query.text] = true
				}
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
	coverage := make([]string, 0, len(answeredBy))
	for version, texts := range answeredBy {
		coverage = append(coverage, fmt.Sprintf("%s by %d: %s", version, len(texts), strings.Join(slices.Sorted(maps.Keys(texts)), " | ")))
	}
	slices.Sort(coverage)
	t.Logf("each issue version of A and the queries whose answer at a cut holds it: %s", strings.Join(coverage, "; "))

	routeAnswers := reads.routeAnswers(t)
	routed := 0
	for c, index := range routeCuts {
		at := cuts[index]
		for q, query := range r3RouteQueries {
			want := routeAnswers[0][c*len(r3RouteQueries)+q]
			for other := 1; other < len(databases); other++ {
				routed++
				if got := routeAnswers[other][c*len(r3RouteQueries)+q]; !maps.Equal(got, want) {
					t.Errorf("at the cut %s, of event %d, the search route with as_of for %q on %s answered\n%v\nwant A's\n%v",
						at.cut, at.event, query, databases[other].name, got, want)
				}
			}
		}
	}
	t.Logf("%d statements of B, C and D compared with A's at %d cuts, and %d route requests; %d (cut, query) pairs answered from a narrowed version and %d from a whole latest one",
		statements, len(cuts), routed, narrowed, latest)
	t.Logf("the test took %s: %s to write the fixture, %s to fill, sweep, dump and restore, start the servers and read the queries, %s for the statements and the route's requests on the four databases, D's from %s in, once its dump and restore, which took %s, ended, and %s to compare their answers",
		time.Since(began).Round(time.Millisecond), written.Round(time.Millisecond), (built - written).Round(time.Millisecond),
		readsRan.Round(time.Millisecond), readsOfD.Round(time.Millisecond), restoringD.Round(time.Millisecond),
		time.Since(readsFrom.Add(readsRan)).Round(time.Millisecond))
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
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{store: database})
	return &searchAtCutWorld{handler: handler, database: database, served: served}
}

func r3ReadQueries(t *testing.T, w *r3World) []r3Query {
	t.Helper()
	ctx := t.Context()
	var queries []r3Query
	for _, text := range r3Queries() {
		reading := readSearchQuery(text)
		parameters := searchParameters{text: text, limit: searchDefaultLimit, keywordsOnly: true, reading: &reading, who: r3Reader, viewer: everyProjectViewer}
		keys, err := searchOwnIssueKeys(ctx, w.database.Pool, text, parameters.numberScope(), parameters.viewer)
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

const r3Readers = 8

type r3Reads struct {
	cuts       []r3Cut
	queries    []r3Query
	storedRank bool
	requests   [][]r3RouteRequest
	responses  [][]*httptest.ResponseRecorder
	answered   [][]r3AtCut
	failures   [][]error
	slots      chan struct{}
	running    sync.WaitGroup
}

type r3RouteRequest struct {
	target  string
	cut     asof.Cut
	request *http.Request
}

func newR3Reads(t *testing.T, databases int, cuts []r3Cut, queries []r3Query, routeCuts []int, storedRank bool) *r3Reads {
	t.Helper()
	reads := &r3Reads{cuts: cuts, queries: queries, storedRank: storedRank, requests: make([][]r3RouteRequest, databases),
		responses: make([][]*httptest.ResponseRecorder, databases), answered: make([][]r3AtCut, databases),
		failures: make([][]error, databases), slots: make(chan struct{}, r3Readers)}
	for index := range databases {
		for _, cutIndex := range routeCuts {
			for _, query := range r3RouteQueries {
				cut := cuts[cutIndex].cut
				target := withAsOf(t, "/api/v1/search/results?"+keywords(query).Encode(), cut)
				reads.requests[index] = append(reads.requests[index], r3RouteRequest{target, cut, newDispatchRequest(t, http.MethodGet, target, nil, "alice")})
			}
		}
		reads.responses[index] = make([]*httptest.ResponseRecorder, len(reads.requests[index]))
		reads.answered[index], reads.failures[index] = make([]r3AtCut, len(cuts)), make([]error, len(cuts))
	}
	t.Cleanup(reads.running.Wait)
	return reads
}

func (r *r3Reads) start(ctx context.Context, index int, world *searchAtCutWorld) {
	for first := 0; first < len(r.requests[index]); first += len(r3RouteQueries) {
		r.running.Go(func() {
			r.slots <- struct{}{}
			defer func() { <-r.slots }()
			for n := first; n < first+len(r3RouteQueries); n++ {
				response := httptest.NewRecorder()
				world.handler.ServeHTTP(response, r.requests[index][n].request)
				r.responses[index][n] = response
			}
		})
	}
	for cut, at := range r.cuts {
		r.running.Go(func() {
			r.slots <- struct{}{}
			defer func() { <-r.slots }()
			r.answered[index][cut], r.failures[index][cut] = r3ReadAtCut(ctx, world.database, at, r.queries, r.storedRank)
		})
	}
}

func (r *r3Reads) wait(t *testing.T, databases []r3Database) [][]r3AtCut {
	t.Helper()
	r.running.Wait()
	for index, failures := range r.failures {
		for _, err := range failures {
			if err != nil {
				t.Fatalf("%s: %v", databases[index].name, err)
			}
		}
	}
	return r.answered
}

func (r *r3Reads) routeAnswers(t *testing.T) [][]map[string]string {
	t.Helper()
	answers := make([][]map[string]string, len(r.requests))
	for index, requests := range r.requests {
		for n, request := range requests {
			answers[index] = append(answers[index], r3RouteMembers(searchAnswerAt(t, request.target, request.cut, r.responses[index][n])))
		}
	}
	return answers
}

func r3ReadAtCut(ctx context.Context, database *store.Store, at r3Cut, queries []r3Query, storedRank bool) (r3AtCut, error) {
	versions, err := database.TextVersionsAt(ctx, at.cut.Time())
	if err != nil {
		return r3AtCut{refused: err}, nil
	}
	bound := map[bool]string{}
	for _, ranksFirst := range []bool{true, false} {
		statement := searchAsOfQuery(versions, ranksFirst, 0)
		if storedRank {
			if statement, err = r3RankOnStored(statement); err != nil {
				return r3AtCut{}, err
			}
		}
		if bound[ranksFirst], err = asof.Bind(statement, at.cut); err != nil {
			return r3AtCut{}, fmt.Errorf("bind the statement at the cut %s: %w", at.cut, err)
		}
	}
	answers, err := r3AnswersAt(ctx, database, bound, queries)
	if err != nil {
		return r3AtCut{}, fmt.Errorf("at the cut %s, of event %d: %w", at.cut, at.event, err)
	}
	return r3AtCut{answers: answers}, nil
}

var r3Statements = map[bool]string{true: "r3_ranking_first", false: "r3_reading_whole"}

func r3AnswersAt(ctx context.Context, database *store.Store, bound map[bool]string, queries []r3Query) ([]r3Answer, error) {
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
			if err := answers[index].read(rows); err != nil {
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
	ranked := searchKeywordRank("v.search") + fromVersions
	if strings.Count(statement, carried) != 2 || strings.Count(statement, ranked) != 2 {
		return "", fmt.Errorf("the keyword statement does not hold %q twice and %q twice, which %s rewrites (searchAsOfVersions)", carried, ranked, r3StoredRankSwitch)
	}
	statement = strings.ReplaceAll(statement, carried, "v.search, v.match_search from text_versions v")
	return strings.ReplaceAll(statement, ranked, searchKeywordRank("v.match_search")+fromVersions), nil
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

func r3RouteMembers(answer searchAnswer) map[string]string {
	members := map[string]string{"Dispatch-As-Of-Absent": strings.Join(answer.absent, ",")}
	for name, value := range answer.raw {
		if name == "search_id" || name == "took_ms" {
			continue
		}
		members[name] = fmt.Sprintf("%#v", value)
	}
	return members
}

type r3RestoreTools struct {
	dump, restore string
}

const r3PostgresLibraries = "/usr/lib/postgresql"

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

func r3Restore(t *testing.T, tools r3RestoreTools, dump string) string {
	t.Helper()
	target := storetest.Empty(t)
	r3RunTool(t, tools.restore, target, "--exit-on-error", "--no-owner", "--no-comments", dump)
	return target
}

func r3Open(t *testing.T, databaseURL, what string) *store.Store {
	t.Helper()
	database, err := store.Open(t.Context(), databaseURL, store.WithDecorator(asof.Decorate))
	if err != nil {
		t.Fatalf("open the restored database %s: %v", what, err)
	}
	testcleanup.Add(t, database.Pool.Close)
	database.TextVersionsReachMargin = asOfReachMargin
	return database
}

func r3RunTool(t *testing.T, tool, databaseURL string, arguments ...string) {
	t.Helper()
	if err := r3Tool(t.Context(), tool, databaseURL, arguments...); err != nil {
		t.Fatal(err)
	}
}

func r3Tool(ctx context.Context, tool, databaseURL string, arguments ...string) error {
	parsed, err := url.Parse(databaseURL)
	if err != nil {
		return fmt.Errorf("%s: the database URL does not parse", tool)
	}
	environment := os.Environ()
	if parsed.User != nil {
		if password, set := parsed.User.Password(); set {
			environment = append(environment, "PGPASSWORD="+password)
		}
		parsed.User = url.User(parsed.User.Username())
	}
	command := exec.CommandContext(ctx, tool, append([]string{"--dbname=" + parsed.String()}, arguments...)...)
	command.Env = environment
	if output, err := command.CombinedOutput(); err != nil {
		return fmt.Errorf("%s of the database %s: %v\n%s", tool, strings.TrimPrefix(parsed.Path, "/"), err, output)
	}
	return nil
}

func r3FillPast(ctx context.Context, database *store.Store, cut asof.Cut) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	for {
		if err := textversions.FillToHorizon(ctx, database, events.NewHorizon(database.Pool), versions.HeadForm); err != nil {
			return fmt.Errorf("fill the keyword table: %w", err)
		}
		var stored *time.Time
		if err := database.Pool.QueryRow(ctx, `
			select (select reach from public.search_text_versions_fill where id = 1 and rules >= $1)
		`, store.TextVersionsRules).Scan(&stored); err != nil {
			return fmt.Errorf("read the keyword table's stored reach: %w", err)
		}
		if stored != nil && !stored.Before(cut.Time()) {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("the keyword table's fill stored the reach %v, none at or past the cut %s: %w", stored, cut, ctx.Err())
		case <-time.After(10 * time.Millisecond):
		}
	}
}
