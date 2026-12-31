package transform

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"go/format"
	"go/parser"
	"go/token"
	"path"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/mod/modfile"

	"github.com/sjawhar/legion/tools/moves/internal/gitx"
	"github.com/sjawhar/legion/tools/moves/internal/manifest"
	"github.com/sjawhar/legion/tools/moves/internal/refuse"
)

func init() { Register(manifest.FileRename, renameTree) }

type renamePair struct {
	source, destination  string
	file                 bool
	oldImport, newImport string
	oldName, newName     string
}

type textNeedle struct {
	old, new   string
	treePath   bool
	importPath bool
	symbol     bool
}

func renameTree(ctx context.Context, r *gitx.Repo, tree string, m manifest.Manifest) (string, error) {
	treeOID, err := r.Tree(ctx, tree)
	if err != nil {
		return "", err
	}
	entries, err := r.LsTree(ctx, treeOID)
	if err != nil {
		return "", err
	}
	byPath := make(map[string]gitx.Entry, len(entries))
	for _, e := range entries {
		byPath[e.Path] = e
	}

	moved := map[string]string{}
	pairs := make([]renamePair, len(m.Sources))
	for i, source := range m.Sources {
		p := renamePair{source: source, destination: m.Destinations[i]}
		if _, ok := byPath[source]; ok {
			p.file = true
			moved[source] = p.destination
		} else {
			for _, e := range entries {
				if rest, ok := strings.CutPrefix(e.Path, source+"/"); ok {
					moved[e.Path] = p.destination + "/" + rest
				}
			}
		}
		pairs[i] = p
	}
	if err := refuseMovedUnderSource(ctx, m, moved); err != nil {
		return "", err
	}
	for i := range pairs {
		if p := &pairs[i]; !p.file {
			if p.oldImport, p.newImport, err = importPaths(ctx, r, byPath, p.source, p.destination); err != nil {
				return "", err
			}
		}
	}
	var scope *symbolScope
	if m.SymbolsScope == manifest.ScopeModule {
		if scope, err = newSymbolScope(ctx, r, m, entries, byPath); err != nil {
			return "", err
		}
	}

	var imports, needles []string
	var text []textNeedle
	for _, p := range pairs {
		text = append(text, textNeedle{old: p.source, new: p.destination, treePath: true})
		needles = append(needles, p.source)
		if p.oldImport != "" {
			imports = append(imports, p.oldImport)
			text = append(text, textNeedle{old: p.oldImport, new: p.newImport})
			needles = append(needles, p.oldImport)
		}
	}
	for old, new := range m.Symbols {
		text = append(text, textNeedle{old: old, new: new, symbol: true})
		needles = append(needles, old)
	}
	slices.SortFunc(text, func(a, b textNeedle) int { return len(b.old) - len(a.old) })

	goFiles, err := r.Grep(ctx, treeOID, imports, []string{"*.go"})
	if err != nil {
		return "", err
	}
	clauseFiles := map[string]*renamePair{}
	for i := range pairs {
		p := &pairs[i]
		if p.file || path.Base(p.source) == path.Base(p.destination) || !token.IsIdentifier(path.Base(p.destination)) {
			continue
		}
		for _, e := range entries {
			if rest, ok := strings.CutPrefix(e.Path, p.source+"/"); ok && !strings.Contains(rest, "/") && strings.HasSuffix(rest, ".go") {
				clauseFiles[e.Path] = p
			}
		}
	}
	var textFiles []string
	if len(m.NonGoTargets) > 0 {
		hits, err := r.Grep(ctx, treeOID, needles, nil)
		if err != nil {
			return "", err
		}
		hits = slices.DeleteFunc(hits, func(hit string) bool {
			e := byPath[hit]
			return e.Mode == "120000" || e.Type != "blob"
		})
		paths := make([]string, len(hits))
		for i, hit := range hits {
			paths[i] = newPath(moved, hit)
		}
		selected, err := manifest.Select(ctx, r, m.NonGoTargets, paths)
		if err != nil {
			return "", err
		}
		for _, hit := range hits {
			if selected[newPath(moved, hit)] {
				textFiles = append(textFiles, hit)
			}
		}
	}
	changing := map[string]bool{}
	for _, list := range [][]string{goFiles, textFiles} {
		for _, p := range list {
			changing[p] = true
		}
	}
	for p := range clauseFiles {
		changing[p] = true
	}
	pass, err := newSpecPass(ctx, r, m, entries, moved)
	if err != nil {
		return "", err
	}
	inPass := make(map[string]bool, len(pass.files))
	for _, f := range pass.files {
		inPass[f.Path] = true
		changing[f.Path] = true
	}
	var oids []string
	read := map[string]bool{}
	for p := range changing {
		if oid := byPath[p].OID; !read[oid] {
			read[oid] = true
			oids = append(oids, oid)
		}
	}
	contents, err := r.Blobs(ctx, oids)
	if err != nil {
		return "", err
	}

	for i := range pairs {
		p := &pairs[i]
		for file, owner := range clauseFiles {
			if owner == p && !strings.HasSuffix(file, "_test.go") && packageName(contents[byPath[file].OID]) == path.Base(p.source) {
				p.oldName, p.newName = path.Base(p.source), path.Base(p.destination)
				break
			}
		}
	}

	treePaths := func(p string) bool { _, ok := byPath[p]; return ok }
	newOID := map[string]string{}
	hash := func(written map[string][]byte) error {
		paths := make([]string, 0, len(written))
		data := make([][]byte, 0, len(written))
		for p, content := range written {
			paths = append(paths, p)
			data = append(data, content)
		}
		ids, err := r.HashBlobs(ctx, data)
		if err != nil {
			return err
		}
		for i, p := range paths {
			newOID[p] = ids[i]
		}
		return nil
	}
	blob := func(e gitx.Entry) string {
		if n, ok := newOID[e.Path]; ok {
			return n
		}
		return e.OID
	}

	written := map[string][]byte{}
	for p := range changing {
		if inPass[p] {
			continue
		}
		original := contents[byPath[p].OID]
		content := original
		if strings.HasSuffix(p, ".go") && (slices.Contains(goFiles, p) || clauseFiles[p] != nil) {
			var clause *renamePair
			if owner := clauseFiles[p]; owner != nil && owner.oldName != "" {
				clause = owner
			}
			content = rewriteGo(content, pairs, clause)
		}
		if slices.Contains(textFiles, p) {
			var inScope func(int) bool
			if scope != nil {
				inScope = scope.at(p, content)
			}
			content = rewriteText(content, text, treePaths, nil, inScope)
		}
		if !bytes.Equal(content, original) {
			written[p] = content
		}
	}
	if err := hash(written); err != nil {
		return "", err
	}
	outside := slices.DeleteFunc(slices.Clone(entries), func(e gitx.Entry) bool { return inPass[e.Path] })
	_, clashes := placements(outside, moved, blob)
	if clashes = append(clashes, nestedPaths(entries, moved)...); len(clashes) > 0 {
		return "", occupiedDestination(ctx, m, clashes)
	}
	var passed map[string]specified
	if len(pass.files) > 0 {
		b, release, err := acquireSpecBridge(ctx)
		if err != nil {
			return "", err
		}
		passed, err = pass.run(ctx, r, b, contents, written)
		if releaseErr := release(); releaseErr != nil {
			err = errors.Join(err, releaseErr)
		}
		if err != nil {
			return "", err
		}
	}
	rewrites := map[string][]byte{}
	for _, f := range pass.files {
		out := passed[f.Path]
		content := out.content
		if slices.Contains(textFiles, f.Path) {
			var inScope func(int) bool
			if scope != nil {
				inScope = scope.at(f.Path, content)
			}
			content = rewriteText(content, text, treePaths, out.keep, inScope)
		}
		if !bytes.Equal(content, contents[f.OID]) {
			rewrites[f.Path] = content
		}
	}
	if err := hash(rewrites); err != nil {
		return "", err
	}

	final, same := placements(entries, moved, blob)
	if len(same) > 0 {
		return "", occupiedDestination(ctx, m, same)
	}
	var edits []gitx.Edit
	for _, e := range entries {
		if _, isMoved := moved[e.Path]; isMoved {
			edits = append(edits, gitx.Edit{Path: e.Path, Delete: true})
		}
	}
	for to, p := range final {
		_, isMoved := moved[p.from]
		if isMoved || p.oid != byPath[p.from].OID {
			edits = append(edits, gitx.Edit{Path: to, Mode: p.mode, OID: p.oid})
		}
	}
	if len(edits) == 0 {
		return treeOID, nil
	}
	return r.EditTree(ctx, treeOID, edits)
}

