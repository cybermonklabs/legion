package textversions

import (
	"errors"
	"io"
	"math"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/textversions/textversionstest"
)

// specVectorsHeldSwitch is the environment variable that runs
// TestTheSpecVectorIsStoredOnceAndTheTableKeepsItsSizePerVersion as its negative control: set to
// 1, the pass is held (textversionstest.HoldSpecVectors), so the rule is off, every issue row
// stays whole, and the test fails naming the table and the issue kind. Unset, as CI runs it, the
// rule is on.
const specVectorsHeldSwitch = "DISPATCH_SPEC_VECTORS_HELD"

// sizeScale is the issues of the size test's fixture (textversionstest.WriteProductionShape): 24,
// which gives 157 issue rows, 384 comment rows, 40 ask rows and 46 message rows, enough to stand
// in production's ratios within the test's tolerances.
const sizeScale = 24

// issueSweptShare bounds the issue kind's live bytes a row once swept (pg_column_size of body and
// search, and the marks' bytes) as a share of what the same fixture's issue rows hold whole, read
// in the same run before the sweep, so an edit of the markdown the fixture reads, which moves both,
// leaves the bound where it is. On 2026-12-02, on the pod's PostgreSQL, the fixture's issue rows
// held 18,379 bytes a row whole and 10,989 swept, a share of 0.598: its 24 latest versions stay
// whole at 18,768, and its 133 replaced versions came to 9,585 with their marks of 22.9 bytes
// each, 122 of them narrowed. The bound is 0.63, about 5 % more. With the rule off
// (specVectorsHeldSwitch) every issue row stays whole, a share of 1.0, which fails it by a wide
// margin. The rule leaves the posts alone, so their live bytes after the sweep equal those before
// it, with the rule on or off.
const issueSweptShare = 0.63

