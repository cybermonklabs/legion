package contractstore

import (
	"archive/tar"
	"crypto/sha256"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"
	"sync"
	"testing/fstest"

	"github.com/sjawhar/envoy/internal/dispatch/tables/contractsource"
)

// MigrationDir is the directory of Dispatch's migrations in a source tree.
const MigrationDir = "packages/envoy/internal/dispatch/store/migrations"

type sourceArchive struct {
	fstest.MapFS
	listings map[string][]fs.DirEntry
}

// ReadDir lists a directory from the listing that the archive keeps, since MapFS walks every file for one.
func (a sourceArchive) ReadDir(name string) ([]fs.DirEntry, error) {
	if listing, held := a.listings[name]; held {
		return slices.Clone(listing), nil
	}
	return nil, &fs.PathError{Op: "readdir", Path: name, Err: fs.ErrNotExist}
}

// Archives reads the source archives of one comparison. It holds equal members of several once.
type Archives struct{ held sync.Map }

// Read holds a source archive in memory with its protected sources and links, and verifies the
// closure of each link. It refuses an alias among the migrations, which a reader of the schema
// could leave out.
func (a *Archives) Read(archivePath string) (fs.FS, error) {
	file, err := os.Open(archivePath)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	archive := sourceArchive{MapFS: fstest.MapFS{}, listings: map[string][]fs.DirEntry{".": nil}}
	var links []string
	reader := tar.NewReader(file)
	for {
		header, err := reader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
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
			return nil, fmt.Errorf("invalid historical source archive path %q", header.Name)
		}
		if name == MigrationDir || strings.HasPrefix(MigrationDir, name+"/") {
			if header.Typeflag != tar.TypeDir {
				return nil, fmt.Errorf("unsupported historical migration archive member %q: migration parents must be directories", name)
			}
		} else if strings.HasPrefix(name, MigrationDir+"/") && header.Typeflag != tar.TypeReg && header.Typeflag != tar.TypeDir {
			return nil, fmt.Errorf("unsupported historical migration archive member %q: migration aliases and special entries are not supported", name)
		}
		if contractsource.Excluded(name) {
			continue
		}
		held := &fstest.MapFile{Mode: 0o644}
		switch header.Typeflag {
		case tar.TypeDir:
			held.Mode = fs.ModeDir | 0o755
		case tar.TypeReg:
			held.Data = make([]byte, header.Size)
			if _, err := io.ReadFull(reader, held.Data); err != nil {
				return nil, fmt.Errorf("read historical source archive member %q: %w", name, err)
			}
			same, _ := a.held.LoadOrStore(sha256.Sum256(held.Data), held.Data)
			held.Data = same.([]byte)
		case tar.TypeSymlink:
			if header.Linkname == "" || path.IsAbs(header.Linkname) || strings.ContainsAny(header.Linkname, "\\\x00") {
				return nil, fmt.Errorf("invalid historical source archive link %q -> %q", name, header.Linkname)
			}
			held.Mode, held.Data = fs.ModeSymlink|0o777, []byte(header.Linkname)
			links = append(links, name)
		default:
			return nil, fmt.Errorf("unsupported historical source archive member %q", name)
		}
		if err := archive.hold(name, held); err != nil {
			return nil, err
		}
	}
	for name := range archive.listings {
		slices.SortFunc(archive.listings[name], func(a, b fs.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
	}
	slices.Sort(links)
	for _, name := range links {
		if err := contractsource.WalkSourceLink(archive, name, nil); err != nil {
			return nil, fmt.Errorf("historical source archive: %w", err)
		}
	}
	return archive, nil
}

func (a sourceArchive) hold(name string, held *fstest.MapFile) error {
	if previous := a.MapFS[name]; previous != nil {
		if previous.Mode.IsDir() && held.Mode.IsDir() {
			return nil
		}
		return fmt.Errorf("duplicate historical source archive path or type collision %q", name)
	}
	if parent := path.Dir(name); parent != "." {
		if above := a.MapFS[parent]; above == nil {
			if err := a.hold(parent, &fstest.MapFile{Mode: fs.ModeDir | 0o755}); err != nil {
				return err
			}
		} else if !above.Mode.IsDir() {
			return fmt.Errorf("historical source archive writes through a non-directory or link: %s through %s", name, parent)
		}
	}
	a.MapFS[name] = held
	if held.Mode.IsDir() {
		a.listings[name] = nil
	}
	info, err := a.Lstat(name)
	if err != nil {
		return err
	}
	a.listings[path.Dir(name)] = append(a.listings[path.Dir(name)], fs.FileInfoToDirEntry(info))
	return nil
}