type placed struct{ from, mode, oid string }

func placements(entries []gitx.Entry, moved map[string]string, blob func(gitx.Entry) string) (final map[string]placed, same []string) {
	final = make(map[string]placed, len(entries))
	for _, e := range entries {
		to, oid := newPath(moved, e.Path), blob(e)
		if prev, clash := final[to]; clash {
			if prev.mode != e.Mode || prev.oid != oid {
				same = append(same, to)
			}
			continue
		}
		final[to] = placed{from: e.Path, mode: e.Mode, oid: oid}
	}
	return final, same
}

func nestedPaths(entries []gitx.Entry, moved map[string]string) []string {
	files := make(map[string]bool, len(entries))
	dirs := map[string]bool{}
	for _, e := range entries {
		to := newPath(moved, e.Path)
		files[to] = true
		for dir := path.Dir(to); dir != "." && !dirs[dir]; dir = path.Dir(dir) {
			dirs[dir] = true
		}
	}
	var nested []string
	for _, to := range moved {
		if dirs[to] {
			nested = append(nested, to)
		}
		for dir := path.Dir(to); dir != "."; dir = path.Dir(dir) {
			if files[dir] {
				nested = append(nested, dir)
			}
		}
	}
	return nested
}

func occupiedDestination(ctx context.Context, m manifest.Manifest, clashes []string) error {
	slices.Sort(clashes)
	clashes = slices.Compact(clashes)
	first := refuse.Path(clashes[0])
	for i, p := range clashes {
		clashes[i] = refuse.Path(p)
	}
	return &refuse.Refusal{
		Kind:    "occupied-destination",
		Subject: first,
		Reason: fmt.Sprintf("map %s moves a path here, and the tree already holds other content at %s (%d such paths: %s)",
			m.ID, first, len(clashes), strings.Join(clashes, ", ")),
		Next: fmt.Sprintf("move or remove %s in your branch, commit, and %s: map %s puts the moved files there", strings.Join(clashes, ", "), refuse.Retry(ctx), m.ID),
	}
}

