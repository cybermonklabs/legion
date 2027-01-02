package topology_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/eventline/eventlinetest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/topology"
)

type createOnlyFixture struct {
	url  string
	next atomic.Uint32
}

func TestCreateOnly(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	fixture := createOnlyFixture{url: url}
	t.Run("MakesAMissingStoreExactlyAsDeclared", fixture.makesMissingStore)
	t.Run("ReportsAHeldStoresDifferencesAndChangesNothing", fixture.reportsDifferences)
	t.Run("ComparesAConsumersLimitOfUnacknowledgedDeliveriesWithItsRow", fixture.comparesAckLimit)
	t.Run("ReadsAgainAStoreACreateFindsHeld", fixture.readsAgain)
	t.Run("NamesACreateThatDrewNoAnswer", fixture.namesUnansweredCreate)
}

func (f *createOnlyFixture) connect(t *testing.T) (*nats.Conn, topology.Store) {
	t.Helper()
	conn := testnats.Connect(t, f.url)
	t.Cleanup(conn.Close)
	id := f.next.Add(1)
	return conn, createOnlyRow(fmt.Sprintf("CREATE_ONLY_%d", id), fmt.Sprintf("create-only.%d.>", id))
}

func createOnlyRow(stream, subject string) topology.Store {
	return topology.Store{
		Stream: &nats.StreamConfig{
			Name: stream, Subjects: []string{subject}, Retention: nats.LimitsPolicy,
			Storage: nats.FileStorage, Replicas: 1, Discard: nats.DiscardOld, MaxAge: time.Hour,
			Duplicates: 2 * time.Minute, MaxBytes: 1 << 20,
		},
		Consumers: []topology.Consumer{{Config: nats.ConsumerConfig{
			Durable: "create-only-reader", AckPolicy: nats.AckExplicitPolicy, FilterSubject: subject, AckWait: time.Minute,
		}}},
	}
}

func (f *createOnlyFixture) makesMissingStore(t *testing.T) {
	t.Parallel()
	conn, row := f.connect(t)
	changes, differences, err := reconcile.CreateOnly(testwait.Context(t), conn, row)
	if err != nil || len(differences) != 0 || len(changes) != 2 {
		t.Fatalf("CreateOnly made %v and found %v (%v), want the stream and its consumer made", changes, differences, err)
	}
	if found, err := reconcile.Check(testwait.Context(t), conn, []topology.Store{row}, reconcile.Options{}); err != nil || len(found) != 0 {
		t.Fatalf("Check finds %v (%v) after CreateOnly, want nothing", found, err)
	}
	identity := func() string {
		t.Helper()
		js, err := conn.JetStream(testnats.MaxWait(t))
		if err != nil {
			t.Fatal(err)
		}
		info, err := js.StreamInfo(row.Name(), testnats.MaxWait(t))
		if err != nil {
			t.Fatal(err)
		}
		return info.Config.Metadata[topology.StreamIDMetadataKey]
	}
	made := identity()
	if !streamID.MatchString(made) {
		t.Fatalf("CreateOnly made the stream with %s %q, want a fresh 32-hex identity", topology.StreamIDMetadataKey, made)
	}
	if changes, differences, err := reconcile.CreateOnly(testwait.Context(t), conn, row); err != nil || len(changes) != 0 || len(differences) != 0 {
		t.Fatalf("a second CreateOnly made %v and found %v (%v), want nothing", changes, differences, err)
	}
	if again := identity(); again != made {
		t.Fatalf("after a second CreateOnly the identity is %q, want it kept at %q", again, made)
	}
}

