package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/cmd/coldmigration/calibration"
	"github.com/sjawhar/envoy/testexec"
)

const (
	advice   = "Work on the line above that starts with"
	nothing  = "No file of the checkout changed. Correct the cause. Then run this command again"
	replayed = "cut: replayed the "
	proving  = "prove: the history of "
	lastRead = ": pending: ok"

	proofStopped = "the proof of the new baseline stopped"
)

type watched struct {
	bytes.Buffer
	at string
	do func()
}

func (w *watched) Write(text []byte) (int, error) {
	if w.do != nil && bytes.Contains(text, []byte(w.at)) {
		do := w.do
		w.do = nil
		do()
	}
	return w.Buffer.Write(text)
}

func (c *cutCheckout) losesGit() (back func()) {
	c.t.Helper()
	git := filepath.Join(c.dir, ".git")
	if err := os.Rename(git, git+"-away"); err != nil {
		c.t.Error(err)
	}
	return func() {
		if err := os.Rename(git+"-away", git); err != nil {
			c.t.Error(err)
		}
	}
}

func (c *cutCheckout) stops(t *testing.T, at string, do func() (back func()), args []string, says, not []string) {
	t.Helper()
	run, repo := *c, *c.scratchRepo
	repo.t, run.scratchRepo = t, &repo
	back := func() {}
	run.at, run.do = at, func() { back = do() }
	code, stdout, stderr := run.run(args...)
	back()
	if code != exitNoAnswer {
		t.Errorf("the run exited %d; want %d", code, exitNoAnswer)
	}
	if !strings.Contains(stdout, at) {
		t.Fatalf("the run did not print %q, where the cause of its stop comes", at)
	}
	requireWords(t, stderr, says...)
	requireNoWords(t, stdout+stderr, not...)
	run.requireUnchanged()
}

type stop struct {
	name string
	args []string
	at   string
	do   func() (back func())
	says []string
	not  string
}

func (c *cutCheckout) stopsAtEach(t *testing.T, rows ...stop) {
	t.Helper()
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			c.stops(t, row.at, row.do, row.args, row.says, []string{row.not, advice, "Wrote these files"})
		})
	}
}

func (c *cutCheckout) inputs(server string) []string {
	return []string{"--database-url", server, "--recorded", "production=" + c.recorded}
}

func (c *cutCheckout) holds(name string) func() func() {
	return func() func() {
		c.hold(migrationsPath+"/"+name, "select 5;\n")
		return func() { _ = os.Remove(filepath.Join(c.dir, filepath.FromSlash(migrationsPath), name)) }
	}
}

func TestACutThatStopsBeforeItWritesChangesNoFile(t *testing.T) {
	t.Parallel()
	c := newCutCheckout(t, nil)
	text, err := os.ReadFile(c.recorded)
	if err != nil {
		t.Fatal(err)
	}
	role := serverAs(t, c.server, "superuser")
	login, err := url.Parse(role)
	if err != nil {
		t.Fatal(err)
	}
	proxy, closeProxy := proxyOf(t, c.server, 0)
	c.stopsAtEach(t,
		stop{"git fails while the run looks for the release", append(c.inputs(c.server), "--recorded", "staging="+writeRecorded(t, string(text))), "hold the same rows", c.losesGit, []string{"holds no release tag", "git describe"}, proving},
		stop{"the server refuses a right in a replay", c.inputs(role), "cut: read the set of ", func() func() {
			execOn(t, c.server, "alter role "+login.User.Username()+" nosuperuser nocreatedb")
			return func() {}
		}, []string{"permission denied", nothing}, proofStopped},
		stop{"the server goes away in a replay", c.inputs(proxy), "cut: read the set of ", func() func() { closeProxy(); return func() {} }, []string{"connect to Postgres at", nothing}, proofStopped},
	)
}

