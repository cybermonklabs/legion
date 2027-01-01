package keys

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"text/scanner"
	"unicode"

	"github.com/sjawhar/legion/tools/incremental/gotests/testkeys/internal/store"
)

// auditedC is the module versions whose C, C++, assembly and header files a person has read.
// Membership is what lets such a module be keyed at all, so an entry is added by this rule:
//
//   - Read every C, C++, assembly and header file of the module, and every cgo preamble, taking
//     no side of any #if. Read a file whole where it is short; over a long one, search every line
//     for what the audit below refuses: an include that a macro makes, an absolute or climbing
//     include, .incbin, .include, a trigraph, a raw string literal.
//   - Look as well for what the audit cannot see: a symbol of this repository, a call or jump out
//     of the module, a linkname into the runtime that harmlessLinks does not hold, and a file the
//     build reads at run time.
//   - Write in the pull request which files were read whole and which were searched, with the
//     counts, so a later reader can judge the entry by the same rule.
//
// The audit re-reads those same files on every run and refuses what it cannot follow, and the
// checksum pins the bytes that were read, so a new version is unlisted until someone reads it.
// An entry is one h1 line of a go.sum of this repository, with the space before the version
// written as @.
var auditedC = []string{
	"github.com/1password/onepassword-sdk-go@v0.4.1 h1:My/Q2QXemep0I0qHgGrOs7EEzpPh2QZ1/II+S3YqOG0=",
	"github.com/cespare/xxhash/v2@v2.3.0 h1:UL815xU9SqsFlibzuggzjXhog7bL6oX9BbNZnL2UFvs=",
	"github.com/cloudflare/circl@v1.6.3 h1:9GPOhQGF9MCYUeXyMYlqTR6a5gTrgR/fBLXvUgtVcg8=",
	"github.com/coder/websocket@v1.8.15 h1:6B2JPeOGlpff2Uz6vOEH1Vzpi0iUz20A+lPVhPHtNUA=",
	"github.com/dgraph-io/ristretto@v0.2.0 h1:XAfl+7cmoUDWW/2Lx8TGZQjjxIQ2Ley9DSf52dru4WE=",
	"github.com/klauspost/compress@v1.21.0 h1:sGk6j2IOVftytfzKQhHFlCqk29knNsn5S4tp4k0vNGw=",
	"github.com/minio/highwayhash@v1.0.4 h1:asJizugGgchQod2ja9NJlGOWq4s7KsAWr5XUc9Clgl4=",
	"github.com/minio/minlz@v1.0.0 h1:Kj7aJZ1//LlTP1DM8Jm7lNKvvJS2m74gyyXXn3+uJWQ=",
	"github.com/modern-go/reflect2@v1.0.3-0.20250322232337-35a7c28c31ee h1:W5t00kpgFdJifH4BDsTlE89Zl93FEloxaWZfGcifgq8=",
	"github.com/pganalyze/pg_query_go/v6@v6.2.5 h1:i7dvkA5167th3rXtk0jv9+r5DeJd4GqeGOVKuMTda8s=",
	"github.com/pierrec/lz4/v4@v4.1.21 h1:yOVMLb6qSIDP67pl/5F7RepeKYu/VmTyEXvuMI5d9mQ=",
	"github.com/pjbgf/sha1cd@v0.7.0 h1:ZRNPKHj+gfkLBf0KJv/p1Hmz+7bqCT5o311YX0nq+DA=",
	"github.com/pulumi/pulumi/sdk/v3@v3.268.0 h1:j9XuukM7q4Y3cqAxVXr9LCx82Nn7OxqsNrB8y7Y+jUg=",
	"github.com/segmentio/asm@v1.1.3 h1:WM03sfUOENvvKexOLp+pCqgb/WDjsi7EK8gIsICtzhc=",
	"github.com/tetratelabs/wazero@v1.12.0 h1:DuWcpNu/FzgEXgGBDp8J1Spc+CWOvvtvVyjKlaZopYU=",
	"golang.org/x/crypto@v0.61.0 h1:+NM0C+V6ik1W6g+IfnOCluS/oMe9xRcsUPWL5QRmLqU=",
	"golang.org/x/sys@v0.51.0 h1:GiQbI5SIsPK6ijvHbEJTccHfVpu1NeUOzk2I0ojkU/s=",
}

