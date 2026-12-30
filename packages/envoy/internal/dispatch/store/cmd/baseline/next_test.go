package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/cmd/coldmigration/calibration"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

const (
	nextOlder = "20261201000000_baseline.up.sql"
	nextA     = "0001_a.up.sql"
	nextB     = "0002_b.up.sql"
	nextC     = "20261202000000_c.up.sql"
	nextLate  = "20261130000000_late.up.sql"
	nextName  = "20261210000000_baseline.up.sql"

	nextRunner = "example-runner"
)

const nextStoreBuild = "go_test(\n    name = \"store_test\",\n    shards = 7,  # keep\n)\n"

const nextWorkflow = "jobs:\n  calibrate:\n    strategy:\n      matrix:\n        runner: [" + nextRunner + "]\n        run: [1, 2, 3]\n"

type cutCheckout struct {
	*scratchRepo
	server    string
	set       crafted
	ranInFull string
	recorded  string
}

func (r *scratchRepo) hold(name, text string) {
	r.t.Helper()
	file := filepath.Join(r.dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(text), 0o644); err != nil {
		r.t.Fatal(err)
	}
}

func (c *cutCheckout) cloneOf(origin *cutCheckout, args ...string) {
	c.t.Helper()
	origin.git(append(append([]string{"clone", "-q"}, args...), "file://"+origin.dir, c.dir)...)
}

func newCutCheckout(t *testing.T, more crafted) *cutCheckout {
	t.Helper()
	server := testServer(t)
	repo := newScratchRepo(t)
	repo.hold(pinsPath, "{}\n")
	repo.hold(calibration.Path, string(recordOf(nextOlder, 1, 1_000_000).Text()))
	repo.hold(workflowPath, nextWorkflow)
	repo.hold(storeBuildPath, nextStoreBuild)
	first := crafted{
		nextA: "create table next_a (id integer primary key, made_at timestamptz not null default now());\ninsert into next_a (id) values (2), (1);\n",
		nextB: "create table next_b (id integer primary key);\n",
	}
	source := repo.commit(first)
	repo.git("tag", "legion-envoy-v1.0.0")
	repo.setMain(source)
	older, err := cutBaseline(context.Background(), &testLog{t: t}, cutInputs{server: server, repo: repo.dir, from: source, release: source, cut: 2, version: 20261201000000})
	if err != nil {
		t.Fatal(err)
	}
	ran := first.with(crafted{nextOlder: older, nextC: "create index next_a_made_at on next_a (made_at);\n"}).with(more)
	ranInFull := repo.commit(ran)
	tip := ran.with(crafted{nextLate: "create table next_late (id integer primary key);\n"})
	repo.setMain(repo.commit(tip))
	repo.git("tag", "legion-envoy-v1.1.0")
	return &cutCheckout{scratchRepo: repo, server: server, set: tip, ranInFull: ranInFull, recorded: copyOfVersions(t, migrated(t, server, ran))}
}

func copyOfVersions(t *testing.T, database testdb.Scratch) string {
	t.Helper()
	ctx := context.Background()
	conn, err := testdb.Connect(ctx, urlFlag, database.URL())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	var copied bytes.Buffer
	if _, err := conn.PgConn().CopyTo(ctx, &copied, recordedQuery); err != nil {
		t.Fatal(err)
	}
	return writeRecorded(t, copied.String())
}

func writeRecorded(t *testing.T, text string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "recorded.tsv")
	if err := os.WriteFile(file, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	return file
}

func (c *cutCheckout) run(args ...string) (int, string, string) {
	c.t.Helper()
	return c.runOn("template0", args...)
}

func (c *cutCheckout) runOn(template string, args ...string) (int, string, string) {
	c.t.Helper()
	var stdout, stderr bytes.Buffer
	next := &nextCut{stdout: &stdout, stderr: &stderr, template: template, now: func() time.Time { return time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC) }}
	code := next.run(append([]string{"--repo", c.dir}, args...))
	c.t.Logf("baseline cut %q exited %d\nstdout:\n%sstderr:\n%s", args, code, stdout.String(), stderr.String())
	return code, stdout.String(), stderr.String()
}

