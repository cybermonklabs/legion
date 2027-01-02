package main

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

const podCPUFileName = "db-cpu.json"

const (
	podCPUSource      = "pod"
	cloudsqlCPUSource = "cloudsql"
)

const podCPUDefaultRole = "postgres"

const diskSectorBytes = 512

type podCPUFile struct {
	cloudsqlCPUFile
	Disk *podDiskReading `json:"disk"`
}

type podDiskReading struct {
	From    *time.Time              `json:"from"`
	To      *time.Time              `json:"to"`
	Devices map[string]podDiskRates `json:"devices"`
	LeftOut map[string]string       `json:"left_out"`
	Reason  string                  `json:"reason,omitempty"`
}

type podDiskRates struct {
	WritesPerS       float64 `json:"writes_per_s"`
	BytesPerS        float64 `json:"bytes_per_s"`
	WritesPerSPeak5s float64 `json:"writes_per_s_peak_5s"`
	BytesPerSPeak5s  float64 `json:"bytes_per_s_peak_5s"`
}

func summarizePodDisk(good []cgroupSample, ws, we time.Time) *podDiskReading {
	var in []*cgroupSample
	for i := range good {
		if s := &good[i]; !s.At.Before(ws) && !s.At.After(we) {
			in = append(in, s)
		}
	}
	d := &podDiskReading{Devices: map[string]podDiskRates{}, LeftOut: map[string]string{}}
	if len(in) < 2 || !in[len(in)-1].At.After(in[0].At) {
		d.Reason = fmt.Sprintf("the window holds %d good samples and no two apart in time, which a disk's rate needs", len(in))
		return d
	}
	first, last := in[0], in[len(in)-1]
	d.From, d.To = &first.At, &last.At
	type diskTrack struct {
		prev   diskStat
		prevAt time.Time
		fell   string
		peak   podDiskRates
	}
	tracks := map[string]*diskTrack{}
	for _, s := range in {
		for _, st := range s.DiskStats {
			if !wholeDisk(s.DiskStats, st.Device) {
				continue
			}
			tr := tracks[st.Device]
			switch {
			case tr == nil:
				tr = &diskTrack{}
				tracks[st.Device] = tr
			case tr.fell != "":
			case st.Writes < tr.prev.Writes || st.SectorsWritten < tr.prev.SectorsWritten:
				tr.fell = fmt.Sprintf("its counters fell from the sample at %s to the one at %s, as on a node that restarted or another node's disk",
					tr.prevAt.UTC().Format(time.RFC3339Nano), s.At.UTC().Format(time.RFC3339Nano))
			case s.At.After(tr.prevAt):
				dt := s.At.Sub(tr.prevAt).Seconds()
				tr.peak.WritesPerSPeak5s = max(tr.peak.WritesPerSPeak5s, float64(st.Writes-tr.prev.Writes)/dt)
				tr.peak.BytesPerSPeak5s = max(tr.peak.BytesPerSPeak5s, float64(st.SectorsWritten-tr.prev.SectorsWritten)*diskSectorBytes/dt)
			}
			tr.prev, tr.prevAt = st, s.At
		}
	}
	if len(tracks) == 0 {
		d.Reason = "no good sample in the window holds a diskstat line of a whole disk"
		return d
	}
	span := last.At.Sub(first.At).Seconds()
	for name, tr := range tracks {
		a, atFirst := wholeDiskStat(first, name)
		b, atLast := wholeDiskStat(last, name)
		switch {
		case !atFirst:
			d.LeftOut[name] = fmt.Sprintf("the window's first sample, at %s, holds no line of it", first.At.UTC().Format(time.RFC3339Nano))
		case !atLast:
			d.LeftOut[name] = fmt.Sprintf("the window's last sample, at %s, holds no line of it", last.At.UTC().Format(time.RFC3339Nano))
		case tr.fell != "":
			d.LeftOut[name] = tr.fell
		default:
			rates := tr.peak
			rates.WritesPerS = float64(b.Writes-a.Writes) / span
			rates.BytesPerS = float64(b.SectorsWritten-a.SectorsWritten) * diskSectorBytes / span
			d.Devices[name] = rates
		}
	}
	return d
}

