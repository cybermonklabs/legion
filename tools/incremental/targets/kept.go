package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/legion/tools/incremental/gotests/steps"
)

// answer is what Bazel said of the targets of a list, with what each answer rests on. On a later commit where all of that is as it was, the answer
// holds and nobody asks Bazel again.
//
// What Bazel says of a target follows from the build files of the packages that it reaches, the names of the files in them (globs), the content of
// the files that the answer holds, and what counts for all targets: how Bazel and the modules outside are set up, the flags, and the variables that
// Bazel takes from outside.
type answer struct {
	// Global is the digest of what counts for all targets.
	Global string `json:"global"`
	// Packages are the Bazel packages that the targets reach, each directory with the digest of its build file and of the names of its files.
	Packages map[string]string `json:"packages"`
	// Files are the files of the repository whose content an answer holds, with that content's digest.
	Files   map[string]string `json:"files"`
	Targets map[string]said   `json:"targets"`
	// Outside are what the repositories that this module defines read when Bazel made them, each with its digest.
	Outside map[string]string `json:"outside"`
}

// targets are the answers, also where there is no answer at all.
func (a *answer) targets() map[string]said {
	if a == nil {
		return nil
	}
	return a.Targets
}

// said is what Bazel said of one target. None says why it is no Go test that the plug-in runs, and Unknown why nobody knows how it is built.
// Packages, Files and Outside are what the answer rests on, beside what counts for all, and Unkept says why it is asked again each time.
type said struct {
	Built    string   `json:"built,omitempty"`
	Starts   []string `json:"starts,omitempty"`
	Lists    []string `json:"lists,omitempty"`
	None     string   `json:"none,omitempty"`
	Unknown  string   `json:"unknown,omitempty"`
	Packages []string `json:"packages,omitempty"`
	Files    []string `json:"files,omitempty"`
	Outside  []string `json:"outside,omitempty"`
	Unkept   string   `json:"unkept,omitempty"`
}

// globalNames are the files that count for every target wherever they are: they say how Bazel itself, the modules outside this repository and the
// locks of packages are set up.
var globalNames = regexp.MustCompile(`(^|/)(MODULE\.bazel|[^/]*\.MODULE\.bazel|MODULE\.bazel\.lock|WORKSPACE(\.bazel|\.bzlmod)?|[^/]*\.bzl|[^/]*\.bazelrc|\.bazelversion|` +
	`\.bazelignore|go\.mod|go\.sum|go\.work|go\.work\.sum|pnpm-lock\.yaml|pnpm-workspace\.yaml|bun\.lockb?|package-lock\.json|yarn\.lock|\.npmrc)$`)

// named are the labels that a file of the setup names, such as a patch, a toolchain or a program that starts each test. A label of another
// repository (@name//...) is left out: what those repositories read is in the rests outside.
var named = regexp.MustCompile(`(@@?[A-Za-z0-9_.~+-]*)?//([A-Za-z0-9_.+/-]*)(?::([^"'\s,)\]}]*))?`)

// taken are the flags whose variable Bazel takes from outside when the flag gives no value.
var taken = regexp.MustCompile(`--(?:action_env|host_action_env|repo_env)=([A-Za-z_][A-Za-z0-9_]*)(?:\s|$)`)

