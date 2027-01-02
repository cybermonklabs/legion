// Package steps says what Bazel would do to build and start a test target, as two digests. Bazel lists the steps itself (bazel aquery) and
// runs none of them.
//
// A build file can change without a change for a target, and most edits of code change a build file as well: a new file, a new
// import. So the code of the test program is left out here, which the analysis of its source covers (package testkeys), and of the steps that
// compile it only the way in which they do it counts. Everything else counts: what comes from outside, other programs that the test
// is started by, servers, tools, scripts, and how the test is started.
//
// What a program of this repository makes for the tests, such as a prepared database, counts by its content, so that an edit of that program which
// leaves it as it was starts nothing. Only Ask can tell, because somebody has to build it. Read takes what makes it.
//
// The files that the rule of the test program lists for its tests, and that nothing else uses, are a digest of their own, wherever they are in the
// repository. A process that says which files it opened rests on those, and one that does not rests on all of them. What a rule around that one
// adds is there to start the tests, and counts for each of them.
package steps

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// Answer is what a target rests on beside the code of its test program. Lines are what Steps is the digest of, for a person who asks why it is
// another one.
type Answer struct {
	Steps, Data string
	Lines       []string
	// Files are the files of the tests, and Code how many steps compile the code of the test program.
	Files []string
	Code  int
	// Starts are the arguments with which Bazel starts the test, among them those that choose its tests. Lists are those of the step that writes
	// the list of tests into the program, which name the package and its tags.
	Starts, Lists []string
	// Made are the files beside the tests that programs of this repository make, and Doubt says why the content of some of them is not known.
	Made  []Made
	Doubt string
	// Read are the files of the repository whose content Steps holds. An answer that is kept rests on them. Repos are the repositories outside
	// this one that steps come from or hold files of.
	Read, Repos []string
}

// Made is what one step makes for the tests. By is the digest of all that makes it, and line what stands for it in Lines.
type Made struct {
	Label, By string
	Files     []string
	line      string
	read      []string
	repos     []string
}

// Tree says where the files are that a list names, and which of them the tests own.
type Tree struct {
	// Root is the directory of the workspace, and Base Bazel's output base.
	Root, Base string
	// Runner matches files that only the program around the tests reads and that say nothing about them, such as how long each may take. They
	// count for no result. A test that opens such a file itself rests on it like on any other.
	Runner *regexp.Regexp
}

// action is one step. Rest holds each field that is not read here, so that one which Bazel gains counts.
type action struct {
	Target   uint64   `json:"targetId"`
	Key      string   `json:"actionKey"`
	Mnemonic string   `json:"mnemonic"`
	Args     []string `json:"arguments"`
	Inputs   []uint64 `json:"inputDepSetIds"`
	Outputs  []uint64 `json:"outputIds"`
	Primary  uint64   `json:"primaryOutputId"`
	Contents string   `json:"fileContents"`
	rest     string
	label    string
}

// list is what bazel aquery --output=jsonproto writes.
type list struct {
	Actions   []json.RawMessage `json:"actions"`
	Artifacts []struct {
		ID       uint64 `json:"id"`
		Fragment uint64 `json:"pathFragmentId"`
	} `json:"artifacts"`
	Sets []struct {
		ID     uint64   `json:"id"`
		Direct []uint64 `json:"directArtifactIds"`
		More   []uint64 `json:"transitiveDepSetIds"`
	} `json:"depSetOfFiles"`
	Targets []struct {
		ID    uint64 `json:"id"`
		Label string `json:"label"`
	} `json:"targets"`
	Fragments []struct {
		ID     uint64 `json:"id"`
		Label  string `json:"label"`
		Parent uint64 `json:"parentId"`
	} `json:"pathFragments"`
}

// Fields that name something by a number of this one list, or that are read above.
var numbered = []string{"targetId", "actionKey", "mnemonic", "arguments", "inputDepSetIds", "outputIds", "primaryOutputId", "fileContents", "configurationId"}

