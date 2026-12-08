package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/sjawhar/legion/tools/bazelci/pins"
)

const (
	productionBound = 300 * time.Second
	// This classifies recorded phases of the frozen checker, not execution inputs.
	serialFileBytes = 409600
)

type fileRecord struct {
	Path   string `json:"path"`
	Bytes  int64  `json:"bytes"`
	SHA256 string `json:"sha256"`
}

type manifest struct {
	Base          string       `json:"base"`
	Head          string       `json:"head"`
	Case          string       `json:"case"`
	CheckerSHA256 string       `json:"checker_sha256"`
	Native        nativePin    `json:"native"`
	Files         []fileRecord `json:"files"`
	PlantedPath   string       `json:"planted_path,omitempty"`
	ProductionNS  int64        `json:"production_bound_ns"`
}

func freeze(base, dir, native, which string) (manifest, error) {
	m := manifest{Base: base, Case: which, ProductionNS: int64(productionBound)}
	if which != "full" && which != "planted" {
		return m, fmt.Errorf("--case must be full or planted")
	}
	if len(base) != 40 || strings.ContainsAny(base, "^~:/ \n") {
		return m, fmt.Errorf("--base must be a full immutable Git SHA")
	}
	if _, err := output("git", "merge-base", "--is-ancestor", base, "HEAD"); err != nil {
		return m, err
	}
	head, err := output("git", "rev-parse", "HEAD")
	if err != nil {
		return m, err
	}
	m.Head = strings.TrimSpace(string(head))
	dirty, err := output("git", "status", "--porcelain", "--untracked-files=no")
	if err != nil || len(dirty) != 0 {
		return m, fmt.Errorf("profile needs a clean tracked tree: %s: %v", dirty, err)
	}
	// A checker edit is a genuine member of the actual full-trigger branch.
	// This verifies this diagnostic's trigger, not a second invalidation list.
	trigger, err := output("git", "diff", "--name-only", base, "HEAD", "--", checker)
	if err != nil || strings.TrimSpace(string(trigger)) != checker {
		return m, fmt.Errorf("baseline to HEAD must really change %s: %q: %v", checker, trigger, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "trigger.txt"), trigger, 0o600); err != nil {
		return m, err
	}
	patch, err := output("git", "diff", "--binary", base, "HEAD")
	if err != nil {
		return m, err
	}
	if err := os.WriteFile(filepath.Join(dir, "source.patch"), patch, 0o600); err != nil {
		return m, err
	}
	// This is a frozen census for reconciliation. The checker receives only
	// base, independently chooses its scope, and launches its own unchanged queue.
	population, err := output("git", "ls-files", "-z", "--", ":(attr:quality-class=shell)")
	if err != nil || len(population) == 0 {
		return m, fmt.Errorf("cannot freeze a nonempty shell census: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "population.nul"), population, 0o600); err != nil {
		return m, err
	}
	for _, name := range bytes.Split(bytes.TrimSuffix(population, []byte{0}), []byte{0}) {
		path := string(name)
		info, err := os.Stat(path)
		if err != nil {
			return m, err
		}
		sum, err := digest(path)
		if err != nil {
			return m, err
		}
		m.Files = append(m.Files, fileRecord{Path: path, Bytes: info.Size(), SHA256: sum})
	}
	m.CheckerSHA256, err = digest(checker)
	if err != nil {
		return m, err
	}
	if err := readJSON(filepath.Join(native, "native.json"), &m.Native); err != nil {
		return m, err
	}
	p, err := shellPin()
	if err != nil {
		return m, err
	}
	binaryHash, err := digest(filepath.Join(native, "shellcheck"))
	if err != nil {
		return m, err
	}
	archiveHash, err := digest(filepath.Join(native, "shellcheck.tar.xz"))
	if err != nil {
		return m, err
	}
	if p.Row != m.Native.Row || p.Version != m.Native.Version || p.URL != m.Native.URL || p.ArchiveSHA256 != archiveHash || p.ArchiveSHA256 != m.Native.ArchiveSHA256 || binaryHash != m.Native.BinarySHA256 {
		return m, fmt.Errorf("installed native ShellCheck does not match this source's pin and recorded bytes")
	}
	return m, nil
}

func profile(base, dir, native, which string) (int, error) {
	if os.Getenv("GITHUB_ACTIONS") != "true" || os.Getenv("GITHUB_EVENT_NAME") != "workflow_dispatch" || !strings.HasPrefix(os.Getenv("GITHUB_REF"), "refs/heads/scratch/shell-profile-7803-") {
		return 125, fmt.Errorf("full population is allowed only on the manual scratch/shell-profile-7803-* CI route")
	}
	var err error
	dir, err = filepath.Abs(dir)
	if err != nil {
		return 125, err
	}
	native, err = filepath.Abs(native)
	if err != nil {
		return 125, err
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		return 125, err
	}
	m, err := freeze(base, dir, native, which)
	if err != nil {
		return 125, err
	}
	if err := writeJSON(filepath.Join(dir, "manifest.json"), m); err != nil {
		return 125, err
	}
	if which == "planted" {
		// The fixture follows the checker's unconditional exit, so its runtime
		// queue is unchanged while its own tracked input has a real SC1087.
		fixture, err := os.ReadFile("tools/quality/internal/plant/testdata/planted/shellcheck-error.sh.planted")
		if err != nil {
			return 125, err
		}
		for _, f := range m.Files {
			if f.Path == checker && f.Bytes < serialFileBytes {
				m.PlantedPath = f.Path
				break
			}
		}
		if m.PlantedPath == "" {
			return 125, fmt.Errorf("the tracked checker is absent or not small enough for the negative control")
		}
		original, err := os.ReadFile(m.PlantedPath)
		if err != nil {
			return 125, err
		}
		// Restoring the tracked input is attempted on every ordinary return;
		// a runner cancellation discards the entire ephemeral checkout instead.
		defer func() {
			if err := os.WriteFile(m.PlantedPath, original, 0o600); err != nil {
				fmt.Fprintln(os.Stderr, "shell-profile: restoring planted file:", err)
			}
		}()
		if err := os.WriteFile(m.PlantedPath, append(append(original[:len(original):len(original)], '\n'), fixture...), 0o600); err != nil {
			return 125, err
		}
		patch, err := output("git", "diff", "--", m.PlantedPath)
		if err != nil {
			return 125, err
		}
		if err := os.WriteFile(filepath.Join(dir, "planted.patch"), patch, 0o600); err != nil {
			return 125, err
		}
	}
	effective := m.Files
	if m.PlantedPath != "" {
		effective = slices.Clone(m.Files)
		for i, f := range effective {
			if f.Path != m.PlantedPath {
				continue
			}
			info, err := os.Stat(f.Path)
			if err != nil {
				return 125, err
			}
			sum, err := digest(f.Path)
			if err != nil {
				return 125, err
			}
			effective[i] = fileRecord{Path: f.Path, Bytes: info.Size(), SHA256: sum}
		}
	}
	if err := writeJSON(filepath.Join(dir, "effective-files.json"), effective); err != nil {
		return 125, err
	}
	if err := writeJSON(filepath.Join(dir, "manifest.json"), m); err != nil {
		return 125, err
	}
	for _, path := range []string{"/proc/cpuinfo", "/proc/meminfo", "/sys/fs/cgroup/memory.max", "/sys/fs/cgroup/memory.peak"} {
		data, err := os.ReadFile(path)
		if err != nil {
			data = []byte("unavailable: " + err.Error() + "\n")
		}
		if err := os.WriteFile(filepath.Join(dir, strings.ReplaceAll(strings.TrimPrefix(path, "/"), "/", "-")+".txt"), data, 0o600); err != nil {
			return 125, err
		}
	}
	for name, args := range map[string][]string{"nproc.txt": {"nproc"}, "cpu.txt": {"lscpu"}, "uname.txt": {"uname", "-a"}, "native-version.txt": {filepath.Join(native, "shellcheck"), "--version"}} {
		data, err := output(args...)
		if err != nil {
			return 125, err
		}
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
			return 125, err
		}
	}
	for _, path := range []string{checker, pins.CIToolsPath, ".gitattributes", ".github/scripts/BUILD.bazel", pins.ModulePath, ".github/workflows/ci-caches.yaml"} {
		data, err := os.ReadFile(path)
		if err != nil {
			return 125, err
		}
		if err := os.WriteFile(filepath.Join(dir, "source-"+strings.ReplaceAll(path, "/", "-")), data, 0o600); err != nil {
			return 125, err
		}
	}
	runtimeDir, err := os.MkdirTemp(os.Getenv("TMPDIR"), "shell-profile-runtime-*")
	if err != nil {
		return 125, err
	}
	defer os.RemoveAll(runtimeDir)
	self, err := os.Executable()
	if err != nil {
		return 125, err
	}
	if err := os.Symlink(self, filepath.Join(runtimeDir, "shellcheck")); err != nil {
		return 125, err
	}
	rows := filepath.Join(dir, "rows")
	if err := os.Mkdir(rows, 0o700); err != nil {
		return 125, err
	}
	stdout, err := os.Create(filepath.Join(dir, "checker.stdout"))
	if err != nil {
		return 125, err
	}
	defer stdout.Close()
	stderr, err := os.Create(filepath.Join(dir, "checker.stderr"))
	if err != nil {
		return 125, err
	}
	defer stderr.Close()
	cmd := exec.Command("bash", "-x", checker, base)
	cmd.Env = []string{
		"PATH=" + runtimeDir + ":/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
		"HOME=" + runtimeDir, "TMPDIR=" + runtimeDir, "LC_ALL=C",
		"SHELL_PROFILE_NATIVE=" + filepath.Join(native, "shellcheck"),
		"SHELL_PROFILE_ROWS=" + rows, "PS4=+${EPOCHREALTIME} ${LINENO}: ",
	}
	cmd.Stdout, cmd.Stderr = io.MultiWriter(os.Stdout, stdout), io.MultiWriter(os.Stderr, stderr)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	stopSamples, err := sampleMemory(filepath.Join(dir, "memory-samples.jsonl"))
	if err != nil {
		return 125, err
	}
	defer stopSamples()
	row, timedOut, err := runChecker(ctx, cmd, dir)
	return completeProfile(dir, row, timedOut, errors.Join(err, stopSamples()))
}