func (f *createOnlyFixture) reportsDifferences(t *testing.T) {
	// Run before the parallel cases so the wildcard subscriptions see only this case's requests.
	conn, row := f.connect(t)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	held := row.Config()
	held.MaxBytes = 2 << 20
	if _, err := js.AddStream(&held, testnats.MaxWait(t)); err != nil {
		t.Fatal(err)
	}
	consumer := row.Consumers[0].Config
	consumer.AckWait = 2 * time.Minute
	if _, err := js.AddConsumer(held.Name, &consumer, testnats.MaxWait(t)); err != nil {
		t.Fatal(err)
	}
	updates, err := conn.SubscribeSync("$JS.API.*.UPDATE.>")
	if err != nil {
		t.Fatal(err)
	}
	creates, err := conn.SubscribeSync("$JS.API.CONSUMER.CREATE.>")
	if err != nil {
		t.Fatal(err)
	}
	changes, differences, err := reconcile.CreateOnly(testwait.Context(t), conn, row)
	if err != nil || len(changes) != 0 {
		t.Fatalf("CreateOnly made %v (%v), want nothing made", changes, err)
	}
	fields := map[string]bool{}
	for _, difference := range differences {
		fields[difference.Consumer+"/"+difference.Field] = true
	}
	if !fields["/max_bytes"] || !fields["create-only-reader/ack_wait"] || len(differences) != 2 {
		t.Fatalf("CreateOnly found %v, want the stream's max_bytes and the consumer's ack_wait", differences)
	}
	if err := conn.Flush(); err != nil {
		t.Fatal(err)
	}
	for _, sub := range []*nats.Subscription{updates, creates} {
		if msg, err := sub.NextMsg(0); err == nil {
			t.Errorf("CreateOnly sent %s: %s", msg.Subject, msg.Data)
		}
	}
	info, err := js.StreamInfo(held.Name, testnats.MaxWait(t))
	if err != nil || info.Config.MaxBytes != 2<<20 {
		t.Fatalf("the stream holds %+v (%v) after CreateOnly, want its byte limit of %d", info, err, 2<<20)
	}
}

func (f *createOnlyFixture) comparesAckLimit(t *testing.T) {
	t.Parallel()
	t.Run("made as declared", func(t *testing.T) {
		t.Parallel()
		conn, row := f.connect(t)
		row.Consumers[0].Config.MaxAckPending = 10_000
		if _, differences, err := reconcile.CreateOnly(testwait.Context(t), conn, row); err != nil || len(differences) != 0 {
			t.Fatalf("CreateOnly found %v (%v), want nothing", differences, err)
		}
		if found, err := reconcile.Check(testwait.Context(t), conn, []topology.Store{row}, reconcile.Options{}); err != nil || len(found) != 0 {
			t.Fatalf("Check finds %v (%v) on a consumer made at its declared 10,000, want nothing", found, err)
		}
	})
	t.Run("held at the server's default", func(t *testing.T) {
		t.Parallel()
		conn, row := f.connect(t)
		row.Consumers[0].Config.MaxAckPending = 10_000
		js, err := conn.JetStream(testnats.MaxWait(t))
		if err != nil {
			t.Fatal(err)
		}
		config := row.Config()
		if _, err := js.AddStream(&config, testnats.MaxWait(t)); err != nil {
			t.Fatal(err)
		}
		held := row.Consumers[0].Config
		held.MaxAckPending = 0
		if _, err := js.AddConsumer(config.Name, &held, testnats.MaxWait(t)); err != nil {
			t.Fatal(err)
		}
		found, err := reconcile.Check(testwait.Context(t), conn, []topology.Store{row}, reconcile.Options{})
		want := reconcile.Difference{Stream: config.Name, Consumer: held.Durable, Field: "max_ack_pending", Declared: "10000", Deployed: "1000"}
		if err != nil || len(found) != 1 || found[0] != want {
			t.Fatalf("Check finds %v (%v), want exactly %v", found, err, want)
		}
	})
}

type laggingMember struct {
	reconcile.Requester
	missing map[string]string
	always  bool
}

