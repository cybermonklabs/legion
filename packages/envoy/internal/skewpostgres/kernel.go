package skewpostgres

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	dataMountPoint = "/var/lib/postgresql"
	shmMountPoint  = "/dev/shm"
	shmOption      = "size=1048576k"
	realStatement  = "select count(*) from pg_database"
)

var (
	wholeNumber = regexp.MustCompile(`\A[1-9][0-9]*\z`)
	twoNumbers  = regexp.MustCompile(`\A([1-9][0-9]*) ([1-9][0-9]*)\z`)
	digitsOnly  = regexp.MustCompile(`\A[0-9]+\z`)
)

func kernelRead(path string) string {
	return "select coalesce(pg_read_file('" + path + "', true), 'UNKNOWN (no such file in the container)')"
}

func (w world) query(ctx context.Context, limit time.Duration, address, password, statement string) ([][]string, error) {
	return call(ctx, limit, func(ctx context.Context) ([][]string, error) {
		return w.database.query(ctx, address, password, statement)
	})
}

func (w world) value(ctx context.Context, limit time.Duration, address, password, statement string) string {
	rows, err := w.query(ctx, limit, address, password, statement)
	if err != nil {
		return unknown(queryReason(err, password))
	}
	if len(rows) != 1 || len(rows[0]) != 1 {
		return unknown(fmt.Sprintf("the query returned %d rows, not one value", len(rows)))
	}
	return strings.TrimRight(rows[0][0], "\n")
}

func (w world) kernel(ctx context.Context, address, password string, rec *record) string {
	read := func(statement string) string { return w.value(ctx, w.limits.read, address, password, statement) }
	rec.cgroup = read(kernelRead("/proc/self/cgroup"))
	rec.cpuMax = read(kernelRead("/sys/fs/cgroup/cpu.max"))
	rec.memoryMax = read(kernelRead("/sys/fs/cgroup/memory.max"))
	rec.memoryPeak = read(kernelRead("/sys/fs/cgroup/memory.peak"))
	rec.dataDirectory = read("show data_directory")
	rec.mountinfo = read(kernelRead("/proc/self/mountinfo"))
	rec.maxConnections = read("show max_connections")
	rec.realQuery = w.realQuery(ctx, address, password)
	rec.data, rec.shm = resolveMounts(rec.dataDirectory, rec.mountinfo)
	return kernelFailure(rec)
}

func (w world) realQuery(ctx context.Context, address, password string) string {
	rows, err := w.query(ctx, w.limits.read, address, password, realStatement)
	switch {
	case err != nil:
		return unknown(queryReason(err, password))
	case len(rows) != 1 || len(rows[0]) != 1 || !wholeNumber.MatchString(rows[0][0]):
		return unknown(fmt.Sprintf("%s returned %d rows, not one positive count", realStatement, len(rows)))
	}
	return realStatement + " returned " + rows[0][0]
}

func resolveMounts(dataDirectory, mountinfo string) (resolution, resolution) {
	if isUnknown(mountinfo) {
		return unresolved(unknown("no mountinfo")), unresolved(unknown("no mountinfo"))
	}
	data := unresolved(unknown("no data_directory"))
	if !isUnknown(dataDirectory) {
		data = mountFor(dataDirectory, mountinfo)
	}
	return data, mountFor(shmMountPoint, mountinfo)
}

func isUnknown(value string) bool {
	return strings.HasPrefix(value, "UNKNOWN")
}

