package main

import (
	"fmt"
	"maps"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/cmd/coldmigration/calibration"
)

func TestACheckoutThatIsNeitherMainNorOneWholeCutGoesToANewOne(t *testing.T) {
	t.Parallel()
	const (
		otherMigrations = "A cut starts from the migrations of main, and this branch has others"
		noCut           = "This run cannot go on with the cut "
		notNeeded       = "It can make a new cut unnecessary"
		another         = "main got another baseline, "
		goesOn          = "it goes on with the cut"
	)
	broken := func(c *baselinedCheckout) string {
		return strings.Replace(c.baseline(), "-- pgmigrate:from ", "-- pgmigrate:source ", 1)
	}
	begun := func(more func(c *baselinedCheckout)) func(c *baselinedCheckout) {
		return func(c *baselinedCheckout) {
			c.onBranch()
			c.begin(nextName)
			more(c)
		}
	}
	twoCuts := begun(func(c *baselinedCheckout) { c.begin(nextNewer) })
	mainGotNewer := begun(func(c *baselinedCheckout) { c.mainGetsBaseline(nextNewer) })
	takesBack := func(name string) func(c *baselinedCheckout) {
		return func(c *baselinedCheckout) { c.git("checkout", "-q", "HEAD", "--", migrationsPath+"/"+name) }
	}
	loses := func(name string) func(c *baselinedCheckout) {
		return func(c *baselinedCheckout) { c.lose(migrationsPath + "/" + name) }
	}
	for _, row := range []struct {
		name      string
		state     func(c *baselinedCheckout)
		args      []string
		first     string
		says, not []string
		correct   func(c *baselinedCheckout)
	}{
		{
			name: "a migration of main with another text, in a commit",
			state: func(c *baselinedCheckout) {
				c.onBranch()
				c.hold(migrationsPath+"/"+nextA, edited(nextA, "select 5;\n")[nextA])
				c.committed()
			},
			first: otherMigrations, says: []string{nextA}, not: []string{nextB},
		},
		{
			name:  "a migration of main that the checkout lacks",
			state: loses(nextB),
			first: otherMigrations, says: []string{nextB}, not: []string{nextA},
		},
		{
			name:  "one more migration",
			state: func(c *baselinedCheckout) { c.hold(migrationsPath+"/"+own, "select 5;\n") },
			first: otherMigrations, says: []string{own},
		},
		{
			name:  "one more migration with the number of one of main",
			state: func(c *baselinedCheckout) { c.hold(migrationsPath+"/0002_other.up.sql", "select 5;\n") },
			first: otherMigrations, says: []string{"0002_other.up.sql"}, not: []string{nextB},
		},
		{
			name:  "a file with no number",
			state: func(c *baselinedCheckout) { c.hold(migrationsPath+"/notes.up.sql", "select 5;\n") },
			first: otherMigrations, says: []string{"notes.up.sql"},
		},
		{
			name: "a migration that names a wrong text in its replaces line",
			state: func(c *baselinedCheckout) {
				c.hold(migrationsPath+"/"+nextA, "-- replaces: "+nextA+" sha256:"+strings.Repeat("0", 64)+"\nselect 5;\n")
			},
			first: otherMigrations, says: []string{nextA},
		},
		{
			name: "the newest baseline of main with another text",
			state: func(c *baselinedCheckout) {
				c.hold(migrationsPath+"/"+nextOlder, c.baseline()+"select 2;\n")
			},
			first: otherMigrations, says: []string{nextOlder},
		},
		{
			name: "more migrations than the text names",
			state: func(c *baselinedCheckout) {
				for i := range 12 {
					c.hold(fmt.Sprintf("%s/202612120000%02d_own.up.sql", migrationsPath, i), "select 5;\n")
				}
			},
			first: otherMigrations, says: []string{"20261212000009_own.up.sql", "and 2 more"}, not: []string{"20261212000010_own.up.sql"},
		},
		{
			name:  "two cuts",
			state: twoCuts,
			first: noCut + nextName + " or " + nextNewer, says: []string{"more than one baseline"}, not: []string{notNeeded},
		},
		{
			name:  "two cuts, and the run is of a calibration alone",
			state: twoCuts, args: []string{"--calibrate"},
			first: noCut + nextName + " or " + nextNewer, says: []string{"more than one baseline"},
		},
		{
			name:  "a cut that no commit holds, and main got a newer baseline",
			state: mainGotNewer,
			first: noCut + nextName, says: []string{another + nextNewer, "close the pull request", notNeeded},
		},
		{
			name:  "such a cut, and the run is of a calibration alone",
			state: mainGotNewer, args: []string{"--calibration", "/none"},
			first: noCut + nextName, says: []string{another + nextNewer},
		},
		{
			name:  "a cut that is staged, and main got a newer baseline",
			state: begun(func(c *baselinedCheckout) { c.git("add", "-A"); c.mainGetsBaseline(nextNewer) }),
			first: noCut + nextName, says: []string{another + nextNewer, notNeeded},
		},
		{
			name: "a cut that merged a newer baseline of main",
			state: func(c *baselinedCheckout) {
				c.calibratedCut()
				c.mainGetsBaseline(nextNewer)
				c.merges("--strategy-option", "theirs")
			},
			first: noCut + nextName, says: []string{another + nextNewer, notNeeded},
		},
		{
			name: "a cut that merged a baseline of main that covers more",
			state: func(c *baselinedCheckout) {
				c.calibratedCut()
				c.mainGets(crafted{newer: "select 3;\n"})
				c.mainGets(crafted{nextOther: c.baselineFrom(c.others.git("rev-parse", "HEAD"), covered.with(crafted{newer: "select 3;\n"}))})
				c.merges()
			},
			first: noCut + nextName, says: []string{"do not load", newer, nextOther}, not: []string{goesOn, notNeeded},
		},
		{
			name:  "a cut whose header is broken",
			state: begun(func(c *baselinedCheckout) { c.hold(migrationsPath+"/"+nextName, broken(c)) }),
			first: noCut + nextName, says: []string{"do not load", "line 2"}, not: []string{goesOn, notNeeded},
		},
		{
			name: "a cut whose header is broken beside a migration of main with another text",
			state: begun(func(c *baselinedCheckout) {
				c.hold(migrationsPath+"/"+nextName, broken(c))
				c.hold(migrationsPath+"/"+nextA, edited(nextA, "select 5;\n")[nextA])
			}),
			first: noCut + nextName, says: []string{"do not load", nextA}, not: []string{goesOn},
		},
		{
			name: "a cut with a migration of its own, and a migration of main with another text",
			state: begun(func(c *baselinedCheckout) {
				c.hold(migrationsPath+"/"+own, "select 5;\n")
				c.hold(migrationsPath+"/"+nextA, edited(nextA, "select 5;\n")[nextA])
			}),
			first: noCut + nextName, says: []string{"changed or deleted a migration of main", nextA, goesOn}, not: []string{own, "do not load"},
			correct: takesBack(nextA),
		},
		{
			name:  "a cut, and a migration of main with a text that does not load",
			state: begun(func(c *baselinedCheckout) { c.hold(migrationsPath+"/"+nextA, "select 5;\n") }),
			first: noCut + nextName, says: []string{"do not load", nextA, goesOn},
			correct: takesBack(nextA),
		},
		{
			name:  "a cut, and a migration of main that the checkout lacks",
			state: begun(loses(nextB)),
			first: noCut + nextName, says: []string{nextB, goesOn},
			correct: takesBack(nextB),
		},
		{
			name:  "a cut, and the older baseline of main that the checkout lacks",
			state: begun(loses(nextOlder)),
			first: noCut + nextName, says: []string{nextOlder, goesOn},
			correct: takesBack(nextOlder),
		},
		{
			name:  "a cut, and a migration with the number of one of main",
			state: begun(func(c *baselinedCheckout) { c.hold(migrationsPath+"/0002_other.up.sql", "select 5;\n") }),
			first: noCut + nextName, says: []string{"0002_other.up.sql", goesOn},
			correct: loses("0002_other.up.sql"),
		},
		{
			name:  "a cut, and a file with no number",
			state: begun(func(c *baselinedCheckout) { c.hold(migrationsPath+"/notes.up.sql", "select 5;\n") }),
			first: noCut + nextName, says: []string{"notes.up.sql", goesOn},
			correct: loses("notes.up.sql"),
		},
		{
			name: "a cut from a commit that the clone lacks",
			state: begun(func(c *baselinedCheckout) {
				c.hold(migrationsPath+"/"+nextName, c.baselineFrom(strings.Repeat("a", 40), covered))
			}),
			first: noCut + nextName, says: []string{"the pins of its history cannot be made", strings.Repeat("a", 40)}, not: []string{goesOn, notNeeded},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			c := newBaselinedCheckout(t)
			row.state(c)
			before := c.changes()
			code, _, stderr := c.run(row.args...)
			if code != exitNoAnswer {
				t.Errorf("the run exited %d; want %d", code, exitNoAnswer)
			}
			if first := firstStepLeft(stderr); !strings.HasPrefix(first, row.first) {
				t.Errorf("the first step is %q; want %q", first, row.first)
			}
			requireWords(t, stderr, row.says...)
			requireNoWords(t, stderr, append(row.not, "and 0 more", "they take the edits", "names a conflict", "git diff --binary", "       cp ", "git rm", "rm -f", "git restore", "git clean")...)
			if row.correct == nil {
				requireNoWords(t, stderr, goesOn, "keep the cut from")
			} else {
				requireWords(t, stderr, "keep the cut from going on:\n     "+migrationsPath+"/")
				requireNoWords(t, stderr, "     "+migrationsPath+"/"+nextName+"\n")
			}
			const closeFirst = "close the pull request that holds the cut"
			inputs := []string{"2. --database-url", "3. --recorded", calibration.CutCommand + " --database-url <URL> --recorded <name>=<file>"}
			if row.first == otherMigrations {
				requireWords(t, stderr, inputs...)
				requireNoWords(t, stderr, closeFirst)
			} else {
				requireWords(t, stderr, closeFirst)
				requireNoWords(t, stderr, inputs...)
			}
			requireNoWords(t, stderr, "git switch --create")
			c.runLines(stderr, "branch=")
			if after := c.changes(); !slices.Equal(after, before) {
				t.Errorf("the run and its lines changed the checkout from %q to %q", before, after)
			}
			next := c.inNewCheckout()
			if at, main := next.git("rev-parse", "HEAD"), c.others.git("rev-parse", "main"); at != main {
				t.Errorf("the new checkout is at %s; want main at %s", at, main)
			}
			_, stdout, stderr := next.run()
			if first := firstStepLeft(stderr); !strings.HasPrefix(first, "--database-url") {
				t.Errorf("in the new checkout, the first step is %q; want the server of a cut", first)
			}
			requireNoWords(t, stdout+stderr, "     git merge")
			if row.correct == nil {
				return
			}
			row.correct(c)
			code, stdout, _ = c.run(row.args...)
			if first := firstStepLeft(stdout); code != exitDone || !strings.HasPrefix(first, "Commit the new files") {
				t.Errorf("after the correction, the run exited %d and its first step is %q; want the next step of the cut", code, first)
			}
		})
	}
}

