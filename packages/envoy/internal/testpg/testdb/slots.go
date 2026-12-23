package testdb

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"golang.org/x/sys/unix"

	"github.com/sjawhar/envoy/internal/testwait"
)

// SlotConnections is what one slot of a server's budget stands for: one test at work on a test
// database, 20 connections. Merge-group run 46794168303 measured it, sampling pg_stat_activity
// every 2 s: the envoy-go-race-api job's legs at -parallel 8 peaked at 128, 117 and 126 client
// backends, about 15 a test ((128 - 5) / 8), and 20 leaves a margin; the envoy-go job's leg 3
// (cmd/dispatch with up to 8 Dispatch processes beside internal/dispatch/legion and 30 more
// packages under -p 4) peaked at 205. A Dispatch process that cmd/dispatch starts is one slot too,
// as one api test is one Dispatch server on a test database, not store.ConnectionsPerTestProcess;
// on smaller servers testlimits.PoolBudget scales a test Dispatch process's pools down to as little
// as store.MinBudget(), the cap of its pools there, not what it uses. No CI step samples that
// count; a server whose connections run out logs a 53300 refusal (a Bazel target's
// postgres-<port>.log, bazel/postgres/pg_server.sh).
const SlotConnections = 20

// OtherClients is the connections no test binary makes that the slot count leaves for: the
// health checks a server answers beside the tests, a CI Postgres service's or a Bazel target's
// pg_isready and, in a pod, legion-testpg's ensure, whose probe is a psql every 15 s.
const OtherClients = 2

// TestsAtWork is the most tests a binary counts at work when its command line names no
// -test.parallel: go test's default is GOMAXPROCS, which on a many-core box would make every
// binary take every slot. internal/dispatch/api's apiTestParallelism is 8 for the same reason.
const TestsAtWork = 8

const (
	// SlotsEnv names a slot count in place of the server's: a positive integer.
	SlotsEnv = "DISPATCH_TEST_SLOTS"
	// SlotsDirEnv names the budget root, defaulting to os.TempDir()/dispatch-test-slots when unset
	// or empty. A runner that gives each test a TMPDIR of its own (Bazel's TEST_TMPDIR) can share the
	// budget root without sharing temporary files.
	SlotsDirEnv = "DISPATCH_TEST_SLOTS_DIR"
	// SlotHolderEnv is the pid of the binary that holds slots, which it sets for its copies: a
	// test binary it runs inherits it and takes none (copyOf).
	SlotHolderEnv = "DISPATCH_TEST_SLOT_HOLDER"
)

const (
	sharedDirUnixMode  uint32 = 0o777 | unix.S_ISVTX
	sharedFileUnixMode uint32 = 0o666
)

// Slots is what TakeSlots took.
type Slots struct {
	Took, Of  int
	Tests     int
	Processes int
	Copy      bool
	Dir       string
}

var slotsTaken struct {
	once  sync.Once
	slots Slots
	err   error
}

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
// Test binaries sharing one Postgres server and one slot directory share one budget: the slot
// count, the server's connections over SlotConnections (serverSlots) or SlotsEnv's value, as slot
// files in <slot directory>/<system_identifier>, each held by a flock of the binary that took it.
// SlotsDirEnv sets the slot directory, defaulting to os.TempDir()/dispatch-test-slots. Both levels
// of that directory are mode 1777, as /tmp is, and its gate and slot files 0666, set so after they
// are made whatever the umask, so every account sharing that slot directory can share the budget;
// the take follows no symlink there, and writes only a file it made or one already at 0666
// (shareSlotDir, openSharedAt).
// A binary asks for a slot for each test at work (-test.parallel, at most TestsAtWork where the
// command line names none: testsAtWork), one for its harness, and one for each Dispatch process;
// takeSlotsInFD takes them, waits while the budget is spent, and lowers -test.parallel and the
// processes where it takes fewer.
//
// A failure names the server by its host and port only, since adminURL carries a credential. Where
// nothing listens at the server (serverSlots), the error is a *nothingListensError, on which
// MainSlots answers that the binary may run its tests; on any other it answers that it may not.
// TakeSlots itself prints its waiting and took lines to stderr, and at the wait's bound
// testwait.InHelper writes its own give-up line there first (`testwait: testdb.TakeSlots: gave up
// waiting for …`); the error then repeats that text with who holds the slots.
func TakeSlots(adminURL string, processes, fewest int) (Slots, error) {
	slotsTaken.once.Do(func() { slotsTaken.slots, slotsTaken.err = takeSlots(adminURL, processes, fewest) })
	return slotsTaken.slots, slotsTaken.err
}

