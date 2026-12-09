package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/legion/tools/bazelci/configurations"
	"github.com/sjawhar/legion/tools/bazelci/fetch"
)

// hostCommand is execution data, not a second description of its tags or test semantics.
// A prepared lister runs go list inside its real workspace before that workspace is removed.
// A describer crosses a Go module's internal-package boundary without importing it here.
type hostCommand struct {
	Directory   string   `json:"directory"`
	Argv        []string `json:"argv"`
	Env         []string `json:"env,omitempty"`
	Unset       []string `json:"unset,omitempty"`
	Owner       string   `json:"owner,omitempty"`
	TagLines    []string `json:"tag_lines,omitempty"`
	Describe    []string `json:"describe,omitempty"`
	ListCommand []string `json:"list_command,omitempty"`
}

type hostCompile struct {
	Target      string
	Run         configurationRun
	Command     hostCommand
	Args        []string
	Config      buildConfig
	GoTest      bool
	OwnMarker   bool
	Environment []string
}

// configuredHostCompiles follows only an executing holder's direct configured description
// edges. A build of a shell/Go test does not execute its nested commands. A source provider is
// not an executing holder either. go_test_part's inherited data still needs its own selection.
func configuredHostCompiles(run configurationRun, top, closure *cqueryOutput) ([]hostCompile, error) {
	type key struct{ label, checksum string }
	index := map[key]int{}
	for i, result := range closure.Results {
		index[key{result.Target.Rule.Name, result.Configuration.Checksum}] = i
	}
	configs, err := closure.configs()
	if err != nil {
		return nil, fmt.Errorf("%s: %w", run.Name, err)
	}
	var found []hostCompile
	for _, result := range top.Results {
		rule := result.Target.Rule
		if rule.RuleClass != "go_test" && rule.RuleClass != "sh_test" {
			continue
		}
		var args []string
		var environment, unresolved []string
		for _, flag := range run.Flags {
			if value, ok := strings.CutPrefix(flag, "--test_env="); ok {
				name, val, explicit := strings.Cut(value, "=")
				if !compilerEnvironmentVariable(name) {
					continue
				}
				if !explicit {
					unresolved = append(unresolved, "runner-inherited --test_env="+name)
				} else {
					environment = append(environment, name+"="+val)
				}
			}
		}
		for _, attr := range rule.Attribute {
			if attr.Name == "args" {
				args = attr.StringListValue
			}
			if attr.Name == "env" {
				for _, entry := range attr.StringDictValue {
					if !compilerEnvironmentVariable(entry.Key) {
						continue
					}
					if strings.Contains(entry.Value, "$(") || strings.Contains(entry.Value, "${") {
						unresolved = append(unresolved, "unexpanded test env "+entry.Key)
					} else {
						environment = append(environment, entry.Key+"="+entry.Value)
					}
				}
			}
			if attr.Name == "env_inherit" {
				for _, name := range attr.StringListValue {
					if compilerEnvironmentVariable(name) {
						unresolved = append(unresolved, "runner-inherited env_inherit="+name)
					}
				}
			}
		}
		ownMarker := false
		for _, dependency := range rule.ConfiguredRuleInput {
			marker, ok := fetch.MarkerOf(dependency.Label)
			if ok && marker == fetch.MarkerName(rule.Name) {
				ownMarker = true
				break
			}
		}
		isGoTest := rule.RuleClass == "go_test"
		for _, input := range rule.ConfiguredRuleInput {
			i, ok := index[key{input.Label, input.ConfigurationChecksum}]
			if !ok {
				continue
			}
			for _, attr := range closure.Results[i].Target.Rule.Attribute {
				if attr.Name != "host_go" {
					continue
				}
				var command hostCommand
				decoder := json.NewDecoder(strings.NewReader(attr.StringValue))
				decoder.DisallowUnknownFields()
				if err := decoder.Decode(&command); err != nil {
					return nil, fmt.Errorf("%s: %s: configured host_go: %w", run.Name, rule.Name, err)
				}
				if len(unresolved) > 0 {
					return nil, fmt.Errorf("%s: %s: host compiler environment unresolved after configuration flags and configured env/env_inherit: %s", run.Name, rule.Name, strings.Join(unresolved, ", "))
				}
				// Non-Go-test holders execute their configured host-Go command unconditionally
				// when run as tests, so a missing own fetch marker is rejected immediately.
				// For Go tests, inherited data on a go_test_part may select zero host-Go owners,
				// so own-marker enforcement also runs once any owner is selected.
				if run.Command == "test" && !isGoTest && !ownMarker {
					return nil, missingOwnMarkerError(run.Name, rule.Name)
				}
				found = append(found, hostCompile{
					Target:      rule.Name,
					Run:         run,
					Command:     command,
					Args:        args,
					Config:      configs[result.Configuration.Checksum],
					GoTest:      isGoTest,
					OwnMarker:   ownMarker,
					Environment: environment,
				})
			}
		}
	}
	return found, nil
}

