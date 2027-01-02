package main

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/lastseqfault/asks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/lastseqfault/window"
	"github.com/cybermonklabs/legion/packages/envoy/natsversion"
)

const (
	wrapperPath     = "packages/envoy/scripts/lastseqfault-without-fix.sh"
	forcedOrderPath = "packages/envoy/scripts/forced-order.sh"

	trial = "TestLastSeqFaultTheCase/transient/envoy"
	other = "TestLastSeqFaultTheOtherCase/transient/envoy"

	user = 1000
)

func put(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o755); err != nil {
		t.Fatal(err)
	}
}

func openWindow() window.Records {
	return window.Records{Asks: map[string]asks.Ask{asks.ReleasePage("2.15.5"): {
		Answer: asks.AnswerMinimum, Kinds: []string{"two_holders", "skipped", "lost"}, Build: natsversion.HubBuild{Version: "2.15.5"}, Line: "2.15", FirstFixed: "2.15.5",
	}}}
}

type plant struct {
	root, runfiles, build, listing string
	records                        window.Records
	euid                           int
}

func planted(t *testing.T, records window.Records) plant {
	t.Helper()
	p := plant{root: t.TempDir(), runfiles: t.TempDir(), build: t.TempDir(), records: records, euid: user}
	files := map[string]string{
		"go.work":                      "go 1.27.3\n\nuse ./packages/envoy\n",
		"packages/envoy/go.mod":        "module github.com/sjawhar/envoy\n\ngo 1.27.3\n\nrequire github.com/nats-io/nats-server/v2 v2.15.5\n",
		window.CutRecords + "/9e6ca93": "member: no\nbase: no\n",
		"packages/envoy/internal/lastseqfault/cuts/cuts.go":            "package cuts\n",
		"packages/envoy/internal/lastseqfault/window/window.go":        "package window\n",
		"packages/envoy/internal/lastseqfault/window/cmd/plan/main.go": "package main\n",
	}
	for _, path := range []string{
		"packages/envoy/internal/lastseqfault/asks/asks.go",
		"packages/envoy/natsversion/hubbuild.go",
		"packages/envoy/natsversion/natsversion.go",
		window.Declaration,
		forcedOrderPath,
		"packages/envoy/scripts/hooked_binaries.bzl",
		"packages/envoy/scripts/hooked-binaries.sh",
		wrapperPath,
	} {
		files[path] = path + "\n"
	}
	for path, text := range files {
		put(t, filepath.Join(p.root, filepath.FromSlash(path)), text)
		put(t, filepath.Join(p.runfiles, filepath.FromSlash(path)), text)
	}
	head, err := window.ReadHead(p.root, nil)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := head.Plan(records)
	if err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(p.build, "plan"), plan.String())
	if plan.Window {
		put(t, filepath.Join(p.build, "manifest"), "lastseqfault.test\tx\tinternal/lastseqfault\n")
		put(t, filepath.Join(p.build, "build"), "without-fix\n")
		put(t, filepath.Join(p.build, "nats-version"), "v2.15.4\n")
		put(t, filepath.Join(p.build, "module-sum"), "h1:c3Vt\n")
		put(t, filepath.Join(p.build, "source-digest"), strings.Repeat("a", 64)+"\n")
	}
	p.listing = filepath.Join(t.TempDir(), "listing")
	put(t, p.listing, "go.work\npackages/envoy/go.mod\n")
	return p
}

func (p plant) call(tests string, trials ...string) (int, string) {
	var stdout, stderr bytes.Buffer
	code := run(append([]string{"-root", p.root, "-runfiles", p.runfiles, "-build", p.build, "-listing", p.listing, "-wrapper", wrapperPath, "-package", "./internal/lastseqfault/", "-tests", tests}, trials...), p.records, p.euid, &stdout, &stderr)
	return code, stderr.String()
}

func line(test string) string {
	return `{"test":"` + test + `","build":"without-fix","nats_version":"v2.15.4","module_sum":"h1:c3Vt","source_digest":"` + strings.Repeat("a", 64) + `","harm":false}` + "\n"
}

