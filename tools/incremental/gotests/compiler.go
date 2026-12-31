package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"debug/elf"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"

	"github.com/sjawhar/legion/tools/incremental/gotests/testkeys/analysis"
)

// What compiles the code of C in a test binary decides what the binary is, as its sources do. The go command knows a compiler
// only by the version that it says, and no header outside the module. So each test of a binary with code of C rests on one more
// thing: which programs the compiler is made of, and what it reads for each package that is not the project's, all by their
// content. That is one more line of how the binary is built (kindBuild). The way to the programs is that of Lean's plug-in
// (tools/incremental/lean/src/native/cc.rs).

// compiler is what compiles the C of a binary, with what that rests on.
type compiler struct {
	// Programs is the digest of the programs, and Says the name of each compiler with the version that the go command reads.
	Programs string `json:"programs"`
	Says     string `json:"says"`
	// Packages has the digest of what the programs read for each package with code of C.
	Packages map[string]string `json:"packages"`
	// Headers are the directories in which each of the compilers looks for headers, those that are not there among them.
	Headers [][]string        `json:"headers"`
	Rests   []question        `json:"rests"`
	Stamps  map[string]string `json:"stamps"`
}

// digest is of all that is told of the compiler.
func (c *compiler) digest() string {
	parts := []string{c.Programs}
	for _, name := range slices.Sorted(maps.Keys(c.Packages)) {
		parts = append(parts, name, c.Packages[name])
	}
	return digest(parts...)
}

// compilerOf gives the compiler of a binary, or nil where the binary holds no C.
func compilerOf(ctx context.Context, root, keep string, b *analysis.Binary, settings map[string]string, f flags) (*compiler, error) {
	var own []string
	var foreign []*analysis.Package
	more := false
	for _, p := range b.Packages {
		if len(p.CgoFiles) == 0 {
			continue
		}
		if p.Std {
			own = append(own, p.Path)
		} else {
			foreign = append(foreign, p)
		}
		more = more || slices.ContainsFunc(p.Others, func(file string) bool { return languageOf(file) == "c++" })
	}
	if len(own)+len(foreign) == 0 {
		return nil, nil
	}
	l := &looking{ctx: ctx, root: root, settings: settings, stamps: map[string]string{}, sums: map[string]string{}}
	c, err := l.kept(keep, fmt.Sprint("programs ", more), func(l *looking) (*compiler, error) { return l.find(more) })
	if err != nil {
		return nil, err
	}
	for _, name := range own {
		one, err := l.kept(keep, fmt.Sprint(name, f), func(l *looking) (*compiler, error) { return l.reads(c, name, f) })
		if err != nil {
			return nil, err
		}
		c.Packages[name] = one.Packages[name]
	}
	for _, p := range foreign {
		var sums []string
		for _, file := range p.Reads {
			lists := c.Headers
			if p.Root != "" && strings.HasPrefix(file, p.Root+"/") {
				// The compiler looks in the directories of the module before it does in these, and the answers about them have the names there
				// (importedBy).
				lists = nil
			}
			sum, err := l.header(file, lists)
			if err != nil {
				return nil, err
			}
			sums = append(sums, file, sum)
		}
		c.Packages[p.Dir] = digest(sums...)
	}
	c.Rests, c.Stamps = l.rests, l.stamps
	return c, nil
}

// languageOf names the language of a file that the go command gives to the C compiler, or nothing for another file. The Go
// assembler takes each .s file of Go's own packages.
func languageOf(file string) string {
	switch filepath.Ext(file) {
	case ".go", ".c":
		return "c"
	case ".S", ".sx":
		return "assembler-with-cpp"
	case ".cc", ".cpp", ".cxx", ".mm":
		return "c++"
	}
	return ""
}

// steering are the variables that lead the compiler to other programs and files, besides the settings of the go command.
var steering = []string{"COMPILER_PATH", "GCC_EXEC_PREFIX", "LD_LIBRARY_PATH", "LIBRARY_PATH", "CPATH", "C_INCLUDE_PATH", "CPLUS_INCLUDE_PATH"}

