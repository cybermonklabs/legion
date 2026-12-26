package contractstore

import (
	"archive/tar"
	"encoding/json"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/sjawhar/envoy/internal/dispatch/tables/contractsource"
)

type sourceLinkTarEntry struct {
	name, data, target string
	kind               byte
}

func sourceLinkTar(t *testing.T, entries ...sourceLinkTarEntry) string {
	t.Helper()
	name := filepath.Join(t.TempDir(), "sources.tar")
	file, err := os.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	writer := tar.NewWriter(file)
	for _, entry := range entries {
		kind := entry.kind
		if kind == 0 {
			kind = tar.TypeReg
		}
		header := &tar.Header{Name: entry.name, Typeflag: kind, Linkname: entry.target, Mode: 0o644}
		if kind == tar.TypeReg || kind == tar.TypeRegA {
			header.Size = int64(len(entry.data))
		}
		if err := writer.WriteHeader(header); err != nil {
			t.Fatal(err)
		}
		if header.Size != 0 {
			if _, err := writer.Write([]byte(entry.data)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	return name
}

func TestExtractTarSourceLinksPreserveBoundInputsAndContractions(t *testing.T) {
	entries := []sourceLinkTarEntry{
		{name: "./query.sql", kind: tar.TypeSymlink, target: "sql/read.sql"},
		{name: "./queries", kind: tar.TypeSymlink, target: "sql"},
		{name: "./sql/read.sql", data: "select label from entries;"},
		{name: "./main.go", data: "package main\nfunc main() {}\n"},
	}
	dir := t.TempDir()
	if err := ExtractTarSources(sourceLinkTar(t, entries...), dir); err != nil {
		t.Fatal(err)
	}
	for alias, want := range map[string]string{"query.sql": "sql/read.sql", "queries": "sql"} {
		got, err := os.Readlink(filepath.Join(dir, alias))
		if err != nil || got != want {
			t.Fatalf("link %s = %q, %v; want original target %q", alias, got, err, want)
		}
	}
	files := os.DirFS(dir)
	inventory := EnumerateProducers(files)
	if len(inventory.Diagnostics) != 0 {
		t.Fatalf("bound target closure unread: %+v", inventory)
	}
	for _, source := range []string{"query.sql", "queries/read.sql", "sql/read.sql"} {
		found := false
		for _, site := range inventory.Sites {
			if site.Source == source && site.Kind == "sql" && site.Exclusion == "" && len(site.Unknown) == 0 {
				found = true
				if source != "sql/read.sql" && !strings.Contains(strings.Join(site.Evidence, "; "), "sql/read.sql") {
					t.Errorf("alias lost canonical target evidence: %+v", site)
				}
			}
		}
		if !found {
			t.Errorf("SQL producer %s disappeared: %+v", source, inventory)
		}
	}
	shape := Snapshot{Tables: map[string]Table{"entries": {Columns: map[string]Column{"label": {Type: "text"}, "unused": {Type: "text"}}}}}
	source := executionSource(t, files)
	source.Artifact.Summary.Files = maps.Clone(source.Artifact.Summary.Files)
	for _, name := range []string{"query.sql", "queries"} {
		delete(source.Artifact.Summary.Files, "root/"+name)
	}
	if err := contractsource.SealSummary(&source.Artifact.Summary, &source.Artifact.Coverage); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		column      string
		wantRefusal bool
	}{{"label", true}, {"unused", false}} {
		report := Report{Base: shape, Migrations: []MigrationChanges{{Migration: "drop.up.sql", Changes: []Change{{Table: "entries", Column: row.column, Kind: "dropped"}}}}}
		refused, err := CheckReport(report, shape, nil, source)
		if err != nil || (len(refused) != 0) != row.wantRefusal {
			t.Fatalf("drop %s: refused=%v err=%v; want refusal=%t", row.column, refused, err, row.wantRefusal)
		}
	}
	out := t.TempDir()
	summaryPath, coveragePath := filepath.Join(out, "summary.json"), filepath.Join(out, "coverage.json")
	for name, value := range map[string]any{summaryPath: source.Artifact.Summary, coveragePath: source.Artifact.Coverage} {
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := contractsource.ReadArtifact(summaryPath, coveragePath, source.Artifact.Summary.Inputs.Revision, files); err != nil {
		t.Fatalf("unchanged linked source artifact refused: %v", err)
	}
	before, err := contractsource.RepositoryFiles(files)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sql/read.sql"), []byte("select id from entries;"), 0o644); err != nil {
		t.Fatal(err)
	}
	after, err := contractsource.RepositoryFiles(files)
	if err != nil || maps.Equal(before, after) || before["query.sql"] != after["query.sql"] {
		t.Fatalf("target bytes not independently bound: before=%v after=%v err=%v", before, after, err)
	}
	if _, err := contractsource.ReadArtifact(summaryPath, coveragePath, source.Artifact.Summary.Inputs.Revision, files); err == nil {
		t.Fatal("changed linked target accepted by artifact reader")
	}
	if err := os.Remove(filepath.Join(dir, "sql/read.sql")); err != nil {
		t.Fatal(err)
	}
	if _, err := contractsource.ReadArtifact(summaryPath, coveragePath, source.Artifact.Summary.Inputs.Revision, files); err == nil {
		t.Fatal("omitted linked target accepted by artifact reader")
	}
}

func TestExtractTarSourceLinksRejectInvalidClosure(t *testing.T) {
	for _, row := range []struct {
		name    string
		entries []sourceLinkTarEntry
	}{
		{"omitted target", []sourceLinkTarEntry{{name: "alias", kind: tar.TypeSymlink, target: "missing"}}},
		{"outside", []sourceLinkTarEntry{{name: "alias", kind: tar.TypeSymlink, target: "../outside"}}},
		{"escaping parent", []sourceLinkTarEntry{{name: "alias", kind: tar.TypeSymlink, target: "parent/read.sql"}, {name: "parent", kind: tar.TypeSymlink, target: "../outside"}}},
		{"inside looking through escaping parent", []sourceLinkTarEntry{{name: "alias", kind: tar.TypeSymlink, target: "parent/../read.sql"}, {name: "parent", kind: tar.TypeSymlink, target: "../outside"}, {name: "read.sql", data: "select 1"}}},
		{"file cycle", []sourceLinkTarEntry{{name: "a", kind: tar.TypeSymlink, target: "b"}, {name: "b", kind: tar.TypeSymlink, target: "a"}}},
		{"directory cycle", []sourceLinkTarEntry{{name: "a/read.sql", data: "select 1"}, {name: "a/loop", kind: tar.TypeSymlink, target: "."}}},
		{"duplicate file", []sourceLinkTarEntry{{name: "read.sql", data: "select 1"}, {name: "./read.sql", data: "select 2"}}},
		{"file then directory", []sourceLinkTarEntry{{name: "same", data: "select 1"}, {name: "same/", kind: tar.TypeDir}}},
		{"directory then file", []sourceLinkTarEntry{{name: "same/", kind: tar.TypeDir}, {name: "same", data: "select 1"}}},
		{"link then directory", []sourceLinkTarEntry{{name: "same", kind: tar.TypeSymlink, target: "real"}, {name: "same/", kind: tar.TypeDir}, {name: "real/", kind: tar.TypeDir}}},
		{"directory write through link", []sourceLinkTarEntry{{name: "same", kind: tar.TypeSymlink, target: "real"}, {name: "same/nested/", kind: tar.TypeDir}, {name: "real/", kind: tar.TypeDir}}},
		{"file write through link", []sourceLinkTarEntry{{name: "same", kind: tar.TypeSymlink, target: "real"}, {name: "same/read.sql", data: "select 1"}, {name: "real/", kind: tar.TypeDir}}},
		{"implicit directory collision", []sourceLinkTarEntry{{name: "same/read.sql", data: "select 1"}, {name: "same", kind: tar.TypeSymlink, target: "real"}}},
		{"special", []sourceLinkTarEntry{{name: "pipe", kind: tar.TypeFifo}}},
		{"hard link", []sourceLinkTarEntry{{name: "read.sql", data: "select 1"}, {name: "alias.sql", kind: tar.TypeLink, target: "read.sql"}}},
		{"dotdot member", []sourceLinkTarEntry{{name: "a/../read.sql", data: "select 1"}}},
		{"empty component", []sourceLinkTarEntry{{name: "a//read.sql", data: "select 1"}}},
		{"backslash member", []sourceLinkTarEntry{{name: "a\\read.sql", data: "select 1"}}},
		{"absolute member", []sourceLinkTarEntry{{name: "/read.sql", data: "select 1"}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			if err := ExtractTarSources(sourceLinkTar(t, row.entries...), t.TempDir()); err == nil {
				t.Fatal("invalid archive accepted")
			}
		})
	}
}

func TestExtractTarSourceLinksDoNotUseExistingHostTargets(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "target.sql"), []byte("select label from entries"), 0o644); err != nil {
		t.Fatal(err)
	}
	archive := sourceLinkTar(t, sourceLinkTarEntry{name: "alias.sql", kind: tar.TypeSymlink, target: "target.sql"})
	if err := ExtractTarSources(archive, dir); err == nil {
		t.Fatal("archive closed its omitted target using destination contents")
	}
}

