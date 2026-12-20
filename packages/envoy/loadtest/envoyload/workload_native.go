package envoyload

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"maps"
	"math"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/nats-io/nkeys"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/router"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// Native workloads provision the store accounts and isolated serving accounts before fan-out
// starts, then offer each subject family's measured recipient distribution through its own
// routing class.

// nativeAudienceGroups is how many audiences of one family and recipient count a native step's
// messages take turns on, so that one count's messages spread over that many sets of contexts.
const nativeAudienceGroups = 8

// nativeAbsentPrefix begins the id of each session that holds an absent context
// (nativeAbsentSessionID).
const nativeAbsentPrefix = "load-absent-"

func nativeAbsentSessionID(n int) string { return fmt.Sprintf("%s%08d", nativeAbsentPrefix, n) }

// nativeDirectProject is the project whose direct mail reaches exactly r of a session's contexts:
// context k of a session sees nativeDirectProject(j) for each j above k (nativeContextProjects).
func nativeDirectProject(r int) string { return fmt.Sprintf("%sR%d", workloadProject, r) }

// nativeContextProjects are the projects of context k of a session under the context cap: the
// workload's project, which every context sees, and nativeDirectProject(j) for each j from k+1 to
// the cap, so that direct mail of nativeDirectProject(r) reaches the session's first r contexts.
func nativeContextProjects(k, contextCap int) []string {
	projects := []string{workloadProject}
	for j := k + 1; j <= contextCap; j++ {
		projects = append(projects, nativeDirectProject(j))
	}
	return projects
}

// nkeyUser is one nkey user of the native accounts.
type nkeyUser struct{ seed, public string }

func newNKeyUser() (nkeyUser, error) {
	kp, err := nkeys.CreateUser()
	if err != nil {
		return nkeyUser{}, err
	}
	seed, err := kp.Seed()
	if err != nil {
		return nkeyUser{}, err
	}
	public, err := kp.PublicKey()
	if err != nil {
		return nkeyUser{}, err
	}
	return nkeyUser{seed: string(seed), public: public}, nil
}

// option signs a connection as u.
func (u nkeyUser) option() (nats.Option, error) {
	kp, err := nkeys.FromSeed([]byte(u.seed))
	if err != nil {
		return nil, err
	}
	return nats.Nkey(u.public, kp.Sign), nil
}

// nativeWorkload is a native run's state in the load workload.
type nativeWorkload struct {
	run       *EffectiveNative
	operators map[string]nkeyUser
	writer    nkeyUser
	fanout    nkeyUser
	sessions  map[string]nkeyUser
	accounts  string
	// repositories are the repositories the broker stand-in answers for the workload's project:
	// one for each GitHub audience a step can use.
	repositories []string
	ledger       *nativeLedger
	storeConns   map[string]*nats.Conn

	mu sync.Mutex
	// replicas are fanoutproto's replicas whose supervisors started their program, by instance id,
	// in start order; ended is each one's supervisor's answer to the term or kill that ended it.
	replicas []string
	ended    map[string]nodeAnswer
	// fault is when the harness killed or paused a replica in the current step, nil where it did
	// neither (recordReplicaWindows).
	fault *nativeFault
	// plan is the current step's plan (planNative).
	plan *nativePlan
	// gauges are the 10-second samples of the absent contexts registered and of the contexts of
	// each live session.
	gauges []nativeGauge
}

// nativeGauge is one 10-second sample of a native step's contexts.
type nativeGauge struct {
	at                 time.Time
	absent             int
	contextsPerSession float64
}

// nativeFault is a kill or pause of a replica: the event or fault's name, and its moment.
type nativeFault struct {
	name string
	at   time.Time
}

// markFault records that the harness killed or paused a replica at at, by the event or fault
// name, for the step's window after it (recordReplicaWindows).
func (n *nativeWorkload) markFault(name string, at time.Time) {
	n.mu.Lock()
	n.fault = &nativeFault{name: name, at: at}
	n.mu.Unlock()
}

// newNativeWorkload is the native state of a run of driver native, nil for any other.
func newNativeWorkload(eff *EffectiveRun) *nativeWorkload {
	if eff == nil || eff.Native == nil {
		return nil
	}
	return &nativeWorkload{run: eff.Native, sessions: map[string]nkeyUser{}, ended: map[string]nodeAnswer{}}
}

// nativeMaxima are the most sessions, absent contexts and GitHub audiences of every phase's
// profiles: the users and repositories the cluster and the broker stand-in hold from the start.
func nativeMaxima(phases []EffectivePhase, contextCap int) (sessions, absent int, repositories []string) {
	counts := map[int]bool{}
	for _, phase := range phases {
		for _, profile := range phase.Profiles {
			sessions = max(sessions, int(math.Round(profile.Axes.LiveSessions.Value)))
			if a := profile.Axes.AbsentContexts; a != nil {
				absent = max(absent, int(math.Round(a.Value)))
			}
			if f := profile.Axes.RecipientsPerMessageByFamily; f != nil {
				for _, bucket := range f.Value[nativeGitHubFamily] {
					counts[int(math.Floor(bucket.Recipients))], counts[int(math.Ceil(bucket.Recipients))] = true, true
				}
			}
		}
	}
	for _, r := range slices.Sorted(maps.Keys(counts)) {
		for g := range nativeAudienceGroups {
			repositories = append(repositories, nativeGitHubRepository(r, g))
		}
	}
	return sessions, absent, repositories
}

// nativeGitHubRepository is GitHub audience g of recipient count r's repository, owner/name.
func nativeGitHubRepository(r, g int) string { return fmt.Sprintf("load/gh-r%d-g%d", r, g) }

// prepareUsers renders the shared account layout with an operator for each store account.
func (n *nativeWorkload) prepareUsers(sessionIDs []string) error {
	n.operators = map[string]nkeyUser{}
	n.storeConns = map[string]*nats.Conn{}
	operators := map[string]string{}
	for _, account := range nativeaccounts.StoreAccounts {
		u, err := newNKeyUser()
		if err != nil {
			return err
		}
		n.operators[account], operators[account] = u, u.public
	}
	for _, target := range []*nkeyUser{&n.writer, &n.fanout} {
		u, err := newNKeyUser()
		if err != nil {
			return err
		}
		*target = u
	}
	ready, err := newNKeyUser()
	if err != nil {
		return err
	}
	layout := nativeaccounts.Layout{FanoutAccount: nativeaccounts.FanoutAccount,
		Durables: n.durables(), Partitions: n.run.Setup.Partitions, Fanout: []string{n.fanout.public},
		Operators: operators, Writer: n.writer.public, Ready: ready.public}
	for _, id := range sessionIDs {
		u, err := newNKeyUser()
		if err != nil {
			return err
		}
		n.sessions[id] = u
		layout.Sessions = append(layout.Sessions, nativeaccounts.Session{ID: id, NKey: u.public})
	}
	accounts, err := nativeaccounts.Accounts(layout)
	n.accounts = accounts
	return err
}

// durables are the arm's durables on ENVOY_NOTIFICATIONS by their canonical names: a scan arm's
// one for each partition, or the router's one.
func (n *nativeWorkload) durables() []string {
	if n.run.Setup.Layout == NativeLayoutRouter {
		return []string{router.ConsumerConfig().Durable}
	}
	durables := make([]string, n.run.Setup.Partitions)
	for p := range n.run.Setup.Partitions {
		durables[p] = scan.Durable(p)
	}
	return durables
}

// nativeURLs is each server's client URL with no credentials: a native user signs with its nkey.
func (w *loadWorkload) nativeURLs() []string {
	urls := make([]string, 0, len(w.opts.Servers))
	for _, server := range w.opts.Servers {
		urls = append(urls, "nats://"+server.hostPort(server.ClientPort))
	}
	return urls
}

// connectNative is a connection to the servers as u, named name, with opts after.
func (w *loadWorkload) connectNative(u nkeyUser, name string, opts ...nats.Option) (*nats.Conn, error) {
	sign, err := u.option()
	if err != nil {
		return nil, err
	}
	return nats.Connect(strings.Join(w.nativeURLs(), ","), append([]nats.Option{sign, nats.Name(name), nats.Timeout(5 * time.Second)}, opts...)...)
}

