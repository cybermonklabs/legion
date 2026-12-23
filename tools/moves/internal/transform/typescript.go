package transform

import (
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/sjawhar/legion/tools/moves/internal/gitx"
	"github.com/sjawhar/legion/tools/moves/internal/manifest"
	"github.com/sjawhar/legion/tools/moves/internal/refuse"
	"github.com/sjawhar/legion/tools/moves/internal/tsbridge"
)

type specBridge interface {
	Parse(context.Context, []tsbridge.File) ([]tsbridge.Parsed, error)
	Resolve(context.Context, []tsbridge.Query) ([]tsbridge.Resolution, error)
	WriteTree([]tsbridge.TreeFile) (*tsbridge.Tree, error)
}

type specBridgeKey struct{}

func acquireSpecBridge(ctx context.Context) (specBridge, func() error, error) {
	if b, ok := ctx.Value(specBridgeKey{}).(specBridge); ok {
		return b, func() error { return nil }, nil
	}
	b, release, err := tsbridge.Acquire(ctx)
	return b, release, err
}

var specSuffixes = []string{".ts", ".tsx", ".mts", ".cts", ".js", ".jsx", ".mjs", ".cjs"}

func specifierFile(e gitx.Entry) bool {
	return e.Type == "blob" && e.Mode != "120000" && hasSpecifierSuffix(e.Path)
}

func hasSpecifierSuffix(p string) bool {
	return slices.ContainsFunc(specSuffixes, func(x string) bool { return strings.HasSuffix(p, x) })
}

var specNamedEndings = []string{".d.ts", ".d.mts", ".d.cts", ".mjs", ".mts", ".cjs", ".cts", ".ts", ".js", ".tsx", ".jsx", ".json"}

var specStemLines = []struct{ endings, stem []string }{
	{[]string{".ts", ".d.ts", ".js"}, []string{".ts", ".tsx", ".d.ts", ".js", ".jsx"}},
	{[]string{".tsx", ".jsx"}, []string{".tsx", ".ts", ".d.ts", ".jsx", ".js"}},
	{[]string{".mts", ".d.mts", ".mjs"}, []string{".mts", ".d.mts", ".mjs"}},
	{[]string{".cts", ".d.cts", ".cjs"}, []string{".cts", ".d.cts", ".cjs"}},
	{[]string{".json"}, []string{".d.json.ts", ".json"}},
}

var specAddedEndings = []string{".tsx", ".jsx", ".ts", ".mts", ".cts", ".mjs", ".js", ".cjs", ".json", ".d.ts"}

var specJSEndings = map[string]string{".ts": ".js", ".tsx": ".jsx", ".d.ts": ".js", ".mts": ".mjs", ".d.mts": ".mjs", ".cts": ".cjs", ".d.cts": ".cjs"}

type specKind uint8

const (
	specSelf specKind = iota
	specStem
	specAdded
	specIndex
	specDir
)

type specTarget struct {
	path   string
	kind   specKind
	ending string
	dir    string
}

type specValue struct {
	rel, suffix string
	slash       bool
	ending      string
}

func parseSpecValue(value string) specValue {
	v := specValue{rel: value}
	if i := strings.IndexAny(value, "?#"); i >= 0 {
		v.rel, v.suffix = value[:i], value[i:]
	}
	last := v.rel[strings.LastIndexByte(v.rel, '/')+1:]
	v.slash = strings.HasSuffix(v.rel, "/")
	dir := v.slash || last == "." || last == ".."
	if dot := strings.LastIndexByte(last, '.'); !dir && dot >= 0 {
		v.ending = last[dot:]
		if e, ok := namedEnding(last); ok {
			v.ending = e
		}
	}
	return v
}

func namedEnding(s string) (string, bool) {
	for _, e := range specNamedEndings {
		if strings.HasSuffix(s, e) {
			return e, true
		}
	}
	return "", false
}

