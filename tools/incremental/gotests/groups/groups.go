// Package groups decides which small processes of a Go test program have to run again. Neighbouring tests share a process. Its record
// is what the process ran, as the program's own functions said it (package flags), and it holds for all of its tests together.
//
// A process is left out only where a run of it was recorded, where the program is built the same way and starts the same way, and
// where everything that ran is the code it was. What the analysis of the source says is used for two things: to tell what a
// declaration is made of, and in which order the start-up code of one package runs. It never says that something did not run. Which
// packages have start-up code, and in which order they start, the built program says (Started).
package groups

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"hash/fnv"
	"maps"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/legion/tools/incremental/gotests/compiled"
	"github.com/sjawhar/legion/tools/incremental/gotests/flags"
	"github.com/sjawhar/legion/tools/incremental/gotests/testkeys/analysis"
)

// Rule is what may differ between two readings of one record.
type Rule struct {
	// StartByUse lets a start-up variable whose first value does nothing else count only for a process in which something
	// that ran uses it. Without it every start-up variable counts for every process.
	StartByUse bool
}

// Program is what a decision needs to know of a test program.
type Program struct {
	// Unknown says why nothing about the program can be trusted.
	Unknown string
	// Build covers the toolchain, its settings and the version of each module.
	Build string
	// Start covers what runs before the first test, in its order, and StartByUse the same without the variables that only
	// their users can see. Of such a variable it has the place alone, where its value can depend on what ran before it. Both have
	// the place alone of a variable whose first value the compiler makes at the start without running code of ours, such as a map
	// literal: only its users see what it holds, but code that gets to it before has found it empty.
	Start, StartByUse string
	// Code says of each declaration what it is to a process that ran it.
	Code map[string]string
	// Places says of each declaration where it stands, and Numbers which number the compiler gives to the functions in it that have no name.
	// Both count only for a process that was told of them.
	Places, Numbers map[string]string
	// Tests are the functions that run for the name of a test. More than one package of a program can have a test of one name.
	Tests map[string][]string
	// at are the declarations in each file by the names that a process can be told of it, own the directories of the project's own packages, by
	// both names as well, and begins the declarations that run before the first test.
	at     map[string][]span
	own    map[string]bool
	begins []string
}

// span is what a declaration takes of a file.
type span struct {
	from, to int
	id       string
}

// Record is what one process ran.
type Record struct {
	Tests      map[string][]string `json:"tests"`
	Build      string              `json:"build"`
	Start      string              `json:"start"`
	StartByUse string              `json:"start_by_use"`
	Ran        map[string]string   `json:"ran"`
	// Places and Numbers are those that the process was told.
	Places  map[string]string `json:"places,omitempty"`
	Numbers map[string]string `json:"numbers,omitempty"`
}

