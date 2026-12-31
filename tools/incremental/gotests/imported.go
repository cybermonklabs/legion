package main

import (
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/legion/tools/incremental/gotests/testkeys/analysis"
)

// importedBy are the directories, each without those below it, of what a test binary takes from outside the project: the packages of Go
// and of the modules in the cache with what they embed and include, the directories above each of them up to its module, where a go.mod
// would take it out of the module, and Go's programs and headers. In bin the go command can be a script that starts another program beside it.
// The analysis knows all of this by its version. But the go command builds from what lies there, so an edit in place is another binary, and
// each test rests on them.
func importedBy(b *analysis.Binary, goroot, tools string) []string {
	dirs := map[string]bool{}
	for _, dir := range []string{filepath.Join(goroot, "bin"), filepath.Join(goroot, "pkg", "include"), tools} {
		if exists(dir) {
			dirs[dir] = true
		}
	}
	for _, p := range b.Packages {
		if p.Own {
			continue
		}
		top := p.Root
		if p.Std {
			top = filepath.Join(goroot, "src")
		}
		add := func(dir string) {
			for dirs[dir] = true; strings.HasPrefix(dir, top+"/"); {
				dir = filepath.Dir(dir)
				dirs[dir] = true
			}
		}
		add(p.Dir)
		for _, name := range p.Embeds {
			add(filepath.Dir(filepath.Join(p.Dir, filepath.FromSlash(name))))
		}
		for _, pattern := range p.Patterns {
			for _, dir := range searched(p.Dir, pattern) {
				add(dir)
			}
		}
		for _, file := range p.Reads {
			if strings.HasPrefix(file, top+"/") {
				add(filepath.Dir(file))
			}
		}
	}
	return slices.Sorted(maps.Keys(dirs))
}

// importedDirs holds what is in such directories. A build begins after the first look at each of them, and a later look that finds a change says
// so until this program ends: nobody can tell then what a build took.
type importedDirs struct {
	mu   sync.Mutex
	dirs map[string]*importedDir
	// known is what the memory says of each directory, once it was read.
	known map[string]importedKnown
}

// importedKnown is the content of a directory and what the file system said of its files then.
type importedKnown struct{ Stat, Sum string }

type importedDir struct {
	mu sync.Mutex
	// looked is when the last look began.
	looked time.Time
	importedKnown
	changed bool
	err     error
}

// look goes through each of these directories that nobody went through since after, and gives the first that changed since the first look at
// it, or nothing.
func (m *importedDirs) look(root, keep string, dirs []string, after time.Time) (changed string, err error) {
	all := make([]*importedDir, len(dirs))
	m.mu.Lock()
	if m.dirs == nil {
		m.dirs, m.known = map[string]*importedDir{}, map[string]importedKnown{}
		if data, err := os.ReadFile(filepath.Join(keep, importedFile)); keep != "" && err == nil && json.Unmarshal(data, &m.known) != nil {
			m.known = map[string]importedKnown{}
		}
	}
	for i, dir := range dirs {
		if m.dirs[dir] == nil {
			m.dirs[dir] = &importedDir{}
		}
		all[i] = m.dirs[dir]
	}
	m.mu.Unlock()
	next := make(chan int)
	var looks sync.WaitGroup
	for range min(runtime.GOMAXPROCS(0), len(all)) {
		looks.Go(func() {
			for i := range next {
				all[i].look(under(root, dirs[i]), m.of(dirs[i]), after)
			}
		})
	}
	for i := range all {
		next <- i
	}
	close(next)
	looks.Wait()
	isNew := false
	m.mu.Lock()
	defer m.mu.Unlock()
	for i, one := range all {
		one.mu.Lock()
		if err = errors.Join(err, one.err); one.changed && changed == "" {
			changed = dirs[i]
		}
		if one.Stat != "" && m.known[dirs[i]] != one.importedKnown {
			m.known[dirs[i]], isNew = one.importedKnown, true
		}
		one.mu.Unlock()
	}
	if isNew && keep != "" {
		err = errors.Join(err, m.remember(keep))
	}
	return changed, err
}

// importedFile is the memory's file, and importedMost the number of directories from which on it forgets those that this program did not see.
const (
	importedFile = "imported.json"
	importedMost = 50000
)

