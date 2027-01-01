package topology_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"math/big"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

const mib = 1 << 20

func TestTheBrokerDeliversCIUpdatesOnlyToTheirOwnLane(t *testing.T) {
	t.Parallel()
	_, uri := testnats.StartConfig(t,
		fmt.Sprintf("jetstream { max_file_store: %d }", testnats.LargeFileStoreLimit), nil, true)
	owner, err := bus.ConnectOwningStream([]string{uri}, bus.WithEnvironment(func(string) (string, bool) { return "", false }))
	if err != nil {
		t.Fatalf("start the notification stream: %v", err)
	}
	t.Cleanup(owner.Close)
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	ctx := testnats.Context(t)
	js, err := conn.JetStream(nats.Context(ctx))
	if err != nil {
		t.Fatal(err)
	}
	dispatch := bus.DispatchCIDurableConfig()
	if _, err := js.AddConsumer(bus.Stream, &dispatch); err != nil {
		t.Fatalf("create %s: %v", dispatch.Durable, err)
	}
	for _, lane := range []struct{ stream, durable, filter, subject string }{
		{bus.Stream, dispatch.Durable, "", "notifications.github.example.legion.ci.receipt"},
		{"ENVOY_CI_EVENTS", "clickhouse-ci", "notifications.ci.>", "notifications.ci.example.legion.workflow_job"},
		{"ENVOY_CI_COPIES", "dispatch-ci", "envoy.ci.copies.>", "envoy.ci.copies.example.legion.workflow_job.completed"},
		{"ENVOY_CI_RECEIPTS", "dispatch-ci-receipts", "envoy.ci.receipts.>", "envoy.ci.receipts.example.legion.workflow_job.completed"},
	} {
		t.Run(lane.durable, func(t *testing.T) {
			if lane.stream != bus.Stream {
				row := rowNamed(t, lane.stream)
				if row.Stream == nil {
					t.Fatalf("%s is not a stream", lane.stream)
				}
				config := *row.Stream
				config.MaxBytes = 1 << 20
				config.Replicas = 1
				if _, err := js.AddStream(&config); err != nil {
					t.Fatalf("create %s alongside notifications: %v", lane.stream, err)
				}
				for _, consumer := range row.Consumers {
					config := consumer.Config
					config.Replicas = 1
					if _, err := js.AddConsumer(lane.stream, &config); err != nil {
						t.Fatalf("create %s: %v", config.Durable, err)
					}
				}
			}
			sub, err := js.PullSubscribe(lane.filter, lane.durable, nats.Bind(lane.stream, lane.durable))
			if err != nil {
				t.Fatal(err)
			}
			defer sub.Unsubscribe()
			payload := []byte(lane.durable)
			ack, err := js.Publish(lane.subject, payload, nats.ExpectStream(lane.stream))
			if err != nil || ack.Stream != lane.stream {
				t.Fatalf("publish %s: ack %v, error %v; want stream %s", lane.subject, ack, err, lane.stream)
			}
			got, err := sub.Fetch(1, nats.Context(ctx))
			if err != nil {
				t.Fatalf("receive on %s: %v", lane.durable, err)
			}
			if len(got) != 1 || got[0].Subject != lane.subject || !bytes.Equal(got[0].Data, payload) {
				t.Fatalf("%s received %v, want one message on %s containing %q", lane.durable, got, lane.subject, payload)
			}
		})
	}
}

func TestDedicatedCICopiesRefuseAnInteriorDelete(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	const stream = "ENVOY_CI_COPIES"
	cfg := rowNamed(t, stream).Config()
	cfg.Replicas, cfg.MaxBytes = 1, 1<<20
	if _, err := js.AddStream(&cfg); err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		ack, err := js.Publish("envoy.ci.copies.acme.widgets.workflow_job.completed", []byte{byte(i)})
		if err != nil || ack.Sequence != uint64(i+1) {
			t.Fatalf("publish %d: %v, %v", i, ack, err)
		}
	}
	if err := js.DeleteMsg(stream, 2); err == nil {
		t.Fatal("JetStream deleted an interior sequence from the copy stream")
	}
	if got, err := js.GetMsg(stream, 2); err != nil || got.Sequence != 2 || !bytes.Equal(got.Data, []byte{1}) {
		t.Fatalf("refused delete did not preserve sequence 2: %v, %v", got, err)
	}
}

// A copy leaves its stream before the receipt that records it, so a copy lost unread is still
// proved from its receipt, and the receipt stream keeps each receipt for the whole receipt TTL.
func TestTheReceiptTTLOutlivesCopiesAndFitsTheReceiptStream(t *testing.T) {
	t.Parallel()
	copies := rowNamed(t, topology.CICopiesStream).Config().MaxAge
	receipts := rowNamed(t, topology.CIReceiptsStream).Config().MaxAge
	if copies >= contracts.GitHubCIReceiptTTL {
		t.Errorf("%s MaxAge %s is not shorter than contracts.GitHubCIReceiptTTL %s",
			topology.CICopiesStream, copies, contracts.GitHubCIReceiptTTL)
	}
	if contracts.GitHubCIReceiptTTL > receipts {
		t.Errorf("contracts.GitHubCIReceiptTTL %s is longer than %s MaxAge %s",
			contracts.GitHubCIReceiptTTL, topology.CIReceiptsStream, receipts)
	}
}

func rowNamed(t *testing.T, name string) topology.Store {
	t.Helper()
	for _, store := range topology.Declared() {
		if store.Name() == name {
			return store
		}
	}
	t.Fatalf("the topology has no store %s", name)
	return topology.Store{}
}

func kinds(store topology.Store) int {
	n := 0
	for _, set := range []bool{store.Stream != nil, store.Bucket != nil, store.Object != nil} {
		if set {
			n++
		}
	}
	return n
}

func filtersOf(config nats.ConsumerConfig) []string {
	if len(config.FilterSubjects) > 0 {
		return config.FilterSubjects
	}
	if config.FilterSubject == "" {
		return nil
	}
	return []string{config.FilterSubject}
}

