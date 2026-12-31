package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/sjawhar/legion/tools/incremental/gotests/testkeys/analysis"
)

// analysed is the analysis of a test binary with what stands behind it.
//
// Rests is what the analysis looked at, and complete is true, or says what may be missing there. Stamps
// are the times of those files as they were just after the analysis. They are nil where nothing can show
// later that the analysis still holds.
//
// Place is the directory of the package, in which go test runs its tests, and dir its name below the root.
type analysed struct {
	*analysis.Binary
	place, dir string
	// imported are the directories outside the project from which the go command takes the rest of the binary (imported.go).
	imported []string
	rests    []question
	complete any
	stamps   map[string]stamp
	// settings are those of the go command that builds it, and compiler is what compiles the C in it, or nil.
	settings map[string]string
	compiler *compiler
	// whole and bytes are the digests of all that an answer can say, and of what the bytes of the binary depend on.
	whole, bytes func() string
	// refused is why the go command can't say of what the binary is made, such as a file that is no Go. Then nothing else is known here, and
	// it stays so until this program ends, as under go test.
	refused error
}

func newAnalysed(b *analysis.Binary) *analysed {
	return &analysed{Binary: b, whole: sync.OnceValue(b.Digest), bytes: sync.OnceValue(b.Bytes)}
}

// Digest and Bytes are those of the binary. They take a while, and each test asks for them.
func (a *analysed) Digest() string { return a.whole() }
func (a *analysed) Bytes() string  { return a.bytes() }

// tick is more than the step in which a file's time moves on.
const tick = 20 * time.Millisecond

