package startgate

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const testServer = "envoy-nats-0"

const usageLine = "usage: start-gate <store_dir> <server_name> <pod_release_file> <bootstrap_release_file>"

func passLine(storeDir, dataFile string) string {
	return fmt.Sprintf("nats-server passes the start gate: its store holds JetStream data server=%s store_dir=%s data_file=%s",
		testServer, storeDir, dataFile)
}

func waitsLine(storeDir string) string {
	return fmt.Sprintf("nats-server waits at the start gate server=%s store_dir=%s", testServer, storeDir)
}

func releasedLine(source, file, id, storeDir string) string {
	return fmt.Sprintf("nats-server passes the start gate on a recovery release source=%s file=%s recovery_id=%s server=%s store_dir=%s",
		source, file, id, testServer, storeDir)
}

const (
	metaInf           = "jetstream/$SYS/_js_/_meta_/meta.inf"
	accountStreamsDir = "jetstream/$G/streams"
)

type storeLayout struct{ dirs, files []string }

var (
	emptyStore          = storeLayout{}
	dataStore           = storeLayout{dirs: []string{accountStreamsDir}, files: []string{metaInf}}
	emptyJetStreamStore = storeLayout{dirs: []string{"jetstream/$SYS/_js_/_meta_", accountStreamsDir}}
)

func (l storeLayout) build(t *testing.T, root string) {
	t.Helper()
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatalf("make the store %s: %v", root, err)
	}
	for _, dir := range l.dirs {
		if err := os.MkdirAll(filepath.Join(root, filepath.FromSlash(dir)), 0o755); err != nil {
			t.Fatalf("make %s in the store %s: %v", dir, root, err)
		}
	}
	for _, file := range l.files {
		writeFile(t, filepath.Join(root, filepath.FromSlash(file)), "{}\n")
	}
}

func writeFile(t *testing.T, name, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		t.Fatalf("make the directory of %s: %v", name, err)
	}
	if err := os.WriteFile(name, []byte(text), 0o644); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
}

func release(t *testing.T, name, text string) {
	t.Helper()
	next := name + ".next"
	writeFile(t, next, text)
	if err := os.Rename(next, name); err != nil {
		t.Fatalf("move the release %s to %s: %v", next, name, err)
	}
}

type fixture struct{ store, pod, bootstrap string }

func newFixture(t *testing.T) fixture {
	t.Helper()
	dir := t.TempDir()
	return fixture{
		store:     filepath.Join(dir, "data"),
		pod:       filepath.Join(dir, "podinfo", "envoy-start-gate-release"),
		bootstrap: filepath.Join(dir, "start-gate", "bootstrap-release"),
	}
}

func (f fixture) args() []string { return []string{f.store, testServer, f.pod, f.bootstrap} }

func eachShell(t *testing.T, test func(t *testing.T, sh []string)) {
	t.Helper()
	eachShellWithScript(t, Script, test)
}

func eachShellWithScript(t *testing.T, script string, test func(t *testing.T, sh []string)) {
	t.Helper()
	t.Run("command string", func(t *testing.T) {
		t.Parallel()
		test(t, []string{"/bin/sh", "-c", script, "start-gate"})
	})
	t.Run("script file", func(t *testing.T) {
		t.Parallel()
		file := filepath.Join(t.TempDir(), "start-gate")
		if err := os.WriteFile(file, []byte(script), 0o644); err != nil {
			t.Fatalf("write the script to %s: %v", file, err)
		}
		test(t, []string{"/bin/sh", file})
	})
}

type gate struct {
	log  logtest.Buffer
	done chan struct{}
	err  error
}

func startGate(t *testing.T, sh []string, args ...string) *gate {
	t.Helper()
	return runGate(t, gateCommand(t, sh, args...))
}

func gateCommand(t *testing.T, sh []string, args ...string) *exec.Cmd {
	t.Helper()
	return exec.CommandContext(testwait.Context(t), sh[0], slices.Concat(sh[1:], args)...)
}

func runGate(t *testing.T, cmd *exec.Cmd) *gate {
	t.Helper()
	g := &gate{done: make(chan struct{})}
	cmd.Stdout = &g.log
	cmd.Stderr = &g.log
	if err := cmd.Start(); err != nil {
		t.Fatalf("start the gate: %v", err)
	}
	go func() {
		defer close(g.done)
		g.err = cmd.Wait()
	}()
	return g
}

func (g *gate) passed(t *testing.T, what string) string {
	t.Helper()
	testwait.Receive(t, what, g.done)
	if g.err != nil {
		t.Fatalf("the gate ended with %v, want status 0; it logged:\n%s", g.err, g.log.String())
	}
	return g.log.String()
}

const controlledPoll = `
poll_started=
sleep() {
	[ -z "$poll_started" ] || exit 1
	poll_started=yes
	printf . >&3 || exit 1
	IFS= read -r step || exit 1
}
`

