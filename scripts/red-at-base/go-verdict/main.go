// Command go-verdict reads one Go run for scripts/red-at-base.sh. Its json mode takes the -run
// regex and exit status, reads go test -json on stdin, and writes the run's text to stderr.
// Its build-log mode takes a build's subject and exit status and reads its plain log on stdin.
// Both write "<VERDICT><tab><what decided it>" to stdout. A successful build-log writes nothing.
// The script builds this helper under TMPDIR for lists that hold go or e2e lines.
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"
)

type event struct {
	Action      string
	Test        string
	Output      string
	FailedBuild string
}

// splitRegexp is testing/match.go's: the regex split at each / and | outside [] and (), into its
// alternatives, each one pattern for each level of a test's name. Each pattern is then rewritten,
// as the testing package's verify does (rewrite, below), before it is compiled.
func splitRegexp(s string) [][]string {
	var alternatives [][]string
	var levels []string
	cs, cp := 0, 0
	for i := 0; i < len(s); {
		switch s[i] {
		case '[':
			cs++
		case ']':
			if cs--; cs < 0 {
				cs = 0
			}
		case '(':
			if cs == 0 {
				cp++
			}
		case ')':
			if cs == 0 {
				cp--
			}
		case '\\':
			i++
		case '/', '|':
			if cs == 0 && cp == 0 {
				levels = append(levels, s[:i])
				if s[i] == '|' {
					alternatives = append(alternatives, levels)
					levels = nil
				}
				s = s[i+1:]
				i = 0
				continue
			}
		}
		i++
	}
	return append(alternatives, append(levels, s))
}

// rewrite is testing/match.go's: each blank becomes _, and an unprintable character its Go escape,
// as the testing package rewrites both a subtest's name and each pattern of -run.
func rewrite(s string) string {
	b := []byte{}
	for _, r := range s {
		switch {
		case isSpace(r):
			b = append(b, '_')
		case !strconv.IsPrint(r):
			s := strconv.QuoteRune(r)
			b = append(b, s[1:len(s)-1]...)
		default:
			b = append(b, string(r)...)
		}
	}
	return string(b)
}

// isSpace is testing/match.go's: not the same as Unicode's Z class.
func isSpace(r rune) bool {
	if r < 0x2000 {
		switch r {
		case '\t', '\n', '\v', '\f', '\r', ' ', 0x85, 0xA0, 0x1680:
			return true
		}
	} else {
		if r <= 0x200a {
			return true
		}
		switch r {
		case 0x2028, 0x2029, 0x202f, 0x205f, 0x3000:
			return true
		}
	}
	return false
}

type selector [][]*regexp.Regexp

// selects: the name, split at each /, matches each pattern of one alternative.
func (sel selector) selects(name string) bool {
	levels := strings.Split(name, "/")
	for _, alternative := range sel {
		if len(levels) < len(alternative) {
			continue
		}
		matched := true
		for i, pattern := range alternative {
			if !pattern.MatchString(levels[i]) {
				matched = false
				break
			}
		}
		if matched {
			return true
		}
	}
	return false
}

var compileError = regexp.MustCompile(`^[^ \t#].*:[0-9]+:[0-9]+: `)

// A filesystem refusal is environmental even when Go prefixes the operation with file:line:col.
// Match the operation and errno, not a module name or a particular GOMODCACHE path. A missing
// file, invalid import or other package-loading error is not a write refusal.
var filesystemRefusal = regexp.MustCompile(`(?:^|: )(?:mkdir|open|creat|rename|write|remove|unlink|chmod|chown) .+: (?:read-only file system|permission denied|operation not permitted)$`)

func unavailableBuild(out string) bool {
	return strings.Contains(out, "GOPROXY=off") ||
		strings.Contains(out, "toolchain not available") ||
		filesystemRefusal.MatchString(out)
}

// buildFailure classifies only compiler/package-loader output, never output from a test.
// Both JSON build events and an e2e driver's plain build log use these rules.
func buildFailure(build []string, subject string) string {
	for _, out := range build {
		if unavailableBuild(out) {
			return "NO-TEST\t" + subject + " cannot build in this environment: " + out
		}
	}
	// A name declared twice can come from the base's copy of a test file the change renames.
	// No list can exclude that file. The script removes committed deletions before building.
	for _, out := range build {
		if strings.Contains(out, "redeclared") || strings.Contains(out, "other declaration of") {
			return "NO-TEST\t" + subject + " declares one name twice, which no list of files can avoid: " + out
		}
	}
	for _, out := range build {
		if compileError.MatchString(out) {
			return "BUILD-FAILED\t" + out
		}
	}
	for _, out := range build {
		if out != "" && !strings.HasPrefix(out, "#") {
			return "BUILD-FAILED\t" + out
		}
	}
	return "BUILD-FAILED\tthe test build failed"
}

