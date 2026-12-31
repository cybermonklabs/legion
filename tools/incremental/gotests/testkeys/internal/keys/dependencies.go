package keys

import (
	"bytes"
	"context"
	"fmt"
	"go/scanner"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/legion/tools/incremental/gotests/testkeys/internal/golist"
	"github.com/sjawhar/legion/tools/incremental/gotests/testkeys/internal/store"
)

type link struct {
	Package string `json:"package"`
	Symbol  string `json:"symbol"`
}

const linksFormat = "links/v4"

type links struct {
	Format       string   `json:"format"`
	Links        []link   `json:"links"`
	TypeListers  []string `json:"type_listers"`
	ReadsOutside []string `json:"reads_outside"`
}

var (
	linkname = regexp.MustCompile(`//go:linkname(?:std)?[ \t]+\S+[ \t]+(\S+)`)
	// A Go comment holds a directive only where it starts with one: the compiler's scanner gives
	// its pragma handler a line comment whose text begins with "go:" and nothing else
	// (cmd/compile/internal/syntax/scanner.go, lineComment).
	linknameDirective = regexp.MustCompile(`^//go:linkname(?:std)?[ \t]+\S+[ \t]+(\S+)`)
	asmSymbol         = regexp.MustCompile(`[^\s(),$<>]+·\w+`)
	asmPath           = strings.NewReplacer("·", ".", "∕", "/")
	dottedSymbol      = regexp.MustCompile(`[\w-]+\.[\w.-]+(?:/[\w.~-]+)+\.\w+`)
)

var harmlessLinks = regexp.MustCompile(`^(syscall\.\w+|` +
	`runtime\.(cputicks|entersyscall|exitsyscall|fastrand|fastrandn|getAuxv|memclrNoHeapPointers|memhash|memmove|nanotime|traceAdvance|traceClockNow|vgetrandom)|` +
	`reflect\.(ifaceE2I|makemap|mapaccess|mapassign|mapiterinit|mapiternext|typedmemmove|typedslicecopy|unsafe_New|unsafe_NewArray))$`)

const auditedTypeLister = "github.com/modern-go/reflect2@v1.0.3-0.20250322232337-35a7c28c31ee h1:W5t00kpgFdJifH4BDsTlE89Zl93FEloxaWZfGcifgq8="

func linkPrefix(path string) string {
	slash := strings.LastIndex(path, "/")
	var b strings.Builder
	for i := range len(path) {
		if c := path[i]; c <= ' ' || c == '.' && i > slash || c == '%' || c == '"' || c >= 0x7F {
			fmt.Fprintf(&b, "%%%02x", c)
		} else {
			b.WriteByte(c)
		}
	}
	return b.String()
}

var typeListers = [][]byte{[]byte("TypeByName"), []byte("TypeByPackageName"), []byte("discoverTypes"), []byte("loadGoTypes"), []byte("typelinks2")}

// Each binary has thousands of files of its dependencies read here, and an expression that looks at each byte took half of an analysis. So
// these find first whether the words are there at all.

func listsTypes(src []byte) bool {
	return slices.ContainsFunc(typeListers, func(word []byte) bool { return bytes.Contains(src, word) })
}

func readsFile(src []byte) bool {
	return bytes.Contains(src, []byte(".inc")) && asmReadsFile.Match(src)
}

func asmSymbols(src []byte) [][]byte {
	if !bytes.Contains(src, []byte("·")) {
		return nil
	}
	return asmSymbol.FindAll(src, -1)
}

// dottedSymbols gives what dottedSymbol finds. A symbol of that kind has no byte but these, so it lies within one run of them.
func dottedSymbols(src []byte) (out [][]byte) {
	outside := func(c rune) bool {
		return !(c == '-' || c == '.' || c == '/' || c == '~' || c == '_' || '0' <= c && c <= '9' || 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z')
	}
	for run := range bytes.FieldsFuncSeq(src, outside) {
		if bytes.IndexByte(run, '/') >= 0 && bytes.IndexByte(run, '.') >= 0 {
			out = append(out, dottedSymbol.FindAll(run, -1)...)
		}
	}
	return out
}

func (r *run) dependencyReason(ctx context.Context) string {
	const notFollowed = ", and testkeys does not follow the code of a module dependency"
	lists := false
	for _, st := range r.states {
		lists = lists || st.pkg.Module == auditedTypeLister
		if i := slices.IndexFunc(st.pkg.Others, isUnread); i >= 0 && !st.pkg.Std {
			return st.pkg.Path + " compiles " + filepath.Base(st.pkg.Others[i]) + ", a file whose contents testkeys does not read"
		}
		for _, d := range st.deps {
			if !st.pkg.Own && d.pkg.Own {
				return st.pkg.Path + " imports " + d.pkg.Path + notFollowed
			}
		}
	}
	found, err := r.links(ctx)
	if err != nil {
		return err.Error()
	}
	if len(found.ReadsOutside) > 0 {
		return found.ReadsOutside[0] + " reads a file through .incbin or .include, which the compiler does not list"
	}
	for i, l := range slices.Concat(found.Links, r.audited) {
		slash := strings.LastIndexByte(l.Symbol, '/') + 1
		name, _, _ := strings.Cut(l.Symbol[slash:], ".")
		path := l.Symbol[:slash] + name
		for own := range r.own {
			if path == own || path == linkPrefix(own) || strings.HasPrefix(l.Symbol, own+".") {
				return l.Package + " links to " + l.Symbol + notFollowed
			}
		}
		if first, _, _ := strings.Cut(path, "/"); i < len(found.Links) && !strings.Contains(first, ".") && !harmlessLinks.MatchString(l.Symbol) {
			return l.Package + " links to " + l.Symbol + ", through which it might reach code that nothing mentions"
		}
	}
	if !lists {
		return ""
	}
	users := slices.Clone(found.TypeListers)
	for _, st := range r.states {
		for _, f := range st.files {
			if listsTypes(f.Src) {
				users = append(users, st.pkg.Path)
			}
		}
	}
	if len(users) > 0 {
		return users[0] + " can list the binary's types, and so reach code that nothing mentions"
	}
	return ""
}

func isUnread(name string) bool {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".syso", ".swig", ".swigcxx", ".f", ".for", ".f90":
		return true
	}
	return false
}

