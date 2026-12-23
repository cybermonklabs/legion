package topology_test

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testnats"
	provision "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// catchupFixedSettings are the three fixed declarations of the catch-up service's stores, for a
// service of two replicas.
func catchupFixedSettings() []topology.Store {
	return []topology.Store{
		topology.CatchupRequestsFixedSettings(2),
		topology.SenderBudgetFixedSettings(),
		topology.SessionPositionsFixedSettings(),
	}
}

// requireCatchupFixedMetadata fails the test unless store is a stream or a bucket, not both, owned
// by the catch-up service's issue, with a source that names where its settings come from and no
// sized limit, since its capacity is the provisioning table's.
func requireCatchupFixedMetadata(t *testing.T, store topology.Store) {
	t.Helper()
	if (store.Stream == nil) == (store.Bucket == nil) {
		t.Fatalf("a fixed declaration sets a stream (%v) or a bucket (%v), not both or neither", store.Stream != nil, store.Bucket != nil)
	}
	if store.Owner != "dispatch://INFRA-8632" || !strings.HasPrefix(store.Source, "dispatch://") || store.Limit != nil {
		t.Fatalf("the fixed declaration of %s has owner %q, source %q and limit %v; want owner dispatch://INFRA-8632, a dispatch:// source and no sized limit", store.Name(), store.Owner, store.Source, store.Limit)
	}
}

// Declared, the table production provisions, names none of the three stores and not the queue's
// durable, so production provisions none of them until their capacity rows exist.
func TestCatchupFixedSettingsStayOutsideTheProvisionedTable(t *testing.T) {
	t.Parallel()
	fixed := map[string]bool{}
	for _, store := range catchupFixedSettings() {
		fixed[store.Name()] = true
	}
	for _, name := range []string{"ENVOY_CATCHUP_REQUESTS", "KV_envoy_sender_budget", "KV_envoy_session_positions"} {
		if !fixed[name] {
			t.Fatalf("the fixed declarations name %v, want %s among them", fixed, name)
		}
	}
	declared := topology.Declared()
	if len(declared) == 0 {
		t.Fatal("the provisioned table is empty, so it names none of the fixed stores for no reason")
	}
	for _, store := range declared {
		if fixed[store.Name()] {
			t.Errorf("the provisioned table holds %s, which stays a fixed declaration until its capacity row exists", store.Name())
		}
		for _, consumer := range store.Consumers {
			if consumer.Config.Durable == topology.CatchupRequestsDurable {
				t.Errorf("the provisioned table's %s holds the catch-up queue's durable %s", store.Name(), consumer.Config.Durable)
			}
		}
	}
}

// ENVOY_CATCHUP_REQUESTS is a three-copy work queue on file storage on the per-context queue
// subjects, discarding new, each subject holding one request and refusing a new one, with a
// duplicate window of 25 minutes and an age of one hour. Its one durable is an explicit-
// acknowledgement pull durable over every queue subject from the first, holding 32 unacknowledged
// requests for each replica of the service, with an acknowledgement wait of 10 seconds and
// unlimited delivery.
func TestCatchupRequestsFixedSettingsContract(t *testing.T) {
	t.Parallel()
	if topology.CatchupRequestsStream != "ENVOY_CATCHUP_REQUESTS" || topology.CatchupRequestsSubjects != topology.CatchupRequestsSubjectPrefix+"*.*" {
		t.Fatalf("the queue is %s on %s, want ENVOY_CATCHUP_REQUESTS on one session id and one context id after %s", topology.CatchupRequestsStream, topology.CatchupRequestsSubjects, topology.CatchupRequestsSubjectPrefix)
	}
	for _, replicas := range []int{2, 3, 7} {
		t.Run(fmt.Sprintf("%d replicas", replicas), func(t *testing.T) {
			t.Parallel()
			store := topology.CatchupRequestsFixedSettings(replicas)
			requireCatchupFixedMetadata(t, store)
			want := nats.StreamConfig{
				Name:                 "ENVOY_CATCHUP_REQUESTS",
				Subjects:             []string{"envoy.catchup-queue.v1.session.*.*"},
				Retention:            nats.WorkQueuePolicy,
				Storage:              nats.FileStorage,
				Replicas:             3,
				Discard:              nats.DiscardNew,
				MaxMsgsPerSubject:    1,
				DiscardNewPerSubject: true,
				Duplicates:           25 * time.Minute,
				MaxAge:               time.Hour,
			}
			if store.Stream == nil || !reflect.DeepEqual(*store.Stream, want) {
				t.Fatalf("the queue's fixed settings are %+v, want %+v", store.Stream, want)
			}
			if got := store.Config(); !reflect.DeepEqual(got, want) {
				t.Fatalf("the queue's stream configuration is %+v, want its declared stream %+v", got, want)
			}
			durable := nats.ConsumerConfig{
				Durable:       "envoy-catchup",
				AckPolicy:     nats.AckExplicitPolicy,
				DeliverPolicy: nats.DeliverAllPolicy,
				FilterSubject: "envoy.catchup-queue.v1.session.*.*",
				MaxAckPending: 32 * replicas,
				AckWait:       10 * time.Second,
				MaxDeliver:    -1,
				Replicas:      3,
			}
			if len(store.Consumers) != 1 || !reflect.DeepEqual(store.Consumers[0].Config, durable) {
				t.Fatalf("the queue's consumers are %+v, want the one durable %+v", store.Consumers, durable)
			}
			if consumer := store.Consumers[0]; consumer.Owner != "dispatch://INFRA-8632" || !strings.HasPrefix(consumer.Source, "dispatch://") {
				t.Fatalf("the queue's durable has owner %q and source %q, want owner dispatch://INFRA-8632 and a dispatch:// source", consumer.Owner, consumer.Source)
			}
		})
	}
}

