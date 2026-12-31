package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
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

const nextReads = "production: the list of the deployment, read at 2026-12-10T00:00:00Z"

func (r *scratchRepo) runLines(text string, commands ...string) (printed string) {
	r.t.Helper()
	tmp := r.t.TempDir()
	for name, text := range map[string]string{"next-baseline-rows/reads.txt": nextReads, "next-baseline-server/data/PG_VERSION": "18\n"} {
		file := filepath.Join(tmp, filepath.FromSlash(name))
		if err := errors.Join(os.MkdirAll(filepath.Dir(file), 0o755), os.WriteFile(file, []byte(text), 0o644)); err != nil {
			r.t.Fatal(err)
		}
	}
	for _, command := range commands {
		command, fails := strings.CutPrefix(command, "!")
		_, after, found := strings.Cut(text, "\n     "+command)
		if !found {
			r.t.Fatalf("the output prints no line that starts with %q", command)
		}
		lines := command
		for line := range strings.Lines(after) {
			if lines += line; !strings.HasSuffix(line, "&&\n") {
				break
			}
		}
		shell := exec.Command("sh", "-ec", lines)
		shell.Dir = r.dir
		shell.Env = append(os.Environ(), "TMPDIR="+tmp, "GIT_AUTHOR_NAME=ACME", "GIT_AUTHOR_EMAIL=ci@example.com", "GIT_COMMITTER_NAME=ACME", "GIT_COMMITTER_EMAIL=ci@example.com")
		out, err := shell.CombinedOutput()
		if (err != nil) != fails {
			r.t.Fatalf("the printed lines %q ended with %v\n%s", lines, err, out)
		}
		printed = string(out)
	}
	return printed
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
		pushScratch          = "Push a scratch branch"
		ownPullRequest       = "A cut has a branch and a pull request of its own"
		changedText          = "The checkout holds the tip of main, but not the text of main in these migrations"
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
			name: "main changed a migration, and the checkout is on its old main beside the branch of an earlier cut",
			state: func(c *baselinedCheckout) {
				c.git("branch", "next-baseline")
				c.mainGets(edited(nextA, "select -- a comment\n1;\n"))
			},
			code: exitNoAnswer, first: noCheckout,
			says: []string{"The first is " + nextA, "2. --database-url", "3. --recorded"},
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
			code: exitNoAnswer, first: noCheckout,
			runs: []string{"git merge"}, then: noServer,
		},
		{
			name: "a branch with other work that holds the tip of main",
			state: func(c *baselinedCheckout) {
				c.onBranch()
				c.hold(choicesPath, "package main\n")
				c.committed()
			},
			code: exitNoAnswer, first: noServer, says: []string{ownPullRequest},
			runs: []string{"git switch --create"}, then: noServer,
		},
		{
			name: "a branch that holds the tip of main and changed a migration of it",
			state: func(c *baselinedCheckout) {
				c.onBranch()
				c.hold(migrationsPath+"/"+nextA, edited(nextA, "select 5;\n")[nextA])
				c.committed()
				c.hold(migrationsPath+"/"+nextB, edited(nextB, "select 6;\n")[nextB])
			},
			code: exitNoAnswer, first: changedText, says: []string{migrationsPath + "/" + nextA, migrationsPath + "/" + nextB, ownPullRequest}, not: []string{"git merge"},
			runs: []string{"git checkout ", "git commit "}, then: noServer,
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
			runs: []string{"git add ", "reads="}, then: pushScratch,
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
			first: mergeMain, says: []string{"this step does not use --database-url or --recorded", migrationsPath + "/" + nextA, "only comments in 1 other files", "The calibration stays valid", "gh pr edit", "your decision on each file that step 2 names"},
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
			first: mergeMain, says: []string{"main has no change to a statement", "     " + workflowPath, "--calibrate", "gh pr edit"},
			not:  []string{"this step does not use", "The calibration stays valid", "bazel/postgres/extensions.bzl", "your decision"},
			runs: []string{"git merge"}, then: addEntry,
		},
		{
			name: "a calibrated cut, and main calibrated its older baseline again",
			state: func(c *baselinedCheckout) {
				calibratedCut(c)
				c.others.hold(calibration.Path, string(recordOf(nextOlder, 5, 900_000).Text()))
				c.mainGets(crafted{newer: "select 3;\n"})
			},
			first: mergeMain,
			runs:  []string{"!git merge", "git checkout --ours"}, then: addEntry,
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
			runs: []string{"git rm ", "rm -f ", "git checkout "}, then: noCheckout,
		},
		{
			name: "a cut that is staged, and main got a newer baseline",
			state: func(c *baselinedCheckout) {
				c.onBranch()
				c.begin(nextName)
				c.git("add", "-A")
				c.mainGetsBaseline(nextNewer)
			},
			code: exitNoAnswer, first: secondCut,
			runs: []string{"git rm ", "rm -f ", "git checkout "}, then: noCheckout,
		},
		{
			name: "a calibrated cut in a commit, and main got a baseline with a lower number",
			state: func(c *baselinedCheckout) {
				calibratedCut(c)
				c.mainGetsBaseline(nextOther)
			},
			code: exitNoAnswer, first: secondCut, says: []string{nextName, nextOther},
			runs: []string{"git rm ", "rm -f ", "git checkout ", "git commit "}, then: noCheckout,
		},
		{
			name: "a cut that somebody merged with a newer baseline of main",
			state: func(c *baselinedCheckout) {
				calibratedCut(c)
				c.mainGetsBaseline(nextNewer)
				c.git("pull", "-q", "--no-rebase", "--strategy-option", "theirs", "origin", "main")
			},
			code: exitNoAnswer, first: secondCut, says: []string{nextName, nextNewer},
			runs: []string{"git rm ", "rm -f ", "git checkout ", "git commit "}, then: noServer,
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
			says: []string{"GIT_TERMINAL_PROMPT=0 git fetch origin +main:refs/remotes/origin/main '+refs/tags/legion-envoy-v*:refs/tags/legion-envoy-v*'", "do only this step", "2. --database-url", "3. --recorded"},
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
			if changes := c.changes(); slices.ContainsFunc(changes, func(change string) bool { return row.first == secondCut && strings.Contains(change, nextName) }) {
				t.Errorf("after the undo, git still names the baseline: %q", changes)
			}
			_, stdout, stderr = c.run(row.args...)
			if first := firstStepLeft(stdout + stderr); !strings.HasPrefix(first, row.then) {
				t.Errorf("after the printed lines, the first step is %q; want %q", first, row.then)
			}
		})
	}
}