func wholeDiskStat(s *cgroupSample, name string) (diskStat, bool) {
	for _, st := range s.DiskStats {
		if st.Device == name {
			return st, wholeDisk(s.DiskStats, name)
		}
	}
	return diskStat{}, false
}

func wholeDisk(stats []diskStat, name string) bool {
	if strings.HasPrefix(name, "loop") || strings.HasPrefix(name, "ram") || strings.HasPrefix(name, "zram") {
		return false
	}
	for _, st := range stats {
		if partitionOf(name, st.Device) {
			return false
		}
	}
	return true
}

func partitionOf(name, disk string) bool {
	number, ok := strings.CutPrefix(name, disk)
	if !ok || disk == "" {
		return false
	}
	if last := disk[len(disk)-1]; last >= '0' && last <= '9' {
		if number, ok = strings.CutPrefix(number, "p"); !ok {
			return false
		}
	}
	return number != "" && strings.Trim(number, "0123456789") == ""
}

func summarizePodCPU(role string, rs *roleSamples, ws, we time.Time) (podCPUFile, error) {
	_, good, prev := rs.series()
	var last *cgroupSample
	for i := range good {
		if !good[i].At.After(we) {
			last = &good[i]
		}
	}
	if last == nil {
		return podCPUFile{}, fmt.Errorf("the samples hold no good sample of %s up to %s", role, we.UTC().Format(time.RFC3339))
	}
	limit := cpuMaxCores(last.CPUMax)
	if limit == nil {
		return podCPUFile{}, fmt.Errorf("%s's container %s/%s has no CPU limit (cpu.max %q), which its CPU is a share of", role, last.Pod, last.Container, last.CPUMax)
	}
	f := cloudsqlCPUFile{
		Source:           podCPUSource,
		Instance:         last.Pod,
		Metric:           fmt.Sprintf("pod/%s/%s cpu usage over cpu limit", last.Pod, last.Container),
		WindowStart:      ws,
		WindowEnd:        we,
		WindowS:          we.Sub(ws).Seconds(),
		AlignmentPeriodS: time.Minute.Seconds(),
		LimitCores:       *limit,
		Points:           []cloudsqlCPUPoint{},
		MemoryMetric:     fmt.Sprintf("pod/%s/%s working set", last.Pod, last.Container),
		MemoryPoints:     []cloudsqlMemoryPoint{},
	}
	var values []float64
	for m, minute := range cgroupMinutes(good, prev, ws, we) {
		if minute == nil {
			continue
		}
		at := ws.Add(time.Duration(m+1) * time.Minute)
		u := minute.Cores / *limit
		values = append(values, u)
		f.Points = append(f.Points, cloudsqlCPUPoint{At: at, Utilization: u, Cores: minute.Cores})
		f.MemoryPoints = append(f.MemoryPoints, cloudsqlMemoryPoint{At: at, Bytes: minute.WorkingSetBytesMean})
	}
	if len(values) == 0 {
		return podCPUFile{}, fmt.Errorf("no whole minute of %s from %s to %s has samples without a gap over %s: a window with no sample is not 0",
			role, ws.UTC().Format(time.RFC3339), we.UTC().Format(time.RFC3339), cgroupMaxGap)
	}
	f.Samples = len(values)
	sum := 0.0
	for _, u := range values {
		sum += u
	}
	f.UtilizationMean = sum / float64(len(values))
	f.UtilizationMax = slices.Max(values)
	sorted := slices.Clone(values)
	slices.Sort(sorted)
	f.UtilizationP95 = nearestRank(sorted, 0.95)
	f.CoresMean, f.CoresPeak60s = f.UtilizationMean**limit, f.UtilizationMax**limit
	bytes := 0.0
	for i := range good {
		s := &good[i]
		if s.At.Before(ws) || s.At.After(we) {
			continue
		}
		f.MemorySamples++
		bytes += float64(s.workingSet())
		f.MemoryBytesMax = max(f.MemoryBytesMax, float64(s.workingSet()))
	}
	if f.MemorySamples > 0 {
		f.MemoryBytesMean = bytes / float64(f.MemorySamples)
	}
	if limitBytes, err := strconv.ParseFloat(strings.TrimSpace(last.MemoryMax), 64); err == nil && limitBytes > 0 {
		f.MemoryLimitBytes, f.MemoryUtilizationMean = new(limitBytes), new(f.MemoryBytesMean/limitBytes)
	}
	return podCPUFile{cloudsqlCPUFile: f, Disk: summarizePodDisk(good, ws, we)}, nil
}

