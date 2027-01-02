// Package cioptions tests the options that CI's jobs give to bazel build and to bazel test, in
// .bazelrc, in setup-bazel and in the two workflows that run the commands.
//
// Bazel discards the analysis of a bazel build at the bazel test after it when an option of the
// configuration differs between the two. So a test fails until bazel build has each option of bazel
// test too, with the same values in the same order, or until leavesAnalysis lists the option as one
// that does not change Bazel's analysis. The build step takes LEGION_TEST_SANDBOX from ~/.bazelrc,
// because a pull request's run takes setup-bazel from its recorded base, which can be older than the
// workflow. A change to the form of that line in sandbox-rc.sh therefore needs a build step that
// accepts the old form as well.
package cioptions

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"maps"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
	"mvdan.cc/sh/v3/syntax"
)

const setupBazel = ".github/actions/setup-bazel/"

// ciOptionFiles hold the options of the bazel test command of CI's jobs: files that Bazel reads, scripts
// that write such lines, and the two workflows that run the command.
var ciOptionFiles = []string{".bazelrc", setupBazel + "home-rc.sh", setupBazel + "sandbox.bazelrc", setupBazel + "sandbox-rc.sh",
	setupBazel + "action.yml", ".github/workflows/ci.yaml", ".github/workflows/main-cache.yaml"}

var ciWorkflows = []string{".github/workflows/ci.yaml", ".github/workflows/main-cache.yaml"}

// words splits lines of options as Bazel and a shell both read them: quotes and backslashes go, a
// backslash before the end of a line joins the next one, and # before a word starts a comment.
func words(text string) [][]string {
	var lines [][]string
	var line []string
	word, open, quote, comment := "", false, rune(0), false
	end := func() {
		if open {
			line = append(line, word)
		}
		word, open = "", false
	}
	escaped := false
	for _, c := range text + "\n" {
		switch {
		case escaped:
			if escaped = false; c != '\n' {
				word, open = word+string(c), true
			}
		case comment && c != '\n':
		case c == '\\' && quote != '\'':
			escaped = true
		case quote != 0:
			if c == quote {
				quote = 0
			} else {
				word += string(c)
			}
		case c == '"' || c == '\'':
			quote, open = c, true
		case c == '\n':
			end()
			if len(line) > 0 {
				lines = append(lines, line)
			}
			line, comment = nil, false
		case c == ' ' || c == '\t' || c == '\r':
			end()
		case c == '#' && !open:
			comment = true
		default:
			word, open = word+string(c), true
		}
	}
	return lines
}

var (
	rcCommand = regexp.MustCompile(`^(common|always|build|test)(?::([\w-]+))?$`)
	// otherCommand is a command whose options no bazel test takes, and startup, whose options are the server's.
	otherCommand = regexp.MustCompile(`^(startup|run|query|cquery|aquery|coverage|fetch|info|clean|mod|vendor)(:[\w-]+)?$`)
	printed      = regexp.MustCompile(`(?:echo|printf) +("(?:[^"\\]|\\.)*"|'[^']*')`)
	// printsOptions and rcLike find a line of a script that is one for Bazel, whether or not printed does.
	printsOptions  = regexp.MustCompile(`^["'](?:common|always|build|test)(?::[\w-]+)? `)
	rcLike         = regexp.MustCompile(`(?:^|[^\w-])(?:(?:common|always|build|test)(?::[\w-]+)?["']? +["']?(?:--|-[cjk] )|(?:try-)?import(?:-if-bazel-version)? +\S*[%/])`)
	expanded       = regexp.MustCompile(`\$\{[^}]*\}`)
	ciTest         = bazelInvocation{phase: "test", verb: "test"}
	sandboxLine    = regexp.MustCompile(`(?m)^sandbox_line=\$\(grep -F LEGION_TEST_SANDBOX "\$HOME/\.bazelrc" \|\| true\)\nif \[\[ ! "\$sandbox_line" =~ .+ \]\]; then\n +echo "::error::.+"\n +exit 1\nfi\n`)
	sharedFlagName = regexp.MustCompile(`\b(?:bazel_flags|patterns)\b`)
	leavesAnalysis = regexp.MustCompile(`^(config|jobs|keep_going|sandbox_base|test_output|test_timeout|test_size_filters|(build|test)_tag_filters|build_tests_only|` +
		`build_event_json_file|execution_log_compact_file|experimental_ui_max_stdouterr_bytes)$`)
)

type bazelInvocation struct {
	phase, verb string
	at          syntax.Pos
}

type workflowInvocation struct {
	command   bazelInvocation
	args      []string
	firstLine string
}

func buildAndTestScript(file, text string) (string, error) {
	var workflow struct {
		Jobs map[string]struct {
			Steps []struct{ Name, Run string }
		}
	}
	if err := yaml.Unmarshal([]byte(text), &workflow); err != nil {
		return "", err
	}
	job := "ci"
	if filepath.Base(file) == "main-cache.yaml" {
		job = "main-cache"
	}
	var scripts []string
	for _, step := range workflow.Jobs[job].Steps {
		if step.Name == "Build and test" {
			scripts = append(scripts, step.Run)
		}
	}
	if len(scripts) != 1 || strings.TrimSpace(scripts[0]) == "" {
		return "", fmt.Errorf("want one Build and test shell step in job %s, found %d", job, len(scripts))
	}
	return scripts[0], nil
}

var droppingAnalysis = []string{"--notrack_incremental_state", "--discard_analysis_cache", "--nokeep_state_after_build"}

