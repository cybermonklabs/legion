package textversions

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/textversions/textversionstest"
)

// kindsTemplate is the template TestTheSpecVectorPassNarrowsInBatchesAndBlocksNoReadOrWrite and
// TestTheRestoreWritesInBatchesWithinItsBounds clone, and sweepTemplate copies: project ACME, the
// short specs that hold each kind of version the pass handles (textversionstest.WriteVersionKinds),
// and the fill of their events with every row whole (fillTemplateEvents), which does not rest
// between its batches: no process serves beside the template, so a rest would only lengthen every
// run of the binary. TestMain names it (storetest.MainEager), so the binary writes it once, before
// the tests.
var kindsTemplate = storetest.Filled{Key: "the short specs of each version kind", Fill: fillKindsTemplate}

// kindsWritten is what kindsTemplate's Fill wrote: the writer's answer for the short specs. The
// Fill sets it once, as sweepWritten's sets that, so a test that reads it after its OpenFilled of
// kindsTemplate, or of a template that copies it, reads what the Fill set. No test changes it.
var kindsWritten textversionstest.VersionKinds

// sweepTemplate is the template TestTheSweepStoresAReplacedIssueVersionsSpecVectorOnce clones: a
// copy of kindsTemplate (storetest.Filled.From), and after its short specs an issue whose replaced
// version is the halved spec (textversionstest.WriteHalvedVersion), the one version whose parts
// pass the pass's size guard, with the fill of its events with every row whole
// (fillTemplateEvents), which does not rest between its batches: no process serves beside the
// template, so a rest would only lengthen every run of the binary. Writing and filling the halved
// spec alone takes more than a second, and making its issue rows' whole vectors again, as the rule
// read does, most of a second more; both are in the template so that the sweep test's own time
// leaves them out. TestMain names it (storetest.MainEager), so the binary writes it once, before
// the tests.
var sweepTemplate = storetest.Filled{Key: "the sweep test's versions", From: &kindsTemplate, Fill: fillSweepTemplate}

// sweepVersions is what sweepTemplate's Fill wrote that its test needs to know: the writer's answer
// for the short specs, the halved spec's version, and the whole vector of each issue row of the
// halved spec's issue, which issue_search_vector made of the row's key, its title and the markdown
// of the spec version it names.
type sweepVersions struct {
	kinds       textversionstest.VersionKinds
	halved      textversionstest.SpecVersion
	halvedWhole []wholeVector
}

// sweepWritten is what sweepTemplate's Fill wrote. The Fill sets it, once: storetest runs a
// Filled's Fill once per test binary, before m.Run under MainEager, and otherwise inside the
// sync.Once that each OpenFilled of the template waits on, so a test that reads it after its
// OpenFilled of the template reads what the Fill set. No test changes it.
var sweepWritten sweepVersions

// sizeTemplate is the template the first leaf of
// TestTheSpecVectorIsStoredOnceAndTheTableKeepsItsSizePerVersion clones, and sweptSizeTemplate
// copies: project ACME, a fixture of production's shape at sizeScale
// (textversionstest.WriteProductionShape), and the fill of its events with every row whole
// (fillTemplateEvents), which does not rest between its batches: no process serves beside the
// template, so a rest would only lengthen every run of the binary. TestMain names it
// (storetest.MainEager), so the binary writes it once, before the tests.
var sizeTemplate = storetest.Filled{Key: "the size test's production shape", Fill: fillSizeTemplate}

