package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/legion/tools/testkeys/internal/golist"
)

// runfile is a file that Bazel puts before the test when it runs, as runfiles.bzl lists it. owner is the
// label of the rule that makes it or, for a file of a source tree, its own. path is below Bazel's
// directory, and at is where a link to the file stands.
type runfile struct {
	made, directory bool
	owner, path, at string
}

// listing is what Bazel says of one target's test: the files that it gets, and the build options that the
// target has, by name.
type listing struct {
	files   []runfile
	options map[string]string
}

// readRunfiles reads the list that Bazel gives of what a target's test gets.
func readRunfiles(file, target string) (*listing, error) {
	raw, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	out := &listing{options: map[string]string{}}
	listed, ours := false, false
	for line := range strings.Lines(string(raw)) {
		f := strings.Split(strings.TrimSuffix(line, "\n"), "\t")
		switch {
		case len(f) == 2 && f[0] == "target":
			ours = strings.TrimPrefix(f[1], "@@") == target
			listed = listed || ours
		case !ours:
		case len(f) == 3 && f[0] == "option":
			out.options[f[1]] = f[2]
		case len(f) == 5 && (f[0] == "source" || f[0] == "made") && (f[1] == "file" || f[1] == "directory"):
			out.files = append(out.files, runfile{made: f[0] == "made", directory: f[1] == "directory", owner: f[2], path: f[3], at: f[4]})
		default:
			return nil, fmt.Errorf("%s: testkeys does not know what the line %q says of %s", file, line, target)
		}
	}
	if !listed {
		return nil, fmt.Errorf("%s does not list the files of %s", file, target)
	}
	return out, nil
}

// otherwise names an option that the target has in the list and not in the graph, whose configuration is the
// one that the test ran in: another option can give the test other files. Starlark shows no option of some
// types, such as test_env, and none of --define once that has a value.
func (g *graph) otherwise(root *configuredRule, listed map[string]string) string {
	have, same := g.options[root.config], 0
	if _, shown := listed["define"]; !shown {
		return "a --define"
	}
	for _, name := range slices.Sorted(maps.Keys(listed)) {
		switch value, known := have[name]; {
		case known && value == listed[name]:
			same++
		case known || strings.Contains(name, "//"):
			return fmt.Sprintf("--%s=%s", name, listed[name])
		}
	}
	for _, name := range slices.Sorted(maps.Keys(have)) {
		if _, shown := listed[name]; !shown && strings.Contains(name, "//") {
			return "no --" + name
		}
	}
	if same == 0 {
		return "no option that both show"
	}
	return ""
}

// repositories gives the name of the directory that Bazel fetches a repository into by the name that this
// repository's BUILD files call it.
type repositories map[string]string

// readRepositories reads the output of bazel mod dump_repo_mapping "".
func readRepositories(file string) (repositories, error) {
	raw, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	var out repositories
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	return out, nil
}

// origin is what decides the files of a label's repository.
type origin int

const (
	checkout origin = iota // the checkout itself
	fetched                // a repository rule or an extension, which can read any file: only the fetched files say
	bazelPin               // MODULE.bazel, which names the version of a Bazel module, or .bazelversion
	goPin                  // go.work and the go.mod and go.sum files, which name a Go module or the Go toolchain
	nowhere                // nothing: Bazel did not name the repository
)

var (
	bazelModule = regexp.MustCompile(`^[\w.-]+\+?$`)
	goModule    = regexp.MustCompile(`^(gazelle\+\+go_deps|rules_go\+\+go_sdk)\+`)
)

// origin gives the origin of a label's repository, and the path of the label's file below Bazel's
// directory. A label starts with @@ and the directory's name, or with @ and the name that BUILD files use.
func (r repositories) origin(label string) (from origin, file string) {
	repo, rest, _ := strings.Cut(label, "//")
	pkg, name, _ := strings.Cut(rest, ":")
	file = path.Join(pkg, name)
	directory, canonical := strings.CutPrefix(repo, "@@")
	if !canonical && repo != "" {
		directory = r[strings.TrimPrefix(repo, "@")]
	}
	switch {
	case directory == "" && (canonical || repo == ""):
		return checkout, file
	case directory == "":
		return nowhere, ""
	case bazelModule.MatchString(directory):
		return bazelPin, ""
	case goModule.MatchString(directory):
		return goPin, ""
	}
	return fetched, path.Join("external", directory, file)
}

