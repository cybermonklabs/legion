package testdb

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sys/unix"

	"github.com/sjawhar/envoy/internal/testwait"
)

// SlotConnections is what one slot of a server's budget stands for: one test at work on a test
// database, 20 connections. Merge-group run 46794168303, sampled every 2 s from pg_stat_activity
// as the race-api job samples, measured it: envoy-go-race-api's legs at -parallel 8 peaked at
// 128, 117 and 126 client backends, about 15 a test ((128 - 5) / 8), and 20 leaves a margin;
// envoy-go leg 3 (cmd/dispatch with up to 8 Dispatch processes beside
// internal/dispatch/legion and 30 more packages under -p 4) peaked at 205. A Dispatch process
// that cmd/dispatch starts is one slot too, as one api test is one Dispatch server on a test
// database, not store.ConnectionsPerProcess's 120; each leg's sampler prints its peak against
// max_connections, which is what watches that count.
const SlotConnections = 20

// OtherClients is the connections no test binary makes that the slot count leaves for: CI's
// connection sampler and its health check's pg_isready.
const OtherClients = 2

// TestsAtWork is the most tests a binary counts at work when its command line names no
// -test.parallel: go test's default is GOMAXPROCS, which on a many-core box would make every
// binary take every slot. internal/dispatch/api's apiTestParallelism is 8 for the same reason.
const TestsAtWork = 8

const (
	// SlotsEnv names a slot count in place of the server's: a positive integer.
	SlotsEnv = "DISPATCH_TEST_SLOTS"
	// SlotsDirEnv names the budget root, defaulting to os.TempDir()/dispatch-test-slots when unset
	// or empty. A sandboxed runner can share the budget root without sharing temporary files.
	SlotsDirEnv = "DISPATCH_TEST_SLOTS_DIR"
	// SlotHolderEnv is the pid of the binary that holds slots, which it sets for its copies: a
	// test binary it runs inherits it and takes none (copyOf).
	SlotHolderEnv = "DISPATCH_TEST_SLOT_HOLDER"
)

const (
	// sharedDirMode is the mode of both levels of the slot directory, /tmp's: every account makes
	// files there, and only a file's owner removes or renames it.
	sharedDirMode = 0o777 | os.ModeSticky
	// sharedFileMode is the mode of the gate and of each slot file: every account opens them to
	// write.
	sharedFileMode os.FileMode = 0o666
)

// Slots is what TakeSlots took.
type Slots struct {
	Took, Of  int    // slots held, and the slot count of the server
	Tests     int    // the binary's -test.parallel after the take
	Processes int    // the Dispatch processes the binary may run at once after the take
	Copy      bool   // a copy of a binary that holds slots: it took none
	Dir       string // the directory of the server's slot files
	HolderPID int    // actual owner resolved from the current slot locks, including a copy's owner
}

// slotsTaken is TakeSlots's one answer in this process.
var slotsTaken struct {
	once  sync.Once
	slots Slots
	err   error
}

// heldSlots are the slot files this process took, kept for the life of the process and never
// unlocked: an os.File no variable refers to is closed by its finalizer, which would drop its
// lock while the binary's tests still run. The kernel drops every lock when the process ends,
// however it ends, which is what frees a crashed or killed binary's slots.
var heldSlots []*os.File