// sweptSizeTemplate is the template the size test's later leaves read: a copy of sizeTemplate
// (storetest.Filled.From) after one whole sweep of the pass (SweepToEnd), or, with
// specVectorsHeldSwitch set, the copy with no sweep, every row whole, as a pass held by a process
// of an earlier build leaves it. The sweep takes most of a second on the scale-24 rows, and it is
// in the template so that the size test's own time leaves it out: the size test reads what the
// sweep leaves, and TestTheSweepStoresAReplacedIssueVersionsSpecVectorOnce and
// TestTheSpecVectorPassNarrowsInBatchesAndBlocksNoReadOrWrite hold how it sweeps. SweepToEnd does
// not rest between its batches either: no process serves beside the template, so a rest would only
// lengthen every run of the binary. TestMain names it (storetest.MainEager), so the binary sweeps
// once, before the tests.
var sweptSizeTemplate = storetest.Filled{Key: "the size test's production shape, swept", From: &sizeTemplate, Fill: fillSweptSizeTemplate}

// sizeSweep is what sweptSizeTemplate's Fill did: whether specVectorsHeldSwitch held the pass, so
// it did not sweep, and what the sweep answered where it did.
type sizeSweep struct {
	held  bool
	swept SpecVectorSweep
}

// sizeSwept is what sweptSizeTemplate's Fill did. The Fill sets it once, as sweepWritten's sets
// that, so a test that reads it after its OpenFilled of sweptSizeTemplate reads what the Fill set.
// No test changes it.
var sizeSwept sizeSweep

// fillKindsTemplate is kindsTemplate's Fill. Its writers fail through a templateFailer
// (writeTemplate), and take no connection they do not give back: textversionstest's writers run
// each statement on database's pool and each transaction through textversionstest.Commit, which
// rolls it back on every way out, its failer's panic included. The broker and the horizon hold no
// connection of their own between their reads, so there is nothing to close. It keeps what the
// writer answered in kindsWritten once the fill has returned.
func fillKindsTemplate(ctx context.Context, database *store.Store) error {
	var kinds textversionstest.VersionKinds
	if err := writeTemplate(ctx, func(t textversionstest.Failer) {
		textversionstest.SeedProject(t, database)
		kinds = textversionstest.WriteVersionKinds(t, database, events.NewBroker())
	}); err != nil {
		return fmt.Errorf("write the versions of each kind: %w", err)
	}
	if err := fillTemplateEvents(ctx, database); err != nil {
		return fmt.Errorf("fill the versions' events: %w", err)
	}
	kindsWritten = kinds
	return nil
}

// fillSweepTemplate is sweepTemplate's Fill, which writes and fills as fillKindsTemplate does, on
// kindsTemplate's rows. The halved spec's issue is numbered after the short specs' issues. Once the
// fill has returned it makes the whole vector of each of that issue's rows, as the rule read makes
// it (issueRowsUnderTheRule), and keeps them and what the two writers answered in sweepWritten.
func fillSweepTemplate(ctx context.Context, database *store.Store) error {
	written := sweepVersions{kinds: kindsWritten}
	if err := writeTemplate(ctx, func(t textversionstest.Failer) {
		written.halved = textversionstest.WriteHalvedVersion(t, database, events.NewBroker(), len(written.kinds.Issues)+1)
	}); err != nil {
		return fmt.Errorf("write the halved spec: %w", err)
	}
	if err := fillTemplateEvents(ctx, database); err != nil {
		return fmt.Errorf("fill the halved spec's events: %w", err)
	}
	rows, err := database.Pool.Query(ctx, `
		select v.id, v.event_seq, issue_search_vector(v.id, v.body, av.markdown)::text
		  from search_text_versions v
		  left join artifact_versions av on av.artifact_id = v.spec_artifact_id and av.number = v.spec_version
		 where v.kind = 'issue' and v.id = $1
		 order by v.event_seq`, written.halved.Issue)
	if err != nil {
		return fmt.Errorf("make the whole vectors of %s's rows: %w", written.halved.Issue, err)
	}
	if written.halvedWhole, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (wholeVector, error) {
		var w wholeVector
		err := row.Scan(&w.id, &w.seq, &w.whole)
		return w, err
	}); err != nil || len(written.halvedWhole) == 0 {
		return fmt.Errorf("make the whole vectors of %s's rows: %d rows, %v; want some", written.halved.Issue, len(written.halvedWhole), err)
	}
	sweepWritten = written
	return nil
}