func startGateAtPoll(t *testing.T, sh []string, args ...string) (*gate, io.Writer) {
	t.Helper()
	cmd := gateCommand(t, sh, args...)
	step, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = step.Close() })
	ready, notify, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ready.Close(); _ = notify.Close() })
	cmd.ExtraFiles = []*os.File{notify}
	g := runGate(t, cmd)
	if err := notify.Close(); err != nil {
		t.Fatal(err)
	}
	atPoll := make(chan error, 1)
	go func() {
		var signal [1]byte
		_, err := io.ReadFull(ready, signal[:])
		atPoll <- err
	}()
	if err := testwait.Receive(t, "the gate to reach its first poll", atPoll); err != nil {
		t.Fatalf("the gate did not poll: %v; it logged:\n%s", err, g.log.String())
	}
	return g, step
}

func requireReleaseFields(t *testing.T, log, source, file, id, store string) {
	t.Helper()
	waited := false
	for line := range strings.Lines(log) {
		line = " " + strings.TrimSpace(line) + " "
		if !strings.Contains(line, " server="+testServer+" ") || !strings.Contains(line, " store_dir="+store+" ") {
			continue
		}
		if !strings.Contains(line, " source=") {
			waited = true
		}
		if waited && strings.Contains(line, " source="+source+" ") && strings.Contains(line, " file="+file+" ") &&
			strings.Contains(line, " recovery_id="+id+" ") {
			return
		}
	}
	t.Fatalf("the gate did not report waiting and then taking %s release %q from %s for %s:\n%s", source, id, file, store, log)
}

func requireWaitedThenReleased(t *testing.T, log, storeDir, released string) {
	t.Helper()
	waits := waitsLine(storeDir)
	lines := strings.Split(strings.TrimSuffix(log, "\n"), "\n")
	if len(lines) < 2 || lines[len(lines)-1] != released ||
		slices.ContainsFunc(lines[:len(lines)-1], func(line string) bool { return line != waits }) {
		t.Fatalf("the gate logged:\n%s\nwant %q once or more, then %q", log, waits, released)
	}
}

func tree(t *testing.T, root string) []string {
	t.Helper()
	if _, err := os.Lstat(root); errors.Is(err, fs.ErrNotExist) {
		return []string{"absent"}
	}
	var entries []string
	err := filepath.WalkDir(root, func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, name)
		if err != nil {
			return err
		}
		line := fmt.Sprintf("%s %v %d %s", filepath.ToSlash(rel), info.Mode(), info.Size(), info.ModTime().Format(time.RFC3339Nano))
		if info.Mode().IsRegular() {
			text, err := os.ReadFile(name)
			if err != nil {
				return err
			}
			line += " " + strconv.Quote(string(text))
		}
		entries = append(entries, line)
		return nil
	})
	if err != nil {
		t.Fatalf("read the store %s: %v", root, err)
	}
	return entries
}

func requireUnchanged(t *testing.T, root string, before []string) {
	t.Helper()
	if after := tree(t, root); !slices.Equal(after, before) {
		t.Fatalf("the gate changed the store %s, which it only reads:\nbefore:\n%s\nafter:\n%s",
			root, strings.Join(before, "\n"), strings.Join(after, "\n"))
	}
}

func requireAbsent(t *testing.T, names ...string) {
	t.Helper()
	for _, name := range names {
		if _, err := os.Lstat(name); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("%s is there after the gate ran (%v), and only the gate could have made it", name, err)
		}
	}
}

// A store that holds JetStream data passes the gate at once, with no release file: the gate names
// the file it found, leaves the store as it was and makes no release file.
func TestAStoreThatHoldsDataPassesAtOnceAndIsLeftAsItWas(t *testing.T) {
	t.Parallel()
	eachShell(t, func(t *testing.T, sh []string) {
		f := newFixture(t)
		dataStore.build(t, f.store)
		before := tree(t, f.store)
		log := startGate(t, sh, f.args()...).passed(t, "the gate's pass of a store that holds data")
		if want := passLine(f.store, filepath.Join(f.store, filepath.FromSlash(metaInf))) + "\n"; log != want {
			t.Fatalf("the gate logged %q, want %q", log, want)
		}
		requireUnchanged(t, f.store, before)
		requireAbsent(t, f.pod, f.bootstrap)
	})
}

