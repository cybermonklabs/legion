package main

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/cmd/coldmigration/calibration"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

func namesIn(set []pgmigrate.Migration) []string {
	names := make([]string, len(set))
	for i, m := range set {
		names[i] = m.Name
	}
	return names
}

const wholeA, wholeB, wholeC, wholeD, wholeNewest = "0001_a.up.sql", "0002_b.up.sql", "0004_c.up.sql", "0006_d.up.sql", "0005_baseline.up.sql"

func deletedTwice(repo *scratchRepo) (set, files crafted, from []string) {
	first := crafted{wholeA: "select 1;\n", wholeB: "select 2;\n"}
	root := repo.commit(first)
	second := crafted{"0003_baseline.up.sql": baselineBetween(repo.t, root, root, first), wholeC: "select 4;\n"}
	from = []string{root, repo.commit(second)}
	files = first.with(crafted{wholeC: second[wholeC]})
	return crafted{wholeNewest: baselineBetween(repo.t, root, from[1], files), wholeD: "select 6;\n"}, files, from
}

func TestTheWholeSetHoldsEachFileThatTheNewestBaselineNames(t *testing.T) {
	t.Parallel()
	repo := newScratchRepo(t)
	twice, files, from := deletedTwice(repo)
	withAll := repo.commit(files)
	withOneText := repo.commit(files.with(crafted{wholeB: "select 22;\n"}))
	lacksOne := repo.commit(files.without(wholeB))
	newestFrom := func(commit string) crafted {
		return crafted{wholeNewest: baselineBetween(t, withAll, commit, files), wholeD: twice[wholeD]}
	}
	for _, row := range []struct {
		name  string
		repo  string
		set   crafted
		from  []string
		fails []string
	}{
		{"the commit of the newest baseline holds the files", repo.dir, newestFrom(withAll), []string{withAll}, nil},
		{"one file is missing", repo.dir, files.with(newestFrom(withAll)).without(wholeC), []string{withAll}, nil},
		{"the commit of the newest baseline lacks files that its own newest baseline names", repo.dir, twice, from, nil},
		{"the commit of the newest baseline holds none of the missing files", repo.dir, twice.with(crafted{wholeC: files[wholeC]}), from[:1], nil},
		{"nothing is missing, and there is no repository", filepath.Join(t.TempDir(), "absent"), files.with(newestFrom(withAll)), nil, nil},
		{"the commit holds another text of a file", repo.dir, newestFrom(withOneText), nil, []string{wholeNewest, "pins the identity", wholeB}},
		{"no commit holds a file", repo.dir, newestFrom(lacksOne), nil, []string{wholeNewest, wholeB, lacksOne}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			whole, commits, err := wholeSet(context.Background(), row.repo, row.set.load(t), t.TempDir())
			if row.fails != nil {
				if err == nil || !inOrder(err.Error(), row.fails[0]) {
					t.Fatalf("the whole set ends with %v; want a refusal", err)
				}
				requireWords(t, err.Error(), row.fails...)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if names, want := namesIn(whole), []string{wholeA, wholeB, wholeC, wholeNewest, wholeD}; !slices.Equal(names, want) {
				t.Fatalf("the whole set holds %q; want %q", names, want)
			}
			if !slices.Equal(commits, row.from) {
				t.Errorf("the missing files come from the commits %q; want %q", commits, row.from)
			}
			for _, m := range whole {
				if text, covered := files[m.Name]; covered && m.SQL != text {
					t.Errorf("the whole set holds %s with the text %q; want %q", m.Name, m.SQL, text)
				}
			}
		})
	}
}

func TestThePrintedLinesFindAndShowAFileOfMainAndOfEachOlderCommit(t *testing.T) {
	t.Parallel()
	repo := newScratchRepo(t)
	twice, files, from := deletedTwice(repo)
	printed := linesThatFind([]string{repo.commit(twice), from[1], from[0]})
	for _, file := range []string{wholeA, wholeB, wholeC, wholeD} {
		text := files.with(twice)[file]
		repo.findsFile(printed, strings.TrimSuffix(text, "\n"), file, text)
	}
}