// fillSizeTemplate is sizeTemplate's Fill, which writes and fills as fillKindsTemplate does.
func fillSizeTemplate(ctx context.Context, database *store.Store) error {
	var shape textversionstest.ProductionShape
	if err := writeTemplate(ctx, func(t textversionstest.Failer) {
		textversionstest.SeedProject(t, database)
		shape = textversionstest.WriteProductionShape(t, database, events.NewBroker(), sizeScale)
	}); err != nil {
		return fmt.Errorf("write the production shape at scale %d: %w", sizeScale, err)
	}
	if err := fillTemplateEvents(ctx, database); err != nil {
		return fmt.Errorf("fill the fixture's %d events: %w", shape.Events, err)
	}
	return nil
}

// fillSweptSizeTemplate is sweptSizeTemplate's Fill: on sizeTemplate's rows it runs one whole sweep
// (SweepToEnd), which holds no connection once it returns, and keeps what it answered in
// sizeSwept. With specVectorsHeldSwitch set to 1 it sweeps nothing and keeps that the pass was
// held: the template is built once per run of the binary, and the switch is read once per run, so
// the template and the test it serves see the same switch.
func fillSweptSizeTemplate(ctx context.Context, database *store.Store) error {
	if os.Getenv(specVectorsHeldSwitch) == "1" {
		sizeSwept = sizeSweep{held: true}
		return nil
	}
	swept, err := SweepToEnd(ctx, database)
	if err != nil {
		return fmt.Errorf("sweep the production shape: %w", err)
	}
	sizeSwept = sizeSweep{swept: swept}
	return nil
}

// issuesTemplate is the template TestTheSpecVectorPassWritesNothingWhileAnEarlierBuildServes
// clones, and filledIssuesTemplate copies: project ACME and issues ACME-1 to ACME-3, each with its
// run of events of every type a rule reads (textversionstest.WriteIssue), and no fill of them, so
// the fill a test runs writes their rows; with nothing filled, it has no batch to rest after.
// TestMain names it (storetest.MainEager), so the binary writes it once, before the tests.
var issuesTemplate = storetest.Filled{Key: "three issues' events, unfilled", Fill: fillIssuesTemplate}

// issuesWritten is what issuesTemplate's Fill wrote: each event of the three issues, with the
// versions it starts. The Fill sets it once, as sweepWritten's sets that, so a test that reads it
// after its OpenFilled of issuesTemplate, or of a template that copies it, reads what the Fill
// set. No test changes it.
var issuesWritten []textversionstest.Written

// filledIssuesTemplate is the template TestTheSpecVectorPassWritesNothingOnceItsHoldIsLost and
// TestTheSpecVectorSweepNamesAVectorThatChanged clone: a copy of issuesTemplate
// (storetest.Filled.From) with the fill of its events with every row whole (fillTemplateEvents),
// which does not rest between its batches: no process serves beside the template, so a rest would
// only lengthen every run of the binary. TestMain names it (storetest.MainEager), so the binary
// fills it once, before the tests.
var filledIssuesTemplate = storetest.Filled{Key: "three issues, filled", From: &issuesTemplate, Fill: fillFilledIssuesTemplate}

// staleTemplate is the template TestAMarkAnEarlierBuildsResetLeavesCountsAsNone clones: project
// ACME and the marks a fill of a build before migration 20261202072449 left once it emptied the
// keyword table and filled it again (fillStaleTemplate). Both its fills are fillTemplateEvents,
// which does not rest between its batches: no process serves beside the template, so a rest would
// only lengthen every run of the binary. TestMain names it (storetest.MainEager), so the binary
// writes it once, before the tests.
var staleTemplate = storetest.Filled{Key: "the marks an earlier build's reset left", Fill: fillStaleTemplate}

