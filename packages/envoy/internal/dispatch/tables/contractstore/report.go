package contractstore

import (
	"archive/tar"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"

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
			refused = append(refused, fmt.Sprintf("in %s, %s; ship a release without that use first", schema.label, use))
		}
	}
	if previous == nil {
		return nil, fmt.Errorf("the pinned previous release has no verified execution summary")
	}
	trees := []struct {
		label   string
		source  *Source
		refused []string
		err     error
	}{
		{label: "the pinned previous release", source: previous},
		{label: "the change base", source: base},
	}
	var reads sync.WaitGroup
	for index := range trees {
		if tree := &trees[index]; tree.source != nil {
			reads.Go(func() { tree.refused, tree.err = treeRefusals(tree.label, *tree.source, relevant) })
		}
	}
	reads.Wait()
	for _, tree := range trees {
		if tree.err != nil {
			return nil, fmt.Errorf("read %s: %w", tree.label, tree.err)
		}
		refused = append(refused, tree.refused...)
	}
	return refused, nil
}

// treeRefusals lists what one revision's programs and sources still use of the changes.
func treeRefusals(label string, source Source, changes []Change) ([]string, error) {
	uses, err := ArtifactUses(source.Artifact, changes)
	if err != nil {
		return nil, err
	}
	if source.Files == nil {
		return nil, errors.New("original historical source input is missing")
	}
	written, err := SourceUses(source.Files, judged(source.Artifact), changes)
	if err != nil {
		return nil, err
	}
	var refused []string
	for _, use := range append(uses, written...) {
		refused = append(refused, fmt.Sprintf("in %s, %s; ship a release without that use first", label, use))
	}
	return refused, nil
}

// ExtractTarSources preserves protected sources and links, verifying closure before returning success.
// The destination must be an existing empty directory; partial output after an error is unusable.
func ExtractTarSources(archivePath, dir string) error {
	return extractTarInputs(archivePath, dir, false)
}

// ExtractTarMigrations writes migration inputs and refuses migration aliases rather than dropping them.
// The destination must be an existing empty directory; partial output after an error is unusable.
func ExtractTarMigrations(archivePath, dir string) error {
	return extractTarInputs(archivePath, dir, true)
}

func extractTarInputs(archivePath, dir string, migrations bool) error {
	file, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	defer file.Close()
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return err
	}
	if len(entries) != 0 {
		return fmt.Errorf("historical source archive destination must be empty: %s", dir)
	}
	const migrationDir = "packages/envoy/internal/dispatch/store/migrations"
	members := map[string]byte{}
	var links []string
	reader := tar.NewReader(file)
	for {
		header, err := reader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		if header.Typeflag == tar.TypeXGlobalHeader || header.Typeflag == tar.TypeXHeader {
			continue
		}
		name := strings.TrimPrefix(header.Name, "./")
		if header.Typeflag == tar.TypeDir {
			if name == "." || name == "" && header.Name == "./" {
				continue
			}
			name = strings.TrimSuffix(name, "/")
		}
		if !fs.ValidPath(name) || name == "." || strings.Contains(name, "\\") {
			return fmt.Errorf("invalid historical source archive path %q", header.Name)
		}
		if migrations {
			ancestor := name == migrationDir || strings.HasPrefix(migrationDir, name+"/")
			if ancestor && header.Typeflag != tar.TypeDir {
				return fmt.Errorf("unsupported historical migration archive member %q: migration parents must be directories", name)
			}
			if !ancestor && !strings.HasPrefix(name, migrationDir+"/") {
				continue
			}
			if header.Typeflag != tar.TypeReg && header.Typeflag != tar.TypeRegA && header.Typeflag != tar.TypeDir {
				return fmt.Errorf("unsupported historical migration archive member %q: migration aliases and special entries are not supported", name)
			}
		} else if contractsource.Excluded(name) {
			continue
		}
		kind := header.Typeflag
		if kind == tar.TypeRegA {
			kind = tar.TypeReg
		}
		if kind != tar.TypeReg && kind != tar.TypeDir && kind != tar.TypeSymlink {
			return fmt.Errorf("unsupported historical source archive member %q", name)
		}
		if previous, exists := members[name]; exists && (previous != tar.TypeDir || kind != tar.TypeDir) {
			return fmt.Errorf("duplicate historical source archive path or type collision %q", name)
		}
		for parent := path.Dir(name); parent != "."; parent = path.Dir(parent) {
			if previous, exists := members[parent]; exists && previous != tar.TypeDir {
				return fmt.Errorf("historical source archive writes through a non-directory or link: %s through %s", name, parent)
			}
		}
		if err := root.MkdirAll(filepath.FromSlash(path.Dir(name)), 0o755); err != nil {
			return err
		}
		for parent := path.Dir(name); parent != "."; parent = path.Dir(parent) {
			members[parent] = tar.TypeDir
		}
		switch kind {
		case tar.TypeDir:
			if err := root.MkdirAll(filepath.FromSlash(name), 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			out, err := root.OpenFile(filepath.FromSlash(name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
			if err != nil {
				return err
			}
			_, copyErr := io.Copy(out, reader)
			closeErr := out.Close()
			if copyErr != nil {
				return copyErr
			}
			if closeErr != nil {
				return closeErr
			}
		case tar.TypeSymlink:
			if header.Linkname == "" || path.IsAbs(header.Linkname) || strings.ContainsAny(header.Linkname, "\\\x00") {
				return fmt.Errorf("invalid historical source archive link %q -> %q", name, header.Linkname)
			}
			if err := root.Symlink(header.Linkname, filepath.FromSlash(name)); err != nil {
				return err
			}
			links = append(links, name)
		}
		members[name] = kind
	}
	slices.Sort(links)
	for _, name := range links {
		if err := contractsource.WalkSourceLink(root.FS(), name, nil); err != nil {
			return fmt.Errorf("historical source archive: %w", err)
		}
	}
	return nil
}