func appendsOnlyExecutionFlags(call *syntax.CallExpr, testAlone bool) bool {
	if len(call.Args) != 0 || len(call.Assigns) != 1 {
		return false
	}
	assign := call.Assigns[0]
	if assign.Name == nil || assign.Name.Value != "bazel_flags" ||
		!assign.Append || assign.Index != nil || assign.Array == nil {
		return false
	}
	for _, elem := range assign.Array.Elems {
		if elem.Index != nil || elem.Value == nil {
			return false
		}
		switch flag := elem.Value.Lit(); {
		case flag == "--nokeep_going", flag == "--notest_keep_going":
		case testAlone && slices.Contains(droppingAnalysis, flag):
		default:
			return false
		}
	}
	return true
}

// workflowInvocations finds the commands in the actual step, including commands inside conditionals.
// Expand the step's shared flag array and target pattern in the positions where the command uses them.
func workflowInvocations(script string) ([]workflowInvocation, error) {
	tree, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(script), "")
	if err != nil {
		return nil, err
	}
	rawWord := func(word *syntax.Word) string {
		return script[word.Pos().Offset():word.End().Offset()]
	}
	shellWord := func(word *syntax.Word) string {
		if fields := words(rawWord(word)); len(fields) == 1 && len(fields[0]) == 1 {
			return fields[0][0]
		}
		return ""
	}
	isShared := func(name string) bool { return name == "bazel_flags" || name == "patterns" }
	shared := map[string]*syntax.Assign{}
	for _, stmt := range tree.Stmts {
		call, ok := stmt.Cmd.(*syntax.CallExpr)
		if !ok || len(call.Args) != 0 || stmt.Negated || stmt.Background {
			continue
		}
		for _, a := range call.Assigns {
			if isShared(a.Name.Value) {
				shared[a.Name.Value] = a
			}
		}
	}

	source := func(node syntax.Node) string { return script[node.Pos().Offset():node.End().Offset()] }
	isBazel := func(word *syntax.Word) bool {
		executable := filepath.Base(shellWord(word))
		return executable == "bazel" || executable == "bazelisk"
	}
	bazelArgs := func(call *syntax.CallExpr) ([]*syntax.Word, error) {
		i := slices.IndexFunc(call.Args, isBazel)
		if i < 0 {
			return nil, nil
		}
		switch prefix := call.Args[:i]; {
		case len(prefix) == 0,
			len(prefix) == 1 && shellWord(prefix[0]) == "command",
			len(prefix) == 2 && shellWord(prefix[0]) == "command" && shellWord(prefix[1]) == "--":
			return call.Args[i:], nil
		}
		return nil, fmt.Errorf("cannot read the Bazel command at %s", call.Args[i].Pos())
	}
	phasesLoop := func(loop *syntax.ForClause) bool {
		iter, ok := loop.Loop.(*syntax.WordIter)
		return ok && len(iter.Items) == 1 && source(iter.Items[0]) == `"${phases[@]}"`
	}
	testAlone := map[*syntax.CallExpr]bool{}
	syntax.Walk(tree, func(node syntax.Node) bool {
		branch, ok := node.(*syntax.IfClause)
		if !ok {
			return true
		}
		for i, stmt := range branch.Then {
			call, ok := stmt.Cmd.(*syntax.CallExpr)
			if !ok || i == 0 || source(branch.Then[i-1]) != "phases=(test)" {
				continue
			}
			alone := true
			syntax.Walk(tree, func(node syntax.Node) bool {
				if !alone || node == nil || (branch.Else != nil && node == syntax.Node(branch.Else)) {
					return false
				}
				switch n := node.(type) {
				case *syntax.Assign:
					if n.Name != nil && n.Name.Value == "phases" && n.Pos().After(call.Pos()) &&
						source(n) != "phases=(test)" && source(n) != "phases=()" {
						alone = false
					}
				case *syntax.CallExpr:
					if args, _ := bazelArgs(n); n.Pos().After(call.Pos()) && args != nil {
						alone = false
					}
				case *syntax.ForClause:
					return !phasesLoop(n)
				}
				return true
			})
			testAlone[call] = alone
		}
		return true
	})

	var calls []workflowInvocation
	expandedArgs := map[*syntax.Word]bool{}
	syntax.Walk(tree, func(node syntax.Node) bool {
		if err != nil {
			return false
		}
		switch n := node.(type) {
		case *syntax.Assign:
			if n.Name != nil && isShared(n.Name.Value) &&
				(shared[n.Name.Value] != n || n.Append || n.Index != nil) {
				err = fmt.Errorf("cannot resolve assignment to %s at %s", n.Name.Value, n.Pos())
			}
		case *syntax.Word:
			if expandedArgs[n] {
				return false
			}
			if name := sharedFlagName.FindString(rawWord(n)); name != "" {
				err = fmt.Errorf("cannot account for use of %s at %s", name, n.Pos())
			}
		case *syntax.Lit:
			if isShared(n.Value) && (shared[n.Value] == nil || shared[n.Value].Name != n) {
				err = fmt.Errorf("cannot account for use of %s at %s", n.Value, n.Pos())
			}
		case *syntax.CallExpr:
			if appendsOnlyExecutionFlags(n, testAlone[n]) {
				return false
			}
			var args []*syntax.Word
			if args, err = bazelArgs(n); err != nil || args == nil {
				break
			}
			var verb string
			if len(args) > 1 {
				verb = shellWord(args[1])
			}
			if verb != "build" && verb != "test" {
				err = fmt.Errorf("cannot read the Bazel subcommand at %s", args[0].Pos())
				break
			}
			call := workflowInvocation{command: bazelInvocation{phase: verb, verb: verb, at: args[0].Pos()}}
			call.firstLine, _, _ = strings.Cut(script[n.Pos().Offset():n.End().Offset()], "\n")
			for _, a := range n.Assigns {
				if a.Name.Value == "ci_bazel_phase" {
					if a.Value == nil || a.Value.Lit() == "" {
						err = fmt.Errorf("cannot read the Bazel phase at %s", a.Pos())
						return false
					}
					call.command.phase = a.Value.Lit()
				}
			}
			for _, arg := range args[2:] {
				raw := rawWord(arg)
				switch raw {
				case `"${bazel_flags[@]}"`:
					flags := shared["bazel_flags"]
					if flags == nil || flags.Array == nil || !arg.Pos().After(flags.End()) {
						err = fmt.Errorf("cannot read bazel_flags at %s", arg.Pos())
						return false
					}
					expandedArgs[arg] = true
					for _, elem := range flags.Array.Elems {
						if elem.Index != nil || elem.Value == nil {
							err = fmt.Errorf("cannot read bazel_flags element at %s", elem.Pos())
							return false
						}
						call.args = append(call.args, rawWord(elem.Value))
					}
				case `"$patterns"`:
					patterns := shared["patterns"]
					if patterns == nil || patterns.Value == nil || !arg.Pos().After(patterns.End()) {
						err = fmt.Errorf("cannot read patterns at %s", arg.Pos())
						return false
					}
					expandedArgs[arg] = true
					call.args = append(call.args, rawWord(patterns.Value))
				default:
					call.args = append(call.args, raw)
				}
			}
			calls = append(calls, call)
		}
		return err == nil
	})
	return calls, err
}