func missingOwnMarkerError(configName, target string) error {
	return fmt.Errorf("%s: host-Go runtime fetcher %s holds no own fetch marker; reconcile bazel/fetch/targets.json with its canonical command", configName, target)
}

// inventoryEnvironment clears compiler settings the inventory process can carry but Bazel's
// tests do not inherit (.bazelrc). Their HOME is temporary, so there is no user Go env file.
// Cache/proxy/toolchain variables remain: those are deliberately passed to real tests.
func inventoryEnvironment() []string {
	env := slices.DeleteFunc(os.Environ(), func(entry string) bool {
		name, _, _ := strings.Cut(entry, "=")
		switch name {
		case "GOMODCACHE", "GOCACHE", "GOPATH", "GOPROXY", "GOTOOLCHAIN", "GOROOT":
			return false // .bazelrc deliberately inherits these.
		case "GOMAXPROCS", "GOMEMLIMIT":
			return false // Inventory resource bounds do not choose repository files.
		case "TEST_SRCDIR", "TEST_WORKSPACE", "TEST_TARGET":
			return true // A metadata process is not the inventory test's Bazel package.
		default:
			return compilerEnvironmentVariable(name)
		}
	})
	return append(env, "GOENV=off")
}

func envValue(env []string, name string) (string, bool) {
	for i := len(env) - 1; i >= 0; i-- {
		if value, ok := strings.CutPrefix(env[i], name+"="); ok {
			return value, true
		}
	}
	return "", false
}

func commandEnvironment(c hostCommand, holderEnv []string, run configurationRun) []string {
	base := append(inventoryEnvironment(), holderEnv...)
	env := slices.DeleteFunc(base, func(entry string) bool {
		name, _, _ := strings.Cut(entry, "=")
		return slices.Contains(c.Unset, name)
	})
	env = append(env, c.Env...)
	if value, ok := envValue(env, "GOOS"); !ok || value == "" {
		env = append(env, "GOOS="+run.GOOS)
	}
	if value, ok := envValue(env, "GOARCH"); !ok || value == "" {
		env = append(env, "GOARCH="+run.GOARCH)
	}
	return env
}

func commandOutput(root, dir string, argv, env []string) ([]byte, error) {
	if len(argv) == 0 {
		return nil, fmt.Errorf("host-Go command has no executable")
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = dir
	if !filepath.IsAbs(dir) {
		cmd.Dir = filepath.Join(root, filepath.FromSlash(dir))
	}
	cmd.Env = env
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	output, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("%s in %s: %w: %s", strings.Join(argv, " "), dir, err, stderr.String())
	}
	return output, nil
}

var (
	goValueFlags = strings.Fields("-o -C -tags -overlay -modfile -mod -ldflags -gcflags -asmflags -gccgoflags -buildmode -compiler -pkgdir -installsuffix -p -covermode -coverpkg -pgo -vet -run -skip -count -timeout -parallel -list -shuffle -cpu -benchtime -bench")
	goDropFlags  = strings.Fields("-o -vet -run -skip -count -timeout -parallel -list -shuffle -cpu -benchtime -bench -json")
)