// The queue keeps a request at most one hour, above its duplicate window, so a request that no
// replica takes leaves its context's one-message subject within the hour, and a store of the same
// request id inside the window is still answered as a duplicate.
func TestTheRequestsStreamKeepsARequestAtMostOneHourAboveItsDuplicateWindow(t *testing.T) {
	t.Parallel()
	stream := topology.CatchupRequestsFixedSettings(2).Stream
	if stream.MaxAge != time.Hour {
		t.Errorf("the queue keeps a request %s, want at most one hour", stream.MaxAge)
	}
	if stream.MaxAge <= stream.Duplicates {
		t.Errorf("the queue keeps a request %s, which is not above its duplicate window %s", stream.MaxAge, stream.Duplicates)
	}
}

// A catch-up service of fewer than two replicas is a caller's mistake no queue is sized for, so
// the declaration panics, naming the count, rather than return a durable whose acknowledgement
// limit holds fewer readers than two replicas run.
func TestCatchupRequestsFixedSettingsPanicBelowTwoReplicas(t *testing.T) {
	t.Parallel()
	for _, replicas := range []int{1, 0, -1} {
		t.Run(fmt.Sprintf("%d replicas", replicas), func(t *testing.T) {
			t.Parallel()
			refusal := func() (refusal any) {
				defer func() { refusal = recover() }()
				topology.CatchupRequestsFixedSettings(replicas)
				return nil
			}()
			if refusal == nil || !strings.Contains(fmt.Sprint(refusal), fmt.Sprintf("not %d", replicas)) {
				t.Fatalf("the queue's fixed settings for %d replicas ended with %v, want a panic naming the count", replicas, refusal)
			}
		})
	}
}

// envoy_sender_budget is the stream of a three-copy bucket on file storage keeping one version of
// each key and no age limit, as nats.go makes such a bucket, but allowing a per-message TTL, with
// no subject delete marker.
func TestSenderBudgetFixedSettingsContract(t *testing.T) {
	t.Parallel()
	store := topology.SenderBudgetFixedSettings()
	requireCatchupFixedMetadata(t, store)
	want := nats.StreamConfig{
		Name:              "KV_envoy_sender_budget",
		Subjects:          []string{"$KV.envoy_sender_budget.>"},
		MaxMsgsPerSubject: 1,
		MaxBytes:          -1,
		MaxMsgSize:        -1,
		Storage:           nats.FileStorage,
		Replicas:          3,
		AllowRollup:       true,
		DenyDelete:        true,
		Duplicates:        2 * time.Minute,
		MaxMsgs:           -1,
		MaxConsumers:      -1,
		AllowDirect:       true,
		Discard:           nats.DiscardNew,
		AllowMsgTTL:       true,
	}
	if store.Stream == nil || !reflect.DeepEqual(*store.Stream, want) || len(store.Consumers) != 0 {
		t.Fatalf("the budget's fixed settings are %+v with consumers %+v, want %+v and none", store.Stream, store.Consumers, want)
	}
	if store.Name() != "KV_"+topology.SenderBudgetBucket {
		t.Fatalf("the budget's stream is %s, want the stream of bucket %s", store.Name(), topology.SenderBudgetBucket)
	}
}

