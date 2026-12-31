package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/cmd/coldmigration/calibration"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/testexec"
)

const (
	nextOther = "20261209000000_baseline.up.sql"
	nextNewer = "20261211000000_baseline.up.sql"
	newer     = "20261203000000_newer.up.sql"
	own       = "20261212000000_own.up.sql"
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
	return c.baselineFrom(c.git("rev-list", "--max-parents=0", "HEAD"), covered)
}

func (c *baselinedCheckout) baselineFrom(source string, set crafted) string {
	text := baselineOver(c.t, set, slices.Collect(maps.Keys(set))...)
	return strings.NewReplacer(strings.Repeat("a", 40), source, strings.Repeat("b", 40), c.git("rev-list", "--max-parents=0", "HEAD")).Replace(text)
}

func (c *baselinedCheckout) rightPins() string {
	c.t.Helper()
	set, err := store.LoadMigrations(os.DirFS(filepath.Join(c.dir, filepath.FromSlash(migrationsPath))))
	if err != nil {
		c.t.Fatal(err)
	}
	pins, err := pinsText(context.Background(), c.dir, set)
	if err != nil {
		c.t.Fatal(err)
	}
	return string(pins)
}

func (c *baselinedCheckout) read(name string) string {
	c.t.Helper()
	text, err := os.ReadFile(filepath.Join(c.dir, filepath.FromSlash(name)))
	if err != nil {
		c.t.Fatal(err)
	}
	return string(text)
}

func (c *baselinedCheckout) lose(name string) {
	c.t.Helper()
	if err := os.Remove(filepath.Join(c.dir, filepath.FromSlash(name))); err != nil {
		c.t.Fatal(err)
	}
}

func (c *baselinedCheckout) onBranch() {
	c.t.Helper()
	c.git("switch", "-q", "--create", "next-baseline")
}

func (c *baselinedCheckout) begin(name string) {
	c.t.Helper()
	c.hold(migrationsPath+"/"+name, c.baseline())
	c.hold(pinsPath, c.rightPins())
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
	c.mainGets(crafted{name: c.baselineFrom(c.others.git("rev-parse", "HEAD"), covered)})
}

func (c *baselinedCheckout) merges(args ...string) {
	c.t.Helper()
	c.git("fetch", "-q", "origin", "main")
	merge := exec.Command("git", append([]string{"-c", "user.name=ACME", "-c", "user.email=ci@example.com", "merge", "--quiet"}, append(args, "FETCH_HEAD")...)...)
	merge.Dir = c.dir
	if out, err := merge.CombinedOutput(); err != nil && !strings.Contains(string(out), "CONFLICT") {
		c.t.Fatalf("git merge %q: %v\n%s", args, err, out)
	}
}