func (m *importedDirs) remember(keep string) error {
	if len(m.known) > importedMost {
		maps.DeleteFunc(m.known, func(dir string, _ importedKnown) bool { return m.dirs[dir] == nil })
	}
	data, err := json.Marshal(m.known)
	if err != nil {
		return err
	}
	return cmp.Or(os.MkdirAll(keep, 0o755), writeWhole(filepath.Join(keep, importedFile), data))
}

func (m *importedDirs) of(dir string) importedKnown {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.known[dir]
}

// answer says what is in a directory, or nil where look did not get there.
func (m *importedDirs) answer(dir string) any {
	m.mu.Lock()
	one := m.dirs[dir]
	m.mu.Unlock()
	if one == nil {
		return nil
	}
	one.mu.Lock()
	defer one.mu.Unlock()
	switch {
	case one.err != nil:
		return nil
	case one.changed:
		return "it changed while a run was under way"
	}
	return one.Sum
}

func (d *importedDir) look(dir string, known importedKnown, after time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.err != nil || d.changed || !d.looked.IsZero() && !d.looked.Before(after) {
		return
	}
	for range 5 {
		began := time.Now()
		var now importedKnown
		var files []importedFileOf
		var newest time.Time
		if now.Stat, files, newest, d.err = filesIn(dir); d.err != nil {
			return
		}
		if d.Stat != "" {
			d.looked, d.changed = began, now.Stat != d.Stat
			return
		}
		if now.Stat == known.Stat {
			d.looked, d.importedKnown = began, known
			return
		}
		// The time of a file that changed just now does not tell it from one that changes next.
		if newest.Before(began.Add(-tick)) {
			if now.Sum, d.err = contentOf(files); d.err != nil {
				return
			}
			var again string
			if again, _, _, d.err = filesIn(dir); d.err != nil || again == now.Stat {
				d.looked, d.importedKnown = began, now
				return
			}
		}
		time.Sleep(2 * tick)
	}
	d.err = fmt.Errorf("%s changes all the time", dir)
}

// importedFileOf is a file or a directory in a directory: its path, and what counts of it beside its content.
type importedFileOf struct {
	at, says string
	isFile   bool
}

// filesIn gives a digest of what the file system says of all that is in a directory, without what is in those below it, and the time of the
// last change of a file there. A link counts by where it leads and by the file that is there.
func filesIn(dir string) (stat string, files []importedFileOf, newest time.Time, err error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", nil, newest, err
	}
	sum := sha256.New()
	for _, entry := range entries {
		one := importedFileOf{at: filepath.Join(dir, entry.Name()), says: entry.Name()}
		if entry.IsDir() {
			one.says += " directory"
			fmt.Fprintf(sum, "%q\n", one.says)
			files = append(files, one)
			continue
		}
		info, err := entry.Info()
		if err == nil && info.Mode()&os.ModeSymlink != 0 {
			var to string
			if to, err = os.Readlink(one.at); err == nil {
				one.says += " link to " + to
			}
			if behind, statErr := os.Stat(one.at); err == nil && statErr == nil {
				info = behind
			}
		}
		if err != nil {
			return "", nil, newest, err
		}
		s := stampOf(info)
		if s.changed.After(newest) {
			newest = s.changed
		}
		one.isFile = info.Mode().IsRegular()
		one.says = fmt.Sprintf("%s %v %t", one.says, info.Mode().Type(), info.Mode()&0o100 != 0)
		fmt.Fprintf(sum, "%q %d %d %d\n", one.says, s.inode, s.size, s.changed.UnixNano())
		files = append(files, one)
	}
	return fmt.Sprintf("%x", sum.Sum(nil)), files, newest, nil
}

// contentOf is the digest of what is in a directory: the names, where links lead, which files are programs, and what is in them.
func contentOf(files []importedFileOf) (string, error) {
	all := sha256.New()
	for _, one := range files {
		fmt.Fprintf(all, "%q\n", one.says)
		if !one.isFile {
			continue
		}
		f, err := os.Open(one.at)
		if err != nil {
			return "", err
		}
		sum := sha256.New()
		_, err = io.Copy(sum, f)
		if err = cmp.Or(err, f.Close()); err != nil {
			return "", err
		}
		fmt.Fprintf(all, "%x\n", sum.Sum(nil))
	}
	return fmt.Sprintf("%x", all.Sum(nil)), nil
}
