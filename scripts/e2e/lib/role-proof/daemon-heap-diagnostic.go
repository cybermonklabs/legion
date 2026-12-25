//go:build ignore

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"runtime/pprof"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const daemonDiagnosticImport = "github.com/sjawhar/legion/daemon/internal/daemon"

var daemonDiagnostic *daemonHeapProbe

type daemonOwner struct {
	Captured time.Time
	Note     string
	Counts   map[string]uint64
}

type daemonHeapProbe struct {
	out, store, prefix string
	candidate, runner  string
	mu                 sync.Mutex
	ownersMu           sync.Mutex
	owners             map[string]daemonOwner
	lastSnapshotEnded  time.Time
	snapshotTime       time.Duration
	sequence           uint64
	activeFixpoints    atomic.Int64
	activeLayerBuilds  atomic.Int64
	completed          atomic.Int64
	total              int
	stop, ended        chan struct{}
}

func newDaemonHeapProbe(r *runner) *daemonHeapProbe {
	prefix, store := os.Getenv("RT_DIAG_PREFIX"), os.Getenv("RT_STORE")
	if prefix == "" || prefix == "." || prefix == ".." || strings.ContainsAny(prefix, "/\\") || strings.IndexFunc(prefix, func(c rune) bool {
		return !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.')
	}) >= 0 {
		daemonDiagnosticFail("daemon heap diagnostic needs RT_DIAG_PREFIX as one nonempty safe scratch-run name")
	}
	if store == "" {
		daemonDiagnosticFail("daemon heap diagnostic needs the runner's RT_STORE for OOM-safe checkpoints")
	}
	candidate, runner := os.Getenv("RT_DIAG_CANDIDATE_HEAD"), os.Getenv("RT_DIAG_RUNNER_HEAD")
	if candidate == "" || runner == "" {
		daemonDiagnosticFail("daemon heap diagnostic needs nonempty RT_DIAG_CANDIDATE_HEAD and RT_DIAG_RUNNER_HEAD")
	}
	return &daemonHeapProbe{out: r.out, store: store, prefix: prefix, candidate: candidate, runner: runner, owners: map[string]daemonOwner{}}
}

func daemonDiagnosticArguments() map[string]string {
	values := map[string]string{}
	for i := 1; i < len(os.Args); i++ {
		arg := strings.TrimLeft(os.Args[i], "-")
		key, value, inline := strings.Cut(arg, "=")
		if key != "head" && key != "base" && key != "head-tree" && key != "base-tree" {
			continue
		}
		if !inline && i+1 < len(os.Args) {
			i++
			value = os.Args[i]
		}
		values[key] = value
	}
	return values
}

func daemonDiagnosticFail(format string, args ...any) {
	message := fmt.Sprintf(format, args...)
	fmt.Fprintf(os.Stderr, "daemon-heap-diagnostic ERROR: %s\n", message)
	if os.Getenv("RT_DIAG_PREFIX") != "" {
		os.Exit(2)
	}
	panic(runnerDefect(message))
}

func (d *daemonHeapProbe) owner(name, note string, counts map[string]uint64) {
	if d == nil {
		return
	}
	d.ownersMu.Lock()
	d.owners[name] = daemonOwner{Captured: time.Now().UTC(), Note: note, Counts: counts}
	d.ownersMu.Unlock()
}

func daemonSliceCounts[K comparable, V any](counts map[string]uint64, name string, values map[K][]V) {
	counts[name+"_keys"] = uint64(len(values))
	var entries, capacity uint64
	for _, v := range values {
		entries += uint64(len(v))
		capacity += uint64(cap(v))
	}
	counts[name+"_associations"] = entries
	counts[name+"_slice_capacity"] = capacity
}

func daemonSetCounts[K, V comparable](counts map[string]uint64, name string, values map[K]map[V]bool) {
	counts[name+"_keys"] = uint64(len(values))
	var entries uint64
	for _, v := range values {
		entries += uint64(len(v))
	}
	counts[name+"_associations"] = entries
}