// envoy_session_positions is the stream of a three-copy bucket on file storage keeping one version
// of each key for 72 hours after its last write, as nats.go makes such a bucket, but refusing
// rollup headers, with no subject delete marker and no per-message TTL.
func TestSessionPositionsFixedSettingsContract(t *testing.T) {
	t.Parallel()
	store := topology.SessionPositionsFixedSettings()
	requireCatchupFixedMetadata(t, store)
	want := nats.StreamConfig{
		Name:              "KV_envoy_session_positions",
		Subjects:          []string{"$KV.envoy_session_positions.>"},
		MaxMsgsPerSubject: 1,
		MaxAge:            72 * time.Hour,
		MaxBytes:          -1,
		MaxMsgSize:        -1,
		Storage:           nats.FileStorage,
		Replicas:          3,
		AllowRollup:       false,
		DenyDelete:        true,
		Duplicates:        2 * time.Minute,
		MaxMsgs:           -1,
		MaxConsumers:      -1,
		AllowDirect:       true,
		Discard:           nats.DiscardNew,
	}
	if store.Stream == nil || !reflect.DeepEqual(*store.Stream, want) || len(store.Consumers) != 0 {
		t.Fatalf("the positions' fixed settings are %+v with consumers %+v, want %+v and none", store.Stream, store.Consumers, want)
	}
	if store.Name() != "KV_"+native.PositionsBucket {
		t.Fatalf("the positions' stream is %s, want the stream of bucket %s", store.Name(), native.PositionsBucket)
	}
}

// Each call of a declaration returns values of its own: changing every setting of one call's
// store leaves another call's, and one made after, as they were.
func TestCatchupFixedSettingsAreIndependentlyMutable(t *testing.T) {
	t.Parallel()
	for _, declaration := range []struct {
		name     string
		newStore func() topology.Store
		edit     func(topology.Store)
	}{
		{"requests", func() topology.Store { return topology.CatchupRequestsFixedSettings(2) }, func(store topology.Store) {
			store.Stream.Name = "CHANGED"
			store.Stream.Subjects[0] = "changed.>"
			store.Stream.Duplicates = time.Minute
			store.Consumers[0].Config.Durable = "changed"
			store.Consumers[0].Config.MaxAckPending = 1
			store.Consumers[0].Owner = "changed"
		}},
		{"budget", topology.SenderBudgetFixedSettings, func(store topology.Store) {
			store.Stream.Name = "CHANGED"
			store.Stream.Subjects[0] = "changed.>"
			store.Stream.AllowMsgTTL = false
			store.Stream.SubjectDeleteMarkerTTL = time.Minute
		}},
		{"positions", topology.SessionPositionsFixedSettings, func(store topology.Store) {
			store.Stream.Name = "CHANGED"
			store.Stream.Subjects[0] = "changed.>"
			store.Stream.AllowRollup = true
			store.Stream.SubjectDeleteMarkerTTL = time.Minute
		}},
	} {
		t.Run(declaration.name, func(t *testing.T) {
			t.Parallel()
			original := declaration.newStore()
			want, err := json.Marshal(original)
			if err != nil {
				t.Fatal(err)
			}
			changed := declaration.newStore()
			declaration.edit(changed)
			changed.Owner, changed.Source = "changed", "changed"
			if reflect.DeepEqual(changed, original) {
				t.Fatal("the edit changed no setting, so it shows nothing")
			}
			for _, untouched := range []topology.Store{original, declaration.newStore()} {
				got, err := json.Marshal(untouched)
				if err != nil {
					t.Fatal(err)
				}
				if string(got) != string(want) {
					t.Fatalf("changing one call's store changed another: got %s, want %s", got, want)
				}
			}
		})
	}
}

// No queue subject is one a session reaches or another store of the account captures: none
// collides with a session export, which the session account imports under the same name and a
// session's publish grant lies under, nor with the catch-up endpoints the answering identity
// subscribes to, nor with the live subjects a stream import carries to sessions, nor with the
// notification and mailbox streams under notifications., nor with a subject of any store the
// provisioned table or the other fixed declarations hold. The control is a queue under the export,
// envoy.catchup.v1.queue.session.*.*, which collides with it.
func TestCatchupRequestsSubjectsReachNoSessionSubject(t *testing.T) {
	t.Parallel()
	reached := []string{native.CatchupPrefix + ">", native.SessionLivePrefix + ">", "notifications.>"}
	for _, export := range listenerwire.CatchupSessionExports {
		reached = append(reached, export.Subject)
		if control := native.CatchupPrefix + "queue.session.*.*"; !natsserver.SubjectsCollide(control, export.Subject) {
			t.Fatalf("the control queue subject %s does not collide with the export %s, so the check shows nothing", control, export.Subject)
		}
	}
	for _, store := range append(topology.Declared(), topology.SenderBudgetFixedSettings(), topology.SessionPositionsFixedSettings()) {
		reached = append(reached, store.Config().Subjects...)
	}
	for _, subject := range reached {
		if natsserver.SubjectsCollide(topology.CatchupRequestsSubjects, subject) {
			t.Errorf("the queue subjects %s collide with %s", topology.CatchupRequestsSubjects, subject)
		}
	}
}