// MainSlots is TakeSlots for a TestMain: it answers the take and whether the binary may run its
// tests. It parses the command line where nothing has (flag.Parse), as TakeSlots does. Where the
// command line names -test.list (go test -list runs TestMain and no test), it takes nothing and
// answers processes as Processes, and true. Otherwise, where serverErr, Server's error for
// adminURL, is not nil, it writes it to stderr as `testdb: <error>` and answers false, as it does
// where TakeSlots refuses a URL that names no host: a binary whose server's URL does not parse
// would fail each test that opens a database. Where adminURL is empty it takes nothing and answers
// processes as Processes, and true. Where nothing listens at the server, it also takes nothing and
// answers processes and true, after the error's one line on stderr. A test that reaches the server
// once it listens again holds no slot. Otherwise it answers TakeSlots's take and true, or, where
// TakeSlots fails, writes the error to stderr as one line and answers false, for the caller to exit
// 1 without running its tests: a server that answers the take's connect and refuses it, a full one
// (SQLSTATE 53300) among them, ends the binary, since it is the server the budget guards.
// storetest's Run calls it for every package that runs it, and internal/dispatch/store's,
// internal/pgmigrate's and consumernames/pgstore's TestMains for theirs.
func MainSlots(adminURL string, serverErr error, processes, fewest int) (Slots, bool) {
	if !flag.Parsed() {
		flag.Parse()
	}
	if list := flag.Lookup("test.list"); list != nil && list.Value.String() != "" {
		return Slots{Processes: processes}, true
	}
	if serverErr != nil {
		fmt.Fprintln(os.Stderr, "testdb:", serverErr)
		return Slots{}, false
	}
	if adminURL == "" {
		return Slots{Processes: processes}, true
	}
	slots, err := TakeSlots(adminURL, processes, fewest)
	if err != nil {
		fmt.Fprintln(os.Stderr, strings.ReplaceAll(err.Error(), "\n", "; "))
		var none *nothingListensError
		if errors.As(err, &none) {
			return Slots{Processes: processes}, true
		}
		return Slots{}, false
	}
	return slots, true
}

func takeSlots(adminURL string, processes, fewest int) (Slots, error) {
	if !flag.Parsed() {
		flag.Parse()
	}
	tests, err := testsAtWork(os.Args[1:])
	if err != nil {
		return Slots{}, err
	}
	override, err := slotsOverride()
	if err != nil {
		return Slots{}, err
	}
	server, err := url.Parse(adminURL)
	if err != nil || server.Host == "" {
		return Slots{}, errors.New("testdb: DISPATCH_TEST_DATABASE_URL is not a URL naming a Postgres server's host")
	}
	count, id, err := serverSlots(*server)
	if err != nil {
		return Slots{}, err
	}
	if override > 0 {
		count = override
	}
	shared := os.Getenv(SlotsDirEnv)
	if shared == "" {
		shared = filepath.Join(os.TempDir(), "dispatch-test-slots")
	}
	dirFD, dir, err := shareSlotDir(shared, id)
	if err != nil {
		return Slots{}, err
	}
	defer unix.Close(dirFD)
	return takeSlotsInFD(dirFD, dir, server.Host, count, need{tests: tests, processes: processes, fewest: fewest}, os.Stderr)
}

func openat(dirfd int, name string, flags int, mode uint32) (int, error) {
	for {
		fd, err := unix.Openat(dirfd, name, flags, mode)
		if !errors.Is(err, unix.EINTR) {
			return fd, err
		}
	}
}

func mkdirat(dirfd int, name string, mode uint32) error {
	for {
		err := unix.Mkdirat(dirfd, name, mode)
		if !errors.Is(err, unix.EINTR) {
			return err
		}
	}
}

func fstat(fd int, stat *unix.Stat_t) error {
	for {
		err := unix.Fstat(fd, stat)
		if !errors.Is(err, unix.EINTR) {
			return err
		}
	}
}

func fchmod(fd int, mode uint32) error {
	for {
		err := unix.Fchmod(fd, mode)
		if !errors.Is(err, unix.EINTR) {
			return err
		}
	}
}