func daemonStateCounts(s *state) map[string]uint64 {
	if s == nil {
		return nil
	}
	c := map[string]uint64{
		"reach": uint64(len(s.reach)), "order": uint64(len(s.order)), "order_capacity": uint64(cap(s.order)),
		"runtime_types": uint64(len(s.rtypes)), "retyped": uint64(len(s.retyped)),
		"dispatch_pairs": uint64(len(s.dispatched)), "escaped": uint64(len(s.escaped)),
		"starts_memo": uint64(len(s.startsMemo)), "uses_seen": uint64(len(s.usesSeen)),
		"filed": uint64(len(s.filed)), "calleeless": uint64(len(s.calleeless)),
		"emptied": uint64(len(s.emptied)), "unseen_callbacks": uint64(len(s.unseenCbs)),
		"flowed_into": uint64(len(s.flowedInto)), "work": uint64(len(s.work)), "work_capacity": uint64(cap(s.work)),
	}
	daemonSetCounts(c, "points_to", s.pts)
	daemonSetCounts(c, "edges", s.edges)
	daemonSliceCounts(c, "held_objects", s.held)
	daemonSliceCounts(c, "copies", s.copies)
	daemonSliceCounts(c, "socket_flows", s.sockFlows)
	daemonSliceCounts(c, "sites", s.sites)
	daemonSliceCounts(c, "receiver_sites", s.recvSites)
	daemonSliceCounts(c, "escapes", s.escs)
	daemonSliceCounts(c, "quiet_edges", s.quiets)
	daemonSliceCounts(c, "interface_sites", s.ifaceSites)
	daemonSliceCounts(c, "by_method", s.byMethod)
	daemonSliceCounts(c, "callees", s.callees)
	daemonSliceCounts(c, "escaped_via", s.escapedVia)
	daemonSliceCounts(c, "handed", s.handed)
	daemonSliceCounts(c, "made_calls", s.madeCalls)
	daemonSliceCounts(c, "value_uses", s.valueUses)
	daemonSliceCounts(c, "candidate_sites", s.valueSites)
	daemonSliceCounts(c, "callbacks", s.callbacks)
	daemonSliceCounts(c, "placed_objects", s.placed)
	if s.track != nil {
		c["consulted_nodes"], c["consulted_sites"], c["consulted_holders"] = uint64(len(s.track.nodes)), uint64(len(s.track.sites)), uint64(len(s.track.holders))
	}
	return c
}

func daemonBodyCounts(c map[string]uint64, read *bodyRead) {
	if read == nil {
		return
	}
	c["body_reads"]++
	c["body_items"] += uint64(len(read.items))
	c["body_items_capacity"] += uint64(cap(read.items))
	c["body_bubbles"] += uint64(len(read.bubbles))
	c["body_bubbles_capacity"] += uint64(cap(read.bubbles))
	c["body_unresolved"] += uint64(len(read.unresolved))
	c["body_unresolved_capacity"] += uint64(cap(read.unresolved))
	for _, b := range read.bubbles {
		c["body_callback_sources"] += uint64(len(b.callback))
	}
	for _, u := range read.unresolved {
		c["body_unresolved_reasons"] += uint64(len(u.reasons))
	}
}

func daemonMemoCounts(reads map[*funcNode]baseRead) map[string]uint64 {
	c := map[string]uint64{"entries": uint64(len(reads))}
	for _, br := range reads {
		daemonBodyCounts(c, br.read)
		if br.track != nil {
			c["consulted_nodes"] += uint64(len(br.track.nodes))
			c["consulted_sites"] += uint64(len(br.track.sites))
			c["consulted_holders"] += uint64(len(br.track.holders))
		}
	}
	return c
}