var cSources = map[string]bool{".go": true, ".c": true, ".cc": true, ".cpp": true, ".cxx": true, ".c++": true, ".m": true, ".mm": true,
	".h": true, ".hh": true, ".hpp": true, ".hxx": true, ".h++": true, ".inc": true, ".s": true, ".sx": true, ".asm": true,
	".i": true, ".ii": true, ".ipp": true, ".tpp": true, ".inl": true}

var includeDirectives = map[string]bool{"include": true, "include_next": true, "import": true, "embed": true, "__include_macros": true}

var rawPrefixes = map[string]bool{"R": true, "LR": true, "uR": true, "UR": true, "u8R": true}

var asmDirectives = map[string]bool{"define": true, "else": true, "endif": true, "ifdef": true, "ifndef": true, "include": true, "line": true, "undef": true}

var (
	trigraph = regexp.MustCompile(`\?\?[=/]`)
	splice   = regexp.MustCompile(`\\[ \t\v\f]*\n`)
)

const auditFormat = "c-audit/v2"

type audit struct {
	Format string   `json:"format"`
	Why    string   `json:"why,omitempty"`
	Names  []string `json:"names,omitempty"`
	Links  []link   `json:"links,omitempty"`
}

func (r *run) audit(ctx context.Context, st *pkgState) (string, error) {
	const built = "compiles C or assembly without a dependency list from its build's preprocessor, and "
	if !slices.Contains(auditedC, st.pkg.Module) {
		return built + st.pkg.Module + " is not a version testkeys has audited", nil
	}
	// Under the go command the audit starts from the files that the package compiles, as the go
	// command lists them, and the assembler runs in the package's directory. In ci it reads the
	// whole module. A package with a cgo file comes here only in ci (preprocess).
	var start, rel []string
	base := ""
	if r.e.BazelRoot == "" {
		base = st.pkg.Dir
		for _, file := range st.pkg.Others {
			if isCompiled(file) {
				start = append(start, file)
				name, _ := filepath.Rel(st.pkg.Root, file)
				rel = append(rel, filepath.ToSlash(name))
			}
		}
	}
	parts := []string{auditFormat, r.e.Analyser, st.pkg.Module}
	if base != "" {
		parts = append(append(parts, st.pkg.Path), rel...)
	}
	key := store.Key(parts...)
	var a audit
	if !r.readRecord(ctx, key, &a) || a.Format != auditFormat {
		found, err := auditC(st.pkg.Root, start, base)
		if err != nil {
			return "", err
		}
		a = found
		a.Format = auditFormat
		r.keepRecord(ctx, key, a)
	}
	if a.Why != "" {
		return built + "its module fails the audit: " + a.Why, nil
	}
	name, file, err := r.shadow(ctx, a.Names)
	if err != nil {
		return built + "testkeys cannot list the repository's files: " + err.Error(), nil
	}
	if name != "" {
		return built + "its include of " + name + " could name the repository's " + file, nil
	}
	for _, l := range a.Links {
		r.audited = append(r.audited, link{st.pkg.Path, l.Symbol})
	}
	return "", nil
}