// TakeSlots takes this test binary's slots of the budget of the server adminURL names
// (DISPATCH_TEST_DATABASE_URL's value), for a binary that runs, beside its tests, up to processes
// Dispatch server processes at once and can run with no fewer than fewest (0 and 0 for every
// binary but cmd/dispatch's and infra/core's natslive one: testlimits.MaxProcessesAtOnce and
// testlimits.FewestProcesses in cmd/dispatch, 2 x len(testnats.Images) for both in infra/core).
// It parses the command line where nothing has (flag.Parse), so a TestMain sets its own flag
// defaults before calling it. It is called once per process, from TestMain before m.Run; a second
// call answers the first's result.
//
// Every test binary on a machine shares its server's budget: the slot count, the server's
// connections over SlotConnections (serverSlots) or SlotsEnv's value, as slot files in one
// directory per server, <budget root>/<system_identifier>, each held by a flock of the binary
// that took it. SlotsDirEnv sets the root, defaulting to os.TempDir()/dispatch-test-slots.
// Both levels of that directory are mode 1777, as /tmp is, and its gate and slot files 0666, set
// so after they are made whatever the umask, so every account on the machine shares the one
// budget; the take follows no symlink there (shareDir, openShared).
// A binary asks for a slot for each test at work (-test.parallel, at most TestsAtWork where the
// command line names none: testsAtWork), one for its harness, and one for each Dispatch process;
// takeSlotsIn takes them, waits while the budget is spent, and lowers -test.parallel and the
// processes where it takes fewer.
//
// A failure names the server by its host and port only, since adminURL carries a credential. The
// caller prints the error and exits 1 without running its tests. TakeSlots itself prints its
// waiting and took lines to stderr, and at the wait's bound testwait.InHelper writes its own
// give-up line there first (`testwait: testdb.TakeSlots: gave up waiting for …`); the error then
// repeats that text with who holds the slots.
func TakeSlots(adminURL string, processes, fewest int) (Slots, error) {
	slotsTaken.once.Do(func() { slotsTaken.slots, slotsTaken.err = takeSlots(adminURL, processes, fewest) })
	return slotsTaken.slots, slotsTaken.err
}

// MainSlots is TakeSlots for a TestMain: it answers the take and whether the binary may run its
// tests. It parses the command line where nothing has (flag.Parse), as TakeSlots does. Where
// adminURL is empty, or the command line names -test.list (go test -list runs TestMain and no test,
// and packages/envoy/scripts/database-skips.sh runs it in CI), it takes nothing and answers
// processes as Processes, and true. Otherwise it answers TakeSlots's take and true, or, where
// TakeSlots fails, writes the error to stderr as one line and answers false, for the caller to
// exit 1 without running its tests. storetest's Run calls it for every package that runs it, and
// internal/dispatch/store's, internal/pgmigrate's and infra/core's natslive TestMains for theirs.
func MainSlots(adminURL string, processes, fewest int) (Slots, bool) {
	if !flag.Parsed() {
		flag.Parse()
	}
	if list := flag.Lookup("test.list"); adminURL == "" || list != nil && list.Value.String() != "" {
		return Slots{Processes: processes}, true
	}
	slots, err := TakeSlots(adminURL, processes, fewest)
	if err != nil {
		fmt.Fprintln(os.Stderr, strings.ReplaceAll(err.Error(), "\n", "; "))
		return Slots{}, false
	}
	return slots, true
}

// takeSlots is TakeSlots's one take.
func takeSlots(adminURL string, processes, fewest int) (Slots, error) {
	if !flag.Parsed() {
		flag.Parse()
	}
	tests, err := testsAtWork(os.Args[1:])
	if err != nil {
		return Slots{}, err
	}
	// url.Parse's error quotes the URL, which carries a credential, so the text is fixed.
	server, err := url.Parse(adminURL)
	if err != nil || server.Host == "" {
		return Slots{}, errors.New("testdb: DISPATCH_TEST_DATABASE_URL is not a URL naming a Postgres server's host")
	}
	count, id, err := serverSlots(*server)
	if err != nil {
		return Slots{}, err
	}
	dir, count, err := slotDirectory(id, count)
	if err != nil {
		return Slots{}, err
	}
	return takeSlotsIn(dir, server.Host, count, need{tests: tests, processes: processes, fewest: fewest}, os.Stderr)
}

// slotDirectory applies the configured count and prepares both shared directory levels for id.
func slotDirectory(id string, count int) (string, int, error) {
	override, err := slotsOverride()
	if err != nil {
		return "", 0, err
	}
	if override > 0 {
		count = override
	}
	shared := os.Getenv(SlotsDirEnv)
	if shared == "" {
		shared = filepath.Join(os.TempDir(), "dispatch-test-slots")
	}
	dir := filepath.Join(shared, id)
	for _, level := range []string{shared, dir} {
		if err := shareDir(level); err != nil {
			return "", 0, err
		}
	}
	return dir, count, nil
}

