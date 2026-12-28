package keys

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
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

var generated = map[string]bool{"go_asm.h": true}

// unnamed stands in a preamble for the path of its file: a NUL, which no Go source holds, between
// the quotes of each #line that cgo writes. withPath puts the path there.
const unnamed = "\"\x00\""

func withPath(text []byte, path string) []byte {
	return bytes.ReplaceAll(text, []byte(unnamed), []byte(strconv.Quote(path)))
}

// preamble is the C code of a cgo file as cgo's ParseGo writes it into the files the C compiler
// reads: for each import of "C", a #line, the comment before it with the comments joined as
// commentText joins them (a block comment adds no line), and another #line, with the #cgo lines
// blanked as ProcessCgoDirectives blanks them, since the build carries them in its own flags.
// It is a function of the file's bytes and of this tool's build and of nothing else: no path, no
// setting of the go command, no file beside it. The parser is given one fixed name for that
// reason, the #line lines hold unnamed in place of the path, and a caller that wants the file's
// name in an error puts it there. exports says whether a function of the file has an //export
// line, which puts the preamble into _cgo_export.h as well.
func preamble(src []byte) (text []byte, exports bool, err error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "cgo.go", src, parser.SkipObjectResolution|parser.ParseComments)
	if err != nil {
		return nil, false, err
	}
	var out []byte
	for _, d := range f.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			exports = exports || d.Doc != nil && slices.ContainsFunc(d.Doc.List, func(c *ast.Comment) bool {
				return strings.HasPrefix(c.Text, "//export ")
			})
		case *ast.GenDecl:
			for _, s := range d.Specs {
				spec, ok := s.(*ast.ImportSpec)
				if !ok || spec.Path.Value != `"C"` {
					continue
				}
				doc := spec.Doc
				if doc == nil && len(d.Specs) == 1 {
					doc = d.Doc
				}
				if doc == nil {
					continue
				}
				out = fmt.Appendf(out, "#line %d %s\n", fset.Position(doc.Pos()).Line, unnamed)
				for _, c := range doc.List {
					if text, ok := strings.CutPrefix(c.Text, "//"); ok {
						out = append(append(out, text...), '\n')
					} else {
						out = append(out, c.Text[2:len(c.Text)-2]...)
					}
				}
				out = append(out, "\n#line 1 \"cgo-generated-wrapper\"\n"...)
			}
		}
	}
	lines := bytes.Split(out, []byte("\n"))
	for i, line := range lines {
		if rest, ok := bytes.CutPrefix(bytes.TrimSpace(line), []byte("#cgo")); ok && len(rest) > 0 && unicode.IsSpace(rune(rest[0])) {
			lines[i] = nil
		}
	}
	return bytes.Join(lines, []byte("\n")), exports, nil
}

const preambleFormat = "preamble/v3"

type preambleRecord struct {
	Format  string `json:"format"`
	Text    []byte `json:"text"`
	Exports bool   `json:"exports"`
}

// storedPreamble is preamble, made once for one file's bytes and kept under them. Nothing the C
// compiler says is kept: the compiler is asked on every run, so a header that changes, appears or
// shadows another reaches the key through a dependency list made now. What is kept is this, which
// cannot go stale, since its key holds the only thing it is made from.
func (r *run) storedPreamble(ctx context.Context, src []byte) ([]byte, bool, error) {
	key := store.Key(preambleFormat, r.e.Analyser, hashBytes(src))
	var rec preambleRecord
	if r.readRecord(ctx, key, &rec) && rec.Format == preambleFormat {
		return rec.Text, rec.Exports, nil
	}
	text, exports, err := preamble(src)
	if err != nil {
		return nil, false, err
	}
	r.keepRecord(ctx, key, preambleRecord{Format: preambleFormat, Text: text, Exports: exports})
	return text, exports, nil
}

// frame is what cgo writes around the preambles of a package in the C files the go command
// compiles: the .cgo2.c of each cgo file holds its preamble between before and after, and
// _cgo_export.h holds the preambles of the files that export a function, one after another,
// between exportBefore and exportAfter. _cgo_export.c, which includes that header, and
// _cgo_main.c are cgo's whole files. Outside the preambles these files hold no line that names
// what they come from, so those of a probe hold the same directives as a package's.
type frame struct {
	before, after, exportBefore, exportAfter, exportC, mainC []byte
}

