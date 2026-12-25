package envoyload

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/githubevent"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// nativeStartTestSink is a listener that reads and drops whatever each connection sends.
func nativeStartTestSink(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				_, _ = io.Copy(io.Discard, conn)
			}()
		}
	}()
	return l.Addr().String()
}

// At a native run's start the driver waits until each slot of the arm, each partition and on the
// read-once arm the router, has its owner key and its fences, the copy fence and a partition's
// mailbox fence, and then takes the requests each replica's proxies kept from its program's first
// start, so the record traces each slot's first acquisition: the owner key's creation and the first
// fence installs. Past the ready timeout it fails naming each slot it still lacks, and the record
// holds what was read and kept.
func TestTheRunsStartTracesEachSlotsFirstAcquisition(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	_, url := testnats.Start(t)
	conn := testnats.Connect(t, url)
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	state, err := js.CreateKeyValue(ctx, jetstream.KeyValueConfig{Bucket: topology.FanoutStateBucket})
	if err != nil {
		t.Fatal(err)
	}
	for _, stream := range []jetstream.StreamConfig{
		{Name: native.MailboxStream, Subjects: []string{native.MailboxFencePrefix + ">"}},
		{Name: bus.Stream, Subjects: []string{native.CopyFencePrefix + ">"}},
	} {
		if _, err := js.CreateStream(ctx, stream); err != nil {
			t.Fatal(err)
		}
	}
	w := &loadWorkload{oc: &ObserverContext{WorkDir: t.TempDir()}, native: &nativeWorkload{run: &EffectiveNative{Setup: NativeSetup{Layout: NativeLayoutRouter, Partitions: 2},
		RouteRTT: nativeTestRouteRTT}, storeConns: map[string]*nats.Conn{}}}
	for _, account := range nativeaccounts.StoreAccounts {
		w.native.storeConns[account] = conn
	}
	w.opts.ReadyTimeout = 300 * time.Millisecond
	w.opts.Servers = []WorkloadServer{{Name: "nats-0"}}
	w.startNativeCluster()
	if err := w.startRequestTrace(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		w.native.trace.stop()
		<-w.native.trace.stopped
	})
	window := w.native.trace.open(time.Time{})
	sink := nativeStartTestSink(t)
	var programs sync.WaitGroup
	for i, id := range []string{"fanoutproto-0", "fanoutproto-1"} {
		dir := w.replicaControlDir(id)
		proxies, _ := w.replicaProxies(i)
		proxies.Routes[0].Listen, proxies.Routes[0].Target = freeLoopbackAddr(t), sink
		writeTestFiles(t, dir, map[string][]byte{"env": []byte(`{}`), "proxy.json": workloadRaw(proxies)})
		program := `exec 3<>/dev/tcp/` + strings.Replace(proxies.Routes[0].Listen, ":", "/", 1) + `; printf 'PUB $KV.envoy_fanout.` + store.OwnerKey(uint32(i)) + ` 0\r\n\r\n' >&3; sleep 30`
		s := &NodeSupervisor{Args: []string{"/bin/bash", "-c", program}, EnvFile: filepath.Join(dir, "env"), ProxyFile: filepath.Join(dir, "proxy.json"), Grace: time.Second}
		t.Cleanup(func() {
			_, _ = s.Shutdown(context.Background())
			s.closeProxies()
		})
		programs.Go(func() { _ = s.serveControl(ctx, dir, "", 10*time.Millisecond) })
		if _, err := w.replicaRequest(ctx, id, "start"); err != nil {
			t.Fatal(err)
		}
		w.native.replicas = append(w.native.replicas, id)
	}
	put := func(slot uint32, holder string) {
		value, err := listenerwire.EncodeFanout(listenerwire.FanoutOwner{Term: 1, Holder: holder, Phase: listenerwire.FanoutPhaseActive})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := state.Put(ctx, store.OwnerKey(slot), value); err != nil {
			t.Fatal(err)
		}
	}
	fence := func(subject string) {
		if _, err := js.Publish(ctx, subject, []byte("fence")); err != nil {
			t.Fatal(err)
		}
	}
	put(0, "fanoutproto-0")
	put(1, "fanoutproto-1")
	fence(native.CopyFenceSubject(0))
	fence(native.MailboxFenceSubject(0))
	fence(native.CopyFenceSubject(1))
	started, err := w.traceAcquisition(ctx, window, w.acquisitionMissing)
	if err == nil || !strings.Contains(err.Error(), native.MailboxFenceSubject(1)) || !strings.Contains(err.Error(), store.OwnerKey(store.RouterSlot)) ||
		strings.Contains(err.Error(), native.MailboxFenceSubject(0)) {
		t.Errorf("a start with no mailbox fence of partition 1 and no router answers %v, want a failure naming both alone", err)
	}
	if started == nil || started.AcquiredAt != nil || !slices.Contains(started.Missing, native.MailboxFenceSubject(1)) {
		t.Fatalf("the record of the failed start is %s, want what it lacks", workloadRaw(started))
	}
	kept := map[string][]string{}
	for _, r := range started.Requests {
		for _, request := range r.Requests {
			kept[r.Replica] = append(kept[r.Replica], request.Subject)
		}
	}
	for i, id := range []string{"fanoutproto-0", "fanoutproto-1"} {
		if want := "$KV.envoy_fanout." + store.OwnerKey(uint32(i)); !slices.Contains(kept[id], want) {
			t.Errorf("%s's trace is %v, want its program's first request %s", id, kept[id], want)
		}
	}
	put(store.RouterSlot, "fanoutproto-1")
	fence(native.CopyFencePrefix + "router")
	fence(native.MailboxFenceSubject(1))
	started, err = w.traceAcquisition(ctx, w.native.trace.open(time.Time{}), w.acquisitionMissing)
	if err != nil {
		t.Fatal(err)
	}
	if started == nil || started.AcquiredAt == nil || len(started.Missing) != 0 || started.Owners[store.OwnerKey(store.RouterSlot)] != "fanoutproto-1" {
		t.Fatalf("the record of the start is %s, want every slot acquired", workloadRaw(started))
	}
}

