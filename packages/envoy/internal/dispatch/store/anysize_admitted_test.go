package store

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// Each entry of AdmittedAnySize admits one text as written: an entry under a version is the
// checksum of the embedded set's file of that version, so an edit of a listed file fails here until
// its entry follows, and the one entry under no version is the checksum of the forward migration of
// the partitioning's revert, the three text_trees down files in store/README.md's order as one
// text (revertMigration), so an edit of a down file fails here too. The list holds 0043, 0044,
// 20261220063613, 20261221081300, 20261221081302 and the revert, and no other entry.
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
	revert := pgmigrate.Checksum([]byte(revertMigration(t)))
	var versions []int
	for checksum, version := range AdmittedAnySize {
		versions = append(versions, version)
		migration, ok := byVersion[version]
		switch {
		case version == 0 && checksum != revert:
			t.Errorf("the entry under no version, sha256:%s, is not the revert's forward migration, sha256:%s", checksum, revert)
		case version != 0 && !ok:
			t.Errorf("the entry sha256:%s names version %d, which the embedded set does not hold", checksum, version)
		case version != 0 && migration.Checksum != checksum:
			t.Errorf("the entry of %s is sha256:%s, and its file is sha256:%s", migration.Name, checksum, migration.Checksum)
		case version != 0 && !AdmittedAnySize.Admits(migration):
			t.Errorf("the list does not admit %s, whose entry it holds", migration.Name)
		}
	}
	slices.Sort(versions)
	if want := []int{0, 43, 44, 20261220063613, 20261221081300, 20261221081302}; !slices.Equal(versions, want) {
		t.Errorf("the list admits the versions %v, want %v", versions, want)
	}
	if AdmittedAnySize.Admits(pgmigrate.Migration{Version: 200, Checksum: byVersion[20261221081300].Checksum}) {
		t.Error("the list admits 20261221081300's text under another version")
	}
	if !AdmittedAnySize.Admits(pgmigrate.Migration{Version: revertVersion(t), Checksum: revert}) {
		t.Error("the list does not admit the revert's forward migration under the version it ships at")
	}
}