// checkNATSVersion refuses to start the cluster when the nats-server the run fetched from the NATS
// image reports a version other than the run's -nats-version.
func (w *loadWorkload) checkNATSVersion(ctx context.Context) error {
	bin := filepath.Join(w.oc.WorkDir, "builds", programNATSServer)
	if _, err := checkServerVersion(w.opts.Command(ctx, bin, "--version"), bin, w.native.run.NATSVersion); err != nil {
		return fmt.Errorf("load cluster: %w", err)
	}
	return nil
}

// storeConnection keeps every store access in the account the shared layout assigns it.
func (n *nativeWorkload) storeConnection(stream string) *nats.Conn {
	return n.storeConns[nativeaccounts.AccountOf(stream)]
}

func (n *nativeWorkload) closeStores() {
	for _, conn := range n.storeConns {
		conn.Close()
	}
}

// provisionNative applies the fixed stores on their owning accounts before any program starts.
func (w *loadWorkload) provisionNative(ctx context.Context, cluster map[string]any) error {
	for _, account := range nativeaccounts.StoreAccounts {
		conn, err := w.connectNative(w.native.operators[account], "harness-native-"+strings.ToLower(account))
		if err != nil {
			return fmt.Errorf("load cluster: connect as %s's operator: %w", account, err)
		}
		w.native.storeConns[account] = conn
	}
	w.conn.Close()
	w.conn = w.native.storeConnection(bus.Stream)
	// The cluster's JetStream may still elect its meta leader: the setup is applied again, as the
	// listener's stream is made again, until it answers or ctx ends.
	var changes []reconcile.Change
	var err error
	s := w.native.run.Settings
	limits := NativeStreamLimits{Mailboxes: s.MailboxesMaxBytes, Notifications: s.NotificationsMaxBytes}
	for {
		attemptCtx, attemptCancel := context.WithTimeout(ctx, 30*time.Second)
		changes, err = ApplyNativeSetup(attemptCtx, w.native.storeConnection, w.native.run.Setup, limits)
		attemptCancel()
		if err == nil {
			break
		}
		if sleepErr := workloadSleep(ctx, 200*time.Millisecond); sleepErr != nil {
			return fmt.Errorf("load cluster: the native setup: %w (last: %v)", sleepErr, err)
		}
	}
	cluster["native_setup"] = map[string]any{"layout": w.native.run.Setup.Layout, "partitions": w.native.run.Setup.Partitions,
		"stream_limits": limits, "changes": changes}
	return nil
}

// nativeFanoutEnv names the run's servers, fan-out's isolated account user, its holder and broker,
// its arm, and the measured version's native inputs.
func (w *loadWorkload) nativeFanoutEnv(instanceID string) (map[string]string, error) {
	seed := filepath.Join(w.oc.WorkDir, "fanout-credentials")
	if err := os.WriteFile(seed, []byte(w.native.fanout.seed), 0o600); err != nil {
		return nil, err
	}
	setup := w.native.run.Setup
	env := map[string]string{
		"ENVOY_FANOUT_LAYOUT":            setup.Layout,
		"ENVOY_FANOUT_NATS_URLS":         strings.Join(w.nativeURLs(), ","),
		"ENVOY_FANOUT_CREDENTIALS_FILE":  seed,
		"ENVOY_FANOUT_HOLDER":            instanceID,
		"ENVOY_FANOUT_PARTITIONS":        strconv.FormatUint(uint64(setup.Partitions), 10),
		"ENVOY_FANOUT_PROJECTS":          workloadProject,
		"ENVOY_FANOUT_CIPHER_URL":        w.brokerURL,
		"ENVOY_FANOUT_CIPHER_TOKEN_FILE": w.brokerFile,
	}
	maps.Copy(env, nativeInputEnv(w.native.run.Settings))
	return env, nil
}

// startNativeReplicas starts native_inputs.replicas of fanoutproto, fanoutproto-0 to N-1, each in
// a container of its own through that container's supervisor (startReplica), behind its delay
// proxies (replicaProxies), then stops native.stopped_replicas of them, the last started first,
// with SIGTERM and their exits awaited, so the phases run on the rest.
func (w *loadWorkload) startNativeReplicas(ctx context.Context) error {
	for i := range w.native.run.Settings.Replicas {
		generation := RunGeneration{InstanceID: fanoutInstanceID(i), InboxPrefix: nativeaccounts.FanoutInboxPrefix, NATSUser: w.native.fanout.public}
		env, err := w.nativeFanoutEnv(generation.InstanceID)
		if err != nil {
			return err
		}
		for _, build := range w.oc.Run.Builds {
			if build.Program == programFanout {
				maps.Copy(env, build.Settings)
			}
		}
		proxies, urls := w.replicaProxies(i)
		env["ENVOY_FANOUT_NATS_URLS"] = strings.Join(urls, ",")
		env["HOME"] = w.home(generation)
		if err := w.startReplica(ctx, generation, env, proxies); err != nil {
			return err
		}
	}
	running := w.nativeReplicas()
	replicas := workloadReplicas{work: w}
	for i := range w.native.run.StoppedReplicas {
		replica := running[len(running)-1-i]
		if err := replicas.SIGTERM(ctx, replica); err != nil {
			return err
		}
		result, err := replicas.Wait(ctx, replica)
		if err != nil {
			return err
		}
		if err := w.emit(ctx, "replica_stopped", map[string]any{"instance_id": replica.InstanceID, "at": time.Now().UTC(), "wait": result}); err != nil {
			return err
		}
	}
	return nil
}

// replicaProxyBasePort is the first loopback port of the replicas' delay proxies: replica i's
// proxy to server j listens on replicaProxyBasePort + 10i + j, since every replica's container
// shares the driver's pod's network.
const replicaProxyBasePort = 24220

// replicaProxies is replica i's proxy file, a delay proxy of nativeFanoutNATSRoundTrip to each
// server, and the URLs its program dials, one for each proxy.
func (w *loadWorkload) replicaProxies(i int) (replicaProxyConfig, []string) {
	config := replicaProxyConfig{RoundTripMS: float64(nativeFanoutNATSRoundTrip) / float64(time.Millisecond)}
	urls := make([]string, 0, len(w.opts.Servers))
	for j, server := range w.opts.Servers {
		listen := net.JoinHostPort(loopbackHost, strconv.Itoa(replicaProxyBasePort+10*i+j))
		config.Routes = append(config.Routes, replicaProxyRoute{Server: server.Name, Listen: listen, Target: server.hostPort(server.ClientPort)})
		urls = append(urls, "nats://"+listen)
	}
	return config, urls
}

// startReplica starts generation, a fanoutproto replica, through the supervisor of its own
// container (`loadgen envoy-replica`): it writes env, which holds paths and settings and no
// credential, to the supervisor's environment file, and proxies to its proxy file, each 0600, and
// asks for the start. It records the generation in programs as launch records a child, with its
// program's pid in that container, and once the program logs its start (waitFanout) writes that
// entry as a process_start line.
func (w *loadWorkload) startReplica(ctx context.Context, generation RunGeneration, env map[string]string, proxies replicaProxyConfig) error {
	id := generation.InstanceID
	if err := os.MkdirAll(env["HOME"], 0o700); err != nil {
		return err
	}
	dir := w.replicaControlDir(id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "env"), workloadRaw(env), 0o600); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "proxy.json"), workloadRaw(proxies), 0o600); err != nil {
		return err
	}
	started := time.Now().UTC()
	answer, err := w.replicaRequest(ctx, id, "start")
	if err != nil {
		return fmt.Errorf("load workload: fanoutproto %s: start: %w", id, err)
	}
	w.native.mu.Lock()
	w.native.replicas = append(w.native.replicas, id)
	w.native.mu.Unlock()
	entry := w.recordProgram(RunProgram{Program: programFanout}, generation, answer.PID, started,
		map[string]any{"account": nativeaccounts.FanoutAccount, "holder": id, "connection_names": []string{}})
	if err := w.waitFanout(ctx, id); err != nil {
		return err
	}
	return w.emit(ctx, "process_start", entry)
}

