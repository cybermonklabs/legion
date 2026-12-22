package testdb

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"golang.org/x/sys/unix"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// slotsChildEnv carries a row's orders (slotsOrders, as JSON) to the test binary it runs again:
// set, TestSlotsChild is that child.
const slotsChildEnv = "TESTDB_SLOTS_CHILD"

// slotsServer is the server name the children of takeSlotsInFD's rows print in their lines; no
// server is asked anything there.
const slotsServer = "slots-test:5432"

// slotsOrders is what a child does.
type slotsOrders struct {
	Dir                      string // the slot directory of takeSlotsInFD
	Count                    int    // the slot count of takeSlotsInFD
	Tests, Processes, Fewest int    // the need of takeSlotsInFD; Processes and Fewest TakeSlots's too
	Hold                     bool   // once it took, hold the slots until its stdin ends
	Server                   bool   // TakeSlots on DISPATCH_TEST_DATABASE_URL, in place of takeSlotsInFD on Dir
	Main                     bool   // MainSlots on DISPATCH_TEST_DATABASE_URL, printing whether the binary may run its tests
	Umask                    int    // where nonzero, the umask the child sets before its take
	SwapRoot                 string // where nonempty, open <SwapRoot>/<SwapID> via shareSlotDir, swap it for a symlink, then takeSlotsInFD
	SwapID                   string
	SwapAside                string
	SwapTarget               string
}

var (
	// slotsResult is the line a child prints once its take answers.
	slotsResult = regexp.MustCompile(`(?m)^testdb-slots-child: took=(\d+) of=(\d+) tests=(\d+) processes=(\d+) copy=(true|false) parallel=(\d+) dir=(.*)$`)
	// slotsError is the line a child prints where its take answers an error.
	slotsError = regexp.MustCompile(`(?m)^testdb-slots-child: error: (.*)$`)
	// slotsLockedAfterError lists the slot files a lock is held on once the take answered an error.
	slotsLockedAfterError = regexp.MustCompile(`(?m)^testdb-slots-child: locked after the error: (.*)$`)
	// slotsHolderLine reports one holder read through slotHolders in a child.
	slotsHolderLine = regexp.MustCompile(`(?m)^testdb-slots-child: holder pid=(\d+) slots=(\d+)$`)
	waitingLine     = regexp.MustCompile(`(?m)^testdb: waiting for (\d+) of (\d+) test connection slots on (\S+) in (\S+); (.*)$`)
	tookLine        = regexp.MustCompile(`(?m)^testdb: took (\d+) of (\d+) test connection slots on (\S+) after ([^;\s]+)((?:; .*)?)$`)
	copyLine        = regexp.MustCompile(`(?m)^testdb: a copy of pid (\d+), which holds slots on (\S+): taking none$`)
	// mainAnswer is the line a child prints once MainSlots answers.
	mainAnswer = regexp.MustCompile(`(?m)^testdb-slots-child: may run its tests=(true|false)$`)
	// nothingListensLine is the take's line where nothing listens at the server.
	nothingListensLine = regexp.MustCompile(`(?m)^testdb: nothing listens at (\S+) \((.*)\), so this binary takes no test connection slot there$`)
)

// TestSlotsChild is the child process the slot rows run, and returns at once in any other run. It
// takes slots as its orders say, prints what it took, or the error and the slot files a lock is
// still held on, and, holding, keeps its slots until its stdin ends or it is killed.
func TestSlotsChild(t *testing.T) {
	raw := os.Getenv(slotsChildEnv)
	if raw == "" {
		return
	}
	var orders slotsOrders
	if err := json.Unmarshal([]byte(raw), &orders); err != nil {
		t.Fatalf("read the orders: %v", err)
	}
	if orders.Umask != 0 {
		syscall.Umask(orders.Umask)
	}
	var slots Slots
	var err error
	switch {
	case orders.SwapRoot != "":
		dirFD, dir, openErr := shareSlotDir(orders.SwapRoot, orders.SwapID)
		if openErr != nil {
			t.Fatalf("shareSlotDir: %v", openErr)
		}
		defer unix.Close(dirFD)
		if err := os.Rename(dir, orders.SwapAside); err != nil {
			t.Fatalf("rename %s to %s: %v", dir, orders.SwapAside, err)
		}
		if err := os.Symlink(orders.SwapTarget, dir); err != nil {
			t.Fatalf("symlink %s -> %s: %v", dir, orders.SwapTarget, err)
		}
		slots, err = takeSlotsInFD(dirFD, dir, slotsServer, orders.Count, need{tests: orders.Tests, processes: orders.Processes, fewest: orders.Fewest}, os.Stderr)
		if err == nil {
			holders, holdersErr := slotHolders(dirFD, dir)
			if holdersErr != nil {
				t.Fatalf("slotHolders: %v", holdersErr)
			}
			for _, h := range holders {
				fmt.Printf("testdb-slots-child: holder pid=%d slots=%d\n", h.pid, h.slots)
			}
		}
	case orders.Main:
		var ok bool
		slots, ok = MainSlots(os.Getenv("DISPATCH_TEST_DATABASE_URL"), orders.Processes, orders.Fewest)
		fmt.Printf("testdb-slots-child: may run its tests=%t\n", ok)
		if !ok {
			t.FailNow()
		}
	case orders.Server:
		slots, err = TakeSlots(os.Getenv("DISPATCH_TEST_DATABASE_URL"), orders.Processes, orders.Fewest)
	default:
		dirFD, _, openErr := openDirNoFollow(unix.AT_FDCWD, orders.Dir, orders.Dir)
		if openErr != nil {
			err = openErr
			break
		}
		slots, err = takeSlotsInFD(dirFD, orders.Dir, slotsServer, orders.Count, need{tests: orders.Tests, processes: orders.Processes, fewest: orders.Fewest}, os.Stderr)
		_ = unix.Close(dirFD)
	}
	if err != nil {
		fmt.Printf("testdb-slots-child: error: %v\n", err)
		if orders.Dir != "" {
			fmt.Printf("testdb-slots-child: locked after the error: %s\n", strings.Join(lockedSlots(t, orders.Dir), " "))
		}
		t.FailNow()
	}
	if orders.Hold {
		// A lock held only by a file no variable refers to would go with the file's finalizer.
		runtime.GC()
	}
	fmt.Printf("testdb-slots-child: took=%d of=%d tests=%d processes=%d copy=%t parallel=%s dir=%s\n",
		slots.Took, slots.Of, slots.Tests, slots.Processes, slots.Copy, flag.Lookup("test.parallel").Value.String(), slots.Dir)
	if orders.Hold {
		_, _ = io.Copy(io.Discard, os.Stdin)
	}
}

// slotsChild is one run of this test binary as TestSlotsChild: the process cmdtest started, its
// output read while it writes, and its stdin, whose end tells a holding child to exit.
type slotsChild struct {
	*cmdtest.Process
	stdin io.WriteCloser
}

// startSlotsChild starts this test binary as TestSlotsChild with orders, args added to its
// command line and env to its environment, which carries none of SlotHolderEnv, SlotsEnv or
// SlotsDirEnv of this process. Its -test.timeout is 2m unless args name another, so a child whose
// take waits when it should not ends at its bound rather than at this test's. The child is killed
// when the test ends (cmdtest.Start).
func startSlotsChild(t *testing.T, orders slotsOrders, args []string, env ...string) *slotsChild {
	t.Helper()
	raw, err := json.Marshal(orders)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestSlotsChild$", "-test.count=1", "-test.v", "-test.timeout=2m"}, args...)...)
	inherited := slices.DeleteFunc(os.Environ(), func(pair string) bool {
		return strings.HasPrefix(pair, SlotHolderEnv+"=") || strings.HasPrefix(pair, SlotsEnv+"=") ||
			strings.HasPrefix(pair, SlotsDirEnv+"=")
	})
	cmd.Env = append(append(inherited, slotsChildEnv+"="+string(raw)), env...)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	return &slotsChild{Process: cmdtest.Start(t, "a slots child", cmd), stdin: stdin}
}