// analyse analyses the test binary of a name in the tree as it is now. Early is a build of it that began before, or nil.
func analyse(ctx context.Context, root, name, keep string, f flags, early *plain) (*analysed, error) {
	o := f.options(keep)
	if o.Name(analysis.PathOf(name)) != name {
		return nil, fmt.Errorf("%s is built with other flags than these", name)
	}
	// The analysis keeps the go command from changing to another version, unless it is told how to choose
	// one. The build chooses as go test does, so the analysis has to choose the same. The installed go command answers this
	// question itself only where it is asked nothing else: the one that go.mod chooses answers the rest.
	chosen, err := command(ctx, root, "go", "env", "GOTOOLCHAIN")
	if err != nil {
		return nil, err
	}
	set, err := settingsOf(ctx, root)
	if err != nil {
		return nil, err
	}
	goroot, modules, version := set["GOROOT"], set["GOMODCACHE"], set["GOVERSION"]
	if err := givesToTests(set["GOFLAGS"]); err != nil {
		return nil, err
	}
	o.Env = []string{"GOTOOLCHAIN=" + chosen}
	began := time.Now()
	b, err := analysis.Load(ctx, root, analysis.PathOf(name), o)
	if err != nil && ctx.Err() == nil {
		// This is about one package. The others have their tests, and each test of this one has to run, where it fails.
		a := newAnalysed(&analysis.Binary{Name: name, Path: analysis.PathOf(name), Unknown: err.Error()})
		a.settings, a.complete, a.refused = set, "the go command refused it, which can have a reason outside the sources", err
		return a, nil
	} else if err != nil {
		return nil, err
	}
	fmt.Fprintf(os.Stderr, "gotests: analysed %s: %d of its %d packages from their source, in %.1f s\n", name, b.Stats.Analysed, b.Stats.Packages, b.Stats.Seconds)
	a := newAnalysed(b)
	a.settings = set
	// Where a package has only external tests, no package of its own name is there.
	a.place = cmp.Or(b.Dirs[b.Path], b.Dirs[b.Path+"_test"])
	if a.place == "" {
		return nil, fmt.Errorf("the analysis does not say in which directory the tests of %s run", name)
	}
	a.dir = within(root, a.place)
	for _, dir := range importedBy(b, goroot, set["GOTOOLDIR"]) {
		a.imported = append(a.imported, within(root, dir))
	}
	b.Unknown = cmp.Or(b.Unknown, unknownGo(goroot, version))
	if b.Turns, b.Parallel, err = orderOf(b); err != nil {
		return nil, err
	}
	b.Paths = strings.Join([]string{root, goroot, modules}, "\n")
	if b.Entry, err = readsEntry(b.Packages); err != nil {
		return nil, err
	}
	var hidden error
	if a.compiler, hidden = compilerOf(ctx, root, keep, b, set, f); hidden != nil {
		b.Unknown = cmp.Or(b.Unknown, hidden.Error())
	}
	env, err := a.compiler.apart(set)
	if err != nil {
		return nil, err
	}
	// The build that began early shows it too, and then nothing is compiled twice.
	isEarly := early != nil && env == nil
	var refused error
	if isEarly {
		<-early.ready
		refused = early.err
	} else {
		refused = compiles(ctx, root, b.Path, f, env)
	}
	if a.rests, a.complete, err = restsOn(ctx, root, b, set); err != nil {
		return nil, err
	}
	if a.compiler != nil {
		line := "C compiler " + a.compiler.digest()
		b.Settings, b.Build = append(b.Settings, line), digest(b.Build, line)
		for _, q := range a.compiler.Rests {
			if !slices.Contains(a.rests, q) {
				a.rests = append(a.rests, q)
			}
		}
	}
	if hidden != nil {
		a.complete = hidden.Error()
	}
	a.stamps = stamps(ctx, root, a.rests)
	if isEarly && !a.isOlderThan(early.began) {
		// It can have read a file before an edit that the analysis has seen.
		refused = compiles(ctx, root, b.Path, f, env)
		a.stamps = stamps(ctx, root, a.rests)
	}
	if refused != nil {
		b.Unknown = cmp.Or(b.Unknown, refused.Error())
	}
	if b.Unknown != "" {
		fmt.Fprintf(os.Stderr, "gotests: no test of %s may be kept: %s\n", name, b.Unknown)
	}
	// Here, where packages are looked at beside each other, and not where one after the other is answered for.
	defer a.Bytes()
	if a.complete != true {
		a.stamps = nil
		return a, nil
	}
	// Somebody can have changed a file after the analysis read it.
	if !a.isOlderThan(began) {
		a.stamps = nil
	}
	if refused != nil {
		// A full disk or a module that could not be fetched is behind no file here.
		a.complete = "the compiler refused it, which can have a reason outside the sources"
	}
	return a, nil
}

func (a *analysed) programs() string { return programsOf(a.settings) }

// programsOf is the directory of the go command with these settings, or empty where nobody knows it. go test puts it first in the
// PATH of a test, so that a test which starts the go command gets this one.
func programsOf(settings map[string]string) string {
	if goroot := settings["GOROOT"]; goroot != "" {
		return filepath.Join(goroot, "bin")
	}
	return ""
}

// settingsOf gives the settings of the Go that builds in root, by name. Each of them may be empty.
func settingsOf(ctx context.Context, root string) (settings map[string]string, err error) {
	out, err := command(ctx, root, "go", "env", "-json")
	if err != nil {
		return nil, err
	}
	return settings, json.Unmarshal([]byte(out), &settings)
}

// ofTests finds a flag that go test gives to the test binary or changes the run by. The plug-in starts the binary itself.
var ofTests = regexp.MustCompile(`(^|[\s'"])--?(bench\w*|cover\w*|cpu|exec|failfast|fuzz\w*|parallel|run|short|shuffle|skip|timeout)(=\S*|[\s'"]|$)`)

// givesToTests refuses such a flag among those that a variable gives to each go command.
func givesToTests(given string) error {
	if flag := ofTests.FindString(given); flag != "" {
		return fmt.Errorf("GOFLAGS holds %s, which go test gives to the tests and this plug-in does not", strings.TrimSpace(flag))
	}
	return nil
}