// Inside the window, a target runs the wrapper as its child and judges what that run left: go
// test's pass of each case it runs or counts and, for a trial target, its report. Each row runs
// this repository's lastseqfault-without-fix.sh over a stand-in forced-order.sh, which writes the
// report and the verdicts that the hooked build's tests would. The wrapper's plants exit 0 with no
// run behind them or over a failed one, so only what the run left tells that no trial passed.
func TestATargetOfBuildTwoRunsItsWrapperAndJudgesWhatItLeft(t *testing.T) {
	wrapper, err := os.ReadFile(filepath.Join("../../../../../../..", wrapperPath))
	if err != nil {
		t.Fatal(err)
	}
	early := strings.Replace(string(wrapper), "\n", "\nexit 0\n", 1)
	hiding := strings.TrimSuffix(string(wrapper), "\n") + " || true\n"
	const report, passes = "\ncat \"$STAND_IN\" >>\"$TEST_UNDECLARED_OUTPUTS_DIR/lastseqfault-report.jsonl\"\n", "\ncat \"$STAND_IN\"\n"
	const reports = report + "echo '--- PASS: TestLastSeqFaultTheCase (0.00s)'\n"
	for _, row := range []struct {
		name, wrapper, forcedOrder string
		census                     bool
		leaves, earlier            string
		fails                      string
	}{
		{"a trial target whose trial ran", string(wrapper), reports, false, line(trial), "", ""},
		{"a trial target run again, over the report of its earlier run", string(wrapper), reports, false, line(trial), line(trial), ""},
		{"a census target whose cases each passed", string(wrapper), passes, true, "--- PASS: TestLastSeqFaultTheCase (0.00s)\n--- PASS: TestLastSeqFaultTheOtherCase (0.00s)\n", "", ""},

		{"the no-trial wrapper plant: a wrapper that returns before the build, in a trial's target", early, reports, false, line(trial), "", "no trial ran"},
		{"the no-trial wrapper plant in the census target: a wrapper that returns before the build", early, passes, true, "--- PASS: TestLastSeqFaultTheCase (0.00s)\n--- PASS: TestLastSeqFaultTheOtherCase (0.00s)\n", "", "TestLastSeqFaultTheCase did not pass"},
		{"a wrapper that returns before the build, over the report of an earlier run", early, reports, false, line(trial), line(trial), "no trial ran"},
		{"a forced-order.sh that returns before its trial", string(wrapper), "\nexit 0\n", false, line(trial), "", "no trial ran"},
		{"a forced-order.sh that returns before the census", string(wrapper), "\nexit 0\n", true, "", "", "TestLastSeqFaultTheOtherCase did not pass"},
		{"a census that skips a case", string(wrapper), passes, true, "--- PASS: TestLastSeqFaultTheCase (0.00s)\n--- SKIP: TestLastSeqFaultTheOtherCase (0.00s)\n", "", "TestLastSeqFaultTheOtherCase did not pass"},
		{"a wrapper that runs another trial", string(wrapper), reports, false, line(other), "", "the report holds " + other},
		{"a run that fails after its trial's line", string(wrapper), reports + "exit 7\n", false, line(trial), "", "exit status 7"},
		{"a wrapper that hides its failed trial", hiding, report + "echo '--- FAIL: TestLastSeqFaultTheCase (0.00s)'\nexit 1\n", false, line(trial), "", "TestLastSeqFaultTheCase did not pass"},
	} {
		t.Run(row.name, func(t *testing.T) {
			p := planted(t, openWindow())
			outputs, standIn, arguments := t.TempDir(), filepath.Join(t.TempDir(), "stand-in"), filepath.Join(t.TempDir(), "arguments")
			put(t, filepath.Join(p.root, wrapperPath), row.wrapper)
			put(t, filepath.Join(p.root, forcedOrderPath), "#!/usr/bin/env bash\nset -euo pipefail\nprintf '%s\\n' \"$@\" >\"$ARGUMENTS\""+row.forcedOrder)
			put(t, standIn, row.leaves)
			if row.earlier != "" {
				put(t, filepath.Join(outputs, "lastseqfault-report.jsonl"), row.earlier)
			}
			t.Chdir(p.root)
			for name, value := range map[string]string{"TEST_TIMEOUT": "60", "TEST_UNDECLARED_OUTPUTS_DIR": outputs, "STAND_IN": standIn, "ARGUMENTS": arguments, "LASTSEQFAULT_SLICES": ""} {
				t.Setenv(name, value)
			}
			tests, trials := trial, []string{trial}
			if row.census {
				tests, trials = "TestLastSeqFault", nil
				t.Setenv("LASTSEQFAULT_SLICES", trial+" "+other)
			}
			code, errs := p.call(tests, trials...)
			if row.fails != "" {
				if code != 1 || !strings.Contains(errs, row.fails) {
					t.Errorf("the target answered %d, %q; want 1 naming %q", code, errs, row.fails)
				}
				return
			}
			if code != 0 {
				t.Errorf("the target answered %d, %q; want 0", code, errs)
			}
			got, err := os.ReadFile(arguments)
			if want := "-C\npackages/envoy\n-binaries\n" + p.build + "\n-tests\n" + tests + "\n-timeout\n60s\n./internal/lastseqfault/\n"; err != nil || string(got) != want {
				t.Errorf("forced-order.sh ran with the arguments %q, %v; want %q", got, err, want)
			}
		})
	}
}

