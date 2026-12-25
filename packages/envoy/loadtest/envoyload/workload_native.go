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

// nativeAbsentPrefix begins the id of each absent session, which reads nothing
// (nativeAbsentSessionID).
const nativeAbsentPrefix = "load-absent-"

func nativeAbsentSessionID(n int) string { return fmt.Sprintf("%s%08d", nativeAbsentPrefix, n) }

// nativeNoRecipientProject is the project of direct mail drawn to no recipient: no context sees it.
const nativeNoRecipientProject = workloadProject + "R0"

// nativeContextProjects are the projects of a session's context k: the workload's, which every
// message of the session is under, and for each context after the first a project of its own that
// no message is under, since a context's id is its session's and its scope's projects
// (native.ContextID), so two contexts of one session with one scope would be one context.
func nativeContextProjects(k int) []string {
	if k == 0 {
		return []string{workloadProject}
	}
	return []string{workloadProject, workloadProject + "C" + strconv.Itoa(k)}
}

// nativeFanoutProjects are the projects of every context a session can hold under contextCap, each
// once: the projects fan-out starts with and the broker stand-in answers. The stand-in answers each
// as it answers the workload's, so no context's eligibility differs from its session's first.
func nativeFanoutProjects(contextCap int) []string {
	var projects []string
	for k := range max(contextCap, 1) {
		for _, project := range nativeContextProjects(k) {
			if !slices.Contains(projects, project) {
				projects = append(projects, project)
			}
		}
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
	run        *EffectiveNative
	operators  map[string]nkeyUser
	writer     nkeyUser
	fanout     nkeyUser
	sessions   map[string]nkeyUser
	accounts   string
	ledger     *nativeLedger
	storeConns map[string]*nats.Conn
	// trace is the run's trace of every request fan-out's replicas send (startRequestTrace), nil
	// before their first start.
	trace *requestTrace
	// routeProxies is the route-proxies container's control directory, where the driver wrote every
	// server's route proxy file; empty where it wrote none.
	routeProxies string

	mu sync.Mutex
	// replicas are fanoutproto's replicas whose supervisors started their program, by instance id,
	// in start order; ended is each one's supervisor's answer to the term or kill that ended it.
	replicas []string
	ended    map[string]nodeAnswer
	// fault is when the harness killed or paused a replica in the current step, nil where it did
	// neither (recordContainerWindows).
	fault *nativeFault
	// plan is the current step's plan (planNative).
	plan *nativePlan
	// fill is the current step's fill_mailboxes event while its drain runs (takeFill).
	fill *nativeFill
	// margin is the run's raise_partition ladder from the margin phase's first step on.
	margin *nativeMargin
	// gauges are the 10-second samples of the absent sessions registered and of the contexts of
	// each live session.
	gauges []nativeGauge
	// traceOn is the decision trace a replica starts with, its phase's (switchDecisionTrace), and
	// traceSwitches each phase's switch so far.
	traceOn       bool
	traceSwitches []decisionTraceSwitch
	// fullStoreFrom is the start of the run's full-store phase, nil before it, and burst the
	// sequences of its burst's sources, which each later step's stored kinds read (readKinds).
	fullStoreFrom *time.Time
	burst         map[uint64]bool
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
// name, for the step's window after it (recordContainerWindows).
func (n *nativeWorkload) markFault(name string, at time.Time) {
	n.mu.Lock()
	n.fault = &nativeFault{name: name, at: at}
	n.mu.Unlock()
}

// newNativeWorkload is the native state of a run of driver native, nil for any other. Its replicas
// start with the first phase's decision trace.
func newNativeWorkload(eff *EffectiveRun) *nativeWorkload {
	if eff == nil || eff.Native == nil {
		return nil
	}
	n := &nativeWorkload{run: eff.Native, sessions: map[string]nkeyUser{}, ended: map[string]nodeAnswer{}}
	if len(eff.Phases) > 0 {
		n.traceOn = eff.Phases[0].DecisionTrace
	}
	return n
}

// nativeMaxima are the most sessions, absent sessions and GitHub audiences of every phase's
// profiles: the users and repositories the cluster and the broker stand-in hold from the start, a
// margin phase's audiences of partition 0 among them.
func nativeMaxima(phases []EffectivePhase, contextCap int) (sessions, absent int, repositories []string) {
	counts := map[int]bool{}
	margin := false
	for _, phase := range phases {
		margin = margin || phase.Margin != nil
		for _, profile := range phase.Profiles {
			sessions = max(sessions, int(math.Round(profile.Axes.LiveSessions.Value)))
			if a := profile.Axes.AbsentSessions; a != nil {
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
			if margin {
				repositories = append(repositories, nativeRaisedGitHubRepository(r, g))
			}
		}
	}
	return sessions, absent, repositories
}

// nativeGitHubRepository is GitHub audience g of recipient count r's repository, owner/name.
func nativeGitHubRepository(r, g int) string { return fmt.Sprintf("load/gh-r%d-g%d", r, g) }

// nativeRaisedGitHubRepository is the repository of GitHub audience g of recipient count r among
// partition 0's contexts alone, on a margin step.
func nativeRaisedGitHubRepository(r, g int) string {
	return fmt.Sprintf("load/gh-raised-r%d-g%d", r, g)
}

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
	if err != nil {
		return err
	}
	granted, subscribe := nativeaccounts.FanoutGrant(layout.Durables, layout.Partitions)
	rendered, grant := nativeaccounts.UserEntry(n.fanout.public, granted, subscribe), n.fanoutGrant()
	if count := strings.Count(accounts, rendered); count != 1 {
		return fmt.Errorf("native accounts: the rendered block holds fan-out's user %d times, not once with its grant, so the run cannot hold it to no delete of %s", count, bus.Stream)
	}
	n.accounts = strings.Replace(accounts, rendered, nativeaccounts.UserEntry(n.fanout.public, grant.Publish, grant.Subscribe), 1)
	return nil
}

// notificationsDelete is the JetStream API's delete of one message of ENVOY_NOTIFICATIONS.
const notificationsDelete = "$JS.API.STREAM.MSG.DELETE." + bus.Stream

// nativeGrant is a user's grant as the record keeps it.
type nativeGrant struct {
	Publish   []string `json:"publish"`
	Subscribe []string `json:"subscribe"`
}

// fanoutGrant is fan-out's grant in a native run: nativeaccounts.FanoutGrant's with no delete of
// ENVOY_NOTIFICATIONS, which the run's stream refuses (nativeNotificationsConfig); its delete of
// ENVOY_MAILBOXES, where it replaces its mailbox fences, stays.
func (n *nativeWorkload) fanoutGrant() nativeGrant {
	publish, subscribe := nativeaccounts.FanoutGrant(n.durables(), n.run.Setup.Partitions)
	return nativeGrant{Publish: slices.DeleteFunc(slices.Clone(publish), func(s string) bool { return s == notificationsDelete }), Subscribe: subscribe}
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

// provisionNative applies the fixed stores on their owning accounts before any program starts, and
// keeps for the record the setup, its changes, the configuration of the streams fan-out writes as
// their leaders answer it, and fan-out's grant.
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
	limits := NativeStreamLimits{Mailboxes: s.MailboxesMaxBytes, Notifications: s.NotificationsMaxBytes, Control: s.ControlMaxBytes}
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
	streams := map[string]any{}
	for _, stream := range fanoutStreams {
		js, err := jetstream.New(w.native.storeConnection(stream))
		if err != nil {
			return err
		}
		s, err := js.Stream(ctx, stream)
		if err != nil {
			return fmt.Errorf("load cluster: read %s's configuration: %w", stream, err)
		}
		streams[stream] = s.CachedInfo().Config
	}
	cluster["native_setup"] = w.native.setupRecord(limits, changes, streams)
	return nil
}

// setupRecord is the record's cluster.native_setup: the arm's layout and partitions, the projects
// fan-out starts with, the byte limits and changes the setup applied, the configuration of the
// streams fan-out writes as their leaders answered it, and fan-out's grant.
func (n *nativeWorkload) setupRecord(limits NativeStreamLimits, changes []reconcile.Change, streams map[string]any) map[string]any {
	return map[string]any{"layout": n.run.Setup.Layout, "partitions": n.run.Setup.Partitions, "projects": nativeFanoutProjects(n.run.Settings.ContextCap),
		"stream_limits": limits, "changes": changes, "streams": streams, "fanout_grant": n.fanoutGrant()}
}

// FanoutStreamRead is a stream fan-out writes as its leader answered STREAM.INFO at a native step's
// end (the record's phases[].fanout_streams) or at a margin rung's window's end: its stored bytes
// and messages, its byte limit and when it was read, or, where the read failed, its error and no
// value.
type FanoutStreamRead struct {
	Bytes    *uint64   `json:"bytes"`
	Messages *uint64   `json:"messages"`
	MaxBytes *int64    `json:"max_bytes"`
	ReadAt   time.Time `json:"read_at"`
	Error    *string   `json:"error,omitempty"`
}

// readFanoutStreams reads each stream fan-out writes at its leader through conn, its owning
// account's operator connection, keeping a read that failed with its error.
func readFanoutStreams(ctx context.Context, conn func(stream string) *nats.Conn) map[string]FanoutStreamRead {
	reads := make(map[string]FanoutStreamRead, len(fanoutStreams))
	for _, stream := range fanoutStreams {
		var info struct {
			Config struct {
				MaxBytes int64 `json:"max_bytes"`
			} `json:"config"`
			State struct {
				Bytes    uint64 `json:"bytes"`
				Messages uint64 `json:"messages"`
			} `json:"state"`
		}
		err := fmt.Errorf("no connection to %s's owning account", stream)
		if c := conn(stream); c != nil {
			err = nativeAPI(ctx, c, "$JS.API.STREAM.INFO."+stream, nil, &info)
		}
		read := FanoutStreamRead{ReadAt: time.Now().UTC()}
		if err != nil {
			text := err.Error()
			read.Error = &text
		} else {
			read.Bytes, read.Messages, read.MaxBytes = &info.State.Bytes, &info.State.Messages, &info.Config.MaxBytes
		}
		reads[stream] = read
	}
	return reads
}

// nativeFanoutEnv names the run's servers, fan-out's isolated account user, its holder, its
// projects, the broker stand-in as its Cipher and its Dispatch, its arm, the measured version's
// native inputs, and the decision trace of the phase it starts in.
func (w *loadWorkload) nativeFanoutEnv(instanceID string) (map[string]string, error) {
	seed := filepath.Join(w.oc.WorkDir, "fanout-credentials")
	if err := os.WriteFile(seed, []byte(w.native.fanout.seed), 0o600); err != nil {
		return nil, err
	}
	dispatchToken := filepath.Join(w.oc.WorkDir, "dispatch-bearer")
	if err := os.WriteFile(dispatchToken, []byte(w.apiToken), 0o600); err != nil {
		return nil, err
	}
	setup := w.native.run.Setup
	w.native.mu.Lock()
	trace := onOff(w.native.traceOn)
	w.native.mu.Unlock()
	env := map[string]string{
		"ENVOY_FANOUT_LAYOUT":              setup.Layout,
		"ENVOY_FANOUT_NATS_URLS":           strings.Join(w.nativeURLs(), ","),
		"ENVOY_FANOUT_CREDENTIALS_FILE":    seed,
		"ENVOY_FANOUT_HOLDER":              instanceID,
		"ENVOY_FANOUT_PARTITIONS":          strconv.FormatUint(uint64(setup.Partitions), 10),
		"ENVOY_FANOUT_PROJECTS":            strings.Join(nativeFanoutProjects(w.native.run.Settings.ContextCap), ","),
		"ENVOY_FANOUT_CIPHER_URL":          w.brokerURL,
		"ENVOY_FANOUT_CIPHER_TOKEN_FILE":   w.brokerFile,
		"ENVOY_FANOUT_DISPATCH_URL":        w.brokerURL,
		"ENVOY_FANOUT_DISPATCH_TOKEN_FILE": dispatchToken,
		fanoutDecisionTraceSetting:         trace,
	}
	maps.Copy(env, nativeInputEnv(w.native.run.Settings))
	return env, nil
}

// startNativeReplicas starts native_inputs.replicas of fanoutproto, fanoutproto-0 to N-1, each in
// a container of its own through that container's supervisor (startReplica), behind its delay
// proxies (replicaProxies), traces each slot's first acquisition (traceAcquisition), then stops
// native.stopped_replicas of them, the last started first, with SIGTERM and their exits awaited, so
// the phases run on the rest.
func (w *loadWorkload) startNativeReplicas(ctx context.Context) error {
	if err := w.startRequestTrace(ctx); err != nil {
		return err
	}
	start := w.native.trace.open(time.Time{})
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
	if err := w.traceAcquisition(ctx, start); err != nil {
		return err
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

// FanoutStart is a native run's trace of each slot's first acquisition (the record's
// cluster.fanout_start): when every slot of the arm, each partition and on the read-once arm the
// router, held its owner key, its copy fence and a partition's mailbox fence, null where the ready
// timeout passed first, with what it still lacked then; the owner keys as last read; and each
// replica's requests from its program's first start until then.
type FanoutStart struct {
	AcquiredAt *time.Time         `json:"acquired_at"`
	Missing    []string           `json:"missing"`
	Owners     map[string]string  `json:"owners"`
	Requests   []takeoverRequests `json:"requests"`
}

// fanoutStart is the record's trace of the run's start, nil before traceAcquisition.
func (w *loadWorkload) fanoutStart() *FanoutStart {
	w.recordMu.Lock()
	defer w.recordMu.Unlock()
	start, _ := w.cluster["fanout_start"].(*FanoutStart)
	return start
}

// acquisitionMissing is each owner key and fence of the arm's slots that the stores lack.
func (w *loadWorkload) acquisitionMissing(ctx context.Context) ([]string, map[string]string, error) {
	owners, err := w.fanoutOwners(ctx)
	if err != nil {
		return nil, nil, err
	}
	slots := make([]uint32, 0, w.native.run.Setup.Partitions+1)
	for p := range w.native.run.Setup.Partitions {
		slots = append(slots, p)
	}
	if w.native.run.Setup.Layout == NativeLayoutRouter {
		slots = append(slots, store.RouterSlot)
	}
	notifications, mailboxes := &bus.Client{Conn: w.native.storeConnection(bus.Stream)}, &bus.Client{Conn: w.native.storeConnection(native.MailboxStream)}
	var missing []string
	for _, slot := range slots {
		if owners[store.OwnerKey(slot)] == "" {
			missing = append(missing, store.OwnerKey(slot))
		}
		fences := []struct {
			client *bus.Client
			stream string
			fence  string
		}{{notifications, bus.Stream, native.CopyFencePrefix + store.LivenessKey(slot)}}
		if slot != store.RouterSlot {
			fences = append(fences, struct {
				client *bus.Client
				stream string
				fence  string
			}{mailboxes, native.MailboxStream, native.MailboxFenceSubject(uint64(slot))})
		}
		for _, f := range fences {
			switch _, err := f.client.LastBySubject(ctx, f.stream, f.fence); {
			case errors.Is(err, bus.ErrNoMessage):
				missing = append(missing, f.fence)
			case err != nil:
				return nil, nil, fmt.Errorf("%s's fence %s: %w", f.stream, f.fence, err)
			}
		}
	}
	return missing, owners, nil
}

// traceAcquisition waits, within the ready timeout, until every slot of the arm holds its owner
// key and its fences, then takes each started replica's requests into the run's trace and puts
// those of window, opened before the first start, into the record (FanoutStart). Past the timeout
// it records what it read and kept and fails naming each key and fence still missing.
func (w *loadWorkload) traceAcquisition(ctx context.Context, window *traceWindow) error {
	readCtx, cancel := context.WithTimeout(ctx, w.opts.ReadyTimeout)
	defer cancel()
	start := &FanoutStart{}
	var readErr error
	for {
		missing, owners, err := w.acquisitionMissing(readCtx)
		if readErr = err; err == nil {
			start.Missing, start.Owners = missing, owners
			if len(missing) == 0 {
				start.AcquiredAt = new(time.Now().UTC())
				break
			}
		}
		if err := workloadSleep(readCtx, 200*time.Millisecond); err != nil {
			break
		}
	}
	requests, takeErr := w.takeWindow(ctx, window, w.startedReplicas())
	start.Missing, start.Requests = nonNilSlice(start.Missing), requests
	w.recordMu.Lock()
	w.cluster["fanout_start"] = start
	w.recordMu.Unlock()
	if start.AcquiredAt == nil {
		return errors.Join(fmt.Errorf("load workload: within the ready timeout fan-out's start acquired no %s (%v)", strings.Join(start.Missing, ", "), readErr), takeErr)
	}
	return takeErr
}

// replicaProxyBasePort is the first loopback port of the replicas' delay proxies: replica i's
// proxy to server j listens on replicaProxyBasePort + 10i + j, since every replica's container
// shares the driver's pod's network.
const replicaProxyBasePort = 24220

// replicaProxies is replica i's proxy file, a proxy to each server that adds no delay and keeps
// every request from the program's first start for the run's trace (startRequestTrace), and the
// URLs its program dials, one for each proxy.
func (w *loadWorkload) replicaProxies(i int) (replicaProxyConfig, []string) {
	config := replicaProxyConfig{Record: true}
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

// fanoutCountMaxima are the per-partition maps of fanoutproto's counts line the record keeps, each
// as cluster.fanout_<key>.
var fanoutCountMaxima = []string{"max_unsettled", "max_commits_per_second", "max_live_nonces", "max_nonce_markers"}

// fanoutMaxima is, for each key of fanoutCountMaxima and each partition that key's map names in a
// counts line of logs, the largest value any line reported for it; a key no line names has nil.
func fanoutMaxima(logs ...[]byte) map[string]map[string]float64 {
	largest := make(map[string]map[string]float64, len(fanoutCountMaxima))
	for _, key := range fanoutCountMaxima {
		largest[key] = nil
	}
	for _, log := range logs {
		for line := range bytes.Lines(log) {
			var counts map[string]json.RawMessage
			var msg string
			if json.Unmarshal(line, &counts) != nil || json.Unmarshal(counts["msg"], &msg) != nil || msg != fanoutCountsLine {
				continue
			}
			for _, key := range fanoutCountMaxima {
				var values map[string]float64
				if json.Unmarshal(counts[key], &values) != nil {
					continue
				}
				for p, n := range values {
					if largest[key] == nil {
						largest[key] = map[string]float64{}
					}
					if current, ok := largest[key][p]; !ok || n > current {
						largest[key][p] = n
					}
				}
			}
		}
	}
	return largest
}

// recordFanoutMaxima puts into the record's cluster section each partition's largest value of each
// of fanoutCountMaxima any replica's log reported (fanoutMaxima), null where none did.
func (w *loadWorkload) recordFanoutMaxima() []FailureRecord {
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
		for key, largest := range fanoutMaxima(logs...) {
			w.cluster["fanout_"+key] = largest
		}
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

// recordContainerWindows adds to each replica's container, each NATS server's and the
// route-proxies container, the windows of a step of phase that ends at ended: its steady window from
// rampEnd, and, where the harness killed or paused a replica in the step, the rest of the step from
// that moment.
func (w *loadWorkload) recordContainerWindows(phase string, step int, rampEnd, ended time.Time) {
	w.native.mu.Lock()
	fault := w.native.fault
	w.native.fault = nil
	w.native.mu.Unlock()
	w.sampleMu.Lock()
	defer w.sampleMu.Unlock()
	faulted := fault != nil && !fault.at.After(ended)
	for _, id := range w.startedReplicas() {
		resource := w.resources[id]
		if resource == nil || resource.ReplicaContainer == nil {
			continue
		}
		samples := w.replicaSamples[id]
		windows := []ReplicaWindow{replicaWindow(phase, step, replicaWindowSteady, nil, rampEnd, ended, samples)}
		if faulted {
			windows = append(windows, replicaWindow(phase, step, replicaWindowAfterFault, &fault.name, fault.at, ended, samples))
		}
		resource.ReplicaContainer.Windows = append(resource.ReplicaContainer.Windows, windows...)
	}
	for name, samples := range w.natsSamples {
		resource := w.resources[name]
		if resource == nil || resource.Container == nil {
			continue
		}
		windows := []ReplicaWindow{replicaWindow(phase, step, replicaWindowSteady, nil, rampEnd, ended, samples)}
		if faulted {
			windows = append(windows, replicaWindow(phase, step, replicaWindowAfterFault, &fault.name, fault.at, ended, samples))
		}
		resource.Container.Windows = append(resource.Container.Windows, windows...)
	}
	if resource := w.resources[routeProxiesContainer]; resource != nil && resource.ProxyContainer != nil {
		windows := []ProxyWindow{proxyWindow(phase, step, replicaWindowSteady, nil, rampEnd, ended, w.proxySamples)}
		if faulted {
			windows = append(windows, proxyWindow(phase, step, replicaWindowAfterFault, &fault.name, fault.at, ended, w.proxySamples))
		}
		resource.ProxyContainer.Windows = append(resource.ProxyContainer.Windows, windows...)
	}
}

// proxyWindow is a window of kind of a step of phase over the route-proxies container's samples in
// [from, to], as replicaWindow reads a replica's, with the CPU its cgroup used and its proxies' spin
// from the first of them to the last.
func proxyWindow(phase string, step int, kind string, fault *string, from, to time.Time, samples []proxySample) ProxyWindow {
	var in []replicaSample
	var first, last *proxySample
	for i := range samples {
		s := &samples[i]
		if s.at.Before(from) || s.at.After(to) {
			continue
		}
		in = append(in, s.replicaSample)
		if first == nil {
			first = s
		}
		last = s
	}
	window := ProxyWindow{ReplicaWindow: replicaWindow(phase, step, kind, fault, from, to, in)}
	if first != last {
		window.CPUUsageUsec, window.ProxySpinNS = new(last.usage-first.usage), new(last.spin-first.spin)
	}
	return window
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
// absent sessions, and the subject of each message of the schedule.
type nativePlan struct {
	contexts map[string][]SessionContext
	absent   []string
	// routed are the subjects of the step's routed messages, each once, in schedule order: the
	// subjects a full-store burst takes in turn (fullStore).
	routed []string
	// raised are, on a margin step, the subject of each routed message with recipients again, in
	// schedule order and as often as the schedule draws it, each on an audience of partition 0's
	// contexts alone: the subjects the margin ladder takes in turn, so its added sources keep the
	// profile's family mix and recipient-count histogram. capped are those whose recipient count
	// was more than partition 0 holds for its class, and so is what it holds.
	raised []string
	capped map[string]bool
}

// marginSubjects are the subjects the margin ladder draws its added sources from, in turn.
func (p *nativePlan) marginSubjects() []string { return p.raised }

// planNative lays out schedule's step in whole sessions, as production's histogram counts each
// message's recipient sessions and every context of a recipient session takes the message: a draw
// of r is r sessions, each with all its contexts. Every context sees the workload's project; the
// session universe is the schedule's sessions, then the absent sessions. Each message of family F
// goes, by F's class (profiles_native.go): for a topic family, on an audience subject that every
// context of exactly r sessions follows, one of nativeAudienceGroups audiences of (F, r) in turn,
// each starting at its own place in the universe; for GitHub, on an audience repository's event
// that every context of exactly r sessions follows, whose repository the broker stand-in answers
// for the workload's project; for direct mail and a sender notice, whose subject names one
// session, to a live session in turn, under the workload's project where r is 1 and under one no
// context sees where r is 0; for any other family, on a subject of its own with no recipient. It
// refuses a draw no layout can meet, naming it: more sessions than the step holds, or a direct
// family's draw of more than one. With raise, the count of partitions on a margin step, each routed
// message's draw of r recipients also gets an audience of partition 0's sessions alone
// (nativePlan.raised), r capped at the sessions partition 0 holds; a session's contexts all share
// its partition.
func planNative(schedule *Schedule, raise uint32) (*nativePlan, error) {
	plan := &nativePlan{contexts: map[string][]SessionContext{}}
	var universe, live []string
	add := func(sid string, count int) {
		contexts := make([]SessionContext, max(count, 1))
		for k := range contexts {
			contexts[k] = SessionContext{Projects: nativeContextProjects(k)}
		}
		plan.contexts[sid] = contexts
		universe = append(universe, sid)
	}
	for _, session := range schedule.Sessions {
		sid := scheduleSessionID(session.ID)
		add(sid, session.Contexts)
		live = append(live, sid)
	}
	for n, count := range schedule.AbsentSessions {
		sid := nativeAbsentSessionID(n + 1)
		plan.absent = append(plan.absent, sid)
		add(sid, count)
	}
	slices.Sort(live)
	follow := func(sid, subject string) {
		for k := range plan.contexts[sid] {
			c := &plan.contexts[sid][k]
			if !slices.Contains(c.Follows, subject) {
				c.Follows = append(c.Follows, subject)
			}
		}
	}
	draw := func(sessions []string, key string, r, g int, follows string) {
		if r == 0 {
			return
		}
		start := (g*len(sessions)/nativeAudienceGroups + int(fnvString(key))) % len(sessions)
		for j := range r {
			follow(sessions[(start+j)%len(sessions)], follows)
		}
	}
	audience := func(family string, r, g int, follows string) error {
		if r > len(universe) {
			return fmt.Errorf("native plan: %s draws %d recipient sessions, and the step holds %d sessions", family, r, len(universe))
		}
		draw(universe, family+"/"+strconv.Itoa(r), r, g, follows)
		return nil
	}
	// raised is partition 0's sessions on a margin step, and raisedLive its live ones.
	var raised, raisedLive []string
	if raise > 0 {
		plan.capped = map[string]bool{}
		for _, sid := range universe {
			if native.FanoutPartition(sid, raise) == marginRaised {
				raised = append(raised, sid)
			}
		}
		for _, sid := range live {
			if native.FanoutPartition(sid, raise) == marginRaised {
				raisedLive = append(raisedLive, sid)
			}
		}
		if len(raisedLive) == 0 {
			return nil, fmt.Errorf("native plan: partition %d holds no session of the step, so the margin ladder can add no source for it", marginRaised)
		}
	}
	raisedAudience := func(family string, r, g int, follows string) {
		draw(raised, family+"/raised/"+strconv.Itoa(r), min(r, len(raised)), g, follows)
	}
	raisedNext := 0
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
			if raise > 0 && r > 0 {
				owner, name, _ := strings.Cut(nativeRaisedGitHubRepository(r, g), "/")
				prefix := contracts.GithubTopicPrefix + owner + "." + name + "."
				raisedAudience(m.Family, r, g, prefix+">")
				plan.raised = append(plan.raised, prefix+"push")
				plan.capped[prefix+"push"] = r > len(raised)
			}
		case slices.Contains(nativeTopicFamilies, m.Family):
			m.Subject = nativeTopicSubject(m.Family, fmt.Sprintf("load-r%d-g%d", r, g))
			if err := audience(m.Family, r, g, m.Subject); err != nil {
				return nil, err
			}
			if raise > 0 && r > 0 {
				subject := nativeTopicSubject(m.Family, fmt.Sprintf("load-raised-r%d-g%d", r, g))
				raisedAudience(m.Family, r, g, subject)
				plan.raised = append(plan.raised, subject)
				plan.capped[subject] = r > len(raised)
			}
		default:
			if r > 1 {
				return nil, fmt.Errorf("native plan: %s draws %d recipient sessions, and its subject names one session", m.Family, r)
			}
			if len(live) == 0 {
				return nil, fmt.Errorf("native plan: %s draws a message to a session, and the step holds no live session", m.Family)
			}
			m.Subject = nativeDirectSubject(m.Family, r, live[next[r]%len(live)])
			next[r]++
			if raise > 0 && r > 0 {
				plan.raised = append(plan.raised, nativeDirectSubject(m.Family, r, raisedLive[raisedNext%len(raisedLive)]))
				raisedNext++
			}
		}
	}
	seen := map[string]bool{}
	for _, m := range schedule.Messages {
		if m.FamilyRecipients != nil && nativeRoutedFamily(m.Family) && !seen[m.Subject] {
			seen[m.Subject] = true
			plan.routed = append(plan.routed, m.Subject)
		}
	}
	return plan, nil
}

// nativeTopicSubject is topic family's audience subject named token, of no project.
func nativeTopicSubject(family, token string) string {
	switch family {
	case "dispatch":
		return bus.DispatchTopicPrefix + "server.load." + token
	case "legion":
		return contracts.LegionNoticeTopicPrefix + token
	}
	return "notifications." + family + ".load." + token
}

// nativeDirectSubject is direct mail, for family agent, or a sender notice, for envoy_kept, to
// session sid: under the workload's project, which every context of it sees, where r is 1, and
// under nativeNoRecipientProject where r is 0.
func nativeDirectSubject(family string, r int, sid string) string {
	project := workloadProject
	if r == 0 {
		project = nativeNoRecipientProject
	}
	if family == "agent" {
		return contracts.AgentSubject(project, sid)
	}
	return bus.KeptTopicPrefix + "session." + project + "." + sid
}

// nativeUnroutedSubject is a subject of family fan-out copies to no context, one the run's
// ENVOY_NOTIFICATIONS stores (nativeNotificationsConfig). The stream carries the exception lanes of
// direct mail and of team topics alone, so an exception reports a team topic's delivery; any other
// family goes on the harness's own lane.
func nativeUnroutedSubject(family, id string) string {
	switch family {
	case "envoy_exceptions":
		return bus.ExceptionTopicPrefix + "notifications.team.load." + id
	case "envoy_resume":
		return bus.SessionResumeSubjectPrefix + "load." + id
	case "envoy_takeover":
		return bus.TakeoverSubjectPrefix + "load." + id
	}
	return "notifications.load.other." + id
}

// nativeSource is the envelope a native run stores on subject as a source of ENVOY_NOTIFICATIONS,
// under id, with summary. A GitHub event is the edge listener's envelope of a push to the
// repository subject names (contracts.GithubEnvelope), on subject: fan-out reads a GitHub event's
// repository from its payload alone (githubevent.Repository), and the ledger from its subject. Any
// other is the workload's own envelope from the agent source.
func nativeSource(id, subject, summary string) listenerwire.Envelope {
	if bus.SubjectFamily(subject) == nativeGitHubFamily {
		_, repository, _ := contracts.SubjectProject(subject)
		envelope := contracts.GithubEnvelope(contracts.GithubEnvelopeInput{Event: "push", Delivery: id, EventID: id, TraceID: id,
			Body: map[string]any{"ref": "refs/heads/main", "repository": map[string]any{"full_name": repository}}})
		envelope.Topic, envelope.PayloadSummary = subject, summary
		return envelope
	}
	return listenerwire.Envelope{EventID: id, TraceID: id, Source: "agent", SourceEventID: id,
		Topic: subject, DedupeKey: id, IssuedAt: time.Now().UnixMilli(), PayloadSummary: summary}
}

// nativeLoadSummary is the summary of each source a native step's schedule stores.
const nativeLoadSummary = "Load workload"

// source is nativeSource padded so that the data the stream stores, its JSON, is as long as its
// family's body (EffectiveNative.BodyBytes); a family with no body stores it as it is. It refuses
// a source already longer than its family's body.
func (n *nativeWorkload) source(id, subject, summary string) (listenerwire.Envelope, error) {
	envelope := nativeSource(id, subject, summary)
	family := bus.SubjectFamily(subject)
	body, sized := n.run.BodyBytes[family]
	if !sized {
		return envelope, nil
	}
	size := len(workloadRaw(envelope))
	if size > body {
		return listenerwire.Envelope{}, fmt.Errorf("native source %s on %s: its envelope is %d bytes before padding, above the %s body of %d bytes", id, subject, size, family, body)
	}
	// Each "." is one byte of the JSON, and fan-out routes by no summary.
	envelope.PayloadSummary += strings.Repeat(".", body-size)
	return envelope, nil
}

// nativeSmallestSource is the data bytes of the smallest source of family a native run stores,
// before its padding: a step's first, of the shortest id and summary the run's sources take, on the
// family's shortest subject, that of an audience or a session of no recipient.
func nativeSmallestSource(family string) int {
	var subject string
	switch {
	case family == nativeGitHubFamily:
		owner, name, _ := strings.Cut(nativeGitHubRepository(0, 0), "/")
		subject = contracts.GithubTopicPrefix + owner + "." + name + ".push"
	case slices.Contains(nativeTopicFamilies, family):
		subject = nativeTopicSubject(family, "load-r0-g0")
	case slices.Contains(nativeSessionFamilies, family):
		subject = nativeDirectSubject(family, 1, scheduleSessionID(0))
	default:
		subject = nativeUnroutedSubject(family, "load-1")
	}
	return len(workloadRaw(nativeSource("load-1", subject, nativeLoadSummary)))
}

// fnvString is the 32-bit FNV-1a of s.
func fnvString(s string) uint32 {
	h := fnv.New32a()
	_, _ = h.Write([]byte(s))
	return h.Sum32()
}

// windowEligible is what the ledger gave each message a step stored in its steady window, by
// family: each message's eligible sessions, the distinct sessions of its recipient contexts, and
// the sum of each message's data bytes times its eligible sessions.
type windowEligible struct {
	recipients map[string][]int
	copied     map[string]int64
	sessions   map[string]bool
}

// add records message, whose eligible recipients are result.
func (e *windowEligible) add(message StoredMessage, result EligibleResult) {
	if e.recipients == nil {
		e.recipients, e.copied, e.sessions = map[string][]int{}, map[string]int64{}, map[string]bool{}
	}
	family := bus.SubjectFamily(message.Subject)
	clear(e.sessions)
	for _, r := range result.Recipients {
		if sid, ok := recipientSession(r); ok {
			e.sessions[sid] = true
		}
	}
	e.recipients[family] = append(e.recipients[family], len(e.sessions))
	e.copied[family] += int64(message.Bytes) * int64(len(e.sessions))
}

// nativeOffered is offered, a native step's measures, with the native path's own axes and the
// axes a native run does not offer named as such with their reasons, never as measured zeros:
// recipients_per_message_by_family from the eligible sessions the ledger gave each message stored
// in the window, by family, copied_body_bytes_per_s_by_family from each such message's data bytes
// times its eligible sessions over the window's seconds, and absent_sessions and
// contexts_per_session from the step's 10-second samples in the window.
func (w *loadWorkload) nativeOffered(offered OfferedMeasures, window windowEligible, start, end time.Time) map[string]any {
	if len(window.recipients) > 0 {
		offered.RecipientsPerMessageByFamily = map[string]OfferedHistogram{}
		for family, counts := range window.recipients {
			offered.RecipientsPerMessageByFamily[family] = offeredHistogram(counts)
		}
	}
	if seconds := end.Sub(start).Seconds(); len(window.copied) > 0 && seconds > 0 {
		offered.CopiedBodyBytesPerSByFamily = map[string]float64{}
		for family, copied := range window.copied {
			offered.CopiedBodyBytesPerSByFamily[family] = float64(copied) / seconds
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
		offered.AbsentSessions, offered.ContextsPerSession = new(absent/float64(samples)), new(contexts/float64(samples))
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

// nativeGauge records a 10-second sample of the step's contexts: the absent sessions the plan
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

// nativeStartConcurrency bounds how many of a native step's session starts, carries and stops run
// at once: its drops (dropConcurrency), its absent sessions' (startAbsent) and its schedule's
// (startConcurrency). On the deciding run's cluster a start of three contexts took 87 ms at the
// median and 107 ms at the 99th percentile one at a time, and its 2,169 scheduled sessions started
// at 41 a second four at a time (run load-p1-s20905-261225-041512-f2b6, its one-times step), so
// four left the cluster idle: at 32 a 101,080-session step starts in minutes, not hours.
const nativeStartConcurrency = 32

// nativeStartsPerSecond is the rate at which a native step starts or registers again its sessions,
// as a run's deadline reckons it (startAllowance): the 41 a second that four at a time reached on
// the deciding run's cluster (nativeStartConcurrency), which 32 at a time can only pass.
const nativeStartsPerSecond = 40

// nativeStarts is the native driver as a run's deadline reckons its starts: each session of a
// step, live and absent, starts or registers again, since a carried session's contexts follow the
// step's plan, and the step then waits for fan-out at most catchUpBound before its clock.
type nativeStarts struct{}

func (nativeStarts) stepStarts(_ *ResolvedProfile, p ResolvedProfile) int {
	live, absent := scheduleSessions(&p.Axes)
	return live + absent
}

func (nativeStarts) startsPerSecond() float64 { return nativeStartsPerSecond }

func (nativeStarts) clockWait() time.Duration { return catchUpBound }

// startAbsent starts each absent session of plan that does not run yet, and stops each running
// one plan no longer names, nativeStartConcurrency at a time; each reads nothing
// (AnswerPolicy.Absent), so each copy to it is retained, never received.
func (w *loadWorkload) startAbsent(ctx context.Context, sessions *workloadSessions, plan *nativePlan) error {
	named := make(map[string]bool, len(plan.absent))
	for _, id := range plan.absent {
		named[id] = true
	}
	var stale, absent []string
	sessions.mu.Lock()
	for id := range sessions.specs {
		if strings.HasPrefix(id, nativeAbsentPrefix) && !named[id] {
			stale = append(stale, id)
		}
	}
	for _, id := range plan.absent {
		if _, running := sessions.specs[id]; !running {
			absent = append(absent, id)
		}
	}
	sessions.mu.Unlock()
	w.progress.plan(len(absent), len(stale))
	if err := runBounded(ctx, len(stale), nativeStartConcurrency, func(i int) error {
		return sessions.StopSession(ctx, stale[i])
	}); err != nil {
		return err
	}
	return runBounded(ctx, len(absent), nativeStartConcurrency, func(i int) error {
		return sessions.StartSession(ctx, SessionSpec{ID: absent[i], Policy: AnswerPolicy{Absent: true}})
	})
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
func (w *loadWorkload) phaseOffered(start, end time.Time, window windowEligible) any {
	offered := w.tracker.MeasureSteadyWindow(start, end)
	if w.native == nil {
		return offered
	}
	return w.nativeOffered(offered, window, start, end)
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
// takes both, the partitions it affects, and the slots whose owner it kills: each partition the
// target owns, and the router's slot where it routes.
type nativeKill struct {
	target        string
	role          string
	heldOtherRole bool
	affected      []uint32
	killed        []uint32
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
		owned := owners[store.OwnerKey(p)] == kill.target
		if routes || owned {
			kill.affected = append(kill.affected, p)
		}
		if owned {
			kill.killed = append(kill.killed, p)
		}
	}
	if routes {
		kill.killed = append(kill.killed, store.RouterSlot)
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

// nativeEventContext is what a native run's makers read beyond EventContext's common fields: the
// step's own context, whose answers are the step's, when its ramp ends, once its schedule's clock
// has started, and what ends its schedule before its duration, as a margin ladder's stop does.
type nativeEventContext struct {
	work        *loadWorkload
	sessions    *workloadSessions
	stepCtx     context.Context
	rampEnd     time.Time
	endSchedule context.CancelFunc
}

// killDeliveringReplica is kill_delivering_replica on a native run, one of two named kills on the
// read-once arm by its parameter owner (killTargetOf). It reads the owner records just before the
// kill, opens a window of the run's trace on every other running replica's requests, sends the
// target SIGKILL and awaits its exit, then stores messages_after_move direct
// messages to the running sessions of the partitions it affects, in turn over the partitions, and
// records for each such session the time from the kill to its first frame of them (next_delivery),
// for each affected partition the earliest of its sessions' (partitions_resumed_ms, null for none)
// and its takeover (partitionTakeovers), the owners after, the role the target was taken for and
// whether it held the other, each survivor's requests from the kill to the end of that wait
// (takeover_requests), the takeover's, and each killed liveness key's report (killedKeys).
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
	var survivors []string
	for _, replica := range w.nativeReplicas() {
		if replica.InstanceID != target.InstanceID {
			survivors = append(survivors, replica.InstanceID)
		}
	}
	window := w.native.trace.open(e.now())
	defer w.native.trace.close(window, nil)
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
	liveness, mailboxes := &bus.Client{Conn: w.native.storeConnection(fanoutLivenessStream)}, &bus.Client{Conn: w.native.storeConnection(native.MailboxStream)}
	renewals, err := readRenewals(ctx, liveness, mailboxes, kill.killed)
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
	takeovers, longest, err := partitionTakeovers(ctx, mailboxes, partitions, renewals, mailboxesOf, kill.killed, killed)
	if err != nil {
		return err
	}
	record.Fields["partition_takeovers"], record.Fields["partition_takeover_max_ms"] = takeovers, longest
	takeover, err := w.takeWindow(ctx, window, survivors)
	if err != nil {
		return err
	}
	record.Fields["takeover_requests"], record.Fields["killed_keys"] = takeover, killedKeys(kill.killed, renewals, takeover, killed)
	after, err := w.fanoutOwners(ctx)
	record.Fields["owners_after"] = after
	return err
}

// takeoverRequests is what one replica relayed through its delay proxies in a window of the run's
// trace: a kill's survivor in the takeover's (killDeliveringReplica's takeover_requests), or each
// replica at the run's start (FanoutStart).
type takeoverRequests struct {
	Replica  string         `json:"replica"`
	Requests []ProxyRequest `json:"requests"`
}

// fanoutLivenessStream is topology.FanoutLivenessBucket's stream.
const fanoutLivenessStream = "KV_" + topology.FanoutLivenessBucket

// partitionRenewal is a slot's liveness key's newest revision, as the liveness stream's leader
// stored it, with the replica that wrote it, and the sequence of the partition's newest mailbox
// fence, 0 where it has none, as the router's slot never has.
type partitionRenewal struct {
	at     time.Time
	holder string
	fence  uint64
}

// readRenewals reads each of slots' liveness key and a partition's mailbox fence at the leaders of
// their streams. A slot whose key is gone, or holds a delete, has no renewal.
func readRenewals(ctx context.Context, liveness, mailboxes *bus.Client, slots []uint32) (map[uint32]partitionRenewal, error) {
	renewals := map[uint32]partitionRenewal{}
	for _, slot := range slots {
		key, err := liveness.LastBySubject(ctx, fanoutLivenessStream, livenessSubject(slot))
		if errors.Is(err, bus.ErrNoMessage) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %w", store.LivenessKey(slot), err)
		}
		if len(key.Data) == 0 {
			continue
		}
		value, err := listenerwire.DecodeFanout[listenerwire.FanoutLiveness](key.Data)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", store.LivenessKey(slot), err)
		}
		renewal := partitionRenewal{at: key.Time.UTC(), holder: value.Holder}
		if slot != store.RouterSlot {
			fence, err := mailboxes.LastBySubject(ctx, native.MailboxStream, native.MailboxFenceSubject(uint64(slot)))
			switch {
			case errors.Is(err, bus.ErrNoMessage):
			case err != nil:
				return nil, fmt.Errorf("partition %d's mailbox fence: %w", slot, err)
			default:
				renewal.fence = fence.Sequence
			}
		}
		renewals[slot] = renewal
	}
	return renewals, nil
}

// livenessSubject is slot's liveness key's subject on the liveness bucket's stream.
func livenessSubject(slot uint32) string {
	return "$KV." + topology.FanoutLivenessBucket + "." + store.LivenessKey(slot)
}

// PartitionTakeover is one partition a native kill affected: the liveness keys its first copy after
// the kill waits for, the latest last renewal among them before the kill and the replica that made
// it, its first copy after the kill, and the time between them, each null where the partition has
// none.
type PartitionTakeover struct {
	Partition   uint32     `json:"partition"`
	WaitsFor    []string   `json:"waits_for"`
	RenewedAt   *time.Time `json:"renewed_at"`
	RenewedBy   string     `json:"renewed_by"`
	FirstCopyAt *time.Time `json:"first_copy_at"`
	MS          *float64   `json:"ms"`
}

// partitionTakeovers measures each of partitions to its first copy after killed, on the mailbox of
// any of its sessions, from the latest renewal among the keys of the killed slots that copy waits
// for: its own where the kill took its owner, and the router's where the kill took the router, since
// no partition copies until a router is back. It answers the rows in the order of partitions and the
// longest time, nil where no partition has one.
func partitionTakeovers(ctx context.Context, mailboxes *bus.Client, partitions []uint32, renewals map[uint32]partitionRenewal, sessions map[uint32][]string, killedSlots []uint32, killed time.Time) ([]PartitionTakeover, *float64, error) {
	rows := make([]PartitionTakeover, 0, len(partitions))
	var longest *float64
	for _, p := range partitions {
		row := PartitionTakeover{Partition: p, WaitsFor: []string{}}
		var waits []uint32
		if slices.Contains(killedSlots, p) {
			waits = append(waits, p)
		}
		if slices.Contains(killedSlots, store.RouterSlot) {
			waits = append(waits, store.RouterSlot)
		}
		var latest *partitionRenewal
		for _, slot := range waits {
			row.WaitsFor = append(row.WaitsFor, store.LivenessKey(slot))
			if renewal, ok := renewals[slot]; ok && (latest == nil || renewal.at.After(latest.at)) {
				latest = &renewal
			}
		}
		if latest != nil {
			row.RenewedAt, row.RenewedBy = &latest.at, latest.holder
		}
		var dead uint64
		if slices.Contains(killedSlots, p) {
			dead = renewals[p].fence
		}
		first, err := firstCopyAfter(ctx, mailboxes, sessions[p], killed, dead)
		if err != nil {
			return nil, nil, fmt.Errorf("partition %d's first copy: %w", p, err)
		}
		if first != nil {
			at := first.Time.UTC()
			row.FirstCopyAt = &at
			if latest != nil {
				row.MS = new(float64(at.Sub(latest.at)) / float64(time.Millisecond))
				if longest == nil || *row.MS > *longest {
					longest = row.MS
				}
			}
		}
		rows = append(rows, row)
	}
	return rows, longest, nil
}

// KilledKey is a native kill's report of one liveness key whose holder it killed: its last renewal
// before the kill and the replica that made it, each survivor's first liveness read after the kill
// that found it gone, and the start of its takeover, a survivor's first request after the kill that
// reads or writes the slot's owner key, null where none came.
type KilledKey struct {
	Key               string        `json:"key"`
	RenewedAt         *time.Time    `json:"renewed_at"`
	RenewedBy         string        `json:"renewed_by"`
	FoundGone         []KeyGoneRead `json:"found_gone"`
	TakeoverStartedAt *time.Time    `json:"takeover_started_at"`
	TakenBy           string        `json:"taken_by"`
}

// KeyGoneRead is a survivor's liveness read that the server answered with no such key: when its
// proxy read the request and when the answer came.
type KeyGoneRead struct {
	Replica string     `json:"replica"`
	ReadAt  time.Time  `json:"read_at"`
	ReplyAt *time.Time `json:"reply_at"`
}

// killedKeys reports each of slots' liveness key (KilledKey) from renewals and the survivors'
// requests. A survivor reads a liveness key with a direct get of its subject, which the server
// answers 404 once the key aged out; the owner key's subject is the takeover's, whether a survivor
// reads it by direct get or writes it.
func killedKeys(slots []uint32, renewals map[uint32]partitionRenewal, survivors []takeoverRequests, killed time.Time) []KilledKey {
	keys := make([]KilledKey, 0, len(slots))
	for _, slot := range slots {
		key := KilledKey{Key: store.LivenessKey(slot), FoundGone: []KeyGoneRead{}}
		if renewal, ok := renewals[slot]; ok {
			key.RenewedAt, key.RenewedBy = &renewal.at, renewal.holder
		}
		livenessRead := "$JS.API.DIRECT.GET." + fanoutLivenessStream + "." + livenessSubject(slot)
		owner := "$KV." + topology.FanoutStateBucket + "." + store.OwnerKey(slot)
		for _, survivor := range survivors {
			found := false
			for _, r := range survivor.Requests {
				if r.ReadAt.Before(killed) {
					continue
				}
				if !found && r.Subject == livenessRead && r.ReplyStatus == "404" {
					found = true
					key.FoundGone = append(key.FoundGone, KeyGoneRead{Replica: survivor.Replica, ReadAt: r.ReadAt, ReplyAt: r.ReplyAt})
				}
				if (r.Subject == owner || strings.HasSuffix(r.Subject, "."+owner)) && (key.TakeoverStartedAt == nil || r.ReadAt.Before(*key.TakeoverStartedAt)) {
					key.TakeoverStartedAt, key.TakenBy = new(r.ReadAt), survivor.Replica
				}
			}
		}
		keys = append(keys, key)
	}
	return keys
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
