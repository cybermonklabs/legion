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
	sums         map[string][]byte
}

type addedMap struct {
	Kind        string   `json:"kind"`
	PatchesBase string   `json:"patches_base"`
	Sources     []string `json:"sources"`
}

type gitRepo struct {
	checkout string
	git      string
	env      []string
}

func (r gitRepo) command(args ...string) *exec.Cmd {
	cmd := exec.Command(r.git, append([]string{"-C", r.checkout, "-c", "core.attributesFile=" + os.DevNull}, args...)...)
	cmd.Env = append(r.env[:len(r.env):len(r.env)], "GIT_NO_LAZY_FETCH=1")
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
	cmd := r.command(args...)
	cmd.Env[len(cmd.Env)-1] = "GIT_NO_LAZY_FETCH=0"
	out, err := cmd.Output()
	if err != nil {
		return nil, false, gitError(args, err)
	}
	return out, true, nil
}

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

func (r gitRepo) mapInputs(before, after string, added, commits map[string]bool, sums map[string][]byte) error {
	read, err := r.readAdded(after, added)
	if err != nil {
		return err
	}
	for _, m := range read {
		patchesBase := ""
		if oid.MatchString(m.PatchesBase) {
			if found, err := r.commit(m.PatchesBase); err == nil && found == m.PatchesBase {
				commits[found], patchesBase = true, found
			}
		}
		if m.Kind != "module_merge" {
			continue
		}
		reads := [][2]string{{after, "go.sum"}, {before, "go.work.sum"}}
		if patchesBase != "" {
			reads = append(reads, [2]string{patchesBase, "go.work.sum"})
		}
		for _, source := range m.Sources {
			reads = append(reads, [2]string{before, path.Join(source, "go.sum")})
			if patchesBase != "" {
				reads = append(reads, [2]string{patchesBase, path.Join(source, "go.sum")})
			}
		}
		for _, at := range reads {
			raw, present, err := r.file(at[0], at[1])
			if err != nil {
				return err
			}
			if present && len(raw) > 0 {
				if raw[len(raw)-1] != '\n' {
					raw = append(raw, '\n')
				}
				key := sha256.Sum256(raw)
				sums[hex.EncodeToString(key[:])] = raw
			}
		}
	}
	return nil
}

