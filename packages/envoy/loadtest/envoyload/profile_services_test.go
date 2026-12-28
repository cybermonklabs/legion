package envoyload

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
)

type profileServicesRig struct {
	ctx   context.Context
	work  *loadWorkload
	store memoryStore
}

func newProfileServicesRig(t *testing.T) profileServicesRig {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	t.Cleanup(cancel)
	server, err := natsserver.NewServer(&natsserver.Options{
		Host: "127.0.0.1", Port: -1, JetStream: true, StoreDir: t.TempDir(), NoSigs: true, NoLog: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	go server.Start()
	t.Cleanup(server.Shutdown)
	if !workloadTestServerReady(t, server) {
		t.Fatal("NATS did not become ready")
	}
	conn, err := nats.Connect(server.ClientURL(), nats.NoReconnect())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	legacy, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := legacy.AddStream(&nats.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.>", "envoy.private.>"}}, nats.Context(ctx)); err != nil {
		t.Fatal(err)
	}
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	store := newMemoryStore()
	work := newLoadWorkload(&ObserverContext{
		Run: &EffectiveRun{Run: RunFile{Programs: []RunProgram{
			{Program: programListener, MachineID: "machine-0"},
			{Program: programListener, MachineID: "machine-1"},
		}}},
		Recorder: startedRecorder(t, store, "profile-services", "pod-1", time.Now().UTC(), ExecutorLoad),
	}, WorkloadRuntimeOptions{})
	work.conn, work.js, work.legacy = conn, js, legacy
	return profileServicesRig{ctx: ctx, work: work, store: store}
}

func profileServicesSchedule(factor int) Schedule {
	roles := []peakServiceRole{
		{name: "listener-machine-0", filters: bus.StreamSubjects(), real: true},
		{name: "listener-machine-1", filters: bus.StreamSubjects(), real: true},
		{name: "listener-ci-repairs", filters: []string{"notifications.github.*.*.ci.repair"}, real: true},
		{name: "legion-state-events", filters: []string{"notifications.legion.*.state"}, real: true},
		{name: "dispatch-ci-notifications", filters: []string{"notifications.github.*.*.ci.repair"}, real: true},
		{name: "missing-third-listener", filters: bus.StreamSubjects()},
		{name: "PROFILE1-wake", filters: []string{"notifications.legion.wake"}},
	}
	profile := &peakConstruction{serviceRoles: roles, serviceFactor: factor, serviceReaders: map[int]peakServiceReader{}}
	resolved := &resolvedSchedule{profile: profile, serviceFilters: map[int][]string{}}
	for role, spec := range roles {
		for replica := range factor {
			id := role*factor + replica
			profile.serviceReaders[id] = peakServiceReader{role: role, replica: replica}
			resolved.serviceFilters[id] = slices.Clone(spec.filters)
		}
	}
	return Schedule{resolved: resolved}
}

func (r profileServicesRig) add(t *testing.T, name string, filters []string) *nats.ConsumerInfo {
	t.Helper()
	info, err := r.work.legacy.AddConsumer(bus.Stream, &nats.ConsumerConfig{
		Durable: name, FilterSubjects: filters, AckPolicy: nats.AckExplicitPolicy, DeliverPolicy: nats.DeliverNewPolicy,
	}, nats.Context(r.ctx))
	if err != nil {
		t.Fatal(err)
	}
	return info
}

func (r profileServicesRig) baseline(t *testing.T, schedule Schedule) {
	for _, role := range schedule.resolved.profile.serviceRoles {
		if !role.real {
			continue
		}
		config := nats.ConsumerConfig{
			Durable: role.name, FilterSubjects: role.filters, AckPolicy: nats.AckExplicitPolicy,
			DeliverPolicy: nats.DeliverNewPolicy,
		}
		switch role.name {
		case "listener-machine-0", "listener-machine-1", "legion-state-events":
			config.DeliverSubject = r.work.conn.NewInbox()
		}
		if len(role.filters) == 1 {
			config.FilterSubject, config.FilterSubjects = role.filters[0], nil
		}
		if _, err := r.work.legacy.AddConsumer(bus.Stream, &config, nats.Context(r.ctx)); err != nil {
			t.Fatal(err)
		}
	}
}

func (r profileServicesRig) info(t *testing.T, name string) *nats.ConsumerInfo {
	t.Helper()
	info, err := r.work.legacy.ConsumerInfo(bus.Stream, name, nats.Context(r.ctx))
	if err != nil {
		t.Fatal(err)
	}
	return info
}

func (r profileServicesRig) stored(t *testing.T, subject string) StoredMessage {
	t.Helper()
	ack, err := r.work.legacy.Publish(subject, []byte(`{"event_id":"profile-service"}`), nats.Context(r.ctx))
	if err != nil {
		t.Fatal(err)
	}
	message, err := r.work.legacy.GetMsg(bus.Stream, ack.Sequence, nats.Context(r.ctx))
	if err != nil {
		t.Fatal(err)
	}
	stored := StoredMessage{StreamSeq: ack.Sequence, Subject: message.Subject, StoredAt: message.Time}
	r.work.tracker.recordStored(stored, nil, "")
	return stored
}

func TestProfileServicesBindRealIdentitiesAndReadOnlySyntheticReplicas(t *testing.T) {
	t.Parallel()
	rig := newProfileServicesRig(t)
	schedule := profileServicesSchedule(2)
	rig.baseline(t, schedule)
	rig.add(t, "never-pulled-lookalike", bus.StreamSubjects())
	rig.add(t, bus.RetentionDurable, bus.StreamCarriedSubjects())
	rig.add(t, bus.ClickHouseDurable, []string{"notifications.legion.>"})
	from := time.Now().UTC()
	readers, err := rig.work.prepareProfileServices(rig.ctx, schedule)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = readers.Close(rig.ctx) }()
	wake := rig.stored(t, "notifications.legion.wake")
	profile := schedule.resolved.profile
	schedule.Messages = []ProfileMessage{{Family: "legion", Recipients: []ProfileRecipients{{Kind: RecipientServiceDurable,
		IDs: slices.Sorted(maps.Keys(schedule.resolved.serviceFilters))}}}}
	schedule.resolved.messages = []resolvedPublication{{path: publicationObserved, cause: publicationCause{kind: causePeriodic}}}
	var fetches, own []string
	for _, action := range loadActions(&EventContext{}, schedule, ScheduleRunOptions{Fetch: readers.Fetch, profileReads: readers.reads}) {
		if !strings.HasPrefix(action.kind, fetchKind("")) {
			continue
		}
		fetches = append(fetches, action.kind)
		if err := action.run(rig.ctx); err != nil {
			t.Fatalf("%s: %v", action.kind, err)
		}
	}
	for _, id := range slices.Sorted(maps.Keys(profile.serviceReaders)) {
		if reader := profile.serviceReaders[id]; reader.replica > 0 || !profile.serviceRoles[reader.role].real {
			own = append(own, fetchKind(serviceDurableName(id)))
		} else if err := readers.Fetch(rig.ctx, id); err == nil {
			t.Errorf("a fetch of %s, which its program reads, ended as if it was made", profile.serviceRoles[reader.role].name)
		}
	}
	if !slices.Equal(fetches, own) || len(own) == len(profile.serviceReaders) {
		t.Errorf("the load plans the fetches %v, want those of the harness's own readers alone, %v", fetches, own)
	}
	if err := readers.Drain(rig.ctx); err != nil {
		t.Fatal(err)
	}
	until := time.Now().UTC()
	got := rig.work.ledger.EligibleRecipientsInWindow(wake, from, until)
	if got.ByKind[RecipientServiceDurable] != 6 {
		t.Fatalf("wake recipients = %+v, want two listener replicas, two third-listener replicas and two wake readers", got)
	}
	for _, name := range []string{"listener-machine-0", "listener-machine-1", "listener-ci-repairs", "legion-state-events", "dispatch-ci-notifications"} {
		if info := rig.info(t, name); info.AckFloor.Consumer != 0 {
			t.Errorf("the harness acknowledged messages of the real consumer %s: ack=%+v", name, info.AckFloor)
		}
	}
	for _, name := range []string{"never-pulled-lookalike", bus.RetentionDurable, bus.ClickHouseDurable} {
		if info := rig.info(t, name); info.Delivered.Consumer != 0 || info.AckFloor.Consumer != 0 {
			t.Errorf("the harness pulled the unmodeled consumer %s: delivered=%+v ack=%+v", name, info.Delivered, info.AckFloor)
		}
	}
	if err := readers.Fetch(rig.ctx, -1); err == nil {
		t.Error("unknown reader was accepted")
	}
	if err := readers.Close(rig.ctx); err != nil {
		t.Fatal(err)
	}
	if err := readers.Close(rig.ctx); err != nil {
		t.Fatalf("second close: %v", err)
	}
	for _, role := range schedule.resolved.profile.serviceRoles {
		if role.real {
			rig.info(t, role.name)
		}
	}
}

func TestProfileServicesRejectMissingOrMismatchedSourceWithoutFallback(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"missing", "filter-mismatch"} {
		t.Run(mode, func(t *testing.T) {
			rig := newProfileServicesRig(t)
			schedule := profileServicesSchedule(2)
			for _, role := range schedule.resolved.profile.serviceRoles {
				if !role.real || role.name == "listener-machine-1" {
					continue
				}
				rig.add(t, role.name, role.filters)
			}
			rig.add(t, "same-filter-is-not-a-listener", bus.StreamSubjects())
			if mode == "filter-mismatch" {
				rig.add(t, "listener-machine-1", []string{"notifications.legion.>"})
			}
			if readers, err := rig.work.prepareProfileServices(rig.ctx, schedule); err == nil || !strings.Contains(err.Error(), "listener-machine-1") {
				if readers != nil {
					_ = readers.Close(rig.ctx)
				}
				t.Fatalf("prepare = %v, want the exact missing or mismatched source identity", err)
			}
			stream, err := rig.work.legacy.StreamInfo(bus.Stream, nats.Context(rig.ctx))
			if err != nil {
				t.Fatal(err)
			}
			want := 5
			if mode == "filter-mismatch" {
				want++
			}
			if stream.State.Consumers != want {
				t.Fatalf("consumer count after failed preparation = %d, want %d pre-existing consumers only", stream.State.Consumers, want)
			}
		})
	}
}

