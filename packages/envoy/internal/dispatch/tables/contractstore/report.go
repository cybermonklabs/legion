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

	"github.com/sjawhar/envoy/internal/dispatch/tables/contractsource"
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

// Source pairs a compiler-free artifact with its original verified source input.
type Source struct {
	Artifact contractsource.Artifact
	Files    fs.FS
}

// CheckReport judges each contraction against the pinned previous release and the change base.
// A table or column absent from the base was created by this change and needs no older build.
// A nil base means there was no change base, not that an applicable base artifact went missing.
func CheckReport(report Report, pinned Snapshot, base, previous *Source) ([]string, error) {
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
	if previous == nil {
		return nil, fmt.Errorf("the pinned previous release has no verified execution summary")
	}
	for _, tree := range []struct {
		label  string
		source *Source
	}{
		{"the pinned previous release", previous},
		{"the change base", base},
	} {
		if tree.source == nil {
			continue
		}
		uses, err := ArtifactUses(tree.source.Artifact, relevant)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", tree.label, err)
		}
		if tree.source.Files == nil {
			return nil, fmt.Errorf("read %s: original historical source input is missing", tree.label)
		}
		producers, err := ProducerUses(tree.source.Files, relevant)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", tree.label, err)
		}
		for _, use := range append(uses, producers...) {
			refused = append(refused, fmt.Sprintf("%s in %s still uses %s (%s); ship a release without that use first", use.Source, tree.label, use.Change.Target(), use.Change.Kind))
		}
	}
	return refused, nil
}

// ExtractTarSources retains every source kind in a historical archive, except inputs excluded by
// both generation and comparison. It refuses links and paths that leave the source tree.
func ExtractTarSources(archivePath, dir string) error {
	file, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	defer file.Close()
	reader := tar.NewReader(file)
	seen := map[string]bool{}
	for {
		header, err := reader.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if header.Typeflag == tar.TypeXGlobalHeader || header.Typeflag == tar.TypeXHeader {
			continue
		}
		name := path.Clean(header.Name)
		if name == "." && header.Typeflag == tar.TypeDir {
			continue
		}
		if !fs.ValidPath(name) || strings.Contains(name, "\\") {
			return fmt.Errorf("invalid historical source archive path %q", header.Name)
		}
		if contractsource.Excluded(name) {
			continue
		}
		out := filepath.Join(dir, filepath.FromSlash(name))
		if header.Typeflag == tar.TypeDir {
			if err := os.MkdirAll(out, 0o755); err != nil {
				return err
			}
			continue
		}
		if seen[name] {
			return fmt.Errorf("duplicate historical source archive path %q", name)
		}
		seen[name] = true
		for parent := path.Dir(name); parent != "."; parent = path.Dir(parent) {
			info, err := os.Lstat(filepath.Join(dir, filepath.FromSlash(parent)))
			if err == nil && info.Mode()&fs.ModeSymlink != 0 {
				return fmt.Errorf("historical source archive writes through a link: %s", name)
			}
			if err != nil && !os.IsNotExist(err) {
				return err
			}
		}
		if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
			return err
		}
		switch header.Typeflag {
		case tar.TypeReg, tar.TypeRegA:
			data, err := io.ReadAll(reader)
			if err != nil {
				return err
			}
			if err := os.WriteFile(out, data, 0o644); err != nil {
				return err
			}
		case tar.TypeSymlink:
			if path.IsAbs(header.Linkname) || !fs.ValidPath(path.Join(path.Dir(name), header.Linkname)) {
				return fmt.Errorf("historical source archive link escapes the source tree: %s", name)
			}
			if err := os.Symlink(header.Linkname, out); err != nil {
				return err
			}
		default:
			return fmt.Errorf("unsupported historical source archive member %q", name)
		}
	}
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