// waitFanout waits until replica instanceID's log, which its supervisor has its program write,
// holds the program's start line ("fan-out prototype started"), within the ready timeout. The
// supervisor answers at its next poll, so the wait asks it whether the program still runs once a
// second rather than at each read of the log; a program that ended first fails the wait, naming
// how it ended.
func (w *loadWorkload) waitFanout(ctx context.Context, instanceID string) error {
	readCtx, cancel := context.WithTimeout(ctx, w.opts.ReadyTimeout)
	defer cancel()
	var asked time.Time
	for {
		data, err := os.ReadFile(w.replicaLog(instanceID))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("load workload: fanoutproto %s: %w", instanceID, err)
		}
		for line := range bytes.Lines(data) {
			var started struct {
				Msg string `json:"msg"`
			}
			if json.Unmarshal(line, &started) == nil && started.Msg == "fan-out prototype started" {
				return nil
			}
		}
		if time.Since(asked) >= time.Second {
			asked = time.Now()
			answer, err := w.replicaRequest(readCtx, instanceID, "read-cgroup")
			switch {
			case readCtx.Err() != nil:
				return fmt.Errorf("load workload: fanoutproto %s logged no start within the ready timeout: %w", instanceID, readCtx.Err())
			case answer.Exit != nil:
				return fmt.Errorf("load workload: fanoutproto %s ended before it started: %s", instanceID, workloadRaw(answer.Exit))
			case err != nil:
				return fmt.Errorf("load workload: fanoutproto %s: %w", instanceID, err)
			}
		}
		if err := workloadSleep(readCtx, 50*time.Millisecond); err != nil {
			return fmt.Errorf("load workload: fanoutproto %s logged no start within the ready timeout: %w", instanceID, err)
		}
	}
}

// nativeReplicas are fanoutproto's running replicas: each started one whose supervisor answered
// no term or kill that ended its program.
func (w *loadWorkload) nativeReplicas() []ReplicaProcess {
	w.native.mu.Lock()
	defer w.native.mu.Unlock()
	var replicas []ReplicaProcess
	for _, id := range w.native.replicas {
		if _, ended := w.native.ended[id]; !ended {
			replicas = append(replicas, ReplicaProcess{InstanceID: id})
		}
	}
	return replicas
}

// startedReplicas are the replicas whose supervisors started their program, ended or not, whose
// containers each process sample reads; none on the listener.
func (w *loadWorkload) startedReplicas() []string {
	if w.native == nil {
		return nil
	}
	w.native.mu.Lock()
	defer w.native.mu.Unlock()
	return slices.Clone(w.native.replicas)
}

// replicaControlDir is replica id's supervisor's control directory, and replicaLog the log its
// program writes, both under the work volume, as job.yaml.tmpl starts the supervisor.
func (w *loadWorkload) replicaControlDir(id string) string {
	return filepath.Join(w.oc.WorkDir, "control", id)
}

func (w *loadWorkload) replicaLog(id string) string {
	return filepath.Join(w.oc.WorkDir, "out", id+".log")
}

// fanoutCountsLine is the message of the line fanoutproto logs its arm's counts on.
const fanoutCountsLine = "fan-out prototype counts"

// fanoutMaxUnsettled is, for each partition a counts line of logs names in its max_unsettled, the
// largest count of unsettled sources any line reported for it; nil where no line names one.
func fanoutMaxUnsettled(logs ...[]byte) map[string]uint64 {
	var largest map[string]uint64
	for _, log := range logs {
		for line := range bytes.Lines(log) {
			var counts struct {
				Msg          string            `json:"msg"`
				MaxUnsettled map[string]uint64 `json:"max_unsettled"`
			}
			if json.Unmarshal(line, &counts) != nil || counts.Msg != fanoutCountsLine {
				continue
			}
			for p, n := range counts.MaxUnsettled {
				if largest == nil {
					largest = map[string]uint64{}
				}
				largest[p] = max(largest[p], n)
			}
		}
	}
	return largest
}

// recordMaxUnsettled puts into the record's cluster section each partition's largest count of
// unsettled sources any replica's log reported (fanoutMaxUnsettled), null where none did.
func (w *loadWorkload) recordMaxUnsettled() []FailureRecord {
	var logs [][]byte
	for _, id := range w.startedReplicas() {
		data, err := os.ReadFile(w.replicaLog(id))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return []FailureRecord{{Kind: "workload", Detail: fmt.Sprintf("load workload: %s's log: %v", id, err), At: new(time.Now().UTC())}}
		}
		logs = append(logs, data)
	}
	w.recordMu.Lock()
	defer w.recordMu.Unlock()
	if w.cluster != nil {
		w.cluster["fanout_max_unsettled"] = fanoutMaxUnsettled(logs...)
	}
	return nil
}

// replicaRequest asks replica id's supervisor for command and answers its answer.
func (w *loadWorkload) replicaRequest(ctx context.Context, id, command string) (nodeAnswer, error) {
	return w.request(ctx, w.replicaControlDir(id), command)
}

// endReplica asks replica id's supervisor for command, term or kill, which it answers once the
// program ended, and keeps that answer for Wait (replicaWait), with the program's end in its
// entry of programs.
func (w *loadWorkload) endReplica(ctx context.Context, id, command string) error {
	answer, err := w.replicaRequest(ctx, id, command)
	if err != nil {
		return fmt.Errorf("load workload: fanoutproto %s: %s: %w", id, command, err)
	}
	if answer.Exit == nil {
		return fmt.Errorf("load workload: fanoutproto %s: its supervisor answered %s with no end of its program", id, command)
	}
	w.native.mu.Lock()
	if w.native.ended == nil {
		w.native.ended = map[string]nodeAnswer{}
	}
	w.native.ended[id] = answer
	w.native.mu.Unlock()
	w.recordMu.Lock()
	for _, program := range w.programs {
		if program["instance_id"] == id {
			program["ended_at"] = answer.Exit.At
		}
	}
	w.recordMu.Unlock()
	return nil
}

// replicaWait is how replica's program ended, as its supervisor answered (endReplica). The
// program writes its log through pipes that its supervisor reads to their ends before it answers
// any end, so both of its streams reached their ends.
func (w *loadWorkload) replicaWait(replica ReplicaProcess) (ReplicaWaitResult, error) {
	w.native.mu.Lock()
	answer, ok := w.native.ended[replica.InstanceID]
	w.native.mu.Unlock()
	if !ok {
		return ReplicaWaitResult{}, fmt.Errorf("load workload: fanoutproto %s: its supervisor answered no end of its program", replica.InstanceID)
	}
	result := ReplicaWaitResult{InstanceID: replica.InstanceID, StdoutEOF: true, StderrEOF: true}
	if answer.Exit.ExitCode != nil {
		result.ExitCode = *answer.Exit.ExitCode
	}
	if answer.Exit.Signal != nil {
		result.Signal = *answer.Exit.Signal
	}
	return result, nil
}

// stopNativeReplicas ends, through its supervisor's term, each replica whose program still runs,
// as on a run that ended before its end stop, so that its log is whole before the shutdown
// evidence stores it. A supervisor that does not answer within its grace and a lost node's bound
// fails the finalization, without holding the rest of it.
func (w *loadWorkload) stopNativeReplicas(ctx context.Context) []FailureRecord {
	var mu sync.Mutex
	var failures []FailureRecord
	var ended sync.WaitGroup
	for _, replica := range w.nativeReplicas() {
		ended.Go(func() {
			termCtx, cancel := context.WithTimeout(ctx, DefaultNodeGrace+cmp.Or(w.opts.NodeLostAfter, defaultNodeLostAfter))
			defer cancel()
			if err := w.endReplica(termCtx, replica.InstanceID, "term"); err != nil {
				mu.Lock()
				failures = append(failures, FailureRecord{Kind: "workload", Detail: err.Error(), At: new(time.Now().UTC())})
				mu.Unlock()
			}
		})
	}
	ended.Wait()
	return failures
}

// replicaSample is one read of a replica's container: when, its memory.current and cpu.stat's
// usage_usec.
type replicaSample struct {
	at     time.Time
	memory uint64
	usage  uint64
}