// TestTheSpecVectorIsStoredOnceAndTheTableKeepsItsSizePerVersion fills a fixture of production's
// shape (textversionstest.WriteProductionShape) with every row whole (FillToHorizon), holds it to
// the production figures it stands for (textversionstest.Production), runs one whole sweep of the
// pass (SweepToEnd), and reads the live bytes a row and an item of each kind before and after it,
// with those of the issues' latest versions apart from their replaced ones. It fails, naming
// search_text_versions and the kind, where the issue kind's bytes a row after the sweep pass
// issueSweptShare of those it held whole, and where a post kind's live bytes after the sweep
// differ from those before it. With specVectorsHeldSwitch set, the sweep is held and writes
// nothing, and the issue kind fails its bound.
func TestTheSpecVectorIsStoredOnceAndTheTableKeepsItsSizePerVersion(t *testing.T) {
	t.Parallel()
	began := time.Now()
	held := os.Getenv(specVectorsHeldSwitch) == "1"
	database := storetest.Open(t)
	textversionstest.SeedProject(t, database)
	broker := events.NewBroker()
	ctx := t.Context()
	shape := textversionstest.WriteProductionShape(t, database, broker, sizeScale)
	written := time.Since(began)
	if err := FillToHorizon(ctx, database, events.NewHorizon(database.Pool)); err != nil {
		t.Fatalf("fill the fixture's %d events: %v", shape.Events, err)
	}
	filled := time.Since(began)
	before := keywordBytes(t, database)
	requireProductionShape(t, database, before)

	if held {
		textversionstest.HoldSpecVectors(t, database)
	}
	swept, err := SweepToEnd(ctx, database)
	switch {
	case held && !errors.Is(err, ErrSpecVectorsHeld):
		t.Fatalf("the sweep held by a process of an earlier build answered %+v, %v; want ErrSpecVectorsHeld", swept, err)
	case !held && err != nil:
		t.Fatalf("the sweep answered %v", err)
	case !held && swept.Narrowed == 0:
		t.Fatalf("the sweep narrowed no issue row: %+v", swept)
	}
	after := keywordBytes(t, database)
	t.Logf("the sweep (held: %t) examined %d issue rows, narrowed %d, kept %d whole and left %d; the narrowed rows' vectors held %d bytes before and %d after",
		held, swept.Examined, swept.Narrowed, swept.KeptWhole, swept.Left, swept.BytesBefore, swept.BytesAfter)

	for _, production := range textversionstest.Production {
		kind := production.Kind
		was, is := before[kind], after[kind]
		t.Logf("search_text_versions %s: %d rows, %d items; before the sweep %.0f bytes a row, %.0f bytes an item; after it %.0f bytes a row, %.0f bytes an item, a share of %.3f (production whole: %.0f bytes a row)",
			kind, is.rows, is.items, was.aRow(), was.anItem(), is.aRow(), is.anItem(), is.aRow()/was.aRow(), production.BytesARow())
	}
	was, is := before["issue"], after["issue"]
	t.Logf("search_text_versions issue, latest versions: %d rows, %.0f bytes a row before the sweep and %.0f after; replaced versions: %d rows, %.0f bytes a row before and %.0f after, with %d marks of %.1f bytes each",
		is.latestRows, perRow(was.latestBytes, was.latestRows), perRow(is.latestBytes, is.latestRows),
		is.rows-is.latestRows, perRow(was.bytes-was.latestBytes, was.rows-was.latestRows), perRow(is.bytes-is.latestBytes, is.rows-is.latestRows),
		is.marks, perRow(is.markBytes, is.marks))
	if share := is.aRow() / was.aRow(); share > issueSweptShare {
		t.Errorf("search_text_versions holds %.0f live bytes a row of kind issue after the sweep, %.3f of the %.0f it held whole, past its bound of %.2f",
			is.aRow(), share, was.aRow(), issueSweptShare)
	}
	for _, production := range textversionstest.Production[1:] {
		kind := production.Kind
		if was, is := before[kind], after[kind]; is.rows != was.rows || is.bytes != was.bytes {
			t.Errorf("search_text_versions holds %d rows of kind %s of %d live bytes after the sweep, and held %d of %d before it; the rule leaves the posts whole",
				is.rows, kind, is.bytes, was.rows, was.bytes)
		}
	}
	t.Logf("the test took %s: %s to write the fixture, %s to fill it, %s to check it and sweep it",
		time.Since(began).Round(time.Millisecond), written.Round(time.Millisecond), (filled - written).Round(time.Millisecond),
		(time.Since(began) - filled).Round(time.Millisecond))
}