// global is the digest of what counts for every target. It holds this program too, since another one may say another thing.
func global(root, flags string) (string, error) {
	var parts []string
	self, err := os.Executable()
	if err != nil {
		return "", err
	}
	held, err := steps.Content(self)
	if err != nil {
		return "", err
	}
	parts = append(parts, "program "+held, "flags "+flags)
	out, err := exec.Command("git", "-C", root, "ls-files", "-z", "--cached", "--others", "--exclude-standard").Output()
	if err != nil {
		return "", fmt.Errorf("the files of the repository: %w", err)
	}
	var setup []string
	for name := range strings.SplitSeq(string(out), "\x00") {
		if name != "" && globalNames.MatchString(name) {
			setup = append(setup, name)
		}
	}
	slices.Sort(setup)
	setup = slices.Compact(setup)
	texts := []string{flags}
	for _, name := range setup {
		held, err := steps.Content(filepath.Join(root, name))
		if errors.Is(err, fs.ErrNotExist) {
			held = "absent"
		} else if err != nil {
			return "", err
		}
		parts = append(parts, name+" "+held)
		if strings.HasSuffix(name, "MODULE.bazel") || strings.HasSuffix(name, "bazelrc") {
			text, err := os.ReadFile(filepath.Join(root, name))
			if err != nil {
				return "", err
			}
			texts = append(texts, string(text))
		}
	}
	// What the setup names in this repository counts as well: a file by its content with the build file that gives it, a package by its own
	// digest. A visibility (__pkg__, __subpackages__) names no file.
	names := map[string]bool{}
	for _, text := range texts {
		for _, m := range named.FindAllStringSubmatch(text, -1) {
			if m[1] != "" && m[1] != "@" && m[1] != "@@" {
				continue
			}
			dir, name := strings.TrimSuffix(m[2], "/"), m[3]
			file := path.Join(dir, name)
			switch {
			case strings.HasSuffix(dir, "/...") || dir == "...":
				names["tree "+strings.TrimSuffix(strings.TrimSuffix(dir, "..."), "/")] = true
			case name == "__pkg__" || name == "__subpackages__":
			case name != "" && isFile(filepath.Join(root, file)):
				names["build "+dir] = true
				names["file "+file] = true
			default:
				names["package "+dir] = true
				if name != "" && name != "all" && name != "*" && name != "all-targets" {
					names["file "+file] = true
				}
			}
		}
		for _, word := range strings.FieldsFunc(text, func(r rune) bool { return r == ' ' || r == '\t' || r == '\n' || r == '=' || r == '"' }) {
			if filepath.IsLocal(word) && strings.Contains(word, "/") {
				if info, err := os.Stat(filepath.Join(root, word)); err == nil && info.Mode().IsRegular() {
					names["file "+word] = true
				}
			}
		}
		for _, m := range taken.FindAllStringSubmatch(text, -1) {
			names["variable "+m[1]] = true
		}
	}
	names["variable PATH"] = true
	for _, one := range slices.Sorted(maps.Keys(names)) {
		kind, name, _ := strings.Cut(one, " ")
		switch kind {
		case "package":
			parts = append(parts, one+" "+packageDigest(root, name))
		case "build":
			parts = append(parts, one+" "+buildDigest(filepath.Join(root, name)))
		case "tree":
			held, err := steps.Content(filepath.Join(root, name))
			if err != nil {
				held = "absent"
			}
			parts = append(parts, one+" "+held)
		case "file":
			held, err := steps.Content(filepath.Join(root, name))
			if err != nil {
				held = "absent"
			}
			parts = append(parts, one+" "+held)
		case "variable":
			value, set := os.LookupEnv(name)
			parts = append(parts, fmt.Sprintf("%s %t %s", one, set, value))
		}
	}
	return digest(parts...), nil
}

// packageDigest is the digest of a Bazel package: its build file and the names of all its files and directories, down to the packages below it.
// So a file that a glob would take, or one that a new package takes away, gives another digest.
func packageDigest(root, dir string) string {
	at := filepath.Join(root, dir)
	build := buildDigest(at)
	if build == "no package" {
		return build
	}
	parts := []string{build}
	err := filepath.WalkDir(at, func(name string, d fs.DirEntry, err error) error {
		rel, _ := filepath.Rel(at, name)
		switch {
		case err != nil:
			parts = append(parts, rel+" unreadable")
			return nil
		case name == at:
			return nil
		case d.IsDir() && d.Name() == ".git":
			return filepath.SkipDir
		case d.IsDir():
			if below(name) {
				parts = append(parts, rel+"/ package")
				return filepath.SkipDir
			}
			parts = append(parts, rel+"/")
		case d.Type()&fs.ModeSymlink != 0:
			to, _ := os.Readlink(name)
			parts = append(parts, rel+" -> "+to)
		default:
			parts = append(parts, rel)
		}
		return nil
	})
	if err != nil {
		return "unreadable"
	}
	return digest(parts...)
}