// staleRelation is what the relation (store.TextVersions) answered over staleTemplate's rows and
// marks, read by its Fill once it had written them (readStaleRelation): each issue row read through
// the relation at its start, and each search at a past time for a lexeme a differing spec vector
// dropped, beside the marks (marked) and with every mark deleted (unmarked).
type staleRelation struct {
	rows             []staleRow
	marked, unmarked []string
}

// staleRow is an issue row of staleTemplate read through the relation at its start: whether the
// relation answered the vector the row stores as its search, and as its match_search.
type staleRow struct {
	id              string
	seq             int32
	startedAt       time.Time
	stored, matched bool
}

// staleRead is what the relation answered over staleTemplate's rows and marks. The Fill sets it
// once, as sweepWritten's sets that, so a test that reads it after its OpenFilled of staleTemplate
// reads what the Fill set. No test changes it.
var staleRead staleRelation

// keptRoundTemplate is the template TestARoundOverTheKeptKeysEndsOverRowsLeftForALaterSweep
// clones: project ACME and issue ACME-1, whose replaced versions name spec versions that have
// markdown and no vector (writeKeptRound), and no fill of its events, so the fill the test runs
// writes its rows; with nothing filled, it has no batch to rest after. TestMain names it
// (storetest.MainEager), so the binary writes it once, before the tests.
var keptRoundTemplate = storetest.Filled{Key: "the kept-key round's issue, unfilled", Fill: fillKeptRoundTemplate}

// keptRoundIssue is the issue keptRoundTemplate's Fill wrote. The Fill sets it once, as
// sweepWritten's sets that, so a test that reads it after its OpenFilled of keptRoundTemplate
// reads what the Fill set. No test changes it.
var keptRoundIssue textversionstest.WrittenIssue

// fillIssuesTemplate is issuesTemplate's Fill, which writes as fillKindsTemplate does, and fills
// nothing. It keeps what the writer answered in issuesWritten once it has returned.
func fillIssuesTemplate(ctx context.Context, database *store.Store) error {
	var written []textversionstest.Written
	if err := writeTemplate(ctx, func(t textversionstest.Failer) {
		textversionstest.SeedProject(t, database)
		broker := events.NewBroker()
		for n := 1; n <= 3; n++ {
			written = append(written, textversionstest.WriteIssue(t, database, broker, n)...)
		}
	}); err != nil {
		return fmt.Errorf("write the three issues: %w", err)
	}
	issuesWritten = written
	return nil
}

// fillFilledIssuesTemplate is filledIssuesTemplate's Fill: on issuesTemplate's rows it fills the
// events with every row whole (fillTemplateEvents).
func fillFilledIssuesTemplate(ctx context.Context, database *store.Store) error {
	if err := fillTemplateEvents(ctx, database); err != nil {
		return fmt.Errorf("fill the three issues' events: %w", err)
	}
	return nil
}

// fillTemplateEvents fills the events of a template's database up to the event log's safe horizon
// with every row whole, as FillToHorizon does, on a fill that does not rest between its batches
// (testFiller). A serving process's fill rests after each batch as long as it ran, so it takes at
// most half of one backend's time (filler.rest); no process serves beside a template, so a rest
// would only lengthen every run of the binary. The rows it writes are the same.
func fillTemplateEvents(ctx context.Context, database *store.Store) error {
	return testFiller(database, events.NewHorizon(database.Pool), io.Discard).toHorizon(ctx)
}