// ciOptions gives each option of a Bazel invocation beside the file that holds it, and what it cannot read.
func ciOptions(files map[string]string, command bazelInvocation) (options [][2]string, unread []string) {
	type option struct {
		order      int
		file, text string
	}
	order := []string{"always", "common", "build", "test", "the job"}
	configs := map[string][]option{}
	var sandboxLines []string
	// take reads the words after a command, or those of the job's own command where source is "the job".
	take := func(file, source, config string, texts []string) {
		for i, text := range texts {
			switch before := texts[max(i-1, 0)]; {
			case strings.HasPrefix(text, "--"):
				name, value, given := strings.Cut(text, "=")
				if !given && i+1 < len(texts) && !strings.HasPrefix(texts[i+1], "-") {
					value = texts[i+1]
					text += "=" + value
				}
				at := slices.Index(order, source)
				configs[config] = append(configs[config], option{at, file, text})
				if name == "--config" {
					configs[config] = append(configs[config], option{at, file, "config " + value})
				}
			case i > 0 && strings.HasPrefix(before, "-") && !strings.Contains(before, "=") && !strings.HasPrefix(text, "-"):
			default:
				unread = append(unread, fmt.Sprintf("%s: %s", file, text))
			}
		}
	}
	rc := func(file, text string) {
		for _, line := range words(text) {
			if joined := strings.Join(line, " "); file != ".bazelrc" && strings.Contains(joined, "LEGION_TEST_SANDBOX") {
				sandboxLines = append(sandboxLines, joined)
			}
			if m := rcCommand.FindStringSubmatch(line[0]); m != nil {
				if m[1] != "test" || command.verb == "test" {
					take(file, m[1], m[2], line[1:])
				}
			} else if !otherCommand.MatchString(line[0]) {
				unread = append(unread, fmt.Sprintf("%s: %s", file, strings.Join(line, " ")))
			}
		}
	}
	for _, file := range slices.Sorted(maps.Keys(files)) {
		text := files[file]
		if strings.HasSuffix(file, ".bazelrc") {
			rc(file, text)
			continue
		}
		var script string
		var calls []workflowInvocation
		if strings.Contains(file, "/workflows/") {
			var err error
			script, err = buildAndTestScript(file, text)
			if err != nil {
				unread = append(unread, fmt.Sprintf("%s: %v", file, err))
				continue
			}
			calls, err = workflowInvocations(script)
			if err != nil {
				unread = append(unread, fmt.Sprintf("%s: the options of its bazel %s command: %v", file, command.phase, err))
				continue
			}
		}
		for line := range strings.Lines(text) {
			line = strings.TrimSpace(line)
			m := printed.FindStringSubmatch(line)
			switch {
			case strings.HasPrefix(line, "#"):
			case m != nil && printsOptions.MatchString(m[1]):
				for _, unquoted := range words(expanded.ReplaceAllString(m[1], "$")) {
					rc(file, unquoted[0])
				}
			case rcLike.MatchString(line) && !strings.Contains(line, "bazel "):
				if !slices.ContainsFunc(calls, func(call workflowInvocation) bool {
					return strings.Contains(line, strings.TrimSpace(call.firstLine))
				}) {
					unread = append(unread, fmt.Sprintf("%s: %s", file, line))
				}
			}
		}
		if script == "" {
			continue
		}
		const sandboxOption = `"${sandbox_line#test }"`
		var sandboxArg string
		if setup := sandboxLine.FindString(script); command.verb == "build" && setup != "" && len(sandboxLines) == 1 &&
			strings.Count(script, "sandbox_line") == strings.Count(setup, "sandbox_line")+strings.Count(script, sandboxOption) {
			if option, ok := strings.CutPrefix(sandboxLines[0], "test "); ok {
				sandboxArg = option
			}
		}
		matching := 0
		for _, call := range calls {
			if call.command.phase != command.phase || call.command.verb != command.verb ||
				(command.at.IsValid() && call.command.at != command.at) {
				continue
			}
			matching++
			args := slices.Clone(call.args)
			if sandboxArg != "" {
				for i, arg := range args {
					if arg == sandboxOption {
						args[i] = sandboxArg
					}
				}
			}
			for _, line := range words(strings.Join(args, " ")) {
				take(file, "the job", "", line)
			}
		}
		if matching != 1 {
			unread = append(unread, fmt.Sprintf("%s: want one bazel %s command, found %d", file, command.phase, matching))
		}
	}
	for _, held := range configs {
		slices.SortStableFunc(held, func(a, b option) int { return a.order - b.order })
	}
	var expand func(config string)
	expand = func(config string) {
		if _, defined := configs[config]; !defined {
			unread = append(unread, "--config="+config+", which no file defines")
		}
		for _, o := range configs[config] {
			if name, isConfig := strings.CutPrefix(o.text, "config "); isConfig {
				expand(name)
			} else {
				options = append(options, [2]string{o.file, o.text})
			}
		}
	}
	expand("")
	expand("linux")
	return options, unread
}