// recordReplicaWindows adds to each replica's container the windows of a step of phase that ends
// at ended: its steady window from rampEnd, and, where the harness killed or paused a replica in
// the step, the rest of the step from that moment.
func (w *loadWorkload) recordReplicaWindows(phase string, step int, rampEnd, ended time.Time) {
	w.native.mu.Lock()
	fault := w.native.fault
	w.native.fault = nil
	w.native.mu.Unlock()
	w.sampleMu.Lock()
	defer w.sampleMu.Unlock()
	for _, id := range w.startedReplicas() {
		resource := w.resources[id]
		if resource == nil || resource.ReplicaContainer == nil {
			continue
		}
		samples := w.replicaSamples[id]
		windows := []ReplicaWindow{replicaWindow(phase, step, replicaWindowSteady, nil, rampEnd, ended, samples)}
		if fault != nil && !fault.at.After(ended) {
			windows = append(windows, replicaWindow(phase, step, replicaWindowAfterFault, &fault.name, fault.at, ended, samples))
		}
		resource.ReplicaContainer.Windows = append(resource.ReplicaContainer.Windows, windows...)
	}
}

// replicaWindow is a window of kind of a step of phase over the samples in [from, to].
func replicaWindow(phase string, step int, kind string, fault *string, from, to time.Time, samples []replicaSample) ReplicaWindow {
	window := ReplicaWindow{Phase: phase, Step: step, Kind: kind, Fault: fault, From: from, To: to}
	var first, last *replicaSample
	for i := range samples {
		s := &samples[i]
		if s.at.Before(from) || s.at.After(to) {
			continue
		}
		window.Samples++
		if window.PeakMemoryBytes == nil || s.memory > *window.PeakMemoryBytes {
			window.PeakMemoryBytes = new(s.memory)
		}
		if last != nil {
			if cores := replicaCores(*last, *s); window.PeakCPUCores == nil || cores > *window.PeakCPUCores {
				window.PeakCPUCores = new(cores)
			}
		}
		if first == nil {
			first = s
		}
		last = s
	}
	if first != last {
		window.MeanCPUCores = new(replicaCores(*first, *last))
	}
	return window
}

// replicaCores is the CPU, in cores, a replica's container used from sample a to the later b.
func replicaCores(a, b replicaSample) float64 {
	return float64(b.usage-a.usage) / 1e6 / b.at.Sub(a.at).Seconds()
}

// newNativeDriver uses session credentials only for live subscriptions; store stand-ins use each
// stream's owning-account connection.
func (w *loadWorkload) newNativeDriver(seed int64) (*NativeSessions, error) {
	ops, err := NewNATSNativeOps(NATSNativeOpsConfig{
		Live: func(sid, ctx string) (*nats.Conn, error) {
			user, ok := w.native.sessions[sid]
			if !ok {
				return nil, fmt.Errorf("load workload: no session user for %s", sid)
			}
			prefix, err := native.SessionReplyPrefix(sid, ctx)
			if err != nil {
				return nil, err
			}
			return w.connectNative(user, sessionConnectionName(sid), nats.CustomInboxPrefix(prefix))
		},
		Stores: w.native.storeConnection, Project: workloadProject,
	})
	if err != nil {
		return nil, err
	}
	return NewNativeSessions(NativeSessionsConfig{Ops: ops, Seed: seed,
		Registered: w.native.ledger.Registered, Retired: w.native.ledger.Retired})
}

// nativeSchedule is schedule as a native run offers it: no roles, role sends, webhooks or
// question-map requests, and no recipients by kind, the listener's, role service's and Dispatch's
// load, which the record names as not offered.
func nativeSchedule(schedule Schedule) Schedule {
	schedule.Roles, schedule.RoleSends, schedule.Webhooks, schedule.QuestionMaps = nil, nil, nil, nil
	schedule.Messages = slices.Clone(schedule.Messages)
	for i := range schedule.Messages {
		schedule.Messages[i].Recipients = nil
	}
	return schedule
}

// nativePlan is a native step's layout: each session's contexts and what each follows, the
// sessions that hold the absent contexts, and the subject of each message of the schedule.
type nativePlan struct {
	contexts map[string][]SessionContext
	absent   []string
}

// planNative lays out schedule's step: the context universe is each session's contexts, context k
// of the person scope of nativeContextProjects(k), then one context of each absent session. Each
// message of family F with r recipients drawn goes, by F's class (profiles_native.go): for a topic
// family, on an audience subject that exactly r contexts follow, one of nativeAudienceGroups
// audiences of (F, r) in turn, each starting at its own place in the universe; for GitHub, on an
// audience repository's event that exactly r contexts follow, whose repository the broker
// stand-in answers for the workload's project, which every context sees; for direct mail and a
// sender notice, to a session holding at least r contexts, in turn, under nativeDirectProject(r),
// which its first r contexts see; for any other family, on a subject of its own with no
// recipient. It refuses a draw no context set can meet, naming it.
func planNative(schedule *Schedule, contextCap int) (*nativePlan, error) {
	type member struct {
		sid string
		k   int
	}
	var universe []member
	plan := &nativePlan{contexts: map[string][]SessionContext{}}
	byContexts := map[int][]string{}
	for _, session := range schedule.Sessions {
		sid, count := scheduleSessionID(session.ID), max(session.Contexts, 1)
		contexts := make([]SessionContext, count)
		for k := range contexts {
			contexts[k] = SessionContext{Projects: nativeContextProjects(k, contextCap)}
			universe = append(universe, member{sid, k})
		}
		plan.contexts[sid] = contexts
		byContexts[count] = append(byContexts[count], sid)
	}
	if schedule.AbsentContexts != nil {
		for n := range *schedule.AbsentContexts {
			sid := nativeAbsentSessionID(n + 1)
			plan.absent = append(plan.absent, sid)
			plan.contexts[sid] = []SessionContext{{Projects: nativeContextProjects(0, contextCap)}}
			universe = append(universe, member{sid, 0})
		}
	}
	follow := func(m member, subject string) {
		c := &plan.contexts[m.sid][m.k]
		if !slices.Contains(c.Follows, subject) {
			c.Follows = append(c.Follows, subject)
		}
	}
	audience := func(family string, r, g int, follows string) error {
		if r > len(universe) {
			return fmt.Errorf("native plan: %s draws %d recipients, and the step holds %d contexts", family, r, len(universe))
		}
		start := (g*len(universe)/nativeAudienceGroups + int(fnvString(family+"/"+strconv.Itoa(r)))) % max(len(universe), 1)
		for j := range r {
			follow(universe[(start+j)%len(universe)], follows)
		}
		return nil
	}
	turns := map[string]int{}
	next := map[int]int{}
	for i := range schedule.Messages {
		m := &schedule.Messages[i]
		id := fmt.Sprintf("load-%d", i)
		if m.FamilyRecipients == nil || !nativeRoutedFamily(m.Family) {
			m.Subject = nativeUnroutedSubject(m.Family, id)
			continue
		}
		r := *m.FamilyRecipients
		turn := fmt.Sprintf("%s/%d", m.Family, r)
		g := turns[turn] % nativeAudienceGroups
		turns[turn]++
		switch {
		case m.Family == nativeGitHubFamily:
			repo := nativeGitHubRepository(r, g)
			owner, name, _ := strings.Cut(repo, "/")
			prefix := contracts.GithubTopicPrefix + owner + "." + name + "."
			m.Subject = prefix + "push"
			if err := audience(m.Family, r, g, prefix+">"); err != nil {
				return nil, err
			}
		case slices.Contains(nativeTopicFamilies, m.Family):
			m.Subject = nativeTopicSubject(m.Family, r, g)
			if err := audience(m.Family, r, g, m.Subject); err != nil {
				return nil, err
			}
		default:
			if r > contextCap {
				return nil, fmt.Errorf("native plan: %s draws %d recipients, above native_inputs.context_cap %d", m.Family, r, contextCap)
			}
			var holders []string
			for count := max(r, 1); count <= contextCap; count++ {
				holders = append(holders, byContexts[count]...)
			}
			if len(holders) == 0 {
				return nil, fmt.Errorf("native plan: %s draws %d recipients, and no session holds %d contexts", m.Family, r, r)
			}
			slices.Sort(holders)
			sid := holders[next[r]%len(holders)]
			next[r]++
			if m.Family == "agent" {
				m.Subject = contracts.AgentSubject(nativeDirectProject(r), sid)
			} else {
				m.Subject = bus.KeptTopicPrefix + "session." + nativeDirectProject(r) + "." + sid
			}
		}
	}
	return plan, nil
}