// Fan-out's user may delete from ENVOY_MAILBOXES, where it replaces its mailbox fences, and may
// not delete from ENVOY_NOTIFICATIONS, which refuses every delete and purge; the record keeps the
// grant fan-out ran with.
func TestFanOutsUserDeletesFromItsMailboxesAlone(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	n := newNativeWorkload(&EffectiveRun{Native: &EffectiveNative{Setup: NativeSetup{Layout: NativeLayoutScan, Partitions: 2}}})
	if err := n.prepareUsers(nil); err != nil {
		t.Fatal(err)
	}
	notificationsDelete, mailboxesDelete := "$JS.API.STREAM.MSG.DELETE."+bus.Stream, "$JS.API.STREAM.MSG.DELETE."+native.MailboxStream
	grant := n.fanoutGrant()
	if slices.Contains(grant.Publish, notificationsDelete) || !slices.Contains(grant.Publish, mailboxesDelete) {
		t.Errorf("fan-out's grant publishes %v, want %s and not %s", grant.Publish, mailboxesDelete, notificationsDelete)
	}
	workDir := t.TempDir()
	ports := authFreePorts(t, 4)
	config, err := RenderServerConfig(natsConfTemplate, ServerConfigOptions{ServerName: "nats-0", ClusterName: "envoy-load", ClientPort: ports[0],
		MonitorPort: ports[1], ProfPort: ports[2], ClusterPort: ports[3], StoreDir: filepath.Join(workDir, "store"),
		Routes: []string{"nats://127.0.0.1:" + strconv.Itoa(ports[3])}, NativeAccounts: n.accounts})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(workDir, "nats-0.conf")
	if err := os.WriteFile(path, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	authStartServer(t, path)
	sign, err := n.fanout.option()
	if err != nil {
		t.Fatal(err)
	}
	violations := make(chan string, 4)
	fanout, err := nats.Connect("nats://127.0.0.1:"+strconv.Itoa(ports[0]), sign, nats.CustomInboxPrefix(nativeaccounts.FanoutInboxPrefix), nats.NoReconnect(),
		nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) {
			if errors.Is(err, nats.ErrPermissionViolation) {
				violations <- err.Error()
			}
		}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(fanout.Close)
	// The server answers each publish in order, so a refusal of the mailbox delete, sent first,
	// would be the first refusal the handler sees.
	for _, subject := range []string{mailboxesDelete, notificationsDelete} {
		if err := fanout.Publish(subject, []byte(`{"seq":1}`)); err != nil {
			t.Fatal(err)
		}
	}
	if err := fanout.FlushWithContext(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case violation := <-violations:
		if !strings.Contains(violation, notificationsDelete) {
			t.Errorf("the server first refused %s, want %s alone", violation, notificationsDelete)
		}
	case <-ctx.Done():
		t.Fatal("the server refused no delete of ENVOY_NOTIFICATIONS")
	}
}

// The record names the projects fan-out was started with (cluster.native_setup.projects): under a
// context cap of 3, the workload's project and those of a session's contexts 1 and 2, as
// ENVOY_FANOUT_PROJECTS names them to each replica.
func TestTheRecordNamesTheProjectsFanOutWasStartedWith(t *testing.T) {
	t.Parallel()
	w := &loadWorkload{oc: &ObserverContext{WorkDir: t.TempDir()}, native: newNativeWorkload(&EffectiveRun{Native: &EffectiveNative{
		Setup: NativeSetup{Layout: NativeLayoutScan, Partitions: 2}, Settings: NativeSettings{ContextCap: 3}}})}
	env, err := w.nativeFanoutEnv(fanoutInstanceID(0))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"LOAD", "LOADC1", "LOADC2"}
	if got := strings.Split(env["ENVOY_FANOUT_PROJECTS"], ","); !slices.Equal(got, want) {
		t.Errorf("fan-out is started with the projects %v, want %v", got, want)
	}
	setup := workloadRaw(w.native.setupRecord(NativeStreamLimits{Mailboxes: 1 << 20, Notifications: 2 << 20, Control: 1 << 20}, nil, map[string]any{}))
	var record struct {
		Projects []string `json:"projects"`
	}
	if err := json.Unmarshal(setup, &record); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(record.Projects, want) {
		t.Errorf("the record's native setup names the projects %v, want %v, those fan-out is started with", record.Projects, want)
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(setup))
	if err != nil {
		t.Fatal(err)
	}
	if err := resultsSchema(t, "#/$defs/cluster/properties/native_setup").Validate(doc); err != nil {
		t.Errorf("the record's native setup %s violates the schema: %v", setup, err)
	}
}

