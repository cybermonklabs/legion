//go:build testhooks

package api

import (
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

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/textversions"
	"github.com/sjawhar/envoy/internal/dispatch/textversions/textversionstest"
)

// writeRound writes round of the fixture, each issue in turn. Round 0 makes the project and each
// issue with its spec's version 1. Each later round r writes each issue's spec version r+1, where
// it has one, and one post of each issue: a comment (round 1), a message (2), an ask (3), a second
// comment (4), the first comment's edit (5), and the message's and the ask's edits (6). A retitle
// comes just before the version its issue names. Each is written through its route but the spec
// versions (writeSpecVersion).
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

// writeSpecVersion writes version of issue n's spec as the routes write one, its artifact_versions
// row and its artifact.version event in one transaction, through the server's broker
// (textversionstest.WrittenIssue.InsertVersion): so a version can hold the halved spec, past what
// a document edit takes, and a differing stored document vector, which the same transaction writes
// over the one the trigger made (textversionstest.WriteDifferingSpecVector).
//
// It first waits until the spec owes no settlement (awaitDocumentSettled). The create marks its
// spec owed, and the document service settles it on a timer (Deps.Settle). A settlement that ran
// after this function's first row would read that row as the latest version, at
// doc_update_version 0, below every update the create stored, render the document as the create
// left it and insert that as the next version, the number this function writes next, whose insert
// then fails on artifact_versions_artifact_id_number_key. Run first, the settlement finds the
// create's version current and writes no version; its transaction deletes the spec's
// doc_settlements_pending row. No other write of the fixture marks a spec owed.
func (w *r3World) writeSpecVersion(t *testing.T, n, version int) {
	t.Helper()
	issue := r3Issues[n]
	markdown := issue.spec(version)
	if version == issue.halved {
		markdown = textversionstest.HalvedSpec()
	}
	awaitDocumentSettled(t, w.database, w.specs[n])
	written := textversionstest.WrittenIssue{N: n + 1, Key: w.keys[n], Title: issue.title, Artifact: w.specs[n]}
	textversionstest.Commit(t, w.database, func(tx pgx.Tx) {
		event := written.InsertVersion(t, tx, version, markdown)
		if version == issue.differing {
			textversionstest.WriteDifferingSpecVector(t, tx, textversionstest.SpecVersion{Issue: w.keys[n], Artifact: w.specs[n], Number: version})
		}
		textversionstest.AppendEvents(t, tx, w.deps.Events, event)
	})
}

