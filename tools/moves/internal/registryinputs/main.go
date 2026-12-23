// Command registryinputs projects the Git facts the registry test needs. Of a move map an entry
// adds it reads only the fields that name what lies outside the entry's two trees: patches_base,
// a commit of main that the test reads, a module_merge map's sources, whose go mod tidy reads
// module versions that their go.sum files, the root go.work.sum and the head's root go.sum name,
// and bazel_format, which runs the head tree's own Bazel on the inputs that tree pins.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

const registry = "tools/moves/registry/"

var oid = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)

type registryPaths struct {
	BaseIDs []byte `json:"base_ids"`
	HeadIDs []byte `json:"head_ids"`
	MainIDs []byte `json:"main_ids"`
	Changed []byte `json:"changed"`
}

type newMaps struct {
	Base     string          `json:"base,omitempty"`
	BaseTree string          `json:"base_tree,omitempty"`
	HeadTree string          `json:"head_tree,omitempty"`
	Logs     json.RawMessage `json:"logs,omitempty"`
}

type comparison struct {
	registryPaths
	newMaps
	Head string
	Main string
}

func (c comparison) MarshalJSON() ([]byte, error) {
	// Preserve the original key order: head and main precede the new-map fields only
	// when immutability diagnostics already needed them.
	if c.Main != "" {
		return json.Marshal(struct {
			registryPaths
			Head string `json:"head"`
			Main string `json:"main"`
			newMaps
		}{c.registryPaths, c.Head, c.Main, c.newMaps})
	}
	return json.Marshal(struct {
		registryPaths
		Base     string          `json:"base,omitempty"`
		Head     string          `json:"head,omitempty"`
		BaseTree string          `json:"base_tree,omitempty"`
		HeadTree string          `json:"head_tree,omitempty"`
		Logs     json.RawMessage `json:"logs,omitempty"`
	}{c.registryPaths, c.Base, c.Head, c.BaseTree, c.HeadTree, c.Logs})
}

type projection struct {
	State        string        `json:"state"`
	Mode         string        `json:"mode,omitempty"`
	Entries      *[]comparison `json:"entries,omitempty"`
	ObjectFormat string        `json:"object_format,omitempty"`
	// sums holds, by the SHA-256 of its bytes, each go.sum or go.work.sum that names module
	// versions a module_merge map's go mod tidy can read; run writes them beside the comparison,
	// and inputs.bzl downloads those versions into the declared module tree.
	sums map[string][]byte
	// bazelTrees holds, by the SHA-256 of its paths and bytes, the files of each head tree a
	// bazel_format map runs Bazel in that inputs.bzl makes the sealed nested Bazel's inputs from,
	// each by its path in the tree.
	bazelTrees map[string]map[string][]byte
}

// addedMap is what the projection reads of a map an entry adds.
type addedMap struct {
	Kind        string   `json:"kind"`
	PatchesBase string   `json:"patches_base"`
	Sources     []string `json:"sources"`
	BazelFormat bool     `json:"bazel_format"`
}

type gitRepo struct {
	checkout string
	env      []string
}

func (r gitRepo) command(args ...string) *exec.Cmd {
	cmd := exec.Command("git", append([]string{"-C", r.checkout, "-c", "core.attributesFile=" + os.DevNull}, args...)...)
	cmd.Env = append(r.env[:len(r.env):len(r.env)], "GIT_NO_LAZY_FETCH=1")
	return cmd
}

// fetching is command for a read that fetches the objects a blobless checkout lacks. Of a
// variable Env names twice, exec passes the last value.
func (r gitRepo) fetching(args ...string) *exec.Cmd {
	cmd := r.command(args...)
	cmd.Env = append(cmd.Env, "GIT_NO_LAZY_FETCH=0")
	return cmd
}

func gitError(args []string, err error) error {
	var exit *exec.ExitError
	if errors.As(err, &exit) && len(exit.Stderr) != 0 {
		return fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(exit.Stderr)))
	}
	return fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
}

