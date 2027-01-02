package main

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/sjawhar/legion/tools/incremental/gotests/flags"
)

// places are the files and directories that the names mean which the processes of a program asked for.
type places struct {
	p *plugin
	b *binary
	// temp is the directory for temporary files that the processes had for themselves. What is there is their own doing.
	temp string
	// named are the names that they asked for, in the order in which they did.
	named []named
	// links are those that the processes made, with all to which each one led.
	links map[string][]string

	// itself says that a process opened its own program or looked at it, lost why nobody knows what they asked for, and unsure what nobody knows of
	// what they found (unsure.go).
	itself bool
	lost   string
	unsure *unsure
	seen   map[question]bool
	asked  []any
	// absent are the names at whose first look a process found nothing, and made those of them that it made itself. fitted says where it asked which
	// names fit a pattern.
	absent, made map[string]bool
	fitted       []fitted
	// found are the names at which it found what it had not made, and again those that it made and took away, and found all the same.
	found, again map[string]bool
}

// fitted are the names in the directory at that did fit a pattern when a process asked that.
type fitted struct {
	at, pattern string
	names       []string
}

// ownProgram is another name for the program of a process.
var ownProgram = regexp.MustCompile(`^/proc/(self|thread-self|\d+)/exe$`)

// ofProcess says whether a place below /proc is about one process, and only about that one. What stands in net is of all that share a network.
func ofProcess(name string) bool {
	parts := strings.Split(strings.TrimPrefix(name, "/proc/"), "/")
	if _, err := strconv.Atoi(parts[0]); err != nil && parts[0] != "self" && parts[0] != "thread-self" {
		return false
	}
	if parts = parts[1:]; len(parts) > 1 && parts[0] == "task" {
		parts = parts[2:]
	}
	return len(parts) == 0 || parts[0] != "net"
}

// system takes a place where the system tells of itself, and says whether this is one. A setting counts by what it says. The engine cannot ask for
// it, because it knows a file by its size and its times, and there they say nothing. What is other each time, such as the table of connections, is
// not known: what the process saw there is gone by the time anybody asks. asked is the name by which the process knew it.
func (s *places) system(verb, name, asked string) bool {
	switch {
	case verb == "open" && eachTime.MatchString(name):
		s.not("it read what says something else each time: " + asked)
	case strings.HasPrefix(name, "/proc/sys/") || name == "/sys" || strings.HasPrefix(name, "/sys/"):
		s.know(own(kindSystem, name))
	case name != "/proc" && !strings.HasPrefix(name, "/proc/"):
		return false
	case ofProcess(name):
	case verb == "open" && !compares.MatchString(name):
		s.not("it read what says something else each time: " + asked)
	default:
		s.know(own(kindSystem, name))
	}
	return true
}

// saysNow is what the system says at a place of its own. Only settings are read: some other files there wait until there is something to say.
func saysNow(name string) any {
	info, err := os.Stat(name)
	if err != nil {
		return why(err)
	}
	switch {
	case !info.IsDir() && !info.Mode().IsRegular() || eachTime.MatchString(name),
		!compares.MatchString(name) && !strings.HasPrefix(name, "/proc/sys/") && name != "/sys" && !strings.HasPrefix(name, "/sys/"):
		return info.Mode().String()
	case info.IsDir():
		entries, err := os.ReadDir(name)
		if err != nil {
			return why(err)
		}
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		return "a directory with " + strings.Join(names, ", ")
	}
	f, err := os.Open(name)
	if err != nil {
		return info.Mode().String() + ": " + why(err)
	}
	defer f.Close()
	text, err := io.ReadAll(io.LimitReader(f, 1<<20))
	if err != nil {
		return info.Mode().String() + ": " + why(err)
	}
	if name == "/proc/cpuinfo" {
		// The speed of a processor is another one each time.
		text = speed.ReplaceAll(text, nil)
	}
	return fmt.Sprintf("%s: %x", info.Mode(), sha256.Sum256(text))
}

var speed = regexp.MustCompile(`(?m)^cpu MHz.*$`)