func TestACutWhoseCheckoutChangesBeforeTheProofKeepsItsFiles(t *testing.T) {
	t.Parallel()
	c := newCutCheckout(t, nil)
	c.stopsAtEach(t,
		stop{"the checkout gets a migration that does not load", c.inputs(c.server), replayed, c.holds("notes.up.sql"), []string{"with the new baseline", "notes.up.sql", nothing}, proving},
		stop{"the checkout gets a newer baseline before the proof", c.inputs(c.server), replayed, func() func() {
			c.hold(migrationsPath+"/"+nextNewer, baselineOver(t, c.set, nextA, nextB, nextC, nextLate))
			return func() { _ = os.Remove(filepath.Join(c.dir, filepath.FromSlash(migrationsPath), nextNewer)) }
		}, []string{"got the baseline " + nextNewer, nothing}, proving},
		stop{"the checkout gets a file of the baseline's name before the proof", c.inputs(c.server), replayed, c.holds(nextName), []string{"write the baseline", nothing}, proving},
	)
}

func TestACutWhoseCheckoutChangesInTheProofKeepsItsFiles(t *testing.T) {
	t.Parallel()
	c := newCutCheckout(t, nil)
	c.stopsAtEach(t, stop{"the checkout gets a file of the baseline's name in the proof", c.inputs(c.server), proving, c.holds(nextName), []string{"write the baseline", nothing}, proofStopped})
}

func TestACutThatLosesGitAfterItsProofChangesNoFile(t *testing.T) {
	t.Parallel()
	c := newCutCheckout(t, nil)
	c.stopsAtEach(t, stop{"git fails after the proof", c.inputs(c.server), lastRead, c.losesGit, []string{"git archive", nothing}, proofStopped})
}

