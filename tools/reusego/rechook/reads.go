package rechook

import (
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
// that the goroutine holds, as a mark does, or to what belongs to no test. A relative path is read
// against the directory the process is in now. What this package itself writes is left out.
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
	if kind != "getenv" {
		if name[0] != '/' {
			dir, err := syscall.Getwd()
			if err != nil {
				dir = "?"
			}
			name = dir + "/" + name
		}
		if name == raw.dir || strings.HasPrefix(name, raw.dir+"/") {
			return
		}
	}
	one := Seen{kind, name}
	if l := ownLabels(getProfLabel()); l != nil {
		if r := l.held.Load(); r != nil {
			r.seen.add(one)
			if l.held.Load() == r {
				return
			}
		}
	}
	// The one that makes this process's file holds raw.mu, and looks at the directories above it.
	if strings.HasPrefix(raw.dir, name+"/") {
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

// everSeen is what the test of r saw, and the tests under it, and each test above it itself.
func (r *record) everSeen() []Seen {
	all := slices.Concat(r.seen.list(), r.seenBelow)
	for up := r.up; up != nil; up = up.up {
		all = append(all, up.seen.list()...)
	}
	slices.SortFunc(all, func(a, b Seen) int { return slices.Compare(a[:], b[:]) })
	return slices.Compact(all)
}
