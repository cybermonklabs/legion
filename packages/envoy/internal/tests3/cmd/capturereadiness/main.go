// Command capturereadiness backs bazel/seaweedfs/capture-readiness.sh. The script supplies the
// checkout and caller's directory before its three public flags, preserving relative flag paths
// across go -C.
//
// This captures a parser fixture, not a deciding CI pilot measurement. Only the real launcher and
// readiness producer write timing values. Their original files survive failure; provenance records
// working-copy source hashes and the archive pin, not a clean commit or verified archive bytes.
package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/internal/testport"
)

// usage is the script's usage line: the helper's two leading operands are the script's to give.
const usage = "usage: bash bazel/seaweedfs/capture-readiness.sh --weed <verified-pinned-weed> --ready <built-seaweedready> --out <empty-owned-directory>"

// errUsage is the error of a command line that does not follow usage.
var errUsage = errors.New(usage)

// readinessBound is the service's health_check_timeout (bazel/seaweedfs/BUILD.bazel), which here
// bounds the launcher's preparation too.
const readinessBound = 120 * time.Second

// recheckPause is the pause after a readiness check that failed, before the next one.
const recheckPause = 50 * time.Millisecond

// stopBound bounds the wait for a process this capture killed to exit, as tests3's stopDeadline
// bounds startServer's.
const stopBound = 10 * time.Second

// socketPathLimit is the size of a Unix socket address's path (sun_path), its closing NUL among
// it: the longer of the launcher's socket paths, the filer's, must be shorter.
const socketPathLimit = 108

// archiveRepository is the repository of MODULE.bazel that holds weed's release archive for this
// platform, the one //bazel/seaweedfs:weed selects by CPU on Linux.
const archiveRepository = "seaweedfs_" + runtime.GOOS + "_" + runtime.GOARCH

// archiveDeclaration is archiveRepository's http_archive in MODULE.bazel; its group is the body
// after the name.
var archiveDeclaration = regexp.MustCompile(`(?s)http_archive\(\s*name = "` + archiveRepository + `",(.*?)\n\)`)

// archiveSHA256 and archiveURL are the pinned checksum and the one URL of such a body.
var (
	archiveSHA256 = regexp.MustCompile(`sha256 = "([a-f0-9]{64})"`)
	archiveURL    = regexp.MustCompile(`urls = \["([^"]+)"\]`)
)

// portArgument is one port argument of //bazel/seaweedfs:server in bazel/seaweedfs/BUILD.bazel:
// its weed flag and the name of the port svcinit assigns it.
var portArgument = regexp.MustCompile(`"(-[^"=]+)=\$\$\{@@//bazel/seaweedfs:server\.([a-z0-9_]+)\}"`)

// sources are the checkout's files that decide what a capture records, each copied under source/
// and hashed: the archive pin, the service and its launcher, the readiness check and the timing it
// writes, the reservation and tests3's own server, and this capture's script and helper.
var sources = []string{
	"MODULE.bazel",
	"bazel/go/services.bzl",
	"bazel/seaweedfs/BUILD.bazel",
	"bazel/seaweedfs/capture-readiness.sh",
	"bazel/seaweedfs/weed_server.sh",
	"packages/envoy/internal/testport/reserve.go",
	"packages/envoy/internal/tests3/cmd/capturereadiness/main.go",
	"packages/envoy/internal/tests3/seaweedfs.go",
	"packages/envoy/testservicetiming/testservicetiming.go",
	"tools/testservices/seaweedready/main.go",
}

// environment is what the capture sets, over the caller's environment, for the launcher and the
// readiness check, as provenance.json records it: the capture's path variables, never a path.
const environment = `RUNFILES_DIR="$(dirname "$WEED")" WEED="$(basename "$WEED")" ` +
	`LOG="$CAPTURE/weed.log" SOCKETS="$CAPTURE/s" TEST_TMPDIR="$CAPTURE/tmp" ` +
	`TEST_UNDECLARED_OUTPUTS_DIR="$CAPTURE/out" `