// listArguments removes only output/test-execution options. All build-affecting arguments,
// including overlays, modfiles, race, tags and linker/compiler flags, remain. In particular -o
// and its value are one option: leaving -o behind makes go list fail rather than list sources.
func listArguments(argv []string) (args []string, tests bool, err error) {
	if len(argv) == 0 {
		return nil, false, fmt.Errorf("host-Go command has no Go verb")
	}
	tests = argv[0] == "test" || argv[0] == "vet"
	if !tests && argv[0] != "build" && argv[0] != "run" {
		return nil, false, fmt.Errorf("cannot project go %s to compilation", argv[0])
	}
	args = []string{"list", "-e", "-deps", "-json=Dir,GoFiles,CgoFiles,TestGoFiles,XTestGoFiles,DepOnly,Error"}
	if tests {
		args = append(args, "-test")
	}
	endFlags := false
	for i := 1; i < len(argv); i++ {
		word := argv[i]
		if endFlags || !strings.HasPrefix(word, "-") || word == "-" {
			endFlags = true
			args = append(args, word)
			continue
		}
		if word == "--" {
			endFlags = true
			args = append(args, word)
			continue
		}
		rawFlag, _, inline := strings.Cut(word, "=")
		flag := "-" + strings.TrimLeft(rawFlag, "-")
		drop := slices.Contains(goDropFlags, flag)
		if !drop {
			args = append(args, word)
		}
		if slices.Contains(goValueFlags, flag) && !inline {
			i++
			if i == len(argv) {
				return nil, false, fmt.Errorf("go %s: %s has no value", argv[0], rawFlag)
			}
			if !drop {
				args = append(args, argv[i])
			}
		}
	}
	return args, tests, nil
}

type listedPackage struct {
	Dir                                          string
	GoFiles, CgoFiles, TestGoFiles, XTestGoFiles []string
	DepOnly                                      bool
	Error                                        *struct{ Err string }
}

func packageFiles(packages []listedPackage, tests bool) ([]string, error) {
	var files []string
	for _, pkg := range packages {
		if pkg.Error != nil {
			return nil, errors.New(pkg.Error.Err)
		}
		if pkg.Dir == "" {
			continue
		}
		names := append(slices.Clone(pkg.GoFiles), pkg.CgoFiles...)
		if tests && !pkg.DepOnly {
			names = append(append(names, pkg.TestGoFiles...), pkg.XTestGoFiles...)
		}
		for _, name := range names {
			if !filepath.IsAbs(name) {
				name = filepath.Join(pkg.Dir, name)
			}
			files = append(files, name)
		}
	}
	slices.Sort(files)
	return slices.Compact(files), nil
}

func decodePackages(raw []byte) ([]listedPackage, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	var packages []listedPackage
	for {
		var pkg listedPackage
		if err := decoder.Decode(&pkg); errors.Is(err, io.EOF) {
			return packages, nil
		} else if err != nil {
			return nil, err
		}
		packages = append(packages, pkg)
	}
}

func repositoryFiles(root string, files []string) []string {
	return slices.DeleteFunc(slices.Clone(files), func(file string) bool {
		rel, err := filepath.Rel(root, file)
		return err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator))
	})
}

func needsCgo(argv []string, goos string) bool {
	return slices.Contains(argv, "-msan") || slices.Contains(argv, "-asan") ||
		(goos != "darwin" && (slices.Contains(argv, "-race") || slices.Contains(argv, "-race=true")))
}

