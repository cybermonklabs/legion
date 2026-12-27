package keys

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode"

	"github.com/sjawhar/legion/tools/testkeys/internal/golist"
	"github.com/sjawhar/legion/tools/testkeys/internal/store"
)

var asmReadsFile = regexp.MustCompile(`\.inc(?:bin|lude)\b`)

var generated = map[string]bool{"go_asm.h": true, "_cgo_export.h": true}

func preamble(name string, src []byte) ([]byte, error) {
	f, err := parser.ParseFile(token.NewFileSet(), name, src, parser.ImportsOnly|parser.ParseComments)
	if err != nil {
		return nil, err
	}
	var out []byte
	for _, d := range f.Decls {
		g, ok := d.(*ast.GenDecl)
		if !ok {
			continue
		}
		for _, s := range g.Specs {
			spec, ok := s.(*ast.ImportSpec)
			if !ok {
				continue
			}
			if path, err := strconv.Unquote(spec.Path.Value); err != nil || path != "C" {
				continue
			}
			doc := spec.Doc
			if doc == nil && len(g.Specs) == 1 {
				doc = g.Doc
			}
			if doc == nil {
				continue
			}
			for _, c := range doc.List {
				text, block := strings.CutPrefix(c.Text, "/*")
				if block {
					text = strings.TrimSuffix(text, "*/")
				} else {
					text = strings.TrimPrefix(text, "//")
				}
				out = append(append(out, text...), '\n')
			}
		}
	}
	lines := bytes.Split(out, []byte("\n"))
	for i, line := range lines {
		if rest, ok := bytes.CutPrefix(bytes.TrimSpace(line), []byte("#cgo")); ok && len(rest) > 0 && unicode.IsSpace(rune(rest[0])) {
			lines[i] = nil
		}
	}
	return bytes.Join(lines, []byte("\n")), nil
}

// compiler is the C compiler of this build with what it answers about itself: the directories it
// searches for a header that no -I names, and the macros it defines. Both decide what a file
// reads, neither shows in the compiler's name, and so both are in the key of every answer about a
// file that this run stores.
type compiler struct {
	bin    *golist.Binary
	system []string
	mu     sync.Mutex
	ids    map[string]string
	fmu    sync.Mutex
	files  map[string]string
}

