package contractstore

import (
	"archive/tar"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
)

func TestCheckReportRefusalsAndControls(t *testing.T) {
	fullTable := Table{
		OID: 10,
		Columns: map[string]Column{
			"id":    {Number: 1, Type: "bigint"},
			"label": {Number: 2, Type: "text"},
		},
	}
	baseSnap := Snapshot{
		Tables:    map[string]Table{"entries": fullTable},
		Views:     map[string]string{},
		Functions: map[string]string{},
	}
	pinnedSnap := Snapshot{
		Tables:    map[string]Table{"entries": fullTable},
		Views:     map[string]string{},
		Functions: map[string]string{},
	}
	emptySource := executionSource(t, fstest.MapFS{
		"packages/envoy/internal/dispatch/store/schema.go":                 {Data: []byte("package store\nimport _ \"embed\"\n//go:embed all:migrations\nvar m embed.FS\n")},
		"packages/envoy/internal/dispatch/store/migrations/1_shape.up.sql": {Data: []byte("create table entries(id bigint, label text);")},
	})
	dropLabel := Report{
		Base: baseSnap,
		Migrations: []MigrationChanges{{
			Migration: "20261229000001_drop_label.up.sql",
			Changes:   []Change{{Table: "entries", Column: "label", Kind: "dropped"}},
		}},
	}

	t.Run("column present in both schemas named only in historical migrations passes", func(t *testing.T) {
		refused, err := CheckReport(dropLabel, pinnedSnap, emptySource, emptySource)
		if err != nil || len(refused) != 0 {
			t.Fatalf("refused = %v, %v; want pass", refused, err)
		}
	})

	t.Run("column created and dropped in this change passes", func(t *testing.T) {
		report := Report{
			Base: Snapshot{Tables: map[string]Table{"entries": {OID: 10, Columns: map[string]Column{"id": {Number: 1, Type: "bigint"}}}}},
			Migrations: []MigrationChanges{{
				Migration: "20261229000002_drop_scratch.up.sql",
				Changes:   []Change{{Table: "entries", Column: "scratch", Kind: "dropped"}},
			}},
		}
		refused, err := CheckReport(report, Snapshot{Tables: report.Base.Tables}, emptySource, emptySource)
		if err != nil || len(refused) != 0 {
			t.Fatalf("refused = %v, %v; want pass", refused, err)
		}
	})

	t.Run("column created after pinned release fails", func(t *testing.T) {
		olderPinned := Snapshot{Tables: map[string]Table{"entries": {OID: 10, Columns: map[string]Column{"id": {Number: 1, Type: "bigint"}}}}}
		refused, err := CheckReport(dropLabel, olderPinned, emptySource, emptySource)
		if err != nil || len(refused) != 1 || !strings.Contains(refused[0], "created after the pinned previous release") {
			t.Fatalf("refused = %v, %v; want post-pin refusal", refused, err)
		}
	})

	t.Run("base view reading dropped column fails even if migration drops the view first", func(t *testing.T) {
		withView := dropLabel
		withView.Base = Snapshot{
			Tables: map[string]Table{"entries": fullTable},
			Views:  map[string]string{"entry_labels": "select label from entries"},
		}
		refused, err := CheckReport(withView, pinnedSnap, emptySource, emptySource)
		if err != nil || len(refused) != 1 || !strings.Contains(refused[0], "view entry_labels") || !strings.Contains(refused[0], "entries.label") {
			t.Fatalf("refused = %v, %v; want base view refusal naming entry_labels and entries.label", refused, err)
		}
	})

	t.Run("pinned schema function using dropped column fails", func(t *testing.T) {
		withFn := Snapshot{
			Tables:    map[string]Table{"entries": fullTable},
			Functions: map[string]string{"read_label()": "create function read_label() returns text language sql as $$ select label from entries limit 1 $$"},
		}
		refused, err := CheckReport(dropLabel, withFn, emptySource, emptySource)
		if err != nil || len(refused) != 1 || !strings.Contains(refused[0], "function read_label()") {
			t.Fatalf("refused = %v, %v; want pinned function refusal", refused, err)
		}
	})

	t.Run("base-only source using dropped column fails", func(t *testing.T) {
		baseWithUse := executionSource(t, nil, executionSite("packages/envoy/internal/dispatch/store/read.go", "select * from entries"))
		refused, err := CheckReport(dropLabel, pinnedSnap, baseWithUse, emptySource)
		if err != nil || len(refused) != 1 || !strings.Contains(refused[0], "the change base") {
			t.Fatalf("refused = %v, %v; want base source refusal", refused, err)
		}
	})

	t.Run("missing or empty artifact and missing source files fail", func(t *testing.T) {
		if refused, err := CheckReport(dropLabel, pinnedSnap, emptySource, nil); err == nil {
			t.Fatalf("missing pinned source authorized contraction: refused=%v", refused)
		}
		if refused, err := CheckReport(dropLabel, pinnedSnap, nil, emptySource); err != nil || len(refused) != 0 {
			t.Fatalf("nil base source refused when absent: refused=%v, err=%v", refused, err)
		}
		if refused, err := CheckReport(dropLabel, pinnedSnap, &Source{Files: emptySource.Files}, emptySource); err == nil {
			t.Fatalf("empty base artifact authorized contraction: refused=%v", refused)
		}
		if refused, err := CheckReport(dropLabel, pinnedSnap, emptySource, &Source{Files: emptySource.Files}); err == nil {
			t.Fatalf("empty pinned artifact authorized contraction: refused=%v", refused)
		}
		if refused, err := CheckReport(dropLabel, pinnedSnap, &Source{Artifact: emptySource.Artifact}, emptySource); err == nil {
			t.Fatalf("missing base historical files authorized contraction: refused=%v", refused)
		}
		if refused, err := CheckReport(dropLabel, pinnedSnap, emptySource, &Source{Artifact: emptySource.Artifact}); err == nil {
			t.Fatalf("missing pinned historical files authorized contraction: refused=%v", refused)
		}
	})

	t.Run("dropped table named only in pinned write fails except seed fill mark", func(t *testing.T) {
		dropFill := Report{
			Base: Snapshot{Tables: map[string]Table{"entries_fill": fullTable}},
			Migrations: []MigrationChanges{{
				Migration: "20261229000003_drop_fill.up.sql",
				Changes:   []Change{{Table: "entries_fill", Kind: "dropped"}},
			}},
		}
		pinnedFill := Snapshot{Tables: map[string]Table{"entries_fill": fullTable}}
		seedOnly := executionSource(t, nil, executionSite("packages/envoy/cmd/dispatch-seed/mark.go", "insert into entries_fill(id) values(1)"))
		refused, err := CheckReport(dropFill, pinnedFill, emptySource, seedOnly)
		if err != nil || len(refused) != 0 {
			t.Fatalf("seed fill mark was refused: %v, %v", refused, err)
		}
		writer := executionSource(t, nil, executionSite("packages/envoy/internal/dispatch/store/write.go", "insert into entries_fill(id) values(1)"))
		refused, err = CheckReport(dropFill, pinnedFill, emptySource, writer)
		if err != nil || len(refused) != 1 || !strings.Contains(refused[0], "the pinned previous release") {
			t.Fatalf("refused = %v, %v; want pinned write refusal", refused, err)
		}
	})
}

