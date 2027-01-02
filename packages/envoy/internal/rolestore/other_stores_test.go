package rolestore_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/eventline"
	"github.com/cybermonklabs/legion/packages/envoy/eventline/eventlinetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/roles"
	"github.com/cybermonklabs/legion/packages/envoy/internal/rolestore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/rolestore/rolestoretest"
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

func TestEachLookAtAMissingStoreAsksForItOnce(t *testing.T) {
	t.Parallel()
	_, url := testnats.StartConfig(t, "", []string{"-js"}, true)
	infos := testnats.StartUnansweredRelayOn(t, url, "$JS.API.STREAM.INFO.KV_"+bus.RoleGroupsBucket)
	conn := testnats.Connect(t, infos.URL())
	reader := rolestore.NewGroupReader(func() *nats.Conn { return conn })
	for look := 1; look <= 5; look++ {
		if read, err := reader.ReadGroup(testwait.Context(t), bus.RoleGroupRest); !errors.Is(err, rolestore.ErrNoRoleService) {
			t.Fatalf("UNKNOWN: look %d finds %+v, %v, want a hub without a role service", look, read, err)
		}
		if asked := infos.Sent(); asked != look {
			t.Errorf("after %d looks the store was asked for %d times", look, asked)
		}
	}
}

func TestLooksAtAMissingStoreCostItsFirstReadNoQuestion(t *testing.T) {
	t.Parallel()
	server, url := testnats.StartConfig(t, "", []string{"-js"}, true)
	admin, infos := testnats.Connect(t, url), testnats.StartUnansweredRelayOn(t, url, "$JS.API.STREAM.INFO.KV_"+bus.RoleGroupsBucket)
	conn := testnats.Connect(t, infos.URL())
	starts := func() *rolestore.GroupReader { return rolestore.NewGroupReader(func() *nats.Conn { return conn }) }
	asks := func(reader *rolestore.GroupReader) int {
		infos.Arm(0)
		_, _ = reader.ReadGroup(testwait.Context(t), bus.RoleGroupRest)
		return infos.Sent()
	}
	waited := starts()
	for look := 1; look <= 5; look++ {
		if asked := asks(waited); asked != 1 {
			t.Errorf("look %d at a missing store asked for it %d times", look, asked)
		}
	}
	s := &comingStores{T: t, admin: admin, cluster: &testnats.Cluster{Servers: []*testnats.Server{server}}}
	s.makes(groupStreams...)
	s.writes()
	if after, fresh := asks(waited), asks(starts()); after != fresh || fresh < 2 {
		t.Errorf("the first read of a store asks %d times after five looks at a missing one, and %d times at a start", after, fresh)
	}
}

type comingStores struct {
	*testing.T
	admin   *nats.Conn
	cluster *testnats.Cluster
	infos   []*testnats.UnansweredRelay
	records []*testnats.UnansweredRelay
	reader  *rolestore.GroupReader
}

var groupStreams = []string{"KV_" + bus.RoleGroupsBucket, "KV_" + bus.RoleGroupsCopyBucket}

func startComingStores(t *testing.T) *comingStores {
	t.Helper()
	server, url := testnats.StartConfig(t, "", []string{"-js"}, true)
	s := &comingStores{T: t, admin: testnats.Connect(t, url), cluster: &testnats.Cluster{Servers: []*testnats.Server{server}}}
	for _, stream := range groupStreams {
		s.infos = append(s.infos, testnats.StartUnansweredRelayOn(t, url, "$JS.API.STREAM.INFO."+stream))
		s.records = append(s.records, testnats.StartUnansweredRelayOn(t, s.infos[len(s.infos)-1].URL(), "$JS.API.STREAM.MSG.GET."+stream))
		url = s.records[len(s.records)-1].URL()
	}
	conn := testnats.Connect(t, url)
	s.reader = rolestore.NewGroupReader(func() *nats.Conn { return conn })
	return s
}

