package prepush

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The parity and timing runs read GitHub on a machine that has a gh, and replay what they read
// in pods that have none: this package's test binary, called as gh with QUALITY_PARITY_RECORDS
// set, answers each `gh` call from the records directory it names. With QUALITY_PARITY_RECORD_GH
// naming a real gh too, it runs that gh and records what it printed and how it exited.
const (
	recordsEnv  = "QUALITY_PARITY_RECORDS"
	recordGHEnv = "QUALITY_PARITY_RECORD_GH"
)

// recordKey names the records of one gh call: its arguments and its standard input.
func recordKey(args []string, stdin []byte) string {
	sum := sha256.Sum256([]byte(strings.Join(args, "\x00") + "\x00\x00" + string(stdin)))
	return hex.EncodeToString(sum[:16])
}

// recordedGHMain is the test binary run as gh under recordsEnv.
func recordedGHMain(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	dir := os.Getenv(recordsEnv)
	var in []byte
	if f, ok := stdin.(*os.File); !ok || !isTerminalOrNull(f) {
		in, _ = io.ReadAll(stdin)
	}
	key := filepath.Join(dir, recordKey(args, in))
	if real := os.Getenv(recordGHEnv); real != "" {
		cmd := exec.Command(real, args...)
		cmd.Stdin = bytes.NewReader(in)
		var out, errOut bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &errOut
		err := cmd.Run()
		code := 0
		if cmd.ProcessState != nil {
			code = cmd.ProcessState.ExitCode()
		} else if err != nil {
			code = 1
		}
		if werr := os.WriteFile(key+".out", out.Bytes(), 0o644); werr != nil {
			fmt.Fprintln(stderr, "record gh:", werr)
			return 1
		}
		if werr := os.WriteFile(key+".exit", []byte(fmt.Sprint(code)), 0o644); werr != nil {
			fmt.Fprintln(stderr, "record gh:", werr)
			return 1
		}
		os.WriteFile(key+".args", []byte(strings.Join(args, " ")+"\n"), 0o644)
		stdout.Write(out.Bytes())
		stderr.Write(errOut.Bytes())
		return code
	}
	out, err := os.ReadFile(key + ".out")
	exit, err2 := os.ReadFile(key + ".exit")
	if err != nil || err2 != nil {
		fmt.Fprintf(stderr, "UNKNOWN: no record of gh %s\n", strings.Join(args, " "))
		return 1
	}
	stdout.Write(out)
	var code int
	fmt.Sscan(string(exit), &code)
	return code
}

// A gh call recorded through the real gh is answered alike from its records, with no gh at all,
// and a call nobody recorded is refused as UNKNOWN.
func TestRecordedGHAnswersAsTheRecordedOne(t *testing.T) {
	real := fakeGH(t, map[string]string{"repos/acme/repo/actions/variables?per_page=100": `{"total_count":0,"variables":[]}`})
	records := t.TempDir()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	gh := filepath.Join(t.TempDir(), "gh")
	if err := os.Symlink(self, gh); err != nil {
		t.Fatal(err)
	}
	call := func(record bool, args ...string) (string, int) {
		cmd := exec.Command(gh, args...)
		cmd.Env = append(os.Environ(), recordsEnv+"="+records)
		if record {
			cmd.Env = append(cmd.Env, recordGHEnv+"="+real)
		}
		out, _ := cmd.Output()
		return string(out), cmd.ProcessState.ExitCode()
	}
	want, code := call(true, "api", "repos/acme/repo/actions/variables?per_page=100")
	if code != 0 || !strings.Contains(want, "total_count") {
		t.Fatalf("the recorded call printed %q, exit %d", want, code)
	}
	if _, code := call(true, "api", "repos/acme/repo/missing"); code != 1 {
		t.Fatalf("the recorded failing call exited %d", code)
	}
	if got, code := call(false, "api", "repos/acme/repo/actions/variables?per_page=100"); got != want || code != 0 {
		t.Fatalf("the replay printed %q, exit %d; want %q", got, code, want)
	}
	if _, code := call(false, "api", "repos/acme/repo/missing"); code != 1 {
		t.Fatalf("the replayed failing call exited %d, want 1", code)
	}
	cmd := exec.Command(gh, "api", "repos/acme/repo/never")
	cmd.Env = append(os.Environ(), recordsEnv+"="+records)
	out, _ := cmd.CombinedOutput()
	if cmd.ProcessState.ExitCode() != 1 || !strings.Contains(string(out), "UNKNOWN: no record of gh api repos/acme/repo/never") {
		t.Fatalf("an unrecorded call: %q, exit %d", out, cmd.ProcessState.ExitCode())
	}
}