// await waits until the child's output matches re and answers the match, failing t where the child
// exits without printing it.
func (c *slotsChild) await(t *testing.T, re *regexp.Regexp, what string) []string {
	t.Helper()
	match := testwait.Until(t, what, func() ([]string, bool) {
		if match := re.FindStringSubmatch(c.Output.String()); match != nil {
			return match, true
		}
		select {
		case <-c.Exited:
			return re.FindStringSubmatch(c.Output.String()), true
		default:
			return nil, false
		}
	})
	if match == nil {
		t.Fatalf("the child exited (%v) without printing %s:\n%s", c.Cmd.ProcessState, what, c.Output.String())
	}
	return match
}

// wait waits for the child to exit and answers how it exited, as cmd.Wait would: nil for a
// success, and otherwise an *exec.ExitError.
func (c *slotsChild) wait(t *testing.T, what string) error {
	t.Helper()
	testwait.Receive(t, what, c.Exited)
	if state := c.Cmd.ProcessState; !state.Success() {
		return &exec.ExitError{ProcessState: state}
	}
	return nil
}

// lockedSlots is the slot files of dir a lock is held on right now, by name: those a LOCK_EX|LOCK_NB
// flock on a new descriptor of fails on.
func lockedSlots(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var locked []string
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), "slot-") {
			continue
		}
		file, err := os.Open(filepath.Join(dir, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		err = unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		file.Close()
		switch {
		case errors.Is(err, unix.EWOULDBLOCK):
			locked = append(locked, entry.Name())
		case err != nil:
			t.Fatalf("probe the lock of %s: %v", entry.Name(), err)
		}
	}
	return locked
}

// ownerOf is the line a binary that took slots writes into each: "<pid> <name>\n".
func ownerOf(pid int) string {
	return fmt.Sprintf("%d %s\n", pid, filepath.Base(os.Args[0]))
}

// heldByOne is the waiting line's and the bound's error's text for one binary holding one slot.
func heldByOne(pid int) string {
	return fmt.Sprintf("held by pid %d (%s) x1", pid, filepath.Base(os.Args[0]))
}

// A second binary, at a slot count of 1, waits while the first holds the slot, names the first's
// pid in its waiting line, and takes the slot once the first ends. Control: a take that does not
// lock its slots (no flock in try) lets the second take at once, with no waiting line.
func TestASecondBinaryWaitsForTheSlotTheFirstHoldsAndTakesItOnceTheFirstEnds(t *testing.T) {
	t.Parallel()
	waitsForTheOneSlot(t, func(first *slotsChild) {
		first.stdin.Close()
		if err := first.wait(t, "the first child's exit"); err != nil {
			t.Fatalf("the first child failed (%v):\n%s", err, first.Output.String())
		}
	})
}

// A binary killed with SIGKILL frees its slot: the kernel drops its locks with the process, so the
// binary waiting for the slot takes it. Control: a holder whose lock outlived it, as a lock file
// whose existence held the slot would, leaves the waiter waiting to its bound.
func TestAHolderKilledWithSIGKILLFreesItsSlotToAWaiter(t *testing.T) {
	t.Parallel()
	waitsForTheOneSlot(t, func(first *slotsChild) {
		if err := first.Cmd.Process.Signal(syscall.SIGKILL); err != nil {
			t.Fatal(err)
		}
		err := first.wait(t, "the first child's death")
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
			t.Fatalf("the first child answered %v, want death by SIGKILL:\n%s", err, first.Output.String())
		}
	})
}

// waitsForTheOneSlot runs a binary that takes and holds the one slot of a directory, then a second
// that waits for it, checks the second's waiting line, ends the first with end, and checks that
// the second then takes the slot and writes itself into it.
func waitsForTheOneSlot(t *testing.T, end func(first *slotsChild)) {
	t.Helper()
	dir := t.TempDir()
	first := startSlotsChild(t, slotsOrders{Dir: dir, Count: 1, Tests: 1, Hold: true}, nil)
	if took := first.await(t, slotsResult, "the first child's take"); took[1] != "1" {
		t.Fatalf("the first child took %s slots, want 1:\n%s", took[1], first.Output.String())
	}
	second := startSlotsChild(t, slotsOrders{Dir: dir, Count: 1, Tests: 1}, nil)
	waiting := second.await(t, waitingLine, "the second child's waiting line")
	if got := waiting[1:6]; !slices.Equal(got, []string{"1", "1", slotsServer, dir, heldByOne(first.Cmd.Process.Pid)}) {
		t.Fatalf("the second child's waiting line reads %q, want 1 of 1 on %s in %s, %s:\n%s",
			got, slotsServer, dir, heldByOne(first.Cmd.Process.Pid), second.Output.String())
	}
	if slotsResult.MatchString(second.Output.String()) {
		t.Fatalf("the second child took the slot the first holds:\n%s", second.Output.String())
	}
	end(first)
	if took := second.await(t, slotsResult, "the second child's take once the first ended"); took[1] != "1" {
		t.Fatalf("the second child took %s slots, want 1:\n%s", took[1], second.Output.String())
	}
	if err := second.wait(t, "the second child's exit"); err != nil {
		t.Fatalf("the second child failed (%v):\n%s", err, second.Output.String())
	}
	content, err := os.ReadFile(filepath.Join(dir, "slot-0"))
	if err != nil {
		t.Fatal(err)
	}
	if want := ownerOf(second.Cmd.Process.Pid); string(content) != want {
		t.Errorf("slot-0 reads %q once the second child took it, want %q", content, want)
	}
}

// A binary that needs more slots than the count takes every slot and runs fewer tests, and fewer
// Dispatch processes but never below its floor, so its tests and processes fit what it took but
// for that floor; its took line says what it lowered, and -test.parallel is the lowered count.
// Control: answer the need's own tests and processes in place of the lowered ones, and the rows'
// tests, processes and took lines differ.
func TestANeedAboveTheCountTakesEverySlotAndLowersTestsAndProcesses(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name             string
		orders           slotsOrders
		tests, processes string
		lowered          string
	}{
		// need 8+1+8 = 17 of 5: tests 8*4/16 = 2, processes 8*4/16 = 2, below the floor of 3.
		{"processes held at their floor", slotsOrders{Count: 5, Tests: 8, Processes: 8, Fewest: 3}, "2", "3",
			"; -test.parallel 8 -> 2; Dispatch processes 8 -> 3"},
		// need 8+1 = 9 of 3: tests 8*2/8 = 2, which with the harness's slot is the 3 it took.
		{"no processes", slotsOrders{Count: 3, Tests: 8}, "2", "0", "; -test.parallel 8 -> 2"},
	} {
		t.Run(row.name, func(t *testing.T) {
			dir := t.TempDir()
			orders := row.orders
			orders.Dir, orders.Hold = dir, true
			child := startSlotsChild(t, orders, nil)
			count := strconv.Itoa(orders.Count)
			result := child.await(t, slotsResult, "the child's take")
			if got, want := result[1:7], []string{count, count, row.tests, row.processes, "false", row.tests}; !slices.Equal(got, want) {
				t.Fatalf("the child took, of, tests, processes, copy, -test.parallel %q, want %q:\n%s", got, want, child.Output.String())
			}
			took := child.await(t, tookLine, "the child's took line")
			if took[5] != row.lowered {
				t.Errorf("the took line says %q of what it lowered, want %q:\n%s", took[5], row.lowered, child.Output.String())
			}
			var want []string
			for i := range orders.Count {
				want = append(want, "slot-"+strconv.Itoa(i))
			}
			if locked := lockedSlots(t, dir); !slices.Equal(locked, want) {
				t.Errorf("the slot files a lock is held on are %q, want %q", locked, want)
			}
			for _, name := range want {
				content, err := os.ReadFile(filepath.Join(dir, name))
				if err != nil {
					t.Fatal(err)
				}
				if string(content) != ownerOf(child.Cmd.Process.Pid) {
					t.Errorf("%s reads %q, want %q", name, content, ownerOf(child.Cmd.Process.Pid))
				}
			}
			child.stdin.Close()
			if err := child.wait(t, "the child's exit"); err != nil {
				t.Fatalf("the child failed (%v):\n%s", err, child.Output.String())
			}
		})
	}
}