// The native setup's ENVOY_NOTIFICATIONS refuses each delete and purge and every message TTL.
func TestTheNativeNotificationStreamRefusesDeletesPurgesAndTTLs(t *testing.T) {
	t.Parallel()
	config := nativeNotificationsConfig(NativeStreamLimits{Mailboxes: 1 << 20, Notifications: 2 << 20}, "stream-1")
	if !config.DenyDelete || !config.DenyPurge || config.AllowMsgTTL || config.MaxBytes != 2<<20 || config.Name != bus.Stream ||
		config.Metadata[bus.StreamIDMetadataKey] != "stream-1" {
		t.Errorf("the notification stream is %+v, want deletes and purges denied, no message TTL, its byte limit and its identity", config)
	}
}

// The native setup's ENVOY_CONTROL is production's fixed settings with the run's stream identity
// and its byte limit: kept 48 hours, deletes, purges and message TTLs refused, discarding new
// writes at the limit, on three replicas.
func TestTheNativeControlStreamIsProductionsWithItsIdentityAndLimit(t *testing.T) {
	t.Parallel()
	control := nativeControlStore(NativeStreamLimits{Mailboxes: 1 << 20, Notifications: 2 << 20, Control: 397410304}, "stream-1")
	want := topology.ControlFixedSettings()
	want.Stream.Metadata, want.Stream.MaxBytes = map[string]string{bus.StreamIDMetadataKey: "stream-1"}, 397410304
	if !reflect.DeepEqual(control, want) {
		t.Errorf("the control store is %+v, want production's %+v with the run's identity and limit", *control.Stream, *want.Stream)
	}
	c := control.Stream
	if c.Name != topology.ControlStream || c.MaxAge != 48*time.Hour || !c.DenyDelete || !c.DenyPurge || c.AllowMsgTTL ||
		c.Discard != nats.DiscardNew || c.Replicas != 3 || c.MaxBytes != 397410304 {
		t.Errorf("the control stream is %+v, want it kept 48 hours, deletes, purges and message TTLs refused, discard new at its limit, three replicas", *c)
	}
}