func TestTheNewCheckoutTakesTheEditsOfTheBranchAlone(t *testing.T) {
	t.Parallel()
	const (
		rightsTest = commandDir + "/rights_test.go"
		pruneFile  = commandDir + "/prune.go"
		storeTestB = storeDir + "/walk it_test.go"
		newTest    = storeDir + "/new_test.go"
		newInDir   = commandDir + "/of \u00e9mile/an author's own file.go"
		storeFile  = storeDir + "/store.go"
	)
	lines := func(edits map[int]string) string {
		var text strings.Builder
		for i := range 20 {
			line := fmt.Sprintf("// line %d", i)
			if edit := edits[i]; edit != "" {
				line = "// " + edit
			}
			text.WriteString(line + "\n")
		}
		return text.String()
	}
	oneMigration := func(c *baselinedCheckout) { c.hold(migrationsPath+"/"+own, "select 5;\n") }
	twoCuts := func(c *baselinedCheckout) {
		c.begin(nextName)
		c.begin(nextNewer)
	}
	for _, row := range []struct {
		name       string
		migrations func(c *baselinedCheckout)
		merge      func(c *baselinedCheckout)
		tests      bool
		also       map[int]string
	}{
		{"the branch began before the edit of main", twoCuts, func(*baselinedCheckout) {}, true, nil},
		{"the branch merged the edit of main", twoCuts, func(c *baselinedCheckout) { c.merges() }, true, nil},
		{"the merge of the edit of main is not complete", twoCuts, func(c *baselinedCheckout) { c.merges("--no-commit") }, true, nil},
		{"the merge of a branch that is not main is not complete", twoCuts, func(c *baselinedCheckout) {
			c.git("switch", "-q", "--create", "another", "main")
			c.hold(choicesPath, lines(map[int]string{10: "an edit of another branch"}))
			c.committed()
			c.git("switch", "-q", "next-baseline")
			c.git("merge", "-q", "--no-commit", "another")
		}, true, map[int]string{10: "an edit of another branch"}},
		{"the branch has a migration with its tests, and no cut", oneMigration, func(*baselinedCheckout) {}, false, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			c := newBaselinedCheckout(t)
			for _, name := range []string{choicesPath, rightsTest, pruneFile, storeTestB, storeFile} {
				c.others.hold(name, lines(nil))
			}
			c.mainGets(nil)
			c.git("pull", "-q", "origin", "main")
			c.onBranch()
			row.migrations(c)
			c.hold(choicesPath, lines(map[int]string{2: "a decision"}))
			c.hold(storeTestB, lines(map[int]string{2: "a corrected test"}))
			c.hold(storeFile, lines(map[int]string{2: "other work"}))
			c.hold(pinsPath, "other pins\n")
			c.committed()
			c.others.hold(choicesPath, lines(map[int]string{17: "an edit of main"}))
			c.others.hold(pruneFile, lines(map[int]string{17: "an edit of main"}))
			c.mainGets(nil)
			row.merge(c)
			c.hold(rightsTest, lines(map[int]string{2: "a statement"}))
			c.hold(newTest, "// a new test\n")
			c.hold(newInDir, "// a new file\n")
			before := c.changes()

			code, _, stderr := c.run()
			if code != exitNoAnswer {
				t.Errorf("the run exited %d; want %d", code, exitNoAnswer)
			}
			requireWords(t, stderr, "they take the edits", "names a conflict", choicesPath, rightsTest, newInDir)
			requireNoWords(t, stderr, pruneFile, pinsPath, storeFile)
			if row.tests {
				requireWords(t, stderr, storeTestB, newTest)
			} else {
				requireNoWords(t, stderr, storeTestB, newTest)
			}
			c.runLines(stderr, "branch=")
			if after := c.changes(); !slices.Equal(after, before) {
				t.Errorf("the run and its lines changed the checkout from %q to %q", before, after)
			}
			next := &baselinedCheckout{cutCheckout: c.inNewCheckout()}
			choices := map[int]string{2: "a decision", 17: "an edit of main"}
			maps.Copy(choices, row.also)
			carried := map[string]string{
				choicesPath: lines(choices),
				rightsTest:  lines(map[int]string{2: "a statement"}),
				newInDir:    "// a new file\n",
			}
			want := []string{"A  " + newInDir, "M  " + rightsTest, "M  " + choicesPath}
			if row.tests {
				carried[storeTestB], carried[newTest] = lines(map[int]string{2: "a corrected test"}), "// a new test\n"
				want = append(want, "A  "+newTest, "M  "+storeTestB)
			}
			for name, want := range carried {
				if text := next.read(name); text != want {
					t.Errorf("the new checkout holds %s with the text\n%s\nwant\n%s", name, text, want)
				}
			}
			changes := strings.Split(strings.ReplaceAll(next.gitText("-c", "core.quotePath=false", "status", "--porcelain", "--untracked-files=all"), `"`, ""), "\n")
			slices.Sort(changes)
			slices.Sort(want)
			if !slices.Equal(changes, want) {
				t.Errorf("the new checkout has the changes %q; want %q, all given to git add", changes, want)
			}
		})
	}
}