func daemonReaderCounts(r *reader) map[string]uint64 {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	c := map[string]uint64{"bodies": uint64(len(r.bodies)), "bubbles": uint64(len(r.bubbles)), "helpers": uint64(len(r.helpers)), "signatures": uint64(len(r.sigs))}
	for _, read := range r.bodies {
		daemonBodyCounts(c, read)
	}
	for _, read := range r.bubbles {
		c["bubble_items"] += uint64(len(read.items))
		c["bubble_sockets"] += uint64(len(read.sockets))
		c["bubble_bodies"] += uint64(len(read.in))
		c["bubble_items_capacity"] += uint64(cap(read.items))
		c["bubble_sockets_capacity"] += uint64(cap(read.sockets))
		c["bubble_bodies_capacity"] += uint64(cap(read.in))
	}
	return c
}

func daemonProgramCounts(p *program) map[string]uint64 {
	c := map[string]uint64{}
	c["functions"], c["bodies"], c["packages"], c["declarations"], c["instances"], c["synthetics"] = uint64(p.funcs), uint64(len(p.bodies)), uint64(len(p.pkgs)), uint64(len(p.decls)), uint64(len(p.instances)), uint64(len(p.synth))
	p.nodesMu.RLock()
	c["nodes"], c["vars"], c["elements"] = uint64(p.nodes), uint64(len(p.vars)), uint64(len(p.elems))
	p.nodesMu.RUnlock()
	p.objMu.RLock()
	c["objects"], c["type_objects"] = uint64(len(p.objects)), uint64(len(p.typeObjs))
	p.objMu.RUnlock()
	p.memoMu.RLock()
	c["carriers"], c["carry"], c["implemented"], c["methods"] = uint64(len(p.carriers)), uint64(len(p.carry)), uint64(len(p.implemented)), uint64(len(p.methods))
	p.memoMu.RUnlock()
	p.idsMu.RLock()
	c["interned_types"] = uint64(p.ids.Len())
	p.idsMu.RUnlock()
	p.readVars.Range(func(_, _ any) bool { c["read_vars"]++; return true })
	p.labels.Range(func(_, _ any) bool { c["labels"]++; return true })
	p.connOrigins.Range(func(_, _ any) bool { c["connection_origins"]++; return true })
	return c
}

func (d *daemonHeapProbe) captureBinary(b *binary, phase string) {
	d.owner("binary_state", phase+"; own maps only, excludes parent; later snapshots reuse these counters", daemonStateCounts(b.state))
	d.owner("candidate_wide_state", phase+"; own delta only, parent is binary_state; nil means released", daemonStateCounts(b.wide))
	d.owner("seed_state", phase+"; own maps only; later snapshots reuse these counters", daemonStateCounts(b.seedState))
	d.owner("seed_reads", phase+"; memo entries and consulted associations, not distinct objects or bytes", daemonMemoCounts(b.seedReads))
	if b.seedState != nil {
		c := map[string]uint64{}
		for n, objects := range b.seedState.pts {
			if len(b.state.pts[n]) != 0 {
				c["nodes_in_both"]++
			}
			for object := range objects {
				if b.state.pts[n][object] {
					c["pairs_in_both"]++
				}
			}
		}
		d.owner("binary_seed_overlap", phase+"; separate membership maps share these node/object pairs; counts are not exclusive bytes", c)
	}
	d.owner("binary_auxiliary", phase+"; single-owner boundary; isolated daemon omits preceding binaries and may start with smaller program caches", daemonBinaryCounts(b))
	if b.wide != nil {
		d.owner("last_candidate_wide_state", phase+"; historical counters only, not evidence that the owner remains live", daemonStateCounts(b.wide))
	}
}