// probe is a cgo file whose preamble joins two block comments and a line comment and holds a #cgo
// line, so that a frame is only taken where preamble writes the text cgo writes.
const probe = "package probe\n\n/*\n#cgo CFLAGS: -DTESTKEYS_PROBE\n#define TESTKEYS_PROBE 1*/\n/* + 1\n*/\n// #define TESTKEYS_LINE 1\nimport \"C\"\n\n//export TestkeysProbe\nfunc TestkeysProbe() {}\n"

// lineDirs is the expression with which cgo takes the directories out of each #line of the
// preambles it writes into _cgo_export.h (writeExportHeader).
var lineDirs = regexp.MustCompile(`(?m)^(#line\s+\d+\s+")[^"]*[/\\]([^"]*")`)

// cgoFrame runs this toolchain's cgo on probe and takes its frame. What cgo writes around a
// preamble turns on two of the flags it is given, which pick its sanitizer prologs; the frame is
// made once for each choice of them.
func (r *run) cgoFrame(ctx context.Context, flags []string) (*frame, error) {
	var sanitize []string
	for _, flag := range flags {
		if (flag == "-fsanitize=thread" || flag == "-fsanitize=memory") && !slices.Contains(sanitize, flag) {
			sanitize = append(sanitize, flag)
		}
	}
	slices.Sort(sanitize)
	key := strings.Join(sanitize, " ")
	if f, ok := r.frames[key]; ok {
		return f, nil
	}
	dir, err := os.MkdirTemp("", "testkeys-cgo-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	file, objdir := filepath.Join(dir, "probe.go"), filepath.Join(dir, "obj")+string(filepath.Separator)
	if err := os.WriteFile(file, []byte(probe), 0o644); err != nil {
		return nil, err
	}
	if err := os.Mkdir(objdir, 0o755); err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, "go", slices.Concat([]string{"tool", "cgo", "-objdir", objdir, "-importpath", "testkeys/probe", "--"}, sanitize, []string{file})...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOTOOLCHAIN=local", "CC="+r.bin.Env["CC"], "GOOS="+r.bin.Env["GOOS"], "GOARCH="+r.bin.Env["GOARCH"])
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		first, _, _ := strings.Cut(strings.TrimSpace(stderr.String()), "\n")
		return nil, fmt.Errorf("cgo does not run: %w: %s", err, first)
	}
	text, _, err := preamble([]byte(probe))
	if err != nil {
		return nil, err
	}
	f := &frame{}
	split := func(name string, part []byte) (before, after []byte, err error) {
		whole, err := os.ReadFile(filepath.Join(objdir, name))
		if err != nil {
			return nil, nil, err
		}
		if bytes.Count(whole, part) != 1 {
			return nil, nil, fmt.Errorf("the %s that cgo writes does not hold the preamble once as testkeys writes it", name)
		}
		before, after, _ = bytes.Cut(whole, part)
		return before, after, nil
	}
	if f.before, f.after, err = split("probe.cgo2.c", withPath(text, file)); err != nil {
		return nil, err
	}
	if f.exportBefore, f.exportAfter, err = split("_cgo_export.h", lineDirs.ReplaceAll(append([]byte("\n"), withPath(text, file)...), []byte("$1$2"))); err != nil {
		return nil, err
	}
	if f.exportC, err = os.ReadFile(filepath.Join(objdir, "_cgo_export.c")); err != nil {
		return nil, err
	}
	if f.mainC, err = os.ReadFile(filepath.Join(objdir, "_cgo_main.c")); err != nil {
		return nil, err
	}
	if r.frames == nil {
		r.frames = map[string]*frame{}
	}
	r.frames[key] = f
	return f, nil
}

// compiler is the C compiler of a binary, the directories it holds for the system's, and the
// flags it is asked with.
type compiler struct {
	bin    *golist.Binary
	system []string
	flags  []string
}

// keepPaths asks gcc to name each header by the path it found it at, inside one of its own
// directories. Without it gcc writes the path of a system header with its links resolved, which
// can lie outside each of them; such a header would join the key by its bytes and this machine's
// path. A compiler that does not take the flag is asked without it.
const keepPaths = "-fno-canonical-system-headers"