// TestTheSweepStoresAReplacedIssueVersionsSpecVectorOnce fills a fixture of production's shape
// and sweeps it (SweepToEnd). Each replaced issue version is then marked 'version', and holds its
// key and title with the spec's lexemes without positions, exactly where its whole vector as
// main writes it (issue_search_vector) equals ts_filter(whole, '{a}') || setweight(av.search, 'C')
// within the size guard, and is marked 'row' and holds its whole vector elsewhere: the fixture's
// differing document vectors, its halved spec and its version with no markdown among them. Each
// issue's latest version is whole and unmarked, and every mark names an issue row. No comparison
// raises: the sweep answers no error. The relation (store.TextVersions) gives each 'version' row's
// whole vector back at a cut at which that version holds. A second sweep writes nothing. Once the
// fill writes a new spec version of an issue, the next batch narrows the version it replaced: a
// batch over the issue's key (filler.sweepKeys) for one issue, and the next whole sweep for
// another.
func TestTheSweepStoresAReplacedIssueVersionsSpecVectorOnce(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	textversionstest.SeedProject(t, database)
	broker := events.NewBroker()
	ctx := t.Context()
	shape := textversionstest.WriteProductionShape(t, database, broker, 8)
	if err := FillToHorizon(ctx, database, events.NewHorizon(database.Pool)); err != nil {
		t.Fatalf("fill the fixture: %v", err)
	}
	swept, err := SweepToEnd(ctx, database)
	if err != nil {
		t.Fatalf("the sweep answered %v", err)
	}
	if swept.Narrowed == 0 || swept.KeptWhole == 0 || swept.Left != 0 {
		t.Fatalf("the sweep did %+v; want rows narrowed and rows kept whole, and none left", swept)
	}

	rows := issueRowsUnderTheRule(t, database)
	special := map[textversionstest.SpecVersion]string{shape.Halved: "the halved spec", shape.NoMarkdown: "the version with no markdown"}
	for _, version := range shape.Differing {
		special[version] = "a differing document vector"
	}
	examined, narrowed := 0, 0
	seen := map[string]int{}
	for _, row := range rows {
		version := textversionstest.SpecVersion{Issue: row.id, Artifact: row.artifact, Number: row.number}
		switch {
		case row.latest:
			if row.mark != "" || !row.storedWhole {
				t.Errorf("%s/%d, the issue's latest version, is marked %q and holds its whole vector: %t; want it unmarked and whole", row.id, row.seq, row.mark, row.storedWhole)
			}
		case row.mark != row.expected:
			t.Errorf("%s/%d, a replaced version of spec version %d, is marked %q; the rule decides %q", row.id, row.seq, row.number, row.mark, row.expected)
		case row.mark == "version" && !row.storedNarrowed:
			t.Errorf("%s/%d is marked 'version' and does not hold ts_filter(whole, '{a}') || strip(av.search)", row.id, row.seq)
		case row.mark == "row" && !row.storedWhole:
			t.Errorf("%s/%d is marked 'row' and does not hold its whole vector", row.id, row.seq)
		}
		if what, ok := special[version]; ok && !row.latest {
			seen[what]++
			if row.mark != "row" {
				t.Errorf("%s/%d names %s (version %d) and is marked %q; want 'row'", row.id, row.seq, what, row.number, row.mark)
			}
		}
		if version == shape.Halved && row.wholeLexemes >= row.specLexemes {
			t.Errorf("%s/%d, of the halved spec, holds %d lexemes and its spec version %d; issue_search_vector did not halve it", row.id, row.seq, row.wholeLexemes, row.specLexemes)
		}
		if !row.latest {
			examined++
			if row.mark == "version" {
				narrowed++
			}
		}
	}
	for _, what := range []string{"the halved spec", "the version with no markdown", "a differing document vector"} {
		if seen[what] == 0 {
			t.Errorf("no replaced issue version names %s; the fixture must hold one", what)
		}
	}
	if examined != swept.Examined || narrowed != swept.Narrowed {
		t.Errorf("the sweep examined %d rows and narrowed %d; the table holds %d replaced rows, %d of them narrowed", swept.Examined, swept.Narrowed, examined, narrowed)
	}
	requireMarksNameIssueRows(t, database)
	for _, row := range rows {
		if row.mark == "version" {
			requireTheRelationGivesTheWholeVector(t, database, row)
		}
	}

	again, err := SweepToEnd(ctx, database)
	if err != nil || again != (SpecVectorSweep{}) {
		t.Fatalf("a second sweep did %+v, %v; want nothing", again, err)
	}

	// A new spec version of two issues whose latest version recomposes: the first is narrowed by a
	// batch over its key, the second by the next whole sweep.
	var renewed []textversionstest.ShapeIssue
	for _, row := range rows {
		if row.latest && row.expected == "version" && len(renewed) < 2 {
			for _, issue := range shape.Issues {
				if issue.Key == row.id {
					renewed = append(renewed, issue)
				}
			}
		}
	}
	if len(renewed) < 2 {
		t.Fatalf("the fixture has %d issues whose latest version recomposes; the test needs two", len(renewed))
	}
	for _, issue := range renewed {
		number := issue.SpecVersions + 1
		textversionstest.Commit(t, database, func(tx pgx.Tx) {
			textversionstest.AppendEvents(t, tx, broker, issue.InsertVersion(t, tx, number, issue.Markdown+"\n\nThe audit confirms each rotation."))
		})
	}
	if err := FillToHorizon(ctx, database, events.NewHorizon(database.Pool)); err != nil {
		t.Fatalf("fill the new spec versions: %v", err)
	}
	fill := testFiller(database, nil, io.Discard)
	byKey, err := fill.sweepKeys(ctx, []string{renewed[0].Key})
	if err != nil || byKey.examined != 1 || byKey.narrowed != 1 || byKey.full {
		t.Fatalf("the batch over %s did %+v, %v; want the version the new one replaced examined and narrowed", renewed[0].Key, byKey, err)
	}
	next, err := SweepToEnd(ctx, database)
	if err != nil || next.Examined != 1 || next.Narrowed != 1 {
		t.Fatalf("the sweep after %s's new version did %+v, %v; want the version it replaced examined and narrowed", renewed[1].Key, next, err)
	}
	for _, row := range issueRowsUnderTheRule(t, database) {
		for _, issue := range renewed {
			if row.id != issue.Key {
				continue
			}
			switch {
			case row.latest && (row.number != issue.SpecVersions+1 || row.mark != "" || !row.storedWhole):
				t.Errorf("%s/%d, the new latest version, names spec version %d, is marked %q and whole: %t; want version %d, unmarked and whole",
					row.id, row.seq, row.number, row.mark, row.storedWhole, issue.SpecVersions+1)
			case !row.latest && row.mark != row.expected:
				t.Errorf("%s/%d, replaced, is marked %q; the rule decides %q", row.id, row.seq, row.mark, row.expected)
			}
		}
	}
}