// hides gives, for each kind of rule whose inputs testkeys knows, the files that the rule takes by itself
// and that no key holds: cquery leaves those out (--noimplicit_deps). The other inputs of these kinds are
// at the end of an edge, below bazel/go, or in a Bazel module or the Go toolchain.
var hides = map[string][]string{
	"alias": nil, "config_setting": nil, "filegroup": nil, "string_flag": nil, "int_flag": nil, "sh_binary": nil,
	"go_binary": nil, "go_library": nil, "go_test_binary": nil, "go_srcs": nil, "go_module_command": nil,
	"go_sdk_tool": nil, "go_sdk_command": nil, "go_coverage_test_binary": nil,
	"go_module_proxy": {"bazel/tools/go-module-pinned.sh"},
	"itest_service":   nil, "itest_service_group": nil, "_clickhouse_state": nil, "_extract_go_module_proxy": nil,
}

// account gives every file of the list one of three places. It is in the key by something finer: the test's
// binary, and each Go file that is compiled into it, by the declarations that the test uses, and by its
// content as well where the test can read it as text (readAsText). Or it is in
// every key by its content: any other file of the checkout, a file that Bazel fetched, and all that Bazel
// builds a made file from, which is a program, a server or a file that a rule writes. A version in
// MODULE.bazel or go.mod stands for the content of what it names. Or it leaves no key and is named, and so
// is a file that fits none of these: nothing that the test gets is left out in silence. The go command
// says which Go files are compiled, so account only collects the files of the checkout, and mismatches
// parts them.
func (g *graph) account(v *bazelView, list *listing) {
	names := map[string]string{}
	for name, directory := range g.repos {
		names[directory] = name
	}
	var makers []*configuredRule
	var whys []string
	if option := g.otherwise(v.run.runners[0], list.options); option != "" {
		whys = append(whys, "the list of what the test gets was made with "+option+", and the test ran without: run that cquery with the options of the bazel test command")
	}
	for _, f := range list.files {
		from, file := g.repos.origin(f.owner)
		short := f.path
		if _, below, ok := strings.Cut(f.path, "/bin/"); ok && f.made {
			short = below
		}
		if f.made {
			v.settings = append(v.settings, "made "+short+" by "+f.owner)
		}
		if f.at != "" {
			v.settings = append(v.settings, "link "+f.at+" to "+short)
		}
		switch {
		case from == bazelPin:
			// So is a program of one, such as the one that starts servers.
			v.modules = v.modules || f.made
		case from == goPin:
			v.modules = true
			v.goCommand = v.goCommand || strings.HasSuffix(f.owner, ":bin/go")
		case !f.made && f.directory:
			whys = append(whys, fmt.Sprintf("the test gets the directory %s, and testkeys does not know what it holds", f.path))
		case !f.made && f.path != file:
			whys = append(whys, fmt.Sprintf("the test gets %s as the file %s, and testkeys does not know where that is", f.owner, f.path))
		case !f.made && from == checkout:
			v.gets = append(v.gets, file)
		case !f.made:
			v.named = append(v.named, file)
		default:
			label := strings.TrimPrefix(f.owner, "@@")
			if repo, rest, _ := strings.Cut(label, "//"); repo != "" {
				label = "@" + names[repo] + "//" + rest
			}
			rules := g.labelled[label]
			if len(rules) == 0 {
				whys = append(whys, fmt.Sprintf("the test gets %s, which %s makes, and cquery does not show that rule", short, f.owner))
			}
			makers = append(makers, rules...)
		}
	}
	makers = slices.DeleteFunc(makers, func(r *configuredRule) bool { return r == v.run.test || slices.Contains(v.run.runners, r) })
	whys = append(whys, g.built(v, makers)...)
	v.settings = slices.Compact(slices.Sorted(slices.Values(v.settings)))
	if len(whys) > 0 && v.builds[ownPackage] == "" {
		v.builds[ownPackage] = slices.Min(whys)
	}
}

