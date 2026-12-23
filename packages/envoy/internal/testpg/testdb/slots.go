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
	// sharedDirUnixMode is the POSIX mode of both levels of the slot directory, /tmp's (01777):
	// every account makes files there, and only a file's owner removes or renames it. It uses
	// unix.S_ISVTX rather than os.ModeSticky (0x100000), which is a Go FileMode bit and must not
	// be passed to unix.Mkdirat or unix.Fchmod.
	sharedDirUnixMode uint32 = 0o777 | unix.S_ISVTX
	// sharedFileUnixMode is the POSIX mode of the gate and of each slot file: every account opens
	// them to write.
	sharedFileUnixMode uint32 = 0o666
)

// Slots is what TakeSlots took.
type Slots struct {
	Took, Of  int    // slots held, and the slot count of the server
	Tests     int    // the binary's -test.parallel after the take
	Processes int    // the Dispatch processes the binary may run at once after the take
	Copy      bool   // a copy of a binary that holds slots: it took none
	Dir       string // the directory of the server's slot files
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
// internal/pgmigrate's, consumernames/pgstore's and infra/core's natslive TestMains for theirs.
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

// takeSlots is TakeSlots's one take.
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
	// url.Parse's error quotes the URL, which carries a credential, so the text is fixed.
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

// openat is unix.Openat, asked again when a signal interrupted it, as os.OpenFile asks.
func openat(dirfd int, name string, flags int, mode uint32) (int, error) {
	for {
		fd, err := unix.Openat(dirfd, name, flags, mode)
		if !errors.Is(err, unix.EINTR) {
			return fd, err
		}
	}
}

// mkdirat is unix.Mkdirat, asked again when a signal interrupted it, as openat asks.
func mkdirat(dirfd int, name string, mode uint32) error {
	for {
		err := unix.Mkdirat(dirfd, name, mode)
		if !errors.Is(err, unix.EINTR) {
			return err
		}
	}
}

// fstat is unix.Fstat, asked again when a signal interrupted it, as openat asks.
func fstat(fd int, stat *unix.Stat_t) error {
	for {
		err := unix.Fstat(fd, stat)
		if !errors.Is(err, unix.EINTR) {
			return err
		}
	}
}

// fchmod is unix.Fchmod, asked again when a signal interrupted it, as openat asks.
func fchmod(fd int, mode uint32) error {
	for {
		err := unix.Fchmod(fd, mode)
		if !errors.Is(err, unix.EINTR) {
			return err
		}
	}
}

// openDirNoFollow opens name under parentFD (unix.AT_FDCWD for a path) without following a
// symlink, and verifies via fstat on the open descriptor that it is a directory. path is name as
// errors print it.
//
// O_DIRECTORY is deliberately omitted (see packages/daemon/internal/workspace/created.go, openJJ):
// under gVisor, openat with O_DIRECTORY|O_NOFOLLOW follows a symlink to a directory, whereas
// O_RDONLY|O_NOFOLLOW|O_NONBLOCK|O_NOCTTY|O_CLOEXEC answers ELOOP on both gVisor and Linux, and
// fstat on the open descriptor then confirms S_IFDIR. O_NONBLOCK prevents waiting on a FIFO and
// O_NOCTTY prevents taking a controlling terminal.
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

// shareDirAt makes name under parentFD (unix.AT_FDCWD for a path), where it is missing, opens it
// without following symlinks, and sets its mode to sharedDirUnixMode through fchmod on the open
// descriptor whatever the umask, so every account sharing the slot directory can share the budget.
// It answers the open directory descriptor, or an error naming path where path is a symlink or not
// a directory, or where its mode is another that this account cannot change.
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

// shareSlotDir opens both levels of the slot directory, <shared> and <shared>/<id>, creating each
// where missing and setting each to mode 1777 on its open descriptor without following symlinks.
// <id> is opened relative to <shared>'s descriptor, which is then closed; the caller owns and
// closes the returned descriptor for <shared>/<id>.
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
// directory (slotDirName), in one statement on one connection to its postgres database, closed
// before any wait.
// The count is slotCount of the server's max_connections, superuser_reserved_connections and
// reserved_connections. reserved_connections is PostgreSQL 16's; current_setting's missing_ok
// answers null for it on a server before 16, which reserves none. pg_control_system() needs no
// superuser. The connect is bounded as a TestMain's are (WithConnectEnd with
// testwait.MainGiveUpAt), and the read by the same end. Where each attempt of the connect is
// refused at its dial or finds no route there (dialErrors), the error is a *nothingListensError.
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

// nothingListensError is serverSlots's error where each attempt of the connect was refused at its
// dial or found no route there: host is the server's host and port, and dials the dial error of
// each attempt, each of which names its address and no credential.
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

// dialErrors answers the dial error of each connection attempt of a failed pgx.Connect, where each
// of them was refused at its dial or found no route there (refusedOrUnroutedDial), and nil where
// any failed another way. pgconn's ConnectError holds one error for each connection attempt, joined
// (errors.Join): one for each address, and two where sslmode=prefer tries TLS and then plain.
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

// refusedOrUnroutedDial is the *net.OpError in attempt, one connection attempt's error, where its
// Op is "dial" and its cause a refusal (ECONNREFUSED) or no route (EHOSTUNREACH, ENETUNREACH), and
// nil for any other: a server that answered and refused the connect, a full one (SQLSTATE 53300)
// among them, a dial that timed out, whether the connect's deadline or the system's own connect
// timeout ended it, as at a server whose listen queue drops connections because it is busy, a dial
// reset, a connection that failed after its dial, or a name the resolver could not find.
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

// slotDirName is the name of the slot directory of a server whose pg_control_system() answered
// systemIdentifier: that number, written again in base 10. It refuses any other text, since the
// name is a path under the budget's root, and whatever answers on the server's port must not
// choose where the take makes directories and sets their mode.
func slotDirName(systemIdentifier string) (string, error) {
	n, err := strconv.ParseInt(systemIdentifier, 10, 64)
	if err != nil {
		return "", fmt.Errorf("system_identifier %q that is no 64-bit integer, so it names no slot directory", systemIdentifier)
	}
	return strconv.FormatInt(n, 10), nil
}

// slotCount is the slot count of a server whose settings are maxConnections,
// superuserReserved and reserved: maxConnections less superuserReserved, reserved and
// OtherClients, over SlotConnections, and at least 1. With Postgres's default superuser reserve of
// 3 and no reserved_connections, a CI job's Postgres service and a Bazel target's own server
// (bazel/postgres/pg_server.sh) at max_connections 1255 have 62 slots, a pod's legion-testpg
// (packages/daemon/docker/legion-testpg) at 1063 has 52, and //bazel/postgres:server_pg_stat at
// 200, which api_pg_stat_test reads through DISPATCH_TEST_DATABASE_URL_FROM, has 9.
func slotCount(maxConnections, superuserReserved, reserved int) int {
	return max(1, (maxConnections-superuserReserved-reserved-OtherClients)/SlotConnections)
}

// need is what one binary asks of a server's budget: its tests at work at once, the Dispatch
// server processes it runs beside them at once, and the fewest of those it can run with.
type need struct{ tests, processes, fewest int }

// slots is the slots n asks for: one for each test, one for the binary's harness (its template
// connection, its admin pool and its copies), and one for each Dispatch process.
func (n need) slots() int { return n.tests + 1 + n.processes }

// takeSlotsInFD is TakeSlots's take of a binary of need n, of the count slots of the slot directory
// open at dirFD, dir as the lines print it, of the server named server (its host:port, which the
// lines print); it writes its lines to w. Every read, open and lock of the gate and the slot files
// resolves relative to dirFD, never by dir's path again.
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

// take is one binary's take of slots in progress: dir's gate, whether it holds it, each slot file
// it has opened, and which of count's slots it holds and how many, until it holds k.
type take struct {
	dirFD    int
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

// openTake opens dirFD's gate (openSharedAt) for a take of k of count slots.
func openTake(dirFD int, dir string, count, k int) (*take, error) {
	gate, err := openSharedAt(dirFD, "gate", filepath.Join(dir, "gate"))
	if err != nil {
		return nil, fmt.Errorf("testdb: open the gate of the test connection slots: %w", err)
	}
	// The binary's name is read from flag.CommandLine, which the flag package names after the
	// command line's first word, rather than from that word itself: a test helper whose files name
	// it counts, for .github/scripts/testcontainers_links.py, as starting its own test binary, and
	// so would forbid testcontainers to every package whose tests import this one.
	owner := fmt.Sprintf("%d %s\n", os.Getpid(), filepath.Base(flag.CommandLine.Name()))
	return &take{dirFD: dirFD, dir: dir, count: count, k: k, gate: gate, files: make([]*os.File, count), has: make([]bool, count), owner: []byte(owner)}, nil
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

// openatFunc matches openat, so tests can wrap the real openat syscall without package globals.
type openatFunc func(dirfd int, name string, flags int, mode uint32) (int, error)

// fstatFunc matches fstat, so tests can wrap the real fstat syscall without package globals.
type fstatFunc func(fd int, stat *unix.Stat_t) error

// sharedModeWait is how long openSharedAt waits for an existing gate or slot file to reach
// sharedFileUnixMode before it refuses it. The binary that made the file, of this account or of
// another, sets its mode with fchmod a moment after its O_CREAT|O_EXCL. A binary that opens the file
// in that moment reads its mode again on the open descriptor, or, where the maker is another
// account and the umask left the file closed to this one, tries the open again. The bound is sized
// for a maker that runs between its two calls; a maker that ended between them, or one held off the
// CPU for longer, leaves the file short of that mode past it, as a file planted under the name is.
const sharedModeWait = time.Second

// sharedModePace is how often openSharedAt tries again within sharedModeWait.
const sharedModePace = 10 * time.Millisecond

// openSharedAt opens the gate or a slot file named name under the open slot directory dirFD to
// read and write, creating it where missing. path is name as errors print it.
//
// It opens an existing file without O_CREAT first, creating with O_CREAT|O_EXCL only on ENOENT and
// retrying the plain open on EEXIST: under Linux's fs.protected_regular in a sticky 1777 directory,
// opening another account's existing file with O_CREAT fails with EACCES, whereas opening it
// without O_CREAT succeeds. It follows no symlink (O_NOFOLLOW), and verifies via fstat that an
// existing file it opened is a regular file. It sets sharedFileUnixMode through fchmod only on a
// file this call made, whatever the umask, and takes an existing file only once it opens it and
// fstat of the opened descriptor reads that mode, within sharedModeWait, refusing it after, naming
// it. Whoever can make a name in the directory can point it at any file, by a hard link among other
// ways, and can remove its own link between the open and the fstat, so no check of the name stands
// in for the mode of the opened file, which only its owner can change. So the take writes only a
// file it made or one every account may already write.
func openSharedAt(dirFD int, name, path string) (*os.File, error) {
	return openSharedAtWith(dirFD, name, path, openat, fstat)
}

// openSharedAtWith is openSharedAt using openFn to perform each openat call and fstatFn each fstat
// of the file it opens.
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

// sharedFileFound is the existing file open at fd, path as errors print it, once fstatFn of fd reads
// a regular file at sharedFileUnixMode: it reads the mode again every sharedModePace until until,
// and then refuses the file, naming it, and closes fd.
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

// waitingOn is who holds the slots the take waits for (heldBy), and the gate's holder where the
// take does not hold the gate and the holder's line in it reads.
func (t *take) waitingOn() string {
	text := heldBy(t.dirFD, t.dir)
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

// slotHolders is the binaries that hold slot files of dirFD right now, in pid order. It reads the
// directory through a fresh descriptor opened via "." relative to dirFD rather than re-traversing
// dir by path. A file's holder is the pid its content names, where a LOCK_EX|LOCK_NB flock on a
// new descriptor of the file fails because a lock is held on it; a file no lock is held on is held
// by nobody, whatever it names, so a binary that ended, or a process that has since been given its
// pid, holds nothing.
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

// lockedBy is the pid and name the slot file named name under dirFD names, where a lock is held on
// it right now; it opens relative to dirFD without following symlinks and requires a regular file,
// as openSharedAt does. A probe lock that it takes, on a file no lock is held on, it releases and
// closes at once.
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

// heldBy says who holds dirFD's slots right now (slotHolders), by pid in pid order:
// "held by pid <p> (<name>) x<slots>, …", or "held by nobody yet".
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