// nativeTopicSubject is audience g of topic family's recipient count r's subject, of no project.
func nativeTopicSubject(family string, r, g int) string {
	token := fmt.Sprintf("load-r%d-g%d", r, g)
	switch family {
	case "dispatch":
		return bus.DispatchTopicPrefix + "server.load." + token
	case "legion":
		return contracts.LegionNoticeTopicPrefix + token
	}
	return "notifications." + family + ".load." + token
}

// nativeUnroutedSubject is a subject of family fan-out copies to no context.
func nativeUnroutedSubject(family, id string) string {
	switch family {
	case "envoy_exceptions":
		return bus.ExceptionTopicPrefix + "load." + id
	case "envoy_resume":
		return bus.SessionResumeSubjectPrefix + "load." + id
	case "envoy_takeover":
		return bus.TakeoverSubjectPrefix + "load." + id
	}
	return "notifications.load.other." + id
}

// fnvString is the 32-bit FNV-1a of s.
func fnvString(s string) uint32 {
	h := fnv.New32a()
	_, _ = h.Write([]byte(s))
	return h.Sum32()
}

// nativeOffered is offered, a native step's measures, with the native path's own axes and the
// axes a native run does not offer named as such with their reasons, never as measured zeros:
// recipients_per_message_by_family from the eligible contexts the ledger gave each message stored
// in the window, by family, and absent_contexts and contexts_per_session from the step's
// 10-second samples in the window.
func (w *loadWorkload) nativeOffered(offered OfferedMeasures, eligible map[string][]int, start, end time.Time) map[string]any {
	if len(eligible) > 0 {
		offered.RecipientsPerMessageByFamily = map[string]OfferedHistogram{}
		for family, counts := range eligible {
			offered.RecipientsPerMessageByFamily[family] = offeredHistogram(counts)
		}
	}
	w.native.mu.Lock()
	var absent, contexts float64
	samples := 0
	for _, g := range w.native.gauges {
		if !g.at.Before(start) && g.at.Before(end) {
			absent, contexts, samples = absent+float64(g.absent), contexts+g.contextsPerSession, samples+1
		}
	}
	w.native.mu.Unlock()
	if samples > 0 {
		offered.AbsentContexts, offered.ContextsPerSession = new(absent/float64(samples)), new(contexts/float64(samples))
	}
	var record map[string]any
	_ = json.Unmarshal(workloadRaw(offered), &record)
	notOffered := map[string]string{}
	for axis, reason := range nativeNotOffered {
		record[axis], notOffered[axis] = nil, reason
	}
	record["not_offered"] = notOffered
	return record
}

// nativeGauge records a 10-second sample of the step's contexts: the absent contexts the plan
// registered, and the mean contexts of the live sessions.
func (w *loadWorkload) recordNativeGauge(sessions *workloadSessions) {
	w.native.mu.Lock()
	plan := w.native.plan
	w.native.mu.Unlock()
	if plan == nil {
		return
	}
	sessions.mu.Lock()
	live, contexts := 0, 0
	for id := range sessions.specs {
		if !strings.HasPrefix(id, nativeAbsentPrefix) {
			live++
			contexts += len(plan.contexts[id])
		}
	}
	sessions.mu.Unlock()
	gauge := nativeGauge{at: time.Now().UTC(), absent: len(plan.absent)}
	if live > 0 {
		gauge.contextsPerSession = float64(contexts) / float64(live)
	}
	w.native.mu.Lock()
	w.native.gauges = append(w.native.gauges, gauge)
	w.native.mu.Unlock()
}

// startAbsent starts each session that holds an absent context of plan that does not run yet, and
// stops each running one plan no longer names: each reads nothing (AnswerPolicy.Absent), so each
// copy to it is retained, never received.
func (w *loadWorkload) startAbsent(ctx context.Context, sessions *workloadSessions, plan *nativePlan) error {
	sessions.mu.Lock()
	var stale []string
	for id := range sessions.specs {
		if strings.HasPrefix(id, nativeAbsentPrefix) && !slices.Contains(plan.absent, id) {
			stale = append(stale, id)
		}
	}
	sessions.mu.Unlock()
	for _, id := range stale {
		if err := sessions.StopSession(ctx, id); err != nil {
			return err
		}
	}
	for _, id := range plan.absent {
		if _, running := sessions.spec(id); running {
			continue
		}
		if err := sessions.StartSession(ctx, SessionSpec{ID: id, Policy: AnswerPolicy{Absent: true}}); err != nil {
			return err
		}
	}
	return nil
}

// nativeAbsent are the contexts, <sid>/<ctx>, of the running sessions ids names, which read
// nothing: the recipients nativeLedger names that are intentionally absent.
func (w *loadWorkload) nativeAbsent(sessions *workloadSessions, ids map[string]bool) map[string]bool {
	absent := map[string]bool{}
	driver, ok := sessions.workloadDriver.(*NativeSessions)
	if !ok {
		return absent
	}
	for id := range ids {
		for _, c := range driver.contextsOfSession(id) {
			absent[id+"/"+c] = true
		}
	}
	return absent
}

// contextsFor are session id's contexts in the current step's plan, none where it names none.
func (n *nativeWorkload) contextsFor(id string) []SessionContext {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.plan == nil {
		return nil
	}
	return slices.Clone(n.plan.contexts[id])
}

// sameSessionContext is whether a and b are one context following the same subjects.
func sameSessionContext(a, b SessionContext) bool {
	return slices.Equal(a.Projects, b.Projects) && slices.Equal(a.Follows, b.Follows)
}

// phaseOffered is a step's offered measures: the tracker's over [start, end), and on a native run
// with its own axes and the axes it does not offer (nativeOffered).
func (w *loadWorkload) phaseOffered(start, end time.Time, eligible map[string][]int) any {
	offered := w.tracker.MeasureSteadyWindow(start, end)
	if w.native == nil {
		return offered
	}
	return w.nativeOffered(offered, eligible, start, end)
}

// pauseFormerHolderOf is paused_former_holder's injector: fan-out's own former holder on a native
// run, and the role's former holder on the listener.
func (w *loadWorkload) pauseFormerHolderOf(sessions *workloadSessions) StoreFaultInjector {
	if w.native != nil {
		return w.pauseFanoutHolder(sessions)
	}
	return w.pauseFormerHolder(sessions)
}

// fanoutOwners reads the owner record of each partition, and on the read-once arm of the router's
// slot (store.RouterSlot), from envoy_fanout: the holder of its term, by its owner key, "" for an
// owner key that is not there.
func (w *loadWorkload) fanoutOwners(ctx context.Context) (map[string]string, error) {
	js, err := jetstream.New(w.native.storeConnection("KV_" + topology.FanoutStateBucket))
	if err != nil {
		return nil, err
	}
	kv, err := js.KeyValue(ctx, topology.FanoutStateBucket)
	if err != nil {
		return nil, err
	}
	slots := make([]uint32, 0, w.native.run.Setup.Partitions+1)
	for p := range w.native.run.Setup.Partitions {
		slots = append(slots, p)
	}
	if w.native.run.Setup.Layout == NativeLayoutRouter {
		slots = append(slots, store.RouterSlot)
	}
	owners := map[string]string{}
	for _, slot := range slots {
		key := store.OwnerKey(slot)
		entry, err := kv.Get(ctx, key)
		if errors.Is(err, jetstream.ErrKeyNotFound) {
			owners[key] = ""
			continue
		}
		if err != nil {
			return nil, err
		}
		owner, err := listenerwire.DecodeFanout[listenerwire.FanoutOwner](entry.Value())
		if err != nil {
			return nil, fmt.Errorf("%s: %w", key, err)
		}
		owners[key] = owner.Holder
	}
	return owners, nil
}

// partitionOwner is the holder of sid's partition among owners.
func (w *loadWorkload) partitionOwner(owners map[string]string, sid string) string {
	return owners[store.OwnerKey(native.FanoutPartition(sid, w.native.run.Setup.Partitions))]
}