func proxyOf(t *testing.T, server string, refused int) (proxied string, stop func()) {
	t.Helper()
	parsed, err := url.Parse(server)
	if err != nil {
		t.Fatal(err)
	}
	network, address := "tcp", parsed.Host
	if socket := parsed.Query().Get("host"); socket != "" {
		port := parsed.Query().Get("port")
		if port == "" {
			port = "5432"
		}
		network, address = "unix", filepath.Join(socket, ".s.PGSQL."+port)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var open []net.Conn
	stop = func() {
		if raw, err := listener.(*net.TCPListener).SyscallConn(); err == nil {
			_ = raw.Control(func(fd uintptr) { _ = syscall.Shutdown(int(fd), syscall.SHUT_RDWR) })
		}
		_ = listener.Close()
		mu.Lock()
		defer mu.Unlock()
		for _, conn := range open {
			_ = conn.Close()
		}
	}
	t.Cleanup(stop)
	go func() {
		for number := 1; ; number++ {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			if number == refused {
				_ = client.Close()
				continue
			}
			upstream, err := net.Dial(network, address)
			if err != nil {
				_ = client.Close()
				continue
			}
			mu.Lock()
			open = append(open, client, upstream)
			mu.Unlock()
			for _, pair := range [][2]net.Conn{{client, upstream}, {upstream, client}} {
				go func() {
					_, _ = io.Copy(pair[0], pair[1])
					_ = pair[0].Close()
				}()
			}
		}
	}()
	parsed.Host = listener.Addr().String()
	query := parsed.Query()
	query.Del("host")
	query.Del("port")
	parsed.RawQuery = query.Encode()
	return parsed.String(), stop
}

func TestACommitOfMainThatDoesNotLoadStopsTheChoiceOfTheSource(t *testing.T) {
	t.Parallel()
	const name = "n\u00f6tes.up.sql"
	c := newCutCheckout(t, nil)
	broken := c.commit(c.set.with(crafted{name: "select 5;\n"}))
	c.setMain(c.commit(c.set.with(crafted{"20261203000000_more.up.sql": "select 5;\n"})))
	code, _, stderr := c.run("--database-url", c.server, "--recorded", "production="+c.recorded)
	if code != exitNoAnswer {
		t.Errorf("the run exited %d; want %d", code, exitNoAnswer)
	}
	requireWords(t, stderr, name+" at "+broken)
	c.requireUnchanged()
}

func TestEachConnectionThatFailsBeforeTheReplaysAsksForTheServer(t *testing.T) {
	t.Parallel()
	c := newCutCheckout(t, nil)
	for number, connection := range []string{"the read of what the server is", "the database for the extensions", "the extensions"} {
		proxy, _ := proxyOf(t, c.server, number+1)
		code, _, stderr := c.run("--database-url", proxy)
		if first := firstStepLeft(stderr); code != exitNoAnswer || !strings.HasPrefix(first, "--database-url") {
			t.Errorf("with no connection for %s, the run exited %d and its first step is %q; want %d and the server", connection, code, first, exitNoAnswer)
		}
		c.requireUnchanged()
	}
}

func TestACutWhoseMachineFailsChangesNoFile(t *testing.T) {
	// Not parallel: it sets PATH and TMPDIR, which each run of the command reads.
	c := newCutCheckout(t, nil)
	inputs := []string{"--database-url", c.server, "--recorded", "production=" + c.recorded}
	dump, err := exec.LookPath("pg_dump")
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name, at string
		says     string
	}{
		{"pg_dump fails in the cut", replayed, "example failure of pg_dump"},
		{"pg_dump fails in the proof", proving, proofStopped},
	} {
		t.Run(row.name, func(t *testing.T) {
			programs := t.TempDir()
			fails := filepath.Join(programs, "fails")
			script := "#!/bin/sh\nif [ -e '" + fails + "' ] && [ \"$1\" != --version ]; then echo 'example failure of pg_dump' >&2; exit 1; fi\nexec '" + dump + "' \"$@\"\n"
			if err := testexec.WriteFile(filepath.Join(programs, "pg_dump"), []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", programs+string(os.PathListSeparator)+os.Getenv("PATH"))
			c.stops(t, row.at, func() func() {
				if err := os.WriteFile(fails, nil, 0o644); err != nil {
					t.Error(err)
				}
				return func() {}
			}, inputs, []string{row.says, "example failure of pg_dump", nothing}, []string{advice, "Wrote these files"})
		})
	}
	for _, row := range []struct {
		name, at string
		do       func(t *testing.T, scratch string)
		says     []string
		not      []string
	}{
		{"no directory for the migrations of main", "cut: this run first fetches", func(t *testing.T, scratch string) { t.Setenv("TMPDIR", filepath.Join(scratch, "absent")) }, []string{"no such file"}, []string{"cut: main is at "}},
		{"no directory for scratch files", "cut: main is at ", func(t *testing.T, scratch string) { t.Setenv("TMPDIR", filepath.Join(scratch, "absent")) }, []string{"no such file"}, []string{"the databases that you named"}},
		{"the scratch files of the proof have no place", replayed, func(t *testing.T, scratch string) {
			places, err := filepath.Glob(filepath.Join(scratch, "baseline-next-*"))
			if err != nil || len(places) != 1 {
				t.Fatalf("the run has the scratch directories %q, %v; want one", places, err)
			}
			if err := errors.Join(os.RemoveAll(places[0]), os.WriteFile(places[0], nil, 0o644)); err != nil {
				t.Error(err)
			}
		}, []string{"mkdir ", "not a directory", nothing}, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			scratch := t.TempDir()
			t.Setenv("TMPDIR", scratch)
			c.stops(t, row.at, func() func() { row.do(t, scratch); return func() {} }, inputs, row.says, append(row.not, advice, "Wrote these files"))
			if left, err := filepath.Glob(filepath.Join(scratch, "baseline-*")); err != nil || len(left) > 0 {
				t.Errorf("the run left the scratch files %q, %v; want none", left, err)
			}
		})
	}
}

func TestACutThatStopsAfterItsWritesIsFinishedByTheNextRun(t *testing.T) {
	t.Parallel()
	c := newCutCheckout(t, nil)
	written := []string{"M " + pinsPath, "?? " + migrationsPath + "/" + nextName}
	back := func() {}
	c.at, c.do = "Wrote these files", func() { back = c.losesGit() }
	code, stdout, stderr := c.run(c.inputs(c.server)...)
	back()
	if code != exitNoAnswer {
		t.Errorf("where git fails after the writes, the run exited %d; want %d", code, exitNoAnswer)
	}
	requireWords(t, stderr, "not a git repository")
	requireNoWords(t, stdout, "Push a scratch branch")
	if !slices.Equal(c.changes(), written) {
		t.Errorf("where git fails after the writes, the run changed %q; want %q", c.changes(), written)
	}
	c.at, c.do = "", nil
	c.goesOn([]string{"Commit the new files", "Push a scratch branch"}, nil)
}