func (c *cutCheckout) changes() []string {
	c.t.Helper()
	if status := c.git("status", "--porcelain", "--untracked-files=all"); status != "" {
		return strings.Split(status, "\n")
	}
	return nil
}

func (c *cutCheckout) requireUnchanged() {
	c.t.Helper()
	if changes := c.changes(); len(changes) > 0 {
		c.t.Errorf("the run changed the checkout: %q", changes)
	}
}

func recordOf(baseline string, job int, setBlocks int64) calibration.Record {
	return calibration.Record{
		Baseline: baseline,
		Commit:   strings.Repeat("c", 40),
		Job:      fmt.Sprintf("https://example.com/job/%d", job),
		Runner:   nextRunner,
		Race:     true,
		Set:      calibration.Migration{Files: 2, Time: 4 * time.Second, Blocks: setBlocks},
		Replay:   calibration.Migration{Files: 9, Time: 12 * time.Second, Blocks: 900_000},
		Newest:   calibration.Migration{Files: 3, Time: 6 * time.Second, Blocks: 300_000},
	}
}

func recordsIn(t *testing.T, records ...calibration.Record) string {
	t.Helper()
	dir := t.TempDir()
	for i, record := range records {
		run := filepath.Join(dir, fmt.Sprintf("cold-migration-calibration-%d", i+1))
		if err := os.Mkdir(run, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(run, "calibration.json"), record.Text(), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func requireWords(t *testing.T, text string, words ...string) {
	t.Helper()
	for _, w := range words {
		if !strings.Contains(text, w) {
			t.Errorf("the output does not hold %q", w)
		}
	}
}

func requireNoWords(t *testing.T, text string, words ...string) {
	t.Helper()
	for _, w := range words {
		if strings.Contains(text, w) {
			t.Errorf("the output holds %q", w)
		}
	}
}

func (c *cutCheckout) goesOn(says, not []string, args ...string) {
	c.t.Helper()
	code, stdout, _ := c.run(args...)
	if code != exitDone {
		c.t.Errorf("the run that goes on exited %d; want %d", code, exitDone)
	}
	requireWords(c.t, stdout, says...)
	requireNoWords(c.t, stdout, not...)
}

func TestOneCommandLeavesAProvenBaselineAndGoesOnFromTheCheckout(t *testing.T) {
	t.Parallel()
	c := newCutCheckout(t, nil)
	first := c.git("rev-list", "--max-parents=0", "HEAD")

	rows, err := os.ReadFile(c.recorded)
	if err != nil {
		t.Fatal(err)
	}
	foreign := strings.Repeat("0", 64)
	staging := writeRecorded(t, string(rows)+"20261130000000\t"+nextLate+"\t"+foreign+"\t"+foreign+"\n")
	code, stdout, _ := c.run("--database-url", c.server, "--recorded", "production="+c.recorded, "--recorded", "staging="+staging)
	if code != exitDone {
		t.Fatalf("the cut exited %d; want %d", code, exitDone)
	}
	before, _, _ := strings.Cut(stdout, "cut: read the set of ")
	if strings.Contains(stdout, "CREATE TABLE") || !strings.Contains(stdout, "schema: ok") {
		t.Error("a cut whose proof holds prints more of the proof than its verdicts, or not all of them")
	}
	requireWords(t, before, "staging records "+nextLate, foreign, "adds 1 files to the 2 ", "1 files of main stay outside", first+", legion-envoy-v1.0.0")
	want := []string{"M " + pinsPath, "?? " + migrationsPath + "/" + nextName}
	if changes := c.changes(); !slices.Equal(changes, want) {
		t.Errorf("the cut changed %q; want %q", changes, want)
	}
	text, err := os.ReadFile(filepath.Join(c.dir, filepath.FromSlash(migrationsPath), nextName))
	if err != nil {
		t.Fatal(err)
	}
	baseline := migration(t, c.set.with(crafted{nextName: string(text)}).load(t), nextName).Baseline
	var covers []string
	for _, covered := range baseline.Covers {
		covers = append(covers, covered.Identity.Name)
	}
	if baseline.From != c.ranInFull || baseline.Release != first || !slices.Equal(covers, []string{nextA, nextB, nextC}) {
		t.Errorf("the baseline is from %s, release %s, over %q; want %s, its newest release %s, and every file but the late one", baseline.From, baseline.Release, covers, c.ranInFull, first)
	}
	digest := func(commit string) string {
		archive := exec.Command("git", "-c", "tar.umask=0002", "archive", "--format=tar", commit, "--", "packages/envoy")
		archive.Dir = c.dir
		out, err := archive.Output()
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(out)
		return hex.EncodeToString(sum[:])
	}
	written, err := os.ReadFile(filepath.Join(c.dir, filepath.FromSlash(pinsPath)))
	if err != nil {
		t.Fatal(err)
	}
	var pins historyPins
	if err := json.Unmarshal(written, &pins); err != nil {
		t.Fatal(err)
	}
	oldest, source := historyPin{Commit: first, SHA256: digest(first)}, historyPin{Commit: c.ranInFull, SHA256: digest(c.ranInFull)}
	if pins.Main != c.ranInFull || pins.Depth != 2 || pins.Release != oldest || !slices.Equal(pins.Sources, []historyPin{oldest, source}) {
		t.Errorf("the pins are %+v", pins)
	}

	const (
		makeBranch   = "git switch --create"
		commitCut    = "git add " + migrationsPath + "/" + nextName
		pushScratch  = "git worktree add"
		readScratch  = "git ls-remote origin refs/heads/20261210000000_baseline-cold-migration-calibration"
		commitRecord = "git add " + calibration.Path
		addEntry     = "> \"$entry\""
		tests        = "bazel test"
	)
	requireWords(t, stdout, makeBranch, commitCut, `-m "The databases: production (4 rows), staging (5 rows). `, readScratch, pushScratch)
	c.goesOn([]string{makeBranch, commitCut, readScratch}, nil)
	c.git("switch", "-q", "--create", "next-baseline")
	c.goesOn([]string{commitCut}, []string{makeBranch})
	c.git("add", pinsPath)
	c.git("commit", "-q", "-m", "the pins alone")
	c.goesOn([]string{commitCut}, nil)
	c.git("add", "-A")
	c.git("commit", "-q", "-m", "the cut")
	c.goesOn([]string{nextName, readScratch, pushScratch, "--calibration"}, []string{makeBranch, commitCut, commitRecord, tests})
	c.requireUnchanged()

	raceless, faster, otherCommit := recordOf(nextName, 1, 500_000), recordOf(nextName, 1, 500_000), recordOf(nextName, 3, 500_000)
	raceless.Race, faster.Runner, otherCommit.Commit = false, "faster-runner", strings.Repeat("d", 40)
	for _, row := range []struct {
		name    string
		records []calibration.Record
		says    []string
	}{
		{"records of the older baseline", []calibration.Record{recordOf(nextOlder, 1, 500_000), recordOf(nextOlder, 2, 500_000), recordOf(nextOlder, 3, 500_000)}, []string{nextOlder, nextName}},
		{"two records", []calibration.Record{recordOf(nextName, 1, 500_000), recordOf(nextName, 2, 500_000)}, []string{"2 records"}},
		{"one job three times", []calibration.Record{recordOf(nextName, 1, 500_000), recordOf(nextName, 1, 500_000), recordOf(nextName, 1, 500_000)}, []string{"1 jobs"}},
		{"a binary without the race detector", []calibration.Record{raceless, recordOf(nextName, 2, 500_000), recordOf(nextName, 3, 500_000)}, []string{"race detector"}},
		{"records of two commits", []calibration.Record{recordOf(nextName, 1, 500_000), recordOf(nextName, 2, 500_000), otherCommit}, []string{"two commits", otherCommit.Commit}},
		{"another runner class", []calibration.Record{faster, recordOf(nextName, 2, 500_000), recordOf(nextName, 3, 500_000)}, []string{"faster-runner", nextRunner}},
	} {
		code, _, stderr := c.run("--calibration", recordsIn(t, row.records...))
		if code != exitNoAnswer {
			t.Errorf("%s: the run exited %d; want %d", row.name, code, exitNoAnswer)
		}
		requireWords(t, stderr, row.says...)
		c.requireUnchanged()
	}

	full := recordOf(nextName, 1, 1_000_000)
	full.Set.Time = 12 * time.Second
	c.hold(calibration.Path, string(full.Text()))
	c.goesOn([]string{"git checkout origin/main -- " + pinsPath}, []string{commitRecord, addEntry, tests, "gh pr create"})
	c.git("checkout", "-q", "HEAD", "--", calibration.Path)

	lowest := recordOf(nextName, 2, 400_000)
	code, stdout, _ = c.run("--calibration", recordsIn(t, recordOf(nextName, 1, 500_000), lowest, recordOf(nextName, 3, 450_000)))
	if code != exitDone {
		t.Errorf("the run with three records exited %d; want %d", code, exitDone)
	}
	recorded, err := os.ReadFile(filepath.Join(c.dir, filepath.FromSlash(calibration.Path)))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(recorded, lowest.Text()) {
		t.Errorf("the calibration in force is\n%s\nwant the record with the lowest 20 s figure\n%s", recorded, lowest.Text())
	}
	requireWords(t, stdout, "400000 blocks", nextOlder, "1000000 blocks", "main has no change to a statement", commitRecord, addEntry, tests, "seq 2 7", "a baseline of 3 migrations")
	requireNoWords(t, stdout, pushScratch, commitCut)
	c.git("add", "-A")
	c.git("commit", "-q", "-m", "the calibration")
	c.git("switch", "-q", "--detach")
	c.goesOn([]string{makeBranch, addEntry, tests}, []string{commitCut, commitRecord})
	c.goesOn([]string{makeBranch, readScratch}, []string{commitCut}, "--calibrate")
	c.git("switch", "-q", "next-baseline")
	c.goesOn([]string{addEntry, tests}, []string{makeBranch, commitRecord})
	c.goesOn([]string{readScratch, pushScratch, calibration.CutCommand + " --calibrate"}, []string{makeBranch, commitCut, tests}, "--calibrate")
	const entry = entriesPath + "/EXAMPLE-1-Changed-20261210-000000.yaml"
	c.hold(entriesPath+"/EXAMPLE-1-Fixed-20261210-000000.yaml", "kind: Fixed\nbody: 'Another change.'\n")
	c.git("add", "-A")
	c.git("commit", "-q", "-m", "another entry")
	c.goesOn([]string{addEntry}, nil)
	c.hold(entry, "kind: Changed\nbody: 'An empty database starts from a newer baseline.'\n")
	c.git("add", "-A")
	c.git("commit", "-q", "-m", "the entry")
	const choices = "each edit of " + choicesPath
	c.goesOn([]string{entry, tests}, []string{addEntry, commitRecord, choices})
	c.hold(choicesPath, "package main\n")
	c.git("add", "-A")
	c.git("commit", "-q", "-m", "a decision on a statement")
	c.goesOn([]string{choices}, nil)

	c.git("checkout", "-q", "-b", "moved", "origin/main")
	replaces := func(name string) string {
		return "-- replaces: " + name + " sha256:" + pgmigrate.Checksum([]byte(c.set[name])) + "\n"
	}
	edited := c.set.with(crafted{
		nextA: replaces(nextA) + strings.Replace(c.set[nextA], "create table next_a (", "create table next_a ( -- a comment\n  ", 1),
		nextB: replaces(nextB) + "create table next_b (id bigint primary key);\n",
	})
	moved := c.commit(edited)
	c.git("checkout", "-q", "next-baseline")
	c.setMain(moved)
	code, stdout, _ = c.run()
	if code != exitDone {
		t.Errorf("the last run exited %d; want %d", code, exitDone)
	}
	requireWords(t, stdout, migrationsPath+"/"+nextB, "only comments in 1 other files", "bazel test")
	requireNoWords(t, stdout, nextA, nextC)
	c.requireUnchanged()
}

func TestACutThatFailsItsProofChangesNoFile(t *testing.T) {
	t.Parallel()
	c := newCutCheckout(t, nil)
	fresh := "if exists (select from schema_migrations where name = '" + nextName + "') then"
	for _, row := range []struct {
		name, late string
		code       int
		says       []string
	}{
		{"a file that gives an empty database another table", "do $$ begin " + fresh + " create table only_when_fresh (id integer); end if; end $$;\n", exitFinding, []string{"schema: FAILED", "only_when_fresh", "Correct that migration on main", "run this command again"}},
		{"a file that fails on an upgraded database", "do $$ begin " + fresh + " return; end if; raise exception 'only an empty database takes this'; end $$;\n", exitFinding, []string{"the upgrade", "migration: FAILED", "only an empty database takes this", "20261130000001_late.up.sql", "Correct that migration on main", "run this command again"}},
	} {
		c.setMain(c.commit(c.set.with(crafted{"20261130000001_late.up.sql": row.late})))
		code, stdout, stderr := c.run("--database-url", c.server, "--recorded", "production="+c.recorded)
		if code != row.code {
			t.Errorf("%s: the cut exited %d; want %d", row.name, code, row.code)
		}
		requireWords(t, stdout+stderr, append(row.says, "o file of the checkout changed")...)
		_, kept, _ := strings.Cut(stdout, "The baseline that failed is ")
		kept = strings.TrimSpace(kept)
		if _, err := os.Stat(kept); err != nil {
			t.Fatalf("%s: the run names no baseline to read: %v", row.name, err)
		}
		if err := os.RemoveAll(filepath.Dir(filepath.Dir(kept))); err != nil {
			t.Fatal(err)
		}
		c.requireUnchanged()
	}
}

func newBaselinedCheckout(t *testing.T) *cutCheckout {
	t.Helper()
	c := &cutCheckout{scratchRepo: newScratchRepo(t)}
	source := c.commit(crafted{nextA: "select 1;\n"})
	c.set = crafted{nextA: "select 1;\n", nextOlder: baselineOver(t, crafted{nextA: "select 1;\n"}, nextA)}
	c.set[nextOlder] = strings.ReplaceAll(c.set[nextOlder], strings.Repeat("a", 40), source)
	c.hold(calibration.Path, string(recordOf(nextOlder, 1, 1_000_000).Text()))
	c.hold(workflowPath, nextWorkflow)
	c.setMain(c.commit(c.set))
	return c
}

func TestAShallowCloneNamesEveryInputThatTheRunLacks(t *testing.T) {
	t.Parallel()
	origin := newBaselinedCheckout(t)
	c := &cutCheckout{scratchRepo: &scratchRepo{t: t, dir: filepath.Join(t.TempDir(), "clone")}}
	c.cloneOf(origin, "--depth", "1", "--branch", "main")
	for _, row := range []struct {
		name      string
		says, not []string
		args      []string
	}{
		{"a new cut", []string{"1. The checkout does not hold the whole history of main", "git fetch --unshallow --tags", "2. --database-url", "3. --recorded"}, []string{"no release tag"}, nil},
		{"a calibration alone", []string{"1. The checkout does not hold the whole history of main"}, []string{"2. ", "--database-url", "--recorded"}, []string{"--calibrate"}},
	} {
		code, _, stderr := c.run(row.args...)
		if code != exitNoAnswer {
			t.Errorf("%s: the run exited %d; want %d", row.name, code, exitNoAnswer)
		}
		requireWords(t, stderr, row.says...)
		requireNoWords(t, stderr, row.not...)
	}
	c.hold(migrationsPath+"/"+nextName, baselineOver(t, crafted{nextA: "select 1;\n"}, nextA))
	code, _, stderr := c.run()
	if code != exitNoAnswer {
		t.Errorf("a cut that goes on: the run exited %d; want %d", code, exitNoAnswer)
	}
	requireWords(t, stderr, "1. The checkout does not hold the whole history of main")
	requireNoWords(t, stderr, "2. ", "--database-url", "--recorded")
}

func TestTheCountOfTheStoresShardsIsReadOnce(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, build string
		shards      int
	}{
		{"one count", nextStoreBuild, 7},
		{"no count", "go_test(\n    name = \"store_test\",\n)\n", 0},
		{"two counts", nextStoreBuild + strings.Replace(nextStoreBuild, "7", "3", 1), 0},
	} {
		file := filepath.Join(t.TempDir(), "BUILD.bazel")
		if err := os.WriteFile(file, []byte(row.build), 0o644); err != nil {
			t.Fatal(err)
		}
		if shards, err := storeShards(file); shards != row.shards || (err == nil) != (row.shards > 0) {
			t.Errorf("%s: the store has %d shards, %v; want %d", row.name, shards, err, row.shards)
		}
	}
}

func (c *cutCheckout) runLines(text string, commands ...string) {
	c.t.Helper()
	for _, command := range commands {
		_, line, found := strings.Cut(text, "\n     "+command)
		if !found {
			c.t.Fatalf("the output prints no line that starts with %q", command)
		}
		line, _, _ = strings.Cut(line, "\n")
		c.git(strings.Fields(strings.TrimPrefix(command, "git ") + line)...)
	}
}

func TestACloneOfOneBranchGoesOnWithItsCutAndReadsTheTipOfMain(t *testing.T) {
	t.Parallel()
	origin := newBaselinedCheckout(t)
	origin.git("switch", "-q", "--create", "next-baseline")
	begun := origin.set.with(crafted{nextName: strings.ReplaceAll(baselineOver(t, crafted{nextA: "select 1;\n"}, nextA), strings.Repeat("a", 40), origin.git("rev-list", "--max-parents=0", "HEAD"))})
	origin.hold(calibration.Path, string(recordOf(nextName, 1, 500_000).Text()))
	origin.hold(storeBuildPath, nextStoreBuild)
	origin.commit(begun)
	origin.git("switch", "-q", "main")
	for _, depth := range [][]string{nil, {"--depth", "1"}} {
		t.Run(strings.Join(append([]string{"clone"}, depth...), " "), func(t *testing.T) {
			c := &cutCheckout{scratchRepo: &scratchRepo{t: t, dir: filepath.Join(t.TempDir(), "clone")}}
			c.cloneOf(origin, append([]string{"--single-branch", "--branch", "next-baseline"}, depth...)...)
			code, _, stderr := c.run()
			if code != exitNoAnswer {
				t.Errorf("without main, the run exited %d; want %d", code, exitNoAnswer)
			}
			requireWords(t, stderr, "an earlier session started, do only this step")
			c.runLines(stderr, "git fetch")
			code, stdout, _ := c.run()
			if code != exitDone {
				t.Fatalf("after the printed fetch, the run exited %d; want %d", code, exitDone)
			}
			requireWords(t, stdout, "main has no change to a statement", origin.git("rev-parse", "--short=12", "main"))

			before := origin.git("rev-parse", "main")
			origin.commit(origin.set.with(crafted{nextA: "-- replaces: " + nextA + " sha256:" + pgmigrate.Checksum([]byte(origin.set[nextA])) + "\nselect 2;\n"}))
			c.runLines(stdout, "git fetch", "git merge")
			c.goesOn([]string{migrationsPath + "/" + nextA, origin.git("rev-parse", "--short=12", "main")}, []string{"main has no change to a statement"})
			origin.git("reset", "-q", "--hard", before)
		})
	}
}

func TestTheVersionOfANewBaselineIsAboveEachOtherOne(t *testing.T) {
	t.Parallel()
	c := &nextCut{now: func() time.Time { return time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC) }}
	for highest, want := range map[int]int{
		2:              20261210000000,
		20261209235959: 20261210000000,
		20261210000000: 20261210000001,
		20261231235959: 20270101000000,
	} {
		if version := c.version([]pgmigrate.Migration{{Version: 1}, {Version: highest}}); version != want {
			t.Errorf("after version %d, the new baseline has version %d; want %d", highest, version, want)
		}
	}
}

func TestAServerThatCannotMakeTheBytesOfABaselineIsRefused(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		server   serverFacts
		problems []string
	}{
		{"PostgreSQL 18 with the collation of libc", serverFacts{18, "UTF8", "en_US.utf8", "c"}, nil},
		{"another spelling of the collation", serverFacts{18, "UTF8", "en_US.UTF-8", "c"}, nil},
		{"PostgreSQL 17", serverFacts{17, "UTF8", "en_US.utf8", "c"}, []string{"PostgreSQL 17"}},
		{"another encoding", serverFacts{18, "SQL_ASCII", "en_US.utf8", "c"}, []string{"SQL_ASCII"}},
		{"another provider", serverFacts{18, "UTF8", "en_US.utf8", "i"}, []string{`"i"`}},
		{"an older server with another collation", serverFacts{17, "UTF8", "C", "c"}, []string{"PostgreSQL 17", "collation C"}},
	} {
		problems := row.server.problems("template0")
		if len(problems) != len(row.problems) {
			t.Errorf("%s: the problems are %q; want %d", row.name, problems, len(row.problems))
			continue
		}
		for i, words := range row.problems {
			requireWords(t, problems[i], words)
		}
	}
}