// cgoStates is the genuinely possible execution context, not this process's cgo default.
// Cross commands default to no cgo. Native commands inherit the runner's C-compiler availability.
// Linux -race requires cgo in the pinned Go toolchain; a successful compile cannot have cgo off.
func cgoStates(env, argv []string, run configurationRun) ([]string, error) {
	if value, ok := envValue(env, "CGO_ENABLED"); ok && value != "" {
		if value != "0" && value != "1" {
			return nil, fmt.Errorf("unresolved CGO_ENABLED=%q", value)
		}
		return []string{value}, nil
	}
	goos, _ := envValue(env, "GOOS")
	goarch, _ := envValue(env, "GOARCH")
	if goos != run.GOOS || goarch != run.GOARCH {
		return []string{"0"}, nil
	}
	if needsCgo(argv, goos) {
		return []string{"1"}, nil
	}
	return []string{"1", "0"}, nil
}

func goListFiles(root string, c hostCommand, holderEnv []string, run configurationRun) ([]string, string, error) {
	args, tests, err := listArguments(c.Argv)
	if err != nil {
		return nil, "", err
	}
	env := commandEnvironment(c, holderEnv, run)
	states, err := cgoStates(env, c.Argv, run)
	if err != nil {
		return nil, "", err
	}
	var files []string
	for i, state := range states {
		out, err := commandOutput(root, c.Directory, append([]string{"go"}, args...), append(env, "CGO_ENABLED="+state))
		if err != nil {
			return nil, "", err
		}
		packages, err := decodePackages(out)
		if err != nil {
			return nil, "", err
		}
		listed, err := packageFiles(packages, tests)
		if err != nil {
			return nil, "", err
		}
		listed = repositoryFiles(root, listed)
		if i > 0 && !slices.Equal(files, listed) {
			return nil, "", fmt.Errorf("native CGO context unresolved for %s: complete repository file sets differ between CGO_ENABLED=1 and 0; only with 1: %v; only with 0: %v; runner compiler availability is not recorded",
				c.Directory, difference(files, listed), difference(listed, files))
		}
		files = listed
	}
	goos, _ := envValue(env, "GOOS")
	goarch, _ := envValue(env, "GOARCH")
	context := fmt.Sprintf("host go %s %s/%s cgo=%s tests=%t dir=%s", strings.Join(c.Argv, " "), goos, goarch, strings.Join(states, "|"), tests, c.Directory)
	return files, context, nil
}

func difference(a, b []string) []string {
	return slices.DeleteFunc(slices.Clone(a), func(s string) bool { return slices.Contains(b, s) })
}