// kept gives what look finds, which name says. While no file that it rests on has another stamp, it is that of keep, where an
// earlier look left it. What it rests on counts for l too.
func (l *looking) kept(keep, name string, look func(*looking) (*compiler, error)) (*compiler, error) {
	made, err := analysis.Version()
	if err != nil {
		return nil, err
	}
	one := &looking{ctx: l.ctx, root: l.root, settings: l.settings, stamps: map[string]string{}, sums: map[string]string{}}
	of := []string{made, l.root, name}
	for _, variable := range []string{"CC", "CXX", "CGO_CPPFLAGS", "CGO_CFLAGS", "CGO_CXXFLAGS", "CGO_LDFLAGS", "GOROOT", "GOVERSION"} {
		of = append(of, l.settings[variable])
	}
	for _, variable := range steering {
		one.ask("variable", variable)
		of = append(of, os.Getenv(variable))
	}
	// What the loader finds for a program of the compiler, besides the libraries that it finds now.
	one.ask("file", "/etc/ld.so.cache")
	one.ask("file", "/etc/ld.so.preload")
	for _, dir := range filepath.SplitList(os.Getenv("LD_LIBRARY_PATH")) {
		one.ask("dir", dir)
	}
	file := filepath.Join(keep, "compiler-"+digest(of...)+".json")
	c := &compiler{}
	if data, err := os.ReadFile(file); keep == "" || err != nil || json.Unmarshal(data, c) != nil || c.replaced(l.ctx, l.root) != "" {
		if c, err = look(one); err != nil {
			return nil, err
		}
		c.Rests, c.Stamps = one.rests, one.stamps
		if keep != "" {
			data, err := json.Marshal(c)
			if err != nil {
				return nil, err
			}
			if err := writeWhole(file, data); err != nil {
				return nil, err
			}
		}
	}
	for _, q := range c.Rests {
		if !slices.Contains(l.rests, q) {
			l.rests = append(l.rests, q)
		}
	}
	maps.Copy(l.stamps, c.Stamps)
	return c, nil
}

// replaced names a program or a file that is not as it was before it was read, or nothing where each still is.
func (c *compiler) replaced(ctx context.Context, root string) string {
	now := stamps(ctx, root, c.Rests)
	for name, was := range c.Stamps {
		if is, there := now[name]; !there || is.String() != was {
			name, _, _ = strings.Cut(strings.TrimSuffix(name, " itself"), " is ")
			return name
		}
	}
	return ""
}

func digest(parts ...string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join(parts, "\x00"))))
}

// writeWhole writes a file that another process sees with all of this content or not at all.
func writeWhole(file string, data []byte) error {
	new, err := os.CreateTemp(filepath.Dir(file), ".new-")
	if err != nil {
		return err
	}
	_, err = new.Write(data)
	return errors.Join(err, new.Close(), os.Rename(new.Name(), file))
}

// looking collects what a compiler is made of. The stamp of a file is taken before the file is read.
type looking struct {
	ctx      context.Context
	root     string
	settings map[string]string
	rests    []question
	stamps   map[string]string
	sums     map[string]string
}

func (l *looking) ask(kind, of string) {
	q := question{kind: kind, of: within(l.root, of)}
	if !slices.Contains(l.rests, q) {
		l.rests = append(l.rests, q)
		for name, s := range stamps(l.ctx, l.root, []question{q}) {
			l.stamps[name] = s.String()
		}
	}
}

// find finds the programs of the C compiler, and of the one for C++ where there is more than C.
func (l *looking) find(more bool) (*compiler, error) {
	cc, err := l.compiler("CC", "CGO_CFLAGS", "c")
	if err != nil {
		return nil, err
	}
	c := &compiler{Programs: cc.sum, Says: cc.says, Headers: [][]string{cc.headers}, Packages: map[string]string{}}
	if more {
		cxx, err := l.compiler("CXX", "CGO_CXXFLAGS", "c++")
		if err != nil {
			return nil, err
		}
		c.Programs, c.Says, c.Headers = digest(cc.sum, cxx.sum), cc.says+"\n"+cxx.says, append(c.Headers, cxx.headers)
	}
	return c, nil
}

// driver is one compiler: its command, what it says, the digest of its programs, and the directories in which it looks for
// headers, those that are not there among them.
type driver struct {
	command   []string
	says, sum string
	headers   []string
}