func readCIFiles(t *testing.T) map[string]string {
	t.Helper()
	files := map[string]string{}
	for _, name := range ciOptionFiles {
		raw, err := os.ReadFile(filepath.Join("..", "..", filepath.FromSlash(name)))
		if err != nil {
			t.Fatal(err)
		}
		files[name] = string(raw)
	}
	return files
}

// Each file that holds options of CI's bazel test gives the reader at least one: the comparison below
// cannot see what an option does in a file where the reader finds none.
func TestEachFileOfCIsOptionsGivesTheReaderAnOption(t *testing.T) {
	options, _ := ciOptions(readCIFiles(t), ciTest)
	for _, name := range ciOptionFiles {
		if !slices.ContainsFunc(options, func(o [2]string) bool { return o[0] == name }) {
			t.Errorf("no option of Bazel was found in %s", name)
		}
	}
	for _, o := range options {
		t.Logf("%s: %s", o[0], o[1])
	}
}

func optionValues(options [][2]string) map[string][]string {
	values := map[string][]string{}
	for _, o := range options {
		name, value, given := strings.Cut(strings.TrimPrefix(o[1], "--"), "=")
		replacesEarlier := name == "run_under"
		switch {
		case !given && strings.HasPrefix(name, "no"):
			name, value, replacesEarlier = name[len("no"):], "false", true
		case !given || value == "1" || value == "true":
			value, replacesEarlier = "true", true
		case value == "0" || value == "false":
			value, replacesEarlier = "false", true
		}
		if replacesEarlier {
			values[name] = nil
		}
		values[name] = append(values[name], value)
	}
	return values
}

func analysisDifferences(files map[string]string, workflow string) []string {
	files = maps.Clone(files)
	maps.DeleteFunc(files, func(name, _ string) bool { return strings.Contains(name, "/workflows/") && name != workflow })
	var found []string
	of := map[bazelInvocation]map[string][]string{}
	names := map[string][]string{}
	hasBuild := false
	var testCall bazelInvocation
	testCount := 0
	script, err := buildAndTestScript(workflow, files[workflow])
	if err != nil {
		return []string{fmt.Sprintf("%s: %v", workflow, err)}
	}
	calls, err := workflowInvocations(script)
	if err != nil {
		return []string{fmt.Sprintf("%s: %v", workflow, err)}
	}
	for _, call := range calls {
		command := call.command
		hasBuild = hasBuild || command.verb == "build"
		if command.verb == "test" {
			testCall = command
			testCount++
		}
		options, unread := ciOptions(files, command)
		for _, form := range unread {
			found = append(found, fmt.Sprintf("this test cannot tell which option bazel %s gets from %s", command.phase, form))
		}
		of[command] = optionValues(options)
		maps.Copy(names, of[command])
	}
	if !hasBuild || testCount != 1 {
		return append(found, workflow+": want at least one Bazel build and exactly one Bazel test")
	}
	for _, name := range slices.Sorted(maps.Keys(names)) {
		for command, options := range of {
			if build, test := options[name], of[testCall][name]; !leavesAnalysis.MatchString(name) && !slices.Equal(build, test) {
				found = append(found, fmt.Sprintf("%s: --%s is %q for bazel %s and %q for bazel test, and Bazel discards the build's analysis at bazel test when an option of its configuration differs: "+
					"give both the same, in a build: config that .bazelrc's test lines and the build step both name, or add the option to leavesAnalysis once a run shows that Bazel keeps the analysis",
					workflow, name, build, command.phase, test))
			}
		}
	}
	return found
}

func TestCIsBazelBuildHasTheAnalysisOptionsOfItsBazelTest(t *testing.T) {
	for _, workflow := range ciWorkflows {
		for _, difference := range analysisDifferences(readCIFiles(t), workflow) {
			t.Error(difference)
		}
	}
}

func TestAnOptionThatBuildAndTestDoNotShareIsReported(t *testing.T) {
	for name, c := range map[string]struct{ above, below, want string }{
		"of bazel test alone":               {below: "test:ci --action_env=X=1\n", want: "--action_env is "},
		"of CI, in another place":           {below: "build:ci --test_env=X=1\n", want: "--test_env is "},
		"of every build, above the configs": {above: "build --test_env=X=1\n"},
		"of every build, below the configs": {below: "build --test_env=X=1\n"},
	} {
		t.Run(name, func(t *testing.T) {
			files := readCIFiles(t)
			files[".bazelrc"] = c.above + files[".bazelrc"] + c.below
			found := strings.Join(analysisDifferences(files, ciWorkflows[0]), "\n")
			if c.want == "" && found != "" || !strings.Contains(found, c.want) {
				t.Errorf("the comparison reports %q, want %q", found, c.want)
			}
		})
	}
}