func newPath(moved map[string]string, p string) string {
	if to, ok := moved[p]; ok {
		return to
	}
	return p
}

func refuseMovedUnderSource(ctx context.Context, m manifest.Manifest, moved map[string]string) error {
	var old, place, source string
	for o, p := range moved {
		if source != "" && cmp.Or(strings.Compare(p, place), strings.Compare(o, old)) > 0 {
			continue
		}
		if i := slices.IndexFunc(m.Sources, func(s string) bool { return manifest.Under(p, s) }); i >= 0 {
			old, place, source = o, p, m.Sources[i]
		}
	}
	if source == "" {
		return nil
	}
	retry := refuse.Retry(ctx)
	return &refuse.Refusal{
		Kind:    "moved-under-source",
		Subject: refuse.Path(place),
		Reason: fmt.Sprintf("map %s moves %s to %s, which is at or under its source %s, so a second application of the map would move it again",
			m.ID, refuse.Path(old), refuse.Path(place), refuse.Path(source)),
		Next: fmt.Sprintf("before map %s merges, make this move as two moves, each map in a commit of its own, so that no path a map moves lands at or under a source of the same map: first a map that takes %s out of the way, then a map that moves %s to %s; once it has merged, move or rename %s in your branch so that the map no longer puts it at or under %s, commit, and %s; if %s is already gone on the target branch, first run `legion-carry <commit>` with the target branch's commit just before map %s, which merges that commit into your branch and carries the branch across any map before it, then %s",
			m.ID, refuse.Path(source), refuse.Path(old), refuse.Path(place), refuse.Path(old), refuse.Path(source), retry, refuse.Path(old), m.ID, retry),
	}
}

func importPaths(ctx context.Context, r *gitx.Repo, byPath map[string]gitx.Entry, source, destination string) (string, string, error) {
	oldImport, srcRoot, err := importPath(ctx, r, byPath, source)
	if err != nil || oldImport == "" || srcRoot == source {
		return "", "", err
	}
	newImport, _, err := importPath(ctx, r, byPath, destination)
	if err != nil || newImport == "" {
		return "", "", err
	}
	return oldImport, newImport, nil
}