// Not parallel: it sets PATH, where the command finds git.
func TestTheWholeSetStopsAtACallOfGitThatFails(t *testing.T) {
	repo := newScratchRepo(t)
	twice, _, _ := deletedTwice(repo)
	set := twice.load(t)
	git := newCountedGit(t)
	var err error
	whole := func() { _, _, err = wholeSet(context.Background(), repo.dir, set, t.TempDir()) }
	calls := git.calls(0, whole)
	if err != nil || len(calls) < 2 {
		t.Fatalf("the whole set calls git with %q and ends with %v; want a read of two commits", calls, err)
	}
	for number, call := range calls {
		if git.calls(number+1, whole); err == nil || !strings.Contains(err.Error(), "example failure of git") {
			t.Errorf("where git %s fails, the whole set ends with %v; want the failure", call, err)
		}
	}
}

func TestTheLostMigrationsAreThoseThatMainDeletedAndNoBaselineNames(t *testing.T) {
	t.Parallel()
	const older, kept, lost, newest, renamed, passing = "0003_baseline.up.sql", "0005_kept.up.sql", "0006_lost.up.sql", "0007_baseline.up.sql", "0008_renamed.up.sql", "0009_passing.up.sql"
	const replaced, overwritten, restored, named = "0011_replaced.up.sql", "0012_overwritten.up.sql", "0013_restored.up.sql", "0014_baseline.up.sql"
	const first, twin, alone, late = "0015_first.up.sql", "0015_twin.up.sql", "0016_alone.up.sql", "0016_late.up.sql"
	const left, leftKeeper, leftTwice, leftTwiceKeeper = "0018_left.up.sql", "0018_keeper.up.sql", "0019_left_twice.up.sql", "0019_keeper.up.sql"
	repo := newScratchRepo(t)
	files := crafted{wholeA: "select 1;\n", wholeB: "select 2;\n"}
	from := repo.commit(files)
	full := files.with(crafted{
		older: baselineBetween(t, from, from, files.without(wholeB)), newest: baselineBetween(t, from, from, files),
		kept: "select 5;\n", lost: "select 6;\n", renamed: "select 7;\n", "0006_lost.down.sql": "select 6;\n",
		replaced: "select 11;\n", overwritten: "select 12;\n", restored: "select 14;\n", named: "select 15;\n",
		first: "select 16;\n", alone: "select 17;\n",
	})
	repo.commit(full)
	repo.commit(full.without(restored).with(crafted{"notes.up.sql": "select 9;\n"}))
	all := repo.commit(full.with(crafted{passing: "select 8;\n"}))
	both := full.with(crafted{
		twin: "select 18;\n", late: "select 19;\n",
		left: "select 20;\n", leftKeeper: "select 21;\n", leftTwice: "select 22;\n", leftTwiceKeeper: "select 23;\n",
	})
	repo.commit(both)
	repo.commit(both.without(leftKeeper, leftTwiceKeeper))
	repo.commit(both.without(leftKeeper))
	after := full.without(wholeA, older, lost, "0006_lost.down.sql", renamed, replaced, overwritten, named, alone).with(crafted{
		"0017_twin.up.sql": "select 18;\n", late: "select 19;\n", leftKeeper: "select 21;\n", leftTwiceKeeper: "select 23;\n",
		"0008_another_name.up.sql": full[renamed], "0010_same_text.up.sql": full[lost], "0012_other_work.up.sql": "select 13;\n",
		"0011_another_name.up.sql": "-- replaces: " + replaced + " sha256:" + pgmigrate.Checksum([]byte(full[replaced])) + "\n" + full[replaced],
	})
	for _, row := range []struct {
		name   string
		commit string
		set    crafted
		want   []string
	}{
		{"main deleted nothing", all, full.with(crafted{passing: "select 8;\n"}), nil},
		{"main deleted files", repo.commit(after), after, []string{lost, renamed, passing, overwritten, named, alone, left, leftTwice}},
	} {
		set := row.set.load(t)
		held, _ := pgmigrate.NewestBaseline(set)
		gone, err := lostMigrations(context.Background(), repo.dir, &trunk{commit: row.commit, set: set, newest: held})
		var got []string
		for _, file := range gone {
			got = append(got, file.Name)
		}
		if err != nil || !slices.Equal(got, row.want) {
			t.Errorf("where %s, the lost migrations are %q, %v; want %q", row.name, got, err, row.want)
		}
	}
}