// SlotHolderEnv exempts a binary from the budget only where it names a process that holds slots
// right now. Naming a live process that holds none (this test's own process, which is the child's
// parent too, and which a slot file left with no lock on it still names) exempts nothing: the
// child takes its slots. Naming a live holder makes the child a copy: it prints the copy line,
// takes nothing, and waits for nothing though every slot is held. Controls: read the variable's
// pid without probing the lock, and the first child is a copy; skip the variable, and the second
// waits to its bound.
func TestASlotHolderVariableExemptsOnlyACopyOfALiveHolder(t *testing.T) {
	t.Parallel()
	t.Run("a live process that holds no slot", func(t *testing.T) {
		dir := t.TempDir()
		slot := filepath.Join(dir, "slot-0")
		if err := os.WriteFile(slot, []byte(ownerOf(os.Getpid())), 0o666); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(slot, 0o666); err != nil { // 0666, as a take leaves it, whatever the umask
			t.Fatal(err)
		}
		child := startSlotsChild(t, slotsOrders{Dir: dir, Count: 2, Tests: 1}, nil, SlotHolderEnv+"="+strconv.Itoa(os.Getpid()))
		result := child.await(t, slotsResult, "the child's take")
		if result[1] != "2" || result[5] != "false" {
			t.Fatalf("the child took %s slots, copy=%s; want 2 and no copy:\n%s", result[1], result[5], child.Output.String())
		}
		if copyLine.MatchString(child.Output.String()) {
			t.Errorf("the child printed a copy line:\n%s", child.Output.String())
		}
		if err := child.wait(t, "the child's exit"); err != nil {
			t.Fatalf("the child failed (%v):\n%s", err, child.Output.String())
		}
	})
	t.Run("a live holder", func(t *testing.T) {
		dir := t.TempDir()
		holder := startSlotsChild(t, slotsOrders{Dir: dir, Count: 1, Tests: 1, Hold: true}, nil)
		holder.await(t, slotsResult, "the holder's take")
		holderPid := strconv.Itoa(holder.Cmd.Process.Pid)
		child := startSlotsChild(t, slotsOrders{Dir: dir, Count: 1, Tests: 4, Processes: 2}, nil, SlotHolderEnv+"="+holderPid)
		if err := child.wait(t, "the copy's exit"); err != nil {
			t.Fatalf("the copy failed (%v):\n%s", err, child.Output.String())
		}
		copied := copyLine.FindStringSubmatch(child.Output.String())
		if copied == nil || copied[1] != holderPid || copied[2] != slotsServer {
			t.Fatalf("the copy printed no copy line naming pid %s on %s:\n%s", holderPid, slotsServer, child.Output.String())
		}
		result := slotsResult.FindStringSubmatch(child.Output.String())
		if result == nil {
			t.Fatalf("the copy printed no result:\n%s", child.Output.String())
		}
		if got, want := result[1:6], []string{"0", "1", "4", "2", "true"}; !slices.Equal(got, want) {
			t.Errorf("the copy's took, of, tests, processes, copy are %q, want %q", got, want)
		}
		if waitingLine.MatchString(child.Output.String()) {
			t.Errorf("the copy waited:\n%s", child.Output.String())
		}
		if locked := lockedSlots(t, dir); !slices.Equal(locked, []string{"slot-0"}) {
			t.Errorf("the slot files a lock is held on are %q, want the holder's slot-0", locked)
		}
	})
}

// A take that waits to its bound, 30 s before its binary's deadline (a -test.timeout of 36s
// leaves 6 s), answers an error naming the wait, the slots it waited for, the directory and who
// holds them, and has freed the slot it took in the meantime, which the error therefore does not
// name. Control: drop the slots' release from giveUp, and slot-1 is still locked after the error.
func TestAWaitThatReachesItsBoundEndsWithAnErrorNamingTheHolders(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	holder := startSlotsChild(t, slotsOrders{Dir: dir, Count: 1, Tests: 1, Hold: true}, nil)
	holder.await(t, slotsResult, "the holder's take")
	waiter := startSlotsChild(t, slotsOrders{Dir: dir, Count: 2, Tests: 2}, []string{"-test.timeout=36s"})
	err := waiter.wait(t, "the waiter's give-up")
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Fatalf("the waiter answered %v, want exit status 1:\n%s", err, waiter.Output.String())
	}
	failure := slotsError.FindStringSubmatch(waiter.Output.String())
	if failure == nil {
		t.Fatalf("the waiter printed no error:\n%s", waiter.Output.String())
	}
	for _, want := range []string{
		"gave up waiting for 2 of 2 test connection slots on " + slotsServer + " in " + dir,
		heldByOne(holder.Cmd.Process.Pid),
	} {
		if !strings.Contains(failure[1], want) {
			t.Errorf("the waiter's error %q does not say %q", failure[1], want)
		}
	}
	if own := fmt.Sprintf("pid %d ", waiter.Cmd.Process.Pid); strings.Contains(failure[1], own) {
		t.Errorf("the waiter's error %q names its own %s: it kept the slot it took", failure[1], own)
	}
	locked := slotsLockedAfterError.FindStringSubmatch(waiter.Output.String())
	if locked == nil || locked[1] != "slot-0" {
		t.Errorf("after the error the slot files a lock is held on are %q, want the holder's slot-0 alone:\n%s", locked, waiter.Output.String())
	}
}

// slotCount leaves the superuser reserve, reserved_connections and OtherClients out of
// max_connections and gives a slot for each whole SlotConnections of the rest, and at least 1. The
// rows are the servers the tests run on and the boundaries of each term: at 63 the slots are 2,
// and they would be 3 without OtherClients or without the superuser reserve; 64 and 65 sit either
// side of a slot; 50 with 10 reserved_connections is 1, and would be 2 without them; and 10 is 1,
// the least count.
func TestTheSlotCountLeavesTheReservesAndOtherClientsOut(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                                        string
		maxConnections, superuserReserved, reserved int
		want                                        int
	}{
		{"a CI job's Postgres service", 1255, 3, 0, 62},
		{"a Bazel target's own server", 1055, 3, 0, 52},
		{"legion-testpg", 1047, 3, 0, 52},
		{"//bazel/postgres:server_pg_stat", 200, 3, 0, 9},
		{"two slots, three without OtherClients or the superuser reserve", 63, 3, 0, 2},
		{"the most connections that give two slots", 64, 3, 0, 2},
		{"the fewest connections that give three slots", 65, 3, 0, 3},
		{"reserved_connections counted", 50, 3, 10, 1},
		{"a server below one slot", 10, 3, 0, 1},
	} {
		if got := slotCount(row.maxConnections, row.superuserReserved, row.reserved); got != row.want {
			t.Errorf("%s: slotCount(%d, %d, %d) = %d, want %d", row.name, row.maxConnections, row.superuserReserved, row.reserved, got, row.want)
		}
	}
}

// slotDirName keeps a system_identifier that is a 64-bit integer, written in base 10, and refuses
// any other text, since it names a directory under the budget's root: a path, an empty answer or a
// number with more text after it never names one.
func TestTheSlotDirectoryIsNamedOnlyByASystemIdentifierThatIsANumber(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		answer, want string
		refused      bool
	}{
		{answer: "7716873524863668286", want: "7716873524863668286"},
		{answer: "-42", want: "-42"},
		{answer: "0042", want: "42"},
		{answer: "../x", refused: true},
		{answer: "", refused: true},
		{answer: "7716873524863668286/../../x", refused: true},
		{answer: "1e3", refused: true},
	} {
		got, err := slotDirName(row.answer)
		switch {
		case row.refused && err == nil:
			t.Errorf("slotDirName(%q) = %q, want it refused", row.answer, got)
		case !row.refused && (err != nil || got != row.want):
			t.Errorf("slotDirName(%q) = %q, %v, want %q", row.answer, got, err, row.want)
		}
	}
}