func importPath(ctx context.Context, r *gitx.Repo, byPath map[string]gitx.Entry, dir string) (string, string, error) {
	d, ok := moduleRoot(byPath, dir)
	if !ok {
		return "", "", nil
	}
	data, err := r.Blob(ctx, byPath[path.Join(d, "go.mod")].OID)
	if err != nil {
		return "", "", err
	}
	module := modfile.ModulePath(data)
	if module == "" {
		return "", "", nil
	}
	if d == "." {
		return module + "/" + dir, d, nil
	}
	if d == dir {
		return module, d, nil
	}
	return module + "/" + strings.TrimPrefix(dir, d+"/"), d, nil
}

func moduleRoot(byPath map[string]gitx.Entry, p string) (string, bool) {
	for d := p; ; d = path.Dir(d) {
		if _, ok := byPath[path.Join(d, "go.mod")]; ok {
			return d, true
		}
		if d == "." {
			return "", false
		}
	}
}

type symbolScope struct {
	module string
	dirs   []string
	paths  map[string]string
}

func newSymbolScope(ctx context.Context, r *gitx.Repo, m manifest.Manifest, entries []gitx.Entry, byPath map[string]gitx.Entry) (*symbolScope, error) {
	var outside, roots, rootModules, placed, modules []string
	for _, source := range m.Sources {
		root, ok := moduleRoot(byPath, source)
		switch {
		case !ok:
			outside = append(outside, source)
		case root == source || source == path.Join(root, "go.mod"):
			roots = append(roots, source)
			if !slices.Contains(rootModules, root) {
				rootModules = append(rootModules, root)
			}
		default:
			placed = append(placed, refuse.Path(source)+" in "+refuse.Path(root))
			if !slices.Contains(modules, root) {
				modules = append(modules, root)
			}
		}
	}
	refusal := func(reason, next string) error {
		return &refuse.Refusal{
			Kind:    "symbols-scope",
			Subject: m.ID,
			Reason:  fmt.Sprintf("map %s scopes its symbols to the module of its sources (symbols_scope \"module\"), and %s", m.ID, reason),
			Next:    next,
		}
	}
	switch {
	case len(outside) > 0:
		return nil, refusal(
			fmt.Sprintf("no directory at or above %s holds a go.mod, so no module holds the source", refuse.Paths(outside)),
			fmt.Sprintf("before map %s merges, drop symbols_scope from it or move only sources that sit under one go.mod; on a carry, keep the go.mod at or above %s that the map's own tree has, commit, and run legion-carry again", m.ID, refuse.Paths(outside)))
	case len(roots) > 0:
		return nil, refusal(
			fmt.Sprintf("moving %s moves the go.mod of its module, so a second application of the map would find the source in another module or in none", refuse.Paths(roots)),
			fmt.Sprintf("before map %s merges, drop symbols_scope from it or move the packages under %s rather than the module's root or its go.mod; on a carry, move the go.mod at %s in your branch to a path the map does not move, commit, and run legion-carry again", m.ID, refuse.Paths(rootModules), refuse.Paths(rootModules)))
	case len(modules) > 1:
		return nil, refusal(
			fmt.Sprintf("its sources sit in %d modules: %s", len(modules), strings.Join(placed, ", ")),
			fmt.Sprintf("before map %s merges, make it one map per module, each with its symbols written relative to its own module; on a carry, move the go.mod your branch added between a source and its module out of the way, commit, and run legion-carry again", m.ID))
	}
	s := &symbolScope{module: modules[0], paths: map[string]string{}}
	var oids []string
	for _, e := range entries {
		if path.Base(e.Path) != "go.mod" {
			continue
		}
		s.dirs = append(s.dirs, path.Dir(e.Path))
		if e.Type == "blob" && !slices.Contains(oids, e.OID) {
			oids = append(oids, e.OID)
		}
	}
	goMods, err := r.Blobs(ctx, oids)
	if err != nil {
		return nil, err
	}
	for _, d := range s.dirs {
		if e := byPath[path.Join(d, "go.mod")]; e.Type == "blob" {
			s.paths[d] = modfile.ModulePath(goMods[e.OID])
		}
	}
	return s, nil
}