func TestExtractTarMigrationsSourceLinksRefuseAliasesAndCollisions(t *testing.T) {
	const prefix = "packages/envoy/internal/dispatch/store/migrations"
	for _, entries := range [][]sourceLinkTarEntry{
		{{name: prefix + "/1_alias.up.sql", kind: tar.TypeSymlink, target: "2_real.up.sql"}, {name: prefix + "/2_real.up.sql", data: "select 1;"}},
		{{name: prefix, kind: tar.TypeSymlink, target: "../other"}},
		{{name: prefix + "/1_alias.up.sql", kind: tar.TypeLink, target: prefix + "/2_real.up.sql"}},
		{{name: prefix + "/1_real.up.sql", data: "select 1;"}, {name: prefix + "/1_real.up.sql", data: "select 2;"}},
		{{name: prefix + "/1_real.up.sql", kind: tar.TypeFifo}},
	} {
		if err := ExtractTarMigrations(sourceLinkTar(t, entries...), t.TempDir()); err == nil {
			t.Fatalf("migration link/type/collision silently disappeared: %+v", entries)
		}
	}
	dir := t.TempDir()
	archive := sourceLinkTar(t, sourceLinkTarEntry{name: "./" + prefix + "/1_real.up.sql", data: "select 1;", kind: tar.TypeRegA})
	if err := ExtractTarMigrations(archive, dir); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, prefix, "1_real.up.sql"))
	if err != nil || string(data) != "select 1;" {
		t.Fatalf("regular migration input = %q, %v", data, err)
	}
}