func (r gitRepo) watch(head bool, paths io.Writer) error {
	names := []string{"shallow"}
	if head {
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

func (r gitRepo) orderingWalks(tip, stop string, candidates map[string]bool, walk func(tip, stop, log string) error) error {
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
		seen[key] = true
		if err := walk(tip, stop, raw); err != nil {
			return err
		}
		var words []string
		touched := map[string]bool{}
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
	return visit(tip, stop)
}

func (r gitRepo) orderingLogs(tip, stop string, candidates map[string]bool) (json.RawMessage, error) {
	var logs strings.Builder
	logs.WriteByte('{')
	err := r.orderingWalks(tip, stop, candidates, func(tip, stop, raw string) error {
		if logs.Len() > 1 {
			logs.WriteByte(',')
		}
		value, err := json.Marshal([]byte(raw))
		if err != nil {
			return err
		}
		fmt.Fprintf(&logs, "%q:%s", tip+" "+stop, value)
		return nil
	})
	if err != nil {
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
	sums := map[string][]byte{}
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
			if err := r.mapInputs(span.before, span.after, added, commits, sums); err != nil {
				return data, err
			}
		}
		entries = append(entries, entry)
	}
	data = projection{State: "base", Mode: mode, Entries: &entries, sums: sums}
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
	for _, commit := range slices.Sorted(maps.Keys(commits)) {
		ids = append(ids, "--shallow "+commit, commit)
	}
	return r.packObjects(out, ids, "--revs")
}

func (r gitRepo) packObjects(out io.Writer, lines []string, options ...string) error {
	args := append(append([]string{"pack-objects", "--stdout"}, options...), "--threads=1", "--no-reuse-object", "--no-reuse-delta")
	cmd := r.command(args...)
	cmd.Env[len(cmd.Env)-1] = "GIT_NO_LAZY_FETCH=0"
	cmd.Stdin = strings.NewReader(strings.Join(lines, "\n") + "\n")
	cmd.Stdout, cmd.Stderr = out, os.Stderr
	if err := cmd.Run(); err != nil {
		return gitError(args, err)
	}
	return nil
}

type selection struct{ state, base, mode, head string }

func readSelection() (selection, error) {
	base := os.Getenv("LEGION_BASE_SHA")
	if kind, set := os.LookupEnv("CI_COMPARISON_KIND"); set {
		if kind != "none" || base != "" {
			return selection{}, errors.New("a run has either LEGION_BASE_SHA or CI_COMPARISON_KIND=none")
		}
		return selection{state: "none"}, nil
	}
	if base == "" {
		return selection{state: "unset"}, nil
	}
	if !oid.MatchString(base) {
		return selection{}, fmt.Errorf("LEGION_BASE_SHA is not a full commit ID: %q", base)
	}
	mode, named := os.LookupEnv("REGISTRY_MODE")
	if !named {
		mode = "head"
	}
	if mode != "head" && mode != "merged-range" {
		return selection{}, fmt.Errorf("REGISTRY_MODE must be head or merged-range, not %q", mode)
	}
	head := os.Getenv("REGISTRY_HEAD_SHA")
	if head != "" && !oid.MatchString(head) {
		return selection{}, fmt.Errorf("REGISTRY_HEAD_SHA is not a full commit ID: %q", head)
	}
	if head == "" && named {
		return selection{}, fmt.Errorf("REGISTRY_MODE=%s needs REGISTRY_HEAD_SHA", mode)
	}
	return selection{state: "base", base: base, mode: mode, head: head}, nil
}

func openRepo(checkout string, watchHead bool, paths io.Writer, purpose string) (gitRepo, error) {
	git := os.Getenv("LEGION_REGISTRY_GIT")
	if git == "" {
		git = "git"
	}
	r := gitRepo{checkout: checkout, git: git, env: append(slices.DeleteFunc(os.Environ(), func(value string) bool {
		return strings.HasPrefix(value, "GIT_")
	}), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_ATTR_NOSYSTEM=1",
		"GIT_NO_REPLACE_OBJECTS=1", "GIT_TERMINAL_PROMPT=0", "LC_ALL=C")}
	if err := r.watch(watchHead, paths); err != nil {
		return r, err
	}
	shallow, err := r.line("rev-parse", "--is-shallow-repository")
	if err != nil {
		return r, err
	}
	if shallow != "false" {
		return r, errors.New("incomplete history: fetch the full commit history before " + purpose)
	}
	return r, nil
}

func project(checkout string, pack io.Writer) (projection, error) {
	selected, err := readSelection()
	if err != nil {
		return projection{}, err
	}
	if selected.state != "base" {
		return projection{State: selected.state}, nil
	}
	r, err := openRepo(checkout, selected.mode == "head", os.Stdout, "running the registry test")
	if err != nil {
		return projection{}, err
	}
	head := selected.head
	if head == "" {
		head = "HEAD"
	}
	head, err = r.commit(head)
	if err != nil {
		return projection{}, err
	}
	base, err := r.commit(selected.base)
	if err != nil {
		return projection{}, err
	}
	if selected.head != "" && selected.head != head {
		return projection{}, fmt.Errorf("REGISTRY_HEAD_SHA %s does not name a commit", selected.head)
	}
	return r.collect(selected.mode, base, head, pack)
}

func writeModules(out string, sums map[string][]byte) error {
	for key, content := range sums {
		dir := filepath.Join(out, "modules", key)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, "go.sum"), content, 0o644); err != nil {
			return err
		}
	}
	return nil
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
	if err := writeModules(out, data.sums); err != nil {
		return err
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return err
	}
	spaced := strings.NewReplacer(",", ", ", ":", ": ").Replace(string(raw)) + "\n"
	return os.WriteFile(filepath.Join(out, "comparison.json"), []byte(spaced), 0o644)
}

var subcommands = map[string]func(args []string) int{}

func main() {
	if len(os.Args) > 1 {
		if command, ok := subcommands[os.Args[1]]; ok {
			os.Exit(command(os.Args[2:]))
		}
	}
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: registryinputs CHECKOUT OUTPUT_DIRECTORY")
		os.Exit(2)
	}
	if err := run(os.Args[1], os.Args[2]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
