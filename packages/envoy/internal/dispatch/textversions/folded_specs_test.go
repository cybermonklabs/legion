package textversions

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/textversions/textversionstest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

func writeIssueWithOldSpecs(t *testing.T, database *store.Store, broker *events.Broker, n int) {
	t.Helper()
	const title = "Stow the marlinspike forward"
	spec := func(number int) string {
		text := fmt.Sprintf("Rope of turn%d.\n\n%s\n\nThe marlinspike lies aft.\n", number, strings.Repeat("Coil it down by the mast. ", 1+number%7))
		if number > 60 {
			text += "\nThe anchor lies below.\n"
		}
		return text
	}
	var issue textversionstest.WrittenIssue
	textversionstest.Commit(t, database, func(tx pgx.Tx) {
		issue = textversionstest.InsertIssue(t, tx, n, title, spec(1))
		textversionstest.AppendEvents(t, tx, broker, issue.Event("issue.created", title))
	})
	for number := 2; number <= 101; number++ {
		textversionstest.Commit(t, database, func(tx pgx.Tx) {
			saved := issue.InsertVersion(t, tx, number, spec(number))
			if slices.Contains([]int{3, 30, 61, 90, 101}, number) {
				textversionstest.AppendEvents(t, tx, broker, saved)
			}
		})
	}
}

func foldSpecs(t *testing.T, database *store.Store) versions.FoldReport {
	t.Helper()
	room := func(context.Context, pgx.Tx, string) (bool, error) { return true, nil }
	report, err := versions.Fold(t.Context(), database.Pool, room, HoldFoldedSpecs, versions.DefaultFoldLimits, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("versions.Fold: %v", err)
	}
	return report
}

// TestAnIssueVersionWithAFoldedSpecAnswersEachQueryAsBefore narrows the versions of one issue before their specs are folded
// and those of another after it.
func TestAnIssueVersionWithAFoldedSpecAnswersEachQueryAsBefore(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	textversionstest.SeedProject(t, database)
	broker := events.NewBroker()
	fill := func() {
		t.Helper()
		if err := FillToHorizon(t.Context(), database, events.NewHorizon(database.Pool), versions.HeadForm); err != nil {
			t.Fatalf("fill the keyword table: %v", err)
		}
	}
	sweep := func(when string) {
		t.Helper()
		if swept, err := SweepToEnd(t.Context(), database); err != nil || swept.Narrowed != 5 || swept.Left != 0 || swept.Changed != 0 {
			t.Errorf("the sweep %s did %+v, %v; want the 5 replaced versions of one issue narrowed, none left and no spec changed", when, swept, err)
		}
	}
	writeIssueWithOldSpecs(t, database, broker, 1)
	fill()
	sweep("before the fold")
	writeIssueWithOldSpecs(t, database, broker, 2)
	fill()

	holder, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := holder.Exec(t.Context(), `select from search_text_versions_fill where id = 1 for update`); err != nil {
		t.Fatal(err)
	}
	if report := foldSpecs(t, database); report.Skipped != 2 || report.Versions != 0 || report.Failed != 0 {
		t.Errorf("while the fill holds its cursor the fold did %+v, want both documents given back", report)
	}
	var bytes int
	if err := database.Pool.QueryRow(t.Context(), `select pg_relation_size('artifact_version_sections')`).Scan(&bytes); err != nil || bytes != 0 {
		t.Errorf("a fold that gives its sections back leaves %d bytes of dead rows, %v; want it to ask for the cursor before it writes", bytes, err)
	}
	if err := holder.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if report := foldSpecs(t, database); report.Versions != 200 || report.Left != 0 {
		t.Fatalf("the fold did %+v, want the 100 old specs of each issue folded", report)
	}
	sweep("after the fold")

	rows := slices.DeleteFunc(issueRowsUnderTheRule(t, database), func(row ruleRow) bool { return row.mark != "version" })
	if len(rows) != 10 {
		t.Fatalf("%d issue versions are narrowed, want 5 of each issue", len(rows))
	}
	requireWhole := func() {
		t.Helper()
		for _, row := range rows {
			requireTheRelationGivesTheWholeVector(t, database, row)
		}
	}
	requireWhole()
	query := versions.Query{
		From: "q", Words: "q.tsq",
		Needed: `case when querytree(q.tsq) in ('T', '') then null else regexp_replace(querytree(q.tsq), '<[0-9]*-?>', '&', 'g')::tsquery end`,
	}
	for what, words := range map[string]string{
		"a word of the title":                      "stow",
		"a word of the spec":                       "mast",
		"a word of both":                           "marlinspike",
		"a word of the title and one of the spec":  "forward mast",
		"a phrase across the title and the spec":   `"forward rope"`,
		"a phrase of the spec":                     `"marlinspike lies aft"`,
		"a word and one to leave out":              "marlinspike -anchor",
		"a word to leave out alone":                "-anchor",
		"a word of one spec":                       "turn30",
		"a word of the title or one that none has": "stow or barnacle",
	} {
		matches := 0
		for _, row := range rows {
			relation := store.TextVersions{Cut: row.startedAt}
			var matched, same bool
			if err := database.Pool.QueryRow(t.Context(), `
				with q as materialized (select websearch_to_tsquery('english', $3) as tsq)
				select w.search @@ q.tsq,
				       w.search @@ q.tsq is not distinct from p.search @@ q.tsq and ts_rank_cd(w.search, q.tsq, 32) is not distinct from ts_rank_cd(p.search, q.tsq, 32)
				  from q cross join `+relation.SQL()+` w cross join `+relation.SQLForQuery(query)+` p
				 where w.kind = 'issue' and w.id = $1 and w.event_seq = $2 and p.kind = 'issue' and p.id = $1 and p.event_seq = $2`,
				row.id, row.seq, words).Scan(&matched, &same); err != nil {
				t.Fatalf("ask %s/%d for %s: %v", row.id, row.seq, what, err)
			}
			if matched {
				matches++
			}
			if !same {
				t.Errorf("for %s, %s/%d matches or ranks otherwise than by its whole vector", what, row.id, row.seq)
			}
		}
		if matches == 0 {
			t.Errorf("no issue version matches %s, so it compares little", what)
		}
	}

	if _, err := database.Pool.Exec(t.Context(), `delete from artifact_version_sections where section = 21`); err != nil {
		t.Fatal(err)
	}
	var unfolded int
	if err := database.Pool.QueryRow(t.Context(), `select sum(artifact_version_unfold(artifact_id, section)) from (values (1), (21)) sections (section)
		cross join (select distinct artifact_id from artifact_version_sections) folded`).Scan(&unfolded); err != nil || unfolded != 80 {
		t.Fatalf("artifact_version_unfold gives %d versions their words, %v; want 20 from each of two sections of two specs", unfolded, err)
	}
	if swept, err := SweepToEnd(t.Context(), database); err != nil || swept.Changed != 0 || swept.Left != 0 {
		t.Errorf("once two sections are unfolded, one of them without its rows, the sweep did %+v, %v; want no spec changed and none left", swept, err)
	}
	requireWhole()
}
