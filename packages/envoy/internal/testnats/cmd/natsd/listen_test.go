package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/fixtureenv"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

// natsdArgsEnv, when set, makes the test binary natsd itself: TestMain runs run on these arguments,
// one per line, so a test can start natsd as a process and signal it as a script does.
const natsdArgsEnv = "NATSD_TEST_ARGS"

// natsdDrawsEnv, beside natsdArgsEnv, names the addresses that natsd's claim draws first, comma
// separated, before LoopbackIP's: a row forces the address a second natsd meets.
const natsdDrawsEnv = "NATSD_TEST_DRAWS"

// TestMain runs this binary as natsd where natsdArgsEnv is set, and runs the tests otherwise. Only
// TestMain makes natsd of a copy a test starts: in a build of these tests without it, such a copy
// runs the tests, each of which starts copies that run them again. natsdCopy refuses to start a
// copy in such a process (natsdCopyRefusal), and TestACopyStartedAsNatsdRunsAsNatsd fails in such
// a build by name.
func TestMain(m *testing.M) {
	if args, ok := os.LookupEnv(natsdArgsEnv); ok {
		if draws := os.Getenv(natsdDrawsEnv); draws != "" {
			drawHost = drawsFirst(strings.Split(draws, ","))
		}
		if err := run(strings.Split(args, "\n")); err != nil {
			fmt.Fprintf(os.Stderr, "natsd: %v\n", err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// natsdCopy is the path of this test binary, which a test runs as natsd with natsdArgsEnv in the
// copy's environment. It fails t where natsdCopyRefusal refuses.
func natsdCopy(t *testing.T) string {
	t.Helper()
	if err := natsdCopyRefusal(); err != nil {
		t.Fatal(err)
	}
	return os.Args[0]
}

type natsdChild struct {
	cmd     *exec.Cmd
	output  *logtest.Buffer
	exited  chan struct{}
	waitErr error
	host    string
}

func startNatsdChild(t *testing.T, startMessage string, args ...string) *natsdChild {
	t.Helper()
	child := &natsdChild{
		cmd:    exec.Command(natsdCopy(t)),
		output: &logtest.Buffer{},
		exited: make(chan struct{}),
	}
	child.cmd.Env = append(os.Environ(), natsdArgsEnv+"="+strings.Join(args, "\n"))
	child.cmd.Stdout, child.cmd.Stderr = child.output, child.output
	require.NoError(t, child.cmd.Start(), startMessage)
	t.Cleanup(func() {
		select {
		case <-child.exited:
		default:
			_ = child.cmd.Process.Kill()
		}
		<-child.exited
		if child.host != "" {
			if err := testport.Release(testport.ClaimDir(), child.host, child.cmd.Process.Pid); err != nil {
				t.Errorf("release natsd's claim on %s after reaping it: %v", child.host, err)
			}
		}
		if t.Failed() {
			t.Logf("natsd output:\n%s", child.output.String())
		}
	})
	// This goroutine alone owns Wait; cleanup joins it rather than waiting a second time.
	go func() {
		child.waitErr = child.cmd.Wait()
		close(child.exited)
	}()
	return child
}

func natsdOwnedHost(t *testing.T, pid int) string {
	t.Helper()
	dir := testport.ClaimDir()
	entries, err := os.ReadDir(dir)
	require.NoError(t, err, "read natsd's claims directory")
	want := strconv.Itoa(pid) + "\n"
	host := ""
	for _, entry := range entries {
		raw, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil || string(raw) != want {
			continue
		}
		require.Empty(t, host, "natsd PID %d owns claims on both %s and %s", pid, host, entry.Name())
		host = entry.Name()
	}
	require.NotEmpty(t, host, "no complete claim record names natsd PID %d", pid)
	return host
}

// natsdCopyRefusal is why this process may start no copy of this test binary, nil when it may. A
// process that has natsdArgsEnv set was started as natsd, and TestMain runs such a process as
// natsd, so one that runs the tests runs in a build without TestMain, and a copy started there
// would run the tests again.
func natsdCopyRefusal() error {
	if args, ok := os.LookupEnv(natsdArgsEnv); ok {
		return fmt.Errorf("this process has %s=%q, so a test started it as natsd, but it runs the tests: this build of the tests has no TestMain that runs natsd, and a copy started here would run the tests again", natsdArgsEnv, args)
	}
	return nil
}

// natsdCopyRefusal, which natsdCopy asks before any copy starts, refuses a process that has
// natsdArgsEnv set and no other. While TestMain is in the build no copy reaches it, so this test
// is what holds the refusal.
func TestAProcessStartedAsNatsdStartsNoCopy(t *testing.T) {
	// Not parallel: it unsets and sets natsdArgsEnv (fixtureenv.Unset and t.Setenv).
	fixtureenv.Unset(t, natsdArgsEnv)
	if err := natsdCopyRefusal(); err != nil {
		t.Fatalf("with %s unset: %v, want no refusal", natsdArgsEnv, err)
	}
	t.Setenv(natsdArgsEnv, "-h")
	if err := natsdCopyRefusal(); err == nil || !strings.Contains(err.Error(), natsdArgsEnv+`="-h"`) {
		t.Fatalf("with %s=-h: %v, want a refusal that names it", natsdArgsEnv, err)
	}
}

// A copy started as natsd runs as natsd: given -h in natsdArgsEnv, it prints natsd's own flags,
// -claim-for among them, and exits 0. Its command line is -h too: in a build without TestMain, the
// testing package reads that -h before any test runs, prints its own flag usage and exits 0, so
// this test fails there by name and its copy starts no copy of its own.
func TestACopyStartedAsNatsdRunsAsNatsd(t *testing.T) {
	t.Parallel()
	cmd := exec.Command(natsdCopy(t), "-h")
	cmd.Env = append(os.Environ(), natsdArgsEnv+"=-h")
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "-claim-for") {
		t.Fatalf("a copy started as natsd with -h: %v, want exit 0 and natsd's flags, -claim-for among them\n%s", err, out)
	}
}

// drawsFirst draws hosts in order, then what testport.LoopbackIP draws.
func drawsFirst(hosts []string) func() net.IP {
	return func() net.IP {
		if len(hosts) == 0 {
			return testport.LoopbackIP()
		}
		host := hosts[0]
		hosts = hosts[1:]
		return net.ParseIP(host)
	}
}

// startNatsd starts this test binary as natsd on args and returns it, with the address its log
// names on the line a script reads (`Listening for client connections on <address>:<port>`).
func startNatsd(t *testing.T, args ...string) (*exec.Cmd, string) {
	t.Helper()
	return startNatsdWith(t, nil, args...)
}

// startNatsdWith is startNatsd with env added to natsd's environment. It fails the test on
// natsdStart's error, which names natsd's own message and its exit status.
func startNatsdWith(t *testing.T, env []string, args ...string) (*exec.Cmd, string) {
	t.Helper()
	cmd, address, err := natsdStart(t, env, args...)
	if err != nil {
		t.Fatal(err)
	}
	return cmd, address
}

// natsdStart starts this test binary as natsd on args, with env added to its environment, and
// returns it with the address its log names on the line a script reads, or an error when natsd
// exits before it names one. It keeps everything natsd writes, and the wait for the address ends
// on one of two facts: the line names an address, or natsd's output ends (natsd has exited). The
// second returns at once an error that holds natsd's own output and its exit status (what
// cmd.Wait() returns), so a natsd that refuses to start (a claims directory it refuses, say) is
// named by its own message. The wait has no span of its own: testwait.Receive bounds it by the
// binary's deadline.
func natsdStart(t *testing.T, env []string, args ...string) (*exec.Cmd, string, error) {
	t.Helper()
	cmd := exec.Command(natsdCopy(t))
	cmd.Env = append(append(os.Environ(), env...), natsdArgsEnv+"="+strings.Join(args, "\n"))
	out, err := cmd.StdoutPipe()
	require.NoError(t, err)
	cmd.Stderr = cmd.Stdout
	require.NoError(t, cmd.Start())
	t.Cleanup(func() {
		_ = cmd.Process.Signal(syscall.SIGTERM)
		_ = cmd.Wait()
	})
	listening := regexp.MustCompile(`Listening for client connections on (\S+:\d+)$`)
	output := &logtest.Buffer{}
	// One value: the address natsd names, or "" once its output has ended with none named.
	found := make(chan string, 1)
	go func() {
		named := false
		scanner := bufio.NewScanner(out)
		for scanner.Scan() {
			_, _ = output.Write(append(scanner.Bytes(), '\n'))
			if match := listening.FindStringSubmatch(scanner.Text()); match != nil && !named {
				named = true
				found <- match[1]
			}
		}
		if !named {
			found <- ""
		}
	}()
	address := testwait.Receive(t, fmt.Sprintf("natsd %q to name its client address", args), found)
	if address == "" {
		return nil, "", fmt.Errorf("natsd %q exited before it named a client address (%v); its output:\n%s", args, cmd.Wait(), output.String())
	}
	return cmd, address, nil
}

// A natsd that exits before it names an address ends its start at once, and natsdStart's error
// names natsd's own message and its exit status: given -a 192.0.2.1, an address that is no
// loopback address, listenHost refuses it and natsd exits 1 naming the refusal. A start that
// waited for the address line alone would wait until testwait.Receive gave up, naming neither.
func TestAStartThatEndsBeforeAnAddressReturnsNatsdsMessage(t *testing.T) {
	t.Parallel()
	_, _, err := natsdStart(t, nil, "-a", "192.0.2.1")
	require.ErrorContains(t, err, "-a 192.0.2.1 is no loopback address", "natsd's own refusal")
	require.ErrorContains(t, err, "exit status 1", "natsd's exit status")
}

// natsInfoAt dials address and reads its first line, and returns the server_id that line names
// (natsServerID), or says why it names none. Neither step has a bound of its own: its caller's
// wait bounds it.
func natsInfoAt(address string) (string, error) {
	conn, err := net.Dial("tcp", address)
	if err != nil {
		return "", err
	}
	defer conn.Close()
	return natsServerID(conn)
}

// natsServerID reads the first line the server at the other end of conn writes, and returns the
// server_id of that line's NATS INFO (`INFO {json}`), or says why that line is no NATS INFO line
// naming one.
func natsServerID(conn net.Conn) (string, error) {
	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		return "", fmt.Errorf("read: %w", err)
	}
	payload, ok := strings.CutPrefix(line, "INFO ")
	if !ok {
		return "", fmt.Errorf("first line %q, not INFO", line)
	}
	var info struct {
		ServerID string `json:"server_id"`
	}
	if err := json.Unmarshal([]byte(payload), &info); err != nil {
		return "", fmt.Errorf("INFO line %q: %w", line, err)
	}
	if info.ServerID == "" {
		return "", fmt.Errorf("INFO line %q names no server_id", line)
	}
	return info.ServerID, nil
}

// requireNatsInfo waits for the NATS server at address to answer with its INFO line, fails the
// test, naming why, when it does not, and returns the server_id that line names. natsd writes INFO
// only once its accept loop runs, which a loaded machine can hold well after natsd has logged its
// address, so the wait has no span of its own: testwait.Returns, which waits with testwait.Receive,
// bounds it by the binary's deadline.
func requireNatsInfo(t *testing.T, address string) string {
	t.Helper()
	var id string
	var err error
	testwait.Returns(t, fmt.Sprintf("a NATS INFO line from %s", address), func() {
		id, err = natsInfoAt(address)
	})
	require.NoError(t, err, "the address natsd named, %s, does not answer", address)
	return id
}

// Given no -a, natsd listens on a loopback address of its own, claimed for its process while it
// runs, and names that address on the line a script reads its port from. A client that dials
// 127.0.0.1 at the same port does not reach natsd: the stray client of another stack, which dials
// the address its own server had, is out of its reach. The test controls what that client meets
// there rather than reading whatever else holds the port: it first holds a port the kernel chooses
// on 127.0.0.1 with a listener of its own, which writes heldLine to each connection it accepts, and
// starts natsd on that port. natsd's named address then answers with natsd's own INFO, which names
// its server_id, and 127.0.0.1 at that port answers with heldLine. While the held listener listens,
// no other socket can bind 127.0.0.1 at that port (a second socket shares a listening socket's exact
// address only when both set SO_REUSEPORT, and net.Listen sets SO_REUSEADDR alone) and a dial to
// 127.0.0.1 reaches a listener on 127.0.0.1 before any wildcard listener. So no silent peer can
// intercept the dial, and a natsd that listens on 127.0.0.1 cannot start on the held port, failing
// at natsdStart with natsd's own message.
func TestNatsdListensOnALoopbackAddressOfItsOwnAndNamesIt(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("only Linux brings up every address of 127.0.0.0/8; elsewhere natsd listens on 127.0.0.1")
	}
	const heldLine = "not natsd: the listener this test holds on 127.0.0.1\n"
	held, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err, "hold a port on 127.0.0.1")
	t.Cleanup(func() { _ = held.Close() })
	go func() {
		for {
			conn, err := held.Accept()
			if err != nil {
				return // The cleanup closed the listener.
			}
			_, _ = conn.Write([]byte(heldLine))
			_ = conn.Close()
		}
	}()
	heldPort := fmt.Sprint(held.Addr().(*net.TCPAddr).Port)
	cmd, address, err := natsdStart(t, nil, "-p", heldPort, "-store_dir", t.TempDir())
	if err != nil {
		t.Fatalf("natsd could not listen at its own address on port %s, the port this test holds on 127.0.0.1: %v", heldPort, err)
	}
	host, port, err := net.SplitHostPort(address)
	require.NoError(t, err)
	ip := net.ParseIP(host)
	require.NotNil(t, ip, "natsd named %q, no IP address", host)
	require.True(t, ip.IsLoopback(), "natsd listens on %s, no loopback address", host)
	require.NotEqual(t, "127.0.0.1", host, "natsd still listens on 127.0.0.1")
	require.Equal(t, heldPort, port, "natsd, given -p %s, listens on another port", heldPort)
	id := requireNatsInfo(t, address)
	stray := net.JoinHostPort("127.0.0.1", port)
	var line string
	var strayErr error
	testwait.Returns(t, fmt.Sprintf("the listener this test holds at %s to write its line", stray), func() {
		conn, err := net.Dial("tcp", stray)
		if err != nil {
			strayErr = err
			return
		}
		defer conn.Close()
		line, strayErr = bufio.NewReader(conn).ReadString('\n')
	})
	require.NoError(t, strayErr, "the dial of %s, which this test holds", stray)
	require.Equal(t, heldLine, line, "the dial of %s reaches a server other than the listener this test holds there (natsd's INFO names server_id %s)", stray, id)

	claim := filepath.Join(testport.ClaimDir(), host)
	raw, err := os.ReadFile(claim)
	require.NoError(t, err, "natsd holds no claim on %s", host)
	require.Equal(t, fmt.Sprint(cmd.Process.Pid), strings.TrimSpace(string(raw)))

	require.NoError(t, cmd.Process.Signal(syscall.SIGTERM))
	require.NoError(t, cmd.Wait())
	_, err = os.Stat(claim)
	require.ErrorIs(t, err, os.ErrNotExist, "natsd left its claim on %s behind", host)
}

