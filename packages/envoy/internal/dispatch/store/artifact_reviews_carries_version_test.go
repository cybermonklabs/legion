package store

import (
	"context"
	"fmt"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	artifactReviewsCarriesVersionVersion         = 20261130181700
	artifactReviewsCarriesVersionBackfillVersion = 20261130181734
)

const previousReleaseReviewInsert = `
		insert into artifact_reviews (id, artifact_id, version, state, kind, actor, reason, ask_id)
		values ($1, $2, $3, $4, $5, $6, $7, $8)`

func answeredCarry(version any) string {
	return fmt.Sprintf("Carried forward from the approval of version %v: the answer to a decision block was the whole change since it.", version)
}

func unchangedCarry(version any) string {
	return fmt.Sprintf("Carried forward from the approval of version %v: this version's text is that version's, unchanged.", version)
}

func reopenedCarry(version any) string {
	return fmt.Sprintf("Carried forward from the approval of version %v: this version's text is that version's, with the questions it showed resolved open again.", version)
}

func restoredCarry(version, restored any) string {
	return fmt.Sprintf("Carried forward from the approval of version %v: this version's text is version %v's, unchanged, which that approval was carried to.", version, restored)
}

func casesCarry(version any, changes string) string {
	return fmt.Sprintf("Carried forward from the approval of version %v: %s, were the whole change since it.", version, changes)
}

func chainCasesCarry(version any, changes string, carriedTo any) string {
	return fmt.Sprintf("Carried forward from the approval of version %v: %s, were the whole change since version %v, which that approval was carried to.", version, changes, carriedTo)
}

const (
	attributesChange = "the server-owned attributes of its ask blocks, which hold no answer"
	checkMarksChange = "the marks its check blocks gained, subject or program, where the approved blocks held neither"
)