func (r gitRepo) read(args ...string) (string, error) {
	out, err := r.command(args...).Output()
	if err != nil {
		return "", gitError(args, err)
	}
	return string(out), nil
}

func (r gitRepo) line(args ...string) (string, error) {
	out, err := r.read(args...)
	return strings.TrimSpace(out), err
}

func (r gitRepo) commit(ref string) (string, error) {
	return r.line("rev-parse", "--verify", ref+"^{commit}")
}

// file returns the blob at path in rev, fetching it in a blobless checkout, and false where rev
// has no regular file at path or path names nothing inside the repository.
func (r gitRepo) file(rev, path string) ([]byte, bool, error) {
	if !filepath.IsLocal(path) {
		return nil, false, nil
	}
	entry, err := r.line("--literal-pathspecs", "ls-tree", rev, "--", path)
	fields := strings.Fields(entry)
	if err != nil || len(fields) < 2 || fields[0] == "120000" || fields[1] != "blob" {
		return nil, false, err
	}
	args := []string{"cat-file", "blob", rev + ":" + path}
	out, err := r.fetching(args...).Output()
	if err != nil {
		return nil, false, gitError(args, err)
	}
	return out, true, nil
}

// readAdded reads each added map at head. A map that is missing or does not parse adds nothing
// here: the registry test reads it and refuses it with the map's own error.
func (r gitRepo) readAdded(head string, added map[string]bool) ([]addedMap, error) {
	var out []addedMap
	for _, id := range slices.Sorted(maps.Keys(added)) {
		raw, present, err := r.file(head, registry+id+"/manifest.json")
		if err != nil {
			return nil, err
		}
		var m addedMap
		if present && json.Unmarshal(raw, &m) == nil {
			out = append(out, m)
		}
	}
	return out, nil
}

// patchesBase is m's patches_base where it is a commit that main reaches, and empty otherwise. The
// pack then lacks it, and the test refuses the map: a patches_base that is no commit, a tag of one
// included, or a commit of the move's own branch, which passes the branch's test and is gone from
// main once a squash merge lands it.
func (r gitRepo) patchesBase(m addedMap, main string) (string, error) {
	if !oid.MatchString(m.PatchesBase) {
		return "", nil
	}
	if found, err := r.commit(m.PatchesBase); err != nil || found != m.PatchesBase {
		return "", nil
	}
	_, err := r.read("merge-base", "--is-ancestor", m.PatchesBase, main)
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return m.PatchesBase, nil
}

// fileAt is the file at path in rev.
type fileAt struct{ rev, path string }

// moduleMergeSums adds to sums, by the SHA-256 of its bytes, each go.sum and go.work.sum that names
// module versions the go mod tidy of the module_merge map m can read. The test folds the sources on
// the entry's base and, for a patch's preimages, on patchesBase where it is set. Each tidy starts
// from what those sources require, so it reads versions that their go.sum files name and, where the
// sources share a workspace, versions that the root go.work.sum names; the base's tidy ends at what
// the head's root go.sum names.
func (r gitRepo) moduleMergeSums(m addedMap, span endpoints, patchesBase string, sums map[string][]byte) error {
	files := []fileAt{{span.after, "go.sum"}, {span.before, "go.work.sum"}}
	if patchesBase != "" {
		files = append(files, fileAt{patchesBase, "go.work.sum"})
	}
	for _, source := range m.Sources {
		files = append(files, fileAt{span.before, path.Join(source, "go.sum")})
		if patchesBase != "" {
			files = append(files, fileAt{patchesBase, path.Join(source, "go.sum")})
		}
	}
	for _, f := range files {
		raw, present, err := r.file(f.rev, f.path)
		if err != nil {
			return err
		}
		// The downloader reads the files one after another, so each ends its last line.
		if present && len(raw) > 0 {
			if raw[len(raw)-1] != '\n' {
				raw = append(raw, '\n')
			}
			key := sha256.Sum256(raw)
			sums[hex.EncodeToString(key[:])] = raw
		}
	}
	return nil
}