// MainSlots takes no slot only where nothing listens at the server: there it writes the take's one
// line, naming the server's host and port and the dial error, makes no slot directory, and answers
// that the binary may run its tests, with its processes as asked. Where a server answers the take's
// connect and refuses it, the binary ends, also where another address of the URL has nothing
// listening, since a server answered there; and so it does where a listener accepts the connection
// and resets it, whether the reset comes during the dial or after it.
func TestOnlyAServerNothingListensOnLetsABinaryRunWithNoSlot(t *testing.T) {
	t.Parallel()
	start := func(t *testing.T, server string) (*slotsChild, string) {
		t.Helper()
		root := filepath.Join(t.TempDir(), "budget")
		child := startSlotsChild(t, slotsOrders{Main: true, Processes: 3, Fewest: 1}, nil,
			"DISPATCH_TEST_DATABASE_URL="+server, SlotsDirEnv+"="+root)
		return child, root
	}

	// ended fails t unless child answered that it may not run its tests, exited with an error, named
	// the failed connect to host and no server nothing listens at, and made no slot directory.
	ended := func(t *testing.T, child *slotsChild, root, host string) {
		t.Helper()
		answer := child.await(t, mainAnswer, "MainSlots' answer")
		err := child.wait(t, "the child's exit")
		if err == nil || answer == nil || answer[1] != "false" {
			t.Fatalf("the child's exit is %v and its answer %q, want it to fail with may run its tests=false:\n%s",
				err, answer, child.Output.String())
		}
		output := child.Output.String()
		if nothingListensLine.MatchString(output) || !strings.Contains(output, "testdb: connect to the Postgres server at "+host) {
			t.Errorf("the child's output does not name the failed connect alone:\n%s", output)
		}
		if _, err := os.Lstat(root); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the slot directory %s after the child: %v, want none made", root, err)
		}
	}

	t.Run("a server nothing listens on", func(t *testing.T) {
		t.Parallel()
		child, root := start(t, "postgres://postgres@127.0.0.1:1/postgres")
		answer := child.await(t, mainAnswer, "MainSlots' answer")
		result := child.await(t, slotsResult, "the child's take")
		if err := child.wait(t, "the child's exit"); err != nil || answer == nil || answer[1] != "true" || result == nil {
			t.Fatalf("the child did not run its tests (%v):\n%s", err, child.Output.String())
		}
		if result[1] != "0" || result[4] != "3" {
			t.Errorf("the child took %s slots and may run %s processes, want 0 and 3:\n%s", result[1], result[4], child.Output.String())
		}
		lines := nothingListensLine.FindAllStringSubmatch(child.Output.String(), -1)
		if len(lines) != 1 || lines[0][1] != "127.0.0.1:1" || !strings.Contains(lines[0][2], "dial tcp 127.0.0.1:1") {
			t.Errorf("the take's lines where nothing listens are %q, want one naming 127.0.0.1:1 and its dial error:\n%s",
				lines, child.Output.String())
		}
		if _, err := os.Lstat(root); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the slot directory %s after the child: %v, want none made", root, err)
		}
	})

	t.Run("a server that refuses the connect, beside an address nothing listens on", func(t *testing.T) {
		t.Parallel()
		admin := os.Getenv("DISPATCH_TEST_DATABASE_URL")
		if admin == "" {
			t.Skip("DISPATCH_TEST_DATABASE_URL must be set for a server that answers")
		}
		server, err := url.Parse(admin)
		if err != nil {
			t.Fatal("DISPATCH_TEST_DATABASE_URL does not parse") // url.Parse's error quotes the URL
		}
		refusing := url.URL{Scheme: server.Scheme, User: url.User("testdb_no_such_role"), Host: "127.0.0.1:1," + server.Host,
			Path: "/postgres", RawQuery: server.RawQuery}
		child, root := start(t, refusing.String())
		ended(t, child, root, refusing.Host)
	})

	t.Run("a listener that accepts the connection and resets it", func(t *testing.T) {
		t.Parallel()
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = listener.Close() })
		go func() {
			for {
				conn, err := listener.Accept()
				if err != nil {
					return
				}
				_ = conn.(*net.TCPConn).SetLinger(0) // so Close sends a reset
				_ = conn.Close()
			}
		}()
		host := listener.Addr().String()
		child, root := start(t, "postgres://postgres@"+host+"/postgres")
		ended(t, child, root, host)
	})
}

// refusedOrUnroutedDial takes a connection attempt's error as nothing listening only where it is a
// dial refused or with no route, also wrapped as pgconn wraps it: a dial reset or timed out, a
// connection that failed after its dial, with no route among them, and an error of no network call
// are not.
func TestOnlyARefusedOrUnroutedDialIsNothingListening(t *testing.T) {
	t.Parallel()
	// op is the error of a TCP call to 127.0.0.1:1 that failed with errno: Go names a dial's syscall
	// connect, and a read's read.
	op := func(op string, errno syscall.Errno) *net.OpError {
		call := op
		if op == "dial" {
			call = "connect"
		}
		return &net.OpError{Op: op, Net: "tcp", Addr: &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 1},
			Err: os.NewSyscallError(call, errno)}
	}
	for _, row := range []struct {
		name    string
		attempt error
		nothing bool
	}{
		{"a refused dial", op("dial", syscall.ECONNREFUSED), true},
		{"a dial with no route to the host", op("dial", syscall.EHOSTUNREACH), true},
		{"a dial with no route to the network", op("dial", syscall.ENETUNREACH), true},
		{"a refused dial as pgconn wraps it", fmt.Errorf("127.0.0.1:1 (127.0.0.1): dial error: %w", op("dial", syscall.ECONNREFUSED)), true},
		{"a dial reset", op("dial", syscall.ECONNRESET), false},
		{"a dial the system's connect timeout ended", op("dial", syscall.ETIMEDOUT), false},
		{"a read reset", op("read", syscall.ECONNRESET), false},
		{"a read with no route to the host", op("read", syscall.EHOSTUNREACH), false},
		{"an error of no network call", errors.New("server refused the connection"), false},
	} {
		if got := refusedOrUnroutedDial(row.attempt); (got != nil) != row.nothing {
			t.Errorf("%s: refusedOrUnroutedDial(%v) = %v, want nothing listening %t", row.name, row.attempt, got, row.nothing)
		}
	}
}