func TestAConflictOfTheCarriedEditsIsLeftInTheNewCheckout(t *testing.T) {
	t.Parallel()
	c := newBaselinedCheckout(t)
	const newFile = commandDir + "/extra.go"
	c.others.hold(choicesPath, "// a line\n")
	c.mainGets(nil)
	c.git("pull", "-q", "origin", "main")
	c.onBranch()
	c.begin(nextName)
	c.begin(nextNewer)
	c.hold(choicesPath, "// a decision\n")
	c.committed()
	c.hold(newFile, "// a new file\n")
	c.others.hold(choicesPath, "// an edit of main\n")
	c.mainGets(nil)
	_, _, stderr := c.run()
	c.runLines(stderr, "!branch=")
	next := &baselinedCheckout{cutCheckout: c.inNewCheckout()}
	if text := next.read(newFile); text != "// a new file\n" {
		t.Errorf("the new checkout holds %s with the text %q", newFile, text)
	}
	if text := next.read(choicesPath); !strings.Contains(text, "<<<<<<<") || !strings.Contains(text, "// a decision") || !strings.Contains(text, "// an edit of main") {
		t.Errorf("the new checkout holds %s with the text\n%s\nwant the conflict", choicesPath, text)
	}
}

func (r *scratchRepo) gitText(args ...string) string {
	r.t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = r.dir
	out, err := cmd.Output()
	if err != nil {
		r.t.Fatalf("git %s: %v", strings.Join(args, " "), err)
	}
	return strings.TrimSuffix(string(out), "\n")
}