// A native step stores each family's message in ENVOY_NOTIFICATIONS as the run provisions it,
// under that family's own subjects: a subject no stream captures is answered with no response from
// a stream, which ends the step.
func TestEachFamilysNativeSubjectIsOneTheNotificationStreamStores(t *testing.T) {
	t.Parallel()
	routed, unrouted := 1, 0
	schedule := Schedule{Sessions: []ProfileSession{{ID: 0, Contexts: 1}, {ID: 1, Contexts: 1}}}
	for _, family := range bus.SubjectFamilies() {
		recipients := &unrouted
		if nativeRoutedFamily(family) {
			recipients = &routed
		}
		schedule.Messages = append(schedule.Messages, ProfileMessage{Family: family, FamilyRecipients: recipients})
	}
	if _, err := planNative(&schedule, drawnLayout(schedule), 0); err != nil {
		t.Fatal(err)
	}
	stored := nativeNotificationsConfig(NativeStreamLimits{Mailboxes: 1 << 20, Notifications: 2 << 20}, "stream-1").Subjects
	for _, m := range schedule.Messages {
		if !slices.ContainsFunc(stored, func(pattern string) bool { return bus.SubjectContains(pattern, m.Subject) }) {
			t.Errorf("%s goes on %s, which none of ENVOY_NOTIFICATIONS' subjects %v captures", m.Family, m.Subject, stored)
		}
		if family := bus.SubjectFamily(m.Subject); family != m.Family {
			t.Errorf("%s goes on %s, of family %s", m.Family, m.Subject, family)
		}
	}
}