func longestSuffix(n string, list []string) string {
	best := ""
	for _, e := range list {
		if strings.HasSuffix(n, e) && len(e) > len(best) {
			best = e
		}
	}
	return best
}

func stemEndings(e string) []string {
	for _, line := range specStemLines {
		if slices.Contains(line.endings, e) {
			return line.stem
		}
	}
	return []string{".d" + e + ".ts"}
}

func nameTarget(dir string, v specValue, t tsbridge.Target) specTarget {
	if t.Directory {
		return specTarget{path: t.Path, kind: specDir, dir: t.Path}
	}
	p := path.Join(dir, v.rel)
	if t.Path == p {
		return specTarget{path: t.Path, kind: specSelf}
	}
	if e, ok := endingAfter(t.Path, p); ok {
		return specTarget{path: t.Path, kind: specAdded, ending: e}
	}
	if v.ending != "" {
		if e, ok := endingAfter(t.Path, strings.TrimSuffix(p, v.ending)); ok {
			return specTarget{path: t.Path, kind: specStem, ending: e}
		}
	}
	under := p + "/"
	if p == "." {
		under = ""
	}
	if rest, ok := strings.CutPrefix(t.Path, under); ok {
		if e, ok := endingAfter(rest, "index"); ok {
			return specTarget{path: t.Path, kind: specIndex, ending: e}
		}
		return specTarget{path: t.Path, kind: specDir, dir: p}
	}
	return specTarget{path: t.Path, kind: specSelf}
}

func endingAfter(n, p string) (string, bool) {
	e, ok := strings.CutPrefix(n, p)
	return e, ok && strings.HasPrefix(e, ".") && !strings.Contains(e, "/")
}

func sortedPaths[T any](list []T, pathOf func(T) string) []string {
	paths := make([]string, len(list))
	for i, x := range list {
		paths[i] = pathOf(x)
	}
	slices.Sort(paths)
	return slices.Compact(paths)
}

func writeSpecifier(dir string, v specValue, t specTarget, n string) string {
	var p string
	switch t.kind {
	case specDir:
		p = relativeDir(dir, n, v.slash)
	case specIndex:
		if isIndex(path.Base(n)) {
			p = relativeDir(dir, path.Dir(n), v.slash)
		} else {
			p = relativePath(dir, withoutAddedEnding(n, t.ending))
		}
	case specAdded:
		p = relativePath(dir, withoutAddedEnding(n, t.ending))
	case specStem:
		p = relativePath(dir, withEnding(n, v.ending))
	default:
		p = relativePath(dir, n)
	}
	return p + v.suffix
}

func isIndex(base string) bool {
	rest, ok := strings.CutPrefix(base, "index")
	return ok && slices.Contains(specAddedEndings, rest)
}

func withoutAddedEnding(n, ending string) string {
	if stem, ok := strings.CutSuffix(n, ending); ok {
		return stem
	}
	return strings.TrimSuffix(n, longestSuffix(n, specAddedEndings))
}

func withEnding(n, e string) string {
	if best := longestSuffix(n, stemEndings(e)); best != "" {
		return strings.TrimSuffix(n, best) + e
	}
	if slices.Contains([]string{".js", ".jsx", ".mjs", ".cjs"}, e) {
		if named, ok := namedEnding(n); ok {
			if js, ok := specJSEndings[named]; ok {
				return strings.TrimSuffix(n, named) + js
			}
		}
	}
	return n
}

func relativePath(from, to string) string {
	var f, t []string
	if from != "." {
		f = strings.Split(from, "/")
	}
	if to != "." {
		t = strings.Split(to, "/")
	}
	i := 0
	for i < len(f) && i < len(t) && f[i] == t[i] {
		i++
	}
	parts := slices.Repeat([]string{".."}, len(f)-i)
	parts = append(parts, t[i:]...)
	switch {
	case len(parts) == 0:
		return "."
	case parts[0] == "..":
		return strings.Join(parts, "/")
	default:
		return "./" + strings.Join(parts, "/")
	}
}

