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
	"github.com/sjawhar/legion/tools/moves/internal/tsbridge"
)

func init() { Register(manifest.FileRename, renameTree) }

// renamePair is one source of a file_rename and where it goes. A source that is no file of the
// tree is a directory prefix. oldImport and newImport are its Go import paths where both ends sit
// in a module the tree holds; oldName and newName are its package's clause where the move changes
// the directory's last element and the package was named after it.
type renamePair struct {
	source, destination  string
	file                 bool
	oldImport, newImport string
	oldName, newName     string
}

// textNeedle is one string a file_rename or a module_merge rewrites in its non_go_targets. A tree
// path is followed by '.' in a sibling file's name (asks.go beside asks/), which is no reference
// to it. importPath marks a module_merge's folded module path: one with no dot in its first
// element is also an ordinary word, which a target name, a label's package element, a file name
// or prose can equal, so rewriteText rewrites it only as an importpath value.
type textNeedle struct {
	old, new   string
	treePath   bool
	importPath bool
}

// renameTree moves every tracked path under each source to its destination, rewrites Go imports
// of a moved package and of the packages below it, renames a moved package's clause and keeps its
// importers' qualified names with an import name where the directory's last element changes,
// rewrites the relative TypeScript and JavaScript specifiers of the files reads selects and of the
// moved files (specPass), and rewrites the map's non_go_targets outside those specifiers. The
// rewrites of the files outside the pass come first, and the moved tree the pass resolves in holds
// the content they write. A path the move would put where the tree already holds other content is
// refused (occupied-destination) at one of two moments: before the pass, in one refusal, each
// moved path that a directory needs or that lies under a file, and each path on which entries
// outside the pass land with another mode or other bytes once the move rewrote them, since the
// pass changes none of their bytes, so the clash is certain whatever it gives (for a .json file,
// whose content a skeleton holds, the pass would also resolve through the file already there);
// and after the pass, a path on which a file of the pass lands with another mode or other bytes
// once the move rewrote it. Entries that land on one path with one mode and the same bytes are the
// move already made. A tree on which a moved path lands at or under a source is refused
// (moved-under-source), as are a specifier whose targets the move cannot tell
// (ambiguous-specifier) and a file the pass refuses
// (unscanned-module). The specifier pass runs in the bridge tsbridge.Acquire gives ctx, which needs
// Bun on PATH where the pass has a file.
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
	if err := refuseMovedUnderSource(m, moved); err != nil {
		return "", err
	}
	for i := range pairs {
		if p := &pairs[i]; !p.file {
			if p.oldImport, p.newImport, err = importPaths(ctx, r, byPath, p.source, p.destination); err != nil {
				return "", err
			}
		}
	}

	// The files whose content may change: Go files naming an old import path, the Go files of a
	// renamed package's directory, the non_go_targets naming any needle, and the files of the
	// specifier pass.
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
		text = append(text, textNeedle{old: old, new: new})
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

	// A renamed package keeps its importers' qualified names only where the moved package really
	// was named after its directory.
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
	// hash writes each content of written as a blob, and gives its path that blob in newOID.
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

	// The rewrites of the files outside the pass do not depend on it: their Go imports and package
	// clauses, and their non_go_targets text, in which the pass keeps no specifier. written holds
	// each file they change, by its old path, with the content the move writes.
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
			content = rewriteText(content, text, treePaths, nil)
		}
		if !bytes.Equal(content, original) {
			written[p] = content
		}
	}
	if err := hash(written); err != nil {
		return "", err
	}
	// Before the pass, one refusal names each path that clashes whatever the pass gives: a moved
	// path that a directory needs, or that lies under a file, which the moved skeleton the pass
	// resolves in cannot hold; and a path on which entries outside the pass land with another mode
	// or other bytes, each with the blob the move gives it, of which that skeleton holds only one.
	// A path on which a file of the pass lands is judged after the pass, on the bytes it gives.
	outside := slices.DeleteFunc(slices.Clone(entries), func(e gitx.Entry) bool { return inPass[e.Path] })
	_, clashes := placements(outside, moved, blob)
	if clashes = append(clashes, nestedPaths(entries, moved)...); len(clashes) > 0 {
		return "", occupiedDestination(m, clashes)
	}
	var passed map[string]specified
	if len(pass.files) > 0 {
		b, release, err := tsbridge.Acquire(ctx)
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
	// Each file of the pass takes the content the pass gives it, with its non_go_targets text
	// rewritten outside the specifiers the pass keeps.
	rewrites := map[string][]byte{}
	for _, f := range pass.files {
		out := passed[f.Path]
		content := out.content
		if slices.Contains(textFiles, f.Path) {
			content = rewriteText(content, text, treePaths, out.keep)
		}
		if !bytes.Equal(content, contents[f.OID]) {
			rewrites[f.Path] = content
		}
	}
	if err := hash(rewrites); err != nil {
		return "", err
	}

	// The tree the move gives, path by path, refusing a path on which entries land with another
	// mode or other bytes once the move rewrote them.
	final, same := placements(entries, moved, blob)
	if len(same) > 0 {
		return "", occupiedDestination(m, same)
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

// placed is what the tree the move gives holds at a path: the entry that lands there, by its old
// path, with its mode and its blob.
type placed struct{ from, mode, oid string }

// placements is the tree the move gives, path by path, where blob gives each entry's blob: each
// new path holds the first entry in the tree's order that lands there. same are the new paths a
// later entry lands on with another mode or other bytes; one with the same mode and bytes is the
// move already made.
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

// nestedPaths are the new paths of moved entries that a directory of the tree the move gives
// needs, and each file of that tree such a new path lies under. They clash on their paths alone,
// whatever content the move gives.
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

// occupiedDestination is the occupied-destination refusal of a tree on which map m puts a path at
// each of clashes, where the tree already holds other content. clashes may name a path twice, a
// nested path that entries also land on with other bytes; the refusal names each once, in order.
func occupiedDestination(m manifest.Manifest, clashes []string) error {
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
		Next: fmt.Sprintf("move or remove %s in your branch, commit, and run legion-carry again: map %s puts the moved files there", strings.Join(clashes, ", "), m.ID),
	}
}

func newPath(moved map[string]string, p string) string {
	if to, ok := moved[p]; ok {
		return to
	}
	return p
}

// refuseMovedUnderSource refuses a tree on which a path the move moves lands at or under a
// source of m, where a second application of m would move it again. It names the first such path
// by new place, then old path, and the first source in m's order that the new place is at or
// under, so one tree always names the same path. It fires on the map's own apply, whose author
// can still split the map, and on a carry, where a branch added the path under a merged map or
// the merge base holds a path the target branch deleted before the map merged.
func refuseMovedUnderSource(m manifest.Manifest, moved map[string]string) error {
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
	return &refuse.Refusal{
		Kind:    "moved-under-source",
		Subject: refuse.Path(place),
		Reason: fmt.Sprintf("map %s moves %s to %s, which is at or under its source %s, so a second application of the map would move it again",
			m.ID, refuse.Path(old), refuse.Path(place), refuse.Path(source)),
		Next: fmt.Sprintf("before map %s merges, make this move as two moves, each map in a commit of its own, so that no path a map moves lands at or under a source of the same map: first a map that takes %s out of the way, then a map that moves %s to %s; once it has merged, move or rename %s in your branch so that the map no longer puts it at or under %s, commit, and run legion-carry again; if %s is already gone on the target branch, first run `legion-carry <commit>` with the target branch's commit just before map %s, which merges that commit into your branch and carries the branch across any map before it, then run legion-carry again",
			m.ID, refuse.Path(source), refuse.Path(old), refuse.Path(place), refuse.Path(old), refuse.Path(source), refuse.Path(old), m.ID),
	}
}

// importPaths is the Go import path of source and of destination, from the module the tree
// holds above each, or "" for both where either sits in no module or source is a module's root,
// whose go.mod moves with it.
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
	for d := dir; ; d = path.Dir(d) {
		modFile := path.Join(d, "go.mod")
		if e, ok := byPath[modFile]; ok {
			data, err := r.Blob(ctx, e.OID)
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
		if d == "." {
			return "", "", nil
		}
	}
}

// packageName is a Go file's package clause, or "" where it does not parse.
func packageName(src []byte) string {
	f, err := parser.ParseFile(token.NewFileSet(), "", src, parser.PackageClauseOnly)
	if err != nil {
		return ""
	}
	return f.Name.Name
}

// rewriteGo rewrites the import specs of src that name a moved package or one below it, and,
// where clause is set, the file's package clause from the old name to the new one; an import of
// a renamed package with no name of its own takes the old name, so the file's qualified
// references still compile. A file gofmt left clean is formatted again, which sorts its imports;
// a file that does not parse has its quoted import paths replaced as text.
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

// rewriteImportPath uses the first matching module/package prefix. Callers with nested
// prefixes put the longest first, so imports and tool directives use the same mapping.
func rewriteImportPath(imported string, pairs []renamePair) (string, *renamePair) {
	for i := range pairs {
		p := &pairs[i]
		if p.oldImport != "" && (imported == p.oldImport || strings.HasPrefix(imported, p.oldImport+"/")) {
			return p.newImport + strings.TrimPrefix(imported, p.oldImport), p
		}
	}
	return imported, nil
}

// nameByte is a byte that continues a path element; a needle matches only where the bytes on
// both sides of it end the path.
func nameByte(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b == '_' || b == '-'
}

// rewriteText replaces each needle in content where it starts and ends at a path boundary: the
// byte before it continues no name ('/' does not), and the byte after continues no name either,
// or is '.' that does not begin a sibling file's suffix the tree holds. An importPath needle with
// no dot in its first element matches only where importpathValue holds; dotted module paths keep
// the general path-boundary rule. Text that already reads the new form is left alone, so a second
// application changes nothing. The ranges keep, in order, are the relative specifiers of a
// TypeScript or JavaScript file, which only the specifier pass rewrites: they are copied as they
// are, and no needle reaches into one.
func rewriteText(content []byte, needles []textNeedle, treeHas func(string) bool, keep []span) []byte {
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
		for _, n := range needles {
			if !bytes.HasPrefix(content[i:limit], []byte(n.old)) {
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
			if k := strings.Index(n.new, n.old); k >= 0 && i >= k && bytes.HasPrefix(content[i-k:], []byte(n.new)) {
				continue
			}
			out.WriteString(n.new)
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

// dotless reports whether module path p has no dot in its first element.
func dotless(p string) bool {
	first, _, _ := strings.Cut(p, "/")
	return !strings.Contains(first, ".")
}

// importpathValue reports whether content[start:end] is the value of a quoted importpath
// attribute, whole or followed by '/': the one place a Bazel file names a Go import path as a
// string of its own. The byte before start is a single or double quote, and the byte at end is '/'
// or that same quote. The opening quote follows '=' after the key importpath, with spaces or tabs
// around '=' and no name byte before the key.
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

// skipBlanks is the offset before the spaces and tabs that end content[:j].
func skipBlanks(content []byte, j int) int {
	for j > 0 && (content[j-1] == ' ' || content[j-1] == '\t') {
		j--
	}
	return j
}
