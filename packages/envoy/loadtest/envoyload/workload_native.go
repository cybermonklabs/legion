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
	"syscall"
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

// The native workload (README.md, "The native driver"): a run of driver native provisions the
// native path's two accounts (nativeaccounts), applies fan-out's stores and the arm's durables
// (ApplyNativeSetup), starts fanoutproto's replicas, stops native.stopped_replicas of them, and
// drives NativeSessions, whose contexts and messages a plan of each step lays out so that each
// message of a family reaches the recipients its histogram drew through that family's own
// routing class.

// nativeAudienceGroups is how many audiences of one family and recipient count a native step's
// messages take turns on, so that one count's messages spread over that many sets of contexts.
const nativeAudienceGroups = 8

// nativeResponseThreshold is the response threshold of the session account's imports, as catch-up
// deploys it (listenerwire.CatchupResponseThresholdDefaultMs).
const nativeResponseThreshold = listenerwire.CatchupResponseThresholdDefaultMs * time.Millisecond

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
	run      *EffectiveNative
	operator nkeyUser
	writer   nkeyUser
	fanout   nkeyUser
	sessions map[string]nkeyUser
	accounts string
	// repositories are the repositories the broker stand-in answers for the workload's project:
	// one for each GitHub audience a step can use.
	repositories []string
	ledger       *nativeLedger
	writerConn   *nats.Conn

	mu sync.Mutex
	// replicas are fanoutproto's running replicas, by instance id, in start order.
	replicas []string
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

