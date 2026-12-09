//go:build citoolsproof_native || citoolsproof_workflow || citoolsproof_registry

package citoolsproof

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// procSpec is one real process a case starts: its argument vector, working directory and COMPLETE
// environment (nothing is inherited), and the bound after which its whole session is killed.
type procSpec struct {
	Args    []string
	Dir     string
	Env     []string
	Timeout time.Duration
}

// procResult is what the process did. Status is the exit status, or -1 when a signal ended it
// (Signal then names it). Stdout and Stderr are the bytes each stream carried, kept even when the
// process outlived its bound, so a timed-out case still shows what it wrote.
type procResult struct {
	Status   int
	Signal   syscall.Signal
	Stdout   []byte
	Stderr   []byte
	TimedOut bool
}

// procRun starts the process in a session of its own and waits for it. The status is read from
// the process, never from a pipeline, and every process of the session is killed after the leader
// ends or the bound passes, so mise, tee, a helper curl or a process group a child starts of its
// own, as the models command starts its installer in, cannot outlive the case.
func procRun(t testing.TB, spec procSpec) procResult {
	t.Helper()
	if len(spec.Args) == 0 {
		t.Fatal("procRun: no command")
	}
	if spec.Timeout <= 0 {
		t.Fatalf("procRun %s: a case names its own bound", spec.Args[0])
	}
	out := filepath.Join(t.TempDir(), "stdout")
	errs := filepath.Join(t.TempDir(), "stderr")
	stdout, err := os.Create(out)
	if err != nil {
		t.Fatal(err)
	}
	defer stdout.Close()
	stderr, err := os.Create(errs)
	if err != nil {
		t.Fatal(err)
	}
	defer stderr.Close()
	cmd := exec.Command(spec.Args[0], spec.Args[1:]...)
	cmd.Dir = spec.Dir
	// A non-nil Env, even an empty one, is the child's whole environment: os/exec gives a nil Env
	// this process's environment instead.
	cmd.Env = append([]string{}, spec.Env...)
	cmd.Stdout, cmd.Stderr = stdout, stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start %s: %v", spec.Args[0], err)
	}
	session := cmd.Process.Pid
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	timer := time.NewTimer(spec.Timeout)
	defer timer.Stop()
	var result procResult
	var waited error
	select {
	case waited = <-done:
	case <-timer.C:
		result.TimedOut = true
		procKillSession(t, session)
		waited = <-done
	}
	procKillSession(t, session)
	if waited != nil {
		exit, ok := waited.(*exec.ExitError)
		if !ok {
			t.Fatalf("wait %s: %v", spec.Args[0], waited)
		}
		if status, ok := exit.Sys().(syscall.WaitStatus); ok && status.Signaled() {
			result.Status, result.Signal = -1, status.Signal()
		} else {
			result.Status = exit.ExitCode()
		}
	}
	if result.Stdout, err = os.ReadFile(out); err != nil {
		t.Fatal(err)
	}
	if result.Stderr, err = os.ReadFile(errs); err != nil {
		t.Fatal(err)
	}
	return result
}

// procProcess is one live process as /proc shows it.
type procProcess struct {
	pid, ppid int
	comm      string
}

// procSessionMembers lists the live processes of a session. A zombie is left out: it holds no
// descriptor and goes once its parent reaps it.
func procSessionMembers(t testing.TB, session int) []procProcess {
	t.Helper()
	entries, err := os.ReadDir("/proc")
	if err != nil {
		t.Fatal(err)
	}
	var members []procProcess
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		stat, err := os.ReadFile(filepath.Join("/proc", entry.Name(), "stat"))
		left, right := bytes.IndexByte(stat, '('), bytes.LastIndexByte(stat, ')')
		if err != nil || left < 0 || right < left {
			continue
		}
		// After the command name come the state, the parent, the process group and the session.
		fields := strings.Fields(string(stat[right+1:]))
		if len(fields) < 4 || fields[0] == "Z" || fields[3] != strconv.Itoa(session) {
			continue
		}
		ppid, _ := strconv.Atoi(fields[1])
		members = append(members, procProcess{pid: pid, ppid: ppid, comm: string(stat[left+1 : right])})
	}
	return members
}