// buildDigest is the digest of the build file of a directory, or "no package".
func buildDigest(at string) string {
	for _, name := range []string{"BUILD.bazel", "BUILD"} {
		if held, err := steps.Content(filepath.Join(at, name)); err == nil {
			return name + " " + held
		}
	}
	return "no package"
}

func isFile(name string) bool {
	info, err := os.Stat(name)
	return err == nil && info.Mode().IsRegular()
}

func below(dir string) bool {
	for _, name := range []string{"BUILD.bazel", "BUILD"} {
		if info, err := os.Stat(filepath.Join(dir, name)); err == nil && !info.IsDir() {
			return true
		}
	}
	return false
}

// closures reads what bazel query --output=streamed_jsonproto says of deps(set(labels)), and gives for each label the packages of this repository
// that it reaches. A query reaches more than a build does, every branch of a select among it, so a kept answer rests on too much and never on too
// little.
func closures(from io.Reader, labels []string) (map[string][]string, error) {
	type rule struct {
		Name      string   `json:"name"`
		RuleInput []string `json:"ruleInput"`
	}
	var one struct {
		Type string `json:"type"`
		Rule *rule  `json:"rule"`
		Made *struct {
			Name string `json:"name"`
			By   string `json:"generatingRule"`
		} `json:"generatedFile"`
		Source *struct {
			Name string `json:"name"`
		} `json:"sourceFile"`
	}
	ids, edges, names := map[string]int{}, [][]int{}, []string{}
	id := func(label string) int {
		label = plainLabel(label)
		if i, ok := ids[label]; ok {
			return i
		}
		ids[label] = len(names)
		names = append(names, label)
		edges = append(edges, nil)
		return len(names) - 1
	}
	lines := bufio.NewScanner(from)
	lines.Buffer(make([]byte, 1<<20), 1<<30)
	read := 0
	for lines.Scan() {
		if len(bytes.TrimSpace(lines.Bytes())) == 0 {
			continue
		}
		one.Rule, one.Made, one.Source = nil, nil, nil
		if err := json.Unmarshal(lines.Bytes(), &one); err != nil {
			return nil, fmt.Errorf("bazel query's line %d: %w", read+1, err)
		}
		read++
		switch {
		case one.Rule != nil:
			from := id(one.Rule.Name)
			for _, to := range one.Rule.RuleInput {
				edges[from] = append(edges[from], id(to))
			}
		case one.Made != nil:
			from := id(one.Made.Name)
			edges[from] = append(edges[from], id(one.Made.By))
		case one.Source != nil:
			id(one.Source.Name)
		}
	}
	if err := lines.Err(); err != nil {
		return nil, err
	}
	if read == 0 {
		return nil, errors.New("bazel query said nothing")
	}
	out := map[string][]string{}
	for _, label := range labels {
		start, ok := ids[plainLabel(label)]
		if !ok {
			return nil, fmt.Errorf("bazel query does not name %s", label)
		}
		seen, todo, packages := map[int]bool{start: true}, []int{start}, map[string]bool{}
		for len(todo) > 0 {
			at := todo[len(todo)-1]
			todo = todo[:len(todo)-1]
			if dir, ok := packageOf(names[at]); ok {
				packages[dir] = true
			}
			for _, to := range edges[at] {
				if !seen[to] {
					seen[to] = true
					todo = append(todo, to)
				}
			}
		}
		out[label] = slices.Sorted(maps.Keys(packages))
	}
	return out, nil
}