func TestADeletedMigrationMayMoveWhereNoDatabaseRecordedIt(t *testing.T) {
	t.Parallel()
	const gone, other, movedGone, movedOther = "0012_gone.up.sql", "0012_other.up.sql", "0021_gone.up.sql", "0020_other.up.sql"
	const person, steps = "A person must decide", "main must get each of them back"
	goneText := "-- 0012 makes gone, as 0012_gone says.\ncreate table gone (id integer);\n"
	otherText := "create table other (id integer);\n"
	goneAt := func(number string) string { return strings.ReplaceAll(goneText, "0012", number) }
	repo := newScratchRepo(t)
	files := crafted{wholeA: "select 1;\n"}
	from := repo.commit(files)
	old := files.with(crafted{"0007_baseline.up.sql": baselineBetween(t, from, from, files)})
	repo.commit(old.with(crafted{gone: goneText}))
	then := repo.commit(old.with(crafted{other: otherText}))
	onGone, onOther, onMoved := crafted{gone: goneText}, crafted{other: otherText}, crafted{movedGone: goneAt("0021")}
	for _, row := range []struct {
		name                string
		now                 crafted
		production, staging crafted
		says, not           []string
	}{
		{name: "the other file is recorded, and the deleted one moved", now: onOther.with(onMoved), production: onOther},
		{name: "the deleted file is recorded and back, and the other one moved", now: onGone.with(crafted{movedOther: otherText}), production: onGone},
		{name: "neither is recorded, and the deleted one moved", now: onOther.with(onMoved)},
		{name: "neither is recorded, and the other one moved", now: onGone.with(crafted{movedOther: otherText})},
		{name: "a file that moved and still names its old number", now: onOther.with(crafted{movedGone: goneText})},
		{name: "neither is recorded, and the deleted one is gone", now: onOther, says: []string{"/" + gone + "\n", steps}, not: []string{person, "(recorded by"}},
		{name: "the other file is recorded, and the deleted one is gone", now: onOther, production: onOther, says: []string{"/" + gone + "\n", steps}, not: []string{person, "(recorded by"}},
		{name: "the deleted file is recorded, and the other one has its number", now: onOther, staging: onGone, says: []string{"/" + gone + " (recorded by staging)\n", steps}, not: []string{person}},
		{name: "the recorded file moved", now: onOther.with(onMoved), production: onGone, staging: onGone, says: []string{"/" + gone + " (recorded by production and staging)\n", steps, "delete the file with that number"}, not: []string{person}},
		{name: "each of the two is recorded in a database of its own", now: onOther, production: onGone, staging: onOther, says: []string{"/" + gone + " (recorded by production), and " + other + " (recorded by staging)\n", person}, not: []string{steps, "`-- replaces:`", "number of its own"}},
		{name: "the deleted file is recorded under its old number and under its new one", now: onOther.with(onMoved), production: onGone, staging: onMoved, says: []string{"/" + gone + " (recorded by production), and " + movedGone + " (recorded by staging)\n", person}, not: []string{steps}},
		{name: "the file that moved changed another byte", now: onOther.with(crafted{movedGone: strings.Replace(goneAt("0021"), "integer", "bigint", 1)}), production: onOther, says: []string{"/" + gone + "\n", steps}, not: []string{person, movedGone}},
	} {
		now := old.with(row.now)
		repo.git("checkout", "-q", "--detach", then)
		main := &trunk{commit: repo.commit(now), set: now.load(t)}
		main.newest, _ = pgmigrate.NewestBaseline(main.set)
		lost, err := lostMigrations(context.Background(), repo.dir, main)
		if err != nil || len(lost) != 1 {
			t.Fatalf("where %s, the deleted migrations are %v, %v; want one", row.name, lost, err)
		}
		err = refuseLost(lost, main.newest.Name, []deployed{recordsOf(t, "production", row.production), recordsOf(t, "staging", row.staging)})
		if row.says == nil {
			if err != nil {
				t.Errorf("where %s, the cut stops: %v", row.name, err)
			}
			continue
		}
		if err == nil {
			t.Errorf("where %s, the cut goes on", row.name)
			continue
		}
		t.Run(row.name, func(t *testing.T) {
			requireWords(t, err.Error(), row.says...)
			requireNoWords(t, err.Error(), row.not...)
		})
	}
}

func recordsOf(t *testing.T, name string, files crafted) deployed {
	t.Helper()
	if len(files) == 0 {
		return deployed{name: name}
	}
	return ranFiles(t, name, files, slices.Sorted(maps.Keys(files))...)
}