func (r *run) shadow(ctx context.Context, names []string) (string, string, error) {
	if r.repo == nil {
		// The packages under test are in the checkout. A package of the repository's own modules
		// is not always: a replace directive can take one from a copy outside it, such as the
		// hooked nats-server that packages/envoy/scripts/forced-order.sh builds, where git has
		// nothing to list.
		root := r.e.BazelRoot
		if root == "" && len(r.bin.Tests) > 0 {
			root = r.bin.Tests[0].Dir
		}
		if root == "" {
			for _, st := range r.states {
				if st.pkg.Own {
					root = st.pkg.Dir
					break
				}
			}
		}
		r.searched, r.included = root, map[string]bool{}
		var err error
		if r.repo, err = filesOf(ctx, root); err != nil {
			return "", "", err
		}
	}
	for _, name := range names {
		r.included[name] = true
	}
	name, file := standIn(r.repo, names)
	return name, file, nil
}

// StandsIn looks in the repository of a directory for a file that one of these includes could name, and gives both.
func StandsIn(ctx context.Context, dir string, names []string) (name, file string, err error) {
	files, err := filesOf(ctx, dir)
	if err != nil {
		return "", "", err
	}
	name, file = standIn(files, names)
	return name, file, nil
}

func filesOf(ctx context.Context, dir string) ([]string, error) {
	out, err := exec.CommandContext(ctx, "git", "-C", dir, "ls-files", "--full-name", "-z", "--", ":/").Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && len(bytes.TrimSpace(exit.Stderr)) > 0 {
			first, _, _ := strings.Cut(strings.TrimSpace(string(exit.Stderr)), "\n")
			return nil, fmt.Errorf("%w: %s", err, first)
		}
		return nil, err
	}
	return strings.Split(string(out), "\x00"), nil
}

func standIn(files, names []string) (name, file string) {
	wanted := map[string]bool{}
	for _, name := range names {
		wanted[name] = true
	}
	for _, file := range files {
		for suffix, more := file, true; more; _, suffix, more = strings.Cut(suffix, "/") {
			if wanted[suffix] {
				return suffix, file
			}
		}
	}
	return "", ""
}

// auditC reads the C, C++, assembly and header files of the module at root and the includes they
// name. With start, it reads those files and what they include in place of every file of the
// module. With base, the directory the go command runs the assembler in, an assembly include that
// climbs is read from there when the file it names is inside the module.
func auditC(root string, start []string, base string) (audit, error) {
	var found audit
	named := map[string][]string{}
	queue := slices.Clone(start)
	err := filepath.WalkDir(root, func(file string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		named[d.Name()] = append(named[d.Name()], file)
		if start == nil && cSources[strings.ToLower(filepath.Ext(file))] {
			queue = append(queue, file)
		}
		return nil
	})
	if err != nil {
		return found, err
	}
	names, symbols := map[string]bool{}, map[string]bool{}
	read := map[string]bool{}
	asmRead := map[string]bool{}
	assembly := map[string]bool{}
	for _, file := range queue {
		if strings.EqualFold(filepath.Ext(file), ".s") {
			assembly[file] = true
		}
	}
	for i := 0; i < len(queue) && found.Why == ""; i++ {
		file := queue[i]
		if read[file] && (!assembly[file] || asmRead[file]) {
			continue
		}
		read[file] = true
		asmRead[file] = assembly[file]
		rel, err := filepath.Rel(root, file)
		if err != nil {
			return found, err
		}
		src, err := os.ReadFile(file)
		if err != nil {
			return found, err
		}
		if filepath.Ext(file) == ".go" {
			if src, err = Preamble(src); err != nil {
				return found, fmt.Errorf("%s: %w", filepath.ToSlash(rel), err)
			}
		}
		code, includes, err := cScan(src)
		if err != nil {
			found.Why = filepath.ToSlash(rel) + " " + err.Error()
			break
		}
		if assembly[file] {
			asmNames, err := asmAuditIncludes(src)
			if err != nil {
				found.Why = filepath.ToSlash(rel) + " " + err.Error()
				break
			}
			includes = append(includes, asmNames...)
			for _, m := range asmSymbols(src) {
				symbols[asmPath.Replace(string(m))] = true
			}
		}
		for _, name := range includes {
			names[path.Clean(name)] = true
			switch {
			case filepath.IsAbs(name):
				found.Why = fmt.Sprintf("%s includes %s, an absolute path", filepath.ToSlash(rel), name)
			case slices.Contains(strings.Split(name, "/"), ".."):
				// The go command runs the assembler in the package's directory, and the assembler
				// opens an include from there before it searches anywhere else, so a name that
				// climbs can still name a file of this module. rules_go runs it in the execution
				// root, which such a name climbs out of first, so ci refuses it.
				target, inside := "", false
				if base != "" && assembly[file] {
					target = filepath.Join(base, filepath.FromSlash(name))
					info, err := os.Stat(target)
					inside = err == nil && info.Mode().IsRegular() && within(target, root)
				}
				if !inside {
					found.Why = fmt.Sprintf("%s includes %s, a climbing path", filepath.ToSlash(rel), name)
					break
				}
				queue = append(queue, target)
				assembly[target] = true
			default:
				for _, candidate := range named[path.Base(name)] {
					if strings.HasSuffix(filepath.ToSlash(candidate), "/"+path.Clean(name)) {
						queue = append(queue, candidate)
						assembly[candidate] = assembly[candidate] || assembly[file]
					}
				}
			}
		}
		if readsFile(code) {
			found.Why = filepath.ToSlash(rel) + " reads a file through .incbin or .include"
		}
		for _, m := range asmSymbols(code) {
			symbols[asmPath.Replace(string(m))] = true
		}
		for _, m := range dottedSymbols(code) {
			symbols[string(m)] = true
		}
	}
	found.Names = slices.Sorted(maps.Keys(names))
	for _, symbol := range slices.Sorted(maps.Keys(symbols)) {
		found.Links = append(found.Links, link{Symbol: symbol})
	}
	return found, nil
}