// structure are the steps that only put files together: their inputs and their name say all.
var structure = []string{"Middleman", "RunfilesTree", "SymlinkTree", "Symlink", "ExecutableSymlink", "RepoMappingManifest", "SourceSymlinkManifest", "TestRunner"}

// trees are the steps whose inputs are the files that a program finds beside it when it runs.
var trees = []string{"Middleman", "RunfilesTree", "SymlinkTree", "SourceSymlinkManifest", "TestRunner"}

// goSteps make Go code into a program.
var goSteps = []string{"GoCompilePkg", "GoCompilePkgExternal", "GoLink", "GoTestGenTest"}

// named are the arguments of Go's steps whose value is the name of a file, of a package or of a test: the source says the same. Every other
// argument says how the step works.
var named = []string{"-src", "-arc", "-embedsrc", "-embedroot", "-embedlookupdir", "-importpath", "-importmap", "-p", "-o", "-x", "-out", "-output", "-main", "-import", "-pkgname",
	"-recompile_internal_deps", "-facts", "-linkobj", "-lo", "-nogo", "-testfilter", "-imports", "-package_metadata", "-main_package_path", "-main_imports",
	"-main_module_metadata"}

// Bazel numbers the rules of one kind, so a rule that somebody adds gives those after it another number.
var counted = regexp.MustCompile(`\+_repo_rules\d*\+`)

type reader struct {
	tree    Tree
	actions []*action
	names   map[uint64]string
	sets    map[uint64]int
	list    *list
	makes   map[uint64]*action
	content map[string]string
	whole   map[*action]string
	ways    map[*action]string
	// readFiles are the files of the repository whose content the whole line of a step holds, and repos the repositories outside this one that
	// the step comes from or holds files of.
	readFiles map[*action][]string
	repos     map[*action][]string
}

// Read reads a list for the target of this label.
func Read(from io.Reader, label string, tree Tree) (*Answer, error) {
	all, err := ReadAll(from, []string{label}, tree)
	if err != nil {
		return nil, err
	}
	return all[label], nil
}

// ReadAll reads one list for the targets of these labels. A target that it can give no answer for is missing among the answers, and the error says
// of each such one why. Where the list itself can't be read, there is no answer at all.
func ReadAll(from io.Reader, labels []string, tree Tree) (map[string]*Answer, error) {
	r := &reader{tree: tree, names: map[uint64]string{}, sets: map[uint64]int{}, list: &list{}, makes: map[uint64]*action{}, content: map[string]string{}, whole: map[*action]string{}, ways: map[*action]string{}, readFiles: map[*action][]string{}, repos: map[*action][]string{}}
	if err := json.NewDecoder(from).Decode(r.list); err != nil {
		return nil, fmt.Errorf("bazel's list of steps: %w", err)
	}
	if err := r.index(); err != nil {
		return nil, err
	}
	starts := map[string][]*action{}
	for _, a := range r.actions {
		if a.Mnemonic == "TestRunner" {
			starts[a.label] = append(starts[a.label], a)
		}
	}
	all, missing := map[string]*Answer{}, []error(nil)
	for _, label := range labels {
		a, err := r.read(label, starts[label])
		if err != nil {
			missing = append(missing, err)
			continue
		}
		all[label] = a
	}
	return all, errors.Join(missing...)
}

// read gives the answer for the target of a label, which these steps start.
func (r *reader) read(label string, starts []*action) (*Answer, error) {
	if len(starts) > 1 {
		return nil, fmt.Errorf("bazel starts %s in more than one step, which this reader does not know", label)
	}
	if len(starts) == 0 {
		return nil, fmt.Errorf("bazel's list has no step that starts %s", label)
	}
	start, program := starts[0], (*action)(nil)
	// The test program is the one that is linked with a list of tests.
	around := r.reached(start, func(a *action) bool { return true })
	tests := map[string]*action{}
	for _, a := range around {
		if a.Mnemonic == "GoTestGenTest" {
			tests[a.label] = a
		}
	}
	for _, a := range around {
		if a.Mnemonic != "GoLink" || tests[a.label] == nil {
			continue
		}
		if program != nil {
			return nil, fmt.Errorf("%s has the programs of %s and %s, and this reader knows one", label, program.label, a.label)
		}
		program = a
	}
	if program == nil {
		return nil, fmt.Errorf("no step links a Go test program for %s", label)
	}
	a, err := r.answer(start, program)
	if err != nil {
		return nil, err
	}
	a.Lists = tests[program.label].Args
	return a, nil
}