// plainLabel writes a label of this repository as //package:name, whatever Bazel wrote before it.
func plainLabel(label string) string {
	if rest, ok := strings.CutPrefix(label, "@@//"); ok {
		return "//" + rest
	}
	if rest, ok := strings.CutPrefix(label, "@//"); ok {
		return "//" + rest
	}
	return label
}

// packageOf gives the package of a label of this repository.
func packageOf(label string) (string, bool) {
	rest, ok := strings.CutPrefix(label, "//")
	if !ok {
		return "", false
	}
	dir, _, _ := strings.Cut(rest, ":")
	return dir, true
}

// outsideRests are what the repositories of this module whose files an answer holds read when Bazel made them, as Bazel noted it beside each one
// in markers: files and directories of this repository, files of the machine, and variables. Such a repository has a name that starts with "+"
// (use_repo_rule, or an extension of this module); what the others hold follows from the modules and their lock, which count for all targets.
// Unknown says why what they read is not known.
func outsideRests(markers, root string, repos []string) (rests []string, unknown string) {
	seen, todo := map[string]bool{}, slices.Clone(repos)
	for len(todo) > 0 {
		repo := todo[len(todo)-1]
		todo = todo[:len(todo)-1]
		if seen[repo] || !strings.HasPrefix(repo, "+") {
			continue
		}
		seen[repo] = true
		if markers == "" {
			return nil, "nobody said where Bazel notes what the repository " + repo + " read"
		}
		text, err := os.ReadFile(filepath.Join(markers, "@"+repo+".marker"))
		if err != nil {
			return nil, "Bazel noted nothing of what the repository " + repo + " read"
		}
		lines := strings.Split(strings.TrimSuffix(string(text), "\n"), "\n")
		for _, line := range lines[1:] {
			key, _, _ := strings.Cut(line, " ")
			kind, what, _ := strings.Cut(unescape(key), ":")
			switch kind {
			case "REPO_MAPPING":
				// Which repository a name stands for follows from the modules.
			case "ENV":
				rests = append(rests, "variable "+what)
			case "FILE", "DIRENTS", "DIRTREE":
				if strings.HasPrefix(what, "/") {
					rests = append(rests, "host "+what)
					continue
				}
				in, name, ok := strings.Cut(strings.TrimPrefix(what, "@@"), "//")
				switch {
				case !ok || !strings.HasPrefix(what, "@@"):
					return nil, "the repository " + repo + " read " + what + ", and nobody knows where that is"
				case in != "":
					todo = append(todo, in)
				case name == "":
					return nil, "the repository " + repo + " read all of this repository"
				default:
					if _, err := os.Lstat(filepath.Join(root, name)); err != nil {
						return nil, "the repository " + repo + " read " + name + ", which is not here"
					}
					rests = append(rests, "file "+name)
				}
			default:
				return nil, "Bazel noted " + kind + " of the repository " + repo + ", which nobody reads here"
			}
		}
	}
	slices.Sort(rests)
	return slices.Compact(rests), ""
}