func daemonBinaryCounts(b *binary) map[string]uint64 {
	c := map[string]uint64{"linked_packages": uint64(len(b.linked)), "taken_vars": uint64(len(b.taken.vars)), "taken_elements": uint64(len(b.taken.elems)), "shared_roots": uint64(len(b.shared)), "common_bodies": uint64(len(b.common)), "common_marks": uint64(len(b.inCommon)), "state_places": uint64(len(b.statePlaces)), "layers": uint64(len(b.layers)), "layer_tests": uint64(len(b.testLayer))}
	daemonSliceCounts(c, "successors", b.succ)
	if b.zero != nil {
		c["zero_written"], c["zero_escaped"] = uint64(len(b.zero.written)), uint64(len(b.zero.escaped))
	}
	if h := b.heldState; h != nil {
		c["held_seen"], c["held_fields"], c["held_elements"], c["held_interfaces"], c["held_referred"], c["held_pointers"] = uint64(len(h.seen)), uint64(len(h.fields)), uint64(len(h.elems)), uint64(len(h.ifaces)), uint64(len(h.referred)), uint64(len(h.pointers))
	}
	b.eligibleMu.Lock()
	c["eligible"] = uint64(len(b.eligible))
	if s := b.startsState; s != nil {
		c["start_bodies"], c["start_signatures"], c["start_sig_memo"], c["start_method_memo"] = uint64(len(s.starts)), uint64(s.bySig.Len()), uint64(s.sigMemo.Len()), uint64(len(s.methMemo))
	}
	b.eligibleMu.Unlock()
	b.hidden.Lock()
	c["seed_hidden"] = uint64(len(b.seedHidden))
	b.hidden.Unlock()
	b.holdersMu.RLock()
	c["holders"] = uint64(len(b.holders))
	b.holdersMu.RUnlock()
	return c
}

func (d *daemonHeapProbe) boundary(phase string, b *binary) {
	if d != nil {
		d.captureBinary(b, phase)
		d.snapshot(phase, 0, b)
	}
}

func daemonEvidenceCounts(e *testEntry) map[string]uint64 {
	c := map[string]uint64{}
	for name, values := range map[string][]string{"helpers": e.Helpers, "real_nats": e.RealNATS, "socket": e.Socket, "synctest_socket": e.SynctestSocket, "synctest": e.Synctest, "clocktest_fake": e.ClocktestFake, "synctest_unresolved": e.SynctestUnresolved, "logic_unresolved": e.LogicUnresolved} {
		c[name+"_items"] = uint64(len(values))
		c[name+"_capacity"] = uint64(cap(values))
		for _, value := range values {
			c[name+"_string_bytes"] += uint64(len(value))
		}
	}
	return c
}

func (d *daemonHeapProbe) provisional(entries map[string]uint64) {
	d.owner("provisional_walk_evidence", "captured after walks before workers; seven evidence lists survive until each refinement overwrites them; helpers survive; summed string lengths may share storage; historical upper bound after workers start", entries)
}

func (d *daemonHeapProbe) layerBuilt(l *layer) {
	if d == nil {
		return
	}
	stateCounts, readCounts := daemonStateCounts(l.state), daemonMemoCounts(l.reads)
	d.owner("layer_state:"+l.name, "captured after build and body reads; own delta on seed", stateCounts)
	d.owner("layer_reads:"+l.name, "captured after build; no diagnostic state/read/layer pointers retained", readCounts)
	d.ownersMu.Lock()
	state, reads := d.owners["layer_state:"+l.name], d.owners["layer_reads:"+l.name]
	d.ownersMu.Unlock()
	d.layerEvent("layer_build", l.name, state, reads)
}

func (d *daemonHeapProbe) layerReleased(name string) {
	if d == nil {
		return
	}
	d.ownersMu.Lock()
	state, reads := d.owners["layer_state:"+name], d.owners["layer_reads:"+name]
	delete(d.owners, "layer_state:"+name)
	delete(d.owners, "layer_reads:"+name)
	d.owners["last_released_layer_state"] = daemonOwner{Captured: time.Now().UTC(), Note: name + "; historical build counters, owner released, not live retention", Counts: state.Counts}
	d.owners["last_released_layer_reads"] = daemonOwner{Captured: time.Now().UTC(), Note: name + "; historical build counters, owner released, not live retention", Counts: reads.Counts}
	d.ownersMu.Unlock()
	d.layerEvent("layer_release", name, state, reads)
}

