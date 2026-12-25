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
	emptyFS := fstest.MapFS{
		"packages/envoy/internal/dispatch/store/schema.go":                 {Data: []byte("package store\nimport _ \"embed\"\n//go:embed all:migrations\nvar m embed.FS\n")},
		"packages/envoy/internal/dispatch/store/migrations/1_shape.up.sql": {Data: []byte("create table entries(id bigint, label text);")},
	}
	dropLabel := Report{
		Base: baseSnap,
		Migrations: []MigrationChanges{{
			Migration: "20261229000001_drop_label.up.sql",
			Changes:   []Change{{Table: "entries", Column: "label", Kind: "dropped"}},
		}},
	}

	t.Run("column present in both schemas named only in historical migrations passes", func(t *testing.T) {
		refused, err := CheckReport(dropLabel, pinnedSnap, emptyFS, emptyFS)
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
		refused, err := CheckReport(report, Snapshot{Tables: report.Base.Tables}, emptyFS, emptyFS)
		if err != nil || len(refused) != 0 {
			t.Fatalf("refused = %v, %v; want pass", refused, err)
		}
	})

	t.Run("column created after pinned release fails", func(t *testing.T) {
		olderPinned := Snapshot{Tables: map[string]Table{"entries": {OID: 10, Columns: map[string]Column{"id": {Number: 1, Type: "bigint"}}}}}
		refused, err := CheckReport(dropLabel, olderPinned, emptyFS, emptyFS)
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
		refused, err := CheckReport(withView, pinnedSnap, emptyFS, emptyFS)
		if err != nil || len(refused) != 1 || !strings.Contains(refused[0], "view entry_labels") || !strings.Contains(refused[0], "entries.label") {
			t.Fatalf("refused = %v, %v; want base view refusal naming entry_labels and entries.label", refused, err)
		}
	})

	t.Run("pinned schema function using dropped column fails", func(t *testing.T) {
		withFn := Snapshot{
			Tables:    map[string]Table{"entries": fullTable},
			Functions: map[string]string{"read_label()": "create function read_label() returns text language sql as $$ select label from entries limit 1 $$"},
		}
		refused, err := CheckReport(dropLabel, withFn, emptyFS, emptyFS)
		if err != nil || len(refused) != 1 || !strings.Contains(refused[0], "function read_label()") {
			t.Fatalf("refused = %v, %v; want pinned function refusal", refused, err)
		}
	})

	t.Run("base-only source using dropped column fails", func(t *testing.T) {
		baseWithUse := fstest.MapFS{
			"packages/envoy/internal/dispatch/store/read.go": {Data: []byte("package store\nconst q = `select * from entries`\n")},
		}
		refused, err := CheckReport(dropLabel, pinnedSnap, baseWithUse, emptyFS)
		if err != nil || len(refused) != 1 || !strings.Contains(refused[0], "the change base") {
			t.Fatalf("refused = %v, %v; want base source refusal", refused, err)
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
		seedOnly := fstest.MapFS{
			"packages/envoy/cmd/dispatch-seed/mark.go": {Data: []byte("package main\nconst mark = `insert into entries_fill(id) values(1)`\n")},
		}
		refused, err := CheckReport(dropFill, pinnedFill, emptyFS, seedOnly)
		if err != nil || len(refused) != 0 {
			t.Fatalf("seed fill mark was refused: %v, %v", refused, err)
		}
		writer := fstest.MapFS{
			"packages/envoy/internal/dispatch/store/write.go": {Data: []byte("package store\nconst w = `insert into entries_fill(id) values(1)`\n")},
		}
		refused, err = CheckReport(dropFill, pinnedFill, emptyFS, writer)
		if err != nil || len(refused) != 1 || !strings.Contains(refused[0], "the pinned previous release") {
			t.Fatalf("refused = %v, %v; want pinned write refusal", refused, err)
		}
	})
}

func TestReadTarSourcesReadsAChangeBaseArchive(t *testing.T) {
	archivePath := filepath.Join(t.TempDir(), "files.tar")
	file, err := os.Create(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	writer := tar.NewWriter(file)
	for _, entry := range []struct {
		name, body string
	}{
		{"./packages/envoy/go.mod", "module example.com/older-envoy\n"},
		{"./packages/envoy/infra/go.mod", "module example.com/older-envoy/infra\n"},
		{"./packages/envoy/internal/dispatch/store/read.go", "package store\nconst q = `select label from entries`\n"},
		{"./packages/envoy/internal/dispatch/store/read_test.go", "package store\nconst q = `select unused from entries`\n"},
	} {
		data := []byte(entry.body)
		if err := writer.WriteHeader(&tar.Header{
			Name: entry.name,
			Mode: 0o644,
			Size: int64(len(data)),
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := writer.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	got, err := ReadTarSources(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := got["packages/envoy/go.mod"]; !ok {
		t.Fatalf("ReadTarSources omitted packages/envoy/go.mod: keys=%v", got)
	}
	if _, ok := got["packages/envoy/infra/go.mod"]; ok {
		t.Fatalf("ReadTarSources kept packages/envoy/infra/go.mod")
	}
	if _, ok := got["packages/envoy/internal/dispatch/store/read_test.go"]; ok {
		t.Fatalf("ReadTarSources kept test file")
	}
	uses, err := SourceUses(got, []Change{{Table: "entries", Column: "label", Kind: "dropped"}})
	if err != nil || len(uses) != 1 || uses[0].Source != "packages/envoy/internal/dispatch/store/read.go" {
		t.Fatalf("the base's archived source must block the column drop: uses=%v, err=%v", uses, err)
	}
}