// unshown is the first label in an attribute of the rule that no edge leads to. cquery leaves out a tool, a
// program that Bazel builds to run in the build (--notool_deps), so the walk would pass by it in silence.
func (r *configuredRule) unshown() (name, label string) {
	for i := range r.Attribute {
		a := &r.Attribute[i]
		var labels []string
		switch a.Type {
		case "LABEL", "LABEL_LIST":
			labels = a.labels()
		case "LABEL_KEYED_STRING_DICT":
			for _, d := range a.LabelDictValue {
				labels = append(labels, d.Key)
			}
		}
		for _, l := range labels {
			if a.ExplicitlySpecified && !slices.ContainsFunc(r.Inputs, func(in configured) bool { return in.Label == l }) {
				return a.Name, l
			}
		}
	}
	return "", ""
}

// built puts into every key what Bazel builds these rules from, along every edge: the attributes of each
// rule and the files, up to a repository that a version stands for. The analysis of a test does not reach
// a program that the test starts, so any edit to one is an edit to the test. It gives the reasons why the
// output does not show all of that.
func (g *graph) built(v *bazelView, rules []*configuredRule) (whys []string) {
	seen := map[*configuredRule]bool{}
	for queue := rules; len(queue) > 0; queue = queue[1:] {
		r := queue[0]
		if seen[r] {
			continue
		}
		seen[r] = true
		said, unknown := r.whole()
		v.settings = append(v.settings, said...)
		hidden, known := hides[r.RuleClass]
		v.named = append(v.named, hidden...)
		switch key := r.stamped(); {
		case unknown != "":
			whys = append(whys, unknown)
		case !known:
			whys = append(whys, fmt.Sprintf("the test runs what %s makes, a %s, and testkeys does not know which files that kind of rule reads", r.label(), r.RuleClass))
		case key != "":
			whys = append(whys, fmt.Sprintf("Bazel stamps %s into %s from the workspace status, which testkeys does not read", key, r.label()))
		}
		if name, label := r.unshown(); label != "" {
			whys = append(whys, fmt.Sprintf("the test runs what %s is a part of, whose %s takes %s, and cquery does not show that", r.label(), name, label))
		}
		for _, in := range r.Inputs {
			from, file := g.repos.origin(in.Label)
			rule := g.rules[in]
			switch {
			case from == bazelPin:
				// A Go library of a Bazel module is linked with the versions of this repository's go.mod files.
				v.modules = v.modules || rule != nil && strings.HasPrefix(rule.RuleClass, "go_")
			case from == goPin:
				v.modules = true
			case from == nowhere:
				whys = append(whys, fmt.Sprintf("the test runs what %s is a part of, which takes %s, and Bazel does not say where that repository is", r.label(), in.Label))
			case rule != nil:
				queue = append(queue, rule)
			case in.Config != 0:
				whys = append(whys, fmt.Sprintf("the test runs what %s is a part of, which takes %s, and cquery does not say which rule makes that", r.label(), in.Label))
			default:
				v.named = append(v.named, file)
			}
		}
	}
	return whys
}

// contents gives a line for each named file, with a digest of what it holds, or the reason why one cannot
// be read. A fetched file is below Bazel's own directory, and any other in the checkout.
func (v *bazelView) contents(root, bazel string) (lines []string, why string) {
	named := slices.Clone(v.named)
	if v.modules {
		files, err := golist.ModuleFiles(root)
		if err != nil {
			return nil, fmt.Sprintf("the versions of the modules in what the test runs cannot be read: %v", err)
		}
		named = append(named, files...)
	}
	for _, name := range slices.Compact(slices.Sorted(slices.Values(named))) {
		at := root
		if strings.HasPrefix(name, "external/") {
			if at = bazel; at == "" {
				return nil, "the test gets " + name + ", and the build events do not say where Bazel fetched it"
			}
		}
		digest, err := digestOf(filepath.Join(at, filepath.FromSlash(name)))
		if err != nil {
			return nil, fmt.Sprintf("the test gets %s, which cannot be read: %v", name, err)
		}
		lines = append(lines, "file "+name+" "+digest)
	}
	return lines, ""
}

func digestOf(file string) (string, error) {
	f, err := os.Open(file)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