// A target refuses root, and reads the head's own files before it runs anything: outside the
// window it passes and runs no wrapper, and it fails, with no wrapper run, where its runfiles lack
// an input of build (2) or its build directory holds another plan than the head's.
func TestATargetOfBuildTwoReadsTheHeadBeforeItsWrapper(t *testing.T) {
	t.Setenv("LASTSEQFAULT_SLICES", "")
	minimum := openWindow()
	minimum.Hub.Minimum = "2.15.5"
	for _, row := range []struct {
		name    string
		records window.Records
		change  func(t *testing.T, p *plant)
		code    int
		says    string
	}{
		{"a head outside the window", minimum, func(*testing.T, *plant) {}, 0, "outside the two-build window"},
		{"root, at a head outside the window", minimum, func(_ *testing.T, p *plant) { p.euid = 0 }, 1, "refuses root"},
		{"root, at a head inside the window", openWindow(), func(_ *testing.T, p *plant) { p.euid = 0 }, 1, "refuses root"},
		{"runfiles that lack forced-order.sh", openWindow(), func(t *testing.T, p *plant) {
			if err := os.Remove(filepath.Join(p.runfiles, forcedOrderPath)); err != nil {
				t.Fatal(err)
			}
		}, 1, forcedOrderPath},
		{"a build directory whose plan is closed, at a head whose files open the window", openWindow(), func(t *testing.T, p *plant) {
			put(t, filepath.Join(p.build, "plan"), "window: closed\n")
		}, 1, "another plan"},
		{"a build directory that records no module sum", openWindow(), func(t *testing.T, p *plant) {
			put(t, filepath.Join(p.build, "module-sum"), "")
		}, 1, "module sum"},
	} {
		t.Run(row.name, func(t *testing.T) {
			p := planted(t, row.records)
			ran := filepath.Join(t.TempDir(), "ran")
			put(t, filepath.Join(p.root, wrapperPath), "#!/usr/bin/env bash\ntouch '"+ran+"'\n")
			row.change(t, &p)
			t.Chdir(p.root)
			if code, errs := p.call(trial, trial); code != row.code || !strings.Contains(errs, row.says) {
				t.Errorf("the target answered %d, %q; want %d naming %q", code, errs, row.code, row.says)
			}
			if _, err := os.Stat(ran); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("the wrapper ran (%v)", err)
			}
		})
	}
}

// A target names the trials it selects, or counts those that LASTSEQFAULT_SLICES names, and not
// both: with the variable set, the harness runs no trial.
func TestSecondBuildRefusesACallThatIsNoTarget(t *testing.T) {
	required := []string{"-build", "b", "-listing", "l", "-wrapper", "w", "-package", "p", "-tests", "TestLastSeqFault"}
	for _, row := range []struct {
		name, slices string
		args         []string
	}{
		{"no argument", "", nil},
		{"no wrapper", "", []string{"-build", "b", "-listing", "l", "-package", "p", "-tests", trial, trial}},
		{"an unknown flag", "", append([]string{"-report", "r"}, append(required, trial)...)},
		{"neither a trial nor a trial to count", "", required},
		{"a trial and trials to count", trial, append(required[:len(required):len(required)], trial)},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Setenv("LASTSEQFAULT_SLICES", row.slices)
			var stdout, stderr bytes.Buffer
			if code := run(row.args, window.Records{}, user, &stdout, &stderr); code != 2 || !strings.Contains(stderr.String(), "usage: secondbuild") {
				t.Errorf("%q answered %d, %q; want the usage error 2", row.args, code, stderr.String())
			}
		})
	}
}