func TestACalibrationAloneTakesTheRecordsOfTheNewestBaseline(t *testing.T) {
	t.Parallel()
	c := newBaselinedCheckout(t)

	code, stdout, _ := c.run("--calibrate")
	if code != exitDone {
		t.Errorf("without records, the run exited %d; want %d", code, exitDone)
	}
	requireWords(t, stdout, nextOlder, "gh run download", "--calibration")
	requireNoWords(t, stdout, "undo")
	c.requireUnchanged()

	lowest := recordOf(nextOlder, 3, 500_000)
	code, stdout, _ = c.run("--calibration", recordsIn(t, recordOf(nextOlder, 2, 600_000), lowest, recordOf(nextOlder, 4, 600_000)))
	if code != exitDone {
		t.Errorf("with three records, the run exited %d; want %d", code, exitDone)
	}
	if recorded, err := os.ReadFile(filepath.Join(c.dir, filepath.FromSlash(calibration.Path))); err != nil || !bytes.Equal(recorded, lowest.Text()) {
		t.Errorf("the calibration in force is %q, %v; want the record with the lowest 20 s figure", recorded, err)
	}
	requireWords(t, stdout, "500000 blocks", calibration.Path)
	if want := []string{"M " + calibration.Path}; !slices.Equal(c.changes(), want) {
		t.Errorf("the run changed %q; want %q", c.changes(), want)
	}
}

