package tests3

import (
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"
)

const (
	suitePath      = ".github/scripts/dispatch-browser-shard-suite.sh"
	waitScriptPath = ".github/scripts/dispatch-browser-wait-for-store.sh"
	prepareLine    = `packages/envoy/internal/tests3/one-collection.sh prepare dispatch-e2e-objects "$RUNNER_TEMP/weed.log"`
	checkLine      = `packages/envoy/internal/tests3/one-collection.sh check dispatch-e2e-objects "$RUNNER_TEMP/weed.log"`
	// The shard suite's two lines: the wait script and the check after the run, each from the root
	// the two scripts name their paths from, each under a timeout of its own.
	suiteWaitLine  = `(cd "$root" && timeout 180 ` + waitScriptPath + `)`
	suiteCheckLine = `(cd "$root" && timeout 120 ` + checkLine + `)`
)

// portWait matches the wait script's deadline for the S3 port's first answer, with its seconds.
var portWait = regexp.MustCompile(`deadline=\$\(\( \$\(date \+%s\) \+ (\d+) \)\)\nuntil s3 \d+ "the S3 port's first request"`)

// joins are the words that, ending the line before, would let the shell act on the failure of the
// line after it.
var joins = []string{`\`, "&&", "||", "|", "if", "while", "until", "!"}

// storeStepFindings answers what a shard leg's file-store lines break of their rule: each runs
// one-collection.sh whole, as a statement of its own of a script under `set -e`, so a failed
// prepare or check ends it, and the suite runs the wait and the check each under a timeout, so a
// store that stops answering ends the leg by that line and not by the target's timeout. suite is
// the shard suite, wait the wait script it runs and script one-collection.sh. It reads lines, not
// shell: a line test is all these few lines need.
func storeStepFindings(suite, wait, script string) []string {
	var findings []string
	suiteLines := strings.Split(suite, "\n")
	firstStatement := ""
	for _, line := range suiteLines[1:] {
		if code := strings.TrimSpace(line); code != "" && !strings.HasPrefix(code, "#") {
			firstStatement = code
			break
		}
	}
	if firstStatement != "set -euo pipefail" {
		findings = append(findings, fmt.Sprintf("%s: the first statement is %q, not set -euo pipefail", suitePath, firstStatement))
	}
	for _, want := range []struct{ marker, line string }{
		{"dispatch-browser-wait-for-store.sh", suiteWaitLine},
		{"one-collection.sh check", suiteCheckLine},
	} {
		found := 0
		previous := ""
		for i, line := range suiteLines {
			code := strings.TrimSpace(line)
			if code == "" || strings.HasPrefix(code, "#") {
				continue
			}
			if strings.Contains(code, want.marker) {
				found++
				switch {
				case !strings.Contains(code, "timeout "):
					findings = append(findings, fmt.Sprintf("%s:%d runs %q with no timeout, so a store that stops answering holds the leg to its target's timeout", suitePath, i+1, code))
				case code != want.line:
					findings = append(findings, fmt.Sprintf("%s:%d runs %q, not %q", suitePath, i+1, code, want.line))
				}
				for _, join := range joins {
					if previous == join || strings.HasSuffix(previous, " "+join) {
						findings = append(findings, fmt.Sprintf("%s:%d: the line before ends in %q, so the shell acts on the failure of %q", suitePath, i+1, join, code))
					}
				}
			}
			previous = code
		}
		if found != 1 {
			findings = append(findings, fmt.Sprintf("%s runs %s on %d lines, not one", suitePath, want.marker, found))
		}
	}
	for _, file := range []struct{ name, text string }{{waitScriptPath, wait}, {"one-collection.sh", script}} {
		lines := strings.Split(file.text, "\n")
		if lines[0] != "#!/bin/sh" {
			findings = append(findings, fmt.Sprintf("%s: the first line is %q, not #!/bin/sh", file.name, lines[0]))
		}
		first := true
		for _, line := range lines[1:] {
			code := strings.TrimSpace(line)
			if code == "" || strings.HasPrefix(code, "#") {
				continue
			}
			if first && code != "set -eu" {
				findings = append(findings, fmt.Sprintf("%s: the first statement is %q, not set -eu", file.name, code))
			}
			if !first && (code == "set" || strings.HasPrefix(code, "set ")) {
				findings = append(findings, fmt.Sprintf("%s: %q after set -eu, which may turn off the exit on a failed command", file.name, code))
			}
			first = false
		}
	}
	at := map[string][]int{}
	previous := ""
	for i, line := range strings.Split(wait, "\n") {
		code := strings.TrimSpace(line)
		if code == "" || strings.HasPrefix(code, "#") {
			continue
		}
		if strings.Contains(code, "one-collection.sh") {
			if line != prepareLine && line != checkLine {
				findings = append(findings, fmt.Sprintf("%s:%d runs one-collection.sh other than as the prepare or check line alone: %q", waitScriptPath, i+1, line))
			}
			for _, join := range joins {
				if previous == join || strings.HasSuffix(previous, " "+join) {
					findings = append(findings, fmt.Sprintf("%s:%d: the line before ends in %q, so the shell acts on the failure of %q", waitScriptPath, i+1, join, line))
				}
			}
			at[line] = append(at[line], i)
		}
		previous = code
	}
	for _, line := range []string{prepareLine, checkLine} {
		if len(at[line]) != 1 {
			findings = append(findings, fmt.Sprintf("%s holds %q %d times, not once", waitScriptPath, line, len(at[line])))
		}
	}
	if len(at[prepareLine]) == 1 && len(at[checkLine]) == 1 && at[prepareLine][0] > at[checkLine][0] {
		findings = append(findings, fmt.Sprintf("%s runs check before prepare", waitScriptPath))
	}
	ports := portWait.FindAllStringSubmatch(wait, -1)
	if want := fmt.Sprint(int(portDeadline.Seconds())); len(ports) != 1 || ports[0][1] != want {
		findings = append(findings, fmt.Sprintf("%s: the S3 port's wait (%v) does not end once, at portDeadline's %s s", waitScriptPath, ports, want))
	}
	return findings
}

// A shard leg's file-store lines run one-collection.sh whole under bounds a reader sees, and each
// fault this test names, planted, gives a finding.
func TestTheStoreStepsRunTheRuleWholeUnderTheirBounds(t *testing.T) {
	read := func(path string) string {
		text, err := os.ReadFile("../../../../" + path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		return string(text)
	}
	suite, wait := read(suitePath), read(waitScriptPath)
	if findings := storeStepFindings(suite, wait, oneCollection); len(findings) > 0 {
		t.Fatalf("the file-store lines break their rule:\n%s", strings.Join(findings, "\n"))
	}
	for _, plant := range []struct{ name, file, old, replacement, want string }{
		{"prepare run in the background", "wait", prepareLine + "\n", prepareLine + " &\n", "other than as the prepare or check line alone"},
		{"prepare's failure taken by ||", "wait", prepareLine + "\n", prepareLine + " || true\n", "other than as the prepare or check line alone"},
		{"check in an if's condition", "wait", checkLine + "\n", "if " + checkLine + "; then :; fi\n", "other than as the prepare or check line alone"},
		{"prepare on the line after an &&", "wait", prepareLine + "\n", "true &&\n" + prepareLine + "\n", `the line before ends in "&&"`},
		{"a second prepare line", "wait", prepareLine + "\n", prepareLine + "\n" + prepareLine + "\n", "2 times, not once"},
		{"the suite's wait without a timeout", "suite", "timeout 180 ", "", "with no timeout"},
		{"the suite's check without a timeout", "suite", "timeout 120 ", "", "with no timeout"},
		{"the suite's check's failure taken by ||", "suite", suiteCheckLine + "\n", suiteCheckLine + " || true\n", "|| true"},
		{"the suite's wait on the line after an &&", "suite", suiteWaitLine + "\n", "true &&\n" + suiteWaitLine + "\n", `the line before ends in "&&"`},
		{"the suite without set -euo pipefail", "suite", "set -euo pipefail\n", "set -uo pipefail\n", "not set -euo pipefail"},
		{"set +e after set -eu in the wait script", "wait", "set -eu\n", "set -eu\nset +e\n", "after set -eu"},
		{"set +u after set -eu in one-collection.sh", "script", "set -eu\n", "set -eu\nset +u\n", "after set -eu"},
		{"a port wait of 90 s", "wait", "$(date +%s) + 120 ))", "$(date +%s) + 90 ))", "portDeadline's 120 s"},
	} {
		texts := map[string]string{"suite": suite, "wait": wait, "script": oneCollection}
		texts[plant.file] = replaceOnce(t, plant.file, texts[plant.file], plant.old, plant.replacement)
		findings := storeStepFindings(texts["suite"], texts["wait"], texts["script"])
		if !strings.Contains(strings.Join(findings, "\n"), plant.want) {
			t.Errorf("planted %s: findings %q, want one holding %q", plant.name, findings, plant.want)
		}
		t.Logf("planted %s: %d findings: %s", plant.name, len(findings), strings.Join(findings, " | "))
	}
}