// compiles says why the compiler refuses the test binary. It refuses more than go/types does, such as a //go:embed where
// embed is not imported, and then go test runs no test at all. The go command keeps each package that it compiled. It is not
// to ask git for the state of the tree, which writes a lock file into .git.
func compiles(ctx context.Context, root, path string, f flags, env []string) error {
	_, err := commandWith(ctx, env, root, "go", append(append([]string{"list", "-test", "-export", "-buildvcs=false", "-f", `{{""}}`}, f.args()...), path)...)
	return err
}

// within is a path as seen from root, where it is below that.
func within(root, name string) string {
	if rel, err := filepath.Rel(root, name); err == nil && rel != ".." && !strings.HasPrefix(rel, "../") {
		return rel
	}
	return name
}

// holds says whether nothing that the analysis looked at has changed since.
func (a *analysed) holds(ctx context.Context, root string) bool {
	if a.refused != nil {
		return true
	}
	if a.stamps == nil {
		return false
	}
	now := stamps(ctx, root, a.rests)
	for name, s := range a.stamps {
		if now[name] != s {
			return false
		}
	}
	return len(now) == len(a.stamps)
}

// isOlderThan says whether nothing that the analysis looked at has changed from this time until the analysis ended.
func (a *analysed) isOlderThan(at time.Time) bool { return a.stamps != nil && areOlder(a.stamps, at) }

func areOlder(stamps map[string]stamp, at time.Time) bool {
	for _, s := range stamps {
		if !s.changed.Before(at.Add(-tick)) {
			return false
		}
	}
	return true
}

// same says whether a new analysis finds what a found. It is for the time between an analysis and the end of a
// build, where the times of the files cannot tell: one was written just before, or not all of them are known.
//
// The build can have read an edit that was taken back before it ended, and a new analysis finds the same then. So nothing may have
// changed since the build began. That is a time, or zero where nothing was built after the analysis.
func (a *analysed) same(ctx context.Context, root, keep string, f flags, began time.Time) (bool, error) {
	if a.holds(ctx, root) {
		return true, nil
	}
	now, err := analyse(ctx, root, a.Name, keep, f, nil)
	if err != nil || now.Digest() != a.Digest() {
		return false, err
	}
	// The build does not read git's list of files, which changes with each commit.
	read := slices.DeleteFunc(slices.Clone(now.rests), func(q question) bool { return q.kind == "own" })
	return began.IsZero() || areOlder(stamps(ctx, root, read), began), nil
}

// stamp is what the file system says of a file without its content, and is empty where there is none. The
// kernel sets the time changed at each change of the content, and no program can set it back.
type stamp struct {
	device, inode uint64
	size          int64
	changed       time.Time
}

func stampOf(info os.FileInfo) stamp {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return stamp{}
	}
	return stamp{device: uint64(st.Dev), inode: st.Ino, size: st.Size, changed: time.Unix(st.Ctim.Unix())}
}

func (s stamp) String() string {
	return fmt.Sprint(s.device, " ", s.inode, " ", s.size, " ", s.changed.UnixNano())
}

// stamps gives a stamp for each file and directory of these questions, and for what a link at that place
// is as well. The variables of a process do not change, so they have none.
func stamps(ctx context.Context, root string, questions []question) map[string]stamp {
	out := map[string]stamp{}
	add := func(name string) {
		if !filepath.IsAbs(name) {
			name = filepath.Join(root, name)
		}
		out[name], out[name+" itself"] = stamp{}, stamp{}
		if info, err := os.Stat(name); err == nil {
			out[name] = stampOf(info)
		}
		if info, err := os.Lstat(name); err == nil {
			out[name+" itself"] = stampOf(info)
		}
	}
	for _, q := range questions {
		switch {
		case q.kind == "file" || q.kind == "dir":
			add(q.of)
		case q.kind == "program":
			at, err := exec.LookPath(q.of)
			if err == nil {
				add(at)
			}
			out[q.of+" is "+at] = stamp{}
		case q.kind == "own" && q.of == kindHeads:
			for _, name := range testFiles(root, q.name) {
				add(filepath.Join(q.name, name))
			}
		case q.kind == "own" && q.of == kindNames:
			for _, file := range indexFiles(ctx, q.name) {
				add(file)
				// Each git status makes a lock file in this directory, so its times say nothing.
				if info, err := os.Stat(file); err == nil && info.IsDir() {
					same := stampOf(info)
					same.size, same.changed = 0, time.Time{}
					out[file], out[file+" itself"] = same, same
				}
			}
		}
	}
	return out
}