func (r *reader) index() error {
	parents := map[uint64][2]any{}
	for _, f := range r.list.Fragments {
		parents[f.ID] = [2]any{f.Label, f.Parent}
	}
	whole := map[uint64]string{}
	var name func(id uint64) (string, error)
	name = func(id uint64) (string, error) {
		if at, ok := whole[id]; ok {
			return at, nil
		}
		f, ok := parents[id]
		if !ok {
			return "", fmt.Errorf("bazel's list names the part %d of a path and does not hold it", id)
		}
		at := f[0].(string)
		if up := f[1].(uint64); up != 0 {
			dir, err := name(up)
			if err != nil {
				return "", err
			}
			at = dir + "/" + at
		}
		whole[id] = at
		return at, nil
	}
	for _, a := range r.list.Artifacts {
		at, err := name(a.Fragment)
		if err != nil {
			return err
		}
		r.names[a.ID] = at
	}
	for i, s := range r.list.Sets {
		r.sets[s.ID] = i
	}
	labels := map[uint64]string{}
	for _, t := range r.list.Targets {
		labels[t.ID] = strings.TrimPrefix(t.Label, "@@")
	}
	for _, raw := range r.list.Actions {
		a := &action{}
		var all map[string]json.RawMessage
		if err := errors.Join(json.Unmarshal(raw, a), json.Unmarshal(raw, &all)); err != nil {
			return err
		}
		for _, known := range numbered {
			delete(all, known)
		}
		var rest []string
		for _, key := range slices.Sorted(maps.Keys(all)) {
			rest = append(rest, key+"="+string(all[key]))
		}
		a.rest, a.label = strings.Join(rest, "\x00"), labels[a.Target]
		r.actions = append(r.actions, a)
		for _, id := range a.Outputs {
			r.makes[id] = a
		}
	}
	return nil
}

// inputs are the files of a step, by number.
func (r *reader) inputs(a *action) []uint64 {
	seen, out := map[uint64]bool{}, map[uint64]bool{}
	todo := slices.Clone(a.Inputs)
	for len(todo) > 0 {
		id := todo[len(todo)-1]
		todo = todo[:len(todo)-1]
		at, ok := r.sets[id]
		if !ok || seen[id] {
			continue
		}
		seen[id] = true
		for _, one := range r.list.Sets[at].Direct {
			out[one] = true
		}
		todo = append(todo, r.list.Sets[at].More...)
	}
	return slices.Collect(maps.Keys(out))
}

// reached are the steps that this one needs, itself among them. Where into says no, nobody looks at what that step needs.
func (r *reader) reached(from *action, into func(*action) bool) []*action {
	seen, out := map[*action]bool{from: true}, []*action{from}
	sets := map[uint64]bool{}
	for i := 0; i < len(out); i++ {
		if !into(out[i]) {
			continue
		}
		todo := slices.Clone(out[i].Inputs)
		for len(todo) > 0 {
			id := todo[len(todo)-1]
			todo = todo[:len(todo)-1]
			at, ok := r.sets[id]
			if !ok || sets[id] {
				continue
			}
			sets[id] = true
			for _, one := range r.list.Sets[at].Direct {
				if a := r.makes[one]; a != nil && !seen[a] {
					seen[a] = true
					out = append(out, a)
				}
			}
			todo = append(todo, r.list.Sets[at].More...)
		}
	}
	return out
}

func ours(label string) bool   { return strings.HasPrefix(label, "//") }
func outside(file string) bool { return strings.HasPrefix(file, "external/") }