func (d *daemonHeapProbe) layerEvent(event, name string, state, reads daemonOwner) {
	data, err := json.Marshal(struct {
		Timestamp    time.Time
		Event, Layer string
		State, Reads daemonOwner
	}{time.Now().UTC(), event, name, state, reads})
	if err != nil {
		daemonDiagnosticFail("daemon heap diagnostic layer metadata: %v", err)
	}
	fmt.Fprintf(os.Stderr, "daemon-heap-owner %s\n", data)
}

type daemonCgroupMemory struct {
	Version, Directory, Current, Peak, Limit string
	Errors                                   []string
}

func daemonCgroup() daemonCgroupMemory {
	var result daemonCgroupMemory
	membership, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		result.Errors = append(result.Errors, err.Error())
		return result
	}
	mounts, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		result.Errors = append(result.Errors, err.Error())
		return result
	}
	for _, member := range strings.Split(string(membership), "\n") {
		parts := strings.SplitN(member, ":", 3)
		if len(parts) != 3 {
			continue
		}
		v2 := parts[1] == ""
		if !v2 && !strings.Contains(","+parts[1]+",", ",memory,") {
			continue
		}
		for _, line := range strings.Split(string(mounts), "\n") {
			left, right, ok := strings.Cut(line, " - ")
			fields, fs := strings.Fields(left), strings.Fields(right)
			if !ok || len(fields) < 5 || len(fs) < 3 || v2 && fs[0] != "cgroup2" || !v2 && (fs[0] != "cgroup" || !strings.Contains(","+fs[2]+",", ",memory,")) {
				continue
			}
			decode := strings.NewReplacer("\\040", " ", "\\011", "\t", "\\012", "\n", "\\134", "\\")
			root, mount := decode.Replace(fields[3]), decode.Replace(fields[4])
			if root != "/" && parts[2] != root && !strings.HasPrefix(parts[2], root+"/") {
				continue
			}
			relative := strings.TrimPrefix(strings.TrimPrefix(parts[2], strings.TrimSuffix(root, "/")), "/")
			result.Directory = filepath.Join(mount, relative)
			current, peak, limit := "memory.current", "memory.peak", "memory.max"
			result.Version = "v2"
			if !v2 {
				result.Version = "v1"
				current, peak, limit = "memory.usage_in_bytes", "memory.max_usage_in_bytes", "memory.limit_in_bytes"
			}
			read := func(name string) string {
				file := filepath.Join(result.Directory, name)
				data, err := os.ReadFile(file)
				if err != nil {
					result.Errors = append(result.Errors, err.Error())
					return "unknown"
				}
				return strings.TrimSpace(string(data))
			}
			result.Current, result.Peak, result.Limit = read(current), read(peak), read(limit)
			return result
		}
	}
	for _, probe := range []struct{ version, dir, current, peak, limit string }{
		{"v2", "/sys/fs/cgroup", "memory.current", "memory.peak", "memory.max"},
		{"v1", "/sys/fs/cgroup/memory", "memory.usage_in_bytes", "memory.max_usage_in_bytes", "memory.limit_in_bytes"},
	} {
		if _, err := os.Stat(filepath.Join(probe.dir, probe.limit)); err != nil {
			continue
		}
		result.Version, result.Directory = probe.version, probe.dir
		read := func(name string) string {
			data, err := os.ReadFile(filepath.Join(probe.dir, name))
			if err != nil {
				result.Errors = append(result.Errors, err.Error())
				return "unknown"
			}
			return strings.TrimSpace(string(data))
		}
		result.Current, result.Peak, result.Limit = read(probe.current), read(probe.peak), read(probe.limit)
		return result
	}
	result.Errors = append(result.Errors, "no memory controller mount matches /proc/self/cgroup or standard /sys/fs/cgroup paths")
	return result
}

func daemonResident() (string, string) {
	data, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return "unknown", err.Error()
	}
	for _, line := range strings.Split(string(data), "\n") {
		if value, ok := strings.CutPrefix(line, "VmRSS:"); ok {
			return strings.Join(strings.Fields(value), ""), ""
		}
	}
	return "unknown", "VmRSS absent from /proc/self/status"
}

