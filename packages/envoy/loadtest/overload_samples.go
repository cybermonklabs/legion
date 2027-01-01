package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	partServerPrefix = "server:"
	partPostgres     = "postgres"
	partGenerator    = "generator"
	partAddress      = "address"
	partProxy        = "proxy"
	partWorker       = "worker"
	partOther        = "other"
)

// overloadSample is one reading of the machine. Its CPU seconds and bytes count from the parts' and
// the machine's start, so two samples give a rate.
type overloadSample struct {
	At           time.Time          `json:"at"`
	CPUSeconds   map[string]float64 `json:"cpu_s"`
	OwnCPU       float64            `json:"own_cpu_s"`
	MachineCPU   float64            `json:"machine_cpu_s"`
	OwnWrites    int64              `json:"own_written_bytes"`
	MachineWrite int64              `json:"machine_written_bytes"`
	Resident     map[string]int64   `json:"rss_bytes"`
	InUse        map[string]int     `json:"sessions_in_use"`
	Sessions     map[string]int     `json:"sessions"`
	Error        string             `json:"error,omitempty"`
	NoSessions   string             `json:"sessions_error,omitempty"`
}

func runOverloadSample(args []string) error {
	fs := newCommandFlagSet("overload-sample", "-pods <state.json> -out <file> [flags]", "Reads the CPUs of each part of the installation, the machine's own counters and Postgres's sessions by application name,\n"+
		"and appends one JSON line for each reading. SIGTERM ends it.")
	pods := fs.String("pods", "", "the state file of loadgen pods (required)")
	out := fs.String("out", "", "file of the readings (required)")
	pgFile := fs.String("pg-file", "", "file with the direct Postgres URL, past the proxy (empty: no sessions read)")
	poolsOut := fs.String("pools-out", "", "file of the readings of each server's connection pools, one every half second (empty: none)")
	every := fs.Duration("interval", 5*time.Second, "time between two readings")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	if *pods == "" || *out == "" || *every <= 0 || fs.NArg() > 0 {
		return errors.New("-pods and -out are required, and -interval must be above 0")
	}
	pg := ""
	if *pgFile != "" {
		if err := readCredentials(credentialFile{"-pg", "-pg-file", *pgFile, &pg}); err != nil {
			return err
		}
	}
	f, err := os.OpenFile(*out, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	s := &overloadSampler{pods: *pods, pg: pg, ended: map[string]float64{}, last: map[string]processUse{}}
	defer s.close()
	if *poolsOut != "" {
		pools, err := os.OpenFile(*poolsOut, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
		if err != nil {
			return err
		}
		defer pools.Close()
		var reading sync.WaitGroup
		defer reading.Wait()
		defer stop()
		reading.Go(func() { readPools(ctx, *pods, pools) })
	}
	enc := json.NewEncoder(f)
	for next := time.Now(); sleepUntil(ctx, next); next = next.Add(*every) {
		if err := enc.Encode(s.read(ctx)); err != nil {
			return err
		}
	}
	return nil
}

type processUse struct {
	part    string
	seconds float64
}

type overloadSampler struct {
	pods, pg string
	conn     *pgx.Conn
	ended    map[string]float64
	last     map[string]processUse
}

func (s *overloadSampler) close() {
	if s.conn != nil {
		_ = s.conn.Close(context.Background())
	}
}

func partOf(exe string, argv []string, pid int, servers map[int]string) string {
	if name, ok := servers[pid]; ok {
		return partServerPrefix + name
	}
	switch filepath.Base(strings.TrimSuffix(exe, " (deleted)")) {
	case "postgres":
		return partPostgres
	case "loadgen":
		if len(argv) > 1 {
			switch argv[1] {
			case "run", "overload":
				return partGenerator
			case "pods":
				return partAddress
			case "proxy":
				return partProxy
			}
		}
	}
	return partOther
}

const clockTicks = 100

func (s *overloadSampler) read(ctx context.Context) overloadSample {
	out := overloadSample{At: time.Now().UTC(), CPUSeconds: map[string]float64{}, Resident: map[string]int64{}, InUse: map[string]int{}, Sessions: map[string]int{}}
	var failed error
	servers := map[int]string{}
	var states []podState
	if raw, err := os.ReadFile(s.pods); err != nil {
		failed = errors.Join(failed, err)
	} else if err := json.Unmarshal(raw, &states); err != nil {
		failed = errors.Join(failed, err)
	}
	for _, p := range states {
		if p.PID > 0 {
			servers[p.PID] = p.Name
		}
	}
	s.readProcesses(&out, servers)
	for part, seconds := range s.ended {
		out.CPUSeconds[part] += seconds
	}
	own, err := cgroupCPU()
	failed = errors.Join(failed, err)
	machine, err := machineCPU()
	failed = errors.Join(failed, err)
	out.OwnCPU, out.MachineCPU = own, machine
	out.OwnWrites = cgroupWrites()
	written, err := machineWrites()
	failed = errors.Join(failed, err)
	out.MachineWrite = written
	if s.pg != "" {
		if err := s.readSessions(ctx, &out); err != nil {
			out.NoSessions = err.Error()
		}
	}
	if failed != nil {
		out.Error = failed.Error()
	}
	return out
}

func (s *overloadSampler) readProcesses(out *overloadSample, servers map[int]string) {
	entries, _ := os.ReadDir("/proc")
	now := map[string]processUse{}
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		dir := "/proc/" + e.Name()
		exe, err := os.Readlink(dir + "/exe")
		if err != nil {
			continue
		}
		stat, err := os.ReadFile(dir + "/stat")
		if err != nil {
			continue
		}
		fields := strings.Fields(string(stat[strings.LastIndexByte(string(stat), ')')+1:]))
		if len(fields) < 22 {
			continue
		}
		user, _ := strconv.ParseFloat(fields[11], 64)
		system, _ := strconv.ParseFloat(fields[12], 64)
		raw, _ := os.ReadFile(dir + "/cmdline")
		part := partOf(exe, strings.Split(strings.TrimRight(string(raw), "\x00"), "\x00"), pid, servers)
		use := processUse{part: part, seconds: (user + system) / clockTicks}
		now[e.Name()+"/"+fields[19]] = use
		out.CPUSeconds[part] += use.seconds
		if used, err := residentBytes(pid); err == nil {
			out.Resident[part] = max(out.Resident[part], used)
		}
	}
	for id, use := range s.last {
		if _, runs := now[id]; !runs {
			s.ended[use.part] += use.seconds
		}
	}
	s.last = now
}

func (s *overloadSampler) readSessions(ctx context.Context, out *overloadSample) error {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if s.conn == nil || s.conn.IsClosed() {
		conn, err := pgx.Connect(ctx, s.pg)
		if err != nil {
			return err
		}
		s.conn = conn
	}
	rows, err := s.conn.Query(ctx, `select application_name, count(*)::int, (count(*) filter (where state <> 'idle'))::int
		from pg_stat_activity where backend_type = 'client backend' and pid <> pg_backend_pid() group by 1`)
	if err != nil {
		return err
	}
	var name string
	var held, busy int
	_, err = pgx.ForEachRow(rows, []any{&name, &held, &busy}, func() error {
		pool := poolOf(name)
		out.Sessions[pool] += held
		out.InUse[pool] += busy
		return nil
	})
	return err
}

func cgroupCPU() (float64, error) {
	usage, err := namedNumber("/sys/fs/cgroup/cpu.stat", "usage_usec")
	return float64(usage) / 1e6, err
}

func namedNumber(path, name string) (int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if key, value, ok := strings.Cut(sc.Text(), " "); ok && key == name {
			return strconv.ParseInt(value, 10, 64)
		}
	}
	return 0, errors.Join(sc.Err(), errors.New(path+" holds no "+name))
}