func (r *reader) ofRunner(file string) bool {
	return r.tree.Runner != nil && r.tree.Runner.MatchString(file)
}

// ofTest says whether a step belongs to the rules that start the test: those of its own package whose names begin as that of its program.
func (r *reader) ofTest(a, start, program *action) bool {
	base := strings.TrimSuffix(program.label, "_inner")
	return a.label == start.label || a.label == base || strings.HasPrefix(a.label, base+"_")
}

func (r *reader) answer(start, program *action) (*Answer, error) {
	out := &Answer{Starts: start.Args}
	isMade := func(a *action) bool {
		return a != program && a != start && ours(a.label) && len(a.Args) > 0 && !slices.Contains(structure, a.Mnemonic)
	}
	around := r.reached(start, func(a *action) bool { return a != program && !isMade(a) })
	own := r.listed(program)
	only, elsewhere, made := map[string]bool{}, map[string]bool{}, map[*action]map[string]bool{}
	for _, a := range around {
		if a == program || isMade(a) {
			continue
		}
		for _, id := range r.inputs(a) {
			file := r.names[id]
			if by := r.makes[id]; by != nil && isMade(by) {
				if made[by] == nil {
					made[by] = map[string]bool{}
				}
				made[by][file] = true
			}
			if r.makes[id] != nil || outside(file) || r.ofRunner(file) {
				continue
			}
			if slices.Contains(trees, a.Mnemonic) && r.ofTest(a, start, program) && own[file] {
				only[file] = true
			} else {
				elsewhere[file] = true
			}
		}
	}
	for file := range elsewhere {
		delete(only, file)
	}
	lines, read, repos := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, a := range around {
		if a == program {
			continue
		}
		if isMade(a) {
			m, err := r.made(a, slices.Sorted(maps.Keys(made[a])))
			if err != nil {
				return nil, err
			}
			out.Made = append(out.Made, m)
			lines[m.line] = true
			for _, file := range m.read {
				read[file] = true
			}
			for _, repo := range m.repos {
				repos[repo] = true
			}
			continue
		}
		line, files, err := r.line(a, only)
		if err != nil {
			return nil, err
		}
		lines[line] = true
		for _, file := range files {
			read[file] = true
		}
		for _, repo := range r.repos[a] {
			repos[repo] = true
		}
	}
	for _, a := range r.reached(program, func(*action) bool { return true }) {
		line := ""
		var err error
		if slices.Contains(goSteps, a.Mnemonic) && ours(a.label) {
			out.Code++
			line, err = once(r.ways, a, r.way)
		} else {
			line, err = once(r.whole, a, r.all)
			for _, file := range r.readFiles[a] {
				read[file] = true
			}
		}
		if err != nil {
			return nil, err
		}
		for _, repo := range r.repos[a] {
			repos[repo] = true
		}
		lines[line] = true
	}
	out.Lines = slices.Sorted(maps.Keys(lines))
	out.Steps = digest(out.Lines...)
	out.Files, out.Read, out.Repos = slices.Sorted(maps.Keys(only)), slices.Sorted(maps.Keys(read)), slices.Sorted(maps.Keys(repos))
	var data []string
	for _, file := range out.Files {
		held, err := r.holds(file)
		if err != nil {
			return nil, err
		}
		data = append(data, file+" "+held)
	}
	out.Data = digest(data...)
	return out, nil
}

// listed are the files of the repository that the rule of the test program lists for the time when it runs.
func (r *reader) listed(program *action) map[string]bool {
	out := map[string]bool{}
	for _, a := range r.actions {
		if a.label != program.label || !slices.Contains(trees, a.Mnemonic) {
			continue
		}
		for _, id := range r.inputs(a) {
			if r.makes[id] == nil && !outside(r.names[id]) {
				out[r.names[id]] = true
			}
		}
		for text := range strings.Lines(a.Contents) {
			_, at, _ := strings.Cut(strings.TrimSpace(text), " ")
			if file, ok := strings.CutPrefix(at, r.tree.Root+"/"); ok {
				out[file] = true
			}
		}
	}
	return out
}