// The absent population is sessions (absent_sessions): the schedule draws each absent session's
// contexts from contexts_per_session, as it draws a live session's, and the plan registers that
// many contexts of each. The synthetic version's 40 absent sessions are 24, 12 and 4 sessions of
// 1, 2 and 3 contexts; doubling contexts_per_session doubles each one's contexts and keeps 40
// sessions.
func TestEachAbsentSessionHoldsContextsDrawnFromContextsPerSession(t *testing.T) {
	t.Parallel()
	pf := nativeTestProfiles(t)
	for _, c := range []struct {
		multiplier float64
		want       map[int]int
	}{{1, map[int]int{1: 24, 2: 12, 3: 4}}, {2, map[int]int{2: 24, 4: 12, 6: 4}}} {
		resolved, err := ResolveProfile(pf, nativeTestVersion, "1", map[string]float64{axisContextsPerSession: c.multiplier})
		if err != nil {
			t.Fatal(err)
		}
		schedule, err := BuildSchedule(resolved, 731, 20*time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		counts := map[int]int{}
		for _, n := range schedule.AbsentSessions {
			counts[n]++
		}
		if !reflect.DeepEqual(counts, c.want) {
			t.Errorf("at contexts_per_session × %g the absent sessions hold %v contexts, want %v", c.multiplier, counts, c.want)
		}
		plan, err := planNative(&schedule, drawnLayout(schedule), 0)
		if err != nil {
			t.Fatal(err)
		}
		if len(plan.absent) != 40 {
			t.Errorf("at contexts_per_session × %g the plan registers %d absent sessions, want 40", c.multiplier, len(plan.absent))
		}
		for i, n := range schedule.AbsentSessions {
			if sid := nativeAbsentSessionID(i + 1); len(plan.contexts[sid]) != n {
				t.Errorf("absent session %s holds %d contexts in the plan, want its %d", sid, len(plan.contexts[sid]), n)
			}
		}
	}
}

// planTestLedger is the ledger of plan's registrations, each context <sid>/<k> registered before
// sequence 1, with the broker stand-in's repositories of the workload's project.
func planTestLedger(plan *nativePlan, repositories []string) *nativeLedger {
	ledger := newNativeLedger(map[string][]string{workloadProject: repositories})
	for sid, contexts := range plan.contexts {
		for k, c := range contexts {
			ledger.Registered(sid, strconv.Itoa(k), c.Projects, c.Follows, NativeRegistration{})
		}
	}
	return ledger
}

// planTestReach is the eligible contexts of each session for a message stored on subject.
func planTestReach(ledger *nativeLedger, subject string) map[string]int {
	reach := map[string]int{}
	for _, r := range ledger.EligibleRecipients(StoredMessage{StreamSeq: 1, Subject: subject, StoredAt: time.Now()}).Recipients {
		sid, _ := recipientSession(r)
		reach[sid]++
	}
	return reach
}

// A draw of r recipients is r sessions, every context of each taking the message, as production's
// histogram counts a message's recipient sessions: where every session holds 2 contexts, each
// message of a topic family, of GitHub and of direct mail drawn to r reaches 2r contexts of r
// sessions.
func TestADrawOfRSessionsReachesEveryContextOfEach(t *testing.T) {
	t.Parallel()
	schedule := Schedule{}
	for id := range 40 {
		schedule.Sessions = append(schedule.Sessions, ProfileSession{ID: id, Contexts: 2})
	}
	draws := []struct {
		family string
		r      int
	}{{"team", 3}, {"team", 0}, {nativeGitHubFamily, 2}, {"agent", 1}, {"envoy_kept", 1}, {"agent", 0}}
	for _, d := range draws {
		schedule.Messages = append(schedule.Messages, ProfileMessage{Family: d.family, FamilyRecipients: &d.r})
	}
	plan, err := planNative(&schedule, drawnLayout(schedule), 0)
	if err != nil {
		t.Fatal(err)
	}
	var repositories []string
	for g := range nativeAudienceGroups {
		repositories = append(repositories, nativeGitHubRepository(2, g))
	}
	ledger := planTestLedger(plan, repositories)
	for i, m := range schedule.Messages {
		reach := planTestReach(ledger, m.Subject)
		contexts := 0
		for _, n := range reach {
			contexts += n
		}
		if r := draws[i].r; contexts != 2*r || len(reach) != r {
			t.Errorf("the %s message drawn to %d on %s reaches %d contexts of %d sessions, want %d of %d", m.Family, r, m.Subject, contexts, len(reach), 2*r, r)
		}
	}
}

// Each audience is whole sessions: for every message of a topic family, of GitHub and of direct
// mail, and every margin audience of partition 0, each eligible session is eligible with every one
// of its contexts, where sessions hold 1, 2 or 3. A direct subject names one session, so a direct
// family's draw of 2 is refused, naming the family and the draw.
func TestEachNativeAudienceIsMadeOfWholeSessions(t *testing.T) {
	t.Parallel()
	build := func(draws map[string][]int) Schedule {
		schedule := Schedule{}
		for id := range 60 {
			schedule.Sessions = append(schedule.Sessions, ProfileSession{ID: id, Contexts: 1 + id%3})
		}
		for _, family := range slices.Sorted(maps.Keys(draws)) {
			for _, r := range draws[family] {
				schedule.Messages = append(schedule.Messages, ProfileMessage{Family: family, FamilyRecipients: &r})
			}
		}
		return schedule
	}
	draws := map[string][]int{"team": {4, 1}, "legion": {2}, nativeGitHubFamily: {3, 1}, "agent": {1, 1, 0}, "envoy_kept": {1}}
	schedule := build(draws)
	plan, err := planNative(&schedule, drawnLayout(schedule), 2)
	if err != nil {
		t.Fatal(err)
	}
	var repositories []string
	for _, r := range []int{1, 3} {
		for g := range nativeAudienceGroups {
			repositories = append(repositories, nativeGitHubRepository(r, g), nativeRaisedGitHubRepository(r, g))
		}
	}
	ledger := planTestLedger(plan, repositories)
	subjects := plan.marginSubjects()
	for _, m := range schedule.Messages {
		subjects = append(subjects, m.Subject)
	}
	for _, subject := range subjects {
		for sid, n := range planTestReach(ledger, subject) {
			if n != len(plan.contexts[sid]) {
				t.Errorf("a message on %s reaches %d of session %s's %d contexts, want all of them", subject, n, sid, len(plan.contexts[sid]))
			}
		}
	}
	if len(plan.marginSubjects()) == 0 {
		t.Fatal("the margin plan raises no subject")
	}
	two := build(map[string][]int{"agent": {2}})
	if _, err := planNative(&two, drawnLayout(two), 0); err == nil || !strings.Contains(err.Error(), "agent draws 2 recipient sessions") {
		t.Errorf("a direct draw of 2 sessions answers %v, want a refusal naming agent and 2", err)
	}
}

// A native run stores each GitHub source as the edge listener stores a push
// (contracts.GithubEnvelope): from the github source, on its subject, with a payload whose repo is
// the audience repository its subject names, the repository fan-out reads as the event's own
// (githubevent.Repository). A step's message and a full-store burst store the same envelope
// (nativeSource), on the step plan's subjects and its routed subjects.
func TestANativeGitHubSourceNamesTheRepositoryOfItsSubjectInItsPayload(t *testing.T) {
	t.Parallel()
	one, four := 1, 4
	schedule := Schedule{Sessions: []ProfileSession{{ID: 0, Contexts: 4}, {ID: 1, Contexts: 4}, {ID: 2, Contexts: 4}, {ID: 3, Contexts: 4}}}
	for range nativeAudienceGroups {
		schedule.Messages = append(schedule.Messages, ProfileMessage{Family: nativeGitHubFamily, FamilyRecipients: &one},
			ProfileMessage{Family: nativeGitHubFamily, FamilyRecipients: &four})
	}
	plan, err := planNative(&schedule, drawnLayout(schedule), 0)
	if err != nil {
		t.Fatal(err)
	}
	subjects := slices.Clone(plan.routed)
	for _, m := range schedule.Messages {
		subjects = append(subjects, m.Subject)
	}
	slices.Sort(subjects)
	if subjects = slices.Compact(subjects); len(subjects) != 2*nativeAudienceGroups {
		t.Fatalf("the plan's GitHub subjects are %v, want one for each audience repository", subjects)
	}
	for _, subject := range subjects {
		_, want, _ := contracts.SubjectProject(subject)
		envelope := nativeSource("load-1", subject, "Load workload")
		owner, name, named, err := githubevent.Repository(subject, workloadRaw(envelope))
		if err != nil || !named || owner+"/"+name != want || envelope.Source != "github" || envelope.Topic != subject {
			t.Errorf("the source stored on %s is from %q on %q and names the repository %s/%s (%t, %v), want one from github on its subject that names %s",
				subject, envelope.Source, envelope.Topic, owner, name, named, err, want)
		}
	}
}

// projectOps answers the driver's project; contextsOf, the one call this file makes, reads nothing
// else of a session's operations.
type projectOps struct{ NativeSessionOps }

func (projectOps) Project() string { return workloadProject }

// The driver keys a context by its session and its scope's projects (native.ContextID), so a
// session the plan gives several contexts must give each its own projects, or the driver starts
// none of them.
func TestEachContextOfAPlannedSessionStartsAsAContextOfItsOwn(t *testing.T) {
	t.Parallel()
	schedule := Schedule{Sessions: []ProfileSession{{ID: 0, Contexts: 1}, {ID: 1, Contexts: 3}}, AbsentSessions: []int{1, 2, 3}}
	plan, err := planNative(&schedule, drawnLayout(schedule), 0)
	if err != nil {
		t.Fatal(err)
	}
	driver, err := NewNativeSessions(NativeSessionsConfig{Ops: projectOps{}, Seed: 20903})
	if err != nil {
		t.Fatal(err)
	}
	for _, sid := range slices.Sorted(maps.Keys(plan.contexts)) {
		want := len(plan.contexts[sid])
		contexts, err := driver.contextsOf(SessionSpec{ID: sid, Contexts: plan.contexts[sid]})
		if err != nil || len(contexts) != want {
			t.Errorf("session %s starts %d contexts (%v), want %d of its own", sid, len(contexts), err, want)
			continue
		}
		for _, c := range contexts {
			if !slices.Contains(c.projects, workloadProject) {
				t.Errorf("a context of session %s sees %v, without the workload's project %s", sid, c.projects, workloadProject)
			}
		}
	}
}

// standInAnswer is one answer of the broker stand-in, its project left out.
type standInAnswer struct {
	Status int
	Body   map[string]any
}

// Every context of a session sees the copies its first context sees. The broker stand-in the run
// starts, as fan-out's Cipher and its Dispatch, answers LOADC1 and LOADC2, the projects of a
// session's contexts 1 and 2 alone, as it answers LOAD: the same visibility and revision on
// Dispatch's membership route and the same repositories on the broker's. And for sessions of three
// contexts, each message the plan lays out, of a topic family, of GitHub and of direct mail, is
// eligible for all three contexts of a session or for none, by the ledger the run made beside that
// stand-in.
func TestEveryContextOfASessionSeesTheCopiesOfItsFirst(t *testing.T) {
	t.Parallel()
	github := []RecipientBucket{{Recipients: 1, Share: 0.5}, {Recipients: 2, Share: 0.5}}
	profile := ResolvedProfile{Axes: ProfileAxes{RecipientsPerMessageByFamily: &FamilyRecipientsAxis{Value: map[string][]RecipientBucket{nativeGitHubFamily: github}}}}
	w := &loadWorkload{apiToken: "context-projects-bearer",
		oc:     &ObserverContext{WorkDir: t.TempDir(), Run: &EffectiveRun{Phases: []EffectivePhase{{Profiles: []ResolvedProfile{profile}}}}},
		native: newNativeWorkload(&EffectiveRun{Native: &EffectiveNative{Settings: NativeSettings{ContextCap: 3}}})}
	server, _, err := w.startBroker()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Close() })
	client := &http.Client{Transport: &http.Transport{}}
	t.Cleanup(client.CloseIdleConnections)
	answers := func(project string) map[string]standInAnswer {
		t.Helper()
		got := map[string]standInAnswer{}
		for route, path := range map[string]string{"membership": dispatchMembershipPrefix + project + dispatchMembershipSuffix, "repositories": brokerRepositoriesPath + "?project=" + project} {
			request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, w.brokerURL+path, nil)
			if err != nil {
				t.Fatal(err)
			}
			request.Header.Set("Authorization", "Bearer "+w.apiToken)
			response, err := client.Do(request)
			if err != nil {
				t.Fatal(err)
			}
			answer := standInAnswer{Status: response.StatusCode}
			err = json.NewDecoder(response.Body).Decode(&answer.Body)
			_ = response.Body.Close()
			if err != nil {
				t.Fatalf("the stand-in's %s answer for %s: %v", route, project, err)
			}
			delete(answer.Body, "project")
			got[route] = answer
		}
		return got
	}
	load := answers(workloadProject)
	if load["membership"].Status != http.StatusOK || load["repositories"].Status != http.StatusOK {
		t.Fatalf("the stand-in answers LOAD %v, want its visibility and its repositories", load)
	}
	for _, project := range []string{"LOADC1", "LOADC2"} {
		if got := answers(project); !reflect.DeepEqual(got, load) {
			t.Errorf("the stand-in answers %s %v, want LOAD's %v", project, got, load)
		}
	}

	schedule := Schedule{}
	for id := range 4 {
		schedule.Sessions = append(schedule.Sessions, ProfileSession{ID: id, Contexts: 3})
	}
	draws := []struct {
		family string
		r      int
	}{{"team", 2}, {"legion", 1}, {"team", 0}, {nativeGitHubFamily, 1}, {nativeGitHubFamily, 2}, {"agent", 1}, {"envoy_kept", 1}, {"agent", 0}}
	for _, d := range draws {
		schedule.Messages = append(schedule.Messages, ProfileMessage{Family: d.family, FamilyRecipients: &d.r})
	}
	plan, err := planNative(&schedule, drawnLayout(schedule), 0)
	if err != nil {
		t.Fatal(err)
	}
	for sid, contexts := range plan.contexts {
		for k, c := range contexts {
			w.native.ledger.Registered(sid, strconv.Itoa(k), c.Projects, c.Follows, NativeRegistration{})
		}
	}
	for i, m := range schedule.Messages {
		reach := planTestReach(w.native.ledger, m.Subject)
		for sid, n := range reach {
			if n != 3 {
				t.Errorf("the %s message on %s is eligible for %d of session %s's 3 contexts, want all of them or none", m.Family, m.Subject, n, sid)
			}
		}
		if r := draws[i].r; len(reach) != r {
			t.Errorf("the %s message drawn to %d on %s is eligible for %d sessions, want %d", m.Family, r, m.Subject, len(reach), r)
		}
	}
}

// drawnLayout lays out, for each topic or GitHub message schedule draws to r > 0 recipient
// sessions, every one of nativeAudienceGroups audiences of its family and r, as a hand-made
// schedule with no profile needs.
func drawnLayout(schedule Schedule) nativeAudienceLayout {
	layout := nativeAudienceLayout{}
	for _, m := range schedule.Messages {
		if m.FamilyRecipients != nil && *m.FamilyRecipients > 0 && (m.Family == nativeGitHubFamily || slices.Contains(nativeTopicFamilies, m.Family)) {
			layout[nativeAudienceKey{m.Family, *m.FamilyRecipients}] = nativeAudienceGroups
		}
	}
	return layout
}