// This test checks what the candidate's option generator installs while pull-request CI
// still uses the comparison base's setup-bazel. The canary checks what the sandbox mounts.
// The fixture names no runner, so the sandbox must give each action a hostname that the fixture
// maps to a loopback address in a row musl's resolver reads: musl takes the address from the
// row's first byte and needs whitespace after the name, so a row that starts with a space maps
// nothing, and a row that ends without a newline does not map its last name. This test asks
// every row that names the hostname to end with a newline. Else, where git has no identity
// configured, its lookup of the hostname goes to a nameserver that no action in a network
// namespace reaches, and Bazel's musl git waits out a 5 s resolver timeout. Every line that names
// the hostname option is compared, so a later negation of it fails the test.
func TestSandboxRCInstallsPinnedHosts(t *testing.T) {
	actionDir := filepath.Join("..", "..", filepath.FromSlash(setupBazel))
	mountDir := t.TempDir()
	t.Setenv("LEGION_NAME_FILES_DIR", mountDir)
	fixture, err := os.ReadFile(filepath.Join(actionDir, "name-files", "hosts"))
	if err != nil {
		t.Fatal(err)
	}
	if len(fixture) == 0 {
		t.Fatal("hosts fixture is empty")
	}
	mapsLocalhost := false
	for _, row := range strings.SplitAfter(string(fixture), "\n") {
		line, _, _ := strings.Cut(row, "#")
		fields := strings.Fields(line)
		if len(fields) < 2 || !slices.Contains(fields[1:], "localhost") {
			continue
		}
		if !strings.HasPrefix(line, fields[0]) || !strings.HasSuffix(row, "\n") {
			t.Fatalf("hosts fixture row %q starts with a space or ends without a newline, so musl's resolver may skip it", row)
		}
		if address, err := netip.ParseAddr(fields[0]); err != nil || !address.IsLoopback() {
			t.Fatalf("hosts fixture maps localhost to %q, which is no loopback address", fields[0])
		}
		mapsLocalhost = true
	}
	if !mapsLocalhost {
		t.Fatal("hosts fixture does not map localhost, the hostname --sandbox_fake_hostname gives each sandboxed action")
	}
	sum := sha256.Sum256(fixture)
	digest := fmt.Sprintf("%x", sum[:6])
	installed := filepath.Join(mountDir, "hosts-"+digest)
	expectedLines := []string{
		"build --sandbox_fake_hostname",
		"build --test_env=LEGION_SANDBOX_HOSTNAME=localhost",
		"build --sandbox_add_mount_pair=" + installed + ":/etc/hosts",
		"build --test_env=LEGION_SANDBOX_HOSTS_DIGEST=" + digest,
	}
	out, err := exec.Command("bash", filepath.Join(actionDir, "sandbox-rc.sh")).CombinedOutput()
	if err != nil {
		t.Fatalf("run sandbox-rc.sh: %v\n%s", err, out)
	}
	var lines []string
	for _, line := range strings.Split(string(out), "\n") {
		for _, option := range []string{"sandbox_fake_hostname", "LEGION_SANDBOX_HOSTNAME", "--sandbox_add_mount_pair=", "--test_env=LEGION_SANDBOX_HOSTS_DIGEST="} {
			if strings.Contains(line, option) {
				lines = append(lines, line)
				break
			}
		}
	}
	if !slices.Equal(lines, expectedLines) {
		t.Fatalf("sandbox-rc.sh wrote hostname and hosts options %q, want %q", lines, expectedLines)
	}
	contents, err := os.ReadFile(installed)
	if err != nil {
		t.Fatalf("read emitted mount source %s: %v", installed, err)
	}
	installedSum := sha256.Sum256(contents)
	if installedDigest := fmt.Sprintf("%x", installedSum[:6]); installedDigest != digest || !bytes.Equal(contents, fixture) {
		t.Errorf("emitted mount source %s differs from the hosts fixture. Its digest is %s, want %s from the mount path and marker", installed, installedDigest, digest)
	}
}

func TestAnAdditionalBuildPhaseUsesTheSameAnalysisOptions(t *testing.T) {
	workflow := ciWorkflows[0]
	files := readCIFiles(t)
	delete(files, ciWorkflows[1])
	const flag = "--action_env=FIXTURE=1"
	const phase = "another-build"
	normal := regexp.MustCompile(`(?m)^ +bazel build (?:[^\n]*\\\n)*[^\n]+`).FindString(files[workflow])
	if normal == "" {
		t.Fatal("could not read the existing build invocation")
	}
	extra := strings.Replace(normal, "bazel build ", "ci_bazel_phase="+phase+" bazel build "+flag+" ", 1)
	files[workflow] = strings.Replace(files[workflow], normal, extra+"\n"+normal, 1)
	options, unread := ciOptions(files, bazelInvocation{phase: phase, verb: "build"})
	if len(unread) != 0 || !slices.Contains(options, [2]string{workflow, flag}) {
		t.Fatalf("the additional build's option was not read, got %v, unread %v", options, unread)
	}
	if found := analysisDifferences(files, workflow); len(found) != 1 {
		t.Errorf("want one analysis difference from %s, got %v", flag, found)
	}
	files[workflow] = strings.Replace(files[workflow], "ci_bazel_phase="+phase+" bazel build ", `command -- "bazel" build `, 1)
	if found := analysisDifferences(files, workflow); len(found) != 1 {
		t.Errorf("want one analysis difference when both builds have the same phase, got %v", found)
	}
}

