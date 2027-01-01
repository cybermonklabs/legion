package rolestore_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/eventline/eventlinetest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/rolestore"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestALookAtAHubWithoutARoleServiceWritesNoErrorLine(t *testing.T) {
	lines := eventlinetest.Install(t, eventline.Listener, "test-machine", time.Hour)
	_, url := testnats.Start(t)
	conn := testnats.Connect(t, url)
	if read, err := rolestore.NewGroupReader(func() *nats.Conn { return conn }).ReadGroup(testwait.Context(t), bus.RoleGroupRest); err == nil {
		t.Fatalf("the reader finds %+v on a hub without a role service", read)
	}
	if others, err := rolestore.HasOtherStores(testwait.Context(t), conn); others || err != nil {
		t.Fatalf("the hub has another store of the role service: %t, %v", others, err)
	}
	if got := lines.APIErrors(t); len(got) != 0 {
		t.Errorf("one look wrote %d error lines: %v", len(got), got)
	}
}

func TestOnlyThreeThingsAreSilence(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		err  error
		want bool
	}{
		{"the time ran out", context.DeadlineExceeded, true},
		{"the client's time ran out", nats.ErrTimeout, true},
		{"no meta leader", &nats.APIError{Code: 503, ErrorCode: 10008}, true},
		{"no meta leader, in the newer client", &jetstream.APIError{Code: 503, ErrorCode: 10008}, true},
		{"the connection is being made again", bus.ErrReconnecting, true},
		{"the question went down with the connection", bus.ErrRequestLostWithConnection, true},
		{"the connection is closed", nats.ErrConnectionClosed, true},
		{"the server went away", nats.ErrDisconnected, true},
		{"the time ran out before the question was seen to go out", bus.ErrWindowElapsed, true},
		{"the connection names no server", bus.ErrNoServerVersion, true},
		{"no error", nil, false},
		{"the caller left", context.Canceled, false},
		{"no responders", nats.ErrNoResponders, false},
		{"a refusal", bus.ErrPublishDenied, false},
		{"another server than the leader", bus.ErrNotFromLeader, false},
		{"no leader that answers", bus.ErrNoLeaderAnswered, false},
		{"the answer to another question", bus.ErrOtherAnswer, false},
		{"an offline stream", &jetstream.APIError{Code: 500, ErrorCode: 10118}, false},
		{"a missing stream", nats.ErrStreamNotFound, false},
		{"a store that answered its first question, and then the end of the time", fmt.Errorf("%w: %w", bus.ErrBucketAnswered, context.DeadlineExceeded), false},
		{"records that are not written yet", rolestore.ErrGroupsUnwritten, false},
		{"an error that nobody has thought of", errors.New("the moon is in the way"), false},
		{"no responders, and then the end of the time", fmt.Errorf("%w: %w", context.DeadlineExceeded, nats.ErrNoResponders), false},
		{"a refusal, and then the end of the time", fmt.Errorf("%w: %w", bus.ErrPublishDenied, context.DeadlineExceeded), false},
		{"the answer to another question, and then the end of the time", fmt.Errorf("%w: %w", context.DeadlineExceeded, bus.ErrOtherAnswer), false},
		{"an offline stream, and then the end of the time", fmt.Errorf("%w: %w", context.DeadlineExceeded, &jetstream.APIError{Code: 500, ErrorCode: 10118}), false},
	} {
		err := row.err
		if err != nil {
			err = fmt.Errorf("read a store: %w", err)
		}
		if got := rolestore.Silent(err); got != row.want {
			t.Errorf("%s is silence: %t, want %t", row.name, got, row.want)
		}
	}
}