func TestExtractTarSourcesPreservesOperationalInputsAndPaths(t *testing.T) {
	archivePath := filepath.Join(t.TempDir(), "files.tar")
	file, err := os.Create(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	writer := tar.NewWriter(file)
	for _, entry := range []struct{ name, data string }{
		{"./packages/envoy/internal/dispatch/store/read.go", "package store\nconst q = `select label from entries`\n"},
		{"./packages/envoy/internal/dispatch/audit/query.sql", "select label from entries"},
		{"./packages/envoy/internal/dispatch/store/read_test.go", "package store\n"},
		{"./packages/envoy/internal/dispatch/audit/read.go", "package audit\nimport _ \"embed\"\n//go:embed query.sql\nvar query string\n"},
		{"./packages/envoy/internal/dispatch/audit/BUILD.bazel", "go_binary(name = \"operator\", srcs = [\"read.go\"])\n"},
		{"./packages/envoy/internal/dispatch/store/testdata/sample.sql", "select label from entries"},
	} {
		if err := writer.WriteHeader(&tar.Header{Name: entry.name, Mode: 0o644, Size: int64(len(entry.data))}); err != nil {
			t.Fatal(err)
		}
		if _, err := writer.Write([]byte(entry.data)); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := ExtractTarSources(archivePath, dir); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "packages/envoy/internal/dispatch/store/read.go"))
	if err != nil || string(got) != "package store\nconst q = `select label from entries`\n" {
		t.Fatalf("extracted Go source = %q, %v; want archived source preserved", got, err)
	}
	uses, err := SourceUses(os.DirFS(dir), Judged{Texts: "select label from entries"}, []Change{{Table: "entries", Column: "label", Kind: "dropped"}})
	if err != nil || len(uses) != 1 || uses[0].Source != "packages/envoy/internal/dispatch/audit/query.sql:1" {
		t.Fatalf("extracted operational SQL = %v, %v; want query.sql preserved", uses, err)
	}
	for _, excluded := range []string{
		"packages/envoy/internal/dispatch/store/read_test.go",
		"packages/envoy/internal/dispatch/store/testdata/sample.sql",
	} {
		if _, err := os.Stat(filepath.Join(dir, excluded)); !os.IsNotExist(err) {
			t.Fatalf("excluded test input %s was extracted: %v", excluded, err)
		}
	}
}
