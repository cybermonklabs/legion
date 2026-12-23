package main

import (
	"bufio"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"os/signal"
	"path"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

//go:embed vm/sample.sh
var vmSampleScript string

const vmSampleSilence = 30 * time.Second

const vmSampleStderr = 400

const vmCgroupRoot = "/sys/fs/cgroup"

type vmRole struct {
	name string
	dir  string
}

type vmTarget struct {
	ssh         string
	host        string
	machineRole string
	roles       []vmRole
}

const vmMachineRolePrefix = "vm-"

func parseVMTarget(spec string) (*vmTarget, error) {
	target, roles, ok := strings.Cut(spec, ":")
	if !ok {
		return nil, errors.New("argument names no role: write <user@host:role[=cgroup dir][,role...]>")
	}
	if strings.TrimSpace(target) == "" {
		return nil, errors.New("argument names no ssh target")
	}
	host := target
	if _, after, found := strings.Cut(target, "@"); found {
		host = after
	}
	if host == "" {
		return nil, errors.New("argument names no host after its user")
	}
	t := &vmTarget{ssh: target, host: host, machineRole: vmMachineRolePrefix + host}
	for _, field := range strings.Split(roles, ",") {
		name, dir, hasDir := strings.Cut(field, "=")
		name = strings.TrimSpace(name)
		if name == "" {
			return nil, errors.New("argument has an empty role")
		}
		if !hasDir {
			dir = path.Join(vmCgroupRoot, name)
		}
		if dir = strings.TrimSpace(dir); dir == "" {
			return nil, errors.New("a role has an empty cgroup directory")
		}
		if name == t.machineRole {
			return nil, errors.New("a role uses the reserved name of the machine's own series")
		}
		for _, r := range t.roles {
			if r.name == name {
				return nil, errors.New("argument names the same role twice")
			}
		}
		t.roles = append(t.roles, vmRole{name: name, dir: dir})
	}
	return t, nil
}

type vmSeries struct {
	role      string
	container string
}

func (t *vmTarget) series() []vmSeries {
	out := make([]vmSeries, 0, len(t.roles)+1)
	for _, r := range t.roles {
		out = append(out, vmSeries{role: r.name, container: path.Base(r.dir)})
	}
	return append(out, vmSeries{role: t.machineRole, container: "vm"})
}

func (t *vmTarget) knows(role string) bool {
	if role == t.machineRole {
		return true
	}
	for _, r := range t.roles {
		if r.name == role {
			return true
		}
	}
	return false
}

func (t *vmTarget) scriptArgs(interval time.Duration) []string {
	args := []string{"-i", strconv.FormatFloat(interval.Seconds(), 'f', -1, 64), "-m", t.machineRole}
	for _, r := range t.roles {
		args = append(args, r.name+"="+r.dir)
	}
	return args
}

type vmTargets []*vmTarget

func (ts *vmTargets) String() string {
	out := make([]string, 0, len(*ts))
	for _, t := range *ts {
		out = append(out, t.ssh)
	}
	return strings.Join(out, " ")
}

func (ts *vmTargets) Set(value string) error {
	t, err := parseVMTarget(value)
	if err != nil {
		return err
	}
	for _, prev := range *ts {
		if prev.machineRole == t.machineRole {
			// Report an ordinary hostname, not a malformed target (which could
			// include user info, a query or other parts of a pasted URL).
			if !strings.ContainsFunc(t.host, func(r rune) bool {
				return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '.' && r != '-' && r != '_'
			}) {
				return fmt.Errorf("argument names host %s twice", t.host)
			}
			return errors.New("argument names the same host twice")
		}
		for _, r := range t.roles {
			if prev.knows(r.name) {
				return errors.New("another VM already samples this role: a role is one series in cgroup.json")
			}
		}
	}
	*ts = append(*ts, t)
	return nil
}

type vmSampler struct {
	ssh      []string
	interval time.Duration
	now      func() time.Time
	lg       *log.Logger

	mu      sync.Mutex
	out     io.Writer
	written int
	failed  int
}

func (s *vmSampler) write(sample cgroupSample) {
	b, err := json.Marshal(sample)
	if err != nil {
		s.lg.Printf("marshal the %s sample: %v", sample.Role, err)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.out.Write(append(b, '\n')); err != nil {
		s.lg.Printf("write the %s sample: %v", sample.Role, err)
		return
	}
	s.written++
	if !sample.good() {
		s.failed++
	}
}

func vmErrorSample(at time.Time, role, pod, container, msg string) cgroupSample {
	return cgroupSample{At: at, Role: role, Pod: pod, Container: container, Error: vmOneLine(msg)}
}

func vmOneLine(msg string) string {
	msg = strings.Join(strings.Fields(msg), " ")
	if len(msg) > vmSampleStderr {
		msg = "…" + msg[len(msg)-vmSampleStderr:]
	}
	return msg
}

type vmReading struct {
	role      string
	container string
	usage     *int64
	throttled *int64
	cpuMax    string
	memory    *int64
	inactive  *int64
	memoryMax string
	errs      []string
}

func (rd *vmReading) sample(at time.Time, pod string) cgroupSample {
	s := cgroupSample{At: at, Role: rd.role, Pod: pod, Container: rd.container}
	if len(rd.errs) == 0 && rd.usage != nil && rd.throttled != nil && rd.memory != nil && rd.inactive != nil && vmCPUMaxOK(rd.cpuMax) {
		s.UsageUsec, s.ThrottledUsec, s.CPUMax, s.MemoryCurrent, s.InactiveFile = rd.usage, rd.throttled, rd.cpuMax, rd.memory, rd.inactive
		s.MemoryMax = rd.memoryMax
		return s
	}
	why := strings.Join(rd.errs, "; ")
	if why == "" {
		why = fmt.Sprintf("usage_usec=%s throttled_usec=%s cpu_max=%q memory_current=%s inactive_file=%s",
			vmNumber(rd.usage), vmNumber(rd.throttled), rd.cpuMax, vmNumber(rd.memory), vmNumber(rd.inactive))
	}
	s.Error = vmOneLine("incomplete read: " + why)
	return s
}

func vmNumber(p *int64) string {
	if p == nil {
		return "missing"
	}
	return strconv.FormatInt(*p, 10)
}

func vmCPUMaxOK(text string) bool {
	quota, period, ok := strings.Cut(text, " ")
	if !ok || (quota != "max" && !vmWholeNumber(quota)) {
		return false
	}
	return vmWholeNumber(period)
}

func vmWholeNumber(s string) bool {
	if s == "" {
		return false
	}
	return strings.IndexFunc(s, func(r rune) bool { return r < '0' || r > '9' }) < 0
}

func parseVMReadings(r io.Reader, t *vmTarget, now func() time.Time, emit func(cgroupSample)) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	var rd vmReading
	number := func(key, value string) *int64 {
		n, err := strconv.ParseInt(value, 10, 64)
		if err != nil {
			rd.errs = append(rd.errs, fmt.Sprintf("%s is not a number: %q", key, value))
			return nil
		}
		return &n
	}
	for sc.Scan() {
		key, value, _ := strings.Cut(strings.TrimSpace(sc.Text()), " ")
		switch key {
		case "":
		case "role":
			rd.role = value
		case "container":
			rd.container = value
		case "usage_usec":
			rd.usage = number(key, value)
		case "throttled_usec":
			rd.throttled = number(key, value)
		case "cpu_max":
			rd.cpuMax = value
		case "memory_current":
			rd.memory = number(key, value)
		case "inactive_file":
			rd.inactive = number(key, value)
		case "memory_max":
			if value == "max" || vmWholeNumber(value) {
				rd.memoryMax = value
			} else {
				rd.errs = append(rd.errs, fmt.Sprintf("memory_max is neither a number of bytes nor max: %q", value))
			}
		case "error":
			rd.errs = append(rd.errs, value)
		case "end":
			switch {
			case rd.role == "":
				return fmt.Errorf("a reading of %s names no role", t.ssh)
			case !t.knows(rd.role):
				return fmt.Errorf("a reading of %s names the role %s, which it was not asked to sample", t.ssh, rd.role)
			}
			emit(rd.sample(now(), t.host))
			rd = vmReading{}
		default:
			rd.errs = append(rd.errs, fmt.Sprintf("the VM printed %q", vmOneLine(sc.Text())))
		}
	}
	return sc.Err()
}

func (s *vmSampler) stream(ctx context.Context, t *vmTarget) error {
	args := append(append([]string{}, s.ssh[1:]...), t.ssh, "sh", "-s", "--")
	cmd := exec.CommandContext(ctx, s.ssh[0], append(args, t.scriptArgs(s.interval)...)...)
	cmd.Stdin = strings.NewReader(vmSampleScript)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("%s: %w", strings.Join(cmd.Args, " "), err)
	}
	var silent atomic.Bool
	idle := time.AfterFunc(vmSampleSilence, func() {
		silent.Store(true)
		_ = cmd.Process.Kill()
	})
	defer idle.Stop()
	parseErr := parseVMReadings(stdout, t, s.now, func(sample cgroupSample) {
		idle.Reset(vmSampleSilence)
		s.write(sample)
	})
	waitErr := cmd.Wait()
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case silent.Load():
		return fmt.Errorf("the VM printed nothing for %s", seconds(vmSampleSilence))
	case parseErr != nil:
		return parseErr
	case waitErr != nil:
		return fmt.Errorf("the ssh ended: %v: %s", waitErr, strings.TrimSpace(stderr.String()))
	}
	return fmt.Errorf("the ssh ended with no error: %s", strings.TrimSpace(stderr.String()))
}