func unstated(stores []topology.Store, digest string) []string {
	var found []string
	replays := map[string]bool{}
	for _, reader := range topology.FanoutReaders() {
		replays[reader.Stream+"/"+reader.Consumer.Config.Durable] = true
	}
	const oldMail = topology.MailboxStream + "/" + topology.CatchupOldMailDurable
	replays[oldMail] = true
	add := func(name, setting string) { found = append(found, name+": "+setting) }
	for _, store := range stores {
		if kinds(store) != 1 {
			found = append(found, "a row sets other than exactly one of a stream, a bucket and an object store")
			continue
		}
		name := store.Name()
		for setting, value := range map[string]string{"source": store.Source, "writer": store.Writer, "write rule": store.WriteRule} {
			if value == "" {
				add(name, setting)
			}
		}
		switch {
		case store.Stream != nil:
			if len(store.Stream.Subjects) == 0 {
				add(name, "subjects")
			}
		case store.Bucket != nil:
			if store.Bucket.History != 1 {
				add(name, "history 1")
			}
		}
		config := store.Config()
		if config.MaxBytes <= 0 && len(store.Owed()) == 0 {
			add(name, "byte limit")
		}
		if config.Storage != nats.FileStorage || config.Replicas != topology.Replicas {
			add(name, "3 file copies")
		}
		if config.Metadata[topology.VersionMetadataKey] != topology.Version {
			add(name, "version stamp")
		}
		if config.Metadata[topology.InputsMetadataKey] != digest {
			add(name, "inputs stamp")
		}
		for _, consumer := range store.Consumers {
			c := consumer.Config
			settled := len(filtersOf(c)) > 0 && c.AckPolicy == nats.AckExplicitPolicy && c.AckWait > 0
			if replays[name+"/"+c.Durable] {
				settled = c.AckPolicy == nats.AckNonePolicy && c.DeliverPolicy == nats.DeliverAllPolicy
			}
			if c.Durable == "" || consumer.Source == "" || !settled || (c.Replicas != 0 && c.Replicas != topology.Replicas) || c.MemoryStorage != (name+"/"+c.Durable == oldMail) {
				add(name, "consumer "+c.Durable)
			}
		}
	}
	return found
}

func TestEveryRowStatesEverySetting(t *testing.T) {
	t.Parallel()
	digest := topology.InputsDigest(topology.DefaultInputs())
	if found := unstated(topology.Declared(), digest); len(found) > 0 {
		t.Fatalf("the rows leave settings unstated: %v", found)
	}
	faulted := topology.Declared()
	i := rowIndex(t, faulted, "KV_"+topology.DPoPProofBucket)
	faulted[i].WriteRule = ""
	bucket := *faulted[i].Bucket
	bucket.MaxBytes = 0
	faulted[i].Bucket = &bucket
	if got := unstated(faulted, digest); len(got) != 2 {
		t.Fatalf("fault control: with no write rule and no byte limit on %s the check names %v", faulted[i].Name(), got)
	}
}

type bucketRow struct {
	ttl      time.Duration
	maxBytes int64
	backedUp bool
}

func TestEveryBucketRowNamesItsWriterRuleTTLsAndLimit(t *testing.T) {
	t.Parallel()
	spentProofs := 181 * time.Second
	want := map[string]bucketRow{
		topology.DPoPProofBucket:         {spentProofs, 31 * mib, false},
		topology.LegionAgentBucket:       {0, 64 * mib, false},
		"legion_tasks":                   {0, 64 * mib, false},
		topology.InterestBucket:          {0, 90 * mib, true},
		topology.SessionBucket:           {bus.SessionBucketMaxAge, 96 * mib, true},
		topology.KnownSessionBucket:      {bus.KnownSessionBucketMaxAge, 290 * mib, true},
		topology.PresenceBucket:          {time.Hour, 64 * mib, false},
		native.TransfersBucket:           {0, 1024 * mib, true},
		topology.RoleClaimBucket:         {0, 118 * mib, true},
		topology.CIStateBucket:           {bus.CIStateBucketMaxAge, 22_723 * mib, true},
		topology.CIEvidenceBucket:        {192 * time.Hour, 198_676 * mib, true},
		topology.MergeStateBucket:        {0, 67 * mib, false},
		topology.WebhookRedeliveryBucket: {72 * time.Hour, 115 * mib, true},
		topology.ListenerStateBucket:     {20 * time.Minute, 64 * mib, false},
		topology.LastSeenBucket:          {4*time.Hour + 15*time.Minute, 64 * mib, false},
		topology.PrivateProjectsBucket:   {0, 64 * mib, false},
		topology.PrivacyAnswerBucket:     {0, 64 * mib, false},
		topology.WebhookHandledBucket:    {72 * time.Hour, 25_600 * mib, false},
		topology.FanoutStateBucket:       {0, 16_563 * mib, true},
		topology.FanoutLivenessBucket:    {7 * time.Second, 64 * mib, false},
	}
	seen := map[string]bool{}
	for _, store := range topology.Declared() {
		if store.Bucket == nil {
			continue
		}
		name := store.Bucket.Bucket
		seen[name] = true
		row, ok := want[name]
		if !ok {
			t.Errorf("the bucket row %s is no bucket this test knows", name)
			continue
		}
		got := bucketRow{store.Bucket.TTL, store.Bucket.MaxBytes, store.BackedUp}
		if got != row {
			t.Errorf("the bucket row %s states %+v, want %+v", name, got, row)
		}
		if store.Writer == "" || store.WriteRule == "" {
			t.Errorf("the bucket row %s names writer %q and write rule %q, want both", name, store.Writer, store.WriteRule)
		}
		config := store.Config()
		if config.MaxAge != store.Bucket.TTL || config.SubjectDeleteMarkerTTL != 0 || config.MaxBytes != row.maxBytes {
			t.Errorf("the bucket row %s renders age %s, delete-marker TTL %s and byte limit %d", name, config.MaxAge, config.SubjectDeleteMarkerTTL, config.MaxBytes)
		}
	}
	for name := range want {
		if !seen[name] {
			t.Errorf("the table holds no bucket row %s", name)
		}
	}
	sessions := rowNamed(t, "KV_"+topology.SessionBucket)
	if sessions.Bucket.TTL != topology.DefaultInputs().SessionMaxAge {
		t.Errorf("the session bucket's age is %s, want the default input's", sessions.Bucket.TTL)
	}
	for _, store := range topology.DeclaredFor(topology.Inputs{SessionMaxAge: 3 * time.Hour}) {
		if store.Name() == "KV_"+topology.SessionBucket && store.Bucket.TTL != 3*time.Hour {
			t.Errorf("an input of 3h gives the session bucket an age of %s", store.Bucket.TTL)
		}
	}
}

func TestTheTableNamesTheStoresItsProgramsOpen(t *testing.T) {
	t.Parallel()
	for _, pair := range []struct{ table, program string }{
		{topology.Stream, bus.Stream},
		{topology.ClickHouseNotificationsDurable, bus.ClickHouseDurable},
		{topology.InterestBucket, bus.InterestBucket},
		{topology.RoleClaimBucket, bus.RoleClaimBucket},
		{topology.SessionBucket, bus.SessionBucket},
		{topology.KnownSessionBucket, bus.KnownSessionBucket},
		{topology.CIStateBucket, cievidence.BucketName},
		{topology.CIEvidenceBucket, cievidence.EvidenceBucketName},
		{topology.LegionAgentBucket, bus.LegionAgentBucket},
		{topology.DPoPProofBucket, bus.DPoPProofBucket},
		{topology.MergeStateBucket, bus.MergeStateBucket},
		{topology.WebhookRedeliveryBucket, bus.WebhookRedeliveryBucket},
		{topology.LastSeenBucket, bus.LastSeenBucket},
		{topology.SessionConsumersBucket, consumernames.SessionBucket},
		{topology.PresenceBucket, native.PresenceBucket},
		{topology.StreamIDMetadataKey, bus.StreamIDMetadataKey},
	} {
		if pair.table != pair.program {
			t.Errorf("the table names %q where its program opens %q", pair.table, pair.program)
		}
	}
	if got := topology.DefaultInputs().SessionMaxAge; got != bus.SessionBucketMaxAge {
		t.Errorf("the default session age is %s, internal/bus's %s", got, bus.SessionBucketMaxAge)
	}
}