func relativeDir(from, to string, slash bool) string {
	p := relativePath(from, to)
	if slash || p == "." || p == ".." {
		return p + "/"
	}
	return p
}

func specLiteral(quote byte, value string) string {
	var b strings.Builder
	b.Grow(len(value) + 2)
	b.WriteByte(quote)
	for i := range len(value) {
		switch c := value[i]; {
		case c == '\n':
			b.WriteString(`\n`)
		case c == '\r':
			b.WriteString(`\r`)
		case c == '\\' || c == quote || quote == '`' && c == '$' && strings.HasPrefix(value[i+1:], "{"):
			b.WriteByte('\\')
			b.WriteByte(c)
		default:
			b.WriteByte(c)
		}
	}
	b.WriteByte(quote)
	return b.String()
}

type specFile struct {
	gitx.Entry
	rewrite bool
}

type span struct{ start, end int }

type specified struct {
	content []byte
	keep    []span
}

type specRead struct {
	src         []byte
	cases       []specCase
	diagnostics []tsbridge.Diagnostic
	refusal     *refuse.Refusal
}

type specPass struct {
	m       manifest.Manifest
	moved   map[string]string
	entries []gitx.Entry
	files   []specFile
}

type specCase struct {
	file    string
	sp      tsbridge.Specifier
	at      []tsbridge.Place
	v       specValue
	targets []specTarget
	places  []string
	want    []string
	moves   bool
	found   []string
	values  []string
	refound []string
}

const (
	inTree  = 0
	inMoved = 1
)

func (c *specCase) rewritten() bool {
	return len(c.targets) > 0 && c.moves && !slices.Equal(c.found, c.want)
}

func (c *specCase) query(at int, value string) tsbridge.Query {
	q := tsbridge.Query{Place: c.at[at], Specifier: value, Form: c.sp.Form}
	if c.sp.Form != tsbridge.FormNewURL {
		q.Specifier, q.Mode = parseSpecValue(value).rel, c.sp.Modes[at]
	}
	return q
}

func newSpecPass(ctx context.Context, r *gitx.Repo, m manifest.Manifest, entries []gitx.Entry, moved map[string]string) (*specPass, error) {
	s := &specPass{m: m, moved: moved, entries: entries}
	var paths, movedPaths []string
	for _, e := range entries {
		if specifierFile(e) {
			paths = append(paths, e.Path)
			movedPaths = append(movedPaths, newPath(moved, e.Path))
		}
	}
	reads, err := manifest.Select(ctx, r, m.Reads, paths)
	if err != nil {
		return nil, err
	}
	targets, err := manifest.Select(ctx, r, m.NonGoTargets, movedPaths)
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if !specifierFile(e) {
			continue
		}
		_, isMoved := moved[e.Path]
		rewrite := isMoved || reads[e.Path]
		if rewrite || targets[newPath(moved, e.Path)] {
			s.files = append(s.files, specFile{e, rewrite})
		}
	}
	slices.SortFunc(s.files, func(a, b specFile) int { return strings.Compare(a.Path, b.Path) })
	return s, nil
}