// Of makes a Program of the analysis of its source, of the packages that start in the built one, in their order (Started), and of what the
// compiler decided in each line.
func Of(b *analysis.Binary, started []string, decided []flags.Decision) (*Program, error) {
	p := &Program{Unknown: b.Unknown, Build: b.Build, Code: make(map[string]string, len(b.Uses)), Tests: map[string][]string{}}
	p.stand(b)
	runs, at := map[string]bool{}, make(map[string]int32, len(b.Uses))
	for i, u := range b.Uses {
		p.Code[u.ID], at[u.ID] = u.Code, int32(i)
		if u.Runs {
			runs[u.ID] = true
		}
	}
	p.decide(decided)
	packages := []string{b.Path, b.Path + "_test"}
	for _, test := range b.Tests {
		for _, path := range packages {
			if _, ok := p.Code[path+"."+test]; ok {
				p.Tests[test] = append(p.Tests[test], path+"."+test)
			}
		}
		if len(p.Tests[test]) == 0 {
			return nil, fmt.Errorf("no declaration holds the test %s of %s", test, b.Path)
		}
	}
	own := map[string][]string{}
	for _, s := range b.Starts {
		if s.Own {
			path, _, _ := strings.Cut(s.ID, " ")
			own[path] = s.Decls
		}
	}
	// A package from outside is in the order by its name alone: what it runs is fixed by its version, which Build covers.
	every, used := []string{"go-start/v2"}, []string{"go-start-by-use/v3"}
	before := reach{b.Uses, map[int32]bool{}}
	for _, path := range started {
		decls, isOwn := own[path]
		every, used = append(every, path), append(used, path)
		if !isOwn {
			continue
		}
		if !slices.ContainsFunc(decls, func(id string) bool { return b.Uses[at[id]].Starts }) && p.Unknown == "" {
			p.Unknown = "the built program runs start-up code of " + path + ", and its source seems to have none"
		}
		p.begins = append(p.begins, decls...)
		for _, id := range decls {
			if !runs[id] {
				if b.Uses[at[id]].Starts {
					every, used = append(every, id), append(used, id)
				}
				continue
			}
			delete(runs, id)
			every = append(every, id, p.Code[id])
			switch u := b.Uses[at[id]]; {
			case !u.Quiet:
				used = append(used, id, p.Code[id])
				before.add(at[id])
			case u.Reads || before.seen[at[id]]:
				used = append(used, id)
			}
		}
	}
	// The compiler left these out, since it knows what they come to. So nothing can come between them.
	for _, id := range slices.Sorted(maps.Keys(runs)) {
		every = append(every, id, p.Code[id])
		if !b.Uses[at[id]].Quiet {
			used = append(used, id, p.Code[id])
		}
	}
	for _, path := range packages {
		if code, ok := p.Code[path+".TestMain"]; ok {
			every, used = append(every, path+".TestMain", code), append(used, path+".TestMain", code)
		}
	}
	p.Start, p.StartByUse = hash(every), hash(used)
	return p, nil
}

// decide makes what the compiler decided in a declaration a part of its code. It builds generic functions of other modules into the package that
// uses them, and says there what it decides in their files. That follows from their version and from the types and functions that they get, which
// count already.
func (p *Program) decide(all []flags.Decision) {
	said := map[string][]string{}
	var nowhere []string
	for _, one := range all {
		if p.at[one.File] == nil && p.at[one.Named] == nil && !p.own[filepath.Dir(one.File)] && !p.own[path.Dir(one.Named)] {
			continue
		}
		found := false
		at, ok := p.at[one.File]
		if !ok {
			at = p.at[one.Named]
		}
		for _, s := range at {
			if s.from > one.Line {
				break
			}
			if one.Line <= s.to {
				said[s.id] = append(said[s.id], one.Text)
				found = true
			}
		}
		if !found {
			nowhere = append(nowhere, one.Text)
		}
	}
	if len(said) == 0 && len(all) > 0 {
		// The compiler names the files in a way that nobody here knows.
		for _, one := range all {
			nowhere = append(nowhere, one.Text)
		}
	}
	for id, texts := range said {
		p.Code[id] = hash(append([]string{"decided", p.Code[id]}, texts...))
	}
	if len(nowhere) > 0 {
		p.Build = hash(append([]string{"decided", p.Build}, nowhere...))
	}
}

// Home gives the declarations of ours that can hold a function of the compiler: those in which it begins, and after which it is named. Two variables in
// one line can both hold a function without a name.
func (p *Program) Home(f *compiled.Function) (ids []string) {
	name := bare(f.Name)
	for _, file := range slices.Compact(slices.Clone(f.Files)) {
		for _, s := range p.at[file] {
			if s.from > f.Line {
				break
			}
			if f.Line <= s.to && !slices.Contains(ids, s.id) && named(name, s.id) {
				ids = append(ids, s.id)
			}
		}
	}
	return ids
}

// bare is the compiler's name of a function without the types that a generic one got, and without what tells a method of a pointer from others.
func bare(name string) string {
	var b strings.Builder
	depth := 0
	for _, c := range name {
		switch {
		case c == '[':
			depth++
		case c == ']':
			depth--
		case depth == 0 && !strings.ContainsRune("(*)", c):
			b.WriteRune(c)
		}
	}
	return strings.ReplaceAll(b.String(), "%2e", ".")
}

// named says whether a function with the name is a declaration, or is in it. An init function and a variable without a name have a name here that the
// compiler does not know, and a function in the first value of a variable is not named after that.
func named(name, id string) bool {
	if strings.Contains(id, "#") {
		return true
	}
	id = bare(id)
	rest, is := strings.CutPrefix(name, id)
	return is && (rest == "" || rest[0] == '.' || rest[0] == '-') || compiled.Numbered(name)
}