func TestProfileServicesReadTheSubjectsOfTheListenersOwnBuild(t *testing.T) {
	t.Parallel()
	const harness, older = "1111111111111111111111111111111111111111", "2222222222222222222222222222222222222222"
	added := func(subject string) bool { return subject == "notifications.envoy.notice.>" }
	own := slices.DeleteFunc(bus.StreamSubjects(), added)
	if len(own) != len(bus.StreamSubjects())-1 {
		t.Fatalf("the listener's subjects %q do not hold the one that the older build lacks", bus.StreamSubjects())
	}
	for _, row := range []struct {
		name    string
		build   BuildSpec
		stored  string
		refused bool
	}{
		{"an older commit", BuildSpec{Commit: older}, "notifications.team.squad", false},
		{"an older image", BuildSpec{Digest: "registry.example/envoy@sha256:" + strings.Repeat("a", 64)}, "notifications.team.squad", false},
		{"an older commit, with a message that only the harness's build reads", BuildSpec{Commit: older}, "notifications.envoy.notice.added", true},
		{"the harness's own commit", BuildSpec{Commit: harness}, "notifications.team.squad", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := newProfileServicesRig(t)
			row.build.Program = programListener
			rig.work.oc.Run.Run.Harness.Commit, rig.work.oc.Run.Builds = harness, []BuildSpec{row.build}
			schedule := profileServicesSchedule(1)
			schedule.resolved.messages = []resolvedPublication{{subject: row.stored}}
			for _, role := range schedule.resolved.profile.serviceRoles {
				switch {
				case !role.real:
				case strings.HasPrefix(role.name, "listener-machine-"):
					rig.add(t, role.name, own)
				default:
					rig.add(t, role.name, role.filters)
				}
			}
			readers, err := rig.work.prepareProfileServices(rig.ctx, schedule)
			if row.refused {
				if err == nil || !strings.Contains(err.Error(), "listener-machine-0") {
					t.Fatalf("prepare: %v, want a refusal that names the listener's consumer", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = readers.Close(rig.ctx) }()
			for id, reader := range readers.readers {
				want := profileServiceFilters(schedule.resolved.serviceFilters[id])
				if strings.HasPrefix(reader.role, "listener-machine-") {
					want = profileServiceFilters(own)
				}
				if !slices.Equal(reader.filters, want) {
					t.Errorf("role %s reads %q, want %q", reader.role, reader.filters, want)
				}
			}
		})
	}
}

func TestProfileServicesDrainUsesStoredMetadataAndRetiresEachPhase(t *testing.T) {
	t.Parallel()
	rig := newProfileServicesRig(t)
	schedule := profileServicesSchedule(1)
	rig.baseline(t, schedule)
	first, err := rig.work.prepareProfileServices(rig.ctx, schedule)
	if err != nil {
		t.Fatal(err)
	}
	var last StoredMessage
	for range 257 {
		last = rig.stored(t, "notifications.legion.wake")
	}
	if err := first.Drain(rig.ctx); err != nil {
		t.Fatal(err)
	}
	if got := len(rig.work.fetchTimes); got != 6 {
		t.Errorf("the drain of 257 messages from each of 2 readers has %d fetch times, want one for each of its 6 pull requests", got)
	}
	if err := first.Drain(rig.ctx); err != nil {
		t.Fatalf("second drain: %v", err)
	}
	if got := len(rig.work.fetchTimes); got != 6 {
		t.Errorf("a drain with nothing to pull brought the fetch times to %d, want still 6", got)
	}
	var retired []string
	for _, lifetime := range rig.work.ledger.ServiceConsumerInventory(time.Time{}, time.Now().UTC()) {
		if strings.HasPrefix(lifetime.Name, "load-profile-service-") {
			info := rig.info(t, lifetime.Name)
			if info.Delivered.Stream != last.StreamSeq || info.AckFloor.Stream != last.StreamSeq || info.NumAckPending != 0 || info.NumPending != 0 {
				t.Fatalf("synthetic reader %s did not acknowledge actual final position %d: %+v", lifetime.Name, last.StreamSeq, info)
			}
			retired = append(retired, lifetime.Name)
		}
	}
	if len(retired) != 2 {
		t.Fatalf("synthetic consumers = %v, want exactly two", retired)
	}
	if err := first.Close(rig.ctx); err != nil {
		t.Fatal(err)
	}
	for _, name := range retired {
		if _, err := rig.work.legacy.ConsumerInfo(bus.Stream, name, nats.Context(rig.ctx)); !errors.Is(err, nats.ErrConsumerNotFound) {
			t.Fatalf("retired consumer %s lookup = %v", name, err)
		}
	}
	second, err := rig.work.prepareProfileServices(rig.ctx, schedule)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = second.Close(rig.ctx) }()
	if err := second.Drain(rig.ctx); err != nil {
		t.Fatal(err)
	}
	for _, lifetime := range rig.work.ledger.ServiceConsumerInventory(time.Time{}, time.Now().UTC()) {
		if !strings.HasPrefix(lifetime.Name, "load-profile-service-") || slices.Contains(retired, lifetime.Name) {
			continue
		}
		if info := rig.info(t, lifetime.Name); info.Delivered.Consumer != 0 {
			t.Fatalf("next phase replayed previous stores: %+v", info)
		}
	}
	var created, removed int
	for _, name := range rig.store.names() {
		if !strings.HasPrefix(name, "events-") {
			continue
		}
		raw, err := rig.store.ReadObject(rig.ctx, name, "")
		if err != nil {
			t.Fatal(err)
		}
		var event struct {
			Kind  string `json:"kind"`
			Value struct {
				Action  string `json:"action"`
				Readers []struct {
					Real      bool                    `json:"real"`
					RetiredAt *time.Time              `json:"retired_at"`
					Info      *jetstream.ConsumerInfo `json:"info"`
				} `json:"readers"`
			} `json:"value"`
		}
		if err := json.Unmarshal(raw, &event); err != nil {
			t.Fatal(err)
		}
		if event.Kind != "profile_service_readers" {
			continue
		}
		for _, reader := range event.Value.Readers {
			if reader.Real || reader.Info == nil {
				continue
			}
			switch event.Value.Action {
			case "prepared":
				created++
			case "closed":
				if reader.RetiredAt == nil || reader.RetiredAt.Before(reader.Info.Created) {
					t.Fatalf("retired reader has no actual retirement time: %+v", reader)
				}
				removed++
			}
		}
	}
	if created != 4 || removed != 2 {
		t.Fatalf("actual lifecycle records: created=%d retired=%d, want 4 and 2 before second close", created, removed)
	}
}