func (s *specPass) run(ctx context.Context, r *gitx.Repo, b specBridge, contents, written map[string][]byte) (map[string]specified, error) {
	files := make([]gitx.Entry, len(s.files))
	for i, f := range s.files {
		files[i] = f.Entry
	}
	read := readFiles(files, contents)
	if err := parseFiles(ctx, b, files, read); err != nil {
		return nil, err
	}
	first := slices.IndexFunc(read, func(f specRead) bool { return f.refusal != nil })
	if first < 0 {
		first = len(read)
	}
	var resolved []int
	for i, f := range s.files[:first] {
		if f.rewrite && len(read[i].cases) > 0 {
			resolved = append(resolved, i)
		}
	}
	if len(resolved) > 0 {
		if err := s.resolve(ctx, r, b, files, read, resolved, written); err != nil {
			return nil, err
		}
	}
	out := make(map[string]specified, first)
	for i, f := range s.files {
		if read[i].refusal != nil {
			return nil, read[i].refusal
		}
		src, cases := read[i].src, read[i].cases
		if !f.rewrite {
			keep := make([]span, len(cases))
			for j, c := range cases {
				keep[j] = span{c.sp.Start, c.sp.End}
			}
			out[f.Path] = specified{src, keep}
			continue
		}
		content, keep, err := s.rewrite(ctx, src, cases)
		if err != nil {
			return nil, err
		}
		out[f.Path] = specified{content, keep}
	}
	return out, nil
}

func readFiles(files []gitx.Entry, contents map[string][]byte) []specRead {
	read := make([]specRead, len(files))
	for i, f := range files {
		read[i].src = contents[f.OID]
		read[i].refusal = unreadable(f.Path, read[i].src)
	}
	return read
}

func parseFiles(ctx context.Context, b specBridge, files []gitx.Entry, read []specRead) error {
	var parse []tsbridge.File
	var at []int
	for i, f := range files {
		if read[i].refusal == nil {
			parse = append(parse, tsbridge.File{Path: f.Path, Source: read[i].src})
			at = append(at, i)
		}
	}
	if len(parse) == 0 {
		return nil
	}
	parsed, err := b.Parse(ctx, parse)
	if err != nil {
		return err
	}
	for k, p := range parsed {
		f, file := &read[at[k]], parse[k].Path
		switch {
		case p.TooDeep:
			f.refusal = tooDeep(file)
		case len(p.Diagnostics) > 0:
			d := p.Diagnostics[0]
			f.diagnostics = p.Diagnostics
			f.refusal = unscanned(file, fmt.Sprintf("at line %d, TypeScript's parser reports: %s", d.Line, d.Message),
				fmt.Sprintf("fix the syntax error in %s and run the command again", refuse.Path(file)))
		default:
			if f.cases, f.refusal, err = specCases(file, f.src, p.Specifiers); err != nil {
				return err
			}
		}
	}
	return nil
}

func parseAgain(ctx context.Context, parse func(context.Context, []tsbridge.File) ([]tsbridge.Parsed, error), files []gitx.Entry, read []specRead, again []int, places func(i int) []tsbridge.Place) ([]int, error) {
	asked := make([]tsbridge.File, len(again))
	for k, i := range again {
		asked[k] = tsbridge.File{Path: files[i].Path, Source: read[i].src, At: places(i)}
	}
	parsed, err := parse(ctx, asked)
	if err != nil {
		return nil, err
	}
	kept := again[:0]
	for k, i := range again {
		if parsed[k].TooDeep {
			read[i].cases, read[i].refusal = nil, tooDeep(files[i].Path)
			continue
		}
		cases, specs := read[i].cases, parsed[k].Specifiers
		if !slices.EqualFunc(cases, specs, func(c specCase, sp tsbridge.Specifier) bool { return sameReading(c.sp, sp) }) {
			return nil, fmt.Errorf("the TypeScript bridge's parse of %s at its places in a skeleton gave other specifiers than its first", refuse.Path(files[i].Path))
		}
		kept = append(kept, i)
		if len(cases) == 0 {
			continue
		}
		at := slices.Concat(cases[0].at, asked[k].At)
		for j := range cases {
			cases[j].at = at
			cases[j].sp.Modes = append(cases[j].sp.Modes, specs[j].Modes...)
		}
	}
	return kept, nil
}

func sameReading(a, b tsbridge.Specifier) bool {
	return a.Start == b.Start && a.End == b.End && a.Form == b.Form && a.Text == b.Text && a.Quote == b.Quote && a.Value == b.Value
}