// Each store and each of its readers keeps three copies on file. CatchupOldMail's reader alone keeps its three in
// memory, as its declaration says: its state is no record, since a lost copy is read again by its number.
func TestEveryStoreKeepsThreeFileCopies(t *testing.T) {
	t.Parallel()
	for _, store := range topology.Declared() {
		if config := store.Config(); config.Storage != nats.FileStorage || config.Replicas != 3 {
			t.Errorf("%s keeps %d copies on %s storage, want 3 on file", store.Name(), config.Replicas, config.Storage)
		}
		for _, consumer := range store.Consumers {
			if copies := consumer.Config.Replicas; copies != 0 && copies != 3 || consumer.Config.MemoryStorage != (consumer.Config.Durable == topology.CatchupOldMailDurable) {
				t.Errorf("consumer %s of %s keeps %d copies (memory %t), want the stream's 3, in memory for %s alone", consumer.Config.Durable, store.Name(), copies, consumer.Config.MemoryStorage, topology.CatchupOldMailDurable)
			}
		}
	}
}

func limitless(stores []topology.Store) []string {
	var found []string
	for _, store := range stores {
		if limit := store.Config().MaxBytes; limit <= 0 && len(store.Owed()) == 0 {
			found = append(found, store.Name())
		}
	}
	return found
}

func TestEveryStoreHasAByteLimitOrNamesTheInputsItWaitsFor(t *testing.T) {
	t.Parallel()
	stores := topology.Declared()
	if found := limitless(stores); len(found) > 0 {
		t.Fatalf("%v have no byte limit and name no input they wait for", found)
	}
	var unresolved []string
	for _, store := range stores {
		if store.Unresolved() {
			unresolved = append(unresolved, store.Name())
		}
	}
	if len(unresolved) > 0 {
		t.Errorf("the rows %v wait for a byte limit, so no apply makes their stores", unresolved)
	}
	faulted := topology.Declared()
	i := rowIndex(t, faulted, "KV_"+topology.InterestBucket)
	setMaxBytes(&faulted[i], 0)
	if got := limitless(faulted); !slices.Equal(got, []string{"KV_" + topology.InterestBucket}) {
		t.Fatalf("control: with no byte limit on %s the check names %v", faulted[i].Name(), got)
	}
}

// The hub's max_payload is the one bound on the size of a message of ENVOY_NOTIFICATIONS and
// ENVOY_MAILBOXES. The break it catches is a max_msg_size on either row, which the hub would
// enforce on every publish.
func TestTheMessageStreamsDeclareNoMaxMsgSize(t *testing.T) {
	t.Parallel()
	for _, name := range []string{topology.Stream, topology.MailboxStream} {
		if size := rowNamed(t, name).Config().MaxMsgSize; size > 0 {
			t.Errorf("%s declares a max_msg_size of %d B, want none", name, size)
		}
	}
}

func TestEveryStoreDiscardsNewAndHasItsCountLimit(t *testing.T) {
	t.Parallel()
	limits := map[string]int64{topology.IntakeDeliveriesStream: 1_600_000}
	for _, store := range topology.Declared() {
		config := store.Config()
		if config.Discard != nats.DiscardNew {
			t.Errorf("%s discards %s, want %s", store.Name(), config.Discard, nats.DiscardNew)
		}
		if got, want := max(config.MaxMsgs, 0), limits[store.Name()]; got != want {
			t.Errorf("%s has a count limit of %d, want %d", store.Name(), got, want)
		}
	}
}

var interestStreams = []string{topology.IntakeDeliveriesStream}

func retentionFaults(stores []topology.Store) []string {
	var found []string
	for _, store := range stores {
		want := nats.LimitsPolicy
		if slices.Contains(interestStreams, store.Name()) {
			want = nats.InterestPolicy
		}
		if got := store.Config().Retention; got != want {
			found = append(found, fmt.Sprintf("%s has %s retention, want %s", store.Name(), got, want))
		}
	}
	return found
}

func ageFaults(stores []topology.Store) []string {
	var found []string
	for _, store := range stores {
		config := store.Config()
		switch {
		case slices.Contains(interestStreams, store.Name()):
			if config.MaxAge != 0 {
				found = append(found, fmt.Sprintf("%s has an age limit of %s, want none", store.Name(), config.MaxAge))
			}
			if len(store.Consumers) == 0 {
				found = append(found, store.Name()+" declares no consumer, so it would keep nothing")
			}
		case slices.Contains([]string{topology.Stream, topology.MailboxStream}, store.Name()) && config.MaxAge != 72*time.Hour:
			found = append(found, fmt.Sprintf("%s keeps messages for %s, want 72h", store.Name(), config.MaxAge))
		}
	}
	return found
}

func TestOnlyTheDeclaredInterestStreamsHaveInterestRetentionAndNoAge(t *testing.T) {
	t.Parallel()
	if found := append(retentionFaults(topology.Declared()), ageFaults(topology.Declared())...); len(found) > 0 {
		t.Fatalf("the rows break the retention and age rules: %v", found)
	}
	for _, control := range []struct {
		name   string
		change func(*nats.StreamConfig)
	}{
		{topology.IntakeDeliveriesStream, func(c *nats.StreamConfig) { c.MaxAge = time.Hour }},
		{topology.Stream, func(c *nats.StreamConfig) { c.MaxAge = 24 * time.Hour }},
		{topology.MailboxStream, func(c *nats.StreamConfig) { c.MaxAge = 0 }},
		{topology.MeasureStream, func(c *nats.StreamConfig) { c.Retention = nats.InterestPolicy }},
	} {
		faulted := topology.Declared()
		i := rowIndex(t, faulted, control.name)
		stream := *faulted[i].Stream
		control.change(&stream)
		faulted[i].Stream = &stream
		found := append(retentionFaults(faulted), ageFaults(faulted)...)
		if len(found) != 1 || !strings.Contains(found[0], control.name) {
			t.Errorf("fault control: changing %s names %v, want that row alone", control.name, found)
		}
	}
}

const notificationsAll = bus.NotificationTopicPrefix + ">"