func kernelFailure(rec *record) string {
	for _, read := range []struct{ label, value string }{
		{"/proc/self/cgroup", rec.cgroup}, {"cpu.max", rec.cpuMax}, {"memory.max", rec.memoryMax},
		{"memory.peak", rec.memoryPeak}, {"data_directory", rec.dataDirectory}, {"/proc/self/mountinfo", rec.mountinfo},
	} {
		if isUnknown(read.value) {
			return "UNKNOWN " + read.label + ": " + oneLine(read.value)
		}
	}
	switch {
	case rec.cgroup != "0::/":
		return fmt.Sprintf("Postgres's /proc/self/cgroup is %s, not the root 0::/ of its private cgroup namespace", oneLine(rec.cgroup))
	case !twoCPUs(rec.cpuMax):
		return fmt.Sprintf("the container's kernel cpu.max is %s, not two CPUs", oneLine(rec.cpuMax))
	case rec.memoryMax != "2147483648":
		return fmt.Sprintf("the container's kernel memory.max is %s, not 2 GiB", oneLine(rec.memoryMax))
	case !wholeNumber.MatchString(rec.memoryPeak):
		return fmt.Sprintf("the container's kernel memory.peak is %s", oneLine(rec.memoryPeak))
	case !strings.HasPrefix(rec.dataDirectory, "/"):
		return fmt.Sprintf("Postgres's data_directory is %s", oneLine(rec.dataDirectory))
	}
	if failure := tmpfsFailure(rec.dataDirectory, rec.data, dataMountPoint, ""); failure != "" {
		return failure
	}
	if failure := tmpfsFailure(shmMountPoint, rec.shm, shmMountPoint, shmOption); failure != "" {
		return failure
	}
	switch {
	case isUnknown(rec.maxConnections):
		return "UNKNOWN max_connections: " + rec.maxConnections
	case rec.maxConnections != "1039":
		return fmt.Sprintf("Postgres allows %s connections, not 1039", oneLine(rec.maxConnections))
	case isUnknown(rec.realQuery):
		return "UNKNOWN real query: " + rec.realQuery
	}
	return ""
}

func twoCPUs(value string) bool {
	match := twoNumbers.FindStringSubmatch(value)
	if match == nil {
		return false
	}
	quota, quotaErr := strconv.ParseUint(match[1], 10, 64)
	period, periodErr := strconv.ParseUint(match[2], 10, 64)
	return quotaErr == nil && periodErr == nil && quota%2 == 0 && quota/2 == period
}

func tmpfsFailure(path string, found resolution, point, option string) string {
	fields := strings.Fields(found.line)
	mountPoint, fstype, options := "", "", ""
	if len(fields) >= 5 {
		mountPoint = fields[4]
	}
	if _, after, ok := strings.Cut(found.line, " - "); ok {
		rest := strings.Fields(after)
		if len(rest) > 0 {
			fstype = rest[0]
		}
		if len(rest) > 2 {
			options = strings.Join(rest[2:], " ")
		}
	}
	if found.status == "ok" && mountPoint == point && fstype == "tmpfs" &&
		(option == "" || strings.Contains(","+options+",", ","+option+",")) {
		return ""
	}
	id, _, _ := strings.Cut(found.line, " ")
	at := mountPoint
	if at == "" {
		at = "UNKNOWN"
	}
	with := ""
	if option != "" {
		with = " with " + option
	}
	return fmt.Sprintf("the kernel serves %s from mount %s at %s (%s), not from a tmpfs at %s%s", path, id, at, found.status, point, with)
}

func mountFor(path, mountinfo string) resolution {
	type mount struct{ id, parent, point, line string }
	var mounts []mount
	ids := map[string]bool{}
	for _, line := range strings.Split(mountinfo, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 || !digitsOnly.MatchString(fields[0]) || !digitsOnly.MatchString(fields[1]) {
			continue
		}
		point := ""
		if len(fields) >= 5 {
			point = fields[4]
		}
		mounts = append(mounts, mount{id: fields[0], parent: fields[1], point: point, line: line})
		ids[fields[0]] = true
	}
	roots, root := 0, 0
	for i, m := range mounts {
		if m.point == "/" && (m.parent == m.id || !ids[m.parent]) {
			roots++
			root = i
		}
	}
	if roots != 1 {
		return resolution{status: "no root"}
	}
	current, chain, found := mounts[root].id, mounts[root].id, mounts[root].line
	prefix := ""
	for _, part := range append([]string{""}, strings.Split(strings.TrimPrefix(path, "/"), "/")...) {
		if part == "" && prefix != "" {
			continue
		}
		prefix = strings.TrimSuffix(prefix, "/") + "/" + part
		for range len(mounts) + 1 {
			matches, next := 0, 0
			for i, m := range mounts {
				if m.id != current && m.point == prefix && m.parent == current {
					matches++
					next = i
				}
			}
			if matches == 0 {
				break
			}
			if matches > 1 {
				return resolution{status: "ambiguous", chain: chain, line: found}
			}
			current, chain, found = mounts[next].id, chain+" "+mounts[next].id, mounts[next].line
		}
	}
	return resolution{status: "ok", chain: chain, line: found}
}