// inFlightRecipients are the sessions of the eligible recipients of the last stored messages no
// frame has received yet, each with how many such deliveries it awaits.
func (w *loadWorkload) inFlightRecipients(sessions *workloadSessions) map[string]int {
	received := map[string]bool{}
	for _, f := range sessions.Transcripts() {
		received[frameRecipient(f)+"#"+strconv.FormatUint(f.StreamSeq, 10)] = true
	}
	awaiting := map[string]int{}
	last := w.tracker.LastObservedSeq()
	for _, m := range w.tracker.StoredAfter(last - min(last, 1000)) {
		for _, r := range w.native.ledger.EligibleRecipients(m).Recipients {
			if !received[r.ID+"#"+strconv.FormatUint(m.StreamSeq, 10)] {
				sid, _, _ := strings.Cut(r.ID, "/")
				awaiting[sid]++
			}
		}
	}
	return awaiting
}

// The owners a native kill_delivering_replica takes its target by (its parameter owner): the
// partitions, the default, or on the read-once arm the holder of owner.router.
const (
	killOwnerPartitions = "partitions"
	killOwnerRouter     = "router"
)

// nativeKill is the target of a native kill_delivering_replica: the replica, the role it was taken
// for (killOwnerPartitions or killOwnerRouter), whether it held the other role too, so the kill
// takes both, and the partitions it affects.
type nativeKill struct {
	target        string
	role          string
	heldOtherRole bool
	affected      []uint32
}

// killTargetOf is a native kill_delivering_replica's target among running, by owners, the owner
// records read just before it. With owner router, it is the holder of owner.router. With owner
// partitions, it is on the read-once arm the holder of the larger partition share, the most
// owner.<p> keys, which on a tie is a replica that holds no owner.router, so the run of each named
// kill takes another role where two replicas hold them; on the scanning arm, where no replica
// holds owner.router, it is the replica that owns the partitions of the most of weight, the
// recipients of the messages in flight with the deliveries each awaits. The partitions the kill
// affects are every partition the target owns, and every partition where it holds owner.router,
// since a router's loss stops every partition's copying.
func killTargetOf(layout, owner string, partitions uint32, owners map[string]string, running []ReplicaProcess, weight map[string]int) (nativeKill, error) {
	router := owners[store.OwnerKey(store.RouterSlot)]
	shares := map[string]int{}
	for p := range partitions {
		shares[owners[store.OwnerKey(p)]]++
	}
	var shareHolder string
	for _, replica := range running {
		id := replica.InstanceID
		if shareHolder == "" || shares[id] > shares[shareHolder] || (shares[id] == shares[shareHolder] && shareHolder == router) {
			shareHolder = id
		}
	}
	if shares[shareHolder] == 0 {
		shareHolder = ""
	}
	kill := nativeKill{role: owner}
	switch {
	case owner == killOwnerRouter:
		kill.target, kill.heldOtherRole = router, router == shareHolder
	case layout == NativeLayoutRouter:
		kill.target, kill.heldOtherRole = shareHolder, router == shareHolder
	default:
		byHolder := map[string]int{}
		for sid, n := range weight {
			byHolder[owners[store.OwnerKey(native.FanoutPartition(sid, partitions))]] += n
		}
		for _, replica := range running {
			if kill.target == "" || byHolder[replica.InstanceID] > byHolder[kill.target] {
				kill.target = replica.InstanceID
			}
		}
		if byHolder[kill.target] == 0 {
			kill.target = ""
		}
	}
	if !slices.ContainsFunc(running, func(r ReplicaProcess) bool { return r.InstanceID == kill.target }) {
		return nativeKill{}, fmt.Errorf("kill_delivering_replica (owner %s): no running fanoutproto replica holds it (owners %v)", owner, owners)
	}
	routes := router == kill.target
	for p := range partitions {
		if routes || owners[store.OwnerKey(p)] == kill.target {
			kill.affected = append(kill.affected, p)
		}
	}
	return kill, nil
}

// killTarget is a native kill_delivering_replica's target (killTargetOf) by the owner records read
// now, with them, weighing the partitions by the recipients of the messages in flight, or by the
// step's sessions where none is in flight.
func (w *loadWorkload) killTarget(ctx context.Context, sessions *workloadSessions, owner string) (nativeKill, map[string]string, error) {
	owners, err := w.fanoutOwners(ctx)
	if err != nil {
		return nativeKill{}, nil, err
	}
	weight := w.inFlightRecipients(sessions)
	if len(weight) == 0 {
		sessions.mu.Lock()
		for id := range sessions.specs {
			weight[id] = 1
		}
		sessions.mu.Unlock()
	}
	kill, err := killTargetOf(w.native.run.Setup.Layout, owner, w.native.run.Setup.Partitions, owners, w.nativeReplicas(), weight)
	return kill, owners, err
}

// nativeEventContext is what a native run's makers read beyond EventContext's common fields.
type nativeEventContext struct {
	work     *loadWorkload
	sessions *workloadSessions
}

// killDeliveringReplica is kill_delivering_replica on a native run, one of two named kills on the
// read-once arm by its parameter owner (killTargetOf). It reads the owner records just before the
// kill, has every other running replica's delay proxies keep each request fan-out sends through
// them, sends the target SIGKILL and awaits its exit, then stores messages_after_move direct
// messages to the running sessions of the partitions it affects, in turn over the partitions, and
// records for each such session the time from the kill to its first frame of them (next_delivery),
// for each affected partition the earliest of its sessions' (partitions_resumed_ms, null for none),
// the owners after, the role the target was taken for and whether it held the other, and each
// survivor's requests from the kill to the end of that wait (takeover_requests), the takeover's.
func (n *nativeEventContext) killDeliveringReplica(ctx context.Context, e *EventContext, event ScheduledEvent, record *EventRecord) error {
	w := n.work
	owner := cmp.Or(eventString(event.Params, "owner"), killOwnerPartitions)
	record.Fields["owner"] = owner
	kill, before, err := w.killTarget(ctx, n.sessions, owner)
	record.Fields["owners_before"] = before
	if err != nil {
		return err
	}
	target, partitions := ReplicaProcess{InstanceID: kill.target}, kill.affected
	record.Fields["target_role"], record.Fields["held_other_role"] = kill.role, kill.heldOtherRole
	count, err := eventCount(event.Params, "messages_after_move", 1)
	if err != nil {
		return err
	}
	byPartition, mailboxesOf := map[uint32][]string{}, map[uint32][]string{}
	n.sessions.mu.Lock()
	for id := range n.sessions.specs {
		p := native.FanoutPartition(id, w.native.run.Setup.Partitions)
		if !slices.Contains(partitions, p) {
			continue
		}
		mailboxesOf[p] = append(mailboxesOf[p], id)
		if !strings.HasPrefix(id, nativeAbsentPrefix) {
			byPartition[p] = append(byPartition[p], id)
		}
	}
	n.sessions.mu.Unlock()
	var reached []uint32
	var affected []string
	for _, p := range partitions {
		if len(byPartition[p]) > 0 {
			slices.Sort(byPartition[p])
			reached = append(reached, p)
			affected = append(affected, byPartition[p]...)
		}
	}
	slices.Sort(affected)
	record.Fields["instance_id"], record.Fields["partitions"], record.Fields["sessions"] = target.InstanceID, partitions, affected
	survivors, err := w.recordTakeover(ctx, target.InstanceID)
	if err != nil {
		return err
	}
	if err := e.runTerminationHooks(ctx, target, true); err != nil {
		return err
	}
	if err := e.ReplicaController.SIGKILL(ctx, target); err != nil {
		return err
	}
	killed := e.now().UTC()
	record.Fields["killed_at"] = killed
	w.native.markFault("kill_delivering_replica", killed)
	e.evidence(record, "replica_kill", target.InstanceID)
	if err := e.recordWait(ctx, target, record); err != nil {
		return err
	}
	e.retire(target.InstanceID)
	// The target's last renewal can still sit in its delay proxy, which holds each chunk half the
	// round trip; the keys are read once that has passed, seconds before a survivor can renew one.
	if err := e.sleep(ctx, killed.Add(nativeFanoutNATSRoundTrip).Sub(e.now())); err != nil {
		return err
	}
	liveness, mailboxes := &bus.Client{Conn: w.native.storeConnection(fanoutLivenessStream)}, &bus.Client{Conn: w.native.storeConnection(native.MailboxStream)}
	renewals, err := readPartitionRenewals(ctx, liveness, mailboxes, partitions)
	if err != nil {
		return err
	}
	fence := w.tracker.LastObservedSeq()
	for i := range count {
		if len(reached) == 0 {
			break
		}
		sessions := byPartition[reached[i%len(reached)]]
		sid := sessions[(i/len(reached))%len(sessions)]
		subject := contracts.AgentSubject(workloadProject, sid)
		envelope := listenerwire.Envelope{EventID: fmt.Sprintf("load-kill-%d-%d", killed.UnixNano(), i), Source: "agent", Topic: subject, PayloadSummary: "kill_delivering_replica"}
		if err := w.publishStored(ctx, subject, workloadRaw(envelope)); err != nil {
			return err
		}
	}
	deadline := e.now().Add(e.bound())
	timings := make([]SessionTiming, len(affected))
	for {
		frames := n.sessions.Transcripts()
		missing := 0
		for i, sid := range affected {
			timings[i].SessionID, timings[i].ListenerInstance = sid, target.InstanceID
			if timings[i].ObservedAt != nil {
				continue
			}
			for _, f := range frames {
				if f.SessionID == sid && f.StreamSeq > fence && strings.HasPrefix(f.Subject, contracts.AgentTopicPrefix) {
					at := f.ReceivedAt
					timings[i].ObservedAt, timings[i].MS = &at, new(float64(at.Sub(killed))/float64(time.Millisecond))
					break
				}
			}
			if timings[i].ObservedAt == nil {
				missing++
			}
		}
		if missing == 0 || !e.now().Before(deadline) {
			break
		}
		if err := e.sleep(ctx, 100*time.Millisecond); err != nil {
			return err
		}
	}
	for i := range timings {
		timings[i].EventStartedAt, timings[i].Phase = record.StartedAt, record.Phase
	}
	resumed := map[string]*float64{}
	for _, p := range partitions {
		var earliest *float64
		for i, sid := range affected {
			if native.FanoutPartition(sid, w.native.run.Setup.Partitions) == p && timings[i].MS != nil && (earliest == nil || *timings[i].MS < *earliest) {
				earliest = timings[i].MS
			}
		}
		resumed[strconv.FormatUint(uint64(p), 10)] = earliest
	}
	record.Observations = timings
	missing, samples := timingSamples(timings)
	record.Fields["no_delivery"], record.Fields["next_delivery"], record.Fields["partitions_resumed_ms"] = missing, latencySummary(samples), resumed
	takeovers, longest, err := partitionTakeovers(ctx, mailboxes, partitions, renewals, mailboxesOf, target.InstanceID, killed)
	if err != nil {
		return err
	}
	record.Fields["partition_takeovers"], record.Fields["partition_takeover_max_ms"] = takeovers, longest
	takeover, err := w.takeTakeover(ctx, survivors)
	if err != nil {
		return err
	}
	record.Fields["takeover_requests"] = takeover
	after, err := w.fanoutOwners(ctx)
	record.Fields["owners_after"] = after
	return err
}