func TestACutThatStopsBetweenItsTwoWritesIsFinishedByTheNextRun(t *testing.T) {
	t.Parallel()
	c := newCutCheckout(t, nil)
	pins, written := filepath.Join(c.dir, filepath.FromSlash(pinsPath)), []string{"M " + pinsPath, "?? " + migrationsPath + "/" + nextName}
	if err := errors.Join(os.Remove(pins), os.Mkdir(pins, 0o755)); err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr := c.run(c.inputs(c.server)...)
	if code != exitNoAnswer {
		t.Errorf("the run that cannot write the pins exited %d; want %d", code, exitNoAnswer)
	}
	requireWords(t, stderr, "the checkout has the new baseline "+migrationsPath+"/"+nextName, "It goes on with this cut")
	requireNoWords(t, stdout, "Wrote these files")
	if code, _, _ := c.run(); code != exitNoAnswer {
		t.Errorf("while the pins cannot be written, the run that goes on exited %d; want %d", code, exitNoAnswer)
	}
	if err := os.Remove(pins); err != nil {
		t.Fatal(err)
	}
	c.goesOn([]string{"the file " + pinsPath + " does not hold the pins", "git add " + migrationsPath + "/" + nextName}, nil)
	if !slices.Equal(c.changes(), written) {
		t.Errorf("the two runs changed %q; want %q", c.changes(), written)
	}

	records := recordsIn(t, recordOf(nextName, 1, 500_000), recordOf(nextName, 2, 500_000), recordOf(nextName, 3, 500_000))
	record := filepath.Join(c.dir, filepath.FromSlash(calibration.Path))
	if err := errors.Join(os.Remove(record), os.Mkdir(record, 0o755)); err != nil {
		t.Fatal(err)
	}
	before := c.changes()
	if code, stdout, _ := c.run("--calibration", records); code != exitNoAnswer || strings.Contains(stdout, "wrote "+calibration.Path) {
		t.Errorf("the run that cannot write the calibration exited %d; want %d, and no word of a write", code, exitNoAnswer)
	}
	if after := c.changes(); !slices.Equal(after, before) {
		t.Errorf("the run that cannot write the calibration changed the checkout from %q to %q", before, after)
	}
}

// Not parallel: it changes the working directory.
func TestARunIsOfTheCheckoutThatHoldsTheWorkingDirectory(t *testing.T) {
	c := newBaselinedCheckout(t)
	outside := t.TempDir()
	t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(outside))
	for _, row := range []struct {
		name, dir, says string
		code            int
	}{
		{"a directory of the checkout", filepath.Join(c.dir, filepath.FromSlash(migrationsPath)), "The baseline " + nextOlder + " needs a calibration", exitDone},
		{"a directory in no checkout", outside, "the working directory is in no checkout", exitNoAnswer},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Chdir(row.dir)
			var stdout, stderr bytes.Buffer
			if code := runNext(t.Context(), []string{"--calibrate"}, &stdout, &stderr); code != row.code {
				t.Errorf("the run exited %d; want %d", code, row.code)
			}
			requireWords(t, stdout.String()+stderr.String(), row.says)
		})
	}
}

