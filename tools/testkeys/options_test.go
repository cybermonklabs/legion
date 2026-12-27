package main

import (
	"fmt"
	"maps"
	"os"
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
	printsOptions = regexp.MustCompile(`^["'](?:common|always|build|test)(?::[\w-]+)? `)
	rcLike        = regexp.MustCompile(`(?:^|[^\w-])(?:(?:common|always|build|test)(?::[\w-]+)?["']? +["']?(?:--|-[cjk] )|(?:try-)?import(?:-if-bazel-version)? +\S*[%/])`)
	expanded      = regexp.MustCompile(`\$\{[^}]*\}`)
	flagsList     = regexp.MustCompile(`(?s)\n +bazel_flags=\((.*?)\)\n`)
	patternsWord  = regexp.MustCompile(`\n +patterns=(.*)\n`)
	ciCommands    = map[string]*regexp.Regexp{
		"build": regexp.MustCompile(`\n +bazel build ((?:.*\\\n)*.*)\n`),
		"test":  regexp.MustCompile(`(?s)\n +bazel test (.*?)\|\| status=\$\?`),
	}
	sandboxLine    = regexp.MustCompile(`\n +sandbox_line=\$\(grep -F LEGION_TEST_SANDBOX "\$HOME/\.bazelrc" \|\| true\)\n +if \[\[ ! "\$sandbox_line" =~ (.+) \]\]; then\n +echo "::error::.+"\n +exit 1\n +fi\n`)
	leavesAnalysis = regexp.MustCompile(`^(config|sandbox_base|test_output|test_timeout|test_size_filters|(build|test)_tag_filters|build_tests_only|` +
		`build_event_json_file|execution_log_compact_file|experimental_ui_max_stdouterr_bytes)$`)
)

// ciOptions gives each option of the bazel command, build or test, of CI's jobs beside the file that holds
// it, and what of these files it cannot read: an option that is written in such a form can be any option.
func ciOptions(files map[string]string, command string) (options [][2]string, unread []string) {
	type option struct{ file, text string }
	configs := map[string][]option{}
	var sandboxLines []string
	// take reads the words after a command, or those of the job's own command where direct is set.
	take := func(file, config string, texts []string, direct bool) {
		for i, text := range texts {
			switch before := texts[max(i-1, 0)]; {
			case strings.HasPrefix(text, "--"):
				name, value, given := strings.Cut(text, "=")
				if !given && i+1 < len(texts) && !strings.HasPrefix(texts[i+1], "-") {
					value = texts[i+1]
					text += "=" + value
				}
				configs[config] = append(configs[config], option{file, text})
				if name == "--config" {
					configs[config] = append(configs[config], option{file, "config " + value})
				}
			case direct && (text == "$patterns" || text == "${bazel_flags[@]}"):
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
				if m[1] != "test" || command == "test" {
					take(file, m[2], line[1:], false)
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
		if m := sandboxLine.FindStringSubmatch(text); command == "build" && m != nil && strings.Count(text, "sandbox_line") == 3 && len(sandboxLines) == 1 &&
			regexp.MustCompile(m[1]).MatchString(strings.Replace(sandboxLines[0], "%sn", "0123456789ab", 1)) {
			text = strings.Replace(text, `"${sandbox_line#test }"`, strings.TrimPrefix(sandboxLines[0], "test "), 1)
		}
		lists, calls := flagsList.FindAllStringSubmatch(text, -1), ciCommands[command].FindAllStringSubmatch(text, -1)
		for _, m := range slices.Concat(lists, patternsWord.FindAllStringSubmatch(text, -1), calls) {
			for _, line := range words(m[1]) {
				take(file, "", line, true)
			}
		}
		if used := strings.Count(text, `"${bazel_flags[@]}"`); len(lists) != 1 || len(calls) != 1 || strings.Count(text, "bazel_flags") != used+1 || strings.Contains(text, "patterns+=") {
			unread = append(unread, file+": the options of its bazel "+command+" command")
		}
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

// unknownTo gives the options of these that leave every test of every target with no key.
func unknownTo(options [][2]string) []string {
	var out []string
	for _, o := range options {
		if !harmlessOptions.MatchString(o[1]) && !harmlessFlags.MatchString(o[1]) && !runOptions.MatchString(o[1]) && !linkFlags.MatchString(o[1]) {
			out = append(out, o[0]+": "+o[1])
		}
	}
	return out
}

// Every option of the bazel test command of CI's jobs is one that the command's reader knows, wherever
// it is written: one that is not leaves every test of every target with no key, so the change that adds
// it fails here. A --config that no job takes is not read.
func TestEveryOptionOfCIsBazelTestIsKnown(t *testing.T) {
	options, unread := ciOptions(readCIFiles(t), "test")
	for _, form := range unread {
		t.Errorf("this test cannot tell which option Bazel gets from %s", form)
	}
	for _, o := range unknownTo(options) {
		t.Errorf("testkeys does not know what this option makes Bazel compile, so no test would have a key: %s", o)
	}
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

func TestCIsBazelBuildHasTheAnalysisOptionsOfItsBazelTest(t *testing.T) {
	for _, workflow := range []string{".github/workflows/ci.yaml", ".github/workflows/main-cache.yaml"} {
		files := readCIFiles(t)
		maps.DeleteFunc(files, func(name, _ string) bool { return strings.Contains(name, "/workflows/") && name != workflow })
		of := map[string]map[string][]string{}
		names := map[string][]string{}
		for command := range ciCommands {
			options, unread := ciOptions(files, command)
			for _, form := range unread {
				t.Errorf("this test cannot tell which option bazel %s gets from %s", command, form)
			}
			of[command] = optionValues(options)
			maps.Copy(names, of[command])
		}
		for _, name := range slices.Sorted(maps.Keys(names)) {
			if build, test := of["build"][name], of["test"][name]; !leavesAnalysis.MatchString(name) && !slices.Equal(build, test) {
				t.Errorf("%s: --%s is %q for bazel build and %q for bazel test, and Bazel discards the build's analysis at bazel test when an option of its configuration differs: "+
					"give both the same, in a build: config that .bazelrc's test lines and the build step both name, or add the option to leavesAnalysis once a run shows that Bazel keeps the analysis",
					workflow, name, build, test)
			}
		}
	}
}

// An option that testkeys does not know fails the test above in each file and in each way that Bazel, a
// shell or a workflow can write it.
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
	const flags, command = "            --jobs=64)\n", "--build_tests_only \\\n"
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
			files := readCIFiles(t)
			files[c.file] = c.plant(files[c.file])
			options, unread := ciOptions(files, "test")
			found := append(unknownTo(options), unread...)
			slices.Sort(found)
			if found = slices.Compact(found); len(found) != 1 || !strings.Contains(found[0], c.want) {
				t.Errorf("the options that fail are %q, want one that holds %q", found, c.want)
			}
		})
	}
}
