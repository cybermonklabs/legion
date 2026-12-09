package testdb

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sys/unix"
)

func TestAProcessSlotIsOneSlotOfTheServersBudget(t *testing.T) {
	t.Parallel()
	admin, id := processSlotServer(t)
	tmp := t.TempDir()
	env := []string{"DISPATCH_TEST_DATABASE_URL=" + admin, "TMPDIR=" + tmp, SlotsEnv + "=3"}
	process := startSlotsChild(t, slotsOrders{Process: true, Hold: true}, nil, env...)
	got := process.await(t, slotsResult, "the process's one slot without testing flags")
	dir := filepath.Join(tmp, "dispatch-test-slots", id)
	if want := []string{"1", "3", "0", "0", "false", "0", dir}; !slices.Equal(got[1:], want) {
		t.Fatalf("process result %q, want %q:\n%s", got[1:], want, process.Output.String())
	}
	if locked := lockedSlots(t, dir); !slices.Equal(locked, []string{"slot-0"}) {
		t.Fatalf("repeated process takes hold %v, want exactly slot-0", locked)
	}
	copy := startSlotsChild(t, slotsOrders{Process: true}, nil,
		append(slices.Clone(env), SlotHolderEnv+"="+strconv.Itoa(process.Cmd.Process.Pid))...)
	copied := copy.await(t, slotsResult, "the process copy's existing holder")
	if copied[1] != "0" || copied[5] != "true" || tookLine.MatchString(copy.Output.String()) {
		t.Fatalf("a copy claimed a new take:\n%s", copy.Output.String())
	}
	if err := copy.wait(t, "the copy's exit"); err != nil {
		t.Fatal(err)
	}

	binary := startSlotsChild(t, slotsOrders{Server: true, Hold: true}, []string{"-test.parallel=2"}, env...)
	binary.await(t, waitingLine, "the test binary waiting for its third slot")
	dirFD, _, err := openDirNoFollow(unix.AT_FDCWD, dir, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(dirFD)
	holders, err := slotHolders(dirFD, dir)
	if err != nil {
		t.Fatal(err)
	}
	byPID := map[int]int{}
	for _, h := range holders {
		byPID[h.pid] = h.slots
	}
	if byPID[process.Cmd.Process.Pid] != 1 || byPID[binary.Cmd.Process.Pid] != 2 {
		t.Fatalf("process and test binary hold %v, want 1 and 2 of the same three slots", byPID)
	}
	process.stdin.Close()
	if err := process.wait(t, "the process releasing its slot at exit"); err != nil {
		t.Fatal(err)
	}
	full := binary.await(t, slotsResult, "the test binary taking the full budget after process exit")
	if full[1] != "3" || full[2] != "3" || full[7] != dir {
		t.Fatalf("test binary did not take the full budget:\n%s", binary.Output.String())
	}
	binary.stdin.Close()
	if err := binary.wait(t, "the test binary's exit"); err != nil {
		t.Fatal(err)
	}
	t.Logf("process and copy:\n%s%s\ntest binary:\n%s", process.Output.String(), copy.Output.String(), binary.Output.String())
}

func TestACancelledProcessSlotWaitReleasesItsLeasesAndGate(t *testing.T) {
	t.Parallel()
	admin, id := processSlotServer(t)
	for _, partial := range []bool{false, true} {
		name := "the process API"
		if partial {
			name = "a partial take in the shared machinery"
		}
		t.Run(name, func(t *testing.T) {
			tmp := t.TempDir()
			dir := filepath.Join(tmp, "dispatch-test-slots", id)
			env := []string{"DISPATCH_TEST_DATABASE_URL=" + admin, "TMPDIR=" + tmp, SlotsEnv + "=2"}
			holder := startSlotsChild(t, slotsOrders{Server: true, Hold: true}, []string{"-test.parallel=1"}, env...)
			holder.await(t, slotsResult, "the holder spending both slots")
			if partial {
				holder.stdin.Close()
				if err := holder.wait(t, "the initial holder's exit"); err != nil {
					t.Fatal(err)
				}
				holder = startSlotsChild(t, slotsOrders{Process: true, Hold: true}, nil, env...)
				holder.await(t, slotsResult, "the process holding one of two slots")
			}
			orders := slotsOrders{Process: !partial, Context: partial, Tests: 1, Dir: dir, Count: 2, Cancel: true, Hold: true}
			waiter := startSlotsChild(t, orders, nil, env...)
			waiter.await(t, waitingLine, "the actual connection-budget wait")
			if partial && len(lockedSlots(t, dir)) != 2 {
				t.Fatal("the waiting take holds no partial lease")
			}
			if _, err := waiter.stdin.Write([]byte("c")); err != nil {
				t.Fatal(err)
			}
			failure := waiter.await(t, slotsError, "the cancelled budget wait's error")
			requested := 1
			if partial {
				requested = 2
			}
			for _, want := range []string{"connection budget wait", "context canceled", fmt.Sprintf("requested %d slots, 0 free at cancellation", requested), dir} {
				if !strings.Contains(failure[1], want) {
					t.Errorf("error %q lacks %q", failure[1], want)
				}
			}
			waiter.await(t, slotsLockedAfterError, "the leases after cancellation while the waiter stays alive")
			dirFD, _, err := openDirNoFollow(unix.AT_FDCWD, dir, dir)
			if err != nil {
				t.Fatal(err)
			}
			defer unix.Close(dirFD)
			if pid, _, held := lockedBy(dirFD, "gate"); held {
				t.Fatalf("cancelled waiter left the gate held by pid %d", pid)
			}
			holder.stdin.Close()
			if err := holder.wait(t, "the holder's exit"); err != nil {
				t.Fatal(err)
			}
			if locked := lockedSlots(t, dir); len(locked) != 0 {
				t.Fatalf("cancelled, still-live waiter left leases %v", locked)
			}
			next := startSlotsChild(t, slotsOrders{Server: true}, []string{"-test.parallel=1"}, env...)
			got := next.await(t, slotsResult, "a second process taking the full budget while the cancelled one lives")
			if got[1] != "2" || got[2] != "2" {
				t.Fatalf("second process result %q, want both slots", got)
			}
			if err := next.wait(t, "the second process's exit"); err != nil {
				t.Fatal(err)
			}
			t.Logf("cancelled waiter:\n%s\nnext process:\n%s", waiter.Output.String(), next.Output.String())
			waiter.stdin.Close()
			if err := waiter.wait(t, "the cancelled process's exit"); err == nil {
				t.Fatal("cancelled process exited successfully")
			}
		})
	}
}

func TestProcessSlotDiscoveryUsesTheCallerContextAndHidesCredentials(t *testing.T) {
	t.Parallel()
	admin, _ := processSlotServer(t)
	server, err := url.Parse(admin)
	if err != nil {
		t.Fatal("the server URL does not parse")
	}
	const credential = "process-budget-marker"
	server.User = url.UserPassword(server.User.Username(), credential)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = takeProcessSlot(ctx, server.String(), "")
	if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "connection budget") {
		t.Fatalf("cancelled discovery = %v, want a budget error wrapping context.Canceled", err)
	}
	if strings.Contains(err.Error(), credential) {
		t.Fatal("discovery printed the credential")
	}
	for _, raw := range []string{"postgres://%zz:" + credential, server.String() + "&pool_max_conns=bad"} {
		_, err := takeProcessSlot(t.Context(), raw, "")
		if err == nil || strings.Contains(err.Error(), credential) {
			t.Fatal("invalid discovery settings succeeded or printed the credential")
		}
	}
}

func processSlotServer(t *testing.T) (string, string) {
	t.Helper()
	admin := os.Getenv("DISPATCH_TEST_DATABASE_URL")
	if admin == "" {
		t.Skip("DISPATCH_TEST_DATABASE_URL must be set to share a server's process slots")
	}
	conn, err := pgx.Connect(t.Context(), WithConnectDeadline(t, admin))
	if err != nil {
		t.Fatal("connect to the budget test server")
	}
	defer conn.Close(context.Background())
	var id string
	if err := conn.QueryRow(t.Context(), "select system_identifier::text from pg_control_system()").Scan(&id); err != nil {
		t.Fatal(err)
	}
	return admin, id
}