// TestTheCarryBackFillMarksOnlyDispatchsCarries holds the two migrations of carries_version to
// the rule: a review is a carry when it is an approval, its reason is one of the sentences
// Dispatch writes when it carries an approval, naming N below the review's own version - the
// three of the earlier releases and the restore of a carried version's text whole, and the carry
// cases' form by its opening and either of its two ends around any changes - and the same
// document holds an approval at version N by an actor of the same kind and id. It carries the
// version the person approved, however many carries stand between, which the rule finds by
// walking the reasons: where one of that actor's approvals at N is no carry, a person's own
// approval of N among them, the walk ends at N, and where each is a carry, it goes on from the
// reason of the newest in docs.ReviewOrder. Every other review carries none.
//
// The database is migrated through the migration before the column's, the store of the release
// before, and holds one issue's documents, versions and reviews as that release writes them: each
// review through its own insert (previousReleaseReviewInsert). Each case is a document of its
// own, so no case's approvals reach another's reviews. Then the store's runner applies the
// column's migration.
//
// Between the two, the release before still serves, and the trigger gives its carry the rule's
// answer though no review of the carry's chain holds a carries_version yet: a carry of a carry
// holds the version the person approved, and a carry at version 4 of a chain of three holds 1 at
// once, while the two carries it walks through still hold null. Then the back-fill runs as its
// migration file holds it, on a connection of its own, in a transaction that stays open while a
// second connection makes the release before's insert of a carry at version 4 of a chain that
// the back-fill is filling: the back-fill never sees that row, and once both have committed it
// holds 1, the trigger's answer. The store's runner then applies the back-fill, a sentence whose
// number is past integer's range failing neither migration, and it writes no row, since each
// already holds the rule's answer. Then, on the migrated store, a review written by the release
// before's insert, which names no carries_version, is filled by the same rule, a plain approval
// with null and each carry of a chain with the version the person approved; and an insert that
// names carries_version null keeps null whatever its reason says. Every seeded review must then
// hold the version its case wants, null included.
func TestTheCarryBackFillMarksOnlyDispatchsCarries(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, migrationBefore(t, artifactReviewsCarriesVersionVersion))
	for _, seed := range []string{
		`insert into projects (key, name, default_assignee) values ('CARRY', 'The carries', 'alice')`,
		`insert into issues (key, project_key, number, title, created_by, rank) values ('CARRY-1', 'CARRY', 1, 'The carries', '{"kind":"user","id":"alice"}', 'U')`,
	} {
		if _, err := store.Pool.Exec(ctx, seed); err != nil {
			t.Fatalf("seed the issue: %v", err)
		}
	}
	document := func(slug string, versions int) string {
		t.Helper()
		var id string
		if err := store.Pool.QueryRow(ctx, `
			insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
			values ('CARRY-1', 'CARRY', $1, $1 || '.md', 'doc', '{"kind":"user","id":"alice"}') returning id::text`, slug).Scan(&id); err != nil {
			t.Fatalf("write the document %s: %v", slug, err)
		}
		for number := 1; number <= versions; number++ {
			if _, err := store.Pool.Exec(ctx, `insert into artifact_versions (artifact_id, number, markdown) values ($1, $2, $3)`,
				id, number, fmt.Sprintf("# %s\n\nVersion %d.", slug, number)); err != nil {
				t.Fatalf("write version %d of %s: %v", number, slug, err)
			}
		}
		return id
	}

	const (
		alice        = `{"kind":"user","id":"alice"}`
		bob          = `{"kind":"user","id":"bob"}`
		aliceSession = `{"kind":"session","id":"alice"}`
	)
	type review struct {
		version int
		state   string
		actor   string
		reason  *string
		want    *int
	}
	type written struct {
		id     string
		label  string
		review review
	}
	var reviews []written
	writeIn := func(ctx context.Context, statement, label, artifactID string, r review) written {
		t.Helper()
		id := uuid.NewString()
		if _, err := store.Pool.Exec(ctx, statement, id, artifactID, r.version, r.state, "person", r.actor, r.reason, nil); err != nil {
			t.Fatalf("%s: write the review: %v", label, err)
		}
		w := written{id: id, label: label, review: r}
		reviews = append(reviews, w)
		return w
	}
	write := func(statement, label, artifactID string, r review) written {
		t.Helper()
		return writeIn(ctx, statement, label, artifactID, r)
	}
	type storedReview struct {
		carries *int
		writer  string
	}
	stored := func() map[string]storedReview {
		t.Helper()
		rows, err := store.Pool.Query(ctx, `
			select r.id::text, r.carries_version, r.xmin::text
			from artifact_reviews r join artifacts a on a.id = r.artifact_id
			where a.issue_key = 'CARRY-1'`)
		if err != nil {
			t.Fatalf("read the reviews: %v", err)
		}
		held := map[string]storedReview{}
		for rows.Next() {
			var id string
			var row storedReview
			if err := rows.Scan(&id, &row.carries, &row.writer); err != nil {
				rows.Close()
				t.Fatalf("read a review: %v", err)
			}
			held[id] = row
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			t.Fatalf("read the reviews: %v", err)
		}
		return held
	}
	mustHold := func(held map[string]storedReview, when string, w written, want *int) {
		t.Helper()
		got := held[w.id].carries
		if (got == nil) != (want == nil) || (got != nil && *got != *want) {
			t.Errorf("%s: %s: carries_version = %s, want %s (reason %s)", when, w.label, pointed(got), pointed(want), pointed(w.review.reason))
		}
	}

	for index, tc := range []struct {
		name     string
		versions int
		reviews  []review
	}{
		{"the answer to a decision block naming a version the same person approved", 2, []review{
			{1, "approved", alice, new("Approved."), nil},
			{2, "approved", alice, new(answeredCarry(1)), new(1)},
		}},
		{"an unchanged text naming a version the same person approved", 2, []review{
			{1, "approved", alice, new("Approved."), nil},
			{2, "approved", alice, new(unchangedCarry(1)), new(1)},
		}},
		{"questions open again naming a version the same person approved", 2, []review{
			{1, "approved", alice, new("Approved."), nil},
			{2, "approved", alice, new(reopenedCarry(1)), new(1)},
		}},
		{"a carry of a carry: version 3 carries 2, which carries 1, the version the person approved", 3, []review{
			{1, "approved", alice, new("Approved."), nil},
			{2, "approved", alice, new(answeredCarry(1)), new(1)},
			{3, "approved", alice, new(unchangedCarry(2)), new(1)},
		}},
		{"a person's own approval stored after a carry to its version: version 3 names 2, which she approved herself", 3, []review{
			{1, "approved", alice, new("Approved."), nil},
			{2, "approved", alice, new(answeredCarry(1)), new(1)},
			{2, "approved", alice, new("I read version 2 myself."), nil},
			{3, "approved", alice, new(unchangedCarry(2)), new(2)},
		}},
		{"a person's own approval stored before a carry to its version: version 3 names 2, which she approved herself", 3, []review{
			{1, "approved", alice, new("Approved."), nil},
			{2, "approved", alice, new("I read version 2 myself."), nil},
			{2, "approved", alice, new(answeredCarry(1)), new(1)},
			{3, "approved", alice, new(unchangedCarry(2)), new(2)},
		}},
		{"two carries at the version a carry names: the walk goes on from the newest in ReviewOrder", 4, []review{
			{1, "approved", alice, new("Approved."), nil},
			{2, "approved", alice, new("Approved."), nil},
			{3, "approved", alice, new(answeredCarry(1)), new(1)},
			{3, "approved", alice, new(unchangedCarry(2)), new(2)},
			{4, "approved", alice, new(unchangedCarry(3)), new(2)},
		}},
		{"the carry of the server-owned ask attributes naming a version the same person approved", 2, []review{
			{1, "approved", alice, new("Approved."), nil},
			{2, "approved", alice, new(casesCarry(1, attributesChange)), new(1)},
		}},
		{"the carry cases' form with other changes in its middle", 2, []review{
			{1, "approved", alice, new("Approved."), nil},
			{2, "approved", alice, new(casesCarry(1, "the wording of its headings, and "+attributesChange)), new(1)},
		}},
		{"the carry cases' form cut before its fixed ending", 2, []review{
			{1, "approved", alice, new("Approved."), nil},
			{2, "approved", alice, new("Carried forward from the approval of version 1: " + attributesChange + "."), nil},
		}},
		{"the carry cases' form with nothing in its middle", 2, []review{
			{1, "approved", alice, new("Approved."), nil},
			{2, "approved", alice, new(casesCarry(1, "")), nil},
		}},
		{"the restore of a carried version's text naming the version the same person approved", 3, []review{
			{1, "approved", alice, new("Approved."), nil},
			{2, "approved", alice, new(casesCarry(1, attributesChange)), new(1)},
			{3, "approved", alice, new(restoredCarry(1, 2)), new(1)},
		}},
		{"the carry cases' form after a carry, naming the version the person approved and the version it was carried to", 3, []review{
			{1, "approved", alice, new("Approved."), nil},
			{2, "approved", alice, new(casesCarry(1, checkMarksChange)), new(1)},
			{3, "approved", alice, new(chainCasesCarry(1, attributesChange, 2)), new(1)},
		}},
		{"the carry cases' form after a carry, naming the version it was carried to with a leading zero", 3, []review{
			{1, "approved", alice, new("Approved."), nil},
			{2, "approved", alice, new(casesCarry(1, checkMarksChange)), new(1)},
			{3, "approved", alice, new(chainCasesCarry(1, attributesChange, "02")), nil},
		}},
		{"the restore of a carried version's text naming its version with a leading zero", 3, []review{
			{1, "approved", alice, new("Approved."), nil},
			{2, "approved", alice, new(casesCarry(1, attributesChange)), new(1)},
			{3, "approved", alice, new(restoredCarry(1, "02")), nil},
		}},
		{"a reason that only opens with the carry words", 3, []review{
			{1, "approved", alice, new("Approved."), nil},
			{2, "approved", alice, new("Carried forward from the approval of version 1"), nil},
			{3, "approved", alice, new(answeredCarry(1) + " I read it again."), nil},
		}},
		{"a whole sentence naming the review's own version or a later one that the same person approved", 2, []review{
			{1, "approved", alice, new(answeredCarry(2)), nil},
			{2, "approved", alice, new("Approved."), nil},
			{2, "approved", alice, new(unchangedCarry(2)), nil},
		}},
		{"a whole sentence naming a version that only another actor approved", 2, []review{
			{1, "approved", bob, new("Approved."), nil},
			{1, "approved", aliceSession, new("Approved."), nil},
			{2, "approved", alice, new(answeredCarry(1)), nil},
		}},
		{"a whole sentence naming a version that the same person asked changes on", 2, []review{
			{1, "changes_requested", alice, new("Name the rollback path."), nil},
			{2, "approved", alice, new(unchangedCarry(1)), nil},
		}},
		{"a request for changes whose reason is a whole carry sentence", 2, []review{
			{1, "approved", alice, new("Approved."), nil},
			{2, "changes_requested", alice, new(reopenedCarry(1)), nil},
		}},
		{"a plain approval", 2, []review{
			{1, "approved", alice, new("Approved."), nil},
			{2, "approved", alice, nil, nil},
		}},
		{"a whole sentence whose number is past integer's range", 2, []review{
			{1, "approved", alice, new("Approved."), nil},
			{2, "approved", alice, new(answeredCarry("2147483648")), nil},
		}},
	} {
		artifactID := document(fmt.Sprintf("case-%d", index+1), tc.versions)
		for _, r := range tc.reviews {
			write(previousReleaseReviewInsert, fmt.Sprintf("%s, version %d %s by %s", tc.name, r.version, r.state, r.actor), artifactID, r)
		}
	}
	between := document("between", 3)
	write(previousReleaseReviewInsert, "a chain across the migrations, the release before's approval of version 1", between,
		review{1, "approved", alice, new("Approved."), nil})
	write(previousReleaseReviewInsert, "a chain across the migrations, the release before's carry of version 1 to version 2", between,
		review{2, "approved", alice, new(answeredCarry(1)), new(1)})
	unfilled := document("unfilled", 4)
	write(previousReleaseReviewInsert, "a chain the back-fill has not filled, the release before's approval of version 1", unfilled,
		review{1, "approved", alice, new("Approved."), nil})
	unfilledSecond := write(previousReleaseReviewInsert, "a chain the back-fill has not filled, the release before's carry of version 1 to version 2", unfilled,
		review{2, "approved", alice, new(answeredCarry(1)), new(1)})
	unfilledThird := write(previousReleaseReviewInsert, "a chain the back-fill has not filled, the release before's carry of version 2 to version 3", unfilled,
		review{3, "approved", alice, new(unchangedCarry(2)), new(1)})
	race := document("race", 4)
	write(previousReleaseReviewInsert, "a chain the back-fill is filling, the release before's approval of version 1", race,
		review{1, "approved", alice, new("Approved."), nil})
	raceSecond := write(previousReleaseReviewInsert, "a chain the back-fill is filling, the release before's carry of version 1 to version 2", race,
		review{2, "approved", alice, new(answeredCarry(1)), new(1)})
	raceThird := write(previousReleaseReviewInsert, "a chain the back-fill is filling, the release before's carry of version 2 to version 3", race,
		review{3, "approved", alice, new(unchangedCarry(2)), new(1)})

	if err := store.migrate(ctx, migrationsThrough(t, artifactReviewsCarriesVersionVersion)); err != nil {
		t.Fatalf("apply the column's migration: %v", err)
	}
	write(previousReleaseReviewInsert, "a chain across the migrations, the release before's carry of version 2 to version 3 between them", between,
		review{3, "approved", alice, new(unchangedCarry(2)), new(1)})
	unfilledFourth := write(previousReleaseReviewInsert, "a chain the back-fill has not filled, the release before's carry of version 3 to version 4 between the migrations", unfilled,
		review{4, "approved", alice, new(unchangedCarry(3)), new(1)})
	beforeTheBackFill := stored()
	for _, w := range []written{unfilledSecond, unfilledThird} {
		mustHold(beforeTheBackFill, "before the back-fill", w, nil)
	}
	mustHold(beforeTheBackFill, "before the back-fill", unfilledFourth, new(1))

	backFill, err := MigrationText(artifactReviewsCarriesVersionBackfillVersion)
	if err != nil {
		t.Fatalf("read the back-fill: %v", err)
	}
	filler, err := pgx.ConnectConfig(ctx, store.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("open the back-fill's connection: %v", err)
	}
	t.Cleanup(func() { filler.Close(context.Background()) })
	open, err := filler.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the back-fill's transaction: %v", err)
	}
	defer open.Rollback(ctx)
	if _, err := open.Exec(ctx, backFill); err != nil {
		t.Fatalf("run the back-fill: %v", err)
	}
	raceFourth := writeIn(testwait.Context(t), previousReleaseReviewInsert, "a chain the back-fill is filling, the release before's carry of version 3 to version 4 while the back-fill's transaction is open", race,
		review{4, "approved", alice, new(unchangedCarry(3)), new(1)})
	if err := open.Commit(ctx); err != nil {
		t.Fatalf("commit the back-fill: %v", err)
	}
	backFilled := stored()
	for _, w := range []written{raceSecond, raceThird, raceFourth} {
		mustHold(backFilled, "once the back-fill and the insert beside it have committed", w, new(1))
	}

	if err := store.migrate(ctx, migrationsThrough(t, artifactReviewsCarriesVersionBackfillVersion)); err != nil {
		t.Fatalf("apply the back-fill: %v", err)
	}
	for id, row := range stored() {
		if before := backFilled[id]; row.writer != before.writer {
			t.Errorf("the runner's back-fill wrote review %s again (xmin %s, then %s), though it held carries_version %s, the rule's answer",
				id, before.writer, row.writer, pointed(before.carries))
		}
	}

	after := document("after", 4)
	write(previousReleaseReviewInsert, "after the migrations, the release before's plain approval of version 1", after,
		review{1, "approved", alice, new("Approved."), nil})
	write(previousReleaseReviewInsert, "after the migrations, the release before's carry of version 1 to version 2", after,
		review{2, "approved", alice, new(answeredCarry(1)), new(1)})
	write(previousReleaseReviewInsert, "after the migrations, the release before's carry of version 2 to version 3", after,
		review{3, "approved", alice, new(unchangedCarry(2)), new(1)})
	write(previousReleaseReviewInsert, "after the migrations, the release before's carry of the carry cases from the approval of version 1, carried to version 3, to version 4", after,
		review{4, "approved", alice, new(chainCasesCarry(1, checkMarksChange, 3)), new(1)})
	write(`
		insert into artifact_reviews (id, artifact_id, version, state, kind, actor, reason, ask_id, carries_version)
		values ($1, $2, $3, $4, $5, $6, $7, $8, null)`,
		"after the migrations, an insert naming carries_version null with a whole carry sentence", after,
		review{2, "approved", alice, new(answeredCarry(1)), nil})

	held := stored()
	if len(held) != len(reviews) {
		t.Fatalf("the issue holds %d reviews, want the %d the test wrote", len(held), len(reviews))
	}
	for _, w := range reviews {
		mustHold(held, "after the migrations", w, w.review.want)
	}
	t.Logf("each of the %d reviews holds the carries_version the rule gives it", len(reviews))
}
