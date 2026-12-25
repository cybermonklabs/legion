package envoyload

import (
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The events and planted faults a native run has makers for (README "The native driver"): each
// acts on fanoutproto's replicas, the cluster or the sessions, never on a listener.
var (
	nativeEvents = []string{"kill_delivering_replica", "kill_nats_server", "reconnect_all", fillMailboxes, raisePartition}
	nativeFaults = []string{"paused_former_holder"}
)

// fanoutDriverSettings are the settings of cmd/fanoutproto's table the driver sets on each
// replica: the run's resources (its cluster, credentials, holder name and the broker stand-in
// that answers as Cipher and as Dispatch), its arm, the measured version's native inputs, and the
// decision trace of the phase the replica starts in. A fanoutproto build that sets one is refused.
var fanoutDriverSettings = []string{
	"ENVOY_FANOUT_LAYOUT", "ENVOY_FANOUT_NATS_URLS", "ENVOY_FANOUT_CREDENTIALS_FILE", "ENVOY_FANOUT_HOLDER",
	"ENVOY_FANOUT_PARTITIONS", "ENVOY_FANOUT_CONTEXT_CAP", "ENVOY_FANOUT_PROJECTS", "ENVOY_FANOUT_CIPHER_URL",
	"ENVOY_FANOUT_CIPHER_TOKEN_FILE", "ENVOY_FANOUT_DISPATCH_URL", "ENVOY_FANOUT_DISPATCH_TOKEN_FILE",
	fanoutDecisionTraceSetting,
}

// nativeInputEnv are the settings of each replica that come from the measured version's native
// inputs: the context cap.
func nativeInputEnv(s NativeSettings) map[string]string {
	return map[string]string{"ENVOY_FANOUT_CONTEXT_CAP": strconv.Itoa(s.ContextCap)}
}

// profilesOf is the profiles file rf's phases resolve against: the committed one for a run on the
// listener, and for a native run the measured file the render staged from its -profiles, which
// it checks against its SHA-256. A native run never reads the committed file.
func (c *runCheck) profilesOf(rf *RunFile) (*ProfilesFile, error) {
	if rf.Driver != DriverNative {
		pf, err := committedProfiles()
		if err != nil {
			return nil, fmt.Errorf("the committed profiles file: %w", err)
		}
		return pf, nil
	}
	m := rf.MeasuredProfiles
	if m == nil || m.Content == "" {
		return nil, errors.New("measured_profiles is missing: the render's -profiles names the measured profiles file a native run reads, and no committed profile stands in for it")
	}
	if got := sha256Hex([]byte(m.Content)); got != m.SHA256 {
		return nil, fmt.Errorf("measured_profiles (%s): the content's SHA-256 is %s, not %s", m.Source, got, m.SHA256)
	}
	pf, err := LoadProfiles([]byte(m.Content))
	if err != nil {
		return nil, fmt.Errorf("measured_profiles (%s): %w", m.Source, err)
	}
	c.measured = pf
	return pf, nil
}

// nativeRun checks a run of driver native: its arm (native), its builds of fanoutproto and of
// the production NATS image with the version that image must report, its one fanoutproto
// program, its seed, settle bound and phases, and the measured version each phase reads, whose
// native inputs are fan-out's settings. It refuses session_assignment and every other program.
func (c *runCheck) nativeRun(rf *RunFile, eff *EffectiveRun) {
	if rf.ExternalTest != nil {
		c.add("external_test is refused beside executor load")
	}
	if rf.Seed == 0 {
		c.add("seed is required for executor load: a run with no seed is refused")
	}
	if !slices.Contains(jobServers, rf.ObserverServer) {
		c.add("observer_server %q is not a server of the cluster (%s)", rf.ObserverServer, strings.Join(jobServers, ", "))
	}
	if len(rf.Sessions) > 0 {
		c.add("session_assignment is refused on a native run: a native session registers with no listener")
	}
	for _, o := range eff.Observers {
		if o != ObserverCore {
			c.add("observer %s is refused on a native run: its hooks read the listener's programs and ledger", o)
		}
	}
	native := &EffectiveNative{}
	if rf.Native == nil {
		c.add("native is required for driver native: the arm's layout and partitions")
	} else {
		c.join(rf.Native.Validate())
		if rf.Native.StoppedReplicas < 0 {
			c.add("native.stopped_replicas %d is below 0", rf.Native.StoppedReplicas)
		}
		native.Setup, native.StoppedReplicas, native.Deciding, native.GateOnly = rf.Native.NativeSetup, rf.Native.StoppedReplicas, rf.Native.Deciding, rf.Native.GateOnly
		native.RouteRTT = rf.Native.RouteRoundTrip
		if err := native.RouteRTT.problem(); err != nil {
			c.add("native.route_round_trip: %w", err)
		}
	}
	var fanout, server bool
	for i, b := range rf.Builds {
		switch b.Program {
		case programFanout:
			fanout = true
			if b.Commit == benchmarkCommitWord {
				c.add("builds[%d] (fanoutproto): commit benchmark is unresolved: the render's -benchmark-commit names the benchmark commit", i)
			}
			if b.Version != "" {
				c.add("builds[%d] (fanoutproto): version belongs to the nats-server build", i)
			}
			for _, name := range slices.Sorted(maps.Keys(b.Settings)) {
				if slices.Contains(fanoutDriverSettings, name) {
					c.add("builds[%d] (fanoutproto): setting %s names a resource or an input of the run, which the driver sets", i, name)
				}
			}
		case programNATSServer:
			server = true
			if b.Digest == "" {
				c.add("builds[%d] (nats-server): digest is missing: the render's -nats-image names the production NATS image", i)
			}
			if b.Version == "" {
				c.add("builds[%d] (nats-server): version is missing: the render's -nats-version names the version production runs", i)
			}
			native.NATSVersion = b.Version
		default:
			c.add("builds[%d]: program %s is refused on a native run, which builds fanoutproto and nats-server alone", i, b.Program)
		}
	}
	if !fanout {
		c.add("builds needs program fanoutproto, the arm under test")
	}
	if !server {
		c.add("builds needs program nats-server: the production NATS image the render's -nats-image names")
	}
	switch {
	case len(rf.Programs) != 1 || rf.Programs[0].Program != programFanout:
		c.add("programs of a native run is one entry, program fanoutproto, whose replicas are native_inputs.replicas of the measured version")
	case rf.Programs[0].MachineID != "" || rf.Programs[0].Mode != "" || rf.Programs[0].Edge || len(rf.Programs[0].Generations) > 0:
		c.add("programs[0] (fanoutproto): machine_id, mode, edge and generations are refused: the driver names its replicas %s to %s", fanoutInstanceID(0), fanoutInstanceID(-1))
	}
	settle, err := positiveDuration("settle.bound", rf.Settle.Bound)
	c.join(err)
	eff.Settle = settle
	eff.Phases = c.phases(rf, programIndex{listeners: map[string]*RunProgram{}, programs: map[string]bool{programFanout: true}})
	for _, p := range rf.Phases {
		if len(p.Steps) > 0 {
			c.add("phase %s: steps are refused on a native run: a warm start restores one population before a phase's clock", p.Name)
		}
	}
	native.Snapshots = map[string]RunSnapshot{}
	if rf.Native != nil {
		if b := rf.Native.SnapshotBuild; b != nil {
			i := slices.IndexFunc(eff.Phases, func(p EffectivePhase) bool { return p.Name == b.Phase })
			switch {
			case i < 0:
				c.add("native.snapshot_build names phase %q, which the run does not hold", b.Phase)
			case len(rf.Native.Snapshots) > 0:
				c.add("native.snapshot_build is refused beside native.snapshots: a build starts its phase from an empty cluster")
			default:
				native.SnapshotBuild, eff.Phases = b.Phase, eff.Phases[i:i+1]
			}
		}
		for _, s := range rf.Native.Snapshots {
			if _, twice := native.Snapshots[s.Phase]; twice {
				c.add("native.snapshots names phase %s twice", s.Phase)
			}
			native.Snapshots[s.Phase] = s
		}
	}
	if native.SnapshotBuild == "" {
		native.Warm = nativeWarmPhases(rf, eff.Phases)
	} else {
		native.Warm = make([]bool, len(eff.Phases))
	}
	for phase := range native.Snapshots {
		if i := slices.IndexFunc(eff.Phases, func(p EffectivePhase) bool { return p.Name == phase }); i < 0 || !native.Warm[i] {
			c.add("native.snapshots names phase %s, which does not start warm", phase)
		}
	}
	eff.Duration = nativeDuration(eff.Phases, native, settle)
	if c.measured == nil {
		eff.Native = native
		return
	}
	var settled *NativeSettings
	checked := map[string]bool{}
	for _, phase := range eff.Phases {
		for _, profile := range phase.Profiles {
			if !checked[profile.Version] {
				checked[profile.Version] = true
				i := slices.IndexFunc(c.measured.Versions, func(v ProfileVersion) bool { return v.Name == profile.Version })
				settings, err := RequireMeasuredNative(c.measured.Versions[i])
				if err != nil {
					c.add("phase %s: %w", phase.Name, err)
					continue
				}
				bodies, err := nativeBodyBytes(c.measured.Versions[i])
				if err != nil {
					c.add("phase %s: %w", phase.Name, err)
					continue
				}
				if settled != nil && *settled != settings {
					c.add("phase %s: version %s's native_inputs differ from an earlier phase's: one run starts fan-out with one set of settings", phase.Name, profile.Version)
					continue
				}
				settled = &settings
				native.BodyBytes = bodies
			}
			if settled != nil {
				if err := checkNativeProfile(profile, *settled); err != nil {
					c.add("phase %s: %w", phase.Name, err)
				}
			}
		}
	}
	if settled != nil {
		native.Settings = *settled
		if native.StoppedReplicas >= settled.Replicas {
			c.add("native.stopped_replicas %d leaves none of native_inputs.replicas %d serving", native.StoppedReplicas, settled.Replicas)
		}
	}
	eff.Native = native
}

// nativeDuration is what a native run's deadline holds before its reserve. A snapshot's build
// holds its build allowance, its phase's starts at nativeStartsPerSecond and its catch-up and tail
// (nativeBuildAllowance), and runs no schedule. Any other run holds its build allowance, its settle
// bound, each phase and each step's read of the stored kinds (readStoredKinds), and before each
// step's clock its driver's time there: a warm step's restore and fan-out's start
// (nativeRestoreAllowance), and any other step's starts and catch-up (nativeStarts).
func nativeDuration(phases []EffectivePhase, native *EffectiveNative, settle time.Duration) time.Duration {
	starts := func(profile ResolvedProfile) time.Duration {
		return time.Duration(math.Ceil(float64(nativeStarts{}.stepStarts(nil, profile))/nativeStartsPerSecond)) * time.Second
	}
	d := DefaultLoadBuildAllowance
	if native.SnapshotBuild != "" {
		for _, p := range phases {
			for _, profile := range p.Profiles {
				d += starts(profile) + nativeBuildAllowance(profile)
			}
		}
		return d
	}
	d += settle
	for i, p := range phases {
		d += p.Length + time.Duration(len(p.Profiles))*storedKindsReadBound
		for j, profile := range p.Profiles {
			if j == 0 && i < len(native.Warm) && native.Warm[i] {
				live, _ := scheduleSessions(&profile.Axes)
				d += nativeRestoreAllowance(native.Snapshots[p.Name].Bytes, live)
				continue
			}
			d += starts(profile) + nativeStarts{}.clockWait()
		}
	}
	return d
}

// fanoutInstanceID is the instance id of fanoutproto's replica i, its holder name; -1 names the
// last as N-1.
func fanoutInstanceID(i int) string {
	if i < 0 {
		return programFanout + "-<N-1>"
	}
	return fmt.Sprintf("%s-%d", programFanout, i)
}