// kindBytes is one kind's rows of the keyword table and their live bytes: of their body and
// search (pg_column_size), and of the issue kind the marks' columns too, which are counted with
// the replaced rows they mark.
type kindBytes struct {
	rows, items, latestRows int
	bytes, latestBytes      int64
	marks                   int
	markBytes               int64
}

// aRow and anItem are the kind's live bytes a row and an item.
func (k kindBytes) aRow() float64   { return perRow(k.bytes, k.rows) }
func (k kindBytes) anItem() float64 { return perRow(k.bytes, k.items) }

// perRow is bytes over rows, 0 for no row.
func perRow(bytes int64, rows int) float64 {
	if rows == 0 {
		return 0
	}
	return float64(bytes) / float64(rows)
}

// keywordBytes reads the keyword table's rows, items and live bytes by kind, with the issues'
// latest versions apart, and the marks' bytes counted to the issue kind.
func keywordBytes(t *testing.T, database *store.Store) map[string]kindBytes {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select v.kind, count(*), count(distinct v.id), count(*) filter (where l.latest),
		       sum(pg_column_size(v.body) + pg_column_size(v.search)),
		       coalesce(sum(pg_column_size(v.body) + pg_column_size(v.search)) filter (where l.latest), 0)
		  from search_text_versions v
		  cross join lateral (select not exists (select from search_text_versions n
		                                          where n.kind = v.kind and n.id = v.id and n.event_seq > v.event_seq) as latest) l
		 group by v.kind`)
	if err != nil {
		t.Fatalf("read the keyword table's bytes: %v", err)
	}
	defer rows.Close()
	kinds := map[string]kindBytes{}
	for rows.Next() {
		var kind string
		var k kindBytes
		if err := rows.Scan(&kind, &k.rows, &k.items, &k.latestRows, &k.bytes, &k.latestBytes); err != nil {
			t.Fatalf("read the keyword table's bytes: %v", err)
		}
		kinds[kind] = k
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the keyword table's bytes: %v", err)
	}
	issue := kinds["issue"]
	if err := database.Pool.QueryRow(t.Context(), `
		select count(*), coalesce(sum(pg_column_size(s.id) + pg_column_size(s.event_seq) + pg_column_size(s.spec_vector)
		                              + coalesce(pg_column_size(s.spec_vector_bytes), 0)), 0)
		  from search_text_versions_spec s`).Scan(&issue.marks, &issue.markBytes); err != nil {
		t.Fatalf("read the marks' bytes: %v", err)
	}
	issue.bytes += issue.markBytes
	kinds["issue"] = issue
	return kinds
}

// requireProductionShape holds the fixture, filled with every row whole, to the production figures
// it stands for: each kind's rows an issue within 10 % of production's, its bytes a row within
// 25 %, and the share of issue rows naming a spec version with a vector that do not recompose from
// it within 2 points of production's 7.1 %.
func requireProductionShape(t *testing.T, database *store.Store, kinds map[string]kindBytes) {
	t.Helper()
	issues := kinds["issue"].items
	for _, production := range textversionstest.Production {
		got := kinds[production.Kind]
		rowsAnIssue := float64(got.rows) / float64(issues)
		if math.Abs(rowsAnIssue/production.RowsAnIssue()-1) > 0.10 {
			t.Errorf("the fixture holds %.3f %s rows an issue; production holds %.3f, and the fixture must stand within 10 %%", rowsAnIssue, production.Kind, production.RowsAnIssue())
		}
		if math.Abs(got.aRow()/production.BytesARow()-1) > 0.25 {
			t.Errorf("the fixture's %s rows hold %.0f bytes a row whole; production's hold %.0f, and the fixture must stand within 25 %%", production.Kind, got.aRow(), production.BytesARow())
		}
	}
	var apart, named int
	if err := database.Pool.QueryRow(t.Context(), `
		select count(*) filter (where x.spec_vector is distinct from 'version'), count(*)
		  from search_text_versions v`+specVectorSourceSQL+`
		  cross join lateral (select `+specVectorDecisionSQL+` as spec_vector offset 0) x
		 where v.kind = 'issue' and av.search is not null`).Scan(&apart, &named); err != nil {
		t.Fatalf("read which issue rows recompose: %v", err)
	}
	share := float64(apart) / float64(named)
	want := 1 - float64(textversionstest.ProductionRecomposed)/float64(textversionstest.ProductionRecomposeSample)
	if math.Abs(share-want) > 0.02 {
		t.Errorf("%d of the fixture's %d issue rows naming a spec version with a vector do not recompose (%.1f %%); production's share is %.1f %%, and the fixture must stand within 2 points",
			apart, named, 100*share, 100*want)
	}
	t.Logf("the fixture: %d of %d issue rows naming a spec version with a vector do not recompose (%.1f %%; production %.1f %%)", apart, named, 100*share, 100*want)
}

// ruleRow is an issue row of the keyword table read against the rule: its key, whether it is its
// issue's latest version, the spec version it names, its mark ("" for none), the rule's decision
// for it from its whole vector as main writes it (issue_search_vector), whether it holds that
// whole vector or the narrowed one, and the lexemes of the whole vector and of its spec version's.
type ruleRow struct {
	id                          string
	seq                         int32
	startedAt                   time.Time
	latest                      bool
	artifact                    string
	number                      int
	mark, expected              string
	storedWhole, storedNarrowed bool
	wholeLexemes, specLexemes   int
}

// issueRowsUnderTheRule reads every issue row of the keyword table against the rule, in the key's
// order. The rule is written here again over issue_search_vector, apart from the pass's statement:
// 'version' where the whole vector equals ts_filter(whole, '{a}') || setweight(av.search, 'C')
// and the two parts come to less than 1,000,000 bytes, 'row' elsewhere, and null where the spec
// version has markdown and no vector.
func issueRowsUnderTheRule(t *testing.T, database *store.Store) []ruleRow {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select v.id, v.event_seq, v.started_at,
		       not exists (select from search_text_versions n where n.kind = 'issue' and n.id = v.id and n.event_seq > v.event_seq),
		       coalesce(v.spec_artifact_id::text, ''), coalesce(v.spec_version, 0), coalesce(s.spec_vector, ''),
		       coalesce(case when av.markdown is null then 'row'
		                     when av.search is null then null
		                     when length(av.search) = 0 or pg_column_size(p.head) + pg_column_size(p.spec) >= 1000000 then 'row'
		                     when e.whole = (p.head || p.spec) then 'version'
		                     else 'row' end, ''),
		       v.search = e.whole,
		       coalesce(case when av.search is not null and pg_column_size(p.head) + pg_column_size(p.spec) < 1000000
		                     then v.search = (p.head || strip(av.search)) end, false),
		       length(e.whole), coalesce(length(av.search), 0)
		  from search_text_versions v
		  left join artifact_versions av on av.artifact_id = v.spec_artifact_id and av.number = v.spec_version
		  left join search_text_versions_spec s on s.id = v.id and s.event_seq = v.event_seq
		  cross join lateral (select issue_search_vector(v.id, v.body, av.markdown) as whole offset 0) e
		  cross join lateral (select ts_filter(e.whole, '{a}') as head, setweight(av.search, 'C') as spec offset 0) p
		 where v.kind = 'issue'
		 order by v.id, v.event_seq`)
	if err != nil {
		t.Fatalf("read the issue rows against the rule: %v", err)
	}
	read, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (ruleRow, error) {
		var r ruleRow
		err := row.Scan(&r.id, &r.seq, &r.startedAt, &r.latest, &r.artifact, &r.number, &r.mark, &r.expected,
			&r.storedWhole, &r.storedNarrowed, &r.wholeLexemes, &r.specLexemes)
		return r, err
	})
	if err != nil {
		t.Fatalf("read the issue rows against the rule: %v", err)
	}
	if len(read) == 0 {
		t.Fatal("the keyword table holds no issue row")
	}
	return read
}