func TestACalibrationAloneGoesWithAMigrationOfTheBranch(t *testing.T) {
	t.Parallel()
	three := recordsIn(t, recordOf(nextOlder, 1, 500_000), recordOf(nextOlder, 2, 500_000), recordOf(nextOlder, 3, 500_000))
	for _, row := range []struct {
		name, file, text string
		says             string
	}{
		{"a new migration", own, "select 5;\n", ""},
		{"a changed migration", nextA, edited(nextA, "select 5;\n")[nextA], ""},
		{"a changed migration that does not load", nextA, "select 5;\n", "do not load"},
		{"an ordinary migration in place of the newest baseline", nextOlder, "select 5;\n", "changed or deleted"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			c := newBaselinedCheckout(t)
			c.onBranch()
			c.hold(migrationsPath+"/"+row.file, row.text)
			c.committed()
			for _, args := range [][]string{{"--calibrate"}, {"--calibration", three}} {
				code, stdout, stderr := c.run(args...)
				if row.says == "" {
					if code != exitDone {
						t.Errorf("%q exited %d; want %d", args, code, exitDone)
					}
					requireWords(t, stdout, nextOlder, "ommit the c")
					continue
				}
				if code != exitNoAnswer {
					t.Errorf("%q exited %d; want %d", args, code, exitNoAnswer)
				}
				requireWords(t, stderr, row.says, row.file, "in this checkout", calibration.CutCommand+" "+args[0])
				requireNoWords(t, stderr, "git worktree", "git merge")
			}
			var want []string
			if row.says == "" {
				want = []string{"M " + calibration.Path}
			}
			if changes := c.changes(); !slices.Equal(changes, want) {
				t.Errorf("the runs changed %q; want %q", changes, want)
			}
		})
	}
}