func TestTheReplayedFilesKeepTheNewestBaselineAndEachFileThroughTheCut(t *testing.T) {
	t.Parallel()
	const late, baseline, later = "0003_late.up.sql", "20261201000000_baseline.up.sql", "20261202000000_later.up.sql"
	files := crafted{wholeA: "select 1;\n", wholeC: "select 4;\n"}
	lacking := crafted{baseline: baselineOver(t, files, wholeA, wholeC), late: "select 3;\n", later: "select 5;\n"}
	for _, row := range []struct {
		name  string
		set   crafted
		cut   int
		want  []string
		fails string
	}{
		{"a cut that the newest baseline names", lacking, 4, []string{late, baseline}, ""},
		{"a cut below the highest version that the newest baseline names", lacking, 3, nil, "the cut 3 is below 4"},
		{"a cut at the lowest version that the newest baseline names", lacking, 1, nil, "the cut 1 is below 4"},
		{"a newer file with a higher number", lacking, 20261202000000, []string{late, baseline, later}, ""},
		{"a set whose one new file has a lower number", lacking.without(later), 4, []string{late, baseline}, ""},
		{"a set that holds the covered files", files.with(lacking), 4, []string{wholeA, late, wholeC, baseline}, ""},
		{"a cut that is the version of the baseline", lacking, 20261201000000, nil, "the cut 20261201000000 is no ordinary file's version"},
		{"a cut that nothing holds", lacking, 2, nil, "the cut 2 is no ordinary file's version"},
	} {
		replayed, err := replayedFiles(row.set.load(t), row.cut, cutVersion)
		if row.fails != "" {
			if err == nil || !strings.Contains(err.Error(), row.fails) {
				t.Errorf("%s: the answer is %q, %v; want the refusal %q", row.name, namesIn(replayed), err, row.fails)
			}
			continue
		}
		if names := namesIn(replayed); err != nil || !slices.Equal(names, row.want) {
			t.Errorf("%s: the replay takes %q, %v; want %q", row.name, names, err, row.want)
		}
	}
}

func sameButForTheSource(t *testing.T, text, source, want, wantSource string) {
	t.Helper()
	const from = "\n-- pgmigrate:from "
	got := strings.Split(strings.Replace(text, from+source+"\n", from+wantSource+"\n", 1), "\n")
	for i, line := range strings.Split(want, "\n") {
		if i >= len(got) || got[i] != line {
			t.Errorf("the baseline from %s has %d lines, and its line %d is %q; want %q, as in the baseline from %s", source, len(got), i+1, got[min(i, len(got)-1)], line, wantSource)
			return
		}
	}
	if len(text) != len(want) {
		t.Errorf("the baseline from %s has %d bytes; want %d, as the baseline from %s", source, len(text), len(want), wantSource)
	}
}

func TestACutWithoutTheCoveredFilesIsTheSame(t *testing.T) {
	t.Parallel()
	server := testServer(t)
	roles := scratchRoles(t, server, "reader", "app")
	set, lists := rightsSet(roles[0], roles[1])
	set["0008_stamps.up.sql"] = "create table stamp_t (id integer primary key, at timestamptz not null default now());\ninsert into stamp_t (id) values (1);\n"
	const edited = "0001_objects.up.sql"
	repo := newScratchRepo(t)
	c := cutTwice(t, repo, server, set, crafted{
		edited:                         "-- replaces: " + edited + " sha256:" + pgmigrate.Checksum([]byte(set[edited])) + "\n" + set[edited] + "-- an accepted comment edit\n",
		"20261202000000_newest.up.sql": "create table newest (id integer primary key, at timestamptz not null default now());\ninsert into newest (id) values (1);\nrevoke all on newest from " + roles[1] + ";\n",
	}, lists, lists)
	release, withAll := repo.git("rev-list", "--max-parents=0", "HEAD"), repo.git("rev-parse", "HEAD")
	lacking := c.set
	for name := range set {
		lacking = lacking.without(name)
	}
	without := repo.commit(lacking)
	repo.setMain(without)
	text, err := cutBaseline(context.Background(), &testLog{t: t}, cutInputs{noWait: true, server: server, repo: repo.dir, from: without, release: release, cut: highestOf(t, lacking), version: cutVersion, lists: lists})
	if err != nil {
		t.Fatalf("the cut without the covered files: %v", err)
	}
	sameButForTheSource(t, text, without, c.text, withAll)

	head, err := craftedHead(t, lacking.with(crafted{baselineName(cutVersion): text}))()
	if err != nil {
		t.Fatal(err)
	}
	newest, _ := pgmigrate.NewestBaseline(head.migrations)
	p := &proof{log: &testLog{t: t}, server: server, repo: repo.dir, head: head, lists: lists, scratch: t.TempDir(), sources: &sourceBuilds{dir: t.TempDir()}}
	if findings, err := p.prove(context.Background(), []pgmigrate.Migration{newest}); err != nil || len(findings) > 0 {
		t.Errorf("the proof of the cut without the covered files ends with %v and the findings:%s", err, findingsOf(findings))
	}

	p.scratch = t.TempDir()
	ofAGoneFile := lineOf(t, text, "REVOKE", "later", "public", roles[1])
	damaged := lacking.with(crafted{baselineName(cutVersion): strings.Replace(text, ofAGoneFile, "", 1)})
	findings, err := p.history(context.Background(), migration(t, damaged.load(t), baselineName(cutVersion)))
	if err != nil || len(findings) != 2 || !hasFinding(findings, "rights", everyRole, "public.later") || !hasFinding(findings, "rights", roles[1], "public.later") {
		t.Errorf("without the revoke on public.later, the proof ends with %v and the findings:%s\nwant two, on the rights of PUBLIC and of %s on that table", err, findingsOf(findings), roles[1])
	}
}