// bazelTreeFiles are the files of a tree from which inputs.bzl makes the inputs of a nested Bazel
// that runs in it with no network (tools/moves/internal/sealedbazel/repository_cache.bzl).
var bazelTreeFiles = []string{"MODULE.bazel.lock", ".bazelversion", ".github/ci-tools.yaml", "go.work.sum", "go.sum"}

// bazelTree adds to trees, by the SHA-256 of its paths and bytes, the files of rev that a nested
// Bazel's inputs are made from: bazelTreeFiles, go.work, or the root go.mod whose go line names
// the Go SDK where rev has no go.work, and the go.sum of each module go.work uses, which with the
// root's sums name the module versions the tree's go_deps can fetch. A bazel_format map runs
// Bazel in the tree it makes, which is the head's wherever the map regenerates; patches_base
// takes the kind transform alone, which runs no Bazel.
func (r gitRepo) bazelTree(rev string, trees map[string]map[string][]byte) error {
	files := map[string][]byte{}
	read := func(p string) ([]byte, bool, error) {
		raw, present, err := r.file(rev, p)
		if present {
			files[p] = raw
		}
		return raw, present, err
	}
	for _, p := range bazelTreeFiles {
		if _, _, err := read(p); err != nil {
			return err
		}
	}
	work, present, err := read("go.work")
	if err != nil {
		return err
	}
	if !present {
		if _, _, err := read("go.mod"); err != nil {
			return err
		}
	}
	for _, dir := range workModules(work) {
		if _, _, err := read(path.Join(dir, "go.sum")); err != nil {
			return err
		}
	}
	key := sha256.New()
	for _, p := range slices.Sorted(maps.Keys(files)) {
		fmt.Fprintf(key, "%s\x00%d\x00", p, len(files[p]))
		key.Write(files[p])
	}
	trees[hex.EncodeToString(key.Sum(nil))] = files
	return nil
}

// workModules is the directory, from the tree's root, of each module the go.work file work uses.
func workModules(work []byte) []string {
	var dirs []string
	block := false
	for line := range strings.Lines(string(work)) {
		line, _, _ = strings.Cut(line, "//")
		fields := strings.Fields(line)
		switch {
		case block && len(fields) == 1 && fields[0] == ")":
			block = false
		case block && len(fields) == 1:
			dirs = append(dirs, path.Clean(strings.Trim(fields[0], "\"`")))
		case len(fields) == 2 && fields[0] == "use" && fields[1] == "(":
			block = true
		case len(fields) == 2 && fields[0] == "use":
			dirs = append(dirs, path.Clean(strings.Trim(fields[1], "\"`")))
		}
	}
	return dirs
}

func (r gitRepo) watch(mode string, paths io.Writer) error {
	names := []string{"shallow"}
	if mode == "head" {
		names = append(names, "HEAD", "packed-refs")
		ref, err := r.line("symbolic-ref", "-q", "HEAD")
		var exit *exec.ExitError
		if err == nil {
			names = append(names, ref)
		} else if !errors.As(err, &exit) || exit.ExitCode() != 1 {
			return err
		}
	}
	for _, name := range names {
		path, err := r.read("rev-parse", "--path-format=absolute", "--git-path", name)
		if err != nil {
			return err
		}
		if _, err := io.WriteString(paths, path); err != nil {
			return err
		}
	}
	return nil
}

type endpoints struct{ before, after, main string }