func runPodCPU(args []string) error {
	flags := newCommandFlagSet("pod-cpu", "-step <step dir> -samples <cgroup.jsonl> [-role postgres] [-out <file>]",
		`Writes db-cpu.json: the CPU of the run's database, the copy's Postgres pod, over the step's
window (meta.json), from the cluster sampler's cgroup samples of its container. It holds one point
for each whole minute the samples span without a gap: the container's mean cores over that minute
divided by its CPU limit. It also holds the p95 and the highest of the points, the limit in cores,
and the container's working set as its memory. The file has the shape of cloudsql-cpu.json, with
source "pod", and the judge reads it in place of a Cloud SQL reading. A window with no such
minute is refused, and no file is written.

It also holds disk, the writes of each whole disk of the pod's node: the sampler's diskstat lines
of the node's /proc/diskstats, which count the writes of every process on the node, not of
Postgres alone. from and to are the window's first and last good samples; each disk under devices
has writes_per_s and bytes_per_s (sectors of 512 bytes) from the one to the other, and
writes_per_s_peak_5s and bytes_per_s_peak_5s, the highest of them between two samples of it. A
disk that the first or the last sample lacks, or whose counters fell, is under left_out with the
reason; partitions, loop and ram devices are no disks. With no disk, reason says why.`)
	step := flags.String("step", "", "the step directory whose meta.json gives the window (required)")
	samples := flags.String("samples", "", "the run's cgroup.jsonl, the cluster sampler's samples (required)")
	role := flags.String("role", podCPUDefaultRole, "the sampler's role of the Postgres container")
	out := flags.String("out", "", "where the JSON is written (default <step>/"+podCPUFileName+")")
	if err := parseCommandFlags(flags, args); err != nil {
		return err
	}
	switch {
	case flags.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", flags.Arg(0))
	case *step == "":
		return errors.New("-step is required: the step directory whose meta.json gives the window")
	case *samples == "":
		return errors.New("-samples is required: the run's cgroup.jsonl")
	case *role == "":
		return errors.New("-role is required: the sampler's role of the Postgres container")
	}
	if *out == "" {
		*out = filepath.Join(*step, podCPUFileName)
	}
	ws, we, _, err := readStepWindow(*step)
	if err != nil {
		return err
	}
	roles, err := readCgroupSamples(*samples, ws.Add(-cgroupIdleBefore), we, we)
	if err != nil {
		return err
	}
	rs := roles[*role]
	if rs == nil {
		return fmt.Errorf("%s holds no sample of role %s", *samples, *role)
	}
	f, err := summarizePodCPU(*role, rs, ws, we)
	if err != nil {
		return err
	}
	if err := writeIndentedJSON(*out, f); err != nil {
		return err
	}
	newLogger("pod-cpu").Printf("wrote %s: %d minutes of %s, p95 %.3f and highest %.3f of %g cores; working set mean %.0f MiB",
		*out, f.Samples, f.Instance, f.UtilizationP95, f.UtilizationMax, f.LimitCores, mib(f.MemoryBytesMean))
	return nil
}