func TestProducerSourceLinksRetainAliasLanguageAndExclusions(t *testing.T) {
	for _, row := range []struct {
		name  string
		files fstest.MapFS
		want  string
	}{
		{"file alias language", fstest.MapFS{"query.sql": {Mode: fs.ModeSymlink, Data: []byte("input.txt")}, "input.txt": {Data: []byte("select label from entries;")}}, "query.sql"},
		{"schema alias does not exempt target", fstest.MapFS{"schema/read.sql": {Mode: fs.ModeSymlink, Data: []byte("../read.sql")}, "read.sql": {Data: []byte("select label from entries;")}}, "read.sql"},
		{"operational alias does not inherit schema exemption", fstest.MapFS{"query.sql": {Mode: fs.ModeSymlink, Data: []byte("schema/read.sql")}, "schema/read.sql": {Data: []byte("select label from entries;")}}, "query.sql"},
		{"directory alias does not inherit schema exemption", fstest.MapFS{"queries": {Mode: fs.ModeSymlink, Data: []byte("schema")}, "schema/read.sql": {Data: []byte("select label from entries;")}}, "queries/read.sql"},
	} {
		t.Run(row.name, func(t *testing.T) {
			used, err := ProducerUses(row.files, []Change{{Table: "entries", Column: "label"}})
			if err != nil || !slices.ContainsFunc(used, func(use Use) bool { return use.Source == row.want }) {
				t.Fatalf("aliased operational SQL disappeared: uses=%+v err=%v", used, err)
			}
			unused, err := ProducerUses(row.files, []Change{{Table: "entries", Column: "unused"}})
			if err != nil || len(unused) != 0 {
				t.Fatalf("resolved source refused unused column: uses=%+v err=%v", unused, err)
			}
		})
	}
}

func TestProducerSourceLinksKeepUnknownSenderRefusals(t *testing.T) {
	files := fstest.MapFS{
		"operator":  {Mode: fs.ModeSymlink, Data: []byte("lib/db.sh")},
		"lib/db.sh": {Data: []byte("#!/bin/sh\npsql -f \"$1\"\n")},
	}
	inventory := EnumerateProducers(files)
	if len(inventory.Diagnostics) != 0 {
		t.Fatalf("bound sender target unread: %+v", inventory)
	}
	for _, source := range []string{"operator", "lib/db.sh"} {
		if !slices.ContainsFunc(inventory.Sites, func(site ProducerSite) bool {
			return site.Source == source && site.Kind == "psql" && len(site.Unknown) != 0
		}) {
			t.Errorf("unknown sender %s disappeared: %+v", source, inventory)
		}
	}
	if _, err := ProducerUses(files, []Change{{Table: "entries", Column: "unused"}}); err == nil || !strings.Contains(err.Error(), "operator:2") {
		t.Fatalf("aliased unknown sender admitted unused column: %v", err)
	}
}