func (l *laggingMember) RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error) {
	if answer, ok := l.missing[subject]; ok {
		if !l.always {
			delete(l.missing, subject)
		}
		return &nats.Msg{Subject: subject, Data: []byte(answer)}, nil
	}
	return l.Requester.RequestWithContext(ctx, subject, data)
}

const (
	streamNotFound   = `{"error":{"code":404,"err_code":10059,"description":"stream not found"}}`
	consumerNotFound = `{"error":{"code":404,"err_code":10014,"description":"consumer not found"}}`
)

func streamInfoSubject(store topology.Store) string {
	return "$JS.API.STREAM.INFO." + store.Name()
}

func consumerInfoSubject(store topology.Store) string {
	return "$JS.API.CONSUMER.INFO." + store.Name() + "." + store.Consumers[0].Config.Durable
}

func holdAtOtherSettings(t *testing.T, conn *nats.Conn, row topology.Store) {
	t.Helper()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	held := row.Config()
	held.MaxBytes = 2 << 20
	if _, err := js.AddStream(&held, testnats.MaxWait(t)); err != nil {
		t.Fatal(err)
	}
	consumer := row.Consumers[0].Config
	consumer.AckWait = 2 * time.Minute
	if _, err := js.AddConsumer(held.Name, &consumer, testnats.MaxWait(t)); err != nil {
		t.Fatal(err)
	}
}

func (f *createOnlyFixture) readsAgain(t *testing.T) {
	t.Parallel()
	conn, row := f.connect(t)
	holdAtOtherSettings(t, conn, row)
	lagging := &laggingMember{Requester: conn, missing: map[string]string{
		streamInfoSubject(row):   streamNotFound,
		consumerInfoSubject(row): consumerNotFound,
	}}
	changes, differences, err := reconcile.CreateOnly(testwait.Context(t), lagging, row)
	if err != nil || len(changes) != 0 {
		t.Fatalf("CreateOnly after a lagging member's \"not found\" made %v (%v), want nothing made and no error", changes, err)
	}
	if len(lagging.missing) != 0 {
		t.Fatalf("CreateOnly sent no read of %v", lagging.missing)
	}
	fields := map[string]bool{}
	for _, difference := range differences {
		fields[difference.Consumer+"/"+difference.Field] = true
	}
	if !fields["/max_bytes"] || !fields["create-only-reader/ack_wait"] || len(differences) != 2 {
		t.Fatalf("CreateOnly found %v, want the held stream's max_bytes and the held consumer's ack_wait", differences)
	}
}

// A store the hub holds that a lagging member answers "not found" at both reads, the first and the
// one after the create the hub refused because the store exists, ends CreateOnly with an error that
// holds no answer, and each read writes the line of its "not found" answer, the second's included.
//
//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestASecondReadThatFindsNoStoreWritesItsLine(t *testing.T) {
	_, url := testnats.Start(t)
	fixture := createOnlyFixture{url: url}
	for _, row := range []struct {
		name, answer, family string
		subject              func(topology.Store) string
		code                 float64
	}{
		{"the stream", streamNotFound, "STREAM.INFO", streamInfoSubject, 10059},
		{"the consumer", consumerNotFound, "CONSUMER.INFO", consumerInfoSubject, 10014},
	} {
		t.Run(row.name, func(t *testing.T) {
			conn, store := fixture.connect(t)
			holdAtOtherSettings(t, conn, store)
			lines := eventlinetest.Install(t, eventline.Listener, "replica-a", time.Hour)
			lagging := &laggingMember{Requester: conn, missing: map[string]string{row.subject(store): row.answer}, always: true}
			changes, _, err := reconcile.CreateOnly(testwait.Context(t), lagging, store)
			var answer *reconcile.APIError
			if err == nil || errors.As(err, &answer) || len(changes) != 0 {
				t.Fatalf("CreateOnly, whose second read of %s found none, made %v and ended with %v, want nothing made and an error that holds no answer", row.name, changes, err)
			}
			var codes []float64
			for _, line := range lines.Entries(t) {
				if line["event"] == "envoy.jetstream_api_error" && line["family"] == row.family && line["caller"] == "CreateOnly" {
					codes = append(codes, line["code"].(float64))
				}
			}
			if want := []float64{row.code, row.code}; !slices.Equal(codes, want) {
				t.Fatalf("CreateOnly wrote the %s lines with the codes %v, want %v: the first read's and the second's", row.family, codes, want)
			}
		})
	}
}