// compiler finds the programs of the compiler that this setting names, with the flags of the other setting.
func (l *looking) compiler(setting, flags, language string) (*driver, error) {
	d := &driver{command: strings.Fields(l.settings[setting])}
	if len(d.command) == 0 || strings.ContainsAny(l.settings[setting], `'"\`) {
		return nil, fmt.Errorf("nobody can tell which program the setting %s=%s starts", setting, l.settings[setting])
	}
	l.ask("program", d.command[0])
	at, err := exec.LookPath(d.command[0])
	if err != nil {
		return nil, fmt.Errorf("the C compiler %s is not there", d.command[0])
	}
	sum, err := l.program(at)
	if err != nil {
		return nil, err
	}
	parts := []string{sum}
	// These flags can lead to another linker or to other directories.
	asked := slices.Concat(d.command, strings.Fields(l.settings["CGO_CPPFLAGS"]), strings.Fields(l.settings[flags]), strings.Fields(l.settings["CGO_LDFLAGS"]))
	said, err := l.says(asked, "-###", "-x", language, "-")
	if err != nil {
		return nil, err
	}
	d.says = d.command[0] + ": " + versionIn(said)
	places, err := l.says(asked, "-print-search-dirs")
	if err != nil {
		return nil, err
	}
	_, list, _ := strings.Cut(places, "\nprograms: =")
	list, _, _ = strings.Cut(list, "\n")
	own := filepath.SplitList(list)
	starts, linkers := 0, []string{"real-ld", "collect-ld", "ld", "lto1"}
	machine, err := l.says(asked, "-dumpmachine")
	if err != nil {
		return nil, err
	}
	for line := range strings.Lines(said) {
		// A line that begins with a space is a command that the compiler would run.
		words := strings.Fields(line)
		if !strings.HasPrefix(line, " ") || len(words) == 0 || words[0] == "(in-process)" {
			continue
		}
		starts++
		for i := range words {
			words[i] = strings.TrimPrefix(strings.Trim(words[i], `"`), "-plugin-opt=")
		}
		names := words[:1]
		if !filepath.IsAbs(words[0]) {
			// Some gcc say as, and first look for one with the name of the machine before it.
			names = []string{words[0], strings.TrimSpace(machine) + "-" + words[0]}
		}
		for _, name := range names {
			if sum, err = l.started(name, own); err != nil {
				return nil, err
			}
			parts = append(parts, sum)
		}
		for _, word := range words[1:] {
			if flavor, chosen := strings.CutPrefix(word, "-fuse-ld="); chosen {
				linkers = append(linkers, "ld."+flavor)
			}
			if !filepath.IsAbs(word) {
				continue
			}
			if info, err := os.Stat(word); err != nil || !info.Mode().IsRegular() {
				continue
			}
			if sum, err = l.content(word); err != nil {
				return nil, err
			}
			parts = append(parts, sum)
		}
	}
	if starts == 0 {
		return nil, fmt.Errorf("the C compiler %s does not say which programs it starts", at)
	}
	if strings.Contains(said, "\nCOLLECT_GCC=") {
		// What CC names can start the compiler in its turn, as ccache does. The first program that gcc starts sees gcc.
		self, err := os.Executable()
		if err != nil {
			return nil, err
		}
		real, err := l.says(asked, "-wrapper", self+",parent", "-E", "-x", language, "-")
		if err != nil {
			return nil, err
		}
		if sum, err = l.program(strings.TrimSpace(real)); err != nil {
			return nil, err
		}
		parts = append(parts, sum)
		// collect2 runs one of the linkers, and with -flto the linker has lto1 compile.
		for _, linker := range linkers {
			if sum, err = l.started(linker, own); err != nil {
				return nil, err
			}
			parts = append(parts, linker, sum)
		}
	}
	// Beside the directories of its libraries, gcc also looks for a file specs in one of its programs, by which it does other things.
	for _, dir := range own {
		at := filepath.Join(dir, "specs")
		if !exists(at) {
			l.ask("file", at)
			continue
		}
		if sum, err = l.content(at); err != nil {
			return nil, err
		}
		parts = append(parts, "specs", sum)
	}
	_, list, _ = strings.Cut(places, "\nlibraries: =")
	list, _, _ = strings.Cut(list, "\n")
	if sum, err = l.linked(filepath.SplitList(list)); err != nil {
		return nil, err
	}
	d.sum = digest(append(parts, sum)...)
	said, err = l.says(asked, "-E", "-v", "-x", language, "-")
	if err != nil {
		return nil, err
	}
	inside := false
	for line := range strings.Lines(said) {
		dir, missing := strings.CutPrefix(strings.TrimSpace(line), `ignoring nonexistent directory "`)
		switch {
		case strings.HasSuffix(dir, "search starts here:"):
			inside = true
		case dir == "End of search list.":
			inside = false
		case (missing || inside) && filepath.IsAbs(dir):
			d.headers = append(d.headers, filepath.Clean(strings.TrimSuffix(dir, `"`)))
		}
	}
	return d, nil
}