func buildLog(subject string, status int, stream io.Reader) string {
	if status == 0 {
		return ""
	}
	var build []string
	scanner := bufio.NewScanner(stream)
	scanner.Buffer(make([]byte, 0, 64<<10), 64<<20)
	for scanner.Scan() {
		build = append(build, scanner.Text())
	}
	if err := scanner.Err(); err != nil {
		return "NO-TEST\tthe tool could not read the build's log: " + err.Error()
	}
	return buildFailure(build, subject)
}

func verdict(regex string, status int, stream io.Reader, text io.Writer) string {
	var sel selector
	for _, alternative := range splitRegexp(regex) {
		var patterns []*regexp.Regexp
		for _, pattern := range alternative {
			compiled, err := regexp.Compile(rewrite(pattern))
			if err != nil {
				return "NO-TEST\tgo test cannot read the regex: " + err.Error()
			}
			patterns = append(patterns, compiled)
		}
		sel = append(sel, patterns)
	}
	var (
		built                                               = true
		build                                               []string
		first, panicked, offline, outside, fail, pass, skip string
		noTests, noTestFiles                                bool
		started                                             []string
		ended                                               = map[string]bool{}
	)
	scanner := bufio.NewScanner(stream)
	scanner.Buffer(make([]byte, 0, 64<<10), 64<<20)
	for scanner.Scan() {
		line := scanner.Text()
		var e event
		if !strings.HasPrefix(line, "{") || json.Unmarshal([]byte(line), &e) != nil {
			// What go printed outside the stream, such as a refusal of its arguments.
			fmt.Fprintln(text, line)
			if first == "" && strings.TrimSpace(line) != "" {
				first = line
			}
			if offline == "" && unavailableBuild(line) {
				offline = line
			}
			continue
		}
		switch e.Action {
		case "build-output":
			io.WriteString(text, e.Output)
			build = append(build, strings.TrimRight(e.Output, "\n"))
		case "build-fail":
			built = false
		case "output":
			io.WriteString(text, e.Output)
			out := strings.TrimRight(e.Output, "\n")
			if panicked == "" && strings.HasPrefix(out, "panic: ") {
				panicked = out
			}
			if e.Test == "" && strings.Contains(out, "no tests to run") {
				noTests = true
			}
			if first == "" && strings.TrimSpace(out) != "" && !strings.HasPrefix(out, "=== ") {
				first = out
			}
		case "run":
			if sel.selects(e.Test) {
				started = append(started, e.Test)
			}
		case "pass", "fail", "skip":
			if e.Test == "" {
				built = built && e.FailedBuild == ""
				noTestFiles = noTestFiles || e.Action == "skip"
				continue
			}
			ended[e.Test] = true
			result := "--- " + strings.ToUpper(e.Action) + ": " + e.Test
			switch {
			case !sel.selects(e.Test):
				if e.Action == "fail" && outside == "" {
					outside = result
				}
			case e.Action == "fail" && fail == "":
				fail = result
			case e.Action == "pass" && pass == "":
				pass = result
			case e.Action == "skip" && skip == "":
				skip = result
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return "NO-TEST\tthe tool could not read the run's stream: " + err.Error()
	}
	if offline != "" && len(started) == 0 && fail == "" && pass == "" {
		return "NO-TEST\tthe build cannot run in this environment: " + offline
	}
	if !built {
		return buildFailure(build, "the build")
	}
	if fail != "" {
		return "RED\t" + fail
	}
	if status != 0 {
		for _, name := range started {
			if !ended[name] {
				why := panicked
				if why == "" {
					why = "exit " + strconv.Itoa(status)
				}
				return "RED\t" + name + " started and did not end: " + why
			}
		}
		if pass != "" {
			return fmt.Sprintf("GREEN\t%s, and then the run failed outside the tests the regex names (exit %d)", pass, status)
		}
		why := outside
		if why == "" {
			why = first
		}
		return fmt.Sprintf("NO-TEST\tthe run failed (exit %d) before a test the regex names ran: %s", status, why)
	}
	switch {
	case pass != "":
		return "GREEN\t" + pass
	case skip != "":
		return "NO-TEST\tevery test the regex names skipped: " + skip
	case noTestFiles:
		return "NO-TEST\tthe package has no test files"
	case noTests:
		return "NO-TEST\tno tests to run"
	}
	return "NO-TEST\tno test the regex names ran; only tests it reaches as the parents of others ran"
}

func main() {
	if len(os.Args) != 4 || (os.Args[1] != "json" && os.Args[1] != "build-log") {
		fmt.Fprintln(os.Stderr, "usage: go-verdict json <regex> <exit status> < <go test -json stream>")
		fmt.Fprintln(os.Stderr, "       go-verdict build-log <subject> <exit status> < <plain build log>")
		os.Exit(2)
	}
	status, err := strconv.Atoi(os.Args[3])
	if err != nil {
		fmt.Fprintln(os.Stderr, "go-verdict: the exit status is no number:", os.Args[3])
		os.Exit(2)
	}
	var result string
	if os.Args[1] == "json" {
		result = verdict(os.Args[2], status, os.Stdin, os.Stderr)
	} else {
		result = buildLog(os.Args[2], status, os.Stdin)
	}
	if result != "" {
		fmt.Println(result)
	}
}