func machineCPU() (float64, error) {
	raw, err := os.ReadFile("/proc/stat")
	if err != nil {
		return 0, err
	}
	line, _, _ := strings.Cut(string(raw), "\n")
	fields := strings.Fields(line)
	if len(fields) < 9 || fields[0] != "cpu" {
		return 0, errors.New("/proc/stat begins with no cpu line")
	}
	var ticks float64
	for i, value := range fields[1:9] {
		if n, err := strconv.ParseFloat(value, 64); err == nil && i != 3 && i != 4 {
			ticks += n
		}
	}
	return ticks / clockTicks, nil
}

func cgroupWrites() int64 {
	raw, err := os.ReadFile("/sys/fs/cgroup/io.stat")
	if err != nil {
		return 0
	}
	var total int64
	for field := range strings.FieldsSeq(string(raw)) {
		if value, ok := strings.CutPrefix(field, "wbytes="); ok {
			n, _ := strconv.ParseInt(value, 10, 64)
			total += n
		}
	}
	return total
}

func machineWrites() (int64, error) {
	raw, err := os.ReadFile("/proc/diskstats")
	if err != nil {
		return 0, err
	}
	const sector = 512
	var total int64
	for line := range strings.Lines(string(raw)) {
		fields := strings.Fields(line)
		if len(fields) < 10 {
			continue
		}
		if _, err := os.Stat("/sys/block/" + fields[2]); err != nil || strings.HasPrefix(fields[2], "loop") || strings.HasPrefix(fields[2], "dm-") || strings.HasPrefix(fields[2], "md") {
			continue
		}
		n, _ := strconv.ParseInt(fields[9], 10, 64)
		total += n * sector
	}
	return total, nil
}