func TestACheckoutThatCannotBeReadIsRefused(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		state func(c *baselinedCheckout)
		args  []string
		says  []string
	}{
		{"no commit of main", func(c *baselinedCheckout) {
			c.git("checkout", "-q", "--orphan", "alone")
			c.committed()
		}, nil, []string{"the checkout and main have no common commit"}},
		{"main holds migrations that do not load", func(c *baselinedCheckout) {
			c.mainGets(crafted{"notes.up.sql": "select 5;\n"})
		}, nil, []string{"the migrations of main", "notes.up.sql"}},
		{"no directory of migrations", func(c *baselinedCheckout) {
			if err := os.RemoveAll(filepath.Join(c.dir, filepath.FromSlash(migrationsPath))); err != nil {
				c.t.Fatal(err)
			}
		}, nil, []string{"the migrations of the checkout", "no such file"}},
		{"the state of a merge cannot be read", func(c *baselinedCheckout) {
			if err := os.Mkdir(filepath.Join(c.dir, ".git", "MERGE_HEAD"), 0o755); err != nil {
				c.t.Fatal(err)
			}
		}, nil, []string{"MERGE_HEAD: is a directory"}},
		{"a cut in the middle of a merge, and the pins cannot be written", func(c *baselinedCheckout) {
			c.calibratedCut()
			c.mainGets(crafted{newer: "select 3;\n"})
			c.merges("--no-commit")
			c.lose(pinsPath)
			if err := os.Mkdir(filepath.Join(c.dir, filepath.FromSlash(pinsPath)), 0o755); err != nil {
				c.t.Fatal(err)
			}
		}, nil, []string{pinsPath + ": is a directory"}},
		{"a calibrated cut, and no build file with the count of shards", func(c *baselinedCheckout) {
			c.calibratedCut()
			c.lose(storeBuildPath)
		}, nil, []string{storeBuildPath, "no such file"}},
		{"a cut with its three records, and no build file with the count of shards", func(c *baselinedCheckout) {
			c.onBranch()
			c.begin(nextName)
			c.committed()
			c.lose(storeBuildPath)
		}, []string{"--calibration", recordsIn(t, recordOf(nextName, 1, 500_000), recordOf(nextName, 2, 500_000), recordOf(nextName, 3, 500_000))}, []string{storeBuildPath, "no such file"}},
		{"a calibrated cut that covers a file which its source commit lacks", func(c *baselinedCheckout) {
			c.onBranch()
			c.mainGets(crafted{newer: "select 3;\n"})
			c.merges()
			c.hold(migrationsPath+"/"+nextName, c.baselineFrom(c.git("rev-list", "--max-parents=0", "HEAD"), covered.with(crafted{newer: "select 3;\n"})))
			c.hold(pinsPath, c.rightPins())
			c.calibrated(nextName)
			c.committed()
		}, nil, []string{"a file that the baseline " + nextName + " covers", newer}},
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
			requireWords(t, stderr, row.says...)
			requireNoWords(t, stderr, "in a new checkout")
			if after := c.changes(); !slices.Equal(after, before) {
				t.Errorf("the run changed the checkout from %q to %q", before, after)
			}
		})
	}
}

type countedGit struct {
	t   *testing.T
	dir string
}

