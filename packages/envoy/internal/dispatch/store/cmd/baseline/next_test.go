package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/cmd/coldmigration/calibration"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/testexec"
)

const (
	nextOlder = "20261201000000_baseline.up.sql"
	nextA     = "0001_a.up.sql"
	nextB     = "0002_b.up.sql"
	nextC     = "20261202000000_c.up.sql"
	nextLate  = "20261130000000_late.up.sql"
	nextName  = "20261210000000_baseline.up.sql"

	nextRunner    = "example-runner"
	nextProcessor = "Example CPU @ 2.70GHz"
)

const nextStoreBuild = "go_test(\n    name = \"store_test\",\n    shards = 7,  # keep\n)\n"

const nextWorkflow = "jobs:\n  calibrate:\n    strategy:\n      matrix:\n        runner: [" + nextRunner + "]\n        run: [1, 2, 3]\n"

type cutCheckout struct {
	*scratchRepo
	server    string
	set       crafted
	ranInFull string
	recorded  string
	lookPath  func(program string) (string, error)
	at        string
	do        func()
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
	repo.commit(tip)
	repo.git("tag", "legion-envoy-v1.1.0")
	repo.setMain("HEAD")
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
	stdout, stderr := watched{at: c.at, do: c.do}, bytes.Buffer{}
	next := &nextCut{stdout: &stdout, stderr: &stderr, template: template, now: func() time.Time { return time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC) }, lookPath: c.lookPath}
	if c.lookPath == nil {
		next.lookPath = exec.LookPath
	}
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
		Baseline:  baseline,
		Commit:    strings.Repeat("c", 40),
		Job:       fmt.Sprintf("https://example.com/job/%d", job),
		Runner:    nextRunner,
		Processor: nextProcessor,
		Race:      true,
		Set:       calibration.Migration{Files: 2, Time: 4 * time.Second, Blocks: setBlocks},
		Replay:    calibration.Migration{Files: 9, Time: 12 * time.Second, Blocks: 900_000},
		Newest:    calibration.Migration{Files: 3, Time: 6 * time.Second, Blocks: 300_000},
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

const (
	makeBranchLine   = "git switch --create"
	commitCutLine    = "1. Commit the new files"
	pushScratchLine  = "git worktree add --detach \"$scratch\" HEAD"
	readScratchLine  = "git ls-remote origin refs/heads/\"20261210000000_baseline-$(git rev-parse --short=12 HEAD)-cold-migration-calibration\""
	commitRecordLine = "git add " + migrationsPath + "/" + nextName + " " + commandDir + " " + calibration.Path
	addEntryLine     = "> \"$entry\""
	runTestsLine     = "bazel test"
)

