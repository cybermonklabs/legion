package keys

import (
	"bytes"
	"context"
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

	"github.com/sjawhar/legion/tools/incremental/gotests/testkeys/internal/golist"
	"github.com/sjawhar/legion/tools/incremental/gotests/testkeys/internal/store"
)

var asmReadsFile = regexp.MustCompile(`\.inc(?:bin|lude)\b`)

var generated = map[string]bool{"go_asm.h": true, "_cgo_export.h": true}

// Preamble is the C code of a cgo file: the comment before its import of "C", without the #cgo
// lines, which the build carries in its own flags. It is a function of the file's bytes and of
// this tool's build and of nothing else: no path, no setting of the go command, no file beside
// it. The parser is given one fixed name for that reason, and a caller that wants the file's
// name in an error puts it there.
func Preamble(src []byte) ([]byte, error) {
	f, err := parser.ParseFile(token.NewFileSet(), "cgo.go", src, parser.ImportsOnly|parser.ParseComments)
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

const preambleFormat = "preamble/v2"

type preambleRecord struct {
	Format string `json:"format"`
	Text   []byte `json:"text"`
}

// storedPreamble is Preamble, made once for one file's bytes and kept under them. Nothing the C
// compiler says is kept: the compiler is asked on every run, so a header that changes, appears or
// shadows another reaches the key through a dependency list made now. What is kept is this, which
// cannot go stale, since its key holds the only thing it is made from.
func (r *run) storedPreamble(ctx context.Context, src []byte) ([]byte, error) {
	key := store.Key(preambleFormat, r.e.Analyser, hashBytes(src))
	var rec preambleRecord
	if r.readRecord(ctx, key, &rec) && rec.Format == preambleFormat {
		return rec.Text, nil
	}
	text, err := Preamble(src)
	if err != nil {
		return nil, err
	}
	r.keepRecord(ctx, key, preambleRecord{Format: preambleFormat, Text: text})
	return text, nil
}

type compiler struct {
	bin    *golist.Binary
	system []string
}

func newCompiler(bin *golist.Binary) (*compiler, error) {
	command := strings.Fields(bin.Env["CC"])
	if len(command) == 0 {
		return nil, errors.New("the go command names no C compiler to ask what that code includes")
	}
	cmd := exec.Command(command[0], append(command[1:], "-E", "-Wp,-v", "-xc", os.DevNull)...)
	for _, kv := range os.Environ() {
		if name, _, _ := strings.Cut(kv, "="); name != "CPATH" && !strings.HasSuffix(name, "INCLUDE_PATH") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	cmd.Env = append(cmd.Env, "LC_ALL=C")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("%s does not list its include directories: %w", command[0], err)
	}
	c := &compiler{bin: bin}
	for line := range strings.SplitSeq(stderr.String(), "\n") {
		if dir, ok := strings.CutPrefix(line, " "); ok && filepath.IsAbs(dir) {
			c.system = append(c.system, filepath.Clean(dir))
		}
	}
	return c, nil
}

func (r *run) reads(ctx context.Context, c *compiler, pkg *golist.Package, file string) ([]string, error) {
	command, language, flags := c.bin.Env["CC"], "c", slices.Concat(strings.Fields(c.bin.Env["CGO_CPPFLAGS"]), pkg.CPPFlags,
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
	case ".s", ".sx":
		language = "assembler-with-cpp"
	}
	args := strings.Fields(command)
	if len(args) == 0 {
		return nil, errors.New("the go command names no compiler for it")
	}
	var text []byte
	if filepath.Ext(file) == ".go" {
		src, err := os.ReadFile(file)
		if err != nil {
			return nil, err
		}
		if text, err = r.storedPreamble(ctx, src); err != nil {
			return nil, fmt.Errorf("%s: %w", filepath.Base(file), err)
		}
	}
	return Includes(slices.Concat(args, []string{"-I", pkg.Dir}, c.bin.GCCFlags, flags), language, file, text)
}

// Includes lists what the compiler reads for a source file besides that file. command is the compiler with its flags. Of a Go
// file it compiles text, which is its Preamble.
func Includes(command []string, language, file string, text []byte) ([]string, error) {
	name := file
	if filepath.Ext(file) == ".go" {
		dir, err := os.MkdirTemp("", "testkeys-")
		if err != nil {
			return nil, err
		}
		defer os.RemoveAll(dir)
		name = filepath.Join(dir, "preamble.c")
		if err := os.WriteFile(name, text, 0o644); err != nil {
			return nil, err
		}
	}
	cmd := exec.Command(command[0], slices.Concat(command[1:], []string{"-M", "-MG", "-MT", "reads", "-x", language, name})...)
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
			u.reads, u.err = r.reads(ctx, c, u.st.pkg, u.file)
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
				if !u.st.pkg.Own {
					u.st.pkg.Reads = append(u.st.pkg.Reads, read)
				}
			case slices.ContainsFunc(c.system, func(dir string) bool { return within(read, dir) }):
				u.st.pkg.Reads = append(u.st.pkg.Reads, read)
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
				u.st.pkg.Reads = append(u.st.pkg.Reads, read)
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
		r.compiled = append(r.compiled, compiledKey(u.st.pkg, u.file, u.reads))
	}
	return nil
}

// compiledKey names one compiled file of a dependency with the headers it reads: a header of the
// file's own module by its path inside the module, never by this machine's path, so that two
// machines make one key, and any other by the path it was read at, whose bytes are in the key
// beside this. The parts are hashed rather than joined, since a file name may hold any character
// that a join would use to part them, and two lists that read as one would hide a change.
func compiledKey(pkg *golist.Package, file string, reads []string) string {
	inModule := func(path string) (string, bool) {
		rel, ok := strings.CutPrefix(filepath.Clean(path), pkg.Root+string(filepath.Separator))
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
