package main

import (
	"os"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// An added migration changes no object of another owner, and a statement whose
// reach the check cannot read is refused, as TRUNCATE CASCADE is. Inheritance
// makes another owner's table the parent of a new child, whose rows that
// owner's reads, updates and deletes then reach. A CASCADE drops the objects
// that depend on its target, other owners' columns, constraints and tables
// among them. DROP OWNED and REASSIGN OWNED reach every object the role owns.
// An index maintenance function changes the index it names, and a publication
// publishes the changes of each table it names.
func TestAnAddedMigrationReachesNoOtherOwnersObject(t *testing.T) {
	t.Parallel()
	records := loadTestRecords(t)
	history, err := pgmigrate.Load(os.DirFS("../../../../../.."), testDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name, sql string
		refusal   []string // Words the one refusal holds, in any case; none means the migration passes.
	}{
		{"child of a foreign table", `create table scratch () inherits (events);`, []string{`"events"`, `"platform"`}},
		{"foreign parent added to an own table", `create table scratch (id int); alter table scratch inherit events;`, []string{`"events"`, `"platform"`}},
		{"child of an own table", `create table scratch_parent (id int); create table scratch () inherits (scratch_parent);`, nil},
		{"drop schema cascade", `drop schema public cascade;`, []string{"cascade"}},
		{"drop extension cascade", `drop extension if exists vector cascade;`, []string{"cascade"}},
		{"drop own constraint cascade", `alter table issues drop constraint issues_pkey cascade;`, []string{"cascade"}},
		{"drop own constraint", `alter table issues add constraint scratch_unique unique (title); alter table issues drop constraint scratch_unique;`, nil},
		{"drop everything the role owns", `drop owned by current_user;`, []string{"owned"}},
		{"reassign everything the role owns", `reassign owned by current_user to postgres;`, []string{"owned"}},
		{"summarize a foreign index", `select brin_summarize_new_values('events_person_words_destinations');`, []string{`"events_person_words_destinations"`, `"platform"`}},
		{"desummarize a foreign index", `select brin_desummarize_range('events_person_words_destinations', 0);`, []string{`"events_person_words_destinations"`, `"platform"`}},
		{"publish a foreign table", `create publication scratch for table events;`, []string{`"events"`}},
	} {
		t.Run(row.name, func(t *testing.T) {
			migrations := loadTestMigrations(t, map[string]string{testFile: "-- owner: issues\n" + row.sql})
			result := checkAddedMigrations(t.Context(), testDir, history, migrations, records, records, treeBaselines, nil)
			if len(row.refusal) == 0 {
				if len(result.refusals) != 0 {
					t.Fatalf("refusals = %v, want %s accepted", result.refusals, testFile)
				}
				return
			}
			if len(result.refusals) != 1 || !strings.Contains(result.refusals[0].Error(), testFile+":") {
				t.Fatalf("refusals = %v, want one refusal naming %s", result.refusals, testFile)
			}
			text := strings.ToLower(result.refusals[0].Error())
			for _, word := range row.refusal {
				if !strings.Contains(text, strings.ToLower(word)) {
					t.Errorf("refusal %q does not say %s", result.refusals[0], word)
				}
			}
		})
	}
}