func cScan(src []byte) (code []byte, names []string, err error) {
	src = bytes.ReplaceAll(bytes.ReplaceAll(src, []byte("\r\n"), []byte("\n")), []byte("\r"), []byte("\n"))
	if trigraph.Match(src) {
		return nil, nil, errors.New("holds a trigraph")
	}
	src = splice.ReplaceAll(src, nil)
	lineStart := true
	closing, wordEnd := -1, -1
	var word []byte
	for i := 0; i < len(src); {
		c := src[i]
		if end := commentEnd(src, i); end != i {
			lineStart = lineStart || bytes.IndexByte(src[i:end], '\n') >= 0
			code, i = append(code, ' '), end
			continue
		}
		switch {
		case c == '\n':
			code, i, lineStart = append(code, c), i+1, true
			continue
		case c == ' ' || c == '\t' || c == '\v' || c == '\f':
			code, i = append(code, ' '), i+1
			continue
		case lineStart && (c == '#' || bytes.HasPrefix(src[i:], []byte("%:"))):
			after := i + 1
			if c == '%' {
				after++
			}
			start := blankEnd(src, after)
			end := wordAfter(src, start)
			if !includeDirectives[string(src[start:end])] {
				code, i = append(code, '#'), after
				break
			}
			name, next, ok := headerName(src, blankEnd(src, end))
			if !ok {
				return nil, nil, errors.New("includes a name that a macro makes")
			}
			names = append(names, name)
			code, i = append(code, ' '), next
		case c == '"' || c == '\'':
			end := i + 1
			for end < len(src) && src[end] != c && src[end] != '\n' {
				if src[end] == '\\' && end+1 < len(src) {
					end++
				}
				end++
			}
			closed := end < len(src) && src[end] == c
			if closed {
				end++
			}
			if c == '"' && wordEnd == i && rawPrefixes[string(word)] {
				return nil, nil, errors.New("holds a raw string literal")
			}
			lineStart = false
			if c == '"' && closed && closing >= 0 {
				code = append(code[:closing], src[i+1:end]...)
			} else {
				code = append(code, src[i:end]...)
			}
			closing, i = -1, end
			if c == '"' && closed {
				closing = len(code) - 1
			}
			continue
		case c >= '0' && c <= '9' || c == '.' && i+1 < len(src) && src[i+1] >= '0' && src[i+1] <= '9':
			end := numberEnd(src, i)
			code, i = append(code, src[i:end]...), end
		case isWordByte(c):
			end := wordAfter(src, i)
			code, word, wordEnd = append(code, src[i:end]...), src[i:end], end
			i = end
		default:
			code, i = append(code, c), i+1
		}
		lineStart, closing = false, -1
	}
	return code, names, nil
}

