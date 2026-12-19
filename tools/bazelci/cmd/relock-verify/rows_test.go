package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const rowsFile = "image/rows.MODULE.bazel"

var rowPackages = map[string][2]string{
	"pgdg_postgresql_18":               {"postgresql-18", "postgresql-18"},
	"pgdg_postgresql_common":           {"postgresql-common", "postgresql-common"},
	"pgdg_postgresql_18_pg_textsearch": {"postgresql-18-pg-textsearch", "pg-textsearch"},
}

// build is a PGDG build of a row's package, at the pool path PGDG gives it.
func build(row, version string) pkg {
	p := rowPackages[row]
	arch := "amd64"
	if p[0] == "postgresql-common" {
		arch = "all"
	}
	return pkg{p[0], version, arch, "pool/main/p/" + p[1] + "/" + p[0] + "_" + version + "_" + arch + ".deb", debSum(p[0] + " " + version)}
}

func rowText(name string, b pkg) string {
	return `http_archive(
    name = "` + name + `",
    build_file_content = 'exports_files(["control.tar.xz", "data.tar.xz"])',
    sha256 = "` + b.sha256 + `",
    type = "deb",
    urls = ["` + pgdgArchive + "/" + b.filename + `"],
)
`
}

var committedRows = map[string]string{
	"pgdg_postgresql_18":               "18.7-1.pgdg13+5",
	"pgdg_postgresql_common":           "297.pgdg13+1",
	"pgdg_postgresql_18_pg_textsearch": "1.5.1-3.pgdg13+2",
}

func rowsModule(versions map[string]string) string {
	text := `"""The fixture's PGDG rows."""

http_archive = use_repo_rule("@bazel_tools//tools/build_defs/repo:http.bzl", "http_archive")
`
	for _, name := range sortedKeys(versions) {
		text += "\n" + rowText(name, build(name, versions[name]))
	}
	return text
}

// withRows gives the world's entry the three rows and publishes both PGDG suites: the archive
// lists archive, the main suite main.
func (w *world) withRows(main, archive []pkg) {
	w.write(rowsFile, rowsModule(committedRows))
	w.write(entryArg, `{
  "lock_files": ["MODULE.bazel.lock"],
  "marker": "fixture",
  "rows": {
    "file": "`+rowsFile+`",
    "key": "bazel/image/keys/pgdg",
    "main": {"uri": "`+pgdgMain+`", "dist": "trixie-pgdg", "component": "main", "architecture": "amd64"},
    "archive": {"uri": "`+pgdgArchive+`", "dist": "trixie-pgdg-archive", "component": "main", "architecture": "amd64"},
    "rows": {
      "pgdg_postgresql_18": "major",
      "pgdg_postgresql_18_pg_textsearch": "upstream",
      "pgdg_postgresql_common": "newest"
    }
  },
  "refresh": null
}
`)
	w.publishPGDG(pgdgMain, "trixie-pgdg", pgdgSigner, ".gz", main...)
	w.publishPGDG(pgdgArchive, "trixie-pgdg-archive", pgdgSigner, "", archive...)
}

// committedBuilds is every committed build, which the archive keeps.
func committedBuilds() []pkg {
	var builds []pkg
	for _, name := range sortedKeys(committedRows) {
		builds = append(builds, build(name, committedRows[name]))
	}
	return builds
}

func (w *world) record(dir string) []rowMove {
	w.t.Helper()
	var moves []rowMove
	if err := json.Unmarshal([]byte(readFile(w.t, filepath.Join(dir, "fixture.rows.json"))), &moves); err != nil {
		w.t.Fatal(err)
	}
	return moves
}

