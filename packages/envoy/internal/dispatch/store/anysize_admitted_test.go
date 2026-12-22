package store

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// Each entry of AdmittedAnySize admits one text as written and gives its reason: an entry under a
// version is the token checksum (pgmigrate.TokenChecksum) of the embedded set's file of that
// version, so an edit of a listed file's statements fails here until its entry follows, and the
// one entry under no version is the token checksum of the forward migration of the
// partitioning's revert, the three text_trees down files in store/README.md's order as one text
// (revertMigration), so an edit of a down file's statements fails here too. The list holds 0043,
// 0044, 20261220063613, 20261221081300, 20261221081302 and the revert, and no other entry.
func TestEachAdmittedTextIsTheEmbeddedSetsOrTheRevertsText(t *testing.T) {
	t.Parallel()
	set, err := pgmigrate.Load(migrationFiles, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	byVersion := map[int]pgmigrate.Migration{}
	for _, migration := range set {
		byVersion[migration.Version] = migration
	}
	revert := tokenChecksum(t, revertMigration(t))
	var versions []int
	for _, entry := range AdmittedAnySize {
		versions = append(versions, entry.Version)
		migration, ok := byVersion[entry.Version]
		switch {
		case entry.Reason == "":
			t.Errorf("the entry sha256:%s under version %d gives no reason", entry.Checksum, entry.Version)
		case entry.Version == 0 && entry.Checksum != revert:
			t.Errorf("the entry under no version, sha256:%s, is not the revert's forward migration, sha256:%s", entry.Checksum, revert)
		case entry.Version != 0 && !ok:
			t.Errorf("the entry sha256:%s names version %d, which the embedded set does not hold", entry.Checksum, entry.Version)
		case entry.Version != 0 && tokenChecksum(t, migration.SQL) != entry.Checksum:
			t.Errorf("the entry of %s is sha256:%s, and its file's tokens are sha256:%s", migration.Name, entry.Checksum, tokenChecksum(t, migration.SQL))
		case entry.Version != 0:
			if _, ok := AdmittedAnySize.Entry(migration); !ok {
				t.Errorf("the list does not admit %s, whose entry it holds", migration.Name)
			}
		}
	}
	slices.Sort(versions)
	if want := []int{0, 43, 44, 20261220063613, 20261221081300, 20261221081302}; !slices.Equal(versions, want) {
		t.Errorf("the list admits the versions %v, want %v", versions, want)
	}
	if _, ok := AdmittedAnySize.Entry(pgmigrate.Migration{Version: 200, SQL: byVersion[20261221081300].SQL}); ok {
		t.Error("the list admits 20261221081300's text under another version")
	}
	if _, ok := AdmittedAnySize.Entry(pgmigrate.Migration{Version: revertVersion(t), SQL: revertMigration(t)}); !ok {
		t.Error("the list does not admit the revert's forward migration under the version it ships at")
	}
}

// tokenChecksum is text's pgmigrate.TokenChecksum, an entry's checksum of AdmittedAnySize.
func tokenChecksum(t *testing.T, text string) string {
	t.Helper()
	checksum, err := pgmigrate.TokenChecksum(text)
	if err != nil {
		t.Fatal(err)
	}
	return checksum
}