func hostFiles(root string, h hostCompile) ([]string, string, error) {
	c := h.Command
	if len(c.Describe) > 0 {
		raw, err := describeCommands(root, h, c)
		if err != nil {
			return nil, "", err
		}
		var commands []hostCommand
		if err := json.Unmarshal(raw, &commands); err != nil {
			return nil, "", err
		}
		var all []string
		var contexts []string
		for _, command := range commands {
			if command.Owner == "" && h.GoTest {
				return nil, "", fmt.Errorf("%s: describer returned a build without its owning Go test", h.Target)
			}
			if command.Owner != "" {
				selected, err := selectedOwner(root, h, command.Owner)
				if err != nil {
					return nil, "", err
				}
				if !selected {
					continue
				}
			}
			if h.Run.Command == "test" && !h.OwnMarker {
				return nil, "", missingOwnMarkerError(h.Run.Name, h.Target)
			}
			child := h
			child.Command = command
			files, context, err := hostFiles(root, child)
			if err != nil {
				return nil, "", err
			}
			all = append(all, files...)
			if command.Owner != "" {
				contexts = append(contexts, command.Owner+": "+context)
			} else {
				contexts = append(contexts, context)
			}
		}
		return all, strings.Join(contexts, "; "), nil
	}
	if len(c.ListCommand) > 0 {
		if h.Run.Command == "test" && !h.OwnMarker {
			return nil, "", missingOwnMarkerError(h.Run.Name, h.Target)
		}
		env := commandEnvironment(c, h.Environment, h.Run)
		// The first probe enables cgo so the lister can report its actual flags, including -race.
		// Coverage below still compares every genuinely possible state of that reported command.
		type listing struct {
			Flags               []string
			Directory, Identity string
			Packages            []listedPackage
		}
		var first listing
		var files []string
		states := []string{"1"}
		for i := 0; i < len(states); i++ {
			raw, err := commandOutput(root, c.Directory, c.ListCommand, append(env, "CGO_ENABLED="+states[i]))
			if err != nil {
				return nil, "", err
			}
			var listed listing
			if err := json.Unmarshal(raw, &listed); err != nil {
				return nil, "", err
			}
			current, err := packageFiles(listed.Packages, true)
			if err != nil {
				return nil, "", err
			}
			current = repositoryFiles(root, current)
			if i == 0 {
				first = listed
				states, err = cgoStates(env, listed.Flags, h.Run)
				if err != nil {
					return nil, "", err
				}
				if states[0] != "1" {
					return nil, "", fmt.Errorf("prepared lister %s needs an explicit native context; got cgo states %v", h.Target, states)
				}
			} else if !slices.Equal(files, current) {
				return nil, "", fmt.Errorf("%s: native CGO context unresolved: prepared repository file sets differ with cgo 0 and 1", h.Target)
			}
			files = current
		}
		return files, fmt.Sprintf("host go test %s dir=%s cgo=%s tests=true; %s", strings.Join(first.Flags, " "), first.Directory, strings.Join(states, "|"), first.Identity), nil
	}
	if h.Run.Command == "test" && !h.OwnMarker {
		return nil, "", missingOwnMarkerError(h.Run.Name, h.Target)
	}
	if len(c.TagLines) > 0 {
		if len(c.Argv) == 0 {
			return nil, "", fmt.Errorf("%s: host-Go tag generator has no Go verb", h.Target)
		}
		raw, err := commandOutput(root, c.Directory, c.TagLines, commandEnvironment(c, h.Environment, h.Run))
		if err != nil {
			return nil, "", err
		}
		var all []string
		var contexts []string
		for _, line := range strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n") {
			if !strings.HasPrefix(line, "-tags=") {
				return nil, "", fmt.Errorf("tag generator printed %q, not a -tags= line", line)
			}
			next := c
			next.TagLines = nil
			next.Argv = append([]string{c.Argv[0], line}, c.Argv[1:]...)
			files, context, err := goListFiles(root, next, h.Environment, h.Run)
			if err != nil {
				return nil, "", err
			}
			all = append(all, files...)
			contexts = append(contexts, context)
		}
		return all, strings.Join(contexts, "; "), nil
	}
	return goListFiles(root, c, h.Environment, h.Run)
}

var (
	goTestBoolFlags  = strings.Fields("test.v test.short test.failfast test.fullpath test.paniconexit0 test.benchmem")
	goTestValueFlags = strings.Fields("test.parallel test.timeout test.cpu test.bench test.benchtime test.shuffle test.fuzz test.fuzztime test.fuzzminimizetime test.blockprofilerate test.cpuprofile test.memprofile test.memprofilerate test.mutexprofile test.mutexprofilefraction test.outputdir test.trace test.coverprofile test.gocoverdir test.blockprofile")
)