func (r *scratchRepo) withMainAt(t *testing.T, commit string) *scratchRepo {
	t.Helper()
	own := &scratchRepo{t: t, dir: r.dir, origin: filepath.Join(t.TempDir(), "origin.git")}
	own.git("init", "-q", "--bare", "-b", "main", own.origin)
	own.git("push", "-q", own.origin, commit+":refs/heads/main", "refs/tags/*:refs/tags/*")
	return own.clone()
}

func TestACutRunsInEachStateOfMain(t *testing.T) {
	t.Parallel()
	first, ran, source := newFirstCut(t)
	const oldest = "20261115000000_baseline.up.sql"
	ran[oldest] = baselineBetween(t, source, source, crafted{nextA: ran[nextA]})
	late := crafted{nextLate: "create table next_late (id integer primary key);\n"}
	lacking := ran.without(nextA, nextB, oldest)
	withAll := first.commit(ran)
	mainHoldsAll := first.commit(ran.with(late))
	mainLacksThem := first.commit(lacking.with(late))
	without := first.sideCommit(withAll, lacking)
	first.git("checkout", "-q", "side")
	sourceLacksThem := first.commit(lacking.with(late))
	first.deploys(ran)
	read, err := os.ReadFile(first.recorded)
	if err != nil {
		t.Fatal(err)
	}
	rows := string(read)
	sumOfB := pgmigrate.Checksum([]byte(ran[nextB]))
	rowOfB := lineOf(t, rows, nextB)
	foreign := strings.Replace(rowOfB, sumOfB, strings.Repeat("0", 64), 1)

	type outcome struct{ source, text string }
	states := []struct {
		name, main, source string
		got                outcome
	}{
		{name: "main and the source commit hold the covered files", main: mainHoldsAll, source: withAll},
		{name: "the source commit holds the covered files, and main lacks them", main: mainLacksThem, source: withAll},
		{name: "main and the source commit lack the covered files", main: sourceLacksThem, source: without},
	}
	var cuts sync.WaitGroup
	for i := range states {
		state := &states[i]
		cuts.Go(func() {
			t.Run(state.name, func(t *testing.T) {
				c := &cutCheckout{scratchRepo: first.withMainAt(t, state.main), server: first.server}
				const replays = "the replays and the proof start now"
				if state.main == mainLacksThem {
					for _, bad := range []struct{ rows, says string }{
						{strings.Replace(rows, rowOfB, "", 1), "production did not run " + nextB},
						{strings.Replace(rows, rowOfB, foreign, 1), "production records " + nextB},
					} {
						code, stdout, _ := c.run("--database-url", c.server, "--recorded", "production="+writeRecorded(t, bad.rows))
						if code != exitFinding {
							t.Errorf("with the rows of a bad database, the cut exited %d; want %d", code, exitFinding)
						}
						requireWords(t, stdout, bad.says)
						requireNoWords(t, stdout, replays)
						c.requireUnchanged()
					}
				}
				code, stdout, _ := c.run("--database-url", c.server, "--recorded", "production="+first.recorded)
				if code != exitDone {
					t.Fatalf("the cut exited %d; want %d", code, exitDone)
				}
				requireWords(t, stdout, replays, "the source: "+state.source, "the new baseline covers 3 files, through version 20261202000000", "it adds 1 files to the 2 that", "1 files of main stay outside")
				requireNoWords(t, stdout, migrationsPath+"/"+nextA, migrationsPath+"/"+nextB, "changed a statement")
				text, err := os.ReadFile(filepath.Join(c.dir, filepath.FromSlash(migrationsPath), nextName))
				if err != nil {
					t.Fatal(err)
				}
				state.got = outcome{source: state.source, text: string(text)}
			})
		})
	}
	cuts.Wait()
	want := states[0].got
	for _, state := range states[1:] {
		if want.text != "" && state.got.text != "" {
			sameButForTheSource(t, state.got.text, state.got.source, want.text, want.source)
		}
	}
}

