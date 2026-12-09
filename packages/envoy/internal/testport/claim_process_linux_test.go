package testport

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const claimChildEnv = "TESTPORT_CLAIM_CHILD"

// This named child alone runs in a copy: even without a TestMain, -test.run selects no parent
// test that could start another copy. Its stdin gates the unsafe window and keeps the owner alive
// after the operation. Closing stdin lets it exit without releasing the claim.
func TestClaimTransactionChild(t *testing.T) {
	// Not parallel: this child sets claimStep, which every registry operation reads.
	if os.Getenv(claimChildEnv) == "" {
		t.Skip("a subprocess of the registry transaction tests")
	}
	input := bufio.NewReader(os.Stdin)
	dir, pause := os.Getenv("TESTPORT_CLAIM_DIR"), os.Getenv("TESTPORT_CLAIM_PAUSE")
	claimStep = func(step, path string) {
		fmt.Printf("claim-event %s %s\n", step, filepath.Base(path))
		if step == pause {
			pause = ""
			if _, err := input.ReadString('\n'); err != nil {
				t.Fatalf("publication barrier: %v", err)
			}
		}
	}
	if owner := os.Getenv("TESTPORT_CLAIM_RELEASE"); owner != "" {
		pid, err := strconv.Atoi(owner)
		if err != nil {
			t.Fatal(err)
		}
		if err := Release(dir, "127.71.81.91", pid); err != nil {
			t.Fatal(err)
		}
		fmt.Println("claim-event released")
	} else {
		hosts := strings.Split(os.Getenv("TESTPORT_CLAIM_HOSTS"), ",")
		seed := os.Getenv("TESTPORT_CLAIM_SEED")
		host, err := ClaimFrom(dir, os.Getpid(), func() net.IP {
			if len(hosts) == 0 {
				t.Fatal("the transaction drew more hosts than the test provided")
			}
			host := hosts[0]
			hosts = hosts[1:]
			// A stale claim left after the sweep reaches direct allocation's check/unlink,
			// not just the draw callback. claimStep supplies the actual process barrier.
			if seed != "" {
				if err := os.WriteFile(filepath.Join(dir, host), []byte(seed+"\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				seed = ""
			}
			return net.ParseIP(host)
		})
		if err != nil {
			t.Fatal(err)
		}
		fmt.Printf("claim-event claimed %s\n", host)
	}
	if _, err := io.Copy(io.Discard, input); err != nil {
		t.Fatal(err)
	}
}

type claimProcess struct {
	*cmdtest.Process
	input io.WriteCloser
}

func startClaimProcess(t *testing.T, dir, hosts, pause string, env ...string) *claimProcess {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestClaimTransactionChild$", "-test.count=1", "-test.v")
	cmd.Env = append(os.Environ(), claimChildEnv+"=1", "TESTPORT_CLAIM_DIR="+dir,
		"TESTPORT_CLAIM_HOSTS="+hosts, "TESTPORT_CLAIM_PAUSE="+pause)
	cmd.Env = append(cmd.Env, env...)
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = input.Close() })
	return &claimProcess{Process: cmdtest.Start(t, "registry transaction child", cmd), input: input}
}

func (p *claimProcess) event(t *testing.T, prefixes ...string) string {
	t.Helper()
	return testwait.Until(t, "the registry child to report "+strings.Join(prefixes, " or "), func() (string, bool) {
		out := p.Output.String()
		lines := strings.Split(out, "\n")
		for _, line := range lines[:len(lines)-1] {
			for _, prefix := range prefixes {
				if strings.HasPrefix(line, "claim-event "+prefix) {
					return strings.TrimPrefix(line, "claim-event "), true
				}
			}
		}
		select {
		case <-p.Exited:
			t.Fatalf("the registry child exited %v before the barrier: %s", p.Cmd.ProcessState, out)
		default:
		}
		return out, false
	})
}

func (p *claimProcess) resume(t *testing.T) {
	t.Helper()
	if _, err := io.WriteString(p.input, "continue\n"); err != nil {
		t.Fatal(err)
	}
}

func (p *claimProcess) finish(t *testing.T) {
	t.Helper()
	if err := p.input.Close(); err != nil {
		t.Fatal(err)
	}
	p.WaitExit(t, "stdin closed")
	if !p.Cmd.ProcessState.Success() {
		t.Fatalf("the registry child failed: %s", p.Output.String())
	}
}

func processClaimsDir(t *testing.T) string {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("off Linux Claim claims nothing")
	}
	dir := claimsDir(t)
	if err := ownClaimDir(dir); err != nil {
		t.Fatal(err)
	}
	return dir
}

