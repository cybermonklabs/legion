package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"go/build/constraint"
	"go/parser"
	"go/token"
	"io"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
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
	programs     map[string][]programFile
}

type programFile struct {
	name   string
	source []byte
}

type addedMap struct {
	id          string
	Kind        string   `json:"kind"`
	PatchesBase string   `json:"patches_base"`
	Sources     []string `json:"sources"`
	Splitter    []string `json:"splitter"`
	Joiner      []string `json:"joiner"`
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
		m := addedMap{id: id}
		if present && json.Unmarshal(raw, &m) == nil {
			out = append(out, m)
		}
	}
	return out, nil
}

func goRunFiles(argv []string) []string {
	if len(argv) < 3 || argv[0] != "go" || argv[1] != "run" {
		return nil
	}
	n := 2
	for n < len(argv) && strings.HasSuffix(argv[n], ".go") {
		n++
	}
	return argv[2:n]
}

var goosGoarch = strings.Fields("aix android darwin dragonfly freebsd hurd illumos ios js linux nacl netbsd openbsd plan9 solaris wasip1 windows zos " +
	"386 amd64 amd64p32 arm armbe arm64 arm64be loong64 mips mipsle mips64 mips64le mips64p32 mips64p32le ppc ppc64 ppc64le riscv riscv64 s390 s390x sparc sparc64 wasm")

func goName(name string) bool {
	if path.Base(name) != name || !filepath.IsLocal(name) || strings.HasPrefix(name, "-") || strings.HasSuffix(name, "_test.go") {
		return false
	}
	_, suffix, found := strings.Cut(strings.TrimSuffix(name, ".go"), "_")
	if !found {
		return true
	}
	parts := strings.Split(suffix, "_")
	return !slices.Contains(goosGoarch, parts[len(parts)-1])
}

func (r gitRepo) mapPrograms(m addedMap, head string, programs map[string][]programFile) error {
	dir := registry + m.id
	tree, err := r.line("rev-parse", "--verify", head+":"+dir)
	if err != nil {
		return err
	}
	for role, argv := range map[string][]string{"splitter": m.Splitter, "joiner": m.Joiner} {
		files := goRunFiles(argv)
		var sources []programFile
		for _, name := range files {
			if !goName(name) || slices.ContainsFunc(sources, func(f programFile) bool { return f.name == name }) {
				break
			}
			raw, present, err := r.file(head, dir+"/"+name)
			if err != nil {
				return err
			}
			if !present {
				break
			}
			source, alike := unconstrained(raw)
			if !alike {
				break
			}
			sources = append(sources, programFile{name, source})
		}
		if len(files) > 0 && len(sources) == len(files) {
			programs[tree+"-"+role] = sources
		}
	}
	return nil
}

func unconstrained(source []byte) ([]byte, bool) {
	file, err := parser.ParseFile(token.NewFileSet(), "", source, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		return nil, false
	}
	for _, spec := range file.Imports {
		if imported, err := strconv.Unquote(spec.Path.Value); err != nil || imported == "C" {
			return nil, false
		}
	}
	var out []byte
	last, goBuild := 0, false
	for _, group := range file.Comments {
		for _, comment := range group.List {
			if strings.HasPrefix(comment.Text[2:], "go:embed") {
				return nil, false
			}
			if comment.Slash > file.Package {
				continue
			}
			if constraint.IsGoBuild(comment.Text) {
				expr, err := constraint.Parse(comment.Text)
				if err != nil || goBuild || constraint.GoVersion(expr) != "" {
					return nil, false
				}
				goBuild = true
			} else if !constraint.IsPlusBuild(comment.Text) {
				continue
			}
			start := int(comment.Slash - file.FileStart)
			out = append(out, source[last:start]...)
			last = start + bytes.IndexByte(source[start:], '\n')
		}
	}
	if last == 0 {
		return source, true
	}
	return append(out, source[last:]...), true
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
	sums := map[string][]byte{}
	programs := map[string][]programFile{}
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
				patchesBase := ""
				if oid.MatchString(m.PatchesBase) {
					if found, err := r.commit(m.PatchesBase); err == nil && found == m.PatchesBase {
						commits[found], patchesBase = true, found
					}
				}
				if err := r.mapPrograms(m, span.after, programs); err != nil {
					return data, err
				}
				if m.Kind != "module_merge" {
					continue
				}
				reads := [][2]string{{span.after, "go.sum"}, {span.before, "go.work.sum"}}
				if patchesBase != "" {
					reads = append(reads, [2]string{patchesBase, "go.work.sum"})
				}
				for _, source := range m.Sources {
					reads = append(reads, [2]string{span.before, path.Join(source, "go.sum")})
					if patchesBase != "" {
						reads = append(reads, [2]string{patchesBase, path.Join(source, "go.sum")})
					}
				}
				for _, at := range reads {
					raw, present, err := r.file(at[0], at[1])
					if err != nil {
						return data, err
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
		}
		entries = append(entries, entry)
	}
	data = projection{State: "base", Mode: mode, Entries: &entries, sums: sums, programs: programs}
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
	args := []string{"pack-objects", "--stdout", "--revs", "--threads=1", "--no-reuse-object", "--no-reuse-delta"}
	cmd := r.command(args...)
	cmd.Env[len(cmd.Env)-1] = "GIT_NO_LAZY_FETCH=0"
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
	git := os.Getenv("LEGION_REGISTRY_GIT")
	if git == "" {
		git = "git"
	}
	r := gitRepo{checkout: checkout, git: git, env: append(slices.DeleteFunc(os.Environ(), func(value string) bool {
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
	for key, content := range data.sums {
		dir := filepath.Join(out, "modules", key)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, "go.sum"), content, 0o644); err != nil {
			return err
		}
	}
	order := map[string][]string{}
	for key, files := range data.programs {
		dir := filepath.Join(out, "programs", key)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		for _, file := range files {
			if err := os.WriteFile(filepath.Join(dir, file.name), file.source, 0o644); err != nil {
				return err
			}
			order[key] = append(order[key], file.name)
		}
	}
	if len(order) > 0 {
		raw, err := json.Marshal(order)
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(out, "programs.json"), raw, 0o644); err != nil {
			return err
		}
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return err
	}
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