// reach holds what start-up code can have used so far. Go gives a variable its value before the code that names it runs, and not before
// code that gets to it through an interface: that finds the variable without its value, or writes it, and its value comes after.
type reach struct {
	uses []analysis.Use
	seen map[int32]bool
}

func (r reach) add(i int32) {
	if r.seen[i] {
		return
	}
	r.seen[i] = true
	for todo := []int32{i}; len(todo) > 0; {
		last := len(todo) - 1
		next := r.uses[todo[last]].Refs
		todo = todo[:last]
		for _, j := range next {
			if !r.seen[j] {
				r.seen[j] = true
				todo = append(todo, j)
			}
		}
	}
}

// stand finds where each declaration stands. A program knows a file by its path, or, built with -trimpath, by the path of its package.
func (p *Program) stand(b *analysis.Binary) {
	p.Places, p.Numbers, p.at, p.own = make(map[string]string, len(b.Uses)), map[string]string{}, map[string][]span{}, map[string]bool{}
	dirs := map[string]string{}
	for _, one := range b.Packages {
		if one.Own {
			dirs[one.Path] = one.Dir
			p.own[one.Dir], p.own[strings.TrimSuffix(one.Path, "_test")] = true, true
		}
	}
	names := map[string][]string{}
	for _, u := range b.Uses {
		if u.Place == nil {
			continue
		}
		p.Places[u.ID] = u.Place.Key()
		if u.Place.Number > 0 {
			p.Numbers[u.ID] = strconv.Itoa(u.Place.Number)
		}
		if names[u.Place.File] == nil {
			names[u.Place.File] = namesOf(u.Place.File, dirs)
		}
		for _, name := range names[u.Place.File] {
			p.at[name] = append(p.at[name], span{u.Place.From, u.Place.To, u.ID})
		}
	}
	for _, all := range p.at {
		slices.SortFunc(all, func(x, y span) int { return cmp.Or(x.from-y.from, x.to-y.to, strings.Compare(x.id, y.id)) })
	}
}

// namesOf gives the names of a file of our own, which the analysis names by the path of its package. A //line directive can name one with its
// whole path, or one in a directory below.
func namesOf(file string, dirs map[string]string) []string {
	if path.IsAbs(file) {
		return []string{file}
	}
	for at := path.Dir(file); at != "." && at != "/"; at = path.Dir(at) {
		if dir, ok := dirs[at]; ok {
			rest := strings.TrimPrefix(file, at)
			// The package of the tests from outside stands in the directory of the one that they test.
			return []string{file, strings.TrimSuffix(at, "_test") + rest, dir + rest}
		}
	}
	return []string{file}
}

// hear notes of which declarations the process was told. What it was told of other modules is fixed by their versions.
func (p *Program) hear(r *Record, said *flags.Said) {
	place := func(id string) {
		if at, ok := p.Places[id]; ok {
			r.Places[id] = at
		}
	}
	anything := said.Anything != ""
	for _, at := range said.Told {
		all, own := p.at[at.File]
		if !own {
			continue
		}
		found := false
		for _, one := range all {
			if one.from > at.Line {
				break
			}
			if one.to < at.Line {
				continue
			}
			found = true
			if at.Name {
				r.Numbers[one.id] = p.Numbers[one.id]
			} else {
				place(one.id)
			}
		}
		anything = anything || !found
	}
	if anything {
		for id := range r.Ran {
			place(id)
		}
		for _, id := range p.begins {
			place(id)
		}
	}
}