// TestAPastTimeSearchAnswersTheSameWithTheSpecVectorStoredOnce holds R3 under the rule: a search
// at a past time answers the same items in the same order for every cut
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
// latest one. At the cut of each event of the log (r3Cut) and for each query of the list
// (r3Queries), the test builds the keyword statement at that cut as the route builds it on each
// database (TextVersionsAt, then searchAsOfQuery with ranksFirstAtACut as the route reads it),
// and runs it there. B, C and D must answer every row A answers, in A's order, and answer wherever
// A answers. The test counts the (cut, query) pairs whose answer on A holds an issue whose version
// at the cut B holds narrowed, and those whose answer holds an issue's whole latest version, and
// requires both above zero. Six of the queries (r3RouteQueries), at the first, the middle and the
// last cut, also go to each database through the search route with as_of, and must answer there
// what they answer on A.
//
// The restore runs a pg_dump and a pg_restore of the server's major version or later, the two PATH
// gives where both are, else the two of the newest /usr/lib/postgresql/<major>/bin that holds both,
// and the test fails, naming each pair it tried and the server's version, where none gives both
// (requireR3RestoreTools). The two switches r3StrippedSwitch and r3StoredRankSwitch make it fail,
// naming the query and the cut.
func TestAPastTimeSearchAnswersTheSameWithTheSpecVectorStoredOnce(t *testing.T) {
	t.Parallel()
	began := time.Now()
	ctx := t.Context()
	stripped, storedRank := os.Getenv(r3StrippedSwitch) == "1", os.Getenv(r3StoredRankSwitch) == "1"
	w := newR3World(t)
	tools := requireR3RestoreTools(t, w.database)

	// W: the first half, C's first fill and sweep, then the second half and C's second.
	for round := range r3Half {
		w.writeRound(t, round)
	}
	w.settle(t)
	fillTextVersions(t, w.database)
	firstSweep, err := textversions.SweepToEnd(ctx, w.database)
	if err != nil {
		t.Fatalf("C's first sweep: %v", err)
	}
	for round := r3Half; round < r3Rounds; round++ {
		w.writeRound(t, round)
	}
	w.settle(t)
	cuts := r3Cuts(t, w.database)
	last := cuts[len(cuts)-1]
	written := time.Since(began)
	fillTextVersionsPast(t, w.database, last.cut)
	secondSweep, err := textversions.SweepToEnd(ctx, w.database)
	if err != nil {
		t.Fatalf("C's second sweep: %v", err)
	}
	if firstSweep.Narrowed == 0 || secondSweep.Narrowed == 0 {
		t.Fatalf("C's first sweep did %+v and its second %+v; want each to narrow a version, the second one the second half replaced", firstSweep, secondSweep)
	}

	// A and B, from W's dump with no keyword row, each filled from no row; B swept. B is a file
	// copy of A made before either is opened, so the dump is restored once for both: Postgres
	// copies only a database no session is connected to.
	keywordless := r3Restore(t, tools, r3Dump(t, tools, w.database, "w", r3KeywordTables...))
	copied := storetest.CopyOf(t, keywordless)
	a, b := r3Open(t, keywordless, "A"), r3Open(t, copied, "B")
	fillTextVersionsPast(t, a, last.cut)
	fillTextVersionsPast(t, b, last.cut)
	swept, err := textversions.SweepToEnd(ctx, b)
	if err != nil {
		t.Fatalf("B's sweep: %v", err)
	}
	if swept.Narrowed == 0 || swept.KeptWhole == 0 || swept.Left != 0 {
		t.Fatalf("B's sweep did %+v; want rows narrowed and rows kept whole, and none left", swept)
	}
	requireR3Specials(t, w, b)
	if stripped {
		r3Strip(t, b)
		r3Strip(t, w.database)
	}
	// D, B dumped whole and restored.
	d := r3Open(t, r3Restore(t, tools, r3Dump(t, tools, b, "b")), "D")
	built := time.Since(began)

	databases := []r3Database{
		{"A (filled, no sweep)", r3Served(t, a)},
		{"B (filled and swept)", r3Served(t, b)},
		{"C (filled and swept at half its events, then at its end)", &w.searchAtCutWorld},
		{"D (B dumped with pg_dump -Fc and restored with pg_restore)", r3Served(t, d)},
	}
	for _, database := range databases {
		if _, err := database.world.database.Pool.Exec(ctx, "analyze"); err != nil {
			t.Fatalf("analyze %s: %v", database.name, err)
		}
	}
	queries := r3ReadQueries(t, w)
	t.Logf("the fixture: %d cuts, the last at event %d; C's first sweep %+v, its second %+v; B's sweep %+v; %d queries, %d of them sending a statement",
		len(cuts), last.event, firstSweep, secondSweep, swept, len(queries), r3CountSent(queries))

	// Every statement, on the four databases at once, each on a connection of its own.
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

	// B, C and D against A, cut by cut and query by query.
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

	// The pairs answered from a narrowed version and from a whole latest one.
	narrowed, latest := 0, 0
	for index, at := range cuts {
		if answered[0][index].refused != nil {
			continue
		}
		narrowedAt, latestAt := r3IssueVersionsAt(t, b, at.cut)
		for q, query := range queries {
			if !query.sent {
				continue
			}
			items := answered[0][index].answers[q].items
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

	// The route's own request, at the first, the middle and the last cut.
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
			}
		}
	}
	t.Logf("%d statements of B, C and D compared with A's at %d cuts, and %d route requests; %d (cut, query) pairs answered from a narrowed version and %d from a whole latest one",
		statements, len(cuts), routed, narrowed, latest)
	t.Logf("the test took %s: %s to write the fixture, %s to fill, sweep, dump and restore, %s to start the servers and read the queries, %s for the statements on the four databases, %s for the comparison and the route's requests",
		time.Since(began).Round(time.Millisecond), written.Round(time.Millisecond), (built - written).Round(time.Millisecond),
		statementsFrom.Sub(began.Add(built)).Round(time.Millisecond), statementsRan.Round(time.Millisecond),
		time.Since(statementsFrom.Add(statementsRan)).Round(time.Millisecond))
}