func (r gitRepo) comparisons(mode, base, head string) ([]endpoints, error) {
	if mode == "head" {
		checkoutHead, err := r.commit("HEAD")
		if err != nil {
			return nil, err
		}
		if checkoutHead != head {
			return nil, fmt.Errorf("the checkout's head is %s, not REGISTRY_HEAD_SHA %s", checkoutHead, head)
		}
		raw, err := r.line("merge-base", "--all", head, base)
		if err != nil {
			return nil, err
		}
		bases := strings.Fields(raw)
		if len(bases) != 1 {
			return nil, fmt.Errorf("expected one merge base for %s and %s, got %v", head, base, bases)
		}
		return []endpoints{{bases[0], head, base}}, nil
	}
	if head == base {
		return nil, nil
	}
	span := base + ".." + head
	first, err := r.line("rev-list", "--first-parent", "--parents", "--reverse", span)
	if err != nil {
		return nil, err
	}
	first, _, _ = strings.Cut(first, "\n")
	if words := strings.Fields(first); len(words) < 2 || words[1] != base {
		return nil, fmt.Errorf("registry range base %s is not on the first-parent history of %s", base, head)
	}
	commits, err := r.line("rev-list", "--first-parent", "--full-history", "--reverse", span, "--", strings.TrimSuffix(registry, "/"))
	if err != nil {
		return nil, err
	}
	var out []endpoints
	for entry := range strings.FieldsSeq(commits) {
		parent, err := r.commit(entry + "^1")
		if err != nil {
			return nil, err
		}
		out = append(out, endpoints{parent, entry, parent})
	}
	return out, nil
}

func (r gitRepo) directoryIDs(rev string) ([]string, error) {
	raw, err := r.read("ls-tree", "-d", "-z", "--full-name", "--name-only", rev, "--", registry)
	if err != nil {
		return nil, err
	}
	var out []string
	for name := range strings.SplitSeq(raw, "\x00") {
		if id, ok := strings.CutPrefix(name, registry); ok {
			out = append(out, id)
		}
	}
	return out, nil
}

func directoryID(path string) string {
	id, _, _ := strings.Cut(strings.TrimPrefix(path, registry), "/")
	return id
}

// Keep the traversal order of the log keys in the JSON object so existing inputs stay byte-identical.
func (r gitRepo) orderingLogs(tip, stop string, candidates map[string]bool) (json.RawMessage, error) {
	var logs strings.Builder
	logs.WriteByte('{')
	seen := map[string]bool{}
	var visit func(string, string) error
	visit = func(tip, stop string) error {
		key := tip + " " + stop
		if seen[key] {
			return nil
		}
		raw, err := r.read("log", "--first-parent", "--diff-merges=first-parent", "--reverse", "--no-renames", "--diff-filter=A", "--name-only", "-z", "--format=%x00%H %P", tip, "^"+stop, "--", registry)
		if err != nil {
			return err
		}
		if len(seen) > 0 {
			logs.WriteByte(',')
		}
		seen[key] = true
		value, err := json.Marshal([]byte(raw))
		if err != nil {
			return err
		}
		fmt.Fprintf(&logs, "%q:%s", key, value)
		var words []string
		touched := map[string]bool{}
		// A terminal field flushes the last commit's paths.
		for field := range strings.SplitSeq(raw+"\x00end", "\x00") {
			field = strings.TrimLeft(field, "\n")
			if strings.HasPrefix(field, registry) {
				if id := directoryID(field); candidates[id] {
					touched[id] = true
				}
			} else if field != "" && !strings.Contains(field, "/") {
				if len(words) == 3 && len(touched) > 1 {
					if err := visit(words[2], words[1]); err != nil {
						return err
					}
				}
				words = strings.Fields(field)
				clear(touched)
			}
		}
		return nil
	}
	if err := visit(tip, stop); err != nil {
		return nil, err
	}
	logs.WriteByte('}')
	return json.RawMessage(logs.String()), nil
}

func selectPaths(paths []string, keep func(string) bool) []byte {
	var kept []string
	for _, path := range paths {
		if keep(path) {
			kept = append(kept, path)
		}
	}
	return []byte(strings.Join(kept, "\x00"))
}