func (d *daemonHeapProbe) checkpoint(file string) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	name := "diag/" + d.prefix + "/" + filepath.Base(file)
	cmd := exec.CommandContext(ctx, d.store, "put", file, name)
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	if err := cmd.Run(); err != nil {
		daemonDiagnosticFail("daemon heap diagnostic checkpoint %s: %v (context: %v)", name, err, ctx.Err())
	}
}

func (d *daemonHeapProbe) snapshot(phase string, boundary int64, b *binary) {
	d.mu.Lock()
	defer d.mu.Unlock()
	started := time.Now().UTC()
	previousEnded := d.lastSnapshotEnded
	defer func() {
		d.lastSnapshotEnded = time.Now().UTC()
		d.snapshotTime += time.Since(started)
	}()
	d.sequence++
	name := fmt.Sprintf("daemon-heap-%s-%d-%04d-%s", started.Format("20060102T150405.000000000Z"), os.Getpid(), d.sequence, phase)
	profile := filepath.Join(d.out, name+".heap.pprof")
	metadata := filepath.Join(d.out, name+".json")
	if b != nil {
		d.owner("binary_reader", "reader.mu RLock; published immutable cache entries; not distinct allocations", daemonReaderCounts(b.read))
		d.owner("program_mutable_caches", "existing locks sampled separately; sync.Map Range is not an atomic cross-cache view", daemonProgramCounts(b.p))
	}
	file, err := os.OpenFile(profile, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		daemonDiagnosticFail("daemon heap diagnostic create profile: %v", err)
	}
	runtime.GC()
	gcDone := time.Now().UTC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	if err := pprof.WriteHeapProfile(file); err != nil {
		closeErr := file.Close()
		daemonDiagnosticFail("daemon heap diagnostic write profile: %v (close: %v)", err, closeErr)
	}
	if err := file.Close(); err != nil {
		daemonDiagnosticFail("daemon heap diagnostic close profile: %v", err)
	}
	rss, rssError := daemonResident()
	var alive, mostAlive int64
	if b != nil {
		alive, mostAlive = b.alive.Load(), b.mostAlive.Load()
	}
	d.ownersMu.Lock()
	data, err := json.MarshalIndent(struct {
		Timestamp, GCCompleted, ProfileCompleted                                                  time.Time
		Phase, Profile, CheckpointPrefix                                                          string
		CandidateHead, DiagnosticRunnerHead                                                       string
		PreviousSnapshotEnded                                                                     time.Time
		PriorSnapshotSeconds                                                                      float64
		Baseline                                                                                  string
		DiagnosticTiming, OwnerLimits                                                             string
		Boundary, Completed, ActiveTestFixpoints, ActiveLayerBuilds, AliveLayers, MostAliveLayers int64
		Total                                                                                     int
		AnalysisArguments                                                                         map[string]string
		HeapAlloc, HeapInuse, HeapSys, HeapObjects, TotalAlloc                                    uint64
		HeapReleased, StackInuse                                                                  uint64
		NumGC                                                                                     uint32
		VmRSS, VmHWM, VmRSSError                                                                  string
		Cgroup                                                                                    daemonCgroupMemory
		ExistingMemoryLimit, GOMEMLIMIT                                                           string
		EffectiveGOMEMLIMIT                                                                       int64
		GOMAXPROCS                                                                                int
		MemProfileRate                                                                            int
		Owners                                                                                    map[string]daemonOwner
	}{
		Timestamp: started, GCCompleted: gcDone, ProfileCompleted: time.Now().UTC(), Phase: phase,
		Profile: filepath.Base(profile), CheckpointPrefix: "diag/" + d.prefix + "/",
		CandidateHead: d.candidate, DiagnosticRunnerHead: d.runner,
		PreviousSnapshotEnded: previousEnded, PriorSnapshotSeconds: d.snapshotTime.Seconds(),
		Baseline:         "isolated daemon skips preceding binaries; daemon-entry post-GC live heap/current RSS and captured program caches can be smaller than the stock real-range process; unchanged GOMAXPROCS worker policy, no full architecture proof",
		DiagnosticTiming: "forced GC and serialized profile/checkpoint I/O perturb timing; not benchmark time; other workers continue except runtime GC pauses; heap and counters are not one atomic instant",
		OwnerLimits:      "heap pprof attributes sampled live/cumulative allocations to allocation stacks, not retaining paths or exclusive owners; counts are associations/capacities, not bytes or distinct objects, and can overlap; binary/seed/layer state counters are captured only at safe ownership points; active test/layer-build mutable states are omitted, never traversed; active test fixpoints includes waiting for/building layers, solving and reading, while layer builds overlap that count; historical/released counters do not prove retention",
		Boundary:         boundary, Completed: d.completed.Load(), ActiveTestFixpoints: d.activeFixpoints.Load(), ActiveLayerBuilds: d.activeLayerBuilds.Load(), AliveLayers: alive, MostAliveLayers: mostAlive,
		Total: d.total, HeapAlloc: m.HeapAlloc, HeapInuse: m.HeapInuse, HeapSys: m.HeapSys, HeapObjects: m.HeapObjects, TotalAlloc: m.TotalAlloc, NumGC: m.NumGC,
		HeapReleased: m.HeapReleased, StackInuse: m.StackInuse,
		VmRSS: rss, VmHWM: peakResident(), VmRSSError: rssError, Cgroup: daemonCgroup(), ExistingMemoryLimit: memoryLimit(),
		GOMEMLIMIT: os.Getenv("GOMEMLIMIT"), EffectiveGOMEMLIMIT: debug.SetMemoryLimit(-1), GOMAXPROCS: runtime.GOMAXPROCS(0), MemProfileRate: runtime.MemProfileRate, Owners: d.owners,
		AnalysisArguments: daemonDiagnosticArguments(),
	}, "", "  ")
	d.ownersMu.Unlock()
	if err != nil {
		daemonDiagnosticFail("daemon heap diagnostic encode metadata: %v", err)
	}
	if err := os.WriteFile(metadata, append(data, '\n'), 0600); err != nil {
		daemonDiagnosticFail("daemon heap diagnostic write metadata: %v", err)
	}
	d.checkpoint(metadata)
	d.checkpoint(profile)
	fmt.Fprintf(os.Stderr, "daemon-heap-snapshot phase=%s boundary=%d completed=%d heap_alloc=%d total_alloc=%d active_fixpoints=%d active_layer_builds=%d alive=%d most_alive=%d metadata=%s profile=%s checkpoint=diag/%s/ diagnostic_timing=true\n", phase, boundary, d.completed.Load(), m.HeapAlloc, m.TotalAlloc, d.activeFixpoints.Load(), d.activeLayerBuilds.Load(), alive, mostAlive, metadata, profile, d.prefix)
}

func (d *daemonHeapProbe) start(b *binary) {
	d.stop, d.ended = make(chan struct{}), make(chan struct{})
	go func() {
		defer close(d.ended)
		tick := time.NewTicker(30 * time.Second)
		defer tick.Stop()
		for {
			select {
			case <-d.stop:
				return
			case <-tick.C:
				if d.activeFixpoints.Load() != 0 || d.activeLayerBuilds.Load() != 0 {
					d.snapshot("refinement-active-30s", 0, b)
				}
			}
		}
	}()
}

func (d *daemonHeapProbe) complete(b *binary) {
	n := d.completed.Add(1)
	switch n {
	case 1, 8, 32, 128, 512:
		d.snapshot("completed-"+strconv.FormatInt(n, 10), n, b)
	}
}

func (d *daemonHeapProbe) finish() {
	if d.stop != nil {
		close(d.stop)
		<-d.ended
		d.stop = nil
	}
}
