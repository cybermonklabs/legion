package store

import (
	"fmt"
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const releasedArtifacts = "d518e82f7a8e38dec26be79b4f7b3785f207cfd2225f6d704ab0f9a104a1ba25"

func TestTheEmbeddedSetRecordsTheEarliestTextWithItsStatements(t *testing.T) {
	t.Parallel()
	set, err := EmbeddedMigrations()
	if err != nil {
		t.Fatalf("the embedded set: %v", err)
	}
	firstTexts, own := 0, 0
	listed := map[int]bool{}
	for _, m := range set {
		listedText, isListed := earlierTexts.Versions[m.Version]
		switch {
		case isListed:
			listed[m.Version] = true
			if m.AppliedChecksum() != listedText {
				t.Errorf("%s records %s, want the listed %s", m.Name, m.AppliedChecksum(), listedText)
			}
		case len(m.Replaces) > 0:
			firstTexts++
			if m.AppliedChecksum() != m.Replaces[0].Checksum {
				t.Errorf("%s records %s, want its first text %s", m.Name, m.AppliedChecksum(), m.Replaces[0].Checksum)
			}
		default:
			own++
			if m.AppliedChecksum() != m.Checksum {
				t.Errorf("%s declares no replaces line and records %s, want its own text %s", m.Name, m.AppliedChecksum(), m.Checksum)
			}
		}
		if m.Name == "0009_project_artifacts.up.sql" && m.AppliedChecksum() != releasedArtifacts {
			t.Errorf("%s records %s, want the released text %s", m.Name, m.AppliedChecksum(), releasedArtifacts)
		}
	}
	if len(listed) != len(earlierTexts.Versions) {
		t.Errorf("the set holds %d of the %d listed versions", len(listed), len(earlierTexts.Versions))
	}
	for _, m := range set {
		switch m.Version {
		case 20261202072449, 20261203165018, 20261205112557:
			if m.AppliedChecksum() == m.Replaces[0].Checksum || m.AppliedChecksum() == m.Checksum {
				t.Errorf("%s records %s, want a later text of its chain than its first, and not its own", m.Name, m.AppliedChecksum())
			}
		case 20261201141645, 20261204090404:
			if m.AppliedChecksum() != m.Checksum {
				t.Errorf("%s records %s, want its own text %s, whose statements no earlier text has", m.Name, m.AppliedChecksum(), m.Checksum)
			}
		}
	}
	t.Logf("%d files record their first text, %d listed files their listed one, %d their own", firstTexts, len(listed), own)
	if firstTexts == 0 || own == 0 {
		t.Errorf("%d files record a first text and %d their own; want some of each", firstTexts, own)
	}
}

const (
	directoryListedVersion = 20261204090404
	directoryListedFile    = "20261204090404_listed.up.sql"
)

func TestDirectoryRecordsListedTextsOnlyForFilesItHolds(t *testing.T) {
	t.Parallel()
	want := earlierTexts.Versions[directoryListedVersion]
	if want == "" || len(earlierTexts.Versions) < 2 {
		t.Fatal("need a listed text for the fixture and another listed version absent from the directory")
	}
	first := pgmigrate.Checksum([]byte("select 1;\n"))
	if want == first {
		t.Fatal("need a first text distinct from the listed text")
	}
	files := fstest.MapFS{
		directoryListedFile: {Data: fmt.Appendf(nil, "-- replaces: %[1]s sha256:%[2]s\n-- replaces: %[1]s sha256:%[3]s\nselect 1;\n", directoryListedFile, first, want)},
	}
	set, err := LoadMigrations(files)
	if err != nil {
		t.Fatalf("load the directory without the other listed versions: %v", err)
	}
	if len(set) != 1 || set[0].Version != directoryListedVersion {
		t.Fatalf("loaded %v, want only version %d", set, directoryListedVersion)
	}
	if got := set[0].AppliedChecksum(); got != want {
		t.Errorf("%s records %s, want the listed text %s", directoryListedFile, got, want)
	}
}

func TestDirectoryRefusesAFileThatDoesNotNameItsListedTextBeforeApplying(t *testing.T) {
	t.Parallel()
	listed := earlierTexts.Versions[directoryListedVersion]
	for _, tc := range []struct {
		name    string
		file    []byte
		refused bool
	}{
		{name: "no replaces line", file: []byte("select 1;\n"), refused: true},
		{name: "names the listed text", file: fmt.Appendf(nil, "-- replaces: %s sha256:%s\nselect 1;\n", directoryListedFile, listed)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			files := fstest.MapFS{
				"0001_directory_probe.up.sql": {Data: []byte("create table directory_probe (id integer);\n")},
				directoryListedFile:           {Data: tc.file},
			}
			store := openEmptyTestStore(t)
			_, err := store.MigrateVersions(t.Context(), files, []int{1, directoryListedVersion})
			found := existingTables(t, store, "schema_migrations", "directory_probe")
			if !tc.refused {
				if err != nil || len(found) != 2 {
					t.Fatalf("MigrateVersions = %v with tables %v, want both tables and no error", err, found)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), directoryListedFile) {
				t.Errorf("MigrateVersions = %v, want a refusal naming %s", err, directoryListedFile)
			}
			if len(found) != 0 {
				t.Errorf("refused directory left tables %v, want none", found)
			}
		})
	}
}

