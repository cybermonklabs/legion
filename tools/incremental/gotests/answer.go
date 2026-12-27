package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/sjawhar/legion/tools/testkeys/analysis"
)

// The plug-in's own questions. Each but the last four names a test binary (analysis.Options.Name), which is
// also the asker of all its tests, and rests on the first.
//
//	binary   the analysis of the test binary; it rests on every file that the analysis read, and on every
//	         directory and variable that decides which those are
//	build    how the binary is built, and the version of each module in it
//	order    what fixes when each package's initialization runs
//	code     what one declaration is to a test that executed it (keys.Use); it names the declaration
//	packages the test binaries of the packages that the plug-in was given; it names their patterns
//	names    the names of the repository's files, which an include of C or assembly code could find
//	processors how many processors Go code uses here
const (
	kindBinary     = "binary"
	kindBuild      = "build"
	kindOrder      = "order"
	kindCode       = "code"
	kindPackages   = "packages"
	kindNames      = "names"
	kindProcessors = "processors"
)

// processors is what the Go runtime makes of the machine, its cgroup and GOMAXPROCS. It reads the cgroup's
// files with no word to the test logger, and they differ from one container to the next where this does not.
func processors() string { return fmt.Sprint(runtime.GOMAXPROCS(0), " of ", runtime.NumCPU()) }

// summary is what the plug-in wants back of the analysis of a binary: enough to list its tests, and to
// say whether one may be kept, with no new analysis.
type summary struct {
	Unknown string   `json:"unknown,omitempty"`
	Tests   []string `json:"tests"`
	Build   string   `json:"build"`
	Order   string   `json:"order"`
}

// answering is one request for answers.
type answering struct {
	*plugin
	ctx    context.Context
	asker  string
	values map[question]json.RawMessage
	code   map[string]string
}

func (p *plugin) answer(ctx context.Context, questions []question, asker *string, values []handed) error {
	a := answering{plugin: p, ctx: ctx, values: map[question]json.RawMessage{}}
	if asker != nil {
		a.asker = *asker
	}
	for _, v := range values {
		a.values[v.Question] = v.Value
	}
	answers := make([]any, len(questions))
	for i, q := range questions {
		var err error
		if answers[i], err = a.one(q); err != nil {
			return err
		}
	}
	return p.say.tell("answers", answers)
}

// unitName is "<test binary> <test>". The name of a binary holds no space.
func unitName(of, test string) string { return of + " " + test }

func first(questions ...question) any { return map[string][]question{"first": questions} }

func (a *answering) one(q question) (any, error) {
	switch {
	case q.kind == "units":
		return a.units()
	case q.kind == "asks":
		of, _, _ := strings.Cut(q.of, " ")
		return full{Value: knownBefore(of), Complete: true}, nil
	case q.kind == "may_keep":
		of, test, _ := strings.Cut(q.of, " ")
		s, need := a.summary(of)
		if need != nil {
			return need, nil
		}
		if s.Unknown != "" || !slices.Contains(s.Tests, test) {
			fmt.Fprintf(os.Stderr, "gotests: %s may not be kept: %s\n", q.of, s.Unknown)
			return nil, nil
		}
		return "yes", nil
	case q.kind != "own":
		return nil, nil
	}
	switch q.of {
	case kindPackages:
		paths, err := a.packages(a.patterns)
		return full{Value: paths}, err
	case kindProcessors:
		return processors(), nil
	case kindNames:
		names, err := analysis.RepositoryNames(a.ctx, a.root)
		if err != nil {
			return "no repository: " + err.Error(), nil
		}
		return names, nil
	case kindBinary:
		b, err := a.binary(a.ctx, q.name)
		if err != nil {
			return nil, err
		}
		rests, complete, err := a.restsOn(b)
		// The answer is not the digest of the value, which leaves the declarations out: every answer about
		// one of them rests on this one, and has to be asked again where any of them changed.
		return full{Answer: b.Digest(), Value: summaryOf(b), RestsOn: rests, Complete: complete}, err
	case kindBuild, kindOrder:
		s, need := a.summary(q.name)
		if need != nil {
			return need, nil
		}
		answer := s.Build
		if q.of == kindOrder {
			answer = s.Order
		}
		return full{Answer: answer, RestsOn: []question{own(kindBinary, q.name)}, Complete: true}, nil
	case kindCode:
		if a.asker == "" {
			return full{ByAsker: true}, nil
		}
		return a.declaration(q.name)
	}
	return nil, nil
}

// declaration answers for one declaration, false where the binary has none of that name.
func (a *answering) declaration(id string) (any, error) {
	if a.code == nil {
		b, err := a.binary(a.ctx, a.asker)
		if err != nil {
			return nil, err
		}
		a.code = make(map[string]string, len(b.Uses))
		for _, u := range b.Uses {
			a.code[u.ID] = u.Code
		}
	}
	answer := any(false)
	if code, ok := a.code[id]; ok {
		answer = code
	}
	return full{Answer: answer, RestsOn: []question{own(kindBinary, a.asker)}, Complete: true}, nil
}