func newCountedGit(t *testing.T) countedGit {
	t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	g := countedGit{t: t, dir: t.TempDir()}
	script := "#!/bin/sh\ndir='" + g.dir + "'\necho \"$*\" >> \"$dir/calls\"\nif [ \"$(wc -l < \"$dir/calls\")\" -eq \"$(cat \"$dir/fails\")\" ]; then echo 'example failure of git' >&2; exit 128; fi\nexec '" + git + "' \"$@\"\n"
	if err := testexec.WriteFile(filepath.Join(g.dir, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	g.calls(0, func() {})
	t.Setenv("PATH", g.dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return g
}

func (g countedGit) calls(fails int, run func()) []string {
	g.t.Helper()
	calls := filepath.Join(g.dir, "calls")
	count := func(at int) {
		if err := errors.Join(os.WriteFile(calls, nil, 0o644), os.WriteFile(filepath.Join(g.dir, "fails"), fmt.Appendf(nil, "%d\n", at), 0o644)); err != nil {
			g.t.Fatal(err)
		}
	}
	count(fails)
	run()
	text, err := os.ReadFile(calls)
	if err != nil {
		g.t.Fatal(err)
	}
	count(0)
	return strings.Split(strings.TrimSuffix(string(text), "\n"), "\n")
}

// Not parallel: it sets PATH, where the command finds git.
func TestEachCallOfGitThatFailsStopsTheRun(t *testing.T) {
	const failure = "example failure of git"
	git, hash := newCountedGit(t), regexp.MustCompile(`[0-9a-f]{12,40}`)
	turned := map[string]bool{}
	fresh := func(dir string, calls []string) (numbers []int) {
		times := map[string]int{}
		for i, call := range calls {
			call = hash.ReplaceAllString(strings.ReplaceAll(call, dir, "."), "<commit>")
			times[call]++
			if key := fmt.Sprintf("%s, time %d", call, times[call]); !turned[key] {
				turned[key] = true
				numbers = append(numbers, i+1)
			}
		}
		return numbers
	}
	for _, row := range []struct {
		name  string
		state func(c *baselinedCheckout)
	}{
		{"a calibrated cut with its changelog entry", func(c *baselinedCheckout) {
			c.calibratedCut()
			c.hold(entriesPath+"/EXAMPLE-1-Changed-20261210-000000.yaml", "kind: Changed\nbody: 'An empty database starts from a newer baseline.'\n")
			c.committed()
			c.mainGets(crafted{newer: "select 3;\n"})
		}},
		{"a cut in the middle of a merge", func(c *baselinedCheckout) {
			c.calibratedCut()
			c.mainGets(crafted{newer: "select 3;\n"})
			c.merges("--no-commit")
		}},
		{"two cuts", func(c *baselinedCheckout) {
			c.onBranch()
			c.begin(nextName)
			c.begin(nextNewer)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			c := newBaselinedCheckout(t)
			row.state(c)
			before := c.changes()
			calls := git.calls(0, func() { c.run() })
			for _, number := range fresh(c.dir, calls) {
				call := calls[number-1]
				var code int
				var stderr string
				git.calls(number, func() { code, _, stderr = c.run() })
				want, says := exitNoAnswer, failure
				switch {
				case strings.Contains(call, " fetch "):
					says = "origin did not answer"
				case strings.Contains(call, " show ") && strings.HasSuffix(call, calibration.Path):
					want, says = exitDone, ""
				}
				if code != want || !strings.Contains(stderr, says) {
					t.Errorf("where git %s fails, the run exited %d; want %d, and the cause %q", call, code, want, says)
				}
				if after := c.changes(); !slices.Equal(after, before) {
					t.Errorf("where git %s fails, the run changed the checkout from %q to %q", call, before, after)
				}
			}
		})
	}
	t.Run("the choice of the source and of the release", func(t *testing.T) {
		c := newBaselinedCheckout(t)
		c.mainGets(crafted{newer: "select 3;\n"})
		c.others.git("tag", "legion-envoy-v1.0.0")
		database := ranFiles(t, "production", c.set, nextA, nextB, nextOlder, newer)
		choose := func() error {
			chosen, err := chooseSource(context.Background(), c.others.dir, c.others.git("rev-parse", "main"), c.set.load(t), []deployed{database})
			if err == nil {
				_, _, err = releaseAt(context.Background(), c.others.dir, chosen.commit)
			}
			return err
		}
		var err error
		calls := git.calls(0, func() { err = choose() })
		if err != nil {
			t.Fatal(err)
		}
		for number := 2; number <= len(calls); number++ {
			git.calls(number, func() { err = choose() })
			if err == nil || !strings.Contains(err.Error(), failure) {
				t.Errorf("where git %s fails, the choice ends with %v; want the failure", calls[number-1], err)
			}
		}
	})
}

func TestATextThatTheParserCannotReadIsComparedAsAWhole(t *testing.T) {
	t.Parallel()
	const open = "select 'a text with no end -- 1\n"
	if tokens := tokensOf(open); !slices.Equal(tokens, []string{open}) {
		t.Errorf("the text %q gives the tokens %q; want the text itself", open, tokens)
	}
}

func TestAFileThatIsNotWholeDoesNotStay(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), nextName)
	full := errors.New("no space left on the disk")
	half := func(w io.Writer) error {
		_, _ = io.WriteString(w, "-- the first half\n")
		return full
	}
	if err := newFile(file, half); !errors.Is(err, full) {
		t.Errorf("a write that stops answers %v; want its cause", err)
	}
	if text, err := os.ReadFile(file); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a write that stops leaves %q, %v; want no file", text, err)
	}
	if err := writeNewFile(file, "whole\n"); err != nil {
		t.Fatal(err)
	}
	if err := newFile(file, half); !errors.Is(err, os.ErrExist) {
		t.Errorf("a write to a file that is there answers %v; want a refusal", err)
	}
	if text, err := os.ReadFile(file); err != nil || string(text) != "whole\n" {
		t.Errorf("the refusal left %q, %v; want the file as it was", text, err)
	}
}

