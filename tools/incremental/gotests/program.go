package main

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/legion/tools/incremental/gotests/flags"
	"github.com/sjawhar/legion/tools/incremental/gotests/groups"
	"github.com/sjawhar/legion/tools/incremental/gotests/testkeys/analysis"
)

// program is a test program as the source says it.
type program struct {
	// source is the analysis. Once the program is built only behind reads it, and then nothing (runProgram).
	source *analysis.Binary
	// foreign is a package of the project's own with C or assembly code, or empty: what ran of such code nobody hears.
	foreign string
	// code is there as soon as the program is built.
	code *groups.Program
	// settings are those of the go command that builds it, and dir the directory in which the tests run.
	settings map[string]string
	dir      string
	// rests is what the analysis looked at, and complete is true, or says what may be missing there.
	rests    []any
	complete any
	coding
}

// tick is more than the step in which a file's time moves on.
const tick = 20 * time.Millisecond

// analyse says what the test program of a package is made of, in the tree as it is now. hears gets its packages before that, and the settings of the go
// command.
func (p *plugin) analyse(ctx context.Context, of listed, hears func(source *analysis.Binary, settings map[string]string)) (*program, error) {
	began := time.Now()
	o := p.options.analysis(filepath.Join(p.keep, "analysis"))
	settings, err := p.settle(ctx, &o)
	if err != nil {
		return nil, err
	}
	a := &program{dir: of.Dir, settings: settings}
	if err := givesToTests(a.settings["GOFLAGS"]); err != nil {
		return nil, err
	}
	o.Listed = func(source *analysis.Binary) { hears(source, a.settings) }
	if a.source, err = analysis.Load(ctx, p.root, of.Path, o); err != nil {
		return nil, err
	}
	for _, one := range a.source.Packages {
		if one.Own && len(one.CgoFiles)+len(one.Others) > 0 {
			a.foreign = one.Path
			break
		}
	}
	a.rests, a.complete = p.restsWith(ctx, a.source, a.settings, began)
	if why := changedSince(a.source, began); why != "" {
		a.complete = why
	}
	fmt.Fprintf(os.Stderr, "gotests: analysed %s: %d of its %d packages from their source, in %.1f s\n", of.Name, a.source.Stats.Analysed, a.source.Stats.Packages, time.Since(began).Seconds())
	return a, nil
}

// settle gives the settings of the go command for the project, and lets each later one with these options keep to what it chose.
func (p *plugin) settle(ctx context.Context, o *analysis.Options) (settings map[string]string, err error) {
	// The analysis keeps the go command from changing to another version, unless it is told how to choose
	// one. The build chooses as go test does, so the analysis has to choose the same. The installed go command answers this
	// question itself only where it is asked nothing else: the one that go.mod chooses answers the rest.
	chosen, err := command(ctx, p.root, "go", "env", "GOTOOLCHAIN")
	if err != nil {
		return nil, err
	}
	o.Env = []string{"GOTOOLCHAIN=" + chosen}
	out, err := command(ctx, p.root, "go", "env", "-json")
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(out), &settings); err != nil {
		return nil, err
	}
	o.Env = append(o.Env, workspace(settings))
	return settings, nil
}

// restsWith gives what restsOn lists, with the answers that are known, and where no workspace was. Everything that it lists was read after began.
func (p *plugin) restsWith(ctx context.Context, b *analysis.Binary, settings map[string]string, began time.Time) (rests []any, complete any) {
	all, complete := restsOn(p.root, b, settings)
	for _, q := range all {
		if q.kind == "own" {
			rests = append(rests, fact{q, p.own(ctx, q).Answer})
			continue
		}
		if q.kind == "file" && filepath.IsAbs(q.of) {
			if answer, ok := foundSince(q.of, began); ok {
				rests = append(rests, fact{q, answer})
				continue
			}
		}
		rests = append(rests, q)
	}
	if given := os.Getenv("GOWORK"); given == "" || given == "auto" {
		for _, file := range without(p.root, settings["GOWORK"]) {
			rests = append(rests, fact{question{kind: "file", of: within(p.root, file)}, false})
		}
	}
	return rests, complete
}

// workspace is the variable that keeps each later go command at what the first one found: its workspace, or none. So no later one looks, and what the
// first one said of the files where it looked is what all of them got.
func workspace(settings map[string]string) string {
	return "GOWORK=" + cmp.Or(settings["GOWORK"], "off")
}

// without lists the files in which a go command in this directory looked for a workspace before it found this one, or where it found none. The one that
// it found is among the versions (analysis.Binary).
func without(dir, found string) (files []string) {
	for ; ; dir = filepath.Dir(dir) {
		file := filepath.Join(dir, "go.work")
		if file == found {
			return files
		}
		files = append(files, file)
		if dir == filepath.Dir(dir) {
			return files
		}
	}
}