// probe asks one compiler what it is: its include directories, which it writes to standard error
// under -Wp,-v, its macros, which it writes to standard output under -dM, and its own bytes,
// which say what a wrapper of the same name does on a build that the probe does not. It reads
// this process's environment without the variables that add include directories of their own.
// identity hashes all three; dirs are the directories, for the caller that needs them.
func probe(command, language string) (dirs []string, identity string, err error) {
	args := strings.Fields(command)
	if len(args) == 0 {
		return nil, "", errors.New("the go command names no C compiler to ask what that code includes")
	}
	cmd := exec.Command(args[0], append(args[1:], "-E", "-Wp,-v", "-dM", "-x"+language, os.DevNull)...)
	for _, kv := range os.Environ() {
		if name, _, _ := strings.Cut(kv, "="); name != "CPATH" && !strings.HasSuffix(name, "INCLUDE_PATH") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	cmd.Env = append(cmd.Env, "LC_ALL=C")
	var buf bytes.Buffer
	cmd.Stderr = &buf
	out, err := cmd.Output()
	if err != nil {
		return nil, "", fmt.Errorf("%s does not list its include directories: %w", args[0], err)
	}
	var self []byte
	if path, err := exec.LookPath(args[0]); err == nil {
		self, _ = os.ReadFile(path)
	}
	for line := range strings.SplitSeq(buf.String(), "\n") {
		if dir, ok := strings.CutPrefix(line, " "); ok && filepath.IsAbs(dir) {
			dirs = append(dirs, filepath.Clean(dir))
		}
	}
	return dirs, hashBytes(slices.Concat(out, buf.Bytes(), self)), nil
}

func newCompiler(bin *golist.Binary) (*compiler, error) {
	dirs, id, err := probe(bin.Env["CC"], "c")
	if err != nil {
		return nil, err
	}
	return &compiler{bin: bin, system: dirs, files: map[string]string{},
		ids: map[string]string{bin.Env["CC"] + "\x00c": id}}, nil
}

// identity hashes what the compiler of this command answers about itself. A command is asked
// once in a run, as the C compiler of the build is asked in C and the C++ one in C++: a language
// the compiler may not know, such as Objective-C, is in the key by its name alone.
func (c *compiler) identity(command, language string) (string, error) {
	if strings.HasSuffix(language, "c++") {
		language = "c++"
	} else {
		language = "c"
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	name := command + "\x00" + language
	if id, ok := c.ids[name]; ok {
		return id, nil
	}
	_, id, err := probe(command, language)
	if err != nil {
		return "", err
	}
	c.ids[name] = id
	return id, nil
}

// hash is the bytes of one file the compiler read, hashed once in a run.
func (c *compiler) hash(path string) (string, error) {
	c.fmu.Lock()
	h, ok := c.files[path]
	c.fmu.Unlock()
	if ok {
		return h, nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	h = hashBytes(b)
	c.fmu.Lock()
	c.files[path] = h
	c.fmu.Unlock()
	return h, nil
}

// tool names what compiles one file of a package, beside the file's own bytes: the compiler
// command, the language it is given and the flags that the build and the package's #cgo lines add.
func (c *compiler) tool(pkg *golist.Package, file string) (command, language string, flags []string) {
	command, language, flags = c.bin.Env["CC"], "c", slices.Concat(strings.Fields(c.bin.Env["CGO_CPPFLAGS"]), pkg.CPPFlags,
		strings.Fields(c.bin.Env["CGO_CFLAGS"]), pkg.CFlags)
	switch strings.ToLower(filepath.Ext(file)) {
	case ".cc", ".cpp", ".cxx", ".mm":
		command, language = c.bin.Env["CXX"], "c++"
		flags = slices.Concat(strings.Fields(c.bin.Env["CGO_CPPFLAGS"]), pkg.CPPFlags, strings.Fields(c.bin.Env["CGO_CXXFLAGS"]), pkg.CXXFlags)
		if strings.EqualFold(filepath.Ext(file), ".mm") {
			language = "objective-c++"
		}
	case ".m":
		language = "objective-c"
	case ".s":
		language = "assembler-with-cpp"
	}
	return command, language, flags
}

func (c *compiler) reads(pkg *golist.Package, file string) ([]string, error) {
	command, language, flags := c.tool(pkg, file)
	args := strings.Fields(command)
	if len(args) == 0 {
		return nil, errors.New("the go command names no compiler for it")
	}
	name := file
	if filepath.Ext(file) == ".go" {
		src, err := os.ReadFile(file)
		if err != nil {
			return nil, err
		}
		if src, err = preamble(file, src); err != nil {
			return nil, err
		}
		dir, err := os.MkdirTemp("", "testkeys-")
		if err != nil {
			return nil, err
		}
		defer os.RemoveAll(dir)
		name = filepath.Join(dir, "preamble.c")
		if err := os.WriteFile(name, src, 0o644); err != nil {
			return nil, err
		}
	}
	args = append(args, "-M", "-MG", "-MT", "reads", "-I", pkg.Dir)
	args = append(append(args, c.bin.GCCFlags...), flags...)
	cmd := exec.Command(args[0], append(args[1:], "-x", language, name)...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		first, _, _ := strings.Cut(strings.TrimSpace(strings.ReplaceAll(stderr.String(), name, filepath.Base(file))), "\n")
		return nil, fmt.Errorf("%w: %s", err, first)
	}
	_, list, _ := strings.Cut(string(out), ":")
	var found []string
	for _, word := range dependencyWords(list) {
		if word != name {
			found = append(found, word)
		}
	}
	return found, nil
}

// readsRecord is what one compiler answered about one file: the words of its dependency list,
// with a path under the file's module root written under moduleRoot so that a machine that keeps
// its module cache elsewhere reads the record; the bytes of every file it named outside that
// module, which the run reads again before it takes the answer; and the file the answer is about,
// so that no record of another file is taken for this one.
type readsRecord struct {
	Format int               `json:"format"`
	File   string            `json:"file"`
	Source string            `json:"source"`
	Reads  []string          `json:"reads,omitempty"`
	Read   map[string]string `json:"read,omitempty"`
}

const (
	readsFormat = 2
	moduleRoot  = "\x00/"
)

// includePath are the variables of this process's environment that add directories to a
// compiler's search. The build's compiler runs read them, the probe does not, and the go command
// reports none of them, so their values are in the key of every answer; and an answer given with
// any of them set is not stored at all, since a file that later appears in one of those
// directories changes what an include finds and no file the record names would show it.
func includePath() []string {
	var out []string
	for _, kv := range os.Environ() {
		if name, _, _ := strings.Cut(kv, "="); name == "CPATH" || strings.HasSuffix(name, "INCLUDE_PATH") {
			out = append(out, kv)
		}
	}
	slices.Sort(out)
	return out
}

// keyFlags are the flags of a compile without those that only name where this run of the build
// writes: the go command makes a scratch directory for each run and maps it away in the compiled
// code, which says nothing about what a file reads, and would otherwise leave each run's answer
// under a key of its own.
func keyFlags(flags []string) []string {
	out := make([]string, 0, len(flags))
	for _, flag := range flags {
		if strings.HasPrefix(flag, "-fdebug-prefix-map=") || strings.HasPrefix(flag, "-ffile-prefix-map=") {
			continue
		}
		out = append(out, flag)
	}
	return out
}

// record is the answer to store and whether it can be stored at all. A word that is no absolute
// path is an include the compiler did not find: the answer turns on a file appearing where it
// looked, which nothing read later would show, so it is not stored. Every file outside the
// module joins the record with its bytes, which the next run reads again; the module's own files
// are fixed by its checksum, which is in the key; and a file this run cannot read leaves no
// answer to keep.
func (c *compiler) record(pkg *golist.Package, name, sum string, found []string) (readsRecord, bool) {
	rec := readsRecord{Format: readsFormat, File: name, Source: sum, Reads: make([]string, 0, len(found)), Read: map[string]string{}}
	if len(includePath()) > 0 {
		return rec, false
	}
	for _, read := range found {
		if !filepath.IsAbs(read) {
			return rec, false
		}
		clean := filepath.Clean(read)
		if rel, ok := strings.CutPrefix(clean, pkg.Root+string(filepath.Separator)); ok {
			rec.Reads = append(rec.Reads, moduleRoot+filepath.ToSlash(rel))
			continue
		}
		h, err := c.hash(clean)
		if err != nil {
			return rec, false
		}
		rec.Read[clean] = h
		rec.Reads = append(rec.Reads, read)
	}
	return rec, true
}

// unchanged says whether every file a stored answer named outside its module holds the bytes it
// held when the compiler read it. A header that another build could write, or take away, is one
// the answer turns on, so there the answer is the compiler's to give again.
func (c *compiler) unchanged(read map[string]string) bool {
	for path, sum := range read {
		if h, err := c.hash(path); err != nil || h != sum {
			return false
		}
	}
	return true
}

// cachedReads gives what one file of a dependency reads, from the store where it holds the answer
// that this compiler gave for these bytes, these flags and these files, and from the compiler
// where it does not. The key names everything but the files the compiler goes on to read: the
// tool's own build, the module with its version and checksum, the file's place in that module and
// its bytes, the language, the compiler with what it answers about itself, the include
// directories this process's environment adds, and every flag of the compile. An answer the
// compiler refused is not stored: a compiler that cannot answer leaves the binary's tests with no
// key, and a run that could not reach it must not settle that for the next.
func (r *run) cachedReads(ctx context.Context, c *compiler, pkg *golist.Package, file string) ([]string, error) {
	command, language, flags := c.tool(pkg, file)
	id, err := c.identity(command, language)
	if err != nil {
		return nil, err
	}
	src, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	rel, err := filepath.Rel(pkg.Root, file)
	if err != nil {
		return nil, err
	}
	name, sum := pkg.Module+" "+filepath.ToSlash(rel), hashBytes(src)
	parts := []string{fmt.Sprint("reads/v", readsFormat), r.e.Analyser, pkg.ID, name, sum, language, command, id, "search"}
	parts = append(parts, includePath()...)
	parts = append(parts, "flags")
	parts = append(parts, keyFlags(c.bin.GCCFlags)...)
	parts = append(parts, "cgo")
	parts = append(parts, keyFlags(flags)...)
	key := store.Key(parts...)
	if b, ok := r.get(ctx, key); ok {
		var rec readsRecord
		if json.Unmarshal(b, &rec) == nil && rec.Format == readsFormat && rec.File == name && rec.Source == sum && c.unchanged(rec.Read) {
			found := make([]string, 0, len(rec.Reads))
			for _, read := range rec.Reads {
				if rel, ok := strings.CutPrefix(read, moduleRoot); ok {
					read = filepath.Join(pkg.Root, filepath.FromSlash(rel))
				}
				found = append(found, read)
			}
			return found, nil
		}
	}
	found, err := c.reads(pkg, file)
	if err != nil {
		return nil, err
	}
	if rec, ok := c.record(pkg, name, sum, found); ok {
		if b, err := json.Marshal(rec); err == nil {
			r.put(ctx, key, b)
		}
	}
	return found, nil
}

func dependencyWords(list string) []string {
	var words []string
	var word strings.Builder
	flush := func() {
		if word.Len() > 0 {
			words = append(words, word.String())
			word.Reset()
		}
	}
	for i := 0; i < len(list); i++ {
		switch c := list[i]; {
		case c == '\\' && i+1 < len(list) && (list[i+1] == ' ' || list[i+1] == '#'):
			i++
			word.WriteByte(list[i])
		case c == '\\' && i+1 < len(list) && list[i+1] == '\n':
			i++
			flush()
		case c == '$' && i+1 < len(list) && list[i+1] == '$':
			i++
			word.WriteByte('$')
		case c == ' ' || c == '\n' || c == '\t':
			flush()
		default:
			word.WriteByte(c)
		}
	}
	flush()
	return words
}

func isCompiled(file string) bool {
	switch strings.ToLower(filepath.Ext(file)) {
	case ".s", ".c", ".cc", ".cpp", ".cxx", ".m", ".mm":
		return true
	}
	return false
}

func within(path, dir string) bool { return strings.HasPrefix(path, dir+string(filepath.Separator)) }

func (r *run) preprocess(ctx context.Context) error {
	type unit struct {
		st    *pkgState
		file  string
		reads []string
		err   error
	}
	var units []*unit
	var compiled *pkgState
	var audited []*pkgState
	unfollowed := func(st *pkgState, reason string) {
		if r.unfollowed == "" {
			r.unfollowed = st.pkg.Path + " " + reason
		}
	}
	for _, st := range r.states {
		if st.pkg.Own || st.pkg.Std {
			continue
		}
		for _, file := range slices.Concat(st.pkg.CgoFiles, st.pkg.Others) {
			if !slices.Contains(st.pkg.CgoFiles, file) && !isCompiled(file) {
				continue
			}
			if r.e.BazelRoot != "" || len(st.pkg.CgoFiles) == 0 && strings.EqualFold(filepath.Ext(file), ".s") {
				audited = append(audited, st)
				break
			}
			u := &unit{st: st, file: file}
			if compiled == nil {
				compiled = st
			}
			units = append(units, u)
		}
	}
	for _, st := range audited {
		why, err := r.audit(ctx, st)
		if err != nil {
			return err
		}
		if why != "" {
			unfollowed(st, why)
		}
	}
	var c *compiler
	if compiled != nil {
		var err error
		if c, err = newCompiler(r.bin); err != nil {
			unfollowed(compiled, "compiles C, and "+err.Error())
			return nil
		}
	}
	sem := make(chan struct{}, runtime.GOMAXPROCS(0))
	var wg sync.WaitGroup
	for _, u := range units {
		sem <- struct{}{}
		wg.Go(func() {
			defer func() { <-sem }()
			u.reads, u.err = r.cachedReads(ctx, c, u.st.pkg, u.file)
		})
	}
	wg.Wait()
	seen := map[*pkgState]map[string]bool{}
	for _, u := range units {
		if u.err != nil {
			unfollowed(u.st, "compiles "+filepath.Base(u.file)+", and the compiler cannot say what it includes: "+u.err.Error())
			continue
		}
		if seen[u.st] == nil {
			seen[u.st] = map[string]bool{}
		}
		for _, read := range u.reads {
			if !filepath.IsAbs(read) {
				if !generated[filepath.Base(read)] {
					unfollowed(u.st, "includes "+read+", which the compiler does not find")
				}
				continue
			}
			read = filepath.Clean(read)
			switch {
			case seen[u.st][read]:
			case within(read, u.st.pkg.Root):
				u.st.reads = append(u.st.reads, read)
			case slices.ContainsFunc(c.system, func(dir string) bool { return within(read, dir) }):
			default:
				info, err := os.Stat(read)
				var b []byte
				if err == nil && info.Mode().IsRegular() {
					b, err = os.ReadFile(read)
				}
				if err != nil || !info.Mode().IsRegular() {
					unfollowed(u.st, "includes "+read+", which testkeys cannot read")
					continue
				}
				r.headers[read] = hashBytes(b)
				u.st.outside = append(u.st.outside, read)
			}
			seen[u.st][read] = true
		}
	}
	for st := range seen {
		slices.Sort(st.reads)
		slices.Sort(st.outside)
	}
	return nil
}