// says gives all that the compiler prints for these arguments.
func (l *looking) says(command []string, args ...string) (string, error) {
	cmd := exec.CommandContext(l.ctx, command[0], slices.Concat(command[1:], args)...)
	cmd.Dir, cmd.Env, cmd.SysProcAttr = l.root, append(os.Environ(), "LC_ALL=C"), endWithUs()
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("the C compiler %s %s: %w\n%s", command[0], args[0], err, out)
	}
	return string(out), nil
}

// versionIn is the line by which the go command knows a compiler (gccToolID in cmd/go/internal/work/buildid.go).
func versionIn(said string) string {
	for line := range strings.Lines(said) {
		words := strings.Fields(line)
		for i, word := range words {
			if strings.HasSuffix(word, ":") {
				break
			}
			if word == "version" && i+1 < len(words) && words[i+1][0] >= '0' && words[i+1][0] <= '9' {
				return strings.TrimSpace(line)
			}
		}
	}
	return ""
}

// started takes a program that the compiler starts: by its place, or by its name alone where none of the compiler's own
// directories has it, and then PATH leads to it. A file that comes to an earlier place takes over. The digest is empty where
// there is no such program.
func (l *looking) started(name string, own []string) (string, error) {
	var there os.FileInfo
	if filepath.IsAbs(name) {
		there, _ = os.Stat(name)
	}
	for _, dir := range own {
		at := filepath.Join(dir, filepath.Base(name))
		info, err := os.Stat(at)
		if err == nil && (!filepath.IsAbs(name) || os.SameFile(info, there)) {
			return l.program(at)
		}
		l.ask("file", at)
	}
	if filepath.IsAbs(name) {
		return l.program(name)
	}
	l.ask("program", name)
	at, err := exec.LookPath(name)
	if err != nil {
		return "", nil
	}
	return l.program(at)
}

// linkerTakes are the files that the linker takes into a program beside what the go command gives it: where a program starts, and the libraries
// that come with the compiler and with C's own library, as far as a package may name them (selfContained in golist.go). Those that the
// compiler takes for a program that can lie at any place are named too, since one can come to a directory before theirs. By a file specs in
// one of these directories gcc does other things.
var linkerTakes = func() []string {
	names := []string{"specs", "libgcc_s.so.1", "libc_nonshared.a", "crti.o", "crtn.o"}
	for _, name := range []string{"crt1", "Scrt1", "rcrt1", "gcrt1", "crtbegin", "crtbeginS", "crtbeginT", "crtend", "crtendS"} {
		names = append(names, name+".o")
	}
	for _, name := range []string{"gcc", "gcc_s", "c", "m", "dl", "pthread", "rt", "util", "resolv"} {
		names = append(names, "lib"+name+".so", "lib"+name+".a")
	}
	return names
}()

// linked is the digest of these files, each from the first of the compiler's directories that has it. A file that comes to an earlier
// place takes over.
func (l *looking) linked(dirs []string) (string, error) {
	var there, parts []string
	for _, dir := range dirs {
		if dir = filepath.Clean(dir); slices.Contains(there, dir) {
			continue
		}
		if _, err := os.Stat(dir); err != nil {
			l.ask("file", dir)
			continue
		}
		l.ask("dir", dir)
		there = append(there, dir)
	}
	for _, name := range linkerTakes {
		places := there
		if name == "libgcc_s.so.1" {
			// libgcc_s.so is a text that names it without a directory. Then the linker looks first where it runs, as the go command does.
			places = slices.Concat([]string{l.root}, there)
		}
		for _, dir := range places {
			at := filepath.Join(dir, name)
			if !exists(at) {
				if dir == l.root {
					l.ask("file", at)
				}
				continue
			}
			sum, err := l.content(at)
			if err != nil {
				return "", err
			}
			parts = append(parts, name, sum)
			break
		}
	}
	return digest(parts...), nil
}