// changed is when a file last changed. The kernel sets this time, and no program can set it back.
func changed(file string) (time.Time, error) {
	info, err := os.Stat(file)
	if err != nil {
		return time.Time{}, err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return time.Time{}, errors.New("the file system does not say when a file changed")
	}
	return time.Unix(st.Ctim.Unix()), nil
}

// foundSince gives what stood at the name of a file all the time from began until now, in the words of the engine: what is there now, where it did not
// change since, or nothing, where no name came or went in the directory. A project can have its workspace above itself. The engine cannot tell what the
// go command found there once names came or went in two directories above it, one in the other, as in those of temporary files.
func foundSince(file string, began time.Time) (answer any, ok bool) {
	stood := func(name string) bool {
		last, err := changed(name)
		return err == nil && last.Before(began.Add(-tick))
	}
	info, err := os.Stat(file)
	if errors.Is(err, fs.ErrNotExist) {
		for dir := filepath.Dir(file); ; dir = filepath.Dir(dir) {
			if _, err := os.Stat(dir); err == nil || dir == filepath.Dir(dir) {
				return false, stood(dir)
			}
		}
	}
	if err != nil || !stood(file) {
		return nil, false
	}
	if info.IsDir() {
		return "directory", true
	}
	text, err := os.ReadFile(file)
	if err != nil || !info.Mode().IsRegular() || !stood(file) {
		return nil, false
	}
	says := fmt.Sprintf("%x", sha256.Sum256(text))
	if info.Mode()&0o100 != 0 {
		says += " x"
	}
	return says, true
}

// changedSince says which file of the program's own packages is another one since a time or came since, and nothing where none is.
func changedSince(b *analysis.Binary, at time.Time) string {
	for _, p := range b.Packages {
		if !p.Own {
			continue
		}
		files := slices.Concat(p.GoFiles, p.Others)
		for _, name := range slices.Concat(p.Ignored, p.Embeds) {
			files = append(files, filepath.Join(p.Dir, filepath.FromSlash(name)))
		}
		entries, err := os.ReadDir(p.Dir)
		if err != nil {
			return err.Error()
		}
		for _, e := range entries {
			if e.Type().IsRegular() && strings.HasSuffix(e.Name(), ".go") {
				files = append(files, filepath.Join(p.Dir, e.Name()))
			}
		}
		for _, file := range files {
			last, err := changed(file)
			if err != nil {
				return err.Error()
			}
			if !last.Before(at.Add(-tick)) {
				return file + " changed since the plug-in read it, or just before"
			}
		}
	}
	return ""
}

// ofTests finds a flag that go test gives to the test binary or changes the run by. The plug-in starts the binary itself.
var ofTests = regexp.MustCompile(`(^|[\s'"])--?(bench\w*|cover\w*|cpu|exec|failfast|fuzz\w*|overlay|parallel|run|short|shuffle|skip|timeout)(=\S*|[\s'"]|$)`)

// givesToTests refuses such a flag among those that a variable gives to each go command.
func givesToTests(given string) error {
	if flag := ofTests.FindString(given); flag != "" {
		return fmt.Errorf("GOFLAGS holds %s, which go test gives to the tests and this plug-in does not", strings.TrimSpace(flag))
	}
	return nil
}

// within is a path as seen from root, where it is below that.
func within(root, name string) string {
	if rel, err := filepath.Rel(root, name); err == nil && rel != ".." && !strings.HasPrefix(rel, "../") {
		return rel
	}
	return name
}

// searched are the directories in which a pattern of //go:embed, relative to dir, looks for a file or could
// find one later: those that match each part of it but the last, and, where a directory matches the whole, that
// one with all below it.
func searched(dir, pattern string) []string {
	out, level := []string{}, []string{dir}
	for _, part := range strings.Split(path.Clean(strings.TrimPrefix(pattern, "all:")), "/") {
		out = append(out, level...)
		var next []string
		for _, at := range level {
			found, _ := filepath.Glob(filepath.Join(escape(at), part))
			for _, one := range found {
				if info, err := os.Stat(one); err == nil && info.IsDir() {
					next = append(next, one)
				}
			}
		}
		level = next
	}
	for _, at := range level {
		_ = filepath.WalkDir(at, func(name string, d os.DirEntry, err error) error {
			if err == nil && d.IsDir() {
				out = append(out, name)
			}
			return nil
		})
	}
	return out
}