func notificationStreamFaults(stores []topology.Store, exceptions map[string][]string) []string {
	var found []string
	for _, store := range stores {
		config := store.Config()
		if config.Name == topology.Stream {
			continue
		}
		under := slices.ContainsFunc(config.Subjects, func(subject string) bool { return topology.SubjectsOverlap(subject, notificationsAll) })
		if want, excepted := exceptions[config.Name]; excepted {
			if !slices.Equal(config.Subjects, want) {
				found = append(found, config.Name)
			}
			continue
		}
		if under {
			found = append(found, config.Name)
		}
	}
	return found
}

func carriedButNotDeclared(declared []string) []string {
	return slices.DeleteFunc(bus.StreamCarriedSubjects(), func(carried string) bool { return slices.Contains(declared, carried) })
}

func TestTheNotificationsRowDeclaresEachSubjectThatTheStreamCarries(t *testing.T) {
	t.Parallel()
	declared := rowNamed(t, topology.Stream).Stream.Subjects
	if lacked := carriedButNotDeclared(declared); len(lacked) > 0 {
		t.Fatalf("ENVOY_NOTIFICATIONS' row lacks %q, which internal/bus's stream carries", lacked)
	}
	for _, carried := range bus.StreamCarriedSubjects() {
		without := slices.DeleteFunc(slices.Clone(declared), func(subject string) bool { return subject == carried })
		if lacked := carriedButNotDeclared(without); !slices.Equal(lacked, []string{carried}) {
			t.Errorf("control: a row without %s lacks %q, want that subject alone", carried, lacked)
		}
	}
}

func TestTheTopologyHoldsOneNotificationStream(t *testing.T) {
	t.Parallel()
	stores := topology.Declared()
	exceptions := map[string][]string{
		topology.CIEventsStream: {"notifications.ci.>"},
		topology.MailboxStream:  {"notifications.envoy.mailbox.session.>"},
	}
	if found := notificationStreamFaults(stores, exceptions); len(found) > 0 {
		t.Fatalf("the streams %v hold subjects under notifications.", found)
	}
	subjects := rowNamed(t, topology.Stream).Stream.Subjects
	for _, subject := range subjects {
		if strings.HasPrefix(subject, "private.") && subject != bus.PrivateLegionWakeSubjects() {
			t.Errorf("ENVOY_NOTIFICATIONS carries the private pattern %q, want none but the private wakes", subject)
		}
	}
	captures := func(patterns []string, topic string) int {
		count := 0
		for _, pattern := range patterns {
			if bus.SubjectContains(pattern, topic) {
				count++
			}
		}
		return count
	}
	for _, topic := range []string{
		"notifications.envoy.deadletter.ses_a.ctx_a",
		"notifications.envoy.deadletter.r.ctx_a",
		"notifications.envoy.agentinput.cut",
		"notifications.envoy.brokerwake.INFRA",
		"notifications.envoy.notice.INFRA.ses_a",
		"notifications.legion.infra.input.v1.ses_a.message",
		"private.INFRA.notifications.legion.wake",
	} {
		if count := captures(subjects, topic); count != 1 {
			t.Errorf("ENVOY_NOTIFICATIONS captures %s with %d subjects, want exactly one", topic, count)
		}
	}
	for _, topic := range []string{
		"notifications.envoy.mailbox.ses_a.ctx_a",
		"notifications.envoy.agentinput.cut.extra",
		"notifications.envoy.fanout.owner.0",
		"notifications.envoy.context.ses_a.ctx_a",
		"notifications.envoy.authority.repository.acme.widgets",
		"notifications.envoy.authority.pass",
		"notifications.envoy.retire",
		"notifications.envoy.retire.ses_a",
		"notifications.envoy.catchup.visibility",
		"notifications.envoy.catchup.witness",
		"notifications.envoy.control.catchup.witness",
		"notifications.envoy.control.fanout.pass",
		"notifications.envoy.deadletter.ses_a",
		"notifications.envoy.deadletter.r.INFRA.reviewer",
		"notifications.envoy.mark.ses_a",
		"notifications.envoy.mark.owner.daemon.ses_a",
		"notifications.envoy.ownerwake.daemon",
		"notifications.role.INFRA.reviewer",
		"private.INFRA.notifications.agent.ses_a",
		"private.INFRA.notifications.legion.infra.wake",
		"private.IN.FRA.notifications.legion.infra.wake",
	} {
		if captures(subjects, topic) != 0 {
			t.Errorf("ENVOY_NOTIFICATIONS captures %s, want it excluded", topic)
		}
	}
	for _, broad := range []string{"notifications.envoy.>", "notifications.ci.>"} {
		if slices.Contains(subjects, broad) {
			t.Errorf("ENVOY_NOTIFICATIONS captures %s, which no row may", broad)
		}
	}
	stream := func(name string, subjects ...string) topology.Store {
		return topology.Store{Stream: &nats.StreamConfig{Name: name, Subjects: subjects}}
	}
	if got := notificationStreamFaults(append(slices.Clone(stores), stream("ENVOY_THIRD", "notifications.envoy.mailbox.third.>")), exceptions); !slices.Equal(got, []string{"ENVOY_THIRD"}) {
		t.Fatalf("control: a third stream under ENVOY_MAILBOXES' family is named %v", got)
	}
	widened := topology.Declared()
	i := rowIndex(t, widened, topology.MailboxStream)
	config := *widened[i].Stream
	config.Subjects = append(slices.Clone(config.Subjects), "notifications.envoy.mailbox.role.>")
	widened[i].Stream = &config
	if got := notificationStreamFaults(widened, exceptions); !slices.Equal(got, []string{topology.MailboxStream}) {
		t.Fatalf("control: role mail on ENVOY_MAILBOXES is named %v", got)
	}
	undeclared := maps.Clone(exceptions)
	delete(undeclared, topology.MailboxStream)
	if got := notificationStreamFaults(stores, undeclared); !slices.Equal(got, []string{topology.MailboxStream}) {
		t.Fatalf("control: with no exception for ENVOY_MAILBOXES the check names %v, want ENVOY_MAILBOXES", got)
	}
}

func overlaps(stores []topology.Store) []string {
	var found []string
	for i, a := range stores {
		for _, b := range stores[i+1:] {
			for _, x := range a.Config().Subjects {
				for _, y := range b.Config().Subjects {
					if topology.SubjectsOverlap(x, y) {
						found = append(found, a.Name()+" "+x+" overlaps "+b.Name()+" "+y)
					}
				}
			}
		}
	}
	return found
}

