package contractstore

import (
	"archive/tar"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing/fstest"
)

// Report keeps the base shape beside each contraction so checks can distinguish a column added by
// this change from one that only a build newer than the pinned release knows.
type Report struct {
	Base       Snapshot           `json:"base"`
	Head       Snapshot           `json:"head"`
	Migrations []MigrationChanges `json:"migrations"`
}

func (r Report) Changes() []Change {
	var changes []Change
	for _, migration := range r.Migrations {
		changes = append(changes, migration.Changes...)
	}
	return changes
}

func (s Snapshot) Has(table, column string) bool {
	t, ok := s.Tables[table]
	if !ok {
		return false
	}
	if column == "" {
		return true
	}
	_, ok = t.Columns[column]
	return ok
}

func (c Change) Target() string {
	if c.Column == "" {
		return c.Table
	}
	return c.Table + "." + c.Column
}

// CheckReport judges each contraction against the pinned previous release and the change base.
// A table or column absent from the base was created by this change and needs no older build.
func CheckReport(report Report, pinned Snapshot, baseFiles, pinnedFiles fs.FS) ([]string, error) {
	var refused []string
	var relevant []Change
	for _, m := range report.Migrations {
		for _, c := range m.Changes {
			if !report.Base.Has(c.Table, c.Column) {
				continue
			}
			if !pinned.Has(c.Table, c.Column) {
				refused = append(refused, fmt.Sprintf("%s: %s (%s) was created after the pinned previous release, so that release cannot prove compatibility; wait for the previous-release pin to move", m.Migration, c.Target(), c.Kind))
				continue
			}
			relevant = append(relevant, c)
		}
	}
	if len(relevant) == 0 {
		return refused, nil
	}
	for _, schema := range []struct {
		label    string
		snapshot Snapshot
	}{
		{"the base's schema", report.Base},
		{"the pinned previous release's schema", pinned},
	} {
		uses, err := SnapshotUses(schema.snapshot, relevant)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", schema.label, err)
		}
		for _, use := range uses {
			refused = append(refused, fmt.Sprintf("%s in %s still uses %s (%s); ship a release without that use first", use.Source, schema.label, use.Change.Target(), use.Change.Kind))
		}
	}
	for _, tree := range []struct {
		label string
		files fs.FS
	}{
		{"the pinned previous release", pinnedFiles},
		{"the change base", baseFiles},
	} {
		if tree.files == nil {
			continue
		}
		uses, err := SourceUses(tree.files, relevant)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", tree.label, err)
		}
		for _, use := range uses {
			refused = append(refused, fmt.Sprintf("%s in %s still uses %s (%s); ship a release without that use first", use.Source, tree.label, use.Change.Target(), use.Change.Kind))
		}
	}
	return refused, nil
}

// ReadTarSources loads non-test Go and SQL files under packages/envoy from a tar archive.
// prefix is stripped when present (for example "files/" in change_base's files.tar).
func ReadTarSources(archivePath, prefix string) (fstest.MapFS, error) {
	file, err := os.Open(archivePath)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	result := fstest.MapFS{}
	reader := tar.NewReader(file)
	for {
		header, err := reader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		if header.Typeflag != tar.TypeReg {
			continue
		}
		name := strings.TrimPrefix(path.Clean(header.Name), "./")
		if prefix != "" {
			var ok bool
			name, ok = strings.CutPrefix(name, prefix)
			if !ok {
				continue
			}
		}
		if !strings.HasPrefix(name, "packages/envoy/") {
			continue
		}
		if !strings.HasSuffix(name, ".go") && !strings.HasSuffix(name, ".sql") {
			continue
		}
		if strings.HasSuffix(name, "_test.go") || strings.Contains(name, "/testdata/") || strings.HasPrefix(name, "packages/envoy/infra/") {
			continue
		}
		data, err := io.ReadAll(reader)
		if err != nil {
			return nil, err
		}
		result[name] = &fstest.MapFile{Data: data}
	}
	return result, nil
}

// ExtractTarMigrations writes Dispatch's migration files from a release source archive into dir.
func ExtractTarMigrations(archivePath, dir string) error {
	file, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	defer file.Close()
	reader := tar.NewReader(file)
	const wantPrefix = "packages/envoy/internal/dispatch/store/migrations/"
	for {
		header, err := reader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		if header.Typeflag != tar.TypeReg {
			continue
		}
		name := strings.TrimPrefix(path.Clean(header.Name), "./")
		if !strings.HasPrefix(name, wantPrefix) {
			continue
		}
		out := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
			return err
		}
		data, err := io.ReadAll(reader)
		if err != nil {
			return err
		}
		if err := os.WriteFile(out, data, 0o644); err != nil {
			return err
		}
	}
	return nil
}
