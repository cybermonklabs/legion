package main

import (
	"bytes"
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// replay splits base and head, commits T(B), the split of base, on base and T(H), the split of
// head, on T(B), and prints both. It compares the change from base to head with the change from
// T(B) to T(H) and prints "feature: kept", or each difference and exits 1. With onto it merges
// T(H) and onto over T(B) in git merge-tree: a clean merge becomes a commit with parents T(H) and
// onto; a conflict prints its paths, writes no commit and exits 2.
func replay(r repository, base, head, onto string, t table, stdout io.Writer) (int, error) {
	b, err := r.commit(base)
	if err != nil {
		return 0, err
	}
	h, err := r.commit(head)
	if err != nil {
		return 0, err
	}
	u := ""
	if onto != "" {
		if u, err = r.commit(onto); err != nil {
			return 0, err
		}
	}
	tb, err := splitCommit(r, b, b, t, "refactor(envoy): split internal/bus/nats.go by reason to change (move only)\n\nbus-split replay: the split of "+b+".\n", "T(B)", stdout)
	if err != nil {
		return 0, err
	}
	subject, err := r.git("", "log", "-1", "--format=%s", h)
	if err != nil {
		return 0, err
	}
	th, err := splitCommit(r, h, tb, t, strings.TrimSpace(string(subject))+"\n\nbus-split replay: the split of "+h+", on the split of "+b+".\n", "T(H)", stdout)
	if err != nil {
		return 0, err
	}
	differences, err := featureDifferences(r, [4]string{b, h, tb, th}, t)
	if err != nil {
		return 0, err
	}
	if len(differences) > 0 {
		for _, line := range differences {
			fmt.Fprintln(stdout, line)
		}
		return exitDifferent, nil
	}
	fmt.Fprintln(stdout, "feature: kept")
	if u == "" {
		return 0, nil
	}
	out, err := r.git("", "merge-tree", "--write-tree", "-z", "--name-only", "--no-messages", "--merge-base", tb, u, th)
	if code := exitCode(err); err != nil && code != 1 {
		return 0, err
	}
	fields := strings.Split(string(out), "\x00")
	if err != nil {
		var conflicts []string
		for _, p := range fields[1:] {
			if p != "" && !slices.Contains(conflicts, p) {
				conflicts = append(conflicts, p)
			}
		}
		for _, p := range conflicts {
			fmt.Fprintln(stdout, "conflict "+p)
		}
		return exitConflict, nil
	}
	merge, err := r.git("", "commit-tree", fields[0], "-p", th, "-p", u, "-m", "Merge "+u+" into the split of "+h+"\n\nbus-split replay --onto.\n")
	if err != nil {
		return 0, err
	}
	fmt.Fprintf(stdout, "merge %s\n", strings.TrimSpace(string(merge)))
	return 0, nil
}

// splitCommit commits, on parent, rev's tree with package bus's directory as split leaves it,
// and prints the commit after name, then each line of the split. It splits in a directory of its
// own under $TMPDIR that holds package bus's files alone, and builds the tree in an index of its
// own, so it touches no checkout.
func splitCommit(r repository, rev, parent string, t table, message, name string, stdout io.Writer) (string, error) {
	tmp, err := os.MkdirTemp("", "bus-split-replay-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	root := filepath.Join(tmp, "tree")
	dir := filepath.Join(root, filepath.FromSlash(busDir))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	entries, err := r.entries(rev, false, busDir+"/")
	if err != nil {
		return "", err
	}
	var objects []string
	for _, e := range entries {
		if e.kind == "blob" {
			objects = append(objects, e.object)
		}
	}
	blobs, err := r.blobs(objects)
	if err != nil {
		return "", err
	}
	modes := map[string]string{}
	for _, e := range entries {
		if e.kind == "blob" {
			modes[path.Base(e.path)] = e.mode
			if err := os.WriteFile(filepath.Join(dir, path.Base(e.path)), blobs[e.object], 0o644); err != nil {
				return "", err
			}
		}
	}
	var lines bytes.Buffer
	if err := split(root, t, &lines); err != nil {
		return "", fmt.Errorf("split %s: %w", rev, err)
	}
	written, err := os.ReadDir(dir)
	if err != nil {
		return "", err
	}
	var files []string
	for _, e := range written {
		files = append(files, filepath.Join(dir, e.Name()))
	}
	out, err := r.git(strings.Join(files, "\n")+"\n", "hash-object", "-w", "--stdin-paths")
	if err != nil {
		return "", err
	}
	var index strings.Builder
	for i, object := range strings.Fields(string(out)) {
		base := filepath.Base(files[i])
		mode, ok := modes[base]
		if !ok {
			mode = "100644"
		}
		fmt.Fprintf(&index, "%s %s\t%s/%s\n", mode, object, busDir, base)
	}
	own := repository{dir: r.dir, env: append(slices.Clone(r.env), "GIT_INDEX_FILE="+filepath.Join(tmp, "index"))}
	if _, err := own.git("", "read-tree", rev); err != nil {
		return "", err
	}
	if _, err := own.git(index.String(), "update-index", "--index-info"); err != nil {
		return "", err
	}
	tree, err := own.git("", "write-tree")
	if err != nil {
		return "", err
	}
	commit, err := r.git("", "commit-tree", strings.TrimSpace(string(tree)), "-p", parent, "-m", message)
	if err != nil {
		return "", err
	}
	id := strings.TrimSpace(string(commit))
	fmt.Fprintf(stdout, "%s %s\n", name, id)
	for _, line := range strings.SplitAfter(lines.String(), "\n") {
		if line != "" {
			fmt.Fprintf(stdout, "  %s", line)
		}
	}
	return id, nil
}

// A state is what replay compares of one commit: package bus's declarations, and each source
// file's imports, the files the table names taken together as nats.go.
type state struct {
	declarations multiset
	imports      map[string]map[string]bool
}

func readState(r repository, commit string, t table) (state, error) {
	sources, err := r.goSources(commit, busDir)
	if err != nil {
		return state{}, err
	}
	found, err := busDeclarations(sources)
	if err != nil {
		return state{}, fmt.Errorf("at %s: %w", commit, err)
	}
	s := state{declarations: multisetOf(found), imports: map[string]map[string]bool{}}
	for file, src := range sources {
		g, err := parseGo(file, src)
		if err != nil {
			return state{}, err
		}
		origin := path.Base(file)
		if _, ok := t[origin]; ok {
			origin = sourceFile
		}
		if s.imports[origin] == nil {
			s.imports[origin] = map[string]bool{}
		}
		for _, imp := range g.imports {
			s.imports[origin][imp.identity()] = true
		}
	}
	return s, nil
}

// featureDifferences compares the change from B to H with the change from T(B) to T(H), commits
// given in that order: each declaration one adds or removes and the other does not, and each
// import one adds to or removes from a file and the other does not.
func featureDifferences(r repository, commits [4]string, t table) ([]string, error) {
	var s [4]state
	for i, commit := range commits {
		var err error
		if s[i], err = readState(r, commit, t); err != nil {
			return nil, err
		}
	}
	var lines []string
	compare := func(change string, branch, split []located) {
		for _, d := range multisetOf(branch).minus(multisetOf(split)) {
			lines = append(lines, fmt.Sprintf("declaration %s: %s from B to H, not from T(B) to T(H)", d.key, change))
		}
		for _, d := range multisetOf(split).minus(multisetOf(branch)) {
			lines = append(lines, fmt.Sprintf("declaration %s: %s from T(B) to T(H), not from B to H", d.key, change))
		}
	}
	compare("added", s[1].declarations.minus(s[0].declarations), s[3].declarations.minus(s[2].declarations))
	compare("removed", s[0].declarations.minus(s[1].declarations), s[2].declarations.minus(s[3].declarations))
	files := map[string]bool{}
	for i := range s {
		for file := range s[i].imports {
			files[file] = true
		}
	}
	for _, file := range slices.Sorted(maps.Keys(files)) {
		at := func(i int) map[string]bool { return s[i].imports[file] }
		compareImports := func(change string, branch, split map[string]bool) {
			for _, imp := range slices.Sorted(maps.Keys(setMinus(branch, split))) {
				lines = append(lines, fmt.Sprintf("import %s: %s %s from B to H, not from T(B) to T(H)", imp, change, file))
			}
			for _, imp := range slices.Sorted(maps.Keys(setMinus(split, branch))) {
				lines = append(lines, fmt.Sprintf("import %s: %s %s from T(B) to T(H), not from B to H", imp, change, file))
			}
		}
		compareImports("added to", setMinus(at(1), at(0)), setMinus(at(3), at(2)))
		compareImports("removed from", setMinus(at(0), at(1)), setMinus(at(2), at(3)))
	}
	return lines, nil
}

func setMinus(a, b map[string]bool) map[string]bool {
	d := map[string]bool{}
	for k := range a {
		if !b[k] {
			d[k] = true
		}
	}
	return d
}