// The newest baseline can cover every file of the embedded set, so the set of this test holds one
// more file: a file outside the baseline that the test can edit.
func TestAFreshDatabaseRecordsTheEarlierTextOfEachEditedFile(t *testing.T) {
	t.Parallel()
	const outside = "29991231000001_earlier_text_probe.up.sql"
	outsideText := []byte("create table earlier_text_probe (id integer);\n")
	set, err := extendedMigrations(fstest.MapFS{outside: {Data: outsideText}})
	if err != nil {
		t.Fatalf("the embedded set and one more file: %v", err)
	}
	files, err := fs.Sub(Migrations(), "migrations")
	if err != nil {
		t.Fatal(err)
	}
	entries, err := fs.ReadDir(files, ".")
	if err != nil {
		t.Fatal(err)
	}
	directory := make(fstest.MapFS, len(entries))
	for _, entry := range entries {
		data, err := fs.ReadFile(files, entry.Name())
		if err != nil {
			t.Fatal(err)
		}
		directory[entry.Name()] = &fstest.MapFile{Data: data}
	}
	directory[outside] = &fstest.MapFile{Data: outsideText}

	plan := pgmigrate.PlanRun(set, nil, func(int) bool { return true })
	var edited pgmigrate.Migration
	for _, m := range plan.Steps {
		if m.Baseline == nil && !m.NonTransactional && len(m.Replaces) == 0 {
			edited = m
			break
		}
	}
	if edited.Name == "" {
		t.Fatal("need an unedited transactional file applied outside the baseline")
	}
	file := directory[edited.Name]
	file.Data = fmt.Appendf(nil, "-- A comment from a later release.\n-- replaces: %s sha256:%s\n%s", edited.Name, edited.Checksum, file.Data)
	editedChecksum := pgmigrate.Checksum(file.Data)
	if editedChecksum == edited.Checksum {
		t.Fatalf("the edited file %s still has the original checksum", edited.Name)
	}

	versions := make([]int, 0, len(set))
	for _, m := range set {
		versions = append(versions, m.Version)
	}
	for _, tc := range []struct {
		name     string
		files    fs.FS
		versions []int
	}{
		{name: "embedded"},
		{name: "newer_directory_explicit", files: directory, versions: versions},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			store := openEmptyTestStore(t)
			store.migrations = set
			var err error
			if tc.files == nil {
				err = store.Migrate(ctx)
			} else {
				_, err = store.MigrateVersions(ctx, tc.files, tc.versions)
			}
			if err != nil {
				t.Fatalf("migrate: %v", err)
			}
			applied := map[int]string{}
			rows, err := store.Pool.Query(ctx, "select version, applied_checksum from schema_migrations")
			if err != nil {
				t.Fatal(err)
			}
			defer rows.Close()
			for rows.Next() {
				var version int
				var checksum string
				if err := rows.Scan(&version, &checksum); err != nil {
					t.Fatal(err)
				}
				applied[version] = checksum
			}
			if err := rows.Err(); err != nil {
				t.Fatal(err)
			}
			earlier := 0
			for _, m := range set {
				if got, want := applied[m.Version], m.AppliedChecksum(); got != want {
					t.Errorf("version %d records the applied text %q, want %s", m.Version, got, want)
				}
				own := m.Checksum
				if tc.files != nil && m.Version == edited.Version {
					own = editedChecksum
				}
				if applied[m.Version] != own {
					earlier++
				}
			}
			if applied[9] != releasedArtifacts {
				t.Errorf("version 9 records the applied text %q, want the released %s", applied[9], releasedArtifacts)
			}
			if earlier == 0 {
				t.Error("no version records a text other than its file's own")
			}
			if tc.files != nil {
				if got := applied[edited.Version]; got != edited.Checksum {
					t.Errorf("directory version %d records the applied text %q, want the original %s", edited.Version, got, edited.Checksum)
				}
				if err := store.Migrate(ctx); err != nil {
					t.Errorf("boot the older embedded release on the restored database: %v", err)
				}
			}
		})
	}
}