func TestARunThatGoesOnWithACutWritesItsPinsAgain(t *testing.T) {
	t.Parallel()
	const again = "the file " + pinsPath + " does not hold the pins"
	three := func(blocks int64) []calibration.Record {
		return []calibration.Record{recordOf(nextName, 1, blocks), recordOf(nextName, 2, blocks), recordOf(nextName, 3, blocks)}
	}
	for _, row := range []struct {
		name       string
		calibrated bool
		state      func(c *baselinedCheckout)
		args       []string
		code       int
		writes     bool
		first      string
		commits    string
	}{
		{"the right pins", true, func(*baselinedCheckout) {}, nil, exitDone, false, "Add a changelog entry", ""},
		{"the pins before the cut, in a commit", true, func(c *baselinedCheckout) { c.hold(pinsPath, "{}\n"); c.committed() }, nil, exitDone, true, "Commit the calibration and the pins", "git add "},
		{"no pins", true, func(c *baselinedCheckout) { c.lose(pinsPath) }, nil, exitDone, true, "Add a changelog entry", ""},
		{"the pins before the cut, and no calibration yet", false, func(c *baselinedCheckout) { c.hold(pinsPath, "{}\n"); c.committed() }, nil, exitDone, true, "Commit the pins of the baselines", "git add "},
		{"the pins before the cut, and records that are refused", false, func(c *baselinedCheckout) { c.hold(pinsPath, "{}\n") }, []string{"--calibration", recordsIn(t, three(500_000)[:2]...)}, exitNoAnswer, false, "", ""},
		{"the pins before the cut, and three records", false, func(c *baselinedCheckout) { c.hold(pinsPath, "{}\n"); c.committed() }, []string{"--calibration", recordsIn(t, three(500_000)...)}, exitDone, true, "Commit the calibration and the pins", "git add "},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			c := newBaselinedCheckout(t)
			c.lookPath = func(string) (string, error) { return "", exec.ErrNotFound }
			c.onBranch()
			c.begin(nextName)
			right := c.read(pinsPath)
			if row.calibrated {
				c.calibrated(nextName)
			}
			c.committed()
			row.state(c)
			before, passed := c.changes(), c.git("rev-parse", "HEAD")
			code, stdout, stderr := c.run(row.args...)
			if code != row.code {
				t.Errorf("the run exited %d; want %d", code, row.code)
			}
			if strings.Contains(stdout, again) != row.writes {
				t.Errorf("the run says %q: %t; want %t", again, !row.writes, row.writes)
			}
			if row.code != exitDone {
				if after := c.changes(); !slices.Equal(after, before) {
					t.Errorf("a run that refuses its input changed the checkout from %q to %q", before, after)
				}
				return
			}
			if pins := c.read(pinsPath); pins != right {
				t.Errorf("the run left the pins\n%s\nwant\n%s", pins, right)
			}
			if first := firstStepLeft(stdout + stderr); !strings.HasPrefix(first, row.first) {
				t.Errorf("the first step is %q; want %q", first, row.first)
			}
			if row.commits == "" {
				return
			}
			_, stdout, _ = c.run()
			requireNoWords(t, stdout, again)
			if first := firstStepLeft(stdout); !strings.HasPrefix(first, row.first) {
				t.Errorf("while no commit holds the right pins, the first step of the next run is %q; want %q", first, row.first)
			}
			c.runLines(stdout, "git add ", "git commit ")
			c.requireUnchanged()
			if changed := c.git("diff", "--stat", passed, "HEAD", "--", pinsPath); changed == "" {
				t.Error("the printed lines left the right pins in no commit")
			}
		})
	}
}