// shareDir makes dir, one level of the slot directory, where it is missing, and sets its mode to
// sharedDirMode whatever the umask, so every account on the machine shares the one budget. It
// answers an error naming dir where dir is a symlink or not a directory, and where its mode is
// another that this account cannot change: another account's binary made it so, and removing it
// lets the next binary make it again.
func shareDir(dir string) error {
	if err := os.Mkdir(dir, sharedDirMode); err != nil && !errors.Is(err, os.ErrExist) {
		return fmt.Errorf("testdb: make the directory of the test connection slots: %w", err)
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("testdb: read the directory of the test connection slots: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("testdb: %s, a directory of the test connection slots, is a symlink, which the take does not follow", dir)
	}
	if !info.IsDir() {
		return fmt.Errorf("testdb: %s, a directory of the test connection slots, is not a directory", dir)
	}
	if mode := info.Mode() & (os.ModePerm | os.ModeSticky); mode != sharedDirMode {
		if err := os.Chmod(dir, sharedDirMode); err != nil {
			return fmt.Errorf("testdb: %s, a directory of the test connection slots, is mode %s, not %s, and this account cannot change it (%w): "+
				"another account's test binary made it so, and this account cannot share its slots; removing it lets the next test binary make it again",
				dir, octal(mode), octal(sharedDirMode), err)
		}
	}
	return nil
}

// octal is mode's permission bits and sticky bit as chmod writes them: 1777 for /tmp's.
func octal(mode os.FileMode) string {
	bits := uint32(mode.Perm())
	if mode&os.ModeSticky != 0 {
		bits |= 0o1000
	}
	return fmt.Sprintf("%04o", bits)
}

// testsAtWork is the binary's tests at work at once: -test.parallel's value where the command
// line, args, names the flag, and otherwise that value but at most TestsAtWork, which it then sets
// as the flag's value so testing runs no more at once.
func testsAtWork(args []string) (int, error) {
	parallel := flag.Lookup("test.parallel")
	if parallel == nil {
		return 0, errors.New("testdb: TakeSlots runs in a test binary, and this process has no -test.parallel flag")
	}
	tests, err := strconv.Atoi(parallel.Value.String())
	if err != nil {
		return 0, fmt.Errorf("testdb: read -test.parallel: %w", err)
	}
	if namesParallel(args) || tests <= TestsAtWork {
		return tests, nil
	}
	if err := flag.Set("test.parallel", strconv.Itoa(TestsAtWork)); err != nil {
		return 0, fmt.Errorf("testdb: set -test.parallel to %d: %w", TestsAtWork, err)
	}
	return TestsAtWork, nil
}

// namesParallel reports whether args, a test binary's command line, name -test.parallel, with one
// dash or two, its value after an equals sign or in the next argument. The flag package reads no
// flag past "--".
func namesParallel(args []string) bool {
	for _, arg := range args {
		if arg == "--" {
			return false
		}
		name, isFlag := strings.CutPrefix(arg, "-")
		if !isFlag {
			continue
		}
		name, _, _ = strings.Cut(strings.TrimPrefix(name, "-"), "=")
		if name == "test.parallel" {
			return true
		}
	}
	return false
}

// slotsOverride is SlotsEnv's slot count, 0 where the variable is unset, and an error naming the
// variable and its value where that is not a positive integer.
func slotsOverride() (int, error) {
	value, set := os.LookupEnv(SlotsEnv)
	if !set {
		return 0, nil
	}
	count, err := strconv.Atoi(value)
	if err != nil || count < 1 {
		return 0, fmt.Errorf("testdb: %s=%q is not a positive integer", SlotsEnv, value)
	}
	return count, nil
}

// serverSlots reads the slot count of server and its system identifier, which names its slot
// directory, in one statement on one connection to its postgres database, closed before any wait.
// The count is max_connections less superuser_reserved_connections, reserved_connections and
// OtherClients, over SlotConnections, and at least 1: 50 for CI's max_connections 1015.
// reserved_connections is PostgreSQL 16's; current_setting's missing_ok answers null for it on a
// server before 16, which reserves none. pg_control_system() needs no superuser. The connect is
// bounded as a TestMain's are (WithConnectEnd with testwait.MainGiveUpAt), and the read by the
// same end.
func serverSlots(server url.URL) (int, string, error) {
	end, bounded := testwait.MainGiveUpAt()
	admin, err := WithConnectEnd(DatabaseURL(server, "postgres"), end, bounded)
	if err != nil {
		return 0, "", err
	}
	ctx := context.Background()
	if bounded {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, TimeoutUntil(end))
		defer cancel()
	}
	conn, err := pgx.Connect(ctx, admin)
	if err != nil {
		return 0, "", fmt.Errorf("testdb: connect to the Postgres server at %s to read its connection budget: %w", server.Host, err)
	}
	defer conn.Close(context.Background())
	return readServerSlots(ctx, conn, server.Host)
}