// unescape undoes what Bazel does to a name in its notes: a space is \s, a new line \n and a backslash \\.
func unescape(text string) string {
	return strings.NewReplacer(`\\`, `\`, `\s`, " ", `\n`, "\n").Replace(text)
}

// outsideDigest is the digest of one input of such a repository as it is here. A directory counts with all that is in it.
func outsideDigest(root, rest string) string {
	kind, name, _ := strings.Cut(rest, " ")
	switch kind {
	case "variable":
		value, set := os.LookupEnv(name)
		return digest(fmt.Sprintf("%t %s", set, value))
	case "file":
		name = filepath.Join(root, name)
	}
	held, err := steps.Content(name)
	if err != nil {
		return "absent"
	}
	return held
}

// keep writes the answer that a later commit can keep: the new answers with what they rest on, and the held ones as they were.
func keep(fresh map[string]said, reads, reached map[string][]string, held *answer, root, whole string) (*answer, error) {
	out := &answer{Global: whole, Packages: map[string]string{}, Files: map[string]string{}, Targets: map[string]said{}, Outside: map[string]string{}}
	for label, s := range fresh {
		packages, ok := reached[label]
		if !ok {
			return nil, fmt.Errorf("nobody said which packages %s reaches", label)
		}
		s.Packages, s.Files = packages, reads[label]
		for _, dir := range s.Packages {
			if _, ok := out.Packages[dir]; !ok {
				out.Packages[dir] = packageDigest(root, dir)
			}
		}
		for _, file := range s.Files {
			if _, ok := out.Files[file]; !ok {
				content, err := steps.Content(filepath.Join(root, file))
				if err != nil {
					return nil, err
				}
				out.Files[file] = content
			}
		}
		for _, rest := range s.Outside {
			if _, ok := out.Outside[rest]; !ok {
				out.Outside[rest] = outsideDigest(root, rest)
			}
		}
		out.Targets[label] = s
	}
	if held != nil {
		for label, s := range held.Targets {
			if _, ok := out.Targets[label]; ok {
				continue
			}
			out.Targets[label] = s
			for _, dir := range s.Packages {
				out.Packages[dir] = held.Packages[dir]
			}
			for _, file := range s.Files {
				out.Files[file] = held.Files[file]
			}
			for _, rest := range s.Outside {
				out.Outside[rest] = held.Outside[rest]
			}
		}
	}
	return out, nil
}

// hold says which answers of a kept one still hold here: those whose packages and files are all as they were, where what counts for all is too. The
// others are asked of Bazel again.
func (a *answer) hold(root, whole string, labels []string) (held *answer, ask []string, why map[string]string) {
	held = &answer{Global: whole, Packages: map[string]string{}, Files: map[string]string{}, Targets: map[string]said{}, Outside: map[string]string{}}
	why = map[string]string{}
	packages, files, outside := map[string]string{}, map[string]string{}, map[string]string{}
	for _, label := range labels {
		s, ok := a.Targets[label]
		switch {
		case a.Global != whole:
			why[label] = "what counts for all targets is another"
		case !ok:
			why[label] = "no answer was kept"
		case s.Unkept != "":
			why[label] = "it is never kept: " + s.Unkept
		}
		for _, dir := range s.Packages {
			if why[label] != "" {
				break
			}
			now, ok := packages[dir]
			if !ok {
				now = packageDigest(root, dir)
				packages[dir] = now
			}
			if now != a.Packages[dir] {
				why[label] = "the package " + dir + " is another"
			}
		}
		for _, file := range s.Files {
			if why[label] != "" {
				break
			}
			now, ok := files[file]
			if !ok {
				content, err := steps.Content(filepath.Join(root, file))
				if err != nil {
					content = "absent"
				}
				now, files[file] = content, content
			}
			if now != a.Files[file] {
				why[label] = "the file " + file + " is another"
			}
		}
		for _, rest := range s.Outside {
			if why[label] != "" {
				break
			}
			now, ok := outside[rest]
			if !ok {
				now = outsideDigest(root, rest)
				outside[rest] = now
			}
			if now != a.Outside[rest] {
				why[label] = "the input " + rest + " of a repository of this module is another"
			}
		}
		if why[label] != "" {
			ask = append(ask, label)
			continue
		}
		held.Targets[label] = s
		for _, dir := range s.Packages {
			held.Packages[dir] = a.Packages[dir]
		}
		for _, file := range s.Files {
			held.Files[file] = a.Files[file]
		}
		for _, rest := range s.Outside {
			held.Outside[rest] = a.Outside[rest]
		}
	}
	return held, ask, why
}

func readAnswer(name string) (*answer, error) {
	text, err := os.ReadFile(name)
	if err != nil {
		return nil, err
	}
	a := &answer{}
	if err := json.Unmarshal(text, a); err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	return a, nil
}

func writeAnswer(name string, a *answer) error {
	text, err := json.Marshal(a)
	if err != nil {
		return err
	}
	return os.WriteFile(name, text, 0o644)
}