func TestACommittedCalibrationThatCannotBeReadIsTakenBack(t *testing.T) {
	t.Parallel()
	c := newBaselinedCheckout(t)
	c.onBranch()
	c.begin(nextName)
	c.hold(calibration.Path, string(recordOf(nextOlder, 5, 900_000).Text()))
	c.committed()
	c.hold(calibration.Path, "<<<<<<< HEAD\n")
	_, stdout, _ := c.run()
	requireWords(t, stdout, "cannot be read", "Push a scratch branch")
	requireNoWords(t, stdout, "Take it back")

	c.calibrated(nextName)
	c.committed()
	record := c.read(calibration.Path)
	c.hold(calibration.Path, "<<<<<<< HEAD\n"+record+"=======\n"+record+">>>>>>> main\n")
	c.committed()
	c.stops(t, "cannot be read", c.losesGit, nil, []string{"git log"}, nil)
	code, stdout, _ := c.run()
	if code != exitDone {
		t.Errorf("the run exited %d; want %d", code, exitDone)
	}
	requireWords(t, stdout, "cannot be read", "Take it back", "Push a scratch branch")
	c.runLines(stdout, "git checkout ")
	if text := c.read(calibration.Path); text != record {
		t.Errorf("the printed line left the calibration\n%s\nwant\n%s", text, record)
	}
	_, stdout, _ = c.run()
	requireNoWords(t, stdout, "cannot be read")
	if first := firstStepLeft(stdout); !strings.HasPrefix(first, "Commit the calibration") {
		t.Errorf("with the calibration back, the first step is %q; want its commit", first)
	}
}