// named is a name that a process asked for, as a whole. It is more than one where the name does not begin at the root and begins with
// something that the process opened before it went to another directory: what an open directory says of its files has the name of then.
type named struct {
	verb string
	all  []string
	// times and numbers say that somebody took the time of this file, or all that the system says of it.
	times, numbers bool
}

// taken says of which files a process took the time, or all numbers. It knows the last part of a file's name from what package os says of the file.
type taken struct {
	// of holds these last parts, each with true once one of the names that the process asked for has it.
	of map[string]bool
	// any says that nobody knows of which files.
	any bool
}

// lastOf gives the names by which package os can know a file that somebody asked for by this one.
func lastOf(name string) []string {
	return []string{filepath.Base(name), filepath.Base(filepath.Clean(name))}
}

// takes finds out what the processes took with this verb. Where a last part is one that the program itself gave to an open file, or where no name that
// they asked for has it, it can be of any file.
func takes(all []flags.Ask, verb string) taken {
	t := taken{of: map[string]bool{}}
	for _, one := range all {
		if one.Verb == verb {
			t.any = t.any || one.Name == flags.AnyFile
			t.of[filepath.Base(one.Name)] = false
		}
	}
	if len(t.of) == 0 {
		return t
	}
	for _, one := range all {
		name := one.Name
		switch one.Verb {
		case "getenv", "times", "numbers", "hides", "fits", "found", "again":
			continue
		case "given":
			if _, is := t.of[filepath.Base(name)]; is {
				t.any = true
			}
			continue
		case "link":
			name, _ = one.Linked()
		}
		for _, last := range lastOf(name) {
			if _, is := t.of[last]; is {
				t.of[last] = true
			}
		}
	}
	for _, asked := range t.of {
		t.any = t.any || !asked
	}
	return t
}

// from says whether it was taken of a file that a process asked for by this name.
func (t taken) from(name string) bool {
	return t.any || slices.ContainsFunc(lastOf(name), func(last string) bool { _, is := t.of[last]; return is })
}

// places reads where the processes went, what they asked for there, and what links they made.
func (p *plugin) places(all []flags.Ask, b *binary, temp string) *places {
	s := &places{p: p, b: b, temp: temp, links: map[string][]string{}, seen: map[question]bool{}, absent: map[string]bool{}, made: map[string]bool{},
		found: map[string]bool{}, again: map[string]bool{}}
	// Of each whole name: how many lines named it, and by which process and name the first of them.
	type look struct {
		by   int
		name string
	}
	looks, first := map[string]int{}, map[string]look{}
	times, numbers := takes(all, "times"), takes(all, "numbers")
	now := map[int]string{0: b.dir}
	type opened struct{ at, name string }
	open := map[int][]opened{}
	for _, one := range all {
		name, to := one.Name, ""
		switch one.Verb {
		case "getenv", "times", "numbers", "given":
			continue
		case "link":
			name, to = one.Linked()
		case "fits":
			name, _, _ = one.Fitted()
		}
		at := now[one.By]
		whole := []string{name}
		if !filepath.IsAbs(name) {
			whole[0] = at + "/" + name
			for _, before := range open[one.By] {
				if before.at != at && (name == before.name || strings.HasPrefix(name, before.name+"/")) {
					whole = append(whole, before.at+"/"+name)
				}
			}
			if before := (opened{at, name}); one.Verb == "open" && !slices.Contains(open[one.By], before) {
				open[one.By] = append(open[one.By], before)
			}
		}
		if is, _, _ := straight(whole[0], nil); one.Verb == "absent" || one.Verb == "made" {
			// What the first look of a process found counts where its line is the only one of the name before this one. What it makes there from then
			// on is its own doing, with all below it. By two dots behind a name that is not there it finds nothing, whatever stands at the whole name.
			dots := slices.Contains(strings.Split(whole[0], "/"), "..")
			if one.Verb == "absent" && looks[is] == 1 && first[is] == (look{one.By, name}) && !dots {
				s.absent[is] = true
			}
			s.made[is] = s.made[is] || one.Verb == "made" && s.absent[is]
			continue
		}
		if one.Verb == "found" || one.Verb == "again" {
			is, _, _ := straight(whole[0], nil)
			s.found[is], s.again[is] = s.found[is] || one.Verb == "found", s.again[is] || one.Verb == "again"
			continue
		}
		if one.Verb == "fits" {
			_, pattern, names := one.Fitted()
			for _, dir := range whole {
				s.fitted = append(s.fitted, fitted{dir, pattern, names})
			}
			continue
		}
		for _, one := range whole {
			one, _, _ = straight(one, nil)
			if looks[one]++; looks[one] == 1 {
				first[one] = look{by: -1}
			}
		}
		if is, _, _ := straight(whole[0], nil); looks[is] == 1 {
			first[is] = look{one.By, name}
		}
		switch one.Verb {
		case "begins", "chdir":
			now[one.By], _, _ = straight(whole[0], nil)
			if one.Verb == "begins" {
				continue
			}
		case "hides":
			if at, _, _ := straight(whole[0], nil); at == b.file || ownProgram.MatchString(at) {
				s.not("it started its own program with variables that do not tell it where to say what it uses")
			}
			continue
		case "link":
			for _, name := range whole {
				name, _, _ = straight(name, nil)
				leads := to
				if !filepath.IsAbs(to) {
					leads = filepath.Dir(name) + "/" + to
				}
				if !slices.Contains(s.links[name], leads) {
					s.links[name] = append(s.links[name], leads)
				}
			}
		}
		s.named = append(s.named, named{one.Verb, whole, times.from(name) || numbers.from(name), numbers.from(name)})
	}
	return s
}