type answeredCreate struct {
	reconcile.Requester
	subject string
	answer  func(subject string) (*nats.Msg, error)
}

func (a *answeredCreate) RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error) {
	if subject == a.subject {
		return a.answer(subject)
	}
	return a.Requester.RequestWithContext(ctx, subject, data)
}

func (f *createOnlyFixture) namesUnansweredCreate(t *testing.T) {
	t.Parallel()
	lost := errors.New("the request was lost with its connection")
	answered := func(body string) func(string) (*nats.Msg, error) {
		return func(subject string) (*nats.Msg, error) {
			return &nats.Msg{Subject: subject, Data: []byte(body)}, nil
		}
	}
	for _, row := range []struct {
		name       string
		answer     func(string) (*nats.Msg, error)
		unanswered bool
		holds      error
		errCode    uint16
	}{
		{name: "no answer", answer: func(string) (*nats.Msg, error) { return nil, lost }, unanswered: true, holds: lost},
		{name: "an answer that is no JSON", answer: answered("not JSON"), unanswered: true},
		{name: "temporarily unavailable", answer: answered(temporarilyUnavailable), unanswered: true, errCode: reconcile.ErrCodeTemporarilyUnavailable},
		{name: "peer offline", answer: answered(peerOffline), unanswered: true, errCode: reconcile.ErrCodeNoSuitablePeers},
		{name: "insufficient storage", answer: answered(insufficientStorage), errCode: reconcile.ErrCodeNoSuitablePeers},
		{name: "an error answer", answer: answered(`{"error":{"code":503,"err_code":10023,"description":"insufficient resources"}}`), errCode: 10023},
		{name: "no responders", answer: func(string) (*nats.Msg, error) { return nil, nats.ErrNoResponders }, holds: nats.ErrNoResponders},
		{name: "a denied publish", answer: func(subject string) (*nats.Msg, error) {
			return nil, fmt.Errorf("bus: request to %q: %w", subject, bus.ErrPublishDenied)
		}, holds: bus.ErrPublishDenied},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			conn, store := f.connect(t)
			consumer := store.Consumers[0].Config
			subject := "$JS.API.CONSUMER.CREATE." + store.Name() + "." + consumer.Durable + "." + consumer.FilterSubject
			changes, _, err := reconcile.CreateOnly(testwait.Context(t), &answeredCreate{Requester: conn, subject: subject, answer: row.answer}, store)
			var unanswered *reconcile.UnansweredCreate
			got := errors.As(err, &unanswered)
			if err == nil || got != row.unanswered || len(changes) != 1 {
				t.Fatalf("CreateOnly after a consumer create of %s made %v and ended with %v (an UnansweredCreate: %t), want the stream made and an UnansweredCreate %t", row.name, changes, err, got, row.unanswered)
			}
			want := reconcile.Change{Stream: store.Name(), Consumer: consumer.Durable}
			if row.unanswered && unanswered.Change != want {
				t.Fatalf("the UnansweredCreate names %+v, want %+v", unanswered.Change, want)
			}
			if row.holds != nil && !errors.Is(err, row.holds) {
				t.Fatalf("CreateOnly ended with %v, want it to hold %v", err, row.holds)
			}
			var answer *reconcile.APIError
			if row.errCode != 0 && (!errors.As(err, &answer) || answer.ErrCode != row.errCode) {
				t.Fatalf("CreateOnly ended with %v, want the error answer %d inside it", err, row.errCode)
			}
		})
	}
}