func TestTheDeclaredStreamsOverlapNoSubject(t *testing.T) {
	t.Parallel()
	if found := overlaps(topology.Declared()); len(found) > 0 {
		t.Fatalf("declared subjects overlap: %v", found)
	}
	widened := topology.Declared()
	i := rowIndex(t, widened, topology.Stream)
	config := *widened[i].Stream
	const copies = "notifications.envoy.mailbox.session.>"
	config.Subjects = append(slices.Clone(config.Subjects), copies)
	widened[i].Stream = &config
	if found, want := overlaps(widened), []string{topology.Stream + " " + copies + " overlaps " + topology.MailboxStream + " " + copies}; !slices.Equal(found, want) {
		t.Fatalf("control: ENVOY_NOTIFICATIONS on %s is found overlapping %v, want %v", copies, found, want)
	}
	for _, row := range []struct {
		a, b string
		want bool
	}{
		{"a.b", "a.b", true}, {"a.*", "a.b", true}, {"a.>", "a.b.c", true}, {"a.>", "a", false},
		{"a.*", "a.b.c", false}, {"*.b", "a.*", true}, {"a.b", "a.c", false}, {">", "x", true},
		{"$KV.b.>", "$KV.c.>", false}, {"a.*.c", "a.>", true}, {"a.b", "a.b.c", false},
		{"n.e.deadletter.*.*", "n.e.deadletter.r.*.*", false},
	} {
		if got := topology.SubjectsOverlap(row.a, row.b); got != row.want || topology.SubjectsOverlap(row.b, row.a) != row.want {
			t.Errorf("SubjectsOverlap(%q, %q) = %t, want %t both ways", row.a, row.b, got, row.want)
		}
	}
}

func TestTheNotificationStreamKeepsItsDuplicateWindowEqualToItsAge(t *testing.T) {
	t.Parallel()
	config := rowNamed(t, topology.Stream).Config()
	if config.Duplicates != config.MaxAge || config.MaxAge != 72*time.Hour {
		t.Fatalf("ENVOY_NOTIFICATIONS keeps a duplicate window of %s and an age of %s, want both 72h", config.Duplicates, config.MaxAge)
	}
}

func notificationFaults(row topology.Store) []string {
	config := row.Config()
	var found []string
	fault := func(format string, args ...any) { found = append(found, fmt.Sprintf(format, args...)) }
	if config.MaxMsgsPerSubject != -1 {
		fault("max_msgs_per_subject %d, want -1", config.MaxMsgsPerSubject)
	}
	if config.AllowRollup || config.AllowDirect || config.DenyDelete || config.DenyPurge || config.AllowMsgTTL {
		fault("roll-ups %t, direct gets %t, deny delete %t, deny purge %t and message TTLs %t, want all false until the switch", config.AllowRollup, config.AllowDirect, config.DenyDelete, config.DenyPurge, config.AllowMsgTTL)
	}
	if row.AllowAtomic {
		fault("allow_atomic true, want false")
	}
	if config.SubjectDeleteMarkerTTL != 0 {
		fault("a subject delete-marker TTL %s", config.SubjectDeleteMarkerTTL)
	}
	lanes := []string{"notifications.envoy.brokerwake.>", "notifications.envoy.notice.>"}
	if !slices.Equal(row.HeldSubjects, lanes) {
		fault("held subjects %v, want the keyed lanes %v", row.HeldSubjects, lanes)
	}
	for _, subject := range row.HeldSubjects {
		if !slices.Contains(config.Subjects, subject) {
			fault("held subject %s outside the row's subjects", subject)
		}
		if slices.Contains(row.CreateConfig().Subjects, subject) {
			fault("a create sends the held subject %s", subject)
		}
	}
	return found
}

func TestTheNotificationRowHoldsItsBehavioralContract(t *testing.T) {
	t.Parallel()
	row := rowNamed(t, topology.Stream)
	if found := notificationFaults(row); len(found) > 0 {
		t.Fatalf("ENVOY_NOTIFICATIONS' row breaks its contract: %v", found)
	}
	for _, control := range []struct {
		name   string
		change func(*topology.Store)
	}{
		{"one message a subject", func(row *topology.Store) { row.Stream.MaxMsgsPerSubject = 1 }},
		{"direct gets", func(row *topology.Store) { row.Stream.AllowDirect = true }},
		{"atomic batches", func(row *topology.Store) { row.AllowAtomic = true }},
		{"a held capture applied", func(row *topology.Store) { row.HeldSubjects = row.HeldSubjects[1:] }},
	} {
		faulted := rowNamed(t, topology.Stream)
		stream := *faulted.Stream
		faulted.Stream = &stream
		control.change(&faulted)
		if got := notificationFaults(faulted); len(got) != 1 {
			t.Errorf("control: %s names %v, want one fault", control.name, got)
		}
	}
}

func TestTheClickHouseNotificationsDurableIsTheListenersDeclaration(t *testing.T) {
	t.Parallel()
	row := rowNamed(t, topology.Stream)
	var declared *nats.ConsumerConfig
	for _, consumer := range row.Consumers {
		if consumer.Config.Durable == topology.ClickHouseNotificationsDurable {
			declared = &consumer.Config
		}
	}
	if readers := len(topology.FanoutLogReaders()); declared == nil || len(row.Consumers) != 1+readers {
		t.Fatalf("ENVOY_NOTIFICATIONS declares %v, want clickhouse-notifications and fan-out's %d readers", row.Consumers, readers)
	}
	sameAsListener := func(config nats.ConsumerConfig) bool {
		want := bus.ClickHouseDurableConfig()
		config.FilterSubjects = slices.Sorted(slices.Values(config.FilterSubjects))
		want.FilterSubjects = slices.Sorted(slices.Values(want.FilterSubjects))
		return reflect.DeepEqual(config, want)
	}
	if !sameAsListener(*declared) {
		t.Fatalf("the row declares clickhouse-notifications as %+v, internal/bus %+v", *declared, bus.ClickHouseDurableConfig())
	}
	if got, want := len(declared.FilterSubjects), len(bus.ClickHouseFilters()); got != want {
		t.Fatalf("the row declares %d filters, internal/bus %d", got, want)
	}
	narrowed := *declared
	narrowed.FilterSubjects = narrowed.FilterSubjects[1:]
	if sameAsListener(narrowed) {
		t.Fatal("control: a declaration with a filter fewer reads as the listener's")
	}
}

func TestOnlyTheStoresWhoseReadersNeedAStreamIDAdoptOne(t *testing.T) {
	t.Parallel()
	var adopting []string
	for _, store := range topology.Declared() {
		if store.AdoptsStreamID() {
			adopting = append(adopting, store.Name())
		}
	}
	want := []string{topology.Stream, topology.MailboxStream, "KV_" + topology.PresenceBucket, "KV_envoy_transfers",
		"KV_" + topology.PrivateProjectsBucket, "KV_" + topology.SessionRecordsBucket, "KV_" + topology.FanoutStateBucket}
	if !slices.Equal(adopting, want) {
		t.Fatalf("the stores that are given a stream id where they hold none are %v, want %v", adopting, want)
	}
}

type pinnedStore struct {
	Name         string                `json:"name"`
	BackedUp     bool                  `json:"backed_up,omitempty"`
	Config       nats.StreamConfig     `json:"config"`
	AllowAtomic  bool                  `json:"allow_atomic,omitempty"`
	HeldSubjects []string              `json:"held_subjects,omitempty"`
	Reserved     bool                  `json:"reserved,omitempty"`
	Copied       bool                  `json:"copied,omitempty"`
	Consumers    []nats.ConsumerConfig `json:"consumers,omitempty"`
}