func TestProducerSourceLinksShareOperationalCallerMembership(t *testing.T) {
	files := fstest.MapFS{
		"BUILD.bazel": {Data: []byte("sh_test(name = \"check\", srcs = [\"lib/db.sh\"])\nsh_binary(name = \"operator\", srcs = [\"operator.sh\"])\n")},
		"operator.sh": {Mode: fs.ModeSymlink, Data: []byte("lib/db.sh")},
		"lib/db.sh":   {Data: []byte("psql -f \"$1\"\n")},
	}
	inventory := EnumerateProducers(files)
	for _, name := range []string{"operator.sh", "lib/db.sh"} {
		found := false
		for _, site := range inventory.Sites {
			if site.Source == name && site.Kind == "psql" {
				found = true
				if site.Membership != "operational" || site.Exclusion != "" {
					t.Errorf("operational alias caller lost for %s: %+v", name, site)
				}
			}
		}
		if !found {
			t.Errorf("aliased sender %s disappeared: %+v", name, inventory)
		}
	}
	if _, err := ProducerUses(files, []Change{{Table: "entries", Column: "unused"}}); err == nil {
		t.Fatal("operational alias sender inferred test isolation")
	}
}

func TestProducerSourceLinksRefuseMissingAndEscapingTargets(t *testing.T) {
	for _, files := range []fstest.MapFS{
		{"alias.sql": {Mode: fs.ModeSymlink, Data: []byte("missing.sql")}},
		{"alias.sql": {Mode: fs.ModeSymlink, Data: []byte("parent/read.sql")}, "parent": {Mode: fs.ModeSymlink, Data: []byte("../outside")}},
		{"a": {Mode: fs.ModeSymlink, Data: []byte("b")}, "b": {Mode: fs.ModeSymlink, Data: []byte("a")}},
	} {
		inventory := EnumerateProducers(files)
		if len(inventory.Diagnostics) == 0 {
			t.Fatalf("invalid producer closure disappeared: %+v", inventory)
		}
		if _, err := ProducerUses(files, []Change{{Table: "entries", Column: "unused"}}); err == nil {
			t.Fatal("invalid producer target admitted contraction")
		}
	}
}

func TestExtractTarSourceLinksAllowRepeatedDirectories(t *testing.T) {
	dir := t.TempDir()
	archive := sourceLinkTar(t,
		sourceLinkTarEntry{name: "./", kind: tar.TypeDir},
		sourceLinkTarEntry{name: "sql/", kind: tar.TypeDir},
		sourceLinkTarEntry{name: "./sql/", kind: tar.TypeDir},
		sourceLinkTarEntry{name: "sql/read.sql", data: "select 1;"},
		sourceLinkTarEntry{name: "alias.sql", kind: tar.TypeSymlink, target: "sql/read.sql"},
	)
	if err := ExtractTarSources(archive, dir); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(dir, "sql/read.sql")); err != nil || string(data) != "select 1;" {
		t.Fatalf("canonical source = %q, %v", data, err)
	}
}

func TestProducerSourceLinksPreserveExcludedInputs(t *testing.T) {
	files := fstest.MapFS{
		"testdata/link.sql": {Mode: fs.ModeSymlink, Data: []byte("../../outside")},
		"read_test.go":      {Mode: fs.ModeSymlink, Data: []byte("../outside")},
		"node_modules":      {Mode: fs.ModeSymlink, Data: []byte("../outside")},
	}
	inventory := EnumerateProducers(files)
	if len(inventory.Diagnostics) != 0 || len(inventory.Sites) != 3 {
		t.Fatalf("excluded links changed source obligations: %+v", inventory)
	}
	for _, site := range inventory.Sites {
		if site.Exclusion == "" || len(site.Evidence) == 0 {
			t.Errorf("excluded link lost evidence: %+v", site)
		}
	}
	if uses, err := ProducerUses(files, []Change{{Table: "entries", Column: "unused"}}); err != nil || len(uses) != 0 {
		t.Fatalf("excluded links refused contraction: uses=%+v err=%v", uses, err)
	}
}