// The first process pauses after checking a stale path, but before unlink. The second either
// parks on the registry lock or (the unlocked negative control) publishes a replacement. Once
// the first continues, the second's live claim must survive. Each process reports completion
// before the test checks its claim, and stays alive until those checks finish.
func claimReplacementBarrier(t *testing.T, stage string) {
	t.Helper()
	dir := processClaimsDir(t)
	const host, other = "127.71.81.91", "127.71.81.92"
	dead := deadPid(t)
	firstHosts := other
	var env []string
	if stage == "claim-stale" {
		firstHosts = host
		env = append(env, "TESTPORT_CLAIM_SEED="+strconv.Itoa(dead))
	} else {
		writeClaim(t, filepath.Join(dir, host), dead)
	}
	if stage == "release" {
		env = append(env, "TESTPORT_CLAIM_RELEASE="+strconv.Itoa(dead))
	}
	first := startClaimProcess(t, dir, firstHosts, stage, env...)
	if got := first.event(t, stage+" "); got != stage+" "+host {
		t.Fatalf("the first process paused at %q, not %s of %s", got, stage, host)
	}
	lock, err := os.Stat(filepath.Join(dir, claimLockName))
	if err != nil {
		t.Fatal(err)
	}
	second := startClaimProcess(t, dir, host+","+other, "")
	before := second.event(t, "lock-wait ", "claimed ")
	first.resume(t)
	first.event(t, "claimed ", "released")
	claimed := before
	if strings.HasPrefix(before, "lock-wait ") {
		claimed = second.event(t, "claimed ")
	}
	secondHost := strings.TrimPrefix(claimed, "claimed ")
	raw, err := os.ReadFile(filepath.Join(dir, secondHost))
	if err != nil || strings.TrimSpace(string(raw)) != strconv.Itoa(second.Cmd.Process.Pid) {
		t.Errorf("%s deleted or replaced the second process's claim on %s: owner %q, %v", stage, secondHost, raw, err)
	}
	if !strings.HasPrefix(before, "lock-wait ") {
		t.Errorf("the second transaction published before %s released its registry lock: %s", stage, before)
	}
	after, err := os.Stat(filepath.Join(dir, claimLockName))
	if err != nil || !os.SameFile(lock, after) {
		t.Fatalf("the transaction swept or replaced its persistent lock file: %v", err)
	}
	first.finish(t)
	second.finish(t)
}

func TestClaimSweepCannotDeleteAReplacementClaim(t *testing.T) {
	t.Parallel()
	claimReplacementBarrier(t, "sweep-stale")
}

func TestClaimAllocationCannotDeleteAReplacementClaim(t *testing.T) {
	t.Parallel()
	claimReplacementBarrier(t, "claim-stale")
}

func TestReleaseCannotDeleteAReplacementClaim(t *testing.T) {
	t.Parallel()
	claimReplacementBarrier(t, "release")
}

func TestALivePausedPublisherKeepsItsClaim(t *testing.T) {
	t.Parallel()
	dir := processClaimsDir(t)
	const host, other = "127.72.82.92", "127.72.82.93"
	publisher := startClaimProcess(t, dir, host, "publish")
	publisher.event(t, "publish "+host)
	if raw, err := os.ReadFile(filepath.Join(dir, host)); err != nil || len(raw) != 0 {
		t.Fatalf("the publication barrier did not leave an empty file: %q, %v", raw, err)
	}
	second := startClaimProcess(t, dir, host+","+other, "")
	before := second.event(t, "lock-wait ", "claimed ")
	publisher.resume(t)
	publisher.event(t, "claimed "+host)
	claimed := before
	if strings.HasPrefix(before, "lock-wait ") {
		claimed = second.event(t, "claimed ")
	}
	if claimed != "claimed "+other || readClaim(t, filepath.Join(dir, host)) != strconv.Itoa(publisher.Cmd.Process.Pid) {
		t.Fatalf("a live paused publisher lost its claim: the competitor reported %s", claimed)
	}
	if !strings.HasPrefix(before, "lock-wait ") {
		t.Error("the competitor did not wait for PID publication under the registry lock")
	}
	publisher.finish(t)
	second.finish(t)
}

func TestAnInterruptedPublicationIsReclaimedAfterItsLockIsReleased(t *testing.T) {
	t.Parallel()
	dir := processClaimsDir(t)
	const host, other = "127.73.83.93", "127.73.83.94"
	publisher := startClaimProcess(t, dir, host, "publish")
	publisher.event(t, "publish "+host)
	if raw, err := os.ReadFile(filepath.Join(dir, host)); err != nil || len(raw) != 0 {
		t.Fatalf("the publisher did not stop before PID publication: %q, %v", raw, err)
	}
	if err := publisher.Cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	publisher.WaitExit(t, "killed before publication")
	if publisher.Cmd.ProcessState.Success() {
		t.Fatal("the publication child was not interrupted")
	}
	second := startClaimProcess(t, dir, host+","+other, "")
	if got := second.event(t, "claimed "); got != "claimed "+host {
		t.Fatalf("an interrupted publication remained held after process exit released its lock: %s", got)
	}
	if got := readClaim(t, filepath.Join(dir, host)); got != strconv.Itoa(second.Cmd.Process.Pid) {
		t.Fatalf("the reclaimed file names %s, not the second process", got)
	}
	second.finish(t)
}