func unreadable(file string, src []byte) *refuse.Refusal {
	if !utf8.ValidString(file) {
		return unscanned(file, fmt.Sprintf("its path %s is not valid UTF-8, and TypeScript's and Bun's resolvers take a path as text", refuse.Path(file)),
			fmt.Sprintf("rename %s to a name that is valid UTF-8 and run the command again", refuse.Path(file)))
	}
	if len(src) >= 2 && (src[0] == 0xff && src[1] == 0xfe || src[0] == 0xfe && src[1] == 0xff) {
		return unscanned(file, fmt.Sprintf("it starts with the UTF-16 byte-order mark %X %X: TypeScript reads it as UTF-16, and the rewrite writes UTF-8 bytes", src[0], src[1]),
			fmt.Sprintf("save %s as UTF-8 and run the command again", refuse.Path(file)))
	}
	return nil
}

func specCases(file string, src []byte, specs []tsbridge.Specifier) ([]specCase, *refuse.Refusal, error) {
	cases := make([]specCase, len(specs))
	end := 0
	for i, sp := range specs {
		inside := sp.Start >= end && sp.End >= sp.Start && sp.End <= len(src)
		if inside && !utf8.Valid(src[sp.Start:sp.End]) {
			line := lineAt(src, sp.Start)
			return nil, unscanned(file, fmt.Sprintf("at line %d, a specifier's literal holds a byte that is not valid UTF-8, which TypeScript reads as U+FFFD", line),
				fmt.Sprintf("write the specifier at line %d of %s in UTF-8 and run the command again", line, refuse.Path(file))), nil
		}
		if !inside || string(src[sp.Start:sp.End]) != sp.Text || len(sp.Quote) != 1 {
			return nil, nil, fmt.Errorf("the TypeScript bridge gave %s a specifier %q at bytes %d to %d, which is not the file's text there or overlaps the one before", refuse.Path(file), sp.Text, sp.Start, sp.End)
		}
		end = sp.End
		cases[i] = specCase{file: file, sp: sp, v: parseSpecValue(sp.Value)}
	}
	return cases, nil, nil
}

func casesOf(read []specRead, list []int) []*specCase {
	var cases []*specCase
	for _, i := range list {
		for j := range read[i].cases {
			cases = append(cases, &read[i].cases[j])
		}
	}
	return cases
}

func firstBatch(ctx context.Context, b specBridge, cases []*specCase) ([]tsbridge.Resolution, error) {
	queries := make([]tsbridge.Query, len(cases))
	for k, c := range cases {
		queries[k] = c.query(inTree, c.sp.Value)
	}
	return b.Resolve(ctx, queries)
}

func (s *specPass) resolve(ctx context.Context, r *gitx.Repo, b specBridge, files []gitx.Entry, read []specRead, resolved []int, written map[string][]byte) (err error) {
	tree, err := writeSkeleton(ctx, r, b, s.entries)
	if err != nil {
		return err
	}
	var moved *tsbridge.Tree
	defer func() {
		if removeErr := errors.Join(tree.Remove(), moved.Remove()); removeErr != nil {
			err = errors.Join(err, removeErr)
		}
	}()
	resolved, err = parseAgain(ctx, b.Parse, files, read, resolved, func(i int) []tsbridge.Place {
		return []tsbridge.Place{inTree: {Root: tree.Root(), Importer: files[i].Path}}
	})
	if err != nil {
		return err
	}
	pending := casesOf(read, resolved)
	answers, err := firstBatch(ctx, b, pending)
	if err != nil {
		return err
	}
	for k, c := range pending {
		s.name(c, answers[k].Targets)
	}

	rewritten := map[string][]byte{}
	for p, content := range written {
		if tsbridge.ReadsContent(p) {
			rewritten[p] = content
		}
	}
	if moved, err = tree.Move(s.moved, rewritten); err != nil {
		return err
	}
	resolved, err = parseAgain(ctx, b.Parse, files, read, resolved, func(i int) []tsbridge.Place {
		return []tsbridge.Place{{Root: moved.Root(), Importer: newPath(s.moved, files[i].Path)}}
	})
	if err != nil {
		return err
	}
	pending = casesOf(read, resolved)
	queries := make([]tsbridge.Query, len(pending))
	for k, c := range pending {
		queries[k] = c.query(inMoved, c.sp.Value)
	}
	if answers, err = b.Resolve(ctx, queries); err != nil {
		return err
	}
	var again []*specCase
	queries = queries[:0]
	for k, c := range pending {
		c.found = sortedPaths(answers[k].Targets, func(t tsbridge.Target) string { return t.Path })
		if !c.rewritten() {
			continue
		}
		c.values = s.values(c)
		if len(c.values) == 1 {
			queries = append(queries, c.query(inMoved, c.values[0]))
			again = append(again, c)
		}
	}
	if len(again) == 0 {
		return nil
	}
	if answers, err = b.Resolve(ctx, queries); err != nil {
		return err
	}
	for k, c := range again {
		c.refound = sortedPaths(answers[k].Targets, func(t tsbridge.Target) string { return t.Path })
	}
	return nil
}