// takeoverRequests is what each survivor of a kill relayed through its delay proxies in the
// takeover's window (killDeliveringReplica's takeover_requests).
type takeoverRequests struct {
	Replica  string         `json:"replica"`
	Requests []ProxyRequest `json:"requests"`
}

// recordTakeover has each running replica but target, the kill's, keep the requests through its
// delay proxies, and answers those survivors.
func (w *loadWorkload) recordTakeover(ctx context.Context, target string) ([]string, error) {
	var survivors []string
	for _, replica := range w.nativeReplicas() {
		if replica.InstanceID != target {
			survivors = append(survivors, replica.InstanceID)
		}
	}
	for _, id := range survivors {
		if _, err := w.replicaRequest(ctx, id, "record-requests"); err != nil {
			return nil, fmt.Errorf("load workload: fanoutproto %s: record-requests: %w", id, err)
		}
	}
	return survivors, nil
}

// takeTakeover takes each survivor's requests since recordTakeover.
func (w *loadWorkload) takeTakeover(ctx context.Context, survivors []string) ([]takeoverRequests, error) {
	takeover := make([]takeoverRequests, 0, len(survivors))
	for _, id := range survivors {
		answer, err := w.replicaRequest(ctx, id, "take-requests")
		if err != nil {
			return nil, fmt.Errorf("load workload: fanoutproto %s: take-requests: %w", id, err)
		}
		takeover = append(takeover, takeoverRequests{Replica: id, Requests: nonNilSlice(answer.Requests)})
	}
	return takeover, nil
}

// fanoutLivenessStream is topology.FanoutLivenessBucket's stream.
const fanoutLivenessStream = "KV_" + topology.FanoutLivenessBucket

// partitionRenewal is a partition's liveness key's newest revision, as the liveness stream's leader
// stored it, with the replica that wrote it, and the sequence of the partition's newest mailbox
// fence, 0 where it has none.
type partitionRenewal struct {
	at     time.Time
	holder string
	fence  uint64
}

// readPartitionRenewals reads each of partitions' liveness key and mailbox fence at the leaders of
// their streams. A partition whose key is gone, or holds a delete, has no renewal.
func readPartitionRenewals(ctx context.Context, liveness, mailboxes *bus.Client, partitions []uint32) (map[uint32]partitionRenewal, error) {
	renewals := map[uint32]partitionRenewal{}
	for _, p := range partitions {
		key, err := liveness.LastBySubject(ctx, fanoutLivenessStream, "$KV."+topology.FanoutLivenessBucket+"."+store.LivenessKey(p))
		if errors.Is(err, bus.ErrNoMessage) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("partition %d's liveness key: %w", p, err)
		}
		if len(key.Data) == 0 {
			continue
		}
		value, err := listenerwire.DecodeFanout[listenerwire.FanoutLiveness](key.Data)
		if err != nil {
			return nil, fmt.Errorf("partition %d's liveness key: %w", p, err)
		}
		renewal := partitionRenewal{at: key.Time.UTC(), holder: value.Holder}
		fence, err := mailboxes.LastBySubject(ctx, native.MailboxStream, native.MailboxFenceSubject(uint64(p)))
		switch {
		case errors.Is(err, bus.ErrNoMessage):
		case err != nil:
			return nil, fmt.Errorf("partition %d's mailbox fence: %w", p, err)
		default:
			renewal.fence = fence.Sequence
		}
		renewals[p] = renewal
	}
	return renewals, nil
}

// PartitionTakeover is one partition a native kill affected: its liveness key's last renewal before
// the kill and the replica that made it, its first copy after the kill, and the time between them,
// each null where the partition has none.
type PartitionTakeover struct {
	Partition   uint32     `json:"partition"`
	RenewedAt   *time.Time `json:"renewed_at"`
	RenewedBy   string     `json:"renewed_by"`
	FirstCopyAt *time.Time `json:"first_copy_at"`
	MS          *float64   `json:"ms"`
}

// partitionTakeovers measures each of partitions from its renewal to its first copy after killed,
// on the mailbox of any of its sessions, and answers the rows in the order of partitions and the
// longest time, nil where no partition has one.
func partitionTakeovers(ctx context.Context, mailboxes *bus.Client, partitions []uint32, renewals map[uint32]partitionRenewal, sessions map[uint32][]string, target string, killed time.Time) ([]PartitionTakeover, *float64, error) {
	rows := make([]PartitionTakeover, 0, len(partitions))
	var longest *float64
	for _, p := range partitions {
		row := PartitionTakeover{Partition: p}
		renewal, renewed := renewals[p]
		var dead uint64
		if renewed {
			row.RenewedAt, row.RenewedBy = &renewal.at, renewal.holder
			if renewal.holder == target {
				dead = renewal.fence
			}
		}
		first, err := firstCopyAfter(ctx, mailboxes, sessions[p], killed, dead)
		if err != nil {
			return nil, nil, fmt.Errorf("partition %d's first copy: %w", p, err)
		}
		if first != nil {
			at := first.Time.UTC()
			row.FirstCopyAt = &at
			if renewed {
				row.MS = new(float64(at.Sub(renewal.at)) / float64(time.Millisecond))
				if longest == nil || *row.MS > *longest {
					longest = row.MS
				}
			}
		}
		rows = append(rows, row)
	}
	return rows, longest, nil
}