// readServerSlots reads the same budget and server identity for test binaries and other processes.
func readServerSlots(ctx context.Context, conn *pgx.Conn, server string) (int, string, error) {
	const read = `select current_setting('max_connections')::int, current_setting('superuser_reserved_connections')::int,
		coalesce(current_setting('reserved_connections', true), '0')::int, system_identifier::text from pg_control_system()`
	var connections, superuser, reserved int
	var id string
	if err := conn.QueryRow(ctx, read).Scan(&connections, &superuser, &reserved, &id); err != nil {
		return 0, "", fmt.Errorf("testdb: read the connection settings and system identifier of %s: %w", server, err)
	}
	return max(1, (connections-superuser-reserved-OtherClients)/SlotConnections), id, nil
}

// need is what one binary asks of a server's budget: its tests at work at once, the Dispatch
// server processes it runs beside them at once, and the fewest of those it can run with.
type need struct{ tests, processes, fewest int }

// slots is the slots n asks for: one for each test, one for the binary's harness (its template
// connection, its admin pool and its copies), and one for each Dispatch process.
func (n need) slots() int { return n.tests + 1 + n.processes }

// takeSlotsIn is TakeSlots's take of a binary of need n, of the count slots of dir, the slot
// directory of the server named server (its host:port, which the lines print); it writes its
// lines to w.
//
// A copy of a binary that holds slots takes none and waits for none (copyOf). Every other binary
// takes k, n's slots but at most count: it locks dir's gate, then slot-0 .. slot-<count-1> until it
// holds k, each with LOCK_EX|LOCK_NB and, while one is held elsewhere, again at testwait's pace
// until testwait.InHelper's bound; it writes its pid and name into each file it locks, frees the
// gate once it holds k, and keeps its slots until it ends (heldSlots). There is no deadlock: a
// binary waits only before its take is done, never while it holds the slots of a finished take,
// and only the gate's holder waits while it holds slots, for slots that binaries free as they end.
//
// With k below n's slots it runs fewer: tests' = max(1, tests*(k-1)/(slots-1)), set as
// -test.parallel, and processes' = max(fewest, processes*(k-1)/(slots-1)). So with k >= 2 a binary
// with no processes uses at most its slots, k-1 tests beside its harness, and at a slot count of 1
// binaries run one after the other. A binary runs past its slots in two cases: where its heaviest
// test and its harness need more than its take, as a take of 1 slot runs one test beside its
// harness; and in cmd/dispatch, which runs at least fewest processes however few slots it took.
//
// At the bound it frees what it took and answers InHelper's error and who holds the slots. It
// answers any other failure, of a file or a lock, with an error naming it.
func takeSlotsIn(dir, server string, count int, n need, w io.Writer) (Slots, error) {
	return takeSlotsWaiting(dir, server, count, n, w, func(what string, holds func() bool) error {
		return testwait.InHelper("testdb.TakeSlots", what, holds)
	})
}