func TestAnAnswerBeforeTheEndOfTheTimeIsNoSilence(t *testing.T) {
	t.Parallel()
	for name, answer := range map[string]error{
		"a server that is not the leader": bus.ErrNotFromLeader,
		"an answer that nobody can read":  &jetstream.APIError{Code: 503, ErrorCode: 10008},
	} {
		ctx, cancel := context.WithTimeout(testwait.Context(t), 300*time.Millisecond)
		asked := 0
		_, err := rolestore.AtLeader(ctx, func(ctx context.Context) (int, error) {
			if asked++; asked == 1 {
				return 0, answer
			}
			<-ctx.Done()
			return 0, ctx.Err()
		})
		cancel()
		if !errors.Is(err, context.DeadlineExceeded) || rolestore.Silent(err) != rolestore.Silent(answer) {
			t.Errorf("%s: after it and the end of the time the read says %v, which is silence: %t, want %t", name, err, rolestore.Silent(err), rolestore.Silent(answer))
		}
	}
}

func TestAnAnswerAtTheEndOfATryIsNoSilence(t *testing.T) {
	t.Parallel()
	for name, answer := range map[string]error{"a refusal": bus.ErrPublishDenied, "a server that is not the leader": bus.ErrNotFromLeader} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(testwait.Context(t), 2*time.Second)
			defer cancel()
			tries := 0
			_, err := rolestore.AtLeader(ctx, func(ctx context.Context) (int, error) {
				tries++
				<-ctx.Done()
				if tries == 1 {
					return 0, answer
				}
				return 0, ctx.Err()
			})
			if tries < 2 {
				t.Fatalf("UNKNOWN: the question went out %d times, want it repeated after the first try's end", tries)
			}
			if rolestore.Silent(err) || !errors.Is(err, answer) {
				t.Errorf("the read says %v, want the answer that came at the end of its first try", err)
			}
		})
	}
}