func TestAnUnreadBuildInvocationIsReported(t *testing.T) {
	workflow := ciWorkflows[0]
	files := readCIFiles(t)
	const start = `ci_bazel_phase=test-build bazel build "${bazel_flags[@]}"`
	const status = `--build_event_json_file="$BEP_DIR/test-build.json" || status=$?`
	text := files[workflow]
	if strings.Count(text, start) != 1 || strings.Count(text, status) != 1 {
		t.Fatal("could not find the test prebuild to change")
	}
	text = strings.Replace(text, start, `ci_bazel_phase=test-build bazel build "$dynamic_flags"`, 1)
	files[workflow] = strings.Replace(text, status, `--build_event_json_file="$BEP_DIR/test-build.json" || { status=$?; }`, 1)
	delete(files, ciWorkflows[1])
	_, unread := ciOptions(files, bazelInvocation{phase: "test-build", verb: "build"})
	if !slices.Contains(unread, workflow+": $dynamic_flags") {
		t.Errorf("the comparison could not account for the dynamic flags, got %v", unread)
	}
}

func TestConditionalBuildOptionsAreCompared(t *testing.T) {
	workflow := ciWorkflows[0]
	files := readCIFiles(t)
	delete(files, ciWorkflows[1])
	if found := analysisDifferences(files, workflow); len(found) != 0 {
		t.Fatalf("ordinary build forms should agree, got %v", found)
	}
	const start = `ci_bazel_phase=test-build bazel build "${bazel_flags[@]}"`
	const end = `--build_event_json_file="$BEP_DIR/test-build.json" || status=$?`
	text := files[workflow]
	if strings.Count(text, start) != 1 || strings.Count(text, end) != 1 {
		t.Fatal("could not find the test prebuild in the workflow")
	}
	for _, extra := range []string{"", " --action_env=FIXTURE=1"} {
		conditional := "if " + start + extra
		changed := strings.Replace(text, start, conditional, 1)
		files[workflow] = strings.Replace(changed, end,
			`--build_event_json_file="$BEP_DIR/test-build.json"; then :; else status=$?; fi`, 1)
		want := 0
		if extra != "" {
			want = 1
		}
		if found := analysisDifferences(files, workflow); len(found) != want {
			t.Errorf("conditional build with added option %q gave %v, want %d differences", extra, found, want)
		}
		options, unread := ciOptions(files, bazelInvocation{phase: "test-build", verb: "build"})
		if len(unread) != 0 || slices.Contains(options, [2]string{workflow, "--action_env=FIXTURE=1"}) != (want == 1) {
			t.Errorf("the options of the conditional build with added option %q were misread, unread %v", extra, unread)
		}
	}
}

func TestUnaccountedSharedBuildFlagsAreReported(t *testing.T) {
	workflow := ciWorkflows[0]
	files := readCIFiles(t)
	const start = `ci_bazel_phase=test-build bazel build "${bazel_flags[@]}"`
	const end = `--build_event_json_file="$BEP_DIR/test-build.json" || status=$?`
	text := files[workflow]
	if strings.Count(text, start) != 1 || strings.Count(text, end) != 1 {
		t.Fatal("could not find the test prebuild")
	}
	for _, example := range []struct {
		setup, invocation string
		wantError         bool
	}{
		{":", start, false},
		{`unset 'bazel_flags[4]'`, start, true},
		{`bazel_flags+=(--action_env=FIXTURE=1)`, start, true},
		{"bazel_bin=bazel", strings.Replace(start, "bazel build", `"$bazel_bin" build --action_env=FIXTURE=1`, 1), true},
	} {
		changed := strings.Replace(text, start, "( "+example.setup+"; "+example.invocation, 1)
		files[workflow] = strings.Replace(changed, end,
			`--build_event_json_file="$BEP_DIR/test-build.json" ) || status=$?`, 1)
		if found := analysisDifferences(files, workflow); (len(found) > 0) != example.wantError {
			t.Errorf("prebuild with %q gave %v", example.setup, found)
		}
	}
	changed := strings.Replace(text, start, `fixture() { local -a bazel_flags+=(--nokeep_going); `+start, 1)
	files[workflow] = strings.Replace(changed, end,
		`--build_event_json_file="$BEP_DIR/test-build.json"; }; fixture || status=$?`, 1)
	if found := analysisDifferences(files, workflow); len(found) == 0 {
		t.Error("the comparison did not report a local array that shadows the shared build flags")
	}
}