// takeSlotsWaiting shares the complete take, copy detection and ownership with a caller's wait.
func takeSlotsWaiting(dir, server string, count int, n need, w io.Writer, wait func(string, func() bool) error) (Slots, error) {
	started := time.Now()
	holders, err := slotHolders(dir)
	if err != nil {
		return Slots{}, err
	}
	if holder, ok := copyOf(holders); ok {
		fmt.Fprintf(w, "testdb: a copy of pid %d, which holds slots on %s: taking none\n", holder, server)
		return Slots{Of: count, Tests: n.tests, Processes: n.processes, Copy: true, Dir: dir, HolderPID: holder}, nil
	}
	k := min(n.slots(), count)
	take, err := openTake(dir, count, k)
	if err != nil {
		return Slots{}, err
	}
	what := fmt.Sprintf("%d of %d test connection slots on %s in %s", k, count, server, dir)
	var failed error
	waiting := false
	err = wait(what, func() bool {
		done, err := take.try()
		if err != nil {
			failed = err
			return true
		}
		if !done && !waiting {
			waiting = true
			fmt.Fprintf(w, "testdb: waiting for %s; %s\n", what, take.waitingOn())
		}
		return done
	})
	if err != nil {
		return Slots{}, take.giveUp(err, true)
	}
	if failed != nil {
		return Slots{}, take.giveUp(failed, false)
	}
	tests, processes := n.tests, n.processes
	if k < n.slots() {
		tests = max(1, n.tests*(k-1)/(n.slots()-1))
		processes = min(n.processes, max(n.fewest, n.processes*(k-1)/(n.slots()-1)))
	}
	line := fmt.Sprintf("testdb: took %d of %d test connection slots on %s after %s", k, count, server, time.Since(started).Round(time.Millisecond))
	if tests < n.tests {
		if err := flag.Set("test.parallel", strconv.Itoa(tests)); err != nil {
			return Slots{}, take.giveUp(fmt.Errorf("testdb: set -test.parallel to %d: %w", tests, err), false)
		}
		line += fmt.Sprintf("; -test.parallel %d -> %d", n.tests, tests)
	}
	if processes < n.processes {
		line += fmt.Sprintf("; Dispatch processes %d -> %d", n.processes, processes)
	}
	if err := os.Setenv(SlotHolderEnv, strconv.Itoa(os.Getpid())); err != nil {
		return Slots{}, take.giveUp(fmt.Errorf("testdb: set %s: %w", SlotHolderEnv, err), false)
	}
	take.keep()
	fmt.Fprintln(w, line)
	return Slots{Took: k, Of: count, Tests: tests, Processes: processes, Dir: dir, HolderPID: os.Getpid()}, nil
}

// take is one binary's take of slots in progress: dir's gate, whether it holds it, each slot file
// it has opened, and which of count's slots it holds and how many, until it holds k.
type take struct {
	dir      string
	count, k int
	gate     *os.File
	gated    bool
	// files[i] is slot-<i>, opened at the first try that reaches it and kept open to the take's
	// end, so a wait asks the lock again on the same file rather than opening it anew at each try:
	// an open file that holds no lock blocks no other binary's flock.
	files []*os.File
	has   []bool // has[i]: the take holds slot-<i>
	held  int    // how many slots the take holds: the true entries of has
	owner []byte // what the take writes into each file it locks: "<pid> <name>\n" (openTake)
}

// openTake opens dir's gate (openShared) for a take of k of count slots.
func openTake(dir string, count, k int) (*take, error) {
	gate, err := openShared(filepath.Join(dir, "gate"))
	if err != nil {
		return nil, fmt.Errorf("testdb: open the gate of the test connection slots: %w", err)
	}
	// The binary's name is read from flag.CommandLine, which the flag package names after the
	// command line's first word, rather than from that word itself: a test helper whose files name
	// it counts, for .github/scripts/testcontainers_links.py, as starting its own test binary, and
	// so would forbid testcontainers to every package whose tests import this one.
	owner := fmt.Sprintf("%d %s\n", os.Getpid(), filepath.Base(flag.CommandLine.Name()))
	return &take{dir: dir, count: count, k: k, gate: gate, files: make([]*os.File, count), has: make([]bool, count), owner: []byte(owner)}, nil
}