func newCompiler(bin *golist.Binary) (*compiler, error) {
	command := strings.Fields(bin.Env["CC"])
	if len(command) == 0 {
		return nil, errors.New("the go command names no C compiler to ask what that code includes")
	}
	list := func(flags ...string) (string, error) {
		cmd := exec.Command(command[0], slices.Concat(command[1:], flags, []string{"-E", "-Wp,-v", "-xc", os.DevNull})...)
		for _, kv := range os.Environ() {
			if name, _, _ := strings.Cut(kv, "="); name != "CPATH" && !strings.HasSuffix(name, "INCLUDE_PATH") {
				cmd.Env = append(cmd.Env, kv)
			}
		}
		cmd.Env = append(cmd.Env, "LC_ALL=C")
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		err := cmd.Run()
		return stderr.String(), err
	}
	c := &compiler{bin: bin, flags: []string{keepPaths}}
	listed, err := list(c.flags...)
	if err != nil {
		c.flags = nil
		if listed, err = list(); err != nil {
			return nil, fmt.Errorf("%s does not list its include directories: %w", command[0], err)
		}
	}
	flagged, err := flagDirs(command[1:])
	if err != nil {
		return nil, fmt.Errorf("%s: %w", command[0], err)
	}
	for line := range strings.SplitSeq(listed, "\n") {
		if dir, ok := strings.CutPrefix(line, " "); ok && filepath.IsAbs(dir) && !flagged[filepath.Clean(dir)] {
			c.system = append(c.system, filepath.Clean(dir))
		}
	}
	return c, nil
}

// flagDirs are the directories that include flags in the compiler's own command name. The compiler
// lists them among its include directories, and they are the build's choice, not the system's: a
// header there joins the key with its bytes as one outside every such directory does. A flag that
// names a directory this cannot read off the command (a response file, a prefix, a directory under
// the sysroot) is refused, since what it adds would be taken for the system's.
func flagDirs(args []string) (map[string]bool, error) {
	named := map[string]bool{}
	flags := []string{"-I", "-isystem", "-idirafter", "-iquote", "--include-directory-after", "--include-directory"}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case strings.HasPrefix(arg, "@"):
			return nil, fmt.Errorf("its command reads flags from %s", arg)
		case strings.HasPrefix(arg, "-iprefix"), strings.HasPrefix(arg, "-iwithprefix"):
			return nil, fmt.Errorf("its command gives an include directory by a prefix, %s", arg)
		case strings.HasPrefix(arg, "-Wp,"):
			more, err := flagDirs(strings.Split(strings.TrimPrefix(arg, "-Wp,"), ","))
			if err != nil {
				return nil, err
			}
			maps.Copy(named, more)
			continue
		case arg == "-Xpreprocessor" && i+1 < len(args):
			i++
			more, err := flagDirs(args[i : i+1])
			if err != nil {
				return nil, err
			}
			maps.Copy(named, more)
			continue
		}
		for _, flag := range flags {
			rest, ok := strings.CutPrefix(arg, flag)
			if !ok {
				continue
			}
			if strings.HasPrefix(flag, "--") {
				rest = strings.TrimPrefix(rest, "=")
			}
			if rest == "" && i+1 < len(args) {
				i++
				rest = args[i]
			}
			if strings.HasPrefix(rest, "=") || strings.HasPrefix(rest, "$SYSROOT") {
				return nil, fmt.Errorf("its command gives an include directory under the sysroot, %s", rest)
			}
			if rest != "" {
				named[filepath.Clean(rest)] = true
			}
			break
		}
	}
	return named, nil
}

// unit is one file the go command gives the C compiler for a package. file names it in keys and
// reasons, and path is the file the compiler reads: the file itself, or one that cgo writes for
// it, made in objdir. Every file of a cgo package has objdir on its include path, after the
// preprocessor flags, as the go command gives each its own, so that _cgo_export.h is found there.
type unit struct {
	st                 *pkgState
	file, path, objdir string
	reads              []string
	err                error
}

func (r *run) reads(c *compiler, u *unit) ([]string, error) {
	pkg := u.st.pkg
	cpp := slices.Concat(strings.Fields(c.bin.Env["CGO_CPPFLAGS"]), pkg.CPPFlags)
	if u.objdir != "" {
		cpp = append(cpp, "-I", u.objdir)
	}
	command, language, flags := c.bin.Env["CC"], "c", slices.Concat(cpp, strings.Fields(c.bin.Env["CGO_CFLAGS"]), pkg.CFlags)
	switch strings.ToLower(filepath.Ext(u.path)) {
	case ".cc", ".cpp", ".cxx", ".mm":
		command, language = c.bin.Env["CXX"], "c++"
		flags = slices.Concat(cpp, strings.Fields(c.bin.Env["CGO_CXXFLAGS"]), pkg.CXXFlags)
		if strings.EqualFold(filepath.Ext(u.path), ".mm") {
			language = "objective-c++"
		}
	case ".m":
		language = "objective-c"
	case ".s", ".sx":
		language = "assembler-with-cpp"
	}
	args := strings.Fields(command)
	if len(args) == 0 {
		return nil, errors.New("the go command names no compiler for it")
	}
	if command == c.bin.Env["CC"] {
		args = append(args, c.flags...)
	}
	args = append(args, "-M", "-MG", "-MT", "reads", "-I", pkg.Dir)
	args = append(append(args, c.bin.GCCFlags...), flags...)
	cmd := exec.Command(args[0], append(args[1:], "-x", language, u.path)...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		first, _, _ := strings.Cut(strings.TrimSpace(strings.ReplaceAll(stderr.String(), u.path, filepath.Base(u.file))), "\n")
		return nil, fmt.Errorf("%w: %s", err, first)
	}
	_, list, _ := strings.Cut(string(out), ":")
	var found []string
	for _, word := range dependencyWords(list) {
		// What objdir holds is made here from the preambles of the package and cgo's frame, which
		// the module and the toolchain fix, so it names no file of its own in a key.
		if word != u.path && (u.objdir == "" || !within(filepath.Clean(word), filepath.Clean(u.objdir))) {
			found = append(found, word)
		}
	}
	return found, nil
}