func TestTheLaterRunsOfACutTakeTheRowsAsPrintedWhereMainMovedAMigration(t *testing.T) {
	t.Parallel()
	c := newCutCheckout(t, nil)
	const gone, moved, taken = "20261205000000_gone.up.sql", "20261206000000_gone.up.sql", "20261205000000_other.up.sql"
	text := "-- 20261205000000 makes gone.\ncreate table gone (id integer primary key);\n"
	c.commit(c.set.with(crafted{gone: text}))
	c.setMain(c.commit(c.set.with(crafted{taken: "create table other (id integer primary key);\n", moved: strings.ReplaceAll(text, "20261205", "20261206")})))
	code, cut, _ := c.run("--database-url", c.server, "--recorded", "production="+c.recorded)
	if code != exitDone {
		t.Fatalf("the cut exited %d; want %d", code, exitDone)
	}
	requireWords(t, cut, "keep those files until the cut is on main")
	requireNoWords(t, cut, "remove them:\n     rm -r")
	c.runLines(cut, "git add ", "reads=")
	asPrinted := func(text, flag string) (int, string) {
		t.Helper()
		_, rest, found := strings.Cut(text, " "+calibration.CutCommand+" --recorded ")
		if flag != "" && found {
			_, rest, found = strings.Cut(rest, " "+calibration.CutCommand+" --recorded ")
		}
		if !found {
			t.Fatalf("the output prints no later run with its rows")
		}
		rest, _, _ = strings.Cut(rest, "\n")
		words, err := c.shell(t.TempDir(), "records="+flag+"\nset -- --recorded "+strings.TrimSuffix(rest, " &&")+"\nprintf '%s\\n' \"$@\"\n")
		if err != nil {
			t.Fatalf("the printed run %q is no command: %v\n%s", rest, err, words)
		}
		code, stdout, _ := c.run(strings.Split(strings.TrimSuffix(words, "\n"), "\n")...)
		return code, stdout
	}
	code, steps := asPrinted(cut, "")
	if code != exitDone {
		t.Errorf("the run that step 3 prints exited %d; want %d", code, exitDone)
	}
	requireWords(t, steps, "1. This step is done")
	code, last := asPrinted(steps, recordsIn(t, recordOf(nextName, 1, 500_000), recordOf(nextName, 2, 500_000), recordOf(nextName, 3, 500_000)))
	if code != exitDone {
		t.Errorf("the run that step 4 prints exited %d; want %d", code, exitDone)
	}
	requireWords(t, last, "The checkout holds the new baseline and its calibration", calibration.CutCommand+" --recorded 'production="+c.recorded+"'")
}

func TestACutStopsAtAMigrationThatMainLost(t *testing.T) {
	t.Parallel()
	c := newBaselinedCheckout(t)
	c.server = testServer(t)
	c.mainGets(crafted{newer: "select 3;\n"})
	var rows strings.Builder
	for _, row := range ranFiles(t, "production", c.set, nextA, nextB, nextOlder, newer).rows {
		_, _ = fmt.Fprintf(&rows, "%d\t%s\t%s\t%s\n", row.Version, row.Identity.Name, row.Identity.Checksum, row.Applied)
	}
	c.set = c.set.without(nextA, nextB, newer)
	c.mainGets(crafted{nextC: "select 4;\n"})
	c.git("pull", "-q", "origin", "main")
	code, stdout, stderr := c.run("--database-url", c.server, "--recorded", "production="+writeRecorded(t, rows.String()))
	if code != exitNoAnswer {
		t.Errorf("the cut exited %d; want %d", code, exitNoAnswer)
	}
	requireWords(t, stderr, "main deleted these migrations", migrationsPath+"/"+newer, "main must get each of them back")
	requireNoWords(t, stdout+stderr, nextA, nextB, "the source: ", "the replays")
	c.requireUnchanged()
}