func writeSkeleton(ctx context.Context, r *gitx.Repo, b specBridge, entries []gitx.Entry) (*tsbridge.Tree, error) {
	blobs, err := skeletonBlobs(ctx, r, entries)
	if err != nil {
		return nil, err
	}
	return b.WriteTree(skeletonFiles(entries, blobs))
}

func skeletonHolds(e gitx.Entry) bool {
	return e.Type == "blob" && e.Mode != "120000" && tsbridge.ReadsContent(e.Path)
}

func skeletonBlobs(ctx context.Context, r *gitx.Repo, entries []gitx.Entry) (map[string][]byte, error) {
	var oids []string
	seen := map[string]bool{}
	for _, e := range entries {
		if skeletonHolds(e) && !seen[e.OID] {
			seen[e.OID] = true
			oids = append(oids, e.OID)
		}
	}
	return r.Blobs(ctx, oids)
}

func skeletonFiles(entries []gitx.Entry, blobs map[string][]byte) []tsbridge.TreeFile {
	files := make([]tsbridge.TreeFile, len(entries))
	for i, e := range entries {
		files[i].Path = e.Path
		if skeletonHolds(e) {
			files[i].Content = blobs[e.OID]
		}
	}
	return files
}

// FileSpecifiers is a file the specifier pass reads, as ResolveSpecifiers gives it: its path, and
// either TypeScript's parse diagnostics, for a file TypeScript cannot parse; or Refused, the reason
// of the refusal the pass gives a file it refuses for another cause (a path or a specifier's
// literal that is not valid UTF-8, a UTF-16 byte-order mark, or a file nested too deep for
// TypeScript's parser, which runs out of stack on it at one of its parses); or its relative
// specifiers in source order, where Resolutions[i] is where Specifiers[i] resolves.
type FileSpecifiers struct {
	Path        string
	Diagnostics []tsbridge.Diagnostic
	Refused     string
	Specifiers  []tsbridge.Specifier
	Resolutions []tsbridge.Resolution
}