func TestFlagsThatDropTheAnalysisStandOnlyWhereBazelTestRunsAlone(t *testing.T) {
	const alone = "phases=(test)\n"
	const before = "phases=(test-build test build)\n"
	const dropping = "bazel_flags+=(--notrack_incremental_state --discard_analysis_cache --nokeep_state_after_build)"
	const afterLoop = "if [[ $result == 0 && -n ${LEGION_PACKAGE_TESTS:-} ]]; then\n"
	const loop = "for phase in \"${phases[@]}\"; do\n"
	const ownBuild = `bazel build "${bazel_flags[@]}" "$patterns" --build_tag_filters=-manual`
	const ownBuildEnd = "|| status=$?"
	for _, workflow := range ciWorkflows {
		files := readCIFiles(t)
		text := files[workflow]
		if strings.Count(text, alone) != 1 || strings.Count(text, before) != 1 || strings.Count(text, dropping) != 1 ||
			strings.Count(text, afterLoop) != 1 || strings.Count(text, loop) != 1 || strings.Count(text, ownBuild) != 1 {
			t.Fatalf("%s: could not find the phases, the flags that drop the analysis, the loop over the phases and its build", workflow)
		}
		indentOf := func(line string) string {
			return text[strings.LastIndex(text[:strings.Index(text, line)], "\n")+1 : strings.Index(text, line)]
		}
		indent := indentOf(alone)
		afterIn := func(base, command string) string {
			return strings.Replace(base, afterLoop, command+"\n"+indentOf(afterLoop)+afterLoop, 1)
		}
		after := func(command string) string { return afterIn(text, command) }
		build := text[strings.Index(text, ownBuild):]
		build = build[:strings.Index(build, ownBuildEnd)+len(ownBuildEnd)]
		keeping := strings.Replace(text, indentOf(dropping)+dropping+"\n", "", 1)
		if keeping == text {
			t.Fatalf("%s: could not take out the flags that drop the analysis", workflow)
		}
		for _, example := range []struct {
			name, text string
			wantError  bool
		}{
			{"as written", text, false},
			{"without the flags that drop the analysis", keeping, false},
			{"without the flags that drop the analysis, before a copy of the loop's build after the loop", afterIn(keeping, build), false},
			{"after a build", strings.Replace(text, before, before+indent+"bazel_flags+=(--discard_analysis_cache)\n", 1), true},
			{"before a later build", strings.Replace(text, dropping, dropping+"\n"+indent+"phases=(test build)", 1), true},
			{"with an unread phase", strings.Replace(text, alone, "phases=(\"$first\")\n", 1), true},
			{"after phases+=(test)", strings.Replace(text, alone, "phases=(build)\n"+indent+"phases+=(test)\n", 1), true},
			{"after phases=(test test)", strings.Replace(text, alone, "phases=(test test)\n", 1), true},
			{"before phases+=(build)", strings.Replace(text, dropping, dropping+"\n"+indent+"phases+=(build)", 1), true},
			{"before phases[1]=build", strings.Replace(text, dropping, dropping+"\n"+indent+"phases[1]=build", 1), true},
			{"before a copy of the loop's build after the loop", after(build), true},
			{"before a timed bazel build after the loop", after("timeout 600s bazel build //..."), true},
			{"before a bazel build with a kill delay after the loop", after("timeout -k 5s 600s bazel build //..."), true},
			{"before a bazel build under env after the loop", after("env X=1 bazel build //..."), true},
			{"before a wrapped bazel build after the loop", after("retry bazel build //..."), true},
			{"before a timed bazel info after the loop", after("timeout 30s bazel info release"), true},
			{"with a timed bazel build in the loop", strings.Replace(text, loop, loop+indentOf(loop)+"  timeout 600s bazel build //...\n", 1), true},
		} {
			files[workflow] = example.text
			if found := analysisDifferences(files, workflow); (len(found) > 0) != example.wantError {
				t.Errorf("%s, %s: %v", workflow, example.name, found)
			}
		}
	}
}

func TestCIsBuildStepTakesOnlyTheLineThatSetupBazelWrites(t *testing.T) {
	// The generator installs the hosts fixture where LEGION_NAME_FILES_DIR says, and writes to the
	// shared /tmp without it, where another run of another session would read what this one wrote.
	command := exec.Command("bash", filepath.Join("..", "..", filepath.FromSlash(setupBazel), "sandbox-rc.sh"))
	command.Env = append(os.Environ(), "LEGION_NAME_FILES_DIR="+t.TempDir())
	out, err := command.Output()
	if err != nil {
		t.Fatal(err)
	}
	written := string(out)
	if strings.Contains(written, "--sandbox_base") {
		t.Fatal("keep build and test sandboxes on disk under the output base: bazel test also builds cold dependencies")
	}
	line := regexp.MustCompile(`(?m)^.*LEGION_TEST_SANDBOX.*\n`).FindString(written)
	files := readCIFiles(t)
	for _, workflow := range ciWorkflows {
		script, err := buildAndTestScript(workflow, files[workflow])
		if err != nil {
			t.Fatal(err)
		}
		for name, c := range map[string]struct {
			rc    string
			taken bool
		}{
			"the line":      {written, true},
			"no line":       {strings.Replace(written, line, "", 1), false},
			"two lines":     {written + line, false},
			"another value": {strings.Replace(written, "LEGION_TEST_SANDBOX=", "LEGION_TEST_SANDBOX=another-", 1), false},
		} {
			t.Run(filepath.Base(workflow)+", "+name, func(t *testing.T) {
				home := t.TempDir()
				if err := os.WriteFile(filepath.Join(home, ".bazelrc"), []byte(c.rc), 0o600); err != nil {
					t.Fatal(err)
				}
				step := exec.Command("bash", "-euo", "pipefail", "-c", sandboxLine.FindString(script))
				step.Env = append(os.Environ(), "HOME="+home)
				if said, err := step.CombinedOutput(); (err == nil) != c.taken {
					t.Errorf("the build step's check of a home rc with %s gives %v and says %q, want it to pass: %t", name, err, said, c.taken)
				}
			})
		}
	}
}