// program is the digest of a program with the libraries that it loads. A script has none: the programs that it runs and the
// files that it reads are in its text alone, and nothing here reads that text as a shell does.
func (l *looking) program(at string) (string, error) {
	sum, err := l.content(at)
	if err != nil {
		return "", err
	}
	f, err := elf.Open(at)
	if err != nil {
		return "", fmt.Errorf("the C compiler runs %s, a script, and nobody can tell what it runs or reads", at)
	}
	defer f.Close()
	parts := []string{sum}
	for _, part := range f.Progs {
		if part.Type != elf.PT_INTERP {
			continue
		}
		loader, err := io.ReadAll(part.Open())
		if err != nil {
			return "", err
		}
		list, err := command(l.ctx, l.root, string(bytes.TrimRight(loader, "\x00")), "--list", at)
		if err != nil {
			return "", err
		}
		for line := range strings.Lines(list) {
			// Such as "libz.so.1 => /lib/libz.so.1 (0x7f…)" or "/lib64/ld-linux-x86-64.so.2 (0x7f…)".
			i := slices.IndexFunc(strings.Fields(line), filepath.IsAbs)
			if i < 0 {
				continue
			}
			if sum, err = l.content(strings.Fields(line)[i]); err != nil {
				return "", err
			}
			parts = append(parts, sum)
		}
	}
	return digest(parts...), nil
}

// content is the digest of a file.
func (l *looking) content(file string) (string, error) {
	if sum, known := l.sums[file]; known {
		return sum, nil
	}
	l.ask("file", file)
	f, err := os.Open(file)
	if err != nil {
		return "", err
	}
	defer f.Close()
	sum := sha256.New()
	if _, err := io.Copy(sum, f); err != nil {
		return "", err
	}
	l.sums[file] = fmt.Sprintf("%x", sum.Sum(nil))
	return l.sums[file], nil
}

// reads asks the compiler what it reads for each file with code of C of this package of Go's own, and gives the digest of it.
// What is below GOROOT is fixed by the version of Go.
func (l *looking) reads(c *compiler, name string, f flags) (*compiler, error) {
	out, err := command(l.ctx, l.root, "go", slices.Concat([]string{"list", "-json=Dir,CgoFiles,CFiles,SFiles,CgoCPPFLAGS,CgoCFLAGS"}, f.args(), []string{name})...)
	if err != nil {
		return nil, err
	}
	var p struct {
		Dir                                              string
		CgoFiles, CFiles, SFiles, CgoCPPFLAGS, CgoCFLAGS []string
	}
	if err := json.Unmarshal([]byte(out), &p); err != nil {
		return nil, err
	}
	command := slices.Concat(strings.Fields(l.settings["CC"]), []string{"-I", p.Dir, "-fPIC", "-pthread"}, strings.Fields(l.settings["CGO_CPPFLAGS"]), p.CgoCPPFLAGS, strings.Fields(l.settings["CGO_CFLAGS"]), p.CgoCFLAGS)
	type source struct {
		file  string
		found []string
		err   error
	}
	var sources []*source
	for _, file := range slices.Concat(p.CgoFiles, p.CFiles, p.SFiles) {
		if languageOf(file) != "" {
			sources = append(sources, &source{file: filepath.Join(p.Dir, file)})
		}
	}
	var asking sync.WaitGroup
	free := make(chan struct{}, runtime.GOMAXPROCS(0))
	for _, s := range sources {
		asking.Go(func() {
			free <- struct{}{}
			defer func() { <-free }()
			var text []byte
			if filepath.Ext(s.file) == ".go" {
				if text, s.err = os.ReadFile(s.file); s.err == nil {
					text, s.err = analysis.Preamble(text)
				}
			}
			if s.err == nil {
				s.found, s.err = analysis.Includes(command, languageOf(s.file), s.file, text)
			}
		})
	}
	asking.Wait()
	var parts []string
	for _, s := range sources {
		if s.err != nil {
			return nil, fmt.Errorf("the C compiler does not say what it reads for %s: %w", s.file, s.err)
		}
		for _, file := range s.found {
			// The go command makes a header without a directory itself.
			if !filepath.IsAbs(file) || strings.HasPrefix(filepath.Clean(file), l.settings["GOROOT"]+"/") {
				continue
			}
			sum, err := l.header(filepath.Clean(file), c.Headers[:1])
			if err != nil {
				return nil, err
			}
			parts = append(parts, sum)
		}
	}
	return &compiler{Packages: map[string]string{name: digest(parts...)}}, nil
}

// header is the digest of a header. The names in the directories that a compiler searches before the one that has it show
// whether another one comes before it.
func (l *looking) header(file string, lists [][]string) (string, error) {
	// Its own directory counts too: a header that somebody compiled beforehand takes the place of its text there.
	l.ask("dir", filepath.Dir(file))
	for _, dirs := range lists {
		of, below := foundIn(file, dirs)
		for _, dir := range dirs[:of+1] {
			l.ask("dir", dir)
			for part := range strings.SplitSeq(below, "/") {
				dir = filepath.Join(dir, part)
				if info, err := os.Stat(dir); err != nil || !info.IsDir() {
					break
				}
				l.ask("dir", dir)
			}
		}
	}
	sum, err := l.content(file)
	if err != nil {
		return "", err
	}
	if compiled := file + ".gch"; exists(compiled) {
		own, err := l.content(compiled)
		return digest(sum, own), err
	}
	return sum, nil
}

