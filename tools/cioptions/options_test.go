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
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

const setupBazel = ".github/actions/setup-bazel/"

// ciOptionFiles hold the options of the bazel test command of CI's jobs: files that Bazel reads, scripts
// that write such lines, and the two workflows that run the command.
var ciOptionFiles = []string{".bazelrc", setupBazel + "home-rc.sh", setupBazel + "remote-cache.sh", setupBazel + "sandbox.bazelrc", setupBazel + "sandbox-rc.sh",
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
	flagsList      = regexp.MustCompile(`(?s)\n +bazel_flags=\((.*?)\)\n`)
	patternsWord   = regexp.MustCompile(`\n +patterns=(.*)\n`)
	ciCommandStart = regexp.MustCompile(`(?m)^[\t ]+(?:[a-zA-Z_]\w*=[^\t \n]+[\t ]+)*(?:command[\t ]+)?bazel(?:isk)?[\t ]+(?:build|test)\b`)
	ciCommandLine  = regexp.MustCompile(`(?m)^ +(?:ci_bazel_phase=([\w-]+) )?bazel (build|test) ((?:[^\n]*\\\n)*[^\n]*?) \|\| status=\$\?$`)
	ciTest         = bazelInvocation{phase: "test", verb: "test"}
	sandboxLine    = regexp.MustCompile(`\n +sandbox_line=\$\(grep -F LEGION_TEST_SANDBOX "\$HOME/\.bazelrc" \|\| true\)\n +if \[\[ ! "\$sandbox_line" =~ .+ \]\]; then\n +echo "::error::.+"\n +exit 1\n +fi\n`)
	leavesAnalysis = regexp.MustCompile(`^(config|jobs|keep_going|sandbox_base|test_output|test_timeout|test_size_filters|(build|test)_tag_filters|build_tests_only|` +
		`build_event_json_file|execution_log_compact_file|experimental_ui_max_stdouterr_bytes)$`)
)

type bazelInvocation struct{ phase, verb string }

func invocationOf(match []string) bazelInvocation {
	phase, verb := match[1], match[2]
	if phase == "" {
		phase = verb
	}
	return bazelInvocation{phase: phase, verb: verb}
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
			case source == "the job" && (text == "$patterns" || text == "${bazel_flags[@]}"):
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
				unread = append(unread, fmt.Sprintf("%s: %s", file, line))
			}
		}
		if !strings.Contains(file, "/workflows/") {
			continue
		}
		const sandboxOption = `"${sandbox_line#test }"`
		if setup := sandboxLine.FindString(text); command.verb == "build" && setup != "" && len(sandboxLines) == 1 &&
			strings.Count(text, "sandbox_line") == strings.Count(setup, "sandbox_line")+strings.Count(text, sandboxOption) {
			if passed, ofTest := strings.CutPrefix(sandboxLines[0], "test "); ofTest {
				text = strings.ReplaceAll(text, sandboxOption, passed)
			}
		}
		lists := flagsList.FindAllStringSubmatch(text, -1)
		for _, m := range slices.Concat(lists, patternsWord.FindAllStringSubmatch(text, -1)) {
			for _, line := range words(m[1]) {
				take(file, "the job", "", line)
			}
		}
		calls := ciCommandLine.FindAllStringSubmatch(text, -1)
		matching := 0
		for _, call := range calls {
			if invocationOf(call) == command {
				matching++
				for _, line := range words(call[3]) {
					take(file, "the job", "", line)
				}
			}
		}
		starts := ciCommandStart.FindAllStringIndex(text, -1)
		if used := strings.Count(text, `"${bazel_flags[@]}"`); len(starts) != len(calls) || used != len(calls) || len(lists) != 1 || matching != 1 || strings.Count(text, "bazel_flags") != used+1 || strings.Contains(text, "patterns+=") {
			unread = append(unread, file+": the options of its bazel "+command.phase+" command")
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
	for _, call := range ciCommandLine.FindAllStringSubmatch(files[workflow], -1) {
		command := invocationOf(call)
		hasBuild = hasBuild || command.verb == "build"
		options, unread := ciOptions(files, command)
		for _, form := range unread {
			found = append(found, fmt.Sprintf("this test cannot tell which option bazel %s gets from %s", command.phase, form))
		}
		of[command] = optionValues(options)
		maps.Copy(names, of[command])
	}
	if !hasBuild || of[ciTest] == nil {
		return append(found, workflow+": could not read both a Bazel build and the Bazel test")
	}
	for _, name := range slices.Sorted(maps.Keys(names)) {
		for command, options := range of {
			if build, test := options[name], of[ciTest][name]; !leavesAnalysis.MatchString(name) && !slices.Equal(build, test) {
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

func TestAnAdditionalBuildPhaseUsesTheSameAnalysisOptions(t *testing.T) {
	workflow := ciWorkflows[0]
	files := readCIFiles(t)
	delete(files, ciWorkflows[1])
	const flag = "--action_env=FIXTURE=1"
	const phase = "another-build"
	var normal string
	for _, call := range ciCommandLine.FindAllStringSubmatch(files[workflow], -1) {
		if invocationOf(call) == (bazelInvocation{phase: "build", verb: "build"}) {
			normal = call[0]
			break
		}
	}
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
	text = strings.Replace(text, start, `ci_bazel_phase=test-build bazel build --config=ci --action_env=FIXTURE=1`, 1)
	files[workflow] = strings.Replace(text, status, `--build_event_json_file="$BEP_DIR/test-build.json" || { status=$?; }`, 1)
	if found := analysisDifferences(files, workflow); len(found) == 0 {
		t.Error("the comparison accepted a build invocation it could not read")
	}
}

func TestCIsBuildStepTakesOnlyTheLineThatSetupBazelWrites(t *testing.T) {
	out, err := exec.Command("bash", filepath.Join("..", "..", filepath.FromSlash(setupBazel), "sandbox-rc.sh")).Output()
	if err != nil {
		t.Fatal(err)
	}
	written := string(out)
	line := regexp.MustCompile(`(?m)^.*LEGION_TEST_SANDBOX.*\n`).FindString(written)
	files := readCIFiles(t)
	for _, workflow := range ciWorkflows {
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
				step := exec.Command("bash", "-euo", "pipefail", "-c", sandboxLine.FindString(files[workflow]))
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
		"by a script, for CI":           {setupBazel + "remote-cache.sh", "--define=a=b", before("    echo \"common --remote_retries=3\"\n", "    printf \"build:ci --define=a=b\\n\"\n")},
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