func (s *symbolScope) at(name string, content []byte) func(i int) bool {
	var sections [][2]int
	keyed := false
	if strings.HasSuffix(name, ".yaml") || strings.HasSuffix(name, ".yml") {
		sections, keyed = s.sections(content)
	}
	return func(i int) bool {
		if keyed {
			in := false
			for _, r := range sections {
				if r[0] <= i && i < r[1] {
					in = true
					break
				}
			}
			if !in {
				return false
			}
		}
		d := s.owner(content, i)
		return d == "" || d == s.module
	}
}

func (s *symbolScope) sections(content []byte) (sections [][2]int, keyed bool) {
	open, start := -1, 0
	for line := range bytes.Lines(content) {
		switch line[0] {
		case ' ', '\t', '#', '\n', '\r':
		default:
			if open >= 0 {
				sections = append(sections, [2]int{open, start})
				open = -1
			}
			if colon := bytes.IndexByte(line, ':'); colon >= 0 {
				key := bytes.Trim(line[:colon], " ")
				if len(key) >= 2 && (key[0] == '"' || key[0] == '\'') && key[len(key)-1] == key[0] {
					key = key[1 : len(key)-1]
				}
				for _, d := range s.dirs {
					keyed = keyed || string(key) == d
				}
				if string(key) == s.module {
					open = start
				}
			}
		}
		start += len(line)
	}
	if open >= 0 {
		sections = append(sections, [2]int{open, len(content)})
	}
	return sections, keyed
}

func (s *symbolScope) owner(content []byte, i int) string {
	start := i
	for start > 0 && (nameByte(content[start-1]) || content[start-1] == '/' || content[start-1] == '.') {
		start--
	}
	if start == i || content[i-1] != '/' {
		return ""
	}
	run := content[start : i-1]
	owner, longest := "", 0
	for _, d := range s.dirs {
		if d != "." && len(d) > longest && holdsSegments(run, d) {
			owner, longest = d, len(d)
		}
		if p := s.paths[d]; len(p) > longest && holdsSegments(run, p) {
			owner, longest = d, len(p)
		}
	}
	return owner
}

func holdsSegments(run []byte, text string) bool {
	for k := 0; k+len(text) <= len(run); k++ {
		end := k + len(text)
		if (k == 0 || run[k-1] == '/') && (end == len(run) || run[end] == '/') && string(run[k:end]) == text {
			return true
		}
	}
	return false
}

func packageName(src []byte) string {
	f, err := parser.ParseFile(token.NewFileSet(), "", src, parser.PackageClauseOnly)
	if err != nil {
		return ""
	}
	return f.Name.Name
}

func rewriteGo(src []byte, pairs []renamePair, clause *renamePair) []byte {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "", src, parser.ImportsOnly)
	if err != nil {
		out := src
		for _, p := range pairs {
			if p.oldImport != "" {
				out = bytes.ReplaceAll(out, []byte(`"`+p.oldImport+`"`), []byte(`"`+p.newImport+`"`))
				out = bytes.ReplaceAll(out, []byte(`"`+p.oldImport+`/`), []byte(`"`+p.newImport+`/`))
			}
		}
		return out
	}
	type replacement struct {
		start, end int
		text       string
	}
	var replacements []replacement
	if clause != nil {
		switch f.Name.Name {
		case clause.oldName:
			replacements = append(replacements, replacement{fset.Position(f.Name.Pos()).Offset, fset.Position(f.Name.End()).Offset, clause.newName})
		case clause.oldName + "_test":
			replacements = append(replacements, replacement{fset.Position(f.Name.Pos()).Offset, fset.Position(f.Name.End()).Offset, clause.newName + "_test"})
		}
	}
	for _, spec := range f.Imports {
		imported, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue
		}
		rewritten, p := rewriteImportPath(imported, pairs)
		if p == nil {
			continue
		}
		text := strconv.Quote(rewritten)
		if imported == p.oldImport && p.oldName != "" && spec.Name == nil {
			text = p.oldName + " " + text
		}
		replacements = append(replacements, replacement{fset.Position(spec.Path.Pos()).Offset, fset.Position(spec.Path.End()).Offset, text})
	}
	if len(replacements) == 0 {
		return src
	}
	slices.SortFunc(replacements, func(a, b replacement) int { return b.start - a.start })
	out := slices.Clone(src)
	for _, rep := range replacements {
		out = slices.Replace(out, rep.start, rep.end, []byte(rep.text)...)
	}
	if formatted, err := format.Source(src); err == nil && bytes.Equal(formatted, src) {
		if formatted, err := format.Source(out); err == nil {
			return formatted
		}
	}
	return out
}