func plantedOptions(before, after map[string]string) []string {
	had, _ := ciOptions(before, ciTest)
	options, found := ciOptions(after, ciTest)
	for _, o := range options {
		if name, _, _ := strings.Cut(o[1], "="); name != "--config" && !slices.Contains(had, o) {
			found = append(found, o[0]+": "+o[1])
		}
	}
	return found
}

// An option that CI's bazel test takes is found in each file, and in each way that Bazel, a shell or
// a workflow can write it, or else the reader says that it cannot read it. A --config is left out,
// since it only names other lines. Where the option follows another one, the files it is compared
// with already hold that other option alone, so the case does not rest on what .bazelrc holds today.
func TestAnOptionThatCITakesIsFoundHoweverItIsWritten(t *testing.T) {
	const rc, workflow = ".bazelrc", ".github/workflows/ci.yaml"
	before := func(anchor, planted string) func(string) string {
		return func(text string) string {
			if strings.Count(text, anchor) != 1 {
				t.Fatalf("%q is in the file %d times, want once", anchor, strings.Count(text, anchor))
			}
			return strings.Replace(text, anchor, planted+anchor, 1)
		}
	}
	after := func(planted string) func(string) string { return func(text string) string { return text + planted } }
	const flags, command = "            --jobs=100)\n", "--build_tests_only \\\n"
	alone := map[string]string{"after another on one line": "build --keep_going\n", "on the next line": "build --keep_going\n"}
	for name, c := range map[string]struct {
		file, want string
		plant      func(string) string
	}{
		"for every command":             {rc, "--compilation_mode=opt", after("common --compilation_mode=opt\n")},
		"for every command, by always":  {rc, "--compilation_mode=opt", after("always --compilation_mode=opt\n")},
		"for every build":               {rc, "--define=a=b", after("build --define=a=b\n")},
		"for CI":                        {rc, "--define=a=b", after("test:ci --define=a=b\n")},
		"for Linux":                     {rc, "--define=a=b", after("build:linux --define=a=b\n")},
		"after another on one line":     {rc, "--define=a=b", after("build --keep_going --define=a=b\n")},
		"with its value after a space":  {rc, "--compilation_mode", after("build --compilation_mode opt\n")},
		"in its short form":             {rc, "-c", after("build -c opt\n")},
		"in quotes":                     {rc, "--define=a=b", after("build '--define=a=b'\n")},
		"in part in quotes":             {rc, "--define=a=b", after("build --def\"ine=a=b\"\n")},
		"on the next line":              {rc, "--define=a=b", after("build --keep_going \\\n  --define=a=b\n")},
		"by a config that CI names":     {rc, "--define=a=b", after("build:ci --config=fast\nbuild:fast --define=a=b\n")},
		"by a config of a config":       {rc, "--define=a=b", after("build:ci --config fast\nbuild:fast --config=faster\nbuild:faster --define=a=b\n")},
		"by a config of no file":        {rc, "--config=fast, which no file defines", after("build:ci --config=fast\n")},
		"in a file that this imports":   {rc, "import %workspace%/other.bazelrc", after("import %workspace%/other.bazelrc\n")},
		"in a file that may exist":      {rc, "try-import %workspace%/other.bazelrc", after("try-import %workspace%/other.bazelrc\n")},
		"for the sandbox":               {setupBazel + "sandbox.bazelrc", "--define=a=b", after("build --define=a=b\n")},
		"by a script":                   {setupBazel + "home-rc.sh", "--define=a=b", before("  echo \"common --jobs=64\"\n", "  echo 'common --define=a=b'\n")},
		"by a script, for CI":           {setupBazel + "home-rc.sh", "--define=a=b", before("  echo \"common --jobs=64\"\n", "  printf \"build:ci --define=a=b\\n\"\n")},
		"by the script of the sandbox":  {setupBazel + "sandbox-rc.sh", "--define=a=b", after("printf 'test --define=a=b\\n'\n")},
		"by a script, as one text":      {setupBazel + "home-rc.sh", "common --define=a=b", before("  echo \"common --jobs=64\"\n", "  cat <<EOF\ncommon --define=a=b\nEOF\n")},
		"by a step of the action":       {setupBazel + "action.yml", "--define=$", after("        echo \"build --define=${X:-a b}\" >> \"$HOME/.bazelrc\"\n")},
		"by the job":                    {workflow, "--define=a=b", before(flags, "            --define=a=b\n")},
		"by the job, in its short form": {workflow, "-c", before(flags, "            -c opt\n")},
		"by the job, in quotes":         {workflow, "--define=a=$b", before(flags, "            \"--define=a=$b\"\n")},
		"by the job, later":             {workflow, "the options of its bazel test command", before("          status=0\n", "          bazel_flags+=(--define=a=b)\n")},
		"by the test command":           {workflow, "--define=a=b", before(command, "--define=a=b ")},
		"by a variable of the job":      {workflow, "$more", before(command, "\"$more\" ")},
		"by the other workflow":         {".github/workflows/main-cache.yaml", "--define=a=b", before(flags, "            --define=a=b\n")},
		"a program for --run_under":     {rc, "--run_under=//packages/other:program", after("test:ci --run_under=//packages/other:program\n")},
	} {
		t.Run(name, func(t *testing.T) {
			files, known := readCIFiles(t), readCIFiles(t)
			files[c.file] = c.plant(files[c.file])
			known[c.file] += alone[name]
			found := plantedOptions(known, files)
			slices.Sort(found)
			if found = slices.Compact(found); len(found) != 1 || !strings.Contains(found[0], c.want) {
				t.Errorf("the options that fail are %q, want one that holds %q", found, c.want)
			}
		})
	}
}
