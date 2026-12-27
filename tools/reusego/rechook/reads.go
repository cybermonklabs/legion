package rechook

import (
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
)

// A Seen is something outside the process that code looked at, by its kind and its name: "open" or
// "stat" with an absolute path, or "getenv" with the name of a variable.
type Seen [2]string

type seenSet struct {
	mu   sync.Mutex
	held map[Seen]bool
}

func (s *seenSet) add(one Seen) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.held[one] {
		return false
	}
	if s.held == nil {
		s.held = map[Seen]bool{}
	}
	s.held[one] = true
	return true
}

func (s *seenSet) list() []Seen {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Seen, 0, len(s.held))
	for one := range s.held {
		out = append(out, one)
	}
	return out
}

var unheldSeen seenSet

// Saw notes that the calling goroutine looked at something outside the process. It goes to the record
// that the goroutine holds, as a mark does, or to what belongs to no test. What this package itself looks
// at is left out, and so is what no test holds and stands in or above the directory of the marks.
//
// A relative path is noted once for each directory that the process was in so far (Moved). An os.Root that
// was opened before the process moved still reads from the first directory, and the logger gives its name as
// if from the present one. A name too many costs a run, and a name too few would keep a test wrongly.
// So where one test moves the process, the relative looks of each later test have one more name.
//
// Go's own test logger (internal/testlog) reports each such look that the os package makes, and only
// code of the standard library can ask it to. So this package has no caller in it: whoever compiles it
// into the standard library adds the file that hands the logger over.
//
// The logger is told of os.Open and what is built on it, of os.Stat and os.Lstat, of os.Getenv and
// os.LookupEnv, and of os.Chdir. It is not told of os.Readlink, os.Environ, os.Getwd or os.Hostname, of
// what a change to a file finds there (os.Mkdir, os.Remove, os.Rename), of a call through the syscall
// package, of a connection, or of what a program that the code starts does. So a list of what a test saw
// shows no more than what these functions looked at, and somebody else has to watch the process.
func Saw(kind, name string) {
	if !Recording() || name == "" {
		return
	}
	if kind == "getenv" || name[0] == '/' {
		saw(Seen{kind, name})
		return
	}
	for _, dir := range places.list() {
		saw(Seen{kind, strings.TrimSuffix(dir, "/") + "/" + name})
	}
}

// Moved notes that the process is in another directory now, as the test logger's Chdir says it.
func Moved(dir string) {
	if Recording() {
		places.add(dir)
	}
}

// places are the directories that the process was in, from its start on.
var places = func() *placeSet {
	p := &placeSet{}
	if Recording() {
		p.now()
	}
	return p
}()

type placeSet struct {
	mu   sync.Mutex
	held []string
}

func (p *placeSet) add(dir string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !slices.Contains(p.held, dir) {
		p.held = append(p.held, dir)
	}
}

func (p *placeSet) now() {
	if dir, err := syscall.Getwd(); err == nil {
		p.add(dir)
	}
}

// list also asks where the process is now, because the syscall package can move it with no word to anybody.
func (p *placeSet) list() []string {
	p.now()
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.held)
}

func saw(one Seen) {
	if l := ownLabels(getProfLabel()); l != nil {
		if r := l.held.Load(); r != nil {
			r.seen.add(one)
			if l.held.Load() == r {
				return
			}
		}
	}
	if one[0] != "getenv" && ours(one[1]) {
		return
	}
	if unheldSeen.add(one) && started.Load() {
		raw.mu.Lock()
		defer raw.mu.Unlock()
		if raw.stopped {
			return
		}
		if err := write(unattributedLine{Kind: "unattributed", Seen: []Seen{one}}); err != nil {
			stop(err)
		}
	}
}

// ours says whether this package looks at a path itself as it makes the file of this process: that file, its
// directory and those above it. It holds raw.mu then, and no record. It names each without ".." or a double
// slash, so another name is somebody else's, also where it begins with the same directory.
func ours(name string) bool {
	return filepath.Clean(name) == name && (name == raw.dir || strings.HasPrefix(name, raw.dir+"/") || strings.HasPrefix(raw.dir, strings.TrimSuffix(name, "/")+"/"))
}

// everSeen is what the test of r saw, and the tests under it, and each test above it itself up to now, which
// is when the test of r ends.
func (r *record) everSeen() []Seen {
	all := slices.Concat(r.seen.list(), r.seenBelow)
	for up := r.up; up != nil; up = up.up {
		all = append(all, up.seen.list()...)
	}
	slices.SortFunc(all, func(a, b Seen) int { return slices.Compare(a[:], b[:]) })
	return slices.Compact(all)
}