// Summary retention is attempted even when recording failed. A censored
// observation has diagnostic status 124; its checker status stays in its row.
func completeProfile(dir string, row processRow, timedOut bool, recordErr error) (int, error) {
	summaryErr := summarize(dir)
	if timedOut {
		return 124, errors.Join(
			fmt.Errorf("diagnostic ceiling reached; retained partial/censored rows, not a timing pass"),
			recordErr, summaryErr,
		)
	}
	status := 125
	if row.Exit != nil {
		status = *row.Exit
	}
	return status, errors.Join(recordErr, summaryErr)
}

func runChecker(ctx context.Context, cmd *exec.Cmd, dir string) (processRow, bool, error) {
	begin := time.Now()
	row := processRow{Argv: cmd.Args, StartNS: begin.UnixNano()}
	if err := writeJSON(filepath.Join(dir, "checker.start.json"), row); err != nil {
		return row, false, err
	}
	if err := cmd.Start(); err != nil {
		finishRow(&row, cmd, begin, err)
		return row, false, writeJSON(filepath.Join(dir, "checker.end.json"), row)
	}
	row.PID = cmd.Process.Pid
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	// This is an observation ceiling only. Nothing edits Bazel's 300s bound.
	ceiling := time.NewTimer(20 * time.Minute)
	defer ceiling.Stop()
	boundary := time.NewTimer(productionBound)
	defer boundary.Stop()
	timedOut := false
	var waitErr error
	waiting := true
	for waiting {
		select {
		case waitErr = <-done:
			waiting = false
		case <-boundary.C:
			if err := writeJSON(filepath.Join(dir, "production-bound-exceeded.json"), map[string]any{"observed_unix_ns": time.Now().UnixNano(), "bound_ns": int64(productionBound), "diagnostic_continues": true}); err != nil {
				fmt.Fprintln(os.Stderr, err)
			}
		case <-ceiling.C:
			timedOut, waiting = true, false
		case <-ctx.Done():
			timedOut, waiting = true, false
		}
	}
	if timedOut {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
		// Kill the whole group, not just bash, if native children remain.
		time.Sleep(5 * time.Second)
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		waitErr = <-done
	}
	finishRow(&row, cmd, begin, waitErr)
	if err := writeJSON(filepath.Join(dir, "checker.end.json"), row); err != nil {
		return row, timedOut, err
	}
	if err := writeJSON(filepath.Join(dir, "observation.json"), map[string]any{"ended_unix_ns": row.EndNS, "censored_by_diagnostic": timedOut, "production_bound_exceeded": row.ElapsedNS > int64(productionBound)}); err != nil {
		return row, timedOut, err
	}
	return row, timedOut, nil
}

// Host availability and the job cgroup are separate observations, not sums of
// child high-water marks. Unavailable cgroup files remain explicit strings.
func sampleMemory(path string) (func() error, error) {
	f, err := os.Create(path)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		var sampleErr error
		encoder := json.NewEncoder(f)
		for {
			sample := map[string]any{"unix_ns": time.Now().UnixNano()}
			for name, path := range map[string]string{"host_meminfo": "/proc/meminfo", "cgroup_current_bytes": "/sys/fs/cgroup/memory.current", "cgroup_peak_bytes": "/sys/fs/cgroup/memory.peak"} {
				value, err := os.ReadFile(path)
				if err != nil {
					sample[name] = "unavailable: " + err.Error()
				} else {
					sample[name] = strings.TrimSpace(string(value))
				}
			}
			if err := encoder.Encode(sample); err != nil {
				sampleErr = err
			}
			select {
			case <-ctx.Done():
				if err := f.Close(); sampleErr == nil {
					sampleErr = err
				}
				done <- sampleErr
				return
			case <-ticker.C:
			}
		}
	}()
	var once sync.Once
	var result error
	return func() error {
		once.Do(func() {
			cancel()
			result = <-done
		})
		return result
	}, nil
}