func readFile(t *testing.T, p string) string {
	t.Helper()
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// moved runs `next` and requires exit 0, the rows file holding want, and the record its moves.
func (w *world) moved(want map[string]pkg) {
	w.t.Helper()
	records := w.t.TempDir()
	status, stdout, stderr := w.run(entryArg, "--snapshot", "next", "--record-dir", records)
	if status != 0 || stdout != "snapshot="+nextImport+"\n" {
		w.t.Fatalf("status %d, stdout %q, stderr %q", status, stdout, stderr)
	}
	wantRows := rowsModule(committedRows)
	var wantMoves []rowMove
	for _, name := range sortedKeys(want) {
		b := want[name]
		wantRows = strings.Replace(wantRows, rowText(name, build(name, committedRows[name])), rowText(name, b), 1)
		wantMoves = append(wantMoves, rowMove{Name: name, URL: pgdgArchive + "/" + b.filename, SHA256: b.sha256})
	}
	if got := w.read(rowsFile); got != wantRows {
		w.t.Fatalf("the rows file is\n%s\nwant\n%s", got, wantRows)
	}
	got := w.record(records)
	if len(got) != len(wantMoves) {
		w.t.Fatalf("the record holds %+v, want %+v", got, wantMoves)
	}
	for i := range got {
		if got[i] != wantMoves[i] {
			w.t.Fatalf("the record holds %+v, want %+v", got, wantMoves)
		}
	}
}

func TestNextMovesEachRowToTheNewestBuildWithinItsBound(t *testing.T) {
	w := newWorld(t)
	pg188, common298, ts154 := build("pgdg_postgresql_18", "18.8-1.pgdg13+1"), build("pgdg_postgresql_common", "298.pgdg13+1"), build("pgdg_postgresql_18_pg_textsearch", "1.5.1-4.pgdg13+1")
	main := []pkg{pg188, common298, ts154}
	w.withRows(main, append(committedBuilds(), main...))
	w.moved(map[string]pkg{"pgdg_postgresql_18": pg188, "pgdg_postgresql_common": common298, "pgdg_postgresql_18_pg_textsearch": ts154})
}

func TestARowNeverMovesOutOfItsMajor(t *testing.T) {
	w := newWorld(t)
	pg188, pg19 := build("pgdg_postgresql_18", "18.8-1.pgdg13+1"), build("pgdg_postgresql_18", "19.0-1.pgdg13+1")
	w.withRows([]pkg{pg188, pg19}, append(committedBuilds(), pg188, pg19))
	w.moved(map[string]pkg{"pgdg_postgresql_18": pg188})
}

func TestPgTextsearchNeverMovesOffUpstream151(t *testing.T) {
	w := newWorld(t)
	ts154, ts16 := build("pgdg_postgresql_18_pg_textsearch", "1.5.1-4.pgdg13+1"), build("pgdg_postgresql_18_pg_textsearch", "1.6.0-1.pgdg13+1")
	w.withRows([]pkg{ts154, ts16}, append(committedBuilds(), ts154, ts16))
	w.moved(map[string]pkg{"pgdg_postgresql_18_pg_textsearch": ts154})
}

func TestARowWithNoBuildWithinItsBoundInTheMainSuiteStaysAsCommittedWithAnEmptyRecord(t *testing.T) {
	w := newWorld(t)
	ts16 := build("pgdg_postgresql_18_pg_textsearch", "1.6.0-1.pgdg13+1")
	// The archive keeps a newer 1.5.1 rebuild the main suite no longer lists: the row still stays.
	w.withRows([]pkg{ts16}, append(committedBuilds(), ts16, build("pgdg_postgresql_18_pg_textsearch", "1.5.1-4.pgdg13+1")))
	w.moved(map[string]pkg{})
}

func TestABuildTheArchiveDoesNotListYetLeavesTheRowAtTheNewestBuildTheArchiveLists(t *testing.T) {
	w := newWorld(t)
	common298, common299 := build("pgdg_postgresql_common", "298.pgdg13+1"), build("pgdg_postgresql_common", "299.pgdg13+1")
	w.withRows([]pkg{common298, common299}, append(committedBuilds(), common298))
	w.moved(map[string]pkg{"pgdg_postgresql_common": common298})
}

func TestTheURLTakesTheArchivesFilename(t *testing.T) {
	w := newWorld(t)
	inMain := build("pgdg_postgresql_common", "298.pgdg13+1")
	inArchive := inMain
	inArchive.filename = "pool/c/postgresql-common/postgresql-common_298.pgdg13+1_all.deb"
	w.withRows([]pkg{inMain}, append(committedBuilds(), inArchive))
	w.moved(map[string]pkg{"pgdg_postgresql_common": inArchive})
}

func TestABuildWhoseArchiveSHA256DiffersFromTheMainIndexIsNotWritten(t *testing.T) {
	w := newWorld(t)
	inMain := build("pgdg_postgresql_common", "298.pgdg13+1")
	inArchive := inMain
	inArchive.sha256 = debSum("a rebuild under the same version")
	older := build("pgdg_postgresql_common", "297.pgdg13+2")
	w.withRows([]pkg{inMain}, append(committedBuilds(), older, inArchive))
	w.moved(map[string]pkg{"pgdg_postgresql_common": older})
}

func TestRefusesARowsSuiteInReleaseSignedByAnotherKey(t *testing.T) {
	w := newWorld(t)
	w.withRows(nil, committedBuilds())
	w.publishPGDG(pgdgArchive, "trixie-pgdg-archive", rogue, "", committedBuilds()...)
	w.refused("is not signed by a key of bazel/image/keys/pgdg", entryArg, "--snapshot", "next", "--record-dir", t.TempDir())
}

func TestNeverMovesARowFromAnIndexTheRunDidNotVerify(t *testing.T) {
	w := newWorld(t)
	common298, common299 := build("pgdg_postgresql_common", "298.pgdg13+1"), build("pgdg_postgresql_common", "299.pgdg13+1")
	w.withRows([]pkg{common298}, append(committedBuilds(), common298, common299))
	// The main suite's InRelease still signs the index that lists 298, and the index it serves
	// lists 299.
	signed := w.web[pgdgMain+"/dists/trixie-pgdg/InRelease"]
	w.publishPGDG(pgdgMain, "trixie-pgdg", pgdgSigner, ".gz", common299)
	w.web[pgdgMain+"/dists/trixie-pgdg/InRelease"] = signed
	records := t.TempDir()
	w.refused("and the verified InRelease of "+pgdgMain+" trixie-pgdg gives", entryArg, "--snapshot", "next", "--record-dir", records)
	if entries, _ := filepath.Glob(filepath.Join(records, "*")); len(entries) != 0 {
		t.Fatalf("a refused run wrote %v", entries)
	}
}

func TestRefusesARowWhoseSHA256DiffersFromItsIndexEntry(t *testing.T) {
	for _, snapshot := range []string{"committed", "next"} {
		t.Run(snapshot, func(t *testing.T) {
			w := newWorld(t)
			w.withRows(nil, committedBuilds())
			w.write(rowsFile, strings.Replace(w.read(rowsFile), build("pgdg_postgresql_common", "297.pgdg13+1").sha256, debSum("other bytes"), 1))
			w.refused("pgdg_postgresql_common has the sha256", entryArg, "--snapshot", snapshot, "--record-dir", t.TempDir())
		})
	}
}

func TestRefusesARowTheArchiveDoesNotList(t *testing.T) {
	w := newWorld(t)
	w.withRows(nil, committedBuilds()[1:])
	w.refused("which the index of "+pgdgArchive+" trixie-pgdg-archive does not list", entryArg, "--snapshot", "committed", "--record-dir", t.TempDir())
}

func TestCommittedKeepsEachRowAndWritesAnEmptyRecord(t *testing.T) {
	w := newWorld(t)
	w.withRows([]pkg{build("pgdg_postgresql_common", "298.pgdg13+1")}, append(committedBuilds(), build("pgdg_postgresql_common", "298.pgdg13+1")))
	before := w.snapshotFiles(rowsFile)
	records := t.TempDir()
	status, stdout, stderr := w.run(entryArg, "--snapshot", "committed", "--record-dir", records)
	if status != 0 || stdout != "" {
		t.Fatalf("status %d, stdout %q, stderr %q", status, stdout, stderr)
	}
	w.unchanged(before)
	if got := readFile(t, filepath.Join(records, "fixture.rows.json")); got != "[]\n" {
		t.Fatalf("the record is %q, want an empty list", got)
	}
}

func TestAnEntryThatNamesRowsNeedsARecordDirectory(t *testing.T) {
	w := newWorld(t)
	w.withRows(nil, committedBuilds())
	w.refused("needs --record-dir", entryArg, "--snapshot", "next")
}