// questions are those that what the processes asked of the file system and of their variables comes to.
func (s *places) questions(all []flags.Ask) []any {
	for _, one := range all {
		if one.Verb != "getenv" {
			continue
		}
		switch one.Name {
		case "PWD":
			s.ask(question{kind: "place"})
			continue
		case flags.DirVariable:
			continue
		case "GOROOT":
			// Where it is not set, a program knows the directory of the Go that built it.
			s.know(own(kindGo, ""))
		}
		if !s.leftOut(one.Name) {
			s.ask(question{kind: "variable", of: one.Name})
		}
	}
	for _, one := range s.named {
		for _, name := range one.all {
			s.place(one, name)
		}
	}
	for _, one := range s.fitted {
		s.fits(one)
	}
	return s.asked
}

// fits asks which names in a directory fit a pattern. The answer that the process got counts, but for the names that it had made there itself.
func (s *places) fits(one fitted) {
	for _, is := range s.meanings(one.at) {
		at := is.at
		if s.own(at) || s.made[at] || s.system("open", at, at) || s.leftOut(at) {
			continue
		}
		names := slices.DeleteFunc(slices.Clone(one.names), func(name string) bool { return s.made[filepath.Join(at, name)] })
		q, says := own(kindFits, within(s.p.root, at)+"/"+one.pattern), saysFit(names)
		if filepath.IsAbs(q.name) && slices.ContainsFunc(names, func(name string) bool {
			_, err := os.Lstat(filepath.Join(at, name))
			return err != nil || s.p.cameSince(filepath.Join(at, name))
		}) {
			// Somebody made such a name beside it. Whether anybody does the next time is not known.
			s.not("what it looked at outside of the project changed while the run went on: "+q.name, place{kindFits, q.name})
			continue
		}
		// A process can ask it twice and get two answers.
		if twice := (question{q.kind, q.of, q.name + "\x00" + says}); !s.seen[twice] {
			s.seen[twice] = true
			s.asked = append(s.asked, fact{q, says})
		}
	}
}