func TestTheScratchBranchHoldsTheWorkflowAndIsOfOneCommit(t *testing.T) {
	t.Parallel()
	c := newBaselinedCheckout(t)
	c.onBranch()
	c.begin(nextName)
	c.hold(".github/workflows/ci.yaml", "name: CI\n")
	c.committed()
	_, stdout, _ := c.run()
	branch := "20261210000000_baseline-" + c.git("rev-parse", "--short=12", "HEAD") + "-cold-migration-calibration"
	hook := filepath.Join(c.dir, ".git", "hooks", "pre-commit")
	if err := errors.Join(os.MkdirAll(filepath.Dir(hook), 0o755), os.WriteFile(hook, []byte("#!/bin/sh\nexit 1\n"), 0o755)); err != nil {
		t.Fatal(err)
	}
	c.runLines(stdout, "!scratch=")
	if pushed := c.runLines(stdout, "git ls-remote"); pushed != "" {
		t.Errorf("a commit that failed left the branch %q on origin", pushed)
	}
	if err := os.Remove(hook); err != nil {
		t.Fatal(err)
	}
	c.runLines(stdout, "scratch=")
	if pushed := c.runLines(stdout, "git ls-remote"); !strings.Contains(pushed, "refs/heads/"+branch) {
		t.Errorf("the printed read finds %q on origin; want %s", pushed, branch)
	}
	c.git("fetch", "-q", "origin", branch)
	if workflow := c.git("show", "FETCH_HEAD:.github/workflows/cold-migration-calibration.yaml"); strings.TrimSpace(workflow) != strings.TrimSpace(nextWorkflow) {
		t.Errorf("the scratch branch holds the workflow %q", workflow)
	}

	c.hold(workflowPath, strings.Replace(nextWorkflow, nextRunner, "faster-runner", 1))
	c.committed()
	if pushed := c.runLines(stdout, "git ls-remote"); pushed != "" {
		t.Errorf("after another commit, the printed read finds the branch of the older one, %q", pushed)
	}
	c.runLines(stdout, "scratch=", "  git push origin --delete ")
	if left := c.git("ls-remote", "origin", "refs/heads/20261210000000_baseline-*"); left != "" {
		t.Errorf("the last line left the scratch branches %q", left)
	}
}