// indexFiles are the files in which git keeps the list of the files that the repository around dir tracks,
// or none where there is no repository.
func indexFiles(ctx context.Context, dir string) []string {
	out, err := command(ctx, dir, "git", "rev-parse", "--path-format=absolute", "--git-path", "index", "--show-toplevel")
	if err != nil {
		return nil
	}
	index, top, _ := strings.Cut(out, "\n")
	return []string{index, filepath.Join(top, ".git")}
}

// names answers for the list of the files that the repository around dir tracks.
func names(ctx context.Context, dir string) full {
	files := indexFiles(ctx, dir)
	list, err := analysis.RepositoryNames(ctx, dir)
	if err != nil || files == nil {
		return full{Answer: "there is no list of the repository's files", Complete: "nothing says what would bring one"}
	}
	rests := []question{{kind: "variable", of: "GIT_DIR"}, {kind: "variable", of: "GIT_WORK_TREE"}, {kind: "variable", of: "GIT_INDEX_FILE"}, {kind: "program", of: "git"}}
	for _, file := range files {
		rests = append(rests, question{kind: "file", of: file})
	}
	return full{Answer: list, RestsOn: rests, Complete: true}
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

// restsOn lists what the analysis of a binary looked at, and says why the list is not complete, where it is
// not. A file that a build constraint leaves out is on it, because an edit can bring it in, and so is
// the directory of each package, because a new file can. Of the test files that the build does not compile it rests on their
// heads alone (heads). Which modules there are is fixed by go.sum, as long as nobody edits their go.mod files in the cache (sums). The
// other files of the module cache and of the standard library have questions of their own (importedBy).
func restsOn(ctx context.Context, root string, b *analysis.Binary, settings map[string]string) (rests []question, complete any, err error) {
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
		if strings.HasSuffix(file, ".sum") && exists(file) {
			rest(own(kindSums, within(root, file)))
		}
		if filepath.Base(file) == "modules.txt" {
			// Without that file too, the go command takes all modules from a vendor directory once there is one.
			add("file", filepath.Dir(file))
		}
	}
	// The go command looks for a module and for a workspace in the directory it runs in and in each one above it, up to
	// the first that it finds.
	upwards := func(name string) {
		for dir := root; ; dir = filepath.Dir(dir) {
			add("file", filepath.Join(dir, name))
			if _, err := os.Stat(filepath.Join(dir, name)); err == nil || dir == filepath.Dir(dir) {
				return
			}
		}
	}
	upwards("go.mod")
	if os.Getenv("GOWORK") == "" {
		upwards("go.work")
	}
	if strings.Contains(settings["GOFLAGS"], "-modfile") {
		complete = "GOFLAGS names a module file of its own, which is not listed"
		if _, file, ok := strings.Cut(settings["GOFLAGS"], "-modfile="); ok {
			if file, _, _ = strings.Cut(file, " "); !filepath.IsAbs(file) {
				file = filepath.Join(root, file)
			}
			add("file", file)
		}
	}
	add("file", filepath.Join(settings["GOROOT"], "VERSION"))
	add("file", filepath.Join(settings["GOROOT"], "go.env"))
	for file := range knownSums() {
		add("file", filepath.Join(settings["GOROOT"], "src", filepath.FromSlash(file)))
	}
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
		rests = append(rests, own(kindNames, b.Repository))
	}
	return rests, complete, nil
}