// foundIn says in which of these directories the compiler found a header, or -1, and in which directory below that one. gcc says the path
// behind a link where that is shorter, so then it is the first one through which the same file is reached.
func foundIn(file string, dirs []string) (of int, below string) {
	for of, dir := range dirs {
		if strings.HasPrefix(file, dir+"/") {
			return of, strings.TrimPrefix(strings.TrimPrefix(filepath.Dir(file), dir), "/")
		}
	}
	itself, err := os.Stat(file)
	if err != nil {
		return -1, ""
	}
	for up := filepath.Dir(file); ; up = filepath.Dir(up) {
		for of, dir := range dirs {
			if at, err := os.Stat(filepath.Join(dir, below, filepath.Base(file))); err == nil && os.SameFile(at, itself) {
				return of, below
			}
		}
		if up == filepath.Dir(up) {
			return -1, ""
		}
		below = filepath.Join(filepath.Base(up), below)
	}
}

func exists(name string) bool {
	_, err := os.Stat(name)
	return err == nil
}

// compiled is what the go command's cache holds of C, as far as this plug-in has seen it. The go command finds an object there
// again by the version that the compiler says, and by no header outside the module.
type compiled struct {
	// Plain has, for a compiler's version and a package, the digest of what the object of that name was compiled with.
	Plain map[string]string `json:"plain"`
	// Doubts is how often a build ran while a compiler was replaced. From then on no name in the cache is trusted.
	Doubts int `json:"doubts"`
}

// apart gives the settings with which the go command compiles the C of this binary once more, where its cache can hold objects
// that another compiler of the same version made, or that were made with other headers: a define that no code reads. In all
// other builds there is none, so the objects are those of go test. What another build put into the cache is taken as it is,
// as go test does.
func (c *compiler) apart(settings map[string]string) (env []string, err error) {
	if c == nil {
		return nil, nil
	}
	return env, inCache(settings, func(held *compiled) {
		again := held.Doubts > 0
		for name, sum := range c.Packages {
			name, sum = c.Says+" for "+name, digest(c.Programs, sum)
			if was, known := held.Plain[name]; known && was != sum {
				again = true
			} else if !known && held.Doubts == 0 {
				held.Plain[name] = sum
			}
		}
		if again {
			name := " -DGOTESTS_COMPILER_" + digest(fmt.Sprint(held.Doubts), c.digest())[:16]
			env = []string{"CGO_CPPFLAGS=" + strings.TrimSpace(settings["CGO_CPPFLAGS"]+name)}
		}
	})
}

// inCache changes what is known of the go command's cache, in a file beside it.
func inCache(settings map[string]string, change func(*compiled)) error {
	f, err := os.OpenFile(filepath.Join(settings["GOCACHE"], "gotests-compiled.json"), os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	data, err := io.ReadAll(f)
	if err != nil {
		return err
	}
	held := compiled{Plain: map[string]string{}}
	if len(data) > 0 && json.Unmarshal(data, &held) != nil {
		held = compiled{Plain: map[string]string{}, Doubts: 1}
	}
	change(&held)
	now, err := json.Marshal(held)
	if err != nil || bytes.Equal(now, data) {
		return err
	}
	// Where this is stopped in the middle, what stands there is no JSON.
	_, err = f.WriteAt(now, 0)
	return errors.Join(err, f.Truncate(int64(len(now))))
}

// doubted says why a binary that was just built may hold code of another compiler than c, where it may, and makes later
// builds compile all C once more.
func (c *compiler) doubted(ctx context.Context, root string, settings map[string]string) (string, error) {
	if c == nil {
		return "", nil
	}
	file := c.replaced(ctx, root)
	if file == "" {
		return "", nil
	}
	err := inCache(settings, func(held *compiled) { *held = compiled{Plain: map[string]string{}, Doubts: held.Doubts + 1} })
	return file + " changed while the test binary was built, and the C compiler runs or reads it: the binary may hold code of another one", err
}

// showParent prints which program started this one, which gcc does with -wrapper.
func showParent() error {
	at, err := os.Readlink(fmt.Sprintf("/proc/%d/exe", os.Getppid()))
	fmt.Println(at)
	return err
}