// fitNow says which names fit a pattern today. of is the directory with the pattern behind it, as filepath.Glob has them.
func (p *plugin) fitNow(of string) any {
	dir, pattern := filepath.Split(of)
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(p.root, dir)
	}
	f, err := os.Open(dir)
	if err != nil {
		return saysFit(nil)
	}
	defer f.Close()
	// As there, an error is no answer, and what was read before it counts.
	all, _ := f.Readdirnames(-1)
	return saysFit(slices.DeleteFunc(all, func(name string) bool {
		is, err := filepath.Match(pattern, name)
		return err != nil || !is
	}))
}

func saysFit(names []string) string {
	slices.Sort(names)
	return fmt.Sprintf("%d fit: %q", len(names), names)
}

func (s *places) ask(q question) {
	if !s.seen[q] {
		s.seen[q] = true
		s.asked = append(s.asked, q)
	}
}

// know adds a question of the plug-in's own, with its answer.
func (s *places) know(q question) {
	if !s.seen[q] {
		s.seen[q] = true
		s.asked = append(s.asked, fact{q, s.p.stands(q.of, q.name)})
	}
}

// own says whether a place belongs to the process, or is a device. What stands in /dev/shm are files that anybody can have left there.
func (s *places) own(name string) bool {
	below := func(dir string) bool { return name == dir || strings.HasPrefix(name, dir+"/") }
	return name == s.b.file || below(s.temp) || below("/dev") && !below("/dev/shm")
}

// leftOut says whether the project said of a name that it only says where something is. A record without the name holds only as long as it
// still says so.
func (s *places) leftOut(name string) bool {
	if !slices.Contains(s.p.where, name) {
		return false
	}
	if q := own(kindWhere, name); !s.seen[q] {
		s.know(q)
		s.p.mu.Lock()
		s.p.left[name]++
		s.p.mu.Unlock()
	}
	return true
}

// meant is a name without links in it, and by are the links on the way there.
type meant struct {
	at string
	by []string
}

// meanings are the names that one can mean, without those below a directory that the process made itself: what lies there is its own doing. Each name
// that goes by a link which a process made means another one as well, also where the link is its own. Links that lead in a circle go on without end.
func (s *places) meanings(name string) (found []meant) {
	all := []string{name}
	for i := 0; i < len(all); i++ {
		if len(all) > 1000 {
			s.lost = fmt.Sprintf("it made links that lead from %q to more names than anybody looks at", name)
			return nil
		}
		at, by, others := straight(all[i], s.links)
		for link := at; link != "/"; link = filepath.Dir(link) {
			for _, to := range s.links[link] {
				others = append(others, to+strings.TrimPrefix(at, link))
			}
		}
		for _, other := range others {
			if !slices.Contains(all, other) {
				all = append(all, other)
			}
		}
		if !s.below(at) {
			found = append(found, meant{at, by})
		}
	}
	return found
}

// place asks for all that a whole name of one can mean.
func (s *places) place(one named, name string) {
	verb := one.verb
	for _, is := range s.meanings(name) {
		at := is.at
		for _, one := range is.by {
			if s.own(one) || s.system("readlink", one, one) {
				continue
			}
			s.standing(one)
			if of := within(s.p.root, one); filepath.IsAbs(of) {
				s.ask(question{kind: "file", of: of})
			}
		}
		if at == s.b.file || verb != "readlink" && ownProgram.MatchString(at) {
			s.itself = true
		}
		if s.own(at) || s.leftOut(at) || s.system(verb, at, name) {
			continue
		}
		s.standing(at)
		of := within(s.p.root, at)
		q := question{kind: aFile, of: of}
		info, err := os.Stat(at)
		isDir := err == nil && info.IsDir()
		if verb == "lists" && isDir {
			q.kind = aDir
		}
		_, there := os.Lstat(at)
		switch {
		case s.again[at] || s.found[at] && !s.made[at] && (s.absent[at] || errors.Is(there, fs.ErrNotExist)):
			// Somebody beside it put that there, or it took away itself what it had found. The next time it finds something else. Of a file of the
			// project that is known, so it runs again until it finds what stays.
			if reason := "it found what it had not made itself and what was not there all the time: " + at; filepath.IsAbs(of) {
				s.not(reason, place{q.kind, at})
			} else {
				s.lost = reason
			}
		case s.absent[at]:
			// The first look of the process found nothing there, and that is the answer that the run got.
			s.got(q, false)
		case filepath.IsAbs(of) && (q.kind == aDir || !isDir) && s.p.cameSince(at):
			s.not("what it looked at outside of the project changed while the run went on: "+at, place{q.kind, at})
		case errors.Is(there, syscall.ENAMETOOLONG) && !filepath.IsAbs(of):
			// No file has a name that long, and the system says so each time: what stands at the place says that (standing).
		default:
			s.ask(q)
		}
		if !filepath.IsAbs(of) && one.times {
			s.know(own(kindTimes, of))
		}
		if !filepath.IsAbs(of) && one.numbers {
			s.know(own(kindNumbers, of))
		}
	}
}