// made says what one step makes for the tests, and with what.
func (r *reader) made(a *action, files []string) (Made, error) {
	var by []string
	read, repos := map[string]bool{}, map[string]bool{}
	for _, a := range r.reached(a, func(*action) bool { return true }) {
		line, err := once(r.whole, a, r.all)
		if err != nil {
			return Made{}, err
		}
		by = append(by, line)
		for _, file := range r.readFiles[a] {
			read[file] = true
		}
		for _, repo := range r.repos[a] {
			repos[repo] = true
		}
	}
	slices.Sort(by)
	m := Made{Label: a.label, By: digest(by...), Files: files, read: slices.Sorted(maps.Keys(read)), repos: slices.Sorted(maps.Keys(repos))}
	m.line = m.says(m.By)
	return m, nil
}

func (m Made) says(held string) string {
	return counted.ReplaceAllString("made by "+m.Label+" "+path.Base(strings.Join(m.Files, " ")), "+_repo_rules+") + " " + held
}

// once keeps what was said of a step, since the targets of a list share most of their steps.
func once(kept map[*action]string, a *action, say func(*action) (string, error)) (string, error) {
	if line, ok := kept[a]; ok {
		return line, nil
	}
	line, err := say(a)
	if err == nil {
		kept[a] = line
	}
	return line, err
}

// all is all that a step is. What it read of the repository stays beside it.
func (r *reader) all(a *action) (string, error) {
	line, read, err := r.line(a, nil)
	r.readFiles[a] = read
	return line, err
}

// line is all that a step is, but for the files that only the tests read. Read are the files of the repository whose content it holds.
func (r *reader) line(a *action, only map[string]bool) (line string, read []string, err error) {
	parts := []string{a.Mnemonic, a.label, r.names[a.Primary], r.plain(a.rest)}
	args := a.Args
	if a.Mnemonic == "TestRunner" {
		args = started(args)
	}
	for _, arg := range args {
		parts = append(parts, r.plain(arg))
	}
	switch {
	case a.Contents != "" && a.Mnemonic == "SourceSymlinkManifest":
		for text := range strings.Lines(a.Contents) {
			name, _, _ := strings.Cut(text, " ")
			if _, file, _ := strings.Cut(name, "/"); !only[file] && !r.ofRunner(file) {
				parts = append(parts, r.plain(text))
			}
		}
	case a.Contents != "":
		parts = append(parts, r.plain(a.Contents))
	case len(a.Args) == 0 && !slices.Contains(structure, a.Mnemonic):
		// Bazel shows nothing of what this step does, and its own key of it covers that.
		parts = append(parts, "key "+a.Key)
	}
	var files []string
	repos := map[string]bool{}
	if repo, ok := repoOf(a.label); ok {
		repos[repo] = true
	}
	for _, id := range r.inputs(a) {
		file := r.names[id]
		if r.makes[id] != nil {
			files = append(files, file)
			continue
		}
		if only[file] || r.ofRunner(file) {
			continue
		}
		held, err := r.holds(file)
		if err != nil {
			return "", nil, err
		}
		files = append(files, file+" "+held)
		if repo, ok := strings.CutPrefix(file, "external/"); ok {
			repo, _, _ = strings.Cut(repo, "/")
			repos[repo] = true
		} else {
			read = append(read, file)
		}
	}
	slices.Sort(files)
	r.repos[a] = slices.Sorted(maps.Keys(repos))
	return counted.ReplaceAllString(a.Mnemonic+" "+a.label+" "+path.Base(r.names[a.Primary]), "+_repo_rules+") + " " + digest(slices.Concat(r.uncounted(parts), []string{""}, r.uncounted(files))...), read, nil
}

