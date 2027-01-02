package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
)

// What a process used, and what nobody can compare with a later run, such as the table of connections or a name that another process made beside it
// and took away. go test takes no notice of it either, and keeps a result while the test program is the same file and what it knows of is the same.
// So such a process is kept as go test keeps it: on the whole program, and on all else that it noted. It runs again where a place outside of the
// program, of which the run itself changed what stands there, is another one than at the end of that run: then somebody else changed it.
//
// Each reason is a text. What stands before its first colon says of which kind it is, and behind it stands which file or directory it is about.

// place is one whose state at the end of a run is noted: a file, a directory with the names in it, or those names that fit a pattern (fitNow).
type place struct {
	Kind string `json:"kind"`
	Of   string `json:"of"`
}

const (
	aFile = "file"
	aDir  = "dir"
)

// unsure is the note of such a process. Left is the state of each place once the last process of a run had ended.
type unsure struct {
	ID      string   `json:"id"`
	Reasons []string `json:"reasons"`
	Places  []place  `json:"places,omitempty"`
	Left    []string `json:"left,omitempty"`
}

// not adds a reason, and the places to look at again.
func (s *places) not(reason string, at ...place) {
	if s.unsure == nil {
		s.unsure = &unsure{}
	}
	if !slices.Contains(s.unsure.Reasons, reason) {
		s.unsure.Reasons = append(s.unsure.Reasons, reason)
	}
	for _, one := range at {
		if !slices.Contains(s.unsure.Places, one) {
			s.unsure.Places = append(s.unsure.Places, one)
		}
	}
}

// eachTime are the places of the system that say something else each time, and compares those below /proc that do not, so that a change of one is
// somebody's doing. What is in neither list counts as the first. Settings below /proc/sys and /sys can be compared but for these.
var (
	eachTime = regexp.MustCompile(`^/proc/sys/(fs/(file-nr|inode-nr|inode-state|dentry-state|aio-nr)|kernel/(random/entropy_avail|ns_last_pid))$|^/sys/fs/cgroup/(.*/)?([^/]+\.(current|stat|stat\.local|pressure|peak|events|events\.local|numa_stat)|cgroup\.(procs|threads))$|^/sys/.*/(statistics/[^/]+|scaling_cur_freq)$`)
	compares = regexp.MustCompile(`^/proc/(cpuinfo|version|version_signature|cmdline|devices|filesystems|misc|consoles|execdomains|dma|ioports|iomem|partitions|config\.gz)$`)
)

// lag is how far the clock of a file system can be behind that of a program.
const lag = 50 * time.Millisecond

// cameSince says whether what stands at a place came there, or became another, since this run began.
func (p *plugin) cameSince(name string) bool {
	info, err := os.Lstat(name)
	if err != nil {
		return false
	}
	is, ok := info.Sys().(*syscall.Stat_t)
	return ok && !time.Unix(is.Ctim.Unix()).Before(p.since.Add(-lag))
}

// stateOf is what stands at a place now, for nobody but the plug-in: two states say only whether somebody changed it.
func (p *plugin) stateOf(at place) string {
	switch at.Kind {
	case kindFits:
		return fmt.Sprint(p.fitNow(at.Of))
	case aDir:
		entries, err := os.ReadDir(at.Of)
		if err != nil {
			return why(err)
		}
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		return fmt.Sprintf("%q", names)
	}
	var says []string
	for _, look := range []func(string) (fs.FileInfo, error){os.Lstat, os.Stat} {
		info, err := look(at.Of)
		switch {
		case err != nil:
			says = append(says, why(err))
		case info.IsDir():
			says = append(says, info.Mode().String())
		default:
			says = append(says, fmt.Sprint(info.Mode(), info.Size(), info.ModTime().UnixNano()))
		}
	}
	return strings.Join(says, ", ")
}

func (p *plugin) unsureFile(name string) string { return filepath.Join(p.notes(name), "unsure.json") }

// noteUnsure keeps the note of a process that ended well, and gives the answer on which its record rests.
func (p *plugin) noteUnsure(name, unit string, note *unsure) string {
	note.ID = digest(unit, fmt.Sprint(time.Now().UnixNano()))[:16]
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.unsure[name] == nil {
		p.unsure[name] = map[string]*unsure{}
	}
	p.unsure[name][unit], p.sure[unit] = note, note.ID
	return note.ID
}

