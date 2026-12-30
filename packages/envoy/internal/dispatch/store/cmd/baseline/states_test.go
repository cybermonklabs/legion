package main

import (
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/cmd/coldmigration/calibration"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const (
	nextOther = "20261209000000_baseline.up.sql"
	nextNewer = "20261211000000_baseline.up.sql"
)

var covered = crafted{nextA: "select 1;\n", nextB: "select 2;\n"}

type baselinedCheckout struct {
	*cutCheckout
	others *scratchRepo
}

func newBaselinedCheckout(t *testing.T) *baselinedCheckout {
	t.Helper()
	repo := newScratchRepo(t)
	c := &baselinedCheckout{cutCheckout: &cutCheckout{scratchRepo: repo}}
	repo.commit(covered)
	c.set = covered.with(crafted{nextOlder: c.baseline()})
	repo.hold(pinsPath, "{}\n")
	repo.hold(calibration.Path, string(recordOf(nextOlder, 1, 1_000_000).Text()))
	repo.hold(workflowPath, nextWorkflow)
	repo.hold(storeBuildPath, nextStoreBuild)
	repo.hold("bazel/postgres/extensions.bzl", "18.7\n")
	repo.setMain(repo.commit(c.set))
	c.others = repo.clone()
	return c
}

func (c *baselinedCheckout) baseline() string {
	return strings.ReplaceAll(baselineOver(c.t, covered, nextA, nextB), strings.Repeat("a", 40), c.git("rev-list", "--max-parents=0", "HEAD"))
}

func (c *baselinedCheckout) onBranch() {
	c.t.Helper()
	c.git("switch", "-q", "--create", "next-baseline")
}

func (c *baselinedCheckout) begin(name string) {
	c.t.Helper()
	c.hold(migrationsPath+"/"+name, c.baseline())
	c.hold(pinsPath, "{\"main\": \""+name+"\"}\n")
}

func (c *baselinedCheckout) calibrated(name string) {
	c.t.Helper()
	c.hold(calibration.Path, string(recordOf(name, 1, 500_000).Text()))
}

func (c *baselinedCheckout) committed() {
	c.t.Helper()
	c.git("add", "-A")
	c.git("commit", "-q", "-m", "the work so far")
}

func (c *baselinedCheckout) mainGets(more crafted) {
	c.t.Helper()
	c.set = c.set.with(more)
	c.others.setMain(c.others.commit(c.set))
}

func (c *baselinedCheckout) mainGetsBaseline(name string) {
	c.t.Helper()
	c.others.hold(pinsPath, "{\"main\": \""+name+"\", \"of\": \"another cut\"}\n")
	c.others.hold(calibration.Path, string(recordOf(name, 7, 600_000).Text()))
	c.mainGets(crafted{name: c.baseline()})
}

func (r *scratchRepo) runLines(text string, commands ...string) {
	r.t.Helper()
	for _, command := range commands {
		_, line, found := strings.Cut(text, "\n     "+command)
		if !found {
			r.t.Fatalf("the output prints no line that starts with %q", command)
		}
		line, _, _ = strings.Cut(line, "\n")
		shell := exec.Command("sh", "-ec", command+line)
		shell.Dir = r.dir
		shell.Env = append(os.Environ(), "TMPDIR="+r.t.TempDir(), "GIT_AUTHOR_NAME=ACME", "GIT_AUTHOR_EMAIL=ci@example.com", "GIT_COMMITTER_NAME=ACME", "GIT_COMMITTER_EMAIL=ci@example.com")
		if out, err := shell.CombinedOutput(); err != nil {
			r.t.Fatalf("the printed line %q: %v\n%s", command+line, err, out)
		}
	}
}

var stepNumber = regexp.MustCompile(`(?m)^\d+\. `)

func firstStepLeft(text string) string {
	for _, step := range stepNumber.Split(text, -1)[1:] {
		if !strings.HasPrefix(step, "This step is done") {
			return step
		}
	}
	return ""
}