func openDirNoFollow(parentFD int, name, path string) (int, unix.Stat_t, error) {
	fd, err := openat(parentFD, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, unix.ELOOP) {
			return -1, unix.Stat_t{}, fmt.Errorf("testdb: %s, a directory of the test connection slots, is a symlink, which the take does not follow: %w", path, err)
		}
		if errors.Is(err, unix.ENXIO) {
			return -1, unix.Stat_t{}, fmt.Errorf("testdb: %s, a directory of the test connection slots, is not a directory: %w", path, err)
		}
		return -1, unix.Stat_t{}, fmt.Errorf("testdb: open the directory of the test connection slots: %w", &fs.PathError{Op: "open", Path: path, Err: err})
	}
	var stat unix.Stat_t
	if err := fstat(fd, &stat); err != nil {
		_ = unix.Close(fd)
		return -1, unix.Stat_t{}, fmt.Errorf("testdb: read the directory of the test connection slots: %w", &fs.PathError{Op: "fstat", Path: path, Err: err})
	}
	if uint32(stat.Mode)&unix.S_IFMT != unix.S_IFDIR {
		_ = unix.Close(fd)
		return -1, unix.Stat_t{}, fmt.Errorf("testdb: %s, a directory of the test connection slots, is not a directory", path)
	}
	return fd, stat, nil
}

func shareDirAt(parentFD int, name, path string) (int, error) {
	if err := mkdirat(parentFD, name, sharedDirUnixMode); err != nil && !errors.Is(err, unix.EEXIST) {
		return -1, fmt.Errorf("testdb: make the directory of the test connection slots: %w", &fs.PathError{Op: "mkdir", Path: path, Err: err})
	}
	fd, stat, err := openDirNoFollow(parentFD, name, path)
	if err != nil {
		return -1, err
	}
	if mode := uint32(stat.Mode) & 0o7777; mode != sharedDirUnixMode {
		if err := fchmod(fd, sharedDirUnixMode); err != nil {
			_ = unix.Close(fd)
			return -1, fmt.Errorf("testdb: %s, a directory of the test connection slots, is mode %04o, not %04o, and this account cannot change it (%w): "+
				"another account made it, and its own fchmod may not have run yet, so run again; if the mode stays, that account "+
				"must set it to %04o or remove the directory", path, mode, sharedDirUnixMode, err, sharedDirUnixMode)
		}
	}
	return fd, nil
}

func shareSlotDir(shared, id string) (int, string, error) {
	shared = filepath.Clean(shared)
	rootFD, err := shareDirAt(unix.AT_FDCWD, shared, shared)
	if err != nil {
		return -1, "", err
	}
	defer unix.Close(rootFD)
	dir := filepath.Join(shared, id)
	dirFD, err := shareDirAt(rootFD, id, dir)
	if err != nil {
		return -1, "", err
	}
	return dirFD, dir, nil
}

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
		if dials := dialErrors(err); dials != nil {
			return 0, "", &nothingListensError{host: server.Host, dials: dials}
		}
		return 0, "", fmt.Errorf("testdb: connect to the Postgres server at %s to read its connection budget: %w", server.Host, err)
	}
	defer conn.Close(context.Background())
	const read = `select current_setting('max_connections')::int, current_setting('superuser_reserved_connections')::int,
		coalesce(current_setting('reserved_connections', true), '0')::int, system_identifier::text from pg_control_system()`
	var connections, superuser, reserved int
	var id string
	if err := conn.QueryRow(ctx, read).Scan(&connections, &superuser, &reserved, &id); err != nil {
		return 0, "", fmt.Errorf("testdb: read the connection settings and system identifier of %s: %w", server.Host, err)
	}
	name, err := slotDirName(id)
	if err != nil {
		return 0, "", fmt.Errorf("testdb: the Postgres server at %s answered a %w", server.Host, err)
	}
	return slotCount(connections, superuser, reserved), name, nil
}

type nothingListensError struct {
	host  string
	dials []error
}

func (e *nothingListensError) Error() string {
	texts := make([]string, len(e.dials))
	for i, dial := range e.dials {
		texts[i] = dial.Error()
	}
	return fmt.Sprintf("testdb: nothing listens at %s (%s), so this binary takes no test connection slot there",
		e.host, strings.Join(texts, "; "))
}