// cgoUnits writes into a new objdir what cgo writes for the C compiler from the package's cgo
// files: a .cgo2.c for each, _cgo_export.h with the preambles of those that export a function,
// and _cgo_export.c and _cgo_main.c, which the go command compiles too. root is to be removed.
func (r *run) cgoUnits(ctx context.Context, st *pkgState) (units []*unit, root string, err error) {
	pkg := st.pkg
	f, err := r.cgoFrame(ctx, slices.Concat(strings.Fields(r.bin.Env["CGO_CPPFLAGS"]), pkg.CPPFlags, strings.Fields(r.bin.Env["CGO_CFLAGS"]), pkg.CFlags))
	if err != nil {
		return nil, "", err
	}
	if root, err = os.MkdirTemp("", "testkeys-cgo-"); err != nil {
		return nil, "", err
	}
	objdir := filepath.Join(root, "b001") + string(filepath.Separator)
	if err := os.Mkdir(objdir, 0o755); err != nil {
		return nil, root, err
	}
	write := func(file, name string, parts ...[]byte) error {
		path := filepath.Join(objdir, name)
		if err := os.WriteFile(path, slices.Concat(parts...), 0o644); err != nil {
			return err
		}
		if file != "" {
			units = append(units, &unit{st: st, file: file, path: path, objdir: objdir})
		}
		return nil
	}
	var exported []byte
	for _, file := range pkg.CgoFiles {
		src, err := os.ReadFile(file)
		if err != nil {
			return nil, root, err
		}
		text, exports, err := r.storedPreamble(ctx, src)
		if err != nil {
			return nil, root, fmt.Errorf("%s: %w", filepath.Base(file), err)
		}
		text = withPath(text, file)
		if err := write(file, strings.TrimSuffix(filepath.Base(file), ".go")+".cgo2.c", f.before, text, f.after); err != nil {
			return nil, root, err
		}
		if exports {
			exported = append(append(exported, '\n'), text...)
		}
	}
	// go/build leaves out every file whose name begins with an underscore, so these two names
	// are no file of the package.
	if err := write("", "_cgo_export.h", f.exportBefore, lineDirs.ReplaceAll(exported, []byte("$1$2")), f.exportAfter); err != nil {
		return nil, root, err
	}
	if err := write(filepath.Join(pkg.Dir, "_cgo_export.c"), "_cgo_export.c", f.exportC); err != nil {
		return nil, root, err
	}
	if err := write(filepath.Join(pkg.Dir, "_cgo_main.c"), "_cgo_main.c", f.mainC); err != nil {
		return nil, root, err
	}
	return units, root, nil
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

// isCompiled says whether the go command gives this file of a package to a compiler. The names
// are those of fileListForExt in go/build, less the headers, which are read through the includes
// that name them, and less the kinds that leave the binary no key at all (isUnread). .S and .sx
// are preprocessed assembly, which go/build puts in the package's list for a package with a cgo
// file alone, where gcc compiles them.
func isCompiled(file string) bool {
	switch strings.ToLower(filepath.Ext(file)) {
	case ".s", ".sx", ".c", ".cc", ".cpp", ".cxx", ".m", ".mm":
		return true
	}
	return false
}

// goAssembly says whether the go command gives an assembly file of a cgo package to Go's assembler
// rather than to gcc: in runtime/cgo, the files whose names do not begin with gcc_, since "gcc only
// gets the gcc_* files" there (cmd/go/internal/work/exec.go).
func goAssembly(pkg *golist.Package, file string) bool {
	switch strings.ToLower(filepath.Ext(file)) {
	case ".s", ".sx":
		return pkg.Std && pkg.Path == "runtime/cgo" && !strings.HasPrefix(filepath.Base(file), "gcc_")
	}
	return false
}

func within(path, dir string) bool { return strings.HasPrefix(path, dir+string(filepath.Separator)) }

func (r *run) preprocess(ctx context.Context) error {
	var units []*unit
	var compiled []*pkgState
	others := map[*pkgState][]string{}
	var audited []*pkgState
	unfollowed := func(st *pkgState, reason string) {
		if r.unfollowed == "" {
			r.unfollowed = st.pkg.Path + " " + reason
		}
	}
	for _, st := range r.states {
		// The C code of the standard library is compiled with the flags and the environment of
		// the build, as a dependency's is. Its Go assembly is not C, and Bazel builds it with a
		// toolchain of its own.
		if st.pkg.Own || st.pkg.Std && (len(st.pkg.CgoFiles) == 0 || r.e.BazelRoot != "") {
			continue
		}
		for _, file := range slices.Concat(st.pkg.CgoFiles, st.pkg.Others) {
			cgo := slices.Contains(st.pkg.CgoFiles, file)
			if !cgo && (!isCompiled(file) || goAssembly(st.pkg, file)) {
				continue
			}
			if r.e.BazelRoot != "" || len(st.pkg.CgoFiles) == 0 && strings.EqualFold(filepath.Ext(file), ".s") {
				audited = append(audited, st)
				break
			}
			if _, ok := others[st]; !ok {
				compiled = append(compiled, st)
				others[st] = nil
			}
			if !cgo {
				others[st] = append(others[st], file)
			}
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
	if len(compiled) > 0 {
		var err error
		if c, err = newCompiler(r.bin); err != nil {
			unfollowed(compiled[0], "compiles C, and "+err.Error())
			return nil
		}
	}
	for _, st := range compiled {
		objdir := ""
		if len(st.pkg.CgoFiles) > 0 {
			made, root, err := r.cgoUnits(ctx, st)
			if root != "" {
				defer os.RemoveAll(root)
			}
			if err != nil {
				unfollowed(st, "compiles C, and testkeys cannot write what cgo writes for it: "+err.Error())
				continue
			}
			units = append(units, made...)
			objdir = made[0].objdir
		}
		for _, file := range others[st] {
			units = append(units, &unit{st: st, file: file, path: file, objdir: objdir})
		}
	}
	sem := make(chan struct{}, runtime.GOMAXPROCS(0))
	var wg sync.WaitGroup
	for _, u := range units {
		sem <- struct{}{}
		wg.Go(func() {
			defer func() { <-sem }()
			u.reads, u.err = r.reads(c, u)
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
			case within(read, r.root(u.st.pkg)):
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
	// Each compiled file is named with the headers it reads, in the order the compiler listed
	// them. One list for the whole binary would not do: a file can move to a header that another
	// file of the package reads already, and two files can trade headers with no list changing.
	for _, u := range units {
		if u.err != nil {
			continue
		}
		r.compiled = append(r.compiled, compiledKey(u.st.pkg, r.root(u.st.pkg), u.file, u.reads))
	}
	return nil
}

// root is the directory whose headers a package reads as its own: those of its module, which the
// module's checksum fixes, or for the standard library those of the toolchain, which its version
// fixes.
func (r *run) root(pkg *golist.Package) string {
	if pkg.Std {
		return filepath.Join(r.bin.GOROOT, "src")
	}
	return pkg.Root
}

// compiledKey names one compiled file of a dependency with the headers it reads: a header under
// root, the package's own, by its path there, never by this machine's path, so that two machines
// make one key, and any other by the path it was read at, whose bytes are in the key beside this.
// The parts are hashed rather than joined, since a file name may hold any character that a join
// would use to part them, and two lists that read as one would hide a change.
func compiledKey(pkg *golist.Package, root, file string, reads []string) string {
	inModule := func(path string) (string, bool) {
		rel, ok := strings.CutPrefix(filepath.Clean(path), root+string(filepath.Separator))
		return filepath.ToSlash(rel), ok
	}
	name, _ := inModule(file)
	parts := []string{"reads/v1", pkg.Module, pkg.ID, name}
	for _, read := range reads {
		if name, ok := inModule(read); ok {
			parts = append(parts, "module", name)
		} else if filepath.IsAbs(read) {
			parts = append(parts, "read", filepath.Clean(read))
		}
	}
	return store.Key(parts...)
}