// got adds a question with the answer that the run got.
func (s *places) got(q question, answer any) {
	if !s.seen[q] {
		s.seen[q] = true
		s.asked = append(s.asked, fact{q, answer})
	}
}

// below says whether a name lies below a directory that a process made where nothing was.
func (s *places) below(name string) bool {
	for dir := filepath.Dir(name); dir != "/" && dir != "."; dir = filepath.Dir(dir) {
		if s.made[dir] {
			return true
		}
	}
	return false
}

// standing asks what stands at a place and at each one above it within the project, with its rights and with where it leads. For a place
// outside of the project it asks only for a link, as the rights and the names there are those of the machine.
func (s *places) standing(name string) {
	of := within(s.p.root, name)
	if filepath.IsAbs(of) {
		if info, err := os.Lstat(name); err == nil && info.Mode()&fs.ModeSymlink != 0 {
			s.ask(question{kind: "link", of: of})
		}
		return
	}
	for ; ; of = filepath.Dir(of) {
		s.know(own(kindStands, of))
		if of == "." {
			return
		}
	}
}

// stands answers the plug-in's own questions about a place in the project.
func (p *plugin) stands(kind, of string) any {
	switch {
	case kind == kindWhere && slices.Contains(p.where, of):
		return "left out"
	case kind == kindWhere:
		return false
	case kind == kindGo:
		return p.goRoot()
	case kind == kindSystem:
		return saysNow(of)
	case kind == kindFits:
		return p.fitNow(of)
	}
	name := filepath.Join(p.root, of)
	if kind == kindStands {
		info, err := os.Lstat(name)
		if err != nil {
			return why(err)
		}
		says := info.Mode().String()
		if info.Mode()&fs.ModeSymlink == 0 {
			return says
		}
		to, err := os.Readlink(name)
		if err != nil {
			return why(err)
		}
		there, err := os.Stat(name)
		if err != nil {
			return says + " to " + to + ": " + why(err)
		}
		return says + " to " + to + ": " + there.Mode().String()
	}
	var says []string
	// A program can look at a link, and at what it leads to.
	for _, look := range []func(string) (fs.FileInfo, error){os.Lstat, os.Stat} {
		info, err := look(name)
		if err != nil {
			says = append(says, why(err))
			continue
		}
		is, ok := info.Sys().(*syscall.Stat_t)
		switch {
		case kind == kindTimes:
			says = append(says, info.ModTime().UTC().String())
		case !ok:
			return false
		default:
			says = append(says, fmt.Sprint(is.Dev, is.Ino, is.Nlink, is.Uid, is.Gid, is.Size, is.Ctim))
		}
	}
	return strings.Join(says, ", ")
}

// why is the reason for an error without the name of the file, which the question holds.
func why(err error) string {
	if e := (syscall.Errno)(0); errors.As(err, &e) {
		return e.Error()
	}
	return err.Error()
}

// sayLeftOut says what the processes of this run used that the project lets nobody count, so that nobody has to remember it.
func (p *plugin) sayLeftOut() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, name := range slices.Sorted(maps.Keys(p.left)) {
		fmt.Fprintf(os.Stderr, "gotests: -where leaves out %s, which %d of the processes that ran asked for\n", name, p.left[name])
	}
}