func TestProfileServicesFreshListenerUsesSelectionCurrent(t *testing.T) {
	t.Parallel()
	rig := newProfileServicesRig(t)
	schedule := profileServicesSchedule(1)
	rig.work.oc.Run.Builds = []BuildSpec{{Program: programListener, Settings: map[string]string{consumernames.ModeEnvVar: string(consumernames.ModeFresh)}}}
	selection, err := consumernames.CreateSessionBucket(rig.ctx, rig.work.conn, bus.ConnRequester{Conn: rig.work.conn}, 1,
		consumernames.StoreState{Cutover: consumernames.CutoverDone, Boundary: 1})
	if err != nil {
		t.Fatal(err)
	}
	for _, role := range schedule.resolved.profile.serviceRoles {
		if !role.real {
			continue
		}
		if role.name != "listener-machine-0" && role.name != "listener-machine-1" {
			rig.add(t, role.name, role.filters)
			continue
		}
		current := consumernames.FreshName(role.name)
		retired := consumernames.FreshName(role.name)
		metadata := consumernames.DurableNaming().Metadata(consumernames.DurableKey(role.name))
		for _, physical := range []string{current, retired} {
			if _, err := rig.work.legacy.AddConsumer(bus.Stream, &nats.ConsumerConfig{Durable: physical, FilterSubjects: role.filters,
				AckPolicy: nats.AckExplicitPolicy, Metadata: maps.Clone(metadata)}, nats.Context(rig.ctx)); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := selection.Write(rig.ctx, consumernames.DurableKey(role.name), consumernames.Record{Current: current, Retired: []string{retired}}, 0); err != nil {
			t.Fatal(err)
		}
	}
	readers, err := rig.work.prepareProfileServices(rig.ctx, schedule)
	if err != nil {
		t.Fatal(err)
	}
	if err := readers.Close(rig.ctx); err != nil {
		t.Fatal(err)
	}
	key := consumernames.DurableKey("listener-machine-0")
	record, revision, err := selection.Read(rig.ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	missing := consumernames.FreshName("listener-machine-0")
	record.Current = missing
	if _, err := selection.Write(rig.ctx, key, record, revision); err != nil {
		t.Fatal(err)
	}
	if readers, err := rig.work.prepareProfileServices(rig.ctx, schedule); err == nil || !strings.Contains(err.Error(), missing) {
		if readers != nil {
			_ = readers.Close(rig.ctx)
		}
		t.Fatalf("missing selected physical = %v, want source %s rather than another fresh lookalike", err, missing)
	}
}

func TestProfileServicesPreparationFailureCleansOnlyOwnedConsumers(t *testing.T) {
	t.Parallel()
	rig := newProfileServicesRig(t)
	schedule := profileServicesSchedule(2)
	rig.baseline(t, schedule)
	rig.store.failInsert("events-0.jsonl", fmt.Errorf("control: lifecycle evidence storage refused"))
	readers, err := rig.work.prepareProfileServices(rig.ctx, schedule)
	if err == nil {
		_ = readers.Close(rig.ctx)
		t.Fatal("preparation accepted missing lifecycle evidence")
	}
	stream, infoErr := rig.work.legacy.StreamInfo(bus.Stream, nats.Context(rig.ctx))
	if infoErr != nil {
		t.Fatal(infoErr)
	}
	if stream.State.Consumers != 5 {
		t.Fatalf("failed preparation retained synthetic consumers: %+v", stream.State)
	}
}

type recordedProfileServiceReader struct {
	Reader     int                     `json:"reader"`
	Role       string                  `json:"role"`
	Replica    int                     `json:"replica"`
	Real       bool                    `json:"real"`
	StandInFor string                  `json:"stand_in_for"`
	Consumer   string                  `json:"consumer"`
	Filters    []string                `json:"filters"`
	RetiredAt  *time.Time              `json:"retired_at"`
	Info       *jetstream.ConsumerInfo `json:"info"`
}

func profileServicesScheduleForRoles(factor int, roles []peakServiceRole) Schedule {
	profile := &peakConstruction{serviceRoles: roles, serviceFactor: factor, serviceReaders: map[int]peakServiceReader{}}
	resolved := &resolvedSchedule{profile: profile, serviceFilters: map[int][]string{}}
	for role, spec := range roles {
		for replica := range factor {
			id := role*factor + replica
			profile.serviceReaders[id] = peakServiceReader{role: role, replica: replica}
			resolved.serviceFilters[id] = slices.Clone(spec.filters)
		}
	}
	return Schedule{resolved: resolved}
}

func (r profileServicesRig) baselineExcept(t *testing.T, schedule Schedule, omit ...string) {
	t.Helper()
	for _, role := range schedule.resolved.profile.serviceRoles {
		if !role.real || slices.Contains(omit, role.name) {
			continue
		}
		config := nats.ConsumerConfig{
			Durable: role.name, FilterSubjects: role.filters, AckPolicy: nats.AckExplicitPolicy,
			DeliverPolicy: nats.DeliverNewPolicy,
		}
		switch role.name {
		case "listener-machine-0", "listener-machine-1", "legion-state-events":
			config.DeliverSubject = r.work.conn.NewInbox()
		}
		if len(role.filters) == 1 {
			config.FilterSubject, config.FilterSubjects = role.filters[0], nil
		}
		if _, err := r.work.legacy.AddConsumer(bus.Stream, &config, nats.Context(r.ctx)); err != nil {
			t.Fatal(err)
		}
	}
}

func readProfileServiceEvents(t *testing.T, rig profileServicesRig) map[string][]recordedProfileServiceReader {
	t.Helper()
	byAction := map[string][]recordedProfileServiceReader{}
	for _, name := range rig.store.names() {
		if !strings.HasPrefix(name, "events-") {
			continue
		}
		raw, err := rig.store.ReadObject(rig.ctx, name, "")
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
			if line == "" {
				continue
			}
			var event struct {
				Kind  string `json:"kind"`
				Value struct {
					Action  string                         `json:"action"`
					Readers []recordedProfileServiceReader `json:"readers"`
				} `json:"value"`
			}
			if err := json.Unmarshal([]byte(line), &event); err != nil {
				t.Fatal(err)
			}
			if event.Kind != "profile_service_readers" {
				continue
			}
			byAction[event.Value.Action] = append(byAction[event.Value.Action], event.Value.Readers...)
		}
	}
	return byAction
}

func findRecordedReader(t *testing.T, readers []recordedProfileServiceReader, role string, replica int) recordedProfileServiceReader {
	t.Helper()
	for _, reader := range readers {
		if reader.Role == role && reader.Replica == replica {
			return reader
		}
	}
	t.Fatalf("no recorded reader for role %s replica %d in %+v", role, replica, readers)
	return recordedProfileServiceReader{}
}

// nats-server acknowledges a stored message first and adds it to a consumer's pending count later.
func TestAReadersDrainWaitsForTheLastStoredMessageOfItsFilter(t *testing.T) {
	t.Parallel()
	rig := newProfileServicesRig(t)
	schedule := profileServicesSchedule(1)
	rig.baseline(t, schedule)
	readers, err := rig.work.prepareProfileServices(rig.ctx, schedule)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = readers.Close(rig.ctx) }()
	const subject = "notifications.legion.wake"
	last := rig.stored(t, "notifications.github.acme.repo.push").StreamSeq + 1
	rig.work.tracker.recordStored(StoredMessage{StreamSeq: last, Subject: subject, StoredAt: time.Now().UTC()}, nil, "")
	reads, published := map[string]int{}, false
	if _, err := rig.work.conn.Subscribe("$JS.API.CONSUMER.INFO."+bus.Stream+".*", func(read *nats.Msg) {
		if reads[read.Subject]++; reads[read.Subject] == 2 && !published {
			published = true
			_ = rig.work.conn.Publish(subject, []byte("{}"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	if err := rig.work.conn.Flush(); err != nil {
		t.Fatal(err)
	}
	if err := readers.Drain(rig.ctx); err != nil {
		t.Fatal(err)
	}
	drained := 0
	for _, reader := range readers.readers {
		if reader.real || !serviceFilterMatches(reader.filters, subject) {
			continue
		}
		drained++
		if info := rig.info(t, reader.name); info.Delivered.Stream != last || info.AckFloor.Stream != last {
			t.Errorf("the drain ended with %s delivered message %d and acknowledged through %d, want %d, the last stored message of its filter", reader.name, info.Delivered.Stream, info.AckFloor.Stream, last)
		}
	}
	if drained == 0 {
		t.Errorf("no reader of the harness reads %s", subject)
	}
}

func TestProfileServicesAbsentRealDurablesOnBeforeCountersBuilds(t *testing.T) {
	t.Parallel()
	t.Run("before_counters_binds_existing_real_durables", func(t *testing.T) {
		rig := newProfileServicesRig(t)
		rig.work.oc.Run.Builds = []BuildSpec{
			{Program: programListener, BeforeCounters: true},
			{Program: programDispatch, BeforeCounters: true},
		}
		schedule := profileServicesSchedule(2)
		rig.baseline(t, schedule)
		readers, err := rig.work.prepareProfileServices(rig.ctx, schedule)
		if err != nil {
			t.Fatal(err)
		}
		rig.stored(t, "notifications.github.acme.repo.ci.repair")
		for id := range schedule.resolved.serviceFilters {
			if !readers.reads(id) {
				continue
			}
			if err := readers.Fetch(rig.ctx, id); err != nil {
				t.Fatalf("fetch reader %d: %v", id, err)
			}
		}
		if err := readers.Drain(rig.ctx); err != nil {
			t.Fatal(err)
		}
		if err := readers.Close(rig.ctx); err != nil {
			t.Fatal(err)
		}
		for _, durable := range []string{bus.ListenerCIRepairsDurable, bus.DispatchCINotificationsDurable} {
			if info := rig.info(t, durable); info.AckFloor.Consumer != 0 {
				t.Fatalf("harness acknowledged messages of existing real durable %s: %+v", durable, info.AckFloor)
			}
		}
		events := readProfileServiceEvents(t, rig)
		for _, action := range []string{"prepared", "drained", "closed"} {
			for _, durable := range []string{bus.ListenerCIRepairsDurable, bus.DispatchCINotificationsDurable} {
				realRec := findRecordedReader(t, events[action], durable, 0)
				if !realRec.Real || realRec.Consumer != durable || realRec.StandInFor != "" {
					t.Errorf("%s %s replica 0 = %+v, want real consumer with empty stand_in_for", action, durable, realRec)
				}
				synthRec := findRecordedReader(t, events[action], durable, 1)
				if synthRec.Real || !strings.HasPrefix(synthRec.Consumer, "load-profile-service-") || synthRec.StandInFor != "" {
					t.Errorf("%s %s replica 1 = %+v, want ordinary synthetic replica with empty stand_in_for", action, durable, synthRec)
				}
			}
		}
	})

	t.Run("both_before_counters_stand_in_for_absent_ci_durables", func(t *testing.T) {
		rig := newProfileServicesRig(t)
		rig.work.oc.Run.Builds = []BuildSpec{
			{Program: programListener, BeforeCounters: true},
			{Program: programDispatch, BeforeCounters: true},
		}
		schedule := profileServicesSchedule(2)
		rig.baselineExcept(t, schedule, bus.ListenerCIRepairsDurable, bus.DispatchCINotificationsDurable)
		readers, err := rig.work.prepareProfileServices(rig.ctx, schedule)
		if err != nil {
			t.Fatal(err)
		}
		repair := rig.stored(t, "notifications.github.acme.repo.ci.repair")
		for id := range schedule.resolved.serviceFilters {
			if !readers.reads(id) {
				continue
			}
			if err := readers.Fetch(rig.ctx, id); err != nil {
				t.Fatalf("fetch reader %d: %v", id, err)
			}
		}
		if err := readers.Drain(rig.ctx); err != nil {
			t.Fatal(err)
		}
		for _, absent := range []string{bus.ListenerCIRepairsDurable, bus.DispatchCINotificationsDurable} {
			if _, err := rig.work.legacy.ConsumerInfo(bus.Stream, absent, nats.Context(rig.ctx)); !errors.Is(err, nats.ErrConsumerNotFound) {
				t.Fatalf("absent real durable %s lookup = %v, want ErrConsumerNotFound", absent, err)
			}
		}
		prepared := readProfileServiceEvents(t, rig)["prepared"]
		standInConsumers := map[string]string{}
		for _, durable := range []string{bus.ListenerCIRepairsDurable, bus.DispatchCINotificationsDurable} {
			rec := findRecordedReader(t, prepared, durable, 0)
			if rec.Real || rec.StandInFor != durable || !strings.HasPrefix(rec.Consumer, "load-profile-service-") ||
				!slices.Equal(rec.Filters, []string{"notifications.github.*.*.ci.repair"}) {
				t.Fatalf("prepared stand-in for %s = %+v, want synthetic stand-in with modeled filter", durable, rec)
			}
			info := rig.info(t, rec.Consumer)
			if info.Delivered.Stream != repair.StreamSeq || info.AckFloor.Stream != repair.StreamSeq || info.NumPending != 0 || info.NumAckPending != 0 {
				t.Fatalf("stand-in %s did not pull and ack repair seq %d: %+v", rec.Consumer, repair.StreamSeq, info)
			}
			standInConsumers[durable] = rec.Consumer
		}
		if err := readers.Close(rig.ctx); err != nil {
			t.Fatal(err)
		}
		for durable, consumer := range standInConsumers {
			if _, err := rig.work.legacy.ConsumerInfo(bus.Stream, consumer, nats.Context(rig.ctx)); !errors.Is(err, nats.ErrConsumerNotFound) {
				t.Fatalf("retired stand-in %s for %s lookup = %v, want ErrConsumerNotFound", consumer, durable, err)
			}
		}
		for _, realDurable := range []string{"listener-machine-0", "listener-machine-1", bus.DispatchLegionStateDurable} {
			rig.info(t, realDurable)
		}
		events := readProfileServiceEvents(t, rig)
		for _, action := range []string{"prepared", "drained", "closed"} {
			recs := events[action]
			for _, durable := range []string{bus.ListenerCIRepairsDurable, bus.DispatchCINotificationsDurable} {
				standIn := findRecordedReader(t, recs, durable, 0)
				if standIn.Real || standIn.StandInFor != durable || standIn.Consumer != standInConsumers[durable] {
					t.Errorf("%s stand-in %s = %+v, want real=false stand_in_for=%s consumer=%s", action, durable, standIn, durable, standInConsumers[durable])
				}
				if action == "closed" && (standIn.RetiredAt == nil || standIn.Info == nil || standIn.RetiredAt.Before(standIn.Info.Created)) {
					t.Errorf("closed stand-in %s has no valid retired_at: %+v", durable, standIn)
				}
				ordinaryReplica := findRecordedReader(t, recs, durable, 1)
				if ordinaryReplica.Real || ordinaryReplica.StandInFor != "" {
					t.Errorf("%s ordinary replica %s#1 = %+v, want real=false with empty stand_in_for", action, durable, ordinaryReplica)
				}
			}
			for _, syntheticRole := range []string{"missing-third-listener", "PROFILE1-wake"} {
				ordinary := findRecordedReader(t, recs, syntheticRole, 0)
				if ordinary.Real || ordinary.StandInFor != "" {
					t.Errorf("%s synthetic role %s#0 = %+v, want real=false with empty stand_in_for", action, syntheticRole, ordinary)
				}
			}
			for _, realDurable := range []string{"listener-machine-0", "listener-machine-1", bus.DispatchLegionStateDurable} {
				realRec := findRecordedReader(t, recs, realDurable, 0)
				if !realRec.Real || realRec.StandInFor != "" || realRec.Consumer != realDurable {
					t.Errorf("%s real role %s#0 = %+v, want real=true with empty stand_in_for", action, realDurable, realRec)
				}
			}
		}
	})

	t.Run("mixed_before_counters_listener_head_dispatch_allows_listener_ci_repairs_only", func(t *testing.T) {
		rig := newProfileServicesRig(t)
		rig.work.oc.Run.Builds = []BuildSpec{
			{Program: programListener, BeforeCounters: true},
			{Program: programDispatch, BeforeCounters: false},
		}
		schedule := profileServicesSchedule(1)
		rig.baselineExcept(t, schedule, bus.ListenerCIRepairsDurable)
		readers, err := rig.work.prepareProfileServices(rig.ctx, schedule)
		if err != nil {
			t.Fatal(err)
		}
		if err := readers.Close(rig.ctx); err != nil {
			t.Fatal(err)
		}
		prepared := readProfileServiceEvents(t, rig)["prepared"]
		listenerStandIn := findRecordedReader(t, prepared, bus.ListenerCIRepairsDurable, 0)
		if listenerStandIn.Real || listenerStandIn.StandInFor != bus.ListenerCIRepairsDurable {
			t.Fatalf("listener-ci-repairs = %+v, want stand-in", listenerStandIn)
		}
		dispatchReal := findRecordedReader(t, prepared, bus.DispatchCINotificationsDurable, 0)
		if !dispatchReal.Real || dispatchReal.StandInFor != "" || dispatchReal.Consumer != bus.DispatchCINotificationsDurable {
			t.Fatalf("dispatch-ci-notifications = %+v, want real consumer", dispatchReal)
		}
	})

	t.Run("mixed_before_counters_listener_head_dispatch_rejects_absent_dispatch_ci_notifications", func(t *testing.T) {
		rig := newProfileServicesRig(t)
		rig.work.oc.Run.Builds = []BuildSpec{
			{Program: programListener, BeforeCounters: true},
			{Program: programDispatch, BeforeCounters: false},
		}
		schedule := profileServicesSchedule(1)
		rig.baselineExcept(t, schedule, bus.ListenerCIRepairsDurable, bus.DispatchCINotificationsDurable)
		readers, err := rig.work.prepareProfileServices(rig.ctx, schedule)
		if err == nil || !strings.Contains(err.Error(), bus.DispatchCINotificationsDurable) {
			if readers != nil {
				_ = readers.Close(rig.ctx)
			}
			t.Fatalf("prepare = %v, want error naming %s", err, bus.DispatchCINotificationsDurable)
		}
		stream, err := rig.work.legacy.StreamInfo(bus.Stream, nats.Context(rig.ctx))
		if err != nil {
			t.Fatal(err)
		}
		if stream.State.Consumers != 3 {
			t.Fatalf("consumers after failed prepare = %d, want 3 pre-existing only", stream.State.Consumers)
		}
	})

	t.Run("mixed_head_listener_before_counters_dispatch_allows_dispatch_ci_notifications_only", func(t *testing.T) {
		rig := newProfileServicesRig(t)
		rig.work.oc.Run.Builds = []BuildSpec{
			{Program: programListener, BeforeCounters: false},
			{Program: programDispatch, BeforeCounters: true},
		}
		schedule := profileServicesSchedule(1)
		rig.baselineExcept(t, schedule, bus.DispatchCINotificationsDurable)
		readers, err := rig.work.prepareProfileServices(rig.ctx, schedule)
		if err != nil {
			t.Fatal(err)
		}
		if err := readers.Close(rig.ctx); err != nil {
			t.Fatal(err)
		}
		prepared := readProfileServiceEvents(t, rig)["prepared"]
		dispatchStandIn := findRecordedReader(t, prepared, bus.DispatchCINotificationsDurable, 0)
		if dispatchStandIn.Real || dispatchStandIn.StandInFor != bus.DispatchCINotificationsDurable {
			t.Fatalf("dispatch-ci-notifications = %+v, want stand-in", dispatchStandIn)
		}
		listenerReal := findRecordedReader(t, prepared, bus.ListenerCIRepairsDurable, 0)
		if !listenerReal.Real || listenerReal.StandInFor != "" || listenerReal.Consumer != bus.ListenerCIRepairsDurable {
			t.Fatalf("listener-ci-repairs = %+v, want real consumer", listenerReal)
		}
	})

	t.Run("mixed_head_listener_before_counters_dispatch_rejects_absent_listener_ci_repairs", func(t *testing.T) {
		rig := newProfileServicesRig(t)
		rig.work.oc.Run.Builds = []BuildSpec{
			{Program: programListener, BeforeCounters: false},
			{Program: programDispatch, BeforeCounters: true},
		}
		schedule := profileServicesSchedule(1)
		rig.baselineExcept(t, schedule, bus.ListenerCIRepairsDurable, bus.DispatchCINotificationsDurable)
		readers, err := rig.work.prepareProfileServices(rig.ctx, schedule)
		if err == nil || !strings.Contains(err.Error(), bus.ListenerCIRepairsDurable) {
			if readers != nil {
				_ = readers.Close(rig.ctx)
			}
			t.Fatalf("prepare = %v, want error naming %s", err, bus.ListenerCIRepairsDurable)
		}
		stream, err := rig.work.legacy.StreamInfo(bus.Stream, nats.Context(rig.ctx))
		if err != nil {
			t.Fatal(err)
		}
		if stream.State.Consumers != 3 {
			t.Fatalf("consumers after failed prepare = %d, want 3 pre-existing only", stream.State.Consumers)
		}
	})

	t.Run("head_builds_reject_absent_ci_durables", func(t *testing.T) {
		for _, absent := range []string{bus.ListenerCIRepairsDurable, bus.DispatchCINotificationsDurable} {
			t.Run(absent, func(t *testing.T) {
				rig := newProfileServicesRig(t)
				rig.work.oc.Run.Builds = []BuildSpec{
					{Program: programListener, BeforeCounters: false},
					{Program: programDispatch, BeforeCounters: false},
				}
				schedule := profileServicesSchedule(1)
				rig.baselineExcept(t, schedule, absent)
				readers, err := rig.work.prepareProfileServices(rig.ctx, schedule)
				if err == nil || !strings.Contains(err.Error(), absent) {
					if readers != nil {
						_ = readers.Close(rig.ctx)
					}
					t.Fatalf("prepare = %v, want error naming %s", err, absent)
				}
				stream, err := rig.work.legacy.StreamInfo(bus.Stream, nats.Context(rig.ctx))
				if err != nil {
					t.Fatal(err)
				}
				if stream.State.Consumers != 4 {
					t.Fatalf("consumers after failed prepare = %d, want 4 pre-existing only", stream.State.Consumers)
				}
			})
		}
	})

	t.Run("other_real_readers_stay_strict_on_before_counters_builds", func(t *testing.T) {
		for _, strict := range []string{"listener-machine-0", "listener-machine-1", bus.DispatchLegionStateDurable} {
			t.Run(strict, func(t *testing.T) {
				rig := newProfileServicesRig(t)
				rig.work.oc.Run.Builds = []BuildSpec{
					{Program: programListener, BeforeCounters: true},
					{Program: programDispatch, BeforeCounters: true},
				}
				schedule := profileServicesSchedule(1)
				rig.baselineExcept(t, schedule, strict)
				readers, err := rig.work.prepareProfileServices(rig.ctx, schedule)
				if err == nil || !strings.Contains(err.Error(), strict) {
					if readers != nil {
						_ = readers.Close(rig.ctx)
					}
					t.Fatalf("prepare = %v, want error naming %s", err, strict)
				}
				stream, err := rig.work.legacy.StreamInfo(bus.Stream, nats.Context(rig.ctx))
				if err != nil {
					t.Fatal(err)
				}
				if stream.State.Consumers != 4 {
					t.Fatalf("consumers after failed prepare = %d, want 4 pre-existing only", stream.State.Consumers)
				}
			})
		}
	})

	t.Run("before_counters_rejects_filter_mismatch_on_ci_durables", func(t *testing.T) {
		for _, durable := range []string{bus.ListenerCIRepairsDurable, bus.DispatchCINotificationsDurable} {
			t.Run(durable, func(t *testing.T) {
				rig := newProfileServicesRig(t)
				rig.work.oc.Run.Builds = []BuildSpec{
					{Program: programListener, BeforeCounters: true},
					{Program: programDispatch, BeforeCounters: true},
				}
				schedule := profileServicesSchedule(1)
				rig.baselineExcept(t, schedule, durable)
				rig.add(t, durable, []string{"notifications.legion.>"})
				readers, err := rig.work.prepareProfileServices(rig.ctx, schedule)
				if err == nil || !strings.Contains(err.Error(), durable) {
					if readers != nil {
						_ = readers.Close(rig.ctx)
					}
					t.Fatalf("prepare = %v, want filter mismatch error naming %s", err, durable)
				}
				stream, err := rig.work.legacy.StreamInfo(bus.Stream, nats.Context(rig.ctx))
				if err != nil {
					t.Fatal(err)
				}
				if stream.State.Consumers != 5 {
					t.Fatalf("consumers after failed prepare = %d, want 5 pre-existing only", stream.State.Consumers)
				}
			})
		}
	})

	t.Run("before_counters_rejects_non_not_found_lookup_error", func(t *testing.T) {
		ciRoles := []peakServiceRole{
			{name: bus.ListenerCIRepairsDurable, filters: []string{"notifications.github.*.*.ci.repair"}, real: true},
			{name: bus.DispatchCINotificationsDurable, filters: []string{"notifications.github.*.*.ci.repair"}, real: true},
		}

		t.Run("stream_not_found_404_10059", func(t *testing.T) {
			rig := newProfileServicesRig(t)
			rig.work.oc.Run.Builds = []BuildSpec{
				{Program: programListener, BeforeCounters: true},
				{Program: programDispatch, BeforeCounters: true},
			}
			if err := rig.work.legacy.DeleteStream(bus.Stream, nats.Context(rig.ctx)); err != nil {
				t.Fatal(err)
			}
			readers, err := rig.work.prepareProfileServices(rig.ctx, profileServicesScheduleForRoles(1, ciRoles))
			var apiErr *jetstream.APIError
			if err == nil || !errors.As(err, &apiErr) || apiErr.ErrorCode != jetstream.JSErrCodeStreamNotFound {
				if readers != nil {
					_ = readers.Close(rig.ctx)
				}
				t.Fatalf("prepare with missing stream = %v, want JSErrCodeStreamNotFound", err)
			}
		})

		t.Run("api_error_503_10008", func(t *testing.T) {
			for _, role := range ciRoles {
				t.Run(role.name, func(t *testing.T) {
					ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
					t.Cleanup(cancel)
					server, err := natsserver.NewServer(&natsserver.Options{
						Host: "127.0.0.1", Port: -1, NoSigs: true, NoLog: true,
					})
					if err != nil {
						t.Fatal(err)
					}
					go server.Start()
					t.Cleanup(server.Shutdown)
					if !workloadTestServerReady(t, server) {
						t.Fatal("NATS did not become ready")
					}
					conn, err := nats.Connect(server.ClientURL(), nats.NoReconnect())
					if err != nil {
						t.Fatal(err)
					}
					t.Cleanup(conn.Close)
					if _, err := conn.Subscribe("$JS.API.CONSUMER.INFO."+bus.Stream+"."+role.name, func(msg *nats.Msg) {
						_ = msg.Respond([]byte(`{"type":"io.nats.jetstream.api.v1.consumer_info_response","error":{"code":503,"err_code":10008,"description":"JetStream system temporarily unavailable"}}`))
					}); err != nil {
						t.Fatal(err)
					}
					if err := conn.Flush(); err != nil {
						t.Fatal(err)
					}
					js, err := jetstream.New(conn)
					if err != nil {
						t.Fatal(err)
					}
					legacy, err := conn.JetStream()
					if err != nil {
						t.Fatal(err)
					}
					store := newMemoryStore()
					work := newLoadWorkload(&ObserverContext{
						Run: &EffectiveRun{
							Builds: []BuildSpec{
								{Program: programListener, BeforeCounters: true},
								{Program: programDispatch, BeforeCounters: true},
							},
						},
						Recorder: startedRecorder(t, store, "profile-services", "pod-1", time.Now().UTC(), ExecutorLoad),
					}, WorkloadRuntimeOptions{})
					work.conn, work.js, work.legacy = conn, js, legacy
					readers, err := work.prepareProfileServices(ctx, profileServicesScheduleForRoles(1, []peakServiceRole{role}))
					var apiErr *jetstream.APIError
					if err == nil || !errors.As(err, &apiErr) || apiErr.Code != 503 || apiErr.ErrorCode != 10008 {
						if readers != nil {
							_ = readers.Close(ctx)
						}
						t.Fatalf("prepare on 503/10008 = %v, want *jetstream.APIError 503/10008", err)
					}
				})
			}
		})

		t.Run("transport_error_closed_connection", func(t *testing.T) {
			rig := newProfileServicesRig(t)
			rig.work.oc.Run.Builds = []BuildSpec{
				{Program: programListener, BeforeCounters: true},
				{Program: programDispatch, BeforeCounters: true},
			}
			rig.work.conn.Close()
			readers, err := rig.work.prepareProfileServices(rig.ctx, profileServicesScheduleForRoles(1, ciRoles))
			if err == nil || !errors.Is(err, nats.ErrConnectionClosed) {
				if readers != nil {
					_ = readers.Close(rig.ctx)
				}
				t.Fatalf("prepare with closed connection = %v, want nats.ErrConnectionClosed", err)
			}
		})
	})
}