// newNativeWorkload is the native state of a run of driver native, nil for any other.
func newNativeWorkload(eff *EffectiveRun) *nativeWorkload {
	if eff == nil || eff.Native == nil {
		return nil
	}
	return &nativeWorkload{run: eff.Native, sessions: map[string]nkeyUser{}}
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

// prepareUsers makes the native accounts' users: catch-up's fixed users, which the layout names
// and no program of the run connects as, the operator the harness reads and provisions as, the
// writer that stands in for catch-up's head writes and the session credentials' writes, fan-out's
// storage user, which its replicas share, with the arm's durables in its grant, and one session
// user for each session id. It renders the two accounts (nativeaccounts.Accounts).
func (n *nativeWorkload) prepareUsers(sessionIDs []string) error {
	users := map[string]*nkeyUser{"operator": &n.operator, "writer": &n.writer, "fanout": &n.fanout}
	for _, name := range slices.Sorted(maps.Keys(users)) {
		u, err := newNKeyUser()
		if err != nil {
			return err
		}
		*users[name] = u
	}
	fixed := make([]nkeyUser, 3)
	for i := range fixed {
		u, err := newNKeyUser()
		if err != nil {
			return err
		}
		fixed[i] = u
	}
	layout := nativeaccounts.Layout{ResponseThreshold: nativeResponseThreshold,
		Answerer: fixed[0].public, Storage: fixed[1].public, Ready: fixed[2].public,
		Operator: n.operator.public, Writer: n.writer.public}
	publish, subscribe := nativeaccounts.FanoutGrant(n.durables())
	layout.StoreUsers = []nativeaccounts.User{{NKey: n.fanout.public, Publish: publish, Subscribe: subscribe}}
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
		urls = append(urls, "nats://"+net.JoinHostPort("127.0.0.1", strconv.Itoa(server.ClientPort)))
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

// checkNATSVersion refuses to start the cluster when the nats-server the run fetched from the
// production image reports a version other than the run's -nats-version.
func (w *loadWorkload) checkNATSVersion(ctx context.Context) error {
	bin := filepath.Join(w.oc.WorkDir, "builds", programNATSServer)
	cmd := w.opts.Command(ctx, bin, "--version")
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("load cluster: %s --version: %w: %s", bin, err, bytes.TrimSpace(out.Bytes()))
	}
	reported := strings.TrimSpace(out.String())
	fields := strings.Fields(reported)
	if len(fields) == 0 {
		return fmt.Errorf("load cluster: %s --version reported nothing", bin)
	}
	got, want := strings.TrimPrefix(fields[len(fields)-1], "v"), strings.TrimPrefix(w.native.run.NATSVersion, "v")
	if got != want {
		return fmt.Errorf("load cluster: the production image's nats-server reports %q, not the run's -nats-version %s: the run does not start", reported, w.native.run.NATSVersion)
	}
	return nil
}

// provisionNative connects the harness as the store account's operator to the observer server,
// in place of its connection to the listener's account, and applies fan-out's stores, with the
// measured M of each reserved stream as its byte limit, the context records with their source and
// the arm's durables (ApplyNativeSetup), before any program starts. The writer's connection stands
// in for catch-up's writes.
func (w *loadWorkload) provisionNative(ctx context.Context, cluster map[string]any) error {
	server, err := w.server(w.oc.Run.Run.ObserverServer)
	if err != nil {
		return err
	}
	sign, err := w.native.operator.option()
	if err != nil {
		return err
	}
	conn, err := nats.Connect("nats://"+net.JoinHostPort("127.0.0.1", strconv.Itoa(server.ClientPort)), sign, nats.Name("harness-operator"), nats.Timeout(5*time.Second))
	if err != nil {
		return fmt.Errorf("load cluster: connect as the store account's operator: %w", err)
	}
	w.conn.Close()
	w.conn = conn
	// The cluster's JetStream may still elect its meta leader: the setup is applied again, as the
	// listener's stream is made again, until it answers or ctx ends.
	var changes []reconcile.Change
	s := w.native.run.Settings
	limits := NativeStreamLimits{Mailboxes: s.MailboxesHardLimit, Notifications: s.NotificationsHardLimit}
	for {
		attemptCtx, attemptCancel := context.WithTimeout(ctx, 30*time.Second)
		changes, err = ApplyNativeSetup(attemptCtx, conn, w.native.run.Setup, limits)
		attemptCancel()
		if err == nil {
			break
		}
		if sleepErr := workloadSleep(ctx, 200*time.Millisecond); sleepErr != nil {
			return fmt.Errorf("load cluster: the native setup: %w (last: %v)", sleepErr, err)
		}
	}
	cluster["native_setup"] = map[string]any{"layout": w.native.run.Setup.Layout, "partitions": w.native.run.Setup.Partitions,
		"hard_limits": limits, "clock_rate_error": s.ClockRateError, "changes": changes}
	w.native.writerConn, err = w.connectNative(w.native.writer, "harness-native-writer")
	return err
}

// nativeFanoutEnv is replica instanceID's settings: the run's resources (the store account's
// servers, fan-out's storage user, its holder name, the broker stand-in as Cipher), its arm, and
// the measured version's native inputs (nativeInputEnv).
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

// startNativeReplicas starts native_inputs.replicas of fanoutproto, fanoutproto-0 to N-1, each
// ready once it logs its start, then stops native.stopped_replicas of them, the last started
// first, with SIGTERM and their exits awaited, so the phases run on the rest.
func (w *loadWorkload) startNativeReplicas(ctx context.Context) error {
	program := RunProgram{Program: programFanout}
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
		env["HOME"] = w.home(generation)
		fields := map[string]any{"account": nativeaccounts.StoreAccount, "holder": generation.InstanceID, "connection_names": []string{}}
		if _, _, err := w.launch(ctx, program, generation, os.Environ(), env, fields, nil); err != nil {
			return err
		}
		w.native.mu.Lock()
		w.native.replicas = append(w.native.replicas, generation.InstanceID)
		w.native.mu.Unlock()
	}
	replicas := workloadReplicas{work: w}
	for range w.native.run.StoppedReplicas {
		w.native.mu.Lock()
		last := w.native.replicas[len(w.native.replicas)-1]
		w.native.replicas = w.native.replicas[:len(w.native.replicas)-1]
		w.native.mu.Unlock()
		replica := ReplicaProcess{InstanceID: last}
		if err := replicas.SIGTERM(ctx, replica); err != nil {
			return err
		}
		result, err := replicas.Wait(ctx, replica)
		if err != nil {
			return err
		}
		if err := w.emit(ctx, "replica_stopped", map[string]any{"instance_id": last, "at": time.Now().UTC(), "wait": result}); err != nil {
			return err
		}
	}
	return nil
}