// provenance is provenance.json: what the capture ran, from which sources and executables, and its
// result. The fields from Ports on are set as the start gets that far.
type provenance struct {
	Purpose                  string            `json:"purpose"`
	CapturedAtUTC            string            `json:"captured_at_utc"`
	Host                     host              `json:"host"`
	CaptureCommand           string            `json:"capture_command"`
	Variables                map[string]string `json:"variables"`
	SourceSHA256             map[string]string `json:"source_sha256"`
	BinarySHA256             map[string]string `json:"binary_sha256"`
	SourceArchivePin         archivePin        `json:"source_archive_pin"`
	ReadinessAttempts        []*attempt        `json:"readiness_attempts"`
	Result                   string            `json:"result"`
	Ports                    map[string]int    `json:"ports,omitempty"`
	ProducerWorkingDirectory string            `json:"producer_working_directory,omitempty"`
	LauncherCommand          string            `json:"launcher_command,omitempty"`
	ReadinessCommand         string            `json:"readiness_command,omitempty"`
	LauncherPID              int               `json:"launcher_pid,omitempty"`
	ServerExitCode           *int              `json:"server_exit_code,omitempty"`
	CleanupError             string            `json:"cleanup_error,omitempty"`
}

// attempt is one run of the readiness check: its pid, and its exit code, null while it runs.
type attempt struct {
	PID      int  `json:"pid"`
	ExitCode *int `json:"exit_code"`
}

// archivePin is MODULE.bazel's pin of weed's release archive, read from the source; Verification
// says it is no check of the archive's bytes.
type archivePin struct {
	Source       string `json:"source"`
	SHA256       string `json:"sha256"`
	URL          string `json:"url"`
	Verification string `json:"verification"`
}

// host is the platform the capture ran on, as Go names it.
type host struct {
	System  string `json:"system"`
	Machine string `json:"machine"`
}

// portArg is one match of portArgument.
type portArg struct{ flag, name string }

// interrupted is the error of a capture that SIGINT or SIGTERM ended; the helper then exits 128
// plus the signal's number, as a shell reports a child that signal ended.
type interrupted struct{ signal syscall.Signal }

func (i interrupted) Error() string { return "interrupted by " + i.signal.String() }

func main() {
	err := capture(os.Args[1:])
	if err == nil {
		fmt.Println("Captured real launcher handoff, readiness output and source provenance under --out")
		return
	}
	fmt.Fprintln(os.Stderr, "capture-readiness:", err)
	var signalled interrupted
	switch {
	case errors.As(err, &signalled):
		os.Exit(128 + int(signalled.signal))
	case errors.Is(err, errUsage):
		os.Exit(2)
	}
	os.Exit(1)
}