// firstCopyAfter is the first copy the mailbox stream stored after killed on a mailbox of any of
// sessions, nil for none. A marker names no source, so it is no copy; and a copy under the mailbox
// fence dead, the killed owner's, was sent before the kill and stored after it, so it is not the
// takeover's.
func firstCopyAfter(ctx context.Context, mailboxes *bus.Client, sessions []string, killed time.Time, dead uint64) (*bus.SubjectMessage, error) {
	var first *bus.SubjectMessage
	for _, sid := range sessions {
		filter := native.SessionMailboxPrefix + sid + ".>"
		msg, err := mailboxes.NextBySubjectSince(ctx, native.MailboxStream, filter, killed)
		for ; err == nil && (first == nil || msg.Sequence < first.Sequence); msg, err = mailboxes.NextBySubject(ctx, native.MailboxStream, filter, msg.Sequence+1) {
			header := nats.Header(msg.Header)
			if header.Get(native.HeaderSourceSeq) != "" && (dead == 0 || header.Get(native.HeaderNatsExpectedLastSubjectSequence) != native.FormatSequence(dead)) {
				first = &msg
				break
			}
		}
		if err != nil && !errors.Is(err, bus.ErrNoMessage) {
			return nil, err
		}
	}
	return first, nil
}

// reconnectAll is reconnect_all on a native run: every session's live subjects close at once, then
// each reconnects and reads its mailbox from its position to its captured tail, at most
// nativeMailboxReaders at once (ReconnectSession); a session is current again once its reconnect
// returned.
func (n *nativeEventContext) reconnectAll(ctx context.Context, e *EventContext, record *EventRecord) error {
	connections, ok := e.Sessions.(SessionConnections)
	if !ok {
		return errors.New("reconnect_all needs connection-only session moves")
	}
	specs := slices.Clone(e.SessionSpecs)
	for _, spec := range specs {
		if err := connections.DisconnectSession(ctx, spec.ID); err != nil {
			return err
		}
	}
	started := e.now()
	timings := make([]SessionTiming, len(specs))
	var errs []error
	var mu sync.Mutex
	next := make(chan int)
	var workers sync.WaitGroup
	for range min(nativeMailboxReaders, max(len(specs), 1)) {
		workers.Go(func() {
			for i := range next {
				err := connections.ReconnectSession(ctx, specs[i].ID)
				at := e.now()
				mu.Lock()
				timings[i].SessionID = specs[i].ID
				if err != nil {
					errs = append(errs, err)
				} else {
					timings[i].ObservedAt, timings[i].MS = &at, new(float64(at.Sub(started))/float64(time.Millisecond))
				}
				mu.Unlock()
			}
		})
	}
	for i := range specs {
		next <- i
	}
	close(next)
	workers.Wait()
	for i := range timings {
		timings[i].EventStartedAt, timings[i].Phase = record.StartedAt, record.Phase
	}
	record.Observations = timings
	missing, samples := timingSamples(timings)
	record.Fields["sessions"], record.Fields["not_current"], record.Fields["current_again"] = len(specs), missing, latencySummary(samples)
	return errors.Join(errs...)
}

// nativePausedHolderWait is how long a native paused_former_holder waits after its pause before
// it reads whether another replica took the paused one's partitions over: past the 15 seconds in
// which a stopped replica's work resumes.
const nativePausedHolderWait = 30 * time.Second

// pauseFanoutHolder is paused_former_holder on a native run: fan-out's own former holder. Its first
// step reads the owner records, pauses (its supervisor's stop, SIGSTOP) the running replica that
// owns the most partitions, and stores marked direct messages to the sessions of those partitions;
// its second, nativePausedHolderWait later, reads the owners again, resumes the replica (its
// supervisor's continue, SIGCONT) and takes the marked messages as the stream stored them. The
// paused replica's writes after another took its partitions over must be refused by the copy and
// mailbox fences, with no copy lost or delivered twice: the step's accounting and the committed
// read show it.
func (w *loadWorkload) pauseFanoutHolder(sessions *workloadSessions) StoreFaultInjector {
	var target string
	var partitions []uint32
	resume := func(ctx context.Context) error {
		if target == "" {
			return nil
		}
		paused := target
		target = ""
		_, err := w.replicaRequest(ctx, paused, "continue")
		return err
	}
	return StoreFaultInjector{
		Steps: []StoreFaultStep{
			{Run: func(ctx context.Context, act *StoreFaultAct) error {
				owners, err := w.fanoutOwners(ctx)
				if err != nil {
					return err
				}
				byHolder := map[string][]uint32{}
				for p := range w.native.run.Setup.Partitions {
					holder := owners[store.OwnerKey(p)]
					byHolder[holder] = append(byHolder[holder], p)
				}
				for _, replica := range w.nativeReplicas() {
					if len(byHolder[replica.InstanceID]) > len(partitions) {
						target, partitions = replica.InstanceID, byHolder[replica.InstanceID]
					}
				}
				if target == "" {
					return errors.New("paused_former_holder: no running fanoutproto replica owns a partition")
				}
				slices.Sort(partitions)
				act.Target, act.Marker = target, w.faultMarker("paused_former_holder", act.ActedAt)
				if act.Fence, err = w.drainStream(ctx); err != nil {
					return err
				}
				sessions.mu.Lock()
				var recipients []string
				for id := range sessions.specs {
					if slices.Contains(partitions, native.FanoutPartition(id, w.native.run.Setup.Partitions)) && !strings.HasPrefix(id, nativeAbsentPrefix) {
						recipients = append(recipients, id)
					}
				}
				sessions.mu.Unlock()
				if len(recipients) == 0 {
					return fmt.Errorf("paused_former_holder: no running session lies in a partition of %s", target)
				}
				slices.Sort(recipients)
				if _, err := w.replicaRequest(ctx, target, "stop"); err != nil {
					return err
				}
				act.DisconnectedAt = new(time.Now().UTC())
				w.native.markFault("paused_former_holder", *act.DisconnectedAt)
				for i := range faultMessages {
					sid := recipients[i%len(recipients)]
					subject := contracts.AgentSubject(workloadProject, sid)
					envelope := listenerwire.Envelope{EventID: fmt.Sprintf("%s-%d", act.Marker, i), Source: "agent", Topic: subject, PayloadSummary: fmt.Sprintf("%s %d", act.Marker, i)}
					err := w.publishStored(ctx, subject, workloadRaw(envelope))
					act.Sends = append(act.Sends, faultSend("harness", subject, err, time.Now().UTC()))
				}
				return nil
			}},
			{After: nativePausedHolderWait, Run: func(ctx context.Context, act *StoreFaultAct) error {
				owners, err := w.fanoutOwners(ctx)
				if err != nil {
					return errors.Join(err, resume(ctx))
				}
				var kept []uint32
				for _, p := range partitions {
					if owners[store.OwnerKey(p)] == act.Target {
						kept = append(kept, p)
					}
				}
				if err := resume(ctx); err != nil {
					return err
				}
				act.ReconnectedAt = new(time.Now().UTC())
				if act.Stored, err = w.markedMessages(ctx, act.Fence, act.Marker, func(subject string) bool {
					return strings.HasPrefix(subject, contracts.AgentTopicPrefix+workloadProject+".")
				}); err != nil {
					return err
				}
				if len(kept) > 0 {
					return fmt.Errorf("paused_former_holder: partitions %v of the paused %s were not taken over within %s", kept, act.Target, nativePausedHolderWait)
				}
				return nil
			}},
		},
		Committed: w.committedRead(false),
		Restore:   func(ctx context.Context, _ StoreFaultAct) error { return resume(ctx) },
	}
}

// profilesFile is the profiles file the run's steps resolve against again: a native run's staged
// measured file, and the committed one for a run on the listener.
func (w *loadWorkload) profilesFile() (*ProfilesFile, error) {
	if m := w.oc.Run.Run.MeasuredProfiles; w.native != nil && m != nil {
		return LoadProfiles([]byte(m.Content))
	}
	return committedProfiles()
}