// escape makes a pattern that matches this path alone.
func escape(name string) string {
	return strings.NewReplacer(`\`, `\\`, "*", `\*`, "?", `\?`, "[", `\[`).Replace(name)
}

// elsewhere are the variables through which the go command finds its settings, and which it does not list
// among them.
var elsewhere = []string{"HOME", "XDG_CONFIG_HOME"}

// restsOn lists what the analysis of a program looked at, and says why the list is not complete, where it is
// not. A file that a build constraint leaves out is on it, because an edit can bring it in, and so is
// the directory of each package, because a new file can. Of the test files that the build does not compile it rests on their
// heads alone (heads). What comes from outside is fixed by its version: an edit in place in the module cache or in Go's own tree goes
// unnoticed, as with go test (go mod verify finds the first).
func restsOn(root string, b *analysis.Binary, settings map[string]string) (rests []question, complete any) {
	seen := map[question]bool{}
	rest := func(q question) {
		if !seen[q] {
			seen[q] = true
			rests = append(rests, q)
		}
	}
	add := func(kind, name string) { rest(question{kind: kind, of: within(root, name)}) }
	complete = true
	for _, p := range b.Packages {
		if !p.Own {
			continue
		}
		// A go.mod in any directory up to the module's root takes the package out of the module.
		for dir := p.Dir; ; dir = filepath.Dir(dir) {
			add("file", filepath.Join(dir, "go.mod"))
			if dir == p.Root || dir == filepath.Dir(dir) {
				break
			}
		}
		add("dir", p.Dir)
		if len(p.CgoFiles)+len(p.Others) > 0 {
			complete = "the C compiler and the assembler can read files for " + p.Path + " that nobody lists"
		}
		if (p.Path == b.Path || b.Path == "") && p.Name == "main" {
			// The go command gives this profile to the compiler for each package of the program.
			add("file", filepath.Join(p.Dir, analysis.Profile))
		}
		rest(own(kindHeads, within(root, p.Dir)))
		for _, file := range slices.Concat(p.GoFiles, p.Others) {
			add("file", file)
		}
		for _, name := range p.Ignored {
			add("file", filepath.Join(p.Dir, name))
		}
		for _, name := range p.Embeds {
			add("file", filepath.Join(p.Dir, filepath.FromSlash(name)))
		}
		for _, pattern := range p.Patterns {
			for _, dir := range searched(p.Dir, pattern) {
				add("dir", dir)
			}
		}
	}
	for _, file := range b.Versions {
		add("file", file)
		if filepath.Base(file) == "modules.txt" {
			// Without that file too, the go command takes all modules from a vendor directory once there is one.
			add("file", filepath.Dir(file))
		}
	}
	// The go command looks for a module in the directory it runs in and in each one above it, up to the first that it finds. Of a workspace its
	// caller says more (without).
	for dir := root; ; dir = filepath.Dir(dir) {
		add("file", filepath.Join(dir, "go.mod"))
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil || dir == filepath.Dir(dir) {
			break
		}
	}
	for name, file := range flags.Given(settings["GOFLAGS"]) {
		if name != "pgo" && name != "modfile" {
			continue
		}
		if name == "modfile" {
			complete = "GOFLAGS names a module file of its own, which is not listed"
		}
		if !filepath.IsAbs(file) {
			file = filepath.Join(root, file)
		}
		add("file", file)
	}
	add("file", filepath.Join(settings["GOROOT"], "VERSION"))
	add("file", filepath.Join(settings["GOROOT"], "go.env"))
	if file := settings["GOENV"]; file != "" && file != "off" {
		add("file", file)
	}
	variables := slices.Concat(elsewhere, analysis.Unlisted)
	for name := range settings {
		variables = append(variables, name)
	}
	for _, name := range variables {
		rests = append(rests, question{kind: "variable", of: name})
	}
	slices.SortFunc(rests, func(x, y question) int { return strings.Compare(x.kind+" "+x.of, y.kind+" "+y.of) })
	rests = append(rests, question{kind: "program", of: "go"})
	// Where this program is not there, the go command leaves out all files with C.
	if cc := strings.Fields(settings["CC"]); len(cc) > 0 {
		rests = append(rests, question{kind: "program", of: cc[0]})
	}
	if b.Repository != "" {
		rests = append(rests, own(kindStandIn, standInName(within(root, b.Repository), b.Included)))
	}
	return rests, complete
}

// standInName puts a directory and the names that outside code includes into the name of a question.
func standInName(dir string, included []string) string {
	text, _ := json.Marshal(append([]string{dir}, included...))
	return string(text)
}

// standsIn says which file of the repository could stand in for an include of outside code. The compiler tells nobody which file it took.
func (p *plugin) standsIn(ctx context.Context, name string) full {
	var words []string
	if err := json.Unmarshal([]byte(name), &words); err != nil || len(words) == 0 {
		return full{Answer: false, Complete: "the question names no directory"}
	}
	dir := under(p.root, words[0])
	included, file, err := analysis.StandsIn(ctx, dir, words[1:])
	if err != nil {
		return full{Answer: "nobody knows: " + err.Error(), Complete: "the repository gives no list of its files"}
	}
	index, err := command(ctx, dir, "git", "rev-parse", "--path-format=absolute", "--git-path", "index")
	if err != nil {
		return full{Answer: included + " " + file, Complete: err.Error()}
	}
	return full{Answer: included + " " + file, RestsOn: []question{{kind: "file", of: within(p.root, index)}}, Complete: true}
}

// The kinds of keys under which a program's table says something: the program itself as a file, what a declaration is made of, which functions
// run for the name of a test, what runs before the first test, how the program is built, where a declaration stands, and which number the
// compiler gives to the functions without a name in it. The last two are for processes that were told of them.
const (
	keyFile   = 0
	keyCode   = 1
	keyTest   = 2
	keyStart  = 3
	keyBuild  = 4
	keyPlace  = 5
	keyNumber = 6
)

// key is a kind and a name as a number. Two names with one number have one line in the table, which says both.
type key struct {
	kind   int
	number uint64
}

func numberOf(name string) uint64 {
	h := fnv.New32a()
	_, _ = h.Write([]byte(name))
	return uint64(h.Sum32())
}

// table says under each key what a process that used it rests on, one key a line. file is the digest of the built program's content.
func table(p *groups.Program, file string) string {
	all := map[key][]string{
		{keyFile, 0}:  {file},
		{keyBuild, 0}: {p.Build, p.Unknown},
		{keyStart, 0}: {p.Start},
	}
	for id, code := range p.Code {
		k := key{keyCode, numberOf(id)}
		all[k] = append(all[k], id+" "+code)
	}
	for kind, of := range map[int]map[string]string{keyPlace: p.Places, keyNumber: p.Numbers} {
		for id, says := range of {
			k := key{kind, numberOf(id)}
			all[k] = append(all[k], id+" "+says)
		}
	}
	for test, runs := range p.Tests {
		k := key{keyTest, numberOf(test)}
		all[k] = append(all[k], test+" "+strings.Join(runs, " "))
	}
	lines := make([]string, 0, len(all))
	for k, says := range all {
		slices.Sort(says)
		lines = append(lines, fmt.Sprintf("%d %d %.16s\n", k.kind, k.number, digest(says...)))
	}
	slices.Sort(lines)
	return strings.Join(lines, "")
}

func readTable(text string) (map[key]string, error) {
	out := map[key]string{}
	for line := range strings.Lines(text) {
		words := strings.Fields(line)
		if len(words) != 3 {
			return nil, fmt.Errorf("a table of a program holds the line %q", line)
		}
		kind, err := strconv.Atoi(words[0])
		number, err2 := strconv.ParseUint(words[1], 10, 64)
		if err := errors.Join(err, err2); err != nil {
			return nil, err
		}
		out[key{kind, number}] = words[2]
	}
	return out, nil
}

// differ gives the keys under which two tables say something else, or nil where nobody can tell. Where the built program is the same file, nothing
// differs, whatever the source says: the linker leaves out what no test can reach. go test keeps its results by the same question.
func differ(then, now side) (any, error) {
	var tables [2]map[key]string
	for i, one := range []side{then, now} {
		if one.Answer == false {
			continue
		}
		if one.File == "" {
			return nil, nil
		}
		text, err := os.ReadFile(one.File)
		if err != nil {
			return nil, err
		}
		if tables[i], err = readTable(string(text)); err != nil {
			return nil, err
		}
	}
	changed := map[int][]uint64{}
	if was, now := tables[0][key{keyFile, 0}], tables[1][key{keyFile, 0}]; was != "" && was == now {
		return keysOf(changed), nil
	}
	for k, says := range tables[0] {
		if tables[1][k] != says {
			changed[k.kind] = append(changed[k.kind], k.number)
		}
	}
	for k := range tables[1] {
		if _, was := tables[0][k]; !was {
			changed[k.kind] = append(changed[k.kind], k.number)
		}
	}
	return keysOf(changed), nil
}

// keysOf writes keys as the engine reads them: each group stands for every pair of one of its kinds and one of its names.
func keysOf(all map[int][]uint64) [][2][]uint64 {
	out := [][2][]uint64{}
	for _, kind := range []int{keyFile, keyCode, keyTest, keyStart, keyBuild, keyPlace, keyNumber} {
		if numbers := all[kind]; len(numbers) > 0 {
			slices.Sort(numbers)
			out = append(out, [2][]uint64{{uint64(kind)}, slices.Compact(numbers)})
		}
	}
	return out
}
