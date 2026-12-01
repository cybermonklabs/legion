package prepush

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The parity and timing runs read GitHub on a machine that has a gh, and replay what they read
// in pods that have none: this package's test binary, called as gh with QUALITY_PARITY_RECORDS
// set, answers each `gh` call from the records directory it names. With QUALITY_PARITY_RECORD_GH
// naming a real gh too, it runs that gh and records what it printed and how it exited.
const (
	recordsEnv  = "QUALITY_PARITY_RECORDS"
	recordGHEnv = "QUALITY_PARITY_RECORD_GH"
	// recordsLogEnv, when set, names a file each answered call appends its arguments to, one JSON
	// line each, in order: the reads the devbox times live for the same push.
	recordsLogEnv = "QUALITY_PARITY_RECORDS_LOG"
	// recordsMissesEnv, when set, names a file each call the records cannot answer appends its
	// arguments to: the parity driver counts each one a finding, whatever the step did with it.
	recordsMissesEnv = "QUALITY_PARITY_RECORDS_MISSES"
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
	if readsStdin(args) {
		in, _ = io.ReadAll(stdin)
	}
	key := filepath.Join(dir, recordKey(args, in))
	if path := os.Getenv(recordsLogEnv); path != "" {
		if f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0o644); err == nil {
			line, _ := json.Marshal(map[string]any{"args": args, "stdin": string(in), "at": time.Now().UTC().Format(time.RFC3339Nano)})
			f.Write(append(line, '\n'))
			f.Close()
		}
	}
	if real := os.Getenv(recordGHEnv); real != "" {
		cmd := exec.Command(real, args...)
		cmd.Stdin = bytes.NewReader(in)
		var out, errOut bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &errOut
		err := cmd.Run()
		if cmd.ProcessState == nil {
			// gh could not start: no answer to record.
			fmt.Fprintf(stderr, "record gh: %s cannot run: %v\n", real, err)
			return 1
		}
		code := cmd.ProcessState.ExitCode()
		for ext, data := range map[string][]byte{".out": out.Bytes(), ".err": errOut.Bytes(), ".exit": []byte(strconv.Itoa(code)), ".args": []byte(strings.Join(args, " ") + "\n")} {
			if werr := os.WriteFile(key+ext, data, 0o644); werr != nil {
				fmt.Fprintln(stderr, "record gh:", werr)
				return 1
			}
		}
		stdout.Write(out.Bytes())
		stderr.Write(errOut.Bytes())
		return code
	}
	out, err := os.ReadFile(key + ".out")
	errOut, err2 := os.ReadFile(key + ".err")
	exit, err3 := os.ReadFile(key + ".exit")
	code, err4 := strconv.Atoi(strings.TrimSpace(string(exit)))
	if err := errors.Join(err, err2, err3, err4); err != nil {
		if path := os.Getenv(recordsMissesEnv); path != "" {
			f, ferr := os.OpenFile(path, os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0o644)
			if ferr == nil {
				_, ferr = fmt.Fprintln(f, os.Getenv("GITHUB_JOB")+"\t"+strings.Join(args, " "))
				ferr = errors.Join(ferr, f.Close())
			}
			if ferr != nil {
				fmt.Fprintf(stderr, "record gh: the miss of gh %s could not be written to %s: %v\n", strings.Join(args, " "), path, ferr)
			}
		}
		fmt.Fprintf(stderr, "UNKNOWN: no record of gh %s (%v)\n", strings.Join(args, " "), err)
		return 1
	}
	stdout.Write(out)
	stderr.Write(errOut)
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
	// Each call a replay answers is listed, in order, in the calls log, for the devbox to time
	// the same reads live.
	callLog := filepath.Join(t.TempDir(), "calls.jsonl")
	for _, args := range [][]string{{"api", "repos/acme/repo/actions/variables?per_page=100"}, {"api", "repos/acme/repo/missing"}} {
		cmd := exec.Command(gh, args...)
		cmd.Env = append(os.Environ(), recordsEnv+"="+records, recordsLogEnv+"="+callLog)
		_ = cmd.Run()
	}
	if raw, err := os.ReadFile(callLog); err != nil || strings.Count(string(raw), "\n") != 2 || !strings.Contains(strings.SplitN(string(raw), "\n", 2)[0], "variables") {
		t.Fatalf("the calls log holds %q, %v", raw, err)
	}
	// gh's stderr is recorded and replayed: a script reads a 404 from it.
	cmd0 := exec.Command(gh, "api", "repos/acme/repo/missing")
	cmd0.Env = append(os.Environ(), recordsEnv+"="+records)
	if errOut, _ := cmd0.CombinedOutput(); !strings.Contains(string(errOut), "HTTP 404") {
		t.Errorf("the replayed failure's stderr is %q, want gh's (HTTP 404)", errOut)
	}
	// A miss is written to the misses file, whatever the step does with it: an unrecorded call,
	// and a record whose exit status is garbled.
	misses := filepath.Join(t.TempDir(), "misses")
	key := filepath.Join(records, recordKey([]string{"api", "repos/acme/repo/actions/variables?per_page=100"}, nil))
	if err := os.WriteFile(key+".exit", []byte("zero"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"api", "repos/acme/repo/actions/variables?per_page=100"}, {"api", "repos/acme/repo/unrecorded"}} {
		c := exec.Command(gh, args...)
		c.Env = append(os.Environ(), recordsEnv+"="+records, recordsMissesEnv+"="+misses, "GITHUB_JOB=lint")
		if err := c.Run(); err == nil {
			t.Errorf("gh %v replays with exit 0", args)
		}
	}
	// Each miss names the job whose step made it, so a live job's can be left out.
	if raw, err := os.ReadFile(misses); err != nil || strings.Count(string(raw), "\n") != 2 || !strings.HasPrefix(string(raw), "lint\tapi repos/acme/repo/actions/variables") {
		t.Errorf("the misses file holds %q, %v; want two misses of the job lint", raw, err)
	}
	// A misses file that cannot be written is said on stderr, so the miss is never lost unsaid.
	c0 := exec.Command(gh, "api", "repos/acme/repo/unrecorded")
	c0.Env = append(os.Environ(), recordsEnv+"="+records, recordsMissesEnv+"="+filepath.Join(t.TempDir(), "no-such-dir", "misses"))
	if out, _ := c0.CombinedOutput(); !strings.Contains(string(out), "record gh: the miss of gh api repos/acme/repo/unrecorded could not be written") {
		t.Errorf("an unwritable misses file gives %q", out)
	}
	// A real gh that cannot start fails the recording, and records nothing.
	c := exec.Command(gh, "api", "repos/acme/repo/releases/tags/v1")
	c.Env = append(os.Environ(), recordsEnv+"="+records, recordGHEnv+"="+filepath.Join(t.TempDir(), "no-gh"))
	if out, err := c.CombinedOutput(); err == nil || !strings.Contains(string(out), "record gh: ") {
		t.Errorf("a gh that cannot start records %q, %v", out, err)
	}
	if _, err := os.Stat(filepath.Join(records, recordKey([]string{"api", "repos/acme/repo/releases/tags/v1"}, nil)+".exit")); err == nil {
		t.Error("a gh that cannot start is recorded")
	}
	cmd := exec.Command(gh, "api", "repos/acme/repo/never")
	cmd.Env = append(os.Environ(), recordsEnv+"="+records)
	out, _ := cmd.CombinedOutput()
	if cmd.ProcessState.ExitCode() != 1 || !strings.Contains(string(out), "UNKNOWN: no record of gh api repos/acme/repo/never") {
		t.Fatalf("an unrecorded call: %q, exit %d", out, cmd.ProcessState.ExitCode())
	}
}
