package topology_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/topology"
)

// createOnlyRow is a one-copy stream row with one declared pull durable, as a server of its own
// holds them.
func createOnlyRow() topology.Store {
	return topology.Store{
		Stream: &nats.StreamConfig{
			Name: "CREATE_ONLY", Subjects: []string{"create-only.>"}, Retention: nats.LimitsPolicy,
			Storage: nats.FileStorage, Replicas: 1, Discard: nats.DiscardOld, MaxAge: time.Hour,
			Duplicates: 2 * time.Minute, MaxBytes: 1 << 20,
		},
		Consumers: []topology.Consumer{{Config: nats.ConsumerConfig{
			Durable: "create-only-reader", AckPolicy: nats.AckExplicitPolicy, FilterSubject: "create-only.>", AckWait: time.Minute,
		}}},
	}
}

// A store the hub lacks is made with exactly its row's configuration, its stream and its declared
// consumer, so Check then finds no difference.
func TestCreateOnlyMakesAMissingStoreExactlyAsDeclared(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	row := createOnlyRow()
	changes, differences, err := reconcile.CreateOnly(testwait.Context(t), conn, row)
	if err != nil || len(differences) != 0 || len(changes) != 2 {
		t.Fatalf("CreateOnly made %v and found %v (%v), want the stream and its consumer made", changes, differences, err)
	}
	if found, owed, err := reconcile.Check(testwait.Context(t), conn, []topology.Store{row}, reconcile.FixedNames); err != nil || len(found) != 0 || len(owed) != 0 {
		t.Fatalf("Check finds %v and owes %v (%v) after CreateOnly, want nothing", found, owed, err)
	}
}

// A stream and a consumer the hub holds at other settings than their rows are left as they are:
// CreateOnly returns each difference and sends no update.
func TestCreateOnlyReportsAHeldStoresDifferencesAndChangesNothing(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	row := createOnlyRow()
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

// A consumer's limit of deliveries not yet acknowledged is compared with its row: one declared at
// 10,000 that CreateOnly made reads as no difference, and one the hub holds at nats-server's
// default of 1,000 against a declared 10,000 is a max_ack_pending difference.
func TestAConsumersLimitOfUnacknowledgedDeliveriesIsComparedWithItsRow(t *testing.T) {
	t.Parallel()
	row := createOnlyRow()
	row.Consumers[0].Config.MaxAckPending = 10_000
	t.Run("made as declared", func(t *testing.T) {
		t.Parallel()
		_, url := testnats.Start(t)
		conn := testnats.Connect(t, url)
		t.Cleanup(conn.Close)
		if _, differences, err := reconcile.CreateOnly(testwait.Context(t), conn, row); err != nil || len(differences) != 0 {
			t.Fatalf("CreateOnly found %v (%v), want nothing", differences, err)
		}
		if found, _, err := reconcile.Check(testwait.Context(t), conn, []topology.Store{row}, reconcile.FixedNames); err != nil || len(found) != 0 {
			t.Fatalf("Check finds %v (%v) on a consumer made at its declared 10,000, want nothing", found, err)
		}
	})
	t.Run("held at the server's default", func(t *testing.T) {
		t.Parallel()
		_, url := testnats.Start(t)
		conn := testnats.Connect(t, url)
		t.Cleanup(conn.Close)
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
		found, _, err := reconcile.Check(testwait.Context(t), conn, []topology.Store{row}, reconcile.FixedNames)
		want := reconcile.Difference{Stream: config.Name, Consumer: held.Durable, Field: "max_ack_pending", Declared: "10000", Deployed: "1000"}
		if err != nil || len(found) != 1 || found[0] != want {
			t.Fatalf("Check finds %v (%v), want exactly %v", found, err, want)
		}
	})
}

// laggingMember answers the first info request of each subject in missing with the "not found"
// error of its kind, as a member that has not applied the store's create does, and passes every
// other request to the hub.
type laggingMember struct {
	reconcile.Requester
	missing map[string]string
}

func (l *laggingMember) RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error) {
	if answer, ok := l.missing[subject]; ok {
		delete(l.missing, subject)
		return &nats.Msg{Subject: subject, Data: []byte(answer)}, nil
	}
	return l.Requester.RequestWithContext(ctx, subject, data)
}

// A "not found" answer to the first read of a stream and of a consumer that the hub holds at other
// settings, as a lagging member gives, does not end CreateOnly: the create the hub refuses because
// the store exists is followed by a second read, and CreateOnly returns each difference of the
// store the hub holds and makes nothing.
func TestCreateOnlyReadsAgainAStoreACreateFindsHeld(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	row := createOnlyRow()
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
	lagging := &laggingMember{Requester: conn, missing: map[string]string{
		"$JS.API.STREAM.INFO.CREATE_ONLY":                      `{"error":{"code":404,"err_code":10059,"description":"stream not found"}}`,
		"$JS.API.CONSUMER.INFO.CREATE_ONLY.create-only-reader": `{"error":{"code":404,"err_code":10014,"description":"consumer not found"}}`,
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

// answeredCreate answers the create of the row's consumer with answer, and passes every other
// request to the hub.
type answeredCreate struct {
	reconcile.Requester
	answer func(subject string) (*nats.Msg, error)
}

func (a *answeredCreate) RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error) {
	if subject == "$JS.API.CONSUMER.CREATE.CREATE_ONLY.create-only-reader.create-only.>" {
		return a.answer(subject)
	}
	return a.Requester.RequestWithContext(ctx, subject, data)
}

// A create that draws no answer ends CreateOnly with an *UnansweredCreate naming the store it
// asked for, with the request's own error inside it; a create the server refuses with an error
// answer, and one that cannot have reached JetStream (no responder, a denied publish), ends it with
// that error, which is no UnansweredCreate.
func TestCreateOnlyNamesACreateThatDrewNoAnswer(t *testing.T) {
	t.Parallel()
	lost := errors.New("the request was lost with its connection")
	for _, row := range []struct {
		name       string
		answer     func(string) (*nats.Msg, error)
		unanswered bool
	}{
		{"no answer", func(string) (*nats.Msg, error) { return nil, lost }, true},
		{"an error answer", func(subject string) (*nats.Msg, error) {
			return &nats.Msg{Subject: subject, Data: []byte(`{"error":{"code":503,"err_code":10023,"description":"insufficient resources"}}`)}, nil
		}, false},
		{"no responders", func(string) (*nats.Msg, error) { return nil, nats.ErrNoResponders }, false},
		{"a denied publish", func(subject string) (*nats.Msg, error) {
			return nil, fmt.Errorf("bus: request to %q: %w", subject, bus.ErrPublishDenied)
		}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			_, url := testnats.Start(t)
			conn := testnats.Connect(t, url)
			t.Cleanup(conn.Close)
			changes, _, err := reconcile.CreateOnly(testwait.Context(t), &answeredCreate{Requester: conn, answer: row.answer}, createOnlyRow())
			var unanswered *reconcile.UnansweredCreate
			got := errors.As(err, &unanswered)
			if err == nil || got != row.unanswered || len(changes) != 1 {
				t.Fatalf("CreateOnly after a consumer create of %s made %v and ended with %v (an UnansweredCreate: %t), want the stream made and an UnansweredCreate %t", row.name, changes, err, got, row.unanswered)
			}
			want := reconcile.Change{Stream: "CREATE_ONLY", Consumer: "create-only-reader"}
			if row.unanswered && (unanswered.Change != want || !errors.Is(err, lost)) {
				t.Fatalf("the UnansweredCreate names %+v and holds %v, want %+v and the request's own error", unanswered.Change, err, want)
			}
		})
	}
}