func rewriteImportPath(imported string, pairs []renamePair) (string, *renamePair) {
	for i := range pairs {
		p := &pairs[i]
		if p.oldImport != "" && (imported == p.oldImport || strings.HasPrefix(imported, p.oldImport+"/")) {
			return p.newImport + strings.TrimPrefix(imported, p.oldImport), p
		}
	}
	return imported, nil
}

func nameByte(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b == '_' || b == '-'
}

type preparedNeedle struct {
	textNeedle
	oldBytes, newBytes []byte
	oldInNew           int
}

func needlesByFirstByte(needles []textNeedle) *[256][]preparedNeedle {
	byFirst := new([256][]preparedNeedle)
	for _, n := range needles {
		p := preparedNeedle{textNeedle: n, oldBytes: []byte(n.old), newBytes: []byte(n.new), oldInNew: strings.Index(n.new, n.old)}
		if n.old == "" {
			for b := range byFirst {
				byFirst[b] = append(byFirst[b], p)
			}
			continue
		}
		byFirst[n.old[0]] = append(byFirst[n.old[0]], p)
	}
	return byFirst
}

func rewriteText(content []byte, needles []textNeedle, treeHas func(string) bool, keep []span, inScope func(int) bool) []byte {
	byFirst := needlesByFirstByte(needles)
	var out bytes.Buffer
	for i := 0; i < len(content); {
		if len(keep) > 0 && i == keep[0].start {
			out.Write(content[i:keep[0].end])
			i, keep = keep[0].end, keep[1:]
			continue
		}
		limit := len(content)
		if len(keep) > 0 {
			limit = keep[0].start
		}
		if i > 0 && (nameByte(content[i-1]) || content[i-1] == '.') {
			out.WriteByte(content[i])
			i++
			continue
		}
		matched := false
		for _, n := range byFirst[content[i]] {
			if !bytes.HasPrefix(content[i:limit], n.oldBytes) {
				continue
			}
			end := i + len(n.old)
			if end < len(content) && nameByte(content[end]) {
				continue
			}
			if n.importPath && dotless(n.old) && !importpathValue(content, i, end) {
				continue
			}
			if end < len(content) && content[end] == '.' && n.treePath {
				suffix := end + 1
				for suffix < len(content) && (nameByte(content[suffix]) || content[suffix] == '.') {
					suffix++
				}
				if suffix > end+1 && treeHas(n.old+string(content[end:suffix])) {
					continue
				}
			}
			if k := n.oldInNew; k >= 0 && i >= k && bytes.HasPrefix(content[i-k:], n.newBytes) {
				continue
			}
			if n.symbol && inScope != nil && !inScope(i) {
				continue
			}
			out.Write(n.newBytes)
			i = end
			matched = true
			break
		}
		if !matched {
			out.WriteByte(content[i])
			i++
		}
	}
	return out.Bytes()
}

func dotless(p string) bool {
	first, _, _ := strings.Cut(p, "/")
	return !strings.Contains(first, ".")
}

func importpathValue(content []byte, start, end int) bool {
	if start == 0 || end >= len(content) {
		return false
	}
	quote := content[start-1]
	if quote != '"' && quote != '\'' || content[end] != '/' && content[end] != quote {
		return false
	}
	j := skipBlanks(content, start-1)
	if j == 0 || content[j-1] != '=' {
		return false
	}
	j = skipBlanks(content, j-1)
	const key = "importpath"
	k := j - len(key)
	return k >= 0 && string(content[k:j]) == key && (k == 0 || !nameByte(content[k-1]))
}

func skipBlanks(content []byte, j int) int {
	for j > 0 && (content[j-1] == ' ' || content[j-1] == '\t') {
		j--
	}
	return j
}
