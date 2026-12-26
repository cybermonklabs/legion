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
	return StoredMessage{StreamSeq: ack.Sequence, Subject: message.Subject, StoredAt: message.Time}
}

func TestProfileServicesBindRealIdentitiesAndReadOnlySyntheticReplicas(t *testing.T) {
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
	for id := range schedule.resolved.serviceFilters {
		if err := readers.Fetch(rig.ctx, id); err != nil {
			t.Fatalf("fetch reader %d: %v", id, err)
		}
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
	if len(rig.work.serviceDurables) != 0 {
		t.Fatalf("profile readers mutated generic service durables: %v", rig.work.serviceDurables)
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

func TestProfileServicesDrainUsesStoredMetadataAndRetiresEachPhase(t *testing.T) {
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
	if err := first.Drain(rig.ctx); err != nil {
		t.Fatalf("second drain: %v", err)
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