func (s *comingStores) makes(streams ...string) {
	s.Helper()
	for _, stream := range streams {
		rolestoretest.Make(s, s.cluster, s.admin, rolestoretest.Configs()[stream])
	}
}

func (s *comingStores) writes() {
	s.Helper()
	rolestoretest.Serve(s, s.admin, roles.Group{Side: roles.GroupListener}, roles.Group{Side: roles.GroupService})
}

func (s *comingStores) comeAndGo(streams ...string) {
	s.Helper()
	s.makes(streams...)
	s.reads("while the stores stand empty", func(read rolestore.GroupRead, _ error) bool {
		for i, stream := range groupStreams {
			if slices.Contains(streams, stream) && read.Stores[i].Said != roles.GroupAbsent {
				return false
			}
		}
		return true
	})
	for _, stream := range streams {
		rolestoretest.Delete(s, s.admin, stream)
	}
	s.reads("once the stores are gone", func(_ rolestore.GroupRead, err error) bool { return errors.Is(err, rolestore.ErrNoRoleService) })
}

func (s *comingStores) reads(when string, holds func(rolestore.GroupRead, error) bool) {
	s.Helper()
	var both sync.WaitGroup
	for _, key := range []string{bus.RoleGroupSmall, bus.RoleGroupRest} {
		both.Go(func() {
			ctx, cancel := context.WithTimeout(testwait.Context(s), 2*time.Second)
			defer cancel()
			if read, err := s.reader.ReadGroup(ctx, key); !holds(read, err) {
				s.Errorf("%s the read of %s gives %+v, %v", when, key, read, err)
			}
		})
	}
	both.Wait()
}

func bothSilent(read rolestore.GroupRead, _ error) bool {
	return rolestore.Silent(read.Stores[0].Why) && rolestore.Silent(read.Stores[1].Why)
}

func bothAnswered(read rolestore.GroupRead, _ error) bool {
	return read.Stores[0].Why != nil && !rolestore.Silent(read.Stores[0].Why) && read.Stores[1].Why != nil && !rolestore.Silent(read.Stores[1].Why)
}

func TestSilenceIsSilenceAlsoWhereAStoreCameAndWent(t *testing.T) {
	t.Parallel()
	for name, streams := range map[string][]string{"both": groupStreams, "the first alone": groupStreams[:1], "the second alone": groupStreams[1:]} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := startComingStores(t)
			s.comeAndGo(streams...)
			for _, relay := range slices.Concat(s.infos, s.records) {
				relay.Arm(1 << 30)
			}
			s.reads("in the silence after that", bothSilent)
			for _, relay := range slices.Concat(s.infos, s.records) {
				relay.Arm(0)
			}
			s.makes(groupStreams...)
			s.writes()
			s.reads("once both stores are there with their records", func(read rolestore.GroupRead, err error) bool { return err == nil && read.Stop == "" && read.Whole })
		})
	}
}

func TestAStoreThatIsBackIsHeardAtItsFirstAnswer(t *testing.T) {
	t.Parallel()
	for name, back := range map[string]func(*comingStores){"with its records": (*comingStores).writes, "without a record": func(*comingStores) {}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := startComingStores(t)
			s.comeAndGo(groupStreams...)
			s.makes(groupStreams...)
			back(s)
			for _, relay := range s.infos {
				relay.Arm(1 << 30)
			}
			s.reads("where a store answers its first question alone", bothAnswered)
			for _, relay := range s.records {
				relay.Arm(1 << 30)
			}
			s.reads("in the silence after that", bothAnswered)
		})
	}
}