func (r *run) links(ctx context.Context) (links, error) {
	parts := []string{linksFormat, r.e.Analyser}
	var deps []*pkgState
	for _, st := range r.states {
		if !st.pkg.Own && !st.pkg.Std && st.pkg.Module != auditedTypeLister {
			deps = append(deps, st)
			parts = append(parts, st.pkg.ID, st.pkg.Module)
			for _, name := range slices.Concat(st.pkg.GoFiles, st.pkg.Others) {
				parts = append(parts, filepath.Base(name))
			}
			for _, name := range st.reads {
				rel, err := filepath.Rel(st.pkg.Root, name)
				if err != nil {
					return links{}, err
				}
				parts = append(parts, "reads", filepath.ToSlash(rel))
			}
			for _, name := range st.outside {
				parts = append(parts, "reads", name, r.headers[name])
			}
		}
	}
	key := store.Key(parts...)
	var l links
	if r.readRecord(ctx, key, &l) && l.Format == linksFormat {
		return l, nil
	}
	l = links{Format: linksFormat}
	for _, st := range deps {
		if err := l.read(st.pkg, slices.Concat(st.pkg.GoFiles, st.pkg.Others, st.reads, st.outside)); err != nil {
			return links{}, err
		}
	}
	r.keepRecord(ctx, key, l)
	return l, nil
}

func (l *links) read(pkg *golist.Package, files []string) error {
	seen := map[string]bool{}
	for _, name := range files {
		if seen[name] || isUnread(name) {
			continue
		}
		seen[name] = true
		src, err := os.ReadFile(name)
		if err != nil {
			return err
		}
		for _, symbol := range linknames(name, src) {
			l.Links = append(l.Links, link{pkg.Path, symbol})
		}
		if listsTypes(src) {
			l.TypeListers = append(l.TypeListers, pkg.Path)
		}
		if filepath.Ext(name) == ".go" {
			if !slices.Contains(pkg.CgoFiles, name) {
				continue
			}
			if src, err = Preamble(src); err != nil {
				return fmt.Errorf("%s: %w", filepath.Base(name), err)
			}
		} else {
			for _, m := range asmSymbols(src) {
				l.Links = append(l.Links, link{pkg.Path, asmPath.Replace(string(m))})
			}
		}
		if readsFile(src) {
			l.ReadsOutside = append(l.ReadsOutside, pkg.Path)
		}
		for _, m := range dottedSymbols(src) {
			l.Links = append(l.Links, link{pkg.Path, string(m)})
		}
	}
	return nil
}

// linknames gives the symbol that each //go:linkname directive of a file names. In a Go file a
// directive is a comment that starts with it, so the file is read for its comments: the note
// "// //go:linkname directives type-checked by checklinkname." of gvisor/pkg/gohacks quotes the
// directive and names nothing. A file of another language has no comment of Go's kind, and the
// name is taken wherever it stands.
func linknames(name string, src []byte) []string {
	var out []string
	if !bytes.Contains(src, []byte("//go:linkname")) {
		return nil
	}
	if filepath.Ext(name) != ".go" {
		for _, m := range linkname.FindAllSubmatch(src, -1) {
			out = append(out, string(m[1]))
		}
		return out
	}
	var s scanner.Scanner
	fset := token.NewFileSet()
	s.Init(fset.AddFile(name, fset.Base(), len(src)), src, nil, scanner.ScanComments)
	for {
		_, tok, lit := s.Scan()
		if tok == token.EOF {
			return out
		}
		if m := linknameDirective.FindStringSubmatch(lit); tok == token.COMMENT && m != nil {
			out = append(out, m[1])
		}
	}
}