func testTools(t *testing.T, logs map[string]string) (tools, ran string) {
	t.Helper()
	const address = "gs://example/results/artifacts.tar.gz"
	tools = t.TempDir()
	ran = filepath.Join(tools, "log")
	for target, text := range logs {
		dir := filepath.Join(tools, "stored", "testlogs", target)
		if err := errors.Join(os.MkdirAll(dir, 0o755), os.WriteFile(filepath.Join(dir, "test.log"), []byte(text), 0o644)); err != nil {
			t.Fatal(err)
		}
	}
	for name, script := range map[string]string{
		"bazel":  "shift; echo \"$(git rev-parse HEAD) $*\" >> '" + ran + "'",
		"remote": "shift; echo \"$*\" | sed 's/  */ /g; s/ $//; s/ --out .*//' >> '" + ran + "'; for last; do :; done; case $* in *--out*) echo 'stored " + address + ", 1 bytes' > \"$last\" ;; esac",
		"gcloud": "[ \"$*\" = 'storage cat " + address + "' ] && tar -C '" + filepath.Join(tools, "stored") + "' -czf - .",
		"gh":     "case $3 in --body-file) read -r first; echo \"$first\" >> '" + ran + ".comments'; cat > '" + ran + ".message' ;; *) echo \"$4\" >> '" + ran + ".comments' ;; esac",
	} {
		if err := testexec.WriteFile(filepath.Join(tools, name), []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return tools, ran
}

func (r *scratchRepo) shellWith(tools, lines string) (string, error) {
	shell := exec.Command("sh", "-euc", lines)
	shell.Dir = r.dir
	shell.Env = append(os.Environ(), "PATH="+tools+string(os.PathListSeparator)+os.Getenv("PATH"), "LEGION_REMOTE_TEST="+filepath.Join(tools, "remote"), "TMPDIR="+tools)
	out, err := shell.CombinedOutput()
	return string(out), err
}

func TestTheCountBeforeTheCutIsThatOfTheTestOnMain(t *testing.T) {
	t.Parallel()
	c := newBaselinedCheckout(t)
	before := c.git("rev-parse", "HEAD")
	c.calibratedCut()
	c.mainGets(crafted{newer: "select 3;\n"})
	c.merges()
	_, stdout, _ := c.run()
	_, step, _ := strings.Cut(stdout, "\n4. ")
	step, _, _ = strings.Cut(step, "\n5. ")
	requireNoWords(t, step, " 1000000")
	_, count, _ := strings.Cut(step, "\n     - the count of blocks of a cold migration before the cut")
	count, _, found := strings.Cut(count, "\n     - the count of blocks after the cut")
	if !found {
		t.Fatalf("step 4 gives no count before the cut and after it:\n%s", step)
	}
	const measured = "cold migration: 412 migrations of Dispatch's set hit or read 900000 blocks on an empty database"
	for _, row := range []struct {
		name, want string
		inPod      bool
	}{
		{"with bazel", before + " --test_output=all " + coldTest, false},
		{"on the build service of a pod", before + " --bazel " + coldTest, true},
	} {
		tools, log := testTools(t, map[string]string{"coldmigration_test": "    cold_migration_time_test.go:35: " + measured + "; a new baseline is due at 700000\nPASS\n"})
		lines, remote := "", false
		for line := range strings.Lines(count) {
			command, isCommand := strings.CutPrefix(line, "         ")
			remote = remote || strings.Contains(line, "In a Legion pod")
			if isCommand && (remote == row.inPod || strings.HasPrefix(command, "before=")) {
				lines += command
			}
		}
		out, err := c.shellWith(tools, lines)
		if err != nil {
			t.Fatalf("%s: the printed lines ended with %v\n%s\n%s", row.name, err, lines, out)
		}
		if row.inPod && !strings.HasSuffix("\n"+out, "\n"+measured+"\n") {
			t.Errorf("%s: the printed lines end with\n%s\nwant the line of the log that gives the count", row.name, out)
		}
		if ran, err := os.ReadFile(log); err != nil || strings.TrimSpace(string(ran)) != row.want {
			t.Errorf("%s: the printed lines ran %q, %v; want %q", row.name, ran, err, row.want)
		}
		if trees := c.git("worktree", "list"); strings.Contains(trees, "\n") {
			t.Errorf("%s: the printed lines left the checkouts\n%s", row.name, trees)
		}
	}
	c.requireUnchanged()
}

func TestTheLinesAfterAFailedTestRunItOnMainToo(t *testing.T) {
	t.Parallel()
	c := newBaselinedCheckout(t)
	c.calibratedCut()
	c.mainGets(crafted{newer: "select 3;\n"})
	c.merges()
	_, stdout, _ := c.run()
	_, failed, found := strings.Cut(stdout, "     set -- <targets>\n")
	if !found {
		t.Fatal("the run prints no line that takes the failed targets")
	}
	const prove, cold = "//example:baseline_prove_test", "//example:coldmigration_test"
	const slow, result = "TestExample", "--- PASS: TestExample (1.25s)"
	const alone = " --test_sharding_strategy=disabled --test_output=all --test_arg=-test.run=^" + slow + "$ " + cold
	const aloneInPod = " --bazel " + cold + " --test-arg -test.run=^" + slow + "$"
	head, main := c.git("rev-parse", "HEAD"), c.others.git("rev-parse", "main")
	for _, row := range []struct {
		name  string
		inPod bool
		want  []string
	}{
		{"with bazel", false, []string{head + " " + prove + " " + storeTest + "_shard_3 " + cold, main + " " + prove + " " + storeTest + "_shard_3 " + cold, head + alone, main + alone}},
		{"on the build service of a pod", true, []string{head + " --bazel " + prove + " --bazel " + storeTest + "_shard_3 --bazel " + cold, main + " --bazel " + prove + " --bazel " + storeTest + "_shard_3 --bazel " + cold, head + aloneInPod, main + aloneInPod}},
	} {
		tools, log := testTools(t, map[string]string{"shard_1_of_2": "a line with no end" + result + "\n", "shard_2_of_2": "testing: warning: no tests to run\nPASS\n"})
		const message = "store_test.go:9: got \"$HOME\", want `id`\n"
		question := filepath.Join(tools, "question")
		if err := os.WriteFile(question, []byte(message), 0o644); err != nil {
			t.Fatal(err)
		}
		targets := prove + " " + storeTest + "_shard_3 " + cold
		lines, remote := "set -- "+targets+"\n", false
		for line := range strings.Lines(strings.NewReplacer("<targets>", targets, "<target>", cold, "<test>", slow, "<message>", question).Replace(failed)) {
			command, isCommand := strings.CutPrefix(line, "     ")
			if !isCommand {
				remote = strings.HasPrefix(line, "   In a Legion pod, use ")
			}
			local := strings.Contains(line, "bazel test") || strings.Contains(line, "atmain")
			switch {
			case !isCommand || strings.HasPrefix(strings.TrimSpace(command), "- "):
			case strings.HasPrefix(line, "     gh pr ready"):
			case remote && row.inPod, !remote && (!local || !row.inPod):
				lines += command
			}
			if strings.Contains(line, "The tests of the new baseline passed at") {
				break
			}
		}
		out, err := c.shellWith(tools, lines)
		if err != nil {
			t.Fatalf("%s: the printed lines ended with %v\n%s\n%s", row.name, err, lines, out)
		}
		if row.inPod && !strings.HasSuffix("\n"+out, "\n"+result+"\n"+result+"\n") {
			t.Errorf("%s: the printed lines end with\n%s\nwant the result of the test once for each commit", row.name, out)
		}
		ran, err := os.ReadFile(log)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Split(strings.TrimSpace(string(ran)), "\n"); !slices.Equal(got, row.want) {
			t.Errorf("%s: the printed lines ran %q; want %q", row.name, got, row.want)
		}
		comments, err := os.ReadFile(log + ".comments")
		if err != nil {
			t.Fatal(err)
		}
		if asked, err := os.ReadFile(log + ".message"); err != nil || string(asked) != message {
			t.Errorf("%s: the comment that asks a reviewer gives the message as %q, %v; want %q", row.name, asked, err, message)
		}
		_, prefix, _ := strings.Cut(stdout, `startswith("`)
		prefix, _, _ = strings.Cut(prefix, `"`)
		written := strings.Split(strings.TrimSpace(string(comments)), "\n")
		for i, says := range []string{" failed at ", " failed again at ", " were compared with main at ", " need a decision at ", " found it wrong at ", " passed at "} {
			if len(written) != 6 || !strings.HasPrefix(written[i], prefix+says+head) || i < 2 && !strings.HasSuffix(written[i], " in <run>: "+targets) {
				t.Errorf("%s: the comments are %q; want one for each failed run with its targets, one of the comparison, one that asks a reviewer, one of a wrong baseline and one of the pass, and the read finds each by %q", row.name, written, prefix)
				break
			}
		}
	}
	c.requireUnchanged()
}
