package textversions

import (
	"context"
	"fmt"
	"io"
	"maps"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/textversions/textversionstest"
)

var kindsTemplate = storetest.Filled{Key: "the short specs of each version kind", Fill: fillKindsTemplate}

var kindsWritten textversionstest.VersionKinds

var sweepTemplate = storetest.Filled{Key: "the sweep test's versions", From: &kindsTemplate, Fill: fillSweepTemplate}

type sweepVersions struct {
	kinds       textversionstest.VersionKinds
	halved      textversionstest.SpecVersion
	halvedWhole []wholeVector
}

var sweepWritten sweepVersions

var sizeTemplate = storetest.Filled{Key: "the size test's production shape", Fill: fillSizeTemplate}

var sweptSizeTemplate = storetest.Filled{Key: "the size test's production shape, swept", From: &sizeTemplate, Fill: fillSweptSizeTemplate}

var sizeSwept SpecVectorSweep

func fillKindsTemplate(ctx context.Context, database *store.Store) error {
	var kinds textversionstest.VersionKinds
	if err := textversionstest.WriteFixture(ctx, func(t textversionstest.Failer) {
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

func fillSweepTemplate(ctx context.Context, database *store.Store) error {
	written := sweepVersions{kinds: kindsWritten}
	if err := textversionstest.WriteFixture(ctx, func(t textversionstest.Failer) {
		written.halved = textversionstest.WriteHalvedVersion(t, database, events.NewBroker(), len(written.kinds.Issues)+1)
	}); err != nil {
		return fmt.Errorf("write the halved spec: %w", err)
	}
	if err := fillTemplateEvents(ctx, database); err != nil {
		return fmt.Errorf("fill the halved spec's events: %w", err)
	}
	rows, err := database.Pool.Query(ctx, `
		select v.id, v.event_seq, issue_search_vector(v.id, `+store.TextVersionWordsOf("issue", "v")+`, av.markdown)::text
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

func fillSizeTemplate(ctx context.Context, database *store.Store) error {
	var shape textversionstest.ProductionShape
	if err := textversionstest.WriteFixture(ctx, func(t textversionstest.Failer) {
		textversionstest.SeedProject(t, database)
		shape = textversionstest.WriteProductionShape(t, database, events.NewBroker(), sizeScale)
	}); err != nil {
		return fmt.Errorf("write the production shape at scale %d: %w", sizeScale, err)
	}
	earlier := testFiller(database, events.NewHorizon(database.Pool), io.Discard)
	earlier.rules = &rulesWritingMessages
	if err := earlier.toHorizon(ctx); err != nil {
		return fmt.Errorf("fill the fixture's %d events: %w", shape.Events, err)
	}
	return nil
}

var rulesWritingMessages = newRuleSet(RulesVersion, messageKindRules(), postBody, true)

func messageKindRules() map[string]rule {
	rules := maps.Clone(versionRules)
	for eventType, decide := range versionRules {
		if !strings.HasPrefix(eventType, "message.") {
			continue
		}
		rules[eventType] = func(e event, latest latestVersion) (version, bool, error) {
			v, started, err := decide(e, func(kind, id string) *version {
				if kind == kindComment {
					kind = kindMessage
				}
				return latest(kind, id)
			})
			if started {
				v.Kind = kindMessage
			}
			return v, started, err
		}
	}
	return rules
}

func fillSweptSizeTemplate(ctx context.Context, database *store.Store) error {
	swept, err := SweepToEnd(ctx, database)
	if err != nil {
		return fmt.Errorf("sweep the production shape: %w", err)
	}
	sizeSwept = swept
	return nil
}

var issuesTemplate = storetest.Filled{Key: "three issues' events, unfilled", Fill: fillIssuesTemplate}

var issuesWritten []textversionstest.Written

var filledIssuesTemplate = storetest.Filled{Key: "three issues, filled", From: &issuesTemplate, Fill: fillFilledIssuesTemplate}

var staleTemplate = storetest.Filled{Key: "the marks an earlier build's reset left", Fill: fillStaleTemplate}

type staleRelation struct {
	rows             []staleRow
	marked, unmarked []string
}

type staleRow struct {
	id              string
	seq             int32
	startedAt       time.Time
	stored, matched bool
}

var staleRead staleRelation

var keptRoundTemplate = storetest.Filled{Key: "the kept-key round's issue, unfilled", Fill: fillKeptRoundTemplate}

var keptRoundIssue textversionstest.WrittenIssue

func fillIssuesTemplate(ctx context.Context, database *store.Store) error {
	var written []textversionstest.Written
	if err := textversionstest.WriteFixture(ctx, func(t textversionstest.Failer) {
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

func fillFilledIssuesTemplate(ctx context.Context, database *store.Store) error {
	if err := fillTemplateEvents(ctx, database); err != nil {
		return fmt.Errorf("fill the three issues' events: %w", err)
	}
	return nil
}

func fillTemplateEvents(ctx context.Context, database *store.Store) error {
	return testFiller(database, events.NewHorizon(database.Pool), io.Discard).toHorizon(ctx)
}

func fillStaleTemplate(ctx context.Context, database *store.Store) error {
	if err := textversionstest.WriteFixture(ctx, func(t textversionstest.Failer) { writeStaleIssues(t, database) }); err != nil {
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
	if err := textversionstest.WriteFixture(ctx, func(t textversionstest.Failer) {
		for _, d := range written {
			textversionstest.WriteDifferingSpecVector(t, database.Pool, d.version)
		}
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

func fillKeptRoundTemplate(ctx context.Context, database *store.Store) error {
	var issue textversionstest.WrittenIssue
	if err := textversionstest.WriteFixture(ctx, func(t textversionstest.Failer) {
		textversionstest.SeedProject(t, database)
		issue = writeKeptRound(t, database)
	}); err != nil {
		return fmt.Errorf("write the issue: %w", err)
	}
	keptRoundIssue = issue
	return nil
}

const keptRoundTitle = "Rotate the signing keys"

func keptRoundSpec(number int) string {
	return fmt.Sprintf("# Rotation step %d\n\nMove each signing key to its successor, then audit verifier %d.", number, number)
}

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