func TestALateWordThatAStoreIsMissingHidesNoAnswer(t *testing.T) {
	t.Parallel()
	const (
		missing = `{"type":"io.nats.jetstream.api.v1.stream_msg_get_response","error":{"code":404,"err_code":10059,"description":"stream not found"}}`
		leaders = `{"type":"io.nats.jetstream.api.v1.stream_info_response","error":{"code":503,"err_code":10008,"description":"JetStream system temporarily unavailable"}}`
	)
	s := startComingStores(t)
	s.comeAndGo(groupStreams...)
	s.makes(groupStreams...)
	s.writes()
	ctx, wordComes, clockEnds := testwait.Context(t), make(chan struct{}), make(chan struct{})
	later := func(msg *nats.Msg, when <-chan struct{}, answer string) {
		select {
		case <-when:
			_ = msg.Respond([]byte(answer))
		case <-ctx.Done():
		}
	}
	for i, stream := range groupStreams {
		if _, err := s.admin.Subscribe("test.get."+stream, func(msg *nats.Msg) {
			if bytes.Contains(msg.Data, []byte(bus.RoleGroupSmall)) {
				go later(msg, wordComes, missing)
				return
			}
			answer, err := s.admin.RequestWithContext(ctx, s.records[i].Subject(), msg.Data)
			if err != nil {
				t.Errorf("UNKNOWN: the store does not answer for its record: %v", err)
				return
			}
			_ = msg.Respond(answer.Data)
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.admin.Subscribe("test.info."+stream, func(msg *nats.Msg) { go later(msg, clockEnds, leaders) }); err != nil {
			t.Fatal(err)
		}
		s.records[i].Misdirect(0, 1<<30, "test.get."+stream)
		s.infos[i].Misdirect(0, 1<<30, "test.info."+stream)
	}
	if err := s.admin.Flush(); err != nil {
		t.Fatal(err)
	}
	starts := func(key string) <-chan rolestore.GroupRead {
		ended := make(chan rolestore.GroupRead, 1)
		go func() {
			read, _ := s.reader.ReadGroup(ctx, key)
			ended <- read
		}()
		return ended
	}
	small := starts(bus.RoleGroupSmall)
	testwait.Eventually(t, "the first look to ask both stores", func() bool { return s.records[0].Sent() > 0 && s.records[1].Sent() > 0 })
	rest := starts(bus.RoleGroupRest)
	testwait.Eventually(t, "the second look to have its records", func() bool { return s.infos[0].Sent() > 0 && s.infos[1].Sent() > 0 })
	close(wordComes)
	if read := testwait.Receive(t, "the end of the first look", small); !bus.BucketMissing(read.Stores[0].Why) || !bus.BucketMissing(read.Stores[1].Why) {
		t.Fatalf("UNKNOWN: the first look gives %+v, want two missing stores", read)
	}
	close(clockEnds)
	if read := testwait.Receive(t, "the end of the second look", rest); !bothAnswered(read, nil) {
		t.Errorf("the second look gives %+v, and both stores have answered it", read)
	}
}

func unanswered(cause error) error { return fmt.Errorf("%w: %w", bus.ErrUnanswered, cause) }

func TestOnlyAMissingWordOfTheHubAndAMissingMetaLeaderAreSilence(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		err  error
		want bool
	}{
		{"nobody answered in time", unanswered(context.DeadlineExceeded), true},
		{"nobody answered before the connection was lost", unanswered(bus.ErrRequestLostWithConnection), true},
		{"nobody answered, and the bus ended the wait", unanswered(context.Canceled), true},
		{"nobody answered, for a reason that nobody has thought of", unanswered(errors.New("the moon is in the way")), true},
		{"no meta leader", &nats.APIError{Code: 503, ErrorCode: 10008}, true},
		{"no meta leader, in the newer client", &jetstream.APIError{Code: 503, ErrorCode: 10008}, true},
		{"no error", nil, false},
		{"no connection", nats.ErrInvalidConnection, false},
		{"the caller left", context.Canceled, false},
		{"a time that ran out, and nobody says at which question", context.DeadlineExceeded, false},
		{"no responders", nats.ErrNoResponders, false},
		{"a refusal", bus.ErrPublishDenied, false},
		{"another server than the leader", bus.ErrNotFromLeader, false},
		{"no leader that answers", bus.ErrNoLeaderAnswered, false},
		{"the answer to another question", bus.ErrOtherAnswer, false},
		{"an offline stream", &jetstream.APIError{Code: 500, ErrorCode: 10118}, false},
		{"a missing stream", nats.ErrStreamNotFound, false},
		{"records that are not written yet", rolestore.ErrGroupsUnwritten, false},
		{"an error that nobody has thought of", errors.New("the moon is in the way"), false},
		{"no responders, and then the end of the time", fmt.Errorf("%w: %w", context.DeadlineExceeded, nats.ErrNoResponders), false},
		{"a refusal, and then the end of the time", fmt.Errorf("%w: %w", bus.ErrPublishDenied, context.DeadlineExceeded), false},
		{"the answer to another question, and then the end of the time", fmt.Errorf("%w: %w", context.DeadlineExceeded, bus.ErrOtherAnswer), false},
		{"an offline stream, and then nobody", unanswered(&jetstream.APIError{Code: 500, ErrorCode: 10118}), false},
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
		"a server without a meta leader":  &jetstream.APIError{Code: 503, ErrorCode: 10008},
	} {
		for when, row := range map[string]struct {
			wait  time.Duration
			asked int
		}{"while the second question waits": {300 * time.Millisecond, 2}, "between two questions": {10 * time.Millisecond, 1}} {
			ctx, cancel := context.WithTimeout(testwait.Context(t), row.wait)
			asked := 0
			_, err := rolestore.AtLeader(ctx, func(ctx context.Context) (int, error) {
				if asked++; asked == 1 {
					return 0, answer
				}
				<-ctx.Done()
				return 0, unanswered(ctx.Err())
			})
			cancel()
			if asked != row.asked {
				t.Fatalf("UNKNOWN: %s, %s: %d questions went out, want %d", name, when, asked, row.asked)
			}
			if !errors.Is(err, context.DeadlineExceeded) || rolestore.Silent(err) != rolestore.Silent(answer) {
				t.Errorf("%s answers, and the time ends %s: the read says %v, which is silence: %t, want %t", name, when, err, rolestore.Silent(err), rolestore.Silent(answer))
			}
		}
	}
}

func TestAnAskerWhoLeavesBetweenTwoQuestionsHearsNoSilence(t *testing.T) {
	t.Parallel()
	ctx, leave := context.WithCancel(testwait.Context(t))
	defer leave()
	_, err := rolestore.AtLeader(ctx, func(context.Context) (int, error) {
		leave()
		return 0, &jetstream.APIError{Code: 503, ErrorCode: 10008}
	})
	if rolestore.Silent(err) || !errors.Is(err, context.Canceled) {
		t.Errorf("the read of an asker who left says %v, want his own cancel alone", err)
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
				return 0, unanswered(ctx.Err())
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
	for _, answers := range []int{1, 2, 3} {
		infos.PassThenDrop(answers, 1<<30)
		if why := first(); rolestore.Silent(why) || !errors.Is(why, context.DeadlineExceeded) {
			t.Errorf("a store that answers %d of its questions and then none says %v, want an answer that ran out of time", answers, why)
		}
	}
	infos.Arm(0)
	records.Arm(1 << 30)
	if why := first(); rolestore.Silent(why) || !errors.Is(why, context.DeadlineExceeded) {
		t.Errorf("a store that is there and does not give its record says %v, want an answer that ran out of time", why)
	}
}

func TestALostConnectionIsSilenceAtEveryStepOfALook(t *testing.T) {
	t.Parallel()
	const (
		questions    = 9
		noMetaLeader = `{"type":"io.nats.jetstream.api.v1.stream_info_response","error":{"code":503,"err_code":10008,"description":"JetStream system temporarily unavailable"}}`
	)
	type hub struct {
		relay *testnats.UnansweredRelay
		conn  *nats.Conn
		asked atomic.Int32
		look  func(wait time.Duration) []error
	}
	start := func(t *testing.T, answer string) *hub {
		t.Helper()
		_, url := testnats.StartConfig(t, "", nil, true)
		h := &hub{relay: testnats.StartUnansweredRelayOn(t, url, "test.none")}
		connect := func(url string, options ...nats.Option) *nats.Conn {
			t.Helper()
			conn, err := nats.Connect(url, options...)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(conn.Close)
			return conn
		}
		stands := connect(url)
		if _, err := stands.Subscribe("$JS.API.STREAM.INFO.*", func(question *nats.Msg) {
			h.asked.Add(1)
			if answer != "" {
				_ = question.Respond([]byte(answer))
			}
		}); err != nil {
			t.Fatal(err)
		}
		if err := stands.Flush(); err != nil {
			t.Fatal(err)
		}
		h.conn = connect(h.relay.URL(), nats.MaxReconnects(-1), nats.ReconnectWait(5*time.Millisecond))
		reader := rolestore.NewGroupReader(func() *nats.Conn { return h.conn })
		h.look = func(wait time.Duration) []error {
			ctx, cancel := context.WithTimeout(testwait.Context(t), wait)
			defer cancel()
			var others error
			var read rolestore.GroupRead
			var both sync.WaitGroup
			both.Go(func() { _, others = rolestore.HasOtherStores(ctx, h.conn) })
			both.Go(func() { read, _ = reader.ReadGroup(ctx, bus.RoleGroupSmall) })
			both.Wait()
			return []error{others, read.Stores[0].Why, read.Stores[1].Why}
		}
		return h
	}
	lostIn := func(t *testing.T, said []error) (lost int) {
		t.Helper()
		for _, err := range said {
			if !rolestore.Silent(err) {
				t.Errorf("a lost connection counts as an answer: %v", err)
			}
			if errors.Is(err, bus.ErrRequestLostWithConnection) || errors.Is(err, bus.ErrReconnecting) {
				lost++
			}
		}
		return lost
	}
	for name, answer := range map[string]string{"while each question waits": "", "between two questions": noMetaLeader} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h, said := start(t, answer), make(chan []error, 1)
			go func() { said <- h.look(2 * time.Second) }()
			testwait.Eventually(t, "each first question to reach the hub", func() bool { return h.asked.Load() >= questions })
			h.relay.Cut()
			if lostIn(t, testwait.Receive(t, "the end of the look", said)) == 0 {
				t.Error("UNKNOWN: no question of the look was lost with the connection")
			}
		})
	}
	t.Run("before it asks", func(t *testing.T) {
		t.Parallel()
		h := start(t, "")
		h.relay.Cut()
		testwait.Eventually(t, "the connection to be away", func() bool { return !h.conn.IsConnected() })
		if lostIn(t, h.look(100*time.Millisecond)) == 0 {
			t.Error("UNKNOWN: no question of the look met the lost connection")
		}
	})
	t.Run("at any moment of the first 3 ms", func(t *testing.T) {
		t.Parallel()
		h, lost := start(t, ""), 0
		for after := time.Duration(0); after < 3*time.Millisecond && !t.Failed(); after += 20 * time.Microsecond {
			var cut sync.WaitGroup
			cut.Go(func() {
				testwait.Pause(after)
				h.relay.Cut()
			})
			lost += lostIn(t, h.look(200*time.Millisecond))
			cut.Wait()
			h.relay.Restore()
			testwait.Eventually(t, "the connection to be back", h.conn.IsConnected)
		}
		if lost == 0 {
			t.Error("UNKNOWN: no question was lost with the connection")
		}
	})
}

func TestAReaderWithoutAConnectionHearsNoSilence(t *testing.T) {
	t.Parallel()
	read, err := rolestore.NewGroupReader(func() *nats.Conn { return nil }).ReadGroup(testwait.Context(t), bus.RoleGroupSmall)
	if err == nil {
		t.Fatalf("UNKNOWN: a reader without a connection finds %+v", read)
	}
	for i, store := range read.Stores {
		if rolestore.Silent(store.Why) || !errors.Is(store.Why, nats.ErrInvalidConnection) {
			t.Errorf("store %d says %v, want that there is no connection, which is a sign", i, store.Why)
		}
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