// waitFanout waits until fanoutproto's replica instanceID logs its start ("fan-out prototype
// started"), within the ready timeout; a replica whose process ends first fails the wait.
func (w *loadWorkload) waitFanout(ctx context.Context, instanceID string) error {
	child := w.children[instanceID]
	reader, ok := w.oc.Recorder.Store.(ObjectReader)
	if child == nil || !ok {
		return fmt.Errorf("load workload: fanoutproto %s has no output to read its start from", instanceID)
	}
	readCtx, cancel := context.WithTimeout(ctx, w.opts.ReadyTimeout)
	defer cancel()
	for {
		var ended bool
		select {
		case <-child.Done():
			ended = true
		default:
		}
		data, err := child.Snapshot(readCtx, reader)
		for line := range bytes.Lines(data) {
			var started struct {
				Msg string `json:"msg"`
			}
			if json.Unmarshal(line, &started) == nil && started.Msg == "fan-out prototype started" {
				return nil
			}
		}
		switch {
		case err != nil:
			return fmt.Errorf("load workload: fanoutproto %s: %w", instanceID, err)
		case ended:
			return fmt.Errorf("load workload: fanoutproto %s ended before it started: %s", instanceID, workloadRaw(child.Output().WaitResult))
		}
		if err := workloadSleep(readCtx, 50*time.Millisecond); err != nil {
			return fmt.Errorf("load workload: fanoutproto %s logged no start within the ready timeout: %w", instanceID, err)
		}
	}
}

// nativeReplicas are fanoutproto's running replicas.
func (w *loadWorkload) nativeReplicas() []ReplicaProcess {
	w.native.mu.Lock()
	defer w.native.mu.Unlock()
	var replicas []ReplicaProcess
	for _, id := range w.native.replicas {
		child := w.children[id]
		if child == nil {
			continue
		}
		select {
		case <-child.Done():
			continue
		default:
		}
		replicas = append(replicas, ReplicaProcess{InstanceID: id})
	}
	return replicas
}

// newNativeDriver is the run's NativeSessions: each session's live connection signs as its own
// session user with its context's reply prefix, and the writer's connection stands in for the
// head writes and the session credentials' writes. The ledger takes each registration and
// retirement.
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
		Store: w.native.writerConn, Project: workloadProject,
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
	kv, err := w.js.KeyValue(ctx, topology.FanoutStateBucket)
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
// owner of the partitions of the recipients of the messages in flight, the default, or on the
// read-once arm the holder of owner.router.
const (
	killOwnerPartitions = "partitions"
	killOwnerRouter     = "router"
)

// killTarget is a native kill_delivering_replica's target, by the owner records read now: the
// holder of owner.router where owner is router; otherwise the running replica that owns the
// partitions of the most recipients of the messages in flight, or of the step's sessions where
// none is in flight. It answers the partitions the kill affects: every partition the target owns,
// and every partition where it holds owner.router, since a router's loss stops every partition's
// copying.
func (w *loadWorkload) killTarget(ctx context.Context, sessions *workloadSessions, owner string) (ReplicaProcess, []uint32, map[string]string, error) {
	owners, err := w.fanoutOwners(ctx)
	if err != nil {
		return ReplicaProcess{}, nil, nil, err
	}
	running := w.nativeReplicas()
	var target string
	if owner == killOwnerRouter {
		target = owners[store.OwnerKey(store.RouterSlot)]
	} else {
		weight := w.inFlightRecipients(sessions)
		if len(weight) == 0 {
			sessions.mu.Lock()
			for id := range sessions.specs {
				weight[id] = 1
			}
			sessions.mu.Unlock()
		}
		byHolder := map[string]int{}
		for sid, n := range weight {
			byHolder[w.partitionOwner(owners, sid)] += n
		}
		for _, replica := range running {
			if target == "" || byHolder[replica.InstanceID] > byHolder[target] {
				target = replica.InstanceID
			}
		}
		if byHolder[target] == 0 {
			target = ""
		}
	}
	if !slices.ContainsFunc(running, func(r ReplicaProcess) bool { return r.InstanceID == target }) {
		return ReplicaProcess{}, nil, owners, fmt.Errorf("kill_delivering_replica (owner %s): no running fanoutproto replica holds it (owners %v)", owner, owners)
	}
	var affected []uint32
	routes := owners[store.OwnerKey(store.RouterSlot)] == target
	for p := range w.native.run.Setup.Partitions {
		if routes || owners[store.OwnerKey(p)] == target {
			affected = append(affected, p)
		}
	}
	return ReplicaProcess{InstanceID: target}, affected, owners, nil
}