// selectedOwner refuses a missing/renamed owner and partial subtest selections. A Tag filter is
// computed by configurations.TaggedFilter, the same implementation bazel-shards uses.
func selectedOwner(root string, h hostCompile, owner string) (bool, error) {
	pkg, _, ok := strings.Cut(strings.TrimPrefix(h.Target, "//"), ":")
	if !ok {
		return false, fmt.Errorf("%s: no test package", h.Target)
	}
	pkgDir := filepath.Join(root, filepath.FromSlash(pkg))
	entries, err := os.ReadDir(pkgDir)
	if err != nil {
		return false, err
	}
	found := false
	compiled := false
	goos, goarch, cgo, err := h.Config.goPlatform(h.Run.GOOS, h.Run.GOARCH)
	if err != nil {
		return false, err
	}
	context := goContext{GOOS: goos, GOARCH: goarch, Cgo: cgo, Tags: h.Config.Tags, Race: h.Config.Race}.buildContext()
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), filepath.Join(pkgDir, entry.Name()), nil, 0)
		if err != nil {
			return false, err
		}
		for _, decl := range file.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil && fn.Name.Name == owner {
				found = true
				matches, err := context.MatchFile(pkgDir, entry.Name())
				if err != nil {
					return false, err
				}
				compiled = compiled || matches
			}
		}
	}
	if !found {
		return false, fmt.Errorf("%s: described owner %s is not a declared test", h.Target, owner)
	}
	if !compiled {
		return false, nil
	}
	args := slices.Clone(h.Args)
	filter := ""
	if h.Run.Tag != "" {
		var err error
		filter, err = configurations.TaggedFilter(root, h.Run.Tag, h.Run.Patterns())
		if err != nil {
			return false, fmt.Errorf("%s: %s selection unresolved: %w", h.Run.Name, owner, err)
		}
	}
	for _, flag := range h.Run.Flags {
		if value, ok := strings.CutPrefix(flag, "--test_arg="); ok {
			args = append(args, value)
		}
		if value, ok := strings.CutPrefix(flag, "--test_filter="); ok {
			if h.Run.Tag != "" {
				return false, fmt.Errorf("%s: configuration sets both Tag=%s and --test_filter=%s", h.Run.Name, h.Run.Tag, value)
			}
			filter = value
		}
	}
	// rules_go sets the filter defaults before testing parses argv. Explicit test arguments
	// therefore override that default, including a part's -test.run and -test.skip.
	var runs, skips []string
	if filter != "" {
		for _, part := range strings.Split(filter, ",") {
			if value, ok := strings.CutPrefix(part, "-"); ok {
				skips = append(skips, value)
			} else {
				runs = append(runs, part)
			}
		}
	}
	run, skip := strings.Join(runs, "|"), strings.Join(skips, "|")
	listOnly := ""
	count := 1
	for i := 0; i < len(args); i++ {
		word := strings.ReplaceAll(args[i], "$$", "$")
		if !strings.HasPrefix(word, "-") || word == "--" {
			break
		}
		name, value, inline := strings.Cut(word, "=")
		name = strings.TrimLeft(name, "-")
		if !slices.Contains([]string{"test.run", "test.skip", "test.list", "test.count"}, name) {
			if inline || slices.Contains(goTestBoolFlags, name) {
				continue
			}
			if slices.Contains(goTestValueFlags, name) {
				i++
				if i == len(args) {
					return false, fmt.Errorf("%s: -%s has no value", h.Target, name)
				}
				continue
			}
			return false, fmt.Errorf("%s/%s: selection unresolved: cannot evaluate the argument consumption of %q", h.Target, owner, word)
		}
		if !inline {
			i++
			if i == len(args) {
				return false, fmt.Errorf("%s: -%s has no value", h.Target, name)
			}
			value = strings.ReplaceAll(args[i], "$$", "$")
		}
		if strings.Contains(value, "$(") || strings.Contains(value, "${") {
			return false, fmt.Errorf("%s: selection %q cannot be expanded", h.Target, value)
		}
		switch name {
		case "test.run":
			run = value
		case "test.skip":
			skip = value
		case "test.list":
			listOnly = value
		case "test.count":
			var err error
			count, err = strconv.Atoi(value)
			if err != nil {
				return false, fmt.Errorf("%s: invalid test count: %w", h.Target, err)
			}
		}
	}
	if listOnly != "" || count <= 0 {
		return false, nil
	}
	for _, pattern := range []string{run, skip} {
		if strings.Contains(pattern, "/") {
			return false, fmt.Errorf("%s/%s: subtest selection %q is unresolved", h.Target, owner, pattern)
		}
	}
	matches := func(pattern string) (bool, error) {
		if pattern == "" {
			return true, nil
		}
		return regexp.MatchString(pattern, owner)
	}
	match, err := matches(run)
	if err != nil {
		return false, err
	}
	if !match {
		return false, nil
	}
	if skip != "" {
		match, err := matches(skip)
		if err != nil {
			return false, err
		}
		if match {
			return false, nil
		}
	}
	return true, nil
}