// fillStaleTemplate is staleTemplate's Fill. It writes staleIssues issues, each with a version of
// its primary document for each of staleWords, each version with its event in a transaction of
// its own, so each replaced issue version holds at a cut of its own, plus one issue with no
// primary document and one replaced version (writeStaleIssues); fills them (fillTemplateEvents)
// and sweeps them (SweepToEnd), which marks each replaced version with a primary document
// 'version' and the replaced version with none 'row'; and writes a differing document vector of
// each spec version the first issue's marked rows name (textversionstest.WriteDifferingSpecVector),
// each with the first lexeme of its vector dropped, a word of no key or title. Then it empties the
// keyword table as a fill of a build before migration 20261202072449 does where it finds the log
// reset, with that build's statements, in one transaction: it deletes the rows and the cursor row
// and writes the cursor row again, naming its columns, so the row takes a new token, and leaves
// the marks, which that build knows nothing of. It fills the table again with no pass
// (fillTemplateEvents). The first issue's rows under the marks then hold their whole vectors and
// do not recompose from their spec versions, so a relation that counted the marks would answer
// another search for them. It fails where the sweep, the cursor row's token or the marks are not
// what the test needs, and otherwise keeps what the relation answers over them
// (readStaleRelation) in staleRead: a read of the template's rows, which each clone copies, made
// once and not again in each test that clones it. Its writers and the reads take no connection
// they do not give back, as fillKindsTemplate's do; the searches' transaction rolls back on every
// way out.
func fillStaleTemplate(ctx context.Context, database *store.Store) error {
	if err := writeTemplate(ctx, func(t textversionstest.Failer) { writeStaleIssues(t, database) }); err != nil {
		return fmt.Errorf("write the issues: %w", err)
	}
	if err := fillTemplateEvents(ctx, database); err != nil {
		return fmt.Errorf("fill the issues' events: %w", err)
	}
	narrowed := staleIssues * (len(staleWords) - 1)
	if swept, err := SweepToEnd(ctx, database); err != nil || swept.Narrowed != narrowed || swept.KeptWhole != 1 {
		return fmt.Errorf("the sweep did %+v, %v; want %d replaced issue versions narrowed and 1 kept whole", swept, err, narrowed)
	}

	rows, err := database.Pool.Query(ctx, `
		select distinct v.spec_artifact_id::text, v.spec_version, (tsvector_to_array(a.search))[1]
		  from search_text_versions_spec s
		  join search_text_versions v on v.kind = 'issue' and v.id = s.id and v.event_seq = s.event_seq
		  join artifact_versions a on a.artifact_id = v.spec_artifact_id and a.number = v.spec_version
		 where s.spec_vector = 'version' and v.id = $1
		 order by 2`, textversionstest.Project+"-1")
	if err != nil {
		return fmt.Errorf("read the spec versions the first issue's marked rows name: %w", err)
	}
	type differing struct {
		version textversionstest.SpecVersion
		dropped string
	}
	written, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (differing, error) {
		d := differing{version: textversionstest.SpecVersion{Issue: textversionstest.Project + "-1"}}
		err := row.Scan(&d.version.Artifact, &d.version.Number, &d.dropped)
		return d, err
	})
	if err != nil || len(written) != len(staleWords)-1 {
		return fmt.Errorf("the first issue's marked rows name the spec versions %v, %v; want %d", written, err, len(staleWords)-1)
	}

	var before, after string
	if err := database.Pool.QueryRow(ctx, `select token::text from search_text_versions_fill where id = 1`).Scan(&before); err != nil {
		return fmt.Errorf("read the cursor row's token: %w", err)
	}
	if err := writeTemplate(ctx, func(t textversionstest.Failer) {
		for _, d := range written {
			textversionstest.WriteDifferingSpecVector(t, database.Pool, d.version)
		}
		// The reset of the earlier build's fill: its emptyTableQuery, emptyCursorQuery and
		// createCursorQuery, which names the columns it knows.
		textversionstest.Commit(t, database, func(tx pgx.Tx) {
			for _, statement := range []string{`delete from public.search_text_versions`, `delete from public.search_text_versions_fill`} {
				if _, err := tx.Exec(ctx, statement); err != nil {
					t.Fatalf("empty the keyword table as an earlier build's fill does (%s): %v", statement, err)
				}
			}
			if _, err := tx.Exec(ctx, `insert into public.search_text_versions_fill (id, event_id, holder, rules) values (1, 0, $1, $2)
			    on conflict (id) do nothing`, nil, RulesVersion); err != nil {
				t.Fatalf("write the cursor row again as an earlier build's fill does: %v", err)
			}
		})
	}); err != nil {
		return fmt.Errorf("write the differing spec vectors and empty the table as an earlier build's fill does: %w", err)
	}
	if err := fillTemplateEvents(ctx, database); err != nil {
		return fmt.Errorf("fill the issues' events again: %w", err)
	}
	if err := database.Pool.QueryRow(ctx, `select token::text from search_text_versions_fill where id = 1`).Scan(&after); err != nil {
		return fmt.Errorf("read the token of the cursor row written again: %w", err)
	}
	if after == before {
		return fmt.Errorf("the cursor row written again holds the token %s of the row before it; want a new one", after)
	}
	var marks, rowMarks, apart int
	if err := database.Pool.QueryRow(ctx, `
		select count(*),
		       count(*) filter (where s.spec_vector = 'row'),
		       count(*) filter (where s.spec_vector = 'version' and a.search is not null
		                          and v.search <> (ts_filter(v.search, '{a}') || setweight(a.search, 'C')))
		  from search_text_versions_spec s
		  join search_text_versions v on v.kind = 'issue' and v.id = s.id and v.event_seq = s.event_seq
		  left join artifact_versions a on a.artifact_id = v.spec_artifact_id and a.number = v.spec_version`).Scan(&marks, &rowMarks, &apart); err != nil {
		return fmt.Errorf("read the marks the earlier fill left: %w", err)
	}
	if marks != staleMarkCount || rowMarks != 1 || apart != len(written) {
		return fmt.Errorf("the earlier fill left %d marks (%d 'row'), of which %d name a row that does not recompose; want %d (1 'row'), and %d: the test needs marks a relation that counted them would answer another search for",
			marks, rowMarks, apart, staleMarkCount, len(written))
	}

	dropped := make([]string, len(written))
	for index, d := range written {
		dropped[index] = d.dropped
	}
	read, err := readStaleRelation(ctx, database, dropped)
	if err != nil {
		return err
	}
	staleRead = read
	return nil
}