type pinnedRendering struct {
	Version string        `json:"version"`
	Inputs  string        `json:"inputs"`
	Stores  []pinnedStore `json:"stores"`
}

func render(t *testing.T, stores []topology.Store, inputs topology.Inputs) pinnedRendering {
	t.Helper()
	rendering := pinnedRendering{Version: topology.Version, Inputs: topology.InputsDigest(inputs)}
	for _, store := range stores {
		pinned := pinnedStore{Name: store.Name(), BackedUp: store.BackedUp, Config: store.Config(), AllowAtomic: store.AllowAtomic,
			HeldSubjects: store.HeldSubjects, Reserved: store.Reserved, Copied: store.Copied}
		for _, consumer := range store.Consumers {
			pinned.Consumers = append(pinned.Consumers, consumer.Config)
		}
		rendering.Stores = append(rendering.Stores, pinned)
	}
	raw, err := json.Marshal(rendering)
	if err != nil {
		t.Fatalf("render the table: %v", err)
	}
	var read pinnedRendering
	if err := json.Unmarshal(raw, &read); err != nil {
		t.Fatalf("read the rendering back: %v", err)
	}
	return read
}

func TestTheTopologyEqualsItsVersionsPinnedRendering(t *testing.T) {
	t.Parallel()
	file, err := os.Open("testdata/version-" + topology.Version + ".json")
	if err != nil {
		t.Fatalf("version %s has no pinned rendering: %v", topology.Version, err)
	}
	defer file.Close()
	decoder := json.NewDecoder(file)
	decoder.DisallowUnknownFields()
	var pinned pinnedRendering
	if err := decoder.Decode(&pinned); err != nil {
		t.Fatalf("decode the pinned rendering: %v", err)
	}
	got := render(t, topology.Declared(), topology.DefaultInputs())
	if !reflect.DeepEqual(got, pinned) {
		gotJSON, _ := json.MarshalIndent(got, "", "  ")
		t.Fatalf("the table renders other than version %s's pin; a change of a row takes a new version and pin. It renders:\n%s", topology.Version, gotJSON)
	}
	changed := topology.Declared()
	stream := *changed[0].Stream
	stream.MaxBytes++
	changed[0].Stream = &stream
	if reflect.DeepEqual(render(t, changed, topology.DefaultInputs()), pinned) {
		t.Fatal("control: a changed byte limit renders as the pin")
	}
	atomic := topology.Declared()
	atomic[0].AllowAtomic = true
	if reflect.DeepEqual(render(t, atomic, topology.DefaultInputs()), pinned) {
		t.Fatal("control: a row taking atomic batch publishes renders as the pin")
	}
	longer := topology.Inputs{SessionMaxAge: 3 * time.Hour}
	if reflect.DeepEqual(render(t, topology.DeclaredFor(longer), longer), pinned) {
		t.Fatal("control: another session age renders as the pin")
	}
	for _, store := range topology.DeclaredFor(longer) {
		if store.Config().Metadata[topology.InputsMetadataKey] == pinned.Inputs {
			t.Errorf("%s keeps the default inputs' digest at another session age", store.Name())
		}
	}
	if topology.InputsDigest(topology.Inputs{}) != topology.InputsDigest(topology.DefaultInputs()) {
		t.Error("unset inputs digest other than the defaults")
	}
	if !strings.HasPrefix(pinned.Inputs, "sha256:") {
		t.Errorf("the inputs digest %q is no sha256 digest", pinned.Inputs)
	}
}

type measuredFixture struct {
	Readings []struct {
		Name            string       `json:"name"`
		Query           string       `json:"query"`
		EvaluatedAtUnix int64        `json:"evaluatedAtUnix"`
		EvaluatedAt     string       `json:"evaluatedAt"`
		Response        promResponse `json:"response"`
	} `json:"readings"`
}

type promResponse struct {
	Status string `json:"status"`
	Data   struct {
		Result []struct {
			Metric struct {
				StreamName string `json:"stream_name"`
			} `json:"metric"`
			Value [2]any `json:"value"`
		} `json:"result"`
	} `json:"data"`
}

func (r promResponse) values(t *testing.T, at int64) map[string]string {
	t.Helper()
	if r.Status != "success" {
		t.Fatalf("the answer's status is %q", r.Status)
	}
	values := map[string]string{}
	for _, result := range r.Data.Result {
		when, ok := result.Value[0].(float64)
		value, isText := result.Value[1].(string)
		if !ok || !isText || int64(when) != at {
			t.Fatalf("the answer for %s is %v, want a value evaluated at %d", result.Metric.StreamName, result.Value, at)
		}
		values[result.Metric.StreamName] = value
	}
	return values
}

func measured(t *testing.T) (map[string]map[string]string, time.Time) {
	t.Helper()
	raw, err := os.ReadFile("testdata/measured-2026-12-10.json")
	if err != nil {
		t.Fatalf("read the fixture: %v", err)
	}
	var fixture measuredFixture
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatalf("decode the fixture: %v", err)
	}
	readings := map[string]map[string]string{}
	var bytesAt time.Time
	for _, reading := range fixture.Readings {
		evaluated, err := time.Parse(time.RFC3339, reading.EvaluatedAt)
		if err != nil || evaluated.Unix() != reading.EvaluatedAtUnix || reading.Query == "" {
			t.Fatalf("the fixture's %s reading names time %s and Unix %d (%v) and query %q", reading.Name, reading.EvaluatedAt, reading.EvaluatedAtUnix, err, reading.Query)
		}
		readings[reading.Name] = reading.Response.values(t, reading.EvaluatedAtUnix)
		if reading.Name == "bytes" {
			bytesAt = evaluated
		}
	}
	for _, name := range []string{"bytes", "windowStartBytes", "subjects"} {
		if len(readings[name]) == 0 {
			t.Fatalf("the fixture holds no reading %q", name)
		}
	}
	return readings, bytesAt
}

func exact(t *testing.T, value string) *big.Rat {
	t.Helper()
	rat, ok := new(big.Rat).SetString(value)
	if !ok {
		t.Fatalf("the fixture's value %q is no decimal number", value)
	}
	return rat
}

func measuredFaults(stores []topology.Store, readings map[string]map[string]string, at time.Time) []string {
	var found []string
	for _, store := range stores {
		name := store.Name()
		_, held := readings["windowStartBytes"][name]
		switch {
		case !held && store.Measured != nil:
			found = append(found, name+" states a size production did not hold for 7 days")
		case held && store.Measured == nil:
			found = append(found, name+" states no measured size")
		case held:
			m := store.Measured
			if readings["bytes"][name] != uintText(m.Bytes) || readings["subjects"][name] != uintText(m.Subjects) || !m.EvaluatedAt.Equal(at) {
				found = append(found, name+" states "+uintText(m.Bytes)+" B and "+uintText(m.Subjects)+" subjects, the fixture "+readings["bytes"][name]+" and "+readings["subjects"][name])
			}
		}
	}
	return found
}