// Record makes the record of a process that ran these tests, and of what it says that it ran and was told. rests are the
// records of processes that made something which this one used, such as a database that it copied: what they ran counts here too.
func (p *Program) Record(tests []string, said *flags.Said, rests ...*Record) (*Record, error) {
	if p.Unknown != "" {
		return nil, fmt.Errorf("a run of this program gives no record: %s", p.Unknown)
	}
	r := &Record{Tests: map[string][]string{}, Build: p.Build, Start: p.Start, StartByUse: p.StartByUse, Ran: map[string]string{},
		Places: map[string]string{}, Numbers: map[string]string{}}
	for _, other := range rests {
		if other.Build != r.Build || other.Start != r.Start {
			return nil, fmt.Errorf("the record that this one rests on is of another program")
		}
		maps.Copy(r.Ran, other.Ran)
		maps.Copy(r.Places, other.Places)
		maps.Copy(r.Numbers, other.Numbers)
	}
	for _, id := range said.Ran {
		code, ok := p.Code[id]
		if !ok {
			return nil, fmt.Errorf("%s ran, and the analysis of the program does not know it", id)
		}
		r.Ran[id] = code
	}
	p.hear(r, said)
	for _, test := range tests {
		roots := p.Tests[test]
		if len(roots) == 0 {
			return nil, fmt.Errorf("the program has no test %s", test)
		}
		r.Tests[test] = roots
		for _, id := range roots {
			if _, ok := r.Ran[id]; !ok {
				return nil, fmt.Errorf("the process does not say that it ran %s, so what it says cannot be all of what it ran", id)
			}
		}
	}
	return r, nil
}

// Holds says whether the recorded process need not run again for the program as it is now, and if it has to, why.
func (r *Record) Holds(now *Program, rule Rule) (bool, string) {
	switch {
	case now.Unknown != "":
		return false, "nothing is known of the program: " + now.Unknown
	case r.Build != now.Build:
		return false, "the program is built in another way"
	case !rule.StartByUse && r.Start != now.Start, r.StartByUse != now.StartByUse:
		return false, "what runs before the first test is another code"
	}
	for _, test := range slices.Sorted(maps.Keys(r.Tests)) {
		if !slices.Equal(r.Tests[test], now.Tests[test]) {
			return false, "the program runs other functions for " + test
		}
	}
	for _, id := range slices.Sorted(maps.Keys(r.Ran)) {
		if code, ok := now.Code[id]; !ok {
			return false, id + " ran, and it is gone"
		} else if code != r.Ran[id] {
			return false, id + " ran, and it is another code"
		}
	}
	for _, id := range slices.Sorted(maps.Keys(r.Places)) {
		if now.Places[id] != r.Places[id] {
			return false, "the process was told where " + id + " stands, and it stands elsewhere"
		}
	}
	for _, id := range slices.Sorted(maps.Keys(r.Numbers)) {
		if now.Numbers[id] != r.Numbers[id] {
			return false, "the process was told the name of a function in " + id + ", and it has another one"
		}
	}
	return true, ""
}

func hash(parts []string) string {
	h := sha256.New()
	for _, part := range parts {
		fmt.Fprintf(h, "%d:%s", len(part), part)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// Cut puts neighbouring tests into groups of about size. tests are in the order of the source.
//
// A group begins at each test whose name has a hash that size divides, so nobody has to remember the groups of before. A test that
// comes, goes or gets another name changes its own group, and the groups after it up to the next such name, where the count of
// 2*size had to part a long stretch without one.
func Cut(tests []string, size int) (out [][]string) {
	from := 0
	for i, test := range tests {
		h := fnv.New32a()
		_, _ = h.Write([]byte(test))
		if i > from && (h.Sum32()%uint32(size) == 0 || i-from == 2*size) {
			out, from = append(out, tests[from:i]), i
		}
	}
	if from < len(tests) {
		out = append(out, tests[from:])
	}
	return out
}

// InOrder puts tests into the order of the source.
func InOrder(b *analysis.Binary, tests []string) []string {
	type place struct {
		file string
		line int
	}
	at := map[string]place{}
	for _, u := range b.Uses {
		if u.Place != nil {
			at[u.ID] = place{u.Place.File, u.Place.From}
		}
	}
	of := func(test string) place {
		if p, ok := at[b.Path+"."+test]; ok {
			return p
		}
		return at[b.Path+"_test."+test]
	}
	return slices.SortedFunc(slices.Values(tests), func(x, y string) int {
		a, b := of(x), of(y)
		if c := strings.Compare(a.file, b.file); c != 0 {
			return c
		}
		if a.line != b.line {
			return a.line - b.line
		}
		return strings.Compare(x, y)
	})
}