func dialErrors(err error) []error {
	var connect *pgconn.ConnectError
	if !errors.As(err, &connect) {
		return nil
	}
	tried := []error{connect.Unwrap()}
	if joined, ok := tried[0].(interface{ Unwrap() []error }); ok {
		tried = joined.Unwrap()
	}
	dials := make([]error, 0, len(tried))
	for _, attempt := range tried {
		dial := refusedOrUnroutedDial(attempt)
		if dial == nil {
			return nil
		}
		dials = append(dials, dial)
	}
	return dials
}

func refusedOrUnroutedDial(attempt error) *net.OpError {
	var dial *net.OpError
	if !errors.As(attempt, &dial) || dial.Op != "dial" {
		return nil
	}
	if !errors.Is(attempt, unix.ECONNREFUSED) && !errors.Is(attempt, unix.EHOSTUNREACH) && !errors.Is(attempt, unix.ENETUNREACH) {
		return nil
	}
	return dial
}

func slotDirName(systemIdentifier string) (string, error) {
	n, err := strconv.ParseInt(systemIdentifier, 10, 64)
	if err != nil {
		return "", fmt.Errorf("system_identifier %q that is no 64-bit integer, so it names no slot directory", systemIdentifier)
	}
	return strconv.FormatInt(n, 10), nil
}

func slotCount(maxConnections, superuserReserved, reserved int) int {
	return max(1, (maxConnections-superuserReserved-reserved-OtherClients)/SlotConnections)
}

type need struct{ tests, processes, fewest int }

func (n need) slots() int { return n.tests + 1 + n.processes }