// capture checks its command line, makes the capture directory's layout, copies and hashes the
// sources, reads the archive pin and the port arguments from them, hashes both executables, and
// then runs one start (measure), writing provenance.json whatever its result.
func capture(args []string) error {
	if len(args) < 2 {
		return errUsage
	}
	root, caller := args[0], args[1]
	flags := flag.NewFlagSet("capture-readiness.sh", flag.ExitOnError)
	flags.Usage = func() { fmt.Fprintln(os.Stderr, usage) }
	weedFlag := flags.String("weed", "", "weed, independently verified against MODULE.bazel's pinned release archive")
	readyFlag := flags.String("ready", "", "the built seaweedready")
	outFlag := flags.String("out", "", "a short, empty directory this capture owns")
	_ = flags.Parse(args[2:]) // ExitOnError: a command line it cannot parse exits 2, with usage.
	if *weedFlag == "" || *readyFlag == "" || *outFlag == "" || flags.NArg() != 0 {
		return errUsage
	}
	// A relative flag value names a path in the caller's directory, not in packages/envoy, where go
	// run runs this helper.
	local := func(name string) string {
		if filepath.IsAbs(name) {
			return filepath.Clean(name)
		}
		return filepath.Join(caller, name)
	}
	weed, ready, out := local(*weedFlag), local(*readyFlag), local(*outFlag)
	for _, binary := range []string{weed, ready} {
		if info, err := os.Stat(binary); err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
			return fmt.Errorf("not an executable file: %s", binary)
		}
	}
	switch entries, err := os.ReadDir(out); {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return err
	case len(entries) != 0:
		return errors.New("--out must name an empty directory owned by this capture")
	}
	if len(filepath.Join(out, "s", "seaweedfs-filer.sock")) >= socketPathLimit {
		return errors.New("--out is too long for the launcher's Unix socket names; use a short owned directory")
	}
	if err := os.Mkdir(out, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	for _, dir := range []string{"tmp", "out", "s", "source"} {
		if err := os.Mkdir(filepath.Join(out, dir), 0o755); err != nil {
			return err
		}
	}

	var module, service []byte
	sourceSHA256 := make(map[string]string, len(sources))
	for _, name := range sources {
		text, err := os.ReadFile(filepath.Join(root, name))
		if err != nil {
			return err
		}
		copied := filepath.Join(out, "source", name)
		if err := os.MkdirAll(filepath.Dir(copied), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(copied, text, 0o644); err != nil {
			return err
		}
		sum := sha256.Sum256(text)
		sourceSHA256[name] = hex.EncodeToString(sum[:])
		switch name {
		case "MODULE.bazel":
			module = text
		case "bazel/seaweedfs/BUILD.bazel":
			service = text
		}
	}
	declaration := archiveDeclaration.FindSubmatch(module)
	if declaration == nil {
		return fmt.Errorf("MODULE.bazel pins no %s archive", archiveRepository)
	}
	sum, url := archiveSHA256.FindSubmatch(declaration[1]), archiveURL.FindSubmatch(declaration[1])
	if sum == nil || url == nil {
		return fmt.Errorf("MODULE.bazel's %s names no sha256 or no single URL", archiveRepository)
	}
	// The service's own port arguments, in their declared order. The launcher gives weed every
	// other flag, the data directory, the loopback address and the short sockets among them.
	var declared []portArg
	for _, match := range portArgument.FindAllSubmatch(service, -1) {
		declared = append(declared, portArg{flag: string(match[1]), name: string(match[2])})
	}
	if !slices.ContainsFunc(declared, func(arg portArg) bool { return arg.name == "s3" }) {
		return errors.New("the service declaration has no S3 port arguments")
	}
	weedSHA256, err := fileSHA256(weed)
	if err != nil {
		return err
	}
	readySHA256, err := fileSHA256(ready)
	if err != nil {
		return err
	}

	record := &provenance{
		Purpose:        "parser fixture only; never a deciding CI pilot measurement",
		CapturedAtUTC:  time.Now().UTC().Format(time.RFC3339Nano),
		Host:           host{System: runtime.GOOS, Machine: runtime.GOARCH},
		CaptureCommand: `bash "$WORKSPACE/bazel/seaweedfs/capture-readiness.sh" --weed "$WEED" --ready "$READY" --out "$CAPTURE"`,
		Variables: map[string]string{
			"WORKSPACE": "<source checkout>",
			"WEED":      "<weed independently verified against the pinned archive>",
			"READY":     "<built seaweedready executable>",
			"CAPTURE":   "<empty owned capture directory>",
		},
		SourceSHA256: sourceSHA256,
		BinarySHA256: map[string]string{"WEED": weedSHA256, "READY": readySHA256},
		SourceArchivePin: archivePin{
			Source:       "MODULE.bazel:" + archiveRepository,
			SHA256:       string(sum[1]),
			URL:          string(url[1]),
			Verification: "source pin only; retain the caller's independent archive hash and weed-member verification beside this capture",
		},
		ReadinessAttempts: []*attempt{},
		Result:            "failed",
	}
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(signals)
	err = measure(record, root, weed, ready, out, declared, signals)
	if writeErr := writeProvenance(filepath.Join(out, "provenance.json"), record); writeErr != nil {
		err = errors.Join(err, writeErr)
	}
	return err
}

// measure reserves the ports, starts the launcher on them, runs the readiness check until it
// passes, and checks what the launcher and the producer wrote, recording each step in record. It
// kills and waits for the processes it started before it returns, and closes the reservations
// only after that.
func measure(record *provenance, root, weed, ready, out string, declared []portArg, signals <-chan os.Signal) (err error) {
	ports := make(map[string]int, len(declared))
	flags := make([]string, 0, len(declared))
	for _, arg := range declared {
		fd, port, reserveErr := testport.Reserve(&syscall.SockaddrInet4{Addr: [4]byte{127, 0, 0, 1}})
		if reserveErr != nil {
			return reserveErr
		}
		// Deferred before the cleanup below, so run after it: weed binds each port beside its
		// reservation, which holds the port until the server has exited.
		defer func() { _ = syscall.Close(fd) }()
		ports[arg.name] = port
		flags = append(flags, arg.flag+"="+strconv.Itoa(port))
	}
	record.Ports = ports

	env := append(os.Environ(),
		"RUNFILES_DIR="+filepath.Dir(weed), "WEED="+filepath.Base(weed),
		"LOG="+filepath.Join(out, "weed.log"), "SOCKETS="+filepath.Join(out, "s"),
		"TEST_TMPDIR="+filepath.Join(out, "tmp"), "TEST_UNDECLARED_OUTPUTS_DIR="+filepath.Join(out, "out"))
	record.ProducerWorkingDirectory = "$CAPTURE"
	record.LauncherCommand = environment + `bash "$WORKSPACE/bazel/seaweedfs/weed_server.sh" ` + strings.Join(flags, " ")
	record.ReadinessCommand = environment + `"$READY" ` + strconv.Itoa(ports["s3"])
	launcherLog, err := os.Create(filepath.Join(out, "launcher.log"))
	if err != nil {
		return err
	}
	defer func() { _ = launcherLog.Close() }()
	readinessLog, err := os.Create(filepath.Join(out, "readiness.log"))
	if err != nil {
		return err
	}
	defer func() { _ = readinessLog.Close() }()

	deadline := time.Now().Add(readinessBound)
	serverArgs := append([]string{filepath.Join(root, "bazel", "seaweedfs", "weed_server.sh")}, flags...)
	server := exec.Command("bash", serverArgs...)
	server.Dir, server.Env, server.Stdout, server.Stderr = out, env, launcherLog, launcherLog
	if err := server.Start(); err != nil {
		return err
	}
	record.LauncherPID = server.Process.Pid
	serverDone := waitFor(server)
	var probe *exec.Cmd
	var probeDone <-chan struct{}
	// Only the processes this capture started are killed and waited for, each through the handle
	// its own start returned: no process group, no name and no pidfile.
	defer func() {
		if probe != nil {
			if stopErr := stop(probe, probeDone); stopErr != nil {
				record.CleanupError, err = stopErr.Error(), errors.Join(err, stopErr)
			} else {
				code := exitCode(probe.ProcessState)
				record.ReadinessAttempts[len(record.ReadinessAttempts)-1].ExitCode = &code
			}
		}
		if stopErr := stop(server, serverDone); stopErr != nil {
			record.CleanupError, err = stopErr.Error(), errors.Join(err, stopErr)
		} else {
			code := exitCode(server.ProcessState)
			record.ServerExitCode = &code
		}
		if record.CleanupError != "" {
			record.Result = "failed"
		}
	}()

	for {
		select {
		case <-serverDone:
			return fmt.Errorf("launcher/server exited %d before readiness; see weed.log and launcher.log", exitCode(server.ProcessState))
		default:
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return fmt.Errorf("readiness did not pass within the service's %.0f s bound; see readiness.log", readinessBound.Seconds())
		}
		check := exec.Command(ready, strconv.Itoa(ports["s3"]))
		check.Dir, check.Env, check.Stdout, check.Stderr = out, env, readinessLog, readinessLog
		if err := check.Start(); err != nil {
			return err
		}
		probe, probeDone = check, waitFor(check)
		current := &attempt{PID: check.Process.Pid}
		record.ReadinessAttempts = append(record.ReadinessAttempts, current)
		select {
		case <-probeDone:
		case <-time.After(remaining):
			return fmt.Errorf("readiness did not pass within the service's %.0f s bound; see readiness.log", readinessBound.Seconds())
		case got := <-signals:
			return interrupted{got.(syscall.Signal)}
		}
		code := exitCode(check.ProcessState)
		current.ExitCode = &code
		if code == 0 {
			break
		}
		if _, err := os.Stat(filepath.Join(out, "tmp", "seaweedfs.timing-error")); err == nil {
			return errors.New("the real readiness producer could not record timing; see its timing-error marker")
		}
		select {
		case <-time.After(min(recheckPause, max(0, time.Until(deadline)))):
		case got := <-signals:
			return interrupted{got.(syscall.Signal)}
		}
	}

	if err := retained(out, server.Process.Pid); err != nil {
		return err
	}
	select {
	case <-serverDone:
		return errors.New("the server exited before its successful capture was retained")
	case got := <-signals:
		return interrupted{got.(syscall.Signal)}
	default:
	}
	record.Result = "passed"
	return nil
}

// retained checks that the launcher's handoff and the producer's pair, as they wrote them, name the
// server pid this capture started, the pair once and in order: a partial capture, or one of
// another start, is no fixture. It reads them and changes nothing.
func retained(out string, pid int) error {
	handoff, err := os.ReadFile(filepath.Join(out, "tmp", "seaweedfs.started"))
	if err != nil {
		return err
	}
	var fields []int64
	for _, field := range strings.Fields(string(handoff)) {
		value, err := strconv.ParseInt(field, 10, 64)
		if err != nil {
			return fmt.Errorf("the launcher's handoff: %w", err)
		}
		fields = append(fields, value)
	}
	if len(fields) != 3 || fields[0] != int64(pid) || fields[2] < fields[1] {
		return errors.New("the launcher's PID/preparation/exec handoff does not match the started process")
	}
	timing, err := os.ReadFile(filepath.Join(out, "out", "services-start.jsonl"))
	if err != nil {
		return err
	}
	var parts []string
	for line := range bytes.Lines(timing) {
		var part struct {
			Service string `json:"service"`
			Part    string `json:"part"`
			PID     int    `json:"pid"`
		}
		if err := json.Unmarshal(line, &part); err != nil {
			return fmt.Errorf("services-start.jsonl: %w", err)
		}
		if part.Service != "seaweedfs" || part.PID != pid {
			return errors.New("the producer did not record exactly one pair for the actual launcher/server PID")
		}
		parts = append(parts, part.Part)
	}
	if len(parts) != 2 {
		return errors.New("the producer did not record exactly one pair for the actual launcher/server PID")
	}
	if !slices.Equal(parts, []string{"process-start", "process-ready"}) {
		return errors.New("the producer's pair has unexpected parts")
	}
	return nil
}

// waitFor waits for cmd, which has started, and answers a channel closed once cmd has exited; its
// ProcessState is set from then.
func waitFor(cmd *exec.Cmd) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(done)
	}()
	return done
}

// stop kills cmd, which this capture started, unless done shows it has exited, and waits for done
// within stopBound.
func stop(cmd *exec.Cmd, done <-chan struct{}) error {
	select {
	case <-done:
		return nil
	default:
	}
	if err := cmd.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
		return fmt.Errorf("kill pid %d: %w", cmd.Process.Pid, err)
	}
	select {
	case <-done:
		return nil
	case <-time.After(stopBound):
		return fmt.Errorf("pid %d had not exited %s after it was killed", cmd.Process.Pid, stopBound)
	}
}

// exitCode is state's exit status, or the negated number of the signal that ended the process.
func exitCode(state *os.ProcessState) int {
	if status, ok := state.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		return -int(status.Signal())
	}
	return state.ExitCode()
}

// fileSHA256 is the SHA-256 of the file at path, read as a stream rather than whole.
func fileSHA256(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = file.Close() }()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

// writeProvenance writes record to path as indented JSON, with <, > and & as they are.
func writeProvenance(path string, record *provenance) error {
	var text bytes.Buffer
	encoder := json.NewEncoder(&text)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(record); err != nil {
		return err
	}
	return os.WriteFile(path, text.Bytes(), 0o644)
}
