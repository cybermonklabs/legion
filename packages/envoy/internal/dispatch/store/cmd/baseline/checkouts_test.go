package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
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
	deployed  string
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
	c, ran, _ := newFirstCut(t)
	ran = ran.with(more)
	c.ranInFull = c.commit(ran)
	c.set = ran.with(crafted{nextLate: "create table next_late (id integer primary key);\n"})
	c.commit(c.set)
	c.git("tag", "legion-envoy-v1.1.0")
	c.setMain("HEAD")
	c.deploys(ran)
	return c
}

func (c *cutCheckout) deploys(ran crafted) {
	c.t.Helper()
	deployed := migrated(c.t, c.server, ran)
	c.deployed, c.recorded = deployed.URL(), copyOfVersions(c.t, deployed)
}

func newFirstCut(t *testing.T) (c *cutCheckout, ran crafted, source string) {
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
	source = repo.commit(first)
	repo.git("tag", "legion-envoy-v1.0.0")
	repo.setMain(source)
	older, err := cutBaseline(context.Background(), &testLog{t: t}, cutInputs{noWait: true, server: server, repo: repo.dir, from: source, release: source, cut: 2, version: 20261201000000})
	if err != nil {
		t.Fatal(err)
	}
	ran = first.with(crafted{nextOlder: older, nextC: "create index next_a_made_at on next_a (made_at);\n"})
	return &cutCheckout{scratchRepo: repo, server: server}, ran, source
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
	next := &nextCut{noWait: true, stdout: &stdout, stderr: &stderr, template: template, now: func() time.Time { return time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC) }, lookPath: c.lookPath}
	if c.lookPath == nil {
		next.lookPath = exec.LookPath
	}
	code := next.run(c.t.Context(), append([]string{"--repo", c.dir}, args...))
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
		Load:      "59.84",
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
	return baselineBetween(c.t, c.git("rev-list", "--max-parents=0", "HEAD"), source, set)
}

func baselineBetween(t *testing.T, release, source string, set crafted) string {
	t.Helper()
	text := baselineOver(t, set, slices.Collect(maps.Keys(set))...)
	return strings.NewReplacer(strings.Repeat("a", 40), source, strings.Repeat("b", 40), release).Replace(text)
}

func (c *baselinedCheckout) rightPins() string {
	c.t.Helper()
	set, err := loadMigrations(os.DirFS(filepath.Join(c.dir, filepath.FromSlash(migrationsPath))))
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
		lines := printedLines(r.t, text, command)
		out, err := r.shell(tmp, lines)
		if (err != nil) != fails {
			r.t.Fatalf("the printed lines %q ended with %v\n%s", lines, err, out)
		}
		printed = out
	}
	return printed
}

func (r *scratchRepo) addsEntry(text string) {
	r.t.Helper()
	_, lines, _ := strings.Cut(text, "     issue=<issue>\n")
	lines, _, _ = strings.Cut(lines, "\n\n")
	if out, err := r.shell(r.t.TempDir(), "issue=EXAMPLE-1\n"+lines); err != nil {
		r.t.Fatalf("the lines of the changelog entry ended with %v\n%s", err, out)
	}
}

func (r *scratchRepo) findsFile(printed, held, file, text string) {
	r.t.Helper()
	tmp := r.t.TempDir()
	find := strings.Replace(printedLines(r.t, printed, "git grep -l "), "<name>", held, 1)
	if found, err := r.shell(tmp, find); err != nil || !strings.Contains(found, "/"+file+"\n") {
		r.t.Errorf("the printed line %q answers %q, %v; want the file %s", find, found, err, file)
	}
	show := strings.Replace(printedLines(r.t, printed, "for commit in "), "<file>", file, 1)
	if shown, err := r.shell(tmp, show); err != nil || shown != text {
		r.t.Errorf("the printed line %q shows %q, %v; want %q", show, shown, err, text)
	}
}

func printedLines(t *testing.T, text, command string) string {
	t.Helper()
	_, after, found := strings.Cut(text, "\n     "+command)
	if !found {
		t.Fatalf("the output prints no line that starts with %q", command)
	}
	lines := command
	for line := range strings.Lines(after) {
		if lines += line; !strings.HasSuffix(line, "&&\n") {
			break
		}
	}
	return lines
}

func (r *scratchRepo) shell(tmp, lines string) (string, error) {
	shell := exec.Command("sh", "-euc", lines)
	shell.Dir = r.dir
	shell.Env = append(os.Environ(), "TMPDIR="+tmp, "GIT_AUTHOR_NAME=ACME", "GIT_AUTHOR_EMAIL=ci@example.com", "GIT_COMMITTER_NAME=ACME", "GIT_COMMITTER_EMAIL=ci@example.com")
	out, err := shell.CombinedOutput()
	return string(out), err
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