// An empty store waits for a nonblank release, reports its source and ID, and leaves the store intact.
func TestAnEmptyStoreWaitsForARelease(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, source, id, text string
		layout                 *storeLayout
		blankReleases          bool
	}{
		{name: "empty store takes pod release", source: "pod", id: "recovery-pod-1", text: "recovery-pod-1\n", layout: &emptyStore},
		{name: "absent store takes bootstrap release", source: "bootstrap", id: "recovery-bootstrap-1", text: "recovery-bootstrap-1\n"},
		{name: "empty JetStream directories take pod release", source: "pod", id: "recovery-pod-2", text: "recovery-pod-2\n", layout: &emptyJetStreamStore},
		{name: "blank releases wait for a trimmed ID", source: "pod", id: "recovery-pod-5", text: "\t recovery-\r\npod-5 \r\n", layout: &emptyStore, blankReleases: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			eachShellWithScript(t, controlledPoll+Script, func(t *testing.T, sh []string) {
				f := newFixture(t)
				if row.layout != nil {
					row.layout.build(t, f.store)
				}
				if row.blankReleases {
					writeFile(t, f.pod, " \t\r\n \r\n")
					writeFile(t, f.bootstrap, "")
				}
				file, unused := f.pod, f.bootstrap
				if row.source == "bootstrap" {
					file, unused = f.bootstrap, f.pod
				}
				before := tree(t, f.store)
				g, step := startGateAtPoll(t, sh, f.args()...)
				release(t, file, row.text)
				if _, err := io.WriteString(step, "\n"); err != nil {
					t.Fatalf("advance the gate's poll: %v", err)
				}
				log := g.passed(t, "the gate to pass on the "+row.source+" release")
				requireReleaseFields(t, log, row.source, file, row.id, f.store)
				requireUnchanged(t, f.store, before)
				if !row.blankReleases {
					requireAbsent(t, unused)
				}
			})
		})
	}
}

// A release file that holds a recovery id when the gate starts passes an empty store at once, with
// no line that it waits; where both release files hold one, the gate takes the pod's.
func TestAReleaseGivenBeforeTheStartPassesAtOnceThePodsFirst(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name           string
		pod, bootstrap string
		source, id     string
	}{
		{"both releases", "recovery-pod-3\n", "recovery-bootstrap-3\n", "pod", "recovery-pod-3"},
		{"the bootstrap release alone", "", "recovery-bootstrap-4\n", "bootstrap", "recovery-bootstrap-4"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			eachShell(t, func(t *testing.T, sh []string) {
				f := newFixture(t)
				emptyStore.build(t, f.store)
				before := tree(t, f.store)
				if row.pod != "" {
					writeFile(t, f.pod, row.pod)
				}
				writeFile(t, f.bootstrap, row.bootstrap)
				file := f.bootstrap
				if row.source == "pod" {
					file = f.pod
				}
				log := startGate(t, sh, f.args()...).passed(t, "the gate's pass on the "+row.source+" release")
				if want := releasedLine(row.source, file, row.id, f.store) + "\n"; log != want {
					t.Fatalf("the gate logged %q, want %q", log, want)
				}
				requireUnchanged(t, f.store, before)
				if row.pod == "" {
					requireAbsent(t, f.pod)
				}
			})
		})
	}
}

// The gate refuses to run without each of its four arguments, given empty or not given, and with a
// fifth: it names what is wrong and its usage, ends with status 2 at once and makes nothing.
func TestTheGateRefusesAMissingOrExtraArgument(t *testing.T) {
	t.Parallel()
	eachShell(t, func(t *testing.T, sh []string) {
		f := newFixture(t)
		for _, row := range []struct {
			name   string
			args   []string
			reason string
		}{
			{"no argument", nil, "missing <store_dir>"},
			{"an empty store_dir", []string{"", testServer, f.pod, f.bootstrap}, "missing <store_dir>"},
			{"no server_name", []string{f.store}, "missing <server_name>"},
			{"an empty server_name", []string{f.store, "", f.pod, f.bootstrap}, "missing <server_name>"},
			{"no pod_release_file", []string{f.store, testServer}, "missing <pod_release_file>"},
			{"an empty pod_release_file", []string{f.store, testServer, "", f.bootstrap}, "missing <pod_release_file>"},
			{"no bootstrap_release_file", []string{f.store, testServer, f.pod}, "missing <bootstrap_release_file>"},
			{"an empty bootstrap_release_file", []string{f.store, testServer, f.pod, ""}, "missing <bootstrap_release_file>"},
			{"a fifth argument", append(f.args(), "extra"), "takes 4 arguments, was given 5"},
		} {
			t.Run(row.name, func(t *testing.T) {
				g := startGate(t, sh, row.args...)
				testwait.Receive(t, "the gate's refusal of "+row.name, g.done)
				var exit *exec.ExitError
				if !errors.As(g.err, &exit) || exit.ExitCode() != 2 {
					t.Fatalf("the gate given %s ended with %v, want status 2; it logged:\n%s", row.name, g.err, g.log.String())
				}
				if want := "start-gate: " + row.reason + "\n" + usageLine + "\n"; g.log.String() != want {
					t.Fatalf("the gate given %s logged %q, want %q", row.name, g.log.String(), want)
				}
			})
		}
		requireAbsent(t, f.store, f.pod, f.bootstrap)
	})
}