// readUnsure says for each process with such a note, before the first one of a run begins, whether its result stands. mu is held.
func (p *plugin) readUnsure(units map[string]work) {
	now := map[place]string{}
	p.sure = map[string]any{}
	for unit, w := range units {
		name := w.of.Name
		if p.unsure[name] == nil {
			// Without the notes of an earlier run, or where nobody can read them, its processes run again.
			notes := map[string]*unsure{}
			if text, err := os.ReadFile(p.unsureFile(name)); err == nil {
				if err := json.Unmarshal(text, &notes); err != nil {
					fmt.Fprintf(os.Stderr, "gotests: nobody can read the notes of %s: %v\n", name, err)
					notes = map[string]*unsure{}
				}
			}
			p.unsure[name] = notes
		}
		note := p.unsure[name][unit]
		if note == nil {
			continue
		}
		p.sure[unit] = note.ID
		if len(note.Left) != len(note.Places) {
			p.sure[unit] = "the run that noted it did not come to its end"
			continue
		}
		for i, at := range note.Places {
			if _, ok := now[at]; !ok {
				now[at] = p.stateOf(at)
			}
			if now[at] != note.Left[i] {
				p.sure[unit] = "since the end of the last run somebody changed " + at.Of
				break
			}
		}
	}
}

// noteLeft notes what stands at the places of these processes once no process of the run is left. Each time that nothing runs can be the last.
func (p *plugin) noteLeft() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	now, names := map[place]string{}, map[string]bool{}
	for unit, w := range p.units {
		note := p.unsure[w.of.Name][unit]
		if note == nil {
			// The note of an earlier result may be gone.
			names[w.of.Name] = names[w.of.Name] || p.unsure[w.of.Name] != nil && p.ended[unit]
			continue
		}
		left := make([]string, len(note.Places))
		for i, at := range note.Places {
			if _, ok := now[at]; !ok {
				now[at] = p.stateOf(at)
			}
			left[i] = now[at]
		}
		note.Left, names[w.of.Name] = left, true
	}
	var failed error
	for name := range names {
		if !names[name] {
			continue
		}
		text, err := json.Marshal(p.unsure[name])
		if err == nil {
			file := p.unsureFile(name)
			if was, _ := os.ReadFile(file); string(was) == string(text) || was == nil && len(p.unsure[name]) == 0 {
				continue
			}
			err = errors.Join(os.MkdirAll(filepath.Dir(file), 0o755), replace(file, text))
		}
		failed = errors.Join(failed, err)
	}
	return failed
}

// forget drops what was said of the last result of a process that has a new one.
func (p *plugin) forget(name, unit string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.unsure[name], unit)
	delete(p.sure, unit)
	delete(p.lost, unit)
}

// sayUnsure says of how many processes something is not known, by the kind of it: first of those that are kept all the same, and then of those that
// run each time. So a number that grows is seen.
func (p *plugin) sayUnsure(to io.Writer) {
	p.mu.Lock()
	defer p.mu.Unlock()
	kept := map[string][]string{}
	for unit, w := range p.units {
		if note := p.unsure[w.of.Name][unit]; note != nil && p.sure[unit] == note.ID && !p.ended[unit] {
			kept[unit] = note.Reasons
		}
	}
	tell := func(what string, of map[string][]string) {
		count, about := map[string]int{}, map[string][]string{}
		for _, unit := range slices.Sorted(maps.Keys(of)) {
			counted := map[string]bool{}
			for _, reason := range of[unit] {
				kind, which, _ := strings.Cut(reason, ": ")
				if !counted[kind] {
					counted[kind] = true
					count[kind]++
				}
				if which != "" && !slices.Contains(about[kind], which) {
					about[kind] = append(about[kind], which)
				}
			}
		}
		for _, kind := range slices.Sorted(maps.Keys(count)) {
			line := fmt.Sprintf("gotests: %s, %d: %s", what, count[kind], kind)
			if all := about[kind]; len(all) > 0 {
				line += ": " + strings.Join(all[:min(3, len(all))], ", ")
				if len(all) > 3 {
					line += fmt.Sprintf(" and %d more", len(all)-3)
				}
			}
			fmt.Fprintln(to, line)
		}
	}
	tell("kept as go test does, with something that nobody knows", kept)
	tell("not kept, as what they used is not known", p.lost)
}