// requireMarksNameIssueRows fails the test for a mark of search_text_versions_spec that names no
// issue row of the keyword table: one that names a row of a comment, a message or an ask, or none.
func requireMarksNameIssueRows(t *testing.T, database *store.Store) {
	t.Helper()
	var issues, posts, none int
	if err := database.Pool.QueryRow(t.Context(), `
		select count(*) filter (where v.kind = 'issue'), count(*) filter (where v.kind <> 'issue'), count(*) filter (where v.kind is null)
		  from search_text_versions_spec s
		  left join search_text_versions v on v.id = s.id and v.event_seq = s.event_seq`).Scan(&issues, &posts, &none); err != nil {
		t.Fatalf("read what the marks name: %v", err)
	}
	if issues == 0 || posts != 0 || none != 0 {
		t.Fatalf("search_text_versions_spec holds %d marks of issue rows, %d of post rows and %d of no row; want issue rows' marks alone, at least one", issues, posts, none)
	}
}

// requireTheRelationGivesTheWholeVector holds the relation at row's start, a cut at which row's
// version holds, to answering row's whole vector as main writes it as its search, and its stored,
// narrowed vector as its match_search.
func requireTheRelationGivesTheWholeVector(t *testing.T, database *store.Store, row ruleRow) {
	t.Helper()
	var whole, stored bool
	if err := database.Pool.QueryRow(t.Context(), `
		select r.search = (select issue_search_vector(v.id, v.body, av.markdown)
		                     from search_text_versions v
		                     left join artifact_versions av on av.artifact_id = v.spec_artifact_id and av.number = v.spec_version
		                    where v.kind = 'issue' and v.id = $1 and v.event_seq = $2),
		       r.match_search = (select v.search from search_text_versions v where v.kind = 'issue' and v.id = $1 and v.event_seq = $2)
		  from `+store.TextVersions{Cut: row.startedAt}.SQL()+` r
		 where r.kind = 'issue' and r.id = $1 and r.event_seq = $2`, row.id, row.seq).Scan(&whole, &stored); err != nil {
		t.Fatalf("read %s/%d through the relation at its start, %s: %v", row.id, row.seq, row.startedAt, err)
	}
	if !whole || !stored {
		t.Errorf("at %s the relation answers %s/%d with its whole vector as search: %t, and its stored vector as match_search: %t; want both",
			row.startedAt, row.id, row.seq, whole, stored)
	}
}

// countMarks counts the rows of search_text_versions_spec.
func countMarks(t *testing.T, database *store.Store) int {
	t.Helper()
	var marks int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from search_text_versions_spec`).Scan(&marks); err != nil {
		t.Fatalf("count the keyword table's marks: %v", err)
	}
	return marks
}
