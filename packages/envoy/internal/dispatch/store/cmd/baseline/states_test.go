package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/cmd/coldmigration/calibration"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/testexec"
)

func TestTheFirstStepFollowsFromWhatTheCheckoutAndMainHold(t *testing.T) {
	t.Parallel()
	renamed := strings.Replace(newer, "newer", "renamed", 1)
	replaces := func(name, text string) string {
		return "-- replaces: " + name + " sha256:" + pgmigrate.Checksum([]byte(text)) + "\n"
	}
	renames := func(text string) func(*baselinedCheckout) {
		return func(c *baselinedCheckout) {
			later := crafted{newer: "select 3;\n"}
			c.onBranch()
			c.mainGets(later)
			c.merges()
			c.hold(migrationsPath+"/"+nextName, c.baselineFrom(c.git("rev-parse", "HEAD"), covered.with(later)))
			c.hold(pinsPath, c.rightPins())
			c.calibrated(nextName)
			c.committed()
			delete(c.set, newer)
			c.mainGets(crafted{renamed: text})
		}
	}
	moves := func(c *baselinedCheckout) {
		c.calibratedCut()
		c.mainGets(crafted{newer: "select 3;\n"})
		delete(c.set, newer)
		c.mainGets(crafted{strings.Replace(newer, "20261203", "20261204", 1): "select 3;\n"})
	}
	rowOf := func(file string) string {
		number, _, _ := strings.Cut(strings.TrimLeft(file, "0"), "_")
		sum := strings.Repeat("0", 64)
		return number + "\t" + file + "\t" + sum + "\t" + sum + "\n"
	}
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
			first: commitCut, says: []string{"this step does not use --database-url or --recorded", "Until the checkout holds the calibration, coldmigration_test and store_calibration_test fail"}, not: []string{"--recorded <name>", "initdb"},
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
			first: mergeMain, says: []string{"main has no change to a statement", "     " + workflowPath, "measure the ratio ciOverReference again", "gh pr edit"},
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
			says:  []string{workflowPath, "bazel/postgres/BUILD.bazel", "bazel/postgres/defs.bzl", "bazel/postgres/extensions.bzl", "bazel/postgres/pg_server.sh", "your decision on each file that step 2 names"},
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
			first: mergeMain, not: []string{"The calibration of main is of"},
			runs: []string{"!git merge", "git checkout --ours", "git commit --no-edit"}, then: addEntry,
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
			code: exitNoAnswer, first: noRebase, says: []string{"2. --database-url", "3. --recorded"}, not: []string{"     git merge ", noMerge},
			runs: []string{"git -c core.editor=true rebase"}, then: "A cut starts from the migrations of main", thenCode: exitNoAnswer,
		},
		{
			name:  "a calibrated cut, and main gave a file that it covers another name",
			state: renames("select 3;\n"),
			code:  exitNoAnswer, says: []string{"main deleted these migrations", "     " + migrationsPath + "/" + newer + "\n"}, not: []string{migrationsPath + "/" + renamed},
		},
		{
			name:  "a calibrated cut, and main gave a file that it covers another name with a replaces line",
			state: renames(replaces(newer, "select 3;\n") + "select 3;\n"),
			first: mergeMain, says: []string{"main changed a statement in these files", "     " + migrationsPath + "/" + newer + "\n"},
		},
		{
			name: "a calibrated cut, and main deleted the files that it covers",
			state: func(c *baselinedCheckout) {
				c.calibratedCut()
				c.set = c.set.without(nextA, nextB)
				c.mainGets(nil)
			},
			first: mergeMain, not: []string{"main changed a statement", nextA, nextB},
			runs: []string{"git merge"}, then: addEntry,
		},
		{
			name: "a calibrated cut, and main deleted a migration that no baseline covers",
			state: func(c *baselinedCheckout) {
				c.calibratedCut()
				c.mainGets(crafted{newer: "select 3;\n"})
				c.set = c.set.without(newer)
				c.mainGets(nil)
			},
			code: exitNoAnswer, says: []string{migrationsPath + "/" + newer, "main must get"}, not: []string{nextA, nextB},
		},
		{
			name:  "a calibrated cut, and main moved a migration, with no rows",
			state: moves,
			code:  exitNoAnswer, first: "--recorded <name>=<file>", says: []string{calibration.CutCommand + " --recorded <name>=<file>\n"}, not: []string{"main must get", "this step does not use"},
		},
		{
			name:  "a calibrated cut, and main moved a migration that no database recorded",
			state: moves,
			args:  []string{"--recorded", "production=" + writeRecorded(t, rowOf(nextA))},
			first: mergeMain, not: []string{"main must get", "this step does not use"},
		},
		{
			name:  "a calibrated cut, and main moved a migration that a database recorded",
			state: moves,
			args:  []string{"--recorded", "production=" + writeRecorded(t, rowOf(newer))},
			code:  exitNoAnswer, says: []string{migrationsPath + "/" + newer + " (recorded by production)\n", "main must get"},
		},
		{
			name: "a cut over a file whose older name its replaces line gives, and main changed a statement of that file",
			state: func(c *baselinedCheckout) {
				first := replaces(newer, "select 3;\n")
				later := crafted{renamed: first + "select 3;\n"}
				c.onBranch()
				c.mainGets(later)
				c.merges()
				c.hold(migrationsPath+"/"+nextName, c.baselineFrom(c.git("rev-parse", "HEAD"), covered.with(later)))
				c.hold(pinsPath, c.rightPins())
				c.calibrated(nextName)
				c.committed()
				c.mainGets(crafted{renamed: first + replaces(renamed, later[renamed]) + "select 4;\n"})
			},
			first: mergeMain, says: []string{"main changed a statement in these files", "     " + migrationsPath + "/" + renamed + "\n"},
		},
		{
			name: "a cut with no calibration, and main changed a statement that it covers",
			state: func(c *baselinedCheckout) {
				c.onBranch()
				c.begin(nextName)
				c.mainGets(edited(nextA, "select 3;\n").with(edited(nextB, "select /* a comment */ 2;\n")))
			},
			first: commitCut, says: []string{"before the calibration", "     " + migrationsPath + "/" + nextA + "\n", "undo this cut"}, not: []string{nextB},
		},
		{
			name:  "a file among the migrations that is no SQL",
			state: func(c *baselinedCheckout) { c.hold(migrationsPath+"/.DS_Store", "of a file manager\n") },
			code:  exitNoAnswer, first: noServer, not: []string{".DS_Store", "has others"},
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
			says: []string{"Run the fetch by hand, and correct what it reports:\n     GIT_TERMINAL_PROMPT=0 git fetch origin +refs/heads/main:refs/remotes/origin/main '+refs/tags/legion-envoy-v*:refs/tags/legion-envoy-v*'", "do only this step", "2. --database-url", "3. --recorded", "Then run this command from the root of the checkout, with one --recorded for each database:\n     " + calibration.CutCommand + " --database-url <URL> --recorded <name>=<file>\n"},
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
				requireNoWords(t, stdout, "undo", "git rm")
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
	if left := c.git("ls-remote", "origin", "refs/heads/20261210000000_baseline-*"); !strings.HasSuffix(left, "refs/heads/"+branch) || strings.Contains(left, "\n") {
		t.Errorf("the last line left the scratch branches %q; want %s alone, which is of another commit", left, branch)
	}
	c.git("checkout", "-q", "HEAD~1")
	c.runLines(stdout, "git push origin --delete ")
	if left := c.git("ls-remote", "origin", "refs/heads/20261210000000_baseline-*"); left != "" {
		t.Errorf("the line before a correction left the scratch branches %q", left)
	}
}