func (s *vmSampler) follow(ctx context.Context, t *vmTarget) {
	for ctx.Err() == nil {
		err := s.stream(ctx, t)
		if ctx.Err() != nil {
			return
		}
		at := s.now()
		for _, r := range t.series() {
			s.write(vmErrorSample(at, r.role, t.host, r.container, fmt.Sprintf("the sampler's ssh to %s ended, so this series has a gap: %v", t.ssh, err)))
		}
		s.lg.Printf("%s: %v; another ssh in %s", t.ssh, err, seconds(s.interval))
		sleepUntil(ctx, s.now().Add(s.interval))
	}
}

func (s *vmSampler) run(ctx context.Context, targets []*vmTarget) {
	var wg sync.WaitGroup
	for _, t := range targets {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.follow(ctx, t)
		}()
	}
	wg.Wait()
}

func runVMSample(args []string) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return sampleVMs(ctx, args)
}

func sampleVMs(ctx context.Context, args []string) error {
	fs := newCommandFlagSet("vm-sample", "", "")
	out := fs.String("out", "", "the cgroup.jsonl to append every sample to (required)")
	var targets vmTargets
	fs.Var(&targets, "vm", "a sampled VM, <user@host:role[=cgroup dir][,role...]>; repeatable. A role with no directory is read at "+vmCgroupRoot+"/<role>, and the machine's own series takes the role "+vmMachineRolePrefix+"<host>")
	sshCmd := fs.String("ssh", "ssh", "the command that opens a shell on a VM, its arguments separated by spaces")
	interval := fs.Duration("interval", 5*time.Second, "how often each VM prints a reading")
	until := fs.Duration("until", 0, "stop this long after the start; 0 samples until a signal")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "usage: loadgen vm-sample -out <cgroup.jsonl> -vm <user@host:role[=cgroup dir][,role...]>... [-ssh <command>] [-interval <duration>] [-until <duration>]")
		_, _ = fmt.Fprintln(fs.Output(), "Holds one ssh per VM running vm/sample.sh and appends every reading as a cgroup.jsonl line,")
		_, _ = fmt.Fprintln(fs.Output(), "the file loadgen cgroup-merge reads. It stops on SIGINT or SIGTERM, and at -until.")
		fs.PrintDefaults()
	}
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	sshFields := strings.Fields(*sshCmd)
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case *out == "":
		return errors.New("-out is required: the cgroup.jsonl this run's samples are appended to")
	case len(targets) == 0:
		return errors.New("-vm is required: name each VM and the roles on it, <user@host:role[=cgroup dir][,role...]>")
	case len(sshFields) == 0:
		return errors.New("-ssh is required: the command that opens a shell on a VM")
	case *interval <= 0:
		return fmt.Errorf("-interval must be above 0, not %s", *interval)
	case *until < 0:
		return fmt.Errorf("-until must be 0 or more, not %s", *until)
	}
	f, err := os.OpenFile(*out, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	if *until > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, *until)
		defer cancel()
	}
	s := &vmSampler{
		ssh:      sshFields,
		interval: *interval,
		now:      time.Now,
		lg:       newLogger("vm-sample"),
		out:      f,
	}
	roles := 0
	for _, t := range targets {
		roles += len(t.series())
	}
	s.lg.Printf("sampling %d roles on %d VMs every %s into %s", roles, len(targets), seconds(*interval), *out)
	s.run(ctx, targets)
	s.mu.Lock()
	defer s.mu.Unlock()
	fmt.Fprintf(os.Stderr, "loadgen vm-sample: wrote %d samples to %s (%d failed reads)\n", s.written, *out, s.failed)
	return nil
}