// The three stores, made on a three-server cluster from their declarations by the provisioning
// table's own Apply, hold their rules. The queue stores a context's request, refuses a second
// request on the same context's subject, answers a retried store of the first as a duplicate and
// stores another context's request, and its durable, made with unlimited delivery, hands the first
// request over. A client opens the positions bucket on its stream by name and puts a key, and the
// stream refuses a purge, which sends a rollup header, while the bucket nats.go makes for the same
// settings takes one. A client opens the budget bucket on its stream by name, which keeps one
// version of each key with no age limit and no subject delete marker, and the stream stores a key
// whose message carries a per-message TTL, while the bucket nats.go makes for the same settings
// refuses it.
func TestCatchupStoresMadeFromTheFixedSettingsHoldTheirRules(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	conn := testnats.Connect(t, cluster.URL())
	t.Cleanup(conn.Close)
	ctx := testnats.Context(t)
	stores := catchupFixedSettings()
	if _, err := provision.Apply(ctx, conn, stores, provision.FixedNames); err != nil {
		t.Fatalf("make the stores from their declarations: %v", err)
	}
	for _, store := range stores {
		cluster.AwaitStreamApplied(t, "$G", store.Name())
	}
	js, err := jetstream.New(conn, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	sid := "ses_catchup_queue"
	contextID, err := native.ContextID(sid, native.NewContextAuthority("project", false, []string{"INFRA"}, "", 0))
	if err != nil {
		t.Fatalf("the context id: %v", err)
	}

	durable, err := js.Consumer(ctx, topology.CatchupRequestsStream, topology.CatchupRequestsDurable)
	if err != nil {
		t.Fatalf("read the durable %s: %v", topology.CatchupRequestsDurable, err)
	}
	if made := durable.CachedInfo().Config; made.MaxDeliver != -1 || made.MaxAckPending != 64 || made.AckWait != 10*time.Second {
		t.Fatalf("the server made the durable with MaxDeliver %d, MaxAckPending %d and AckWait %v, want -1, 64 and 10s", made.MaxDeliver, made.MaxAckPending, made.AckWait)
	}
	subject := topology.CatchupRequestsSubjectPrefix + sid + "." + contextID
	first := sid + "." + contextID + ".first"
	if _, err := js.Publish(ctx, subject, []byte("first"), jetstream.WithMsgID(first)); err != nil {
		t.Fatalf("store the context's first request: %v", err)
	}
	if _, err := js.Publish(ctx, subject, []byte("second"), jetstream.WithMsgID(sid+"."+contextID+".second")); err == nil || !strings.Contains(err.Error(), "maximum messages per subject exceeded") {
		t.Fatalf("a second request on the context's subject was answered %v, want the per-subject refusal", err)
	}
	if ack, err := js.Publish(ctx, subject, []byte("first"), jetstream.WithMsgID(first)); err != nil || !ack.Duplicate {
		t.Fatalf("a retried store of the first request was answered %+v, %v; want a duplicate", ack, err)
	}
	otherContextID, err := native.ContextID(sid, native.NewContextAuthority("project", true, []string{"INFRA"}, "", 0))
	if err != nil {
		t.Fatalf("the other context id: %v", err)
	}
	if _, err := js.Publish(ctx, topology.CatchupRequestsSubjectPrefix+sid+"."+otherContextID, []byte("other"), jetstream.WithMsgID(sid+"."+otherContextID+".first")); err != nil {
		t.Fatalf("store another context's request: %v", err)
	}
	batch, err := durable.Fetch(1, jetstream.FetchContext(ctx))
	if err != nil {
		t.Fatalf("pull from the durable: %v", err)
	}
	var handed []string
	for msg := range batch.Messages() {
		handed = append(handed, msg.Subject()+" "+string(msg.Data()))
	}
	if want := subject + " first"; len(handed) != 1 || handed[0] != want || batch.Error() != nil {
		t.Fatalf("the durable handed over %q (%v), want the first request, %q", handed, batch.Error(), want)
	}

	kv, err := js.KeyValue(ctx, native.PositionsBucket)
	if err != nil {
		t.Fatalf("open the bucket %s on its stream: %v", native.PositionsBucket, err)
	}
	key, err := native.NativePositionKey(sid, contextID)
	if err != nil {
		t.Fatalf("the context's position key: %v", err)
	}
	if _, err := kv.Put(ctx, key, []byte("{}")); err != nil {
		t.Fatalf("put the context's position: %v", err)
	}
	if err := kv.Purge(ctx, key); err == nil || !strings.Contains(err.Error(), "rollup not permitted") {
		t.Fatalf("a purge of the context's position was answered %v, want the stream's refusal of its rollup header", err)
	}
	positions, err := js.Stream(ctx, "KV_"+native.PositionsBucket)
	if err != nil {
		t.Fatalf("read the positions' stream: %v", err)
	}
	if made := positions.CachedInfo().Config; made.AllowRollup || made.SubjectDeleteMarkerTTL != 0 || made.AllowMsgTTL || made.MaxAge != 72*time.Hour {
		t.Fatalf("the server made the positions' stream allowing rollups %t, with subject delete markers after %v, per-message TTLs %t and age %v; want none, none, none and 72h", made.AllowRollup, made.SubjectDeleteMarkerTTL, made.AllowMsgTTL, made.MaxAge)
	}
	control, err := js.CreateKeyValue(ctx, jetstream.KeyValueConfig{Bucket: "control_positions", History: 1, TTL: 72 * time.Hour, Storage: jetstream.FileStorage, Replicas: 3})
	if err != nil {
		t.Fatalf("create the control bucket nats.go makes for the same settings: %v", err)
	}
	cluster.AwaitStreamApplied(t, "$G", "KV_control_positions")
	if _, err := control.Put(ctx, key, []byte("{}")); err != nil {
		t.Fatalf("put the control bucket's key: %v", err)
	}
	if err := control.Purge(ctx, key); err != nil {
		t.Fatalf("the control bucket refused a purge (%v), so the positions stream's refusal shows nothing", err)
	}

	budget, err := js.KeyValue(ctx, topology.SenderBudgetBucket)
	if err != nil {
		t.Fatalf("open the bucket %s on its stream: %v", topology.SenderBudgetBucket, err)
	}
	if status, err := budget.Status(ctx); err != nil || status.History() != 1 || status.TTL() != 0 {
		t.Fatalf("the budget bucket reads as %+v (%v), want one version of each key and no age limit", status, err)
	}
	budgets, err := js.Stream(ctx, "KV_"+topology.SenderBudgetBucket)
	if err != nil {
		t.Fatalf("read the budget's stream: %v", err)
	}
	if made := budgets.CachedInfo().Config; !made.AllowMsgTTL || made.SubjectDeleteMarkerTTL != 0 || made.MaxAge != 0 {
		t.Fatalf("the server made the budget's stream allowing per-message TTLs %t, with subject delete markers after %v and age %v; want TTLs, no markers and no age", made.AllowMsgTTL, made.SubjectDeleteMarkerTTL, made.MaxAge)
	}
	if _, err := js.Publish(ctx, "$KV."+topology.SenderBudgetBucket+"."+sid, []byte("{}"), jetstream.WithMsgTTL(time.Minute)); err != nil {
		t.Fatalf("the budget's stream refused a key whose message carries a per-message TTL: %v", err)
	}
	controlBudget, err := js.CreateKeyValue(ctx, jetstream.KeyValueConfig{Bucket: "control_budget", History: 1, Storage: jetstream.FileStorage, Replicas: 3})
	if err != nil {
		t.Fatalf("create the control bucket nats.go makes for the budget's settings: %v", err)
	}
	cluster.AwaitStreamApplied(t, "$G", "KV_control_budget")
	if status, err := controlBudget.Status(ctx); err != nil || status.History() != 1 || status.TTL() != 0 {
		t.Fatalf("the control bucket reads as %+v (%v), want the budget's settings", status, err)
	}
	if _, err := js.Publish(ctx, "$KV.control_budget."+sid, []byte("{}"), jetstream.WithMsgTTL(time.Minute)); err == nil || !strings.Contains(err.Error(), "per-message TTL is disabled") {
		t.Fatalf("the control bucket answered a key whose message carries a per-message TTL with %v, want its refusal, so the budget stream's TTLs show nothing", err)
	}
}