// nativeEventContext is what a native run's makers read beyond EventContext's common fields.
type nativeEventContext struct {
	work     *loadWorkload
	sessions *workloadSessions
}

// killDeliveringReplica is kill_delivering_replica on a native run, one of two named kills on the
// read-once arm by its parameter owner (killTarget). It reads the owner records just before the
// kill, sends the target SIGKILL and awaits its exit, then stores messages_after_move direct
// messages to the running sessions of the partitions it affects, in turn over the partitions, and
// records for each such session the time from the kill to its first frame of them (next_delivery),
// for each affected partition the earliest of its sessions' (partitions_resumed_ms, null for none),
// and the owners after.
func (n *nativeEventContext) killDeliveringReplica(ctx context.Context, e *EventContext, event ScheduledEvent, record *EventRecord) error {
	w := n.work
	owner := cmp.Or(eventString(event.Params, "owner"), killOwnerPartitions)
	record.Fields["owner"] = owner
	target, partitions, before, err := w.killTarget(ctx, n.sessions, owner)
	record.Fields["owners_before"] = before
	if err != nil {
		return err
	}
	count, err := eventCount(event.Params, "messages_after_move", 1)
	if err != nil {
		return err
	}
	byPartition := map[uint32][]string{}
	n.sessions.mu.Lock()
	for id := range n.sessions.specs {
		p := native.FanoutPartition(id, w.native.run.Setup.Partitions)
		if slices.Contains(partitions, p) && !strings.HasPrefix(id, nativeAbsentPrefix) {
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
	if err := e.runTerminationHooks(ctx, target, true); err != nil {
		return err
	}
	if err := e.ReplicaController.SIGKILL(ctx, target); err != nil {
		return err
	}
	killed := e.now().UTC()
	record.Fields["killed_at"] = killed
	e.evidence(record, "replica_kill", target.InstanceID)
	if err := e.recordWait(ctx, target, record); err != nil {
		return err
	}
	e.retire(target.InstanceID)
	w.native.mu.Lock()
	w.native.replicas = slices.DeleteFunc(w.native.replicas, func(id string) bool { return id == target.InstanceID })
	w.native.mu.Unlock()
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
	after, err := w.fanoutOwners(ctx)
	record.Fields["owners_after"] = after
	return err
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
// step reads the owner records, pauses (SIGSTOP) the running replica that owns the most
// partitions, and stores marked direct messages to the sessions of those partitions; its second,
// nativePausedHolderWait later, reads the owners again, resumes the replica (SIGCONT) and takes
// the marked messages as the stream stored them. The paused replica's writes after another took
// its partitions over must be refused by the copy and mailbox fences, with no copy lost or
// delivered twice: the step's accounting and the committed read show it.
func (w *loadWorkload) pauseFanoutHolder(sessions *workloadSessions) StoreFaultInjector {
	var target string
	var partitions []uint32
	resume := func() error {
		if target == "" {
			return nil
		}
		child := w.children[target]
		target = ""
		return child.Signal(syscall.SIGCONT)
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
				if err := w.children[target].Signal(syscall.SIGSTOP); err != nil {
					return err
				}
				act.DisconnectedAt = new(time.Now().UTC())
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
					return errors.Join(err, resume())
				}
				var kept []uint32
				for _, p := range partitions {
					if owners[store.OwnerKey(p)] == act.Target {
						kept = append(kept, p)
					}
				}
				if err := resume(); err != nil {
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
		Restore:   func(context.Context, StoreFaultAct) error { return resume() },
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