func TestTheScratchBranchGetsEachCoveredFileBack(t *testing.T) {
	t.Parallel()
	const second, kept, keptDown = "20261205000000_baseline.up.sql", "20261203000000_kept.up.sql", "20261203000000_kept.down.sql"
	c := newBaselinedCheckout(t)
	c.hold(".github/workflows/ci.yaml", "name: CI\n")
	later := crafted{nextC: "create table next_c (id integer primary key);\n", kept: "create table kept (id integer primary key);\n"}
	source := c.commit(later.with(crafted{nextOlder: c.set[nextOlder], keptDown: "drop table kept;\n"}))
	left := crafted{second: c.baselineFrom(source, covered.with(later)), kept: later[kept], keptDown: "drop table if exists kept;\n"}
	c.setMain(c.commit(left))
	_, stdout, _ := c.run("--calibrate")
	c.runLines(stdout, "scratch=")

	c.git("fetch", "-q", "origin", "20261205000000_baseline-"+c.git("rev-parse", "--short=12", "HEAD")+"-cold-migration-calibration")
	want := c.set.with(later).with(left)
	if held := strings.Fields(c.git("ls-tree", "--name-only", "FETCH_HEAD:"+migrationsPath)); !slices.Equal(held, slices.Sorted(maps.Keys(want))) {
		t.Errorf("the scratch branch holds the migrations %q; want %q", held, slices.Sorted(maps.Keys(want)))
	}
	for name, text := range want {
		if held := c.gitText("cat-file", "blob", "FETCH_HEAD:"+migrationsPath+"/"+name); held != strings.TrimSuffix(text, "\n") {
			t.Errorf("the scratch branch holds %s with the text %q; want %q", name, held, text)
		}
	}
	if changes := c.changes(); len(changes) > 0 {
		t.Errorf("the printed lines changed the checkout: %q", changes)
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
		{"a rebase after the calibration brought the change", func(c *baselinedCheckout) {
			c.calibratedCut()
			c.others.hold(workflowPath, strings.Replace(nextWorkflow, nextRunner, "faster-runner", 1))
			later := exec.Command("git", "-c", "user.name=ACME", "-c", "user.email=ci@example.com", "commit", "-q", "--all", "-m", "the class of another machine")
			later.Dir, later.Env = c.others.dir, append(os.Environ(), "GIT_COMMITTER_DATE=2037-01-01T00:00:00Z")
			if out, err := later.CombinedOutput(); err != nil {
				c.t.Fatalf("commit the class of another machine: %v\n%s", err, out)
			}
			c.others.setMain(c.others.git("rev-parse", "HEAD"))
			c.git("fetch", "-q", "origin", "main")
			c.git("rebase", "-q", "FETCH_HEAD")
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
	c.addsEntry(stdout)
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
	const nextEntry, otherEntry = entriesPath + "/EXAMPLE-1-Changed-20261210-000000.yaml", entriesPath + "/EXAMPLE-2-Changed-20261210-000000.yaml"
	for _, row := range []struct {
		name  string
		state func(c *baselinedCheckout)
		then  func(c *baselinedCheckout, stdout string)
		runs  []string
		left  string
	}{
		{"no commit holds the cut", func(c *baselinedCheckout) {
			c.onBranch()
			c.begin(nextName)
		}, nil, []string{"git rm ", "rm -f ", "git checkout "}, ""},
		{"a commit holds the cut and its calibration", (*baselinedCheckout).calibratedCut, nil, []string{"git rm ", "rm -f ", "git checkout ", "git commit -m \"chore(dispatch): undo", "git push "}, ""},
		{"the lines of the same run added its changelog entry", (*baselinedCheckout).calibratedCut, func(c *baselinedCheckout, stdout string) { c.addsEntry(stdout) }, []string{"git rm ", "rm -f ", "git checkout ", "git commit -m \"chore(dispatch): undo"}, ""},
		{"another commit holds its changelog entry", func(c *baselinedCheckout) {
			c.calibratedCut()
			c.hold(nextEntry, "kind: Changed\nbody: 'An empty database starts from a newer baseline.'\n")
			c.committed()
		}, nil, []string{"git rm ", "rm -f ", "git checkout ", "git commit -m \"chore(dispatch): undo"}, ""},
		{"two changelog entries can be of the cut", func(c *baselinedCheckout) {
			c.calibratedCut()
			for _, entry := range []string{nextEntry, otherEntry} {
				c.hold(entry, "kind: Changed\nbody: 'An empty database starts from a newer baseline.'\n")
				c.committed()
			}
		}, nil, []string{"git rm ", "rm -f ", "git checkout ", "git commit -m \"chore(dispatch): undo"}, nextEntry + "\n" + otherEntry},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			c := newBaselinedCheckout(t)
			row.state(c)
			_, stdout, _ := c.run()
			if row.then != nil {
				row.then(c, stdout)
			}
			_, undo, _ := strings.Cut(stdout, "To undo this cut:")
			c.runLines(undo, row.runs...)
			if left := c.git("diff", "--name-only", "main") + strings.Join(c.changes(), " "); left != row.left {
				t.Errorf("the undo left the changes %q; want %q", left, row.left)
			}
			if names := strings.Contains(undo, nextEntry+", "+otherEntry); names != (row.left != "") {
				t.Errorf("the undo asks which of two changelog entries is of the cut: %t; want %t", names, row.left != "")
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
	for _, row := range []struct {
		name     string
		comments []comment
		want     string
	}{
		{"no comment", nil, ""},
		{"the session's own results", []comment{{failed, true}, {passed, true}, {"Another matter.", true}}, passed},
		{"a result of another login after the session's own", []comment{{failed, true}, {passed, false}}, failed},
		{"a result of another login alone", []comment{{passed, false}}, ""},
	} {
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