func (r gitRepo) collect(mode, base, head string, pack io.Writer) (projection, error) {
	var data projection
	ranges, err := r.comparisons(mode, base, head)
	if err != nil {
		return data, err
	}
	idsByRev := map[string][]string{}
	ids := func(rev string) ([]string, error) {
		if saved, ok := idsByRev[rev]; ok {
			return saved, nil
		}
		paths, err := r.directoryIDs(rev)
		idsByRev[rev] = paths
		return paths, err
	}
	entries := []comparison{}
	trees, commits := map[string]bool{}, map[string]bool{}
	sums, bazelTrees := map[string][]byte{}, map[string]map[string][]byte{}
	for _, span := range ranges {
		atBase, err := ids(span.before)
		if err != nil {
			return data, err
		}
		atHead, err := ids(span.after)
		if err != nil {
			return data, err
		}
		raw, err := r.read("diff-tree", "-r", "-z", "--no-renames", "--name-only", span.before, span.after, "--", registry)
		if err != nil {
			return data, err
		}
		var atMain []string
		if raw != "" {
			atMain, err = ids(span.main)
			if err != nil {
				return data, err
			}
		}
		changed := strings.Split(strings.TrimSuffix(raw, "\x00"), "\x00")
		relevant := map[string]bool{}
		for _, path := range changed {
			id := directoryID(path)
			if slices.Contains(atBase, id) || slices.Contains(atHead, id) || slices.Contains(atMain, id) {
				relevant[id] = true
			}
		}
		added := map[string]bool{}
		for _, id := range atHead {
			if !slices.Contains(atBase, id) {
				added[id] = true
			}
		}
		if len(relevant) == 0 && len(added) == 0 {
			continue
		}
		keep := func(id string) bool { return relevant[id] }
		entry := comparison{registryPaths: registryPaths{
			BaseIDs: selectPaths(atBase, keep),
			HeadIDs: selectPaths(atHead, func(id string) bool { return relevant[id] || added[id] }),
			MainIDs: selectPaths(atMain, keep),
			Changed: selectPaths(changed, func(path string) bool { return relevant[directoryID(path)] }),
		}}
		for id := range relevant {
			if slices.Contains(atHead, id) && slices.Contains(atMain, id) {
				entry.Head, entry.Main = span.after, span.main
				break
			}
		}
		if len(added) > 0 {
			entry.Base, entry.Head = span.before, span.after
			entry.BaseTree, err = r.line("rev-parse", span.before+"^{tree}")
			if err != nil {
				return data, err
			}
			entry.HeadTree, err = r.line("rev-parse", span.after+"^{tree}")
			if err != nil {
				return data, err
			}
			entry.Logs, err = r.orderingLogs(span.after, span.before, added)
			if err != nil {
				return data, err
			}
			trees[entry.BaseTree], trees[entry.HeadTree] = true, true
			read, err := r.readAdded(span.after, added)
			if err != nil {
				return data, err
			}
			for _, m := range read {
				patchesBase, err := r.patchesBase(m, span.main)
				if err != nil {
					return data, err
				}
				if patchesBase != "" {
					commits[patchesBase] = true
				}
				if m.Kind == "module_merge" {
					if err := r.moduleMergeSums(m, span, patchesBase, sums); err != nil {
						return data, err
					}
				}
				if m.BazelFormat {
					if err := r.bazelTree(span.after, bazelTrees); err != nil {
						return data, err
					}
				}
			}
		}
		entries = append(entries, entry)
	}
	data = projection{State: "base", Mode: mode, Entries: &entries, sums: sums, bazelTrees: bazelTrees}
	if len(trees) != 0 {
		data.ObjectFormat, err = r.line("rev-parse", "--show-object-format")
		if err != nil {
			return data, err
		}
		if err := r.writePack(pack, trees, commits); err != nil {
			return data, err
		}
	}
	return data, nil
}

func (r gitRepo) writePack(out io.Writer, trees, commits map[string]bool) error {
	ids := slices.Sorted(maps.Keys(trees))
	// Each patches_base commit goes in with its complete tree and none of its history: --shallow
	// stops the walk at it, so its parents stay out of the pack.
	for _, commit := range slices.Sorted(maps.Keys(commits)) {
		ids = append(ids, "--shallow "+commit, commit)
	}
	// The sandbox has no origin. Fetch missing blobs here in a blobless checkout, and
	// include the complete trees so regenerating a move checks even files outside the map.
	args := []string{"pack-objects", "--stdout", "--revs", "--threads=1", "--no-reuse-object", "--no-reuse-delta"}
	cmd := r.fetching(args...)
	cmd.Stdin = strings.NewReader(strings.Join(ids, "\n") + "\n")
	cmd.Stdout, cmd.Stderr = out, os.Stderr
	if err := cmd.Run(); err != nil {
		return gitError(args, err)
	}
	return nil
}