// writeStaleIssues writes fillStaleTemplate's issues, in project ACME, which it writes too.
func writeStaleIssues(t textversionstest.Failer, database *store.Store) {
	textversionstest.SeedProject(t, database)
	broker := events.NewBroker()
	const title = "Rotate the signing keys"
	markdown := func(number int) string {
		word := staleWords[number-1]
		return "# Rotation " + word + "\n\nMove each signing key to its successor, then audit the verifiers of " + word + "."
	}
	for n := 1; n <= staleIssues; n++ {
		var issue textversionstest.WrittenIssue
		textversionstest.Commit(t, database, func(tx pgx.Tx) {
			issue = textversionstest.InsertIssue(t, tx, n, title, markdown(1))
			textversionstest.AppendEvents(t, tx, broker, issue.Event("issue.created", title))
		})
		for number := 2; number <= len(staleWords); number++ {
			textversionstest.Commit(t, database, func(tx pgx.Tx) {
				textversionstest.AppendEvents(t, tx, broker, issue.InsertVersion(t, tx, number, markdown(number)))
			})
		}
	}
	var keptWhole textversionstest.WrittenIssue
	textversionstest.Commit(t, database, func(tx pgx.Tx) {
		keptWhole = textversionstest.InsertIssue(t, tx, staleIssues+1, title)
		textversionstest.AppendEvents(t, tx, broker, keptWhole.Event("issue.created", title))
	})
	textversionstest.Commit(t, database, func(tx pgx.Tx) {
		textversionstest.AppendEvents(t, tx, broker, keptWhole.Event("issue.updated", title+" again"))
	})
}