// TakeSlots reads the slot count from the server's max_connections, superuser reserve and
// reserved_connections (slotCount), and names the slot directory by the server's
// system_identifier under SlotsDirEnv, or os.TempDir()/dispatch-test-slots when unset or empty.
// A held child's locked files show the chosen directory.
// Where SlotsDirEnv names a directory, the child's TMPDIR directory holds no file.
// Where the command line names no -test.parallel the binary counts GOMAXPROCS tests but at most
// TestsAtWork, and sets the flag so; where the server's count is below the binary's need,
// TestsAtWork+1 slots, it lowers the tests and the flag to max(1, took-1). SlotsEnv takes the
// place of the server's count, and a value that is not a positive integer is an error naming it.
// No line names the URL's password.
func TestTakeSlotsReadsTheSlotCountAndDirectoryFromTheServer(t *testing.T) {
	t.Parallel()
	admin := os.Getenv("DISPATCH_TEST_DATABASE_URL")
	if admin == "" {
		t.Skip("DISPATCH_TEST_DATABASE_URL must be set to read a server's slot count")
	}
	server, err := url.Parse(admin)
	if err != nil {
		t.Fatal("DISPATCH_TEST_DATABASE_URL does not parse") // url.Parse's error quotes the URL
	}
	ctx := testwait.Context(t)
	conn, err := pgx.Connect(ctx, WithConnectDeadline(t, admin))
	if err != nil {
		t.Fatalf("connect to %s: %v", server.Host, err)
	}
	defer conn.Close(context.Background())
	setting := func(name string) int {
		t.Helper()
		var value string
		err := conn.QueryRow(ctx, "show "+name).Scan(&value)
		if pgErr := (*pgconn.PgError)(nil); name == "reserved_connections" && errors.As(err, &pgErr) && pgErr.Code == "42704" {
			return 0 // before PostgreSQL 16
		}
		if err != nil {
			t.Fatalf("show %s: %v", name, err)
		}
		n, err := strconv.Atoi(value)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	count := slotCount(setting("max_connections"), setting("superuser_reserved_connections"), setting("reserved_connections"))
	var id string
	if err := conn.QueryRow(ctx, "select system_identifier::text from pg_control_system()").Scan(&id); err != nil {
		t.Fatal(err)
	}
	password, _ := server.User.Password()
	run := func(t *testing.T, args []string, env ...string) *slotsChild {
		t.Helper()
		child := startSlotsChild(t, slotsOrders{Server: true, Hold: true}, args, append(env, "GOMAXPROCS=16")...)
		t.Cleanup(func() {
			if password != "" && strings.Contains(child.Output.String(), password) {
				t.Errorf("the child printed the URL's password")
			}
		})
		return child
	}

	for _, row := range []struct {
		name string
		set  bool
		root string
	}{
		{name: "the server's count with SlotsDirEnv unset"},
		{name: "the server's count with SlotsDirEnv empty", set: true},
		{name: "SlotsDirEnv's directory", set: true, root: filepath.Join(t.TempDir(), "budget")},
	} {
		t.Run(row.name, func(t *testing.T) {
			tmp := t.TempDir()
			env := []string{"TMPDIR=" + tmp}
			if row.set {
				env = append(env, SlotsDirEnv+"="+row.root)
			}
			root := row.root
			if root == "" {
				root = filepath.Join(tmp, "dispatch-test-slots")
			}
			dir := filepath.Join(root, id)
			child := run(t, nil, env...)
			result := child.await(t, slotsResult, "the child's take")
			took, tests := min(TestsAtWork+1, count), TestsAtWork
			if took < TestsAtWork+1 {
				tests = max(1, took-1)
			}
			want := []string{strconv.Itoa(took), strconv.Itoa(count), strconv.Itoa(tests), "0", "false", strconv.Itoa(tests), dir}
			if got := result[1:8]; !slices.Equal(got, want) {
				t.Fatalf("the child's took, of, tests, processes, copy, -test.parallel, dir are %q, want %q:\n%s", got, want, child.Output.String())
			}
			if got := lockedSlots(t, dir); len(got) != took {
				t.Errorf("the child holds %v in %s, want %d locked slots", got, dir, took)
			}
			if row.root != "" {
				entries, err := os.ReadDir(tmp)
				if err != nil {
					t.Fatal(err)
				}
				if len(entries) != 0 {
					t.Errorf("the child's unrelated TMPDIR contains %v, want no files", entries)
				}
			}
			if line := child.await(t, tookLine, "the child's took line"); line[3] != server.Host {
				t.Errorf("the took line names the server %q, want %q", line[3], server.Host)
			}
			if err := child.stdin.Close(); err != nil {
				t.Fatal(err)
			}
			if err := child.wait(t, "the child's exit"); err != nil {
				t.Fatalf("the child failed (%v):\n%s", err, child.Output.String())
			}
		})
	}
	t.Run("SlotsEnv's count", func(t *testing.T) {
		tmp := t.TempDir()
		child := run(t, []string{"-test.parallel=12"}, "TMPDIR="+tmp, SlotsEnv+"=2")
		result := child.await(t, slotsResult, "the child's take")
		// need 12+1 = 13 of 2: tests max(1, 12*1/12) = 1.
		want := []string{"2", "2", "1", "0", "false", "1", filepath.Join(tmp, "dispatch-test-slots", id)}
		if got := result[1:8]; !slices.Equal(got, want) {
			t.Fatalf("the child's took, of, tests, processes, copy, -test.parallel, dir are %q, want %q:\n%s", got, want, child.Output.String())
		}
		if line := child.await(t, tookLine, "the child's took line"); line[5] != "; -test.parallel 12 -> 1" {
			t.Errorf("the took line says %q of what it lowered, want \"; -test.parallel 12 -> 1\"", line[5])
		}
		if err := child.stdin.Close(); err != nil {
			t.Fatal(err)
		}
		if err := child.wait(t, "the child's exit"); err != nil {
			t.Fatalf("the child failed (%v):\n%s", err, child.Output.String())
		}
	})
	t.Run("SlotsEnv not a positive integer", func(t *testing.T) {
		child := run(t, nil, "TMPDIR="+t.TempDir(), SlotsEnv+"=many")
		failure := child.await(t, slotsError, "the child's error")
		if want := SlotsEnv + `="many" is not a positive integer`; !strings.Contains(failure[1], want) {
			t.Errorf("the child's error %q does not say %q", failure[1], want)
		}
		if err := child.wait(t, "the child's exit"); err == nil {
			t.Errorf("the child exited 0 on its error:\n%s", child.Output.String())
		}
	})
}

// TakeSlots makes both levels of the slot directory, dispatch-test-slots and its
// <system_identifier>, at mode 1777 as /tmp is, and the gate and the slot files at 0666, whatever
// the umask, so every account sharing that slot directory can share the budget: under umask 077
// the child's directories are 1777 and its files 0666, and a dispatch-test-slots this account made
// at 0755 beforehand the take sets to 1777. It writes only a file it made or one already at 0666: a
// slot-0 that is a symlink, or a hard link to a file of 0600, fails the take naming it, which leaves
// the target's mode and content as they were. Control: the take that made the directory
// with os.MkdirAll(dir, 0o755) and opened its files at 0o644 through symlinks leaves, under umask
// 077, directories at 0700 and files at 0600, the 0755 directory at 0755, and takes slot-0 through
// the symlink, writing its pid and name into the target.
func TestTakeSlotsMakesTheSlotDirectoryAndFilesSharedByEveryAccount(t *testing.T) {
	t.Parallel()
	if os.Getenv("DISPATCH_TEST_DATABASE_URL") == "" {
		t.Skip("DISPATCH_TEST_DATABASE_URL must be set to take a server's slots")
	}
	const sharedDir = os.ModeDir | os.ModeSticky | 0o777
	// take starts a child's take of the server's slots under umask 077, with tmp its os.TempDir().
	take := func(t *testing.T, tmp string) *slotsChild {
		t.Helper()
		return startSlotsChild(t, slotsOrders{Server: true, Umask: 0o077}, nil, "TMPDIR="+tmp, "GOMAXPROCS=16")
	}
	// took runs a child's take to its exit and answers what it took (slotsResult's match).
	took := func(t *testing.T, tmp string) []string {
		t.Helper()
		child := take(t, tmp)
		result := child.await(t, slotsResult, "the child's take")
		if err := child.wait(t, "the child's exit"); err != nil {
			t.Fatalf("the child failed (%v):\n%s", err, child.Output.String())
		}
		return result
	}
	modeOf := func(t *testing.T, path string) os.FileMode {
		t.Helper()
		info, err := os.Lstat(path)
		if err != nil {
			t.Fatal(err)
		}
		return info.Mode()
	}

	t.Run("under umask 077", func(t *testing.T) {
		tmp := t.TempDir()
		result := took(t, tmp)
		dir, shared := result[7], filepath.Join(tmp, "dispatch-test-slots")
		if filepath.Dir(dir) != shared {
			t.Fatalf("the slot directory is %s, want one in %s", dir, shared)
		}
		for _, path := range []string{shared, dir} {
			if got := modeOf(t, path); got != sharedDir {
				t.Errorf("%s is %v, want %v", path, got, sharedDir)
			}
		}
		k, err := strconv.Atoi(result[1])
		if err != nil {
			t.Fatal(err)
		}
		files := []string{"gate"}
		for i := range k {
			files = append(files, "slot-"+strconv.Itoa(i))
		}
		for _, name := range files {
			if got, want := modeOf(t, filepath.Join(dir, name)), os.FileMode(0o666); got != want {
				t.Errorf("%s is %v, want %v", name, got, want)
			}
		}
	})
	t.Run("a dispatch-test-slots made at 0755", func(t *testing.T) {
		tmp := t.TempDir()
		shared := filepath.Join(tmp, "dispatch-test-slots")
		if err := os.Mkdir(shared, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(shared, 0o755); err != nil { // 0755 whatever this process's umask
			t.Fatal(err)
		}
		took(t, tmp)
		if got := modeOf(t, shared); got != sharedDir {
			t.Errorf("%s, made at 0755 by this account, is %v after the take, want %v", shared, got, sharedDir)
		}
	})
	t.Run("a slot file that is a symlink", func(t *testing.T) {
		tmp := t.TempDir()
		slot := filepath.Join(took(t, tmp)[7], "slot-0")
		target := filepath.Join(t.TempDir(), "target")
		const content = "not a slot\n"
		if err := os.WriteFile(target, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(slot); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, slot); err != nil {
			t.Fatal(err)
		}
		child := take(t, tmp)
		if err := child.wait(t, "the child's exit"); err == nil {
			t.Errorf("the child exited 0 with slot-0 a symlink:\n%s", child.Output.String())
		}
		if failure := slotsError.FindStringSubmatch(child.Output.String()); failure == nil || !strings.Contains(failure[1], slot) {
			t.Errorf("the child printed no error naming %s:\n%s", slot, child.Output.String())
		}
		got, err := os.ReadFile(target)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != content {
			t.Errorf("the symlink's target reads %q after the take, want %q as it was", got, content)
		}
	})
	t.Run("a slot file that is a hard link to a file of 0600", func(t *testing.T) {
		tmp := t.TempDir()
		slot := filepath.Join(took(t, tmp)[7], "slot-0")
		target := filepath.Join(t.TempDir(), "target")
		const content = "not a slot\n"
		if err := os.WriteFile(target, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(target, 0o600); err != nil { // 0600 whatever this process's umask
			t.Fatal(err)
		}
		if err := os.Remove(slot); err != nil {
			t.Fatal(err)
		}
		if err := os.Link(target, slot); err != nil {
			t.Fatal(err)
		}
		child := take(t, tmp)
		if err := child.wait(t, "the child's exit"); err == nil {
			t.Errorf("the child exited 0 with slot-0 a hard link:\n%s", child.Output.String())
		}
		if failure := slotsError.FindStringSubmatch(child.Output.String()); failure == nil || !strings.Contains(failure[1], slot) {
			t.Errorf("the child printed no error naming %s:\n%s", slot, child.Output.String())
		}
		if got := modeOf(t, target); got != 0o600 {
			t.Errorf("the hard link's target is %v after the take, want %v as it was", got, os.FileMode(0o600))
		}
		got, err := os.ReadFile(target)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != content {
			t.Errorf("the hard link's target reads %q after the take, want %q as it was", got, content)
		}
	})
}

// shareSlotDir refuses symlinks at both directory levels (<root> and <root>/<id>) without touching
// the outside target's mode or contents, and once <root>/<id> is open, takeSlotsInFD and
// slotHolders stay anchored to that descriptor even if <root>/<id> is swapped for a symlink before
// any gate or slot file is opened.
func TestShareSlotDirRefusesSymlinksAndAnchorsToTheOpenedDirectory(t *testing.T) {
	t.Parallel()

	var serverID string
	if admin := os.Getenv("DISPATCH_TEST_DATABASE_URL"); admin != "" {
		ctx := testwait.Context(t)
		conn, err := pgx.Connect(ctx, WithConnectDeadline(t, admin))
		if err != nil {
			t.Fatalf("connect to read server system_identifier: %v", err)
		}
		if err := conn.QueryRow(ctx, "select system_identifier::text from pg_control_system()").Scan(&serverID); err != nil {
			_ = conn.Close(context.Background())
			t.Fatalf("read server system_identifier: %v", err)
		}
		_ = conn.Close(context.Background())
	}

	makePrivateDir := func(t *testing.T) string {
		t.Helper()
		dir := filepath.Join(t.TempDir(), "outside-dir")
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		return dir
	}

	makePrivateFile := func(t *testing.T, body string) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), "outside-file")
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}

	assertDirUnchanged := func(t *testing.T, dir string) {
		t.Helper()
		info, err := os.Lstat(dir)
		if err != nil {
			t.Fatal(err)
		}
		if got, want := info.Mode(), os.ModeDir|0o700; got != want {
			t.Errorf("%s mode is %v, want %v", dir, got, want)
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 0 {
			t.Errorf("%s has entries %v, want empty", dir, entries)
		}
	}

	assertFileUnchanged := func(t *testing.T, path, wantBody string) {
		t.Helper()
		info, err := os.Lstat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got, want := info.Mode(), os.FileMode(0o600); got != want {
			t.Errorf("%s mode is %v, want %v", path, got, want)
		}
		got, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != wantBody {
			t.Errorf("%s content is %q, want %q", path, got, wantBody)
		}
	}

	t.Run("symlink at root to outside 0700 dir", func(t *testing.T) {
		outside := makePrivateDir(t)
		root := filepath.Join(t.TempDir(), "slots-root")
		if err := os.Symlink(outside, root); err != nil {
			t.Fatal(err)
		}
		fd, _, err := shareSlotDir(root, "server-1")
		if fd >= 0 {
			_ = unix.Close(fd)
		}
		if err == nil || !strings.Contains(err.Error(), root) {
			t.Fatalf("shareSlotDir(%q) = %v, want error naming %q", root, err, root)
		}
		assertDirUnchanged(t, outside)
		if serverID != "" {
			child := startSlotsChild(t, slotsOrders{Server: true}, nil, SlotsDirEnv+"="+root)
			if err := child.wait(t, "the child's exit"); err == nil {
				t.Fatalf("TakeSlots exited 0 with root symlink %s:\n%s", root, child.Output.String())
			}
			if failure := slotsError.FindStringSubmatch(child.Output.String()); failure == nil || !strings.Contains(failure[1], root) {
				t.Errorf("TakeSlots printed no error naming %s:\n%s", root, child.Output.String())
			}
			assertDirUnchanged(t, outside)
		}
	})

	t.Run("symlink at id to outside 0600 file", func(t *testing.T) {
		const body = "outside secret\n"
		outside := makePrivateFile(t, body)
		root := filepath.Join(t.TempDir(), "slots-root")
		if err := os.Mkdir(root, 0o755); err != nil {
			t.Fatal(err)
		}
		leaf := filepath.Join(root, "server-1")
		if err := os.Symlink(outside, leaf); err != nil {
			t.Fatal(err)
		}
		fd, _, err := shareSlotDir(root, "server-1")
		if fd >= 0 {
			_ = unix.Close(fd)
		}
		if err == nil || !strings.Contains(err.Error(), leaf) {
			t.Fatalf("shareSlotDir(%q, server-1) = %v, want error naming %q", root, err, leaf)
		}
		assertFileUnchanged(t, outside, body)
		if serverID != "" {
			serverLeaf := filepath.Join(root, serverID)
			if err := os.Symlink(outside, serverLeaf); err != nil {
				t.Fatal(err)
			}
			child := startSlotsChild(t, slotsOrders{Server: true}, nil, SlotsDirEnv+"="+root)
			if err := child.wait(t, "the child's exit"); err == nil {
				t.Fatalf("TakeSlots exited 0 with id symlink %s:\n%s", serverLeaf, child.Output.String())
			}
			if failure := slotsError.FindStringSubmatch(child.Output.String()); failure == nil || !strings.Contains(failure[1], serverLeaf) {
				t.Errorf("TakeSlots printed no error naming %s:\n%s", serverLeaf, child.Output.String())
			}
			assertFileUnchanged(t, outside, body)
		}
	})

	t.Run("symlink at id to outside 0700 dir", func(t *testing.T) {
		outside := makePrivateDir(t)
		root := filepath.Join(t.TempDir(), "slots-root")
		if err := os.Mkdir(root, 0o755); err != nil {
			t.Fatal(err)
		}
		leaf := filepath.Join(root, "server-1")
		if err := os.Symlink(outside, leaf); err != nil {
			t.Fatal(err)
		}
		fd, _, err := shareSlotDir(root, "server-1")
		if fd >= 0 {
			_ = unix.Close(fd)
		}
		if err == nil || !strings.Contains(err.Error(), leaf) {
			t.Fatalf("shareSlotDir(%q, server-1) = %v, want error naming %q", root, err, leaf)
		}
		assertDirUnchanged(t, outside)
		if serverID != "" {
			serverLeaf := filepath.Join(root, serverID)
			if err := os.Symlink(outside, serverLeaf); err != nil {
				t.Fatal(err)
			}
			child := startSlotsChild(t, slotsOrders{Server: true}, nil, SlotsDirEnv+"="+root)
			if err := child.wait(t, "the child's exit"); err == nil {
				t.Fatalf("TakeSlots exited 0 with id symlink %s:\n%s", serverLeaf, child.Output.String())
			}
			if failure := slotsError.FindStringSubmatch(child.Output.String()); failure == nil || !strings.Contains(failure[1], serverLeaf) {
				t.Errorf("TakeSlots printed no error naming %s:\n%s", serverLeaf, child.Output.String())
			}
			assertDirUnchanged(t, outside)
		}
	})

	t.Run("post-open directory swap stays anchored to original directory", func(t *testing.T) {
		root := filepath.Join(t.TempDir(), "slots-root")
		moved := filepath.Join(t.TempDir(), "real-dir")
		outside := makePrivateDir(t)
		child := startSlotsChild(t, slotsOrders{
			SwapRoot:   root,
			SwapID:     "server-1",
			SwapAside:  moved,
			SwapTarget: outside,
			Count:      2,
			Tests:      1,
		}, nil)
		result := child.await(t, slotsResult, "the swapped child's take")
		if err := child.wait(t, "the swapped child's exit"); err != nil {
			t.Fatalf("the swapped child failed (%v):\n%s", err, child.Output.String())
		}
		if got, want := result[1:3], []string{"2", "2"}; !slices.Equal(got, want) {
			t.Fatalf("the swapped child took %q, want %q:\n%s", got, want, child.Output.String())
		}
		holderMatch := slotsHolderLine.FindStringSubmatch(child.Output.String())
		if holderMatch == nil || holderMatch[1] != strconv.Itoa(child.Cmd.Process.Pid) || holderMatch[2] != "2" {
			t.Errorf("slotHolders through open dirFD reported %v, want pid=%d slots=2:\n%s",
				holderMatch, child.Cmd.Process.Pid, child.Output.String())
		}
		assertDirUnchanged(t, outside)
		for _, name := range []string{"gate", "slot-0", "slot-1"} {
			path := filepath.Join(moved, name)
			info, err := os.Lstat(path)
			if err != nil {
				t.Fatalf("expected %s in original directory %s: %v", name, moved, err)
			}
			if got, want := info.Mode(), os.FileMode(0o666); got != want {
				t.Errorf("%s mode is %v, want %v", path, got, want)
			}
			if strings.HasPrefix(name, "slot-") {
				body, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				if want := ownerOf(child.Cmd.Process.Pid); string(body) != want {
					t.Errorf("%s reads %q, want %q", path, body, want)
				}
			}
		}
	})
}

// openSharedAt opens an existing regular file without O_CREAT first (so Linux's
// fs.protected_regular allows opening another account's file in a sticky 1777 directory), creates
// missing files with O_CREAT|O_EXCL, retries plain open on an EEXIST creation race, takes an
// existing file its maker sets to 0666 within sharedModeWait, tries a plain open refused with
// EACCES again within that bound, refuses a file that stays at another mode without changing it, and
// refuses a symlink with ELOOP without touching its target.
func TestOpenSharedAtOpensExistingFilesWithoutCreateAndRetriesRaces(t *testing.T) {
	t.Parallel()

	openTestDir := func(t *testing.T) (string, int) {
		t.Helper()
		dir := t.TempDir()
		fd, _, err := openDirNoFollow(unix.AT_FDCWD, dir, dir)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = unix.Close(fd) })
		return dir, fd
	}

	t.Run("existing regular file opens without O_CREAT under fs.protected_regular", func(t *testing.T) {
		dir, dirFD := openTestDir(t)
		path := filepath.Join(dir, "slot-0")
		const body = "existing holder\n"
		if err := os.WriteFile(path, []byte(body), 0o666); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, 0o666); err != nil {
			t.Fatal(err)
		}
		var calls []int
		wrapped := func(dfd int, name string, flags int, mode uint32) (int, error) {
			calls = append(calls, flags)
			if flags&unix.O_CREAT != 0 && flags&unix.O_EXCL == 0 {
				if info, err := os.Lstat(filepath.Join(dir, name)); err == nil && info.Mode().IsRegular() {
					return -1, unix.EACCES
				}
			}
			return openat(dfd, name, flags, mode)
		}
		file, err := openSharedAtWith(dirFD, "slot-0", path, wrapped, fstat)
		if err != nil {
			t.Fatalf("openSharedAtWith existing regular file: %v", err)
		}
		defer file.Close()
		if len(calls) != 1 {
			t.Fatalf("openat called %d times, want 1", len(calls))
		}
		if calls[0]&unix.O_CREAT != 0 {
			t.Errorf("first openat call set O_CREAT (flags=%#x), want no O_CREAT", calls[0])
		}
		if calls[0]&unix.O_NOFOLLOW == 0 {
			t.Errorf("first openat call omitted O_NOFOLLOW (flags=%#x)", calls[0])
		}
		got, err := io.ReadAll(file)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != body {
			t.Errorf("opened file reads %q, want %q", got, body)
		}
	})

	t.Run("missing file gets ENOENT then creates with O_CREAT|O_EXCL at 0666", func(t *testing.T) {
		dir, dirFD := openTestDir(t)
		path := filepath.Join(dir, "slot-0")
		type call struct {
			flags int
			err   error
		}
		var calls []call
		wrapped := func(dfd int, name string, flags int, mode uint32) (int, error) {
			fd, err := openat(dfd, name, flags, mode)
			calls = append(calls, call{flags: flags, err: err})
			return fd, err
		}
		file, err := openSharedAtWith(dirFD, "slot-0", path, wrapped, fstat)
		if err != nil {
			t.Fatalf("openSharedAtWith missing file: %v", err)
		}
		defer file.Close()
		if len(calls) != 2 {
			t.Fatalf("openat called %d times, want 2: %+v", len(calls), calls)
		}
		if calls[0].flags&unix.O_CREAT != 0 || calls[0].flags&unix.O_NOFOLLOW == 0 || !errors.Is(calls[0].err, unix.ENOENT) {
			t.Errorf("call 1 = (flags=%#x, err=%v), want no O_CREAT, O_NOFOLLOW, ENOENT", calls[0].flags, calls[0].err)
		}
		const wantCreate = unix.O_CREAT | unix.O_EXCL | unix.O_NOFOLLOW
		if calls[1].flags&wantCreate != wantCreate || calls[1].err != nil {
			t.Errorf("call 2 = (flags=%#x, err=%v), want O_CREAT|O_EXCL|O_NOFOLLOW, nil", calls[1].flags, calls[1].err)
		}
		info, err := os.Lstat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got, want := info.Mode(), os.FileMode(0o666); got != want {
			t.Errorf("created file mode is %v, want %v", got, want)
		}
	})

	t.Run("concurrent creator race gets EEXIST then retries plain open", func(t *testing.T) {
		dir, dirFD := openTestDir(t)
		path := filepath.Join(dir, "slot-0")
		const raced = "raced\n"
		type call struct {
			flags int
			err   error
		}
		var calls []call
		wrapped := func(dfd int, name string, flags int, mode uint32) (int, error) {
			if len(calls) == 1 {
				if err := os.WriteFile(path, []byte(raced), 0o666); err != nil {
					t.Fatalf("plant raced file: %v", err)
				}
				if err := os.Chmod(path, 0o666); err != nil {
					t.Fatalf("chmod raced file: %v", err)
				}
			}
			fd, err := openat(dfd, name, flags, mode)
			calls = append(calls, call{flags: flags, err: err})
			return fd, err
		}
		file, err := openSharedAtWith(dirFD, "slot-0", path, wrapped, fstat)
		if err != nil {
			t.Fatalf("openSharedAtWith raced create: %v", err)
		}
		defer file.Close()
		if len(calls) != 3 {
			t.Fatalf("openat called %d times, want 3: %+v", len(calls), calls)
		}
		if calls[0].flags&unix.O_CREAT != 0 || !errors.Is(calls[0].err, unix.ENOENT) {
			t.Errorf("call 1 = (flags=%#x, err=%v), want no O_CREAT, ENOENT", calls[0].flags, calls[0].err)
		}
		const wantCreate = unix.O_CREAT | unix.O_EXCL | unix.O_NOFOLLOW
		if calls[1].flags&wantCreate != wantCreate || !errors.Is(calls[1].err, unix.EEXIST) {
			t.Errorf("call 2 = (flags=%#x, err=%v), want O_CREAT|O_EXCL|O_NOFOLLOW, EEXIST", calls[1].flags, calls[1].err)
		}
		if calls[2].flags&unix.O_CREAT != 0 || calls[2].flags&unix.O_NOFOLLOW == 0 || calls[2].err != nil {
			t.Errorf("call 3 = (flags=%#x, err=%v), want no O_CREAT, O_NOFOLLOW, nil", calls[2].flags, calls[2].err)
		}
		got, err := io.ReadAll(file)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != raced {
			t.Errorf("opened file reads %q, want %q", got, raced)
		}
	})

	t.Run("an existing file its maker sets to 0666 just after the open is taken", func(t *testing.T) {
		dir, dirFD := openTestDir(t)
		path := filepath.Join(dir, "slot-0")
		var modes []uint32
		wrapped := func(dfd int, name string, flags int, mode uint32) (int, error) {
			if flags&unix.O_CREAT == 0 {
				// Another binary made the file and has not yet set its mode: it does so only once
				// this open has returned and the take has read the mode the file was made with.
				if err := os.WriteFile(path, nil, 0o644); err != nil {
					return -1, err
				}
				if err := os.Chmod(path, 0o644); err != nil {
					return -1, err
				}
			}
			return openat(dfd, name, flags, mode)
		}
		// The maker sets the mode just after the first fstat of the opened file has read it, so the
		// take refuses the file unless it reads the mode again.
		stated := func(fd int, stat *unix.Stat_t) error {
			err := fstat(fd, stat)
			modes = append(modes, uint32(stat.Mode)&0o7777)
			if len(modes) == 1 {
				if err := os.Chmod(path, 0o666); err != nil {
					t.Fatalf("set the maker's mode: %v", err)
				}
			}
			return err
		}
		file, err := openSharedAtWith(dirFD, "slot-0", path, wrapped, stated)
		if err != nil {
			t.Fatalf("openSharedAtWith refused a file its maker set to 0666 just after the open's first fstat: %v", err)
		}
		file.Close()
		if len(modes) < 2 || modes[0] != 0o644 || modes[len(modes)-1] != 0o666 {
			t.Errorf("fstat of the opened file read modes %04o, want 0644 first and 0666 last", modes)
		}
	})

	// planted is slot-0 made at 0666 in a directory of its own, and an openFn whose first refused plain
	// opens of it fail with EACCES, as an open of another account's file its umask closed does.
	planted := func(t *testing.T, refused int) (string, int, openatFunc, *int) {
		t.Helper()
		dir, dirFD := openTestDir(t)
		path := filepath.Join(dir, "slot-0")
		if err := os.WriteFile(path, nil, 0o666); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, 0o666); err != nil {
			t.Fatal(err)
		}
		plain := 0
		wrapped := func(dfd int, name string, flags int, mode uint32) (int, error) {
			if flags&unix.O_CREAT == 0 {
				if plain++; plain <= refused {
					return -1, unix.EACCES
				}
			}
			return openat(dfd, name, flags, mode)
		}
		return path, dirFD, wrapped, &plain
	}
	t.Run("a plain open refused while another account's maker sets the mode is tried again", func(t *testing.T) {
		path, dirFD, wrapped, plain := planted(t, 3)
		file, err := openSharedAtWith(dirFD, "slot-0", path, wrapped, fstat)
		if err != nil {
			t.Fatalf("openSharedAtWith gave up after %d refused plain opens: %v", *plain, err)
		}
		file.Close()
		if *plain != 4 {
			t.Errorf("openSharedAtWith made %d plain opens, want 3 refused and 1 that opens", *plain)
		}
	})
	t.Run("a plain open refused past the bound is refused, naming the file", func(t *testing.T) {
		t.Parallel()
		path, dirFD, wrapped, _ := planted(t, math.MaxInt)
		started := time.Now()
		file, err := openSharedAtWith(dirFD, "slot-0", path, wrapped, fstat)
		if err == nil {
			file.Close()
			t.Fatal("openSharedAtWith opened a file every plain open of which was refused")
		}
		if !errors.Is(err, unix.EACCES) || !strings.Contains(err.Error(), path) {
			t.Errorf("the refusal %q is not EACCES naming %s", err, path)
		}
		if waited := time.Since(started); waited < sharedModeWait {
			t.Errorf("openSharedAtWith gave up after %v, before sharedModeWait (%v)", waited, sharedModeWait)
		}
	})

	t.Run("an existing file at another mode is refused and keeps its mode and content", func(t *testing.T) {
		t.Parallel()
		dir, dirFD := openTestDir(t)
		path := filepath.Join(dir, "slot-0")
		const body = "left at 0644\n"
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, 0o644); err != nil { // 0644 whatever this process's umask
			t.Fatal(err)
		}
		file, err := openSharedAtWith(dirFD, "slot-0", path, openat, fstat)
		if err == nil {
			file.Close()
			t.Fatalf("openSharedAtWith opened an existing file of 0644")
		}
		if !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), "remove it") {
			t.Errorf("the refusal %q does not name %s and say to remove it", err, path)
		}
		info, err := os.Lstat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got, want := info.Mode(), os.FileMode(0o644); got != want {
			t.Errorf("the refused file is %v after the open, want %v as it was", got, want)
		}
		if got, err := os.ReadFile(path); err != nil || string(got) != body {
			t.Errorf("the refused file reads %q (%v) after the open, want %q as it was", got, err, body)
		}
	})

	t.Run("symlink at leaf fails with ELOOP and leaves target untouched", func(t *testing.T) {
		dir, dirFD := openTestDir(t)
		target := filepath.Join(t.TempDir(), "outside-target")
		const body = "private target\n"
		if err := os.WriteFile(target, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(target, 0o600); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(dir, "slot-0")
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
		var calls int
		wrapped := func(dfd int, name string, flags int, mode uint32) (int, error) {
			calls++
			return openat(dfd, name, flags, mode)
		}
		file, err := openSharedAtWith(dirFD, "slot-0", link, wrapped, fstat)
		if file != nil {
			_ = file.Close()
		}
		if !errors.Is(err, unix.ELOOP) || !strings.Contains(err.Error(), link) {
			t.Fatalf("openSharedAtWith symlink = %v, want ELOOP naming %q", err, link)
		}
		if calls != 1 {
			t.Errorf("openat called %d times on symlink, want 1", calls)
		}
		info, err := os.Lstat(target)
		if err != nil {
			t.Fatal(err)
		}
		if got, want := info.Mode(), os.FileMode(0o600); got != want {
			t.Errorf("target mode is %v, want %v", got, want)
		}
		got, err := os.ReadFile(target)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != body {
			t.Errorf("target content is %q, want %q", got, body)
		}
	})
}
