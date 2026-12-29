package testdb

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sys/unix"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const slotsChildEnv = "TESTDB_SLOTS_CHILD"

const slotsServer = "slots-test:5432"

type slotsOrders struct {
	Count      int
	Tests      int
	Umask      int
	SwapRoot   string
	SwapID     string
	SwapAside  string
	SwapTarget string
}

var (
	slotsResult     = regexp.MustCompile(`(?m)^testdb-slots-child: took=(\d+) of=(\d+) tests=(\d+) processes=(\d+) copy=(true|false) parallel=(\d+) dir=(.*)$`)
	slotsError      = regexp.MustCompile(`(?m)^testdb-slots-child: error: (.*)$`)
	slotsHolderLine = regexp.MustCompile(`(?m)^testdb-slots-child: holder pid=(\d+) slots=(\d+)$`)
)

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
		slots, err = takeSlotsInFD(dirFD, dir, slotsServer, orders.Count, need{tests: orders.Tests}, os.Stderr)
		if err == nil {
			holders, holdersErr := slotHolders(dirFD, dir)
			if holdersErr != nil {
				t.Fatalf("slotHolders: %v", holdersErr)
			}
			for _, h := range holders {
				fmt.Printf("testdb-slots-child: holder pid=%d slots=%d\n", h.pid, h.slots)
			}
		}
	default:
		slots, err = TakeSlots(os.Getenv("DISPATCH_TEST_DATABASE_URL"), 0, 0)
	}
	if err != nil {
		fmt.Printf("testdb-slots-child: error: %v\n", err)
		t.FailNow()
	}
	fmt.Printf("testdb-slots-child: took=%d of=%d tests=%d processes=%d copy=%t parallel=%s dir=%s\n",
		slots.Took, slots.Of, slots.Tests, slots.Processes, slots.Copy, flag.Lookup("test.parallel").Value.String(), slots.Dir)
}

type slotsChild struct {
	*cmdtest.Process
}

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
	return &slotsChild{Process: cmdtest.Start(t, "a slots child", cmd)}
}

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

func (c *slotsChild) wait(t *testing.T, what string) error {
	t.Helper()
	testwait.Receive(t, what, c.Exited)
	if state := c.Cmd.ProcessState; !state.Success() {
		return &exec.ExitError{ProcessState: state}
	}
	return nil
}

func ownerOf(pid int) string {
	return fmt.Sprintf("%d %s\n", pid, filepath.Base(os.Args[0]))
}

func TestSlotDirectorySeparatesCopiesOfAPostgresSnapshot(t *testing.T) {
	t.Parallel()
	native, err := slotDirName("+42", "")
	if err != nil || native != "42" {
		t.Fatalf("native slot directory = %q, %v; want 42", native, err)
	}
	keys := make(map[string]bool, 2)
	for _, data := range []string{"/tmp/first/pg-5432", "/tmp/second/pg-5432"} {
		key, err := slotDirName("42", data)
		if err != nil {
			t.Fatal(err)
		}
		if key == native || keys[key] || !filepath.IsLocal(key) || filepath.Base(key) != key {
			t.Fatalf("snapshot directory %q got a shared or unsafe slot key %q", data, key)
		}
		keys[key] = true
	}
}

// If this test fails because it is brittle, delete it.
func TestTakeSlotsMakesTheSlotDirectoryAndFilesSharedByEveryAccount(t *testing.T) {
	t.Parallel()
	if os.Getenv("DISPATCH_TEST_DATABASE_URL") == "" {
		t.Skip("DISPATCH_TEST_DATABASE_URL must be set to take a server's slots")
	}
	const sharedDir = os.ModeDir | os.ModeSticky | 0o777
	take := func(t *testing.T, tmp string) *slotsChild {
		t.Helper()
		return startSlotsChild(t, slotsOrders{Umask: 0o077}, nil, "TMPDIR="+tmp, "GOMAXPROCS=16")
	}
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
		if err := os.Chmod(shared, 0o755); err != nil {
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
		if err := os.Chmod(target, 0o600); err != nil {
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
			child := startSlotsChild(t, slotsOrders{}, nil, SlotsDirEnv+"="+root)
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
			child := startSlotsChild(t, slotsOrders{}, nil, SlotsDirEnv+"="+root)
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
			child := startSlotsChild(t, slotsOrders{}, nil, SlotsDirEnv+"="+root)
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

// If this test fails because it is brittle, delete it.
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
				if err := os.WriteFile(path, nil, 0o644); err != nil {
					return -1, err
				}
				if err := os.Chmod(path, 0o644); err != nil {
					return -1, err
				}
			}
			return openat(dfd, name, flags, mode)
		}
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
		if err := os.Chmod(path, 0o644); err != nil {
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