func (c *baselinedCheckout) inNewCheckout() *cutCheckout {
	c.t.Helper()
	trees := strings.Split(c.git("worktree", "list", "--porcelain"), "\n\n")
	dir, _, _ := strings.Cut(strings.TrimPrefix(trees[len(trees)-1], "worktree "), "\n")
	if len(trees) != 2 || filepath.Dir(dir) != filepath.Dir(c.dir) {
		c.t.Fatalf("the printed lines left the checkouts %q; want one more beside the first", trees)
	}
	return &cutCheckout{scratchRepo: &scratchRepo{t: c.t, dir: dir, origin: c.origin}}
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
		shell := exec.Command("sh", "-euc", lines)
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

func (c *baselinedCheckout) calibratedCut() {
	c.t.Helper()
	c.onBranch()
	c.begin(nextName)
	c.calibrated(nextName)
	c.committed()
}

func edited(name, text string) crafted {
	return crafted{name: "-- replaces: " + name + " sha256:" + pgmigrate.Checksum([]byte(covered[name])) + "\n" + text}
}

func TestTheFirstStepFollowsFromWhatTheCheckoutAndMainHold(t *testing.T) {
	t.Parallel()
	const (
		noServer, noCheckout = "--database-url", "The checkout does not hold the migrations of main"
		noAnswer             = "origin did not answer"
		lowerBaseline        = "Main got the baseline"
		olderBranch          = "The checkout does not hold the newest baseline of main"
		commitCut, mergeMain = "Commit the new files", "Merge main"
		addEntry             = "Add a changelog entry"
		pushScratch          = "Push a scratch branch"
		ownPullRequest       = "A cut has a branch and a pull request of its own"
		noMerge, noRebase    = "A merge is not complete in this checkout", "A rebase is not complete in this checkout"
	)
	rebasing := func(begin func(c *baselinedCheckout), backend string) func(c *baselinedCheckout) {
		return func(c *baselinedCheckout) {
			const file = storeDir + "/store.go"
			begin(c)
			c.git("switch", "-q", "--force-create", "a-branch")
			c.hold(file, "// of the branch\n")
			c.committed()
			c.others.hold(file, "// of main\n")
			c.mainGets(crafted{newer: "select 3;\n"})
			c.git("fetch", "-q", "origin", "main")
			rebase := exec.Command("git", "-c", "user.name=ACME", "-c", "user.email=ci@example.com", "rebase", "-q", backend, "FETCH_HEAD")
			rebase.Dir = c.dir
			if out, err := rebase.CombinedOutput(); err == nil {
				c.t.Fatalf("the rebase has no conflict\n%s", out)
			}
			c.hold(file, "// of both\n")
			c.git("add", file)
		}
	}
	unreachable := func(c *baselinedCheckout) {
		c.git("remote", "set-url", "origin", "http://user:canary-word@127.0.0.1:1/none")
	}
	for _, row := range []struct {
		name       string
		state      func(c *baselinedCheckout)
		clone      []string
		args       []string
		code       int
		first      string
		says, not  []string
		runs       []string
		again      []string
		then       string
		thenCode   int
		mergeFirst bool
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
			runs: []string{"git switch --create"}, then: noServer, thenCode: exitNoAnswer,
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
			runs: []string{"git merge"}, then: noServer, thenCode: exitNoAnswer,
		},
		{
			name: "a branch with other work that holds the tip of main",
			state: func(c *baselinedCheckout) {
				c.onBranch()
				c.hold(choicesPath, "package main\n")
				c.committed()
			},
			code: exitNoAnswer, first: noServer, says: []string{ownPullRequest},
			runs: []string{"git switch --create"}, then: noServer, thenCode: exitNoAnswer,
		},
		{
			name: "the cut is on main",
			state: func(c *baselinedCheckout) {
				c.calibratedCut()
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
				c.hold(migrationsPath+"/"+own, "select 5;\n")
				c.begin(nextName)
				c.mainGets(crafted{newer: "select 3;\n"})
			},
			args:  []string{"--database-url", "postgres://127.0.0.1:1/none"},
			first: commitCut, says: []string{"this step does not use --database-url or --recorded", "Until the checkout holds the calibration, coldmigration_test fails"}, not: []string{"--recorded <name>", "initdb"},
			runs: []string{"git add ", "reads="}, then: pushScratch,
		},
		{
			name: "a shallow clone of the branch of a calibrated cut, and main changed what the cut covers",
			state: func(c *baselinedCheckout) {
				c.calibratedCut()
				c.git("push", "-q", "origin", "next-baseline")
				c.mainGets(edited(nextA, "select 3;\n").with(edited(nextB, "select /* a comment */ 2;\n")))
			},
			clone: []string{"--depth", "1", "--single-branch", "--branch", "next-baseline"},
			args:  []string{"--recorded", "production=/none"},
			first: mergeMain, says: []string{"this step does not use --database-url or --recorded", migrationsPath + "/" + nextA, "only comments in 1 files", "The calibration stays valid", "gh pr edit", "your decision on each file that step 2 names"},
			not:  []string{nextB, "has no change to a statement", "git fetch"},
			runs: []string{"git merge"}, then: addEntry,
		},
		{
			name: "a calibrated cut, and main changed the machine class and nothing that the cut covers",
			state: func(c *baselinedCheckout) {
				c.calibratedCut()
				c.others.hold(workflowPath, strings.Replace(nextWorkflow, nextRunner, "faster-runner", 1))
				c.mainGets(crafted{newer: "select 3;\n"})
			},
			first: mergeMain, says: []string{"main has no change to a statement", "     " + workflowPath, "--calibrate", "gh pr edit", "in the calibration of main: 1000000"},
			not:  []string{"this step does not use", "The calibration stays valid", "bazel/postgres/extensions.bzl", "only comments in"},
			runs: []string{"git merge"}, then: addEntry,
		},
		{
			name: "a calibrated cut, and main changed each file that sets the machine or its PostgreSQL",
			state: func(c *baselinedCheckout) {
				c.calibratedCut()
				for _, name := range machinePaths {
					c.others.hold(name, "changed\n")
				}
				c.mainGets(nil)
			},
			first: mergeMain,
			says:  []string{workflowPath, "cmd/coldmigration/BUILD.bazel", "cmd/coldmigration/calibrate_test.go", "bazel/postgres/BUILD.bazel", "bazel/postgres/defs.bzl", "bazel/postgres/extensions.bzl", "bazel/postgres/pg_server.sh", "your decision on each file that step 2 names"},
			runs:  []string{"git merge"}, then: addEntry,
		},
		{
			name: "a calibrated cut, and main calibrated its older baseline again",
			state: func(c *baselinedCheckout) {
				c.calibratedCut()
				c.others.hold(calibration.Path, string(recordOf(nextOlder, 5, 900_000).Text()))
				c.mainGets(crafted{newer: "select 3;\n"})
			},
			first: mergeMain, not: []string{"your decision on each file"},
			runs: []string{"!git merge", "git checkout --ours", "git commit --no-edit"}, then: addEntry,
		},
		{
			name: "a calibrated cut, and the calibration of main cannot be read",
			state: func(c *baselinedCheckout) {
				c.calibratedCut()
				c.others.hold(calibration.Path, "{}\n")
				c.mainGets(nil)
			},
			first: mergeMain, not: []string{"The calibration of main is of", "the calibration of main: "},
			runs: []string{"!git merge", "git checkout --ours", "git commit --no-edit"}, then: addEntry,
		},
		{
			name: "a calibrated cut that merged the change of the machine class",
			state: func(c *baselinedCheckout) {
				c.calibratedCut()
				c.others.hold(workflowPath, strings.Replace(nextWorkflow, nextRunner, "faster-runner", 1))
				c.mainGets(crafted{newer: "select 4;\n"})
				c.git("pull", "-q", "--no-rebase", "origin", "main")
			},
			first: addEntry, says: []string{"     " + workflowPath, "--calibrate"}, not: []string{"     git merge "},
		},
		{
			name: "a cut that began after main changed the machine class, and no commit holds its calibration",
			state: func(c *baselinedCheckout) {
				c.others.hold(workflowPath, strings.Replace(nextWorkflow, nextRunner, "faster-runner", 1))
				c.mainGets(crafted{newer: "select 3;\n"})
				c.git("pull", "-q", "origin", "main")
				c.onBranch()
				c.begin(nextName)
				c.committed()
				c.calibrated(nextName)
			},
			first: "Commit the calibration", says: []string{"The calibration stays valid"}, not: []string{"     " + workflowPath},
		},
		{
			name: "a cut with no calibration, and main got a baseline with a lower number",
			state: func(c *baselinedCheckout) {
				c.onBranch()
				c.begin(nextName)
				c.git("add", "-A")
				c.git("commit", "-q", "-m", "the cut")
				c.mainGetsBaseline(nextOther)
			},
			code: exitNoAnswer, first: lowerBaseline, says: []string{nextOther, calibration.CutCommand + "\n"}, not: []string{"git worktree", "--recorded"},
			runs: []string{"!git merge"}, then: "", mergeFirst: true,
		},
		{
			name: "such a cut that no commit holds",
			state: func(c *baselinedCheckout) {
				c.onBranch()
				c.begin(nextName)
				c.mainGetsBaseline(nextOther)
			},
			code: exitNoAnswer, first: commitCut, says: []string{"2. " + lowerBaseline}, not: []string{"git switch"},
			runs: []string{"git add ", "reads=", "!git merge"}, then: "", mergeFirst: true,
		},
		{
			name: "such a cut that is on no branch",
			state: func(c *baselinedCheckout) {
				c.begin(nextName)
				c.mainGetsBaseline(nextOther)
			},
			code: exitNoAnswer, first: "The checkout is not on a branch", says: []string{"2. " + commitCut, "3. " + lowerBaseline},
			runs: []string{"git switch --create", "git add ", "reads=", "!git merge"}, then: "", mergeFirst: true,
		},
		{
			name: "such a cut with a calibration that no commit holds",
			state: func(c *baselinedCheckout) {
				c.onBranch()
				c.begin(nextName)
				c.committed()
				c.calibrated(nextName)
				c.mainGetsBaseline(nextOther)
			},
			code: exitNoAnswer, first: "Commit the pins of the baselines", says: []string{"2. " + lowerBaseline},
			runs: []string{"git add ", "git commit ", "!git merge"}, then: "", mergeFirst: true,
		},
		{
			name: "such a cut with an edit of the command that no commit holds",
			state: func(c *baselinedCheckout) {
				c.onBranch()
				c.begin(nextName)
				c.committed()
				c.hold(choicesPath, "package main\n")
				c.mainGetsBaseline(nextOther)
			},
			code: exitNoAnswer, first: "Commit the pins of the baselines", says: []string{"2. " + lowerBaseline},
			runs: []string{"git add ", "git commit ", "!git merge"}, then: "", mergeFirst: true,
		},
		{
			name: "such a cut with the pins in a commit and the baseline in none",
			state: func(c *baselinedCheckout) {
				c.onBranch()
				c.begin(nextName)
				c.git("add", pinsPath)
				c.git("commit", "-q", "-m", "the pins alone")
				c.mainGetsBaseline(nextOther)
			},
			code: exitNoAnswer, first: commitCut, says: []string{"2. " + lowerBaseline},
			runs: []string{"git add ", "reads=", "!git merge"}, then: "", mergeFirst: true,
		},
		{
			name: "a calibrated cut, records of a calibration, and main got a baseline with a lower number",
			state: func(c *baselinedCheckout) {
				c.calibratedCut()
				c.mainGetsBaseline(nextOther)
			},
			args: []string{"--calibration", "/none"},
			code: exitNoAnswer, first: lowerBaseline, says: []string{nextOther, "--calibration '/none'"}, not: []string{"git worktree"},
			runs: []string{"!git merge"}, again: []string{}, then: "", mergeFirst: true,
		},
		{
			name: "a calibration alone on a branch that began before the newest baseline of main",
			state: func(c *baselinedCheckout) {
				c.onBranch()
				c.mainGetsBaseline(nextNewer)
			},
			args: []string{"--calibration", "/none"},
			code: exitNoAnswer, first: olderBranch, says: []string{nextNewer, calibration.CutCommand + " --calibrate"}, not: []string{"2. ", "--calibration"},
			runs: []string{"git merge"}, again: []string{"--calibrate"}, then: "Commit the change that needs the calibration",
		},
		{
			name: "a merge of main that is not complete, and no migration of the branch",
			state: func(c *baselinedCheckout) {
				c.onBranch()
				c.hold(choicesPath, "package main\n")
				c.committed()
				c.mainGets(edited(nextA, "select 3;\n").with(crafted{newer: "select 3;\n"}))
				c.merges("--no-commit")
			},
			code: exitNoAnswer, first: noMerge, says: []string{"2. --database-url", "3. --recorded"}, not: []string{"     git merge ", "git switch"},
			runs: []string{"git -c core.editor=true merge"}, then: noServer, thenCode: exitNoAnswer,
		},
		{
			name: "such a merge, and main got one more migration after it began",
			state: func(c *baselinedCheckout) {
				c.onBranch()
				c.hold(choicesPath, "package main\n")
				c.committed()
				c.mainGets(crafted{newer: "select 3;\n"})
				c.merges("--no-commit")
				c.mainGets(crafted{newer: "select 4;\n"})
			},
			code: exitNoAnswer, first: noMerge, not: []string{"     git merge ", "git switch"},
			runs: []string{"git -c core.editor=true merge"}, then: noCheckout, thenCode: exitNoAnswer,
		},
		{
			name: "a calibration alone in the middle of a merge of main",
			state: func(c *baselinedCheckout) {
				c.onBranch()
				c.hold(choicesPath, "package main\n")
				c.committed()
				c.mainGetsBaseline(nextNewer)
				c.merges("--no-commit")
			},
			args: []string{"--calibrate"},
			code: exitNoAnswer, first: noMerge, says: []string{calibration.CutCommand + " --calibrate"}, not: []string{"2. ", "     git merge "},
			runs: []string{"git -c core.editor=true merge"}, then: "Commit the change that needs the calibration",
		},
		{
			name:  "a rebase that is not complete, and no migration of the branch",
			state: rebasing(func(*baselinedCheckout) {}, "--merge"),
			code:  exitNoAnswer, first: noRebase, says: []string{"2. --database-url", "3. --recorded"}, not: []string{"     git merge ", "git switch"},
			runs: []string{"git -c core.editor=true rebase"}, then: noServer, thenCode: exitNoAnswer,
		},
		{
			name:  "a rebase of a cut that is not complete",
			state: rebasing((*baselinedCheckout).calibratedCut, "--apply"),
			code:  exitNoAnswer, first: noRebase, not: []string{"2. ", "git switch", "does not hold the pins"},
			runs: []string{"git -c core.editor=true rebase"}, then: addEntry,
		},
		{
			name: "a rebase that stops in a merge, and a migration of the branch",
			state: func(c *baselinedCheckout) {
				const file = storeDir + "/store.go"
				c.git("switch", "-q", "--force-create", "a-side")
				c.hold(file, "// of the side\n")
				c.committed()
				c.git("switch", "-q", "--force-create", "a-branch", "main")
				c.hold(file, "// of the branch\n")
				c.hold(migrationsPath+"/"+own, "select 5;\n")
				c.committed()
				merge := exec.Command("git", "-c", "user.name=ACME", "-c", "user.email=ci@example.com", "merge", "-q", "--strategy-option=ours", "--no-edit", "a-side")
				merge.Dir = c.dir
				if out, err := merge.CombinedOutput(); err != nil {
					c.t.Fatalf("merge the side: %v\n%s", err, out)
				}
				c.mainGets(crafted{newer: "select 3;\n"})
				c.git("fetch", "-q", "origin", "main")
				rebase := exec.Command("git", "-c", "user.name=ACME", "-c", "user.email=ci@example.com", "rebase", "-q", "--rebase-merges", "FETCH_HEAD")
				rebase.Dir = c.dir
				if out, err := rebase.CombinedOutput(); err == nil {
					c.t.Fatalf("the rebase has no conflict\n%s", out)
				}
				if _, err := os.Stat(filepath.Join(c.dir, ".git", "MERGE_HEAD")); err != nil {
					c.t.Fatalf("the rebase does not stop in a merge: %v", err)
				}
				c.hold(file, "// of both\n")
				c.git("add", file)
			},
			code: exitNoAnswer, first: noRebase, not: []string{"2. ", "     git merge ", noMerge},
			runs: []string{"git -c core.editor=true rebase"}, then: "A cut starts from the migrations of main", thenCode: exitNoAnswer,
		},
		{
			name: "a cut has begun, and origin does not answer",
			state: func(c *baselinedCheckout) {
				c.onBranch()
				c.begin(nextName)
				unreachable(c)
			},
			code: exitNoAnswer, first: noAnswer, says: []string{"do only this step"},
		},
		{
			name:  "origin does not answer a new cut",
			state: unreachable,
			code:  exitNoAnswer, first: noAnswer,
			says: []string{"GIT_TERMINAL_PROMPT=0 git fetch origin +refs/heads/main:refs/remotes/origin/main '+refs/tags/legion-envoy-v*:refs/tags/legion-envoy-v*'", "do only this step", "2. --database-url", "3. --recorded"},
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
			if again := row.again; again != nil {
				row.args = again
			}
			code, stdout, stderr = c.run(row.args...)
			if code != row.thenCode {
				t.Errorf("after the printed lines, the run exited %d; want %d", code, row.thenCode)
			}
			if row.mergeFirst {
				requireWords(t, stdout, "A merge is not complete")
			}
			if first := firstStepLeft(stdout + stderr); !strings.HasPrefix(first, row.then) || row.then == "" && first != "" {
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
	if err := errors.Join(os.MkdirAll(filepath.Dir(hook), 0o755), testexec.WriteFile(hook, []byte("#!/bin/sh\nexit 1\n"), 0o755)); err != nil {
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

const (
	standInRunner = `#!/bin/sh
calls=$(($(cat "$STAND_IN/calls" 2>/dev/null || echo 0) + 1))
echo "$calls" > "$STAND_IN/calls"
while [ $# -gt 0 ]; do
	case $1 in
	--ref) ref=$2 ;;
	--bazel) label=$2 ;;
	--out) out=$2 ;;
	--test-arg)
		case $2 in
		-commit=*) commit=${2#-commit=} ;;
		-class=*) class=${2#-class=} ;;
		-job=*) job=${2#-job=} ;;
		esac ;;
	esac
	shift
done
[ "$calls" != 2 ] || exit 70
[ "$ref" = "$commit" ] || exit 64
kept=$STAND_IN/$calls/ordinary/testlogs/$(echo "${label#//}" | tr : /)/test.outputs
mkdir -p "$kept"
sed "s|<commit>|$commit|; s|<class>|$class|; s|<job>|$job|" "$STAND_IN/record" > "$kept/calibration.json"
tar -C "$STAND_IN/$calls" -czf "$STAND_IN/$calls/artifacts.tar.gz" ./ordinary
echo "stored gs:/$STAND_IN/$calls/artifacts.tar.gz, 1 bytes" > "$out"
`
	standInStore = `#!/bin/sh
[ "$1 $2" = "storage cat" ] && cat "${3#gs:/}"
`
	standInGitHub = `#!/bin/sh
case "$1 $2" in
"run list") echo 1 ;;
"run download") for run in 1 2 3; do
	mkdir "$4/cold-migration-calibration-$run"
	sed "s|<commit>|$(git ls-remote origin 'refs/heads/*-cold-migration-calibration' | cut -f1)|; s|<class>|` + nextRunner + `|; s|<job>|$run|" "$STAND_IN/record" > "$4/cold-migration-calibration-$run/calibration.json"
done ;;
esac
`
	standInGo = `#!/bin/sh
for directory; do :; done
cp -R "$directory" "$STAND_IN/given"
`
)

func TestThePrintedLinesGiveTheRecordsOfTheRunnerBesideThoseOfTheWorkflow(t *testing.T) {
	t.Parallel()
	c := newBaselinedCheckout(t)
	c.onBranch()
	c.begin(nextName)
	c.hold(".github/workflows/ci.yaml", "name: CI\n")
	c.committed()
	_, stdout, _ := c.run()
	c.runLines(stdout, "scratch=")

	standIn := t.TempDir()
	record := recordOf(nextName, 1, 500_000)
	record.Commit, record.Runner, record.Job = "<commit>", "<class>", "<job>"
	text := strings.NewReplacer(`\u003c`, "<", `\u003e`, ">").Replace(string(record.Text()))
	failed := os.WriteFile(filepath.Join(standIn, "record"), []byte(text), 0o644)
	for name, script := range map[string]string{"runner": standInRunner, "gcloud": standInStore, "gh": standInGitHub, "go": standInGo} {
		failed = errors.Join(failed, testexec.WriteFile(filepath.Join(standIn, name), []byte(script), 0o755))
	}
	if failed != nil {
		t.Fatal(failed)
	}
	runs := func(first, last string) string {
		t.Helper()
		_, after, begins := strings.Cut(stdout, "\n     "+first)
		lines, rest, ends := strings.Cut(after, "\n     "+last)
		if !begins || !ends {
			t.Fatalf("the output prints no lines from %q to %q", first, last)
		}
		rest, _, _ = strings.Cut(rest, "\n")
		shell := exec.Command("sh", "-c", first+lines+"\n"+last+rest)
		shell.Dir = c.dir
		shell.Env = append(os.Environ(), "TMPDIR="+standIn, "STAND_IN="+standIn, "LEGION_REMOTE_TEST="+filepath.Join(standIn, "runner"), "PATH="+standIn+":"+os.Getenv("PATH"))
		out, err := shell.CombinedOutput()
		if err != nil {
			t.Fatalf("the printed lines from %q ended with %v\n%s", first, err, out)
		}
		return string(out)
	}
	for _, want := range []int{2, 3} {
		if out := runs("records=\"${TMPDIR", "grep "); strings.Count(out, nextProcessor) != want {
			t.Errorf("the printed lines name the processor of other than %d records:\n%s", want, out)
		}
	}
	if calls, err := os.ReadFile(filepath.Join(standIn, "calls")); err != nil || strings.TrimSpace(string(calls)) != "4" {
		t.Errorf("the runner ran %q times, %v; want 4, for three records and one failed run", calls, err)
	}
	runs("records=$(mktemp -d)", "  git push origin --delete ")
	if left, err := filepath.Glob(filepath.Join(standIn, "*-cold-migration-calibration")); err != nil || len(left) > 0 {
		t.Errorf("the last lines left the records %q, %v", left, err)
	}
	if code, stdout, stderr := c.run("--calibration", filepath.Join(standIn, "given")); code != exitDone || strings.Count(stdout, " on "+nextProcessor) != 6 {
		t.Errorf("the run with the directory that the printed lines gave exited %d; want %d, and the processor of six records\n%s%s", code, exitDone, stdout, stderr)
	}
}

func TestTheChangesOfTheMachineAreThoseSinceTheCalibration(t *testing.T) {
	t.Parallel()
	faster := func(c *baselinedCheckout) {
		c.others.hold(workflowPath, strings.Replace(nextWorkflow, nextRunner, "faster-runner", 1))
		c.mainGets(nil)
	}
	for _, row := range []struct {
		name  string
		state func(c *baselinedCheckout)
		runs  []string
	}{
		{"no commit holds the calibration", func(c *baselinedCheckout) {
			c.onBranch()
			c.begin(nextName)
			c.committed()
			c.calibrated(nextName)
			faster(c)
		}, []string{"git add ", "git commit ", "git merge"}},
		{"a merge lost the calibration, and a later commit took it back", func(c *baselinedCheckout) {
			c.calibratedCut()
			faster(c)
			c.merges()
			c.hold(calibration.Path, string(recordOf(nextOlder, 5, 900_000).Text()))
			c.committed()
			c.calibrated(nextName)
			c.committed()
		}, nil},
		{"a commit after the calibration brought the change", func(c *baselinedCheckout) {
			c.calibratedCut()
			faster(c)
			c.merges()
		}, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			c := newBaselinedCheckout(t)
			row.state(c)
			_, stdout, _ := c.run()
			requireWords(t, stdout, "\n     "+workflowPath+"\n")
			requireNoWords(t, stdout, "The calibration stays valid")
			c.runLines(stdout, row.runs...)
			if change := c.runLines(strings.ReplaceAll(stdout, "<file>", workflowPath), "git diff "); !strings.Contains(change, "faster-runner") {
				t.Errorf("the printed line shows the change %q; want that of the machine class", change)
			}
		})
	}
}

func TestASecondCalibrationAfterAChangeOfTheMachineStaysValid(t *testing.T) {
	t.Parallel()
	c := newBaselinedCheckout(t)
	c.calibratedCut()
	c.others.hold(workflowPath, strings.Replace(nextWorkflow, nextRunner, "faster-runner", 1))
	c.mainGets(nil)
	c.merges()
	c.hold(calibration.Path, string(recordOf(nextName, 2, 600_000).Text()))
	c.committed()
	_, stdout, _ := c.run()
	requireWords(t, stdout, "The calibration stays valid")
}

func TestThePrintedCommitsLeaveOtherStagedWork(t *testing.T) {
	t.Parallel()
	c := newBaselinedCheckout(t)
	c.onBranch()
	const other = "other-work.txt"
	c.hold(other, "of another task\n")
	c.git("add", other)
	for _, row := range []struct {
		name  string
		edits func()
		args  []string
		runs  []string
	}{
		{"a calibration alone", func() {}, []string{"--calibration", recordsIn(t, recordOf(nextOlder, 1, 500_000), recordOf(nextOlder, 2, 500_000), recordOf(nextOlder, 3, 500_000))}, []string{"git add ", "git commit "}},
		{"the new files", func() { c.begin(nextName) }, nil, []string{"git add ", "reads="}},
		{"an edit of the command", func() { c.hold(choicesPath, "package main\n") }, nil, []string{"git add ", "git commit "}},
		{"the calibration", func() { c.calibrated(nextName) }, nil, []string{"git add ", "git commit "}},
	} {
		row.edits()
		_, stdout, _ := c.run(row.args...)
		c.runLines(stdout, row.runs...)
		if changes := c.changes(); !slices.Equal(changes, []string{"A  " + other}) && !slices.Equal(changes, []string{"A " + other}) {
			t.Errorf("after the commit of %s, the checkout has the changes %q; want the other staged work alone", row.name, changes)
		}
	}
	_, stdout, _ := c.run()
	_, entry, _ := strings.Cut(stdout, "     issue=<issue>\n")
	entry, _, _ = strings.Cut(entry, "\n\n")
	lines := exec.Command("sh", "-euc", "issue=EXAMPLE-1\n"+entry)
	lines.Dir = c.dir
	lines.Env = append(os.Environ(), "GIT_AUTHOR_NAME=ACME", "GIT_AUTHOR_EMAIL=ci@example.com", "GIT_COMMITTER_NAME=ACME", "GIT_COMMITTER_EMAIL=ci@example.com")
	if out, err := lines.CombinedOutput(); err != nil {
		t.Fatalf("the lines of the changelog entry ended with %v\n%s", err, out)
	}
	if files := c.git("show", "--name-only", "--format=", "HEAD"); !strings.HasPrefix(files, entriesPath+"/EXAMPLE-1-Changed-") || strings.Contains(files, other) {
		t.Errorf("the commit of the changelog entry holds %q; want the entry alone", files)
	}
}

func TestATagDoesNotTakeThePlaceOfMain(t *testing.T) {
	t.Parallel()
	c := newBaselinedCheckout(t)
	branch := c.git("rev-parse", "HEAD")
	tagged := c.others.commit(c.set.with(crafted{own: "select 5;\n"}))
	c.others.git("push", "-q", "origin", tagged+":refs/tags/main", tagged+":refs/tags/origin/main")
	if _, stdout, _ := c.run("--calibrate"); !strings.Contains(stdout, "cut: main is at "+branch+" ") {
		t.Errorf("with a tag main on origin, the run does not read the branch main at %s", branch)
	}
	c.git("fetch", "-q", "origin", "refs/tags/origin/main:refs/tags/origin/main")
	c.git("remote", "set-url", "origin", "file:///none")
	_, _, stderr := c.run()
	c.runLines(stderr, "git switch ")
	if at := c.git("rev-parse", "HEAD"); at != branch {
		t.Errorf("with a tag origin/main, the printed line starts the branch at %s; want main at %s", at, branch)
	}
}

func TestTheUndoOfACutLeavesTheFilesOfMain(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		state func(c *baselinedCheckout)
		runs  []string
	}{
		{"no commit holds the cut", func(c *baselinedCheckout) {
			c.onBranch()
			c.begin(nextName)
		}, []string{"git rm ", "rm -f ", "git checkout "}},
		{"a commit holds the cut and its calibration", (*baselinedCheckout).calibratedCut, []string{"git rm ", "rm -f ", "git checkout ", "git commit -m \"chore(dispatch): undo"}},
		{"another commit holds its changelog entry", func(c *baselinedCheckout) {
			c.calibratedCut()
			c.hold(entriesPath+"/EXAMPLE-1-Changed-20261210-000000.yaml", "kind: Changed\nbody: 'An empty database starts from a newer baseline.'\n")
			c.committed()
		}, []string{"git rm ", "rm -f ", "git checkout ", "git commit -m \"chore(dispatch): undo"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			c := newBaselinedCheckout(t)
			row.state(c)
			_, stdout, _ := c.run()
			_, undo, _ := strings.Cut(stdout, "To undo this cut:")
			c.runLines(undo, row.runs...)
			if left := c.git("diff", "--name-only", "main") + strings.Join(c.changes(), " "); left != "" {
				t.Errorf("the undo left the changes %q", left)
			}
			_, _, stderr := c.run()
			if first := firstStepLeft(stderr); !strings.HasPrefix(first, "--database-url") {
				t.Errorf("after the undo, the first step is %q; want the server of a new cut", first)
			}
		})
	}
}

func TestOnlyTheSessionsOwnCommentGivesTheResultOfTheTests(t *testing.T) {
	t.Parallel()
	c := newBaselinedCheckout(t)
	c.calibratedCut()
	_, stdout, _ := c.run()
	_, filter, _ := strings.Cut(stdout, "     gh pr view --json comments --jq '")
	filter, _, found := strings.Cut(filter, "'\n")
	if !found {
		t.Fatal("the run prints no line that reads the comments")
	}
	type comment struct {
		Body            string `json:"body"`
		ViewerDidAuthor bool   `json:"viewerDidAuthor"`
	}
	const failed, passed = "The tests of the new baseline failed at 1111111 in example-run: //example:a_test", "The tests of the new baseline passed at 2222222: example-run"
	type reading struct {
		name     string
		comments []comment
		want     string
	}
	var printed []reading
	for _, line := range strings.Split(stdout, "gh pr comment --body \"")[1:] {
		body, _, _ := strings.Cut(line, "\"\n")
		printed = append(printed, reading{"the comment " + body, []comment{{"The tests of an older baseline.", true}, {body, true}}, body})
	}
	if len(printed) != 4 {
		t.Errorf("the run prints %d comments; want one for each result of the tests", len(printed))
	}
	for _, row := range append(printed, []reading{
		{"no comment", nil, ""},
		{"the session's own results", []comment{{failed, true}, {passed, true}, {"Another matter.", true}}, passed},
		{"a result of another login after the session's own", []comment{{failed, true}, {passed, false}}, failed},
		{"a result of another login alone", []comment{{passed, false}}, ""},
	}...) {
		text, err := json.Marshal(map[string][]comment{"comments": append([]comment{}, row.comments...)})
		if err != nil {
			t.Fatal(err)
		}
		read := exec.Command("jq", "--raw-output", filter)
		read.Stdin = bytes.NewReader(text)
		out, err := read.CombinedOutput()
		if got := strings.TrimSpace(string(out)); err != nil || got != row.want {
			t.Errorf("%s: the read gives %q, %v; want %q", row.name, got, err, row.want)
		}
	}
}