// readStaleRelation reads what the relation answers over fillStaleTemplate's rows and marks: each
// issue row, at a cut at which it holds, its start, whether the relation answers it with its
// stored vector as its search and as its match_search; and at each replaced version's cut, for each
// of dropped, the lexemes the differing spec vectors dropped, the rows a search at a past time
// answers with their rank, beside the marks and then with every mark deleted, in one transaction
// that it rolls back, so the marks stand once it returns.
func readStaleRelation(ctx context.Context, database *store.Store, dropped []string) (staleRelation, error) {
	var read staleRelation
	rows, err := database.Pool.Query(ctx, `
		select v.id, v.event_seq, v.started_at,
		       not exists (select from search_text_versions n where n.kind = 'issue' and n.id = v.id and n.event_seq > v.event_seq)
		  from search_text_versions v
		 where v.kind = 'issue'
		 order by v.id, v.event_seq`)
	if err != nil {
		return read, fmt.Errorf("read the issue rows: %w", err)
	}
	var cuts []time.Time
	read.rows, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (staleRow, error) {
		var r staleRow
		var latest bool
		err := row.Scan(&r.id, &r.seq, &r.startedAt, &latest)
		if err == nil && !latest {
			cuts = append(cuts, r.startedAt)
		}
		return r, err
	})
	if err != nil || len(read.rows) == 0 {
		return read, fmt.Errorf("read the issue rows: %d rows, %v; want some", len(read.rows), err)
	}
	for index := range read.rows {
		row := &read.rows[index]
		if err := database.Pool.QueryRow(ctx, `
			select r.search = v.search, r.match_search = v.search
			  from `+store.TextVersions{Cut: row.startedAt}.SQL()+` r
			  join search_text_versions v on v.kind = r.kind and v.id = r.id and v.event_seq = r.event_seq
			 where r.kind = 'issue' and r.id = $1 and r.event_seq = $2`, row.id, row.seq).Scan(&row.stored, &row.matched); err != nil {
			return read, fmt.Errorf("read %s/%d through the relation at its start, %s: %w", row.id, row.seq, row.startedAt, err)
		}
	}
	// Each search matches match_search by the query's words alone, its querytree with each phrase
	// operator made &, as a search at a past time does (api.searchAsOfQueryWords), and keeps and
	// ranks the rows whose search matches the query.
	searches := func(tx pgx.Tx) ([]string, error) {
		var answers []string
		for _, cut := range cuts {
			for _, word := range dropped {
				var hits []string
				if err := tx.QueryRow(ctx, `
					select coalesce(array_agg(r.id || '/' || r.event_seq || ' ' || ts_rank_cd(r.search, x.q)::text order by r.id, r.event_seq), '{}')
					  from `+store.TextVersions{Cut: cut}.SQL()+` r
					  cross join (select quote_literal($1::text)::tsquery as q) x
					 where r.kind = 'issue' and r.match_search @@ regexp_replace(querytree(x.q), '<[0-9]*-?>', '&', 'g')::tsquery and r.search @@ x.q`, word).Scan(&hits); err != nil {
					return nil, fmt.Errorf("search for %q at %s: %w", word, cut, err)
				}
				answers = append(answers, fmt.Sprintf("%q at %s: %v", word, cut.Format(time.RFC3339Nano), hits))
			}
		}
		return answers, nil
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return read, fmt.Errorf("begin the searches: %w", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if read.marked, err = searches(tx); err != nil {
		return read, err
	}
	if _, err := tx.Exec(ctx, `delete from search_text_versions_spec`); err != nil {
		return read, fmt.Errorf("delete the marks for the searches with none: %w", err)
	}
	if read.unmarked, err = searches(tx); err != nil {
		return read, err
	}
	return read, nil
}

// fillKeptRoundTemplate is keptRoundTemplate's Fill, which writes as fillKindsTemplate does, and
// fills nothing. It keeps the issue it wrote in keptRoundIssue once it has returned.
func fillKeptRoundTemplate(ctx context.Context, database *store.Store) error {
	var issue textversionstest.WrittenIssue
	if err := writeTemplate(ctx, func(t textversionstest.Failer) {
		textversionstest.SeedProject(t, database)
		issue = writeKeptRound(t, database)
	}); err != nil {
		return fmt.Errorf("write the issue: %w", err)
	}
	keptRoundIssue = issue
	return nil
}

// keptRoundTitle is the title of the issue writeKeptRound writes, and keptRoundSpec its spec
// version number's markdown.
const keptRoundTitle = "Rotate the signing keys"

func keptRoundSpec(number int) string {
	return fmt.Sprintf("# Rotation step %d\n\nMove each signing key to its successor, then audit verifier %d.", number, number)
}

// writeKeptRound writes issue ACME-1 with its spec at versions 1 to keptRoundLeft+1
// (keptRoundSpec), its issue.created and an artifact.version of each later version in one
// transaction, and answers it. Then, in a transaction of its own, the vector of each of the first
// keptRoundLeft spec versions, each of which a replaced version names, goes, its markdown kept:
// the trigger that copies a vector into document_search, which holds no null one, is off while
// the update runs.
func writeKeptRound(t textversionstest.Failer, database *store.Store) textversionstest.WrittenIssue {
	broker := events.NewBroker()
	var issue textversionstest.WrittenIssue
	textversionstest.Commit(t, database, func(tx pgx.Tx) {
		issue = textversionstest.InsertIssue(t, tx, 1, keptRoundTitle, keptRoundSpec(1))
		written := []model.Event{issue.Event("issue.created", keptRoundTitle)}
		for number := 2; number <= keptRoundLeft+1; number++ {
			written = append(written, issue.InsertVersion(t, tx, number, keptRoundSpec(number)))
		}
		textversionstest.AppendEvents(t, tx, broker, written...)
	})
	textversionstest.Commit(t, database, func(tx pgx.Tx) {
		for _, statement := range []string{
			`alter table artifact_versions disable trigger artifact_versions_document_search`,
			`update artifact_versions set search = null where artifact_id = $1::uuid and number <= $2`,
			`alter table artifact_versions enable trigger artifact_versions_document_search`,
		} {
			var args []any
			if strings.HasPrefix(statement, "update") {
				args = []any{issue.Artifact, keptRoundLeft}
			}
			if _, err := tx.Exec(t.Context(), statement, args...); err != nil {
				t.Fatalf("null the vectors of %s's spec versions up to %d (%s): %v", issue.Key, keptRoundLeft, statement, err)
			}
		}
	})
	return issue
}

// writeTemplate runs write, a template's writes of its fixture, through a templateFailer on ctx,
// and answers the error that failer's Fatalf panicked with, nil where write returned. Any other
// panic goes on.
func writeTemplate(ctx context.Context, write func(t textversionstest.Failer)) (err error) {
	defer func() {
		recovered := recover()
		if recovered == nil {
			return
		}
		failure, ok := recovered.(templateFailure)
		if !ok {
			panic(recovered)
		}
		err = failure.err
	}()
	write(templateFailer{ctx: ctx})
	return nil
}

// templateFailer is the textversionstest.Failer a template's Fill writes its fixture through, since
// a Fill has a context and a store and no test: its Context is the Fill's, and its Fatalf panics
// with a templateFailure, which writeTemplate recovers and answers as the Fill's error, so the
// write stops at its first failure as a test's Fatalf stops it.
type templateFailer struct{ ctx context.Context }

func (templateFailer) Helper() {}

func (f templateFailer) Context() context.Context { return f.ctx }

func (templateFailer) Fatalf(format string, args ...any) {
	panic(templateFailure{err: fmt.Errorf(format, args...)})
}

// templateFailure is the panic of templateFailer's Fatalf.
type templateFailure struct{ err error }