// Given -a, natsd listens on that address and claims nothing, since the caller that keeps the
// address for a restart owns it; an address that is no loopback address is refused.
func TestNatsdTakesTheLoopbackAddressItIsGivenAndRefusesAnyOther(t *testing.T) {
	host := "127.0.0.1"
	if runtime.GOOS == "linux" {
		host = testport.LoopbackIP().String()
	}
	_, address := startNatsd(t, "-a", host, "-p", "-1", "-store_dir", t.TempDir())
	got, _, err := net.SplitHostPort(address)
	require.NoError(t, err)
	require.Equal(t, host, got)
	requireNatsInfo(t, address)
	if runtime.GOOS == "linux" {
		_, err = os.Stat(filepath.Join(testport.ClaimDir(), host))
		require.ErrorIs(t, err, os.ErrNotExist, "natsd claimed %s, which its caller gave it", host)
	}

	// listenHost itself, the check run makes before it starts a server: a check that let one of
	// these through then fails here by name, not by a server started in the test process.
	for _, refused := range []string{"0.0.0.0", "10.1.2.3", "localhost"} {
		_, _, err := listenHost(refused, 0)
		require.ErrorContains(t, err, "no loopback address", "-a %s", refused)
	}
}

// With -claim-for, the claim is that process's and outlasts natsd: a script starts natsd with
// -claim-for $$, stops it, and restarts it with -a on the address it read and its old port, while
// the claim keeps every other stack off that address. A second natsd started in the gap, as a
// second stack starts one, whose claim draws that very address first, is given another, so its
// port cannot be the restart's, and the claim still names the script.
func TestARestartWithClaimForKeepsTheAddressAndThePort(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("off Linux every natsd shares 127.0.0.1")
	}
	store := t.TempDir()
	first, address := startNatsd(t, "-claim-for", fmt.Sprint(os.Getpid()), "-p", "-1", "-store_dir", store)
	host, port, err := net.SplitHostPort(address)
	require.NoError(t, err)
	claim := filepath.Join(testport.ClaimDir(), host)
	t.Cleanup(func() { _ = testport.Release(testport.ClaimDir(), host, os.Getpid()) })
	require.NoError(t, first.Process.Signal(syscall.SIGTERM))
	require.NoError(t, first.Wait())
	raw, err := os.ReadFile(claim)
	require.NoError(t, err, "the claim on %s went with the first natsd", host)
	require.Equal(t, fmt.Sprint(os.Getpid()), strings.TrimSpace(string(raw)))

	_, other := startNatsdWith(t, []string{natsdDrawsEnv + "=" + host}, "-p", port, "-store_dir", t.TempDir())
	otherHost, _, err := net.SplitHostPort(other)
	require.NoError(t, err)
	require.NotEqual(t, host, otherHost, "a second stack's natsd, whose claim drew %s first, took it while the script held it", host)
	raw, err = os.ReadFile(claim)
	require.NoError(t, err, "the claim on %s is gone after a second natsd drew it", host)
	require.Equal(t, fmt.Sprint(os.Getpid()), strings.TrimSpace(string(raw)), "the second natsd took the claim on %s", host)

	_, again := startNatsd(t, "-a", host, "-p", port, "-store_dir", store)
	require.Equal(t, address, again, "the restart came back elsewhere")
	requireNatsInfo(t, again)
}