// procKillSession sends SIGKILL to every live process of the session until none is left.
func procKillSession(t testing.TB, session int) {
	t.Helper()
	for range 100 {
		processes := procSessionMembers(t, session)
		if len(processes) == 0 {
			return
		}
		for _, process := range processes {
			_ = syscall.Kill(process.pid, syscall.SIGKILL)
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Errorf("processes of session %d survived SIGKILL", session)
}

// procWrite writes a case's file at path, making its directory. A case writes its files before
// it starts the processes that read them, and this package's tests run one at a time.
func procWrite(t testing.TB, path string, data []byte, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, mode); err != nil {
		t.Fatal(err)
	}
}

// procCredentialForms is every spelling of the given credentials a captured stream could carry
// after common transforms: raw, standard and URL-safe base64 with and without padding, URL
// quoting and lower- or upper-case hex. The canary scans and the redaction use the same set.
func procCredentialForms(credentials ...string) [][]byte {
	seen := map[string]bool{}
	var forms [][]byte
	add := func(form []byte) {
		if len(form) > 0 && !seen[string(form)] {
			seen[string(form)] = true
			forms = append(forms, form)
		}
	}
	for _, credential := range credentials {
		raw := []byte(credential)
		add(raw)
		add([]byte(base64.StdEncoding.EncodeToString(raw)))
		add([]byte(base64.URLEncoding.EncodeToString(raw)))
		add([]byte(base64.RawStdEncoding.EncodeToString(raw)))
		add([]byte(base64.RawURLEncoding.EncodeToString(raw)))
		add([]byte(url.QueryEscape(credential)))
		add([]byte(url.PathEscape(credential)))
		add([]byte(hex.EncodeToString(raw)))
		add([]byte(strings.ToUpper(hex.EncodeToString(raw))))
	}
	sort.Slice(forms, func(i, j int) bool { return len(forms[i]) > len(forms[j]) })
	return forms
}

// procRedact replaces every credential form in data, longest first, so a longer spelling is not
// cut by a shorter one it contains.
func procRedact(data []byte, credentials ...string) []byte {
	for _, form := range procCredentialForms(credentials...) {
		data = bytes.ReplaceAll(data, form, []byte("<fixture-bearer>"))
	}
	return data
}

// procHolds reports which credential forms data carries; a canary scan wants none.
func procHolds(data []byte, credentials ...string) []string {
	var held []string
	for _, form := range procCredentialForms(credentials...) {
		if bytes.Contains(data, form) {
			held = append(held, string(form))
		}
	}
	return held
}

// procCanaryEvidence scans an artifact before redaction, keeps its sanitized bytes, and reports
// only the artifact name and spelling count so later artifacts can still be checked.
func procCanaryEvidence(t testing.TB, name string, data []byte, credentials ...string) {
	t.Helper()
	spellings := len(procHolds(data, credentials...))
	procEvidence(t, name, procRedact(data, credentials...))
	if spellings != 0 {
		t.Errorf("%s holds %d credential canary spellings", name, spellings)
	}
}

var procUnsafeName = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// procEvidenceEnabled reports whether the run asks for evidence under CI_TOOLS_TEST_EVIDENCE_DIR.
func procEvidenceEnabled() bool { return os.Getenv("CI_TOOLS_TEST_EVIDENCE_DIR") != "" }

// procEvidence keeps raw sanitized bytes of a case under CI_TOOLS_TEST_EVIDENCE_DIR/<test>/<name>
// when the run asks for evidence, and does nothing otherwise. It is the one place evidence leaves
// a test; callers redact credentials first.
func procEvidence(t testing.TB, name string, data []byte) {
	t.Helper()
	dir := os.Getenv("CI_TOOLS_TEST_EVIDENCE_DIR")
	if dir == "" {
		return
	}
	dir = filepath.Join(dir, procUnsafeName.ReplaceAllString(t.Name(), "_"))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("evidence directory: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, procUnsafeName.ReplaceAllString(name, "_")), data, 0o644); err != nil {
		t.Fatalf("evidence file: %v", err)
	}
}