func summaryOf(b *analysis.Binary) *summary {
	return &summary{Unknown: b.Unknown, Tests: b.Tests, Build: b.Build, Order: b.Order}
}

// summary gives what is known of a binary, or what the plug-in has to be handed first.
func (a *answering) summary(of string) (*summary, any) {
	a.mu.Lock()
	b := a.today[of]
	a.mu.Unlock()
	if b != nil {
		return summaryOf(b), nil
	}
	q := own(kindBinary, of)
	var s summary
	if value, ok := a.values[q]; !ok || json.Unmarshal(value, &s) != nil {
		return nil, first(q)
	}
	return &s, nil
}

// knownBefore is what is known to matter to a test of this package before it runs.
func knownBefore(of string) asks {
	return asks{
		Asks:     []question{own(kindBuild, of), own(kindOrder, of)},
		Complete: "what a test uses shows only as it runs",
	}
}

func (a *answering) units() (any, error) {
	list := own(kindPackages, a.flags.options("").Name(strings.Join(a.patterns, " ")))
	value, ok := a.values[list]
	if !ok {
		return first(list), nil
	}
	var paths []string
	if err := json.Unmarshal(value, &paths); err != nil {
		return nil, err
	}
	rests := []question{list}
	for _, of := range paths {
		rests = append(rests, own(kindBinary, of))
	}
	units := []unit{}
	for _, of := range paths {
		s, need := a.summary(of)
		if need != nil {
			return first(rests...), nil
		}
		for _, test := range s.Tests {
			units = append(units, unit{Unit: unitName(of, test), Asker: of})
		}
	}
	return full{Value: units, RestsOn: rests, Complete: true}, nil
}

func (a *answering) packages(patterns []string) ([]string, error) {
	args := append([]string{"list", "-f", "{{if or .TestGoFiles .XTestGoFiles}}{{.ImportPath}}{{end}}"}, a.flags.args()...)
	out, err := command(a.ctx, a.root, "go", append(args, patterns...)...)
	names := []string{}
	for _, one := range strings.Fields(out) {
		names = append(names, a.flags.options("").Name(one))
	}
	return names, err
}

// restsOn lists what the analysis of a binary looked at, and says why the list is not complete, where it is
// not. A file that a build constraint leaves out is on it, because an edit can bring it in, and so is
// the directory of each package, because a new file can. The files of the module cache and of the standard
// library are fixed by the sums of go.sum and by the version of Go.
func (a *answering) restsOn(b *analysis.Binary) (rests []question, complete any, err error) {
	seen := map[question]bool{}
	add := func(kind, name string) {
		if rel, err := filepath.Rel(a.root, name); err == nil && rel != ".." && !strings.HasPrefix(rel, "../") {
			name = rel
		}
		q := question{kind: kind, of: name}
		if !seen[q] {
			seen[q] = true
			rests = append(rests, q)
		}
	}
	complete = true
	modules := map[string]bool{a.root: true}
	for _, p := range b.Packages {
		if !p.Own {
			if len(p.CgoFiles) > 0 && !p.Std {
				complete = p.Path + " compiles C, and the headers that its compiler finds are not listed"
			}
			continue
		}
		modules[p.Root] = true
		add("dir", p.Dir)
		for _, file := range slices.Concat(p.GoFiles, p.Others) {
			add("file", file)
		}
		for _, name := range p.Ignored {
			add("file", filepath.Join(p.Dir, name))
		}
		for _, name := range p.Embeds {
			add("file", filepath.Join(p.Dir, filepath.FromSlash(name)))
			// A new file can match the pattern in any directory between the package's and this file's.
			for dir := path.Dir(name); dir != "."; dir = path.Dir(dir) {
				add("dir", filepath.Join(p.Dir, filepath.FromSlash(dir)))
			}
		}
	}
	for root := range modules {
		add("file", filepath.Join(root, "go.mod"))
		add("file", filepath.Join(root, "go.sum"))
		add("file", filepath.Join(root, "vendor", "modules.txt"))
	}
	// The go command looks for a workspace in each directory above the one it runs in.
	for dir := a.root; ; dir = filepath.Dir(dir) {
		add("file", filepath.Join(dir, "go.work"))
		add("file", filepath.Join(dir, "go.work.sum"))
		if dir == filepath.Dir(dir) {
			break
		}
	}
	env, err := command(a.ctx, a.root, "go", "env", "-json")
	if err != nil {
		return nil, nil, err
	}
	var settings map[string]string
	if err := json.Unmarshal([]byte(env), &settings); err != nil {
		return nil, nil, err
	}
	add("file", filepath.Join(settings["GOROOT"], "VERSION"))
	if file := settings["GOENV"]; file != "" && file != "off" {
		add("file", file)
	}
	if file := settings["GOWORK"]; file != "" && file != "off" {
		add("file", file)
	}
	names := make([]string, 0, len(settings))
	for name := range settings {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		rests = append(rests, question{kind: "variable", of: name})
	}
	slices.SortFunc(rests, func(x, y question) int { return strings.Compare(x.kind+" "+x.of, y.kind+" "+y.of) })
	return append(rests, question{kind: "program", of: "go"}, own(kindNames, "")), complete, nil
}
