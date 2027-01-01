package skewpostgres

import (
	"encoding/json"
	"fmt"
	"net"
	"sort"
	"strconv"
	"strings"

	"github.com/moby/moby/api/types/container"
)

const notRead = "UNKNOWN (not read: the start stopped before this step)"

var expected = struct {
	nanoCPUs, memory, shmSize int64
	mounts, cgroupns, network string
}{
	nanoCPUs: 2000000000,
	memory:   2147483648,
	shmSize:  1073741824,
	mounts:   `[{"Type":"tmpfs","Target":"/var/lib/postgresql"}]`,
	cgroupns: "private",
	network:  "bridge",
}

type resolution struct {
	status, chain, line string
}

func unresolved(reason string) resolution {
	return resolution{status: reason, chain: reason, line: reason}
}

type record struct {
	container, id, imagePin, imageID                                string
	nanoCPUs, memory, memorySwap, shmSize, cgroupns, tmpfs, mounts  string
	networkMode, portBindings, publishAllPorts, ports               string
	bridgeAddress                                                   string
	cgroup, cpuMax, memoryMax, memoryPeak, dataDirectory, mountinfo string
	data, shm                                                       resolution
	maxConnections, realQuery, session                              string
}

func newRecord(o startOptions) *record {
	r := &record{container: o.name, imagePin: o.pin, data: unresolved(notRead), shm: unresolved(notRead)}
	for _, value := range []*string{
		&r.id, &r.imageID, &r.bridgeAddress, &r.cgroup, &r.cpuMax, &r.memoryMax, &r.memoryPeak,
		&r.dataDirectory, &r.mountinfo, &r.maxConnections, &r.realQuery, &r.session,
	} {
		*value = notRead
	}
	r.unreadDocker(notRead)
	return r
}

func (r *record) dockerValues() []*string {
	return []*string{
		&r.nanoCPUs, &r.memory, &r.memorySwap, &r.shmSize, &r.cgroupns, &r.tmpfs, &r.mounts,
		&r.networkMode, &r.portBindings, &r.publishAllPorts, &r.ports,
	}
}

func (r *record) unreadDocker(reason string) {
	r.imageID = reason
	for _, value := range r.dockerValues() {
		*value = reason
	}
}

func (r *record) fill(info container.InspectResponse) {
	host := info.HostConfig
	r.imageID = info.Image
	r.nanoCPUs = strconv.FormatInt(host.NanoCPUs, 10)
	r.memory = strconv.FormatInt(host.Memory, 10)
	r.memorySwap = strconv.FormatInt(host.MemorySwap, 10)
	r.shmSize = strconv.FormatInt(host.ShmSize, 10)
	r.cgroupns = string(host.CgroupnsMode)
	r.tmpfs = jsonText(host.Tmpfs)
	r.mounts = jsonText(host.Mounts)
	r.networkMode = string(host.NetworkMode)
	r.portBindings = jsonText(host.PortBindings)
	r.publishAllPorts = strconv.FormatBool(host.PublishAllPorts)
	r.ports = "null"
	if info.NetworkSettings != nil {
		r.ports = jsonText(info.NetworkSettings.Ports)
	}
}

func jsonText(value any) string {
	text, err := json.Marshal(value)
	if err != nil {
		return unknown("cannot write the value as JSON: " + err.Error())
	}
	return string(text)
}

func dockerFailure(info container.InspectResponse, r *record, image string) string {
	host := info.HostConfig
	switch {
	case info.Image != image:
		return fmt.Sprintf("Postgres runs image %s, not %s", info.Image, image)
	case host.NanoCPUs != expected.nanoCPUs:
		return fmt.Sprintf("Docker records NanoCpus=%d, not %d", host.NanoCPUs, expected.nanoCPUs)
	case host.Memory != expected.memory:
		return fmt.Sprintf("Docker records Memory=%d, not %d", host.Memory, expected.memory)
	case host.ShmSize != expected.shmSize:
		return fmt.Sprintf("Docker records ShmSize=%d, not %d", host.ShmSize, expected.shmSize)
	case r.mounts != expected.mounts:
		return fmt.Sprintf("Docker records the mounts %s, not %s", r.mounts, expected.mounts)
	case string(host.CgroupnsMode) != expected.cgroupns:
		return fmt.Sprintf("Docker records the cgroup namespace mode '%s', not %s", host.CgroupnsMode, expected.cgroupns)
	case string(host.NetworkMode) != expected.network:
		return fmt.Sprintf("Docker records the network mode '%s', not %s", host.NetworkMode, expected.network)
	case len(host.PortBindings) != 0:
		return fmt.Sprintf("Docker records the port bindings %s, not none", r.portBindings)
	case host.PublishAllPorts:
		return "Docker records PublishAllPorts=true, not false"
	}
	if published := publishedPorts(info); published != "" {
		return "Docker published the host ports " + published + ", not none"
	}
	return ""
}

func publishedPorts(info container.InspectResponse) string {
	if info.NetworkSettings == nil {
		return ""
	}
	var published []string
	for port, bindings := range info.NetworkSettings.Ports {
		for _, binding := range bindings {
			host := ""
			if binding.HostIP.IsValid() {
				host = binding.HostIP.String()
			}
			published = append(published, port.String()+" on "+net.JoinHostPort(host, binding.HostPort))
		}
	}
	sort.Strings(published)
	return strings.Join(published, ", ")
}

func (r *record) render(failure string) string {
	var b strings.Builder
	put := func(key, value string) { b.WriteString(key + "=" + oneLine(value) + "\n") }
	each := func(key, value string) {
		for _, line := range strings.Split(value, "\n") {
			put(key, line)
		}
	}
	put("container", r.container)
	put("id", r.id)
	put("image_pin", r.imagePin)
	put("image_id", r.imageID)
	put("NanoCpus", r.nanoCPUs)
	put("Memory", r.memory)
	put("MemorySwap", r.memorySwap)
	put("ShmSize", r.shmSize)
	put("CgroupnsMode", r.cgroupns)
	put("Tmpfs", r.tmpfs)
	put("Mounts", r.mounts)
	put("NetworkMode", r.networkMode)
	put("PortBindings", r.portBindings)
	put("PublishAllPorts", r.publishAllPorts)
	put("Ports", r.ports)
	put("bridge_address", r.bridgeAddress)
	put("kernel_reader", "pg_read_file in the Postgres server process")
	each("cgroup_view", r.cgroup)
	put("cpu.max", r.cpuMax)
	put("memory.max", r.memoryMax)
	put("memory.peak", r.memoryPeak)
	put("data_directory", r.dataDirectory)
	each("mountinfo", r.mountinfo)
	for _, mount := range []struct {
		label string
		found resolution
	}{{"data", r.data}, {"shm", r.shm}} {
		put(mount.label+"_mount_resolution", mount.found.status)
		put(mount.label+"_mount_chain", mount.found.chain)
		put(mount.label+"_mount", mount.found.line)
	}
	put("max_connections", r.maxConnections)
	put("real_query", r.realQuery)
	put("session_containers", r.session)
	if failure != "" {
		b.WriteString("verification failed: " + oneLine(failure) + "\n")
	}
	return b.String()
}
