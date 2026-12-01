package store

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// The two migrations of the record of a carry: the column with its default, its check, the rule
// and the insert trigger, then the back-fill.
const (
	artifactReviewsCarriesVersionVersion         = 20261130181700
	artifactReviewsCarriesVersionBackfillVersion = 20261130181734
)

// previousReleaseReviewInsert is the insert of a review that docs.queueReview sends in the release
// before the two migrations, word for word. It names no carries_version, so the column's default
// reaches it and the trigger fills it.
const previousReleaseReviewInsert = `
		insert into artifact_reviews (id, artifact_id, version, state, kind, actor, reason, ask_id)
		values ($1, $2, $3, $4, $5, $6, $7, $8)`

// The reasons a review Dispatch carried records, naming the version of the approval it carries,
// as the releases before the two migrations write them. The earlier releases write the first
// three, naming the version of the review they carried, which can itself be a carry; the later
// ones write the other three in docs/approval_carry.go (restoreReason, restoreCarriedReason, and
// carriedReasonPrefix with the carry cases' changes and carriedReasonEnd), naming the version the
// person approved. Each takes the number as text, so that a row can name one past integer's range
// or one with a leading zero.
func answeredCarry(version any) string {
	return fmt.Sprintf("Carried forward from the approval of version %v: the answer to a decision block was the whole change since it.", version)
}

func unchangedCarry(version any) string {
	return fmt.Sprintf("Carried forward from the approval of version %v: this version's text is that version's, unchanged.", version)
}

func reopenedCarry(version any) string {
	return fmt.Sprintf("Carried forward from the approval of version %v: this version's text is that version's, with the questions it showed resolved open again.", version)
}

// restoredCarry is the restore of the text of version restored, which the approval of version
// was carried to.
func restoredCarry(version, restored any) string {
	return fmt.Sprintf("Carried forward from the approval of version %v: this version's text is version %v's, unchanged, which that approval was carried to.", version, restored)
}

// casesCarry is the carry of the carry cases whose changes, joined, are changes.
func casesCarry(version any, changes string) string {
	return fmt.Sprintf("Carried forward from the approval of version %v: %s, were the whole change since it.", version, changes)
}

// attributesChange is the change of the one carry case the later releases write,
// attributeRemovalCase's.
const attributesChange = "the server-owned attributes of its ask blocks, which hold no answer"