// try is one try of the take: it locks the gate where it does not hold it yet, then each free
// slot until it holds k, and reports whether it does.
func (t *take) try() (bool, error) {
	if !t.gated {
		locked, err := tryLock(t.gate)
		if err != nil || !locked {
			return false, err
		}
		t.gated = true
		if err := own(t.gate, t.owner); err != nil {
			return false, err
		}
	}
	for i := 0; i < t.count && t.held < t.k; i++ {
		if t.has[i] {
			continue
		}
		if t.files[i] == nil {
			slot, err := openShared(filepath.Join(t.dir, "slot-"+strconv.Itoa(i)))
			if err != nil {
				return false, fmt.Errorf("testdb: open a test connection slot: %w", err)
			}
			t.files[i] = slot
		}
		locked, err := tryLock(t.files[i])
		if err != nil {
			return false, err
		}
		if !locked {
			continue
		}
		t.has[i] = true
		t.held++
		if err := own(t.files[i], t.owner); err != nil {
			return false, err
		}
	}
	return t.held == t.k, nil
}

// openShared opens the gate or a slot file at path to read and write, made where it is missing,
// and sets its mode to sharedFileMode whatever the umask. It follows no symlink (O_NOFOLLOW): every
// account makes files in the slot directory, so a symlink there may be another account's, and the
// take truncates and writes each file it locks (own). It answers an error naming the file where
// its mode is another that this account cannot change: another account made it so.
func openShared(path string) (*os.File, error) {
	// Both calls mask sharedFileMode, which holds no execute bit already, because testexec's
	// fork-lock check (withoutExecuteBit, modeOf) proves a mode has none only from literals and
	// masks, never from a named constant.
	file, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|unix.O_NOFOLLOW, sharedFileMode&^0o111)
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err != nil {
		file.Close()
		return nil, err
	}
	if mode := info.Mode().Perm(); mode != sharedFileMode {
		if err := file.Chmod(sharedFileMode &^ 0o111); err != nil {
			file.Close()
			return nil, fmt.Errorf("%s is mode %s, not %s, and this account cannot change it (%w): another account made it so", path, octal(mode), octal(sharedFileMode), err)
		}
	}
	return file, nil
}

// waitingOn is who holds the slots the take waits for (heldBy), and the gate's holder where the
// take does not hold the gate and the holder's line in it reads.
func (t *take) waitingOn() string {
	text := heldBy(t.dir)
	if !t.gated {
		if pid, name, ok := readOwner(t.gate); ok {
			text += fmt.Sprintf("; the gate held by pid %d (%s)", pid, name)
		}
	}
	return text
}

// giveUp ends a take that failed with err, and answers err: it frees the slots the take holds and
// closes every slot file it opened, then, where the wait reached its bound (waited), adds who holds
// the slots it waited for, and frees the gate.
func (t *take) giveUp(err error, waited bool) error {
	for _, file := range t.files {
		if file != nil {
			file.Close()
		}
	}
	if waited {
		err = fmt.Errorf("%w; %s", err, t.waitingOn())
	}
	t.gate.Close()
	return err
}

// keep ends a take that holds its k slots: it frees the gate, closes each slot file it opened and
// holds no lock on, and keeps the slots locked for the life of the process (heldSlots).
func (t *take) keep() {
	_ = unix.Flock(int(t.gate.Fd()), unix.LOCK_UN)
	t.gate.Close()
	for i, file := range t.files {
		switch {
		case t.has[i]:
			heldSlots = append(heldSlots, file)
		case file != nil:
			file.Close()
		}
	}
}

// tryLock takes LOCK_EX|LOCK_NB on file, and reports whether it did: false where another open
// file description holds a lock on the file.
func tryLock(file *os.File) (bool, error) {
	err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB)
	if errors.Is(err, unix.EWOULDBLOCK) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("testdb: lock %s: %w", file.Name(), err)
	}
	return true, nil
}

// own writes owner into file, which this process has just locked, in place of what its last
// holder wrote. It writes before it truncates, so a reader sees the last holder's line or this
// one's first, never an empty file (readOwner reads the first line).
func own(file *os.File, owner []byte) error {
	if _, err := file.WriteAt(owner, 0); err != nil {
		return fmt.Errorf("testdb: write the holder of %s: %w", file.Name(), err)
	}
	if err := file.Truncate(int64(len(owner))); err != nil {
		return fmt.Errorf("testdb: write the holder of %s: %w", file.Name(), err)
	}
	return nil
}