func takeSlotsInFD(dirFD int, dir, server string, count int, n need, w io.Writer) (Slots, error) {
	started := time.Now()
	holders, err := slotHolders(dirFD, dir)
	if err != nil {
		return Slots{}, err
	}
	if holder, ok := copyOf(holders); ok {
		fmt.Fprintf(w, "testdb: a copy of pid %d, which holds slots on %s: taking none\n", holder, server)
		return Slots{Of: count, Tests: n.tests, Processes: n.processes, Copy: true, Dir: dir}, nil
	}
	k := min(n.slots(), count)
	take, err := openTake(dirFD, dir, count, k)
	if err != nil {
		return Slots{}, err
	}
	what := fmt.Sprintf("%d of %d test connection slots on %s in %s", k, count, server, dir)
	var failed error
	waiting := false
	err = testwait.InHelper("testdb.TakeSlots", what, func() bool {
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
	return Slots{Took: k, Of: count, Tests: tests, Processes: processes, Dir: dir}, nil
}

type take struct {
	dirFD    int
	dir      string
	count, k int
	gate     *os.File
	gated    bool
	files    []*os.File
	has      []bool
	held     int
	owner    []byte
}

func openTake(dirFD int, dir string, count, k int) (*take, error) {
	gate, err := openSharedAt(dirFD, "gate", filepath.Join(dir, "gate"))
	if err != nil {
		return nil, fmt.Errorf("testdb: open the gate of the test connection slots: %w", err)
	}
	owner := fmt.Sprintf("%d %s\n", os.Getpid(), filepath.Base(flag.CommandLine.Name()))
	return &take{dirFD: dirFD, dir: dir, count: count, k: k, gate: gate, files: make([]*os.File, count), has: make([]bool, count), owner: []byte(owner)}, nil
}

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
			name := "slot-" + strconv.Itoa(i)
			slot, err := openSharedAt(t.dirFD, name, filepath.Join(t.dir, name))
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

type openatFunc func(dirfd int, name string, flags int, mode uint32) (int, error)

type fstatFunc func(fd int, stat *unix.Stat_t) error

const sharedModeWait = time.Second

const sharedModePace = 10 * time.Millisecond

func openSharedAt(dirFD int, name, path string) (*os.File, error) {
	return openSharedAtWith(dirFD, name, path, openat, fstat)
}

func openSharedAtWith(dirFD int, name, path string, openFn openatFunc, fstatFn fstatFunc) (*os.File, error) {
	const (
		baseFlags = unix.O_RDWR | unix.O_NOFOLLOW | unix.O_NONBLOCK | unix.O_NOCTTY | unix.O_CLOEXEC
		attempts  = 8
	)
	until := time.Now().Add(sharedModeWait)
	for races := 0; ; {
		fd, err := openFn(dirFD, name, baseFlags, 0)
		switch {
		case err == nil:
			return sharedFileFound(fd, path, until, fstatFn)
		case errors.Is(err, unix.EACCES) && time.Now().Before(until):
			time.Sleep(sharedModePace)
			continue
		case errors.Is(err, unix.EACCES):
			return nil, fmt.Errorf("%s is closed to this account after %v (%w)", path, sharedModeWait, err)
		case !errors.Is(err, unix.ENOENT):
			return nil, &fs.PathError{Op: "open", Path: path, Err: err}
		}
		fd, err = openFn(dirFD, name, baseFlags|unix.O_CREAT|unix.O_EXCL, sharedFileUnixMode)
		if err == nil {
			if err := fchmod(fd, sharedFileUnixMode); err != nil {
				_ = unix.Close(fd)
				return nil, &fs.PathError{Op: "fchmod", Path: path, Err: err}
			}
			return os.NewFile(uintptr(fd), path), nil
		}
		if !errors.Is(err, unix.EEXIST) {
			return nil, &fs.PathError{Op: "open", Path: path, Err: err}
		}
		if races++; races == attempts {
			return nil, &fs.PathError{Op: "open", Path: path, Err: err}
		}
	}
}

func sharedFileFound(fd int, path string, until time.Time, fstatFn fstatFunc) (*os.File, error) {
	for {
		var stat unix.Stat_t
		if err := fstatFn(fd, &stat); err != nil {
			_ = unix.Close(fd)
			return nil, &fs.PathError{Op: "fstat", Path: path, Err: err}
		}
		if uint32(stat.Mode)&unix.S_IFMT != unix.S_IFREG {
			_ = unix.Close(fd)
			return nil, fmt.Errorf("%s is not a regular file", path)
		}
		mode := uint32(stat.Mode) & 0o7777
		if mode == sharedFileUnixMode {
			return os.NewFile(uintptr(fd), path), nil
		}
		if !time.Now().Before(until) {
			_ = unix.Close(fd)
			return nil, fmt.Errorf("%s is mode %04o, not %04o, after %v: the take writes only a file it made or one "+
				"every account may already write; remove it, if a run of this account that ended before setting its "+
				"mode left it so", path, mode, sharedFileUnixMode, sharedModeWait)
		}
		time.Sleep(sharedModePace)
	}
}

func (t *take) waitingOn() string {
	text := heldBy(t.dirFD, t.dir)
	if !t.gated {
		if pid, name, ok := readOwner(t.gate); ok {
			text += fmt.Sprintf("; the gate held by pid %d (%s)", pid, name)
		}
	}
	return text
}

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

func own(file *os.File, owner []byte) error {
	if _, err := file.WriteAt(owner, 0); err != nil {
		return fmt.Errorf("testdb: write the holder of %s: %w", file.Name(), err)
	}
	if err := file.Truncate(int64(len(owner))); err != nil {
		return fmt.Errorf("testdb: write the holder of %s: %w", file.Name(), err)
	}
	return nil
}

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

type holder struct {
	pid   int
	name  string
	slots int
}

func slotHolders(dirFD int, dir string) ([]holder, error) {
	fd, err := openat(dirFD, ".", unix.O_RDONLY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("testdb: read the test connection slots: %w", &fs.PathError{Op: "open", Path: dir, Err: err})
	}
	file := os.NewFile(uintptr(fd), dir)
	entries, err := file.ReadDir(-1)
	_ = file.Close()
	if err != nil {
		return nil, fmt.Errorf("testdb: read the test connection slots: %w", err)
	}
	var holders []holder
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), "slot-") {
			continue
		}
		pid, name, ok := lockedBy(dirFD, entry.Name())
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

func lockedBy(dirFD int, name string) (int, string, bool) {
	fd, err := openat(dirFD, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	if err != nil {
		return 0, "", false
	}
	var stat unix.Stat_t
	if err := fstat(fd, &stat); err != nil || uint32(stat.Mode)&unix.S_IFMT != unix.S_IFREG {
		_ = unix.Close(fd)
		return 0, "", false
	}
	file := os.NewFile(uintptr(fd), name)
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

func heldBy(dirFD int, dir string) string {
	holders, err := slotHolders(dirFD, dir)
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