func TestACutInTheMiddleOfAMergeGoesOnAfterTheMerge(t *testing.T) {
	t.Parallel()
	const addEntry, commitCut = "Add a changelog entry", "Commit the new files"
	records := recordsIn(t, recordOf(nextName, 1, 400_000), recordOf(nextName, 2, 400_000), recordOf(nextName, 3, 400_000))
	for _, row := range []struct {
		name       string
		calibrated bool
		merge      func(c *baselinedCheckout)
		args       []string
		again      string
		code       int
		not        string
		changed    string
		then       string
	}{
		{
			name: "main has only a new migration", calibrated: true,
			merge: func(c *baselinedCheckout) {
				c.mainGets(crafted{newer: "select 3;\n"})
				c.merges("--no-commit")
			},
			args: []string{"--calibrate"}, again: " --calibrate", not: "git checkout --ours", then: addEntry,
		},
		{
			name: "main changed again what the merge brings, and no commit holds the cut",
			merge: func(c *baselinedCheckout) {
				c.mainGets(crafted{newer: "select 3;\n"})
				c.merges("--no-commit", "--no-ff")
				c.mainGets(crafted{newer: "select 4;\n"})
			},
			not: "git checkout --ours", then: commitCut,
		},
		{
			name: "main got an older baseline, so the pins and the calibration are in conflict", calibrated: true,
			merge: func(c *baselinedCheckout) {
				c.mainGetsBaseline(nextOther)
				c.merges()
			},
			changed: pinsPath, then: addEntry,
		},
		{
			name: "the run has the records of a calibration", calibrated: true,
			merge: func(c *baselinedCheckout) {
				c.mainGets(crafted{newer: "select 3;\n"})
				c.merges("--no-commit")
			},
			args: []string{"--calibration", records}, again: " --calibration '" + records + "'", code: exitNoAnswer, not: "git checkout --ours", then: addEntry,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			c := newBaselinedCheckout(t)
			if row.calibrated {
				c.calibratedCut()
			} else {
				c.onBranch()
				c.begin(nextName)
			}
			passed, record := c.git("rev-parse", "HEAD"), c.read(calibration.Path)
			row.merge(c)
			code, stdout, stderr := c.run(row.args...)
			if code != row.code {
				t.Errorf("the run exited %d; want %d", code, row.code)
			}
			requireWords(t, stdout, "A merge is not complete", calibration.CutCommand+row.again+"\n")
			requireNoWords(t, stdout+stderr, "git worktree")
			commands := []string{"git add " + pinsPath}
			if row.not != "" {
				requireNoWords(t, stdout, row.not)
			} else {
				commands = append([]string{"git checkout --ours"}, commands...)
			}
			c.runLines(stdout, commands...)
			if right := c.rightPins(); c.read(pinsPath) != right || c.read(calibration.Path) != record {
				t.Errorf("after the merge, the checkout holds the pins\n%s\nand the calibration\n%s\nwant\n%s\nand\n%s", c.read(pinsPath), c.read(calibration.Path), right, record)
			}
			_, stdout, _ = c.run()
			if first := firstStepLeft(stdout); !strings.HasPrefix(first, row.then) {
				t.Errorf("after the merge, the first step is %q; want %q", first, row.then)
			}
			if !row.calibrated {
				return
			}
			since := strings.ReplaceAll(stdout, "<commit>", passed)
			if commits := c.runLines(since, "git log --first-parent"); commits != "" {
				t.Errorf("after a merge alone, the printed line names the commits %q", commits)
			}
			if changed := c.runLines(since, "git diff --stat "+passed); (changed != "") != (row.changed != "") || !strings.Contains(changed, "history_pins.json") && row.changed != "" {
				t.Errorf("after the merge, the printed line shows the changes %q; want those of %q", changed, row.changed)
			}
		})
	}
}