// ResolveSpecifiers reads, with the bridge tsbridge.Acquire gives ctx, each file of tree that the
// pass reads (specifierFile) and selected selects, in path order, with the pass's own read step
// (readFiles, then parseFiles, which parses at no place), and resolves each relative specifier of
// each file it does not refuse as the pass resolves it in that tree. Where such a file holds one,
// it writes the pass's own skeleton of every path of the tree, parses each such file again with
// its path there as its place (parseAgain, which refuses a file that parse finds too deep), and
// runs the pass's own first batch, which resolves each specifier's value from its file's path
// there, in its mode there; where none does, it writes no skeleton. A URL answer's URL is
// relative to the tree's root. With no file to read it starts no bridge.
func ResolveSpecifiers(ctx context.Context, r *gitx.Repo, tree string, selected func(path string) bool) (_ []FileSpecifiers, err error) {
	treeOID, err := r.Tree(ctx, tree)
	if err != nil {
		return nil, err
	}
	entries, err := r.LsTree(ctx, treeOID)
	if err != nil {
		return nil, err
	}
	var files []gitx.Entry
	var oids []string
	seen := map[string]bool{}
	for _, e := range entries {
		if specifierFile(e) && selected(e.Path) {
			files = append(files, e)
			if !seen[e.OID] {
				seen[e.OID] = true
				oids = append(oids, e.OID)
			}
		}
	}
	if len(files) == 0 {
		return nil, nil
	}
	slices.SortFunc(files, func(a, b gitx.Entry) int { return strings.Compare(a.Path, b.Path) })
	contents, err := r.Blobs(ctx, oids)
	if err != nil {
		return nil, err
	}
	b, release, err := acquireSpecBridge(ctx)
	if err != nil {
		return nil, err
	}
	defer func() {
		if releaseErr := release(); releaseErr != nil {
			err = errors.Join(err, releaseErr)
		}
	}()
	read := readFiles(files, contents)
	if err = parseFiles(ctx, b, files, read); err != nil {
		return nil, err
	}
	var resolved []int
	for i, f := range read {
		if len(f.cases) > 0 {
			resolved = append(resolved, i)
		}
	}
	var answers []tsbridge.Resolution
	if len(resolved) > 0 {
		var skel *tsbridge.Tree
		if skel, err = writeSkeleton(ctx, r, b, entries); err != nil {
			return nil, err
		}
		resolved, err = parseAgain(ctx, b.Parse, files, read, resolved, func(i int) []tsbridge.Place {
			return []tsbridge.Place{inTree: {Root: skel.Root(), Importer: files[i].Path}}
		})
		if err == nil {
			answers, err = firstBatch(ctx, b, casesOf(read, resolved))
		}
		if removeErr := skel.Remove(); removeErr != nil {
			err = errors.Join(err, removeErr)
		}
		if err != nil {
			return nil, err
		}
	}
	out := make([]FileSpecifiers, len(read))
	k := 0
	for i, f := range read {
		out[i].Path = files[i].Path
		switch {
		case f.diagnostics != nil:
			out[i].Diagnostics = f.diagnostics
		case f.refusal != nil:
			out[i].Refused = f.refusal.Reason
		default:
			out[i].Specifiers = make([]tsbridge.Specifier, len(f.cases))
			for j, c := range f.cases {
				out[i].Specifiers[j] = c.sp
			}
			out[i].Resolutions = answers[k : k+len(f.cases)]
			k += len(f.cases)
		}
	}
	return out, nil
}

func (s *specPass) name(c *specCase, targets []tsbridge.Target) {
	dir := path.Dir(c.file)
	_, c.moves = s.moved[c.file]
	c.targets = make([]specTarget, len(targets))
	c.places = make([]string, len(targets))
	for i, t := range targets {
		c.targets[i] = nameTarget(dir, c.v, t)
		c.places[i] = s.place(c.targets[i])
		c.moves = c.moves || c.places[i] != t.Path
	}
	c.want = slices.Compact(slices.Sorted(slices.Values(c.places)))
}

func (s *specPass) values(c *specCase) []string {
	dir := path.Dir(newPath(s.moved, c.file))
	var values []string
	for i, t := range c.targets {
		n := c.places[i]
		if t.kind == specDir {
			n = s.placeDir(t.dir)
		}
		if w := writeSpecifier(dir, c.v, t, n); !slices.Contains(values, w) {
			values = append(values, w)
		}
	}
	return values
}