func TestACutThatCannotFinishSaysWhyAndChangesNoFile(t *testing.T) {
	t.Parallel()
	c := newCutCheckout(t, crafted{"20261202000001_owner.up.sql": "alter default privileges revoke all on tables from public;\n"})
	rows, err := os.ReadFile(c.recorded)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.SplitAfter(string(rows), "\n")
	withC := slices.DeleteFunc(slices.Clone(lines), func(line string) bool { return strings.Contains(line, nextC) || strings.Contains(line, "_owner") })
	other := testDatabase(t, c.server).Name + "_c"
	execOn(t, c.server, "create database "+other+" template template0 locale 'C'")
	t.Cleanup(func() { execOn(t, c.server, "drop database "+other) })
	server, production := []string{"--database-url", c.server}, []string{"--recorded", "production=" + c.recorded}

	for _, row := range []struct {
		name     string
		template string
		args     []string
		code     int
		says     []string
	}{
		{"no input", "", nil, exitNoAnswer, []string{"1. --database-url", "2. --recorded", recordedQuery, "dev-postgres.sh"}},
		{"no server", "", production, exitNoAnswer, []string{"1. --database-url"}},
		{"no database", "", server, exitNoAnswer, []string{"1. --recorded", recordedQuery}},
		{"a server that does not answer", "", append([]string{"--database-url", "postgres://user:canary-word@127.0.0.1:1/none"}, production...), exitNoAnswer, []string{"1. --database-url", "connection refused"}},
		{"another collation", other, append(slices.Clone(server), production...), exitNoAnswer, []string{"1. --database-url", "collation C", "en_US.utf8", "dev-postgres.sh", "initdb"}},
		{"a file with a line of another form", "", append(slices.Clone(server), "--recorded", "production="+writeRecorded(t, "1\t0001_a.up.sql\n")), exitNoAnswer, []string{"the file of production", "2 fields", recordedQuery}},
		{"an empty file", "", append(slices.Clone(server), "--recorded", "production="+writeRecorded(t, "")), exitNoAnswer, []string{"the file of production", "no row"}},
		{"a file with no name", "", append(slices.Clone(server), "--recorded", c.recorded), exitNoAnswer, []string{"--recorded number 1", "<name>=<file>"}},
		{"two files with one name", "", append(append(slices.Clone(server), production...), production...), exitNoAnswer, []string{"two --recorded flags have the name production"}},
		{"a database that lacks a covered file", "", append(append(slices.Clone(server), production...), "--recorded", "staging="+writeRecorded(t, strings.Join(slices.DeleteFunc(slices.Clone(lines), func(line string) bool { return strings.Contains(line, nextB) }), ""))), exitFinding, []string{"staging", nextB, nextOlder, "deploy"}},
		{"nothing newer than the newest baseline", "", append(slices.Clone(server), "--recorded", "production="+writeRecorded(t, strings.Join(withC, ""))), exitFinding, []string{"no more files", nextOlder, "deploy"}},
		{"a statement that no cut takes", "", append(slices.Clone(server), production...), exitNoAnswer, []string{"20261202000001_owner.up.sql", "carried", "guards", "varying.go"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			run := *c
			repo := *c.scratchRepo
			repo.t, run.scratchRepo = t, &repo
			template := row.template
			if template == "" {
				template = "template0"
			}
			code, stdout, stderr := run.runOn(template, row.args...)
			if code != row.code {
				t.Errorf("the run exited %d; want %d", code, row.code)
			}
			requireWords(t, stdout+stderr, row.says...)
			requireNoWords(t, stdout+stderr, "canary-word")
			run.requireUnchanged()
		})
	}

	t.Run("no release in the history of main", func(t *testing.T) {
		c.git("tag", "--delete", "legion-envoy-v1.0.0", "legion-envoy-v1.1.0")
		code, _, stderr := c.run(append(slices.Clone(server), production...)...)
		if code != exitNoAnswer {
			t.Errorf("the run exited %d; want %d", code, exitNoAnswer)
		}
		requireWords(t, stderr, "1. The history of main holds no release", "git fetch --tags")
		c.requireUnchanged()
	})
	t.Run("a server that cannot create an extension of the migrations", func(t *testing.T) {
		before := c.git("rev-parse", "refs/remotes/origin/main")
		c.setMain(c.sideCommit("HEAD", c.set.with(crafted{"20261203000000_more.up.sql": "-- create extension commented;\nCREATE EXTENSION IF NOT EXISTS example_absent;\n"})))
		code, _, stderr := c.run(append(slices.Clone(server), production...)...)
		c.setMain(strings.TrimSpace(before))
		c.git("branch", "-D", "side")
		if code != exitNoAnswer {
			t.Errorf("the run exited %d; want %d", code, exitNoAnswer)
		}
		requireWords(t, stderr, ". --database-url", "example_absent", "initdb")
		requireNoWords(t, stderr, "commented")
		c.requireUnchanged()
	})
	t.Run("a checkout behind main", func(t *testing.T) {
		c.setMain(c.sideCommit("HEAD", c.set.with(crafted{"20261203000000_more.up.sql": "select 1;\n"})))
		code, _, stderr := c.run(append(slices.Clone(server), production...)...)
		if code != exitNoAnswer {
			t.Errorf("the run exited %d; want %d", code, exitNoAnswer)
		}
		requireWords(t, stderr, "different files is 1", "20261203000000_more.up.sql", "git switch --create")
		c.requireUnchanged()
	})
	t.Run("no main", func(t *testing.T) {
		c.git("update-ref", "-d", "refs/remotes/origin/main")
		code, _, stderr := c.run()
		if code != exitNoAnswer {
			t.Errorf("the run exited %d; want %d", code, exitNoAnswer)
		}
		requireWords(t, stderr, "1. The checkout does not hold the whole history of main", "2. --database-url", "3. --recorded")
	})
}