func project(checkout string, pack io.Writer) (projection, error) {
	var data projection
	base := os.Getenv("LEGION_BASE_SHA")
	if kind, set := os.LookupEnv("CI_COMPARISON_KIND"); set {
		if kind != "none" || base != "" {
			return data, errors.New("a run has either LEGION_BASE_SHA or CI_COMPARISON_KIND=none")
		}
		return projection{State: "none"}, nil
	}
	if base == "" {
		return projection{State: "unset"}, nil
	}
	if !oid.MatchString(base) {
		return data, fmt.Errorf("LEGION_BASE_SHA is not a full commit ID: %q", base)
	}
	mode, named := os.LookupEnv("REGISTRY_MODE")
	if !named {
		mode = "head"
	}
	if mode != "head" && mode != "merged-range" {
		return data, fmt.Errorf("REGISTRY_MODE must be head or merged-range, not %q", mode)
	}
	selectedHead := os.Getenv("REGISTRY_HEAD_SHA")
	if selectedHead != "" && !oid.MatchString(selectedHead) {
		return data, fmt.Errorf("REGISTRY_HEAD_SHA is not a full commit ID: %q", selectedHead)
	}
	if selectedHead == "" && named {
		return data, fmt.Errorf("REGISTRY_MODE=%s needs REGISTRY_HEAD_SHA", mode)
	}
	r := gitRepo{checkout: checkout, env: append(slices.DeleteFunc(os.Environ(), func(value string) bool {
		return strings.HasPrefix(value, "GIT_")
	}), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_ATTR_NOSYSTEM=1",
		"GIT_NO_REPLACE_OBJECTS=1", "GIT_TERMINAL_PROMPT=0", "LC_ALL=C")}
	if err := r.watch(mode, os.Stdout); err != nil {
		return data, err
	}
	shallow, err := r.line("rev-parse", "--is-shallow-repository")
	if err != nil {
		return data, err
	}
	if shallow != "false" {
		return data, errors.New("incomplete history: fetch the full commit history before running the registry test")
	}
	head := selectedHead
	if head == "" {
		head = "HEAD"
	}
	head, err = r.commit(head)
	if err != nil {
		return data, err
	}
	base, err = r.commit(base)
	if err != nil {
		return data, err
	}
	if selectedHead != "" && selectedHead != head {
		return data, fmt.Errorf("REGISTRY_HEAD_SHA %s does not name a commit", selectedHead)
	}
	return r.collect(mode, base, head, pack)
}

func run(checkout, out string) error {
	pack, err := os.Create(filepath.Join(out, "trees.pack"))
	if err != nil {
		return err
	}
	data, err := project(checkout, pack)
	if err := errors.Join(err, pack.Close()); err != nil {
		return err
	}
	// A directory named by its go.sum's own hash, not by a commit, keeps the module download's
	// action key (inputs.bzl) the same for every head whose go.sum files are the same.
	for key, content := range data.sums {
		dir := filepath.Join(out, "modules", key)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, "go.sum"), content, 0o644); err != nil {
			return err
		}
	}
	for key, files := range data.bazelTrees {
		for p, content := range files {
			file := filepath.Join(out, "bazel_format", key, filepath.FromSlash(p))
			if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
				return err
			}
			if err := os.WriteFile(file, content, 0o644); err != nil {
				return err
			}
		}
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return err
	}
	// Preserve the previous JSON separators. Every string is an enum, object ID, base64
	// value, or a pair of object IDs, so neither separator can appear inside a string.
	spaced := strings.NewReplacer(",", ", ", ":", ": ").Replace(string(raw)) + "\n"
	return os.WriteFile(filepath.Join(out, "comparison.json"), []byte(spaced), 0o644)
}

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: registryinputs CHECKOUT OUTPUT_DIRECTORY")
		os.Exit(2)
	}
	if err := run(os.Args[1], os.Args[2]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