func (s *specPass) rewrite(ctx context.Context, src []byte, cases []specCase) ([]byte, []span, error) {
	var out []byte
	keep := make([]span, 0, len(cases))
	at, shift := 0, 0
	for i := range cases {
		sp := cases[i].sp
		text, err := s.specifier(ctx, src, &cases[i])
		if err != nil {
			return nil, nil, err
		}
		keep = append(keep, span{sp.Start + shift, sp.Start + shift + len(text)})
		if text == sp.Text {
			continue
		}
		out = append(append(out, src[at:sp.Start]...), text...)
		at, shift = sp.End, shift+len(text)-len(sp.Text)
	}
	if out == nil {
		return src, keep, nil
	}
	return append(out, src[at:]...), keep, nil
}

func (s *specPass) specifier(ctx context.Context, src []byte, c *specCase) (string, error) {
	sp := c.sp
	text, value, found := sp.Text, sp.Value, c.found
	if c.rewritten() {
		if len(c.values) > 1 {
			return "", s.refuse(ctx, c.file, src, sp, fmt.Sprintf("it names %s, which the move takes to %s, and one specifier cannot name them all: it would be each of %s",
				refuse.Paths(sortedPaths(c.targets, func(t specTarget) string { return t.path })), refuse.Paths(c.want), refuse.Paths(c.values)))
		}
		value = c.values[0]
		text, found = specLiteral(sp.Quote[0], value), c.refound
	}
	if !slices.Equal(found, c.want) {
		named := "it names no file"
		if len(c.targets) > 0 {
			named = fmt.Sprintf("it names %s, which the move takes to %s", refuse.Paths(sortedPaths(c.targets, func(t specTarget) string { return t.path })), refuse.Paths(c.want))
		}
		return "", s.refuse(ctx, c.file, src, sp, fmt.Sprintf("%s, and in the moved tree %s names %s", named, refuse.Path(value), pathsOrNone(found)))
	}
	return text, nil
}

func (s *specPass) place(t specTarget) string {
	if t.kind == specDir && t.dir == t.path {
		return s.placeDir(t.path)
	}
	return newPath(s.moved, t.path)
}

func (s *specPass) placeDir(d string) string {
	for i, source := range s.m.Sources {
		if rest, ok := strings.CutPrefix(d+"/", source+"/"); ok {
			return strings.TrimSuffix(s.m.Destinations[i]+"/"+rest, "/")
		}
	}
	return d
}

func (s *specPass) refuse(ctx context.Context, file string, src []byte, sp tsbridge.Specifier, why string) error {
	line := lineAt(src, sp.Start)
	return &refuse.Refusal{
		Kind:    "ambiguous-specifier",
		Subject: refuse.Path(file),
		Reason:  fmt.Sprintf("map %s cannot carry the specifier %s at line %d: %s", s.m.ID, refuse.Path(sp.Value), line, why),
		Next: fmt.Sprintf("in %s, make the specifier %s at line %d name the one file it means, with its ending, or change map %s so that the files it can name stay together; commit, and %s",
			refuse.Path(file), refuse.Path(sp.Value), line, s.m.ID, refuse.Retry(ctx)),
	}
}

func unscanned(file, why, next string) *refuse.Refusal {
	return &refuse.Refusal{Kind: "unscanned-module", Subject: refuse.Path(file), Reason: why, Next: next}
}

func tooDeep(file string) *refuse.Refusal {
	return unscanned(file, "TypeScript's parser ran out of stack on it",
		fmt.Sprintf("make the code of %s nest less deeply and run the command again", refuse.Path(file)))
}

func lineAt(src []byte, pos int) int {
	if pos > len(src) {
		pos = len(src)
	}
	line := 1
	for i := 0; i < pos; i++ {
		switch src[i] {
		case '\n':
			line++
		case '\r':
			line++
			if i+1 < pos && src[i+1] == '\n' {
				i++
			}
		}
	}
	return line
}

func pathsOrNone(paths []string) string {
	if len(paths) == 0 {
		return "no file"
	}
	return refuse.Paths(paths)
}