func TestOneCommandLeavesAProvenBaselineAndGoesOnFromTheCheckout(t *testing.T) {
	t.Parallel()
	c := newCutCheckout(t, nil)
	first := c.git("rev-list", "--max-parents=0", "HEAD")

	rows, err := os.ReadFile(c.recorded)
	if err != nil {
		t.Fatal(err)
	}
	foreign := strings.Repeat("0", 64)
	staging := writeRecorded(t, strings.Replace(string(rows), "20261201000000\t", "20261130000000\t"+nextLate+"\t"+foreign+"\t"+foreign+"\n20261201000000\t", 1))
	code, stdout, _ := c.run("--database-url", c.server, "--recorded", "production="+c.recorded, "--recorded", "staging="+staging)
	if code != exitDone {
		t.Fatalf("the cut exited %d; want %d", code, exitDone)
	}
	before, _, _ := strings.Cut(stdout, "cut: read the set of ")
	if strings.Contains(stdout, "CREATE TABLE") || !strings.Contains(stdout, "schema: ok") {
		t.Error("a cut whose proof holds prints more of the proof than its verdicts, or not all of them")
	}
	requireNoWords(t, stdout, "hold the same rows", calibration.CutCommand+" --calibrate\n")
	if !inOrder(before, "cut: main is at ", "cut: staging records "+nextLate, "before any deploy", "the databases that you named") {
		t.Error("the row that a file does not accept does not come first")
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

	requireWords(t, stdout, makeBranchLine, commitCutLine, readScratchLine, pushScratchLine)
	if commit, remove := strings.Index(stdout, commitCutLine), strings.Index(stdout, "/next-baseline-server\"/data stop"); remove < commit {
		t.Errorf("the run says at %d to remove the server and the rows, and at %d to commit the cut that needs them", remove, commit)
	}
	c.goesOn([]string{makeBranchLine, commitCutLine, readScratchLine}, nil)
	c.git("switch", "-q", "--create", "next-baseline")
	c.goesOn([]string{commitCutLine}, []string{makeBranchLine})
	c.git("add", pinsPath)
	c.git("commit", "-q", "-m", "the pins alone")
	c.goesOn([]string{commitCutLine}, nil)
	c.git("add", "-A")
	c.git("commit", "-q", "-m", "the cut")
	c.goesOn([]string{nextName, readScratchLine, pushScratchLine, "--calibration"}, []string{makeBranchLine, commitCutLine, commitRecordLine, runTestsLine})
	c.requireUnchanged()
	c.hold(choicesPath, "package main\n")
	c.goesOn([]string{"1. Commit the pins", "git add " + path.Dir(choicesPath) + "\n"}, []string{commitCutLine})
	if err := os.Remove(filepath.Join(c.dir, filepath.FromSlash(choicesPath))); err != nil {
		t.Fatal(err)
	}
	c.goesOn([]string{commitRecordLine, "a baseline of 3 migrations"}, []string{commitCutLine, pushScratchLine}, "--calibration", recordsIn(t, recordOf(nextName, 1, 500_000), recordOf(nextName, 2, 400_000), recordOf(nextName, 3, 450_000)))
}

func TestTheNextStepsOfACutFollowItsCalibration(t *testing.T) {
	t.Parallel()
	c := newBaselinedCheckout(t)
	more := covered.with(crafted{nextC: "select 3;\n"})
	c.setMain(c.commit(c.set.with(more)))
	c.onBranch()
	c.hold(migrationsPath+"/"+nextName, c.baselineFrom(c.git("rev-parse", "HEAD"), more))
	c.hold(pinsPath, c.rightPins())
	c.committed()
	raceless, faster, otherCommit := recordOf(nextName, 1, 500_000), recordOf(nextName, 1, 500_000), recordOf(nextName, 3, 500_000)
	raceless.Race, faster.Runner, otherCommit.Commit = false, "faster-runner", strings.Repeat("d", 40)
	for _, row := range []struct {
		name    string
		records []calibration.Record
		says    []string
	}{
		{"records of the older baseline", []calibration.Record{recordOf(nextOlder, 1, 500_000), recordOf(nextOlder, 2, 500_000), recordOf(nextOlder, 3, 500_000)}, []string{nextOlder, nextName}},
		{"two records", []calibration.Record{recordOf(nextName, 1, 500_000), recordOf(nextName, 2, 500_000)}, []string{"2 records"}},
		{"four records of three jobs", []calibration.Record{recordOf(nextName, 1, 500_000), recordOf(nextName, 2, 500_000), recordOf(nextName, 3, 500_000), recordOf(nextName, 3, 500_000)}, []string{"4 records of 3 jobs"}},
		{"one job three times", []calibration.Record{recordOf(nextName, 1, 500_000), recordOf(nextName, 1, 500_000), recordOf(nextName, 1, 500_000)}, []string{"3 records of 1 jobs"}},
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

	three := func(blocks int64) []calibration.Record {
		return []calibration.Record{recordOf(nextName, 1, blocks), recordOf(nextName, 2, blocks), recordOf(nextName, 3, blocks)}
	}
	unreadable, notARecord := recordsIn(t, three(500_000)...), recordsIn(t, three(500_000)...)
	if err := os.WriteFile(filepath.Join(notARecord, "notes.txt"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(unreadable, "cold-migration-calibration-2", "calibration.json"), []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name string
		args []string
		says []string
	}{
		{"a record that cannot be read", []string{"--calibration", unreadable}, []string{"cold-migration-calibration-2", "names no baseline", readScratchLine}},
		{"a file beside the records", []string{"--calibration", notARecord}, []string{"the record in notes.txt", "not a directory", readScratchLine}},
		{"no such directory", []string{"--calibration", filepath.Join(unreadable, "absent")}, []string{"no such file", readScratchLine}},
		{"an empty directory", []string{"--calibration", t.TempDir()}, []string{"0 records of 0 jobs", readScratchLine}},
		{"both flags of a calibration", []string{"--calibrate", "--calibration", recordsIn(t, three(500_000)...)}, []string{"--calibrate", "--calibration", "one of them"}},
	} {
		code, _, stderr := c.run(row.args...)
		if code != exitNoAnswer {
			t.Errorf("%s: the run exited %d; want %d", row.name, code, exitNoAnswer)
		}
		requireWords(t, stderr, row.says...)
		c.requireUnchanged()
	}
	sound := string(recordOf(nextName, 1, 500_000).Text())
	for name, text := range map[string]string{
		"conflict marks":   "<<<<<<< HEAD\n" + sound + "=======\n" + sound + ">>>>>>> main\n",
		"a field too much": strings.Replace(sound, "{", "{\n  \"extra\": 1,", 1),
		"a value too few":  strings.Replace(sound, nextName, "", 1),
	} {
		c.hold(calibration.Path, text)
		t.Logf("the recorded calibration has %s", name)
		c.goesOn([]string{calibration.Path + " cannot be read, so it counts as no calibration", readScratchLine, pushScratchLine}, []string{addEntryLine, runTestsLine, "Take it back"})
	}
	if code, _, _ := c.run("--calibration", recordsIn(t, three(500_000)...)); code != exitDone {
		t.Errorf("with three right records in place of a calibration that cannot be read, the run exited %d; want %d", code, exitDone)
	}
	if text, err := os.ReadFile(filepath.Join(c.dir, filepath.FromSlash(calibration.Path))); err != nil || string(text) != sound {
		t.Errorf("the run left the calibration %q, %v", text, err)
	}
	c.git("checkout", "-q", "HEAD", "--", calibration.Path)

	full := recordOf(nextName, 1, 1_000_000)
	full.Set.Time = 12 * time.Second
	c.hold(calibration.Path, string(full.Text()))
	c.goesOn([]string{"rm -f " + migrationsPath + "/" + nextName}, []string{commitRecordLine, addEntryLine, runTestsLine, "gh pr create"})
	c.git("checkout", "-q", "HEAD", "--", calibration.Path)

	lowest, unnamed := recordOf(nextName, 5, 400_000), recordOf(nextName, 6, 500_000)
	lowest.Processor, unnamed.Processor = "Slower CPU", ""
	code, stdout, _ := c.run("--calibration", recordsIn(t, recordOf(nextName, 1, 500_000), recordOf(nextName, 2, 450_000), recordOf(nextName, 3, 450_000), recordOf(nextName, 4, 450_000), lowest, unnamed))
	if code != exitDone {
		t.Errorf("the run with six records exited %d; want %d", code, exitDone)
	}
	requireWords(t, stdout, "job/1 on "+nextProcessor, "job/5 on Slower CPU", "job/6 on a processor that its record does not name")
	recorded, err := os.ReadFile(filepath.Join(c.dir, filepath.FromSlash(calibration.Path)))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(recorded, lowest.Text()) {
		t.Errorf("the calibration in force is\n%s\nwant the record with the lowest 20 s figure\n%s", recorded, lowest.Text())
	}
	requireWords(t, stdout, "400000 blocks", nextOlder, "1000000 blocks", commitRecordLine, addEntryLine, runTestsLine, "seq 2 7", "a baseline of 3 migrations")
	requireNoWords(t, stdout, pushScratchLine, commitCutLine)
	c.git("add", "-A")
	c.git("commit", "-q", "-m", "the calibration")
	c.git("switch", "-q", "--detach")
	c.goesOn([]string{makeBranchLine, addEntryLine, runTestsLine}, []string{commitCutLine, commitRecordLine})
	c.goesOn([]string{makeBranchLine, readScratchLine}, []string{commitCutLine}, "--calibrate")
	c.git("switch", "-q", "next-baseline")
	c.goesOn([]string{addEntryLine, runTestsLine}, []string{makeBranchLine, commitRecordLine})
	c.goesOn([]string{readScratchLine, pushScratchLine, calibration.CutCommand + " --calibrate"}, []string{makeBranchLine, commitCutLine, runTestsLine}, "--calibrate")
	const entry = entriesPath + "/EXAMPLE-1-Changed-20261210-000000.yaml"
	c.hold(entriesPath+"/EXAMPLE-1-Fixed-20261210-000000.yaml", "kind: Fixed\nbody: 'Another change.'\n")
	c.git("add", "-A")
	c.git("commit", "-q", "-m", "another entry")
	c.goesOn([]string{addEntryLine}, nil)
	c.hold(entry, "kind: Changed\nbody: 'An empty database starts from a newer baseline.'\n")
	c.git("add", "-A")
	c.git("commit", "-q", "-m", "the entry")
	const choices = "each edit of " + choicesPath
	c.goesOn([]string{entry, runTestsLine}, []string{addEntryLine, commitRecordLine, choices})
	c.hold(choicesPath, "package main\n")
	c.git("add", "-A")
	c.git("commit", "-q", "-m", "a decision on a statement")
	c.goesOn([]string{choices}, nil)
}

const whereFresh = "if exists (select from schema_migrations where name = '" + nextName + "') then"

func failsItsProof(t *testing.T, late string, says ...string) {
	t.Helper()
	c := newCutCheckout(t, nil)
	c.setMain(c.commit(c.set.with(crafted{"20261130000001_late.up.sql": late})))
	code, stdout, stderr := c.run("--database-url", c.server, "--recorded", "production="+c.recorded)
	if code != exitFinding {
		t.Errorf("the cut exited %d; want %d", code, exitFinding)
	}
	requireWords(t, stdout+stderr, append(says, "o file of the checkout changed")...)
	_, kept, _ := strings.Cut(stdout, "The baseline that failed is ")
	kept = strings.TrimSpace(kept)
	if _, err := os.Stat(kept); err != nil {
		t.Fatalf("the run names no baseline to read: %v", err)
	}
	if err := os.RemoveAll(filepath.Dir(filepath.Dir(kept))); err != nil {
		t.Fatal(err)
	}
	c.requireUnchanged()
}

func TestACutThatFailsItsProofChangesNoFile(t *testing.T) {
	t.Parallel()
	failsItsProof(t, "do $$ begin "+whereFresh+" create table only_when_fresh (id integer); end if; end $$;\n", "schema: FAILED", "only_when_fresh", "Correct that migration on main", "Step 1 of the list that follows the cut commits it", "Run this command again")
}

func TestACutWhoseUpgradeFailsInItsProofChangesNoFile(t *testing.T) {
	t.Parallel()
	failsItsProof(t, "do $$ begin "+whereFresh+" return; end if; raise exception 'only an empty database takes this'; end $$;\n", "the upgrade", "migration: FAILED", "only an empty database takes this", "20261130000001_late.up.sql", "Correct that migration on main", "Step 1 of the list that follows the cut commits it", "Run this command again")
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
		{"PostgreSQL 18 with the collation of libc", serverFacts{18, "UTF8", "en_US.utf8", "c", true}, nil},
		{"another spelling of the collation", serverFacts{18, "UTF8", "en_US.UTF-8", "c", true}, nil},
		{"PostgreSQL 17", serverFacts{17, "UTF8", "en_US.utf8", "c", true}, []string{"PostgreSQL 17"}},
		{"another encoding", serverFacts{18, "SQL_ASCII", "en_US.utf8", "c", true}, []string{"SQL_ASCII"}},
		{"another provider", serverFacts{18, "UTF8", "en_US.utf8", "i", true}, []string{`"i"`}},
		{"a login that is not a superuser", serverFacts{18, "UTF8", "en_US.utf8", "c", false}, []string{"superuser"}},
		{"an older server with another collation", serverFacts{17, "UTF8", "C", "c", true}, []string{"PostgreSQL 17", "collation C"}},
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

func TestTheServerNeedsEachExtensionThatAFileMakes(t *testing.T) {
	t.Parallel()
	extensions := extensionsOf([]pgmigrate.Migration{
		{SQL: "-- create extension of_a_comment;\ncreate extension if not exists first;\n"},
		{SQL: "select 1;\nCREATE EXTENSION second;\ncreate extension first with schema public;\n"},
		{SQL: "drop extension third;\n"},
	})
	if want := []string{"first", "second"}; !slices.Equal(extensions, want) {
		t.Errorf("the files make the extensions %q; want %q", extensions, want)
	}
}

func TestTheClientProgramsAreOfPostgres18(t *testing.T) {
	t.Parallel()
	programs := map[string]string{
		"18":        "echo 'pg_dump (PostgreSQL) 18.7'",
		"18 Ubuntu": "echo 'pg_dump (PostgreSQL) 18.7 (Ubuntu 18.7-1.pgdg24.04+1)'",
		"18 beta":   "echo 'psql (PostgreSQL) 18beta1'",
		"17":        "echo 'pg_dump (PostgreSQL) 17.10'",
		"19":        "echo 'pg_dump (PostgreSQL) 19.1'",
		"silent":    "true",
		"wrapper":   "echo 'install postgresql-client'",
		"fails":     "echo 'pg_dump (PostgreSQL) 18.7'; exit 3",
	}
	dir := t.TempDir()
	for name, script := range programs {
		if err := testexec.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	names := []string{"pg_dump", "pg_restore", "psql"}
	for _, row := range []struct {
		installed []string
		says      []string
	}{
		{[]string{"18", "18 Ubuntu", "18 beta"}, nil},
		{[]string{"", "18", ""}, []string{"pg_dump is not on PATH", "psql is not on PATH"}},
		{[]string{"18", "", "18"}, []string{"pg_restore is not on PATH"}},
		{[]string{"17", "18", "18"}, []string{`pg_dump is "pg_dump (PostgreSQL) 17.10"`}},
		{[]string{"18", "19", "17"}, []string{`pg_restore is "pg_dump (PostgreSQL) 19.1"`, `psql is "pg_dump (PostgreSQL) 17.10"`}},
		{[]string{"silent", "18", "wrapper"}, []string{`pg_dump gives no version. It printed ""`, `psql gives no version. It printed "install postgresql-client"`}},
		{[]string{"18", "fails", "18"}, []string{"pg_restore gives no version", "exit status 3"}},
	} {
		lookPath := func(program string) (string, error) {
			if name := row.installed[slices.Index(names, program)]; name != "" {
				return filepath.Join(dir, name), nil
			}
			return "", exec.ErrNotFound
		}
		problems := (&nextCut{lookPath: lookPath}).programProblems(context.Background())
		if text := strings.Join(problems, "\n"); !inOrder(text, row.says...) || (len(problems) == 0) != (row.says == nil) {
			t.Errorf("with %q, the problems are %q; want %q", row.installed, problems, row.says)
		}
	}
}

func TestACalibrationAloneTakesTheRecordsOfTheNewestBaseline(t *testing.T) {
	t.Parallel()
	c := newBaselinedCheckout(t)

	code, stdout, _ := c.run("--calibrate", "--recorded", "production=/none")
	requireWords(t, stdout, "this step does not use --database-url or --recorded")
	if code != exitDone {
		t.Errorf("without records, the run exited %d; want %d", code, exitDone)
	}
	requireWords(t, stdout, "The baseline "+nextOlder, "gh run download", "--calibration")
	requireNoWords(t, stdout, "undo", "pg_ctl", "Until the checkout holds")
	c.requireUnchanged()

	code, stdout, stderr := c.run("--calibration", recordsIn(t, recordOf(nextOlder, 1, 500_000)))
	if code != exitNoAnswer {
		t.Errorf("with one record, the run exited %d; want %d", code, exitNoAnswer)
	}
	requireNoWords(t, stdout, "holds the new calibration")
	requireWords(t, stderr, calibration.CutCommand+" --calibrate\n")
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
	requireNoWords(t, stdout, "a new cut is due")
	if want := []string{"M " + calibration.Path}; !slices.Equal(c.changes(), want) {
		t.Errorf("the run changed %q; want %q", c.changes(), want)
	}

	var slow []calibration.Record
	for job := range 3 {
		record := recordOf(nextOlder, job, 500_000)
		record.Set.Time = 13 * time.Second
		slow = append(slow, record)
	}
	_, stdout, _ = c.run("--calibration", recordsIn(t, slow...))
	requireWords(t, stdout, "a new cut is due")
}

func serverAs(t *testing.T, server, rights string) string {
	t.Helper()
	parsed, err := url.Parse(server)
	if err != nil {
		t.Fatal(err)
	}
	name := testDatabase(t, server).Name + "_login"
	execOn(t, server, "create role "+name+" login password 'example' "+rights)
	t.Cleanup(func() { execOn(t, server, "drop role "+name) })
	parsed.User = url.UserPassword(name, "example")
	return parsed.String()
}

type refusal struct {
	name     string
	template string
	args     []string
	code     int
	says     []string
	not      string
}

func newRefusingCheckout(t *testing.T) *cutCheckout {
	t.Helper()
	return newCutCheckout(t, crafted{
		"20261202000001_owner.up.sql": "alter default privileges revoke all on tables from public;\n",
		dumpedBlocks[0].file:          "do $$ begin grant select on next_a to current_user; end $$;\n",
	})
}

func (c *cutCheckout) refusesEach(t *testing.T, rows ...refusal) {
	t.Helper()
	for _, row := range rows {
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
			if requireWords(t, stdout+stderr, row.says...); !inOrder(stdout+stderr, row.says...) {
				t.Errorf("the output does not hold %q in this order", row.says)
			}
			requireNoWords(t, stdout+stderr, "canary-word", dumpedBlocks[0].file, "   .\n")
			if row.not != "" {
				requireNoWords(t, stdout+stderr, row.not)
			}
			run.requireUnchanged()
		})
	}
}

func TestACutThatCannotFinishSaysWhyAndChangesNoFile(t *testing.T) {
	t.Parallel()
	c := newRefusingCheckout(t)
	other := testDatabase(t, c.server).Name + "_c"
	execOn(t, c.server, "create database "+other+" template template0 locale 'C'")
	t.Cleanup(func() { execOn(t, c.server, "drop database "+other) })
	server, production := []string{"--database-url", c.server}, []string{"--recorded", "production=" + c.recorded}

	c.refusesEach(t,
		refusal{"no input", "", nil, exitNoAnswer, []string{"1. --database-url", "dev-postgres.sh", "2. --recorded", recordedQuery}, ""},
		refusal{"no server", "", production, exitNoAnswer, []string{"1. --database-url"}, "postgresql://"},
		refusal{"no database", "", server, exitNoAnswer, []string{"1. --recorded", recordedQuery}, ""},
		refusal{"a server that does not answer", "", append([]string{"--database-url", "postgres://user:canary-word@127.0.0.1:1/none"}, production...), exitNoAnswer, []string{"1. --database-url", "connection refused"}, ""},
		refusal{"a login that is not a superuser", "", append([]string{"--database-url", serverAs(t, c.server, "nosuperuser createdb")}, production...), exitNoAnswer, []string{"1. --database-url", "is not a superuser", "initdb"}, "replays and the proof start"},
		refusal{"a login that cannot make a database", "", append([]string{"--database-url", serverAs(t, c.server, "nosuperuser nocreatedb")}, production...), exitNoAnswer, []string{"1. --database-url", "is not a superuser", "permission denied to create database"}, "replays and the proof start"},
		refusal{"a text that is no URL", "", append([]string{"--database-url", "canary-word"}, production...), exitNoAnswer, []string{"1. --database-url"}, "connect"},
		refusal{"a server that lacks the template", "absent", c.inputs(c.server), exitNoAnswer, []string{"1. --database-url", "read what the server is"}, "does not exist"},
		refusal{"another collation", other, c.inputs(c.server), exitNoAnswer, []string{"1. --database-url", "collation C", "en_US.utf8", "dev-postgres.sh", "initdb"}, ""},
		refusal{"a statement that no cut takes", "", c.inputs(c.server), exitNoAnswer, []string{"20261202000001_owner.up.sql", "carried", "guards", "varying.go"}, ""},
	)

	t.Run("a client program of another version, and two that are absent", func(t *testing.T) {
		older := filepath.Join(t.TempDir(), "pg_dump")
		if err := testexec.WriteFile(older, []byte("#!/bin/sh\necho 'pg_dump (PostgreSQL) 17.5'\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		c.lookPath = func(program string) (string, error) {
			if program == "pg_dump" {
				return older, nil
			}
			return "", exec.ErrNotFound
		}
		code, stdout, stderr := c.run(c.inputs(c.server)...)
		c.lookPath = nil
		if code != exitNoAnswer {
			t.Errorf("the run exited %d; want %d", code, exitNoAnswer)
		}
		requireWords(t, stderr, "1. The replays and the proof use the client programs", `pg_dump is "pg_dump (PostgreSQL) 17.5", not of PostgreSQL 18`, "pg_restore is not on PATH", "psql is not on PATH")
		requireNoWords(t, stdout, "replays and the proof start")
		c.requireUnchanged()
	})
	t.Run("a checkout whose migrations do not load", func(t *testing.T) {
		c.hold(migrationsPath+"/"+nextB, "create table next_b (id bigint primary key);\n")
		code, _, stderr := c.run(c.inputs(c.server)...)
		if code != exitNoAnswer {
			t.Errorf("the run exited %d; want %d", code, exitNoAnswer)
		}
		requireWords(t, stderr, nextB, "Start again in a new checkout")
		c.git("checkout", "-q", "--", migrationsPath+"/"+nextB)
		c.requireUnchanged()
	})
	t.Run("no release in the history of main", func(t *testing.T) {
		c.git("tag", "--delete", "legion-envoy-v1.0.0", "legion-envoy-v1.1.0")
		c.git("push", "-q", "origin", "--delete", "legion-envoy-v1.0.0", "legion-envoy-v1.1.0")
		code, _, stderr := c.run(c.inputs(c.server)...)
		if code != exitNoAnswer {
			t.Errorf("the run exited %d; want %d", code, exitNoAnswer)
		}
		requireWords(t, stderr, "holds no release tag (legion-envoy-v*) of origin")
		c.requireUnchanged()
	})
	t.Run("a server that cannot create an extension of the migrations", func(t *testing.T) {
		before := c.git("rev-parse", "refs/remotes/origin/main")
		c.setMain(c.sideCommit("HEAD", c.set.with(crafted{"20261203000000_more.up.sql": "-- create extension commented;\nCREATE EXTENSION btree_gin;\nCREATE EXTENSION IF NOT EXISTS example_absent;\ncreate extension example_absent;\ncreate table next_d (id integer);\nalter extension example_altered update;\n"})))
		code, _, stderr := c.run(c.inputs(c.server)...)
		c.setMain(strings.TrimSpace(before))
		c.git("branch", "-D", "side")
		if code != exitNoAnswer {
			t.Errorf("the run exited %d; want %d", code, exitNoAnswer)
		}
		requireWords(t, stderr, ". --database-url", "example_absent", "initdb")
		requireNoWords(t, stderr, "commented", "next_d", "example_altered", "btree_gin")
		if said := strings.Count(stderr, "cannot create the extension example_absent"); said != 1 {
			t.Errorf("the run names the absent extension %d times; want one", said)
		}
		c.requireUnchanged()
	})
}

func TestACutOverRowsThatItCannotUseSaysWhyAndChangesNoFile(t *testing.T) {
	t.Parallel()
	c := newRefusingCheckout(t)
	rows, err := os.ReadFile(c.recorded)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.SplitAfter(string(rows), "\n")
	withC := slices.DeleteFunc(slices.Clone(lines), func(line string) bool { return strings.Contains(line, nextC) || strings.Contains(line, "_owner") })
	link := filepath.Join(t.TempDir(), "link.tsv")
	if err := os.Symlink(c.recorded, link); err != nil {
		t.Fatal(err)
	}
	notNewer := strings.Join(withC, "")
	sumOfA := pgmigrate.Checksum([]byte(c.set[nextA]))
	rowOfA := "1\t" + nextA + "\t" + sumOfA
	foreignA := strings.Replace(rowOfA, sumOfA, strings.Repeat("0", 64), 1)
	if !strings.Contains(string(rows), rowOfA) {
		t.Fatalf("the rows hold no line that starts with %q", rowOfA)
	}
	lacksB := slices.DeleteFunc(slices.Clone(lines), func(line string) bool { return strings.Contains(line, nextB) })
	server := []string{"--database-url", c.server}

	c.refusesEach(t,
		refusal{"a file with a line of another form", "", append(slices.Clone(server), "--recorded", "production="+writeRecorded(t, "1\t0001_a.up.sql\n")), exitNoAnswer, []string{"the file of production", "2 fields", recordedQuery}, ""},
		refusal{"an empty file", "", append(slices.Clone(server), "--recorded", "production="+writeRecorded(t, "")), exitNoAnswer, []string{"the file of production", "no row"}, ""},
		refusal{"files with no name", "", append(slices.Clone(server), "--recorded", c.recorded, "--recorded", "="+c.recorded, "--recorded", "production="), exitNoAnswer, []string{"--recorded number 1", "--recorded number 2", "--recorded number 3", "<name>=<file>"}, ""},
		refusal{"a file that does not exist", "", append(slices.Clone(server), "--recorded", "production=/none/rows.tsv"), exitNoAnswer, []string{"the file of production cannot be read: no such file", recordedQuery}, "/none"},
		refusal{"logins in place of files", "", append(slices.Clone(server), "--recorded", logins[0], "--recorded", "production="+logins[1], "--recorded", logins[2]), exitNoAnswer, []string{"1. --recorded", "--recorded number 1" + formOfALogin, "--recorded number 2" + formOfALogin, "--recorded number 3" + formOfALogin, recordedQuery}, ""},
		refusal{"logins in place of the checkout and of a file", "", []string{"--repo", logins[0], "--recorded", logins[1]}, exitNoAnswer, []string{"1. --repo" + formOfALogin, "2. --database-url", "3. --recorded", "--recorded number 1" + formOfALogin}, ""},
		refusal{"two files with one name", "", append(c.inputs(c.server), "--recorded", "production="+c.recorded), exitNoAnswer, []string{"two --recorded flags have the name production"}, ""},
		refusal{"the rows of two databases in one file", "", append(slices.Clone(server), "--recorded", "production="+writeRecorded(t, string(rows)+string(rows))), exitNoAnswer, []string{"the file of production", "more than one database", recordedQuery}, ""},
		refusal{"one file with two names", "", append(c.inputs(c.server), "--recorded", "staging="+c.recorded), exitNoAnswer, []string{"production and staging name one file", recordedQuery}, ""},
		refusal{"a link to the file of another name", "", append(c.inputs(c.server), "--recorded", "staging="+link), exitNoAnswer, []string{"production and staging name one file"}, ""},
		refusal{"two files with equal rows", "", append(slices.Clone(server), "--recorded", "production="+writeRecorded(t, notNewer), "--recorded", "staging="+writeRecorded(t, notNewer)), exitFinding, []string{"production and staging hold the same rows", "no more files"}, ""},
		refusal{"a database that lacks a covered file", "", append(c.inputs(c.server), "--recorded", "staging="+writeRecorded(t, strings.Join(lacksB, ""))), exitFinding, []string{nextOlder, "staging", nextB, "deploy"}, "hold the same rows"},
		refusal{"a database that lacks a covered file and records another text of the other one", "", append(c.inputs(c.server), "--recorded", "staging="+writeRecorded(t, strings.ReplaceAll(strings.Join(lacksB, ""), rowOfA, foreignA))), exitFinding, []string{"staging records " + nextA, "staging did not run " + nextB + ". No deploy runs it there before the row is repaired", "read the table again"}, "Wait for a deploy"},
		refusal{"a database that ran nothing newer than the newest baseline", "", append(slices.Clone(server), "--recorded", "production="+writeRecorded(t, notNewer)), exitFinding, []string{"no more files", nextOlder, "deploy"}, ""},
	)
}