// readOwner is the pid and name the first line of file names ("<pid> <name>"), and false where
// that line names none.
func readOwner(file *os.File) (int, string, bool) {
	buf := make([]byte, 512)
	n, err := file.ReadAt(buf, 0)
	if err != nil && !errors.Is(err, io.EOF) {
		return 0, "", false
	}
	line, _, _ := strings.Cut(string(buf[:n]), "\n")
	pidText, name, ok := strings.Cut(line, " ")
	pid, err := strconv.Atoi(pidText)
	if !ok || err != nil || pid <= 0 {
		return 0, "", false
	}
	return pid, name, true
}

// holder is a binary that holds slots of a directory right now: its pid, its name, and how many
// slots it holds.
type holder struct {
	pid   int
	name  string
	slots int
}

// slotHolders is the binaries that hold slot files of dir right now, in pid order. A file's holder
// is the pid its content names, where a LOCK_EX|LOCK_NB flock on a new descriptor of the file
// fails because a lock is held on it; a file no lock is held on is held by nobody, whatever it
// names, so a binary that ended, or a process that has since been given its pid, holds nothing.
func slotHolders(dir string) ([]holder, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("testdb: read the test connection slots: %w", err)
	}
	var holders []holder
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), "slot-") {
			continue
		}
		pid, name, ok := lockedBy(filepath.Join(dir, entry.Name()))
		if !ok {
			continue
		}
		i := slices.IndexFunc(holders, func(h holder) bool { return h.pid == pid })
		if i < 0 {
			holders = append(holders, holder{pid: pid, name: name})
			i = len(holders) - 1
		}
		holders[i].slots++
	}
	slices.SortFunc(holders, func(a, b holder) int { return cmp.Compare(a.pid, b.pid) })
	return holders, nil
}

// lockedBy is the pid and name the slot file at path names, where a lock is held on it right now;
// it follows no symlink, as openShared does not. A probe lock that it takes, on a file no lock is
// held on, it releases and closes at once.
func lockedBy(path string) (int, string, bool) {
	file, err := os.OpenFile(path, os.O_RDONLY|unix.O_NOFOLLOW, 0)
	if err != nil {
		return 0, "", false
	}
	defer file.Close()
	locked, err := tryLock(file)
	if err != nil {
		return 0, "", false
	}
	if locked {
		_ = unix.Flock(int(file.Fd()), unix.LOCK_UN)
		return 0, "", false
	}
	return readOwner(file)
}

// heldBy says who holds dir's slots right now (slotHolders), by pid in pid order:
// "held by pid <p> (<name>) x<slots>, …", or "held by nobody yet".
func heldBy(dir string) string {
	holders, err := slotHolders(dir)
	if err != nil {
		return err.Error()
	}
	if len(holders) == 0 {
		return "held by nobody yet"
	}
	parts := make([]string, len(holders))
	for i, h := range holders {
		parts[i] = fmt.Sprintf("pid %d (%s) x%d", h.pid, h.name, h.slots)
	}
	return "held by " + strings.Join(parts, ", ")
}

// copyOf is the pid of the binary this one is a copy of, which takes no slots: the pid
// SlotHolderEnv names, where that is another process and holds slots of the directory right now
// (holders), or else this process's parent, where it holds them. A variable left over from a
// binary that ended, or naming a pid the system has given another process, holds no lock, so it
// exempts nothing.
func copyOf(holders []holder) (int, bool) {
	holds := func(pid int) bool {
		return slices.ContainsFunc(holders, func(h holder) bool { return h.pid == pid })
	}
	if pid, err := strconv.Atoi(os.Getenv(SlotHolderEnv)); err == nil && pid != os.Getpid() && holds(pid) {
		return pid, true
	}
	if parent := os.Getppid(); holds(parent) {
		return parent, true
	}
	return 0, false
}