func uintText(n uint64) string { return new(big.Int).SetUint64(n).String() }

func TestEveryMeasuredRowHoldsItsSubjectCount(t *testing.T) {
	t.Parallel()
	readings, at := measured(t)
	stores := topology.Declared()
	if found := measuredFaults(stores, readings, at); len(found) > 0 {
		t.Fatalf("measured rows disagree with the fixture: %v", found)
	}
	for name := range readings["windowStartBytes"] {
		if !slices.ContainsFunc(stores, func(store topology.Store) bool { return store.Name() == name }) {
			t.Errorf("production held %s for 7 days, and the table has no row of it", name)
		}
	}
	faulted := topology.Declared()
	i := rowIndex(t, faulted, topology.Stream)
	changed := *faulted[i].Measured
	changed.Subjects++
	faulted[i].Measured = &changed
	if got := measuredFaults(faulted, readings, at); len(got) != 1 {
		t.Fatalf("control: a changed subject count on %s is named %v", faulted[i].Name(), got)
	}
}

func TestEveryProductionStoreHasARow(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("testdata/production-stores.json")
	if err != nil {
		t.Fatalf("read the fixture: %v", err)
	}
	var fixture struct {
		Query           string       `json:"query"`
		EvaluatedAtUnix int64        `json:"evaluatedAtUnix"`
		Response        promResponse `json:"response"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatalf("decode the fixture: %v", err)
	}
	production := fixture.Response.values(t, fixture.EvaluatedAtUnix)
	if len(production) == 0 || fixture.Query == "" {
		t.Fatal("the fixture names no production store")
	}
	missing := func(stores []topology.Store) []string {
		declared := map[string]bool{}
		for _, store := range stores {
			declared[store.Name()] = true
		}
		var names []string
		for name := range production {
			if !declared[name] {
				names = append(names, name)
			}
		}
		return names
	}
	if names := missing(topology.Declared()); len(names) > 0 {
		t.Errorf("production holds %v, and the table has no row of them", names)
	}
	stores := topology.Declared()
	without := slices.Delete(stores, rowIndex(t, stores, "KV_"+topology.RoleClaimBucket), rowIndex(t, stores, "KV_"+topology.RoleClaimBucket)+1)
	if names := missing(without); !slices.Equal(names, []string{"KV_" + topology.RoleClaimBucket}) {
		t.Fatalf("control: a table without the role bucket's row misses %v", names)
	}
}

func markerRows(stores []topology.Store) []string {
	var names []string
	for _, store := range stores {
		if store.Config().SubjectDeleteMarkerTTL != 0 {
			names = append(names, store.Name())
		}
	}
	return names
}

func TestEveryDeclaredRowLeavesSubjectDeleteMarkerTTLUnset(t *testing.T) {
	t.Parallel()
	stores := topology.Declared()
	if marked := markerRows(stores); len(marked) > 0 {
		t.Fatalf("the rows %v set subject_delete_marker_ttl, which no row may set", marked)
	}
	faulted := topology.Declared()
	marked := *faulted[0].Stream
	marked.SubjectDeleteMarkerTTL = time.Minute
	faulted[0].Stream = &marked
	if got, want := markerRows(faulted), []string{faulted[0].Name()}; !slices.Equal(got, want) {
		t.Fatalf("fault control: with subject_delete_marker_ttl set on %s the check names %v, want %v", faulted[0].Name(), got, want)
	}
}

func historyRows(stores []topology.Store) []string {
	var names []string
	for _, store := range stores {
		if store.Bucket != nil && store.Config().MaxMsgsPerSubject > 1 {
			names = append(names, store.Name())
		}
	}
	return names
}

func TestEveryDeclaredBucketKeepsOneRecordPerKey(t *testing.T) {
	t.Parallel()
	stores := topology.Declared()
	if kept := historyRows(stores); len(kept) > 0 {
		t.Fatalf("the bucket rows %v keep more than one record per key, and each row counts one", kept)
	}
	faulted := topology.Declared()
	bucket := rowIndex(t, faulted, "KV_"+topology.InterestBucket)
	kept := *faulted[bucket].Bucket
	kept.History = 2
	faulted[bucket].Bucket = &kept
	if got, want := historyRows(faulted), []string{faulted[bucket].Name()}; !slices.Equal(got, want) {
		t.Fatalf("fault control: with history 2 on %s the check names %v, want %v", faulted[bucket].Name(), got, want)
	}
}

func copiedBucketFaults(stores []topology.Store) []string {
	var found []string
	for _, store := range stores {
		if store.Bucket == nil || !slices.Contains(bus.CopiedBuckets(), store.Bucket.Bucket) {
			continue
		}
		if store.AllowAtomic {
			found = append(found, store.Name()+" declares allow_atomic")
		}
		if store.NoRollup {
			found = append(found, store.Name()+" refuses allow_rollup_hdrs")
		}
	}
	return found
}

func TestCopiedBucketsDeclareOnlySettingsTheirCreateCanSend(t *testing.T) {
	t.Parallel()
	if found := copiedBucketFaults(topology.Declared()); len(found) > 0 {
		t.Fatalf("copied buckets declare settings their create cannot send: %v", found)
	}
	copied := bus.CopiedBuckets()
	if len(copied) == 0 {
		t.Fatal("no copied bucket, so the controls would check nothing")
	}
	for _, control := range []struct {
		field string
		set   func(*topology.Store)
	}{
		{"allow_atomic", func(row *topology.Store) { row.AllowAtomic = true }},
		{"allow_rollup_hdrs", func(row *topology.Store) { row.NoRollup = true }},
	} {
		rows := topology.Declared()
		for i := range rows {
			if rows[i].Bucket != nil && rows[i].Bucket.Bucket == copied[0] {
				control.set(&rows[i])
			}
		}
		if found := copiedBucketFaults(rows); len(found) != 1 ||
			!strings.Contains(found[0], "KV_"+copied[0]) || !strings.Contains(found[0], control.field) {
			t.Errorf("fault control: %s names %v, want the copied bucket alone", control.field, found)
		}
	}
}

func markedRows(stores []topology.Store, marked func(topology.Store) bool) []string {
	var names []string
	for _, store := range stores {
		if marked(store) {
			names = append(names, store.Name())
		}
	}
	slices.Sort(names)
	return names
}

func setRow(stores []topology.Store, name string, change func(*topology.Store)) {
	for i := range stores {
		if stores[i].Name() == name {
			change(&stores[i])
		}
	}
}

// The rows marked Copied are the buckets a listener copies, bus.CopiedBuckets, each once, and no
// other: no apply makes such a bucket, so a copied bucket left unmarked would be made again empty,
// and a marked bucket no listener copies would never be made. The controls unmark one copied
// bucket and mark another bucket.
func TestTheCopiedRowsAreTheBucketsAListenerCopies(t *testing.T) {
	t.Parallel()
	copied := func(store topology.Store) bool { return store.Copied }
	var want []string
	for _, bucket := range bus.CopiedBuckets() {
		want = append(want, "KV_"+bucket)
	}
	slices.Sort(want)
	if got := markedRows(topology.Declared(), copied); !slices.Equal(got, want) {
		t.Fatalf("the rows marked Copied are %v, want the buckets a listener copies, %v", got, want)
	}
	for _, control := range []struct {
		name, row string
		change    func(*topology.Store)
	}{
		{"a copied bucket unmarked", "KV_" + topology.RoleClaimBucket, func(row *topology.Store) { row.Copied = false }},
		{"another bucket marked", "KV_" + topology.ListenerStateBucket, func(row *topology.Store) { row.Copied = true }},
	} {
		rows := topology.Declared()
		setRow(rows, control.row, control.change)
		if got := markedRows(rows, copied); slices.Equal(got, want) {
			t.Errorf("control: %s still reads as the copied buckets, %v", control.name, got)
		}
	}
}

// The rows marked Reserved are ENVOY_MAILBOXES' and ENVOY_NOTIFICATIONS', the two that the topology
// Job holds until its stack's cut, and no other. The controls unmark the notification stream and
// mark the CI events stream.
func TestTheReservedRowsAreTheMailboxAndNotificationStreams(t *testing.T) {
	t.Parallel()
	reserved := func(store topology.Store) bool { return store.Reserved }
	want := []string{"ENVOY_MAILBOXES", "ENVOY_NOTIFICATIONS"}
	rows := topology.Declared
	if got := markedRows(rows(), reserved); !slices.Equal(got, want) {
		t.Fatalf("the rows marked Reserved are %v, want %v", got, want)
	}
	for _, control := range []struct {
		name, row string
		change    func(*topology.Store)
	}{
		{"the notification stream unmarked", topology.Stream, func(row *topology.Store) { row.Reserved = false }},
		{"the CI events stream marked", topology.CIEventsStream, func(row *topology.Store) { row.Reserved = true }},
	} {
		changed := rows()
		setRow(changed, control.row, control.change)
		if got := markedRows(changed, reserved); slices.Equal(got, want) {
			t.Errorf("control: %s still reads as the reserved rows, %v", control.name, got)
		}
	}
}

// An empty stream of any other row keeps its larger limit: one of role mail is often empty, and an apply
// of an older release would lower its limit. The control allows it for the mailbox stream.
func TestOnlyTheCICopiesRowLowersAnEmptyStreamsLimit(t *testing.T) {
	t.Parallel()
	lowers := func(store topology.Store) bool { return store.LowersWhenEmpty }
	want := []string{topology.CICopiesStream}
	if got := markedRows(topology.Declared(), lowers); !slices.Equal(got, want) {
		t.Fatalf("the rows marked LowersWhenEmpty are %v, want %v", got, want)
	}
	changed := topology.Declared()
	setRow(changed, topology.MailboxStream, func(row *topology.Store) { row.LowersWhenEmpty = true })
	if got := markedRows(changed, lowers); slices.Equal(got, want) {
		t.Errorf("control: the mailbox stream marked still reads as %v", got)
	}
}

func TestTheMailboxStreamOwesNoNumber(t *testing.T) {
	t.Parallel()
	if owed := rowNamed(t, topology.MailboxStream).Owed(); len(owed) > 0 {
		t.Errorf("ENVOY_MAILBOXES waits for %v, want no owed number", owed)
	}
}

func TestABucketRowCanRefuseRollups(t *testing.T) {
	t.Parallel()
	row := topology.Store{Bucket: &nats.KeyValueConfig{Bucket: "no_rollup_profile", MaxBytes: mib}}
	plain := row.Config()
	if !plain.AllowRollup {
		t.Fatal("the default bucket refuses roll-ups")
	}
	row.NoRollup = true
	rendered := row.Config()
	if rendered.AllowRollup || row.CreateConfig().AllowRollup {
		t.Fatal("a no-rollup bucket renders with allow_rollup_hdrs")
	}
	plain.AllowRollup = false
	if !reflect.DeepEqual(plain, rendered) {
		t.Fatalf("NoRollup changes another bucket setting: got %+v, want %+v", rendered, plain)
	}
}

// The presence row holds the settings of its spec: a bucket named envoy_presence of history 1, an age
// of one hour, file storage and 3 replicas, at the 64 MiB floor, with rollup headers refused, which
// a bucket row allows by default, and no subject delete marker.
func TestThePresenceRowHoldsItsSpec(t *testing.T) {
	t.Parallel()
	row := rowNamed(t, "KV_envoy_presence")
	if row.Bucket == nil || row.Stream != nil {
		t.Fatalf("the presence row sets a stream (%t) and a bucket (%t), want the bucket form alone", row.Stream != nil, row.Bucket != nil)
	}
	got := row.Config()
	want := topology.Store{Bucket: &nats.KeyValueConfig{
		Bucket: "envoy_presence", History: 1, TTL: time.Hour, MaxBytes: 64 * mib, Storage: nats.FileStorage, Replicas: 3,
	}}.Config()
	want.AllowRollup = false
	want.Metadata = got.Metadata
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the presence row renders\n%+v\nwant the bucket's stream with rollup headers refused\n%+v", got, want)
	}
}

func TestTheOwningCodeBucketsKeepTheirStorageAndHistory(t *testing.T) {
	t.Parallel()
	for _, want := range []nats.KeyValueConfig{
		{Bucket: "envoy_merge_state", Storage: nats.FileStorage, History: 1, Replicas: 3},
		{Bucket: "envoy_webhook_redelivery", Storage: nats.FileStorage, History: 1, Replicas: 3, TTL: 72 * time.Hour},
	} {
		t.Run(want.Bucket, func(t *testing.T) {
			row := rowNamed(t, "KV_"+want.Bucket)
			if row.Bucket == nil || row.Stream != nil || row.Object != nil {
				t.Fatal("the owning code's store must be a bucket row")
			}
			got := row.Bucket
			if got.Storage != want.Storage || got.History != want.History || got.Replicas != want.Replicas || got.TTL != want.TTL {
				t.Errorf("bucket settings = %+v; want storage %v, history %d, replicas %d, age %s",
					*got, want.Storage, want.History, want.Replicas, want.TTL)
			}
			cfg := row.Config()
			if cfg.Storage != nats.FileStorage || cfg.MaxMsgsPerSubject != 1 {
				t.Errorf("stream storage = %v, history = %d; want file storage and one value per key",
					cfg.Storage, cfg.MaxMsgsPerSubject)
			}
		})
	}
}