// TestTheCarryBackFillMarksOnlyDispatchsCarries holds the two migrations of carries_version to
// the rule: a review is a carry when it is an approval, its reason is one of the sentences
// Dispatch writes when it carries an approval, naming N - the three of the earlier releases and
// the restore of a carried version's text whole, and the carry cases' form by its opening and its
// end around any changes - and the same document holds an approval at version N by an actor of
// the same kind and id. It carries that approval's own carries_version where that approval is a
// carry, and N otherwise: the version the person approved, however many carries stand between.
// Every other review carries none.
//
// The database is migrated through the migration before the column's, the store of the release
// before, and holds one issue's documents, versions and reviews as that release writes them: each
// review through its own insert (previousReleaseReviewInsert). Each case is a document of its
// own, so no case's approvals reach another's reviews. The census a deploy takes over the
// embedded migrations through the back-fill must hold exactly the two as pending, each with no
// refusal and a census count of 0, the column's migration exempt from the table size limit as
// catalog-only, and end `census: ok`, as TestTheDeploysCensusAdmitsBothMigrationsOverIssuesWithEvents
// holds the newest-event pair. Then the store's runner applies the two one at a time, a sentence
// whose number is past integer's range failing neither, and every seeded review must hold the
// version its case wants, null included.
//
// Between the two, the release before still serves: its carry of a carry, written while the
// review it carries holds no carries_version yet, takes the trigger's answer, the version that
// review is at, and the back-fill reads it again, so it holds the version the person approved.
// Then, on the migrated store, a review written by the release before's insert, which names no
// carries_version, is filled by the same rule, a plain approval with null and each carry of a
// chain with the version the person approved; and an insert that names carries_version null keeps
// null whatever its reason says.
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
	// document writes a document of CARRY-1 with versions 1 to versions, as the release before
	// writes them, and returns its id.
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
	// review is one review a case seeds, and the carries_version it must hold after the migrations.
	type review struct {
		version int
		state   string
		actor   string
		reason  *string
		want    *int
	}
	// written is a review the test wrote, with the case and the review it is.
	type written struct {
		id     string
		label  string
		review review
	}
	var reviews []written
	write := func(statement, label, artifactID string, r review) {
		t.Helper()
		id := uuid.NewString()
		if _, err := store.Pool.Exec(ctx, statement, id, artifactID, r.version, r.state, "person", r.actor, r.reason, nil); err != nil {
			t.Fatalf("%s: write the review: %v", label, err)
		}
		reviews = append(reviews, written{id: id, label: label, review: r})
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
	// between is a chain whose last carry the release before writes between the two migrations.
	between := document("between", 3)
	write(previousReleaseReviewInsert, "a chain across the migrations, the release before's approval of version 1", between,
		review{1, "approved", alice, new("Approved."), nil})
	write(previousReleaseReviewInsert, "a chain across the migrations, the release before's carry of version 1 to version 2", between,
		review{2, "approved", alice, new(answeredCarry(1)), new(1)})

	migrations := migrationsThrough(t, artifactReviewsCarriesVersionBackfillVersion)
	report, err := census(ctx, store.Pool.Config().ConnString(), migrations, pgmigrate.CensusOptions{})
	if err != nil {
		t.Fatalf("census: %v", err)
	}
	printed := reportText(report)
	if refused := refusals(report); len(refused) > 0 {
		t.Fatalf("the deploy's census refuses %d of the pending migrations over %d reviews:\n  %s\nreport:\n%s",
			len(refused), len(reviews), strings.Join(refused, "\n  "), printed)
	}
	var pending []int
	for _, entry := range report.Pending {
		pending = append(pending, entry.Migration.Version)
		if entry.Count == nil || *entry.Count != 0 {
			counted := "no count"
			if entry.Count != nil {
				counted = fmt.Sprintf("a count of %d", *entry.Count)
			}
			t.Errorf("%s's census answers %s, want 0; report:\n%s", entry.Migration.Name, counted, printed)
		}
		if entry.Migration.Version != artifactReviewsCarriesVersionVersion {
			continue
		}
		if entry.TableSizeExemption == "" {
			t.Errorf("%s is not exempt from the table size limit, want every statement of it admitted as catalog-only; report:\n%s", entry.Migration.Name, printed)
		} else {
			t.Logf("%s is exempt from the table size limit: its statements are only %s", entry.Migration.Name, entry.TableSizeExemption)
		}
	}
	if want := []int{artifactReviewsCarriesVersionVersion, artifactReviewsCarriesVersionBackfillVersion}; !slices.Equal(pending, want) {
		t.Fatalf("the census holds %v pending, want exactly %v; report:\n%s", pending, want, printed)
	}
	if !strings.HasSuffix(printed, "census: ok\n") {
		t.Fatalf("the census report does not end census: ok:\n%s", printed)
	}
	t.Logf("the deploy's census over %d reviews admits both migrations, each counting 0:\n%s", len(reviews), printed)

	if err := store.migrate(ctx, migrationsThrough(t, artifactReviewsCarriesVersionVersion)); err != nil {
		t.Fatalf("apply the column's migration: %v", err)
	}
	write(previousReleaseReviewInsert, "a chain across the migrations, the release before's carry of version 2 to version 3 between them", between,
		review{3, "approved", alice, new(unchangedCarry(2)), new(1)})
	if err := store.migrate(ctx, migrations); err != nil {
		t.Fatalf("apply the back-fill: %v", err)
	}

	// After the migrations, the release before still serves while the release rolls: its insert
	// names no carries_version, and the trigger fills the row by the same rule, each carry of a
	// chain with the version the person approved, since the review it carries is stored with its
	// own. This release's insert names the column, and a null it names stays null whatever the
	// reason says.
	after := document("after", 3)
	write(previousReleaseReviewInsert, "after the migrations, the release before's plain approval of version 1", after,
		review{1, "approved", alice, new("Approved."), nil})
	write(previousReleaseReviewInsert, "after the migrations, the release before's carry of version 1 to version 2", after,
		review{2, "approved", alice, new(answeredCarry(1)), new(1)})
	write(previousReleaseReviewInsert, "after the migrations, the release before's carry of version 2 to version 3", after,
		review{3, "approved", alice, new(unchangedCarry(2)), new(1)})
	write(`
		insert into artifact_reviews (id, artifact_id, version, state, kind, actor, reason, ask_id, carries_version)
		values ($1, $2, $3, $4, $5, $6, $7, $8, null)`,
		"after the migrations, an insert naming carries_version null with a whole carry sentence", after,
		review{2, "approved", alice, new(answeredCarry(1)), nil})

	held := map[string]*int{}
	rows, err := store.Pool.Query(ctx, `
		select r.id::text, r.carries_version
		from artifact_reviews r join artifacts a on a.id = r.artifact_id
		where a.issue_key = 'CARRY-1'`)
	if err != nil {
		t.Fatalf("read the reviews: %v", err)
	}
	for rows.Next() {
		var id string
		var carried *int
		if err := rows.Scan(&id, &carried); err != nil {
			rows.Close()
			t.Fatalf("read a review: %v", err)
		}
		held[id] = carried
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("read the reviews: %v", err)
	}
	if len(held) != len(reviews) {
		t.Fatalf("the issue holds %d reviews, want the %d the test wrote", len(held), len(reviews))
	}
	for _, r := range reviews {
		got, want := held[r.id], r.review.want
		if (got == nil) != (want == nil) || (got != nil && *got != *want) {
			t.Errorf("%s: carries_version = %s, want %s (reason %s)", r.label, pointed(got), pointed(want), pointed(r.review.reason))
		}
	}
	t.Logf("each of the %d reviews holds the carries_version the rule gives it", len(reviews))
}