// way is how a step compiles or links the code of the test program: with which tools and settings, and not what.
func (r *reader) way(a *action) (string, error) {
	parts := []string{r.plain(a.rest)}
	for i := 0; i < len(a.Args); i++ {
		arg := a.Args[i]
		flag, _, joined := strings.Cut(arg, "=")
		if slices.Contains(named, flag) {
			if !joined {
				i++
			}
			continue
		}
		parts = append(parts, r.plain(arg))
	}
	var files []string
	repos := map[string]bool{}
	if repo, ok := repoOf(a.label); ok {
		repos[repo] = true
	}
	for _, id := range r.inputs(a) {
		file := r.names[id]
		switch {
		case r.makes[id] != nil:
			if by := r.makes[id]; slices.Contains(goSteps, by.Mnemonic) || strings.Contains(file, "package_metadata") {
				continue // that step has a line of its own
			}
			files = append(files, file)
		case outside(file):
			held, err := r.holds(file)
			if err != nil {
				return "", err
			}
			files = append(files, file+" "+held)
			repo, _, _ := strings.Cut(strings.TrimPrefix(file, "external/"), "/")
			repos[repo] = true
		}
	}
	slices.Sort(files)
	r.repos[a] = slices.Sorted(maps.Keys(repos))
	return a.Mnemonic + " of the test program " + digest(slices.Concat(r.uncounted(parts), []string{""}, r.uncounted(files))...), nil
}

// repoOf gives the repository outside this one that a label names.
func repoOf(label string) (string, bool) {
	repo, _, ok := strings.Cut(label, "//")
	repo = strings.TrimLeft(repo, "@")
	return repo, ok && repo != ""
}

// started leaves out of a test's arguments which tests it is to run: whoever asks here chooses them.
func started(args []string) (out []string) {
	for i := 0; i < len(args); i++ {
		flag, _, joined := strings.Cut(args[i], "=")
		switch {
		case flag == "-test.run" || flag == "-test.skip":
			if !joined {
				i++
			}
		case args[i] == "--shard":
			i += 2
		default:
			out = append(out, args[i])
		}
	}
	return out
}

// plain takes the places of this machine out of a text.
func (r *reader) plain(text string) string {
	for _, place := range [][2]string{{r.tree.Base, "BASE"}, {r.tree.Root, "ROOT"}} {
		if place[0] != "" {
			text = strings.ReplaceAll(text, place[0], place[1])
		}
	}
	return text
}

func (r *reader) uncounted(texts []string) []string {
	out := make([]string, len(texts))
	for i, text := range texts {
		out[i] = counted.ReplaceAllString(text, "+_repo_rules+")
	}
	return out
}

// holds is the digest of a file that no step makes.
func (r *reader) holds(file string) (string, error) {
	if held, ok := r.content[file]; ok {
		return held, nil
	}
	at := filepath.Join(r.tree.Root, file)
	if outside(file) {
		at = filepath.Join(r.tree.Base, file)
	}
	held, err := contentOf(at)
	if err != nil {
		return "", fmt.Errorf("a step needs %s: %w", file, err)
	}
	r.content[file] = held
	return held, nil
}

// Content is the digest of a file, or of all files in a directory, as an answer holds it.
func Content(at string) (string, error) { return contentOf(at) }

// contentOf is the digest of a file, or of all files in a directory.
func contentOf(at string) (string, error) {
	info, err := os.Stat(at)
	if err != nil {
		return "", err
	}
	if info.IsDir() {
		var all []string
		err := filepath.WalkDir(at, func(name string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			held, err := contentOf(name)
			rel, _ := filepath.Rel(at, name)
			all = append(all, rel+" "+held)
			return err
		})
		return digest(all...), err
	}
	f, err := os.Open(at)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	held := hex.EncodeToString(h.Sum(nil))[:32]
	if info.Mode()&0o100 != 0 {
		held += " x"
	}
	return held, nil
}

func digest(parts ...string) string {
	h := sha256.New()
	for _, part := range parts {
		fmt.Fprintf(h, "%d:%s", len(part), part)
	}
	return hex.EncodeToString(h.Sum(nil))
}