func commentEnd(src []byte, i int) int {
	switch {
	case bytes.HasPrefix(src[i:], []byte("/*")):
		if n := bytes.Index(src[i+2:], []byte("*/")); n >= 0 {
			return i + 2 + n + 2
		}
		return len(src)
	case bytes.HasPrefix(src[i:], []byte("//")):
		if n := bytes.IndexByte(src[i:], '\n'); n >= 0 {
			return i + n
		}
		return len(src)
	}
	return i
}

func blankEnd(src []byte, i int) int {
	for i < len(src) {
		if c := src[i]; c == ' ' || c == '\t' || c == '\v' || c == '\f' {
			i++
		} else if end := commentEnd(src, i); end != i {
			i = end
		} else {
			break
		}
	}
	return i
}

func isWordByte(c byte) bool {
	return c == '_' || c >= 0x80 || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

func wordAfter(src []byte, i int) int {
	for i < len(src) && isWordByte(src[i]) {
		i++
	}
	return i
}

func numberEnd(src []byte, i int) int {
	for i++; i < len(src); i++ {
		switch c := src[i]; {
		case (c == 'e' || c == 'E' || c == 'p' || c == 'P') && i+1 < len(src) && (src[i+1] == '+' || src[i+1] == '-'):
			i++
		case c == '\'' && i+1 < len(src) && isWordByte(src[i+1]):
			i++
		case c != '.' && !isWordByte(c):
			return i
		}
	}
	return i
}

func headerName(src []byte, i int) (string, int, bool) {
	if i >= len(src) || src[i] != '"' && src[i] != '<' {
		return "", i, false
	}
	close := src[i]
	if close == '<' {
		close = '>'
	}
	n := bytes.IndexAny(src[i+1:], string([]byte{close, '\n'}))
	if n < 0 || src[i+1+n] != close {
		return "", i, false
	}
	return string(src[i+1 : i+1+n]), i + n + 2, true
}

func asmAuditIncludes(src []byte) ([]string, error) {
	var s scanner.Scanner
	s.Init(bytes.NewReader(src))
	s.Whitespace = 1<<'\t' | 1<<'\r' | 1<<' '
	s.Mode = scanner.ScanChars | scanner.ScanFloats | scanner.ScanIdents | scanner.ScanInts | scanner.ScanStrings | scanner.ScanComments
	s.IsIdentRune = func(ch rune, i int) bool {
		return unicode.IsLetter(ch) || ch == '_' || ch == '·' || ch == '∕' || i > 0 && unicode.IsDigit(ch)
	}
	s.Error = func(*scanner.Scanner, string) {}
	next := func() rune {
		tok := s.Scan()
		for tok == scanner.Comment {
			tok = s.Scan()
		}
		return tok
	}
	var names []string
	for tok := next(); tok != scanner.EOF; tok = next() {
		if tok != '#' {
			continue
		}
		if next() != scanner.Ident || !asmDirectives[s.TokenText()] {
			return nil, errors.New("holds a # that a macro could turn into an assembly include")
		}
		if s.TokenText() != "include" {
			continue
		}
		tok := next()
		name, err := strconv.Unquote(s.TokenText())
		if tok != scanner.String || err != nil {
			return nil, errors.New("holds an assembly include that is not a literal file name")
		}
		names = append(names, name)
	}
	return names, nil
}