func TestTheEndOfTheTimeIsSilenceAtEveryMoment(t *testing.T) {
	t.Parallel()
	for name, answer := range map[string]string{
		"nobody answers":          "",
		"there is no meta leader": `{"type":"io.nats.jetstream.api.v1.stream_info_response","error":{"code":503,"err_code":10008,"description":"JetStream system temporarily unavailable"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, url := testnats.StartConfig(t, "", nil, true)
			// testnats.Connect would wait for the JetStream that this server does not have.
			connect := func() *nats.Conn {
				t.Helper()
				conn, err := nats.Connect(url)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(conn.Close)
				return conn
			}
			hub, conn := connect(), connect()
			if _, err := hub.Subscribe("$JS.API.STREAM.INFO.*", func(asked *nats.Msg) {
				if answer != "" {
					_ = asked.Respond([]byte(answer))
				}
			}); err != nil {
				t.Fatal(err)
			}
			if err := hub.Flush(); err != nil {
				t.Fatal(err)
			}
			reader := rolestore.NewGroupReader(func() *nats.Conn { return conn })
			// No store is ever there, so a read that the end of the time meets is still opening its two stores.
			parts := []struct {
				name string
				ask  func(ctx context.Context) []error
			}{
				{"HasOtherStores", func(ctx context.Context) []error {
					_, err := rolestore.HasOtherStores(ctx, conn)
					return []error{err}
				}},
				{"the opening of the two stores", func(ctx context.Context) []error {
					read, _ := reader.ReadGroup(ctx, bus.RoleGroupSmall)
					return []error{read.Stores[0].Why, read.Stores[1].Why}
				}},
			}
			var noting sync.Mutex
			signs, ends := map[string]int{}, map[string]int{}
			asks := func(sweep string, wait time.Duration) {
				ctx, cancel := context.WithTimeout(testwait.Context(t), wait)
				defer cancel()
				var both sync.WaitGroup
				for _, part := range parts {
					both.Go(func() {
						inTime := ctx.Err() == nil
						said := part.ask(ctx)
						ended := inTime && ctx.Err() != nil
						noting.Lock()
						defer noting.Unlock()
						if ended {
							ends[part.name+", "+sweep]++
						}
						for _, err := range said {
							if !rolestore.Silent(err) {
								signs[fmt.Sprint(err)]++
							}
						}
					})
				}
				both.Wait()
			}
			const short, long = "within 3 ms", "after 0.9 s and more"
			for wait := time.Duration(0); wait < 3*time.Millisecond; wait += 2 * time.Microsecond {
				asks(short, wait)
			}
			var all sync.WaitGroup
			for wait := 900 * time.Millisecond; wait < 2200*time.Millisecond; wait += 7 * time.Millisecond {
				all.Go(func() { asks(long, wait) })
			}
			all.Wait()
			for _, part := range parts {
				for _, sweep := range []string{short, long} {
					if ends[part.name+", "+sweep] == 0 {
						t.Errorf("no end of the time fell into %s %s, so this row does not cover it", part.name, sweep)
					}
				}
			}
			t.Logf("ends of the time: %v", ends)
			if len(signs) != 0 {
				t.Errorf("the end of the time counts as an answer: %v", signs)
			}
		})
	}
}

func TestAStoreThatIsThereIsNotSilentWhateverItsRecordSays(t *testing.T) {
	t.Parallel()
	server, url := testnats.StartConfig(t, "", []string{"-js"}, true)
	infos := testnats.StartUnansweredRelayOn(t, url, "$JS.API.STREAM.INFO.KV_"+bus.RoleGroupsBucket)
	records := testnats.StartUnansweredRelayOn(t, infos.URL(), "$JS.API.STREAM.MSG.GET.KV_"+bus.RoleGroupsBucket)
	conn := testnats.Connect(t, records.URL())
	first := func() error {
		t.Helper()
		ctx, cancel := context.WithTimeout(testwait.Context(t), 300*time.Millisecond)
		defer cancel()
		read, err := rolestore.NewGroupReader(func() *nats.Conn { return conn }).ReadGroup(ctx, bus.RoleGroupSmall)
		if err == nil || !bus.BucketMissing(read.Stores[1].Why) {
			t.Fatalf("UNKNOWN: the read gives %+v, %v, want a first store without a record and no second one", read, err)
		}
		return read.Stores[0].Why
	}
	infos.Arm(1 << 30)
	if why := first(); !rolestore.Silent(why) {
		t.Errorf("a store that nobody knows of says %v, want silence", why)
	}
	infos.Arm(0)
	rolestoretest.Make(t, &testnats.Cluster{Servers: []*testnats.Server{server}}, testnats.Connect(t, url), rolestoretest.Configs()["KV_"+bus.RoleGroupsBucket])
	infos.PassThenDrop(1, 1<<30)
	if why := first(); rolestore.Silent(why) {
		t.Errorf("a store that answers its first question and then nothing says %v, want an answer", why)
	}
	infos.Arm(0)
	records.Arm(1 << 30)
	if why := first(); rolestore.Silent(why) || !errors.Is(why, context.DeadlineExceeded) {
		t.Errorf("a store that is there and does not give its record says %v, want an answer that ran out of time", why)
	}
}

func TestOneOtherStoreWithNobodyBehindItIsHeardBesideASilentOne(t *testing.T) {
	t.Parallel()
	_, url := testnats.StartConfig(t, "", []string{"-js"}, true)
	silent := testnats.StartUnansweredRelayOn(t, url, "$JS.API.STREAM.INFO.KV_"+bus.RoleLeasesBucket)
	deaf := testnats.StartUnansweredRelayOn(t, silent.URL(), "$JS.API.STREAM.INFO.ENVOY_ROLE_MAILBOXES_3")
	conn := testnats.Connect(t, deaf.URL())
	silent.Arm(1 << 30)
	asks := func() error {
		t.Helper()
		ctx, cancel := context.WithTimeout(testwait.Context(t), 300*time.Millisecond)
		defer cancel()
		others, err := rolestore.HasOtherStores(ctx, conn)
		if others || err == nil {
			t.Fatalf("UNKNOWN: the hub says %t, %v, want that nobody can say", others, err)
		}
		return err
	}
	if err := asks(); !rolestore.Silent(err) {
		t.Errorf("one silent store beside missing ones says %v, want silence", err)
	}
	deaf.Misdirect(0, 1<<30, "test.nobody-listens-here")
	if err := asks(); rolestore.Silent(err) || !errors.Is(err, nats.ErrNoResponders) {
		t.Errorf("a store with no responders beside a silent one says %v, want no responders", err)
	}
}