func TestTheFirstStepFollowsFromWhatTheCheckoutAndMainHold(t *testing.T) {
	t.Parallel()
	const (
		noServer, noCheckout = "--database-url", "The checkout does not hold the migrations of main"
		noAnswer, secondCut  = "origin did not answer", "Main got another baseline"
		olderBranch          = "The checkout does not hold the newest baseline of main"
		commitCut, mergeMain = "Commit the new files", "Merge main"
		addEntry             = "Add a changelog entry"
		newer                = "20261203000000_newer.up.sql"
	)
	edited := func(name, text string) crafted {
		return crafted{name: "-- replaces: " + name + " sha256:" + pgmigrate.Checksum([]byte(covered[name])) + "\n" + text}
	}
	calibratedCut := func(c *baselinedCheckout) {
		c.onBranch()
		c.begin(nextName)
		c.calibrated(nextName)
		c.committed()
	}
	unreachable := func(c *baselinedCheckout) {
		c.git("remote", "set-url", "origin", "http://user:canary-word@127.0.0.1:1/none")
	}
	for _, row := range []struct {
		name      string
		state     func(c *baselinedCheckout)
		clone     []string
		args      []string
		code      int
		first     string
		says, not []string
		runs      []string
		then      string
	}{
		{
			name:  "the checkout is at the tip of main",
			state: func(*baselinedCheckout) {},
			code:  exitNoAnswer, first: noServer,
			says: []string{"The newest baseline of main is " + nextOlder + ". It covers 2 files. This list begins a new cut", "2. --recorded"},
		},
		{
			name:  "main changed a migration, and the checkout is on its old main",
			state: func(c *baselinedCheckout) { c.mainGets(edited(nextA, "select -- a comment\n1;\n")) },
			code:  exitNoAnswer, first: noCheckout,
			says: []string{"The first is " + nextA, "2. --database-url", "3. --recorded"}, not: []string{"git merge"},
			runs: []string{"git switch --create"}, then: noServer,
		},
		{
			name: "main got a migration after the branch began",
			state: func(c *baselinedCheckout) {
				c.onBranch()
				c.hold(choicesPath, "package main\n")
				c.committed()
				c.mainGets(crafted{newer: "select 3;\n"})
			},
			code: exitNoAnswer, first: noCheckout, not: []string{"git switch"},
			runs: []string{"git merge"}, then: noServer,
		},
		{
			name: "the cut is on main",
			state: func(c *baselinedCheckout) {
				calibratedCut(c)
				c.mainGetsBaseline(nextName)
				c.git("checkout", "-q", "main")
				c.git("pull", "-q", "origin", "main")
			},
			code: exitNoAnswer, first: noServer,
			says: []string{"The newest baseline of main is " + nextName, "This list begins a new cut", "that cut is on main"},
		},
		{
			name: "a cut has begun on a branch with a later migration of its own, and main got a migration",
			state: func(c *baselinedCheckout) {
				c.onBranch()
				c.hold(migrationsPath+"/20261212000000_own.up.sql", "select 5;\n")
				c.begin(nextName)
				c.mainGets(crafted{newer: "select 3;\n"})
			},
			args:  []string{"--database-url", "postgres://127.0.0.1:1/none"},
			first: commitCut, says: []string{"this step does not use --database-url or --recorded"}, not: []string{"--recorded <name>", "initdb"},
		},
		{
			name: "a shallow clone of the branch of a calibrated cut, and main changed what the cut covers",
			state: func(c *baselinedCheckout) {
				calibratedCut(c)
				c.git("push", "-q", "origin", "next-baseline")
				c.mainGets(edited(nextA, "select 3;\n").with(edited(nextB, "select /* a comment */ 2;\n")))
			},
			clone: []string{"--depth", "1", "--single-branch", "--branch", "next-baseline"},
			args:  []string{"--recorded", "production=/none"},
			first: mergeMain, says: []string{"this step does not use --database-url or --recorded", migrationsPath + "/" + nextA, "only comments in 1 other files", "The calibration stays valid", "each decision", "gh pr edit", "your decision on each file that step 2 names"},
			not:  []string{nextB, "has no change to a statement", "git fetch"},
			runs: []string{"git merge"}, then: addEntry,
		},
		{
			name: "a calibrated cut, and main changed the machine class and nothing that the cut covers",
			state: func(c *baselinedCheckout) {
				calibratedCut(c)
				c.others.hold(workflowPath, strings.Replace(nextWorkflow, nextRunner, "faster-runner", 1))
				c.mainGets(crafted{newer: "select 3;\n"})
			},
			first: mergeMain, says: []string{"main has no change to a statement", "     " + workflowPath, "--calibrate"},
			not:  []string{"this step does not use", "The calibration stays valid", "bazel/postgres/extensions.bzl", "gh pr edit", "your decision"},
			runs: []string{"git merge"}, then: addEntry,
		},
		{
			name: "a calibrated cut that merged the change of the machine class",
			state: func(c *baselinedCheckout) {
				calibratedCut(c)
				c.others.hold(workflowPath, strings.Replace(nextWorkflow, nextRunner, "faster-runner", 1))
				c.mainGets(crafted{newer: "select 4;\n"})
				c.git("pull", "-q", "--no-rebase", "origin", "main")
			},
			first: addEntry, says: []string{"     " + workflowPath, "--calibrate"}, not: []string{"git merge"},
		},
		{
			name: "a cut that no commit holds, and main got a newer baseline",
			state: func(c *baselinedCheckout) {
				c.onBranch()
				c.begin(nextName)
				c.mainGetsBaseline(nextNewer)
			},
			code: exitNoAnswer, first: secondCut, says: []string{nextName, nextNewer}, not: []string{"2. ", "--recorded <name>"},
			runs: []string{"rm " + migrationsPath, "git checkout "}, then: noCheckout,
		},
		{
			name: "a calibrated cut in a commit, and main got a baseline with a lower number",
			state: func(c *baselinedCheckout) {
				calibratedCut(c)
				c.mainGetsBaseline(nextOther)
			},
			code: exitNoAnswer, first: secondCut, says: []string{nextName, nextOther},
			runs: []string{"rm " + migrationsPath, "git checkout ", "git commit "}, then: noCheckout,
		},
		{
			name: "a cut that somebody merged with a newer baseline of main",
			state: func(c *baselinedCheckout) {
				calibratedCut(c)
				c.mainGetsBaseline(nextNewer)
				c.git("pull", "-q", "--no-rebase", "--strategy-option", "theirs", "origin", "main")
			},
			code: exitNoAnswer, first: secondCut, says: []string{nextName, nextNewer},
			runs: []string{"rm " + migrationsPath, "git checkout ", "git commit "}, then: noServer,
		},
		{
			name: "a calibration alone on a branch that began before the newest baseline of main",
			state: func(c *baselinedCheckout) {
				c.onBranch()
				c.mainGetsBaseline(nextNewer)
			},
			args: []string{"--calibrate"},
			code: exitNoAnswer, first: olderBranch, says: []string{nextOlder, nextNewer, calibration.CutCommand + " --calibrate"}, not: []string{"2. "},
			runs: []string{"git merge"}, then: "Commit the change that needs the calibration",
		},
		{
			name:  "origin does not answer a new cut",
			state: unreachable,
			code:  exitNoAnswer, first: noAnswer,
			says: []string{"git fetch origin +main:refs/remotes/origin/main '+refs/tags/legion-envoy-v*:refs/tags/legion-envoy-v*'", "do only this step", "2. --database-url", "3. --recorded"},
			not:  []string{"canary-word", "127.0.0.1:1/", "begins a new cut"},
		},
		{
			name: "origin does not answer a calibration alone in a shallow clone",
			state: func(c *baselinedCheckout) {
				unreachable(c)
			},
			clone: []string{"--depth", "1"},
			args:  []string{"--calibrate"},
			code:  exitNoAnswer, first: noAnswer, says: []string{"git fetch --unshallow origin"}, not: []string{"2. ", "canary-word"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			c := newBaselinedCheckout(t)
			row.state(c)
			if row.clone != nil {
				url := c.git("remote", "get-url", "origin")
				c.scratchRepo = c.clone(row.clone...)
				c.git("remote", "set-url", "origin", url)
			}
			before := strings.Join(c.changes(), "\n")
			code, stdout, stderr := c.run(row.args...)
			text := stdout + stderr
			if code != row.code {
				t.Errorf("the run exited %d; want %d", code, row.code)
			}
			if first := firstStepLeft(text); !strings.HasPrefix(first, row.first) {
				t.Errorf("the first step is %q; want %q", first, row.first)
			}
			requireWords(t, text, row.says...)
			requireNoWords(t, text, row.not...)
			if row.first != noAnswer {
				requireWords(t, stdout, "cut: main is at "+c.others.git("rev-parse", "main"))
			}
			if after := strings.Join(c.changes(), "\n"); after != before {
				t.Errorf("the run changed the checkout from %q to %q", before, after)
			}
			if row.runs == nil {
				return
			}
			c.runLines(text, row.runs...)
			_, stdout, stderr = c.run(row.args...)
			if first := firstStepLeft(stdout + stderr); !strings.HasPrefix(first, row.then) {
				t.Errorf("after the printed lines, the first step is %q; want %q", first, row.then)
			}
		})
	}
}
