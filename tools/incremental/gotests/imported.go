package main

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/legion/tools/testkeys/analysis"
)

// importedBy are the directories of what a test binary takes from outside the project: Go's own sources and tools, the go command too, which
// can be a script that starts another one beside it, and each module in the cache. The analysis knows them by their version. But the go command builds from what lies there, so an edit in place is another binary, and
// each test rests on them.
func importedBy(b *analysis.Binary, goroot string) []string {
	dirs := []string{filepath.Join(goroot, "src"), filepath.Join(goroot, "pkg")}
	if bin := filepath.Join(goroot, "bin"); exists(bin) {
		dirs = append(dirs, bin)
	}
	for _, p := range b.Packages {
		if !p.Own && !p.Std && !slices.Contains(dirs, p.Root) {
			dirs = append(dirs, p.Root)
		}
	}
	return dirs
}

// importedDirs holds what is in such directories. A build begins after the first look at each of them, and a later look that finds a change says
// so until this program ends: nobody can tell then what a build took.
type importedDirs struct {
	mu   sync.Mutex
	dirs map[string]*importedDir
}

type importedDir struct {
	mu sync.Mutex
	// looked is when the last look began, stat what it found, and sum the digest of the content.
	looked    time.Time
	stat, sum string
	changed   bool
	err       error
}

// look goes through each of these directories that nobody went through since after, and gives the first that changed since the first look at
// it, or nothing.
func (m *importedDirs) look(root, keep string, dirs []string, after time.Time) (changed string, err error) {
	all := make([]*importedDir, len(dirs))
	m.mu.Lock()
	if m.dirs == nil {
		m.dirs = map[string]*importedDir{}
	}
	for i, dir := range dirs {
		if m.dirs[dir] == nil {
			m.dirs[dir] = &importedDir{}
		}
		all[i] = m.dirs[dir]
	}
	m.mu.Unlock()
	places := make(chan struct{}, runtime.GOMAXPROCS(0))
	var looks sync.WaitGroup
	for i, one := range all {
		looks.Go(func() {
			places <- struct{}{}
			defer func() { <-places }()
			one.look(under(root, dirs[i]), keep, after)
		})
	}
	looks.Wait()
	for i, one := range all {
		one.mu.Lock()
		if err = errors.Join(err, one.err); one.changed && changed == "" {
			changed = dirs[i]
		}
		one.mu.Unlock()
	}
	return changed, err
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
	return one.sum
}

func (d *importedDir) look(dir, keep string, after time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.err != nil || d.changed || !d.looked.IsZero() && !d.looked.Before(after) {
		return
	}
	for range 5 {
		began := time.Now()
		var stat string
		var files []string
		var newest time.Time
		if stat, files, newest, d.err = filesIn(dir); d.err != nil {
			return
		}
		if d.stat != "" {
			d.looked, d.changed = began, stat != d.stat
			return
		}
		// The time of a file that changed just now does not tell it from one that changes next.
		if newest.Before(began.Add(-tick)) {
			var again string
			if d.sum, d.err = contentOf(dir, keep, stat, files); d.err != nil {
				return
			}
			if again, _, _, d.err = filesIn(dir); d.err != nil || again == stat {
				d.looked, d.stat = began, stat
				return
			}
		}
		time.Sleep(2 * tick)
	}
	d.err = fmt.Errorf("%s changes all the time", dir)
}

// filesIn gives a digest of the name and of what the file system says of all that is in a directory, its files and links, and the time of the
// last change.
func filesIn(dir string) (stat string, files []string, newest time.Time, err error) {
	// Such a directory can be a link, as where a distribution keeps Go's sources elsewhere.
	if dir, err = filepath.EvalSymlinks(dir); err != nil {
		return "", nil, newest, err
	}
	sum := sha256.New()
	err = filepath.WalkDir(dir, func(at string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := os.Lstat(at)
		if err != nil {
			return err
		}
		s := stampOf(info)
		if s.changed.After(newest) {
			newest = s.changed
		}
		if !info.IsDir() {
			files = append(files, at)
		}
		_, err = fmt.Fprintf(sum, "%q %v %d %d %d\n", at, info.Mode(), s.inode, s.size, s.changed.UnixNano())
		return err
	})
	return fmt.Sprintf("%x", sum.Sum(nil)), files, newest, err
}

// contentOf is the digest of these files of a directory: their names from there, what is in them, and whether they are programs. keep
// remembers it for as long as the file system says the same.
func contentOf(dir, keep, stat string, files []string) (string, error) {
	file := filepath.Join(keep, "imported-"+digest(dir)+".json")
	var known struct{ Stat, Sum string }
	if data, err := os.ReadFile(file); keep != "" && err == nil && json.Unmarshal(data, &known) == nil && known.Stat == stat {
		return known.Sum, nil
	}
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", err
	}
	parts, faults := make([]string, len(files)), make([]error, len(files))
	var reads sync.WaitGroup
	next := make(chan int)
	for range runtime.GOMAXPROCS(0) {
		reads.Go(func() {
			for i := range next {
				parts[i], faults[i] = contentIn(real, files[i])
			}
		})
	}
	for i := range files {
		next <- i
	}
	close(next)
	reads.Wait()
	if err := errors.Join(faults...); err != nil {
		return "", err
	}
	known.Stat, known.Sum = stat, digest(parts...)
	if keep == "" {
		return known.Sum, nil
	}
	data, err := json.Marshal(known)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(keep, 0o755); err != nil {
		return "", err
	}
	return known.Sum, writeWhole(file, data)
}

func contentIn(dir, file string) (string, error) {
	name, err := filepath.Rel(dir, file)
	if err != nil {
		return "", err
	}
	info, err := os.Lstat(file)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		to, err := os.Readlink(file)
		return digest(name, "link", to), err
	}
	f, err := os.Open(file)
	if err != nil {
		return "", err
	}
	defer f.Close()
	sum := sha256.New()
	if _, err := io.Copy(sum, f); err != nil {
		return "", err
	}
	return digest(name, fmt.Sprint(info.Mode()&0o100 != 0), fmt.Sprintf("%x", sum.Sum(nil))), nil
}
